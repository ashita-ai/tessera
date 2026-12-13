package coordinator

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/slo"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store"
)

// InterfaceSubmission is one interface contract proposed for check or publish.
type InterfaceSubmission struct {
	InterfaceName     string                    `json:"interface_name"`
	Protocol          domain.Protocol           `json:"protocol"`
	RawSpec           string                    `json:"raw_spec"`
	Version           string                    `json:"version,omitempty"`
	CompatibilityMode domain.CompatibilityMode  `json:"compatibility_mode,omitempty"`
	Guarantees        *domain.ServiceGuarantees `json:"guarantees,omitempty"`
}

// PublishInput submits one or more interface updates atomically for a service (e.g. a PR).
type PublishInput struct {
	ServiceID   string                `json:"service_id"`
	Title       string                `json:"title,omitempty"`
	Description string                `json:"description,omitempty"`
	SourceRef   string                `json:"source_ref,omitempty"` // PR URL, branch, or commit SHA
	CommitSHA   string                `json:"commit_sha,omitempty"`
	Actor       string                `json:"actor,omitempty"`
	ActorType   string                `json:"actor_type,omitempty"` // human | agent | system
	Force       bool                  `json:"force,omitempty"`
	ForceReason string                `json:"force_reason,omitempty"`
	Interfaces  []InterfaceSubmission `json:"interfaces"`
}

// CheckResult is the dry-run compatibility + live-traffic blast-radius verdict (used by PR gates & MCP).
type CheckResult struct {
	ServiceID        string                   `json:"service_id"`
	ServiceName      string                   `json:"service_name"`
	SafeToShip       bool                     `json:"safe_to_ship"`
	RequiresProposal bool                     `json:"requires_proposal"`
	ChangeType       domain.ChangeType        `json:"change_type"`
	Changes          []domain.InterfaceChange `json:"changes"`
	AffectedServices []domain.AffectedService `json:"affected_services"`
	Summary          string                   `json:"summary"`
}

// PublishResult reports whether the submission auto-published contracts or opened a blocking ChangeSet.
type PublishResult struct {
	Action           string                   `json:"action"` // "published", "proposal_created", "no_change", "force_published"
	Contracts        []domain.Contract        `json:"contracts,omitempty"`
	ChangeSet        *domain.ChangeSet        `json:"changeset,omitempty"`
	AffectedServices []domain.AffectedService `json:"affected_services,omitempty"`
	Summary          string                   `json:"summary"`
}

// Coordinator orchestrates contract parsing, protocol-native diffing, traffic-aware impact analysis,
// atomic ChangeSet creation, service-level acknowledgments, and automatic publishing.
type Coordinator struct {
	store                    store.Store
	engines                  *engine.Registry
	notifier                 *notify.Dispatcher
	allowZeroTrafficAutoPass bool
}

// New constructs a Coordinator.
func New(st store.Store, reg *engine.Registry, notifier *notify.Dispatcher, allowZeroTrafficAutoPass bool) *Coordinator {
	return &Coordinator{
		store:                    st,
		engines:                  reg,
		notifier:                 notifier,
		allowZeroTrafficAutoPass: allowZeroTrafficAutoPass,
	}
}

// Check runs a full dry-run compatibility & live-consumer blast-radius evaluation without mutating state.
func (c *Coordinator) Check(ctx context.Context, in PublishInput) (*CheckResult, error) {
	if len(in.Interfaces) == 0 {
		return nil, domain.InvalidInput("at least one interface submission is required")
	}
	svc, err := c.store.GetService(ctx, in.ServiceID)
	if err != nil {
		return nil, err
	}

	overallChangeType := domain.ChangePatch
	hasBreaking := false
	brokenOps := map[string][]domain.DiffChange{}
	var interfaceChanges []domain.InterfaceChange

	for _, sub := range in.Interfaces {
		if sub.InterfaceName == "" {
			return nil, domain.InvalidInput("interface_name is required")
		}
		if !sub.Protocol.Valid() {
			return nil, domain.InvalidInput(fmt.Sprintf("unsupported protocol %q", sub.Protocol))
		}
		eng, err := c.engines.Get(sub.Protocol)
		if err != nil {
			return nil, err
		}
		parsed, err := eng.Parse(sub.RawSpec)
		if err != nil {
			return nil, domain.InvalidInput(fmt.Sprintf("parse %s (%s): %v", sub.InterfaceName, sub.Protocol, err))
		}

		// Look up existing interface & active contract (if any)
		var existingIface *domain.ServiceInterface
		var activeContract *domain.Contract
		if iface, err := c.store.GetInterfaceByName(ctx, svc.ID, sub.InterfaceName); err == nil {
			existingIface = iface
			if ac, err := c.store.GetActiveContract(ctx, iface.ID); err == nil {
				activeContract = ac
			}
		}

		mode := sub.CompatibilityMode
		if mode == "" && existingIface != nil {
			mode = existingIface.CompatibilityMode
		}
		if mode == "" {
			mode = domain.CompatBackward
		}

		var diffRes *domain.DiffResult
		currentVersion := ""
		if activeContract == nil {
			diffRes = &domain.DiffResult{
				Protocol:   sub.Protocol,
				IsBreaking: false,
				ChangeType: domain.ChangeMinor,
				Changes: []domain.DiffChange{{
					Code:      "INITIAL_CONTRACT",
					Path:      sub.InterfaceName,
					Direction: "operation",
					Severity:  domain.SeverityInfo,
					Message:   fmt.Sprintf("Initial %s contract with %d operation(s)", sub.Protocol, len(parsed.Operations)),
				}},
				InfoCount: 1,
				Summary:   fmt.Sprintf("Initial %s contract (%d operations)", sub.Protocol, len(parsed.Operations)),
			}
		} else {
			currentVersion = activeContract.Version
			diffRes, err = eng.Diff(activeContract.RawSpec, sub.RawSpec, mode)
			if err != nil {
				return nil, fmt.Errorf("diff interface %s: %w", sub.InterfaceName, err)
			}
			// Merge SLO / operational guarantee diffs
			if sloChanges := slo.Diff(activeContract.Guarantees, sub.Guarantees, mode); len(sloChanges) > 0 {
				allChanges := append(diffRes.Changes, sloChanges...)
				diffRes = engine.FinalizeDiff(sub.Protocol, mode, allChanges)
			}
		}

		proposedVer := sub.Version
		if proposedVer == "" {
			if activeContract == nil {
				proposedVer = "1.0.0"
			} else if activeContract.SpecHash == parsed.SpecHash && len(diffRes.Changes) == 0 {
				proposedVer = activeContract.Version
			} else {
				proposedVer = NextVersion(activeContract.Version, diffRes.ChangeType)
			}
		} else if existingIface != nil && existingIface.SemverMode == domain.SemverEnforce && activeContract != nil {
			if err := ValidateEnforcedVersion(activeContract.Version, proposedVer, diffRes.ChangeType); err != nil {
				return nil, err
			}
		}

		if diffRes.IsBreaking {
			hasBreaking = true
			overallChangeType = domain.ChangeMajor
			for _, ch := range diffRes.Changes {
				if ch.Severity == domain.SeverityBreaking {
					op := ch.Operation
					if op == "" {
						op = "*"
					}
					brokenOps[op] = append(brokenOps[op], ch)
				}
			}
		} else if diffRes.ChangeType == domain.ChangeMinor && overallChangeType == domain.ChangePatch {
			overallChangeType = domain.ChangeMinor
		}

		ifaceID := ""
		if existingIface != nil {
			ifaceID = existingIface.ID
		}
		interfaceChanges = append(interfaceChanges, domain.InterfaceChange{
			InterfaceID:     ifaceID,
			InterfaceName:   sub.InterfaceName,
			Protocol:        sub.Protocol,
			CurrentVersion:  currentVersion,
			ProposedVersion: proposedVer,
			RawSpec:         sub.RawSpec,
			Guarantees:      sub.Guarantees,
			Diff:            *diffRes,
		})
	}

	// Consumer-aware & traffic-weighted blast-radius calculation!
	affected, err := c.computeAffectedServices(ctx, svc.ID, brokenOps)
	if err != nil {
		return nil, err
	}

	blockingCount := 0
	for _, a := range affected {
		if a.Blocking {
			blockingCount++
		}
	}

	requiresProposal := hasBreaking && (blockingCount > 0 || !c.allowZeroTrafficAutoPass && len(affected) > 0)
	safeToShip := !requiresProposal

	var summary string
	switch {
	case !hasBreaking:
		summary = fmt.Sprintf("Compatible update to %s (%d interface(s)) — safe to auto-publish", svc.Name, len(interfaceChanges))
	case blockingCount == 0:
		summary = fmt.Sprintf("Breaking change detected on %s, but 0 active downstream consumers are impacted — safe to publish", svc.Name)
	default:
		summary = fmt.Sprintf("Breaking change on %s impacts %d downstream service(s) — requires atomic ChangeSet approval", svc.Name, blockingCount)
	}

	return &CheckResult{
		ServiceID:        svc.ID,
		ServiceName:      svc.Name,
		SafeToShip:       safeToShip,
		RequiresProposal: requiresProposal,
		ChangeType:       overallChangeType,
		Changes:          interfaceChanges,
		AffectedServices: affected,
		Summary:          summary,
	}, nil
}

// Publish evaluates the submission and either auto-publishes, force-publishes, or creates an atomic ChangeSet.
func (c *Coordinator) Publish(ctx context.Context, in PublishInput) (*PublishResult, error) {
	svc, err := c.store.GetService(ctx, in.ServiceID)
	if err != nil {
		return nil, err
	}
	check, err := c.Check(ctx, in)
	if err != nil {
		return nil, err
	}

	// Detect pure no-op (all specs identical to active contracts and no guarantee changes)
	allUnchanged := true
	for _, ch := range check.Changes {
		if len(ch.Diff.Changes) > 0 || ch.CurrentVersion == "" {
			allUnchanged = false
			break
		}
	}
	if allUnchanged {
		return &PublishResult{
			Action:  "no_change",
			Summary: fmt.Sprintf("No changes detected for %s", svc.Name),
		}, nil
	}

	actor := in.Actor
	if actor == "" {
		actor = "system"
	}
	actorType := in.ActorType
	if actorType == "" {
		actorType = "human"
	}

	// If breaking & blocking consumers exist (and not forced) -> open ONE atomic ChangeSet!
	if check.RequiresProposal && !in.Force {
		title := in.Title
		if title == "" {
			title = fmt.Sprintf("Breaking contract update for %s", svc.Name)
		}
		cs := &domain.ChangeSet{
			ServiceID:        svc.ID,
			ServiceName:      svc.Name,
			Title:            title,
			Description:      in.Description,
			SourceRef:        in.SourceRef,
			Status:           domain.ChangeSetPending,
			ChangeType:       check.ChangeType,
			ProposedByTeamID: svc.OwnerTeamID,
			ProposedByActor:  actor,
			Changes:          check.Changes,
			AffectedServices: check.AffectedServices,
		}
		if err := c.store.CreateChangeSet(ctx, cs); err != nil {
			return nil, err
		}
		_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
			EntityType: "changeset",
			EntityID:   cs.ID,
			Action:     "changeset.created",
			Actor:      actor,
			ActorType:  actorType,
			Payload: map[string]any{
				"service":           svc.Name,
				"affected_services": len(cs.AffectedServices),
				"source_ref":        in.SourceRef,
			},
		})
		c.notifyChangeSet(ctx, "changeset.created", cs, fmt.Sprintf(
			"Breaking change proposed for *%s* (`%s`). %d downstream service(s) require acknowledgment.",
			svc.Name, cs.Title, len(cs.AffectedServices),
		))
		return &PublishResult{
			Action:           "proposal_created",
			ChangeSet:        cs,
			AffectedServices: cs.AffectedServices,
			Summary:          fmt.Sprintf("Created atomic ChangeSet %s awaiting %d consumer service acknowledgment(s)", cs.ID, len(cs.AffectedServices)),
		}, nil
	}

	// Publish all interfaces (either compatible, zero-consumer, or force-published)
	contracts, err := c.publishChanges(ctx, svc, check.Changes, actor, in.CommitSHA)
	if err != nil {
		return nil, err
	}

	action := "published"
	auditAction := "contract.published"
	if in.Force && check.RequiresProposal {
		action = "force_published"
		auditAction = "contract.force_published"
	}

	_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "service",
		EntityID:   svc.ID,
		Action:     auditAction,
		Actor:      actor,
		ActorType:  actorType,
		Payload: map[string]any{
			"service":      svc.Name,
			"contracts":    len(contracts),
			"force":        in.Force,
			"force_reason": in.ForceReason,
			"commit_sha":   in.CommitSHA,
		},
	})

	if c.notifier != nil {
		teamIDs := []string{svc.OwnerTeamID}
		for _, a := range check.AffectedServices {
			teamIDs = append(teamIDs, a.OwnerTeamID)
		}
		c.notifier.Emit(ctx, notify.Event{
			Type:    auditAction,
			Service: svc.Name,
			Summary: fmt.Sprintf("Published %d contract(s) for %s (%s)", len(contracts), svc.Name, action),
			Payload: map[string]any{"service_id": svc.ID, "action": action, "contracts": len(contracts)},
		}, teamIDs)
	}

	return &PublishResult{
		Action:           action,
		Contracts:        contracts,
		AffectedServices: check.AffectedServices,
		Summary:          fmt.Sprintf("Published %d contract(s) for %s", len(contracts), svc.Name),
	}, nil
}

// Acknowledge records a downstream consumer service's sign-off on a ChangeSet and auto-publishes
// the ChangeSet as soon as every blocking consumer service has approved.
func (c *Coordinator) Acknowledge(ctx context.Context, changeSetID, consumerServiceID string, resp domain.AckResponse, actor, notes string, deadline *time.Time) (*domain.ChangeSet, []domain.Contract, error) {
	cs, err := c.store.GetChangeSet(ctx, changeSetID)
	if err != nil {
		return nil, nil, err
	}
	if cs.Status != domain.ChangeSetPending {
		return nil, nil, domain.Conflict("CHANGESET_NOT_PENDING", fmt.Sprintf("changeset is already %s", cs.Status))
	}
	consumerSvc, err := c.store.GetService(ctx, consumerServiceID)
	if err != nil {
		return nil, nil, err
	}

	ack := &domain.Acknowledgment{
		ChangeSetID:       cs.ID,
		ConsumerServiceID: consumerSvc.ID,
		ConsumerTeamID:    consumerSvc.OwnerTeamID,
		Response:          resp,
		Actor:             actor,
		MigrationDeadline: deadline,
		Notes:             notes,
		RespondedAt:       time.Now().UTC(),
	}
	if err := c.store.UpsertAcknowledgment(ctx, ack); err != nil {
		return nil, nil, err
	}
	_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "changeset",
		EntityID:   cs.ID,
		Action:     "changeset.acknowledged",
		Actor:      actor,
		ActorType:  "human",
		Payload: map[string]any{
			"consumer_service": consumerSvc.Name,
			"response":         string(resp),
			"notes":            notes,
		},
	})

	// Check if all blocking affected services have approved!
	acks, err := c.store.ListAcknowledgments(ctx, cs.ID)
	if err != nil {
		return nil, nil, err
	}
	ackBySvc := map[string]domain.AckResponse{}
	for _, a := range acks {
		ackBySvc[a.ConsumerServiceID] = a.Response
	}
	allApproved := true
	for _, aff := range cs.AffectedServices {
		if !aff.Blocking {
			continue
		}
		if ackBySvc[aff.ServiceID] != domain.AckApproved {
			allApproved = false
			break
		}
	}

	if !allApproved {
		return cs, nil, nil
	}

	// All blocking consumers approved -> atomically publish all contracts in the ChangeSet!
	svc, err := c.store.GetService(ctx, cs.ServiceID)
	if err != nil {
		return nil, nil, err
	}
	contracts, err := c.publishChanges(ctx, svc, cs.Changes, actor, cs.SourceRef)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	cs.Status = domain.ChangeSetPublished
	cs.ResolvedAt = &now
	if err := c.store.UpdateChangeSet(ctx, cs); err != nil {
		return nil, nil, err
	}
	_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "changeset",
		EntityID:   cs.ID,
		Action:     "changeset.published",
		Actor:      actor,
		ActorType:  "system",
		Payload:    map[string]any{"contracts": len(contracts)},
	})
	c.notifyChangeSet(ctx, "changeset.resolved", cs, fmt.Sprintf(
		"All consumers approved ChangeSet *%s* for *%s* — %d contract(s) published.",
		cs.Title, svc.Name, len(contracts),
	))
	return cs, contracts, nil
}

// ForcePublishChangeSet bypasses remaining pending acknowledgments (admin escape hatch, audit-logged).
func (c *Coordinator) ForcePublishChangeSet(ctx context.Context, changeSetID, actor, reason string) (*domain.ChangeSet, []domain.Contract, error) {
	cs, err := c.store.GetChangeSet(ctx, changeSetID)
	if err != nil {
		return nil, nil, err
	}
	if cs.Status != domain.ChangeSetPending {
		return nil, nil, domain.Conflict("CHANGESET_NOT_PENDING", fmt.Sprintf("changeset is %s", cs.Status))
	}
	svc, err := c.store.GetService(ctx, cs.ServiceID)
	if err != nil {
		return nil, nil, err
	}
	contracts, err := c.publishChanges(ctx, svc, cs.Changes, actor, cs.SourceRef)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	cs.Status = domain.ChangeSetPublished
	cs.ForcePublished = true
	cs.ForceReason = reason
	cs.ResolvedAt = &now
	if err := c.store.UpdateChangeSet(ctx, cs); err != nil {
		return nil, nil, err
	}
	_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "changeset",
		EntityID:   cs.ID,
		Action:     "changeset.force_published",
		Actor:      actor,
		ActorType:  "human",
		Payload:    map[string]any{"reason": reason, "contracts": len(contracts)},
	})
	c.notifyChangeSet(ctx, "contract.force_published", cs, fmt.Sprintf(
		"ChangeSet *%s* for *%s* was FORCE-PUBLISHED by %s. Reason: %s",
		cs.Title, svc.Name, actor, reason,
	))
	return cs, contracts, nil
}

// WithdrawChangeSet cancels a pending ChangeSet.
func (c *Coordinator) WithdrawChangeSet(ctx context.Context, changeSetID, actor string) (*domain.ChangeSet, error) {
	cs, err := c.store.GetChangeSet(ctx, changeSetID)
	if err != nil {
		return nil, err
	}
	if cs.Status != domain.ChangeSetPending {
		return nil, domain.Conflict("CHANGESET_NOT_PENDING", fmt.Sprintf("changeset is %s", cs.Status))
	}
	now := time.Now().UTC()
	cs.Status = domain.ChangeSetWithdrawn
	cs.ResolvedAt = &now
	if err := c.store.UpdateChangeSet(ctx, cs); err != nil {
		return nil, err
	}
	_ = c.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "changeset",
		EntityID:   cs.ID,
		Action:     "changeset.withdrawn",
		Actor:      actor,
		ActorType:  "human",
	})
	return cs, nil
}

func (c *Coordinator) publishChanges(ctx context.Context, svc *domain.Service, changes []domain.InterfaceChange, actor, commitSHA string) ([]domain.Contract, error) {
	out := make([]domain.Contract, 0, len(changes))
	for _, ch := range changes {
		iface, err := c.store.GetInterfaceByName(ctx, svc.ID, ch.InterfaceName)
		if err != nil {
			iface = &domain.ServiceInterface{
				ServiceID: svc.ID,
				Name:      ch.InterfaceName,
				Protocol:  ch.Protocol,
			}
			if err := c.store.CreateInterface(ctx, iface); err != nil {
				return nil, err
			}
		}
		eng, err := c.engines.Get(ch.Protocol)
		if err != nil {
			return nil, err
		}
		parsed, err := eng.Parse(ch.RawSpec)
		if err != nil {
			return nil, err
		}
		if err := c.store.DeprecateActiveContracts(ctx, iface.ID); err != nil {
			return nil, err
		}
		contract := &domain.Contract{
			InterfaceID:     iface.ID,
			ServiceID:       svc.ID,
			Version:         ch.ProposedVersion,
			Protocol:        ch.Protocol,
			RawSpec:         ch.RawSpec,
			SpecHash:        parsed.SpecHash,
			Operations:      parsed.Operations,
			Guarantees:      ch.Guarantees,
			Status:          domain.ContractActive,
			PublishedByTeam: svc.OwnerTeamID,
			PublishedBy:     actor,
			CommitSHA:       commitSHA,
			PublishedAt:     time.Now().UTC(),
		}
		if err := c.store.CreateContract(ctx, contract); err != nil {
			return nil, err
		}
		iface.ActiveContractID = contract.ID
		if err := c.store.UpdateInterface(ctx, iface); err != nil {
			return nil, err
		}
		out = append(out, *contract)
	}
	return out, nil
}

// computeAffectedServices cross-references breaking changes against downstream dependencies
// (both declared and OTLP-observed) and filters out consumers unaffected by field-level usage.
func (c *Coordinator) computeAffectedServices(ctx context.Context, producerServiceID string, brokenOps map[string][]domain.DiffChange) ([]domain.AffectedService, error) {
	if len(brokenOps) == 0 {
		return []domain.AffectedService{}, nil
	}
	deps, err := c.store.ListDependencies(ctx, "", producerServiceID)
	if err != nil {
		return nil, err
	}
	if len(deps) == 0 {
		return []domain.AffectedService{}, nil
	}

	type consumerAgg struct {
		ops     map[string]bool
		sources map[string]bool
		calls   int64
		matched bool
	}
	aggs := map[string]*consumerAgg{}

	hasWildcardBreak := len(brokenOps["*"]) > 0

	for _, dep := range deps {
		if dep.Status == domain.DepRejected {
			continue
		}
		var relevantChanges []domain.DiffChange
		if hasWildcardBreak {
			relevantChanges = append(relevantChanges, brokenOps["*"]...)
		}
		if dep.OperationKey == "*" {
			for _, chs := range brokenOps {
				relevantChanges = append(relevantChanges, chs...)
			}
		} else {
			if chs, ok := brokenOps[dep.OperationKey]; ok {
				relevantChanges = append(relevantChanges, chs...)
			}
		}
		if len(relevantChanges) == 0 {
			continue
		}

		// Consumer-driven field filter: if the consumer explicitly declared UsedFields,
		// skip breaking field changes that don't touch any field the consumer uses!
		if len(dep.UsedFields) > 0 && !changesTouchUsedFields(relevantChanges, dep.UsedFields) {
			continue
		}

		agg, ok := aggs[dep.ConsumerServiceID]
		if !ok {
			agg = &consumerAgg{ops: map[string]bool{}, sources: map[string]bool{}}
			aggs[dep.ConsumerServiceID] = agg
		}
		agg.matched = true
		agg.ops[dep.OperationKey] = true
		agg.sources[string(dep.Source)] = true
		agg.calls += dep.CallCount
	}

	out := make([]domain.AffectedService, 0, len(aggs))
	for consumerID, agg := range aggs {
		if !agg.matched {
			continue
		}
		cSvc, err := c.store.GetService(ctx, consumerID)
		if err != nil {
			continue
		}
		ops := mapKeys(agg.ops)
		sources := mapKeys(agg.sources)
		blocking := true
		reason := fmt.Sprintf("Depends on broken operation(s): %s", strings.Join(ops, ", "))
		if agg.calls > 0 {
			reason = fmt.Sprintf("%s (%d observed call(s))", reason, agg.calls)
		}
		out = append(out, domain.AffectedService{
			ServiceID:          cSvc.ID,
			ServiceName:        cSvc.Name,
			OwnerTeamID:        cSvc.OwnerTeamID,
			OwnerTeamName:      cSvc.OwnerTeamName,
			AffectedOperations: ops,
			ObservedCalls:      agg.calls,
			DependencySources:  sources,
			Blocking:           blocking,
			Reason:             reason,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ObservedCalls != out[j].ObservedCalls {
			return out[i].ObservedCalls > out[j].ObservedCalls
		}
		return out[i].ServiceName < out[j].ServiceName
	})
	return out, nil
}

func changesTouchUsedFields(changes []domain.DiffChange, usedFields []string) bool {
	used := map[string]bool{}
	for _, f := range usedFields {
		used[strings.ToLower(strings.TrimSpace(f))] = true
	}
	for _, ch := range changes {
		// Operation-level, auth, SLO, or request-required breaks always affect the consumer.
		if ch.FieldPath == "" || ch.Direction == "operation" || ch.Direction == "auth" || ch.Direction == "slo" || ch.Direction == "request" {
			return true
		}
		fp := strings.ToLower(ch.FieldPath)
		if used[fp] {
			return true
		}
		// Prefix/ancestor match (e.g. consumer uses "user.email" and "user" was removed)
		for u := range used {
			if strings.HasPrefix(u, fp+".") || strings.HasPrefix(fp, u+".") {
				return true
			}
		}
	}
	return false
}

func (c *Coordinator) notifyChangeSet(ctx context.Context, evType string, cs *domain.ChangeSet, summary string) {
	if c.notifier == nil {
		return
	}
	teamIDs := []string{cs.ProposedByTeamID}
	for _, a := range cs.AffectedServices {
		teamIDs = append(teamIDs, a.OwnerTeamID)
	}
	c.notifier.Emit(ctx, notify.Event{
		Type:    evType,
		Service: cs.ServiceName,
		Summary: summary,
		Payload: map[string]any{
			"changeset_id":      cs.ID,
			"service_id":        cs.ServiceID,
			"status":            string(cs.Status),
			"affected_services": len(cs.AffectedServices),
		},
	}, teamIDs)
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

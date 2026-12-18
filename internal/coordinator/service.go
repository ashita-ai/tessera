package coordinator

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// An explicit empty ID expects a new interface without an active revision.
	ExpectedContractID *string `json:"expected_contract_id,omitempty"`
	// Spec-only clients cannot express an intentional SLO removal.
	PreserveGuarantees bool                      `json:"preserve_guarantees,omitempty"`
	InterfaceName      string                    `json:"interface_name"`
	Protocol           domain.Protocol           `json:"protocol"`
	RawSpec            string                    `json:"raw_spec"`
	Version            string                    `json:"version,omitempty"`
	CompatibilityMode  domain.CompatibilityMode  `json:"compatibility_mode,omitempty"`
	Guarantees         *domain.ServiceGuarantees `json:"guarantees,omitempty"`
}

// PublishInput submits one or more interface updates atomically for a service (e.g. a PR).
type PublishInput struct {
	ReviewBuild     bool                  `json:"review_build,omitempty"`
	IncludeEvidence bool                  `json:"include_evidence,omitempty"`
	CheckToken      string                `json:"check_token,omitempty"`
	ServiceID       string                `json:"service_id"`
	Title           string                `json:"title,omitempty"`
	Description     string                `json:"description,omitempty"`
	SourceRef       string                `json:"source_ref,omitempty"` // PR URL, branch, or commit SHA
	CommitSHA       string                `json:"commit_sha,omitempty"`
	Actor           string                `json:"actor,omitempty"`
	ActorType       string                `json:"actor_type,omitempty"` // human | agent | system
	Force           bool                  `json:"force,omitempty"`
	ForceReason     string                `json:"force_reason,omitempty"`
	Interfaces      []InterfaceSubmission `json:"interfaces"`
}

// CheckedInterface records both exact inputs without changing the canonical
// encoding of a previously exported version 1 release receipt.
type CheckedInterface struct {
	ReleaseInterface
	BaselineSourceSHA256 string `json:"baseline_source_sha256,omitempty"`
}

// CheckResult is the dry-run compatibility + live-traffic blast-radius verdict (used by PR gates & MCP).
type CheckResult struct {
	ReviewedCommit    string            `json:"reviewed_commit,omitempty"`
	BreakingCoverage  *BreakingCoverage `json:"breaking_coverage,omitempty"`
	baselineSources   map[string]string
	CheckedInterfaces []CheckedInterface       `json:"checked_interfaces,omitempty"`
	baselineIDs       map[string]string        // interface name to active contract at the decision, before publication
	Evidence          *ReleaseEvidence         `json:"evidence,omitempty"`
	CheckToken        string                   `json:"check_token"`
	MissingBaselines  []string                 `json:"missing_baselines,omitempty"`
	CoverageGaps      []string                 `json:"coverage_gaps,omitempty"`
	ServiceID         string                   `json:"service_id"`
	ServiceName       string                   `json:"service_name"`
	SafeToShip        bool                     `json:"safe_to_ship"`
	RequiresProposal  bool                     `json:"requires_proposal"`
	ChangeType        domain.ChangeType        `json:"change_type"`
	Changes           []domain.InterfaceChange `json:"changes"`
	AffectedServices  []domain.AffectedService `json:"affected_services"`
	Summary           string                   `json:"summary"`
}

// PublishResult reports whether the submission auto-published contracts or opened a blocking ChangeSet.
type PublishResult struct {
	Receipt          *ReceiptRef              `json:"receipt,omitempty"`
	Action           string                   `json:"action"` // "published", "proposal_created", "proposal_existing", "no_change", "force_published"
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

func readSnapshot[T any](ctx context.Context, c *Coordinator, read func(*Coordinator) (*T, error)) (*T, error) {
	var result *T
	err := c.store.WithSnapshot(ctx, func(st store.Store) error {
		snapshot := *c
		snapshot.store = st
		var err error
		result, err = read(&snapshot)
		return err
	})
	return result, err
}

// Check runs a full dry-run compatibility & live-consumer blast-radius evaluation without mutating state.
func (c *Coordinator) Check(ctx context.Context, in PublishInput) (*CheckResult, error) {
	return readSnapshot(ctx, c, func(snapshot *Coordinator) (*CheckResult, error) {
		svc, err := snapshot.store.GetService(ctx, in.ServiceID)
		if err != nil {
			return nil, err
		}
		result, err := snapshot.check(ctx, svc, in, true)
		if err != nil {
			return nil, err
		}
		// Add the same input identities as the eventual receipt, after
		// computing the token so existing clients can still submit it.
		identities, err := releaseInterfaces(result.Changes, nil, result.baselineIDs)
		if err != nil {
			return nil, err
		}
		for _, id := range identities {
			result.CheckedInterfaces = append(result.CheckedInterfaces, CheckedInterface{ReleaseInterface: id, BaselineSourceSHA256: result.baselineSources[id.Name]})
		}
		if !in.IncludeEvidence {
			result.Evidence = nil
		}
		return result, nil
	})
}

func (c *Coordinator) check(ctx context.Context, svc *domain.Service, in PublishInput, issueToken bool) (*CheckResult, error) {
	if in.ReviewBuild && !domain.FullGitCommit(in.CommitSHA) {
		return nil, domain.InvalidInput("review_build requires a full lowercase Git commit_sha")
	}
	if len(in.Interfaces) == 0 {
		return nil, domain.InvalidInput("at least one interface submission is required")
	}
	overallChangeType := domain.ChangePatch
	hasBreaking := false
	seen := map[string]bool{}
	var interfaceChanges []domain.InterfaceChange
	var missingBaselines []string
	var unreadable []string
	var inputs []checkedInput
	proposed := proposedOperations{}
	baselineIDs := map[string]string{}
	baselineSources := map[string]string{}

	for _, sub := range in.Interfaces {
		sub.InterfaceName = strings.TrimSpace(sub.InterfaceName)
		if sub.InterfaceName == "" {
			return nil, domain.InvalidInput("interface_name is required")
		}
		if seen[sub.InterfaceName] {
			return nil, domain.InvalidInput(fmt.Sprintf("duplicate interface %q", sub.InterfaceName))
		}
		seen[sub.InterfaceName] = true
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

		existingIface, activeContract, err := c.baseline(ctx, svc.ID, sub.InterfaceName)
		if err != nil {
			return nil, err
		}
		baselineIDs[sub.InterfaceName] = activeID(activeContract)
		if sub.ExpectedContractID != nil && *sub.ExpectedContractID != activeID(activeContract) {
			return nil, domain.Conflict("CHECK_STALE", fmt.Sprintf("The active contract for %q changed since you opened it. Review the latest version and check your edits again.", sub.InterfaceName))
		}
		if issueToken {
			if activeContract != nil {
				baselineSources[sub.InterfaceName] = checksum([]byte(activeContract.RawSpec))
			}
			inputs = append(inputs, snapshotInput(sub, existingIface, activeContract))
		}
		if existingIface != nil && existingIface.Protocol != sub.Protocol {
			return nil, domain.Conflict("INTERFACE_PROTOCOL_MISMATCH", fmt.Sprintf("%s uses %s. Choose a new interface name for %s", sub.InterfaceName, existingIface.Protocol, sub.Protocol))
		}

		if sub.PreserveGuarantees {
			if sub.Guarantees != nil {
				return nil, domain.InvalidInput("cannot set both guarantees and preserve_guarantees")
			}
			if activeContract != nil {
				sub.Guarantees = activeContract.Guarantees
			}
		}
		mode := sub.CompatibilityMode
		if mode == "" && existingIface != nil {
			mode = existingIface.CompatibilityMode
		}
		if mode == "" {
			mode = domain.CompatBackward
		}

		if !mode.Valid() {
			return nil, domain.InvalidInput(fmt.Sprintf("unsupported compatibility mode %q", mode))
		}
		diffRes, invalid, err := compareTransition(eng, parsed, sub, existingIface, activeContract, mode)
		if err != nil {
			return nil, err
		}
		if in.ReviewBuild {
			if activeContract == nil {
				return nil, domain.InvalidInput("review_build requires an active contract for " + sub.InterfaceName)
			}
			if activeContract.CommitSHA != in.CommitSHA || len(diffRes.Changes) > 0 {
				addBuildReview(diffRes, sub.InterfaceName, in.CommitSHA)
			}
		}
		currentVersion := ""
		if activeContract == nil {
			missingBaselines = append(missingBaselines, sub.InterfaceName)
		} else {
			currentVersion = activeContract.Version
		}
		if invalid {
			unreadable = append(unreadable, sub.InterfaceName)
		}
		proposedVer := sub.Version
		if activeContract != nil && len(diffRes.Changes) == 0 {
			proposedVer = currentVersion
		} else if proposedVer == "" {
			proposedVer = NextVersion(currentVersion, diffRes.ChangeType)
		} else if existingIface != nil && existingIface.SemverMode == domain.SemverEnforce {
			if err := ValidateEnforcedVersion(currentVersion, proposedVer, diffRes.ChangeType); err != nil {
				return nil, err
			}
		}
		// Published versions are immutable, including those no longer active.
		// Reject a collision before opening a review that could never publish.
		if existingIface != nil && (activeContract == nil || len(diffRes.Changes) != 0) {
			_, err := c.store.GetContractByVersion(ctx, existingIface.ID, proposedVer)
			if err == nil {
				if in.CheckToken != "" {
					return nil, domain.Conflict("CHECK_STALE", fmt.Sprintf("Version %q of %s is already published. Check the latest contract and choose an unused version.", proposedVer, sub.InterfaceName))
				}
				return nil, domain.Conflict("CONTRACT_VERSION_EXISTS", fmt.Sprintf("Version %q of %s is already published. Choose an unused version before requesting review.", proposedVer, sub.InterfaceName))
			}
			if !errors.Is(err, domain.ErrNotFound) {
				return nil, err
			}
		}

		if diffRes.IsBreaking {
			hasBreaking = true
			overallChangeType = domain.ChangeMajor
		} else if diffRes.ChangeType == domain.ChangeMinor && overallChangeType == domain.ChangePatch {
			overallChangeType = domain.ChangeMinor
		}

		ifaceID := ""
		if existingIface != nil {
			ifaceID = existingIface.ID
			proposed[ifaceID] = parsed.Operations
		}
		interfaceChanges = append(interfaceChanges, domain.InterfaceChange{
			InterfaceID:       ifaceID,
			CompatibilityMode: mode,
			InterfaceName:     sub.InterfaceName,
			Protocol:          sub.Protocol,
			CurrentVersion:    currentVersion,
			ProposedVersion:   proposedVer,
			RawSpec:           sub.RawSpec,
			Guarantees:        sub.Guarantees,
			Diff:              *diffRes,
		})
	}

	affected, evidence, err := c.computeAffectedServices(ctx, svc.ID, interfaceChanges, nil, proposed)
	if err != nil {
		return nil, err
	}

	blockingCount := 0
	for _, a := range affected {
		if a.Blocking {
			blockingCount++
		}
	}

	unknownCallers := c.unknownCallers(hasBreaking, evidence)
	requiresProposal := blockingCount > 0 || unknownCallers || len(evidence.gaps) > 0 || len(unreadable) > 0
	safeToShip := !requiresProposal

	var summary string
	switch {
	case len(unreadable) > 0:
		summary = fmt.Sprintf("Stored contract unreadable for %s. Review the complete replacement before publication.", summarize(unreadable))
	case in.ReviewBuild && !hasBreaking && len(changedInterfaces(interfaceChanges)) == 0:
		summary = "The submitted build and contracts are already active. No new review will open. Verify the existing receipt before deployment."
	case in.ReviewBuild && !hasBreaking && blockingCount == 0:
		summary = "No applicable release condition requires consumer approval for this build. Verify expected agreements before deployment."
	case in.ReviewBuild && !hasBreaking:
		summary = fmt.Sprintf("Implementation review for %s requires approval from %d consumer(s). Test behavior against this exact build.", svc.Name, blockingCount)
	case !hasBreaking && blockingCount > 0:
		summary = fmt.Sprintf("Compatible update to %s. Release conditions require approval from %d consumer(s).", svc.Name, blockingCount)
	case !hasBreaking && len(missingBaselines) > 0:
		summary = fmt.Sprintf("No active baseline for %s on %s. Verify the environment and interface before the first publication.", summarize(missingBaselines), svc.Name)
	case !hasBreaking:
		summary = fmt.Sprintf("Compatible update to %s (%d interface(s)) — safe to auto-publish", svc.Name, len(interfaceChanges))
	case len(evidence.gaps) > 0:
		summary = fmt.Sprintf("Breaking change on %s. Observed calls have no known consumer for %s. Identify callers before publication.", svc.Name, summarize(evidence.gaps))
	case requiresProposal && blockingCount == 0:
		summary = fmt.Sprintf("Breaking change on %s. No known callers. Verify consumers and resubmit, or force-publish with a reason after review", svc.Name)
	case blockingCount == 0:
		summary = fmt.Sprintf("Breaking change on %s. No known consumer matches. Verify dependency coverage before publishing", svc.Name)
	default:
		summary = fmt.Sprintf("Breaking change on %s impacts %d downstream service(s) — requires atomic ChangeSet approval", svc.Name, blockingCount)
	}

	if hasBreaking && len(missingBaselines) > 0 {
		summary = strings.TrimSuffix(summary, ".") + ". No active baseline for " + summarize(missingBaselines) + "."
	}

	result := &CheckResult{
		baselineIDs:      baselineIDs,
		baselineSources:  baselineSources,
		MissingBaselines: missingBaselines,
		CoverageGaps:     evidence.gaps,
		ServiceID:        svc.ID,
		ServiceName:      svc.Name,
		SafeToShip:       safeToShip,
		RequiresProposal: requiresProposal,
		ChangeType:       overallChangeType,
		Changes:          interfaceChanges,
		AffectedServices: affected,
		Summary:          summary,
	}
	if in.ReviewBuild {
		result.ReviewedCommit = in.CommitSHA
	}
	if issueToken {
		token, err := checkToken(*result, svc, in.Force, inputs)
		if err != nil {
			return nil, err
		}
		result.CheckToken = token
	}
	// Keep live samples out of the optimistic token. The approval list,
	// conditions, migration steps and gaps above still bind it.
	evidence.release.HasActiveDependencies = evidence.hasDependencies
	evidence.release.HasObservedTraffic = evidence.hasTraffic
	evidence.release.UnknownCallers = unknownCallers
	evidence.release.UnreadableBaselines = unreadable
	result.Evidence = &evidence.release
	if hasBreaking {
		result.BreakingCoverage = evidence.breaking
	}
	return result, nil
}

const buildReviewCode = "IMPLEMENTATION_REVIEW"

// An implementation can alter behavior on any operation in this interface.
// Preserve the protocol verdict and let indexChanges apply existing conditions.
func addBuildReview(diff *domain.DiffResult, name, commit string) {
	if len(diff.Changes) == 0 {
		diff.ChangeType = domain.ChangePatch
		diff.Summary = "Implementation review requested without a detected contract change"
	}
	diff.Changes = append(diff.Changes, domain.DiffChange{
		Code: buildReviewCode, Severity: domain.SeverityInfo, Path: name, NewValue: commit,
		Message: "The producer requested behavior checks for this commit across the submitted interface.",
	})
	diff.InfoCount++
}

func hasBuildReview(diff domain.DiffResult) bool {
	return slices.ContainsFunc(diff.Changes, func(d domain.DiffChange) bool { return d.Code == buildReviewCode })
}

// compareTransition is shared by submission and the read-only deployment
// check. Only a new submission can reserve a version or issue a check token.
func compareTransition(eng engine.ContractEngine, parsed *engine.ParsedSpec, sub InterfaceSubmission, existingIface *domain.ServiceInterface, activeContract *domain.Contract, mode domain.CompatibilityMode) (*domain.DiffResult, bool, error) {
	var diffRes *domain.DiffResult
	var err error
	unreadable := false
	diffMode := mode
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
			// A stricter parser can strand contracts accepted by an older
			// release. The candidate already parsed above. Only a proven
			// failure on the stored side permits a replacement review.
			if _, oldErr := eng.Parse(activeContract.RawSpec); oldErr == nil {
				return nil, false, fmt.Errorf("diff interface %s: %w", sub.InterfaceName, err)
			}
			unreadable = true
			diffMode = domain.CompatFull
			diffRes = engine.FinalizeDiff(sub.Protocol, diffMode, []domain.DiffChange{{
				Code: "BASELINE_UNREADABLE", Severity: domain.SeverityBreaking, Path: sub.InterfaceName,
				OldValue: activeContract.ID,
				Message:  fmt.Sprintf("Tessera cannot parse the stored %s contract at %s. Review the complete replacement with every caller.", sub.InterfaceName, currentVersion),
			}})
		}
		// Merge SLO / operational guarantee diffs
		if sloChanges := slo.Diff(activeContract.Guarantees, sub.Guarantees, diffMode); len(sloChanges) > 0 {
			allChanges := append(diffRes.Changes, sloChanges...)
			diffRes = engine.FinalizeDiff(sub.Protocol, diffMode, allChanges)
		}
	}

	// Preserve spec-only edits (e.g. API documentation) as patch
	// versions. An unchanged manifest entry should remain a no-op.
	if activeContract != nil && activeContract.SpecHash != parsed.SpecHash && len(diffRes.Changes) == 0 {
		diffRes = engine.FinalizeDiff(sub.Protocol, mode, []domain.DiffChange{{
			Code: "SPEC_UPDATED", Path: sub.InterfaceName, Severity: domain.SeverityInfo,
			Message: "Specification changed without a detected compatibility difference",
		}})
		diffRes.ChangeType = domain.ChangePatch
	}
	if existingIface != nil && existingIface.CompatibilityMode != mode {
		// Keep an explicit policy transition in the review. It applies with
		// the contract and must also invalidate checks on an unchanged spec.
		impact := diffRes.ChangeType
		diffRes = engine.FinalizeDiff(sub.Protocol, diffMode, append(diffRes.Changes, domain.DiffChange{
			Code: "COMPATIBILITY_MODE_CHANGED", Path: sub.InterfaceName, Severity: domain.SeverityInfo,
			OldValue: string(existingIface.CompatibilityMode), NewValue: string(mode),
			Message: fmt.Sprintf("Compatibility mode changes from %s to %s for this and future revisions", existingIface.CompatibilityMode, mode),
		}))
		diffRes.ChangeType = impact
	}
	return diffRes, unreadable, nil
}

func (c *Coordinator) baseline(ctx context.Context, serviceID, name string) (*domain.ServiceInterface, *domain.Contract, error) {
	iface, err := c.store.GetInterfaceByName(ctx, serviceID, name)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	active, err := c.store.GetActiveContract(ctx, iface.ID)
	if errors.Is(err, domain.ErrNotFound) && iface.ActiveContractID == "" {
		return iface, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return iface, active, nil
}

// Publish checks and applies a submission under a producer lock. The notifier
// runs after commit so consumers never see a rolled-back state.
func (c *Coordinator) Publish(ctx context.Context, in PublishInput) (*PublishResult, error) {
	if p, ok := domain.Caller(ctx); ok {
		if in.Force && !p.Admin {
			return nil, domain.ErrForbidden
		}
		in.Actor, in.ActorType = p.Actor(), p.ActorType()
	}
	if in.Force && strings.TrimSpace(in.ForceReason) == "" {
		return nil, domain.InvalidInput("force_reason is required for forced publication")
	}
	var res *PublishResult
	var svc *domain.Service
	err := c.store.WithServiceTx(ctx, in.ServiceID, func(st store.Store) error {
		var err error
		svc, err = st.GetService(ctx, in.ServiceID)
		if err != nil {
			return err
		}
		if err := domain.RequireManager(ctx, svc.OwnerTeamID); err != nil {
			return err
		}
		tx := *c
		tx.store = st
		res, err = tx.publish(ctx, svc, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	if res.Action == "proposal_created" {
		cs := res.ChangeSet
		c.notifyChangeSet(ctx, "changeset.created", cs, fmt.Sprintf("%s — %s", cs.Title, res.Summary))
	} else if c.notifier != nil && len(res.Contracts) > 0 {
		teamIDs := []string{svc.OwnerTeamID}
		for _, a := range res.AffectedServices {
			teamIDs = append(teamIDs, a.OwnerTeamID)
		}
		c.notifier.Emit(ctx, notify.Event{
			Type:    "contract." + res.Action,
			Service: svc.Name,
			Summary: res.Summary,
			Payload: map[string]any{"service_id": svc.ID, "action": res.Action, "contracts": len(res.Contracts)},
		}, teamIDs)
	}
	return res, nil
}

func (c *Coordinator) publish(ctx context.Context, svc *domain.Service, in PublishInput) (*PublishResult, error) {
	// Recompute and compare under the producer lock, before creating a
	// proposal, publishing a revision or treating the submission as a no-op.
	check, err := c.check(ctx, svc, in, in.CheckToken != "")
	if err != nil {
		return nil, err
	}
	if in.CheckToken != "" && in.CheckToken != check.CheckToken {
		return nil, domain.Conflict("CHECK_STALE", "The active contract, submitted edits or affected consumers changed since your check. Review the latest contract and run the check again before publishing.")
	}
	changes := changedInterfaces(check.Changes)
	if len(changes) == 0 {
		return &PublishResult{Action: "no_change", Summary: fmt.Sprintf("No changes detected for %s", svc.Name)}, nil
	}

	actor := in.Actor
	if actor == "" {
		actor = "system"
	}
	actorType := in.ActorType
	if actorType == "" {
		actorType = "human"
	}

	if check.RequiresProposal && !in.Force {
		title := in.Title
		if title == "" {
			title = fmt.Sprintf("Breaking contract update for %s", svc.Name)
			if !slices.ContainsFunc(changes, func(ch domain.InterfaceChange) bool { return ch.Diff.IsBreaking }) {
				title = fmt.Sprintf("Consumer review for %s", svc.Name)
			}
		}
		cs := &domain.ChangeSet{
			ServiceID:        svc.ID,
			ServiceName:      svc.Name,
			Title:            title,
			Description:      in.Description,
			SourceRef:        in.SourceRef,
			CommitSHA:        in.CommitSHA,
			Status:           domain.ChangeSetPending,
			ChangeType:       check.ChangeType,
			ProposedByTeamID: svc.OwnerTeamID,
			ProposedByActor:  actor,
			Changes:          changes,
			AffectedServices: check.AffectedServices,
		}
		existing, err := c.pendingMatch(ctx, cs)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return &PublishResult{Action: "proposal_existing", ChangeSet: existing, AffectedServices: existing.AffectedServices,
				Summary: fmt.Sprintf("Identical ChangeSet %s is already pending", existing.ID)}, nil
		}
		ref, err := c.createReview(ctx, svc, cs, check, actor, actorType, "")
		if err != nil {
			return nil, err
		}
		summary := fmt.Sprintf("Created ChangeSet %s awaiting %d consumer approval(s)", cs.ID, len(cs.AffectedServices))
		if len(cs.AffectedServices) == 0 || len(check.CoverageGaps) > 0 {
			summary = check.Summary
		}
		return &PublishResult{
			Action: "proposal_created", Receipt: ref,
			ChangeSet:        cs,
			AffectedServices: cs.AffectedServices,
			Summary:          summary,
		}, nil
	}

	// Publish all interfaces (either compatible, zero-consumer, or force-published)
	contracts, err := c.publishChanges(ctx, svc, changes, actor, in.CommitSHA)
	if err != nil {
		return nil, err
	}

	action := "published"
	auditAction := "contract.published"
	if in.Force && check.RequiresProposal {
		action = "force_published"
		auditAction = "contract.force_published"
	}

	ref, err := c.recordRelease(ctx, svc, "", in.CommitSHA, check, changes, contracts, &domain.AuditEvent{
		EntityType: "service",
		EntityID:   svc.ID,
		Action:     auditAction,
		Actor:      actor,
		ActorType:  actorType,
		Payload: map[string]any{
			"service":             svc.Name,
			"contracts":           len(contracts),
			"force":               in.Force,
			"force_reason":        in.ForceReason,
			"commit_sha":          in.CommitSHA,
			"compatibility_modes": publishedModes(changes),
			"replaced_baselines":  replacedBaselines(changes),
		},
	})
	if err != nil {
		return nil, err
	}

	return &PublishResult{
		Action: action, Receipt: ref,
		Contracts:        contracts,
		AffectedServices: check.AffectedServices,
		Summary:          fmt.Sprintf("Published %d contract(s) for %s", len(contracts), svc.Name),
	}, nil
}

func replacedBaselines(changes []domain.InterfaceChange) map[string]string {
	ids := make(map[string]string)
	for _, ch := range changes {
		for _, diff := range ch.Diff.Changes {
			if diff.Code == "BASELINE_UNREADABLE" {
				ids[ch.InterfaceName] = diff.OldValue
			}
		}
	}
	return ids
}

func publishedModes(changes []domain.InterfaceChange) map[string]domain.CompatibilityMode {
	modes := make(map[string]domain.CompatibilityMode)
	for _, ch := range changes {
		if ch.CompatibilityMode.Valid() {
			modes[ch.InterfaceName] = ch.CompatibilityMode
		}
	}
	return modes
}

func (c *Coordinator) publishChanges(ctx context.Context, svc *domain.Service, changes []domain.InterfaceChange, actor, commitSHA string) ([]domain.Contract, error) {
	out := make([]domain.Contract, 0, len(changes))
	for _, ch := range changes {
		iface, err := c.store.GetInterfaceByName(ctx, svc.ID, ch.InterfaceName)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
		if iface == nil {
			iface = &domain.ServiceInterface{
				ServiceID:         svc.ID,
				Name:              ch.InterfaceName,
				Protocol:          ch.Protocol,
				CompatibilityMode: ch.CompatibilityMode,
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
		// Legacy pending reviews can omit the mode. Preserve the stored
		// policy for those reviews instead of writing an empty default.
		if ch.CompatibilityMode.Valid() {
			iface.CompatibilityMode = ch.CompatibilityMode
		}
		if err := c.store.UpdateInterface(ctx, iface); err != nil {
			return nil, err
		}
		out = append(out, *contract)
	}
	return out, nil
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

func changedInterfaces(candidates []domain.InterfaceChange) []domain.InterfaceChange {
	// A manifest can include untouched siblings. Publishing them would reuse
	// their current version and abort an otherwise valid update.
	var changes []domain.InterfaceChange
	for _, ch := range candidates {
		if len(ch.Diff.Changes) > 0 || ch.CurrentVersion == "" {
			changes = append(changes, ch)
		}
	}
	return changes
}

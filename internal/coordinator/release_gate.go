package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// ReleaseStatus is a point-in-time check of the registry. It makes no claim
// about deployment state and never changes a historical decision.
type ReleaseStatus struct {
	AgreementDigests   map[string]string `json:"agreement_sha256,omitempty"`
	CallerChanges      *CallerChanges    `json:"caller_changes,omitempty"`
	Receipt            ReceiptRef        `json:"receipt"`
	CheckedAt          time.Time         `json:"checked_at"`
	ContractID         string            `json:"contract_id"`
	ServiceID          string            `json:"service_id"`
	Environment        string            `json:"environment"`
	Decision           string            `json:"decision"`
	Interfaces         int               `json:"interfaces"`
	Current            bool              `json:"current"`
	Reassessed         bool              `json:"reassessed"`
	Required           int               `json:"required"`
	HasObservedTraffic bool              `json:"has_observed_traffic"`
	Holds              []ReleaseHold     `json:"holds"`
}

type ReleaseHold struct {
	Code             string `json:"code"`
	InterfaceID      string `json:"interface_id,omitempty"`
	ActiveContractID string `json:"active_contract_id,omitempty"`
	ConsumerID       string `json:"consumer_id,omitempty"`
	Consumer         string `json:"consumer,omitempty"`
	Operation        string `json:"operation,omitempty"`
	ConditionID      string `json:"condition_id,omitempty"`
	Field            string `json:"field,omitempty"`
	Source           string `json:"source,omitempty"`
	CallSite         string `json:"call_site,omitempty"`
}

func (s *ReleaseStatus) hold(h ReleaseHold) {
	s.Holds = append(s.Holds, h)
}

func (c *Coordinator) ReleaseStatus(ctx context.Context, contract string) (*ReleaseStatus, error) {
	return c.ReleaseStatusFrom(ctx, contract, DeploymentBaselines{})
}

func (c *Coordinator) ReleaseStatusFrom(ctx context.Context, contract string, from DeploymentBaselines, agreementIDs ...string) (*ReleaseStatus, error) {
	return readSnapshot(ctx, c, func(tx *Coordinator) (*ReleaseStatus, error) {
		r, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
		if err != nil {
			return nil, err
		}
		d := r.Document
		if from.Specified() {
			if err := d.CheckBaselines(from); err != nil {
				return nil, domain.Conflict("RELEASE_BASELINE_MISMATCH", err.Error())
			}
		}
		result, err := tx.publicationStatus(ctx, contract, r)
		if err != nil {
			return nil, err
		}
		if result.Reassessed {
			// Once the producer reopens deployment review, the original
			// receipt alone can never clear a later block. This also covers
			// clients predating the rollout flag and every sibling contract.
			review, err := tx.loadRollout(ctx, r.ReceiptRef, "")
			if err != nil {
				return nil, err
			}
			if review != nil {
				result.hold(ReleaseHold{Code: "rollout_required"})
				result.Current = false
			}
		}
		result.AgreementDigests, err = tx.agreementDigests(ctx, d.ServiceID, agreementIDs)
		if err != nil {
			return nil, err
		}
		return result, nil
	})
}

// Check the publication in the caller's snapshot. The caller must also
// account for a separate rollout review, which replaces its approvals.
func (tx *Coordinator) publicationStatus(ctx context.Context, contract string, r *ReleaseReceipt) (*ReleaseStatus, error) {
	d := r.Document
	result := &ReleaseStatus{CheckedAt: time.Now().UTC(), Receipt: r.ReceiptRef, ContractID: contract, ServiceID: d.ServiceID, Environment: d.Environment, Decision: d.Decision, Interfaces: len(d.Interfaces), Holds: []ReleaseHold{}}
	if err := r.Verify(ReleasePolicy{SHA256: r.SHA256, ContractID: contract}); err != nil {
		code := "unverified_publication"
		if d.Decision == "overridden" {
			code = "override"
		}
		result.hold(ReleaseHold{Code: code})
	}
	if err := tx.checkActive(ctx, d, result); err != nil {
		return nil, err
	}
	if len(result.Holds) == 0 {
		if err := tx.reassessRelease(ctx, d, result); err != nil {
			return nil, err
		}
	}
	result.Current = result.Reassessed && len(result.Holds) == 0
	return result, nil
}

func (c *Coordinator) checkActive(ctx context.Context, d ReleaseDocument, s *ReleaseStatus) error {
	svc, err := c.store.GetService(ctx, d.ServiceID)
	if errors.Is(err, domain.ErrNotFound) {
		s.hold(ReleaseHold{Code: "producer_missing"})
		return nil
	}
	if err != nil {
		return err
	}
	if svc.Environment != d.Environment || svc.Name != d.Service {
		s.hold(ReleaseHold{Code: "producer_changed"})
	}
	if svc.OwnerTeamID != d.OwnerTeamID {
		s.hold(ReleaseHold{Code: "producer_transferred"})
	}
	for _, i := range d.Interfaces {
		iface, err := c.store.GetInterface(ctx, i.ID)
		if errors.Is(err, domain.ErrNotFound) {
			s.hold(ReleaseHold{Code: "interface_missing", InterfaceID: i.ID})
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case iface.ActiveContractID != i.ContractID:
			s.hold(ReleaseHold{Code: "superseded", InterfaceID: i.ID, ActiveContractID: iface.ActiveContractID})
		case iface.ServiceID != d.ServiceID || iface.Name != i.Name || iface.Protocol != i.Protocol || iface.CompatibilityMode != i.CompatibilityMode:
			s.hold(ReleaseHold{Code: "interface_changed", InterfaceID: i.ID})
		}
	}
	return nil
}

// Compare the published pair again, using the same engine, policy and
// guarantee handling as a submission. Never compare a release to itself.
func (c *Coordinator) publishedTransition(ctx context.Context, service string, i ReleaseInterface, proposed proposedOperations) (domain.InterfaceChange, *domain.Contract, error) {
	ch := domain.InterfaceChange{InterfaceID: i.ID, InterfaceName: i.Name, Protocol: i.Protocol, CompatibilityMode: i.CompatibilityMode, CurrentVersion: i.BaselineVersion, ProposedVersion: i.Version}
	active, err := c.store.GetContract(ctx, i.ContractID)
	if err != nil {
		return ch, nil, err
	}
	digest := ""
	if active.Guarantees != nil {
		b, err := json.Marshal(active.Guarantees)
		if err != nil {
			return ch, nil, err
		}
		digest = checksum(b)
	}
	if active.Status != domain.ContractActive || active.ServiceID != service || active.InterfaceID != i.ID || active.Version != i.Version || active.Protocol != i.Protocol || checksum([]byte(active.RawSpec)) != i.SourceSHA256 || digest != i.GuaranteesSHA256 {
		return ch, nil, domain.Conflict("RELEASE_MISMATCH", "The active contract differs from the recorded publication.")
	}
	var old *domain.Contract
	var previous *domain.ServiceInterface
	if i.BaselineContractID != "" {
		old, err = c.store.GetContract(ctx, i.BaselineContractID)
		if err != nil {
			return ch, nil, err
		}
		if old.ServiceID != service || old.InterfaceID != i.ID || old.Version != i.BaselineVersion || old.Protocol != i.Protocol {
			return ch, nil, domain.Conflict("RELEASE_MISMATCH", "The published baseline could not be verified.")
		}
		// A contract imported before receipts has no historical mode. Treat
		// that as a possible mode change, retaining interface-wide review.
		previous = &domain.ServiceInterface{}
		prior, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: old.ID})
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return ch, nil, err
		}
		if prior != nil {
			for _, v := range prior.Document.Interfaces {
				if v.ContractID == old.ID {
					previous.CompatibilityMode = v.CompatibilityMode
					break
				}
			}
		}
	}
	eng, err := c.engines.Get(i.Protocol)
	if err != nil {
		return ch, nil, err
	}
	parsed, err := eng.Parse(active.RawSpec)
	if err != nil {
		return ch, nil, domain.Conflict("RELEASE_UNREADABLE", "The current engine could not parse the published contract.")
	}
	sub := InterfaceSubmission{InterfaceName: i.Name, Protocol: i.Protocol, RawSpec: active.RawSpec, Guarantees: active.Guarantees}
	diff, invalid, err := compareTransition(eng, parsed, sub, previous, old, i.CompatibilityMode)
	if err != nil {
		return ch, nil, err
	}
	if invalid {
		return ch, nil, domain.Conflict("RELEASE_UNREADABLE", "The current engine could not parse the prior contract.")
	}
	if i.ReviewBuild {
		addBuildReview(diff, i.Name, active.CommitSHA)
	}
	proposed[i.ID] = parsed.Operations
	ch.Diff = *diff
	return ch, old, nil
}

func (c *Coordinator) reassessRelease(ctx context.Context, d ReleaseDocument, s *ReleaseStatus) error {
	var reviewed []domain.AffectedService
	reviewedDiffs := map[string]domain.DiffResult{}
	if d.ChangeSetID != "" {
		cs, err := c.store.GetChangeSet(ctx, d.ChangeSetID)
		if err != nil {
			return err
		}
		if cs.ServiceID != d.ServiceID || cs.Status != domain.ChangeSetPublished || cs.ForcePublished {
			return domain.Conflict("RELEASE_MISMATCH", "Unable to verify the original review.")
		}
		reviewed = cs.AffectedServices
		for _, ch := range cs.Changes {
			reviewedDiffs[ch.InterfaceName] = ch.Diff
		}
	}
	var changes []domain.InterfaceChange
	before := map[string]*domain.Contract{}
	proposed := proposedOperations{}
	breaking := false
	for _, i := range d.Interfaces {
		change, base, err := c.publishedTransition(ctx, d.ServiceID, i, proposed)
		if err != nil {
			return err
		}
		if i.Breaking != change.Diff.IsBreaking || len(change.Diff.Changes) == 0 || d.ChangeSetID != "" && !sameBreakingChanges(reviewedDiffs[i.Name], change.Diff) {
			s.hold(ReleaseHold{Code: "comparison_changed", InterfaceID: i.ID})
		}
		breaking = breaking || change.Diff.IsBreaking
		changes = append(changes, change)
		before[i.ID] = base
	}
	current, evidence, err := c.computeAffectedServices(ctx, d.ServiceID, changes, before, proposed)
	if err != nil {
		return err
	}
	s.Reassessed = true
	s.CallerChanges = compareCallers(d.Evidence, evidence.release)
	s.CallerChanges.BreakingCoverage = evidence.breaking
	s.HasObservedTraffic = evidence.hasTraffic
	s.Required = len(current)
	for _, op := range evidence.gaps {
		s.hold(ReleaseHold{Code: "unidentified_callers", Operation: op})
	}
	if len(evidence.gaps) == 0 && c.unknownCallers(breaking, evidence) {
		s.hold(ReleaseHold{Code: "unknown_callers"})
	}
	s.compareConsumers(d, reviewed, current, evidence.release.Rows)
	return nil
}

func (s *ReleaseStatus) compareConsumers(d ReleaseDocument, reviewed, current []domain.AffectedService, rows []EvidenceRow) {
	approvals := map[string]Obligation{}
	for _, o := range d.Obligations {
		if o.Satisfied {
			approvals[o.ConsumerID] = o
		}
	}
	previous := map[string]domain.AffectedService{}
	for _, v := range reviewed {
		previous[v.ServiceID] = v
	}
	// Only include contract operation keys from the evidence builder. Raw
	// observations may contain concrete URLs or customer identifiers.
	examples := map[string][]EvidenceRow{}
	for _, row := range rows {
		if row.Disposition == "review_required" || row.Disposition == "release_condition" || row.Disposition == "verify_usage" {
			examples[row.ConsumerID] = append(examples[row.ConsumerID], row)
		}
	}
	seen := map[string]bool{}
	for _, v := range current {
		seen[v.ServiceID] = true
		o, approved := approvals[v.ServiceID]
		earlier, known := previous[v.ServiceID]
		code := ""
		switch {
		case !approved || !known:
			code = "new_consumer"
		case o.OwnerTeamID != v.OwnerTeamID:
			code = "consumer_transferred"
		case !sameRequirements(o.Requirements, v.Requirements):
			code = "conditions_changed"
		case !sameConsumerImpact(earlier, v):
			code = "impact_changed"
		}
		if code != "" {
			h := ReleaseHold{Code: code, ConsumerID: v.ServiceID, Consumer: v.ServiceName}
			switch code {
			case "new_consumer", "conditions_changed":
				if len(v.Requirements) > 0 {
					h.addNewRequirement(o.Requirements, v.Requirements)
				} else if code == "new_consumer" && len(examples[v.ServiceID]) > 0 {
					h.addExample(examples[v.ServiceID][0])
				}
			case "impact_changed":
				h.addNewImpact(earlier, v, examples[v.ServiceID])
			}
			s.hold(h)
		}
	}
	for _, o := range d.Obligations {
		if o.Blocking && !seen[o.ConsumerID] {
			s.hold(ReleaseHold{Code: "scope_removed", ConsumerID: o.ConsumerID, Consumer: o.Consumer})
		}
	}
}

// A new condition may be on a different operation from the one the
// consumer already approved. Never present an unchanged rule as a hold.
func (h *ReleaseHold) addNewRequirement(before, after []domain.ReviewRequirement) {
	byID := make(map[string]domain.ReviewRequirement, len(before))
	for _, req := range before {
		byID[req.ID] = req
	}
	for _, req := range after {
		if !sameRequirement(byID[req.ID], req) {
			h.InterfaceID, h.Operation, h.ConditionID, h.Source = req.InterfaceID, req.Operation, req.ID, string(domain.SourceDeclared)
			return
		}
	}
}

func (h *ReleaseHold) addExample(r EvidenceRow) {
	h.InterfaceID, h.Operation, h.Source, h.CallSite = r.InterfaceID, r.Operation, r.Source, r.CallSite
	if len(r.AffectedFields) > 0 {
		h.Field = r.AffectedFields[0]
	}
}

func (h *ReleaseHold) addNewImpact(before, after domain.AffectedService, rows []EvidenceRow) {
	previous := make(map[domain.MigrationStep]bool, len(before.MigrationSteps))
	for _, step := range before.MigrationSteps {
		previous[stepIdentity(step)] = true
	}
	for _, step := range after.MigrationSteps {
		if previous[stepIdentity(step)] {
			continue
		}
		for _, row := range rows {
			if step.InterfaceName == row.InterfaceName && step.Operation == row.Operation && (step.FieldPath == "" || slices.Contains(row.AffectedFields, step.FieldPath)) {
				h.addExample(row)
				h.Field = step.FieldPath
				return
			}
		}
	}
}

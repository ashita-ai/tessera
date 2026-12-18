package coordinator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/slo"
	"github.com/ashita-ai/tessera/internal/store"
)

// Review presents the immutable proposal alongside current evidence. Only
// pending reviews can conflict. Historical reviews keep their original scope.
type Review struct {
	SupportsReady          bool                    `json:"supports_ready,omitempty"`
	ProposalReceipt        *ReceiptRef             `json:"proposal_receipt,omitempty"`
	PublicationReceipt     *ReceiptRef             `json:"publication_receipt,omitempty"`
	ReplacesChangeSetID    string                  `json:"replaces_changeset_id,omitempty"`
	ReplacementChangeSetID string                  `json:"replacement_changeset_id,omitempty"`
	CoverageGaps           []string                `json:"coverage_gaps,omitempty"`
	ChangeSet              *domain.ChangeSet       `json:"changeset"`
	Acknowledgments        []domain.Acknowledgment `json:"acknowledgments"`
	Conflict               *ReviewConflict         `json:"conflict,omitempty"`
	NextAction             ReviewAction            `json:"next_action"`
}

type ReviewConflict struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Details []ConflictDetail `json:"details,omitempty"`
}

type ConflictDetail struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type baselineChange struct {
	reviewed domain.InterfaceChange
	active   *domain.Contract
}

type assessment struct {
	stale               []baselineChange
	changes             []domain.InterfaceChange // original work, excluding unchanged legacy siblings
	current             *CheckResult             // re-evaluated only on the reviewed baselines
	invalid             string
	producerTransferred bool
}

// Early v2 stored every submitted interface in a pending review, including
// unchanged siblings at their existing version. A blank compatibility mode
// identifies that format. The old engine could also return an empty diff
// for a source-only or guarantee edit, so verify the stored inputs as well.
func unchangedLegacySibling(ch domain.InterfaceChange, active *domain.Contract) bool {
	return ch.CompatibilityMode == "" && active != nil && ch.Protocol == active.Protocol &&
		ch.CurrentVersion != "" && ch.ProposedVersion == ch.CurrentVersion &&
		!ch.Diff.IsBreaking && len(ch.Diff.Changes) == 0 &&
		ch.Diff.BreakingCount == 0 && ch.Diff.WarningCount == 0 && ch.Diff.InfoCount == 0 &&
		strings.TrimSpace(ch.RawSpec) == strings.TrimSpace(active.RawSpec) &&
		reflect.DeepEqual(ch.Guarantees, active.Guarantees)
}

// Keep the stored proposal intact for audit and subsequent baseline checks.
func (a assessment) pendingView(cs *domain.ChangeSet) *domain.ChangeSet {
	if cs.Status != domain.ChangeSetPending || len(a.changes) == len(cs.Changes) {
		return cs
	}
	view := *cs
	view.Changes = a.changes
	return &view
}

// Assess using the same checks for reads and locked writes. The optional
// comparison with historical specs is only needed to explain a stale review.
func (c *Coordinator) assess(ctx context.Context, cs *domain.ChangeSet, issueToken bool) (assessment, error) {
	var a assessment
	if cs.Status != domain.ChangeSetPending {
		return a, domain.Conflict("CHANGESET_NOT_PENDING", fmt.Sprintf("changeset is already %s", cs.Status))
	}
	a.changes = make([]domain.InterfaceChange, 0, len(cs.Changes))
	in := PublishInput{ServiceID: cs.ServiceID, CommitSHA: cs.CommitSHA}
	for _, ch := range cs.Changes {
		in.ReviewBuild = in.ReviewBuild || hasBuildReview(ch.Diff)
		iface, active, err := c.baseline(ctx, cs.ServiceID, ch.InterfaceName)
		if err != nil {
			return a, err
		}
		var id, version string
		if iface != nil {
			id = iface.ID
		}
		if active != nil {
			version = active.Version
		}
		if ch.InterfaceID != id || ch.CurrentVersion != version {
			a.stale = append(a.stale, baselineChange{ch, active})
		} else if unchangedLegacySibling(ch, active) {
			continue
		}
		a.changes = append(a.changes, ch)
		in.Interfaces = append(in.Interfaces, InterfaceSubmission{
			InterfaceName: ch.InterfaceName, Protocol: ch.Protocol, CompatibilityMode: ch.CompatibilityMode,
			RawSpec: ch.RawSpec, Guarantees: ch.Guarantees, Version: ch.ProposedVersion,
			ExpectedContractID: new(activeID(active)),
		})
	}
	// Only filter mixed proposals. Never discard every original entry.
	if len(a.changes) == 0 {
		a.changes = cs.Changes
	}
	if len(a.stale) > 0 {
		return a, nil
	}
	// A newer engine can detect breaks that were absent from the persisted
	// diff. Re-run the same checks as publication, including SLOs and policy,
	// before trusting the original approvals. Keep the stored review immutable.
	svc, err := c.store.GetService(ctx, cs.ServiceID)
	if err != nil {
		return a, err
	}
	// An unowned draft may acquire its first owner during onboarding.
	// An existing team's proposal needs endorsement by its successor.
	a.producerTransferred = cs.ProposedByTeamID != "" && cs.ProposedByTeamID != svc.OwnerTeamID
	check, err := c.check(ctx, svc, in, issueToken)
	if err != nil {
		// Keep rejected drafts readable and withdrawable. Storage failures and
		// concurrent baseline changes must still reach the caller unchanged.
		var problem *domain.AppError
		if errors.Is(err, domain.ErrInvalidInput) || errors.Is(err, domain.ErrUnsupportedProtocol) ||
			(errors.As(err, &problem) && problem.Code == "CONTRACT_VERSION_EXISTS") {
			a.invalid = err.Error()
			return a, nil
		}
		return a, err
	}
	a.current = check
	return a, nil
}

// Compare the actual breaking findings, even when both reviewer sets are
// empty. Editorial changes, nonbreaking diagnostics and order do not reset a
// review. Use the persisted representation to normalize omitted empty scopes.
func sameBreakingChanges(before, after domain.DiffResult) bool {
	var keys [2][]string
	for i, diff := range []domain.DiffResult{before, after} {
		for _, change := range diff.Changes {
			if change.Severity != domain.SeverityBreaking {
				continue
			}
			change.Message, change.Suggestion = "", ""
			key, err := json.Marshal(change)
			if err != nil {
				return false
			}
			keys[i] = append(keys[i], string(key))
		}
		slices.Sort(keys[i])
	}
	return slices.Equal(keys[0], keys[1])
}

func (b baselineChange) versions() string {
	var version string
	if b.active != nil {
		version = b.active.Version
	}
	return versionLabel(b.reviewed.CurrentVersion) + " → " + versionLabel(version)
}

func (a assessment) conflict(cs *domain.ChangeSet) *ReviewConflict {
	if len(a.stale) > 0 {
		first := a.stale[0]
		return &ReviewConflict{Code: "CHANGESET_STALE", Message: fmt.Sprintf("The active contract changed for %s (%s). Preview a rebase against the latest contract or merge the changes manually and resubmit.", first.reviewed.InterfaceName, first.versions())}
	}
	if a.invalid != "" {
		return &ReviewConflict{Code: "CHANGESET_INVALID", Message: "This draft no longer passes validation. Withdraw it and resubmit a corrected proposal. " + a.invalid}
	}
	if a.producerTransferred {
		return &ReviewConflict{Code: "CHANGESET_IMPACT_CHANGED", Message: "The producer changed teams. The current owner must refresh the proposal and collect new approvals."}
	}
	var changed []string
	for i, ch := range a.changes {
		if !sameBreakingChanges(ch.Diff, a.current.Changes[i].Diff) {
			changed = append(changed, ch.InterfaceName)
		}
	}
	if len(changed) > 0 {
		return &ReviewConflict{Code: "CHANGESET_IMPACT_CHANGED", Message: fmt.Sprintf("A fresh check found different breaking changes for %s. Refresh the review to update the diff and collect new approvals.", summarize(changed))}
	}
	if !sameImpact(cs.AffectedServices, a.current.AffectedServices) {
		return &ReviewConflict{Code: "CHANGESET_IMPACT_CHANGED", Message: "The affected consumers, owners or migration steps have changed. Refresh the review to collect new approvals."}
	}
	return nil
}

func (c *Coordinator) GetReview(ctx context.Context, id string) (*Review, error) {
	return readSnapshot(ctx, c, func(snapshot *Coordinator) (*Review, error) {
		r, _, err := snapshot.getReview(ctx, id)
		return r, err
	})
}

func (c *Coordinator) getReview(ctx context.Context, id string) (*Review, *CheckResult, error) {
	cs, err := c.store.GetChangeSet(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	acks, err := c.store.ListAcknowledgments(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	r := &Review{ChangeSet: cs, Acknowledgments: acks}
	// The creation and withdrawal events belong to the same transaction
	// as the replacement. Query each action directly so a long history of
	// responses cannot push the link out of the first page of audit events.
	link := func(action, field string, ref **ReceiptRef) (string, error) {
		events, err := c.store.ListAuditEvents(ctx, store.AuditFilter{
			EntityType: "changeset", EntityID: cs.ID, Action: action, Limit: 1,
		})
		if err != nil || len(events) == 0 {
			return "", err
		}
		if ref != nil {
			*ref = receiptRef(events[0])
		}
		linked, _ := events[0].Payload[field].(string)
		if linked == cs.ID {
			return "", nil
		}
		return linked, nil
	}
	if r.ReplacesChangeSetID, err = link("changeset.created", "replaces_changeset_id", &r.ProposalReceipt); err != nil {
		return nil, nil, err
	}
	if cs.Status == domain.ChangeSetPublished {
		action := "changeset.published"
		if cs.ForcePublished {
			action = "changeset.force_published"
		}
		if _, err = link(action, "", &r.PublicationReceipt); err != nil {
			return nil, nil, err
		}
	}
	if cs.Status == domain.ChangeSetWithdrawn {
		if r.ReplacementChangeSetID, err = link("changeset.withdrawn", "replacement_changeset_id", nil); err != nil {
			return nil, nil, err
		}
	}
	if cs.Status != domain.ChangeSetPending {
		r.NextAction = r.nextAction(nil)
		return r, nil, nil
	}
	a, err := c.assess(ctx, cs, needsProducer(acks, ""))
	if err != nil {
		return nil, nil, err
	}
	if a.current != nil {
		r.CoverageGaps = a.current.CoverageGaps
	}
	r.ChangeSet = a.pendingView(cs)
	r.Conflict = a.conflict(cs)
	r.NextAction = r.nextAction(a.current)
	if err := c.loadProducerOwner(ctx, r); err != nil {
		return nil, nil, err
	}
	if r.Conflict == nil {
		r.SupportsReady = true
		return r, a.current, nil
	}
	if a.current != nil {
		r.Conflict.Details = impactDetails(cs.AffectedServices, a.current.AffectedServices)
		return r, nil, nil
	}
	for _, b := range a.stale {
		summary, err := c.baselineSummary(ctx, b)
		if err != nil {
			return nil, nil, err
		}
		r.Conflict.Details = append(r.Conflict.Details, ConflictDetail{Kind: "baseline", Name: b.reviewed.InterfaceName, Summary: summary})
	}
	return r, nil, nil
}

// Compare reviewed → active, never active → draft. This identifies edits
// that would be overwritten if a producer submitted the draft unchanged.
func (c *Coordinator) baselineSummary(ctx context.Context, b baselineChange) (string, error) {
	label := b.versions()
	ch := b.reviewed
	if b.active == nil || ch.InterfaceID != b.active.InterfaceID || ch.CurrentVersion == "" {
		return label, nil
	}
	prev, err := c.store.GetContractByVersion(ctx, ch.InterfaceID, ch.CurrentVersion)
	if errors.Is(err, domain.ErrNotFound) {
		return label, nil
	}
	if err != nil {
		return "", err
	}
	eng, err := c.engines.Get(ch.Protocol)
	if err != nil {
		return label, nil
	}
	diff, err := eng.Diff(prev.RawSpec, b.active.RawSpec, ch.CompatibilityMode)
	if err != nil {
		return label + ". Compare the published specifications manually.", nil
	}
	var messages []string
	for _, change := range append(diff.Changes, slo.Diff(prev.Guarantees, b.active.Guarantees, ch.CompatibilityMode)...) {
		messages = append(messages, change.Message)
	}
	if len(messages) == 0 {
		return label + ". No structural difference detected. Compare the published versions before resubmitting.", nil
	}
	return label + ". " + summarize(messages), nil
}

func summarize(items []string) string {
	if len(items) > 3 {
		return fmt.Sprintf("%s (+%d more)", strings.Join(items[:3], " · "), len(items)-3)
	}
	return strings.Join(items, " · ")
}

func workSummary(s domain.AffectedService) string {
	if len(s.MigrationSteps) == 0 {
		return summarize(s.AffectedOperations)
	}
	labels := make([]string, 0, len(s.MigrationSteps))
	for _, step := range s.MigrationSteps {
		target := cmp.Or(step.FieldPath, step.Path)
		label := step.InterfaceName + " " + step.Operation
		if step.NeedsUsageCheck {
			label += " (usage unconfirmed)"
		}
		if target != "" && target != step.Operation {
			label += " " + target
		}
		labels = append(labels, label)
	}
	return summarize(slices.Compact(labels))
}

func impactDetails(before, after []domain.AffectedService) []ConflictDetail {
	prior := make(map[string]domain.AffectedService, len(before))
	for _, s := range before {
		prior[s.ServiceID] = s
	}
	var out []ConflictDetail
	for _, s := range after {
		old, ok := prior[s.ServiceID]
		delete(prior, s.ServiceID)
		if !ok {
			out = append(out, ConflictDetail{Kind: "added", Name: s.ServiceName, Summary: workSummary(s)})
			continue
		}
		if sameConsumerImpact(old, s) {
			continue
		}
		var reasons []string
		if !sameRequirements(old.Requirements, s.Requirements) {
			reasons = append(reasons, "Consumer release conditions changed")
		}
		if old.OwnerTeamID != s.OwnerTeamID {
			owner := func(s domain.AffectedService) string { return cmp.Or(s.OwnerTeamName, s.OwnerTeamID, "unassigned") }
			reasons = append(reasons, "Owner "+owner(old)+" → "+owner(s))
		}
		if old.Blocking != s.Blocking {
			reasons = append(reasons, "Approval requirement changed")
		}
		if from, to := workSummary(old), workSummary(s); from != to {
			reasons = append(reasons, from+" → "+to)
		} else if len(reasons) == 0 {
			reasons = append(reasons, "Migration steps changed for "+to)
		}
		out = append(out, ConflictDetail{Kind: "changed", Name: s.ServiceName, Summary: strings.Join(reasons, ". ")})
	}
	for _, s := range prior {
		out = append(out, ConflictDetail{Kind: "removed", Name: s.ServiceName, Summary: workSummary(s)})
	}
	slices.SortFunc(out, func(a, b ConflictDetail) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Summary, b.Summary))
	})
	return out
}

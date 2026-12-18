package coordinator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// RebasePreview is an explicit dry run. A token authorizes no operations by
// itself. It ties a replacement to the exact proposal, edits and impact shown.
type RebasePreview struct {
	Status    string           `json:"status"`
	Summary   string           `json:"summary"`
	Conflicts []RebaseConflict `json:"conflicts,omitempty"`
	Check     *CheckResult     `json:"check,omitempty"`
	Token     string           `json:"rebase_token,omitempty"`
}

type RebaseConflict struct {
	InterfaceName    string            `json:"interface_name"`
	Message          string            `json:"message"`
	ActiveContractID string            `json:"active_contract_id,omitempty"`
	Overlaps         []openapi.Overlap `json:"overlaps,omitempty"`
}

// RebaseChoices are indexed by interface name and then by JSON Pointer.
// Pin each choice to the published version shown to the reviewer.
type RebaseChoices map[string]struct {
	ActiveContractID string            `json:"active_contract_id"`
	Paths            map[string]string `json:"paths"`
}

func (c *Coordinator) PreviewRebase(ctx context.Context, id string, choices RebaseChoices) (*RebasePreview, error) {
	return readSnapshot(ctx, c, func(snapshot *Coordinator) (*RebasePreview, error) {
		cs, err := snapshot.store.GetChangeSet(ctx, id)
		if err != nil {
			return nil, err
		}
		return snapshot.previewRebase(ctx, cs, choices, false)
	})
}

func (c *Coordinator) previewRebase(ctx context.Context, cs *domain.ChangeSet, choices RebaseChoices, includeEvidence bool) (*RebasePreview, error) {
	a, err := c.assess(ctx, cs, false)
	if err != nil {
		return nil, err
	}
	if len(a.stale) == 0 {
		return nil, domain.Conflict("BASELINE_CURRENT", "This review already uses the active contract. If the callers changed, refresh the review instead.")
	}
	for _, ch := range cs.Changes {
		if hasBuildReview(ch.Diff) {
			return nil, domain.Conflict("BUILD_REVIEW_STALE", "Reconcile the implementation with the active baseline in Git. Submit a fresh build review for the resulting commit.")
		}
	}
	stale := make(map[string]baselineChange, len(a.stale))
	for _, b := range a.stale {
		stale[b.reviewed.InterfaceName] = b
	}
	for name, choice := range choices {
		b, ok := stale[name]
		if !ok || b.active == nil || choice.ActiveContractID != b.active.ID {
			return nil, domain.Conflict("REBASE_STALE", "The version used for these choices changed. Preview the rebase again.")
		}
		if len(choice.Paths) == 0 {
			return nil, domain.InvalidInput("a rebase choice must select at least one path")
		}
	}
	in := PublishInput{ServiceID: cs.ServiceID, IncludeEvidence: includeEvidence}
	preview := &RebasePreview{}
	for _, ch := range a.changes {
		sub := InterfaceSubmission{InterfaceName: ch.InterfaceName, Protocol: ch.Protocol, RawSpec: ch.RawSpec, Guarantees: ch.Guarantees, CompatibilityMode: ch.CompatibilityMode, Version: ch.ProposedVersion}
		if b, ok := stale[ch.InterfaceName]; ok {
			issue, err := c.mergeSubmission(ctx, b, &sub, choices[ch.InterfaceName].Paths)
			if err != nil {
				return nil, err
			}
			if issue != nil {
				preview.Conflicts = append(preview.Conflicts, *issue)
				continue
			}
		}
		in.Interfaces = append(in.Interfaces, sub)
	}
	if len(preview.Conflicts) != 0 {
		preview.Status = "conflict"
		preview.Summary = "Reconcile the conflicting edits before resubmitting. The current review is unchanged."
		return preview, nil
	}
	check, err := c.Check(ctx, in)
	if err != nil {
		return nil, err
	}
	preview.Check = check
	switch {
	case len(changedInterfaces(check.Changes)) == 0:
		preview.Status = "already_applied"
		preview.Summary = "The active contracts already include the proposed edits. You can withdraw the old review."
	case !check.RequiresProposal:
		preview.Status = "resubmit"
		preview.Summary = "The merged contracts no longer require a review. Verify the merged specifications and submit them through normal publication."
	default:
		preview.Status = "ready"
		preview.Summary = "A replacement review will use the latest contracts and recalculate versions. The old review will be withdrawn. Approvals do not transfer."
		preview.Token = fmt.Sprintf("%x", sha256.Sum256([]byte(cs.ID+"\x00"+check.CheckToken)))
	}
	return preview, nil
}

// Keep independent edits to the specification and its guarantees. Treat an
// SLO bundle as one unit. Never infer a policy change or change protocol.
func (c *Coordinator) mergeSubmission(ctx context.Context, b baselineChange, sub *InterfaceSubmission, paths map[string]string) (*RebaseConflict, error) {
	ch := b.reviewed
	issue := func(msg string) *RebaseConflict {
		return &RebaseConflict{InterfaceName: ch.InterfaceName, Message: msg}
	}
	active := b.active
	if active == nil || ch.InterfaceID != active.InterfaceID || ch.CurrentVersion == "" || active.Protocol != ch.Protocol {
		return issue("The interface was added, replaced or removed. Compare the full contracts manually."), nil
	}
	original, err := c.store.GetContractByVersion(ctx, ch.InterfaceID, ch.CurrentVersion)
	if errors.Is(err, domain.ErrNotFound) {
		return issue("The reviewed version is unavailable. Compare the full contracts manually."), nil
	}
	if err != nil {
		return nil, err
	}
	iface, err := c.store.GetInterface(ctx, ch.InterfaceID)
	if err != nil {
		return nil, err
	}
	if ch.CompatibilityMode != "" && iface.CompatibilityMode != ch.CompatibilityMode {
		return issue("Confirm the compatibility policy against the active version before resubmitting."), nil
	}
	if reflect.DeepEqual(original.Guarantees, ch.Guarantees) {
		sub.Guarantees = active.Guarantees
	} else if !reflect.DeepEqual(active.Guarantees, original.Guarantees) && !reflect.DeepEqual(active.Guarantees, ch.Guarantees) {
		return issue("Both versions changed the operational guarantees. Reconcile those guarantees manually."), nil
	}
	// Recompute the version against the active contract. Explicit versions of
	// siblings on unchanged baselines stay intact.
	sub.Version = ""
	sub.ExpectedContractID = &active.ID
	if len(paths) > 0 && (ch.Protocol != domain.ProtocolOpenAPI || original.RawSpec == ch.RawSpec || active.RawSpec == ch.RawSpec || original.RawSpec == active.RawSpec) {
		return nil, domain.InvalidInput("no overlapping OpenAPI edits on this interface")
	}
	switch {
	case original.RawSpec == ch.RawSpec || active.RawSpec == ch.RawSpec:
		sub.RawSpec = active.RawSpec
	case original.RawSpec == active.RawSpec:
		sub.RawSpec = ch.RawSpec
	case ch.Protocol == domain.ProtocolOpenAPI:
		merged, overlaps, err := openapi.MergeDocuments(original.RawSpec, active.RawSpec, ch.RawSpec, paths)
		if err != nil {
			return issue("Merge this specification manually. " + err.Error()), nil
		}
		if len(overlaps) > 0 {
			conflict := issue("Both versions changed the same values. Compare these JSON pointers.")
			conflict.Overlaps = overlaps
			conflict.ActiveContractID = active.ID
			return conflict, nil
		}
		// Independent pointers can still contradict one another or leave
		// a dangling reference. Return a conflict with the interface and
		// field before computing a replacement review or issuing a token.
		eng, err := c.engines.Get(ch.Protocol)
		if err != nil {
			return nil, err
		}
		if _, err := eng.Parse(merged); err != nil {
			return issue("Combined edits on " + err.Error()), nil
		}
		sub.RawSpec = merged
	default:
		return issue("Both versions changed this specification. Merge the protocol source manually."), nil
	}
	return nil, nil
}

// RebaseChangeSet can only replace a pending review. It never publishes.
// Rebuild the preview under the producer lock instead of trusting a client
// copy of the merged document, reviewer list or baseline version.
func (c *Coordinator) RebaseChangeSet(ctx context.Context, id, token, actor string, choices RebaseChoices) (*domain.ChangeSet, error) {
	if strings.TrimSpace(token) == "" {
		return nil, domain.InvalidInput("preview the rebase and provide its rebase_token")
	}
	var replacement *domain.ChangeSet
	_, err := c.withPending(ctx, id, "", func(tx *Coordinator, old *domain.ChangeSet) error {
		preview, err := tx.previewRebase(ctx, old, choices, true)
		if err != nil {
			return err
		}
		if preview.Token != token {
			return domain.Conflict("REBASE_STALE", "The merge or its impact changed. Preview the rebase again before replacing the review.")
		}
		check := preview.Check
		// The merge creates a new document. Preserve the PR link, but the
		// submitted commit describes only the original review.
		replacement, err = tx.replaceReview(ctx, old, actor, "", check, changedInterfaces(check.Changes))
		return err
	})
	if err != nil {
		return nil, err
	}
	c.notifyReplacement(ctx, replacement, id)
	return replacement, nil
}

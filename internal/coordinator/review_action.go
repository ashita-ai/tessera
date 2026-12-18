package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// ReviewAction describes one next step, not permission to perform it. Only
// owner_judgment requires a decision. Mechanical work gathers the evidence
// for that decision. A closed review has no outstanding request.
type ReviewAction struct {
	FinalizationToken         string                `json:"finalization_token,omitempty"`
	SignedCheck               *CheckRequest         `json:"signed_check,omitempty"`
	Kind                      string                `json:"kind"`
	Attention                 string                `json:"attention"`
	ServiceID                 string                `json:"service_id,omitempty"`
	ServiceName               string                `json:"service_name,omitempty"`
	OwnerTeamID               string                `json:"owner_team_id,omitempty"`
	OwnerTeamName             string                `json:"owner_team_name,omitempty"`
	Question                  string                `json:"question,omitempty"`
	Verification              string                `json:"verification,omitempty"`
	Step                      *domain.MigrationStep `json:"step,omitempty"`
	OtherOutstandingConsumers int                   `json:"other_outstanding_consumers"`
	Path                      string                `json:"path"`
}

// ProposedByTeamID is historical. Use the live producer owner in the same
// read snapshot. Consumer owners are already present in the fresh assessment.
func (c *Coordinator) loadProducerOwner(ctx context.Context, r *Review) error {
	a := &r.NextAction
	if a.ServiceID != r.ChangeSet.ServiceID {
		return nil
	}
	svc, err := c.store.GetService(ctx, a.ServiceID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	a.OwnerTeamID, a.OwnerTeamName = svc.OwnerTeamID, svc.OwnerTeamName
	return nil
}

func (r *Review) nextAction(check *CheckResult) ReviewAction {
	cs := r.ChangeSet
	a := ReviewAction{Path: "/changesets/" + url.PathEscape(cs.ID)}
	if cs.Status != domain.ChangeSetPending {
		a.Kind, a.Attention = "closed", "none"
		return a
	}
	a.ServiceID, a.ServiceName = cs.ServiceID, cs.ServiceName
	a.Attention = "mechanical"
	// A changed review supersedes the old work list and responses. Do not
	// route any request to a consumer until the proposal is current again.
	if r.Conflict != nil {
		switch r.Conflict.Code {
		case "CHANGESET_STALE":
			a.Kind = "rebase"
			a.Question = "Can the draft be applied without losing changes in the active contract?"
			a.Verification = "Preview a rebase and compare the reviewed and active versions. Resolve overlapping edits before resubmitting."
		case "CHANGESET_IMPACT_CHANGED":
			a.Kind = "refresh"
			a.Question = "Which consumers or migration steps changed since this review opened?"
			a.Verification = "Compare the updated impact with the original proposal before refreshing. A replacement review starts without prior responses."
		default:
			a.Kind = "correct"
			a.Question = "What must change for this draft to pass validation?"
			a.Verification = "Check the reported conflict and dry-run a corrected proposal against the current contract."
		}
		return a
	}

	next, outstanding := outstandingWork(check.AffectedServices, r.Acknowledgments)
	a.OtherOutstandingConsumers = outstanding
	if len(r.CoverageGaps) > 0 || len(check.AffectedServices) == 0 && check.RequiresProposal {
		a.Kind = "trace_callers"
		a.Question = "Which services depend on the breaking changes?"
		if len(r.CoverageGaps) > 0 {
			a.Question = fmt.Sprintf("Which service sent the unattributed calls to %s?", r.CoverageGaps[0])
		}
		a.Verification = "Compare traces with client call sites and declared dependencies. Identify missing callers and recheck this review."
		return a
	}
	if outstanding == 0 {
		if token := finalizationToken(cs, check, r.Acknowledgments); token != "" {
			a.Kind, a.Attention = "finalize", "owner_judgment"
			a.Question = "All required consumers consented. Should the producer publish this revision now?"
			a.Verification = "Check the proposal, consumer responses, signed checks and release plan. Publication requires the producer team's key and this review's finalization token."
			a.FinalizationToken = token
			return a
		}
		a.Kind, a.Attention = "producer_review", "owner_judgment"
		a.Question = "Should this proposal proceed now that no consumer decision is outstanding?"
		a.Verification = "Confirm the affected operations and deployment plan with the recorded evidence. The proposal is still pending."
		return a
	}

	a.OtherOutstandingConsumers--
	return r.consumerAction(a, next)
}

// The producer remains responsible for resolving a reported blocker.
func (r *Review) consumerAction(a ReviewAction, next consumerWork) ReviewAction {
	consumer, step := next.service, next.step
	a.Step = step
	target := "the proposed contract"
	a.Verification = "Test the consumer against the proposed contract and check all affected operations."
	if step != nil {
		target = step.InterfaceName
		if step.Operation != "" && step.Operation != "*" {
			target = step.Operation + " (" + step.InterfaceName + ")"
		}
		if step.FieldPath != "" {
			target = fmt.Sprintf("field %q on %s", step.FieldPath, target)
		}
		if step.Action != "" {
			a.Verification = step.Action
		}
		if step.CallSite != "" {
			a.Verification = "Inspect " + step.CallSite + ". " + a.Verification
		}
	}
	name := cmp.Or(consumer.ServiceName, consumer.ServiceID)
	if next.response == domain.AckBlocked {
		// The consumer already supplied a decision. Return the blocker to
		// the producer instead of asking the same question again.
		a.Kind, a.Attention = "resolve_block", "owner_judgment"
		a.Question = fmt.Sprintf("What change to %s would resolve the blocker reported by %s?", target, name)
		a.Verification = "Check the recorded blocker against the consumer's migration plan. " + a.Verification
		return a
	}
	a.ServiceID, a.ServiceName = consumer.ServiceID, consumer.ServiceName
	a.OwnerTeamID, a.OwnerTeamName = consumer.OwnerTeamID, consumer.OwnerTeamName
	a.SignedCheck = r.checkRequest(consumer)
	switch {
	case step != nil && step.NeedsUsageCheck:
		a.Kind = "verify_usage"
		a.Question = fmt.Sprintf("Does %s use %s?", name, target)
		a.Verification = fmt.Sprintf("Search the consumer's call sites and traces for %s. A service link alone cannot confirm usage.", target)
	case a.SignedCheck != nil:
		a.Kind = "verify_signed_check"
		a.Question = fmt.Sprintf("Which signed checks cover %s for %s?", target, name)
		a.Verification = "Run the consumer tests against the entire proposal. Check the report and signature for each required key before the owner approves."
	case next.response == domain.AckMigrating:
		a.Kind = "verify_migration"
		a.Question = fmt.Sprintf("Has %s completed its recorded migration for %s?", name, target)
	default:
		a.Kind, a.Attention = "consumer_review", "owner_judgment"
		a.Question = fmt.Sprintf("Can %s safely run with the proposed change to %s?", name, target)
		if len(consumer.MigrationSteps) > 1 {
			a.Verification += " Verify the remaining migration steps before responding."
		}
	}
	return a
}

type consumerWork struct {
	service  *domain.AffectedService
	step     *domain.MigrationStep
	response domain.AckResponse
}

func workFor(s *domain.AffectedService, response domain.AckResponse) consumerWork {
	item := consumerWork{service: s, response: response}
	if len(s.MigrationSteps) > 0 {
		idx := slices.IndexFunc(s.MigrationSteps, func(step domain.MigrationStep) bool { return step.NeedsUsageCheck })
		item.step = &s.MigrationSteps[max(0, idx)]
	}
	return item
}

func (w consumerWork) priority() int {
	switch {
	case w.response == domain.AckBlocked:
		return 0
	case w.step != nil && w.step.NeedsUsageCheck:
		return 1
	case w.response == domain.AckMigrating:
		return 2
	default:
		return 3
	}
}

// Preserve the assessment's ordering by observed calls within each
// priority. Only one response per consumer is current.
func outstandingWork(services []domain.AffectedService, acks []domain.Acknowledgment) (consumerWork, int) {
	responses := make(map[string]domain.AckResponse, len(acks))
	for _, ack := range acks {
		responses[ack.ConsumerServiceID] = ack.Response
	}
	var next consumerWork
	count := 0
	for i := range services {
		s := &services[i]
		response := responses[s.ServiceID]
		if !s.Blocking || response.Consents() {
			continue
		}
		count++
		item := workFor(s, response)
		if next.service == nil || item.priority() < next.priority() {
			next = item
		}
	}
	return next, count
}

// CheckRequest contains only public inputs. The consumer's CI job keeps
// its signing key and actual test results outside Tessera.
type CheckRequest struct {
	Proposal           *ReceiptRef `json:"proposal"`
	PreviousResponseID string      `json:"previous_response_id"`
	VerificationKeys   []string    `json:"verification_keys"`
}

func (r *Review) checkRequest(consumer *domain.AffectedService) *CheckRequest {
	var keys []string
	for _, condition := range consumer.Requirements {
		if condition.Trigger.Signed() {
			keys = append(keys, condition.VerificationKey)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	req := &CheckRequest{Proposal: r.ProposalReceipt, PreviousResponseID: "none", VerificationKeys: slices.Compact(keys)}
	for _, ack := range r.Acknowledgments {
		if ack.ConsumerServiceID == consumer.ServiceID {
			req.PreviousResponseID = ack.ID
			break
		}
	}
	return req
}

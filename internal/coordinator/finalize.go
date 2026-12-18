package coordinator

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A consumer can replace its own readiness decision. No other consumer can
// turn that decision into permission for automatic publication.
func needsProducer(acks []domain.Acknowledgment, replacing string) bool {
	return slices.ContainsFunc(acks, func(a domain.Acknowledgment) bool {
		return a.ConsumerServiceID != replacing && a.Response == domain.AckReady
	})
}

// finalizationToken pins the producer's decision to this proposal, the
// current compatibility check and every response, including replacements
// that reach the same verdict. Traffic samples and row ordering may vary.
// A proposal without a ready consumer cannot use this path as an override.
func finalizationToken(cs *domain.ChangeSet, check *CheckResult, acks []domain.Acknowledgment) string {
	if check == nil || check.CheckToken == "" || len(check.CoverageGaps) > 0 {
		return ""
	}
	held := false
	for _, o := range obligations(check.AffectedServices, acks) {
		if o.Blocking && (!o.Satisfied || o.ResponseID == "") {
			return ""
		}
		held = held || o.Blocking && o.Response == domain.AckReady
	}
	if !held {
		return ""
	}
	ids := make([]string, len(acks))
	for i := range acks {
		ids[i] = acks[i].ID
	}
	slices.Sort(ids)
	b, _ := json.Marshal(struct {
		ChangeSet, Commit, Check string
		Responses                []string
	}{cs.ID, cs.CommitSHA, check.CheckToken, ids})
	return checksum(b)
}

// Finalize publishes an agreed proposal only after a fresh check under the
// producer lock. The token is a precondition, never a credential.
func (c *Coordinator) Finalize(ctx context.Context, id, token, actor string) (ResponseResult, error) {
	if _, err := hex.DecodeString(token); len(token) != 64 || err != nil || strings.ToLower(token) != token {
		return ResponseResult{}, domain.InvalidInput("provide the finalization_token from the current producer review")
	}
	if p, ok := domain.Caller(ctx); ok {
		actor = p.Actor()
	}
	return c.resolve(ctx, id, actor, resolution{finalization: token})
}

func (c *Coordinator) confirmFinalization(ctx context.Context, cs *domain.ChangeSet, check *CheckResult, token string) error {
	svc, err := c.store.GetService(ctx, cs.ServiceID)
	if err != nil {
		return err
	}
	if p, ok := domain.Caller(ctx); ok && (svc.OwnerTeamID == "" || p.TeamID != svc.OwnerTeamID) {
		return &domain.AppError{Err: domain.ErrForbidden, Code: "PRODUCER_OWNER_REQUIRED", Message: "Only the current producer team can finalize this proposal."}
	}
	acks, err := c.store.ListAcknowledgments(ctx, cs.ID)
	if err != nil {
		return err
	}
	if token != finalizationToken(cs, check, acks) {
		return domain.Conflict("FINALIZATION_STALE", "Review the current proposal, responses and coverage. Publication requires every required consumer's consent and a current finalization token.")
	}
	return nil
}

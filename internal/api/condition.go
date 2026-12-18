package api

import (
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func (s *Server) handleAgreement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	agreement, err := s.coordinator.Agreement(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agreement)
}

// Keep condition edits separate from ordinary declaration upserts. A client
// syncing projections must never implicitly opt a consumer in or out.
func (s *Server) handleReleaseCondition(w http.ResponseWriter, r *http.Request) {
	var in struct {
		VerificationKey     string                `json:"verification_key"`
		ExpectedConditionID string                `json:"expected_condition_id"`
		ExpectedUpdatedAt   string                `json:"expected_updated_at"`
		Trigger             domain.ReleaseTrigger `json:"trigger"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	expected, err := declarationTime(in.ExpectedUpdatedAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.Trigger != "off" && !in.Trigger.Valid() {
		writeErr(w, domain.InvalidInput("choose operation_change, interface_change, signed_operation_change, signed_interface_change or off"))
		return
	}

	if in.Trigger.Signed() {
		if domain.VerificationKey(in.VerificationKey) == nil {
			writeErr(w, domain.InvalidInput("signed review requires a base64 Ed25519 verification_key"))
			return
		}
	} else if in.VerificationKey != "" {
		writeErr(w, domain.InvalidInput("verification_key requires a signed review trigger"))
		return
	}

	ctx := r.Context()
	id := r.PathValue("id")
	dep, err := s.store.GetDependency(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	err = s.store.WithServiceTx(ctx, dep.ProducerServiceID, func(st store.Store) error {
		current, err := st.GetDependency(ctx, id)
		if err != nil {
			return err
		}
		if err := authorizeDeclaration(ctx, st, current.ConsumerServiceID); err != nil {
			return err
		}
		if current.Source != domain.SourceDeclared || current.InterfaceID == "" || current.OperationKey == "*" {
			return domain.InvalidInput("use an exact declared dependency with interface_id and operation_key")
		}
		if !current.UpdatedAt.Equal(expected) {
			return domain.Conflict("DECLARATION_STALE", "The declaration changed. Review it before setting a release condition.")
		}
		before := current.ReleaseCondition
		mismatch := in.ExpectedConditionID != "" && (before == nil || before.ID != in.ExpectedConditionID)
		missing := before != nil && before.Trigger.Signed() && in.ExpectedConditionID == ""
		if mismatch || missing {
			return domain.Conflict("CONDITION_STALE", "Read the current condition and supply its exact expected_condition_id before replacing or removing a signed rule.")
		}
		var next *domain.ReleaseCondition
		if in.Trigger != "off" {
			// Unlike a declaration, a release condition requires a published
			// anchor. Retired operations still allow explicit removal.
			summaries, err := st.ActiveContractSummaries(ctx, []string{current.ProducerServiceID})
			if err != nil {
				return err
			}
			found := slices.ContainsFunc(summaries[current.ProducerServiceID], func(c store.ActiveContractSummary) bool {
				return c.InterfaceID == current.InterfaceID && slices.Contains(c.OperationKeys, current.OperationKey)
			})
			if !found || current.Status != domain.DepActive {
				return domain.InvalidInput("choose an active declaration on an operation in the published contract")
			}
			next = &domain.ReleaseCondition{ID: uuid.NewString(), Trigger: in.Trigger, VerificationKey: in.VerificationKey}
		}
		if before == nil && next == nil || before != nil && next != nil && before.Trigger == next.Trigger && before.VerificationKey == next.VerificationKey {
			dep = current
			return nil
		}
		dep, err = st.SetReleaseCondition(ctx, id, expected, next)
		if err != nil {
			return err
		}
		return st.AppendAuditEvent(ctx, &domain.AuditEvent{
			EntityType: "dependency", EntityID: id, Action: "dependency.release_condition_changed", Actor: "api", ActorType: "human",
			Payload: map[string]any{
				"consumer_service_id": current.ConsumerServiceID, "producer_service_id": current.ProducerServiceID,
				"interface_id": current.InterfaceID, "operation_key": current.OperationKey,
				"previous": before, "release_condition": next, "updated_at": dep.UpdatedAt,
			},
		})
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	dep.ClearUnobservedMetrics()
	writeJSON(w, http.StatusOK, dep)
}

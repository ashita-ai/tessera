package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
)

func (s *Server) handleListDependencies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	deps, err := s.store.ListDependencies(r.Context(), q.Get("consumer_service_id"), q.Get("producer_service_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dependencies": deps})
}

// A declaration can narrow the scope of an inferred dependency. Once there
// is a contract, a typo must not silently opt a caller out of every review.
func resolveDeclaredOperation(ctx context.Context, st store.Store, dep *domain.ServiceDependency, promote bool) error {
	key := dep.OperationKey
	if key == "*" {
		return nil
	}
	interfaces, err := st.ListInterfacesByService(ctx, dep.ProducerServiceID)
	if err != nil {
		return err
	}
	routes := make(map[string]domain.Operation)
	for _, iface := range interfaces {
		if iface.ActiveContractID == "" || (dep.InterfaceID != "" && iface.ID != dep.InterfaceID) {
			continue
		}
		active, err := st.GetContract(ctx, iface.ActiveContractID)
		if err != nil {
			return err
		}
		for _, op := range active.Operations {
			routes[op.Key] = op
			if op.Key == key {
				return nil
			}
		}
	}
	// Telemetry can contain a concrete request path. Store the contract key
	// so future field and route changes find the declaration.
	if promote {
		matched, ambiguous := topology.MatchContractRoute(key, routes)
		if ambiguous {
			return domain.InvalidInput("multiple routes match this call. Choose the interface and operation on the calling service")
		}
		if matched != "" {
			dep.OperationKey = matched
			return nil
		}
	}
	if len(routes) > 0 {
		return domain.InvalidInput("unknown operation_key. Choose an operation from the producer's active contract or use * for all operations")
	}
	return nil
}

func (s *Server) handleUpsertDependency(w http.ResponseWriter, r *http.Request) {
	s.writeDependency(w, r, false)
}

func (s *Server) handlePromoteEdge(w http.ResponseWriter, r *http.Request) {
	s.writeDependency(w, r, true)
}

func (s *Server) writeDependency(w http.ResponseWriter, r *http.Request, promote bool) {
	var in struct {
		ExpectedUpdatedAt *string                 `json:"expected_updated_at"`
		ConsumerServiceID string                  `json:"consumer_service_id"`
		ProducerServiceID string                  `json:"producer_service_id"`
		InterfaceID       string                  `json:"interface_id"`
		OperationKey      string                  `json:"operation_key"`
		UsedFields        []string                `json:"used_fields"`
		Source            domain.DependencySource `json:"source"`
		PinnedVersion     string                  `json:"pinned_version"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if promote {
		if in.Source != "" && in.Source != domain.SourceDeclared || in.ExpectedUpdatedAt != nil && *in.ExpectedUpdatedAt != "" {
			writeErr(w, domain.InvalidInput("promotion only creates declarations. Edit an existing declaration via /api/v1/dependencies"))
			return
		}
		in.ExpectedUpdatedAt = new(string)
	}
	if strings.TrimSpace(in.ConsumerServiceID) == "" || strings.TrimSpace(in.ProducerServiceID) == "" {
		writeErr(w, domain.InvalidInput("consumer_service_id and producer_service_id are required"))
		return
	}
	in.OperationKey = strings.TrimSpace(in.OperationKey)
	if in.OperationKey == "" {
		in.OperationKey = "*"
	}
	for i, field := range in.UsedFields {
		in.UsedFields[i] = strings.TrimSpace(field)
		if in.UsedFields[i] == "" {
			writeErr(w, domain.InvalidInput("used_fields cannot contain blank entries. Send [] to include all fields"))
			return
		}
	}
	cSvc, err := s.resolveService(r, in.ConsumerServiceID)
	if err != nil {
		writeErr(w, err)
		return
	}
	pSvc, err := s.resolveService(r, in.ProducerServiceID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.InterfaceID != "" {
		iface, err := s.store.GetInterface(r.Context(), in.InterfaceID)
		if err != nil {
			writeErr(w, err)
			return
		}
		if iface.ServiceID != pSvc.ID {
			writeErr(w, domain.InvalidInput("interface_id must belong to the producer"))
			return
		}
	}
	dep := &domain.ServiceDependency{
		ConsumerServiceID: cSvc.ID,
		ProducerServiceID: pSvc.ID,
		InterfaceID:       in.InterfaceID,
		OperationKey:      in.OperationKey,
		UsedFields:        in.UsedFields,
		Source:            in.Source,
		PinnedVersion:     in.PinnedVersion,
		Confidence:        1.0,
	}
	ctx := r.Context()
	switch in.Source {
	case "", domain.SourceDeclared:
		// Validate against the same active contract that will govern the
		// declaration. A concurrent publisher takes this producer lock too.
		err = s.store.WithServiceTx(ctx, pSvc.ID, func(st store.Store) error {
			if err := resolveDeclaredOperation(ctx, st, dep, promote); err != nil {
				return err
			}
			if err := saveDeclaration(ctx, st, dep, in.ExpectedUpdatedAt); err != nil {
				return err
			}
			action := "dependency.declared"
			if promote {
				action = "dependency.promoted"
			}
			return auditDeclaration(r, st, dep, action, cSvc.Name, pSvc.Name)
		})
	case domain.SourceOTLP, domain.SourceStatic:
		// Discovery can see operations before a producer publishes them.
		if in.ExpectedUpdatedAt != nil {
			err = domain.InvalidInput("only declared dependencies support expected_updated_at")
		} else {
			err = s.store.UpsertDependency(ctx, dep)
		}
	default:
		err = domain.InvalidInput("source must be declared, otlp or static")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, dep)
}

func saveDeclaration(ctx context.Context, st store.Store, dep *domain.ServiceDependency, guard *string) error {
	if guard == nil {
		return st.UpsertDependency(ctx, dep)
	}
	if *guard == "" {
		return st.SaveDeclaration(ctx, dep, time.Time{})
	}
	expected, err := declarationTime(*guard)
	if err != nil {
		return err
	}
	return st.SaveDeclaration(ctx, dep, expected)
}

func declarationTime(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || t.IsZero() {
		return time.Time{}, domain.InvalidInput("expected_updated_at must be the declaration timestamp")
	}
	return t, nil
}

func auditDeclaration(r *http.Request, st store.Store, dep *domain.ServiceDependency, action, consumer, producer string) error {
	actor := "api"
	if key, ok := r.Context().Value(authCtxKey{}).(*domain.APIKey); ok {
		actor = "api-key/" + key.ID
	}
	return st.AppendAuditEvent(r.Context(), &domain.AuditEvent{
		EntityType: "dependency", EntityID: dep.ID, Action: action, Actor: actor, ActorType: "human",
		Payload: map[string]any{
			"consumer_service_id": dep.ConsumerServiceID,
			"consumer_service":    consumer,
			"producer_service_id": dep.ProducerServiceID,
			"producer_service":    producer,
			"interface_id":        dep.InterfaceID,
			"operation_key":       dep.OperationKey,
			"used_fields":         dep.UsedFields,
			"pinned_version":      dep.PinnedVersion,
			"updated_at":          dep.UpdatedAt,
		},
	})
}

func (s *Server) handleDeleteDependency(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	dep, err := s.store.GetDependency(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["expected_updated_at"]) > 1 {
		writeErr(w, domain.InvalidInput("invalid dependency deletion query"))
		return
	}
	var expected time.Time
	if query.Has("expected_updated_at") {
		expected, err = declarationTime(query.Get("expected_updated_at"))
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	err = s.store.WithServiceTx(ctx, dep.ProducerServiceID, func(st store.Store) error {
		// Re-read under the same producer lock as edits and publication.
		current, err := st.GetDependency(ctx, id)
		if err != nil {
			return err
		}
		if !expected.IsZero() && !expected.Equal(current.UpdatedAt) {
			return domain.Conflict("DECLARATION_STALE", "The dependency changed. Review the latest version before deleting it.")
		}
		if err := st.DeleteDependency(ctx, id); err != nil {
			return err
		}
		if current.Source != domain.SourceDeclared {
			return nil
		}
		return auditDeclaration(r, st, current, "dependency.deleted", "", "")
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

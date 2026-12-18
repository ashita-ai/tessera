package api

import (
	"net/http"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
)

// Keep the dependency field names readable by the local client's existing
// decoder. Omit raw trace paths, verification keys and operational metadata.
type impactDependency struct {
	Consumer   string                  `json:"consumer_service_name"`
	Operation  string                  `json:"operation_key"`
	ContractOp string                  `json:"contract_operation_key,omitempty"`
	Source     domain.DependencySource `json:"source"`
	Status     domain.DependencyStatus `json:"status"`
	Interface  string                  `json:"interface_id,omitempty"`
	Name       string                  `json:"interface_name,omitempty"`
	Site       string                  `json:"call_site,omitempty"`
	Fields     []string                `json:"used_fields,omitempty"`
	Calls      int64                   `json:"call_count,omitempty"`
	Condition  *conditionRef           `json:"release_condition,omitempty"`
}

type conditionRef struct {
	ID      string                `json:"id"`
	Trigger domain.ReleaseTrigger `json:"trigger"`
}

type activeOperations struct {
	Interface string   `json:"interface_id"`
	Contract  string   `json:"active_contract_id"`
	Keys      []string `json:"operation_keys"`
}

type impactView struct {
	Producer string              `json:"producer_service_id"`
	Rows     []impactDependency  `json:"dependencies"`
	Active   *[]activeOperations `json:"active_interfaces,omitempty"`
}

// Plans resolve the operation locally, including in deployments where
// agents may only disclose the producer name to the shared server.
func (s *Server) handleImpactView(w http.ResponseWriter, r *http.Request, plan bool) {
	q := r.URL.Query()
	id := q.Get("producer_service_id")
	if id == "" || len(q["producer_service_id"]) != 1 || q.Has("consumer_service_id") {
		writeErr(w, domain.InvalidInput("provide one producer_service_id without consumer_service_id"))
		return
	}
	view := impactView{Producer: id}
	ctx := r.Context()
	err := s.store.WithSnapshot(ctx, func(tx store.Store) error {
		deps, err := tx.ListDependencies(ctx, "", id)
		if err != nil {
			return err
		}
		var contracts map[string][]store.ActiveContractSummary
		if plan || slices.ContainsFunc(deps, func(d domain.ServiceDependency) bool { return d.Source == domain.SourceOTLP }) {
			contracts, err = tx.ActiveContractSummaries(ctx, []string{id})
			if err != nil {
				return err
			}
			topology.ResolveObservedOperations(deps, contracts[id])
		}
		if plan {
			active := make([]activeOperations, 0, len(contracts[id]))
			for _, c := range contracts[id] {
				active = append(active, activeOperations{Interface: c.InterfaceID, Contract: c.ContractID, Keys: c.OperationKeys})
			}
			view.Active = &active
		}
		view.Rows = make([]impactDependency, 0, len(deps))
		for _, dep := range deps {
			if dep.Status == domain.DepRejected {
				continue
			}
			row := impactDependency{Consumer: dep.ConsumerServiceName, Operation: dep.OperationKey, Source: dep.Source, Status: dep.Status,
				Interface: dep.InterfaceID, Name: dep.InterfaceName}
			switch dep.Source {
			case domain.SourceOTLP:
				row.Calls = dep.CallCount
				row.Operation = dep.ContractOperationKey
				if row.Operation == "" {
					row.Operation = "*"
				}
				row.ContractOp = dep.ContractOperationKey
			case domain.SourceDeclared:
				row.Site, row.Fields = dep.CallSite, dep.UsedFields
				if rule := dep.ReleaseCondition; dep.Status == domain.DepActive && rule != nil {
					row.Condition = &conditionRef{ID: rule.ID, Trigger: rule.Trigger}
				}
			case domain.SourceStatic:
				row.Site = dep.CallSite
			default:
				continue
			}
			view.Rows = append(view.Rows, row)
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

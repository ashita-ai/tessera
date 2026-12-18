package topology

import (
	"cmp"
	"context"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// Index active operations once per producer. The empty scope contains all
// operations and names an owner only when there is a single possible one.
type contractRoutes map[string]map[string]string

func indexRoutes(contracts []store.ActiveContractSummary) contractRoutes {
	all := make(map[string]string)
	routes := contractRoutes{"": all}
	for _, c := range contracts {
		local := make(map[string]string, len(c.OperationKeys))
		routes[c.InterfaceID] = local
		for _, key := range c.OperationKeys {
			local[key] = c.InterfaceID
			if owner, ok := all[key]; ok && owner != c.InterfaceID {
				all[key] = ""
			} else {
				all[key] = c.InterfaceID
			}
		}
	}
	return routes
}

// A concrete request may resolve to an operation template. Do not turn
// a tie between templates into a permanent declaration.
func (routes contractRoutes) resolve(iface, key string) (operation, owner, issue string) {
	if key == "" || key == "*" {
		return key, iface, "Unknown operation. Declare the intended operations on the calling service."
	}
	ops := routes[iface]
	if len(ops) == 0 {
		return key, iface, ""
	}
	matched, ambiguous := MatchContractRoute(key, ops)
	if ambiguous {
		return key, iface, "Multiple routes match this call. Choose the interface and operation on the calling service."
	}
	if matched == "" {
		return key, iface, "No matching operation in the active contract. Check the route on the producer."
	}
	return matched, ops[matched], ""
}

// DeclarationOperation is used under the producer lock. Manual entries
// must be exact. Promotions may use a concrete observed path.
func DeclarationOperation(contracts []store.ActiveContractSummary, iface, key string, promote bool) (string, error) {
	routes := indexRoutes(contracts)
	if key == "*" || len(routes[iface]) == 0 {
		return key, nil
	}
	if promote {
		op, _, issue := routes.resolve(iface, key)
		if issue != "" {
			return "", domain.InvalidInput(issue)
		}
		return op, nil
	}
	if _, ok := routes[iface][key]; !ok {
		return "", domain.InvalidInput("unknown operation_key. Choose an operation from the producer's active contract or use * for all operations")
	}
	return key, nil
}

type callScope struct{ consumer, iface, op string }

type caller struct{ consumer, iface string }

type coverage struct {
	routes   contractRoutes
	declared map[caller]map[string]string
}

func coverageFor(routes contractRoutes) coverage {
	return coverage{routes: routes, declared: make(map[caller]map[string]string)}
}

func (c coverage) record(d *domain.ServiceDependency) {
	if d.Source == domain.SourceDeclared && d.Status == domain.DepActive {
		scope := caller{d.ConsumerServiceID, d.InterfaceID}
		if c.declared[scope] == nil {
			c.declared[scope] = map[string]string{}
		}
		c.declared[scope][d.OperationKey] = d.ID
	}
}

// Explicit scopes only cover telemetry on that interface. When two
// interfaces expose the same key, unscoped traffic remains unscoped.
func (c coverage) match(dep *domain.ServiceDependency) callScope {
	op, iface, issue := c.routes.resolve(dep.InterfaceID, dep.OperationKey)
	dep.ContractOperationKey = ""
	if issue == "" && len(c.routes[dep.InterfaceID]) > 0 {
		dep.ContractOperationKey = op
	}
	local := c.declared[caller{dep.ConsumerServiceID, iface}]
	all := c.declared[caller{dep.ConsumerServiceID, ""}]
	// Before the first contract, a declared route may be the only
	// template. Once published, literal endpoints take precedence.
	if len(c.routes[dep.InterfaceID]) == 0 && local[op] == "" && all[op] == "" {
		if match, tie := MatchContractRoute(op, local); match != "" && !tie {
			op = match
		} else if match, tie := MatchContractRoute(op, all); match != "" && !tie {
			op = match
		}
	}
	dep.DeclarationID = cmp.Or(local[op], all[op], local["*"], all["*"])
	if dep.DeclarationID != "" {
		issue = ""
	}
	dep.PromotionIssue = issue
	return callScope{dep.ConsumerServiceID, iface, op}
}

// ResolveObservedOperations annotates one producer's observations without
// exposing concrete request paths. The caller supplies the same contract
// snapshot used for active operation lookups.
func ResolveObservedOperations(deps []domain.ServiceDependency, contracts []store.ActiveContractSummary) {
	c := coverageFor(indexRoutes(contracts))
	for i := range deps {
		if deps[i].Source == domain.SourceOTLP {
			c.match(&deps[i])
		}
	}
}

// AnnotateDeclarations adds read-only coverage to observed rows. Queries
// without observed calls do not need to load any contract summaries.
func AnnotateDeclarations(ctx context.Context, st store.Store, groups ...[]domain.ServiceDependency) error {
	return annotateDeclarations(ctx, st, true, groups...)
}

func annotateDeclarations(ctx context.Context, st store.Store, explainPromotion bool, groups ...[]domain.ServiceDependency) error {
	byProducer := map[string][]*domain.ServiceDependency{}
	for _, deps := range groups {
		for i := range deps {
			d := &deps[i]
			d.ClearUnobservedMetrics()
			if d.Status != domain.DepRejected && (d.Source == domain.SourceDeclared || d.Source == domain.SourceOTLP) {
				byProducer[d.ProducerServiceID] = append(byProducer[d.ProducerServiceID], d)
			}
		}
	}
	var observed, needRoutes []string
	for id, rows := range byProducer {
		hasCalls, resolve := false, explainPromotion
		for _, row := range rows {
			if row.Source == domain.SourceOTLP {
				hasCalls = true
			} else if row.InterfaceID != "" || strings.Contains(row.OperationKey, " ") {
				// Only scoped declarations or HTTP paths can require
				// route resolution for the graph's coverage flag.
				resolve = true
			}
		}
		if hasCalls {
			observed = append(observed, id)
			if resolve {
				needRoutes = append(needRoutes, id)
			}
		}
	}
	var summaries map[string][]store.ActiveContractSummary
	if len(needRoutes) > 0 {
		var err error
		summaries, err = st.ActiveContractSummaries(ctx, needRoutes)
		if err != nil {
			return err
		}
	}
	for _, id := range observed {
		c := coverageFor(indexRoutes(summaries[id]))
		for _, d := range byProducer[id] {
			c.record(d)
		}
		for _, d := range byProducer[id] {
			if d.Source == domain.SourceOTLP {
				c.match(d)
			}
		}
	}
	return nil
}

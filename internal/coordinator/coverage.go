package coordinator

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

// ServiceCoverage measures one active service snapshot before filtering.
// Multiple evidence sources for a consumer and operation count once.
type ServiceCoverage struct {
	ActiveOperations int             `json:"active_operations"`
	WithCallers      int             `json:"operations_with_callers"`
	Specific         int             `json:"specific_links"`
	Declared         int             `json:"declared_links"`
	Conditioned      int             `json:"conditioned_links"`
	Observed         int             `json:"observed_links"`
	Unresolved       int             `json:"unresolved_active_rows,omitempty"`
	Unconfirmed      int             `json:"stale_or_unverified_rows,omitempty"`
	Links            []ServiceCaller `json:"-"`
}

type ServiceCaller struct {
	CallerAgreement
	Callers  int    `json:"operation_callers"`
	CallSite string `json:"call_site,omitempty"`
}

// InspectAgreements resolves against every active interface before any
// consumer or interface filter. Never expose a raw observation as a key.
func InspectAgreements(keys map[string][]string, deps []domain.ServiceDependency) *ServiceCoverage {
	c := &ServiceCoverage{}
	active := newActiveOperations()
	for iface, names := range keys {
		ops := make([]domain.Operation, len(names))
		for i, k := range names {
			ops[i].Key = k
		}
		active.add(iface, ops)
		c.ActiveOperations += len(active.byInterface[iface])
	}
	evidence := ReleaseEvidence{}
	sites := map[callerLink]string{}
	for _, d := range deps {
		if d.Status == domain.DepRejected {
			continue
		}
		if d.Status != domain.DepActive {
			c.Unconfirmed++
			continue
		}
		op, iface, match := d.OperationKey, d.InterfaceID, "exact"
		if d.Source != domain.SourceDeclared && !active.contains(iface, op) {
			op, _ = topology.MatchContractRoute(op, active.routesFor(iface))
			match = "route_template"
		}
		if iface == "" {
			iface = active.uniqueOwner[op]
		}
		row := EvidenceRow{ConsumerID: d.ConsumerServiceID, Consumer: d.ConsumerServiceName, InterfaceID: iface, Operation: op, DependencyID: d.ID, Source: string(d.Source), Match: match, Status: d.Status}
		if d.Source == domain.SourceOTLP {
			row.ObservedCalls = d.CallCount
		}
		k, ok := activeLink(row)
		if !ok || !active.contains(iface, op) {
			c.Unresolved++
			continue
		}
		if d.Source == domain.SourceDeclared && d.ReleaseCondition != nil {
			row.ConditionID = d.ReleaseCondition.ID
		}
		if d.Source == domain.SourceStatic && sites[k] == "" {
			sites[k] = d.CallSite
		}
		if d.Source == domain.SourceOTLP && d.InterfaceID == "" && d.LinkedServerSpans <= d.CallCount {
			row.LinkedServerSpans = d.LinkedServerSpans
		}
		evidence.Rows = append(evidence.Rows, row)
	}
	a := callerAgreements(evidence, nil)
	c.Specific, c.Declared, c.Conditioned = len(a.Links), a.Declared, a.Conditioned
	counts := map[operationScope]int{}
	for _, link := range a.Links {
		counts[operationScope{link.InterfaceID, link.Operation}]++
		if slices.Contains(link.Sources, string(domain.SourceOTLP)) {
			c.Observed++
		}
	}
	c.WithCallers = len(counts)
	for _, link := range a.Links {
		k := callerLink{link.ConsumerID, link.InterfaceID, link.Operation}
		c.Links = append(c.Links, ServiceCaller{CallerAgreement: link, Callers: counts[operationScope{k.iface, k.op}], CallSite: sites[k]})
	}
	slices.SortFunc(c.Links, func(a, b ServiceCaller) int {
		return cmp.Or(cmp.Compare(a.priority(), b.priority()), cmp.Compare(b.Callers, a.Callers), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.InterfaceID, b.InterfaceID), cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.ConsumerID, b.ConsumerID))
	})
	return c
}

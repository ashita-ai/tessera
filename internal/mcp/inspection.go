package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

type inspectionRequest struct {
	Dependency string `json:"dependency_id,omitempty"`
	Service    string `json:"service"`
	Section    string `json:"section"`
	Expected   string `json:"expected_inspection,omitempty"`
	Consumer   string `json:"consumer_id,omitempty"`
	Interface  string `json:"interface_id,omitempty"`
	Filter     string `json:"operation_filter,omitempty"`
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset,omitempty"`
}

type inspectionPage struct {
	ID          string                       `json:"inspection_id"`
	ServiceID   string                       `json:"service_id"`
	Name        string                       `json:"service_name"`
	Environment string                       `json:"environment"`
	Owner       string                       `json:"owner_team_id,omitempty"`
	OwnerName   string                       `json:"owner_team_name,omitempty"`
	Section     string                       `json:"section"`
	Summary     *inspectionSummary           `json:"summary,omitempty"`
	Coverage    *coordinator.ServiceCoverage `json:"service_coverage,omitempty"`
	Total       int                          `json:"total"`
	Offset      int                          `json:"offset"`
	Items       []any                        `json:"items"`
	Next        *inspectionRequest           `json:"next_arguments,omitempty"`
	Unknowns    []string                     `json:"unknowns,omitempty"`
}

type inspectionSummary struct {
	Interfaces      int `json:"interfaces"`
	WithoutBaseline int `json:"without_baseline,omitempty"`
	Operations      int `json:"active_operations"`
	Consumers       int `json:"consumers"`
	Links           int `json:"dependencies"`
	Declared        int `json:"declared"`
	Static          int `json:"static"`
	Observed        int `json:"observed_links"`
	Conditions      int `json:"release_conditions"`
	Signed          int `json:"signed_conditions,omitempty"`
	Unconfirmed     int `json:"stale_or_unverified,omitempty"`
	Unknown         int `json:"unknown_operation_links,omitempty"`
}

type inspectionConsumer struct {
	ID         string `json:"consumer_id"`
	Name       string `json:"name"`
	Declared   int    `json:"declared,omitempty"`
	Static     int    `json:"static,omitempty"`
	Observed   int    `json:"observed_links,omitempty"`
	Conditions int    `json:"release_conditions,omitempty"`
	links      int
}

type inspectionLink struct {
	ID           string                  `json:"dependency_id"`
	Consumer     string                  `json:"consumer_id"`
	Name         string                  `json:"consumer"`
	Interface    string                  `json:"interface_id,omitempty"`
	Operation    string                  `json:"operation,omitempty"`
	Source       domain.DependencySource `json:"source"`
	Status       domain.DependencyStatus `json:"status"`
	Condition    string                  `json:"condition_id,omitempty"`
	Trigger      domain.ReleaseTrigger   `json:"trigger,omitempty"`
	Declaration  string                  `json:"declaration_id,omitempty"`
	CallSite     string                  `json:"call_site,omitempty"`
	Observed     int64                   `json:"observed_calls,omitempty"`
	LastLinkedAt *time.Time              `json:"last_linked_at,omitempty"`
	Linked       int64                   `json:"linked_server_spans,omitempty"`
	Fields       []string                `json:"used_fields,omitempty"`
	Omitted      int                     `json:"omitted_fields,omitempty"`
}

func inspectionRow(d domain.ServiceDependency) inspectionLink {
	row := inspectionLink{ID: d.ID, Consumer: d.ConsumerServiceID, Name: d.ConsumerServiceName, Interface: d.InterfaceID, Operation: d.OperationKey, Source: d.Source, Status: d.Status}
	switch d.Source {
	case domain.SourceOTLP:
		// A raw span name can include a concrete customer identifier.
		// Only expose a resolved contract key and keep unmatched rows.
		row.Operation = d.ContractOperationKey
		row.Declaration = d.DeclarationID
		row.Observed = d.CallCount
		row.Linked = d.LinkedServerSpans
		row.LastLinkedAt = d.LastLinkedAt
	case domain.SourceStatic:
		row.CallSite = d.CallSite
		if row.Operation == "*" {
			row.Operation = ""
		}
	case domain.SourceDeclared:
		row.Fields = d.UsedFields[:min(12, len(d.UsedFields))]
		row.Omitted = len(d.UsedFields) - len(row.Fields)
	}
	if rule := d.ReleaseCondition; rule != nil {
		row.Condition = rule.ID
		row.Trigger = rule.Trigger
	}
	return row
}

// Page by stable identities, independently of live traffic ranking. The pin
// covers the producer, baselines, dependency evidence and release rules.
// Counters and timestamps are samples and never decide a page boundary.
func inspectionID(info *inspection, deps []domain.ServiceDependency) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(info)
	for _, d := range deps {
		row := inspectionRow(d)
		row.LastLinkedAt = nil
		row.Observed = min(row.Observed, 1)
		if row.Linked > d.CallCount {
			row.Linked = 0
		}
		row.Linked = min(row.Linked, 1)
		_ = enc.Encode(row)
		_ = enc.Encode(d.UsedFields)
		_ = enc.Encode(d.ReleaseCondition)
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:16])
}

func inspectSection(ctx context.Context, st store.Store, req inspectionRequest) (*inspectionPage, error) {
	if (req.Section == "fields") != (req.Dependency != "") {
		return nil, domain.InvalidInput("use dependency_id with section=fields")
	}
	if req.Consumer != "" && req.Section != "dependencies" && req.Section != "conditions" && req.Section != "agreements" {
		return nil, domain.InvalidInput("consumer_id requires dependencies, conditions or agreements")
	}
	if req.Interface != "" && req.Section != "operations" && req.Section != "conditions" && req.Section != "agreements" {
		return nil, domain.InvalidInput("interface_id requires operations, conditions or agreements")
	}
	if req.Filter != "" && req.Section != "operations" && req.Section != "dependencies" && req.Section != "agreements" {
		return nil, domain.InvalidInput("operation_filter requires operations, dependencies or agreements. Interface-wide conditions may name other operations.")
	}
	if req.Offset != 0 && req.Expected == "" {
		return nil, domain.InvalidInput("replay next_arguments with expected_inspection to continue")
	}
	info, deps, err := readInspection(ctx, st, req.Service, "", 0)
	if err != nil {
		return nil, err
	}
	deps = slices.DeleteFunc(deps, func(d domain.ServiceDependency) bool { return d.Status == domain.DepRejected })
	slices.SortFunc(deps, func(a, b domain.ServiceDependency) int {
		return cmp.Or(strings.Compare(a.ConsumerServiceName, b.ConsumerServiceName), strings.Compare(a.ConsumerServiceID, b.ConsumerServiceID), strings.Compare(a.InterfaceID, b.InterfaceID), strings.Compare(a.ID, b.ID))
	})
	slices.SortFunc(info.Interfaces, func(a, b surface) int {
		return cmp.Or(strings.Compare(a.InterfaceName, b.InterfaceName), strings.Compare(a.InterfaceID, b.InterfaceID))
	})
	id := inspectionID(info, deps)
	if req.Expected != "" && req.Expected != id {
		return nil, domain.Conflict("INSPECTION_CHANGED", "Service, contract or dependency evidence changed. Restart with section=summary.")
	}
	p := &inspectionPage{ID: id, ServiceID: info.ServiceID, Name: info.ServiceName, Environment: info.Environment, Owner: info.OwnerTeamID, OwnerName: info.OwnerTeamName, Section: req.Section, Offset: req.Offset, Items: []any{}}
	add := func(v any) {
		if p.Total >= req.Offset && len(p.Items) < req.Limit {
			p.Items = append(p.Items, v)
		}
		p.Total++
	}
	filter := strings.ToLower(req.Filter)
	if req.Interface != "" && !slices.ContainsFunc(info.Interfaces, func(i surface) bool { return i.InterfaceID == req.Interface }) {
		return nil, domain.InvalidInput("unknown interface_id for this service. Check section=interfaces")
	}
	if req.Consumer != "" && !slices.ContainsFunc(deps, func(d domain.ServiceDependency) bool { return d.ConsumerServiceID == req.Consumer }) {
		return nil, domain.InvalidInput("unknown consumer_id for this service. Check section=summary")
	}
	switch req.Section {
	case "fields":
		i := slices.IndexFunc(deps, func(d domain.ServiceDependency) bool {
			return d.ID == req.Dependency && d.Source == domain.SourceDeclared
		})
		if i < 0 {
			return nil, domain.InvalidInput("unknown declaration. Check section=dependencies")
		}
		for _, field := range deps[i].UsedFields {
			add(field)
		}
	case "summary":
		p.summarize(info, deps, add)
	case "agreements":
		keys := map[string][]string{}
		for _, iface := range info.Interfaces {
			if iface.ActiveContractID != "" {
				keys[iface.InterfaceID] = iface.OperationKeys
			}
		}
		p.Coverage = coordinator.InspectAgreements(keys, deps)
		for _, v := range p.Coverage.Links {
			if req.Consumer != "" && v.ConsumerID != req.Consumer || req.Interface != "" && v.InterfaceID != req.Interface || filter != "" && !strings.Contains(strings.ToLower(v.Operation), filter) {
				continue
			}
			add(v)
		}
		if len(keys) == 0 || len(keys) < len(info.Interfaces) {
			p.Unknowns = append(p.Unknowns, "Missing active baselines. Check section=interfaces.")
		}
		if p.Coverage.Unconfirmed+p.Coverage.Unresolved > 0 {
			p.Unknowns = append(p.Unknowns, "Check excluded rows and wildcards in section=dependencies.")
		}
		p.Unknowns = append(p.Unknowns, "External callers may be missing. Check section=conditions for broader obligations. Only a release review can assess satisfaction.")
	case "interfaces", "operations":
		for _, iface := range info.Interfaces {
			if req.Section == "interfaces" {
				add(iface.surfaceHeader)
				continue
			}
			if req.Interface != "" && req.Interface != iface.InterfaceID {
				continue
			}
			for _, key := range iface.OperationKeys {
				if filter == "" || strings.Contains(strings.ToLower(key), filter) {
					add(map[string]string{"interface_id": iface.InterfaceID, "operation": key})
				}
			}
		}
	case "conditions", "dependencies":
		unresolved := false
		for _, d := range deps {
			if req.Section == "conditions" && d.ReleaseCondition == nil || req.Consumer != "" && d.ConsumerServiceID != req.Consumer || req.Interface != "" && d.InterfaceID != req.Interface {
				continue
			}
			row := inspectionRow(d)
			if filter != "" && row.Operation != "" && row.Operation != "*" && !strings.Contains(strings.ToLower(row.Operation), filter) {
				continue
			}
			unresolved = unresolved || row.Operation == ""
			add(row)
		}
		if unresolved {
			p.Unknowns = append(p.Unknowns, "Links without an operation cannot establish usage of a specific key.")
		}
	}
	if next := req.Offset + len(p.Items); next < p.Total {
		req.Expected = id
		req.Offset = next
		p.Next = &req
	}
	return p, nil
}

func (p *inspectionPage) summarize(info *inspection, deps []domain.ServiceDependency, add func(any)) {
	counts := &inspectionSummary{Interfaces: len(info.Interfaces), Links: len(deps)}
	p.Summary = counts
	for _, iface := range info.Interfaces {
		counts.Operations += iface.TotalOperations
		if iface.ActiveContractID == "" {
			counts.WithoutBaseline++
		}
	}
	consumers := map[string]*inspectionConsumer{}
	for _, d := range deps {
		c := consumers[d.ConsumerServiceID]
		if c == nil {
			c = &inspectionConsumer{ID: d.ConsumerServiceID, Name: d.ConsumerServiceName}
			consumers[c.ID] = c
		}
		c.links++
		switch d.Source {
		case domain.SourceDeclared:
			c.Declared++
			counts.Declared++
		case domain.SourceStatic:
			c.Static++
			counts.Static++
		case domain.SourceOTLP:
			if d.CallCount > 0 {
				c.Observed++
				counts.Observed++
			}
		}
		if d.ReleaseCondition != nil {
			c.Conditions++
			counts.Conditions++
			if d.ReleaseCondition.Trigger.Signed() {
				counts.Signed++
			}
		}
		if d.Status != domain.DepActive {
			counts.Unconfirmed++
		}
		if inspectionRow(d).Operation == "" {
			counts.Unknown++
		}
	}
	rows := make([]*inspectionConsumer, 0, len(consumers))
	for _, c := range consumers {
		rows = append(rows, c)
	}
	slices.SortFunc(rows, func(a, b *inspectionConsumer) int {
		return cmp.Or(cmp.Compare(b.Conditions, a.Conditions), cmp.Compare(b.links, a.links), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	counts.Consumers = len(rows)
	for _, c := range rows {
		add(c)
	}
	if info.OwnerTeamID == "" {
		p.Unknowns = append(p.Unknowns, "No owner team recorded.")
	}
	if counts.Interfaces == 0 || counts.WithoutBaseline > 0 {
		p.Unknowns = append(p.Unknowns, "Missing active baselines. Check section=interfaces.")
	}
	if counts.Observed == 0 {
		p.Unknowns = append(p.Unknowns, "No consumer traffic attributed. Verify coverage.")
	}
	if counts.Links == 0 {
		p.Unknowns = append(p.Unknowns, "No recorded dependencies. External or uninstrumented callers may exist.")
	}
	if counts.Static > 0 || counts.Unknown > 0 {
		p.Unknowns = append(p.Unknowns, "Links alone cannot establish field usage.")
	}
}

// A terms page is pinned to one agreement. An unrelated publication or a
// traffic sample must not invalidate it. Truncated lists carry an explicit
// count and next request, including the digest of the entire field set.
type termsPage struct {
	InspectionID string                     `json:"inspection_id"`
	Section      string                     `json:"section"`
	Terms        coordinator.AgreementTerms `json:"terms"`
	Total        int                        `json:"total_fields"`
	Offset       int                        `json:"offset"`
	All          bool                       `json:"all_fields"`
	Next         *inspectionRequest         `json:"next_arguments,omitempty"`
}

func (s *Server) inspectTerms(ctx context.Context, req inspectionRequest) (*termsPage, error) {
	if req.Dependency == "" || req.Consumer != "" || req.Interface != "" || req.Filter != "" {
		return nil, domain.InvalidInput("section=terms needs the producer service and one dependency_id. Omit consumer_id, interface_id and operation_filter")
	}
	if req.Offset < 0 || req.Limit <= 0 || req.Offset > 0 && req.Expected == "" {
		return nil, domain.InvalidInput("replay next_arguments with expected_inspection to continue")
	}
	a, err := s.coordinator.Agreement(ctx, req.Dependency)
	if err != nil {
		return nil, err
	}
	if a.Terms.ProducerID != req.Service {
		return nil, domain.InvalidInput("declaration does not belong to this producer")
	}
	if req.Expected != "" && a.SHA256 != req.Expected {
		return nil, domain.Conflict("AGREEMENT_CHANGED", "Review the current terms with the consumer before revising the deployment policy.")
	}
	n := len(a.Terms.UsedFields)
	if req.Offset > n || req.Offset == n && n > 0 {
		return nil, domain.InvalidInput("field offset outside this declaration")
	}
	end := req.Offset + min(req.Limit, n-req.Offset)
	p := &termsPage{InspectionID: a.SHA256, Section: req.Section, Terms: a.Terms, Total: n, All: n == 0, Offset: req.Offset}
	p.Terms.UsedFields = a.Terms.UsedFields[req.Offset:end]
	if end < n {
		req.Offset, req.Expected = end, a.SHA256
		p.Next = &req
	}
	return p, nil
}

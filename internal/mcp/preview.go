package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

type previewRequest struct {
	Service   string `json:"service"`
	Interface string `json:"interface_id"`
	Operation string `json:"operation"`
	Field     string `json:"response_field,omitempty"`
	Contract  string `json:"expected_contract_id"`
	Expected  string `json:"expected_preview"`
	Section   string `json:"section"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

type previewPage struct {
	ActiveCallers int                      `json:"active_specific_callers"`
	ID            string                   `json:"preview_id"`
	ServiceID     string                   `json:"service_id"`
	Service       string                   `json:"service"`
	Environment   string                   `json:"environment"`
	Interface     string                   `json:"interface_id"`
	Name          string                   `json:"interface_name"`
	Protocol      domain.Protocol          `json:"protocol"`
	Mode          domain.CompatibilityMode `json:"compatibility_mode"`
	Contract      string                   `json:"active_contract_id"`
	Operation     string                   `json:"operation"`
	Field         string                   `json:"response_field,omitempty"`
	Assumption    string                   `json:"assumption"`
	IfBreaking    int                      `json:"reviews_if_breaking"`
	IfCompatible  int                      `json:"reviews_if_compatible"`
	ServiceOnly   int                      `json:"service_only,omitempty"`
	Signed        int                      `json:"signed_conditions"`
	ServerCalls   int64                    `json:"server_calls,omitempty"`
	Linked        int64                    `json:"linked_server_spans,omitempty"`
	Unconfirmed   int64                    `json:"unconfirmed_server_spans,omitempty"`
	Unknowns      []string                 `json:"unknowns,omitempty"`
	Section       string                   `json:"section"`
	Total         int                      `json:"total"`
	Offset        int                      `json:"offset"`
	Items         []any                    `json:"items"`
	Next          *previewRequest          `json:"next_arguments,omitempty"`
}

type previewConsumer struct {
	ID          string `json:"consumer_id"`
	Name        string `json:"consumer"`
	Team        string `json:"owner_team_id,omitempty"`
	TeamName    string `json:"owner_team_name,omitempty"`
	Breaking    bool   `json:"if_breaking"`
	Compatible  bool   `json:"if_compatible"`
	Signed      int    `json:"signed_conditions,omitempty"`
	Declared    bool   `json:"declared,omitempty"`
	Static      bool   `json:"static,omitempty"`
	Site        string `json:"sample_call_site,omitempty"`
	Observed    bool   `json:"observed,omitempty"`
	TraceLinked bool   `json:"trace_linked,omitempty"`
	Excluded    int    `json:"projection_exclusions,omitempty"`
	Scope       string `json:"scope"`
	Verify      bool   `json:"verify_usage,omitempty"`
	confirmed   bool
}

type previewRule struct {
	Consumer   string                `json:"consumer_id"`
	Name       string                `json:"consumer"`
	ID         string                `json:"condition_id"`
	Trigger    domain.ReleaseTrigger `json:"trigger"`
	Dependency string                `json:"dependency_id"`
	Operation  string                `json:"declared_operation"`
}

func (s *Server) previewOperation(ctx context.Context, q previewRequest) (*previewPage, error) {
	if q.Offset > 0 && q.Expected == "" {
		return nil, domain.InvalidInput("continue with next_arguments including expected_preview")
	}
	if q.Section == "" {
		q.Section = "consumers"
	}
	model, err := s.coordinator.PreviewOperation(ctx, q.Service, q.Interface, q.Operation, q.Field, q.Contract)
	if err != nil {
		return nil, err
	}
	p := &previewPage{ServiceID: model.Service.ID, Service: model.Service.Name, Environment: model.Service.Environment,
		Interface: model.Interface.ID, Name: model.Interface.Name, Protocol: model.Interface.Protocol, Mode: model.Interface.CompatibilityMode,
		Contract: model.Interface.ActiveContractID, Operation: q.Operation, Field: q.Field, Section: q.Section, Offset: q.Offset, Items: []any{},
		Assumption: "One scoped operation change. Verify the actual diff with tessera_check_contract."}
	if q.Field != "" {
		p.Assumption = "Model a breaking response field removal here only. Check shared schemas with tessera_check_contract."
	}
	// Live traffic volume cannot reorder the pages. The pin covers owner,
	// contract, dependencies, requirements and ambiguity, including the
	// presence of traffic, without binding continuously changing samples.
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	_ = enc.Encode([]string{p.ServiceID, p.Service, p.Environment, p.Interface, p.Name, string(p.Mode), p.Contract, p.Operation, p.Field})
	_ = enc.Encode(model.Gaps)
	_ = enc.Encode(model.Evidence.UnknownCallers)
	add := func(v any) {
		if p.Total >= q.Offset && len(p.Items) < q.Limit {
			p.Items = append(p.Items, v)
		}
		p.Total++
	}
	consumers := map[string]*previewConsumer{}
	consumer := func(id, name string) *previewConsumer {
		if c := consumers[id]; c != nil {
			return c
		}
		c := &previewConsumer{ID: id, Name: name, Scope: "condition_only"}
		consumers[id] = c
		return c
	}
	slices.SortFunc(model.Affected, func(a, b domain.AffectedService) int { return strings.Compare(a.ServiceID, b.ServiceID) })
	for _, a := range model.Affected {
		c := consumer(a.ServiceID, a.ServiceName)
		c.Team, c.TeamName = a.OwnerTeamID, a.OwnerTeamName
		c.Breaking = a.Blocking
		c.Compatible = len(a.Requirements) > 0
		if c.Breaking {
			p.IfBreaking++
		}
		if c.Compatible {
			p.IfCompatible++
		}
		_ = enc.Encode(a.Requirements)
		for _, rule := range a.Requirements {
			if rule.Trigger.Signed() {
				p.Signed++
				c.Signed++
			}
			if q.Section == "conditions" {
				add(previewRule{Consumer: c.ID, Name: c.Name, ID: rule.ID, Trigger: rule.Trigger, Dependency: rule.DependencyID, Operation: rule.Operation})
			}
		}
	}
	ambiguous := false
	for _, r := range model.Evidence.Rows {
		// A declaration can narrow a service link to a different operation.
		// A rule can still require review on that other operation's behalf.
		if r.InterfaceID != p.Interface || r.Operation != q.Operation {
			continue
		}
		ambiguous = ambiguous || r.Match == "ambiguous_route"
		if r.Source == "server" {
			p.ServerCalls = r.ObservedCalls
			p.Linked, p.Unconfirmed = r.LinkedServerSpans, r.UnconfirmedServerSpans
		} else {
			c := consumer(r.ConsumerID, r.Consumer)
			c.observe(r)
		}
		if q.Section == "evidence" {
			type detail struct {
				coordinator.EvidenceRow
				Omitted int `json:"omitted_fields,omitempty"`
			}
			d := detail{EvidenceRow: r}
			if len(d.UsedFields) > 12 {
				d.Omitted = len(d.UsedFields) - 12
				d.UsedFields = d.UsedFields[:12]
			}
			add(d)
		}
		r.LastObservedAt = nil
		r.LastLinkedAt = nil
		r.ObservedCalls = 0
		// Keep pagination stable as call volume changes, but restart
		// when evidence first gains a pair or loses complete coverage.
		r.LinkedServerSpans = min(1, r.LinkedServerSpans)
		r.UnconfirmedServerSpans = min(1, r.UnconfirmedServerSpans)
		_ = enc.Encode(r)
	}
	if len(model.Gaps) > 0 {
		p.Unknowns = append(p.Unknowns, "Server traffic lacks a known consumer for this operation.")
	} else if p.Unconfirmed > 0 {
		p.Unknowns = append(p.Unknowns, "Some server spans lack a confirmed client link. Known dependencies cannot account for them.")
	}
	if ambiguous {
		p.Unknowns = append(p.Unknowns, "Evidence matches multiple routes or interfaces. Counts may overlap.")
	}
	if model.Evidence.UnknownCallers {
		p.Unknowns = append(p.Unknowns, "The producer lacks active dependencies. A breaking edit requires review under current policy.")
	}
	list := make([]*previewConsumer, 0, len(consumers))

	for _, c := range consumers {
		if c.Scope == "service_only" {
			p.ServiceOnly++
		}
		if c.confirmed {
			p.ActiveCallers++
		}
		c.Verify = !c.confirmed && c.Scope != "condition_only"
		list = append(list, c)
	}
	if p.ActiveCallers == 0 {
		p.Unknowns = append(p.Unknowns, "No active specific caller. Check stale links, wildcard scope and external clients. Use require_breaking_callers on the dry run.")
	}
	slices.SortFunc(list, func(a, b *previewConsumer) int {
		return cmp.Or(cmp.Compare(b.priority(), a.priority()), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	_ = enc.Encode(list)
	p.ID = fmt.Sprintf("%x", hash.Sum(nil)[:16])
	if q.Expected != "" && q.Expected != p.ID {
		return nil, domain.Conflict("PREVIEW_CHANGED", "Evidence changed. Repeat the operation preview.")
	}
	switch q.Section {
	case "consumers":
		for _, c := range list {
			add(c)
		}
	case "response_fields":
		for _, field := range model.Operation.ResponseFields {
			add(field)
		}
	}
	if next := q.Offset + len(p.Items); next < p.Total {
		q.Interface, q.Contract, q.Expected, q.Offset = p.Interface, p.Contract, p.ID, next
		p.Next = &q
	}
	return p, nil
}

// Put consumers who must sign off on either kind of change first.
func (c *previewConsumer) priority() int {
	if c.Compatible {
		return 2
	}
	if c.Breaking && c.Scope == "operation" {
		return 1
	}
	if c.Breaking {
		return 0
	}
	return -1
}

// Report the most precise evidence. A general link often accompanies a
// known call from the same service. It cannot erase an exact match.
func (c *previewConsumer) observe(row coordinator.EvidenceRow) {
	switch row.Match {
	case "unknown_operation":
		if c.Scope == "condition_only" {
			c.Scope = "service_only"
		}
		return
	case "declared_wildcard":
		if c.Scope == "condition_only" || c.Scope == "service_only" {
			c.Scope = "declared_wildcard"
		}
	case "unscoped_interface", "ambiguous_route":
		if c.Scope != "operation" {
			c.Scope = "possible_operation"
		}
	default:
		c.Scope = "operation"
		c.confirmed = c.confirmed || row.ActiveSpecificCaller()
	}
	if len(row.ExcludedFields) > 0 {
		c.Excluded++
	}
	switch domain.DependencySource(row.Source) {
	case domain.SourceDeclared:
		c.Declared = true
	case domain.SourceStatic:
		c.Static = true
		c.Site = cmp.Or(c.Site, row.CallSite)
	case domain.SourceOTLP:
		c.Observed = c.Observed || row.ObservedCalls > 0
		c.TraceLinked = c.TraceLinked || row.LinkedServerSpans > 0
	}
}

package coordinator

import (
	"cmp"
	"slices"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

// ReleaseEvidence records what was considered, including links that did not
// cause a review. A server observation does not identify its caller. Counts
// across rows for one dependency or observation must never be summed.
type ReleaseEvidence struct {
	OmittedRows           int           `json:"omitted_rows,omitempty"`
	HasActiveDependencies bool          `json:"has_active_dependencies"`
	HasObservedTraffic    bool          `json:"has_observed_traffic"`
	UnknownCallers        bool          `json:"unknown_callers"`
	UnreadableBaselines   []string      `json:"unreadable_baselines,omitempty"`
	Dependencies          int           `json:"dependencies"`
	OutsideScope          int           `json:"outside_scope"`
	Retired               int           `json:"retired"`
	UnmatchedObservations int           `json:"unmatched_observations"`
	Rows                  []EvidenceRow `json:"rows"`
}

// An operation is always a contract key. Never persist an observed URL,
// request body, sample value or caller-generated description in a receipt.
type EvidenceRow struct {
	Source                 string                  `json:"source"`
	Disposition            string                  `json:"disposition"`
	InterfaceID            string                  `json:"interface_id,omitempty"`
	InterfaceName          string                  `json:"interface_name,omitempty"`
	Operation              string                  `json:"operation,omitempty"`
	ConsumerID             string                  `json:"consumer_id,omitempty"`
	Consumer               string                  `json:"consumer,omitempty"`
	DependencyID           string                  `json:"dependency_id,omitempty"`
	Status                 domain.DependencyStatus `json:"status,omitempty"`
	Match                  string                  `json:"match,omitempty"`
	DeclarationID          string                  `json:"declaration_id,omitempty"`
	ConditionID            string                  `json:"condition_id,omitempty"`
	UsedFields             []string                `json:"used_fields,omitempty"`
	ExcludedFields         []string                `json:"excluded_fields,omitempty"`
	AffectedFields         []string                `json:"affected_fields,omitempty"`
	CallSite               string                  `json:"call_site,omitempty"`
	ObservedCalls          int64                   `json:"observed_calls,omitempty"`
	LastObservedAt         *time.Time              `json:"last_observed_at,omitempty"`
	LastLinkedAt           *time.Time              `json:"last_linked_at,omitempty"`
	LinkedServerSpans      int64                   `json:"linked_server_spans,omitempty"`
	UnconfirmedServerSpans int64                   `json:"unconfirmed_server_spans,omitempty"`
}

type evidenceKey struct {
	id    string
	scope operationScope
}

// Rows are collected at the same branches that decide impact. Keep one row
// for a dependency matching several findings on a single operation.
type evidenceBuilder struct {
	added       *activeOperations
	release     ReleaseEvidence
	rows        map[evidenceKey]*EvidenceRow
	original    map[string]domain.ServiceDependency
	linkedScope map[string]operationScope
	matched     map[string]bool
	suppressed  map[string]bool
}

// Keep proposed operations separate from the baseline used to assess
// breaking changes. A client of a new route cannot account for traffic on
// an old route, or make a previously invalid field projection trustworthy.
type proposedOperations map[string][]domain.Operation

func (p proposedOperations) additions(base *activeOperations) *activeOperations {
	var added *activeOperations
	for id, ops := range p {
		var fresh []domain.Operation
		for _, op := range ops {
			if !base.contains(id, op.Key) {
				fresh = append(fresh, op)
			}
		}
		if len(fresh) > 0 {
			if added == nil {
				added = newActiveOperations()
			}
			added.add(id, fresh)
		}
	}
	return added
}

func newEvidenceBuilder(deps []domain.ServiceDependency) *evidenceBuilder {
	b := &evidenceBuilder{rows: map[evidenceKey]*EvidenceRow{}, original: map[string]domain.ServiceDependency{}, matched: map[string]bool{}, suppressed: map[string]bool{}}
	b.release.Dependencies = len(deps)
	for _, d := range deps {
		b.original[d.ID] = d
		if d.Source == domain.SourceStatic && d.OperationKey == "*" && d.InterfaceID == "" {
			b.suppressed[d.ID] = true
		}
	}
	return b
}

func (b *evidenceBuilder) dependency(d domain.ServiceDependency, ifaceID, name, op string) *EvidenceRow {
	k := evidenceKey{d.ID, operationScope{ifaceID, op}}
	if row := b.rows[k]; row != nil {
		return row
	}
	b.matched[d.ID] = true
	row := &EvidenceRow{
		Source: string(d.Source), InterfaceID: ifaceID, InterfaceName: name, Operation: op,
		ConsumerID: d.ConsumerServiceID, Consumer: d.ConsumerServiceName,
		DependencyID: d.ID, Status: d.Status, Match: "exact", Disposition: "compatible",
		UsedFields: d.UsedFields, DeclarationID: d.DeclarationID,
	}
	before := b.original[d.ID]
	switch {
	case op == "" || !identifiesOperation(d):
		row.Match = "unknown_operation"
	case d.OperationKey == "*":
		row.Match = "declared_wildcard"
	case d.InterfaceID == "" && ifaceID != "":
		row.Match = "unscoped_interface"
	case before.OperationKey != d.OperationKey:
		row.Match = "route_template"
	}
	if d.Source == domain.SourceDeclared {
		row.DeclarationID = d.ID
	}
	if d.Source == domain.SourceStatic {
		row.CallSite = d.CallSite
	}
	if d.Source == domain.SourceOTLP && identifiesOperation(d) && d.CallCount > 0 {
		row.ObservedCalls = d.CallCount
		if scope, ok := b.linkedScope[before.OperationKey]; ok && scope == k.scope && before.Status == domain.DepActive && before.InterfaceID == "" {
			row.LinkedServerSpans = d.LinkedServerSpans
			row.LastLinkedAt = d.LastLinkedAt
		}
		if !d.LastSeenAt.IsZero() {
			row.LastObservedAt = &d.LastSeenAt
		}
	}
	b.rows[k] = row
	return row
}

func (row *EvidenceRow) track(ch *domain.DiffChange, excludes bool) {
	if excludes {
		if ch.FieldPath != "" {
			row.ExcludedFields = append(row.ExcludedFields, ch.FieldPath)
		}
		if row.Disposition == "compatible" {
			row.Disposition = "projection_excluded"
		}
		return
	}
	if ch.FieldPath != "" {
		row.AffectedFields = append(row.AffectedFields, ch.FieldPath)
	}
	if row.ConditionID == "" {
		row.Disposition = "review_required"
		if row.Match == "unknown_operation" {
			row.Disposition = "verify_usage"
		}
	}
}

func (b *evidenceBuilder) finish(resolved []domain.ServiceDependency) ReleaseEvidence {
	// A single trace can match several equally specific templates. Count
	// every candidate before filtering to the changed operation. The other
	// possible route may be outside this review.
	matches := make(map[string]int)
	for _, d := range resolved {
		if d.OperationKey != b.original[d.ID].OperationKey {
			matches[d.ID]++
		}
	}
	for id, d := range b.original {
		if b.matched[id] {
			continue
		}
		switch {
		case d.Status == domain.DepRejected:
			b.release.Retired++
		case d.Source == domain.SourceStatic && d.OperationKey == "*" && d.InterfaceID == "" && b.suppressed[id]:
			b.dependency(d, "", "", "").Disposition = "narrowed_by_declaration"
		default:
			b.release.OutsideScope++
		}
	}
	for _, row := range b.rows {
		if matches[row.DependencyID] > 1 {
			row.Match = "ambiguous_route"
		}
		slices.Sort(row.ExcludedFields)
		slices.Sort(row.AffectedFields)
		row.ExcludedFields = slices.Compact(row.ExcludedFields)
		row.AffectedFields = slices.Compact(row.AffectedFields)
		b.release.Rows = append(b.release.Rows, *row)
	}
	slices.SortFunc(b.release.Rows, func(a, b EvidenceRow) int {
		return cmp.Or(cmp.Compare(a.InterfaceName, b.InterfaceName), cmp.Compare(a.InterfaceID, b.InterfaceID),
			cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.ConsumerID, b.ConsumerID),
			cmp.Compare(a.Source, b.Source), cmp.Compare(a.DependencyID, b.DependencyID))
	})
	return b.release
}

// Include compatible operation links so an agent can distinguish no
// dependencies from known consumers that require no approval.
func (b *evidenceBuilder) consider(d domain.ServiceDependency, changes []changeScope, active *activeOperations) {
	delete(b.suppressed, d.ID)
	if d.OperationKey == "*" {
		return
	}
	// Inferred links have already been resolved against the baseline. Use
	// the new catalog only for otherwise unmatched requests. A declaration
	// always names an exact operation, never a concrete request path.
	if b.added != nil && !active.contains(d.InterfaceID, d.OperationKey) {
		ops := []string{d.OperationKey}
		if d.Source != domain.SourceDeclared {
			ops = topology.MatchContractRoutes(d.OperationKey, b.added.routesFor(d.InterfaceID))
		}
		for _, op := range ops {
			next := d
			next.OperationKey = op
			if next.InterfaceID == "" {
				next.InterfaceID = b.added.uniqueOwner[op]
			}
			for _, ch := range changes {
				if (next.InterfaceID == "" || next.InterfaceID == ch.iface) && ch.includes(op) && b.added.contains(ch.iface, op) {
					row := b.dependency(next, ch.iface, ch.name, op)
					if len(ops) > 1 {
						row.Match = "ambiguous_route"
					}
				}
			}
		}
		return
	}
	for _, ch := range changes {
		if d.InterfaceID != "" && d.InterfaceID != ch.iface || !active.contains(ch.iface, d.OperationKey) {
			continue
		}
		if ch.includes(d.OperationKey) {
			b.dependency(d, ch.iface, ch.name, d.OperationKey)
		}
	}
}

// Group server observations by contract operation. A tied route can appear
// on multiple interfaces, so it cannot establish per-interface usage.
func (b *evidenceBuilder) observe(observed []domain.ObservedOperation, active *activeOperations, changes []changeScope, known map[operationScope]bool) {
	traffic := map[operationScope]*EvidenceRow{}
	b.linkedScope = map[string]operationScope{}
	// Count only explicit parent matches on the original server key.
	// A client-only peer hint, declaration or duplicated route candidate
	// must never explain a server span. Dependencies lack a protocol, so
	// withhold attribution when two protocols share the same raw key.
	linked := map[string]int64{}
	for _, d := range b.original {
		if d.Source == domain.SourceOTLP && d.Status == domain.DepActive && d.InterfaceID == "" {
			linked[d.OperationKey] += d.LinkedServerSpans
		}
	}
	keys := map[string]int{}
	for _, obs := range observed {
		keys[obs.OperationKey]++
	}
	for _, obs := range observed {
		if obs.CallCount <= 0 {
			continue
		}
		catalog := active
		ops := topology.MatchContractRoutes(obs.OperationKey, active.routes)
		if len(ops) == 0 && b.added != nil {
			catalog = b.added
			ops = topology.MatchContractRoutes(obs.OperationKey, catalog.routes)
		}
		matched := false
		for _, op := range ops {
			if op == "*" {
				continue
			}
			matched = true
			for _, ch := range changes {
				id := ch.iface
				if !catalog.contains(id, op) || !ch.includes(op) {
					continue
				}
				k := operationScope{id, op}
				row := traffic[k]
				if row == nil {
					row = &EvidenceRow{Source: "server", Disposition: "caller_unknown", InterfaceID: id, InterfaceName: ch.name, Operation: op, Match: "operation"}
					if known[operationScope{"", "*"}] || known[operationScope{"", op}] || known[k] || known[operationScope{id, "*"}] {
						row.Disposition = "candidate_callers"
					}
					traffic[k] = row
				}
				if len(ops) > 1 || catalog.uniqueOwner[op] == "" {
					row.Match = "ambiguous_route"
				}
				row.ObservedCalls += obs.CallCount
				count := linked[obs.OperationKey]
				if len(ops) != 1 || catalog.uniqueOwner[op] == "" || keys[obs.OperationKey] != 1 || count < 0 || count > obs.CallCount {
					count = 0
				} else if count > 0 {
					b.linkedScope[obs.OperationKey] = k
					row.Disposition = "candidate_callers"
				}
				row.LinkedServerSpans += count
				row.UnconfirmedServerSpans += obs.CallCount - count
				if !obs.LastSeenAt.IsZero() && (row.LastObservedAt == nil || obs.LastSeenAt.After(*row.LastObservedAt)) {
					row.LastObservedAt = &obs.LastSeenAt
				}
			}
		}
		if !matched {
			b.release.UnmatchedObservations++
		}
	}
	for _, row := range traffic {
		b.release.Rows = append(b.release.Rows, *row)
	}
}

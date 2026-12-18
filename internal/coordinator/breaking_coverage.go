package coordinator

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
)

// BreakingCoverage counts distinct operations in breaking findings. An
// interface-wide finding has no operation denominator and remains separate.
// The registry may permit publication even when this evidence is incomplete.
type BreakingCoverage struct {
	// A missing count from an older registry cannot satisfy a trace policy.
	TraceLinked     *int       `json:"trace_linked_operations,omitempty"`
	WithUnconfirmed int        `json:"with_unconfirmed_spans,omitempty"`
	TraceExample    *CallerGap `json:"trace_example,omitempty"`
	// For each operation use the newest attributed server timestamp.
	// Return only the least recent of those, with missing times first.
	LeastRecent      *CallerGap `json:"least_recent_trace,omitempty"`
	linkedOperations []CallerGap
	TraceGaps        []CallerGap `json:"-"`
	Operations       int         `json:"operations"`
	WithoutCaller    int         `json:"without_specific_caller"`
	Unscoped         int         `json:"unscoped_findings"`
	Example          *CallerGap  `json:"example,omitempty"`
	Gaps             []CallerGap `json:"-"`
}

type CallerGap struct {
	InterfaceID  string     `json:"interface_id,omitempty"`
	Interface    string     `json:"interface"`
	Operation    string     `json:"operation,omitempty"`
	Code         string     `json:"code"`
	LastLinkedAt *time.Time `json:"last_linked_at,omitempty"`
	TraceGap     string     `json:"trace_gap,omitempty"`
}

func breakingCoverage(changes []breakingChange, current ReleaseEvidence) *BreakingCoverage {
	linked := 0
	report := &BreakingCoverage{TraceLinked: &linked}
	if len(changes) == 0 {
		return report
	}
	callers := map[operationScope]bool{}
	paired := map[operationScope]*time.Time{}
	server := map[operationScope]EvidenceRow{}
	for _, row := range current.Rows {
		k := operationScope{row.InterfaceID, row.Operation}
		if row.Source == "server" {
			server[k] = row
		}
		if _, ok := activeLink(row); ok {
			callers[k] = true
			// The evidence builder only attributes a server span to the
			// matching client after resolving the original operation key.
			if row.Source == string(domain.SourceOTLP) && row.LinkedServerSpans > 0 && row.LinkedServerSpans <= row.ObservedCalls {
				at, ok := paired[k]
				if !ok || row.LastLinkedAt != nil && (at == nil || row.LastLinkedAt.After(*at)) {
					paired[k] = row.LastLinkedAt
				}
			}
		}
	}
	seen := map[operationScope]bool{}
	for _, ch := range changes {
		k := operationScope{ch.interfaceID, ch.operation}
		gap := CallerGap{InterfaceID: ch.interfaceID, Interface: ch.name, Operation: ch.operation, Code: ch.change.Code}
		if ch.interfaceID == "" || ch.operation == "" || ch.operation == "*" {
			report.Unscoped++
			gap.TraceGap = "unknown_scope"
			report.TraceGaps = append(report.TraceGaps, gap)
		} else {
			if seen[k] {
				continue
			}
			seen[k] = true
			report.Operations++
			row := server[k]
			at, linkedCaller := paired[k]
			if row.UnconfirmedServerSpans > 0 {
				report.WithUnconfirmed++
			}
			switch {
			case row.ObservedCalls <= 0:
				gap.TraceGap = "no_server_span"
			case row.Match != "operation":
				gap.TraceGap = "ambiguous_route"
			case !linkedCaller || row.LinkedServerSpans <= 0 || !splitKnown(row):
				gap.TraceGap = "no_linked_caller"
			default:
				linked++
				gap.LastLinkedAt = at
				report.linkedOperations = append(report.linkedOperations, gap)
			}
			if gap.TraceGap != "" {
				report.TraceGaps = append(report.TraceGaps, gap)
			}
			if callers[k] {
				continue
			}
			report.WithoutCaller++
		}
		gap.TraceGap = ""
		report.Gaps = append(report.Gaps, gap)
	}
	slices.SortFunc(report.Gaps, compareGap)
	slices.SortFunc(report.TraceGaps, compareGap)
	if len(report.linkedOperations) > 0 {
		first := slices.MinFunc(report.linkedOperations, func(a, b CallerGap) int {
			var x, y time.Time
			if a.LastLinkedAt != nil {
				x = *a.LastLinkedAt
			}
			if b.LastLinkedAt != nil {
				y = *b.LastLinkedAt
			}
			return cmp.Or(x.Compare(y), compareGap(a, b))
		})
		report.LeastRecent = &first
	}
	if len(report.TraceGaps) > 0 {
		report.TraceExample = &report.TraceGaps[0]
	}
	if len(report.Gaps) > 0 {
		report.Example = &report.Gaps[0]
	}
	return report
}

// Gap summarizes missing operation evidence for a dry run or a live gate.
func (b *BreakingCoverage) Gap() string {
	if b == nil || b.WithoutCaller == 0 && b.Unscoped == 0 {
		return ""
	}
	message := fmt.Sprintf("%d of %d breaking operations lack a specific active caller, %d findings have unknown scope", b.WithoutCaller, b.Operations, b.Unscoped)
	if first := b.Example; first != nil {
		message += " · " + first.Interface + " · " + first.Code
		if first.Operation != "" {
			message += " · " + first.Operation
		}
	}
	return message
}

// RequireBreakingCallers applies the client's dry-run policy without
// implying that the registry itself requires or has obtained consent.
func (r *CheckResult) RequireBreakingCallers() {
	gap := r.BreakingCoverage.Gap()
	if r.BreakingCoverage == nil {
		for _, ch := range r.Changes {
			if ch.Diff.IsBreaking {
				gap = "Breaking operation coverage unavailable. Upgrade the registry"
				break
			}
		}
	}
	if gap != "" {
		summary := "Specific callers required. " + gap + ". Verify caller coverage before publishing."
		if !r.SafeToShip && r.Summary != "" {
			summary += " " + r.Summary
		}
		r.SafeToShip = false
		r.Summary = summary
	}
}

// TraceGap checks a minimum of one attributed call per breaking operation.
// More unconfirmed calls can coexist. This is neither a freshness check
// nor an assertion that the request used the changed field.
func (b *BreakingCoverage) TraceGap() string {
	if b == nil || b.TraceLinked == nil || *b.TraceLinked < 0 || *b.TraceLinked > b.Operations {
		return "Breaking trace coverage unavailable. Upgrade the registry and recheck"
	}
	if *b.TraceLinked == b.Operations && b.Unscoped == 0 && b.WithoutCaller == 0 {
		return ""
	}
	msg := fmt.Sprintf("%d of %d breaking operations have a linked client and server trace, %d findings have unknown scope", *b.TraceLinked, b.Operations, b.Unscoped)
	if first := b.TraceExample; first != nil {
		msg += " · " + first.Interface + " · " + first.TraceGap
		if first.Operation != "" {
			msg += " · " + first.Operation
		}
	}
	return msg
}

func (r *CheckResult) RequireBreakingTraces(maxAge time.Duration) {
	// Check only includes coverage for breaking submissions. An unchanged
	// interface needs no trace, even if the server omits the breakdown.
	if r.BreakingCoverage == nil && !slices.ContainsFunc(r.Changes, func(ch domain.InterfaceChange) bool { return ch.Diff.IsBreaking }) {
		return
	}
	if gap := r.BreakingCoverage.TraceGapAt(time.Now(), maxAge); gap != "" {
		summary := "Linked traces required. " + gap + ". Check trace propagation and operation matching."
		if !r.SafeToShip && r.Summary != "" {
			summary += " " + r.Summary
		}
		r.SafeToShip = false
		r.Summary = summary
	}
}

func compareGap(a, b CallerGap) int {
	return cmp.Or(cmp.Compare(a.Interface, b.Interface), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.Code, b.Code), cmp.Compare(a.InterfaceID, b.InterfaceID))
}

func ParseTraceAge(raw string) (time.Duration, error) {
	age, err := time.ParseDuration(raw)
	if err != nil || age <= 0 {
		return 0, domain.InvalidInput("provide a positive maximum trace age such as 30m or 24h")
	}
	return age, nil
}

func (item CallerGap) ageGap(now time.Time, maxAge time.Duration) string {
	if item.LastLinkedAt == nil || item.LastLinkedAt.IsZero() {
		return "unknown_trace_time"
	}
	if item.LastLinkedAt.After(now) {
		return "future_trace_time"
	}
	if now.Sub(*item.LastLinkedAt) > maxAge {
		return "stale_trace"
	}
	return ""
}

// TraceGapAt uses the gate's clock. An older server that counted links
// without recording their timestamps cannot meet an age requirement.
func (b *BreakingCoverage) TraceGapAt(now time.Time, maxAge time.Duration) string {
	if gap := b.TraceGap(); gap != "" || maxAge == 0 || b.Operations == 0 {
		return gap
	}
	first := b.LeastRecent
	if first == nil {
		return "Linked server timestamps unavailable. Upgrade the registry and collect new traces"
	}
	if reason := first.ageGap(now, maxAge); reason != "" {
		return fmt.Sprintf("%s · %s · %s (maximum age %s)", first.Interface, first.Operation, reason, maxAge)
	}
	return ""
}

// MissingTraces is used on the registry before compacting the result.
func (b *BreakingCoverage) MissingTraces(now time.Time, maxAge time.Duration) []CallerGap {
	if maxAge == 0 {
		return b.TraceGaps
	}
	gaps := slices.Clone(b.TraceGaps)
	for _, item := range b.linkedOperations {
		if item.TraceGap = item.ageGap(now, maxAge); item.TraceGap != "" {
			gaps = append(gaps, item)
		}
	}
	slices.SortFunc(gaps, compareGap)
	return gaps
}

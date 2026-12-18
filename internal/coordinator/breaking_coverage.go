package coordinator

import (
	"cmp"
	"fmt"
	"slices"
)

// BreakingCoverage counts distinct operations in breaking findings. An
// interface-wide finding has no operation denominator and remains separate.
// The registry may permit publication even when this evidence is incomplete.
type BreakingCoverage struct {
	Operations    int         `json:"operations"`
	WithoutCaller int         `json:"without_specific_caller"`
	Unscoped      int         `json:"unscoped_findings"`
	Example       *CallerGap  `json:"example,omitempty"`
	Gaps          []CallerGap `json:"-"`
}

type CallerGap struct {
	InterfaceID string `json:"interface_id,omitempty"`
	Interface   string `json:"interface"`
	Operation   string `json:"operation,omitempty"`
	Code        string `json:"code"`
}

func breakingCoverage(changes []breakingChange, current ReleaseEvidence) *BreakingCoverage {
	report := &BreakingCoverage{}
	if len(changes) == 0 {
		return report
	}
	callers := map[operationScope]bool{}
	for _, row := range current.Rows {
		if link, ok := activeLink(row); ok {
			callers[operationScope{link.iface, link.op}] = true
		}
	}
	seen := map[operationScope]bool{}
	for _, ch := range changes {
		k := operationScope{ch.interfaceID, ch.operation}
		if ch.interfaceID == "" || ch.operation == "" || ch.operation == "*" {
			report.Unscoped++
		} else {
			if seen[k] {
				continue
			}
			seen[k] = true
			report.Operations++
			if callers[k] {
				continue
			}
			report.WithoutCaller++
		}
		report.Gaps = append(report.Gaps, CallerGap{InterfaceID: ch.interfaceID, Interface: ch.name, Operation: ch.operation, Code: ch.change.Code})
	}
	slices.SortFunc(report.Gaps, func(a, b CallerGap) int {
		return cmp.Or(cmp.Compare(a.Interface, b.Interface), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.Code, b.Code), cmp.Compare(a.InterfaceID, b.InterfaceID))
	})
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

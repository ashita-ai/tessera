package cli

import (
	"fmt"
	"io"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

const traceAgeHelp = "Require a linked server span within this age on each breaking operation (e.g. 24h)"
const breakingTraceHelp = "Require a linked OTLP client and server span for every breaking operation and hold on unknown scope"

type callerPolicy struct {
	traceAge                             time.Duration
	freeze, conditions, breaking, traces bool
	pins                                 agreementPins
}

func (p callerPolicy) ageLabel() string {
	if p.traceAge == 0 {
		return ""
	}
	return p.traceAge.String()
}

func (p callerPolicy) check(c *coordinator.CallerChanges) error {
	if p.traces {
		if c == nil || c.BreakingCoverage == nil || c.BreakingCoverage.TraceLinked == nil {
			return &commandError{Code: "CALLER_COMPARISON_MISSING", Message: "The registry must support trace coverage for breaking operations. Upgrade the server."}
		}
		if gap := c.BreakingCoverage.TraceGapAt(time.Now(), p.traceAge); gap != "" {
			return &commandError{Code: "MISSING_BREAKING_TRACES", Message: gap + ". Inspect tessera_release section=missing_traces."}
		}
	}
	if p.breaking {
		if c == nil || c.BreakingCoverage == nil {
			return &commandError{Code: "CALLER_COMPARISON_MISSING", Message: "No breaking operation coverage available. Upgrade the registry and repeat the live review."}
		}
		if gap := c.BreakingCoverage.Gap(); gap != "" {
			return &commandError{Code: "MISSING_BREAKING_CALLERS", Message: gap + ". Inspect tessera_release section=missing_callers."}
		}
	}
	if p.freeze {
		if err := checkCallerFreeze(c); err != nil {
			return err
		}
	}
	if !p.conditions {
		return nil
	}
	if c == nil || !c.IncludesAdditions || c.Agreements == nil {
		return &commandError{Code: "CALLER_COMPARISON_MISSING", Message: "The registry must support caller agreement coverage. Upgrade the server."}
	}
	a := c.Agreements
	if c.CurrentLinks <= 0 {
		return &commandError{Code: "NO_SPECIFIC_CALLERS", Message: "No active specific caller links in scope. Verify discovery and declarations for these operations."}
	}
	if a.Declared != c.CurrentLinks || a.Conditioned != c.CurrentLinks {
		return &commandError{Code: "CALLER_CONDITIONS_MISSING", Message: fmt.Sprintf("%d active operation links, %d declared, %d with release conditions. Inspect tessera_release section=agreements.", c.CurrentLinks, a.Declared, a.Conditioned)}
	}
	return nil
}

func checkCallerFreeze(c *coordinator.CallerChanges) error {
	if c == nil || !c.IncludesAdditions {
		return &commandError{Code: "CALLER_COMPARISON_MISSING", Message: "Server did not return a live caller comparison covering operation additions. Check the server version and the release review."}
	}
	if c.Stable() {
		return nil
	}
	return &commandError{Code: "CALLER_EVIDENCE_CHANGED", Message: fmt.Sprintf("%s. Inspect the changed operations before deployment.", callerSummary(c))}
}

func callerSummary(c *coordinator.CallerChanges) string {
	text := fmt.Sprintf("%d new operation links, %d operations with more unconfirmed spans, %d missing comparisons", c.NewLinks, c.IncreasedUnconfirmed, c.Incomparable)
	if first := c.Example; first != nil {
		text += fmt.Sprintf(" · %s %s", first.Kind, first.Operation)
		if first.ConsumerID != "" {
			text += " · " + first.ConsumerID
		}
	}
	return text
}

func (p callerPolicy) printChanges(out io.Writer, c *coordinator.CallerChanges) {
	if c == nil {
		return
	}
	fmt.Fprintf(out, "  Changed operations · %d active caller links at review, %d now · %d operations with server traffic\n", c.ReviewedLinks, c.CurrentLinks, c.ObservedOperations)
	if gap := c.BreakingCoverage.Gap(); gap != "" {
		fmt.Fprintln(out, "  Coverage gap · "+gap)
	}
	if p.traceAge > 0 {
		fmt.Fprintf(out, "  Maximum age of linked traces · %s\n", p.traceAge)
	}
	if b := c.BreakingCoverage; b != nil && b.Operations > 0 && b.TraceLinked != nil {
		fmt.Fprintf(out, "  Linked traces · %d of %d breaking operations · %d with unconfirmed spans\n", *b.TraceLinked, b.Operations, b.WithUnconfirmed)
	}
	if !c.Stable() {
		fmt.Fprintln(out, "  "+callerSummary(c))
	}
}

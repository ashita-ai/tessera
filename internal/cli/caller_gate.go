package cli

import (
	"fmt"
	"io"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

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

func printCallerChanges(out io.Writer, c *coordinator.CallerChanges) {
	if c == nil {
		return
	}
	fmt.Fprintf(out, "  Changed operations · %d active caller links at review, %d now · %d operations with server traffic\n", c.ReviewedLinks, c.CurrentLinks, c.ObservedOperations)
	if !c.Stable() {
		fmt.Fprintln(out, "  "+callerSummary(c))
	}
}

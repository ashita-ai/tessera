package coordinator

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestBreakingCoverageRequiresSpecificLinksForEachInterface(t *testing.T) {
	ch := &domain.DiffChange{Code: "REMOVED"}
	changes := []breakingChange{
		{"api", "api", "GET /items/{id}", ch}, {"api", "api", "GET /items/{id}", ch},
		{"admin", "admin", "GET /items/{id}", ch}, {"api", "api", "", ch},
	}
	row := EvidenceRow{ConsumerID: "agent", InterfaceID: "api", Operation: "GET /items/{id}", Match: "route_template", Status: domain.DepActive, Source: "static"}
	for _, match := range []string{"ambiguous_route", "unscoped_interface", "declared_wildcard", "unknown_operation"} {
		other := row
		other.Match = match
		other.InterfaceID = "admin"
		c := breakingCoverage(changes, ReleaseEvidence{Rows: []EvidenceRow{row, row, other}})
		if c.Operations != 2 || c.WithoutCaller != 1 || c.Unscoped != 1 || len(c.Gaps) != 2 || c.Example.InterfaceID != "admin" || c.Gaps[1].Operation != "" || c.Gap() == "" {
			t.Fatalf("%s %+v", match, c)
		}
	}
	row.Status = domain.DepStale
	if c := breakingCoverage(changes, ReleaseEvidence{Rows: []EvidenceRow{row}}); c.WithoutCaller != 2 {
		t.Fatal(c)
	}
	old := CheckResult{SafeToShip: true, Changes: []domain.InterfaceChange{{Diff: domain.DiffResult{IsBreaking: true}}}}
	missing := old
	missing.RequireBreakingTraces()
	if missing.SafeToShip || !strings.Contains(missing.Summary, "Upgrade") {
		t.Fatal(missing)
	}
	old.RequireBreakingCallers()
	if old.SafeToShip || !strings.Contains(old.Summary, "Upgrade") {
		t.Fatal(old)
	}
}

func TestBreakingTraceRequiresBothEndsOfTheSameOperation(t *testing.T) {
	trace := EvidenceRow{ConsumerID: "shop", InterfaceID: "books", Operation: "GET /books/{id}", Match: "route_template", Status: domain.DepActive, Source: string(domain.SourceOTLP), ObservedCalls: 1, LinkedServerSpans: 1}
	server := EvidenceRow{InterfaceID: trace.InterfaceID, Operation: trace.Operation, Source: "server", Match: "operation", ObservedCalls: 2, LinkedServerSpans: 1, UnconfirmedServerSpans: 1}
	change := breakingChange{"books", "books", trace.Operation, &domain.DiffChange{Code: "REMOVED"}}
	changes := []breakingChange{change, change}
	coverage := func(rows ...EvidenceRow) *BreakingCoverage {
		return breakingCoverage(changes, ReleaseEvidence{Rows: rows})
	}
	c := coverage(server, trace)
	if c.Operations != 1 || *c.TraceLinked != 1 || c.WithUnconfirmed != 1 || c.TraceGap() != "" || len(c.TraceGaps) != 0 {
		t.Fatal(c)
	}
	for name, mutate := range map[string]func(*EvidenceRow, *EvidenceRow){
		"stale":                   func(client, _ *EvidenceRow) { client.Status = domain.DepStale },
		"unmatched client":        func(client, _ *EvidenceRow) { client.LinkedServerSpans = 0 },
		"impossible client count": func(client, _ *EvidenceRow) { client.LinkedServerSpans = 2 },
		"declaration":             func(client, _ *EvidenceRow) { client.Source = "declared" },
		"second interface":        func(client, _ *EvidenceRow) { client.InterfaceID = "admin" },
		"another operation":       func(client, _ *EvidenceRow) { client.Operation = "GET /authors" },
		"incomplete partition":    func(_, server *EvidenceRow) { server.UnconfirmedServerSpans = 0 },
		"other server":            func(_, server *EvidenceRow) { server.InterfaceID = "admin" },
		"unknown route":           func(_, server *EvidenceRow) { server.Match = "ambiguous_route" },
	} {
		t.Run(name, func(t *testing.T) {
			client, span := trace, server
			mutate(&client, &span)
			c := coverage(client, span)
			if *c.TraceLinked != 0 || c.TraceGap() == "" || len(c.TraceGaps) != 1 || c.TraceGaps[0].TraceGap == "" {
				t.Fatal(c)
			}
		})
	}
	if c := coverage(trace); c.TraceGaps[0].TraceGap != "no_server_span" {
		t.Fatal(c)
	}
	if c := coverage(server); c.TraceGaps[0].TraceGap != "no_linked_caller" {
		t.Fatal(c)
	}
	change.operation = "*"
	changes = append(changes, change)
	if c := coverage(trace, server); c.TraceGap() == "" || len(c.TraceGaps) != 1 || c.TraceGaps[0].TraceGap != "unknown_scope" {
		t.Fatal(c)
	}
}

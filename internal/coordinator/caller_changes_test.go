package coordinator

import (
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCompareReviewedCallers(t *testing.T) {
	caller := EvidenceRow{Source: "static", Match: "exact", ConsumerID: "reader", InterfaceID: "public", Operation: "GET /records/{id}", Status: domain.DepActive}
	trace := caller
	trace.Source = "otlp"
	trace.LinkedServerSpans = 2
	trace.ObservedCalls = 2
	anonymous := EvidenceRow{Source: "server", Match: "operation", InterfaceID: caller.InterfaceID, Operation: caller.Operation, ObservedCalls: 4, LinkedServerSpans: 2, UnconfirmedServerSpans: 2}
	other := trace
	other.InterfaceID = "admin"
	old := ReleaseEvidence{Rows: []EvidenceRow{caller, anonymous}}
	more := anonymous
	more.LinkedServerSpans += 10
	more.ObservedCalls += 10
	current := ReleaseEvidence{Rows: []EvidenceRow{more, caller, trace}}
	if result := compareCallers(old, current); !result.Stable() || result.ObservedOperations != 1 {
		t.Fatal(result)
	}
	more.UnconfirmedServerSpans++
	more.ObservedCalls++
	current.Rows = []EvidenceRow{more, caller, trace, other, other}
	result := compareCallers(old, current)
	if result.Stable() || result.NewLinks != 1 || result.IncreasedUnconfirmed != 1 || len(result.Changes) != 2 {
		t.Fatal(result)
	}
	// A wildcard and an ambiguous candidate cannot establish that the reader
	// had a specific link when the decision was recorded.
	for _, match := range []string{"declared_wildcard", "unknown_operation", "unscoped_interface", "ambiguous_route"} {
		old.Rows[0].Match = match
		r := compareCallers(old, ReleaseEvidence{Rows: []EvidenceRow{trace}})
		if r.NewLinks != 1 || r.Changes[0].ConsumerID != "reader" {
			t.Fatal(r)
		}
	}
	// A receipt predating the link split has no comparable count.
	old.Rows[1].LinkedServerSpans = 0
	old.Rows[1].UnconfirmedServerSpans = 0
	r := compareCallers(old, ReleaseEvidence{Rows: []EvidenceRow{anonymous}})
	if r.Stable() || r.Incomparable != 1 || r.IncreasedUnconfirmed != 0 {
		t.Fatal(r)
	}
}

func TestCallerEvidenceNewOperationScope(t *testing.T) {
	const old = "GET /orders/{id}"
	const fresh = "GET /summary/{id}"
	base := newActiveOperations()
	base.add("public", []domain.Operation{{Key: old}})
	additions := proposedOperations{"public": {{Key: "GET /orders/current"}, {Key: fresh}}, "admin": {{Key: fresh}}}
	deps := []domain.ServiceDependency{
		{ID: "lib", ConsumerServiceID: "reader", OperationKey: "GET /summary/private", Source: domain.SourceOTLP, Status: domain.DepActive, CallCount: 1, LinkedServerSpans: 1},
		{ID: "cli", ConsumerServiceID: "reader", OperationKey: fresh, InterfaceID: "admin", Source: domain.SourceDeclared, Status: domain.DepActive},
	}
	b := newEvidenceBuilder(deps)
	b.added = additions.additions(base)
	changes := []changeScope{{iface: "public", all: true}, {iface: "admin", all: true}}
	b.observe([]domain.ObservedOperation{{OperationKey: "GET /orders/current", CallCount: 1}, {OperationKey: "GET /summary/private", CallCount: 1}}, base, changes, nil)
	for _, dep := range deps {
		b.consider(dep, changes, base)
	}
	evidence := b.finish(deps)
	var matchedOld, ambiguous, unscoped int
	for _, r := range evidence.Rows {
		if r.LinkedServerSpans != 0 {
			t.Fatalf("unscoped request linked across two interfaces: %+v", r)
		}
		switch r.Operation {
		case old:
			matchedOld++
		case fresh:
			switch r.Match {
			case "ambiguous_route":
				ambiguous++
			case "unscoped_interface":
				unscoped++
			}
		default:
			t.Fatalf("unexpected operation %+v", r)
		}
	}
	delta := compareCallers(ReleaseEvidence{}, evidence)
	if matchedOld != 1 || ambiguous != 2 || unscoped != 2 || delta.NewLinks != 1 {
		t.Fatalf("evidence %+v, changes %+v", evidence, delta)
	}
	for _, item := range delta.Changes {
		if item.Kind == "new_link" && (item.InterfaceID != "admin" || item.Source != "declared") {
			t.Fatal(item)
		}
	}
}

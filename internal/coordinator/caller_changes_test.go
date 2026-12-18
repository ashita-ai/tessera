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

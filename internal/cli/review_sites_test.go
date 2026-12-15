package cli

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

func TestWireReviewRetainsSecondRequestAndItsWatch(t *testing.T) {
	const op = "GET /books"
	const server = "catalog/server.go"
	tree := fstest.MapFS{server: {Data: []byte(`package catalog
func register() { mux.HandleFunc("GET /books", list) }
func list() {}`)}}
	first := domain.InferredDepInfo{Source: "code:http", Consumer: "reader", Producer: "catalog", OperationKey: op, Evidence: "reader/create.go:5"}
	second := first
	second.Evidence = "reader/status.go:8"
	found := &discovery.AutoDetectResult{
		RouteLocations: map[string]map[string]string{"catalog": {op: server + ":2"}},
		Dependencies:   []domain.InferredDepInfo{first},
		CallSites:      []domain.InferredDepInfo{first, second},
	}
	idx := indexWireCalls(tree, found)
	site := wireSite{Uses: []wireuse.Use{{Kind: "JSON decode", Location: "reader/status.go:11", Request: second.Evidence}}}
	scan := &reviewWireScan{Groups: []wireGroup{{Kind: "removed", Before: "cost", Changes: []wireSite{site}}}}
	idx.match(scan, false)
	calls := scan.Groups[0].Changes[0].Calls
	if len(calls) != 1 || calls[0].Call != second.Evidence || calls[0].Operation != op || calls[0].Role != "response" {
		t.Fatalf("lost the actual request used by the decoder: %+v", calls)
	}
	r := &reviewReport{WireScan: scan, RouteScan: &reviewRouteScan{}}
	w := evaluateWatch(r, operationWatch{Service: "catalog", Operation: op, Mode: "any", RegistrationFile: server}, true, nil)
	if w.Signal != "source_hint" || !slices.Equal(w.Callers, []string{"reader"}) || len(w.Reasons) != 1 || !strings.Contains(w.Reasons[0], "reader/status.go:11") {
		t.Fatalf("missed response decoder in watch: %+v", w)
	}
	// A decoder in the handler has no corresponding unique client line.
	key := handlerKey{"catalog", "list"}
	if h := idx.handlers[key]; len(h) != 1 || h[0].Consumer != "reader" || h[0].Call != "" {
		t.Fatalf("handler incorrectly attributed to a single request: %+v", h)
	}
	other := first
	other.Consumer, other.Evidence = "other", "other/client.go:4"
	found.CallSites = []domain.InferredDepInfo{first, other, second}
	if h := indexWireCalls(tree, found).handlers[key]; len(h) != 1 || h[0].Consumer != "" || h[0].Call != "" {
		t.Fatalf("handler incorrectly attributed to a single consumer: %+v", h)
	}
}

func TestReviewBriefPagesDistinctSitesAcrossConsumers(t *testing.T) {
	const op = "GET /books"
	call := func(consumer, site string) domain.InferredDepInfo {
		return domain.InferredDepInfo{Consumer: consumer, Producer: "catalog", OperationKey: op, Source: "code:http", Evidence: site}
	}
	calls := []domain.InferredDepInfo{
		call("app", "a.ts:1"), call("app", "a.ts:2"), call("app", "a.ts:3"), call("app", "a.ts:4"), call("web", "web.ts:2"),
	}
	declaration := call("app", "app/tessera.yaml")
	declaration.Source, declaration.UsedFields = "tessera.yaml", []string{"cost"}
	change := domain.DiffChange{Operation: op, Severity: domain.SeverityBreaking, Code: "RESPONSE_FIELD_REMOVED", Direction: "response", FieldPath: "cost"}
	unrelated := call("other", "other.ts:1")
	unrelated.OperationKey = "GET /unrelated"
	r := reviewReport{
		Breaking: 1,
		Files: []reviewFile{{
			Path: "openapi.yaml", Diff: &domain.DiffResult{Changes: []domain.DiffChange{change}},
			Callers: append(slices.Clone(calls), unrelated), declarations: []domain.InferredDepInfo{declaration},
		}},
		RouteScan: &reviewRouteScan{
			Removed:       []discovery.RouteRemoval{{ServiceName: "catalog", Route: op, Location: "server.go:2", Callers: calls}},
			editedCallers: []discovery.RouteCallers{{ServiceName: "catalog", Route: op, Location: "server.go:3", Callers: calls}},
		},
	}
	b, err := r.brief(briefPage{limit: 5}, false)
	if err != nil || b.Gate != "fail" || len(b.Findings) != 3 {
		t.Fatalf("brief: %+v %v", b, err)
	}
	for _, f := range b.Findings {
		if f.More != 2 || len(f.Evidence) != 3 || f.Evidence[0].Call != "a.ts:1" || f.Evidence[1].Call != "web.ts:2" || f.Evidence[2].Call != "a.ts:2" {
			t.Fatalf("short preview failed to cover both consumers: %+v", f)
		}
		var got []string
		for offset := 0; ; {
			page, err := r.brief(briefPage{id: f.ID, limit: 2, offset: offset}, false)
			if err != nil || len(page.Findings) != 1 || page.Findings[0].ID != f.ID {
				t.Fatalf("finding %s offset %d: %+v %v", f.ID, offset, page, err)
			}
			for _, e := range page.Findings[0].Evidence {
				if f.Kind == "breaking" {
					if len(got) == 0 {
						if e.Declaration != declaration.Evidence || e.FieldUsage != "declared" {
							t.Fatalf("missing declared field: %+v", e)
						}
					} else if e.Declaration != "" || e.FieldUsage != "unverified" {
						t.Fatalf("attributed field access to a specific line: %+v", e)
					}
				}
				got = append(got, e.Call)
			}
			if page.Next == 0 {
				break
			}
			if page.Next <= offset || page.Next > len(calls) {
				t.Fatalf("invalid next offset: %d", page.Next)
			}
			offset = page.Next
		}
		if !slices.Equal(got, []string{"a.ts:1", "web.ts:2", "a.ts:2", "a.ts:3", "a.ts:4"}) {
			t.Fatalf("%s evidence: %v", f.Rule, got)
		}
	}
}

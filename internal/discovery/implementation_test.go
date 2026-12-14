package discovery

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestImplementationCoverage(t *testing.T) {
	doc := func(path, paths string) AutoDetectSpec {
		return AutoDetectSpec{ServiceName: "books", Protocol: domain.ProtocolOpenAPI, RelPath: path, Content: "openapi: 3.0.3\ninfo: {title: Books, version: 1.0.0}\nservers: [{url: https://api.example.test/v2}]\npaths:\n" + paths}
	}
	byID := doc("books.yaml", "  /books/{isbn}: {get: {responses: {'200': {description: Book}}}}\n")
	list := doc("list.yaml", "  /books: {get: {responses: {'200': {description: List}}}}\n")
	res := &AutoDetectResult{
		RouteLocations: map[string]map[string]string{"books": {
			"GET /v2/books/{id}": "server.go:1", "GET /books": "server.go:2",
			"DELETE /books/{id}": "server.go:3", "GET /books/new": "server.go:4",
		}, "other": {"GET /tasks": "index.js:3"}},
		Specs: []AutoDetectSpec{byID, list, doc("inferred:other/openapi.yaml", "  /new: {get: {}}\n")},
	}
	matches, findings := compareImplementations(res)
	if len(matches) != 2 || matches[0].Route != "GET /books" || matches[1] != (domain.RouteMatch{
		ServiceName: "books", Route: "GET /v2/books/{id}", Location: "server.go:1", Operation: "GET /books/{isbn}", SpecPath: "books.yaml",
	}) {
		t.Fatalf("source to contract links: %+v", matches)
	}
	res.RouteMatches = matches
	if got := res.ToScanResponse(false, nil).RouteMatches; len(got) != 2 || got[1] != matches[1] {
		t.Fatalf("scan omitted source location: %+v", got)
	}
	res.Specs = append(res.Specs, doc("another.yaml", "  /books: {get: {}}\n"))
	if got, _ := compareImplementations(res); len(got) != 1 || got[0].SpecPath != "books.yaml" {
		t.Fatalf("ambiguous contract owner: %+v", got)
	}
	if len(findings) != 2 || findings[0].Code != "UNDOCUMENTED_ROUTE" || findings[0].Location != "server.go:3" || findings[0].SpecPath != "" || findings[1].Operation != "GET /books/new" {
		t.Fatalf("comparison across owned specs: %+v", findings)
	}
	res.Specs = []AutoDetectSpec{doc("different.yaml", "  /other: {get: {}}\n")}
	if matches, got := compareImplementations(res); len(matches) != 0 || len(got) != 1 || got[0].Code != "ROUTE_PREFIX_UNVERIFIED" {
		t.Fatalf("expected a single prefix diagnostic, got %+v", got)
	}
	res.Specs = []AutoDetectSpec{byID, doc("dup.yaml", "  /item: {get: {}}\n  /item: {delete: {}}\n")}
	if matches, got := compareImplementations(res); len(matches) != 0 || len(got) != 1 || got[0].Code != "INVALID_OPENAPI" || got[0].SpecPath != "dup.yaml" || !strings.Contains(got[0].Message, "line") {
		t.Fatalf("invalid baseline should suppress uncertain route alerts: %+v", got)
	}
}

func TestSnapshotUsageAndCalledRoutesWithDuplicatePaths(t *testing.T) {
	raw := `openapi: 3.0.3
info: {title: Books, version: 1.0.0}
paths:
  /books: {get: {}}
  /books: {post: {}}
  /books/{isbn}: {get: {}}
  /collections: {get: {}}
`
	r := &AutoDetectResult{
		Specs:           []AutoDetectSpec{{Protocol: domain.ProtocolOpenAPI, ServiceName: "books", RelPath: "api.yml", Content: raw}},
		RouteLocations:  map[string]map[string]string{"books": {"GET /books": "router.go:7", "POST /books": "router.go:8", "GET /books/{id}": "router.go:9", "PATCH /books/{id}": "router.go:10", "GET /health": "router.go:11"}},
		ClientSnapshots: []domain.ClientSnapshot{{Consumer: "reader", Producer: "books", MissingOperations: []string{"GET /books/{isbn}", "GET /collections", "POST /books"}}},
		Dependencies: []domain.InferredDepInfo{
			{Consumer: "reader", Producer: "books", OperationKey: "GET /books/{id}", Source: "code:http", Evidence: "api.ts:12"},
			{Consumer: "other", Producer: "books", OperationKey: "GET /collections", Source: "code:http", Evidence: "client.go:2"},
			{Consumer: "reader", Producer: "warehouse", OperationKey: "POST /books", Source: "code:http", Evidence: "api.ts:24"},
			{Consumer: "editor", Producer: "books", OperationKey: "PATCH /books/{id}", Source: "code:http", Evidence: "api.ts:17"},
			{Consumer: "admin", Producer: "books", OperationKey: "PATCH /books/{id}", Source: "code:http", Evidence: "edit.ts:31"},
		},
	}
	markUsedGaps(r)
	markUsedGaps(r)
	if uses := r.ClientSnapshots[0].UsedMissingOperations; len(uses) != 1 || uses[0] != "GET /books/{isbn}" {
		t.Fatalf("usage attributed incorrectly: %v", uses)
	}
	_, got := compareImplementations(r)
	if len(got) != 2 || got[0].Code != "INVALID_OPENAPI" || got[1].Code != "CALLED_ROUTE_UNDOCUMENTED" || got[1].Location != "router.go:10" || !strings.Contains(got[1].Message, "admin, editor") {
		t.Fatalf("expected only the invalid spec and a corroborated call gap: %+v", got)
	}
	r.Specs[0].Content = "openapi: 3.0.3\npaths: ["
	if _, got := compareImplementations(r); len(got) != 1 || got[0].Code != "INVALID_OPENAPI" {
		t.Fatalf("made a claim against unreadable paths: %+v", got)
	}
}

func TestIndirectPathItemsWithDuplicateKeys(t *testing.T) {
	const raw = `openapi: 3.1.0
info: {title: Books, version: 1.0.0}
servers: [{url: https://api.example.test/v2}]
components:
  pathItems:
    read: &read
      get: {}
paths:
  /books: {get: {}}
  /authors/{name}: {$ref: '#/components/pathItems/read'}
  /editors: *read
  /translations:
    <<: *read
`
	spec := AutoDetectSpec{ServiceName: "books", Protocol: domain.ProtocolOpenAPI, RelPath: "books.yaml", Content: raw}
	sig := &codeSignals{routes: map[string]bool{"GET /authors/{id}": true, "GET /editors": true, "GET /translations": true}}
	inv := inventory(spec, sig)
	if len(inv.operations) != 4 || !inv.implemented["GET /authors/{name}"] || !inv.implemented["GET /editors"] || !inv.implemented["GET /translations"] {
		t.Errorf("lost referenced operations from a valid inventory: %+v", inv)
	}
	spec.Content += "  /books: {post: {}}\n"
	partial := inventory(spec, nil)
	if extra := operationDifference(inv, partial); len(extra) > 0 {
		t.Errorf("reported unresolved paths as client-only operations: %v", extra)
	}
	if missing := operationDifference(partial, inv); len(missing) != 1 || missing[0] != "POST /books" {
		t.Errorf("lost a known client gap: %v", missing)
	}
	locations := map[string]string{
		"GET /v2/books": "routes.go:2", "GET /v2/authors/{id}": "routes.go:3",
		"GET /v2/editors": "routes.go:4", "GET /v2/translations": "routes.go:5", "GET /v2/other": "routes.go:6",
	}
	r := &AutoDetectResult{Specs: []AutoDetectSpec{spec}, RouteLocations: map[string]map[string]string{"books": locations}}
	for k := range locations {
		r.Dependencies = append(r.Dependencies, domain.InferredDepInfo{Consumer: "client", Producer: "books", OperationKey: k, Source: "code:http", Evidence: "client.go:12"})
	}
	matches, got := compareImplementations(r)
	if len(matches) > 0 || len(got) != 2 || got[0].Code != "INVALID_OPENAPI" || got[1].Code != "CALLED_ROUTE_UNDOCUMENTED" || got[1].Operation != "GET /v2/other" {
		t.Fatalf("expected the duplicate diagnostic and only the independent gap: %+v", got)
	}
}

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
	findings := collectImplementationFindings(res)
	if len(findings) != 2 || findings[0].Code != "UNDOCUMENTED_ROUTE" || findings[0].Location != "server.go:3" || findings[0].SpecPath != "" || findings[1].Operation != "GET /books/new" {
		t.Fatalf("comparison across owned specs: %+v", findings)
	}
	res.Specs = []AutoDetectSpec{doc("different.yaml", "  /other: {get: {}}\n")}
	if got := collectImplementationFindings(res); len(got) != 1 || got[0].Code != "ROUTE_PREFIX_UNVERIFIED" {
		t.Fatalf("expected a single prefix diagnostic, got %+v", got)
	}
	res.Specs = []AutoDetectSpec{byID, doc("dup.yaml", "  /item: {get: {}}\n  /item: {delete: {}}\n")}
	if got := collectImplementationFindings(res); len(got) != 1 || got[0].Code != "INVALID_OPENAPI" || got[0].SpecPath != "dup.yaml" || !strings.Contains(got[0].Message, "line") {
		t.Fatalf("invalid baseline should suppress uncertain route alerts: %+v", got)
	}
}

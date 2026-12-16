package discovery

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRouteTestReferencesAreMethodAndPathSpecific(t *testing.T) {
	data := fstest.MapFS{}
	add := func(name, body string) { data[name] = &fstest.MapFile{Data: []byte(body)} }
	add("tests/test_catalog.py", `# ("GET", "/books")
"""
("GET", "/books")
"""
retired = [
    ("GET", "/books"),
    ("POST", "/books"),
    ("GET", "/books/extra"),
    ("GET", "/books"),
]`)
	add("app.test.ts", `// client.get('/books')
client.delete('/books')
client.post('/books?token=hidden')
client.get('/books' + id)
client.get('/books')`)
	add("check_test.go", `package check
/* client.get("/books") */
func check(){ _ = httptest.NewRequest(http.MethodGet, "/books",nil) }`)
	add("lib.ts", `client.get("/books")`)
	add("test_data.json", `["GET /books"]`)
	add("client.spec.js", `client.delete("/other")
client.post("/books")`)
	add("test_other.py", `client.get("/other")
client.request("POST", "/books")`)
	add("test_big.py", strings.Repeat(" ", 256<<10)+`client.get("/books")`)
	add("test_unselected.py", `client.get("/books")`)
	files := []string{"test_other.py", "test_data.json", "lib.ts", "test_big.py", "check_test.go", "client.spec.js", "app.test.ts", "tests/test_catalog.py", "app.test.ts"}
	removed := []RouteRemoval{{Route: "GET /books"}, {Route: "POST /books"}, {Route: "DELETE /books"}, {Route: "GET /other"}, {Route: "GET /other"}}
	AnnotateRouteTests(t.Context(), data, removed, files)
	for i, want := range [][]string{
		{"app.test.ts:5", "check_test.go:3", "tests/test_catalog.py:6"},
		{"client.spec.js:2", "test_other.py:2", "tests/test_catalog.py:7"},
		{"app.test.ts:2"}, nil, nil,
	} {
		if got := removed[i]; !slices.Equal(got.TestReferences, want) || len(got.Callers) > 0 || len(got.Probes) > 0 {
			t.Errorf("route %d: %+v, want %v", i, got, want)
		}
	}
}

func TestRouteTestSamplesBounded(t *testing.T) {
	tree := fstest.MapFS{}
	files := []string{"d.test.ts", "b.test.ts", "e.test.ts", "a.test.ts", "c.test.ts"}
	for _, file := range files {
		tree[file] = &fstest.MapFile{Data: []byte(`client.get("/books")`)}
	}

	routes := []RouteRemoval{{Route: "GET /books"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	AnnotateRouteTests(ctx, tree, routes, files)
	if routes[0].TestReferences != nil {
		t.Fatal("read after cancellation")
	}
	AnnotateRouteTests(t.Context(), tree, routes, files)
	if got := routes[0].TestReferences; !slices.Equal(got, []string{"a.test.ts:1", "b.test.ts:1", "c.test.ts:1"}) {
		t.Fatal(got)
	}
}

func TestRouteTestGoRawStringsAndRunes(t *testing.T) {
	tree := fstest.MapFS{
		"api_test.go": &fstest.MapFile{Data: []byte("package api\n" +
			"var raw = `C:\\`\n" +
			"var tmpl = `${unclosed`\n" +
			"var q = '\"'\n" +
			"func check() {\n" +
			"\t_ = httptest.NewRequest(http.MethodGet, `/books`, nil)\n" +
			"\t_ = httptest.NewRequest(http.MethodPost, \"/orders\", nil)\n" +
			"}\n")},
	}
	removed := []RouteRemoval{{Route: "GET /books"}, {Route: "POST /orders"}}
	AnnotateRouteTests(t.Context(), tree, removed, []string{"api_test.go"})
	if !slices.Equal(removed[0].TestReferences, []string{"api_test.go:6"}) ||
		!slices.Equal(removed[1].TestReferences, []string{"api_test.go:7"}) {
		t.Fatalf("Go raw strings/runes broke route test scan: %+v", removed)
	}
}

package localreview

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestImpactMultilineHTTPArgument(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", `services:
  catalog:
    build: ./catalog
  reader:
    build: ./reader
`)
	p.write("catalog/server.go", `package catalog
import "net/http"
func routes(m *http.ServeMux) {
 m.HandleFunc("GET /books", books)
 m.HandleFunc("GET /authors", authors)
}
`)
	p.write("reader/client.ts", `export async function load(id:string){
 const books = await fetchPages<Book>(
   `+"`"+`http://catalog/books?marker_query=`+"$"+`{encodeURIComponent(id)}`+"`"+`,
   { headers: { marker_header: id } }
 )
 const authors = await fetch(
   "http://catalog/authors",
   { method: "GET" }
 )
 return {authors,books}
}
fetch("http://catalog/books"); fetch(
  "http://catalog/authors"
)
`)
	p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		line    int
		op, loc string
	}{
		{2, "GET /books", "reader/client.ts:2"},
		{3, "GET /books", "reader/client.ts:2"},
		{4, "", ""},
		{6, "GET /authors", "reader/client.ts:6"},
		{7, "GET /authors", "reader/client.ts:6"},
		{8, "", ""},
		{10, "", ""},
		{13, "", ""}, // Two calls on one source line are ambiguous.
	} {
		v, err := project.Impact(t.Context(), "reader/client.ts", tt.line, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		r := v.(ImpactReport)
		raw, err := json.Marshal(r)
		if err != nil || strings.Contains(string(raw), "marker_") {
			t.Fatalf("unexpected data in impact %s %v", raw, err)
		}
		if tt.op == "" {
			if r.Total != 0 {
				t.Errorf("unexpected match for line %d: %s", tt.line, raw)
			}
			continue
		}
		if r.Total != 1 {
			t.Errorf("line %d got %d matches", tt.line, r.Total)
			continue
		}
		h := r.Results[0]
		if h.Operation != tt.op || len(h.Calls) != 2 || h.Calls[1].Location != "reader/client.ts:12" || h.Calls[1].URLLine != 0 || h.Calls[0].Location != tt.loc || (tt.line == 3 || tt.line == 7) && h.Calls[0].URLLine != tt.line || !slices.Contains(h.MatchedBy, "caller") {
			t.Errorf("line %d got %+v", tt.line, h)
		}
	}
}

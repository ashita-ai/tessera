package localreview

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestImpactHTTPFirstResult(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.org/shop\ngo 1.24\n")
	p.write("compose.yaml", `services:
  catalog:
    build: ./catalog
  reader:
    build: ./reader
`)
	p.write("catalog/models/item.go", `package models

type Item struct {
 State string
}
type Internal struct {
 Debug string
}
type Discarded struct {
 Count int
}
type Control struct {
 Value string
}
`)
	p.write("catalog/models/query.go", `package models

func List() ([]*Item, Internal, error) {return nil, Internal{},nil}
func GetControl() (Control,error) {return Control{},nil}
func LocalOnly() (Discarded,error) {return Discarded{},nil}
`)
	p.write("catalog/routes.go", `package catalog

import (
 j "encoding/json"
 "net/http"
 store "example.org/shop/catalog/models"
)

func register(mux *http.ServeMux) {
 mux.HandleFunc("GET /items", list())
 mux.HandleFunc("GET /control", control)
}

func list() http.HandlerFunc {
 return func(w http.ResponseWriter, r *http.Request) {
  items, page, err := store.List()
  if err != nil { return }
  for i := range items {items[i].State = "available"}
  _ = page
  _ = j.NewEncoder(w).Encode(items)
 }
}

func control(w http.ResponseWriter, r *http.Request) {
 _,_ = store.LocalOnly()
 _,_,_=store.List()
 c, err := store.GetControl()
 if err!=nil {return}
 j.NewEncoder(w).Encode(c)
}
`)
	p.write("reader/main.go", `package main
import "net/http"

func main(){
 http.Get("http://catalog/items")
 http.Get("http://catalog/control")
}
`)
	p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		file     string
		line     int
		op, kind string
	}{
		{"item.go", 4, "GET /items", "wire_type"},
		{"item.go", 7, "", ""},
		{"item.go", 10, "", ""},
		{"item.go", 13, "GET /control", "wire_type"},
		{"query.go", 3, "GET /items", "wire_result"},
		{"query.go", 4, "GET /control", "wire_result"},
		{"query.go", 5, "", ""},
	} {
		v, err := project.Impact(t.Context(), "catalog/models/"+tt.file, tt.line, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		r := v.(ImpactReport)
		if tt.op == "" {
			if r.Total != 0 {
				t.Errorf("%+v got %+v", tt, r.Results[0])
			}
			continue
		}
		if r.Total != 1 {
			t.Errorf("%+v got %d matches", tt, r.Total)
			continue
		}
		h := r.Results[0]
		if tt.op == "GET /items" && (h.HTTPResult == nil || *h.HTTPResult != (HTTPResultTrace{Result: "catalog/models/query.go:3", Call: "catalog/routes.go:16", Encode: "catalog/routes.go:20"})) {
			t.Errorf("incorrect response trace: %+v", h.HTTPResult)
		}
		if h.Operation != tt.op || !slices.Contains(h.MatchedBy, tt.kind) || len(h.Calls) != 1 || h.Calls[0].Consumer != "reader" || !strings.HasPrefix(h.Calls[0].Location, "reader/main.go:") {
			t.Errorf("%+v got %+v", tt, h)
		}
	}
}

func TestImpactHTTPResultControls(t *testing.T) {
	const call = "x, _ := source.List(); "
	const encode = "json.NewEncoder(w).Encode(x)"
	const sig = "func List() (Item,error) {return Item{}, nil}"
	const types = "package source\ntype Item struct { Value string }\n"
	const file = "source/type.go"
	const handler = "api/routes.go"
	op := reviewOperation{service: "service", key: "GET /values"}
	hits := map[reviewOperation]*ImpactHit{op: {Registrations: []ImpactRegistration{{Handler: &discovery.HandlerSpan{File: handler, Start: 3, End: 3}}}}}
	for _, tc := range []struct {
		name, stmt, fn, extra string
		want                  bool
	}{
		{"direct", call + encode, sig, "", true},
		{"second result", "_,x := source.List(); " + encode, "func List() (string, Item) {return \"\", Item{}}", "", false},
		{"reassigned", call + "if r==nil {x = fallback()}; " + encode, sig, "", false},
		{"escape", call + "change(&x); " + encode, sig, "", false},
		{"different encoder", call + "other.NewEncoder(w).Encode(x)", sig, "", false},
		{"shadowed encoder", call + "json := logger; " + encode, sig, "", false},
		{"shadowed package", "source := local; " + call + encode, sig, "", false},
		{"buffer", call + "json.NewEncoder(buf).Encode(x)", sig, "", false},
		{"writer overwritten", call + "w = sink; " + encode, sig, "", false},
		{"closure", call + "go func(){" + encode + "}()", sig, "", false},
		{"duplicate struct", call + encode, sig, "type Item struct { Other int }", false},
		{"incompatible builds", call + encode, sig, "func List() (string,error){ return \"\",nil }", false},
		{"generic", call + encode, "func List[T any]() (Item, error) {return Item{},nil}", "", false},
		{"other package", call + encode, "func List() (different.Item,error) {panic(0)}", "", false},
		{"method", call + encode, "func (s Service) List() (Item,error) {return Item{},nil}", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{
				"go.mod":          {Data: []byte("module example.com/service\ngo 1.24\n")},
				file:              {Data: []byte(types)},
				"source/query.go": {Data: []byte("package source\n" + tc.fn)},
				"source/other.go": {Data: []byte("package source\n" + tc.extra)},
				handler:           {Data: []byte("package api\nimport (\"net/http\"; \"encoding/json\"; \"example.com/service/source\")\nfunc handler(w http.ResponseWriter, r *http.Request){ " + tc.stmt + " }\n")},
			}
			all, _ := indexGoWireDefs(files, hits)
			one := indexGoWireDefsForFile(files, hits, file)
			for _, defs := range []map[string][]wireDefHit{one, all} {
				if (len(defs[file]) != 0) != tc.want {
					t.Fatalf("got %+v", defs)
				}
			}
		})
	}
}

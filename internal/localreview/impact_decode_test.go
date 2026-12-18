package localreview

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestPrivateHandlerDecodeImpact(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module demo\n")
	const file = "services/catalog/types.go"
	p.write(file, `package catalog

type createRequest struct {
 ID string `+"`json:\"id\"`"+`
 Priority int `+"`json:\"priority\"`"+`
}

type cachedOrder struct {
 Price int `+"`json:\"price\"`"+`
}
`)
	p.write("services/catalog/server.go", `package catalog
import "encoding/json"
import "net/http"
func routes(mux *http.ServeMux){
 mux.HandleFunc("POST /orders", create())
 mux.HandleFunc("GET /orders", list)
}
func create() http.HandlerFunc {
 return func(w http.ResponseWriter, r *http.Request) {
  var in createRequest
  d:=json.NewDecoder(limit(w,r))
  d.DisallowUnknownFields()
  if err:=d.Decode(&in);err!=nil{return}
  var fromCache cachedOrder
  json.NewDecoder(cache.Body).Decode(&fromCache)
 }
}
func list(w http.ResponseWriter,r *http.Request){
 var unused createRequest
 _=unused
}
`)
	p.write("services/storefront/client.ts", `export const create = () => fetch("http://catalog/orders", { method: "POST" })
export const list = () => fetch("http://catalog/orders")
`)
	p.write("services/storefront/package.json", `{"name":"storefront"}`)
	p.write("compose.yaml", "services:\n  catalog:\n    build: ./services/catalog\n  storefront:\n    build: ./services/storefront\n")
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, head, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	got := runPreflight(t, project, mcp.PreflightRequest{File: file, Line: 5})
	if got.Impact == nil || got.Impact.Status != "located" || got.Impact.Total != 1 {
		t.Fatalf("private input unresolved: %+v", got.Impact)
	}
	h := got.Impact.Results[0]
	if h.Operation != "POST /orders" || len(h.Calls) != 1 || h.Calls[0].Location != "services/storefront/client.ts:1" || !slices.Contains(h.MatchedBy, "wire_type") {
		t.Fatalf("wrong operation: %+v", h)
	}
	d := h.HandlerDecode
	if d == nil || d.StrictAt != "services/catalog/server.go:12" || d.Location != "services/catalog/server.go:13" || d.Type != "createRequest" || d.Input != "wrapper" || !slices.ContainsFunc(got.Impact.Unknowns, func(note string) bool { return strings.Contains(note, "wrapper") }) {
		t.Fatalf("wrong decoder: %+v, %+v", d, got.Impact.Unknowns)
	}
	cache := runPreflight(t, project, mcp.PreflightRequest{File: file, Line: 9})
	if cache.Impact.Status != "unresolved" {
		t.Fatalf("cache overclaim: %+v", cache.Impact)
	}
}

func TestAmbiguousPrivateDecodeTargets(t *testing.T) {
	for _, tt := range []struct{ name, additional string }{
		{"one", ""},
		{"other build", "package catalog\ntype request struct{ Alternative bool }"},
		{"alias", "package catalog\ntype request = Another"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("go.mod", "module demo\n")
			p.write("server.go", `package catalog
import "encoding/json"
import "net/http"
func routes(mux *http.ServeMux){
 mux.HandleFunc("POST /orders", create)
}
func create(w http.ResponseWriter,r *http.Request){
 var in request
 json.NewDecoder(r.Body).Decode(&in)
}
`)
			p.write("request.go", "package catalog\ntype request struct { ID string `json:\"id\"` }\n")
			if tt.additional != "" {
				p.write("other_linux.go", tt.additional)
			}
			head := p.save()
			project, err := NewProject(t.Context(), p.dir, head, "", false, false)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := project.Impact(t.Context(), "request.go", 2, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			h := raw.(ImpactReport)
			if tt.additional != "" {
				if h.Total != 0 {
					t.Fatal(h.Results[0])
				}
			} else if h.Total != 1 || h.Results[0].HandlerDecode == nil || h.Results[0].HandlerDecode.Input != "body" || h.Results[0].HandlerDecode.StrictAt != "" {
				t.Fatalf("direct input lost: %+v", h)
			}
		})
	}
}

func TestPrivateRequestThroughLocalHelper(t *testing.T) {
	const reader = `package catalog
import (
 "encoding/json"
 "net/http"
)
func read(w http.ResponseWriter, r *http.Request, dst any) error {
 r.Body = http.MaxBytesReader(w,r.Body,1024)
 d:=json.NewDecoder(r.Body)
 d.DisallowUnknownFields()
 return d.Decode(dst)
}
`
	const handler = `package catalog
import "net/http"
type update struct{ ID string ` + "`json:\"id\"`" + ` }
func routes(mux *http.ServeMux){
 mux.HandleFunc("PUT /orders", edit)
 mux.HandleFunc("GET /orders", list)
}
func edit(w http.ResponseWriter, r *http.Request) {
 var data update
 if err:=read(w,r,&data);err!=nil{return}
}
func list(w http.ResponseWriter, r *http.Request) {
 var unrelated update
 log(w,r,&unrelated)
}
`
	for _, tt := range []struct {
		name, helper, client, extra string
		want                        bool
	}{
		{"same-package helper", reader, handler, "", true},
		{"cache", strings.Replace(reader, "json.NewDecoder(r.Body)", "json.NewDecoder(cache.Body)", 1), handler, "", false},
		{"different request", reader, strings.Replace(handler, "read(w,r,&data)", "read(w,other,&data)", 1), "", false},
		{"replaced target", strings.Replace(reader, "d:=", "dst=new(string)\n d:=", 1), handler, "", false},
		{"ambiguous build", reader, handler, "package catalog\nfunc read(w Writer,r Reader,v any)error{return nil}\n", false},
		{"function variable", reader, strings.Replace(handler, "var data update", "read:=other\nvar data update", 1), "", false},
		{"swapped positions", reader, strings.Replace(handler, "read(w,r,&data)", "read(w,&data,r)", 1), "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("go.mod", "module demo\n")
			p.write("server.go", tt.client)
			p.write("middleware.go", tt.helper)
			if tt.extra != "" {
				p.write("variant_linux.go", tt.extra)
			}
			head := p.save()
			project, err := NewProject(t.Context(), p.dir, head, "", false, false)
			if err != nil {
				t.Fatal(err)
			}
			got := runPreflight(t, project, mcp.PreflightRequest{File: "server.go", Line: 3})
			if !tt.want {
				if got.Impact.Status != "unresolved" {
					t.Fatal(got.Impact.Results)
				}
				return
			}
			if got.Impact.Total != 1 || got.Impact.Results[0].Operation != "PUT /orders" {
				t.Fatalf("expected PUT only: %+v", got.Impact)
			}
			d := got.Impact.Results[0].HandlerDecode
			if d == nil || d.Input != "helper" || d.Type != "update" || d.Call != "server.go:10" || d.Location != "middleware.go:10" || d.StrictAt != "middleware.go:9" {
				t.Fatal(d)
			}
		})
	}
}

package localreview

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

func TestBaseJSONCalls(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/app\n")
	const message = "package model\ntype Result struct { Cost string `json:\"cost\"` }"
	p.write("model/result.go", message)
	p.write("services/catalog/server.go", `package catalog
import "net/http"
import "encoding/json"
import "example.test/app/model"
func routes(mux *http.ServeMux){
 mux.HandleFunc("GET /books", list)
 mux.HandleFunc("POST /books", write)
}
func write(w http.ResponseWriter, r *http.Request){
 var result model.Result
 json.NewDecoder(r.Body).Decode(&result)
}`)
	p.write("services/reader/client.go", `package reader
import "net/http"
import "encoding/json"
import "example.test/app/model"
func list(c *http.Client) {
 req, err := http.NewRequest("GET", "http://catalog/books", nil)
 if err!=nil{return}
 resp,err:=c.Do(req)
 if err!=nil{return}
 defer resp.Body.Close()
 var result model.Result
 json.NewDecoder(resp.Body).Decode(&result)
}`)
	base := p.save()
	p.write("model/result.go", strings.Replace(message, "cost", "price", 1))
	p.write("services/reader/client.go", "package reader")
	head := p.save()
	r, err := Review(t.Context(), p.dir, Options{Head: head, Callers: true})
	if err != nil || r.CallerScan == nil || r.CallerScan.Commit != base || r.CallerScan.Error != "" || r.WireScan == nil || len(r.WireScan.Groups) != 1 {
		t.Fatalf("base comparison failed: %v %+v", err, r.CallerScan)
	}
	site := r.WireScan.Groups[0].Changes[0]
	if len(site.Calls) != 2 {
		t.Fatalf("missing base evidence: %+v, uses: %+v", site.Calls, site.Uses)
	}
	handler, response := site.Calls[0], site.Calls[1]
	if handler.Role != "handler" || handler.Operation != "POST /books" || handler.Registration != "services/catalog/server.go:7" || handler.Decode != "services/catalog/server.go:11" ||
		response.Role != "response" || response.Operation != "GET /books" || response.Call != "services/reader/client.go:6" || response.Decode != "services/reader/client.go:12" ||
		response.Consumer != "reader" || response.Producer != "catalog" || response.Registration != "services/catalog/server.go:6" {
		t.Fatalf("wrong matching: %+v", site.Calls)
	}
}

func TestWireIndexRejectsAmbiguousRequestLocations(t *testing.T) {
	found := &discovery.AutoDetectResult{
		Dependencies: []domain.InferredDepInfo{
			{Source: "code:http", Consumer: "a", Producer: "b", OperationKey: "GET /v1", Evidence: "app.go:4"},
			{Source: "code:http", Consumer: "a", Producer: "c", OperationKey: "GET /v1", Evidence: "app.go:4"},
			{Source: "code:grpc", Consumer: "a", Producer: "c", OperationKey: "catalog.Read", Evidence: "app.go:6"},
		},
	}
	idx := indexWireCalls(fstest.MapFS{}, found)
	site := WireSite{Uses: []wireuse.Use{
		{Kind: "JSON decode", Location: "app.go:8", Request: "app.go:4"},
		{Kind: "JSON decode", Location: "app.go:9", Request: "app.go:6"},
	}}
	scan := &WireScan{Groups: []WireGroup{{Changes: []WireSite{site}}}}
	idx.match(scan, false)
	if len(scan.Groups[0].Changes[0].Calls) != 0 {
		t.Fatal("ambiguous request produced a mapped call")
	}
}

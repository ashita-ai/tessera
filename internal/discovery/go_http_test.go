package discovery

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestGoRegistrationExpressions(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "routes.go", `package svc
func register(mux *http.ServeMux) {
	const detail = prefix + "/{id}"
	mux.HandleFunc("GET "+detail, read)
	mux.Handle(http.MethodDelete + " " + detail + "/lock", release)
	mux.Handle("/unrestricted", serve)
	mux.HandleFunc("GET "+runtimePath(), handler)
	for _,method:=range []string{http.MethodGet,http.MethodPut}{
		mux.HandleFunc(method+" /v2/prices", rate)
	}
	for _,method:=range []string{"GET",other}{
		mux.HandleFunc(method+" /unknown", rate)
	}
	for _,method:=range []string{"GET","PUT"}{
		method = override(method)
		mux.HandleFunc(method+" /override", rate)
	}
	for _,method:=range []string{"GET","PUT"}{
		if enabled(method) {
			mux.HandleFunc(method+" /conditional", rate)
		}
	}
}
func alternate(mux *http.ServeMux) {
	const detail = "/v2/users"
	mux.HandleFunc("POST "+detail, create)
}
func dynamic(mux *http.ServeMux, detail string){
	mux.HandleFunc("PATCH "+detail, update)
}
const prefix="/v2/items"
`)
	want := []string{"DELETE /v2/items/{id}/lock", "GET /v2/items/{id}", "GET /v2/prices", "POST /v2/users", "PUT /v2/prices"}
	if got := sortedKeys(sig.routes); !slices.Equal(got, want) {
		t.Fatalf("registered routes = %q, want %q", got, want)
	}
	if sig.locations["GET /v2/prices"] != "routes.go:9" || sig.locations["PUT /v2/prices"] != "routes.go:9" {
		t.Fatalf("incorrect registration locations: %+v", sig.locations)
	}
}

func TestGoRequestExpressions(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "client.go", `package svc
const prefix = "/v2"
func read(id string) {
	path:=prefix + "/items/" + url.PathEscape(id)
	client.request(ctx,http.MethodGet,path,nil)
}
func remove(id string) {
	const path = prefix + "/stores/"
	client.request(ctx,http.MethodDelete,path+id,nil)
}
func overwritten(id string) {
	path := "/v2/items/" + id
	path = resolve()
	client.request(ctx,http.MethodGet,path,nil)
}
func samples() {
	const path="/v2/statistics"
	client.do(ctx,path,http.MethodPost,nil)
}
func remote() {
	base:=os.Getenv("REMOTE_URL")
	path:=base+"/v2/export"
	http.NewRequest("GET",path,nil)
}
`)
	var got []string
	for _, call := range sig.calls {
		got = append(got, call.key)
	}
	want := []string{"GET /v2/items/{}", "DELETE /v2/stores/{}", "POST /v2/statistics", "GET /v2/export"}
	if !slices.Equal(got, want) || sig.calls[len(got)-1].env != "REMOTE_URL" {
		t.Fatalf("unexpected operations: %+v", sig.calls)
	}
}

func TestGoDynamicDetailRequiresDestination(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		file := filepath.Join(root, "services", name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("inventory/routes.go", `package inventory
func routes(){mux.HandleFunc("DELETE /items/{sku}", remove)}`)
	const source = `package client
func remove(sku string) {
	path := "/items/" + url.PathEscape(sku)
	client.request(ctx,http.MethodDelete,path,nil)
}`
	write("unresolved/main.go", source)
	write("configured/main.go", source)
	write("configured/tessera.yaml", "service: configured\ndependencies:\n  - service: inventory\n")
	write("known/main.go", `package known
func remove(sku string){http.NewRequest("DELETE","https://inventory/items/"+sku,nil)}`)
	res, err := AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	for _, d := range res.Dependencies {
		if d.OperationKey == "DELETE /items/{sku}" {
			callers = append(callers, d.Consumer)
		}
	}
	if !slices.Equal(callers, []string{"configured", "known"}) {
		t.Fatalf("wrong callers: %+v", res.Dependencies)
	}
}

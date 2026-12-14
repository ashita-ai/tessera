package discovery

import (
	"maps"
	"testing"
	"testing/fstest"
)

func TestGoRouteHandlers(t *testing.T) {
	tree := fstest.MapFS{
		"api/routes.go": {Data: []byte(`package api
import web "net/http"
type Server struct { items *Items }
func newServer(mux *web.ServeMux, auth Auth) *Server {
	c := buildItems()
	read := auth.readOnly()
	mux.Handle("GET /items", read(web.HandlerFunc(c.List)))
	mux.HandleFunc("POST "+paths.Save, save(db, auth))
	mux.HandleFunc("GET /info", info)
	mux.HandleFunc("GET /ignored", ignored)
	return &Server{items:c}
}
func save(db DB, auth Auth) web.HandlerFunc { return nil }
func (r *Routes) register(mux *web.ServeMux) {
	mux.Handle("DELETE /items",web.HandlerFunc(r.Delete))
}`)},
		"api/other.go": {Data: []byte(`package api
func register(mux *http.ServeMux, h *Admin) {
	//line fake.go:200
	mux.HandleFunc("POST /publish", h.Publish)
}`)},
	}
	want := map[string]string{
		"api/routes.go:7":  "Items.List",
		"api/routes.go:8":  "save",
		"api/routes.go:9":  "info",
		"api/routes.go:15": "Routes.Delete",
		"api/other.go:4":   "Admin.Publish",
	}
	locations := []string{"api/routes.go:7", "api/routes.go:7", "api/routes.go:8", "api/routes.go:9", "api/routes.go:15", "api/other.go:4"}
	if got := GoRouteHandlers(tree, locations); !maps.Equal(got, want) {
		t.Fatalf("handler symbols %v want %v", got, want)
	}
}

func TestGoRouteHandlersSkipAmbiguous(t *testing.T) {
	tree := fstest.MapFS{
		"routes.go": {Data: []byte(`package api
import ("net/http"; "example.org/external")
func register(mux *http.ServeMux, other *external.Client, fn http.HandlerFunc) {
	h := NewAdmin()
	mux.HandleFunc("GET /items", h.List)
	mux.HandleFunc("GET /items", other.List)
	mux.HandleFunc("GET /items", external.List)
	mux.HandleFunc("GET /items", fn)
	mux.HandleFunc("GET /items", first); mux.HandleFunc("POST /items", second)
	mux.HandleFunc("GET /items", func(w http.ResponseWriter, r *http.Request){})
	mux.Handle("GET /items", wrap(read, write))
	mux.Handle("GET /items", external.Build(db))
	mux.Handle("GET /items", build(db))
	mux.Handle("GET /items", external.HandlerFunc(read))
	http := other
	mux.Handle("GET /items", http.HandlerFunc(read))
	log.Info("GET /items", read)
	mux.Handle("GET /items", auth(read))
}
func auth(h http.Handler) http.Handler { return h }
func build(db DB) Thing { return nil }
`)},
		"invalid.go":     {Data: []byte("package api\nfunc routes(){mux.HandleFunc(\"GET /x\", read)")},
		"routes_test.go": {Data: []byte("package api\nfunc routes(){mux.HandleFunc(\"GET /x\", read)}")},
	}
	locs := []string{"routes.go:5", "routes.go:6", "routes.go:7", "routes.go:8", "routes.go:9", "routes.go:10", "routes.go:11", "routes.go:12", "routes.go:13", "routes.go:14", "routes.go:16", "routes.go:17", "routes.go:0", "routes.go:-1", "routes.go:line", "missing.go:1", "invalid.go:2", "routes_test.go:2", "../routes.go:1", "other.ts:2", ""}
	if got := GoRouteHandlers(tree, append(locs, "routes.go:18")); len(got) > 0 {
		t.Fatalf("unsafe symbols %v", got)
	}
}

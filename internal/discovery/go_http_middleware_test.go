package discovery

import (
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

const middlewareRoutes = `package service
import "net/http"
func (s *Server) register(mux *http.ServeMux) {
	mux.HandleFunc("POST /items", s.guard(s.create))
	mux.HandleFunc("GET /items", public(list))
	mux.HandleFunc("GET /health", s.health)
}`

const middlewareGuards = `package service
import h "net/http"
func (s *Server) guard(next h.HandlerFunc) h.HandlerFunc {
	return func(w h.ResponseWriter, r *h.Request) {
		if !s.allowed(r) {
			h.Error(w, "denied", 403)
			return
		}
		next(w, r)
	}
}
func public(next h.HandlerFunc) h.HandlerFunc {
	return func(w h.ResponseWriter, r *h.Request) { next(w, r) }
}`

const middlewareHandlers = `package service
import "net/http"
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(503)
}
func list(http.ResponseWriter, *http.Request) {}
func (s *Server) health(w http.ResponseWriter, r *http.Request) {}
func (s *Other) create(w http.ResponseWriter, r *http.Request) {}`

func TestGoHTTPMiddleware(t *testing.T) {
	tree := fstest.MapFS{
		"routes.go": {Data: []byte(middlewareRoutes)},
		"guard.go":  {Data: []byte(middlewareGuards)},
		"items.go":  {Data: []byte(middlewareHandlers)},
	}
	locs := []string{"routes.go:4", "routes.go:5", "routes.go:6"}
	want := map[string]HandlerSpan{
		"routes.go:4": {"items.go", "Server.create", 3, 5},
		"routes.go:5": {"items.go", "list", 6, 6},
		"routes.go:6": {"items.go", "Server.health", 7, 7},
	}
	if got := GoRouteSpans(tree, locs); !maps.Equal(got, want) {
		t.Fatalf("handler spans: %+v", got)
	}
	symbols := GoRouteHandlers(tree, locs)
	for loc, span := range want {
		if symbols[loc] != span.Name {
			t.Errorf("%s resolved to %q, want %q", loc, symbols[loc], span.Name)
		}
	}
	spans, writes := GoRouteStatusWrites(tree, locs)
	if !maps.Equal(spans, want) || len(writes[locs[0]]) != 1 || writes[locs[0]][0].Line != 4 || writes[locs[0]][0].Status != 503 {
		t.Fatalf("expected only the handler's status write: %+v %+v", spans, writes)
	}
}

func TestGoHTTPMiddlewareRejectsUnprovenForwarding(t *testing.T) {
	for _, tc := range []struct{ name, file, from, to string }{
		{"factory method", "guard.go", "next h.HandlerFunc", "next Callback"},
		{"shadowed function", "routes.go", `mux.HandleFunc("POST /items", s.guard(s.create))`, `public := other; mux.HandleFunc("POST /items", public(s.create))`},
		{"shadowed parameter", "guard.go", "w h.ResponseWriter, r *h.Request", "next h.ResponseWriter, r *h.Request"},
		{"external", "routes.go", "s.guard(s.create)", "ext.guard(s.create)"},
		{"nested", "routes.go", "s.guard(s.create)", "s.guard(public(s.create))"},
		{"two handlers", "routes.go", "s.guard(s.create)", "s.guard(s.create, list)"},
		{"dynamic handler", "routes.go", "s.guard(s.create)", "s.guard(choose())"},
		{"wrong receiver", "guard.go", "*Server", "*Other"},
		{"renamed import", "guard.go", "net/http", "example.org/http"},
		{"conditional", "guard.go", "package service", "//go:build local\n\npackage service"},
		{"duplicate", "guard.go", "func public", "func (*Server) guard() {}\nfunc public"},
		{"duplicate handler", "items.go", "*Other", "*Server"},
		{"incompatible handler", "items.go", "r *http.Request", "r *Request"},
		{"alternate return", "guard.go", "return func", "if flag { return fallback }; return func"},
		{"replace", "guard.go", "next(w, r)", "next = other; next(w, r)"},
		{"replace writer", "guard.go", "next(w, r)", "next(wrapped, r)"},
		{"replace request", "guard.go", "next(w, r)", "next(w, r.Clone(ctx))"},
		{"rebind", "guard.go", "next(w, r)", "r = modified; next(w, r)"},
		{"pass pointer", "guard.go", "s.allowed(r)", "s.allowed(&r)"},
		{"competing call", "guard.go", "s.allowed(r)", "s.other(w, r)"},
		{"competing guard", "guard.go", "h.Error(w, \"denied\", 403)", "other(w, r)"},
		{"escape", "guard.go", "s.allowed(r)", "s.other(next)"},
		{"shadow", "guard.go", "next(w, r)", "next := s.other; next(w, r)"},
		{"no forwarding", "guard.go", "next(w, r)", "return"},
		{"early return", "guard.go", "next(w, r)", "return; next(w, r)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := fstest.MapFS{
				"routes.go": {Data: []byte(middlewareRoutes)},
				"guard.go":  {Data: []byte(middlewareGuards)},
				"items.go":  {Data: []byte(middlewareHandlers)},
			}
			src := string(tree[tc.file].Data)
			if !strings.Contains(src, tc.from) {
				t.Fatal("mutation not applied")
			}
			tree[tc.file].Data = []byte(strings.Replace(src, tc.from, tc.to, 1))
			locs := []string{"routes.go:4"}
			if got := GoRouteSpans(tree, locs); len(got) != 0 {
				t.Fatalf("incorrect handler: %v", got)
			}
			if got := GoRouteHandlers(tree, locs); len(got) != 0 {
				t.Fatalf("incorrect symbol: %v", got)
			}
		})
	}
}

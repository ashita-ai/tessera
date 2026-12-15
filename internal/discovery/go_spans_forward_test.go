package discovery

import (
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

const goSpanGate = `package api
import server "example.org/server"
func gate(next server.Handler, role string) server.Handler {
	return func(r *server.Request) error {
		account, err := verify(r, role)
		if err != nil { return r.Deny(err) }
		r.Session.Store(account)
		return next(r)
	}
}
`

const goSpanList = `package api
import web "example.org/server"
func list(r *web.Request) error {
	return r.Items()
}
`

func TestGoRouteSpansForwardedHandlers(t *testing.T) {
	tree := fstest.MapFS{
		"routes.go": {Data: []byte(`package api
func routes() {
	g.GET("/items", gate(list, "read"))
	g.POST("/items", check(create))
	g.PATCH("/items", gate(check(create), "edit"))
	g.DELETE("/items", gate(ext.remove, "admin"))
	g.GET("/other", gate(list, role))
	list := create
	g.GET("/shadowed", gate(list, "read"))
	gate := other
	g.GET("/other-gate", gate(create, "read"))
}
type Callback func(*Request) error
func check(next Callback) Callback {
	return func(q *Request) error { return next(q) }
}
func create(*Request) error { return nil }
`)},
		"gate.go": {Data: []byte(goSpanGate)},
		"list.go": {Data: []byte(goSpanList)},
	}
	locs := []string{"routes.go:3", "routes.go:4", "routes.go:5", "routes.go:6", "routes.go:7", "routes.go:9", "routes.go:11"}
	want := map[string]HandlerSpan{
		"routes.go:3": {"list.go", "list", 3, 5},
		"routes.go:4": {"routes.go", "create", 17, 17},
	}
	if got := GoRouteSpans(tree, locs); !maps.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestGoRouteSpansUnprovenForwarding(t *testing.T) {
	const routes = `package api
func routes() {
	g.GET("/items", gate(list, "read"))
}`
	for _, tt := range []struct{ name, file, from, to string }{
		{"missing argument", "routes.go", `list, "read"`, `list`},
		{"different result", "gate.go", ") server.Handler", ") server.Other"},
		{"multiple handlers", "gate.go", "role string", "role server.Handler"},
		{"grouped handlers", "gate.go", "next server.Handler", "next, alt server.Handler"},
		{"conditional closure", "gate.go", "return func", "if flag { return alternate }; return func"},
		{"rebind handler", "gate.go", "return next(r)", "next = alt; return next(r)"},
		{"shadow handler", "gate.go", "return next(r)", "next := alt; return next(r)"},
		{"escape handler", "gate.go", "return next(r)", "replace(&next); return next(r)"},
		{"nested handler", "gate.go", "return next(r)", "defer func(){ next(r) }(); return next(r)"},
		{"rebind request", "gate.go", "return next(r)", "r = modified; return next(r)"},
		{"address of request", "gate.go", "return next(r)", "replace(&r); return next(r)"},
		{"alternate handler", "gate.go", "return next(r)", "if flag { return other(r) }; return next(r)"},
		{"early return", "gate.go", "return next(r)", "return nil; return next(r)"},
		{"changed argument", "gate.go", "return next(r)", "return next(r.Modified())"},
		{"method call", "gate.go", "return next(r)", "return obj.next(r)"},
		{"no call", "gate.go", "return next(r)", "// return next(r)\n return nil"},
		{"different package type", "list.go", "example.org/server", "example.net/server"},
		{"different request", "list.go", "*web.Request", "*web.Other"},
		{"different result signature", "list.go", ") error", ") string"},
		{"extra parameter", "list.go", "*web.Request", "*web.Request, extra int"},
		{"conditional wrapper", "gate.go", "package api", "//go:build special\n\npackage api"},
		{"duplicate wrapper", "gate.go", "func gate", "func gate() {}\nfunc gate"},
		{"duplicate handler", "list.go", "func list", "func list() {}\nfunc list"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := map[string]string{"routes.go": routes, "gate.go": goSpanGate, "list.go": goSpanList}
			tree := fstest.MapFS{}
			if !strings.Contains(src[tt.file], tt.from) {
				t.Fatal("mutation not found")
			}
			src[tt.file] = strings.Replace(src[tt.file], tt.from, tt.to, 1)
			for name, content := range src {
				tree[name] = &fstest.MapFile{Data: []byte(content)}
			}
			if got := GoRouteSpans(tree, []string{"routes.go:3"}); len(got) != 0 {
				t.Fatalf("unexpected handler: %+v", got)
			}
		})
	}
}

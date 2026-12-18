package localreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readContext(t *testing.T, p *Project, query string, limit int) CheckoutContext {
	t.Helper()
	got, err := p.Context(t.Context(), query, limit, 0)
	if err != nil {
		t.Fatal(err)
	}
	return got.(CheckoutContext)
}

func TestCheckoutContextNonGit(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("services/catalog/server.go", `package catalog
func register(mux *http.ServeMux,h *Catalog){
	mux.HandleFunc("GET /v1/books/{id}",h.Book)
	mux.HandleFunc("GET /v1/authors", authors)
}`)
	f.write("services/catalog/openapi.yaml", `openapi: 3.0.3
info: {title: Books, version: 1.0.0, description: hidden-description}
paths:
  /v1/books/{book}:
    get: {responses: {"200": {description: ok}}}
  /v1/reports:
    get: {responses: {"200": {description: ok}}}
`)
	f.write("services/store/client.ts", `fetch("https://catalog/v1/books/42?token=hidden-token")`)
	f.write("services/catalog/.env", "KEY=hidden-environment")
	f.write(".github/CODEOWNERS", "* @hidden-owner")
	f.write("compose.yml", `services:
  catalog:
    build: ./services/catalog
    environment:
      PASSWORD: hidden-password
  store:
    build: ./services/store
`)
	p := &Project{dir: f.dir}
	got := readContext(t, p, "", 1)
	if got.Scope != "working_tree" || got.Commit != "" || len(got.Unknowns) == 0 || len(got.Results) != 1 || got.Omitted != got.TotalMatches-1 || got.Omitted < 1 {
		t.Fatalf("bad overview: %+v", got)
	}
	want := ContextHit{Source: "code:http", Producer: "catalog", Operation: "GET /v1/books/{book}", Route: "GET /v1/books/{id}", Consumer: "store", Call: "services/store/client.ts:1", Registration: "services/catalog/server.go:3", Handler: "Catalog.Book", SpecPath: "services/catalog/openapi.yaml"}
	if got.Results[0] != want || got.Coverage != (ContextCoverage{Services: 2, Specs: 1, Registrations: 2, MatchedOperations: 1, CallerLinks: 1, ServiceLinks: 1}) {
		t.Fatalf("wrong operation evidence: %+v", got)
	}
	for _, q := range []string{"GET /v1/books", "store/client.ts", "Catalog.Book", "  BoOKs/{id}  ", "store", "services/catalog"} {
		if hit := readContext(t, p, q, 1); len(hit.Results) != 1 || hit.Results[0] != want || hit.Coverage != got.Coverage {
			t.Errorf("query %q returned %+v", q, hit)
		}
	}
	all := readContext(t, p, "", 20)
	data, err := json.Marshal(all)
	if err != nil || strings.Contains(string(data), "hidden-") || strings.Contains(string(data), f.dir) || !strings.Contains(string(data), "/v1/reports") {
		t.Fatalf("unexpected context %s (%v)", data, err)
	}
	if miss := readContext(t, p, "hidden-token", 10); miss.TotalMatches != 0 || miss.NextAction == "" || len(miss.Results) != 0 || miss.Results == nil {
		t.Fatalf("bad miss: %+v", miss)
	}
}

func TestCheckoutContextPinned(t *testing.T) {
	f := newRangeFixture(t)
	f.write("services/api/handler.go", `package api
func register() {mux.HandleFunc("GET /before", before)}`)
	head := f.save()
	f.write("services/api/handler.go", `package api
func register() {mux.HandleFunc("GET /after", after)}`)
	f.write("services/api/extra.go", `package api
func more() {mux.HandleFunc("GET /untracked", untracked)}`)
	p := &Project{dir: f.dir, head: head}
	before := readContext(t, p, "GET /", 20)
	if before.Scope != "commit" || before.Commit != head || len(before.Results) != 1 || before.Results[0].Operation != "GET /before" {
		t.Fatalf("expected pinned checkout: %+v", before)
	}
	p.head = ""
	after := readContext(t, p, "GET /", 20)
	if after.Commit != "" || len(after.Results) != 2 || after.Results[0].Operation != "GET /after" || after.Results[1].Operation != "GET /untracked" {
		t.Fatalf("wrong working tree: %+v", after)
	}
}

func TestCheckoutContextBoundsAndErrors(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	p := &Project{dir: f.dir}
	if got := readContext(t, p, "", 0); got.NextAction == "" || got.TotalMatches != 0 {
		t.Fatalf("expected empty directory: %+v", got)
	}
	var src strings.Builder
	src.WriteString("package app\nfunc routes(){\n")
	for i := 35; i > 0; i-- {
		fmt.Fprintf(&src, "mux.HandleFunc(\"GET /items/%02d\",handler)\n", i)
	}
	f.write("services/app/routes.go", src.String()+"}")
	f.write("services/app/openapi.yml", "openapi: 3.0.3\npaths: { /oops: {}, /oops: {} }\ninfo: {title: hidden-parser-data}\n")
	got := readContext(t, p, "GET /", 1000)
	if len(got.Results) != 20 || got.TotalMatches != 35 || got.Omitted != 15 || got.Results[0].Operation != "GET /items/01" || got.Coverage.InvalidSpecs != 1 {
		t.Fatalf("wrong bounds %+v", got)
	}
	if other := readContext(t, p, "GET /", 20); !reflect.DeepEqual(got, other) {
		t.Fatalf("unstable order %+v", other)
	}
	if def := readContext(t, p, "GET /", 0); len(def.Results) != 5 {
		t.Fatalf("wrong default limit %+v", def)
	}
	page, err := p.Context(t.Context(), "GET /", 20, got.NextOffset)
	if err != nil {
		t.Fatal(err)
	}
	last := page.(CheckoutContext)
	if got.NextOffset != 20 || last.NextOffset != 0 || len(last.Results) != 15 || last.Results[0].Operation != "GET /items/21" || last.TotalMatches != 35 {
		t.Fatalf("unstable pagination %+v", last)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Context(ctx, "", 1, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	f.write("tessera.yaml", "service: [hidden-invalid")
	if _, err := p.Context(t.Context(), "", 5, 0); err == nil || strings.Contains(err.Error(), "hidden") || strings.Contains(err.Error(), f.dir) {
		t.Fatalf("unsafe scan error: %v", err)
	}
}

func TestCheckoutContextRejectsLinks(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("private/routes.go", "package private")
	if err := os.Symlink("private", filepath.Join(f.dir, "alias")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("private/routes.go", filepath.Join(f.dir, "file.go")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tree := &contextTree{ctx: t.Context(), root: root}
	defer tree.close()
	for _, name := range []string{"file.go", "alias/routes.go", "../private/routes.go"} {
		if _, err := fs.ReadFile(tree, name); err == nil {
			t.Errorf("read linked or invalid path: %s", name)
		}
	}
	p := &Project{dir: filepath.Join(f.dir, "alias")}
	if _, err := p.Context(t.Context(), "", 5, 0); err == nil {
		t.Fatal("allowed linked root")
	}
}

func TestCheckoutContextExactOperationFirst(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("services/api/routes.ts", `router.get('/api/v1/orderStatus', status)
router.get('/api/v1/orders', list)
router.get('/api/v1/orders/history', history)`)
	p := &Project{dir: f.dir}
	for _, q := range []string{"GET /api/v1/orders", "/API/V1/ORDERS"} {
		got := readContext(t, p, q, 2)
		if got.TotalMatches != 3 || len(got.Results) != 2 || got.Results[0].Operation != "GET /api/v1/orders" || got.Results[1].Operation != "GET /api/v1/orders/history" {
			t.Fatalf("unexpected ranking for %q: %+v", q, got)
		}
	}
}

func TestCheckoutContextRouteLiterals(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("services/accounts/routes.go", `package accounts
func register(){
	mux.HandleFunc("GET /member/@me", current)
	mux.HandleFunc("GET /member/person@example.org", profile)
}`)
	p := &Project{dir: f.dir}
	got := readContext(t, p, "/member/", 10)
	if len(got.Results) != 1 || got.Results[0].Operation != "GET /member/@me" || got.Coverage.FilteredEntries != 1 || !strings.Contains(strings.Join(got.Unknowns, " "), "filtered") {
		t.Fatalf("literal or address incorrectly handled: %+v", got)
	}
	for _, v := range []string{"GET https://user:password@example.org", "GET /member/@me?token=sensitive", "GET /" + strings.Repeat("x", 256)} {
		got.add(ContextHit{Producer: "accounts", Operation: v})
	}
	if len(got.Results) != 1 || got.Coverage.FilteredEntries != 4 {
		t.Fatal("returned unsafe or unbounded entries")
	}
}

func TestMessageCodecLookup(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: bus\n")
	p.write("build.gradle", "plugins { id 'java' }")
	const table = `package demo;
enum Frame {
  SEND(1, Side.REQUEST, FrameCodec.reader),
  ACK(10, Side.RESPONSE, FrameCodec.writer);
  final int opcode;
  final Side direction;
  final Codec codec;
}`
	p.write("src/main/java/demo/Frame.java", table)
	p.write("src/test/java/demo/Other.java", table)
	p.write("src/main/java/demo/FrameCodec.java", `package demo;
class FrameCodec {
 static final Codec reader = receive();
 static final Codec writer = send();
}`)
	p.save()
	p.write("note.txt", "second revision")
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "", head, false, true)
	if err != nil {
		t.Fatal(err)
	}
	p.write("src/main/java/demo/Frame.java", "")
	for _, query := range []string{"opcode 1", "send", "FrameCodec.reader", "FrameCodec.java:3"} {
		r := readContext(t, project, query, 5)
		if r.Commit != head || r.Coverage.MessageDeclarations != 2 || r.Coverage.CallerLinks != 0 ||
			r.Coverage.Registrations != 0 || r.TotalMatches != 1 || len(r.Results) != 1 {
			t.Fatalf("query %s: %+v", query, r)
		}
		row := r.Results[0]
		if row.Source != "message_codec" || row.Operation != "" || row.Registration != "" || row.Declaration != "src/main/java/demo/Frame.java:3" ||
			row.Message.Opcode != 1 || row.Message.Definition != "src/main/java/demo/FrameCodec.java:3" || strings.Contains(r.NextAction, "watch") {
			t.Fatalf("query %s: %+v", query, r)
		}
	}
	if r := readContext(t, project, "opcode 0", 5); r.TotalMatches != 0 {
		t.Fatal(r)
	}
}

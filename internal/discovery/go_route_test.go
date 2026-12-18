package discovery

import (
	"maps"
	"slices"
	"testing"
	"testing/fstest"
)

func TestGoModuleRouteEvidence(t *testing.T) {
	source := fstest.MapFS{}
	for name, contents := range map[string]string{
		"services/library/go.mod": "module example.org/library\nreplace example.org/mobile => ../mobile",
		"services/mobile/go.mod":  "module example.org/mobile",
		"services/mobile/api/routes.go": `package api
const prefix = "/v2/books"
const (
	Search = prefix + "/search"
	Reserve = prefix + "/reserve"
	Release = prefix + "/release"
)`,
		"services/library/routes.go": `package library
import endpoints "example.org/mobile/api"
func routes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+endpoints.Search, search)
	mux.HandleFunc("POST "+endpoints.Reserve, reserve)
	mux.HandleFunc("POST "+endpoints.Release, release)
}`,
		"services/mobile/client.go": `package mobile
import ("example.org/mobile/api"; "net/http"; "net/url")
type Client struct { address *url.URL; release string }
func newClient(raw string) *Client {
	u, _ := url.Parse(raw)
	return &Client{address:u, release:u.String()+api.Release}
}
func (c *Client) post(ctx context.Context, target string) {
	http.NewRequestWithContext(ctx, http.MethodPost, c.address.JoinPath(target).String(), nil)
}
func (c *Client) search(ctx context.Context) {
	endpoint := c.address.JoinPath(api.Search)
	endpoint.RawQuery = searchQuery()
	http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	copy := *c
	copy.post(ctx, api.Reserve)
	http.NewRequest("POST", c.release, nil)
}`,
	} {
		source[name] = &fstest.MapFile{Data: []byte(contents)}
	}
	result, err := AutoDetectFS(t.TempDir(), source, AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := result.RouteLocations["library"], map[string]string{
		"GET /v2/books/search":   "services/library/routes.go:4",
		"POST /v2/books/reserve": "services/library/routes.go:5",
		"POST /v2/books/release": "services/library/routes.go:6",
	}; !maps.Equal(got, want) {
		t.Fatalf("routes %v want %v", got, want)
	}
	got := map[string]string{}
	for _, d := range result.Dependencies {
		if d.Consumer == "mobile" && d.Producer == "library" && d.OperationKey != "*" {
			got[d.OperationKey] = d.Evidence
		}
	}
	if want := map[string]string{
		"GET /v2/books/search":   "services/mobile/client.go:14",
		"POST /v2/books/reserve": "services/mobile/client.go:16",
		"POST /v2/books/release": "services/mobile/client.go:17",
	}; !maps.Equal(got, want) {
		t.Fatalf("wrong consumer evidence: %+v", result.Dependencies)
	}
}

func TestGoAmbiguousPackageRoutes(t *testing.T) {
	sig := newCodeSignals()
	sig.goRoutes = &goRouteIndex{root: fstest.MapFS{
		"go.mod": {Data: []byte("module example.org/app")},
		"wire/paths.go": {Data: []byte(`package wire
const Known = "/known"
const Conflict = "/wrong"
var Mutable = "/mutable"
`)},
		"wire/other.go":         {Data: []byte("package wire; const Conflict = \"/other\"")},
		"wire/paths_darwin.go":  {Data: []byte("package wire; const Platform = \"/platform\"")},
		"wire/tag.go":           {Data: []byte("//go:build disabled\npackage wire; const Disabled = \"/disabled\"")},
		"wire/sample_test.go":   {Data: []byte("package wire; const Fixture = \"/fixture\"")},
		"external/go.mod":       {Data: []byte("module example.org/external")},
		"external/endpoints.go": {Data: []byte("package external; const Known = \"/external\"")},
		"mismatch/endpoints.go": {Data: []byte("package different; const Known = \"/other\"")},
	}}
	analyzeGoHTTP(sig, "api/routes.go", `package api
import ("example.org/app/wire";"example.org/app/mismatch";"example.org/external")
func routes() {
	mux.HandleFunc("GET "+wire.Known, f)
	mux.HandleFunc("GET "+wire.Conflict, f)
	mux.HandleFunc("GET "+wire.Mutable, f)
	mux.HandleFunc("GET "+wire.Platform, f)
	mux.HandleFunc("GET "+wire.Fixture, f)
	mux.HandleFunc("GET "+wire.Disabled, f)
	mux.HandleFunc("GET "+mismatch.Known, f)
	mux.HandleFunc("GET "+external.Known, f)
}
func shadowed(wire *Routes) {
	mux.HandleFunc("POST "+wire.Known, f)
}
`)
	if got := sortedKeys(sig.routes); !slices.Equal(got, []string{"GET /known"}) {
		t.Fatalf("unsafe registrations: %v", got)
	}
	analyzeGoHTTP(sig, "api/duplicate.go", `package api
import (api "example.org/app/wire"; api "example.org/app/mismatch")
func routes() { mux.HandleFunc("GET "+api.Known, f) }
`)
	analyzeGoHTTP(sig, "api/client.go", `package api
import (client "net/http"; api "example.org/app/mismatch")
func send() { client.Post(api.Known, "application/json", data) }
`)
	if len(sig.routes) != 1 || len(sig.calls) != 1 || sig.calls[0].key != "POST /other" {
		t.Fatalf("ambiguous or misattributed route: %v, calls: %+v", sig.routes, sig.calls)
	}
}

func TestGoRequestHelpersConservative(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "client.go", `package client
import (web "net/http"; location "net/url")
type Client struct{ base *location.URL }
type Other struct{ base *location.URL }
func newClient() *Client {
	u,err:=location.Parse("https://other.example.org/v1/")
	return &Client{base:u}
}
func (c *Client) put(path string) {
	web.NewRequest(web.MethodPut, c.base.JoinPath(path).String(), nil)
}
func (c *Client) changed(path string) {
	path = derive(path)
	web.NewRequest("PUT", c.base.JoinPath(path).String(), nil)
}
func (c *Client) several(path string) {
	web.NewRequest("GET",c.base.JoinPath(path).String(),nil)
	web.NewRequest("POST",c.base.JoinPath(path).String(),nil)
}
func (c *Client) use(other *Other, dynamic string) {
	c.put("/notes/save")
	c.put(dynamic)
	c.put("/../escape")
	c.changed("/unproven")
	c.several("/ambiguous")
	other.put("/unrelated")
	web.NewRequest("POST", other.base.JoinPath("/wrong").String(), nil)
	target := c.base.JoinPath("/before")
	target.Path = dynamic
	web.NewRequest("POST", target.String(), nil)
	web.NewRequest("GET", files.JoinPath("/wrong").String(), nil)
}
`)
	want := []httpCall{{key: "PUT /v1/notes/save", host: "other.example.org", location: "client.go:21"}}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("calls %+v want %+v", sig.calls, want)
	}
}

func TestGoParsedURLPathEvidence(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "requests.go", `package client
import ("net/http"; "net/url")
func send() {
	u, _ := url.Parse("https://example.org/api")
	u.Path = "/v2/index"
	http.NewRequest(http.MethodGet, u.String(), nil)
	clone := *u
	http.NewRequest("POST", clone.ResolveReference(&url.URL{Path: "/v2/ping"}).String(), nil)
	target, _ := url.Parse(os.Getenv("BACKEND_URL"))
	target.Path = "/v2/events"
	http.NewRequest("GET",target.String(),nil)
	http.NewRequest("POST", u.ResolveReference(&url.URL{Path:"/other", Host:external}).String(), nil)
}
func skip() {
	u, _ := url.Parse("https://another.example.org")
	if enabled {
		u.Path = "/v2/conditional"
	}
	http.NewRequest("GET", u.String(), nil)
	v, _ := url.Parse("https://another.example.org")
	v.Path = "/v2/before"
	v.Path = "/v2/after"
	http.NewRequest("GET", v.String(), nil)
}
`)
	want := []httpCall{
		{key: "GET /v2/index", host: "example.org", location: "requests.go:6"},
		{key: "POST /v2/ping", host: "example.org", location: "requests.go:8"},
		{key: "GET /v2/events", env: "BACKEND_URL", location: "requests.go:11"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("calls %+v want %+v", sig.calls, want)
	}
}

func TestGoHTTPRejectShadowedAndAmbiguousURLs(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "client.go", `package client
import ("net/http"; "net/url")
type Client struct { target *url.URL }
func first() *Client {
	u,_ := url.Parse("https://example.org")
	return &Client{target:u}
}
func second() *Client {
	u,_ := url.Parse("https://elsewhere.example.org")
	return &Client{target:u}
}
func (c *Client) use() {
	http.NewRequest("GET", c.target.JoinPath("/wrong").String(),nil)
}
func shadowed(url Thing, other Thing) {
	u,_ := url.Parse("https://example.org")
	http.NewRequest("GET", u.JoinPath("/wrong").String(),nil)
	http.NewRequest(other.MethodGet,"/wrong",nil)
}
`)
	if len(sig.calls) != 0 {
		t.Fatalf("ambiguous calls: %+v", sig.calls)
	}
}

func TestGoImportedRoutesKeepCallerOrigin(t *testing.T) {
	sig := newCodeSignals()
	sig.goRoutes = &goRouteIndex{root: fstest.MapFS{
		"go.mod":         {Data: []byte("module example.org/app")},
		"routes/path.go": {Data: []byte("package routes; const Search = \"/v2/books/search\"")},
	}}
	analyzeGoHTTP(sig, "client.go", `package client
import ("fmt";"net/http";"net/url";"os";"example.org/app/routes")
type Client struct { base string }
func first() Client { return Client{base:"https://a.example.com"} }
func second() Client { return Client{base:"https://b.example.com"} }
func (c *Client) search() {
	http.Get(c.base+routes.Search)
	u, _ := url.Parse(c.base)
	http.Get(u.JoinPath(routes.Search).String())
	http.Get(u.String()+routes.Search)
	http.Get(fmt.Sprintf("%s"+routes.Search, c.base))
}
func known() {
	http.Get(fmt.Sprintf("%s"+routes.Search,"https://example.com"))
	http.Get(fmt.Sprintf("%s/v2/books/%s",os.Getenv("API_URL"),id))
	http.Get(fmt.Sprintf("%s/v2/books/%s","https://other.example.com",id))
	http.Get("https://catalog/v2/books/"+id.String())
}
`)
	want := []httpCall{
		{key: "GET /v2/books/search", host: "example.com", location: "client.go:14"},
		{key: "GET /v2/books/{}", env: "API_URL", location: "client.go:15"},
		{key: "GET /v2/books/{}", host: "other.example.com", location: "client.go:16"},
		{key: "GET /v2/books/{}", host: "catalog", location: "client.go:17"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("calls %+v want %+v", sig.calls, want)
	}
}

func TestGoCrossFileAndImportedRouteAndPathHelpers(t *testing.T) {
	tree := fstest.MapFS{
		"go.mod": {Data: []byte("module example.org/app\n")},
		"services/server/pkg/httputil/reg.go": {Data: []byte(`package httputil
import "net/http"
func RegisterPost(mux *http.ServeMux, p string, h http.HandlerFunc) {
	mux.HandleFunc("POST "+p, h)
}
`)},
		"services/server/helpers.go": {Data: []byte(`package server
import "net/http"
func registerItem(mux *http.ServeMux, name string) {
	mux.HandleFunc("GET /v1/items/"+name, handler)
}
`)},
		"services/server/routes.go": {Data: []byte(`package server
import (
	"net/http"
	"example.org/app/services/server/pkg/httputil"
)
func initRoutes(mux *http.ServeMux) {
	registerItem(mux, "featured")
	httputil.RegisterPost(mux, "/v1/orders", handler)
}
`)},
		"services/worker/paths.go": {Data: []byte(`package worker
func orderPath(id string) string {
	return "/v1/orders/" + id + "/receipt"
}
`)},
		"services/worker/client.go": {Data: []byte(`package worker
import ("context"; "net/http")
func fetchReceipt(ctx context.Context, id string) {
	http.NewRequestWithContext(ctx, http.MethodGet, "https://server"+orderPath(id), nil)
}
`)},
	}
	res, err := AutoDetectFS(t.TempDir(), tree, AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantRoutes := map[string]string{
		"GET /v1/items/featured": "services/server/routes.go:7",
		"POST /v1/orders":        "services/server/routes.go:8",
	}
	if !maps.Equal(res.RouteLocations["server"], wantRoutes) {
		t.Fatalf("server routes = %v, want %v", res.RouteLocations["server"], wantRoutes)
	}
	foundCall := false
	for _, oc := range res.OutboundCalls {
		if oc.Consumer == "worker" && oc.OperationKey == "GET /v1/orders/{}/receipt" && oc.TargetHost == "server" {
			foundCall = true
			break
		}
	}
	if !foundCall {
		t.Fatalf("missing cross-file path helper outbound call: %+v", res.OutboundCalls)
	}
}

func TestGoLocalRoutePattern(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "api/routes.go", `package api
import "net/http"
var global = "POST /global"
func routes(mux *http.ServeMux) {
	base := "/books"
	var route = http.MethodGet+" "+base+"/{id}"
	mux.HandleFunc(route, f)
	pattern := "POST /archive"
	mux.Handle(pattern,h)
	{
		pattern := "PUT /books"
		mux.HandleFunc(pattern,f)
	}
	mux.HandleFunc(global,f)
	changed := "GET /old"
	if flag { changed = "GET /new" }
	mux.HandleFunc(changed,f)
	appended := "GET /before"
	appended += "/after"
	mux.HandleFunc(appended,f)
	replaced := "GET /incorrect"
	(replaced) = dynamic()
	mux.HandleFunc(replaced,f)
	escaped := "GET /escape"
	override(&(escaped))
	mux.HandleFunc(escaped,f)
	loop := "GET /loop"
	for _,loop = range alternatives { mux.HandleFunc(loop,f) }
	dynamicPattern := "GET "+loadPath()
	mux.HandleFunc(dynamicPattern,f)
}
`)
	if got := sortedKeys(sig.routes); !slices.Equal(got, []string{"GET /books/{id}", "POST /archive", "PUT /books"}) {
		t.Fatalf("local route evidence %v", got)
	}
}

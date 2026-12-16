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

func TestGoServerRouteHelpersLoopsAndPrefixVars(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "server.go", `package svc
import ("net/http"; "os")

var baseUrl = ""
var prefixed = envOr("PREFIX", "/shop")
var dynPrefix = computePrefix()

func registerPost(mux *http.ServeMux, p string) {
	mux.HandleFunc("POST "+p, handler)
}

func registerEnroll(mux *http.ServeMux, host string) {
	mux.HandleFunc("POST /internal/telemetry/"+host+"/enroll", handler)
}

func registerGroup(mux *http.ServeMux, name string) {
	registerPost(mux, "/api/"+name)
}

func setup(mux *http.ServeMux, r *Router, dyn string, dynMethod string) {
	baseUrl = os.Getenv("BASE_URL")
	registerPost(mux, "/items")
	registerEnroll(mux, "agent")
	registerGroup(mux, "orders")
	registerPost(mux, dyn)

	for _, item := range []string{"logs", "metrics"} {
		mux.HandleFunc("POST /v1/"+item, handler)
	}
	signals := []string{"traces", "profiles"}
	for _, s := range signals {
		registerEnroll(mux, s)
	}
	badSignals := []string{"ignored"}
	badSignals = reload()
	for _, s := range badSignals {
		mux.HandleFunc("POST /v1/"+s, handler)
	}

	r.HandleFunc(baseUrl+"/cart", handler).Methods(http.MethodPost, http.MethodGet)
	mux.HandleFunc("DELETE "+baseUrl+"/cart/{id}", handler)
	r.HandleFunc(prefixed+"/checkout", handler).Methods("POST")
	// Negative controls:
	r.HandleFunc(dynPrefix+"/cart", handler).Methods("POST")
	r.HandleFunc(baseUrl, handler).Methods("GET")
	r.HandleFunc(baseUrl+"/bad", handler).Methods(dynMethod)
}
`)
	want := []string{
		"DELETE /cart/{id}",
		"GET /cart",
		"POST /api/orders",
		"POST /cart",
		"POST /internal/telemetry/agent/enroll",
		"POST /internal/telemetry/profiles/enroll",
		"POST /internal/telemetry/traces/enroll",
		"POST /items",
		"POST /shop/checkout",
		"POST /v1/logs",
		"POST /v1/metrics",
	}
	if got := sortedKeys(sig.routes); !slices.Equal(got, want) {
		t.Fatalf("routes = %q\nwant   = %q", got, want)
	}
}

func TestGoClientWrappersGenericsURLPathConcatAndEnvFields(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "client.go", `package client
import ("context"; "fmt"; "net/http"; "net/url"; "os"; "path"; "strconv")

type Client struct {
	endpoint string
	baseURL  *url.URL
}

func NewClient(raw string) *Client {
	u, _ := url.Parse(raw)
	return &Client{endpoint: "https://api.internal/v1", baseURL: u}
}

func NewTelemetryClient(raw string) *Client {
	u, _ := url.Parse(raw)
	c := &Client{baseURL: u}
	c.endpoint = "https://api.internal/telemetry"
	return c
}

func itemPath(id string) string {
	return "/internal/items/" + id + "/status"
}

func ambiguousPath(flag bool) string {
	if flag {
		return "/a"
	}
	return "/b"
}

func (c *Client) doJSON(ctx context.Context, method, p string) {
	http.NewRequestWithContext(ctx, method, c.endpoint+p, nil)
}

func readPage[P, S any](ctx context.Context, c *Client, p string) {
	c.doJSON(ctx, http.MethodGet, p)
}

func fetchOne[S any](ctx context.Context, c *Client, p string) {
	c.doJSON(ctx, http.MethodGet, p)
}

func (c *Client) doWorkRequest(ctx context.Context, method string) {
	http.NewRequestWithContext(ctx, method, c.endpoint+"/work", nil)
}

func enroll(ctx context.Context, p string) {
	http.NewRequestWithContext(ctx, http.MethodPost, p, nil)
}

type frontendServer struct {
	shippingAddr string
	cartAddr     string
	badAddr      string
}

func run(ctx context.Context, c *Client, baseURL *url.URL, id string, rev int, dyn string, dynMethod string) {
	// Path helper + generic wrappers + fixed-path/fixed-method wrappers
	http.NewRequestWithContext(ctx, http.MethodGet, "https://catalog.internal"+itemPath(id), nil)
	readPage[int, string](ctx, c, "/items")
	fetchOne[string](ctx, c, itemPath(id))
	c.doWorkRequest(ctx, http.MethodPost)
	enroll(ctx, "https://enroll.internal/internal/enroll")
	// Negative controls on wrappers & path helper
	http.NewRequestWithContext(ctx, http.MethodGet, "https://catalog.internal"+ambiguousPath(true), nil)
	c.doWorkRequest(ctx, dynMethod)
	enroll(ctx, dyn)

	// url.URL .Path mutation (including inside a block + path.Join(u.Path, ...))
	for _, x := range []string{id} {
		u := *baseURL
		u.Path = "/internal/items/" + x
		http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	}
	parsed, _ := url.Parse("https://api.internal/v1")
	u2 := *parsed
	u2.Path = path.Join(u2.Path, "/reports", id)
	http.NewRequestWithContext(ctx, http.MethodPost, u2.String(), nil)

	// Multi-step local path concatenation
	p := "/internal/items/" + id
	p = p + "/result"
	http.NewRequestWithContext(ctx, http.MethodPost, "https://jobs.internal"+p, nil)
	p2 := "/internal/revs"
	p2 += "/" + strconv.Itoa(rev) + "/result"
	http.NewRequestWithContext(ctx, http.MethodPut, "https://jobs.internal"+p2, nil)
	// Conditional append must fail closed
	pBad := "/internal/bad"
	if rev > 0 {
		pBad += "/cond"
	}
	http.NewRequestWithContext(ctx, http.MethodGet, "https://jobs.internal"+pBad, nil)

	// Struct-field env addresses
	svc := new(frontendServer)
	mustMapEnv(&svc.shippingAddr, "SHIPPING_ADDR")
	svc.cartAddr = os.Getenv("CART_ADDR")
	mustMapEnv(&svc.badAddr, "ONE_ADDR")
	mustMapEnv(&svc.badAddr, "TWO_ADDR")
	http.NewRequestWithContext(ctx, "POST", svc.shippingAddr+"/get-quote", nil)
	http.NewRequestWithContext(ctx, "GET", "http://"+svc.cartAddr+"/cart", nil)
	http.NewRequestWithContext(ctx, "DELETE", fmt.Sprintf("http://%s/cart/%s", svc.cartAddr, id), nil)
	http.NewRequestWithContext(ctx, "GET", svc.badAddr+"/nope", nil)
	http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://%s/nope", dyn), nil)
}
`)
	type simpleCall struct{ key, host, env string }
	var got []simpleCall
	for _, c := range sig.calls {
		got = append(got, simpleCall{c.key, c.host, c.env})
	}
	want := []simpleCall{
		{"GET /internal/items/{}/status", "catalog.internal", ""},
		{"GET /v1/items", "api.internal", ""},
		{"GET /telemetry/items", "api.internal", ""},
		{"GET /v1/internal/items/{}/status", "api.internal", ""},
		{"GET /telemetry/internal/items/{}/status", "api.internal", ""},
		{"POST /v1/work", "api.internal", ""},
		{"POST /telemetry/work", "api.internal", ""},
		{"POST /internal/enroll", "enroll.internal", ""},
		{"DELETE /internal/items/{}", "", ""},
		{"POST /v1/reports/{}", "api.internal", ""},
		{"POST /internal/items/{}/result", "jobs.internal", ""},
		{"PUT /internal/revs/{}/result", "jobs.internal", ""},
		{"POST /get-quote", "", "SHIPPING_ADDR"},
		{"GET /cart", "", "CART_ADDR"},
		{"DELETE /cart/{}", "", "CART_ADDR"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got calls:\n%+v\nwant:\n%+v", got, want)
	}
}

func TestGoHelperQueryStringsURLMutationTwoHopAndBareHostPost(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoHTTP(sig, "client.go", `package client
import ("context"; "fmt"; "net/http"; "net/url"; "os"; "path")

type APIClient struct {
	endpoint string
	target   *url.URL
}

func NewAPIClient() *APIClient {
	u, _ := url.Parse("https://inventory.internal/base")
	return &APIClient{endpoint: "https://inventory.internal", target: u}
}

func buildURL(base, p string) string {
	return base + p
}

func (c *APIClient) doReq(ctx context.Context, method, p string) {
	http.NewRequestWithContext(ctx, method, c.endpoint+p, nil)
}

func fetchPage[T any](ctx context.Context, c *APIClient, p string) {
	c.doReq(ctx, http.MethodGet, p)
}

func listAll[T any](ctx context.Context, c *APIClient, p string) {
	cursor := ""
	for {
		fetchPage[T](ctx, c, p+"?cursor="+cursor)
		break
	}
}

func listAllFmt[T any](ctx context.Context, c *APIClient, p string) {
	fetchPage[T](ctx, c, fmt.Sprintf("%s?limit=%d", p, 50))
}

type RemoteOnlyClient struct {
	endpoint *url.URL
}

func run(ctx context.Context, c *APIClient, remote *RemoteOnlyClient, id string) {
	// 1. Helper concatenation with query strings and fragments.
	c.doReq(ctx, http.MethodGet, "/v1/items?limit=10&sort=asc")
	c.doReq(ctx, http.MethodGet, "/v1/items#section")
	http.NewRequestWithContext(ctx, http.MethodGet, buildURL("https://catalog.internal", "/v1/books?page=2"), nil)

	// 2. Copied url.URL field mutation with RawPath, path.Join, and uninitialized field.
	u1 := *c.target
	u1.Path = "/v2/widgets/" + id
	u1.RawPath = "/v2/widgets/" + url.PathEscape(id)
	http.NewRequestWithContext(ctx, http.MethodPut, u1.String(), nil)

	u2 := *remote.endpoint
	u2.Path = "/v2/orders"
	http.NewRequestWithContext(ctx, http.MethodPost, u2.String(), nil)

	u3 := *c.target
	u3.Path = path.Join(c.target.Path, "reports")
	http.NewRequestWithContext(ctx, http.MethodGet, u3.String(), nil)

	// Direct field Path mutation in block.
	c.target.Path = "/v2/direct"
	http.NewRequestWithContext(ctx, http.MethodDelete, c.target.String(), nil)

	// 3. 2-hop generic pagination wrappers.
	listAll[string](ctx, c, "/v1/records")
	listAllFmt[string](ctx, c, "/v1/events")

	// 4. Bare-host POST / with concrete host and env URL.
	ingestURL := os.Getenv("INGEST_URL")
	http.NewRequest("POST", ingestURL, nil)
	http.NewRequest("POST", "https://collector.internal", nil)

	// Negative control: bare unknown variable without host or env must not emit.
	http.NewRequest("POST", id, nil)
}
`)
	type simpleCall struct{ key, host, env string }
	var got []simpleCall
	for _, c := range sig.calls {
		got = append(got, simpleCall{c.key, c.host, c.env})
	}
	want := []simpleCall{
		{"GET /v1/items", "inventory.internal", ""},
		{"GET /v1/items", "inventory.internal", ""},
		{"GET /v1/books", "catalog.internal", ""},
		{"PUT /v2/widgets/{}", "inventory.internal", ""},
		{"POST /v2/orders", "", ""},
		{"GET /base/reports", "inventory.internal", ""},
		{"DELETE /v2/direct", "inventory.internal", ""},
		{"GET /v1/records", "inventory.internal", ""},
		{"GET /v1/events", "inventory.internal", ""},
		{"POST /", "", "INGEST_URL"},
		{"POST /", "collector.internal", ""},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got calls:\n%+v\nwant:\n%+v", got, want)
	}
}

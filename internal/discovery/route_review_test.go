package discovery_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestRouteIndexSourceReview(t *testing.T) {
	const spec = `openapi: 3.0.3
info: {title: Catalog, version: '1'}
paths:
  /v2/books/{bookID}:
    get: {}
    delete: {}
`
	base := markerApps(t, map[string]string{
		"services/catalog/openapi.yaml": spec,
		"services/catalog/server.go": `package catalog
func routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/books/{isbn}", readBook)
	mux.HandleFunc("DELETE /v2/books/{isbn}", deleteBook)
	mux.HandleFunc("GET /healthz", health)
}`,
		"services/library/api.ts": `router.get('/readers/:id', read)
router.post('/reviews', write)`,
		"services/exports/app.py": `app = Flask(__name__)
@app.get("/orders/<int:ref>")
def order(): pass
@app.post("/exports")
def export(): pass`,
		"services/reader/client.ts": `fetch("http://catalog/v2/books/7", {method:"DELETE"})
fetch("http://exports/exports", {method:"POST"})`,
	})
	current := markerApps(t, map[string]string{
		// The document still promises DELETE. A contract diff alone would miss it.
		"services/catalog/openapi.yaml": spec,
		"services/catalog/new.go": `package catalog

func routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/books/{id}", readBook)
	mux.HandleFunc("POST /v2/books/{id}", saveBook)
}`,
		"services/library/moved.js": `
router.get('/readers/:user', read)
router.put('/reviews', edit)`,
		"services/exports/views.py": `app = Flask(__name__)

@app.get("/orders/<int:number>")
def order(): pass`,
	})
	index := discovery.NewRouteIndex(base)
	if got := index.MissingFrom(base); len(got) != 0 {
		t.Fatalf("unchanged scan reported missing registrations: %+v", got)
	}
	want := []discovery.RouteRemoval{
		{ServiceName: "catalog", Route: "DELETE /v2/books/{isbn}", Location: "services/catalog/server.go:4",
			Operation: "DELETE /v2/books/{bookID}", SpecPath: "services/catalog/openapi.yaml",
			Callers: []domain.InferredDepInfo{{Consumer: "reader", Producer: "catalog", OperationKey: "DELETE /v2/books/{bookID}", Source: "code:http", Evidence: "services/reader/client.ts:1"}}},
		{ServiceName: "catalog", Route: "GET /healthz", Location: "services/catalog/server.go:5", Guidance: "Check readiness, liveness, startup and monitoring configuration for this path before removing the handler."},
		{ServiceName: "exports", Route: "POST /exports", Location: "services/exports/app.py:4",
			Callers: []domain.InferredDepInfo{{Consumer: "reader", Producer: "exports", OperationKey: "POST /exports", Source: "code:http", Evidence: "services/reader/client.ts:2"}}},
		{ServiceName: "library", Route: "POST /reviews", Location: "services/library/api.ts:2"},
	}
	got := index.MissingFrom(current)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	raw, err := json.Marshal(got[3])
	if err != nil || string(raw) != `{"service_name":"library","route":"POST /reviews","location":"services/library/api.ts:2"}` {
		t.Fatalf("unexpected undocumented route JSON: %s %v", raw, err)
	}
}

func TestRouteIndexCallerScopeAndReuse(t *testing.T) {
	const route = "GET /api/items/{id}"
	const op = "GET /items/{code}/"
	const file = "shop.go:5"
	edge := func(consumer, producer, key, source, evidence string) domain.InferredDepInfo {
		return domain.InferredDepInfo{Consumer: consumer, Producer: producer, OperationKey: key, Source: source, Evidence: evidence}
	}
	base := &discovery.AutoDetectResult{
		RouteLocations: map[string]map[string]string{
			"shop": {route: file, "GET /stats": "shop.go:8", "GET /ready": "shop.go:9", "GET /metrics": "shop.go:10", "GRPC Shop": "shop.go:11"},
		},
		RouteMatches: []domain.RouteMatch{
			{ServiceName: "shop", Route: route, Location: file, Operation: op, SpecPath: "specs/shop.yaml"},
			{ServiceName: "shop", Route: route, Location: file, Operation: "POST /items/{code}", SpecPath: "specs/shop.yaml"},
			{ServiceName: "shop", Route: "GET /stats", Operation: "GET /stats", SpecPath: "inferred:shop/openapi.yaml"},
		},
		Dependencies: []domain.InferredDepInfo{
			edge("warehouse", "shop", op, "code:http", "main.go:2"),
			edge("cart", "shop", "GET /api/items/{sku}", "code:http", "cart.ts:4"),
			edge("shop", "shop", op, "code:http", "self.go:5"),
			edge("config", "shop", op, "tessera.yaml", "tessera.yaml"),
			edge("other", "other-service", op, "code:http", "wrong.py:3"),
			edge("writer", "shop", "POST /items/{code}", "code:http", "write.go:9"),
			edge("wild", "shop", "*", "code:http", "wild.go:4"),
			edge("guess", "shop", "GET /items/5", "code:http", "unknown.ts:3"),
			edge("anonymous", "shop", "GET /items/{}", "code:http", "unknown.ts:8"),
			edge("unlocated", "shop", op, "code:http", ""),
			edge("other", "shop", "GET /ready", "code:http", "other.go:8"),
		},
	}
	base.Dependencies[0].UsedFields = []string{"price"}
	index := discovery.NewRouteIndex(base)
	// Neither later edits to the original scan nor a previous caller's edits
	// to a report may change subsequent reviews.
	base.Dependencies[0].UsedFields[0] = "modified"
	base.RouteLocations = nil
	base.RouteMatches[0].Operation = "changed"
	current := &discovery.AutoDetectResult{RouteLocations: map[string]map[string]string{"other": {route: file}}}
	for i := 0; i < 2; i++ {
		got := index.MissingFrom(current)
		if len(got) != 4 || got[0].Operation != op || got[0].SpecPath != "specs/shop.yaml" || len(got[0].Callers) != 2 ||
			got[0].Callers[0].Consumer != "cart" || got[0].Callers[1].Consumer != "warehouse" || !reflect.DeepEqual(got[0].Callers[1].UsedFields, []string{"price"}) ||
			got[1].Guidance == "" || got[2].Guidance == "" || len(got[2].Callers) != 0 ||
			got[3].Operation != "" || got[3].SpecPath != "" || len(got[3].Callers) != 0 {
			t.Fatalf("incorrect base evidence: %+v", got)
		}
		got[0].Callers[0].Consumer = "modified"
		got[0].Callers[1].UsedFields[0] = "modified"
	}
}

func TestRouteIndexAmbiguity(t *testing.T) {
	const a, b, c = "GET /items/{a}", "GET /items/{b}", "GET /v1/items/{a}"
	base := &discovery.AutoDetectResult{
		RouteLocations: map[string]map[string]string{"catalog": {a: "a.go:4", b: "b.go:4", c: "c.go:4"}},
		RouteMatches:   []domain.RouteMatch{{ServiceName: "catalog", Route: c, Operation: a, SpecPath: "shop.yaml"}},
		Dependencies:   []domain.InferredDepInfo{{Consumer: "checkout", Producer: "catalog", OperationKey: a, Source: "code:http", Evidence: "app.ts:2"}},
	}
	index := discovery.NewRouteIndex(base)
	got := index.MissingFrom(&discovery.AutoDetectResult{})
	if len(got) != 3 {
		t.Fatalf("expected three source registrations: %+v", got)
	}
	for _, r := range got {
		if len(r.Callers) != 0 {
			t.Fatalf("ambiguous caller attached: %+v", r)
		}
	}
	current := &discovery.AutoDetectResult{RouteLocations: map[string]map[string]string{"catalog": {"GET /items/{other}": "replacement.go:9"}}}
	if left := index.MissingFrom(current); len(left) != 1 || left[0].Route != c {
		t.Fatalf("spec alias treated as a registration: %+v", left)
	}
	if len(index.MissingFrom(nil)) != 0 || len(discovery.NewRouteIndex(nil).MissingFrom(current)) != 0 {
		t.Fatal("compared an unavailable scan")
	}
}

func TestUnmatchedRouteCallers(t *testing.T) {
	const service = "catalog"
	locations := map[string]string{
		"GET /items": "books.py:1", "GET /authors": "books.py:2", "GET /reviews": "books.py:3",
		"GET /titles": "books.py:4", "GET /other": "books.py:5",
	}
	base := &discovery.AutoDetectResult{RouteLocations: map[string]map[string]string{service: locations}}
	for route := range locations {
		if route != "GET /other" {
			base.Dependencies = append(base.Dependencies, domain.InferredDepInfo{
				Producer: service, Consumer: "reader", OperationKey: route, Source: "code:http", Evidence: "main.go:1",
			})
		}
	}
	match := func(route, spec string) domain.RouteMatch {
		return domain.RouteMatch{ServiceName: service, Route: route, Operation: route, SpecPath: spec}
	}
	base.RouteMatches = []domain.RouteMatch{
		match("GET /items", "inferred:catalog/openapi.yaml"),
		match("GET /authors", "api.yaml"),
		match("GET /reviews", "first.yaml"), match("GET /reviews", "second.yaml"),
	}
	index := discovery.NewRouteIndex(base)
	delete(locations, "GET /titles")
	removed := index.MissingFrom(base)
	for range 2 {
		got := index.UnmatchedRouteCallers(removed)
		if len(got) != 1 || got[0].Route != "GET /items" || len(got[0].Callers) != 1 || got[0].Callers[0].Consumer != "reader" {
			t.Fatalf("expected one remaining route without matched spec: %+v", got)
		}
		got[0].Callers[0].Consumer = "modified"
	}
}

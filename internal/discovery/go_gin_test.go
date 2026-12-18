package discovery_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const ginRoutes = `package shop
import g "github.com/gin-gonic/gin"
type Server struct{}
func (s *Server) router() *g.Engine {
	r:=g.Default()
	api:=r.Group("/api")
	const version="v1"
	v:=api.Group(version)
	v.GET("/books/:id",s.detail)
	v.HEAD("/books/:id",s.detail)
	api.GET("/version",func(c *g.Context){c.JSON(200,g.H{"version":"2"})})
	r.Group("/v2").GET("ready",health)
	return r
}`
const ginHandlers = `package shop
import (g "github.com/gin-gonic/gin"; "net/http")
func (s *Server) detail(c *g.Context) {
	if c.Param("id")=="" {
		c.JSON(http.StatusBadRequest,g.H{"error":"invalid"})
		return
	}
	c.JSON(http.StatusOK,Detail{})
}
func health(c *g.Context){c.JSON(200,g.H{"ready":true})}
`
const ginDetail = "package shop\ntype Detail struct {\n Title string `json:\"title\"`\n}\n"

func ginShop(t *testing.T, routes, handlers, model string) *discovery.AutoDetectResult {
	t.Helper()
	return markerApps(t, map[string]string{
		"services/catalog/routes.go":   routes,
		"services/catalog/handlers.go": handlers,
		"services/catalog/detail.go":   model,
	})
}

func TestGinJSONRoutes(t *testing.T) {
	const book = "GET /api/v1/books/{id}"
	found := ginShop(t, ginRoutes, ginHandlers, ginDetail)
	routes := found.RouteLocations["catalog"]
	if len(routes) != 4 || routes[book] != "services/catalog/routes.go:9" || routes["HEAD /api/v1/books/{id}"] == "" {
		t.Fatalf("routes %v", routes)
	}
	want := []discovery.GoResponseKey{{Declared: true, Field: "title", Location: "services/catalog/detail.go:3", Encode: "services/catalog/handlers.go:8"}}
	if got := found.GoResponseKeys("catalog", book); !slices.Equal(got, want) {
		t.Fatalf("keys %+v", got)
	}
	for op, key := range map[string]string{"GET /api/version": "version", "GET /v2/ready": "ready"} {
		got := found.GoResponseKeys("catalog", op)
		if len(got) != 1 || got[0].Field != key || got[0].Declared {
			t.Errorf("%s: %+v", op, got)
		}
	}
	if got := found.GoResponseKeys("catalog", "HEAD /api/v1/books/{id}"); len(got) > 0 {
		t.Fatalf("HEAD response body %+v", got)
	}
	changed := ginShop(t, ginRoutes, ginHandlers, strings.Replace(ginDetail, "title", "name", 1))
	changes, n := discovery.NewRouteIndex(found).ResponseChanges(changed)
	if n != 3 || len(changes) != 1 || changes[0].Route != book || !slices.Equal(changes[0].Removed, want) {
		t.Fatalf("comparisons %d changes %+v", n, changes)
	}
}

func TestGinRejectsAmbiguousResponse(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"same name different import", "github.com/gin-gonic/gin", "example.invalid/gin"},
		{"handler alias shadowed", "c.JSON(http.StatusOK,Detail{})", `g:=other; c.JSON(200,g.H{"title":"x"})`},
		{"another receiver", "s.detail", "other.detail"},
		{"middleware", "s.detail", "auth,s.detail"},
		{"lost branch return", "return\n", "doSomething()\n"},
		{"two successes", "http.StatusBadRequest", "http.StatusOK"},
		{"conditional status", "http.StatusOK", "status"},
		{"redirect", "http.StatusOK", "302"},
		{"mutated context", "c.JSON(http.StatusOK", "c=other; c.JSON(http.StatusOK"},
		{"context escaped", "c.JSON(http.StatusOK", "maybeWrite(c); c.JSON(http.StatusOK"},
		{"extra write", "c.JSON(http.StatusOK", "c.String(200,body); c.JSON(http.StatusOK"},
		{"different context", "c.JSON(http.StatusOK", "other.JSON(http.StatusOK"},
		{"custom marshal", "type Detail", "func (Detail) MarshalJSON() ([]byte,error){return nil,nil}\ntype Detail"},
		{"dynamic key", "Detail{}", `g.H{key:"value"}`},
		{"multiple writers", "c.JSON(http.StatusOK,Detail{})", `c.JSON(200,g.H{"first":1}); c.JSON(200,Detail{})`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := func(s string) string { return strings.ReplaceAll(s, tc.from, tc.to) }
			got := ginShop(t, edit(ginRoutes), edit(ginHandlers), edit(ginDetail))
			if keys := got.GoResponseKeys("catalog", "GET /api/v1/books/{id}"); len(keys) > 0 {
				t.Fatalf("guessed %+v", keys)
			}
		})
	}
}

func TestGinGroupMounts(t *testing.T) {
	for _, tc := range []struct{ name, params, setup, expected string }{
		{"engine", "r *gin.Engine", `v:=r.Group("/v1")`, "GET /v1/authors"},
		{"unknown mount", "v *gin.RouterGroup", "", ""},
		{"dynamic", "r *gin.Engine", `v:=r.Group(prefix)`, ""},
		{"reassigned", "r *gin.Engine", `v:=r.Group("/v1");v=r.Group("/v2")`, ""},
		{"alias", "r *gin.Engine", `a:=r.Group("/api");v:=a.Group("/v1")`, "GET /api/v1/authors"},
		{"empty", "r *gin.Engine", `v:=r.Group("")`, "GET /authors"},
		{"root", "", "v:=gin.New()", "GET /authors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := `package shop
import "github.com/gin-gonic/gin"
func register(` + tc.params + `){
	` + tc.setup + `
	v.GET("/authors",health)
}`
			found := ginShop(t, routes, ginHandlers, ginDetail)
			got := found.RouteLocations["catalog"]
			if tc.expected == "" && len(got) != 0 || tc.expected != "" && (len(got) != 1 || got[tc.expected] == "") {
				t.Fatalf("routes %+v", got)
			}
		})
	}
}

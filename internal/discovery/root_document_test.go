package discovery_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const rootDocument = `swagger: "2.0"
info: {title: Books, version: '1'}
basePath: /api/v2/
paths:
  /books: {get: {}}
  /books/{isbn}: {get: {}}
`

const projectHandlers = `app.get("/api/v2/books", list)
app.get("/api/v2/books/:id", read)
`

func TestSwaggerDetachedRootOwnership(t *testing.T) {
	r := markerApps(t, map[string]string{
		"swagger.yaml": rootDocument,
		"services/catalog/index.js": projectHandlers + `app.post("/api/v2/books", write)
app.get("/login", login)
app.get("/api/v22/status", status)
app.get("/health", health)`,
		"services/web/client.ts": `fetch("http://catalog/api/v2/books/7")
fetch("http://catalog/books/7")`,
		"CODEOWNERS": "/swagger.yaml @team/library\n",
	})
	checkMarkerNames(t, r, "catalog", "web")
	if len(r.Specs) != 1 || r.Specs[0].RelPath != "swagger.yaml" || r.Specs[0].ServiceName != "catalog" ||
		r.Specs[0].InterfaceName != "catalog-http" || !slices.Equal(r.Services[0].Interfaces, []string{"catalog-http"}) ||
		r.ServiceTeams["catalog"] != "library" {
		t.Fatalf("wrong document owner: specs %+v, services %+v, teams %+v", r.Specs, r.Services, r.ServiceTeams)
	}
	if len(r.RouteMatches) != 2 || r.RouteMatches[1].Route != "GET /api/v2/books/{id}" ||
		r.RouteMatches[1].Location != "services/catalog/index.js:2" || r.RouteMatches[1].Operation != "GET /books/{isbn}" ||
		r.RouteMatches[1].SpecPath != "swagger.yaml" {
		t.Fatalf("expected both prefixed registrations: %+v", r.RouteMatches)
	}
	// All matched handlers use the documented base path. Its scope excludes
	// unrelated UI and probe endpoints, including the similarly named /api/v22.
	if len(r.ImplementationFindings) != 1 || r.ImplementationFindings[0].Operation != "POST /api/v2/books" {
		t.Fatalf("wrong diagnostic scope: %+v", r.ImplementationFindings)
	}
	var calls []string
	for _, d := range r.Dependencies {
		if d.Source == "code:http" && d.OperationKey != "*" {
			calls = append(calls, d.Consumer+" -> "+d.Producer+" "+d.OperationKey)
		}
	}
	if !slices.Equal(calls, []string{"web -> catalog GET /books/{isbn}"}) {
		t.Fatalf("calls must use the declared key without duplicates: %+v", r.Dependencies)
	}
}

func TestRootDocumentNeedsUnambiguousEvidence(t *testing.T) {
	for _, tc := range []struct{ name, spec, first, second string }{
		{"two services", rootDocument, projectHandlers, projectHandlers},
		{"split prefix", rootDocument, strings.Replace(projectHandlers, "/api/v2/books/:id", "/books/:id", 1), ""},
		{"incomplete", rootDocument, `app.get("/api/v2/books", list)`, ""},
		{"other method", rootDocument, strings.Replace(projectHandlers, "get", "post", 1), ""},
		{"probe", strings.Replace(rootDocument, "/books/{isbn}", "/health", 1), strings.Replace(projectHandlers, "/books/:id", "/health", 1), ""},
		{"same path", strings.Replace(rootDocument, "/books/{isbn}: {get:", "/books/: {post:", 1), `app.get("/api/v2/books", list); app.post("/api/v2/books", write)`, ""},
		{"ambiguous source", rootDocument, projectHandlers + `app.get("/api/v2/books/:book", other)`, ""},
		{"ambiguous aliases", rootDocument + "  /api/v2/books: {get: {}}\n", projectHandlers + `app.get("/api/v2/api/v2/books", other)`, ""},
		{"ambiguous template", rootDocument + "  /books/{id}: {get: {}}\n", projectHandlers + `app.get("/other", other)`, ""},
		{"duplicate key", rootDocument + "  /books: {get: {}}\n", projectHandlers, ""},
		{"dynamic base path", strings.Replace(rootDocument, "/api/v2/", "/api/{version}", 1), projectHandlers, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markerApps(t, map[string]string{
				"swagger.yaml":               tc.spec,
				"services/catalog/index.js":  tc.first,
				"services/listings/index.js": tc.second,
			})
			requireDetached(t, r)
		})
	}
}

func requireDetached(t *testing.T, r *discovery.AutoDetectResult) {
	t.Helper()
	for _, sp := range r.Specs {
		if sp.RelPath == "swagger.yaml" && sp.ServiceName == filepath.Base(r.RootDir) {
			return
		}
	}
	t.Fatalf("insufficient evidence to relocate the root contract: %+v", r.Specs)
}

func TestRootDocumentKeepsReferencedHost(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gateway")
	for name, src := range map[string]string{
		"swagger.yaml":              rootDocument,
		"services/catalog/index.js": projectHandlers,
		"services/client/index.js":  `fetch("http://gateway/books/42")`,
	} {
		mustWriteFile(t, filepath.Join(root, name), src)
	}
	r, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireDetached(t, r)
}

func TestRootDocumentPreservesExistingOwnership(t *testing.T) {
	for name, extra := range map[string]string{
		"another.yaml":   rootDocument,
		"server.js":      `app.get("/other", read)`,
		"root-client.ts": `fetch("http://catalog/books")`,
	} {
		r := markerApps(t, map[string]string{
			"swagger.yaml":               rootDocument,
			"services/catalog/index.js":  projectHandlers,
			"services/listings/index.js": "",
			name:                         extra,
		})
		requireDetached(t, r)
	}
	r := markerApps(t, map[string]string{
		"swagger.yaml":                   rootDocument,
		"services/catalog/index.js":      projectHandlers,
		"services/listings/tessera.yaml": "service: listings\ninterfaces:\n  - {name: public, spec: ../../swagger.yaml}\n",
	})
	for _, sp := range r.Specs {
		if sp.RelPath == "swagger.yaml" && sp.ServiceName == "listings" && sp.InterfaceName == "public" {
			return
		}
	}
	t.Fatalf("lost manifest ownership: %+v", r.Specs)
}

func TestRootDocumentOpenAPIServerCaller(t *testing.T) {
	r := markerApps(t, map[string]string{
		"openapi.yaml":              strings.NewReplacer(`swagger: "2.0"`, "openapi: 3.0.3", "basePath: /api/v2/", "servers: [{url: /api/v2/}]").Replace(rootDocument),
		"services/catalog/index.js": projectHandlers,
		"services/client/index.js":  `fetch("/api/v2/books/42")`,
	})
	checkMarkerNames(t, r, "catalog", "client")
	if len(r.Dependencies) != 1 || r.Dependencies[0].Producer != "catalog" || r.Dependencies[0].OperationKey != "GET /books/{isbn}" {
		t.Fatalf("expected the declared operation for a prefixed request: %+v", r.Dependencies)
	}
}

func TestSwaggerMixedPrefixKeepsOtherFindings(t *testing.T) {
	r := markerApps(t, map[string]string{
		"services/catalog/swagger.yaml": rootDocument,
		"services/catalog/index.js": strings.Replace(projectHandlers, "/api/v2/books/:id", "/books/:id", 1) +
			`app.get("/other", read)`,
	})
	if len(r.RouteMatches) != 2 || len(r.ImplementationFindings) != 1 || r.ImplementationFindings[0].Operation != "GET /other" {
		t.Fatalf("mixed-prefix registrations: %+v %+v", r.RouteMatches, r.ImplementationFindings)
	}
}

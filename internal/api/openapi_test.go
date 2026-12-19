package api_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Scan the server package alone. Temporary Explore sessions install additional
// routes that are intentionally unavailable on a normal server.
func TestServedOpenAPIMatchesServerRoutes(t *testing.T) {
	server := setupTestServer(t)
	resp, err := http.Get(server.URL + "/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/yaml; charset=utf-8" {
		t.Fatalf("OpenAPI response: %s, %s, %v", resp.Status, resp.Header.Get("Content-Type"), err)
	}
	source, err := os.ReadFile("openapi.yaml")
	if err != nil || !bytes.Equal(source, body) {
		t.Fatalf("served document differs from openapi.yaml: %v", err)
	}
	doc, err := openapi.New().Parse(string(body))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := discovery.AutoDetectFS(filepath.Join(t.TempDir(), "api"), os.DirFS("."), discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.RouteMatches) == 0 {
		t.Fatal("expected server registrations linked to the served document")
	}
	operations := map[string]bool{}
	registered := map[string]bool{}
	for _, m := range scan.RouteMatches {
		if m.SpecPath == "openapi.yaml" {
			operations[m.Operation] = true
			registered[m.Route] = true
		}
	}
	for _, op := range doc.Operations {
		if !operations[op.Key] {
			t.Errorf("no matching registration for %s", op.Key)
		}
	}
	for _, routes := range scan.RouteLocations {
		for route, loc := range routes {
			if discovery.IsHTTPKey(route) && !registered[route] {
				t.Errorf("undocumented registration %s at %s", route, loc)
			}
		}
	}
}

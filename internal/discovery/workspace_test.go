package discovery_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const workspaceBooks = `openapi: 3.0.3
info: {title: Books, version: 1.0.0}
paths:
  /books/{isbn}:
    get:
      responses:
        "200": {description: available}
`

func TestWorkspaceScansSeparateProjectsTogether(t *testing.T) {
	root := t.TempDir()
	api, web := filepath.Join(root, "catalog"), filepath.Join(root, "other", "shop")
	mustWriteFile(t, filepath.Join(api, "server.ts"), "app.get('/books/:id', handler)")
	mustWriteFile(t, filepath.Join(api, "spec.yaml"), workspaceBooks)
	mustWriteFile(t, filepath.Join(api, "CODEOWNERS"), "* @org/books\n")
	mustWriteFile(t, filepath.Join(web, "client.ts"), "// load book\nfetch('http://catalog/books/123')")
	mustWriteFile(t, filepath.Join(web, ".github/CODEOWNERS"), "* @org/cart\n")

	r, err := discovery.AutoDetectWorkspace([]string{api, web}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, r, "catalog", "shop")
	// A literal URL retains conservative service-level evidence alongside
	// the precise call, just as it does inside one project.
	if len(r.Dependencies) != 2 || r.Dependencies[0].OperationKey != "*" || r.Dependencies[1].Producer != "catalog" ||
		r.Dependencies[1].Consumer != "shop" || r.Dependencies[1].OperationKey != "GET /books/{isbn}" || r.Dependencies[1].Evidence != "shop/client.ts:2" {
		t.Fatalf("incorrect cross-project evidence: %+v", r.Dependencies)
	}
	if len(r.RouteMatches) != 1 || r.RouteMatches[0].Location != "catalog/server.ts:1" || r.RouteMatches[0].SpecPath != "catalog/spec.yaml" {
		t.Fatalf("lost handler evidence: %+v", r.RouteMatches)
	}
	if r.ServiceTeams["catalog"] != "books" || r.ServiceTeams["shop"] != "cart" {
		t.Fatalf("owners escaped their project: %+v", r.ServiceTeams)
	}
	for _, dir := range []string{api, web} {
		alone, err := discovery.AutoDetectWithOptions(dir, discovery.AutoDetectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(dir)
		if len(alone.Services) != 1 || alone.Services[0].Name != name || alone.ServiceTeams[name] != r.ServiceTeams[name] {
			t.Fatalf("ownership changed from independent scan of %s: %+v, %+v", name, alone.Services, alone.ServiceTeams)
		}
	}
	reversed, err := discovery.AutoDetectWorkspace([]string{web, api}, discovery.AutoDetectOptions{})
	if err != nil || !reflect.DeepEqual(r, reversed) {
		t.Fatalf("input order changed discovery: %v", err)
	}
	body, err := json.Marshal(r)
	if err != nil || strings.Contains(string(body), filepath.Base(filepath.Dir(root))) || r.RootDir != "workspace" {
		t.Fatalf("unexpected host path in result: %s, %v", body, err)
	}
}

func TestWorkspaceStandaloneAPIInputs(t *testing.T) {
	root := t.TempDir()
	client, api, other := filepath.Join(root, "client"), filepath.Join(root, "catalog.yaml"), filepath.Join(root, "other.graphql")
	mustWriteFile(t, api, workspaceBooks)
	mustWriteFile(t, other, "type Query { version: String }")
	mustWriteFile(t, filepath.Join(root, "tessera.yaml"), "service: adjacent")
	mustWriteFile(t, filepath.Join(root, "adjacent.yaml"), workspaceBooks)
	mustWriteFile(t, filepath.Join(client, "client.ts"), "fetch('/books/123')")
	r, err := discovery.AutoDetectWorkspace([]string{client, api, other}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, r, "catalog", "client", "other")
	if len(r.Specs) != 2 || r.Specs[0].RelPath != "catalog/catalog.yaml" || r.Specs[1].RelPath != "other/other.graphql" ||
		len(r.Dependencies) != 1 || r.Dependencies[0].OperationKey != "GET /books/{isbn}" || r.Dependencies[0].Producer != "catalog" {
		t.Fatalf("unexpected standalone discovery: %+v, %+v", r.Specs, r.Dependencies)
	}
	standalone := filepath.Join(root, "openapi.yaml")
	mustWriteFile(t, standalone, workspaceBooks)
	r, err = discovery.AutoDetectWorkspace([]string{standalone}, discovery.AutoDetectOptions{})
	if err != nil || len(r.Specs) != 1 || r.Specs[0].ServiceName != "openapi" || r.Specs[0].RelPath != "openapi/openapi.yaml" {
		t.Fatalf("generic file input: %+v, %v", r, err)
	}
}

func TestWorkspaceLocalManifestsAndExternalDependency(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "projects"), filepath.Join(root, "cli")
	mustWriteFile(t, filepath.Join(a, "backend/inventory/tessera.yaml"), "service: warehouse\ninterfaces: [{spec: api.yaml}]")
	mustWriteFile(t, filepath.Join(a, "backend/inventory/api.yaml"), workspaceBooks)
	mustWriteFile(t, filepath.Join(b, "tessera.yaml"), "service: counter\ndependencies: [{service: warehouse}]")
	r, err := discovery.AutoDetectWorkspace([]string{a, b}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Services) != 2 || len(r.Manifests) != 2 || r.Manifests[1].RelDir != "projects/backend/inventory" ||
		len(r.Dependencies) != 1 || r.Dependencies[0].Evidence != "cli/tessera.yaml" ||
		len(r.Specs) != 1 || r.Specs[0].ServiceName != "warehouse" || r.Specs[0].RelPath != "projects/backend/inventory/api.yaml" {
		t.Fatalf("incorrect project metadata: %+v", r)
	}

	mustWriteFile(t, filepath.Join(b, "tessera.yaml"), "service: warehouse\n")
	if _, err := discovery.AutoDetectWorkspace([]string{a, b}, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "warehouse") {
		t.Fatalf("accepted conflicting declarations: %v", err)
	}
	mustWriteFile(t, filepath.Join(b, "tessera.yaml"), "service: counter\ninterfaces: [{spec: ../projects/backend/inventory/api.yaml}]")
	if _, err := discovery.AutoDetectWorkspace([]string{a, b}, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("cross-mount read: %v", err)
	}
}

func TestWorkspaceInputValidation(t *testing.T) {
	root := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(root, name)
		mustWriteFile(t, p, body)
		return p
	}
	api := file("one/books.yaml", workspaceBooks)
	other := file("two/Books.json", `{"openapi":"3.0.3","paths":{}}`)
	sameName := []string{file("one/openapi.yaml", workspaceBooks), file("two/openapi.yaml", workspaceBooks)}
	if _, err := discovery.AutoDetectWorkspace(sameName, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) ||
		!strings.Contains(err.Error(), "distinct API filenames") {
		t.Fatalf("missing guidance for duplicate generic documents: %v", err)
	}
	for _, inputs := range [][]string{
		nil, {""}, {"https://example.invalid/openapi.json"}, {filepath.Join(root, "missing")},
		{file("notes.txt", workspaceBooks)}, {file("query.graphql", "query { version }")}, {file("package.json", "{}")},
		{file("large.yaml", workspaceBooks+strings.Repeat(" ", 2<<20))},
		{api, other}, {root, api}, {filepath.Dir(api), root}, {api, api},
	} {
		if _, err := discovery.AutoDetectWorkspace(inputs, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) || strings.Contains(err.Error(), root) {
			t.Errorf("expected safe invalid input error for %q, got %v", inputs, err)
		}
	}
}

func TestWorkspaceConflictingOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, service string
	}{
		{"generated service name", "module example.org/ledger\n", "module sample.test/ledger/v2\n", "ledger"},
		{"alias", repoService + "---\n" + repoWorkload, "service: shop-public\n", "shop-public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			a, b := filepath.Join(root, "one"), filepath.Join(root, "two")
			first, second := "go.mod", "go.mod"
			if tc.name == "alias" {
				first, second = "workload.yaml", "tessera.yaml"
			}
			mustWriteFile(t, filepath.Join(a, first), tc.first)
			mustWriteFile(t, filepath.Join(b, second), tc.second)
			_, err := discovery.AutoDetectWorkspace([]string{a, b}, discovery.AutoDetectOptions{})
			if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), tc.service) {
				t.Fatalf("expected collision on %q, got %v", tc.service, err)
			}
		})
	}
}

func TestWorkspaceKeepsAmbiguousCallsUnresolved(t *testing.T) {
	root := t.TempDir()
	a, b, client := filepath.Join(root, "books.yaml"), filepath.Join(root, "library.yaml"), filepath.Join(root, "reader")
	mustWriteFile(t, a, workspaceBooks)
	mustWriteFile(t, b, workspaceBooks)
	mustWriteFile(t, filepath.Join(client, "client.ts"), "fetch('/books/123')")
	res, err := discovery.AutoDetectWorkspace([]string{a, b, client}, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil || len(res.Specs) != 2 || len(res.Dependencies) != 0 {
		t.Fatalf("ambiguous provider selected: %+v, %v", res, err)
	}
}

func TestWorkspaceProtobufDoesNotImportUnselectedFiles(t *testing.T) {
	root := t.TempDir()
	service := filepath.Join(root, "library.proto")
	mustWriteFile(t, service, `syntax = "proto3";
import "types.proto";
service Library { rpc Read(Book) returns (Book); }
`)
	mustWriteFile(t, filepath.Join(root, "types.proto"), `syntax = "proto3"; message Book { string title = 1; }`)
	r, err := discovery.AutoDetectWorkspace([]string{service}, discovery.AutoDetectOptions{})
	if err != nil || len(r.Specs) != 1 || len(r.ImplementationFindings) != 1 {
		t.Fatalf("expected an unresolved import, got %+v, %v", r, err)
	}
	f := r.ImplementationFindings[0]
	if f.Code != "INVALID_PROTOBUF" || f.SpecPath != "library/library.proto" || f.ServiceName != "library" || !strings.Contains(f.Message, "types.proto") {
		t.Fatalf("lost the virtual provider or import path: %+v", f)
	}
	r, err = discovery.AutoDetectWorkspace([]string{root}, discovery.AutoDetectOptions{})
	if err != nil || len(r.Specs) != 1 || len(r.ImplementationFindings) != 0 {
		t.Fatalf("failed to resolve imports inside a selected directory: %+v, %v", r, err)
	}
}

func TestWorkspaceGoHandlersOutsideCommandRoot(t *testing.T) {
	root := t.TempDir()
	var inputs []string
	for _, name := range []string{"books", "authors"} {
		dir := filepath.Join(root, name+"-repository")
		inputs = append(inputs, dir)
		mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.org/"+name+"\n")
		mustWriteFile(t, filepath.Join(dir, "cmd", name, "main.go"), "package main\nfunc main() {}\n")
		mustWriteFile(t, filepath.Join(dir, "internal/routes.go"), "package routes\nfunc register() { mux.HandleFunc(\"GET /"+name+"\", handle) }")
		single, err := discovery.AutoDetectWithOptions(dir, discovery.AutoDetectOptions{})
		if err != nil || single.RouteLocations[name]["GET /"+name] != "internal/routes.go:2" {
			t.Fatalf("independent scan of %s: %+v, %v", name, single, err)
		}
	}
	combined, err := discovery.AutoDetectWorkspace(inputs, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, combined, "authors", "books")
	for _, name := range []string{"books", "authors"} {
		routes := combined.RouteLocations[name]
		if len(routes) != 1 || routes["GET /"+name] != name+"-repository/internal/routes.go:2" {
			t.Fatalf("wrong ownership: %+v", combined.RouteLocations)
		}
	}
	if len(combined.Specs) != 2 {
		t.Fatalf("expected separate inferred contracts: %+v", combined.Specs)
	}
}

func TestWorkspaceSkipsLinks(t *testing.T) {
	root := t.TempDir()
	api := filepath.Join(root, "service")
	mustWriteFile(t, filepath.Join(api, "routes.ts"), "app.get('/books/:id', handler)")
	mustWriteFile(t, filepath.Join(root, "unrelated.yaml"), workspaceBooks)
	link := filepath.Join(api, "link.yaml")
	if err := os.Symlink("../unrelated.yaml", link); err != nil {
		t.Skip(err)
	}
	r, err := discovery.AutoDetectWorkspace([]string{api}, discovery.AutoDetectOptions{})
	if err != nil || len(r.Specs) != 0 {
		t.Fatalf("followed adjacent link: %+v, %v", r, err)
	}
	if _, err := discovery.AutoDetectWorkspace([]string{link}, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatal("accepted file symlink")
	}
	mustWriteFile(t, filepath.Join(api, "schemas/api.yaml"), workspaceBooks)
	if err := os.Symlink("schemas", filepath.Join(api, "alias")); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(api, "tessera.yaml"), "service: books\ninterfaces: [{spec: alias/api.yaml}]")
	if _, err := discovery.AutoDetectWorkspace([]string{api}, discovery.AutoDetectOptions{}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("followed symlink via explicit manifest: %v", err)
	}
}

func TestWorkspaceSharedInfraNodesMergeCleanly(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "orders"), filepath.Join(root, "shipping")
	mustWriteFile(t, filepath.Join(a, "docker-compose.yml"), `services:
  orders:
    build: .
    depends_on: [postgres, kafka]
  postgres:
    image: postgres:16
  kafka:
    image: bitnami/kafka:3.7
`)
	mustWriteFile(t, filepath.Join(a, "server.ts"), "app.get('/orders', handler)\n")
	mustWriteFile(t, filepath.Join(b, "docker-compose.yml"), `services:
  shipping:
    build: .
    depends_on: [postgres, kafka]
  postgres:
    image: postgres:16
  kafka:
    image: bitnami/kafka:3.7
`)
	mustWriteFile(t, filepath.Join(b, "server.ts"), "app.get('/shipments', handler)\n")

	r, err := discovery.AutoDetectWorkspace([]string{a, b}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatalf("shared infra collision failed workspace scan: %v", err)
	}
	checkMarkerNames(t, r, "orders", "shipping")
	kinds := map[string]domain.NodeKind{}
	for _, s := range r.Services {
		kinds[s.Name] = s.Kind
	}
	if kinds["postgres"] != domain.NodeDatabase || kinds["kafka"] != domain.NodeQueue {
		t.Fatalf("expected merged postgres database and kafka queue, got %+v", kinds)
	}
	reversed, err := discovery.AutoDetectWorkspace([]string{b, a}, discovery.AutoDetectOptions{})
	if err != nil || !reflect.DeepEqual(r, reversed) {
		t.Fatalf("shared infra merge depended on input order: %v", err)
	}
}

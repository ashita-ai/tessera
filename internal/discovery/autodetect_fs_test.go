package discovery_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestAutoDetectFSDiskParity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "warehouse")
	files := fstest.MapFS{
		".github/CODEOWNERS": {Data: []byte("* @org/default\n/apps/portal/ @org/experience\n")},
		"services/catalog/tessera.yaml": {Data: []byte(`service: catalog
team: stock
interfaces:
  - {name: public, spec: ../../contracts/api.yaml}
`)},
		"contracts/api.yaml": {Data: []byte(`openapi: 3.0.3
info: {title: Catalog, version: 1.0.0}
paths:
  /items:
    get:
      responses:
        "200": {description: OK}
`)},
		"services/catalog/main.go": {Data: []byte(`package main
func main() { http.HandleFunc("GET /items", list) }`)},
		"apps/portal/tessera.yaml": {Data: []byte(`service: portal
dependencies:
  - {service: catalog, operations: ["GET /items"]}
`)},
		"apps/portal/package.json":  {Data: []byte(`{"name":"portal"}`)},
		"apps/portal/tsconfig.json": {Data: []byte("{}")},
		"apps/portal/routes.ts":     {Data: []byte(`app.get("/portal", show)`)},
		"src/Host/AppHost.cs": {Data: []byte(`var builder = DistributedApplication.CreateBuilder(args);
builder.AddProject<Projects.Exporter>("exporter");`)},
		"src/Exporter/Exporter.csproj": {Data: []byte("<Project/>")},
		".hidden/tessera.yaml":         {Data: []byte("invalid")},
		"vendor/tessera.yaml":          {Data: []byte("invalid")},
	}

	for path, file := range files {
		mustWriteFile(t, filepath.Join(root, path), string(file.Data))
	}
	for _, opts := range []discovery.AutoDetectOptions{
		{SynthesizeContracts: true},
		{SynthesizeContracts: true, SpecPaths: []string{"./contracts/"}},
	} {
		disk, err := discovery.AutoDetectWithOptions(root, opts)
		if err != nil {
			t.Fatal(err)
		}
		got, err := discovery.AutoDetectFS(root, files, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, disk) {
			t.Fatalf("virtual scan %+v differs from disk scan %+v", got, disk)
		}
		if got.RootDir != root || len(got.Manifests) != 2 || got.Manifests[0].RelPath != "apps/portal/tessera.yaml" ||
			got.ServiceTeams["catalog"] != "stock" || got.ServiceTeams["portal"] != "experience" || got.ServiceTeams["exporter"] != "default" {
			t.Fatalf("unexpected paths or ownership: %+v", got)
		}
		if len(got.Specs) != 2-len(opts.SpecPaths) || got.Specs[0].AbsPath != filepath.Join(root, "contracts/api.yaml") ||
			got.RouteLocations["catalog"]["GET /items"] != "services/catalog/main.go:2" {
			t.Fatalf("unexpected contracts or routes: %+v, %+v", got.Specs, got.RouteLocations)
		}
		if len(got.Dependencies) != 1 || got.Dependencies[0].Consumer != "portal" || got.Dependencies[0].Producer != "catalog" ||
			got.Dependencies[0].OperationKey != "GET /items" {
			t.Fatalf("unexpected dependencies: %+v", got.Dependencies)
		}
	}
}

func TestAutoDetectFSProtoProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "warehouse")
	files := fstest.MapFS{
		"compose.yaml": {Data: []byte("services:\n  ledger: {build: .}\n  gateway: {build: .}\n")},
		"api/service.proto": {Data: []byte(`syntax="proto3"; package reports;
import "warehouse/api/types.proto";
service LedgerService { rpc Read(Item) returns (Item); }`)},
		"api/types.proto": {Data: []byte(`syntax="proto3"; package reports;
import "shared/key.proto";
message Item { Key key = 1; }`)},
		"shared/key.proto": {Data: []byte(`syntax="proto3"; package reports; message Key { string id = 1; }`)},
		"src/warehouse-gateway/main.go": {Data: []byte(`package main
func main() { pb.NewLedgerServiceClient(conn).Read(ctx, req) }`)},
		"src/ledger/build.gradle": {},
	}

	opts := discovery.AutoDetectOptions{SpecPaths: []string{"api/service.proto"}}
	got, err := discovery.AutoDetectFS(root, files, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("project label should not exist: %v", err)
	}
	if len(got.Specs) != 1 || got.Specs[0].ServiceName != "ledger" ||
		got.Specs[0].AbsPath != filepath.Join(root, "api/service.proto") {
		t.Fatalf("unexpected contracts or errors: %+v, %+v", got.Specs, got.ImplementationFindings)
	}
	path, _, imports, err := grpcengine.DecodeBundle(got.Specs[0].Content)
	if err != nil || path != "api/service.proto" || len(imports) != 2 ||
		imports["warehouse/api/types.proto"] != string(files["api/types.proto"].Data) ||
		imports["shared/key.proto"] != string(files["shared/key.proto"].Data) {
		t.Fatalf("unexpected gRPC bundle: %q %+v, %v", path, imports, err)
	}
	if len(got.Services) != 2 || got.Services[0].RootPath != "src/warehouse-gateway" ||
		got.Services[1].RootPath != "src/ledger" || got.Services[1].Language != "java" {
		t.Fatalf("incorrect service ownership: %+v", got.Services)
	}
	if len(got.Dependencies) != 1 || got.Dependencies[0].OperationKey != "reports.LedgerService/Read" ||
		got.Dependencies[0].Evidence != "src/warehouse-gateway/main.go:2" {
		t.Fatalf("missing caller evidence: %+v", got.Dependencies)
	}
	for path, file := range files {
		mustWriteFile(t, filepath.Join(root, path), string(file.Data))
	}
	disk, err := discovery.AutoDetectWithOptions(root, opts)
	if err != nil || !reflect.DeepEqual(disk, got) {
		t.Fatalf("disk scan %+v differs from virtual %+v, %v", disk, got, err)
	}

	// A filesystem may implement only Open. Looking up "services" with
	// fs.Lstat would then follow a link and make the gateway root ambiguous.
	files["services"] = &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte(".hidden")}
	files[".hidden/gateway/main.go"] = &fstest.MapFile{Data: []byte("package main")}
	linked, err := discovery.AutoDetectFS(root, struct{ fs.FS }{files}, opts)
	if err != nil || !reflect.DeepEqual(linked, got) {
		t.Fatalf("symlink changed gRPC ownership: %+v, %v", linked, err)
	}
}

func TestAutoDetectFSIgnoresCheckout(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "tessera.yaml"), "service: checkout\n")
	mustWriteFile(t, filepath.Join(root, "CODEOWNERS"), "* @org/checkout\n")
	mustWriteFile(t, filepath.Join(root, "compose.yaml"), "services:\n  store: {build: .}\n")
	mustWriteFile(t, filepath.Join(root, "api.graphql"), "type Query { live: String }")
	mustWriteFile(t, filepath.Join(root, ".git/HEAD"), "refs/heads/main")
	mustWriteFile(t, filepath.Join(root, "apps/worker/main.go"), "package main")
	// Both revisions have .git metadata. Only disk detection can ask Git for authors.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho called > git-called\necho Author\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}

	files := fstest.MapFS{
		".git/HEAD":            {Data: []byte("refs/heads/old")},
		"tessera.yaml":         {Data: []byte("service: snapshot\ninterfaces:\n  - {spec: api.graphql}\n")},
		"CODEOWNERS":           {Data: []byte("* @org/history\n")},
		"compose.yaml":         {Data: []byte("services:\n  snapshot: {build: .}\n")},
		"api.graphql":          {Data: []byte("type Query { old: String }")},
		"apps/worker":          {Mode: fs.ModeSymlink, Data: []byte("../.hidden")},
		".hidden/tessera.yaml": {Data: []byte("invalid")},
		"ignored.yaml":         {Mode: fs.ModeSymlink, Data: []byte(".hidden/api.yaml")},
		".hidden/api.yaml":     {Data: []byte("openapi: 3.0.3\npaths: {}")},
	}
	got, err := discovery.AutoDetectFS(root, files, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != 1 || got.ServiceTeams["snapshot"] != "history" ||
		len(got.Specs) != 1 || got.Specs[0].Content != string(files["api.graphql"].Data) {
		t.Fatalf("unexpected checkout or symlink entry: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "git-called")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("virtual scan invoked git: %v", err)
	}
	delete(files, "api.graphql")
	if _, err := discovery.AutoDetectFS(root, files, discovery.AutoDetectOptions{}); err == nil || !strings.Contains(err.Error(), "api.graphql") {
		t.Fatalf("missing virtual spec must not fall back to disk: %v", err)
	}

	if runtime.GOOS != "windows" {
		if _, err := discovery.AutoDetect(root, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "git-called")); err != nil {
			t.Fatalf("disk scan did not invoke git: %v", err)
		}
	}
}

func TestComposeTestRunnerDoesNotStealAppRoot(t *testing.T) {
	files := fstest.MapFS{
		"compose.yml": {Data: []byte(`services:
  backend:
    build: ./backend
  frontend:
    build: ./frontend
`)},
		"compose.override.yml": {Data: []byte(`services:
  playwright:
    build:
      dockerfile: frontend/Dockerfile.playwright
    depends_on:
      - frontend
      - backend
  cypress-e2e:
    build:
      context: ./frontend
      dockerfile: Dockerfile.e2e
`)},
		"frontend/package.json":         {Data: []byte(`{"name":"frontend","dependencies":{"react":"19.0.0"}}`)},
		"frontend/Dockerfile":           {Data: []byte("FROM node:22\n")},
		"frontend/Dockerfile.playwright": {Data: []byte("FROM mcr.microsoft.com/playwright:v1.50.0\n")},
		"frontend/src/api.ts":           {Data: []byte("export const load = () => fetch('http://backend/api/v1/items');\n")},
		"backend/package.json":          {Data: []byte(`{"name":"backend","dependencies":{"express":"4.19.0"}}`)},
		"backend/server.ts":             {Data: []byte("app.get('/api/v1/items', handler);\n")},
	}
	res, err := discovery.AutoDetectFS("/virtual/project", files, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetectFS failed: %v", err)
	}
	svcs := map[string]string{}
	for _, s := range res.Services {
		svcs[s.Name] = s.RootPath
	}
	if _, leaked := svcs["playwright"]; leaked {
		t.Fatalf("test runner playwright leaked into services: %+v", svcs)
	}
	if _, leaked := svcs["cypress-e2e"]; leaked {
		t.Fatalf("test runner cypress-e2e leaked into services: %+v", svcs)
	}
	if svcs["frontend"] != "frontend" {
		t.Fatalf("frontend root_path = %q, want %q (all services: %+v)", svcs["frontend"], "frontend", svcs)
	}
	linked := false
	for _, d := range res.Dependencies {
		if d.Consumer == "frontend" && d.Producer == "backend" && d.OperationKey == "GET /api/v1/items" {
			linked = true
		}
	}
	if !linked {
		t.Fatalf("expected frontend -> backend GET /api/v1/items edge, got %+v", res.Dependencies)
	}
}

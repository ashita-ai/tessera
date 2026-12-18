package discovery_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestScanDirectoryAndCodeOwners(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "CODEOWNERS"), []byte("# owners\n/api/ @acme/commerce\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "api"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "api", "orders.yaml"), []byte("openapi: 3.0.3\ninfo:\n  title: Orders\n  version: 1.0.0\npaths: {}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "api", "orders.proto"), []byte("syntax = \"proto3\";\npackage orders.v1;\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "tessera.yaml"), []byte("service: orders-api\nteam: commerce\ninterfaces:\n  - name: http\n    protocol: openapi\n    spec: api/orders.yaml\n"), 0o600)

	res, err := discovery.ScanDirectory(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(res.Manifests) != 1 || res.Manifests[0].Service != "orders-api" {
		t.Fatalf("expected 1 manifest, got %+v", res.Manifests)
	}
	if len(res.Specs) != 2 {
		t.Fatalf("expected 2 specs, got %+v", res.Specs)
	}
	protos := map[domain.Protocol]bool{}
	for _, s := range res.Specs {
		protos[s.Protocol] = true
	}
	if !protos[domain.ProtocolOpenAPI] || !protos[domain.ProtocolGRPC] {
		t.Fatalf("expected openapi & grpc detected, got %+v", protos)
	}
	if res.CodeOwners["/api/"] != "acme/commerce" {
		t.Fatalf("unexpected codeowners: %+v", res.CodeOwners)
	}
}

func TestScanHidesEnvironmentValues(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "compose.yaml"), `
services:
  db:
    image: postgres:16
  orders:
    build: .
    environment:
      DATABASE_URL: postgres://user:private-value@db:5432/orders?sig=private-param
`)
	detected, err := discovery.AutoDetect(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	response := detected.ToScanResponse(false, nil)
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "env:DATABASE_URL") || strings.Contains(string(raw), "private-") {
		t.Fatalf("expected only env names and dependency targets in public scan: %s", raw)
	}
}

func TestDetectSpecDistinguishesServerContracts(t *testing.T) {
	for _, tc := range []struct {
		file, content string
		want          domain.Protocol
	}{
		{"package.json", `{"dependencies":{"openapi":"^3.0.0"}}`, ""},
		{"deploy.yaml", "annotations:\n  openapi: /api.yaml", ""},
		{"query.gql", "query ListOrders { orders { id } }", ""},
		{"fragment.graphql", "fragment Fields on Order { id }", ""},
		{"anonymous.graphql", "# Query\n{ orders { id } }", ""},
		{"schema.graphqls", "type Query { orders: [String!]! }", domain.ProtocolGraphQL},
		{"spec.yaml", "openapi: 3.1.0\npaths: {}", domain.ProtocolOpenAPI},
		{"spec.json", `{"openapi":"3.0.3","paths":{}}`, domain.ProtocolOpenAPI},
		{"service.proto", `syntax = "proto3";`, domain.ProtocolGRPC},
	} {
		t.Run(tc.file, func(t *testing.T) {
			got, ok := discovery.DetectSpec(tc.file, tc.content)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("detected %s (%t), want %s", got, ok, tc.want)
			}
		})
	}
}

func TestManifestSpecMustExistInsideRepository(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	mustWriteFile(t, outside, "openapi: 3.0.3")
	if err := os.Symlink(outside, filepath.Join(root, "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{"missing.yaml", outside, "linked.yaml"} {
		mustWriteFile(t, filepath.Join(root, "tessera.yaml"), "service: orders\ninterfaces:\n  - name: http\n    spec: "+spec+"\n")
		if _, err := discovery.AutoDetect(root, nil); err == nil || !strings.Contains(err.Error(), "tessera.yaml") {
			t.Fatalf("expected actionable manifest failure for %s, got %v", spec, err)
		}
	}
}

func TestNoFabricatedServicesForEmptyOrInfrastructureOnlyScan(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "README.md"), "This directory has no services.")
	scan, err := discovery.AutoDetect(root, nil)
	if err != nil || len(scan.Services) != 0 {
		t.Fatalf("empty scan: %+v, %v", scan, err)
	}
	mustWriteFile(t, filepath.Join(root, "compose.yml"), "services:\n  db:\n    image: postgres:16\n")
	scan, err = discovery.AutoDetect(root, nil)
	if err != nil || len(scan.Services) != 1 || scan.Services[0].Kind != domain.NodeDatabase {
		t.Fatalf("infra-only scan: %+v, %v", scan, err)
	}
}

func TestManifestDependenciesDoNotClaimLocalContracts(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "tessera.yaml"), `
service: billing
dependencies:
  - service: orders
    operations: ["GET /orders"]
    used_fields: [id]
  - service: orders
    operations: ["GET /orders"]
    used_fields: [currency]
`)
	mustWriteFile(t, filepath.Join(dir, "openapi.yaml"), "openapi: 3.0.3\npaths: {}\n")
	scan, err := discovery.AutoDetect(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Specs) != 1 || scan.Specs[0].ServiceName != "billing" {
		t.Fatalf("incorrect ownership: %+v", scan.Specs)
	}
	if len(scan.Dependencies) != 1 || strings.Join(scan.Dependencies[0].UsedFields, ",") != "currency,id" {
		t.Fatalf("discarded consumer field declaration: %+v", scan.Dependencies)
	}
}

func TestDetectOpenAPIWithEscapedJSONTitle(t *testing.T) {
	raw := `{"openapi":"3.1.0","info":{"title":"\ud83d\ude80"},"paths":{}}`
	if protocol, ok := discovery.DetectSpec("api.json", raw); !ok || protocol != domain.ProtocolOpenAPI {
		t.Fatalf("escaped JSON title prevented discovery: %s, %v", protocol, ok)
	}
}

func TestIncompleteDocumentsRetainRootVersionEvidence(t *testing.T) {
	for _, raw := range []string{
		"openapi: 3.1.0\npaths: [",
		"---\n'swagger': '2.0'\npaths: {}\npaths: {}",
		`{"info":{"title":"Demo"}, "openapi":"3.0.3","paths":{`,
		`{"swagger": "2.0", "paths": [`,
	} {
		if protocol, ok := discovery.DetectSpec("draft.yaml", raw); !ok || protocol != domain.ProtocolOpenAPI {
			t.Errorf("lost invalid spec %q", raw)
		}
	}
	for _, raw := range []string{
		"dependencies:\n  swagger: 2.0\nbroken: [",
		`{"dependencies":{"openapi":"3.0.3"},"scripts":{`,
		`{"openapi":{"generator":"test"}, "scripts":{`,
		"kind: ConfigMap\ndata:\n  spec: |\n    openapi: 3.1.0\n---\nkind: Service",
	} {
		if _, ok := discovery.DetectSpec("config.yaml", raw); ok {
			t.Errorf("misclassified %q", raw)
		}
	}
}

func TestJSONHeaderEvidence(t *testing.T) {
	for _, raw := range []string{
		`{"swagger":45321,".openapi":2345,"info":12,"paths":52,"components":14,"definitions":50}`,
		`{"items":[{"openapi":"3.1.0"}]}`,
		`{"openapi":{"generator":true},"scripts":{}}`,
		`{"OpenAPI":"3.1.0"}`,
	} {
		if _, ok := discovery.DetectSpec("dictionary.json", raw); ok {
			t.Errorf("classified %s as a contract", raw)
		}
	}
	for _, raw := range []string{
		`{"opena\u0070i":"3.1.0","paths":{}}`,
		`{"swagger":2.0,"paths":{}}`,
		`{"openapi":"3.1.0","openapi":null}`,
		`{"swagger":0,"openapi":"3.0.3"}`,
		`{"paths":{},"openapi":99999}`,
		`{"openapi":"unsupported"}`,
		`{"openapi":"3.1.0","info":{},"paths":{}} {}`,
	} {
		if _, ok := discovery.DetectSpec("api.json", raw); !ok {
			t.Errorf("lost contract %s", raw)
		}
	}
}

func BenchmarkDetectJSONDictionary(b *testing.B) {
	var data strings.Builder
	data.WriteString(`{"swagger":45678,"info":22,"components":53`)
	for i := 0; i < 128000; i++ {
		fmt.Fprintf(&data, `,"tok%d":%d`, i, i)
	}
	data.WriteByte('}')
	raw := data.String()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		if _, ok := discovery.DetectSpec("dictionary.json", raw); ok {
			b.Fatal("token dictionary classified as contract")
		}
	}
}

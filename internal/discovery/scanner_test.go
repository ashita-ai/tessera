package discovery_test

import (
	"os"
	"path/filepath"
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

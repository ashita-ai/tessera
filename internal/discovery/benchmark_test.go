package discovery_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// BenchmarkAutoDetect reports coverage alongside resource use so dropping
// callers cannot look like a performance improvement. Set TESSERA_BENCH_REPO
// for an existing checkout, otherwise the benchmark is entirely synthetic.
func BenchmarkAutoDetect(b *testing.B) {
	root := os.Getenv("TESSERA_BENCH_REPO")
	if root == "" {
		root = b.TempDir()
		write := func(name, source string) {
			b.Helper()
			p := filepath.Join(root, "services", name)
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(source), 0600); err != nil {
				b.Fatal(err)
			}
		}
		for i := range 120 {
			write(fmt.Sprintf("catalog/routes/route_%d.go", i), fmt.Sprintf(`package routes
func register%d(m *http.ServeMux) { m.HandleFunc("GET /v2/items/%d/{sku}",lookup) }`, i, i))
			write(fmt.Sprintf("client/pages/item_%d.ts", i), fmt.Sprintf("export function item(sku: string) {return fetch('/v2/items/%d/' + sku)}", i))
		}
	}
	var calls, nodes, specs int
	for b.Loop() {
		found, err := discovery.AutoDetect(root, nil)
		if err != nil {
			b.Fatal(err)
		}
		calls = 0
		for _, d := range found.Dependencies {
			if d.OperationKey != "" && d.OperationKey != "*" {
				calls++
			}
		}
		nodes, specs = len(found.Services), len(found.Specs)
	}
	b.ReportMetric(float64(calls), "caller-operations")
	b.ReportMetric(float64(nodes), "nodes")
	b.ReportMetric(float64(specs), "contracts")
}

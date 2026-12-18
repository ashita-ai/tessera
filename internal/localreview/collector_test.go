package localreview

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestCollectorAcrossWorkspace(t *testing.T) {
	root := t.TempDir()
	write := func(name, s string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const route = "POST /v1/logs"
	const config = `receivers: {otlp: {}}
exporters:
  otlphttp:
    endpoint: ${env:DEST}
service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [otlphttp]
`
	const server = `package main
func main() {
 mux.HandleFunc("POST /v1/logs", logs)
}
`
	write("backend/services/sink/main.go", server)
	for i := range 6 {
		write(fmt.Sprintf("agents/logs%d.yml", i), config)
	}
	scan := func() map[reviewOperation]*CollectorHints {
		t.Helper()
		found, err := discovery.AutoDetectWorkspace([]string{filepath.Join(root, "backend"), filepath.Join(root, "agents")}, discovery.AutoDetectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return collectorHints(found)
	}
	key := reviewOperation{"sink", route}
	hints := scan()[key]
	if hints == nil || len(hints.Sites) != 6 {
		t.Fatal(hints)
	}
	q := impactQuery{file: "agents/logs5.yml", line: 9}
	page := hints.sample(q.collectorSite)
	if page.Omitted != 2 || len(page.Sites) != 4 || page.Sites[3].File != q.file || hints.Sites[3].File == q.file {
		t.Fatal(page)
	}
	write("backend/services/another/main.go", server)
	if ambiguous := scan(); len(ambiguous) != 0 {
		t.Fatalf("runtime base resolved to an arbitrary service: %v", ambiguous)
	}
	write("agents/specific.yml", strings.Replace(config, "${env:DEST}", "http://sink:4318", 1))
	scoped := scan()
	if len(scoped) != 1 || scoped[key] == nil || len(scoped[key].Sites) != 1 || scoped[key].Sites[0].File != "agents/specific.yml" {
		t.Fatal(scoped)
	}
}

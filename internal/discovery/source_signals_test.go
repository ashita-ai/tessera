package discovery

import (
	"strings"
	"testing"
)

func TestSourceSignalsAcrossFastPaths(t *testing.T) {
	sig := newCodeSignals()
	analyzeGoSource(sig, "env.go", `package api
func load(){ os.LookupEnv("GO_LOOKUP"); envOr("GO_DEFAULT","") }`)
	analyzeJSSource(sig, "index.ts", `const base = import.meta.env.WEB_URL; let origin = process.env['WEB_ORIGIN'];`)
	analyzePythonSource(sig, "main.py", "\n# ignored\n@app.get('/orders')\ndef orders():\n  return os.environ['PY_KEY']\n")
	for _, key := range []string{"GO_LOOKUP", "GO_DEFAULT", "WEB_URL", "WEB_ORIGIN", "PY_KEY"} {
		if !sig.envVars[key] {
			t.Errorf("missing %s in %+v", key, sig.envVars)
		}
	}
	if !sig.routes["GET /orders"] {
		t.Fatalf("missing Python route: %+v", sig.routes)
	}
	scanURIsAndURLs(sig, "\nvalue = 'HTTPS://orders.internal/catalog'\n")
	scanURIsAndURLs(sig, "https://store-grpcs://false-host")
	if _, ok := sig.calledHosts["false-host"]; ok {
		t.Fatal("recognized a second scheme within the previous host")
	}
	if sig.calledHosts["orders.internal"] == "" {
		t.Fatalf("missed mixed-case URL %+v", sig.calledHosts)
	}
}

func BenchmarkSourceURLs(b *testing.B) {
	body := strings.Repeat("const endpoint = '/orders';\n", 4096)
	for _, tc := range []struct{ name, source string }{{"relative", body}, {"absolute", body + "\nconst base='https://orders:8443/'"}} {
		b.Run(tc.name, func(b *testing.B) {
			sig := newCodeSignals()
			b.SetBytes(int64(len(tc.source)))
			b.ReportAllocs()
			for b.Loop() {
				scanURIsAndURLs(sig, tc.source)
			}
		})
	}
}

func TestGoInfrastructureNeedsImportOrEndpoint(t *testing.T) {
	for _, source := range []string{
		"package api\n",
		"package api\nimport \"net/http\"\n",
	} {
		sig := newCodeSignals()
		analyzeGoSource(sig, "settings.go", source+`
var drivers = []string{
  "github.com/redis/go-redis/v9",
  "modernc.org/sqlite",
}
func label(s string) string {
  switch s {
  case "mysql":
    return "mysql"
  }
  return "none"
}`)
		if len(sig.databases) != 0 {
			t.Errorf("strings became driver imports: %v", sig.databases)
		}
	}

	for name, code := range map[string]string{
		"driver only":      "package api\nimport ( _ \"modernc.org/sqlite\"; cache \"github.com/redis/go-redis/v9\" )",
		"handler":          "package api\nimport (\n \"net/http\"\n cache \"github.com/redis/go-redis/v9\"\n _ \"modernc.org/sqlite\"\n)",
		"edit in progress": "package api\nimport (cache \"github.com/redis/go-redis/v9\"; _ \"modernc.org/sqlite\")\nfunc handleHTTP(){ http.Get(",
		"raw strings":      "package api\nimport _ `modernc.org/sqlite`\nimport `github.com/redis/go-redis/v9`",
	} {
		sig := newCodeSignals()
		analyzeGoSource(sig, "infra.go", code)
		if !sig.databases["sqlite"] || !sig.databases["redis"] {
			t.Errorf("%s: got %v", name, sig.databases)
		}
	}
	sig := newCodeSignals()
	analyzeGoSource(sig, "clients.go", `package api
// A retired example mysql://old.example.test/cart
/* os.LookupEnv("REDIS_URL") */
const db="postgres://db.example.test/catalog"
`)
	if len(sig.databases) != 1 || !sig.databases["postgres"] || len(sig.envVars) != 0 {
		t.Fatalf("endpoint or comment attribution: %v %v", sig.databases, sig.envVars)
	}
}

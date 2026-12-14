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

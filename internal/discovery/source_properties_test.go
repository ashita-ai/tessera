package discovery

import (
	"slices"
	"strings"
	"testing"
)

// Scanning an incomplete source buffer is normal while a developer is
// typing. A second scan of the same text must preserve the evidence.
func FuzzClientEvidence(f *testing.F) {
	f.Add("const url = '/books'; fetch(url, { method: 'POST' })")
	f.Add("api.get('/products/:sku', handler); request(token, '/products/' + id)")
	f.Add("const base = process.env.API_URL; fetch(base + '/v1/users?sort=desc')")
	f.Add("// fetch('/old')\naxios.get('/active')")
	f.Add("fetch(`/items/${item.id}`, {method: verb})")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 8192 {
			t.Skip()
		}
		scan := func() []httpCall {
			sig := newCodeSignals()
			analyzeJSHTTP(sig, "app.ts", src)
			return sig.calls
		}
		calls := scan()
		if !slices.Equal(calls, scan()) {
			t.Fatal("inconsistent call evidence")
		}
		for _, call := range calls {
			if !strings.HasPrefix(call.location, "app.ts:") || strings.ContainsAny(call.key, "?#\r\n") {
				t.Fatalf("invalid evidence: %+v", call)
			}
		}
	})
}

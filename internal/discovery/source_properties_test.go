package discovery

import (
	"reflect"
	"strings"
	"testing"
)

// Scanning an incomplete source buffer is normal while a developer is
// typing. A second scan of the same text must preserve the evidence.
func FuzzClientEvidence(f *testing.F) {
	f.Add(queryClient)
	f.Add("const url = '/books'; fetch(url, { method: 'POST' })")
	f.Add("api.get('/products/:sku', handler); request(token, '/products/' + id)")
	f.Add("const base = process.env.API_URL; fetch(base + '/v1/users?sort=desc')")
	f.Add("// fetch('/old')\naxios.get('/active')")
	f.Add("fetch('/0\r0')")
	f.Add("fetch('https://example.org/items%23draft')")
	f.Add("fetch(`/items/${item.id}`, {method: verb})")
	f.Add("async function load() { const res = await fetch('/orders/1'); const data = await res.json(); return data.total; }")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 8192 {
			t.Skip()
		}
		scan := func() *codeSignals {
			sig := newCodeSignals()
			analyzeJSHTTP(sig, "app.ts", src)
			return sig
		}
		a, b := scan(), scan()
		if !reflect.DeepEqual(a.calls, b.calls) || !reflect.DeepEqual(a.clients.reads, b.clients.reads) {
			t.Fatal("inconsistent call evidence")
		}
		for _, call := range a.calls {
			for _, read := range a.clients.reads[call.location] {
				if !jsName.MatchString(read.Field) || !strings.HasPrefix(read.Location, "app.ts:") || !strings.HasPrefix(read.Body, "app.ts:") {
					t.Fatalf("invalid read: %+v", read)
				}
			}
			if !strings.HasPrefix(call.location, "app.ts:") || strings.ContainsAny(call.key, "?#\r\n") {
				t.Fatalf("invalid evidence: %+v", call)
			}
		}
	})
}

func TestCallPathRejectsAmbiguousEvidence(t *testing.T) {
	sig := newCodeSignals()
	for _, raw := range []string{"/a\rb", "/a\x00b", "/a\x7fb", "https://example.org/a%0Db",
		"https://example.org/a%3Fb", "https://example.org/a%23b"} {
		sig.addCall("GET", raw, "", "client.ts:2")
	}
	sig.addCall("GET", "https://example.org/a?next=b#fragment", "", "client.ts:3")
	if len(sig.calls) != 1 || sig.calls[0].key != "GET /a" || sig.calls[0].location != "client.ts:3" {
		t.Fatalf("unexpected calls: %+v", sig.calls)
	}
}

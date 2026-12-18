package discovery

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResponseReadUse(t *testing.T) {
	const prefix = "async function load(){\n const r=await fetch('/items/1');\n"
	for _, tc := range []struct {
		expr, method, fallback string
		optional               bool
	}{
		{"row.title?.trim()", "trim", "", true},
		{"row?.title.toUpperCase()", "toUpperCase", "", false},
		{"row.title?.map(render)", "map", "", true},
		{"row.title ?? 'private_value'", "", "nullish", false},
		{"row.title.private_value()", "", "", false},
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "items.ts", prefix+"const row=await r.json();return "+tc.expr+";}")
		got := sig.clients.reads["items.ts:2"]
		if len(got) != 1 || got[0].Method != tc.method || got[0].Optional != tc.optional || got[0].Fallback != tc.fallback {
			t.Errorf("%s: %+v", tc.expr, got)
		}
		data, _ := json.Marshal(got)
		if strings.Contains(string(data), "private_value") {
			t.Fatal("leaked expression")
		}
	}
}

func TestDestructuredResponse(t *testing.T) {
	const prefix = "async function load(){\n const r=await fetch('/items/1');\n"
	read := func(src string) []ResponseRead {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "items.ts", prefix+src+";}")
		return sig.clients.reads["items.ts:2"]
	}
	for _, src := range []string{
		"const {title: local = 'secret',\n id}: Book = await r.json()",
		"const book=await r.json(); const {title:local='secret',\n id}=book",
	} {
		got := read(src)
		if len(got) != 2 || got[0].Field != "title" || got[0].Fallback != "undefined" || !got[0].Destructured || got[1].Field != "id" || got[1].Location != "items.ts:4" {
			t.Errorf("%s: %+v", src, got)
		}
	}
	for _, src := range []string{
		"const {[key]:local}=await r.json()", "const {title}=await r.json().then(remap)", "const {title}=await other.json()",
		"const {title}=await r.json()\n .then(remap)", "const {name:{title}}=await r.json()", "const {title}=await r.json() || local",
		"const book=await r.json();const {title}=book.author", "const book=await r.json();mutate(book);const {title}=book",
	} {
		if got := read(src); len(got) > 0 {
			t.Errorf("unreliable %s: %+v", src, got)
		}
	}
	const page = `import {store} from "../client"
async function load(){
 const {title:label,id} = await store.one("42");
}`
	got := clientReads(jsClientFixture, page)["shop/src/client.ts:7"]
	if len(got) != 2 || got[0].Field != "title" || got[0].ClientCall != "shop/src/views/Book.tsx:3" || got[1].Field != "id" {
		t.Errorf("imported: %+v", got)
	}
	if reads := clientReads(jsClientFixture, strings.Replace(page, ";\n}", ".then(transform);\n}", 1)); len(reads) != 0 {
		t.Fatalf("transformed: %+v", reads)
	}
}

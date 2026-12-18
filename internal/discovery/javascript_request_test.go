package discovery

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestJSRequestLiteral(t *testing.T) {
	for _, tc := range []struct {
		body   string
		listed bool
	}{
		{`{sku, other: "private-value"}`, true},
		{`{'sku': undefined}`, true},
		{`{other: {sku: "private-value"}}`, false},
		{`{}`, false},
		{`{private: fn(a,b), "sku":null,}`, true},
	} {
		var index jsClientIndex
		obj, _ := jsTokens(tc.body)
		index.jsRequest("file:1", "axios_data", obj)
		key := index.bodies["file:1"].Lookup("sku")
		if key == nil || key.Listed != tc.listed || key.Source != "axios_data" || key.ObjectLine != 1 {
			t.Errorf("body %s: %+v", tc.body, key)
		}
		raw, _ := json.Marshal(index.bodies)
		if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "sku") {
			t.Fatal("leaked keys")
		}
	}
	for _, body := range []string{
		`data`, `{sku, ...part}`, `{[other]: sku}`, `{sku:1,sku:2}`, `{get sku() {return 1}}`, `{toJSON}`,
		`{__proto__: input}`, `{a} || {b}`, `{"sk\u0075":true}`, `{a:1} as any`, `{"other-key":1,...data}`,
	} {
		var index jsClientIndex
		obj, _ := jsTokens(body)
		index.jsRequest("file:1", "axios_data", obj)
		if len(index.bodies) > 0 {
			t.Errorf("%s should be unknown", body)
		}
	}
}

func TestJSRequestLiteralFetch(t *testing.T) {
	for _, opts := range []string{
		`{...options,method:'POST',body:JSON.stringify({sku})}`,
		`{body:JSON.stringify({sku}, replacer)}`,
		`{body:JSON.stringify({sku}) || other}`,
		`{body:JSON.stringify({sku}),body:other}`,
		`{body:JSON.stringify({sku}), ...opts}`,
		`{body:JSON.stringify(data)}`,
		`{body:other.stringify({sku})}`,
		`{body:'JSON.stringify({sku})'}`,
	} {
		var index jsClientIndex
		obj, _ := jsTokens(opts)
		index.jsRequest("file:1", "fetch_stringify", obj)
		if len(index.bodies) > 0 {
			t.Errorf("%s should be unknown", opts)
		}
	}
	for _, file := range []string{`const JSON = other`, `function f(JSON) {}`, `JSON.stringify = f`, `import JSON from "custom"`} {
		tokens, _ := jsTokens(file)
		if jsGlobalJSON(tokens) {
			t.Errorf("%s shouldn't assume global JSON", file)
		}
	}
}

func TestJSRequestOptions(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSSource(sig, "app.ts", `requestEnvelope<Item>("/items", {method:"POST",body:JSON.stringify({title})})
authenticatedRequest(key, "/users", {method:"PUT",body:JSON.stringify({})}, "other")
requestOther("/books", config, {method:"POST",body:JSON.stringify({title})})
requestOther("/books", {method:"POST",body:JSON.stringify({...values})})
other.fetch("/books",{method:"POST",body:JSON.stringify({title})})
fetch("/books",{method:"POST",body:JSON.stringify({title})})`)
	got := sig.clients.bodies
	if len(got) != 3 {
		t.Fatalf("bodies %v", got)
	}
	for loc, source := range map[string]string{"app.ts:1": "wrapper_options", "app.ts:2": "wrapper_options", "app.ts:6": "fetch_stringify"} {
		item := got[loc].Lookup("title")
		if item == nil || item.Source != source || item.Listed != (loc != "app.ts:2") {
			t.Errorf("%s %+v", loc, item)
		}
	}
}

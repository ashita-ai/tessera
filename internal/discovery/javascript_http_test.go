package discovery

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestJSXPlaceholderURLs(t *testing.T) {
	const source = `<input placeholder="https://sample.example/path" />
	<Text.Field placeholder='http://demo-service/path' />
	<Input placeholder={hasExample() ? "https://example.org" : "none"} />
	<textarea
	  placeholder =
	    "https://example.org/help"
	/>
	<input placeholder={
	  "https://docs.example/"
	}/>
	<input type="url" onChange={(e) => setValue(e.target.value)}
	  placeholder={saved?.active ? "Leave blank" : "https://hooks.slack.com/services/example"} />
	<Editor placeholder={
	  kind === "connection"
	    ? "postgres://data.example/db"
	    : "https://api.example.test/v2"
	} />
	fetch('https://live.example/orders')`
	sig := newCodeSignals()
	analyzeJSSource(sig, "form.tsx", source)
	if len(sig.externalAPIs) != 0 || len(sig.databases) != 0 || !slices.Equal(sortedKeys(sig.calledHosts), []string{"live.example"}) {
		t.Fatalf("placeholder dependency: external=%v db=%v hosts=%v", sig.externalAPIs, sig.databases, sig.calledHosts)
	}
	if len(sig.calls) != 1 || sig.calls[0].host != "live.example" || sig.calls[0].location != "form.tsx:18" {
		t.Fatalf("lost request or changed line numbers: %+v", sig.calls)
	}
}

func TestJSXPlaceholderPreservesRealDestinations(t *testing.T) {
	for _, source := range []string{
		`const placeholder = "https://live.example/api";`,
		`<input placeholder="example" />; const placeholder="https://live.example"`,
		`<Input data-placeholder="https://live.example"/>`,
		`<Input placeholder="https://sample.example" endpoint="https://live.example"/>`,
		`<Input placeholder={fetch("https://live.example")}/>`,
		`<Input placeholder={ok ? fetch("https://live.example") : "retry"}/>`,
		`<Input placeholder={fetch(ok ? "https://live.example" : fallback)}/>`,
		`<Input placeholder={url === "https://live.example" ? "valid" : "invalid"}/>`,
		`<Input onChange={() => {const placeholder = "https://live.example"}}/>`,
	} {
		sig := newCodeSignals()
		analyzeJSSource(sig, "form.jsx", source)
		if sig.calledHosts["live.example"] == "" {
			t.Errorf("masked a real destination in %s", source)
		}
	}
}

func TestJSScopedRequests(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   []string
	}{
		{
			name: "nested scope and query",
			source: "const path = `/v2/stores/${encodeURIComponent(id)}`;\n" +
				"async function poll() { try { requestWithTimeout(fetcher, `${path}?offset=${offset}`, signal); } finally {} }",
			want: []string{"GET /v2/stores/{}"},
		},
		{
			name: "sibling blocks",
			source: `function a(){const url="/v3/documents"; fetch(url)}
			function b(){fetch(url)}
			function c(){const url:string="/v3/photos"; fetch(url,{method:"post"})}`,
			want: []string{"GET /v3/documents", "POST /v3/photos"},
		},
		{
			name: "function parameters shadow outer declarations",
			source: `const path = "/wrong";
			function send(path: string){ fetch(path); }
			const read = <T>(path: string) => requestWithTimeout<T[]>(fetcher,path,signal);
			read<Record<string, string>>("/v2/stores");
			const erase = (path: string) => fetch(path,{method:"DELETE"});
			erase("/v2/details");`,
			want: []string{"GET /v2/stores", "DELETE /v2/details"},
		},
		{
			name: "no mutation or partial path guessing",
			source: `let url="/wrong"; url=getURL(); fetch(url);
			const path="/v3/files/" + getID(); fetch(path);
			const method=getMethod(); fetch("/wrong",{method});
			fetch("/wrong",{method:getMethod()});
			fetch("/wrong",opts);
			fetch("/wrong",{method:"POST", ...opts});
			const call = (url) => fetch(url,opts);
			call("/wrong");
			fetch(dynamicURL || "/wrong");
			axios.post(dynamicURL,"/not-a-url");`,
		},
		{
			name: "preserve explicit destinations",
			source: "const remote = 'https://exports.example.org'; fetch(`${remote}/v2/a`);\n" +
				"const config = import.meta.env.REMOTE_URL; fetch(`${config}/v2/b`);\n" +
				"const base = process.env.REMOTE_URL; fetch(base + '/v2/c');",
			want: []string{"GET /v2/a to exports.example.org", "GET /v2/b from REMOTE_URL", "GET /v2/c from REMOTE_URL"},
		},
		{
			name: "bounded path builder",
			source: "const types = {book:'books', record:'records'} as const;\n" +
				"function path(x: Item): string { return `/${types[x.kind]}/${x.id}/notes`; }\n" +
				"function save(item: Item){ request(token,path(item),{method:'PUT'}); }\n" +
				"const fixed = {kind:'book',id:1};request(token,path(fixed));",
			want: []string{"PUT /books/{}/notes", "PUT /records/{}/notes"},
		},
		{
			name: "unknown or mutable selector",
			source: "const types = {book:'books', record:'records'};\n" +
				"function path(x: Item): string { return `/${types[x.kind]}/${x.id}/notes`; }\n" +
				"function save(item: Item){ request(token,path(item),{method:'PUT'}); }",
		},
		{
			name: "path helper with request callback",
			source: "function path(id:string){return `/v2/items/${id}/notes`;}\n" +
				"requestWithTimeout((p,init) => request(p, {...init, method:'PATCH'}), path(id), signal);",
			want: []string{"PATCH /v2/items/{}/notes"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := newCodeSignals()
			analyzeJSHTTP(sig, "client.ts", tc.source)
			var got []string
			for _, c := range sig.calls {
				key := c.key
				if c.host != "" {
					key += " to " + c.host
				}
				if c.env != "" {
					key += " from " + c.env
				}
				got = append(got, key)
				if !strings.HasPrefix(c.location, "client.ts:") {
					t.Errorf("unexpected location %q", c.location)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestJSQueryVariant(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", "const target = force\n"+
		"  ? `/v2/books/${book.id}?force=true`\n"+
		"  : `/v2/books/${book.id}`;\n"+
		"const result = await api.delete<DeleteResult>(target);\n"+
		"const list: string = newest ? '/v2/books?sort=desc' : '/v2/books?sort=asc'\n"+
		"fetch(list)")
	want := []httpCall{
		{key: "DELETE /v2/books/{}", location: "client.ts:4"},
		{key: "GET /v2/books", location: "client.ts:6"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("expected the common paths at the call sites, got %+v", sig.calls)
	}
}

func TestJSQueryVariantRejectsAmbiguousPaths(t *testing.T) {
	for _, src := range []string{
		`const path = flag ? "/books?d=1" : "/orders"; fetch(path)`,
		`const path = flag ? "/books?d=1" : external; fetch(path)`,
		`const path = flag ? "/books?d=1" : "https://other.example/books"; fetch(path)`,
		`const path = flag ? "//other.example/books?d=1" : "//other.example/books"; fetch(path)`,
		`const path = flag ? "/books?d=1" : "/books" + id; fetch(path)`,
		"const path = flag ? '/books?d=1' : '/books'\n  .replace('books', 'orders'); fetch(path)",
		`const path = flag ? "/books?d=1" : "/books"; fetch(path + "/other")`,
		"const path = flag ? '/books?d=1' : '/books'; fetch(`${path}/other`)",
		`const path = flag ? "/books?d=1" : "/books"; function read(path) { fetch(path) }`,
		`let path = flag ? "/books?d=1" : "/books"; path = dynamic(); fetch(path)`,
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "client.ts", src)
		if len(sig.calls) != 0 {
			t.Errorf("%s: unexpected calls %+v", src, sig.calls)
		}
	}
}

func TestJSAxiosInstance(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", `import transport from 'axios'
const api = transport.create({
  timeout: 10000,
  responseType: 'json'
})
const read = () => api.get<Item>('/items', { params })
api.post('/items', { baseURL: data }, { headers: { 'X-Trace': id } })
const client = transport.create()
client.delete('/items/42')
client.defaults.headers.common = headers
`)
	if len(sig.routes) != 0 || len(sig.calls) != 3 || sig.calls[0].key != "GET /items" ||
		sig.calls[0].location != "client.ts:6" || sig.calls[1].key != "POST /items" || sig.calls[2].key != "DELETE /items/42" {
		t.Fatalf("routes %v, calls %+v", sig.routes, sig.calls)
	}
}

func TestJSAxiosInstanceNeedsKnownOriginAndBinding(t *testing.T) {
	const imported = "import axios from 'axios'\n"
	const client = imported + "const http = axios.create()\n"
	for _, source := range []string{
		`import axios from './other'; const http = axios.create(); http.get('/bad')`,
		imported + `function build(axios) { const http = axios.create(); http.get('/bad') }`,
		imported + `const http = axios.create().other; http.get('/bad')`,
		imported + `let http = axios.create(); http.get('/bad')`,
		imported + `const http = axios.create(options); http.get('/bad')`,
		imported + `const http = axios.create({ ...options }); http.get('/bad')`,
		imported + `const http = axios.create({ [field]: url }); http.get('/bad')`,
		imported + `const api = axios.create({ baseURL: getBaseURL() }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: process.env.API_URL || 'http://fallback' }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: 'relative/path' }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: '//evil.example/v1' }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: 'https://user:pass@orders.internal/v1' }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: '/v2?debug=1' }); api.get('/bad')`,
		imported + `const api = axios.create({ baseURL: '/v2#frag' }); api.get('/bad')`,
		imported + "const api = axios.create({ baseURL: `/v2/${ver}` }); api.get('/bad')",
		imported + `const api = axios.create({ baseURL: '/v2' }); api.get('//other.example/bad')`,
		imported + "const api = axios.create({ baseURL: '/v2' }); api.get(`${otherBase}/bad`)",
		imported + `const api = axios.create({ baseURL: '/v2' }); api.get('/bad', { baseURL: '/v3' })`,
		imported + `axios.defaults.baseURL = url; const http = axios.create(); http.get('/bad')`,
		client + `const read = () => http.get('/bad'); http.defaults.baseURL = url`,
		client + `http.defaults['baseURL'] = url; http.get('/bad')`,
		client + `http.get('/bad', options)`,
		client + `http.put('/bad', data, { baseURL: url })`,
		client + `http.get('/bad', { ...options })`,
		client + `other.http.get('/bad')`,
		client + `function local(http) { http.get('/bad') }`,
		client + `const read = http => http.get('/bad')`,
		client + `{ const http = new Map(); http.get('/bad') }`,
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "client.ts", source)
		if len(sig.routes) != 0 || len(sig.calls) != 0 {
			t.Errorf("%s: unexpected routes %v, calls %+v", source, sig.routes, sig.calls)
		}
	}
}

func TestAwaitedAPIClientMethods(t *testing.T) {
	for _, tc := range []struct{ src, key string }{
		{"const r = await api.backend.get<{items: Array<Item>}>(`/books/${id}?q=abc`)", "GET /books/{}"},
		{"await api.delete('/items', { id, method: 'POST' })", "DELETE /items"},
		{"await api.shop.post('/books', payload)", "POST /books"},
		{"await cache.get('/ignored')", ""},
		{"await state.api.get('/ignored')", ""},
		{"await api.get(dynamic, '/not-a-path')", ""},
		{"// await api.get('/gone')", ""},
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "client.ts", tc.src)
		if len(sig.routes) != 0 || (tc.key == "" && len(sig.calls) != 0) ||
			(tc.key != "" && (len(sig.calls) != 1 || sig.calls[0].key != tc.key)) {
			t.Errorf("%s: routes %v calls %+v, want %q", tc.src, sig.routes, sig.calls, tc.key)
		}
	}
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "routes.ts", "api.delete('/books', handler)")
	if !sig.routes["DELETE /books"] || len(sig.calls) != 0 {
		t.Fatalf("lost registration %+v", sig)
	}
}

func TestRouteActionSuffix(t *testing.T) {
	for path, want := range map[string]string{
		"/books/:id":          "/books/{id}",
		"/books:publish":      "/books:publish",
		"/books/{id}:publish": "/books/{id}:publish",
		"/books/<int:id>":     "/books/{id}",
	} {
		if got := normalizeRoutePath(path); got != want {
			t.Errorf("normalizeRoutePath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestJSRegexLiteralLexing(t *testing.T) {
	const src = `/^start/.test(input);
const quote = /don't "break" ` + "`" + `strings/gi;
const commentLike = /[//][/*]/g;
const braceLike = /{\}\[\]]/gms;
const escaped = /https?:\/\/[a-z]+\/v1\/items/i;
function check(x: string, a: number, b: number, c: number) {
  const ratio = a / b / c;
  const inc = a++ / b + c / b;
  const prop = obj.return / b + c / b;
  if (x) return /'/*{/.test(x);
  const url = "/v2/books";
  fetch(url);
}
const ui = () => <div>hi</div><button onClick={() => fetch("/v2/orders")} />;
// /' unclosed comment regex should remain a comment
/* /{/ block comment should remain a comment */
fetch("/v2/catalog");`
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "app.tsx", src)
	var got []string
	for _, c := range sig.calls {
		got = append(got, c.key)
	}
	want := []string{"GET /v2/books", "GET /v2/orders", "GET /v2/catalog"}
	if !slices.Equal(got, want) {
		t.Fatalf("regex lexing corrupted calls: got %v, want %v", got, want)
	}
	// Ensure a regex literal is never mistaken for a URL string literal.
	sig2 := newCodeSignals()
	analyzeJSHTTP(sig2, "re.ts", `const r = /books/; fetch(/books/); fetch(r);`)
	if len(sig2.calls) != 0 {
		t.Fatalf("regex literal treated as URL: %+v", sig2.calls)
	}
}

func TestJSFastPathCommentMasking(t *testing.T) {
	// Files without HTTP keywords still mask comments before regex scans.
	sig := newCodeSignals()
	analyzeJSSource(sig, "app/api/orders/route.ts", `// export async function DELETE() {}
/* export const POST = () => {} */
// import pg from "pg"
/* const r = require("redis") */
// proxy: { target: backend }
export async function GET() {
  return { ok: true };
}`)
	if !slices.Equal(sortedKeys(sig.routes), []string{"GET /api/orders"}) {
		t.Fatalf("commented Next.js handler leaked: %v", sig.routes)
	}
	if len(sig.databases) != 0 {
		t.Fatalf("commented DB import leaked: %v", sig.databases)
	}
	if sig.callsLocalAPI {
		t.Fatal("commented proxy config leaked callsLocalAPI")
	}

	// Positive control: uncommented signals still match without HTTP keywords.
	pos := newCodeSignals()
	analyzeJSSource(pos, "app/api/orders/route.ts", `import pg from "pg"
const cfg = { proxy: { target: backend } }
export async function POST() { return { ok: true }; }`)
	if !pos.routes["POST /api/orders"] || !pos.databases["postgres"] || !pos.callsLocalAPI {
		t.Fatalf("lost real signals on fast-path file: routes=%v db=%v local=%v", pos.routes, pos.databases, pos.callsLocalAPI)
	}
}

func TestJSArgumentsArrowGenericsAndNoRestTruncation(t *testing.T) {
	const src = `const read = <T>(path: string) => request<() => T>(path);
read("/v1/wrapped");
request<() => Book>("/v1/arrow");
await api.get<(id: string) => Record<string, Book>>("/v1/nested-arrow");`
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", src)
	var got []string
	for _, c := range sig.calls {
		got = append(got, c.key)
	}
	want := []string{"GET /v1/wrapped", "GET /v1/arrow", "GET /v1/nested-arrow"}
	if !slices.Equal(got, want) {
		t.Fatalf("arrow generics failed: got %v, want %v", got, want)
	}

	// Verify jsArguments preserves trailing rest tokens beyond 512 total tokens.
	var sb strings.Builder
	sb.WriteString(`("/v1/items", { headers: {`)
	for i := range 80 {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("h: 'v'")
	}
	sb.WriteString("} }); ")
	for range 300 {
		sb.WriteString("x = 1; ")
	}
	sb.WriteString("const tail = 'end';")
	toks, _ := jsTokens(sb.String())
	args, rest := jsArguments(toks)
	if len(args) == 0 || len(rest) < 600 {
		t.Fatalf("jsArguments truncated rest: len(args)=%d len(rest)=%d total=%d", len(args), len(rest), len(toks))
	}
}

func TestJSAxiosBaseURLPropagation(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", `import axios, { AxiosInstance } from 'axios'
const v2: AxiosInstance = axios.create({ baseURL: '/api/v2', timeout: 5000 })
v2.get('/orders')
v2.get('orders/123')
v2.post('', payload)
v2.get('https://billing.internal/v1/charges')

const orders = axios.create({ baseURL: 'https://orders.internal/v1/' })
orders.delete('items/42')

const envApi = axios.create({ baseURL: process.env.CATALOG_API_URL })
envApi.get('/books')
envApi.patch('books/9', body)

const envPrefixed = axios.create({ baseURL: import.meta.env.VITE_API_URL + '/v3' })
envPrefixed.put('/profiles/1', body)

const baseURL = '/shorthand'
const shortApi = axios.create({ baseURL })
shortApi.get('health')
`)
	want := []httpCall{
		{key: "GET /api/v2/orders", location: "client.ts:3"},
		{key: "GET /api/v2/orders/123", location: "client.ts:4"},
		{key: "POST /api/v2", location: "client.ts:5"},
		{key: "GET /v1/charges", host: "billing.internal", location: "client.ts:6"},
		{key: "DELETE /v1/items/42", host: "orders.internal", location: "client.ts:9"},
		{key: "GET /books", env: "CATALOG_API_URL", location: "client.ts:12"},
		{key: "PATCH /books/9", env: "CATALOG_API_URL", location: "client.ts:13"},
		{key: "PUT /v3/profiles/1", env: "VITE_API_URL", location: "client.ts:16"},
		{key: "GET /shorthand/health", location: "client.ts:20"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("got calls %+v, want %+v", sig.calls, want)
	}
	for _, c := range sig.calls {
		if len(sig.clients.reads[c.location]) > 0 {
			t.Errorf("custom axios instance must never infer ResponseRead: %+v", c)
		}
	}

	// CommonJS require('axios') + template literal env baseURL + ensure no ResponseRead on custom instance.
	cjs := newCodeSignals()
	analyzeJSHTTP(cjs, "cjs.js", "const axios = require('axios')\n"+
		"const api = axios.create({ baseURL: `${process.env.ORDERS_URL}/v2` })\n"+
		"async function load() {\n"+
		"  const { data } = await api.get('orders/7')\n"+
		"  return data.total\n"+
		"}\n")
	wantCJS := []httpCall{{key: "GET /v2/orders/7", env: "ORDERS_URL", location: "cjs.js:4"}}
	if !slices.Equal(cjs.calls, wantCJS) {
		t.Fatalf("cjs calls %+v, want %+v", cjs.calls, wantCJS)
	}
	if len(cjs.clients.reads) > 0 {
		t.Fatalf("custom axios instance inferred ResponseRead: %+v", cjs.clients.reads)
	}
}

func TestJSRegexLinearTimeAdversarial(t *testing.T) {
	// Single-line adversarial inputs that previously triggered O(n^2) scanning.
	for _, pattern := range []string{
		strings.Repeat("(/[ ", 12000),
		strings.Repeat("(/[ ][ ", 8000),
		strings.Repeat("(/\\ ", 12000),
	} {
		tokens, masked := jsTokens(pattern)
		if len(tokens) == 0 || len(masked) != len(pattern) {
			t.Fatalf("unexpected lex output: tokens=%d len=%d", len(tokens), len(masked))
		}
	}
	// A failed regex probe with unclosed `[` must not suppress a valid regex later on the same line.
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "mixed.ts", `const x = (/[ /ok/; fetch("/v1/after");`)
	if len(sig.calls) != 1 || sig.calls[0].key != "GET /v1/after" {
		t.Fatalf("valid regex after failed probe corrupted call: %+v", sig.calls)
	}
}

func TestJSNewURLAndDestructuredEnv(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", `const { SHIPPING_ADDR = '', CATALOG_ADDR: catalogBase = 'http://catalog' } = process.env;
const { API_URL } = process.env;
const baseURL = 'https://orders.internal/v1';

async function run(id: string, unknownBase: string) {
  await fetch(new URL('/items/' + id, baseURL), { method: 'DELETE' });
  await fetch(new URL('/items/' + id, unknownBase), { method: 'PATCH' });
  const url = new URL('/auth/cli', baseURL);
  url.searchParams.set('code', id);
  await fetch(url);
  await fetch(url.toString(), { method: 'POST' });
  await fetch(`+"`${SHIPPING_ADDR}/get-quote`"+`, { method: 'POST' });
  await fetch(new URL('/books', catalogBase));
  await fetch(API_URL + '/accounts');
  // Negative controls:
  await fetch(new URL(id, baseURL));
  await fetch(new URL('relative/path', unknownBase));
}
`)
	want := []httpCall{
		{key: "DELETE /items/{}", host: "orders.internal", location: "client.ts:6"},
		{key: "PATCH /items/{}", location: "client.ts:7"},
		{key: "GET /auth/cli", host: "orders.internal", location: "client.ts:10"},
		{key: "POST /auth/cli", host: "orders.internal", location: "client.ts:11"},
		{key: "POST /get-quote", env: "SHIPPING_ADDR", location: "client.ts:12"},
		{key: "GET /books", env: "CATALOG_ADDR", location: "client.ts:13"},
		{key: "GET /accounts", env: "API_URL", location: "client.ts:14"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("got calls:\n%+v\nwant:\n%+v", sig.calls, want)
	}

	// Negative: destructuring process.env.NESTED must not bind env.
	neg := newCodeSignals()
	analyzeJSHTTP(neg, "neg.ts", `const { NESTED } = process.env.SUB; fetch(`+"`${NESTED}/items`"+`);`)
	if len(neg.calls) != 1 || neg.calls[0].env != "" {
		t.Fatalf("process.env.SUB destructuring leaked env: %+v", neg.calls)
	}

	// Let/const new URL local variable indirection, including multiline, searchParams, and negative mutation controls.
	ind := newCodeSignals()
	analyzeJSHTTP(ind, "ind.ts", `const base = 'https://ledger.internal';
async function run(id: string) {
  let u = new URL('/v1/entries/' + id, base);
  u.searchParams.set('expand', 'lines');
  await fetch(u, { method: 'GET' });

  const u2 = new globalThis.URL(
    '/v1/entries',
    process.env.LEDGER_URL,
  );
  await fetch(u2, { method: 'POST' });

  // Negative controls: reassigned let or pathname-mutated URL must not emit stale path.
  let mutated = new URL('/v1/wrong', base);
  mutated = new URL(id, base);
  await fetch(mutated);

  const altered = new URL('/v1/stale', base);
  altered.pathname = id;
  await fetch(altered);
}
`)
	wantInd := []httpCall{
		{key: "GET /v1/entries/{}", host: "ledger.internal", location: "ind.ts:5"},
		{key: "POST /v1/entries", env: "LEDGER_URL", location: "ind.ts:11"},
	}
	if !slices.Equal(ind.calls, wantInd) {
		t.Fatalf("new URL indirection calls:\n%+v\nwant:\n%+v", ind.calls, wantInd)
	}
}

func TestJSObjectConfigOpenAPICallsAndGeneratedSDKHygiene(t *testing.T) {
	// 1. Handwritten code calling object-config OpenAPI clients emits calls.
	hand := newCodeSignals()
	analyzeJSHTTP(hand, "src/api.ts", `import createClient from 'openapi-fetch';
import { createClient as makeHeyClient } from '@hey-api/client-fetch';

const api = createClient({ baseUrl: 'https://catalog.internal' });
const sdk = makeHeyClient({ baseUrl: process.env.ORDERS_API_URL });

export function callAll(options: any, dynamicVerb: string, dynamicUrl: string) {
  (options?.client ?? client).get<ItemResp, ItemErr>({ url: '/api/v1/items/{id}', ...options });
  __request(OpenAPI, { method: 'GET', url: '/api/v2/dags' });
  api.POST('/v1/orders', { body: {} });
  sdk.delete<void>({ url: '/v1/orders/{id}' });
  // Negative controls:
  __request(OpenAPI, { method: dynamicVerb, url: '/api/v2/dags' });
  __request(OpenAPI, { ...options, method: 'GET', url: '/api/v2/dags' });
  (options?.client ?? client).get<ItemResp>({ url: dynamicUrl });
}
`)
	wantHand := []httpCall{
		{key: "GET /api/v1/items/{id}", location: "src/api.ts:8"},
		{key: "GET /api/v2/dags", location: "src/api.ts:9"},
		{key: "POST /v1/orders", host: "catalog.internal", location: "src/api.ts:10"},
		{key: "DELETE /v1/orders/{id}", env: "ORDERS_API_URL", location: "src/api.ts:11"},
	}
	if !slices.Equal(hand.calls, wantHand) || len(hand.sdkOperations) != 0 {
		t.Fatalf("handwritten calls=%+v sdkOps=%v, want=%+v", hand.calls, hand.sdkOperations, wantHand)
	}

	// 2. Generated SDK files record sdkOperations ONLY and emit zero operation-specific calls.
	gen := newCodeSignals()
	analyzeJSHTTP(gen, "src/client/sdk.gen.ts", `// This file is auto-generated by @hey-api/openapi-ts
export const getItem = (options?: any) =>
  (options?.client ?? client).get<GetItemResp, GetItemErr>({
    url: '/api/v1/items/{id}',
    ...options
  });
export const listDags = () =>
  __request(OpenAPI, {
    method: 'GET',
    url: '/api/v2/dags',
  });
`)
	if len(gen.calls) != 0 {
		t.Fatalf("generated SDK must never emit direct calls: %+v", gen.calls)
	}
	wantOps := []string{"GET /api/v1/items/{id}", "GET /api/v2/dags"}
	if got := sortedKeys(gen.sdkOperations); !slices.Equal(got, wantOps) {
		t.Fatalf("generated SDK ops=%v, want=%v", got, wantOps)
	}

	// 3. String literal mentioning generator inside handwritten code must NOT suppress calls.
	lit := newCodeSignals()
	analyzeJSHTTP(lit, "src/manual.ts", `const note = 'auto-generated by @hey-api/openapi-ts';
__request(OpenAPI, { method: 'POST', url: '/api/v1/jobs' });
`)
	if len(lit.calls) != 1 || lit.calls[0].key != "POST /api/v1/jobs" || len(lit.sdkOperations) != 0 {
		t.Fatalf("string literal falsely triggered generated SDK mode: calls=%+v sdk=%v", lit.calls, lit.sdkOperations)
	}

	// 4. End-to-end: a generated TS SDK matching a server adds no operation-specific code:http calls on its own.
	const spec = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
servers: [{url: https://catalog.example.org}]
paths:
  /api/v1/items/{id}:
    get: {}
  /api/v1/items:
    post: {}
`
	tree := fstest.MapFS{
		"services/catalog/openapi.yaml": {Data: []byte(spec)},
		"services/catalog/routes.ts": {Data: []byte(`router.get('/api/v1/items/:id', getItem);
router.post('/api/v1/items', createItem);`)},
		"services/web/openapi.yaml": {Data: []byte(spec)},
		"services/web/src/sdk.gen.ts": {Data: []byte(`// This file is auto-generated by @hey-api/openapi-ts
export const getItem = (options?: any) =>
  (options?.client ?? client).get<ItemResp, ItemErr>({ url: '/api/v1/items/{id}', ...options });
export const createItem = (options?: any) =>
  (options?.client ?? client).post<ItemResp, ItemErr>({ url: '/api/v1/items', ...options });
`)},
	}
	res, err := AutoDetectFS(t.TempDir(), tree, AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Dependencies {
		if d.Source == "code:http" {
			t.Fatalf("generated TS SDK fabricated operation-specific code:http edge: %+v", res.Dependencies)
		}
	}
	if len(res.ClientSnapshots) != 1 || res.ClientSnapshots[0].Consumer != "web" || res.ClientSnapshots[0].Producer != "catalog" {
		t.Fatalf("expected generated TS SDK to classify client snapshot, got snapshots=%+v deps=%+v", res.ClientSnapshots, res.Dependencies)
	}
}

func TestExternalGoogleOAuthDetection(t *testing.T) {
	pos := newCodeSignals()
	analyzeJSSource(pos, "auth.ts", `fetch('https://oauth2.googleapis.com/token', { method: 'POST' });`)
	if !pos.externalAPIs["google"] {
		t.Fatalf("expected google external API for oauth2.googleapis.com, got %v", pos.externalAPIs)
	}

	pos2 := newCodeSignals()
	analyzeJSSource(pos2, "login.ts", `const loginUrl = 'https://accounts.google.com/o/oauth2/v2/auth';`)
	if !pos2.externalAPIs["google"] {
		t.Fatalf("expected google external API for accounts.google.com, got %v", pos2.externalAPIs)
	}

	neg := newCodeSignals()
	analyzeJSSource(neg, "form.tsx", `// https://oauth2.googleapis.com/token
<input placeholder="https://accounts.google.com/o/oauth2/v2/auth" />`)
	if neg.externalAPIs["google"] {
		t.Fatalf("comment/placeholder leaked google external API: %v", neg.externalAPIs)
	}
}
func TestJSConditionalURLSuffix(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "client.ts", "fetch(`/books/${id}/archive` + (short ? '?fields=id' : ''), {method:'POST'})\n"+
		"fetch('/cart/' + id + (edit ? '' : '#shipping'))\n"+
		"fetch('/books' + (newest ? `?date=${date}` : '?date=0'))")
	want := []httpCall{
		{key: "POST /books/{}/archive", location: "client.ts:1"},
		{key: "GET /cart/{}", location: "client.ts:2"},
		{key: "GET /books", location: "client.ts:3"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("got %+v, want %+v", sig.calls, want)
	}
}

func TestJSConditionalURLSuffixRejectsAmbiguousPath(t *testing.T) {
	for _, src := range []string{
		`fetch('/cart/' + (flag ? 'items' : 'sales'))`,
		`fetch('/cart/' + (flag ? '?sort=price' : 'items'))`,
		`fetch('/cart/' + (flag ? '#top' : dynamic))`,
		`fetch('/cart/' + (flag ? '' : '?view') + '/more')`,
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "client.ts", src)
		if len(sig.calls) != 0 {
			t.Errorf("%s: unexpected calls %+v", src, sig.calls)
		}
	}
}

func TestJSURLLineOnlyForDirectArgument(t *testing.T) {
	sig := newCodeSignals()
	analyzeJSSource(sig, "form.ts", `
fetch("https://orders.example/a")
fetch(
  "https://orders.example/b?opaque=true"
)
const url = "https://orders.example/c"
fetch(
 url
)
fetch(
  "https://orders.example/d" +
  "?part=abc"
)
`)
	if len(sig.calls) != 4 || len(sig.clients.urlLines) != 1 || sig.clients.urlLines["form.ts:3"] != 4 {
		t.Fatalf("calls %+v URL coordinates %+v", sig.calls, sig.clients.urlLines)
	}
}

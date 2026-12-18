package discovery

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestRouteCandidateSelectors(t *testing.T) {
	const header = "package app\nimport \"testing\"\n"
	for _, tc := range []struct {
		body    string
		suggest bool
	}{
		{`func TestWorks(t *testing.T) { request("GET /books") }`, true},
		{`func TestWorks(*testing.T) { request("GET /books") }`, true},
		{`func TestWorks(t *testing.T) { request("GET /books") `, false},
		{`func TestWorks(t *other.T) { request("GET /books") }`, false},
		{`func Testhelper(t *testing.T) { request("GET /books") }`, false},
		{`func (x T) TestSuite(t *testing.T) { request("GET /books") }`, false},
		{`func helper(t *testing.T) { request("GET /books") }`, false},
		{`func TestMain(m *testing.M) { request("GET /books") }`, false},
	} {
		tree := fstest.MapFS{"app_test.go": &fstest.MapFile{Data: []byte(header + tc.body)}}
		hits := map[string][]TestCandidate{"GET /books": nil}
		if _, ok := MatchRouteTests(tree, "app_test.go", 16, hits); ok {
			t.Fatalf("exceeded budget for %s", tc.body)
		}
		_, ok := MatchRouteTests(tree, "app_test.go", RouteTestBytes, hits)
		list := hits["GET /books"]
		if !ok || len(list) != 1 || list[0].Line != 3 || (len(list[0].Args) > 0) != tc.suggest {
			t.Fatalf("case %s: %+v", tc.body, list)
		}
	}
}

func TestRouteCandidateLimits(t *testing.T) {
	tree := fstest.MapFS{}
	hits := map[string][]TestCandidate{"POST /books": nil}
	for _, name := range []string{"a.test.ts", "b.test.ts", "c.test.ts", "d.test.ts", "z.test.ts"} {
		tree[name] = &fstest.MapFile{Data: []byte(strings.Repeat("client.post('/books')\n", 3))}
		MatchRouteTests(tree, name, RouteTestBytes, hits)
	}
	if len(hits["POST /books"]) != 3 || hits["POST /books"][2].File != "c.test.ts" {
		t.Fatal(hits)
	}
}

func TestCandidateBasis(t *testing.T) {
	for _, tc := range []struct {
		body, basis string
		line        int
	}{
		{"describe('GET /books', ()=>{})", "suite_title", 1},
		{"test.only('GET /books', ()=>{})", "test_title", 1},
		{"describe.skip('GET /books', ()=>{})", "suite_title", 1},
		{"const fixture='GET /books'", "route_literal", 1},
		{"client.request('GET','/books')", "method_and_path", 1},
		{"describe('GET /books', ()=>{\n client.get('/books')\n client.get('/books')\n})", "method_call", 2},
		{"describe('GET /books', ()=>{\n client.get('/books' + suffix)\n})", "suite_title", 1},
		{"const fake = prefix + 'GET /books'", "", 0},
		{"const fake = 'GET /books' + suffix", "", 0},
	} {
		const file = "books.spec.ts"
		tree := fstest.MapFS{file: {Data: []byte(tc.body)}}
		hits := map[string][]TestCandidate{"GET /books": {{File: "first"}, {File: "second"}}}
		MatchRouteTests(tree, file, RouteTestBytes, hits)
		list := hits["GET /books"]
		if tc.line == 0 {
			if len(list) != 2 {
				t.Fatal(tc.body, list)
			}
		} else if len(list) != 3 || list[2].Line != tc.line || list[2].Basis != tc.basis {
			t.Fatal(tc.body, list)
		}
	}
}

func TestJavaRouteTestEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"src/test/java/store/ShopTests.java", `new Request("GET", "/books");`, true},
		{"src/javaRestTest/java/store/ShopIT.java", `new Request("GET", "/books");`, true},
		{"src/internalClusterTest/java/ShopIT.java", `http.get("/books");`, true},
		{"src/main/java/ShopIT.java", `http.get("/books");`, false},
		{"src/main/java/ShareTest.java", `new Request("GET", "/books");`, false},
		{"src/test/java/store/ShopTest.java", `/* new Request("GET", "/books"); */`, false},
		{"src/test/java/store/ShopTest.java", `new Request("GET", "/books"+id);`, false},
		{"src/test/java/store/ShopTest.java", `new Request("DELETE", "/books");`, false},
		{"src/test/java/store/ShopTest.java", "String sample = \"\"\"\nnew Request(\"GET\", \"/books\");\n\"\"\";", false},
	} {
		tree := fstest.MapFS{tc.name: {Data: []byte("class Shop {\n" + tc.body + "\n}")}}
		hits := map[string][]TestCandidate{"GET /books": nil}
		MatchRouteTests(tree, tc.name, RouteTestBytes, hits)
		got := hits["GET /books"]
		if (len(got) > 0) != tc.want || len(got) > 0 && (got[0].Line != 2 || len(got[0].Args) != 0) {
			t.Errorf("%s %s: %+v", tc.name, tc.body, got)
		}
	}
}

func TestRouteCandidateRoles(t *testing.T) {
	for _, tc := range []struct{ src, role string }{
		{`import { http } from "msw"; http.get("/books", handler)`, "mock_handler"},
		{`import { rest as stub } from "msw"; stub.get("/books", handler)`, "mock_handler"},
		{`import { http } from "./http"; http.get("/books", handler)`, ""},
		{`import { http } from "msw"; other.http.get("/books", handler)`, ""},
		{`import { http } from "msw"; function check(http) { http.get("/books", handler) }`, ""},
		{`import { http } from "msw"; http.get("/books", handler); client.get("/books")`, ""},
	} {
		const f = "client.test.ts"
		hits := map[string][]TestCandidate{"GET /books": nil}
		MatchRouteTests(fstest.MapFS{f: {Data: []byte(tc.src)}}, f, RouteTestBytes, hits)
		got := hits["GET /books"]
		if len(got) != 1 || got[0].Role != tc.role || got[0].Basis != "method_call" {
			t.Errorf("%s: %+v", tc.src, got)
		}
	}
	const java = "src/test/java/CatalogIT.java"
	hits := map[string][]TestCandidate{"GET /books": {
		{Basis: "method_and_path", Role: "request_constructor", File: "first"},
		{Basis: "method_and_path", File: "capabilities"},
		{Basis: "method_and_path", Role: "request_constructor", File: "third"},
	}}
	MatchRouteTests(fstest.MapFS{java: {Data: []byte("check(\"GET\", \"/books\");\nnew Request(\"GET\", \"/books\");")}}, java, RouteTestBytes, hits)
	list := hits["GET /books"]
	if len(list) != 3 || list[2].File != java || list[2].Role != "request_constructor" || list[2].Line != 2 {
		t.Fatal(list)
	}
}

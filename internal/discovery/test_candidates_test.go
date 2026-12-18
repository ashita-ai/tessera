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

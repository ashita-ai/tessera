package discovery

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const testClientFixture = `import pytest
from starlette.testclient import TestClient
BASE = "http://testserver/shop"
@pytest.fixture
def api():
    return TestClient(app, base_url=BASE)
`

func TestPytestDistinguishesRequestAndAssertion(t *testing.T) {
	const file = "tests/test_catalog.py"
	const index = "GET /shop/list"
	const detail = "GET /shop/list/{id}"
	const fixture = `class TestCatalog:
    def test_denied(self, api):
        r = api.get("/list")
        assert r.status_code == 401

    def test_available(self, api):
        response = api.get("/list")
        assert response.status_code == 200
        payload = response.json()
        item = api.get(f"/list/{book.id}")
        assert item.status_code == 200
        assert payload["state"] == "available"
        item = other()
        assert item["state"] == "available"
`
	tree := fstest.MapFS{"conftest.py": {Data: []byte(testClientFixture)}, file: {Data: []byte(fixture)}}
	hits := map[string][]TestCandidate{index: nil, detail: nil, "GET /list": nil}
	ctx := RouteTestContext{EnumValues: map[string]string{index: "available", detail: "available"}}
	ctx.ReadFixture(tree, "conftest.py", RouteTestBytes)
	ctx.Match(tree, file, RouteTestBytes, hits)
	if len(hits[index]) != 1 || len(hits[detail]) != 1 || len(hits["GET /list"]) != 0 {
		t.Fatal(hits)
	}
	a, b := hits[index][0], hits[detail][0]
	if a.Basis != "pytest_base_url" || a.Line != 7 || a.AssertionLine != 12 || a.AssertedStatus != 200 || a.Fixture == nil || a.Fixture.PrefixLine != 3 || a.Fixture.ClientLine != 6 {
		t.Fatalf("collection %+v", a)
	}
	if b.Basis != "pytest_template" || b.Line != 10 || b.AssertionLine != 0 || b.AssertedStatus != 200 {
		t.Fatalf("detail %+v", b)
	}
	if a.Dir != "." || !slices.Equal(a.Args, []string{"python", "-m", "pytest", "--", file + "::TestCatalog::test_available"}) {
		t.Fatal(a.Args)
	}
}

func TestPytestPrefixBoundaries(t *testing.T) {
	const file = "tests/public/test_books.py"
	const caller = `def test_books(api):
    response = api.get("/items")
    assert response.status_code == 200
`
	const op = "GET /shop/items"
	for _, tc := range []struct {
		name, source, body    string
		local, skipped, match bool
	}{
		{"explicit", testClientFixture, caller, false, false, true},
		{"module", testClientFixture, caller, true, false, true},
		{"dynamic", strings.Replace(testClientFixture, "base_url=BASE", "base_url=origin()", 1), caller, false, false, false},
		{"shadow", testClientFixture, "@pytest.fixture\ndef api(): return other()\n" + caller, false, false, false},
		{"skipped", testClientFixture, caller, false, true, false},
		{"unrelated", testClientFixture, strings.Replace(caller, "api.get", "other.get", 1), false, false, false},
		{"unbound", testClientFixture, strings.Replace(caller, "(api)", "()", 1), false, false, false},
		{"rebound", testClientFixture, strings.Replace(caller, "    response", "    api = other()\n    response", 1), false, false, false},
		{"lookalike", strings.Replace(testClientFixture, "starlette", "local", 1), caller, false, false, false},
		{"different method", testClientFixture, strings.Replace(caller, ".get(", ".post(", 1), false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			if tc.local {
				body = tc.source + body
			}
			tree := fstest.MapFS{file: {Data: []byte(body)}, "tests/conftest.py": {Data: []byte(tc.source)}}
			ctx := RouteTestContext{}
			if !tc.local {
				ctx.ReadFixture(tree, "tests/conftest.py", RouteTestBytes)
			}
			if tc.skipped {
				ctx.MarkFixture("tests/public/conftest.py")
			}
			hits := map[string][]TestCandidate{op: nil}
			ctx.Match(tree, file, RouteTestBytes, hits)
			if (len(hits[op]) == 1) != tc.match {
				t.Fatal(hits)
			}
		})
	}
}

func TestPytestTemplateBoundaries(t *testing.T) {
	for _, suffix := range []string{"{item.id}", "{item.path()}", "prefix-{item}", "{x:03d}", "{item}?id=x", "{item}/other", "{x+y}", "{{id}}"} {
		for _, ambiguous := range []bool{false, true} {
			const file = "test_item.py"
			const target = "GET /items/{item_id}"
			hits := map[string][]TestCandidate{target: nil}
			if ambiguous {
				hits["GET /items/{another}"] = nil
			}
			tree := fstest.MapFS{file: {Data: []byte("def test_item(client):\n    client.get(f'/items/" + suffix + "')\n")}}
			MatchRouteTests(tree, file, RouteTestBytes, hits)
			want := !ambiguous && suffix == "{item.id}"
			if (len(hits[target]) > 0) != want {
				t.Fatalf("%s: %+v", suffix, hits)
			}
		}
	}
}

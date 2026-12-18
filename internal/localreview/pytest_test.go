package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestRepairPytestFixture(t *testing.T) {
	git := newRangeFixture(t)
	const schema = `openapi: 3.0.3
info: {title: Inventory, version: "1.0.0"}
paths:
  /v3/orders:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  state: {type: string, enum: [new, paid]}
`
	const config = `import pytest
from fastapi.testclient import TestClient
PREFIXES = {
    'rest': '/v3',
    'private': '/internal',
}
HOST = 'http://testing'

def scope(request):
    directory = os.path.dirname(request.path)
    name = directory.split("/")[-1]
    return PREFIXES.get(name, "/")

def make(app, request):
    with TestClient(app, base_url=f"{HOST}{scope(request)}") as c:
        yield c

@pytest.fixture
def session(request, app):
    yield from make(app, request)
`
	const test = `class TestOrders:
    def test_basic(self, session):
        session.get("/orders")
    def test_refunded(self, session):
        response = session.get("/orders")
        assert response.json()["state"] == "refunded"
`
	git.write("api/openapi.yaml", schema)
	git.write("tests/conftest.py", config)
	git.write("tests/private/test_orders.py", test)
	git.write("tests/rest/test_orders.py", test)
	git.write("tests/other/rest/conftest.py", "def session(): pass\n")
	git.write("tests/other/rest/test_orders.py", test)
	git.write("other/rest/test_orders.py", test)
	git.write("web/orders.test.ts", `import {http} from 'msw'; http.get("/v3/orders", mock)`)
	base := git.save()
	git.write("api/openapi.yaml", strings.Replace(schema, "new, paid", "new, paid, refunded", 1))
	head := git.save()
	check := func(rev string, want bool) {
		t.Helper()
		project, err := NewProject(t.Context(), git.dir, base, rev, false, false)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := project.Repair(t.Context(), mcp.RepairRequest{Limit: 5, Tests: true})
		if err != nil {
			t.Fatal(err)
		}
		r := raw.(RepairReport)
		if len(r.Tasks) != 1 || r.Tasks[0].Rule != "RESPONSE_ENUM_VALUE_ADDED" {
			t.Fatalf("%+v", r.Tasks)
		}
		b, _ := json.Marshal(r.Tasks[0].Candidates)
		if !want {
			if strings.Contains(string(b), "test_orders.py") {
				t.Fatalf("unexpected fixture %s", b)
			}
			return
		}
		if !strings.Contains(string(b), `"line":5`) || !strings.Contains(string(b), `"assertion_line":6`) ||
			!strings.Contains(string(b), `"file":"tests/conftest.py"`) || !strings.Contains(string(b), `"prefix_line":4`) ||
			!strings.Contains(string(b), `"client_line":15`) || !strings.Contains(string(b), `"role":"mock_handler"`) || strings.Count(string(b), `"basis":"pytest_base_url"`) != 1 {
			t.Fatalf("wrong fixture, test or assertion: %s", b)
		}
	}
	check("", true)
	git.write("tests/conftest.py", strings.Replace(config, "'/v3'", "'/wrong'", 1))
	check("", false)
	check(head, true)
}

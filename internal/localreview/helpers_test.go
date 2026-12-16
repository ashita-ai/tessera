package localreview

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const callerSpec = `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get: {}
    delete: {}
  /bookmarks:
    get: {}
`

const partialSpec = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /conflicting:
    get: {}
  /books:
    post:
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                name: {type: string, minLength: 1}
`

const readSpec = `openapi: 3.0.3
info: {title: Inventory, version: "1.0.0"}
paths:
  /items/{id}:
    get:
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  sku: {type: string}
                  id: {type: string}
`

const sampleWatches = `{"version":1,"watches":[
 {"service":"catalog","operation":"GET /books/{id}","mode":"breaking","spec_path":"services/catalog/openapi.yaml","destination":"book-team"},
 {"service":"catalog","operation":"GET /bookmarks","mode":"any","spec_path":"services/catalog/openapi.yaml","destination":"book-team"}
]}`

const (
	freezeRoutes = "services/catalog/routes.ts"
	freezeGet    = "router.get('/books/:id', read)\n"
	freezePost   = "router.post('/books', add)\n"
)

const protoOrders = `syntax="proto3"; package shop;
import "messages.proto";
message Key { string id=1; }
service Orders { rpc Find(Key) returns (Order); }`

const protoMessages = `syntax="proto3"; package shop;
message Order { string currency=1; string id=2; }`

type rangeFixture struct {
	t   *testing.T
	dir string
}

func newRangeFixture(t *testing.T) rangeFixture {
	fixture := rangeFixture{t, t.TempDir()}
	fixture.git("init", "-q", "-b", "main")
	return fixture
}

func (p rangeFixture) git(args ...string) string {
	p.t.Helper()
	command := exec.CommandContext(p.t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=.disabled", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
	command.Dir = p.dir
	out, err := command.CombinedOutput()
	if err != nil {
		p.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (p rangeFixture) write(name, body string) {
	p.t.Helper()
	target := filepath.Join(p.dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(body), 0600); err != nil {
		p.t.Fatal(err)
	}
}

func (p rangeFixture) save() string {
	p.git("add", ".")
	p.git("commit", "-qm", "revision")
	return p.git("rev-parse", "HEAD")
}

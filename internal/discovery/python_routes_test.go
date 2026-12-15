package discovery

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func scanPythonRoutes(t *testing.T, files map[string]string, docs ...AutoDetectSpec) map[string]string {
	t.Helper()
	sig := newCodeSignals()
	for _, file := range sortedKeys(files) {
		analyzePythonSource(sig, file, files[file])
	}
	sig.python.resolve(sig, "library", docs)
	return sig.locations
}

func TestPythonRouterGraph(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"src/library/app.py": `def register(server: FastAPI):
    """Mount the API."""
    from library.public import main_router as catalog
    server.include_router(catalog, prefix="/api")`,
		"src/library/public/__init__.py": `from .books import (
    router as books,
)
from . import authors
main_router = ProjectRouter(prefix="/v1")
secured = APIRouter(dependencies=[Depends(guard(prefix="/ignored"))])
secured.include_router(
    router=books,
    prefix="/catalog",
)
main_router.include_router(secured)
main_router.include_router(authors.router)`,
		"src/library/public/books.py": `router = ProjectRouter(
    tags=["Catalog"],
    prefix="/books",
)
DETAILS = "/{isbn}"
@router.get("")
def all_books(): pass
@router.patch(
    # The path can be on a subsequent line.
    DETAILS + "/title",
    responses=errors(["not found", "forbidden"]),
)
def edit_book(): pass
@router.get(path=DETAILS)
def get_book(): pass`,
		"src/library/public/authors.py": `router = fastapi.APIRouter(prefix='/authors')
@router.get("/{id:int}")
async def author(): pass`,
	})
	want := map[string]string{
		"GET /api/v1/catalog/books":                "src/library/public/books.py:6",
		"GET /api/v1/catalog/books/{isbn}":         "src/library/public/books.py:14",
		"PATCH /api/v1/catalog/books/{isbn}/title": "src/library/public/books.py:8",
		"GET /api/v1/authors/{id}":                 "src/library/public/authors.py:2",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPythonRouterNoGuessing(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"src/app.py": `from shop.routes import router as ambiguous
from plugins import router as dynamic
app = FastAPI()
app.include_router(ambiguous)
app.include_router(dynamic, prefix=api_prefix())
missing = APIRouter(prefix=settings.base)
app.include_router(missing)
@missing.get("/invalid")
def broken(): pass
@app.get("/prefix/" + get_path())
def calculated(): pass
@app.get(f"/config/{settings.version}")
def interpolation(): pass
@app.get("/ok")
def good(): pass
# @app.get("/comment")
"""@app.get("/docstring")
@app.post("/example")
"""
text = '''
@app.put("/sample")
'''
@app.get("/hidden", include_in_schema=False)
def hidden(): pass
def factory():
    sub = FastAPI()
    @sub.get("/relative")
    def nested(): pass
    return sub`,
		"plugins.py": `router = APIRouter(prefix="/reports")
@router.get("/entries")
def entries(): pass`,
		"v1/shop/routes.py": `router = APIRouter()
@router.delete("/v1")
def drop(): pass`,
		"v2/shop/routes.py": `router = APIRouter()
@router.delete("/v2")
def drop(): pass`,
		"src/admin.py": `router = APIRouter(prefix="/admin")
@router.post("/unmounted")
def disabled(): pass`,
	})
	if !maps.Equal(got, map[string]string{"GET /ok": "src/app.py:14"}) {
		t.Fatalf("unexpected registrations: %v", got)
	}
}

func TestPythonRouterMultipleMountsAndCycle(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{"app.py": `app = FastAPI()
one = APIRouter(prefix="/one")
two = APIRouter(prefix="/two")
@two.get("")
def all(): pass
one.include_router(two)
two.include_router(one)
app.include_router(one, prefix="/v1")
app.include_router(one, prefix="/v2")`})
	if !maps.Equal(got, map[string]string{"GET /v1/one/two": "app.py:4", "GET /v2/one/two": "app.py:4"}) {
		t.Fatalf("mishandled repeated or cyclic mounts: %v", got)
	}
}

func TestPythonRouterSchemaExclusions(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{"main.py": `app = FastAPI()
internal = APIRouter(prefix="/internal", include_in_schema=False)
@internal.get("/book/{isbn}")
def get_book(): pass
@internal.get("/status")
def status(): pass
app.include_router(internal)`}, AutoDetectSpec{
		ServiceName: "library", Protocol: domain.ProtocolOpenAPI, Content: `openapi: 3.0.0
info: {title: Library, version: "1"}
paths:
  /internal/book/{id}:
    get: {responses: {"200": {description: Success}}}`})
	if !maps.Equal(got, map[string]string{"GET /internal/book/{isbn}": "main.py:3"}) {
		t.Fatalf("unexpected hidden routes: %v", got)
	}
}

func TestPythonRouterFlaskAndStandalone(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"main.py": `app = Flask(__name__)
@app.route(
    '/catalog/<int:id>',
    methods=['GET','PATCH'],
)
def edit(): pass
@app.get("/ping")
def ping(): pass`,
		"standalone.py": `@router.post("/register")
def submit(): pass`,
	})
	if !maps.Equal(got, map[string]string{"GET /catalog/{id}": "main.py:2", "PATCH /catalog/{id}": "main.py:2", "GET /ping": "main.py:7", "POST /register": "standalone.py:1"}) {
		t.Fatalf("unexpected standalone routes: %v", got)
	}
}

func TestPythonRouterBlueprintPrefixes(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{"catalog.py": `bp = Blueprint("catalog", __name__, url_prefix="/api")
@bp.route("/books/<int:id>", methods=["GET"])
def book(): pass
blueprint = Flask.Blueprint(
    "inventory", __name__, url_prefix=settings.api_base,
)
@blueprint.route("/stock")
def stock(): pass`})
	if !maps.Equal(got, map[string]string{"GET /api/books/{id}": "catalog.py:2"}) {
		t.Fatalf("unexpected Blueprint paths: %v", got)
	}
}

func TestPythonRouterScopeAndCallerEvidence(t *testing.T) {
	dir := t.TempDir()
	writePythonFixture := func(file, source string) error {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(source), 0600)
	}
	for _, svc := range []string{"library", "warehouse"} {
		write := func(file, source string) {
			if err := writePythonFixture(filepath.Join(dir, "services", svc, file), source); err != nil {
				t.Fatal(err)
			}
		}
		write("main.py", fmt.Sprintf(`from pkg.resources import router
app = FastAPI()
app.include_router(router, prefix="/%s")`, svc))
		write("pkg/resources.py", fmt.Sprintf(`router = APIRouter(prefix="/v1")
@router.get("/%s/{id}")
def read(): pass`, svc))
	}
	if err := writePythonFixture(filepath.Join(dir, "services", "checkout", "client.ts"), `fetch("http://library/library/v1/library/9");`); err != nil {
		t.Fatal(err)
	}
	res, err := AutoDetect(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"library", "warehouse"} {
		key := fmt.Sprintf("GET /%s/v1/%s/{id}", svc, svc)
		routes := res.RouteLocations[svc]
		if len(routes) != 1 || !strings.HasSuffix(routes[key], "/"+svc+"/pkg/resources.py:2") {
			t.Fatalf("wrong owner %s: %v", svc, routes)
		}
	}
	for _, d := range res.Dependencies {
		if d.Consumer == "checkout" && d.Producer == "library" && d.OperationKey == "GET /library/v1/library/{id}" && d.Source == "code:http" {
			return
		}
	}
	t.Fatalf("missing mounted operation evidence: %+v", res.Dependencies)
}

func TestPythonStaticRouterFormat(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"shop/main.py": `from shop import books as inventory
app = FastAPI()
base = "/api/v3"
app.include_router(
    inventory.router,
    prefix=f"{base}/catalog",
    tags=["public"],
)`,
		"shop/books.py": `collection = "/books"
router = APIRouter(prefix=F'{collection}/editions')
@router.get("/{isbn}")
def detail(): pass
@router.post("")
def add(): pass`,
	})
	want := map[string]string{
		"GET /api/v3/catalog/books/editions/{isbn}": "shop/books.py:3",
		"POST /api/v3/catalog/books/editions":       "shop/books.py:5",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("registrations %v, want %v", got, want)
	}
}

func TestPythonUnknownRouterFormat(t *testing.T) {
	for _, tc := range []struct{ name, setup, expression string }{
		{"attribute", "", "{settings.base}/items"},
		{"call", "", "{base()}/items"},
		{"conversion", "", "{base!r}/items"},
		{"format spec", "", "{base:3}/items"},
		{"second placeholder", "", "{base}/{dynamic}"},
		{"dynamic input", "base = load_prefix()", "{base}/items"},
		{"conditional", "if debug:\n    base = settings.base", "{base}/items"},
		{"compound", "base += suffix", "{base}/items"},
		{"import", "from settings import base", "{base}/items"},
		{"too long", "", "{base}/" + strings.Repeat("x", 2048)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scanPythonRoutes(t, map[string]string{"app.py": fmt.Sprintf(`app = FastAPI()
base = "/v1"
router = APIRouter()
@router.get("/detail")
def detail(): pass
%s
app.include_router(router,prefix=f"%s")`, tc.setup, tc.expression)})
			if len(got) != 0 {
				t.Fatalf("unverified route %v", got)
			}
		})
	}
}

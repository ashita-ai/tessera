package discovery

import (
	"maps"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func appBuilderSpec(paths string) AutoDetectSpec {
	return AutoDetectSpec{ServiceName: "library", Protocol: domain.ProtocolOpenAPI,
		Content: "openapi: 3.0.0\ninfo: {title: Library, version: '1'}\npaths:\n" + paths}
}

func TestPythonAppBuilderImports(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"src/shop/bootstrap/__init__.py": `from shop.extensions import appbuilder

class Startup:
    def register(self):
        from shop.catalog import (
            Books as Shelf,
            Authors,
        )
        appbuilder.add_api(Shelf)
        appbuilder.add_api(Authors)
`,
		"src/shop/catalog.py": `from flask_appbuilder.api import BaseApi, expose as endpoint

class Books(BaseApi):
    resource_name = "catalog/book"

    @endpoint(
        "/<int:isbn>/",
        methods=("GET", "PUT"),
    )
    @protect()
    def edit(self, isbn): pass

    @endpoint("/new", methods=["POST"])
    async def create(self): pass

class Authors(BaseApi):
    version = "v2"
    resource_name = "author"
    @endpoint(url="/search")
    def find(self): pass
`,
	}, appBuilderSpec(`  /api/v1/catalog/book/{isbn}/:
    get: {}
    put: {}
  /api/v1/catalog/book/new:
    post: {}
  /api/v2/author/search:
    get: {}
`))
	want := map[string]string{
		"GET /api/v1/catalog/book/{isbn}": "src/shop/catalog.py:6",
		"PUT /api/v1/catalog/book/{isbn}": "src/shop/catalog.py:6",
		"POST /api/v1/catalog/book/new":   "src/shop/catalog.py:13",
		"GET /api/v2/author/search":       "src/shop/catalog.py:19",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPythonAppBuilderDirectConstructor(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{"init.py": `from flask_appbuilder import AppBuilder
from flask_appbuilder.api import BaseApi, expose
registry = AppBuilder(app, db.session)
class Search(BaseApi):
    resource_name = "search"
    route_base = "/public/search"
    @expose("/<term>")
    def query(self): pass
registry.add_api(Search)
`}, appBuilderSpec(`  /public/search/{term}:
    get: {}
  /api/v1/search/{term}:
    get: {}
`))
	if !maps.Equal(got, map[string]string{"GET /public/search/{term}": "init.py:7"}) {
		t.Fatalf("unexpected overridden routes: %v", got)
	}
}

func TestPythonAppBuilderRequiresLiteralRegistration(t *testing.T) {
	const init = `from .resources import Search
from flask_appbuilder import AppBuilder
appbuilder = AppBuilder(app)
appbuilder.add_api(Search)
`
	const resource = `from flask_appbuilder.api import BaseApi, expose
class Search(BaseApi):
    resource_name = "search"
    @expose("/result", methods=["GET"])
    def lookup(self): pass
`
	spec := appBuilderSpec("  /api/v1/search/result:\n    get: {}\n")
	scan := func(init, resource string, docs ...AutoDetectSpec) map[string]string {
		return scanPythonRoutes(t, map[string]string{"pkg/app.py": init, "pkg/resources.py": resource}, docs...)
	}
	if got := scan(init, resource, spec); len(got) != 1 {
		t.Fatalf("expected a registered resource: %v", got)
	}
	for name, replacement := range map[string][2]string{
		"unregistered":           {"appbuilder.add_api(Search)", ""},
		"comment":                {"appbuilder.add_api", "# appbuilder.add_api"},
		"conditional":            {"appbuilder.add_api", "if enabled:\n    appbuilder.add_api"},
		"constructor expression": {"AppBuilder(app)", "AppBuilder(app).other"},
		"unrelated receiver":     {"AppBuilder(app)", "Other(app)"},
		"unrelated constructor":  {"from flask_appbuilder import", "from other import"},
		"dynamic registration":   {"add_api(Search)", "add_api(factory(Search))"},
		"string registration":    {"add_api(Search)", "add_api('Search')"},
		"shadowed name":          {"appbuilder.add_api", "Search = other()\nappbuilder.add_api"},
		"typed rebinding":        {"appbuilder.add_api", "appbuilder: Handler = other()\nappbuilder.add_api"},
		"shadowed receiver":      {"appbuilder.add_api", "def register(appbuilder):\n    appbuilder.add_api"},
		"shadowed class":         {"appbuilder.add_api", "def register(Search):\n    appbuilder.add_api"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scan(strings.Replace(init, replacement[0], replacement[1], 1), resource, spec); len(got) != 0 {
				t.Fatalf("unexpected registration: %v", got)
			}
		})
	}
	for name, replacement := range map[string][2]string{
		"unrelated decorator":     {"flask_appbuilder.api", "other"},
		"shadowed decorator":      {"@expose", "expose = other\n    @expose"},
		"dynamic resource":        {`"search"`, "get_name()"},
		"dynamic prefix":          {"@expose", "route_base = settings.path\n    @expose"},
		"dynamic version":         {"@expose", "version = version()\n    @expose"},
		"late override":           {"pass", "pass\n    route_base = settings.prefix"},
		"conditional version":     {"@expose", "if enabled:\n        version = 'v3'\n    @expose"},
		"route exclusions":        {"@expose", "exclude_route_methods = {'lookup'}\n    @expose"},
		"route outside allowlist": {"@expose", "include_route_methods = {'other'}\n    @expose"},
		"redefined handler":       {"pass", "pass\n    def lookup(self): pass"},
		"conflicting handler":     {"pass", "pass\n    @expose('/result')\n    def duplicate(self): pass"},
		"dynamic path":            {`"/result"`, "url()"},
		"interpolated path":       {`"/result"`, `f"/result"`},
		"dynamic methods":         {`["GET"]`, `["GET", other]`},
		"unpacked keywords":       {`methods=["GET"]`, "**options"},
		"wrong method":            {"GET", "POST"},
		"wrong trailing slash":    {"/result", "/result/"},
		"decorated class":         {"def lookup(self)", "class Nested"},
		"nested handler":          {"@expose(\"/result\", methods=[\"GET\"])\n    def", "if enabled:\n        @expose('/result')\n        def"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scan(init, strings.Replace(resource, replacement[0], replacement[1], 1), spec); len(got) != 0 {
				t.Fatalf("unexpected handler: %v", got)
			}
		})
	}
	other := spec
	other.ServiceName = "another"
	for _, docs := range [][]AutoDetectSpec{nil, {other}, {spec, spec}, {appBuilderSpec("  /custom/api/v1/search/result:\n    get: {}")}} {
		if got := scan(init, resource, docs...); len(got) != 0 {
			t.Fatalf("unexpected declaration: %v", got)
		}
	}
}

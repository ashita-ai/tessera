package discovery

import (
	"io/fs"
	"maps"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPythonRouteSpansFromRegistrations(t *testing.T) {
	const src = `app = FastAPI()
@require_role("member")
@app.get(
    "/orders",
    responses={404: {"description": "missing"}},
)
# public alias
@app.get("/purchases")
@instrument
async def list_orders(
    q: Annotated[str, Query(description="a:b")] = "",
    transform = lambda x: x,
) -> dict[str, list[int]]:
    """Ignore fake code:
@app.post("/phantom")
def pretend(): pass
    """
    def inner():
        return [
            1,
        ]
    return {"orders": inner()}
    # Trailing comment

# Separate helper
def cleanup():
    pass
@app.post("/orders")
def create(): return {"ok": True}
`
	sig := newCodeSignals()
	analyzePythonSource(sig, "api/views.py", src)
	sig.python.resolve(sig, "shop", nil)
	var locations []string
	for _, loc := range sig.locations {
		locations = append(locations, loc)
	}
	if len(locations) != 3 {
		t.Fatalf("registered routes: %v", sig.locations)
	}
	want := map[string]HandlerSpan{
		"api/views.py:3":  {"api/views.py", "list_orders", 2, 22},
		"api/views.py:8":  {"api/views.py", "list_orders", 2, 22},
		"api/views.py:28": {"api/views.py", "create", 28, 29},
	}
	tree := fstest.MapFS{"api/views.py": {Data: []byte(src)}}
	if got := PythonRouteSpans(tree, locations); !maps.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPythonRouteSpansNestedAndMultiline(t *testing.T) {
	const src = `from flask_appbuilder.api import expose as endpoint
class Orders:
	@endpoint("/orders")
	def orders(self):
		return """select
from orders
where active"""
	def unrelated(self): pass

def make():
	@app.route("/items", methods=["GET"])
	def items():
		def load():
			return 1
		return load() + \
2

	# Another definition
	@app.api_route("/new")
	async def new():
		pass`
	tree := fstest.MapFS{"app.py": {Data: []byte(strings.ReplaceAll(src, "\n", "\r\n"))}}
	want := map[string]HandlerSpan{
		"app.py:3":  {"app.py", "orders", 3, 7},
		"app.py:11": {"app.py", "items", 11, 16},
		"app.py:19": {"app.py", "new", 19, 21},
	}
	got := PythonRouteSpans(tree, []string{"app.py:19", "app.py:11", "app.py:3", "app.py:3"})
	if !maps.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPythonRouteSpansEscapedTripleQuote(t *testing.T) {
	const src = `@app.get("/items")
def items():
    """Sample
    escaped \""" quote
    more text
    """
    row["count"] = 1
    return """first line
    escaped \""" quote
    last line"""
# separate comment
`
	tree := fstest.MapFS{"views.py": {Data: []byte(src)}}
	got := PythonRouteSpans(tree, []string{"views.py:1"})
	if got["views.py:1"] != (HandlerSpan{"views.py", "items", 1, 10}) {
		t.Fatalf("wrong physical end after escaped delimiter: %+v", got)
	}
}

func TestPythonRouteSpansOnlyMatchingRegistrations(t *testing.T) {
	const src = `# @app.get("/comment")
"""Example:
@app.get("/doc")
def doc(): pass
"""
@app.get("/class")
class View: pass
@app.get("/missing")
value = 1
def unrelated(): pass
@check_acl("admin")
def protected(): pass
@app.get("/broken")
def invalid(s: str)
@app.get("/empty")
def empty():
    # no body
@app.get("/real")
def real(): pass
@app.get("/untracked")
def untracked(): pass`
	tree := fstest.MapFS{
		"app.py":      {Data: []byte(src)},
		"app.js":      {Data: []byte(src)},
		"alias.py":    {Data: []byte("app.py"), Mode: fs.ModeSymlink},
		"link":        {Data: []byte("api"), Mode: fs.ModeSymlink},
		"api/view.py": {Data: []byte(src)},
		"large.py":    {Data: []byte(src + strings.Repeat(" ", 1<<20))},
	}
	locations := []string{
		"app.js:18", "absent.py:18", "large.py:18", "app.py:-18", "app.py:018",
		"/app.py:18", "dir/../app.py:18", "app.py:18:0", "app.py:100", "bad", "alias.py:18", "link/view.py:18",
	}
	for i := 1; i <= 19; i++ {
		locations = append(locations, "app.py:"+strconv.Itoa(i))
	}
	want := map[string]HandlerSpan{"app.py:18": {"app.py", "real", 18, 19}}
	if got := PythonRouteSpans(tree, locations); !maps.Equal(got, want) {
		t.Fatalf("unexpected spans: %+v", got)
	}
}

func TestPythonRouteSpansAvoidSkippedStatements(t *testing.T) {
	src := `@app.get("/large")
def first():
    return """ok"""
table = [` + strings.Repeat("1,", 1100) + `]
@app.get("/second")
def second():
    return """heading
# details"""
# old fixture: """extra"""
@app.post("/partial")
def partial():
    update(
`
	tree := fstest.MapFS{"app.py": {Data: []byte(src)}}
	got := PythonRouteSpans(tree, []string{"app.py:1", "app.py:5", "app.py:10"})
	if !maps.Equal(got, map[string]HandlerSpan{"app.py:5": {"app.py", "second", 5, 8}}) {
		t.Fatalf("spanned incomplete or skipped code: %+v", got)
	}
}

func TestPythonHTTPDecoratorRejectsLiteralSpoofing(t *testing.T) {
	imports := &pyScope{names: map[string]pyBinding{}}
	for _, tc := range []struct {
		name string
		ts   []jsToken
		want bool
	}{
		{
			name: "real route decorator",
			ts:   []jsToken{{value: "@"}, {value: "app"}, {value: "."}, {value: "get"}, {value: "("}, {value: "/ok", literal: true}, {value: ")"}},
			want: true,
		},
		{
			name: "literal method name",
			ts:   []jsToken{{value: "@"}, {value: "app"}, {value: "."}, {value: "get", literal: true}, {value: "("}, {value: "/x", literal: true}, {value: ")"}},
			want: false,
		},
		{
			name: "literal expose name",
			ts:   []jsToken{{value: "@"}, {value: "expose", literal: true}, {value: "("}, {value: "/x", literal: true}, {value: ")"}},
			want: false,
		},
		{
			name: "literal dot and parens",
			ts:   []jsToken{{value: "@"}, {value: "app"}, {value: ".", literal: true}, {value: "get"}, {value: "(", literal: true}, {value: ")", literal: true}},
			want: false,
		},
		{
			name: "literal closing paren",
			ts:   []jsToken{{value: "@"}, {value: "app"}, {value: "."}, {value: "get"}, {value: "("}, {value: ")", literal: true}},
			want: false,
		},
	} {
		if got := pythonHTTPDecorator(tc.ts, imports); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

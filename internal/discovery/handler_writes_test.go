package discovery

import (
	"io/fs"
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPythonKeyWrites(t *testing.T) {
	const src = `@authorize
@router.get("/orders")
async def list_orders():
    row["visible"] = (
        choose(owner=True)
    )
    async def helper():
        row["hidden"] = False
    class Container:
        row["unrelated"] = 1
    if enabled:
        row['label_2'] = ';='  # comment; row["other"] = 1
    return row

def other():
    row["outside"] = 1
@router.post("/orders")
def create_order():
    order["new"] = make(status="pending")
`
	tree := fstest.MapFS{"api/orders.py": {Data: []byte(strings.ReplaceAll(src, "\n", "\r\n"))}}
	spans := PythonRouteSpans(tree, []string{"api/orders.py:2", "api/orders.py:17"})
	tracked := &spanRecordingFS{MapFS: tree}
	first, second := spans["api/orders.py:2"], spans["api/orders.py:17"]
	got := PythonKeyWrites(tracked, "api/orders.py", []HandlerSpan{second, first, first})
	if !maps.Equal(got, map[int]string{4: "visible", 12: "label_2", 19: "new"}) {
		t.Fatalf("unexpected assignments: %v", got)
	}
	if !maps.Equal(tracked.opened, map[string]int{"api/orders.py": 1}) {
		t.Fatalf("expected a single read: %v", tracked.opened)
	}
}

func TestPythonKeyWritesRejectLookalikes(t *testing.T) {
	src := `@app.get("/reports")
def report():
    # row["comment"] = 1
    """
    row["example"] = 2
    """
    row["comparison"] == 0
    row["less"] <= 0
    row["update"] += 3
    row["chained"] = other["second"] = 3
    row["first"] = 1; row["next"] = 2
    log(); row["after"] = 2
    row["multi"] = (
        calculate()
    ); done()
    row["dynamic" + tag] = value
    row[f"{name}"] = value
    row[key] = value
    obj.row["attribute"] = value
    row["outer"]["inner"] = value
    row["not-an-identifier"] = value
    row["$secret"] = value
    row["a\nb"] = value
    row["https://example.invalid"] = value
    row["1digit"] = value
    row[
        "split"
    ] = value
    row["` + strings.Repeat("a", 129) + `"] = value
    row["incomplete"] = (
`
	tree := fstest.MapFS{"views.py": {Data: []byte(src)}}
	if got := PythonKeyWrites(tree, "views.py", []HandlerSpan{{"views.py", "report", 1, strings.Count(src, "\n")}}); len(got) != 0 {
		t.Fatalf("attributed ambiguous writes: %v", got)
	}
}

func TestPythonKeyWritesBooleanValues(t *testing.T) {
	const src = `@app.get("/inventory")
def inventory():
    row["in_stock"] = count >= 1
    row["enabled"] = status == "enabled"
    row["can_edit"] = role != "viewer"
    row["ready"] = 0 < pending <= threshold
    row["ignored"] == True
    row["chained"] = second["also"] = "="
`
	tree := fstest.MapFS{"inventory.py": {Data: []byte(src)}}
	got := PythonKeyWrites(tree, "inventory.py", []HandlerSpan{{"inventory.py", "inventory", 1, 8}})
	want := map[int]string{3: "in_stock", 4: "enabled", 5: "can_edit", 6: "ready"}
	if !maps.Equal(got, want) {
		t.Fatalf("boolean writes: got %v, want %v", got, want)
	}
}

func TestPythonKeyWritesNestedHandlers(t *testing.T) {
	const src = `@app.get("/outer")
def outer():
    @app.get("/inner")
    def inner():
        row["ambiguous"] = 1
    def helper() -> \
        bool:
        row["local"] = True
    row["visible"] = 1
`
	tree := fstest.MapFS{"views.py": {Data: []byte(src)}}
	spans := PythonRouteSpans(tree, []string{"views.py:1", "views.py:3"})
	if len(spans) != 2 {
		t.Fatalf("missing nested handler: %+v", spans)
	}
	got := PythonKeyWrites(tree, "views.py", []HandlerSpan{spans["views.py:1"], spans["views.py:3"]})
	if !maps.Equal(got, map[int]string{9: "visible"}) {
		t.Fatalf("wrong handler scope: %v", got)
	}
}

func TestPythonKeyWritesBounds(t *testing.T) {
	const view = "api/views.py"
	src := "@app.get('/items')\ndef items():\n" + strings.Repeat("    result['count'] = 1\n", 300)
	tree := fstest.MapFS{
		view:       {Data: []byte(src)},
		"large.py": {Data: []byte(src + strings.Repeat(" ", 1<<20))},
		"alias.py": {Mode: fs.ModeSymlink, Data: []byte(view)},
	}
	span := HandlerSpan{view, "items", 1, 302}
	if got := PythonKeyWrites(tree, view, []HandlerSpan{span}); len(got) != 256 || got[258] != "count" || got[259] != "" {
		t.Fatalf("unexpected number or order of writes: %d", len(got))
	}
	for _, file := range []string{"alias.py", "large.py", "../views.py", "/api/views.py", "bad\\path.py", "views.ts", "missing.py"} {
		if got := PythonKeyWrites(tree, file, []HandlerSpan{{file, "items", 1, 302}}); len(got) != 0 {
			t.Errorf("read unsupported file %q", file)
		}
	}
	for _, spans := range [][]HandlerSpan{
		{{"other.py", "items", 1, 302}},
		{{view, "other", 1, 302}},
		{{view, "items", 1, 2}},
		{span, {view, "other", 1, 302}},
	} {
		if got := PythonKeyWrites(tree, view, spans); len(got) != 0 {
			t.Errorf("reported writes outside a matching span: %+v", spans)
		}
	}
}

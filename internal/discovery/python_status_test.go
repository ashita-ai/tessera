package discovery

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func pythonStatusFixture(t *testing.T, src string) map[string][]HTTPStatusWrite {
	t.Helper()
	tree := fstest.MapFS{"api.py": {Data: []byte(src)}}
	var locations []string
	for i, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(line, "@app.") {
			locations = append(locations, "api.py:"+strconv.Itoa(i+1))
		}
	}
	_, spans, writes := RouteStatusWrites(tree, locations)
	if len(spans) != len(locations) {
		t.Fatalf("lost handlers %v in %s", spans, src)
	}
	return writes
}

func TestPythonStatusEvidence(t *testing.T) {
	writes := pythonStatusFixture(t, `from fastapi import HTTPException as Reject, status as codes
from starlette.status import HTTP_400_BAD_REQUEST as BAD
def busy():
    return Reject(
        codes.HTTP_503_SERVICE_UNAVAILABLE, detail="sensitive"
    )
@app.get("/one")
@app.get("/two")
async def read(order):
    """raise Reject(410)"""
    def late():
        raise Reject(411)
    if not order:
        raise Reject(status_code=BAD, detail=msg(404))
    if missing(order):
        raise Reject(codes.HTTP_404_NOT_FOUND, "sensitive") from err
    if delayed(order):
        raise busy()
    raise Reject(409)
@app.get("/health")
def health():
    return Reject(400)
`)
	want := []HTTPStatusWrite{
		{File: "api.py", Line: 18, Writer: "busy", Status: 503, ConstructedAt: 4},
		{File: "api.py", Line: 14, Writer: "HTTPException", Status: 400},
		{File: "api.py", Line: 16, Writer: "HTTPException", Status: 404},
		{File: "api.py", Line: 19, Writer: "HTTPException", Status: 409},
	}
	if len(writes) != 2 || !slices.Equal(writes["api.py:7"], want) || !slices.Equal(writes["api.py:8"], want) {
		t.Fatal(writes)
	}
}

func TestPythonStatusRequiresKnownBindings(t *testing.T) {
	const src = `from fastapi import HTTPException, status
@app.get("/orders")
def orders():
    raise HTTPException(status.HTTP_404_NOT_FOUND)
`
	if len(pythonStatusFixture(t, src)) != 1 {
		t.Fatal("missing control")
	}
	for _, tc := range [][2]string{
		{"fastapi", "not_fastapi"},
		{"from fastapi import HTTPException, status", ""},
		{"@app", "from other import *\n@app"},
		{"@app", "from other import HTTPException\n@app"},
		{"@app", "HTTPException = make_exception()\n@app"},
		{"@app", "class HTTPException: pass\n@app"},
		{"orders()", "orders(HTTPException)"},
		{"orders()", "orders(status: object)"},
		{"raise", "from elsewhere import status\n    raise"},
		{"raise", "for status in values:\n        raise"},
		{"raise", "status = constants\n    raise"},
		{"raise", "def inner():\n        raise"},
		{"raise", "if (status := load()):\n        raise"},
		{"raise", "with load() as HTTPException:\n        raise"},
		{"raise", "handler ="},
		{"raise", "return"},
		{"raise", "pass # raise"},
		{"raise", "def HTTPException(code): pass\n    raise"},
		{"status.HTTP_404_NOT_FOUND", "status.HTTP_404_UNKNOWN"},
		{"status.HTTP_404_NOT_FOUND", "status.HTTP_404_NOT_FOUND + 1"},
		{"status.HTTP_404_NOT_FOUND", "200"},
		{"status.HTTP_404_NOT_FOUND", "'404'"},
		{"status.HTTP_404_NOT_FOUND", "404 if missing else 503"},
		{"status.HTTP_404_NOT_FOUND", "404, status_code=502"},
		{"status.HTTP_404_NOT_FOUND", "404, **kw"},
		{"status.HTTP_404_NOT_FOUND", "detail=some(404)"},
		{"status.HTTP_404_NOT_FOUND", "code, detail=404"},
		{"_FOUND)", "_FOUND) if cond else Other(409)"},
		{"raise", "other, HTTPException = replacements\n    raise"},
		{"raise", "other = status = replacement\n    raise"},
		{"raise", "status.HTTP_404_NOT_FOUND = 410\n    raise"},
	} {
		if got := pythonStatusFixture(t, strings.Replace(src, tc[0], tc[1], 1)); len(got) > 0 {
			t.Errorf("unexpected write with %q: %v", tc[1], got)
		}
	}
}

func TestPythonStatusFactories(t *testing.T) {
	const src = `from starlette.exceptions import HTTPException
def problem():
    return HTTPException(status_code=503)
@app.get("/book")
def read():
    raise problem()
`
	if len(pythonStatusFixture(t, src)) != 1 {
		t.Fatal("missing control")
	}
	for _, tc := range [][2]string{
		{"def problem", "@other\ndef problem"},
		{"def problem", "async def problem"},
		{"def problem()", "def problem(status=403)"},
		{"return", "check()\n    return"},
		{"return", "if flag:\n        return"},
		{"raise problem()", "raise problem(400)"},
		{"@app", "problem = local\n@app"},
		{"@app", "def problem(): pass\n@app"},
		{"raise", "problem = local\n    raise"},
	} {
		if got := pythonStatusFixture(t, strings.Replace(src, tc[0], tc[1], 1)); len(got) > 0 {
			t.Errorf("unexpected write with %q: %v", tc[1], got)
		}
	}
}

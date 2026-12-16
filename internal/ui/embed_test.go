package ui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func checkHandlerRoutesAndBundles(t *testing.T, handler http.Handler, sub fs.FS) {
	t.Helper()
	get := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != status {
			t.Fatalf("%s: status %d, want %d", path, w.Code, status)
		}
		return w
	}
	root := get("/", 200)
	if root.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(root.Body.String(), `id="root"`) {
		t.Fatal("invalid application shell")
	}
	for _, route := range []string{"/services/orders.api", "/changesets/review", "/audit?entity_id=id"} {
		if w := get(route, 200); w.Body.String() != root.Body.String() || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("invalid fallback for %s", route)
		}
	}
	for _, missing := range []string{"/assets", "/images/", "/assets/stale.js", "/api/v1/no-such-resource", "/.gitignore"} {
		get(missing, 404)
	}
	files, err := fs.Glob(sub, "assets/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("missing application scripts: %v", err)
	}
	for _, file := range files {
		w := get("/"+file, 200)
		if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
			t.Fatalf("unexpected script headers %s %v", file, w.Header())
		}
	}
}

func TestHandlerRoutesAndBundles(t *testing.T) {
	mockFS := fstest.MapFS{
		".gitignore":           {Data: []byte("*\n!.gitignore\n")},
		"index.html":           {Data: []byte(`<!doctype html><div id="root"></div>`)},
		"assets/index-test.js": {Data: []byte(`console.log("tessera");`)},
	}
	checkHandlerRoutesAndBundles(t, newHandler(mockFS), mockFS)
}

func TestHandlerWithoutBuiltUI(t *testing.T) {
	handler := newHandler(fstest.MapFS{
		".gitignore": {Data: []byte("*\n!.gitignore\n")},
	})
	for _, path := range []string{"/", "/.gitignore", "/assets/index.js"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, want %d", path, w.Code, http.StatusServiceUnavailable)
		}
		if w.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(w.Body.String(), "make all") {
			t.Fatalf("%s: unexpected body/headers: %v %q", path, w.Header(), w.Body.String())
		}
	}
}

func TestEmbeddedRoutesAndBundles(t *testing.T) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		t.Fatalf("embedded dist missing: %v", err)
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		if os.Getenv("TESSERA_REQUIRE_UI") == "1" {
			t.Fatalf("TESSERA_REQUIRE_UI=1 but embedded dist/index.html is missing: %v", err)
		}
		t.Skip("embedded UI not built; run make ui to test the compiled bundle")
	}
	checkHandlerRoutesAndBundles(t, Handler(), sub)
}

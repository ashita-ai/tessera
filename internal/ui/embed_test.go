package ui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedRoutesAndBundles(t *testing.T) {
	handler := Handler()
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
	for _, missing := range []string{"/assets", "/images/", "/assets/stale.js", "/api/v1/no-such-resource"} {
		get(missing, 404)
	}
	files, err := fs.Glob(distFS, "dist/assets/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("missing application scripts: %v", err)
	}
	for _, file := range files {
		w := get(strings.TrimPrefix(file, "dist"), 200)
		if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
			t.Fatalf("unexpected script headers %s %v", file, w.Header())
		}
	}
}

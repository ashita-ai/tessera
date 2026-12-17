package discovery_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestRouteResponseMaps(t *testing.T) {
	const src = `package api
import ("net/http"; "encoding/json")
func register(mux *http.ServeMux) {
	mux.HandleFunc("GET /thing", show)
}
func show(w http.ResponseWriter, r *http.Request) {
	reply(w, 200, map[string]any{"title": "private value", "id": 3})
}
`
	const helper = `package api
import ("net/http"; "encoding/json")
func reply(w http.ResponseWriter, code int, data interface{}) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
`
	build := func(handler, writer string) *discovery.AutoDetectResult {
		return markerApps(t, map[string]string{"services/catalog/router.go": handler, "services/catalog/writer.go": writer})
	}
	before := build(src, helper)
	index := discovery.NewRouteIndex(before)
	const call = `reply(w, 200, map[string]any{"title": "private value", "id": 3})`
	for _, tc := range []struct {
		name, from, to string
		removed, gaps  int
	}{
		{"rename", `"title"`, `"name"`, 1, 0},
		{"add", `"title"`, `"extra": 42, "title"`, 0, 0},
		{"direct", call, `json.NewEncoder(w).Encode(map[string]string{"id": "3"})`, 1, 0},
		{"empty", call, `reply(w, http.StatusOK, map[string]any{})`, 2, 0},
		{"computed", `"title"`, "input", 0, 1},
		{"wrong status", call, `reply(w, http.StatusNotFound, map[string]any{"message":"missing"})`, 0, 1},
		{"other writer", call, `reply(buf, 200, map[string]any{})`, 0, 1},
		{"ambiguous", call, `if cond { reply(w, 200, map[string]any{}); return }; ` + call, 0, 1},
		{"duplicate route", "func show", `func second(mux *http.ServeMux){mux.HandleFunc("GET /thing", alternate)}
func show`, 0, 1},
		{"nested", call, `defer func(){ reply(w, 200, map[string]any{}) }()`, 0, 1},
		{"nonliteral", call, `reply(w, 200, object)`, 0, 1},
		{"log", call, `log(map[string]any{}); ` + call, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := build(strings.Replace(src, tc.from, tc.to, 1), helper)
			changes, count := index.ResponseChanges(after)
			var removed []discovery.GoResponseKey
			gaps := 0
			for _, c := range changes {
				removed = append(removed, c.Removed...)
				if c.Unresolved {
					gaps++
				}
			}
			if len(removed) != tc.removed || gaps != tc.gaps || count+gaps != 1 {
				t.Fatalf("changes %+v, compared %d gaps %d", removed, count, gaps)
			}
			if tc.removed == 1 && (removed[0].Field != "title" || removed[0].Location != "services/catalog/router.go:7" || removed[0].Encode != "services/catalog/writer.go:5") {
				t.Fatalf("evidence %+v", removed)
			}
		})
	}
	for _, writer := range []string{strings.Replace(helper, "Encode(data)", "Encode(other)", 1), strings.Replace(helper, "w.WriteHeader(code)", "code = 500; w.WriteHeader(code)", 1)} {
		if got, _ := index.ResponseChanges(build(src, writer)); len(got) != 1 || !got[0].Unresolved || len(got[0].Removed) > 0 {
			t.Errorf("bad writer %+v", got)
		}
	}
}

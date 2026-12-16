package discovery_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestSourceResponseEnvelope(t *testing.T) {
	const writer = `package main
import (
    "net/http"
    "encoding/json"
    model "example.org/catalog/wire"
)
func register(mux *http.ServeMux) {
    mux.Handle("GET /books", auth(http.HandlerFunc(h.books)))
}
func (h *Handlers) books(w http.ResponseWriter, r *http.Request) {
    render(w, r)
}
func render(w http.ResponseWriter, r *http.Request) {
    w.WriteHeader(http.StatusOK)
    json.NewEncoder(w).Encode(model.Page{Items: books, Size: n, Index: i})
}
`
	const model = "package wire\ntype Page struct {\n Items any `json:\"results\"`\n Size int `json:\"page_size,omitempty\"`\n Index int `json:\"page_index\"`\n}\n"
	const spec = `openapi: 3.0.3
info: {title: Books, version: '1'}
paths:
  /books:
    get:
      responses:
        "200":
          description: Page
          content:
            application/json:
              schema:
                type: object
                properties:
                  results:
                    type: object
                    properties:
                      page_size: {type: integer}
                      page_index: {type: integer}
`
	for _, tc := range []struct {
		name, goSrc, structSrc, openapi string
		want                            bool
	}{
		{"moved", writer, model, spec, true},
		{"direct", strings.Replace(writer, "render(w, r)", "json.NewEncoder(w).Encode(&model.Page{Items: books, Size: n, Index: i})", 1), model, spec, true},
		{"correct", writer, model, strings.Replace(spec, "                    properties:\n                      page_size: {type: integer}\n                      page_index:", "                  page_size: {type: integer}\n                  page_index:", 1), false},
		{"coincidence", writer, model, strings.Replace(spec, "page_size", "per_page", 1), false},
		{"custom", writer, model + "func (*Page) MarshalJSON() ([]byte, error) { return nil,nil }", spec, false},
		{"text marshaler", writer, model + "func (Page) MarshalText() ([]byte, error) { return nil,nil }", spec, false},
		{"promoted marshaler", writer, strings.Replace(model, "struct {", "struct { Encoded;", 1) + "type Encoded struct{}; func (Encoded) MarshalJSON() ([]byte, error) {return nil,nil}", spec, false},
		{"wrong status", strings.Replace(writer, "http.StatusOK", "http.StatusBadRequest", 1), model, spec, false},
		{"alternate raw response", strings.Replace(writer, "render(w, r)", "if preview { w.Write(raw); return }; render(w, r)", 1), model, spec, false},
		{"alternate writer", strings.Replace(writer, "render(w, r)", "if preview { other(w); return }; render(w, r)", 1) + "func other(w http.ResponseWriter) { json.NewEncoder(w).Encode(result) }", model, spec, false},
		{"other writer", strings.Replace(writer, "NewEncoder(w)", "NewEncoder(buf)", 1), model, spec, false},
		{"shadowed writer", strings.Replace(writer, "json.NewEncoder", "if w := logBuffer(); w != nil { json.NewEncoder", 1) + "}", model, spec, false},
		{"redirected writer", strings.Replace(writer, "json.NewEncoder", "w = captureWriter(); json.NewEncoder", 1), model, spec, false},
		{"shadowed encoder", strings.Replace(writer, "json.NewEncoder", "json := otherEncoder(); json.NewEncoder", 1), model, spec, false},
		{"shadowed helper", strings.Replace(writer, "render(w, r)", "render := func(w http.ResponseWriter, r *http.Request) {}; render(w, r)", 1), model, spec, false},
		{"imported handler", strings.Replace(writer, "import (", "import (\n h \"example.org/other/routes\"", 1), model, spec, false},
		{"typed handler", strings.Replace(writer, "*http.ServeMux)", "*http.ServeMux, h *Handlers)", 1), model, spec, true},
		{"different receiver", strings.Replace(writer, "*http.ServeMux)", "*http.ServeMux, h *Other)", 1), model, spec, false},
		{"imported receiver", strings.Replace(writer, "*http.ServeMux)", "*http.ServeMux, h *model.Handlers)", 1), model, spec, false},
		{"foreign constructor", strings.Replace(writer, "mux.Handle(", "h := model.NewHandlers(); mux.Handle(", 1), model, spec, false},
		{"local constructor", strings.Replace(writer, "mux.Handle(", "h := NewHandlers(); mux.Handle(", 1) + "func NewHandlers() *Handlers {return &Handlers{}}", model, spec, true},
		{"local constructor for imported receiver", strings.Replace(writer, "mux.Handle(", "h := newController(); mux.Handle(", 1) + "func newController() *model.Handlers {return model.NewHandlers()}", model, spec, false},
		{"ambiguous default", writer, model, strings.Replace(spec, `"200":`, `"200": {description: OK}
        default:`, 1), false},
		{"duplicate handler", writer + "func (p *Other) books(w http.ResponseWriter) {}", model, spec, false},
		{"other module", strings.Replace(writer, "example.org/catalog/wire", "other.example/wire", 1), model, spec, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for file, content := range map[string]string{"go.mod": "module example.org/catalog // primary module\n", "main.go": tc.goSrc, "wire/page.go": tc.structSrc, "api/openapi.yml": tc.openapi} {
				mustWriteFile(t, filepath.Join(root, file), content)
			}
			detected, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(detected.RouteMatches) != 1 {
				t.Fatalf("expected a matched route, got %+v, findings %+v", detected.RouteMatches, detected.ImplementationFindings)
			}
			got := detected.ToScanResponse(false, nil).ImplementationFindings
			if !tc.want {
				if len(got) > 0 {
					t.Fatalf("spurious envelope finding: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Code != "RESPONSE_ENVELOPE_MISMATCH" || got[0].Operation != "GET /books" || !strings.HasPrefix(got[0].Location, "main.go:") || !strings.Contains(got[0].Message, "page_index, page_size") {
				t.Fatalf("missing source evidence: %+v", got)
			}
		})
	}
}

// A single shared name is common in unrelated types. Report it only when
// there is independent evidence against the documented object shape.
func TestSourceResponseSliceEvidence(t *testing.T) {
	const writer = `package main
import (
    "net/http"
    "encoding/json"
)
func register(mux *http.ServeMux) {
    mux.HandleFunc("GET /items", list)
}
func list(w http.ResponseWriter, r *http.Request) {
    rows, err := load()
    rows, err = visible(rows)
    if err != nil { return }
    emit(w, rows, len(rows))
}
func emit(w http.ResponseWriter, body any, count int) {
    json.NewEncoder(w).Encode(Page{Items: body, Count: count})
}
`
	const rows = `package main
type Item struct { Title string }
func load() ([]Item, error) { return nil, nil }
func visible(in []Item) ([]Item, error) { return in, nil }
`
	const model = "package main\ntype Page struct {\n Items any `json:\"payload\"`\n Count int `json:\"count,omitempty\"`\n}\n"
	const spec = `openapi: 3.0.3
info: {title: Library, version: '1'}
paths:
  /items:
    get:
      responses:
        "200":
          description: Page
          content:
            application/json:
              schema:
                type: object
                properties:
                  payload:
                    type: object
                    properties:
                      entries: {type: array, items: {type: object, properties: {title: {type: string}}}}
                      count: {type: integer}
`
	payloadPrefix, _, _ := strings.Cut(spec, "payload:")
	const array = "{type: array, items: {type: object, properties: {count: {type: integer}}}}"
	for _, tc := range []struct {
		name, goSrc, rowsSrc, openapi string
		want                          bool
	}{
		{"slice result", writer, rows, spec, true},
		{"named slice result", writer, strings.ReplaceAll(rows, "([]Item, error)", "(out []Item, err error)"), spec, true},
		{"literal slice", strings.Replace(writer, "emit(w, rows,", "emit(w, []Item{},", 1), rows, spec, true},
		{"unknown source", strings.Replace(writer, "emit(w, rows,", "emit(w, unknown(),", 1), rows, spec, false},
		{"different argument", strings.Replace(writer, "Items: body", "Items: lookup()", 1), rows, spec, false},
		{"local type", strings.Replace(writer, "json.NewEncoder", "type Page struct{ Items any; Count int }; json.NewEncoder", 1), rows, spec, false},
		{"shadowed local function", strings.Replace(writer, "rows, err = visible", "visible := factory(); rows, err = visible", 1), rows, spec, false},
		{"reassigned value", strings.Replace(writer, "emit(w, rows,", "rows = other(); emit(w, rows,", 1), rows, spec, false},
		{"branch overwrite", strings.Replace(writer, "emit(w, rows,", "if flag { rows = other() }; emit(w, rows,", 1), rows, spec, false},
		{"non-slice", writer, strings.ReplaceAll(rows, "[]Item", "map[string]Item"), spec, false},
		{"bytes", writer, strings.ReplaceAll(rows, "[]Item", "[]byte"), spec, false},
		{"array schema", writer, rows, payloadPrefix + "payload: " + array, false},
		{"union allows an array", writer, rows, payloadPrefix + "payload: {oneOf: [" + array + ", {type: object, properties: {count: {type: integer}}}]}", false},
		{"correct count", writer, rows, strings.Replace(spec, "                      count:", "                  count:", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for file, content := range map[string]string{"go.mod": "module example.org/shop", "server.go": tc.goSrc, "rows.go": tc.rowsSrc, "models.go": model, "openapi.yaml": tc.openapi} {
				mustWriteFile(t, filepath.Join(root, file), content)
			}
			scan, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.RouteMatches) != 1 {
				t.Fatalf("expected a matched route, got %+v, findings %+v", scan.RouteMatches, scan.ImplementationFindings)
			}
			got := scan.ImplementationFindings
			if !tc.want {
				if len(got) != 0 {
					t.Fatalf("unexpected result: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Code != "RESPONSE_ENVELOPE_MISMATCH" || got[0].Location != "server.go:16" {
				t.Fatalf("missing evidence: %+v", got)
			}
			for _, want := range []string{"slice", "payload.count", "payload.entries[]", "optional", "server.go:13", "200"} {
				if !strings.Contains(got[0].Message, want) {
					t.Fatalf("missing %q in %q", want, got[0].Message)
				}
			}
		})
	}
}

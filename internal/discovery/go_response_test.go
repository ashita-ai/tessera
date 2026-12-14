package discovery_test

import (
	"github.com/ashita-ai/tessera/internal/discovery"
	"path/filepath"
	"strings"
	"testing"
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
		{"wrong status", strings.Replace(writer, "http.StatusOK", "http.StatusBadRequest", 1), model, spec, false},
		{"other writer", strings.Replace(writer, "NewEncoder(w)", "NewEncoder(buf)", 1), model, spec, false},
		{"duplicate handler", writer + "func (p *Other) books(w http.ResponseWriter) {}", model, spec, false},
		{"other module", strings.Replace(writer, "example.org/catalog/wire", "other.example/wire", 1), model, spec, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for file, content := range map[string]string{"go.mod": "module example.org/catalog\n", "main.go": tc.goSrc, "wire/page.go": tc.structSrc, "api/openapi.yml": tc.openapi} {
				mustWriteFile(t, filepath.Join(root, file), content)
			}
			detected, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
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

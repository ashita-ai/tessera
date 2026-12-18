package discovery_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const responseHandlerSource = `package api
import ("net/http"; "encoding/json"; backend "shop.test/books/backend")
type Server struct { repo *backend.Reader }
func (s *Server) routes(m *http.ServeMux) {
 m.HandleFunc("GET /books/{id}", s.get)
 m.HandleFunc("GET /books", s.list)
}
func (s *Server) get(w http.ResponseWriter, r *http.Request) {
 book, err := s.repo.Get(r.Context())
 if err != nil { http.Error(w,"missing",404); return }
 send(w, http.StatusOK, book)
}
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
 json.NewEncoder(w).Encode(map[string]any{"items":nil})
}
func send(w http.ResponseWriter, code int, v any) {
 w.WriteHeader(code)
 json.NewEncoder(w).Encode(v)
}
`
const responseModelSource = "package backend\ntype Reader struct{}\ntype Book struct {\n Title string `json:\"title\"`\n Author string `json:\"author,omitempty\"`\n Private string `json:\"-\"`\n internal string\n}\n"
const responseLoaderSource = `package backend
import "context"
func (r *Reader) Get(ctx context.Context) (*Book,error) { return &Book{},nil }
`

func bookResponse(t *testing.T, handler, model, loader string) *discovery.AutoDetectResult {
	t.Helper()
	return markerApps(t, map[string]string{
		"services/books/go.mod":           "module shop.test/books\n",
		"services/books/api.go":           handler,
		"services/books/backend/model.go": model,
		"services/books/backend/load.go":  loader,
	})
}

func TestGoResponseStructMethod(t *testing.T) {
	const route = "GET /books/{id}"
	before := bookResponse(t, responseHandlerSource, responseModelSource, responseLoaderSource)
	got := before.GoResponseKeys("books", route)
	want := []discovery.GoResponseKey{
		{Declared: true, Optional: true, Field: "author", Location: "services/books/backend/model.go:5", Encode: "services/books/api.go:18", Writer: "services/books/api.go:11"},
		{Declared: true, Field: "title", Location: "services/books/backend/model.go:4", Encode: "services/books/api.go:18", Writer: "services/books/api.go:11"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("keys %+v, routes %+v", got, before.RouteLocations)
	}
	base := discovery.NewRouteIndex(before)
	for _, tc := range []struct {
		name, from, to    string
		removed, optional int
	}{
		{"rename", "title", "name", 1, 0},
		{"omit empty", "title", "title,omitempty", 0, 1},
		{"omit zero", "title", "title,omitzero", 0, 1},
		{"make required", "author,omitempty", "author", 0, 0},
		{"add", "internal string", "Added int", 0, 0},
		{"ignore", "title", "-", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := bookResponse(t, responseHandlerSource, strings.Replace(responseModelSource, tc.from, tc.to, 1), responseLoaderSource)
			changes, n := base.ResponseChanges(after)
			if n != 2 || len(changes) != tc.removed+tc.optional {
				t.Fatalf("compared %d changes %+v", n, changes)
			}
			if len(changes) > 0 {
				change := changes[0]
				if change.Route != route || change.Unresolved || !change.BaseDeclared || len(change.Removed) != tc.removed || len(change.MadeOptional) != tc.optional {
					t.Fatalf("change %+v", change)
				}
				if tc.optional > 0 && (change.MadeOptional[0].Field != "title" || change.MadeOptional[0].Target != want[1].Location) {
					t.Fatalf("optional %+v", change)
				}
			}
		})
	}
}

func TestGoResponseRejectsUnverifiedStructs(t *testing.T) {
	before := bookResponse(t, responseHandlerSource, responseModelSource, responseLoaderSource)
	base := discovery.NewRouteIndex(before)
	for _, tc := range []struct{ name, from, to string }{
		{"custom json", "type Reader", "func (*Book) MarshalJSON()([]byte,error){return nil,nil}\ntype Reader"},
		{"custom text", "type Reader", "func (Book) MarshalText()([]byte,error){return nil,nil}\ntype Reader"},
		{"duplicate tag", "author,omitempty", "title,omitempty"},
		{"unknown embedding", "internal string", "Other"},
		{"pointer embed", "internal string", "*Reader"},
		{"invalid tag", "author,omitempty", "a?b"},
		{"unresolved result", "(*Book,error)", "(any,error)"},
		{"interface receiver", "repo *backend.Reader", "repo interface{Get(any) (*backend.Book,error)}"},
		{"different receiver", "(r *Reader)", "(r *Other)"},
		{"returned value escapes", "send(w, http.StatusOK, book)", "modify(&book); send(w, http.StatusOK, book)"},
		{"reassigned", "send(w, http.StatusOK, book)", "book = other; send(w, http.StatusOK, book)"},
		{"nested receiver", "book, err := s.repo.Get(r.Context())", "var book any; if shadow!=nil {s:=shadow; book,_=s.repo.Get(r.Context())}; var err error"},
		{"alias method", "type Reader", "type Alias = Book\nfunc (*Alias) MarshalJSON()([]byte,error){return nil,nil}\ntype Reader"},
		{"broken sibling", "type Reader", "type Reader [!"},
		{"malformed loader", "(*Book,error)", "(*Book,,error)"},
		{"receiver alias", "repo *backend.Reader", "repo *unknown.Reader"},
		{"unrelated variable", "s.repo.Get", "other.repo.Get"},
		{"different module", "shop.test/books/backend", "other.test/books/backend"},
		{"wrong status", "http.StatusOK", "http.StatusNotFound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replace := func(s string) string { return strings.Replace(s, tc.from, tc.to, 1) }
			after := bookResponse(t, replace(responseHandlerSource), replace(responseModelSource), replace(responseLoaderSource))
			got, n := base.ResponseChanges(after)
			if n != 1 || len(got) != 1 || !got[0].Unresolved || len(got[0].Removed) > 0 || len(got[0].MadeOptional) > 0 {
				t.Fatalf("compared %d changes %+v", n, got)
			}
		})
	}
}

func TestGoResponseLocalAndEmbeddedValues(t *testing.T) {
	const get = `book, err := s.repo.Get(r.Context())
 if err != nil { http.Error(w,"missing",404); return }
 send(w, http.StatusOK, book)`
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"local map", `obj:=map[string]any{"id":42}; send(w,200,obj)`, 1},
		{"local map mutated", `obj:=map[string]any{"id":42};delete(obj,"id");send(w,200,obj)`, 0},
		{"local map alias escapes", `obj:=map[string]any{"id":42};x:=obj;delete(x,"id");send(w,200,obj)`, 0},
		{"named literal", `send(w,200,&backend.Book{})`, 2},
		{"direct encoder", `json.NewEncoder(w).Encode(backend.Book{})`, 2},
		{"embedded", `send(w,200,struct {backend.Book; Count int}{})`, 3},
		{"ambiguous embed", "send(w,200,struct {backend.Book; Other int `json:\"title\"`}{})", 0},
		{"embedded pointer", `send(w,200,struct {*backend.Book; Count int}{})`, 0},
		{"anonymous", `send(w,200,struct {Title string}{})`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bookResponse(t, strings.Replace(responseHandlerSource, get, tc.body, 1), responseModelSource, responseLoaderSource)
			keys := got.GoResponseKeys("books", "GET /books/{id}")
			if len(keys) != tc.count {
				t.Fatalf("got %+v", keys)
			}
		})
	}
}

package discovery

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestGoErrorBranch(t *testing.T) {
	tree := fstest.MapFS{
		"routes.go": {Data: []byte(`package service
import "net/http"
func register(m *http.ServeMux) {
 m.HandleFunc("POST /orders", create)
 m.HandleFunc("DELETE /orders", cancel(db))
 m.HandleFunc("GET /orders", list)
}
`)},
		"handlers.go": {Data: []byte(`package service
import (
    std "net/http"
    errs "errors"
    "shop/ordering"
)
//line ignore.go:55
func create(w std.ResponseWriter,r *std.Request) {
    err:=save()
    switch {
    case errs.Is(err, ordering.ErrClosed):
        writeError(w,std.StatusConflict,"private-code","private-message")
        return
    case errs.Is(err, ordering.ErrOther), errs.Is(err, ordering.ErrClosed):
        w.WriteHeader(401)
        return
    }
}
func cancel(db DB) std.HandlerFunc {
 return func(w std.ResponseWriter,r *std.Request) {
    if err:=check();errs.Is(err, ordering.ErrPaid) {
        std.Error(w,"private-message",423)
        return
    }
    if errs.Is(err, ErrLocal) {
        w.WriteHeader(403)
        return
    }
 }
}
func list(w std.ResponseWriter,r *std.Request) {}
`)},
	}
	spans, checks := GoRouteChecks(tree, []string{"routes.go:4", "routes.go:5", "routes.go:6"})
	if len(spans) != 3 || len(checks) != 3 || len(checks["routes.go:6"].Branches) != 0 {
		t.Fatalf("checks %+v", checks)
	}
	if want := []GoErrorBranch{{"ordering.ErrClosed", 409, "writeError", 11, 12}}; !reflect.DeepEqual(checks["routes.go:4"].Branches, want) {
		t.Fatalf("create %+v", checks)
	}
	if want := []GoErrorBranch{{"ordering.ErrPaid", 423, "http.Error", 21, 22}, {"ErrLocal", 403, "WriteHeader", 25, 26}}; !reflect.DeepEqual(checks["routes.go:5"].Branches, want) {
		t.Fatalf("cancel %+v", checks)
	}
	data, _ := json.Marshal(checks)
	if strings.Contains(string(data), "private") || strings.Contains(string(data), "ignore.go") {
		t.Fatal("retained values")
	}
}

func TestGoErrorBranchAbstains(t *testing.T) {
	for _, body := range []string{
		`if errors.Is(err, other.ErrBad) {w.WriteHeader(409)}`,
		`if !errors.Is(err, other.ErrBad) {w.WriteHeader(409); return}`,
		`if errors.Is(err,other.ErrBad) {otherWriter.WriteHeader(409);return}`,
		`if errors.Is(err,other.ErrBad) {w.WriteHeader(200);return}`,
		`if errors.Is(err,other.ErrBad) {w.WriteHeader(status);return}`,
		`if errors.Is(err,other.ErrBad) {writeError(w,custom.StatusConflict,"private");return}`,
		`errors:=mock; if errors.Is(err,other.ErrBad) {w.WriteHeader(409);return}`,
		`writeError:=logger; if errors.Is(err,other.ErrBad) {writeError(w,409);return}`,
		`defer func(){ if errors.Is(err,other.ErrBad) { w.WriteHeader(409);return } }()`,
	} {
		tree := fstest.MapFS{"api.go": {Data: []byte(`package api
import("net/http";"errors";"x/other")
func setup() {http.HandleFunc("GET /", list)}
func list(w http.ResponseWriter, r *http.Request) {` + body + `}`)}}
		_, checks := GoRouteChecks(tree, []string{"api.go:3"})
		if len(checks) != 1 || len(checks["api.go:3"].Branches) != 0 {
			t.Errorf("%s: %+v", body, checks)
		}
	}
}

func TestExplicitPathBindings(t *testing.T) {
	const pre = `package api
import(t "net/http/httptest";h "net/http")
func TestOne() {
    req:=t.NewRequest(h.MethodPut,"/accounts/123/books/abc",nil)
    req.SetPathValue("id","123")
    req.SetPathValue("book","abc")
}
`
	for _, pair := range [][2]string{{"", ""}, {"t.NewRequest", "mock.NewRequest"}, {"req.SetPathValue", "other.SetPathValue"}, {`"123"`, `"124"`}, {"/123/books", "/abc/books"}, {`"id","123"`, `"book","123"`}, {"h.MethodPut", "other.MethodPut"}, {"abc\",nil", "abc?key=x\",nil"}} {
		input := strings.Replace(pre, pair[0], pair[1], 1)
		var keys []string
		goPathValueTests([]byte(input), func(key string, line int, basis, role string) {
			if line != 4 || basis != "path_value" || role != "request_constructor" {
				t.Fatal("wrong site")
			}
			keys = append(keys, key)
		})
		if input == pre && strings.Join(keys, ",") != "PUT /accounts/{id}/books/{book}" || input != pre && len(keys) > 0 {
			t.Errorf("edit %v: %v", pair, keys)
		}
	}
}

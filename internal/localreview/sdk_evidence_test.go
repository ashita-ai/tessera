package localreview

import (
	"fmt"
	"slices"
	"testing"
)

func TestPossibleSDKRequests(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: catalog\n")
	p.write("main.go", `package api
import "net/http"
func routes(mux *http.ServeMux){
 mux.HandleFunc("PATCH /books/{book}",update)
 mux.HandleFunc("GET /books/{book}",show)
}`)
	p.write("sdk/client.go", `package library
import "net/http"
type Client struct { BaseURL string }
func (c *Client) Update(id string) {
 http.NewRequest("PATCH",c.BaseURL+"/books/"+id,nil)
}`)
	const src = `class Book%dClient:
    def update(self, isbn):
        return self._patch(f"/books/{isbn}", {})
    def _patch(self, path, data):
        return self._client.patch(f"{self.base_url}{path}", json=data)
`
	for i := range 6 {
		p.write(fmt.Sprintf("sdk/reader%d.py", i), fmt.Sprintf(src, i))
	}
	p.write("sdk/demo@private.py", fmt.Sprintf(src, 7))
	p.write("sdk/ui.ts", "class BookClient {\n async update(isbn: string){return this.patch<Book>(`/books/\x24{isbn}`, {})}\n private async patch<T>(path: string, data: any){return fetch(`\x24{this.baseUrl}\x24{path}`, {method:'PATCH', body:data})}\n}")
	p.save()
	p.write("note.txt", "change")
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "", head, false, true)
	if err != nil {
		t.Fatal(err)
	}
	overview := readContext(t, project, "", 10)
	if overview.Coverage.CallerLinks != 0 {
		t.Fatal(overview)
	}
	for _, r := range overview.Results {
		if r.SDKRequests != nil {
			t.Fatal("expanded overview")
		}
	}
	for _, q := range []string{"book5client.update", "sdk/reader5.py:3"} {
		found := readContext(t, project, q, 5)
		if found.TotalMatches != 1 || found.Results[0].SDKRequests == nil || found.Results[0].SDKRequests.Sites[0].File != "sdk/reader5.py" || !slices.Contains(found.Unknowns, requestNote) {
			t.Fatalf("%s: %+v", q, found)
		}
	}
	if r := readContext(t, project, "GET /books", 5); r.TotalMatches != 1 || r.Results[0].SDKRequests != nil {
		t.Fatal(r)
	}
	for _, site := range []struct {
		file string
		line int
	}{{"sdk/reader5.py", 2}, {"sdk/reader5.py", 3}, {"sdk/client.go", 5}, {"sdk/ui.ts", 2}} {
		r, err := project.impactAt(t.Context(), head, site.file, site.line, 5, 0)
		if err != nil || r.Total != 1 {
			t.Fatalf("%+v: %+v %v", site, r, err)
		}
		h := r.Results[0]
		if h.Operation != "PATCH /books/{book}" || len(h.Calls) != 0 || !slices.Equal(h.MatchedBy, []string{"possible_sdk_request"}) || h.SDKRequests == nil || h.SDKRequests.Omitted != 4 || len(h.SDKRequests.Sites) != 4 || h.SDKRequests.Sites[0].File != site.file || !slices.Contains(r.Unknowns, requestNote) {
			t.Fatalf("%+v: %+v requests %+v", site, h, h.SDKRequests)
		}
	}
	if r, err := project.impactAt(t.Context(), head, "sdk/reader5.py", 5, 5, 0); err != nil || r.Total != 0 {
		t.Fatalf("shared transport line: %+v %v", r, err)
	}
}

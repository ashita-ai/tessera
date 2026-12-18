package localreview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestRemovedRouteBaseSDK(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: catalog\n")
	const serve = `package api
import "net/http"
func routes(mux *http.ServeMux){
 mux.HandleFunc("GET /books/{book}",show)
 %s
}`
	p.write("main.go", fmt.Sprintf(serve, `mux.HandleFunc("PATCH /books/{book}", update)`))
	const client = `package library
import "net/http"
type Client struct { BaseURL string }
func (c *Client) Show(id string) {
 http.NewRequest("GET",c.BaseURL+"/books/"+id,nil)
}
%s`
	old := ""
	for i := range 6 {
		old += fmt.Sprintf("func (c *Client) Update%d(id string) {\n http.NewRequest(\"PATCH\",c.BaseURL+\"/books/\"+id,nil)\n}\n", i)
	}
	p.write("sdk/client.go", fmt.Sprintf(client, old))
	p.write("sdk/private@client.go", fmt.Sprintf(client, old))
	base := p.save()
	p.write("main.go", fmt.Sprintf(serve, ""))
	p.write("sdk/client.go", fmt.Sprintf(client, ""))
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, base, head, false, true)
	if err != nil {
		t.Fatal(err)
	}
	review := func(req mcp.ReviewRequest) Brief {
		v, err := project.Review(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return v.(Brief)
	}
	b := review(mcp.ReviewRequest{Limit: 5})
	if len(b.Findings) != 1 || b.Findings[0].Rule != "REGISTRATION_MISSING" || b.Gate != "pass" {
		t.Fatalf("review %+v", b)
	}
	f := b.Findings[0]
	if f.priority != advisory || f.More != 3 || len(f.Evidence) != 3 {
		t.Fatalf("unexpected ranking or count: %+v", f)
	}
	page := review(mcp.ReviewRequest{Limit: 3, Offset: 3, FindingID: f.ID, ExpectedReview: b.ReviewID})
	rows := append(f.Evidence, page.Findings[0].Evidence...)
	if len(rows) != 6 {
		t.Fatal(rows)
	}
	for i, row := range rows {
		if row.Kind != "possible_sdk_request" || row.Base != fmt.Sprintf("sdk/client.go:%d", 8+3*i) || !strings.Contains(row.Symbol, fmt.Sprintf("Update%d", i)) || row.Consumer != "" || row.Call != "" {
			t.Fatal(row)
		}
	}
	for _, tests := range []bool{false, true} {
		out, err := project.Repair(t.Context(), mcp.RepairRequest{Tests: tests, FindingID: f.ID})
		if err != nil {
			t.Fatal(err)
		}
		task := out.(RepairReport).Tasks[0]
		if task.Consumer != "" || task.Caller != "" || (task.BaseSDK != nil) != tests || !strings.Contains(task.Test, "base SDK") {
			t.Fatal(task)
		}
		if tests && (len(task.BaseSDK.Sites) != 4 || task.BaseSDK.Omitted != 2) {
			t.Fatal(task.BaseSDK)
		}
	}
}

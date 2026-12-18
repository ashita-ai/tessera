package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestNewSDKRoute(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: catalog\n")
	const server = "main.go"
	const sdk = "sdk/client.go"
	const before = `package api
import "net/http"
func register(mux *http.ServeMux) {
 mux.HandleFunc("GET /books/{id}", show)
`
	const client = `package catalog
import "net/http"
type Client struct { BaseURL string }
func (c *Client) Get(id string) {
 http.NewRequest("GET", c.BaseURL+"/books/"+id, nil)
}
func (c *Client) Prior(id string) {
 http.NewRequest("PATCH", c.BaseURL+"/books/"+id, nil)
}
`
	const patch = `func (c *Client) Patch(id string) {
 http.NewRequest("PATCH", c.BaseURL+"/books/"+id, nil)
}
`
	p.write(server, before+"}")
	p.write(sdk, client)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	p.write(server, before+" mux.HandleFunc(\"PATCH /books/{id}\", update)\n}")
	p.write(sdk, "// shifted\n"+client)
	if b := runPreflight(t, project, mcp.PreflightRequest{}).Review; b.Coverage.NewSDKRoutes != 0 || b.Total != 0 {
		t.Fatalf("unchanged SDK request: %+v", b)
	}
	p.write(sdk, client+patch)
	b := runPreflight(t, project, mcp.PreflightRequest{Freeze: true}).Review
	if b.Coverage.NewSDKRoutes != 1 || b.Coverage.NewCalls != 0 || b.Total != 1 || b.Gate != "pass" {
		t.Fatalf("advisory: %+v", b)
	}
	f := b.Findings[0]
	if f.Rule != "NEW_SDK_ROUTE" || f.Path != server+":5" || f.Operation != "PATCH /books/{id}" || len(f.Evidence) != 1 || f.Evidence[0].Target != sdk+":11" || f.Evidence[0].Consumer != "" || f.Evidence[0].Call != "" {
		t.Fatal(f)
	}
	for line, want := range map[int]int{5: 0, 11: 1} {
		got := runPreflight(t, project, mcp.PreflightRequest{File: sdk, Line: line})
		if got.MatchedReview.MatchedTotal != want {
			t.Fatalf("line %d: %+v", line, got.MatchedReview)
		}
	}
	for _, mode := range []string{"any", "breaking"} {
		out, err := project.Watch(t.Context(), mcp.WatchRequest{Service: "catalog", Operation: "PATCH /books/{id}", ControlOperation: "GET /books/{id}", ExpectedBase: base, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		w := out.(AgentWatchReport)
		if w.Control.Status != "unchanged" || len(w.Target.Calls) != 0 || mode == "breaking" && w.Target.Signal != "none" || mode == "any" && (w.Target.Signal != "new_registration" || !strings.Contains(w.NextAction, "updated SDK")) {
			t.Fatal(w)
		}
	}
	out, err := project.Repair(t.Context(), mcp.RepairRequest{Tests: true, FindingID: f.ID})
	if err != nil {
		t.Fatal(err)
	}
	task := out.(RepairReport).Tasks[0]
	if task.Order != "provider_first" || task.BaseSDK != nil || task.TargetSDK == nil || len(task.TargetSDK.Sites) != 1 || task.Caller != "" || task.Consumer != "" {
		t.Fatal(task)
	}
	p.save()
	clean, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, clean, mcp.PreflightRequest{}).RecentHistory
	if h == nil || len(h.Entries) != 1 || h.Entries[0].NewSDKRoutes != 1 || h.Entries[0].NewCalls != 0 || h.Entries[0].Example.FindingID != f.ID {
		t.Fatalf("history %+v", h)
	}
}

func TestNewSDKRouteWithContract(t *testing.T) {
	const spec = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /books:
    get:
      responses:
        "200": {description: list}
`
	const extra = `    post:
      responses:
        "201": {description: created}
`
	for _, declared := range []bool{false, true} {
		p := newRangeFixture(t)
		p.write("tessera.yaml", "service: catalog\n")
		const server = "router.get('/books', list)\n"
		p.write("server.ts", server)
		p.write("sdk/client.go", "package catalog\n")
		if declared {
			p.write("openapi.yaml", spec+extra)
		} else {
			p.write("openapi.yaml", spec)
		}
		base := p.save()
		p.write("openapi.yaml", spec+extra)
		p.write("server.ts", server+"router.post('/books', create)\n")
		p.write("sdk/client.go", `package catalog
import "net/http"
type Client struct { BaseURL string }
func (c *Client) Create() {
 http.NewRequest("POST", c.BaseURL+"/books", nil)
}`)
		head := p.save()
		project, err := NewProject(t.Context(), p.dir, base, head, true, true)
		if err != nil {
			t.Fatal(err)
		}
		b := runPreflight(t, project, mcp.PreflightRequest{}).Review
		if b.Gate != "pass" || b.Coverage.NewCalls != 0 {
			t.Fatalf("declared %v: %+v", declared, b)
		}
		if declared {
			if b.Coverage.NewSDKRoutes != 0 {
				t.Fatal(b)
			}
			continue
		}
		if b.Coverage.NewSDKRoutes != 1 || b.Coverage.ContractsCompared != 1 {
			t.Fatal(b)
		}
		out, err := project.Watch(t.Context(), mcp.WatchRequest{Service: "catalog", Operation: "POST /books", ControlOperation: "GET /books", Mode: "any", ExpectedBase: base})
		if err != nil {
			t.Fatal(err)
		}
		w := out.(AgentWatchReport)
		if w.Control.Status != "unchanged" || len(w.Target.Calls) > 0 || !strings.Contains(strings.Join(w.Target.Reasons, " "), "NEW_SDK_ROUTE") {
			t.Fatal(w)
		}
	}
}

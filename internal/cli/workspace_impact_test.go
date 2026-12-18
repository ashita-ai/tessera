package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestAgentWorkspaceTrace(t *testing.T) {
	client, spec := "../../testdata/storefront", "../../testdata/specs/catalog.yaml"
	for _, tc := range []struct {
		paths       []string
		file        string
		line, calls int
	}{
		{[]string{client, spec}, "storefront/client.ts", 2, 1},
		{[]string{spec, client}, "catalog/catalog.yaml", 7, 1},
		{[]string{spec}, "catalog/catalog.yaml", 7, 0},
	} {
		args := []string{"mcp"}
		for _, p := range tc.paths {
			args = append(args, "--local", p)
		}
		cmd := NewRootCmd()
		cmd.SetArgs(args)
		var in, out bytes.Buffer
		fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
		fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_context","arguments":{"query":"GET /books"}}}`)
		fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_impact","arguments":{"file":%q,"line":%d}}}`+"\n", tc.file, tc.line)
		for i, tool := range []string{"tessera_review", "tessera_history", "tessera_watch"} {
			fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{}}}`+"\n", i+5, tool)
		}
		cmd.SetIn(&in)
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(&out)
		var init struct{ Result struct{ Instructions string } }
		if err := dec.Decode(&init); err != nil || !strings.Contains(init.Result.Instructions, "workspace") || strings.Contains(init.Result.Instructions, "tessera_review") {
			t.Fatalf("%+v %v", init, err)
		}
		var tools, ctx, result localReply
		for _, reply := range []*localReply{&tools, &ctx, &result} {
			if err := dec.Decode(reply); err != nil || reply.Result.Failed {
				t.Fatalf("response: %+v %v", reply, err)
			}
		}
		if listed := tools.Result.Tools; len(listed) != 4 || listed[3].Name != "tessera_plan" || !listed[3].Annotations["readOnlyHint"] || listed[0].Name != "tessera_preflight" || listed[1].Name != "tessera_context" || listed[2].Name != "tessera_impact" || !listed[0].Annotations["readOnlyHint"] || !listed[2].Annotations["readOnlyHint"] {
			t.Fatal(listed)
		}
		var search localreview.CheckoutContext
		if err := json.Unmarshal(ctx.Result.Structured, &search); err != nil || search.Scope != "workspace" || search.TotalMatches != 1 || search.Results[0].SpecPath != "catalog/catalog.yaml" || strings.Contains(search.NextAction, "watch") {
			t.Fatalf("context %s %v", ctx.Result.Structured, err)
		}
		trace := impactReply(t, result)
		if trace.Scope != "workspace" || trace.Commit != "" || trace.Total != 1 || trace.Status != "located" || strings.Contains(trace.NextAction, "watch") {
			t.Fatalf("trace %+v", trace)
		}
		hit := trace.Results[0]
		if hit.Operation != "GET /books" || hit.Watch != nil || len(hit.Calls) != tc.calls || len(hit.Specs) != 1 || hit.Specs[0].Path != "catalog/catalog.yaml" || tc.calls == 1 && hit.Calls[0].Location != "storefront/client.ts:2" {
			t.Fatalf("trace %s", result.Result.Structured)
		}
		for i := 0; i < 3; i++ {
			var rejected struct{ Error struct{ Code int } }
			if err := dec.Decode(&rejected); err != nil || rejected.Error.Code != -32602 {
				t.Fatalf("unexpected comparison response %+v %v", rejected, err)
			}
		}
	}
	for _, args := range [][]string{{"--local", client, "--local", spec, "--head", "HEAD"}, {"--local", spec, "--base", "HEAD"}, {"--local", "https://example.org/repo"}, {"--local", spec, "--local", spec}, {"--local", spec, "--local", "../../testdata/specs"}} {
		if _, err := runCLI(t, append([]string{"mcp"}, args...)...); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestExploreSourceWithoutBaseline(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("services/catalog/one.yaml", callerSpec)
	p.write("services/web/client.ts", "fetch('/books/5')")
	h := localExploreHandler(impactHost, http.NotFoundHandler(), []byte("{}"), localSessionHandler(p.dir, "", "", "current"))
	check := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, impactRequest(`{"file":"services/web/client.ts","line":1}`))
		var r localreview.ImpactReport
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || w.Code != 200 || r.Total != want || strings.Contains(w.Body.String(), "watch_arguments") || strings.Contains(r.NextAction, "tessera_watch") {
			t.Fatalf("trace %d %s", w.Code, w.Body.String())
		}
	}
	check(1)
	p.write("services/web/client.ts", "fetch('/new')")
	check(0)
	for _, op := range []string{"review", "review?freeze=true", "watches", "history"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+impactHost+"/api/v1/explore/"+op, nil)
		req.Header.Set("X-Tessera-Session", "current")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 404 {
			t.Fatalf("unexpected %s result %d", op, w.Code)
		}
	}
}

func TestWorkspaceScanTracksOnlySelectedFile(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("specs/catalog.yaml", callerSpec)
	p.write("specs/other.yaml", callerSpec)
	selected := filepath.Join(p.dir, "specs/catalog.yaml")
	ws, err := discovery.OpenWorkspace([]string{selected})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	project := localreview.NewWorkspaceProject(ws)
	check := func(file string, found bool) {
		t.Helper()
		v, err := project.Impact(t.Context(), file, 0, 5, 0)
		if err != nil {
			t.Fatal(err)
		}
		r := v.(localreview.ImpactReport)
		if (r.Total > 0) != found {
			t.Fatalf("unexpected results %s %+v", file, r)
		}
	}
	check("catalog/catalog.yaml", true)
	check("catalog/other.yaml", false)
	p.write("specs/replacement", strings.ReplaceAll(callerSpec, "books", "editions"))
	if err := os.Rename(filepath.Join(p.dir, "specs/replacement"), selected); err != nil {
		t.Fatal(err)
	}
	ctxRes, err := project.Context(t.Context(), "editions", 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := ctxRes.(localreview.CheckoutContext)
	if r.TotalMatches < 1 {
		t.Fatalf("edit not visible: %+v", r)
	}
	if err := os.Remove(selected); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(selected, 0700); err != nil {
		t.Fatal(err)
	}
	p.write("specs/catalog.yaml/other.yaml", callerSpec)
	if _, err := project.Impact(t.Context(), "catalog/other.yaml", 0, 5, 0); err == nil || strings.Contains(err.Error(), p.dir) {
		t.Fatalf("unexpected replacement result %v", err)
	}
}

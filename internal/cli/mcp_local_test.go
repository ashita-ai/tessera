package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
	"github.com/ashita-ai/tessera/internal/mcp"
)

type localReply struct {
	ID     int `json:"id"`
	Result struct {
		Tools []struct {
			Name        string          `json:"name"`
			Annotations map[string]bool `json:"annotations"`
		} `json:"tools"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		Failed     bool            `json:"isError"`
	} `json:"result"`
}

func localSession(t *testing.T, dir string, calls []string, flags ...string) []localReply {
	t.Helper()
	return sessionWithTools(t, []string{"tessera_preflight", "tessera_context", "tessera_review", "tessera_history", "tessera_watch", "tessera_impact", "tessera_repair", "tessera_plan"}, dir, calls, flags...)
}

func sessionWithTools(t *testing.T, expected []string, dir string, calls []string, flags ...string) []localReply {
	t.Helper()
	cmd := NewRootCmd()
	var in, out bytes.Buffer
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":0,"method":"tools/list"}`)
	for i, call := range calls {
		fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`+"\n", i+1, call)
	}
	cmd.SetArgs(append([]string{"mcp", "--local", dir}, flags...))
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	replies := make([]localReply, len(calls)+1)
	decoder := json.NewDecoder(&out)
	for i := range replies {
		r := &replies[i]
		if err := decoder.Decode(r); err != nil || r.ID != i {
			t.Fatalf("response %d: %+v %v", i, r, err)
		}
		if i > 0 && !r.Result.Failed && (len(r.Result.Content) != 1 || string(r.Result.Structured) != r.Result.Content[0].Text) {
			t.Fatalf("missing or inconsistent structured output %+v", r)
		}
	}
	if decoder.More() {
		t.Fatal("unexpected output on stdio")
	}
	tools := replies[0].Result.Tools
	if len(tools) != len(expected) {
		t.Fatalf("unexpected tool count %v", tools)
	}
	for i, name := range expected {
		if name != tools[i].Name || !tools[i].Annotations["readOnlyHint"] {
			t.Fatalf("wrong tool %+v", tools[i])
		}
	}
	return replies[1:]
}

func TestLocalAgentFlow(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(t.TempDir())
	t.Setenv("DATABASE_URL", "broken://unused")
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write("services/reader/calls.ts", "fetch('/books/42')\n")
	p.write("services/editor/calls.ts", "fetch('/books/42',{method:'DELETE'})\n")
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	head := p.save()
	p.write("services/catalog/openapi.yaml", callerSpec)
	before := p.git("status", "--porcelain")
	selectHead := fmt.Sprintf(`{"name":"tessera_review","arguments":{"commit":%q}}`, head)
	calls := []string{
		`{"name":"tessera_context","arguments":{"query":"GET /books","limit":1}}`,
		`{"name":"tessera_review"}`, selectHead, `{"name":"tessera_history","arguments":{"limit":1}}`, selectHead,
		`{"name":"tessera_review","arguments":{"commit":"HEAD"}}`,
		`{"name":"tessera_context","arguments":{"path":".."}}`,
		`{"name":"tessera_history","arguments":{"limit":0}}`,
		`{"name":"tessera_review","arguments":{"offset":-1}}`,
	}
	got := localSession(t, p.dir, calls)
	for i, r := range got {
		if r.Result.Failed != (i == 2 || i >= 5) {
			t.Fatalf("call %d %+v", i, r)
		}
	}
	if !strings.Contains(string(got[0].Result.Structured), "services/reader/calls.ts:1") {
		t.Fatalf("missing context: %s", got[0].Result.Structured)
	}
	var list struct {
		History localreview.History `json:"history"`
	}
	if err := json.Unmarshal(got[3].Result.Structured, &list); err != nil || len(list.History.Entries) != 1 || list.History.Entries[0].Head != head {
		t.Fatalf("history omitted breaking pair: %+v, %v", list, err)
	}
	var working, review localreview.Brief
	if err := json.Unmarshal(got[1].Result.Structured, &working); err != nil || working.Base != head || working.Status != "no_findings" {
		t.Fatalf("working: %+v %v", working, err)
	}
	if err := json.Unmarshal(got[4].Result.Structured, &review); err != nil || review.Base != base || review.Head != head || review.Status != "breaking" || review.Gate != "fail" || len(review.Findings) != 1 {
		t.Fatalf("history: %+v %v", review, err)
	}
	example := list.History.Entries[0].Example
	if first := review.Findings[0]; example.FindingID == "" || example.FindingID != first.ID || example.Rule != first.Rule || example.Operation != first.Operation {
		t.Fatalf("history example does not match full review: %+v, %+v", example, first)
	}
	evidence := review.Findings[0].Evidence
	if len(evidence) != 1 || evidence[0].Consumer != "reader" {
		t.Fatalf("misattributed callers %+v", evidence)
	}
	pinned := localSession(t, p.dir, calls[1:2], "--head", head)
	out, err := runCLI(t, "review", p.dir, "--head", head, "-f", "brief")
	if !errors.Is(err, ErrBreaking) || string(pinned[0].Result.Structured) != strings.TrimSpace(out) {
		t.Fatalf("CLI and MCP disagree: %s %s %v", out, pinned[0].Result.Structured, err)
	}
	// Only the watch selector differs. History can select its listed
	// commit, while --head must assert the configured target.
	var configured localreview.Brief
	if err := json.Unmarshal(pinned[0].Result.Structured, &configured); err != nil || len(configured.Findings) != 1 {
		t.Fatalf("configured review %+v %v", configured, err)
	}
	selected, fixed := review.Findings[0].Watch, configured.Findings[0].Watch
	if selected == nil || fixed == nil || selected.Commit != head || selected.ExpectedHead != "" || fixed.ExpectedHead != head || fixed.Commit != "" {
		t.Fatalf("history and configured selectors: %+v %+v", selected, fixed)
	}
	selected.Commit, fixed.ExpectedHead = "", ""
	if !reflect.DeepEqual(review, configured) {
		t.Fatal("history and configured comparisons disagree")
	}
	if p.git("status", "--porcelain") != before {
		t.Fatal("checkout changed")
	}
	if _, err := os.Stat("tessera.db"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a database")
	}
}

func TestLocalMCPDirectoryOnly(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "shop.graphql")
	if err := os.WriteFile(file, []byte("type Query { product: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	got := sessionWithTools(t, []string{"tessera_preflight", "tessera_context", "tessera_impact", "tessera_plan"}, dir, []string{`{"name":"tessera_context"}`, `{"name":"tessera_impact","arguments":{"file":"shop.graphql"}}`})
	r := impactReply(t, got[1])
	if got[0].Result.Failed || r.Total != 1 || r.Results[0].Watch != nil || strings.Contains(r.NextAction, "tessera_watch") {
		t.Fatalf("no git %+v", got)
	}
	for _, args := range [][]string{{"--local", ""}, {"--local", file, "--head", "HEAD"}, {"--local", dir, "--db", "sqlite://ignored"}, {"--head", "HEAD"}, {"--base", "HEAD"}, {"--local", dir, "--head", ""}, {"--local", dir, "--base", ""}} {
		if _, err := runCLI(t, append([]string{"mcp"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestBriefPages(t *testing.T) {
	p := newRangeFixture(t)
	p.write("catalog/openapi.yaml", callerSpec)
	for i := 0; i < 5; i++ {
		p.write(fmt.Sprintf("services/app%d/call.ts", i), "fetch('/books/42')\n")
	}
	p.save()
	p.write("catalog/openapi.yaml", strings.ReplaceAll(callerSpec, "    get: {}\n", ""))
	read := func(args ...string) localreview.Brief {
		t.Helper()
		out, err := runCLI(t, append([]string{"review", p.dir, "-f", "brief", "--limit", "1"}, args...)...)
		var b localreview.Brief
		if !errors.Is(err, ErrBreaking) || json.Unmarshal([]byte(out), &b) != nil || len(b.Findings) != 1 || b.Gate != "fail" {
			t.Fatalf("brief: %s %v", out, err)
		}
		return b
	}
	a := read()
	first := a.Findings[0]
	if a.Total != 2 || a.Next != 1 || a.Omitted != 1 || len(first.Evidence) != 3 || first.More != 2 {
		t.Fatalf("first page %+v", a)
	}
	b := read("--offset", "1")
	if b.Next != 0 || b.Findings[0].ID == first.ID || len(b.Findings[0].Evidence) != 0 || !reflect.DeepEqual(a.Coverage, b.Coverage) {
		t.Fatalf("page two %+v", b)
	}
	c := read("--finding", first.ID, "--offset", "3")
	if c.Next != 4 || len(c.Findings[0].Evidence) != 1 || c.Findings[0].Evidence[0].Consumer != "app3" {
		t.Fatalf("detail %+v", c)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "21"}, {"--offset", "-1"}, {"--finding", "unlisted"}} {
		if _, err := runCLI(t, append([]string{"review", p.dir, "-f", "brief"}, args...)...); err == nil || errors.Is(err, ErrBreaking) {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestBriefCanOmitSourceScans(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api/spec.graphql", "type Query { title: String, id: ID }")
	p.save()
	p.write("api/spec.graphql", "type Query { id: ID }")
	out, err := runCLI(t, "review", p.dir, "-f", "brief", "--routes=false", "--callers=false")
	var b localreview.Brief
	if !errors.Is(err, ErrBreaking) || json.Unmarshal([]byte(out), &b) != nil || b.Coverage.Routes != "not_requested" || b.Coverage.Callers != "not_requested" {
		t.Fatalf("unexpected scan %s %v", out, err)
	}
}

func TestLocalFreeze(t *testing.T) {
	p := newRangeFixture(t)
	const route = "services/shop/router.ts"
	p.write(route, "router.get('/books', list)\n")
	base := p.save()
	p.write(route, "router.get('/catalog', list)\n")
	got := localSession(t, p.dir, []string{
		`{"name":"tessera_review","arguments":{"freeze":true}}`,
		`{"name":"tessera_review","arguments":{"freeze":"true"}}`,
		`{"name":"tessera_review"}`,
	})
	out, err := runCLI(t, "review", p.dir, "--freeze", "-f", "brief")
	if err == nil || got[0].Result.Failed || string(got[0].Result.Structured) != strings.TrimSpace(out) {
		t.Fatalf("expected same freeze decision from CLI and MCP: %s %v %s", out, err, got[0].Result.Structured)
	}
	if !got[1].Result.Failed || got[2].Result.Failed || !bytes.Contains(got[2].Result.Structured, []byte(`"gate":"pass"`)) {
		t.Fatalf("invalid or ordinary request got unexpected response: %+v", got)
	}

	project, err := localreview.NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(commit string, freeze bool, wantBase, gate string) {
		t.Helper()
		result, err := project.Review(t.Context(), mcp.ReviewRequest{Commit: commit, Limit: 5, Freeze: freeze})
		if err != nil {
			t.Fatal(err)
		}
		brief := result.(localreview.Brief)
		if brief.Base != wantBase || brief.Gate != gate || brief.Freeze != freeze {
			t.Fatalf("wrong baseline or decision: %+v", brief)
		}
	}
	check("", true, base, "fail")
	next := p.save()
	p.write(route, "router.get('/catalog', list)\nrouter.get('/sale', sale)\n")
	p.write("services/shop/openapi.yaml", callerSpec)
	head := p.save()
	check("", false, head, "pass")
	if _, err := project.History(t.Context(), 5, 0); err != nil {
		t.Fatal(err)
	}
	check(head, true, next, "pass")
	check("", true, base, "fail")
}

func TestMCPChecksPreviouslyUnverifiedRoutes(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", "services:\n  catalog: {build: ./services/catalog}\n")
	var heads []string
	for i := 0; i < 6; i++ {
		p.write("services/catalog/routes.ts", fmt.Sprintf("router.get('/v%d',read)\nrouter.get('/health',health)\n", i))
		heads = append(heads, p.save())
	}
	const start = `{"name":"tessera_preflight"}`
	first := localSession(t, p.dir, []string{start})[0]
	var out localreview.PreflightReport
	if err := json.Unmarshal(first.Result.Structured, &out); err != nil || out.RecentHistory == nil || out.RecentHistory.Unchecked == nil || out.RecentHistory.Unchecked.Next == nil {
		t.Fatalf("history %+v %v", out, err)
	}
	args, err := json.Marshal(out.RecentHistory.Unchecked.Next)
	if err != nil {
		t.Fatal(err)
	}
	page := fmt.Sprintf(`{"name":"tessera_history","arguments":%s}`, args)
	check := fmt.Sprintf(`{"name":"tessera_preflight","arguments":{"commit":%q,"expected_base":%q,"freeze":true}}`, heads[1], heads[0])
	watch := fmt.Sprintf(`{"name":"tessera_watch","arguments":{"commit":%q,"expected_base":%q,"operation":"GET /v0","service":%q,"control_operation":"GET /health"}}`, heads[1], heads[0], "catalog")
	got := localSession(t, p.dir, []string{page, start, check, page, check, watch})
	for i, r := range got {
		if r.Result.Failed != (i == 0 || i == 2) {
			t.Fatalf("call %d %+v", i, r.Result.Content)
		}
	}
	var reply struct {
		Page localreview.UncheckedRoutes `json:"unchecked_routes"`
	}
	if err := json.Unmarshal(got[3].Result.Structured, &reply); err != nil || len(reply.Page.Checks) != 1 || reply.Page.Checks[0].Commit != heads[1] || reply.Page.Next != nil {
		t.Fatalf("page %+v %v", reply, err)
	}
	var replay localreview.PreflightReport
	if err := json.Unmarshal(got[4].Result.Structured, &replay); err != nil || replay.Gate != "fail" || replay.Review.Coverage.Missing != 1 || replay.Base != heads[0] || replay.Head != heads[1] {
		t.Fatalf("check %+v %v", replay, err)
	}
	var observed localreview.AgentWatchReport
	if err := json.Unmarshal(got[5].Result.Structured, &observed); err != nil || observed.Target.Signal != "missing_registration" || observed.Control.Status != "unchanged" {
		t.Fatalf("watch %+v %v", observed, err)
	}
}

func TestTextPreflightOffersUnverifiedPairWhenRankedHistoryIsEmpty(t *testing.T) {
	p := newRangeFixture(t)
	const route = "router.get('/books',list)\n"
	p.write("services/catalog/a.ts", route+"router.get('/legacy',list)\n")
	p.write("services/catalog/b.ts", "// empty")
	base := p.save()
	p.write("services/catalog/a.ts", route)
	head := p.save()
	// Three moves within the same service consume the automatic checks.
	for i := 0; i < 3; i++ {
		a, b := route, "// empty"
		if i%2 == 0 {
			a, b = b, a
		}
		p.write("services/catalog/a.ts", a)
		p.write("services/catalog/b.ts", b)
		p.save()
	}
	out, err := runCLI(t, "preflight", "--local", p.dir, "-f", "text")
	if err != nil || !strings.Contains(out, "1 unverified route candidate ") || !strings.Contains(out, "--head "+head+" --expected-base "+base) || strings.Contains(out, "REGISTRATION_MISSING") {
		t.Fatalf("unverified pair should be offered for replay %v %s", err, out)
	}
	out, err = runCLI(t, "preflight", "--local", p.dir, "-f", "text", "--head", head, "--expected-base", base)
	if err != nil || !strings.Contains(out, "REGISTRATION_MISSING") || !strings.Contains(out, "GET /legacy") {
		t.Fatalf("replay %v %s", err, out)
	}
}

func TestMCPRouteAuditReplay(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/routes.ts", "router.get('/keep', keep)\n")
	base := p.save()
	p.write("message.txt", "one")
	head := p.save()
	p.write("message.txt", "two")
	p.save()
	const start = `{"name":"tessera_history"}`
	var response struct {
		History localreview.History `json:"history"`
	}
	if err := json.Unmarshal(localSession(t, p.dir, []string{start})[0].Result.Structured, &response); err != nil {
		t.Fatal(err)
	}
	search := response.History.Routes
	if search.Audit == nil || search.ScreenedOut != 2 || search.Checked != 0 || search.Limited {
		t.Fatal(search)
	}
	page := fmt.Sprintf(`{"name":"tessera_history","arguments":{"route_cursor":%q,"limit":1,"offset":1}}`, search.Audit.Cursor)
	replay := fmt.Sprintf(`{"name":"tessera_preflight","arguments":{"commit":%q,"expected_base":%q}}`, head, base)
	got := localSession(t, p.dir, []string{page, start, replay, page, replay})
	for i, r := range got {
		if r.Result.Failed != (i == 0 || i == 2) {
			t.Fatalf("call %d %+v", i, r.Result.Content)
		}
	}
	var audit struct {
		Page localreview.UncheckedRoutes `json:"route_audit"`
	}
	if err := json.Unmarshal(got[3].Result.Structured, &audit); err != nil || audit.Page.Total != 2 || len(audit.Page.Checks) != 1 || audit.Page.Checks[0].Commit != head || audit.Page.Checks[0].ExpectedBase != base {
		t.Fatal(audit, err)
	}
	var result localreview.PreflightReport
	if err := json.Unmarshal(got[4].Result.Structured, &result); err != nil || result.Base != base || result.Head != head || result.Gate != "pass" {
		t.Fatal(result, err)
	}
}

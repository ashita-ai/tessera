package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestPreflightCommand(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/routes.go"
	p.write(src, `package main
import ("net/http"; "encoding/json")
func routes(){http.HandleFunc("GET /items",list)}
func list(w http.ResponseWriter, r *http.Request){
	json.NewEncoder(w).Encode(map[string]any{"items":1})
}
`)
	const client = "services/browser/client.ts"
	p.write(client, "fetch('/items')\n")
	base := p.save()
	p.write(src, "package main\n")
	run := func(wantError bool, args ...string) localreview.PreflightReport {
		t.Helper()
		cmd := NewRootCmd()
		cmd.SetArgs(append([]string{"preflight", "--local", p.dir}, args...))
		var out bytes.Buffer
		cmd.SetOut(&out)
		err := cmd.ExecuteContext(t.Context())
		if (err != nil) != wantError {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		var report localreview.PreflightReport
		if out.Len() > 0 {
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
		}
		return report
	}
	clientReport := run(false, "./"+client+":1", "--expected-base", base)
	mcpReport := preflightReply(t, localSession(t, p.dir, []string{`{"name":"tessera_preflight","arguments":{"file":"services/browser/client.ts","line":1}}`})[0])
	if !reflect.DeepEqual(clientReport, mcpReport) || clientReport.MatchedReview == nil || clientReport.MatchedReview.MatchedTotal != 1 {
		t.Fatalf("CLI %+v MCP %+v", clientReport, mcpReport)
	}
	if got := run(true, "--freeze"); got.Gate != "fail" || got.Base != base || got.Review == nil || got.Review.Coverage.Missing != 1 {
		t.Fatalf("failed gate %+v", got)
	}
	head := p.save()
	if got := run(false, "--head", head); got.Head != head || got.Base != base || got.Status != "needs_review" {
		t.Fatalf("head %+v", got)
	}
	for _, args := range [][]string{{"../secret"}, {"x:0"}, {"x:bad"}, {":42"}, {"--expected-base", base}, {"--limit", "11"}} {
		if got := run(true, args...); got.Gate != "" {
			t.Fatalf("unexpected gate %+v", got)
		}
	}
}

func TestPreflightText(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/routes.go"
	const code = `package main
import ("net/http"; "encoding/json")
func routes(){ http.HandleFunc("GET /items",list) }
func list(w http.ResponseWriter, r *http.Request){
 json.NewEncoder(w).Encode(map[string]any{"items":1})
}
`
	p.write(src, code)
	p.write("services/browser/api.ts", `export async function list(){
 const r=await fetch("/items");
 return r.json();
}`)
	const screen = "services/browser/Refresh.vue"
	p.write(screen, `<script setup>
import { list } from "./api";
await list();
</script>`)
	const page = "services/browser/page.ts"
	p.write(page, `import { list } from "./api";
async function run(){
 const data=await list();
 return data.items;
}`)
	base := p.save()
	run := func(wantError bool, args ...string) string {
		t.Helper()
		cmd := NewRootCmd()
		cmd.SetArgs(append([]string{"preflight", "--local", p.dir}, args...))
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); (err != nil) != wantError {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		return out.String()
	}
	if out := run(true, "--format", "html"); out != "" {
		t.Fatal(out)
	}
	fromView := run(false, "-f", "text", screen+":3")
	if !strings.Contains(fromView, "Imported client called at "+screen+":3") || !strings.Contains(fromView, "GET /items") {
		t.Fatal(fromView)
	}
	trace := run(false, "-f", "text", page+":4")
	for _, s := range []string{base, "repository gate pass", "GET /items", page + ":3", page + ":4", `Response key "items"`, src + ":5"} {
		if !strings.Contains(trace, s) {
			t.Errorf("missing %s in %s", s, trace)
		}
	}
	p.write(src, strings.Replace(code, `"items"`, `"products"`, 1))
	review := run(true, "--freeze", "--format=text", page+":4")
	for _, s := range []string{"repository gate fail (freeze)", "GO_RESPONSE_KEY_REMOVED", "1 of 1 matching", "Possible base read", "Next"} {
		if !strings.Contains(review, s) {
			t.Errorf("missing %s in %s", s, review)
		}
	}
	p.write(src, strings.Replace(code, `"items":1`, `"items":1, "products":2`, 1))
	p.write(page, `import { list } from "./api";
async function run(){
 const data=await list();
 return data.products;
}`)
	rollout := run(false, "--freeze", "-f", "text", page+":4")
	for _, part := range []string{"repository gate pass (freeze)", "GO_RESPONSE_READER_FIRST", "Possible updated read", page + ":4", "Base response", src + ":5"} {
		if !strings.Contains(rollout, part) {
			t.Errorf("missing %q in %s", part, rollout)
		}
	}
	var out bytes.Buffer
	if err := writePreflightText(&out, localreview.PreflightReport{NextAction: "line\n\x1b[2Jtest\u202e"}); err != nil || strings.ContainsAny(out.String(), "\x1b\u202e") || strings.Count(out.String(), "\n") != 2 {
		t.Fatalf("unsafe output %q: %v", out.String(), err)
	}
}

func TestReviewOptionalGoResponse(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/catalog/main.go"
	const handler = `package main
import ("net/http"; "encoding/json")
func routes(){ http.HandleFunc("GET /items",list) }
func list(w http.ResponseWriter, r *http.Request){
 json.NewEncoder(w).Encode(Page{})
}
`
	const page = "type Page struct {Items int `json:\"items\"`}\n"
	p.write(file, handler+page)
	p.save()
	p.write(file, handler+strings.Replace(page, "items", "items,omitempty", 1))
	for _, format := range []string{"table", "brief", "markdown"} {
		cmd := NewRootCmd()
		cmd.SetArgs([]string{"review", p.dir, "--routes", "-f", format})
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, "items") || !strings.Contains(text, "GET /items") ||
			(format == "table" && !strings.Contains(text, "newly optional")) ||
			(format != "table" && !strings.Contains(text, "GO_RESPONSE_KEY_MADE_OPTIONAL")) {
			t.Fatalf("%s: %s", format, text)
		}
	}
}

func TestPreflightDynamicPathText(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/routes.ts", "router.get('/sort/name', byName)\nrouter.get('/sort/date', byDate)\n")
	p.write("services/browser/api.js", "fetch(`/sort/${column}?secret=omit-me`)")
	p.save()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"preflight", "--local", p.dir, "-f", "text", "services/browser/api.js:1"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"unresolved", "0 of 0 operations", "Unresolved path segment 2", "Candidate catalog", "GET /sort/date at services/catalog/routes.ts:2", "GET /sort/name at services/catalog/routes.ts:1"} {
		if !strings.Contains(out.String(), part) {
			t.Errorf("missing %s in %s", part, out.String())
		}
	}
	if strings.Contains(out.String(), "omit-me") {
		t.Fatal("query value in text output")
	}
}

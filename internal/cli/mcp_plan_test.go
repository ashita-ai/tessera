package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func planReply(t *testing.T, r localReply) localreview.ChangePlan {
	t.Helper()
	var got localreview.ChangePlan
	if r.Result.Failed || json.Unmarshal(r.Result.Structured, &got) != nil || got.ID == "" || got.Next == "" || strings.Contains(string(r.Result.Structured), "private-value") {
		t.Fatalf("invalid plan: %+v", r.Result.Content)
	}
	return got
}

func TestMCPPlanBeforeEditing(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec)
	p.write("services/catalog/routes.go", `package catalog
import ("net/http"; "encoding/json")
func routes() { http.HandleFunc("GET /items/{id}",item) }
func item(w http.ResponseWriter, r *http.Request) {
 json.NewEncoder(w).Encode(map[string]any{"sku":"private-value"})
}
`)
	p.write("services/orders/app.ts", `export async function sku(){
 const response=await fetch("/items/1?token=private-value");
 const obj=await response.json();
 return obj.id + obj.sku;
}`)
	p.write("services/a/app.ts", strings.Repeat("fetch('/items/1');\n", 8))
	p.write("services/catalog/routes_test.go", `package catalog
import "testing"
func TestGet(t *testing.T) {
 _ = httptest.NewRequest(http.MethodGet, "/items/{id}", nil)
}
`)
	base := p.save()
	const call = `{"name":"tessera_plan","arguments":{"change":"rename_response_field","operation":"GET /items/{id}","field":"sku","limit":1%s}}`
	page := func(extra string) string { return fmt.Sprintf(call, extra) }
	args := page(`,"expected_base":"` + base + `"`)
	first := planReply(t, localSession(t, p.dir, []string{args})[0])
	h := first.Target
	if first.Status != "located" || first.Matches != 1 || first.NextOffset != 1 || first.Base != base || first.Head != "" || h == nil || h.Contract != "matched" || h.Handler == nil || h.Handler.Name != "item" || h.Declaration != "services/catalog/openapi.yaml:5" {
		t.Fatalf("wrong target %+v %+v", first, h)
	}
	if h.CallCount != 9 || h.ConsumerCount != 2 || len(h.Calls) != 1 || h.Calls[0].Read == nil || h.Calls[0].Read.Location != "services/orders/app.ts:4" || h.Calls[0].Read.Field != "sku" || h.Field.ReadSites != 1 || h.Field.Named == nil || !*h.Field.Named || len(h.Field.Encoders) != 1 || h.Field.Encoders[0].Encode != "services/catalog/routes.go:5" {
		t.Fatalf("lost field evidence: %+v %+v", h, h.Field)
	}
	if h.Watch == nil || h.Watch.ExpectedBase != base || h.Watch.ExpectedHead != "working_tree" || len(h.Tests) != 1 || h.Tests[0].Line != 4 || h.Search.Scanned != 1 {
		t.Fatalf("watch/tests: %+v", h)
	}
	next := page(`,"offset":1,"expected_plan":"` + first.ID + `"`)
	second := planReply(t, localSession(t, p.dir, []string{next})[0])
	if second.Target.Calls[0].Read != nil || second.Target.Calls[0].Consumer != "a" || second.NextOffset != 2 {
		t.Fatalf("call site attributed the wrong field: %+v", second)
	}
	p.write("services/orders/app.ts", `fetch("/items/1")`)
	got := localSession(t, p.dir, []string{next, args})
	if !got[0].Result.Failed || !strings.Contains(got[0].Result.Content[0].Text, "expected_plan mismatch") {
		t.Fatal("accepted a stale cursor")
	}
	after := planReply(t, got[1])
	if after.Target.Field.ReadSites != 0 || after.ID == first.ID {
		t.Fatalf("stale readers: %+v", after)
	}
}

func TestMCPPlanSearchAndConflicts(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/routes.go", `package catalog
func register(){
 mux.HandleFunc("GET /branch-credentials/{id}", show)
 mux.HandleFunc("POST /branch-credentials/{id}/ack", confirm)
 mux.HandleFunc("GET /branches/{id}", control)
}
func confirm(){
}`)
	p.write("services/admin/routes.go", `package admin
func register(){
 mux.HandleFunc("GET /branch-credentials/{id}", get)
}`)
	p.save()
	const start = `{"name":"tessera_plan","arguments":{"change":"remove_operation",`
	const exact = `"operation":"GET /branch-credentials/{id}"`
	calls := []string{
		start + `"query":"Remove the branch credentials endpoint"}}`,
		start + exact + `}}`,
		start + exact + `,"service":"catalog"}}`,
		start + exact + `,"service":"wrong"}}`,
		start + `"query":"confirm"}}`,
	}
	replies := localSession(t, p.dir, calls)
	for i, n := range []int{3, 2, 1, 0, 1} {
		got := planReply(t, replies[i])
		if got.Matches != n || i != 2 && (got.Target != nil || len(got.Choices) != n) {
			t.Fatalf("%d: %+v", i, got)
		}
		if i == 2 && (got.Target == nil || got.Target.Service != "catalog" || got.Target.Contract != "source_only") {
			t.Fatalf("missing service: %+v", got)
		}
	}
}

func TestMCPPlanInvalidInput(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api.yaml", readSpec)
	p.save()
	var calls []string
	for _, args := range []string{
		`"operation":"GET /items/{id}"`,
		`"change":"unspecified","query":"a"`,
		`"change":"remove_operation"`,
		`"change":"remove_operation","operation":"GET /","query":"api"`,
		`"change":"remove_operation","operation":"GET /","field":"sku"`,
		`"change":"remove_operation","operation":"GET /?q=private-value"`,
		`"change":"remove_response_field","operation":"GET /"`,
		`"change":"rename_response_field","operation":"GET /","field":"address.city"`,
		`"change":"require_request_field","operation":"GET /","field":"id","expected_base":"` + strings.Repeat("a", 40) + `"`,
	} {
		calls = append(calls, `{"name":"tessera_plan","arguments":{`+args+`}}`)
	}
	for i, r := range localSession(t, p.dir, calls) {
		if !r.Result.Failed || len(r.Result.Content) == 0 || strings.Contains(r.Result.Content[0].Text, "private-value") {
			t.Fatalf("bad input %d %+v", i, r)
		}
	}
}

func TestMCPPlanBlockedAndAbsentFields(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec)
	p.write("services/orders/app.ts", `async function load(){
 const res=await fetch("/items/1");
 const item=await res.json();
 return item.sku;
}`)
	p.save()
	const start = `{"name":"tessera_plan","arguments":{"operation":"GET /items/{id}","change":`
	const absent = start + `"remove_response_field","field":"price"}}`
	const request = start + `"require_request_field","field":"sku"}}`
	got := localSession(t, p.dir, []string{absent, request})
	first := planReply(t, got[0])
	if first.Status != "incomplete" || first.Target.Field.Named == nil || *first.Target.Field.Named || first.Target.Field.ReadSites != 0 || first.Target.Calls[0].Read != nil {
		t.Fatalf("wrong key: %+v", first.Target)
	}
	second := planReply(t, got[1])
	if second.Target.Field.Direction != "request" || second.Target.Field.Named != nil || second.Target.Calls[0].Read != nil || len(second.Target.Field.Encoders) > 0 || second.Target.Field.ReadSites != 0 {
		t.Fatalf("response evidence attributed to request: %+v", second.Target)
	}
	p.write("services/catalog/openapi.yaml", readSpec+"  /other:\n    get: {}\n    get: {}\n")
	blocked := planReply(t, localSession(t, p.dir, []string{absent})[0])
	if blocked.Status != "incomplete" || blocked.Target.Issue == nil || blocked.Target.Issue.Kind != "duplicate_key" || blocked.Target.PlanCallers != nil || blocked.Target.Watch != nil || blocked.Target.Rollout != "" {
		t.Fatalf("unsafe plan: %+v", blocked.Target)
	}
}

func TestMCPPlanPinnedRevision(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec)
	base := p.save()
	p.write("services/orders/app.ts", `fetch("/items/42")`)
	head := p.save()
	p.write("services/orders/app.ts", `fetch("/other")`)
	const call = `{"name":"tessera_plan","arguments":{"operation":"GET /items/{id}","change":"remove_operation"}}`
	pages := localSession(t, p.dir, []string{call, call}, "--head", head)
	a, b := planReply(t, pages[0]), planReply(t, pages[1])
	if a.ID != b.ID || a.Scope != "commit" || a.Base != base || a.Head != head || a.Target.CallCount != 1 || a.Target.Watch.ExpectedBase != base || a.Target.Watch.ExpectedHead != head {
		t.Fatalf("lost pinned scope: %+v", a)
	}
	if now := planReply(t, localSession(t, p.dir, []string{call})[0]); now.Target.CallCount != 0 || now.ID == a.ID {
		t.Fatalf("working scope: %+v", now)
	}
}

func TestMCPPlanFindsTestBeyondParserLimit(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	for i := 0; i < 150; i++ {
		p.write(fmt.Sprintf("tests/a%03d.test.ts", i), `client.get("/unrelated")`)
	}
	p.save()
	const name = "tests/zz.test.ts"
	p.write(name, `client.get("/bookmarks")`)
	head := p.save()
	const call = `{"name":"tessera_plan","arguments":{"operation":"GET /bookmarks","change":"remove_operation"}}`
	check := func(expected int, flags ...string) {
		t.Helper()
		got := planReply(t, localSession(t, p.dir, []string{call}, flags...)[0])
		h := got.Target
		if h == nil || h.Search == nil || h.Search.Scanned != 128 || h.Search.Screened != 151 || h.Search.Skipped != 23 || len(h.Tests) != expected || expected == 1 && h.Tests[0].File != name {
			t.Fatalf("search: %+v, tests: %+v", h.Search, h.Tests)
		}
	}
	check(1)
	p.write(name, `// client.get("/bookmarks")`)
	p.write("tests/other.test.ts", `client.get("/bookmarks")`)
	check(0)
	check(1, "--head", head)
}

func TestMCPPlanHistoryFollowsOnlyCitedLines(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/shop/routes.go"
	const original = `package shop
func routes(){
 mux.HandleFunc("GET /books",list)
 mux.HandleFunc("GET /authors",authors)
}
func list() {
 write("private-value")
}
func authors(){ write("old") }
`
	p.write(file, original)
	first := p.save()
	changed := strings.Replace(original, "private-value", "private-value-2", 1)
	p.write(file, changed)
	handlerCommit := p.save()
	changed = strings.Replace(changed, "old", "new", 1)
	p.write(file, changed)
	head := p.save()
	const call = `{"name":"tessera_plan","arguments":{"operation":"GET /books","change":"remove_operation","history":true}}`
	plan := func(flags ...string) *localreview.PlanHistory {
		t.Helper()
		got := planReply(t, localSession(t, p.dir, []string{call}, flags...)[0])
		if got.Target == nil || got.Target.History == nil || len(got.Target.History.Sites) != 2 || got.Target.History.Commit != head {
			t.Fatalf("history %+v", got.Target)
		}
		return got.Target.History
	}
	check := func(history *localreview.PlanHistory) {
		t.Helper()
		reg, handler := history.Sites[0], history.Sites[1]
		if reg.Kind != "registration" || reg.File != file || reg.Start != 3 || reg.End != 3 || len(reg.Edits) != 1 || reg.Edits[0].Commit != first || !reg.Edits[0].Boundary {
			t.Fatalf("registration %+v", reg)
		}
		if handler.Kind != "handler" || handler.Start != 6 || handler.End != 8 || len(handler.Edits) != 2 || handler.Edits[0].Commit != handlerCommit || handler.Edits[0].Boundary || handler.Edits[0].At.IsZero() || handler.Edits[1].Commit != first {
			t.Fatalf("handler %+v", handler)
		}
	}
	check(plan("--base", first))
	p.write(file, "// new header\n"+changed)
	for _, staged := range []bool{false, true} {
		if staged {
			p.git("add", file)
		}
		for _, site := range plan().Sites {
			if site.Gap != "working_file_unverified" || len(site.Edits) != 0 {
				t.Fatalf("misattributed staged=%t: %+v", staged, site)
			}
		}
	}
	check(plan("--head", head))
}

func TestMCPPlanRequestField(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", `openapi: 3.1.0
info: {title: Catalog, version: "1"}
paths:
  /items:
    post:
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                sku: {type: string}
                count: {type: integer}
              required: [count]
      responses:
        "201": {description: Created}
  /authors:
    post:
      responses:
        "201": {description: Created}
`)
	p.write("services/orders/app.ts", `import axios from 'axios'
axios.post("/items",{ sku, count: 1 })
fetch("/items",{method:"POST",body:JSON.stringify({...params})})
fetch("/items",{
    method:"POST",
    body:JSON.stringify({
        count: 1, other:{sku:"private-value"}
    })
})
fetch("/authors",{method:'POST',body:JSON.stringify({id})})
fetch("/items",{method:'POST',body:JSON.stringify({sku})}); fetch("/authors",{method:'POST',body:JSON.stringify({})})
fetch("/items",{method:'POST',body:JSON.stringify({
    "sku":"private-value",count:1
})})
`)
	p.save()
	const args = `{"name":"tessera_plan","arguments":{"operation":"POST /items","change":"require_request_field","field":"sku","history":true}}`
	got := localSession(t, p.dir, []string{args, strings.Replace(args, "sku", "count", 1)})
	out := planReply(t, got[0])
	target := out.Target
	field := target.Field.Request
	if out.Status != "located" || target.CallCount != 5 || target.Field.Named != nil || field == nil || field.Named == nil || !*field.Named || field.Required == nil || *field.Required || field.BodyRequired == nil || *field.BodyRequired || field.Listed != 2 || field.Missing != 1 || field.Unknown != 2 {
		t.Fatalf("%s", got[0].Result.Structured)
	}
	calls := target.Calls
	if calls[0].Body == nil || calls[0].Body.Listed || calls[0].Body.ObjectLine != 6 || calls[1].Body != nil || calls[2].Body != nil || !calls[3].Body.Listed || !calls[4].Body.Listed || calls[3].Body.KeyLine+calls[4].Body.KeyLine != 15 {
		t.Fatalf("calls: %s", got[0].Result.Structured)
	}
	history := target.History.Sites
	if site := history[len(history)-1]; site.Kind != "request_literal" || site.Start != 6 || len(site.Edits) != 1 {
		t.Fatalf("history %+v", history)
	}
	other := planReply(t, got[1])
	if !*other.Target.Field.Request.Required || other.Target.Field.Request.Listed != 3 || !strings.Contains(other.Next, "already requires") {
		t.Fatalf("%s", got[1].Result.Structured)
	}
}

func TestMCPPlanSourceEvidenceWhileContractBlocked(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/routes.go", `package catalog
func register(){
 mux.HandleFunc("POST /items", create)
}
func create() {}
`)
	const invalid = `openapi: 3.1.0
paths:
  /items:
    post: {}
  /authors:
    post: {}
  /authors:
    delete: {}
`
	p.write("services/catalog/openapi.yaml", invalid)
	p.write("services/client/app.ts", strings.Repeat("fetch('/items',{method:'POST',body:data});\n", 7)+`requestItem("/items",{
    method:"POST",
    body:JSON.stringify({
        count: input.count,
        privateKey: "private-value"
    })
})
`)
	p.save()
	const args = `{"name":"tessera_plan","arguments":{"change":"require_request_field","field":"sku","operation":"POST /items","limit":1}}`
	got := localSession(t, p.dir, []string{args,
		`{"name":"tessera_impact","arguments":{"file":"services/client/app.ts","line":11}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/client/app.ts","line":13}}`,
	})
	out := planReply(t, got[0])
	target := out.Target
	if out.Status != "incomplete" || target.Contract != "invalid" || target.Issue == nil || target.CallCount != 8 || target.Field.Request.Named != nil || target.Field.Request.Missing != 1 || len(target.Calls) != 1 || target.Calls[0].Body.ObjectLine != 10 || target.Rollout != "" || target.Watch != nil || target.ServerStatus != nil {
		t.Fatal(string(got[0].Result.Structured))
	}
	impact := impactReply(t, got[1])
	if len(impact.Results) != 1 || impact.Results[0].MatchedBy[0] != "request_literal" || impact.Results[0].Calls[0].Location != "services/client/app.ts:8" || impact.Results[0].Watch != nil || strings.Contains(string(got[1].Result.Structured), "private") {
		t.Fatal(string(got[1].Result.Structured))
	}
	if other := impactReply(t, got[2]); other.Total != 0 {
		t.Fatal("claimed a match on a closing brace")
	}
	p.write("services/catalog/openapi.yaml", invalid+"  /items:\n    post: {}\n")
	conflict := planReply(t, localSession(t, p.dir, []string{args})[0])
	if conflict.Status != "incomplete" || conflict.Target.Contract != "conflict" || conflict.Target.PlanCallers != nil || conflict.Target.Field != nil {
		t.Fatalf("false precision %+v", conflict.Target)
	}
}

func TestMCPPlanFindByFieldAndDirection(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec+`  /orders:
    post:
      requestBody:
        content:
          application/json:
            schema: {type: object, properties: {sku: {type: string}}}
      responses:
        '201': {description: Created}
  /other:
    get:
      responses:
        '200':
          content:
            application/json:
              schema: {type: object, properties: {sku: {type: string}}}
  /sku:
    get: {}
`)
	p.write("services/basket/b.ts", `async function run(){
 const result=await fetch('/items/1')
 const obj=await result.json()
 return obj.sku
}
fetch("/orders",{method:"POST",body:JSON.stringify({sku})})`)
	p.save()
	const response = `{"name":"tessera_plan","arguments":{"change":"rename_response_field","field":"sku","limit":1}}`
	replies := localSession(t, p.dir, []string{
		response,
		strings.Replace(response, "rename_response_field", "require_request_field", 1),
		strings.Replace(response, "sku", "SKU", 1),
		strings.Replace(response, `"limit":1`, `"query":"orders"`, 1),
		strings.Replace(response, `"limit":1`, `"service":"wrong"`, 1),
	})
	a := planReply(t, replies[0])
	if a.Status != "choose_operation" || a.Target != nil || a.SearchKey != "sku" || a.Matches != 2 || a.NextOffset != 1 || a.Choices[0].Operation != "GET /items/{id}" || strings.Join(a.Choices[0].Evidence, ",") != "response_schema,possible_read" {
		t.Fatal(string(replies[0].Result.Structured))
	}
	b := planReply(t, replies[1])
	if b.Status != "choose_operation" || b.Target != nil || b.Matches != 1 || b.Choices[0].Operation != "POST /orders" || strings.Join(b.Choices[0].Evidence, ",") != "request_schema,request_literal" {
		t.Fatal(string(replies[1].Result.Structured))
	}
	for _, i := range []int{2, 4} {
		if got := planReply(t, replies[i]); got.Status != "unresolved" || got.Matches != 0 {
			t.Fatal(string(replies[i].Result.Structured))
		}
	}
	if got := planReply(t, replies[3]); got.Matches != 1 || len(got.Choices[0].Evidence) > 0 {
		t.Fatal("wrong direction for query")
	}
}

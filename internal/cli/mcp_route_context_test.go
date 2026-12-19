package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestMCPRouteCoverage(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/books/routes.go", `package books
import "net/http"
func (s *Server) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /books/{id}", s.requireLogin(s.read))
	mux.HandleFunc("POST /books", s.write)
	mux.HandleFunc("GET /authors", s.authors)
	mux.HandleFunc("GET /ready", s.ready)
}
func (s *Server) requireLogin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.allowed(r) { http.Error(w, "unauthorized", 401); return }
		next(w,r)
	}
}`)
	p.write("services/books/read.go", `package books
import "net/http"
func (s *Server) read(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(200)
}
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {}
`)
	p.write("services/books/openapi.yaml", `openapi: 3.0.3
info: {title: Books, version: "1"}
paths:
  /books/{isbn}:
    get:
      responses:
        '200': {description: Book}
  /unused:
    get: {}
`)
	p.write("services/mobile/client.ts", `fetch("https://books/books/1")
fetch("https://books/authors?token=hidden-value")
fetch("https://books/authors")
fetch("https://books/books",{method:"POST"})`)
	p.write("services/web/client.ts", `fetch("https://books/authors")`)
	base := p.save()
	p.write("revision", "next")
	head := p.save()
	p.write("services/books/extra.go", `package books
func extra() { mux.HandleFunc("GET /untracked", extraHandler) }`)
	const start = `{"name":"tessera_context","arguments":`
	flags := []string{"--base", base, "--head", head}
	replies := localSession(t, p.dir, []string{
		start + `{}}`,
		start + `{"route_coverage":"unmatched","caller_check":"present","limit":1}}`,
		start + `{"route_coverage":"matched","query":"Server.read"}}`,
		start + `{"route_coverage":"all","caller_check":"missing"}}`,
		start + `{"route_coverage":"outside","query":"web/client"}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"services/books/read.go","line":4},{"file":"services/books/read.go","line":6}]}}`,
	}, flags...)
	read := func(reply localReply) localreview.CheckoutContext {
		t.Helper()
		var page localreview.CheckoutContext
		raw := reply.Result.Structured
		if reply.Result.Failed || json.Unmarshal(raw, &page) != nil || page.Commit != head || page.HTTPRoutes == nil || strings.Contains(string(raw), "hidden-value") {
			t.Fatalf("bad page %+v", reply.Result)
		}
		if totals := page.HTTPRoutes; totals.Matched != 1 || totals.Unmatched != 3 || totals.Outside != 3 || totals.Unverified != 0 || totals.UnmatchedWithCallers != 2 || totals.UnmatchedArguments == nil || totals.UnmatchedArguments.Coverage != "unmatched" {
			t.Fatal(string(raw))
		}
		return page
	}
	overview := read(replies[0])
	if overview.TotalMatches <= 4 || overview.Results[0].StaticCallers != nil {
		t.Fatal(overview)
	}
	gaps := read(replies[1])
	if gaps.TotalMatches != 2 || len(gaps.Results) != 1 || gaps.Next == nil || gaps.Next.Offset != 1 || gaps.Next.CallerCheck != "present" || gaps.Preflight == nil || gaps.Preflight.ExpectedBase != base {
		t.Fatal(gaps)
	}
	if hit := gaps.Results[0]; hit.Operation != "GET /authors" || hit.RouteIssue != "UNDOCUMENTED_ROUTE" || hit.Call != "services/mobile/client.ts:2" || hit.StaticCallers == nil || *hit.StaticCallers != 2 {
		t.Fatal(hit)
	}
	matched := read(replies[2])
	if matched.TotalMatches != 1 || matched.Results[0].Operation != "GET /books/{isbn}" || matched.Results[0].Route != "GET /books/{id}" || matched.Results[0].SpecPath != "services/books/openapi.yaml" || matched.Results[0].Call != "services/mobile/client.ts:1" {
		t.Fatal(matched)
	}
	missing := read(replies[3])
	if missing.TotalMatches != 1 || missing.Results[0].Operation != "GET /ready" || missing.Results[0].StaticCallers == nil || *missing.Results[0].StaticCallers != 0 {
		t.Fatal(missing)
	}
	web := read(replies[4])
	if web.TotalMatches != 1 || web.Results[0].Consumer != "web" || web.Results[0].StaticCallers == nil || *web.Results[0].StaticCallers != 2 {
		t.Fatal(web)
	}
	var pf localreview.PreflightReport
	if json.Unmarshal(replies[5].Result.Structured, &pf) != nil || len(pf.Locations) != 2 {
		t.Fatal(replies[5])
	}
	for i, op := range []string{"GET /books/{isbn}", "GET /ready"} {
		impact := pf.Locations[i].Impact
		if impact.Total != 1 || impact.Results[0].Operation != op {
			t.Fatalf("unexpected handler impact %+v", impact)
		}
	}
	next, _ := json.Marshal(gaps.Next)
	check, _ := json.Marshal(gaps.Preflight)
	more := localSession(t, p.dir, []string{start + string(next) + "}", `{"name":"tessera_preflight","arguments":` + string(check) + "}"}, flags...)
	if last := read(more[0]); last.Next != nil || len(last.Results) != 1 || last.Results[0].Operation != "POST /books" {
		t.Fatal(last)
	}
	pf = localreview.PreflightReport{}
	if json.Unmarshal(more[1].Result.Structured, &pf) != nil || len(pf.Locations) != 1 || len(pf.Locations[0].Impact.Results) != 1 || pf.Locations[0].Impact.Results[0].Operation != "GET /authors" {
		t.Fatal(more[1])
	}
	live := localSession(t, p.dir, []string{start + `{"route_coverage":"unmatched","query":"untracked"}}`})
	var current localreview.CheckoutContext
	if json.Unmarshal(live[0].Result.Structured, &current) != nil || current.TotalMatches != 1 || current.Scope != "working_tree" {
		t.Fatal(live)
	}
}

func TestMCPRouteCoverageRejectsMixedModes(t *testing.T) {
	p := newRangeFixture(t)
	p.write("file", "test")
	p.save()
	var calls []string
	for _, extra := range []string{
		`"relation":"orders"`, `"traffic_id":"stale"`, `"compare_base":false`, `"response_check":"unverified"`,
		`"traffic":[{"status":200,"count":1}]`, `"query":"https://example.org/?token=hidden"`, `"caller_check":"maybe"`,
	} {
		calls = append(calls, `{"name":"tessera_context","arguments":{"route_coverage":"all",`+extra+"}}")
	}
	calls = append(calls, `{"name":"tessera_context","arguments":{"route_coverage":"undocumented"}}`)
	for i, reply := range localSession(t, p.dir, calls) {
		if !reply.Result.Failed || strings.Contains(reply.Result.Content[0].Text, "hidden") {
			t.Fatalf("call %d: %+v", i, reply.Result)
		}
	}
}

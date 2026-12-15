package cli

import (
	"encoding/json"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wire"
	"github.com/ashita-ai/tessera/internal/wireuse"
	"slices"
	"strings"
	"testing"
)

func TestBriefRanksLinkedDecodersAndPaginatesRemainingCodecs(t *testing.T) {
	site := wireSite{Change: wire.Change{Type: "Message", Field: "ID", PreviousLocation: "base.go:5", Location: "new.go:6"},
		Calls: []wireCall{{Role: "response", Operation: "GET /me", Decode: "read.go:2"}},
		Uses:  []wireuse.Use{{Kind: "JSON decode", Location: "read.go:2"}, {Kind: "JSON encode", Location: "write.go:8"}, {Kind: "JSON decode", Location: "read.go:15"}, {Kind: "JSON decode", Location: "read.go:16"}}}
	r := reviewReport{WireScan: &reviewWireScan{Packages: 2, Groups: []wireGroup{
		{Kind: "removed", Before: "name", Changes: []wireSite{{}, {}, {}}},
		{Kind: "renamed", Before: "id", After: "uid", Candidate: true, Changes: []wireSite{site}},
	}}}
	first, err := r.brief(briefPage{limit: 1}, false)
	if err != nil || first.Status != "needs_review" || first.Gate != "pass" || first.Omitted != 1 || first.Next != 1 {
		t.Fatalf("first %+v %v", first, err)
	}
	f := first.Findings[0]
	if f.More != 1 || len(f.Evidence) != 3 || f.Evidence[0].Operation != "GET /me" || f.Evidence[1].Encode != "write.go:8" || f.Evidence[2].Decode != "read.go:15" {
		t.Fatalf("codecs %+v", f)
	}
	next, err := r.brief(briefPage{limit: 5, offset: 3, id: f.ID}, true)
	if err != nil || next.Gate != "fail" || next.Status != first.Status || next.Next != 0 || next.Findings[0].Evidence[0].Decode != "read.go:16" {
		t.Fatalf("detail %+v %v", next, err)
	}
}

func TestBriefPreservesGapsAndScopesCallers(t *testing.T) {
	r := reviewReport{Breaking: 1, Invalid: 1, CallerScan: &reviewCallerScan{}, Files: []reviewFile{
		{Path: "bad.yaml", Error: "project-private text"},
		{Path: "catalog.yaml", callerIncomplete: true, CallerNote: "Skipped operations with more than one matching interface.", Diff: &domain.DiffResult{Changes: []domain.DiffChange{
			{Operation: "GET /products", Severity: domain.SeverityBreaking, Message: "removed", Code: "REMOVED"},
		}}, Callers: []domain.InferredDepInfo{{Consumer: "wrong", OperationKey: "GET /books"}}},
	}}
	b, err := r.brief(briefPage{limit: 1}, false)
	if err != nil || b.Total != 2 || b.Gate != "fail" || b.Status != "breaking" || b.Coverage.Callers != "partial" || b.Coverage.Invalid != 1 || len(b.Unknowns) < 3 || len(b.Findings[0].Evidence) != 0 {
		t.Fatalf("coverage %+v %v", b, err)
	}
	b, err = r.brief(briefPage{limit: 1, offset: 1}, false)
	if err != nil || strings.Contains(b.Findings[0].Summary, "private") {
		t.Fatalf("raw errors exposed %+v %v", b, err)
	}
	r = reviewReport{WireScan: &reviewWireScan{Error: "cannot compare"}}
	b, err = r.brief(briefPage{limit: 1}, false)
	if err != nil || b.Status != "incomplete" || b.Gate != "pass" || b.Coverage.WireGaps != 1 {
		t.Fatalf("wire gap %+v %v", b, err)
	}
}

func TestBriefShowsSharedOperationsWithoutObservedCallers(t *testing.T) {
	r := reviewReport{Files: []reviewFile{{Path: "books.proto", Diff: &domain.DiffResult{Changes: []domain.DiffChange{
		{Severity: domain.SeverityWarning, Direction: "response", AffectedOperations: []string{"books/List", "books/Get"}, FieldPath: "author"},
	}}}}}
	b, err := r.brief(briefPage{limit: 1}, false)
	if err != nil || len(b.Findings) != 1 {
		t.Fatalf("brief %+v %v", b, err)
	}
	f := b.Findings[0]
	if f.Field != "author" || f.Direction != "response" || len(f.Evidence) != 2 || f.Evidence[1].Operation != "books/Get" || f.Evidence[1].Consumer != "" {
		t.Fatalf("shared operations: %+v", f)
	}
}

func TestBriefRanksEvidenceBeforeGapsWithoutHidingGate(t *testing.T) {
	r := reviewReport{Invalid: 1, Files: []reviewFile{{Path: "candidate.yaml", beforeName: "base.yaml",
		Error: "parse old openapi spec: invalid OpenAPI YAML/JSON: yaml: unmarshal errors:\n  line 81: mapping key \"secret\" already defined at line 23"}},
		WireScan: &reviewWireScan{Issues: []wire.Issue{{Location: "codec.go", Message: "custom decoder"}},
			Groups: []wireGroup{{Before: "currency", Kind: "removed", Changes: []wireSite{{Calls: []wireCall{{Role: "response", Operation: "GET /book"}}}}}}},
	}
	b, err := r.brief(briefPage{limit: 1}, false)
	if err != nil || b.Gate != "fail" || b.Status != "incomplete" || b.Omitted != 2 || b.Coverage.WireGaps != 1 || b.Findings[0].Kind != "go_json" {
		t.Fatalf("missed evidence %+v %v", b, err)
	}
	u := strings.Join(b.Unknowns, " ")
	if !strings.Contains(u, "baseline") || !strings.Contains(u, "base.yaml") || !strings.Contains(u, "23 and 81") || strings.Contains(u, "secret") {
		t.Fatalf("incorrect gap %q", u)
	}
	if historyPriority(historyEntry{Issues: 1}) <= historyPriority(historyEntry{Groups: 1}) {
		t.Fatal("coverage alone outranked a testable change")
	}
	r.Files = nil
	r.Invalid = 0
	r.WireScan.Groups[0].Changes[0].Calls = nil
	b, err = r.brief(briefPage{limit: 1}, false)
	if err != nil || b.Findings[0].Kind != "go_json" || b.Coverage.WireGaps != 1 || b.Status != "incomplete" {
		t.Fatalf("unlinked field buried by a gap: %+v %v", b, err)
	}
}

func TestBriefDoesNotInferFieldReadsFromOperationCalls(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const original = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /version:
    get:
      responses:
        '200':
          description: Version
          content:
            application/json:
              schema:
                type: object
                required: [id, revision]
                properties:
                  id: {type: string}
                  revision: {type: string}
`
	p.write(spec, original)
	p.write("services/app/client.ts", "fetch('/version')")
	p.write("services/worker/client.ts", "fetch('/version')")
	const manifest = "services/worker/tessera.yaml"
	p.write(manifest, "service: worker\ndependencies:\n  - service: catalog\n    operations: ['GET /version']\n    used_fields: [revision]\n")
	p.save()
	// The candidate cannot rewrite what the baseline declared.
	p.write(manifest, "service: worker\n")
	for _, field := range []string{"revision", "id"} {
		body := strings.Replace(original, "                  "+field+": {type: string}\n", "", 1)
		body = strings.ReplaceAll(strings.ReplaceAll(body, ", "+field+"]", "]"), "["+field+", ", "[")
		p.write(spec, body)
		r, err := reviewRange(t.Context(), p.dir, "HEAD", "")
		if err != nil {
			t.Fatal(err)
		}
		var idx reviewCallerIndex
		idx.annotate(t.Context(), p.dir, r, true)
		b, err := r.brief(briefPage{limit: 1}, false)
		if err != nil || b.Status != "breaking" || b.Gate != "fail" || len(b.Findings) != 1 || len(b.Findings[0].Evidence) != 2 {
			t.Fatalf("%s %+v %v", field, b, err)
		}
		if field == "revision" && b.Findings[0].Evidence[0].Consumer != "worker" {
			t.Fatalf("declared field should rank first: %+v", b.Findings[0])
		}
		for i, e := range b.Findings[0].Evidence {
			want := "unverified"
			if field == "revision" && e.Consumer == "worker" {
				want = "declared"
				if i != 0 || e.Declaration != manifest || e.Call != "services/worker/client.ts:1" {
					t.Fatalf("lost declaration %+v", e)
				}
			}
			if e.FieldUsage != want {
				t.Fatalf("%s: %+v", field, e)
			}
		}
	}
}

func TestBreakingRuleSummaryUsesWholeReviewAndRetrievableIDs(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/catalog/openapi.yaml"
	const header = "openapi: 3.0.3\ninfo: {title: Catalog, version: '1'}\npaths:\n"
	before := header
	for _, path := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		before += "  /" + path + ": {get: {responses: {'200': {description: ok}}}}\n"
	}
	p.write(file, before+`  /last:
    get:
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  title: {type: string}
`)
	p.save()
	p.write(file, header+`  /last:
    get:
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties: {}
`)
	head := p.save()
	first := localSession(t, p.dir, []string{
		`{"name":"tessera_review","arguments":{"limit":1}}`,
		`{"name":"tessera_review","arguments":{"limit":1,"offset":5}}`,
	}, "--head", head)
	var a, z reviewBrief
	if json.Unmarshal(first[0].Result.Structured, &a) != nil || json.Unmarshal(first[1].Result.Structured, &z) != nil || len(a.BreakingRules) != 2 || a.BreakingRules[0].Count != 7 || a.BreakingRules[1].Count != 1 || a.BreakingRules[1].Rule != "RESPONSE_FIELD_REMOVED" || a.Next != 1 || a.Coverage.Breaking != 8 || a.Gate != "fail" || !slices.Equal(a.BreakingRules, z.BreakingRules) {
		t.Fatalf("unexpected rule summary %s %s", first[0].Result.Structured, first[1].Result.Structured)
	}
	for _, rule := range a.BreakingRules {
		detail := localSession(t, p.dir, []string{`{"name":"tessera_review","arguments":{"finding_id":"` + rule.FindingID + `"}}`}, "--head", head)
		var r reviewBrief
		if json.Unmarshal(detail[0].Result.Structured, &r) != nil || len(r.Findings) != 1 || r.Findings[0].ID != rule.FindingID || r.Findings[0].Rule != rule.Rule || len(r.BreakingRules) > 0 || r.Total != a.Total || r.Gate != a.Gate {
			t.Fatalf("bad detail %s", detail[0].Result.Structured)
		}
	}
}

func TestBreakingRuleSummaryExcludesUnverifiedEvidenceAndBoundsTies(t *testing.T) {
	b := reviewBrief{Coverage: briefCoverage{Breaking: 7}}
	for _, code := range []string{"G", "F", "C", "A", "D", "B", "E"} {
		b.Findings = append(b.Findings, briefFinding{Kind: "breaking", Rule: code, ID: code})
	}
	b.Findings = append(b.Findings, briefFinding{Kind: "incomplete", Rule: "INVALID_CONTRACT"}, briefFinding{Kind: "warning", Rule: "A"}, briefFinding{Kind: "http_route", Rule: "REGISTRATION_MISSING"})
	b.summarizeRules()
	if len(b.BreakingRules) != 5 || b.OtherRules != 2 || b.BreakingRules[0].Rule != "A" || b.BreakingRules[0].Count != 1 || b.BreakingRules[4].Rule != "E" {
		t.Fatal(b.BreakingRules)
	}
	small := reviewBrief{Coverage: briefCoverage{Breaking: 5}, Findings: b.Findings[:5]}
	small.summarizeRules()
	if len(small.BreakingRules) != 0 {
		t.Fatal(small.BreakingRules)
	}
}

package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wire"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

func TestBriefRanksLinkedDecodersAndPaginatesRemainingCodecs(t *testing.T) {
	site := WireSite{Change: wire.Change{Type: "Message", Field: "ID", PreviousLocation: "base.go:5", Location: "new.go:6"},
		Calls: []WireCall{{Role: "response", Operation: "GET /me", Decode: "read.go:2"}},
		Uses:  []wireuse.Use{{Kind: "JSON decode", Location: "read.go:2"}, {Kind: "JSON encode", Location: "write.go:8"}, {Kind: "JSON decode", Location: "read.go:15"}, {Kind: "JSON decode", Location: "read.go:16"}}}
	r := Report{WireScan: &WireScan{Packages: 2, Groups: []WireGroup{
		{Kind: "removed", Before: "name", Changes: []WireSite{{}, {}, {}}},
		{Kind: "renamed", Before: "id", After: "uid", Candidate: true, Changes: []WireSite{site}},
	}}}
	first, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || first.Status != "needs_review" || first.Gate != "pass" || first.Omitted != 1 || first.Next != 1 {
		t.Fatalf("first %+v %v", first, err)
	}
	f := first.Findings[0]
	if f.More != 1 || len(f.Evidence) != 3 || f.Evidence[0].Operation != "GET /me" || f.Evidence[1].Encode != "write.go:8" || f.Evidence[2].Decode != "read.go:15" {
		t.Fatalf("codecs %+v", f)
	}
	next, err := r.Brief(BriefPage{Limit: 5, Offset: 3, ID: f.ID}, true)
	if err != nil || next.Gate != "fail" || next.Status != first.Status || next.Next != 0 || next.Findings[0].Evidence[0].Decode != "read.go:16" {
		t.Fatalf("detail %+v %v", next, err)
	}
}

func TestBriefPreservesGapsAndScopesCallers(t *testing.T) {
	r := Report{Breaking: 1, Invalid: 1, CallerScan: &CallerScan{}, Files: []File{
		{Path: "bad.yaml", Error: "project-private text"},
		{Path: "catalog.yaml", callerIncomplete: true, CallerNote: "Skipped operations with more than one matching interface.", Diff: &domain.DiffResult{Changes: []domain.DiffChange{
			{Operation: "GET /products", Severity: domain.SeverityBreaking, Message: "removed", Code: "REMOVED"},
		}}, Callers: []domain.InferredDepInfo{{Consumer: "wrong", OperationKey: "GET /books"}}},
	}}
	b, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || b.Total != 2 || b.Gate != "fail" || b.Status != "breaking" || b.Coverage.Callers != "partial" || b.Coverage.Invalid != 1 || len(b.Unknowns) < 3 || len(b.Findings[0].Evidence) != 0 {
		t.Fatalf("coverage %+v %v", b, err)
	}
	b, err = r.Brief(BriefPage{Limit: 1, Offset: 1}, false)
	if err != nil || strings.Contains(b.Findings[0].Summary, "private") {
		t.Fatalf("raw errors exposed %+v %v", b, err)
	}
	r = Report{WireScan: &WireScan{Error: "cannot compare"}}
	b, err = r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || b.Status != "incomplete" || b.Gate != "pass" || b.Coverage.WireGaps != 1 {
		t.Fatalf("wire gap %+v %v", b, err)
	}
}

func TestBriefShowsSharedOperationsWithoutObservedCallers(t *testing.T) {
	r := Report{Files: []File{{Path: "books.proto", Diff: &domain.DiffResult{Changes: []domain.DiffChange{
		{Severity: domain.SeverityWarning, Direction: "response", AffectedOperations: []string{"books/List", "books/Get"}, FieldPath: "author"},
	}}}}}
	b, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || len(b.Findings) != 1 {
		t.Fatalf("brief %+v %v", b, err)
	}
	f := b.Findings[0]
	if f.Field != "author" || f.Direction != "response" || len(f.Evidence) != 2 || f.Evidence[1].Operation != "books/Get" || f.Evidence[1].Consumer != "" {
		t.Fatalf("shared operations: %+v", f)
	}
}

func TestBriefRanksEvidenceBeforeGapsWithoutHidingGate(t *testing.T) {
	r := Report{Invalid: 1, Files: []File{{Path: "candidate.yaml", beforeName: "base.yaml",
		Error: "parse old openapi spec: invalid OpenAPI YAML/JSON: yaml: unmarshal errors:\n  line 81: mapping key \"secret\" already defined at line 23"}},
		WireScan: &WireScan{Issues: []wire.Issue{{Location: "codec.go", Message: "custom decoder"}},
			Groups: []WireGroup{{Before: "currency", Kind: "removed", Changes: []WireSite{{Calls: []WireCall{{Role: "response", Operation: "GET /book"}}}}}}},
	}
	b, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || b.Gate != "fail" || b.Status != "incomplete" || b.Omitted != 2 || b.Coverage.WireGaps != 1 || b.Findings[0].Kind != "go_json" {
		t.Fatalf("missed evidence %+v %v", b, err)
	}
	u := strings.Join(b.Unknowns, " ")
	if !strings.Contains(u, "baseline") || !strings.Contains(u, "base.yaml") || !strings.Contains(u, "23 and 81") || strings.Contains(u, "secret") {
		t.Fatalf("incorrect gap %q", u)
	}
	if historyPriority(HistoryEntry{Issues: 1}) <= historyPriority(HistoryEntry{Groups: 1}) {
		t.Fatal("coverage alone outranked a testable change")
	}
	r.Files = nil
	r.Invalid = 0
	r.WireScan.Groups[0].Changes[0].Calls = nil
	b, err = r.Brief(BriefPage{Limit: 1}, false)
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
		b, err := r.Brief(BriefPage{Limit: 1}, false)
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

func TestBreakingRuleSummaryExcludesUnverifiedEvidenceAndBoundsTies(t *testing.T) {
	b := Brief{Coverage: BriefCoverage{Breaking: 7}}
	for _, code := range []string{"G", "F", "C", "A", "D", "B", "E"} {
		b.Findings = append(b.Findings, BriefFinding{Kind: "breaking", Rule: code, ID: code})
	}
	b.Findings = append(b.Findings, BriefFinding{Kind: "incomplete", Rule: "INVALID_CONTRACT"}, BriefFinding{Kind: "warning", Rule: "A"}, BriefFinding{Kind: "http_route", Rule: "REGISTRATION_MISSING"})
	b.summarizeRules()
	if len(b.BreakingRules) != 5 || b.OtherRules != 2 || b.BreakingRules[0].Rule != "A" || b.BreakingRules[0].Count != 1 || b.BreakingRules[4].Rule != "E" {
		t.Fatal(b.BreakingRules)
	}
	small := Brief{Coverage: BriefCoverage{Breaking: 5}, Findings: b.Findings[:5]}
	small.summarizeRules()
	if len(small.BreakingRules) != 0 {
		t.Fatal(small.BreakingRules)
	}
}

func TestFreezeRequiresCompletedScans(t *testing.T) {
	for _, r := range []Report{
		{freeze: true},
		{freeze: true, RouteScan: &RouteScan{Error: "not scanned"}},
		{freeze: true, RouteScan: &RouteScan{}, WireScan: &WireScan{Error: "not scanned"}},
	} {
		b, err := r.Brief(BriefPage{Limit: 1}, false)
		if err != nil || b.Status != "incomplete" || b.Gate != "fail" || b.GateReason == "" || !b.Freeze {
			t.Fatalf("incomplete freeze: %+v %v", b, err)
		}
	}
}

func TestReviewIdentityIncludesHiddenRows(t *testing.T) {
	site := WireSite{Change: wire.Change{Type: "Message", Field: "ID", PreviousLocation: "base.go:5", Location: "new.go:6"}}
	for _, line := range []string{"1", "2", "3", "4"} {
		site.Uses = append(site.Uses, wireuse.Use{Kind: "JSON decode", Location: "read.go:" + line})
	}
	r := Report{WireScan: &WireScan{Packages: 1, Groups: []WireGroup{{Kind: "removed", Before: "id", Changes: []WireSite{site}}}}}
	first, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || first.Findings[0].More != 1 {
		t.Fatalf("first %+v %v", first, err)
	}
	page := BriefPage{Limit: 1, Offset: 3, ExpectedReview: first.ReviewID, ID: first.Findings[0].ID}
	if _, err := r.Brief(page, false); err != nil {
		t.Fatal(err)
	}
	site.Uses[3].Location = "read.go:7"
	if _, err := r.Brief(page, false); err == nil {
		t.Fatal("accepted changed evidence beyond preview")
	}
	partial := &PartialReview{all: []PartialHint{{Rule: "one"}, {Rule: "two"}}}
	r = Report{Invalid: 1, Files: []File{{Error: "bad", Path: "spec.yaml", Partial: partial.page(1, 0)}}}
	b, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	page = BriefPage{Limit: 1, Offset: 1, ID: b.Findings[0].ID, ExpectedReview: b.ReviewID}
	if _, err := r.Brief(page, false); err != nil {
		t.Fatal(err)
	}
	partial.all[1].Rule = "other"
	if _, err := r.Brief(page, false); err == nil {
		t.Fatal("accepted changed partial hints beyond preview")
	}
}

func TestHistoryWireIDSurvivesReaderRanking(t *testing.T) {
	// Different sender shapes can be grouped under the same renamed key.
	// Only the detailed review sees the reader from the second model.
	g := WireGroup{Kind: "renamed", Before: "id", After: "order_id", Changes: []WireSite{
		{Change: wire.Change{Type: "Order", Field: "ID", BeforeShape: "number", AfterShape: "number"}},
		{Change: wire.Change{Type: "Item", Field: "ID", BeforeShape: "string", AfterShape: "string"}},
	}}
	r := Report{WireScan: &WireScan{Packages: 2, Groups: []WireGroup{g}}}
	var row HistoryEntry
	row.summarize(&r)
	if row.Example.FindingID == "" || row.Example.Rule != "JSON_RENAMED" {
		t.Fatal(row)
	}
	g.Changes[1].Calls = []WireCall{{Role: "response", Operation: "GET /items", Decode: "client.go:6"}}
	page, err := r.Brief(BriefPage{ID: row.Example.FindingID, Limit: 1}, false)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].ID != row.Example.FindingID ||
		len(page.Findings[0].Evidence) != 1 || page.Findings[0].Evidence[0].Decode != "client.go:6" {
		t.Fatal(page, err)
	}
}

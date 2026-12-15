package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

const partialSpec = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /conflicting:
    get: {}
  /books:
    post:
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                name: {type: string, minLength: 1}
`

func TestBlockedComparisonRetainsIndependentHint(t *testing.T) {
	const duplicate = "  /conflicting:\n    post: {description: hidden-document-text}\n"
	for _, tc := range []struct{ name, old, new string }{
		{"baseline", duplicate, ""}, {"candidate", "", duplicate}, {"both", duplicate, duplicate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRangeFixture(t)
			const path = "services/catalog/openapi.yaml"
			p.write(path, partialSpec+tc.old)
			p.save()
			p.write(path, strings.Replace(partialSpec, "minLength: 1", "minLength: 1, maxLength: 128", 1)+tc.new)
			head := p.save()
			got := localSession(t, p.dir, []string{`{"name":"tessera_review"}`, `{"name":"tessera_review","arguments":{"freeze":true}}`}, "--head", head)
			for i, reply := range got {
				var b reviewBrief
				raw := reply.Result.Structured
				if json.Unmarshal(raw, &b) != nil || b.Status != "incomplete" || b.Gate != "fail" || b.Freeze != (i == 1) || b.Coverage.Invalid != 1 || b.Coverage.Breaking != 0 || len(b.Findings) != 1 || b.Findings[0].Rule != "INVALID_CONTRACT" || strings.Contains(string(raw), "hidden-") {
					t.Fatalf("changed strict verdict: %s", raw)
				}
				partial := b.Findings[0].Partial
				if partial == nil || partial.Excluded != 1 || len(partial.Hints) != 1 || partial.Hints[0] != (partialHint{Rule: "REQUEST_CONSTRAINT_TIGHTENED", Operation: "POST /books", Field: "name", Summary: "maxLength unbounded → 128", Test: "Compare both versions locally with 128 and 129 characters in name."}) {
					t.Fatalf("missing diagnostic: %s", raw)
				}
			}
			raw, err := runCLI(t, "review", p.dir, "--head", head, "-f", "json")
			var report reviewReport
			if err == nil || json.Unmarshal([]byte(raw), &report) != nil || len(report.Files) != 1 || report.Files[0].Diff != nil || report.Files[0].Partial == nil || report.Files[0].Error == "" {
				t.Fatalf("partial counted as validated: %s", raw)
			}
			out, err := runCLI(t, "review", p.dir, "--head", head)
			if err == nil || !strings.Contains(out, "Possible changes outside duplicate paths") || !strings.Contains(out, "POST /books") || !strings.Contains(out, "maxLength unbounded → 128") {
				t.Fatalf("table: %s", out)
			}
		})
	}
}

func TestPartialReviewDoesNotSuggestCompatibilityOrLeakValues(t *testing.T) {
	const invalid = partialSpec + "  /conflicting:\n    get: {}\n"
	if p := diagnoseDuplicatePaths(invalid, partialSpec); p != nil {
		t.Fatalf("hint about excluded operation: %+v", p)
	}
	if p := diagnoseDuplicatePaths(invalid, "paths: {"); p != nil {
		t.Fatalf("hint about corrupt input: %+v", p)
	}
	change := domain.DiffChange{Code: "REQUEST_CONSTRAINT_TIGHTENED", Path: "POST /books.request.body.name.maxLength", OldValue: "private-value", NewValue: "128"}
	if v := hintSummary(change); v != "request constraint tightened" {
		t.Fatal(v)
	}
}

func TestReviewBoundaryChecks(t *testing.T) {
	for _, tc := range []struct{ bound, value, field, want string }{
		{"maxLength", "0", "label", "0 and 1 characters"},
		{"minLength", "10", "label", "9 and 10 characters"},
		{"maxItems", "4", "rows", "4 and 5 items"},
		{"minItems", "1", "rows", "0 and 1 items"},
		{"maxItems", "4000000", "rows", ""},
		{"minItems", "0", "rows", ""},
		{"minItems", "-5", "rows", ""},
		{"maxLength", "1.5", "rows", ""},
		{"maxLength", "8", "rows?private", ""},
		{"maximum", "80", "rows", ""},
	} {
		ch := domain.DiffChange{Code: "REQUEST_CONSTRAINT_TIGHTENED", Path: "body." + tc.field + "." + tc.bound, FieldPath: tc.field, NewValue: tc.value}
		got := boundaryTest(ch)
		if (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
			t.Errorf("%+v got %q", tc, got)
		}
		ch.Code = "RESPONSE_CONSTRAINT_RELAXED"
		if boundaryTest(ch) != "" {
			t.Errorf("suggested a request test for a response")
		}
	}
}

func TestCompleteReviewSuggestsBoundaryCheck(t *testing.T) {
	p := newRangeFixture(t)
	const path = "services/catalog/openapi.yaml"
	p.write(path, partialSpec)
	p.save()
	p.write(path, strings.Replace(partialSpec, "minLength: 1", "minLength: 1, maxLength: 64", 1))
	head := p.save()
	raw, err := runCLI(t, "review", p.dir, "--head", head, "-f", "brief")
	var b reviewBrief
	if err == nil || json.Unmarshal([]byte(raw), &b) != nil || b.Status != "breaking" || b.Coverage.Breaking != 1 || !strings.Contains(b.NextAction, "64 and 65 characters in name") {
		t.Fatalf("complete review: %s", raw)
	}
}

func TestPartialReviewCollectsBoundedSafeOperations(t *testing.T) {
	const header = "openapi: 3.0.3\npaths:\n  /duplicate: {}\n  /duplicate: {}\n"
	before := header
	for _, path := range []string{"a", "b", "c", "d", "e", "f", "@private@example.invalid"} {
		before += "  /" + path + ": {get: {}}\n"
	}
	got := diagnoseDuplicatePaths(before, header)
	if got == nil || len(got.Hints) != 5 || got.Omitted != 2 || got.Excluded != 1 {
		t.Fatalf("unexpected counts: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatalf("unexpected report: %s %v", raw, err)
	}
}

func TestPartialReviewPagesByFindingID(t *testing.T) {
	p := newRangeFixture(t)
	const path = "services/catalog/openapi.yaml"
	const header = "openapi: 3.0.3\npaths:\n  /duplicate: {}\n  /duplicate: {}\n"
	before := header
	for _, route := range []string{"@private@example.invalid", "a", "b", "c", "d", "e", "f", "g", "h"} {
		before += "  /" + route + ": {get: {}}\n"
	}
	p.write(path, before)
	p.save()
	p.write(path, header)
	head := p.save()
	read := func(args string) reviewBrief {
		t.Helper()
		got := localSession(t, p.dir, []string{`{"name":"tessera_review","arguments":{` + args + `}}`}, "--head", head)
		var b reviewBrief
		raw := got[0].Result.Structured
		if json.Unmarshal(raw, &b) != nil || len(b.Findings) != 1 || b.Findings[0].Partial == nil || b.Gate != "fail" || b.Coverage.Breaking != 0 || strings.Contains(string(raw), "private") {
			t.Fatalf("bad brief: %s", raw)
		}
		return b
	}
	first := read("")
	f := first.Findings[0]
	if first.Next != 0 || f.Partial.Next != 5 || f.Partial.Filtered != 1 || len(f.Partial.Hints) != 5 {
		t.Fatalf("preview: %+v", f.Partial)
	}
	arg := `"finding_id":"` + f.ID + `","limit":2,"offset":`
	for _, tc := range []struct {
		offset string
		next   int
		want   string
	}{
		{"5", 7, "GET /f,GET /g"}, {"7", 0, "GET /h"}, {"90", 0, ""},
	} {
		page := read(arg + tc.offset)
		partial := page.Findings[0].Partial
		var ops []string
		for _, hint := range partial.Hints {
			ops = append(ops, hint.Operation)
		}
		if page.Next != tc.next || partial.Next != tc.next || strings.Join(ops, ",") != tc.want || partial.Filtered != 1 || page.Findings[0].ID != f.ID {
			t.Fatalf("offset %s: %+v", tc.offset, partial)
		}
	}
}

func TestHistoryDistinguishesPartialHintsFromRepeatedErrors(t *testing.T) {
	p := newRangeFixture(t)
	const file = "catalog/openapi.yaml"
	const duplicate = "  /conflicting:\n    get: {description: hidden-duplicate}\n"
	original := partialSpec + duplicate
	p.write(file, original)
	p.save()
	changed := strings.Replace(original, "minLength: 1", "minLength: 1, maxLength: 128", 1)
	p.write(file, changed)
	hint := p.save()
	p.write(file, strings.Replace(changed, "hidden-duplicate", "hidden-new-text", 1))
	newest := p.save()
	h, err := recentHistory(t.Context(), p.dir, newest)
	if err != nil || h.Compared != 2 || h.Incomplete != 2 || len(h.Entries) != 2 {
		t.Fatalf("bad history %+v %v", h, err)
	}
	if recent := h.Entries[0]; recent.Head != newest || recent.Invalid != 1 || recent.PartialHints != 0 || recent.Summary != "Contract validation failed" {
		t.Fatalf("plain invalid %+v", recent)
	}
	e := h.Entries[1]
	if e.Head != hint || e.Invalid != 1 || e.PartialHints != 1 || e.Breaking != 0 || e.Summary != "Provisional hint · POST /books · name · maxLength unbounded → 128" {
		t.Fatalf("hint %+v", e)
	}
	got := localSession(t, p.dir, []string{
		`{"name":"tessera_history","arguments":{"limit":1}}`,
		`{"name":"tessera_review","arguments":{"commit":"` + hint + `"}}`,
	})
	var page struct {
		History reviewHistory `json:"history"`
		Next    int           `json:"next_offset"`
		Note    string        `json:"note"`
	}
	if json.Unmarshal(got[0].Result.Structured, &page) != nil || page.Next != 1 || len(page.History.Entries) != 1 || page.History.Entries[0].Head != hint || !strings.Contains(page.Note, "provisional") || strings.Contains(string(got[0].Result.Structured), "hidden-") {
		t.Fatalf("bad page %s", got[0].Result.Structured)
	}
	var review reviewBrief
	if json.Unmarshal(got[1].Result.Structured, &review) != nil || review.Gate != "fail" || review.Status != "incomplete" || review.Coverage.Breaking != 0 || len(review.Findings) != 1 || review.Findings[0].Partial == nil {
		t.Fatalf("bad verdict %s", got[1].Result.Structured)
	}
}

func TestHistoryCountsDisplayableHintsAcrossMixedFiles(t *testing.T) {
	const header = "openapi: 3.0.3\npaths:\n  /duplicate: {}\n  /duplicate: {}\n"
	before := header
	for _, route := range []string{"a", "b", "c", "d", "e", "f", "@private@example.invalid"} {
		before += "  /" + route + ": {get: {}}\n"
	}
	p := newRangeFixture(t)
	p.write("a/openapi.yaml", partialSpec)
	p.write("b/openapi.yaml", before)
	p.write("c/openapi.yaml", before)
	p.save()
	p.write("a/openapi.yaml", "openapi: 3.0.3\ninfo: {title: Catalog, version: '2'}\npaths: {}\n")
	p.write("b/openapi.yaml", header)
	p.write("c/openapi.yaml", header)
	head := p.save()
	h, err := recentHistory(t.Context(), p.dir, head)
	if err != nil || len(h.Entries) != 1 {
		t.Fatalf("history %+v %v", h, err)
	}
	e := h.Entries[0]
	if e.Breaking == 0 || e.PartialHints != 12 || e.Invalid != 2 || e.Summary != "Breaking contract change in a/openapi.yaml" {
		t.Fatalf("mixed %+v", e)
	}
}

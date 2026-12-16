package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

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
	h, err := RecentHistory(t.Context(), p.dir, head)
	if err != nil || len(h.Entries) != 1 {
		t.Fatalf("history %+v %v", h, err)
	}
	e := h.Entries[0]
	if e.Breaking == 0 || e.PartialHints != 12 || e.Invalid != 2 || e.Summary != "Breaking contract change in a/openapi.yaml" {
		t.Fatalf("mixed %+v", e)
	}
}

package cli

import (
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wire"
	"github.com/ashita-ai/tessera/internal/wireuse"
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

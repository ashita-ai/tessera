package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCallerHintsRequireUniqueOperation(t *testing.T) {
	spec := discovery.AutoDetectSpec{ServiceName: "books", RelPath: "one.yaml", Content: callerSpec, Protocol: domain.ProtocolOpenAPI}
	found := &discovery.AutoDetectResult{Specs: []discovery.AutoDetectSpec{spec}, Dependencies: []domain.InferredDepInfo{
		{Consumer: "coarse", Producer: "books", OperationKey: "*", Source: "code:http"},
		{Consumer: "exact", Producer: "books", OperationKey: "GET /bookmarks", Source: "code:http"},
		{Consumer: "elsewhere", Producer: "another", OperationKey: "GET /bookmarks", Source: "code:http"},
	}}
	spec.RelPath = "two.yaml"
	found.Specs = append(found.Specs, spec)
	file := File{beforeName: "one.yaml", Diff: &domain.DiffResult{IsBreaking: true, Changes: []domain.DiffChange{{Code: "CONTRACT_REMOVED", Severity: domain.SeverityBreaking}}}}
	report := Report{Files: []File{file}}
	index := indexReviewCallers(found)
	report.matchCallers(&index)
	if f := report.Files[0]; len(f.Callers) != 0 || !strings.Contains(f.CallerNote, "more than one") {
		t.Fatalf("ambiguous caller match: %+v", f)
	}
	found.Specs = found.Specs[:1]
	report.Files[0] = file
	index = indexReviewCallers(found)
	report.matchCallers(&index)
	if c := report.Files[0].Callers; len(c) != 1 || c[0].Consumer != "exact" {
		t.Fatalf("expected one exact caller: %v", c)
	}
	found.Specs[0].Content += "paths: {}\n"
	report.Files[0] = file
	index = indexReviewCallers(found)
	report.matchCallers(&index)
	if f := report.Files[0]; len(f.Callers) != 0 || !strings.Contains(f.CallerNote, "already defined") {
		t.Fatalf("missing reason for unreliable base contract: %+v", f)
	}
}

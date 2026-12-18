package localreview

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestPinnedIndexesIndependentOfEntryPoint(t *testing.T) {
	f := newRangeFixture(t)
	const file = "main.go"
	f.write(file, strings.ReplaceAll(responseWriterFixture, "/items", "/old"))
	base := f.save()
	f.write(file, responseWriterFixture)
	head := f.save()
	f.write(file, strings.ReplaceAll(responseWriterFixture, "/items", "/new"))
	ctx := t.Context()
	var want string
	for _, first := range []string{"review", "context", "impact"} {
		p, err := NewProject(ctx, f.dir, base, head, true, true)
		if err != nil {
			t.Fatal(err)
		}
		switch first {
		case "review":
			_, err = p.Review(ctx, mcp.ReviewRequest{})
		case "context":
			_, err = p.Context(ctx, "", 1, 0)
		case "impact":
			_, err = p.Impact(ctx, file, 0, 1, 0)
		}
		if err != nil || p.pinnedContext == nil || p.impact == nil {
			t.Fatalf("%s did not index both views: %v", first, err)
		}
		before := p.sourceIndexes
		hits, err := p.Context(ctx, "/items", 10, 0)
		if err != nil || hits.(CheckoutContext).TotalMatches == 0 {
			t.Fatalf("%s context %v %v", first, hits, err)
		}
		impact, err := p.Impact(ctx, file, 0, 10, 0)
		if err != nil || impact.(ImpactReport).Total == 0 || p.sourceIndexes != before {
			t.Fatalf("%s impact %v %v", first, impact, err)
		}
		raw, err := json.Marshal([]any{hits, impact})
		if err != nil || strings.Contains(string(raw), "/old") || strings.Contains(string(raw), "/new") || want != "" && string(raw) != want {
			t.Fatalf("%s changed evidence: %s %v", first, raw, err)
		}
		want = string(raw)
	}
	p, err := NewProject(ctx, f.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.scanIndexes(cancelled, nil); !errors.Is(err, context.Canceled) || p.sourceIndexes != (sourceIndexes{}) {
		t.Fatalf("cancelled discovery published results: %v", err)
	}
	p.retainIndexes(sourceIndexes{impact: &impactIndex{wireTruncated: true}})
	if p.impact != nil {
		t.Fatal("retained a file-specific wire fallback")
	}
	if _, err := p.impactAt(ctx, base, file, 0, 5, 0); err != nil || p.sourceIndexes != (sourceIndexes{}) {
		t.Fatalf("different commit populated target indexes: %v", err)
	}
}

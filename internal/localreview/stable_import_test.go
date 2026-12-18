package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

const wireMetadata = "package model\ntype Metadata struct { Page int `json:\"page\"` }\n"
const wireCodec = "package model\nfunc (Metadata) MarshalJSON() ([]byte,error){return nil,nil}\n"

func wrapperSource(key string) string {
	return "package shop\nimport meta \"example.test/shop/model\"\ntype Envelope struct {\n *meta.Metadata\n ID string `json:\"" + key + "\"`\n}\n"
}

func TestStableImportReviewAndHistory(t *testing.T) {
	t.Run("plain", func(t *testing.T) { checkStableWrapper(t, wrapperSource) })
	t.Run("generic", func(t *testing.T) {
		checkStableWrapper(t, func(key string) string {
			code := strings.Replace(wrapperSource(key), "Envelope struct", "Envelope[T any] struct", 1)
			return strings.Replace(code, "\n}", "\n Records []T `json:\"records\"`\n}", 1)
		})
	})
}

func checkStableWrapper(t *testing.T, source func(string) string) {
	t.Helper()
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/shop\n")
	p.write("api/order.go", source("id"))
	p.write("model/data.go", wireMetadata)
	p.write("model/helper.go", "package model\nconst Count=1\n")
	base := p.save()
	p.write("api/order.go", source("number"))
	p.write("model/helper.go", "package model\nconst Count=2\n")
	// A file absent from the index must not influence a tracked comparison.
	p.write("model/untracked.go", wireCodec)
	ctx := t.Context()
	check := func(head string) {
		t.Helper()
		project, err := NewProject(ctx, p.dir, base, head, false, false)
		if err != nil {
			t.Fatal(err)
		}
		req := mcp.PreflightRequest{File: "api/order.go", Line: 5, ExpectedBase: base, Freeze: true}
		report := runPreflight(t, project, req).MatchedReview
		if report == nil || report.Gate != "fail" || report.MatchedTotal != 1 || report.Findings[0].Rule != "JSON_RENAMED" {
			t.Fatalf("rename %+v", report)
		}
		req.Line = 4
		if hit := runPreflight(t, project, req).MatchedReview; hit == nil || hit.MatchedTotal != 0 {
			t.Fatalf("unchanged embedding %+v", hit)
		}
	}
	check("")
	p.git("add", "api/order.go", "model/helper.go")
	p.git("commit", "-qm", "rename")
	head := p.git("rev-parse", "HEAD")
	p.write("model/helper.go", wireCodec)
	check(head)
	history, err := RecentHistory(ctx, p.dir, head)
	if err != nil || len(history.Entries) != 1 || history.Entries[0].Groups != 1 || history.Entries[0].Issues != 0 || history.Entries[0].Example.Rule != "JSON_RENAMED" {
		t.Fatal(history, err)
	}
	row := history.Entries[0]
	r, err := Review(ctx, p.dir, Options{Base: base, Head: head, Routes: true})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := r.Brief(BriefPage{ID: row.Example.FindingID, Limit: 1}, false)
	if err != nil || len(opened.Findings) != 1 || opened.Findings[0].ID != row.Example.FindingID || opened.Findings[0].Rule != "JSON_RENAMED" {
		t.Fatal(opened, err)
	}
	// A tracked method added outside the declaration file changes the
	// result even though the struct and its promoted keys did not change.
	r, err = Review(ctx, p.dir, Options{Base: base})
	if err != nil || r.WireScan == nil || len(r.WireScan.Issues) == 0 || len(r.WireScan.Groups) != 0 {
		t.Fatal(err, r)
	}
}

func TestStableImportBoundaries(t *testing.T) {
	for _, test := range []struct{ name, file, source string }{
		{"nested module", "model/go.mod", "module example.test/shop/model\n"},
		{"generated method", "model/helper.pb.go", wireCodec},
		{"missing module", "go.mod", "module outside.test/other\n"},
		{"malformed sibling", "model/helper.go", "package model\ntype Bad struct{"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("go.mod", "module example.test/shop\n")
			p.write("api/order.go", wrapperSource("id"))
			p.write("model/data.go", wireMetadata)
			p.write(test.file, test.source)
			base := p.save()
			p.write("api/order.go", wrapperSource("number"))
			head := p.save()
			for _, commit := range []string{"", head} {
				r, err := Review(t.Context(), p.dir, Options{Base: base, Head: commit})
				if err != nil || r.WireScan == nil || len(r.WireScan.Issues) != 1 || len(r.WireScan.Groups) != 0 {
					t.Fatal(err, r)
				}
			}
		})
	}
}

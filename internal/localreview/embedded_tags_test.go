package localreview

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/wire"
)

func TestReviewEmbeddedTagAcrossTrackedPackages(t *testing.T) {
	p := newRangeFixture(t)
	const outer = "catalog/book.go"
	const inner = "model/info.go"
	const title = "Title string `json:\"title\"`"
	p.write("go.mod", "module example.test/store\n")
	p.write(outer, "package catalog\ntype Book struct { "+title+" }\n")
	p.write(inner, "package model\ntype Info struct {\n "+title+"\n}\ntype Other struct{}\n")
	base := p.save()
	p.write(outer, "package catalog\nimport \"example.test/store/model\"\ntype Book struct{\n model.Info\n}\n")
	p.write("model/untracked.go", "package model\ntype Info struct{}")
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.PreflightRequest{File: inner, Line: 3, ExpectedBase: base, Freeze: true}
	m := runPreflight(t, project, req).MatchedReview
	if m == nil || m.MatchedTotal != 1 || m.Gate != "fail" || m.Status != "incomplete" || m.Coverage.Breaking != 0 {
		t.Fatalf("gap %+v", m)
	}
	f := m.Findings[0]
	e := f.Evidence[0]
	if f.Rule != "GO_JSON_GAP" || f.FieldTest != nil || e.JSONKey != "title" || e.Base != outer+":2" || e.FieldUsage != "unverified" || e.Embedded == nil || e.Embedded.Declaration != inner+":3" || e.Embedded.Embedding != outer+":4" || e.Embedded.Symbol != "model.Info.Title" {
		t.Fatalf("finding %+v", f)
	}
	data, err := json.Marshal(m)
	if err != nil || strings.Contains(string(data), "example.test/store") {
		t.Fatal("leaked import")
	}
	req.Line = 5
	if x := runPreflight(t, project, req).MatchedReview; x.MatchedTotal != 0 {
		t.Fatalf("other type %+v", x)
	}
	p.git("add", outer)
	p.git("commit", "-qm", "embed")
	head := p.git("rev-parse", "HEAD")
	p.write(inner, "package model\ntype Info struct{}\n")
	r, err := Review(t.Context(), p.dir, Options{Base: base, Head: head, Routes: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Brief(BriefPage{Limit: 1}, false)
	if err != nil || b.Gate != "pass" || b.Findings[0].ID != f.ID || !strings.Contains(b.Markdown(), "model.Info.Title") {
		t.Fatalf("replay %+v %v", b, err)
	}
}

func TestEmbeddedTagLookupRetriesUnavailableSource(t *testing.T) {
	ref := &wire.EmbeddedSource{File: "store/book.go", Import: "example.test/store/model"}
	for _, tree := range []fstest.MapFS{
		{},
		{"store/go.mod": {Data: []byte("module example.test/store\n")}, "store/model/info.go": {Data: make([]byte, wireFileLimit+1)}},
	} {
		scan := &WireScan{Issues: []wire.Issue{{Embedding: ref}}}
		scan.linkEmbeddedTags(t.Context(), tree)
		if !scan.retryRead {
			t.Fatal("kept a failed embedded source lookup")
		}
	}
}

func TestEmbeddedDirectoryStaysInsideModule(t *testing.T) {
	tree := fstest.MapFS{"store/go.mod": {Data: []byte("module example.test/store\n")}, "store/sub/go.mod": {Data: []byte("module example.test/store/sub\n")}}
	for imported, want := range map[string]string{"example.test/store/model": "store/model", "example.test/store/sub/model": "", "example.test/store/../outside": "", "other.test/store/model": "", "example.test/store/catalog": ""} {
		ref := wire.EmbeddedSource{File: "store/catalog/book.go", Import: imported}
		if got := embeddedDirectory(tree, &ref); got != want {
			t.Errorf("%q got %q want %q", imported, got, want)
		}
	}
}

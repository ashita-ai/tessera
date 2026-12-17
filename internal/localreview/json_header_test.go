package localreview

import (
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestJSONDictionaryAndContractReview(t *testing.T) {
	p := newRangeFixture(t)
	p.write("seed.txt", "seed")
	base := p.save()
	p.write("dictionary.json", `{"openapi":7895,"info":104,"paths":25,"components":90210}`)
	p.write("good.json", `{"openapi":"3.0.3","info":{"title":"Example","version":"1"},"paths":{}}`)
	p.write("bad.json", `{"openapi":"3.0.3","info":{"title":"Example","version":"1"},"paths":{},"paths":{}}`)
	head := p.save()
	r, err := Review(t.Context(), p.dir, Options{Base: base, Head: head})
	if err != nil || len(r.Files) != 2 || r.Invalid != 1 || r.Files[0].Path != "bad.json" || r.Files[0].Error == "" ||
		r.Files[1].Path != "good.json" || r.Files[1].Error != "" {
		t.Fatalf("review %+v, %v", r, err)
	}
	p.write("good.json", `{"openapi":12545}`)
	r, err = Review(t.Context(), p.dir, Options{Base: head})
	if err != nil || len(r.Files) != 1 || r.Invalid != 1 || r.Files[0].Path != "good.json" {
		t.Fatalf("lost tracked contract %+v, %v", r, err)
	}
}

func TestQueryWatchKeepsGetAsControl(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const after = `openapi: 3.2.0
info: {title: Catalog, version: "1"}
paths:
  /books:
    get:
      responses: {'200': {description: OK}}
`
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(spec, after+"    query:\n      responses: {'200': {description: OK}}\n")
	base := p.save()
	p.write(spec, after)
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	b := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: base}).Review
	if b.Gate != "fail" || len(b.Findings) != 1 || b.Findings[0].Watch == nil || b.Findings[0].Operation != "QUERY /books" {
		t.Fatalf("%+v", b)
	}
	w := b.Findings[0].Watch
	result, err := project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: w.ExpectedBase, ExpectedHead: w.ExpectedHead, Service: w.Service, SpecPath: w.SpecPath, Operation: w.Operation, ControlOperation: "GET /books"})
	if err != nil {
		t.Fatal(err)
	}
	report := result.(AgentWatchReport)
	if report.Target.Signal != "breaking_contract" || report.Control == nil || report.Control.Signal != "none" || report.BaseCommit != base || report.HeadCommit != head {
		t.Fatal(report)
	}
}

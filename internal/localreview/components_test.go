package localreview

import (
	"strings"
	"testing"
)

func TestChangedFragmentOnly(t *testing.T) {
	p := newRangeFixture(t)
	const dir = "shop/"
	const shared = dir + "shared.yaml"
	const body = `components:
  schemas:
    Item: {type: string}
security: []
`
	const root = dir + "api.yaml"
	const spec = `openapi: 3.0.3
info: {title: shop, version: "1"}
paths:
  /items:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {$ref: 'shared.yaml#/components/schemas/Item'}
  /health:
    get:
      responses: {"204": {description: ok}}
`
	p.write(root, spec)
	p.write("other/api.yaml", spec)
	p.write(dir+"unrelated.yaml", strings.Replace(spec, "schema:", "example:", 1))
	p.write(shared, body)
	p.write(dir+"unreferenced.yaml", body)
	base := p.save()
	p.write(shared, strings.Replace(body, "string", "integer", 1))
	p.write(dir+"unreferenced.yaml", strings.Replace(body, "string", "number", 1))
	p.write(dir+"untracked.yaml", spec)
	check := func(head string, freeze bool) {
		t.Helper()
		r, err := Review(t.Context(), p.dir, Options{Base: base, Head: head, Freeze: freeze})
		if err != nil {
			t.Fatal(err)
		}
		if r.Invalid != 0 || r.Breaking != 0 || len(r.Files) > 0 || len(r.SharedComponents) != 1 || (r.GateError(false) != nil) != freeze {
			t.Fatalf("report %+v", r)
		}
		g := r.SharedComponents[0]
		if g.Contracts != 1 || g.Path != shared || g.Example != root+":11" {
			t.Fatal(g)
		}
		brief, err := r.Brief(BriefPage{Limit: 5}, false)
		if err != nil || brief.Status != "incomplete" || brief.Total != 1 || len(brief.Findings) != 1 || brief.Findings[0].Kind != "incomplete" || brief.Findings[0].Rule != "SHARED_COMPONENT_CHANGED" || brief.Coverage.SharedComponents != 1 || (brief.Gate == "fail") != freeze {
			t.Fatal(err, brief)
		}
		for op, want := range map[string]string{"GET /items": "incomplete", "GET /health": "none"} {
			watch := evaluateWatch(r, OperationWatch{SpecPath: root, Operation: op}, true, nil)
			if watch.Signal != want {
				t.Fatal(op, watch)
			}
		}
	}
	check("", false)
	check("", true)
	p.git("add", "-u")
	p.git("commit", "-qm", "edit fragment")
	head := p.git("rev-parse", "HEAD")
	// Leave the working copy with a second, edited contract during pinned checks.
	p.write(root, spec+"# changed on disk\n")
	check(head, true)
	h, err := RecentHistory(t.Context(), p.dir, head)
	if err != nil || h.Incomplete != 1 || len(h.Entries) != 1 || h.Entries[0].SharedComponents != 1 || !strings.Contains(h.Entries[0].Summary, "OpenAPI") {
		t.Fatal(h, err)
	}
	r, err := Review(t.Context(), p.dir, Options{Base: base})
	if err != nil || len(r.SharedComponents) != 0 || r.Invalid != 1 {
		t.Fatal("an edited root already has a verdict", err, r)
	}
}

func TestFragmentMovesAndDeletion(t *testing.T) {
	p := newRangeFixture(t)
	const root = `{"openapi":"3.1.0","info":{"title":"Shop","version":"1"},"paths":{"/store":{"get":{"responses":{"200":{"$ref":"./parts.json#/components/responses/Ok"}}}}}}`
	const fragment = `{"components":{"responses":{"Ok":{"description":"ok"}}}}`
	p.write("api.json", root)
	base := p.save()
	p.write("parts.json", fragment)
	added := p.save()
	p.git("mv", "parts.json", "renamed.json")
	moved := p.save()
	p.git("rm", "renamed.json")
	deleted := p.save()
	for _, pair := range []struct {
		base, head string
		n          int
	}{{base, added, 1}, {added, moved, 1}, {added, deleted, 1}, {moved, deleted, 0}} {
		r, err := Review(t.Context(), p.dir, Options{Base: pair.base, Head: pair.head})
		if err != nil || len(r.SharedComponents) != pair.n || pair.n != 0 && r.SharedComponents[0].Path != "parts.json" {
			t.Fatal(pair, r, err)
		}
	}
}

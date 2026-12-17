package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestPreflightComponentCoordinates(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/shop/api.yaml"
	const sibling = "services/shop/shared.yaml"
	const shared = `components:
  schemas:
    Item:
      type: string
      example: hidden-private
    Other: {type: integer}
  responses:
    List:
      description: ok
      content:
        application/json:
          schema: {$ref: '#/components/schemas/Item'}
`
	const src = `openapi: 3.0.3
info: {title: shop, version: "1"}
paths:
  /items:
    get:
      responses:
        "200": {$ref: './shared.yaml#/components/responses/List'}
  /health:
    get:
      responses:
        "204": {description: ok}
`
	p.write(spec, src)
	p.write(sibling, shared)
	p.save()
	p.write(sibling, strings.Replace(shared, "type: string", "type: number", 1))
	head := p.save()
	p.write(sibling, "components: {}")
	const call = `{"name":"tessera_impact","arguments":{"file":"services/shop/shared.yaml","line":4}}`
	batch := []string{
		`{"name":"tessera_preflight","arguments":{"file":"services/shop/shared.yaml","line":4,"freeze":true}}`,
		call,
		`{"name":"tessera_impact","arguments":{"file":"services/shop/shared.yaml","line":6}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/shop/api.yaml","line":9}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/shop/shared.yaml"}}`,
		`{"name":"tessera_repair","arguments":{}}`,
	}
	replies := localSession(t, p.dir, batch, "--head", head)
	first := preflightReply(t, replies[0])
	if first.Impact == nil || first.Status != "incomplete" || first.Impact.Total != 1 || first.Gate != "fail" || first.MatchedReview == nil || first.MatchedReview.MatchedTotal != 1 || first.MatchedReview.Findings[0].Rule != "SHARED_COMPONENT_CHANGED" || first.Head != head {
		t.Fatal(first)
	}
	if raw := string(replies[5].Result.Structured); !strings.Contains(raw, `"rule":"SHARED_COMPONENT_CHANGED"`) || !strings.Contains(raw, `"gate":"pass"`) || !strings.Contains(raw, `"incomplete":true`) || strings.Contains(raw, "hidden-private") {
		t.Fatal(raw)
	}
	for _, i := range []int{1, 4} {
		r := impactReply(t, replies[i])
		if r.Total != 1 || r.Status != "incomplete" || r.Commit != head || strings.Contains(string(replies[i].Result.Structured), "hidden-private") {
			t.Fatalf("%d %+v", i, r)
		}
		hit := r.Results[0]
		if hit.Operation != "GET /items" || !slices.Equal(hit.MatchedBy, []string{"sibling_reference"}) || hit.Contract != "invalid" || hit.Watch != nil || len(hit.Specs) != 1 {
			t.Fatal(hit)
		}
		s := hit.Specs[0]
		if s.Path != spec || !slices.Equal(s.ReferenceLines, []int{7}) || (i == 1) != slices.Equal(s.SiblingLines, []int{12}) {
			t.Fatal(s)
		}
	}
	if r := impactReply(t, replies[2]); r.Total != 0 || r.Status != "unresolved" {
		t.Fatal(r)
	}
	if r := impactReply(t, replies[3]); r.Total != 1 || r.Results[0].Operation != "GET /health" || r.Results[0].Specs[0].ReferenceLines != nil {
		t.Fatal(r)
	}
	if r := impactReply(t, localSession(t, p.dir, []string{call})[0]); r.Total != 0 {
		t.Fatal("stale fragment", r)
	}
	var out bytes.Buffer
	cmd := NewRootCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"preflight", "--local", p.dir, "--head", head, "-f", "text", sibling + ":4"})
	if err := cmd.ExecuteContext(t.Context()); err != nil || !strings.Contains(out.String(), "$ref lines [7]") || !strings.Contains(out.String(), "lines [12] in the queried file") {
		t.Fatal(err, out.String())
	}
}

func TestLocalComponentLeadsToWatch(t *testing.T) {
	p := newRangeFixture(t)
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
              schema: {$ref: '#/components/schemas/Item'}
  /health:
    get:
      responses:
        "204": {description: ok}
components:
  schemas:
    Item:
      type: string
`
	const file = "services/shop/api.yaml"
	p.write(file, spec)
	p.save()
	p.write(file, strings.Replace(spec, "type: string", "type: integer", 1))
	head := p.save()
	results := localSession(t, p.dir, []string{
		`{"name":"tessera_preflight","arguments":{"file":"services/shop/api.yaml","line":19}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/shop/api.yaml","line":13}}`,
	}, "--head", head)
	first := preflightReply(t, results[0])
	if first.Gate != "fail" || first.Impact == nil || first.Impact.Total != 1 || first.MatchedReview == nil || first.MatchedReview.MatchedTotal == 0 {
		t.Fatal(first)
	}
	h := first.Impact.Results[0]
	if h.Operation != "GET /items" || h.Watch == nil || h.Watch.SpecPath != file || !slices.Equal(h.MatchedBy, []string{"contract_component"}) || len(h.Specs) != 1 || h.Specs[0].Definition.Start != 18 || !slices.Equal(h.Specs[0].ReferenceLines, []int{11}) {
		t.Fatal(h)
	}
	if control := impactReply(t, results[1]); control.Total != 1 || control.Results[0].Operation != "GET /health" || control.Results[0].Specs[0].Definition != nil {
		t.Fatal(control)
	}
}

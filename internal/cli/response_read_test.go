package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const readSpec = `openapi: 3.0.3
info: {title: Inventory, version: "1.0.0"}
paths:
  /items/{id}:
    get:
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  sku: {type: string}
                  id: {type: string}
`

func TestResponseReadFromBase(t *testing.T) {
	const client = "services/orders/client.ts"
	const spec = "services/catalog/openapi.yaml"
	p := newRangeFixture(t)
	p.write(spec, readSpec)
	p.write(client, `fetch("/items/2")
export async function sku(){
 const response=await fetch("/items/1?token=private-value");
 const obj=await response.json();
 return obj.sku;
}`)
	p.write("services/a/app.ts", `fetch("/items/3")`)
	base := p.save()
	p.write(spec, strings.Replace(readSpec, "                  sku: {type: string}\n", "", 1))
	p.write(client, "// reader removed from candidate")
	run := func(args ...string) reviewBrief {
		t.Helper()
		out, err := runCLI(t, append([]string{"review", p.dir, "-f", "brief"}, args...)...)
		var b reviewBrief
		if !errors.Is(err, ErrBreaking) || json.Unmarshal([]byte(out), &b) != nil || b.Gate != "fail" || b.Base != base || len(b.Findings) != 1 || strings.Contains(out, "private-value") {
			t.Fatalf("unexpected review %q, %v", out, err)
		}
		return b
	}
	b := run()
	f := b.Findings[0]
	if f.Field != "sku" || len(f.Evidence) != 3 || !strings.Contains(f.Action, "Verify that orders handles") {
		t.Fatalf("missing read %+v", f)
	}
	first := f.Evidence[0]
	if first.Call != client+":3" || first.PossibleRead.Location != client+":5" || first.FieldUsage != "unverified" || first.Consumer != "orders" {
		t.Fatalf("wrong location %+v", first)
	}
	if f.Evidence[1].Consumer != "a" || f.Evidence[2].Call != client+":1" || f.Evidence[1].PossibleRead.Location != "" || f.Evidence[2].PossibleRead.Location != "" {
		t.Fatalf("read leaked to another call %+v", f.Evidence)
	}
	for i := range f.Evidence {
		page := run("--finding", f.ID, "--offset", fmt.Sprint(i), "--limit", "1", "--freeze")
		if !slices.Equal(page.Findings[0].Evidence, f.Evidence[i:i+1]) {
			t.Fatalf("page %d: %+v", i, page.Findings)
		}
	}
	p.save()
	if pinned := run("--head", "HEAD"); pinned.Findings[0].Evidence[0] != first {
		t.Fatalf("pinned evidence: %+v", pinned.Findings)
	}
}

func TestImpactPossibleRead(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec)
	p.save()
	const path = "services/orders/client.ts"
	p.write(path, strings.Repeat("fetch('/items/1');\n", 8)+`async function read(){
 const r=await fetch("/items/1");
 const item=await r.json();
 return item.sku;
}`)
	head := p.save()
	p.write(path, "")
	var calls []string
	for line := 10; line <= 13; line++ {
		calls = append(calls, fmt.Sprintf(`{"name":"tessera_impact","arguments":{"file":%q,"line":%d}}`, path, line))
	}
	got := localSession(t, p.dir, calls, "--head", head)
	for i, r := range got {
		report := impactReply(t, r)
		if i == 3 {
			if report.Total != 0 {
				t.Fatal("unrelated line matched")
			}
			continue
		}
		if report.Total != 1 || report.Results[0].Operation != "GET /items/{id}" || len(report.Results[0].Calls) != 5 {
			t.Fatalf("wrong result: %+v", report)
		}
		hit := report.Results[0]
		first := hit.Calls[0]
		if first.Location != path+":10" || first.Read.Body != path+":11" || first.Read.Location != path+":12" || first.Read.Field != "sku" || hit.Omitted != 4 {
			t.Fatalf("wrong link: %+v", first)
		}
		if i > 0 && !slices.Contains(hit.MatchedBy, "response_read") {
			t.Fatalf("read missing from %v", hit.MatchedBy)
		}
	}
	if report := impactReply(t, localSession(t, p.dir, calls[2:3])[0]); report.Total != 0 {
		t.Fatal("working tree reused a pinned read")
	}
}

func TestPossibleReadRequiresExactSuccessProperty(t *testing.T) {
	const op = "GET /items/{id}"
	d := domain.InferredDepInfo{OperationKey: op, Evidence: "client.ts:1", Source: "code:http"}
	f := reviewFile{reads: map[string]discovery.ResponseRead{d.Evidence: {Location: "client.ts:3", Field: "sku"}}}
	ch := domain.DiffChange{Code: "RESPONSE_FIELD_REMOVED", FieldPath: "sku", Operation: op, Direction: "response"}
	for _, suffix := range []string{"200.body.sku", "2XX.body.sku", "201.body.sku", "204.body.sku", "205.body.sku", "400.body.sku", "2zz.body.sku", "default.body.sku", "200.body[].sku", "200.body.product.sku", "200.body.skus", "200.headers.sku"} {
		ch.Path = op + ".response." + suffix
		want := suffix == "200.body.sku" || suffix == "2XX.body.sku" || suffix == "201.body.sku"
		if got := f.possibleRead(d, ch).Location; (got != "") != want {
			t.Errorf("%s: %q", suffix, got)
		}
	}
	ch.Path = op + ".response.200.body.sku"
	for _, change := range []func(*domain.DiffChange){
		func(c *domain.DiffChange) { c.Direction = "request" },
		func(c *domain.DiffChange) { c.Operation = "GET /other" },
		func(c *domain.DiffChange) { c.Code = "RESPONSE_FIELD_ADDED" },
		func(c *domain.DiffChange) { c.FieldPath = "item.sku" },
	} {
		copy := ch
		change(&copy)
		if f.possibleRead(d, copy).Location != "" {
			t.Errorf("unexpected read: %+v", copy)
		}
	}
}

func TestResponseReadRequiresUniqueBaseJSONContract(t *testing.T) {
	const path = "a/openapi.yaml"
	const op = "GET /items/{id}"
	call := domain.InferredDepInfo{Source: "code:http", Producer: "a", Consumer: "b", Evidence: "client.js:1", OperationKey: op}
	for _, tc := range []struct {
		content string
		copies  int
		want    bool
	}{
		{readSpec, 1, true}, {readSpec, 2, false},
		{strings.Replace(readSpec, "application/json", "application/xml", 1), 1, false},
		{strings.Replace(readSpec, "sku:", "other:", 1), 1, false},
		{strings.Replace(readSpec, "200", "400", 1), 1, false},
	} {
		res := &discovery.AutoDetectResult{CallSites: []domain.InferredDepInfo{call}, ResponseReads: map[string]discovery.ResponseRead{call.Evidence: {Field: "sku", Location: "client.js:3"}}}
		for n := range tc.copies {
			res.Specs = append(res.Specs, discovery.AutoDetectSpec{Content: tc.content, Protocol: domain.ProtocolOpenAPI, ServiceName: "a", RelPath: fmt.Sprint(n) + path})
		}
		idx := indexReviewCallers(res)
		if _, ok := idx.reads[call.Evidence]; ok != tc.want {
			t.Errorf("unexpected read coverage %v for %+v", ok, tc)
		}
	}
}

func TestPossibleReadAmbiguousCallLine(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", readSpec)
	p.write("services/reader/client.js", `async function getItem(){
 fetch('/items/2'); const response=await fetch('/items/1');
 const item=await response.json();
 return item.sku;
}`)
	p.save()
	calls := []string{`{"name":"tessera_impact","arguments":{"file":"services/reader/client.js","line":2}}`, `{"name":"tessera_impact","arguments":{"file":"services/reader/client.js","line":4}}`}
	got := localSession(t, p.dir, calls)
	if r := impactReply(t, got[0]); r.Total != 1 || len(r.Results[0].Calls) != 1 || r.Results[0].Calls[0].Read.Location != "" {
		t.Fatalf("ambiguous call line %+v", r)
	}
	if r := impactReply(t, got[1]); r.Total != 0 {
		t.Fatalf("ambiguous read %+v", r)
	}
}

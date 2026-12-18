package localreview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestClientTraceAcrossRevisions(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const handler = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const page = "services/storefront/Details.tsx"
	p.write(handler, responseWriterFixture)
	p.write(client, `async function load(path: string) {
 const r = await fetch(path)
 return r.json()
}
export const api = {
 detail: (id) => load("/items/" + id),
 list: () => load("/items"),
};`)
	const component = `import {api} from "./api";
import {useQuery} from "@tanstack/react-query";
function Page(id) {
 const {data: detail} = useQuery({
   queryKey: ["item", id],
   queryFn: () => api.detail(id)
 });
 const label = detail?.item ?? 0;
 return show(detail.id);
}
async function List() {
 const data = await api.list();
 return data.items;
}`
	p.write(page, component)
	for i := 0; i < 5; i++ {
		p.write(fmt.Sprintf("services/storefront/Control%d.ts", i), `import {api} from "./api";
async function info(id) {
 const data = await api.detail(id);
 return data.id;
}`)
	}
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	at := func(file string, line int) PreflightReport {
		t.Helper()
		return runPreflight(t, project, mcp.PreflightRequest{File: file, Line: line, Freeze: true, ExpectedBase: base})
	}
	whole := at(page, 0)
	if whole.Impact.Total != 2 || whole.Impact.QueryTracked == nil || !*whole.Impact.QueryTracked {
		t.Fatalf("file %+v", whole.Impact)
	}
	hit := at(page, 8).Impact.Results[0]
	if len(hit.ResponseKeys) != 1 || hit.ResponseKeys[0].Location != handler+":9" || len(hit.Calls) != 1 {
		t.Fatalf("writer %+v", hit)
	}
	call := hit.Calls[0]
	if call.Location != client+":6" || call.Read.Location != page+":8" || call.Read.Body != page+":4" || call.Read.ClientCall != page+":6" || call.Read.Field != "item" || len(call.AdditionalReads) != 3 || call.OmittedReads != 3 {
		t.Fatalf("reader %+v", call)
	}
	if first := at(handler, 9).Impact.Results[0].Calls[0].Read; first != call.Read {
		t.Fatalf("wrong reader %+v", first)
	}
	p.write(handler, strings.Replace(responseWriterFixture, `"item"`, `"product"`, 1))
	for _, line := range []int{4, 6, 8} {
		out := at(page, line)
		if out.Gate != "fail" || out.MatchedReview.MatchedTotal != 1 || out.Status != "needs_review" {
			t.Fatalf("target %d %+v", line, out)
		}
		finding := out.MatchedReview.Findings[0]
		if finding.Rule != "GO_RESPONSE_KEY_REMOVED" || finding.Evidence[1].PossibleRead != call.Read || finding.Evidence[1].FieldUsage != "unverified" || !strings.Contains(out.NextAction, page+":8") {
			t.Fatalf("finding %+v", finding)
		}
	}
	for _, line := range []int{9, 13} {
		out := at(page, line)
		if out.Gate != "fail" || out.Status != "located" || out.MatchedReview.MatchedTotal != 0 || out.MatchedReview.OtherFindings != 1 {
			t.Fatalf("control %d %+v", line, out)
		}
	}
	watch, err := project.Watch(t.Context(), mcp.WatchRequest{Service: "catalog", Operation: "GET /items/{id}", ControlOperation: "GET /items"})
	if err != nil {
		t.Fatal(err)
	}
	w := watch.(AgentWatchReport)
	if w.BaseCommit != base || w.Target.Signal != "source_hint" || w.Target.Calls[0].Read != call.Read || w.Control.Status != "unchanged" || w.Control.Calls[0].Read.Field != "items" {
		t.Fatalf("watch %+v", w)
	}
	const fresh = "services/storefront/NewPage.tsx"
	p.write(fresh, component)
	out := at(fresh, 8)
	if out.Impact.QueryTracked == nil || *out.Impact.QueryTracked || !strings.Contains(strings.Join(out.Unknowns, " "), "Git does not track") {
		t.Fatalf("untracked %+v", out)
	}
	// The current source no longer reads the removed key, but a deployed
	// client from the base revision still can.
	p.write(page, strings.Replace(component, "detail?.item", "detail?.product", 1))
	out = at(page, 8)
	// Only the rollout advisory matches the new read. The removed item
	// still blocks the full freeze on behalf of already deployed clients.
	if out.Gate != "fail" || out.MatchedReview.MatchedTotal != 1 || out.MatchedReview.OtherFindings != 1 || out.Impact.Results[0].Calls[0].Read.Field != "product" {
		t.Fatalf("fresh target %+v", out)
	}
	if f := out.MatchedReview.Findings[0]; f.Rule != "GO_RESPONSE_READER_FIRST" || f.Field != "product" || f.Evidence[0].CandidateRead.Read.ClientCall != page+":6" {
		t.Fatalf("expected updated reader only: %+v", f)
	}
	review := runPreflight(t, project, mcp.PreflightRequest{Freeze: true})
	if read := review.Review.Findings[0].Evidence[1].PossibleRead; read != call.Read {
		t.Fatalf("lost base read %+v", read)
	}
}

func TestClientTraceDocumentedResponse(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const page = "services/orders/page.ts"
	p.write(spec, readSpec)
	p.write("services/orders/api.ts", `export async function item() {
 const response=await fetch("/items/42");
 return response.json();
}`)
	p.write(page, `import {item} from "./api";
async function show() {
 const row = await item();
 const code = row.sku;
 const label = row.sku;
 return render(code, label, row.id);
}`)
	base := p.save()
	p.write(spec, strings.Replace(readSpec, "                  sku: {type: string}\n", "", 1))
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	at := func(line int) PreflightReport {
		return runPreflight(t, project, mcp.PreflightRequest{File: page, Line: line, ExpectedBase: base})
	}
	out := at(4)
	if out.Status != "breaking" || out.Gate != "fail" || out.MatchedReview.MatchedTotal != 1 {
		t.Fatalf("primary %+v", out)
	}
	f := out.MatchedReview.Findings[0]
	if f.Rule != "RESPONSE_FIELD_REMOVED" || len(f.Evidence) != 2 || f.Evidence[0].PossibleRead.Location != page+":4" || f.Evidence[1].PossibleRead.Location != page+":5" || f.Evidence[1].FieldUsage != "unverified" {
		t.Fatalf("reader evidence %+v", f)
	}
	if out := at(6); out.Gate != "fail" || out.MatchedReview.MatchedTotal != 0 || out.MatchedReview.OtherFindings != 1 {
		t.Fatalf("unrelated read %+v", out.MatchedReview)
	}
	if out := at(3); out.Gate != "fail" || out.MatchedReview.MatchedTotal != 1 {
		t.Fatalf("shared invocation %+v", out.MatchedReview)
	}
}

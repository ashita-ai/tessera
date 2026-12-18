package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestRepairAfterEdits(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	const reader = "services/storefront/client.ts"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	p.write(reader, `async function load(){
 const r=await fetch('/items/3')
 const row=await r.json()
 return row.item.toFixed(2)
}
fetch('/items')`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	run := func(req mcp.RepairRequest) RepairReport {
		t.Helper()
		raw, err := project.Repair(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return raw.(RepairReport)
	}
	reject := func(req mcp.RepairRequest) {
		t.Helper()
		if v, err := project.Repair(t.Context(), req); err == nil || v != nil {
			t.Fatalf("accepted %+v", req)
		}
	}
	change := strings.Replace(responseWriterFixture, "42", `"private"`, 1)
	p.write(src, strings.Replace(change, `"id"`, `"isbn"`, 1))
	req := mcp.RepairRequest{Freeze: true, Limit: 1, ExpectedBase: base}
	a := run(req)
	if a.Total != 2 || a.Omitted != 1 || a.Gate != "fail" || a.Snapshot != nil || a.Recheck == nil || a.Recheck.Since != a.Review {
		t.Fatalf("first %+v", a)
	}
	ref := runPreflight(t, project, mcp.PreflightRequest{Freeze: true}).Review
	if ref.ReviewID != a.Review {
		t.Fatal("repair and review differ")
	}
	detail := req
	detail.ExpectedReview = a.Review
	for _, f := range ref.Findings {
		if f.Rule != "GO_RESPONSE_TYPE_CHANGED" {
			continue
		}
		detail.FindingID = f.ID
		task := run(detail).Tasks[0]
		if task.Reader == nil || task.Reader.Method != "toFixed" || task.Reader.Location != reader+":4" || task.Caller != reader+":2" || task.Order != "consumer_first" || task.Fixture.Base["item"] != 42 || task.Fixture.Candidate["item"] != "sample" || task.Watch.ExpectedHead != "working_tree" {
			t.Fatalf("task %+v", task)
		}
	}
	data, _ := json.Marshal(a)
	if detail.FindingID == "" || strings.Contains(string(data), "private") {
		t.Fatal(string(data))
	}
	p.write(src, strings.Replace(change, `"items"`, `"inventory"`, 1))
	reject(detail)
	b := run(*a.Recheck)
	if b.Delta.Remaining != 1 || b.Delta.Introduced != 1 || b.Delta.Resolved != 1 || b.Total != 2 || b.Tasks[0].State != "introduced" {
		t.Fatalf("delta %+v %+v", b.Delta, b.Tasks)
	}
	p.write(src, responseWriterFixture)
	c := run(*b.Recheck)
	if c.Delta.Resolved != 2 || c.Delta.Other != 1 || c.Total != 0 || c.Gate != "pass" {
		t.Fatal(c)
	}
	reject(*a.Recheck)
	bad := *b.Recheck
	bad.Freeze = false
	reject(bad)
	bad = *b.Recheck
	bad.ExpectedBase = strings.Repeat("a", 40)
	reject(bad)
	project.WithServer(nil)
	reject(*b.Recheck)
}

func TestRepairDeltaGapsAndMoves(t *testing.T) {
	a := RepairSnapshot{Base: "a", Keys: []string{"x", "y", "x"}}
	b := RepairSnapshot{Base: "a", Keys: []string{"x", "z"}, Gaps: true}
	d, states, err := compareRepairs(a, b, 1)
	if err != nil || d.Remaining != 1 || d.Resolved != 0 || d.Unverified != 2 || d.Other != 1 || d.Introduced != 1 || states[1] != "introduced" {
		t.Fatalf("delta %+v %v", d, err)
	}
	d, states, err = compareRepairs(b, a, 1)
	if err != nil || d.Remaining != 1 || d.Unverified != 2 || d.Introduced != 0 || states[1] != "newly_visible" {
		t.Fatal(d)
	}
	for _, rule := range []string{"GO_RESPONSE_READER_FIRST", "NEW_ROUTE_CALL"} {
		f := BriefFinding{Kind: "http_route", ID: "a", Path: "client.ts:8", Rule: rule, Operation: "GET /items", Evidence: []BriefEvidence{{Consumer: "a", Producer: "b"}}}
		k := repairKey(f)
		f.Path, f.ID = "client.ts:11", "b"
		if k != repairKey(f) {
			t.Fatal("line moved")
		}
		f.Evidence[0].Consumer = "c"
		if k == repairKey(f) {
			t.Fatal("merged callers")
		}
	}
}

func TestRepairGroupsSiblingReferences(t *testing.T) {
	p := newRangeFixture(t)
	p.write("seed", "seed")
	p.save()
	const doc = `openapi: 3.0.3
paths:
  /catalog:
    get:
      parameters:
      - $ref: shared-private.yaml#/components/parameters/id
      responses:
        '200': {description: OK}
`
	for _, name := range []string{"books/a.yaml", "books/b.yaml", "users/c.yaml"} {
		p.write(name, doc)
	}
	p.git("add", ".")
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	a, err := project.Plan(t.Context(), mcp.RepairRequest{}, nil)
	if err != nil || a.Total != 3 || len(a.Tasks) != 2 || a.Tasks[0].Related != 1 || a.Tasks[1].Related != 0 ||
		a.Gate != "fail" || a.Omitted != 1 || !a.Incomplete {
		t.Fatalf("plan %+v %v", a, err)
	}
	ref := a.Tasks[0].Reference
	if ref == nil || ref.Kind != "sibling_component" || ref.Side != "candidate" || len(ref.Lines) != 1 || ref.Lines[0] != 6 {
		t.Fatal(ref)
	}
	raw, _ := json.Marshal(a)
	if strings.Contains(string(raw), "shared-private") {
		t.Fatal("exposed pointer")
	}
	b := runPreflight(t, project, mcp.PreflightRequest{}).Review
	if len(b.Findings) != 3 || b.ReviewID != a.Review {
		t.Fatal(b)
	}
	req := mcp.RepairRequest{ExpectedReview: a.Review, FindingID: b.Findings[1].ID}
	one, err := project.Plan(t.Context(), req, nil)
	if err != nil || len(one.Tasks) != 1 || one.Tasks[0].ID != req.FindingID || one.Tasks[0].Related != 0 || one.Total != 3 {
		t.Fatal(one, err)
	}
	p.write("books/b.yaml", strings.Replace(doc, "shared-private", "separate", 1))
	if _, err := project.Plan(t.Context(), req, nil); err == nil {
		t.Fatal("accepted stale reference group")
	}
	updated, err := project.Plan(t.Context(), mcp.RepairRequest{}, a.Snapshot)
	if err != nil || len(updated.Tasks) != 3 || updated.Delta.Remaining != 3 || updated.Delta.Resolved != 0 {
		t.Fatal(updated, err)
	}
}

func TestRepairOperationScope(t *testing.T) {
	f := BriefFinding{Operation: "GET /books", Rule: "RESPONSE_ENUM_VALUE_ADDED", Kind: "warning"}
	task := repairTask(f)
	if task.Operation != f.Operation || task.OperationKey() != f.Operation || !strings.Contains(task.Test, "known value") || task.Order != "" {
		t.Fatalf("single operation %+v", task)
	}
	f.Watch = &WatchArguments{Operation: f.Operation}
	task = repairTask(f)
	if task.Operation != "" || task.OperationKey() != f.Operation {
		t.Fatalf("watch should already carry the operation %+v", task)
	}
	f.Watch, f.Operation = nil, ""
	f.Evidence = []BriefEvidence{{Kind: "operation", Operation: "GET /books"}, {Kind: "operation", Operation: "GET /authors"}}
	task = repairTask(f)
	if task.OperationKey() != "" || len(task.Examples) != 2 || task.Examples[1] != "GET /authors" {
		t.Fatalf("group %+v", task)
	}
}

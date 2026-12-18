package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func preflightReply(t *testing.T, reply localReply) localreview.PreflightReport {
	t.Helper()
	if reply.Result.Failed {
		t.Fatalf("preflight failed: %+v", reply)
	}
	var report localreview.PreflightReport
	if err := json.Unmarshal(reply.Result.Structured, &report); err != nil {
		t.Fatalf("decode preflight %s: %v", reply.Result.Structured, err)
	}
	return report
}

func TestMCPPreflightCleanToCommitDrilldown(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write("services/reader/calls.ts", "fetch('/books/42')\n")
	p.write("services/editor/calls.ts", "fetch('/books/42',{method:'DELETE'})\n")
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	breakingHead := p.save()
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()

	// Run initialize + Mode 3 -> Mode 2 -> tessera_watch -> tessera_review in one stdio session.
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"mcp", "--local", p.dir})
	var in, out bytes.Buffer
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{}}}`)
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"commit":%q}}}`+"\n", breakingHead)
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_watch","arguments":{"service":"catalog","operation":"GET /books/{id}","spec_path":"services/catalog/openapi.yaml","commit":%q}}}`+"\n", breakingHead)
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_review","arguments":{"commit":%q}}}`+"\n", breakingHead)
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	dec := json.NewDecoder(&out)
	var initResp struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := dec.Decode(&initResp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(initResp.Result.Instructions, "tessera_preflight") || !strings.Contains(initResp.Result.Instructions, "live traffic") {
		t.Fatalf("unexpected instructions: %q", initResp.Result.Instructions)
	}

	var replies [4]localReply
	for i := range replies {
		if err := dec.Decode(&replies[i]); err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
	}

	// Call 1: Mode 3 clean_history.
	clean := preflightReply(t, replies[0])
	if clean.Mode != "clean_history" || clean.Status != "no_findings" || clean.Gate != "pass" || clean.RecentHistory == nil {
		t.Fatalf("mode 3: %+v", clean)
	}
	if len(clean.RecentHistory.Entries) == 0 || clean.RecentHistory.Entries[0].Head != breakingHead {
		t.Fatalf("expected breakingHead %s in recent_history: %+v", breakingHead, clean.RecentHistory)
	}

	// Call 2: Mode 2 review of the listed commit.
	rev := preflightReply(t, replies[1])
	if rev.Mode != "review" || rev.Status != "breaking" || rev.Gate != "fail" || rev.Base != base || rev.Head != breakingHead {
		t.Fatalf("mode 2: %+v", rev)
	}
	if len(rev.WatchTargets) != 1 || rev.WatchTargets[0].Service != "catalog" || rev.WatchTargets[0].Operation != "GET /books/{id}" || rev.WatchTargets[0].Commit != breakingHead {
		t.Fatalf("watch_targets: %+v", rev.WatchTargets)
	}

	// Call 3: tessera_watch using the watch_target + commit.
	if replies[2].Result.Failed {
		t.Fatalf("watch failed: %+v", replies[2])
	}
	var watchReport localreview.AgentWatchReport
	if err := json.Unmarshal(replies[2].Result.Structured, &watchReport); err != nil {
		t.Fatal(err)
	}
	if watchReport.Target.Status != "changed" || watchReport.Target.Signal != "breaking_contract" || watchReport.HeadCommit != breakingHead {
		t.Fatalf("watch report: %+v", watchReport)
	}

	// Call 4: tessera_review drilldown on the same commit.
	if replies[3].Result.Failed {
		t.Fatalf("review failed: %+v", replies[3])
	}
	var fullReview localreview.Brief
	if err := json.Unmarshal(replies[3].Result.Structured, &fullReview); err != nil {
		t.Fatal(err)
	}
	if fullReview.Status != "breaking" || len(fullReview.Findings) != 1 || fullReview.Findings[0].ID != rev.Review.Findings[0].ID {
		t.Fatalf("review mismatch: %+v vs %+v", fullReview, rev.Review)
	}
}

func TestMCPPreflightDirtyFileAndUnaffectedControl(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", "services:\n  catalog:\n    build: ./services/catalog\n  storefront:\n    build: ./services/storefront\n")
	p.write("services/catalog/openapi.yaml", `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get:
      parameters:
        - {in: path, name: id, required: true, schema: {type: string}}
      responses:
        '200':
          description: Book
          content:
            application/json:
              schema:
                type: object
                required: [id, title]
                properties:
                  id: {type: string}
                  title: {type: string}
  /authors:
    get:
      responses:
        '200':
          description: Authors
          content:
            application/json:
              schema: {type: array, items: {type: string}}
`)
	p.write("services/catalog/main.py", "from fastapi import FastAPI\napp = FastAPI()\n\n@app.get(\"/books/{id}\")\ndef book(id: str):\n    return {\"id\": id, \"title\": \"Dune\"}\n\n@app.get(\"/authors\")\ndef authors():\n    return []\n")
	p.write("services/storefront/client.ts", "export async function bookTitle() {\n  const response = await fetch(\"/books/42\")\n  const book = await response.json()\n  return book.title.toUpperCase()\n}\n")
	p.save()

	// Remove title from contract and handler.
	p.write("services/catalog/openapi.yaml", `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get:
      parameters:
        - {in: path, name: id, required: true, schema: {type: string}}
      responses:
        '200':
          description: Book
          content:
            application/json:
              schema:
                type: object
                required: [id]
                properties:
                  id: {type: string}
  /authors:
    get:
      responses:
        '200':
          description: Authors
          content:
            application/json:
              schema: {type: array, items: {type: string}}
`)
	p.write("services/catalog/main.py", "from fastapi import FastAPI\napp = FastAPI()\n\n@app.get(\"/books/{id}\")\ndef book(id: str):\n    return {\"id\": id}\n\n@app.get(\"/authors\")\ndef authors():\n    return []\n")

	got := localSession(t, p.dir, []string{
		`{"name":"tessera_preflight","arguments":{"file":"services/storefront/client.ts","line":4}}`,
		`{"name":"tessera_preflight","arguments":{"file":"services/catalog/main.py","line":8}}`,
		`{"name":"tessera_watch","arguments":{"service":"catalog","operation":"GET /books/{id}","control_operation":"GET /authors","mode":"breaking"}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"services/storefront/client.ts","line":4},{"file":"services/catalog/main.py","line":8}]}}`,
	})

	broken := preflightReply(t, got[0])
	if broken.Mode != "impact" || broken.Status != "breaking" || broken.Gate != "fail" {
		t.Fatalf("broken file preflight: %+v", broken)
	}
	if broken.Impact == nil || len(broken.Impact.Results) != 1 || broken.Impact.Results[0].Registrations[0].Location != "services/catalog/main.py:4" {
		t.Fatalf("unexpected impact: %+v", broken.Impact)
	}
	if broken.Impact.Results[0].Calls[0].Read.Field != "title" {
		t.Fatalf("expected possible_read title: %+v", broken.Impact.Results[0].Calls)
	}
	if broken.MatchedReview == nil || broken.MatchedReview.MatchedTotal != 1 || broken.MatchedReview.Findings[0].Rule != "RESPONSE_FIELD_REMOVED" {
		t.Fatalf("unexpected matched_review: %+v", broken.MatchedReview)
	}
	if len(broken.WatchTargets) != 1 || broken.WatchTargets[0].Operation != "GET /books/{id}" {
		t.Fatalf("unexpected watch_targets: %+v", broken.WatchTargets)
	}

	unaffected := preflightReply(t, got[1])
	if unaffected.Mode != "impact" || unaffected.Status != "located" || unaffected.Gate != "fail" || unaffected.MatchedReview == nil || unaffected.MatchedReview.MatchedTotal != 0 || unaffected.MatchedReview.OtherFindings != 1 {
		t.Fatalf("unaffected preflight: %+v", unaffected)
	}

	batch := preflightReply(t, got[3])
	if batch.Mode != "batch" || batch.Gate != "fail" || batch.Status != "breaking" || len(batch.Locations) != 2 ||
		batch.Locations[0].Status != "breaking" || batch.Locations[1].Status != "located" || batch.Locations[1].MatchedTotal != 0 ||
		len(batch.Locations[0].FindingIDs) != 1 || batch.Locations[0].FindingIDs[0] != broken.MatchedReview.Findings[0].ID {
		t.Fatalf("wrong batch: %+v", batch)
	}
	if len(batch.WatchTargets) == 0 || batch.WatchTargets[0].ExpectedBase != batch.Base || batch.WatchTargets[0].ControlOperation != "GET /authors" {
		t.Fatalf("control %+v", batch.WatchTargets)
	}
	args, err := json.Marshal(batch.WatchTargets[0])
	if err != nil {
		t.Fatal(err)
	}
	preview := localSession(t, p.dir, []string{`{"name":"tessera_watch","arguments":` + string(args) + `}`})[0].Result
	var w localreview.AgentWatchReport
	if err := json.Unmarshal(preview.Structured, &w); err != nil || w.BaseCommit != batch.Base || w.Target.Signal != "breaking_contract" || w.Control == nil || w.Control.Status != "unchanged" || len(w.WatchFile.Watches) != 1 {
		t.Fatalf("watch %+v", preview)
	}

	for _, format := range []string{"json", "text"} {
		cmd := NewRootCmd()
		cmd.SetArgs([]string{"preflight", "--local", p.dir, "--format", format, "services/storefront/client.ts:4", "./services/catalog/main.py:8"})
		var output bytes.Buffer
		cmd.SetOut(&output)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("batch passed a failing gate")
		}
		if format == "json" {
			var parsed localreview.PreflightReport
			if err := json.Unmarshal(output.Bytes(), &parsed); err != nil || !reflect.DeepEqual(parsed, batch) {
				t.Fatalf("CLI batch differs from MCP: %v %s", err, output.String())
			}
		} else {
			for _, part := range []string{"repository gate fail", "suggested control GET /authors", "services/storefront/client.ts:4  ·  breaking", "services/catalog/main.py:8  ·  located", "RESPONSE_FIELD_REMOVED", batch.Locations[0].FindingIDs[0]} {
				if !strings.Contains(output.String(), part) {
					t.Errorf("missing %q in %s", part, output.String())
				}
			}
		}
	}

	var watch localreview.AgentWatchReport
	if got[2].Result.Failed || json.Unmarshal(got[2].Result.Structured, &watch) != nil || watch.Target.Signal != "breaking_contract" || watch.Control == nil || watch.Control.Status != "unchanged" {
		t.Fatalf("watch check: %+v", got[2])
	}
}

func TestMCPPreflightWorkspaceMode(t *testing.T) {
	client, spec := "../../testdata/storefront", "../../testdata/specs/catalog.yaml"
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"mcp", "--local", client, "--local", spec})
	var in, out bytes.Buffer
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"file":"storefront/client.ts","line":2}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"commit":"deadbeef"}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"freeze":true}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"locations":[{"file":"storefront/client.ts","line":2},{"file":"catalog/catalog.yaml","line":7}]}}}`)
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	dec := json.NewDecoder(&out)
	var listResp struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := dec.Decode(&listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 4 || listResp.Result.Tools[3].Name != "tessera_plan" || listResp.Result.Tools[0].Name != "tessera_preflight" {
		t.Fatalf("unexpected tools: %+v", listResp.Result.Tools)
	}
	props, _ := listResp.Result.Tools[0].InputSchema["properties"].(map[string]any)
	if _, hasCommit := props["commit"]; hasCommit {
		t.Fatalf("source-only preflight must not expose commit: %+v", props)
	}
	if _, hasFreeze := props["freeze"]; hasFreeze {
		t.Fatalf("source-only preflight must not expose freeze: %+v", props)
	}

	if _, ok := props["locations"]; !ok {
		t.Fatal("batch missing from workspace schema")
	}
	var replies [5]localReply
	for i := range replies {
		if err := dec.Decode(&replies[i]); err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
	}
	overview := preflightReply(t, replies[0])
	if overview.Mode != "overview" || overview.Scope != "workspace" || overview.Status != "overview" || overview.Overview == nil || overview.Overview.TotalMatches == 0 {
		t.Fatalf("workspace overview: %+v", overview)
	}
	impact := preflightReply(t, replies[1])
	if impact.Mode != "impact" || impact.Scope != "workspace" || impact.Status != "located" || impact.Impact == nil || impact.Impact.Total != 1 || len(impact.WatchTargets) != 0 || impact.MatchedReview != nil {
		t.Fatalf("workspace impact: %+v", impact)
	}
	batch := preflightReply(t, replies[4])
	if batch.Mode != "batch" || batch.Gate != "" || batch.MatchedReview != nil || len(batch.WatchTargets) != 0 || len(batch.Locations) != 2 {
		t.Fatalf("workspace batch %+v", batch)
	}
	for _, r := range batch.Locations {
		if r.Status != "located" || len(r.Impact.Results) != 1 || r.Impact.Results[0].Watch != nil || r.Impact.Results[0].Operation != "GET /books" {
			t.Fatalf("unexpected workspace row %+v", r)
		}
	}
	if !replies[2].Result.Failed || !replies[3].Result.Failed {
		t.Fatalf("expected commit and freeze to fail in workspace mode: %+v %+v", replies[2], replies[3])
	}
}

func TestMCPPreflightValidationErrors(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()

	got := localSession(t, p.dir, []string{
		`{"name":"tessera_preflight","arguments":{"locations":[]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[null]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":"main.go"}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"main.go","line":0}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"line":1}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"main.go","line":1.5}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"main.go","freeze":true}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"main.go"},{"file":"main.go"}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[{"file":"main.go"},{"file":"../outside"}]}}`,
		`{"name":"tessera_preflight","arguments":{"file":"main.go","locations":[{"file":"page.js"}]}}`,
		`{"name":"tessera_preflight","arguments":{"line":8,"locations":[{"file":"page.js"}]}}`,
		`{"name":"tessera_preflight","arguments":{"locations":[` + strings.Repeat(`{"file":"a"},`, 8) + `{"file":"z"}]}}`,
		`{"name":"tessera_preflight","arguments":{"line":4}}`,
		`{"name":"tessera_preflight","arguments":{"limit":0}}`,
		`{"name":"tessera_preflight","arguments":{"limit":11}}`,
		`{"name":"tessera_preflight","arguments":{"offset":1}}`,
		`{"name":"tessera_preflight","arguments":{"finding_id":"abc"}}`,
		`{"name":"tessera_preflight","arguments":{"file":"../escape.ts"}}`,
		`{"name":"tessera_preflight","arguments":{"file":".git/HEAD"}}`,
		`{"name":"tessera_preflight","arguments":{"commit":"HEAD"}}`,
		`{"name":"tessera_preflight","arguments":{"freeze":"true"}}`,
	})
	for i, r := range got {
		if !r.Result.Failed {
			t.Errorf("validation case %d unexpectedly succeeded: %s", i, r.Result.Structured)
		}
	}
}

func TestMCPExpectedBase(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	old := p.save()
	p.write("services/reader/calls.ts", "fetch('/books/42')\n")
	current := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	for _, tc := range []struct{ name, extra string }{
		{"tessera_preflight", `,"file":"services/reader/calls.ts","line":1,"freeze":true`},
		{"tessera_review", `,"freeze":true`},
		{"tessera_watch", `,"service":"catalog","operation":"GET /books/{id}"`},
	} {
		request := func(base string) string {
			return fmt.Sprintf(`{"name":%q,"arguments":{"expected_base":%q%s}}`, tc.name, base, tc.extra)
		}
		rows := localSession(t, p.dir, []string{request("HEAD"), request(old), request(current)})
		for i, row := range rows[:2] {
			if !row.Result.Failed || len(row.Result.Structured) != 0 || len(row.Result.Content) != 1 || !strings.Contains(row.Result.Content[0].Text, "expected_base") {
				t.Fatalf("%s unsafe result %d: %+v", tc.name, i, row)
			}
		}
		var result struct {
			Base string `json:"base_commit"`
		}
		if rows[2].Result.Failed || json.Unmarshal(rows[2].Result.Structured, &result) != nil || result.Base != current {
			t.Fatalf("%s valid request %+v", tc.name, rows[2])
		}
	}
}

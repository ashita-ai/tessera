package localreview

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestRustPathChecks(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("Cargo.toml", `[package]
name = "courier"
version = "0.1.0"
[dependencies]
axum = "0.8"
`)
	const file = "src/main.rs"
	f.write(file, `use axum::{Router, http::Uri, routing::{get, post}};
async fn ping() {}
async fn deliver(uri: Uri) {
    hand_off(0, uri.path());
}
fn hand_off(n: i32, path: &str) {
    if path == "/jobs/retry" { return; }
    work(path, n)
}
fn work(url: &str, n: i32) {
    match url {
        "/jobs/list" => (),
        "/jobs/send" => (),
        _ => (),
    }
}
fn main() {
    let app = Router::new()
        .route("/ping", get(ping))
        .route("/jobs/{name}", post(deliver));
}
`)
	p := &Project{dir: f.dir}
	const op = "POST /jobs/{name}"
	overview := readContext(t, p, "", 10)
	if overview.Coverage.Registrations != 2 || overview.Coverage.CallerLinks != 0 || !slices.ContainsFunc(overview.Results, func(h ContextHit) bool { return h.Operation == op && h.Handler == "deliver" && h.PathChecks == 3 }) {
		t.Fatalf("overview %+v", overview)
	}
	for _, query := range []string{"POST /jobs/send", "/jobs/send", "src/main.rs:13"} {
		c := readContext(t, p, query, 1)
		if c.TotalMatches != 1 || c.Results[0].Operation != op || c.Results[0].CheckedPath != "/jobs/send" || c.Results[0].CheckFunction != "work" || c.Results[0].Registration != "src/main.rs:20" || c.Results[0].CheckLocation != "src/main.rs:13" || !slices.Contains(c.Unknowns, pathCheckNote) {
			t.Errorf("query %s: %+v", query, c)
		}
	}
	for _, q := range []string{"GET /jobs/send", "POST /jobs/missing"} {
		if got := readContext(t, p, q, 1); got.TotalMatches != 0 {
			t.Errorf("unrelated %s %+v", q, got)
		}
	}
	p.sourceOnly = true
	plan := func(query, operation string) ChangePlan {
		t.Helper()
		report, err := p.Investigate(t.Context(), mcp.PlanRequest{Change: "remove_operation", Query: query, Operation: operation})
		if err != nil {
			t.Fatal(err)
		}
		return report.(ChangePlan)
	}
	if r := plan("send", ""); r.Status != "choose_operation" || len(r.Choices) != 1 || r.Choices[0].Operation != op ||
		r.Choices[0].CheckedPath != "/jobs/send" || r.Choices[0].CheckSite != "src/main.rs:13" || !slices.Contains(r.Unknowns, pathCheckNote) {
		t.Fatalf("branch missing: %+v", r)
	}
	if plan("list send", "").Matches != 0 || plan("", "POST /jobs/send").Status != "unresolved" {
		t.Fatal("joined separate guards or promoted a literal to an operation")
	}
	if r := plan("", op); r.Target == nil || r.Target.PathChecks != 3 || r.Target.Watch != nil || r.Target.Search != nil {
		t.Fatalf("source-only plan: %+v", r)
	}
	for line, kind := range map[int]string{4: "path_forward", 8: "path_forward", 13: "path_check", 20: "registration"} {
		r, err := p.impactAt(t.Context(), "", file, line, 1, 0)
		if err != nil || r.Total != 1 || r.Results[0].Operation != op || !slices.Contains(r.Results[0].MatchedBy, kind) || !slices.Contains(r.Unknowns, pathCheckNote) {
			t.Fatalf("line %d: %+v %v", line, r, err)
		}
		reg := r.Results[0].Registrations[0]
		if reg.Handler.Name != "deliver" || len(reg.PathChecks) != 3 {
			t.Fatal(reg)
		}
		if c := reg.PathChecks[0]; line == 13 && (c.Path != "/jobs/send" || !slices.Equal(c.Via, []int{4, 8})) {
			t.Fatal(c)
		}
	}
	r, err := p.impactAt(t.Context(), "", file, 2, 1, 0)
	if err != nil || r.Total != 1 || r.Results[0].Operation != "GET /ping" || len(r.Results[0].Registrations[0].PathChecks) > 0 {
		t.Fatal(r, err)
	}

	var body strings.Builder
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&body, "    if url == \"/jobs/item%02d\" { return; }\n", i)
	}
	f.write(file, `use axum::{Router, http::Uri, routing::post};
async fn deliver(uri: Uri) { work(uri.path()); }
fn work(url: &str) {
`+body.String()+`}
fn main() {
    let app = Router::new().route("/jobs/{name}", post(deliver));
}
`)
	r, err = p.impactAt(t.Context(), "", file, 28, 1, 0)
	if err != nil || r.Total != 1 {
		t.Fatal(r, err)
	}
	reg := r.Results[0].Registrations[0]
	if len(reg.PathChecks) != 12 || reg.OmittedChecks != 13 || reg.PathChecks[0].Path != "/jobs/item24" {
		t.Fatal(reg)
	}
}

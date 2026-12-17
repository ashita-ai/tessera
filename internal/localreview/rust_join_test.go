package localreview

import (
	"slices"
	"testing"
)

func TestRustJoinHintsStayOutOfCallerEvidence(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("Cargo.toml", `[package]
name = "parcels"
version = "0.2.0"
[dependencies]
axum = "0.8"
reqwest = "0.12"
`)
	f.write("src/main.rs", `use axum::{routing::post, Router, http::Uri};
fn main() {
    Router::new().route("/parcel/{op}", post(handle));
}
async fn handle(uri: Uri) {
    match uri.path() {
        "/parcel/ship" => (),
        "/parcel/track" => (),
        "/parcel/refund" => (),
        _ => (),
    }
}
struct Port { transport: reqwest::Client, base: reqwest::Url }
impl Port {
    fn send(&self, op: &str) {
        self.transport.post(self.base.join(&format!("/parcel/{op}"))?);
    }
    fn attempt(&self, op: &str) { self.send(op); }
    fn run(&self) {
        self.attempt("track");
        let other = Self { transport: self.transport.clone(), base: self.base.clone() };
        other.send("track");
    }
}
`)
	f.write("src/client.rs", `use super::Port;
fn begin(c: &Port) {
 c.transport.post(c.base.join("/parcel/ship")?);
 c.send("track");
 c.transport.get(c.base.join("/parcel/refund")?);
 c.transport.post(other.base.join("/parcel/refund")?);
 other.send("refund");
 c.send("missing");
 c.send(dynamic);
 debug!(r#"c.send("refund")"#);
}
fn wrong(c: &Other) {
 c.send("refund");
}
fn shadow(c: &Port) {
 let c = other;
 c.send("refund");
}
`)
	p := &Project{dir: f.dir}
	for _, tc := range []struct{ query, request string }{
		{"POST /parcel/ship", "src/client.rs:3"},
		{"POST /parcel/track", "src/main.rs:16"},
		{"POST /parcel/refund", ""},
	} {
		c := readContext(t, p, tc.query, 2)
		if c.TotalMatches != 1 || c.Results[0].RequestHint != tc.request || c.Results[0].Call != "" || c.Coverage.CallerLinks != 0 || c.Coverage.Registrations != 1 {
			t.Errorf("context %s %+v", tc.query, c)
		}
	}
	for _, tc := range []struct {
		file  string
		line  int
		path  string
		count int
	}{
		{"src/main.rs", 20, "/parcel/track", 3},
		{"src/main.rs", 22, "/parcel/track", 3},
		{"src/client.rs", 4, "/parcel/track", 3},
		{"src/client.rs", 3, "/parcel/ship", 1},
	} {
		r, err := p.impactAt(t.Context(), "", tc.file, tc.line, 2, 0)
		if err != nil || r.Total != 1 || r.Status != "incomplete" {
			t.Fatalf("%+v: %v %+v", tc, err, r)
		}
		h := r.Results[0]
		check := h.Registrations[0].PathChecks[0]
		if len(h.Calls) > 0 || !slices.Equal(h.MatchedBy, []string{"possible_request"}) || check.Path != tc.path || len(check.PossibleRequests) != tc.count {
			t.Fatalf("%+v: %+v %+v", tc, h, check)
		}
	}
	for _, line := range []int{5, 6, 7, 8, 9, 10, 13, 17} {
		r, err := p.impactAt(t.Context(), "", "src/client.rs", line, 2, 0)
		if err != nil || r.Total != 0 || r.Status != "unresolved" {
			t.Fatalf("line %d: %v %+v", line, err, r)
		}
	}
}

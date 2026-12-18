package discovery

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAxumDispatchBoundaries(t *testing.T) {
	const pre = `use axum::{http::Uri, routing::post, Router};
fn router() -> Router {
    Router::new().route("/cmd/{name}", post(run))
}
`
	const normal = `async fn run(uri: Uri) { forward(uri.path()); }
`
	const helper = `fn forward(p: &str) { if p == "/cmd/start" {} }
`
	for _, tt := range []struct{ name, body, want string }{
		{"direct", `async fn run(uri: Uri) { if uri.path() == "/cmd/now" {} }`, "/cmd/now"},
		{"helper", normal + helper, "/cmd/start"},
		{"shadow", normal + `fn forward(p: &str) { let p = "/cmd/y"; if p == "/cmd/x" {} }`, ""},
		{"duplicate", normal + helper + helper, ""},
		{"method", `async fn run(uri: Uri) { x.forward(uri.path()); }
` + helper, ""},
		{"qualified", `async fn run(uri: Uri) { remote::forward(uri.path()); }
` + helper, ""},
		{"transformed", `async fn run(uri: Uri) { forward(uri.path().trim()); }
` + helper, ""},
		{"unrelated", normal + `fn forward(p: &str) {
 if other.p == "/cmd/false" {}
 if p == "/other/path" {}
 if p == "/cmd/path/extra" {}
 if p == "/cmd/path?secret=x" {}
 if p != "/cmd/no" {}
 if p == "/cmd/.." {}
 match other { "/cmd/no" => (), _ => () }
 match p { "/cmd/ok" => { match other { "/cmd/no" => (), _ => () } }, _ => () }
}`, "/cmd/ok"},
		{"comments", normal + `fn forward(p: &str) {
 /* if p == "/cmd/no" {} */
 // if p == "/cmd/no" {}
 log!(r##"if p == "/cmd/no" {}"##);
 println!("if p == \"/cmd/no\" {}");
 dbg!("/cmd/no");
}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := pre + tt.body
			fs := fstest.MapFS{"src/lib.rs": &fstest.MapFile{Data: []byte(src)}}
			const loc = "src/lib.rs:3"
			routes := map[string]map[string]string{"app": {"POST /cmd/{name}": loc}}
			spans, all := RustRouteEvidence(fs, routes)
			got := all[loc]
			if spans[loc].Name != "run" || tt.want == "" && len(got) != 0 || tt.want != "" && (len(got) != 1 || got[0].Path != tt.want) {
				t.Fatalf("handler=%+v checks=%+v", spans, got)
			}
			routes["app"]["GET /cmd/{name}"] = loc
			spans, all = RustRouteEvidence(fs, routes)
			if len(all) > 0 || len(spans) > 0 {
				t.Fatal("shared registration", spans, all)
			}
		})
	}
}

func FuzzRustPathChecks(f *testing.F) {
	f.Add(`match p { "/cmd/go" => (), _ => () }`)
	f.Add(`if p == "/cmd/no?secret=xxx" {}`)
	f.Add(`foo(r##"if p == "/cmd/wrong" {}"##);`)
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 4096 {
			t.Skip()
		}
		src := fmt.Sprintf(`use axum::Router;
fn app(){ Router::new().route("/cmd/{key}",post(run)); }
async fn run(uri: Uri){ worker(uri.path()); }
fn worker(p: &str){ %s }`, body)
		if len(maskRust(src, true)) != len(src) {
			t.Fatal("offsets changed")
		}
		tree := fstest.MapFS{"src/lib.rs": &fstest.MapFile{Data: []byte(src)}}
		_, all := RustRouteEvidence(tree, map[string]map[string]string{"svc": {"POST /cmd/{key}": "src/lib.rs:2"}})
		for _, c := range all["src/lib.rs:2"] {
			if !strings.HasPrefix(c.Path, "/cmd/") || strings.ContainsAny(c.Path, "?#=") || c.Line < 1 || c.Line > strings.Count(src, "\n")+1 {
				t.Fatal(c)
			}
		}
	})
}

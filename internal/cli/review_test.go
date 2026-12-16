package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestReviewWorkingTree(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	if err := os.Mkdir(filepath.Join(dir, "api"), 0700); err != nil {
		t.Fatal(err)
	}
	const schema = "type Query { order: String, id: ID }"
	write("api/order schema.graphql", schema)
	write("api/to-delete.proto", `syntax="proto3"; message Order { string id = 1; }`)
	write("api/old.gql", schema)
	write("api/invalid.yaml", "openapi: 3.0.3\npaths: {}\n")
	git("add", ".")
	git("-c", "user.name=Tessera", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "baseline")
	base := filepath.Join(dir, "api")
	empty, err := localreview.Review(t.Context(), base, localreview.Options{Base: "HEAD"})
	if err != nil || len(empty.Files) != 0 {
		t.Fatalf("clean checkout: %+v %v", empty, err)
	}
	git("mv", "api/old.gql", "api/renamed.gql")
	git("rm", "api/to-delete.proto")
	write("api/new.yaml", "openapi: 3.0.3\npaths: {}\n")
	write("api/query.graphql", "query { id }")
	git("add", ".")
	write("api/order schema.graphql", "type Query { id: ID }")
	write("api/untracked.proto", "not a schema")
	cmd := NewRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"review", base, "--format", "json"})
	if err := cmd.Execute(); !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected failing verdict, got %v", err)
	}
	var report localreview.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Files) != 4 || report.Invalid != 0 || report.Breaking != 2 || !strings.Contains(out.String(), "suggestion") {
		t.Fatalf("incorrect review: %s", out.String())
	}
	write("api/invalid.yaml", "[")
	report2, err := localreview.Review(t.Context(), base, localreview.Options{Base: "HEAD"})
	if err != nil || report2.Invalid != 1 || report2.Breaking != 2 {
		t.Fatalf("invalid spec hid breaks: %+v %v", report2, err)
	}
	// A new file has no valid baseline to fall back to during detection.
	write("api/draft.yaml", "openapi: 3.1.0\npaths: [")
	write("api/public.json", `{"info":{"title":"Demo"},"openapi":"3.1.0","paths":{`)
	write("api/package.json", `{"dependencies":{"openapi":"3.1.0"},"scripts":{`)
	git("add", "api/draft.yaml", "api/public.json", "api/package.json")
	report3, err := localreview.Review(t.Context(), base, localreview.Options{Base: "HEAD"})
	if err != nil || report3.Invalid != 3 || report3.Breaking != 2 || len(report3.Files) != len(report2.Files)+2 {
		t.Fatalf("new invalid contracts escaped review: %+v %v", report3, err)
	}
	if _, err := localreview.Review(t.Context(), base, localreview.Options{Base: "--bad-ref"}); err == nil {
		t.Fatal("invalid base accepted")
	}
}

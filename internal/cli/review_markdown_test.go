package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestReviewContractCoverage(t *testing.T) {
	p := newRangeFixture(t)
	p.write("config.yml", "deployment: one\n")
	p.write("books.graphql", "type Query { books: String }\n")
	p.write("orders.graphql", "type Query { orders: String }\n")
	p.write("prices.graphql", "type Query { prices: Int }\n")
	p.save()
	read := func() localreview.Brief {
		t.Helper()
		text, _, err := execCLIWithStreams(t, "review", p.dir, "-f", "brief")
		var b localreview.Brief
		if e := json.Unmarshal([]byte(text), &b); e != nil || (err != nil) != (b.Gate == "fail") {
			t.Fatalf("brief: %v, exit: %v, %s", e, err, text)
		}
		return b
	}
	p.write("config.yml", "deployment: two\n")
	p.write("untracked.graphql", "type Query { broken")
	b := read()
	if b.Gate != "pass" || b.Status != "no_findings" || !b.Coverage.TrackedEdits || b.Coverage.Contracts != 0 ||
		!strings.Contains(b.NextAction, "No API contracts were compared") || !strings.Contains(b.Markdown(), "PASS — No API contracts compared") {
		t.Fatal(b)
	}
	p.write("new.graphql", "type Query { added: ID }\n")
	p.git("add", "new.graphql")
	b = read()
	if b.Gate != "pass" || b.Coverage.ContractsAdded != 1 || b.Coverage.ContractsCompared != 0 ||
		!strings.Contains(b.Markdown(), "PASS — Only new contracts validated") {
		t.Fatal(b)
	}

	// A valid pair with no semantic change is still a comparison.
	p.write("books.graphql", "type Query { books: String } # comment\n")
	p.write("orders.graphql", "type Query { orders:")
	p.git("rm", "prices.graphql")
	b = read()
	c := b.Coverage
	if b.Gate != "fail" || c.Contracts != 4 || c.ContractsCompared != 1 || c.ContractsAdded != 1 || c.ContractsRemoved != 1 ||
		c.Invalid != 1 || c.Breaking != 1 || !strings.Contains(b.Markdown(), `"contracts_compared":1`) {
		t.Fatal(b)
	}
}

func execCLIWithStreams(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, diag bytes.Buffer
	root := NewRootCmd()
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&diag)
	cmd, err := root.ExecuteContextC(t.Context())
	if err != nil {
		ReportError(cmd, err)
	}
	return out.String(), diag.String(), err
}

func TestReviewMarkdownCleanAndBreaking(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	p.write(spec, callerSpec)
	p.write("services/reader/api.ts", "fetch('/books/42', {method: 'DELETE'})\n")
	p.save()

	// Clean checkout -> PASS with empty stderr.
	out, diag, err := execCLIWithStreams(t, "review", p.dir, "-f", "markdown")
	if err != nil || diag != "" {
		t.Fatalf("clean review failed: err=%v stderr=%q", err, diag)
	}
	if !strings.HasPrefix(out, localreview.DefaultMarkdownMarker+"\n") {
		t.Fatalf("missing default marker:\n%s", out)
	}
	for _, want := range []string{
		`<!-- tessera-meta {"gate":"pass","status":"no_findings","breaking_changes":0,"contracts_compared":0} -->`,
		"## Tessera Review: PASS — No findings",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("clean markdown missing %q:\n%s", want, out)
		}
	}

	// Breaking change -> ErrBreaking, clean stderr via ReportError, caller evidence included by default.
	p.write(spec, strings.Replace(callerSpec, "    delete: {}\n", "", 1))
	out, diag, err = execCLIWithStreams(t, "review", p.dir, "-f", "markdown")
	if !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected ErrBreaking, got %v", err)
	}
	if diag != "" {
		t.Fatalf("expected empty stderr on ErrBreaking, got %q", diag)
	}
	for _, want := range []string{
		localreview.DefaultMarkdownMarker,
		`<!-- tessera-meta {"gate":"fail","status":"breaking","breaking_changes":1,"contracts_compared":1} -->`,
		"## Tessera Review: FAIL — Breaking changes detected",
		"**[BREAKING]**",
		"`reader` → `catalog`",
		"`services/reader/api.ts:1`",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("breaking markdown missing %q:\n%s", want, out)
		}
	}
}

func TestReviewMarkdownFreezeAndWireExitCodes(t *testing.T) {
	p := newRangeFixture(t)
	const model = "package catalog\ntype Book struct { Name string `json:\"name\"` }"
	const src = "services/catalog/book.go"
	p.write(src, model)
	p.write(freezeRoutes, freezeGet)
	p.save()

	// Go JSON advisory passes without --fail-on-wire or --freeze.
	p.write(src, strings.Replace(model, "name", "title", 1))
	out, diag, err := execCLIWithStreams(t, "review", p.dir, "-f", "markdown")
	if err != nil || diag != "" {
		t.Fatalf("default Go JSON advisory failed: err=%v stderr=%q", err, diag)
	}
	if !strings.Contains(out, `<!-- tessera-meta {"gate":"pass","status":"needs_review","breaking_changes":0,"contracts_compared":0} -->`) ||
		!strings.Contains(out, "## Tessera Review: PASS — Needs review") {
		t.Fatalf("unexpected default wire markdown:\n%s", out)
	}

	// --fail-on-wire turns the Go JSON advisory into a failing gate.
	out, _, err = execCLIWithStreams(t, "review", p.dir, "-f", "markdown", "--fail-on-wire")
	if err == nil || !strings.Contains(err.Error(), "Go JSON") {
		t.Fatalf("expected Go JSON gate error, got %v", err)
	}
	if !strings.Contains(out, `<!-- tessera-meta {"gate":"fail","status":"needs_review","breaking_changes":0,"contracts_compared":0} -->`) ||
		!strings.Contains(out, "## Tessera Review: FAIL — Review required") {
		t.Fatalf("unexpected fail-on-wire markdown:\n%s", out)
	}

	// --freeze also fails with (Freeze) heading and blocks missing routes.
	p.write(src, model)
	p.write(freezeRoutes, freezePost)
	out, _, err = execCLIWithStreams(t, "review", p.dir, "-f", "markdown", "--freeze")
	if err == nil || !strings.Contains(err.Error(), "registrations") {
		t.Fatalf("expected freeze route error, got %v", err)
	}
	if !strings.Contains(out, "## Tessera Review: FAIL — Review required (Freeze)") ||
		!strings.Contains(out, "**[HTTP_ROUTE]**") {
		t.Fatalf("unexpected freeze markdown:\n%s", out)
	}
}

func TestReviewMarkdownDefaultLimitAndOverride(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const header = "openapi: 3.0.3\ninfo: {title: Catalog, version: '1'}\npaths:\n"
	before := header
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		before += "  /" + name + ": {get: {responses: {'200': {description: ok}}}}\n"
	}
	p.write(spec, before)
	p.save()
	p.write(spec, header+"  /kept: {get: {responses: {'200': {description: ok}}}}\n")

	// Default limit for markdown is 10.
	out, _, err := execCLIWithStreams(t, "review", p.dir, "-f", "markdown")
	if !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected ErrBreaking, got %v", err)
	}
	if !strings.Contains(out, "### Findings (showing 10 of 12)") || !strings.Contains(out, "_+2 additional finding(s) omitted._") {
		t.Fatalf("expected default limit 10 of 12:\n%s", out)
	}

	// Explicit --limit overrides the default.
	out, _, err = execCLIWithStreams(t, "review", p.dir, "-f", "markdown", "--limit", "2")
	if !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected ErrBreaking, got %v", err)
	}
	if !strings.Contains(out, "### Findings (showing 2 of 12)") || !strings.Contains(out, "_+10 additional finding(s) omitted._") {
		t.Fatalf("expected explicit limit 2 of 12:\n%s", out)
	}
}

func TestReviewMarkdownFlagValidationAndFormatIsolation(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api/openapi.yaml", callerSpec)
	p.save()

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"finding rejected", []string{"review", p.dir, "-f", "markdown", "--finding", "abc"}, "--finding and --offset require --format brief"},
		{"offset rejected", []string{"review", p.dir, "-f", "markdown", "--offset", "1"}, "--finding and --offset require --format brief"},
		{"limit too low", []string{"review", p.dir, "-f", "markdown", "--limit", "0"}, "markdown requires --limit 1..20"},
		{"limit too high", []string{"review", p.dir, "-f", "markdown", "--limit", "21"}, "markdown requires --limit 1..20"},
		{"routes without callers", []string{"review", p.dir, "-f", "markdown", "--routes", "--callers=false"}, "--routes requires --callers in markdown output"},
		{"invalid review format", []string{"review", p.dir, "-f", "yaml"}, "--format must be table, json, brief or markdown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := runCLI(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("args %v: got err=%v, want substring %q", tc.args, err, tc.want)
			}
		})
	}

	// Format isolation: scan and diff still only accept table or json.
	if _, err := runCLI(t, "scan", p.dir, "-f", "markdown"); err == nil || !strings.Contains(err.Error(), "--format must be table or json") {
		t.Fatalf("scan accepted markdown format: %v", err)
	}

	specPath := filepath.Join(t.TempDir(), "spec.yaml")
	if err := os.WriteFile(specPath, []byte(callerSpec), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "diff", specPath, specPath, "-f", "markdown"); err == nil || !strings.Contains(err.Error(), "--format must be table or json") {
		t.Fatalf("diff accepted markdown format: %v", err)
	}
}

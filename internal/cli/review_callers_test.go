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

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const callerSpec = `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get: {}
    delete: {}
  /bookmarks:
    get: {}
`

func TestReviewCallersFromBase(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	const spec = "services/catalog/openapi.yaml"
	const renamed = "services/catalog/book api.yaml"
	const client = "services/reader/api.ts"
	write(spec, callerSpec)
	write(client, "fetch('/books/42')\nfetch('/books/42', {method:'DELETE'})\nfetch('/bookmarks')\n")
	write("services/orders/orders.proto", protoOrders)
	write("services/orders/messages.proto", protoMessages)
	write("services/reader/orders.go", `package reader
func call() {
 c:=pb.NewOrdersClient(conn)
 c.Find(ctx,req)
}`)
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "baseline")
	base := git("rev-parse", "HEAD")
	git("mv", spec, renamed)
	write(renamed, strings.Replace(callerSpec, "    delete: {}\n", "", 1))
	write("services/orders/messages.proto", strings.Replace(protoMessages, "string currency=1;", "", 1))
	git("rm", client)
	write("services/untracked/web.ts", "fetch('/books/12', {method:'DELETE'})")
	invoke := func(flags ...string) string {
		t.Helper()
		cmd := NewRootCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetArgs(append([]string{"review", root}, flags...))
		if err := cmd.Execute(); !errors.Is(err, ErrBreaking) {
			t.Fatalf("expected a breaking verdict, got %v\n%s", err, buf.String())
		}
		return buf.String()
	}
	before := git("status", "--porcelain")
	if text := invoke("-f", "json"); strings.Contains(text, "caller_scan") || strings.Contains(text, client) {
		t.Fatalf("opt-in scan ran by default: %s", text)
	}
	check := func() map[string]reviewFile {
		t.Helper()
		var report reviewReport
		raw := invoke("--callers", "-f", "json")
		if err := json.Unmarshal([]byte(raw), &report); err != nil || report.CallerScan == nil || report.CallerScan.Commit != base || report.CallerScan.Error != "" {
			t.Fatalf("caller scan %v: %s", err, raw)
		}
		files := map[string]reviewFile{}
		for _, f := range report.Files {
			files[f.Path] = f
		}
		return files
	}
	files := check()
	if c := files[renamed].Callers; len(c) != 1 || c[0].OperationKey != "DELETE /books/{id}" || c[0].Evidence != client+":2" || c[0].Consumer != "reader" || c[0].Producer != "catalog" {
		t.Fatalf("caller matches for rename: %+v", files[renamed])
	}
	if c := files["services/orders/orders.proto"].Callers; len(c) != 1 || !strings.HasSuffix(c[0].OperationKey, "Orders/Find") || c[0].Evidence != "services/reader/orders.go:4" {
		t.Fatalf("shared message callers: %+v", files)
	}
	if text := invoke("--callers"); !strings.Contains(text, client+":2") || !strings.Contains(text, base[:12]) {
		t.Fatal(text)
	}
	if after := git("status", "--porcelain"); after != before {
		t.Fatalf("review changed checkout %s -> %s", before, after)
	}
	git("rm", "-f", renamed)
	if f := check()[spec]; len(f.Callers) != 3 {
		t.Fatalf("contract removal: %+v", f)
	}
}

func TestCallerHintsRequireUniqueOperation(t *testing.T) {
	spec := discovery.AutoDetectSpec{ServiceName: "books", RelPath: "one.yaml", Content: callerSpec, Protocol: domain.ProtocolOpenAPI}
	found := &discovery.AutoDetectResult{Specs: []discovery.AutoDetectSpec{spec}, Dependencies: []domain.InferredDepInfo{
		{Consumer: "coarse", Producer: "books", OperationKey: "*", Source: "code:http"},
		{Consumer: "exact", Producer: "books", OperationKey: "GET /bookmarks", Source: "code:http"},
		{Consumer: "elsewhere", Producer: "another", OperationKey: "GET /bookmarks", Source: "code:http"},
	}}
	spec.RelPath = "two.yaml"
	found.Specs = append(found.Specs, spec)
	file := reviewFile{beforeName: "one.yaml", Diff: &domain.DiffResult{IsBreaking: true, Changes: []domain.DiffChange{{Code: "CONTRACT_REMOVED", Severity: domain.SeverityBreaking}}}}
	report := reviewReport{Files: []reviewFile{file}}
	index := indexReviewCallers(found)
	report.matchCallers(&index)
	if f := report.Files[0]; len(f.Callers) != 0 || !strings.Contains(f.CallerNote, "more than one") {
		t.Fatalf("ambiguous caller match: %+v", f)
	}
	found.Specs = found.Specs[:1]
	report.Files[0] = file
	index = indexReviewCallers(found)
	report.matchCallers(&index)
	if c := report.Files[0].Callers; len(c) != 1 || c[0].Consumer != "exact" {
		t.Fatalf("expected one exact caller: %v", c)
	}
	found.Specs[0].Content += "paths: {}\n"
	report.Files[0] = file
	index = indexReviewCallers(found)
	report.matchCallers(&index)
	if f := report.Files[0]; len(f.Callers) != 0 || !strings.Contains(f.CallerNote, "already defined") {
		t.Fatalf("missing reason for unreliable base contract: %+v", f)
	}
}

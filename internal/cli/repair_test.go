package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestRepairCLIAndMCP(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	base := p.save()
	p.write(freezeRoutes, freezeGet)
	out, err := runCLI(t, "repair", "--local", p.dir, "--snapshot", "--freeze")
	var before localreview.RepairReport
	if err == nil || json.Unmarshal([]byte(out), &before) != nil || before.Snapshot == nil || before.Base != base || before.Gate != "fail" || before.Tasks[0].Rule != "REGISTRATION_MISSING" {
		t.Fatalf("report %s %v", out, err)
	}
	const start = `{"name":"tessera_repair","arguments":{"freeze":true}}`
	var fromMCP localreview.RepairReport
	first := localSession(t, p.dir, []string{start})[0].Result
	if first.Failed || json.Unmarshal(first.Structured, &fromMCP) != nil || fromMCP.Review != before.Review || fromMCP.Snapshot != nil || fromMCP.Recheck == nil {
		t.Fatal(first)
	}
	args, _ := json.Marshal(fromMCP.Recheck)
	again := `{"name":"tessera_repair","arguments":` + string(args) + "}"
	if !localSession(t, p.dir, []string{again})[0].Result.Failed {
		t.Fatal("accepted foreign checkpoint")
	}
	replies := localSession(t, p.dir, []string{start, again})
	if replies[1].Result.Failed || json.Unmarshal(replies[1].Result.Structured, &fromMCP) != nil || fromMCP.Delta.Remaining != 1 {
		t.Fatal(replies[1])
	}
	p.write("prior.json", out)
	p.write(freezeRoutes, freezeGet+freezePost)
	txt, err := runCLI(t, "repair", "--local", p.dir, "--freeze", "--since", p.dir+"/prior.json", "-f", "text")
	if err != nil || !strings.Contains(txt, "Resolved 1") {
		t.Fatalf("%s %v", txt, err)
	}
	p.write("prior.json", strings.ReplaceAll(out, before.Snapshot.Digest, "invalid"))
	if _, err = runCLI(t, "repair", "--local", p.dir, "--freeze", "--since", p.dir+"/prior.json"); err == nil {
		t.Fatal("accepted corrupt snapshot")
	}
}

func TestRepairTestCandidates(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	const suite = "services/catalog/routes_test.go"
	p.write(suite, `package catalog
import "testing"
//line ignored.go:991
func TestCreate(t *testing.T) {
	_ = httptest.NewRequest(http.MethodPost, "/books", nil)
}
func TestList(t *testing.T) {
	_ = httptest.NewRequest(http.MethodGet, "/books", nil)
}
`)
	p.write("web/books.test.ts", "// client.post('/books')\nclient.get('/books')\nclient.post('/books/' + id)")
	p.write("web/test_api.py", "client.post('/books')\nclient.post('/books')")
	p.write("vendor/abc/stale_test.go", "var x = \"POST /books\"")
	base := p.save()
	p.write(freezeRoutes, freezeGet)
	p.write("web/untracked.test.ts", "client.post('/books')")
	const plain = `{"name":"tessera_repair","arguments":{"freeze":true}}`
	const tests = `{"name":"tessera_repair","arguments":{"freeze":true,"tests":true}}`
	replies := localSession(t, p.dir, []string{plain, tests})
	var defaultReport, report localreview.RepairReport
	if json.Unmarshal(replies[0].Result.Structured, &defaultReport) != nil || defaultReport.Search != nil || len(defaultReport.Tasks) != 1 || len(defaultReport.Tasks[0].Candidates) != 0 {
		t.Fatalf("default %+v", replies[0])
	}
	check := func(got localreview.RepairReport) {
		t.Helper()
		if got.Search == nil || got.Search.Scanned != 3 || got.Search.Skipped != 0 || got.Gate != "fail" || len(got.Tasks) != 1 || len(got.Tasks[0].Candidates) != 2 {
			t.Fatalf("report %+v search %+v", got, got.Search)
		}
		c := got.Tasks[0].Candidates
		if c[0].Basis != "method_and_path" || c[1].Basis != "method_call" || c[0].File != suite || c[0].Line != 5 || c[0].Dir != "services/catalog" || strings.Join(c[0].Args, " ") != "go test -count=1 -run ^TestCreate$ ." || c[1].File != "web/test_api.py" || c[1].Line != 1 || len(c[1].Args) > 0 {
			t.Fatal(c)
		}
	}
	if json.Unmarshal(replies[1].Result.Structured, &report) != nil || report.Review != defaultReport.Review || report.Recheck == nil || !report.Recheck.Tests {
		t.Fatalf("opt in %+v", replies[1])
	}
	check(report)
	p.git("add", freezeRoutes)
	p.git("commit", "-qm", "remove registration")
	head := p.git("rev-parse", "HEAD")
	p.write(suite, "package catalog\n")
	p.write("web/test_api.py", "client.get('/books')")
	out, err := runCLI(t, "repair", "--local", p.dir, "--base", base, "--head", head, "--freeze", "--tests")
	var pinned localreview.RepairReport
	if err == nil || json.Unmarshal([]byte(out), &pinned) != nil || pinned.Head != head {
		t.Fatal(out, err)
	}
	check(pinned)
	txt, _ := runCLI(t, "repair", "--local", p.dir, "--base", base, "--tests", "-f", "text")
	if strings.Contains(txt, "Possible test") || !strings.Contains(txt, "Test files scanned 3") {
		t.Fatal(txt)
	}
}

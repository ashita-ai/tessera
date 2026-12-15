package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	freezeRoutes = "services/catalog/routes.ts"
	freezeGet    = "router.get('/books/:id', read)\n"
	freezePost   = "router.post('/books', add)\n"
)

func freezeCLI(t *testing.T, p rangeFixture, flags ...string) (reviewBrief, error) {
	t.Helper()
	out, err := runCLI(t, append([]string{"review", p.dir, "--format", "brief"}, flags...)...)
	var report reviewBrief
	if json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("invalid brief: %s %v", out, err)
	}
	if report.Gate == "fail" {
		if err == nil || report.GateReason != err.Error() {
			t.Fatalf("CLI and report disagree: %+v, %v", report, err)
		}
	} else if report.Gate != "pass" || err != nil || report.GateReason != "" {
		t.Fatalf("CLI and report disagree: %+v, %v", report, err)
	}
	if !report.Freeze && strings.Contains(out, `"freeze":`) {
		t.Fatal("inactive freeze should be omitted")
	}
	return report, err
}

func TestReviewFreezePolicy(t *testing.T) {
	p := newRangeFixture(t)
	const model = "package catalog\ntype Book struct { Name string `json:\"name\"` }"
	const src = "services/catalog/book.go"
	const api = "services/catalog/openapi.yaml"
	p.write(src, model)
	p.write(api, callerSpec)
	p.write(freezeRoutes, freezeGet)
	p.write("services/store/client.ts", "fetch('/books/42')")
	p.save()
	read := func(wantStatus string, fail bool) reviewBrief {
		t.Helper()
		b, err := freezeCLI(t, p, "--freeze")
		if !b.Freeze || b.Status != wantStatus || (err != nil) != fail || b.Coverage.Routes == "not_requested" {
			t.Fatalf("unexpected freeze: %+v %v", b, err)
		}
		return b
	}
	read("no_findings", false)
	p.write(api, callerSpec+"  /new:\n    get: {}\n")
	p.write(src, strings.Replace(model, " }", "; Extra string `json:\"extra,omitempty\"` }", 1))
	p.write(freezeRoutes, freezeGet+freezePost)
	read("no_findings", false)

	p.write(freezeRoutes, freezePost)
	b := read("needs_review", true)
	if b.Coverage.Missing != 1 || !strings.Contains(b.GateReason, "registrations") {
		t.Fatalf("missing route not enforced: %+v", b)
	}
	ordinary, err := freezeCLI(t, p)
	if err != nil || ordinary.Freeze || ordinary.Status != b.Status || ordinary.Coverage != b.Coverage {
		t.Fatalf("ordinary review changed: %+v %v", ordinary, err)
	}
	raw, err := p.read("--freeze")
	if err == nil || raw.RouteScan == nil || len(raw.RouteScan.Removed) != 1 || len(raw.RouteScan.Removed[0].Callers) != 1 {
		t.Fatalf("missing implied caller scan: %+v %v", raw.RouteScan, err)
	}
	if _, err := runCLI(t, "review", p.dir, "--freeze"); err == nil {
		t.Fatal("table output bypassed freeze")
	}

	p.write(freezeRoutes, freezeGet)
	p.write(src, strings.Replace(model, "name", "title", 1))
	b = read("needs_review", true)
	wireOnly, err := freezeCLI(t, p, "--fail-on-wire")
	if err == nil || b.Coverage.Groups != 1 || b.GateReason != wireOnly.GateReason {
		t.Fatalf("Go advisory policy diverged: %+v %+v", b, wireOnly)
	}
	p.write(src, "package catalog\ntype Book struct {")
	b = read("incomplete", true)
	if b.Coverage.WireGaps != 1 || !strings.Contains(b.GateReason, "Go JSON") {
		t.Fatalf("wire gap missed: %+v", b)
	}
	if b, err := freezeCLI(t, p); err != nil || b.Status != "incomplete" {
		t.Fatalf("unexpected default Go gate: %+v %v", b, err)
	}
	p.write(src, model)
	p.write(api, "[")
	read("incomplete", true)
	p.write(api, strings.Replace(callerSpec, "    get: {}\n", "", 1))
	b, err = freezeCLI(t, p, "--freeze", "--offset", "10")
	if !errors.Is(err, ErrBreaking) || b.Status != "breaking" || len(b.Findings) != 0 || b.Coverage.Breaking == 0 || b.Coverage.Callers != "base_revision" {
		t.Fatalf("page hid a baseline break: %+v %v", b, err)
	}
	for _, flag := range []string{"--routes=false", "--callers=false", "--fail-on-wire=false"} {
		if _, err := runCLI(t, "review", p.dir, "--freeze", flag); err == nil || !strings.Contains(err.Error(), "--freeze") {
			t.Fatalf("accepted conflicting %s: %v", flag, err)
		}
	}
}

func TestReviewFreezeRejectsIncompleteIndex(t *testing.T) {
	for _, flag := range []string{"skip-worktree", "assume-unchanged"} {
		t.Run(flag, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write(freezeRoutes, freezeGet)
			p.save()
			p.write(freezeRoutes, freezeGet+freezePost)
			head := p.save()
			p.git("update-index", "--"+flag, freezeRoutes)
			p.write(freezeRoutes, freezePost)
			if b, err := freezeCLI(t, p); err != nil || b.Coverage.TrackedEdits {
				t.Fatalf("expected Git to hide edit: %+v, %v", b, err)
			}
			b, err := freezeCLI(t, p, "--freeze")
			if err == nil || b.Status != "incomplete" || b.Coverage.Routes != "failed" || !strings.Contains(strings.Join(b.Unknowns, " "), flag) {
				t.Fatalf("hidden edit passed: %+v, %v", b, err)
			}
			if b, err := freezeCLI(t, p, "--freeze", "--head", head); err != nil || b.Head != head {
				t.Fatalf("historical check read the index: %+v, %v", b, err)
			}
		})
	}
}

func TestExploreFreezePinsFirstWorkingTreeBaseline(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet)
	first := p.save()
	h := localRangeHandler(p.dir, "HEAD", "")
	const endpoint = "/api/v1/explore/review"
	post := func(path string, status int) reviewBrief {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("X-Tessera-Session", "current")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		var result struct {
			Base  string      `json:"base_commit"`
			Head  string      `json:"head_commit"`
			Brief reviewBrief `json:"brief"`
		}
		if out.Code != status || json.Unmarshal(out.Body.Bytes(), &result) != nil {
			t.Fatalf("%s: %d %s", path, out.Code, out.Body)
		}
		if status == 200 && (result.Base == "" || result.Brief.Base != result.Base || result.Brief.Head != result.Head) {
			t.Fatalf("summary mismatch: %+v", result)
		}
		return result.Brief
	}
	if b := post(endpoint, 200); b.Base != first || b.Freeze {
		t.Fatalf("ordinary review: %+v", b)
	}
	for _, q := range []string{"freeze=false", "freeze=1", "freeze=true&routes=true", "freeze=true&freeze=true", "freeze=true&base=HEAD", "history=" + first + "&freeze=true", "freeze=true&history=" + first} {
		post(endpoint+"?"+q, 400)
	}
	post("/api/v1/explore/history?freeze=true", 400)
	p.write(freezeRoutes, freezeGet+freezePost)
	frozen := p.save()
	const check = endpoint + "?freeze=true"
	if b := post(check, 200); !b.Freeze || b.Base != frozen || b.Gate != "pass" {
		t.Fatalf("wrong initial freeze: %+v", b)
	}
	p.write(freezeRoutes, freezeGet)
	head := p.save()
	if b := post(endpoint+"?routes=true", 200); b.Freeze || b.Base != head || b.Gate != "pass" || b.Coverage.Missing != 0 {
		t.Fatalf("ordinary review stopped following HEAD: %+v", b)
	}
	b := post(check, 200)
	if b.Base != frozen || b.Head != "" || !b.Freeze || b.Gate != "fail" || b.GateReason == "" || b.Coverage.Missing != 1 {
		t.Fatalf("freeze moved with HEAD: %+v", b)
	}
	cli, err := freezeCLI(t, p, "--base", frozen, "--freeze")
	if err == nil || b.GateReason != cli.GateReason || b.Coverage != cli.Coverage {
		t.Fatalf("CLI and browser disagree: %+v vs %+v", b, cli)
	}
	p.write(freezeRoutes, freezeGet+freezePost)
	if b := post(check, 200); b.Base != frozen || b.Gate != "pass" {
		t.Fatalf("stale candidate after restore: %+v", b)
	}
	h = localRangeHandler(p.dir, frozen, head)
	if b := post(check, 200); !b.Freeze || b.Base != frozen || b.Head != head || b.Gate != "fail" || b.Coverage.Missing != 1 {
		t.Fatalf("pinned comparison used working tree: %+v", b)
	}
	if b := post(endpoint+"?routes=true", 200); b.Freeze || b.Gate != "pass" || b.Coverage.Missing != 1 {
		t.Fatalf("freeze changed ordinary policy: %+v", b)
	}
}

func TestFreezeRequiresCompletedScans(t *testing.T) {
	for _, r := range []reviewReport{
		{freeze: true},
		{freeze: true, RouteScan: &reviewRouteScan{Error: "not scanned"}},
		{freeze: true, RouteScan: &reviewRouteScan{}, WireScan: &reviewWireScan{Error: "not scanned"}},
	} {
		b, err := r.brief(briefPage{limit: 1}, false)
		if err != nil || b.Status != "incomplete" || b.Gate != "fail" || b.GateReason == "" || !b.Freeze {
			t.Fatalf("incomplete freeze: %+v %v", b, err)
		}
	}
}

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestHistoryPairsAreBoundToSession(t *testing.T) {
	p := newRangeFixture(t)
	const original = "package api\ntype Message struct { Query string `json:\"query\"` }"
	p.write("api.go", original)
	first := p.save()
	p.write("api.go", strings.Replace(original, "query", "term", 1))
	revision := p.save()
	p.write("notes", "no schema changed")
	unrelated := p.save()
	p.write("catalog.yaml", callerSpec)
	addition := p.save()
	p.write("catalog.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	last := p.save()
	p.write("api.go", "invalid")
	unlisted := p.save()
	p.write("api.go", original)
	before := p.git("status", "--porcelain")
	const addr = "127.0.0.1:8118"
	h := localExploreHandler(addr, http.NotFoundHandler(), []byte("{}"), localRangeHandler(p.dir, addition, last))
	req := func(path string, want int, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+addr+"/api/v1/explore/"+path, nil)
		r.Header.Set("X-Tessera-Session", "current")
		h.ServeHTTP(w, r)
		if w.Code != want || result != nil && json.Unmarshal(w.Body.Bytes(), result) != nil {
			t.Fatalf("%s: %d %.250s", path, w.Code, w.Body.Bytes())
		}
	}
	req("history?ref=HEAD", 400, nil)
	req("review?history=HEAD", 400, nil)
	req("review?history="+revision, 409, nil)
	var history reviewHistory
	req("history", 200, &history)
	if history.Head != last || history.Compared != 4 || history.Incomplete != 0 || history.Truncated || len(history.Entries) != 3 {
		t.Fatalf("history: %+v", history)
	}
	a, b, c := history.Entries[0], history.Entries[1], history.Entries[2]
	if a.Head != last || a.Base != addition || a.Breaking == 0 || b.Base != unrelated || b.Contracts != 1 || c.Head != revision || c.Base != first || c.Groups != 1 || !strings.Contains(c.Summary, "term") || c.At.IsZero() {
		t.Fatalf("wrong pairs: %+v", history)
	}
	req("review?history="+unlisted, 409, nil)
	req("review?history="+unrelated, 409, nil)
	req("review?history="+first, 409, nil)
	req("review?history="+revision+"&routes=true&base=HEAD", 400, nil)
	var r reviewReport
	req("review?history="+revision+"&routes=true", 200, &r)
	if r.HeadCommit != revision || r.BaseCommit != first || r.RouteScan == nil || r.WireScan == nil || len(r.WireScan.Groups) != 1 || r.WireScan.Groups[0].Example == nil {
		t.Fatalf("wrong review: %+v", r)
	}
	var originalReview reviewReport
	req("review", 200, &originalReview)
	if originalReview.HeadCommit != last || originalReview.BaseCommit != addition || originalReview.Breaking == 0 || originalReview.WireScan != nil {
		t.Fatalf("original review lost: %+v", originalReview)
	}
	if p.git("status", "--porcelain") != before {
		t.Fatal("checkout modified")
	}
}

func TestHistoryEmptyAndIncomplete(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api.go", "package api")
	first := p.save()
	h, err := recentHistory(t.Context(), p.dir, "")
	if err != nil || h.Head != first || h.Compared != 0 || h.Entries == nil || len(h.Entries) != 0 {
		t.Fatalf("single revision: %+v %v", h, err)
	}
	p.write("api.go", "invalid")
	head := p.save()
	h, err = recentHistory(t.Context(), p.dir, "")
	if err != nil || h.Head != head || h.Incomplete != 1 || h.Compared != 1 || len(h.Entries) != 1 || h.Entries[0].Issues != 1 {
		t.Fatalf("incomplete comparison: %+v %v", h, err)
	}
}

func TestHistoryBatchMatchesIndividualReviews(t *testing.T) {
	p := newRangeFixture(t)
	const source = "package api\ntype Params struct{ Term string `json:\"term\"` }"
	const prefix = "nested directory/"
	p.write(prefix+"api.go", source)
	p.write(prefix+"sibling.go", "package api\ntype Search struct{ P Params }")
	p.write(prefix+"api.yaml", callerSpec)
	p.write(prefix+"other/orders.proto", protoOrders)
	p.write(prefix+"other/messages.proto", protoMessages)
	revs := []string{p.save()}
	p.write("unrelated.go", source)
	revs = append(revs, p.save())
	p.git("mv", prefix+"api.go", prefix+"moved.go")
	p.write(prefix+"sibling.go", "package api\nfunc (p Params) MarshalJSON()([]byte,error) {return nil,nil}")
	p.write(prefix+"other/messages.proto", strings.Replace(protoMessages, "string currency=1;", "", 1))
	revs = append(revs, p.save())
	p.git("checkout", "-qb", "side")
	p.write(prefix+"moved.go", strings.Replace(source, "term", "query", 1))
	p.save()
	p.git("checkout", "-q", "main")
	p.write(prefix+"api.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	revs = append(revs, p.save())
	p.git("merge", "--no-ff", "-qm", "merge side", "side")
	revs = append(revs, p.git("rev-parse", "HEAD"))
	p.git("rm", prefix+"sibling.go")
	p.write(prefix+"api.go", strings.Replace(source, "Params", "Filter", 1))
	revs = append(revs, p.save())
	p.write(prefix+"moved.go", source)
	p.write(prefix+"api.go", strings.Replace(strings.Replace(source, "Params", "Filter", 1), "term", "new", 1))
	revs = append(revs, p.save())
	p.write(prefix+"sibling.go", "untracked")
	for _, dir := range []string{p.dir, filepath.Join(p.dir, prefix)} {
		var commits []historyEntry
		for i := len(revs) - 1; i >= 0; i-- {
			e := historyEntry{Head: revs[i]}
			if i > 0 {
				e.Base = revs[i-1]
			}
			commits = append(commits, e)
		}
		batch, err := loadHistoryBatch(t.Context(), dir, commits)
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for _, entry := range commits[:len(commits)-1] {
			single, err := reviewResolved(t.Context(), dir, entry.Base, entry.Base, entry.Head, false)
			if err != nil {
				t.Fatal(err)
			}
			grouped, err := batch.compare(t.Context(), root, entry)
			if err != nil {
				t.Fatal(err)
			}
			a, b := entry, entry
			a.summarize(single)
			b.summarize(grouped)
			if a != b || !reflect.DeepEqual(single.WireScan, grouped.WireScan) {
				t.Fatalf("batch disagrees for %s at %s: %+v != %+v", dir, entry.Head, a, b)
			}
		}
	}
}

func TestHistoryContractExampleOpensSameFinding(t *testing.T) {
	warning := domain.DiffChange{Severity: domain.SeverityWarning, Code: "REQUEST_PATTERN_CHANGED", Operation: "POST /orders", FieldPath: "amount", Message: "private-pattern"}
	broken := domain.DiffChange{Severity: domain.SeverityBreaking, Code: "RESPONSE_FIELD_REMOVED", Operation: "GET /orders", FieldPath: "currency", Message: "private-message"}
	r := reviewReport{Files: []reviewFile{
		{Path: "input.yaml", Diff: &domain.DiffResult{WarningCount: 1, Changes: []domain.DiffChange{warning}}},
	}}
	verify := func(want domain.DiffChange, warnings int, gate string) historyEntry {
		t.Helper()
		var e historyEntry
		e.summarize(&r)
		ex := e.Example
		if ex.FindingID == "" || ex.Field != want.FieldPath || ex.Operation != want.Operation || ex.Rule != want.Code || e.Warnings != warnings || e.Breaking != r.Breaking {
			t.Fatalf("unexpected example or totals: %+v", e)
		}
		b, err := r.brief(briefPage{id: ex.FindingID, limit: 1}, false)
		if err != nil || b.Gate != gate || len(b.Findings) != 1 || b.Findings[0].Rule != ex.Rule || b.Findings[0].ID != ex.FindingID {
			t.Fatalf("cannot open history example: %+v, %v", b, err)
		}
		raw, err := json.Marshal(e)
		if err != nil || strings.Contains(string(raw), "private-") {
			t.Fatalf("history should only include coordinates: %s, %v", raw, err)
		}
		return e
	}
	e := verify(warning, 1, "pass")
	if historyPriority(e) >= historyPriority(historyEntry{Contracts: 1}) || historyPriority(e) <= historyPriority(historyEntry{Invalid: 1}) {
		t.Fatal("warnings must follow invalid files and precede routine edits")
	}
	r.Breaking = 1
	r.Files = append(r.Files, reviewFile{Path: "output.yaml", Diff: &domain.DiffResult{IsBreaking: true, BreakingCount: 1, WarningCount: 1, Changes: []domain.DiffChange{warning, broken}}})
	verify(broken, 2, "fail")
}

func TestHistoryOnlyExposesSafeExampleCoordinates(t *testing.T) {
	var e historyEntry
	e.summarize(&reviewReport{Files: []reviewFile{{Path: "schema.json", Diff: &domain.DiffResult{
		WarningCount: 1, Changes: []domain.DiffChange{{Severity: domain.SeverityWarning, Code: "REQUEST_PATTERN_CHANGED", Operation: "GET /orders?key=private-value", FieldPath: "private-value@example.org"}},
	}}}})
	raw, err := json.Marshal(e)
	if err != nil || e.Example.FindingID == "" || strings.Contains(string(raw), "private-value") {
		t.Fatalf("unsafe history: %s, %v", raw, err)
	}
	raw, err = json.Marshal(historyEntry{Contracts: 1})
	if err != nil || strings.Contains(string(raw), "example") || strings.Contains(string(raw), "warning_count") {
		t.Fatalf("empty example: %s, %v", raw, err)
	}
}

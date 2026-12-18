package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestSQLColumnLookup(t *testing.T) {
	p := newRangeFixture(t)
	p.write("schema.sql", "CREATE TABLE leases (\n id TEXT,\n expiry INT NOT NULL\n);")
	base := p.save()
	p.write("clients/use.rs", `fn read() {
 db.execute("INSERT INTO leases VALUES(?,?)", args)?;
 db.prepare("SELECT l.expiry FROM leases l WHERE id='hidden-value'")?;
 db.prepare("SELECT l.id FROM leases l WHERE id='hidden-value'")?;
}`)
	p.write("report.sql", "SELECT count(*) FROM leases;\nSELECT * FROM leases;\nSELECT expiry FROM clients;")
	head := p.save()
	p.write("schema.sql", "CREATE TABLE leases (id TEXT);")
	p.write("untracked.sql", "ALTER TABLE leases DROP COLUMN expiry;")
	const pre = `{"name":"tessera_preflight","arguments":{"file":"schema.sql","line":3}}`
	const lookup = `{"name":"tessera_context","arguments":`
	const args = `{"relation":"leases","column":"expiry","limit":2}`
	replies := localSession(t, p.dir, []string{pre, lookup + args + "}"}, "--base", base, "--head", head)
	var pf localreview.PreflightReport
	if err := json.Unmarshal(replies[0].Result.Structured, &pf); err != nil || pf.Impact == nil || pf.Impact.SQL == nil || pf.Impact.SQL.Total != 1 || pf.Status != "needs_review" || pf.Gate != "pass" || pf.Impact.Total != 0 || pf.Head != head {
		t.Fatal(err, string(replies[0].Result.Structured))
	}
	if d := pf.Impact.SQL.Results[0]; d.Kind != "declare" || d.Line != 3 || d.Lookup.Relation != "leases" || d.Lookup.Column != "expiry" {
		t.Fatal(d)
	}
	var page localreview.SQLReport
	if err := json.Unmarshal(replies[1].Result.Structured, &page); err != nil || page.Commit != head || page.Total != 4 || len(page.Results) != 2 || page.Evidence["column"] != 2 || page.Evidence["positional"] != 1 || page.Evidence["wildcard"] != 1 || page.Next == nil || page.Next.Offset != 2 || strings.Contains(string(replies[1].Result.Structured), "hidden-value") {
		t.Fatal(err, string(replies[1].Result.Structured))
	}
	next, _ := json.Marshal(page.Next)
	r := localSession(t, p.dir, []string{lookup + string(next) + "}"}, "--base", base, "--head", head)
	var last localreview.SQLReport
	if err := json.Unmarshal(r[0].Result.Structured, &last); err != nil || last.Next != nil || len(last.Results) != 2 || last.Results[0].Evidence != "positional" || last.Results[1].Evidence != "wildcard" {
		t.Fatal(err, string(r[0].Result.Structured))
	}
	live := localSession(t, p.dir, []string{pre, `{"name":"tessera_preflight","arguments":{"file":"untracked.sql","line":1}}`, lookup + `{"relation":"leases","column":"expiry"}}`})
	var untracked localreview.PreflightReport
	if err := json.Unmarshal(live[1].Result.Structured, &untracked); err != nil || untracked.Impact == nil || untracked.Impact.SQL == nil || untracked.Impact.QueryTracked == nil || *untracked.Impact.QueryTracked || untracked.Impact.SQL.Results[0].Kind != "drop_column" || strings.Contains(string(live[0].Result.Structured), "sql_definitions") || !strings.Contains(string(live[2].Result.Structured), "untracked.sql") {
		t.Fatal(err, live)
	}
}

func TestSQLContextBoundaries(t *testing.T) {
	p := newRangeFixture(t)
	p.write("report.sql", "select amount from public.payments;select amount from private.payments;")
	p.save()
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.sql")
		if err := os.WriteFile(outside, []byte("SELECT amount FROM public.payments"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(p.dir, "link.sql")); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	for _, s := range []string{`{"relation":"public.payments","column":"amount"}`, `{"relation":"x;select"}`, `{"column":"amount"}`, `{"relation":"payments","query":"fee"}`, `{"relation":"payments","compare_base":false}`, `{"relation":"payments","column":"o.bad"}`} {
		calls = append(calls, `{"name":"tessera_context","arguments":`+s+"}")
	}
	for i, r := range localSession(t, p.dir, calls) {
		if i > 0 {
			if !r.Result.Failed {
				t.Fatal(i, r)
			}
			continue
		}
		var got localreview.SQLReport
		if err := json.Unmarshal(r.Result.Structured, &got); err != nil || got.Total != 1 || got.Results[0].File != "report.sql" || got.Results[0].Relation != "public.payments" {
			t.Fatal(err, string(r.Result.Structured))
		}
	}
}

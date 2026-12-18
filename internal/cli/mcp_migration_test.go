package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestMigrationAndClientsChangedTogether(t *testing.T) {
	p := newRangeFixture(t)
	p.write("schema.sql", "CREATE TABLE line_items(id int, cents int);")
	p.write("api/queries.sql", "SELECT cents FROM line_items;\nSELECT id FROM line_items;\nINSERT INTO line_items (id,cents) VALUES(1,50);")
	p.write("client/read.sql", "SELECT cents FROM line_items;\nSELECT l.cents FROM line_items l;\nSELECT o.cents FROM line_items l JOIN other o ON o.id=l.id;")
	base := p.save()
	p.write("migrations/upgrade.sql", "-- +goose Up\nALTER TABLE line_items RENAME COLUMN cents TO amount;\n-- +goose Down\nALTER TABLE line_items RENAME COLUMN amount TO cents;")
	p.write("api/queries.sql", "SELECT amount FROM line_items;")
	p.write("client/read.sql", "SELECT id FROM line_items;")
	head := p.save()
	p.write("client/read.sql", "SELECT cents FROM line_items;")
	const report = `{"name":"tessera_review","arguments":{} }`
	const pre = `{"name":"tessera_preflight","arguments":`
	const repair = `{"name":"tessera_repair","arguments":{}}`
	flags := []string{"--base", base, "--head", head}
	results := localSession(t, p.dir, []string{
		report, pre + `{"file":"migrations/upgrade.sql","line":2}}`,
		pre + `{"file":"migrations/upgrade.sql","line":4}}`,
		pre + `{"file":"client/read.sql","line":1}}`, repair}, flags...)
	var b localreview.Brief
	if err := json.Unmarshal(results[0].Result.Structured, &b); err != nil || b.Gate != "pass" || b.Status != "needs_review" || b.Coverage.SQLFiles != 3 || b.Coverage.SQLChanges != 1 || b.Coverage.SQLFindings != 1 || b.Coverage.SQLPartial || len(b.Findings) != 1 {
		t.Fatal(err, string(results[0].Result.Structured))
	}
	f := b.Findings[0]
	if f.Rule != "SQL_COLUMN_RENAMED" || f.More != 1 || len(f.Evidence) != 3 || f.Evidence[0].Base != "api/queries.sql:1" || f.Evidence[1].Base != "api/queries.sql:3" || f.Path != "migrations/upgrade.sql:2" || f.Watch != nil {
		t.Fatal(f)
	}
	for i, r := range results[1:4] {
		var pf localreview.PreflightReport
		if err := json.Unmarshal(r.Result.Structured, &pf); err != nil || pf.Head != head || pf.Base != base || pf.MatchedReview == nil || (pf.MatchedReview.MatchedTotal == 1) != (i == 0) {
			t.Fatal(i, err, string(r.Result.Structured))
		}
	}
	var task localreview.RepairReport
	if err := json.Unmarshal(results[4].Result.Structured, &task); err != nil || len(task.Tasks) != 1 || task.Tasks[0].Caller != "api/queries.sql:1" || task.Tasks[0].Order != "" {
		t.Fatal(err, string(results[4].Result.Structured))
	}
	next := fmt.Sprintf(`{"name":"tessera_review","arguments":{"finding_id":%q,"offset":3,"expected_review":%q}}`, f.ID, b.ReviewID)
	page := localSession(t, p.dir, []string{next}, flags...)[0].Result
	if page.Failed || !strings.Contains(string(page.Structured), "client/read.sql:2") || strings.Contains(string(page.Structured), "client/read.sql:3") {
		t.Fatal(string(page.Structured))
	}
	for _, format := range []string{"markdown", "table"} {
		text, err := runCLI(t, "review", p.dir, "--head", head, "-f", format)
		if err != nil || !strings.Contains(text, "SQL_COLUMN_RENAMED") || !strings.Contains(text, "api/queries.sql:1") {
			t.Fatal(err, text)
		}
	}
}

func TestSQLReviewAmbiguityAndControls(t *testing.T) {
	p := newRangeFixture(t)
	p.write("one/init.sql", "CREATE TABLE t (id int, cost int);")
	p.write("two/init.sql", "CREATE TABLE t (id int, cost int);")
	p.write("one/write.sql", "INSERT INTO t VALUES(1, 2);\nSELECT cost FROM t;")
	p.write("two/write.sql", "INSERT INTO t (id, cost) VALUES (1,2);")
	p.save()
	p.write("one/extra.sql", "ALTER TABLE t ADD COLUMN note text;")
	p.write("two/rollback.down.sql", "ALTER TABLE t DROP COLUMN cost;")
	if r, err := p.read(); err != nil || r.SQL != nil {
		t.Fatal(err, r.SQL)
	}
	p.git("add", ".")
	if r, err := p.read("--freeze"); err != nil || r.SQL == nil || len(r.SQL.Findings) != 1 || r.SQL.Findings[0].Change != "add" || len(r.SQL.Findings[0].Uses) != 1 || r.SQL.Findings[0].Uses[0].Evidence != "positional" {
		t.Fatal(err, r.SQL)
	}
	p.write("one/extra.sql", "ALTER TABLE t DROP COLUMN cost;")
	r, err := p.read()
	if err != nil || r.SQL == nil || len(r.SQL.Findings) != 1 || len(r.SQL.Findings[0].Definitions) != 2 || len(r.SQL.Findings[0].Uses) != 3 {
		t.Fatal(err, r.SQL)
	}
	b, err := r.Brief(localreview.BriefPage{Limit: 5}, false)
	if err != nil || len(b.Findings) != 1 || !strings.Contains(b.Findings[0].Summary, "Multiple declarations") || len(b.Findings[0].SQLDefinitions) != 2 {
		t.Fatal(err, b)
	}
	p.write("one/extra.sql", "ALTER TABLE t DROP COLUMN cost;\nALTER TABLE t ADD COLUMN cost int;")
	if r, err := p.read(); err != nil || r.SQL == nil || len(r.SQL.Findings) != 0 {
		t.Fatal(err, r.SQL)
	}
	p.write("one/extra.sql", "ALTER TABLE t ADD COLUMN broken (")
	if r, err := p.read(); err != nil || r.SQL == nil || !r.SQL.Partial || len(r.SQL.Findings) != 0 {
		t.Fatal(err, r.SQL)
	}
}

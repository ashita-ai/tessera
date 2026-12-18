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

func TestNewColumnUseFromCandidate(t *testing.T) {
	p := newRangeFixture(t)
	p.write("db/init.sql", "CREATE TABLE accounting.orders (id int, cost int);")
	p.write("api/list.go", "package api\nconst statement = `SELECT id, cost FROM accounting.orders`\n")
	base := p.save()
	p.write("db/migrations/patch.sql", "-- +goose Up\nALTER TABLE accounting.orders ADD COLUMN tax int;\nUPDATE accounting.orders SET tax = 0;\n-- +goose Down\nALTER TABLE accounting.orders DROP COLUMN tax;")
	p.write("db/migrations/backfill.sql", "UPDATE accounting.orders SET tax = 1;")
	p.write("db/migrations/seed.go", "package migrations\nconst seed = `UPDATE accounting.orders SET tax = 0 WHERE tax IS NULL`\n")
	p.write("api/list.go", "package api\nconst statement = `SELECT id, cost,\n tax\n FROM accounting.orders`\n")
	p.write("sql/write.sql", "INSERT INTO accounting.orders(id, tax) VALUES(1,1);\nUPDATE accounting.orders SET tax = 2;\nSELECT id FROM accounting.orders WHERE tax>0;\nSELECT o.tax FROM accounting.orders o;")
	p.write("sql/control.sql", `SELECT * FROM accounting.orders;
SELECT cost AS tax FROM accounting.orders;
SELECT tax FROM finance.orders;
SELECT tax FROM accounting.orders o JOIN items i ON o.id=i.id;
SELECT i.tax FROM accounting.orders o JOIN items i ON o.id=i.id;`)
	if r, err := p.read(); err != nil || r.SQL != nil {
		t.Fatal(err, r.SQL)
	}
	p.git("add", ".")
	r, err := p.read("--freeze")
	if err != nil || r.SQL == nil || len(r.SQL.Findings) != 1 || len(r.SQL.Findings[0].CandidateUses) != 5 || len(r.SQL.Findings[0].Uses) != 0 {
		t.Fatal(err, r.SQL)
	}
	head := p.save()
	p.write("api/list.go", "package api\n")
	flags := []string{"--base", base, "--head", head}
	const pf = `{"name":"tessera_preflight","arguments":`
	results := localSession(t, p.dir, []string{
		`{"name":"tessera_review","arguments":{}}`,
		pf + `{"file":"db/migrations/patch.sql","line":2}}`,
		pf + `{"file":"api/list.go","line":3}}`,
		pf + `{"file":"sql/write.sql","line":4}}`,
		pf + `{"file":"sql/control.sql","line":3}}`,
		pf + `{"file":"api/list.go","line":2}}`,
		pf + `{"file":"db/migrations/patch.sql","line":3}}`,
		`{"name":"tessera_repair","arguments":{}}`,
	}, flags...)
	var b localreview.Brief
	if err := json.Unmarshal(results[0].Result.Structured, &b); err != nil || b.Gate != "pass" || b.Status != "needs_review" || len(b.Findings) != 1 || b.Coverage.SQLPartial {
		t.Fatal(err, string(results[0].Result.Structured))
	}
	f := b.Findings[0]
	if f.Rule != "SQL_NEW_COLUMN_USE" || f.Path != "db/migrations/patch.sql:2" || len(f.Evidence) != 3 || f.More != 2 || f.Evidence[0].Target != "api/list.go:3" || f.Evidence[0].Base != "" {
		t.Fatal(f)
	}
	for i, out := range results[1:7] {
		var r localreview.PreflightReport
		if err := json.Unmarshal(out.Result.Structured, &r); err != nil || r.MatchedReview == nil || (r.MatchedReview.MatchedTotal == 1) != (i < 3) {
			t.Fatal(i, err, string(out.Result.Structured))
		}
	}
	var focused localreview.PreflightReport
	if err := json.Unmarshal(results[3].Result.Structured, &focused); err != nil || focused.MatchedReview.Findings[0].Evidence[0].Target != "sql/write.sql:4" || focused.MatchedReview.Findings[0].More != 2 {
		t.Fatal(err, focused)
	}
	var repair localreview.RepairReport
	if err := json.Unmarshal(results[7].Result.Structured, &repair); err != nil || len(repair.Tasks) != 1 || repair.Tasks[0].Caller != "api/list.go:3" || repair.Tasks[0].Order != "provider_first" {
		t.Fatal(err, repair)
	}
	for _, format := range []string{"table", "markdown"} {
		out, err := runCLI(t, "review", p.dir, "--head", head, "-f", format)
		if err != nil || !strings.Contains(out, "candidate select") || !strings.Contains(out, "api/list.go:3") || strings.Contains(out, "baseline select") {
			t.Fatal(format, err, out)
		}
	}
}

func TestNewColumnUseExcludesOldSites(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api/read.sql", "SELECT tax FROM orders;")
	p.save()
	p.write("add.sql", "ALTER TABLE orders ADD COLUMN IF NOT EXISTS tax int;")
	p.write("api/read.sql", "-- new comment\nSELECT tax FROM orders;\nSELECT tax FROM orders;")
	p.git("add", ".")
	if r, err := p.read(); err != nil || r.SQL == nil || len(r.SQL.Findings) != 0 {
		t.Fatal(err, r.SQL)
	}
}

func TestNewColumnAlternativeDefinitions(t *testing.T) {
	p := newRangeFixture(t)
	p.write("schema.sql", "CREATE TABLE carts (id int);")
	base := p.save()
	p.write("schema.sql", "CREATE TABLE carts (id int,\n title text);")
	p.write("migrations/patch.sql", "ALTER TABLE carts ADD COLUMN title text;")
	p.write("sql/get.sql", "SELECT title FROM carts;")
	head := p.save()
	results := localSession(t, p.dir, []string{
		`{"name":"tessera_review","arguments":{}}`,
		`{"name":"tessera_preflight","arguments":{"file":"schema.sql","line":2}}`,
		`{"name":"tessera_preflight","arguments":{"file":"migrations/patch.sql","line":1}}`,
	}, "--base", base, "--head", head)
	var b localreview.Brief
	if err := json.Unmarshal(results[0].Result.Structured, &b); err != nil || b.Coverage.SQLChanges != 2 || len(b.Findings) != 1 {
		t.Fatal(err, string(results[0].Result.Structured))
	}
	f := b.Findings[0]
	if f.Path != "migrations/patch.sql:1" || len(f.Evidence) != 2 || f.Evidence[0].Target != "sql/get.sql:1" || f.Evidence[1].Kind != "sql_add_column" || f.Evidence[1].Target != "schema.sql:2" {
		t.Fatal(f)
	}
	for _, result := range results[1:] {
		var p localreview.PreflightReport
		if err := json.Unmarshal(result.Result.Structured, &p); err != nil || p.MatchedReview == nil || p.MatchedReview.MatchedTotal != 1 || p.MatchedReview.Findings[0].ID != f.ID {
			t.Fatal(err, string(result.Result.Structured))
		}
	}
}

func TestBackfillRolloutOrders(t *testing.T) {
	p := newRangeFixture(t)
	p.write("client/orders.sql", "SELECT state FROM orders;\nSELECT id FROM orders;")
	p.write("db/migrations/old.sql", "SELECT state FROM orders;\n")
	base := p.save()
	p.write("client/orders.sql", "SELECT payout FROM orders;\nSELECT id FROM orders;")
	p.write("db/migrations/split.sql", `ALTER TABLE orders ADD COLUMN payout text;
UPDATE orders SET payout = CASE WHEN state = 'paid' THEN 'complete' ELSE 'due' END,
    state = CASE WHEN state = 'paid' THEN 'closed' ELSE state END;`)
	head := p.save()
	results := localSession(t, p.dir, []string{
		`{"name":"tessera_preflight","arguments":{"file":"db/migrations/split.sql","line":3}}`,
		`{"name":"tessera_repair","arguments":{}}`,
		`{"name":"tessera_preflight","arguments":{"file":"client/orders.sql","line":1}}`,
		`{"name":"tessera_preflight","arguments":{"file":"client/orders.sql","line":2}}`,
	}, "--base", base, "--head", head)
	for i, result := range results {
		if i == 1 {
			var repair localreview.RepairReport
			if err := json.Unmarshal(result.Result.Structured, &repair); err != nil || len(repair.Tasks) != 2 {
				t.Fatal(err, string(result.Result.Structured))
			}
			for _, task := range repair.Tasks {
				if task.Order != "staged" || task.Caller != "client/orders.sql:1" || !strings.Contains(task.Test, "Check both orders") || strings.Contains(task.Test, "…") {
					t.Fatal(task)
				}
			}
			continue
		}
		var out localreview.PreflightReport
		if err := json.Unmarshal(result.Result.Structured, &out); err != nil || out.MatchedReview == nil {
			t.Fatal(err, string(result.Result.Structured))
		}
		m := out.MatchedReview
		if i == 3 {
			if m.MatchedTotal != 0 {
				t.Fatal(m)
			}
			continue
		}
		if m.MatchedTotal != 1 || len(m.Findings[0].Evidence) != 1 {
			t.Fatal(i, m)
		}
		f := m.Findings[0]
		if i == 0 && (f.OtherOrderPath != "db/migrations/split.sql:1" || f.Rule != "SQL_BACKFILL_REWRITE" || f.Evidence[0].Base != "client/orders.sql:1" || f.Evidence[0].Target != "") {
			t.Fatal(f)
		}
		if i == 2 && (f.OtherOrderPath != "db/migrations/split.sql:3" || f.Rule != "SQL_NEW_COLUMN_USE" || f.Evidence[0].Target != "client/orders.sql:1" || f.Evidence[0].Base != "") {
			t.Fatal(f)
		}
	}
}

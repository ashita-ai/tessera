package sqluse

import (
	"slices"
	"strings"
	"testing"
)

func TestColumn(t *testing.T) {
	q := Target{"ledger", "total"}
	for _, tc := range []struct {
		query string
		want  []Site
	}{
		{"CREATE TABLE ledger (\n id int, \n TOTAL numeric(4,2), PRIMARY KEY(id));",
			[]Site{{"ledger", 3, "declare", "column"}}},
		{"ALTER TABLE tenant.ledger ADD IF NOT EXISTS total bigint, DROP COLUMN IF EXISTS items;", []Site{{"tenant.ledger", 1, "add_column", "column"}}},
		{"ALTER TABLE ledger RENAME COLUMN total TO quantity", []Site{{"ledger", 1, "rename_column", "column"}}},
		{"ALTER TABLE ledger RENAME quantity TO total", []Site{{"ledger", 1, "rename_target", "column"}}},
		{"DROP TABLE IF EXISTS ledger", []Site{{"ledger", 1, "drop_table", "whole_table"}}},
		{"ALTER TABLE ledger DROP CONSTRAINT total", nil},
		{"SELECT SUM(total) FROM ledger WHERE amount > 0", []Site{{"ledger", 1, "select", "column"}}},
		{"SELECT id FROM ledger \n WHERE total > 0", []Site{{"ledger", 2, "reference", "column"}}},
		{"SELECT (SELECT SUM(total) FROM ledger) - coalesce((SELECT SUM(total) \n FROM ledger),0)", []Site{{"ledger", 1, "select", "column"}, {"ledger", 1, "select", "column"}}},
		{"SELECT users.total, l.id FROM users LEFT JOIN ledger l ON l.id=users.id", nil},
		{"SELECT l.total, u.total FROM users u, ledger l", []Site{{"ledger", 1, "select", "column"}}},
		{"SELECT total FROM ledger l JOIN other o ON o.id=l.id", []Site{{"ledger", 1, "select", "ambiguous_join"}}},
		{"SELECT users.* FROM users JOIN ledger ON true", nil},
		{"SELECT * FROM ledger", []Site{{"ledger", 1, "select", "wildcard"}}},
		{"SELECT COUNT(*), a * b FROM ledger", nil},
		{"SELECT count(*) as total FROM ledger ORDER BY id", nil},
		{"SELECT count(*) total FROM ledger", nil},
		{"SELECT amount total FROM ledger", nil},
		{"SELECT a.ledger.total FROM b.ledger", nil},
		{"SELECT a.id FROM ledger a JOIN other b ON b.id=a.total", []Site{{"ledger", 1, "reference", "column"}}},
		{"SELECT 'total', :total, id::total FROM ledger", nil},
		{"SELECT l.total FROM other l WHERE exists(SELECT 1 FROM ledger l)", nil},
		{"SELECT total FROM other UNION ALL SELECT id FROM ledger", nil},
		{"SELECT id FROM other UNION ALL SELECT total FROM ledger", []Site{{"ledger", 1, "select", "column"}}},
		{"WITH ledger AS (SELECT * FROM other) SELECT total FROM ledger", nil},
		{"INSERT INTO ledger (id,\n total) VALUES ($1,$2)", []Site{{"ledger", 2, "insert", "column"}}},
		{"INSERT OR REPLACE INTO ledger VALUES ($1,$2)", []Site{{"ledger", 1, "insert", "positional"}}},
		{"INSERT INTO ledger (id) SELECT total FROM foo", nil},
		{"-- name: first\nSELECT total FROM ledger\n-- name: second\nINSERT INTO ledger(id) VALUES(1)", []Site{{"ledger", 2, "select", "column"}}},
		{"UPDATE ledger SET id=1,total=7 where id=?", []Site{{"ledger", 1, "update", "column"}}},
		{"UPDATE other SET total=(SELECT total FROM ledger WHERE id=?)", []Site{{"ledger", 1, "select", "column"}}},
		{"DELETE FROM ledger WHERE total < 12", []Site{{"ledger", 1, "reference", "column"}}},
		{"-- SELECT total FROM ledger\nSELECT 'x''; SELECT total FROM ledger;'; /*/*x*/ SELECT total FROM ledger; */\n SELECT $tag$;SELECT total FROM ledger;$tag$;", nil},
		{`SELECT "TOTAL" FROM "ledger"; SELECT total FROM "Ledger"`, nil},
		{`SELECT "total" FROM "ledger"`, []Site{{"ledger", 1, "select", "column"}}},
	} {
		var got []Site
		if !q.Scan(tc.query, 1, func(site Site) { got = append(got, site) }) || !slices.Equal(tc.want, got) {
			t.Errorf("%q got %+v want %+v", tc.query, got, tc.want)
		}
	}
}

func TestSQLScope(t *testing.T) {
	q := Target{"account.ledger", ""}
	var got []Site
	q.Scan("SELECT a FROM ledger; SELECT a FROM other.ledger;SELECT a FROM account.ledger;", 7, func(s Site) { got = append(got, s) })
	if !slices.Equal(got, []Site{{"account.ledger", 7, "select", "relation"}}) {
		t.Fatal(got)
	}
	for _, v := range []string{"", "a;drop", "a.b.c", "foo.", "foo\\n", "test test", "a'b", "$1", strings.Repeat("a", 129)} {
		if _, ok := Parse(v, true); ok {
			t.Error(v)
		}
	}
	for _, v := range []string{"a", "public.Table", "Account.Quotes", "quotes$2"} {
		if parsed, ok := Parse(Identifier(v), true); !ok || parsed != v {
			t.Error(v, parsed)
		}
	}
	for _, s := range []string{"SELECT /*", "SELECT '", "SELECT $bad$", strings.Repeat("(", 65), strings.Repeat("x ", 32769)} {
		if q.Scan(s, 1, func(Site) { t.Fatal("unexpected evidence") }) {
			t.Fatal("accepted malformed or oversized statement")
		}
	}
}

func FuzzScan(f *testing.F) {
	for _, s := range []string{"CREATE TABLE tab (\nid int,\n value text);", "ALTER TABLE tab ADD COLUMN z numeric(5,2),DROP value", "SELECT (select value from tab) from tab", "INSERT INTO tab (value) SELECT * FROM tab;", "SELECT '/*'.x FROM tab", "UPDATE tab SET value=0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 128<<10 {
			return
		}
		q := Target{"tab", "value"}
		maxLine := 1 + strings.Count(src, "\n")
		q.Scan(src, 1, func(s Site) {
			if !q.Match(s.Relation) || s.Line > maxLine || s.Line < 1 {
				t.Fatalf("%+v", s)
			}
		})
		Definitions(src, func(d Definition) {
			if d.Line > maxLine || d.Line < 1 || d.Relation == "" {
				t.Fatalf("%+v", d)
			}
		})
	})
}

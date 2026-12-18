package sqluse_test

import (
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/sqluse"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Execute only these fixed test statements. The production scanner never
// sends project SQL to a database.
func TestMixedSchemas(t *testing.T) {
	const original = "CREATE TABLE bills(id integer primary key, total int not null)"
	for _, tc := range []struct {
		step, oldSQL, newSQL string
		oldFirst, newFirst   bool
	}{
		{"ALTER TABLE bills RENAME COLUMN total TO price", "SELECT total FROM bills", "SELECT price FROM bills", true, true},
		{"ALTER TABLE bills ADD COLUMN note text", "INSERT INTO bills VALUES (2,17)", "INSERT INTO bills(id,total) VALUES (2,17)", true, false},
		{"ALTER TABLE bills ADD COLUMN note text", "INSERT INTO bills (id,total) VALUES(2,17)", "INSERT INTO bills(id,total) VALUES(2,17)", false, false},
		{"ALTER TABLE bills DROP COLUMN total", "SELECT id FROM bills", "SELECT id FROM bills", false, false},
	} {
		changes, ok := sqluse.Changes("", tc.step)
		if !ok || len(changes) != 1 {
			t.Fatal(tc, changes)
		}
		change := changes[0]
		var candidate bool
		change.Scan(tc.oldSQL, 1, func(s sqluse.Site) { candidate = candidate || change.Relevant(s) })
		for _, updated := range []bool{false, true} {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			for _, stmt := range []string{original, "INSERT INTO bills VALUES (1,13)"} {
				if _, err = db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			stmt, want := tc.newSQL, tc.newFirst
			if updated {
				if _, err = db.Exec(tc.step); err != nil {
					t.Fatal(err)
				}
				stmt, want = tc.oldSQL, tc.oldFirst
			}
			if stmt[:6] == "SELECT" {
				var value int
				err = db.QueryRow(stmt).Scan(&value)
				if err == nil && (value != 1 || stmt != "SELECT id FROM bills") {
					t.Fatal(stmt, value)
				}
			} else {
				_, err = db.Exec(stmt)
				if err == nil {
					var value int
					if err = db.QueryRow("SELECT total FROM bills WHERE id=2").Scan(&value); err != nil || value != 17 {
						t.Fatal(stmt, value, err)
					}
				}
			}
			if (err != nil) != want || updated && candidate != want {
				t.Fatalf("%s: candidate=%v failure=%v err=%v", stmt, candidate, want, err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A successful SELECT can hide a change in what the application does.
// Check an unaffected order alongside one that should still offer a receipt.
func TestBackfillReceipt(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { checkReceipt(t, "sqlite", ":memory:") })
	if uri := os.Getenv("TESSERA_TEST_POSTGRES"); uri != "" {
		t.Run("PostgreSQL", func(t *testing.T) { checkReceipt(t, "pgx", uri) })
	}
}

func checkReceipt(t *testing.T, driver, dsn string) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(stmt string) {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TEMP TABLE orders(id int, state text)")
	exec("INSERT INTO orders VALUES (1, 'paid'), (2, 'open')")
	const old = "SELECT state FROM orders ORDER BY id"
	const next = "SELECT COALESCE(payout, state) FROM orders ORDER BY id"
	const add = "ALTER TABLE orders ADD COLUMN payout text"
	const backfill = `UPDATE orders SET payout = CASE WHEN state = 'paid' THEN 'complete' ELSE 'due' END,
		state = CASE WHEN state = 'paid' THEN 'closed' ELSE state END`
	changes, ok := sqluse.Changes("", add+";\n"+backfill)
	if !ok || len(changes) != 2 || changes[1].Kind != sqluse.Rewritten {
		t.Fatal(changes)
	}
	values := func(query, want string, firstReceipt bool) {
		t.Helper()
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var seen []string
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, value)
		}
		if err := rows.Err(); err != nil || strings.Join(seen, ",") != want {
			t.Fatal(err, seen, want)
		}
		for i, state := range seen {
			showReceipt := state == "paid" || (query == next && state == "complete")
			if showReceipt != (i == 0 && firstReceipt) {
				t.Fatal(query, i, state, showReceipt)
			}
		}
	}
	values(old, "paid,open", true)
	if rows, err := db.Query(next); err == nil {
		rows.Close()
		t.Fatal("new reader succeeded on the original schema")
	} else if !strings.Contains(err.Error(), "payout") {
		t.Fatal(err)
	}
	exec(add)
	values(old, "paid,open", true)
	values(next, "paid,open", true)
	exec(backfill)
	values(old, "closed,open", false)
	values(next, "complete,due", true)
}

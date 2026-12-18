package sqluse_test

import (
	"database/sql"
	"testing"

	"github.com/ashita-ai/tessera/internal/sqluse"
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

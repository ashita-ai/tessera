package sqluse

import (
	"slices"
	"testing"
)

func TestMigration(t *testing.T) {
	const create = "CREATE TABLE ledger (id int, total int);"
	const drop = "ALTER TABLE ledger DROP COLUMN total;"
	key := Target{"ledger", "total"}
	for _, tc := range []struct {
		before, after string
		want          []Change
	}{
		{"", drop, []Change{{key, Removed, 1}}},
		{"", "ALTER TABLE ledger RENAME COLUMN total TO amount;", []Change{{key, Renamed, 1}}},
		{"", drop + "\nALTER TABLE ledger ADD COLUMN total int GENERATED ALWAYS AS (id+1) STORED;", nil},
		{drop, "\n-- comment\n" + drop, nil},
		{"", "-- +goose Up\nALTER TABLE ledger ADD COLUMN total numeric(6,2);\n-- +goose Down\n" + drop, []Change{{key, Added, 2}}},
		{"", "-- +migrate Down\n" + drop, nil},
		{"", "-- migrate:down\n" + drop, nil},
		{"", "select '-- down';\n" + drop, []Change{{key, Removed, 2}}},
		{create, "CREATE TABLE ledger(id int);", []Change{{key, Removed, 1}}},
		{"CREATE TABLE ledger(id int);", create, []Change{{key, Added, 1}}},
		{create, "", nil},
		{"", create, nil},
		{"", "-- " + drop, nil},
		{"", "ALTER TABLE ledger DROP CONSTRAINT total;", nil},
	} {
		got, ok := Changes(tc.before, tc.after)
		if !ok || !slices.Equal(got, tc.want) {
			t.Errorf("%q -> %q got %+v %v", tc.before, tc.after, got, ok)
		}
	}
	if _, ok := Changes(create, "CREATE TABLE ledger (id int"); ok {
		t.Error("incomplete DDL")
	}
}

func TestDDLChangeEvidence(t *testing.T) {
	for _, tc := range []struct {
		role, match         string
		add, rename, remove bool
	}{
		{"insert", "positional", true, false, true},
		{"select", "column", false, true, true},
		{"select", "wildcard", false, false, true},
		{"mapping", "column", false, true, true},
		{"declare", "column", false, false, false},
		{"insert", "column", false, true, true},
	} {
		s := Site{Kind: tc.role, Evidence: tc.match}
		if (Change{Kind: Added}).Relevant(s) != tc.add || (Change{Kind: Removed}).Relevant(s) != tc.remove || (Change{Kind: Renamed}).Relevant(s) != tc.rename {
			t.Error(tc)
		}
	}
}

func TestBackfillRewrite(t *testing.T) {
	const add = "ALTER TABLE orders ADD COLUMN payout text;\n"
	const fill = "CASE WHEN state = 'open' THEN 'waiting' ELSE 'unknown' END"
	const other = "state = CASE WHEN state IN ('open','error') THEN coalesce(last_state, 'closed') ELSE state END"
	original := Change{Target{"orders", "payout"}, Added, 1}
	rewrite := Change{Target{"orders", "state"}, Rewritten, 3}
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{"UPDATE orders SET payout = " + fill + ",\n" + other, true},
		{"UPDATE orders AS o SET\n" + other + ", payout = " + fill + " WHERE o.id > 2", true},
		{"UPDATE orders SET payout = " + fill + ", state = state", false},
		{"UPDATE orders SET payout = " + fill + ", changed = now()", false},
		{"UPDATE orders SET payout = " + fill + " WHERE state = 'open'", false},
		{"UPDATE other SET payout = " + fill + ",\n" + other, false},
		{"UPDATE orders SET " + other, false},
		{"UPDATE orders SET payout = 'state', flag = CASE WHEN state IS NULL THEN 1 ELSE 0 END", false},
		{"-- +goose Down\nUPDATE orders SET payout = 'y', " + other, false},
		{"-- UPDATE orders SET payout = 'y', " + other, false},
	} {
		want := []Change{original}
		if tc.want {
			want = append(want, rewrite)
		}
		script := add + tc.sql + ";"
		got, ok := Changes("", script)
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s: %#v", tc.sql, got)
		}
		if same, ok := Changes(script, "\n"+script); !ok || len(same) != 0 {
			t.Fatal(same)
		}
	}
}

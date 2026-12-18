package sqluse

import (
	"cmp"
	"slices"
	"strings"
)

// Change identifies a possible forward migration in one tracked file.
// Line is always in the candidate, including the table line for a removed
// declaration. This is not a replay of the database's migration history.
type Change struct {
	Target
	Kind string
	Line int
}

const (
	Added     = "add"
	Removed   = "remove"
	Renamed   = "rename"
	Rewritten = "rewrite"
)

type shape struct {
	tables  map[string]int
	columns map[Target]int
	actions map[Target]Change
}

func forward(src string) (shape, bool) {
	state := shape{map[string]int{}, map[Target]int{}, map[Target]Change{}}
	overflow := false
	ok := statements(src, 1, forwardMigration, func(ts []token) {
		if tokens(ts).at(0) == "update" {
			state.backfill(ts)
			if len(state.actions) >= 20000 {
				overflow = true
			}
			return
		}
		ddl(ts, func(d Definition) {
			if len(state.tables)+len(state.columns)+len(state.actions) >= 20000 {
				overflow = true
				return
			}
			k := Target{d.Relation, d.Column}
			switch d.Kind {
			case "create_table":
				if _, dup := state.tables[d.Relation]; dup {
					overflow = true
				}
				state.tables[d.Relation] = d.Line
			case "declare":
				state.columns[k] = d.Line
			case "add_column", "drop_column", "rename_column", "rename_target":
				kind := Added
				switch d.Kind {
				case "drop_column":
					kind = Removed
				case "rename_column":
					kind = Renamed
				case "rename_target":
					kind = "target"
				}
				// A generated column can be dropped and reintroduced in
				// one migration. Neither its final absence nor a change
				// to the number of positional values follows from that.
				if old := state.actions[k]; old.Kind == Removed && (kind == Added || kind == "target") {
					delete(state.actions, k)
					return
				}
				state.actions[k] = Change{k, kind, d.Line}
			}
		})
	})
	return state, ok && !overflow
}

// Look for an UPDATE that populates a new column and also remaps
// another column with CASE. An old SELECT can still succeed and return
// a different value. A CASE that only fills the new column is routine.
func (s *shape) backfill(ts tokens) {
	relation, set := ts.update()
	if relation == "" {
		return
	}
	fills := false
	for field := range set.assignments {
		if s.actions[Target{relation, field.value}].Kind == Added {
			fills = true
			break
		}
	}
	if !fills {
		return
	}
	for field, value := range set.assignments {
		k := Target{relation, field.value}
		if s.actions[k].Kind != "" || value.at(0) != "case" || value.at(len(value)-1) != "end" {
			continue
		}
		for i := range value {
			if value.name(i) == field.value && value.at(i+1) != "(" {
				s.actions[k] = Change{k, Rewritten, field.line}
				break
			}
		}
	}
}

func Changes(before, after string) ([]Change, bool) {
	old, ok := forward(before)
	if !ok {
		return nil, false
	}
	now, ok := forward(after)
	if !ok {
		return nil, false
	}
	var out []Change
	for k, c := range now.actions {
		if c.Kind != "target" && old.actions[k].Kind != c.Kind {
			out = append(out, c)
		}
	}
	// Compare explicit column lists only when both sides declare this
	// table. Removing an entire migration file is not a DROP statement.
	for k := range old.columns {
		if now.columns[k] == 0 && now.tables[k.Relation] != 0 && now.actions[k].Kind == "" {
			out = append(out, Change{k, Removed, now.tables[k.Relation]})
		}
	}
	for k, line := range now.columns {
		if old.columns[k] == 0 && old.tables[k.Relation] != 0 && now.actions[k].Kind == "" {
			out = append(out, Change{k, Added, line})
		}
	}
	slices.SortFunc(out, func(a, b Change) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), strings.Compare(a.Relation, b.Relation), strings.Compare(a.Column, b.Column))
	})
	return out, true
}

// A rename need not affect positional values. An addition can invalidate
// their count even if no existing column is named in the statement.
func (c Change) Relevant(site Site) bool {
	switch site.Kind {
	case "mapping", "select", "reference", "update", "insert":
	default:
		return false
	}
	switch c.Kind {
	case Added:
		return site.Evidence == "positional"
	case Rewritten:
		return site.Kind == "select" && site.NamedColumn()
	case Renamed:
		return site.NamedColumn() || site.Evidence == "ambiguous_join"
	default:
		return true
	}
}

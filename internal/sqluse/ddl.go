package sqluse

import "strings"

// Definition is a physical identifier in a DDL statement. Both sides of a
// rename get a site. No ordering of migrations is implied.
type Definition struct {
	Relation, Column string
	Kind             string
	Line             int
}

func Definitions(src string, emit func(Definition)) bool {
	return lex(src, 1, func(ts []token) { ddl(ts, emit) })
}

func ddl(ts tokens, emit func(Definition)) {
	i := 1
	verb := ts.at(0)
	switch verb {
	case "create":
		if ts.at(i) == "temporary" || ts.at(i) == "temp" || ts.at(i) == "unlogged" {
			i++
		}
	case "drop", "alter":
	default:
		return
	}
	if ts.at(i) != "table" {
		return
	}
	i++
	if verb == "create" {
		i = ts.after(i, "if", "not", "exists")
	} else {
		i = ts.after(i, "if", "exists")
	}
	i = ts.after(i, "only")
	table, j := ts.relation(i)
	if table == "" {
		return
	}
	// A line lookup with limit one should lead with a changed column
	// even if ALTER TABLE and DROP COLUMN share a line.
	defer emit(Definition{table, "", verb + "_table", ts[i].line})
	switch verb {
	case "create":
		if ts.at(j) != "(" {
			return
		}
		end := ts.close(j)
		for k := j + 1; k < end; k++ {
			if ts.at(k) == "(" {
				k = ts.close(k)
				continue
			}
			if k != j+1 && ts.at(k-1) != "," {
				continue
			}
			switch ts.at(k) {
			case "primary", "unique", "constraint", "check", "foreign", "exclude", "like":
				continue
			}
			if column := ts.name(k); column != "" && ts.at(k+1) != ")" && ts.at(k+1) != "," {
				emit(Definition{table, column, "declare", ts[k].line})
			}
		}
	case "alter":
		for k := j; k < len(ts); k++ {
			if ts.at(k) == "(" {
				k = ts.close(k)
				continue
			}
			if k != j && ts.at(k-1) != "," {
				continue
			}
			action := ts.at(k)
			switch action {
			case "rename", "add", "alter", "drop":
			default:
				continue
			}
			p := ts.after(k+1, "column")
			switch ts.at(p) {
			case "constraint", "index", "primary", "foreign", "unique", "check", "to", "key", "owner", "partition", "trigger":
				continue
			}
			p = ts.after(p, "if", "not", "exists")
			p = ts.after(p, "if", "exists")
			if name := ts.name(p); name != "" {
				emit(Definition{table, name, action + "_column", ts[p].line})
				if action == "rename" && ts.at(p+1) == "to" && ts.name(p+2) != "" {
					emit(Definition{table, ts.name(p + 2), "rename_target", ts[p+2].line})
				}
			}
		}
	}
}

// Identifier returns a spelling suitable for the next lookup.
func Identifier(s string) string {
	left, right, ok := strings.Cut(s, ".")
	if ok {
		return Identifier(left) + "." + Identifier(right)
	}
	if s != strings.ToLower(s) {
		return `"` + s + `"`
	}
	return s
}

// Parse accepts simple names, with one optional schema for a relation.
// Use a narrow grammar to prevent a query from supplying SQL text.
func Parse(input string, allowSchema bool) (string, bool) {
	first, rest, dot := strings.Cut(input, ".")
	if dot {
		if !allowSchema {
			return "", false
		}
		a, ok1 := Parse(first, false)
		b, ok2 := Parse(rest, false)
		return a + "." + b, ok1 && ok2
	}
	if len(first) >= 2 && first[0] == '"' && first[len(first)-1] == '"' {
		s := first[1 : len(first)-1]
		return s, plain(s)
	}
	return strings.ToLower(first), plain(first)
}

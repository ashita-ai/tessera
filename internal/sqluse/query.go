package sqluse

import "strings"

// Target uses parsed names. A bare relation can match any schema.
type Target struct {
	Relation, Column string
}

type Site struct {
	Relation string `json:"relation"`
	Line     int    `json:"line"`
	Kind     string `json:"kind"`
	Evidence string `json:"evidence"`
}

func (q Target) Match(name string) bool {
	return name == q.Relation || strings.HasSuffix(name, "."+q.Relation)
}

func (q Target) Scan(src string, line int, emit func(Site)) bool {
	out := search{q, emit}
	return lex(src, line, func(ts []token) { out.statement(ts) })
}

type search struct {
	Target
	emit func(Site)
}

func (s search) statement(ts tokens) {
	switch ts.at(0) {
	case "create", "alter", "drop":
		ddl(ts, func(d Definition) {
			if !s.Match(d.Relation) {
				return
			}
			if s.Column == "" {
				if d.Column == "" {
					s.emit(Site{d.Relation, d.Line, d.Kind, "relation"})
				}
			} else if d.Column == s.Column {
				s.emit(Site{d.Relation, d.Line, d.Kind, "column"})
			} else if d.Kind == "drop_table" {
				s.emit(Site{d.Relation, d.Line, d.Kind, "whole_table"})
			}
		})
	case "select", "update", "insert", "delete", "replace":
		// Scope subqueries independently. Hide their aliases, column names
		// and FROM clauses from the outer query. Lexing bounded nesting.
		for i := 0; i < len(ts); i++ {
			if ts.at(i) != "(" {
				continue
			}
			switch ts.at(i + 1) {
			case "select", "with":
				end := ts.close(i)
				s.statement(ts[i+1 : end])
				for j := i + 1; j < end; j++ {
					ts[j].value = "?"
				}
				i = end
			}
		}
		if ts.at(0) == "insert" || ts.at(0) == "replace" {
			s.insert(ts)
			return
		}
		start := 0
		for i := 0; i < len(ts); i++ {
			switch ts.at(i) {
			case "(":
				i = ts.close(i)
			case "union", "intersect", "except":
				s.query(ts[start:i])
				start = ts.after(i+1, "all")
			}
		}
		s.query(ts[start:])
	}
}

func (s search) insert(ts tokens) {
	i := 1
	if ts.at(i) == "or" {
		i += 2
	}
	if ts.at(i) != "into" {
		return
	}
	name, end := ts.relation(i + 1)
	if name == "" {
		return
	}
	if s.Match(name) {
		switch {
		case s.Column == "":
			s.emit(Site{name, ts[i+1].line, "insert", "relation"})
		case ts.at(end) == "(":
			for j, stop := end+1, ts.close(end); j < stop; j++ {
				if ts.name(j) == s.Column {
					s.emit(Site{name, ts[j].line, "insert", "column"})
				}
			}
		case ts.at(end) == "values" || ts.at(end) == "select":
			s.emit(Site{name, ts[i+1].line, "insert", "positional"})
		}
	}
	if ts.at(end) == "(" {
		end = ts.close(end) + 1
	}
	if ts.at(end) == "select" {
		s.statement(ts[end:])
	}
}

type source struct {
	relation string
	line     int
	kind     string
}

// Match only within the current SELECT, UPDATE or DELETE. For joins, do
// not attribute a bare column to either table. Keep it as a separate lead.
func (s search) query(ts tokens) {
	kind := ts.at(0)
	if kind != "select" && kind != "update" && kind != "delete" {
		return
	}
	var selected source
	aliases := map[string]source{}
	tables := 0
	inFrom := false
	from, where := len(ts), len(ts)
	for i := 0; i < len(ts); i++ {
		switch ts.at(i) {
		case "(":
			i = ts.close(i)
			continue
		case "from":
			inFrom = true
			from = min(i, from)
		case "join", ",":
			if !inFrom {
				continue
			}
		case "update":
			if i != 0 {
				continue
			}
		case "where", "group", "order", "having", "limit", "returning":
			inFrom = false
			where = min(i, where)
			continue
		default:
			continue
		}
		name, j := ts.relation(i + 1)
		if name == "" || ts.at(j) == "(" {
			return
		}
		alias := ts[j-1].value
		switch ts.at(j) {
		case "as":
			alias = ts.name(j + 1)
			j += 2
		case "where", "group", "order", "inner", "outer", "cross", "full", "natural", "right", "left", "join", "on", "using", "having", "limit", "offset", "set", "returning", "for":
		default:
			if a := ts.name(j); a != "" {
				alias = a
				j++
			}
		}
		if _, exists := aliases[alias]; exists || alias == "" {
			return
		}
		role := kind
		if kind == "update" && i > 0 {
			role = "reference"
		}
		item := source{name, ts[i+1].line, role}
		aliases[alias] = item
		tables++
		if s.Match(name) {
			selected = item
		}
		// Mask table and alias declarations before matching identifiers.
		for k := i + 1; k < j; k++ {
			ts[k].value = "?"
		}
		i = j - 1
	}
	if selected.relation == "" {
		return
	}
	if s.Column == "" {
		for _, a := range aliases {
			if s.Match(a.relation) {
				s.emit(Site{a.relation, a.line, a.kind, "relation"})
			}
		}
		return
	}
	for i, t := range ts {
		if i == 0 || ts.at(i+1) == "." || ts.at(i+1) == "(" || ts.at(i-1) == "as" || ts.at(i-1) == ":" {
			continue
		}
		// A trailing projection label, including count(*) total, need not
		// name a physical column. It may be repeated in ORDER BY.
		if i < from && kind == "select" && (i+1 == from || ts.at(i+1) == ",") && ts.at(i-1) != "select" && ts.at(i-1) != "distinct" && ts.at(i-1) != "all" &&
			(ts.name(i-1) != "" || ts.at(i-1) == ")" || ts.at(i-1) == "?") {
			continue
		}
		evidence := "column"
		if ts.at(i) == "*" {
			// COUNT(*), arithmetic and table.* have different meanings.
			if kind != "select" || i >= from || (ts.at(i-1) != "." && ts.at(i-1) != "select" && ts.at(i-1) != "distinct" && ts.at(i-1) != ",") {
				continue
			}
			evidence = "wildcard"
		} else if ts.name(i) != s.Column {
			continue
		}
		match := selected
		if ts.at(i-1) == "." {
			match = aliases[ts.name(i-2)]
			if !s.Match(match.relation) || ts.at(i-3) == "." && ts.name(i-4)+"."+ts.name(i-2) != match.relation {
				continue
			}
		} else if tables > 1 && evidence == "column" {
			evidence = "ambiguous_join"
		}
		role := kind
		switch {
		case i > where || kind == "delete" || kind == "select" && i > from:
			role = "reference"
		case kind == "update" && (ts.at(i+1) != "=" || (ts.at(i-1) != "set" && ts.at(i-1) != ",")):
			role = "reference"
		}
		s.emit(Site{match.relation, t.line, role, evidence})
	}
}

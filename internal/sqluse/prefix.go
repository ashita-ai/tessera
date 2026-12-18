package sqluse

func (s Site) NamedColumn() bool {
	return s.Evidence == "column" || s.Evidence == "assignment_prefix"
}

// UpdatePrefix handles the literal before the first concatenation. A named
// SET destination is fixed even if the rest of the expression is dynamic.
// Never infer a field read, join source or predicate from this fragment.
func (q Target) UpdatePrefix(src string, line int, emit func(Site)) {
	statements(src, line, literalPrefix, func(raw []token) {
		ts := tokens(raw)
		if ts.at(0) == "with" && ts.name(1) != "" && ts.at(2) == "as" && ts.at(3) == "(" {
			ts = ts[4:]
		}
		name, set := ts.update()
		if name == "" || !q.Match(name) {
			return
		}
		if q.Column == "" {
			emit(Site{name, ts[1].line, "update", "relation_prefix"})
			return
		}
		for field := range set.assignments {
			if field.value == q.Column {
				emit(Site{name, field.line, "update", "assignment_prefix"})
			}
		}
	})
}

func (ts tokens) update() (string, tokens) {
	if ts.at(0) != "update" {
		return "", nil
	}
	name, i := ts.relation(1)
	if ts.at(i) == "as" && ts.name(i+1) != "" {
		i += 2
	}
	if ts.at(i) != "set" {
		return "", nil
	}
	return name, ts[i+1:]
}

// Keep nested commas out of the assignment list. The last expression
// may be incomplete when examining the prefix of a dynamic query.
func (ts tokens) assignments(yield func(token, tokens) bool) {
	for len(ts) > 1 && ts.name(0) != "" && ts.at(1) == "=" {
		i := 2
	scan:
		for ; i < len(ts); i++ {
			switch ts.at(i) {
			case "(":
				i = ts.close(i)
			case ",", ")", "where", "returning", "[", "]":
				break scan
			case "from":
				if ts.at(i-1) != "distinct" {
					break scan
				}
			}
		}
		if !yield(ts[0], ts[2:min(i, len(ts))]) || ts.at(i) != "," {
			return
		}
		ts = ts[i+1:]
	}
}

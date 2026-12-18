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
		if ts.at(0) != "update" {
			return
		}
		name, i := ts.relation(1)
		if name == "" || !q.Match(name) {
			return
		}
		if ts.at(i) == "as" && ts.name(i+1) != "" {
			i += 2
		}
		if ts.at(i) != "set" {
			return
		}
		if q.Column == "" {
			emit(Site{name, ts[1].line, "update", "relation_prefix"})
			return
		}
		for i++; i < len(ts); i++ {
			if ts.name(i) == "" || ts.at(i+1) != "=" {
				return
			}
			if ts.name(i) == q.Column {
				emit(Site{name, ts[i].line, "update", "assignment_prefix"})
			}
			i += 2
			for ; i < len(ts) && ts.at(i) != ","; i++ {
				switch ts.at(i) {
				case "(":
					i = ts.close(i)
				case ")", "where", "returning", "[", "]":
					return
				case "from":
					if ts.at(i-1) != "distinct" {
						return
					}
				}
			}
		}
	})
}

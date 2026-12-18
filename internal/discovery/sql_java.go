package discovery

import (
	"strings"

	"github.com/ashita-ai/tessera/internal/sqluse"
)

// Do not treat JPQL entity names as physical table names. Only read native
// Spring queries and single-entity, explicitly named persistence mappings.
func javaSQL(src string, q sqluse.Target, emit func(sqluse.Site)) bool {
	ts := javaTokens(src)
	if len(ts) == 0 {
		return false
	}
	match := jsMatchDelims(ts)
	var jpa, spring, entity bool
	var classes, tables int
	var table sqluse.Site
	var columns []sqluse.Site
	complete := true
	for i := 0; i < len(ts); i++ {
		switch {
		case startsTokens(ts[i:], "import", "org", ".", "springframework", ".", "data", ".", "jpa", ".", "repository", ".", "Query", ";"):
			spring = true
		case startsTokens(ts[i:], "import", "jakarta", ".", "persistence", ".", "Entity", ";"), startsTokens(ts[i:], "import", "javax", ".", "persistence", ".", "Entity", ";"):
			jpa = true
		case startsTokens(ts[i:], "class"):
			classes++
		case startsTokens(ts[i:], "@", "Entity"):
			entity = true
		case startsTokens(ts[i:], "@", "Query", "("), startsTokens(ts[i:], "@", "Table", "("), startsTokens(ts[i:], "@", "Column", "("):
			end := match[i+2]
			if end <= i+2 {
				return false
			}
			args := map[string][]jsToken{}
			for _, p := range jsSplitArgs(ts, match, i+3, end) {
				arg := ts[p[0]:p[1]]
				if len(arg) >= 3 && startsTokens(arg[1:], "=") {
					args[arg[0].value] = arg[2:]
				}
			}
			attr := func(k string) string {
				if a := args[k]; len(a) == 1 && a[0].literal {
					return a[0].value
				}
				return ""
			}
			switch ts[i+1].value {
			case "Query":
				if spring && len(args["nativeQuery"]) == 1 && startsTokens(args["nativeQuery"], "true") {
					body, line, ok := javaSQLLiteral(args["value"])
					if !ok || !q.Scan(body, line, emit) {
						complete = false
					}
				}
			case "Table":
				tables++
				t := attr("name")
				if args["schema"] != nil {
					t = attr("schema") + "." + t
				}
				if relation, ok := sqluse.Parse(t, true); ok && q.Match(relation) {
					table = sqluse.Site{Relation: relation, Kind: "mapping", Evidence: "relation", Line: ts[i].line}
				}
			case "Column":
				if name, ok := sqluse.Parse(attr("name"), false); ok && name == q.Column && args["table"] == nil {
					columns = append(columns, sqluse.Site{Kind: "mapping", Evidence: "column", Line: ts[i].line})
				}
			}
			i = end
		}
	}
	if jpa && entity && classes == 1 && tables == 1 && table.Relation != "" {
		if q.Column == "" {
			emit(table)
		}
		for _, col := range columns {
			col.Relation = table.Relation
			emit(col)
		}
	}
	return complete
}

// Preserve physical Java lines only at whitespace boundaries, never in the
// middle of an identifier or a line comment.
func javaSQLLiteral(ts []jsToken) (string, int, bool) {
	if len(ts)%2 == 0 {
		return "", 0, false
	}
	var out strings.Builder
	for i, t := range ts {
		if i%2 == 1 {
			if !startsTokens(ts[i:], "+") {
				return "", 0, false
			}
			continue
		}
		if !t.literal || strings.Contains(t.value, `\`) || strings.Contains(t.value, "--") {
			return "", 0, false
		}
		if i > 0 && t.line != ts[i-2].line {
			if !strings.HasSuffix(ts[i-2].value, " ") && !strings.HasPrefix(t.value, " ") {
				return "", 0, false
			}
			out.WriteString(strings.Repeat("\n", t.line-ts[i-2].line))
		}
		out.WriteString(t.value)
	}
	return out.String(), ts[0].line, true
}

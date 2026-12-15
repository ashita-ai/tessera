package discovery

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
)

var writeIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// PythonKeyWrites records up to 256 literal subscript assignments in known
// handlers, keyed by the physical line of the assignment. It does not infer
// whether the value is returned. Keep neither source text nor assigned values.
func PythonKeyWrites(tree fs.FS, file string, spans []HandlerSpan) map[int]string {
	if !strings.HasSuffix(file, ".py") || !fs.ValidPath(file) || strings.ContainsAny(file, "\\:\x00") || isTestFile(path.Base(file)) {
		return nil
	}
	starts := map[int]HandlerSpan{}
	for _, span := range spans {
		if span.File == file && span.Name != "" && span.Start > 0 && span.End > span.Start {
			if prev, ok := starts[span.Start]; ok && prev != span {
				span = HandlerSpan{Start: span.Start} // conflicting registrations
			}
			starts[span.Start] = span
		}
	}
	if len(starts) == 0 || !pythonSourceFile(tree, file) {
		return nil
	}
	data, ok := readCandidate(tree, file, 1<<20)
	if !ok {
		return nil
	}

	writes := map[int]string{}
	var fn HandlerSpan
	var header, continued bool
	var base, nested int
	pythonStatementLines(string(data), func(ts []jsToken, indent, end int) {
		first, last := ts[0], ts[len(ts)-1]
		skip := continued
		continued = !last.literal && last.value == "\\"
		if skip || len(writes) >= 256 {
			return
		}
		// A line inside nested registered handlers would be attributed to
		// both. Keep the outer scope and skip the nested function as usual.
		if span, ok := starts[first.line]; ok && first.line > fn.End {
			fn, base, nested, header = span, indent, 0, true
		}
		if end > fn.End {
			return
		}
		if header {
			if !first.literal && first.value == "@" && indent == base {
				return
			}
			if name, ok := pythonHandlerName(ts); !ok || name != fn.Name || indent != base {
				fn = HandlerSpan{}
			}
			header = false
			return
		}
		if indent <= base {
			fn = HandlerSpan{}
			return
		}
		if nested > 0 && indent > nested {
			return
		}
		nested = 0
		if !first.literal && (first.value == "def" || first.value == "class" || first.value == "async" && len(ts) > 1 && ts[1].value == "def") {
			nested = indent
			return
		}
		if continued {
			return
		}
		if key := pythonWriteKey(ts); key != "" {
			writes[first.line] = strings.Clone(key)
		}
	})
	return writes
}

func pythonWriteKey(ts []jsToken) string {
	if len(ts) < 6 || ts[5].line != ts[0].line || ts[0].literal || !writeIdentifier.MatchString(ts[0].value) ||
		ts[1].literal || ts[1].value != "[" || !ts[2].literal || !writeIdentifier.MatchString(ts[2].value) ||
		ts[3].literal || ts[3].value != "]" || ts[4].literal || ts[4].value != "=" {
		return ""
	}
	depth := 0
	for i := 5; i < len(ts); i++ {
		t := ts[i]
		if t.literal {
			continue
		}
		switch t.value {
		case ";":
			return ""
		case "=":
			if depth != 0 {
				continue
			}
			if i == 5 {
				return "" // receiver[key] == value
			}
			// A comparison on the right still assigns a boolean value.
			if i+1 < len(ts) && !ts[i+1].literal && ts[i+1].value == "=" {
				i++
				continue
			}
			if prev := ts[i-1]; prev.literal || (prev.value != "!" && prev.value != "<" && prev.value != ">") {
				return "" // chained assignment
			}
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
	}
	return ts[2].value
}

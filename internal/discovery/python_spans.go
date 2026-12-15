package discovery

import (
	"io/fs"
	"path"
	"strconv"
	"strings"
)

// PythonRouteSpans maps existing registration locations to their handlers.
// It reads only the listed Python files. Stacked registrations share a span
// starting at the first decorator, even when it is a non-route decorator.
func PythonRouteSpans(tree fs.FS, locations []string) map[string]HandlerSpan {
	files := map[string]map[int]string{}
	for _, location := range locations {
		name, raw, ok := strings.Cut(location, ":")
		if !ok || !strings.HasSuffix(name, ".py") || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") || isTestFile(path.Base(name)) {
			continue
		}
		line, err := strconv.Atoi(raw)
		if err != nil || line <= 0 || strconv.Itoa(line) != raw {
			continue
		}
		if files[name] == nil {
			files[name] = map[int]string{}
		}
		files[name][line] = location
	}
	out := map[string]HandlerSpan{}
	for name, lines := range files {
		if !pythonSourceFile(tree, name) {
			continue
		}
		if data, ok := readCandidate(tree, name, 1<<20); ok {
			indexPythonSpans(name, string(data), lines, out)
		}
	}
	return out
}

// Check ancestors first, since a regular file can be behind a directory link.
func pythonSourceFile(tree fs.FS, name string) bool {
	links, ok := tree.(fs.ReadLinkFS)
	if !ok {
		// Virtual or confined filesystems may only expose Open.
		return true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			info, err := links.Lstat(name[:i])
			if err != nil || !info.IsDir() {
				return false
			}
		}
	}
	info, err := links.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

func indexPythonSpans(file, src string, locations map[int]string, out map[string]HandlerSpan) {
	type endpoint struct {
		span   HandlerSpan
		indent int
		keys   []string
	}
	var pending endpoint
	var active []endpoint
	var last jsToken
	lines := strings.Split(src, "\n")
	imports := &pyScope{names: map[string]pyBinding{}}

	advance := func(line, indent int) {
		end := pythonTokenEnd(lines, last, line)
		for i := end; i < line-1; i++ {
			if s := strings.TrimSpace(lines[i]); s != "" && !strings.HasPrefix(s, "#") {
				// The bounded lexer skipped a statement. Don't span unknown code.
				active, pending = nil, endpoint{}
				return
			}
		}
		for len(active) > 0 && indent <= active[len(active)-1].indent {
			fn := active[len(active)-1]
			active = active[:len(active)-1]
			if end >= fn.span.End {
				fn.span.End = end
				for _, key := range fn.keys {
					out[key] = fn.span
				}
			}
		}
	}

	pythonStatements(src, func(ts []jsToken, indent int) {
		first := ts[0]
		if !last.literal && last.value == "\\" {
			last = ts[len(ts)-1] // explicit line continuation in a body
			return
		}
		advance(first.line, indent)
		last = ts[len(ts)-1]
		if indent != pending.indent {
			pending = endpoint{}
		}
		if !first.literal && first.value == "from" && indent == 0 {
			imports.fromImport(file, ts[1:])
		}
		if !first.literal && first.value == "@" {
			if pending.span.Start == 0 {
				pending.indent, pending.span.Start = indent, first.line
			}
			if key := locations[first.line]; key != "" && pythonHTTPDecorator(ts, imports) {
				pending.keys = append(pending.keys, key)
			}
			return
		}
		if len(pending.keys) > 0 {
			if name, ok := pythonHandlerName(ts); ok {
				pending.span.File, pending.span.Name = file, strings.Clone(name)
				pending.span.End = last.line
				if !last.literal && last.value == ":" {
					pending.span.End++ // the indented suite must contain a statement
				}
				active = append(active, pending)
			}
		}
		pending = endpoint{}
	})
	advance(len(lines)+1, -1)
}

// The lexer reports the opening line of a multiline literal and replaces
// triple-quoted contents with "?". Find its closing line before interpreting
// trailing comments, which can themselves contain quotes.
func pythonTokenEnd(lines []string, last jsToken, next int) int {
	if !last.literal || last.value != "?" {
		return last.line + strings.Count(last.value, "\n")
	}
	for _, quote := range []string{`"""`, "'''"} {
		if strings.Count(lines[last.line-1], quote)%2 == 0 {
			continue
		}
		for i := last.line; i < next-1; i++ {
			if strings.Contains(lines[i], quote) {
				return i + 1
			}
		}
	}
	return last.line
}

func pythonHTTPDecorator(ts []jsToken, imports *pyScope) bool {
	if len(ts) < 5 || ts[len(ts)-1].value != ")" {
		return false
	}
	if ts[2].value == "(" {
		b := imports.names[ts[1].value]
		return ts[1].value == "expose" || b.module == "flask_appbuilder/api" && b.name == "expose"
	}
	method := ts[3].value
	return ts[2].value == "." && ts[4].value == "(" &&
		(method == "route" || method == "api_route" || isHTTPMethod(strings.ToUpper(method)))
}

func pythonHandlerName(ts []jsToken) (string, bool) {
	if !ts[0].literal && ts[0].value == "async" {
		ts = ts[1:]
	}
	if len(ts) < 5 || ts[0].literal || ts[0].value != "def" || ts[1].literal || !jsName.MatchString(ts[1].value) || ts[2].value != "(" {
		return "", false
	}
	depth := 0
	for _, t := range ts[2:] {
		if t.literal {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case ":":
			if depth == 0 {
				return ts[1].value, true
			}
		}
	}
	return "", false
}

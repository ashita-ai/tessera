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
	return pythonRouteSpans(tree, locations, nil)
}

func pythonRouteSpans(tree fs.FS, locations []string, writes map[string][]HTTPStatusWrite) map[string]HandlerSpan {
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
			src := string(data)
			indexPythonSpans(name, src, lines, out)
			if writes != nil && strings.Contains(src, "HTTPException") {
				indexPythonStatus(name, src, lines, out, writes)
			}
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
		span       HandlerSpan
		indent     int
		keys       []string
		allowClass bool
	}
	var pending endpoint
	var active []endpoint
	var last jsToken
	var end int
	lines := strings.Split(src, "\n")
	imports := &pyScope{names: map[string]pyBinding{}}

	advance := func(line, indent int) {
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

	pythonStatementLines(src, func(ts []jsToken, indent, line int) {
		first := ts[0]
		if !last.literal && last.value == "\\" {
			last, end = ts[len(ts)-1], line // explicit line continuation in a body
			return
		}
		advance(first.line, indent)
		last, end = ts[len(ts)-1], line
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
			if key := locations[first.line]; key != "" {
				if pythonHTTPDecorator(ts, imports) {
					pending.keys = append(pending.keys, key)
				} else if kind, ok := pythonWorkflowDecorator(ts); ok {
					pending.keys = append(pending.keys, key)
					if kind == "workflow_class" {
						pending.allowClass = true
					}
				}
			}
			return
		}
		if len(pending.keys) > 0 {
			if name, ok := pythonSpanTargetName(ts, pending.allowClass); ok {
				pending.span.File, pending.span.Name = file, strings.Clone(name)
				pending.span.End = end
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

func pythonHTTPDecorator(ts []jsToken, imports *pyScope) bool {
	if len(ts) < 5 || !startsTokens(ts, "@") || !startsTokens(ts[len(ts)-1:], ")") || ts[1].literal || ts[1].skipped {
		return false
	}
	if startsTokens(ts[2:], "(") {
		b := imports.names[ts[1].value]
		return ts[1].value == "expose" || b.module == "flask_appbuilder/api" && b.name == "expose"
	}
	if !startsTokens(ts[2:], ".") || ts[3].literal || ts[3].skipped || !startsTokens(ts[4:], "(") {
		return false
	}
	method := ts[3].value
	return method == "route" || method == "api_route" || isHTTPMethod(strings.ToUpper(method))
}

func pythonWorkflowDecorator(ts []jsToken) (string, bool) {
	if len(ts) < 4 || !startsTokens(ts, "@") {
		return "", false
	}
	// Collect dotted attribute chain after '@' up to '(' or end of decorator.
	var parts []string
	for i := 1; i < len(ts); i++ {
		if ts[i].literal || ts[i].skipped {
			return "", false
		}
		if ts[i].value == "(" {
			break
		}
		if len(parts) > 0 {
			if ts[i].value != "." {
				return "", false
			}
			i++
			if i >= len(ts) || ts[i].literal || ts[i].skipped {
				return "", false
			}
		}
		parts = append(parts, ts[i].value)
	}
	if len(parts) < 2 {
		return "", false
	}
	owner, attr := parts[len(parts)-2], parts[len(parts)-1]
	switch {
	case owner == "workflow" && attr == "defn":
		return "workflow_class", true
	case owner == "activity" && attr == "defn":
		return "activity", true
	case owner == "DBOS" && attr == "workflow":
		return "workflow", true
	}
	return "", false
}

func pythonHandlerName(ts []jsToken) (string, bool) {
	name, _, _, ok := pyDefHeader(ts)
	return name, ok
}

func pythonSpanTargetName(ts []jsToken, allowClass bool) (string, bool) {
	if name, ok := pythonHandlerName(ts); ok {
		return name, true
	}
	if allowClass && len(ts) >= 2 && !ts[0].literal && ts[0].value == "class" && !ts[1].literal && !ts[1].skipped && jsName.MatchString(ts[1].value) {
		return ts[1].value, true
	}
	return "", false
}

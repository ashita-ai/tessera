package discovery

import (
	"io/fs"
	"path"
	"strconv"
	"strings"
)

// JSRouteSpans maps existing JavaScript/TypeScript HTTP registration locations
// (file:line) to their handler spans, covering inline Express/Fastify/Hono
// callbacks, Next.js App Router exports, and same-file referenced handler
// functions.
func JSRouteSpans(tree fs.FS, locations []string) map[string]HandlerSpan {
	files := map[string]map[int]string{}
	for _, loc := range locations {
		i := strings.LastIndexByte(loc, ':')
		if i <= 0 {
			continue
		}
		name := loc[:i]
		raw := loc[i+1:]
		if !jsSpanFile(name) || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
			continue
		}
		line, err := strconv.Atoi(raw)
		if err != nil || line <= 0 || strconv.Itoa(line) != raw {
			continue
		}
		if files[name] == nil {
			files[name] = map[int]string{}
		}
		files[name][line] = loc
	}

	out := map[string]HandlerSpan{}
	remaining := 32 << 20
	for _, name := range sortedKeys(files) {
		if remaining <= 0 {
			break
		}
		if !pythonSourceFile(tree, name) {
			continue
		}
		data, ok := readCandidate(tree, name, int64(min(remaining, 1<<20)))
		if !ok {
			continue
		}
		remaining -= len(data)
		indexJSSpans(name, string(data), files[name], out)
	}
	return out
}

func jsSpanFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".d.ts") || isTestFile(path.Base(lower)) {
		return false
	}
	switch path.Ext(lower) {
	case ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs":
		return true
	}
	return false
}

func isJSRouteVerb(name string) bool {
	upper := strings.ToUpper(name)
	if name != strings.ToLower(upper) {
		return false
	}
	return upper == "ALL" || (isHTTPMethod(upper) && upper != "TRACE")
}

// jsMatchDelim finds the matching closing delimiter for `(`, `{`, or `[` at
// openIdx without an artificial token-count cap, so large handler bodies stay
// intact within the 1 MiB file limit.
func jsMatchDelim(tokens []jsToken, openIdx int) int {
	if openIdx < 0 || openIdx >= len(tokens) || tokens[openIdx].literal || tokens[openIdx].skipped {
		return -1
	}
	open := tokens[openIdx].value
	var closeVal string
	switch open {
	case "(":
		closeVal = ")"
	case "{":
		closeVal = "}"
	case "[":
		closeVal = "]"
	default:
		return -1
	}
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case open:
			depth++
		case closeVal:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// jsSkipGenerics skips an optional `<...>` generic parameter/argument list.
func jsSkipGenerics(tokens []jsToken, idx int) int {
	if idx >= len(tokens) || tokens[idx].literal || tokens[idx].skipped || tokens[idx].value != "<" {
		return idx
	}
	depth := 0
	for i := idx; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "<":
			depth++
		case ">":
			if i > idx && !tokens[i-1].literal && !tokens[i-1].skipped && tokens[i-1].value == "=" && tokens[i-1].line == tokens[i].line {
				continue
			}
			depth--
			if depth == 0 {
				return i + 1
			}
		case ";", "{":
			return idx
		}
	}
	return idx
}

// jsFunctionEnd finds the closing token index of a function or arrow body
// starting at the `(` of a parameter list or single arrow parameter, or at
// `function` / `async`.
func jsFunctionEnd(tokens []jsToken, startIdx int) (endIdx int, hasBody bool) {
	i := startIdx
	if i < len(tokens) && startsTokens(tokens[i:], "async") {
		i++
	}
	if i < len(tokens) && startsTokens(tokens[i:], "function") {
		i++
		if i < len(tokens) && startsTokens(tokens[i:], "*") {
			i++
		}
		if i < len(tokens) && !tokens[i].literal && !tokens[i].skipped && jsName.MatchString(tokens[i].value) {
			i++
		}
		i = jsSkipGenerics(tokens, i)
		if i >= len(tokens) || !startsTokens(tokens[i:], "(") {
			return -1, false
		}
		closeParen := jsMatchDelim(tokens, i)
		if closeParen < 0 {
			return -1, false
		}
		bodyStart := jsFindBodyBrace(tokens, closeParen+1)
		if bodyStart < 0 {
			return -1, false
		}
		closeBrace := jsMatchDelim(tokens, bodyStart)
		if closeBrace < 0 {
			return -1, false
		}
		return closeBrace, true
	}

	// Arrow function: `[<T>](...) [: Ret] => ...` or `param => ...`
	i = jsSkipGenerics(tokens, i)
	if i < len(tokens) && startsTokens(tokens[i:], "(") {
		closeParen := jsMatchDelim(tokens, i)
		if closeParen < 0 {
			return -1, false
		}
		i = closeParen + 1
		if i < len(tokens) && startsTokens(tokens[i:], ":") {
			rest := jsSkipTypeAnnotation(tokens[i:])
			if rest == nil {
				return -1, false
			}
			i = len(tokens) - len(rest)
		}
	} else if i < len(tokens) && !tokens[i].literal && !tokens[i].skipped && jsName.MatchString(tokens[i].value) {
		i++
	} else {
		return -1, false
	}
	if !startsTokens(tokens[i:], "=", ">") {
		return -1, false
	}
	i += 2
	if i >= len(tokens) {
		return -1, false
	}
	if startsTokens(tokens[i:], "{") {
		closeBrace := jsMatchDelim(tokens, i)
		if closeBrace < 0 {
			return -1, false
		}
		return closeBrace, true
	}
	return jsExprEnd(tokens, i), true
}

func jsFindBodyBrace(tokens []jsToken, start int) int {
	i := start
	if i < len(tokens) && startsTokens(tokens[i:], ":") {
		if rest := jsSkipTypeAnnotation(tokens[i:]); rest != nil {
			i = len(tokens) - len(rest)
		}
	}
	// Fallback bounded scan for complex TS return types ending in `{`.
	angles, parens, brackets := 0, 0, 0
	for limit := min(len(tokens), i+64); i < limit; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "<":
			angles++
		case ">":
			if angles > 0 && !(i > 0 && !tokens[i-1].literal && tokens[i-1].value == "=") {
				angles--
			}
		case "(":
			parens++
		case ")":
			if parens > 0 {
				parens--
			}
		case "[":
			brackets++
		case "]":
			if brackets > 0 {
				brackets--
			}
		case "{":
			if angles == 0 && parens == 0 && brackets == 0 {
				return i
			}
		case ";":
			if angles == 0 && parens == 0 && brackets == 0 {
				return -1
			}
		}
	}
	return -1
}

// jsExprEnd scans a single top-level expression (such as a concise arrow body
// or wrapper call) until `;` or a top-level statement break.
func jsExprEnd(tokens []jsToken, start int) int {
	parens, brackets, braces := 0, 0, 0
	last := start
	for i := start; i < len(tokens); i++ {
		t := tokens[i]
		if !t.literal && !t.skipped {
			switch t.value {
			case "(":
				parens++
			case ")":
				if parens == 0 {
					return last
				}
				parens--
			case "[":
				brackets++
			case "]":
				if brackets == 0 {
					return last
				}
				brackets--
			case "{":
				braces++
			case "}":
				if braces == 0 {
					return last
				}
				braces--
			case ";":
				if parens == 0 && brackets == 0 && braces == 0 {
					return last
				}
			}
		}
		if parens == 0 && brackets == 0 && braces == 0 && i > start && t.line > tokens[last].line {
			if !t.literal && !t.skipped {
				switch t.value {
				case "export", "import", "function", "async", "const", "let", "var", "class", "return", "if", "for", "while", "switch", "try":
					return last
				}
			}
		}
		last = i
	}
	return last
}

// jsIndexFileFunctions indexes module-scope function declarations and
// const/let/var function/arrow bindings in a JS/TS file.
func jsIndexFileFunctions(file string, tokens []jsToken) map[string]HandlerSpan {
	funcs := map[string]HandlerSpan{}
	dup := map[string]bool{}
	record := func(name string, startLine, endLine int) {
		if dup[name] {
			return
		}
		if _, seen := funcs[name]; seen {
			delete(funcs, name)
			dup[name] = true
			return
		}
		funcs[name] = HandlerSpan{File: file, Name: name, Start: startLine, End: endLine}
	}

	braceDepth := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			braceDepth++
			continue
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}
		if braceDepth != 0 {
			continue
		}
		startLine := t.line
		j := i
		if startsTokens(tokens[j:], "export") {
			j++
			if j < len(tokens) && startsTokens(tokens[j:], "default") {
				j++
			}
		}
		if j >= len(tokens) {
			break
		}
		// [export] [async] function name(...) { ... }
		fnIdx := j
		if startsTokens(tokens[fnIdx:], "async") {
			fnIdx++
		}
		if fnIdx+2 < len(tokens) && startsTokens(tokens[fnIdx:], "function") &&
			!tokens[fnIdx+1].literal && !tokens[fnIdx+1].skipped && jsName.MatchString(tokens[fnIdx+1].value) {
			name := tokens[fnIdx+1].value
			if endIdx, ok := jsFunctionEnd(tokens, j); ok {
				record(name, startLine, tokens[endIdx].line)
				i = endIdx
				continue
			}
		}
		// [export] (const|let|var) name [: Type] = <fn or arrow>
		if j+2 < len(tokens) && (startsTokens(tokens[j:], "const") || startsTokens(tokens[j:], "let") || startsTokens(tokens[j:], "var")) &&
			!tokens[j+1].literal && !tokens[j+1].skipped && jsName.MatchString(tokens[j+1].value) {
			name := tokens[j+1].value
			k := j + 2
			if k < len(tokens) && startsTokens(tokens[k:], ":") {
				rest := jsSkipTypeAnnotation(tokens[k:])
				if rest == nil {
					continue
				}
				k = len(tokens) - len(rest)
			}
			if k+1 < len(tokens) && startsTokens(tokens[k:], "=") && !startsTokens(tokens[k:], "=", "=") {
				if endIdx, ok := jsFunctionEnd(tokens, k+1); ok {
					record(name, startLine, tokens[endIdx].line)
					i = endIdx
					continue
				}
			}
		}
	}
	return funcs
}

func indexJSSpans(file, src string, locations map[int]string, out map[string]HandlerSpan) {
	tokens, _ := jsTokens(src)
	if len(tokens) == 0 {
		return
	}
	funcs := jsIndexFileFunctions(file, tokens)
	candidates := map[string]HandlerSpan{}
	ambiguous := map[string]bool{}
	record := func(loc string, span HandlerSpan) {
		if loc == "" || span.File == "" || ambiguous[loc] {
			return
		}
		if prev, seen := candidates[loc]; seen && prev != span {
			delete(candidates, loc)
			ambiguous[loc] = true
			return
		}
		candidates[loc] = span
	}

	braceDepth := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			braceDepth++
			continue
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}

		// Pattern 1: Next.js App Router top-level exports
		if braceDepth == 0 && t.value == "export" {
			if nextIdx := indexNextJSExportSpan(file, tokens, i, locations, funcs, record); nextIdx > i {
				i = nextIdx
				continue
			}
		}

		// Pattern 2: Express / Fastify / Hono `.verb(path, ..., handler)` calls
		loc := locations[t.line]
		if loc == "" || i == 0 || !startsTokens(tokens[i-1:], ".") {
			continue
		}
		if !isJSRouteVerb(t.value) {
			continue
		}
		openIdx := jsSkipGenerics(tokens, i+1)
		if openIdx >= len(tokens) || !startsTokens(tokens[openIdx:], "(") {
			continue
		}
		closeIdx := jsMatchDelim(tokens, openIdx)
		if closeIdx < 0 {
			continue
		}
		parts := jsCallParts(tokens[openIdx+1 : closeIdx])
		if len(parts) < 2 {
			continue
		}
		handlerArg := parts[len(parts)-1]
		if len(handlerArg) == 1 && !handlerArg[0].literal && !handlerArg[0].skipped && jsName.MatchString(handlerArg[0].value) {
			if fnSpan, ok := funcs[handlerArg[0].value]; ok {
				record(loc, fnSpan)
				continue
			}
		}
		if jsHasInlineHandler(handlerArg) {
			name := jsInlineHandlerName(handlerArg)
			record(loc, HandlerSpan{
				File:  file,
				Name:  name,
				Start: t.line,
				End:   tokens[closeIdx].line,
			})
		}
	}

	for loc, span := range candidates {
		out[loc] = span
	}
}

func indexNextJSExportSpan(
	file string,
	tokens []jsToken,
	exportIdx int,
	locations map[int]string,
	funcs map[string]HandlerSpan,
	record func(string, HandlerSpan),
) int {
	exportLine := tokens[exportIdx].line
	rest := tokens[exportIdx+1:]
	if len(rest) == 0 {
		return exportIdx
	}

	// 1. export [async] function METHOD(...) { ... }
	j := 0
	if startsTokens(rest[j:], "async") {
		j++
	}
	if j+2 < len(rest) && startsTokens(rest[j:], "function") &&
		!rest[j+1].literal && !rest[j+1].skipped && isNextJSHTTPMethod(rest[j+1].value) &&
		startsTokens(rest[j+2:], "(") {
		method := rest[j+1].value
		loc := locations[rest[j+1].line]
		if loc == "" {
			loc = locations[exportLine]
		}
		if endIdx, ok := jsFunctionEnd(tokens, exportIdx+1); ok {
			if loc != "" {
				record(loc, HandlerSpan{File: file, Name: method, Start: exportLine, End: tokens[endIdx].line})
			}
			return endIdx
		}
		return exportIdx
	}

	// 2. export (const|let) METHOD [: Type] = ...
	if len(rest) >= 3 && (startsTokens(rest, "const") || startsTokens(rest, "let")) &&
		!rest[1].literal && !rest[1].skipped && isNextJSHTTPMethod(rest[1].value) {
		method := rest[1].value
		loc := locations[rest[1].line]
		if loc == "" {
			loc = locations[exportLine]
		}
		after := rest[2:]
		if startsTokens(after, ":") {
			after = jsSkipTypeAnnotation(after)
		}
		if !startsTokens(after, "=") || startsTokens(after, "=", "=") {
			return exportIdx
		}
		rhsIdx := len(tokens) - len(after) + 1
		if rhsIdx >= len(tokens) {
			return exportIdx
		}
		if endIdx, ok := jsFunctionEnd(tokens, rhsIdx); ok {
			if loc != "" {
				record(loc, HandlerSpan{File: file, Name: method, Start: exportLine, End: tokens[endIdx].line})
			}
			return endIdx
		}
		rhsEnd := jsExprEnd(tokens, rhsIdx)
		if loc != "" {
			// Single identifier referencing a same-file handler function.
			if rhsEnd == rhsIdx && !tokens[rhsIdx].literal && !tokens[rhsIdx].skipped && jsName.MatchString(tokens[rhsIdx].value) {
				if fnSpan, ok := funcs[tokens[rhsIdx].value]; ok {
					record(loc, fnSpan)
					return rhsEnd
				}
			}
			record(loc, HandlerSpan{File: file, Name: method, Start: exportLine, End: tokens[rhsEnd].line})
		}
		return rhsEnd
	}

	// 3. export { METHOD } / export { handler as METHOD }
	if startsTokens(rest, "{") {
		closeIdx := jsMatchDelim(tokens, exportIdx+1)
		if closeIdx < 0 {
			return exportIdx
		}
		for _, part := range jsCallParts(tokens[exportIdx+2 : closeIdx]) {
			if len(part) >= 2 && startsTokens(part, "type") {
				continue
			}
			switch {
			case len(part) == 1 && !part[0].literal && !part[0].skipped && isNextJSHTTPMethod(part[0].value):
				if loc := locations[part[0].line]; loc != "" {
					if fnSpan, ok := funcs[part[0].value]; ok {
						record(loc, fnSpan)
					}
				}
			case len(part) == 3 && !part[0].literal && !part[0].skipped &&
				startsTokens(part[1:], "as") && !part[2].literal && !part[2].skipped && isNextJSHTTPMethod(part[2].value):
				if loc := locations[part[2].line]; loc != "" {
					if fnSpan, ok := funcs[part[0].value]; ok {
						record(loc, fnSpan)
					}
				}
			}
		}
		return closeIdx
	}

	return exportIdx
}

func jsHasInlineHandler(arg []jsToken) bool {
	for i := 0; i < len(arg); i++ {
		if arg[i].literal || arg[i].skipped {
			continue
		}
		if arg[i].value == "function" || arg[i].value == "{" || startsTokens(arg[i:], "=", ">") {
			return true
		}
	}
	return false
}

func jsInlineHandlerName(arg []jsToken) string {
	i := 0
	if startsTokens(arg, "async") {
		i++
	}
	if i+2 < len(arg) && startsTokens(arg[i:], "function") &&
		!arg[i+1].literal && !arg[i+1].skipped && jsName.MatchString(arg[i+1].value) &&
		startsTokens(arg[i+2:], "(") {
		return arg[i+1].value
	}
	return "inline"
}

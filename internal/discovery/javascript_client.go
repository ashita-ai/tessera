package discovery

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// Index only data flow across one import within a discovered service.
// Module resolution runs after the walk, independent of file ordering. Never
// follow an import on disk or retain call arguments, query keys or source text.
type jsClientIndex struct {
	modules     map[string]string
	aliases     map[string]map[string]string
	methods     map[jsClientMethod]jsClientTarget
	invocations map[string][]string
	uses        []jsClientUse
	reads       map[string][]ResponseRead
	urlLines    map[string]int
	bodies      map[string]*RequestLiteral
}

type jsClientMethod struct{ file, name, member string }

// Only a transparent JSON binding can support a possible field read.
// For other transports, keep just the source location of the invocation.
type jsClientTarget struct {
	call string
	json bool
}
type jsClientUse struct {
	method jsClientMethod
	file   string
	line   int
	reads  []ResponseRead
}

func (c *jsClientIndex) module(file string) {
	if c.modules == nil {
		c.modules = make(map[string]string)
	}
	// A file and directory index or two extensions can compete. Skip
	// ambiguous implicit imports rather than choosing by traversal order.
	add := func(name string) {
		if _, exists := c.modules[name]; exists {
			c.modules[name] = ""
		} else {
			c.modules[name] = file
		}
	}
	name := jsStripExt(file)
	add(file)
	add(name)
	if path.Base(name) == "index" {
		add(path.Dir(name))
	}
}

// Only a single wildcard mapping relative to the closest literal tsconfig.
// Config inheritance, multiple fallback paths and package lookup are unknown.
func (c *jsClientIndex) config(file string, raw []byte) {
	var cfg struct {
		Extends         any
		CompilerOptions struct {
			BaseURL string
			Paths   map[string][]string
		}
	}
	if c.aliases == nil {
		c.aliases = map[string]map[string]string{}
	}
	dir := path.Dir(file)
	_, conflict := c.aliases[dir]
	c.aliases[dir] = nil
	if conflict {
		return
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.Extends != nil || path.IsAbs(cfg.CompilerOptions.BaseURL) {
		return
	}
	for name, paths := range cfg.CompilerOptions.Paths {
		if len(paths) != 1 || !strings.HasSuffix(name, "/*") || strings.Count(name, "*") != 1 ||
			!strings.HasSuffix(paths[0], "/*") || strings.Count(paths[0], "*") != 1 || path.IsAbs(paths[0]) {
			continue
		}
		if c.aliases[dir] == nil {
			c.aliases[dir] = map[string]string{}
		}
		c.aliases[dir][strings.TrimSuffix(name, "*")] = path.Join(dir, cfg.CompilerOptions.BaseURL, strings.TrimSuffix(paths[0], "*"))
	}
}

func (c *jsClientIndex) imported(file, spec string) string {
	if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
		return c.modules[path.Join(path.Dir(file), spec)]
	}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		if aliases, ok := c.aliases[dir]; ok {
			target := ""
			for prefix, base := range aliases {
				if rest, match := strings.CutPrefix(spec, prefix); match {
					if target != "" || strings.Contains(rest, "..") {
						return ""
					}
					target = path.Join(base, rest)
				}
			}
			return c.modules[target]
		}
		if dir == "." || dir == "/" {
			return ""
		}
	}
}

// A direct read and a read through a named export both belong to the
// underlying HTTP call. Keep a single bounded list for each location.
func (c *jsClientIndex) record(call string, read ResponseRead) {
	if call == "" || len(c.reads[call]) >= 64 {
		return
	}
	if c.reads == nil {
		c.reads = map[string][]ResponseRead{}
	}
	reads := c.reads[call]
	if len(reads) == 0 || reads[len(reads)-1] != read {
		c.reads[call] = append(reads, read)
	}
}

func (c *jsClientIndex) resolve() {
	for _, use := range c.uses {
		key := use.method
		key.file = c.imported(use.file, key.file)
		target := c.methods[key]
		if target.call == "" {
			continue
		}
		if target.json && len(use.reads) > 0 {
			for _, read := range use.reads {
				c.record(target.call, read)
			}
			continue
		}
		if c.invocations == nil {
			c.invocations = map[string][]string{}
		}
		calls := c.invocations[target.call]
		if len(calls) >= 64 {
			continue
		}
		loc := fmt.Sprintf("%s:%d", use.file, use.line)
		if len(calls) == 0 || calls[len(calls)-1] != loc {
			c.invocations[target.call] = append(calls, loc)
		}
	}
	c.modules, c.aliases, c.methods, c.uses = nil, nil, nil, nil
}

// A transport wrapper can be a valid HTTP call while returning a transformed
// object. Only trust a final return of the original response's JSON body.
func jsJSONFetch(body []jsToken) int {
	if len(body) > 0 && startsTokens(body[len(body)-1:], ";") {
		body = body[:len(body)-1]
	}
	if len(body) < 14 {
		return -1
	}
	tail := body[len(body)-6:]
	response := tail[1].value
	if !jsName.MatchString(response) || !startsTokens(tail, "return", response, ".", "json", "(", ")") || tail[0].line != tail[1].line {
		return -1
	}
	fetch, depth := -1, 0
	for i, t := range body[:len(body)-6] {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			depth++
		case "}":
			depth--
		case "fetch":
			if fetch >= 0 || depth != 0 || i < 4 || !startsTokens(body[i-4:], "const", response, "=", "await", "fetch") {
				return -1
			}
			_, _, end, ok := jsArgumentsRange(body, i+1)
			if !ok || !jsClientStatementEnd(body, end) {
				return -1
			}
			fetch = i
		case "return":
			// A No Content response has no JSON body.
			if i < 11 || !startsTokens(body[i-11:], "if", "(", response, ".", "status", "=", "=", "=", "204", ")", "{") {
				return -1
			}
			if !startsTokens(body[i:], "return", "undefined", ";", "}") &&
				!(startsTokens(body[i:], "return", "undefined", "as") && i+4 < len(body) && jsName.MatchString(body[i+3].value) && startsTokens(body[i+4:], ";", "}")) {
				return -1
			}
		case response:
			if fetch >= 0 && !startsTokens(body[i+1:], ".", "ok") && !startsTokens(body[i+1:], ".", "status") && !startsTokens(body[i+1:], ".", "text", "(", ")") {
				return -1
			}
		}
	}
	return fetch
}

// A line break before a chained call, operator or subscript does not
// terminate an expression. Only accept unambiguous statement boundaries.
func jsClientStatementEnd(tokens []jsToken, end int) bool {
	if end == len(tokens) || startsTokens(tokens[end:], ";") || startsTokens(tokens[end:], "}") {
		return true
	}
	return tokens[end].line > tokens[end-1].line && !tokens[end].literal && jsName.MatchString(tokens[end].value)
}

// Only accept an arrow whose entire expression is a previously resolved
// HTTP call. A .then(), selector or second call cannot be a transparent alias.
func jsExportCall(tokens []jsToken, start, end int, calls map[int]jsClientTarget, statement bool) jsClientTarget {
	if start >= end {
		return jsClientTarget{}
	}
	if startsTokens(tokens[start:end], "async") {
		start++
	}
	if !startsTokens(tokens[start:end], "(") {
		return jsClientTarget{}
	}
	close := jsMatchDelim(tokens[:end], start)
	if close < 0 || !startsTokens(tokens[close+1:end], "=", ">") {
		return jsClientTarget{}
	}
	i := close + 3
	if startsTokens(tokens[i:end], "await") {
		i++
	}
	if i >= end {
		return jsClientTarget{}
	}
	target := calls[i]
	if target.call == "" {
		return jsClientTarget{}
	}
	args := i + 1
	if startsTokens(tokens[args:end], ".") {
		args += 2
	}
	_, _, after, ok := jsArgumentsRange(tokens[:end], args)
	if !ok || (!statement && after != end) || (statement && !jsClientStatementEnd(tokens, after)) {
		return jsClientTarget{}
	}
	return target
}

func (c *jsClientIndex) exports(file string, tokens []jsToken, calls map[int]jsClientTarget, fetches map[int]string) {
	add := func(key jsClientMethod, call jsClientTarget) {
		if c.methods == nil {
			c.methods = map[jsClientMethod]jsClientTarget{}
		}
		if _, dup := c.methods[key]; dup {
			call = jsClientTarget{}
		}
		c.methods[key] = call
	}
	mutated := jsClientMutations(tokens)
	var pairs []int
	var aliases map[string]jsClientTarget
	for i, t := range tokens {
		if t.value != "export" || t.literal || t.skipped || i+4 >= len(tokens) {
			continue
		}
		if startsTokens(tokens[i:], "export", "async", "function") {
			name := tokens[i+3].value
			if !jsName.MatchString(name) || mutated[name] {
				continue
			}
			_, _, after, ok := jsArgumentsRange(tokens, i+4)
			if !ok {
				continue
			}
			open := jsFindBodyBrace(tokens, after)
			end := jsMatchDelim(tokens[:min(len(tokens), after+512)], open)
			if end >= 0 {
				if fetch := jsJSONFetch(tokens[open+1 : end]); fetch >= 0 {
					add(jsClientMethod{file, name, ""}, jsClientTarget{call: fetches[open+1+fetch], json: true})
				}
			}
			continue
		}
		name, start := "default", i+2
		if startsTokens(tokens[i:], "export", "const") {
			name, start = tokens[i+2].value, i+4
			if !startsTokens(tokens[i+3:], "=") || !jsName.MatchString(name) || mutated[name] {
				continue
			}
		} else if !startsTokens(tokens[i:], "export", "default") {
			continue
		}
		if !startsTokens(tokens[start:], "{") {
			add(jsClientMethod{file, name, ""}, jsExportCall(tokens, start, min(start+512, len(tokens)), calls, true))
			continue
		}
		if pairs == nil {
			pairs = jsMatchDelims(tokens)
			aliases = jsClientAliases(tokens, pairs, calls)
		}
		end := pairs[start]
		if end < 0 || !jsClientStatementEnd(tokens, end+1) {
			continue
		}
		fields := jsCallPartRanges(tokens, start+1, end)
		safe := true
		for _, span := range fields {
			field := tokens[span[0]:span[1]]
			if len(field) == 0 || !jsPlainProperty(field[0]) || len(field) > 1 && !startsTokens(field[1:], ":") {
				safe = false
				break
			}
		}
		if !safe {
			continue
		}
		for _, span := range fields {
			member := tokens[span[0]].value
			var call jsClientTarget
			if span[1]-span[0] == 1 {
				call = aliases[member]
			} else if startsTokens(tokens[span[0]:span[1]], member, ":") {
				call = jsExportCall(tokens, span[0]+2, span[1], calls, false)
			}
			add(jsClientMethod{file, name, member}, call)
		}
	}
}

// Shorthand properties can refer only to an unambiguous module-level
// constant. Skip nested declarations and every re-export or spread.
func jsClientAliases(tokens []jsToken, pairs []int, calls map[int]jsClientTarget) map[string]jsClientTarget {
	aliases := map[string]jsClientTarget{}
	for i := 0; i+3 < len(tokens); i++ {
		if pairs[i] > i {
			i = pairs[i]
			continue
		}
		if !startsTokens(tokens[i:], "const") || !jsPlainProperty(tokens[i+1]) || !startsTokens(tokens[i+2:], "=") {
			continue
		}
		name := tokens[i+1].value
		if _, duplicate := aliases[name]; duplicate {
			aliases[name] = jsClientTarget{}
			continue
		}
		aliases[name] = jsExportCall(tokens, i+3, min(i+515, len(tokens)), calls, true)
	}
	return aliases
}

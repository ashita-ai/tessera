package discovery

import (
	"encoding/json"
	"path"
	"strings"
)

// Index only data flow through named exports within one discovered service.
// Module resolution runs after the walk, independent of file ordering. Never
// follow an import on disk or retain call arguments, query keys or source text.
type jsClientIndex struct {
	modules map[string]string
	aliases map[string]map[string]string
	methods map[jsClientMethod]string
	uses    []jsClientUse
	reads   map[string][]ResponseRead
}

type jsClientMethod struct{ file, name, member string }
type jsClientUse struct {
	method jsClientMethod
	file   string
	read   ResponseRead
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
	c.aliases[dir] = nil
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
		call := c.methods[key]
		c.record(call, use.read)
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
// JSON call. A .then(), selector or second call cannot be a transparent alias.
func jsExportCall(tokens []jsToken, start, end int, calls map[int]string, statement bool) string {
	if start >= end {
		return ""
	}
	if startsTokens(tokens[start:end], "async") {
		start++
	}
	if !startsTokens(tokens[start:end], "(") {
		return ""
	}
	close := jsMatchDelim(tokens[:end], start)
	if close < 0 || !startsTokens(tokens[close+1:end], "=", ">") {
		return ""
	}
	i := close + 3
	if startsTokens(tokens[i:end], "await") {
		i++
	}
	if calls[i] == "" {
		return ""
	}
	_, _, after, ok := jsArgumentsRange(tokens[:end], i+1)
	if !ok || (!statement && after != end) || (statement && !jsClientStatementEnd(tokens, after)) {
		return ""
	}
	return calls[i]
}

func (c *jsClientIndex) exports(file string, tokens []jsToken, calls, fetches map[int]string) {
	add := func(key jsClientMethod, call string) {
		if c.methods == nil {
			c.methods = map[jsClientMethod]string{}
		}
		if _, dup := c.methods[key]; dup {
			call = ""
		}
		c.methods[key] = call
	}
	mutated := jsClientMutations(tokens)
	var pairs []int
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
					add(jsClientMethod{file, name, ""}, fetches[open+1+fetch])
				}
			}
			continue
		}
		name := tokens[i+2].value
		if !startsTokens(tokens[i:], "export", "const") || !startsTokens(tokens[i+3:], "=") || !jsName.MatchString(name) || mutated[name] {
			continue
		}
		start := i + 4
		if !startsTokens(tokens[start:], "{") {
			add(jsClientMethod{file, name, ""}, jsExportCall(tokens, start, min(start+512, len(tokens)), calls, true))
			continue
		}
		if pairs == nil {
			pairs = jsMatchDelims(tokens)
		}
		end := pairs[start]
		if end < 0 || !jsClientStatementEnd(tokens, end+1) {
			continue
		}
		fields := jsCallPartRanges(tokens, start+1, end)
		safe := true
		for _, span := range fields {
			field := tokens[span[0]:span[1]]
			if len(field) == 0 || !jsName.MatchString(field[0].value) || field[0].literal || field[0].skipped {
				safe = false
				break
			}
		}
		if !safe {
			continue
		}
		for _, span := range fields {
			member := tokens[span[0]].value
			call := ""
			if startsTokens(tokens[span[0]:span[1]], member, ":") {
				call = jsExportCall(tokens, span[0]+2, span[1], calls, false)
			}
			add(jsClientMethod{file, name, member}, call)
		}
	}
}

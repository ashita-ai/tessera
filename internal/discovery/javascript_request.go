package discovery

import (
	"regexp"
	"strings"
)

// RequestLiteral records syntax, not a serialized payload. Only a plan for
// one named key can query the index. Keep other names and all values out
// of output, including when an enclosing result is marshaled.
type RequestLiteral struct {
	source string
	line   int
	keys   map[string]int
}

type RequestKey struct {
	Source     string `json:"source"`
	ObjectLine int    `json:"object_line"`
	Listed     bool   `json:"listed"`
	KeyLine    int    `json:"key_line,omitempty"`
}

func (body *RequestLiteral) Lookup(key string) *RequestKey {
	if body == nil {
		return nil
	}
	line, ok := body.keys[key]
	return &RequestKey{Source: body.source, ObjectLine: body.line, Listed: ok, KeyLine: line}
}

// MatchesLine lets an impact query follow an object or a specific key
// without exposing the other keys at the same call site.
func (body *RequestLiteral) MatchesLine(line int) bool {
	if body == nil || line <= 0 || line < body.line {
		return false
	}
	if body.line == line {
		return true
	}
	for _, l := range body.keys {
		if l == line {
			return true
		}
	}
	return false
}

// A local JSON binding, assignment or alias invalidates the assumption
// that this file uses the built-in serializer.
func jsGlobalJSON(tokens []jsToken) bool {
	for i, t := range tokens {
		if t.literal || t.skipped || t.value != "JSON" {
			continue
		}
		if !startsTokens(tokens[i+1:], ".", "stringify", "(") && !startsTokens(tokens[i+1:], ".", "parse", "(") {
			return false
		}
	}
	return true
}

var jsRequestKey = regexp.MustCompile(`^[a-zA-Z_$][a-zA-Z_$0-9-]{0,127}$`)

// Inspect only a complete inline object. Spreads, computed keys, getters,
// duplicate names, custom serializers and conditional objects are unknown.
func jsLiteralFields(obj []jsToken) ([][]jsToken, bool) {
	if len(obj) < 2 || !startsTokens(obj, "{") || jsMatchDelim(obj, 0) != len(obj)-1 {
		return nil, false
	}
	fields := jsCallParts(obj[1 : len(obj)-1])
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if len(field) == 0 || field[0].skipped || field[0].escaped ||
			!jsRequestKey.MatchString(field[0].value) || field[0].value == "__proto__" || field[0].value == "toJSON" || seen[field[0].value] {
			return nil, false
		}
		if !(len(field) == 1 && !field[0].literal) && !(len(field) >= 3 && startsTokens(field[1:], ":")) {
			return nil, false
		}
		seen[field[0].value] = true
	}
	return fields, true
}

// The caller may pass options to a wrapper that overrides the body.
// Keep this distinct from passing the options directly to fetch. Only
// inspect an options argument immediately after the matched URL.
func (s *jsScope) requestOptions(parts [][]jsToken, method, url string) []jsToken {
	for i, part := range parts {
		if i+1 == len(parts) {
			break
		}
		if urls := s.argumentURLs(part); len(urls) == 1 && urls[0] == url {
			opts := parts[i+1]
			if jsInitMethod(opts, nil) == method {
				return opts
			}
			break
		}
	}
	return nil
}

func (c *jsClientIndex) jsRequest(call, source string, obj []jsToken) {
	if source != "axios_data" {
		fields, ok := jsLiteralFields(obj)
		if !ok {
			return
		}
		obj = nil
		for _, opt := range fields {
			if opt[0].value != "body" {
				continue
			}
			if len(opt) < 6 || !startsTokens(opt[2:], "JSON", ".", "stringify", "(") {
				return
			}
			args, rest := jsArguments(opt[5:])
			if len(rest) > 0 {
				return
			}
			values := jsCallParts(args)
			if len(values) != 1 {
				return
			}
			obj = values[0]
		}
	}
	fields, ok := jsLiteralFields(obj)
	if !ok {
		return
	}
	body := &RequestLiteral{source: source, line: obj[0].line, keys: make(map[string]int, len(fields))}
	for _, field := range fields {
		// An identifier can be a substring of the entire source file.
		body.keys[strings.Clone(field[0].value)] = field[0].line
	}
	if c.bodies == nil {
		c.bodies = map[string]*RequestLiteral{}
	}
	c.bodies[call] = body
}

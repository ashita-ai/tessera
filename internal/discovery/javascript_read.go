package discovery

import (
	"fmt"
	"strings"
)

// ResponseRead records a syntactic property access on a response body. It is
// separate from declared projections. Execution, response status and how a
// caller handles missing data are all unknown.
type ResponseRead struct {
	Method       string `json:"method,omitempty"`
	Optional     bool   `json:"optional_method,omitempty"`
	Fallback     string `json:"fallback,omitempty"`
	Destructured bool   `json:"destructured,omitempty"`
	ClientCall   string `json:"client_call,omitempty"`
	Field        string `json:"field"`
	Body         string `json:"body"`
	Location     string `json:"location"`
}

// Only use the global fetch spelling in files with no conflicting binding.
// An import, parameter, method declaration, assignment or reference as a value
// is enough to skip reads in this file. Existing HTTP call detection remains
// independent.
func directFetchOnly(tokens []jsToken) bool {
	for i, t := range tokens {
		if t.literal || t.skipped || t.value != "fetch" {
			continue
		}
		if i+1 >= len(tokens) || tokens[i+1].literal || tokens[i+1].skipped || tokens[i+1].value != "(" {
			return false
		}
		if i > 0 && !tokens[i-1].literal && !tokens[i-1].skipped {
			switch tokens[i-1].value {
			case "function", "async", "get", "set", "static", "public", "private", "protected", "override", "abstract":
				return false
			}
		}
		// Reject class/object method declarations like `fetch(url) { ... }` or
		// `fetch(url): Promise<Response> { ... }`.
		if _, rest := jsArguments(tokens[i+1:]); len(rest) > 0 && !rest[0].literal && !rest[0].skipped {
			if rest[0].value == "{" {
				return false
			}
			if rest[0].value == ":" {
				if afterType := jsSkipTypeAnnotation(rest); len(afterType) > 0 && startsTokens(afterType, "{") {
					return false
				}
			}
		}
	}
	return true
}

// Match direct const bindings from fetch() to r.json() to a property read,
// allowing an optional single early-exit status guard and simple TS annotations.
func (c *jsClientIndex) fetchReads(call, path string, tokens []jsToken, i int, args, rest []jsToken) {
	if i < 4 || len(args) == 0 || len(rest) == 0 || !startsTokens(tokens[i+1:], "(") {
		return
	}
	if !startsTokens(tokens[i-2:], "=", "await", "fetch") {
		return
	}
	response, ok := jsConstBindingBefore(tokens, i-2)
	if !ok {
		return
	}
	rest = jsNextStatement(rest, tokens[i+2+len(args)].line)
	if afterGuard, guarded := jsSkipStatusGuard(rest, response); guarded {
		rest = afterGuard
	}
	if pattern, rhs := jsObjectBinding(rest); pattern != nil {
		if startsTokens(rhs, "await", response, ".", "json", "(", ")") && jsClientStatementEnd(rhs, 6) {
			for _, read := range jsBoundReads(path, pattern, rhs[3].line, 0) {
				c.record(call, read)
			}
		}
		return
	}
	object, init, ok := jsConstBinding(rest)
	if !ok || object == response || !startsTokens(init, "await", response, ".", "json", "(", ")") {
		return
	}
	decode := init[3].line
	rest = jsNextStatement(init[6:], init[5].line)
	// Stay in a straight line. Stop at the first expression that can
	// transform the response, mutate it or change control flow.
	for range 16 {
		if pattern, rhs := jsObjectBinding(rest); pattern != nil {
			if startsTokens(rhs, object) && jsClientStatementEnd(rhs, 1) {
				for _, read := range jsBoundReads(path, pattern, decode, 0) {
					c.record(call, read)
				}
			}
			return
		}
		returning := startsTokens(rest, "return")
		var expr []jsToken
		if returning {
			if len(rest) < 2 || rest[0].line != rest[1].line {
				return
			}
			expr = rest[1:]
		} else {
			alias, rhs, ok := jsConstBinding(rest)
			if !ok || alias == object {
				return
			}
			expr = rhs
		}
		switch {
		case startsTokens(expr, object, "."):
			expr = expr[2:]
		case startsTokens(expr, object, "?", "."):
			expr = expr[3:]
		default:
			return
		}
		if len(expr) >= 4 && jsPlainProperty(expr[0]) && startsTokens(expr[1:], "?", "?") && !startsTokens(expr[3:], "=") {
			read := jsResponseRead(path, decode, expr[0])
			read.describeUse(expr[1:])
			c.record(call, read)
			return
		}
		if returning {
			if read := jsReadField(path, decode, expr); read != nil {
				c.record(call, *read)
			} else {
				for _, field := range jsCombinedFields(object, expr) {
					c.record(call, jsResponseRead(path, decode, field))
				}
			}
			return
		}
		if len(expr) < 2 || !jsPlainProperty(expr[0]) {
			return
		}
		rest = jsNextStatement(expr[1:], expr[0].line)
		if !startsTokens(expr[1:], ";") && !startsTokens(expr[1:], "}") && !startsTokens(rest, "const") && !startsTokens(rest, "return") {
			return
		}
		c.record(call, jsResponseRead(path, decode, expr[0]))
	}
}

// The first object and dot are consumed by fetchReads. Accept a whole
// expression made up only of direct reads from this same object. A call,
// update, nested path or assignment anywhere discards the entire chain.
func jsCombinedFields(object string, expr []jsToken) []jsToken {
	var fields []jsToken
	for len(fields) < 16 && len(expr) > 0 && jsPlainProperty(expr[0]) {
		fields = append(fields, expr[0])
		if len(fields) > 1 && jsClientStatementEnd(expr, 1) {
			return fields
		}
		if len(expr) < 5 || expr[1].literal || expr[1].skipped {
			break
		}
		switch expr[1].value {
		case "+", "-", "*", "/", "%":
		default:
			return nil
		}
		switch {
		case startsTokens(expr[2:], object, "."):
			expr = expr[4:]
		case startsTokens(expr[2:], object, "?", "."):
			expr = expr[5:]
		default:
			return nil
		}
	}
	return nil
}

func jsPlainProperty(t jsToken) bool {
	return !t.literal && !t.skipped && len(t.value) <= 128 && jsName.MatchString(t.value)
}

func jsResponseRead(path string, body int, field jsToken) ResponseRead {
	return ResponseRead{Field: strings.Clone(field.value), Body: fmt.Sprintf("%s:%d", path, body), Location: fmt.Sprintf("%s:%d", path, field.line)}
}

// Never treat assignment or update targets as reads. Accept only a complete
// property expression or a method called directly on the property.
func jsReadField(path string, body int, rest []jsToken) *ResponseRead {
	if len(rest) < 2 || rest[1].literal || rest[1].skipped {
		return nil
	}
	field := rest[0]
	if !jsPlainProperty(field) {
		return nil
	}
	switch rest[1].value {
	case ";", "}", ")", ",":
	case ".":
		if len(rest) < 4 || rest[2].literal || rest[2].skipped || !jsName.MatchString(rest[2].value) || !startsTokens(rest[1:], ".", rest[2].value, "(") {
			return nil
		}
	case "?":
		if len(rest) < 5 || !startsTokens(rest[1:], "?", ".") || rest[3].literal || rest[3].skipped || !jsName.MatchString(rest[3].value) || !startsTokens(rest[3:], rest[3].value, "(") {
			return nil
		}
	default:
		return nil
	}
	read := jsResponseRead(path, body, field)
	read.describeUse(rest[1:])
	return &read
}

func jsNextStatement(tokens []jsToken, line int) []jsToken {
	if len(tokens) == 0 {
		return nil
	}
	if startsTokens(tokens, ";") {
		return tokens[1:]
	}
	if tokens[0].line > line {
		return tokens
	}
	return nil
}

// Match `const <name> [: Type] =` ending at index eq.
func jsConstBindingBefore(tokens []jsToken, eq int) (string, bool) {
	if eq < 2 || !startsTokens(tokens[eq:], "=") {
		return "", false
	}
	if startsTokens(tokens[eq-2:], "const") && !tokens[eq-1].literal && !tokens[eq-1].skipped && jsName.MatchString(tokens[eq-1].value) {
		return tokens[eq-1].value, true
	}
	for start := eq - 3; start >= max(0, eq-64); start-- {
		t := tokens[start]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case ";", "}", "=":
			return "", false
		case "const":
			if start+3 >= eq || tokens[start+1].literal || tokens[start+1].skipped || !jsName.MatchString(tokens[start+1].value) {
				return "", false
			}
			if !startsTokens(tokens[start+2:], ":") {
				return "", false
			}
			if after := jsSkipTypeAnnotation(tokens[start+2 : eq]); after != nil && len(after) == 0 {
				return tokens[start+1].value, true
			}
			return "", false
		}
	}
	return "", false
}

// Match `const <name> [: Type] =` at the start of tokens and return the name and tokens after `=`.
func jsConstBinding(tokens []jsToken) (string, []jsToken, bool) {
	if len(tokens) < 3 || !startsTokens(tokens, "const") || tokens[1].literal || tokens[1].skipped || !jsName.MatchString(tokens[1].value) {
		return "", nil, false
	}
	name := tokens[1].value
	after := tokens[2:]
	if startsTokens(after, ":") {
		after = jsSkipTypeAnnotation(after)
	}
	if !startsTokens(after, "=") {
		return "", nil, false
	}
	return name, after[1:], true
}

// Skip a bounded TypeScript type annotation starting at ":".
// Returns the remaining tokens after the type, or nil if malformed.
func jsSkipTypeAnnotation(tokens []jsToken) []jsToken {
	if len(tokens) < 2 || !startsTokens(tokens, ":") {
		return nil
	}
	pos := 1
	limit := min(len(tokens), 64)
	angles, parens, brackets, braces := 0, 0, 0, 0
	expectTerm := true
	consumed := false
	for pos < limit {
		t := tokens[pos]
		if angles == 0 && parens == 0 && brackets == 0 && braces == 0 {
			if t.skipped {
				return nil
			}
			if !t.literal {
				switch t.value {
				case "=":
					if pos+1 < limit && startsTokens(tokens[pos:], "=", ">") && !expectTerm {
						pos += 2
						expectTerm = true
						continue
					}
					if consumed && !expectTerm {
						return tokens[pos:]
					}
					return nil
				case ";", ",", ")", "]":
					if consumed && !expectTerm {
						return tokens[pos:]
					}
					return nil
				case "{":
					if !expectTerm {
						return tokens[pos:]
					}
					braces++
					consumed = true
					expectTerm = false
					pos++
					continue
				case "|", "&":
					if !consumed || expectTerm {
						return nil
					}
					expectTerm = true
					pos++
					continue
				case "<":
					if !consumed || expectTerm {
						return nil
					}
					angles++
					pos++
					continue
				case "[":
					brackets++
					consumed = true
					expectTerm = false
					pos++
					continue
				case "(":
					if !expectTerm {
						return nil
					}
					parens++
					consumed = true
					expectTerm = false
					pos++
					continue
				case ".":
					if !consumed || expectTerm {
						return nil
					}
					expectTerm = true
					pos++
					continue
				case "readonly":
					if expectTerm {
						pos++
						continue
					}
					return tokens[pos:]
				default:
					if !expectTerm {
						if consumed {
							return tokens[pos:]
						}
						return nil
					}
					if !jsName.MatchString(t.value) {
						return nil
					}
					consumed = true
					expectTerm = false
					pos++
					continue
				}
			} else {
				if !expectTerm {
					return tokens[pos:]
				}
				consumed = true
				expectTerm = false
				pos++
				continue
			}
		}
		if !t.literal && !t.skipped {
			switch t.value {
			case "<":
				angles++
			case ">":
				if pos > 0 && startsTokens(tokens[pos-1:], "=", ">") {
					// Arrow type `=>` inside nested delimiter.
				} else if angles > 0 {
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
				braces++
			case "}":
				if braces > 0 {
					braces--
				}
			}
		}
		pos++
	}
	if consumed && !expectTerm && angles == 0 && parens == 0 && brackets == 0 && braces == 0 {
		return tokens[pos:]
	}
	return nil
}

// Skip a single early-exit status guard between fetch() and r.json(), such as
// `if (!r.ok) { throw ...; }` or `if (!r.ok) return ...;`.
func jsSkipStatusGuard(tokens []jsToken, response string) ([]jsToken, bool) {
	if !startsTokens(tokens, "if", "(") {
		return nil, false
	}
	cond, body := jsArguments(tokens[1:])
	if len(cond) == 0 || len(body) == 0 || !jsStatusGuardCond(cond, response) {
		return nil, false
	}
	var after []jsToken
	if startsTokens(body, "{") {
		closeIdx := jsFindGuardBlockEnd(body)
		if closeIdx < 0 || !jsSimpleExitStatement(body[1:closeIdx]) {
			return nil, false
		}
		after = body[closeIdx+1:]
		if startsTokens(after, ";") {
			after = after[1:]
		}
	} else {
		endIdx := jsSimpleExitLineEnd(body)
		if endIdx < 0 {
			return nil, false
		}
		after = body[endIdx:]
	}
	if startsTokens(after, "else") {
		return nil, false
	}
	return after, true
}

func jsStatusGuardCond(cond []jsToken, response string) bool {
	if len(cond) == 4 && startsTokens(cond, "!", response, ".", "ok") {
		return true
	}
	if len(cond) == 6 && startsTokens(cond, response, ".", "ok", "=", "=", "false") {
		return true
	}
	if len(cond) == 7 && startsTokens(cond, response, ".", "ok", "=", "=", "=", "false") {
		return true
	}
	if len(cond) >= 5 && len(cond) <= 7 && startsTokens(cond, response, ".", "status") {
		op := cond[3:]
		var rhs []jsToken
		switch {
		case startsTokens(op, "!", "=", "=") || startsTokens(op, "=", "=", "="):
			rhs = op[3:]
		case startsTokens(op, "!", "=") || startsTokens(op, "=", "=") || startsTokens(op, ">", "=") || startsTokens(op, "<", "="):
			rhs = op[2:]
		case startsTokens(op, ">") || startsTokens(op, "<"):
			rhs = op[1:]
		}
		if len(rhs) == 1 && !rhs[0].literal && !rhs[0].skipped && jsStatusDigits(rhs[0].value) {
			return true
		}
	}
	return false
}

func jsStatusDigits(s string) bool {
	if len(s) != 3 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func jsFindGuardBlockEnd(body []jsToken) int {
	limit := min(len(body), 64)
	for k := 1; k < limit; k++ {
		if body[k].literal || body[k].skipped {
			continue
		}
		switch body[k].value {
		case "{":
			return -1
		case "}":
			return k
		}
	}
	return -1
}

func jsSimpleExitStatement(inner []jsToken) bool {
	if len(inner) == 0 || (!startsTokens(inner, "throw") && !startsTokens(inner, "return")) {
		return false
	}
	if len(inner) > 1 && startsTokens(inner[len(inner)-1:], ";") {
		inner = inner[:len(inner)-1]
	}
	if startsTokens(inner, "throw") && len(inner) < 2 {
		return false
	}
	parens, brackets := 0, 0
	for _, t := range inner[1:] {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			parens--
			if parens < 0 {
				return false
			}
		case "[":
			brackets++
		case "]":
			brackets--
			if brackets < 0 {
				return false
			}
		case ";", "{", "}", "=", "if", "else", "for", "while", "switch", "try", "catch", "function", "class", "const", "let", "var":
			return false
		}
	}
	return parens == 0 && brackets == 0
}

func jsSimpleExitLineEnd(body []jsToken) int {
	isReturn := startsTokens(body, "return")
	if !isReturn && !startsTokens(body, "throw") {
		return -1
	}
	if isReturn {
		if len(body) > 1 && startsTokens(body[1:], ";") {
			return 2
		}
		if len(body) > 1 && body[1].line > body[0].line {
			return 1
		}
	}
	limit := min(len(body), 64)
	parens, brackets := 0, 0
	for k := 1; k < limit; k++ {
		t := body[k]
		if parens == 0 && brackets == 0 {
			if startsTokens(body[k:], ";") {
				if !isReturn && k < 2 {
					return -1
				}
				return k + 1
			}
			if k > 1 && t.line > body[k-1].line && startsTokens(body[k:], "const") {
				return k
			}
		}
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			parens--
			if parens < 0 {
				return -1
			}
		case "[":
			brackets++
		case "]":
			brackets--
			if brackets < 0 {
				return -1
			}
		case "{", "}", "=", "if", "else", "for", "while", "switch", "try", "catch", "function", "class", "const", "let", "var":
			return -1
		}
	}
	return -1
}

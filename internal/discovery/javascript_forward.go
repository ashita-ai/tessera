package discovery

import "strings"

// Keep a bounded summary of same-file helpers. A request-options factory
// must return one literal object. A query suffix must start with ? or be empty.
func jsFetchBinding(params, rest []jsToken) (jsBinding, bool) {
	rest = rest[:min(len(rest), 512)]
	open := jsFindBodyBrace(rest, 0)
	end := jsMatchDelim(rest, open)
	if end < 0 {
		return jsBinding{}, false
	}
	body := rest[open+1 : end]
	if len(body) > 0 && startsTokens(body[len(body)-1:], ";") {
		body = body[:len(body)-1]
	}
	if len(body) > 1 && startsTokens(body, "return", "{") && body[0].line == body[1].line {
		if verb := jsInitMethod(body[1:], nil); verb != "" {
			return jsBinding{initMethod: verb}, true
		}
	}
	for i, t := range body {
		if !t.literal && !t.skipped && t.value == "return" {
			expr := body[i+1:]
			if len(expr) == 5 && t.line == expr[0].line && startsTokens(expr[1:], "?") && expr[2].literal && strings.HasPrefix(expr[2].value, "?") && startsTokens(expr[3:], ":") && expr[4].literal && expr[4].value == "" {
				return jsBinding{querySuffix: true}, true
			}
			break
		}
	}
	args := jsCallParts(params)
	if jsFetchForwarder(args, body) {
		return jsBinding{fetchArgs: len(args), returnsJSON: jsJSONFetch(body) >= 0}, true
	}
	if len(args) == 3 && jsFetchForwarder(args[:2], body) {
		if normal, ok := jsDefaultResponse(args[2], body); ok {
			return jsBinding{fetchArgs: 3, returnsJSON: jsJSONFetch(normal) >= 0}, true
		}
	}
	return jsBinding{}, false
}

// Some clients offer a different decoder as a third parameter. Accept a
// selector used only in a guarded return after fetch. When omitted, the
// parameter is undefined, so the default decoder skips this branch.
func jsDefaultResponse(arg, body []jsToken) ([]jsToken, bool) {
	if len(arg) == 0 || arg[0].literal || !jsName.MatchString(arg[0].value) {
		return nil, false
	}
	for _, t := range arg {
		if t.value == "=" {
			return nil, false
		}
	}
	name := arg[0].value
	start, end, fetched := -1, -1, -1
	for i, t := range body {
		if t.literal || t.skipped {
			continue
		}
		if t.value == "fetch" {
			_, _, fetched, _ = jsArgumentsRange(body, i+1)
		}
		if t.value != name {
			continue
		}
		if fetched <= 0 || i < fetched+2 || start >= 0 || !startsTokens(body[i-2:], "if", "(") {
			return nil, false
		}
		start = i - 2
		close := i + 1
		if startsTokens(body[close:], "=", "=", "=") && close+3 < len(body) && body[close+3].literal {
			close += 4
		}
		if !startsTokens(body[close:], ")", "{", "return") {
			return nil, false
		}
		end = jsMatchDelim(body, close+1)
		if end < 0 || startsTokens(body[end+1:], "else") {
			return nil, false
		}
	}
	if start < 0 {
		return nil, false
	}
	return append(body[:start:start], body[end+1:]...), true
}

func (s *jsScope) fetchMethod(parts [][]jsToken) string {
	if len(parts) == 1 {
		return "GET"
	}
	if verb := s.initCall(parts[1]); verb != "" {
		return verb
	}
	return jsInitMethod(parts[1], s)
}

func (s *jsScope) initCall(expr []jsToken) string {
	if s == nil || len(expr) < 3 || expr[0].literal || !startsTokens(expr[1:], "(") || jsMatchDelim(expr, 1) != len(expr)-1 {
		return ""
	}
	return s.lookup(expr[0].value).initMethod
}

// Skip computed properties, unknown spreads and dynamic verbs. Headers
// and request bodies may themselves contain a key named method.
func jsInitMethod(expr []jsToken, scope *jsScope) string {
	if len(expr) < 2 || !startsTokens(expr, "{") || jsMatchDelim(expr, 0) != len(expr)-1 {
		return ""
	}
	method := ""
	for _, field := range jsCallParts(expr[1 : len(expr)-1]) {
		switch {
		case startsTokens(field, ".", ".", "."):
			method = scope.initCall(field[3:])
			if method == "" {
				return ""
			}
		case len(field) > 0 && field[0].value == "method":
			if len(field) != 3 || !startsTokens(field[1:], ":") || !field[2].literal || !isHTTPMethod(strings.ToUpper(field[2].value)) {
				return ""
			}
			method = strings.ToUpper(field[2].value)
		case len(field) == 1 && jsName.MatchString(field[0].value):
		case jsFixedOption(field):
		default:
			return ""
		}
	}
	if method == "" && scope != nil {
		return "GET"
	}
	return method
}

// Resolve one same-scope function that passes its first argument straight to
// fetch. The second argument, if present, must supply the request options.
// Never infer HTTP from a helper's name, return type or call-site URL alone.
func jsFetchForwarder(args [][]jsToken, body []jsToken) bool {
	if len(args) == 0 || len(args) > 2 {
		return false
	}
	for _, arg := range args {
		if len(arg) == 0 || !jsName.MatchString(arg[0].value) || arg[0].literal {
			return false
		}
		for _, tok := range arg[1:] {
			if tok.value == "=" {
				return false
			}
		}
	}
	path, options := args[0][0].value, ""
	if len(args) == 2 {
		options = args[1][0].value
	}
	depth, found := 0, false
	for i, tok := range body {
		if tok.literal || tok.skipped {
			continue
		}
		switch tok.value {
		case "{":
			depth++
		case "}":
			depth--
		case "fetch":
			if depth != 0 || found || i == 0 || (body[i-1].value != "await" && body[i-1].value != "return" && body[i-1].value != "=") {
				return false
			}
			raw, _ := jsArguments(body[i+1:])
			parts := jsCallParts(raw)
			if len(parts) != len(args) || len(parts[0]) != 1 || !startsTokens(parts[0], path) {
				return false
			}
			if options != "" && !jsForwardsInit(parts[1], options) {
				return false
			}
			found = true
		}
		if !found && (tok.value == options || tok.value == path && !startsTokens(body[i+1:], ".")) {
			return false
		}
	}
	return found
}

// Allow a wrapper to add headers and other fixed options, including a
// conditional object spread, only if they cannot replace the forwarded verb.
func jsForwardsInit(expr []jsToken, name string) bool {
	if len(expr) == 1 {
		return startsTokens(expr, name)
	}
	if len(expr) < 2 || !startsTokens(expr, "{") || jsMatchDelim(expr, 0) != len(expr)-1 {
		return false
	}
	forwarded := false
	for _, field := range jsCallParts(expr[1 : len(expr)-1]) {
		if len(field) == 4 && startsTokens(field, ".", ".", ".", name) {
			forwarded = true
			continue
		}
		if !jsFixedOption(field) && !jsConditionalOptions(field) {
			return false
		}
	}
	return forwarded
}

func jsFixedOption(field []jsToken) bool {
	return len(field) >= 3 && jsName.MatchString(field[0].value) && field[0].value != "method" && field[0].value != "__proto__" && startsTokens(field[1:], ":")
}

// A spread of the form ...(flag ? {headers: ...} : {}) may add fixed
// options but cannot change the method when neither branch contains it.
func jsConditionalOptions(field []jsToken) bool {
	if len(field) < 7 || !startsTokens(field, ".", ".", ".", "(") || !jsName.MatchString(field[4].value) || !startsTokens(field[5:], "?", "{") {
		return false
	}
	end := jsMatchDelim(field, 6)
	if end < 0 || end+5 != len(field) || !startsTokens(field[end+1:], ":", "{", "}", ")") {
		return false
	}
	for _, extra := range jsCallParts(field[7:end]) {
		if !jsFixedOption(extra) {
			return false
		}
	}
	return true
}

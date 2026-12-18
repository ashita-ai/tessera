package discovery

import "fmt"

// Only share the name of a known built-in. A method is evidence of how
// the property is used, never proof of the runtime type or a failure.
func (r *ResponseRead) describeUse(after []jsToken) {
	if startsTokens(after, "?", "?") && len(after) > 2 && !startsTokens(after[2:], "=") {
		r.Fallback = "nullish"
		return
	}
	optional := startsTokens(after, "?", ".")
	if optional {
		after = after[1:]
	}
	if len(after) < 3 || !startsTokens(after, ".") || !jsPlainProperty(after[1]) || !startsTokens(after[2:], "(") {
		return
	}
	switch after[1].value {
	case "toUpperCase", "toLowerCase", "trim", "split", "startsWith", "endsWith", "map", "filter", "reduce", "forEach", "join", "some", "every", "find", "toFixed", "toPrecision":
		r.Method = after[1].value
		r.Optional = optional
	}
}

// Match a flat object pattern. A default runs only for undefined. Do not
// copy the default value, local aliases or arbitrary expressions into a report.
func jsObjectBinding(tokens []jsToken) ([]jsToken, []jsToken) {
	if !startsTokens(tokens, "const", "{") {
		return nil, nil
	}
	end := jsMatchDelim(tokens[:min(len(tokens), 128)], 1)
	if end < 3 {
		return nil, nil
	}
	after := tokens[end+1:]
	if startsTokens(after, ":") {
		after = jsSkipTypeAnnotation(after)
	}
	if !startsTokens(after, "=") {
		return nil, nil
	}
	return tokens[2:end], after[1:]
}

func jsBoundReads(path string, pattern []jsToken, body, client int) []ResponseRead {
	var out []ResponseRead
	for _, part := range jsCallParts(pattern) {
		if len(part) == 0 || !jsPlainProperty(part[0]) || len(out) == 16 {
			return nil
		}
		read := jsResponseRead(path, body, part[0])
		read.Destructured = true
		if client > 0 {
			read.ClientCall = fmt.Sprintf("%s:%d", path, client)
		}
		tail := part[1:]
		if len(tail) >= 2 && startsTokens(tail, ":") && jsPlainProperty(tail[1]) {
			tail = tail[2:]
		}
		if len(tail) > 0 {
			if len(tail) != 2 || !startsTokens(tail, "=") || tail[1].skipped {
				return nil
			}
			read.Fallback = "undefined"
		}
		out = append(out, read)
	}
	return out
}

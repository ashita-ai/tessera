package discovery

import (
	"fmt"
	"strings"
)

// Reject direct overrides of a client object in either module. Computed
// members and passing the object to a mutator could replace any method.
func jsClientMutations(tokens []jsToken) map[string]bool {
	mutated := map[string]bool{}
	for i, t := range tokens {
		if t.literal || t.skipped {
			continue
		}
		rest := tokens[i+1:]
		switch {
		case startsTokens(rest, "["):
			mutated[t.value] = true
		case len(rest) >= 3 && startsTokens(rest, ".") && startsTokens(rest[2:], "=") && !startsTokens(rest[2:], "=", "="):
			mutated[t.value] = true
		case i >= 4 && startsTokens(tokens[i-4:], "Object", ".") && startsTokens(tokens[i-1:], "("):
			mutated[t.value] = true
		case i > 0 && startsTokens(tokens[i-1:], "delete"):
			mutated[t.value] = true
		}
	}
	return mutated
}

// A local binding or reassignment can hide an imported client.
// Discard such names file-wide, including writes after the calling function.
func jsClientImports(tokens []jsToken) map[string]jsClientMethod {
	imports := map[string]jsClientMethod{}
	add := func(local, name, spec string) {
		if _, dup := imports[local]; dup {
			imports[local] = jsClientMethod{}
			return
		}
		imports[local] = jsClientMethod{file: spec, name: name}
	}
	for i := range tokens {
		if !startsTokens(tokens[i:], "import") || i+3 >= len(tokens) {
			continue
		}
		start := i + 1
		def := ""
		if jsPlainProperty(tokens[start]) {
			def = tokens[start].value
			start++
			if startsTokens(tokens[start:], ",", "{") {
				start++
			} else if !startsTokens(tokens[start:], "from") {
				continue
			}
		}
		from := start
		if startsTokens(tokens[start:], "{") {
			end := jsMatchDelim(tokens[:min(len(tokens), i+256)], start)
			if end < 0 {
				continue
			}
			from = end + 1
		}
		if from+1 >= len(tokens) || !startsTokens(tokens[from:], "from") || !tokens[from+1].literal {
			continue
		}
		spec := tokens[from+1].value
		if spec == "" || len(spec) > 256 || strings.ContainsAny(spec, "{}\\?#") {
			continue
		}
		if def != "" {
			add(def, "default", spec)
		}
		if from == start {
			continue
		}
		for _, item := range jsCallParts(tokens[start+1 : from-1]) {
			if len(item) != 1 && !(len(item) == 3 && startsTokens(item[1:], "as")) {
				continue
			}
			if jsPlainProperty(item[0]) && jsPlainProperty(item[len(item)-1]) {
				add(item[len(item)-1].value, item[0].value, spec)
			}
		}
	}
	if len(imports) == 0 {
		return nil
	}
	for name := range jsClientMutations(tokens) {
		delete(imports, name)
	}
	for i, t := range tokens {
		if t.literal || t.skipped {
			continue
		}
		if imports[t.value].file != "" {
			rest := tokens[i+1:]
			if i > 0 && (startsTokens(tokens[i-1:], "function") || startsTokens(tokens[i-1:], "class") || startsTokens(tokens[i-1:], "let") || startsTokens(tokens[i-1:], "const") || startsTokens(tokens[i-1:], "var")) ||
				startsTokens(rest, "=") && !startsTokens(rest, "=", "=") {
				delete(imports, t.value)
			}
		}
		if t.value != "(" && t.value != "{" {
			continue
		}
		if t.value == "{" && (i == 0 || !(startsTokens(tokens[i-1:], "const") || startsTokens(tokens[i-1:], "let") || startsTokens(tokens[i-1:], "var"))) {
			continue
		}
		end := jsMatchDelim(tokens[:min(len(tokens), i+128)], i)
		if end < 0 {
			continue
		}
		if t.value == "(" && !startsTokens(tokens[end+1:], "{") && !startsTokens(tokens[end+1:], "=", ">") && !startsTokens(tokens[end+1:], ":") {
			continue
		}
		if i > 0 && (startsTokens(tokens[i-1:], "if") || startsTokens(tokens[i-1:], "while") || startsTokens(tokens[i-1:], "switch")) {
			continue
		}
		for k, arg := range tokens[i+1 : end] {
			if imports[arg.value].file == "" || arg.literal || arg.skipped {
				continue
			}
			// Skip references in type annotations such as typeof api.get.
			switch tokens[i+k].value {
			case "(", ",", "{", "[", ":":
				delete(imports, arg.value)
			}
		}
	}
	return imports
}

// Resolve exactly one imported method reference or invocation. A .then,
// selector, fallback or unknown spread may completely replace the body.
func jsClientRef(tokens []jsToken, imports map[string]jsClientMethod, allowReference bool) (jsClientMethod, int) {
	if len(tokens) == 0 || tokens[0].literal || tokens[0].skipped {
		return jsClientMethod{}, 0
	}
	m := imports[tokens[0].value]
	if m.file == "" {
		return jsClientMethod{}, 0
	}
	n := 1
	if len(tokens) > 2 && startsTokens(tokens[1:], ".") && jsName.MatchString(tokens[2].value) && !tokens[2].literal {
		m.member = tokens[2].value
		n = 3
	}
	if allowReference {
		if n == len(tokens) {
			return m, n
		}
		return jsClientMethod{}, 0
	}
	if _, _, after, ok := jsArgumentsRange(tokens, n); ok {
		return m, after
	}
	return jsClientMethod{}, 0
}

type jsClientBinding struct {
	method             jsClientMethod
	variable           string
	bodyLine, callLine int
	after              []jsToken
}

func jsClientQuery(tokens []jsToken, imports map[string]jsClientMethod) jsClientBinding {
	var none jsClientBinding
	if !startsTokens(tokens, "const", "{") {
		return none
	}
	end := jsMatchDelim(tokens, 1)
	if end < 0 || end+3 >= len(tokens) || !startsTokens(tokens[end+1:], "=") {
		return none
	}
	hook := imports[tokens[end+2].value]
	if hook.file != "@tanstack/react-query" || hook.name != "useQuery" {
		return none
	}
	var b jsClientBinding
	for _, item := range jsCallParts(tokens[2:end]) {
		if !startsTokens(item, "data") {
			continue
		}
		if b.variable != "" || len(item) != 1 && !(len(item) == 3 && startsTokens(item[1:], ":")) {
			return none
		}
		b.variable = item[len(item)-1].value
		b.bodyLine = item[0].line
	}
	if !jsName.MatchString(b.variable) {
		return none
	}
	first, last, after, ok := jsArgumentsRange(tokens, end+3)
	if !ok || last-first < 2 || !startsTokens(tokens[first:], "{") || jsMatchDelim(tokens, first) != last-1 {
		return none
	}
	hasKey := false
	for _, opt := range jsCallParts(tokens[first+1 : last-1]) {
		if len(opt) < 3 || !startsTokens(opt[1:], ":") || opt[0].literal {
			return none
		}
		switch opt[0].value {
		case "queryKey":
			if hasKey {
				return none
			}
			hasKey = true
		case "enabled", "staleTime", "retry", "refetchInterval", "refetchOnWindowFocus":
		case "queryFn":
			if b.method.file != "" {
				return none
			}
			fn := opt[2:]
			if startsTokens(fn, "async") {
				fn = fn[1:]
			}
			arrow := startsTokens(fn, "(", ")", "=", ">")
			if arrow {
				fn = fn[4:]
				if startsTokens(fn, "await") {
					fn = fn[1:]
				}
			}
			m, n := jsClientRef(fn, imports, !arrow)
			if n == 0 || n != len(fn) {
				return none
			}
			b.method, b.callLine = m, fn[0].line
		default:
			return none
		}
	}
	if !hasKey || b.method.file == "" {
		return none
	}
	if !jsClientStatementEnd(tokens, after) {
		return none
	}
	b.after = jsNextStatement(tokens[after:], tokens[after-1].line)
	return b
}

func jsClientAwait(tokens []jsToken, imports map[string]jsClientMethod) jsClientBinding {
	name, init, ok := jsConstBinding(tokens)
	if !ok || !startsTokens(init, "await") {
		return jsClientBinding{}
	}
	method, n := jsClientRef(init[1:], imports, false)
	if n == 0 || !jsClientStatementEnd(init, n+1) {
		return jsClientBinding{}
	}
	return jsClientBinding{method: method, variable: name, bodyLine: tokens[1].line, callLine: init[1].line, after: jsNextStatement(init[n+1:], init[n].line)}
}

func (c *jsClientIndex) consumer(file string, tokens []jsToken) {
	imports := jsClientImports(tokens)
	if len(imports) == 0 {
		return
	}
	boundAwait := -1
	for i, t := range tokens {
		if t.literal || t.skipped || i == boundAwait {
			continue
		}
		window := tokens[i:min(len(tokens), i+512)]
		if t.value == "await" {
			// A bound result is indexed below with its optional reads. Avoid
			// duplicating that invocation when revisiting its await token.
			if i > 0 && startsTokens(tokens[i-1:], "=") {
				if _, bound := jsConstBindingBefore(tokens, i-1); bound {
					continue
				}
			}
			if m, n := jsClientRef(window[1:], imports, false); n > 0 {
				c.uses = append(c.uses, jsClientUse{method: m, file: file, line: window[1].line})
			}
			continue
		}
		if t.value != "const" {
			continue
		}
		var b jsClientBinding
		if startsTokens(window, "const", "{") {
			if pattern, rhs := jsObjectBinding(window); pattern != nil && startsTokens(rhs, "await") {
				if m, n := jsClientRef(rhs[1:], imports, false); n > 0 && jsClientStatementEnd(rhs, n+1) {
					line := rhs[1].line
					c.uses = append(c.uses, jsClientUse{method: m, file: file, line: line, reads: jsBoundReads(file, pattern, line, line)})
					// Skip this await, preserving any other calls in its arguments.
					boundAwait = i + len(window) - len(rhs)
				}
				continue
			}
			b = jsClientQuery(window, imports)
		} else {
			b = jsClientAwait(window, imports)
		}
		if b.method.file != "" {
			c.uses = append(c.uses, jsClientUse{method: b.method, file: file, line: b.callLine, reads: b.fields(file)})
		}
	}
}

// Check simple property chains within the declaring block. Stop before
// nested callbacks and after the value escapes or is written through.
func (b jsClientBinding) fields(file string) []ResponseRead {
	var reads []ResponseRead
	tokens := b.after
	for i := 0; i < len(tokens) && len(reads) < 16; i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "}", "function", "class":
			return reads
		case "{":
			end := jsMatchDelim(tokens, i)
			if end < 0 {
				return reads
			}
			// An intervening block may replace a property or pass the
			// result to code we cannot follow. Do not trace past it.
			for _, inner := range tokens[i+1 : end] {
				if inner.value == b.variable && !inner.literal && !inner.skipped {
					return reads
				}
			}
			i = end
			continue
		case "=":
			if startsTokens(tokens[i:], "=", ">") {
				return reads
			}
		}
		if t.value != b.variable || i > 0 && startsTokens(tokens[i-1:], ".") {
			continue
		}
		rest := tokens[i+1:]
		if startsTokens(rest, "?", ".") || startsTokens(rest, "!", ".") {
			rest = rest[1:]
		}
		if !startsTokens(rest, ".") || len(rest) < 3 {
			return reads
		}
		field := rest[1]
		if field.literal || field.skipped || len(field.value) > 128 || !jsName.MatchString(field.value) {
			return reads
		}
		// Accept a complete expression, including optional property chains.
		end := rest[2:]
		for len(end) > 0 {
			if startsTokens(end, "?", ".") || startsTokens(end, "!", ".") {
				end = end[1:]
			}
			if len(end) < 2 || !startsTokens(end, ".") || !jsName.MatchString(end[1].value) {
				break
			}
			end = end[2:]
		}
		if len(end) == 0 || end[0].literal || end[0].skipped {
			return reads
		}
		if !jsClientReadEnd(end) || i >= 2 && (startsTokens(tokens[i-2:], "+", "+") || startsTokens(tokens[i-2:], "-", "-")) {
			return reads
		}
		if i > 0 && (startsTokens(tokens[i-1:], "delete") || startsTokens(tokens[i-1:], "new")) {
			return reads
		}
		read := ResponseRead{Field: field.value, Location: fmt.Sprintf("%s:%d", file, field.line), Body: fmt.Sprintf("%s:%d", file, b.bodyLine), ClientCall: fmt.Sprintf("%s:%d", file, b.callLine)}
		read.describeUse(rest[2:])
		reads = append(reads, read)
	}
	return reads
}

// A consumed value can be an operand. Do not count assignments or updates
// as field reads, or trace through them to subsequent uses of a local value.
func jsClientReadEnd(end []jsToken) bool {
	op := end[0].value
	switch op {
	case ")", "]", ";", ",", "}", "(":
		return true
	case "?", "&", "|":
		return startsTokens(end, op, op) && !startsTokens(end, op, op, "=")
	case "+", "-", "*", "/", "%":
		return !startsTokens(end, op, "=") && !startsTokens(end, op, op)
	case "=", "!":
		return startsTokens(end, op, "=")
	}
	return false
}

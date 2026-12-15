package discovery

import "fmt"

// ResponseRead records a syntactic property access on a response body. It is
// separate from declared projections. Execution, response status and how a
// caller handles missing data are all unknown.
type ResponseRead struct {
	Field    string `json:"field"`
	Body     string `json:"body"`
	Location string `json:"location"`
}

// Only use the global fetch spelling in files with no conflicting binding.
// An import, parameter, assignment or reference as a value is enough to skip
// reads in this file. Existing HTTP call detection remains independent.
func directFetchOnly(tokens []jsToken) bool {
	for i, t := range tokens {
		if t.literal || t.value != "fetch" {
			continue
		}
		if i+1 >= len(tokens) || tokens[i+1].value != "(" || i > 0 && tokens[i-1].value == "function" {
			return false
		}
	}
	return true
}

// Match three adjacent statements. Restrict the two bindings to const so
// rebinding, intervening branches and nested scopes cannot redirect the read.
func jsFetchRead(path string, tokens []jsToken, i int, args, rest []jsToken) *ResponseRead {
	if i < 4 || len(args) == 0 || len(rest) == 0 || tokens[i+1].value != "(" {
		return nil
	}
	response := tokens[i-3].value
	if !jsName.MatchString(response) || !jsSequence(tokens[i-4:], "const", response, "=", "await", "fetch") {
		return nil
	}
	rest = jsNextStatement(rest, tokens[i+2+len(args)].line)
	if len(rest) < 9 {
		return nil
	}
	object := rest[1].value
	if object == response || !jsName.MatchString(object) || !jsSequence(rest, "const", object, "=", "await", response, ".", "json", "(", ")") {
		return nil
	}
	decode := rest[6].line
	rest = jsNextStatement(rest[9:], rest[8].line)
	if len(rest) < 5 || !jsSequence(rest, "return", object, ".") || rest[1].line != rest[0].line {
		return nil
	}
	return jsReadField(path, decode, rest[3:])
}

// Never treat assignment or update targets as reads. Accept only a complete
// property expression or a method called directly on the property.
func jsReadField(path string, body int, rest []jsToken) *ResponseRead {
	if len(rest) < 2 || rest[1].literal {
		return nil
	}
	field := rest[0]
	if field.literal || len(field.value) > 128 || !jsName.MatchString(field.value) {
		return nil
	}
	switch rest[1].value {
	case ";", "}", ")", ",":
	case ".":
		if len(rest) < 4 || !jsName.MatchString(rest[2].value) || !jsSequence(rest[1:], ".", rest[2].value, "(") {
			return nil
		}
	default:
		return nil
	}
	return &ResponseRead{Field: field.value, Body: fmt.Sprintf("%s:%d", path, body), Location: fmt.Sprintf("%s:%d", path, field.line)}
}

func jsSequence(tokens []jsToken, values ...string) bool {
	if len(tokens) < len(values) {
		return false
	}
	for i, v := range values {
		if tokens[i].literal || tokens[i].value != v {
			return false
		}
	}
	return true
}

func jsNextStatement(tokens []jsToken, line int) []jsToken {
	if len(tokens) == 0 {
		return nil
	}
	if jsSequence(tokens, ";") {
		return tokens[1:]
	}
	if tokens[0].line > line {
		return tokens
	}
	return nil
}

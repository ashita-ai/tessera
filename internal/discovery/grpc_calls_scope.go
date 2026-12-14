package discovery

import "strings"

// Stub declarations are collected before resolving calls. A function can
// reference a module-level client initialized later in the file. A local
// declaration or parameter, including an unknown one, hides that binding.
type grpcStubScope struct {
	parent    *grpcStubScope
	names     grpcBindings[string]
	locals    map[string]bool
	exprDepth int // enclosing delimiter depth + 1, zero for ordinary blocks
}

func (s *grpcStubScope) bind(name, service string) {
	if s.names == nil {
		s.names = grpcBindings[string]{}
	}
	s.names.bind(name, service)
}

func (s *grpcStubScope) owner(name string) *grpcStubScope {
	for depth := 0; s != nil && depth < 64; depth++ {
		if _, ok := s.names[name]; ok || s.locals[name] {
			return s
		}
		s = s.parent
	}
	return nil
}

func (s *grpcStubScope) declare(name string) {
	if s.locals == nil {
		s.locals = map[string]bool{}
	}
	s.locals[name] = true
}

// Track brace-delimited scopes and expression-bodied callbacks. For the
// latter, a comma or closing delimiter at the original depth ends the body.
func grpcJSScopes(tokens []jsToken) []*grpcStubScope {
	scopes := make([]*grpcStubScope, len(tokens))
	scope := &grpcStubScope{}
	depth := 0
	for i, t := range tokens {
		if t.literal {
			scopes[i] = scope
			continue
		}
		closing := t.value == ")" || t.value == "]" || t.value == "}"
		newStatement := i > 0 && tokens[i-1].line < t.line && tokens[i-1].value == ")" && jsName.MatchString(t.value)
		for scope.exprDepth > 0 && scope.exprDepth == depth+1 && (closing || t.value == "," || t.value == ";" || newStatement) {
			scope = scope.parent
		}
		arrow := i >= 2 && tokens[i-1].value == ">" && tokens[i-2].value == "="
		if t.value == "{" || arrow {
			scope = &grpcStubScope{parent: scope}
			if t.value != "{" {
				scope.exprDepth = max(1, depth+1)
			}
			var params jsScope
			params.shadowParams(tokens[:i])
			for name := range params.names {
				scope.bind(name, "")
			}
		}
		scopes[i] = scope
		if i > 0 {
			switch tokens[i-1].value {
			case "const", "let", "var":
				scope.declare(t.value)
			}
		}
		if closing {
			depth = max(0, depth-1)
			if t.value == "}" && scope.parent != nil {
				scope = scope.parent
			}
		} else if t.value == "(" || t.value == "[" || t.value == "{" {
			depth++
		}
	}
	return scopes
}

// Python function scope lasts until dedent. Ignore indentation changes
// inside multiline argument lists and keep the module scope visible.
func grpcPythonScopes(tokens []jsToken, src string) []*grpcStubScope {
	lines := strings.Split(src, "\n")
	scopes := make([]*grpcStubScope, len(tokens))
	scope := &grpcStubScope{}
	var indents []int
	indent, depth := 0, 0
	for i, t := range tokens {
		newLine := i == 0 || t.line != tokens[i-1].line
		end := t.value == ")" || t.value == "]" || t.value == "}" || t.value == "," || t.value == ";"
		for scope.exprDepth > 0 && scope.exprDepth == depth+1 && (end || newLine && depth == 0) {
			scope = scope.parent
		}
		if depth == 0 && newLine {
			line := lines[t.line-1]
			indent = len(line) - len(strings.TrimLeft(line, " \t"))
			for len(indents) > 0 && indent <= indents[len(indents)-1] {
				indents = indents[:len(indents)-1]
				scope = scope.parent
			}
		}
		switch t.value {
		case "lambda":
			if i+2 < len(tokens) && tokens[i+2].value == ":" {
				scope = &grpcStubScope{parent: scope, exprDepth: depth + 1}
				scope.bind(tokens[i+1].value, "")
			}
		case "def":
			if i+2 < len(tokens) {
				args, _ := jsArguments(tokens[i+2:])
				scope = &grpcStubScope{parent: scope}
				indents = append(indents, indent)
				for j, arg := range args {
					if j == 0 || args[j-1].value == "," || args[j-1].value == "*" {
						scope.bind(arg.value, "")
					}
				}
			}
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth = max(0, depth-1)
		}
		scopes[i] = scope
	}
	return scopes
}

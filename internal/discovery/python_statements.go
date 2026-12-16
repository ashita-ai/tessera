package discovery

import (
	"regexp"
	"strings"
)

var rePyRegistration = regexp.MustCompile(`(?:@\w+\.(?:get|post|put|patch|delete|head|options|route|api_route)|\.include_router)\s*\(`)

// Compute Python indentation width in columns (tabs advance to the next
// multiple of 8; non-indentation control chars such as \r are ignored).
func pythonLineIndent(line string) int {
	indent := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			indent++
		case '\t':
			indent += 8 - indent%8
		default:
			return indent
		}
	}
	return indent
}

// Tokenize Python source directly, skipping # comments and triple-quoted
// multiline literals while keeping // as two slash tokens (not JS comments).
func pythonTokens(src string) []jsToken {
	tokens := make([]jsToken, 0, min(len(src)/6, 16384))
	line := 1
	for i := 0; i < len(src); {
		start := i
		t := jsToken{line: line}
		switch c := src[i]; {
		case c == '\n':
			line++
			i++
			continue
		case c <= ' ':
			i++
			continue
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case c == '\'' || c == '"':
			quote := src[i : i+1]
			if strings.HasPrefix(src[i:], strings.Repeat(quote, 3)) {
				quote = strings.Repeat(quote, 3)
			}
			i += len(quote)
			for i < len(src) && !strings.HasPrefix(src[i:], quote) {
				if src[i] == '\\' && i+1 < len(src) {
					i++
				} else if len(quote) == 1 && src[i] == '\n' {
					break
				}
				i++
			}
			if !strings.HasPrefix(src[i:], quote) {
				line += strings.Count(src[start:i], "\n")
				continue
			}
			if len(quote) == 1 {
				t.literal = true
				t.value = src[start+1 : i]
			} else {
				t.skipped = true
			}
			i += len(quote)
			line += strings.Count(src[start:i], "\n")
		case jsIdentifier(c):
			for i < len(src) && jsIdentifier(src[i]) {
				i++
			}
			t.value = src[start:i]
		default:
			i++
			t.value = src[start:i]
		}
		tokens = append(tokens, t)
	}
	return tokens
}

// Mask Python # comments and triple-quoted multiline literals (docstrings) with
// spaces while preserving newlines, byte offsets and single-line string literals.
func maskPythonCommentsAndDocstrings(src string) string {
	if !strings.Contains(src, "#") && !strings.Contains(src, `"""`) && !strings.Contains(src, `'''`) {
		return src
	}
	var masked []byte
	for i := 0; i < len(src); {
		switch src[i] {
		case '#':
			start := i
			for i < len(src) && src[i] != '\n' {
				i++
			}
			masked = maskComment(src, masked, start, i)
		case '\'', '"':
			q := src[i]
			if i+2 < len(src) && src[i+1] == q && src[i+2] == q {
				start := i
				triple := src[i : i+3]
				i += 3
				for i < len(src) && !strings.HasPrefix(src[i:], triple) {
					if src[i] == '\\' && i+1 < len(src) {
						i++
					}
					i++
				}
				i = min(i+3, len(src))
				masked = maskComment(src, masked, start, i)
			} else {
				i++
				for i < len(src) && src[i] != q && src[i] != '\n' {
					if src[i] == '\\' && i+1 < len(src) {
						i++
					}
					i++
				}
				if i < len(src) && src[i] == q {
					i++
				}
			}
		default:
			i++
		}
	}
	if masked != nil {
		return string(masked)
	}
	return src
}

func pythonStatements(src string, emit func([]jsToken, int)) {
	pythonStatementLines(src, func(ts []jsToken, indent, _ int) { emit(ts, indent) })
}

// Emit each bounded logical statement, its indentation and the inclusive
// physical end line. Multiline literals are consumed here, before their
// contents are discarded from the token stream.
func pythonStatementLines(src string, emit func([]jsToken, int, int)) {
	var tokens []jsToken
	line, indent, depth := 1, 0, 0
	for i := 0; i < len(src); {
		start := i
		t := jsToken{line: line}
		switch c := src[i]; {
		case c == '\n':
			if depth == 0 {
				if len(tokens) > 0 && len(tokens) <= 1024 {
					emit(tokens, indent, line)
				}
				tokens, indent = tokens[:0], 0
			}
			line++
			i++
			continue
		case c <= ' ':
			if len(tokens) == 0 {
				if c == ' ' {
					indent++
				} else if c == '\t' {
					indent += 8 - indent%8
				}
			}
			i++
			continue
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case c == '\'' || c == '"':
			quote := src[i : i+1]
			if strings.HasPrefix(src[i:], strings.Repeat(quote, 3)) {
				quote = strings.Repeat(quote, 3)
			}
			i += len(quote)
			for i < len(src) && !strings.HasPrefix(src[i:], quote) {
				if src[i] == '\\' && i+1 < len(src) {
					i++
				}
				i++
			}
			if i >= len(src) {
				return
			}
			if len(quote) == 1 {
				t.literal = true
				t.value = src[start+1 : i]
			} else {
				t.skipped = true // Ignore docstrings and multiline string contents.
			}
			i += len(quote)
			line += strings.Count(src[start:i], "\n")
		case jsIdentifier(c):
			for i < len(src) && jsIdentifier(src[i]) {
				i++
			}
			t.value = src[start:i]
		default:
			if c == '(' || c == '[' || c == '{' {
				depth++
			} else if c == ')' || c == ']' || c == '}' {
				depth = max(0, depth-1)
			}
			i++
			t.value = src[start:i]
		}
		if len(tokens) <= 1024 {
			tokens = append(tokens, t)
		}
	}
	if depth == 0 && len(tokens) > 0 && len(tokens) <= 1024 {
		emit(tokens, indent, line)
	}
}

func (p *pythonRoutes) read(sig *codeSignals, file, src string) {
	if strings.Contains(src, "add_api") || strings.Contains(src, "resource_name") {
		p.readAppBuilder(file, src)
	}
	if (!strings.Contains(src, "@") && !strings.Contains(src, "include_router")) || !rePyRegistration.MatchString(src) {
		return
	}
	module := &pyScope{names: map[string]pyBinding{}}
	scope := module
	bodyIndent := 0
	var function string
	var mainBlock, nestedDef, decorator bool
	pythonStatements(src, func(ts []jsToken, indent int) {
		// A conditional or compound write can invalidate a path binding
		// even when the assignment itself is outside our parser's subset.
		target := scope
		if indent == 0 {
			target = module
		}
		if len(ts) >= 2 && target.names[ts[0].value].literal != "" {
			conditional := indent > 0 && (scope == module || bodyIndent > 0 && indent != bodyIndent)
			if conditional && ts[1].value == "=" || ts[1].value == ":" || len(ts) > 2 && ts[2].value == "=" {
				target.names[ts[0].value] = pyBinding{}
			}
		}
		if indent == 0 {
			decorated := decorator
			decorator = ts[0].value == "@"
			scope = module
			bodyIndent = 0
			function = ""
			mainBlock = pyMainGuard(ts)
			if mainBlock {
				scope = &pyScope{names: map[string]pyBinding{}, parent: module}
				return
			}
			async := ts[0].value == "async"
			if async {
				ts = ts[1:]
			}
			if len(ts) >= 3 && ts[0].value == "def" {
				module.shadowFlask(ts[1].value)
				if !async && !decorated {
					function = ts[1].value
				}
				// A registration helper can accept the application as a
				// typed parameter and import routers inside the function.
				scope = &pyScope{names: map[string]pyBinding{}, parent: module}
				args, _ := jsArguments(ts[2:])
				for _, arg := range jsCallParts(args) {
					if len(arg) == 0 {
						continue
					}
					b := pyBinding{}
					if len(arg) >= 3 && arg[1].value == ":" && arg[2].value == "FastAPI" {
						b.router = &pyRouter{}
						p.roots = append(p.roots, b.router)
					}
					scope.names[arg[0].value] = b
				}
				return
			}
		} else {
			if bodyIndent == 0 {
				bodyIndent = indent
			}
			if scope == module {
				return
			}
			if indent != bodyIndent {
				if !nestedDef && !ts[0].literal && ts[0].value == "return" {
					function = "" // the factory can return a different instance
				}
				if !nestedDef && len(ts) >= 2 && ts[1].value == "=" {
					scope.shadowFlask(ts[0].value)
				}
				return
			}
			nestedDef = ts[0].value == "def" || ts[0].value == "async"
		}
		if len(ts) == 0 || ts[0].literal || ts[0].skipped {
			return
		}
		switch {
		case function != "" && ts[0].value == "return":
			if len(ts) == 2 && !ts[1].literal {
				if app := scope.names[ts[1].value].router; app != nil && app.flask {
					module.names[function] = pyBinding{factory: app}
				}
			}
			scope = module
		case ts[0].value == "import":
			if len(ts) == 2 || len(ts) == 4 && ts[2].value == "as" {
				name := ts[len(ts)-1].value
				if ts[1].value == "flask" {
					scope.names[name] = pyBinding{module: "flask"}
				} else {
					scope.shadowFlask(name)
				}
			}
		case len(ts) < 3:
			return
		case ts[0].value == "class" || ts[0].value == "def":
			scope.shadowFlask(ts[1].value)
		case ts[0].value == "from":
			scope.fromImport(file, ts[1:])
		case ts[1].value == "=":
			b, _ := scope.lookup(ts[2].value)
			if (scope == module || mainBlock) && b.factory != nil && pyDirectCall(ts[2:]) {
				scope.names[ts[0].value] = pyBinding{router: b.factory}
			} else {
				scope.names[ts[0].value] = p.assignment(scope, ts[2:])
			}
		case mainBlock:
			if app := scope.flaskRun(ts); app != nil {
				p.roots = append(p.roots, app)
			}
		case ts[len(ts)-1].value != ")":
			return
		case len(ts) >= 5 && ts[1].value == "." && ts[2].value == "include_router" && ts[3].value == "(":
			parent, known := scope.lookup(ts[0].value)
			if !known && scope == module && ts[0].value == "app" {
				parent.router = &pyRouter{}
				p.roots = append(p.roots, parent.router)
				scope.names["app"] = parent
			}
			if parent.router != nil {
				scope.include(parent.router, jsCallParts(ts[4:len(ts)-1]))
			}
		case len(ts) >= 6 && ts[0].value == "@" && ts[2].value == "." && ts[4].value == "(":
			scope.decorator(sig, file, ts[1], ts[3].value, jsCallParts(ts[5:len(ts)-1]))
		}
	})
	// A module-level WSGI application can be served without a main block.
	for _, name := range []string{"app", "application"} {
		if app := module.names[name].router; app != nil && app.flask {
			p.roots = append(p.roots, app)
		}
	}
	p.modules.addModule(file, module.names)
}

func (p *pythonRoutes) assignment(s *pyScope, ts []jsToken) pyBinding {
	if s.parent != nil && s.flaskConstructor(ts) {
		return pyBinding{router: &pyRouter{flask: true}}
	}
	if len(ts) >= 3 && ts[len(ts)-1].value == ")" {
		for len(ts) >= 5 && ts[1].value == "." {
			ts = ts[2:]
		}
		kind := ts[0].value
		app := kind == "FastAPI" || kind == "Flask" || kind == "Blueprint"
		if ts[1].value == "(" && (app || strings.HasSuffix(kind, "Router")) {
			args := jsCallParts(ts[2 : len(ts)-1])
			keyword := "prefix"
			if kind == "Blueprint" {
				keyword = "url_prefix"
			}
			prefix, known := s.prefix(args, keyword)
			if known {
				router := &pyRouter{prefix: prefix, hidden: pyHidden(args)}
				// A factory can return a sub-application mounted under an
				// unknown prefix elsewhere. It is not a standalone root.
				if app && s.parent == nil {
					p.roots = append(p.roots, router)
				}
				return pyBinding{router: router}
			}
		}
	}
	literal, _ := s.path(ts)
	return pyBinding{literal: literal}
}

func (s *pyScope) decorator(sig *codeSignals, file string, receiver jsToken, method string, args [][]jsToken) {
	b, bound := s.lookup(receiver.value)
	param := "path"
	if b.router != nil && b.router.flask {
		if !knownFlaskMethods(method, args) {
			return
		}
		param = "rule"
	}
	raw, known := s.path(pyArg(args, param, true))
	if !known {
		return
	}
	methods := []string{strings.ToUpper(method)}
	if method == "route" || method == "api_route" {
		methods = []string{"GET"}
		if arg := pyArg(args, "methods", false); arg != nil {
			methods = nil
			for _, t := range arg {
				if t.literal && isHTTPMethod(t.value) {
					methods = append(methods, t.value)
				}
			}
		}
	}
	for _, verb := range methods {
		if !isHTTPMethod(verb) {
			continue
		}
		if b.router != nil {
			b.router.routes = append(b.router.routes, pyRoute{verb, raw, file, receiver.line, pyHidden(args)})
			continue
		}
		// Retain simple Flask and standalone decorator registrations.
		if bound || s.parent != nil || pyHidden(args) {
			continue
		}
		switch receiver.value {
		case "app", "router", "bp", "blueprint", "api":
			sig.addRoute(verb, raw, file, receiver.line)
		}
	}
}

package discovery

import (
	"regexp"
	"strings"
)

var rePyRegistration = regexp.MustCompile(`(?:@\w+\.(?:get|post|put|patch|delete|head|options|route|api_route)|\.include_router)\s*\(`)

// Only collect registration statements. Reuse the scanner's simple token
// representation and balanced argument splitter, with Python's own comments,
// quoted strings and implicit line continuation inside delimiters.
func pythonStatements(src string, emit func([]jsToken, int)) {
	var tokens []jsToken
	line, indent, depth := 1, 0, 0
	for i := 0; i < len(src); {
		start := i
		t := jsToken{line: line}
		switch c := src[i]; {
		case c == '\n':
			if depth == 0 {
				if len(tokens) > 0 && len(tokens) <= 1024 {
					emit(tokens, indent)
				}
				tokens, indent = tokens[:0], 0
			}
			line++
			i++
			continue
		case c <= ' ':
			if len(tokens) == 0 {
				indent++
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
			t.literal = true
			if len(quote) == 1 {
				t.value = src[start+1 : i]
			} else {
				t.value = "?" // Ignore docstrings and multiline string contents.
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
				depth--
			}
			i++
			t.value = src[start:i]
		}
		if len(tokens) <= 1024 {
			tokens = append(tokens, t)
		}
	}
	if depth == 0 && len(tokens) > 0 && len(tokens) <= 1024 {
		emit(tokens, indent)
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
	pythonStatements(src, func(ts []jsToken, indent int) {
		if indent == 0 {
			scope = module
			bodyIndent = 0
			if ts[0].value == "async" {
				ts = ts[1:]
			}
			if len(ts) >= 3 && ts[0].value == "def" {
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
			if scope == module || indent != bodyIndent {
				return
			}
		}
		if len(ts) < 3 || ts[0].literal {
			return
		}
		switch {
		case ts[0].value == "from":
			scope.fromImport(file, ts[1:])
		case ts[1].value == "=":
			scope.names[ts[0].value] = p.assignment(scope, ts[2:])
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
	p.modules.addModule(file, module.names)
}

func (p *pythonRoutes) assignment(s *pyScope, ts []jsToken) pyBinding {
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
	raw, known := s.path(pyArg(args, "path", true))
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
	b, bound := s.lookup(receiver.value)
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

package discovery

import (
	"regexp"
	"strings"
)

var rePyRegistration = regexp.MustCompile(`(?:@\w+\.(?:get|post|put|patch|delete|head|options|route|api_route)|\.include_router)\s*\(`)

// Compute Python indentation width in columns (tabs advance to the next
// multiple of 8; non-indentation control chars such as \r are ignored).
func pyAdvanceIndent(indent int, c byte) int {
	switch c {
	case ' ':
		return indent + 1
	case '\t':
		return indent + 8 - indent%8
	default:
		return indent
	}
}

func pythonLineIndent(line string) int {
	indent := 0
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' {
			return indent
		}
		indent = pyAdvanceIndent(indent, line[i])
	}
	return indent
}

// Scan a single- or triple-quoted Python string starting at start.
// Returns the byte offset after the string (or newline/EOF if unclosed),
// whether it was triple-quoted, and whether a closing delimiter was found.
func pyScanString(src string, start int) (end int, triple, closed bool) {
	q := src[start]
	if start+2 < len(src) && src[start+1] == q && src[start+2] == q {
		quote := src[start : start+3]
		i := start + 3
		for i < len(src) && !strings.HasPrefix(src[i:], quote) {
			if src[i] == '\\' && i+1 < len(src) {
				i++
			}
			i++
		}
		if i < len(src) && strings.HasPrefix(src[i:], quote) {
			return i + 3, true, true
		}
		return len(src), true, false
	}
	i := start + 1
	for i < len(src) && src[i] != q {
		if src[i] == '\\' && i+1 < len(src) {
			i++
		} else if src[i] == '\n' {
			return i, false, false
		}
		i++
	}
	if i < len(src) && src[i] == q {
		return i + 1, false, true
	}
	return i, false, false
}

func pySkipAsync(ts []jsToken) ([]jsToken, bool) {
	if len(ts) > 1 && startsTokens(ts, "async") {
		return ts[1:], true
	}
	return ts, false
}

func pyParamName(part []jsToken) (string, bool) {
	for len(part) > 0 && !part[0].literal && !part[0].skipped && part[0].value == "*" {
		part = part[1:]
	}
	if len(part) == 0 || part[0].literal || part[0].skipped || !jsName.MatchString(part[0].value) {
		return "", false
	}
	return part[0].value, true
}

// Parse a Python function header `[async] def name(params) [-> returnType]:`.
func pyDefHeader(ts []jsToken) (name string, params [][]jsToken, returnType []jsToken, ok bool) {
	ts, _ = pySkipAsync(ts)
	if len(ts) < 5 || !startsTokens(ts, "def") || ts[1].literal || ts[1].skipped || !jsName.MatchString(ts[1].value) || !startsTokens(ts[2:], "(") {
		return "", nil, nil, false
	}
	depth, closeParen := 0, -1
	for i := 2; i < len(ts); i++ {
		if ts[i].literal || ts[i].skipped {
			continue
		}
		switch ts[i].value {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				closeParen = i
			}
		}
		if closeParen >= 0 {
			break
		}
	}
	if closeParen < 0 {
		return "", nil, nil, false
	}
	rest := ts[closeParen+1:]
	depth, colon := 0, -1
	for i, t := range rest {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth = max(0, depth-1)
		case ":":
			if depth == 0 {
				colon = i
			}
		}
		if colon >= 0 {
			break
		}
	}
	if colon < 0 {
		return "", nil, nil, false
	}
	if colon >= 3 && startsTokens(rest, "-", ">") {
		returnType = rest[2:colon]
	}
	return ts[1].value, jsCallParts(ts[3:closeParen]), returnType, true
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
			end, triple, closed := pyScanString(src, i)
			line += strings.Count(src[start:end], "\n")
			i = end
			if !closed {
				continue
			}
			if triple {
				t.skipped = true
			} else {
				t.literal = true
				t.value = src[start+1 : end-1]
			}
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
			end, triple, _ := pyScanString(src, i)
			if triple {
				masked = maskComment(src, masked, i, end)
			}
			i = end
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
				indent = pyAdvanceIndent(indent, c)
			}
			i++
			continue
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case c == '\'' || c == '"':
			end, triple, closed := pyScanString(src, i)
			if !closed {
				if triple {
					return
				}
				line += strings.Count(src[start:end], "\n")
				i = end
				continue
			}
			if triple {
				t.skipped = true // Ignore docstrings and multiline string contents.
			} else {
				t.literal = true
				t.value = src[start+1 : end-1]
			}
			line += strings.Count(src[start:end], "\n")
			i = end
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

// Extract `name = rhs` or annotated `name: Type = rhs` assignment.
func pyAssignRHS(ts []jsToken) (name string, rhs []jsToken, annotated, ok bool) {
	if len(ts) < 3 || ts[0].literal || ts[0].skipped || !jsName.MatchString(ts[0].value) {
		return "", nil, false, false
	}
	if !ts[1].literal && !ts[1].skipped && ts[1].value == "=" && !startsTokens(ts[2:], "=") {
		return ts[0].value, ts[2:], false, true
	}
	if !ts[1].literal && !ts[1].skipped && ts[1].value == ":" {
		depth := 0
		for i := 2; i < len(ts); i++ {
			if ts[i].literal || ts[i].skipped {
				continue
			}
			switch ts[i].value {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth = max(0, depth-1)
			case "=":
				if depth == 0 && i+1 < len(ts) && !startsTokens(ts[i+1:], "=") {
					return ts[0].value, ts[i+1:], true, true
				}
			}
		}
	}
	return "", nil, false, false
}

// Recognize class Settings(BaseSettings): or class AppSettings(...): or class Config(BaseSettings):
func pySettingsClassHeader(ts []jsToken) (string, bool) {
	if len(ts) < 3 || !startsTokens(ts, "class") || ts[1].literal || ts[1].skipped || !jsName.MatchString(ts[1].value) {
		return "", false
	}
	name := ts[1].value
	if name == "Settings" || strings.HasSuffix(name, "Settings") || name == "Config" || strings.HasSuffix(name, "Config") {
		return name, true
	}
	if len(ts) >= 5 && startsTokens(ts[2:], "(") {
		args, _ := jsArguments(ts[2:])
		for _, part := range jsCallParts(args) {
			if tail := pyDottedTail(part); tail != "" && strings.HasSuffix(tail, "Settings") {
				return name, true
			}
		}
	}
	return "", false
}

// Lightweight pass for config/constants modules that define no route decorators
// or include_router calls (e.g. app/core/config.py with Pydantic BaseSettings).
func (p *pythonRoutes) readConstants(file, src string) {
	if !strings.Contains(src, "=") || (!strings.Contains(src, `"`) && !strings.Contains(src, `'`)) {
		return
	}
	module := &pyScope{names: map[string]pyBinding{}}
	var settingsClass string
	var settingsFields map[string]string
	var settingsInvalid map[string]bool
	var classIndent int
	var funcName string
	var funcIndent int
	flushSettings := func() {
		if settingsClass != "" && len(settingsFields) > 0 {
			module.names[settingsClass] = pyBinding{attrs: settingsFields}
		}
		settingsClass = ""
		settingsFields = nil
		settingsInvalid = nil
		classIndent = 0
	}
	pythonStatements(src, func(ts []jsToken, indent int) {
		if len(ts) == 0 || ts[0].literal || ts[0].skipped {
			return
		}
		if indent == 0 {
			flushSettings()
			funcName = ""
			funcIndent = 0
			if cname, ok := pySettingsClassHeader(ts); ok {
				settingsClass = cname
				settingsFields = map[string]string{}
				settingsInvalid = map[string]bool{}
				return
			}
			tsNoAsync, async := pySkipAsync(ts)
			if name, _, _, ok := pyDefHeader(tsNoAsync); ok && !async {
				funcName = name
				return
			}
			if ts[0].value == "from" && len(ts) >= 4 {
				module.fromImport(file, ts[1:])
				return
			}
			if name, rhs, _, ok := pyAssignRHS(ts); ok {
				module.names[name] = p.assignment(module, rhs)
			}
			return
		}
		// Inside a Settings class body
		if settingsClass != "" {
			if classIndent == 0 {
				classIndent = indent
			}
			if indent != classIndent {
				return
			}
			if name, rhs, _, ok := pyAssignRHS(ts); ok {
				if val, valid := module.path(rhs); valid && !settingsInvalid[name] {
					if prev, seen := settingsFields[name]; seen && prev != val {
						delete(settingsFields, name)
						settingsInvalid[name] = true
					} else {
						settingsFields[name] = val
					}
				} else {
					delete(settingsFields, name)
					settingsInvalid[name] = true
				}
			}
			return
		}
		// Inside a simple factory function returning Settings()
		if funcName != "" {
			if funcIndent == 0 {
				funcIndent = indent
			}
			if indent != funcIndent {
				return
			}
			if ts[0].value == "return" && len(ts) >= 4 && pyDirectCall(ts[1:]) {
				if b, ok := module.lookup(ts[1].value); ok && len(b.attrs) > 0 {
					module.names[funcName] = pyBinding{attrs: b.attrs}
				}
				funcName = ""
			}
		}
		// Conditional overwrite of module-level constant invalidates it.
		if len(ts) >= 2 && module.names[ts[0].value].hasLiteral {
			if ts[1].value == "=" || (len(ts) > 2 && ts[2].value == "=") {
				module.names[ts[0].value] = pyBinding{}
			}
		}
	})
	flushSettings()
	p.constants.addModule(file, module.names)
}

func (p *pythonRoutes) read(sig *codeSignals, file, src string) {
	if strings.Contains(src, "add_api") || strings.Contains(src, "resource_name") {
		p.readAppBuilder(file, src)
	}
	if (!strings.Contains(src, "@") && !strings.Contains(src, "include_router")) || !rePyRegistration.MatchString(src) {
		p.readConstants(file, src)
		return
	}
	module := &pyScope{names: map[string]pyBinding{}}
	scope := module
	bodyIndent := 0
	var function string
	var mainBlock, nestedDef, decorator bool
	var settingsClass string
	var settingsFields map[string]string
	var settingsInvalid map[string]bool
	var classIndent int
	flushSettings := func() {
		if settingsClass != "" && len(settingsFields) > 0 {
			module.names[settingsClass] = pyBinding{attrs: settingsFields}
		}
		settingsClass = ""
		settingsFields = nil
		settingsInvalid = nil
		classIndent = 0
	}
	type pyPendingRoute struct {
		router     *pyRouter
		index      int
		standalone string
		suppressed bool
		hasModel   bool
	}
	var pendingRoutes []pyPendingRoute
	pythonStatements(src, func(ts []jsToken, indent int) {
		// A conditional or compound write can invalidate a path binding
		// even when the assignment itself is outside our parser's subset.
		target := scope
		if indent == 0 {
			target = module
		}
		if len(ts) >= 2 && target.names[ts[0].value].hasLiteral {
			conditional := indent > 0 && (scope == module || bodyIndent > 0 && indent != bodyIndent)
			if conditional && ts[1].value == "=" || (conditional && ts[1].value == ":") || len(ts) > 2 && ts[2].value == "=" {
				target.names[ts[0].value] = pyBinding{}
			}
		}
		if indent == 0 {
			flushSettings()
			decorated := decorator
			decorator = ts[0].value == "@"
			scope = module
			bodyIndent = 0
			function = ""
			mainBlock = pyMainGuard(ts)
			if mainBlock {
				pendingRoutes = nil
				scope = &pyScope{names: map[string]pyBinding{}, parent: module}
				return
			}
			if cname, ok := pySettingsClassHeader(ts); ok {
				pendingRoutes = nil
				module.shadowFlask(cname)
				settingsClass = cname
				settingsFields = map[string]string{}
				settingsInvalid = map[string]bool{}
				return
			}
			ts, async := pySkipAsync(ts)
			if name, params, returnType, ok := pyDefHeader(ts); ok {
				if len(pendingRoutes) > 0 && len(returnType) > 0 {
					if rt := parsePyType(file, module, returnType); rt != nil {
						for _, pr := range pendingRoutes {
							if pr.suppressed || pr.hasModel {
								continue
							}
							if pr.router != nil {
								if !pr.router.noReturnModel && pr.index >= 0 && pr.index < len(pr.router.routes) {
									pr.router.routes[pr.index].response = rt
								}
							} else if pr.standalone != "" {
								sig.setPyResponseModel(pr.standalone, rt)
							}
						}
					}
				}
				pendingRoutes = nil
				module.shadowFlask(name)
				if !async && !decorated {
					function = name
				}
				// A registration helper can accept the application as a
				// typed parameter and import routers inside the function.
				scope = &pyScope{names: map[string]pyBinding{}, parent: module}
				for _, arg := range params {
					pname, ok := pyParamName(arg)
					if !ok {
						continue
					}
					b := pyBinding{}
					if len(arg) >= 3 && arg[1].value == ":" && arg[2].value == "FastAPI" {
						b.router = &pyRouter{}
						p.roots = append(p.roots, b.router)
					}
					scope.names[pname] = b
				}
				return
			}
			if !decorator {
				pendingRoutes = nil
			}
		} else {
			if settingsClass != "" {
				if classIndent == 0 {
					classIndent = indent
				}
				if indent == classIndent {
					if name, rhs, _, ok := pyAssignRHS(ts); ok {
						if val, valid := module.path(rhs); valid && !settingsInvalid[name] {
							if prev, seen := settingsFields[name]; seen && prev != val {
								delete(settingsFields, name)
								settingsInvalid[name] = true
							} else {
								settingsFields[name] = val
							}
						} else {
							delete(settingsFields, name)
							settingsInvalid[name] = true
						}
					}
				}
				return
			}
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
		if assignName, rhs, _, ok := pyAssignRHS(ts); ok {
			b, _ := scope.lookup(rhs[0].value)
			if (scope == module || mainBlock) && b.factory != nil && pyDirectCall(rhs) {
				scope.names[assignName] = pyBinding{router: b.factory}
			} else {
				scope.names[assignName] = p.assignment(scope, rhs)
			}
			return
		}
		switch {
		case function != "" && ts[0].value == "return":
			if len(ts) == 2 && !ts[1].literal {
				if app := scope.names[ts[1].value].router; app != nil && app.flask {
					module.names[function] = pyBinding{factory: app}
				}
			} else if len(ts) >= 4 && pyDirectCall(ts[1:]) {
				if b, ok := module.lookup(ts[1].value); ok && len(b.attrs) > 0 {
					module.names[function] = pyBinding{attrs: b.attrs}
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
					pyImportStatement(scope, ts)
				}
			} else {
				pyImportStatement(scope, ts)
			}
		case len(ts) < 3:
			return
		case ts[0].value == "class" || ts[0].value == "def":
			scope.shadowFlask(ts[1].value)
		case ts[0].value == "from":
			scope.fromImport(file, ts[1:])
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
			recorded := scope.decorator(sig, file, ts[1], ts[3].value, jsCallParts(ts[5:len(ts)-1]))
			if indent == 0 {
				for _, rec := range recorded {
					pendingRoutes = append(pendingRoutes, pyPendingRoute{
						router:     rec.router,
						index:      rec.index,
						standalone: rec.standalone,
						suppressed: rec.suppressed,
						hasModel:   rec.hasModel,
					})
				}
			}
		}
	})
	flushSettings()
	// A module-level WSGI application can be served without a main block.
	for _, name := range []string{"app", "application"} {
		if app := module.names[name].router; app != nil && app.flask {
			p.roots = append(p.roots, app)
		}
	}
	p.modules.addModule(file, module.names)
	p.constants.addModule(file, module.names)
}

func (p *pythonRoutes) assignment(s *pyScope, ts []jsToken) pyBinding {
	if s.parent != nil && s.flaskConstructor(ts) {
		return pyBinding{router: &pyRouter{flask: true, noReturnModel: true}}
	}
	if len(ts) >= 3 && pyDirectCall(ts) {
		if b, ok := s.lookup(ts[0].value); ok && len(b.attrs) > 0 {
			return pyBinding{attrs: b.attrs}
		}
	}
	if len(ts) >= 3 && ts[len(ts)-1].value == ")" {
		ctor := ts
		for len(ctor) >= 5 && ctor[1].value == "." {
			ctor = ctor[2:]
		}
		kind := ctor[0].value
		app := kind == "FastAPI" || kind == "Flask" || kind == "Blueprint"
		if ctor[1].value == "(" && (app || strings.HasSuffix(kind, "Router")) {
			args := jsCallParts(ctor[2 : len(ctor)-1])
			keyword := "prefix"
			if kind == "Blueprint" {
				keyword = "url_prefix"
			}
			prefix, prefixRef, known := s.prefix(args, keyword)
			if known {
				router := &pyRouter{prefix: prefix, prefixRef: prefixRef, hidden: pyHidden(args), noReturnModel: kind == "Flask" || kind == "Blueprint"}
				// A factory can return a sub-application mounted under an
				// unknown prefix elsewhere. It is not a standalone root.
				if app && s.parent == nil {
					p.roots = append(p.roots, router)
				}
				return pyBinding{router: router}
			}
		}
	}
	if literal, ok := s.path(ts); ok {
		return pyBinding{literal: literal, hasLiteral: true}
	}
	return pyBinding{}
}

type pyDecoratedRoute struct {
	router     *pyRouter
	index      int
	standalone string
	suppressed bool
	hasModel   bool
}

func (s *pyScope) decorator(sig *codeSignals, file string, receiver jsToken, method string, args [][]jsToken) []pyDecoratedRoute {
	b, bound := s.lookup(receiver.value)
	param := "path"
	if b.router != nil && b.router.flask {
		if !knownFlaskMethods(method, args) {
			return nil
		}
		param = "rule"
	}
	raw, known := s.path(pyArg(args, param, true))
	if !known {
		return nil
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
	var respType *pyType
	suppressed, hasModel := false, false
	if b.router == nil || !b.router.noReturnModel {
		if rmArg := pyArg(args, "response_model", false); rmArg != nil {
			if len(rmArg) == 1 && !rmArg[0].literal && !rmArg[0].skipped && rmArg[0].value == "None" {
				suppressed = true
			} else {
				respType = parsePyType(file, s, rmArg)
				hasModel = true
			}
		}
	}
	var out []pyDecoratedRoute
	for _, verb := range methods {
		if !isHTTPMethod(verb) {
			continue
		}
		if b.router != nil {
			idx := len(b.router.routes)
			b.router.routes = append(b.router.routes, pyRoute{verb, raw, file, receiver.line, pyHidden(args), respType})
			out = append(out, pyDecoratedRoute{router: b.router, index: idx, suppressed: suppressed, hasModel: hasModel})
			continue
		}
		// Retain simple Flask and standalone decorator registrations.
		if bound || s.parent != nil || pyHidden(args) {
			continue
		}
		switch receiver.value {
		case "app", "router", "bp", "blueprint", "api":
			sig.addRoute(verb, raw, file, receiver.line)
			if norm := normalizeRoutePath(raw); norm != "" {
				key := verb + " " + norm
				if respType != nil {
					sig.setPyResponseModel(key, respType)
				}
				if receiver.value != "bp" && receiver.value != "blueprint" {
					out = append(out, pyDecoratedRoute{index: -1, standalone: key, suppressed: suppressed, hasModel: hasModel})
				}
			}
		}
	}
	return out
}

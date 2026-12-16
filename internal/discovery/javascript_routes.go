package discovery

import (
	"path"
	"path/filepath"
	"strings"
)

// jsRoutes tracks Express, Fastify, and Hono apps, routers, plugins, and mounts
// across files within a single service, mirroring python_routes.go.
type jsRoutes struct {
	modules      jsModules
	roots        []*jsRouter
	allRouters   []*jsRouter
	hiddenMounts []jsRouteRef // targets of failed/dynamic mounts (never treat as standalone Hono root)
}

type jsModules map[string]map[string]jsRouteRef

type jsRouter struct {
	prefix string
	hono   bool
	routes []jsRoute
	mounts []jsMount
}

type jsRoute struct {
	method, path, file string
	line               int
}

type jsMount struct {
	target jsRouteRef
	prefix string
}

type jsRouteRef struct {
	router *jsRouter
	module string
	name   string
}

type jsRouteKind uint8

const (
	jsBindUnknown jsRouteKind = iota
	jsBindExpressPkg
	jsBindExpressRouterCtor
	jsBindFastifyPkg
	jsBindHonoCtor
	jsBindRouter
	jsBindImport
	jsBindNamespace
	jsBindLiteral
)

type jsRouteBind struct {
	kind      jsRouteKind
	router    *jsRouter
	module    string
	name      string
	namespace bool
	literal   string
}

type jsRouteScope struct {
	parent *jsRouteScope
	names  map[string]jsRouteBind
}

type jsFuncScopeInit struct {
	firstParam  string
	otherParams []string
	router      *jsRouter
}

func (s *jsRouteScope) bind(name string, b jsRouteBind) {
	if s.names == nil {
		s.names = map[string]jsRouteBind{}
	}
	s.names[name] = b
}

func (s *jsRouteScope) lookup(name string) (jsRouteBind, bool) {
	for depth := 0; s != nil && depth < 64; depth++ {
		if b, ok := s.names[name]; ok {
			return b, true
		}
		s = s.parent
	}
	return jsRouteBind{}, false
}

func (j *jsRoutes) newRouter(hono bool) *jsRouter {
	r := &jsRouter{hono: hono}
	j.allRouters = append(j.allRouters, r)
	return r
}

func jsStripExt(p string) string {
	lower := strings.ToLower(p)
	for _, ext := range []string{".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs"} {
		if strings.HasSuffix(lower, ext) {
			return p[:len(p)-len(ext)]
		}
	}
	return p
}

func jsNormalizeModule(file string) string {
	p := path.Clean(filepath.ToSlash(file))
	return jsStripExt(p)
}

func jsResolveRelativeModule(currentFile, spec string) string {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") && spec != "." && spec != ".." {
		return ""
	}
	dir := path.Dir(filepath.ToSlash(currentFile))
	joined := path.Clean(path.Join(dir, spec))
	joined = jsStripExt(joined)
	if joined == "index" {
		return "."
	}
	return strings.TrimSuffix(joined, "/index")
}

func (m *jsModules) addModule(file string, exports map[string]jsRouteRef) {
	if len(exports) == 0 {
		return
	}
	if *m == nil {
		*m = make(jsModules)
	}
	add := func(key string) {
		if _, seen := (*m)[key]; seen {
			(*m)[key] = nil
		} else {
			(*m)[key] = exports
		}
	}
	mod := jsNormalizeModule(file)
	add(mod)
	if mod == "index" {
		add(".")
	} else if trimmed, ok := strings.CutSuffix(mod, "/index"); ok {
		add(trimmed)
	}
}

func (j *jsRoutes) resolveRef(ref jsRouteRef) *jsRouter {
	for depth := 0; depth < 8; depth++ {
		if ref.router != nil {
			return ref.router
		}
		if ref.module == "" || j.modules == nil {
			return nil
		}
		mod := j.modules[ref.module]
		if mod == nil {
			return nil
		}
		next, ok := mod[ref.name]
		if !ok {
			return nil
		}
		ref = next
	}
	return nil
}

func joinRoutePrefix(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return strings.TrimRight(a, "/") + "/" + strings.TrimLeft(b, "/")
}

func (j *jsRoutes) resolve(sig *codeSignals) {
	if len(j.roots) == 0 {
		return
	}
	mounted := map[*jsRouter]bool{}
	for _, r := range j.allRouters {
		for _, m := range r.mounts {
			if target := j.resolveRef(m.target); target != nil {
				mounted[target] = true
			}
		}
	}
	for _, ref := range j.hiddenMounts {
		if target := j.resolveRef(ref); target != nil {
			mounted[target] = true
		}
	}
	active := map[*jsRouter]bool{}
	budget := 16384
	var walk func(*jsRouter, string)
	walk = func(r *jsRouter, prefix string) {
		if r == nil || active[r] || len(active) >= 32 || len(prefix)+len(r.prefix) > 2048 {
			return
		}
		active[r] = true
		defer delete(active, r)
		prefix = joinRoutePrefix(prefix, r.prefix)
		for _, route := range r.routes {
			budget--
			if budget < 0 {
				return
			}
			full := joinRoutePrefix(prefix, route.path)
			if len(full) > 2048 {
				continue
			}
			sig.addRoute(route.method, full, route.file, route.line)
		}
		for _, mount := range r.mounts {
			budget--
			if budget < 0 {
				return
			}
			target := j.resolveRef(mount.target)
			nextPrefix := joinRoutePrefix(prefix, mount.prefix)
			if len(nextPrefix) > 2048 {
				continue
			}
			walk(target, nextPrefix)
		}
	}
	for _, root := range j.roots {
		if root.hono && mounted[root] {
			continue
		}
		walk(root, "")
	}
}

// --- Next.js App Router ---

func isNextJSHTTPMethod(s string) bool {
	switch s {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return true
	}
	return false
}

func isNextJSParamName(name string) bool {
	if len(name) == 0 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if i == 0 {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_') {
				return false
			}
		} else {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
				return false
			}
		}
	}
	return true
}

func isNextJSRouteFile(relPath string) bool {
	if _, ok := nextJSRoutePath(relPath); ok {
		return true
	}
	_, ok := nextJSPagesAPIPath(relPath)
	return ok
}

// Match Next.js Pages Router API files: pages/api/**/*.{ts,tsx,js,jsx,mjs,cjs}
// or src/pages/api/..., excluding underscore-prefixed files/dirs (_app, _document, etc.).
func nextJSPagesAPIPath(relPath string) (string, bool) {
	slash := filepath.ToSlash(relPath)
	base := path.Base(slash)
	lowerBase := strings.ToLower(base)
	var stem string
	for _, ext := range []string{".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs"} {
		if strings.HasSuffix(lowerBase, ext) {
			stem = base[:len(base)-len(ext)]
			break
		}
	}
	if stem == "" {
		return "", false
	}
	dir := path.Dir(slash)
	segs := strings.Split(dir, "/")
	apiIdx := -1
	for i := len(segs) - 1; i >= 1; i-- {
		if segs[i] == "api" && segs[i-1] == "pages" {
			apiIdx = i
			break
		}
	}
	if apiIdx < 0 {
		return "", false
	}
	var rawSegs []string
	for _, seg := range segs[apiIdx+1:] {
		if seg == "" || seg == "." {
			continue
		}
		rawSegs = append(rawSegs, seg)
	}
	if stem != "index" {
		rawSegs = append(rawSegs, stem)
	}
	urlSegs := []string{"api"}
	for _, seg := range rawSegs {
		if strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, "@") || strings.HasPrefix(seg, "(") {
			return "", false
		}
		switch {
		case strings.HasPrefix(seg, "[[...") && strings.HasSuffix(seg, "]]"):
			name := seg[5 : len(seg)-2]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.HasPrefix(seg, "[...") && strings.HasSuffix(seg, "]"):
			name := seg[4 : len(seg)-1]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.HasPrefix(seg, "[") && strings.HasSuffix(seg, "]"):
			name := seg[1 : len(seg)-1]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.ContainsAny(seg, "[]"):
			return "", false
		default:
			urlSegs = append(urlSegs, seg)
		}
	}
	apiPath := normalizeRoutePath("/" + strings.Join(urlSegs, "/"))
	if apiPath == "" {
		return "", false
	}
	return apiPath, true
}

func nextJSRoutePath(relPath string) (string, bool) {
	slash := filepath.ToSlash(relPath)
	switch strings.ToLower(path.Base(slash)) {
	case "route.ts", "route.tsx", "route.js", "route.jsx", "route.mjs", "route.cjs":
	default:
		return "", false
	}
	dir := path.Dir(slash)
	segs := strings.Split(dir, "/")
	appIdx := -1
	for i := len(segs) - 1; i >= 0; i-- {
		if segs[i] == "app" {
			appIdx = i
			break
		}
	}
	if appIdx < 0 {
		return "", false
	}
	var urlSegs []string
	for _, seg := range segs[appIdx+1:] {
		if seg == "" || seg == "." {
			continue
		}
		if strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, "@") {
			return "", false
		}
		if strings.HasPrefix(seg, "(.)") || strings.HasPrefix(seg, "(..)") || strings.HasPrefix(seg, "(...)") {
			return "", false
		}
		if strings.HasPrefix(seg, "(") {
			if !strings.HasSuffix(seg, ")") || len(seg) <= 2 {
				return "", false
			}
			// Parenthesized route group omitted from URL path.
			continue
		}
		switch {
		case strings.HasPrefix(seg, "[[...") && strings.HasSuffix(seg, "]]"):
			name := seg[5 : len(seg)-2]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.HasPrefix(seg, "[...") && strings.HasSuffix(seg, "]"):
			name := seg[4 : len(seg)-1]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.HasPrefix(seg, "[") && strings.HasSuffix(seg, "]"):
			name := seg[1 : len(seg)-1]
			if !isNextJSParamName(name) {
				return "", false
			}
			urlSegs = append(urlSegs, "{"+name+"}")
		case strings.ContainsAny(seg, "[]"):
			return "", false
		default:
			urlSegs = append(urlSegs, seg)
		}
	}
	apiPath := normalizeRoutePath("/" + strings.Join(urlSegs, "/"))
	if apiPath == "" {
		return "", false
	}
	return apiPath, true
}

// analyzeNextJSRoute extracts top-level HTTP method exports from Next.js App
// Router route.{ts,tsx,js,jsx,mjs,cjs} files and Pages Router pages/api/** files.
func analyzeNextJSRoute(sig *codeSignals, relPath string, tokens []jsToken) {
	apiPath, ok := nextJSRoutePath(relPath)
	if !ok {
		if pagesPath, ok := nextJSPagesAPIPath(relPath); ok {
			analyzeNextJSPagesAPIRoute(sig, relPath, pagesPath, tokens)
		}
		return
	}
	braceDepth := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			braceDepth++
			continue
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}
		if braceDepth != 0 || t.value != "export" {
			continue
		}
		rest := tokens[i+1:]
		if len(rest) == 0 {
			continue
		}
		// 1. export [async] function METHOD(
		j := 0
		if !rest[j].literal && !rest[j].skipped && rest[j].value == "async" {
			j++
		}
		if j+2 < len(rest) && startsTokens(rest[j:], "function") &&
			!rest[j+1].literal && !rest[j+1].skipped && isNextJSHTTPMethod(rest[j+1].value) &&
			startsTokens(rest[j+2:], "(") {
			sig.addRoute(rest[j+1].value, apiPath, relPath, rest[j+1].line)
			continue
		}
		// 2. export (const|let) METHOD [: Type] =
		if len(rest) >= 3 && (startsTokens(rest, "const") || startsTokens(rest, "let")) &&
			!rest[1].literal && !rest[1].skipped && isNextJSHTTPMethod(rest[1].value) {
			after := rest[2:]
			if startsTokens(after, ":") {
				after = jsSkipTypeAnnotation(after)
			}
			if startsTokens(after, "=") {
				sig.addRoute(rest[1].value, apiPath, relPath, rest[1].line)
			}
			continue
		}
		// 3. export { ... } [from '...'] (never export type { ... })
		if startsTokens(rest, "{") {
			closeIdx := -1
			limit := min(len(rest), 256)
			for k := 1; k < limit; k++ {
				if rest[k].literal || rest[k].skipped {
					continue
				}
				if rest[k].value == "{" {
					closeIdx = -1
					break
				}
				if rest[k].value == "}" {
					closeIdx = k
					break
				}
			}
			if closeIdx < 0 {
				continue
			}
			for _, part := range jsCallParts(rest[1:closeIdx]) {
				if len(part) >= 2 && startsTokens(part, "type") {
					continue
				}
				switch {
				case len(part) == 1 && !part[0].literal && !part[0].skipped && isNextJSHTTPMethod(part[0].value):
					sig.addRoute(part[0].value, apiPath, relPath, part[0].line)
				case len(part) == 3 && !part[0].literal && !part[0].skipped &&
					startsTokens(part[1:], "as") && !part[2].literal && !part[2].skipped && isNextJSHTTPMethod(part[2].value):
					sig.addRoute(part[2].value, apiPath, relPath, part[2].line)
				}
			}
			i += 1 + closeIdx
		}
	}
}

func analyzeNextJSPagesAPIRoute(sig *codeSignals, relPath, apiPath string, tokens []jsToken) {
	defaultLine := 0
	reqNames := map[string]bool{"req": true, "request": true}
	braceDepth := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			braceDepth++
			continue
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}
		if braceDepth != 0 {
			continue
		}
		if t.value == "export" && i+1 < len(tokens) && startsTokens(tokens[i+1:], "default") {
			if i+2 < len(tokens) && startsTokens(tokens[i+2:], "type") {
				continue
			}
			defaultLine = t.line
			// Extract first parameter name if `export default [async] function [name](param, ...)`
			// or `export default [async] (param, ...) =>`.
			j := i + 2
			if j < len(tokens) && startsTokens(tokens[j:], "async") {
				j++
			}
			if j < len(tokens) && startsTokens(tokens[j:], "function") {
				j++
				if j < len(tokens) && !tokens[j].literal && !tokens[j].skipped && jsName.MatchString(tokens[j].value) {
					j++
				}
			}
			if j < len(tokens) && startsTokens(tokens[j:], "(") {
				if args, _ := jsArguments(tokens[j:]); len(args) > 0 && !args[0].literal && !args[0].skipped && jsName.MatchString(args[0].value) {
					reqNames[args[0].value] = true
				}
			}
			break
		}
		if t.value == "module" && i+3 < len(tokens) && startsTokens(tokens[i:], "module", ".", "exports", "=") {
			defaultLine = t.line
			break
		}
	}
	if defaultLine == 0 {
		return
	}
	// Also capture first param of a top-level `const handler = [async] (req, res) =>` or `function handler(req, res)`
	for i := 0; i+3 < len(tokens); i++ {
		if startsTokens(tokens[i:], "function") && !tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) && startsTokens(tokens[i+2:], "(") {
			if args, _ := jsArguments(tokens[i+2:]); len(args) > 0 && !args[0].literal && !args[0].skipped && jsName.MatchString(args[0].value) {
				reqNames[args[0].value] = true
			}
		}
	}

	isReqMethod := func(ts []jsToken) bool {
		return len(ts) >= 3 && !ts[0].literal && !ts[0].skipped && reqNames[ts[0].value] && startsTokens(ts[1:], ".", "method")
	}

	methods := map[string]bool{}
	match := jsMatchDelims(tokens)
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		// 1. switch (req.method) { case 'POST': ... }
		if t.value == "switch" && i+5 < len(tokens) && startsTokens(tokens[i+1:], "(") {
			closeP := match[i+1]
			if closeP == i+5 && isReqMethod(tokens[i+2:closeP]) && closeP+1 < len(tokens) && startsTokens(tokens[closeP+1:], "{") {
				closeB := match[closeP+1]
				if closeB > closeP+1 {
					depth := 0
					for k := closeP + 2; k < closeB; k++ {
						if tokens[k].literal || tokens[k].skipped {
							continue
						}
						switch tokens[k].value {
						case "{":
							depth++
						case "}":
							depth = max(0, depth-1)
						case "case":
							if depth == 0 && k+2 < closeB && tokens[k+1].literal && startsTokens(tokens[k+2:], ":") {
								m := strings.ToUpper(tokens[k+1].value)
								if isNextJSHTTPMethod(m) {
									methods[m] = true
								}
							}
						}
					}
				}
			}
		}
		// 2. req.method === 'POST' / == / !== / !=
		if isReqMethod(tokens[i:]) && i+5 < len(tokens) {
			opStart := i + 3
			var litIdx int
			switch {
			case startsTokens(tokens[opStart:], "=", "=", "=") || startsTokens(tokens[opStart:], "!", "=", "="):
				litIdx = opStart + 3
			case startsTokens(tokens[opStart:], "=", "=") || startsTokens(tokens[opStart:], "!", "="):
				litIdx = opStart + 2
			}
			if litIdx > 0 && litIdx < len(tokens) && tokens[litIdx].literal {
				m := strings.ToUpper(tokens[litIdx].value)
				if isNextJSHTTPMethod(m) {
					methods[m] = true
				}
			}
		}
		// 3. 'POST' === req.method / !== req.method
		if i+5 < len(tokens) && tokens[i+1].literal == false {
			// Checked when tokens[i] is the operator after a string literal: handled via literal check below.
		}
		// 4. ['GET', 'POST'].includes(req.method)
		if t.value == "[" && match[i] > i {
			closeArr := match[i]
			if closeArr+7 < len(tokens) && startsTokens(tokens[closeArr+1:], ".", "includes", "(") &&
				isReqMethod(tokens[closeArr+4:]) && startsTokens(tokens[closeArr+7:], ")") {
				var arrMethods []string
				valid := true
				for _, part := range jsCallParts(tokens[i+1 : closeArr]) {
					if len(part) != 1 || !part[0].literal {
						valid = false
						break
					}
					m := strings.ToUpper(part[0].value)
					if !isNextJSHTTPMethod(m) {
						valid = false
						break
					}
					arrMethods = append(arrMethods, m)
				}
				if valid {
					for _, m := range arrMethods {
						methods[m] = true
					}
				}
			}
		}
	}
	// Reversed comparison: 'POST' === req.method / 'POST' !== req.method
	for i := 0; i+5 < len(tokens); i++ {
		if !tokens[i].literal {
			continue
		}
		m := strings.ToUpper(tokens[i].value)
		if !isNextJSHTTPMethod(m) {
			continue
		}
		var rhsIdx int
		switch {
		case startsTokens(tokens[i+1:], "=", "=", "=") || startsTokens(tokens[i+1:], "!", "=", "="):
			rhsIdx = i + 4
		case startsTokens(tokens[i+1:], "=", "=") || startsTokens(tokens[i+1:], "!", "="):
			rhsIdx = i + 3
		}
		if rhsIdx > 0 && rhsIdx+2 < len(tokens) && isReqMethod(tokens[rhsIdx:]) {
			methods[m] = true
		}
	}
	if len(methods) == 0 {
		sig.addRoute("GET", apiPath, relPath, defaultLine)
		return
	}
	for _, m := range sortedKeys(methods) {
		sig.addRoute(m, apiPath, relPath, defaultLine)
	}
}

// --- Express / Fastify / Hono Sub-Router Analysis ---

func jsMatchDelims(tokens []jsToken) []int {
	match := make([]int, len(tokens))
	for i := range match {
		match[i] = -1
	}
	type entry struct {
		idx int
		val byte
	}
	var stack []entry
	for i, t := range tokens {
		if t.literal || t.skipped || len(t.value) != 1 {
			continue
		}
		switch t.value[0] {
		case '(', '{', '[':
			stack = append(stack, entry{idx: i, val: t.value[0]})
		case ')', '}', ']':
			var want byte
			switch t.value[0] {
			case ')':
				want = '('
			case '}':
				want = '{'
			case ']':
				want = '['
			}
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k].val == want {
					match[stack[k].idx] = i
					stack = stack[:k]
					break
				}
			}
		}
	}
	return match
}

// Split tokens[start:end] on top-level commas, jumping balanced delimiters in O(1).
func jsSplitArgs(tokens []jsToken, match []int, start, end int) [][2]int {
	var parts [][2]int
	partStart := start
	for i := start; i < end; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "(", "{", "[":
			if closeIdx := match[i]; closeIdx > i && closeIdx < end {
				i = closeIdx
			}
		case ",":
			parts = append(parts, [2]int{partStart, i})
			partStart = i + 1
		}
	}
	if partStart < end {
		parts = append(parts, [2]int{partStart, end})
	}
	return parts
}

func isConventionalJSRouter(name string) bool {
	switch name {
	case "app", "router", "server", "fastify", "hono", "api":
		return true
	}
	return false
}

func jsHasSpread(parts [][2]int, tokens []jsToken) bool {
	for _, span := range parts {
		if span[1]-span[0] >= 3 && startsTokens(tokens[span[0]:span[1]], ".", ".", ".") {
			return true
		}
	}
	return false
}

// Resolve a static route path or mount prefix expression (string literal,
// const identifier, template with known const prefix, or simple `+` chain).
func (s *jsRouteScope) staticPath(expr []jsToken) (string, bool) {
	if len(expr) == 0 || len(expr) > 32 {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(expr); {
		t := expr[i]
		if i > 0 {
			if t.literal || t.skipped || t.value != "+" || i+1 >= len(expr) {
				return "", false
			}
			i++
			t = expr[i]
		}
		switch {
		case t.literal:
			v := t.value
			if strings.HasPrefix(v, "{=") {
				name, suffix, ok := strings.Cut(v[2:], "}")
				if !ok {
					return "", false
				}
				bind, found := s.lookup(name)
				if !found || bind.kind != jsBindLiteral {
					return "", false
				}
				v = bind.literal + suffix
			}
			b.WriteString(v)
		case !t.skipped && jsName.MatchString(t.value):
			bind, found := s.lookup(t.value)
			if !found || bind.kind != jsBindLiteral {
				return "", false
			}
			b.WriteString(bind.literal)
		default:
			return "", false
		}
		i++
	}
	val := b.String()
	if len(val) > 2048 || strings.Contains(val, "{}") || strings.Contains(val, "{@") || strings.Contains(val, "{=") ||
		strings.ContainsAny(val, "?#\\") || strings.Contains(val, "//") {
		return "", false
	}
	for _, r := range val {
		if r <= ' ' || r == '\x7f' {
			return "", false
		}
	}
	if val != "" && !strings.HasPrefix(val, "/") {
		return "", false
	}
	return val, true
}

func (s *jsRouteScope) resolveTarget(file string, expr []jsToken) (jsRouteRef, bool) {
	if len(expr) == 0 {
		return jsRouteRef{}, false
	}
	if len(expr) == 1 && !expr[0].literal && !expr[0].skipped && jsName.MatchString(expr[0].value) {
		b, ok := s.lookup(expr[0].value)
		if !ok {
			return jsRouteRef{}, false
		}
		if b.kind == jsBindRouter && b.router != nil {
			return jsRouteRef{router: b.router}, true
		}
		if b.kind == jsBindImport && b.module != "" && b.name != "" {
			return jsRouteRef{module: b.module, name: b.name}, true
		}
		return jsRouteRef{}, false
	}
	if len(expr) == 3 && !expr[0].literal && !expr[0].skipped && startsTokens(expr[1:], ".") &&
		!expr[2].literal && !expr[2].skipped && jsName.MatchString(expr[2].value) {
		b, ok := s.lookup(expr[0].value)
		if ok && b.namespace && b.module != "" {
			return jsRouteRef{module: b.module, name: expr[2].value}, true
		}
		return jsRouteRef{}, false
	}
	// Inline require('./rel') or require('./rel').prop
	if len(expr) >= 4 && startsTokens(expr, "require", "(") && expr[2].literal && startsTokens(expr[3:], ")") {
		mod := jsResolveRelativeModule(file, expr[2].value)
		if mod == "" {
			return jsRouteRef{}, false
		}
		if len(expr) == 4 {
			return jsRouteRef{module: mod, name: "default"}, true
		}
		if len(expr) == 6 && startsTokens(expr[4:], ".") && !expr[5].literal && !expr[5].skipped && jsName.MatchString(expr[5].value) {
			return jsRouteRef{module: mod, name: expr[5].value}, true
		}
	}
	return jsRouteRef{}, false
}

// Parse Fastify register options `{ prefix: '/v1' }`. Fails closed on
// non-object options, spreads, computed keys, or dynamic prefix values.
func (s *jsRouteScope) fastifyRegisterPrefix(tokens []jsToken, match []int, start, end int) (string, bool) {
	if end-start < 2 || !startsTokens(tokens[start:], "{") || match[start] != end-1 {
		return "", false
	}
	prefix := ""
	seenPrefix := false
	for _, span := range jsSplitArgs(tokens, match, start+1, end-1) {
		field := tokens[span[0]:span[1]]
		if len(field) == 0 || field[0].literal || field[0].skipped || !jsName.MatchString(field[0].value) ||
			len(field) > 1 && !startsTokens(field[1:], ":") {
			return "", false
		}
		if field[0].value == "prefix" {
			if seenPrefix {
				return "", false
			}
			seenPrefix = true
			expr := field[:1]
			if len(field) > 1 {
				expr = field[2:]
			}
			p, ok := s.staticPath(expr)
			if !ok {
				return "", false
			}
			prefix = p
		}
	}
	return prefix, true
}

func jsExtractFuncParams(tokens []jsToken, match []int, openParen int) (first string, others []string, closeParen int, ok bool) {
	if openParen >= len(tokens) || !startsTokens(tokens[openParen:], "(") {
		return "", nil, -1, false
	}
	closeParen = match[openParen]
	if closeParen < 0 {
		return "", nil, -1, false
	}
	parts := jsSplitArgs(tokens, match, openParen+1, closeParen)
	for idx, span := range parts {
		part := tokens[span[0]:span[1]]
		if len(part) == 0 {
			continue
		}
		if len(part) >= 4 && startsTokens(part, ".", ".", ".") {
			part = part[3:]
		}
		if len(part) == 0 || part[0].literal || part[0].skipped || !jsName.MatchString(part[0].value) {
			continue
		}
		if idx == 0 {
			first = part[0].value
		} else {
			others = append(others, part[0].value)
		}
	}
	return first, others, closeParen, true
}

// Parse `[async] function [name](params...) [: RetType] {` or
// `[async] (params...) [: RetType] => {` or `[async] param => {`
// starting at start and returning the opening `{` index and param names.
func jsParsePluginFunc(tokens []jsToken, match []int, start, limit int) (first string, others []string, braceIdx int, ok bool) {
	pos := start
	if pos < limit && startsTokens(tokens[pos:], "async") {
		pos++
	}
	if pos >= limit {
		return "", nil, -1, false
	}
	// Function expression / declaration: function [name](params) [: RetType] {
	if startsTokens(tokens[pos:], "function") {
		pos++
		if pos < limit && !tokens[pos].literal && !tokens[pos].skipped && jsName.MatchString(tokens[pos].value) {
			pos++
		}
		if pos < limit && startsTokens(tokens[pos:], "<") {
			if _, _, next, ok := jsSkipAngleGroup(tokens, pos, limit); ok {
				pos = next
			}
		}
		f, o, closeP, valid := jsExtractFuncParams(tokens, match, pos)
		if !valid || closeP >= limit {
			return "", nil, -1, false
		}
		after := closeP + 1
		if after < limit && startsTokens(tokens[after:], ":") {
			rem := jsSkipTypeAnnotation(tokens[after:limit])
			if rem == nil {
				return "", nil, -1, false
			}
			after = limit - len(rem)
		}
		if after < limit && startsTokens(tokens[after:], "{") && match[after] > after {
			return f, o, after, true
		}
		return "", nil, -1, false
	}
	// Arrow with single bare param: param => {
	if pos+3 < limit && !tokens[pos].literal && !tokens[pos].skipped && jsName.MatchString(tokens[pos].value) &&
		startsTokens(tokens[pos+1:], "=", ">", "{") && match[pos+3] > pos+3 {
		return tokens[pos].value, nil, pos + 3, true
	}
	// Arrow with parens: [<T>](params) [: RetType] => {
	if startsTokens(tokens[pos:], "<") {
		if _, _, next, ok := jsSkipAngleGroup(tokens, pos, limit); ok {
			pos = next
		}
	}
	if pos < limit && startsTokens(tokens[pos:], "(") {
		f, o, closeP, valid := jsExtractFuncParams(tokens, match, pos)
		if !valid || closeP >= limit {
			return "", nil, -1, false
		}
		after := closeP + 1
		if after < limit && startsTokens(tokens[after:], ":") {
			rem := jsSkipTypeAnnotation(tokens[after:limit])
			if rem == nil {
				return "", nil, -1, false
			}
			after = limit - len(rem)
		}
		if after+2 < limit && startsTokens(tokens[after:], "=", ">", "{") && match[after+2] > after+2 {
			return f, o, after + 2, true
		}
	}
	return "", nil, -1, false
}

func jsSkipAngleGroup(tokens []jsToken, start, limit int) (int, int, int, bool) {
	if start >= limit || !startsTokens(tokens[start:], "<") {
		return 0, 0, start, false
	}
	depth := 1
	end := min(limit, start+128)
	for pos := start + 1; pos < end; pos++ {
		if tokens[pos].literal || tokens[pos].skipped {
			continue
		}
		switch tokens[pos].value {
		case "<":
			depth++
		case ">":
			if pos > start+1 && startsTokens(tokens[pos-1:], "=", ">") {
				continue
			}
			depth--
			if depth == 0 {
				return start + 1, pos, pos + 1, true
			}
		}
	}
	return 0, 0, start, false
}

// Parse a call's opening `(` (skipping optional TS generic `<...>`), returning
// the open paren index and matching close paren index in O(1).
func jsCallDelim(tokens []jsToken, match []int, start int) (openParen, closeParen int, ok bool) {
	pos := start
	if pos < len(tokens) && startsTokens(tokens[pos:], "<") {
		_, _, next, valid := jsSkipAngleGroup(tokens, pos, len(tokens))
		if !valid {
			return -1, -1, false
		}
		pos = next
	}
	if pos >= len(tokens) || !startsTokens(tokens[pos:], "(") {
		return -1, -1, false
	}
	c := match[pos]
	if c < 0 {
		return -1, -1, false
	}
	return pos, c, true
}

func (j *jsRoutes) parseRouterConstructor(scope *jsRouteScope, tokens []jsToken, match []int, start int) (router *jsRouter, isRoot bool, endIdx int, ok bool) {
	if start >= len(tokens) || tokens[start].literal || tokens[start].skipped {
		return nil, false, start, false
	}
	// new Hono(...) [.basePath('/api')]
	if startsTokens(tokens[start:], "new") && start+2 < len(tokens) &&
		!tokens[start+1].literal && !tokens[start+1].skipped && jsName.MatchString(tokens[start+1].value) {
		ctor := tokens[start+1].value
		b, bound := scope.lookup(ctor)
		if b.kind == jsBindHonoCtor || (!bound && ctor == "Hono") {
			_, closeP, valid := jsCallDelim(tokens, match, start+2)
			if !valid {
				return nil, false, start, false
			}
			end := closeP + 1
			prefix := ""
			if end+2 < len(tokens) && startsTokens(tokens[end:], ".", "basePath") {
				bpOpen, bpClose, bpOK := jsCallDelim(tokens, match, end+2)
				if !bpOK {
					return nil, false, start, false
				}
				bpParts := jsSplitArgs(tokens, match, bpOpen+1, bpClose)
				if len(bpParts) != 1 {
					return nil, false, start, false
				}
				p, pOK := scope.staticPath(tokens[bpParts[0][0]:bpParts[0][1]])
				if !pOK {
					return nil, false, start, false
				}
				prefix = p
				end = bpClose + 1
			}
			if end < len(tokens) && startsTokens(tokens[end:], ".") {
				return nil, false, start, false
			}
			r := j.newRouter(true)
			r.prefix = prefix
			return r, true, end, true
		}
		return nil, false, start, false
	}

	head := tokens[start].value
	b, bound := scope.lookup(head)

	// express.Router(...)
	if start+3 < len(tokens) && startsTokens(tokens[start+1:], ".", "Router") &&
		(b.kind == jsBindExpressPkg || (!bound && head == "express")) {
		_, closeP, valid := jsCallDelim(tokens, match, start+3)
		if !valid || (closeP+1 < len(tokens) && startsTokens(tokens[closeP+1:], ".")) {
			return nil, false, start, false
		}
		return j.newRouter(false), false, closeP + 1, true
	}

	// existingHono.basePath('/v1')
	if start+3 < len(tokens) && b.kind == jsBindRouter && b.router != nil && b.router.hono &&
		startsTokens(tokens[start+1:], ".", "basePath") {
		bpOpen, bpClose, bpOK := jsCallDelim(tokens, match, start+3)
		if !bpOK || (bpClose+1 < len(tokens) && startsTokens(tokens[bpClose+1:], ".")) {
			return nil, false, start, false
		}
		bpParts := jsSplitArgs(tokens, match, bpOpen+1, bpClose)
		if len(bpParts) != 1 {
			return nil, false, start, false
		}
		p, pOK := scope.staticPath(tokens[bpParts[0][0]:bpParts[0][1]])
		if !pOK {
			return nil, false, start, false
		}
		child := j.newRouter(true)
		b.router.mounts = append(b.router.mounts, jsMount{target: jsRouteRef{router: child}, prefix: p})
		return child, false, bpClose + 1, true
	}

	// express(...), fastify(...), Fastify(...), imported Router(...)
	isExpress := b.kind == jsBindExpressPkg || (!bound && head == "express")
	isFastify := b.kind == jsBindFastifyPkg || (!bound && (head == "fastify" || head == "Fastify"))
	isRouterCtor := b.kind == jsBindExpressRouterCtor
	if isExpress || isFastify || isRouterCtor {
		_, closeP, valid := jsCallDelim(tokens, match, start+1)
		if !valid || (closeP+1 < len(tokens) && startsTokens(tokens[closeP+1:], ".")) {
			return nil, false, start, false
		}
		return j.newRouter(false), isExpress || isFastify, closeP + 1, true
	}
	return nil, false, start, false
}

func jsParseESMImport(file string, scope *jsRouteScope, tokens []jsToken, match []int, start int) int {
	// Skip `import type ...`
	if start+1 < len(tokens) && startsTokens(tokens[start+1:], "type") {
		return start
	}
	limit := min(len(tokens), start+128)
	fromIdx := -1
	for k := start + 1; k < limit; k++ {
		if tokens[k].literal || tokens[k].skipped {
			continue
		}
		if tokens[k].value == ";" {
			return start
		}
		if tokens[k].value == "from" && k+1 < len(tokens) && tokens[k+1].literal {
			fromIdx = k
			break
		}
	}
	if fromIdx < 0 {
		return start
	}
	spec := tokens[fromIdx+1].value
	relMod := jsResolveRelativeModule(file, spec)
	clause := tokens[start+1 : fromIdx]

	bindDefault := func(local string) {
		switch {
		case spec == "express":
			scope.bind(local, jsRouteBind{kind: jsBindExpressPkg})
		case spec == "fastify":
			scope.bind(local, jsRouteBind{kind: jsBindFastifyPkg})
		case relMod != "":
			scope.bind(local, jsRouteBind{kind: jsBindImport, module: relMod, name: "default"})
		default:
			scope.bind(local, jsRouteBind{kind: jsBindUnknown})
		}
	}
	bindNamed := func(orig, local string) {
		switch {
		case spec == "express" && orig == "Router":
			scope.bind(local, jsRouteBind{kind: jsBindExpressRouterCtor})
		case spec == "hono" && orig == "Hono":
			scope.bind(local, jsRouteBind{kind: jsBindHonoCtor})
		case relMod != "":
			scope.bind(local, jsRouteBind{kind: jsBindImport, module: relMod, name: orig})
		default:
			scope.bind(local, jsRouteBind{kind: jsBindUnknown})
		}
	}

	pos := 0
	// Optional default import: `import foo ...`
	if pos < len(clause) && !clause[pos].literal && !clause[pos].skipped && jsName.MatchString(clause[pos].value) {
		bindDefault(clause[pos].value)
		pos++
		if pos < len(clause) && startsTokens(clause[pos:], ",") {
			pos++
		}
	}
	// Namespace import: `* as ns`
	if pos+2 < len(clause) && startsTokens(clause[pos:], "*", "as") &&
		!clause[pos+2].literal && !clause[pos+2].skipped && jsName.MatchString(clause[pos+2].value) {
		if relMod != "" {
			scope.bind(clause[pos+2].value, jsRouteBind{kind: jsBindNamespace, module: relMod, namespace: true})
		} else {
			scope.bind(clause[pos+2].value, jsRouteBind{kind: jsBindUnknown})
		}
		return fromIdx + 1
	}
	// Named imports: `{ a, b as c }`
	if pos < len(clause) && startsTokens(clause[pos:], "{") {
		openGlobal := start + 1 + pos
		closeGlobal := match[openGlobal]
		if closeGlobal > openGlobal && closeGlobal < fromIdx {
			for _, span := range jsSplitArgs(tokens, match, openGlobal+1, closeGlobal) {
				part := tokens[span[0]:span[1]]
				if len(part) >= 2 && startsTokens(part, "type") {
					continue
				}
				if len(part) == 1 && !part[0].literal && !part[0].skipped && jsName.MatchString(part[0].value) {
					bindNamed(part[0].value, part[0].value)
				} else if len(part) == 3 && !part[0].literal && !part[0].skipped && startsTokens(part[1:], "as") &&
					!part[2].literal && !part[2].skipped && jsName.MatchString(part[2].value) {
					bindNamed(part[0].value, part[2].value)
				}
			}
		}
	}
	return fromIdx + 1
}

// Find end of a simple initializer expression (excluding function/arrow bodies
// handled separately). Stops at `;`, `}`, or newline when not continuing `+`.
func jsInitExprEnd(tokens []jsToken, match []int, start int) int {
	limit := min(len(tokens), start+64)
	for k := start; k < limit; k++ {
		if k > start && tokens[k].line > tokens[k-1].line &&
			(tokens[k].literal || tokens[k].skipped || tokens[k].value != "+") &&
			(tokens[k-1].literal || tokens[k-1].skipped || tokens[k-1].value != "+") {
			return k
		}
		if tokens[k].literal || tokens[k].skipped {
			continue
		}
		switch tokens[k].value {
		case ";", "}", ",":
			return k
		case "(", "{", "[":
			if c := match[k]; c > k && c < limit {
				k = c
			}
		}
	}
	return limit
}

func (j *jsRoutes) read(sig *codeSignals, file string, tokens []jsToken) {
	if len(tokens) == 0 {
		return
	}
	match := jsMatchDelims(tokens)
	module := &jsRouteScope{names: map[string]jsRouteBind{}}
	scope := module
	exports := map[string]jsRouteRef{}
	deferredExports := map[string]string{} // exportedName -> localName in module
	pendingFuncScope := map[int]jsFuncScopeInit{}

	bindRequire := func(targetScope *jsRouteScope, local, spec, prop string) {
		relMod := jsResolveRelativeModule(file, spec)
		switch {
		case spec == "express" && prop == "":
			targetScope.bind(local, jsRouteBind{kind: jsBindExpressPkg})
		case spec == "express" && prop == "Router":
			targetScope.bind(local, jsRouteBind{kind: jsBindExpressRouterCtor})
		case spec == "fastify" && prop == "":
			targetScope.bind(local, jsRouteBind{kind: jsBindFastifyPkg})
		case spec == "hono" && prop == "Hono":
			targetScope.bind(local, jsRouteBind{kind: jsBindHonoCtor})
		case relMod != "":
			if prop == "" {
				targetScope.bind(local, jsRouteBind{kind: jsBindImport, module: relMod, name: "default", namespace: true})
			} else {
				targetScope.bind(local, jsRouteBind{kind: jsBindImport, module: relMod, name: prop})
			}
		default:
			targetScope.bind(local, jsRouteBind{kind: jsBindUnknown})
		}
	}

	ensureConventionalRoot := func(name string) *jsRouter {
		r := j.newRouter(name == "hono")
		j.roots = append(j.roots, r)
		module.bind(name, jsRouteBind{kind: jsBindRouter, router: r})
		return r
	}

	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			scope = &jsRouteScope{parent: scope}
			if init, ok := pendingFuncScope[i]; ok {
				delete(pendingFuncScope, i)
				if init.firstParam != "" && init.router != nil {
					scope.bind(init.firstParam, jsRouteBind{kind: jsBindRouter, router: init.router})
				}
				for _, p := range init.otherParams {
					scope.bind(p, jsRouteBind{kind: jsBindUnknown})
				}
			} else {
				jsRouteShadowParams(scope, tokens[:i])
			}
			continue
		case "}":
			if scope.parent != nil {
				scope = scope.parent
			}
			continue
		case "import":
			i = jsParseESMImport(file, scope, tokens, match, i)
			continue
		case "export":
			if scope != module {
				continue
			}
			rest := tokens[i+1:]
			if len(rest) == 0 || startsTokens(rest, "type") {
				continue
			}
			// export default ...
			if startsTokens(rest, "default") {
				rhsIdx := i + 2
				if rhsIdx >= len(tokens) {
					continue
				}
				// export default [async] function [name](...) { ... } or arrow
				if first, others, braceIdx, ok := jsParsePluginFunc(tokens, match, rhsIdx, len(tokens)); ok {
					r := j.newRouter(false)
					pendingFuncScope[braceIdx] = jsFuncScopeInit{firstParam: first, otherParams: others, router: r}
					exports["default"] = jsRouteRef{router: r}
					// Also bind named default function if present.
					fnPos := rhsIdx
					if startsTokens(tokens[fnPos:], "async") {
						fnPos++
					}
					if fnPos+1 < len(tokens) && startsTokens(tokens[fnPos:], "function") &&
						!tokens[fnPos+1].literal && !tokens[fnPos+1].skipped && jsName.MatchString(tokens[fnPos+1].value) {
						module.bind(tokens[fnPos+1].value, jsRouteBind{kind: jsBindRouter, router: r})
					}
					i = braceIdx - 1
					continue
				}
				// export default ident
				if !tokens[rhsIdx].literal && !tokens[rhsIdx].skipped && jsName.MatchString(tokens[rhsIdx].value) && jsEnd(tokens[rhsIdx:]) {
					deferredExports["default"] = tokens[rhsIdx].value
					continue
				}
				continue
			}
			// export { ... } [from '...']
			if startsTokens(rest, "{") {
				openGlobal := i + 1
				closeGlobal := match[openGlobal]
				if closeGlobal > openGlobal {
					relMod := ""
					if closeGlobal+2 < len(tokens) && startsTokens(tokens[closeGlobal+1:], "from") && tokens[closeGlobal+2].literal {
						relMod = jsResolveRelativeModule(file, tokens[closeGlobal+2].value)
					}
					for _, span := range jsSplitArgs(tokens, match, openGlobal+1, closeGlobal) {
						part := tokens[span[0]:span[1]]
						if len(part) >= 2 && startsTokens(part, "type") {
							continue
						}
						orig, expName := "", ""
						if len(part) == 1 && !part[0].literal && !part[0].skipped && jsName.MatchString(part[0].value) {
							orig, expName = part[0].value, part[0].value
						} else if len(part) == 3 && !part[0].literal && !part[0].skipped && startsTokens(part[1:], "as") &&
							!part[2].literal && !part[2].skipped && jsName.MatchString(part[2].value) {
							orig, expName = part[0].value, part[2].value
						}
						if orig == "" {
							continue
						}
						if relMod != "" {
							exports[expName] = jsRouteRef{module: relMod, name: orig}
						} else if closeGlobal+1 >= len(tokens) || !startsTokens(tokens[closeGlobal+1:], "from") {
							deferredExports[expName] = orig
						}
					}
					i = closeGlobal
					continue
				}
			}
			// export (const|let|var) name ... or export [async] function name ...
			if len(rest) >= 2 && (startsTokens(rest, "const") || startsTokens(rest, "let") || startsTokens(rest, "var")) &&
				!rest[1].literal && !rest[1].skipped && jsName.MatchString(rest[1].value) {
				deferredExports[rest[1].value] = rest[1].value
			} else {
				fnIdx := 0
				if startsTokens(rest, "async") {
					fnIdx++
				}
				if fnIdx+1 < len(rest) && startsTokens(rest[fnIdx:], "function") &&
					!rest[fnIdx+1].literal && !rest[fnIdx+1].skipped && jsName.MatchString(rest[fnIdx+1].value) {
					deferredExports[rest[fnIdx+1].value] = rest[fnIdx+1].value
				}
			}
			continue
		case "module":
			// module.exports = ... or module.exports.foo = ...
			if scope != module {
				continue
			}
			if i+3 < len(tokens) && startsTokens(tokens[i:], "module", ".", "exports", "=") {
				i = j.parseCJSExportRHS(file, module, tokens, match, i+4, "default", exports, deferredExports, pendingFuncScope)
				continue
			}
			if i+5 < len(tokens) && startsTokens(tokens[i:], "module", ".", "exports", ".") &&
				!tokens[i+4].literal && !tokens[i+4].skipped && jsName.MatchString(tokens[i+4].value) &&
				startsTokens(tokens[i+5:], "=") {
				i = j.parseCJSExportRHS(file, module, tokens, match, i+6, tokens[i+4].value, exports, deferredExports, pendingFuncScope)
				continue
			}
		case "exports":
			// exports.foo = ...
			if scope != module || (i > 0 && startsTokens(tokens[i-1:], ".")) {
				continue
			}
			if i+3 < len(tokens) && startsTokens(tokens[i:], "exports", ".") &&
				!tokens[i+2].literal && !tokens[i+2].skipped && jsName.MatchString(tokens[i+2].value) &&
				startsTokens(tokens[i+3:], "=") {
				i = j.parseCJSExportRHS(file, module, tokens, match, i+4, tokens[i+2].value, exports, deferredExports, pendingFuncScope)
				continue
			}
		case "function":
			if i+2 < len(tokens) && !tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) {
				fnName := tokens[i+1].value
				if first, others, braceIdx, ok := jsParsePluginFunc(tokens, match, i, len(tokens)); ok {
					r := j.newRouter(false)
					scope.bind(fnName, jsRouteBind{kind: jsBindRouter, router: r})
					pendingFuncScope[braceIdx] = jsFuncScopeInit{firstParam: first, otherParams: others, router: r}
					i = braceIdx - 1
					continue
				}
			}
			continue
		case "const", "let", "var":
			isConst := t.value == "const"
			// Destructured CJS require: const { Router, Hono: H } = require('...')
			if i+1 < len(tokens) && startsTokens(tokens[i+1:], "{") {
				openObj := i + 1
				closeObj := match[openObj]
				if closeObj > openObj && closeObj+5 < len(tokens) &&
					startsTokens(tokens[closeObj+1:], "=", "require", "(") &&
					tokens[closeObj+4].literal && startsTokens(tokens[closeObj+5:], ")") {
					spec := tokens[closeObj+4].value
					for _, span := range jsSplitArgs(tokens, match, openObj+1, closeObj) {
						part := tokens[span[0]:span[1]]
						if len(part) == 1 && !part[0].literal && !part[0].skipped && jsName.MatchString(part[0].value) {
							bindRequire(scope, part[0].value, spec, part[0].value)
						} else if len(part) == 3 && !part[0].literal && !part[0].skipped && startsTokens(part[1:], ":") &&
							!part[2].literal && !part[2].skipped && jsName.MatchString(part[2].value) {
							bindRequire(scope, part[2].value, spec, part[0].value)
						}
					}
					i = closeObj + 5
					continue
				}
				continue
			}
			if i+3 >= len(tokens) || tokens[i+1].literal || tokens[i+1].skipped || !jsName.MatchString(tokens[i+1].value) {
				continue
			}
			name := tokens[i+1].value
			scope.bind(name, jsRouteBind{kind: jsBindUnknown})
			pos := i + 2
			if pos < len(tokens) && startsTokens(tokens[pos:], ":") {
				rem := jsSkipTypeAnnotation(tokens[pos:])
				if rem == nil {
					continue
				}
				pos = len(tokens) - len(rem)
			}
			if pos+1 >= len(tokens) || !startsTokens(tokens[pos:], "=") {
				continue
			}
			rhs := pos + 1
			// 1. require('...') [.prop]
			if rhs+3 < len(tokens) && startsTokens(tokens[rhs:], "require", "(") &&
				tokens[rhs+2].literal && startsTokens(tokens[rhs+3:], ")") {
				spec := tokens[rhs+2].value
				prop := ""
				end := rhs + 3
				if end+2 < len(tokens) && startsTokens(tokens[end+1:], ".") &&
					!tokens[end+2].literal && !tokens[end+2].skipped && jsName.MatchString(tokens[end+2].value) {
					prop = tokens[end+2].value
					end += 2
				}
				if jsEnd(tokens[end:]) {
					bindRequire(scope, name, spec, prop)
					i = end
					continue
				}
			}
			// 2. Router/App constructor
			if r, isRoot, end, ok := j.parseRouterConstructor(scope, tokens, match, rhs); ok {
				if isRoot {
					j.roots = append(j.roots, r)
				}
				scope.bind(name, jsRouteBind{kind: jsBindRouter, router: r})
				i = end - 1
				continue
			}
			// 3. Plugin arrow / function expression
			if first, others, braceIdx, ok := jsParsePluginFunc(tokens, match, rhs, len(tokens)); ok {
				r := j.newRouter(false)
				scope.bind(name, jsRouteBind{kind: jsBindRouter, router: r})
				pendingFuncScope[braceIdx] = jsFuncScopeInit{firstParam: first, otherParams: others, router: r}
				i = braceIdx - 1
				continue
			}
			// 4. Static path constant (const only)
			if isConst {
				end := jsInitExprEnd(tokens, match, rhs)
				if p, ok := scope.staticPath(tokens[rhs:end]); ok && p != "" {
					scope.bind(name, jsRouteBind{kind: jsBindLiteral, literal: p})
				}
			}
			continue
		}

		// Method calls on a receiver: receiver.method(...)
		if i < 2 || !startsTokens(tokens[i-1:], ".") || tokens[i-2].literal || tokens[i-2].skipped ||
			!jsName.MatchString(tokens[i-2].value) || (i >= 3 && startsTokens(tokens[i-3:], ".")) {
			continue
		}
		openP, closeP, callOK := jsCallDelim(tokens, match, i+1)
		if !callOK {
			continue
		}
		receiver := tokens[i-2].value
		bind, bound := scope.lookup(receiver)
		parts := jsSplitArgs(tokens, match, openP+1, closeP)

		switch t.value {
		case "use":
			if len(parts) == 0 || jsHasSpread(parts, tokens) {
				continue
			}
			parent := bind.router
			if parent == nil && !bound && scope == module && (receiver == "app" || receiver == "server" || receiver == "api") {
				parent = ensureConventionalRoot(receiver)
			}
			if parent == nil {
				continue
			}
			firstArg := tokens[parts[0][0]:parts[0][1]]
			if prefix, ok := scope.staticPath(firstArg); ok {
				for _, span := range parts[1:] {
					if ref, ok := scope.resolveTarget(file, tokens[span[0]:span[1]]); ok {
						parent.mounts = append(parent.mounts, jsMount{target: ref, prefix: prefix})
					}
				}
			} else if ref, ok := scope.resolveTarget(file, firstArg); ok {
				parent.mounts = append(parent.mounts, jsMount{target: ref, prefix: ""})
				for _, span := range parts[1:] {
					if r2, ok := scope.resolveTarget(file, tokens[span[0]:span[1]]); ok {
						parent.mounts = append(parent.mounts, jsMount{target: r2, prefix: ""})
					}
				}
			}
		case "register":
			if (len(parts) != 1 && len(parts) != 2) || jsHasSpread(parts, tokens) {
				continue
			}
			parent := bind.router
			if parent == nil && !bound && scope == module && (receiver == "app" || receiver == "fastify" || receiver == "server") {
				parent = ensureConventionalRoot(receiver)
			}
			if parent == nil {
				continue
			}
			prefix := ""
			if len(parts) == 2 {
				p, ok := scope.fastifyRegisterPrefix(tokens, match, parts[1][0], parts[1][1])
				if !ok {
					continue
				}
				prefix = p
			}
			if first, others, braceIdx, ok := jsParsePluginFunc(tokens, match, parts[0][0], parts[0][1]); ok {
				inlineRouter := j.newRouter(false)
				pendingFuncScope[braceIdx] = jsFuncScopeInit{firstParam: first, otherParams: others, router: inlineRouter}
				parent.mounts = append(parent.mounts, jsMount{target: jsRouteRef{router: inlineRouter}, prefix: prefix})
			} else if ref, ok := scope.resolveTarget(file, tokens[parts[0][0]:parts[0][1]]); ok {
				parent.mounts = append(parent.mounts, jsMount{target: ref, prefix: prefix})
			}
		case "route":
			if len(parts) != 2 || jsHasSpread(parts, tokens) {
				continue
			}
			parent := bind.router
			if parent == nil && !bound && scope == module && (receiver == "app" || receiver == "hono") {
				parent = ensureConventionalRoot(receiver)
			}
			if parent == nil {
				continue
			}
			ref, refOK := scope.resolveTarget(file, tokens[parts[1][0]:parts[1][1]])
			if !refOK {
				continue
			}
			prefix, ok := scope.staticPath(tokens[parts[0][0]:parts[0][1]])
			if !ok {
				j.hiddenMounts = append(j.hiddenMounts, ref)
				continue
			}
			parent.mounts = append(parent.mounts, jsMount{target: ref, prefix: prefix})
		default:
			verb := strings.ToUpper(t.value)
			if t.value != strings.ToLower(verb) || !isHTTPMethod(verb) || verb == "TRACE" {
				continue
			}
			if len(parts) < 2 {
				continue
			}
			rawPath, ok := scope.staticPath(tokens[parts[0][0]:parts[0][1]])
			if !ok {
				continue
			}
			if bind.kind == jsBindRouter && bind.router != nil {
				bind.router.routes = append(bind.router.routes, jsRoute{method: verb, path: rawPath, file: file, line: t.line})
			} else if !bound && !jsAwaitedAPI(tokens[:i]) && isConventionalJSRouter(receiver) && strings.HasPrefix(rawPath, "/") {
				sig.addRoute(verb, rawPath, file, t.line)
			}
		}
	}

	for expName, localName := range deferredExports {
		if _, already := exports[expName]; already {
			continue
		}
		if b, ok := module.lookup(localName); ok {
			if b.kind == jsBindRouter && b.router != nil {
				exports[expName] = jsRouteRef{router: b.router}
			} else if b.kind == jsBindImport && b.module != "" && b.name != "" {
				exports[expName] = jsRouteRef{module: b.module, name: b.name}
			}
		}
	}
	j.modules.addModule(file, exports)
}

func (j *jsRoutes) parseCJSExportRHS(
	file string,
	module *jsRouteScope,
	tokens []jsToken,
	match []int,
	rhs int,
	exportName string,
	exports map[string]jsRouteRef,
	deferredExports map[string]string,
	pendingFuncScope map[int]jsFuncScopeInit,
) int {
	if rhs >= len(tokens) {
		return rhs - 1
	}
	// module.exports = [async] function(...) { ... } / (...) => { ... }
	if first, others, braceIdx, ok := jsParsePluginFunc(tokens, match, rhs, len(tokens)); ok {
		r := j.newRouter(false)
		pendingFuncScope[braceIdx] = jsFuncScopeInit{firstParam: first, otherParams: others, router: r}
		exports[exportName] = jsRouteRef{router: r}
		return braceIdx - 1
	}
	// module.exports = { a, b: c, d: require('./d') } (only for default export)
	if exportName == "default" && startsTokens(tokens[rhs:], "{") && match[rhs] > rhs {
		closeObj := match[rhs]
		for _, span := range jsSplitArgs(tokens, match, rhs+1, closeObj) {
			field := tokens[span[0]:span[1]]
			if len(field) == 1 && !field[0].literal && !field[0].skipped && jsName.MatchString(field[0].value) {
				deferredExports[field[0].value] = field[0].value
			} else if len(field) >= 3 && !field[0].literal && !field[0].skipped && jsName.MatchString(field[0].value) && startsTokens(field[1:], ":") {
				val := field[2:]
				if len(val) == 1 && !val[0].literal && !val[0].skipped && jsName.MatchString(val[0].value) {
					deferredExports[field[0].value] = val[0].value
				} else if ref, ok := module.resolveTarget(file, val); ok {
					exports[field[0].value] = ref
				}
			}
		}
		return closeObj
	}
	// module.exports = require('./rel')
	end := jsInitExprEnd(tokens, match, rhs)
	if ref, ok := module.resolveTarget(file, tokens[rhs:end]); ok {
		exports[exportName] = ref
		return end - 1
	}
	// module.exports = ident
	if end-rhs == 1 && !tokens[rhs].literal && !tokens[rhs].skipped && jsName.MatchString(tokens[rhs].value) {
		deferredExports[exportName] = tokens[rhs].value
		return rhs
	}
	return rhs - 1
}

func jsRouteShadowParams(s *jsRouteScope, before []jsToken) {
	n := len(before)
	if n >= 2 && before[n-1].value == ">" && before[n-2].value == "=" {
		n -= 2
		if n > 0 && !before[n-1].literal && !before[n-1].skipped && jsName.MatchString(before[n-1].value) {
			s.bind(before[n-1].value, jsRouteBind{kind: jsBindUnknown})
			return
		}
	}
	for n > 0 && n > len(before)-128 && before[n-1].value != ")" {
		switch before[n-1].value {
		case ";", "{", "}", "=":
			return
		}
		n--
	}
	for i := n - 2; i >= 0 && i > n-128; i-- {
		if before[i].value == "(" {
			if i > 0 {
				switch before[i-1].value {
				case "if", "while", "switch", "for":
					return
				}
			}
			for j := i + 1; j < n-1; j++ {
				if (j == i+1 || before[j-1].value == ",") && !before[j].literal && !before[j].skipped && jsName.MatchString(before[j].value) {
					s.bind(before[j].value, jsRouteBind{kind: jsBindUnknown})
				}
			}
			return
		}
	}
}

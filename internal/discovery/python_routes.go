package discovery

import (
	"path"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A router's name is local to a Python module. Link explicit imports after
// walking the owning service, so traversal order cannot change route ownership.
type pythonRoutes struct {
	modules    pyModules
	constants  pyConstModules
	roots      []*pyRouter
	apiModules pyModules
	registered []pyBinding
}

type pyModules map[string]map[string]*pyRouter

type pyConstModules map[string]map[string]string

type pyPrefixRef struct {
	module    string
	name      string
	altModule string
	altName   string
	suffix    string
}

type pyRouter struct {
	prefix        string
	prefixRef     *pyPrefixRef
	hidden        bool
	flask         bool // constructed locally from a verified Flask import
	noReturnModel bool // Flask or Blueprint router: never infer response_model from -> ReturnType
	routes        []pyRoute
	mounts        []pyMount
}

type pyRoute struct {
	method, path, file string
	line               int
	hidden             bool
	response           *pyType
}

type pyMount struct {
	target    pyBinding
	prefix    string
	prefixRef *pyPrefixRef
	hidden    bool
}

type pyBinding struct {
	router       *pyRouter
	factory      *pyRouter // function returning a local Flask instance
	module, name string    // explicitly imported symbol
	literal      string    // simple local path constant
	hasLiteral   bool      // distinguishes known "" from unknown
	attrs        map[string]string
	appBuilder   bool // direct call to an imported AppBuilder constructor
}

type pyScope struct {
	names  map[string]pyBinding
	parent *pyScope
}

func (s *pyScope) lookup(name string) (pyBinding, bool) {
	for ; s != nil; s = s.parent {
		if b, ok := s.names[name]; ok {
			return b, true
		}
	}
	return pyBinding{}, false
}

func (m *pyModules) addModule(file string, names map[string]pyBinding) {
	if *m == nil {
		*m = make(pyModules)
	}
	// Retain exported routers, not entire source buffers or import tables.
	exported := map[string]*pyRouter{}
	for name, b := range names {
		if b.router != nil {
			exported[strings.Clone(name)] = b.router
		}
	}
	// Relative imports use the exact path. Absolute imports can omit an
	// arbitrary source root, but must match a unique qualified module.
	add := func(key string) {
		if _, seen := (*m)[key]; seen {
			(*m)[key] = nil
		} else {
			(*m)[key] = exported
		}
	}
	mod := strings.TrimSuffix(strings.TrimSuffix(file, ".py"), "/__init__")
	add("./" + mod)
	for depth := 0; mod != "" && depth < 32; depth++ {
		add(mod)
		_, mod, _ = strings.Cut(mod, "/")
	}
}

func (m *pyConstModules) addModule(file string, names map[string]pyBinding) {
	exported := map[string]string{}
	for name, b := range names {
		if b.hasLiteral {
			exported[strings.Clone(name)] = strings.Clone(b.literal)
		}
		for attr, val := range b.attrs {
			exported[strings.Clone(name+"."+attr)] = strings.Clone(val)
		}
	}
	if len(exported) == 0 {
		return
	}
	if *m == nil {
		*m = make(pyConstModules)
	}
	add := func(key string) {
		if _, seen := (*m)[key]; seen {
			(*m)[key] = nil
		} else {
			(*m)[key] = exported
		}
	}
	mod := strings.TrimSuffix(strings.TrimSuffix(file, ".py"), "/__init__")
	add("./" + mod)
	for depth := 0; mod != "" && depth < 32; depth++ {
		add(mod)
		_, mod, _ = strings.Cut(mod, "/")
	}
}

func (p *pythonRoutes) resolvePrefixRef(ref *pyPrefixRef) (string, bool) {
	if ref == nil {
		return "", true
	}
	var val string
	var ok bool
	if mod := p.constants[ref.module]; mod != nil {
		val, ok = mod[ref.name]
	}
	if !ok && ref.altModule != "" {
		if mod := p.constants[ref.altModule]; mod != nil {
			val, ok = mod[ref.altName]
		}
	}
	if !ok {
		return "", false
	}
	return pyNormalizeLiteralPath(val + ref.suffix)
}

func (p *pythonRoutes) resolve(sig *codeSignals, service string, specs []AutoDetectSpec) {
	// Hidden endpoints can belong to a separately documented interface.
	// Do not infer undocumented routes from an explicit schema exclusion.
	var documented map[string]bool
	active := map[*pyRouter]bool{}
	budget := 16384
	var walk func(*pyRouter, string, bool)
	walk = func(r *pyRouter, prefix string, hidden bool) {
		if r == nil || active[r] || len(active) >= 32 {
			return
		}
		rPrefix := r.prefix
		if r.prefixRef != nil {
			resolved, ok := p.resolvePrefixRef(r.prefixRef)
			if !ok {
				return
			}
			rPrefix = resolved
		}
		if len(prefix)+len(rPrefix) > 2048 {
			return
		}
		active[r] = true
		defer delete(active, r)
		prefix += rPrefix
		hidden = hidden || r.hidden
		for _, route := range r.routes {
			budget--
			if budget < 0 {
				return
			}
			full := prefix + route.path
			if hidden || route.hidden {
				if documented == nil {
					documented = map[string]bool{}
					for _, sp := range specs {
						if sp.ServiceName == service && sp.Protocol == domain.ProtocolOpenAPI {
							for key := range inventory(sp, nil).operations {
								documented[routeShape(key)] = true
							}
						}
					}
				}
				if !documented[routeShape(route.method+" "+normalizeRoutePath(full))] {
					continue
				}
			}
			sig.addRoute(route.method, full, route.file, route.line)
			if route.response != nil {
				if norm := normalizeRoutePath(full); norm != "" {
					sig.setPyResponseModel(route.method+" "+norm, route.response)
				}
			}
		}
		for _, mount := range r.mounts {
			budget--
			if budget < 0 {
				return
			}
			mountPrefix := mount.prefix
			if mount.prefixRef != nil {
				resolved, ok := p.resolvePrefixRef(mount.prefixRef)
				if !ok {
					continue
				}
				mountPrefix = resolved
			}
			target := mount.target
			if target.module != "" {
				target.router = p.modules[target.module][target.name]
			}
			walk(target.router, prefix+mountPrefix, hidden || mount.hidden)
		}
	}
	for _, app := range p.roots {
		walk(app, "", false)
	}
	p.resolveAppBuilder(sig, service, specs)
}

func (s *pyScope) fromImport(file string, ts []jsToken) {
	var module strings.Builder
	for len(ts) > 0 && ts[0].value != "import" {
		module.WriteString(ts[0].value)
		ts = ts[1:]
	}
	if len(ts) < 2 {
		return
	}
	mod := module.String()
	if strings.HasPrefix(mod, ".") {
		base := path.Dir(file)
		for mod = mod[1:]; strings.HasPrefix(mod, "."); mod = mod[1:] {
			if base == "." {
				return
			}
			base = path.Dir(base)
		}
		mod = "./" + path.Join(base, strings.ReplaceAll(mod, ".", "/"))
	} else {
		mod = strings.ReplaceAll(mod, ".", "/")
	}
	ts = ts[1:]
	if ts[0].value == "(" && ts[len(ts)-1].value == ")" {
		ts = ts[1 : len(ts)-1]
	}
	for _, part := range jsCallParts(ts) {
		if len(part) == 1 || len(part) == 3 && part[1].value == "as" {
			s.names[part[len(part)-1].value] = pyBinding{module: mod, name: part[0].value}
		}
	}
}

var rePyPathConverter = regexp.MustCompile(`\{([A-Za-z_]\w*):(?:path|str|int|float|uuid)\}`)

func pyNormalizeLiteralPath(value string) (string, bool) {
	if len(value) > 2048 || value != "" && !strings.HasPrefix(value, "/") || strings.ContainsAny(value, " \t\n?#\\") {
		return "", false
	}
	return rePyPathConverter.ReplaceAllString(reFlaskParam.ReplaceAllString(value, "{$1}"), "{$1}"), true
}

// Resolve a safe static string default from os.getenv("KEY", "/v1"),
// os.environ.get("KEY", "/v1"), or Pydantic Field(default="/v1") / Field("/v1").
func pyStaticDefaultCall(ts []jsToken) (string, bool) {
	if len(ts) < 4 || ts[len(ts)-1].value != ")" {
		return "", false
	}
	var argStart int
	var kind string
	switch {
	case startsTokens(ts, "os", ".", "getenv", "("):
		argStart, kind = 3, "env"
	case startsTokens(ts, "os", ".", "environ", ".", "get", "("):
		argStart, kind = 5, "env"
	case startsTokens(ts, "Field", "("):
		argStart, kind = 1, "field"
	case len(ts) >= 6 && !ts[0].literal && startsTokens(ts[1:], ".", "Field", "("):
		argStart, kind = 3, "field"
	default:
		return "", false
	}
	raw, rest := jsArguments(ts[argStart:])
	if raw == nil || len(rest) != 0 {
		return "", false
	}
	parts := jsCallParts(raw)
	for _, p := range parts {
		if len(p) > 0 && !p[0].literal && p[0].value == "*" {
			return "", false
		}
	}
	var def []jsToken
	if kind == "env" {
		def = pyArg(parts, "default", false)
		if def == nil && len(parts) >= 2 && !(len(parts[1]) > 1 && parts[1][1].value == "=") {
			def = parts[1]
		}
	} else {
		def = pyArg(parts, "default", true)
	}
	if len(def) != 1 || !def[0].literal {
		return "", false
	}
	return pyNormalizeLiteralPath(def[0].value)
}

func pySplitAddTerms(ts []jsToken) ([][]jsToken, bool) {
	var terms [][]jsToken
	start, depth := 0, 0
	for i, t := range ts {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth < 0 {
				return nil, false
			}
		case "+":
			if depth == 0 {
				if i == start || len(terms) >= 8 {
					return nil, false
				}
				terms = append(terms, ts[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 || start >= len(ts) {
		return nil, false
	}
	terms = append(terms, ts[start:])
	return terms, true
}

func (s *pyScope) resolveTerm(term []jsToken) (literal string, ref *pyPrefixRef, ok bool) {
	if len(term) == 0 {
		return "", nil, false
	}
	if len(term) == 1 {
		if term[0].literal {
			return term[0].value, nil, true
		}
		if term[0].skipped {
			return "", nil, false
		}
		b, found := s.lookup(term[0].value)
		if !found {
			return "", nil, false
		}
		if b.hasLiteral {
			return b.literal, nil, true
		}
		if b.module != "" && b.name != "" && b.router == nil {
			return "", &pyPrefixRef{module: b.module, name: b.name}, true
		}
		return "", nil, false
	}
	if val, ok := pyStaticDefaultCall(term); ok {
		return val, nil, true
	}
	// Dotted attribute reference: settings.API_V1_STR or config.settings.API_V1_STR.
	if len(term) == 3 && !term[0].literal && !term[0].skipped && startsTokens(term[1:], ".") && !term[2].literal && !term[2].skipped {
		b, found := s.lookup(term[0].value)
		if !found {
			return "", nil, false
		}
		if val, exists := b.attrs[term[2].value]; exists {
			return val, nil, true
		}
		if b.module != "" {
			if b.name != "" {
				return "", &pyPrefixRef{
					module:    b.module,
					name:      b.name + "." + term[2].value,
					altModule: b.module + "/" + b.name,
					altName:   term[2].value,
				}, true
			}
			return "", &pyPrefixRef{module: b.module, name: term[2].value}, true
		}
		return "", nil, false
	}
	if len(term) == 5 && !term[0].literal && !term[0].skipped && startsTokens(term[1:], ".") &&
		!term[2].literal && !term[2].skipped && startsTokens(term[3:], ".") && !term[4].literal && !term[4].skipped {
		b, found := s.lookup(term[0].value)
		if !found || b.module == "" {
			return "", nil, false
		}
		mod := b.module
		if b.name != "" {
			mod += "/" + b.name
		}
		return "", &pyPrefixRef{module: mod, name: term[2].value + "." + term[4].value}, true
	}
	return "", nil, false
}

// Accept literal paths and simple concatenations with earlier local
// constants. Interpolation, function calls and unknown values stay unresolved.
func (s *pyScope) path(ts []jsToken) (string, bool) {
	lit, ref, ok := s.resolveExpr(ts, false)
	if !ok || ref != nil {
		return "", false
	}
	return lit, true
}

func (s *pyScope) resolveExpr(ts []jsToken, allowRef bool) (string, *pyPrefixRef, bool) {
	if len(ts) == 0 || len(ts) > 64 {
		return "", nil, false
	}
	terms, ok := pySplitAddTerms(ts)
	if !ok {
		return "", nil, false
	}
	var prefixRef *pyPrefixRef
	var result strings.Builder
	for i, term := range terms {
		lit, ref, valid := s.resolveTerm(term)
		if !valid {
			return "", nil, false
		}
		if ref != nil {
			if !allowRef || i != 0 || prefixRef != nil {
				return "", nil, false
			}
			prefixRef = ref
			continue
		}
		result.WriteString(lit)
	}
	if prefixRef != nil {
		suffix := result.String()
		if len(suffix) > 2048 || strings.ContainsAny(suffix, " \t\n?#\\") {
			return "", nil, false
		}
		prefixRef.suffix = suffix
		return "", prefixRef, true
	}
	val, valid := pyNormalizeLiteralPath(result.String())
	return val, nil, valid
}

// Read only top-level keywords. A dependency or nested function call
// can have a prefix or path of its own.
func pyArg(args [][]jsToken, name string, positional bool) []jsToken {
	for i, part := range args {
		if len(part) > 2 && part[1].value == "=" {
			if part[0].value == name {
				return part[2:]
			}
		} else if positional && i == 0 {
			return part
		}
	}
	return nil
}

// A single leading interpolation of a known path or imported settings attribute
// is equivalent to prefix + "/suffix". Reject expressions, conversions and
// additional braces, which might otherwise look like framework path parameters.
var pyMountFormat = regexp.MustCompile(`^\{([A-Za-z_]\w*(?:\.[A-Za-z_]\w*){0,2})\}(/[^{}]*)?$`)

func (s *pyScope) prefix(args [][]jsToken, keyword string) (string, *pyPrefixRef, bool) {
	for _, arg := range args {
		if len(arg) > 0 && !arg[0].literal && arg[0].value == "*" {
			return "", nil, false
		}
	}
	if arg := pyArg(args, keyword, false); arg != nil {
		if len(arg) == 2 && !arg[0].literal && (arg[0].value == "f" || arg[0].value == "F") && arg[1].literal && arg[0].line == arg[1].line {
			m := pyMountFormat.FindStringSubmatch(arg[1].value)
			if m == nil {
				return "", nil, false
			}
			parts := strings.Split(m[1], ".")
			var expr []jsToken
			for i, part := range parts {
				if i > 0 {
					expr = append(expr, jsToken{value: "."})
				}
				expr = append(expr, jsToken{value: part})
			}
			if m[2] != "" {
				expr = append(expr, jsToken{value: "+"}, jsToken{literal: true, value: m[2]})
			}
			arg = expr
		}
		return s.resolveExpr(arg, true)
	}
	return "", nil, true
}

func pyHidden(args [][]jsToken) bool {
	arg := pyArg(args, "include_in_schema", false)
	return arg != nil && (len(arg) != 1 || arg[0].value != "True")
}

func (s *pyScope) include(parent *pyRouter, args [][]jsToken) {
	ref := pyArg(args, "router", true)
	prefix, prefixRef, known := s.prefix(args, "prefix")
	if !known || len(ref) == 0 || ref[0].literal {
		return
	}
	b, _ := s.lookup(ref[0].value)
	if len(ref) == 3 && ref[1].value == "." && b.module != "" {
		if b.name != "" {
			b.module += "/" + b.name
		}
		b.name = ref[2].value
	} else if len(ref) != 1 {
		return
	}
	if b.router != nil || b.module != "" {
		b.name = strings.Clone(b.name)
		parent.mounts = append(parent.mounts, pyMount{target: b, prefix: prefix, prefixRef: prefixRef, hidden: pyHidden(args)})
	}
}

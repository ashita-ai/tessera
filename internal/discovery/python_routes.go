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
	roots      []*pyRouter
	apiModules pyModules
	registered []pyBinding
}

type pyModules map[string]map[string]*pyRouter

type pyRouter struct {
	prefix        string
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
	target pyBinding
	prefix string
	hidden bool
}

type pyBinding struct {
	router       *pyRouter
	factory      *pyRouter // function returning a local Flask instance
	module, name string    // explicitly imported symbol
	literal      string    // simple local path constant
	appBuilder   bool      // direct call to an imported AppBuilder constructor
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

func (p *pythonRoutes) resolve(sig *codeSignals, service string, specs []AutoDetectSpec) {
	// Hidden endpoints can belong to a separately documented interface.
	// Do not infer undocumented routes from an explicit schema exclusion.
	var documented map[string]bool
	active := map[*pyRouter]bool{}
	budget := 16384
	var walk func(*pyRouter, string, bool)
	walk = func(r *pyRouter, prefix string, hidden bool) {
		if r == nil || active[r] || len(active) >= 32 || len(prefix)+len(r.prefix) > 2048 {
			return
		}
		active[r] = true
		defer delete(active, r)
		prefix += r.prefix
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
			target := mount.target
			if target.module != "" {
				target.router = p.modules[target.module][target.name]
			}
			walk(target.router, prefix+mount.prefix, hidden || mount.hidden)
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

// Accept literal paths and simple concatenations with earlier local
// constants. Interpolation, function calls and unknown values stay unresolved.
func (s *pyScope) path(ts []jsToken) (string, bool) {
	if len(ts) == 0 || len(ts)%2 == 0 || len(ts) > 15 {
		return "", false
	}
	var result strings.Builder
	for i, t := range ts {
		switch {
		case i%2 == 1:
			if t.value != "+" {
				return "", false
			}
		case t.literal:
			result.WriteString(t.value)
		default:
			b, _ := s.lookup(t.value)
			if b.literal == "" {
				return "", false
			}
			result.WriteString(b.literal)
		}
	}
	value := result.String()
	if len(value) > 2048 || value != "" && !strings.HasPrefix(value, "/") || strings.ContainsAny(value, " \t\n?#\\") {
		return "", false
	}
	return rePyPathConverter.ReplaceAllString(reFlaskParam.ReplaceAllString(value, "{$1}"), "{$1}"), true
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

// A single leading interpolation of a known path is equivalent to
// prefix + "/suffix". Reject expressions, conversions and additional
// braces, which might otherwise look like framework path parameters.
var pyMountFormat = regexp.MustCompile(`^\{([A-Za-z_]\w*)\}(/[^{}]*)?$`)

func (s *pyScope) prefix(args [][]jsToken, keyword string) (string, bool) {
	for _, arg := range args {
		if len(arg) > 0 && !arg[0].literal && arg[0].value == "*" {
			return "", false
		}
	}
	if arg := pyArg(args, keyword, false); arg != nil {
		if len(arg) == 2 && !arg[0].literal && (arg[0].value == "f" || arg[0].value == "F") && arg[1].literal && arg[0].line == arg[1].line {
			m := pyMountFormat.FindStringSubmatch(arg[1].value)
			if m == nil {
				return "", false
			}
			b, _ := s.lookup(m[1])
			if b.literal == "" {
				return "", false
			}
			arg = []jsToken{{value: m[1]}, {value: "+"}, {literal: true, value: m[2]}}
		}
		return s.path(arg)
	}
	return "", true
}

func pyHidden(args [][]jsToken) bool {
	arg := pyArg(args, "include_in_schema", false)
	return arg != nil && (len(arg) != 1 || arg[0].value != "True")
}

func (s *pyScope) include(parent *pyRouter, args [][]jsToken) {
	ref := pyArg(args, "router", true)
	prefix, known := s.prefix(args, "prefix")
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
		parent.mounts = append(parent.mounts, pyMount{b, prefix, pyHidden(args)})
	}
}

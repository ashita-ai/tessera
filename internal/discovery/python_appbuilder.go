package discovery

import (
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Flask-AppBuilder uses /api/<version>/<resource_name> unless the class
// overrides route_base. Keep its classes separate from include_router targets.
type pyAPIClass struct {
	router   *pyRouter
	scope    *pyScope
	settings map[string]string
	pending  []pyRoute
	handlers map[string][]pyRoute
	included map[string]bool
}

var reAPIResource = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)

func pyAPISetting(name string) bool {
	return name == "resource_name" || name == "version" || name == "route_base" || name == "exclude_route_methods"
}

// Wait for the end of the class. A late override may change every handler.
func (c *pyAPIClass) finish() {
	if c == nil || c.settings["resource_name"] == "" {
		return
	}
	for _, method := range sortedKeys(c.handlers) {
		if c.included == nil || c.included[method] {
			c.router.routes = append(c.router.routes, c.handlers[method]...)
		}
	}
	if base := c.settings["route_base"]; base != "" {
		c.router.prefix = strings.Clone(base)
		return
	}
	version := c.settings["version"]
	if version == "" {
		version = "v1"
	}
	c.router.prefix = "/api/" + version + "/" + c.settings["resource_name"]
}

func (c *pyAPIClass) member(file string, ts []jsToken) {
	if c.settings == nil || ts[0].literal || ts[0].skipped {
		return
	}
	if ts[0].value == "@" {
		if len(ts) >= 5 && ts[2].value == "(" && ts[len(ts)-1].value == ")" {
			b, _ := c.scope.lookup(ts[1].value)
			if b.module == "flask_appbuilder/api" && b.name == "expose" {
				c.pending = append(c.pending, pyExposed(file, ts[0].line, jsCallParts(ts[3:len(ts)-1]))...)
			}
		}
		return
	}
	if ts[0].value == "def" && len(ts) >= 3 {
		// A later definition of the same method replaces earlier decorators.
		c.handlers[ts[1].value] = c.pending
		c.scope.names[ts[1].value] = pyBinding{}
	} else if ts[0].value == "from" {
		c.scope.fromImport(file, ts[1:])
	} else if len(ts) > 1 && ts[1].value == "=" {
		c.scope.names[ts[0].value] = pyBinding{}
		delete(c.handlers, ts[0].value)
	}
	c.pending = nil
	key := ts[0].value
	if key == "include_route_methods" && len(ts) >= 4 && ts[1].value == "=" && (ts[2].value == "{" || ts[2].value == "[") {
		// Honor a literal allowlist. Framework constants and set unions
		// require runtime evaluation, so rely on published routes for those.
		c.included = map[string]bool{}
		for _, part := range jsCallParts(ts[3 : len(ts)-1]) {
			if len(part) != 1 || !part[0].literal {
				c.included = nil
				return
			}
			c.included[part[0].value] = true
		}
		return
	}
	if !pyAPISetting(key) {
		return
	}
	// Exclusions and dynamic or repeated overrides make the class uncertain.
	if key == "exclude_route_methods" || len(ts) != 3 || ts[1].value != "=" || !ts[2].literal || c.settings[key] != "" ||
		len(ts[2].value) > 2048 || !reAPIResource.MatchString(strings.TrimPrefix(ts[2].value, "/")) ||
		(key == "route_base") != strings.HasPrefix(ts[2].value, "/") {
		c.settings = nil
		return
	}
	c.settings[key] = ts[2].value
}

// Require a literal URL and a fully literal method list. An omitted methods
// argument defaults to GET. Unpacking or conditional methods are unknown.
func pyExposed(file string, line int, args [][]jsToken) []pyRoute {
	url := pyArg(args, "url", true)
	if len(url) != 1 || !url[0].literal || len(url[0].value) > 2048 || !strings.HasPrefix(url[0].value, "/") || strings.ContainsAny(url[0].value, "{}?#\\ \t\n") {
		return nil
	}
	path := reFlaskParam.ReplaceAllString(url[0].value, "{$1}")
	if strings.ContainsAny(path, "<>") {
		return nil
	}
	route := pyRoute{method: "GET", path: path, file: file, line: line}
	if len(args) == 1 {
		return []pyRoute{route}
	}
	methods := pyArg(args, "methods", false)
	if len(args) != 2 || len(methods) < 3 || !(methods[0].value == "[" && methods[len(methods)-1].value == "]" ||
		methods[0].value == "(" && methods[len(methods)-1].value == ")" && len(methods) > 3) {
		return nil
	}
	var routes []pyRoute
	for _, arg := range jsCallParts(methods[1 : len(methods)-1]) {
		if len(arg) != 1 || !arg[0].literal || !isHTTPMethod(arg[0].value) {
			return nil
		}
		route.method = arg[0].value
		routes = append(routes, route)
	}
	return routes
}

// Track direct statements in modules, functions and class methods. Exclude
// registrations nested inside feature flags, loops and other control flow.
func (p *pythonRoutes) readAppBuilder(file, src string) {
	module := &pyScope{names: map[string]pyBinding{}}
	scope := module
	var class *pyAPIClass
	classIndent, bodyIndent := 0, 0
	pythonStatements(src, func(ts []jsToken, indent int) {
		if ts[0].value == "async" && len(ts) > 1 {
			ts = ts[1:]
		}
		if indent == 0 {
			class.finish()
			scope, class, classIndent, bodyIndent = module, nil, 0, 0
			if len(ts) >= 3 && ts[0].value == "class" {
				class = &pyAPIClass{
					router: &pyRouter{}, settings: map[string]string{},
					handlers: map[string][]pyRoute{},
					scope:    &pyScope{names: map[string]pyBinding{}, parent: module},
				}
				module.names[ts[1].value] = pyBinding{router: class.router}
				return
			}
		} else if class != nil && (classIndent == 0 || indent == classIndent) {
			scope, classIndent, bodyIndent = module, indent, 0
			class.member(file, ts)
			if ts[0].value != "def" {
				return
			}
		} else {
			if class != nil && scope == module && pyAPISetting(ts[0].value) {
				class.settings = nil // conditional class override
			}
			if bodyIndent == 0 {
				bodyIndent = indent
			}
			if scope == module || indent != bodyIndent {
				return
			}
		}
		if len(ts) < 3 || ts[0].literal || ts[0].skipped {
			return
		}
		switch {
		case ts[0].value == "def":
			if scope != module {
				scope.names[ts[1].value] = pyBinding{}
				return
			}
			if indent == 0 {
				module.names[ts[1].value] = pyBinding{}
			}
			scope = &pyScope{names: map[string]pyBinding{}, parent: module}
			args, _ := jsArguments(ts[2:])
			for _, arg := range jsCallParts(args) {
				if len(arg) > 0 {
					scope.names[arg[0].value] = pyBinding{}
				}
			}
		case ts[0].value == "from":
			scope.fromImport(file, ts[1:])
		case ts[1].value == "=" || ts[1].value == ":":
			b, _ := scope.lookup(ts[2].value)
			args, _ := jsArguments(ts[3:])
			constructor := ts[1].value == "=" && !ts[2].literal && b.module == "flask_appbuilder" && b.name == "AppBuilder" &&
				len(ts) >= 5 && ts[3].value == "(" && len(args)+5 == len(ts)
			scope.names[ts[0].value] = pyBinding{appBuilder: constructor}
		case len(ts) == 6 && ts[1].value == "." &&
			ts[2].value == "add_api" && ts[3].value == "(" && !ts[4].literal && ts[5].value == ")":
			builder, _ := scope.lookup(ts[0].value)
			target, _ := scope.lookup(ts[4].value)
			if (builder.name == "appbuilder" || builder.appBuilder) && (target.router != nil || target.module != "") {
				target.name = strings.Clone(target.name)
				p.registered = append(p.registered, target)
			}
		}
	})
	class.finish()
	p.apiModules.addModule(file, module.names)
}

func (p *pythonRoutes) resolveAppBuilder(sig *codeSignals, service string, specs []AutoDetectSpec) {
	if len(p.registered) == 0 {
		return
	}
	// The source alone does not prove the default prefix. Require a matching
	// declaration, including the verb, path parameters and trailing slash.
	documented := map[string]int{}
	for _, sp := range specs {
		if sp.ServiceName == service && sp.Protocol == domain.ProtocolOpenAPI && !strings.HasPrefix(sp.RelPath, "inferred:") {
			for key := range inventory(sp, nil).operations {
				documented[key]++
			}
		}
	}
	seen := map[*pyRouter]bool{}
	matches := map[string]pyRoute{}
	for _, target := range p.registered {
		r := target.router
		if target.module != "" {
			r = p.apiModules[target.module][target.name]
		}
		if r == nil || r.prefix == "" || seen[r] {
			continue
		}
		seen[r] = true
		for _, route := range r.routes {
			if len(r.prefix)+len(route.path) > 2048 {
				continue
			}
			route.path = r.prefix + route.path
			key := route.method + " " + route.path
			if documented[key] == 1 {
				if _, duplicate := matches[key]; duplicate {
					// Two distinct handlers claim the same documented operation.
					matches[key] = pyRoute{}
				} else {
					matches[key] = route
				}
			}
		}
	}
	for _, key := range sortedKeys(matches) {
		if route := matches[key]; route.method != "" {
			sig.addRoute(route.method, route.path, route.file, route.line)
		}
	}
}

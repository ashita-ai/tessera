package discovery

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// A standalone Route constructor in a client, helper or test is not a
// registration. Require a concrete handler and an explicit routes() list.
type javaRoute struct {
	method, path string
	line         int
	expr         []jsToken
}

type restBase struct {
	parent   string
	direct   bool
	prepares bool
	hook     string
}
type restUnit struct {
	restBase
	file             string
	routes           []javaRoute
	spans            map[string]HandlerSpan
	fields           routeFields
	imports, statics map[string]string
}
type javaRestIndex struct {
	constants routeFieldIndex
	bases     map[string]restBase
	pending   []restUnit
}

func (idx *javaRestIndex) observe(file, src string, emit func(javaRoute, HandlerSpan)) {
	if !javaApplicationSource(file) {
		return
	}
	idx.constants.remember(file)
	if (!strings.Contains(src, "routes") && !strings.Contains(src, "abstract")) ||
		(!strings.Contains(src, "extends") && !strings.Contains(src, "implements")) {
		return
	}
	visitRestClasses(file, javaTokens(src), func(key string, abstract bool, u restUnit) {
		if abstract {
			if idx.bases == nil {
				idx.bases = map[string]restBase{}
			}
			if _, dup := idx.bases[key]; dup {
				idx.bases[key] = restBase{}
			} else {
				idx.bases[key] = u.restBase
			}
			return
		}
		if u.direct {
			u.routes = slices.DeleteFunc(u.routes, func(r javaRoute) bool {
				if len(r.expr) > 0 {
					return false
				}
				emit(r, u.spans["prepareRequest"])
				return true
			})
		}
		if len(u.routes) > 0 {
			idx.pending = append(idx.pending, u)
		}
	})
}

// Only join classes in this service. A direct prepareRequest implementation
// takes precedence over the hook called by an abstract parent.
func (idx *javaRestIndex) resolve(tree fs.FS, sig *codeSignals, res *AutoDetectResult) {
	for _, u := range idx.pending {
		b := u.restBase
		hook := ""
		prepares := false
		for depth := 0; !b.direct && depth < 8; depth++ {
			parent, ok := idx.bases[b.parent]
			if !ok {
				break
			}
			if parent.prepares && !prepares {
				hook = parent.hook
				prepares = true
			}
			b = parent
		}
		if !b.direct {
			continue
		}
		span := u.spans["prepareRequest"]
		if !u.prepares && hook != "" {
			span = u.spans[hook]
		}
		for _, r := range u.routes {
			if len(r.expr) > 0 {
				value, sites := idx.constants.expand(tree, u, r.expr)
				if !validRestPath(value) {
					continue
				}
				r.path = value
				if len(sites) > 0 {
					if res.RouteConstants == nil {
						res.RouteConstants = map[string]map[string][]string{}
					}
					loc := fmt.Sprintf("%s:%d", u.file, r.line)
					if res.RouteConstants[loc] == nil {
						res.RouteConstants[loc] = map[string][]string{}
					}
					res.RouteConstants[loc][r.method+" "+normalizeRoutePath(r.path)] = sites
				}
			}
			sig.addRoute(r.method, r.path, u.file, r.line)
			if !u.direct && span.Name != "" {
				if res.InheritedHandlers == nil {
					res.InheritedHandlers = map[string]HandlerSpan{}
				}
				res.InheritedHandlers[fmt.Sprintf("%s:%d", u.file, r.line)] = span
			}
		}
	}
}

// Skip nested classes and method bodies as units. Names from wildcard or
// conflicting imports do not establish a parent outside the local package.
func visitRestClasses(file string, tokens []jsToken, visit func(string, bool, restUnit)) {
	start := 0
	pkg := ""
	imports := map[string]string{}
	statics := map[string]string{}
	for i, t := range tokens {
		if i < start || t.literal || t.skipped {
			continue
		}
		switch t.value {
		case ";":
			header := tokens[start:i]
			if len(header) > 1 {
				name := javaName(header[1:])
				switch header[0].value {
				case "package":
					pkg = name + "."
				case "import":
					if header[1].value == "static" {
						full := javaName(header[2:])
						if dot := strings.LastIndexByte(full, '.'); dot > 0 {
							key, owner := full[dot+1:], full[:dot]
							if _, dup := statics[key]; dup {
								owner = ""
							}
							statics[key] = owner
						}
					} else {
						short := name[strings.LastIndexByte(name, '.')+1:]
						if _, dup := imports[short]; dup {
							name = ""
						}
						imports[short] = name
					}
				}
			}
			start = i + 1
		case "{":
			end := javaMatchBrace(tokens, i)
			if end < 0 {
				return
			}
			header := tokens[start:i]
			start = end + 1
			abstract := false
			for n, token := range header {
				if token.literal {
					continue
				}
				if token.value == "abstract" {
					abstract = true
				}
				if token.value != "class" || n+3 >= len(header) || (header[n+2].value != "extends" && header[n+2].value != "implements") {
					continue
				}
				name, parent := header[n+1].value, header[n+3].value
				if !javaIdentifier.MatchString(name) || !javaIdentifier.MatchString(parent) || n+4 < len(header) && header[n+4].value == "." {
					continue
				}
				u := restUnit{file: file, imports: imports, statics: statics, fields: routeFields{}}
				u.direct = parent == "BaseRestHandler" || parent == "RestHandler"
				var ok bool
				u.parent, ok = imports[parent]
				if !ok && pkg != "" {
					u.parent = pkg + parent
				}
				u.scanMembers(tokens[i+1 : end])
				visit(pkg+name, abstract, u)
				break
			}
		}
	}
}

func (u *restUnit) scanMembers(tokens []jsToken) {
	start := 0
	abstract := map[string]bool{}
	returned := map[string]bool{}
	u.spans = map[string]HandlerSpan{}
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped || (t.value != ";" && t.value != "{") {
			continue
		}
		header := tokens[start:i]
		name := restConsumerName(header)
		if t.value == ";" {
			u.fields.observe(u.file, header)
			if name != "" && strings.Contains(javaName(header), "abstractRestChannelConsumer") {
				abstract[name] = true
			}
			start = i + 1
			continue
		}
		end := javaMatchBrace(tokens, i)
		if end < 0 {
			return
		}
		body := tokens[i+1 : end]
		if strings.HasSuffix(javaName(header), "publicList<Route>routes()") {
			u.routes = append(u.routes, restRouteList(body)...)
		}
		if name != "" {
			if _, dup := u.spans[name]; dup {
				u.spans[name] = HandlerSpan{}
			} else {
				u.spans[name] = HandlerSpan{File: u.file, Name: name, Start: header[0].line, End: tokens[end].line}
			}
			if name == "prepareRequest" {
				u.prepares = true
				for j := 0; j+2 < len(body); j++ {
					if body[j].value == "return" && !body[j].literal && !body[j+1].literal && body[j+2].value == "(" {
						returned[body[j+1].value] = true
					}
				}
			}
		}
		i, start = end, end+1
	}
	if u.spans["prepareRequest"].Name == "" {
		return
	}
	for name := range returned {
		if abstract[name] {
			if u.hook != "" {
				u.hook = ""
				return
			}
			u.hook = name
		}
	}
}

func restConsumerName(header []jsToken) string {
	for i := 0; i+2 < len(header); i++ {
		if header[i].value == "RestChannelConsumer" && header[i+2].value == "(" && !header[i].literal && !header[i+1].literal &&
			javaIdentifier.MatchString(header[i+1].value) && strings.Contains(javaName(header[i+2:]), "RestRequest") {
			return header[i+1].value
		}
	}
	return ""
}

func validRestPath(value string) bool {
	return strings.HasPrefix(value, "/") && !strings.ContainsAny(value, "?#\\ \n\t")
}

func restRouteList(body []jsToken) []javaRoute {
	if len(body) < 7 || javaName(body[:5]) != "returnList.of(" || javaMatchParen(body, 4) != len(body)-2 || body[len(body)-1].value != ";" {
		return nil
	}
	var routes []javaRoute
	for _, arg := range jsCallParts(body[5 : len(body)-2]) {
		if len(arg) < 7 || javaName(arg[:3]) != "newRoute(" || javaMatchParen(arg, 2) != len(arg)-1 {
			continue
		}
		parts := jsCallParts(arg[3 : len(arg)-1])
		if len(parts) != 2 || len(parts[1]) == 0 || len(parts[1]) > 31 {
			continue
		}
		verb := strings.TrimPrefix(javaName(parts[0]), "RestRequest.Method.")
		if !isHTTPMethod(verb) {
			continue
		}
		route := javaRoute{method: verb, line: arg[0].line}
		if len(parts[1]) == 1 && parts[1][0].literal {
			route.path = parts[1][0].value
			if !validRestPath(route.path) {
				continue
			}
		} else {
			route.expr = slices.Clone(parts[1])
		}
		routes = append(routes, route)
	}
	return routes
}

package discovery

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// RegistrationFile limits the history prefilter to application source.
func RegistrationFile(file string) bool {
	name := strings.ToLower(file)
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") || ignoredMarkerDirs[part] || skipDirs[part] {
			return false
		}
	}
	if isTestFile(path.Base(name)) {
		return false
	}
	switch path.Ext(name) {
	case ".go", ".java", ".py", ".ts", ".tsx", ".js", ".mjs", ".cjs", ".jsx", ".vue", ".rs":
		return true
	}
	return false
}

var maybeRegistration = regexp.MustCompile("(?i)[.](?:handle(?:func)?|get|post|put|delete|patch|head|options|trace)\\s*[(]")

// HistoryHTTPKeys collects file-local registration shapes and potential Go response keys.
// Confirm ownership and mounted paths against the full service before reporting.
func HistoryHTTPKeys(file, src string) []string {
	sig := newCodeSignals()
	history := map[string]bool{}
	switch path.Ext(strings.ToLower(file)) {
	case ".go":
		if !maybeRegistration.MatchString(src) && !strings.Contains(src, "json:") && !strings.Contains(src, "ResponseWriter") && !strings.Contains(src, ginPackage) {
			return nil
		}
		(&goSource{path: file, content: src}).http(sig, history)
	case ".vue":
		return nil // The script can call a client but cannot register a route here.
	case ".java":
		analyzeJavaRoutes(sig, file, src)
	case ".rs":
		if !strings.Contains(src, "axum") && !strings.Contains(src, "actix_web") {
			return nil
		}
		analyzeRustSource(sig, file, src)
	case ".py":
		sig.python.read(sig, file, src)
		sig.python.resolve(sig, "", nil)
		// An exported router can be mounted by a separate module.
		module := "./" + strings.TrimSuffix(strings.TrimSuffix(file, ".py"), "/__init__")
		for _, router := range sig.python.modules[module] {
			for _, r := range router.routes {
				sig.addRoute(r.method, router.prefix+r.path, file, r.line)
			}
		}
	default:
		if !strings.HasPrefix(path.Base(file), "route.") && !maybeRegistration.MatchString(src) {
			return nil
		}
		analyzeJSSource(sig, file, src)
	}
	out := history
	for route := range sig.locations {
		if key := reviewRouteShape(route); key != "" {
			out[key] = true
		}
	}
	// A tagged declaration may live far from the handler. Only a full
	// comparison can establish whether the type participates in a response.
	add := func(name string, m *responseMap) {
		if m == nil {
			return
		}
		for key := range m.keys {
			out["key:"+name+":"+key] = true
			if typ := m.jsonTypes[key]; typ != "" {
				out["json:"+name+":"+key+":"+typ] = true
			}
			if m.declared && !m.optional[key] {
				out["required:"+name+":"+key] = true
			}
		}
	}
	if strings.Contains(src, "json:") {
		for name, st := range sig.responses.models {
			if st != nil {
				add("type:"+name, st.keys)
			}
		}
	}
	addFunc := func(name string, fn *responseFunc) {
		if fn == nil {
			return
		}
		payload := func(m *responseMap, typ *structPayload) {
			add(name, m)
			if typ != nil && typ.anonymous != nil {
				add(name, typ.anonymous.keys)
			}
		}
		payload(fn.literal, fn.typed)
		for _, helper := range fn.helpers {
			for _, arg := range helper.args {
				payload(arg.literal, arg.typed)
			}
		}
	}
	for name, fn := range sig.responses.functions {
		addFunc(name, fn)
	}
	for route, location := range sig.locations {
		if inline := sig.responses.registrations[location].inline; inline != nil {
			addFunc("route:"+route, inline)
		}
	}
	return slices.Sorted(maps.Keys(out))
}

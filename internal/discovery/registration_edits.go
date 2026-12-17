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
	case ".go", ".java", ".py", ".ts", ".tsx", ".js", ".mjs", ".cjs", ".jsx":
		return true
	}
	return false
}

var maybeRegistration = regexp.MustCompile("(?i)[.](?:handle(?:func)?|get|post|put|delete|patch|head|options|trace)\\s*[(]")

// HistoryHTTPKeys collects file-local registration shapes and potential Go response keys.
// Confirm ownership and mounted paths against the full service before reporting.
func HistoryHTTPKeys(file, src string) []string {
	sig := newCodeSignals()
	switch path.Ext(strings.ToLower(file)) {
	case ".go":
		if !maybeRegistration.MatchString(src) && !(strings.Contains(src, "ResponseWriter") && strings.Contains(src, "map[")) {
			return nil
		}
		analyzeGoHTTP(sig, file, src)
	case ".java":
		analyzeJavaRoutes(sig, file, src)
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
	out := map[string]bool{}
	for route := range sig.locations {
		if key := reviewRouteShape(route); key != "" {
			out[key] = true
		}
	}
	// A map passed to a local helper could belong to a response.
	// Confirm the registration and writer in the full comparison.
	for name, fn := range sig.responses.functions {
		if fn == nil {
			continue
		}
		add := func(m *responseMap) {
			if m != nil {
				for key := range m.keys {
					out["key:"+name+":"+key] = true
				}
			}
		}
		add(fn.literal)
		for _, helper := range fn.helpers {
			for _, arg := range helper.args {
				add(arg.literal)
			}
		}
	}
	return slices.Sorted(maps.Keys(out))
}

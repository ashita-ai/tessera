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

// RegistrationShapes returns sorted, file-local HTTP method and path shapes.
// Confirm ownership and mounted paths against the full service before reporting.
func RegistrationShapes(file, src string) []string {
	sig := newCodeSignals()
	switch path.Ext(strings.ToLower(file)) {
	case ".go":
		if !maybeRegistration.MatchString(src) {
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
	return slices.Sorted(maps.Keys(out))
}

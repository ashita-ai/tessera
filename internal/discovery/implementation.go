package discovery

import (
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Compare registrations with the union of a service's owned documents. A
// client copy or a draft generated from those registrations is no baseline.
// Never infer a missing implementation from an incomplete source scan.
type documentedRoute struct {
	path  string
	op    domain.Operation
	codes []string
}

// ResponseCodes returns the read-only OpenAPI selectors for a unique match
// to a producer document. An inferred contract never supplies a baseline.
func (r *AutoDetectResult) ResponseCodes(m domain.RouteMatch) []string {
	return r.responseCodes[m]
}

type implementationIndex struct {
	paths           []string
	operations      map[string]documentedRoute
	unresolvedPaths map[string]bool
	swaggerBase     string
	invalid         bool
	unreadable      bool
}

// Some projects register the server prefix in a proxy, others in the app.
// Compare either spelling, ignoring nonliteral templates. Only Swagger 2
// declares a single base path for the entire document.
func serverPrefixes(raw string) ([]string, string) {
	var doc struct {
		Swagger  string
		BasePath string `yaml:"basePath"`
		Servers  []struct{ URL string }
	}
	prefixes := []string{""}
	if (!strings.Contains(raw, "servers") && !strings.Contains(raw, "basePath")) || openapi.UnmarshalDocument(raw, &doc) != nil {
		return prefixes, ""
	}
	if doc.Swagger == "2.0" {
		base := strings.TrimRight(doc.BasePath, "/")
		if strings.HasPrefix(base, "/") && path.Clean(base) == base && len(base) <= 2048 &&
			!strings.ContainsAny(base, "{}[]<>:*?#$\\ \t\r\n") {
			return append(prefixes, base), base
		}
		return prefixes, ""
	}
	for _, s := range doc.Servers {
		u, err := url.Parse(s.URL)
		if err == nil && strings.HasPrefix(u.Path, "/") && !strings.ContainsAny(u.Path, "{}") {
			if prefix := strings.TrimRight(u.Path, "/"); prefix != "" {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	return prefixes, ""
}

type calledOperation struct{ service, shape string }

// Keep implementation-only operations visible when source contains evidence
// on both sides of the call. Missing path keys are advisory even when a
// duplicate in another endpoint prevents strict publication.
func sourceCallers(deps []domain.InferredDepInfo) map[calledOperation]map[string]bool {
	out := map[calledOperation]map[string]bool{}
	for _, d := range deps {
		if d.Source != "code:http" || d.OperationKey == "" || d.OperationKey == "*" || d.Evidence == "" {
			continue
		}
		key := calledOperation{d.Producer, routeShape(d.OperationKey)}
		if out[key] == nil {
			out[key] = map[string]bool{}
		}
		out[key][d.Consumer] = true
	}
	return out
}

func compareImplementations(res *AutoDetectResult) ([]domain.RouteMatch, []domain.ImplementationFinding) {
	res.responseCodes = nil
	var matches []domain.RouteMatch
	var out []domain.ImplementationFinding
	indexes := map[string]*implementationIndex{}
	callers := sourceCallers(res.Dependencies)
	for _, spec := range res.Specs {
		if spec.Protocol != domain.ProtocolOpenAPI || strings.HasPrefix(spec.RelPath, "inferred:") {
			continue
		}
		name := spec.ServiceName
		idx := indexes[name]
		if idx == nil {
			idx = &implementationIndex{operations: map[string]documentedRoute{}}
			indexes[name] = idx
		}
		parsed, codes, err := openapi.ParseWithResponseCodes(spec.Content)
		if err != nil {
			// Keep the first parser diagnostic, including duplicate key line
			// numbers, without flooding the preview for a malformed document.
			lines := strings.SplitN(strings.TrimSpace(err.Error()), "\n", 3)
			message := strings.TrimSpace(lines[0])
			if len(lines) > 1 {
				message += " " + strings.TrimSpace(lines[1])
			}
			if r := []rune(message); len(r) > 320 {
				message = string(r[:320]) + "…"
			}
			out = append(out, domain.ImplementationFinding{Code: "INVALID_OPENAPI", ServiceName: name, SpecPath: spec.RelPath, Message: "Fix this document before publication. " + message})
			idx.invalid = true
			inv := inventory(spec, nil)
			if len(inv.operations) == 0 || !strings.Contains(err.Error(), "already defined at line") {
				idx.unreadable = true
				continue
			}
			idx.paths = append(idx.paths, spec.RelPath)
			prefixes, _ := serverPrefixes(spec.Content)
			for _, prefix := range prefixes {
				for p := range inv.unresolvedPaths {
					if idx.unresolvedPaths == nil {
						idx.unresolvedPaths = map[string]bool{}
					}
					idx.unresolvedPaths[routeShape(normalizeRoutePath(prefix+p))] = true
				}
				for key := range inv.operations {
					method, p, _ := strings.Cut(key, " ")
					idx.operations[routeShape(method+" "+normalizeRoutePath(prefix+p))] = documentedRoute{}
				}
			}
			continue
		}
		idx.paths = append(idx.paths, spec.RelPath)
		prefixes, base := serverPrefixes(spec.Content)
		idx.swaggerBase = base
		for _, prefix := range prefixes {
			for _, op := range parsed.Operations {
				key := routeShape(op.Method + " " + normalizeRoutePath(prefix+op.Path))
				if old, ok := idx.operations[key]; ok && (old.path != spec.RelPath || old.op.Key != op.Key) {
					// Several interfaces own this path. We can establish
					// coverage, but not the handler's response contract.
					idx.operations[key] = documentedRoute{}
				} else {
					idx.operations[key] = documentedRoute{path: spec.RelPath, op: op, codes: codes[op.Key]}
				}
			}
		}
	}
	for _, name := range sortedKeys(indexes) {
		idx := indexes[name]
		locations := res.RouteLocations[name]
		if idx.unreadable || len(locations) == 0 {
			continue
		}
		var specPath, base string
		if len(idx.paths) == 1 {
			specPath, base = idx.paths[0], idx.swaggerBase
		}
		var unmatched []string
		httpCount := 0
		for _, key := range sortedKeys(locations) {
			if !IsHTTPKey(key) {
				continue
			}
			httpCount++
			route, ok := idx.operations[routeShape(key)]
			if !ok {
				unmatched = append(unmatched, key)
				continue
			}
			if idx.invalid || route.path == "" {
				base = ""
				continue
			}
			if base != "" && routeShape(key) != routeShape(route.op.Method+" "+normalizeRoutePath(base+route.op.Path)) {
				base = "" // the application also registers unprefixed handlers
			}
			match := domain.RouteMatch{
				ServiceName: name, Route: key, Location: locations[key], Operation: route.op.Key, SpecPath: route.path,
			}
			matches = append(matches, match)
			if len(route.codes) > 0 {
				if res.responseCodes == nil {
					res.responseCodes = map[domain.RouteMatch][]string{}
				}
				res.responseCodes[match] = route.codes
			}
			if env := res.envelopes[name][key]; len(env.fields) > 0 {
				if msg := misplacedFields(env, route); msg != "" {
					out = append(out, domain.ImplementationFinding{Code: "RESPONSE_ENVELOPE_MISMATCH", ServiceName: name, Operation: route.op.Key, Location: env.location, SpecPath: route.path, Message: msg})
				}
			}
		}
		if httpCount == 0 {
			continue
		}
		if len(idx.operations) > 0 && len(unmatched) == httpCount {
			if idx.invalid {
				continue
			}
			out = append(out, domain.ImplementationFinding{Code: "ROUTE_PREFIX_UNVERIFIED", ServiceName: name, SpecPath: specPath, Message: fmt.Sprintf("None of the %d source routes matched this service’s OpenAPI operations. Check the mount prefix and document ownership.", httpCount)})
			continue
		}
		var uncalled []domain.ImplementationFinding
		for _, key := range unmatched {
			// A consistently mounted Swagger API need not document handlers
			// outside its base path, such as a UI on the same server.
			_, p, _ := strings.Cut(key, " ")
			if idx.unresolvedPaths[routeShape(p)] {
				continue
			}
			if base != "" && p != base && !strings.HasPrefix(p, base+"/") {
				continue
			}
			f := domain.ImplementationFinding{Code: "UNDOCUMENTED_ROUTE", ServiceName: name, Operation: key, SpecPath: specPath, Location: locations[key]}
			if names := sortedKeys(callers[calledOperation{name, routeShape(key)}]); len(names) > 0 {
				f.Code = "CALLED_ROUTE_UNDOCUMENTED"
				f.Message = fmt.Sprintf("Registered in source and called by %s. No matching OpenAPI path and method found.", strings.Join(names, ", "))
				if idx.invalid {
					f.Message += " Recheck after fixing the invalid document."
				}
				out = append(out, f)
			} else if !idx.invalid {
				f.Message = "Registered in source. Add it to OpenAPI if it is part of the public API."
				uncalled = append(uncalled, f)
			}
		}
		out = append(out, uncalled...)
	}
	return matches, out
}

package localreview

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"

	"github.com/ashita-ai/tessera/internal/discovery"
)

type registeredHandler struct{ service, file, name string }
type handlerRegistration struct {
	route, location string
	span            discovery.HandlerSpan
}

// A handler is a lead only if it has a single known registration in
// each revision. Sharing a function name across files is insufficient.
func uniqueHandlers(tree fs.FS, registrations map[string]map[string]string, services map[string]bool) map[registeredHandler]handlerRegistration {
	var locations []string
	for service, routes := range registrations {
		if services[service] {
			for _, loc := range routes {
				locations = append(locations, loc)
			}
		}
	}
	spans := discovery.GoRouteSpans(tree, locations)
	maps.Copy(spans, discovery.JSRouteSpans(tree, locations))
	maps.Copy(spans, discovery.PythonRouteSpans(tree, locations))
	maps.Copy(spans, discovery.JavaRouteSpans(tree, locations))
	out := map[registeredHandler]handlerRegistration{}
	for service, routes := range registrations {
		if !services[service] {
			continue
		}
		for route, loc := range routes {
			h, ok := spans[loc]
			if !ok || h.Name == "" || h.Name == "inline" || h.File == "" {
				continue
			}
			key := registeredHandler{service, h.File, h.Name}
			if _, dup := out[key]; dup || !safeContextHit(ContextHit{Producer: service, Operation: route, Registration: loc, Handler: h.Name, ServiceRoot: h.File}) {
				out[key] = handlerRegistration{}
				continue
			}
			out[key] = handlerRegistration{route, loc, h}
		}
	}
	return out
}

// Resolve a second set of handlers only when a service both lost and
// gained registrations. Read the base from Git, including sibling Go
// files used by the handler resolver. No checkout or source execution.
func annotateRouteMoves(ctx context.Context, dir, commit string, tree fs.FS, base, current map[string]map[string]string, removed []discovery.RouteRemoval) {
	lost := map[string]bool{}
	for _, r := range removed {
		lost[r.ServiceName] = true
	}
	old := map[reviewOperation]bool{}
	services := map[string]bool{}
	for service := range lost {
		for route := range base[service] {
			old[reviewOperation{service, discovery.NamedRouteShape(route)}] = true
		}
		for route := range current[service] {
			if !old[reviewOperation{service, discovery.NamedRouteShape(route)}] {
				services[service] = true
				break
			}
		}
	}
	if len(services) == 0 {
		return
	}
	files, dirs := map[string]bool{}, map[string]bool{}
	for service := range services {
		for _, loc := range base[service] {
			file, _ := routeLocation(loc)
			files[file] = true
			if path.Ext(file) == ".go" {
				dirs[path.Dir(file)] = true
			}
		}
	}
	include := func(name string) bool { return files[name] || path.Ext(name) == ".go" && dirs[path.Dir(name)] }
	var before map[registeredHandler]handlerRegistration
	if err := withSelectedSnapshot(ctx, dir, commit, include, func(baseTree fs.FS) error {
		before = uniqueHandlers(baseTree, base, services)
		return ctx.Err()
	}); err != nil {
		return
	}
	after := uniqueHandlers(tree, current, services)
	byRoute := map[reviewOperation]*discovery.RouteMove{}
	for key, b := range before {
		a := after[key]
		if b.route == "" || a.route == "" || old[reviewOperation{key.service, discovery.NamedRouteShape(a.route)}] {
			continue
		}
		byRoute[reviewOperation{key.service, b.route}] = &discovery.RouteMove{Route: a.route, Registration: a.location, BaseHandler: b.span, TargetHandler: a.span}
	}
	for i, r := range removed {
		removed[i].PossibleMove = byRoute[reviewOperation{r.ServiceName, r.Route}]
	}
}

func routeMoveAction(m *discovery.RouteMove) string {
	return fmt.Sprintf("Check %s at %s. It now registers %s. Test both requests and verify that old callers can migrate before retiring the previous route.", m.Route, m.Registration, m.TargetHandler.Name)
}

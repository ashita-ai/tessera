package discovery

import (
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// An unassigned root document gets a repository placeholder during the file
// walk. Replace it before caller matching and draft generation, and only if it
// has no independent service identity, implementation or dependencies.
func alignRootDocument(res *AutoDetectResult, signals map[string]*codeSignals, svcs map[string]*serviceRecord, apps []*serviceRecord) []*serviceRecord {
	if len(res.Specs) != 1 {
		return apps
	}
	spec := &res.Specs[0]
	root := svcs[spec.ServiceName]
	if spec.declared || spec.Protocol != domain.ProtocolOpenAPI || strings.Contains(spec.RelPath, "/") ||
		root == nil || root.source != "repo" || root.rootPath != "" || root.language != "" || len(root.deps) != 0 {
		return apps
	}
	sig := signals[root.name]
	if sig == nil || len(sig.routes)+len(sig.calls)+len(sig.envVars)+len(sig.databases)+len(sig.queues)+len(sig.externalAPIs) > 0 {
		return apps
	}
	for _, rec := range svcs {
		if rec.deps[root.name] {
			return apps
		}
		if s := signals[rec.name]; s != nil {
			for host := range s.calledHosts {
				if strings.EqualFold(strings.TrimSuffix(host, "."), root.name) {
					return apps
				}
			}
			for _, call := range s.calls {
				if strings.EqualFold(strings.TrimSuffix(call.host, "."), root.name) {
					return apps
				}
			}
			for key := range s.calledEnvRef {
				if slices.Contains(rec.envServices(key, svcs), root.name) {
					return apps
				}
			}
		}
	}
	contract, err := openapi.New().Parse(spec.Content)
	if err != nil {
		return apps
	}
	prefixes, _ := serverPrefixes(spec.Content)
	owner := documentOwner(contract.Operations, prefixes, signals, apps)
	if owner == nil || owner.source == "tessera.yaml" || owner.rootPath == "" || len(owner.ifaces) != 0 {
		return apps
	}
	stem := strings.TrimSuffix(spec.RelPath, path.Ext(spec.RelPath))
	spec.ServiceName = owner.name
	spec.InterfaceName = deriveInterfaceName(owner.name, stem, spec.Protocol, map[string]map[string]bool{owner.name: owner.ifaces})
	delete(svcs, root.name)
	delete(signals, root.name)
	return slices.DeleteFunc(apps, func(rec *serviceRecord) bool { return rec == root })
}

// Require two distinct non-probe paths and every declared operation under
// one consistent prefix. A second full match leaves the document detached.
func documentOwner(ops []domain.Operation, prefixes []string, signals map[string]*codeSignals, apps []*serviceRecord) *serviceRecord {
	// Avoid expanding an arbitrary list of servers for a heuristic match.
	if len(ops) < 2 || len(prefixes) > 16 {
		return nil
	}
	paths := map[string]bool{}
	declared := map[string]string{}
	required := make([][]string, len(prefixes))
	for i, prefix := range prefixes {
		for _, op := range ops {
			shape := routeShape(normalizeRoutePath(prefix + op.Path))
			key := op.Method + " " + shape
			if previous, ok := declared[key]; ok && previous != op.Key {
				return nil // competing templates or overlapping base paths
			}
			if prefix == "" && !isProbe(key) && shape != "/" {
				paths[shape] = true
			}
			declared[key] = op.Key
			required[i] = append(required[i], key)
		}
	}
	if len(paths) < 2 {
		return nil
	}
	var owner *serviceRecord
	for _, rec := range apps {
		sig := signals[rec.name]
		if rec.kind != domain.NodeService || sig == nil || len(sig.routes) < len(ops) {
			continue
		}
		registered := map[string]int{}
		for key := range sig.routes {
			registered[routeShape(key)]++
		}
		for _, keys := range required {
			if slices.ContainsFunc(keys, func(key string) bool { return registered[key] != 1 }) {
				continue
			}
			if owner != nil {
				return nil
			}
			owner = rec
			break
		}
	}
	return owner
}

// compareImplementations emits links only when the operation is unique.
// Use the contract key for review and impact, keeping registration locations
// and unlinked source calls in their original spelling.
func linkRouteCallers(deps []domain.InferredDepInfo, matches []domain.RouteMatch) bool {
	aliases := map[calledOperation]string{}
	for _, m := range matches {
		if m.Route != m.Operation {
			aliases[calledOperation{m.ServiceName, m.Route}] = m.Operation
		}
	}
	changed := false
	for i, d := range deps {
		if d.Source == "code:http" {
			if op := aliases[calledOperation{d.Producer, d.OperationKey}]; op != "" {
				deps[i].OperationKey = op
				changed = true
			}
		}
	}
	return changed
}

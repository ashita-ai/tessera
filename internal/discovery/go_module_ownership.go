package discovery

import (
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

type goModuleScope struct {
	modDir      string
	modSvcName  string
	services    []*serviceRecord
	importers   map[string][]*serviceRecord // normalized pkg dir -> importing Go services
	fallback    *serviceRecord
	fallbackSet bool
}

type goModuleOwnership struct {
	root         fs.FS
	scopes       map[string]*goModuleScope // normalized modDir -> scope
	svcs         map[string]*serviceRecord
	signalsBySvc map[string]*codeSignals
	appServices  *[]*serviceRecord
	goRoutes     *goRouteIndex
	ensureSvc    func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord
}

func buildGoModuleOwnership(
	root fs.FS,
	absRoot string,
	goRoutes *goRouteIndex,
	svcs map[string]*serviceRecord,
	goServices []*serviceRecord,
	ownerByDir map[string]*serviceRecord,
	signalsBySvc map[string]*codeSignals,
	appServices *[]*serviceRecord,
	ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord,
) *goModuleOwnership {
	if len(goServices) < 2 {
		return nil
	}
	if goRoutes.modules == nil {
		goRoutes.index()
	}
	if len(goRoutes.modules) == 0 {
		return nil
	}

	// Build normalized module dir -> module path map
	modPaths := map[string]string{}
	for rawDir, mod := range goRoutes.modules {
		if mod.Name != "" {
			modPaths[normalizeRelPath(rawDir)] = mod.Name
		}
	}
	if len(modPaths) == 0 {
		return nil
	}

	nearestMod := func(dir string) (string, bool) {
		for d := normalizeRelPath(dir); ; d = normalizeRelPath(path.Dir(d)) {
			if _, ok := modPaths[d]; ok {
				return d, true
			}
			if d == "" {
				return "", false
			}
		}
	}

	// Group Go services by their nearest enclosing Go module
	svcsByMod := map[string][]*serviceRecord{}
	for _, svc := range goServices {
		if svc.rootPath == "" {
			continue
		}
		if modDir, ok := nearestMod(svc.rootPath); ok {
			svcsByMod[modDir] = append(svcsByMod[modDir], svc)
		}
	}

	scopes := map[string]*goModuleScope{}
	for modDir, modSvcs := range svcsByMod {
		if len(modSvcs) < 2 {
			continue
		}
		if ownerByDir[modDir] != nil {
			continue
		}
		sort.Slice(modSvcs, func(i, j int) bool { return modSvcs[i].name < modSvcs[j].name })
		modPath := modPaths[modDir]

		// Parse imports for all packages belonging to this module
		pkgImports := map[string]map[string]bool{}
		fset := token.NewFileSet()
		for rawPkgDir, pkg := range goRoutes.packages {
			pkgDir := normalizeRelPath(rawPkgDir)
			if ownerMod, ok := nearestMod(pkgDir); !ok || ownerMod != modDir {
				continue
			}
			for _, relFile := range pkg.files {
				raw, ok := readCandidate(root, relFile, 1<<20)
				if !ok {
					continue
				}
				file, err := parser.ParseFile(fset, relFile, raw, parser.ImportsOnly)
				if err != nil {
					continue
				}
				for _, imp := range file.Imports {
					impPath, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						continue
					}
					var targetDir string
					if impPath == modPath {
						targetDir = modDir
					} else if rest, ok := strings.CutPrefix(impPath, modPath+"/"); ok {
						targetDir = joinRel(modDir, rest)
					} else {
						continue
					}
					if pkgImports[pkgDir] == nil {
						pkgImports[pkgDir] = map[string]bool{}
					}
					pkgImports[pkgDir][targetDir] = true
				}
			}
		}

		// Compute transitive reachability from each Go service rootPath
		importers := map[string][]*serviceRecord{}
		for _, svc := range modSvcs {
			visited := map[string]bool{}
			var queue []string
			for pkgDir := range pkgImports {
				if pkgDir == svc.rootPath || strings.HasPrefix(pkgDir, svc.rootPath+"/") {
					if !visited[pkgDir] {
						visited[pkgDir] = true
						queue = append(queue, pkgDir)
					}
				}
			}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				for next := range pkgImports[cur] {
					if !visited[next] {
						visited[next] = true
						queue = append(queue, next)
						importers[next] = append(importers[next], svc)
					}
				}
			}
		}
		for pkgDir, list := range importers {
			sort.Slice(list, func(i, j int) bool { return list[i].name < list[j].name })
			importers[pkgDir] = list
		}

		modSvcName := deriveGoModuleServiceName(modPath)
		if modSvcName == "" {
			if modDir != "" {
				modSvcName = filepath.Base(modDir)
			} else {
				modSvcName = filepath.Base(absRoot)
			}
		}

		scopes[modDir] = &goModuleScope{
			modDir:     modDir,
			modSvcName: modSvcName,
			services:   modSvcs,
			importers:  importers,
		}
	}
	if len(scopes) == 0 {
		return nil
	}
	return &goModuleOwnership{
		root:         root,
		scopes:       scopes,
		svcs:         svcs,
		signalsBySvc: signalsBySvc,
		appServices:  appServices,
		goRoutes:     goRoutes,
		ensureSvc:    ensureSvc,
	}
}

func (g *goModuleOwnership) ownersFor(relPath string) []*serviceRecord {
	if g == nil || len(g.scopes) == 0 {
		return nil
	}
	pkgDir := normalizeRelPath(path.Dir(relPath))
	var scope *goModuleScope
	for d := pkgDir; ; d = normalizeRelPath(path.Dir(d)) {
		if sc, ok := g.scopes[d]; ok {
			scope = sc
			break
		}
		if d == "" {
			break
		}
	}
	if scope == nil {
		return nil
	}
	if importers := scope.importers[pkgDir]; len(importers) > 0 {
		return importers
	}
	// Check ancestor package dir if file is in a subdirectory
	for d := normalizeRelPath(path.Dir(pkgDir)); d != "" && d != scope.modDir; d = normalizeRelPath(path.Dir(d)) {
		if importers := scope.importers[d]; len(importers) > 0 {
			return importers
		}
	}
	if fb := g.fallbackFor(scope); fb != nil {
		return []*serviceRecord{fb}
	}
	return nil
}

func (g *goModuleOwnership) fallbackFor(scope *goModuleScope) *serviceRecord {
	if scope.fallbackSet {
		return scope.fallback
	}
	scope.fallbackSet = true
	// Prefer an existing Go service in this module matching the module name
	for _, svc := range scope.services {
		if strings.EqualFold(svc.name, scope.modSvcName) {
			scope.fallback = svc
			return svc
		}
	}
	if existing := g.svcs[scope.modSvcName]; existing != nil && existing.kind == domain.NodeService && !existing.imageOnly {
		if g.signalsBySvc[existing.name] == nil {
			sig := newCodeSignals()
			sig.goRoutes = g.goRoutes
			g.signalsBySvc[existing.name] = sig
			*g.appServices = append(*g.appServices, existing)
		}
		scope.fallback = existing
		return existing
	}
	if scope.modSvcName != "" && scope.modSvcName != "." && scope.modSvcName != "/" {
		rec := g.ensureSvc(scope.modSvcName, scope.modDir, "code-marker", domain.NodeService)
		if rec != nil {
			if rec.language == "" {
				rec.language = "go"
			}
			if g.signalsBySvc[rec.name] == nil {
				sig := newCodeSignals()
				sig.goRoutes = g.goRoutes
				g.signalsBySvc[rec.name] = sig
				*g.appServices = append(*g.appServices, rec)
			}
			scope.fallback = rec
			return rec
		}
	}
	if len(scope.services) > 0 {
		scope.fallback = scope.services[0]
		return scope.fallback
	}
	return nil
}

// reconcileKubeCodeMarkerServices merges Kubernetes workloads like `<svc>-api`
// with their matching local code-marker service `<svc>` when `<svc>` has routes
// or specs while the Kubernetes workload has none, keeping one canonical service
// with all K8s bindings, aliases, env vars, and endpoints intact.
func reconcileKubeCodeMarkerServices(
	svcs map[string]*serviceRecord,
	appServices *[]*serviceRecord,
	signalsBySvc map[string]*codeSignals,
	res *AutoDetectResult,
) {
	roleSuffixes := []string{"-api", "-server", "-service", "-svc", "-backend", "-app", "-web"}
	hasRoutesOrSpecs := func(rec *serviceRecord) bool {
		if len(rec.ifaces) > 0 {
			return true
		}
		if sig := signalsBySvc[rec.name]; sig != nil && len(sig.routes) > 0 {
			return true
		}
		return false
	}

	matchesEvidence := func(kubeRec, codeRec *serviceRecord, suffix string) bool {
		target := strings.ToLower(codeRec.name)
		kubeName := strings.ToLower(kubeRec.name)
		if kubeRec.image != "" {
			_, imgBase := normalizeImageRef(kubeRec.image)
			if imgBase == target || imgBase == kubeName || strings.HasPrefix(imgBase, target+"-") {
				return true
			}
		}
		for _, arg := range kubeRec.kubeArgs {
			lowerArg := strings.ToLower(arg)
			if strings.Contains(lowerArg, target) {
				return true
			}
		}
		for _, dir := range kubeRec.kubeManifestDirs {
			for seg := range strings.SplitSeq(strings.ToLower(dir), "/") {
				if seg == target {
					return true
				}
			}
		}
		return suffix == "-api"
	}

	rewrites := map[string]string{}
	for _, name := range sortedKeys(svcs) {
		kubeRec := svcs[name]
		if kubeRec == nil || kubeRec.source != "kubernetes" || kubeRec.kind != domain.NodeService || kubeRec.hasExplicitR {
			continue
		}
		if hasRoutesOrSpecs(kubeRec) {
			continue
		}
		// Only reconcile K8s workloads that don't own a distinct local code directory
		if kubeRec.rootPath != "" {
			isManifestDir := false
			for _, md := range kubeRec.kubeManifestDirs {
				if kubeRec.rootPath == md {
					isManifestDir = true
					break
				}
			}
			if !isManifestDir {
				continue
			}
		}
		lowerName := strings.ToLower(kubeRec.name)
		var matched *serviceRecord
		ambiguous := false
		for _, suffix := range roleSuffixes {
			stem, ok := strings.CutSuffix(lowerName, suffix)
			if !ok || stem == "" {
				continue
			}
			for _, candName := range sortedKeys(svcs) {
				cand := svcs[candName]
				if cand == nil || cand == kubeRec || cand.kind != domain.NodeService || cand.imageOnly {
					continue
				}
				if !strings.EqualFold(cand.name, stem) || !hasRoutesOrSpecs(cand) {
					continue
				}
				if !matchesEvidence(kubeRec, cand, suffix) {
					continue
				}
				if matched != nil && matched != cand {
					ambiguous = true
					break
				}
				matched = cand
			}
			if ambiguous {
				break
			}
		}
		if matched == nil || ambiguous {
			continue
		}

		// Merge Kubernetes workload metadata, bindings, aliases, env vars, and signals onto canonical service
		mergeServiceRecords(matched, kubeRec)
		if matched.aliases == nil {
			matched.aliases = map[string]string{}
		}
		aliasNS := ""
		if len(kubeRec.kubeNamespaces) == 1 {
			for ns := range kubeRec.kubeNamespaces {
				aliasNS = ns
			}
		}
		if _, exists := matched.aliases[kubeRec.name]; !exists {
			matched.aliases[kubeRec.name] = aliasNS
		}
		if srcSig, dstSig := signalsBySvc[kubeRec.name], signalsBySvc[matched.name]; srcSig != nil && dstSig != nil {
			maps.Copy(dstSig.envVars, srcSig.envVars)
			maps.Copy(dstSig.databases, srcSig.databases)
			maps.Copy(dstSig.queues, srcSig.queues)
			maps.Copy(dstSig.externalAPIs, srcSig.externalAPIs)
			maps.Copy(dstSig.opaqueOrigins, srcSig.opaqueOrigins)
			maps.Copy(dstSig.explicitInfra, srcSig.explicitInfra)
			for k, v := range srcSig.calledHosts {
				if dstSig.calledHosts[k] == "" {
					dstSig.calledHosts[k] = v
				}
			}
			for k, v := range srcSig.calledEnvRef {
				if dstSig.calledEnvRef[k] == "" {
					dstSig.calledEnvRef[k] = v
				}
			}
			dstSig.calls = append(dstSig.calls, srcSig.calls...)
		}
		rewrites[kubeRec.name] = matched.name
		delete(svcs, kubeRec.name)
		delete(signalsBySvc, kubeRec.name)
	}
	if len(rewrites) == 0 {
		return
	}

	// Update appServices list
	keptApps := (*appServices)[:0]
	for _, rec := range *appServices {
		if _, removed := rewrites[rec.name]; !removed {
			keptApps = append(keptApps, rec)
		}
	}
	*appServices = keptApps

	// Rewrite Kubernetes service bindings
	for k, target := range res.serviceBindings {
		if to, ok := rewrites[target]; ok {
			res.serviceBindings[k] = to
		}
	}

	// Rewrite rec.deps across all services
	for _, rec := range svcs {
		for from, to := range rewrites {
			if rec.deps[from] {
				delete(rec.deps, from)
				if to != rec.name {
					rec.deps[to] = true
				}
			}
		}
	}

	// Rewrite existing dependencies & call sites (dropping self-edges)
	rewriteDeps := func(in []domain.InferredDepInfo) []domain.InferredDepInfo {
		out := in[:0]
		for _, d := range in {
			if to, ok := rewrites[d.Consumer]; ok {
				d.Consumer = to
			}
			if to, ok := rewrites[d.Producer]; ok {
				d.Producer = to
			}
			if d.Consumer == d.Producer {
				continue
			}
			out = append(out, d)
		}
		return out
	}
	res.Dependencies = rewriteDeps(res.Dependencies)
	res.CallSites = rewriteDeps(res.CallSites)
	for i := range res.Endpoints {
		if to, ok := rewrites[res.Endpoints[i].ServiceName]; ok {
			res.Endpoints[i].ServiceName = to
		}
	}
	for i := range res.OutboundCalls {
		if to, ok := rewrites[res.OutboundCalls[i].Consumer]; ok {
			res.OutboundCalls[i].Consumer = to
		}
	}
}

package discovery

import (
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// AutoDetectOptions controls how AutoDetect scans a repository or directory.
type AutoDetectOptions struct {
	SpecPaths           []string
	SynthesizeContracts bool
	reviewProbes        probeIndex
}

// codeSignals accumulates everything detected from source code and config files for one service.
type codeSignals struct {
	rest             javaRestIndex
	goRoutes         *goRouteIndex
	responses        goResponses
	python           pythonRoutes
	pyModels         pythonModels
	pyResponseModels map[string]*pyType
	js               jsRoutes
	clients          jsClientIndex
	language         string
	routes           map[string]bool
	locations        map[string]string
	duplicateRoutes  map[string]bool
	calls            []httpCall
	sdkRequests      []sdkRequest
	sdkMethods       map[string][]SDKMethod
	sdkOperations    map[string]bool // generated SDK surface, never evidence of a call
	envVars          map[string]bool
	databases        map[string]bool
	configuredDB     map[string]string // environment lookup -> database technology
	opaqueOrigins    map[string]bool   // destinations whose base path cannot be inferred
	explicitInfra    map[string]bool   // technologies already addressed by a deployment
	queues           map[string]bool
	externalAPIs     map[string]bool
	calledHosts      map[string]string // host -> evidence
	calledEnvRef     map[string]string // envKey -> evidence
	corsEnvVars      map[string]bool   // env keys referenced inside CORS middleware / allow_origins
	nonCorsEnvVars   map[string]bool   // env keys referenced outside CORS contexts
	rustTonicImpls   []rustTonicImpl
	callsLocalAPI    bool
}

func newCodeSignals() *codeSignals {
	return &codeSignals{
		routes:        map[string]bool{},
		locations:     map[string]string{},
		envVars:       map[string]bool{},
		databases:     map[string]bool{},
		opaqueOrigins: map[string]bool{},
		explicitInfra: map[string]bool{},
		queues:        map[string]bool{},
		externalAPIs:  map[string]bool{},
		calledHosts:   map[string]string{},
		calledEnvRef:  map[string]string{},
	}
}

func (sig *codeSignals) setPyResponseModel(routeKey string, rt *pyType) {
	if routeKey == "" || rt == nil {
		return
	}
	if sig.pyResponseModels == nil {
		sig.pyResponseModels = map[string]*pyType{}
	}
	if _, exists := sig.pyResponseModels[routeKey]; !exists {
		sig.pyResponseModels[routeKey] = rt
	}
}

// Route extraction patterns
var (
	reGoFramework = regexp.MustCompile(`\.(GET|POST|PUT|PATCH|DELETE|Get|Post|Put|Patch|Delete)\(\s*"(/[^"\s]*)"`)
	reGoGRPCReg   = regexp.MustCompile(`Register([A-Z][A-Za-z0-9_]+)Server\(`)
	reGoGenerated = regexp.MustCompile(`(?m)^// Code generated\b`)
)

func isGeneratedGoFile(relPath, content string) bool {
	if strings.HasSuffix(strings.ToLower(relPath), ".pb.go") {
		return true
	}
	header := content
	if len(header) > 1024 {
		header = header[:1024]
	}
	return reGoGenerated.MatchString(header)
}

// Env var and import extraction patterns
var (
	reGoEnv    = regexp.MustCompile(`(?:os\.Getenv|os\.LookupEnv|envOr)\(\s*"([A-Z][A-Z0-9_]{1,})"`)
	reJSEnvDot = regexp.MustCompile(`(?:process\.env|import\.meta\.env)\.([A-Z][A-Z0-9_]{1,})\b`)
	reJSEnvIdx = regexp.MustCompile(`process\.env\[\s*['"]([A-Z][A-Z0-9_]{1,})['"]\s*\]`)
	rePyEnv    = regexp.MustCompile(`(?:os\.getenv|os\.environ\.get)\(\s*['"]([A-Z][A-Z0-9_]{1,})['"]`)
	rePyEnvIdx = regexp.MustCompile(`os\.environ\[\s*['"]([A-Z][A-Z0-9_]{1,})['"]\s*\]`)

	reJSImportLine = regexp.MustCompile(`(?m)(?:from\s+|require\(\s*)['"]([^'"]+)['"]`)
	reFrontendAPI  = regexp.MustCompile(`(?:fetch\(\s*['"\x60]/(api|v1)/|proxy\s*:\s*\{)`)
)

// analyzeCodebase performs deep static analysis of source files, manifests, and config files
// to extract exposed routes, required env vars, databases, queues, external APIs, outgoing
// service calls, git contributors, and synthesized draft OpenAPI specs.
func analyzeCodebase(
	root fs.FS,
	svcs map[string]*serviceRecord,
	ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord,
	addDep func(domain.InferredDepInfo),
	res *AutoDetectResult,
	synthesizeContracts bool,
	unclaimed map[string]bool,
	readOwners func(string) ([]string, error),
) {
	absRoot := res.RootDir
	signalsBySvc := map[string]*codeSignals{}
	appServices := []*serviceRecord{}
	goServices := []*serviceRecord{}
	byDir := map[string][]string{}

	goRoutes := &goRouteIndex{root: root}
	rootBase := filepath.Base(absRoot)
	hasNonKubeRoot := false
	for _, rec := range svcs {
		if rec.kind == domain.NodeService && !rec.imageOnly && rec.rootPath == "" && (rec.source != "kubernetes" || rec.hasExplicitR) {
			hasNonKubeRoot = true
			break
		}
	}
	for _, rec := range svcs {
		if rec.kind == domain.NodeService && !rec.imageOnly {
			sig := newCodeSignals()
			sig.goRoutes = goRoutes
			for _, kr := range rec.kubeRoutes {
				sig.routes[kr] = true
			}
			signalsBySvc[rec.name] = sig
			appServices = append(appServices, rec)
			if rec.language == "go" || strings.HasPrefix(rec.rootPath, "cmd/") {
				goServices = append(goServices, rec)
			}
			if rec.rootPath == "" && rec.source == "kubernetes" && !rec.hasExplicitR &&
				(hasNonKubeRoot || !strings.EqualFold(rec.name, rootBase)) {
				continue
			}
			byDir[rec.rootPath] = append(byDir[rec.rootPath], rec.name)
		}
	}
	// Resolve shared roots once. Without a unique owner, avoid assigning
	// every source file to the alphabetically first worker.
	ownerByDir := map[string]*serviceRecord{}
	for dir, names := range byDir {
		hint := filepath.Base(dir)
		if dir == "" {
			hint = filepath.Base(absRoot)
		}
		owner := projectOwner(names, svcs, hint)
		if owner == "" {
			var identified []string
			for _, name := range names {
				if len(svcs[name].ifaces) > 0 {
					identified = append(identified, name)
				}
			}
			if len(identified) == 1 {
				owner = identified[0]
			}
		}
		ownerByDir[dir] = svcs[owner]
	}
	// Deterministic ordering for appServices
	sort.Slice(appServices, func(i, j int) bool { return appServices[i].name < appServices[j].name })
	if len(appServices) == 0 {
		return
	}

	// Seed env vars already parsed from docker-compose & k8s into each service's signals
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		// Deployment endpoints were resolved in their namespace. Reuse
		// infrastructure hints without adding unscoped host or key guesses.
		for _, ev := range rec.envVars {
			key := strings.TrimSpace(ev.key)
			if key == "" || ignoredEnvVars[key] {
				continue
			}
			sig.envVars[key] = true
			if isCORSEnvVar(key) {
				continue
			}
			upper := strings.ToUpper(key)
			if _, explicit := rec.destinations[upper]; !explicit {
				checkEnvKeyAndValue(sig, key, ev.value)
				continue
			}
			infra := newCodeSignals()
			checkEnvKeyAndValue(infra, key, ev.value)
			maps.Copy(sig.databases, infra.databases)
			maps.Copy(sig.queues, infra.queues)
			maps.Copy(sig.externalAPIs, infra.externalAPIs)
			_, host, url := strings.Cut(ev.value, "://")
			if !url {
				host = ev.value
			}
			if addressKey.MatchString(upper) || upper == "PGHOST" || url {
				maps.Copy(sig.explicitInfra, infra.databases)
				maps.Copy(sig.explicitInfra, infra.queues)
				if strings.ContainsAny(strings.TrimRight(host, "/"), "/?#") {
					sig.opaqueOrigins[upper] = true
				}
			}
		}
	}

	goModOwners := buildGoModuleOwnership(root, absRoot, goRoutes, svcs, goServices, ownerByDir, signalsBySvc, &appServices, ensureSvc)

	// Assign a file path to its owning application service(s)
	assignFileToServices := func(relPath string) []*serviceRecord {
		for dir := normalizeRelPath(filepath.Dir(relPath)); dir != ""; dir = normalizeRelPath(filepath.Dir(dir)) {
			if owner, ok := ownerByDir[dir]; ok {
				if owner == nil {
					return nil
				}
				return []*serviceRecord{owner}
			}
			if unclaimed[dir] {
				return nil
			}
		}
		if owner, ok := ownerByDir[""]; ok {
			if owner == nil {
				return nil
			}
			return []*serviceRecord{owner}
		}
		ext := strings.ToLower(filepath.Ext(relPath))
		base := strings.ToLower(filepath.Base(relPath))
		if ext == ".go" || base == "go.mod" {
			if owners := goModOwners.ownersFor(relPath); len(owners) > 0 {
				return owners
			}
		}
		if workspace, ok := root.(workspaceFS); ok {
			if owner := workspace.fallbackOwner(relPath); owner != nil {
				return []*serviceRecord{owner}
			}
			return nil
		}
		if (ext == ".go" || base == "go.mod") && len(goServices) == 1 {
			return []*serviceRecord{goServices[0]}
		}
		if len(appServices) == 1 {
			return []*serviceRecord{appServices[0]}
		}
		return nil
	}

	var messages javaMessages
	grpcCalls := newGRPCCalls(res.Specs, svcs)
	queueContracts := newQueueContractIndex(svcs)
	workflowContracts := newWorkflowContractIndex(svcs)
	// Walk files for deep code & config analysis
	_ = fs.WalkDir(root, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && rel != ".") {
				return fs.SkipDir
			}
			if rel != "." && (name == "testdata" || name == "test" || name == "tests" || name == "__tests__" || name == "fixtures" || name == "examples") {
				return fs.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		base := d.Name()
		lowerBase := strings.ToLower(base)
		ext := strings.ToLower(filepath.Ext(base))

		// Skip test files for source analysis
		if isTestFile(rel) {
			return nil
		}

		isManifest := lowerBase == "tsconfig.json" || lowerBase == "jsconfig.json" || lowerBase == "go.mod" || lowerBase == "package.json" || lowerBase == "pyproject.toml" || lowerBase == "requirements.txt" || lowerBase == "cargo.toml"
		isDotEnv := lowerBase == ".env.example" || lowerBase == ".env.sample" || lowerBase == ".env.template" || lowerBase == ".env.local.example"
		isCode := ext == ".go" || ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs" || ext == ".py" || ext == ".java" || ext == ".cs" || ext == ".kt" || ext == ".rs"

		if !isManifest && !isDotEnv && !isCode && ext != ".vue" {
			return nil
		}

		recs := assignFileToServices(rel)
		if len(recs) == 0 {
			return nil
		}

		rawBytes, ok := readCandidate(root, rel, 1<<20)
		if !ok {
			return nil
		}
		content := string(rawBytes)
		for _, rec := range recs {
			sig := signalsBySvc[rec.name]
			if isCode {
				grpcCalls.observe(rec.name, rel, content)
				if ext != ".py" && ext != ".go" {
					queueContracts.observe(rec.name, rel, content)
					workflowContracts.observe(rec.name, rel, content)
				}
			}

			switch {
			case lowerBase == "go.mod":
				if rec.language == "" {
					rec.language = "go"
				}
				analyzeGoMod(sig, content)
				sig.responses.module(rel, content)
			case lowerBase == "tsconfig.json" || lowerBase == "jsconfig.json":
				sig.clients.config(rel, rawBytes)
			case ext == ".vue":
				sig.clients.vue(rel, content)
			case lowerBase == "package.json":
				analyzePackageJSON(sig, rec, rawBytes)
			case lowerBase == "pyproject.toml" || lowerBase == "requirements.txt":
				if rec.language == "" {
					rec.language = "python"
				}
				analyzePythonManifest(sig, content)
			case lowerBase == "cargo.toml":
				if rec.language == "" {
					rec.language = "rust"
				}
				analyzeCargoManifest(sig, content)
			case isDotEnv:
				analyzeDotEnv(sig, content)
			case ext == ".go":
				if rec.language == "" {
					rec.language = "go"
				}
				if src := analyzeGoSource(sig, rel, content); src != nil {
					queueContracts.observeGo(rec.name, src)
					workflowContracts.observeGo(rec.name, src)
				}
			case ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs":
				if rec.language == "" {
					if ext == ".ts" || ext == ".tsx" {
						rec.language = "typescript"
					} else {
						rec.language = "javascript"
					}
				}
				analyzeJSSource(sig, rel, content)
			case ext == ".py":
				if rec.language == "" {
					rec.language = "python"
				}
				observePythonSDK(sig, rel, content)
				sig.pythonSDKRequests(rel, content)
				py := analyzePythonSource(sig, rel, content)
				queueContracts.observePython(rec.name, rel, py)
				workflowContracts.observePython(rec.name, rel, py)
			case ext == ".java":
				if rec.language == "" {
					rec.language = "java"
				}
				messages.observe(rec.name, rel, content)
				analyzeJavaRoutes(sig, rel, content)
				analyzeJavaHTTP(sig, rel, content)
			case ext == ".cs":
				if rec.language == "" {
					rec.language = "csharp"
				}
			case ext == ".kt":
				if rec.language == "" {
					rec.language = "kotlin"
				}
			case ext == ".rs":
				if rec.language == "" {
					rec.language = "rust"
				}
				analyzeRustSource(sig, rel, content)
			}
			if isCode && len(rec.configs) > 0 {
				rec.readConfiguredTargets(sig, res.serviceBindings, rel, content)
			}
		}
		return nil
	})

	res.MessageSites = messages.resolve()

	sort.Slice(appServices, func(i, j int) bool { return appServices[i].name < appServices[j].name })
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		sig.rest.resolve(root, sig, res)
		sig.python.resolve(sig, rec.name, res.Specs)
		sig.js.resolve(sig)
		sig.clients.resolve()
	}
	reconcileKubeCodeMarkerServices(svcs, &appServices, signalsBySvc, res)

	// Suppress dependency edges from env vars referenced exclusively inside CORS middleware / allow_origins
	corsOnlyEnvs := map[string]map[string]bool{}
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		for _, call := range sig.calls {
			if call.env != "" {
				if sig.nonCorsEnvVars == nil {
					sig.nonCorsEnvVars = map[string]bool{}
				}
				sig.nonCorsEnvVars[strings.ToUpper(strings.TrimSpace(call.env))] = true
			}
		}
		for key := range sig.corsEnvVars {
			if sig.nonCorsEnvVars[key] {
				continue
			}
			delete(sig.calledEnvRef, key)
			if corsOnlyEnvs[rec.name] == nil {
				corsOnlyEnvs[rec.name] = map[string]bool{}
			}
			corsOnlyEnvs[rec.name][key] = true
		}
	}
	if len(corsOnlyEnvs) > 0 {
		keptDeps := res.Dependencies[:0]
		for _, d := range res.Dependencies {
			if (d.Source == "docker-compose:env" || d.Source == "kubernetes:env") && strings.HasPrefix(d.Evidence, "env:") {
				key := strings.ToUpper(strings.TrimPrefix(d.Evidence, "env:"))
				if corsOnlyEnvs[d.Consumer][key] {
					continue
				}
			}
			keptDeps = append(keptDeps, d)
		}
		res.Dependencies = keptDeps
	}
	grpcCalls.addDependencies(addDep)
	resolveRustTonicImpls(appServices, signalsBySvc, res.Specs)
	queueContracts.addManifestBindings(res.Manifests)
	queueContracts.resolve(signalsBySvc, res, addDep)
	res.queueSchemas(root)
	res.queueDecoders(root, queueContracts)
	workflowContracts.resolve(signalsBySvc, res, addDep)
	// Use the configured database instance before generic driver signals.
	// Resolving one app's connection never identifies another app's host.
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		for _, key := range sortedKeys(sig.configuredDB) {
			hosts := rec.destinations[key]
			if len(hosts) != 1 {
				continue
			}
			db := svcs[hosts[0]]
			if db == nil {
				continue
			}
			if db.kind == domain.NodeService && db.source == "kubernetes" && !db.hasExplicitR &&
				len(db.ifaces) == 0 && (signalsBySvc[db.name] == nil || len(signalsBySvc[db.name].routes) == 0) {
				db.kind = domain.NodeDatabase
			}
			if db.kind != domain.NodeDatabase {
				continue
			}
			addDep(domain.InferredDepInfo{
				Consumer: rec.name, Producer: db.name, OperationKey: "*",
				Source: "code:database", Evidence: sig.calledEnvRef[key],
			})
			delete(sig.calledEnvRef, key)
			delete(sig.databases, sig.configuredDB[key])
		}
	}

	// A driver or environment key identifies a technology, not an instance.
	// Keep ambiguous requirements on the consumer without choosing a peer.
	// Explicit Compose, manifest and URL references remain independent.
	instances := map[string][]string{}
	patterns := slices.Concat(dbPatterns, queuePatterns)
	for name, rec := range svcs {
		if rec.kind != domain.NodeDatabase && rec.kind != domain.NodeQueue {
			continue
		}
		lower, image := strings.ToLower(name), strings.ToLower(rec.image)
		for _, p := range patterns {
			if rec.kind == p.kind && (strings.Contains(lower, p.name) || strings.Contains(image, p.name)) {
				instances[p.name] = append(instances[p.name], name)
			}
		}
	}

	appServices = alignRootDocument(res, signalsBySvc, svcs, appServices)
	hosts := indexServiceHosts(svcs)
	specs := classifyOpenAPI(res, signalsBySvc, svcs)
	for _, sp := range specs {
		res.Endpoints = append(res.Endpoints, sp.endpoints...)
	}
	res.OutboundCalls = append(res.OutboundCalls, grpcCalls.rawCalls...)
	for _, snapshot := range res.ClientSnapshots {
		addDep(domain.InferredDepInfo{Consumer: snapshot.Consumer, Producer: snapshot.Producer, OperationKey: "*", Source: "code:client-snapshot", Evidence: snapshot.RelPath + " → " + snapshot.ProducerPath})
	}

	// Track which services already have a valid (parseable) explicit OpenAPI spec
	hasOpenAPI := map[string]bool{}
	for _, sp := range res.Specs {
		if sp.Protocol == domain.ProtocolOpenAPI {
			if _, err := openapi.New().Parse(sp.Content); err == nil {
				hasOpenAPI[sp.ServiceName] = true
			}
		}
	}

	var contributors map[string][]string
	if readOwners != nil {
		contributors = collectGitOwners(byDir, readOwners)
	}

	// Finalize RuntimeNeeds, create infra nodes + static edges, infer owners, and synthesize draft OpenAPI
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]

		// Only source and configuration signals can produce code evidence.
		// Explicit edges also populate runtime needs, but feeding them back
		// into inference would manufacture an extra source for each edge.
		codeDatabases := sortedKeys(sig.databases)
		codeQueues := sortedKeys(sig.queues)
		codeExternal := sortedKeys(sig.externalAPIs)
		for depName := range rec.deps {
			if target, ok := svcs[depName]; ok {
				switch target.kind {
				case domain.NodeDatabase:
					sig.databases[target.name] = true
				case domain.NodeQueue:
					sig.queues[target.name] = true
				case domain.NodeExternal:
					sig.externalAPIs[target.name] = true
				}
			}
		}

		connectInfra := func(needs []string, kind domain.NodeKind) {
			for _, technology := range needs {
				// A driver, username or port is weaker evidence than a
				// deployment endpoint, including an off-cluster address.
				if sig.explicitInfra[technology] {
					continue
				}
				name := technology
				switch names := instances[technology]; len(names) {
				case 0:
					if target := svcs[name]; target != nil && target.kind != kind {
						continue
					}
					ensureSvc(name, "", "code-analysis", kind)
				case 1:
					name = names[0]
					if !svcs[name].matchesCallerNamespace(name, rec) {
						continue
					}
				default:
					continue
				}
				addDep(domain.InferredDepInfo{
					Consumer: rec.name, Producer: name, OperationKey: "*",
					Source: "code:" + string(kind), Evidence: string(kind) + " dependency: " + technology,
				})
			}
		}
		connectInfra(codeDatabases, domain.NodeDatabase)
		connectInfra(codeQueues, domain.NodeQueue)

		// Wire External APIs
		for _, extName := range codeExternal {
			if _, exists := svcs[extName]; !exists {
				ensureSvc(extName, "", "code-analysis", domain.NodeExternal)
			}
			addDep(domain.InferredDepInfo{
				Consumer:     rec.name,
				Producer:     extName,
				OperationKey: "*",
				Source:       "code:external",
				Evidence:     "external API dependency: " + extName,
			})
		}

		// Wire outgoing service-to-service calls inferred from source code URLs & *_SERVICE_URL env vars
		for _, host := range sortedKeys(sig.calledHosts) {
			ev := sig.calledHosts[host]
			target, resolved := res.serviceBindings.forCaller(host, rec)
			if !resolved {
				if dest := serviceHost(host, "", hosts); dest != nil && dest.matchesCallerNamespace(host, rec) {
					target = dest.name
				}
			}
			if target != "" && target != rec.name {
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     target,
					OperationKey: "*",
					Source:       "code:http",
					Evidence:     ev,
				})
			}
		}
		for _, envKey := range sortedKeys(sig.calledEnvRef) {
			ev := sig.calledEnvRef[envKey]
			var targets []string
			if explicit := rec.envTargets[envKey]; explicit != "" && svcs[explicit] != nil {
				targets = []string{explicit}
			} else {
				targets = rec.envServices(envKey, svcs)
			}
			for _, target := range targets {
				// A frontend origin is frequently only a redirect or CORS
				// target. Keep actual HTTP calls, not a name-only guess.
				if target == rec.name || (isFrontendService(svcs[target]) && strings.HasSuffix(envKey, "FRONTEND_URL")) || (rec.source == "kubernetes" && rec.name == target+"-api") {
					continue
				}
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     target,
					OperationKey: "*",
					Source:       "code:env",
					Evidence:     ev,
				})
			}
		}

		// Collect extracted outbound signals for cross-repo relinking.
		for _, call := range sig.calls {
			if sig.opaqueOrigins[call.env] {
				continue
			}
			targetHost := call.host
			targetEnv := call.env
			if targetHost != "" {
				if bound, resolved := res.serviceBindings.forCaller(targetHost, rec); resolved {
					if bound == "" {
						continue
					}
					targetHost = strings.ToLower(bound)
				}
			}
			if targetEnv != "" {
				upperEnv := strings.ToUpper(strings.TrimSpace(targetEnv))
				if explicit := rec.envTargets[upperEnv]; explicit != "" && targetHost == "" {
					targetHost = strings.ToLower(explicit)
				} else if dests, explicitDest := rec.destinations[upperEnv]; explicitDest && targetHost == "" {
					if len(dests) == 0 {
						// Deployment explicitly pointed this env var at an external literal.
						continue
					}
					if len(dests) == 1 {
						targetHost = strings.ToLower(dests[0])
					}
				}
			}
			res.OutboundCalls = append(res.OutboundCalls, DiscoveredOutboundCall{
				Consumer:     rec.name,
				Protocol:     "http",
				OperationKey: call.key,
				TargetHost:   targetHost,
				TargetEnv:    targetEnv,
				CallSite:     call.location,
			})
		}
		for _, host := range sortedKeys(sig.calledHosts) {
			targetHost := host
			if bound, resolved := res.serviceBindings.forCaller(host, rec); resolved {
				if bound == "" {
					continue
				}
				targetHost = strings.ToLower(bound)
			}
			res.OutboundCalls = append(res.OutboundCalls, DiscoveredOutboundCall{
				Consumer:   rec.name,
				Protocol:   "host",
				TargetHost: targetHost,
			})
		}
		for _, envKey := range sortedKeys(sig.calledEnvRef) {
			targetHost := ""
			if explicit := rec.envTargets[envKey]; explicit != "" {
				targetHost = strings.ToLower(explicit)
			} else if dests, explicitDest := rec.destinations[envKey]; explicitDest {
				if len(dests) == 0 {
					continue
				}
				if len(dests) == 1 {
					targetHost = strings.ToLower(dests[0])
				}
			}
			res.OutboundCalls = append(res.OutboundCalls, DiscoveredOutboundCall{
				Consumer:   rec.name,
				Protocol:   "env",
				TargetHost: targetHost,
				TargetEnv:  envKey,
			})
		}

		// Wire frontend/UI apps (vite proxy or relative /api /v1 fetch) to the primary backend service
		if sig.callsLocalAPI && isFrontendService(rec) {
			if backend := findPrimaryBackendService(absRoot, rec.name, appServices); backend != "" {
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     backend,
					OperationKey: "*",
					Source:       "code:http",
					Evidence:     "frontend proxy / relative API calls",
				})
			}
		}

		// Infer real owners from CODEOWNERS + git log (deduplicating normalized whitespace/case)
		owners := []string{}
		ownerIdx := map[string]int{}
		addOwner := func(o string) {
			display := normalizeGitOwnerDisplay(o)
			key := gitOwnerKey(display)
			if key == "" {
				return
			}
			if idx, exists := ownerIdx[key]; exists {
				if preferOwnerDisplay(display, 1, owners[idx], 1) {
					owners[idx] = display
				}
				return
			}
			ownerIdx[key] = len(owners)
			owners = append(owners, display)
		}
		if len(res.CodeOwners) > 0 {
			if co := matchCodeOwner(rec.rootPath, rec.name, res.Specs, res.CodeOwners); co != "" {
				addOwner(co)
			}
		}
		for _, contrib := range contributors[rec.rootPath] {
			addOwner(contrib)
		}

		sig.responses.resolveAliases()
		res.RouteLocations[rec.name] = sig.locations
		if rows := sig.matchSDKRequests(); len(rows) > 0 {
			if res.SDKRequests == nil {
				res.SDKRequests = map[string]map[string][]SDKRequest{}
			}
			res.SDKRequests[rec.name] = rows
		}
		if len(sig.sdkMethods) > 0 {
			if res.SDKMethods == nil {
				res.SDKMethods = map[string]map[string][]SDKMethod{}
			}
			res.SDKMethods[rec.name] = sig.sdkMethods
		}
		for key, location := range sig.locations {
			// HEAD shares a handler with GET in many routers but never returns a body.
			if strings.HasPrefix(key, "HEAD ") {
				continue
			}
			env := sig.responses.envelope(location)
			if sig.duplicateRoutes[key] {
				env.literal = nil
			}
			if len(env.fields) > 0 || env.literal != nil {
				if res.envelopes[rec.name] == nil {
					res.envelopes[rec.name] = map[string]responseEnvelope{}
				}
				res.envelopes[rec.name][key] = env
			}
		}
		routes := sortedKeys(sig.routes)
		envVars := sortedKeys(sig.envVars)
		dbs := sortedKeys(sig.databases)
		queues := sortedKeys(sig.queues)
		exts := sortedKeys(sig.externalAPIs)

		if len(routes) > 0 || len(envVars) > 0 || len(dbs) > 0 || len(queues) > 0 || len(exts) > 0 || len(owners) > 0 {
			rec.runtimeNeeds = &domain.RuntimeNeeds{
				EnvVars:        envVars,
				Databases:      dbs,
				Queues:         queues,
				ExternalAPIs:   exts,
				InferredOwners: owners,
				ExposedRoutes:  routes,
				RouteLocations: sig.locations,
			}
		}

		// Synthesize a clean draft OpenAPI 3.0.3 spec when service exposes HTTP routes and has no explicit OpenAPI spec
		if synthesizeContracts && !hasOpenAPI[rec.name] && len(routes) > 0 {
			var schemas *synthesizedSchemas
			if len(sig.pyResponseModels) > 0 && len(sig.pyModels.modules) > 0 {
				schemas = sig.pyModels.resolveSchemas(routes, sig.pyResponseModels)
			}
			if specYAML := synthesizeOpenAPISpec(rec.name, routes, schemas); specYAML != "" {
				ifaceName := "inferred-http"
				rec.ifaces[ifaceName] = true
				res.Specs = append(res.Specs, AutoDetectSpec{
					ServiceName:   rec.name,
					InterfaceName: ifaceName,
					RelPath:       fmt.Sprintf("inferred:%s/openapi.yaml", rec.name),
					Protocol:      domain.ProtocolOpenAPI,
					Content:       specYAML,
				})
			}
		}
	}
	addHTTPDependencies(appServices, svcs, signalsBySvc, specs, res, addDep)
}

func analyzeGoSource(sig *codeSignals, relPath, content string) *goSource {
	generated := isGeneratedGoFile(relPath, content)
	src := &goSource{path: relPath, content: content}
	content = src.http(sig, nil)
	if !generated {
		for _, m := range reGoGRPCReg.FindAllStringSubmatch(content, -1) {
			if len(m) > 1 && m[1] != "" {
				sig.routes["GRPC "+m[1]] = true
			}
		}
	}

	if strings.Contains(content, "os.Getenv") || strings.Contains(content, "os.LookupEnv") || strings.Contains(content, "envOr(") {
		scanEnvKeys(sig, content, reGoEnv)
	}

	// Connection URIs & External/Internal URLs
	scanURIsAndURLs(sig, content)
	if generated {
		return nil
	}
	return src
}

func analyzeJSSource(sig *codeSignals, relPath, content string) {
	content = analyzeJSHTTP(sig, relPath, content)

	if strings.Contains(content, ".env") {
		scanEnvKeys(sig, content, reJSEnvDot, reJSEnvIdx)
	}

	// Imports -> DB / Queue / External SDKs
	for _, m := range reJSImportLine.FindAllStringSubmatch(content, -1) {
		matchPackageToInfra(sig, m[1])
	}

	if reFrontendAPI.MatchString(content) {
		sig.callsLocalAPI = true
	}

	scanURIsAndURLs(sig, content)
}

type pythonSource struct {
	masked  string
	imports map[string]bool
}

func analyzePythonSource(sig *codeSignals, relPath, content string) pythonSource {
	analyzePythonHTTP(sig, relPath, content)
	sig.python.read(sig, relPath, content)
	sig.pyModels.readFile(relPath, content)

	masked := maskPythonCommentsAndDocstrings(content)
	if strings.Contains(masked, "os.") {
		scanEnvKeys(sig, masked, rePyEnv, rePyEnvIdx)
	}

	scanURIsAndURLs(sig, masked)
	return pythonSource{masked: masked, imports: pythonImports(sig, masked)}
}

// Queue and workflow detection use module roots. Infrastructure matching
// needs the full package. Keep the import scan on one physical line so a
// plain import cannot consume the next statement as whitespace.
var rePyImportLine = regexp.MustCompile(`^(?:from[ \t]+([a-zA-Z0-9_.]+)[ \t]+import\b|import[ \t]+([a-zA-Z0-9_., \t]+))`)

func pythonImports(sig *codeSignals, masked string) map[string]bool {
	roots := map[string]bool{}
	add := func(pkg string) {
		root, _, _ := strings.Cut(pkg, ".")
		if root == "" {
			return
		}
		roots[root] = true
		matchPackageToInfra(sig, pkg)
	}
	for line := range strings.Lines(masked) {
		line = strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(line, "import") && !strings.HasPrefix(line, "from") {
			continue
		}
		m := rePyImportLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if m[1] != "" {
			add(m[1])
			continue
		}
		for part := range strings.SplitSeq(m[2], ",") {
			if fields := strings.Fields(part); len(fields) > 0 {
				add(fields[0])
			}
		}
	}
	return roots
}

func isTestFile(pathOrBase string) bool {
	lower := strings.ToLower(strings.ReplaceAll(pathOrBase, "\\", "/"))
	if strings.Contains("/"+lower, "/src/test/") {
		return true
	}
	lowerBase := filepath.Base(lower)
	if strings.HasPrefix(lowerBase, "playwright.config.") ||
		strings.HasPrefix(lowerBase, "cypress.config.") ||
		strings.HasPrefix(lowerBase, "vitest.config.") ||
		strings.HasPrefix(lowerBase, "jest.config.") {
		return true
	}
	switch ext := filepath.Ext(lowerBase); ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		stem := strings.TrimSuffix(lowerBase, ext)
		if strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") || strings.HasSuffix(stem, ".cy") {
			return true
		}
	case ".cs":
		if strings.HasSuffix(lowerBase, "test.cs") || strings.HasSuffix(lowerBase, "tests.cs") {
			return true
		}
	case ".kt":
		if strings.HasSuffix(lowerBase, "test.kt") || strings.HasSuffix(lowerBase, "tests.kt") {
			return true
		}
	case ".rs":
		if lowerBase == "tests.rs" || lowerBase == "test.rs" ||
			strings.HasSuffix(lowerBase, "_test.rs") || strings.HasSuffix(lowerBase, "_tests.rs") {
			return true
		}
	}
	return strings.HasSuffix(lowerBase, "_test.go") ||
		strings.HasSuffix(lowerBase, "_test.py") ||
		strings.HasPrefix(lowerBase, "test_")
}

func isFrontendService(rec *serviceRecord) bool {
	ln := strings.ToLower(rec.name)
	rp := strings.ToLower(rec.rootPath)
	return rp == "ui" || rp == "frontend" || rp == "web" ||
		strings.HasPrefix(rp, "apps/web") ||
		ln == "ui" || ln == "frontend" || strings.HasSuffix(ln, "-ui") || strings.HasSuffix(ln, "-web") || strings.HasSuffix(ln, "-frontend")
}

func findPrimaryBackendService(absRoot, selfName string, appServices []*serviceRecord) string {
	repoBase := strings.ToLower(filepath.Base(absRoot))
	// 1. Prefer a backend service matching the repo name or rooted at ""
	for _, s := range appServices {
		if s.name == selfName || isFrontendService(s) {
			continue
		}
		if strings.ToLower(s.name) == repoBase || s.rootPath == "" {
			return s.name
		}
	}
	// 2. With several possible backends, a relative path is not enough.
	var candidate string
	for _, s := range appServices {
		if s.name == selfName || isFrontendService(s) {
			continue
		}
		if s.source == "docker-compose" || s.language == "go" || strings.HasSuffix(strings.ToLower(s.name), "-api") {
			if candidate != "" {
				return ""
			}
			candidate = s.name
		}
	}
	return candidate
}

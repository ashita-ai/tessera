package discovery

import (
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// ManifestWithPath pairs a parsed tessera.yaml manifest with its relative directory.
type ManifestWithPath struct {
	RelPath  string
	RelDir   string
	Manifest Manifest
}

// AutoDetectSpec is a discovered contract specification assigned to a service.
type AutoDetectSpec struct {
	declared           bool
	workspaceReference bool // explicitly selected standalone contract, without a source tree
	ServiceName        string
	InterfaceName      string
	RelPath            string
	AbsPath            string
	Protocol           domain.Protocol
	Content            string
	CompatibilityMode  domain.CompatibilityMode
	Guarantees         *domain.ServiceGuarantees
}

// DiscoveredEndpoint is a host and/or base path served by a discovered service.
type DiscoveredEndpoint struct {
	ServiceName string `json:"service_name"`
	Host        string `json:"host,omitempty"`
	BasePath    string `json:"base_path,omitempty"`
	Source      string `json:"source"` // "openapi", "tessera.yaml", "kubernetes", "alias"
}

// DiscoveredOutboundCall is an extracted outbound call signal from a discovered service.
type DiscoveredOutboundCall struct {
	Consumer     string `json:"consumer"`
	Protocol     string `json:"protocol"` // "http", "grpc", "host", "env"
	OperationKey string `json:"operation_key,omitempty"`
	TargetHost   string `json:"target_host,omitempty"`
	TargetEnv    string `json:"target_env,omitempty"`
	CallSite     string `json:"call_site,omitempty"`
}

// AutoDetectResult is the complete output of scanning a directory or cloned repository.
type AutoDetectResult struct {
	QueueDecoders map[string]*QueueDecoder `json:"-"`
	protoPaths    []string
	queuePayloads map[string]map[string]*QueuePayload
	// Standalone OpenAPI components are source hints only. They are never
	// added to Specs or resolved by the compatibility engine.
	ComponentFragments     map[string]string `json:"-"`
	fragmentBytes          int
	InheritedHandlers      map[string]HandlerSpan             `json:"-"`
	RouteConstants         map[string]map[string][]string     `json:"-"` // registration -> operation -> literal field locations
	SDKRequests            map[string]map[string][]SDKRequest `json:"-"`
	SDKMethods             map[string]map[string][]SDKMethod  `json:"-"`
	MessageSites           []MessageSite                      `json:"-"`
	serviceBindings        repoBindings
	envelopes              map[string]map[string]responseEnvelope
	ClientSnapshots        []domain.ClientSnapshot
	responseCodes          map[domain.RouteMatch][]string
	CollectorExports       map[string][]CollectorExport `json:"-"`
	RouteMatches           []domain.RouteMatch
	ImplementationFindings []domain.ImplementationFinding
	RouteLocations         map[string]map[string]string // service -> operation -> repository-relative file:line
	RootDir                string
	Manifests              []ManifestWithPath
	Services               []domain.DiscoveredService
	Specs                  []AutoDetectSpec
	Dependencies           []domain.InferredDepInfo
	Endpoints              []DiscoveredEndpoint     `json:"endpoints,omitempty"`
	OutboundCalls          []DiscoveredOutboundCall `json:"outbound_calls,omitempty"`
	CodeOwners             map[string]string
	ServiceTeams           map[string]string
	ServiceMeta            map[string]Manifest // optional extra metadata from tessera.yaml

	// CallSites retains every distinct HTTP and gRPC operation location for
	// source review. Dependencies and the public scan keep one edge per key.
	CallSites     []domain.InferredDepInfo   `json:"-"`
	ClientCalls   map[string][]string        `json:"-"` // Imported client invocations without a verified JSON binding.
	URLLines      map[string]int             `json:"-"` // Unique HTTP call location to a separate URL literal line.
	RequestBodies map[string]*RequestLiteral `json:"-"`
	ResponseReads map[string][]ResponseRead  `json:"-"` // HTTP call location to possible response reads.
}

func namedSourceCall(d domain.InferredDepInfo) bool {
	return (d.Source == "code:http" || d.Source == "code:grpc" || d.Source == "code:queue" || d.Source == "code:workflow") && d.OperationKey != "" && d.OperationKey != "*"
}

// SourceCalls returns distinct physical calls. Older scans and hand-built
// indexes can supply only the representative evidence on each edge.
func (r *AutoDetectResult) SourceCalls() []domain.InferredDepInfo {
	if r.CallSites != nil {
		return r.CallSites
	}
	var calls []domain.InferredDepInfo
	for _, d := range r.Dependencies {
		if namedSourceCall(d) {
			calls = append(calls, d)
		}
	}
	return calls
}

type serviceRecord struct {
	configs           []containerConfig
	kubeNamespaces    map[string]bool
	destinations      map[string][]string
	declaredHosts     map[string]bool
	declaredBasePaths []string
	declaredEndpoints []DiscoveredEndpoint
	envTargets        map[string]string
	kubeArgs          []string
	kubeManifestDirs  []string
	kubeRoutes        []string
	name              string
	aliases           map[string]string // Service name to Kubernetes namespace
	kind              domain.NodeKind
	language          string
	image             string
	rootPath          string
	hasExplicitR      bool
	imageOnly         bool
	stub              bool
	source            string
	envVars           []envEntry
	ifaces            map[string]bool
	deps              map[string]bool
	runtimeNeeds      *domain.RuntimeNeeds
}

type envEntry struct {
	namespace string
	key       string
	value     string
	src       string // "docker-compose:env" or "kubernetes:env"
}

var composeFileNames = map[string]bool{
	"docker-compose.yml":  true,
	"docker-compose.yaml": true,
	"compose.yml":         true,
	"compose.yaml":        true,
}

var genericSpecDirs = map[string]bool{
	".":         true,
	"api":       true,
	"apis":      true,
	"spec":      true,
	"specs":     true,
	"contract":  true,
	"contracts": true,
	"proto":     true,
	"protos":    true,
	"schema":    true,
	"schemas":   true,
	"graphql":   true,
	"openapi":   true,
	"swagger":   true,
	"docs":      true,
	"doc":       true,
}

var genericSpecStems = map[string]bool{
	"openapi": true,
	"swagger": true,
	"api":     true,
	"schema":  true,
	"service": true,
	"spec":    true,
	"index":   true,
	"main":    true,
}

var infraImagePrefixes = []string{
	"postgres", "mysql", "mariadb", "mongo", "redis", "valkey", "memcached",
	"rabbitmq", "zookeeper", "confluentinc/cp-kafka", "bitnami/kafka", "apache/kafka",
	"elasticsearch", "opensearch", "clickhouse", "jaegertracing/", "otel/",
	"prom/prometheus", "grafana/", "localstack/", "minio/", "mailhog/",
}

var hostURLPattern = regexp.MustCompile(`(?i)(?:https?|grpcs?|wss?)://([a-z0-9][a-z0-9._-]*)`)
var hostPortPattern = regexp.MustCompile(`(?i)(?:^|[\s,;@/])([a-z0-9][a-z0-9_-]*)(?:\.[a-z0-9_-]+\.svc(?:\.cluster\.local)?)?:(\d{2,5})(?:$|[\s,/?#])`)

// AutoDetect inspects rootDir to automatically discover services, infrastructure nodes,
// contract specs (including synthesized OpenAPI specs from source routes), runtime needs,
// CODEOWNERS/git ownership, and static dependencies.
func AutoDetect(rootDir string, specPaths []string) (*AutoDetectResult, error) {
	return AutoDetectWithOptions(rootDir, AutoDetectOptions{
		SpecPaths:           specPaths,
		SynthesizeContracts: true,
	})
}

// AutoDetectWithOptions runs full auto-detection with configurable behavior.
func AutoDetectWithOptions(rootDir string, opts AutoDetectOptions) (*AutoDetectResult, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", absRoot)
	}

	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var readOwners func(string) ([]string, error)
	if _, err := root.Stat(".git"); err == nil {
		readOwners = func(dir string) ([]string, error) {
			return inferGitOwners(absRoot, dir)
		}
	}
	tree := &localTree{FS: root.FS(), root: root}
	defer tree.close()
	return autoDetect(absRoot, tree, opts, readOwners)
}

// AutoDetectFS scans source from "." without consulting Git or the host filesystem.
// rootDir must be absolute. It labels the project and its paths in the result and
// need not exist on disk. Ownership comes from manifests and CODEOWNERS.
func AutoDetectFS(rootDir string, source fs.FS, opts AutoDetectOptions) (*AutoDetectResult, error) {
	if !filepath.IsAbs(rootDir) {
		return nil, fmt.Errorf("project root %q must be absolute", rootDir)
	}
	if source == nil {
		return nil, fmt.Errorf("project filesystem is required")
	}
	info, err := fs.Stat(source, ".")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", rootDir)
	}
	return autoDetect(filepath.Clean(rootDir), source, opts, nil)
}

func autoDetect(absRoot string, root fs.FS, opts AutoDetectOptions, readOwners func(string) ([]string, error)) (*AutoDetectResult, error) {
	root = newScanTree(root)
	plan, err := inventoryProject(absRoot, root, opts)
	if err != nil {
		return nil, err
	}
	return plan.analyze(root, readOwners)
}

// Establish ownership inside each project before matching callers across
// projects. A manifest, build context or import cannot claim a sibling tree.
type scanPlan struct {
	result     *AutoDetectResult
	services   map[string]*serviceRecord
	register   registerService
	unclaimed  map[string]bool
	explicit   []domain.InferredDepInfo
	kubeDeps   []domain.InferredDepInfo
	compose    []composeDependency
	synthesize bool
}

func newScanPlan(absRoot string) *scanPlan {
	res := &AutoDetectResult{
		RouteLocations: map[string]map[string]string{},
		envelopes:      map[string]map[string]responseEnvelope{},
		RootDir:        absRoot,
		CodeOwners:     map[string]string{},
		ServiceTeams:   map[string]string{},
		ServiceMeta:    map[string]Manifest{},
	}

	svcs := map[string]*serviceRecord{}
	ensureSvc := func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if kind == "" {
			kind = domain.NodeService
		}
		normRoot := normalizeRelPath(rootPath)
		rec, ok := svcs[name]
		if !ok {
			rec = &serviceRecord{
				name:     name,
				kind:     kind,
				rootPath: normRoot,
				source:   source,
				ifaces:   map[string]bool{},
				deps:     map[string]bool{},
			}
			svcs[name] = rec
			return rec
		}
		// Prefer non-service infrastructure classification when detected from an explicit image
		if rec.kind == domain.NodeService && kind != domain.NodeService {
			rec.kind = kind
		}
		// A matching service directory or runnable package establishes a
		// local owner even when Compose listed only an image earlier.
		localProject := source == "directory" || source == "code-marker"
		if rec.imageOnly && localProject && normRoot != "" && !rec.hasExplicitR {
			rec.rootPath, rec.imageOnly = normRoot, false
		}
		if source == "directory" && rec.source == "kubernetes" && !rec.hasExplicitR {
			rec.rootPath = normRoot
		}
		// Prefer higher-fidelity source and rootPath
		if sourcePriority(source) > sourcePriority(rec.source) {
			rec.source = source
		}
		if !rec.hasExplicitR && rec.rootPath == "" && normRoot != "" {
			rec.rootPath = normRoot
		}
		return rec
	}
	return &scanPlan{result: res, services: svcs, register: ensureSvc}
}

func inventoryProject(absRoot string, root fs.FS, opts AutoDetectOptions) (*scanPlan, error) {
	plan := newScanPlan(absRoot)
	res, svcs, ensureSvc := plan.result, plan.services, plan.register
	normSpecPaths := make([]string, 0, len(opts.SpecPaths))
	for _, sp := range opts.SpecPaths {
		if n := normalizeRelPath(sp); n != "" {
			normSpecPaths = append(normSpecPaths, n)
		}
	}

	// 1. Parse CODEOWNERS and optional repo-root .env if present
	for _, candidate := range []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"} {
		if data, err := fs.ReadFile(root, candidate); err == nil {
			res.CodeOwners = ParseCodeOwners(string(data))
			break
		}
	}
	dotEnv := loadRepoDotEnv(root)

	var compose composeEvidence
	var testCompose []string
	composeRoots := map[string]bool{}
	var rawSpecs []DiscoveredSpec
	var aspireFiles []string
	var kube repoKubernetes
	manifestSpecPaths := map[string]bool{}
	var explicitDeps []domain.InferredDepInfo

	// 2. Walk directory tree
	err := fs.WalkDir(root, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && rel != ".") {
				return fs.SkipDir
			}
			// Detect directory convention services: services/<name>, apps/<name>, cmd/<name>
			parts := strings.Split(rel, "/")
			if len(parts) == 2 && (parts[0] == "services" || parts[0] == "apps" || parts[0] == "cmd") {
				if name != "testdata" && !strings.HasPrefix(name, "_") {
					ensureSvc(name, rel, "directory", domain.NodeService)
				}
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		base := d.Name()
		lowerBase := strings.ToLower(base)
		if lowerBase == "apphost.cs" || lowerBase == "program.cs" || strings.HasSuffix(lowerBase, ".csproj") {
			aspireFiles = append(aspireFiles, rel)
		}

		// 2a. tessera.yaml / tessera.yml
		if lowerBase == "tessera.yaml" || lowerBase == "tessera.yml" {
			data, err := fs.ReadFile(root, rel)
			if err != nil {
				return err
			}
			var m Manifest
			if err := yaml.Unmarshal(data, &m); err != nil {
				return fmt.Errorf("parse %s: %w", rel, err)
			}
			m.Service = strings.TrimSpace(m.Service)
			if m.Service == "" {
				return domain.InvalidInput(fmt.Sprintf("%s: service is required", rel))
			}
			relDir := filepath.ToSlash(filepath.Dir(rel))
			if relDir == "." {
				relDir = ""
			}
			res.Manifests = append(res.Manifests, ManifestWithPath{
				RelPath:  rel,
				RelDir:   relDir,
				Manifest: m,
			})
			rec := ensureSvc(m.Service, relDir, "tessera.yaml", domain.NodeService)
			rec.rootPath, rec.hasExplicitR, rec.imageOnly = relDir, true, false
			for _, rawHost := range m.Hosts {
				if host, basePath, ok := parseDeclaredHostEndpoint(rawHost); ok {
					if host != "" {
						if rec.declaredHosts == nil {
							rec.declaredHosts = map[string]bool{}
						}
						rec.declaredHosts[host] = true
					}
					if basePath != "" && !slices.Contains(rec.declaredBasePaths, basePath) {
						rec.declaredBasePaths = append(rec.declaredBasePaths, basePath)
					}
					rec.declaredEndpoints = append(rec.declaredEndpoints, DiscoveredEndpoint{
						ServiceName: m.Service,
						Host:        host,
						BasePath:    basePath,
						Source:      "tessera.yaml",
					})
				}
			}
			for envKey, targetSvc := range m.EnvTargets {
				k := strings.ToUpper(strings.TrimSpace(envKey))
				v := strings.TrimSpace(targetSvc)
				if k != "" && v != "" {
					if rec.envTargets == nil {
						rec.envTargets = map[string]string{}
					}
					rec.envTargets[k] = v
				}
			}
			res.ServiceMeta[m.Service] = m
			if m.Team != "" {
				res.ServiceTeams[m.Service] = cleanTeamSlug(m.Team)
			}
			for _, inf := range m.Interfaces {
				specAbs := inf.Spec
				if !filepath.IsAbs(specAbs) {
					specAbs = filepath.Join(absRoot, filepath.Dir(rel), inf.Spec)
				}
				specRel, err := filepath.Rel(absRoot, specAbs)
				if err != nil || !filepath.IsLocal(specRel) {
					return domain.InvalidInput(fmt.Sprintf("%s: spec %q must be inside the scanned repository", rel, inf.Spec))
				}
				specRel = normalizeRelPath(specRel)
				if len(normSpecPaths) > 0 && !matchesAnyPrefix(specRel, normSpecPaths) {
					continue
				}
				manifestSpecPaths[specRel] = true
				raw, readErr := fs.ReadFile(root, specRel)
				if readErr != nil {
					return domain.InvalidInput(fmt.Sprintf("%s: read spec %q: %v", rel, inf.Spec, readErr))
				}
				proto := inf.Protocol
				if proto == "" {
					if p, ok := engine.DetectProtocol(specAbs, string(raw)); ok {
						proto = p
					}
				}
				if proto != domain.ProtocolOpenAPI && proto != domain.ProtocolGraphQL && proto != domain.ProtocolGRPC {
					return domain.InvalidInput(fmt.Sprintf("%s: specify a supported protocol for %q", rel, inf.Spec))
				}
				ifaceName := strings.TrimSpace(inf.Name)
				if ifaceName == "" {
					ifaceName = strings.TrimSuffix(filepath.Base(specAbs), filepath.Ext(specAbs))
				}
				res.Specs = append(res.Specs, AutoDetectSpec{
					declared:          true,
					ServiceName:       m.Service,
					InterfaceName:     ifaceName,
					RelPath:           specRel,
					AbsPath:           specAbs,
					Protocol:          proto,
					Content:           string(raw),
					CompatibilityMode: inf.CompatibilityMode,
					Guarantees:        inf.Guarantees,
				})
				rec.ifaces[ifaceName] = true
			}
			for _, dep := range m.Dependencies {
				dep.Service = strings.TrimSpace(dep.Service)
				if dep.Service == "" || dep.Service == m.Service {
					continue
				}
				if len(dep.Operations) == 0 {
					dep.Operations = []string{"*"}
				}
				for _, op := range dep.Operations {
					explicitDeps = append(explicitDeps, domain.InferredDepInfo{
						Consumer: m.Service, Producer: dep.Service,
						OperationKey: strings.TrimSpace(op), UsedFields: dep.UsedFields,
						Source: "tessera.yaml", Evidence: rel,
					})
				}
			}
			return nil
		}

		// 2b. Test stacks often replace a service or connect every
		// container to a test runner. Wait until all normal stacks are known.
		if composeFileNames[lowerBase] || isComposeFile(lowerBase) {
			if testComposeFile(lowerBase) {
				testCompose = append(testCompose, rel)
				return nil
			}
			data, err := fs.ReadFile(root, rel)
			if err != nil {
				return nil
			}
			dir := filepath.Dir(rel)
			if parseDockerCompose(root, data, rel, dotEnv, ensureSvc, &compose) && composeFileNames[lowerBase] {
				composeRoots[dir] = true
			}
			return nil
		}

		ext := strings.ToLower(filepath.Ext(base))
		switch ext {
		case ".proto", ".graphql", ".graphqls", ".gql", ".yaml", ".yml", ".json":
			if isTemplateSpecFile(lowerBase) {
				return nil
			}
			data, ok := readCandidate(root, rel, 2<<20)
			if !ok {
				return nil
			}
			content := string(data)

			// Check for contract spec first
			if !shouldSkipSpecPath(rel) {
				if proto, ok := DetectSpec(base, content); ok {
					if proto == domain.ProtocolGRPC && len(res.protoPaths) <= 256 {
						res.protoPaths = append(res.protoPaths, normalizeRelPath(rel))
					}
					rawSpecs = append(rawSpecs, DiscoveredSpec{
						Path:     filepath.Join(absRoot, filepath.FromSlash(rel)),
						RelPath:  normalizeRelPath(rel),
						Name:     strings.TrimSuffix(base, ext),
						Protocol: proto,
						Content:  content,
					})
					return nil
				}
				if (ext == ".yaml" || ext == ".yml" || ext == ".json") && ComponentCandidate(content) {
					res.addFragment(normalizeRelPath(rel), content)
				}
			}

			// Check for Kubernetes manifests in YAML files
			if ext == ".yaml" || ext == ".yml" {
				res.readCollector(normalizeRelPath(rel), data)
				if kube.skipManifest(root, rel, content) {
					return nil
				}
				if len(opts.reviewProbes) != 0 && strings.Contains(content, "httpGet") {
					opts.reviewProbes.read(root, rel, content)
				}
				kube.read(data, filepath.Dir(rel), ensureSvc)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// A test-only checkout is still useful. An unrelated stack in a
	// sibling directory does not supersede it.
	for _, rel := range testCompose {
		dir := filepath.Dir(rel)
		ancestor := dir
		for ancestor != "." && !composeRoots[ancestor] {
			ancestor = filepath.Dir(ancestor)
		}
		if !composeRoots[ancestor] {
			if data, err := fs.ReadFile(root, rel); err == nil {
				parseDockerCompose(root, data, rel, dotEnv, ensureSvc, &compose)
			}
		}
	}

	// A referenced file might be scanned later or absent. Preserve external
	// services without letting an alias claim the entire source tree.
	for _, ref := range compose.forwarded {
		if compose.templates[ref] || svcs[ref.service] != nil {
			continue
		}
		if rec := ensureSvc(ref.service, "", "docker-compose", domain.NodeService); rec != nil {
			rec.imageOnly = true
		}
	}

	// 2c. Detect services & languages from code markers (go.mod, package.json, pyproject.toml, Dockerfile)
	explicitDeps = append(explicitDeps, discoverAspire(root, aspireFiles, svcs, ensureSvc)...)
	eligibleSpec := func(rel string) bool {
		return !manifestSpecPaths[rel] && (len(normSpecPaths) == 0 || matchesAnyPrefix(rel, normSpecPaths))
	}
	var markerSpecs []DiscoveredSpec
	for _, sp := range rawSpecs {
		if sp.Protocol != domain.ProtocolGRPC && eligibleSpec(sp.RelPath) {
			markerSpecs = append(markerSpecs, sp)
		}
	}
	unclaimed := discoverCodeMarkerServices(root, absRoot, svcs, ensureSvc, markerSpecs)
	reconcileComposeDirectoryDuplicates(svcs, &compose, explicitDeps, res)
	compose.classifyDatabases(svcs)
	var kubeDeps []domain.InferredDepInfo
	res.serviceBindings, kubeDeps = kube.resolve(svcs, explicitDeps, ensureSvc)
	rawSpecs = bundleGRPCSpecs(rawSpecs, res, manifestSpecPaths, normSpecPaths)
	rawSpecs = assignGRPCSpecs(root, rawSpecs, svcs, res, manifestSpecPaths, normSpecPaths)

	// 3. Assign discovered specs (not already claimed by tessera.yaml) to services
	// Track existing interface names per service to ensure uniqueness
	usedIfaceNames := map[string]map[string]bool{}
	for _, sp := range res.Specs {
		if usedIfaceNames[sp.ServiceName] == nil {
			usedIfaceNames[sp.ServiceName] = map[string]bool{}
		}
		usedIfaceNames[sp.ServiceName][sp.InterfaceName] = true
	}

	for _, sp := range rawSpecs {
		if !eligibleSpec(sp.RelPath) {
			continue
		}
		svcName := matchSpecToService(sp, svcs, absRoot)
		rec := svcs[svcName]
		if rec == nil {
			rec = ensureSvc(svcName, inferRootFromSpec(sp.RelPath, svcName), "repo", domain.NodeService)
		}
		ifaceName := deriveInterfaceName(svcName, sp.Name, sp.Protocol, usedIfaceNames)
		rec.ifaces[ifaceName] = true
		res.Specs = append(res.Specs, AutoDetectSpec{
			ServiceName:   svcName,
			InterfaceName: ifaceName,
			RelPath:       sp.RelPath,
			AbsPath:       sp.Path,
			Protocol:      sp.Protocol,
			Content:       sp.Content,
		})
	}

	plan.unclaimed, plan.explicit, plan.kubeDeps, plan.compose = unclaimed, explicitDeps, kubeDeps, compose.depends
	plan.synthesize = opts.SynthesizeContracts && len(normSpecPaths) == 0
	return plan, nil
}

func (p *scanPlan) analyze(root fs.FS, readOwners func(string) ([]string, error)) (*AutoDetectResult, error) {
	res, svcs, ensureSvc := p.result, p.services, p.register
	// 4. Infer static dependencies from compose depends_on and compose/k8s environment variables
	type depKey struct{ consumer, producer, operation, source string }
	depDedup := map[depKey]int{}
	addDep := func(d domain.InferredDepInfo) {
		if d.Consumer == "" || d.Producer == "" || d.Consumer == d.Producer {
			return
		}
		if d.OperationKey == "" {
			d.OperationKey = "*"
		}
		key := depKey{d.Consumer, d.Producer, d.OperationKey, d.Source}
		if index, exists := depDedup[key]; exists {
			// Multiple declarations for one operation are cumulative. An
			// unspecified projection must continue to cover every field.
			prev := &res.Dependencies[index]
			if len(prev.UsedFields) == 0 || len(d.UsedFields) == 0 {
				prev.UsedFields = nil
			} else {
				prev.UsedFields = uniqueSorted(append(prev.UsedFields, d.UsedFields...))
			}
			return
		}
		depDedup[key] = len(res.Dependencies)
		res.Dependencies = append(res.Dependencies, d)
		if c, ok := svcs[d.Consumer]; ok {
			c.deps[d.Producer] = true
		}
	}

	for _, d := range p.explicit {
		// A consumer's manifest can name a remote service. Create the
		// referenced node after local spec ownership has been resolved.
		if svcs[d.Producer] == nil {
			target := ensureSvc(d.Producer, "", "tessera.yaml", domain.NodeService)
			target.imageOnly = true
			target.stub = true
		}
		addDep(d)
	}
	for _, d := range p.kubeDeps {
		if svcs[d.Consumer] != nil && svcs[d.Producer] != nil {
			addDep(d)
		}
	}
	for _, cd := range p.compose {
		if _, exists := svcs[cd.producer]; exists {
			addDep(domain.InferredDepInfo{
				Consumer:     cd.consumer,
				Producer:     cd.producer,
				OperationKey: "*",
				Source:       "docker-compose:depends_on",
				Evidence:     "depends_on: " + cd.producer,
			})
		}
	}

	// Match environment variable values against known services
	knownNames := make([]string, 0, len(svcs))
	for name := range svcs {
		knownNames = append(knownNames, name)
	}
	sort.Strings(knownNames)

	hosts := indexServiceHosts(svcs)
	for _, svcName := range knownNames {
		rec := svcs[svcName]
		for _, env := range rec.envVars {
			if isCORSEnvVar(env.key) {
				continue
			}
			targets := extractReferencedServices(env, hosts, res.serviceBindings)
			// Named endpoints can differ from the provider name. Even an
			// external literal must take precedence over a key-based guess.
			explicitDB := len(targets) == 1 && composeDatabaseHost(env) == targets[0] && svcs[targets[0]].kind == domain.NodeDatabase
			if env.namespace != "" || explicitDB || (strings.Contains(env.value, "://") && !strings.Contains(env.value, "$")) {
				if rec.destinations == nil {
					rec.destinations = map[string][]string{}
				}
				key := strings.ToUpper(env.key)
				rec.destinations[key] = uniqueSorted(append(rec.destinations[key], targets...))
			}
			for _, target := range targets {
				if target == svcName {
					continue
				}
				addDep(domain.InferredDepInfo{
					Consumer:     svcName,
					Producer:     target,
					OperationKey: "*",
					Source:       env.src,
					Evidence:     "env:" + env.key,
				})
			}
		}
	}

	// 4b. Deep source-code & config analysis (routes, env vars, DBs, queues, external APIs, git owners, draft OpenAPI)
	// A spec allowlist also excludes inferred contracts from unrelated routes.
	addSourceDep := func(d domain.InferredDepInfo) {
		if namedSourceCall(d) && d.Evidence != "" {
			res.CallSites = append(res.CallSites, d)
		}
		addDep(d)
	}
	analyzeCodebase(root, svcs, ensureSvc, addSourceDep, res, p.synthesize, p.unclaimed, readOwners)

	// Refresh knownNames after code analysis (which may have added database/queue/external nodes)
	knownNames = make([]string, 0, len(svcs))
	for name := range svcs {
		knownNames = append(knownNames, name)
	}
	sort.Strings(knownNames)

	// 5. Map CODEOWNERS to discovered services (when not already set by tessera.yaml)
	if len(res.CodeOwners) > 0 {
		for _, name := range knownNames {
			if res.ServiceTeams[name] != "" {
				continue
			}
			rec := svcs[name]
			if rec.kind != domain.NodeService {
				continue
			}
			if owner := matchCodeOwner(rec.rootPath, name, res.Specs, res.CodeOwners); owner != "" {
				res.ServiceTeams[name] = cleanTeamSlug(owner)
			}
		}
	}

	// 6. Build deterministic sorted Services list
	res.Services = make([]domain.DiscoveredService, 0, len(svcs))
	for _, name := range knownNames {
		rec := svcs[name]
		kind := rec.kind
		if kind == "" {
			kind = domain.NodeService
		}
		res.Services = append(res.Services, domain.DiscoveredService{
			Name:           rec.name,
			Kind:           kind,
			Language:       rec.language,
			RootPath:       rec.rootPath,
			Source:         rec.source,
			Stub:           rec.stub,
			Interfaces:     sortedKeys(rec.ifaces),
			ServiceAliases: sortedKeys(rec.aliases),
			Dependencies:   sortedKeys(rec.deps),
			RuntimeNeeds:   rec.runtimeNeeds,
		})
	}
	sort.Slice(res.Specs, func(i, j int) bool {
		if res.Specs[i].ServiceName != res.Specs[j].ServiceName {
			return res.Specs[i].ServiceName < res.Specs[j].ServiceName
		}
		return res.Specs[i].RelPath < res.Specs[j].RelPath
	})
	matches, findings := compareImplementations(res)
	linkRouteCallers(res.CallSites, matches)
	if linkRouteCallers(res.Dependencies, matches) {
		// A prefixed and an unprefixed call may now share an operation.
		deps := res.Dependencies
		res.Dependencies = nil
		clear(depDedup)
		for _, d := range deps {
			addDep(d)
		}
	}
	res.Dependencies = suppressRedundantWildcardDeps(res.Dependencies)
	compare := func(a, b domain.InferredDepInfo) int {
		return cmp.Or(cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Producer, b.Producer),
			cmp.Compare(a.OperationKey, b.OperationKey), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Evidence, b.Evidence))
	}
	slices.SortFunc(res.Dependencies, compare)
	// Deduplicate only after canonicalizing operation keys. The same line
	// may call two operations, or use aliases for a single operation.
	slices.SortFunc(res.CallSites, compare)
	res.CallSites = slices.CompactFunc(res.CallSites, func(a, b domain.InferredDepInfo) bool {
		return compare(a, b) == 0
	})

	markUsedGaps(res)
	if len(res.ImplementationFindings) > 0 {
		owner := map[string]string{}
		for _, spec := range res.Specs {
			owner[spec.RelPath] = spec.ServiceName
		}
		for i := range res.ImplementationFindings {
			f := &res.ImplementationFindings[i]
			f.ServiceName = owner[f.SpecPath]
		}
	}
	res.RouteMatches = matches
	res.ImplementationFindings = append(res.ImplementationFindings, findings...)
	finalizeEndpointsAndCalls(res, svcs)
	return res, nil
}

func parseDeclaredHostEndpoint(raw string) (host, basePath string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	if !strings.Contains(s, "://") && !strings.HasPrefix(s, "//") {
		if strings.HasPrefix(s, "/") {
			basePath = cleanServerBasePath(s)
			return "", basePath, basePath != ""
		}
		s = "//" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return "", "", false
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if h == "localhost" || h == "127.0.0.1" || h == "0.0.0.0" {
		h = ""
	}
	bp := cleanServerBasePath(u.Path)
	if h == "" && bp == "" {
		return "", "", false
	}
	return h, bp, true
}

func cleanServerBasePath(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" || !strings.HasPrefix(base, "/") {
		return ""
	}
	if path.Clean(base) != base || len(base) > 2048 || strings.ContainsAny(base, "{}[]<>:*?#$\\ \t\r\n") {
		return ""
	}
	return base
}

func finalizeEndpointsAndCalls(res *AutoDetectResult, svcs map[string]*serviceRecord) {
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		if rec.kind != "" && rec.kind != domain.NodeService {
			continue
		}
		res.Endpoints = append(res.Endpoints, rec.declaredEndpoints...)
		for _, alias := range sortedKeys(rec.aliases) {
			h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(alias), "."))
			if h != "" {
				res.Endpoints = append(res.Endpoints, DiscoveredEndpoint{
					ServiceName: rec.name,
					Host:        h,
					Source:      "alias",
				})
			}
		}
	}
	if len(res.Endpoints) > 0 {
		cmpEP := func(a, b DiscoveredEndpoint) int {
			return cmp.Or(
				cmp.Compare(a.ServiceName, b.ServiceName),
				cmp.Compare(a.Host, b.Host),
				cmp.Compare(a.BasePath, b.BasePath),
				cmp.Compare(a.Source, b.Source),
			)
		}
		slices.SortFunc(res.Endpoints, cmpEP)
		res.Endpoints = slices.CompactFunc(res.Endpoints, func(a, b DiscoveredEndpoint) bool {
			return cmpEP(a, b) == 0
		})
	}
	if len(res.OutboundCalls) > 0 {
		cmpCall := func(a, b DiscoveredOutboundCall) int {
			return cmp.Or(
				cmp.Compare(a.Consumer, b.Consumer),
				cmp.Compare(a.Protocol, b.Protocol),
				cmp.Compare(a.OperationKey, b.OperationKey),
				cmp.Compare(a.TargetHost, b.TargetHost),
				cmp.Compare(a.TargetEnv, b.TargetEnv),
				cmp.Compare(a.CallSite, b.CallSite),
			)
		}
		slices.SortFunc(res.OutboundCalls, cmpCall)
		res.OutboundCalls = slices.CompactFunc(res.OutboundCalls, func(a, b DiscoveredOutboundCall) bool {
			return cmpCall(a, b) == 0
		})
	}
}

// ToScanResponse converts an AutoDetectResult to the public API ScanResponse DTO.
func (r *AutoDetectResult) ToScanResponse(imported bool, report *domain.SyncReport) *domain.ScanResponse {
	specs := make([]domain.DiscoveredSpecInfo, 0, len(r.Specs))
	for _, sp := range r.Specs {
		specs = append(specs, domain.DiscoveredSpecInfo{
			ServiceName:   sp.ServiceName,
			InterfaceName: sp.InterfaceName,
			RelPath:       sp.RelPath,
			Protocol:      sp.Protocol,
		})
	}
	deps := r.Dependencies
	if deps == nil {
		deps = []domain.InferredDepInfo{}
	}
	svcs := r.Services
	if svcs == nil {
		svcs = []domain.DiscoveredService{}
	}
	return &domain.ScanResponse{
		RouteMatches:           r.RouteMatches,
		ClientSnapshots:        r.ClientSnapshots,
		ImplementationFindings: r.ImplementationFindings,
		Path:                   r.RootDir,
		Imported:               imported,
		Services:               svcs,
		Specs:                  specs,
		Dependencies:           deps,
		CodeOwners:             r.CodeOwners,
		Report:                 report,
	}
}

func testComposeFile(name string) bool {
	for _, token := range strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		switch token {
		case "test", "tests", "e2e", "ci":
			return true
		}
	}
	return false
}

func loadRepoDotEnv(root fs.FS) map[string]string {
	data, ok := readCandidate(root, ".env", 256<<10)
	if !ok {
		return nil
	}
	env := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k != "" {
			env[k] = v
		}
	}
	return env
}

// expandComposeEnv performs simple Docker Compose ${VAR}, ${VAR:-default}, and ${VAR-default} substitution.
func expandComposeEnv(raw string, env map[string]string) string {
	if !strings.Contains(raw, "${") {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		idx := strings.Index(raw[i:], "${")
		if idx < 0 {
			b.WriteString(raw[i:])
			break
		}
		b.WriteString(raw[i : i+idx])
		exprStart := i + idx + 2
		closeIdx := strings.IndexByte(raw[exprStart:], '}')
		if closeIdx < 0 {
			b.WriteString(raw[i+idx:])
			break
		}
		expr := raw[exprStart : exprStart+closeIdx]
		i = exprStart + closeIdx + 1

		var name, def string
		var hasColonDash, hasDash bool
		if n, d, ok := strings.Cut(expr, ":-"); ok {
			name, def, hasColonDash = strings.TrimSpace(n), d, true
		} else if n, d, ok := strings.Cut(expr, "-"); ok {
			name, def, hasDash = strings.TrimSpace(n), d, true
		} else {
			name = strings.TrimSpace(expr)
		}
		val, exists := env[name]
		switch {
		case hasColonDash:
			if exists && val != "" {
				b.WriteString(val)
			} else {
				b.WriteString(def)
			}
		case hasDash:
			if exists {
				b.WriteString(val)
			} else {
				b.WriteString(def)
			}
		default:
			if exists {
				b.WriteString(val)
			}
		}
	}
	return b.String()
}

// reconcileComposeDirectoryDuplicates merges directory or code-marker services
// that resolve to the exact same directory as a single docker-compose service.
func reconcileComposeDirectoryDuplicates(
	svcs map[string]*serviceRecord,
	compose *composeEvidence,
	explicitDeps []domain.InferredDepInfo,
	res *AutoDetectResult,
) {
	composeByDir := map[string][]*serviceRecord{}
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		if rec.kind == domain.NodeService && rec.source == "docker-compose" && !rec.imageOnly && rec.rootPath != "" {
			composeByDir[rec.rootPath] = append(composeByDir[rec.rootPath], rec)
		}
	}
	if len(composeByDir) == 0 {
		return
	}
	rewrites := map[string]string{}
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		if rec == nil || rec.kind != domain.NodeService || rec.rootPath == "" {
			continue
		}
		if rec.source != "directory" && rec.source != "code-marker" {
			continue
		}
		owners := composeByDir[rec.rootPath]
		if len(owners) != 1 || owners[0].name == rec.name {
			continue
		}
		dst := owners[0]
		mergeServiceRecords(dst, rec)
		rewrites[rec.name] = dst.name
		delete(svcs, rec.name)
	}
	if len(rewrites) == 0 {
		return
	}
	for i := range compose.depends {
		if to, ok := rewrites[compose.depends[i].consumer]; ok {
			compose.depends[i].consumer = to
		}
		if to, ok := rewrites[compose.depends[i].producer]; ok {
			compose.depends[i].producer = to
		}
	}
	for i := range explicitDeps {
		if to, ok := rewrites[explicitDeps[i].Consumer]; ok {
			explicitDeps[i].Consumer = to
		}
		if to, ok := rewrites[explicitDeps[i].Producer]; ok {
			explicitDeps[i].Producer = to
		}
	}
	for i := range res.Specs {
		if to, ok := rewrites[res.Specs[i].ServiceName]; ok {
			res.Specs[i].ServiceName = to
		}
	}
}

func mergeServiceRecords(dst, src *serviceRecord) {
	if dst.language == "" && src.language != "" {
		dst.language = src.language
	}
	if dst.image == "" && src.image != "" {
		dst.image = src.image
	}
	for k := range src.ifaces {
		dst.ifaces[k] = true
	}
	for k := range src.deps {
		if k != dst.name {
			dst.deps[k] = true
		}
	}
	delete(dst.deps, dst.name)
	if len(src.aliases) > 0 {
		if dst.aliases == nil {
			dst.aliases = map[string]string{}
		}
		for k, v := range src.aliases {
			if k != dst.name {
				if _, exists := dst.aliases[k]; !exists {
					dst.aliases[k] = v
				}
			}
		}
	}
	if len(src.kubeNamespaces) > 0 {
		if dst.kubeNamespaces == nil {
			dst.kubeNamespaces = map[string]bool{}
		}
		for ns := range src.kubeNamespaces {
			dst.kubeNamespaces[ns] = true
		}
	}
	if len(src.declaredHosts) > 0 {
		if dst.declaredHosts == nil {
			dst.declaredHosts = map[string]bool{}
		}
		for h := range src.declaredHosts {
			dst.declaredHosts[h] = true
		}
	}
	for _, bp := range src.declaredBasePaths {
		if bp != "" && !containsString(dst.declaredBasePaths, bp) {
			dst.declaredBasePaths = append(dst.declaredBasePaths, bp)
		}
	}
	for _, ep := range src.declaredEndpoints {
		ep.ServiceName = dst.name
		dst.declaredEndpoints = append(dst.declaredEndpoints, ep)
	}
	if len(src.destinations) > 0 {
		if dst.destinations == nil {
			dst.destinations = map[string][]string{}
		}
		for k, v := range src.destinations {
			dst.destinations[k] = uniqueSorted(append(dst.destinations[k], v...))
		}
	}
	if len(src.envTargets) > 0 {
		if dst.envTargets == nil {
			dst.envTargets = map[string]string{}
		}
		for k, v := range src.envTargets {
			if _, exists := dst.envTargets[k]; !exists {
				dst.envTargets[k] = v
			}
		}
	}
	dst.envVars = append(dst.envVars, src.envVars...)
	dst.configs = append(dst.configs, src.configs...)
	dst.kubeArgs = append(dst.kubeArgs, src.kubeArgs...)
	dst.kubeManifestDirs = append(dst.kubeManifestDirs, src.kubeManifestDirs...)
	for _, r := range src.kubeRoutes {
		if !containsString(dst.kubeRoutes, r) {
			dst.kubeRoutes = append(dst.kubeRoutes, r)
		}
	}
}

func suppressRedundantWildcardDeps(deps []domain.InferredDepInfo) []domain.InferredDepInfo {
	type edgePair struct{ consumer, producer string }
	hasExplicitOp := map[edgePair]bool{}
	for _, d := range deps {
		if d.OperationKey != "" && d.OperationKey != "*" {
			hasExplicitOp[edgePair{d.Consumer, d.Producer}] = true
		}
	}
	if len(hasExplicitOp) == 0 {
		return deps
	}
	out := deps[:0]
	for _, d := range deps {
		if (d.OperationKey == "" || d.OperationKey == "*") &&
			(d.Source == "code:env" || d.Source == "code:client-snapshot") &&
			hasExplicitOp[edgePair{d.Consumer, d.Producer}] {
			continue
		}
		out = append(out, d)
	}
	return out
}

func isComposeTestRunner(svcName, dockerfilePath, image string) bool {
	lowerName := strings.ToLower(strings.TrimSpace(svcName))
	for _, needle := range []string{"playwright", "cypress", "selenium", "integration-test", "integration_test"} {
		if strings.Contains(lowerName, needle) {
			return true
		}
	}
	for _, tok := range strings.FieldsFunc(lowerName, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		if tok == "e2e" {
			return true
		}
	}
	if dockerfilePath != "" {
		base := strings.ToLower(path.Base(filepath.ToSlash(strings.TrimSpace(dockerfilePath))))
		for _, suf := range []string{".playwright", ".test", ".e2e", ".cypress"} {
			if strings.HasSuffix(base, suf) {
				return true
			}
		}
	}
	lowerImg := strings.ToLower(strings.TrimSpace(image))
	for _, needle := range []string{"playwright", "cypress/included", "selenium/"} {
		if strings.Contains(lowerImg, needle) {
			return true
		}
	}
	return false
}

func parseDockerCompose(
	root fs.FS,
	data []byte,
	composeFile string,
	dotEnv map[string]string,
	ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord,
	compose *composeEvidence,
) bool {
	var doc struct {
		Services map[string]struct {
			Extends     any    `yaml:"extends"`
			Image       string `yaml:"image"`
			Build       any    `yaml:"build"`
			Restart     string `yaml:"restart"`
			DependsOn   any    `yaml:"depends_on"`
			Environment any    `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Services) == 0 {
		return false
	}

	composeDir := filepath.Dir(composeFile)
	// A buildless, imageless base referenced by a local extends clause
	// supplies configuration. It cannot own the entire repository.
	bases := map[string]bool{}
	for _, svc := range doc.Services {
		switch ext := svc.Extends.(type) {
		case string:
			bases[ext] = true
		case map[string]any:
			if name, ok := ext["service"].(string); ok && ext["file"] == nil {
				bases[name] = true
			}
		}
	}
	databases := map[string]bool{}
	for svcName, svcDef := range doc.Services {
		if svcDef.Build == nil && svcDef.Image == "" {
			if bases[svcName] && svcDef.Extends == nil {
				if compose.templates == nil {
					compose.templates = map[composeReference]bool{}
				}
				compose.templates[composeReference{composeFile, svcName}] = true
				continue
			}
			// An override can re-export a base from a different file.
			// Do not recreate it from an otherwise empty forwarding entry.
			ext, _ := svcDef.Extends.(map[string]any)
			file, _ := ext["file"].(string)
			if file != "" && ext["service"] == svcName && svcDef.Environment == nil && svcDef.DependsOn == nil && svcDef.Restart == "" {
				compose.forwarded = append(compose.forwarded, composeReference{path.Join(composeDir, file), svcName})
				continue
			}
		}
		image := expandComposeEnv(svcDef.Image, dotEnv)
		if svcDef.Build == nil && isOneShotComposeHelper(image, svcDef.Restart) {
			continue
		}
		kind := domain.NodeService
		if svcDef.Build == nil {
			imgKind, skip := classifyImageKind(image)
			if skip {
				continue
			}
			kind = imgKind
		}
		rootPath := ""
		dockerfilePath := ""
		hasBuild := false
		switch b := svcDef.Build.(type) {
		case string:
			rootPath = joinRel(composeDir, expandComposeEnv(b, dotEnv))
			hasBuild = true
		case map[string]any:
			if rawCtx, ok := b["context"].(string); ok {
				rootPath = joinRel(composeDir, expandComposeEnv(rawCtx, dotEnv))
				hasBuild = true
			}
			if rawDF, ok := b["dockerfile"].(string); ok {
				dockerfilePath = expandComposeEnv(rawDF, dotEnv)
				hasBuild = true
			}
			if rootPath == "" && dockerfilePath != "" {
				dfDir := normalizeRelPath(path.Dir(joinRel(rootPath, dockerfilePath)))
				if dfDir != "" && fs.ValidPath(dfDir) {
					if info, err := fs.Stat(root, dfDir); err == nil && info.IsDir() {
						rootPath = dfDir
					}
				}
			}
		}
		if isComposeTestRunner(svcName, dockerfilePath, image) {
			continue
		}
		rec := ensureSvc(svcName, rootPath, "docker-compose", kind)
		if rec == nil {
			continue
		}
		if image != "" && rec.image == "" {
			rec.image = image
		}
		// Only a build context establishes source ownership. An image
		// declaration alone must not displace an existing local project.
		if hasBuild && !rec.hasExplicitR {
			rec.rootPath, rec.hasExplicitR, rec.imageOnly = rootPath, true, false
		} else if image != "" && rec.rootPath == "" && !rec.hasExplicitR {
			rec.imageOnly = true
		}

		// depends_on: list or map
		switch d := svcDef.DependsOn.(type) {
		case []any:
			for _, item := range d {
				if target, ok := item.(string); ok && target != "" {
					compose.depends = append(compose.depends, composeDependency{svcName, target})
				}
			}
		case map[string]any:
			for target := range d {
				if target != "" {
					compose.depends = append(compose.depends, composeDependency{svcName, target})
				}
			}
		}

		// environment: map or list of KEY=VAL
		start := len(rec.envVars)
		switch e := svcDef.Environment.(type) {
		case map[string]any:
			for _, k := range sortedKeys(e) {
				if v := e[k]; v != nil {
					rec.envVars = append(rec.envVars, envEntry{key: k, value: fmt.Sprint(v), src: "docker-compose:env"})
				}
			}
		case []any:
			for _, item := range e {
				if s, ok := item.(string); ok {
					parts := strings.SplitN(s, "=", 2)
					if len(parts) == 2 {
						rec.envVars = append(rec.envVars, envEntry{key: parts[0], value: parts[1], src: "docker-compose:env"})
					}
				}
			}
		}
		collectComposeDatabaseHints(databases, svcName, rec.envVars[start:])
	}
	for name, service := range doc.Services {
		image := expandComposeEnv(service.Image, dotEnv)
		if image != "" || service.Build != nil {
			compose.recordDatabase(name, image, service.Build == nil && databases[name])
		}
	}
	return true
}

func isInfraImage(image string) bool {
	if image == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(image))
	// Strip registry prefix like docker.io/library/
	if strings.HasPrefix(lower, "docker.io/library/") {
		lower = strings.TrimPrefix(lower, "docker.io/library/")
	} else if strings.HasPrefix(lower, "docker.io/") {
		lower = strings.TrimPrefix(lower, "docker.io/")
	}
	for _, prefix := range infraImagePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func extractReferencedServices(env envEntry, hosts map[string]*serviceRecord, bindings repoBindings) []string {
	val := env.value
	if env.namespace != "" {
		id, ok := kubeDestination(val, env.key, env.namespace)
		if ok {
			if name := bindings.service(id.name, id.namespace); name != "" {
				return []string{name}
			}
			if rec := serviceHost(id.name, id.namespace, hosts); rec != nil {
				return []string{rec.name}
			}
		}
		return nil
	}
	found := map[string]bool{}
	checkHost := func(host string) {
		if name, ok := bindings.forCaller(strings.ToLower(host), nil); ok {
			found[name] = true
			return
		}
		if rec := serviceHost(host, "", hosts); rec != nil {
			found[rec.name] = true
		}
	}
	for _, m := range hostURLPattern.FindAllStringSubmatch(val, -1) {
		if len(m) > 1 {
			checkHost(m[1])
		}
	}
	for _, m := range hostPortPattern.FindAllStringSubmatch(val, -1) {
		if len(m) > 1 {
			checkHost(m[1])
		}
	}
	return sortedKeys(found)
}

// Shared build contexts are common for workers, schedulers and API servers.
// A single declared service or an exact project name can disambiguate them.
// In the absence of either, do not select whichever map entry appears first.
func projectOwner(names []string, svcs map[string]*serviceRecord, project string) string {
	if len(names) == 1 {
		return names[0]
	}
	var declared []string
	for _, name := range names {
		if svcs[name].source == "tessera.yaml" {
			declared = append(declared, name)
		}
	}
	if len(declared) == 1 {
		return declared[0]
	}
	for _, name := range names {
		if name == project {
			return name
		}
	}
	return ""
}

func matchSpecToService(sp DiscoveredSpec, svcs map[string]*serviceRecord, absRoot string) string {
	var candidates, local, roots, owners []string
	longest := 0
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		if rec.kind != domain.NodeService || rec.source == "protobuf:contract-only" {
			continue
		}
		candidates = append(candidates, name)
		if !rec.imageOnly && rec.source != "repo" {
			local = append(local, name)
			if rec.rootPath == "" {
				roots = append(roots, name)
			}
		}
		if rec.rootPath == "" || !strings.HasPrefix(sp.RelPath, rec.rootPath+"/") {
			continue
		}
		if n := len(rec.rootPath); n >= longest {
			if n > longest {
				owners = nil
				longest = n
			}
			owners = append(owners, name)
		}
	}
	if len(owners) == 1 {
		return owners[0]
	}
	if len(owners) > 0 {
		candidates = owners
	}

	// Prefer an exact filename, then the closest named directory. Keep
	// prefix matches only when they identify exactly one service.
	dirs := strings.Split(filepath.ToSlash(filepath.Dir(sp.RelPath)), "/")
	for i := len(dirs); i >= 0; i-- {
		hint := sp.Name
		if i < len(dirs) {
			hint = dirs[i]
		}
		for _, name := range candidates {
			if strings.EqualFold(hint, name) {
				return name
			}
		}
	}
	stem := strings.ToLower(sp.Name)
	if !genericSpecStems[stem] {
		var matches []string
		for _, name := range candidates {
			lower := strings.ToLower(name)
			if strings.HasPrefix(lower, stem+"-") || strings.HasPrefix(lower, stem+"_") || strings.HasPrefix(stem, lower+"-") {
				matches = append(matches, name)
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
	}

	repo := filepath.Base(absRoot)
	if len(owners) > 0 {
		if owner := projectOwner(owners, svcs, repo); owner != "" {
			return owner
		}
	} else if owner := projectOwner(roots, svcs, repo); owner != "" {
		return owner
	} else if len(local) == 1 {
		return local[0]
	}

	// An ambiguous document still deserves an inspectable repository
	// owner, separate from unrelated deployments or infrastructure.
	parent := strings.TrimSpace(dirs[len(dirs)-1])
	if parent != "" && !genericSpecDirs[strings.ToLower(parent)] {
		repo = parent
	}
	if strings.TrimSpace(repo) == "" {
		repo = "contracts"
	}
	for svcs[repo] != nil && svcs[repo].kind != domain.NodeService {
		repo += "-api"
	}
	return repo
}

func inferRootFromSpec(relPath, svcName string) string {
	dir := filepath.ToSlash(filepath.Dir(relPath))
	if dir == "." || genericSpecDirs[strings.ToLower(dir)] {
		return ""
	}
	return dir
}

func deriveInterfaceName(svcName, fileStem string, proto domain.Protocol, used map[string]map[string]bool) string {
	if used[svcName] == nil {
		used[svcName] = map[string]bool{}
	}
	base := fileStem
	if genericSpecStems[strings.ToLower(fileStem)] || strings.EqualFold(fileStem, svcName) {
		switch proto {
		case domain.ProtocolOpenAPI:
			base = svcName + "-http"
		case domain.ProtocolGRPC:
			base = svcName + "-grpc"
		case domain.ProtocolGraphQL:
			base = svcName + "-graphql"
		default:
			base = svcName + "-" + string(proto)
		}
	}
	candidate := base
	for i := 2; used[svcName][candidate]; i++ {
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
	used[svcName][candidate] = true
	return candidate
}

func matchCodeOwner(rootPath, svcName string, specs []AutoDetectSpec, owners map[string]string) string {
	candidates := []string{}
	if rootPath != "" {
		candidates = append(candidates, "/"+strings.TrimPrefix(rootPath, "/")+"/")
		candidates = append(candidates, strings.TrimPrefix(rootPath, "/"))
	}
	for _, sp := range specs {
		if sp.ServiceName == svcName {
			candidates = append(candidates, "/"+strings.TrimPrefix(sp.RelPath, "/"))
			candidates = append(candidates, sp.RelPath)
		}
	}

	bestOwner := ""
	bestLen := -1
	for pattern, owner := range owners {
		cleanPat := strings.TrimSpace(pattern)
		if cleanPat == "*" {
			if bestLen < 0 {
				bestOwner = owner
				bestLen = 0
			}
			continue
		}
		normPat := strings.TrimPrefix(strings.TrimSuffix(cleanPat, "*"), "/")
		for _, c := range candidates {
			normC := strings.TrimPrefix(c, "/")
			if strings.HasPrefix(normC, normPat) && len(normPat) > bestLen {
				bestLen = len(normPat)
				bestOwner = owner
			}
		}
	}
	return bestOwner
}

func cleanTeamSlug(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	s = strings.ToLower(s)
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func sourcePriority(src string) int {
	switch src {
	case "tessera.yaml":
		return 5
	case "docker-compose":
		return 4
	case "kubernetes":
		return 3
	case "directory":
		return 2
	default:
		return 1
	}
}

func normalizeRelPath(p string) string {
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimPrefix(p, "./")
	if p == "." {
		return ""
	}
	return p
}

func joinRel(baseDir, sub string) string {
	if sub == "" {
		return normalizeRelPath(baseDir)
	}
	if baseDir == "" || baseDir == "." {
		return normalizeRelPath(sub)
	}
	return normalizeRelPath(filepath.Join(baseDir, sub))
}

func matchesAnyPrefix(relPath string, prefixes []string) bool {
	for _, pref := range prefixes {
		if relPath == pref || strings.HasPrefix(relPath, pref+"/") {
			return true
		}
	}
	return false
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Open first, then check the opened file. This avoids a second metadata
// lookup and bounds allocation even if the path changes during discovery.
// Only optional auto-detection candidates can be silently skipped here.
func readCandidate(root fs.FS, rel string, limit int64) ([]byte, bool) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > limit {
		return nil, false
	}
	buf := make([]byte, info.Size())
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, false
	}
	return buf, true
}

// Only consider files the scanner already read. Ignore inline strings and
// nested component maps in arbitrary JSON and YAML.
var componentRoot = regexp.MustCompile(`^(?:\x{feff})?(?:\s|#[^\n]*\n|---\s)*(?:\{\s*)?(?:components|security|"components"|"security"|'components'|'security')\s*:`)

func ComponentCandidate(content string) bool {
	return strings.Contains(content, "components") && componentRoot.MatchString(content)
}

func (r *AutoDetectResult) addFragment(file, content string) {
	if r.fragmentBytes+len(content) > 8<<20 {
		return
	}
	if r.ComponentFragments == nil {
		r.ComponentFragments = map[string]string{}
	}
	r.ComponentFragments[file] = content
	r.fragmentBytes += len(content)
}

package discovery

import (
	"encoding/json"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/gosource"
)

var (
	reDotEnvKey  = regexp.MustCompile(`(?m)^(?:export\s+)?([A-Z][A-Z0-9_]{1,})\s*=`)
	rePyProjName = regexp.MustCompile(`(?m)^name\s*=\s*["']([^"']+)["']`)
)

var ignoredMarkerDirs = map[string]bool{
	"testdata": true, "test": true, "tests": true, "__tests__": true,
	"examples": true, "example": true, "docs": true, "doc": true,
	"scripts": true, "migrations": true, "e2e": true, "fixtures": true,
	"charts": true, "site": true, "docker": true, "prompts": true, "adrs": true,
	"sdk": true, "sdks": true, "clients": true,
}

// discoverCodeMarkerServices inspects directories for go.mod, package.json, pyproject.toml,
// requirements.txt, and Dockerfile to detect services and languages even with zero tessera.yaml/compose/openapi.
func discoverCodeMarkerServices(root fs.FS, absRoot string, svcs map[string]*serviceRecord, ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord, specs []DiscoveredSpec) map[string]bool {
	entryDirs := map[string]bool{}
	rustMainDirs := map[string]bool{}
	var rootMain, cmdMain, rootRustMain bool
	unclaimed := map[string]bool{}
	markers := map[string]*projectMarker{}
	getMarker := func(relDir string) *projectMarker {
		relDir = normalizeRelPath(relDir)
		m, ok := markers[relDir]
		if !ok {
			m = &projectMarker{}
			markers[relDir] = m
		}
		return m
	}

	_ = fs.WalkDir(root, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && rel != ".") {
				return fs.SkipDir
			}
			if rel != "." && ignoredMarkerDirs[strings.ToLower(name)] {
				return fs.SkipDir
			}
			// Keep marker scan shallow (depth <= 3), allowing nested <svc>/cmd/<bin>/main.go
			depth := strings.Count(rel, "/")
			if rel != "." && depth >= 3 && !(depth == 3 && path.Base(path.Dir(rel)) == "cmd") {
				return fs.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		base := d.Name()
		lower := strings.ToLower(base)
		relDir := normalizeRelPath(filepath.Dir(rel))

		switch lower {
		case "go.mod":
			m := getMarker(relDir)
			m.hasGoMod = true
			if m.lang == "" {
				m.lang = "go"
			}
			if data, ok := readCandidate(root, rel, 1<<20); ok {
				if mod := gosource.ModuleAt(path.Dir(rel), string(data)); mod.Name != "" {
					if name := deriveGoModuleServiceName(mod.Name); name != "" {
						m.inferredSvc = name
					}
				}
			}
		case "package.json":
			m := getMarker(relDir)
			data, _ := readCandidate(root, rel, 1<<20)
			m.nodePackage(data)
			if m.lang == "" {
				if _, err := fs.Stat(root, joinRel(relDir, "tsconfig.json")); err == nil {
					m.lang = "typescript"
				} else {
					m.lang = "javascript"
				}
			}
		case "pyproject.toml", "requirements.txt":
			data, _ := readCandidate(root, rel, 1<<20)
			getMarker(relDir).pythonPackage(data, lower == "pyproject.toml")
		case "cargo.toml":
			data, _ := readCandidate(root, rel, 1<<20)
			getMarker(relDir).cargoPackage(data)
		case "gemfile":
			data, _ := readCandidate(root, rel, 1<<20)
			getMarker(relDir).gemfilePackage(data)
		case "composer.json":
			data, _ := readCandidate(root, rel, 1<<20)
			getMarker(relDir).composerPackage(data)
		case "pom.xml", "build.gradle", "build.gradle.kts":
			// A build file can locate an existing workload. A JVM library
			// alone does not imply a separately deployed service.
			if workloadProject(svcs, relDir) != nil {
				if m := getMarker(relDir); m.lang == "" {
					m.lang = "java"
				}
			}
		case "dockerfile":
			getMarker(relDir).docker = true
		default:
			if strings.HasSuffix(lower, ".csproj") {
				data, _ := readCandidate(root, rel, 1<<20)
				getMarker(relDir).csharpPackage(data)
			} else if (!entryDirs[relDir] || lower == "main.go") && markerEntry(root, rel, lower) {
				entryDirs[relDir] = true
				if lower == "main.rs" {
					rustMainDirs[relDir] = true
				}
				switch rel {
				case "main.go":
					rootMain = true
				case "cmd/main.go":
					cmdMain = true
				case "src/main.rs":
					rootRustMain = true
				}
			}
		}
		return nil
	})
	// Retain packages with a contract, even where they are hosted by
	// another process. Attribute each entry point or document to the
	// closest package, never a sibling or an enclosing workspace.
	nearest := func(dir string) *projectMarker {
		for dir != "" {
			if m := markers[dir]; m != nil {
				return m
			}
			dir = normalizeRelPath(filepath.Dir(dir))
		}
		return nil
	}
	specNames := map[string]bool{}
	for _, spec := range specs {
		if m := nearest(normalizeRelPath(filepath.Dir(spec.RelPath))); m != nil {
			m.contract = true
		}
		if spec.Protocol == domain.ProtocolOpenAPI {
			stem := strings.ToLower(spec.Name)
			specNames[stem] = true
			for _, suffix := range []string{"-openapi", "-swagger"} {
				if name, tail, ok := strings.Cut(stem, suffix); ok && (tail == "" || strings.HasPrefix(tail, "-")) {
					specNames[name] = true
				}
			}
		}
	}
	for dir := range entryDirs {
		if m := nearest(dir); m != nil {
			m.launch = true
		}
	}
	for dir := range rustMainDirs {
		if m := nearest(dir); m != nil {
			m.cargoHasMain = true
		}
	}
	alignWorkloadProjects(svcs, markers, unclaimed)

	// Skip image-only compose services (like ollama) when checking code-marker language enrichment.
	// Do not leak a repo-root marker's language onto Kubernetes workloads whose root is ""
	// merely because their manifests live under k8s/deploy/manifests.
	rootProjectName := filepath.Base(absRoot)
	if rootM := markers[""]; rootM != nil && rootM.inferredSvc != "" {
		rootProjectName = rootM.inferredSvc
	}
	for _, rec := range svcs {
		if rec.kind != domain.NodeService || rec.imageOnly {
			continue
		}
		if rec.rootPath == "" && rec.source == "kubernetes" && !rec.hasExplicitR {
			if !strings.EqualFold(rec.name, rootProjectName) && !strings.EqualFold(rec.name, filepath.Base(absRoot)) {
				continue
			}
		}
		if m, ok := markers[rec.rootPath]; ok && m.lang != "" {
			rec.language = m.lang
		} else if strings.HasPrefix(rec.rootPath, "cmd/") {
			if rootM, ok := markers[""]; ok && rootM.hasGoMod {
				rec.language = "go"
			}
		}
	}

	// Build lookup of already-claimed rootPaths
	claimedRoots := map[string]*serviceRecord{}
	for name, dir := range sharedComposePackages(svcs, markers, specNames) {
		if dir != "" {
			if rec := ensureSvc(name, dir, "code-marker", domain.NodeService); rec != nil {
				rec.language = markers[dir].lang
			}
		}
	}
	appServiceCount := 0
	hasRoot := false
	for _, rec := range svcs {
		if rec.kind == domain.NodeService && !rec.imageOnly {
			appServiceCount++
			if rec.rootPath != "" {
				claimedRoots[rec.rootPath] = rec
			} else if rec.source != "kubernetes" || rec.hasExplicitR ||
				strings.EqualFold(rec.name, rootProjectName) || strings.EqualFold(rec.name, filepath.Base(absRoot)) {
				hasRoot = true
			}
		}
	}

	// 2. Register subdirectory code-marker services (skip root "" for now)
	for _, dir := range sortedKeys(markers) {
		if dir == "" {
			continue
		}
		m := markers[dir]
		if existing, ok := claimedRoots[dir]; ok {
			if existing.language == "" && m.lang != "" {
				existing.language = m.lang
			}
			continue
		}
		if isCargoLibRollup(dir, m, markers, rootRustMain) {
			continue
		}
		if unclaimed[dir] || !m.runnable(dir) {
			if !(m.lang == "rust" && isCargoWorkspaceMember(dir, markers)) {
				unclaimed[dir] = true
			}
			continue
		}
		// Skip nested subdirs inside an already claimed service root,
		// except workspace children and nested standalone Go modules (own go.mod + main.go/Dockerfile).
		insideClaimed := false
		for cr := range claimedRoots {
			if strings.HasPrefix(dir, cr+"/") {
				if parent := markers[cr]; parent != nil && parent.workspace && claimedRoots[cr].source == "code-marker" {
					continue
				}
				if m.hasGoMod && (m.launch || m.docker) {
					continue
				}
				insideClaimed = true
				break
			}
		}
		if insideClaimed {
			continue
		}

		name := filepath.Base(dir)
		if m.inferredSvc != "" && (isSimpleDirName(name) || m.lang == "rust") {
			name = m.inferredSvc
		} else if name == "src" && m.docker {
			// A nested build context commonly lives at <service>/src.
			// Do not create a second service literally named "src".
			parent := filepath.Base(filepath.Dir(dir))
			if rec := svcs[parent]; rec != nil && rec.kind == domain.NodeService {
				name = parent
			}
		}
		rec := ensureSvc(name, dir, "code-marker", domain.NodeService)
		if rec != nil {
			if rec.language == "" {
				rec.language = m.lang
			}
			claimedRoots[dir] = rec
			appServiceCount++
		}
	}

	// Infer a root service only when there is application evidence. A directory
	// alone is not a service. Standalone specs are assigned in the next pass.
	rootM := markers[""]
	// A flat cmd/main.go belongs to the enclosing module unless cmd has
	// its own project. Named cmd/<service> binaries remain independent.
	rootGo := rootM != nil && rootM.hasGoMod && (rootMain ||
		cmdMain && markers["cmd"] == nil && claimedRoots["cmd"] == nil)
	rootRust := rootM != nil && rootM.lang == "rust" && (rootM.launch || rootRustMain)
	if appServiceCount == 0 || (!hasRoot && rootM != nil && (entryDirs[""] || rootGo || rootRust)) {
		svcName := filepath.Base(absRoot)
		lang := ""
		if rootM != nil {
			if rootM.inferredSvc != "" {
				svcName = rootM.inferredSvc
			}
			lang = rootM.lang
		}
		if rootGo && rootM.inferredSvc != "" {
			if rec := uniqueModuleImage(svcs, rootM.inferredSvc); rec != nil {
				rec.imageOnly, rec.language = false, "go"
				return unclaimed
			}
		}
		if lang == "" {
			lang = detectLanguageOutside(root, ".", unclaimed)
		}
		if rootM == nil && lang == "" {
			return unclaimed
		}
		if svcName != "" && svcName != "." && svcName != "/" {
			rec := ensureSvc(svcName, "", "code-marker", domain.NodeService)
			if rec != nil && rec.language == "" {
				rec.language = lang
			}
		}
	} else if rootM != nil && rootM.hasGoMod {
		// If root has go.mod and there is exactly 1 Go cmd/<name> service, ensure its language is "go"
		for _, rec := range svcs {
			if rec.kind == domain.NodeService && strings.HasPrefix(rec.rootPath, "cmd/") && rec.language == "" {
				rec.language = "go"
			}
		}
	}
	return unclaimed
}

func analyzeGoMod(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		mod := fields[0]
		if mod == "require" && len(fields) >= 2 {
			mod = fields[1]
		}
		matchPackageToInfra(sig, mod)
	}
}

func analyzePackageJSON(sig *codeSignals, rec *serviceRecord, raw []byte) {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return
	}
	if rec.language == "" {
		if _, ok := pkg.DevDependencies["typescript"]; ok {
			rec.language = "typescript"
		} else if _, ok := pkg.Dependencies["typescript"]; ok {
			rec.language = "typescript"
		} else {
			rec.language = "javascript"
		}
	}
	for dep := range pkg.Dependencies {
		matchPackageToInfra(sig, dep)
	}
	for dep := range pkg.DevDependencies {
		if dep == "prisma" {
			matchPackageToInfra(sig, dep)
		}
	}
}

func analyzePythonManifest(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Handle requirements.txt ("psycopg2-binary>=2.9") and pyproject.toml ("\"redis>=5.0\",")
		cleaned := strings.Trim(line, "\"',[] ")
		pkg := strings.FieldsFunc(cleaned, func(r rune) bool {
			return r == '=' || r == '>' || r == '<' || r == '~' || r == '!' || r == '[' || r == ' ' || r == ';'
		})
		if len(pkg) > 0 {
			matchPackageToInfra(sig, strings.ToLower(pkg[0]))
		}
	}
}

func analyzeDotEnv(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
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
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && reDotEnvKey.MatchString(k+"=") && !ignoredEnvVars[k] {
			sig.envVars[k] = true
			checkEnvKeyAndValue(sig, k, v)
		}
	}
}

func deriveGoModuleServiceName(mod string) string {
	parts := strings.Split(strings.TrimSpace(mod), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" {
			continue
		}
		// Skip semver major suffix like /v2
		if len(seg) >= 2 && seg[0] == 'v' && seg[1] >= '0' && seg[1] <= '9' {
			continue
		}
		return seg
	}
	return ""
}

func cleanPkgName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 && idx+1 < len(name) {
		name = name[idx+1:]
	}
	return strings.TrimPrefix(name, "@")
}

func isCargoWorkspaceMember(dir string, markers map[string]*projectMarker) bool {
	if dir == "" {
		return false
	}
	for parent := normalizeRelPath(filepath.Dir(dir)); ; parent = normalizeRelPath(filepath.Dir(parent)) {
		if pm := markers[parent]; pm != nil && pm.lang == "rust" && pm.workspace {
			rel := dir
			if parent != "" {
				rel = strings.TrimPrefix(dir, parent+"/")
			}
			if len(pm.cargoMembers) == 0 || cargoMemberMatches(rel, pm.cargoMembers) {
				return true
			}
		}
		if parent == "" {
			break
		}
	}
	return false
}

// isCargoLibRollup reports whether a Rust workspace member crate should roll up
// into its parent/root binary service instead of creating a separate service.
// Pure [lib] crates (no [[bin]], no src/main.rs, no Dockerfile) inside a Cargo
// workspace that builds a root binary stay grouped with that binary so shared
// .proto definitions and internal library modules belong to the same service.
func isCargoLibRollup(dir string, m *projectMarker, markers map[string]*projectMarker, rootRustMain bool) bool {
	if dir == "" || m == nil || m.lang != "rust" {
		return false
	}
	if m.cargoHasBin || m.cargoHasMain || m.docker {
		return false
	}
	if !cargoWorkspaceHasParentBinary(dir, markers, rootRustMain) {
		return false
	}
	return m.cargoHasLib || !m.cargoHasHTTPDep || isCargoLibSubdir(dir)
}

func cargoWorkspaceHasParentBinary(dir string, markers map[string]*projectMarker, rootRustMain bool) bool {
	for parent := normalizeRelPath(filepath.Dir(dir)); ; parent = normalizeRelPath(filepath.Dir(parent)) {
		if pm := markers[parent]; pm != nil && pm.lang == "rust" && pm.workspace {
			rel := dir
			if parent != "" {
				rel = strings.TrimPrefix(dir, parent+"/")
			}
			if len(pm.cargoMembers) == 0 || cargoMemberMatches(rel, pm.cargoMembers) {
				if pm.cargoHasPkg && (pm.cargoHasBin || pm.cargoHasMain || (parent == "" && rootRustMain)) {
					return true
				}
			}
		}
		if parent == "" {
			break
		}
	}
	return false
}

func isCargoLibSubdir(dir string) bool {
	lower := strings.ToLower(dir)
	return strings.HasPrefix(lower, "lib/") || strings.HasPrefix(lower, "libs/") ||
		strings.Contains(lower, "/lib/") || strings.Contains(lower, "/libs/")
}

func isSimpleDirName(dirName string) bool {
	lower := strings.ToLower(dirName)
	return lower == "backend" || lower == "server" || lower == "api" || lower == "app" || lower == "web" || lower == "src"
}

func detectLanguageOutside(root fs.FS, start string, unclaimed map[string]bool) string {
	counts := map[string]int{}
	_ = fs.WalkDir(root, start, func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if unclaimed[normalizeRelPath(rel)] {
				return fs.SkipDir
			}
			if skipDirs[d.Name()] || (strings.HasPrefix(d.Name(), ".") && rel != start) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || isTestFile(strings.ToLower(d.Name())) {
			return nil
		}
		switch strings.ToLower(filepath.Ext(d.Name())) {
		case ".go":
			counts["go"]++
		case ".ts", ".tsx":
			counts["typescript"]++
		case ".js", ".jsx", ".mjs":
			counts["javascript"]++
		case ".py":
			counts["python"]++
		case ".cs":
			counts["csharp"]++
		case ".rs":
			counts["rust"]++
		case ".rb":
			counts["ruby"]++
		case ".php":
			counts["php"]++
		}
		return nil
	})
	bestLang := ""
	bestCount := 0
	for l, c := range counts {
		if c > bestCount || (c == bestCount && l < bestLang) {
			bestLang = l
			bestCount = c
		}
	}
	return bestLang
}

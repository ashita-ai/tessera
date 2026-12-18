package discovery

import (
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A package boundary tells us which files belong together. Launch evidence
// distinguishes nested applications from importable modules and plugins.
type projectMarker struct {
	lang, inferredSvc             string
	hasGoMod, docker, launch      bool
	workspace, template, contract bool
	cargoHasPkg                   bool
	cargoHasBin                   bool
	cargoHasLib                   bool
	cargoHasMain                  bool
	cargoHasHTTPDep               bool
	cargoMembers                  []string
}

// A standalone Go executable may be deployed as an image under a different
// Compose service name. Require its exact module basename and one candidate.
func uniqueModuleImage(svcs map[string]*serviceRecord, module string) *serviceRecord {
	var match *serviceRecord
	for _, rec := range svcs {
		if rec.source != "docker-compose" || rec.kind != domain.NodeService || rec.image == "" {
			continue
		}
		image, _, _ := strings.Cut(path.Base(rec.image), ":")
		image, _, _ = strings.Cut(image, "@")
		if image != module {
			continue
		}
		if !rec.imageOnly || match != nil || svcs[module] != nil && rec != svcs[module] {
			return nil
		}
		match = rec
	}
	return match
}

// Development commands and SDK build utilities can have valid entry points
// of their own without belonging on the deployment graph. A manifest or an
// actual container build still supplies stronger evidence.
func (m *projectMarker) runnable(dir string) bool {
	if m.docker || m.contract {
		return true
	}
	if m.template || !m.launch {
		return false
	}
	for segment := range strings.SplitSeq(strings.ToLower(dir), "/") {
		segment = strings.ReplaceAll(segment, "_", "-")
		if segment == "dev" || segment == "tools" || strings.HasSuffix(segment, "-tests") || strings.HasSuffix(segment, "-sdk") {
			return false
		}
	}
	return true
}

func (m *projectMarker) nodePackage(data []byte) {
	var pkg struct {
		Name                                   string
		Workspaces, Bin, Exports               any
		Scripts, Dependencies, DevDependencies map[string]string
	}
	if json.Unmarshal(data, &pkg) != nil {
		return
	}
	m.template = strings.Contains(pkg.Name, "{{") || strings.Contains(pkg.Name, "${")
	m.workspace = pkg.Workspaces != nil
	if m.inferredSvc == "" {
		m.inferredSvc = cleanPkgName(pkg.Name)
	}
	if pkg.DevDependencies["typescript"] != "" || pkg.Dependencies["typescript"] != "" {
		m.lang = "typescript"
	}
	// A library can ship auxiliary build tools alongside its exports.
	if pkg.Exports == nil {
		switch bin := pkg.Bin.(type) {
		case string:
			m.launch = m.launch || bin != ""
		case map[string]any:
			m.launch = m.launch || len(bin) > 0
		}
	}
	for _, name := range []string{"start", "serve", "dev", "dev-server"} {
		command := strings.TrimSpace(pkg.Scripts[name])
		if command == "" || strings.Contains(command, "--workspaces") {
			continue
		}
		if (!m.workspace && (name == "start" || name == "serve")) || name == "dev-server" || reDevLaunch.MatchString(command) {
			m.launch = true
		}
	}
}

var (
	reDevLaunch     = regexp.MustCompile(`(?:^|\s)(?:node|tsx|ts-node|nodemon|next|nuxt|nest|vite|react-scripts|--serve)(?:\s|$)`)
	rePyServer      = regexp.MustCompile(`(?i)(?:^|[,"'[:space:]])(?:uvicorn|gunicorn|hypercorn|waitress|daphne)\b`)
	rePyEntry       = regexp.MustCompile(`(?m)^(?:if\s+__name__\s*==\s*['"]__main__['"]|[\w.]+\s*=\s*(?:[\w.]+\.)?(?:FastAPI|Flask|Sanic|get_wsgi_application|get_asgi_application)\s*\()`)
	reGoMain        = regexp.MustCompile(`(?m)^func\s+main\s*\(\s*\)`)
	reGoPackageMain = regexp.MustCompile(`(?m)^package\s+main\b`)
	reJSLaunch      = regexp.MustCompile(`(?m)^\s*(?:await\s+)?(?:[\w.]+\.listen|Bun\.serve|Deno\.serve)\s*\(`)
	reDevServer     = regexp.MustCompile(`\b(?:proxy|server)\s*:`)
	reCargoName     = regexp.MustCompile(`(?m)^name\s*=\s*["']([^"']+)["']`)
	reCargoBin      = regexp.MustCompile(`(?m)^\[\[bin\]\]`)
	reCargoWork     = regexp.MustCompile(`(?m)^\[workspace\]`)
	reRubyServer    = regexp.MustCompile(`(?i)\bgem\s+['"](?:rails|sinatra|puma|unicorn|rack|grape|hanami|roda|falcon)['"]`)
	reCSharpLaunch  = regexp.MustCompile(`(?i)(?:Sdk\s*=\s*["']Microsoft\.NET\.Sdk\.(?:Web|Worker)["']|<OutputType>\s*Exe\s*</OutputType>)`)
	reCSharpAspire  = regexp.MustCompile(`(?i)(?:Aspire\.Hosting|IsAspireHost)`)
)

func (m *projectMarker) csharpPackage(data []byte) {
	if m.lang == "" {
		m.lang = "csharp"
	}
	if len(data) == 0 || reCSharpAspire.Match(data) {
		return
	}
	if reCSharpLaunch.Match(data) {
		m.launch = true
	}
}

func (m *projectMarker) cargoPackage(data []byte) {
	if m.lang == "" {
		m.lang = "rust"
	}
	if len(data) == 0 {
		return
	}
	info := parseCargoToml(data)
	if info.hasWorkspace {
		m.workspace = true
		m.cargoMembers = info.workspaceMembers
	}
	if info.hasPackage {
		m.cargoHasPkg = true
	}
	if info.hasBin {
		m.cargoHasBin = true
	}
	if info.hasLib {
		m.cargoHasLib = true
	}
	if info.hasHTTPServerDep {
		m.cargoHasHTTPDep = true
	}
	if info.hasBin || (info.hasPackage && info.hasWebOrGRPCDep) {
		m.launch = true
	}
	if m.inferredSvc == "" && info.pkgName != "" {
		m.inferredSvc = info.pkgName
	}
}

func (m *projectMarker) gemfilePackage(data []byte) {
	if m.lang == "" {
		m.lang = "ruby"
	}
	if reRubyServer.Match(data) {
		m.launch = true
	}
}

func (m *projectMarker) composerPackage(data []byte) {
	if m.lang == "" {
		m.lang = "php"
	}
	var pkg struct {
		Name    string            `json:"name"`
		Type    string            `json:"type"`
		Bin     any               `json:"bin"`
		Require map[string]string `json:"require"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return
	}
	if m.inferredSvc == "" {
		m.inferredSvc = cleanPkgName(pkg.Name)
	}
	if strings.EqualFold(pkg.Type, "project") {
		m.launch = true
	}
	if pkg.Bin != nil {
		m.launch = true
	}
	for dep := range pkg.Require {
		lower := strings.ToLower(dep)
		switch {
		case strings.HasPrefix(lower, "laravel/"),
			strings.HasPrefix(lower, "symfony/framework-bundle"),
			strings.HasPrefix(lower, "slim/slim"),
			strings.HasPrefix(lower, "cakephp/cakephp"),
			strings.HasPrefix(lower, "spiral/roadrunner"),
			strings.HasPrefix(lower, "openswoole/"),
			strings.HasPrefix(lower, "swoole/"):
			m.launch = true
		}
	}
}

func (m *projectMarker) pythonPackage(data []byte, project bool) {
	if m.lang == "" {
		m.lang = "python"
	}
	if project && m.inferredSvc == "" {
		if match := rePyProjName.FindSubmatch(data); len(match) > 1 {
			m.inferredSvc = strings.TrimSpace(string(match[1]))
		}
	}
	// Ignore optional dependencies, build tooling and plugin entry points.
	section := ""
	inDependencies := false
	for line := range strings.SplitSeq(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if project && strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		switch {
		case !project || section == "[tool.poetry.dependencies]":
			m.launch = m.launch || rePyServer.MatchString(line)
		case section == "[project]":
			key, value, ok := strings.Cut(line, "=")
			if ok && strings.TrimSpace(key) == "dependencies" {
				inDependencies = true
				line = value
			}
			if inDependencies {
				m.launch = m.launch || rePyServer.MatchString(line)
				inDependencies = !strings.HasSuffix(line, "]")
			}
		case section == "[project.scripts]" || section == "[tool.poetry.scripts]":
			m.launch = m.launch || strings.Contains(line, ":main")
		case section == "[tool.uv]":
			m.launch = m.launch || strings.ReplaceAll(line, " ", "") == "package=false"
		}
	}
}

// Consider conventional startup files during the existing bounded marker
// walk. They qualify a nearby project manifest but never create a node alone.
func markerEntry(root fs.FS, rel, base string) bool {
	var test *regexp.Regexp
	switch base {
	case "main.go":
		test = reGoMain
	case "main.py", "__main__.py", "app.py", "server.py", "asgi.py", "wsgi.py", "manage.py":
		test = rePyEntry
	case "index.js", "index.ts", "server.ts", "server.js", "app.js", "app.ts":
		test = reJSLaunch
	case "vite.config.ts", "vite.config.js":
		test = reDevServer
	case "next.config.js", "next.config.ts", "next.config.mjs":
		return true
	case "main.rs":
		return true
	case "config.ru":
		return true
	case "index.php":
		return true
	default:
		return false
	}
	data, ok := readCandidate(root, rel, 1<<20)
	return ok && test.Match(data) && (base != "main.go" || reGoPackageMain.Match(data))
}

func sharedComposePackages(svcs map[string]*serviceRecord, markers map[string]*projectMarker, specNames map[string]bool) map[string]string {
	composeOwners := map[string][]string{}
	for _, rec := range svcs {
		if rec.source == "docker-compose" && rec.kind == domain.NodeService && rec.rootPath != "" && rec.hasExplicitR {
			composeOwners[rec.rootPath] = append(composeOwners[rec.rootPath], rec.name)
		}
	}
	// A shared container build does not identify a particular worker as
	// the API provider. Retain the independently named runnable package
	// when its name also identifies an OpenAPI document.
	candidates := map[string]string{}
	for dir, owners := range composeOwners {
		m := markers[dir]
		if len(owners) < 2 || m == nil || !m.launch || m.inferredSvc == "" || svcs[m.inferredSvc] != nil || projectOwner(owners, svcs, path.Base(dir)) != "" {
			continue
		}
		name := strings.ToLower(m.inferredSvc)
		if genericSpecStems[name] || !specNames[name] {
			continue
		}
		if _, duplicate := candidates[m.inferredSvc]; duplicate {
			dir = ""
		}
		candidates[m.inferredSvc] = dir
	}
	return candidates
}

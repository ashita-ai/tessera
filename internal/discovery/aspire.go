package discovery

import (
	"bytes"
	"encoding/xml"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

type aspireResource struct {
	name, project string
	kind          domain.NodeKind
}

type aspireModel struct {
	resources map[string]aspireResource
	deps      []domain.InferredDepInfo
}

// A path and a generated Projects.TypeName must both resolve to a single
// project from the scan. Never open a path taken from C# or an MSBuild Include.
type aspireProjects struct {
	paths map[string][]string
	types map[string][]string
}

func (p aspireProjects) resolve(host, rel string) string {
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel == "" || path.IsAbs(rel) || strings.Contains(rel, ":") {
		return ""
	}
	key := path.Join(path.Dir(host), rel)
	if candidates := p.paths[key]; len(candidates) == 1 {
		return candidates[0]
	}
	return ""
}

var aspireTypeSeparator = regexp.MustCompile(`[^a-zA-Z0-9_]`)

func aspireType(file string) string {
	return aspireTypeSeparator.ReplaceAllString(strings.TrimSuffix(path.Base(file), path.Ext(file)), "_")
}

// Restrict generated project names to the host's explicit project references
// when available. MSBuild expressions and globs are never evaluated.
func (p aspireProjects) hostTypes(root *os.Root, host string, budget *int) map[string][]string {
	local := p.paths[path.Dir(host)]
	if len(local) == 0 {
		return p.types
	}
	if len(local) != 1 {
		return nil
	}
	data, ok := readCandidate(root, local[0], 256<<10)
	*budget -= len(data)
	if !ok || *budget < 0 {
		return nil
	}
	var project struct {
		Refs []struct {
			Path     string `xml:"Include,attr"`
			Enabled  string `xml:"IsAspireProjectResource,attr"`
			Metadata string `xml:"IsAspireProjectResource"`
		} `xml:"ItemGroup>ProjectReference"`
	}
	if xml.Unmarshal(data, &project) != nil {
		return nil
	}
	if len(project.Refs) == 0 {
		return p.types
	}
	types := map[string][]string{}
	for _, ref := range project.Refs {
		if strings.EqualFold(strings.TrimSpace(ref.Enabled), "false") || strings.EqualFold(strings.TrimSpace(ref.Metadata), "false") {
			continue
		}
		if file := p.resolve(host, ref.Path); file != "" {
			key := aspireType(file)
			types[key] = append(types[key], file)
		}
	}
	return types
}

func aspireCandidate(file string) bool {
	for _, part := range strings.Split(strings.ToLower(path.Dir(file)), "/") {
		switch part {
		case "obj", "bin", "tests", "test", "testdata", "fixtures", "examples":
			return false
		}
		if strings.HasSuffix(part, ".tests") || strings.HasSuffix(part, ".unittests") || strings.HasSuffix(part, ".integrationtests") {
			return false
		}
	}
	return true
}

// Inspect only repository files already admitted by the discovery walk.
// No solution loading, restore, launch settings, or project execution.
func discoverAspire(root *os.Root, files []string, services map[string]*serviceRecord, ensure func(string, string, string, domain.NodeKind) *serviceRecord) []domain.InferredDepInfo {
	if len(files) == 0 || len(files) > 20_000 {
		return nil
	}
	projects := aspireProjects{paths: map[string][]string{}, types: map[string][]string{}}
	var hosts []string
	for _, file := range files {
		if !aspireCandidate(file) {
			continue
		}
		if strings.EqualFold(path.Ext(file), ".csproj") {
			for _, key := range []string{file, path.Dir(file)} {
				projects.paths[key] = append(projects.paths[key], file)
			}
			key := aspireType(file)
			projects.types[key] = append(projects.types[key], file)
		} else {
			hosts = append(hosts, file)
		}
	}
	if len(projects.paths) == 0 {
		return nil
	}
	model := aspireModel{resources: map[string]aspireResource{}}
	budget := 8 << 20
	for _, host := range hosts {
		data, ok := readCandidate(root, host, 512<<10)
		budget -= len(data)
		if budget < 0 {
			return nil
		}
		if !ok || !bytes.Contains(data, []byte("DistributedApplication")) {
			continue
		}
		parser := aspireParser{host: host, projects: projects, aliases: map[string]string{}, model: &model}
		if bytes.Contains(data, []byte("Projects")) {
			parser.types = projects.hostTypes(root, host, &budget)
			if budget < 0 {
				return nil
			}
		}
		parser.parse(string(data))
		// Bound the graph too. Thousands of tiny declarations could fit
		// within the source byte budget and overwhelm later analysis.
		if len(model.resources) > 4096 || len(model.deps) > 16384 {
			return nil
		}
	}
	if len(model.resources) == 0 {
		return nil
	}
	return model.apply(services, ensure)
}

func (model *aspireModel) apply(services map[string]*serviceRecord, ensure func(string, string, string, domain.NodeKind) *serviceRecord) []domain.InferredDepInfo {
	// A project manifest can choose a different service name. Keep its
	// ownership and map references to it. Discard conflicting assignments.
	byDir := map[string][]string{}
	for name, rec := range services {
		if rec.rootPath != "" || rec.hasExplicitR {
			byDir[rec.rootPath] = append(byDir[rec.rootPath], name)
		}
	}
	counts := map[string]int{}
	for _, r := range model.resources {
		if r.project != "" {
			counts[normalizeRelPath(path.Dir(r.project))]++
		}
	}
	names := map[string]string{}
	for _, key := range sortedKeys(model.resources) {
		r := model.resources[key]
		if r.name == "" {
			continue
		}
		name, dir := r.name, ""
		if r.project != "" {
			dir = normalizeRelPath(path.Dir(r.project))
			if counts[dir] != 1 || len(byDir[dir]) > 1 {
				continue
			}
			if owners := byDir[dir]; len(owners) == 1 {
				name = owners[0]
			}
		}
		if name != r.name && services[r.name] != nil {
			continue
		}
		if rec := services[name]; rec != nil {
			hasRoot := rec.hasExplicitR || rec.rootPath != ""
			if rec.kind != r.kind || hasRoot && r.kind == domain.NodeService && rec.rootPath != dir {
				continue
			}
		}
		rec := ensure(name, dir, "aspire", r.kind)
		if r.project != "" {
			rec.imageOnly = false
			if rec.language == "" {
				rec.language = "csharp"
			}
		} else if rec.source == "aspire" && r.kind == domain.NodeService {
			rec.imageOnly = true
		}
		names[key] = rec.name
	}
	var deps []domain.InferredDepInfo
	for _, edge := range model.deps {
		edge.Consumer, edge.Producer = names[edge.Consumer], names[edge.Producer]
		if edge.Consumer != "" && edge.Producer != "" && edge.Consumer != edge.Producer {
			deps = append(deps, edge)
		}
	}
	return deps
}

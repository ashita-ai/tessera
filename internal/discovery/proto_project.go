package discovery

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

// ProtoProject indexes the admitted sources from one revision. Callers
// construct separate projects for a baseline and its proposed replacement.
type ProtoProject struct {
	resolver *protoImports
}

func NewProtoProject(root *os.Root, sources map[string]string) *ProtoProject {
	return &ProtoProject{resolver: newProtoImports(root, sources)}
}

// Bundle includes only sources reached by imports from rel.
func (p *ProtoProject) Bundle(rel string) (string, []string, error) {
	content, ok := p.resolver.files[rel]
	if !ok {
		return "", nil, fmt.Errorf("missing protobuf source %q", rel)
	}
	imports, deps, err := p.resolver.resolve(rel, content)
	if err != nil {
		return "", nil, err
	}
	bundle, err := grpcengine.EncodeBundle(rel, content, imports)
	if err != nil {
		return "", nil, err
	}
	return bundle, deps, nil
}

// AffectedServices lists unchanged service roots whose import graph changed.
// A newly added file can make an existing import ambiguous without editing
// any previously reachable file. Compare resolution itself on both sides.
func (p *ProtoProject) AffectedServices(next *ProtoProject, changed map[string]bool) []string {
	var affected []string
	for _, rel := range sortedKeys(p.resolver.files) {
		if changed[rel] {
			continue
		}
		source := p.resolver.files[rel]
		if service, _ := p.resolver.hasService(rel, source); !service {
			continue
		}
		_, before, oldErr := p.resolver.resolve(rel, source)
		_, after, newErr := next.resolver.resolve(rel, source)
		if (oldErr == nil) != (newErr == nil) || !slices.Equal(before, after) ||
			slices.ContainsFunc(before, func(dep string) bool { return changed[dep] }) {
			affected = append(affected, rel)
		}
	}
	return affected
}

// NeedsProtoImports avoids walking other sources for a standalone file or
// a previously encoded bundle.
func NeedsProtoImports(content string) bool {
	return strings.Contains(content, "import") && !strings.HasPrefix(strings.TrimSpace(content), "{")
}

// BundleProtoFile resolves imports for an explicitly selected CLI input.
// Only enumerate sibling project sources if the file needs an import.
func BundleProtoFile(base, filename, content string) (string, error) {
	if !NeedsProtoImports(content) {
		return content, nil
	}
	abs, err := filepath.Abs(filename)
	if err != nil {
		return "", err
	}
	if base == "" {
		base = filepath.Dir(abs)
	}
	base, err = filepath.Abs(base)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside the protobuf project", filename)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return BundleProtoFS(root.FS(), filepath.Base(root.Name()), filepath.ToSlash(rel), content)
}

// BundleProtoFS follows imports only within the supplied project snapshot.
// The entry path is slash-separated and relative to that same snapshot.
func BundleProtoFS(tree fs.FS, project, rel, content string) (string, error) {
	if !NeedsProtoImports(content) {
		return content, nil
	}
	resolver := func(inputs map[string]string) *ProtoProject {
		return &ProtoProject{resolver: indexProtoImports(project, inputs)}
	}
	sources := map[string]string{rel: content}
	// Built-in annotations require no neighboring files.
	if single, _, err := resolver(sources).Bundle(rel); err == nil {
		return single, nil
	}
	total := len(content)
	err := fs.WalkDir(tree, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if path == rel || !d.Type().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".proto") {
			return nil
		}
		data, ok := readCandidate(tree, path, 2<<20)
		if !ok {
			return nil
		}
		total += len(data)
		if total > 32<<20 || len(sources) >= 4096 {
			return fmt.Errorf("too many protobuf sources under %s. Select a smaller project", project)
		}
		sources[path] = string(data)
		return nil
	})
	if err != nil {
		return "", err
	}
	bundle, _, err := resolver(sources).Bundle(rel)
	return bundle, err
}

// Keep missing imports visible as diagnostics, including type-only sources.
func bundleGRPCSpecs(raw []DiscoveredSpec, res *AutoDetectResult, declared map[string]bool, paths []string) []DiscoveredSpec {
	sources := map[string]string{}
	for _, sp := range raw {
		if sp.Protocol == domain.ProtocolGRPC {
			sources[sp.RelPath] = sp.Content
		}
	}
	for _, sp := range res.Specs {
		if sp.Protocol == domain.ProtocolGRPC {
			sources[sp.RelPath] = sp.Content
		}
	}
	if len(sources) == 0 {
		return raw
	}
	p := &ProtoProject{resolver: indexProtoImports(filepath.Base(res.RootDir), sources)}
	bundled := map[string]string{}
	// When the project defines RPCs, type-only files travel with their
	// services. A manifest or explicit path filter can publish them separately.
	serviceProject := false
	for rel, source := range sources {
		if svc, _ := p.resolver.hasService(rel, source); svc {
			serviceProject = true
			break
		}
	}
	imported := map[string]bool{}
	problems := map[string]error{}
	total := 0
	for _, rel := range sortedKeys(sources) {
		if len(paths) > 0 && !matchesAnyPrefix(rel, paths) {
			continue
		}
		text, deps, err := p.Bundle(rel)
		if err != nil {
			problems[rel] = err
			continue
		}
		if len(deps) == 0 {
			continue
		}
		total += len(text)
		if total > 64<<20 {
			problems[rel] = fmt.Errorf("combined protobuf bundles exceed 64 MiB. Narrow the scan to a service")
			continue
		}
		bundled[rel] = text
		for _, dep := range deps {
			imported[dep] = true
		}
	}
	for i, sp := range res.Specs {
		if b, ok := bundled[sp.RelPath]; ok && sp.Protocol == domain.ProtocolGRPC {
			res.Specs[i].Content = b
		}
	}
	out := raw[:0]
	for _, sp := range raw {
		if sp.Protocol == domain.ProtocolGRPC {
			if len(paths) == 0 && !declared[sp.RelPath] && (serviceProject || imported[sp.RelPath]) {
				if svc, known := p.resolver.hasService(sp.RelPath, sp.Content); known && !svc {
					continue
				}
			}
			if b, ok := bundled[sp.RelPath]; ok {
				sp.Content = b
			}
		}
		out = append(out, sp)
	}
	for _, rel := range sortedKeys(problems) {
		res.ImplementationFindings = append(res.ImplementationFindings, domain.ImplementationFinding{
			Code: "INVALID_PROTOBUF", SpecPath: rel, Message: problems[rel].Error(),
		})
	}
	return out
}

package discovery

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"

	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

// protoImports only resolves files admitted by the current scan. Import strings
// are never passed to a filesystem or network resolver.
type protoImports struct {
	project string
	files   map[string]string
	byBase  map[string][]string
	parsed  map[string]protoHeader
}

type protoHeader struct {
	source  string
	service bool
	imports []protoReference
	err     error
}

type protoReference struct {
	name string
	line int
}

func newProtoImports(root *os.Root, sources map[string]string) *protoImports {
	var project string
	if root != nil {
		project = filepath.Base(root.Name())
	}
	return indexProtoImports(project, sources)
}

func indexProtoImports(project string, sources map[string]string) *protoImports {
	p := &protoImports{
		project: project,
		files:   make(map[string]string),
		byBase:  make(map[string][]string),
		parsed:  make(map[string]protoHeader),
	}
	for _, rel := range sortedKeys(sources) {
		if !grpcengine.ValidBundlePath(rel) {
			continue
		}
		p.files[rel] = sources[rel]
		base := path.Base(rel)
		p.byBase[base] = append(p.byBase[base], rel)
	}
	return p
}

// Keep the imports and source positions, not the full syntax tree for every file.
func (p *protoImports) header(rel, source string) protoHeader {
	if h, ok := p.parsed[rel]; ok && h.source == source {
		return h
	}
	h := protoHeader{source: source}
	if len(source) > grpcengine.MaxBundleBytes {
		h.err = fmt.Errorf("protobuf source %q exceeds %d bytes", rel, grpcengine.MaxBundleBytes)
		return h
	}
	tree, err := parser.Parse(rel, strings.NewReader(source), reporter.NewHandler(nil))
	if err != nil {
		h.err = err
		p.parsed[rel] = h
		return h
	}
	for _, decl := range tree.Decls {
		switch n := decl.(type) {
		case *ast.ImportNode:
			h.imports = append(h.imports, protoReference{n.Name.AsString(), tree.NodeInfo(n.Name).Start().Line})
		case *ast.ServiceNode:
			h.service = true
		}
		if len(h.imports) > grpcengine.MaxBundleFiles+64 {
			h.err = fmt.Errorf("excessive protobuf imports in %q", rel)
			break
		}
	}
	p.parsed[rel] = h
	return h
}

// hasService reports unknown on parse errors so malformed contracts stay visible.
func (p *protoImports) hasService(rel, source string) (hasService, known bool) {
	h := p.header(rel, source)
	return h.service, h.err == nil
}

func (p *protoImports) lookup(from, name string) (string, error) {
	if _, ok := p.files[name]; ok {
		return name, nil
	}
	// A bare filename may refer to a sibling, never to an arbitrary
	// same-named file elsewhere in the repository.
	if !strings.Contains(name, "/") {
		sibling := path.Join(path.Dir(from), name)
		if _, ok := p.files[sibling]; ok {
			return sibling, nil
		}
	} else {
		// Allow a repository-name prefix or a unique qualified path
		// beneath a source directory (as with protoc --proto_path).
		var candidate string
		if trimmed, ok := strings.CutPrefix(name, p.project+"/"); ok {
			if _, exists := p.files[trimmed]; exists {
				candidate = trimmed
			}
		}
		for _, rel := range p.byBase[path.Base(name)] {
			if !strings.HasSuffix(rel, "/"+name) {
				continue
			}
			if candidate != "" {
				return "", fmt.Errorf("ambiguous import matches both %q and %q; use a repository-relative path", candidate, rel)
			}
			candidate = rel
		}
		if candidate != "" {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("missing protobuf import; include %q in the scanned repository or correct the import path", name)
}

// resolve returns literal import names for the compiler and repository-relative
// dependency paths for discovery. On failure, neither set is safe to use.
func (p *protoImports) resolve(rel, source string) (map[string]string, []string, error) {
	if !grpcengine.ValidBundlePath(rel) {
		return nil, nil, fmt.Errorf("invalid protobuf path %.128q", rel)
	}
	seen := make(map[string]string)  // physical path -> import name
	names := make(map[string]string) // import name -> physical path
	active := make(map[string]bool)
	remaining := grpcengine.MaxBundleBytes
	var visit func(string, string, string) error
	visit = func(file, name, src string) error {
		if active[file] {
			return fmt.Errorf("protobuf import cycle back to %q", file)
		}
		if prior, ok := seen[file]; ok {
			if prior != name {
				return fmt.Errorf("%q imported as both %q and %q; use a single import path", file, prior, name)
			}
			return nil
		}
		if prior, ok := names[name]; ok {
			return fmt.Errorf("ambiguous import resolves to both %q and %q; use repository-relative paths", prior, file)
		}
		if len(seen) >= grpcengine.MaxBundleFiles {
			return fmt.Errorf("protobuf bundle exceeds %d files", grpcengine.MaxBundleFiles)
		}
		remaining -= len(name) + len(src)
		if remaining < 0 {
			return fmt.Errorf("protobuf bundle exceeds %d bytes", grpcengine.MaxBundleBytes)
		}
		h := p.header(file, src)
		if h.err != nil {
			return h.err
		}
		active[file] = true
		seen[file], names[name] = name, file
		for _, ref := range h.imports {
			if !grpcengine.ValidBundlePath(ref.name) {
				return fmt.Errorf("%s:%d: invalid protobuf import path %.128q", file, ref.line, ref.name)
			}
			if grpcengine.IsBuiltinImport(ref.name) {
				continue
			}
			target, err := p.lookup(file, ref.name)
			if err == nil {
				err = visit(target, ref.name, p.files[target])
			}
			if err != nil {
				return fmt.Errorf("%s:%d: import %q: %w", file, ref.line, ref.name, err)
			}
		}
		delete(active, file)
		return nil
	}
	if err := visit(rel, rel, source); err != nil {
		return nil, nil, err
	}
	delete(seen, rel)
	if len(seen) == 0 {
		return nil, nil, nil
	}
	files := make(map[string]string, len(seen))
	for file, name := range seen {
		files[name] = p.files[file]
	}
	return files, sortedKeys(seen), nil
}

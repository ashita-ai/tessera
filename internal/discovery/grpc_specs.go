package discovery

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bufbuild/protocompile/ast"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

var grpcWordSeparators = strings.NewReplacer("-", "", "_", "")

// A shared protobuf file can contain services deployed by different owners.
// Only infer ownership for an unambiguous name, allowing ordinary differences
// in casing, word separators and a conventional Service suffix.
func grpcOwner(service string, svcs map[string]*serviceRecord) (*serviceRecord, bool) {
	normalize := func(name string) string {
		return grpcWordSeparators.Replace(strings.ToLower(name))
	}
	target := normalize(service)
	var found *serviceRecord
	for name, rec := range svcs {
		if rec.kind != domain.NodeService || rec.source == grpcContractOnly {
			continue
		}
		key := normalize(name)
		if key != target && key != strings.TrimSuffix(target, "service") {
			continue
		}
		if found != nil {
			return nil, true
		}
		found = rec
	}
	return found, false
}

const grpcContractOnly = "protobuf:contract-only"

type grpcPart struct {
	spec      DiscoveredSpec
	name, pkg string
	key       [32]byte
	owner     *serviceRecord
}

func grpcContractNode(pkg string) string {
	if pkg == "" {
		return "protobuf-contracts"
	}
	return pkg + "-contracts"
}

func assignGRPCSpecs(root fs.FS, raw []DiscoveredSpec, svcs map[string]*serviceRecord, res *AutoDetectResult, declared map[string]bool, paths []string) []DiscoveredSpec {
	var other, probes []DiscoveredSpec
	var parts []grpcPart
	applications := 0
	for _, svc := range svcs {
		if svc.kind == domain.NodeService {
			applications++
		}
	}
	for _, sp := range raw {
		if sp.Protocol != domain.ProtocolGRPC || declared[sp.RelPath] || len(paths) > 0 && !matchesAnyPrefix(sp.RelPath, paths) {
			other = append(other, sp)
			continue
		}
		projected := splitGRPC(sp)
		// A shared declaration with multiple possible applications has no
		// safe file-level default owner.
		matched := len(projected) > 1 && applications > 1
		for i := range projected {
			owner, ambiguous := grpcOwner(projected[i].name, svcs)
			projected[i].owner = owner
			// Ambiguous names must bypass the generic filename fallback too.
			matched = matched || owner != nil || ambiguous
		}
		if !matched {
			// A standard health probe is shared infrastructure. It cannot
			// identify a producer. Explicit manifest/allowlist requests win.
			if len(paths) == 0 && len(projected) == 1 && projected[0].pkg == "grpc.health.v1" && projected[0].name == "Health" {
				probes = append(probes, sp)
				continue
			}
			// Keep malformed, import-dependent and standalone files intact.
			// Normal validation and explicit errors still apply to these.
			other = append(other, sp)
			continue
		}
		parts = append(parts, projected...)
	}
	if len(parts) == 0 {
		return append(other, probes...)
	}

	alignGRPCRoots(root, res, svcs)
	// Prefer the shallow shared source to copies embedded in individual
	// builds. Only collapse structurally identical RPCs and reachable types.
	slices.SortFunc(parts, func(a, b grpcPart) int {
		return cmp.Or(
			cmp.Compare(strings.Count(a.spec.RelPath, "/"), strings.Count(b.spec.RelPath, "/")),
			cmp.Compare(a.spec.RelPath, b.spec.RelPath), cmp.Compare(a.name, b.name),
		)
	})
	seen := map[[32]byte]bool{}
	for _, part := range parts {
		if seen[part.key] {
			continue
		}
		seen[part.key] = true
		rec := part.owner
		if rec == nil {
			// No service-level caller inference for unmatched declarations.
			// Retain their contracts separately from deployed applications.
			name := grpcContractNode(part.pkg)
			for svcs[name] != nil && svcs[name].source != grpcContractOnly {
				name += "-contracts"
			}
			rec = svcs[name]
			if rec == nil {
				rec = &serviceRecord{
					name: name, source: grpcContractOnly, kind: domain.NodeService,
					imageOnly: true, ifaces: map[string]bool{}, deps: map[string]bool{},
				}
				svcs[name] = rec
			}
		}
		iface := deriveInterfaceName(rec.name, part.spec.Name, domain.ProtocolGRPC, map[string]map[string]bool{rec.name: rec.ifaces})
		res.Specs = append(res.Specs, AutoDetectSpec{
			ServiceName: rec.name, InterfaceName: iface,
			RelPath: part.spec.RelPath, AbsPath: part.spec.Path,
			Protocol: domain.ProtocolGRPC, Content: part.spec.Content,
		})
	}
	return other
}

// Compose build contexts and Kubernetes manifest directories often describe
// several services. Prefer a unique matching source directory, while keeping
// explicit manifests, distinct deployment roots and symlink boundaries intact.
func alignGRPCRoots(root fs.FS, res *AutoDetectResult, svcs map[string]*serviceRecord) {
	roots := map[string]int{}
	for _, svc := range svcs {
		roots[svc.rootPath]++
	}
	choices := map[string][]string{}
	top, _ := fs.ReadDir(root, ".")
	for _, parent := range []string{".", "src", "services", "apps"} {
		entries := top
		if parent != "." {
			// Only descend through real directory entries. fs.Lstat can
			// follow symlinks when the source lacks fs.ReadLinkFS.
			if !slices.ContainsFunc(top, func(d fs.DirEntry) bool { return d.Name() == parent && d.IsDir() }) {
				continue
			}
			entries, _ = fs.ReadDir(root, parent)
		}
		for _, entry := range entries {
			if !entry.IsDir() || skipDirs[entry.Name()] || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			name := entry.Name()
			if svcs[name] == nil {
				name = strings.TrimPrefix(name, filepath.Base(res.RootDir)+"-")
			}
			rec := svcs[name]
			if rec == nil || rec.kind != domain.NodeService || rec.source != "kubernetes" && rec.source != "docker-compose" {
				continue
			}
			if _, declared := res.ServiceMeta[name]; declared {
				continue
			}
			if rec.rootPath != "" && roots[rec.rootPath] == 1 {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(parent, entry.Name()))
			if roots[rel] == 0 {
				choices[name] = append(choices[name], rel)
			}
		}
	}
	for name, dirs := range choices {
		if len(dirs) == 1 {
			lang := detectLanguageOutside(root, dirs[0], nil)
			if lang == "" {
				for _, marker := range []string{"build.gradle", "build.gradle.kts", "pom.xml"} {
					if _, err := fs.Stat(root, dirs[0]+"/"+marker); err == nil {
						lang = "java"
						break
					}
				}
			}
			if lang != "" {
				svcs[name].rootPath = dirs[0]
				svcs[name].imageOnly = false
				// The root package language is unreliable in a monorepo.
				// Let the normal walk infer it from files actually owned by this
				// service. Java is only inspected for generated-stub calls.
				svcs[name].language = ""
				if lang == "java" {
					svcs[name].language = lang
				}
			}
		}
	}
}

// Use the same offline resolver policy as the engine. The linked descriptors
// tell us which declarations to retain, and the AST preserves their original
// wire tags, options, streaming modes and nested definitions.
func splitGRPC(sp DiscoveredSpec) []grpcPart {
	fd, err := grpcengine.CompileBundle(sp.Content)
	if err != nil || fd.AST() == nil || fd.Services().Len() == 0 {
		return nil
	}
	root, _, imports, err := grpcengine.DecodeBundle(sp.Content)
	if err != nil {
		return nil
	}
	// Copied service declarations may use identically named imported types
	// with different wire fields. Include dependency content in deduplication.
	var importKey [32]byte
	if len(imports) > 0 {
		encoded, err := json.Marshal(imports)
		if err != nil {
			return nil
		}
		importKey = sha256.Sum256(encoded)
	}
	// Bound the work of copying and validating each service's projection.
	count := fd.Services().Len()
	if count > 128 || count*len(sp.Content) > 32<<20 || fd.Extensions().Len() > 0 {
		return nil
	}
	var parts []grpcPart
	for i := 0; i < count; i++ {
		svc := fd.Services().Get(i)
		part := grpcPart{spec: sp, name: string(svc.Name()), pkg: string(fd.Package())}
		keep := grpcReachable(svc)
		if count > 1 {
			part.spec.Name = part.name
			part.spec.Content, err = grpcengine.EncodeBundle(root, grpcSource(fd.AST(), part.name, keep), imports)
			if err != nil {
				return nil
			}
			if _, err := grpcengine.New().Parse(part.spec.Content); err != nil {
				return nil
			}
		}
		// Code generation options vary between language-specific copies.
		// Compare the linked service and its types, preserving field options.
		original := fd.FileDescriptorProto()
		projection := &descriptorpb.FileDescriptorProto{
			Package: original.Package, Syntax: original.Syntax, Edition: original.Edition,
			Service: []*descriptorpb.ServiceDescriptorProto{original.Service[i]},
		}
		if original.Options != nil {
			opts := proto.CloneOf(original.Options)
			opts.GoPackage = nil
			if proto.Size(opts) > 0 {
				projection.Options = opts
			}
		}
		for _, message := range original.MessageType {
			if count == 1 || keep[message.GetName()] {
				projection.MessageType = append(projection.MessageType, message)
			}
		}
		for _, enum := range original.EnumType {
			if count == 1 || keep[enum.GetName()] {
				projection.EnumType = append(projection.EnumType, enum)
			}
		}
		data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(projection)
		if err != nil {
			return nil
		}
		part.key = sha256.Sum256(append(data, importKey[:]...))
		parts = append(parts, part)
	}
	return parts
}

func grpcReachable(svc protoreflect.ServiceDescriptor) map[string]bool {
	keep := map[string]bool{}
	var pending []protoreflect.Descriptor
	for i := 0; i < svc.Methods().Len(); i++ {
		m := svc.Methods().Get(i)
		pending = append(pending, m.Input(), m.Output())
	}
	for len(pending) > 0 {
		d := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if d == nil || d.ParentFile() != svc.ParentFile() {
			continue
		}
		for d.Parent() != svc.ParentFile() {
			d = d.Parent()
		}
		name := string(d.Name())
		if keep[name] {
			continue
		}
		keep[name] = true
		msg, ok := d.(protoreflect.MessageDescriptor)
		if !ok {
			continue
		}
		// Entire containing messages must remain valid, including nested
		// declarations and synthetic map entries.
		queue := []protoreflect.MessageDescriptor{msg}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			for i := 0; i < current.Messages().Len(); i++ {
				queue = append(queue, current.Messages().Get(i))
			}
			for i := 0; i < current.Fields().Len(); i++ {
				field := current.Fields().Get(i)
				pending = append(pending, field.Message(), field.Enum())
			}
		}
	}
	return keep
}

func grpcSource(file *ast.FileNode, service string, keep map[string]bool) string {
	var out strings.Builder
	write := func(node ast.Node) { out.WriteString(file.NodeInfo(node).RawText()); out.WriteByte('\n') }
	if file.Syntax != nil {
		write(file.Syntax)
	}
	if file.Edition != nil {
		write(file.Edition)
	}
	for _, decl := range file.Decls {
		switch node := decl.(type) {
		case *ast.ServiceNode:
			if node.Name.Val != service {
				continue
			}
		case *ast.MessageNode:
			if !keep[node.Name.Val] {
				continue
			}
		case *ast.EnumNode:
			if !keep[node.Name.Val] {
				continue
			}
		}
		write(decl)
	}
	return out.String()
}

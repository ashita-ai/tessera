package grpcengine

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// OperationSite spans a literal rpc declaration, including its options block.
// Both endpoints are one-based, inclusive lines in the original .proto file.
type OperationSite struct {
	Start, End int
}

// TypeSite spans a literal message or enum declaration in a .proto file,
// linked transitively to every RPC operation that references it.
type TypeSite struct {
	Name       string
	Start, End int
	Operations []string
}

// OperationSites indexes raw source before bundling or service projection
// changes its line numbers. Parsing alone never resolves imports. Validation
// and ownership of each operation remain the caller's responsibility.
func OperationSites(raw string) map[string]OperationSite {
	ops, _ := extractProtoSites(raw, false)
	return ops
}

// OperationSitesWithTypes indexes both RPC declarations and message/enum
// declarations in raw .proto source, linking each message or enum transitively
// to every RPC operation that uses it via request, response, field, map, or
// oneof references.
func OperationSitesWithTypes(raw string) (map[string]OperationSite, []TypeSite) {
	return extractProtoSites(raw, true)
}

func extractProtoSites(raw string, includeTypes bool) (map[string]OperationSite, []TypeSite) {
	if len(raw) > MaxBundleBytes || !utf8.ValidString(raw) || strings.IndexByte(raw, 0) >= 0 {
		return nil, nil
	}
	file, err := parser.Parse("source.proto", strings.NewReader(raw), reporter.NewHandler(nil))
	if err != nil {
		return nil, nil
	}
	// The package applies to the whole file, even if declared after a service.
	var pkgName, prefix string
	for _, decl := range file.Decls {
		if pkg, ok := decl.(*ast.PackageNode); ok {
			if prefix != "" {
				return nil, nil
			}
			pkgName = string(pkg.Name.AsIdentifier())
			prefix = pkgName + "."
		}
	}
	sites := map[string]OperationSite{}
	var rpcRefs map[string][2]string
	if includeTypes {
		rpcRefs = map[string][2]string{}
	}
	// A long package or service name may be shared by thousands of RPCs.
	keyBudget := MaxBundleBytes
	// protocompile computes each column by walking from the start of its
	// line. Bound repeated scans of one very long line of declarations.
	columnBudget := 16 * MaxBundleBytes
	for _, decl := range file.Decls {
		svc, ok := decl.(*ast.ServiceNode)
		if !ok {
			continue
		}
		for _, child := range svc.Decls {
			rpc, ok := child.(*ast.RPCNode)
			if !ok {
				continue
			}
			keyBudget -= len(prefix) + len(svc.Name.Val) + 1 + len(rpc.Name.Val)
			if keyBudget < 0 {
				return nil, nil
			}
			key := prefix + svc.Name.Val + "/" + rpc.Name.Val
			if _, seen := sites[key]; seen {
				// Leave a marker so a third declaration cannot restore this key.
				sites[key] = OperationSite{}
				if rpcRefs != nil {
					delete(rpcRefs, key)
				}
				continue
			}
			info := file.NodeInfo(rpc)
			start, end := info.Start(), info.End()
			columnBudget -= start.Col + end.Col
			if columnBudget < 0 {
				return nil, nil
			}
			sites[key] = OperationSite{Start: start.Line, End: end.Line}
			if rpcRefs != nil {
				var inType, outType string
				if rpc.Input != nil && rpc.Input.MessageType != nil {
					inType = string(rpc.Input.MessageType.AsIdentifier())
				}
				if rpc.Output != nil && rpc.Output.MessageType != nil {
					outType = string(rpc.Output.MessageType.AsIdentifier())
				}
				rpcRefs[key] = [2]string{inType, outType}
			}
		}
	}
	maps.DeleteFunc(sites, func(_ string, site OperationSite) bool { return site.Start == 0 })
	if !includeTypes {
		return sites, nil
	}
	types := extractProtoTypeSites(file, pkgName, prefix, rpcRefs, &keyBudget, &columnBudget)
	return sites, types
}

type protoRawRef struct {
	scope []string
	ref   string
}

type protoTypeEntry struct {
	site OperationSite
	refs []protoRawRef
}

var protoScalarTypes = map[string]bool{
	"double": true, "float": true,
	"int32": true, "int64": true,
	"uint32": true, "uint64": true,
	"sint32": true, "sint64": true,
	"fixed32": true, "fixed64": true,
	"sfixed32": true, "sfixed64": true,
	"bool": true, "string": true, "bytes": true,
}

func joinProtoScope(scope []string, name string) string {
	if len(scope) == 0 {
		return name
	}
	return strings.Join(scope, ".") + "." + name
}

func extractProtoTypeSites(file *ast.FileNode, pkgName, prefix string, rpcRefs map[string][2]string, keyBudget, columnBudget *int) []TypeSite {
	entries := map[string]*protoTypeEntry{}
	dup := map[string]bool{}
	budgetExceeded := false

	recordNode := func(localName string, node ast.Node) *protoTypeEntry {
		*keyBudget -= len(prefix) + len(localName)
		if *keyBudget < 0 {
			budgetExceeded = true
			return nil
		}
		if _, seen := entries[localName]; seen || dup[localName] {
			dup[localName] = true
			delete(entries, localName)
			return nil
		}
		info := file.NodeInfo(node)
		start, end := info.Start(), info.End()
		*columnBudget -= start.Col + end.Col
		if *columnBudget < 0 {
			budgetExceeded = true
			return nil
		}
		e := &protoTypeEntry{site: OperationSite{Start: start.Line, End: end.Line}}
		entries[localName] = e
		return e
	}

	var walkMessageBody func(owner *protoTypeEntry, scope []string, decls []ast.MessageElement)
	var walkMessage func(scope []string, msg *ast.MessageNode)

	walkMessageBody = func(owner *protoTypeEntry, scope []string, decls []ast.MessageElement) {
		for _, child := range decls {
			if budgetExceeded {
				return
			}
			switch d := child.(type) {
			case *ast.MessageNode:
				walkMessage(scope, d)
			case *ast.EnumNode:
				recordNode(joinProtoScope(scope, d.Name.Val), d)
			case *ast.FieldNode:
				if owner != nil && d.FldType != nil {
					owner.refs = append(owner.refs, protoRawRef{scope: scope, ref: string(d.FldType.AsIdentifier())})
				}
			case *ast.MapFieldNode:
				if owner != nil && d.MapType != nil && d.MapType.ValueType != nil {
					owner.refs = append(owner.refs, protoRawRef{scope: scope, ref: string(d.MapType.ValueType.AsIdentifier())})
				}
			case *ast.OneofNode:
				for _, elem := range d.Decls {
					switch oe := elem.(type) {
					case *ast.FieldNode:
						if owner != nil && oe.FldType != nil {
							owner.refs = append(owner.refs, protoRawRef{scope: scope, ref: string(oe.FldType.AsIdentifier())})
						}
					case *ast.GroupNode:
						groupScope := append(slices.Clone(scope), oe.Name.Val)
						walkMessageBody(owner, groupScope, oe.Decls)
					}
				}
			case *ast.GroupNode:
				groupScope := append(slices.Clone(scope), d.Name.Val)
				walkMessageBody(owner, groupScope, d.Decls)
			}
		}
	}

	walkMessage = func(scope []string, msg *ast.MessageNode) {
		localName := joinProtoScope(scope, msg.Name.Val)
		entry := recordNode(localName, msg)
		if budgetExceeded {
			return
		}
		childScope := append(slices.Clone(scope), msg.Name.Val)
		walkMessageBody(entry, childScope, msg.Decls)
	}

	for _, decl := range file.Decls {
		if budgetExceeded {
			return nil
		}
		switch d := decl.(type) {
		case *ast.MessageNode:
			walkMessage(nil, d)
		case *ast.EnumNode:
			recordNode(d.Name.Val, d)
		}
	}
	if budgetExceeded || len(entries) == 0 {
		return nil
	}

	// Build package suffix list once for relative package-qualified refs.
	var pkgPrefixes []string
	if pkgName != "" {
		parts := strings.Split(pkgName, ".")
		for i := len(parts); i >= 1; i-- {
			pkgPrefixes = append(pkgPrefixes, strings.Join(parts[:i], "."))
		}
	}

	resolveRef := func(scope []string, ref string) string {
		if ref == "" || protoScalarTypes[ref] {
			return ""
		}
		if strings.HasPrefix(ref, ".") {
			full := ref[1:]
			if prefix == "" {
				if entries[full] != nil {
					return full
				}
				return ""
			}
			if trimmed, ok := strings.CutPrefix(full, prefix); ok && entries[trimmed] != nil {
				return trimmed
			}
			return ""
		}
		// Protobuf resolves relative identifiers from innermost enclosing scope outward.
		for k := len(scope); k >= 0; k-- {
			cand := joinProtoScope(scope[:k], ref)
			if entries[cand] != nil {
				return cand
			}
		}
		// Match package-qualified relative references (e.g., "v1.Money" or "shop.v1.Money").
		if prefix != "" {
			if trimmed, ok := strings.CutPrefix(ref, prefix); ok && entries[trimmed] != nil {
				return trimmed
			}
			for _, pp := range pkgPrefixes {
				full := pp + "." + ref
				if trimmed, ok := strings.CutPrefix(full, prefix); ok && entries[trimmed] != nil {
					return trimmed
				}
			}
		}
		return ""
	}

	deps := make(map[string][]string, len(entries))
	for name, entry := range entries {
		var resolved []string
		for _, r := range entry.refs {
			if target := resolveRef(r.scope, r.ref); target != "" && !slices.Contains(resolved, target) {
				resolved = append(resolved, target)
			}
		}
		if len(resolved) > 0 {
			deps[name] = resolved
		}
	}

	typeOps := make(map[string][]string, len(entries))
	usageBudget := MaxBundleBytes
	for _, opKey := range slices.Sorted(maps.Keys(rpcRefs)) {
		pair := rpcRefs[opKey]
		visited := map[string]bool{}
		var queue []string
		for _, rawRef := range pair {
			if target := resolveRef(nil, rawRef); target != "" && !visited[target] {
				visited[target] = true
				queue = append(queue, target)
			}
		}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			usageBudget -= len(opKey)
			if usageBudget < 0 {
				return nil
			}
			typeOps[cur] = append(typeOps[cur], opKey)
			for _, next := range deps[cur] {
				if !visited[next] {
					visited[next] = true
					queue = append(queue, next)
				}
			}
		}
	}

	out := make([]TypeSite, 0, len(entries))
	for localName, entry := range entries {
		ops := typeOps[localName]
		slices.Sort(ops)
		out = append(out, TypeSite{
			Name:       prefix + localName,
			Start:      entry.site.Start,
			End:        entry.site.End,
			Operations: ops,
		})
	}
	slices.SortFunc(out, func(a, b TypeSite) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End), strings.Compare(a.Name, b.Name))
	})
	return out
}

// A projection is usable only if every baseline use of the type agrees on
// both direction and path. The zero value represents ambiguous usage.
type rpcLocation struct {
	direction string
	path      string
}

func (loc rpcLocation) child(name string) rpcLocation {
	if loc.direction == "" {
		return rpcLocation{}
	}
	if loc.path != "" {
		loc.path += "."
	}
	loc.path += name
	return loc
}

// A message enters the work queue at most twice, first on discovery, then
// if a second path makes its location ambiguous. Propagate that uncertainty
// through all descendants, including cycles and shared enum declarations.
func rpcLocations(root protoreflect.FileDescriptor, direction string) map[protoreflect.FullName]rpcLocation {
	locations := map[protoreflect.FullName]rpcLocation{}
	var queue []protoreflect.MessageDescriptor
	record := func(d protoreflect.Descriptor, loc rpcLocation) {
		if d == nil || IsBuiltinImport(d.ParentFile().Path()) {
			return
		}
		key := d.FullName()
		if prev, ok := locations[key]; ok {
			if prev == loc || prev.direction == "" {
				return
			}
			loc = rpcLocation{}
		}
		locations[key] = loc
		if msg, ok := d.(protoreflect.MessageDescriptor); ok {
			queue = append(queue, msg)
		}
	}
	for i := 0; i < root.Services().Len(); i++ {
		methods := root.Services().Get(i).Methods()
		for j := 0; j < methods.Len(); j++ {
			m := methods.Get(j)
			if direction != "response" {
				record(m.Input(), rpcLocation{direction: "request"})
			}
			if direction != "request" {
				record(m.Output(), rpcLocation{direction: "response"})
			}
		}
	}
	budget := MaxBundleBytes
	for len(queue) > 0 {
		msg := queue[0]
		queue = queue[1:]
		prefix := locations[msg.FullName()]
		for i := 0; i < msg.Fields().Len(); i++ {
			f := msg.Fields().Get(i)
			if f.Message() == nil && f.Enum() == nil {
				continue
			}
			loc := prefix.child(string(f.Name()))
			budget -= len(loc.path)
			if budget < 0 {
				return nil
			}
			if f.IsMap() {
				// A projection can name a concrete map key or an arbitrary value.
				// Neither is safely represented by a single dotted path.
				loc = rpcLocation{}
				f = f.MapValue()
			}
			record(f.Message(), loc)
			record(f.Enum(), loc)
		}
	}
	return locations
}

// A new server can send wider responses to old clients. In a forward
// rollout, new clients can send wider requests to old servers. Index just
// the sending side so shared messages don't implicate unrelated methods.
type wideningSenders struct {
	usage     engine.TypeUsage
	locations map[protoreflect.FullName]rpcLocation
}

func indexWideningSenders(fd protoreflect.FileDescriptor, messages map[string]protoreflect.MessageDescriptor, mode domain.CompatibilityMode) *wideningSenders {
	side := "response"
	if mode == domain.CompatForward {
		side = "request"
	}
	return &wideningSenders{rpcTypeUsage(fd, messages, side), rpcLocations(fd, side)}
}

func (s *wideningSenders) scope(name protoreflect.FullName, ch *domain.DiffChange) rpcLocation {
	if s.usage == nil {
		return rpcLocation{} // An incomplete index cannot narrow the review.
	}
	affected := s.usage[string(name)]
	if len(affected) == 0 {
		ch.Severity = domain.SeverityInfo
		return rpcLocation{}
	}
	ch.AffectedOperations = affected
	return s.locations[name]
}

func (loc rpcLocation) scopeEnum(old protoreflect.EnumDescriptor, changes []domain.DiffChange) {
	if loc.direction == "" || loc.direction == "response" && old.IsClosed() {
		return
	}
	for i := range changes {
		changes[i].Direction = loc.direction
		changes[i].FieldPath = loc.path
	}
}

func (loc rpcLocation) scopeField(old, next protoreflect.MessageDescriptor, ch *domain.DiffChange) {
	if loc.direction == "" {
		return
	}
	if loc.direction == "response" {
		name := protoreflect.Name(ch.FieldPath)
		of, nf := old.Fields().ByName(name), next.Fields().ByName(name)
		// A reader of another field still has to decode the whole response.
		// Keep wire-wide impact for required fields, tag reuse, oneofs and
		// incompatible encodings which can invalidate the whole message.
		if of == nil || of.Cardinality() == protoreflect.Required || oneofName(of) != "" {
			return
		}
		switch ch.Code {
		case "GRPC_FIELD_REMOVED", "GRPC_FIELD_INTEGER_WIDENED":
		case "GRPC_FIELD_NUMBER_CHANGED":
			if next.Fields().ByNumber(of.Number()) != nil || old.Fields().ByNumber(nf.Number()) != nil {
				return
			}
		default:
			return
		}
	}
	ch.Direction = loc.direction
	ch.FieldPath = loc.child(ch.FieldPath).path
}

package grpcengine

import (
	"maps"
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

// OperationSites indexes raw source before bundling or service projection
// changes its line numbers. Parsing alone never resolves imports. Validation
// and ownership of each operation remain the caller's responsibility.
func OperationSites(raw string) map[string]OperationSite {
	if len(raw) > MaxBundleBytes || !utf8.ValidString(raw) || strings.IndexByte(raw, 0) >= 0 {
		return nil
	}
	file, err := parser.Parse("source.proto", strings.NewReader(raw), reporter.NewHandler(nil))
	if err != nil {
		return nil
	}
	// The package applies to the whole file, even if declared after a service.
	var prefix string
	for _, decl := range file.Decls {
		if pkg, ok := decl.(*ast.PackageNode); ok {
			if prefix != "" {
				return nil
			}
			prefix = string(pkg.Name.AsIdentifier()) + "."
		}
	}
	sites := map[string]OperationSite{}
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
				return nil
			}
			key := prefix + svc.Name.Val + "/" + rpc.Name.Val
			if _, seen := sites[key]; seen {
				// Leave a marker so a third declaration cannot restore this key.
				sites[key] = OperationSite{}
				continue
			}
			info := file.NodeInfo(rpc)
			start, end := info.Start(), info.End()
			columnBudget -= start.Col + end.Col
			if columnBudget < 0 {
				return nil
			}
			sites[key] = OperationSite{Start: start.Line, End: end.Line}
		}
	}
	maps.DeleteFunc(sites, func(_ string, site OperationSite) bool { return site.Start == 0 })
	return sites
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

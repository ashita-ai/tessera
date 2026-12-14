package grpcengine

import (
	"fmt"
	"sort"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Engine implements native Protobuf / gRPC parsing and wire+source compatibility diffing
// backed by bufbuild/protocompile (real protobuf descriptor compiler, zero regex).
type Engine struct{}

// New returns a gRPC/Protobuf ContractEngine.
func New() *Engine { return &Engine{} }

func (e *Engine) Protocol() domain.Protocol { return domain.ProtocolGRPC }

func (e *Engine) Parse(rawSpec string) (*engine.ParsedSpec, error) {
	fd, canonical, err := compileProto(rawSpec, false)
	if err != nil {
		return nil, err
	}
	ops := make([]domain.Operation, 0)
	// A small descriptor graph can represent an exponential number of paths.
	remaining := fieldBudget{paths: 100_000, bytes: 16 << 20}
	svcs := fd.Services()
	for i := 0; i < svcs.Len(); i++ {
		svc := svcs.Get(i)
		methods := svc.Methods()
		for j := 0; j < methods.Len(); j++ {
			m := methods.Get(j)
			key := methodKey(m)
			request, err := collectMessageFields(m.Input(), &remaining)
			if err != nil {
				return nil, fmt.Errorf("%s request: %w", key, err)
			}
			response, err := collectMessageFields(m.Output(), &remaining)
			if err != nil {
				return nil, fmt.Errorf("%s response: %w", key, err)
			}
			ops = append(ops, domain.Operation{
				Key:            key,
				Method:         rpcModeLabel(m),
				Path:           key,
				RequestFields:  request,
				ResponseFields: response,
			})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Key < ops[j].Key })
	return &engine.ParsedSpec{
		Protocol:   domain.ProtocolGRPC,
		Title:      string(fd.Package()),
		SpecHash:   engine.HashSpec(canonical),
		Operations: ops,
	}, nil
}

func (e *Engine) Diff(oldSpec, newSpec string, mode domain.CompatibilityMode) (*domain.DiffResult, error) {
	oldFD, _, err := compileProto(oldSpec, false)
	if err != nil {
		return nil, fmt.Errorf("compile old proto: %w", err)
	}
	newFD, _, err := compileProto(newSpec, false)
	if err != nil {
		return nil, fmt.Errorf("compile new proto: %w", err)
	}

	var changes []domain.DiffChange

	// Package change breaks every gRPC route path (/pkg.Service/Method)
	if oldFD.Package() != newFD.Package() {
		changes = append(changes, domain.DiffChange{
			Code:      "GRPC_PACKAGE_CHANGED",
			Path:      "package",
			Direction: "wire",
			Severity:  domain.SeverityBreaking,
			OldValue:  string(oldFD.Package()),
			NewValue:  string(newFD.Package()),
			Message:   fmt.Sprintf("Protobuf package changed from %q to %q", oldFD.Package(), newFD.Package()),
		})
	}

	// Services & RPC methods
	oldSvcs := mapServices(oldFD)
	newSvcs := mapServices(newFD)
	for _, svcName := range sortedKeys(oldSvcs) {
		oldSvc := oldSvcs[svcName]
		newSvc, ok := newSvcs[svcName]
		if !ok {
			changes = append(changes, domain.DiffChange{
				Code:               "GRPC_SERVICE_REMOVED",
				AffectedOperations: serviceOperations(oldSvc),
				Path:               svcName,
				Direction:          "operation",
				Severity:           engine.DirectionalSeverity(mode, true),
				Message:            fmt.Sprintf("gRPC service %s was removed", svcName),
			})
			continue
		}
		diffServiceMethods(oldSvc, newSvc, mode, &changes)
	}
	for _, svcName := range sortedKeys(newSvcs) {
		if _, ok := oldSvcs[svcName]; !ok {
			changes = append(changes, domain.DiffChange{
				Code:               "GRPC_SERVICE_ADDED",
				AffectedOperations: serviceOperations(newSvcs[svcName]),
				Path:               svcName,
				Direction:          "operation",
				Severity:           engine.DirectionalSeverity(mode, false),
				Message:            fmt.Sprintf("gRPC service %s was added", svcName),
			})
		}
	}

	// Messages (wire numbers, wire types, cardinality, oneof membership)
	oldMsgs, oldEnums := linkedTypes(oldFD)
	newMsgs, newEnums := linkedTypes(newFD)
	usage := rpcTypeUsage(oldFD, oldMsgs, "")
	locations := rpcLocations(oldFD, "")
	var senders *wideningSenders
	for _, key := range sortedKeys(oldMsgs) {
		oldMsg := oldMsgs[key]
		if !inContract(oldFD, oldMsg, usage) {
			continue
		}
		msgName := strings.TrimPrefix(key, ".")
		newMsg, ok := newMsgs[key]
		if !ok {
			changes = append(changes, domain.DiffChange{
				Code:               "GRPC_MESSAGE_REMOVED",
				AffectedOperations: usage[string(oldMsg.FullName())],
				Path:               msgName,
				Direction:          "wire",
				Severity:           domain.SeverityBreaking,
				Message:            fmt.Sprintf("Message %s was removed", msgName),
			})
			continue
		}
		start := len(changes)
		diffMessage(msgName, oldMsg, newMsg, &changes)
		name := oldMsg.FullName()
		usage.Scope(string(name), changes[start:])
		for i := start; i < len(changes); i++ {
			ch := &changes[i]
			loc := locations[name]
			if ch.Code == "GRPC_FIELD_INTEGER_WIDENED" {
				switch {
				case len(ch.AffectedOperations) == 0:
					loc = rpcLocation{} // Unknown use. Keep the interface-wide fallback.
				case loc.direction != "":
					ch.Severity = engine.DirectionalSeverity(mode, loc.direction == "response")
				case mode != domain.CompatFull && mode != domain.CompatNone:
					if senders == nil {
						senders = indexWideningSenders(oldFD, oldMsgs, mode)
					}
					loc = senders.scope(name, ch)
				}
			}
			loc.scopeField(oldMsg, newMsg, ch)
		}
	}
	var newUsage engine.TypeUsage
	if newFD.Imports().Len() > 0 {
		newUsage = rpcTypeUsage(newFD, newMsgs, "")
	}
	for _, key := range sortedKeys(newMsgs) {
		if _, ok := oldMsgs[key]; !ok && inContract(newFD, newMsgs[key], newUsage) {
			msgName := strings.TrimPrefix(key, ".")
			changes = append(changes, domain.DiffChange{
				Code:      "GRPC_MESSAGE_ADDED",
				Path:      msgName,
				Direction: "wire",
				Severity:  domain.SeverityInfo,
				Message:   fmt.Sprintf("Message %s was added", msgName),
			})
		}
	}

	// Enums
	for _, key := range sortedKeys(oldEnums) {
		oldEnum := oldEnums[key]
		if !inContract(oldFD, oldEnum, usage) {
			continue
		}
		enumName := strings.TrimPrefix(key, ".")
		newEnum, ok := newEnums[key]
		if !ok {
			changes = append(changes, domain.DiffChange{
				Code:               "GRPC_ENUM_REMOVED",
				AffectedOperations: usage[string(oldEnum.FullName())],
				Path:               enumName,
				Direction:          "wire",
				Severity:           domain.SeverityBreaking,
				Message:            fmt.Sprintf("Enum %s was removed", enumName),
			})
			continue
		}
		start := len(changes)
		diffEnum(enumName, oldEnum, newEnum, &changes)
		usage.Scope(string(oldEnum.FullName()), changes[start:])
		locations[oldEnum.FullName()].scopeEnum(oldEnum, changes[start:])
	}

	return engine.FinalizeDiff(domain.ProtocolGRPC, mode, changes), nil
}

func methodKey(m protoreflect.MethodDescriptor) string {
	return fmt.Sprintf("%s/%s", m.Parent().FullName(), m.Name())
}

// Use the old descriptor graph so removing a field or an entire message
// cannot erase the evidence of which clients still use it.
func rpcTypeUsage(fd protoreflect.FileDescriptor, messages map[string]protoreflect.MessageDescriptor, direction string) engine.TypeUsage {
	roots := map[string][]string{}
	for i := 0; i < fd.Services().Len(); i++ {
		methods := fd.Services().Get(i).Methods()
		for j := 0; j < methods.Len(); j++ {
			m := methods.Get(j)
			op := methodKey(m)
			switch direction {
			case "request":
				roots[op] = []string{string(m.Input().FullName())}
			case "response":
				roots[op] = []string{string(m.Output().FullName())}
			default:
				roots[op] = []string{string(m.Input().FullName()), string(m.Output().FullName())}
			}
		}
	}
	refs := map[string][]string{}
	for _, msg := range messages {
		name := string(msg.FullName())
		for i := 0; i < msg.Fields().Len(); i++ {
			f := msg.Fields().Get(i)
			if f.IsMap() {
				f = f.MapValue()
			}
			if f.Message() != nil {
				refs[name] = append(refs[name], string(f.Message().FullName()))
			}
			if f.Enum() != nil {
				refs[name] = append(refs[name], string(f.Enum().FullName()))
			}
		}
	}
	return engine.IndexTypeUsage(roots, refs)
}

func serviceOperations(svc protoreflect.ServiceDescriptor) []string {
	var operations []string
	for i := 0; i < svc.Methods().Len(); i++ {
		operations = append(operations, methodKey(svc.Methods().Get(i)))
	}
	sort.Strings(operations)
	return operations
}

func diffServiceMethods(oldSvc, newSvc protoreflect.ServiceDescriptor, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	oldMethods := map[string]protoreflect.MethodDescriptor{}
	for i := 0; i < oldSvc.Methods().Len(); i++ {
		m := oldSvc.Methods().Get(i)
		oldMethods[string(m.Name())] = m
	}
	newMethods := map[string]protoreflect.MethodDescriptor{}
	for i := 0; i < newSvc.Methods().Len(); i++ {
		m := newSvc.Methods().Get(i)
		newMethods[string(m.Name())] = m
	}

	for _, name := range sortedKeys(oldMethods) {
		om := oldMethods[name]
		opKey := methodKey(om)
		nm, ok := newMethods[name]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_REMOVED",
				Operation: opKey,
				Path:      opKey,
				Direction: "operation",
				Severity:  engine.DirectionalSeverity(mode, true),
				Message:   fmt.Sprintf("RPC method %s was removed", opKey),
			})
			continue
		}
		if om.Input().FullName() != nm.Input().FullName() {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_INPUT_CHANGED",
				Operation: opKey,
				Path:      opKey + ".request",
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				OldValue:  string(om.Input().FullName()),
				NewValue:  string(nm.Input().FullName()),
				Message:   fmt.Sprintf("RPC %s request type changed from %s to %s", opKey, om.Input().FullName(), nm.Input().FullName()),
			})
		}
		if om.Output().FullName() != nm.Output().FullName() {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_OUTPUT_CHANGED",
				Operation: opKey,
				Path:      opKey + ".response",
				Direction: "response",
				Severity:  domain.SeverityBreaking,
				OldValue:  string(om.Output().FullName()),
				NewValue:  string(nm.Output().FullName()),
				Message:   fmt.Sprintf("RPC %s response type changed from %s to %s", opKey, om.Output().FullName(), nm.Output().FullName()),
			})
		}
		if om.IsStreamingClient() != nm.IsStreamingClient() || om.IsStreamingServer() != nm.IsStreamingServer() {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_STREAMING_CHANGED",
				Operation: opKey,
				Path:      opKey,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				OldValue:  rpcModeLabel(om),
				NewValue:  rpcModeLabel(nm),
				Message:   fmt.Sprintf("RPC %s streaming mode changed from %s to %s", opKey, rpcModeLabel(om), rpcModeLabel(nm)),
			})
		}
	}
	for _, name := range sortedKeys(newMethods) {
		if _, ok := oldMethods[name]; !ok {
			opKey := methodKey(newMethods[name])
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_ADDED",
				Operation: opKey,
				Path:      opKey,
				Direction: "operation",
				Severity:  engine.DirectionalSeverity(mode, false),
				Message:   fmt.Sprintf("RPC method %s was added", opKey),
			})
		}
	}
}

func diffMessage(msgName string, oldMsg, newMsg protoreflect.MessageDescriptor, changes *[]domain.DiffChange) {
	oldByNum := map[protoreflect.FieldNumber]protoreflect.FieldDescriptor{}
	oldByName := map[string]protoreflect.FieldDescriptor{}
	for i := 0; i < oldMsg.Fields().Len(); i++ {
		f := oldMsg.Fields().Get(i)
		oldByNum[f.Number()] = f
		oldByName[string(f.Name())] = f
	}
	newByNum := map[protoreflect.FieldNumber]protoreflect.FieldDescriptor{}
	newByName := map[string]protoreflect.FieldDescriptor{}
	for i := 0; i < newMsg.Fields().Len(); i++ {
		f := newMsg.Fields().Get(i)
		newByNum[f.Number()] = f
		newByName[string(f.Name())] = f
	}

	for _, fname := range sortedKeys(oldByName) {
		of := oldByName[fname]
		fpath := msgName + "." + fname

		// Same name kept, but wire tag number changed -> silent wire corruption!
		if nf, ok := newByName[fname]; ok {
			if of.Number() != nf.Number() {
				*changes = append(*changes, domain.DiffChange{
					Code:      "GRPC_FIELD_NUMBER_CHANGED",
					Path:      fpath,
					FieldPath: fname,
					Direction: "wire",
					Severity:  domain.SeverityBreaking,
					OldValue:  fmt.Sprintf("%d", of.Number()),
					NewValue:  fmt.Sprintf("%d", nf.Number()),
					Message:   fmt.Sprintf("Wire tag for %s changed from %d to %d (breaks binary wire compatibility)", fpath, of.Number(), nf.Number()),
				})
				continue
			}
			diffField(fpath, fname, of, nf, changes)
			continue
		}

		// Field name no longer exists — check if wire number was reused!
		if nf, reused := newByNum[of.Number()]; reused {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_FIELD_NUMBER_REUSED",
				Path:      fpath,
				FieldPath: fname,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				OldValue:  fmt.Sprintf("%s (#%d)", fname, of.Number()),
				NewValue:  fmt.Sprintf("%s (#%d)", nf.Name(), nf.Number()),
				Message:   fmt.Sprintf("Field %s (#%d) was replaced by %s on the same wire number", fpath, of.Number(), nf.Name()),
			})
		} else {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_FIELD_REMOVED",
				Path:      fpath,
				FieldPath: fname,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				OldValue:  fmt.Sprintf("%s (#%d)", fieldTypeLabel(of), of.Number()),
				Message:   fmt.Sprintf("Field %s (#%d) was removed", fpath, of.Number()),
			})
		}
	}

	for _, fname := range sortedKeys(newByName) {
		if _, existed := oldByName[fname]; !existed {
			nf := newByName[fname]
			if _, reusedOld := oldByNum[nf.Number()]; reusedOld {
				continue // already reported above
			}
			code, severity, label := "GRPC_FIELD_ADDED", domain.SeverityInfo, "Field"
			if nf.Cardinality() == protoreflect.Required {
				code, severity, label = "GRPC_REQUIRED_FIELD_ADDED", domain.SeverityBreaking, "Required field"
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      code,
				Path:      msgName + "." + fname,
				FieldPath: fname,
				Direction: "wire",
				Severity:  severity,
				NewValue:  fmt.Sprintf("%s (#%d)", fieldTypeLabel(nf), nf.Number()),
				Message:   fmt.Sprintf("%s %s.%s (#%d) was added", label, msgName, fname, nf.Number()),
			})
		}
	}
}

func diffField(fpath, fname string, of, nf protoreflect.FieldDescriptor, changes *[]domain.DiffChange) {
	if !wireTypesCompatible(of, nf) {
		*changes = append(*changes, domain.DiffChange{
			Code:      "GRPC_FIELD_WIRE_TYPE_CHANGED",
			Path:      fpath,
			FieldPath: fname,
			Direction: "wire",
			Severity:  domain.SeverityBreaking,
			OldValue:  fieldTypeLabel(of),
			NewValue:  fieldTypeLabel(nf),
			Message:   fmt.Sprintf("Field %s changed wire type from %s to %s (incompatible protobuf wire encoding)", fpath, fieldTypeLabel(of), fieldTypeLabel(nf)),
		})
	} else if widensInteger(of, nf) {
		from, to := fieldTypeLabel(of), fieldTypeLabel(nf)
		*changes = append(*changes, domain.DiffChange{
			Code: "GRPC_FIELD_INTEGER_WIDENED", Path: fpath, FieldPath: fname, Direction: "wire",
			Severity: domain.SeverityBreaking, OldValue: from, NewValue: to,
			Message: fmt.Sprintf("Field %s widened from %s to %s. Older readers can silently truncate values outside the 32-bit range.", fpath, from, to),
		})
	}
	if of.Cardinality() != nf.Cardinality() || of.IsMap() != nf.IsMap() {
		*changes = append(*changes, domain.DiffChange{
			Code:      "GRPC_FIELD_CARDINALITY_CHANGED",
			Path:      fpath,
			FieldPath: fname,
			Direction: "wire",
			Severity:  domain.SeverityBreaking,
			OldValue:  cardinalityLabel(of),
			NewValue:  cardinalityLabel(nf),
			Message:   fmt.Sprintf("Field %s cardinality changed from %s to %s", fpath, cardinalityLabel(of), cardinalityLabel(nf)),
		})
	}
	oldOneof := oneofName(of)
	newOneof := oneofName(nf)
	if oldOneof != newOneof {
		*changes = append(*changes, domain.DiffChange{
			Code:      "GRPC_FIELD_ONEOF_CHANGED",
			Path:      fpath,
			FieldPath: fname,
			Direction: "wire",
			Severity:  domain.SeverityBreaking,
			OldValue:  oldOneof,
			NewValue:  newOneof,
			Message:   fmt.Sprintf("Field %s oneof membership changed (%q -> %q)", fpath, oldOneof, newOneof),
		})
	}
}

func diffEnum(enumName string, oldE, newE protoreflect.EnumDescriptor, changes *[]domain.DiffChange) {
	oldVals := map[string]protoreflect.EnumNumber{}
	for i := 0; i < oldE.Values().Len(); i++ {
		v := oldE.Values().Get(i)
		oldVals[string(v.Name())] = v.Number()
	}
	newVals := map[string]protoreflect.EnumNumber{}
	for i := 0; i < newE.Values().Len(); i++ {
		v := newE.Values().Get(i)
		newVals[string(v.Name())] = v.Number()
	}
	for _, name := range sortedKeys(oldVals) {
		ov := oldVals[name]
		nv, ok := newVals[name]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_ENUM_VALUE_REMOVED",
				Path:      enumName + "." + name,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				OldValue:  fmt.Sprintf("%s=%d", name, ov),
				Message:   fmt.Sprintf("Enum value %s.%s (= %d) was removed", enumName, name, ov),
			})
		} else if ov != nv {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_ENUM_NUMBER_CHANGED",
				Path:      enumName + "." + name,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				OldValue:  fmt.Sprintf("%d", ov),
				NewValue:  fmt.Sprintf("%d", nv),
				Message:   fmt.Sprintf("Enum value %s.%s changed number from %d to %d", enumName, name, ov, nv),
			})
		}
	}
	for _, name := range sortedKeys(newVals) {
		if _, ok := oldVals[name]; !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_ENUM_VALUE_ADDED",
				Path:      enumName + "." + name,
				Direction: "wire",
				Severity:  domain.SeverityInfo,
				NewValue:  fmt.Sprintf("%s=%d", name, newVals[name]),
				Message:   fmt.Sprintf("Enum value %s.%s (= %d) was added", enumName, name, newVals[name]),
			})
		}
	}
}

// wireTypesCompatible enforces real protobuf binary wire compatibility.
// Notably: int32/int64/uint32/uint64/bool share varint wire encoding, whereas
// sint32/sint64 use ZigZag encoding and fixed32/fixed64 use fixed-width encoding!
func wireTypesCompatible(a, b protoreflect.FieldDescriptor) bool {
	if a.Kind() == b.Kind() {
		if a.Kind() == protoreflect.MessageKind {
			if a.IsMap() && b.IsMap() {
				return wireTypesCompatible(a.MapKey(), b.MapKey()) && wireTypesCompatible(a.MapValue(), b.MapValue())
			}
			return a.Message().FullName() == b.Message().FullName()
		}
		if a.Kind() == protoreflect.EnumKind {
			return a.Enum().FullName() == b.Enum().FullName()
		}
		return true
	}
	// Widening preserves the encoding. Whether it preserves the value
	// depends on which side of the RPC sends the wider integer.
	return widensInteger(a, b)
}

func widensInteger(a, b protoreflect.FieldDescriptor) bool {
	if a.IsMap() && b.IsMap() {
		return widensInteger(a.MapKey(), b.MapKey()) || widensInteger(a.MapValue(), b.MapValue())
	}
	return a.Kind() == protoreflect.Int32Kind && b.Kind() == protoreflect.Int64Kind ||
		a.Kind() == protoreflect.Uint32Kind && b.Kind() == protoreflect.Uint64Kind
}

type fieldBudget struct{ paths, bytes int }

func collectMessageFields(root protoreflect.MessageDescriptor, remaining *fieldBudget) ([]string, error) {
	seen := map[protoreflect.FullName]bool{}
	var out []string
	var walk func(protoreflect.MessageDescriptor, string) error
	walk = func(md protoreflect.MessageDescriptor, prefix string) error {
		if seen[md.FullName()] {
			return nil
		}
		seen[md.FullName()] = true
		defer delete(seen, md.FullName())
		remaining.paths -= md.Fields().Len()
		if remaining.paths < 0 || len(seen) > 128 {
			return fmt.Errorf("expanded protobuf exceeds 128 levels or 100000 field paths")
		}
		for i := 0; i < md.Fields().Len(); i++ {
			f := md.Fields().Get(i)
			remaining.bytes -= len(prefix) + len(f.Name())
			if remaining.bytes < 0 {
				return fmt.Errorf("expanded protobuf exceeds 16 MiB of field paths")
			}
			p := prefix + string(f.Name())
			out = append(out, p)
			if f.IsMap() {
				f = f.MapValue()
			}
			if f.Kind() == protoreflect.MessageKind {
				if err := walk(f.Message(), p+"."); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func mapServices(fd protoreflect.FileDescriptor) map[string]protoreflect.ServiceDescriptor {
	out := map[string]protoreflect.ServiceDescriptor{}
	for i := 0; i < fd.Services().Len(); i++ {
		s := fd.Services().Get(i)
		out[string(s.Name())] = s
	}
	return out
}

func rpcModeLabel(m protoreflect.MethodDescriptor) string {
	switch {
	case m.IsStreamingClient() && m.IsStreamingServer():
		return "BIDI_STREAM"
	case m.IsStreamingClient():
		return "CLIENT_STREAM"
	case m.IsStreamingServer():
		return "SERVER_STREAM"
	default:
		return "UNARY"
	}
}

func fieldTypeLabel(f protoreflect.FieldDescriptor) string {
	if f.IsMap() {
		return fmt.Sprintf("map<%s,%s>", fieldTypeLabel(f.MapKey()), fieldTypeLabel(f.MapValue()))
	}
	switch f.Kind() {
	case protoreflect.MessageKind:
		return string(f.Message().FullName())
	case protoreflect.EnumKind:
		return string(f.Enum().FullName())
	default:
		return f.Kind().String()
	}
}

func cardinalityLabel(f protoreflect.FieldDescriptor) string {
	if f.IsMap() {
		return "map"
	}
	if f.IsList() {
		return "repeated"
	}
	if f.Cardinality() == protoreflect.Required {
		return "required"
	}
	return "singular"
}

func oneofName(f protoreflect.FieldDescriptor) string {
	o := f.ContainingOneof()
	if o == nil || o.IsSynthetic() {
		return ""
	}
	return string(o.Name())
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

package grpcengine

import (
	"context"
	"fmt"
	"sort"

	"github.com/bufbuild/protocompile"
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
	fd, err := compileProto(rawSpec)
	if err != nil {
		return nil, err
	}
	ops := make([]domain.Operation, 0)
	svcs := fd.Services()
	for i := 0; i < svcs.Len(); i++ {
		svc := svcs.Get(i)
		methods := svc.Methods()
		for j := 0; j < methods.Len(); j++ {
			m := methods.Get(j)
			key := fmt.Sprintf("%s/%s", svc.FullName(), m.Name())
			ops = append(ops, domain.Operation{
				Key:            key,
				Method:         rpcModeLabel(m),
				Path:           key,
				RequestFields:  collectMessageFields(m.Input(), "", map[protoreflect.FullName]bool{}),
				ResponseFields: collectMessageFields(m.Output(), "", map[protoreflect.FullName]bool{}),
			})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Key < ops[j].Key })
	return &engine.ParsedSpec{
		Protocol:   domain.ProtocolGRPC,
		Title:      string(fd.Package()),
		SpecHash:   engine.HashSpec(rawSpec),
		Operations: ops,
	}, nil
}

func (e *Engine) Diff(oldSpec, newSpec string, mode domain.CompatibilityMode) (*domain.DiffResult, error) {
	oldFD, err := compileProto(oldSpec)
	if err != nil {
		return nil, fmt.Errorf("compile old proto: %w", err)
	}
	newFD, err := compileProto(newSpec)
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
				Code:      "GRPC_SERVICE_REMOVED",
				Path:      svcName,
				Direction: "operation",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("gRPC service %s was removed", svcName),
			})
			continue
		}
		diffServiceMethods(oldSvc, newSvc, &changes)
	}
	for _, svcName := range sortedKeys(newSvcs) {
		if _, ok := oldSvcs[svcName]; !ok {
			changes = append(changes, domain.DiffChange{
				Code:      "GRPC_SERVICE_ADDED",
				Path:      svcName,
				Direction: "operation",
				Severity:  domain.SeverityInfo,
				Message:   fmt.Sprintf("gRPC service %s was added", svcName),
			})
		}
	}

	// Messages (wire numbers, wire types, cardinality, oneof membership)
	oldMsgs := mapMessages(oldFD)
	newMsgs := mapMessages(newFD)
	for _, msgName := range sortedKeys(oldMsgs) {
		oldMsg := oldMsgs[msgName]
		newMsg, ok := newMsgs[msgName]
		if !ok {
			changes = append(changes, domain.DiffChange{
				Code:      "GRPC_MESSAGE_REMOVED",
				Path:      msgName,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("Message %s was removed", msgName),
			})
			continue
		}
		diffMessage(msgName, oldMsg, newMsg, &changes)
	}
	for _, msgName := range sortedKeys(newMsgs) {
		if _, ok := oldMsgs[msgName]; !ok {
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
	oldEnums := mapEnums(oldFD)
	newEnums := mapEnums(newFD)
	for _, enumName := range sortedKeys(oldEnums) {
		oldEnum := oldEnums[enumName]
		newEnum, ok := newEnums[enumName]
		if !ok {
			changes = append(changes, domain.DiffChange{
				Code:      "GRPC_ENUM_REMOVED",
				Path:      enumName,
				Direction: "wire",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("Enum %s was removed", enumName),
			})
			continue
		}
		diffEnum(enumName, oldEnum, newEnum, &changes)
	}

	return engine.FinalizeDiff(domain.ProtocolGRPC, mode, changes), nil
}

func diffServiceMethods(oldSvc, newSvc protoreflect.ServiceDescriptor, changes *[]domain.DiffChange) {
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
		opKey := fmt.Sprintf("%s/%s", oldSvc.FullName(), name)
		nm, ok := newMethods[name]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_REMOVED",
				Operation: opKey,
				Path:      opKey,
				Direction: "operation",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("RPC method %s was removed", opKey),
			})
			continue
		}
		if om.Input().Name() != nm.Input().Name() {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_INPUT_CHANGED",
				Operation: opKey,
				Path:      opKey + ".request",
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				OldValue:  string(om.Input().FullName()),
				NewValue:  string(nm.Input().FullName()),
				Message:   fmt.Sprintf("RPC %s request type changed from %s to %s", opKey, om.Input().Name(), nm.Input().Name()),
			})
		}
		if om.Output().Name() != nm.Output().Name() {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_OUTPUT_CHANGED",
				Operation: opKey,
				Path:      opKey + ".response",
				Direction: "response",
				Severity:  domain.SeverityBreaking,
				OldValue:  string(om.Output().FullName()),
				NewValue:  string(nm.Output().FullName()),
				Message:   fmt.Sprintf("RPC %s response type changed from %s to %s", opKey, om.Output().Name(), nm.Output().Name()),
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
			opKey := fmt.Sprintf("%s/%s", newSvc.FullName(), name)
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_METHOD_ADDED",
				Operation: opKey,
				Path:      opKey,
				Direction: "operation",
				Severity:  domain.SeverityInfo,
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
			*changes = append(*changes, domain.DiffChange{
				Code:      "GRPC_FIELD_ADDED",
				Path:      msgName + "." + fname,
				FieldPath: fname,
				Direction: "wire",
				Severity:  domain.SeverityInfo,
				NewValue:  fmt.Sprintf("%s (#%d)", fieldTypeLabel(nf), nf.Number()),
				Message:   fmt.Sprintf("Field %s.%s (#%d) was added", msgName, fname, nf.Number()),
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
	}
	if of.IsList() != nf.IsList() || of.IsMap() != nf.IsMap() {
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
			return a.Message().Name() == b.Message().Name()
		}
		if a.Kind() == protoreflect.EnumKind {
			return a.Enum().Name() == b.Enum().Name()
		}
		return true
	}
	// int32/int64/uint32/uint64 are wire-compatible varints only if not signed/unsigned/size mismatched;
	// for strict service contracts, only widening int32 -> int64 or uint32 -> uint64 is safe.
	if a.Kind() == protoreflect.Int32Kind && b.Kind() == protoreflect.Int64Kind {
		return true
	}
	if a.Kind() == protoreflect.Uint32Kind && b.Kind() == protoreflect.Uint64Kind {
		return true
	}
	return false
}

func compileProto(rawSpec string) (protoreflect.FileDescriptor, error) {
	const virtualFile = "contract.proto"
	compiler := protocompile.Compiler{
		Resolver: protocompile.WithStandardImports(&protocompile.SourceResolver{
			Accessor: protocompile.SourceAccessorFromMap(map[string]string{
				virtualFile: rawSpec,
			}),
		}),
	}
	files, err := compiler.Compile(context.Background(), virtualFile)
	if err != nil {
		return nil, fmt.Errorf("invalid protobuf spec: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("empty protobuf descriptor set")
	}
	return files[0], nil
}

func collectMessageFields(md protoreflect.MessageDescriptor, prefix string, seen map[protoreflect.FullName]bool) []string {
	if md == nil || seen[md.FullName()] {
		return nil
	}
	seen[md.FullName()] = true
	defer delete(seen, md.FullName())

	var out []string
	for i := 0; i < md.Fields().Len(); i++ {
		f := md.Fields().Get(i)
		p := string(f.Name())
		if prefix != "" {
			p = prefix + "." + p
		}
		out = append(out, p)
		if f.Kind() == protoreflect.MessageKind && !f.IsMap() {
			out = append(out, collectMessageFields(f.Message(), p, seen)...)
		}
	}
	sort.Strings(out)
	return out
}

func mapServices(fd protoreflect.FileDescriptor) map[string]protoreflect.ServiceDescriptor {
	out := map[string]protoreflect.ServiceDescriptor{}
	for i := 0; i < fd.Services().Len(); i++ {
		s := fd.Services().Get(i)
		out[string(s.Name())] = s
	}
	return out
}

func mapMessages(fd protoreflect.FileDescriptor) map[string]protoreflect.MessageDescriptor {
	out := map[string]protoreflect.MessageDescriptor{}
	var walk func(prefix string, msgs protoreflect.MessageDescriptors)
	walk = func(prefix string, msgs protoreflect.MessageDescriptors) {
		for i := 0; i < msgs.Len(); i++ {
			m := msgs.Get(i)
			if m.IsMapEntry() {
				continue
			}
			name := string(m.Name())
			if prefix != "" {
				name = prefix + "." + name
			}
			out[name] = m
			walk(name, m.Messages())
		}
	}
	walk("", fd.Messages())
	return out
}

func mapEnums(fd protoreflect.FileDescriptor) map[string]protoreflect.EnumDescriptor {
	out := map[string]protoreflect.EnumDescriptor{}
	for i := 0; i < fd.Enums().Len(); i++ {
		e := fd.Enums().Get(i)
		out[string(e.Name())] = e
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
		return string(f.Message().Name())
	case protoreflect.EnumKind:
		return string(f.Enum().Name())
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

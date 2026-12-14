package grpcengine

import (
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ashita-ai/tessera/internal/engine"
)

// Compare declarations by protobuf identity, even when they move between
// files. Root-package types retain the original short diagnostic paths.
// A leading dot distinguishes a foreign package from a nested local type.
func linkedTypes(root protoreflect.FileDescriptor) (map[string]protoreflect.MessageDescriptor, map[string]protoreflect.EnumDescriptor) {
	messages := map[string]protoreflect.MessageDescriptor{}
	enums := map[string]protoreflect.EnumDescriptor{}
	var visit func(string, protoreflect.MessageDescriptors, protoreflect.EnumDescriptors)
	visit = func(prefix string, msgs protoreflect.MessageDescriptors, values protoreflect.EnumDescriptors) {
		for i := 0; i < values.Len(); i++ {
			enum := values.Get(i)
			enums[prefix+string(enum.Name())] = enum
		}
		for i := 0; i < msgs.Len(); i++ {
			msg := msgs.Get(i)
			if msg.IsMapEntry() {
				continue
			}
			key := prefix + string(msg.Name())
			messages[key] = msg
			visit(key+".", msg.Messages(), msg.Enums())
		}
	}
	seen := map[string]bool{}
	pending := []protoreflect.FileDescriptor{root}
	for len(pending) > 0 {
		fd := pending[0]
		pending = pending[1:]
		if seen[fd.Path()] || IsBuiltinImport(fd.Path()) {
			continue
		}
		seen[fd.Path()] = true
		prefix := ""
		if fd.Package() != root.Package() {
			prefix = "."
			if fd.Package() != "" {
				prefix += string(fd.Package()) + "."
			}
		}
		visit(prefix, fd.Messages(), fd.Enums())
		for i := 0; i < fd.Imports().Len(); i++ {
			pending = append(pending, fd.Imports().Get(i).FileDescriptor)
		}
	}
	return messages, enums
}

// A dependency can declare many other services and private messages. Only
// imported types reachable from the root RPCs belong to this interface.
// As with a single-file contract, keep conservative behavior on budget exhaustion.
func inContract(root protoreflect.FileDescriptor, d protoreflect.Descriptor, usage engine.TypeUsage) bool {
	return root.Path() == d.ParentFile().Path() || usage == nil || len(usage[string(d.FullName())]) > 0
}

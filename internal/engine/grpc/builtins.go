package grpcengine

import (
	"io/fs"

	"github.com/bufbuild/protocompile"
	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-openapiv2/options"
	"google.golang.org/genproto/googleapis/api"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/genproto/googleapis/api/httpbody"
	"google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Explicitly allow only supported linked descriptors. Resolving through the
// process-wide registry would make contracts depend on unrelated Go imports.
var builtinResolver = func() protocompile.Resolver {
	files := map[string]protoreflect.FileDescriptor{}
	for _, fd := range []protoreflect.FileDescriptor{
		api.File_google_api_launch_stage_proto,
		annotations.File_google_api_annotations_proto,
		annotations.File_google_api_http_proto,
		annotations.File_google_api_field_behavior_proto,
		annotations.File_google_api_field_info_proto,
		annotations.File_google_api_client_proto,
		annotations.File_google_api_resource_proto,
		annotations.File_google_api_routing_proto,
		httpbody.File_google_api_httpbody_proto,
		code.File_google_rpc_code_proto,
		errdetails.File_google_rpc_error_details_proto,
		status.File_google_rpc_status_proto,
		gateway.File_protoc_gen_openapiv2_options_annotations_proto,
		gateway.File_protoc_gen_openapiv2_options_openapiv2_proto,
	} {
		files[fd.Path()] = fd
	}
	return protocompile.WithStandardImports(protocompile.ResolverFunc(func(name string) (protocompile.SearchResult, error) {
		if fd := files[name]; fd != nil {
			return protocompile.SearchResult{Desc: fd}, nil
		}
		return protocompile.SearchResult{}, fs.ErrNotExist
	}))
}()

// IsBuiltinImport reports whether the embedded compiler can satisfy an import
// without a source file. The path must match exactly.
func IsBuiltinImport(path string) bool {
	_, err := builtinResolver.FindFileByPath(path)
	return err == nil
}

package grpcengine_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func mustBundle(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	raw, err := grpcengine.EncodeBundle("api/root.proto", root, files)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBundleTransitiveFieldsAndDiff(t *testing.T) {
	const root = `syntax = "proto3";
	package directory.v1;
	import "common/io.proto";
	message Empty {}
	service Lookup {
		rpc Search(shared.Request) returns (shared.Reply);
		rpc Watch(Empty) returns (stream shared.Reply);
		rpc Health(Empty) returns (Empty);
	}`
	const common = `syntax = "proto3";
	package shared;
	import "data/records.proto";
	message Request { data.Query query = 1; }
	message Reply { repeated data.Record rows = 1; }
	message Hidden { string text = 1; }
	service Private { rpc Fetch(Hidden) returns (Hidden); }`
	const leaf = `syntax = "proto3";
	package data;
	message Query { string cursor = 1; }
	message Record {
		enum State { UNSET = 0; ACTIVE = 1; RETIRED = 2; }
		State state = 1;
		string label = 2;
	}`
	build := func(io, records string) string {
		return mustBundle(t, root, map[string]string{"common/io.proto": io, "data/records.proto": records})
	}
	before := build(common, leaf)
	eng := grpcengine.New()
	parsed, err := eng.Parse(before)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Operations) != 3 || parsed.Title != "directory.v1" {
		t.Fatalf("imported services leaked into root: %+v", parsed)
	}
	const search = "directory.v1.Lookup/Search"
	const watch = "directory.v1.Lookup/Watch"
	op := parsed.Operations[1]
	if op.Key != search || !slices.Equal(op.RequestFields, []string{"query", "query.cursor"}) ||
		!slices.Equal(op.ResponseFields, []string{"rows", "rows.label", "rows.state"}) {
		t.Fatalf("transitive field expansion: %+v", op)
	}
	if parsed.Operations[2].Key != watch || parsed.Operations[2].Method != "SERVER_STREAM" {
		t.Fatalf("streaming semantics: %+v", parsed.Operations)
	}
	fd, err := grpcengine.CompileBundle(before)
	if err != nil || fd.AST() == nil || fd.Path() != "api/root.proto" {
		t.Fatalf("missing AST or path: %v", err)
	}
	hiddenChange := strings.Replace(common, "string text = 1;", "", 1)
	if diff, err := eng.Diff(before, build(hiddenChange, leaf), domain.CompatBackward); err != nil || len(diff.Changes) != 0 {
		t.Fatalf("private import triggered a conflict: %+v %v", diff, err)
	}
	after := build(hiddenChange, strings.NewReplacer("string cursor = 1;", "", "string label = 2;", "", "RETIRED = 2;", "").Replace(leaf))
	diff, err := eng.Diff(before, after, domain.CompatBackward)
	if err != nil || diff.BreakingCount != 3 {
		t.Fatalf("missed imported changes: %+v %v", diff, err)
	}
	for _, ch := range diff.Changes {
		direction, code := "response", "GRPC_FIELD_REMOVED"
		var field string
		affected := []string{search, watch}
		switch ch.Path {
		case "data.Query.cursor":
			direction, field, affected = "request", "query.cursor", []string{search}
		case "data.Record.label":
			field = "rows.label"
		case "data.Record.State.RETIRED":
			field, code = "rows.state", "GRPC_ENUM_VALUE_REMOVED"
		default:
			t.Fatalf("unexpected change: %+v", ch)
		}
		if ch.Direction != direction || ch.FieldPath != field || ch.Code != code || !slices.Equal(ch.AffectedOperations, affected) || ch.Suggestion == "" {
			t.Errorf("incorrect field or operation scope: %+v", ch)
		}
	}
}

func TestBundlePublicImportsMapValuesAndIdentity(t *testing.T) {
	const root = `syntax="proto3"; package stream;
	import "exports.proto";
	import "right.proto";
	message Empty {}
	message Data { map<string,left.Item> entries=1; }
	service Index {
		rpc List(Empty) returns (Data);
		rpc Read(Empty) returns (right.Item);
	}`
	const left = `syntax="proto3"; package left;
	message Item { Item next=1; string name=2; }`
	build := func(source string) string {
		return mustBundle(t, root, map[string]string{
			"exports.proto": `syntax="proto3"; import public "left.proto";`,
			"left.proto":    source,
			"right.proto":   `syntax="proto3"; package right; message Item { string name=2; }`,
		})
	}
	eng := grpcengine.New()
	parsed, err := eng.Parse(build(left))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parsed.Operations[0].ResponseFields, []string{"entries", "entries.name", "entries.next"}) {
		t.Fatalf("opaque map or leaked synthetic fields: %+v", parsed.Operations)
	}
	diff, err := eng.Diff(build(left), build(strings.Replace(left, "name=2", "name=3", 1)), domain.CompatBackward)
	if err != nil || diff.BreakingCount != 1 {
		t.Fatalf("unexpected public import diff: %+v %v", diff, err)
	}
	ch := diff.Changes[0]
	if ch.Code != "GRPC_FIELD_NUMBER_CHANGED" || ch.Path != "left.Item.name" || ch.Direction != "wire" || !slices.Equal(ch.AffectedOperations, []string{"stream.Index/List"}) {
		t.Fatalf("unsafe map projection or conflated packages: %+v", ch)
	}

	const declarations = `message Request { string id=1; } message Result { string value=1; }`
	const rpc = `service Store { rpc Read(Request) returns (Result); }`
	const header = `syntax="proto3"; package inventory;`
	moved := mustBundle(t, header+`import "models.proto";`+rpc, map[string]string{"models.proto": header + declarations})
	if diff, err := eng.Diff(header+declarations+rpc, moved, domain.CompatBackward); err != nil || len(diff.Changes) != 0 {
		t.Fatalf("moving declarations changed their protobuf identities: %+v %v", diff, err)
	}
}

func TestProtobufUnambiguousProjectionOnly(t *testing.T) {
	const before = `syntax = "proto3";
	message Empty {}
	message Item { string label = 1; }
	message Reply { Item payload = 1; }
	service Catalog { rpc Read(Empty) returns (Reply); }`
	for _, tc := range []struct{ name, old, replacement, direction, path string }{
		{"removed", before, "", "response", "payload.label"},
		{"fresh tag", before, "string label = 2;", "response", "payload.label"},
		{"request", strings.Replace(before, "Read(Empty) returns (Reply)", "Read(Reply) returns (Empty)", 1), "", "request", "payload.label"},
		{"reused tag", before, "string alternate = 1;", "wire", "label"},
		{"decode hazard", before, "bytes label = 1;", "wire", "label"},
		{"multiple paths", strings.Replace(before, "Item payload = 1;", "Item payload = 1; Item other = 2;", 1), "", "wire", "label"},
		{"both directions", strings.Replace(before, "Read(Empty)", "Read(Reply)", 1), "", "wire", "label"},
		{"nested cycle", strings.Replace(before, "Item payload = 1;", "Item payload = 1; Reply next = 2;", 1), "", "wire", "label"},
		{"oneof", strings.Replace(before, "string label = 1;", "oneof choice { string label = 1; int32 code = 2; }", 1), "", "wire", "label"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := strings.Replace(tc.old, "string label = 1;", tc.replacement, 1)
			diff, err := grpcengine.New().Diff(tc.old, after, domain.CompatBackward)
			if err != nil || len(diff.Changes) != 1 || diff.Changes[0].Direction != tc.direction || diff.Changes[0].FieldPath != tc.path {
				t.Fatalf("projection: %+v %v", diff, err)
			}
		})
	}
}

func TestBundleDeterministicEncodingAndHash(t *testing.T) {
	const root = `syntax="proto3"; import "a.proto"; import "z.proto";
	service Data { rpc Get(A) returns (Z); }`
	const a = `syntax="proto3"; message A { map<string,string> values = 1; }`
	const z = `syntax="proto3"; message Z {}`
	plain := mustBundle(t, protoV1, nil)
	path, body, imports, err := grpcengine.DecodeBundle(plain)
	if err != nil || plain != protoV1 || body != plain || path != "contract.proto" || imports != nil {
		t.Fatalf("plain source did not round trip: %q %v", path, err)
	}
	raw := mustBundle(t, root, map[string]string{"a.proto": a, "z.proto": z})
	if raw != mustBundle(t, root, map[string]string{"z.proto": z, "a.proto": a}) {
		t.Fatal("map order changed encoded bytes")
	}
	path, body, imports, err = grpcengine.DecodeBundle(raw)
	if err != nil || path != "api/root.proto" || body != root || imports["a.proto"] != a || imports["z.proto"] != z {
		t.Fatalf("bundle did not round trip: %q %v", path, err)
	}
	alternate := map[string]any{"imports": imports, "root": path, "source": body, "tessera_protobuf": 1}
	pretty, err := json.MarshalIndent(alternate, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{raw, string(pretty)} {
		spec, err := grpcengine.New().Parse(text)
		if err != nil || spec.SpecHash != engine.HashSpec(raw) {
			t.Fatalf("unstable hash %v %v", spec, err)
		}
	}
	imports["a.proto"] += " // changed source"
	changed, err := grpcengine.New().Parse(mustBundle(t, root, imports))
	if err != nil || changed.SpecHash == engine.HashSpec(raw) {
		t.Fatalf("import omitted from hash: %v %v", changed, err)
	}
}

func TestBundleRejectsUnsafeOrAmbiguousInput(t *testing.T) {
	const source = `syntax="proto3";`
	for _, name := range []string{"", "a//b.proto", "/abs.proto", "a/../b.proto", "./b.proto", "C:/file.proto", `a\b.proto`, "tab\t.proto", "api/root.proto", "API/root.proto", "google/protobuf/empty.proto", "google/api/annotations.proto", "not.txt", strings.Repeat("x", 1024) + ".proto"} {
		if _, err := grpcengine.EncodeBundle("api/root.proto", source, map[string]string{name: source}); err == nil {
			t.Errorf("accepted unsafe or conflicting path %q", name)
		}
	}
	files := map[string]string{}
	for i := 0; i < grpcengine.MaxBundleFiles; i++ {
		files[fmt.Sprintf("n%d.proto", i)] = source
	}
	if _, err := grpcengine.EncodeBundle("root.proto", source, files); err == nil {
		t.Fatal("accepted too many imports")
	}
	if _, err := grpcengine.EncodeBundle("root.proto", source, map[string]string{"large.proto": strings.Repeat(" ", grpcengine.MaxBundleBytes)}); err == nil {
		t.Fatal("accepted oversized bundle")
	}
	valid := mustBundle(t, source, map[string]string{"x.proto": "abc"})
	for _, raw := range []string{
		strings.Replace(valid, `"root":`, `"root":"bad.proto","root":`, 1),
		strings.Replace(valid, `"x.proto":`, `"x.proto":"xyz","x.proto":`, 1),
		strings.Replace(valid, `"x.proto":`, `"../x.proto":`, 1),
		strings.Replace(valid, `"abc"`, `null`, 1),
		strings.Replace(valid, `"root":`, `"unknown":true,"root":`, 1),
		strings.Replace(valid, `"tessera_protobuf":1`, `"tessera_protobuf":2`, 1),
		valid + "{}",
	} {
		if _, _, _, err := grpcengine.DecodeBundle(raw); err == nil {
			t.Errorf("accepted malformed JSON bundle: %s", raw)
		}
	}
	for _, raw := range []string{
		source + ` import "absent.proto";`,
		source + ` import "https://invalid.example/deps.proto";`,
		mustBundle(t, source+` import "x.proto";`, map[string]string{"x.proto": source + ` import "api/root.proto";`}),
		mustBundle(t, source+` import "x.proto";`, map[string]string{"x.proto": source + ` import "unresolved.proto";`}),
		mustBundle(t, source+` import "x.proto";`, map[string]string{"x.proto": source + ` message Invalid { Other invalid=1; }`}),
	} {
		if _, err := grpcengine.New().Parse(raw); err == nil {
			t.Errorf("accepted unresolved or cyclic protobuf: %q", raw)
		}
	}
}

func TestProtobufEmbeddedDescriptors(t *testing.T) {
	const source = `syntax = "proto3";
	import "google/protobuf/empty.proto";
	import "google/api/annotations.proto";
	import "google/api/field_behavior.proto";
	import "google/rpc/status.proto";
	import "protoc-gen-openapiv2/options/annotations.proto";
	message Query { string id = 1 [(google.api.field_behavior) = REQUIRED]; }
	message Result { google.rpc.Status status = 1; }
	service Lookup {
		rpc Fetch(Query) returns (Result) {
			option (google.api.http) = {get: "/v1/{id}"};
			option (grpc.gateway.protoc_gen_openapiv2.options.openapiv2_operation) = {summary: "Fetch"};
		}
		rpc Ping(google.protobuf.Empty) returns (google.protobuf.Empty);
	}`
	for _, path := range []string{"google/protobuf/empty.proto", "google/api/annotations.proto", "google/api/http.proto", "google/rpc/status.proto", "protoc-gen-openapiv2/options/annotations.proto"} {
		if !grpcengine.IsBuiltinImport(path) {
			t.Errorf("missing built-in import %q", path)
		}
	}
	if grpcengine.IsBuiltinImport("unlinked/types.proto") {
		t.Fatal("unlisted file treated as a builtin")
	}
	eng := grpcengine.New()
	parsed, err := eng.Parse(source)
	if err != nil || len(parsed.Operations) != 2 || !slices.Contains(parsed.Operations[0].ResponseFields, "status.message") {
		t.Fatalf("linked options or types missing: %+v %v", parsed, err)
	}
	if _, err := eng.Parse(strings.Replace(source, "google.api.http", "google.api.invented", 1)); err == nil {
		t.Fatal("accepted an unknown annotation")
	}
}

func TestBundleBoundsRepeatedImportedFieldExpansion(t *testing.T) {
	var root strings.Builder
	root.WriteString(`syntax="proto3"; import "leaf.proto"; message Empty {} message Page {`)
	for i := 1; i <= 129; i++ {
		fmt.Fprintf(&root, "Leaf row%d=%d;\n", i, i)
	}
	root.WriteString(`} service Read { rpc List(Empty) returns (Page); }`)
	var leaf strings.Builder
	leaf.WriteString(`syntax="proto3"; message Leaf {`)
	for i := 1; i <= 256; i++ {
		fmt.Fprintf(&leaf, "string %s%d=%d;\n", strings.Repeat("a", 512), i, i)
	}
	leaf.WriteString("}")
	raw := mustBundle(t, root.String(), map[string]string{"leaf.proto": leaf.String()})
	if _, err := grpcengine.New().Parse(raw); err == nil || !strings.Contains(err.Error(), "exceeds 16 MiB") {
		t.Fatalf("field path byte budget: %v", err)
	}
}

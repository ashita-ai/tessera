package discovery_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestImportedProtoProjectsRemainIndependent(t *testing.T) {
	root := t.TempDir()
	write := func(path, content string) { mustWriteFile(t, filepath.Join(root, path), content) }
	write("compose.yaml", "services:\n  ledger: {build: ./ledger}\n  alerts: {build: ./alerts}\n")
	write("api/types.proto", `syntax="proto3"; package billing; message Record { string total=1; }`)
	write("api/shared.proto", `syntax="proto3"; package billing;
import "types.proto";
message Key { string id=1; }
service Ledger { rpc Open(Key) returns (Record); }
service Alerts { rpc Subscribe(Record) returns (stream Record); }`)
	write("storage/log.proto", `syntax="proto3"; import "absent.proto"; message Local { External x=1; }`)
	got, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Specs) != 2 || len(got.ImplementationFindings) != 1 || got.ImplementationFindings[0].Code != "INVALID_PROTOBUF" || !strings.Contains(got.ImplementationFindings[0].Message, "absent.proto") {
		t.Fatalf("unexpected specs or diagnostics: %+v %+v", got.Specs, got.ImplementationFindings)
	}
	owners := map[string]bool{}
	for _, sp := range got.Specs {
		owners[sp.ServiceName] = true
		parsed, err := grpcengine.New().Parse(sp.Content)
		if err != nil || len(parsed.Operations) != 1 || !slices.Contains(parsed.Operations[0].ResponseFields, "total") {
			t.Fatalf("unexpected projection %+v %v", parsed, err)
		}
		_, _, imports, err := grpcengine.DecodeBundle(sp.Content)
		if err != nil || len(imports) != 1 || imports["types.proto"] == "" {
			t.Fatalf("unexpected imports %v (%v)", imports, err)
		}
	}
	if !owners["ledger"] || !owners["alerts"] {
		t.Fatalf("wrong owners: %v", owners)
	}
	_, _, syncer, _ := setupDiscoveryTest(t)
	for _, published := range []int{2, 0} {
		got, err := syncer.ScanAndImportDir(t.Context(), root, "", true)
		if err != nil || len(got.Report.Errors) > 0 || got.Report.ContractsPublished != published || got.Report.ChangeSetsCreated != 0 {
			t.Fatalf("expected %d publications: %+v, %v", published, got, err)
		}
	}
}

func TestExplicitProtoRootRetainsImportsAndMessageContracts(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "api.proto"), `syntax="proto3"; import "shared.proto"; service Gate { rpc Get(Item) returns (Item); }`)
	mustWriteFile(t, filepath.Join(root, "shared.proto"), `syntax="proto3"; message Item { string id=1; }`)
	mustWriteFile(t, filepath.Join(root, "tessera.yaml"), `service: gate
interfaces:
  - {name: public, protocol: grpc, spec: api.proto}
  - {name: events, protocol: grpc, spec: shared.proto}
`)
	for _, paths := range [][]string{nil, {"api.proto"}} {
		got, err := discovery.AutoDetect(root, paths)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Specs) != 2-len(paths) {
			t.Fatalf("wrong explicit contracts: %+v", got.Specs)
		}
		for _, sp := range got.Specs {
			if _, err := grpcengine.New().Parse(sp.Content); err != nil {
				t.Fatalf("declared %s: %v", sp.InterfaceName, err)
			}
		}
	}
}

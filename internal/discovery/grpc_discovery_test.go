package discovery_test

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

const sharedGRPC = `syntax = "proto3";
package reports.v1;
import "google/protobuf/timestamp.proto";
option go_package = "example.org/reports";

service LedgerService {
    rpc Read (Report.Key) returns (stream Report);
    rpc Archive (Report.Key) returns (Receipt);
    rpc List (Report.Key) returns (Report);
}
service AlertCenterService {
    rpc Notify (Alert) returns (Receipt);
    rpc Cancel (Alert) returns (Receipt);
}
service UnassignedService {
    rpc Fetch (Receipt) returns (Receipt);
}

message Receipt { string id = 1; }
message Report {
    message Key { string name = 1; }
    map<string, Entry> entries = 1;
    Report previous = 2;
    google.protobuf.Timestamp created = 3;
}
enum State { OPEN = 0; CLOSED = 1; }
message Entry { State state = 1; }
message Alert { string text = 1; }
`

func grpcRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, src string) { mustWriteFile(t, filepath.Join(root, rel), src) }
	write("compose.yaml", `services:
  ledger: {build: .}
  alert-center: {build: .}
  gateway: {build: .}
  reporter: {build: .}
  notifier: {build: .}
  monitor: {build: .}
`)
	write("proto/shared.proto", sharedGRPC)
	write("proto/checks.proto", `syntax="proto3"; package grpc.health.v1;
message Probe {} service Health { rpc Check(Probe) returns (Probe); }`)
	write("src/ledger/vendor-copy/shared.proto", strings.Replace(sharedGRPC, `option go_package = "example.org/reports";`, "", 1))
	write("src/gateway/main.go", `package gateway
type gateway struct{ ledger pb.LedgerServiceClient }
func (g *gateway) open() {
    g.ledger.Read(ctx, req)
    pb.NewAlertCenterServiceClient(conn).
        Notify(ctx, req)
    c := pb.NewLedgerServiceClient(conn)
    c.Archive(ctx, req)
    pb.NewUnassignedServiceClient(conn).Fetch(ctx, req)
    pb.NewLedgerServiceClient(conn)
    // c.List(ctx, req)
    _ = "pb.NewAlertCenterServiceClient(conn).Cancel(ctx, req)"
}
func unrelated(c *Cache) { c.List(ctx, req) }
`)
	write("src/gateway/gen.pb.go", `package gateway
func generated() { pb.NewLedgerServiceClient(conn).List(ctx, req) }`)
	write("src/gateway/mock_test.go", `package gateway
func test() { pb.NewLedgerServiceClient(conn).List(ctx, req) }`)
	write("src/reporter/client.ts", `const client = new LedgerServiceClient(address, credentials);
client.list({token: "do-not-copy"});
client.unknownMethod();
adapter.client.archive();
const text = "client.read()";
// client.archive();
`)
	write("src/reporter/reassigned.ts", `let cl = new LedgerServiceClient(address);
cl = localCache;
cl.archive();`)
	write("src/reporter/generated/api.ts", `const cl = new LedgerServiceClient(address); cl.read();`)
	write("src/notifier/main.py", `def run():
    stub.Cancel(payload)
    # stub.Notify(payload)
    """stub.Notify(payload)"""
stub = generated.AlertCenterServiceStub(channel)
`)
	write("src/monitor/build.gradle", "")
	write("src/monitor/MonitorTest.java", `class MonitorTest { LedgerServiceBlockingStub client; void run() {client.archive(request);} }`)
	write("src/monitor/src/main/java/Monitor.java", `class Monitor {
  private final LedgerServiceBlockingStub ledger;
  void refresh() {
    ledger.withDeadlineAfter(1, TimeUnit.SECONDS)
        .read(request);
  }
}`)
	return root
}

func TestGRPCSharedContractsAndCallers(t *testing.T) {
	root := grpcRepo(t)
	scan, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Specs) != 3 {
		t.Fatalf("expected one contract per declared service: %+v", scan.Specs)
	}
	byService := map[string]string{}
	for _, spec := range scan.Specs {
		if spec.RelPath != "proto/shared.proto" {
			t.Fatalf("selected a nested copy: %+v", spec)
		}
		parsed, err := grpcengine.New().Parse(spec.Content)
		if err != nil {
			t.Fatal(err)
		}
		var operations []string
		for _, op := range parsed.Operations {
			operations = append(operations, op.Key)
		}
		byService[spec.ServiceName] = strings.Join(operations, ",")
		if spec.ServiceName == "ledger" {
			if strings.Contains(spec.Content, "message Alert") || !strings.Contains(spec.Content, "enum State") ||
				!strings.Contains(spec.Content, "message Entry") || !strings.Contains(spec.Content, "stream Report") {
				t.Fatalf("projection lost reachable types or leaked another service: %s", spec.Content)
			}
		}
	}
	if byService["ledger"] != "reports.v1.LedgerService/Archive,reports.v1.LedgerService/List,reports.v1.LedgerService/Read" ||
		byService["alert-center"] != "reports.v1.AlertCenterService/Cancel,reports.v1.AlertCenterService/Notify" {
		t.Fatalf("incorrect operation ownership: %+v", byService)
	}
	if !slices.ContainsFunc(scan.Services, func(s domain.DiscoveredService) bool {
		return s.Source == "protobuf:contract-only" && byService[s.Name] == "reports.v1.UnassignedService/Fetch"
	}) {
		t.Fatal("unassigned declaration was dropped or given a deployment")
	}
	want := map[string]string{
		"gateway→ledger reports.v1.LedgerService/Read":               "src/gateway/main.go:4",
		"gateway→ledger reports.v1.LedgerService/Archive":            "src/gateway/main.go:8",
		"gateway→alert-center reports.v1.AlertCenterService/Notify":  "src/gateway/main.go:6",
		"reporter→ledger reports.v1.LedgerService/List":              "src/reporter/client.ts:2",
		"notifier→alert-center reports.v1.AlertCenterService/Cancel": "src/notifier/main.py:2",
		"monitor→ledger reports.v1.LedgerService/Read":               "src/monitor/src/main/java/Monitor.java:5",
	}
	got := map[string]string{}
	for _, dep := range scan.Dependencies {
		if dep.Source == "code:grpc" {
			got[dep.Consumer+"→"+dep.Producer+" "+dep.OperationKey] = dep.Evidence
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("actual gRPC calls: %+v, want %+v", got, want)
	}
}

func TestGRPCSharedContractsImport(t *testing.T) {
	root := grpcRepo(t)
	store, _, syncer, team := setupDiscoveryTest(t)
	imported, err := syncer.ScanAndImport(t.Context(), root, team.ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Report.Errors) > 0 || imported.Report.ContractsPublished != 3 {
		t.Fatalf("shared contracts failed to import: %+v", imported.Report)
	}
	ledger, err := store.GetServiceByName(t.Context(), "ledger", "production")
	if err != nil {
		t.Fatal(err)
	}
	interfaces, err := store.ListInterfacesByService(t.Context(), ledger.ID)
	if err != nil || len(interfaces) != 1 {
		t.Fatalf("interfaces: %+v %v", interfaces, err)
	}
	active, err := store.GetActiveContract(t.Context(), interfaces[0].ID)
	if err != nil || strings.Contains(active.RawSpec, "AlertCenterService") {
		t.Fatalf("unexpected baseline: %+v %v", active, err)
	}
	deps, err := store.ListDependencies(t.Context(), "", ledger.ID)
	if err != nil || !slices.ContainsFunc(deps, func(d domain.ServiceDependency) bool {
		return d.OperationKey == "reports.v1.LedgerService/Read" && d.Source == domain.SourceStatic
	}) {
		t.Fatalf("missing canonical dependency: %+v %v", deps, err)
	}
}

func TestGRPCNamesAndClientBindingsMustBeUnambiguous(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) { mustWriteFile(t, filepath.Join(root, rel), src) }
	write("compose.yaml", `services:
  reader: {build: ./reader}
  shelf: {build: ./shelf}
  shelf-service: {build: ./other}
  card: {build: ./card}
`)
	const contract = `syntax="proto3"; package library;
message Query {}
service ShelfService { rpc Read(Query) returns (Query); }
service CardService { rpc Read(Query) returns (Query); }
`
	write("proto/shared.proto", contract)
	write("proto/card.proto", `syntax="proto3"; package other;
message Query {}
service CardService { rpc Read(Query) returns (Query); }`)
	write("reader/main.go", `package reader
func query() {
  pb.NewShelfServiceClient(conn).Read(ctx, req)
  pb.NewCardServiceClient(conn).Read(ctx, req)
}
`)
	scan, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Specs) != 3 {
		t.Fatalf("lost distinct declarations: %+v", scan.Specs)
	}
	for _, spec := range scan.Specs {
		if spec.ServiceName == "shelf" || spec.ServiceName == "shelf-service" {
			t.Errorf("guessed a deployment for an ambiguous RPC: %+v", spec)
		}
	}
	for _, dep := range scan.Dependencies {
		if dep.Source == "code:grpc" {
			t.Errorf("guessed a target for an ambiguous client: %+v", dep)
		}
	}
}

func TestGRPCManifestScopeAndInvalidInputs(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) { mustWriteFile(t, filepath.Join(root, rel), src) }
	write("tessera.yaml", `service: explicit
interfaces:
  - name: reports
    protocol: grpc
    spec: proto/shared.proto
`)
	write("proto/shared.proto", sharedGRPC)
	write("other/missing.proto", `syntax = "proto3"; import "missing.proto"; service Invalid { rpc Send(In) returns (Out); }`)
	scan, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil || len(scan.Specs) != 2 {
		t.Fatalf("missing invalid or declared input: %+v, %v", scan, err)
	}
	for _, sp := range scan.Specs {
		if sp.RelPath == "proto/shared.proto" {
			if sp.ServiceName != "explicit" || sp.InterfaceName != "reports" || sp.Content != sharedGRPC {
				t.Fatalf("overrode declared ownership: %+v", sp)
			}
		} else if _, err := grpcengine.New().Parse(sp.Content); err == nil {
			t.Fatal("an invalid contract was silently rewritten")
		}
	}
	only, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{SpecPaths: []string{"proto"}})
	if err != nil || len(only.Specs) != 1 || only.Specs[0].InterfaceName != "reports" {
		t.Fatalf("spec allowlist: %+v, %v", only, err)
	}
}

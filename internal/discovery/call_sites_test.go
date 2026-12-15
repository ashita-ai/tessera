package discovery_test

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestHTTPCallSitesRetainLocationsWithoutDuplicatingEdges(t *testing.T) {
	scan := markerApps(t, map[string]string{
		"swagger.yaml":              rootDocument,
		"services/catalog/index.js": projectHandlers,
		"services/web/create.ts": `fetch("http://catalog/api/v2/books/7"); fetch("http://catalog/books/7")
fetch("http://catalog/api/v2/books/8"); fetch("http://catalog/api/v2/books")`,
		"services/web/status.ts": `fetch("http://catalog/api/v2/books/9?key=private")`,
	})
	site := func(operation, location string) domain.InferredDepInfo {
		return domain.InferredDepInfo{Consumer: "web", Producer: "catalog", OperationKey: operation,
			Source: "code:http", Evidence: "services/web/" + location}
	}
	const item = "GET /books/{isbn}"
	want := []domain.InferredDepInfo{
		site("GET /books", "create.ts:2"),
		site(item, "create.ts:1"),
		site(item, "create.ts:2"),
		site(item, "status.ts:1"),
	}
	if !reflect.DeepEqual(scan.CallSites, want) {
		t.Fatalf("expected distinct sites under the canonical operation: %+v", scan.CallSites)
	}
	var edges []domain.InferredDepInfo
	for _, d := range scan.ToScanResponse(false, nil).Dependencies {
		if d.Source == "code:http" && d.OperationKey != "*" {
			edges = append(edges, d)
		}
	}
	if !reflect.DeepEqual(edges, want[:2]) {
		t.Fatalf("expected one edge per operation, with original evidence: %+v", edges)
	}
	removed := discovery.NewRouteIndex(scan).MissingFrom(&discovery.AutoDetectResult{})
	if len(removed) != 2 || !reflect.DeepEqual(removed[1].Callers, want[1:]) {
		t.Fatalf("review omitted sites or included callers from another operation: %+v", removed)
	}
}

func TestGRPCCallSitesRetainLocationsWithoutDuplicatingEdges(t *testing.T) {
	root := grpcRepo(t)
	mustWriteFile(t, filepath.Join(root, "src/reporter/status.ts"), `const status = new LedgerServiceClient(address, credentials);
status.list({}); status.list({});`)
	scan, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reporterSites := func(deps []domain.InferredDepInfo) []string {
		var sites []string
		for _, d := range deps {
			if d.Consumer == "reporter" && d.Source == "code:grpc" && d.OperationKey == "reports.v1.LedgerService/List" {
				sites = append(sites, d.Evidence)
			}
		}
		return sites
	}
	want := []string{"src/reporter/client.ts:2", "src/reporter/status.ts:2"}
	if got := reporterSites(scan.CallSites); !reflect.DeepEqual(got, want) {
		t.Fatalf("expected both gRPC call sites: %v", got)
	}
	if got := reporterSites(scan.Dependencies); !reflect.DeepEqual(got, want[:1]) {
		t.Fatalf("expected a single original gRPC edge: %v", got)
	}
}

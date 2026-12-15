package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestExploreLocalMap(t *testing.T) {
	for _, source := range []string{"repository", "workspace", "kubernetes"} {
		t.Run(source, func(t *testing.T) {
			if source != "workspace" {
				t.Chdir(t.TempDir())
			}
			t.Setenv("TESSERA_HTTP_ADDR", "bad-address")
			t.Setenv("DATABASE_URL", "sqlite://./must-not-exist.db")
			t.Setenv("TESSERA_OTLP_GRPC_ADDR", "invalid")
			cmd := NewRootCmd()
			args := []string{"explore"}
			const deployment = `apiVersion: v1
kind: Service
metadata: {name: app-public}
spec: {selector: {app: store}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: app}
spec:
  template:
    metadata: {labels: {app: store}}
    spec:
      containers:
      - env: [{name: CACHE_HOST, value: cache}]
---
`
			if source == "repository" {
				err := os.WriteFile("compose.yaml", []byte("services:\n  app: {image: app, depends_on: [cache]}\n  cache: {image: 'redis:7'}\n"), 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile("app.yaml", []byte(deployment), 0600); err != nil {
					t.Fatal(err)
				}
			} else if source == "workspace" {
				args = append(args, workspaceFixture(t)...)
			} else {
				args = append(args, "--k8s", "-", "-n", "shop")
				cmd.SetIn(strings.NewReader(deployment + `kind: StatefulSet
metadata: {name: cache}
---
kind: Secret
data: {token: private-test-value}
`))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			reader, writer := io.Pipe()
			defer reader.Close()
			cmd.SetOut(writer)
			cmd.SetArgs(args)
			done := make(chan error, 1)
			go func() {
				err := cmd.ExecuteContext(ctx)
				writer.CloseWithError(err)
				done <- err
			}()
			var first, url string
			if _, err := fmt.Fscan(reader, &first, &url); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			drained := make(chan struct{})
			go func() { defer close(drained); _, _ = io.Copy(&output, reader) }()
			if first != "Open" || !strings.HasPrefix(url, "http://127.0.0.1:") {
				t.Fatalf("wrong address %q", url)
			}
			get := func(path, origin string, want int) []byte {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, "GET", url+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if origin != "" {
					req.Header.Set("Origin", origin)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				data, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != want || bytes.Contains(data, []byte("private-test-value")) {
					t.Fatalf("response %s: %v %d", path, err, res.StatusCode)
				}
				return data
			}
			var health struct {
				Explore *config.ExploreInfo `json:"explore"`
			}
			if err := json.Unmarshal(get("healthz", "", 200), &health); err != nil {
				t.Fatal(err)
			}
			if info := health.Explore; info == nil || info.Source != source || info.Services != 2 || info.Dependencies != 1 || info.Name == "" || filepath.IsAbs(info.Name) {
				t.Fatalf("unexpected summary: %+v", info)
			}
			get("api/v1/services", "https://other.example", http.StatusForbidden)
			const scanPath = "api/v1/explore/scan"
			get(scanPath, "https://other.example", http.StatusForbidden)
			if source == "workspace" {
				info := health.Explore
				if strings.Join(info.Inputs, ",") != "storefront,catalog.yaml" || info.ReviewBase != "" {
					t.Fatalf("workspace must expose only basenames and omit Git review: %+v", info)
				}
				if err := os.Remove("specs/catalog.yaml"); err != nil {
					t.Fatal(err)
				}
				scan := checkWorkspace(t, get(scanPath, "", 200))
				if spec := scan.Specs[0]; spec.InterfaceID == "" || len(spec.OperationKeys) != 1 || spec.OperationKeys[0] != "GET /books" {
					t.Fatalf("missing imported API map: %+v", spec)
				}
				if !scan.Imported || scan.Report == nil || len(scan.Report.ServicesDiscovered) != 2 {
					t.Fatalf("unexpected workspace import: %+v", scan)
				}
			} else if source == "repository" {
				// Changing the original checkout must not trigger another scan.
				if err := os.Remove("compose.yaml"); err != nil {
					t.Fatal(err)
				}
				var scan domain.ScanResponse
				if err := json.Unmarshal(get(scanPath, strings.TrimSuffix(url, "/"), 200), &scan); err != nil {
					t.Fatal(err)
				}
				if scan.Path != health.Explore.Name || !scan.Imported || len(scan.Services) != 2 || len(scan.Dependencies) == 0 {
					t.Fatalf("missing startup snapshot: %+v", scan)
				}
			} else {
				get(scanPath, "", http.StatusNotFound)
			}
			if data := get("api/v1/dependencies", strings.TrimSuffix(url, "/"), 200); !bytes.Contains(data, []byte("consumer_service_id")) {
				t.Fatalf("missing local edge: %s", data)
			}
			if data := get("api/v1/topology", "", 200); source == "workspace" {
				if !bytes.Contains(data, []byte("storefront")) || !bytes.Contains(data, []byte("catalog")) {
					t.Fatalf("missing workspace topology: %s", data)
				}
			} else if !bytes.Contains(data, []byte(`"service_aliases":["app-public"]`)) {
				t.Fatalf("missing Service alias in graph: %s", data)
			}
			get("", "", 200)
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			<-drained
			if !strings.Contains(output.String(), "Ctrl+C") || !strings.Contains(output.String(), "map --server") {
				t.Fatalf("missing next steps: %s", output.String())
			}
			if _, err := os.Stat("must-not-exist.db"); !os.IsNotExist(err) {
				t.Fatalf("used configured database: %v", err)
			}
		})
	}
}

func TestExploreRequiresLocalInput(t *testing.T) {
	for _, args := range [][]string{{"https://example.invalid/app.git"}, {"--k8s", "example.yaml", "."}, {"-n", "test"}, {"--port", "65536"}} {
		if _, err := runCLI(t, append([]string{"explore"}, args...)...); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
}

func TestExploreSnapshotUsesRelativeEvidence(t *testing.T) {
	scan := &domain.ScanResponse{
		Path: "/private/project", Imported: true,
		CodeOwners:   map[string]string{"*": "private-owner"},
		Report:       &domain.SyncReport{RepoName: "private-origin", Errors: []string{"private-diagnostic"}, ServicesDiscovered: []string{"books"}},
		RouteMatches: []domain.RouteMatch{{ServiceName: "books", Operation: "GET /books", Route: "GET /books", Location: "api.py:7", SpecPath: "books.yaml"}},
	}
	data, err := exploreSnapshot("project", scan)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("private")) || !bytes.Contains(data, []byte("api.py:7")) || !bytes.Contains(data, []byte(`"services_discovered":["books"]`)) {
		t.Fatalf("unexpected scan snapshot: %s", data)
	}
	if scan.Path != "/private/project" || len(scan.Report.Errors) != 1 {
		t.Fatal("changed the import result")
	}
}

func TestExploreCoverageIsSeparateFromScanWarnings(t *testing.T) {
	info := &config.ExploreInfo{}
	describeExploreCoverage(info, []domain.ImplementationFinding{
		{Code: "UNDOCUMENTED_ROUTE"}, {Code: "CALLED_ROUTE_UNDOCUMENTED"},
	})
	if info.UnmatchedRoutes != 2 || info.CalledUnmatchedRoutes != 1 || len(info.Warnings) > 0 {
		t.Fatalf("unexpected route summary %+v", info)
	}
	info = &config.ExploreInfo{}
	describeExploreCoverage(info, []domain.ImplementationFinding{
		{Code: "INVALID_OPENAPI", Message: "private diagnostic"}, {Code: "CALLED_ROUTE_UNDOCUMENTED"},
	})
	if len(info.Warnings) != 1 || !strings.HasSuffix(info.Warnings[0], "· 1") {
		t.Fatalf("lost diagnostic or disclosed details %+v", info)
	}
}

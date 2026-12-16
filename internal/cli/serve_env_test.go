package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func parseServeStartForTest(t *testing.T, args ...string) (serverStart, error) {
	t.Helper()
	cmd := newServeCmd()
	if err := cmd.ParseFlags(args); err != nil {
		return serverStart{}, err
	}
	if err := cmd.ValidateFlagGroups(); err != nil {
		return serverStart{}, err
	}
	scanTargets, err := cmd.Flags().GetStringSlice("scan")
	if err != nil {
		t.Fatal(err)
	}
	workspaceFile, err := cmd.Flags().GetString("workspace")
	if err != nil {
		t.Fatal(err)
	}
	seedDemo, err := cmd.Flags().GetBool("seed-demo")
	if err != nil {
		t.Fatal(err)
	}
	return resolveServeStart(cmd, scanTargets, workspaceFile, seedDemo)
}

func TestServeStartupEnvFallbacks(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)

	t.Run("TESSERA_SCAN", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "/workspace/repo")
		t.Setenv("TESSERA_WORKSPACE", "")
		t.Setenv("TESSERA_SEED_DEMO", "")
		start, err := parseServeStartForTest(t)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(start.scanTargets, []string{"/workspace/repo"}) || len(start.workspace) != 0 || start.seedDemo {
			t.Fatalf("unexpected start: %+v", start)
		}
	})

	t.Run("TESSERA_SCAN comma separated and repeatable flag", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "/workspace/repo-a, /workspace/repo-b ")
		t.Setenv("TESSERA_WORKSPACE", "")
		t.Setenv("TESSERA_SEED_DEMO", "")
		start, err := parseServeStartForTest(t)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(start.scanTargets, []string{"/workspace/repo-a", "/workspace/repo-b"}) {
			t.Fatalf("unexpected env scan targets: %+v", start.scanTargets)
		}

		start, err = parseServeStartForTest(t, "--scan", "/first", "--scan", "/second")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(start.scanTargets, []string{"/first", "/second"}) {
			t.Fatalf("unexpected flag scan targets: %+v", start.scanTargets)
		}
	})

	t.Run("TESSERA_WORKSPACE", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "")
		t.Setenv("TESSERA_WORKSPACE", wsFile)
		t.Setenv("TESSERA_SEED_DEMO", "")
		start, err := parseServeStartForTest(t)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(start.scanTargets) != 0 || len(start.workspace) != 4 || start.seedDemo {
			t.Fatalf("unexpected start: %+v", start)
		}
	})

	t.Run("workspace flag", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "")
		t.Setenv("TESSERA_WORKSPACE", "")
		t.Setenv("TESSERA_SEED_DEMO", "")
		start, err := parseServeStartForTest(t, "--workspace", wsFile)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(start.scanTargets) != 0 || len(start.workspace) != 4 || start.seedDemo {
			t.Fatalf("unexpected start: %+v", start)
		}
	})

	t.Run("TESSERA_SEED_DEMO true and false", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "")
		t.Setenv("TESSERA_WORKSPACE", "")
		t.Setenv("TESSERA_SEED_DEMO", "true")
		start, err := parseServeStartForTest(t)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !start.seedDemo {
			t.Fatalf("expected seedDemo=true, got %+v", start)
		}

		// Explicit --seed-demo=false overrides TESSERA_SEED_DEMO=true.
		start, err = parseServeStartForTest(t, "--seed-demo=false")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if start.seedDemo {
			t.Fatalf("expected --seed-demo=false to override env, got %+v", start)
		}

		// TESSERA_SEED_DEMO=false allows TESSERA_SCAN.
		t.Setenv("TESSERA_SEED_DEMO", "false")
		t.Setenv("TESSERA_SCAN", "/workspace/repo")
		start, err = parseServeStartForTest(t)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(start.scanTargets, []string{"/workspace/repo"}) || start.seedDemo {
			t.Fatalf("unexpected start: %+v", start)
		}
	})

	t.Run("invalid TESSERA_SEED_DEMO", func(t *testing.T) {
		t.Setenv("TESSERA_SCAN", "")
		t.Setenv("TESSERA_WORKSPACE", "")
		t.Setenv("TESSERA_SEED_DEMO", "not-a-bool")
		if _, err := parseServeStartForTest(t); err == nil || !strings.Contains(err.Error(), "TESSERA_SEED_DEMO") {
			t.Fatalf("expected TESSERA_SEED_DEMO parse error, got %v", err)
		}
	})
}

func TestServeStartupMutualExclusivity(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)

	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{
			name: "env scan + env workspace",
			env:  map[string]string{"TESSERA_SCAN": "/repo", "TESSERA_WORKSPACE": wsFile},
		},
		{
			name: "env scan + env seed-demo",
			env:  map[string]string{"TESSERA_SCAN": "/repo", "TESSERA_SEED_DEMO": "true"},
		},
		{
			name: "env workspace + env seed-demo",
			env:  map[string]string{"TESSERA_WORKSPACE": wsFile, "TESSERA_SEED_DEMO": "1"},
		},
		{
			name: "flag scan + env seed-demo",
			env:  map[string]string{"TESSERA_SEED_DEMO": "true"},
			args: []string{"--scan", "/repo"},
		},
		{
			name: "flag workspace + env scan",
			env:  map[string]string{"TESSERA_SCAN": "/repo"},
			args: []string{"--workspace", wsFile},
		},
		{
			name: "flag seed-demo + env workspace",
			env:  map[string]string{"TESSERA_WORKSPACE": wsFile},
			args: []string{"--seed-demo"},
		},
		{
			name: "flag scan + flag workspace",
			args: []string{"--scan", "/repo", "--workspace", wsFile},
		},
		{
			name: "flag workspace + flag seed-demo",
			args: []string{"--workspace", wsFile, "--seed-demo"},
		},
		{
			name: "flag scan + flag seed-demo",
			args: []string{"--scan", "/repo", "--seed-demo"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TESSERA_SCAN", "")
			t.Setenv("TESSERA_WORKSPACE", "")
			t.Setenv("TESSERA_SEED_DEMO", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := parseServeStartForTest(t, tc.args...)
			if err == nil {
				t.Fatalf("expected mutual exclusivity error for %s", tc.name)
			}
		})
	}
}

func TestServeWorkspaceImportsIntoPersistentSQLite(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)
	dbPath := filepath.Join(t.TempDir(), "serve-workspace.db")

	t.Setenv("TESSERA_SCAN", "")
	t.Setenv("TESSERA_WORKSPACE", wsFile)
	t.Setenv("TESSERA_SEED_DEMO", "")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		cmd := NewRootCmd()
		cmd.SetArgs([]string{
			"serve",
			"--addr", "127.0.0.1:0",
			"--otlp-grpc", "off",
			"--db", "sqlite://" + dbPath,
		})
		cmd.SetOut(pw)
		cmd.SetErr(io.Discard)
		err := cmd.ExecuteContext(ctx)
		_ = pw.Close()
		errCh <- err
	}()

	var baseURL string
	scanner := bufio.NewScanner(pr)
	for scanner.Scan() {
		line := scanner.Text()
		if _, rest, ok := strings.Cut(line, "Open http://"); ok {
			if hostPort, _, ok := strings.Cut(rest, "/"); ok {
				baseURL = "http://" + hostPort
				break
			}
		}
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()

	if baseURL == "" {
		cancel()
		t.Fatalf("server exited without printing URL: %v", <-errCh)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseURL + "/api/v1/services")
	if err != nil {
		cancel()
		<-errCh
		t.Fatalf("GET /api/v1/services failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		<-errCh
		t.Fatalf("GET /api/v1/services status = %d", resp.StatusCode)
	}
	var body struct {
		Services []struct {
			Name string `json:"name"`
		} `json:"services"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		cancel()
		<-errCh
		t.Fatalf("decode services: %v", err)
	}
	seen := map[string]bool{}
	for _, s := range body.Services {
		seen[s.Name] = true
	}
	for _, want := range []string{"catalog", "storefront", "team-a-api", "team-b-api"} {
		if !seen[want] {
			cancel()
			<-errCh
			t.Fatalf("expected service %q in persistent store, got %+v", want, body.Services)
		}
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve shutdown error: %v", err)
	}
}

func TestServeRepeatableScanRelinksMultiRepo(t *testing.T) {
	root := t.TempDir()
	consumerRepo := filepath.Join(root, "checkout")
	producerRepo := filepath.Join(root, "orders")
	if err := os.MkdirAll(consumerRepo, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(producerRepo, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(consumerRepo, "client.ts"), []byte("fetch(base + '/v1/orders/' + id)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(producerRepo, "openapi.yaml"), []byte(`openapi: 3.0.3
info:
  title: Orders API
  version: "1.0.0"
servers:
  - url: https://api.orders.example/v1
paths:
  /orders/{id}:
    get:
      responses:
        "200":
          description: ok
`), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "serve-multi-scan.db")
	t.Setenv("TESSERA_SCAN", "")
	t.Setenv("TESSERA_WORKSPACE", "")
	t.Setenv("TESSERA_SEED_DEMO", "")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		cmd := NewRootCmd()
		cmd.SetArgs([]string{
			"serve",
			"--addr", "127.0.0.1:0",
			"--otlp-grpc", "off",
			"--db", "sqlite://" + dbPath,
			"--scan", consumerRepo,
			"--scan", producerRepo,
		})
		cmd.SetOut(pw)
		cmd.SetErr(io.Discard)
		err := cmd.ExecuteContext(ctx)
		_ = pw.Close()
		errCh <- err
	}()

	var baseURL string
	scanner := bufio.NewScanner(pr)
	for scanner.Scan() {
		line := scanner.Text()
		if _, rest, ok := strings.Cut(line, "Open http://"); ok {
			if hostPort, _, ok := strings.Cut(rest, "/"); ok {
				baseURL = "http://" + hostPort
				break
			}
		}
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()

	if baseURL == "" {
		cancel()
		t.Fatalf("server exited without printing URL: %v", <-errCh)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseURL + "/api/v1/topology")
	if err != nil {
		cancel()
		<-errCh
		t.Fatalf("GET /api/v1/topology failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		<-errCh
		t.Fatalf("GET /api/v1/topology status = %d", resp.StatusCode)
	}
	var graph struct {
		Nodes []struct {
			Name    string `json:"name"`
			RepoURL string `json:"repo_url"`
		} `json:"nodes"`
		Edges []struct {
			ConsumerName string `json:"consumer_name"`
			ProducerName string `json:"producer_name"`
			CrossRepo    bool   `json:"cross_repo"`
			Operations   []struct {
				OperationKey string `json:"operation_key"`
				CallSite     string `json:"call_site"`
			} `json:"operations"`
		} `json:"edges"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&graph); err != nil {
		cancel()
		<-errCh
		t.Fatalf("decode topology: %v", err)
	}
	nodeRepos := map[string]string{}
	for _, node := range graph.Nodes {
		nodeRepos[node.Name] = node.RepoURL
	}
	if nodeRepos["checkout"] == "" || nodeRepos["orders"] == "" || nodeRepos["checkout"] == nodeRepos["orders"] {
		cancel()
		<-errCh
		t.Fatalf("expected distinct non-empty repo_url on local --scan nodes, got %+v", nodeRepos)
	}
	linked := false
	for _, edge := range graph.Edges {
		if edge.ConsumerName == "checkout" && edge.ProducerName == "orders" {
			if !edge.CrossRepo {
				cancel()
				<-errCh
				t.Fatalf("expected cross_repo=true on checkout -> orders edge, got %+v", edge)
			}
			for _, op := range edge.Operations {
				if op.OperationKey == "GET /orders/{id}" && op.CallSite == "client.ts:1" {
					linked = true
				}
			}
		}
	}
	if !linked {
		cancel()
		<-errCh
		t.Fatalf("expected relinked checkout -> orders GET /orders/{id} edge, got %+v", graph.Edges)
	}

	// Also verify POST /api/v1/discover/relink endpoint works.
	relinkResp, err := client.Post(baseURL+"/api/v1/discover/relink", "application/json", nil)
	if err != nil {
		cancel()
		<-errCh
		t.Fatalf("POST /api/v1/discover/relink failed: %v", err)
	}
	defer relinkResp.Body.Close()
	if relinkResp.StatusCode != http.StatusOK {
		cancel()
		<-errCh
		t.Fatalf("POST /api/v1/discover/relink status = %d", relinkResp.StatusCode)
	}
	var report struct {
		OriginsProcessed     int `json:"origins_processed"`
		CrossRepoEdgesLinked int `json:"cross_repo_edges_linked"`
		ServicesIndexed      int `json:"services_indexed"`
	}
	if err := json.NewDecoder(relinkResp.Body).Decode(&report); err != nil {
		cancel()
		<-errCh
		t.Fatalf("decode relink report: %v", err)
	}
	if report.OriginsProcessed < 1 || report.CrossRepoEdgesLinked < 1 || report.ServicesIndexed < 2 {
		cancel()
		<-errCh
		t.Fatalf("unexpected relink report: %+v", report)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve shutdown error: %v", err)
	}
}

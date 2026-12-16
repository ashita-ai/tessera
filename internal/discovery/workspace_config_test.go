package discovery_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestLoadWorkspaceConfigSiblingPathsAndMountAliases(t *testing.T) {
	root := t.TempDir()
	wsDir := filepath.Join(root, "workspace")
	teamA := filepath.Join(root, "team-a", "api")
	teamB := filepath.Join(root, "team-b", "api")
	specFile := filepath.Join(root, "specs", "openapi.yaml")

	mustWriteFile(t, filepath.Join(wsDir, "web", "client.ts"), "fetch('http://catalog/books/123')\n")
	mustWriteFile(t, filepath.Join(teamA, "server.ts"), "app.get('/alpha', handler)\n")
	mustWriteFile(t, filepath.Join(teamB, "server.ts"), "app.get('/beta', handler)\n")
	mustWriteFile(t, specFile, workspaceBooks)

	cfgPath := filepath.Join(wsDir, discovery.WorkspaceFilename)
	mustWriteFile(t, cfgPath, `version: 1
name: Bookshop Multi-Repo
inputs:
  - path: ./web
  - path: ../team-a/api
    name: team-a-api
  - path: ../team-b/api
    name: team-b-api
  - path: ../specs/openapi.yaml
    name: catalog
`)

	cfg, inputs, err := discovery.LoadWorkspaceConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadWorkspaceConfig failed: %v", err)
	}
	if cfg.Version != 1 || cfg.Name != "Bookshop Multi-Repo" || len(inputs) != 4 {
		t.Fatalf("unexpected config: %+v, inputs: %+v", cfg, inputs)
	}
	if inputs[0].Name != "" || inputs[1].Name != "team-a-api" || inputs[2].Name != "team-b-api" || inputs[3].Name != "catalog" {
		t.Fatalf("unexpected mount names: %+v", inputs)
	}

	res, err := discovery.AutoDetectWorkspaceInputs(inputs, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatalf("AutoDetectWorkspaceInputs failed: %v", err)
	}
	checkMarkerNames(t, res, "catalog", "team-a-api", "team-b-api", "web")
	if len(res.Specs) != 1 || res.Specs[0].ServiceName != "catalog" || res.Specs[0].RelPath != "catalog/openapi.yaml" {
		t.Fatalf("standalone spec mount alias not honored: %+v", res.Specs)
	}
	foundCall := false
	for _, d := range res.Dependencies {
		if d.Consumer == "web" && d.Producer == "catalog" && d.OperationKey == "GET /books/{isbn}" && d.Evidence == "web/client.ts:1" {
			foundCall = true
		}
	}
	if !foundCall {
		t.Fatalf("expected cross-repo call from web to aliased catalog spec: %+v", res.Dependencies)
	}
	if res.RouteLocations["team-a-api"]["GET /alpha"] != "team-a-api/server.ts:1" {
		t.Fatalf("expected team-a-api route location, got %+v", res.RouteLocations)
	}
	if res.RouteLocations["team-b-api"]["GET /beta"] != "team-b-api/server.ts:1" {
		t.Fatalf("expected team-b-api route location, got %+v", res.RouteLocations)
	}
}

func TestLoadWorkspaceConfigAllowsDotCurrentDir(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "orders")
	mustWriteFile(t, filepath.Join(projDir, "routes.ts"), "app.get('/orders', handler)\n")
	cfgPath := filepath.Join(projDir, discovery.WorkspaceFilename)
	mustWriteFile(t, cfgPath, "version: 1\ninputs:\n  - path: .\n")

	_, inputs, err := discovery.LoadWorkspaceConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadWorkspaceConfig(.) failed: %v", err)
	}
	if len(inputs) != 1 || inputs[0].Path != projDir {
		t.Fatalf("expected resolved %q, got %+v", projDir, inputs)
	}
	res, err := discovery.AutoDetectWorkspaceInputs(inputs, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatalf("AutoDetectWorkspaceInputs(.) failed: %v", err)
	}
	if res.RouteLocations["orders"]["GET /orders"] != "orders/routes.ts:1" {
		t.Fatalf("unexpected routes: %+v", res.RouteLocations)
	}
}

func TestLoadWorkspaceConfigRejectsInvalidConfigs(t *testing.T) {
	root := t.TempDir()
	goodDir := filepath.Join(root, "svc")
	mustWriteFile(t, filepath.Join(goodDir, "routes.ts"), "app.get('/ok', handler)\n")

	// Symlinked config file must be rejected.
	realCfg := filepath.Join(root, "real.yaml")
	mustWriteFile(t, realCfg, "version: 1\ninputs:\n  - path: ./svc\n")
	symCfg := filepath.Join(root, "link.yaml")
	if err := os.Symlink(realCfg, symCfg); err == nil {
		if _, _, err := discovery.LoadWorkspaceConfig(symCfg); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput for symlink config, got %v", err)
		}
	}

	// Directory passed as config file.
	if _, _, err := discovery.LoadWorkspaceConfig(goodDir); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for directory config, got %v", err)
	}

	// Missing config file.
	if _, _, err := discovery.LoadWorkspaceConfig(filepath.Join(root, "missing.yaml")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for missing config, got %v", err)
	}

	// Too many inputs (>64).
	var tooMany strings.Builder
	tooMany.WriteString("version: 1\ninputs:\n")
	for i := 0; i < 65; i++ {
		tooMany.WriteString("  - path: ./svc\n")
	}

	// Oversized (>256 KiB).
	oversized := "version: 1\ninputs:\n  - path: ./svc\n#" + strings.Repeat("a", 256<<10) + "\n"

	cases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"oversized", oversized},
		{"invalid_utf8", "version: 1\ninputs:\n  - path: \xff\xfe\n"},
		{"unknown_field", "version: 1\nextra: true\ninputs:\n  - path: ./svc\n"},
		{"unknown_input_field", "version: 1\ninputs:\n  - path: ./svc\n    unknown: 1\n"},
		{"multi_doc", "version: 1\ninputs:\n  - path: ./svc\n---\nversion: 1\ninputs:\n  - path: ./svc\n"},
		{"version_zero", "version: 0\ninputs:\n  - path: ./svc\n"},
		{"version_two", "version: 2\ninputs:\n  - path: ./svc\n"},
		{"empty_inputs", "version: 1\ninputs: []\n"},
		{"too_many_inputs", tooMany.String()},
		{"invalid_name_slash", "version: 1\nname: bad/name\ninputs:\n  - path: ./svc\n"},
		{"invalid_name_url", "version: 1\nname: https://example.com\ninputs:\n  - path: ./svc\n"},
		{"absolute_path", "version: 1\ninputs:\n  - path: /etc/passwd\n"},
		{"http_url", "version: 1\ninputs:\n  - path: https://github.com/org/repo.git\n"},
		{"git_ssh_url", "version: 1\ninputs:\n  - path: git@github.com:org/repo.git\n"},
		{"unc_path", "version: 1\ninputs:\n  - path: //server/share\n"},
		{"leading_dash", "version: 1\ninputs:\n  - path: -rf\n"},
		{"blank_path", "version: 1\ninputs:\n  - path: \"\"\n"},
		{"padded_path", "version: 1\ninputs:\n  - path: \" ./svc \"\n"},
		{"control_char", "version: 1\ninputs:\n  - path: \"./svc\\x00\"\n"},
		{"backslash", "version: 1\ninputs:\n  - path: \"a\\\\b\"\n"},
		{"colon_drive", "version: 1\ninputs:\n  - path: \"C:/svc\"\n"},
		{"filesystem_root", "version: 1\ninputs:\n  - path: ../../../../../../../../../../../..\n"},
		{"hidden_alias", "version: 1\ninputs:\n  - path: ./svc\n    name: .hidden\n"},
		{"skipdir_alias", "version: 1\ninputs:\n  - path: ./svc\n    name: node_modules\n"},
		{"slash_alias", "version: 1\ninputs:\n  - path: ./svc\n    name: a/b\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(root, tc.name+".yaml")
			mustWriteFile(t, p, tc.body)
			_, _, err := discovery.LoadWorkspaceConfig(p)
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("%s: expected ErrInvalidInput, got %v", tc.name, err)
			}
			if strings.Contains(err.Error(), root) {
				t.Fatalf("%s: error leaked host path %q: %v", tc.name, root, err)
			}
		})
	}
}

func TestOpenWorkspaceInputsRejectsDuplicateAlias(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	mustWriteFile(t, filepath.Join(a, "routes.ts"), "app.get('/a', handler)\n")
	mustWriteFile(t, filepath.Join(b, "routes.ts"), "app.get('/b', handler)\n")

	_, err := discovery.OpenWorkspaceInputs([]discovery.WorkspaceInput{
		{Path: a, Name: "same"},
		{Path: b, Name: "same"},
	})
	if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "duplicate workspace name") {
		t.Fatalf("expected duplicate workspace name error, got %v", err)
	}
}

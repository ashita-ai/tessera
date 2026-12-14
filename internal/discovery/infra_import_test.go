package discovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestKubernetesImportIdentityAndSourceEvidence(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	source := &domain.Service{Name: "app", Environment: "production", Tier: domain.TierStandard, Tags: []string{"existing"}, RuntimeNeeds: &domain.RuntimeNeeds{
		EnvVars: []string{"LOCAL"}, ExposedRoutes: []string{"GET /orders"}, RouteLocations: map[string]string{"GET /orders": "app/main.go:43"},
	}}
	if err := st.CreateService(ctx, source); err != nil {
		t.Fatal(err)
	}
	const manifests = `kind: Deployment
metadata: {name: app, namespace: SPACE}
spec:
  template:
    spec:
      containers:
        - env:
            - {name: DATA_ADDR, value: "db:5432"}
---
kind: StatefulSet
metadata: {name: db, namespace: SPACE}
`
	blue := strings.ReplaceAll(manifests, "SPACE", "blue")
	green := strings.ReplaceAll(manifests, "SPACE", "green")
	for _, raw := range []string{blue, green, blue + "---\n" + green, green, blue} {
		res := kubePreview(t, raw, "")
		report, err := ImportInfrastructure(ctx, st, res)
		if err != nil || len(report.Errors) > 0 || report.DependenciesInferred != len(res.Nodes)/2 {
			t.Fatalf("import: %v, %+v", err, report)
		}
	}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{})
	if err != nil || len(svcs) != 4 {
		t.Fatalf("services: %+v (%v)", svcs, err)
	}
	byID := map[string]domain.Service{}
	for _, s := range svcs {
		byID[s.ID] = s
		if s.Name == "app" && (s.ID != source.ID || !slices.Contains(s.Tags, "existing") || s.RuntimeNeeds == nil || !slices.Equal(s.RuntimeNeeds.EnvVars, []string{"DATA_ADDR", "LOCAL"}) || !slices.Contains(s.RuntimeNeeds.ExposedRoutes, "GET /orders") || s.RuntimeNeeds.RouteLocations["GET /orders"] != "app/main.go:43") {
			t.Fatalf("lost repository evidence: %+v", s)
		}
	}
	deps, err := st.ListDependencies(ctx, "", "")
	if err != nil || len(deps) != 2 {
		t.Fatalf("deps: %+v, %v", deps, err)
	}
	for _, d := range deps {
		c, p := byID[d.ConsumerServiceID], byID[d.ProducerServiceID]
		if !((c.Name == "app" && p.Name == "db") || (c.Name == "app.green" && p.Name == "db.green")) {
			t.Fatalf("crossed namespaces: %s to %s", c.Name, p.Name)
		}
	}
}

type failInfraUpdate struct{ store.Store }

func (f failInfraUpdate) UpdateService(context.Context, *domain.Service) error {
	return errors.New("update failed")
}

func TestInfraImportReportsFailedUpdate(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateService(ctx, &domain.Service{Name: "api", Environment: "production", Tier: domain.TierStandard}); err != nil {
		t.Fatal(err)
	}
	res := kubePreview(t, "kind: Deployment\nmetadata: {name: api}", "")
	report, err := ImportInfrastructure(ctx, failInfraUpdate{st}, res)
	if err != nil || len(report.ServicesDiscovered) != 0 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "update failed") {
		t.Fatalf("failed update counted as successful: %+v, %v", report, err)
	}
}

func TestKubernetesCommandDiagnostics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI uses a POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	fake := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fake(`case "$2" in
  *daemonsets*) echo 'partial private-output'; echo 'Forbidden: daemonsets' >&2; exit 1 ;;
esac
echo 'warning about credentials' >&2
echo '{"items":[{"kind":"Deployment","metadata":{"name":"api","namespace":"shop"}}]}'`)
	got, err := DiscoverKubernetes(t.Context(), nil, "example", "shop", false)
	if err != nil || len(got.Nodes) != 1 || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "DaemonSets") {
		t.Fatalf("fallback: %+v %v", got, err)
	}
	if _, err := DiscoverKubernetes(t.Context(), nil, "example", "shop", true); err == nil || !strings.Contains(err.Error(), "partial map") {
		t.Fatalf("partial scan could overwrite imported identities: %v", err)
	}
	fake("echo private-output; echo private-error >&2; exit 1")
	if _, err := DiscoverKubernetes(t.Context(), nil, "test", "shop", false); err == nil || strings.Contains(err.Error(), "private-") {
		t.Fatalf("unexpected command error: %v", err)
	}
}

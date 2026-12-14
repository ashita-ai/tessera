package discovery_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestReviewProbeReferences(t *testing.T) {
	const deployment = `apiVersion: apps/v1
kind: Deployment
metadata: {name: catalog, namespace: shop}
spec:
  template:
    spec:
      containers:
        - name: web
          readinessProbe:
            httpGet:
              path: /ready
              port: 8888
              httpHeaders: [{name: Authorization, value: private-header}]
          startupProbe:
            httpGet: {host: elsewhere, path: /ready}
          livenessProbe:
            httpGet: {path: '/ready?token=private-query'}
`
	const chart = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "catalog.fullname" . }}
spec:
  template:
    spec:
      containers:
        - name: server
          startupProbe:
            httpGet:
              port: http
              path: "/ready"
          livenessProbe: # optional
            httpGet:
              path: /ready
              port: 8080
          readinessProbe:
            httpGet:
              path: {{ .Values.check }}
`
	base := &discovery.AutoDetectResult{
		RouteLocations: map[string]map[string]string{
			"catalog":   {"GET /ready": "routes.go:2", "POST /ready": "routes.go:3", "GET /ready/{id}": "routes.go:4"},
			"unrelated": {"GET /ready": "other.go:5"},
		},
	}
	index := discovery.NewRouteIndex(base)
	files := fstest.MapFS{
		"deploy/app.yaml":                 {Data: []byte(deployment)},
		"charts/shop/Chart.yaml":          {Data: []byte("name: catalog\n")},
		"charts/shop/templates/api.yaml":  {Data: []byte(chart)},
		"charts/other/Chart.yaml":         {Data: []byte("name: not-catalog\n")},
		"charts/other/templates/api.yaml": {Data: []byte(chart)},
		"templates/ignored.yaml":          {Data: []byte(chart)},
		"deploy/values.yaml":              {Data: []byte("httpGet:\n  path: /ready\n")},
	}
	review := func() []discovery.ProbeReference {
		t.Helper()
		lost, err := index.MissingFromFS(t.TempDir(), files)
		if err != nil || len(lost) != 4 {
			t.Fatalf("unexpected removals %v %v", lost, err)
		}
		var got []discovery.ProbeReference
		for _, r := range lost {
			if r.ServiceName == "catalog" && r.Route == "GET /ready" {
				got = r.Probes
			} else if len(r.Probes) != 0 {
				t.Fatalf("wrong target %+v", r)
			}
			if len(r.Callers) != 0 {
				t.Fatalf("probe became a caller %+v", r)
			}
		}
		raw, err := json.Marshal(lost)
		if err != nil || strings.Contains(string(raw), "private-") {
			t.Fatal("unexpected probe details")
		}
		return got
	}
	want := []discovery.ProbeReference{
		{Kind: "startupProbe", Chart: "catalog", Location: "charts/shop/templates/api.yaml:13"},
		{Kind: "livenessProbe", Chart: "catalog", Location: "charts/shop/templates/api.yaml:16"},
		{Kind: "readinessProbe", Workload: "Deployment/catalog", Namespace: "shop", Location: "deploy/app.yaml:11"},
	}
	if got := review(); !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	delete(files, "charts/shop/Chart.yaml")
	files["deploy/app.yaml"].Data = []byte(strings.ReplaceAll(deployment, "/ready", "/other"))
	if got := review(); len(got) != 0 {
		t.Fatalf("stale references %+v", got)
	}
}

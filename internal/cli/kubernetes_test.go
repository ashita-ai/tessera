package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestKubernetesOfflinePreview(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("TESSERA_URL", "http://127.0.0.1:0")
	const sample = `kind: Secret
data: {password: private-content}
---
kind: Service
metadata: {name: orders}
spec:
  selector: {app: worker}
---
kind: Deployment
metadata: {name: worker}
spec:
  template:
    metadata: {labels: {app: worker}}
    spec:
      containers:
      - name: app
        env:
        - name: TOKEN
          valueFrom:
            secretKeyRef: {name: private-reference, key: private-key}
`
	cmd := NewRootCmd()
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(sample))
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"discover", "k8s", "--file", "-", "-n", "checkout", "-f", "json"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var result domain.InfraDiscoveryResponse
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Imported || len(result.Nodes) != 1 || result.Nodes[0].Namespace != "checkout" || result.Nodes[0].SecretRefs != 1 || strings.Contains(out.String(), "private-") {
		t.Fatalf("invalid preview %s", out.String())
	}
	path := filepath.Join(t.TempDir(), "deployment.yaml")
	if err := os.WriteFile(path, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	summary, err := runCLI(t, "discover", "k8s", "--file", path)
	if err != nil || !strings.Contains(summary, "SERVICE ALIASES") || !strings.Contains(summary, "orders") || !strings.Contains(summary, "Deployment") || strings.Contains(summary, "private-") {
		t.Fatalf("preview: %q, %v", summary, err)
	}
	for _, flag := range []string{"--import", "--context=prod"} {
		if _, err := runCLI(t, "discover", "k8s", "--file", path, flag); err == nil || !strings.Contains(err.Error(), "none of the others") {
			t.Errorf("%s should conflict with --file, got %v", flag, err)
		}
	}
	if _, err := previewKubernetes(strings.NewReader(""), "-", ""); err == nil {
		t.Fatal("accepted empty input")
	}
}

func TestPartialInfraImportFailsWithReadableOutput(t *testing.T) {
	res := &domain.InfraDiscoveryResponse{Source: "kubernetes", Imported: true, Report: &domain.SyncReport{Errors: []string{"storage offline"}}}
	for _, format := range []string{"table", "json"} {
		var buf bytes.Buffer
		if err := writeInfraReport(&buf, res, format); err == nil || !strings.Contains(err.Error(), "storage offline") {
			t.Fatalf("%s returned %v", format, err)
		}
		if buf.Len() == 0 || (format == "json" && !json.Valid(buf.Bytes())) {
			t.Fatalf("lost %s report: %s", format, buf.String())
		}
	}
}

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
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

// Capture requests before they can leave the process. serverJSON creates a
// private client, so replace the default transport for this test only.
type kubernetesTransport func(*http.Request) (*http.Response, error)

func (f kubernetesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type kubernetesCapture struct {
	calls int
	body  []byte
}

func stubKubernetesImport(t *testing.T, path string, status int, response string) *kubernetesCapture {
	t.Helper()
	t.Setenv("TESSERA_API_KEY", "")
	t.Setenv("TESSERA_URL", "https://tessera.invalid")
	t.Setenv("PATH", t.TempDir())
	var upload kubernetesCapture
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = kubernetesTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != "https://tessera.invalid"+path || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		upload.calls++
		upload.body = body
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
	})
	return &upload
}

func fakeKubectl(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake kubectl uses a POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestKubernetesImportLocalSnapshot(t *testing.T) {
	upload := stubKubernetesImport(t, "/api/v1/discover/k8s/snapshot", 200,
		`{"source":"kubernetes","imported":true,"nodes":[{"name":"web.shop"}],"edges":[]}`)
	fakeKubectl(t, `[ "$*" = "get deployments,statefulsets,daemonsets,services -o json --context local-only -n shop" ] || exit 2
printf '%s\n' '{"kind":"List","items":[
  {"kind":"Deployment","metadata":{"name":"other","namespace":"other"}},
  {"kind":"Service","metadata":{"name":"api","namespace":"shop"},"spec":{"selector":{"app":"orders"}}},
  {"kind":"Deployment","metadata":{"name":"orders","namespace":"shop"},"spec":{"template":{"metadata":{"labels":{"app":"orders"}}}}},
  {"kind":"Deployment","metadata":{"name":"web","namespace":"shop","labels":{"team":"local-only"}},"spec":{"template":{"spec":{"containers":[
    {"image":"local-only","env":[{"name":"LOCAL_ONLY_URL","value":"http://api:8080/local-only"}],"envFrom":[{"configMapRef":{"name":"local-only"}}]}
  ]}}}}
]}'`)
	out, err := runCLI(t, "discover", "k8s", "--import-local", "--context", "local-only", "-n", "shop", "-f", "json")
	if err != nil || upload.calls != 1 {
		t.Fatalf("expected one snapshot: requests=%d err=%v", upload.calls, err)
	}
	body := upload.body
	if bytes.Contains(bytes.ToLower(body), []byte("local-only")) || bytes.Contains(body, []byte("LOCAL_ONLY_URL")) {
		t.Fatalf("local configuration leaked in snapshot: %s", body)
	}
	var snapshot discovery.KubernetesSnapshot
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snapshot); err != nil {
		t.Fatal(err)
	}
	res, err := snapshot.Map()
	if err != nil || snapshot.Namespace != "shop" || len(res.Nodes) != 2 ||
		len(res.Nodes[0].ServiceAliases) != 1 || res.Nodes[0].ServiceAliases[0] != "api" || res.Nodes[1].ConfigMapRefs != 1 ||
		len(res.Edges) != 1 || res.Edges[0].Consumer != "web" || res.Edges[0].Producer != "orders" {
		t.Fatalf("invalid snapshot %s: %v", body, err)
	}
	var server domain.InfraDiscoveryResponse
	if err := json.Unmarshal([]byte(out), &server); err != nil || !server.Imported || len(server.Nodes) != 1 || server.Nodes[0].Name != "web.shop" {
		t.Fatalf("expected the server's import result: %s, %v", out, err)
	}
}

func TestKubernetesImportLocalRequiresCompleteList(t *testing.T) {
	upload := stubKubernetesImport(t, "/api/v1/discover/k8s/snapshot", 200, "{}")
	fakeKubectl(t, `case "$2" in
  *daemonsets*) echo 'Forbidden: daemonsets' >&2; exit 1 ;;
esac
echo '{"items":[{"kind":"Deployment","metadata":{"namespace":"shop","name":"web"}}]}'`)
	_, err := runCLI(t, "discover", "k8s", "--import-local", "-n", "shop")
	if err == nil || !strings.Contains(err.Error(), "partial map") || upload.calls != 0 {
		t.Fatalf("partial discovery must stop before upload: requests=%d err=%v", upload.calls, err)
	}
}

func TestKubernetesImportLocalRejectsMalformedResourceBeforeUpload(t *testing.T) {
	upload := stubKubernetesImport(t, "/api/v1/discover/k8s/snapshot", 200, "{}")
	fakeKubectl(t, `echo '{"items":[{"kind":"Deployment","metadata":{"namespace":"shop","name":"local-only/invalid"}}]}'`)
	_, err := runCLI(t, "discover", "k8s", "--import-local", "-n", "shop")
	if err == nil || strings.Contains(err.Error(), "local-only") || upload.calls != 0 {
		t.Fatalf("invalid resource identity must stay local: requests=%d err=%v", upload.calls, err)
	}
}

func TestKubernetesImportLocalFlags(t *testing.T) {
	upload := stubKubernetesImport(t, "", 200, "{}")
	for _, ns := range []string{"", "  ", "one,two", "--all-namespaces"} {
		args := []string{"discover", "k8s", "--import-local"}
		if ns != "" {
			args = append(args, "-n", ns)
		}
		if _, err := runCLI(t, args...); err == nil || !strings.Contains(err.Error(), "-n <namespace>") {
			t.Errorf("invalid namespace %q: %v", ns, err)
		}
	}
	for _, flag := range []string{"--file=-", "--import"} {
		_, err := runCLI(t, "discover", "k8s", "--import-local", "-n", "shop", flag)
		if err == nil || !strings.Contains(err.Error(), "none of the others") {
			t.Errorf("%s should conflict with --import-local: %v", flag, err)
		}
	}
	help, err := runCLI(t, "discover", "k8s", "--help")
	if err != nil || !strings.Contains(help, "admin scope") || upload.calls != 0 {
		t.Fatalf("invalid help or unexpected requests: requests=%d err=%v\n%s", upload.calls, err, help)
	}
}

func TestKubernetesServerImportHintsWithoutLocalFallback(t *testing.T) {
	upload := stubKubernetesImport(t, "/api/v1/discover/k8s", 400,
		`{"code":"INVALID_INPUT","error":"kubectl CLI not found in PATH"}`)
	_, err := runCLI(t, "discover", "k8s", "--import")
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "kubectl CLI not found") || !strings.Contains(err.Error(), "--import-local -n <namespace>") {
		t.Fatalf("missing remote kubectl guidance: %v", err)
	}
	if upload.calls != 1 || !bytes.Contains(upload.body, []byte(`"auto_import":true`)) {
		t.Fatalf("expected one server import, got %d with body %q", upload.calls, upload.body)
	}
}

func TestKubernetesImportLocalPropagatesServerFailure(t *testing.T) {
	upload := stubKubernetesImport(t, "/api/v1/discover/k8s/snapshot", 403,
		`{"code":"FORBIDDEN","error":"admin scope required"}`)
	fakeKubectl(t, `echo '{"kind":"List","items":[]}'`)
	out, err := runCLI(t, "discover", "k8s", "--import-local", "-n", "shop")
	if err == nil || !strings.Contains(err.Error(), "admin scope required") || out != "" || upload.calls != 1 {
		t.Fatalf("expected one failed upload: requests=%d out=%q err=%v", upload.calls, out, err)
	}
}

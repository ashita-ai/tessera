package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the same command selection and error writer as the executable.
func failedCommand(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	root := NewRootCmd()
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	cmd, err := root.ExecuteContextC(t.Context())
	if err == nil {
		t.Fatalf("expected failure for %s", args[0])
	}
	ReportError(cmd, err)
	return out.String(), diagnostics.String()
}

func TestPublishReportsStaleCheckAtBothGates(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("api.graphql", []byte("type Query { id: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TESSERA_API_KEY", "")
	token := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, latest string
		status       int
	}{
		{"preflight", strings.Repeat("b", 64), 0},
		{"under lock", token, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var published atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/services/orders/check":
					json.NewEncoder(w).Encode(map[string]string{"check_token": tc.latest})
				case "/api/v1/services/orders/publish":
					published.Store(true)
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"code":"CHECK_STALE","error":"The active contract changed."}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			out, diagnostic := failedCommand(t, "publish", "--format", "json", "--server", srv.URL, "--service", "orders", "--interface", "api", "--spec", "api.graphql", "--check-token", token)
			var report struct {
				Code, Error string
				Status      int
			}
			if out != "" || json.Unmarshal([]byte(diagnostic), &report) != nil || report.Code != "CHECK_STALE" || report.Status != tc.status || !strings.Contains(report.Error, "changed") || strings.Contains(diagnostic, token) {
				t.Fatalf("stdout=%q stderr=%q", out, diagnostic)
			}
			if published.Load() != (tc.status != 0) {
				t.Fatalf("unexpected publication attempt: %t", published.Load())
			}
		})
	}
}

func TestJSONErrorStreamsAndInheritedFormat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"code":"CHANGESET_IMPACT_CHANGED","error":"Refresh before approval."}`))
	}))
	defer srv.Close()
	args := []string{"changeset", "ack", "review", "--server", srv.URL, "--consumer", "web", "--response", "approved"}
	out, diagnostic := failedCommand(t, append(args, "-f", "json")...)
	var problem commandError
	if out != "" || json.Unmarshal([]byte(diagnostic), &problem) != nil || problem.Code != "CHANGESET_IMPACT_CHANGED" || problem.Status != 409 || problem.Message != "Refresh before approval." {
		t.Fatalf("stdout=%q stderr=%q", out, diagnostic)
	}
	if _, plain := failedCommand(t, args...); !strings.Contains(plain, "HTTP 409 CHANGESET_IMPACT_CHANGED: Refresh before approval.") {
		t.Fatalf("plain text: %q", plain)
	}
	if out, diagnostic := failedCommand(t, "publish", "--check-token=bad", "-f", "json"); out != "" || !json.Valid([]byte(diagnostic)) || !strings.Contains(diagnostic, "64-character") {
		t.Fatalf("validation: %q %q", out, diagnostic)
	}
	for _, verdict := range []error{ErrBreaking, ErrMissingBaseline} {
		cmd := NewRootCmd()
		var diagnostic bytes.Buffer
		cmd.SetErr(&diagnostic)
		ReportError(cmd, verdict)
		if diagnostic.Len() != 0 {
			t.Fatalf("duplicated verdict: %q", diagnostic.String())
		}
	}
}

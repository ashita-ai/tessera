package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportErrorSuppressesWrappedPolicyVerdicts(t *testing.T) {
	cmd := newPreflightCmd()
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	ReportError(cmd, fmt.Errorf("%w: breaking changes detected", ErrBreaking))
	if stderr.Len() != 0 {
		t.Fatalf("expected no stderr for wrapped ErrBreaking verdict, got %q", stderr.String())
	}
}

func TestWatchRejectsEmptyBase(t *testing.T) {
	cmd := NewRootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"watch", "--base", ""})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--base requires a local Git revision") {
		t.Fatalf("expected empty --base error, got %v", err)
	}
}

func TestMapLocalJSONFormat(t *testing.T) {
	dir := t.TempDir()
	spec := "openapi: 3.0.3\ninfo:\n  title: Demo\n  version: \"1.0.0\"\npaths:\n  /ping:\n    get:\n      responses:\n        \"200\":\n          description: OK\n"
	if err := os.WriteFile(filepath.Join(dir, "openapi.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	cmd := NewRootCmd()
	cmd.SetOut(&stdout)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"map", "--local", dir, "-f", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("map --local -f json failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON from map -f json: %v\noutput: %s", err, stdout.String())
	}
	if _, ok := payload["specs"]; !ok {
		t.Fatalf("expected specs key in map JSON output, got %v", payload)
	}
}

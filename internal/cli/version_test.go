package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/config"
)

func TestVersion(t *testing.T) {
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"--version"})
	var output bytes.Buffer
	cmd.SetOut(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if config.Version == "" || strings.TrimSpace(output.String()) != "tessera version "+config.Version {
		t.Fatalf("unexpected version response %q", output.String())
	}
}

package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

type mcpConfigOptions struct {
	LocalPaths    []string
	WorkspaceFile string
	Base          string
	Head          string
	Server        string
	Environment   string
}

// Keep paths in individual arguments. A client can start Tessera from any
// directory, without shell quoting or a shared PATH. Include only local
// inputs, explicitly selected revisions, and non-secret read-only server URLs,
// never API keys, database settings, or environment secrets.
func writeMCPConfig(out io.Writer, opts mcpConfigOptions) error {
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) || !utf8.ValidString(executable) {
		return errors.New("cannot determine the absolute path of the running Tessera executable")
	}
	args := []string{"mcp"}
	if opts.WorkspaceFile != "" {
		absolute, err := filepath.Abs(opts.WorkspaceFile)
		if err != nil || !utf8.ValidString(absolute) {
			return errors.New("cannot represent the workspace path as an absolute UTF-8 path")
		}
		args = append(args, "--workspace", absolute)
	} else {
		for _, path := range opts.LocalPaths {
			absolute, err := filepath.Abs(path)
			if err != nil || !utf8.ValidString(absolute) {
				return errors.New("cannot represent the local path as an absolute UTF-8 path")
			}
			args = append(args, "--local", absolute)
		}
	}
	if opts.Base != "" {
		args = append(args, "--base", opts.Base)
	}
	if opts.Head != "" {
		args = append(args, "--head", opts.Head)
	}
	if opts.Server != "" {
		args = append(args, "--server", opts.Server)
	}
	if opts.Environment != "" {
		args = append(args, "--environment", opts.Environment)
	}
	config := map[string]any{"mcpServers": map[string]any{"tessera": map[string]any{"command": executable, "args": args}}}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(config)
}

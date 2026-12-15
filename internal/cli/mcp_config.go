package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// Keep paths in individual arguments. A client can start Tessera from any
// directory, without shell quoting or a shared PATH. Include only local
// inputs and explicitly selected revisions, never database settings or env.
func writeMCPConfig(out io.Writer, paths []string, base, head string) error {
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) || !utf8.ValidString(executable) {
		return errors.New("cannot determine the absolute path of the running Tessera executable")
	}
	args := []string{"mcp"}
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil || !utf8.ValidString(absolute) {
			return errors.New("cannot represent the local path as an absolute UTF-8 path")
		}
		args = append(args, "--local", absolute)
	}
	if base != "" {
		args = append(args, "--base", base)
	}
	if head != "" {
		args = append(args, "--head", head)
	}
	config := map[string]any{"mcpServers": map[string]any{"tessera": map[string]any{"command": executable, "args": args}}}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(config)
}

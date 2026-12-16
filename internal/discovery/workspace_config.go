package discovery

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

// WorkspaceFilename is the conventional name for a multi-repo workspace manifest.
const WorkspaceFilename = "tessera-workspace.yaml"

const maxWorkspaceConfigBytes = 256 << 10

// WorkspaceConfig is the declarative schema for tessera-workspace.yaml.
type WorkspaceConfig struct {
	Version int                    `yaml:"version" json:"version"`
	Name    string                 `yaml:"name,omitempty" json:"name,omitempty"`
	Inputs  []WorkspaceConfigInput `yaml:"inputs" json:"inputs"`
}

// WorkspaceConfigInput lists one local directory or standalone API file
// relative to the workspace config file's directory, with an optional mount alias.
type WorkspaceConfigInput struct {
	Path string `yaml:"path" json:"path"`
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
}

// WorkspaceInput is a resolved local path paired with an optional virtual mount alias.
type WorkspaceInput struct {
	Path string
	Name string
}

// LoadWorkspaceConfig reads and strictly validates an explicit tessera-workspace.yaml
// file. Paths are resolved relative to the config file's parent directory.
func LoadWorkspaceConfig(file string) (*WorkspaceConfig, []WorkspaceInput, error) {
	if strings.TrimSpace(file) == "" || strings.TrimSpace(file) != file ||
		strings.Contains(file, "://") || strings.IndexFunc(file, unicode.IsControl) >= 0 {
		return nil, nil, domain.InvalidInput("workspace config must be a local file path")
	}
	absFile, err := filepath.Abs(file)
	if err != nil {
		return nil, nil, domain.InvalidInput("invalid workspace config path")
	}
	info, err := os.Lstat(absFile)
	if err != nil {
		return nil, nil, domain.InvalidInput(fmt.Sprintf("cannot access workspace config %q", filepath.Base(absFile)))
	}
	if !info.Mode().IsRegular() {
		return nil, nil, domain.InvalidInput("workspace config must be a regular file, not a symlink or directory")
	}
	f, err := os.Open(absFile)
	if err != nil {
		return nil, nil, domain.InvalidInput(fmt.Sprintf("cannot open workspace config %q", filepath.Base(absFile)))
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, nil, domain.InvalidInput("workspace config must be a regular file, not a symlink or directory")
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxWorkspaceConfigBytes+1))
	if err != nil {
		return nil, nil, domain.InvalidInput("cannot read workspace config")
	}
	if len(raw) == 0 {
		return nil, nil, domain.InvalidInput("workspace config is empty")
	}
	if len(raw) > maxWorkspaceConfigBytes {
		return nil, nil, domain.InvalidInput("workspace config exceeds 256 KiB limit")
	}
	if !utf8.Valid(raw) {
		return nil, nil, domain.InvalidInput("workspace config must be valid UTF-8")
	}

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var cfg WorkspaceConfig
	if err := dec.Decode(&cfg); err != nil {
		return nil, nil, domain.InvalidInput("invalid workspace config YAML; expected version 1 with inputs and no unknown fields")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, nil, domain.InvalidInput("workspace config must contain a single YAML document")
	}

	if cfg.Version != 1 {
		return nil, nil, domain.InvalidInput("workspace config version must be 1")
	}
	if cfg.Name != "" && !validWorkspaceDisplayName(cfg.Name) {
		return nil, nil, domain.InvalidInput("workspace config name must be a plain display label without control characters, URLs or path separators")
	}
	if len(cfg.Inputs) < 1 || len(cfg.Inputs) > maxWorkspaceInputs {
		return nil, nil, domain.InvalidInput(fmt.Sprintf("workspace config must list between 1 and %d inputs", maxWorkspaceInputs))
	}

	baseDir := filepath.Dir(absFile)
	inputs := make([]WorkspaceInput, 0, len(cfg.Inputs))
	for i, item := range cfg.Inputs {
		resolved, err := resolveWorkspaceConfigPath(baseDir, item.Path)
		if err != nil {
			return nil, nil, domain.InvalidInput(fmt.Sprintf("workspace input %d: %v", i+1, err))
		}
		if item.Name != "" && !validWorkspaceMountName(item.Name) {
			return nil, nil, domain.InvalidInput(fmt.Sprintf("workspace input %d: invalid mount name %q; use a single non-hidden directory label", i+1, item.Name))
		}
		inputs = append(inputs, WorkspaceInput{
			Path: resolved,
			Name: item.Name,
		})
	}
	return &cfg, inputs, nil
}

func validWorkspaceDisplayName(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	if strings.Contains(name, "://") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

func validWorkspaceMountName(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	if !fs.ValidPath(name) || name == "." || strings.HasPrefix(name, ".") || skipDirs[name] || strings.ContainsAny(name, `/\:`+"\r\n") {
		return false
	}
	return true
}

func resolveWorkspaceConfigPath(baseDir, raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("path must be a non-empty relative path without leading or trailing whitespace")
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("path contains control characters")
	}
	if strings.HasPrefix(raw, "-") {
		return "", fmt.Errorf("path must not start with '-'")
	}
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "git@") || strings.HasPrefix(raw, "//") {
		return "", fmt.Errorf("path must be a relative local path, not a URL")
	}
	if strings.Contains(raw, "\\") || strings.Contains(raw, ":") {
		return "", fmt.Errorf("path must use forward slashes without drive letters or colons")
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("path must be relative to the workspace config file")
	}
	resolved := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(raw)))
	if resolved == filepath.Dir(resolved) {
		return "", fmt.Errorf("path must not resolve to the filesystem root")
	}
	return resolved, nil
}

package discovery

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Manifest represents an optional declarative tessera.yaml placed in a service repo.
type Manifest struct {
	Service      string              `yaml:"service" json:"service"`
	Team         string              `yaml:"team" json:"team"`
	Environment  string              `yaml:"environment,omitempty" json:"environment,omitempty"`
	Tier         domain.ServiceTier  `yaml:"tier,omitempty" json:"tier,omitempty"`
	OTelName     string              `yaml:"otel_service_name,omitempty" json:"otel_service_name,omitempty"`
	Interfaces   []ManifestInterface `yaml:"interfaces" json:"interfaces"`
	Dependencies []ManifestDep       `yaml:"dependencies,omitempty" json:"dependencies,omitempty"`
}

// ManifestInterface defines one contract surface inside tessera.yaml.
type ManifestInterface struct {
	Name              string                    `yaml:"name" json:"name"`
	Protocol          domain.Protocol           `yaml:"protocol" json:"protocol"`
	Spec              string                    `yaml:"spec" json:"spec"`
	CompatibilityMode domain.CompatibilityMode  `yaml:"compatibility_mode,omitempty" json:"compatibility_mode,omitempty"`
	Guarantees        *domain.ServiceGuarantees `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
}

// ManifestDep declares a service dependency (optionally operation & field scoped).
type ManifestDep struct {
	Service    string   `yaml:"service" json:"service"`
	Operations []string `yaml:"operations,omitempty" json:"operations,omitempty"`
	UsedFields []string `yaml:"used_fields,omitempty" json:"used_fields,omitempty"`
}

// DiscoveredSpec is an API specification file found by scanning a local directory.
type DiscoveredSpec struct {
	Path     string          `json:"path"`
	RelPath  string          `json:"rel_path"`
	Name     string          `json:"name"`
	Protocol domain.Protocol `json:"protocol"`
	Content  string          `json:"content"`
}

// ScanResult holds all manifests, specs, and CODEOWNERS found in a directory tree.
type ScanResult struct {
	RootDir    string            `json:"root_dir"`
	Manifests  []Manifest        `json:"manifests"`
	Specs      []DiscoveredSpec  `json:"specs"`
	CodeOwners map[string]string `json:"codeowners,omitempty"`
}

var skipDirs = map[string]bool{
	".git":         true,
	".next":        true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".venv":        true,
	"__pycache__":  true,
}

// ScanDirectory walks rootDir to discover tessera.yaml manifests, OpenAPI/gRPC/GraphQL specs, and CODEOWNERS.
func ScanDirectory(rootDir string) (*ScanResult, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	res := &ScanResult{
		RootDir:    absRoot,
		CodeOwners: map[string]string{},
	}

	// Parse CODEOWNERS if present
	for _, candidate := range []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"} {
		if data, err := os.ReadFile(filepath.Join(absRoot, candidate)); err == nil {
			res.CodeOwners = ParseCodeOwners(string(data))
			break
		}
	}

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && path != absRoot) {
				return filepath.SkipDir
			}
			return nil
		}

		base := d.Name()
		rel, _ := filepath.Rel(absRoot, path)

		if base == "tessera.yaml" || base == "tessera.yml" {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var m Manifest
			if err := yaml.Unmarshal(data, &m); err != nil {
				return fmt.Errorf("parse %s: %w", rel, err)
			}
			res.Manifests = append(res.Manifests, m)
			return nil
		}

		ext := strings.ToLower(filepath.Ext(base))
		switch ext {
		case ".proto", ".graphql", ".gql", ".yaml", ".yml", ".json":
			info, err := d.Info()
			if err != nil || info.Size() > 2*1024*1024 {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			content := string(data)
			if proto, ok := engine.DetectProtocol(base, content); ok {
				name := strings.TrimSuffix(base, ext)
				res.Specs = append(res.Specs, DiscoveredSpec{
					Path:     path,
					RelPath:  rel,
					Name:     name,
					Protocol: proto,
					Content:  content,
				})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ParseCodeOwners extracts pattern -> primary owner mappings from a GitHub/GitLab CODEOWNERS file.
func ParseCodeOwners(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			out[fields[0]] = strings.TrimPrefix(fields[1], "@")
		}
	}
	return out
}

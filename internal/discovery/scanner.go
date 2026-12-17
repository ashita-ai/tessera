package discovery

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Manifest represents an optional declarative tessera.yaml placed in a service repo.
type Manifest struct {
	Service        string              `yaml:"service" json:"service"`
	Team           string              `yaml:"team" json:"team"`
	Environment    string              `yaml:"environment,omitempty" json:"environment,omitempty"`
	Tier           domain.ServiceTier  `yaml:"tier,omitempty" json:"tier,omitempty"`
	OTelName       string              `yaml:"otel_service_name,omitempty" json:"otel_service_name,omitempty"`
	Hosts          []string            `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	EnvTargets     map[string]string   `yaml:"env_targets,omitempty" json:"env_targets,omitempty"`
	ProducesTopics []string            `yaml:"produces_topics,omitempty" json:"produces_topics,omitempty"`
	ConsumesTopics []string            `yaml:"consumes_topics,omitempty" json:"consumes_topics,omitempty"`
	ProducesQueues []string            `yaml:"produces_queues,omitempty" json:"produces_queues,omitempty"`
	ConsumesQueues []string            `yaml:"consumes_queues,omitempty" json:"consumes_queues,omitempty"`
	Interfaces     []ManifestInterface `yaml:"interfaces" json:"interfaces"`
	Dependencies   []ManifestDep       `yaml:"dependencies,omitempty" json:"dependencies,omitempty"`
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

// DetectSpec is for repository scans, where query documents and dependency
// manifests often sit alongside server contracts. Explicit submissions use
// engine.DetectProtocol and the full engine parser instead.
func DetectSpec(filename, content string) (domain.Protocol, bool) {
	lower := strings.ToLower(filename)
	if isTemplateSpecFile(lower) {
		return "", false
	}
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".proto":
		return domain.ProtocolGRPC, true
	case ".graphql", ".graphqls", ".gql":
		if _, err := parser.ParseQuery(&ast.Source{Name: filename, Input: content}); err == nil {
			return "", false
		}
		return domain.ProtocolGraphQL, true
	case ".yaml", ".yml", ".json":
		if !strings.Contains(content, "openapi") && !strings.Contains(content, "swagger") && !strings.Contains(content, `\u`) {
			return "", false
		}
		// Large JSON dictionaries may contain a token named "swagger".
		// Decoding them into a YAML struct compares every pair of root keys.
		// Inspect valid JSON linearly. The full engine still validates the
		// original document, including duplicate keys and trailing content.
		raw := strings.TrimSpace(strings.TrimPrefix(content, "\uFEFF"))
		if strings.HasPrefix(raw, "{") && json.Valid([]byte(raw)) {
			if jsonAPIHeader(raw, true) {
				return domain.ProtocolOpenAPI, true
			}
			return "", false
		}
		var header struct {
			OpenAPI string `yaml:"openapi"`
			Swagger string `yaml:"swagger"`
		}
		err := openapi.UnmarshalDocument(content, &header)
		if header.OpenAPI != "" || header.Swagger != "" || (err != nil && hasAPIVersion(content)) {
			return domain.ProtocolOpenAPI, true
		}
	}
	return "", false
}

// Keep a malformed document visible to scan and review when its root
// version marker is intact. A dependency named openapi is not evidence.
var (
	apiVersionLine     = regexp.MustCompile(`(?m)^["']?(?:openapi|swagger)["']?[ \t]*:[ \t]*["']?[23]\.\d+\b`)
	reDocsVersionMajor = regexp.MustCompile(`^v[0-9]+(?:[._-].*)?$`)
	reDocsVersionMinor = regexp.MustCompile(`^v[0-9]+\.[0-9]+`)
)

func isTemplateSpecFile(lowerPath string) bool {
	return strings.HasSuffix(lowerPath, ".ytt.yaml") || strings.HasSuffix(lowerPath, ".ytt.yml")
}

// shouldSkipSpecPath reports whether a repository-relative path points to a
// template or a versioned documentation archive that should not pollute live
// contracts.
func shouldSkipSpecPath(rel string) bool {
	lower := strings.ToLower(normalizeRelPath(rel))
	if lower == "" {
		return false
	}
	if isTemplateSpecFile(lower) {
		return true
	}
	parts := strings.Split(lower, "/")
	if len(parts) < 3 {
		return false
	}
	inDocs := false
	base := parts[len(parts)-1]
	isOpenAPIFile := strings.HasPrefix(base, "openapi.") || strings.HasPrefix(base, "swagger.")
	for _, seg := range parts[:len(parts)-1] {
		if seg == "docs" || seg == "doc" {
			inDocs = true
			continue
		}
		if !inDocs {
			continue
		}
		if reDocsVersionMinor.MatchString(seg) {
			return true
		}
		if isOpenAPIFile && reDocsVersionMajor.MatchString(seg) {
			return true
		}
	}
	return false
}

func hasAPIVersion(content string) bool {
	content = strings.TrimSpace(strings.TrimPrefix(content, "\uFEFF"))
	if !strings.HasPrefix(content, "{") {
		return apiVersionLine.MatchString(content)
	}
	return jsonAPIHeader(content, false)
}

// Read keys in order so a duplicate cannot hide a version marker. For
// incomplete input only trust an intact version before the first error.
// A bare integer in a dictionary is insufficient evidence of an API.
func jsonAPIHeader(content string, valid bool) bool {
	dec := json.NewDecoder(strings.NewReader(content))
	if _, err := dec.Token(); err != nil {
		return false
	}
	var marker, structure bool
	var value json.RawMessage
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || dec.Decode(&value) != nil {
			return false
		}
		switch key {
		case "info", "paths", "components", "definitions":
			structure = structure || len(value) > 0 && value[0] == '{'
		case "openapi", "swagger":
			raw := string(value)
			if apiVersionLine.MatchString(key + ":" + raw) {
				return true
			}
			if valid {
				marker = true
				if strings.HasPrefix(raw, `"`) && raw != `""` || raw == "2" || raw == "3" {
					return true
				}
			}
		}
	}
	return marker && structure
}

// ScanDirectory walks rootDir to discover tessera.yaml manifests, OpenAPI/gRPC/GraphQL specs, and CODEOWNERS.
func ScanDirectory(rootDir string) (*ScanResult, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	res := &ScanResult{
		RootDir:    absRoot,
		CodeOwners: map[string]string{},
	}

	// Parse CODEOWNERS if present
	for _, candidate := range []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"} {
		if data, err := root.ReadFile(candidate); err == nil {
			res.CodeOwners = ParseCodeOwners(string(data))
			break
		}
	}

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && path != absRoot) {
				return filepath.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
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
		case ".proto", ".graphql", ".graphqls", ".gql", ".yaml", ".yml", ".json":
			if shouldSkipSpecPath(rel) {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > 2*1024*1024 {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			content := string(data)
			if proto, ok := DetectSpec(base, content); ok {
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

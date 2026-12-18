package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/localreview"
)

// A single deployment file has always been a literal path (including
// any '='). Proposals and atomic groups require explicit interface names.
// Resolve the whole selection before opening files or reading Git objects.
func releaseSourceDigests(ctx context.Context, doc coordinator.ReleaseDocument, specs []string, revision string, named bool) (map[string]string, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	if !named && (len(specs) != 1 || len(doc.Interfaces) != 1) {
		return nil, fmt.Errorf("provide --spec FILE exactly once for a single interface")
	}
	incomplete := fmt.Errorf("provide one --spec NAME=FILE for each of the %d interfaces in the release", len(doc.Interfaces))
	if len(specs) != len(doc.Interfaces) {
		return nil, incomplete
	}
	files := make(map[string]string, len(specs))
	for _, entry := range specs {
		name, file := doc.Interfaces[0].Name, entry
		if named {
			name, file, _ = strings.Cut(entry, "=")
		}
		if name == "" || file == "" || files[name] != "" {
			return nil, incomplete
		}
		files[name] = file
	}
	for _, i := range doc.Interfaces {
		if files[i.Name] == "" {
			return nil, incomplete
		}
	}
	sources := make(map[string]string, len(files))
	for _, i := range doc.Interfaces {
		file := files[i.Name]
		var data []byte
		if revision != "" {
			raw, _, err := localreview.ContractAt(ctx, ".", revision, file, i.Protocol)
			if err != nil {
				return nil, err
			}
			data = []byte(raw)
		} else {
			b, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			data = b
		}
		sources[i.Name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return sources, nil
}

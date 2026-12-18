package localreview

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// ContractAt reads a regular Git blob and any protobuf imports at one
// resolved revision. Neither the entry nor imports may use checkout files.
func ContractAt(ctx context.Context, dir, commit, name string, protocol domain.Protocol) (string, domain.Protocol, error) {
	raw, err := TrackedTextAt(ctx, dir, commit, name)
	if err != nil {
		return "", "", err
	}
	rel := filepath.ToSlash(filepath.Clean(name))
	if protocol == "" {
		var ok bool
		protocol, ok = engine.DetectProtocol(rel, raw)
		if !ok {
			return "", "", fmt.Errorf("could not detect protocol for %s:%s", commit, rel)
		}
	}
	if protocol != domain.ProtocolGRPC || !discovery.NeedsProtoImports(raw) {
		return raw, protocol, nil
	}
	project, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	var bundled string
	err = withSelectedSnapshot(ctx, dir, commit, func(path string) bool {
		return strings.EqualFold(filepath.Ext(path), ".proto")
	}, func(tree fs.FS) error {
		var err error
		bundled, err = discovery.BundleProtoFS(tree, filepath.Base(project), rel, raw)
		return err
	})
	return bundled, protocol, err
}

// TrackedTextAt reads only a regular UTF-8 file in the selected subtree.
func TrackedTextAt(ctx context.Context, dir, commit, name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("source file must be relative to the current Git directory")
	}
	rel := filepath.ToSlash(filepath.Clean(name))
	if !reviewObjectID.MatchString(commit) {
		return "", fmt.Errorf("expected a full Git commit hash")
	}
	// A manifest reads several paths. Avoid walking the entire repository
	// for each one. Keep the exact match and all snapshot entry checks.
	var files []reviewBlob
	err := snapshotGit(ctx, dir, []string{"--literal-pathspecs", "ls-tree", "-lz", commit, "--", rel}, nil, func(r *bufio.Reader) error {
		var err error
		files, err = readSelectedTree(r, func(path string) bool { return path == rel })
		return err
	})
	if err != nil {
		return "", err
	}
	if len(files) != 1 || files[0].size > 8<<20 {
		return "", fmt.Errorf("expected a tracked regular file up to 8 MiB at %s:%s", commit, rel)
	}
	var raw string
	err = visitSnapshot(ctx, dir, files, func(tree fs.FS) error {
		b, err := fs.ReadFile(tree, rel)
		if err != nil {
			return err
		}
		if !utf8.Valid(b) {
			return fmt.Errorf("expected UTF-8 at %s:%s", commit, rel)
		}
		raw = string(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return raw, nil
}

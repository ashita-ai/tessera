package grpcengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bufbuild/protocompile"
	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/linker"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"
)

// Limits include the root source and all transitive imports.
const (
	MaxBundleFiles = 128
	MaxBundleBytes = 8 << 20
)

type protoBundle struct {
	Version int               `json:"tessera_protobuf"`
	Root    string            `json:"root"`
	Source  string            `json:"source"`
	Imports map[string]string `json:"imports"`
}

// EncodeBundle packages a root source and its transitive imports as one
// persisted contract. Keys are literal protobuf import paths, not OS paths.
// Single-file contracts retain their original source and hash.
func EncodeBundle(rootPath, rootSource string, imports map[string]string) (string, error) {
	if len(imports) == 0 {
		return rootSource, nil
	}
	if len(imports) >= MaxBundleFiles {
		return "", fmt.Errorf("protobuf bundle exceeds %d files", MaxBundleFiles)
	}
	seen := map[string]bool{}
	remaining := MaxBundleBytes
	check := func(name, source string) error {
		if !ValidBundlePath(name) {
			return fmt.Errorf("invalid protobuf bundle path %.128q", name)
		}
		folded := strings.ToLower(name)
		if seen[folded] || IsBuiltinImport(folded) {
			return fmt.Errorf("duplicate or reserved protobuf bundle path %q", name)
		}
		seen[folded] = true
		remaining -= len(name) + len(source)
		if remaining < 0 {
			return fmt.Errorf("protobuf bundle exceeds %d bytes", MaxBundleBytes)
		}
		if !utf8.ValidString(source) {
			return fmt.Errorf("invalid UTF-8 source for %q", name)
		}
		return nil
	}
	if err := check(rootPath, rootSource); err != nil {
		return "", err
	}
	for _, name := range sortedKeys(imports) {
		if err := check(name, imports[name]); err != nil {
			return "", err
		}
	}
	// encoding/json sorts map keys, making the hash independent of walk order.
	data, err := json.Marshal(protoBundle{Version: 1, Root: rootPath, Source: rootSource, Imports: imports})
	if err != nil {
		return "", err
	}
	if len(data) > MaxBundleBytes {
		return "", fmt.Errorf("protobuf bundle exceeds %d bytes", MaxBundleBytes)
	}
	return string(data), nil
}

// ValidBundlePath reports whether name is a canonical logical .proto path.
func ValidBundlePath(name string) bool {
	return len(name) <= 1024 && strings.HasSuffix(name, ".proto") && fs.ValidPath(name) &&
		!strings.ContainsAny(name, "\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}

// DecodeBundle unwraps an encoded contract or returns the original single-file
// source as contract.proto. It never resolves paths outside the supplied text.
func DecodeBundle(rawSpec string) (rootPath, rootSource string, imports map[string]string, err error) {
	b, _, err := decodeBundle(rawSpec)
	return b.Root, b.Source, b.Imports, err
}

// Read one object at a time so repeated keys cannot silently replace a
// descriptor. Check the count before allocating space for imported sources.
func readObject(d *json.Decoder, limit int, read func(string) error) error {
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("expected object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return errors.New("expected object key")
		}
		if seen[name] {
			return fmt.Errorf("duplicate key %.128q", name)
		}
		if len(seen) >= limit {
			return errors.New("too many entries")
		}
		seen[name] = true
		if err := read(name); err != nil {
			return err
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return errors.New("unterminated object")
	}
	return nil
}

func decodeBundle(rawSpec string) (protoBundle, string, error) {
	if !strings.HasPrefix(strings.TrimSpace(rawSpec), "{") {
		return protoBundle{Root: "contract.proto", Source: rawSpec}, rawSpec, nil
	}
	if len(rawSpec) > MaxBundleBytes || !utf8.ValidString(rawSpec) {
		return protoBundle{}, "", fmt.Errorf("protobuf bundle must be UTF-8 and at most %d bytes", MaxBundleBytes)
	}
	dec := json.NewDecoder(strings.NewReader(rawSpec))
	b := protoBundle{Imports: map[string]string{}}
	hasSource := false
	err := readObject(dec, 4, func(key string) error {
		switch key {
		case "tessera_protobuf":
			return dec.Decode(&b.Version)
		case "root", "source":
			token, err := dec.Token()
			value, ok := token.(string)
			if err != nil || !ok {
				return fmt.Errorf("expected string for %q", key)
			}
			if key == "root" {
				b.Root = value
			} else {
				b.Source, hasSource = value, true
			}
			return nil
		case "imports":
			return readObject(dec, MaxBundleFiles-1, func(path string) error {
				token, err := dec.Token()
				source, ok := token.(string)
				if err != nil || !ok {
					return fmt.Errorf("expected source string for %.128q", path)
				}
				b.Imports[path] = source
				return nil
			})
		default:
			return fmt.Errorf("unknown key %.128q", key)
		}
	})
	if err != nil {
		return protoBundle{}, "", fmt.Errorf("invalid protobuf bundle: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF || b.Version != 1 || !hasSource || len(b.Imports) == 0 {
		return protoBundle{}, "", errors.New("expected one version 1 protobuf bundle with root source and imports")
	}
	canonical, err := EncodeBundle(b.Root, b.Source, b.Imports)
	if err != nil {
		return protoBundle{}, "", err
	}
	return b, canonical, nil
}

// CompileBundle links an offline contract, retaining the root AST so discovery
// can project a shared file into separate services without rewriting imports.
func CompileBundle(rawSpec string) (linker.Result, error) {
	fd, _, err := compileProto(rawSpec, true)
	return fd, err
}

func compileProto(rawSpec string, retainASTs bool) (linker.Result, string, error) {
	b, canonical, err := decodeBundle(rawSpec)
	if err != nil {
		return nil, "", err
	}
	files := b.Imports
	if files == nil {
		files = make(map[string]string)
	}
	files[b.Root] = b.Source
	compiler := protocompile.Compiler{
		RetainASTs:     retainASTs,
		MaxParallelism: 4,
		Resolver: protocompile.ResolverFunc(func(name string) (protocompile.SearchResult, error) {
			source, ok := files[name]
			if !ok {
				return builtinResolver.FindFileByPath(name)
			}
			tree, err := parser.Parse(name, strings.NewReader(source), reporter.NewHandler(nil))
			if err != nil {
				return protocompile.SearchResult{}, err
			}
			// Bound fan-out before the compiler schedules an import task per
			// dependency, including paths absent from the bundle.
			count := 0
			for _, decl := range tree.Decls {
				if imp, ok := decl.(*ast.ImportNode); ok {
					path := imp.Name.AsString()
					if _, exists := files[path]; !exists && !IsBuiltinImport(path) {
						return protocompile.SearchResult{}, fmt.Errorf("%s:%d: missing offline protobuf import %.128q", name, tree.NodeInfo(imp).Start().Line, path)
					}
					count++
					if count > MaxBundleFiles+64 {
						return protocompile.SearchResult{}, fmt.Errorf("excessive protobuf imports in %q", name)
					}
				}
			}
			return protocompile.SearchResult{AST: tree}, nil
		}),
	}
	linked, err := compiler.Compile(context.Background(), b.Root)
	if err != nil {
		return nil, "", fmt.Errorf("invalid protobuf spec: %w", err)
	}
	if len(linked) != 1 {
		return nil, "", errors.New("expected one linked protobuf root")
	}
	fd, ok := linked[0].(linker.Result)
	if !ok {
		return nil, "", errors.New("missing linked protobuf source")
	}
	return fd, canonical, nil
}

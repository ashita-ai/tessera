package wire

import (
	"crypto/sha256"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
)

const (
	maxCachedSource = 8 << 20
	maxCachedFiles  = 2048
)

// ParseCache is for sequential comparisons in one bounded history scan.
// It retains file declarations only. Each revision resolves the package,
// embedding and custom codecs anew, including siblings that changed.
type ParseCache struct {
	set    *token.FileSet
	files  map[fileKey]*ast.File
	bytes  int
	parsed int // token.FileSet also retains positions for invalid files
}

type fileKey struct {
	path   string
	digest [sha256.Size]byte
}

func (c *ParseCache) fileSet() *token.FileSet {
	if c == nil {
		return token.NewFileSet()
	}
	// Rotate only between packages. All positions in the current package
	// must continue to refer to its own file set.
	if c.set == nil || c.bytes >= maxCachedSource || c.parsed >= maxCachedFiles {
		*c = ParseCache{set: token.NewFileSet(), files: make(map[fileKey]*ast.File)}
	}
	return c.set
}

func (c *ParseCache) parse(set *token.FileSet, path string, src []byte) (*ast.File, error) {
	if c == nil {
		return parser.ParseFile(set, path, src, parser.SkipObjectResolution)
	}
	key := fileKey{path, sha256.Sum256(src)}
	if prior := c.files[key]; prior != nil {
		return prior, nil
	}
	f, err := parser.ParseFile(set, path, src, parser.SkipObjectResolution)
	c.bytes += len(src) + 1
	c.parsed++
	if err == nil && c.bytes <= maxCachedSource && c.parsed <= maxCachedFiles {
		// Keep only declarations inspected by parsePackage. Method bodies
		// matter for codec comparisons, other function bodies can be large.
		f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
			switch n := d.(type) {
			case *ast.GenDecl:
				return n.Tok != token.TYPE
			case *ast.FuncDecl:
				return CodecReceiver(n) == ""
			}
			return true
		})
		c.files[key] = f
	}
	return f, err
}

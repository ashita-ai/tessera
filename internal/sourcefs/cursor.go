// Package sourcefs reads local source for a single sequential scan.
package sourcefs

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Cursor reuses the common prefix of consecutive paths. It owns only the
// directory handles below the caller's root. Never reuse it across scans.
type Cursor struct {
	ctx   context.Context
	root  *os.Root
	stack []directory
}

const maxParents = 12

type directory struct {
	name string
	root *os.Root
}

func NewCursor(ctx context.Context) *Cursor { return &Cursor{ctx: ctx} }

func (c *Cursor) Close() {
	c.popTo(0)
	c.root = nil
}

func (c *Cursor) popTo(depth int) {
	for i := len(c.stack) - 1; i >= depth; i-- {
		_ = c.stack[i].root.Close()
		c.stack[i] = directory{}
	}
	c.stack = c.stack[:depth]
}

// Open accepts slash-separated fs paths. Verify components before use,
// including explicit manifest references that bypass a directory walk.
func (c *Cursor) Open(root *os.Root, name string) (fs.File, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	local, err := filepath.Localize(name)
	if err != nil || name == ".git" || strings.HasPrefix(name, ".git/") {
		return nil, fs.ErrInvalid
	}
	if c.root != root {
		c.Close()
		c.root = root
	}
	parent := root
	depth := 0
	// Bound descriptor use even for unusually deep directory layouts. Once
	// past the limit keep just one temporary parent for the remaining walk.
	var extra *os.Root
	defer func() {
		if extra != nil {
			_ = extra.Close()
		}
	}()
	for {
		part, rest, more := strings.Cut(local, string(filepath.Separator))
		if !more {
			break
		}
		local = rest
		if depth < len(c.stack) && c.stack[depth].name == part {
			parent = c.stack[depth].root
			depth++
			continue
		}
		c.popTo(depth)
		info, err := parent.Lstat(part)
		if err != nil || !info.IsDir() {
			return nil, fs.ErrNotExist
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		if opened, err := next.Stat("."); err != nil || !os.SameFile(info, opened) {
			_ = next.Close()
			return nil, fs.ErrNotExist
		}
		if depth < maxParents {
			c.stack = append(c.stack, directory{name: part, root: next})
			depth++
		} else {
			if extra != nil {
				_ = extra.Close()
			}
			extra = next
		}
		parent = next
	}
	info, err := parent.Lstat(local)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, fs.ErrNotExist
	}
	file, err := parent.Open(local)
	if err != nil {
		return nil, err
	}
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

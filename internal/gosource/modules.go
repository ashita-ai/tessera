// Package gosource resolves repository-local Go imports without invoking Go
// tools, following paths on disk or loading packages from the network.
package gosource

import (
	"io/fs"
	"path"
	"strings"

	"golang.org/x/mod/modfile"
)

// Modules is keyed by slash-separated repository-relative directories.
// Use "." for the root, and retain unreadable modules as empty Module values.
type Modules map[string]Module

// Module describes one module and its applicable local replacements.
type Module struct {
	Name    string
	replace map[string]string
}

// ModuleAt reads the module's declared name and local source replacements.
// Version-specific replacements require module graph selection, so leave
// those prefixes unresolved along with remote or conflicting directives.
func ModuleAt(dir, text string) Module {
	file, err := modfile.Parse("go.mod", []byte(text), nil)
	if err != nil || file.Module == nil || !validPath(dir) {
		return Module{}
	}
	m := Module{Name: file.Module.Mod.Path, replace: map[string]string{}}
	for _, r := range file.Replace {
		from, to := r.Old.Path, r.New.Path
		_, duplicate := m.replace[from]
		m.replace[from] = ""
		if duplicate || r.Old.Version != "" || r.New.Version != "" || !modfile.IsDirectoryPath(to) || path.IsAbs(to) {
			continue
		}
		if target := path.Join(dir, to); validPath(target) {
			m.replace[from] = target
		}
	}
	return m
}

// fs.ValidPath treats backslashes and drive letters as ordinary names.
func validPath(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\:")
}

func (modules Modules) module(dir string) string {
	for {
		if _, found := modules[dir]; found {
			return dir
		}
		if dir == "." {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// Resolve returns the directory of an import relative to the scanned root.
// Empty means unresolved. A replacement must have its own admitted go.mod.
func (modules Modules) Resolve(file, imported string) string {
	if !validPath(file) || !validPath(imported) || imported == "." {
		return ""
	}
	base := modules.module(path.Dir(file))
	m := modules[base]
	if m.Name == "" {
		return ""
	}
	prefix := ""
	if strings.HasPrefix(imported+"/", m.Name+"/") {
		prefix = m.Name
	}
	for from, dir := range m.replace {
		if len(from) >= len(prefix) && strings.HasPrefix(imported+"/", from+"/") {
			base, prefix = dir, from
		}
	}
	if prefix == "" || base == "" || modules[base].Name == "" {
		return ""
	}
	dir := path.Join(base, strings.TrimPrefix(imported, prefix))
	if modules.module(dir) != base {
		return ""
	}
	return dir
}

package discovery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/gosource"
)

// Go endpoints are sometimes declared in a shared wire package. Only resolve
// imports in the caller's own module or through an explicit local replacement.
// A sibling module with a matching name may be a different version.
type goRouteIndex struct {
	root     fs.FS
	modules  gosource.Modules
	packages map[string]*goRoutePackage
}

type goRoutePackage struct {
	files         []string
	name          string
	values        map[string]string
	helpersLoaded bool
	routeHelpers  map[string][]goRouteTemplate
	pathFuncs     map[string]string
	reqHelpers    map[string]goRequestHelper
}

// The directory listings are shared with project discovery. Record admitted
// paths first so no import or replace directive can open arbitrary files.
func (g *goRouteIndex) index() {
	g.modules = gosource.Modules{}
	g.packages = map[string]*goRoutePackage{}
	err := fs.WalkDir(g.root, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			switch d.Name() {
			case "testdata", "test", "tests", "__tests__", "fixtures", "examples":
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		dir, name := path.Dir(rel), d.Name()
		switch {
		case name == "go.mod":
			data, _ := readCandidate(g.root, rel, 1<<20)
			g.modules[dir] = gosource.ModuleAt(dir, string(data))
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && name[0] != '_' && name[0] != '.':
			p := g.packages[dir]
			if p == nil {
				p = &goRoutePackage{}
				g.packages[dir] = p
			}
			p.files = append(p.files, rel)
		}
		return nil
	})
	if err != nil {
		clear(g.packages)
	}
}

func (g *goRouteIndex) constant(file, imported, name string, explicitAlias bool) string {
	if g == nil || !fs.ValidPath(imported) || !ast.IsExported(name) {
		return ""
	}
	if g.modules == nil {
		g.index()
	}
	dir := g.modules.Resolve(file, imported)
	p := g.packages[dir]
	if p == nil {
		return ""
	}
	if p.values == nil {
		p.read(g.root)
	}
	if !explicitAlias && p.name != path.Base(imported) {
		return ""
	}
	return p.values[name]
}

func (g *goRouteIndex) samePackage(file string) *goRoutePackage {
	if g == nil || g.root == nil {
		return nil
	}
	if g.modules == nil {
		g.index()
	}
	dir := path.Dir(file)
	p := g.packages[dir]
	if p == nil {
		return nil
	}
	if !p.helpersLoaded {
		p.loadHelpers(g)
	}
	return p
}

func (g *goRouteIndex) samePackageRouteHelpers(file, name string) []goRouteTemplate {
	p := g.samePackage(file)
	if p == nil {
		return nil
	}
	return p.routeHelpers[name]
}

func (g *goRouteIndex) importedRouteHelpers(file, imported, name string, explicitAlias bool) []goRouteTemplate {
	if g == nil || g.root == nil || !fs.ValidPath(imported) || !ast.IsExported(name) {
		return nil
	}
	if g.modules == nil {
		g.index()
	}
	dir := g.modules.Resolve(file, imported)
	p := g.packages[dir]
	if p == nil {
		return nil
	}
	if !p.helpersLoaded {
		p.loadHelpers(g)
	}
	if !explicitAlias && p.name != path.Base(imported) {
		return nil
	}
	return p.routeHelpers[name]
}

func (g *goRouteIndex) samePackagePathFunc(file, name string) string {
	p := g.samePackage(file)
	if p == nil {
		return ""
	}
	return p.pathFuncs[name]
}

func (g *goRouteIndex) samePackageRequestHelper(file, name string) (goRequestHelper, bool) {
	p := g.samePackage(file)
	if p == nil {
		return goRequestHelper{}, false
	}
	h, ok := p.reqHelpers[name]
	return h, ok
}

func (p *goRoutePackage) loadHelpers(g *goRouteIndex) {
	p.helpersLoaded = true
	p.routeHelpers = map[string][]goRouteTemplate{}
	p.pathFuncs = map[string]string{}
	p.reqHelpers = map[string]goRequestHelper{}
	dupPath := map[string]bool{}
	dupReq := map[string]bool{}
	budget := 16 << 20
	for _, rel := range p.files {
		if goPlatformFile.MatchString(rel) {
			continue
		}
		raw, ok := readCandidate(g.root, rel, 1<<20)
		budget -= len(raw)
		if !ok || budget < 0 {
			return
		}
		src := string(raw)
		if strings.Contains(src, "//go:build") || strings.Contains(src, "// +build") {
			continue
		}
		hasRoute := strings.Contains(src, "Handle") || strings.Contains(src, "Methods") || reGoFramework.MatchString(src)
		hasReq := strings.Contains(src, "NewRequest")
		hasPath := strings.Contains(src, "string") && strings.Contains(src, `"/`)
		if !hasRoute && !hasReq && !hasPath {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			continue
		}
		if p.name == "" {
			p.name = file.Name.Name
		} else if file.Name.Name != p.name {
			continue
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			pkg := goLiteral(spec.Path)
			alias := path.Base(pkg)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = pkg
		}
		vals := collectGoValues(file, g, rel, imports)
		if hasRoute {
			for k, list := range vals.registrations(file) {
				p.routeHelpers[k] = append(p.routeHelpers[k], list...)
			}
		}
		for k, val := range vals.pathFuncs {
			if _, seen := p.pathFuncs[k]; seen {
				dupPath[k] = true
				delete(p.pathFuncs, k)
			} else if !dupPath[k] {
				p.pathFuncs[k] = val
			}
		}
		if hasReq {
			for k, h := range vals.requestHelpers(file) {
				if _, seen := p.reqHelpers[k]; seen {
					dupReq[k] = true
					delete(p.reqHelpers, k)
				} else if !dupReq[k] {
					p.reqHelpers[k] = h
				}
			}
		}
	}
}

// Go also applies implicit build constraints to platform filename suffixes.
var goPlatformFile = regexp.MustCompile(`_(aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows|386|amd64|arm(64)?|loong64|mips(64)?(le)?|ppc64(le)?|riscv64|s390x|wasm)\.go$`)

// Keep only unambiguous exported string constants. A conditional declaration
// cannot prove an endpoint for the project's unknown target platform.
func (p *goRoutePackage) read(root fs.FS) {
	p.values = map[string]string{}
	values := map[string]string{}
	budget := 16 << 20
	for _, rel := range p.files {
		raw, ok := readCandidate(root, rel, 1<<20)
		budget -= len(raw)
		if !ok || budget < 0 {
			return
		}
		src := string(raw)
		if !strings.Contains(src, "const") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), rel, src, 0)
		if err != nil || p.name != "" && file.Name.Name != p.name {
			return
		}
		p.name = file.Name.Name
		conditional := goPlatformFile.MatchString(rel) || strings.Contains(src, "//go:build") || strings.Contains(src, "// +build")
		// Bound expanded strings too. Many short declarations can share
		// and concatenate the same large literal.
		budget = indexGoRouteConstants(file, values, conditional, budget)
		if budget < 0 {
			return
		}
	}
	p.values = values
}

func indexGoRouteConstants(file *ast.File, values map[string]string, conditional bool, budget int) int {
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			v := spec.(*ast.ValueSpec)
			for i, id := range v.Names {
				if !id.IsExported() {
					continue
				}
				_, duplicate := values[id.Name]
				value := ""
				if !conditional && !duplicate && i < len(v.Values) {
					value = (goHTTPValues{}).constant(v.Values[i])
				}
				budget -= len(value)
				if budget < 0 {
					return budget
				}
				values[id.Name] = value
			}
		}
	}
	return budget
}

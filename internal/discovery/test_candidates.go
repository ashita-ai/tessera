package discovery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// TestCandidate is an exact literal in a test file. A fixture or a different
// service can use the same route. Never add these sites to the caller index.
type TestCandidate struct {
	Basis string   `json:"basis"`
	File  string   `json:"file"`
	Line  int      `json:"line"`
	Dir   string   `json:"cwd,omitempty"`
	Args  []string `json:"argv,omitempty"`
}

const RouteTestBytes = 256 << 10

// MatchRouteTests retains one site per file per route. Only files already
// selected by the caller are eligible. No test bodies leave the scanner.
func MatchRouteTests(tree fs.FS, file string, budget int, hits map[string][]TestCandidate) (int, bool) {
	if !RouteTestFile(file) || !testParentsAvailable(tree, file) {
		return 0, false
	}
	data, ok := readCandidate(tree, file, int64(min(budget, RouteTestBytes)))
	if !ok {
		return 0, false
	}
	var tests []goTestSpan
	visitTestRouteLiterals(file, data, func(key string, line int, basis string) {
		list, wanted := hits[key]
		if !wanted {
			return
		}
		// A suite name is often followed by the request itself. Prefer
		// the first method/path pair in this file, even in the last slot.
		if n := len(list); n > 0 && list[n-1].File == file {
			prev := list[n-1].Basis
			if prev == "method_call" || prev == "method_and_path" || (basis != "method_call" && basis != "method_and_path") {
				return
			}
			list = list[:n-1]
		} else if n >= 3 {
			return
		}
		c := TestCandidate{File: file, Line: line, Basis: basis}
		if strings.HasSuffix(file, "_test.go") {
			if tests == nil {
				tests = goTestFunctions(data)
			}
			for _, test := range tests {
				if test.start <= line && line <= test.end {
					c.Dir = path.Dir(file)
					c.Args = []string{"go", "test", "-count=1", "-run", "^" + test.name + "$", "."}
					break
				}
			}
		}
		hits[key] = append(list, c)
	})
	return len(data), true
}

type goTestSpan struct {
	name       string
	start, end int
}

var goTestName = regexp.MustCompile(`^Test[A-Z0-9_][A-Za-z0-9_]{0,127}$`)

// Suggest a selector only for ordinary top-level testing.T tests. Helpers,
// methods, aliases and unparsable files still have useful source locations.
func goTestFunctions(data []byte) []goTestSpan {
	set := token.NewFileSet()
	out := []goTestSpan{}
	f, err := parser.ParseFile(set, "", data, parser.SkipObjectResolution)
	if err != nil {
		return out
	}
	imported := false
	for _, imp := range f.Imports {
		if imp.Name == nil && imp.Path.Value == `"testing"` {
			imported = true
		}
	}
	if !imported {
		return out
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Type.TypeParams != nil ||
			fn.Type.Params.NumFields() != 1 || fn.Type.Results != nil || !goTestName.MatchString(fn.Name.Name) {
			continue
		}
		ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := ptr.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "T" {
			continue
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "testing" {
			continue
		}
		out = append(out, goTestSpan{fn.Name.Name, set.PositionFor(fn.Body.Pos(), false).Line, set.PositionFor(fn.Body.End(), false).Line})
	}
	return out
}

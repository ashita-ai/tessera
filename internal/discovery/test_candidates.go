package discovery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// TestCandidate is a request or literal in a test file. A fixture or a different
// service can use the same route. Never add these sites to the caller index.
type TestCandidate struct {
	Fixture        *TestPrefix `json:"fixture,omitempty"`
	AssertionLine  int         `json:"assertion_line,omitempty"`
	AssertedStatus int         `json:"asserted_status,omitempty"`
	Basis          string      `json:"basis"`
	Role           string      `json:"role,omitempty"`
	File           string      `json:"file"`
	Line           int         `json:"line"`
	Dir            string      `json:"cwd,omitempty"`
	Args           []string    `json:"argv,omitempty"`
}

func (c TestCandidate) rank() int {
	switch {
	case c.AssertionLine != 0:
		return 6
	case 200 <= c.AssertedStatus && c.AssertedStatus < 300:
		return 5
	case c.Role == "request_constructor":
		return 3
	case c.Role == "mock_handler":
		return 1
	case c.Basis == "method_call" || c.Basis == "method_and_path" || c.Basis == "pytest_base_url" || c.Basis == "pytest_template":
		return 2
	default:
		return 0
	}
}

// CompareTestCandidates prefers direct request syntax to weaker leads.
// Keep file proximity and discovery order for sites with the same basis.
func CompareTestCandidates(a, b TestCandidate) int { return b.rank() - a.rank() }

const RouteTestBytes = 256 << 10

// ReadRouteTest reads an eligible test under the same constraints for
// lightweight candidate selection and full tokenization.
func ReadRouteTest(tree fs.FS, file string, budget int) ([]byte, bool) {
	if !RouteTestFile(file) || !testParentsAvailable(tree, file) {
		return nil, false
	}
	return readCandidate(tree, file, int64(min(budget, RouteTestBytes)))
}

// MatchRouteTests retains one site per file per route. Only files already
// selected by the caller are eligible. No test bodies leave the scanner.
func MatchRouteTests(tree fs.FS, file string, budget int, hits map[string][]TestCandidate) (int, bool) {
	return (&RouteTestContext{}).Match(tree, file, budget, hits)
}

func (ctx *RouteTestContext) Match(tree fs.FS, file string, budget int, hits map[string][]TestCandidate) (int, bool) {
	data, ok := ReadRouteTest(tree, file, budget)
	if !ok {
		return 0, false
	}
	var tests []goTestSpan
	keep := func(key string, c TestCandidate) {
		list, wanted := hits[key]
		if !wanted {
			return
		}
		// Keep one site per file. Prefer request construction over a
		// capability check, mock or title even if the list is already full.
		replace := slices.IndexFunc(list, func(prev TestCandidate) bool { return prev.File == file })
		if replace < 0 && len(list) >= 3 {
			for i := range list {
				if replace < 0 || list[i].rank() <= list[replace].rank() {
					replace = i
				}
			}
		}
		if replace >= 0 {
			if list[replace].rank() >= c.rank() {
				return
			}
			list = slices.Delete(list, replace, replace+1)
		}
		if strings.HasSuffix(file, "_test.go") {
			if tests == nil {
				tests = goTestFunctions(data)
			}
			for _, test := range tests {
				if test.start <= c.Line && c.Line <= test.end {
					c.Dir = path.Dir(file)
					c.Args = []string{"go", "test", "-count=1", "-run", "^" + test.name + "$", "."}
					break
				}
			}
		}
		hits[key] = append(list, c)
	}
	if strings.HasSuffix(file, ".py") {
		ctx.pythonTests(file, data, hits, keep)
	} else {
		visitTestRouteLiterals(file, data, func(key string, line int, basis, role string) {
			keep(key, TestCandidate{File: file, Line: line, Basis: basis, Role: role})
		})
	}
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

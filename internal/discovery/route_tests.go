package discovery

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// AnnotateRouteTests adds sample candidate coordinates, never callers. A
// matching literal in a changed test file can be an assertion, a fixture or
// even a different service. It cannot establish that a removal is safe.
func AnnotateRouteTests(ctx context.Context, tree fs.FS, removed []RouteRemoval, files []string) {
	if len(removed) == 0 {
		return
	}
	lookup := map[string]*RouteRemoval{}
	for i := range removed {
		r := &removed[i]
		if _, exists := lookup[r.Route]; exists {
			lookup[r.Route] = nil
			continue
		}
		lookup[r.Route] = r
	}
	// This is optional discovery. Keep both reads and output bounded even
	// when an entire generated suite is replaced.
	const fileLimit = 256 << 10
	remaining, attempts := 4<<20, 128
	files = slices.Clone(files)
	slices.Sort(files)
	for _, file := range slices.Compact(files) {
		if ctx.Err() != nil || remaining <= 0 || attempts == 0 {
			return
		}
		if !RouteTestFile(file) {
			continue
		}
		attempts--
		if !testParentsAvailable(tree, file) {
			continue
		}
		data, ok := readCandidate(tree, file, int64(min(fileLimit, remaining)))
		if !ok {
			continue
		}
		remaining -= len(data)
		// Retain one location per changed test file and at most three files per
		// route. No strings or surrounding source from tests leave this scan.
		seen := map[string]bool{}
		visitTestRouteLiterals(file, data, func(key string, line int, _, _ string) {
			r := lookup[key]
			if r == nil || seen[key] || len(r.TestReferences) >= 3 {
				return
			}
			seen[key] = true
			r.TestReferences = append(r.TestReferences, fmt.Sprintf("%s:%d", file, line))
		})
	}
}

// RouteTestFile identifies test files supported by the literal route matcher.
func RouteTestFile(file string) bool {
	if !fs.ValidPath(file) {
		return false
	}
	if strings.HasSuffix(file, ".java") {
		// Include conventional unit and integration suites, not production
		// classes whose names happen to contain "Test" or end in "IT".
		for _, dir := range strings.Split(path.Dir(file), "/") {
			if dir == "test" || strings.HasSuffix(dir, "Test") || strings.HasSuffix(dir, "Tests") {
				return strings.HasSuffix(file, "Test.java") || strings.HasSuffix(file, "Tests.java") || strings.HasSuffix(file, "IT.java")
			}
		}
		return false
	}
	base := strings.ToLower(path.Base(file))
	if isTestFile(base) {
		switch path.Ext(base) {
		case ".py", ".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
			return true
		}
	}
	return false
}

func visitTestRouteLiterals(file string, data []byte, match func(string, int, string, string)) {
	ext := strings.ToLower(path.Ext(file))
	var imports map[string]jsClientMethod
	visit := func(ts []jsToken) {
		for i, t := range ts {
			if t.literal && t.value != "" {
				if key := testRouteLiteral(ts, i); isHTTPKey(key) {
					basis := testLiteralBasis(ts, i, ext)
					role := ""
					if ext == ".java" && basis == "method_and_path" && i >= 5 &&
						startsTokens(ts[i-5:], "new", "Request", "(") {
						role = "request_constructor"
					}
					if basis == "method_call" && i >= 4 && (i == 4 || !startsTokens(ts[i-5:], ".")) {
						obj := ts[i-4]
						if imp := imports[obj.value]; jsPlainProperty(obj) && imp.file == "msw" && (imp.name == "http" || imp.name == "rest") {
							role = "mock_handler"
						}
					}
					match(key, t.line, basis, role)
				}
			}
		}
	}
	switch ext {
	case ".py":
		pythonStatements(string(data), func(ts []jsToken, _ int) { visit(ts) })
	case ".go":
		visit(goTokens(string(data)))
		goPathValueTests(data, match)
	case ".java":
		visit(javaTokens(string(data)))
	default:
		tokens, _ := jsTokens(string(data))
		if strings.Contains(string(data), "msw") {
			imports = jsClientImports(tokens)
		}
		visit(tokens)
	}
}

// Classify only the syntax. A method call in a test can install a mock,
// make a request, or be unrelated to HTTP.
func testLiteralBasis(ts []jsToken, i int, ext string) string {
	if strings.HasPrefix(ts[i].value, "/") {
		if ts[i-1].value == "(" {
			return "method_call"
		}
		return "method_and_path"
	}
	if ext != ".py" && ext != ".go" && i >= 2 && ts[i-1].value == "(" {
		n := i - 2
		if n >= 2 && ts[n-1].value == "." && (ts[n].value == "only" || ts[n].value == "skip") {
			n -= 2
		}
		if !ts[n].literal {
			switch ts[n].value {
			case "describe":
				return "suite_title"
			case "it", "test":
				return "test_title"
			}
		}
	}
	return "route_literal"
}

// Explicit reads must not bypass parent checks on tracked working files.
func testParentsAvailable(tree fs.FS, file string) bool {
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		info, err := fs.Lstat(tree, dir)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// Require the complete literal route or an adjacent method and path. Do not
// substitute path parameters or infer a method from a bare URL.
func testRouteLiteral(ts []jsToken, i int) string {
	// Neither side of a concatenation identifies a complete route.
	if i > 0 && (ts[i-1].literal || ts[i-1].value == "+") {
		return ""
	}
	if i+1 < len(ts) && (ts[i+1].literal || ts[i+1].value == "+" || ts[i+1].value == "." || ts[i+1].value == "%") {
		return ""
	}
	value := ts[i].value
	if !strings.HasPrefix(value, "/") {
		return value
	}
	if i < 2 || ts[i-1].literal {
		return ""
	}
	before := ts[i-2]
	var method string
	switch ts[i-1].value {
	case ",":
		if before.literal {
			method = before.value
		} else if i >= 4 && ts[i-3].value == "." && ts[i-4].value == "http" && strings.HasPrefix(before.value, "Method") {
			method = strings.TrimPrefix(before.value, "Method")
		}
	case "(":
		if !before.literal && i >= 3 && ts[i-3].value == "." {
			method = before.value
		}
	}
	method = strings.ToUpper(method)
	if !isHTTPMethod(method) {
		return ""
	}
	return method + " " + value
}

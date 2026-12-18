package discovery

import (
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// TestPrefix points to the client construction and the literal that
// supplies its base path. The prefix itself never enters the caller graph.
type TestPrefix struct {
	File       string `json:"file"`
	ClientLine int    `json:"client_line"`
	PrefixLine int    `json:"prefix_line"`
}

type RouteTestContext struct {
	EnumValues map[string]string
	fixtures   map[string]map[string]fixturePaths
}

type fixturePaths struct {
	clientLine int
	fixed      jsToken
	byDir      map[string]jsToken
}

func (c *RouteTestContext) MarkFixture(file string) {
	if c.fixtures == nil {
		c.fixtures = map[string]map[string]fixturePaths{}
	}
	c.fixtures[file] = nil
}

func (c *RouteTestContext) ReadFixture(tree fs.FS, file string, budget int) (int, bool) {
	if path.Base(file) != "conftest.py" || !fs.ValidPath(file) || !testParentsAvailable(tree, file) {
		return 0, false
	}
	c.MarkFixture(file)
	data, ok := readCandidate(tree, file, int64(min(budget, RouteTestBytes)))
	if !ok {
		return 0, false
	}
	c.fixtures[file] = pytestFixtures(string(data))
	return len(data), true
}

func (f fixturePaths) resolve(file, src string) (string, *TestPrefix) {
	p := f.fixed
	if f.byDir != nil {
		p = f.byDir[path.Base(path.Dir(file))]
	}
	if !p.literal || p.value == "" || p.value == "/" || !strings.HasPrefix(p.value, "/") || strings.ContainsAny(p.value, "\\?#{}") {
		return "", nil
	}
	return strings.TrimSuffix(p.value, "/"), &TestPrefix{File: src, ClientLine: f.clientLine, PrefixLine: p.line}
}

func (c *RouteTestContext) prefix(file, fixture string, local map[string]fixturePaths) (string, *TestPrefix) {
	if f, ok := local[fixture]; ok {
		return f.resolve(file, file)
	}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		name := path.Join(dir, "conftest.py")
		if defs, exists := c.fixtures[name]; exists {
			if defs == nil {
				break
			}
			if f, ok := defs[fixture]; ok {
				return f.resolve(file, name)
			}
		}
		if dir == "." {
			break
		}
	}
	return "", nil
}

type fixtureFunc struct {
	fixture bool
	body    [][]jsToken
}

// Recognize explicit TestClient fixtures and one level of delegation
// through a generator. Keep unknown names to respect inner shadowing.
func pytestFixtures(src string) map[string]fixturePaths {
	names := map[string]fixturePaths{}
	constants := map[string]jsToken{}
	mappings := map[string]map[string]jsToken{}
	functions := map[string]*fixtureFunc{}
	var current *fixtureFunc
	var decorator, imported bool
	pythonStatements(src, func(ts []jsToken, indent int) {
		if indent > 0 {
			if current != nil && !ts[0].skipped {
				current.body = append(current.body, slices.Clone(ts))
			}
			return
		}
		current = nil
		if startsTokens(ts, "@", "pytest", ".", "fixture") || startsTokens(ts, "@", "fixture") {
			decorator = !slices.ContainsFunc(ts, func(t jsToken) bool { return t.value == "name" })
			return
		}
		if startsTokens(ts, "def") && len(ts) > 2 {
			name := ts[1].value
			names[name] = fixturePaths{}
			if _, seen := functions[name]; !seen {
				current = &fixtureFunc{fixture: decorator}
			}
			functions[name] = current
		}
		decorator = false
		if len(ts) == 6 && (startsTokens(ts, "from", "fastapi", ".", "testclient", "import", "TestClient") || startsTokens(ts, "from", "starlette", ".", "testclient", "import", "TestClient")) {
			imported = true
		}
		if name, rhs, _, ok := pyAssignRHS(ts); ok {
			names[name] = fixturePaths{}
			if _, seen := constants[name]; seen {
				delete(mappings, name)
				constants[name] = jsToken{}
				return
			}
			constants[name] = jsToken{}
			if len(rhs) == 1 && rhs[0].literal {
				constants[name] = rhs[0]
			}
			if len(rhs) > 1 && startsTokens(rhs, "{") && startsTokens(rhs[len(rhs)-1:], "}") {
				values := map[string]jsToken{}
				for _, kv := range jsCallParts(rhs[1 : len(rhs)-1]) {
					if len(kv) == 0 {
						continue
					}
					if len(kv) != 3 || !kv[0].literal || kv[1].value != ":" || !kv[2].literal {
						return
					}
					if _, duplicate := values[kv[0].value]; duplicate {
						return
					}
					values[kv[0].value] = kv[2]
				}
				mappings[name] = values
			}
		}
	})
	if !imported {
		return names
	}
	for name, fn := range functions {
		if fn == nil || !fn.fixture {
			continue
		}
		if len(fn.body) == 1 && len(fn.body[0]) > 3 && startsTokens(fn.body[0], "yield", "from") && startsTokens(fn.body[0][3:], "(") {
			fn = functions[fn.body[0][2].value]
			if fn == nil {
				continue
			}
		}
		base := fixtureBase(fn.body)
		fp := fixturePaths{}
		if len(base) == 1 {
			t := base[0]
			if !t.literal {
				t = constants[t.value]
			}
			if prefix, ok := fixtureURL(t); ok {
				fp.clientLine = base[0].line
				t.value = prefix
				fp.fixed = t
			}
		} else if len(base) == 2 && base[0].value == "f" && base[1].literal {
			parts := basePathCall.FindStringSubmatch(base[1].value)
			if parts == nil {
				continue
			}
			origin, ok := fixtureURL(constants[parts[1]])
			if !ok || origin != "" {
				continue
			}
			mapName := directoryMapping(functions[parts[2]])
			fp.clientLine = base[1].line
			fp.byDir = mappings[mapName]
		}
		names[name] = fp
	}
	return names
}

func fixtureURL(t jsToken) (string, bool) {
	u, err := url.Parse(t.value)
	if err != nil || !t.literal || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return "", false
	}
	return strings.TrimSuffix(u.Path, "/"), true
}

func fixtureBase(body [][]jsToken) []jsToken {
	var base []jsToken
	for i, ts := range body {
		if len(ts) < 4 || !startsTokens(ts[1:], "TestClient", "(") {
			continue
		}
		args, rest := jsArguments(ts[2:])
		switch ts[0].value {
		case "return", "yield":
			if len(rest) > 0 {
				return nil
			}
		case "with":
			if len(rest) != 3 || rest[0].value != "as" || i+1 >= len(body) || len(body[i+1]) != 2 || !startsTokens(body[i+1], "yield", rest[1].value) {
				return nil
			}
		default:
			continue
		}
		if base != nil {
			return nil
		}
		base = pyArg(jsCallParts(args), "base_url", false)
		if len(base) == 0 {
			return nil
		}
	}
	return base
}

// Resolve only directory selection from the pytest request path. A
// coincidental URL in a dictionary or a method name is insufficient.
var basePathCall = regexp.MustCompile(`^\{(\w+)\}\{(\w+)\(request\)\}$`)

func directoryMapping(fn *fixtureFunc) string {
	if fn == nil || len(fn.body) == 0 {
		return ""
	}
	vars := map[string]string{}
	for _, stmt := range fn.body[:len(fn.body)-1] {
		key, rhs, _, ok := pyAssignRHS(stmt)
		if !ok {
			return ""
		}
		switch {
		case len(rhs) == 5 && startsTokens(rhs, "request", ".", "path", ".", "parent"):
			vars[key] = "path"
		case len(rhs) == 10 && startsTokens(rhs, "os", ".", "path", ".", "dirname", "(", "request", ".", "path", ")"):
			vars[key] = "dir"
		case len(rhs) == 10 && vars[rhs[0].value] == "dir" && startsTokens(rhs[1:], ".", "split", "(") && rhs[4].literal && rhs[4].value == "/" && startsTokens(rhs[5:], ")", "[", "-", "1", "]"):
			vars[key] = "name"
		case directoryName(rhs, vars):
			vars[key] = "name"
		default:
			return ""
		}
	}
	last := fn.body[len(fn.body)-1]
	if len(last) < 7 || !startsTokens(last, "return") || !startsTokens(last[2:], ".", "get", "(") {
		return ""
	}
	args, rest := jsArguments(last[4:])
	parts := jsCallParts(args)
	if len(rest) != 0 || len(parts) < 1 || !directoryName(parts[0], vars) {
		return ""
	}
	return last[1].value
}

func directoryName(rhs []jsToken, vars map[string]string) bool {
	return (len(rhs) == 7 && startsTokens(rhs, "request", ".", "path", ".", "parent", ".", "name")) ||
		(len(rhs) == 3 && vars[rhs[0].value] == "path" && startsTokens(rhs[1:], ".", "name")) ||
		(len(rhs) == 1 && !rhs[0].literal && vars[rhs[0].value] == "name")
}

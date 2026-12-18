package discovery

import (
	"regexp"
	"strconv"
	"strings"
)

// For ordinary pytest functions, retain an exact selector and prefer an
// assertion mentioning the changed enum literal after the matching request.
// This locates a test to inspect. It does not prove the assertion uses the
// response or that the test was run.
var pytestName = regexp.MustCompile(`^(?:test_[A-Za-z0-9_]+|Test[A-Za-z0-9_]*)$`)
var pytestFile = regexp.MustCompile(`^(?:[A-Za-z0-9_][A-Za-z0-9_.-]*/)*[A-Za-z0-9_][A-Za-z0-9_.-]*\.py$`)
var pytestParameter = regexp.MustCompile(`^\{[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*\}$`)

// Accept a formatted segment only as a placeholder. A function call,
// query, path fragment or partial interpolation can change the URL shape.
func pytestTemplate(s string) string {
	if len(s) > 2048 || !strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\?#") {
		return ""
	}
	parts := strings.Split(s, "/")
	found := false
	for i, part := range parts {
		if !strings.ContainsAny(part, "{}") {
			continue
		}
		if i == 1 || !pytestParameter.MatchString(part) {
			return ""
		}
		parts[i] = "{}"
		found = true
	}
	if !found {
		return ""
	}
	return strings.Join(parts, "/")
}

type pytestHit struct {
	key  string
	site TestCandidate
}

// Keep an assertion only when it names a single result of a request
// or a direct r.json() binding in this test.
func (c *RouteTestContext) assertion(ts []jsToken, results map[string]*pytestHit) {
	var hit *pytestHit
	for i, t := range ts {
		if t.literal || i > 0 && ts[i-1].value == "." {
			continue
		}
		if m := results[t.value]; m != nil {
			if hit != nil && hit != m {
				return
			}
			hit = m
		}
	}
	if hit == nil {
		return
	}
	if len(ts) == 7 && results[ts[1].value] == hit && startsTokens(ts[2:], ".", "status_code", "=", "=") && !ts[6].literal {
		if n, err := strconv.Atoi(ts[6].value); err == nil && n >= 100 && n <= 599 {
			hit.site.AssertedStatus = n
		}
	}
	if v := c.EnumValues[hit.key]; v != "" && hit.site.AssertionLine == 0 {
		for _, t := range ts {
			if t.literal && t.value == v {
				hit.site.AssertionLine = t.line
				break
			}
		}
	}
}

func (c *RouteTestContext) pythonTests(file string, data []byte, hits map[string][]TestCandidate, keep func(string, TestCandidate)) {
	src := string(data)
	var local map[string]fixturePaths
	if strings.Contains(src, "fixture") {
		local = pytestFixtures(src)
	}
	shapes := map[string]string{}
	for key := range hits {
		if shape := routeShape(key); shape != key {
			if _, seen := shapes[shape]; seen {
				shapes[shape] = ""
			} else {
				shapes[shape] = key
			}
		}
	}
	var class, test string
	var indent int
	var args map[string]bool
	results := map[string]*pytestHit{}
	var pending []*pytestHit
	flush := func() {
		for _, m := range pending {
			keep(m.key, m.site)
		}
		pending = pending[:0]
		clear(results)
	}
	pythonStatements(src, func(ts []jsToken, level int) {
		if test != "" && level <= indent {
			flush()
			test = ""
			args = nil
		}
		if level == 0 {
			class = ""
			if len(ts) > 2 && startsTokens(ts, "class") && strings.HasPrefix(ts[1].value, "Test") && pytestName.MatchString(ts[1].value) {
				class = ts[1].value
			}
		}
		if (level == 0 || class != "") && len(ts) > 3 && startsTokens(ts, "def") && strings.HasPrefix(ts[1].value, "test_") && pytestName.MatchString(ts[1].value) && startsTokens(ts[2:], "(") {
			flush()
			test = ts[1].value
			if class != "" {
				test = class + "::" + test
			}
			indent = level
			args = map[string]bool{}
			params, _ := jsArguments(ts[2:])
			for _, arg := range jsCallParts(params) {
				if len(arg) == 1 || len(arg) > 2 && arg[1].value == ":" {
					args[arg[0].value] = true
				}
			}
			return
		}
		name, rhs, _, assigned := pyAssignRHS(ts)
		if assigned {
			delete(args, name)
			if len(rhs) == 5 && startsTokens(rhs[1:], ".", "json", "(", ")") && !rhs[0].literal {
				results[name] = results[rhs[0].value]
			} else {
				delete(results, name)
			}
		}
		if test != "" && startsTokens(ts, "assert") {
			c.assertion(ts, results)
		}
		for i, t := range ts {
			if !t.literal || t.value == "" {
				continue
			}
			pos := i
			formatted := i >= 5 && startsTokens(ts[i-2:], "(", "f")
			key := testRouteLiteral(ts, i)
			if formatted {
				pos--
				if !args[ts[pos-4].value] || ts[pos-3].value != "." || i+1 >= len(ts) || (ts[i+1].value != ")" && ts[i+1].value != ",") {
					continue
				}
				sub := pytestTemplate(t.value)
				if sub == "" {
					continue
				}
				key = strings.ToUpper(ts[pos-2].value) + " " + sub
			}
			if !isHTTPKey(key) {
				continue
			}
			site := TestCandidate{File: file, Line: t.line, Basis: testLiteralBasis(ts, i, ".py")}
			if (formatted || site.Basis == "method_call") && pos >= 4 && args[ts[pos-4].value] && (pos == 4 || ts[pos-5].value != ".") {
				if prefix, src := c.prefix(file, ts[pos-4].value, local); src != nil {
					method, sub, _ := strings.Cut(key, " ")
					key = method + " " + prefix + sub
					site.Fixture = src
					site.Basis = "pytest_base_url"
				}
			}
			if formatted {
				key = shapes[key]
				site.Basis = "pytest_template"
			}
			if _, ok := hits[key]; !ok {
				continue
			}
			if test == "" {
				keep(key, site)
				continue
			}
			if pytestFile.MatchString(file) && len(file)+len(test) <= 512 {
				// Starting inside the test directory can hide the very
				// ancestor conftest.py that supplies this client.
				site.Dir = "."
				site.Args = []string{"python", "-m", "pytest", "--", file + "::" + test}
			}
			m := &pytestHit{key, site}
			if assigned && pos >= 4 && len(rhs) == len(ts)-pos+4 && (site.Basis == "method_call" || site.Fixture != nil || formatted) {
				_, rest := jsArguments(ts[pos-1:])
				if len(rest) == 0 || len(rest) == 4 && startsTokens(rest, ".", "json", "(", ")") {
					results[name] = m
				}
			}
			pending = append(pending, m)
		}
	})
	flush()
}

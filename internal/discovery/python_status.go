package discovery

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// A possible raise is kept only if the exception and status bindings are
// still unambiguous after the entire module and function have been read.
type pyRaise struct {
	line, status    int
	name, qualifier string
}

type pyStatusFunction struct {
	line       int
	hidden     map[string]bool
	raises     []pyRaise
	factory    bool
	statements int
	returned   pyRaise
}

type pyStatusModule struct {
	imports pyScope
	hidden  map[string]bool
	funcs   map[string]*pyStatusFunction
}

func (m *pyStatusModule) visible(fn *pyStatusFunction, r pyRaise) bool {
	for _, name := range []string{r.name, r.qualifier} {
		if name != "" && (m.hidden[name] || fn.hidden[name]) {
			return false
		}
	}
	return true
}

func (m *pyStatusModule) sites(span HandlerSpan) []HTTPStatusWrite {
	fn := m.funcs[span.Name]
	if fn == nil || fn.line < span.Start || fn.line > span.End {
		return nil
	}
	var writes []HTTPStatusWrite
	for _, r := range fn.raises {
		if r.line > span.End || !m.visible(fn, r) {
			continue
		}
		w := HTTPStatusWrite{Status: r.status, Line: r.line, File: span.File, Writer: "HTTPException"}
		if w.Status == 0 {
			helper := m.funcs[r.name]
			if helper == nil || !helper.factory || helper.statements != 1 || helper.returned.status == 0 || !m.visible(helper, helper.returned) {
				continue
			}
			w.Writer = strings.Clone(r.name)
			w.Status, w.ConstructedAt = helper.returned.status, helper.returned.line
		}
		writes = append(writes, w)
	}
	slices.SortStableFunc(writes, func(a, b HTTPStatusWrite) int { return cmp.Compare(b.Status/100, a.Status/100) })
	return writes
}

// Restrict factories to a non-decorated synchronous function with no
// arguments and one return. Exception handlers and middleware can still
// replace the response. Neither a call nor a raise proves a runtime status.
func indexPythonStatus(file, src string, locations map[int]string, spans map[string]HandlerSpan, writes map[string][]HTTPStatusWrite) {
	m := pyStatusModule{imports: pyScope{names: map[string]pyBinding{}}, hidden: map[string]bool{}, funcs: map[string]*pyStatusFunction{}}
	var current *pyStatusFunction
	var nested int
	var decorator, invalid bool
	pythonStatementLines(src, func(ts []jsToken, indent, end int) {
		if invalid {
			return
		}
		if startsTokens(ts, "from") && ts[len(ts)-1].value == "*" {
			invalid = true
			return
		}
		if indent == 0 {
			current, nested = nil, 0
			decorated := decorator
			decorator = startsTokens(ts, "@")
			if startsTokens(ts, "from") {
				s := pyScope{names: map[string]pyBinding{}}
				s.fromImport(file, ts[1:])
				for name, b := range s.names {
					if _, exists := m.imports.names[name]; exists || m.funcs[name] != nil {
						m.hidden[name] = true
					}
					m.imports.names[name] = b
				}
				return
			}
			if name, params, _, ok := pyDefHeader(ts); ok {
				if _, exists := m.funcs[name]; exists || m.imports.names[name].module != "" {
					m.hidden[name] = true
				}
				current = &pyStatusFunction{line: ts[0].line, hidden: map[string]bool{}, factory: !decorated && startsTokens(ts, "def") && len(params) == 0}
				m.funcs[name] = current
				for _, p := range params {
					if param, ok := pyParamName(p); ok {
						current.hidden[param] = true
					}
				}
				return
			}
			pyStatusShadow(ts, m.hidden)
			return
		}
		if current == nil {
			// Module-level conditional imports and reassignments can
			// shadow a framework binding even after the route is defined.
			pyStatusShadow(ts, m.hidden)
			return
		}
		if nested != 0 && indent > nested {
			return
		}
		nested = 0
		current.statements++
		pyStatusShadow(ts, current.hidden)
		part, _ := pySkipAsync(ts)
		if startsTokens(part, "def") || startsTokens(part, "class") {
			nested = indent
			return
		}
		if startsTokens(ts, "raise") {
			if r := m.exception(ts[1:], true); r.name != "" {
				current.raises = append(current.raises, r)
			}
		} else if current.factory && startsTokens(ts, "return") {
			current.returned = m.exception(ts[1:], false)
		}
	})
	if invalid {
		return
	}
	seen := map[HandlerSpan][]HTTPStatusWrite{}
	for _, loc := range locations {
		span, ok := spans[loc]
		if !ok || m.hidden[span.Name] {
			continue
		}
		sites, indexed := seen[span]
		if !indexed {
			sites = m.sites(span)
			seen[span] = sites
		}
		if len(sites) > 0 {
			writes[loc] = sites
		}
	}
}

// Shadow only names that can change the selected binding. Keyword
// arguments such as status= in a function call do not bind local names.
func pyStatusShadow(ts []jsToken, hidden map[string]bool) {
	ts, _ = pySkipAsync(ts)
	if len(ts) < 2 {
		return
	}
	if startsTokens(ts, "def") || startsTokens(ts, "class") || startsTokens(ts, "del") || startsTokens(ts, "global") || startsTokens(ts, "nonlocal") {
		hidden[ts[1].value] = true
	}
	imp := startsTokens(ts, "import") || startsTokens(ts, "from")
	for i, t := range ts {
		if t.literal || t.skipped || !jsName.MatchString(t.value) {
			continue
		}
		if imp || i > 0 && (startsTokens(ts[i-1:], "as") || startsTokens(ts[i-1:], "for")) || startsTokens(ts[i+1:], ":", "=") {
			hidden[t.value] = true
		}
	}
	// Check each assignment target, including tuple unpacking, imported
	// attributes and chained assignment. Ignore equality comparisons.
	depth, start := 0, 0
	for i, t := range ts {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case "=":
			if depth != 0 || i == 0 || startsTokens(ts[i+1:], "=") || strings.Contains("=!<>", ts[i-1].value) {
				continue
			}
			for _, target := range ts[start:i] {
				if !target.literal && !target.skipped && jsName.MatchString(target.value) {
					hidden[target.value] = true
				}
			}
			start = i + 1
		}
	}
	if startsTokens(ts[1:], ":") {
		hidden[ts[0].value] = true
	}
}

func (m *pyStatusModule) exception(ts []jsToken, raised bool) pyRaise {
	if len(ts) < 3 || ts[0].literal || ts[0].skipped || !startsTokens(ts[1:], "(") {
		return pyRaise{}
	}
	args, rest := jsArguments(ts[1:])
	if args == nil || len(rest) > 0 && !(raised && len(rest) == 2 && startsTokens(rest, "from")) {
		return pyRaise{}
	}
	name := ts[0].value
	b := m.imports.names[name]
	if raised && len(args) == 0 && b.module == "" && len(name) <= 64 && jsName.MatchString(name) {
		return pyRaise{line: ts[0].line, name: name}
	}
	if b.name != "HTTPException" || (b.module != "fastapi" && b.module != "fastapi/exceptions" && b.module != "starlette/exceptions") {
		return pyRaise{}
	}
	var code []jsToken
	for i, p := range pySplitTopLevel(args, ",") {
		if len(p) == 0 || startsTokens(p, "*") {
			return pyRaise{}
		}
		if startsTokens(p, "status_code", "=") {
			if code != nil {
				return pyRaise{}
			}
			code = p[2:]
		} else if i == 0 && !startsTokens(p[1:], "=") {
			code = p
		}
	}
	if len(code) == 0 || code[0].literal || code[0].skipped {
		return pyRaise{}
	}
	r := pyRaise{line: ts[0].line, name: name}
	switch {
	case len(code) == 1 && len(code[0].value) == 3 && code[0].value[0] >= '4' && code[0].value[0] <= '5':
		r.status, _ = strconv.Atoi(code[0].value)
	case len(code) == 3 && startsTokens(code[1:], ".") && !code[2].literal && !code[2].skipped:
		r.qualifier = code[0].value
		alias := m.imports.names[r.qualifier]
		if alias.name == "status" && (alias.module == "fastapi" || alias.module == "starlette") {
			r.status = pyStatusCodes[code[2].value]
		}
	case len(code) == 1:
		r.qualifier = code[0].value
		alias := m.imports.names[r.qualifier]
		if alias.module == "starlette/status" || alias.module == "fastapi/status" {
			r.status = pyStatusCodes[alias.name]
		}
	}
	if r.status < 400 || r.status >= 600 {
		return pyRaise{}
	}
	return r
}

// Verify the full constant, including aliases used by older Starlette
// versions. The digits alone are insufficient to identify a status.
var pyStatusCodes = map[string]int{
	"HTTP_400_BAD_REQUEST":                     400,
	"HTTP_401_UNAUTHORIZED":                    401,
	"HTTP_402_PAYMENT_REQUIRED":                402,
	"HTTP_403_FORBIDDEN":                       403,
	"HTTP_404_NOT_FOUND":                       404,
	"HTTP_405_METHOD_NOT_ALLOWED":              405,
	"HTTP_406_NOT_ACCEPTABLE":                  406,
	"HTTP_407_PROXY_AUTHENTICATION_REQUIRED":   407,
	"HTTP_408_REQUEST_TIMEOUT":                 408,
	"HTTP_409_CONFLICT":                        409,
	"HTTP_410_GONE":                            410,
	"HTTP_411_LENGTH_REQUIRED":                 411,
	"HTTP_412_PRECONDITION_FAILED":             412,
	"HTTP_413_CONTENT_TOO_LARGE":               413,
	"HTTP_413_REQUEST_ENTITY_TOO_LARGE":        413,
	"HTTP_414_URI_TOO_LONG":                    414,
	"HTTP_414_REQUEST_URI_TOO_LONG":            414,
	"HTTP_415_UNSUPPORTED_MEDIA_TYPE":          415,
	"HTTP_416_RANGE_NOT_SATISFIABLE":           416,
	"HTTP_416_REQUESTED_RANGE_NOT_SATISFIABLE": 416,
	"HTTP_417_EXPECTATION_FAILED":              417,
	"HTTP_418_IM_A_TEAPOT":                     418,
	"HTTP_421_MISDIRECTED_REQUEST":             421,
	"HTTP_422_UNPROCESSABLE_CONTENT":           422,
	"HTTP_422_UNPROCESSABLE_ENTITY":            422,
	"HTTP_423_LOCKED":                          423,
	"HTTP_424_FAILED_DEPENDENCY":               424,
	"HTTP_425_TOO_EARLY":                       425,
	"HTTP_426_UPGRADE_REQUIRED":                426,
	"HTTP_428_PRECONDITION_REQUIRED":           428,
	"HTTP_429_TOO_MANY_REQUESTS":               429,
	"HTTP_431_REQUEST_HEADER_FIELDS_TOO_LARGE": 431,
	"HTTP_451_UNAVAILABLE_FOR_LEGAL_REASONS":   451,
	"HTTP_500_INTERNAL_SERVER_ERROR":           500,
	"HTTP_501_NOT_IMPLEMENTED":                 501,
	"HTTP_502_BAD_GATEWAY":                     502,
	"HTTP_503_SERVICE_UNAVAILABLE":             503,
	"HTTP_504_GATEWAY_TIMEOUT":                 504,
	"HTTP_505_HTTP_VERSION_NOT_SUPPORTED":      505,
	"HTTP_506_VARIANT_ALSO_NEGOTIATES":         506,
	"HTTP_507_INSUFFICIENT_STORAGE":            507,
	"HTTP_508_LOOP_DETECTED":                   508,
	"HTTP_510_NOT_EXTENDED":                    510,
	"HTTP_511_NETWORK_AUTHENTICATION_REQUIRED": 511,
}

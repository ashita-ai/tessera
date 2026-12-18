package discovery

import (
	"cmp"
	"go/ast"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
)

// SDKRequest is a possible request in a library shipped alongside a server.
// No evidence here identifies an application using the library or establishes
// where the client is pointed. Never promote these rows to dependencies.
type SDKRequest struct {
	Name       string `json:"name"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Definition int    `json:"definition_line"`
	Transport  int    `json:"transport_line,omitempty"`
}

type sdkRequest struct {
	key  string
	site SDKRequest
}

// SDKRequestFile lets history consider edits to possible request sites
// without interpreting SDK code as a server registration.
func SDKRequestFile(file string) bool {
	name := strings.ToLower(file)
	switch path.Ext(name) {
	case ".go", ".py", ".ts", ".tsx", ".js", ".mjs", ".cjs", ".jsx":
		return !isTestFile(path.Base(name)) && sdkSource(name)
	}
	return false
}

func sdkSource(file string) bool {
	ok := false
	for p := range strings.SplitSeq(path.Dir(file), "/") {
		switch strings.ToLower(p) {
		case "sdk", "sdks":
			ok = true
		case "doc", "docs", "test", "tests", "example", "examples", "samples", "generated", "fixtures", "vendor":
			return false
		}
	}
	return ok
}

// Match only an unambiguous registration on the same service. Matching the
// literal segments is deliberately weaker than resolving an HTTP destination.
func (sig *codeSignals) matchSDKRequests() map[string][]SDKRequest {
	if len(sig.sdkRequests) == 0 {
		return nil
	}
	routes := map[string]string{}
	for k := range sig.locations {
		shape := routeShape(k)
		if _, exists := routes[shape]; exists || sig.duplicateRoutes[k] {
			routes[shape] = ""
		} else {
			routes[shape] = k
		}
	}
	out := map[string][]SDKRequest{}
	for _, candidate := range sig.sdkRequests {
		if route := routes[candidate.key]; route != "" {
			out[route] = append(out[route], candidate.site)
		}
	}
	for route, rows := range out {
		slices.SortFunc(rows, func(a, b SDKRequest) int {
			if n := strings.Compare(a.File, b.File); n != 0 {
				return n
			}
			return cmp.Or(cmp.Compare(a.Line, b.Line), strings.Compare(a.Name, b.Name))
		})
		out[route] = slices.Compact(rows)
	}
	return out
}

func (sig *codeSignals) goSDKRequests(file string, fset *token.FileSet, f *ast.File, calls []httpCall) {
	if len(calls) == 0 || !sdkSource(file) {
		return
	}
	for _, c := range calls {
		if c.host != "" || c.env != "" || !strings.HasPrefix(c.location, file+":") {
			continue
		}
		line, err := strconv.Atoi(c.location[len(file)+1:])
		if err != nil {
			continue
		}
		i, _ := slices.BinarySearchFunc(f.Decls, line, func(decl ast.Decl, line int) int {
			return fset.PositionFor(decl.End(), false).Line - line
		})
		if i >= len(f.Decls) {
			continue
		}
		fn, ok := f.Decls[i].(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || !fn.Name.IsExported() {
			continue
		}
		receiver := localTypeName(fn.Recv.List[0].Type)
		start := fset.PositionFor(fn.Pos(), false).Line
		if !strings.HasSuffix(receiver, "Client") || start > line {
			continue
		}
		site := SDKRequest{Name: receiver + "." + fn.Name.Name, File: file, Definition: start, Line: line}
		sig.sdkRequests = append(sig.sdkRequests, sdkRequest{routeShape(c.key), site})
	}
}

// For Python and TypeScript clients, require a public method using a literal
// relative path and a same-class helper that forwards path with that verb.
type sdkClass struct {
	file, name string
	transports map[string]int
	requests   []sdkRequest
}

func (c *sdkClass) forward(method string, line int) {
	if c.transports == nil {
		c.transports = map[string]int{}
	}
	if _, exists := c.transports[method]; exists {
		line = 0
	}
	c.transports[method] = line
}

func (c *sdkClass) request(name string, def int, method string, arg jsToken) {
	if !arg.literal || arg.escaped || !strings.HasPrefix(arg.value, "/") || strings.HasPrefix(arg.value, "//") || strings.ContainsAny(arg.value, "?#\\") || len(arg.value) > 256 {
		return
	}
	site := SDKRequest{Name: c.name + "." + name, File: c.file, Definition: def, Line: arg.line}
	c.requests = append(c.requests, sdkRequest{method + " " + routeShape(arg.value), site})
}

func (sig *codeSignals) addSDKClass(c sdkClass) {
	for _, r := range c.requests {
		verb, _, _ := strings.Cut(r.key, " ")
		if line := c.transports[verb]; line > 0 {
			r.site.Transport = line
			sig.sdkRequests = append(sig.sdkRequests, r)
		}
	}
}

func (sig *codeSignals) pythonSDKRequests(file, src string) {
	if !sdkSource(file) || !strings.Contains(src, "self._") || pythonSDKHeader.MatchString(src[:min(8192, len(src))]) {
		return
	}
	var class sdkClass
	var depth, def int
	var name, helper string
	pythonStatements(src, func(ts []jsToken, indent int) {
		if indent == 0 {
			sig.addSDKClass(class)
			class = sdkClass{}
			depth = 0
			if len(ts) >= 3 && startsTokens(ts, "class") && jsName.MatchString(ts[1].value) && strings.HasSuffix(ts[1].value, "Client") {
				class = sdkClass{name: ts[1].value, file: file}
			}
			return
		}
		if class.name == "" {
			return
		}
		if depth == 0 {
			depth = indent
		}
		if startsTokens(ts, "async") {
			ts = ts[1:]
		}
		if indent == depth {
			name, helper = "", ""
			if len(ts) < 5 || !startsTokens(ts, "def") || !jsName.MatchString(ts[1].value) || !startsTokens(ts[2:], "(", "self") {
				return
			}
			name, def = ts[1].value, ts[0].line
			if strings.HasPrefix(name, "_") && startsTokens(ts[4:], ",", "path") {
				helper = strings.TrimPrefix(name, "_")
			}
			return
		}
		if startsTokens(ts, "def") || startsTokens(ts, "class") {
			name, helper = "", ""
		}
		if name == "" {
			return
		}
		for i := range ts {
			t := ts[i:]
			if !startsTokens(t, "self", ".") || i > 0 && startsTokens(ts[i-1:], ".") {
				continue
			}
			if helper != "" {
				if len(t) >= 9 && startsTokens(t[2:], "_client", ".", helper, "(", "f") &&
					t[7].literal && t[7].value == "{self.base_url}{path}" &&
					(startsTokens(t[8:], ",") || startsTokens(t[8:], ")")) {
					class.forward(strings.ToUpper(helper), t[0].line)
				}
				continue
			}
			if strings.HasPrefix(name, "_") || len(t) < 6 || t[2].literal || !strings.HasPrefix(t[2].value, "_") || !startsTokens(t[3:], "(") {
				continue
			}
			verb := strings.ToUpper(t[2].value[1:])
			if !isHTTPMethod(verb) {
				continue
			}
			args := t[4:]
			if startsTokens(args, "f") {
				args = args[1:]
			} else if strings.ContainsAny(args[0].value, "{}") {
				continue
			}
			if len(args) >= 2 && (startsTokens(args[1:], ",") || startsTokens(args[1:], ")")) {
				class.request(name, def, verb, args[0])
			}
		}
	})
	sig.addSDKClass(class)
}

func (sig *codeSignals) jsSDKRequests(file string, ts []jsToken) {
	ends := jsMatchDelims(ts)
	for i := 0; i+2 < len(ts); i++ {
		if !startsTokens(ts[i:], "class") || !jsName.MatchString(ts[i+1].value) || !strings.HasSuffix(ts[i+1].value, "Client") || !startsTokens(ts[i+2:], "{") {
			continue
		}
		end := ends[i+2]
		if end < 0 {
			continue
		}
		class := sdkClass{name: ts[i+1].value, file: file}
		jsClassMethods(ts, i+3, end, func(name string, line int, args, body []jsToken, _ int) {
			if verb := strings.ToUpper(name); isHTTPMethod(verb) && startsTokens(args, "path") {
				class.jsTransport(verb, body)
				return
			}
			for k := 0; k+3 < len(body); k++ {
				if !startsTokens(body[k:], "this", ".") || k > 0 && startsTokens(body[k-1:], ".") {
					continue
				}
				verb := strings.ToUpper(body[k+2].value)
				if !isHTTPMethod(verb) {
					continue
				}
				arg := jsSkipGenerics(body, k+3)
				if arg+2 < len(body) && startsTokens(body[arg:], "(") && (startsTokens(body[arg+2:], ",") || startsTokens(body[arg+2:], ")")) {
					class.request(name, line, verb, body[arg+1])
				}
			}
		})
		sig.addSDKClass(class)
		i = end
	}
}

func (c *sdkClass) jsTransport(verb string, body []jsToken) {
	for i, t := range body {
		if !startsTokens(body[i:], "fetch", "(") || i > 0 && startsTokens(body[i-1:], ".") {
			continue
		}
		args, _ := jsArguments(body[i+1:])
		if len(args) == 0 || !args[0].baseAndPath || len(args) > 1 && !startsTokens(args[1:], ",", "{") {
			continue
		}
		if jsRequestMethod(args, "") == verb && !hasSDKOverride(args) {
			c.forward(verb, t.line)
		}
	}
}

func hasSDKOverride(args []jsToken) bool {
	methods := 0
	for i := range args {
		if startsTokens(args[i:], ".", ".", ".") || startsTokens(args[i:], "[") {
			return true
		}
		if args[i].value == "method" {
			methods++
			if methods > 1 || !startsTokens(args[i+1:], ":") {
				return true
			}
		}
	}
	return false
}

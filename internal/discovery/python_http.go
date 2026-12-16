package discovery

import (
	"fmt"
	"regexp"
	"strings"
)

// Track literal client URLs separately from route definitions. Flask
// factories frequently assign app.config after defining the handlers that
// use it. Resolve those references only after seeing the complete scope.
type pyURL struct {
	raw, env, ref string
}

type pyClientScope struct {
	parent  *pyClientScope
	indent  int
	clients map[string]string // "." for a module, verb for a directly imported function, "" for shadowing
	values  map[string]pyURL
}

func newClientScope(parent *pyClientScope, indent int) *pyClientScope {
	return &pyClientScope{parent: parent, indent: indent, clients: map[string]string{}, values: map[string]pyURL{}}
}

func (s *pyClientScope) client(name string) string {
	for ; s != nil; s = s.parent {
		if method, known := s.clients[name]; known {
			return method
		}
	}
	return ""
}

func pyVerb(name string) string {
	verb := strings.ToUpper(name)
	if isHTTPMethod(verb) && name == strings.ToLower(verb) && verb != "TRACE" {
		return verb
	}
	return ""
}

func (s *pyClientScope) bind(name, client string) {
	s.clients[name] = client
	s.values[name] = pyURL{}
}

func (s *pyClientScope) imports(ts []jsToken) {
	from := startsTokens(ts, "from")
	module := ""
	if from {
		if len(ts) < 4 {
			return
		}
		if startsTokens(ts[2:], "import") {
			module = ts[1].value
		}
		for len(ts) > 0 && !startsTokens(ts, "import") {
			ts = ts[1:]
		}
		if len(ts) == 0 {
			return
		}
	}
	for _, part := range jsCallParts(ts[1:]) {
		if len(part) == 0 {
			continue
		}
		name := part[0].value
		if len(part) == 3 && startsTokens(part[1:], "as") {
			name = part[2].value
		} else if len(part) != 1 {
			continue
		}
		client := ""
		if from {
			if module == "requests" || module == "httpx" {
				client = pyVerb(part[0].value)
			}
		} else if part[0].value == "requests" || part[0].value == "httpx" {
			client = "."
		}
		s.bind(name, client)
	}
}

func (s *pyClientScope) resolve(u pyURL) (pyURL, bool) {
	for depth := 0; u.ref != ""; depth++ {
		if depth >= 8 {
			return pyURL{}, false
		}
		var base pyURL
		found := false
		receiver, _, config := strings.Cut(u.ref, ".config:")
		for ; s != nil; s = s.parent {
			if base, found = s.values[u.ref]; found {
				break
			}
			if _, local := s.values[receiver]; config && local {
				return pyURL{}, false
			}
		}
		if !found || base == (pyURL{}) || len(base.raw)+len(u.raw) > 2048 {
			return pyURL{}, false
		}
		base.raw += u.raw
		u = base
	}
	if u.env != "" {
		return u, strings.HasPrefix(u.raw, "/")
	}
	// Python HTTP clients require an absolute address. Do not match a
	// relative or unresolved origin to a service by path alone.
	return u, strings.HasPrefix(u.raw, "http://") || strings.HasPrefix(u.raw, "https://")
}

func analyzePythonHTTP(sig *codeSignals, file, src string) {
	if !strings.Contains(src, "requests") && !strings.Contains(src, "httpx") {
		return
	}
	type call struct {
		scope  *pyClientScope
		url    pyURL
		method string
		line   int
	}
	var calls []call
	s := newClientScope(nil, -1)
	pythonStatements(src, func(ts []jsToken, indent int) {
		for s.parent != nil && s.indent >= indent {
			s = s.parent
		}
		ts, _ = pySkipAsync(ts)
		if len(ts) == 0 || ts[0].literal || ts[0].skipped {
			return
		}
		if name, params, _, ok := pyDefHeader(ts); ok {
			s.bind(name, "")
			s = newClientScope(s, indent)
			for _, part := range params {
				if pname, ok := pyParamName(part); ok {
					s.bind(pname, "")
				}
			}
			return
		}
		if startsTokens(ts, "def") || startsTokens(ts, "class") {
			if len(ts) < 2 {
				return
			}
			s.bind(ts[1].value, "")
			s = newClientScope(s, indent)
			return
		}
		if startsTokens(ts, "import") || startsTokens(ts, "from") {
			s.imports(ts)
			return
		}
		if len(ts) >= 3 && startsTokens(ts[1:], "=") && !startsTokens(ts[2:], "=") {
			name := ts[0].value
			s.clients[name] = ""
			s.assign(name, ts[2:])
		} else if len(ts) > 7 && startsTokens(ts[6:], "=") {
			if key := pyConfigKey(ts[:6]); key != "" {
				s.assign(key, ts[7:])
			}
		}
		for i, t := range ts {
			if t.literal || i+2 >= len(ts) || i > 0 && ts[i-1].value == "." {
				continue
			}
			method := s.client(t.value)
			args := ts[i+1:]
			if method == "." && startsTokens(args, ".") {
				method = pyVerb(args[1].value)
				args = args[2:]
			}
			if method == "" || method == "." || !startsTokens(args, "(") {
				continue
			}
			raw, _ := jsArguments(args)
			address := pyURLExpr(pyArg(jsCallParts(raw), "url", true), 0)
			if address != (pyURL{}) {
				calls = append(calls, call{s, address, method, t.line})
			}
		}
	})
	for _, c := range calls {
		if u, ok := c.scope.resolve(c.url); ok {
			sig.addCall(c.method, u.raw, u.env, fmt.Sprintf("%s:%d", file, c.line))
		}
	}
}

func (s *pyClientScope) assign(key string, expr []jsToken) {
	if _, exists := s.values[key]; exists {
		s.values[key] = pyURL{}
		return
	}
	s.values[key] = pyURLExpr(expr, 0)
}

func pyConfigKey(t []jsToken) string {
	if len(t) == 6 && !t[0].literal && startsTokens(t[1:], ".", "config", "[") && t[4].literal && t[5].value == "]" {
		return t[0].value + ".config:" + t[4].value
	}
	return ""
}

// Return an address only for supported, bounded expressions. Arguments
// used as path values are placeholders and never become evidence.
func pyURLExpr(ts []jsToken, depth int) pyURL {
	if len(ts) == 0 || depth > 5 || len(ts) > 512 {
		return pyURL{}
	}
	if len(ts) == 1 {
		if ts[0].literal {
			return pyURL{raw: ts[0].value}
		}
		if jsName.MatchString(ts[0].value) {
			return pyURL{ref: ts[0].value}
		}
		return pyURL{}
	}
	if key := pyConfigKey(ts); key != "" {
		return pyURL{ref: key}
	}
	if len(ts) >= 6 && ts[len(ts)-2].literal {
		access := ts[:len(ts)-2]
		end := ts[len(ts)-1].value
		if end == ")" && (len(access) == 6 && startsTokens(access, "os", ".", "environ", ".", "get", "(") ||
			len(access) == 4 && startsTokens(access, "os", ".", "getenv", "(")) ||
			end == "]" && len(access) == 4 && startsTokens(access, "os", ".", "environ", "[") {
			return pyURL{env: ts[len(ts)-2].value}
		}
	}
	if ts[0].literal && startsTokens(ts[1:], ".", "format", "(") {
		args, rest := jsArguments(ts[3:])
		if args == nil || len(rest) > 0 {
			return pyURL{}
		}
		parts := jsCallParts(args)
		return pyFormatURL(ts[0].value, parts, depth+1)
	}
	if len(ts) == 2 && ts[0].value == "f" && ts[1].literal {
		return pyFString(ts[1].value, depth+1)
	}
	if len(ts) > 2 && ts[len(ts)-2].value == "+" && ts[len(ts)-1].literal && strings.HasPrefix(ts[len(ts)-1].value, "/") {
		if base := pyURLExpr(ts[:len(ts)-2], depth+1); base != (pyURL{}) {
			base.raw += ts[len(ts)-1].value
			return base
		}
	}
	return pyURL{}
}

func pyFormatURL(pattern string, args [][]jsToken, depth int) pyURL {
	if len(args) == 0 || strings.Count(pattern, "{}") != len(args) {
		return pyURL{}
	}
	prefix, rest, _ := strings.Cut(pattern, "{}")
	if prefix != "" && prefix != "http://" && prefix != "https://" {
		if !strings.Contains(strings.TrimPrefix(strings.TrimPrefix(prefix, "https://"), "http://"), "/") {
			return pyURL{}
		}
		return pyURL{raw: pattern}
	}
	base := pyURLExpr(args[0], depth)
	if base == (pyURL{}) || !strings.HasPrefix(rest, "/") {
		return pyURL{}
	}
	if prefix != "" && base.env == "" {
		return pyURL{}
	}
	base.raw += rest
	return base
}

var pyInterpolation = regexp.MustCompile(`\{([^{}]+)\}`)

func pyFString(raw string, depth int) pyURL {
	if len(raw) > 2048 || strings.Contains(raw, "{{") {
		return pyURL{}
	}
	var args [][]jsToken
	pattern := pyInterpolation.ReplaceAllStringFunc(raw, func(part string) string {
		args = append(args, pythonTokens(part[1:len(part)-1]))
		return "{}"
	})
	return pyFormatURL(pattern, args, depth)
}

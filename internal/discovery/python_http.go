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
	parent   *pyClientScope
	indent   int
	clients  map[string]string // "." for a module/client, verb for a directly imported function, "ctor" for Client/AsyncClient/Session, "" for shadowing
	baseURLs map[string]pyURL  // optional base_url for httpx.Client / httpx.AsyncClient
	values   map[string]pyURL
}

func newClientScope(parent *pyClientScope, indent int) *pyClientScope {
	return &pyClientScope{
		parent:   parent,
		indent:   indent,
		clients:  map[string]string{},
		baseURLs: map[string]pyURL{},
		values:   map[string]pyURL{},
	}
}

func (s *pyClientScope) client(name string) (string, pyURL) {
	for ; s != nil; s = s.parent {
		if method, known := s.clients[name]; known {
			return method, s.baseURLs[name]
		}
	}
	return "", pyURL{}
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
	delete(s.baseURLs, name)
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
				if verb := pyVerb(part[0].value); verb != "" {
					client = verb
				} else if (module == "httpx" && (part[0].value == "Client" || part[0].value == "AsyncClient")) ||
					(module == "requests" && part[0].value == "Session") {
					client = "ctor"
				}
			}
		} else if part[0].value == "requests" || part[0].value == "httpx" {
			client = "."
		}
		s.bind(name, client)
	}
}

var rePyConfigEnvKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]+(?:_URI|_URL|_ADDR|_HOST|_ENDPOINT)$`)

func (s *pyClientScope) resolve(u pyURL) (pyURL, bool) {
	for depth := 0; u.ref != ""; depth++ {
		if depth >= 8 {
			return pyURL{}, false
		}
		var base pyURL
		found := false
		shadowed := false
		receiver, configKey, config := strings.Cut(u.ref, ".config:")
		objName, _, hasAttr := strings.Cut(u.ref, ".")
		for cur := s; cur != nil; cur = cur.parent {
			if base, found = cur.values[u.ref]; found {
				break
			}
			if config {
				if _, local := cur.values[receiver]; local {
					shadowed = true
					break
				}
			} else if hasAttr {
				if _, local := cur.values[objName]; local {
					shadowed = true
					break
				}
			}
		}
		if !found {
			if config && !shadowed && rePyConfigEnvKey.MatchString(configKey) && strings.HasPrefix(u.raw, "/") {
				return pyURL{env: configKey, raw: u.raw}, true
			}
			return pyURL{}, false
		}
		if base == (pyURL{}) || len(base.raw)+len(u.raw) > 2048 {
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

// Recognize httpx.Client(base_url=...), httpx.AsyncClient(base_url=...), or requests.Session().
func (s *pyClientScope) clientConstructor(ts []jsToken) (ok bool, baseURL pyURL) {
	if len(ts) < 3 || ts[0].literal || ts[0].skipped {
		return false, pyURL{}
	}
	var callStart int
	var hasBaseURL bool
	kind, _ := s.client(ts[0].value)
	switch {
	case kind == "ctor" && startsTokens(ts[1:], "("):
		callStart = 1
		hasBaseURL = true
	case kind == "." && len(ts) >= 5 && startsTokens(ts[1:], ".") && startsTokens(ts[3:], "("):
		switch ts[2].value {
		case "Client", "AsyncClient":
			callStart = 3
			hasBaseURL = true
		case "Session":
			callStart = 3
		default:
			return false, pyURL{}
		}
	default:
		return false, pyURL{}
	}
	raw, rest := jsArguments(ts[callStart:])
	if raw == nil || len(rest) != 0 {
		return false, pyURL{}
	}
	if hasBaseURL {
		if baseArg := pyArg(jsCallParts(raw), "base_url", false); baseArg != nil {
			baseURL = pyURLExpr(baseArg, 0)
		}
	}
	return true, baseURL
}

// Extract `url=...` keyword argument from a request-struct/dataclass constructor call,
// e.g. ApiRequest(url=f"{base}/items").
func pyRequestStructURL(ts []jsToken) (pyURL, bool) {
	if len(ts) < 4 || ts[0].literal || ts[0].skipped {
		return pyURL{}, false
	}
	callStart := 1
	for callStart+2 < len(ts) && startsTokens(ts[callStart:], ".") && !ts[callStart+1].literal && !ts[callStart+1].skipped {
		callStart += 2
	}
	if !startsTokens(ts[callStart:], "(") {
		return pyURL{}, false
	}
	raw, rest := jsArguments(ts[callStart:])
	if raw == nil || len(rest) != 0 {
		return pyURL{}, false
	}
	urlArg := pyArg(jsCallParts(raw), "url", false)
	if urlArg == nil {
		return pyURL{}, false
	}
	u := pyURLExpr(urlArg, 0)
	if u == (pyURL{}) {
		return pyURL{}, false
	}
	return u, true
}

func pyCombineBase(base, addr pyURL) pyURL {
	if base == (pyURL{}) || addr.env != "" || addr.ref != "" ||
		strings.HasPrefix(addr.raw, "http://") || strings.HasPrefix(addr.raw, "https://") {
		return addr
	}
	if !strings.HasPrefix(addr.raw, "/") {
		return addr
	}
	base.raw = strings.TrimRight(base.raw, "/") + addr.raw
	return base
}

type pyHTTPWrapper struct {
	paramIdx int
	attr     string
	method   string
	base     pyURL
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
	type wrapperCall struct {
		scope  *pyClientScope
		callee string
		args   [][]jsToken
		line   int
	}
	var calls []call
	var wrappedCalls []wrapperCall
	wrappers := map[string]pyHTTPWrapper{}
	wrapperInvalid := map[string]bool{}
	var curFunc string
	var curFuncIndent int
	var curParams map[string]int
	var curFuncCalls int

	s := newClientScope(nil, -1)
	pythonStatements(src, func(ts []jsToken, indent int) {
		for s.parent != nil && s.indent >= indent {
			s = s.parent
		}
		if curFunc != "" && indent <= curFuncIndent {
			curFunc = ""
			curParams = nil
			curFuncCalls = 0
		}
		ts, _ = pySkipAsync(ts)
		if len(ts) == 0 || ts[0].literal || ts[0].skipped {
			return
		}
		if name, params, _, ok := pyDefHeader(ts); ok {
			s.bind(name, "")
			s = newClientScope(s, indent)
			if indent == 0 {
				if _, seen := wrappers[name]; seen {
					wrapperInvalid[name] = true
					delete(wrappers, name)
				}
				curFunc = name
				curFuncIndent = indent
				curParams = map[string]int{}
				curFuncCalls = 0
			}
			for idx, part := range params {
				if pname, ok := pyParamName(part); ok {
					s.bind(pname, "")
					if indent == 0 {
						curParams[pname] = idx
					}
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
		// Handle `with httpx.Client(base_url=...) as client:` / `async with ... as client:`
		if startsTokens(ts, "with") {
			for i := 1; i+2 < len(ts); i++ {
				if startsTokens(ts[i:], "as") && !ts[i+1].literal && !ts[i+1].skipped && jsName.MatchString(ts[i+1].value) {
					if ok, base := s.clientConstructor(ts[1:i]); ok {
						s = newClientScope(s, indent)
						s.bind(ts[i+1].value, ".")
						if base != (pyURL{}) {
							s.baseURLs[ts[i+1].value] = base
						}
					}
					break
				}
			}
			return
		}
		if assignName, rhs, _, ok := pyAssignRHS(ts); ok {
			if curFunc != "" {
				if _, isParam := curParams[assignName]; isParam {
					delete(curParams, assignName)
				}
			}
			s.clients[assignName] = ""
			delete(s.baseURLs, assignName)
			if isCtor, base := s.clientConstructor(rhs); isCtor {
				s.clients[assignName] = "."
				if base != (pyURL{}) {
					s.baseURLs[assignName] = base
				}
				s.values[assignName] = pyURL{}
			} else {
				s.assign(assignName, rhs)
				if reqURL, hasURL := pyRequestStructURL(rhs); hasURL {
					s.assign(assignName+".url", nil)
					s.values[assignName+".url"] = reqURL
				} else if _, hadURL := s.values[assignName+".url"]; hadURL {
					s.values[assignName+".url"] = pyURL{}
				}
			}
		} else if len(ts) >= 5 && !ts[0].literal && !ts[0].skipped && startsTokens(ts[1:], ".") &&
			!ts[2].literal && !ts[2].skipped && startsTokens(ts[3:], "=") && !startsTokens(ts[4:], "=") {
			s.assign(ts[0].value+"."+ts[2].value, ts[4:])
		} else if len(ts) > 7 && startsTokens(ts[6:], "=") {
			if key := pyConfigKey(ts[:6]); key != "" {
				s.assign(key, ts[7:])
			}
		}
		for i, t := range ts {
			if t.literal || t.skipped || i+2 >= len(ts) || i > 0 && ts[i-1].value == "." {
				continue
			}
			method, baseURL := s.client(t.value)
			args := ts[i+1:]
			if method == "." && startsTokens(args, ".") {
				method = pyVerb(args[1].value)
				args = args[2:]
			}
			if method == "" || method == "." || method == "ctor" || !startsTokens(args, "(") {
				// Record candidate call to a same-file wrapper function.
				if method == "" && jsName.MatchString(t.value) && startsTokens(ts[i+1:], "(") {
					if raw, _ := jsArguments(ts[i+1:]); raw != nil {
						copied := append([]jsToken(nil), raw...)
						wrappedCalls = append(wrappedCalls, wrapperCall{s, t.value, jsCallParts(copied), t.line})
					}
				}
				continue
			}
			raw, _ := jsArguments(args)
			address := pyURLExpr(pyArg(jsCallParts(raw), "url", true), 0)
			if address != (pyURL{}) {
				if baseURL != (pyURL{}) {
					address = pyCombineBase(baseURL, address)
				}
				calls = append(calls, call{s, address, method, t.line})
				if curFunc != "" && !wrapperInvalid[curFunc] {
					curFuncCalls++
					if curFuncCalls > 1 {
						wrapperInvalid[curFunc] = true
						delete(wrappers, curFunc)
					} else if address.ref != "" && address.raw == "" && address.env == "" {
						obj, attr, hasDot := strings.Cut(address.ref, ".")
						if !hasDot {
							if pidx, ok := curParams[address.ref]; ok {
								wrappers[curFunc] = pyHTTPWrapper{paramIdx: pidx, method: method, base: baseURL}
							}
						} else if !strings.HasPrefix(attr, "config:") {
							if pidx, ok := curParams[obj]; ok {
								wrappers[curFunc] = pyHTTPWrapper{paramIdx: pidx, attr: attr, method: method, base: baseURL}
							}
						}
					}
				}
			}
		}
	})
	for _, wc := range wrappedCalls {
		w, ok := wrappers[wc.callee]
		if !ok || wrapperInvalid[wc.callee] || w.paramIdx >= len(wc.args) {
			continue
		}
		arg := wc.args[w.paramIdx]
		var address pyURL
		if w.attr == "" {
			address = pyURLExpr(arg, 0)
		} else if len(arg) == 1 && !arg[0].literal && !arg[0].skipped && jsName.MatchString(arg[0].value) {
			address = pyURL{ref: arg[0].value + "." + w.attr}
		} else if w.attr == "url" {
			if u, has := pyRequestStructURL(arg); has {
				address = u
			}
		}
		if address != (pyURL{}) {
			if w.base != (pyURL{}) {
				address = pyCombineBase(w.base, address)
			}
			calls = append(calls, call{wc.scope, address, w.method, wc.line})
		}
	}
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
	if len(t) >= 8 && !t[0].literal && startsTokens(t[1:], ".", "config", ".", "get", "(") && t[len(t)-1].value == ")" {
		raw, rest := jsArguments(t[5:])
		if raw != nil && len(rest) == 0 {
			parts := jsCallParts(raw)
			if len(parts) >= 1 && len(parts) <= 2 && len(parts[0]) == 1 && parts[0][0].literal {
				return t[0].value + ".config:" + parts[0][0].value
			}
		}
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
	// Attribute reference on a local request/config object, e.g. req.url.
	if len(ts) == 3 && !ts[0].literal && !ts[0].skipped && startsTokens(ts[1:], ".") &&
		!ts[2].literal && !ts[2].skipped && jsName.MatchString(ts[0].value) && jsName.MatchString(ts[2].value) {
		return pyURL{ref: ts[0].value + "." + ts[2].value}
	}
	if startsTokens(ts, "os", ".", "environ", ".", "get", "(") {
		if raw, rest := jsArguments(ts[5:]); raw != nil && len(rest) == 0 {
			parts := jsCallParts(raw)
			if len(parts) >= 1 && len(parts) <= 2 && len(parts[0]) == 1 && parts[0][0].literal {
				return pyURL{env: parts[0][0].value}
			}
		}
		return pyURL{}
	}
	if startsTokens(ts, "os", ".", "getenv", "(") {
		if raw, rest := jsArguments(ts[3:]); raw != nil && len(rest) == 0 {
			parts := jsCallParts(raw)
			if len(parts) >= 1 && len(parts) <= 2 && len(parts[0]) == 1 && parts[0][0].literal {
				return pyURL{env: parts[0][0].value}
			}
		}
		return pyURL{}
	}
	if len(ts) == 6 && startsTokens(ts[:4], "os", ".", "environ", "[") && ts[4].literal && ts[5].value == "]" {
		return pyURL{env: ts[4].value}
	}
	if ts[0].literal && startsTokens(ts[1:], ".", "format", "(") {
		args, rest := jsArguments(ts[3:])
		if args == nil || len(rest) > 0 {
			return pyURL{}
		}
		parts := jsCallParts(args)
		return pyFormatURL(ts[0].value, parts, depth+1)
	}
	if len(ts) == 2 && (ts[0].value == "f" || ts[0].value == "F") && ts[1].literal {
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
	if base == (pyURL{}) || (!strings.HasPrefix(rest, "/") && !(rest == "" && base.env != "" && (prefix == "http://" || prefix == "https://"))) {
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

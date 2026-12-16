package discovery

import (
	"fmt"
	"regexp"
	"strings"
)

type javaURL struct {
	raw string
	env string
}

var (
	javaFormatArg  = regexp.MustCompile(`%(?:[0-9]+\$)?[-+0-9.#]*[sdvqxf]`)
	javaValuePlace = regexp.MustCompile(`^(https?://)?\$\{([A-Z][A-Z0-9_]+)(?::[^}]*)?\}(/.*)?$`)
)

// analyzeJavaHTTP extracts Spring RestTemplate, WebClient, and java.net.http.HttpClient
// outbound calls from Java application sources using javaTokens so comments,
// string literals, and text blocks never false-match.
func analyzeJavaHTTP(sig *codeSignals, relPath, content string) {
	if !javaApplicationSource(relPath) {
		return
	}
	hasRest := strings.Contains(content, "RestTemplate")
	hasWeb := strings.Contains(content, "WebClient")
	hasJDK := strings.Contains(content, "HttpClient")
	if !hasRest && !hasWeb && !hasJDK {
		return
	}
	tokens := javaTokens(content)
	if len(tokens) == 0 {
		return
	}
	match := jsMatchDelims(tokens)

	env := &javaHTTPState{
		restTemplates: map[string]bool{},
		webClients:    map[string]javaURL{},
		webBuilders:   map[string]bool{},
		values:        map[string]javaURL{},
		invalid:       map[string]bool{},
	}

	// Pass 1: collect @Value bindings, RestTemplate/WebClient/WebClient.Builder declarations,
	// and field/local String initializers (two sub-passes so fields declared after constructors resolve).
	env.collectDeclarations(tokens, match)
	env.collectAssignments(tokens, match)

	// Pass 2: scan call sites.
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		// 1. RestTemplate calls: restTemplate.<method>(...) or this.restTemplate.<method>(...) or new RestTemplate().<method>(...)
		if hasRest && i+2 < len(tokens) && t.value == "." && !tokens[i+1].literal && !tokens[i+1].skipped &&
			startsTokens(tokens[i+2:], "(") && match[i+2] > i+2 {
			if env.isRestTemplateReceiver(tokens, match, i) {
				callMethod := tokens[i+1].value
				args := jsSplitArgs(tokens, match, i+3, match[i+2])
				if method, urlExpr := env.restTemplateCall(callMethod, tokens, args); method != "" && len(urlExpr) > 0 {
					if u, ok := env.resolveURL(urlExpr, 0); ok {
						env.emit(sig, relPath, tokens[i+1].line, method, u)
					}
				}
				continue
			}
		}
		// 2. WebClient calls: webClient.get()|post()|put()|delete()|patch()|head()|options().uri(expr)
		//    or webClient.method(HttpMethod.VERB).uri(expr)
		if hasWeb && i+2 < len(tokens) && t.value == "." && !tokens[i+1].literal && !tokens[i+1].skipped &&
			startsTokens(tokens[i+2:], "(") && match[i+2] > i+2 {
			if baseURL, isWC := env.webClientReceiver(tokens, match, i); isWC {
				verbToken := tokens[i+1]
				closeVerb := match[i+2]
				verb := ""
				if verbToken.value == "method" {
					mArgs := jsSplitArgs(tokens, match, i+3, closeVerb)
					if len(mArgs) == 1 {
						verb = javaHTTPMethod(tokens[mArgs[0][0]:mArgs[0][1]])
					}
				} else {
					cand := strings.ToUpper(verbToken.value)
					if isHTTPMethod(cand) && verbToken.value == strings.ToLower(cand) && cand != "TRACE" {
						verb = cand
					}
				}
				if verb != "" && closeVerb+3 < len(tokens) && startsTokens(tokens[closeVerb+1:], ".", "uri", "(") && match[closeVerb+3] > closeVerb+3 {
					uriArgs := jsSplitArgs(tokens, match, closeVerb+4, match[closeVerb+3])
					if len(uriArgs) >= 1 {
						urlTokens := tokens[uriArgs[0][0]:uriArgs[0][1]]
						// Skip lambda uri(builder -> ...)
						if !containsToken(urlTokens, "-") {
							if u, ok := env.resolveURL(urlTokens, 0); ok {
								u = javaCombineBase(baseURL, u)
								env.emit(sig, relPath, verbToken.line, verb, u)
							}
						}
					}
				}
				continue
			}
		}
		// 3. java.net.http.HttpClient + HttpRequest.newBuilder(...).uri(...).GET()/POST(...)/...
		if hasJDK && t.value == "HttpRequest" && i+4 < len(tokens) && startsTokens(tokens[i+1:], ".", "newBuilder", "(") && match[i+3] > i+3 {
			env.scanHTTPRequestBuilder(sig, relPath, tokens, match, i)
		}
	}
}

type javaHTTPState struct {
	restTemplates map[string]bool
	webClients    map[string]javaURL
	webBuilders   map[string]bool
	values        map[string]javaURL
	invalid       map[string]bool
}

func (s *javaHTTPState) emit(sig *codeSignals, relPath string, line int, method string, u javaURL) {
	if u.env != "" {
		if !strings.HasPrefix(u.raw, "/") {
			return
		}
		sig.addCall(method, u.raw, u.env, fmt.Sprintf("%s:%d", relPath, line))
		return
	}
	if strings.HasPrefix(u.raw, "http://") || strings.HasPrefix(u.raw, "https://") {
		sig.addCall(method, u.raw, "", fmt.Sprintf("%s:%d", relPath, line))
	}
}

func parseJavaValueLiteral(lit string) (javaURL, bool) {
	if strings.Contains(lit, "#{") || len(lit) > 2048 {
		return javaURL{}, false
	}
	if m := javaValuePlace.FindStringSubmatch(lit); m != nil {
		return javaURL{env: m[2], raw: m[3]}, true
	}
	if strings.HasPrefix(lit, "http://") || strings.HasPrefix(lit, "https://") {
		if strings.Contains(lit, "${") {
			return javaURL{}, false
		}
		return javaURL{raw: lit}, true
	}
	return javaURL{}, false
}

func (s *javaHTTPState) bindValue(name string, u javaURL) {
	if name == "" || s.invalid[name] {
		return
	}
	if prev, exists := s.values[name]; exists {
		if prev != u {
			delete(s.values, name)
			s.invalid[name] = true
		}
		return
	}
	s.values[name] = u
}

func (s *javaHTTPState) invalidate(name string) {
	if name == "" {
		return
	}
	delete(s.values, name)
	s.invalid[name] = true
}

func isJavaModifier(tok string) bool {
	switch tok {
	case "private", "protected", "public", "static", "final", "volatile", "transient":
		return true
	}
	return false
}

func (s *javaHTTPState) collectDeclarations(tokens []jsToken, match []int) {
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		// @Value("${BALANCES_API_ADDR}") [modifiers...] String fieldName
		if t.value == "@" && i+2 < len(tokens) && tokens[i+1].value == "Value" && startsTokens(tokens[i+2:], "(") && match[i+2] > i+2 {
			closeP := match[i+2]
			args := jsSplitArgs(tokens, match, i+3, closeP)
			var lit string
			if len(args) == 1 {
				part := tokens[args[0][0]:args[0][1]]
				if len(part) == 1 && part[0].literal {
					lit = part[0].value
				} else if len(part) == 3 && !part[0].literal && part[0].value == "value" && part[1].value == "=" && part[2].literal {
					lit = part[2].value
				}
			}
			if u, ok := parseJavaValueLiteral(lit); ok {
				j := closeP + 1
				for j < len(tokens) {
					if !tokens[j].literal && isJavaModifier(tokens[j].value) {
						j++
						continue
					}
					if !tokens[j].literal && tokens[j].value == "@" && j+1 < len(tokens) {
						j += 2
						if j < len(tokens) && startsTokens(tokens[j:], "(") && match[j] > j {
							j = match[j] + 1
						}
						continue
					}
					break
				}
				if j+1 < len(tokens) && !tokens[j].literal && tokens[j].value == "String" &&
					!tokens[j+1].literal && jsName.MatchString(tokens[j+1].value) {
					s.bindValue(tokens[j+1].value, u)
				}
			}
			continue
		}
		// RestTemplate <name>
		if t.value == "RestTemplate" && i+1 < len(tokens) && !tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) {
			if i == 0 || tokens[i-1].value != "new" {
				s.restTemplates[tokens[i+1].value] = true
			}
			continue
		}
		// WebClient.Builder <name>
		if t.value == "WebClient" && i+3 < len(tokens) && startsTokens(tokens[i+1:], ".", "Builder") &&
			!tokens[i+3].literal && !tokens[i+3].skipped && jsName.MatchString(tokens[i+3].value) {
			s.webBuilders[tokens[i+3].value] = true
			continue
		}
		// WebClient <name> [= WebClient.create(...) | WebClient.builder()...]
		if t.value == "WebClient" && i+1 < len(tokens) && !tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) {
			name := tokens[i+1].value
			if _, exists := s.webClients[name]; !exists {
				s.webClients[name] = javaURL{}
			}
			continue
		}
		// var <name> = new RestTemplate() | WebClient.create(...) | WebClient.builder()...
		if t.value == "var" && i+3 < len(tokens) && !tokens[i+1].literal && jsName.MatchString(tokens[i+1].value) && startsTokens(tokens[i+2:], "=") {
			name := tokens[i+1].value
			rhsEnd := javaStatementEnd(tokens, match, i+3)
			rhs := tokens[i+3 : rhsEnd]
			if startsTokens(rhs, "new", "RestTemplate", "(") {
				s.restTemplates[name] = true
			} else if startsTokens(rhs, "WebClient", ".") {
				s.webClients[name] = javaURL{}
			}
		}
	}
}

func javaStatementEnd(tokens []jsToken, match []int, start int) int {
	for i := start; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "(", "{", "[":
			if match[i] > i {
				i = match[i]
			}
		case ";", "}":
			return i
		}
	}
	return len(tokens)
}

func (s *javaHTTPState) collectAssignments(tokens []jsToken, match []int) {
	// Run two passes so field/variable chains and WebClient baseUrls resolve cleanly.
	for pass := range 2 {
		for i := 0; i < len(tokens); i++ {
			t := tokens[i]
			if t.literal || t.skipped {
				continue
			}
			// Pattern A: String <name> = <expr>;  or  var <name> = <expr>;
			if (t.value == "String" || t.value == "var") && i+3 < len(tokens) &&
				!tokens[i+1].literal && jsName.MatchString(tokens[i+1].value) && startsTokens(tokens[i+2:], "=") {
				name := tokens[i+1].value
				rhsEnd := javaStatementEnd(tokens, match, i+3)
				rhs := tokens[i+3 : rhsEnd]
				if len(rhs) == 0 {
					continue
				}
				if _, isWC := s.webClients[name]; isWC {
					if base, ok := s.extractWebClientBase(tokens, match, i+3, rhsEnd); ok {
						s.webClients[name] = base
					}
					continue
				}
				if u, ok := s.resolveURL(rhs, 0); ok {
					s.bindValue(name, u)
				} else if pass == 1 {
					s.invalidate(name)
				}
				continue
			}
			// Pattern B: WebClient <name> = <expr>;
			if t.value == "WebClient" && i+3 < len(tokens) &&
				!tokens[i+1].literal && jsName.MatchString(tokens[i+1].value) && startsTokens(tokens[i+2:], "=") {
				name := tokens[i+1].value
				rhsEnd := javaStatementEnd(tokens, match, i+3)
				if base, ok := s.extractWebClientBase(tokens, match, i+3, rhsEnd); ok {
					s.webClients[name] = base
				}
				continue
			}
			// Pattern C: [this.]<name> = <expr>;
			if t.value == "=" && i >= 1 && (i+1 >= len(tokens) || tokens[i+1].value != "=") &&
				(tokens[i-1].value != "=" && tokens[i-1].value != "!" && tokens[i-1].value != "<" && tokens[i-1].value != ">") {
				lhs := tokens[i-1]
				if lhs.literal || lhs.skipped || !jsName.MatchString(lhs.value) {
					continue
				}
				// Skip declarations already handled above (String x =, WebClient x =, var x =) and annotation attrs.
				if i >= 2 && (tokens[i-2].value == "String" || tokens[i-2].value == "WebClient" || tokens[i-2].value == "var" || tokens[i-2].value == "RestTemplate") {
					continue
				}
				if i >= 2 && tokens[i-2].value != "." && tokens[i-2].value != ";" && tokens[i-2].value != "{" && tokens[i-2].value != "}" {
					continue
				}
				if i >= 3 && tokens[i-2].value == "." && tokens[i-3].value != "this" {
					continue
				}
				name := lhs.value
				rhsEnd := javaStatementEnd(tokens, match, i+1)
				rhs := tokens[i+1 : rhsEnd]
				if len(rhs) == 0 {
					continue
				}
				// Ignore `this.x = x;` self-assignment in constructors.
				if len(rhs) == 1 && !rhs[0].literal && rhs[0].value == name {
					continue
				}
				if _, isWC := s.webClients[name]; isWC {
					if base, ok := s.extractWebClientBase(tokens, match, i+1, rhsEnd); ok {
						s.webClients[name] = base
					}
					continue
				}
				if u, ok := s.resolveURL(rhs, 0); ok {
					s.bindValue(name, u)
				} else if pass == 1 {
					s.invalidate(name)
				}
			}
		}
	}
}

func (s *javaHTTPState) extractWebClientBase(tokens []jsToken, match []int, start, end int) (javaURL, bool) {
	// WebClient.create(baseExpr)
	if start+3 < end && startsTokens(tokens[start:], "WebClient", ".", "create", "(") && match[start+3] > start+3 && match[start+3] < end {
		args := jsSplitArgs(tokens, match, start+4, match[start+3])
		if len(args) == 1 {
			return s.resolveURL(tokens[args[0][0]:args[0][1]], 0)
		}
		return javaURL{}, false
	}
	// WebClient.builder()...baseUrl(baseExpr)...build()  or  builder.baseUrl(baseExpr)...build()
	for j := start; j+2 < end; j++ {
		if startsTokens(tokens[j:], ".", "baseUrl", "(") && match[j+2] > j+2 && match[j+2] < end {
			args := jsSplitArgs(tokens, match, j+3, match[j+2])
			if len(args) == 1 {
				return s.resolveURL(tokens[args[0][0]:args[0][1]], 0)
			}
		}
	}
	return javaURL{}, false
}

func (s *javaHTTPState) isRestTemplateReceiver(tokens []jsToken, match []int, dotIdx int) bool {
	if dotIdx < 1 {
		return false
	}
	prev := tokens[dotIdx-1]
	if !prev.literal && !prev.skipped && s.restTemplates[prev.value] {
		if dotIdx >= 2 && tokens[dotIdx-2].value == "." {
			return dotIdx >= 3 && tokens[dotIdx-3].value == "this"
		}
		return true
	}
	// Inline `new RestTemplate().getForObject(...)`
	if prev.value == ")" && dotIdx >= 4 {
		for k := dotIdx - 2; k >= max(0, dotIdx-8); k-- {
			if tokens[k].value == "(" && match[k] == dotIdx-1 {
				return k >= 2 && startsTokens(tokens[k-2:], "new", "RestTemplate")
			}
		}
	}
	return false
}

func (s *javaHTTPState) webClientReceiver(tokens []jsToken, match []int, dotIdx int) (javaURL, bool) {
	if dotIdx < 1 {
		return javaURL{}, false
	}
	prev := tokens[dotIdx-1]
	if !prev.literal && !prev.skipped {
		if base, ok := s.webClients[prev.value]; ok {
			if dotIdx >= 2 && tokens[dotIdx-2].value == "." {
				if dotIdx >= 3 && tokens[dotIdx-3].value == "this" {
					return base, true
				}
				return javaURL{}, false
			}
			return base, true
		}
	}
	// Inline `WebClient.create(base).get().uri(...)`
	if prev.value == ")" && dotIdx >= 5 {
		for k := dotIdx - 2; k >= max(0, dotIdx-32); k-- {
			if tokens[k].value == "(" && match[k] == dotIdx-1 {
				if k >= 3 && startsTokens(tokens[k-3:], "WebClient", ".", "create") {
					base, _ := s.extractWebClientBase(tokens, match, k-3, dotIdx)
					return base, true
				}
				break
			}
		}
	}
	return javaURL{}, false
}

func javaHTTPMethod(expr []jsToken) string {
	if len(expr) == 3 && !expr[0].literal && expr[0].value == "HttpMethod" && startsTokens(expr[1:], ".") && !expr[2].literal {
		m := strings.ToUpper(expr[2].value)
		if isHTTPMethod(m) && m != "TRACE" {
			return m
		}
	}
	if len(expr) == 1 && expr[0].literal {
		m := strings.ToUpper(expr[0].value)
		if isHTTPMethod(m) && m != "TRACE" {
			return m
		}
	}
	return ""
}

func (s *javaHTTPState) restTemplateCall(methodName string, tokens []jsToken, args [][2]int) (string, []jsToken) {
	if len(args) == 0 {
		return "", nil
	}
	urlExpr := tokens[args[0][0]:args[0][1]]
	switch methodName {
	case "exchange":
		if len(args) < 2 {
			return "", nil
		}
		verb := javaHTTPMethod(tokens[args[1][0]:args[1][1]])
		if verb == "" {
			return "", nil
		}
		return verb, urlExpr
	case "getForObject", "getForEntity":
		return "GET", urlExpr
	case "postForObject", "postForEntity", "postForLocation":
		return "POST", urlExpr
	case "put":
		return "PUT", urlExpr
	case "patchForObject":
		return "PATCH", urlExpr
	case "delete":
		return "DELETE", urlExpr
	case "headForHeaders":
		return "HEAD", urlExpr
	case "optionsForAllow":
		return "OPTIONS", urlExpr
	}
	return "", nil
}

func (s *javaHTTPState) scanHTTPRequestBuilder(sig *codeSignals, relPath string, tokens []jsToken, match []int, start int) {
	var urlExpr []jsToken
	verb := ""
	line := tokens[start].line
	// Optional URI arg directly inside HttpRequest.newBuilder(uri)
	closeNew := match[start+3]
	if args := jsSplitArgs(tokens, match, start+4, closeNew); len(args) == 1 {
		urlExpr = tokens[args[0][0]:args[0][1]]
	}
	pos := closeNew + 1
	for pos+2 < len(tokens) && startsTokens(tokens[pos:], ".") {
		mTok := tokens[pos+1]
		if mTok.literal || mTok.skipped || pos+2 >= len(tokens) || !startsTokens(tokens[pos+2:], "(") || match[pos+2] <= pos+2 {
			break
		}
		closeCall := match[pos+2]
		args := jsSplitArgs(tokens, match, pos+3, closeCall)
		switch mTok.value {
		case "uri":
			if len(args) == 1 {
				urlExpr = tokens[args[0][0]:args[0][1]]
			}
		case "GET", "POST", "PUT", "DELETE", "HEAD", "OPTIONS":
			verb = mTok.value
			line = mTok.line
		case "method":
			if len(args) >= 1 {
				verb = javaHTTPMethod(tokens[args[0][0]:args[0][1]])
				line = mTok.line
			}
		case "build":
			if verb == "" && len(urlExpr) > 0 {
				verb = "GET" // HttpRequest.Builder defaults to GET
			}
			if verb != "" && len(urlExpr) > 0 {
				if u, ok := s.resolveURL(urlExpr, 0); ok {
					s.emit(sig, relPath, line, verb, u)
				}
			}
			return
		}
		pos = closeCall + 1
	}
}

func javaCombineBase(base, u javaURL) javaURL {
	if base == (javaURL{}) || u.env != "" || strings.HasPrefix(u.raw, "http://") || strings.HasPrefix(u.raw, "https://") {
		return u
	}
	if !strings.HasPrefix(u.raw, "/") {
		return u
	}
	base.raw = strings.TrimRight(base.raw, "/") + u.raw
	return base
}

func containsToken(ts []jsToken, val string) bool {
	for _, t := range ts {
		if !t.literal && !t.skipped && t.value == val {
			return true
		}
	}
	return false
}

func javaSplitAdd(ts []jsToken) [][]jsToken {
	var parts [][]jsToken
	start, depth := 0, 0
	for i, t := range ts {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth = max(0, depth-1)
		case "+":
			if depth == 0 {
				parts = append(parts, ts[start:i])
				start = i + 1
			}
		}
	}
	if start < len(ts) {
		parts = append(parts, ts[start:])
	}
	return parts
}

func (s *javaHTTPState) resolveURL(expr []jsToken, depth int) (javaURL, bool) {
	if len(expr) == 0 || depth > 6 || len(expr) > 256 {
		return javaURL{}, false
	}
	// Strip enclosing parens
	for len(expr) >= 2 && startsTokens(expr, "(") && startsTokens(expr[len(expr)-1:], ")") {
		if inner, rest := jsArguments(expr); inner != nil && len(rest) == 0 {
			expr = inner
		} else {
			break
		}
	}
	// String concatenation: base + "/" + id, "http://" + envVar + "/balances/" + id
	if parts := javaSplitAdd(expr); len(parts) > 1 {
		if len(parts) > 12 {
			return javaURL{}, false
		}
		return s.resolveConcat(parts, depth+1)
	}
	// Unwrap URI.create(x) or new URI(x)
	if startsTokens(expr, "URI", ".", "create", "(") {
		if args, rest := jsArguments(expr[3:]); args != nil && len(rest) == 0 {
			return s.resolveURL(args, depth+1)
		}
	}
	if startsTokens(expr, "new", "URI", "(") {
		if args, rest := jsArguments(expr[2:]); args != nil && len(rest) == 0 {
			return s.resolveURL(args, depth+1)
		}
	}
	// System.getenv("KEY") or System.getenv().getOrDefault("KEY", ...)
	if startsTokens(expr, "System", ".", "getenv", "(") {
		if args, rest := jsArguments(expr[3:]); args != nil {
			parts := jsCallParts(args)
			if len(rest) == 0 && len(parts) == 1 && len(parts[0]) == 1 && parts[0][0].literal && reGoEnvKey.MatchString(parts[0][0].value) {
				return javaURL{env: parts[0][0].value}, true
			}
			if len(parts) == 0 && len(rest) >= 4 && startsTokens(rest, ".", "getOrDefault", "(") {
				if gArgs, gRest := jsArguments(rest[2:]); gArgs != nil && len(gRest) == 0 {
					gParts := jsCallParts(gArgs)
					if len(gParts) == 2 && len(gParts[0]) == 1 && gParts[0][0].literal && reGoEnvKey.MatchString(gParts[0][0].value) {
						return javaURL{env: gParts[0][0].value}, true
					}
				}
			}
		}
		return javaURL{}, false
	}
	// String.format(fmt, args...)
	if startsTokens(expr, "String", ".", "format", "(") {
		args, rest := jsArguments(expr[3:])
		if args == nil || len(rest) != 0 {
			return javaURL{}, false
		}
		return s.resolveFormat(jsCallParts(args), depth+1)
	}
	// Single token: literal, identifier, or this.field
	if len(expr) == 1 {
		if expr[0].literal {
			return javaURL{raw: expr[0].value}, true
		}
		if !expr[0].skipped && jsName.MatchString(expr[0].value) {
			if u, ok := s.values[expr[0].value]; ok && !s.invalid[expr[0].value] {
				return u, true
			}
		}
		return javaURL{}, false
	}
	if len(expr) == 3 && startsTokens(expr, "this", ".") && !expr[2].literal && !expr[2].skipped {
		if u, ok := s.values[expr[2].value]; ok && !s.invalid[expr[2].value] {
			return u, true
		}
	}
	return javaURL{}, false
}

func (s *javaHTTPState) resolveFormat(parts [][]jsToken, depth int) (javaURL, bool) {
	if len(parts) < 2 || len(parts[0]) != 1 || !parts[0][0].literal {
		return javaURL{}, false
	}
	pattern := parts[0][0].value
	switch {
	case strings.HasPrefix(pattern, "http://%s") || strings.HasPrefix(pattern, "https://%s"):
		cut := 9
		if strings.HasPrefix(pattern, "https://") {
			cut = 10
		}
		origin, ok := s.resolveURL(parts[1], depth+1)
		if !ok || origin.env == "" {
			return javaURL{}, false
		}
		rest := javaFormatArg.ReplaceAllString(pattern[cut:], "{}")
		if rest != "" && !strings.HasPrefix(rest, "/") {
			return javaURL{}, false
		}
		origin.raw += rest
		return origin, true
	case strings.HasPrefix(pattern, "%s"):
		origin, ok := s.resolveURL(parts[1], depth+1)
		if !ok {
			return javaURL{}, false
		}
		rest := javaFormatArg.ReplaceAllString(pattern[2:], "{}")
		if origin.raw == "" && rest != "" && !strings.HasPrefix(rest, "/") {
			return javaURL{}, false
		}
		origin.raw += rest
		return origin, true
	case strings.HasPrefix(pattern, "http://") || strings.HasPrefix(pattern, "https://"):
		afterScheme := strings.TrimPrefix(strings.TrimPrefix(pattern, "https://"), "http://")
		slash := strings.IndexByte(afterScheme, '/')
		pct := strings.IndexByte(afterScheme, '%')
		if slash < 0 || (pct >= 0 && pct < slash) {
			return javaURL{}, false
		}
		return javaURL{raw: javaFormatArg.ReplaceAllString(pattern, "{}")}, true
	case strings.HasPrefix(pattern, "/"):
		return javaURL{raw: javaFormatArg.ReplaceAllString(pattern, "{}")}, true
	}
	return javaURL{}, false
}

func (s *javaHTTPState) resolveConcat(parts [][]jsToken, depth int) (javaURL, bool) {
	var res javaURL
	hasOrigin := false
	for i, part := range parts {
		u, ok := s.resolveURL(part, depth+1)
		if i == 0 {
			if !ok {
				return javaURL{}, false
			}
			res = u
			hasOrigin = u.env != "" || strings.HasPrefix(u.raw, "http://") || strings.HasPrefix(u.raw, "https://") || strings.HasPrefix(u.raw, "/")
			continue
		}
		if ok {
			if (res.raw == "http://" || res.raw == "https://") && res.env == "" && u.env != "" {
				res = u
				hasOrigin = true
				continue
			}
			if u.env != "" {
				return javaURL{}, false
			}
			if len(res.raw)+len(u.raw) > 4096 {
				return javaURL{}, false
			}
			res.raw += u.raw
			continue
		}
		// Unresolved dynamic segment: only safe immediately after a path separator "/"
		// on a known origin/path!
		if !hasOrigin || !strings.HasSuffix(res.raw, "/") {
			return javaURL{}, false
		}
		res.raw += "{}"
	}
	if !hasOrigin {
		return javaURL{}, false
	}
	return res, true
}

package discovery

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// This small lexer handles call argument boundaries and template strings. It
// never runs a package manager, a compiler plugin, or a repository script.
type jsToken struct {
	suffixCall  string // final template interpolation, only a simple helper call
	value       string
	line        int
	literal     bool
	escaped     bool // the literal contained a backslash, not decoded for JS object keys
	skipped     bool // consumed non-string literal (JS regex, Python multiline string, Go rune)
	baseAndPath bool // literal forwarding of a client base URL and its path parameter
}

func startsTokens(tokens []jsToken, parts ...string) bool {
	if len(tokens) < len(parts) {
		return false
	}
	for j, p := range parts {
		if tokens[j].literal || tokens[j].skipped || tokens[j].value != p {
			return false
		}
	}
	return true
}

// Preserve only simple leading expressions for lexical resolution. Path
// parameter expressions remain anonymous and never enter scan evidence.
var jsName = regexp.MustCompile(`^[a-zA-Z_$][a-zA-Z_$0-9]*$`)
var jsSegment = regexp.MustCompile(`^([a-zA-Z_$][a-zA-Z_$0-9]*)\[([a-zA-Z_$][a-zA-Z_$0-9]*)(?:\.[a-zA-Z_$][a-zA-Z_$0-9]*)*\]$`)

func jsString(src string, start, depth int) (string, int) {
	return jsTemplate(src, start, depth, nil)
}

func jsTemplate(src string, start, depth int, suffix *string) (string, int) {
	quote := src[start]
	var value strings.Builder
	if depth > 12 {
		return "", len(src)
	}
	for i := start + 1; i < len(src); i++ {
		switch {
		case src[i] == quote:
			return value.String(), i + 1
		case src[i] == '\\' && i+1 < len(src):
			i++
			value.WriteByte(src[i])
		case quote == '`' && strings.HasPrefix(src[i:], "${"):
			begin := i + 2
			level := 1
			i = begin
			for i < len(src) && level > 0 {
				switch src[i] {
				case '"', '\'', '`':
					_, i = jsString(src, i, depth+1)
					continue
				case '{':
					level++
				case '}':
					level--
				}
				i++
			}
			if level != 0 {
				return "", len(src)
			}
			expr := strings.TrimSpace(src[begin : i-1])
			if suffix != nil && i < len(src) && src[i] == quote && value.Len() > 0 {
				// Do not retain argument contents or evaluate an arbitrary expression.
				if name, args, ok := strings.Cut(expr, "("); ok && jsName.MatchString(name) && strings.HasSuffix(args, ")") && !strings.ContainsAny(args[:len(args)-1], "()") {
					*suffix = name
				}
			}
			if value.Len() == 0 && reJSEnvDot.MatchString(expr) {
				value.WriteString("{" + reJSEnvDot.FindStringSubmatch(expr)[1] + "}")
			} else if value.Len() == 0 && jsName.MatchString(expr) {
				value.WriteString("{=" + expr + "}")
			} else if value.String() == "/" && jsSegment.MatchString(expr) {
				match := jsSegment.FindStringSubmatch(expr)
				value.WriteString("{@" + match[1] + ":" + match[2] + "}")
			} else if strings.Contains(expr, "?${") {
				value.WriteByte('?')
			} else {
				value.WriteString("{}")
			}
			i--
		default:
			value.WriteByte(src[i])
		}
	}
	return "", len(src)
}

func jsIdentifier(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '$'
}

// Recognize a quoted JSX placeholder or a literal arm of a simple conditional.
// Never mask a whole expression: it may contain calls with real destinations.
func jsxPlaceholder(before []jsToken, tail string) bool {
	before = before[max(0, len(before)-96):]
	i := len(before) - 1
	if i < 3 || before[i].literal {
		return false
	}
	switch before[i].value {
	case "=": // placeholder="..."
	case "{", "?", ":":
		next := strings.TrimLeft(tail, " \t\r\n")
		if len(next) == 0 || (next[0] != '}' && next[0] != ':') {
			return false
		}
		i = jsxOpener(before, "{") - 1
	default:
		return false
	}
	if i < 3 || before[i].value != "=" || before[i-1].value != "placeholder" ||
		(!before[i-2].literal && (before[i-2].value == "-" || before[i-2].value == ".")) {
		return false
	}
	tag := jsxOpener(before[:i-1], "<")
	return tag >= 0 && jsName.MatchString(before[tag+1].value)
}

// Skip balanced expressions in earlier props and conditional tests. Stop
// at the boundary of an enclosing call, block, or already closed tag.
func jsxOpener(tokens []jsToken, want string) int {
	depth := 0
	for i := len(tokens) - 1; i >= 0; i-- {
		if tokens[i].literal {
			continue
		}
		v := tokens[i].value
		if depth == 0 && v == want {
			return i
		}
		switch v {
		case "}", "]", ")":
			depth++
		case "{", "[", "(":
			if depth == 0 {
				return -1
			}
			depth--
		case ">", ";", "const", "let", "var":
			if depth == 0 && want == "<" {
				return -1
			}
		}
	}
	return -1
}

// Recognize JSX closing tags like </div>, </Text.Field>, or </> so
// `<` followed by `/` is not misread as `< /regex/`.
func isJSXClosingTag(s string) bool {
	j := 1
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	if j < len(s) && s[j] == '>' {
		return true
	}
	if j >= len(s) || !(s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] == '_' || s[j] == '$') {
		return false
	}
	for j < len(s) && (jsIdentifier(s[j]) || s[j] == '.' || s[j] == '-') {
		j++
	}
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	return j < len(s) && s[j] == '>'
}

func jsCanStartRegex(tokens []jsToken, src string, i int) bool {
	if len(tokens) == 0 {
		return true
	}
	prev := tokens[len(tokens)-1]
	if prev.literal || prev.skipped {
		return false
	}
	switch prev.value {
	case "(", "[", "{", ",", ";", ":", "=", "?", "!", "&", "|", "^", "*", "%", ">", "~", "/":
		return true
	case "<":
		return !(i > 0 && src[i-1] == '<' && isJSXClosingTag(src[i:]))
	case "+", "-":
		if len(tokens) >= 2 && !tokens[len(tokens)-2].literal && !tokens[len(tokens)-2].skipped && tokens[len(tokens)-2].value == prev.value {
			return false
		}
		return true
	case "return", "throw", "case", "yield", "await", "typeof", "void", "delete", "in", "instanceof", "of", "new", "else", "do":
		return !(len(tokens) >= 2 && !tokens[len(tokens)-2].literal && !tokens[len(tokens)-2].skipped && tokens[len(tokens)-2].value == ".")
	}
	return false
}

// Scan a JavaScript regex literal /pattern/flags starting at start.
// Returns (endOffset, matched). On failure, endOffset is the byte offset of
// the line terminator (or len(src)) where scanning stopped.
// When dead is non-nil (repeated failed probes on the same line segment),
// bit 1 marks (!inClass) dead states and bit 2 marks (inClass) dead states,
// bounding total work across all regex probes on a line to O(lineLen).
func jsRegex(src string, start int, dead []uint8, deadBase int) (int, bool) {
	inClass := false
	failPos := len(src)
	for i := start + 1; i < len(src); i++ {
		if dead != nil {
			idx := i - deadBase
			bit := uint8(1)
			if inClass {
				bit = 2
			}
			if idx >= 0 && idx < len(dead) && dead[idx]&bit != 0 {
				failPos = i
				goto markDead
			}
		}
		switch src[i] {
		case '\n', '\r':
			failPos = i
			goto markDead
		case '\\':
			if i+1 >= len(src) || src[i+1] == '\n' || src[i+1] == '\r' {
				failPos = i + 1
				goto markDead
			}
			i++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				i++
				for i < len(src) && (src[i] >= 'a' && src[i] <= 'z' || src[i] >= 'A' && src[i] <= 'Z') {
					i++
				}
				return i, true
			}
		}
	}
markDead:
	if dead != nil {
		inClass = false
		for i := start + 1; i < failPos && i < len(src); i++ {
			idx := i - deadBase
			bit := uint8(1)
			if inClass {
				bit = 2
			}
			if idx >= 0 && idx < len(dead) {
				if dead[idx]&bit != 0 {
					break
				}
				dead[idx] |= bit
			}
			switch src[i] {
			case '\\':
				i++
			case '[':
				inClass = true
			case ']':
				inClass = false
			}
		}
	}
	return failPos, false
}

func jsTokens(src string) ([]jsToken, string) {
	// Most source files average several bytes per token. Cap the hint
	// for bundles containing very long string literals.
	tokens := make([]jsToken, 0, min(len(src)/6, 16384))
	var masked []byte
	line := 1
	regexFailEnd := -1
	var regexDead []uint8
	regexDeadBase := 0
	for i := 0; i < len(src); {
		start := i
		t := jsToken{line: line}
		switch {
		case src[i] <= ' ':
			i++
		case strings.HasPrefix(src[i:], "//"):
			if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(src)
			}
			masked = maskComment(src, masked, start, i)
		case strings.HasPrefix(src[i:], "/*"):
			if n := strings.Index(src[i+2:], "*/"); n >= 0 {
				i += n + 4
			} else {
				i = len(src)
			}
			masked = maskComment(src, masked, start, i)
		case src[i] == '/' && jsCanStartRegex(tokens, src, i):
			if i >= regexFailEnd {
				regexDead = nil
				regexFailEnd = -1
			} else if regexDead == nil {
				regexDead = make([]uint8, regexFailEnd-i)
				regexDeadBase = i
			}
			if end, ok := jsRegex(src, i, regexDead, regexDeadBase); ok {
				i = end
				t.skipped = true
			} else {
				if regexFailEnd < 0 {
					regexFailEnd = end
				}
				i++
				t.value = "/"
			}
		case src[i] == '"' || src[i] == '\'' || src[i] == '`':
			t.literal = true
			t.value, i = jsTemplate(src, i, 0, &t.suffixCall)
			if t.value == "{}{}" {
				switch src[start:i] {
				case "`${this.baseUrl}${path}`", "`${this.baseURL}${path}`":
					t.baseAndPath = true
				}
			}
			t.escaped = strings.Contains(src[start:i], "\\")
			if strings.Contains(t.value, "://") && jsxPlaceholder(tokens, src[i:]) && !strings.Contains(src[start:i], "${") {
				masked = maskComment(src, masked, start, i)
			}
		case jsIdentifier(src[i]):
			for i < len(src) && jsIdentifier(src[i]) {
				i++
			}
			t.value = src[start:i]
		default:
			i++
			t.value = src[start:i]
		}
		if t.literal || t.skipped || t.value != "" {
			tokens = append(tokens, t)
		}
		line += strings.Count(src[start:i], "\n")
	}
	if masked != nil {
		src = string(masked)
	}
	return tokens, src
}

// Recognize request<T>(...), including object and nested generic response types.
func jsArguments(tokens []jsToken) (args, rest []jsToken) {
	argsStart, argsEnd, restStart, ok := jsArgumentsRange(tokens, 0)
	if !ok {
		return nil, nil
	}
	return tokens[argsStart:argsEnd], tokens[restStart:]
}

func jsArgumentsRange(tokens []jsToken, start int) (argsStart, argsEnd, restStart int, ok bool) {
	const maxScan = 512
	pos := start
	limit := min(len(tokens), start+maxScan)
	if pos < limit && !tokens[pos].literal && !tokens[pos].skipped && tokens[pos].value == "<" {
		depth := 1
		pos++
		for pos < limit && depth > 0 {
			if !tokens[pos].literal && !tokens[pos].skipped {
				switch tokens[pos].value {
				case "<":
					depth++
				case ">":
					if pos > start+1 && !tokens[pos-1].literal && !tokens[pos-1].skipped && tokens[pos-1].value == "=" && tokens[pos-1].line == tokens[pos].line {
						// Arrow type `=>` inside generic type arguments.
					} else {
						depth--
					}
				}
			}
			pos++
		}
		if depth != 0 {
			return 0, 0, 0, false
		}
	}
	if pos >= len(tokens) || tokens[pos].literal || tokens[pos].skipped || tokens[pos].value != "(" {
		return 0, 0, 0, false
	}
	open := pos
	end := min(len(tokens), open+maxScan)
	depth := 0
	for i := open; i < end; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return open + 1, i, i + 1, true
			}
		}
	}
	return 0, 0, 0, false
}

// Append one placeholder per nonliteral operand. Stop at the end of
// the URL argument, even when an operand is itself a function call.
func jsConcat(prefix string, args []jsToken) string {
	var b strings.Builder
	b.WriteString(prefix)
	start, depth := 0, 0
	for i, t := range args {
		if depth == 0 && i == start {
			// A final flag can add a query string or fragment without
			// adding a path segment. If either arm can extend the path,
			// treating the choice as an ID could invent a different caller.
			part := args[i:]
			if len(part) >= 7 && !t.literal && t.value == "(" && !part[1].literal &&
				jsName.MatchString(part[1].value) && part[2].value == "?" && part[4].value == ":" {
				if len(part) == 7 && part[6].value == ")" && jsNonPathSuffix(part[3]) && jsNonPathSuffix(part[5]) {
					return b.String()
				}
				return ""
			}
			if t.literal {
				b.WriteString(t.value)
			} else {
				b.WriteString("{}")
			}
		}
		if t.literal {
			continue
		}
		switch t.value {
		case "(":
			depth++
		case ")":
			depth--
		case ",":
			if depth == 0 {
				return b.String()
			}
		case "+":
			if depth == 0 {
				start = i + 1
			}
		}
	}
	return b.String()
}

func jsNonPathSuffix(t jsToken) bool {
	return t.literal && !t.skipped && (t.value == "" || strings.HasPrefix(t.value, "?") || strings.HasPrefix(t.value, "#"))
}

// Bindings live only in the declaring block and its children. Unknown
// declarations still shadow outer values. Only immutable simple constants,
// single-return path builders and direct request forwarders are evaluated.
type jsBinding struct {
	urls          []string
	builder       bool
	parameter     bool
	queryVariant  bool
	segments      []string
	forward       string
	fetchArgs     int
	returnsJSON   bool
	querySuffix   bool
	initMethod    string
	axios         jsAxiosSource
	axiosBase     string
	openAPICtor   bool
	openAPIClient bool
	openAPIBase   string
	queryHook     bool
}

type jsAxiosSource uint8

const (
	jsAxiosImport jsAxiosSource = iota + 1
	jsAxiosClient
	jsAxiosUnknown
)

// Resolve a static Axios baseURL expression strictly. Rejects conditionals,
// calls, interpolations, query/fragment, double slashes, userinfo, and
// whitespace/control characters.
func jsStaticAxiosBaseURL(scope *jsScope, expr []jsToken) (string, bool) {
	if len(expr) == 0 || len(expr) > 64 {
		return "", false
	}
	var b strings.Builder
	segStart, depth := 0, 0
	appendSeg := func(seg []jsToken) bool {
		if len(seg) == 0 {
			return false
		}
		switch {
		case len(seg) == 5 && startsTokens(seg, "process", ".", "env", ".") &&
			!seg[4].literal && !seg[4].skipped && jsName.MatchString(seg[4].value):
			b.WriteString("{" + seg[4].value + "}")
			return true
		case len(seg) == 7 && startsTokens(seg, "import", ".", "meta", ".", "env", ".") &&
			!seg[6].literal && !seg[6].skipped && jsName.MatchString(seg[6].value):
			b.WriteString("{" + seg[6].value + "}")
			return true
		case len(seg) == 1 && seg[0].literal:
			urls := scope.expand(seg[0].value, "")
			if len(urls) != 1 {
				return false
			}
			b.WriteString(urls[0])
			return true
		case len(seg) == 1 && !seg[0].literal && !seg[0].skipped && jsName.MatchString(seg[0].value):
			bind := scope.lookup(seg[0].value)
			if bind.builder || bind.queryVariant || len(bind.urls) != 1 {
				return false
			}
			b.WriteString(bind.urls[0])
			return true
		default:
			return false
		}
	}
	for i, t := range expr {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case "+":
			if depth == 0 {
				if !appendSeg(expr[segStart:i]) {
					return "", false
				}
				segStart = i + 1
			}
		}
	}
	if depth != 0 || !appendSeg(expr[segStart:]) {
		return "", false
	}
	raw := b.String()
	if len(raw) == 0 || len(raw) > 2048 {
		return "", false
	}
	for _, r := range raw {
		if r <= ' ' || r == '\x7f' {
			return "", false
		}
	}
	if strings.Contains(raw, "{}") || strings.Contains(raw, "{@") || strings.Contains(raw, "{=") || strings.ContainsAny(raw, "?#\\") {
		return "", false
	}
	switch {
	case strings.HasPrefix(raw, "{"):
		env, rest, ok := strings.Cut(raw[1:], "}")
		if !ok || env == "" || !jsName.MatchString(env) {
			return "", false
		}
		if strings.ContainsAny(rest, "{}") || strings.Contains(rest, "//") {
			return "", false
		}
		if rest != "" && !strings.HasPrefix(rest, "/") {
			return "", false
		}
		return raw, true
	case strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://"):
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return "", false
		}
		afterScheme := raw[strings.Index(raw, "://")+3:]
		if strings.Contains(afterScheme, "//") || strings.ContainsAny(afterScheme, "{}") {
			return "", false
		}
		return raw, true
	case strings.HasPrefix(raw, "/"):
		if strings.Contains(raw, "//") || strings.ContainsAny(raw, "{}") {
			return "", false
		}
		return raw, true
	default:
		return "", false
	}
}

// Combine an Axios instance baseURL with a per-call URL using Axios semantics.
func jsJoinAxiosURL(baseURL, callURL string) (string, bool) {
	if baseURL == "" {
		return callURL, true
	}
	if strings.HasPrefix(callURL, "http://") || strings.HasPrefix(callURL, "https://") {
		return callURL, true
	}
	if strings.HasPrefix(callURL, "//") || strings.HasPrefix(callURL, "{") || strings.Contains(callURL, "://") {
		return "", false
	}
	if callURL == "" {
		return baseURL, true
	}
	if strings.HasPrefix(callURL, "?") || strings.HasPrefix(callURL, "#") {
		return baseURL + callURL, true
	}
	joined := strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(callURL, "/")
	if len(joined) > 4096 {
		return "", false
	}
	return joined, true
}

// Validate an Axios options object. Spreads, computed keys, adapters, and
// __proto__ are always rejected. Static baseURL is permitted only on
// axios.create(...) (allowBaseURL == true), never on per-call config.
func jsAxiosOptions(scope *jsScope, options []jsToken, allowBaseURL bool) (string, bool) {
	if len(options) < 2 || !startsTokens(options, "{") || !startsTokens(options[len(options)-1:], "}") {
		return "", false
	}
	baseURL := ""
	seenBase := false
	for _, field := range jsCallParts(options[1 : len(options)-1]) {
		if len(field) == 0 || field[0].literal || field[0].skipped || !jsName.MatchString(field[0].value) ||
			len(field) > 1 && !startsTokens(field[1:], ":") {
			return "", false
		}
		switch field[0].value {
		case "adapter", "__proto__":
			return "", false
		case "baseURL":
			if !allowBaseURL || seenBase {
				return "", false
			}
			seenBase = true
			expr := field[:1]
			if len(field) > 1 {
				expr = field[2:]
			}
			resolved, ok := jsStaticAxiosBaseURL(scope, expr)
			if !ok {
				return "", false
			}
			baseURL = resolved
		}
	}
	return baseURL, true
}

func jsAxiosInstance(scope *jsScope, call []jsToken) (jsAxiosSource, string) {
	args, rest := jsArguments(call)
	if args == nil || !jsEnd(call[1+len(args):]) || len(rest) > 0 && rest[0].value == "." {
		return jsAxiosUnknown, ""
	}
	options := jsCallParts(args)
	if len(options) > 1 {
		return jsAxiosUnknown, ""
	}
	if len(options) == 1 {
		baseURL, ok := jsAxiosOptions(scope, options[0], true)
		if !ok {
			return jsAxiosUnknown, ""
		}
		return jsAxiosClient, baseURL
	}
	return jsAxiosClient, ""
}

// Defaults may be set after a function using the client is declared.
// Exclude those names file-wide rather than assuming source order.
func jsAxiosOverrides(tokens []jsToken) map[string]bool {
	overrides := map[string]bool{}
	for i := 2; i+1 < len(tokens); i++ {
		if tokens[i].value != "defaults" || tokens[i-1].value != "." {
			continue
		}
		next := tokens[i+1].value
		if next == "=" || next == "[" || next == "." && i+2 < len(tokens) &&
			(tokens[i+2].value == "baseURL" || tokens[i+2].value == "adapter") {
			overrides[tokens[i-2].value] = true
		}
	}
	return overrides
}

type jsScope struct {
	parent *jsScope
	names  map[string]jsBinding
}

func (s *jsScope) bind(name string, b jsBinding) {
	if s.names == nil {
		s.names = map[string]jsBinding{}
	}
	s.names[name] = b
}

func (s *jsScope) lookup(name string) jsBinding {
	for depth := 0; s != nil && depth < 64; depth++ {
		if b, ok := s.names[name]; ok {
			return b
		}
		s = s.parent
	}
	return jsBinding{}
}

// Avoid using an enclosing path constant when a function parameter hides it.
func (s *jsScope) shadowParams(before []jsToken) {
	n := len(before)
	if n >= 2 && before[n-1].value == ">" && before[n-2].value == "=" {
		n -= 2
		if n > 0 && jsName.MatchString(before[n-1].value) {
			s.bind(before[n-1].value, jsBinding{parameter: true})
			return
		}
	}
	for n > 0 && n > len(before)-128 && before[n-1].value != ")" {
		switch before[n-1].value {
		case ";", "{", "}", "=":
			return
		}
		n--
	}
	for i := n - 2; i >= 0 && i > n-128; i-- {
		if before[i].value == "(" {
			if i > 0 {
				switch before[i-1].value {
				case "if", "while", "switch", "for":
					return
				}
			}
			for j := i + 1; j < n-1; j++ {
				if j == i+1 || before[j-1].value == "," {
					s.bind(before[j].value, jsBinding{parameter: true})
				}
			}
			return
		}
	}
}

// An immutable string table can select between a small number of route
// prefixes. Resolve only simple object literals asserted "as const".
func jsSegments(tokens []jsToken) []string {
	var values []string
	for len(tokens) >= 3 && len(values) <= 8 {
		if tokens[0].value == "}" && tokens[1].value == "as" && tokens[2].value == "const" {
			return values
		}
		if !jsName.MatchString(tokens[0].value) || tokens[1].value != ":" || !tokens[2].literal || !jsName.MatchString(tokens[2].value) {
			return nil
		}
		values = append(values, tokens[2].value)
		tokens = tokens[3:]
		if len(tokens) > 0 && tokens[0].value == "," {
			tokens = tokens[1:]
		}
	}
	return nil
}

func (s *jsScope) expand(value, parameter string) []string {
	if strings.HasPrefix(value, "/{@") {
		index, suffix, _ := strings.Cut(value[3:], "}")
		name, selector, ok := strings.Cut(index, ":")
		if !ok || parameter == "" || selector != parameter {
			return nil
		}
		var urls []string
		for _, segment := range s.lookup(name).segments {
			urls = append(urls, "/"+segment+suffix)
		}
		return urls
	}
	if strings.HasPrefix(value, "{=") {
		name, suffix, _ := strings.Cut(value[2:], "}")
		b := s.lookup(name)
		if b.queryVariant {
			return nil // A suffix could extend the path in only one branch.
		}
		if len(b.urls) == 1 && !b.builder && len(b.urls[0])+len(suffix) <= 4096 {
			return []string{b.urls[0] + suffix}
		}
		// Preserve the prior dynamic-origin behavior for a relative
		// path, but never infer a path from a query string alone.
		value = "{}" + suffix
	}
	return []string{value}
}

func jsRequestName(name string) bool {
	return strings.HasPrefix(name, "request") || strings.HasSuffix(name, "Request") || strings.HasPrefix(name, "fetch")
}

func jsEnd(tokens []jsToken) bool {
	return len(tokens) == 1 || tokens[1].value == ";" || tokens[1].value == "}" || tokens[1].line > tokens[0].line && tokens[1].value != "+"
}

// A flag may add query parameters without changing the operation. Accept
// only two complete root-relative literals with the same path, and use
// that path only when the constant is the entire request argument.
func jsQueryVariant(init []jsToken) string {
	if len(init) < 5 || init[1].value != "?" || init[3].value != ":" ||
		init[0].literal || !jsName.MatchString(init[0].value) || !init[2].literal || !init[4].literal {
		return ""
	}
	if len(init) > 5 && init[5].value != ";" && init[5].value != "}" {
		// A newline alone need not end the second arm, e.g. .replace(...).
		next := init[5]
		if next.line == init[4].line || next.literal || !jsName.MatchString(next.value) ||
			next.value == "in" || next.value == "instanceof" {
			return ""
		}
	}
	a, _, qa := strings.Cut(init[2].value, "?")
	b, _, qb := strings.Cut(init[4].value, "?")
	if (!qa && !qb) || a != b || !strings.HasPrefix(a, "/") || strings.HasPrefix(a, "//") ||
		strings.ContainsAny(a, "#\\") || strings.Contains(a, "{@") {
		return ""
	}
	return a
}

// Keep an explicit environment origin even if no local service matches it.
func jsEnvOrigin(tokens []jsToken) string {
	switch {
	case len(tokens) >= 5 && tokens[0].value == "process":
		tokens = tokens[1:]
	case len(tokens) >= 7 && tokens[0].value == "import" && tokens[1].value == "." && tokens[2].value == "meta":
		tokens = tokens[3:]
	default:
		return ""
	}
	if tokens[0].value == "." && tokens[1].value == "env" && tokens[2].value == "." && jsName.MatchString(tokens[3].value) {
		return tokens[3].value
	}
	return ""
}

// Handle `const { SHIPPING_ADDR = ”, CATALOG_ADDR: cat = ” } = process.env`
// and `const { VITE_API_URL } = import.meta.env`.
func (s *jsScope) bindDestructuredEnv(tokens []jsToken) bool {
	if len(tokens) < 7 || tokens[0].value != "const" || !startsTokens(tokens[1:], "{") {
		return false
	}
	closeIdx := -1
	depth := 0
	limit := min(len(tokens), 128)
	for i := 1; i < limit; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "{", "(", "[":
			depth++
		case "}", ")", "]":
			depth--
			if depth == 0 {
				closeIdx = i
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 2 || closeIdx+1 >= len(tokens) || !startsTokens(tokens[closeIdx+1:], "=") {
		return false
	}
	rhs := tokens[closeIdx+2:]
	var afterEnv []jsToken
	switch {
	case len(rhs) >= 3 && startsTokens(rhs, "process", ".", "env"):
		afterEnv = rhs[3:]
	case len(rhs) >= 5 && startsTokens(rhs, "import", ".", "meta", ".", "env"):
		afterEnv = rhs[5:]
	default:
		return false
	}
	if len(afterEnv) > 0 && !afterEnv[0].literal && !afterEnv[0].skipped && (afterEnv[0].value == "." || afterEnv[0].value == "[") {
		return false
	}
	for _, entry := range jsCallParts(tokens[2:closeIdx]) {
		if len(entry) == 0 || entry[0].literal || entry[0].skipped || !jsName.MatchString(entry[0].value) {
			continue
		}
		envKey := entry[0].value
		localName := envKey
		if len(entry) >= 3 && startsTokens(entry[1:], ":") && !entry[2].literal && !entry[2].skipped && jsName.MatchString(entry[2].value) {
			localName = entry[2].value
		}
		s.bind(localName, jsBinding{urls: []string{"{" + envKey + "}"}})
	}
	return true
}

// Resolve `new [globalThis.|window.]URL(pathExpr[, baseExpr])[.href | .toString()]`.
func (s *jsScope) newURL(expr []jsToken) ([]string, []jsToken) {
	var afterCtor []jsToken
	switch {
	case len(expr) >= 4 && startsTokens(expr, "new", "URL", "("):
		afterCtor = expr[2:]
	case len(expr) >= 6 && (startsTokens(expr, "new", "globalThis", ".", "URL", "(") || startsTokens(expr, "new", "window", ".", "URL", "(")):
		afterCtor = expr[4:]
	default:
		return nil, nil
	}
	args, rest := jsArguments(afterCtor)
	if args == nil {
		return nil, nil
	}
	if len(rest) >= 2 && startsTokens(rest, ".", "href") {
		rest = rest[2:]
	} else if len(rest) >= 4 && startsTokens(rest, ".", "toString", "(", ")") {
		rest = rest[4:]
	}
	parts := jsCallParts(args)
	if len(parts) == 0 || len(parts) > 2 {
		return nil, nil
	}
	for _, p := range parts {
		if len(p) >= 3 && startsTokens(p, ".", ".", ".") {
			return nil, nil
		}
	}
	pathURLs := s.argumentURLs(parts[0])
	if len(pathURLs) == 0 {
		return nil, nil
	}
	if len(parts) == 1 {
		return pathURLs, rest
	}
	var baseURLs []string
	if env := jsEnvOrigin(parts[1]); env != "" {
		baseURLs = []string{"{" + env + "}"}
	} else {
		baseURLs = s.argumentURLs(parts[1])
	}
	var out []string
	for _, p := range pathURLs {
		if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
			out = append(out, p)
			continue
		}
		if strings.HasPrefix(p, "//") {
			continue
		}
		if strings.HasPrefix(p, "/") {
			if len(baseURLs) == 0 {
				out = append(out, p)
				continue
			}
			for _, b := range baseURLs {
				switch {
				case strings.HasPrefix(b, "{"):
					if key, _, ok := strings.Cut(b[1:], "}"); ok && key != "" {
						out = append(out, "{"+key+"}"+p)
					} else {
						out = append(out, p)
					}
				case strings.HasPrefix(b, "http://") || strings.HasPrefix(b, "https://"):
					if u, err := url.Parse(b); err == nil && u.User == nil && u.Hostname() != "" {
						out = append(out, u.Scheme+"://"+u.Host+p)
					}
				default:
					out = append(out, p)
				}
			}
			continue
		}
		// Relative path without leading "/": require a known base URL.
		for _, b := range baseURLs {
			if joined, ok := jsJoinAxiosURL(b, p); ok {
				out = append(out, joined)
			}
		}
	}
	return out, rest
}

func jsCreateClientBaseURL(scope *jsScope, call []jsToken) (string, bool) {
	args, rest := jsArguments(call)
	if args == nil || len(rest) > 0 && rest[0].value == "." {
		return "", false
	}
	parts := jsCallParts(args)
	if len(parts) == 0 {
		return "", true
	}
	if len(parts) > 1 {
		return "", false
	}
	opts := parts[0]
	if len(opts) < 2 || !startsTokens(opts, "{") || !startsTokens(opts[len(opts)-1:], "}") {
		return "", false
	}
	baseURL := ""
	seen := false
	for _, field := range jsCallParts(opts[1 : len(opts)-1]) {
		if len(field) == 0 || field[0].literal || field[0].skipped || !jsName.MatchString(field[0].value) {
			continue
		}
		if field[0].value == "baseUrl" || field[0].value == "baseURL" {
			if seen {
				return "", false
			}
			seen = true
			expr := field[:1]
			if len(field) > 2 && startsTokens(field[1:], ":") {
				expr = field[2:]
			}
			if resolved, ok := jsStaticAxiosBaseURL(scope, expr); ok {
				baseURL = resolved
			} else {
				return "", false
			}
		}
	}
	return baseURL, true
}

// jsURLBindingUnmutated verifies a local URL variable is not reassigned or
// path/origin-mutated within its declaring block. searchParams mutations are safe.
func jsURLBindingUnmutated(name string, rest []jsToken) bool {
	depth := 0
	for i := 0; i < len(rest); i++ {
		t := rest[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			depth++
			continue
		case "}":
			depth--
			if depth < 0 {
				return true
			}
			continue
		}
		if t.value != name {
			continue
		}
		if i > 0 && !rest[i-1].literal && !rest[i-1].skipped && rest[i-1].value == "." {
			continue
		}
		// Reassignment: `u = ...` (not `u ==` or `u ===`).
		if i+1 < len(rest) && !rest[i+1].literal && !rest[i+1].skipped && rest[i+1].value == "=" &&
			!(i+2 < len(rest) && !rest[i+2].literal && !rest[i+2].skipped && rest[i+2].value == "=") {
			return false
		}
		// Property mutation that changes the destination: `u.pathname = ...`, `u.href = ...`, etc.
		if i+3 < len(rest) && startsTokens(rest[i+1:], ".") &&
			!rest[i+2].literal && !rest[i+2].skipped &&
			!rest[i+3].literal && !rest[i+3].skipped && rest[i+3].value == "=" &&
			!(i+4 < len(rest) && !rest[i+4].literal && !rest[i+4].skipped && rest[i+4].value == "=") {
			switch rest[i+2].value {
			case "pathname", "href", "host", "hostname", "origin", "protocol":
				return false
			}
		}
	}
	return true
}

func (s *jsScope) declaration(tokens []jsToken, overrides map[string]bool, directFetch, async bool) {
	if s.bindDestructuredEnv(tokens) {
		return
	}
	if len(tokens) < 4 || !jsName.MatchString(tokens[1].value) {
		return
	}
	name := tokens[1].value
	s.bind(name, jsBinding{})
	switch tokens[0].value {
	case "function":
		params, body := jsArguments(tokens[2:])
		if directFetch {
			if binding, ok := jsFetchBinding(params, body); ok && (!async || binding.fetchArgs > 0) {
				s.bind(name, binding)
				return
			}
		}
		if len(body) >= 2 && body[0].value == ":" && body[1].value == "string" {
			body = body[2:]
		}
		if len(params) > 0 && len(body) >= 4 && body[0].value == "{" && body[1].value == "return" && body[2].literal &&
			(body[3].value == "}" || body[3].value == ";" && len(body) >= 5 && body[4].value == "}") {
			s.bind(name, jsBinding{urls: s.expand(body[2].value, params[0].value), builder: true})
		}
	case "let":
		init := tokens[2:]
		if startsTokens(init, ":") {
			init = jsSkipTypeAnnotation(init)
		}
		if len(init) < 2 || !startsTokens(init, "=") {
			return
		}
		init = init[1:]
		if urls, rest := s.newURL(init); len(urls) > 0 && (len(rest) == 0 || jsEnd(append([]jsToken{{line: init[0].line}}, rest...))) {
			if jsURLBindingUnmutated(name, rest) {
				s.bind(name, jsBinding{urls: urls})
			}
		}
	case "const":
		init := tokens[2:]
		if startsTokens(init, ":") {
			init = jsSkipTypeAnnotation(init)
		}
		if len(init) < 2 || !startsTokens(init, "=") {
			return
		}
		init = init[1:]
		if path := jsQueryVariant(init); path != "" {
			s.bind(name, jsBinding{urls: []string{path}, queryVariant: true})
			return
		}
		if urls, rest := s.newURL(init); len(urls) > 0 && (len(rest) == 0 || jsEnd(append([]jsToken{{line: init[0].line}}, rest...))) {
			if jsURLBindingUnmutated(name, rest) {
				s.bind(name, jsBinding{urls: urls})
			}
			return
		}
		switch env := jsEnvOrigin(init); {
		case len(init) >= 4 && startsTokens(init, "require", "(") && init[2].literal && init[2].value == "axios" &&
			startsTokens(init[3:], ")") && (jsEnd(init[3:]) || len(init) >= 6 && startsTokens(init[4:], ".", "default") && jsEnd(init[5:])):
			s.bind(name, jsBinding{axios: jsAxiosImport})
		case len(init) >= 4 && !init[0].literal && init[1].value == "." && init[2].value == "create" &&
			init[3].value == "(" && s.lookup(init[0].value).axios == jsAxiosImport:
			// Keep unresolved clients distinct from similarly named routers.
			client, baseURL := jsAxiosUnknown, ""
			if !overrides[name] && !overrides[init[0].value] {
				client, baseURL = jsAxiosInstance(s, init[3:])
			}
			s.bind(name, jsBinding{axios: client, axiosBase: baseURL})
		case len(init) >= 3 && !init[0].literal && !init[0].skipped && s.lookup(init[0].value).openAPICtor &&
			(startsTokens(init[1:], "(") || startsTokens(init[1:], "<")):
			if baseURL, ok := jsCreateClientBaseURL(s, init[1:]); ok {
				s.bind(name, jsBinding{openAPIClient: true, openAPIBase: baseURL})
			}
		case init[0].literal && jsEnd(init):
			s.bind(name, jsBinding{urls: s.expand(init[0].value, "")})
		case env != "":
			s.bind(name, jsBinding{urls: []string{"{" + env + "}"}})
		case init[0].value == "{":
			s.bind(name, jsBinding{segments: jsSegments(init[1:])})
		default:
			// const read = <T>(path: string) => request<T>(session, path)
			params, body := jsArguments(init)
			if len(params) == 0 || len(body) < 4 || body[0].value != "=" || body[1].value != ">" || !jsRequestName(body[2].value) {
				return
			}
			args, _ := jsArguments(body[3:])
			parts := jsCallParts(args)
			if len(parts) == 0 || (body[2].value == "fetch" && !jsKnownFetchOptions(parts)) {
				return
			}
			// Some wrappers accept a client or token before the URL.
			addr := parts[0]
			if len(parts) > 1 && body[2].value != "fetch" && len(addr) == 1 && !addr[0].literal && addr[0].value != params[0].value && len(s.lookup(addr[0].value).urls) == 0 {
				addr = parts[1]
			}
			if len(addr) == 1 && !addr[0].literal && addr[0].value == params[0].value {
				s.bind(name, jsBinding{forward: jsRequestMethod(args, "")})
			}
		}
	}
}

// A wrapper may take a request callback and a path argument. Honor options in
// that callback while excluding nested headers or bodies. A method on Axios
// comes from the function name, not the payload.
func jsRequestMethod(args []jsToken, method string) string {
	if method != "" {
		return method
	}
	objects := 0
	for i, t := range args {
		if objects == 1 && t.value == "method" && i+1 < len(args) {
			switch args[i+1].value {
			case ":":
				if i+2 >= len(args) || !args[i+2].literal || !isHTTPMethod(strings.ToUpper(args[i+2].value)) {
					return ""
				}
				method = strings.ToUpper(args[i+2].value)
			case ",", "}":
				if i > 0 && (args[i-1].value == "{" || args[i-1].value == ",") {
					return ""
				}
			}
		}
		if !t.literal {
			switch t.value {
			case "{":
				objects++
			case "}":
				objects--
			}
		}
	}
	if method == "" {
		return "GET"
	}
	return method
}

func jsCallParts(args []jsToken) [][]jsToken {
	spans := jsCallPartRanges(args, 0, len(args))
	parts := make([][]jsToken, len(spans))
	for i, span := range spans {
		parts[i] = args[span[0]:span[1]]
	}
	return parts
}

func jsCallPartRanges(tokens []jsToken, start, end int) [][2]int {
	var parts [][2]int
	partStart, depth := start, 0
	for i := start; i < end; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "{", "(", "[":
			depth++
		case "}", ")", "]":
			depth--
		case ",":
			if depth == 0 {
				parts = append(parts, [2]int{partStart, i})
				partStart = i + 1
			}
		}
	}
	if partStart < end {
		parts = append(parts, [2]int{partStart, end})
	}
	return parts
}

// A variable initializer or a spread can replace fetch's default method.
// A subsequent explicit method overrides a prior spread.
func jsKnownFetchOptions(parts [][]jsToken) bool {
	if len(parts) < 2 {
		return true
	}
	options := parts[1]
	if len(options) < 2 || options[0].value != "{" {
		return false
	}
	known := true
	for _, field := range jsCallParts(options[1 : len(options)-1]) {
		if len(field) >= 3 {
			switch field[0].value {
			case ".":
				known = false
			case "method":
				known = true
			}
		}
	}
	return known
}

// Resolve a complete argument only. A fallback literal in a conditional
// expression is not enough evidence for an operation.
func (s *jsScope) argumentURLs(arg []jsToken) []string {
	if len(arg) == 0 {
		return nil
	}
	if urls, rest := s.newURL(arg); len(urls) > 0 && len(rest) == 0 {
		return urls
	}
	if len(arg) == 3 && !arg[0].literal && !arg[0].skipped && startsTokens(arg[1:], ".", "href") {
		if b := s.lookup(arg[0].value); len(b.urls) > 0 && !b.builder && !b.queryVariant {
			return b.urls
		}
	}
	if len(arg) == 5 && !arg[0].literal && !arg[0].skipped && startsTokens(arg[1:], ".", "toString", "(", ")") {
		if b := s.lookup(arg[0].value); len(b.urls) > 0 && !b.builder && !b.queryVariant {
			return b.urls
		}
	}
	t := arg[0]
	b := s.lookup(t.value)
	if !t.literal && b.builder {
		params, rest := jsArguments(arg[1:])
		if len(rest) != 0 || len(params) == 0 {
			return nil
		}
		// A fixed selector must not expand to every entry of a string
		// table. Accept multiple values only for a forwarded parameter.
		if len(b.urls) > 1 && (len(params) != 1 || params[0].literal || !s.lookup(params[0].value).parameter) {
			return nil
		}
		return b.urls
	}
	if env := jsEnvOrigin(arg); env != "" {
		for i, part := range arg {
			if part.value == "+" && i+1 < len(arg) {
				return []string{jsConcat("{"+env+"}", arg[i+1:])}
			}
		}
		return nil
	}
	urls := b.urls
	if t.literal {
		if len(arg) == 1 && t.suffixCall != "" && s.lookup(t.suffixCall).querySuffix {
			t.value = strings.TrimSuffix(t.value, "{}")
		}
		urls = s.expand(t.value, "")
	}
	if len(arg) == 1 {
		return urls
	}
	if !t.literal && b.queryVariant {
		return nil
	}
	if len(arg) < 3 || arg[1].value != "+" {
		return nil
	}
	if len(urls) == 1 {
		return []string{jsConcat(urls[0], arg[2:])}
	}
	if len(urls) == 0 && !t.literal && !b.parameter && jsName.MatchString(t.value) {
		return []string{jsConcat("{}", arg[2:])}
	}
	return nil
}

func (s *jsScope) requestURLs(parts [][]jsToken, firstOnly, fetch bool, axiosBase string) ([]string, int) {
	if fetch && !jsKnownFetchOptions(parts) {
		return nil, 0
	}
	for i, arg := range parts {
		if firstOnly && i > 0 {
			break
		}
		urls := s.argumentURLs(arg)
		if len(urls) == 0 {
			continue
		}
		if axiosBase != "" {
			joined := make([]string, 0, len(urls))
			valid := true
			for _, u := range urls {
				j, ok := jsJoinAxiosURL(axiosBase, u)
				if !ok {
					valid = false
					break
				}
				joined = append(joined, j)
			}
			if !valid || len(joined) == 0 {
				return nil, 0
			}
			urls = joined
		}
		raw, _ := splitOrigin(urls[0])
		if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			// Only a standalone literal can add another source coordinate.
			// A request builder may span unrelated values, including credentials.
			if len(arg) == 1 && arg[0].literal && !arg[0].skipped {
				return urls, arg[0].line
			}
			return urls, 0
		}
	}
	return nil, 0
}

// An awaited api.get(path, options) is a client request. A bare
// api.get(path, handler) can register a route. Require the await and
// an API receiver rather than inferring HTTP from arbitrary map lookups.
func jsAwaitedAPI(before []jsToken) bool {
	n := len(before)
	if n < 3 || before[n-1].value != "." {
		return false
	}
	i := n - 2
	if i >= 3 && before[i-1].value == "." && jsName.MatchString(before[i].value) {
		i -= 2
	}
	return !before[i].literal && before[i].value == "api" &&
		!before[i-1].literal && before[i-1].value == "await"
}

// Detect generated TypeScript/JavaScript OpenAPI SDK files from leading
// header comments only (never from string literals inside code).
func isGeneratedJSSDK(relPath, content string) bool {
	for part := range strings.SplitSeq(strings.ReplaceAll(relPath, "\\", "/"), "/") {
		switch strings.ToLower(part) {
		case "doc", "docs", "example", "examples", "samples":
			return false
		}
	}
	header := content
	if len(header) > 4096 {
		header = header[:4096]
	}
	var comments strings.Builder
	i := 0
	for i < len(header) {
		for i < len(header) && (header[i] == ' ' || header[i] == '\t' || header[i] == '\r' || header[i] == '\n') {
			i++
		}
		if strings.HasPrefix(header[i:], "//") {
			end := strings.IndexByte(header[i:], '\n')
			if end < 0 {
				comments.WriteString(header[i:])
				break
			}
			comments.WriteString(header[i : i+end])
			comments.WriteByte('\n')
			i += end + 1
		} else if strings.HasPrefix(header[i:], "/*") {
			end := strings.Index(header[i+2:], "*/")
			if end < 0 {
				comments.WriteString(header[i:])
				break
			}
			comments.WriteString(header[i : i+end+4])
			comments.WriteByte('\n')
			i += end + 4
		} else {
			break
		}
	}
	lower := strings.ToLower(comments.String())
	if lower == "" {
		return false
	}
	for _, marker := range []string{
		"auto-generated by @hey-api/openapi-ts",
		"generated using openapi-typescript-codegen",
		"generated by openapi generator",
		"@generated",
		"do not edit",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// Recognize parenthesized client expressions such as `(options?.client ?? client)`
// preceding `.get<TResp, TErr>({ url: '/api/v1/items/{id}' })`.
func jsParenClientReceiver(tokens []jsToken, dotIdx int) bool {
	if dotIdx < 4 || tokens[dotIdx-1].literal || tokens[dotIdx-1].skipped || tokens[dotIdx-1].value != ")" {
		return false
	}
	depth := 0
	openIdx := -1
	for k := dotIdx - 1; k >= max(0, dotIdx-32); k-- {
		if tokens[k].literal || tokens[k].skipped {
			continue
		}
		switch tokens[k].value {
		case ")":
			depth++
		case "(":
			depth--
			if depth == 0 {
				openIdx = k
			}
		}
		if openIdx >= 0 {
			break
		}
	}
	if openIdx < 0 {
		return false
	}
	for k := openIdx + 1; k < dotIdx-1; k++ {
		if !tokens[k].literal && !tokens[k].skipped {
			lower := strings.ToLower(tokens[k].value)
			if lower == "client" || strings.HasSuffix(lower, "client") {
				return true
			}
		}
	}
	return false
}

// Extract literal `url` (and optional `method`) from an object-config OpenAPI
// call such as `{ url: '/api/v1/items/{id}', ...options }` or
// `{ method: 'GET', url: '/api/v2/dags' }`.
func jsObjectConfigCall(scope *jsScope, obj []jsToken, fixedMethod string, allowSpread bool) (method, rawURL string, ok bool) {
	if len(obj) < 2 || !startsTokens(obj, "{") || !startsTokens(obj[len(obj)-1:], "}") {
		return "", "", false
	}
	method = fixedMethod
	seenURL, seenMethod := false, false
	for _, field := range jsCallParts(obj[1 : len(obj)-1]) {
		if len(field) == 0 {
			continue
		}
		if len(field) >= 3 && startsTokens(field, ".", ".", ".") {
			if !allowSpread {
				return "", "", false
			}
			continue
		}
		if field[0].literal || field[0].skipped || !jsName.MatchString(field[0].value) {
			continue
		}
		if len(field) < 3 || !startsTokens(field[1:], ":") {
			continue
		}
		val := field[2:]
		switch field[0].value {
		case "url":
			if seenURL {
				return "", "", false
			}
			seenURL = true
			urls := scope.argumentURLs(val)
			if len(urls) != 1 {
				return "", "", false
			}
			rawURL = urls[0]
		case "method":
			if fixedMethod != "" {
				continue
			}
			if seenMethod || len(val) != 1 || !val[0].literal {
				return "", "", false
			}
			seenMethod = true
			m := strings.ToUpper(val[0].value)
			if !isHTTPMethod(m) {
				return "", "", false
			}
			method = m
		}
	}
	if method == "" || rawURL == "" {
		return "", "", false
	}
	raw, _ := splitOrigin(rawURL)
	if !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "", "", false
	}
	return method, rawURL, true
}

func jsNeedsFullScan(path, content string) bool {
	if isNextJSRouteFile(path) {
		return true
	}
	for _, needle := range []string{
		"etch", "equest", "axios", "://", ".env", "createClient(",
		".use(", ".register(", ".route(", "Router(", "express(", "fastify(", "Fastify(", "new Hono(",
		".get(", ".post(", ".put(", ".patch(", ".delete(", ".head(", ".options(",
		".get<", ".post<", ".put<", ".patch<", ".delete<", ".head<", ".options<",
		".GET(", ".POST(", ".PUT(", ".PATCH(", ".DELETE(", ".HEAD(", ".OPTIONS(",
	} {
		if strings.Contains(content, needle) {
			return true
		}
	}
	if strings.Contains(content, "await") && strings.Contains(content, "api") {
		return true
	}
	if strings.Contains(content, "export") && strings.Contains(content, "from") {
		return true
	}
	if strings.Contains(content, "module.exports") && strings.Contains(content, "require(") {
		return true
	}
	return false
}

func analyzeJSHTTP(sig *codeSignals, path, content string) string {
	sig.clients.module(path)
	clientSource := strings.Contains(content, "import") && (strings.Contains(content, "await") || strings.Contains(content, "@tanstack/react-query"))
	if !jsNeedsFullScan(path, content) && !clientSource {
		if !strings.Contains(content, "//") && !strings.Contains(content, "/*") {
			return content
		}
		_, content = jsTokens(content)
		return content
	}
	generatedSDK := isGeneratedJSSDK(path, content)
	tokens, content := jsTokens(content)
	if !generatedSDK && sdkSource(path) {
		sig.jsSDKRequests(path, tokens)
	}
	analyzeNextJSRoute(sig, path, tokens)
	sig.js.read(sig, path, tokens)
	// Reject JavaScript line separators that cannot be represented by
	// the file:line coordinates used for reviews.
	readable := !strings.ContainsAny(content, "\u2028\u2029") && strings.Count(content, "\r") == strings.Count(content, "\r\n")
	if clientSource && readable && !generatedSDK {
		sig.clients.consumer(path, tokens)
	}
	var clientCalls map[int]jsClientTarget
	var fetches map[int]string
	directFetch := readable && !generatedSDK && strings.Contains(content, "fetch") && directFetchOnly(tokens)
	writeJSON := readable && !generatedSDK && strings.Contains(content, "stringify") && jsGlobalJSON(tokens)
	readJSON := directFetch && strings.Contains(content, "json")
	readAxios := readable && !generatedSDK && !strings.Contains(content, "interceptors") && !strings.Contains(content, ".defaults")
	var overrides map[string]bool
	if strings.Contains(content, "axios") && strings.Contains(content, "defaults") {
		overrides = jsAxiosOverrides(tokens)
	}
	recordSDKOp := func(method, rawURL string) {
		raw, _ := splitOrigin(rawURL)
		raw, _, _ = strings.Cut(raw, "?")
		raw, _, _ = strings.Cut(raw, "#")
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			if u, err := url.Parse(raw); err == nil {
				raw = u.Path
			}
		}
		if norm := normalizeRoutePath(raw); norm != "" && norm != "/" {
			if sig.sdkOperations == nil {
				sig.sdkOperations = map[string]bool{}
			}
			sig.sdkOperations[method+" "+norm] = true
		}
	}
	scope := &jsScope{}
	for i, t := range tokens {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "import":
			if len(tokens)-i >= 6 && startsTokens(tokens[i:], "import", "{", "useQuery", "}", "from") && tokens[i+5].literal && tokens[i+5].value == "@tanstack/react-query" {
				scope.bind("useQuery", jsBinding{queryHook: true})
			}
			if i+3 < len(tokens) && !tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) {
				if startsTokens(tokens[i+2:], "from") && tokens[i+3].literal {
					switch tokens[i+3].value {
					case "axios":
						scope.bind(tokens[i+1].value, jsBinding{axios: jsAxiosImport})
					case "openapi-fetch":
						scope.bind(tokens[i+1].value, jsBinding{openAPICtor: true})
					}
				} else if i+6 < len(tokens) && startsTokens(tokens[i+2:], ",", "{") {
					end := min(len(tokens), i+68)
					for k := i + 4; k < end; k++ {
						if !tokens[k].literal && !tokens[k].skipped && tokens[k].value == "}" {
							if k+2 < len(tokens) && startsTokens(tokens[k+1:], "from") && tokens[k+2].literal && tokens[k+2].value == "axios" {
								scope.bind(tokens[i+1].value, jsBinding{axios: jsAxiosImport})
							}
							break
						}
					}
				}
			} else if i+5 < len(tokens) && startsTokens(tokens[i+1:], "{") {
				end := min(len(tokens), i+68)
				for k := i + 2; k < end; k++ {
					if !tokens[k].literal && !tokens[k].skipped && tokens[k].value == "}" {
						if k+2 < len(tokens) && startsTokens(tokens[k+1:], "from") && tokens[k+2].literal &&
							(tokens[k+2].value == "openapi-fetch" || strings.HasPrefix(tokens[k+2].value, "@hey-api/client")) {
							for _, part := range jsCallParts(tokens[i+2 : k]) {
								if len(part) == 1 && part[0].value == "createClient" {
									scope.bind("createClient", jsBinding{openAPICtor: true})
								} else if len(part) == 3 && part[0].value == "createClient" && startsTokens(part[1:], "as") && jsName.MatchString(part[2].value) {
									scope.bind(part[2].value, jsBinding{openAPICtor: true})
								}
							}
						}
						break
					}
				}
			}
			continue
		case "{":
			scope = &jsScope{parent: scope}
			scope.shadowParams(tokens[:i])
			continue
		case "}":
			if scope.parent != nil {
				scope = scope.parent
			}
			continue
		case "const", "let", "var", "function":
			async := i > 0 && startsTokens(tokens[i-1:], "async")
			scope.declaration(tokens[i:], overrides, directFetch, async)
			continue
		}
		if directFetch && (i == 0 || tokens[i-1].value != ".") && startsTokens(tokens[i+1:], "=") && !startsTokens(tokens[i+2:], "=") && !startsTokens(tokens[i+2:], ">") {
			// A reassigned helper no longer proves anything about its calls.
			b := scope.lookup(t.value)
			if b.fetchArgs != 0 || b.initMethod != "" || b.querySuffix {
				scope.bind(t.value, jsBinding{})
			}
		}
		var method string
		fetchArgs := 0
		callScope := scope
		if i >= 2 && tokens[i-2].value == "=" && tokens[i-1].value == ">" {
			// An expression-bodied arrow function has no opening brace.
			callScope = &jsScope{parent: scope}
			callScope.shadowParams(tokens[:i])
		}
		axiosClient := false
		axiosBase := ""
		axiosRead := false
		openAPIClient := false
		openAPIBase := ""
		parenClient := false
		if i >= 2 && tokens[i-1].value == "." && isHTTPMethod(strings.ToUpper(t.value)) {
			receiver := tokens[i-2].value
			if i >= 4 && tokens[i-4].value == "=" && tokens[i-3].value == ">" {
				callScope = &jsScope{parent: scope}
				callScope.shadowParams(tokens[:i-2])
			}
			binding := callScope.lookup(receiver)
			axios := binding.axios
			axiosRead = readAxios && axios == jsAxiosImport && !overrides[receiver]
			switch {
			case axios == jsAxiosUnknown || axios == jsAxiosImport && overrides[receiver]:
				continue
			case axios == jsAxiosClient || axios == jsAxiosImport:
				if tokens[i-2].literal || i >= 3 && tokens[i-3].value == "." {
					continue
				}
				method = strings.ToUpper(t.value)
				axiosClient = true
				axiosBase = binding.axiosBase
			case binding.openAPIClient:
				if tokens[i-2].literal || i >= 3 && tokens[i-3].value == "." {
					continue
				}
				method = strings.ToUpper(t.value)
				openAPIClient = true
				openAPIBase = binding.openAPIBase
			case jsParenClientReceiver(tokens, i-1):
				method = strings.ToUpper(t.value)
				parenClient = true
			case generatedSDK && (receiver == "client" || strings.HasSuffix(strings.ToLower(receiver), "client")):
				method = strings.ToUpper(t.value)
				parenClient = true
			case receiver == "axios" || jsAwaitedAPI(tokens[:i]):
				method = strings.ToUpper(t.value)
			case isConventionalJSRouter(receiver):
				continue
			}
		}
		if i+1 >= len(tokens) || (tokens[i+1].value != "(" && tokens[i+1].value != "<") {
			continue
		}
		if i == 0 || tokens[i-1].value != "." {
			if t.value == "__request" {
				args, _ := jsArguments(tokens[i+1:])
				parts := jsCallParts(args)
				var cfgObj []jsToken
				if len(parts) >= 2 {
					cfgObj = parts[1]
				} else if len(parts) == 1 {
					cfgObj = parts[0]
				}
				if m, rawURL, ok := jsObjectConfigCall(callScope, cfgObj, "", false); ok {
					if generatedSDK {
						recordSDKOp(m, rawURL)
					} else {
						raw, env := splitOrigin(rawURL)
						sig.addCall(m, raw, env, fmt.Sprintf("%s:%d", path, t.line))
					}
				}
				continue
			}
			binding := callScope.lookup(t.value)
			method, fetchArgs = binding.forward, binding.fetchArgs
		}
		if fetchArgs == 0 && method == "" && !jsRequestName(t.value) {
			continue
		}
		firstOnly := fetchArgs != 0 || method != "" || t.value == "fetch"
		args, rest := jsArguments(tokens[i+1:])
		parts := jsCallParts(args)
		// Handle object-config OpenAPI calls:
		// (options?.client ?? client).get<TResp, TErr>({ url: '/api/v1/items/{id}', ...options })
		// or openapi-fetch client.get<T>({ url: '/api/v1/items/{id}' })
		if (parenClient || openAPIClient) && len(parts) == 1 && len(parts[0]) >= 2 && startsTokens(parts[0], "{") {
			if m, rawURL, ok := jsObjectConfigCall(callScope, parts[0], method, true); ok {
				if openAPIBase != "" {
					if joined, jok := jsJoinAxiosURL(openAPIBase, rawURL); jok {
						rawURL = joined
					} else {
						continue
					}
				}
				if generatedSDK {
					recordSDKOp(m, rawURL)
				} else {
					raw, env := splitOrigin(rawURL)
					sig.addCall(m, raw, env, fmt.Sprintf("%s:%d", path, t.line))
				}
			}
			continue
		}
		if parenClient {
			continue
		}
		if axiosClient {
			config := 1
			if method == "POST" || method == "PUT" || method == "PATCH" {
				config = 2 // The second argument is data, not options.
			}
			if len(parts) > config {
				if _, ok := jsAxiosOptions(callScope, parts[config], false); !ok {
					continue
				}
			}
		}
		if fetchArgs != 0 {
			if len(parts) == 0 || len(parts) > fetchArgs {
				continue
			}
			method = callScope.fetchMethod(parts)
			if method == "" {
				continue
			}
		}
		method = jsRequestMethod(args, method)
		if method == "" {
			continue
		}
		basePrefix := axiosBase
		if openAPIClient {
			basePrefix = openAPIBase
		}
		urls, urlLine := callScope.requestURLs(parts, firstOnly, t.value == "fetch", basePrefix)
		if generatedSDK {
			for _, u := range urls {
				recordSDKOp(method, u)
			}
			continue
		}
		start := len(sig.calls)
		for _, u := range urls {
			raw, env := splitOrigin(u)
			sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, t.line))
		}
		if len(urls) == 1 && len(sig.calls) == start+1 {
			if urlLine > t.line {
				if sig.clients.urlLines == nil {
					sig.clients.urlLines = map[string]int{}
				}
				sig.clients.urlLines[sig.calls[start].location] = urlLine
			}
			if method == "POST" || method == "PUT" || method == "PATCH" {
				call := sig.calls[start].location
				switch {
				case axiosRead && len(parts) == 2:
					sig.clients.jsRequest(call, "axios_data", parts[1])
				case writeJSON && (i == 0 || !startsTokens(tokens[i-1:], ".")):
					if t.value == "fetch" {
						if directFetch && len(parts) == 2 {
							sig.clients.jsRequest(call, "fetch_stringify", parts[1])
						}
					} else if fetchArgs > 0 || jsRequestName(t.value) {
						if opts := callScope.requestOptions(parts, method, urls[0]); opts != nil {
							sig.clients.jsRequest(call, "wrapper_options", opts)
						}
					}
				}
			}
			// A third argument opts into a potentially different decoder.
			jsonHelper := readJSON && fetchArgs != 0 && len(parts) <= 2 && callScope.lookup(t.value).returnsJSON
			if readable && !generatedSDK && (jsonHelper || axiosClient || directFetch && t.value == "fetch") {
				if clientCalls == nil {
					clientCalls = map[int]jsClientTarget{}
				}
				startExpr := i
				if axiosClient {
					startExpr = i - 2
				}
				clientCalls[startExpr] = jsClientTarget{call: sig.calls[start].location, json: jsonHelper}
			}
			switch {
			case readJSON && t.value == "fetch":
				sig.clients.fetchReads(sig.calls[start].location, path, tokens, i, args, rest)
				if fetches == nil {
					fetches = map[int]string{}
				}
				fetches[i] = sig.calls[start].location
			case axiosRead && len(parts) == 1:
				if read := jsAxiosRead(path, tokens, i, args, rest, callScope.lookup("useQuery").queryHook); read != nil {
					sig.clients.record(sig.calls[start].location, *read)
				}
			}
		}
	}
	if len(clientCalls) > 0 && strings.Contains(content, "export") {
		sig.clients.exports(path, tokens, clientCalls, fetches)
	}
	return content
}

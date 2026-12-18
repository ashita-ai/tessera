package discovery

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// PathCheck is a literal compared with the request URI in a handler or
// same-file helper. All line numbers are in the handler file. A comparison
// may reject requests and does not establish a route or an accepted value.
type PathCheck struct {
	PossibleRequests []RequestHint `json:"possible_requests,omitempty"`
	OmittedRequests  int           `json:"omitted_requests,omitempty"`
	Path             string        `json:"path"`
	Function         string        `json:"function"`
	Line             int           `json:"line"`
	Via              []int         `json:"via,omitempty"`
}

var (
	rustPathLiteral = regexp.MustCompile(`^"(?:/[a-zA-Z0-9_./{}:-]{0,200}|[a-zA-Z0-9_-]{1,96})"$`)
	axumHandler     = regexp.MustCompile(`^(?:(?:axum::)?routing::)?(get|post|put|delete|patch|head|options)\s*\(\s*(?:self::)?([a-zA-Z_]\w*)\s*,?\s*\)$`)
	rustURI         = regexp.MustCompile(`^([a-zA-Z_]\w*)\s*:\s*(?:(?:axum::)?http::)?Uri$`)
	rustStr         = regexp.MustCompile(`^([a-zA-Z_]\w*)\s*:\s*&\s*str$`)
	rustCall        = regexp.MustCompile(`\b([a-zA-Z_]\w*)\s*\(`)
	rustArm         = regexp.MustCompile(`^"(/[A-Za-z0-9_./-]+)"\s*=>`)
)

func maskRustLiteral(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			b.WriteByte('\n')
		} else {
			b.WriteByte('_')
		}
	}
}

func resolveAxumHandlers(src string, lines map[int]string, ops map[string]string, fns map[string][]rustFnSpan, spans map[string]HandlerSpan, checks map[string][]PathCheck) {
	for _, m := range reActixRouteCall.FindAllStringIndex(src, -1) {
		loc := lines[lineOfOffset(src, m[0])]
		method, template, ok := strings.Cut(ops[loc], " ")
		if !ok {
			continue
		}
		args, _ := extractBalancedParens(src, m[1]-1)
		parts := splitTopLevelArgs(args)
		if len(parts) != 2 {
			continue
		}
		path, literal := parseRustLiteral(parts[0])
		target := axumHandler.FindStringSubmatch(parts[1])
		if !literal || !strings.HasSuffix(template, normalizeRustPath(path)) || target == nil || !strings.EqualFold(method, target[1]) || len(fns[target[2]]) != 1 {
			continue
		}
		fn := fns[target[2]][0]
		spans[loc] = HandlerSpan{File: fn.file, Name: fn.name, Start: fn.attrStart, End: fn.endLine}
		if !strings.Contains(template, "{") {
			continue
		}
		params, _ := extractBalancedParens(src, fn.params)
		var uris []string
		for _, p := range splitTopLevelArgs(params) {
			if u := rustURI.FindStringSubmatch(p); u != nil {
				uris = append(uris, u[1])
			}
		}
		if len(uris) != 1 {
			continue
		}
		t := pathTrace{src: src, template: template, fns: fns, budget: 16}
		t.walk(fn, uris[0], nil)
		slices.SortFunc(t.checks, func(a, b PathCheck) int { return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line)) })
		checks[loc] = slices.CompactFunc(t.checks, func(a, b PathCheck) bool { return a.Path == b.Path && a.Line == b.Line })
	}
}

type pathTrace struct {
	src, template string
	fns           map[string][]rustFnSpan
	budget        int
	checks        []PathCheck
}

// Only follow the exact URI expression through positional arguments to a
// uniquely named free function. Fail closed on rebinding and complex types.
func (t *pathTrace) walk(fn rustFnSpan, name string, via []int) {
	if t.budget <= 0 || len(name) > 128 {
		return
	}
	t.budget--
	body := t.src[fn.body+1 : fn.end]
	if regexp.MustCompile(`\b(?:let|for)\s+(?:mut\s+)?` + name + `\b|\|[^|\n]*\b` + name + `\b[^|\n]*\|`).MatchString(body) {
		return
	}
	expr := name
	if len(via) == 0 {
		expr += ".path()"
	}
	term := `\b` + regexp.QuoteMeta(expr)
	equality := regexp.MustCompile(term + `\s*==\s*"(/[a-zA-Z0-9_./-]+)"`)
	for _, m := range equality.FindAllStringSubmatchIndex(body, -1) {
		if !strings.HasSuffix(strings.TrimSpace(body[:m[0]]), ".") {
			t.record(fn, via, m[2], body[m[2]:m[3]])
		}
	}
	match := regexp.MustCompile(`\bmatch\s+` + term + `\s*\{`)
	for _, m := range match.FindAllStringIndex(body, 64) {
		depth := 1
		for i := m[1]; i < len(body) && depth > 0; i++ {
			switch body[i] {
			case '{', '(', '[':
				depth++
			case '}', ')', ']':
				depth--
			case '"':
				if depth == 1 {
					if arm := rustArm.FindStringSubmatch(body[i:]); arm != nil {
						t.record(fn, via, i, arm[1])
					}
				}
			}
		}
	}
	if len(via) >= 2 {
		return
	}
	for _, m := range rustCall.FindAllStringSubmatchIndex(body, 512) {
		list := t.fns[body[m[2]:m[3]]]
		if len(list) != 1 || list[0] == fn {
			continue
		}
		prefix := strings.TrimSpace(body[:m[0]])
		if strings.HasSuffix(prefix, ".") || strings.HasSuffix(prefix, ":") {
			continue
		}
		raw, _ := extractBalancedParens(body, m[1]-1)
		args := splitTopLevelArgs(raw)
		pos := slices.Index(args, expr)
		if pos < 0 {
			continue
		}
		callee := list[0]
		signature, _ := extractBalancedParens(t.src, callee.params)
		params := splitTopLevelArgs(signature)
		if len(params) != len(args) || strings.ContainsAny(signature, "<'") {
			continue
		}
		if p := rustStr.FindStringSubmatch(params[pos]); p != nil {
			t.walk(callee, p[1], append(slices.Clone(via), lineOfOffset(t.src, fn.body+1+m[0])))
		}
	}
}

func (t *pathTrace) record(fn rustFnSpan, via []int, offset int, path string) {
	if len(path) > 200 || len(fn.name) > 128 {
		return
	}
	segments := strings.Split(path, "/")
	pattern := strings.Split(t.template, "/")
	if len(pattern) != len(segments) {
		return
	}
	for i, p := range pattern {
		if p == segments[i] {
			continue
		}
		if !strings.HasPrefix(p, "{") || !strings.HasSuffix(p, "}") || segments[i] == "" || segments[i] == "." || segments[i] == ".." {
			return
		}
	}
	t.checks = append(t.checks, PathCheck{Path: path, Line: lineOfOffset(t.src, fn.body+1+offset), Function: fn.name, Via: via})
}

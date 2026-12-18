package discovery

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// RequestHint joins a reqwest URL expression to a literal URI comparison by
// method and path only. The base URL is unknown. Never promote these to edges.
type RequestHint struct {
	Request    string `json:"request"`
	Invocation string `json:"invocation,omitempty"`
}

var (
	rustLocal        = regexp.MustCompile(`\blet\s+(?:mut\s+)?(\w+)\s*(?::[^=;]*)?=\s*(Self\s*\{)?`)
	rustClientStruct = regexp.MustCompile(`\bstruct\s+([A-Za-z_]\w*)\s*\{([^{}]*)\}`)
	rustClientField  = regexp.MustCompile(`\b(\w+)\s*:\s*reqwest::(?:blocking::)?Client\b`)
	rustURLField     = regexp.MustCompile(`\b(\w+)\s*:\s*(?:reqwest|url)::Url\b`)
	rustImpl         = regexp.MustCompile(`\bimpl\s+(\w+)\s*\{`)
	rustClientParam  = regexp.MustCompile(`^(\w+)\s*:\s*&\s*(\w+)$`)
	rustJoin         = regexp.MustCompile(`\b(\w+)\s*\.\s*(\w+)\s*\.\s*(post|get|put|delete|patch|head)\s*\(\s*(\w+)\s*\.\s*(\w+)\s*\.\s*join\s*\(\s*("/[\w./-]+"|&\s*format!\(\s*"/[\w./-]*\{\w+\}"\s*\))\s*\)\s*\??\s*\)`)
	rustFormatPath   = regexp.MustCompile(`"(/[\w./-]*/)\{(\w+)\}"`)
	rustMethodArg    = regexp.MustCompile(`\b(\w+)\s*\.\s*(\w+)\s*\(\s*("[\w-]+"|\w+)\s*[,)]`)
)

type rustClientType struct{ client, url string }
type rustRequestMethod struct{ verb, prefix, request string }
type rustMethodUse struct{ owner, name, argument, location, forward string }

// Limit the search to sibling modules of a handler with known path checks.
// Require both a typed client and a URL on the same receiver. A literal may
// enter the first string argument directly or through one forwarding method.
func attachRustRequests(tree fs.FS, ops map[string]string, spans map[string]HandlerSpan, checks map[string][]PathCheck, remaining int) {
	dirs := map[string][]string{}
	for loc, list := range checks {
		if len(list) > 0 {
			dir := path.Dir(spans[loc].File)
			dirs[dir] = append(dirs[dir], loc)
		}
	}
	for _, dir := range sortedKeys(dirs) {
		if remaining <= 0 {
			return
		}
		entries, err := fs.ReadDir(tree, dir)
		if err != nil || len(entries) > 256 {
			continue
		}
		sources := map[string]string{}
		types := map[string]rustClientType{}
		for _, entry := range entries {
			name := path.Join(dir, entry.Name())
			if !strings.HasSuffix(name, ".rs") || !entry.Type().IsRegular() || !pythonSourceFile(tree, name) || remaining <= 0 {
				continue
			}
			data, ok := readCandidate(tree, name, int64(min(remaining, 1<<20)))
			if !ok {
				continue
			}
			remaining -= len(data)
			src := maskRust(string(data), true)
			sources[name] = src
			for _, m := range rustClientStruct.FindAllStringSubmatch(src, -1) {
				c, u := rustClientField.FindStringSubmatch(m[2]), rustURLField.FindStringSubmatch(m[2])
				_, duplicate := types[m[1]]
				if duplicate || c == nil || u == nil {
					types[m[1]] = rustClientType{}
					continue
				}
				types[m[1]] = rustClientType{c[1], u[1]}
			}
		}
		if !slices.ContainsFunc(sortedKeys(types), func(k string) bool { return types[k].client != "" }) {
			continue
		}
		idx := rustJoinIndex{types: types, methods: map[string]rustRequestMethod{}, requests: map[string][]RequestHint{}}
		for _, name := range sortedKeys(sources) {
			idx.scan(name, sources[name])
		}
		idx.resolve()
		for _, loc := range dirs[dir] {
			method, _, _ := strings.Cut(ops[loc], " ")
			for i, c := range checks[loc] {
				checks[loc][i].PossibleRequests = idx.requests[method+" "+c.Path]
			}
		}
	}
}

type rustJoinIndex struct {
	types    map[string]rustClientType
	methods  map[string]rustRequestMethod
	uses     []rustMethodUse
	requests map[string][]RequestHint
}

func (idx *rustJoinIndex) scan(file, src string) {
	type block struct {
		start, end int
		owner      string
	}
	var impls []block
	for _, m := range rustImpl.FindAllStringSubmatchIndex(src, 256) {
		owner := src[m[2]:m[3]]
		if idx.types[owner].client != "" {
			impls = append(impls, block{m[1], findMatchingBrace(src, m[1]-1), owner})
		}
	}
	fns := indexRustFnSpans(file, src)
	for _, key := range sortedKeys(fns) {
		for _, fn := range fns[key] {
			receivers := map[string]string{}
			for _, b := range impls {
				if fn.body >= b.start && fn.end < b.end {
					receivers["self"] = b.owner
				}
			}
			raw, _ := extractBalancedParens(src, fn.params)
			params := splitTopLevelArgs(raw)
			for _, p := range params {
				if m := rustClientParam.FindStringSubmatch(p); m != nil && idx.types[m[2]].client != "" {
					receivers[m[1]] = m[2]
				}
			}
			if len(receivers) == 0 {
				continue
			}
			body := src[fn.body+1 : fn.end]
			var arg string
			if len(params) > 1 && params[0] == "&self" && receivers["self"] != "" {
				if v := rustStr.FindStringSubmatch(params[1]); v != nil {
					arg = v[1]
				}
			}
			// Follow an explicit Self constructor in this method. Drop ambiguous
			// parameter names rather than carrying a type through shadowing.
			locals := map[string]int{}
			for _, m := range rustLocal.FindAllStringSubmatchIndex(body, -1) {
				name := body[m[2]:m[3]]
				if name == arg {
					arg = ""
				}
				_, bound := receivers[name]
				_, seen := locals[name]
				delete(receivers, name)
				locals[name] = m[1]
				if !bound && !seen && m[4] >= 0 && receivers["self"] != "" {
					receivers[name] = receivers["self"]
				}
			}
			location := func(i int) string { return fmt.Sprintf("%s:%d", file, lineOfOffset(src, fn.body+1+i)) }
			for _, m := range rustJoin.FindAllStringSubmatchIndex(body, 128) {
				value := func(n int) string { return body[m[2*n]:m[2*n+1]] }
				recv := value(1)
				typ := idx.types[receivers[recv]]
				if m[0] < locals[recv] || strings.HasSuffix(strings.TrimSpace(body[:m[0]]), ".") || recv != value(4) || typ.client != value(2) || typ.url != value(5) {
					continue
				}
				verb, loc := strings.ToUpper(value(3)), location(m[6])
				if strings.HasPrefix(value(6), `"`) {
					op := verb + " " + strings.Trim(value(6), `"`)
					idx.requests[op] = append(idx.requests[op], RequestHint{Request: loc})
				} else if f := rustFormatPath.FindStringSubmatch(value(6)); recv == "self" && f != nil && f[2] == arg {
					id := receivers[recv] + "." + fn.name
					if _, dup := idx.methods[id]; dup {
						idx.methods[id] = rustRequestMethod{}
						continue
					}
					idx.methods[id] = rustRequestMethod{verb, f[1], loc}
				}
			}
			for _, m := range rustMethodArg.FindAllStringSubmatchIndex(body, 512) {
				recv := body[m[2]:m[3]]
				if m[0] < locals[recv] || strings.HasSuffix(strings.TrimSpace(body[:m[0]]), ".") || receivers[recv] == "" {
					continue
				}
				value := body[m[6]:m[7]]
				use := rustMethodUse{owner: receivers[recv], name: body[m[4]:m[5]], argument: value, location: location(m[4])}
				if recv == "self" && arg != "" && value == arg {
					use.forward = fn.name
				}
				idx.uses = append(idx.uses, use)
			}
		}
	}
}

func (idx *rustJoinIndex) resolve() {
	forwards := map[string]rustRequestMethod{}
	for _, use := range idx.uses {
		if use.forward == "" {
			continue
		}
		target := idx.methods[use.owner+"."+use.name]
		if target.verb == "" {
			continue
		}
		id := use.owner + "." + use.forward
		if prev, ok := forwards[id]; ok && prev != target {
			target = rustRequestMethod{}
		}
		forwards[id] = target
	}
	for _, use := range idx.uses {
		if !strings.HasPrefix(use.argument, `"`) {
			continue
		}
		id := use.owner + "." + use.name
		method, ok := idx.methods[id]
		if !ok {
			method = forwards[id]
		}
		if method.verb == "" {
			continue
		}
		op := method.verb + " " + method.prefix + strings.Trim(use.argument, `"`)
		idx.requests[op] = append(idx.requests[op], RequestHint{Request: method.request, Invocation: use.location})
	}
}

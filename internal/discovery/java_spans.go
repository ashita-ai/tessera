package discovery

import (
	"io/fs"
	"strconv"
	"strings"
)

// JavaRouteSpans maps existing Java HTTP registration locations (file:line) to
// the full method span, starting at the first stacked annotation or modifier
// line through the closing brace of the method body.
func JavaRouteSpans(tree fs.FS, locations []string) map[string]HandlerSpan {
	files := map[string]map[int]string{}
	for _, loc := range locations {
		i := strings.LastIndexByte(loc, ':')
		if i <= 0 {
			continue
		}
		name := loc[:i]
		raw := loc[i+1:]
		if !strings.HasSuffix(name, ".java") || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || !javaApplicationSource(name) {
			continue
		}
		line, err := strconv.Atoi(raw)
		if err != nil || line <= 0 || strconv.Itoa(line) != raw {
			continue
		}
		if files[name] == nil {
			files[name] = map[int]string{}
		}
		files[name][line] = loc
	}

	out := map[string]HandlerSpan{}
	remaining := 32 << 20
	for _, name := range sortedKeys(files) {
		if remaining <= 0 {
			break
		}
		if !pythonSourceFile(tree, name) {
			continue
		}
		data, ok := readCandidate(tree, name, int64(min(remaining, 1<<20)))
		if !ok {
			continue
		}
		remaining -= len(data)
		indexJavaSpans(name, string(data), files[name], out)
	}
	return out
}

func indexJavaSpans(file, src string, locations map[int]string, out map[string]HandlerSpan) {
	tokens := javaTokens(src)
	if strings.Contains(src, "RestHandler") {
		visitRestClasses(file, tokens, func(_ string, abstract bool, u restUnit) {
			if abstract || !u.direct {
				return
			}
			span := u.spans["prepareRequest"]
			for _, route := range u.routes {
				if loc := locations[route.line]; loc != "" && span.Name != "" {
					out[loc] = span
				}
			}
		})
	}
	if len(tokens) == 0 {
		return
	}
	start, parens := 0, 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			if parens > 0 {
				parens--
			}
		case ";":
			if parens == 0 {
				start = i + 1
			}
		case "{":
			if parens != 0 {
				continue
			}
			header := tokens[start:i]
			if methodName, matchedLocs := javaMethodHeaderMatches(header, locations); methodName != "" && len(matchedLocs) > 0 {
				closeIdx := javaMatchBrace(tokens, i)
				if closeIdx > i {
					span := HandlerSpan{
						File:  file,
						Name:  methodName,
						Start: header[0].line,
						End:   tokens[closeIdx].line,
					}
					for _, loc := range matchedLocs {
						out[loc] = span
					}
					i = closeIdx
					start = closeIdx + 1
					continue
				}
			}
			start = i + 1
		case "}":
			if parens == 0 {
				start = i + 1
			}
		}
	}
}

func javaMatchBrace(tokens []jsToken, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// javaMethodHeaderMatches verifies that header describes a concrete method
// declaration (not a class, interface, enum, record, or field initializer) and
// returns its method name plus any requested registration locations found on
// its annotations or method name line.
func javaMethodHeaderMatches(header []jsToken, locations map[int]string) (string, []string) {
	if len(header) == 0 {
		return "", nil
	}
	var matched []string
	seenLoc := map[string]bool{}
	addLine := func(line int) {
		if loc := locations[line]; loc != "" && !seenLoc[loc] {
			seenLoc[loc] = true
			matched = append(matched, loc)
		}
	}
	for i := 0; i < len(header); i++ {
		t := header[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "=", "class", "interface", "enum", "record":
			return "", nil
		case "@":
			addLine(t.line)
			i++
			for i+2 < len(header) && !header[i+1].literal && header[i+1].value == "." {
				i += 2
			}
			if i+1 < len(header) && !header[i+1].literal && header[i+1].value == "(" {
				closeIdx := javaMatchParen(header, i+1)
				if closeIdx < 0 {
					return "", nil
				}
				i = closeIdx
			}
		case "(":
			if i > 0 && !header[i-1].literal && !header[i-1].skipped && jsName.MatchString(header[i-1].value) {
				addLine(header[i-1].line)
				return header[i-1].value, matched
			}
			return "", nil
		}
	}
	return "", nil
}

func javaMatchParen(tokens []jsToken, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

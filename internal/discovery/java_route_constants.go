package discovery

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Restrict computed paths to short additions of literal Strings and named
// static final String fields. Do not evaluate calls or stringify objects.
var restFieldName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,95}$`)

type routeField struct {
	value, location string
}

type routeFields map[string]routeField

// Nonconstant declarations shadow imports too. A second declaration is
// ambiguous, even when both fields happen to have the same literal.
func (fields routeFields) observe(file string, header []jsToken) {
	for i, t := range header {
		if t.literal || !restFieldName.MatchString(t.value) || i+1 < len(header) && header[i+1].value != "=" && header[i+1].value != "," {
			continue
		}
		var field routeField
		_, duplicate := fields[t.value]
		if !duplicate && i >= 3 && len(header) == i+3 && header[i+1].value == "=" && header[i+2].literal &&
			(javaName(header[i-3:i]) == "staticfinalString" || javaName(header[i-3:i]) == "finalstaticString") {
			field = routeField{header[i+2].value, fmt.Sprintf("%s:%d", file, t.line)}
		}
		fields[t.value] = field
		break
	}
}

// Only reopen a file observed by the scanner in the same service. Never
// construct filesystem paths from package names or import expressions.
type routeFieldIndex struct {
	sources   map[string]string
	loaded    map[string]routeFields
	remaining int
}

func (idx *routeFieldIndex) remember(file string) {
	if idx.sources == nil {
		idx.sources = make(map[string]string)
	}
	name := strings.TrimSuffix(path.Base(file), ".java")
	if prev, ok := idx.sources[name]; ok && prev != file {
		file = ""
	}
	idx.sources[name] = file
}

func (idx *routeFieldIndex) lookup(tree fs.FS, owner, field string) routeField {
	if idx.loaded == nil {
		idx.loaded = make(map[string]routeFields)
		idx.remaining = 8 << 20
	}
	if known, ok := idx.loaded[owner]; ok {
		return known[field]
	}
	short := owner[strings.LastIndexByte(owner, '.')+1:]
	file := idx.sources[short]
	if file == "" || idx.remaining <= 0 || tree == nil || !pythonSourceFile(tree, file) {
		return routeField{}
	}
	idx.loaded[owner] = nil
	data, ok := readCandidate(tree, file, int64(min(1<<20, idx.remaining)))
	if !ok {
		return routeField{}
	}
	idx.remaining -= len(data)
	fields := classRouteFields(file, owner, javaTokens(string(data)))
	idx.loaded[owner] = fields
	return fields[field]
}

// Match the package and top-level class as well as the filename. Skip
// method bodies and nested types, even when they declare a field of the
// same name.
func classRouteFields(file, owner string, ts []jsToken) routeFields {
	var result routeFields
	pkg := ""
	start := 0
	for i := 0; i < len(ts); i++ {
		if ts[i].literal || ts[i].skipped {
			continue
		}
		switch ts[i].value {
		case ";":
			if start < i && ts[start].value == "package" {
				pkg = javaName(ts[start+1:i]) + "."
			}
			start = i + 1
		case "{":
			end := javaMatchBrace(ts, i)
			if end < 0 {
				return nil
			}
			for j := start; j+1 < i; j++ {
				if ts[j].literal || ts[j].value != "class" || ts[j+1].literal || pkg+ts[j+1].value != owner {
					continue
				}
				if result != nil {
					return nil
				}
				result = routeFields{}
				unit := restUnit{file: file, fields: result}
				unit.scanMembers(ts[i+1 : end])
				break
			}
			i, start = end, end+1
		}
	}
	return result
}

func (idx *routeFieldIndex) expand(tree fs.FS, u restUnit, expr []jsToken) (string, []string) {
	var result strings.Builder
	var sites []string
	for len(expr) > 0 {
		part := expr[0]
		expr = expr[1:]
		if part.literal {
			result.WriteString(part.value)
		} else {
			name := part.value
			var field routeField
			if len(expr) >= 2 && !expr[0].literal && expr[0].value == "." && !expr[1].literal {
				owner := u.imports[name]
				if owner == "" || !restFieldName.MatchString(expr[1].value) {
					return "", nil
				}
				field = idx.lookup(tree, owner, expr[1].value)
				expr = expr[2:]
			} else if local, ok := u.fields[name]; ok {
				field = local
			} else if owner := u.statics[name]; owner != "" && restFieldName.MatchString(name) {
				field = idx.lookup(tree, owner, name)
			}
			if field.location == "" {
				return "", nil
			}
			if !slices.Contains(sites, field.location) {
				sites = append(sites, field.location)
			}
			result.WriteString(field.value)
		}
		if result.Len() > 512 {
			return "", nil
		}
		if len(expr) == 0 {
			break
		}
		if len(expr) < 2 || expr[0].literal || expr[0].value != "+" {
			return "", nil
		}
		expr = expr[1:]
	}
	return result.String(), sites
}

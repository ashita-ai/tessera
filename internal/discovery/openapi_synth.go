package discovery

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var (
	reColonParam        = regexp.MustCompile(`/:([A-Za-z_][A-Za-z0-9_]*)`)
	reFlaskParam        = regexp.MustCompile(`<(?:[a-zA-Z_]+:)?([A-Za-z_][A-Za-z0-9_]*)>`)
	reNextOptionalParam = regexp.MustCompile(`\[\[\.\.\.([A-Za-z_][A-Za-z0-9_]*)\]\]`)
	reNextParam         = regexp.MustCompile(`\[(?:\.\.\.)?([A-Za-z_][A-Za-z0-9_]*)\]`)
	reBraceParam        = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// SynthesizeOpenAPISpec generates a valid OpenAPI 3.0.3 YAML contract from extracted HTTP routes
// so services without explicit openapi.yaml files immediately have an inspectable contract catalog.
func SynthesizeOpenAPISpec(serviceName string, routes []string) string {
	return synthesizeOpenAPISpec(serviceName, routes, nil)
}

func synthesizeOpenAPISpec(serviceName string, routes []string, schemas *synthesizedSchemas) string {
	byPath := map[string][]string{}
	for _, r := range routes {
		parts := strings.SplitN(strings.TrimSpace(r), " ", 2)
		if len(parts) != 2 {
			continue
		}
		method := strings.ToUpper(parts[0])
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		default:
			continue
		}
		path := normalizeRoutePath(parts[1])
		if path == "" || !strings.HasPrefix(path, "/") {
			continue
		}
		byPath[path] = append(byPath[path], strings.ToLower(method))
	}
	if len(byPath) == 0 {
		return ""
	}

	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var b strings.Builder
	b.WriteString("openapi: 3.0.3\n")
	b.WriteString("info:\n")
	fmt.Fprintf(&b, "  title: %q\n", serviceName+" (Inferred API)")
	b.WriteString("  version: \"0.1.0-inferred\"\n")
	b.WriteString("  description: \"Automatically synthesized draft contract from source code routes.\"\n")
	b.WriteString("paths:\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "  %q:\n", p)
		methods := uniqueSorted(byPath[p])
		paramMatches := reBraceParam.FindAllStringSubmatch(p, -1)
		for _, m := range methods {
			fmt.Fprintf(&b, "    %s:\n", m)
			fmt.Fprintf(&b, "      summary: %q\n", fmt.Sprintf("Inferred %s %s", strings.ToUpper(m), p))
			if len(paramMatches) > 0 {
				b.WriteString("      parameters:\n")
				seenParam := map[string]bool{}
				for _, pm := range paramMatches {
					if seenParam[pm[1]] {
						continue
					}
					seenParam[pm[1]] = true
					fmt.Fprintf(&b, "        - name: %q\n", pm[1])
					b.WriteString("          in: path\n")
					b.WriteString("          required: true\n")
					b.WriteString("          schema:\n")
					b.WriteString("            type: string\n")
				}
			}
			b.WriteString("      responses:\n")
			b.WriteString("        \"200\":\n")
			b.WriteString("          description: OK\n")
			if schemas != nil {
				if respSchema := schemas.responses[strings.ToUpper(m)+" "+p]; respSchema != nil {
					b.WriteString("          content:\n")
					b.WriteString("            application/json:\n")
					writeOpenAPISchemaField(&b, "schema", respSchema, 14)
				}
			}
		}
	}
	if schemas != nil && len(schemas.schemas) > 0 {
		names := make([]string, 0, len(schemas.schemas))
		for name := range schemas.schemas {
			names = append(names, name)
		}
		sort.Strings(names)
		b.WriteString("components:\n")
		b.WriteString("  schemas:\n")
		for _, name := range names {
			model := schemas.schemas[name]
			fmt.Fprintf(&b, "    %s:\n", name)
			b.WriteString("      type: object\n")
			if len(model.fields) > 0 {
				b.WriteString("      properties:\n")
				var req []string
				for _, f := range model.fields {
					writeOpenAPISchemaField(&b, fmt.Sprintf("%q", f.name), f.schema, 8)
					if f.required {
						req = append(req, f.name)
					}
				}
				if len(req) > 0 {
					b.WriteString("      required:\n")
					for _, r := range req {
						fmt.Fprintf(&b, "        - %q\n", r)
					}
				}
			}
		}
	}
	return b.String()
}

func writeOpenAPISchemaField(b *strings.Builder, key string, s *resolvedSchema, indent int) {
	pad := strings.Repeat(" ", indent)
	if s == nil || s.kind == "" || s.kind == "any" {
		fmt.Fprintf(b, "%s%s: {}\n", pad, key)
		return
	}
	fmt.Fprintf(b, "%s%s:\n", pad, key)
	bodyPad := strings.Repeat(" ", indent+2)
	switch s.kind {
	case "ref":
		if s.nullable {
			fmt.Fprintf(b, "%sallOf:\n", bodyPad)
			fmt.Fprintf(b, "%s  - $ref: \"#/components/schemas/%s\"\n", bodyPad, s.refName)
			fmt.Fprintf(b, "%snullable: true\n", bodyPad)
		} else {
			fmt.Fprintf(b, "%s$ref: \"#/components/schemas/%s\"\n", bodyPad, s.refName)
		}
	case "array":
		fmt.Fprintf(b, "%stype: array\n", bodyPad)
		writeOpenAPISchemaField(b, "items", s.items, indent+2)
		if s.nullable {
			fmt.Fprintf(b, "%snullable: true\n", bodyPad)
		}
	default:
		fmt.Fprintf(b, "%stype: %s\n", bodyPad, s.kind)
		if s.nullable {
			fmt.Fprintf(b, "%snullable: true\n", bodyPad)
		}
	}
}

func normalizeRoutePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if !strings.HasPrefix(p, "/") {
		return ""
	}
	p = reColonParam.ReplaceAllString(p, "/{$1}")
	p = reFlaskParam.ReplaceAllString(p, "{$1}")
	p = reNextOptionalParam.ReplaceAllString(p, "{$1}")
	p = reNextParam.ReplaceAllString(p, "{$1}")
	// Collapse duplicate slashes
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

func uniqueSorted(in []string) []string {
	m := map[string]bool{}
	for _, s := range in {
		if s != "" {
			m[s] = true
		}
	}
	return sortedKeys(m)
}

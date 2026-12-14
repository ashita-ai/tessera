package openapi

import (
	"fmt"
	"mime"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// A media type remains part of the contract even without a schema (e.g.
// binary downloads). Each representation has its own independent schema.
type contentSchemas map[string]map[string]any

func (r *resolver) content(raw any, isRequest bool) contentSchemas {
	content := asMap(raw)
	schemas := make(contentSchemas, len(content))
	for _, key := range sortedKeys(content) {
		if strings.HasPrefix(key, "x-") && !strings.Contains(key, "/") {
			continue
		}
		kind, params, err := mime.ParseMediaType(key)
		if err != nil || !strings.Contains(kind, "/") {
			r.err = fmt.Errorf("invalid media type %q", key)
			return nil
		}
		if charset, ok := params["charset"]; ok {
			params["charset"] = strings.ToLower(charset)
		}
		name := mime.FormatMediaType(kind, params)
		if _, dup := schemas[name]; dup {
			r.err = fmt.Errorf("duplicate media type %q", key)
			return nil
		}
		schemas[name] = r.expand(asMap(asMap(content[key])["schema"]), 0, isRequest)
		if r.err != nil {
			return nil
		}
	}
	return schemas
}

func (schemas contentSchemas) collectFields(out map[string]struct{}) {
	for _, schema := range schemas {
		for _, field := range collectFieldPaths(schema, "") {
			out[field] = struct{}{}
		}
	}
}

// A more specific representation takes precedence over a wildcard range.
func (schemas contentSchemas) match(name string) (map[string]any, bool) {
	if schema, ok := schemas[name]; ok {
		return schema, true
	}
	kind, _, _ := strings.Cut(name, "/")
	if schema, ok := schemas[kind+"/*"]; ok {
		return schema, true
	}
	schema, ok := schemas["*/*"]
	return schema, ok
}

func diffContent(op, loc, dir string, old, newer contentSchemas, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	compare := func(name string, previous, next map[string]any) {
		path := loc
		if len(old) > 1 || len(newer) > 1 {
			path += "[" + name + "]"
		}
		diffSchema(op, path, "", previous, next, dir == "request", mode, changes)
	}
	for _, name := range sortedKeys(old) {
		if next, ok := newer.match(name); ok {
			compare(name, old[name], next)
			continue
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_MEDIA_TYPE_REMOVED",
			Operation: op, Path: op + "." + loc + "[" + name + "]", Direction: dir,
			Severity: engine.DirectionalSeverity(mode, true), OldValue: name,
			Message: fmt.Sprintf("%s no longer supports %s for %s", op, name, loc),
		})
	}
	for _, name := range sortedKeys(newer) {
		if _, ok := old[name]; ok {
			continue
		}
		if previous, ok := old.match(name); ok {
			// The new exact match can override an existing wildcard schema.
			compare(name, previous, newer[name])
			continue
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_MEDIA_TYPE_ADDED",
			Operation: op, Path: op + "." + loc + "[" + name + "]", Direction: dir,
			Severity: engine.DirectionalSeverity(mode, false), NewValue: name,
			Message: fmt.Sprintf("%s now supports %s for %s", op, name, loc),
		})
	}
}

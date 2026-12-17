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
type contentSchemas map[string]*schema

// Unlike a request body, a parameter has exactly one representation. Its
// schema constrains the named parameter, not the rest of the request.
func (r *resolver) parameterContent(param map[string]any) *schema {
	if _, exists := param["schema"]; exists {
		r.err = fmt.Errorf("cannot declare both schema and content")
		return nil
	}
	content := asMap(param["content"])
	if len(content) != 1 {
		r.err = fmt.Errorf("content must declare exactly one media type")
		return nil
	}
	key := sortedKeys(content)[0]
	name, err := mediaName(key)
	if err != nil {
		r.err = err
		return nil
	}
	media := r.mediaObject(content[key])
	if r.err != nil {
		return nil
	}
	if media == nil {
		r.err = fmt.Errorf("expected a media type object for %s", name)
		return nil
	}
	return r.expand(r.payloadSchema(media, name), 0, 0, true)
}

func (r *resolver) content(raw any, isRequest bool) contentSchemas {
	content := asMap(raw)
	schemas := make(contentSchemas, len(content))
	for _, key := range sortedKeys(content) {
		if strings.HasPrefix(key, "x-") && !strings.Contains(key, "/") {
			continue
		}
		name, err := mediaName(key)
		if err != nil {
			r.err = err
			return nil
		}
		if _, dup := schemas[name]; dup {
			r.err = fmt.Errorf("duplicate media type %q", key)
			return nil
		}
		media := r.mediaObject(content[key])
		if r.err != nil {
			return nil
		}
		rawSchema := r.payloadSchema(media, name)
		schemas[name] = r.expand(rawSchema, 0, 0, isRequest)
		if r.err != nil {
			return nil
		}
	}
	return schemas
}

// OpenAPI 3.2 allows reusable media types. A streaming item schema
// cannot be compared as if it constrained the entire response body.
func (r *resolver) mediaObject(raw any) map[string]any {
	media := asMap(raw)
	if !r.openAPI32 {
		return media
	}
	media = r.resolve(media)
	if r.err != nil {
		return nil
	}
	for _, key := range []string{"itemSchema", "prefixEncoding", "itemEncoding"} {
		if _, ok := media[key]; ok {
			r.err = fmt.Errorf("unsupported OpenAPI media field %s", key)
			return nil
		}
	}
	return media
}

func mediaName(key string) (string, error) {
	kind, params, err := mime.ParseMediaType(key)
	if err != nil || !strings.Contains(kind, "/") {
		return "", fmt.Errorf("invalid media type %q", key)
	}
	if charset, ok := params["charset"]; ok {
		params["charset"] = strings.ToLower(charset)
	}
	return mime.FormatMediaType(kind, params), nil
}

func (schemas contentSchemas) collectFields(out map[string]struct{}) {
	for _, schema := range schemas {
		schema.collectFields("", out)
	}
}

// A more specific representation takes precedence over a wildcard range.
func (schemas contentSchemas) match(name string) (*schema, bool) {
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

// When a response key is absent on one side of a diff, its payload may still
// be governed by the status range or, less specifically, by default.
func fallbackResponse(responses map[string]contentSchemas, code string) (contentSchemas, bool) {
	if len(code) != 3 || code[0] < '1' || code[0] > '5' {
		return nil, false
	}
	if code[1:] != "XX" {
		if code[1] < '0' || code[1] > '9' || code[2] < '0' || code[2] > '9' {
			return nil, false
		}
		if payload, ok := responses[code[:1]+"XX"]; ok {
			return payload, true
		}
	}
	payload, ok := responses["default"]
	return payload, ok
}

func diffContent(op, loc, dir string, old, newer contentSchemas, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	compare := func(name string, previous, next *schema) {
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

package openapi

import "strings"

// ResponseEnum identifies a named JSON response and a string enum reachable
// through its properties. Values are for comparing models, never a claim
// that a particular client executed a request.
type ResponseEnum struct {
	Model  string
	Field  string
	Values map[string]bool
}

// ResponseEnumAt is for validated OpenAPI 3 documents. Restrict evidence
// to one JSON media type, an exact success status and plain property paths.
func ResponseEnumAt(root map[string]any, operation, status, field string) (ResponseEnum, bool) {
	var none ResponseEnum
	method, route, ok := strings.Cut(operation, " ")
	if !ok || method == "HEAD" || !literalStatus.MatchString(status) || !strings.HasPrefix(status, "2") || field == "" {
		return none, false
	}
	item := asMap(asMap(root["paths"])[route])
	op := asMap(item[strings.ToLower(method)])
	response := keyObject(root, responseMap(op["responses"])[status], "#/components/responses/")
	content := asMap(response["content"])
	if item["$ref"] != nil || op["$ref"] != nil || len(content) != 1 {
		return none, false
	}
	const prefix = "#/components/schemas/"
	schema := asMap(asMap(content["application/json"])["schema"])
	ref, _ := schema["$ref"].(string)
	model, ok := strings.CutPrefix(ref, prefix)
	if !ok || model == "" || len(model) > 128 {
		return none, false
	}
	for _, part := range strings.Split(field, ".") {
		obj := keyObject(root, schema, prefix)
		key, array := strings.CutSuffix(part, "[]")
		if !simpleKeyObject(obj) || key == "" || strings.ContainsAny(key, "[]*") {
			return none, false
		}
		// A dotted key and a nested path can share the diff notation.
		props := asMap(obj["properties"])
		for name := range props {
			if strings.ContainsAny(name, ".[]") {
				return none, false
			}
		}
		prop := asMap(props[key])
		if ref, ok := prop["$ref"].(string); ok && len(prop) > 1 {
			// An annotation alongside a schema reference does not
			// constrain its values. Reject assertion siblings.
			for name := range prop {
				if name != "$ref" && name != "description" && name != "title" {
					return none, false
				}
			}
			prop = map[string]any{"$ref": ref}
		}
		schema = keyObject(root, prop, prefix)
		if array {
			if schema["type"] != "array" {
				return none, false
			}
			schema = keyObject(root, schema["items"], prefix)
		}
	}
	values, _ := schema["enum"].([]any)
	if schema["type"] != "string" || len(values) == 0 || len(values) > 256 {
		return none, false
	}
	out := ResponseEnum{Model: model, Field: field, Values: map[string]bool{}}
	for _, v := range values {
		text, ok := v.(string)
		if !ok || out.Values[text] {
			return none, false
		}
		out.Values[text] = true
	}
	return out, true
}

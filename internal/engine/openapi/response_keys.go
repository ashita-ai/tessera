package openapi

import (
	"fmt"
	"strings"
)

// ResponseKeySet is the union of named, response-visible properties of
// explicit JSON success objects. A nil Fields map means coverage is unknown.
// Open is meaningful only with coverage and is true unless every shape
// explicitly forbids extra keys. A named key need not be required or used.
type ResponseKeySet struct {
	Fields map[string]bool
	Open   bool
}

// ResponseKeys returns the same operation keys as Parse. It checks the
// original object shape before using normalized response visibility because
// normalization can flatten a composite schema into a single object.
func ResponseKeys(raw string) (map[string]ResponseKeySet, error) {
	var root map[string]any
	if err := UnmarshalDocument(raw, &root); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI YAML/JSON: %w", err)
	}
	doc, err := parseOpenAPIRoot(root)
	if err != nil {
		return nil, err
	}
	result := make(map[string]ResponseKeySet, len(doc.endpoints))
	for key, ep := range doc.endpoints {
		result[key] = responseKeys(root, ep)
	}
	return result, nil
}

func responseKeys(root map[string]any, ep *parsedEndpoint) ResponseKeySet {
	unknown := ResponseKeySet{}
	version, _ := root["openapi"].(string)
	_, swagger := root["swagger"]
	if ep.method == "HEAD" || root["jsonSchemaDialect"] != nil ||
		(!swagger && !strings.HasPrefix(version, "3.0.") && !strings.HasPrefix(version, "3.1.")) {
		return unknown
	}
	item := asMap(asMap(root["paths"])[ep.path])
	op := asMap(item[strings.ToLower(ep.method)])
	if item["$ref"] != nil || op["$ref"] != nil {
		return unknown
	}
	responses := responseMap(op["responses"])
	if mixed, ok := op["responses"].(map[any]any); ok && len(mixed) != len(responses) {
		return unknown // Distinct YAML keys normalized to the same status.
	}
	if _, fallback := responses["default"]; fallback && responses["2XX"] == nil {
		// The default might describe other successes, or only errors.
		return unknown
	}
	prefix := "#/components/responses/"
	if swagger {
		prefix = "#/responses/"
	}
	var result ResponseKeySet
	for code, value := range responses {
		if !strings.HasPrefix(code, "x-") && !literalStatus.MatchString(code) {
			return unknown
		}
		if !strings.HasPrefix(code, "2") {
			continue
		}
		response := keyObject(root, value, prefix)
		if response == nil {
			return unknown
		}
		if code == "204" || code == "205" {
			if response["schema"] != nil || response["content"] != nil {
				return unknown
			}
			continue
		}
		schemas := ep.responses[code]
		if len(schemas) == 0 {
			return unknown
		}
		if swagger {
			if !simpleKeyObject(keyObject(root, response["schema"], "#/definitions/")) {
				return unknown
			}
		} else {
			for name, raw := range asMap(response["content"]) {
				if strings.HasPrefix(name, "x-") && !strings.Contains(name, "/") {
					continue
				}
				media := asMap(raw)
				if media["$ref"] != nil || !simpleKeyObject(keyObject(root, media["schema"], "#/components/schemas/")) {
					return unknown
				}
			}
		}
		for name, s := range schemas {
			if s == nil || s.types != objectType || s.hidden || !jsonResponseMedia(name) {
				return unknown
			}
			if result.Fields == nil {
				result.Fields = map[string]bool{}
			}
			for field, property := range s.properties {
				if !property.hidden {
					result.Fields[field] = true
				}
			}
			result.Open = result.Open || !s.closed
		}
	}
	return result
}

func jsonResponseMedia(name string) bool {
	kind, _, _ := strings.Cut(name, ";")
	subtype, ok := strings.CutPrefix(kind, "application/")
	return ok && !strings.Contains(subtype, "*") && (subtype == "json" ||
		len(subtype) > len("+json") && strings.HasSuffix(subtype, "+json"))
}

// Only follow bare, local component references. Sibling constraints, custom
// URI scopes and cross-kind references need more than a property lookup.
func keyObject(root map[string]any, value any, prefix string) map[string]any {
	obj := asMap(value)
	for range 64 {
		ref, present := obj["$ref"]
		if !present {
			return obj
		}
		text, ok := ref.(string)
		name, local := strings.CutPrefix(text, prefix)
		if !ok || !local || len(obj) != 1 || name == "" || strings.ContainsAny(name, "/~%#") {
			return nil
		}
		obj = asMap(lookupRef(root, text))
	}
	return nil
}

// A value schema can forbid every extra key (e.g. not: {}). A bare type
// or an unrestricted schema is sufficient evidence of an open map.
func simpleExtraValues(value any) bool {
	if _, ok := value.(bool); ok {
		return true
	}
	extra := asMap(value)
	for key, v := range extra {
		switch key {
		case "title", "description", "example", "examples", "default":
		case "type":
			if name, ok := v.(string); !ok || jsonTypes[name] == 0 {
				return false
			}
		default:
			return false
		}
	}
	return extra != nil
}

// Only the outer object has to be simple. Its individual property values
// may be nullable, recursive or composed without changing the declared key.
func simpleKeyObject(obj map[string]any) bool {
	if obj["type"] != "object" {
		return false
	}
	props := asMap(obj["properties"])
	for key, value := range obj {
		switch key {
		case "type", "title", "description", "deprecated", "example", "examples", "default", "readOnly":
		case "additionalProperties":
			if !simpleExtraValues(value) {
				return false
			}
		case "nullable", "writeOnly":
			if value != false {
				return false
			}
		case "properties":
			if props == nil {
				return false
			}
			for _, property := range props {
				if flag, present := asMap(property)["writeOnly"]; present {
					if _, ok := flag.(bool); !ok {
						return false
					}
				}
			}
		case "required":
			names, ok := value.([]any)
			if !ok {
				return false
			}
			for _, v := range names {
				if name, ok := v.(string); !ok || props[name] == nil {
					return false
				}
			}
		default:
			if !strings.HasPrefix(key, "x-") {
				return false
			}
		}
	}
	return true
}

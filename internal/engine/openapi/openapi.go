package openapi

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Engine implements native OpenAPI 3.0 / 3.1 parsing and directional compatibility diffing:
//   - Requests (parameters & bodies) are diffed contravariantly.
//   - Responses (status codes & bodies) are diffed covariantly.
type Engine struct{}

// New returns an OpenAPI ContractEngine.
func New() *Engine { return &Engine{} }

func (e *Engine) Protocol() domain.Protocol { return domain.ProtocolOpenAPI }

var httpMethods = []string{"get", "post", "put", "patch", "delete", "head", "options"}

type parsedDoc struct {
	raw        map[string]any
	title      string
	version    string
	globalAuth bool
	endpoints  map[string]*parsedEndpoint // key: "GET /users/{id}"
}

type parsedEndpoint struct {
	key          string
	method       string
	path         string
	summary      string
	deprecated   bool
	authRequired bool
	params       map[string]*parsedParam // key: "in:name"
	reqRequired  bool
	reqSchema    map[string]any
	responses    map[string]map[string]any // statusCode -> expanded schema
}

type parsedParam struct {
	name     string
	in       string
	required bool
	schema   map[string]any
}

func (e *Engine) Parse(rawSpec string) (*engine.ParsedSpec, error) {
	doc, err := parseOpenAPI(rawSpec)
	if err != nil {
		return nil, err
	}
	keys := sortedKeys(doc.endpoints)
	ops := make([]domain.Operation, 0, len(keys))
	for _, k := range keys {
		ep := doc.endpoints[k]
		reqFields := collectFieldPaths(ep.reqSchema, "")
		for _, pKey := range sortedKeys(ep.params) {
			p := ep.params[pKey]
			reqFields = append(reqFields, fmt.Sprintf("%s.%s", p.in, p.name))
		}
		respFieldsSet := map[string]struct{}{}
		statusCodes := sortedKeys(ep.responses)
		for _, code := range statusCodes {
			if strings.HasPrefix(code, "2") || code == "default" {
				for _, f := range collectFieldPaths(ep.responses[code], "") {
					respFieldsSet[f] = struct{}{}
				}
			}
		}
		respFields := sortedKeys(respFieldsSet)
		sort.Strings(reqFields)
		ops = append(ops, domain.Operation{
			Key:            ep.key,
			Method:         ep.method,
			Path:           ep.path,
			Summary:        ep.summary,
			Deprecated:     ep.deprecated,
			RequestFields:  reqFields,
			ResponseFields: respFields,
			StatusCodes:    statusCodes,
			AuthRequired:   ep.authRequired,
		})
	}
	return &engine.ParsedSpec{
		Protocol:   domain.ProtocolOpenAPI,
		Title:      doc.title,
		Version:    doc.version,
		SpecHash:   engine.HashSpec(rawSpec),
		Operations: ops,
	}, nil
}

func (e *Engine) Diff(oldSpec, newSpec string, mode domain.CompatibilityMode) (*domain.DiffResult, error) {
	oldDoc, err := parseOpenAPI(oldSpec)
	if err != nil {
		return nil, fmt.Errorf("parse old openapi spec: %w", err)
	}
	newDoc, err := parseOpenAPI(newSpec)
	if err != nil {
		return nil, fmt.Errorf("parse new openapi spec: %w", err)
	}

	var changes []domain.DiffChange

	// Removed or modified endpoints
	for _, key := range sortedKeys(oldDoc.endpoints) {
		oldEP := oldDoc.endpoints[key]
		newEP, exists := newDoc.endpoints[key]
		if !exists {
			changes = append(changes, domain.DiffChange{
				Code:      "ENDPOINT_REMOVED",
				Operation: key,
				Path:      key,
				Direction: "operation",
				Severity:  breakingUnlessForward(mode),
				Message:   fmt.Sprintf("Endpoint %s was removed", key),
			})
			continue
		}
		diffEndpoint(oldEP, newEP, mode, &changes)
	}

	// Added endpoints
	for _, key := range sortedKeys(newDoc.endpoints) {
		if _, exists := oldDoc.endpoints[key]; !exists {
			sev := domain.SeverityInfo
			if mode == domain.CompatForward || mode == domain.CompatFull {
				sev = domain.SeverityBreaking
			}
			changes = append(changes, domain.DiffChange{
				Code:      "ENDPOINT_ADDED",
				Operation: key,
				Path:      key,
				Direction: "operation",
				Severity:  sev,
				Message:   fmt.Sprintf("Endpoint %s was added", key),
			})
		}
	}

	return engine.FinalizeDiff(domain.ProtocolOpenAPI, mode, changes), nil
}

func diffEndpoint(oldEP, newEP *parsedEndpoint, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	op := oldEP.key

	// Auth tightening (no auth -> auth required) breaks unauthenticated callers.
	if !oldEP.authRequired && newEP.authRequired {
		*changes = append(*changes, domain.DiffChange{
			Code:      "AUTH_REQUIREMENT_ADDED",
			Operation: op,
			Path:      op + " security",
			Direction: "auth",
			Severity:  breakingUnlessForward(mode),
			OldValue:  "none",
			NewValue:  "required",
			Message:   fmt.Sprintf("Authentication is now required on %s", op),
		})
	}

	// Parameters (contravariant: adding required or tightening breaks existing callers)
	for _, pKey := range sortedKeys(newEP.params) {
		newP := newEP.params[pKey]
		oldP, existed := oldEP.params[pKey]
		if !existed {
			if newP.required {
				*changes = append(*changes, domain.DiffChange{
					Code:      "REQUEST_PARAM_ADDED_REQUIRED",
					Operation: op,
					Path:      fmt.Sprintf("%s.request.%s.%s", op, newP.in, newP.name),
					FieldPath: fmt.Sprintf("%s.%s", newP.in, newP.name),
					Direction: "request",
					Severity:  breakingUnlessForward(mode),
					Message:   fmt.Sprintf("Required %s parameter %q was added to %s", newP.in, newP.name, op),
				})
			} else {
				*changes = append(*changes, domain.DiffChange{
					Code:      "REQUEST_PARAM_ADDED_OPTIONAL",
					Operation: op,
					Path:      fmt.Sprintf("%s.request.%s.%s", op, newP.in, newP.name),
					FieldPath: fmt.Sprintf("%s.%s", newP.in, newP.name),
					Direction: "request",
					Severity:  domain.SeverityInfo,
					Message:   fmt.Sprintf("Optional %s parameter %q was added to %s", newP.in, newP.name, op),
				})
			}
			continue
		}
		if !oldP.required && newP.required {
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_PARAM_MADE_REQUIRED",
				Operation: op,
				Path:      fmt.Sprintf("%s.request.%s.%s", op, newP.in, newP.name),
				FieldPath: fmt.Sprintf("%s.%s", newP.in, newP.name),
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				OldValue:  "optional",
				NewValue:  "required",
				Message:   fmt.Sprintf("%s parameter %q became required on %s", newP.in, newP.name, op),
			})
		}
		diffSchema(op, fmt.Sprintf("request.%s.%s", newP.in, newP.name), fmt.Sprintf("%s.%s", newP.in, newP.name),
			oldP.schema, newP.schema, true, mode, changes)
	}
	for _, pKey := range sortedKeys(oldEP.params) {
		if _, exists := newEP.params[pKey]; !exists {
			oldP := oldEP.params[pKey]
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_PARAM_REMOVED",
				Operation: op,
				Path:      fmt.Sprintf("%s.request.%s.%s", op, oldP.in, oldP.name),
				FieldPath: fmt.Sprintf("%s.%s", oldP.in, oldP.name),
				Direction: "request",
				Severity:  domain.SeverityWarning,
				Message:   fmt.Sprintf("%s parameter %q was removed from %s", oldP.in, oldP.name, op),
			})
		}
	}

	// Request Body (contravariant)
	if !oldEP.reqRequired && newEP.reqRequired {
		*changes = append(*changes, domain.DiffChange{
			Code:      "REQUEST_BODY_MADE_REQUIRED",
			Operation: op,
			Path:      op + ".request.body",
			Direction: "request",
			Severity:  breakingUnlessForward(mode),
			Message:   fmt.Sprintf("Request body became required on %s", op),
		})
	}
	if oldEP.reqSchema != nil || newEP.reqSchema != nil {
		diffSchema(op, "request.body", "", oldEP.reqSchema, newEP.reqSchema, true, mode, changes)
	}

	// Responses (covariant)
	for _, code := range sortedKeys(oldEP.responses) {
		oldResp := oldEP.responses[code]
		newResp, exists := newEP.responses[code]
		if !exists {
			sev := domain.SeverityWarning
			if strings.HasPrefix(code, "2") || code == "default" {
				sev = breakingUnlessForward(mode)
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      "RESPONSE_STATUS_REMOVED",
				Operation: op,
				Path:      fmt.Sprintf("%s.response.%s", op, code),
				Direction: "response",
				Severity:  sev,
				OldValue:  code,
				Message:   fmt.Sprintf("Response status %s was removed from %s", code, op),
			})
			continue
		}
		if oldResp != nil || newResp != nil {
			diffSchema(op, fmt.Sprintf("response.%s.body", code), "", oldResp, newResp, false, mode, changes)
		}
	}
	for _, code := range sortedKeys(newEP.responses) {
		if _, exists := oldEP.responses[code]; !exists {
			*changes = append(*changes, domain.DiffChange{
				Code:      "RESPONSE_STATUS_ADDED",
				Operation: op,
				Path:      fmt.Sprintf("%s.response.%s", op, code),
				Direction: "response",
				Severity:  domain.SeverityInfo,
				NewValue:  code,
				Message:   fmt.Sprintf("Response status %s was added to %s", code, op),
			})
		}
	}
}

// diffSchema compares two JSON Schema objects with explicit request (contravariant)
// vs response (covariant) variance rules.
func diffSchema(op, loc, fieldPath string, oldS, newS map[string]any, isRequest bool, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	dir := "response"
	if isRequest {
		dir = "request"
	}
	if oldS == nil && newS == nil {
		return
	}
	if oldS == nil && newS != nil {
		return
	}
	if oldS != nil && newS == nil {
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_SCHEMA_REMOVED",
			Operation: op,
			Path:      op + "." + loc,
			FieldPath: fieldPath,
			Direction: dir,
			Severity:  breakingUnlessForward(mode),
			Message:   fmt.Sprintf("%s schema removed at %s", dir, loc),
		})
		return
	}

	// Type compatibility
	oldType, oldNullable := extractTypeAndNullable(oldS)
	newType, newNullable := extractTypeAndNullable(newS)

	if oldType != "" && newType != "" && oldType != newType {
		compatible := false
		if isRequest {
			// Contravariant: accepting a wider input type (integer -> number) is safe for old callers.
			compatible = oldType == "integer" && newType == "number"
		} else {
			// Covariant: returning a narrower output type (number -> integer) is safe for old consumers.
			compatible = oldType == "number" && newType == "integer"
		}
		sev := breakingUnlessForward(mode)
		code := strings.ToUpper(dir) + "_TYPE_CHANGED"
		if compatible {
			sev = domain.SeverityInfo
			if mode == domain.CompatForward || mode == domain.CompatFull {
				sev = domain.SeverityBreaking
			}
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      code,
			Operation: op,
			Path:      op + "." + loc,
			FieldPath: fieldPath,
			Direction: dir,
			Severity:  sev,
			OldValue:  oldType,
			NewValue:  newType,
			Message:   fmt.Sprintf("%s type at %s changed from %s to %s", dir, loc, oldType, newType),
		})
		return
	}

	// Nullability
	if oldNullable != newNullable {
		if isRequest && oldNullable && !newNullable {
			// Old callers might send null; server no longer accepts null -> BREAKING
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_NULLABLE_REMOVED",
				Operation: op,
				Path:      op + "." + loc,
				FieldPath: fieldPath,
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				OldValue:  "nullable",
				NewValue:  "non-nullable",
				Message:   fmt.Sprintf("Request field %s no longer accepts null", loc),
			})
		} else if !isRequest && !oldNullable && newNullable {
			// Server may now return null where callers expect non-null -> BREAKING
			*changes = append(*changes, domain.DiffChange{
				Code:      "RESPONSE_MADE_NULLABLE",
				Operation: op,
				Path:      op + "." + loc,
				FieldPath: fieldPath,
				Direction: "response",
				Severity:  breakingUnlessForward(mode),
				OldValue:  "non-nullable",
				NewValue:  "nullable",
				Message:   fmt.Sprintf("Response field %s became nullable", loc),
			})
		}
	}

	// Enum values
	oldEnum := stringSet(oldS["enum"])
	newEnum := stringSet(newS["enum"])
	if len(oldEnum) > 0 || len(newEnum) > 0 {
		for v := range oldEnum {
			if _, ok := newEnum[v]; !ok && len(newEnum) > 0 {
				if isRequest {
					// Old callers might send removed enum value -> BREAKING
					*changes = append(*changes, domain.DiffChange{
						Code:      "REQUEST_ENUM_VALUE_REMOVED",
						Operation: op,
						Path:      op + "." + loc,
						FieldPath: fieldPath,
						Direction: "request",
						Severity:  breakingUnlessForward(mode),
						OldValue:  v,
						Message:   fmt.Sprintf("Enum value %q removed from request %s", v, loc),
					})
				} else {
					*changes = append(*changes, domain.DiffChange{
						Code:      "RESPONSE_ENUM_VALUE_REMOVED",
						Operation: op,
						Path:      op + "." + loc,
						FieldPath: fieldPath,
						Direction: "response",
						Severity:  domain.SeverityInfo,
						OldValue:  v,
						Message:   fmt.Sprintf("Enum value %q removed from response %s", v, loc),
					})
				}
			}
		}
		for v := range newEnum {
			if _, ok := oldEnum[v]; !ok && len(oldEnum) > 0 {
				if !isRequest {
					// New response enum value can break exhaustive switch statements in consumers!
					*changes = append(*changes, domain.DiffChange{
						Code:      "RESPONSE_ENUM_VALUE_ADDED",
						Operation: op,
						Path:      op + "." + loc,
						FieldPath: fieldPath,
						Direction: "response",
						Severity:  domain.SeverityWarning,
						NewValue:  v,
						Message:   fmt.Sprintf("New enum value %q added to response %s (may affect exhaustive consumers)", v, loc),
					})
				}
			}
		}
	}

	// Numeric/string constraint tightening on requests
	if isRequest {
		diffRequestConstraints(op, loc, fieldPath, oldS, newS, mode, changes)
	}

	// Array items recursion
	if oldItems := asMap(oldS["items"]); oldItems != nil {
		if newItems := asMap(newS["items"]); newItems != nil {
			diffSchema(op, loc+"[]", joinFieldPath(fieldPath, "[]"), oldItems, newItems, isRequest, mode, changes)
		}
	}

	// Object properties recursion
	oldProps := asMap(oldS["properties"])
	newProps := asMap(newS["properties"])
	oldReq := requiredSet(oldS["required"])
	newReq := requiredSet(newS["required"])

	for _, prop := range sortedKeys(oldProps) {
		subLoc := loc + "." + prop
		subField := joinFieldPath(fieldPath, prop)
		newPropVal, exists := newProps[prop]
		if !exists {
			if isRequest {
				*changes = append(*changes, domain.DiffChange{
					Code:      "REQUEST_FIELD_REMOVED",
					Operation: op,
					Path:      op + "." + subLoc,
					FieldPath: subField,
					Direction: "request",
					Severity:  breakingUnlessForward(mode),
					Message:   fmt.Sprintf("Request field %q was removed from %s", subField, op),
				})
			} else {
				*changes = append(*changes, domain.DiffChange{
					Code:      "RESPONSE_FIELD_REMOVED",
					Operation: op,
					Path:      op + "." + subLoc,
					FieldPath: subField,
					Direction: "response",
					Severity:  breakingUnlessForward(mode),
					Message:   fmt.Sprintf("Response field %q was removed from %s", subField, op),
				})
			}
			continue
		}

		// Requiredness transition
		wasReq := oldReq[prop]
		nowReq := newReq[prop]
		if isRequest && !wasReq && nowReq {
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_FIELD_MADE_REQUIRED",
				Operation: op,
				Path:      op + "." + subLoc,
				FieldPath: subField,
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				OldValue:  "optional",
				NewValue:  "required",
				Message:   fmt.Sprintf("Request field %q became required on %s", subField, op),
			})
		} else if !isRequest && wasReq && !nowReq {
			*changes = append(*changes, domain.DiffChange{
				Code:      "RESPONSE_FIELD_MADE_OPTIONAL",
				Operation: op,
				Path:      op + "." + subLoc,
				FieldPath: subField,
				Direction: "response",
				Severity:  breakingUnlessForward(mode),
				OldValue:  "required",
				NewValue:  "optional",
				Message:   fmt.Sprintf("Response field %q is no longer guaranteed (became optional) on %s", subField, op),
			})
		}

		diffSchema(op, subLoc, subField, asMap(oldProps[prop]), asMap(newPropVal), isRequest, mode, changes)
	}

	for _, prop := range sortedKeys(newProps) {
		if _, existed := oldProps[prop]; existed {
			continue
		}
		subLoc := loc + "." + prop
		subField := joinFieldPath(fieldPath, prop)
		if isRequest && newReq[prop] {
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_FIELD_ADDED_REQUIRED",
				Operation: op,
				Path:      op + "." + subLoc,
				FieldPath: subField,
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				Message:   fmt.Sprintf("New required request field %q added to %s", subField, op),
			})
		} else {
			sev := domain.SeverityInfo
			if mode == domain.CompatForward || mode == domain.CompatFull {
				sev = domain.SeverityBreaking
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      strings.ToUpper(dir) + "_FIELD_ADDED",
				Operation: op,
				Path:      op + "." + subLoc,
				FieldPath: subField,
				Direction: dir,
				Severity:  sev,
				Message:   fmt.Sprintf("Optional %s field %q added to %s", dir, subField, op),
			})
		}
	}
}

func diffRequestConstraints(op, loc, fieldPath string, oldS, newS map[string]any, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	// Tightening maximums (new < old) breaks callers sending values in (new, old]
	for _, key := range []string{"maxLength", "maximum", "maxItems"} {
		oldV, okOld := toFloat(oldS[key])
		newV, okNew := toFloat(newS[key])
		if okOld && okNew && newV < oldV {
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_CONSTRAINT_TIGHTENED",
				Operation: op,
				Path:      op + "." + loc + "." + key,
				FieldPath: fieldPath,
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				OldValue:  fmt.Sprintf("%g", oldV),
				NewValue:  fmt.Sprintf("%g", newV),
				Message:   fmt.Sprintf("Request constraint %s on %s tightened from %g to %g", key, loc, oldV, newV),
			})
		}
	}
	// Tightening minimums (new > old) breaks callers sending values in [old, new)
	for _, key := range []string{"minLength", "minimum", "minItems"} {
		oldV, okOld := toFloat(oldS[key])
		newV, okNew := toFloat(newS[key])
		if okOld && okNew && newV > oldV {
			*changes = append(*changes, domain.DiffChange{
				Code:      "REQUEST_CONSTRAINT_TIGHTENED",
				Operation: op,
				Path:      op + "." + loc + "." + key,
				FieldPath: fieldPath,
				Direction: "request",
				Severity:  breakingUnlessForward(mode),
				OldValue:  fmt.Sprintf("%g", oldV),
				NewValue:  fmt.Sprintf("%g", newV),
				Message:   fmt.Sprintf("Request constraint %s on %s tightened from %g to %g", key, loc, oldV, newV),
			})
		}
	}
}

func breakingUnlessForward(mode domain.CompatibilityMode) domain.ChangeSeverity {
	switch mode {
	case domain.CompatNone, domain.CompatForward:
		return domain.SeverityInfo
	default:
		return domain.SeverityBreaking
	}
}

func parseOpenAPI(rawSpec string) (*parsedDoc, error) {
	var root map[string]any
	if err := yaml.Unmarshal([]byte(rawSpec), &root); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI YAML/JSON: %w", err)
	}
	if root == nil {
		return nil, fmt.Errorf("empty OpenAPI specification")
	}
	if _, hasOAI := root["openapi"]; !hasOAI {
		if _, hasSwag := root["swagger"]; !hasSwag {
			return nil, fmt.Errorf("missing 'openapi' or 'swagger' version field")
		}
	}

	doc := &parsedDoc{
		raw:       root,
		endpoints: map[string]*parsedEndpoint{},
	}
	if info := asMap(root["info"]); info != nil {
		doc.title, _ = info["title"].(string)
		doc.version, _ = info["version"].(string)
	}
	if sec, ok := root["security"].([]any); ok && len(sec) > 0 {
		doc.globalAuth = true
	}

	paths := asMap(root["paths"])
	for path, pathItemRaw := range paths {
		pathItem := asMap(pathItemRaw)
		if pathItem == nil {
			continue
		}
		pathParams := extractParams(root, pathItem["parameters"])
		for _, m := range httpMethods {
			opObj := asMap(pathItem[m])
			if opObj == nil {
				continue
			}
			methodUpper := strings.ToUpper(m)
			key := methodUpper + " " + path
			ep := &parsedEndpoint{
				key:          key,
				method:       methodUpper,
				path:         path,
				authRequired: doc.globalAuth,
				params:       map[string]*parsedParam{},
				responses:    map[string]map[string]any{},
			}
			ep.summary, _ = opObj["summary"].(string)
			ep.deprecated, _ = opObj["deprecated"].(bool)
			if secRaw, hasSec := opObj["security"]; hasSec {
				secList, _ := secRaw.([]any)
				ep.authRequired = len(secList) > 0
			}
			for k, p := range pathParams {
				ep.params[k] = p
			}
			for k, p := range extractParams(root, opObj["parameters"]) {
				ep.params[k] = p
			}
			if rb := resolveMap(root, asMap(opObj["requestBody"]), 0); rb != nil {
				ep.reqRequired, _ = rb["required"].(bool)
				ep.reqSchema = extractContentSchema(root, asMap(rb["content"]))
			}
			if resps := asMap(opObj["responses"]); resps != nil {
				for code, respRaw := range resps {
					resp := resolveMap(root, asMap(respRaw), 0)
					if resp == nil {
						continue
					}
					ep.responses[code] = extractContentSchema(root, asMap(resp["content"]))
				}
			}
			doc.endpoints[key] = ep
		}
	}
	return doc, nil
}

func extractParams(root map[string]any, raw any) map[string]*parsedParam {
	out := map[string]*parsedParam{}
	list, _ := raw.([]any)
	for _, item := range list {
		p := resolveMap(root, asMap(item), 0)
		if p == nil {
			continue
		}
		name, _ := p["name"].(string)
		in, _ := p["in"].(string)
		if name == "" || in == "" {
			continue
		}
		req, _ := p["required"].(bool)
		if in == "path" {
			req = true
		}
		out[in+":"+name] = &parsedParam{
			name:     name,
			in:       in,
			required: req,
			schema:   expandRefs(root, asMap(p["schema"]), 0),
		}
	}
	return out
}

func extractContentSchema(root map[string]any, content map[string]any) map[string]any {
	if content == nil {
		return nil
	}
	for _, ct := range []string{"application/json", "application/problem+json", "application/xml", "text/plain"} {
		if media := asMap(content[ct]); media != nil {
			if s := asMap(media["schema"]); s != nil {
				return expandRefs(root, s, 0)
			}
		}
	}
	for _, k := range sortedKeys(content) {
		if media := asMap(content[k]); media != nil {
			if s := asMap(media["schema"]); s != nil {
				return expandRefs(root, s, 0)
			}
		}
	}
	return nil
}

func resolveMap(root, m map[string]any, depth int) map[string]any {
	if m == nil || depth > 12 {
		return m
	}
	if ref, ok := m["$ref"].(string); ok {
		target := lookupRef(root, ref)
		if target != nil {
			return resolveMap(root, target, depth+1)
		}
	}
	return m
}

func expandRefs(root, schema map[string]any, depth int) map[string]any {
	if schema == nil || depth > 12 {
		return schema
	}
	if ref, ok := schema["$ref"].(string); ok {
		if target := lookupRef(root, ref); target != nil {
			return expandRefs(root, target, depth+1)
		}
		return map[string]any{}
	}
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		switch tv := v.(type) {
		case map[string]any:
			out[k] = expandRefs(root, tv, depth+1)
		case []any:
			list := make([]any, len(tv))
			for i, item := range tv {
				if im := asMap(item); im != nil {
					list[i] = expandRefs(root, im, depth+1)
				} else {
					list[i] = item
				}
			}
			out[k] = list
		default:
			out[k] = v
		}
	}
	return out
}

func lookupRef(root map[string]any, ref string) map[string]any {
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	parts := strings.Split(ref[2:], "/")
	cur := any(root)
	for _, p := range parts {
		p = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		m := asMap(cur)
		if m == nil {
			return nil
		}
		cur = m[p]
	}
	return asMap(cur)
}

func extractTypeAndNullable(s map[string]any) (string, bool) {
	nullable, _ := s["nullable"].(bool)
	switch t := s["type"].(type) {
	case string:
		return t, nullable
	case []any:
		// OpenAPI 3.1 type: ["string", "null"]
		var primary string
		for _, item := range t {
			str, _ := item.(string)
			if str == "null" {
				nullable = true
			} else if primary == "" {
				primary = str
			}
		}
		return primary, nullable
	}
	return "", nullable
}

func collectFieldPaths(schema map[string]any, prefix string) []string {
	if schema == nil {
		return nil
	}
	var out []string
	if props := asMap(schema["properties"]); props != nil {
		for _, k := range sortedKeys(props) {
			p := joinFieldPath(prefix, k)
			out = append(out, p)
			out = append(out, collectFieldPaths(asMap(props[k]), p)...)
		}
	}
	if items := asMap(schema["items"]); items != nil {
		out = append(out, collectFieldPaths(items, joinFieldPath(prefix, "[]"))...)
	}
	return out
}

func joinFieldPath(prefix, part string) string {
	if prefix == "" {
		return part
	}
	if part == "[]" {
		return prefix + "[]"
	}
	return prefix + "." + part
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func requiredSet(v any) map[string]bool {
	out := map[string]bool{}
	list, _ := v.([]any)
	for _, item := range list {
		if s, ok := item.(string); ok {
			out[s] = true
		}
	}
	return out
}

func stringSet(v any) map[string]struct{} {
	out := map[string]struct{}{}
	list, _ := v.([]any)
	for _, item := range list {
		out[fmt.Sprintf("%v", item)] = struct{}{}
	}
	return out
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

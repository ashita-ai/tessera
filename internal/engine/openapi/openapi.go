package openapi

import (
	"fmt"
	"maps"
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

var httpMethods = []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}

type parsedDoc struct {
	title     string
	version   string
	endpoints map[string]*parsedEndpoint // key: "GET /users/{id}"
}

type parsedEndpoint struct {
	key         string
	method      string
	path        string
	summary     string
	deprecated  bool
	security    securityPolicy
	params      map[string]*parsedParam // key: "in:name"
	reqRequired bool
	request     contentSchemas
	responses   map[string]contentSchemas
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
		reqFields := map[string]struct{}{}
		ep.request.collectFields(reqFields)
		for _, pKey := range sortedKeys(ep.params) {
			p := ep.params[pKey]
			reqFields[p.in+"."+p.name] = struct{}{}
		}
		respFieldsSet := map[string]struct{}{}
		statusCodes := sortedKeys(ep.responses)
		for _, code := range statusCodes {
			if strings.HasPrefix(code, "2") || code == "default" {
				ep.responses[code].collectFields(respFieldsSet)
			}
		}
		respFields := sortedKeys(respFieldsSet)
		ops = append(ops, domain.Operation{
			Key:            ep.key,
			Method:         ep.method,
			Path:           ep.path,
			Summary:        ep.summary,
			Deprecated:     ep.deprecated,
			RequestFields:  sortedKeys(reqFields),
			ResponseFields: respFields,
			StatusCodes:    statusCodes,
			AuthRequired:   len(ep.security) > 0,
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
				Severity:  engine.DirectionalSeverity(mode, true),
				Message:   fmt.Sprintf("Endpoint %s was removed", key),
			})
			continue
		}
		diffEndpoint(oldEP, newEP, mode, &changes)
	}

	// Added endpoints
	for _, key := range sortedKeys(newDoc.endpoints) {
		if _, exists := oldDoc.endpoints[key]; !exists {
			changes = append(changes, domain.DiffChange{
				Code:      "ENDPOINT_ADDED",
				Operation: key,
				Path:      key,
				Direction: "operation",
				Severity:  engine.DirectionalSeverity(mode, false),
				Message:   fmt.Sprintf("Endpoint %s was added", key),
			})
		}
	}

	return engine.FinalizeDiff(domain.ProtocolOpenAPI, mode, changes), nil
}

func diffEndpoint(oldEP, newEP *parsedEndpoint, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	op := oldEP.key

	diffSecurity(op, oldEP.security, newEP.security, mode, changes)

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
					Severity:  engine.DirectionalSeverity(mode, true),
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
		field := newP.in + "." + newP.name
		diffRequiredness(domain.DiffChange{
			Code: "REQUEST_PARAM", Operation: op, Path: op + ".request." + field, FieldPath: field, Direction: "request",
		}, oldP.required, newP.required, mode, changes)
		diffSchema(op, "request."+field, field, oldP.schema, newP.schema, true, mode, changes)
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
	diffRequiredness(domain.DiffChange{
		Code: "REQUEST_BODY", Operation: op, Path: op + ".request.body", Direction: "request",
	}, oldEP.reqRequired, newEP.reqRequired, mode, changes)
	diffContent(op, "request.body", "request", oldEP.request, newEP.request, mode, changes)

	// Responses (covariant)
	for _, code := range sortedKeys(oldEP.responses) {
		oldResp := oldEP.responses[code]
		newResp, exists := newEP.responses[code]
		if !exists {
			sev := domain.SeverityWarning
			if strings.HasPrefix(code, "2") || code == "default" {
				sev = engine.DirectionalSeverity(mode, true)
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
		diffContent(op, fmt.Sprintf("response.%s.body", code), "response", oldResp, newResp, mode, changes)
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

// Requiring more input or guaranteeing less output breaks existing clients.
// The opposite transitions matter when new clients reach older servers.
func diffRequiredness(change domain.DiffChange, oldRequired, newRequired bool, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	if oldRequired == newRequired {
		return
	}
	change.OldValue, change.NewValue = "optional", "required"
	if !newRequired {
		change.OldValue, change.NewValue = "required", "optional"
	}
	change.Code += "_MADE_" + strings.ToUpper(change.NewValue)
	change.Severity = engine.DirectionalSeverity(mode, (change.Direction == "request") == newRequired)
	location := strings.TrimPrefix(change.Path, change.Operation+".")
	change.Message = fmt.Sprintf("%s became %s on %s", location, change.NewValue, change.Operation)
	*changes = append(*changes, change)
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
			Severity:  engine.DirectionalSeverity(mode, true),
			Message:   fmt.Sprintf("%s schema removed at %s", dir, loc),
		})
		return
	}

	// Type compatibility
	oldType, oldNullable := extractTypeAndNullable(oldS)
	newType, newNullable := extractTypeAndNullable(newS)

	if oldType != "" && newType != "" && oldType != newType {
		// Integer is a subset of number. Unrelated types break both rollout
		// orders. Check constraints and nullability even after a safe widening.
		severity := domain.SeverityBreaking
		if (oldType == "integer" && newType == "number") || (oldType == "number" && newType == "integer") {
			severity = engine.DirectionalSeverity(mode, isRequest == (newType == "integer"))
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_TYPE_CHANGED",
			Operation: op,
			Path:      op + "." + loc,
			FieldPath: fieldPath,
			Direction: dir,
			Severity:  severity,
			OldValue:  oldType,
			NewValue:  newType,
			Message:   fmt.Sprintf("%s type at %s changed from %s to %s", dir, loc, oldType, newType),
		})
		if severity == domain.SeverityBreaking {
			return
		}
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
				Severity:  engine.DirectionalSeverity(mode, true),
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
				Severity:  engine.DirectionalSeverity(mode, true),
				OldValue:  "non-nullable",
				NewValue:  "nullable",
				Message:   fmt.Sprintf("Response field %s became nullable", loc),
			})
		}
	}

	// Enum values
	oldEnum := stringSet(oldS["enum"])
	newEnum := stringSet(newS["enum"])
	if (len(oldEnum) == 0) != (len(newEnum) == 0) {
		added := len(newEnum) > 0
		action := "removed"
		if added {
			action = "added"
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir + "_enum_" + action),
			Operation: op, Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
			Severity: engine.DirectionalSeverity(mode, isRequest == added),
			OldValue: strings.Join(sortedKeys(oldEnum), ", "),
			NewValue: strings.Join(sortedKeys(newEnum), ", "),
			Message:  fmt.Sprintf("Enum restriction %s at %s", action, loc),
		})
	} else if len(oldEnum) > 0 {
		for _, v := range sortedKeys(oldEnum) {
			if _, ok := newEnum[v]; !ok && len(newEnum) > 0 {
				if isRequest {
					// Old callers might send removed enum value -> BREAKING
					*changes = append(*changes, domain.DiffChange{
						Code:      "REQUEST_ENUM_VALUE_REMOVED",
						Operation: op,
						Path:      op + "." + loc,
						FieldPath: fieldPath,
						Direction: "request",
						Severity:  engine.DirectionalSeverity(mode, true),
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
		for _, v := range sortedKeys(newEnum) {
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

	diffConstraints(op, loc, fieldPath, dir, oldS, newS, mode, changes)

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
					Severity:  engine.DirectionalSeverity(mode, true),
					Message:   fmt.Sprintf("Request field %q was removed from %s", subField, op),
				})
			} else {
				*changes = append(*changes, domain.DiffChange{
					Code:      "RESPONSE_FIELD_REMOVED",
					Operation: op,
					Path:      op + "." + subLoc,
					FieldPath: subField,
					Direction: "response",
					Severity:  engine.DirectionalSeverity(mode, true),
					Message:   fmt.Sprintf("Response field %q was removed from %s", subField, op),
				})
			}
			continue
		}

		diffRequiredness(domain.DiffChange{
			Code: strings.ToUpper(dir) + "_FIELD", Operation: op, Path: op + "." + subLoc, FieldPath: subField, Direction: dir,
		}, oldReq[prop], newReq[prop], mode, changes)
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
				Severity:  engine.DirectionalSeverity(mode, true),
				Message:   fmt.Sprintf("New required request field %q added to %s", subField, op),
			})
		} else {
			*changes = append(*changes, domain.DiffChange{
				Code:      strings.ToUpper(dir) + "_FIELD_ADDED",
				Operation: op,
				Path:      op + "." + subLoc,
				FieldPath: subField,
				Direction: dir,
				Severity:  engine.DirectionalSeverity(mode, false),
				Message:   fmt.Sprintf("New %s field %q added to %s", dir, subField, op),
			})
		}
	}
}

// A new bound narrows accepted requests. Relaxing or removing a bound widens
// possible responses. Length and count minima default to zero.
func diffConstraints(op, loc, fieldPath, dir string, oldS, newS map[string]any, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	for _, key := range []string{"maxLength", "maximum", "maxItems", "maxProperties", "minLength", "minimum", "minItems", "minProperties"} {
		oldV, had := toFloat(oldS[key])
		newV, has := toFloat(newS[key])
		isMin := strings.HasPrefix(key, "min")
		if isMin && key != "minimum" {
			had, has = true, true
		}
		if had == has && oldV == newV {
			continue
		}
		tightened := has && (!had || (isMin && newV > oldV) || (!isMin && newV < oldV))
		action := "relaxed"
		if tightened {
			action = "tightened"
		}
		from, to := "unbounded", "unbounded"
		if had {
			from = fmt.Sprintf("%g", oldV)
		}
		if has {
			to = fmt.Sprintf("%g", newV)
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir + "_constraint_" + action),
			Operation: op,
			Path:      op + "." + loc + "." + key, FieldPath: fieldPath,
			Direction: dir, Severity: engine.DirectionalSeverity(mode, (dir == "request") == tightened),
			OldValue: from, NewValue: to,
			Message: fmt.Sprintf("Constraint %s on %s %s from %s to %s", key, loc, action, from, to),
		})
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
		endpoints: map[string]*parsedEndpoint{},
	}
	if info := asMap(root["info"]); info != nil {
		doc.title, _ = info["title"].(string)
		doc.version, _ = info["version"].(string)
	}
	globalAuth, err := parseSecurity(root["security"])
	if err != nil {
		return nil, err
	}

	r := &resolver{root: root, active: map[string]bool{}}
	paths := asMap(root["paths"])
	if _, exists := root["paths"]; exists && paths == nil {
		return nil, fmt.Errorf("OpenAPI paths must be an object")
	}
	for _, path := range sortedKeys(paths) {
		pathItem := r.resolve(asMap(paths[path]))
		if r.err != nil {
			return nil, fmt.Errorf("path %s: %w", path, r.err)
		}
		if pathItem == nil {
			continue
		}
		pathParams := r.extractParams(pathItem["parameters"])
		for _, m := range httpMethods {
			opObj := asMap(pathItem[m])
			if opObj == nil {
				continue
			}
			methodUpper := strings.ToUpper(m)
			key := methodUpper + " " + path
			ep := &parsedEndpoint{
				key:       key,
				method:    methodUpper,
				path:      path,
				security:  globalAuth,
				params:    map[string]*parsedParam{},
				responses: map[string]contentSchemas{},
			}
			ep.summary, _ = opObj["summary"].(string)
			ep.deprecated, _ = opObj["deprecated"].(bool)
			if secRaw, hasSec := opObj["security"]; hasSec {
				ep.security, err = parseSecurity(secRaw)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", key, err)
				}
			}
			for k, p := range pathParams {
				ep.params[k] = p
			}
			for k, p := range r.extractParams(opObj["parameters"]) {
				ep.params[k] = p
			}
			if rb := r.resolve(asMap(opObj["requestBody"])); rb != nil {
				ep.reqRequired, _ = rb["required"].(bool)
				ep.request = r.content(rb["content"], true)
			}
			if resps := responseMap(opObj["responses"]); resps != nil {
				for _, code := range sortedKeys(resps) {
					resp := r.resolve(asMap(resps[code]))
					if resp == nil {
						continue
					}
					ep.responses[code] = r.content(resp["content"], false)
				}
			}
			doc.endpoints[key] = ep
		}
		if r.err != nil {
			return nil, fmt.Errorf("path %s: %w", path, r.err)
		}
	}
	return doc, nil
}

// YAML decodes an unquoted HTTP status as an integer, causing all response
// keys (including quoted ones) to land in a map[any]any.
func responseMap(raw any) map[string]any {
	if mixed, ok := raw.(map[any]any); ok {
		out := make(map[string]any, len(mixed))
		for k, v := range mixed {
			out[fmt.Sprint(k)] = v
		}
		return out
	}
	return asMap(raw)
}

func (r *resolver) extractParams(raw any) map[string]*parsedParam {
	out := map[string]*parsedParam{}
	list, _ := raw.([]any)
	for _, item := range list {
		p := r.resolve(asMap(item))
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
		key := name
		if in == "header" {
			key = strings.ToLower(name)
		}
		out[in+":"+key] = &parsedParam{
			name:     name,
			in:       in,
			required: req,
			schema:   r.expand(asMap(p["schema"]), 0, true),
		}
	}
	return out
}

// resolver is scoped to one document. Track only references on the current
// path so a shared schema still expands independently under sibling fields.
type resolver struct {
	root     map[string]any
	active   map[string]bool
	expanded int
	err      error
}

// Resolve chains of reference objects. A cycle of bare aliases has no
// concrete definition, unlike a tree node with a recursive child property.
func (r *resolver) resolve(m map[string]any) map[string]any {
	for depth := 0; m != nil && r.err == nil; depth++ {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		if depth >= 64 {
			r.err = fmt.Errorf("cyclic or excessively deep reference chain at %q", ref)
			break
		}
		m = lookupRef(r.root, ref)
		if m == nil {
			r.err = fmt.Errorf("cannot resolve %q. Bundle references into a single OpenAPI document", ref)
		}
	}
	return nil
}

// Expand only locations used by the schema differ. Arbitrary examples and
// extension data may contain literal "$ref" keys. Bound total work as a
// shallow acyclic reference graph can still produce many field paths.
func (r *resolver) expand(schema map[string]any, depth int, isRequest bool) map[string]any {
	if schema == nil || r.err != nil {
		return nil
	}
	r.expanded++
	if depth >= 128 || r.expanded > 100_000 {
		r.err = fmt.Errorf("expanded schema exceeds 128 levels or 100000 nodes")
		return nil
	}
	if ref, ok := schema["$ref"].(string); ok {
		if r.active[ref] {
			return map[string]any{"$ref": ref}
		}
		r.active[ref] = true
		defer delete(r.active, ref)
		schema = r.resolve(schema)
		if schema == nil {
			return nil
		}
	}
	out := maps.Clone(schema)
	if props := asMap(schema["properties"]); props != nil {
		fields := make(map[string]any, len(props))
		for _, name := range sortedKeys(props) {
			field := r.expand(asMap(props[name]), depth+1, isRequest)
			// A shared model may contain fields exclusive to one direction.
			// The required list only applies where the property is visible.
			if (isRequest && field["readOnly"] == true) || (!isRequest && field["writeOnly"] == true) {
				continue
			}
			fields[name] = field
			if r.err != nil {
				return nil
			}
		}
		out["properties"] = fields
	}
	if items := asMap(schema["items"]); items != nil {
		out["items"] = r.expand(items, depth+1, isRequest)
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

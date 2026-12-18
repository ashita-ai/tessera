package openapi

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Engine implements native Swagger 2.0 and OpenAPI 3.0 / 3.1 parsing and directional compatibility diffing:
//   - Requests (parameters & bodies) are diffed contravariantly.
//   - Responses (status codes & bodies) are diffed covariantly.
type Engine struct{}

// New returns an OpenAPI ContractEngine.
func New() *Engine { return &Engine{} }

func (e *Engine) Protocol() domain.Protocol { return domain.ProtocolOpenAPI }

var httpMethods = []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}
var methods32 = append(httpMethods, "query")

type parsedDoc struct {
	title     string
	version   string
	endpoints map[string]*parsedEndpoint // key: "GET /users/{id}"
}

type parsedEndpoint struct {
	key                 string
	method              string
	path                string
	summary             string
	deprecated          bool
	security            securityPolicy
	params              map[string]*parsedParam // key: "in:name"
	reqRequired         bool
	request             contentSchemas
	responses           map[string]contentSchemas
	incompleteResponses bool
}

type parsedParam struct {
	name       string
	in         string
	required   bool
	hasContent bool
	schema     *schema
}

func (e *Engine) Parse(rawSpec string) (*engine.ParsedSpec, error) {
	return parseSpec(rawSpec, nil)
}

// ParseWithResponseCodes captures the usable status selectors during the
// same parse as discovery. Never turn an omitted or malformed response
// map into negative evidence about a particular HTTP status.
func ParseWithResponseCodes(raw string) (*engine.ParsedSpec, map[string][]string, error) {
	statuses := map[string][]string{}
	spec, err := parseSpec(raw, statuses)
	if err != nil {
		return nil, nil, err
	}
	return spec, statuses, nil
}

func parseSpec(rawSpec string, statuses map[string][]string) (*engine.ParsedSpec, error) {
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
			field := p.in + "." + p.name
			reqFields[field] = struct{}{}
			if p.hasContent {
				p.schema.collectFields(field, reqFields)
			}
		}
		respFieldsSet := map[string]struct{}{}
		statusCodes := sortedKeys(ep.responses)
		for _, code := range statusCodes {
			if statuses != nil && !ep.incompleteResponses && literalStatus.MatchString(code) {
				statuses[k] = append(statuses[k], code)
			}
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
			newResp, exists = fallbackResponse(newEP.responses, code)
			if !exists {
				continue
			}
		}
		diffContent(op, fmt.Sprintf("response.%s.body", code), "response", oldResp, newResp, mode, changes)
	}
	for _, code := range sortedKeys(newEP.responses) {
		if _, exists := oldEP.responses[code]; !exists {
			if previous, covered := fallbackResponse(oldEP.responses, code); covered {
				diffContent(op, "response."+code+".body", "response", previous, newEP.responses[code], mode, changes)
			}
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
func diffSchema(op, loc, fieldPath string, oldS, newS *schema, isRequest bool, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	dir := "response"
	if isRequest {
		dir = "request"
	}
	if newS == nil {
		if oldS == nil || (oldS.types == anyType && !oldS.hasConstraints()) {
			return
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_SCHEMA_REMOVED",
			Operation: op,
			Path:      op + "." + loc,
			FieldPath: fieldPath,
			Direction: dir,
			Severity:  engine.DirectionalSeverity(mode, !isRequest),
			Message:   fmt.Sprintf("%s schema removed at %s", dir, loc),
		})
		return
	}
	// Existing representations without a schema accept any payload. Compare
	// new validation rules just as we would against an explicit empty schema.
	oldS = unconstrainedIfNil(oldS)

	if len(oldS.choices) > 0 || len(newS.choices) > 0 {
		if diffTagged(op, loc, fieldPath, oldS, newS, isRequest, mode, changes) {
			return
		}
		diffChoices(op, loc, fieldPath, dir, oldS, newS, mode, changes)
	}

	// Compare the non-null type sets independently of nullability.
	oldType, newType := oldS.types&^nullType, newS.types&^nullType
	if oldType != newType {
		severity := domain.SeverityBreaking
		if oldType&newType == oldType || oldType&newType == newType {
			narrowed := oldType&newType == newType
			severity = engine.DirectionalSeverity(mode, isRequest == narrowed)
		}
		*changes = append(*changes, domain.DiffChange{
			Code:      strings.ToUpper(dir) + "_TYPE_CHANGED",
			Operation: op, Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
			Severity: severity, OldValue: oldS.types.String(), NewValue: newS.types.String(),
			Message: fmt.Sprintf("%s type at %s changed from %s to %s", dir, loc, oldS.types, newS.types),
		})
		// When the sets still overlap, common object fields or array
		// elements can carry additional, independently actionable breaks.
		if severity == domain.SeverityBreaking && oldType&newType == 0 {
			return
		}
	}
	oldNullable, newNullable := oldS.types&nullType != 0, newS.types&nullType != 0
	if oldNullable != newNullable && oldS.types != anyType && newS.types != anyType {
		code, from, to := strings.ToUpper(dir)+"_NULLABLE_REMOVED", "nullable", "non-nullable"
		if newNullable {
			code, from, to = strings.ToUpper(dir)+"_MADE_NULLABLE", "non-nullable", "nullable"
		}
		*changes = append(*changes, domain.DiffChange{
			Code: code, Operation: op, Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
			Severity: engine.DirectionalSeverity(mode, isRequest != newNullable),
			OldValue: from, NewValue: to,
			Message: fmt.Sprintf("%s value at %s became %s", dir, loc, to),
		})
	}

	// Enum values
	oldEnum := oldS.enum
	newEnum := newS.enum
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
			OldValue: enumList(oldEnum),
			NewValue: enumList(newEnum),
			Message:  fmt.Sprintf("Enum restriction %s at %s", action, loc),
		})
	} else if len(oldEnum) > 0 {
		for _, k := range sortedKeys(oldEnum) {
			if _, ok := newEnum[k]; ok {
				continue
			}
			v := oldEnum[k]
			*changes = append(*changes, domain.DiffChange{
				Code:      strings.ToUpper(dir) + "_ENUM_VALUE_REMOVED",
				Operation: op, Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
				Severity: engine.DirectionalSeverity(mode, isRequest),
				OldValue: v, Message: fmt.Sprintf("Enum value %q removed from %s %s", v, dir, loc),
			})
		}
		for _, k := range sortedKeys(newEnum) {
			if _, ok := oldEnum[k]; ok {
				continue
			}
			v := newEnum[k]
			severity := engine.DirectionalSeverity(mode, false)
			message := fmt.Sprintf("Enum value %q added to request %s", v, loc)
			if !isRequest {
				// Preserve the response expansion policy for exhaustive clients.
				severity = domain.SeverityWarning
				message = fmt.Sprintf("New enum value %q added to response %s (may affect exhaustive consumers)", v, loc)
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      strings.ToUpper(dir) + "_ENUM_VALUE_ADDED",
				Operation: op, Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
				Severity: severity, NewValue: v, Message: message,
			})
		}
	}

	diffConstraints(op, loc, fieldPath, dir, oldS, newS, mode, changes)
	diffMultipleOf(op, loc, fieldPath, dir, oldS, newS, mode, changes)
	diffPatterns(op, loc, fieldPath, dir, oldS, newS, mode, changes)
	diffUniqueItems(op, loc, fieldPath, dir, oldS, newS, mode, changes)

	if oldS.types&newS.types&objectType != 0 {
		if oldS.closed != newS.closed {
			code, action := "_ADDITIONAL_PROPERTIES_ALLOWED", "allows"
			if newS.closed {
				code, action = "_ADDITIONAL_PROPERTIES_FORBIDDEN", "forbids"
			}
			*changes = append(*changes, domain.DiffChange{
				Code: strings.ToUpper(dir) + code, Operation: op, Path: op + "." + loc + ".additionalProperties",
				FieldPath: joinFieldPath(fieldPath, "*"), Direction: dir,
				Severity: engine.DirectionalSeverity(mode, isRequest == newS.closed),
				Message:  fmt.Sprintf("%s now %s additional properties at %s", op, action, loc),
			})
		} else if !oldS.closed && (oldS.additional != nil || newS.additional != nil) {
			start := len(*changes)
			wildcard := joinFieldPath(fieldPath, "*")
			diffSchema(op, loc+".*", wildcard, unconstrainedIfNil(oldS.additional), unconstrainedIfNil(newS.additional), isRequest, mode, changes)
			if !isRequest {
				excludeNamedFields((*changes)[start:], wildcard, oldS, newS)
			}
		}
	}

	// Array items recursion
	if oldS.items != nil || newS.items != nil {
		diffSchema(op, loc+"[]", joinFieldPath(fieldPath, "[]"), unconstrainedIfNil(oldS.items), unconstrainedIfNil(newS.items), isRequest, mode, changes)
	}

	// Object properties recursion
	oldProps := oldS.fields()
	newProps := newS.fields()
	oldReq := oldS.required
	newReq := newS.required

	for _, prop := range sortedKeys(oldProps) {
		subLoc := loc + "." + prop
		subField := joinFieldPath(fieldPath, prop)
		oldField, newField := oldS.properties[prop], newS.properties[prop]
		// A key mentioned only by required can become optional while the
		// dictionary still accepts it under the same value schema.
		dictionaryKey := oldField == nil && newField == nil
		if _, exists := newProps[prop]; !exists && (!dictionaryKey || newS.closed) {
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
		if dictionaryKey {
			continue // Both value schemas were compared once at the wildcard path.
		}
		// Required names are present in fields() even without a declaration.
		// Resolve the effective dictionary value only for a named override.
		if oldField == nil {
			oldField = unconstrainedIfNil(oldS.additional)
		}
		if newField == nil {
			newField = unconstrainedIfNil(newS.additional)
		}
		diffSchema(op, subLoc, subField, oldField, newField, isRequest, mode, changes)
	}

	for _, prop := range sortedKeys(newProps) {
		if _, existed := oldProps[prop]; existed {
			continue
		}
		subLoc := loc + "." + prop
		subField := joinFieldPath(fieldPath, prop)
		// A newly named key can override the value type that applied
		// to it when it was part of a dictionary.
		if oldS.additional != nil && newS.properties[prop] != nil {
			diffSchema(op, subLoc, subField, oldS.additional, newProps[prop], isRequest, mode, changes)
		}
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
		} else if !isRequest && oldS.closed {
			// Impact filtering checks every reader of the enclosing object.
			// Dots in a literal key must not invent a narrower parent path.
			scope := subField
			if strings.Contains(prop, ".") {
				scope = joinFieldPath(fieldPath, "*")
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      "RESPONSE_CLOSED_FIELD_ADDED",
				Operation: op, Path: op + "." + subLoc, FieldPath: scope, Direction: dir,
				Severity: engine.DirectionalSeverity(mode, true),
				Message:  fmt.Sprintf("Response field %q was added to an object that forbade extra fields on %s", subField, op),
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

// A wildcard represents only additionalProperties. Shared named properties
// are compared separately, even if their own schemas also changed.
func excludeNamedFields(changes []domain.DiffChange, wildcard string, oldS, newS *schema) {
	if len(changes) == 0 || len(oldS.properties) == 0 || len(newS.properties) == 0 {
		return
	}
	var keys []string
	// Avoid quadratic growth when a large set of explicit keys accompanies
	// many nested changes. Retain broader review coverage in that case.
	budget := (64 << 10) / len(changes)
	for key := range oldS.properties {
		if newS.properties[key] == nil || key == "*" || strings.ContainsAny(key, ".[]") {
			continue
		}
		budget -= len(key) + 3
		if budget < 0 {
			return
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return
	}
	sort.Strings(keys)
	path := strings.TrimPrefix(strings.ReplaceAll(wildcard, "[]", ""), ".")
	depth := strings.Count(path, ".")
	for i := range changes {
		ch := &changes[i]
		if ch.Severity != domain.SeverityBreaking {
			continue
		}
		if ch.ExcludedKeys == nil {
			ch.ExcludedKeys = make(map[int][]string)
		}
		ch.ExcludedKeys[depth] = keys
	}
}

// A new bound narrows accepted requests. Relaxing or removing a bound widens
// possible responses. Length and count minima default to zero.
func diffConstraints(op, loc, fieldPath, dir string, oldS, newS *schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	for _, key := range boundKeys {
		if oldS.types&newS.types&boundType(key) == 0 {
			continue
		}
		oldV, had := oldS.bounds[key]
		newV, has := newS.bounds[key]
		isMin := strings.HasPrefix(key, "min")
		if isMin && key != "minimum" {
			if !had {
				oldV.Value = "0"
			}
			if !has {
				newV.Value = "0"
			}
			had, has = true, true
		}
		if boundType(key) == numberType && oldS.types&newS.types&numberType == integerType {
			oldV, newV = oldV.integer(isMin), newV.integer(isMin)
		}
		if had == has && oldV == newV {
			continue
		}
		tightened := has && (!had || newV.tighterThan(oldV, isMin))
		action := "relaxed"
		if tightened {
			action = "tightened"
		}
		from, to := "unbounded", "unbounded"
		if had {
			from = oldV.String()
		}
		if has {
			to = newV.String()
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
	if err := UnmarshalDocument(rawSpec, &root); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI YAML/JSON: %w", err)
	}
	return parseOpenAPIRoot(root)
}

var supportedOpenAPI = regexp.MustCompile(`^3\.[012]\.(0|[1-9][0-9]*)$`)

func parseOpenAPIRoot(root map[string]any) (*parsedDoc, error) {
	if root == nil {
		return nil, fmt.Errorf("empty OpenAPI specification")
	}
	_, hasOAI := root["openapi"]
	swagger, hasSwag := root["swagger"]
	if !hasOAI && !hasSwag {
		return nil, fmt.Errorf("missing 'openapi' or 'swagger' version field")
	}
	if hasSwag && (hasOAI || swagger != "2.0" && swagger != float64(2)) {
		return nil, fmt.Errorf("expected Swagger 2.0 or a single OpenAPI version")
	}

	doc := &parsedDoc{
		endpoints: map[string]*parsedEndpoint{},
	}
	if info := asMap(root["info"]); info != nil {
		doc.title, _ = info["title"].(string)
		doc.version, _ = info["version"].(string)
	}
	version, _ := root["openapi"].(string)
	if hasOAI && !supportedOpenAPI.MatchString(version) {
		return nil, fmt.Errorf("expected an OpenAPI 3.0.x, 3.1.x or 3.2.x version string")
	}
	r := &resolver{root: root, swagger: hasSwag, active: map[string]int{}, jsonSchema2020: hasOAI && !strings.HasPrefix(version, "3.0."), openAPI32: strings.HasPrefix(version, "3.2.")}
	globalAuth, err := r.parseSecurity(root["security"])
	if err != nil {
		return nil, err
	}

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
		methods := httpMethods
		if r.openAPI32 {
			if _, ok := pathItem["additionalOperations"]; ok {
				return nil, fmt.Errorf("path %s: unsupported OpenAPI additionalOperations", path)
			}
			methods = methods32
		}
		for _, m := range methods {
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
				ep.security, err = r.parseSecurity(secRaw)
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
			if r.err != nil {
				return nil, fmt.Errorf("%s: %w", key, r.err)
			}
			if r.swagger {
				if err := r.swaggerRequest(ep, opObj); err != nil {
					return nil, fmt.Errorf("%s: %w", key, err)
				}
			} else if rb := r.resolve(asMap(opObj["requestBody"])); rb != nil {
				ep.reqRequired, _ = rb["required"].(bool)
				ep.request = r.content(rb["content"], true)
			}
			if resps := responseMap(opObj["responses"]); resps != nil {
				for _, code := range sortedKeys(resps) {
					resp := r.resolve(asMap(resps[code]))
					if !strings.HasPrefix(code, "x-") && (resp == nil || !literalStatus.MatchString(code) || r.swagger && strings.HasSuffix(code, "XX")) {
						ep.incompleteResponses = true
					}
					if resp == nil {
						continue
					}
					if r.swagger {
						ep.responses[code] = nil
						if raw, exists := resp["schema"]; exists {
							if asMap(raw) == nil {
								return nil, fmt.Errorf("%s: invalid Swagger response schema for %s", key, code)
							}
							ep.responses[code] = r.swaggerContent(opObj, "produces", r.expand(asMap(raw), 0, 0, false))
						}
					} else {
						ep.responses[code] = r.content(resp["content"], false)
					}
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
		if r.openAPI32 && in == "querystring" {
			r.err = fmt.Errorf("unsupported OpenAPI querystring parameter")
			return nil
		}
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
		if _, dup := out[in+":"+key]; dup && r.swagger {
			r.err = fmt.Errorf("duplicate Swagger parameter %q in %s", name, in)
			return nil
		}
		param := &parsedParam{name: name, in: in, required: req}
		_, hasContent := p["content"]
		switch {
		case !r.swagger && hasContent:
			param.hasContent = true
			param.schema = r.parameterContent(p)
			if r.err != nil {
				r.err = fmt.Errorf("%s parameter %s: %w", in, name, r.err)
				return nil
			}
		case r.swagger && in != "body":
			param.schema = r.expand(p, 0, 0, true)
		default:
			rawSchema := r.payloadSchema(p, in+" parameter "+name)
			param.schema = r.expand(rawSchema, 0, 0, true)
		}
		out[in+":"+key] = param
	}
	return out
}

// resolver is scoped to one document. Track only references on the current
// path so a shared schema still expands independently under sibling fields.
type resolver struct {
	swagger        bool
	root           map[string]any
	active         map[string]int
	schemes        map[string]securityScheme
	jsonSchema2020 bool
	openAPI32      bool
	work           int
	expanded       int
	err            error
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
		m = asMap(lookupRef(r.root, ref))
		if m == nil {
			r.err = &missingReference{ref: ref}
		}
	}
	return nil
}

func lookupRef(root map[string]any, ref string) any {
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
	return cur
}

func unconstrainedIfNil(value *schema) *schema {
	if value == nil {
		return &schema{types: anyType}
	}
	return value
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

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

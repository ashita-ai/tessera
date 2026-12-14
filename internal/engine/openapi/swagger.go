package openapi

import "fmt"

// In Swagger 2.0 the body parameter name is documentation only. Its schema
// applies directly to the payload. Form fields remain named input parameters.
func (r *resolver) swaggerRequest(ep *parsedEndpoint, op map[string]any) error {
	var body *parsedParam
	hasForm := false
	for _, key := range sortedKeys(ep.params) {
		param := ep.params[key]
		switch param.in {
		case "body":
			if body != nil {
				return fmt.Errorf("multiple Swagger body parameters")
			}
			if param.schema == nil {
				return fmt.Errorf("Swagger body parameter requires a schema")
			}
			body = param
			delete(ep.params, key)
		case "formData":
			hasForm = true
		}
	}
	if body != nil && hasForm {
		return fmt.Errorf("Swagger body and formData cannot be combined")
	}
	if body != nil {
		ep.reqRequired = body.required
		ep.request = r.swaggerContent(op, "consumes", body.schema)
	} else if hasForm {
		ep.request = r.swaggerContent(op, "consumes", nil)
	}
	return r.err
}

// Swagger shares a single schema across all representations. An operation
// can override the global list, including clearing it with an empty array.
func (r *resolver) swaggerContent(op map[string]any, key string, schema *schema) contentSchemas {
	if r.err != nil {
		return nil
	}
	raw, ok := op[key]
	if !ok {
		raw = r.root[key]
	}
	types, ok := raw.([]any)
	if raw != nil && !ok {
		r.err = fmt.Errorf("Swagger %s must be an array", key)
		return nil
	}
	if len(types) == 0 {
		return contentSchemas{"*/*": schema}
	}
	result := make(contentSchemas, len(types))
	for _, item := range types {
		value, _ := item.(string)
		name, err := mediaName(value)
		if err != nil {
			r.err = fmt.Errorf("Swagger %s: %w", key, err)
			return nil
		}
		if _, exists := result[name]; exists {
			r.err = fmt.Errorf("duplicate media type %q in Swagger %s", name, key)
			return nil
		}
		result[name] = schema
	}
	return result
}

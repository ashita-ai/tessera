package openapi

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
)

// schema contains the facts the engine can compare. Keep alternative groups
// separately: the independently possible values of two fields do not prove
// that a particular combination is valid, or that it matches exactly one arm.
type schema struct {
	types        typeSet
	properties   map[string]*schema
	required     map[string]bool
	items        *schema
	additional   *schema // additionalProperties schema for undeclared keys
	bounds       map[string]bound
	multipleOf   *big.Rat
	patterns     map[string]bool
	uniqueItems  bool
	enum         map[string]string // JSON identity -> display value
	hidden       bool              // readOnly on input or writeOnly on output
	closed       bool              // additionalProperties: false
	choices      []*choice
	directChoice bool
	digest       string
}

// Use distinct bits for integers and non-integral numbers. This makes number
// a superset of integer, including inside a union or an intersection.
type typeSet uint8

const (
	objectType typeSet = 1 << iota
	arrayType
	stringType
	booleanType
	integerType
	fractionalType
	nullType
	numberType = integerType | fractionalType
	anyType    = objectType | arrayType | stringType | booleanType | numberType | nullType
)

var jsonTypes = map[string]typeSet{
	"array": arrayType, "object": objectType, "string": stringType,
	"integer": integerType, "number": numberType, "boolean": booleanType, "null": nullType,
}

func parseTypes(raw map[string]any) typeSet {
	var types typeSet
	switch t := raw["type"].(type) {
	case string:
		types = jsonTypes[t]
	case []any:
		for _, v := range t {
			name, _ := v.(string)
			types |= jsonTypes[name]
		}
	}
	if types == 0 {
		return anyType
	}
	if raw["nullable"] == true {
		types |= nullType
	}
	return types
}

func (types typeSet) String() string {
	if types == anyType {
		return "any"
	}
	var names []string
	for _, name := range []string{"array", "boolean", "integer", "null", "number", "object", "string"} {
		if types&jsonTypes[name] == jsonTypes[name] && !(name == "integer" && types&numberType == numberType) {
			names = append(names, name)
		}
	}
	return strings.Join(names, " | ")
}

// Other than the type itself, does this schema constrain the value?
func (s *schema) hasConstraints() bool {
	return s.hidden || s.closed || s.uniqueItems || s.items != nil || s.additional != nil || s.multipleOf != nil ||
		len(s.patterns)+len(s.properties)+len(s.required)+len(s.enum)+len(s.bounds)+len(s.choices) > 0
}

// A missing schema and OpenAPI 3.1's true schema impose no validation.
// A false schema accepts no payloads, so treating it as absent would
// reverse the compatibility verdict.
func (r *resolver) payloadSchema(container map[string]any, label string) map[string]any {
	raw, present := container["schema"]
	if !present || (r.jsonSchema2020 && raw == true) {
		return nil
	}
	return r.schemaObject(raw, label)
}

// A present nested schema must not silently turn into an unrestricted
// property or array item when it cannot be represented by the engine.
func (r *resolver) schemaObject(raw any, label string) map[string]any {
	if r.err != nil {
		return nil
	}
	if r.jsonSchema2020 && raw == true {
		return map[string]any{}
	}
	if obj := asMap(raw); obj != nil {
		return obj
	}
	if r.jsonSchema2020 && raw == false {
		r.err = fmt.Errorf("%s uses an unsupported false schema that accepts no values", label)
	} else {
		r.err = fmt.Errorf("invalid schema for %s, expected a schema object", label)
	}
	return nil
}

// expand follows schema locations only. Depth includes references and
// composition, while level advances only on a property or array element.
// A recursive model can stop at a child, but a cycle of operands applied to
// the very same instance cannot be resolved by truncating a branch.
func (r *resolver) expand(raw map[string]any, depth, level int, request bool) *schema {
	if raw == nil || r.err != nil {
		return nil
	}
	r.expanded++
	if depth >= 128 || r.expanded > 100_000 {
		r.err = fmt.Errorf("expanded schema exceeds 128 levels or 100000 nodes")
		return nil
	}
	var parts []*schema
	if refValue, exists := raw["$ref"]; exists {
		ref, ok := refValue.(string)
		if !ok || ref == "" {
			r.err = fmt.Errorf("schema $ref must be a non-empty string")
			return nil
		}
		if prior, active := r.active[ref]; active {
			if prior == level {
				r.err = fmt.Errorf("cyclic schema reference at %q", ref)
			}
			return &schema{types: anyType}
		}
		target := lookupRef(r.root, ref)
		if target == nil {
			r.err = &missingReference{ref: ref, schema: true}
			return nil
		}
		r.active[ref] = level
		base := r.expand(r.schemaObject(target, ref), depth+1, level, request)
		delete(r.active, ref)
		if base == nil {
			return nil
		}
		// In 3.1 a Schema Object may constrain the referenced schema further.
		// In 3.0 this is a Reference Object and siblings are ignored.
		if !r.jsonSchema2020 || len(raw) == 1 {
			return base
		}
		parts = append(parts, base)
	}

	s := r.localSchema(raw, depth, level, request)
	if s == nil {
		return nil
	}
	hasConstraints := s.hasConstraints()
	if s.types != anyType || hasConstraints {
		parts = append(parts, s)
	}

	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		value, exists := raw[keyword]
		if !exists {
			continue
		}
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			r.err = fmt.Errorf("%s must be a non-empty array of schemas", keyword)
			return nil
		}
		if !r.spend(len(list)) {
			return nil
		}
		arms := make([]*schema, 0, len(list))
		for i, obj := range list {
			arm := r.expand(r.schemaObject(obj, "operand"), depth+1, level, request)
			if r.err != nil {
				r.err = fmt.Errorf("%s[%d]: %w", keyword, i, r.err)
				return nil
			}
			arms = append(arms, arm)
		}
		if keyword == "allOf" || len(arms) == 1 {
			parts = append(parts, arms...)
		} else {
			union := r.combine(arms, true)
			if r.err != nil {
				return nil
			}
			if !simpleTypeUnion(keyword, list, arms) {
				union.choices = []*choice{newChoice(keyword, arms)}
				union.directChoice = true
			}
			parts = append(parts, union)
		}
	}
	if len(parts) == 0 {
		return s
	}
	// An explicit object type around a group of object variants does not
	// prevent matching them by their required discriminator.
	if len(parts) == 2 && parts[0] == s && !hasConstraints && parts[1].directChoice && parts[1].types == s.types {
		return parts[1]
	}
	return r.combine(parts, false)
}

// Parse the adjacent schema keywords before intersecting composition operands.
func (r *resolver) localSchema(raw map[string]any, depth, level int, request bool) *schema {
	props := asMap(raw["properties"])
	enums, _ := raw["enum"].([]any)
	if value, ok := raw["const"]; ok {
		enums = []any{value}
	}
	req, _ := raw["required"].([]any)
	if !r.spend(len(props) + len(req) + len(enums)) {
		return nil
	}
	s := &schema{
		types: parseTypes(raw), required: requiredSet(req),
		hidden: (request && raw["readOnly"] == true) || (!request && raw["writeOnly"] == true),
	}
	if len(enums) != 0 {
		var kinds typeSet
		s.enum = make(map[string]string, len(enums))
		for _, value := range enums {
			key, err := json.Marshal(value)
			if err != nil {
				r.err = fmt.Errorf("invalid enum value: %w", err)
				return nil
			}
			s.enum[string(key)] = fmt.Sprint(value)
			switch value.(type) {
			case nil:
				kinds |= nullType
			case string:
				kinds |= stringType
			case bool:
				kinds |= booleanType
			case int, int64, uint64:
				kinds |= integerType
			case float64:
				kinds |= numberType
			case []any:
				kinds |= arrayType
			case map[string]any:
				kinds |= objectType
			}
		}
		if s.types == anyType && kinds != 0 {
			s.types = kinds
		}
	}
	if pattern, exists := raw["pattern"]; exists && s.types&stringType != 0 {
		text, ok := pattern.(string)
		if !ok {
			r.err = fmt.Errorf("pattern must be a string")
			return nil
		}
		if text != "" && text != ".*" {
			s.patterns = map[string]bool{text: true}
		}
	}
	if unique, exists := raw["uniqueItems"]; exists && s.types&arrayType != 0 {
		flag, ok := unique.(bool)
		if !ok {
			r.err = fmt.Errorf("uniqueItems must be a boolean")
			return nil
		}
		s.uniqueItems = flag
	}
	s.bounds = r.parseBounds(raw)
	if r.err != nil {
		return nil
	}
	if value, exists := raw["multipleOf"]; exists {
		step, ok := new(big.Rat).SetString(r.boundValue("multipleOf", value))
		if !ok || step.Sign() <= 0 {
			r.err = fmt.Errorf("multipleOf must be a positive finite number")
			return nil
		}
		s.multipleOf = effectiveStep(step, s.types)
	}
	if err := s.checkBounds(); err != nil {
		r.err = err
		return nil
	}
	if props != nil {
		s.properties = make(map[string]*schema, len(props))
		for _, name := range sortedKeys(props) {
			field := r.expand(r.schemaObject(props[name], "property"), depth+1, level+1, request)
			if r.err != nil {
				r.err = fmt.Errorf("property %q: %w", name, r.err)
				return nil
			}
			s.properties[name] = field
		}
	}
	if v, ok := raw["additionalProperties"]; ok {
		switch value := v.(type) {
		case bool:
			s.closed = !value
		case map[string]any:
			s.additional = r.expand(value, depth+1, level+1, request)
			if r.err != nil {
				r.err = fmt.Errorf("additionalProperties: %w", r.err)
				return nil
			}
		default:
			r.err = fmt.Errorf("additionalProperties must be a boolean or a schema")
			return nil
		}
	}
	if items, exists := raw["items"]; exists {
		s.items = r.expand(r.schemaObject(items, "array element"), depth+1, level+1, request)
		if r.err != nil {
			r.err = fmt.Errorf("items: %w", r.err)
			return nil
		}
	}
	return s
}

// A required name need not be declared in the same properties map. Delay
// adding these fields and projecting read/write visibility
// until sibling declarations and allOf have been combined.
func (s *schema) fields() map[string]*schema {
	out := make(map[string]*schema, len(s.properties))
	for name, field := range s.properties {
		if !field.hidden {
			out[name] = field
		}
	}
	for name := range s.required {
		if s.properties[name] == nil {
			// Compare the wildcard schema once below its own path. Expanding
			// it again for every required name can multiply nested maps.
			out[name] = &schema{types: anyType}
		}
	}
	return out
}

func (s *schema) collectFields(prefix string, out map[string]struct{}) {
	if s == nil {
		return
	}
	for name, field := range s.fields() {
		path := joinFieldPath(prefix, name)
		out[path] = struct{}{}
		field.collectFields(path, out)
	}
	if s.items != nil {
		s.items.collectFields(joinFieldPath(prefix, "[]"), out)
	}
	if s.additional != nil {
		path := joinFieldPath(prefix, "*")
		out[path] = struct{}{}
		s.additional.collectFields(path, out)
	}
}

func enumList(values map[string]string) string {
	list := make([]string, 0, len(values))
	for _, k := range sortedKeys(values) {
		list = append(list, values[k])
	}
	return strings.Join(list, ", ")
}

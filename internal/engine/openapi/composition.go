package openapi

import (
	"fmt"
	"maps"
	"strings"
)

// In addition to bounding the raw expansion, bound repeated work combining
// the same nested fields or long enum lists. Never return a partial projection.
func (r *resolver) spend(n int) bool {
	r.work += n
	if r.work > 1_000_000 {
		r.err = fmt.Errorf("schema composition exceeds 1000000 field and value visits")
	}
	return r.err == nil
}

// combine summarizes constraints on one JSON value. Conjunction (allOf,
// including adjacent schema keywords) takes the strongest constraint from
// any operand. Alternatives (anyOf, oneOf) keep only common guarantees.
// Group corresponding subfields in one pass, never distribute conjunction
// over disjunction: N independent two-way choices must not create 2^N schemas.
func (r *resolver) combine(parts []*schema, alternatives bool) *schema {
	if len(parts) == 1 || r.err != nil {
		return parts[0]
	}
	out := &schema{required: map[string]bool{}, properties: map[string]*schema{}, hidden: alternatives}
	if !alternatives {
		out.types = anyType
	}
	fields := make(map[string][]*schema)
	required := make(map[string]int)
	allowed := make(map[string]int)
	var items, mapsWithValues []*schema
	objects, arrays, closed := 0, 0, 0
	for _, part := range parts {
		if !r.spend(1 + len(part.required) + len(part.properties) + len(part.enum)) {
			return nil
		}
		if alternatives {
			out.types |= part.types
			out.hidden = out.hidden && part.hidden
		} else {
			out.types &= part.types
			out.hidden = out.hidden || part.hidden
			out.choices = append(out.choices, part.choices...)
		}
		if part.types&objectType != 0 {
			objects++
			if part.closed {
				closed++
			} else if part.additional != nil {
				mapsWithValues = append(mapsWithValues, part)
			}
			for name := range part.required {
				field := part.properties[name]
				if alternatives && field != nil && field.hidden {
					continue
				}
				required[name]++
				if alternatives && field == nil && part.additional == nil {
					// Keep names required by only some alternatives in
					// the field inventory without making them mandatory.
					fields[name] = append(fields[name], &schema{types: anyType})
				}
			}
			for name, child := range part.properties {
				if alternatives && child.hidden {
					continue
				}
				fields[name] = append(fields[name], child)
				if part.closed {
					allowed[name]++
				}
			}
		}
		if part.types&arrayType != 0 {
			arrays++
			if part.items != nil {
				items = append(items, part.items)
			}
		}
	}
	if out.types == 0 {
		r.err = fmt.Errorf("allOf contains incompatible JSON types")
		return nil
	}
	out.enum = combineEnums(parts, alternatives)
	if out.enum != nil && len(out.enum) == 0 {
		r.err = fmt.Errorf("allOf has no common enum value")
		return nil
	}
	out.bounds = combineBounds(parts, alternatives)
	if !alternatives {
		for _, lower := range boundKeys {
			if !strings.HasPrefix(lower, "min") || out.types&^boundType(lower) != 0 {
				continue
			}
			upper := "max" + lower[3:]
			low, hasMin := out.bounds[lower]
			high, hasMax := out.bounds[upper]
			if hasMin && hasMax && low > high {
				r.err = fmt.Errorf("allOf requires %s %g above %s %g", lower, low, upper, high)
				return nil
			}
		}
	}
	if out.types&arrayType != 0 && len(items) > 0 {
		if alternatives && len(items) < arrays {
			items = append(items, &schema{types: anyType})
		}
		out.items = r.combine(items, alternatives)
	}
	if out.types&objectType == 0 || r.err != nil {
		return out
	}
	out.closed = closed > 0 && (!alternatives || closed == objects)
	if !out.closed && len(mapsWithValues) > 0 && (!alternatives || len(mapsWithValues) == objects-closed) {
		values := make([]*schema, 0, len(mapsWithValues))
		for _, part := range mapsWithValues {
			values = append(values, part.additional)
		}
		out.additional = r.combine(values, alternatives)
		if r.err != nil {
			return nil
		}
	}
	for name, count := range required {
		if !alternatives || count == objects {
			out.required[name] = true
		}
	}
	// A closed allOf operand only allows its own declared properties.
	// An open alternative that omits a property does not constrain its value.
	for _, name := range sortedKeys(out.required) {
		if !alternatives && allowed[name] < closed {
			r.err = fmt.Errorf("allOf requires %q but a closed operand forbids it", name)
			return nil
		}
	}
	for _, name := range sortedKeys(fields) {
		if !alternatives && allowed[name] < closed {
			continue
		}
		children := fields[name]
		// additionalProperties only exempts names declared in its own
		// operand. A sibling's named field still has to match the schema.
		if !r.spend(len(mapsWithValues)) {
			return nil
		}
		for _, part := range mapsWithValues {
			if part.properties[name] == nil {
				children = append(children, part.additional)
			}
		}
		if alternatives && len(children)-allowed[name] < objects-closed {
			children = append(children, &schema{types: anyType})
		}
		child := r.combine(children, alternatives)
		if r.err != nil {
			return nil
		}
		out.properties[name] = child
	}
	return out
}

// A missing bound is unbounded. Only operands admitting the relevant type
// participate, e.g. a null arm cannot remove a string length guarantee.
func combineBounds(parts []*schema, alternatives bool) map[string]float64 {
	var out map[string]float64
	for _, key := range boundKeys {
		isMin := strings.HasPrefix(key, "min")
		var bound float64
		var present bool
		for _, part := range parts {
			if part.types&boundType(key) == 0 {
				continue
			}
			value, ok := part.bounds[key]
			if !ok {
				if alternatives {
					present = false
					break
				}
				continue
			}
			switch {
			case !present:
				bound = value
			case isMin != alternatives:
				bound = max(bound, value)
			default:
				bound = min(bound, value)
			}
			present = true
		}
		if present {
			if out == nil {
				out = map[string]float64{}
			}
			out[key] = bound
		}
	}
	return out
}

func combineEnums(parts []*schema, alternatives bool) map[string]string {
	var out map[string]string
	for _, part := range parts {
		if part.enum == nil {
			if alternatives && part.types != nullType {
				return nil
			}
			continue
		}
		if out == nil {
			out = maps.Clone(part.enum)
		} else if alternatives {
			maps.Copy(out, part.enum)
		} else {
			// Visit the incoming values once, even if the previous set is large.
			next := map[string]string{}
			for k, v := range part.enum {
				if _, ok := out[k]; ok {
					next[k] = v
				}
			}
			out = next
		}
	}
	return out
}

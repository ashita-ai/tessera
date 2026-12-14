package openapi

import (
	"fmt"
	"math"
	"strings"
)

// Both fields participate in the JSON signatures of alternative schemas.
type bound struct {
	Value     float64
	Exclusive bool
}

func (b bound) String() string {
	if b.Exclusive {
		return fmt.Sprintf("%g (exclusive)", b.Value)
	}
	return fmt.Sprintf("%g", b.Value)
}

func (b bound) tighterThan(other bound, lower bool) bool {
	if b.Value == other.Value {
		return b.Exclusive && !other.Exclusive
	}
	return (b.Value > other.Value) == lower
}

// For integer instances, > 0 and >= 1 describe the same range.
// Avoid stepping by one beyond the exact integer range of float64.
func (b bound) integer(lower bool) bound {
	if math.Abs(b.Value) >= 1<<53 {
		return b
	}
	if lower {
		if b.Exclusive {
			return bound{Value: math.Floor(b.Value) + 1}
		}
		return bound{Value: math.Ceil(b.Value)}
	}
	if b.Exclusive {
		return bound{Value: math.Ceil(b.Value) - 1}
	}
	return bound{Value: math.Floor(b.Value)}
}

var boundKeys = []string{"maxLength", "maximum", "maxItems", "maxProperties", "minLength", "minimum", "minItems", "minProperties"}

func boundType(key string) typeSet {
	switch key {
	case "maxLength", "minLength":
		return stringType
	case "maxItems", "minItems":
		return arrayType
	case "maxProperties", "minProperties":
		return objectType
	default:
		return numberType
	}
}

func (r *resolver) parseBounds(raw map[string]any) map[string]bound {
	var out map[string]bound
	for _, key := range boundKeys {
		value, present := raw[key]
		var b bound
		if present {
			b.Value = r.boundValue(key, value)
		}
		if boundType(key) == numberType {
			name := "exclusiveMinimum"
			if key == "maximum" {
				name = "exclusiveMaximum"
			}
			// Swagger 2.0 and OpenAPI 3.0 modify the ordinary limit with
			// a flag. In 3.1 the two limits apply independently.
			if x, ok := raw[name]; ok {
				if r.openAPI31 {
					strict := bound{Value: r.boundValue(name, x), Exclusive: true}
					if !present || strict.tighterThan(b, key == "minimum") {
						b, present = strict, true
					}
				} else {
					flag, valid := x.(bool)
					if !valid || (flag && !present) {
						r.err = fmt.Errorf("%s must be a boolean modifying %s", name, key)
						return nil
					}
					b.Exclusive = flag
				}
			}
		}
		if r.err != nil {
			return nil
		}
		if present {
			if out == nil {
				out = make(map[string]bound)
			}
			out[key] = b
		}
	}
	return out
}

func (r *resolver) boundValue(key string, raw any) float64 {
	var v float64
	switch n := raw.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint64:
		return float64(n)
	case float64:
		v = n
	default:
		v = math.NaN()
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		r.err = fmt.Errorf("%s must be a finite number", key)
	}
	return v
}

// A missing bound is unbounded. Only operands admitting the relevant type
// participate, e.g. a null arm cannot remove a string length guarantee.
func combineBounds(parts []*schema, alternatives bool) map[string]bound {
	var out map[string]bound
	for _, key := range boundKeys {
		isMin := strings.HasPrefix(key, "min")
		var selected bound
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
			if !present || value.tighterThan(selected, isMin) != alternatives {
				selected = value
			}
			present = true
		}
		if present {
			if out == nil {
				out = map[string]bound{}
			}
			out[key] = selected
		}
	}
	return out
}

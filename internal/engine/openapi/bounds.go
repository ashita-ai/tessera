package openapi

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Keep the decimal text of integer limits intact. Going through float64
// would make adjacent int64 values look identical in comparisons and in
// the JSON signatures of alternative schemas.
type bound struct {
	Value     string
	Exclusive bool
}

func (b bound) String() string {
	if b.Exclusive {
		return b.Value + " (exclusive)"
	}
	return b.Value
}

// Value comes only from formatting finite numbers or normalized integers.
// Parse on demand so a comparison of identical limits needs no allocation.
func (b bound) number() *big.Rat {
	v, _ := new(big.Rat).SetString(b.Value)
	return v
}

func (b bound) compare(other bound) int {
	if b.Value == other.Value {
		return 0
	}
	return b.number().Cmp(other.number())
}

func (b bound) tighterThan(other bound, lower bool) bool {
	order := b.compare(other)
	if order == 0 {
		return b.Exclusive && !other.Exclusive
	}
	return (order > 0) == lower
}

// For integer instances, > 0 and >= 1 describe the same range.
func (b bound) integer(lower bool) bound {
	if !b.Exclusive && !strings.Contains(b.Value, ".") {
		return b
	}
	return bound{Value: integerLimit(b.number(), lower, b.Exclusive).String()}
}

// Round an inclusive or exclusive endpoint to the nearest allowed integer.
func integerLimit(n *big.Rat, lower, exclusive bool) *big.Int {
	// Div rounds down even for negative values because Denom is positive.
	v := new(big.Int).Div(n.Num(), n.Denom())
	if lower && (!n.IsInt() || exclusive) {
		v.Add(v, big.NewInt(1))
	} else if !lower && n.IsInt() && exclusive {
		v.Sub(v, big.NewInt(1))
	}
	return v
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
			if boundType(key) != numberType && strings.ContainsAny(b.Value, "-.") {
				r.err = fmt.Errorf("%s must be a nonnegative integer", key)
				return nil
			}
		}
		if boundType(key) == numberType {
			name := "exclusiveMinimum"
			if key == "maximum" {
				name = "exclusiveMaximum"
			}
			// Swagger 2.0 and OpenAPI 3.0 modify the ordinary limit with
			// a flag. In 3.1 the two limits apply independently.
			if x, ok := raw[name]; ok {
				if r.jsonSchema2020 {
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

func (r *resolver) boundValue(key string, raw any) string {
	switch n := raw.(type) {
	case int, int64, uint64:
		return fmt.Sprint(n)
	case float64:
		if n == 0 {
			return "0"
		}
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
	}
	r.err = fmt.Errorf("%s must be a finite number", key)
	return "0"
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

// EmptyRangeError identifies a pair of constraints whose intersection
// cannot admit a value. The exported keywords are safe for agent briefs.
type EmptyRangeError struct {
	Step         bool
	Lower, Upper string
	low, high    bound
}

func (e *EmptyRangeError) Error() string {
	if e.Step {
		return fmt.Sprintf("no value satisfies multipleOf between %s %s and %s %s", e.Lower, e.low, e.Upper, e.high)
	}
	if e.low.compare(e.high) == 0 {
		return fmt.Sprintf("exclusive bound excludes the only value allowed by %s and %s", e.Lower, e.Upper)
	}
	return fmt.Sprintf("%s %s is above %s %s, leaving no possible value", e.Lower, e.low, e.Upper, e.high)
}

// checkBounds applies equally to adjacent keywords and intersections.
// If a second type is allowed (including null), a value of that type
// might still satisfy the schema. Avoid claiming the range is empty.
func (s *schema) checkBounds() error {
	if len(s.bounds) < 2 || s.types == 0 {
		return nil
	}
	for _, lower := range []string{"minimum", "minLength", "minItems", "minProperties"} {
		if s.types&^boundType(lower) != 0 {
			continue
		}
		upper := "max" + lower[3:]
		low, hasMin := s.bounds[lower]
		high, hasMax := s.bounds[upper]
		if !hasMin || !hasMax {
			continue
		}
		if s.types == integerType {
			low, high = low.integer(true), high.integer(false)
		}
		order := low.compare(high)
		if order > 0 || order == 0 && (low.Exclusive || high.Exclusive) {
			return &EmptyRangeError{Lower: lower, Upper: upper, low: low, high: high}
		}
		if lower == "minimum" && s.multipleOf != nil {
			first, last := multipleLimits(low, high, s.multipleOf)
			if first.Cmp(last) > 0 {
				return &EmptyRangeError{Lower: lower, Upper: upper, low: low, high: high, Step: true}
			}
		}
	}
	return nil
}

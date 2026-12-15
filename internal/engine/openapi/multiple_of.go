package openapi

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// An integer is a multiple of the reduced fraction n/d exactly when it is
// divisible by n. A numerator of 1 adds no constraint to an integer schema.
func effectiveStep(step *big.Rat, types typeSet) *big.Rat {
	if step == nil || types&numberType == 0 {
		return nil
	}
	if types&numberType == integerType {
		if step.Num().BitLen() == 1 {
			return nil
		}
		if !step.IsInt() {
			return new(big.Rat).SetInt(step.Num())
		}
	}
	return step
}

// Conjunction needs the least common multiple of both steps. For reduced
// fractions this is lcm(numerators)/gcd(denominators). Alternatives keep
// only the shared divisibility guarantee, using the opposite operations.
func (r *resolver) combineSteps(parts []*schema, alternatives bool, types typeSet) *big.Rat {
	var result *big.Rat
	for _, part := range parts {
		if part.types&numberType == 0 {
			continue
		}
		step := part.multipleOf
		if step == nil {
			if !alternatives {
				continue
			}
			if part.types&numberType != integerType {
				return nil
			}
			// Even an unconstrained integer arm guarantees a step of 1.
			step = big.NewRat(1, 1)
		}
		if result == nil {
			result = step
			continue
		}
		if !r.spend((result.Num().BitLen() + result.Denom().BitLen() + 63) / 64) {
			return nil
		}
		num := new(big.Int).GCD(nil, nil, result.Num(), step.Num())
		den := new(big.Int).GCD(nil, nil, result.Denom(), step.Denom())
		if alternatives {
			den.Quo(result.Denom(), den).Mul(den, step.Denom())
		} else {
			num.Quo(result.Num(), num).Mul(num, step.Num())
		}
		// Even small coprime steps can produce an arbitrarily large LCM.
		if num.BitLen() > 4096 || den.BitLen() > 4096 {
			r.err = fmt.Errorf("combined multipleOf exceeds 4096 bits")
			return nil
		}
		result = new(big.Rat).SetFrac(num, den)
	}
	return effectiveStep(result, types)
}

func describeStep(step *big.Rat) string {
	if step == nil {
		return "unrestricted"
	}
	// Combining finite decimal steps preserves a terminating decimal.
	digits, _ := step.FloatPrec()
	return step.FloatString(digits)
}

func divisibleBy(value, step *big.Rat) bool {
	return step == nil || new(big.Rat).Quo(value, step).IsInt()
}

// Return the integer indices of the first and last allowed multiples.
func multipleLimits(low, high bound, step *big.Rat) (*big.Int, *big.Int) {
	first := integerLimit(new(big.Rat).Quo(low.number(), step), true, low.Exclusive)
	last := integerLimit(new(big.Rat).Quo(high.number(), step), false, high.Exclusive)
	return first, last
}

// A new divisibility rule only matters if a previously allowed number can
// violate it. Check both directions independently for partially overlapping
// steps, e.g. 2 and 3.
func excludesMultiples(source *schema, before, after *big.Rat, types typeSet) bool {
	if after == nil || (before != nil && divisibleBy(before, after)) {
		return false
	}
	if before == nil && types == integerType {
		before = big.NewRat(1, 1)
	}
	low, hasLow := source.bounds["minimum"]
	high, hasHigh := source.bounds["maximum"]
	if len(source.enum) > 0 {
		for key := range source.enum {
			// JSON identity keys keep numbers distinct from quoted strings.
			value, ok := new(big.Rat).SetString(key)
			if !ok || !divisibleBy(value, before) || divisibleBy(value, after) {
				continue
			}
			// A listed value outside the source interval was never
			// accepted, even if it is divisible by the old increment.
			candidate := bound{Value: key}
			if (hasLow && low.tighterThan(candidate, true)) || (hasHigh && high.tighterThan(candidate, false)) {
				continue
			}
			return true
		}
		return false
	}
	if !hasLow || !hasHigh {
		return true
	}
	if before == nil {
		return low.compare(high) != 0 || !divisibleBy(low.number(), after)
	}
	// Two consecutive multiples cannot both satisfy the new rule unless
	// their difference (the old step) does too. Only a singleton needs a test.
	first, last := multipleLimits(low, high, before)
	if order := first.Cmp(last); order != 0 {
		return order < 0
	}
	return !divisibleBy(new(big.Rat).Mul(new(big.Rat).SetInt(first), before), after)
}

func diffMultipleOf(op, loc, field, dir string, old, next *schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	types := old.types & next.types & numberType
	before, after := effectiveStep(old.multipleOf, types), effectiveStep(next.multipleOf, types)
	if before == after || (before != nil && after != nil && before.Cmp(after) == 0) {
		return
	}
	tightened := excludesMultiples(old, before, after, types)
	relaxed := excludesMultiples(next, after, before, types)
	if !tightened && !relaxed {
		return
	}
	action := "changed"
	severity := domain.SeverityBreaking
	if tightened != relaxed {
		action = "relaxed"
		if tightened {
			action = "tightened"
		}
		severity = engine.DirectionalSeverity(mode, (dir == "request") == tightened)
	}
	var suggestion string
	if severity == domain.SeverityBreaking {
		switch {
		case dir == "response":
			suggestion = "Return values that satisfy both multipleOf rules until callers update their validators."
		case tightened:
			suggestion = "Keep accepting old increments while callers switch to values supported by both multipleOf rules."
		default:
			suggestion = "Deploy the relaxed multipleOf rule on every server before callers send newly allowed values."
		}
	}
	from, to := describeStep(before), describeStep(after)
	*changes = append(*changes, domain.DiffChange{
		Code: strings.ToUpper(dir + "_constraint_" + action), Operation: op, Direction: dir,
		Path: op + "." + loc + ".multipleOf", FieldPath: field, Severity: severity, Suggestion: suggestion,
		OldValue: from, NewValue: to,
		Message: fmt.Sprintf("Constraint multipleOf on %s %s from %s to %s", loc, action, from, to),
	})
}

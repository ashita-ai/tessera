package openapi

import (
	"math/big"
	"strconv"
	"testing"
)

// Enumerate tenths instead of rounding rational endpoints. Every allowed
// multiple is on this grid, even for negative and exclusive bounds.
func FuzzBoundedMultiples(f *testing.F) {
	f.Add(int8(-5), int8(0), uint8(4), uint8(3))
	f.Add(int8(12), int8(12), uint8(2), uint8(0))
	f.Add(int8(-2), int8(2), uint8(9), uint8(7))
	f.Fuzz(func(t *testing.T, min10, max10 int8, step, flags uint8) {
		checkInterval(t, int(min10), int(max10), int(step)+1, flags)
	})
}

func checkInterval(t *testing.T, min10, max10, step int, flags uint8) {
	lowerExclusive, upperExclusive, integer := flags&1 != 0, flags&2 != 0, flags&4 != 0
	possible := false
	for i := min10; i <= max10; i++ {
		if lowerExclusive && i == min10 || upperExclusive && i == max10 || integer && i%10 != 0 {
			continue
		}
		if i%step == 0 {
			possible = true
			break
		}
	}
	types := numberType
	if integer {
		types = integerType
	}
	decimal := func(n int) string { return strconv.FormatFloat(float64(n)/10, 'f', -1, 64) }
	s := schema{types: types, bounds: map[string]bound{
		"minimum": {Value: decimal(min10), Exclusive: lowerExclusive},
		"maximum": {Value: decimal(max10), Exclusive: upperExclusive},
	}, multipleOf: effectiveStep(big.NewRat(int64(step), 10), types)}
	if err := s.checkBounds(); (err == nil) != possible {
		t.Fatalf("interval [%d,%d], step %d in tenths, flags %d, possible=%v: %v", min10, max10, step, flags, possible, err)
	}
}

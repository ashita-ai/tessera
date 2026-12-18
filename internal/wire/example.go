package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// Witness records what encoding/json did with a synthetic payload
// and a minimal reader modeling one change. It cannot establish whether a
// deployed service sends this key or relies on the decoded value.
type Witness struct {
	Direction string `json:"direction,omitempty"` // Defaults to old_to_new for earlier reports.
	Payload   string `json:"payload"`
	Outcome   string `json:"outcome"`
}

// Example replays one result of Compare. Only the key and supported JSON
// shapes are modeled. No application code, field values or custom decoders
// participate. Unsupported combinations have no witness.
func Example(c Change) *Witness {
	if c.Kind == "strict_addition" {
		// Reverse the unknown-key exercise. The old strict decoder sees
		// a new key, while an otherwise identical default decoder skips it.
		w := Example(Change{Kind: "removed", Before: c.After, BeforeShape: c.AfterShape})
		if w != nil {
			w.Direction = "new_to_old"
			w.Outcome = "strict_unknown_key"
		}
		return w
	}
	if !validName(c.Before) {
		return nil
	}
	if c.Kind == "shape_changed" && validName(c.After) && strings.EqualFold(c.Before, c.After) {
		if w := constraintWitness(c); w != nil {
			return w
		}
	}
	sample, baseline := fixture(c.BeforeShape)
	if baseline == nil {
		return nil
	}
	payload, err := json.Marshal(map[string]any{c.Before: sample})
	if err != nil {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil || json.Unmarshal(fields[c.Before], baseline) != nil {
		return nil
	}

	switch c.Kind {
	case "shape_changed":
		_, current := fixture(c.AfterShape)
		if current == nil || !strings.EqualFold(c.Before, c.After) || !incompatible(c.BeforeShape, c.AfterShape) {
			return nil
		}
		// Byte slices emit base64 strings but can also read numeric arrays.
		// Shape information alone cannot rule out a byte slice (including an
		// unresolved byte alias). Do not illustrate rejection if it accepts
		// this exact sample.
		if (c.AfterShape == "string" || c.AfterShape == "array") && json.Unmarshal(fields[c.Before], new([]byte)) == nil {
			return nil
		}
		var mismatch *json.UnmarshalTypeError
		if !errors.As(json.Unmarshal(fields[c.Before], current), &mismatch) {
			return nil
		}
		return &Witness{Direction: "old_to_new", Payload: string(payload), Outcome: "incompatible_type"}
	case "renamed":
		if !validName(c.After) || strings.EqualFold(c.Before, c.After) {
			return nil
		}
	case "ignored", "removed":
		if c.After != "" {
			return nil
		}
	default:
		return nil
	}

	// Compare established that there is no matching current field. Omit
	// unrelated fields and verify both successful default decoding and
	// rejection by the same reader with unknown-field checks enabled.
	var current struct{}
	strict := json.NewDecoder(bytes.NewReader(payload))
	strict.DisallowUnknownFields()
	if json.Unmarshal(payload, &current) != nil || strict.Decode(&current) == nil {
		return nil
	}
	return &Witness{Direction: "old_to_new", Payload: string(payload), Outcome: "unknown_key_ignored"}
}

// Use non-zero values. A RawMessage stands for an arbitrary token when only
// recognition of the key (or outer array) is known. Omit quoted scalars:
// decoding a single token does not exercise a field's ,string option.
func fixture(shape string) (any, any) {
	switch shape {
	case "":
		return json.RawMessage(`1`), new(json.RawMessage)
	case "string":
		return "demo", new(string)
	case "number":
		return 1, new(float64)
	case "boolean":
		return true, new(bool)
	case "object":
		return map[string]bool{"example": true}, new(map[string]json.RawMessage)
	case "array":
		return []json.RawMessage{json.RawMessage(`1`)}, new([]json.RawMessage)
	case "array<string>":
		return []string{"demo"}, new([]string)
	case "array<number>":
		return []float64{1}, new([]float64)
	case "array<boolean>":
		return []bool{true}, new([]bool)
	case "array<object>":
		return []map[string]bool{{"example": true}}, new([]map[string]json.RawMessage)
	default:
		return nil, nil
	}
}

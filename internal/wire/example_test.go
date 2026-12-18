package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestKeyWitnessReplaysWithConcreteReaders(t *testing.T) {
	type old struct {
		Cursor     *string           `json:"cursor"`
		Count      int               `json:"count"`
		Attributes any               `json:"attrs"`
		Members    []map[string]bool `json:"members"`
	}
	type current struct {
		Cursor  *string           `json:"next_cursor"`
		Count   int               `json:"-"`
		Members []map[string]bool `json:"contacts"`
	}
	result := Compare(model[old]("a.go"), model[current]("b.go"))
	if len(result.Changes) != 4 {
		t.Fatalf("expected four losses: %+v", result)
	}
	for _, change := range result.Changes {
		t.Run(change.Before, func(t *testing.T) {
			w := Example(change)
			if w == nil || w.Outcome != "unknown_key_ignored" {
				t.Fatalf("witness: %+v", w)
			}
			var a old
			var b current
			if err := json.Unmarshal([]byte(w.Payload), &a); err != nil || reflect.ValueOf(a).FieldByName(change.Field).IsZero() {
				t.Fatalf("baseline did not recover a value from %s: %+v, %v", w.Payload, a, err)
			}
			if err := json.Unmarshal([]byte(w.Payload), &b); err != nil || !reflect.ValueOf(b).IsZero() {
				t.Fatalf("expected a silent loss for %s: %+v, %v", w.Payload, b, err)
			}
		})
	}
}

func TestShapeWitnessReplaysWithConcreteReaders(t *testing.T) {
	type old struct {
		Values []int           `json:"values"`
		Config map[string]bool `json:"config"`
		Flag   bool            `json:"flag"`
		Words  []string        `json:"words"`
	}
	type current struct {
		Values []bool           `json:"VALUES"`
		Config []float64        `json:"config"`
		Flag   string           `json:"flag"`
		Words  []map[string]any `json:"words"`
	}
	result := Compare(model[old]("a.go"), model[current]("b.go"))
	if len(result.Changes) != 4 {
		t.Fatalf("expected four shape conflicts: %+v", result)
	}
	for _, c := range result.Changes {
		t.Run(c.Before, func(t *testing.T) {
			w := Example(c)
			if w == nil || w.Outcome != "incompatible_type" {
				t.Fatalf("witness: %+v", w)
			}
			if err := json.Unmarshal([]byte(w.Payload), new(old)); err != nil {
				t.Fatalf("invalid baseline: %v", err)
			}
			var mismatch *json.UnmarshalTypeError
			if err := json.Unmarshal([]byte(w.Payload), new(current)); !errors.As(err, &mismatch) {
				t.Fatalf("expected a type error for %s, got %v", w.Payload, err)
			}
		})
	}
}

func TestExampleUsesOnlyEstablishedKeyOrShapeEvidence(t *testing.T) {
	c := Change{Kind: "renamed", Before: "items", After: "entries", BeforeShape: "array", Candidate: true}
	if w := Example(c); w == nil || w.Outcome != "unknown_key_ignored" {
		t.Fatalf("the replacement is uncertain but loss of the old key is known: %+v", w)
	}
	for _, change := range []Change{
		{},
		{Kind: "removed", Before: "bad,key"},
		{Kind: "ignored", Before: "id", After: "ID"},
		{Kind: "renamed", Before: "key", After: "Key"},
		{Kind: "renamed", Before: "key"},
		{Kind: "removed", Before: "key", BeforeShape: "unresolved"},
		{Kind: "shape_changed", Before: "id", After: "id", BeforeShape: "number"},
		{Kind: "shape_changed", Before: "id", After: "id", BeforeShape: "array", AfterShape: "array<object>"},
		{Kind: "shape_changed", Before: "id", After: "key", BeforeShape: "boolean", AfterShape: "string"},
		{Kind: "added", Before: "id"},
	} {
		if w := Example(change); w != nil {
			t.Errorf("unfounded witness %+v for %+v", w, change)
		}
	}
}

func TestExampleRespectsByteSliceDecoding(t *testing.T) {
	type original struct {
		Data []int `json:"data"`
	}
	type updated struct {
		Data []byte `json:"data"`
	}
	var current updated
	if err := transfer(t, original{[]int{1}}, &current); err != nil || len(current.Data) != 1 || current.Data[0] != 1 {
		t.Fatalf("byte slice should accept the sample: %+v, %v", current, err)
	}
	got := Compare(model[original]("a.go"), model[updated]("b.go"))
	if len(got.Changes) != 1 || got.Changes[0].Kind != "shape_changed" || got.Changes[0].AfterShape != "string" {
		t.Fatalf("writer still emits a different shape: %+v", got)
	}
	if w := Example(got.Changes[0]); w != nil {
		t.Fatalf("numeric arrays can be decoded into []byte: %+v", w)
	}
}

func TestNarrowingWitnessReplays(t *testing.T) {
	for _, tc := range []struct {
		from, to     string
		old, current any
	}{
		{"int64", "int8", new(int64), new(int8)},
		{"uint64", "int64", new(uint64), new(int64)},
		{"float32", "int", new(float32), new(int)},
		{"int32", "uint32", new(int32), new(uint32)},
		{"string", "base64 string", new(string), new([]byte)},
	} {
		c := Change{Kind: "shape_changed", Before: "field", After: "field", BeforeShape: tc.from, AfterShape: tc.to}
		w := Example(c)
		if w == nil || w.Direction != "old_to_new" {
			t.Fatalf("expected example for %+v", c)
		}
		var payload map[string]json.RawMessage
		if json.Unmarshal([]byte(w.Payload), &payload) != nil || json.Unmarshal(payload["field"], tc.old) != nil || json.Unmarshal(payload["field"], tc.current) == nil {
			t.Fatalf("invalid narrowing example %+v", w)
		}
	}
	type original struct {
		Total int64 `json:"total,string"`
	}
	type candidate struct {
		Total int8 `json:"total,string"`
	}
	changes := Compare(model[original]("order.go"), model[candidate]("order.go")).Changes
	if len(changes) != 1 {
		t.Fatal(changes)
	}
	w := Example(changes[0])
	if w == nil || json.Unmarshal([]byte(w.Payload), &original{}) != nil || json.Unmarshal([]byte(w.Payload), &candidate{}) == nil {
		t.Fatalf("invalid quoted example %+v", w)
	}
}

func TestOptionalKeyAgainstStrictReader(t *testing.T) {
	type base struct {
		ID string `json:"id"`
	}
	type next struct {
		ID       string `json:"id"`
		Priority string `json:"priority,omitempty"`
	}
	w := Example(Change{Kind: "strict_addition", After: "priority", AfterShape: "string"})
	if w == nil || w.Direction != "new_to_old" || w.Outcome != "strict_unknown_key" {
		t.Fatal(w)
	}
	var sample next
	if err := json.Unmarshal([]byte(w.Payload), &sample); err != nil || sample.Priority == "" {
		t.Fatalf("payload %q: %v", w.Payload, err)
	}
	for _, msg := range []next{{ID: "x"}, {ID: "x", Priority: sample.Priority}} {
		body, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		var old base
		var current next
		decode := func(dst any) error {
			d := json.NewDecoder(bytes.NewReader(body))
			d.DisallowUnknownFields()
			return d.Decode(dst)
		}
		if err := decode(&current); err != nil || current != msg {
			t.Fatalf("new reader: %+v, %v", current, err)
		}
		if err := json.Unmarshal(body, &old); err != nil || old.ID != msg.ID {
			t.Fatalf("permissive: %+v, %v", old, err)
		}
		old = base{}
		err = decode(&old)
		if msg.Priority != "" {
			if err == nil || !strings.Contains(err.Error(), `unknown field "priority"`) {
				t.Fatalf("old strict accepted %s: %v", body, err)
			}
		} else if err != nil || old.ID != msg.ID {
			t.Fatalf("old strict failed when omitted: %+v %v", old, err)
		}
	}
}

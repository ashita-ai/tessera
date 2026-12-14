package wire

import (
	"encoding/json"
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
	"strings"
)

// A JSON token kind alone cannot describe an integer range, base64 data
// or an array's capacity. Only refine it where the syntax is unambiguous.
type constraint struct {
	scalar  string
	element string
	fixed   bool
	length  uint64
}

func (p *sourcePackage) constraint(expr ast.Expr) constraint {
	for range maxShapeDepth {
		switch t := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.Ident:
			if p.problems[t.Name] != "" {
				return constraint{}
			}
			if def := p.types[t.Name]; def != nil {
				expr = def.Type
				continue
			}
			return constraint{scalar: p.primitive(t)}
		case *ast.MapType:
			k, ok := ast.Unparen(t.Key).(*ast.Ident)
			if !ok || k.Name != "string" || p.types[k.Name] != nil {
				return constraint{}
			}
			return constraint{scalar: "map", element: p.primitive(t.Value)}
		case *ast.ArrayType:
			bytes := p.byteElement(t.Elt)
			if t.Len == nil {
				if bytes {
					return constraint{scalar: "base64 string"}
				}
				return constraint{scalar: "slice", element: p.primitive(t.Elt)}
			}
			size, ok := ast.Unparen(t.Len).(*ast.BasicLit)
			if !ok || size.Kind != token.INT {
				return constraint{}
			}
			length, err := strconv.ParseUint(size.Value, 0, 63)
			if err != nil {
				return constraint{}
			}
			c := constraint{fixed: true, length: length}
			if bytes {
				c.scalar = "byte array"
			}
			return c
		default:
			return constraint{}
		}
	}
	return constraint{}
}

// Resolve one collection layer only. Named maps and slices may contain
// themselves. Keep this separate from recursive shape detection.
func (p *sourcePackage) primitive(expr ast.Expr) string {
	for range maxShapeDepth {
		id, ok := ast.Unparen(expr).(*ast.Ident)
		if !ok || p.problems[id.Name] != "" {
			return ""
		}
		if def := p.types[id.Name]; def != nil {
			expr = def.Type
			continue
		}
		switch id.Name {
		case "bool", "string":
			return id.Name
		case "byte":
			return "uint8"
		case "rune":
			return "int32"
		}
		if numbers[id.Name] != nil {
			return id.Name
		}
		return ""
	}
	return ""
}

// Machine-sized integers vary by architecture. Do not assume a width for
// int, uint or uintptr, even when Tessera itself runs on a 64-bit host.
var numbers = map[string]reflect.Type{
	"float32": reflect.TypeFor[float32](), "float64": reflect.TypeFor[float64](),
	"int": reflect.TypeFor[int](), "uint": reflect.TypeFor[uint](), "uintptr": reflect.TypeFor[uintptr](),
	"int8": reflect.TypeFor[int8](), "int16": reflect.TypeFor[int16](), "int32": reflect.TypeFor[int32](), "int64": reflect.TypeFor[int64](),
	"uint8": reflect.TypeFor[uint8](), "uint16": reflect.TypeFor[uint16](), "uint32": reflect.TypeFor[uint32](), "uint64": reflect.TypeFor[uint64](),
}

// Return an exact decimal counterexample inside the writer's range. Avoid
// float64 here, which would round large integers before testing the reader.
func rejectedNumber(from, to string) string {
	a, b := numbers[from], numbers[to]
	if a == nil || b == nil || strings.HasPrefix(to, "float") {
		return ""
	}
	if strings.HasPrefix(from, "float") {
		return "1.5"
	}
	x, y := a.Bits(), b.Bits()
	// Use the smallest possible writer and largest possible reader.
	// Only flag changes that fail on both 32-bit and 64-bit machines.
	switch from {
	case "int", "uint", "uintptr":
		x = 32
	}
	switch to {
	case "int", "uint", "uintptr":
		y = 64
	}
	if strings.HasPrefix(from, "int") {
		if strings.HasPrefix(to, "u") {
			return "-1"
		}
		x--
	}
	if strings.HasPrefix(to, "int") {
		y--
	}
	if x <= y {
		return ""
	}
	return strconv.FormatUint(uint64(1)<<y, 10)
}

func changedShape(a, b field) (string, string, bool) {
	from, to := a.constraint, b.constraint
	if a.shape == "" || b.shape == "" {
		return "", "", false
	}
	switch {
	case from.scalar == "byte array" && to.scalar == "base64 string":
		// The new reader still accepts old numeric byte arrays. The new
		// writer emits a base64 string which the old array cannot read.
		return from.scalar, to.scalar, true
	case incompatible(a.shape, b.shape):
		return a.shape, b.shape, true
	case from.scalar == to.scalar && from.element != "" && to.element != "" && from.element != to.element:
		if numbers[from.element] != nil && numbers[to.element] != nil && rejectedNumber(from.element, to.element) == "" {
			return "", "", false
		}
		prefix := "map[string]"
		if from.scalar == "slice" {
			prefix = "[]"
		}
		return prefix + from.element, prefix + to.element, true
	case to.fixed && (from.scalar == "slice" || from.fixed && from.length > to.length):
		old := "slice"
		if from.fixed {
			old = "array[" + strconv.FormatUint(from.length, 10) + "]"
		}
		return old, "array[" + strconv.FormatUint(to.length, 10) + "]", true
	case (a.shape == "number" || a.shape == "quoted number") && rejectedNumber(from.scalar, to.scalar) != "":
		prefix := strings.TrimSuffix(a.shape, "number")
		return prefix + from.scalar, prefix + to.scalar, true
	case from.scalar == "string" && to.scalar == "base64 string", from.scalar == "base64 string" && to.scalar == "string":
		return from.scalar, to.scalar, true
	}
	return "", "", false
}

// Exercise primitive codecs only. Never allocate an array using a length
// taken from the checkout or compile project code to generate a witness.
func constraintWitness(c Change) *Witness {
	from, to := c.BeforeShape, c.AfterShape
	var sample, reader any
	key, direction := c.Before, "old_to_new"
	switch {
	case from == "byte array" && to == "base64 string":
		key, direction = c.After, "new_to_old"
		sample, reader = []byte{1}, new([1]byte)
	case from == "string" && to == "base64 string", from == "base64 string" && to == "string":
		if from == "base64 string" {
			key, direction = c.After, "new_to_old"
		}
		sample, reader = "?", new([]byte)
	default:
		quoted := strings.HasPrefix(from, "quoted ") && strings.HasPrefix(to, "quoted ")
		if quoted {
			from, to = strings.TrimPrefix(from, "quoted "), strings.TrimPrefix(to, "quoted ")
		}
		token := rejectedNumber(from, to)
		if token == "" {
			return nil
		}
		sample = reflect.New(numbers[from]).Interface()
		if json.Unmarshal([]byte(token), sample) != nil {
			return nil
		}
		reader = reflect.New(numbers[to]).Interface()
		if quoted {
			// Only fixed primitive types from numbers enter the type cache.
			envelope := func(t reflect.Type) reflect.Value {
				return reflect.New(reflect.StructOf([]reflect.StructField{{Name: "Value", Type: t, Tag: `json:"value,string"`}}))
			}
			old := envelope(numbers[from])
			old.Elem().Field(0).Set(reflect.ValueOf(sample).Elem())
			raw, err := json.Marshal(old.Interface())
			if err != nil || json.Unmarshal(raw, envelope(numbers[to]).Interface()) == nil {
				return nil
			}
			payload, err := json.Marshal(map[string]string{key: token})
			if err != nil {
				return nil
			}
			return &Witness{Payload: string(payload), Outcome: "incompatible_type", Direction: direction}
		}
	}
	value, err := json.Marshal(sample)
	if err != nil || json.Unmarshal(value, reader) == nil {
		return nil
	}
	payload, err := json.Marshal(map[string]any{key: sample})
	if err != nil {
		return nil
	}
	return &Witness{Payload: string(payload), Outcome: "incompatible_type", Direction: direction}
}

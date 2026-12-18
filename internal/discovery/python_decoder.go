package discovery

import (
	"maps"
	"strings"

	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// EnumDecoder is a model definition, never evidence of a request. All
// coordinates refer to the same file at the base commit.
type EnumDecoder struct {
	File      string `json:"file"`
	Model     string `json:"model"`
	ModelLine int    `json:"model_line"`
	Field     string `json:"field"`
	FieldLine int    `json:"field_line"`
	Enum      string `json:"enum"`
	EnumLine  int    `json:"enum_line"`
}

type pyStringEnum struct {
	line   int
	values map[string]bool
}

// Only consider literal declarations. A custom _missing_ method, a
// dynamically computed value or an inherited implementation can all
// change how an enum handles an unexpected string.
func literalStringEnums(src string) map[string]*pyStringEnum {
	out := map[string]*pyStringEnum{}
	imported := map[string]bool{}
	var current *pyStringEnum
	pythonStatements(src, func(ts []jsToken, indent int) {
		if indent == 0 {
			current = nil
			if startsTokens(ts, "from", "enum", "import") {
				for _, part := range pySplitTopLevel(ts[3:], ",") {
					if len(part) == 1 && (startsTokens(part, "Enum") || startsTokens(part, "StrEnum")) {
						imported[part[0].value] = true
					}
				}
				return
			}
			if len(ts) < 6 || !startsTokens(ts, "class") || ts[1].literal || !jsName.MatchString(ts[1].value) {
				return
			}
			name := ts[1].value
			if _, seen := out[name]; seen {
				out[name] = nil
				return
			}
			out[name] = nil
			if len(ts) == 8 && startsTokens(ts[2:], "(", "str", ",", "Enum", ")", ":") && imported["Enum"] ||
				len(ts) == 6 && startsTokens(ts[2:], "(", "StrEnum", ")", ":") && imported["StrEnum"] {
				current = &pyStringEnum{ts[1].line, map[string]bool{}}
				out[name] = current
			}
			return
		}
		if current == nil || len(ts) == 1 && (ts[0].skipped || ts[0].literal) {
			return
		}
		if len(ts) != 3 || ts[0].literal || !jsName.MatchString(ts[0].value) || strings.HasPrefix(ts[0].value, "_") ||
			!startsTokens(ts[1:], "=") || !ts[2].literal || strings.Contains(ts[2].value, "\\") {
			current.values = nil
			current = nil
			return
		}
		current.values[ts[2].value] = true
	})
	return out
}

// PythonEnumDecoders requires the response model name, complete wire path
// (including array steps) and exact old set of string values. Only follow
// types in this module. A model in an SDK can be completely unused.
func PythonEnumDecoders(file, src string, targets []openapi.ResponseEnum) map[int]EnumDecoder {
	enums := literalStringEnums(src)
	var models pythonModels
	models.readFile(file, src)
	out := map[int]EnumDecoder{}
	for i, target := range targets {
		ref := pyModelRef{module: pyLocalModule(file), name: target.Model}
		var line, first int
		for _, step := range strings.Split(target.Field, ".") {
			def := models.lookup(ref)
			if def == nil || !def.directBaseModel || def.tainted || def.ambiguous {
				line = 0
				break
			}
			if first == 0 {
				first = def.line
			}
			ref, line = decoderField(def, step)
			if line == 0 {
				break
			}
		}
		e := enums[ref.name]
		if line != 0 && e != nil && len(target.Values) > 0 && maps.Equal(e.values, target.Values) {
			out[i] = EnumDecoder{file, target.Model, first, target.Field, line, ref.name, e.line}
		}
	}
	return out
}

func decoderField(def *pyModelDef, step string) (pyModelRef, int) {
	key, array := strings.CutSuffix(step, "[]")
	var next pyModelRef
	var line int
	for _, f := range def.fields {
		if f.excluded || f.wireName != key {
			continue
		}
		if line != 0 || f.decoderUnknown {
			return pyModelRef{}, 0
		}
		t := f.typ
		if array {
			if t == nil || t.kind != "array" {
				return pyModelRef{}, 0
			}
			t = t.items
		}
		if t == nil || t.kind != "ref" || t.ref.module != def.module {
			return pyModelRef{}, 0
		}
		line, next = f.line, t.ref
	}
	return next, line
}

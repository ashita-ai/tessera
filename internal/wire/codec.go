package wire

import (
	"cmp"
	"go/ast"
	"slices"
)

// CodecMethod identifies an opaque part of a tagged model's JSON behavior.
// Report only physical coordinates, never the method source. A changed
// implementation warrants inspection even if the declaration is identical.
type CodecMethod struct {
	Method    string `json:"method"`
	Base      string `json:"base,omitempty"`
	Target    string `json:"target,omitempty"`
	Changed   bool   `json:"changed"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
	TargetEnd int    `json:"-"`
}

// CodecReceiver identifies potential JSON or text methods without requiring
// type checking. The receiver name may refer to a package-local alias.
func CodecReceiver(d *ast.FuncDecl) string {
	if d.Recv != nil && len(d.Recv.List) == 1 {
		switch d.Name.Name {
		case "MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText", "MarshalJSONTo", "UnmarshalJSONFrom":
			return localName(d.Recv.List[0].Type)
		}
	}
	return ""
}

// A method on a local alias belongs to the original type. Resolve after
// collecting all files so declaration order cannot affect the result.
func (p *sourcePackage) recordCodecs(methods []*ast.FuncDecl) {
	if len(methods) == 0 {
		return
	}
	p.codecs = map[string][]*ast.FuncDecl{}
	for _, method := range methods {
		name := localName(method.Recv.List[0].Type)
		seen := map[string]bool{}
		for name != "" && !seen[name] {
			seen[name] = true
			if p.problems[name] == "" {
				p.problems[name] = customCodec
			}
			t := p.types[name]
			if t == nil || !t.Assign.IsValid() {
				p.codecs[name] = append(p.codecs[name], method)
				break
			}
			name = localName(t.Type)
		}
	}
}

type codecVersion struct {
	location     string
	end          int
	declarations []string
}

func (p *sourcePackage) codecVersions(name string) map[string]codecVersion {
	if len(p.codecs[name]) == 0 {
		return nil
	}
	out := map[string]codecVersion{}
	for _, method := range p.codecs[name] {
		key := method.Name.Name
		v := out[key]
		v.declarations = append(v.declarations, declaration(method))
		if len(v.declarations) == 1 {
			v.location = p.location(method)
			v.end = p.files.PositionFor(method.End(), false).Line
		} else {
			// Multiple build variants can declare the same method.
			v.location, v.end = "", 0
		}
		out[key] = v
	}
	return out
}

// Changed methods come first so a short review can lead with the edit.
func compareCodecs(old, next *sourcePackage, name string) []CodecMethod {
	a, b := old.codecVersions(name), next.codecVersions(name)
	if len(a)+len(b) == 0 {
		return nil
	}
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []CodecMethod
	for k := range keys {
		x, y := a[k], b[k]
		slices.Sort(x.declarations)
		slices.Sort(y.declarations)
		out = append(out, CodecMethod{Method: k, Base: x.location, Target: y.location, TargetEnd: y.end,
			Changed:   !slices.Equal(x.declarations, y.declarations),
			Ambiguous: len(x.declarations) > 1 || len(y.declarations) > 1})
	}
	slices.SortFunc(out, func(a, b CodecMethod) int {
		if a.Changed != b.Changed {
			if a.Changed {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Method, b.Method)
	})
	return out
}

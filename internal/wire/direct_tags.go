package wire

import (
	"go/ast"
	"strings"
)

// RemovedTag is declaration evidence only. An embedded field or custom
// method can still provide the same JSON key.
type RemovedTag struct {
	Embedded *EmbeddedTag `json:"embedded,omitempty"`
	Key      string       `json:"key"`
	Symbol   string       `json:"symbol"`
	Base     string       `json:"base"`
}

// Compare only direct declarations when a complete wire comparison is
// impossible. Suppress ambiguous keys and matches by default Go field name.
func removedTags(old, next *sourcePackage, name string) []RemovedTag {
	before, a := ast.Unparen(old.types[name].Type).(*ast.StructType)
	after, b := ast.Unparen(next.types[name].Type).(*ast.StructType)
	if !a || !b || old.problems[name] == duplicateType || next.problems[name] == duplicateType {
		return nil
	}
	counts := map[string]int{}
	var tags []RemovedTag
	for _, st := range []*ast.StructType{before, after} {
		for _, f := range st.Fields.List {
			tag, _ := jsonTag(f)
			if tag == "-" {
				continue
			}
			key, _, _ := strings.Cut(tag, ",")
			explicit := validName(key)
			if len(f.Names) == 0 && explicit {
				counts[foldKey(key)]++
			}
			for _, id := range f.Names {
				if !id.IsExported() {
					continue
				}
				if !explicit {
					counts[foldKey(id.Name)]++
					continue
				}
				counts[foldKey(key)]++
				if st == before {
					tags = append(tags, RemovedTag{Key: key, Symbol: name + "." + id.Name, Base: old.location(id)})
				}
			}
		}
	}
	var lost []RemovedTag
	for _, tag := range tags {
		if counts[foldKey(tag.Key)] == 1 {
			lost = append(lost, tag)
		}
	}
	return lost
}

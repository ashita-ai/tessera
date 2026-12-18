package wire

import (
	"strings"
	"testing"
)

func TestEmbeddedTagDeclaration(t *testing.T) {
	before := map[string][]byte{"book.go": []byte("package catalog\ntype Book struct { Title string `json:\"title\"` }")}
	const imported = "package details\ntype Data struct { Label string `json:\"title\"` }"
	const aliased = "package catalog\nimport d \"example.test/store/details\"\ntype Book struct {\n *d.Data\n}"
	for name, tc := range map[string]struct {
		book, data string
		match      bool
	}{
		"aliased pointer":   {aliased, imported, true},
		"default qualifier": {strings.NewReplacer("import d ", "import ", "*d.Data", "details.Data").Replace(aliased), imported, true},
		"wrong qualifier":   {strings.Replace(aliased, "*d.Data", "x.Data", 1), imported, false},
		"named nesting":     {strings.Replace(aliased, "*d.Data", "d.Data `json:\"data\"`", 1), imported, false},
		"ignored":           {strings.Replace(aliased, "*d.Data", "d.Data `json:\"-\"`", 1), imported, false},
		"competing embed":   {strings.Replace(aliased, "*d.Data", "d.Other\n d.Data", 1), imported, false},
		"folded ambiguity":  {aliased, strings.Replace(imported, "Label string", "TITLE string; Label string", 1), false},
		"implicit":          {aliased, "package details\ntype Data struct { Title string }", false},
		"duplicate":         {aliased, imported + "\ntype Data struct{}", false},
		"custom codec":      {aliased, imported + "\nfunc (Data) MarshalJSON() ([]byte,error){return nil,nil}", false},
		"invalid":           {aliased, imported + "\nfunc broken(", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := Compare(before, map[string][]byte{"book.go": []byte(tc.book)})
			if len(r.Issues) != 1 || len(r.Issues[0].RemovedTags) != 1 {
				t.Fatalf("issues %+v", r)
			}
			issue := &r.Issues[0]
			issue.LinkEmbeddedTags(map[string][]byte{"details/fields.go": []byte(tc.data)})
			e := issue.RemovedTags[0].Embedded
			if (e != nil) != tc.match || e != nil && (e.Declaration != "details/fields.go:2" || e.Embedding != "book.go:4" || e.Symbol != "details.Data.Label") {
				t.Fatalf("tag %+v", e)
			}
		})
	}
}

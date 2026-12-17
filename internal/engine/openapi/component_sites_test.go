package openapi

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const componentFixture = `openapi: 3.1.0
info: {title: Items, version: "1"}
paths:
  /items:
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/Order'}
      responses:
        "204": {description: ok}
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {type: string}
              example: {$ref: '#/components/schemas/Item'}
      x-copy: {$ref: '#/components/schemas/Item'}
components:
  schemas:
    Order:
      type: array
      items: {$ref: '#/components/schemas/Item'}
    Item:
      type: object
      properties:
        example: {$ref: '#/components/schemas/Tag'}
        parent: {$ref: '#/components/schemas/Order'}
    Tag: {type: string}
`

func TestComponentCoordinates(t *testing.T) {
	const file = "api.yaml"
	var b ComponentBuilder
	if !reflect.DeepEqual(b.AddDocument(file, componentFixture), OperationSites(componentFixture)) {
		t.Fatal("operation sites changed")
	}
	idx := b.Index()
	for _, tc := range []struct {
		line, start, end int
		lines            []int
	}{
		{24, 23, 25, []int{9}}, {26, 26, 30, []int{9, 25}}, {30, 26, 30, []int{9, 25}}, {31, 31, 31, []int{9, 25, 29}},
	} {
		got := idx.Uses(file, tc.line)[file]
		want := map[string]ComponentUse{"POST /items": {Start: tc.start, End: tc.end, Lines: tc.lines}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("line %d: %v", tc.line, got)
		}
	}
	for _, line := range []int{0, 1, 9, 19, 20, 21, 22, 32} {
		if got := idx.Uses(file, line); len(got) > 0 {
			t.Fatalf("line %d: %v", line, got)
		}
	}
	for _, raw := range []string{
		componentFixture + "    Item: {}\n",
		strings.Replace(componentFixture, "    Order:", "    Order:\n      $id: elsewhere", 1),
		"$self: https://example.org\n" + componentFixture,
		strings.Replace(componentFixture, "items: {$ref:", "default: {$ref:", 1),
		componentFixture + "---\n{}\n",
	} {
		var blocked ComponentBuilder
		blocked.AddDocument(file, raw)
		if got := blocked.Index().Uses(file, 31); len(got) > 0 {
			t.Fatal(got)
		}
	}
}

func TestSiblingComponentSources(t *testing.T) {
	const fragment = `components:
  schemas:
    User: {type: string}
    Users:
      type: array
      items: {$ref: '#/components/schemas/User'}
`
	const file = "svc/shared.yaml"
	for _, ref := range []string{"shared.yaml", "./shared.yaml", "../shared.yaml", "sub/shared.yaml", "https://example.org/shared.yaml", "././shared.yaml"} {
		var b ComponentBuilder
		for _, dir := range []string{"other/", "svc/"} {
			b.AddDocument(dir+"api.yaml", strings.ReplaceAll(componentFixture, "#/components/schemas/Item", ref+"#/components/schemas/Users"))
		}
		b.AddFragment(file, fragment)
		idx := b.Index()
		invalid := ref != "shared.yaml" && ref != "./shared.yaml"
		for _, line := range []int{0, 3, 4, 8} {
			hits := idx.Uses(file, line)
			if invalid || line == 8 {
				if len(hits) != 0 {
					t.Fatal(ref, line, hits)
				}
				continue
			}
			got := hits["svc/api.yaml"]["POST /items"]
			if len(hits) != 1 || len(hits["svc/api.yaml"]) != 1 || !slices.Equal(got.Lines, []int{9, 25}) || (line == 3) != slices.Equal(got.SiblingLines, []int{6}) {
				t.Fatal(line, hits)
			}
		}
		if got := idx.Uses("other/shared.yaml", 3); len(got) > 0 {
			t.Fatal("absent sibling", got)
		}
	}
}

// Generate forward references, fan-in, cycles and unrelated nodes. Compare
// each reverse lookup with an independent forward reachability check.
func FuzzComponentLocations(f *testing.F) {
	f.Add([]byte{1, 2, 0, 1, 3, 0})
	f.Add([]byte{255, 255, 3, 0, 5, 2, 4, 6, 7, 6})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(12, len(data)/2)
		if n == 0 {
			return
		}
		var raw strings.Builder
		raw.WriteString("paths:\n  /x:\n    get:\n      requestBody:\n        content: {application/json: {schema: {$ref: '#/components/schemas/R0'}}}\ncomponents:\n  schemas:\n")
		for i := range n {
			fmt.Fprintf(&raw, "    R%d:\n      properties: {a: {$ref: '#/components/schemas/R%d'}, b: {$ref: '#/components/schemas/R%d'}}\n", i, int(data[2*i])%n, int(data[2*i+1])%n)
		}
		seen := map[int]bool{}
		var visit func(int)
		visit = func(i int) {
			if seen[i] {
				return
			}
			seen[i] = true
			visit(int(data[2*i]) % n)
			visit(int(data[2*i+1]) % n)
		}
		visit(0)
		var b ComponentBuilder
		b.AddDocument("x.yaml", raw.String())
		idx := b.Index()
		for i := range n {
			use, ok := idx.Uses("x.yaml", 8+i*2)["x.yaml"]["GET /x"]
			if ok != seen[i] || ok && (len(use.Lines) == 0 || use.Lines[0] != 5 || len(use.Lines) > n) {
				t.Fatal(i, use, seen)
			}
		}
	})
}

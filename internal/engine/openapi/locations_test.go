package openapi

import (
	"reflect"
	"testing"
)

func TestOperationSitesRetainDuplicatePathsAndMethods(t *testing.T) {
	sites := OperationSites(`openapi: 3.0.3
paths:
  /item:
    delete:
      responses:
        "503": {}
        "2XX": {}
        private: {}
    get: {}
  /item:
    delete: {responses: {204: {}}}
    delete: {responses: {default: {}}}
  /other: &alias
    get: {}
  /reference: *alias
`)
	want := []OperationSite{
		{3, 4, 8, []string{"2XX", "503"}},
		{10, 11, 11, []string{"204"}},
		{10, 12, 12, []string{"default"}},
	}
	if !reflect.DeepEqual(sites["DELETE /item"], want) || len(sites) != 3 {
		t.Fatalf("%+v", sites)
	}
	if got := sites["GET /item"]; len(got) != 2 || got[0].MethodLine != 9 || got[1].PathLine != 10 || got[1].MethodLine != 0 {
		t.Fatalf("omitted method lost: %+v", got)
	}
}

func TestOperationSitesJSONAndMalformed(t *testing.T) {
	sites := OperationSites(`{"paths":{
 "/item":{"get":{"responses":{"200":{}}}},
 "/item":{"get":{}}
 }}`)
	if got := sites["GET /item"]; len(got) != 2 || got[0].PathLine != 2 || got[1].PathLine != 3 {
		t.Fatal(sites)
	}
	for _, raw := range []string{"paths: []", "paths: {", "paths: {/a: {get: {}}}\n---\nx: 1", "paths: {self: &self {obj: *self}}"} {
		if got := OperationSites(raw); len(got) != 0 {
			t.Fatalf("unexpected evidence: %v", got)
		}
	}
}

func TestOperationSitesRetainRepeatedPathsSections(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
	}{
		{"YAML", `openapi: 3.0.3
info: {title: Shop, version: "1"}
paths:
  /orders:
    get: {responses: {"200": {description: OK}}}
x-example: {paths: {/ignored: {get: {}}}}
paths:
  /orders:
    get: {responses: {"404": {description: Missing}}}
`},
		{"JSON", `{"openapi":"3.0.3",
"info":{"title":"Shop","version":"1"},
"paths":{
  "/orders":{
    "get":{"responses":{"200":{"description":"OK"}}}}},
"x-example":{"paths":{"/ignored":{"get":{}}}},
"paths":{
  "/orders":{
    "get":{"responses":{"404":{"description":"Missing"}}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New().Parse(tc.raw); err == nil {
				t.Fatal("duplicate paths must still fail contract validation")
			}
			want := map[string][]OperationSite{"GET /orders": {
				{4, 5, 5, []string{"200"}},
				{8, 9, 9, []string{"404"}},
			}}
			if got := OperationSites(tc.raw); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

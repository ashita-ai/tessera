package wireuse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func fixture(src map[string]string) fstest.MapFS {
	files := make(fstest.MapFS)
	for name, data := range src {
		files[name] = &fstest.MapFile{Data: []byte(data)}
	}
	return files
}

func TestFindLinkedFields(t *testing.T) {
	tree := fixture(map[string]string{
		"schema/go.mod": "module local.test/msg",
		"schema/v1/msg.go": `package records
type Job struct{ Label string }
func New()Job{return Job{Label:"sample"}}
`,
		"worker/go.mod": "module app\nreplace local.test/msg => ../schema\n",
		"worker/process.go": `package worker
import (
  payload "local.test/msg/v1"
  codec "encoding/json"
)
//line fake/path.go:310
func run(data []byte, w Writer) {
  var item payload.Job
  codec.Unmarshal(data,&item)
  print(item.Label)
  codec.NewEncoder(w).Encode(item)
}
func other(item struct{Label string}){ print(item.Label) }
func shadow(payload Client){ print(payload.Job.Label) }
`,
		"worker/out.go": `package worker
import "local.test/msg/v1"
import "encoding/json"
func emit(j *records.Job) {
  _ = json.Marshal(j)
  _ = json.NewDecoder(nil).Decode(j)
  print(j.Label)
}`,
		"worker/out_test.go": `package worker
import "local.test/msg/v1"
var a = records.Job{Label:"sample"}`,
		"unrelated/go.mod": "module independent",
		"unrelated/test.go": `package independent
import payload "local.test/msg/v1"
func other(s *payload.Job){ print(s.Label) }`,
	})
	field := Field{"schema/v1", "records", "Job", "Label"}
	got, err := Find(t.Context(), tree, []Field{field})
	if err != nil {
		t.Fatal(err)
	}
	want := []Use{
		{"JSON encode", "worker/out.go:5", "emit", ""}, {"JSON decode", "worker/out.go:6", "emit", ""},
		{"JSON decode", "worker/process.go:9", "run", ""}, {"JSON encode", "worker/process.go:11", "run", ""},
		{"Field initializer", "schema/v1/msg.go:3", "New", ""}, {"Field access", "worker/out.go:7", "emit", ""},
		{"Field access", "worker/process.go:10", "run", ""},
	}
	if !slices.Equal(got[field], want) {
		t.Fatalf("found %+v, want %+v", got[field], want)
	}
}

func TestFindLimitsAndCancellation(t *testing.T) {
	field := Field{".", "service", "Event", "Total"}
	var b strings.Builder
	b.WriteString("package service\nimport \"encoding/json\"\nfunc run(v Event){\n")
	for i := 0; i < 60; i++ {
		fmt.Fprintln(&b, "print(v.Total)")
	}
	b.WriteString("json.Marshal(v)\n}")
	tree := fixture(map[string]string{"service.go": b.String()})
	got, err := Find(t.Context(), tree, []Field{field})
	if err != nil || len(got[field]) != limit || got[field][0].Kind != "JSON encode" {
		t.Fatalf("unbounded or missed codec evidence: %v %v", err, got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Find(ctx, tree, []Field{field}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
}

func TestHelperAndShadowedTypes(t *testing.T) {
	tree := fixture(map[string]string{
		"service/model.go": "package api\ntype Query struct{ ID int }\ntype Filter struct{ Label string }",
		"service/wrappers.go": `package api
import j "encoding/json"
func read(r Reader, out any)error { return j.NewDecoder(r).Decode(out) }
func skip(out any){out = nil; j.Marshal(out)}
func closure(out any){go func(){j.Marshal(out)}()}
func pretend(out any) {}
`,
		"service/handler.go": `package api
type Body struct{ Filters Filter }
func (h *Server) List() {
 var q Query
 read(nil,&q)
 skip(q)
 pretend(q)
 closure(q)
 {read:=func(any,any){};read(nil,&q)}
}
func alternate(){
 type Query struct{ ID int }
 var v Query
 print(v.ID)
 read(nil,&v)
}
`,
		"client/main.go": "package client\nfunc read(v any){}\nfunc print(v Query){read(v)}",
	})
	q := Field{"service", "api", "Query", "ID"}
	f := Field{"service", "api", "Filter", "Label"}
	got, err := Find(t.Context(), tree, []Field{q, f})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got[q], []Use{{"JSON decode", "service/handler.go:5", "Server.List", "service/wrappers.go:3"}}) ||
		!slices.Equal(got[f], []Use{{"Type reference", "service/handler.go:2", "Body", ""}}) {
		t.Fatalf("wrong forwarding evidence: %+v", got)
	}
}

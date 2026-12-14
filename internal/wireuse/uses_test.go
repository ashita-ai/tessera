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
		{Kind: "JSON encode", Location: "worker/out.go:5", Symbol: "emit"}, {Kind: "JSON decode", Location: "worker/out.go:6", Symbol: "emit"},
		{Kind: "JSON decode", Location: "worker/process.go:9", Symbol: "run"}, {Kind: "JSON encode", Location: "worker/process.go:11", Symbol: "run"},
		{Kind: "Field initializer", Location: "schema/v1/msg.go:3", Symbol: "New"}, {Kind: "Field access", Location: "worker/out.go:7", Symbol: "emit"},
		{Kind: "Field access", Location: "worker/process.go:10", Symbol: "run"},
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
	if !slices.Equal(got[q], []Use{{Kind: "JSON decode", Location: "service/handler.go:5", Symbol: "Server.List", Helper: "service/wrappers.go:3"}}) ||
		!slices.Equal(got[f], []Use{{Kind: "Type reference", Location: "service/handler.go:2", Symbol: "Body"}}) {
		t.Fatalf("wrong forwarding evidence: %+v", got)
	}
}

func TestCollectionReferencesAndIndexing(t *testing.T) {
	tree := fixture(map[string]string{
		"go.mod":          "module example.org/app",
		"events/model.go": "package events; type Record struct { ID string }",
		"service/client.go": `package service
import e "example.org/app/events"
import "encoding/json"
func consume(data []byte, fixed *[2]*e.Record, byID map[string]e.Record) {
	var batch []e.Record
	json.Unmarshal(data, &batch)
	json.Marshal(fixed)
	json.Marshal(byID)
	print(batch[0].ID)
	entry := byID["key"]
	print(entry.ID)
	print(fixed[1].ID)
	json.Unmarshal(data, fixed[1])
}
func nested(matrix map[string][]*e.Record) {
	print(matrix["key"][0].ID)
	json.NewEncoder(nil).Encode(matrix)
}`,
	})
	field := Field{"events", "events", "Record", "ID"}
	got, err := Find(t.Context(), tree, []Field{field})
	want := []Use{
		{Kind: "JSON decode", Location: "service/client.go:6", Symbol: "consume"},
		{Kind: "JSON encode", Location: "service/client.go:7", Symbol: "consume"},
		{Kind: "JSON encode", Location: "service/client.go:8", Symbol: "consume"},
		{Kind: "JSON decode", Location: "service/client.go:13", Symbol: "consume"},
		{Kind: "JSON encode", Location: "service/client.go:17", Symbol: "nested"},
		{Kind: "Field access", Location: "service/client.go:9", Symbol: "consume"},
		{Kind: "Field access", Location: "service/client.go:11", Symbol: "consume"},
		{Kind: "Field access", Location: "service/client.go:12", Symbol: "consume"},
		{Kind: "Field access", Location: "service/client.go:16", Symbol: "nested"},
	}
	if err != nil || !slices.Equal(got[field], want) {
		t.Fatalf("collection references: got %+v, %v, want %+v", got, err, want)
	}
}

func TestContainerAndElementAreDistinct(t *testing.T) {
	tree := fixture(map[string]string{"model.go": `package records
import "encoding/json"
type Record struct { ID string }
func wrong(batch []Record, byID map[string]Record, nested [][]Record) {
	print(batch.ID, byID.ID, nested[0].ID)
	json.Unmarshal(nil, batch)
	json.Unmarshal(nil, byID["key"])
	json.Marshal(batch[0][0])
	json.Marshal(map[Record]int{})
	const ID = "example"
	_ = map[string]Record{ID:{}}
}
func (r *Record) Decode(out any) { json.Unmarshal(nil, out) }
func unrelated(r *Record) { r.Decode(nil) }`})
	field := Field{".", "records", "Record", "ID"}
	got, err := Find(t.Context(), tree, []Field{field})
	if err != nil || len(got[field]) == 0 {
		t.Fatalf("missing type references: %+v, %v", got, err)
	}
	for _, u := range got[field] {
		if u.Kind != "Type reference" {
			t.Fatalf("misattributed container, key, or receiver: %+v", u)
		}
	}
}

func TestBatchForwarding(t *testing.T) {
	tree := fixture(map[string]string{"helpers.go": `package records
import "encoding/json"
func read(dst any){ json.Unmarshal(nil,dst) }
type Reader struct{}
func (*Reader) read(dst any){ json.Unmarshal(nil,dst) }
func run(reader *Reader, batch []Item) {
	read(&batch)
	read(batch)
	reader.read(&batch)
	(*Reader).read(reader,&batch)
}`})
	field := Field{".", "records", "Item", "ID"}
	got, err := Find(t.Context(), tree, []Field{field})
	if err != nil || !slices.Equal(got[field], []Use{{Kind: "JSON decode", Location: "helpers.go:7", Symbol: "run", Helper: "helpers.go:3"}}) {
		t.Fatalf("wrong forwarding: %+v %v", got, err)
	}
}

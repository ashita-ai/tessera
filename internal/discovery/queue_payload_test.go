package discovery

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"testing/fstest"
)

func TestQueueRecordNeedsExactBytesAndType(t *testing.T) {
	const source = `package main
import (
	wire "example.org/store/v1"
	codec "google.golang.org/protobuf/proto"
	pub "github.com/segmentio/kafka-go"
)
//line foreign.go:420
func publish(evt *wire.Payment){
	data,err:=codec.Marshal(evt)
	if err!=nil{return}
	_ = pub.Message{Topic:"payment",Value:data}
}`
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"physical lines", "", "", true},
		{"wrong codec", "google.golang.org/protobuf/proto", "encoding/json", false},
		{"fake broker", "github.com/segmentio/kafka-go", "example.org/kafka-go", false},
		{"message key", "Value:data", "Key:data,Value:nil", false},
		{"reassigned", "_ = pub", "data=nil; _ = pub", false},
		{"aliased", "_ = pub", "_ = &data; _ = pub", false},
		{"encoded twice", "_ = pub", "_ = data; _ = pub", false},
		{"wrong object", "_ = pub", "data:=make([]byte,0); _ = pub", false},
		{"wrong result", "data,err:=", "err,data:=", false},
		{"transformed", "Value:data", "Value:append(data,1)", false},
		{"shadowed codec", "data,err", "codec:=other; data,err", false},
		{"shadowed broker", "data,err", "pub:=other; data,err", false},
		{"unknown param", "evt *wire.Payment", "evt any", false},
		{"unsent inner closure", "_ = pub.Message{Topic:\"payment\",Value:data}", "_ = func(){_ = pub.Message{Topic:\"payment\",Value:data}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, "send.go", strings.Replace(source, tc.from, tc.to, 1), 0)
			if err != nil {
				t.Fatal(err)
			}
			got := goQueueEncodings(set, file, "send.go")
			if (len(got) > 0) != tc.want {
				t.Fatalf("encodings=%v", got)
			}
			for _, p := range got {
				if p.Parameter != "send.go:8" || p.Encode != "send.go:9" || p.Value != "send.go:11" || p.Message != "Payment" {
					t.Fatal(p)
				}
			}
		})
	}
}

func TestQueueSchemaNeedsUniqueGoPackageAndMessage(t *testing.T) {
	const source = `syntax = "proto3";
package shop;
option go_package = "example.org/shop/billing";
message Payment {
  string id = 1;
}`
	for _, tc := range []struct {
		name, other string
		want        bool
	}{
		{"single", "", true},
		{"other message", strings.Replace(source, "Payment", "Invoice", 1), true},
		{"other package", strings.Replace(source, "shop/billing", "other/billing", 1), true},
		{"same name elsewhere", source, false},
		{"relative suffix", strings.Replace(source, "example.org/", "", 1), false},
		{"incomplete parse", source + "message Fail {", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &QueuePayload{Message: "Payment", goPackage: "example.org/shop/billing"}
			res := AutoDetectResult{protoPaths: []string{"a.proto"}, queuePayloads: map[string]map[string]*QueuePayload{"checkout": {"TOPIC order": p}}}
			tree := fstest.MapFS{"a.proto": {Data: []byte(source)}}
			if tc.other != "" {
				res.protoPaths = append(res.protoPaths, "b.proto")
				tree["b.proto"] = &fstest.MapFile{Data: []byte(tc.other)}
			}
			res.queueSchemas(tree)
			if (p.Schema != nil) != tc.want {
				t.Fatalf("schema=%+v", p.Schema)
			}
			if tc.want && (p.Schema.Name != "shop.Payment" || p.Schema.Start != 4 || p.Schema.End != 6 || len(p.Schema.Fields) != 1 || p.Schema.Fields[0].Line != 5) {
				t.Fatal(p.Schema)
			}
		})
	}
}

func TestQueueMultiplePublisherSitesKeepRouteWithoutPayload(t *testing.T) {
	for _, order := range []bool{false, true} {
		first := queueEvent{role: "producer", broker: "kafka", service: "shop", kind: "topic", name: "events", location: "a.go:4", tier: 1}
		second := first
		second.location = "b.go:5"
		if order {
			first.payload = &QueuePayload{Message: "Order"}
		} else {
			second.payload = &QueuePayload{Message: "Order"}
		}
		idx := newQueueContractIndex(nil)
		idx.add(first)
		idx.add(second)
		var res AutoDetectResult
		sig := &codeSignals{routes: map[string]bool{}, locations: map[string]string{}}
		idx.resolve(map[string]*codeSignals{"shop": sig}, &res, nil)
		if !sig.routes["TOPIC events"] || res.QueuePayload("shop", "TOPIC events") != nil {
			t.Fatal("ambiguous publisher evidence")
		}
	}
}

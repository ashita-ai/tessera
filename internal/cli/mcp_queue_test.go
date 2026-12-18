package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestQueuePayloadFollowsValueAndSchema(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/payments/go.mod", "module example.org/payments\n\ngo 1.24\n")
	p.write("services/payments/main.go", `package main
import (
	k "github.com/IBM/sarama"
	wire "example.org/shop/gen/billing"
	codec "google.golang.org/protobuf/proto"
)
func send(order *wire.Payment) {
	data,err:=codec.Marshal(order)
	if err!=nil{return}
	_ = k.ProducerMessage{
		Topic:"payment.sent",
		Value:k.ByteEncoder(data),
	}
}
`)
	p.write("pb/payment.proto", `syntax="proto3";
package shop;
option go_package="gen/billing;billing";
message Payment {
	string order_id=1;
	string invoice=7;
}
message Batch { Payment last=1; }
`)
	p.write("services/audit/tessera.yaml", "service: audit\nconsumes_topics: [kafka:payment.sent]\n")
	p.write("services/refunds/tessera.yaml", "service: refunds\nconsumes_topics: [kafka:payment.refunded]\n")
	p.save()
	const pre = `{"name":"tessera_preflight","arguments":`
	const plan = `{"name":"tessera_plan","arguments":{"operation":"TOPIC payment.sent","service":"payments","change":"change_operation"}}`
	replies := localSession(t, p.dir, []string{
		pre + `{"file":"services/payments/main.go","line":8}}`,
		pre + `{"file":"services/payments/main.go","line":12}}`,
		pre + `{"file":"pb/payment.proto","line":6}}`,
		pre + `{"file":"pb/payment.proto","line":8}}`,
		plan,
	})
	for i, r := range replies[:4] {
		var out localreview.PreflightReport
		if r.Result.Failed || json.Unmarshal(r.Result.Structured, &out) != nil || out.Impact == nil {
			t.Fatal(r)
		}
		if i == 3 {
			if len(out.Impact.Results) != 0 {
				t.Fatal("unrelated message", r)
			}
			continue
		}
		if len(out.Impact.Results) != 1 {
			t.Fatal(i, string(r.Result.Structured))
		}
		h := out.Impact.Results[0]
		v := h.Payload
		if h.Contract != "source_only" || h.Operation != "TOPIC payment.sent" || len(h.Calls) != 1 || h.Calls[0].Consumer != "audit" || v == nil || v.Codec != "protobuf" || v.Message != "Payment" || v.Encode != "services/payments/main.go:8" || v.Value != "services/payments/main.go:12" || v.Schema == nil || v.Schema.Name != "shop.Payment" || v.Schema.Start != 4 || v.Schema.End != 7 {
			t.Fatal(i, string(r.Result.Structured))
		}
		if i == 2 && (h.PayloadField == nil || h.PayloadField.Name != "invoice" || h.PayloadField.Number != 7) {
			t.Fatal(string(r.Result.Structured))
		}
		if i != 2 && h.PayloadField != nil {
			t.Fatal("field leaked into another result")
		}
	}
	var out localreview.ChangePlan
	result := replies[4].Result
	if result.Failed || json.Unmarshal(result.Structured, &out) != nil || out.Target == nil || out.Target.Payload == nil || !strings.Contains(out.Target.Check, "retained") || strings.Contains(string(result.Structured), "example.org") {
		t.Fatal(string(result.Structured))
	}
}

func TestQueuePayloadWatchAndReviewAgreeOnBaseline(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/payments/go.mod", "module example.org/payments\n\ngo 1.24\n")
	p.write("services/payments/main.go", `package main
import (
	k "github.com/twmb/franz-go/pkg/kgo"
	wire "example.org/vendorapi/billing"
	"google.golang.org/protobuf/proto"
)
func send(order *wire.Payment) {
	data,_:=proto.Marshal(order)
	_ = k.Record{Topic:"payment.sent",Value:data}
}
func refund(order *wire.Refund) {
	data,_:=proto.Marshal(order)
	_ = k.Record{Topic:"payment.refunded",Value:data}
}
`)
	const schema = `syntax="proto3";
package shop;
option go_package="example.org/vendorapi/billing";
message Payment { string order_id=1; }
message Refund { string order_id=1; }
`
	p.write("pb/payment.proto", schema)
	p.write("services/audit/tessera.yaml", "service: audit\nconsumes_topics: [kafka:payment.sent]\n")
	p.write("services/control/tessera.yaml", "service: control\nconsumes_topics: [kafka:payment.refunded]\n")
	base := p.save()
	p.write("pb/payment.proto", strings.Replace(schema, "order_id=1", "order_id=2", 1))
	p.write("services/audit/tessera.yaml", "service: audit\nconsumes_topics: [kafka:other]\n")
	head := p.save()
	p.write("pb/payment.proto", schema)
	const watch = `{"name":"tessera_watch","arguments":{"service":"payments","operation":"TOPIC payment.sent","control_operation":"TOPIC payment.refunded"}}`
	replies := localSession(t, p.dir, []string{watch, `{"name":"tessera_review","arguments":{}}`}, "--head", head)
	var report localreview.AgentWatchReport
	result := replies[0].Result
	if result.Failed || json.Unmarshal(result.Structured, &report) != nil || report.BaseCommit != base || report.HeadCommit != head || report.Target.Signal != "source_hint" || report.Control == nil || report.Control.Signal != "none" || !strings.Contains(report.Target.Reasons[0], "GRPC_FIELD_NUMBER_CHANGED") || len(report.Target.Calls) != 1 || report.Target.Calls[0].Consumer != "audit" {
		t.Fatal(string(result.Structured))
	}
	var review localreview.Brief
	result = replies[1].Result
	if result.Failed || json.Unmarshal(result.Structured, &review) != nil || review.Base != base || review.Head != head || review.Gate != "fail" || len(review.Findings) != 1 || len(review.Findings[0].Evidence) != 1 {
		t.Fatal(string(result.Structured))
	}
	row := review.Findings[0].Evidence[0]
	if row.Consumer != "audit" || row.Operation != "TOPIC payment.sent" || row.Kind != "queue_subscriber" || row.FieldUsage != "unverified" || row.Encode != "services/payments/main.go:8" {
		t.Fatal(row)
	}
}

func TestMessageFieldPlansAndRetag(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/producer/go.mod", "module example.org/producer\n\ngo 1.24\n")
	p.write("services/producer/send.go", `package payments
import (
	k "github.com/twmb/franz-go/pkg/kgo"
	pb "example.org/gen/payments"
	"google.golang.org/protobuf/proto"
)
func send(evt *pb.Payment){
	body,_:=proto.Marshal(evt)
	_ = k.Record{Topic:"paid",Value:body}
}
`)
	const source = `syntax="proto3";
package commerce;
option go_package="example.org/gen/payments";
option csharp_namespace="Billing";
message Payment {
	string order_id=1;
	string reference=2;
 string region=4;
}
`
	p.write("schema/pay.proto", source)
	p.write("services/archive/tessera.yaml", "service: archive\nconsumes_topics: [kafka:paid]\n")
	p.write("services/ledger/ledger.csproj", "<Project/>")
	p.write("services/ledger/Reader.cs", `using Confluent.Kafka;
using Billing;
class Reader {
 private IConsumer<string,byte[]> sub;
 void Run(){
    sub.Subscribe("paid");
    var entry=sub.Consume(token);
    var result=Payment.Parser.ParseFrom(entry.Message.Value);
    Insert(result.OrderId);
    Log(result.Reference);
 }
}
`)
	base := p.save()
	p.write("schema/pay.proto", strings.Replace(source, "order_id=1", "order_id=3", 1))
	head := p.save()
	const start = `{"name":"tessera_plan","arguments":{"change":"change_message_field",`
	const exact = start + `"service":"producer","operation":"TOPIC paid",`
	replies := localSession(t, p.dir, []string{
		start + `"field":"order_id"}}`,
		exact + `"field":"order_id","limit":1}}`,
		exact + `"field":"region"}}`,
		exact + `"field":"missing"}}`,
		`{"name":"tessera_preflight","arguments":{"file":"services/ledger/Reader.cs","line":9}}`,
		`{"name":"tessera_watch","arguments":{"operation":"TOPIC paid","service":"producer"}}`,
		`{"name":"tessera_review","arguments":{}}`,
		`{"name":"tessera_preflight","arguments":{"file":"services/ledger/Reader.cs","line":10}}`,
		`{"name":"tessera_repair","arguments":{}}`,
	}, "--head", head)
	var plans [4]localreview.ChangePlan
	for i, r := range replies[:4] {
		if r.Result.Failed || json.Unmarshal(r.Result.Structured, &plans[i]) != nil || plans[i].Base != base || plans[i].Head != head {
			t.Fatal(i, string(r.Result.Structured))
		}
	}
	if plans[0].Matches != 1 || plans[0].Status != "choose_operation" || !strings.Contains(string(replies[0].Result.Structured), "payload_read") {
		t.Fatal(string(replies[0].Result.Structured))
	}
	target := plans[1].Target
	if target == nil || target.PayloadField == nil || target.PayloadField.Number != 3 || target.ConsumerCount != 2 || target.MessageReaders == nil || *target.MessageReaders != 1 || len(target.Calls) != 1 || target.Calls[0].Consumer != "ledger" || target.Calls[0].Decoder == nil || target.Calls[0].Decoder.Decode != 8 || plans[1].NextOffset != 1 {
		t.Fatal(string(replies[1].Result.Structured))
	}
	if plans[2].Target.MessageReaders == nil || *plans[2].Target.MessageReaders != 0 || strings.Contains(string(replies[2].Result.Structured), "order_id") {
		t.Fatal(string(replies[2].Result.Structured))
	}
	if plans[3].Status != "incomplete" || plans[3].Target.MessageReaders != nil {
		t.Fatal(string(replies[3].Result.Structured))
	}
	var pf localreview.PreflightReport
	if json.Unmarshal(replies[4].Result.Structured, &pf) != nil || pf.Impact == nil || len(pf.Impact.Results) != 1 || pf.Impact.Results[0].PayloadField == nil || pf.Impact.Results[0].PayloadField.Number != 3 || pf.Gate != "fail" {
		t.Fatal(string(replies[4].Result.Structured))
	}
	var watch localreview.AgentWatchReport
	if json.Unmarshal(replies[5].Result.Structured, &watch) != nil || watch.Target.Signal != "source_hint" || !strings.Contains(string(replies[5].Result.Structured), "decode_line") {
		t.Fatal(string(replies[5].Result.Structured))
	}
	var review localreview.Brief
	if json.Unmarshal(replies[6].Result.Structured, &review) != nil || len(review.Findings) != 1 || len(review.Findings[0].Evidence) != 2 {
		t.Fatal(string(replies[6].Result.Structured))
	}
	var control localreview.PreflightReport
	if json.Unmarshal(replies[7].Result.Structured, &control) != nil || control.Gate != "fail" || control.MatchedReview == nil || control.MatchedReview.OtherFindings != 1 {
		t.Fatal(string(replies[7].Result.Structured))
	}
	if !strings.Contains(string(replies[8].Result.Structured), "even when parsing succeeds") {
		t.Fatal(string(replies[8].Result.Structured))
	}
	e := review.Findings[0].Evidence[0]
	if e.Consumer != "ledger" || e.FieldUsage != "unverified" || e.Decode != "services/ledger/Reader.cs:8" || e.PossibleRead.Location != "services/ledger/Reader.cs:9" || e.PossibleRead.Field != "order_id" {
		t.Fatal(e)
	}
}

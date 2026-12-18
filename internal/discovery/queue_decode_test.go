package discovery

import (
	"strings"
	"testing"
	"testing/fstest"
)

func testQueuePayment() *QueuePayload {
	return &QueuePayload{
		Codec: "protobuf", Message: "Payment",
		Schema: &QueueSchema{
			Name: "shop.Payment", csharp: "Shop.V1", java: "shop.Billing",
			Fields:   []QueueField{{Name: "order_id", Number: 1}, {Name: "tracking_code", Number: 2}, {Name: "items", Number: 3}},
			repeated: map[string]bool{"items": true},
		},
	}
}

func TestCSharpQueueForwardedValue(t *testing.T) {
	const source = `using Confluent.Kafka;
using Shop.V1;
class Reader {
    private IConsumer<string, byte[]> consumer;
    void Start() {
        consumer.Subscribe("paid");
        var entry = consumer.Consume(token);
        Handle(entry.Message);
    }
    void Handle(Message<string, byte[]> record) {
        var item = Payment.Parser.ParseFrom(record.Value);
        // item.TrackingCode
        Log("item.TrackingCode");
        Save(item.OrderId);
        item = other;
        Save(item.TrackingCode);
    }
}`
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"pass through", "", "", true},
		{"different namespace", "Shop.V1", "Other.V1", false},
		{"wrong type", "Payment.Parser", "Refund.Parser", false},
		{"second subscription", "var entry", "consumer.Subscribe(dynamicName); var entry", false},
		{"several topics", `"paid"`, `new[]{"paid", "other"}`, false},
		{"different receiver", "consumer.Consume", "other.Consume", false},
		{"forward key", "Handle(entry.Message)", "Handle(entry.Key)", false},
		{"decode key", "record.Value", "record.Key", false},
		{"unrelated bytes", "record.Value", "other.Value", false},
		{"overwritten buffer", "var item", "record.Value=other; var item", false},
		{"overwritten message", "var item", "record=other; var item", false},
		{"different helper", "void Handle", "void SomethingElse", false},
		{"method ambiguity", "void Handle", "void Handle(string x){} void Handle", false},
		{"another consume", "var entry", "var unused=consumer.Consume(); var entry", false},
		{"shadowed receiver", "var entry", "var consumer = different; var entry", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := javaTokens(strings.Replace(source, tc.from, tc.to, 1))
			d := testQueuePayment().csharpDecoder("Reader.cs", ts, map[string]bool{"Reader.cs:6": true})
			if tc.want != (d != nil) {
				t.Fatalf("got %+v", d)
			}
			if d != nil && (d.Receive != 7 || d.Forward != 8 || d.Decode != 11 || len(d.Reads) != 1 || d.Reads[0].Field != "order_id" || d.Reads[0].Line != 14) {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

func TestKotlinQueueOnlyFollowsPolledValues(t *testing.T) {
	const source = `package ordering
import org.apache.kafka.clients.consumer.KafkaConsumer
import shop.Billing.Payment
fun loop(){
 val sub = KafkaConsumer<String, ByteArray>(props)
 sub.subscribe(listOf("paid"))
 val rows = sub.poll(wait)
 for (record in rows) {
    val parsed = Payment.parseFrom(record.value())
    save(parsed.orderId)
    save("parsed.trackingCode")
    other(parsed)
 }
}`
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"direct", "", "", true},
		{"wildcard", "Billing.Payment", "Billing.*", true},
		{"wrong type", "shop.Billing.Payment", "shop.Other.Payment", false},
		{"wrong constructor", "KafkaConsumer<String", "FakeConsumer<String", false},
		{"wrong consumer", "sub.poll", "other.poll", false},
		{"wrong subscription", "sub.subscribe", "other.subscribe", false},
		{"wrong apply", "sub.subscribe(listOf(\"paid\"))", "other.apply { subscribe(listOf(\"paid\")) }", false},
		{"other topic", `"paid"`, `"paid","sent"`, false},
		{"another record", "record.value", "other.value", false},
		{"key", "record.value", "record.key", false},
		{"wrong batch", "in rows", "in other", false},
		{"rebound", "val parsed", "val record = other; val parsed", false},
		{"shadowed consumer", "val rows", "val sub = other; val rows", false},
		{"unrelated poll", "sub.poll(wait)", "sub.poll(wait).map { other }", false},
		{"another parse", "Payment.parseFrom", "Refund.parseFrom", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := javaTokens(strings.Replace(source, tc.from, tc.to, 1))
			d := testQueuePayment().kotlinDecoder("read.kt", ts, map[string]bool{"read.kt:6": true}, nil)
			if tc.want != (d != nil) {
				t.Fatalf("got %+v", d)
			}
			if d != nil && (d.Receive != 7 || d.Decode != 9 || len(d.Reads) != 1 || d.Reads[0].Field != "order_id" || d.Reads[0].Line != 10) {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

func TestKotlinQueueTypedJavaRead(t *testing.T) {
	idx := newQueueContractIndex(nil)
	idx.indexJava("billing", "src/Metrics.java")
	idx.indexJava("other", "other/Metrics.java")
	ts := javaTokens("package orders\nval metrics = Metrics(registry)")
	body := javaTokens("start()\nmetrics.record(parsed)")
	helper := idx.javaForward("billing", ts, body, "parsed")
	if helper == nil || helper.line != 2 {
		t.Fatal(helper)
	}
	const src = `package orders;
import shop.Billing.Payment;
final class Metrics {
 void record(Payment order) {
    save(order.getOrderId());
    for (Line item : order.getItemsList()) {}
    save(other.getTrackingCode());
 }
}`
	for _, tc := range []struct {
		from, to string
		want     int
	}{
		{"", "", 2}, {"package orders", "package other", 0}, {"shop.Billing", "shop.Other", 0},
		{"class Metrics", "class Other", 0}, {"record(Payment", "record(Refund", 0},
		{"void record", "void process", 0}, {"save(order", "order = other; save(order", 0},
	} {
		tree := fstest.MapFS{helper.file: {Data: []byte(strings.Replace(src, tc.from, tc.to, 1))}}
		d := new(QueueDecoder)
		left := 1 << 20
		testQueuePayment().javaReads(tree, &left, d, helper)
		if len(d.Reads) != tc.want || d.Read("tracking_code") != nil {
			t.Fatal(tc, d)
		}
		if tc.want > 0 && (d.Read("items") == nil || d.Read("items").Line != 6 || d.Read("items").Via != 2 || d.Read("order_id") == nil || d.Read("order_id").File != helper.file) {
			t.Fatal(d)
		}
	}
	idx.indexJava("billing", "alt/Metrics.java")
	if idx.javaForward("billing", ts, body, "parsed") != nil {
		t.Fatal("ambiguous metrics class")
	}
}

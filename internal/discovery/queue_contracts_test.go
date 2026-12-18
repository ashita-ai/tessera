package discovery_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestQueueContractsKafkaMultiLanguageAndSDKGating(t *testing.T) {
	root := t.TempDir()

	// Go sarama producer + franz-go consumer + C# Confluent.Kafka consumer + Kotlin KafkaConsumer + Python confluent_kafka + TS kafkajs
	mustWriteFile(t, filepath.Join(root, "services/checkout/go.mod"), "module example.org/checkout\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/checkout/main.go"), `package main

import (
	"github.com/IBM/sarama"
)

const ordersTopic = "orders.created"

func main() {}

func publishOrder(p sarama.SyncProducer) {
	_, _, _ = p.SendMessage(&sarama.ProducerMessage{
		Topic: ordersTopic,
	})
}
`)

	mustWriteFile(t, filepath.Join(root, "services/fulfillment/go.mod"), "module example.org/fulfillment\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/fulfillment/main.go"), `package main

import (
	"github.com/twmb/franz-go/pkg/kgo"
)

func main() {
	_, _ = kgo.NewClient(kgo.ConsumeTopics("orders.created"))
}
`)

	mustWriteFile(t, filepath.Join(root, "services/accounting/Accounting.csproj"), `<Project Sdk="Microsoft.NET.Sdk.Worker"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "services/accounting/Consumer.cs"), `using System;
using Confluent.Kafka;

public class AccountingConsumer {
    public void Run(IConsumer<string, string> consumer) {
        var topic = Environment.GetEnvironmentVariable("ORDERS_TOPIC") ?? "orders.created";
        consumer.Subscribe(topic);
    }
}
`)
	// Test file in C# must be skipped by isTestFile.
	mustWriteFile(t, filepath.Join(root, "services/accounting/ConsumerTests.cs"), `using Confluent.Kafka;
public class AccountingConsumerTests {
    public void Fake(IConsumer<string, string> consumer) {
        consumer.Subscribe("test-only-topic");
    }
}
`)

	mustWriteFile(t, filepath.Join(root, "services/fraud/Dockerfile"), "FROM eclipse-temurin:21\n")
	mustWriteFile(t, filepath.Join(root, "services/fraud/src/main/kotlin/Consumer.kt"), `import org.apache.kafka.clients.consumer.KafkaConsumer

fun listen(consumer: KafkaConsumer<String, String>) {
    val topic = System.getenv("ORDERS_TOPIC") ?: "orders.created"
    consumer.subscribe(listOf(topic))
}
`)
	// Kotlin test file & src/test/ path must be skipped.
	mustWriteFile(t, filepath.Join(root, "services/fraud/src/test/kotlin/ConsumerTest.kt"), `import org.apache.kafka.clients.consumer.KafkaConsumer
fun fake(consumer: KafkaConsumer<String, String>) {
    consumer.subscribe(listOf("fake-test-topic"))
}
`)

	mustWriteFile(t, filepath.Join(root, "services/analytics/requirements.txt"), "confluent-kafka\n")
	mustWriteFile(t, filepath.Join(root, "services/analytics/app.py"), `import os
from confluent_kafka import Consumer

if __name__ == "__main__":
    c = Consumer({})
    topic = os.getenv("ORDERS_TOPIC", "orders.created")
    c.subscribe([topic])
`)

	mustWriteFile(t, filepath.Join(root, "services/notifier/package.json"), `{"name":"notifier","scripts":{"start":"node index.js"},"dependencies":{"kafkajs":"^2.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/notifier/index.js"), `import { Kafka } from "kafkajs";
const kafka = new Kafka({ clientId: "notifier", brokers: ["kafka:9092"] });
const consumer = kafka.consumer({ groupId: "notifier" });
const producer = kafka.producer();
await consumer.subscribe({ topic: "orders.created" });
await producer.send({ topic: "notifications.sent", messages: [] });
`)

	// Unrelated service with NO queue SDK imports must produce zero queue signals.
	mustWriteFile(t, filepath.Join(root, "services/helper/go.mod"), "module example.org/helper\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/helper/main.go"), `package main
type Bus struct{}
func (Bus) Publish(s string) {}
func (Bus) Subscribe(s string) {}
func main() {
	b := Bus{}
	b.Publish("orders.created")
	b.Subscribe("orders.created")
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Verify producer registration in RouteLocations & Endpoints.
	if got := res.RouteLocations["checkout"]["TOPIC orders.created"]; got == "" {
		t.Fatalf("expected checkout RouteLocations for TOPIC orders.created, got %+v", res.RouteLocations["checkout"])
	}
	hasEndpoint := false
	for _, ep := range res.Endpoints {
		if ep.ServiceName == "checkout" && ep.Source == "topic" && ep.Host == "kafka:orders.created" {
			hasEndpoint = true
		}
	}
	if !hasEndpoint {
		t.Fatalf("expected checkout topic endpoint kafka:orders.created, got %+v", res.Endpoints)
	}

	// Verify all 5 consumers linked to checkout on TOPIC orders.created with Source="code:queue".
	wantConsumers := []string{"accounting", "analytics", "fraud", "fulfillment", "notifier"}
	gotConsumers := []string{}
	for _, d := range res.Dependencies {
		if d.Source == "code:queue" && d.Producer == "checkout" && d.OperationKey == "TOPIC orders.created" {
			gotConsumers = append(gotConsumers, d.Consumer)
		}
		if d.Consumer == "helper" || d.Producer == "helper" {
			t.Fatalf("unrelated service without SDK import must not emit queue edge: %+v", d)
		}
		if strings.Contains(d.OperationKey, "test-only-topic") || strings.Contains(d.OperationKey, "fake-test-topic") {
			t.Fatalf("test file topic leaked into dependencies: %+v", d)
		}
	}
	slices.Sort(gotConsumers)
	if !slices.Equal(gotConsumers, wantConsumers) {
		t.Fatalf("queue consumers for checkout TOPIC orders.created = %v, want %v (all deps: %+v)", gotConsumers, wantConsumers, res.Dependencies)
	}

	// Verify SourceCalls includes code:queue edges for impact/preflight tracing.
	hasSourceCall := false
	for _, sc := range res.SourceCalls() {
		if sc.Source == "code:queue" && sc.Consumer == "fulfillment" && sc.Producer == "checkout" && sc.OperationKey == "TOPIC orders.created" {
			hasSourceCall = true
		}
	}
	if !hasSourceCall {
		t.Fatalf("expected code:queue call in SourceCalls(), got %+v", res.SourceCalls())
	}

	// Verify synthesized OpenAPI HTTP-only guard: checkout only has TOPIC routes, so NO inferred OpenAPI spec!
	for _, sp := range res.Specs {
		if sp.ServiceName == "checkout" && strings.HasPrefix(sp.RelPath, "inferred:") {
			t.Fatalf("TOPIC route leaked into synthesized OpenAPI spec for checkout: %s", sp.Content)
		}
	}
}

func TestQueueContractsRabbitMQExchangeAndDirectQueue(t *testing.T) {
	root := t.TempDir()

	// Python pika publisher (exchange + routing_key AND direct default exchange)
	mustWriteFile(t, filepath.Join(root, "services/orders/requirements.txt"), "pika\n")
	mustWriteFile(t, filepath.Join(root, "services/orders/publisher.py"), `import pika

if __name__ == "__main__":
    conn = pika.BlockingConnection()
    ch = conn.channel()
    ch.basic_publish(exchange="domain.events", routing_key="order.placed", body=b"{}")
    ch.basic_publish(exchange="", routing_key="email.dispatch", body=b"{}")
`)

	// Go amqp091-go consumer (QueueBind on exchange+routing_key)
	mustWriteFile(t, filepath.Join(root, "services/shipping/go.mod"), "module example.org/shipping\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/shipping/main.go"), `package main

import amqp "github.com/rabbitmq/amqp091-go"

func main() {}

func bind(ch *amqp.Channel) {
	_ = ch.QueueBind("shipping-q", "order.placed", "domain.events", false, nil)
	_, _ = ch.Consume("shipping-q", "", true, false, false, false, nil)
}
`)

	// Go amqp091-go consumer on direct queue (no QueueBind)
	mustWriteFile(t, filepath.Join(root, "services/mailer/go.mod"), "module example.org/mailer\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/mailer/main.go"), `package main

import amqp "github.com/rabbitmq/amqp091-go"

func main() {}

func consume(ch *amqp.Channel) {
	_, _ = ch.Consume("email.dispatch", "", true, false, false, false, nil)
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	var foundExchange, foundDirect bool
	for _, d := range res.Dependencies {
		if d.Source != "code:queue" {
			continue
		}
		if d.Consumer == "shipping" && d.Producer == "orders" && d.OperationKey == "TOPIC domain.events/order.placed" {
			foundExchange = true
		}
		if d.Consumer == "mailer" && d.Producer == "orders" && d.OperationKey == "QUEUE email.dispatch" {
			foundDirect = true
		}
	}
	if !foundExchange {
		t.Fatalf("expected shipping -> orders TOPIC domain.events/order.placed, got %+v", res.Dependencies)
	}
	if !foundDirect {
		t.Fatalf("expected mailer -> orders QUEUE email.dispatch, got %+v", res.Dependencies)
	}
}

func TestQueueContractsTier2SpecificEnvGenericDenylistAndDynamicNonFabrication(t *testing.T) {
	root := t.TempDir()

	// Specific env var (ORDER_EVENTS_TOPIC) -> Tier 2 match
	// Generic env var (KAFKA_TOPIC) without config -> REJECTED
	// Dynamic topic (fmt.Sprintf) -> Tier 3 NOT fabricated
	mustWriteFile(t, filepath.Join(root, "services/emitter/go.mod"), "module example.org/emitter\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/emitter/main.go"), `package main

import (
	"fmt"
	"os"
	"github.com/segmentio/kafka-go"
)

func main() {
	specTopic := os.Getenv("ORDER_EVENTS_TOPIC")
	_ = kafka.Writer{Topic: specTopic}

	genTopic := os.Getenv("KAFKA_TOPIC")
	_ = kafka.Writer{Topic: genTopic}

	dynTopic := fmt.Sprintf("tenant-%s-orders", os.Getenv("TENANT"))
	_ = kafka.Writer{Topic: dynTopic}
}
`)

	mustWriteFile(t, filepath.Join(root, "services/reader/go.mod"), "module example.org/reader\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/reader/main.go"), `package main

import (
	"fmt"
	"os"
	"github.com/segmentio/kafka-go"
)

func main() {
	specTopic := os.Getenv("ORDER_EVENTS_TOPIC")
	_ = kafka.ReaderConfig{Topic: specTopic}

	genTopic := os.Getenv("KAFKA_TOPIC")
	_ = kafka.ReaderConfig{Topic: genTopic}

	dynTopic := fmt.Sprintf("tenant-%s-orders", os.Getenv("TENANT"))
	_ = kafka.ReaderConfig{Topic: dynTopic}
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	var queueDeps []domain.InferredDepInfo
	for _, d := range res.Dependencies {
		if d.Source == "code:queue" && d.OperationKey != "*" {
			queueDeps = append(queueDeps, d)
		}
	}
	if len(queueDeps) != 1 || queueDeps[0].Consumer != "reader" || queueDeps[0].Producer != "emitter" || queueDeps[0].OperationKey != "TOPIC $ORDER_EVENTS_TOPIC" {
		t.Fatalf("expected only Tier-2 specific env match TOPIC $ORDER_EVENTS_TOPIC (rejecting generic KAFKA_TOPIC and dynamic fmt.Sprintf), got %+v", queueDeps)
	}
}

func TestQueueContractsCrossRepoRelinkOrderIndependentAndFanOutCap(t *testing.T) {
	for _, tc := range []struct {
		name          string
		consumerFirst bool
	}{
		{name: "consumer first then producer", consumerFirst: true},
		{name: "producer first then consumer", consumerFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, syncer, _ := setupDiscoveryTest(t)

			root := t.TempDir()
			repoProd := filepath.Join(root, "payments")
			repoCons := filepath.Join(root, "ledger")

			mustWriteFile(t, filepath.Join(repoProd, "go.mod"), "module example.org/payments\n\ngo 1.24\n")
			mustWriteFile(t, filepath.Join(repoProd, "main.go"), `package main

import (
	"os"
	"github.com/twmb/franz-go/pkg/kgo"
)

func main() {
	t1 := os.Getenv("PAYMENT_SETTLED_TOPIC")
	if t1 == "" {
		t1 = "payments.settled"
	}
	_ = &kgo.Record{Topic: t1}
}
`)

			// Consumer uses only the Tier-2 specific env var PAYMENT_SETTLED_TOPIC without literal default!
			mustWriteFile(t, filepath.Join(repoCons, "package.json"), `{"name":"ledger","scripts":{"start":"node index.js"},"dependencies":{"kafkajs":"^2.0.0"}}`)
			mustWriteFile(t, filepath.Join(repoCons, "index.js"), `import { Kafka } from "kafkajs";
const topic = process.env.PAYMENT_SETTLED_TOPIC;
const consumer = new Kafka({}).consumer({ groupId: "ledger" });
await consumer.subscribe({ topic });
`)

			dirs := []string{repoProd, repoCons}
			if tc.consumerFirst {
				dirs = []string{repoCons, repoProd}
			}
			for _, dir := range dirs {
				if _, err := syncer.ScanAndImportDir(ctx, dir, "", true); err != nil {
					t.Fatalf("import %s: %v", dir, err)
				}
			}

			paySvc, err := st.GetServiceByName(ctx, "payments", "production")
			if err != nil {
				t.Fatal(err)
			}
			ledSvc, err := st.GetServiceByName(ctx, "ledger", "production")
			if err != nil {
				t.Fatal(err)
			}
			deps, err := st.ListDependencies(ctx, ledSvc.ID, paySvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range deps {
				if d.Source == domain.SourceStatic && d.OperationKey == "TOPIC payments.settled" && d.CallSite == "index.js:4" {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected relinked queue edge ledger -> payments TOPIC payments.settled, got %+v", deps)
			}
		})
	}

	// Verify fan-out cap (>8 producers publishing to the same topic suppresses noisy edges).
	t.Run("fan-out cap suppresses >8 producers", func(t *testing.T) {
		root := t.TempDir()
		for i := 1; i <= 9; i++ {
			dir := filepath.Join(root, fmt.Sprintf("services/pub-%d", i))
			mustWriteFile(t, filepath.Join(dir, "go.mod"), fmt.Sprintf("module example.org/pub-%d\n\ngo 1.24\n", i))
			mustWriteFile(t, filepath.Join(dir, "main.go"), `package main
import "github.com/nats-io/nats.go"
func main() {
	var nc *nats.Conn
	_ = nc.Publish("audit.events", nil)
}
`)
		}
		mustWriteFile(t, filepath.Join(root, "services/collector/go.mod"), "module example.org/collector\n\ngo 1.24\n")
		mustWriteFile(t, filepath.Join(root, "services/collector/main.go"), `package main
import "github.com/nats-io/nats.go"
func main() {
	var nc *nats.Conn
	_, _ = nc.Subscribe("audit.events", nil)
}
`)
		res, err := discovery.AutoDetect(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range res.Dependencies {
			if d.Source == "code:queue" && d.OperationKey != "*" {
				t.Fatalf("expected fan-out cap >8 producers to suppress topic/queue edges, got %+v", d)
			}
		}
	})
}

func TestSynthesizeOpenAPIExcludesQueueAndWorkflowRoutes(t *testing.T) {
	yamlOnlyNonHTTP := discovery.SynthesizeOpenAPISpec("worker", []string{
		"TOPIC orders.created",
		"QUEUE email.dispatch",
		"WORKFLOW OrderWorkflow",
		"ACTIVITY ChargeCard",
		"GRPC OrderService",
	})
	if yamlOnlyNonHTTP != "" {
		t.Fatalf("expected empty OpenAPI spec for non-HTTP routes, got:\n%s", yamlOnlyNonHTTP)
	}

	mixed := discovery.SynthesizeOpenAPISpec("orders", []string{
		"GET /v1/orders/{id}",
		"TOPIC orders.created",
		"WORKFLOW OrderWorkflow",
	})
	if !strings.Contains(mixed, "/v1/orders/{id}") {
		t.Fatalf("expected HTTP route in synthesized OpenAPI, got:\n%s", mixed)
	}
	for _, forbidden := range []string{"TOPIC", "QUEUE", "WORKFLOW", "ACTIVITY", "orders.created", "OrderWorkflow"} {
		if strings.Contains(mixed, forbidden) {
			t.Fatalf("non-HTTP route %q leaked into synthesized OpenAPI:\n%s", forbidden, mixed)
		}
	}
}

func TestQueueContractsGoSiblingPkgEnvHelperAndCSharpKotlinDefaults(t *testing.T) {
	root := t.TempDir()

	// Go producer using sibling package `kafka.Topic` initialized via zero-arg env-default helper,
	// plus a same-file zero-arg LookupEnv helper `getAuditTopic()`.
	mustWriteFile(t, filepath.Join(root, "services/orders-api/go.mod"), "module example.org/orders-api\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/orders-api/kafka/topic.go"), `package kafka

import "os"

var Topic = getTopic()

func getTopic() string {
	if v := os.Getenv("KAFKA_TOPIC"); v != "" {
		return v
	}
	return "orders"
}
`)
	mustWriteFile(t, filepath.Join(root, "services/orders-api/main.go"), `package main

import (
	"os"

	"example.org/orders-api/kafka"
	"github.com/IBM/sarama"
)

func getAuditTopic() string {
	if v, ok := os.LookupEnv("AUDIT_TOPIC"); ok && v != "" {
		return v
	}
	return "audit.events"
}

func main() {}

func publish(p sarama.SyncProducer) {
	_, _, _ = p.SendMessage(&sarama.ProducerMessage{Topic: kafka.Topic})
	_, _, _ = p.SendMessage(&sarama.ProducerMessage{Topic: getAuditTopic()})
}
`)

	// C# consumer using nullable string, multi-line env fallback, and GetValue<string> default.
	mustWriteFile(t, filepath.Join(root, "services/billing-worker/Billing.csproj"), `<Project Sdk="Microsoft.NET.Sdk.Worker"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "services/billing-worker/Consumer.cs"), `using System;
using System.Collections.Generic;
using Confluent.Kafka;

public class BillingConsumer {
    public void Run(IConsumer<string, string> consumer, IConfiguration config) {
        string? topic =
            Environment.GetEnvironmentVariable("KAFKA_TOPIC") ?? "orders";
        consumer.Subscribe(topic);

        var audit = config.GetValue<string>("AUDIT_TOPIC", "audit.events");
        consumer.Subscribe(new List<string>() { audit });
    }
}
`)

	// Kotlin consumer using Elvis fallback and System.getenv().getOrDefault(...)
	mustWriteFile(t, filepath.Join(root, "services/ledger-worker/Dockerfile"), "FROM eclipse-temurin:21\n")
	mustWriteFile(t, filepath.Join(root, "services/ledger-worker/src/main/kotlin/Consumer.kt"), `import org.apache.kafka.clients.consumer.KafkaConsumer

fun listen(consumer: KafkaConsumer<String, String>) {
    val ordersTopic = System.getenv("KAFKA_TOPIC") ?: "orders"
    val auditTopic = System.getenv().getOrDefault("AUDIT_TOPIC", "audit.events")
    consumer.subscribe(listOf(ordersTopic, auditTopic))
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if res.RouteLocations["orders-api"]["TOPIC orders"] == "" {
		t.Fatalf("expected orders-api TOPIC orders from kafka.Topic + getTopic(), got %+v", res.RouteLocations["orders-api"])
	}
	if res.RouteLocations["orders-api"]["TOPIC audit.events"] == "" {
		t.Fatalf("expected orders-api TOPIC audit.events from getAuditTopic(), got %+v", res.RouteLocations["orders-api"])
	}

	want := []struct{ consumer, producer, op string }{
		{"billing-worker", "orders-api", "TOPIC orders"},
		{"billing-worker", "orders-api", "TOPIC audit.events"},
		{"ledger-worker", "orders-api", "TOPIC orders"},
		{"ledger-worker", "orders-api", "TOPIC audit.events"},
	}
	for _, w := range want {
		found := false
		for _, d := range res.Dependencies {
			if d.Source == "code:queue" && d.Consumer == w.consumer && d.Producer == w.producer && d.OperationKey == w.op {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing expected queue dependency %+v in %+v", w, res.Dependencies)
		}
	}
}

func TestTesseraManifestExplicitTopicAndQueueBindingsSameRepoAndRelink(t *testing.T) {
	// 1. Same-repo AutoDetect: manifest-to-manifest + manifest-to-SDK + fail-closed invalid entries.
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "services/billing/tessera.yaml"), `service: billing
produces_topics:
  - invoice.issued
  - "$INVALID_PLACEHOLDER"
  - "bad topic with spaces"
produces_queues:
  - payment-retries
`)
	mustWriteFile(t, filepath.Join(root, "services/notifier/tessera.yaml"), `service: notifier
consumes_topics:
  - invoice.issued
consumes_queues:
  - payment-retries
`)
	// SDK Kafka consumer consuming the topic declared in billing/tessera.yaml.
	mustWriteFile(t, filepath.Join(root, "services/analytics/go.mod"), "module example.org/analytics\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/analytics/main.go"), `package main

import "github.com/segmentio/kafka-go"

func main() {
	_ = kafka.NewReader(kafka.ReaderConfig{Topic: "invoice.issued"})
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if res.RouteLocations["billing"]["TOPIC invoice.issued"] != "services/billing/tessera.yaml:1" {
		t.Fatalf("missing billing TOPIC invoice.issued route location: %+v", res.RouteLocations["billing"])
	}
	if res.RouteLocations["billing"]["QUEUE payment-retries"] != "services/billing/tessera.yaml:1" {
		t.Fatalf("missing billing QUEUE payment-retries route location: %+v", res.RouteLocations["billing"])
	}
	if _, bad := res.RouteLocations["billing"]["TOPIC $INVALID_PLACEHOLDER"]; bad {
		t.Fatalf("placeholder topic must be rejected: %+v", res.RouteLocations["billing"])
	}

	wantDeps := []struct{ consumer, producer, op string }{
		{"notifier", "billing", "TOPIC invoice.issued"},
		{"notifier", "billing", "QUEUE payment-retries"},
		{"analytics", "billing", "TOPIC invoice.issued"},
	}
	for _, w := range wantDeps {
		found := false
		for _, d := range res.Dependencies {
			if d.Source == "code:queue" && d.Consumer == w.consumer && d.Producer == w.producer && d.OperationKey == w.op {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing manifest queue dependency %+v in %+v", w, res.Dependencies)
		}
	}

	// 2. Cross-repo RelinkStore (order-independent): producer repo + manifest consumer repo + SDK consumer repo.
	for _, tc := range []struct {
		name          string
		consumerFirst bool
	}{
		{name: "producer first", consumerFirst: false},
		{name: "consumer first", consumerFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, syncer, _ := setupDiscoveryTest(t)
			multiRoot := t.TempDir()

			prodRepo := filepath.Join(multiRoot, "ledger-repo")
			manifestConsRepo := filepath.Join(multiRoot, "audit-repo")
			sdkConsRepo := filepath.Join(multiRoot, "metrics-repo")

			mustWriteFile(t, filepath.Join(prodRepo, "tessera.yaml"), `service: ledger
produces_topics:
  - ledger.posted
produces_queues:
  - ledger-dlq
`)
			mustWriteFile(t, filepath.Join(manifestConsRepo, "tessera.yaml"), `service: audit
consumes_topics:
  - ledger.posted
consumes_queues:
  - ledger-dlq
`)
			mustWriteFile(t, filepath.Join(sdkConsRepo, "go.mod"), "module example.org/metrics\n\ngo 1.24\n")
			mustWriteFile(t, filepath.Join(sdkConsRepo, "main.go"), `package main

import "github.com/segmentio/kafka-go"

func main() {
	_ = kafka.NewReader(kafka.ReaderConfig{Topic: "ledger.posted"})
}
`)

			dirs := []string{prodRepo, manifestConsRepo, sdkConsRepo}
			if tc.consumerFirst {
				dirs = []string{manifestConsRepo, sdkConsRepo, prodRepo}
			}
			for _, dir := range dirs {
				if _, err := syncer.ScanAndImportDir(ctx, dir, "", true); err != nil {
					t.Fatalf("import %s: %v", dir, err)
				}
			}

			ledgerSvc, err := st.GetServiceByName(ctx, "ledger", "production")
			if err != nil {
				t.Fatal(err)
			}
			auditSvc, err := st.GetServiceByName(ctx, "audit", "production")
			if err != nil {
				t.Fatal(err)
			}
			metricsSvc, err := st.GetServiceByName(ctx, "metrics", "production")
			if err != nil {
				t.Fatal(err)
			}

			auditDeps, err := st.ListDependencies(ctx, auditSvc.ID, ledgerSvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, wantOp := range []string{"TOPIC ledger.posted", "QUEUE ledger-dlq"} {
				found := false
				for _, d := range auditDeps {
					if d.Source == domain.SourceStatic && d.OperationKey == wantOp {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing relinked audit -> ledger %s in %+v", wantOp, auditDeps)
				}
			}

			metricsDeps, err := st.ListDependencies(ctx, metricsSvc.ID, ledgerSvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			foundSDK := false
			for _, d := range metricsDeps {
				if d.Source == domain.SourceStatic && d.OperationKey == "TOPIC ledger.posted" {
					foundSDK = true
				}
			}
			if !foundSDK {
				t.Fatalf("missing relinked SDK metrics -> ledger TOPIC ledger.posted in %+v", metricsDeps)
			}
		})
	}
}

func TestQueueIdentityAcrossScanAndReimport(t *testing.T) {
	root := t.TempDir()
	pub := filepath.Join(root, "payments")
	sub := filepath.Join(root, "subscriber")
	mustWriteFile(t, filepath.Join(pub, "go.mod"), "module example.org/payments\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(pub, "main.go"), `package main

import (
	"os"
	"github.com/twmb/franz-go/pkg/kgo"
)
func main() {
	topic := os.Getenv("PAYMENT_DESTINATION")
	if topic == "" { topic = "payment.sent" }
	_ = &kgo.Record{Topic: topic}
}
`)
	mustWriteFile(t, filepath.Join(pub, "tessera.yaml"), `service: payments
produces_topics: ["audit.Created"]
produces_queues: ["rabbitmq:Inbox"]
`)
	mustWriteFile(t, filepath.Join(sub, "go.mod"), "module example.org/subscriber\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(sub, "tessera.yaml"), `service: subscriber
consumes_topics: ["kafka:Audit.Created", "audit.Created", "rabbitmq:Inbox"]
consumes_queues: ["inbox", "Inbox"]
`)
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)
	if _, err := syncer.ScanAndImportDir(ctx, pub, "", true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"payment.sent", "Payment.Sent", "payment.failed", "payment.sent"} {
		mustWriteFile(t, filepath.Join(sub, "main.go"), fmt.Sprintf(`package main

import (
	"os"
	"github.com/twmb/franz-go/pkg/kgo"
)
func main() {
	topic := os.Getenv("PAYMENT_DESTINATION")
	if topic == "" { topic = %q }
	_ = kgo.ConsumeTopics(topic)
}
`, name))
		want := []string{"QUEUE Inbox", "TOPIC audit.Created"}
		if name == "payment.sent" {
			want = append(want, "TOPIC payment.sent")
		}
		check := func(scope string, ops []string) {
			slices.Sort(ops)
			if !slices.Equal(ops, want) {
				t.Errorf("%s for %q: got %v, want %v", scope, name, ops, want)
			}
		}
		result, err := discovery.AutoDetect(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		var local []string
		for _, dep := range result.Dependencies {
			if dep.Source == "code:queue" && dep.Consumer == "subscriber" && dep.Producer == "payments" {
				local = append(local, dep.OperationKey)
			}
		}
		check("local", local)
		if _, err := syncer.ScanAndImportDir(ctx, sub, "", true); err != nil {
			t.Fatal(err)
		}
		consumer, err := st.GetServiceByName(ctx, "subscriber", "production")
		if err != nil {
			t.Fatal(err)
		}
		producer, err := st.GetServiceByName(ctx, "payments", "production")
		if err != nil {
			t.Fatal(err)
		}
		deps, err := st.ListDependencies(ctx, consumer.ID, producer.ID)
		if err != nil {
			t.Fatal(err)
		}
		var stored []string
		for _, dep := range deps {
			if dep.Source == domain.SourceStatic {
				stored = append(stored, dep.OperationKey)
			}
		}
		check("relinked", stored)
	}
}

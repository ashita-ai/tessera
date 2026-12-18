package discovery

import "testing"

func TestQueueConfigurationBeforeSourceDefault(t *testing.T) {
	const env = "PAYMENT_DESTINATION"
	for _, tc := range []struct {
		name   string
		config []envEntry
		want   string
	}{
		{"source default", nil, "local"},
		{"override", []envEntry{{key: env, value: "Orders"}}, "Orders"},
		{"same config", []envEntry{{key: env, value: "Orders"}, {key: env, value: "Orders"}}, "Orders"},
		{"other key", []envEntry{{key: "payment_destination", value: "Orders"}}, "local"},
		{"unresolved", []envEntry{{key: env, value: "$TOPIC"}}, ""},
		{"empty", []envEntry{{key: env, value: ""}}, ""},
		{"conflicting", []envEntry{{key: env, value: "Orders"}, {key: env, value: "orders"}, {key: env, value: "Orders"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newQueueContractIndex(map[string]*serviceRecord{"pub": {envVars: tc.config}})
			got, _, _, ok := resolveQueueBinding("kafka", queueBinding{envVar: env, literal: "local"}, idx.serviceEnvs["pub"])
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("got %q ok=%v, want %q", got, ok, tc.want)
			}
		})
	}
}

func TestSharedQueueVariableRequiresUnambiguousDestination(t *testing.T) {
	const env = "PAYMENT_DESTINATION"
	parse := func(svc, host string) queueEvent {
		t.Helper()
		ev, ok := storedQueueEvent(svc, "topic", host, env)
		if !ok {
			t.Fatal(host)
		}
		return ev
	}
	sub := parse("sub", "kafka:$"+env)
	index := newQueueProducers()
	index.add(parse("one", "KAFKA:orders"))
	index.add(parse("two", "nats:orders"))
	if got := index.match(sub); len(got) != 1 || got[0].service != "one" || sub.matchedOperation(got[0]) != "TOPIC orders" {
		t.Fatal(got)
	}
	index.add(parse("three", "kafka:Orders"))
	if got := index.match(sub); len(got) != 0 {
		t.Fatal(got)
	}
	if got := index.match(parse("sub", "kafka:Orders")); len(got) != 1 || got[0].service != "three" {
		t.Fatal(got)
	}

	amqp := newQueueProducers()
	amqp.add(parse("one", "rabbitmq:billing/orders"))
	if got := amqp.match(parse("two", "rabbitmq:$"+env)); len(got) != 0 {
		t.Fatal(got)
	}
}

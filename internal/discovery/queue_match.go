package discovery

import "strings"

// A broker name is a protocol identifier. A destination is not a DNS name.
// The same matcher handles checkout paths and persisted endpoint snapshots.
type queueKey struct{ kind, broker, name string }

type queueProducers struct {
	byName map[queueKey][]queueEvent
	byEnv  map[queueKey][]queueEvent
}

func newQueueProducers() queueProducers {
	return queueProducers{byName: map[queueKey][]queueEvent{}, byEnv: map[queueKey][]queueEvent{}}
}

func (p queueProducers) add(pub queueEvent) {
	// A declaration without an explicit broker can match any broker. The
	// converse requires looking up the unqualified declarations separately.
	for _, broker := range []string{pub.broker, ""} {
		k := queueKey{pub.kind, broker, pub.name}
		p.byName[k] = append(p.byName[k], pub)
	}
	if env := pub.basePath(); env != "" {
		k := queueKey{pub.kind, pub.broker, env}
		p.byEnv[k] = append(p.byEnv[k], pub)
	}
}

// A shared config key is a lead only when one destination is symbolic.
// Never replace two different literals with the name of their setting.
// A partial RabbitMQ binding (exchange/key) needs both components to agree.
func (p queueProducers) match(sub queueEvent) []queueEvent {
	k := queueKey{sub.kind, sub.broker, sub.name}
	if sub.broker == "declared" {
		k.broker = ""
	}
	pub := p.byName[k]
	if k.broker != "" {
		k.broker = "declared"
		if extra := p.byName[k]; len(extra) > 0 {
			pub = append(pub[:len(pub):len(pub)], extra...)
		}
	}
	byEnv := len(pub) == 0 && sub.basePath() != ""
	if byEnv {
		pub = p.byEnv[queueKey{sub.kind, sub.broker, sub.basePath()}]
	}
	byService := map[string]queueEvent{}
	var destination string
	for _, candidate := range pub {
		if candidate.service == sub.service {
			continue
		}
		if byEnv {
			symbol := "$" + sub.basePath()
			if sub.name != symbol && candidate.name != symbol {
				continue
			}
			if sub.broker == "rabbitmq" && (strings.Contains(sub.name, "/") || strings.Contains(candidate.name, "/")) {
				continue
			}
			if candidate.tier == 1 {
				if destination != "" && destination != candidate.name {
					return nil
				}
				destination = candidate.name
			}
		}
		prev, ok := byService[candidate.service]
		if !ok || candidate.tier < prev.tier {
			byService[candidate.service] = candidate
		}
		if len(byService) > maxQueueFanOut {
			return nil
		}
	}
	var matches []queueEvent
	for _, id := range sortedKeys(byService) {
		matches = append(matches, byService[id])
	}
	return matches
}

func (e queueEvent) matchedOperation(pub queueEvent) string {
	if e.tier > 1 && pub.tier == 1 {
		return pub.opKey()
	}
	return e.opKey()
}

func storedQueueEvent(service, kind, host, env string) (queueEvent, bool) {
	broker, name, ok := strings.Cut(strings.TrimSpace(host), ":")
	if !ok || broker == "" || !validQueueName(name) {
		return queueEvent{}, false
	}
	tier := 1
	if strings.HasPrefix(name, "$") {
		tier = 2
	}
	return queueEvent{service: service, kind: kind, broker: strings.ToLower(broker), name: name, envVar: strings.TrimSpace(env), tier: tier}, true
}

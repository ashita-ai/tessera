package topology

import (
	"context"
	"errors"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// A known workload keeps its database ID across split exports. The collector's
// service.name may describe an entire application or collide with another team.
type nodeRef struct {
	name, namespace, id string
}

func (ref nodeRef) clone() nodeRef {
	return nodeRef{name: strings.Clone(ref.name), namespace: strings.Clone(ref.namespace), id: ref.id}
}

type kubeLookup struct {
	st    store.Store
	cache map[domain.KubernetesResource]*domain.KubernetesBinding
}

// Cache both hits and misses for one export. The next export sees changes to
// Service selectors without waiting for a process-local cache to expire.
func (k *kubeLookup) find(ctx context.Context, key domain.KubernetesResource) (*domain.KubernetesBinding, error) {
	if svc, ok := k.cache[key]; ok {
		return svc, nil
	}
	svc, err := k.st.GetKubernetesBinding(ctx, key)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if k.cache == nil {
		k.cache = make(map[domain.KubernetesResource]*domain.KubernetesBinding)
	}
	k.cache[key] = svc
	return svc, nil
}

func (k *kubeLookup) workload(ctx context.Context, attrs []*commonpb.KeyValue, ns string) (nodeRef, error) {
	fallback := nodeRef{name: attrString(attrs, "service.name"), namespace: ns}
	if ns == "" {
		return fallback, nil
	}
	var resource domain.KubernetesResource
	for _, kind := range []struct{ attribute, kind string }{
		{"k8s.deployment.name", "Deployment"},
		{"k8s.statefulset.name", "StatefulSet"},
		{"k8s.daemonset.name", "DaemonSet"},
	} {
		if name := attrString(attrs, kind.attribute); name != "" {
			if resource.Name != "" {
				// Contradictory workload attributes cannot identify one owner.
				return fallback, nil
			}
			resource = domain.KubernetesResource{Namespace: ns, Kind: kind.kind, Name: name}
		}
	}
	if resource.Name == "" {
		return fallback, nil
	}
	svc, err := k.find(ctx, resource)
	if svc == nil {
		return fallback, err
	}
	return nodeRef{id: svc.ID}, nil
}

func serviceDNS(host, ns string) (domain.KubernetesResource, bool) {
	host = strings.TrimSuffix(stripHostPort(host), ".")
	parts := strings.SplitN(host, ".", 4)
	switch len(parts) {
	case 2:
		// Interpret name.namespace only for a caller known to be in Kubernetes.
		if ns == "" {
			return domain.KubernetesResource{}, false
		}
		ns = parts[1]
	case 3, 4:
		if parts[2] != "svc" || (len(parts) == 4 && parts[3] != "cluster.local") {
			return domain.KubernetesResource{}, false
		}
		ns = parts[1]
	}
	name := parts[0]
	if ns == "" || name == "" || strings.ContainsAny(host, ":/[]@ ") {
		return domain.KubernetesResource{}, false
	}
	return domain.KubernetesResource{Namespace: ns, Kind: "Service", Name: name}, true
}

func (k *kubeLookup) peer(ctx context.Context, attrs []*commonpb.KeyValue, ns, name string, kind domain.NodeKind) (nodeRef, domain.NodeKind, error) {
	fallback := nodeRef{name: name}
	host := name
	infra := kind == domain.NodeDatabase || kind == domain.NodeQueue
	if infra {
		// db.namespace and messaging.destination.name refer to logical resources.
		// Only a network address can identify their backing Service.
		host = firstNonEmpty(attrString(attrs, "server.address"), attrString(attrs, "net.peer.name"))
	}
	if host == "" || (ns == "" && !strings.Contains(host, ".")) {
		return fallback, kind, nil
	}
	key, ok := serviceDNS(host, ns)
	if !ok {
		return fallback, kind, nil
	}
	if !infra && !strings.Contains(host, ".") {
		fallback.namespace = ns
	}
	svc, err := k.find(ctx, key)
	if svc == nil || (infra && svc.Kind != kind) {
		return fallback, kind, err
	}
	return nodeRef{id: svc.ID}, svc.Kind, nil
}

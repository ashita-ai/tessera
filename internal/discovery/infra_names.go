package discovery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func kubeIdentity(n domain.InfraNode) string {
	if n.Namespace == "" || n.WorkloadKind == "" {
		return ""
	}
	return n.Namespace + "/" + n.WorkloadKind + "/" + n.ResourceName
}

func compatibleInfra(svc *domain.Service, n domain.InfraNode) bool {
	key := kubeIdentity(n)
	if key == "" {
		return true
	}
	if id, ok := svc.Metadata[domain.KubernetesResourceKey].(string); ok {
		return id == key
	}
	// Imports predating the resource ID kept the namespace in tags.
	if slices.Contains(svc.Tags, "kubernetes") {
		for _, tag := range svc.Tags {
			if strings.HasPrefix(tag, "ns:") {
				return tag == "ns:"+n.Namespace
			}
		}
	}
	return true
}

// The preview only sees the current namespace selection. Reuse the stored
// service identity when a user switches between one namespace and all, and
// reserve other names before assigning any suffixes.
func resolveKubeNames(ctx context.Context, st store.Store, res *domain.InfraDiscoveryResponse) error {
	if res.Source != "kubernetes" || len(res.Nodes) == 0 {
		return nil
	}
	byName := map[string]*domain.Service{}
	byID := map[string]string{}
	const page = 500
	for offset := 0; ; offset += page {
		list, err := st.ListServices(ctx, store.ServiceFilter{Environment: "production", Limit: page, Offset: offset})
		if err != nil {
			return err
		}
		for i := range list {
			s := &list[i]
			byName[s.Name] = s
			if key, _ := s.Metadata[domain.KubernetesResourceKey].(string); key != "" {
				byID[key] = s.Name
			}
		}
		if len(list) < page {
			break
		}
	}

	reserved := map[string]bool{}
	for _, node := range res.Nodes {
		reserved[node.Name] = true
	}
	mapping := map[string]string{}
	for i := range res.Nodes {
		node := &res.Nodes[i]
		name := node.Name
		if stored := byID[kubeIdentity(*node)]; stored != "" {
			node.Name = stored
		} else if s := byName[name]; s != nil && !compatibleInfra(s, *node) {
			base := node.ResourceName + "." + node.Namespace
			node.Name = base
			for j := 2; reserved[node.Name] || byName[node.Name] != nil; j++ {
				node.Name = fmt.Sprintf("%s.%d", base, j)
			}
		}
		reserved[node.Name] = true
		mapping[name] = node.Name
	}
	for i := range res.Edges {
		e := &res.Edges[i]
		e.Consumer, e.Producer = mapping[e.Consumer], mapping[e.Producer]
	}
	sortInfraGraph(res)
	return nil
}

// A cluster scan cannot observe application routes, and a repository scan
// cannot observe injected configuration. Keep independently observed signals.
func mergeRuntimeNeeds(old, added *domain.RuntimeNeeds) *domain.RuntimeNeeds {
	if old == nil {
		return added
	}
	if added == nil {
		return old
	}
	locations := maps.Clone(old.RouteLocations)
	if locations == nil {
		locations = maps.Clone(added.RouteLocations)
	} else {
		maps.Copy(locations, added.RouteLocations)
	}
	return &domain.RuntimeNeeds{
		RouteLocations: locations,
		EnvVars:        uniqueSorted(slices.Concat(old.EnvVars, added.EnvVars)),
		Databases:      uniqueSorted(slices.Concat(old.Databases, added.Databases)),
		Queues:         uniqueSorted(slices.Concat(old.Queues, added.Queues)),
		ExternalAPIs:   uniqueSorted(slices.Concat(old.ExternalAPIs, added.ExternalAPIs)),
		InferredOwners: uniqueSorted(slices.Concat(old.InferredOwners, added.InferredOwners)),
		ExposedRoutes:  uniqueSorted(slices.Concat(old.ExposedRoutes, added.ExposedRoutes)),
	}
}

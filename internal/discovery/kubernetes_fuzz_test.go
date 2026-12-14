package discovery

import (
	"encoding/json"
	"slices"
	"testing"
)

func FuzzKubernetesDiscovery(f *testing.F) {
	f.Add([]byte("kind: Service\nmetadata: {name: api}"))
	f.Add([]byte(`{"kind":"List","items":[{"kind":"Deployment","metadata":{"name":"app"}}]}`))
	f.Add([]byte("kind: Secret\ndata: {token: unused}\n---\nkind: Deployment\nmetadata: {name: api}\nspec: {template: {spec: {containers: [{env: [{name: URL, value: 'http://api'}]}]}}}"))
	f.Fuzz(func(t *testing.T, manifest []byte) {
		if len(manifest) > 64<<10 {
			return
		}
		graph, err := ParseKubernetesManifests(manifest, "")
		if err != nil {
			return
		}
		kubeNodesByName(t, graph)
		for _, node := range graph.Nodes {
			if !slices.IsSorted(node.ServiceAliases) {
				t.Fatal("unstable service aliases")
			}
		}
		first, err := json.Marshal(graph)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseKubernetesManifests(manifest, "")
		if err != nil {
			t.Fatal(err)
		}
		second, err := json.Marshal(again)
		if err != nil || !slices.Equal(first, second) {
			t.Fatal("inconsistent Kubernetes preview")
		}
	})
}

package discovery_test

import (
	"fmt"
	"slices"
	"testing"
)

func TestExplicitEndpointOverridesTechnology(t *testing.T) {
	for _, tech := range []struct{ name, prefix, host string }{
		{"mysql", "MYSQL_DB", "MYSQL_DB_HOST"},
		{"rabbitmq", "RABBITMQ", "RABBITMQ_HOST"},
	} {
		for _, host := range []string{"store.remote.svc.cluster.local", "store.retail.svc.example.com", "store.retail.svc.cluster.local"} {
			t.Run(tech.name+"/"+host, func(t *testing.T) {
				doc := fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata: {name: reader, namespace: retail}
spec:
  template:
    spec:
      containers:
      - name: reader
        env:
        - {name: %s, value: %s}
        - {name: %s_PORT, value: "1234"}
        - {name: %s_USER, value: user}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: store, namespace: retail}
spec:
  template:
    spec:
      containers:
      - {name: store, image: %s}
`, tech.host, host, tech.prefix, tech.prefix, tech.name)
				res := markerApps(t, map[string]string{"deploy/main.yaml": doc})
				found := false
				for _, svc := range res.Services {
					if svc.Name == "reader" && svc.RuntimeNeeds != nil {
						found = slices.Contains(svc.RuntimeNeeds.Databases, tech.name) || slices.Contains(svc.RuntimeNeeds.Queues, tech.name)
					}
				}
				if !found {
					t.Fatal("lost technology from runtime needs")
				}
				if host == "store.retail.svc.cluster.local" {
					if len(res.Dependencies) != 1 || res.Dependencies[0].Producer != "store" || res.Dependencies[0].Source != "kubernetes:env" {
						t.Fatalf("missing or duplicated local address: %+v", res.Dependencies)
					}
				} else if len(res.Dependencies) > 0 {
					t.Fatalf("address outside the deployment matched local instance: %+v", res.Dependencies)
				}
			})
		}
	}
}

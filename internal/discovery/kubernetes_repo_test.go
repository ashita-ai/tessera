package discovery_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const repoService = `apiVersion: v1
kind: Service
metadata: {name: shop-public, namespace: retail}
spec: {selector: {app: inventory, track: stable}}
`
const repoWorkload = `apiVersion: apps/v1
kind: Deployment
metadata: {name: stock, namespace: retail}
spec:
  template:
    metadata: {labels: {app: inventory, track: stable}}
    spec: {containers: [{image: stock}]}
`

func TestRepositoryKubernetesAliases(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) { mustWriteFile(t, filepath.Join(root, name), body) }
	for _, dir := range []string{"deploy", "release"} {
		// A checked-in release can repeat the same mapping in different file order.
		write(dir+"/a-service.yaml", repoService)
		write(dir+"/b-app.yaml", repoWorkload)
	}
	write("services/stock/index.js", `app.get("/items/:id", handler)`)
	write("services/web/client.js", `fetch("http://shop-public.retail.svc.cluster.local/items/5")`)
	write("services/cart/client.js", `fetch(process.env.TARGET_URL + "/items/12")`)
	write("services/target/index.js", `app.get("/items/:id", handler)`)
	write("deploy/cart.yaml", `apiVersion: apps/v1
kind: Deployment
metadata: {name: cart, namespace: retail}
spec:
  template:
    spec:
      containers:
      - image: cart
        env: [{name: TARGET_URL, value: "http://shop-public:8000"}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: worker, namespace: other}
spec:
  template:
    spec:
      containers:
      - image: worker
        env: [{name: TARGET_URL, value: "http://shop-public:8000"}]
`)
	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var found, cart, envCall, web bool
	for _, node := range res.Services {
		if node.Name == "shop-public" {
			t.Fatal("alias counted as an application")
		}
		if node.Name == "stock" {
			found = slices.Equal(node.ServiceAliases, []string{"shop-public"})
		}
	}
	for _, edge := range res.Dependencies {
		if edge.Producer == "target" || edge.Producer == "shop-public" || edge.Consumer == "worker" {
			t.Fatal(edge)
		}
		if edge.Consumer == "cart" && edge.Producer == "stock" && edge.Source == "kubernetes:env" {
			cart = true
		}
		if edge.Consumer == "cart" && edge.Producer == "stock" && edge.OperationKey == "GET /items/{id}" {
			envCall = true
		}
		if edge.Consumer == "web" && edge.Producer == "stock" && edge.OperationKey == "GET /items/{id}" {
			web = true
		}
	}
	if !found || !cart || !envCall || !web {
		t.Fatalf("alias=%v env=%v operation=%v deps=%+v", found, cart, web, res.Dependencies)
	}
}

func TestRepositoryKubernetesKeepsUncertainServices(t *testing.T) {
	for _, tc := range []struct{ name, path, extra string }{
		{"rollout", "deploy/second.yaml", `apiVersion: apps/v1
kind: StatefulSet
metadata: {name: canary, namespace: retail}
spec: {template: {metadata: {labels: {app: inventory, track: stable}}}}`},
		{"unresolved overlay", "other/service.yaml", repoService},
		{"independent service", "services/shop-public/tessera.yaml", "service: shop-public"},
		{"compose app", "compose.yaml", "services: {shop-public: {image: another}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "deploy", "service.yaml"), repoService)
			mustWriteFile(t, filepath.Join(root, "deploy", "app.yaml"), repoWorkload)
			mustWriteFile(t, filepath.Join(root, tc.path), tc.extra)
			res, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, node := range res.Services {
				if len(node.ServiceAliases) > 0 {
					t.Fatal(node)
				}
				if node.Name == "shop-public" {
					found = true
				}
			}
			if !found {
				t.Fatal("lost independent Service")
			}
		})
	}
}

package discovery_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestDeepCodeAnalyzerZeroConfigPolyglotRepo(t *testing.T) {
	root := t.TempDir()

	// 1. Go service under services/orders-api (no tessera.yaml, no openapi.yaml!)
	mustWriteFile(t, filepath.Join(root, "services", "orders-api", "go.mod"), `
module github.com/acme/orders-api

go 1.22

require (
	github.com/jackc/pgx/v5 v5.5.0
	github.com/redis/go-redis/v9 v9.5.0
	github.com/twmb/franz-go v1.16.0
)
`)
	mustWriteFile(t, filepath.Join(root, "services", "orders-api", "main.go"), `package main

import (
	"net/http"
	"os"
)

func main() {
	_ = os.Getenv("DATABASE_URL")
	_ = os.Getenv("REDIS_URL")
	_ = os.Getenv("KAFKA_BROKERS")
	_ = os.Getenv("STRIPE_API_KEY")
	_ = os.Getenv("BILLING_SERVICE_URL")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", nil)
	mux.HandleFunc("POST /orders", nil)
	_ = "https://api.stripe.com/v1/charges"
}
`)

	// 2. TypeScript / Next.js service under services/web-app (no openapi.yaml!)
	mustWriteFile(t, filepath.Join(root, "services", "web-app", "package.json"), `{
  "name": "@acme/web-app",
  "dependencies": {
    "express": "^4.19.0",
    "ioredis": "^5.3.0"
  },
  "devDependencies": {
    "typescript": "^5.4.0"
  }
}`)
	mustWriteFile(t, filepath.Join(root, "services", "web-app", "src", "server.ts"), `
import express from 'express';
const app = express();
const ordersUrl = process.env.ORDERS_API_URL || 'http://orders-api:8080';
app.get('/api/cart/:id', () => {});
app.post('/api/checkout', () => {});
`)
	mustWriteFile(t, filepath.Join(root, "services", "web-app", "app", "api", "health", "route.ts"), `
export async function GET() {
  return new Response('ok');
}
`)

	// 3. Python FastAPI service under services/ml-scorer (no openapi.yaml!)
	mustWriteFile(t, filepath.Join(root, "services", "ml-scorer", "pyproject.toml"), `
[project]
name = "ml-scorer"
dependencies = [
  "fastapi>=0.110.0",
  "openai>=1.30.0",
  "qdrant-client>=1.9.0",
]
`)
	mustWriteFile(t, filepath.Join(root, "services", "ml-scorer", "main.py"), `
import os
from fastapi import FastAPI

app = FastAPI()
OPENAI_KEY = os.getenv("OPENAI_API_KEY")
QDRANT = os.environ["QDRANT_URL"]

@app.get("/health")
def health():
    return {"ok": True}

@app.post("/score")
def score():
    return {"score": 0.99}
`)

	// Initialize a git repo with real commits so InferredOwners works!
	if _, err := exec.LookPath("git"); err == nil {
		runCmd(t, root, "git", "init", "-b", "main")
		runCmd(t, root, "git", "config", "user.email", "alice@acme.dev")
		runCmd(t, root, "git", "config", "user.name", "Alice Engineer")
		runCmd(t, root, "git", "add", ".")
		runCmd(t, root, "git", "commit", "-m", "initial polyglot services")
	}

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}

	svcMap := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		svcMap[s.Name] = s
	}

	// Check Go service
	orders, ok := svcMap["orders-api"]
	if !ok {
		t.Fatalf("expected orders-api discovered, got: %+v", res.Services)
	}
	if orders.Kind != domain.NodeService || orders.Language != "go" {
		t.Fatalf("expected orders-api kind=service lang=go, got kind=%s lang=%s", orders.Kind, orders.Language)
	}
	if orders.RuntimeNeeds == nil {
		t.Fatalf("expected RuntimeNeeds populated for orders-api")
	}
	for _, route := range []string{"GET /orders/{id}", "POST /orders"} {
		if !slices.Contains(orders.RuntimeNeeds.ExposedRoutes, route) {
			t.Errorf("expected route %q in orders-api, got %v", route, orders.RuntimeNeeds.ExposedRoutes)
		}
	}
	for _, db := range []string{"postgres", "redis"} {
		if !slices.Contains(orders.RuntimeNeeds.Databases, db) {
			t.Errorf("expected database %q in orders-api, got %v", db, orders.RuntimeNeeds.Databases)
		}
	}
	if !slices.Contains(orders.RuntimeNeeds.Queues, "kafka") {
		t.Errorf("expected queue kafka in orders-api, got %v", orders.RuntimeNeeds.Queues)
	}
	if !slices.Contains(orders.RuntimeNeeds.ExternalAPIs, "stripe-api") {
		t.Errorf("expected external API stripe-api in orders-api, got %v", orders.RuntimeNeeds.ExternalAPIs)
	}
	for _, ev := range []string{"DATABASE_URL", "REDIS_URL", "KAFKA_BROKERS", "STRIPE_API_KEY"} {
		if !slices.Contains(orders.RuntimeNeeds.EnvVars, ev) {
			t.Errorf("expected env var %q in orders-api, got %v", ev, orders.RuntimeNeeds.EnvVars)
		}
	}
	if _, err := exec.LookPath("git"); err == nil {
		if !slices.Contains(orders.RuntimeNeeds.InferredOwners, "Alice Engineer") {
			t.Errorf("expected git contributor 'Alice Engineer' in InferredOwners, got %v", orders.RuntimeNeeds.InferredOwners)
		}
	}

	// Check TypeScript / Next.js service
	web, ok := svcMap["web-app"]
	if !ok || web.Language != "typescript" || web.RuntimeNeeds == nil {
		t.Fatalf("expected web-app typescript service with RuntimeNeeds, got %+v", web)
	}
	for _, route := range []string{"GET /api/cart/{id}", "POST /api/checkout", "GET /api/health"} {
		if !slices.Contains(web.RuntimeNeeds.ExposedRoutes, route) {
			t.Errorf("expected route %q in web-app, got %v", route, web.RuntimeNeeds.ExposedRoutes)
		}
	}
	if !slices.Contains(web.Dependencies, "orders-api") {
		t.Errorf("expected web-app -> orders-api dependency, got %v", web.Dependencies)
	}

	// Check Python FastAPI service
	ml, ok := svcMap["ml-scorer"]
	if !ok || ml.Language != "python" || ml.RuntimeNeeds == nil {
		t.Fatalf("expected ml-scorer python service with RuntimeNeeds, got %+v", ml)
	}
	for _, route := range []string{"GET /health", "POST /score"} {
		if !slices.Contains(ml.RuntimeNeeds.ExposedRoutes, route) {
			t.Errorf("expected route %q in ml-scorer, got %v", route, ml.RuntimeNeeds.ExposedRoutes)
		}
	}
	if !slices.Contains(ml.RuntimeNeeds.Databases, "qdrant") || !slices.Contains(ml.RuntimeNeeds.ExternalAPIs, "openai-api") {
		t.Errorf("expected qdrant & openai-api in ml-scorer needs, got %+v", ml.RuntimeNeeds)
	}

	// Verify first-class infra nodes were auto-created with proper kinds
	for name, wantKind := range map[string]domain.NodeKind{
		"postgres":   domain.NodeDatabase,
		"redis":      domain.NodeDatabase,
		"qdrant":     domain.NodeDatabase,
		"kafka":      domain.NodeQueue,
		"stripe-api": domain.NodeExternal,
		"openai-api": domain.NodeExternal,
	} {
		n, exists := svcMap[name]
		if !exists || n.Kind != wantKind {
			t.Errorf("expected infra node %q with kind=%s, got exists=%v node=%+v", name, wantKind, exists, n)
		}
	}

	// Verify draft OpenAPI 3.0.3 specs were synthesized and parse cleanly with Tessera's OpenAPI engine
	if len(res.Specs) != 3 {
		t.Fatalf("expected 3 synthesized OpenAPI specs (orders-api, web-app, ml-scorer), got %d: %+v", len(res.Specs), res.Specs)
	}
	oaEngine := openapi.New()
	for _, sp := range res.Specs {
		if sp.InterfaceName != "inferred-http" {
			t.Errorf("expected interface inferred-http, got %q", sp.InterfaceName)
		}
		parsed, err := oaEngine.Parse(sp.Content)
		if err != nil || len(parsed.Operations) == 0 {
			t.Errorf("synthesized spec for %s failed to parse: err=%v spec=\n%s", sp.ServiceName, err, sp.Content)
		}
	}

	// Import into an EMPTY store with ownerTeamID="" -> verify ZERO fake teams created!
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	reg := engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
	coord := coordinator.New(st, reg, nil, false)
	syncer := discovery.NewGitSyncer(st, coord, filepath.Join(t.TempDir(), "cache"), nil)

	scanResp, err := syncer.ScanAndImport(ctx, root, "", true, true)
	if err != nil {
		t.Fatalf("ScanAndImport failed: %v", err)
	}
	if !scanResp.Imported || scanResp.Report == nil || scanResp.Report.ContractsPublished != 3 {
		t.Fatalf("expected 3 synthesized contracts published, got %+v", scanResp.Report)
	}
	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) != 0 {
		t.Fatalf("expected 0 fake teams created during zero-config import, got %d", len(teams))
	}
	allNodes, err := st.ListServices(ctx, store.ServiceFilter{Limit: 100})
	if err != nil || len(allNodes) < 9 {
		t.Fatalf("expected >=9 nodes persisted (3 services + 6 infra), got %d", len(allNodes))
	}
}

func TestComposeCompleteAndViteFrontendDetection(t *testing.T) {
	root := t.TempDir()

	// docker-compose.complete.yml with one-shot alpine helper, timescale, qdrant, ollama, nli, main app
	mustWriteFile(t, filepath.Join(root, "docker-compose.complete.yml"), `
services:
  keygen:
    image: alpine:3.21
    restart: "no"
    command: ["sh", "-c", "echo init"]
  postgres:
    image: timescale/timescaledb-ha:pg18
    restart: unless-stopped
  qdrant:
    image: qdrant/qdrant:v1.13.6
    restart: unless-stopped
  ollama:
    image: ollama/ollama
    restart: unless-stopped
  nli:
    build:
      context: ./services/nli
  backend:
    build:
      context: .
    depends_on:
      - postgres
      - qdrant
      - keygen
    environment:
      DATABASE_URL: postgres://user:pass@postgres:5432/app?sslmode=disable
      QDRANT_URL: http://qdrant:6333
      OLLAMA_URL: http://ollama:11434
      NLI_URL: http://nli:5000
`)
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module github.com/acme/backend\n\ngo 1.22\n")
	mustWriteFile(t, filepath.Join(root, "services", "nli", "requirements.txt"), "fastapi\n")
	mustWriteFile(t, filepath.Join(root, "services", "nli", "app.py"), `
from fastapi import FastAPI
app = FastAPI()
@app.post("/score")
def score():
    return {}
`)
	mustWriteFile(t, filepath.Join(root, "ui", "package.json"), `{"name": "ui", "devDependencies": {"typescript": "^5.0.0", "vite": "^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "ui", "vite.config.ts"), `
export default {
  server: { proxy: { "/v1": "http://localhost:8080" } }
};
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}

	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}

	if _, hasKeygen := byName["keygen"]; hasKeygen {
		t.Fatalf("expected one-shot alpine keygen container to be skipped")
	}
	if byName["postgres"].Kind != domain.NodeDatabase {
		t.Fatalf("expected timescale postgres to be NodeDatabase, got %+v", byName["postgres"])
	}
	if byName["qdrant"].Kind != domain.NodeDatabase {
		t.Fatalf("expected qdrant to be NodeDatabase, got %+v", byName["qdrant"])
	}
	if byName["ui"].Language != "typescript" {
		t.Fatalf("expected ui service detected as typescript, got %+v", byName["ui"])
	}

	depPairs := map[string]bool{}
	for _, d := range res.Dependencies {
		depPairs[d.Consumer+"->"+d.Producer] = true
	}
	for _, want := range []string{"backend->postgres", "backend->qdrant", "backend->ollama", "backend->nli", "ui->backend"} {
		if !depPairs[want] {
			t.Errorf("expected inferred edge %s, got %+v", want, depPairs)
		}
	}
}

func TestParseDockerAndKubernetesLiveInfra(t *testing.T) {
	dockerJSON := `[
	  {
	    "Id": "aaa111",
	    "Name": "/shop-orders-1",
	    "Config": {
	      "Image": "acme/orders:v1",
	      "Env": [
	        "DATABASE_URL=postgres://user:secret@orders-db:5432/orders",
	        "REDIS_HOST=cache",
	        "KAFKA_BROKERS=events:9092",
	        "STRIPE_API_KEY=sk_test_123"
	      ],
	      "Labels": {
	        "com.docker.compose.project": "shop",
	        "com.docker.compose.service": "orders-api",
	        "owner": "commerce-team"
	      }
	    },
	    "HostConfig": {"RestartPolicy": {"Name": "unless-stopped"}}
	  },
	  {
	    "Id": "bbb222",
	    "Name": "/shop-orders-db-1",
	    "Config": {
	      "Image": "postgres:16-alpine",
	      "Labels": {"com.docker.compose.project": "shop", "com.docker.compose.service": "orders-db"}
	    },
	    "HostConfig": {"RestartPolicy": {"Name": "unless-stopped"}}
	  },
	  {
	    "Id": "ccc333",
	    "Name": "/shop-cache-1",
	    "Config": {
	      "Image": "redis:7-alpine",
	      "Labels": {"com.docker.compose.project": "shop", "com.docker.compose.service": "cache"}
	    },
	    "HostConfig": {"RestartPolicy": {"Name": "unless-stopped"}}
	  },
	  {
	    "Id": "ddd444",
	    "Name": "/shop-events-1",
	    "Config": {
	      "Image": "redpanda/redpanda:latest",
	      "Labels": {"com.docker.compose.project": "shop", "com.docker.compose.service": "events"}
	    },
	    "HostConfig": {"RestartPolicy": {"Name": "unless-stopped"}}
	  }
	]`

	dRes, err := discovery.ParseDockerInspectJSON([]byte(dockerJSON))
	if err != nil {
		t.Fatalf("ParseDockerInspectJSON failed: %v", err)
	}
	dNodes := map[string]domain.NodeKind{}
	for _, n := range dRes.Nodes {
		dNodes[n.Name] = n.Kind
	}
	if dNodes["orders-api"] != domain.NodeService || dNodes["orders-db"] != domain.NodeDatabase || dNodes["cache"] != domain.NodeDatabase || dNodes["events"] != domain.NodeQueue || dNodes["stripe-api"] != domain.NodeExternal {
		t.Fatalf("unexpected docker node kinds: %+v", dNodes)
	}
	dEdges := map[string]bool{}
	for _, e := range dRes.Edges {
		dEdges[e.Consumer+"->"+e.Producer] = true
	}
	for _, want := range []string{"orders-api->orders-db", "orders-api->cache", "orders-api->events", "orders-api->stripe-api"} {
		if !dEdges[want] {
			t.Errorf("expected docker edge %s, got %+v", want, dEdges)
		}
	}

	k8sJSON := `{
	  "items": [
	    {
	      "kind": "Deployment",
	      "metadata": {"name": "checkout-svc", "namespace": "prod", "labels": {"team": "commerce"}},
	      "spec": {
	        "template": {
	          "spec": {
	            "containers": [{
	              "name": "checkout",
	              "image": "acme/checkout:v2",
	              "env": [
	                {"name": "ORDERS_URL", "value": "http://orders-api.prod.svc.cluster.local:8080"},
	                {"name": "REDIS_URL", "value": "redis://redis-main:6379"}
	              ]
	            }]
	          }
	        }
	      }
	    },
	    {
	      "kind": "Deployment",
	      "metadata": {"name": "orders-api", "namespace": "prod", "labels": {"owner": "platform"}},
	      "spec": {
	        "template": {
	          "spec": {
	            "containers": [{"name": "orders", "image": "acme/orders:v1"}]
	          }
	        }
	      }
	    },
	    {
	      "kind": "StatefulSet",
	      "metadata": {"name": "redis-main", "namespace": "prod"},
	      "spec": {
	        "template": {
	          "spec": {
	            "containers": [{"name": "redis", "image": "redis:7"}]
	          }
	        }
	      }
	    }
	  ]
	}`

	kRes, err := discovery.ParseKubernetesListJSON([]byte(k8sJSON), "")
	if err != nil {
		t.Fatalf("ParseKubernetesListJSON failed: %v", err)
	}
	kNodes := map[string]domain.InfraNode{}
	for _, n := range kRes.Nodes {
		kNodes[n.Name] = n
	}
	if kNodes["redis-main"].Kind != domain.NodeDatabase {
		t.Fatalf("expected redis-main StatefulSet as NodeDatabase, got %+v", kNodes["redis-main"])
	}
	if !slices.Contains(kNodes["checkout-svc"].InferredOwners, "commerce") {
		t.Fatalf("expected k8s label owner 'commerce', got %+v", kNodes["checkout-svc"].InferredOwners)
	}
	kEdges := map[string]bool{}
	for _, e := range kRes.Edges {
		kEdges[e.Consumer+"->"+e.Producer] = true
	}
	for _, want := range []string{"checkout-svc->orders-api", "checkout-svc->redis-main"} {
		if !kEdges[want] {
			t.Errorf("expected k8s edge %s, got %+v", want, kEdges)
		}
	}
}

func TestComposeEvidenceIsStableAcrossEquivalentMappings(t *testing.T) {
	root := t.TempDir()
	for _, vars := range []string{"ZETA_URL: http://catalog:8080\n      ALPHA_URL: http://catalog:9090", "ALPHA_URL: http://catalog:9090\n      ZETA_URL: http://catalog:8080"} {
		mustWriteFile(t, filepath.Join(root, "compose.yaml"), "services:\n  catalog:\n    image: example/catalog\n  ordering:\n    image: example/ordering\n    environment:\n      "+vars+"\n")
		result, err := discovery.AutoDetect(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		var evidence []string
		for _, dep := range result.Dependencies {
			if dep.Consumer == "ordering" && dep.Producer == "catalog" && dep.Source == "docker-compose:env" {
				evidence = append(evidence, dep.Evidence)
			}
		}
		if !slices.Equal(evidence, []string{"env:ALPHA_URL"}) {
			t.Fatalf("unstable environment evidence: %v", evidence)
		}
	}
}

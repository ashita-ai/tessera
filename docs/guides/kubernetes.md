# Kubernetes Discovery

Tessera can map Kubernetes workloads, Services, and ConfigMap-backed connections without running inside your cluster or requiring broad cluster credentials.

Choose the workflow that fits your environment:

| Approach | Cluster Access Needed? | Best For |
|---|---|---|
| **Local manifest / Helm preview** (`explore --k8s` / `discover k8s --file`) | None | Reviewing charts, Kustomize overlays, and raw YAML offline |
| **Repository scan** (`tessera explore .` / `tessera scan .`) | None | Pairing checked-in Kubernetes manifests and ConfigMaps with source code |
| **Workstation snapshot import** (`discover k8s --import-local`) | Local `kubectl` only | Pushing a sanitized namespace map to a containerized Tessera server |
| **Server-side cluster discovery** (`discover k8s --import` or Web UI) | Server `kubectl` | Persistent servers with read-only cluster access |

---

## 1. Preview Rendered Charts & Manifests Offline

Pipe a rendered Helm chart or Kustomize overlay directly into Tessera—nothing is written to disk and no cluster is contacted:

```bash
# Interactive local browser map
helm template my-app ./chart --namespace shop | tessera explore --k8s - -n shop

# Terminal table or JSON
helm template my-app ./chart --namespace shop | tessera discover k8s --file - -n shop
tessera discover k8s --file manifests.yaml -n shop --format json
```

- Accepts multi-document YAML or JSON Lists up to **32 MiB**.
- `-n` / `--namespace` filters the preview and supplies the default namespace for documents that omit one (otherwise `default`).
- Ignores `Secret` and `ConfigMap` payloads (counts Secret env references without resolving their values). Keep rendered output private if your chart embeds sensitive values.
- File previews cannot be combined with `--context`, `--import`, or `--import-local`.

---

## 2. Repository Scan With Checked-In ConfigMaps

When you run `tessera explore .` or `tessera scan .` on a repository containing Kubernetes manifests:

- Tessera groups a `Service` with its `Deployment`, `StatefulSet`, or `DaemonSet` when the selector matches **one** workload in the same directory and namespace (`service_aliases` in JSON output).
- It matches literal environment lookups in Go, JS/TS, Python, and Java code to a Kubernetes `Service` via checked-in `ConfigMap`s (`envFrom` prefixes and `configMapKeyRef`) in the same directory and namespace.
- It skips manifests inside `testdata`, `__tests__`, `fixtures`, and sibling files listed only as Kustomize patches. (Render Kustomize overlays first and pipe to `explore --k8s -` for exact overlay resources.)
- Credentials and URL paths are stripped; ConfigMaps and Secrets are never fetched from a cluster.

---

## 3. Import From Your Workstation (`--import-local`)

The minimal Tessera Docker image intentionally omits `kubectl`. To populate a containerized Tessera server without giving it cluster credentials, preview from your workstation and upload the sanitized map:

```bash
# Preview locally first
tessera discover k8s --context dev --namespace shop

# Upload sanitized workload identities, Service bindings, and inferred links
TESSERA_API_KEY="$ADMIN_KEY" tessera discover k8s \
  --context dev --namespace shop \
  --import-local --server https://tessera.internal
```

- **What leaves your workstation**: workload identities, Service bindings, node kinds, reference counts, and inferred links. Raw manifests, env vars, container images, labels, and kubeconfig stay local.
- **Permissions**: Your `kubectl` context only needs `list` on `Services`, `Deployments`, `StatefulSets`, and `DaemonSets` in the target namespace (no `Secret` or `ConfigMap` access). Omitting `--namespace` queries all non-system namespaces.
- **Replacement semantics**: Replacing a namespace updates its bindings and inferred dependencies atomically (requires an `admin` API key when auth is enabled). Keep separate clusters with overlapping names in separate Tessera stores.
- **Server-side import**: If your Tessera server has `kubectl` and cluster access, pass `--import` (or use **Discover → Kubernetes** in the web UI) to run `kubectl` on the server instead.

---

## 4. Connect OpenTelemetry Traces to Kubernetes Workloads

When workloads export OpenTelemetry spans to Tessera (via an in-cluster Collector with network access to `:4317` or `/v1/traces`), include standard [Kubernetes resource attributes](https://opentelemetry.io/docs/specs/semconv/resource/k8s/):

- Tessera matches `k8s.namespace.name` + `k8s.deployment.name` (or `k8s.statefulset.name` / `k8s.daemonset.name`) to the imported workload, falling back to `service.name`.
- Uncorrelated client spans pointing to cluster DNS names (like `api.shop.svc.cluster.local`, or short `api` within the caller's namespace) resolve to the workload selected by that Kubernetes Service.
- Repository scans can supply Service DNS aliases before the first cluster import; a completed cluster import takes precedence for its namespace. Reimport after changing selectors so new spans pick up the updated mapping.

For local `tessera explore --k8s` previews on your workstation, point local apps at the printed loopback address:

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:9440/v1/traces
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf
```

See [OpenTelemetry Setup](otel-setup.md) for Collector and SDK examples.

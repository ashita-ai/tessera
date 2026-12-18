package api

import "net/http"

func (s *Server) handleDocsHTML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(apiDocsHTML))
}

func (s *Server) handleOpenAPIYAML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(tesseraOpenAPIYAML))
}

const apiDocsHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Tessera v2 — API Reference</title>
<style>
  :root {
    --bg: #09090b;
    --surface: #111114;
    --card: #18181b;
    --border: #27272a;
    --text: #f4f4f5;
    --muted: #a1a1aa;
    --accent: #5eead4;
    --accent-dim: rgba(94, 234, 212, 0.12);
    --get: #38bdf8;
    --post: #5eead4;
    --patch: #fbbf24;
    --delete: #f87171;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    background: var(--bg);
    color: var(--text);
    font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    line-height: 1.55;
  }
  a { color: var(--accent); text-decoration: none; }
  a:hover { text-decoration: underline; }
  code, pre {
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  }
  .layout {
    display: grid;
    grid-template-columns: 260px 1fr;
    min-height: 100vh;
  }
  @media (max-width: 900px) {
    .layout { grid-template-columns: 1fr; }
    aside { position: static !important; height: auto !important; border-right: none !important; border-bottom: 1px solid var(--border); }
  }
  aside {
    position: sticky;
    top: 0;
    height: 100vh;
    overflow-y: auto;
    background: var(--surface);
    border-right: 1px solid var(--border);
    padding: 24px 18px;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    font-weight: 700;
    font-size: 16px;
    letter-spacing: -0.01em;
    margin-bottom: 6px;
  }
  .brand-dot {
    width: 10px;
    height: 10px;
    border-radius: 3px;
    background: var(--accent);
    box-shadow: 0 0 12px var(--accent);
  }
  .sub {
    color: var(--muted);
    font-size: 12px;
    margin-bottom: 20px;
  }
  .nav-group { margin-bottom: 18px; }
  .nav-title {
    font-size: 11px;
    text-transform: uppercase;
    letter-spacing: 0.08em;
    color: var(--muted);
    margin-bottom: 6px;
  }
  .nav-link {
    display: block;
    padding: 5px 8px;
    border-radius: 6px;
    font-size: 13px;
    color: #d4d4d8;
  }
  .nav-link:hover {
    background: var(--card);
    color: var(--accent);
    text-decoration: none;
  }
  main {
    max-width: 980px;
    padding: 36px 40px 80px;
  }
  h1 {
    font-size: 28px;
    letter-spacing: -0.02em;
    margin: 0 0 8px;
  }
  h2 {
    font-size: 19px;
    margin: 36px 0 14px;
    padding-bottom: 8px;
    border-bottom: 1px solid var(--border);
    color: var(--text);
  }
  p { color: var(--muted); margin: 0 0 14px; font-size: 14px; }
  .pill-row {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    margin: 18px 0 28px;
  }
  .pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 12px;
    border-radius: 999px;
    background: var(--card);
    border: 1px solid var(--border);
    font-size: 12px;
    color: var(--text);
  }
  .pill.accent {
    background: var(--accent-dim);
    border-color: rgba(94, 234, 212, 0.35);
    color: var(--accent);
  }
  .endpoint {
    background: var(--card);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 14px 16px;
    margin-bottom: 12px;
  }
  .ep-head {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
    margin-bottom: 6px;
  }
  .method {
    display: inline-block;
    min-width: 60px;
    text-align: center;
    padding: 2px 8px;
    border-radius: 5px;
    font-size: 11px;
    font-weight: 700;
    letter-spacing: 0.04em;
    font-family: ui-monospace, SFMono-Regular, monospace;
  }
  .GET    { background: rgba(56, 189, 248, 0.14); color: var(--get); }
  .POST   { background: rgba(94, 234, 212, 0.14); color: var(--post); }
  .PATCH  { background: rgba(251, 191, 36, 0.14); color: var(--patch); }
  .DELETE { background: rgba(248, 113, 113, 0.14); color: var(--delete); }
  .path {
    font-size: 14px;
    font-weight: 600;
    color: var(--text);
  }
  .desc {
    font-size: 13px;
    color: var(--muted);
    margin: 0;
  }
  pre {
    background: #0d0d10;
    border: 1px solid var(--border);
    border-radius: 8px;
    padding: 12px 14px;
    overflow-x: auto;
    font-size: 12px;
    color: #e4e4e7;
    margin: 10px 0 0;
  }
</style>
</head>
<body>
<div class="layout">
  <aside>
    <div class="brand"><span class="brand-dot"></span> Tessera v2 API</div>
    <div class="sub">Service Topology &amp; Native Contracts</div>
    <div class="nav-group">
      <div class="nav-title">Overview</div>
      <a class="nav-link" href="#overview">Authentication &amp; Spec</a>
      <a class="nav-link" href="#health">Health &amp; Stats</a>
    </div>
    <div class="nav-group">
      <div class="nav-title">Auto-Discovery &amp; Repos</div>
      <a class="nav-link" href="#repos">Repositories &amp; Git Sync</a>
      <a class="nav-link" href="#discovery">Scan, Promote &amp; Simulate</a>
    </div>
    <div class="nav-group">
      <div class="nav-title">Catalog &amp; Contracts</div>
      <a class="nav-link" href="#teams">Teams</a>
      <a class="nav-link" href="#services">Services &amp; Interfaces</a>
      <a class="nav-link" href="#contracts">Contracts, Check &amp; Diff</a>
      <a class="nav-link" href="#changesets">Atomic ChangeSets</a>
    </div>
    <div class="nav-group">
      <div class="nav-title">Topology &amp; Protocols</div>
      <a class="nav-link" href="#topology">Topology, Blast Radius &amp; Drift</a>
      <a class="nav-link" href="#otlp">OTLP Trace Receiver</a>
      <a class="nav-link" href="#mcp">MCP Server (AI Agents)</a>
      <a class="nav-link" href="#admin">Audit, API Keys &amp; Webhooks</a>
    </div>
  </aside>
  <main>
    <section id="overview">
      <h1>Tessera v2 API Reference</h1>
      <p>Single-binary service topology mapping and protocol-native contract coordination across OpenAPI, gRPC/Protobuf, and GraphQL.</p>
      <div class="pill-row">
        <a class="pill accent" href="/openapi.yaml">Download OpenAPI 3.0.3 Spec (/openapi.yaml)</a>
        <a class="pill" href="/">Open Web Topology Explorer</a>
        <span class="pill">Auth: <code>X-API-Key</code> or <code>Authorization: Bearer</code></span>
        <span class="pill">OTLP/HTTP: <code>POST /v1/traces</code></span>
        <span class="pill">MCP: <code>POST /mcp</code></span>
      </div>
    </section>

    <section id="health">
      <h2>Health &amp; Platform Stats</h2>
      <div class="endpoint">
        <div class="ep-head"><span class="method GET">GET</span><code class="path">/healthz</code></div>
        <p class="desc">Database connectivity probe returning server version and active SQL dialect (<code>sqlite</code> or <code>postgres</code>).</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/stats</code></div>
        <p class="desc">Aggregated workspace counters: <code>teams</code>, <code>services</code>, <code>interfaces</code>, <code>contracts</code>, <code>repos</code>, <code>pending_changesets</code>, <code>drift_findings</code>, <code>observed_calls</code>, and <code>dependencies</code>.</p>
      </div>
    </section>

    <section id="repos">
      <h2>Repositories &amp; Git Sync</h2>
      <div class="endpoint">
        <div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/repos</code></div>
        <p class="desc">List all registered Git repositories and local workspaces with last sync status, commit SHA, and summary.</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/repos</code></div>
        <p class="desc">Register a Git URL (<code>https://</code>, <code>git@</code>, <code>file://</code>) or local directory path for continuous contract and dependency auto-discovery.</p>
        <pre>curl -X POST /api/v1/repos -H 'Content-Type: application/json' -d '{
  "name": "acme/commerce-platform",
  "git_url": "https://github.com/acme/commerce-platform.git",
  "default_branch": "main",
  "owner_team_id": "&lt;team-id&gt;",
  "sync_enabled": true,
  "poll_interval_seconds": 300
}'</pre>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/repos/{id}</code></div>
        <p class="desc">Retrieve repository configuration and latest <code>SyncReport</code>.</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method PATCH">PATCH</span><code class="path">/api/v1/repos/{id}</code></div>
        <p class="desc">Update repository branch, spec paths, sync toggle, owner team, or poll interval.</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method DELETE">DELETE</span><code class="path">/api/v1/repos/{id}</code></div>
        <p class="desc">Soft-delete a registered repository.</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/repos/{id}/sync</code></div>
        <p class="desc">Immediately clone/pull, auto-detect services (<code>tessera.yaml</code>, <code>docker-compose.yml</code>, Kubernetes manifests, directory conventions), publish discovered specs, infer static dependencies, and create atomic ChangeSets on breaking diffs.</p>
      </div>
    </section>

    <section id="discovery">
      <h2>Auto-Discovery Tools</h2>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/discover/scan</code></div>
        <p class="desc">Scan any local directory path for services, OpenAPI/gRPC/GraphQL specs, <code>CODEOWNERS</code>, and static dependencies. Set <code>"auto_import": true</code> to persist them immediately.</p>
        <pre>curl -X POST /api/v1/discover/scan -H 'Content-Type: application/json' \
  -d '{"path": "/path/to/repo", "auto_import": true}'</pre>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/discover/k8s/snapshot</code></div>
        <p class="desc">Replace the Kubernetes bindings and inferred links for one namespace. Use the CLI on a workstation with kubectl access. This sends a derived map and keeps raw manifests local. An authenticated server requires an admin key.</p>
        <pre>tessera discover k8s --context dev -n shop --import-local</pre>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/discover/promote-edge</code></div>
        <p class="desc">Create a declaration from an observed or inferred call. Use <code>interface_id</code> to limit its scope. Concrete paths resolve to a unique matching contract template. Existing declarations return HTTP 409 and retain their fields.</p>
      </div>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/discover/simulate-trace</code></div>
        <p class="desc">Generate and ingest a realistic correlated <code>CLIENT → SERVER</code> OTLP trace batch through the embedded OTLP receiver. All body fields are optional and fall back to realistic defaults.</p>
        <pre>curl -X POST /api/v1/discover/simulate-trace -H 'Content-Type: application/json' \
  -d '{"consumer_service":"web-bff","producer_service":"orders-api","operation":"GET /orders/{id}","protocol":"openapi","latency_ms":38.4,"status_code":200}'</pre>
      </div>
    </section>

    <section id="teams">
      <h2>Teams</h2>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/teams</code></div><p class="desc">List all engineering teams.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/teams</code></div><p class="desc">Create an engineering team with optional Slack channel and webhook URL.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/teams/{id}</code></div><p class="desc">Fetch a team by ID.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method PATCH">PATCH</span><code class="path">/api/v1/teams/{id}</code></div><p class="desc">Update team metadata or notification routing.</p></div>
    </section>

    <section id="services">
      <h2>Services &amp; Interfaces</h2>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/services</code></div><p class="desc">List services with optional <code>team_id</code>, <code>environment</code>, and <code>q</code> search filters.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/services</code></div><p class="desc">Register a service with owner team, tier, and OpenTelemetry service name.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/services/{id}</code></div><p class="desc">Fetch service detail (by UUID, name, or OTel name) including active contracts, upstream/downstream edges, and observed operations.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method PATCH">PATCH</span><code class="path">/api/v1/services/{id}</code></div><p class="desc">Update service properties.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method DELETE">DELETE</span><code class="path">/api/v1/services/{id}</code></div><p class="desc">Soft-delete a service.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/services/{id}/interfaces</code></div><p class="desc">List protocol-typed interfaces exposed by a service.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/services/{id}/interfaces</code></div><p class="desc">Create a new interface (<code>openapi</code>, <code>grpc</code>, <code>graphql</code>, <code>asyncapi</code>, <code>json_schema</code>).</p></div>
    </section>

    <section id="contracts">
      <h2>Contracts, PR Gate Check &amp; Stateless Diff</h2>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/services/{id}/check</code></div><p class="desc">Preview compatibility and consumer impact. For edits, include <code>expected_contract_id</code> on each interface to match the revision you opened. An empty string expects no active revision. The result includes a <code>check_token</code> and <code>checked_interfaces</code> with baseline IDs and candidate digests.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/services/{id}/publish</code></div><p class="desc">Use <code>view=brief</code> for IDs and receipt references. Publish contracts atomically (201) or open a blocking ChangeSet (202). To require the reviewed outcome, resend the same interfaces and force setting with the top-level <code>check_token</code> from your preview. On HTTP 409 <code>CHECK_STALE</code>, compare your draft with the current contract and check again.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/interfaces/{id}/contracts</code></div><p class="desc">List version history for a service interface.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/contracts/{id}</code></div><p class="desc">Retrieve an immutable published contract revision.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/contracts/{id}/release</code></div><p class="desc">Retrieve the recorded decision and evidence for the entire publication. Use <code>/api/v1/releases/{id}</code> for an exact receipt ID.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/contracts/{id}/release-status</code></div><p class="desc">Recheck published versions, owners and current consumer requirements. Read <code>current</code> and <code>holds</code> even on HTTP 200. Use <code>tessera release gate</code> to enforce independent deployment requirements.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/contracts/{id}/transition</code></div><p class="desc">Preview a direct deployment with one <code>from_contract_id</code> or <code>initial_interface</code> per interface.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/contracts/{id}/rollout</code></div><p class="desc">As the producer team, open a separate rollout review pinned to the preview. Read it with GET. Each consumer responds at <code>/rollout/respond</code>. Run <code>release gate --rollout-sha256</code> before deployment.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/diff</code></div><p class="desc">Stateless protocol-native diff between any two OpenAPI, Protobuf, or GraphQL specs (plus optional SLO guarantees).</p></div>
    </section>

    <section id="changesets">
      <h2>Atomic ChangeSets &amp; Acknowledgments</h2>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/services/{id}/pending-reviews</code></div><p class="desc">Page through proposals that named this consumer when opened. Supply its service ID. Continue with <code>after_id</code> from <code>next_after_id</code>.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/changesets/{id}/consumers/{consumerID}</code></div><p class="desc">Read this consumer’s current assignment, response ID, conditions and next check. Another team can respond after this snapshot.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/changesets</code></div><p class="desc">Search with <code>q</code> and filter by <code>service_id</code> or <code>status</code> before pagination.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/changesets/{id}</code></div><p class="desc">Inspect migration plans, consumer responses, traffic coverage gaps and changes since the review began.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/changesets/{id}/release</code></div><p class="desc">Retrieve the publication, or pass <code>?phase=proposed</code> for the original proposal.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/approve-with-evidence</code></div><p class="desc">Send <code>approved</code> or <code>ready</code> with signed checks in <code>attestations</code> and the previous acknowledgment ID or <code>none</code>.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/acknowledge</code></div><p class="desc">Using a key for the consumer team, record a service response (<code>approved</code>, <code>migrating</code>, or <code>blocked</code>). Auto-publishes the ChangeSet once all blocking consumers approve and there are no traffic coverage gaps. Keep <code>publication_receipt</code> from the publishing response. Use <code>view=brief</code> to omit contract bodies.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/finalize</code></div><p class="desc">Publish as the producer team after consumer consent. Supply <code>finalization_token</code> from the current review’s <code>next_action</code>. Recheck the review on 409.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/force-publish</code></div><p class="desc">Admin override to publish a pending ChangeSet with a mandatory audit-logged reason.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/refresh</code></div><p class="desc">As the producer team or an administrator, replace a pending ChangeSet after consumer impact changes. The new review starts without approvals. For a newer contract, preview a rebase.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/rebase/preview</code></div><p class="desc">Compare the proposed and published edits. Review overlapping paths, merged specifications and current callers before replacing a stale review.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/rebase</code></div><p class="desc">Supply the preview token and the same choices to create a new pending review. This withdraws the previous review and never publishes.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/changesets/{id}/withdraw</code></div><p class="desc">Withdraw a pending ChangeSet as the producer team or an administrator.</p></div>
    </section>

    <section id="topology">
      <h2>Topology, Blast Radius &amp; Drift</h2>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/topology</code></div><p class="desc">Live service dependency graph fusing declared, static, and OTLP-observed edges with call counts and p99 latency.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/topology/blast-radius/{id}</code></div><p class="desc">Transitive downstream blast-radius BFS traversal (optional <code>operation</code> and <code>depth</code> query params).</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/topology/drift</code></div><p class="desc">Contract-vs-reality drift report: shadow operations, zombie endpoints, undeclared consumers, stale dependencies, and SLO breaches.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/dependencies</code></div><p class="desc">List directed dependency edges filterable by <code>consumer_service_id</code> and <code>producer_service_id</code>. For a single producer, <code>view=impact</code> returns compact dependency evidence. <code>view=plan</code> adds active contract IDs and operation keys.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/dependencies</code></div><p class="desc">Declare a consumer → producer dependency. Include <code>expected_updated_at</code> with the original timestamp when editing or an empty string when creating. Send <code>used_fields: []</code> for full coverage.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method DELETE">DELETE</span><code class="path">/api/v1/dependencies/{id}</code></div><p class="desc">Remove a dependency. Pass <code>expected_updated_at</code> in the query to guard against concurrent edits.</p></div>
    </section>

    <section id="otlp">
      <h2>Embedded OTLP Trace Receiver</h2>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/v1/traces</code></div>
        <p class="desc">Standard OTLP/HTTP trace ingestion accepting both <code>application/x-protobuf</code> and <code>application/json</code> <code>ExportTraceServiceRequest</code> payloads. OTLP/gRPC also listens on <code>:4317</code> by default.</p>
      </div>
    </section>

    <section id="mcp">
      <h2>Embedded MCP Server (JSON-RPC 2.0)</h2>
      <div class="endpoint">
        <div class="ep-head"><span class="method POST">POST</span><code class="path">/mcp</code></div>
        <p class="desc">Model Context Protocol endpoint for AI coding agents (also available over stdio via <code>tessera mcp</code>). Exposes tools including <code>tessera_service_map</code>, <code>tessera_blast_radius</code>, <code>tessera_inspect_service</code>, <code>tessera_check_contract</code>, and <code>tessera_drift_report</code>. Checkout tools are exclusive to <code>tessera mcp --local /path/to/project</code> over stdio.</p>
      </div>
    </section>

    <section id="admin">
      <h2>Audit Log, API Keys &amp; Webhooks</h2>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/audit</code></div><p class="desc">Append-only audit trail filterable by <code>entity_type</code>, <code>entity_id</code>, and <code>action</code>.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/api-keys</code></div><p class="desc">List API keys for human users, CI pipelines, and AI agents.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/api-keys</code></div><p class="desc">Admin only. Issue a new scoped API key (raw token returned once).</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method DELETE">DELETE</span><code class="path">/api/v1/api-keys/{id}</code></div><p class="desc">Revoke an API key.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method GET">GET</span><code class="path">/api/v1/webhooks</code></div><p class="desc">List HMAC-signed outbound webhooks and Slack channels.</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method POST">POST</span><code class="path">/api/v1/webhooks</code></div><p class="desc">Register a webhook or Slack notification target (SSRF-protected).</p></div>
      <div class="endpoint"><div class="ep-head"><span class="method DELETE">DELETE</span><code class="path">/api/v1/webhooks/{id}</code></div><p class="desc">Delete a webhook configuration.</p></div>
    </section>
  </main>
</div>
</body>
</html>
`

const tesseraOpenAPIYAML = `openapi: 3.0.3
info:
  title: Tessera v2 API
  version: "2.0.0"
  description: >
    Service topology mapping, continuous repository auto-discovery, and protocol-native
    contract coordination across OpenAPI, gRPC/Protobuf, and GraphQL.
servers:
  - url: http://localhost:9440
    description: Local Tessera server
components:
  securitySchemes:
    ApiKeyHeader:
      type: apiKey
      in: header
      name: X-API-Key
    BearerAuth:
      type: http
      scheme: bearer
  schemas:
    ErrorResponse:
      type: object
      properties:
        code: { type: string }
        error: { type: string }
    StatsResponse:
      type: object
      properties:
        teams: { type: integer }
        services: { type: integer }
        interfaces: { type: integer }
        contracts: { type: integer }
        repos: { type: integer }
        pending_changesets: { type: integer }
        drift_findings: { type: integer }
        observed_calls: { type: integer, format: int64 }
        dependencies: { type: integer }
    Repo:
      type: object
      properties:
        id: { type: string }
        name: { type: string }
        git_url: { type: string }
        default_branch: { type: string }
        owner_team_id: { type: string }
        owner_team_name: { type: string }
        spec_paths:
          type: array
          items: { type: string }
        sync_enabled: { type: boolean }
        poll_interval_seconds: { type: integer }
        last_synced_at: { type: string, format: date-time }
        last_synced_commit: { type: string }
        last_sync_error: { type: string }
        last_sync_summary: { $ref: '#/components/schemas/SyncReport' }
        created_at: { type: string, format: date-time }
        updated_at: { type: string, format: date-time }
    SyncReport:
      type: object
      properties:
        repo_id: { type: string }
        repo_name: { type: string }
        commit_sha: { type: string }
        services_discovered:
          type: array
          items: { type: string }
        specs_found: { type: integer }
        contracts_published: { type: integer }
        changesets_created: { type: integer }
        dependencies_inferred: { type: integer }
        codeowners_found: { type: integer }
        errors:
          type: array
          items: { type: string }
        synced_at: { type: string, format: date-time }
    ScanResponse:
      type: object
      properties:
        path: { type: string }
        imported: { type: boolean }
        services:
          type: array
          items:
            type: object
            properties:
              name: { type: string }
              root_path: { type: string }
              source: { type: string }
              interfaces: { type: array, items: { type: string } }
              dependencies: { type: array, items: { type: string } }
        specs:
          type: array
          items:
            type: object
            properties:
              service_name: { type: string }
              interface_name: { type: string }
              rel_path: { type: string }
              protocol: { type: string }
        dependencies:
          type: array
          items:
            type: object
            properties:
              consumer: { type: string }
              producer: { type: string }
              operation_key: { type: string }
              source: { type: string }
              evidence: { type: string }
        codeowners:
          type: object
          additionalProperties: { type: string }
        report: { $ref: '#/components/schemas/SyncReport' }
    IngestSummary:
      type: object
      properties:
        spans_processed: { type: integer }
        services_discovered: { type: integer }
        edges_recorded: { type: integer }
        operations_recorded: { type: integer }
security:
  - ApiKeyHeader: []
  - BearerAuth: []
paths:
  /healthz:
    get:
      summary: Health check
      security: []
      responses:
        "200":
          description: Healthy
  /docs:
    get:
      summary: Interactive HTML API Reference
      security: []
      responses:
        "200":
          description: HTML documentation page
  /openapi.yaml:
    get:
      summary: OpenAPI 3.0.3 YAML specification
      security: []
      responses:
        "200":
          description: OpenAPI YAML document
  /v1/traces:
    post:
      summary: Ingest OTLP/HTTP traces (Protobuf or JSON)
      security: []
      responses:
        "200":
          description: Ingest summary
          content:
            application/json:
              schema: { $ref: '#/components/schemas/IngestSummary' }
  /mcp:
    post:
      summary: Model Context Protocol JSON-RPC 2.0 endpoint
      security: []
      responses:
        "200":
          description: JSON-RPC 2.0 response
  /api/v1/stats:
    get:
      summary: Workspace statistics
      responses:
        "200":
          description: Aggregated counters
          content:
            application/json:
              schema: { $ref: '#/components/schemas/StatsResponse' }
  /api/v1/teams:
    get:
      summary: List teams
      responses:
        "200": { description: Team list }
    post:
      summary: Create team
      responses:
        "201": { description: Created team }
  /api/v1/teams/{id}:
    get:
      summary: Get team
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Team detail }
    patch:
      summary: Update team
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Updated team }
  /api/v1/services:
    get:
      summary: List services
      parameters:
        - { name: team_id, in: query, schema: { type: string } }
        - { name: environment, in: query, schema: { type: string } }
        - { name: q, in: query, schema: { type: string } }
      responses:
        "200": { description: Service list }
    post:
      summary: Register a service
      responses:
        "201": { description: Created service }
  /api/v1/services/{id}:
    get:
      summary: Get service detail
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Service detail with contracts and topology }
    patch:
      summary: Update service
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Updated service }
    delete:
      summary: Delete service
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "204": { description: Deleted }
  /api/v1/services/{id}/interfaces:
    get:
      summary: List service interfaces
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Interface list }
    post:
      summary: Create service interface
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "201": { description: Created interface }
  /api/v1/services/{id}/check:
    post:
      summary: Dry-run PR compatibility check & blast radius
      description: Each interface can include expected_contract_id to require a matching active revision. An empty string requires no active revision. Set review_build to true with a full producer commit_sha to apply consumer conditions across each active submitted interface. Verify reviewed_commit in the response.
      parameters:
        - { name: view, in: query, description: Omit echoed source in the response, schema: { type: string, enum: [compact] } }
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: environment, in: query, schema: { type: string } }
      responses:
        "200": { description: Check verdict including a check_token for optional conditional publication }
        "409": { description: CHECK_STALE if an expected contract changed }
  /api/v1/services/{id}/publish:
    post:
      summary: Publish contracts or create an atomic ChangeSet
      description: Requires the producer team or an administrator. Authenticated actors come from the API key. Optionally pass the check_token returned by check with identical interfaces and force setting to require the reviewed outcome. Repeat review_build and the same commit_sha for implementation reviews.
      parameters:
        - { name: view, in: query, description: Return IDs and receipt references without contract bodies, schema: { type: string, enum: [brief] } }
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: environment, in: query, schema: { type: string } }
      responses:
        "200": { description: No change or existing review }
        "201": { description: Contracts published }
        "202": { description: Atomic ChangeSet created }
        "409": { description: Publication conflict including CHECK_STALE when a precondition fails }
  /api/v1/interfaces/{id}/contracts:
    get:
      summary: List contract revisions for an interface
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Contract list }
  /api/v1/contracts/{id}:
    get:
      summary: Get contract revision
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Contract detail }
  /api/v1/contracts/{id}/release:
    get:
      summary: Read the receipt for the whole publication
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Publication with evidence and recorded approvals }
        "404": { description: No recorded publication }
  /api/v1/releases/{id}:
    get:
      summary: Fetch a historical receipt by audit event ID
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Original proposal or publication receipt }
        "404": { description: No recorded receipt }
  /api/v1/contracts/{id}/transition:
    get:
      summary: Preview the direct transition from deployed contracts
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: from_contract_id, in: query, schema: { type: array, items: { type: string } } }
        - { name: initial_interface, in: query, schema: { type: array, items: { type: string } } }
      responses:
        "200": { description: Direct comparison with scope_sha256 and consumer evidence }
        "400": { description: Invalid or missing deployment baselines }
        "409": { description: Publication changed or baseline unreadable }
  /api/v1/contracts/{id}/rollout:
    parameters:
      - { name: id, in: path, required: true, schema: { type: string } }
    get:
      summary: Inspect the latest direct review of the atomic publication
      parameters:
        - { name: agreement_id, in: query, description: "Repeat for standing declaration digests in agreement_sha256. Compare each value with independently retained terms.", style: form, explode: true, schema: { type: array, maxItems: 32, uniqueItems: true, items: {type: string} } }
      responses:
        "200": { description: Proposal and decisions with review_sha256, scope_current and outstanding consumer IDs }
        "404": { description: No rollout review }
        "409": { description: Requested agreement unavailable }
    post:
      summary: Start a fresh direct deployment review as the producer team
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [publication_sha256, scope_sha256, expected_review]
              properties:
                publication_sha256: { type: string }
                scope_sha256: { type: string }
                expected_review: { type: string, description: Current review digest or none }
                from_contract_ids: { type: array, items: { type: string } }
                initial_interfaces: { type: array, items: { type: string } }
      responses:
        "201": { description: New proposal without prior approvals }
        "409": { description: Stale review or incomplete evidence }
  /api/v1/contracts/{id}/rollout/events/{event}:
    get:
      summary: Export the proposal and latest decisions as of one recorded event
      description: Historical evidence only. A later decision may have superseded this review.
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: event, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Original review with event_id and review_sha256 }
        "404": { description: No such event in this publication }
  /api/v1/contracts/{id}/rollout/respond:
    post:
      summary: Respond to the rollout as the consumer team
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [consumer_id, proposal_sha256, previous_response_id, response]
              properties:
                consumer_id: { type: string }
                proposal_sha256: { type: string }
                previous_response_id: { type: string, description: Previous decision ID or none }
                response: { type: string, enum: [approved, blocked] }
                attestations: { type: array, items: { type: object } }
      responses:
        "200": { description: Updated rollout review }
        "403": { description: Requires the current consumer team }
        "409": { description: Stale decision or review }
  /api/v1/contracts/{id}/release-status:
    get:
      summary: Recheck the published group against the current registry
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: agreement_id, in: query, description: "Repeat for standing declaration digests in agreement_sha256. Compare each value with independently retained terms.", style: form, explode: true, schema: { type: array, maxItems: 32, uniqueItems: true, items: {type: string} } }
      responses:
        "200":
          description: Inspect holds even on success. Traffic and required counts are available only when reassessed.
          content:
            application/json:
              schema:
                type: object
                required: [receipt, checked_at, contract_id, service_id, environment, decision, interfaces, current, reassessed, required, has_observed_traffic, holds]
                properties:
                  agreement_sha256: { type: object, additionalProperties: { type: string, pattern: '^[0-9a-f]{64}$' } }
                  receipt:
                    type: object
                    required: [id, sha256]
                    properties:
                      id: { type: string }
                      sha256: { type: string }
                  checked_at: { type: string, format: date-time }
                  contract_id: { type: string }
                  service_id: { type: string }
                  environment: { type: string }
                  decision: { type: string }
                  interfaces: { type: integer }
                  current: { type: boolean }
                  reassessed: { type: boolean }
                  required: { type: integer }
                  has_observed_traffic: { type: boolean }
                  holds:
                    type: array
                    items:
                      type: object
                      required: [code]
                      properties:
                        code: { type: string }
                        interface_id: { type: string }
                        active_contract_id: { type: string }
                        consumer_id: { type: string }
                        consumer: { type: string }
                        operation: { type: string }
                        source: { type: string }
                        call_site: { type: string }
                        field: { type: string }
                        condition_id: { type: string }
        "404": { description: No recorded publication }
        "409": { description: Requested agreement unavailable or unable to verify or compare contracts }
  /api/v1/diff:
    post:
      summary: Stateless protocol-native contract diff
      responses:
        "200": { description: Diff result }
  /api/v1/repos:
    get:
      summary: List registered repositories
      responses:
        "200":
          description: Repository list
    post:
      summary: Register a repository for auto-discovery
      responses:
        "201":
          description: Created repository
          content:
            application/json:
              schema: { $ref: '#/components/schemas/Repo' }
  /api/v1/repos/{id}:
    get:
      summary: Get repository detail
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200":
          description: Repository detail
          content:
            application/json:
              schema: { $ref: '#/components/schemas/Repo' }
    patch:
      summary: Update repository
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200":
          description: Updated repository
          content:
            application/json:
              schema: { $ref: '#/components/schemas/Repo' }
    delete:
      summary: Delete repository
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "204": { description: Deleted }
  /api/v1/repos/{id}/sync:
    post:
      summary: Trigger immediate repository clone/pull and auto-discovery sync
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200":
          description: Sync report
          content:
            application/json:
              schema: { $ref: '#/components/schemas/SyncReport' }
  /api/v1/discover/scan:
    post:
      summary: Scan a local directory for services, specs, and static dependencies
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [path]
              properties:
                path: { type: string }
                owner_team_id: { type: string }
                auto_import: { type: boolean }
      responses:
        "200":
          description: Scan response
          content:
            application/json:
              schema: { $ref: '#/components/schemas/ScanResponse' }
  /api/v1/discover/k8s/snapshot:
    post:
      summary: Replace Kubernetes bindings and inferred dependencies for one namespace
      description: Used by tessera discover k8s --import-local. An empty map clears the namespace's Kubernetes evidence. Authenticated servers require an admin key.
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              required: [namespace, nodes, edges]
              properties:
                namespace: { type: string, minLength: 1, maxLength: 63 }
                nodes:
                  type: array
                  items:
                    type: object
                    additionalProperties: false
                    required: [name, kind, service_names]
                    properties:
                      name: { type: string }
                      resource_name: { type: string }
                      workload_kind: { type: string, enum: [Deployment, StatefulSet, DaemonSet, Service, ''] }
                      kind: { type: string, enum: [service, database, queue, external] }
                      service_names: { type: array, items: { type: string } }
                      secret_refs: { type: integer, minimum: 0 }
                      config_map_refs: { type: integer, minimum: 0 }
                edges:
                  type: array
                  items:
                    type: object
                    additionalProperties: false
                    required: [consumer, producer]
                    properties:
                      consumer: { type: string }
                      producer: { type: string }
      responses:
        "200": { description: Resolved namespace map and import report }
        "400": { description: Invalid or incomplete snapshot }
        "403": { description: Admin scope required }
  /api/v1/discover/promote-edge:
    post:
      summary: Promote an observed or static edge into a declared dependency
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [consumer_service_id, producer_service_id]
              properties:
                consumer_service_id: { type: string }
                producer_service_id: { type: string }
                interface_id: { type: string, description: Interface belonging to the producer }
                operation_key: { type: string }
                used_fields: { type: array, items: { type: string } }
      responses:
        "201": { description: Promoted declared dependency }
        "400": { description: Invalid scope or unknown or ambiguous operation }
        "409": { description: Declaration already exists }
  /api/v1/discover/simulate-trace:
    post:
      summary: Generate and ingest a correlated CLIENT->SERVER OTLP trace
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                consumer_service: { type: string }
                producer_service: { type: string }
                operation: { type: string }
                protocol: { type: string, enum: [openapi, grpc, graphql] }
                latency_ms: { type: number }
                status_code: { type: integer }
      responses:
        "200":
          description: OTLP ingest summary
          content:
            application/json:
              schema: { $ref: '#/components/schemas/IngestSummary' }
  /api/v1/topology:
    get:
      summary: Get live service topology graph
      responses:
        "200": { description: Service graph }
  /api/v1/topology/blast-radius/{id}:
    get:
      summary: Compute transitive downstream blast radius
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: operation, in: query, schema: { type: string } }
        - { name: depth, in: query, schema: { type: integer } }
      responses:
        "200": { description: Blast radius graph }
  /api/v1/topology/drift:
    get:
      summary: Compute contract-vs-traffic drift report
      parameters:
        - { name: service_id, in: query, schema: { type: string } }
      responses:
        "200": { description: Drift report }
  /api/v1/dependencies:
    get:
      summary: List service dependencies
      description: Use view=impact with one producer_service_id for compact evidence. Use view=plan for the same evidence with active interface and contract IDs and operation keys. Both omit raw observed paths, rejected links and verification keys. Omit consumer_service_id for these views.
      responses:
        "200": { description: Dependency list }
    post:
      summary: Upsert a service dependency
      description: Only the consumer team can declare usage. Administrative access is required to submit static or OTLP evidence here. Use expected_updated_at with the original updated_at timestamp for edits or an empty string for creation only. Omit it to allow unconditional writes. Send an empty used_fields array to restore full response coverage.
      responses:
        "201": { description: Dependency saved }
        "409": { description: Declaration changed or was removed }
  /api/v1/dependencies/{id}/agreement:
    get:
      summary: Inspect active standing terms for one consumer declaration
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Canonical terms and sha256 for independent retention }
        "404": { description: Declaration missing }
        "409": { description: No active declaration on an exact published operation }
  /api/v1/dependencies/{id}/release-condition:
    post:
      summary: Set a consumer review requirement on a declared operation
      description: Use the current consumer team's key and the exact declaration timestamp. Only a scoped operation on a published interface can be protected. Clear a rule explicitly before deleting its declaration.
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [trigger, expected_updated_at]
              properties:
                trigger: { type: string, enum: [operation_change, interface_change, signed_operation_change, signed_interface_change, "off"] }
                verification_key: { type: string, description: Padded base64 Ed25519 public key for signed triggers }
                expected_condition_id: { type: string, description: Required when replacing or clearing a signed condition }
                expected_updated_at: { type: string, format: date-time }
      responses:
        "200": { description: Current declaration and condition }
        "403": { description: Current consumer team required }
        "409": { description: Declaration changed }
  /api/v1/dependencies/{id}:
    delete:
      summary: Delete a dependency
      description: Only the consumer team can delete its declarations. Other sources require admin scope.
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: expected_updated_at, in: query, schema: { type: string, format: date-time } }
      responses:
        "204": { description: Deleted }
        "404": { description: Dependency does not exist }
        "409": { description: Dependency changed since the given timestamp }
  /api/v1/services/{id}/pending-reviews:
    get:
      summary: List pending proposals that originally named this consumer
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: limit, in: query, schema: { type: integer, minimum: 1, maximum: 200, default: 10 } }
        - { name: after_id, in: query, schema: { type: string }, description: Copy next_after_id from the previous page }
      responses:
        "200": { description: Original assignments and latest response summaries }
        "400": { description: Invalid limit or cursor }
        "404": { description: Unknown consumer ID }
  /api/v1/changesets/{id}/consumers/{consumerID}:
    get:
      summary: Check a proposal for one downstream service
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: consumerID, in: path, required: true, schema: { type: string } }
        - { name: view, in: query, description: Include the current saved response and notes for this consumer only, schema: { type: string, enum: [editor] } }
      responses:
        "200": { description: Current state and next task for this service }
        "404": { description: Unknown ChangeSet or consumer ID }
  /api/v1/changesets:
    get:
      summary: List atomic ChangeSets
      parameters:
        - { name: q, in: query, schema: { type: string }, description: Search reviews and migration steps }
        - { name: status, in: query, schema: { type: string } }
        - { name: service_id, in: query, schema: { type: string } }
        - { name: participant_id, in: query, schema: { type: string }, description: Exact producer or affected consumer service ID }
        - { name: limit, in: query, schema: { type: integer } }
        - { name: offset, in: query, schema: { type: integer } }
      responses:
        "200": { description: ChangeSet list }
  /api/v1/changesets/{id}:
    get:
      summary: Get ChangeSet and consumer acknowledgments
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: ChangeSet detail }
  /api/v1/changesets/{id}/release:
    get:
      summary: Read a publication or the original proposal
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: phase, in: query, schema: { type: string, enum: [proposed, published], default: published } }
      responses:
        "200": { description: Receipt for the requested phase }
        "404": { description: No receipt recorded for that phase }
  /api/v1/changesets/{id}/approve-with-evidence:
    post:
      summary: Approve for the consumer with signed checks
      parameters:
        - { name: view, in: query, description: Return IDs and receipt references without contract bodies, schema: { type: string, enum: [brief] } }
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [consumer_service_id, response, expected_acknowledgment_id, attestations]
              properties:
                consumer_service_id: { type: string }
                response: { type: string, enum: [approved, ready] }
                expected_acknowledgment_id: { type: string, description: Previous ID or none }
                notes: { type: string }
                attestations:
                  type: array
                  minItems: 1
                  items:
                    type: object
                    required: [statement, signature]
                    properties:
                      statement: { type: object, description: Exact statement from the consumer signing job }
                      signature: { type: string }
      responses:
        "200": { description: Recorded approval and any published contracts }
        "403": { description: Requires the current consumer team }
        "409": { description: Approval or review changed }
  /api/v1/changesets/{id}/acknowledge:
    post:
      summary: Submit consumer acknowledgment for a ChangeSet
      description: Requires the current consumer team even for admin keys. For release conditions and when submitting or replacing ready, pass expected_acknowledgment_id with the previous response ID or none for a first response. Use force-publish to override a review explicitly.
      parameters:
        - { name: view, in: query, description: Return IDs and receipt references without contract bodies, schema: { type: string, enum: [brief] } }
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: environment, in: query, schema: { type: string } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [consumer_service_id, response]
              properties:
                consumer_service_id: { type: string }
                response: { type: string, enum: [approved, ready, blocked, migrating] }
                expected_acknowledgment_id: { type: string, description: Previous ID or none }
                notes: { type: string }
                migration_deadline: { type: string, format: date-time }
      responses:
        "200": { description: Updated ChangeSet }
        "403": { description: Requires the current consumer team }
        "409": { description: Response or review changed }
  /api/v1/changesets/{id}/finalize:
    post:
      summary: Confirm publication when a required consumer requested it
      description: All required consumers must consent and coverage gaps must be resolved. Copy the token from the producer review. A response replacement invalidates it.
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
        - { name: view, in: query, schema: { type: string, enum: [brief] } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [finalization_token]
              properties:
                finalization_token: { type: string, pattern: '^[0-9a-f]{64}$' }
      responses:
        "200": { description: Published contracts and receipt reference }
        "403": { description: Requires the current producer team }
        "409": { description: Approval missing or review changed }
  /api/v1/changesets/{id}/force-publish:
    post:
      summary: Force-publish a ChangeSet with audit trail
      parameters:
        - { name: view, in: query, description: Return IDs and receipt references without contract bodies, schema: { type: string, enum: [brief] } }
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Force-published ChangeSet }
  /api/v1/changesets/{id}/refresh:
    post:
      summary: Recalculate consumer impact and start a fresh review
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                actor: { type: string }
      responses:
        "201": { description: Pending replacement ChangeSet without approvals }
        "403": { description: Requires the producer team or an administrator }
        "409": { description: Review is current or closed, contract changed or a replacement already exists }
  /api/v1/changesets/{id}/rebase/preview:
    post:
      summary: Preview a three-way merge of a stale review
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        required: false
        content:
          application/json:
            schema:
              type: object
              properties:
                choices:
                  type: object
                  description: Overlapping edits by interface name
                  additionalProperties:
                    type: object
                    required: [active_contract_id, paths]
                    properties:
                      active_contract_id: { type: string }
                      paths:
                        type: object
                        description: Decisions by JSON pointer
                        additionalProperties: { type: string, enum: [active, proposed] }
      responses:
        "200": { description: Preview with conflicts or a merged check and a rebase_token when ready }
        "400": { description: Invalid request }
        "403": { description: Requires the producer team or an administrator }
        "409": { description: The proposal or its baseline changed }
  /api/v1/changesets/{id}/rebase:
    post:
      summary: Replace a stale review using its checked preview token
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [rebase_token]
              properties:
                actor: { type: string }
                rebase_token: { type: string }
                choices:
                  type: object
                  description: Overlapping edits by interface name
                  additionalProperties:
                    type: object
                    required: [active_contract_id, paths]
                    properties:
                      active_contract_id: { type: string }
                      paths:
                        type: object
                        description: Decisions by JSON pointer
                        additionalProperties: { type: string, enum: [active, proposed] }
      responses:
        "201": { description: Pending replacement ChangeSet with no prior approvals }
        "400": { description: Invalid request }
        "403": { description: Requires the producer team or an administrator }
        "409": { description: The proposal or its baseline changed }
  /api/v1/changesets/{id}/withdraw:
    post:
      summary: Withdraw a pending ChangeSet as the producer team or an administrator
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "200": { description: Withdrawn ChangeSet }
  /api/v1/audit:
    get:
      summary: List append-only audit events
      responses:
        "200": { description: Audit event list }
  /api/v1/api-keys:
    get:
      summary: List API keys
      responses:
        "200": { description: API key list }
    post:
      summary: Create API key (admin only)
      responses:
        "201": { description: Issued API key }
  /api/v1/api-keys/{id}:
    delete:
      summary: Revoke API key
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "204": { description: Revoked }
  /api/v1/webhooks:
    get:
      summary: List webhooks
      responses:
        "200": { description: Webhook list }
    post:
      summary: Create webhook
      responses:
        "201": { description: Created webhook }
  /api/v1/webhooks/{id}:
    delete:
      summary: Delete webhook
      parameters:
        - { name: id, in: path, required: true, schema: { type: string } }
      responses:
        "204": { description: Deleted }
`

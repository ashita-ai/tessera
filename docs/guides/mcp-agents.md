# MCP for AI Agents

AI coding agents (Claude Code, Cursor, Antigravity, Windsurf, custom agents) routinely refactor APIs, rename fields, or change RPC types inside a single repository without visibility into which downstream services depend on them in production.

Tessera v2 ships an **embedded JSON-RPC 2.0 Model Context Protocol (MCP) server** over both **stdio** (`tessera mcp`) and **HTTP** (`POST /mcp`) so coding agents can inspect the live service map, check blast radius, and dry-run contract changes *before* editing code.

## Available MCP Tools

| Tool | Required Args | Optional Args | What It Returns |
|---|---|---|---|
| `tessera_service_map` | *(none)* | `team_id`, `environment` | Live service topology graph (nodes, protocols, teams, dependency edges with OTLP call counts and p99 latency). |
| `tessera_blast_radius` | `service` | `operation`, `max_depth` (default `5`) | Direct and transitive downstream services impacted by changing a service or exact operation (e.g. `GET /orders/{id}` or `orders.v1.OrderService/GetOrder`). |
| `tessera_check_contract` | `service`, `interface_name`, `protocol` (`openapi`\|`grpc`\|`graphql`), `raw_spec` | *(none)* | Full dry-run protocol-native diff + consumer field-filtered blast radius (`safe_to_ship`, `requires_proposal`, `affected_services`). |
| `tessera_drift_report` | *(none)* | `service` | Shadow endpoints, zombie operations, undeclared consumers, stale dependencies, and live SLO breaches. |
| `tessera_pending_changesets` | *(none)* | `service` | Open breaking-change proposals awaiting downstream service acknowledgments. |
| `tessera_get_changeset` | `changeset_id` | *(none)* | One proposal, recorded responses, consumer migration plans and any differences since review. |

HTTP clients need at least a read key when authentication is enabled. The spec check retains current operational guarantees.

Service arguments accept a UUID, service name (e.g. `orders-api`), or `otel_service_name`.

---

## Transport 1: Local Stdio (`tessera mcp`)

Ideal for local developer machines pointing at a shared PostgreSQL database or local SQLite file:

=== "Claude Code / Cursor / Antigravity (`mcp.json`)"

    ```json
    {
      "mcpServers": {
        "tessera": {
          "command": "tessera",
          "args": ["mcp", "--db", "sqlite:///path/to/tessera.db"]
        }
      }
    }
    ```

=== "Connected to Production PostgreSQL (Read-Only Replica)"

    ```json
    {
      "mcpServers": {
        "tessera": {
          "command": "tessera",
          "args": ["mcp"],
          "env": {
            "DATABASE_URL": "postgres://tessera_ro:secret@db-replica.internal:5432/tessera?sslmode=require"
          }
        }
      }
    }
    ```

---

## Transport 2: HTTP JSON-RPC (`POST /mcp`)

Every running `tessera serve` instance automatically exposes MCP at `POST http://<host>:9440/mcp` (no separate sidecar process needed).

### Example: Discover Tools

```bash
curl -s -X POST http://localhost:9440/mcp \
  -H "Content-Type: application/json" \
  -d '{
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/list"
  }' | jq
```

### Example: Check Blast Radius Before Refactoring

```bash
curl -s -X POST http://localhost:9440/mcp \
  -H "Content-Type: application/json" \
  -d '{
    "jsonrpc": "2.0",
    "id": 2,
    "method": "tools/call",
    "params": {
      "name": "tessera_blast_radius",
      "arguments": {
        "service": "orders-api",
        "operation": "GET /orders/{id}",
        "max_depth": 5
      }
    }
  }' | jq
```

### Example: Dry-Run a Contract Spec Edit

```bash
curl -s -X POST http://localhost:9440/mcp \
  -H "Content-Type: application/json" \
  -d '{
    "jsonrpc": "2.0",
    "id": 3,
    "method": "tools/call",
    "params": {
      "name": "tessera_check_contract",
      "arguments": {
        "service": "orders-api",
        "interface_name": "orders-grpc",
        "protocol": "grpc",
        "raw_spec": "syntax = \"proto3\";\npackage orders.v1;\nmessage GetOrderRequest { string order_id = 1; }\nmessage Order { string order_id = 1; sint64 total_cents = 3; }\nservice OrderService { rpc GetOrder(GetOrderRequest) returns (Order); }"
      }
    }
  }' | jq
```

## Agent Identity in Audit Logs

When creating API keys for autonomous CI or coding agents (`POST /api/v1/api-keys`), populate `agent_name` and `agent_framework` (e.g., `"claude-code"`, `"cursor"`, `"antigravity"`). Tessera tracks agent credentials cleanly in the key registry and records every agent-initiated publish or ChangeSet action in the append-only audit log.

# Tessera Strategy (Historical v1 Archive)

> **Historical note:** These strategy memos belong to the original Python/data-warehouse v1 phase of Tessera (predating ADR-014 and ADR-016). They are retained for historical context and excluded from site navigation and search. For current Tessera v2 documentation, see [`docs/index.md`](../index.md).

Working documents for v1 strategic analysis and planning.

## Documents

| Document | Status | Topic |
|----------|--------|-------|
| [Agent Opportunity](agent-opportunity.md) | Draft | AI agents as first-class data consumers and producers |
| [Data Control Plane](data-control-plane.md) | Draft | Evolution from contract coordination to data control plane |
| [Passive Discovery](passive-discovery.md) | Draft | Automatic dependency detection from query logs and lineage |

## How These Connect

The three documents form a coherent strategic picture:

1. **Passive discovery** solves the cold-start problem that limits Tessera's current value. Without a complete dependency graph, coordination is unreliable.
2. **Agent opportunity** expands the user base from human data teams to AI agents — the fastest-growing consumer category. Passive discovery makes agent registration automatic (via preflight audit conversion).
3. **Data control plane** describes the end state: a system that observes actual data state, reconciles it with declared contracts, enforces policies, and automates remediation. Passive discovery provides the observability layer. Agent integration provides the automation layer.

Build order: passive discovery (Phase 1: preflight inference) → MCP server → warehouse connectors → policy engine.

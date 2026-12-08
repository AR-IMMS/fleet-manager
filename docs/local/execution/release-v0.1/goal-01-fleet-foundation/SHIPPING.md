# G01 shipping increment — implementation candidate

Deliver the user-visible Fleet Inventory, Agent details, association history and lifecycle activity in one coordinated change. The native OpAMP baseline is the source of connectivity and reported status; Core enriches with existing business associations and Audit records.

## Public API

Core API uses `/api/v1/fleet/agents`, `/agents/{agentId}`, `/asset-associations`, `/asset-associations/{associationId}`, `/asset-associations/{associationId}/unlink`, `/invitations`, `/invitations/{invitationId}` and `/operations/{operationId}`. The existing explicit enrollment synchronization repair endpoint retains its behavior with renamed response IDs. No legacy public route aliases. Exact response schemas live in Core OpenAPI. `/api/v1/audit/events?agent_id=...` filters existing completed enrollment synchronization and revoke facts, requiring audit:read. Association history is paginated via agent_id; technical enrollment IDs and credentials are not exposed. Same-Node targeted reenrollment remains unchanged.

## Scope amendment proposal

G01 shipping subset is native Supervisor reports, not full host inventory or host health. No extra observation REST writer, raw effective config inspection, remote config, standalone enrollment, overview endpoint, advanced sorting, session/observation history, distributed registry, or generic technical audit subsystem. Earlier parent goal criteria outside this subset remain deferred proposals, not passed. See shared inventory-health-v1 and grpc-contract-v1. Preserve all existing lifecycle and security regressions.

## Verification gate

1. Synchronize shared contract revision in all repos; regenerate Go and TS from pinned tools. Check drift, format, lint, architecture, build, race and Core tests; run Mongo integration, existing durability and real official Supervisor suites.
2. Native isolated E2E: enroll -> online + reported evidence in public API -> silent socket timeout -> offline -> reconnect -> Fleet restart with last-known evidence stale -> fresh reports -> revoke -> same-Agent targeted reenroll -> new active association and revoked prior association. Check `scripts/local/verify-g01-inventory.py` for read-only API assertions at each stable checkpoint. Verify real heartbeat capability/cadence on the pinned Supervisor; timeout unit tests use controlled clock, not native network loss.
3. Inspect audit completion facts and denial checks; run Windows/Linux, security scans and release qualification before marking G01 complete. No production deployment or data reset as part of this patch.

## Implementation notes

One Fleet instance; live registry remains process-local. Latest normalized observations are accepted in RAM after bounded persistence capacity is reserved, then persisted asynchronously by workers using per-Agent lock shards, latest-snapshot coalescing, retries while the process remains alive, and Mongo generation fencing. OpAMP acceptance is not a durable acknowledgment: a crash or shutdown before flush may lose the latest observation. Existing Mongo collection initialization creates the new collection, no legacy data rewrite. Keep Core database and durable event identities unchanged; only public vocabulary changes. Effective config content and arbitrary reported attributes are excluded.

Status: candidate, not release-qualified. Full application compile, native Supervisor/actual MongoDB and cross-repo CI are required. Prior G01.1/G01.2 and synthetic baseline results are not evidence that this new increment passes those gates.

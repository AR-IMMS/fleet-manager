# Risk & Contingency Plan

> v0.1 · Proposed; likelihood/impact qualitative, not measured probabilities. Owners are roles, not assigned people.

## 1. Risk matrix

| ID | Risk | Likelihood / Impact | Mitigation / contingency | Owner |
|---|---|---|---|---|
| R01 | Bad config stops Collector | H/H | Native validation, LKG, bounded rollout; block failed revision and deploy previous one | Fleet + Agent |
| R02 | Local/remote writers conflict | H/H | Single Supervisor owner, protected baseline, composition tests; halt remote config until safe | Agent |
| R03 | Stale OpAMP reports or duplicate operations | M/H | Trust generation, assignment fencing, idempotency; mark unknown instead of success | Fleet |
| R04 | Revocation/authorization bypass | M/H | Scoped credentials, recheck before dispatch, session invalidation; revoke/rotate and isolate | Fleet + Core |
| R05 | VPS fails or disk fills | M/H | Off-host backup, disk alert, rebuild from pinned images; pause optional workloads | DevOps |
| R06 | Atlas/Restate outage or inconsistent restore | M/H | Durable state, bounded retries, recovery fencing; pause all mutators and reconcile | DevOps + Fleet |
| R07 | Fleet outage blocks OTLP introspection | M/H | Define fail behavior, test credential expiry/revocation; accept telemetry gap if security requires | Gateway + Fleet |
| R08 | Preview/diagnostics leak sensitive data or execute unsafe config | M/H | Allowlisted operations, isolation, no production secrets, redaction, size/TTL limits; disable feature | Fleet + Agent |
| R09 | Policy overrides manual rollback | M/H | Detect-only first; explicit pause/override, conflict rejection and cooldown before enforcing | Fleet |
| R10 | Resource exhaustion from logs/preview | H/M | Retention, rate/concurrency limits, measure headroom; stop preview/reduce ingestion | DevOps |
| R11 | Upstream incompatibility/vulnerability/license | M/H | Pin versions, scan SBOM, test both OS; rollback binary / defer vendor extension | Agent + Fleet |
| R12 | Deadline / contract drift | H/H | Freeze P0, separate workstreams, cross-repo tests; drop advanced scope | Team lead |

H=high, M=medium. Highest priority: R01/R02/R12 and any security blocker. Residual single-VPS risk accepted only for PoC after review.

## 2. Backup plan

| Asset | Proposed backup / frequency | Restore verification |
|---|---|---|
| Fleet and Core MongoDB | Daily encrypted logical backup + before destructive migration; tier-native snapshot if enabled | Restore into isolated DB, verify counts/indexes, relationships, trust status and audit |
| Restate durable state | Version-supported backup/snapshot or coordinated stopped-volume backup; daily and before upgrade | Restore to isolated environment; verify service registration, pending workflow behavior and no unintended replay |
| Infra and artifacts | Git + pinned image digests + config inventory on every release | Rebuild clean host from versioned release; check migration compatibility |
| CA/key material and secrets | Separate encrypted access-controlled backup after rotation; no secrets in Git | Validate certificate chain and decryptability; rotate/revoke if exposure suspected |
| Observability | Grafana dashboards/rules in Git; storage-specific snapshots where needed | Restore dashboard, datasource, sampled queries and retention settings |
| Edge local state | Protected last known good config and identity continuity; no casual credential export | Recovery test per host; re-enroll if trust lost |

Keep 7 daily + 4 weekly copies as proposed retention, off-host and access-controlled. Atlas backup options depend on tier/feature availability; do not assume free backups. Logical dumps across stores are not atomic; coordinated quiesce for recovery checkpoints, record backup timestamps, image/schema versions and workflow state. Never replay a stale trust state blindly. Verify backup jobs and perform restore drill before release.

## 3. Disaster recovery objectives

| Service/data | Proposed RPO | Proposed RTO | Limitation |
|---|---:|---:|---|
| Fleet/Core domain | 24 h | 4 h | Daily backups, manual rebuild |
| Restate operations | 24 h | 4 h | Cross-store consistency not guaranteed; in-flight operations reconciled |
| Deployment artifacts/config | Last versioned release | 2 h | GHCR and Git availability |
| Telemetry history | 24 h if backed up; otherwise best effort | 4 h for ingestion restoration | History gaps accepted for PoC only |

RPO/RTO are design targets, not guaranteed SLA. Revocation/trust changes after backup must be reconciled from independent evidence or credentials revoked/rotated before reopening traffic. Never trade authentication correctness for RTO.

## 4. DR runbook

```mermaid
flowchart TD
    A[Declare incident / freeze writes] --> B[Isolate affected services and preserve evidence]
    B --> C[Rebuild pinned infrastructure]
    C --> D[Restore DB and workflow state in isolation]
    D --> E[Reconcile trust / generations / pending operations]
    E --> F[Verify auth and state; block ambiguous replay]
    F --> G[Reconnect one Agent / verify telemetry]
    G --> H[Restore remaining agents and open management]
    H --> I[Record recovery results and revise plan]
```

Keep ingress closed during restore; fence previously running instances. If Restate journal cannot be safely reconciled, quarantine ambiguous operations and require a new authorized intent; do not blindly resubmit. For lost VPS, rebuild from infra repo + images, restore volumes/secrets, check Atlas allowlist and DNS/TLS. Test restore on isolated host/database before using production credentials.

## 5. Rollback matrix

| Change | Rollback action | Verify |
|---|---|---|
| Agent config | Supervisor local LKG if supported; Fleet new deployment of previous revision with higher generation | Matching current evidence + actual telemetry; rejected intent not reoffered |
| Policy | Pause enforcement and outstanding eligible work; authorized rollback | No immediate re-enforcement; conflict/override visible |
| Fleet/Core release | Stop rollout, redeploy prior image digest if schema compatible | Health, API compatibility, outbox replay and auth tests |
| DB migration | Prefer expand/contract; reverse only verified reversible steps; otherwise restore coordinated checkpoint | Preserve trust/audit and reconcile writes since checkpoint |
| Agent binary | Return to pinned tested artifact where supported; otherwise local recovery | One Collector owner, identity preserved, telemetry works |
| Security incident | Revoke credentials, isolate affected host, rotate secrets, preserve evidence | New trust established; no revoked connections accepted |

References: [Atlas backup/restore](https://www.mongodb.com/docs/atlas/backup-restore-cluster/), [MongoDB dump limitations](https://www.mongodb.com/docs/database-tools/mongodump/mongodump-behavior/), [Restate server](https://restate.dev/). Exact Restate backup procedure must be tested for deployed version; no generic live-volume copy guarantee.

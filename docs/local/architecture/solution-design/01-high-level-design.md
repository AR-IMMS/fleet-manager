# Fleet Manager — High-Level Design

> v0.1 · 2026-12-06 · Proposed baseline. Logical components, not frozen Go packages.

## 1. AS-IS vs TO-BE

| Area | Source snapshot evidence | Target |
|---|---|---|
| Identity | Enrollment/revoke; credential-backed installation model | Stable Agent resource independent of credential and business association |
| Control | OpAMP bootstrap authenticates instance UID; advertises no server capabilities | Report ingestion and authorized remote config delivery |
| Durability | MongoDB enrollment outbox; Restate integration wired conditionally | Preserve current flow; extend durable deployment only after RFC |
| Edge | Supervisor v0.160.0 pinned; local + `$REMOTE_CONFIG`, fallback and rollback configured | Single runtime executor; protected local/remote composition verified |
| Product | Eight capability documents available | Native revision, editor, deployment, policy, diagnostics and governance |

Evidence is static review of uploaded archives, not proof of current live deployment or passed tests.

## 2. System context & technology overview

```mermaid
flowchart LR
    U[Operator / Web UI] --> C[Core BFF and IAM - NestJS]
    X[Authorized external API client] --> F
    C -->|Internal HTTPS / service identity| F
    subgraph CP[Control plane]
        F[Fleet Manager - Go / chi / OpenAPI]
        M[(MongoDB Atlas - Fleet DB)]
        R[Restate - durable integration]
        F --> M
        F <--> R
        V[Isolated native validator / preview worker]
        F --> V
    end
    subgraph E[Managed host - Windows / Linux]
        A[Go Host Agent / SQLite] --> S[Native OpAMP Supervisor]
        S --> O[OTel Collector]
    end
    S <-->|Authenticated WSS / OpAMP| F
    subgraph DP[Observability data plane]
        G[OTLP Ingress / Gateway]
        B[Prometheus / logs / traces backends]
        D[Grafana / Analytics / AI]
        G --> B --> D
    end
    O -->|OTLP over TLS| G
    G -->|Existing credential introspection| F
    F -->|Authorized health evidence query - proposed| B
    C -->|Business queries| D
```

Core owns human IAM, asset topology, business association, maintenance/incident flows. Fleet owns technical Agent trust, desired config and operations. Agent owns host provisioning, protected local credentials/dependencies; Supervisor alone owns Collector execution. Data plane owns time-series/log/trace storage. AI RCA is outside Fleet. Existing gateway credential introspection is a real control/data dependency: define outage/cache/revocation behavior before claiming independence.

## 3. Logical responsibilities

| Boundary | Owns | Does not own |
|---|---|---|
| Identity & Lifecycle | Agent ID, enrollment generation, scoped credentials, revoke/recover | Core asset lifecycle |
| Registry & Observation | Inventory, managed labels, sessions, normalized reports, freshness, capabilities | Time-series backend |
| Configuration | Native bundles, drafts, revisions, desired assignment | Runtime lifecycle |
| Catalog | Component/integration definitions, parameter/UI schema, templates | Second source of config truth |
| Runtime Extension | Registry, parser, validator, composer, view provider, compatibility; shared toolkit | Deployment or protocol state |
| Deployment | Target snapshot, execution, retry/cancel/rollback, concurrency | Direct runtime semantics |
| Reconciliation / Delivery | Current eligible desired intent, OpAMP adapter, report correlation | New business intent |
| Policies | Selectors, compliance and remediation intent | Separate execution engine |
| Diagnostics | Authorized evidence requests, health/error views, support results | AI RCA or arbitrary shell |
| Governance | Authz, operation scopes, audit, protection rules | Human account management |
| Infrastructure adapters | Persistence, outbox, Restate, HTTP, observability | Domain decisions |

## 4. Logical dependency graph

A → B means A requires B's application contract (not an unrestricted package import).

```mermaid
flowchart TD
    API[Management API] --> ID[Identity]
    API --> REG[Registry / Observations]
    API --> CFG[Configuration]
    API --> CAT[Catalog]
    API --> DEP[Deployment]
    API --> POL[Policies]
    API --> DIA[Diagnostics]
    ID --> REG
    CAT --> CFG
    CAT --> RT[Runtime contracts]
    CFG --> RT
    DEP --> CFG
    DEP --> REG
    DEP --> REC[Reconciliation]
    REC --> ASG[Assignment port]
    REC --> REG
    REC --> PRO[Protocol port]
    POL --> DEP
    POL --> REG
    POL --> ASG
    DIA --> REG
    DIA --> CFG
    DIA --> DEP
    OT[OTel implementation] --> RT
    OT --> TK[Shared toolkit]
    OP[OpAMP adapter] --> PRO
    API --> GOV[Authorization / Audit ports]
    DEP --> GOV
    POL --> GOV
    DIA --> GOV
```

Events/ports carry reports and outcomes back to consumers; the observation context must not import deployment orchestration. Composition root wires concrete adapters. Runtime contracts are capability-based, not one mandatory giant interface. No cross-context database reads as an API replacement.

## 5. Configuration change data flow

```mermaid
sequenceDiagram
    actor U as Operator
    participant F as Fleet API
    participant M as MongoDB
    participant V as Native validator
    participant S as Supervisor
    participant O as Collector
    U->>F: Edit draft via native editor or catalog
    F->>V: Validate full bundle against target profile
    V-->>F: Diagnostics
    F->>M: Persist immutable revision
    U->>F: Preview and confirm targets
    F->>M: Persist plan/executions and authorized assignment
    S->>F: Authenticated OpAMP connection/report
    F-->>S: Offer current desired config + protocol hash
    S->>O: Compose/apply native config
    S-->>F: RemoteConfigStatus / effective config (if supported)
    F->>M: Correlate current generation and record result
    F-->>U: Per-target status + evidence freshness
    O-->>O: Continue processing telemetry
```

Invariants: immutable revision ≠ content digest ≠ assignment generation ≠ protocol hash. Freeze targets at confirm, recheck trust/scope before dispatch, fence competing writes. Local rollback does not automatically change desired assignment; suppress reoffer of rejected intent until authorized retry/rollback. Cancel cannot undo applied changes. `Applied` ≠ `Healthy` ≠ `Telemetry verified`. No success without matching evidence. Policies reuse deployments; overlapping enforcing intents blocked until conflict contract exists.

## Observation persistence guarantee

The current OpAMP observation path accepts a report into process memory after it reserves bounded persistence capacity. Per-Agent lock shards protect ownership and observation updates; a bounded worker queue coalesces pending snapshots by exact Agent and enrollment. Workers retry transient MongoDB failures while the process remains alive, and MongoDB rejects writes with an older generation. An accepted report therefore means **in-process acceptance**, not a durable database acknowledgment. A process crash or shutdown before the worker flushes a snapshot can lose that latest observation. This persistence behavior does not change OpAMP responses or shared API contracts.

## 6. Deployment diagram (target, not live inventory)

```mermaid
flowchart TB
    DEV[GitHub Actions / GHCR] --> CD[Coolify deployment]
    OP[Operator browser] --> P
    ADMIN[Admin via Tailscale] --> VPS
    subgraph VPS[OVH VPS - Ubuntu / 6 vCPU / 12 GB RAM]
        P[Traefik / HTTPS ingress]
        CD --> F[Fleet container]
        P --> C[Core / Web UI]
        P -->|WSS upgrade or dedicated TLS listener| F
        C -->|Private network / mTLS| F
        F <--> R[Restate + persistent volume]
        C <--> R
        F --> W[Restricted validation worker - optional]
        P --> G[OTLP Ingress / Gateway]
        G --> OBS[Observability containers + volumes]
    end
    subgraph HOST[Up to three managed hosts]
        A[Agent / protected state] --> S[Supervisor]
        S --> O[Collector]
    end
    S -->|Outbound TLS control| P
    O -->|Outbound OTLP TLS| P
    G -->|Scoped introspection| F
    F -->|TLS / dedicated DB principal| DB[(MongoDB Atlas)]
    C -->|TLS / separate DB principal| DB
    DB -.-> BK[Encrypted off-host backups]
    R -.-> BK
    OBS -.-> BK
```

Public exposure only for required ingress; management API, Restate admin/ingress, database and dashboards restricted by network/auth. Preserve existing TLS/client identity across proxy; if proxy terminates TLS, explicitly define trust handoff rather than trusting arbitrary headers. Actual domains, ports, certificates and routing are deployment design tasks. One VPS is a single point of failure. No Docker socket access from untrusted preview workloads.

## 7. Technology choices

| Component | Technology | Status / reason |
|---|---|---|
| Fleet | Go 1.26.11, chi v5.5.0, OpenAPI 3.1 | Existing snapshot; retain modular monolith |
| Persistence | MongoDB driver v2.10.0, Atlas | Existing; transactions/unique indexes where needed |
| Control | opamp-go pinned in `go.mod`, Protobuf, WSS | Existing; native standard, verify capabilities |
| Durable integration | Restate Go SDK v1.2.0 | Existing enrollment integration; deployment extension Proposed |
| Native config | yaml.v3 v3.0.1, OTel `validate`, distribution-specific validation | YAML lib existing; isolated validation Proposed |
| Edge | Go Agent, SQLite, upstream Supervisor v0.160.0 | Existing pin, not recommended latest; patch/security review before release |
| Catalog | JSON Schema, UI schema, structured native templates | Proposed; library selection deferred |
| Web editor | Existing frontend + Monaco, React Flow, JSON Forms (if React) | Proposed; verify frontend package/version before adoption |
| UI progress | REST polling baseline, SSE optional | Proposed; no extra broker |
| Preview | Bounded isolated native OTel process/container | Proposed; manual samples first, custom snapshot later |
| Infra | Docker, Coolify, Traefik, Tailscale, GHCR | Existing project direction; live topology not checked |
| Monitoring | Existing OTLP Gateway, Prometheus/Grafana; log/trace backends per infra baseline | Reuse; no new time-series store in Fleet |

No new Kafka/NATS/Redis/Kubernetes/OPA required for this slice. Verify versions, licensing and compatibility at implementation freeze.

## 8. Implementation sequence and acceptance

| Workstream | Can start | Gate / dependency |
|---|---|---|
| A — identity/observation | Inspect, migration design, tests | Preserve existing trust and Core contract |
| B — config/runtime toolkit | Bundle/digest/registry, OTel parser, validator spike | Native round-trip, security validation, exact target distro |
| C — catalog | Definitions/schema and forms with fixture contract | B composer/validation contract |
| D — edge interop | Native Supervisor E2E on Windows/Linux | Ownership, rollback, credential and stale report tests |
| E — frontend | Mock inventory/config/deployment UI | Auth API and stable DTO contract before production integration |
| F — deployment | Plan/read side now; execution after A/B/D | RFC-001, generation fencing, crash/reconnect tests |
| G — governance/diagnostics | Basic authz/audit, read-only evidence | Before any mutating production API |
| H — policies/live snapshot | Business acceptance/technical spikes only | Conflict, redaction and containment contract; after P0 |

First E2E: enroll → inspect effective config → add one supported component → validate → confirm deployment → native apply → matching report → check actual telemetry → rollback. Test offline/reconnect, duplicate request, stale report, invalid config, revoked target and failed dependencies. Core/Fleet/Agent contract tests plus Windows/Linux native E2E required before marking supported.

# G01.2 — Design and frozen implementation boundaries

**Status:** implementation baseline agreed in planning; preflight must verify actual checkout and any remaining proposal markers. No claim of runtime compatibility yet.  
**Scope:** [GOAL.md](GOAL.md).  
**Shared revision:** `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`.

## 1. Contract-first / Single Source of Truth

Read `docs/shared/contracts/fleet-management/README.md` first. The following files, at the pinned revision, own their respective contracts. This design does not redefine their wire schemas.

| Canonical source (relative to `docs/shared/`) | Authority |
|---|---|
| `contracts/fleet-management/proto/arimms/fleet/v1/fleet.proto` | gRPC RPCs, messages, field numbers, presence, enums |
| `contracts/fleet-management/grpc-contract-v1.md` | gRPC behavior, validation, errors, retry/idempotency |
| `contracts/fleet-management/restate-lifecycle-v2.md` | Native lifecycle JSON and durable behavior |
| `contracts/fleet-management/enrollment-event-v2.md` | Signed event envelope, payload and receipt |
| `contracts/fleet-management/enrollment-identity-v1.md` | Identity and trust semantics |
| `contracts/fleet-management/communication-config-v1.md` | Transport, PKI, generation conventions |
| `contracts/fleet-management/proto/{buf.yaml,buf.gen.yaml}` | Lint/build and binding generation |
| Contract index's canonical Agent/Ingress HTTP OpenAPI and `opamp-integration-v1.md` | Unchanged Agent-facing and protocol boundaries |

Do not use superseded registration proposals or old Core–Fleet HTTP schemas as implementation authority. If a shared document still says PROPOSED, verify with owner that the exact revision is accepted for G01.2; do not independently change it or mark future capabilities approved. If an actual contradiction is found, report exact file/field/behavior and stop only the affected work until jointly resolved. Any contract amendment must be committed once in shared-docs, regenerated and re-pinned by both consumers. No local wire edits.

## 2. Architecture

```mermaid
flowchart LR
    UI[Frontend] -->|REST| C[Core Backend]
    C -->|gRPC mTLS| F[Fleet Manager]
    C <-->|Native durable calls| R[Restate]
    R <-->|Private lifecycle handlers and signed events| F
    F --> FM[(Fleet MongoDB)]
    C --> CM[(Core MongoDB)]
    A[Native Telemetry Agent] -->|HTTPS exchange and recovery| F
    S[Official Supervisor] <-->|OpAMP WSS| F
    S -->|Owns Collector lifecycle| O[Collector]
    O -->|OTLP| I[OTLP Ingress]
    I -->|HTTPS mTLS introspection| F
```

| Boundary | Decision |
|---|---|
| Core | Human IAM, Node eligibility, business bindings and workflow policy. |
| Fleet | Agent identity, technical enrollment, credentials, gate history and technical effects. |
| Restate | Preserve existing durable workflow orchestration; MongoDB remains authoritative for technical state. |
| Native Agent | Preserve persistent Agent ID, secure local state and enrollment HTTP client. Supervisor remains sole managed Collector executor. |
| Observability | Existing OTLP pipeline and credential introspection unchanged. |
| Infra | Private gRPC route using existing PKI/network; coordinated deployment of matching images. |

Exactly eight unary RPCs: `CreateInvitation`, `CancelInvitation`, `GetEnrollmentOperation`, `GetAgent`, `ListAgents`, `GetActiveAgentByNode`, `CloseEnrollmentGate`, `CompleteEnrollmentGate`. No additional unlink or re-enroll RPC. `GetActiveAgentByNode` is a business invariant lookup, not a list with limit 1. Basic reads replace existing consumers; expanded inventory belongs to G01.6.

```mermaid
flowchart TD
    GR[gRPC adapter] --> U[Existing application use cases and ports]
    RS[Native Restate adapter] --> U
    HTTP[Agent and Ingress HTTP adapters] --> U
    U --> M[MongoDB stores and shared operation history]
```

Generated protobuf types stay at transport boundaries; do not leak them into domain/application ports. Core uses generated grpc-js clients via NestJS providers, with channel lifecycle ownership. Fleet uses generated Go server interface, existing Clean Architecture and explicit lifecycle wiring. No generic RPC framework or extra service.

## 3. Identity and lifecycle decisions

| Identity | Rule |
|---|---|
| Agent ID | Stable persisted installation UUID; Fleet registry authority. Use shared canonical syntax, do not independently tighten version acceptance. |
| Enrollment ID | Fleet-generated UUIDv4, immutable per trust generation. Technical binding/fence value across all transports. |
| Credential ID | Authentication identity only; retain in existing Agent/Ingress wire contracts, never a Core business binding fence. |
| Node ID | Core-owned reference; preserve Core public UUID validation. |
| Core business binding ID | Existing `fleet:<invitation_id>`; not the technical Enrollment ID. |
| Operation / invitation / gate version | Existing durable correlation, idempotency and ownership; no change of meaning. |

Queries select the active enrollment or latest revoked representative as specified; historical operation reads must return the original generation, never the latest Agent enrollment. Preserve one active enrollment per Agent and per associated Node. Remove credential-centric query projections, not credential-pair validation on auth/revoke paths. Trust is not session or health state.

### Enrollment and re-enrollment

```mermaid
sequenceDiagram
    participant C as Core
    participant F as Fleet
    participant A as Native Agent
    C->>C: Authorize and persist invitation intent
    C->>F: CreateInvitation (optional target)
    F-->>C: Pending invitation token
    A->>F: Existing HTTPS enrollment exchange
    F->>F: Atomic enrollment + scoped credentials + outbox
    F-->>A: Existing enrollment response
    F-->>C: Signed enrollment event v2 via Restate
    C->>F: GetEnrollmentOperation (historical)
    C->>C: Finalize business binding
```

Ordinary invitation = new Agent ID only. Targeted invitation = exact previously registered Agent, no active enrollment, latest revoked enrollment on the same Node. Fleet already implements targeted issue/exchange checks in G01.1; reuse them. Core must persist target (or absence) with the operation intent **before** RPC and reuse it on `replayPendingCreate`; target participates in fingerprint. A lost response must not turn a targeted invite into ordinary enrollment. Keep existing authorization, TTL, escrow, recovery and idempotency; no new Agent-facing fields. `--re-enroll` retains local Agent ID and uses the same exchange/recovery service with a new invitation/attempt.

### Durable unlink and event alignment

```mermaid
sequenceDiagram
    participant C as Core workflow
    participant F as FleetIdentityLifecycle
    participant M as Fleet MongoDB
    C->>F: CloseEnrollmentGate v2
    F->>M: Acquire fence and immutable snapshot
    F-->>C: Original Agent and Enrollment
    C->>F: UnlinkInstallation v2 (exact target)
    F->>M: Atomic revocation + operation history
    F-->>C: completed=true
    C->>C: Finalize business binding
    C->>F: CompleteEnrollmentGate v2
    F->>M: Release exact ownership
```

Native Restate service/handler names and JSON field names stay unchanged; v2 changes the technical meaning of `active_binding.binding_id`, `expected_binding_id` and event `data.fleet_binding_id` to Enrollment ID. Core `fleetBindingId` maps that value. Preserve event ID `enrollment:<invitation_id>`, HMAC scheme/prefix, ACK validation, transactional outbox, at-least-once delivery and deduplication. Reject v1 at clean cutover. Gate has OPEN/CLOSED only; completion is an operation result. gRPC and native gate handlers share one application history. An unknown technical outcome must not trigger premature reopen; historical replay must never revoke or mutate a later generation. Existing Restate retry/terminal classification stays authoritative.

## 4. Transport and infrastructure

| Setting | Target |
|---|---|
| Fleet listener | `FLEET_GRPC_LISTEN_ADDRESS=0.0.0.0:18083` in Compose |
| Core target | `FLEET_MANAGER_GRPC_TARGET=fleet-manager:18083` |
| Fleet TLS | Reuse `FLEET_HTTP_TLS_CERT_FILE`, `FLEET_HTTP_TLS_KEY_FILE`, `FLEET_HTTP_CLIENT_CA_FILE` |
| Core TLS | Reuse `FLEET_CA_CERTIFICATE_FILE`, `FLEET_CLIENT_CERTIFICATE_FILE`, `FLEET_CLIENT_KEY_FILE` |
| Identity | Verify Fleet CA + server SAN `fleet-manager`; verify Client CA + configured Core CN (`CORE_CLIENT_CN` in Infra). Reject Ingress identity even with a valid client chain. |
| Exposure | Private Docker network; only durability host tests use `127.0.0.1:38083`, with valid server-name verification. No production publish or Traefik path. |
| Other endpoints | Existing HTTPS 18081, OpAMP 18082, Restate 9080/9081 handlers and existing OTLP ports/config unchanged. |

Reuse three-CA PKI, existing service certs and mounted files. Check actual SAN/EKU/validity and identity before runtime; never disable hostname or chain validation, including test clients. No new cert variables/CA, insecure channel, permissive identity check or silent HTTP fallback. Use shared error mapping, bounded deadlines/retries (5s proposed default, configurable), typed errors and sanitized metadata; no inferred rollback on timeout. Keep stable request identity. Validate required response values, exact correlation and JS-safe gate versions (generated `int64` string mapping, no lossy cast). Bound inbound work and close resources on shutdown. Required gRPC listener startup must participate in readiness/failure cleanup.

## 5. Toolchain and cutover

- Use committed generated packages `internal/gen/fleet/v1` and `src/generated`. Buf v1.57.2; agreed plugin pins: protoc-gen-go v1.36.11, protoc-gen-go-grpc v1.5.1, ts-proto 2.7.7. Confirm actual versions/lockfiles rather than assume install output. Reuse checked runtime dependencies. `buf.gen.yaml` uses grpc-js, `forceLong=string` and existing timestamp/presence options.
- Generate from pinned shared submodule, not downloaded schema or edited copies. Add deterministic local scripts and CI regenerate/diff checks. Exempt only generated paths from incompatible LOC/style rules, with explicit documentation; keep build/typecheck, dependency/security checks. Preserve ≤450 LOC for handwritten Fleet production files.
- Development clean cutover: use new isolated Fleet/Core integration databases and Restate state (or explicit approved disposable reset); never replay v1 journals/outbox/bindings under v2. Do not automatically drop data or add migration/dual-read/write. Retain unrelated Core data and existing migration behavior.
- Remove replaced Core-only HTTP endpoints, adapters and `FLEET_MANAGER_BASE_URL` within the feature branch before acceptance. Move durability clients to gRPC and native workflow rather than retaining HTTP solely for tests. No production fallback.
- Production patch is staged configuration only. Do not merge auto-deploy infra branch or promote incompatible images. Existing Atlas records, Restate state and rollback need a separately approved coordinated cutover before release; old image rollback alone is not safe after changing data semantics.

## 6. Decisions and remaining evidence

Contract revision, eight RPCs, Enrollment ID, v2 native/event contracts, PKI reuse, private listener, no legacy compatibility and deferred rotation are the agreed execution baseline. Detailed implementation remains within existing repo coding policies. Actual cert handshake, runtime mapping, generation drift, v2 durability, native Agent E2E and remote CI are pending; see [PLAN.md](PLAN.md). No code or infrastructure deployment is authorized by this document alone.

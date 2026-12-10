# G01.1 — Design

Status: **Design frozen** (2026-12-07). Read [GOAL](GOAL.md) and [PLAN](PLAN.md). Baseline commits: Fleet `ef2b4c4`, Core `824d8caf`, Telemetry Agent `07fc7337`.

## 1. System boundaries

```mermaid
flowchart LR
  subgraph Core[Core Backend — NestJS]
    IAM[Business authorization and Node ownership]
  end
  subgraph Fleet[Fleet Manager — Go]
    API[HTTP / OpAMP / Restate adapters]
    I[Identity context: Registry / Enrollment / Credentials]
    API --> I
  end
  subgraph Edge[Managed host]
    CLI[Agent / agentctl: local agent_id]
    SUP[Supervisor: OpAMP token and UID]
    COL[Collector: OTLP token]
    CLI --> SUP
    SUP -->|sole Collector executor| COL
  end
  subgraph DB[MongoDB — Fleet database]
    A[(Agents / Enrollments / Credentials)]
    B[(Invitations / Attempts / Gates / Outbox)]
  end
  subgraph R[Restate runtime]
    WF[Durable operations and event delivery]
  end
  subgraph Obs[Observability platform]
    GW[OTLP Ingress]
    STORE[Telemetry storage]
    GW --> STORE
  end
  IAM -->|Internal HTTPS mTLS now; gRPC target| API
  CLI -->|HTTPS enrollment / recovery| API
  SUP -->|OpAMP WSS + bearer| API
  COL -->|OTLP + bearer| GW
  GW -->|HTTPS mTLS introspection| API
  I --> A
  I --> B
  WF -->|Lifecycle invocation| API
  API -->|Outbox publisher| WF
  WF -->|Business reconciliation| IAM
```

Core owns Node and asset association, IAM and business authorization. Fleet owns Agent identity and technical trust. Restate owns durable execution, not Fleet domain persistence. MongoDB is private to Fleet; no direct Core/Restate writes. Supervisor remains sole native Collector executor. Existing transport paths are preserved in G01.1 unless reviewed; diagram is a logical target, not deployed evidence.

| ID | Meaning / owner |
|---|---|
| `agent_id` | Canonical managed unit, generated locally as a lowercase 36-char UUIDv4, authorized by Fleet |
| `enrollment_id` | Independent immutable trust generation UUID, Fleet |
| `credential_id` | Non-secret record identifier, Fleet; bearer token is the secret |
| `instance_uid` | OpAMP protocol identity, bound only after authentication |
| `node_id` | External asset reference, Core |
| `invitation_id` / `enrollment_attempt_id` | Authorization / retry-recovery identity, not Agent identity |
| `operation_id` | Core/Fleet business operation and durable retry correlation |

## 2. Lifecycle and ownership

```mermaid
flowchart TD
  L[Install: generate and persist agent_id] --> X[Exchange authorized invitation]
  X --> Q{Identity authorization}
  Q -->|New ID + ordinary invitation| C[Create Agent + Enrollment + credentials]
  Q -->|Existing ID + explicit target_agent_id + same previous Node + no active generation| N[Reuse Agent; new generation]
  Q -->|Otherwise| D[Reject]
  C --> O[Operate / reconnect]
  N --> O
  O --> V[Revoke exact enrollment; keep Agent]
  V --> X
```

- First enrollment creates Agent only at transaction commit. Restart/reconnect retain local ID; recovery replays exact attempt only if proof, TTL and current trust are valid. A lost response must not create a new generation.
- A fresh install without trusted local state defaults to a new ID. Reinstall retaining ID still requires valid trust or explicit authorization. A clone must be provisioned with fresh identity. Copied valid secrets cannot be distinguished by ID/token alone; do not claim clone detection. G01.3 addresses session fencing, not hardware ownership proof.
- **Frozen identity reuse policy (F02):** ordinary invitations (`target_agent_id` omitted) are new-ID only; exchanging an existing `agent_id` (active or revoked) is rejected with `409 ENROLLMENT_CONFLICT`. Authorized Core-issued targeted invitations (`target_agent_id` set to a canonical lowercase UUID) may reuse an existing inactive Agent **only on the Agent's previous `node_id`**, with no `ACTIVE` enrollment and latest `REVOKED` enrollment matching that `node_id`. Cross-Node reassignment is out of scope for G01.1 (`409 ENROLLMENT_CONFLICT`). Invitation fingerprint/idempotency binds `target_agent_id`. Recovery proof is attempt-specific, not durable ownership proof. Core backend (`POST /fleet/invitations`, `RequestFleetInvitationUseCase`, `FleetInvitationHttpAdapter`) requires a follow-up update to pass `target_agent_id` before cross-repo Core→Agent re-enrollment E2E can pass.
- Rotation later changes credential, not enrollment or Agent; revocation changes trust, not existence. No Agent health/online status enum; Inventory composes trust, sessions and observations in later slices.

## 3. Domain and logical components

```mermaid
classDiagram
  class Agent { 
    AgentID id
    Time registeredAt
  }
  class Enrollment {
    EnrollmentID id
    AgentID agentID
    InvitationID invitationID
    NodeID optionalNodeRef
    EnrollmentStatus status
    Time enrolledAt
    Time revokedAt
  }
  class Credential {
    CredentialID id
    EnrollmentID enrollmentID
    CredentialScope scope
    CredentialStatus status
    Time expiresAt
  }
  class Principal {
    AgentID agentID
    EnrollmentID enrollmentID
    CredentialID credentialID
  }
  Agent "1" --> "1..*" Enrollment : history
  Enrollment "1" --> "1..*" Credential : scoped access
  Principal ..> Agent : authenticated identity
  Principal ..> Enrollment : exact generation
  Principal ..> Credential : authentication evidence
```

Class diagram is conceptual Go struct/relationship design, not required method signatures. Agent ID is immutable. New enrolled Agent has at least one generation. One active enrollment per Agent; AR-IMMS additionally allows one active enrollment per Node, not a generic Fleet invariant. Every credential belongs to one generation, with matching Agent reference. Revocation invalidates all credentials of the exact generation atomically. Missing/unknown/mismatched authority fails closed.

| Component (within Identity) | Responsibility |
|---|---|
| Agent Registry | Canonical resource and lookup; no standalone registration use case |
| Enrollment | Invitation, authorization, exchange/recovery and atomic persistence |
| Credential Authority | Scoped high-entropy bearer issuance, digest verification, expiry and revocation |
| Lifecycle | Gate fencing, exact-generation revoke/unlink, canonical operation replay |
| Identity Queries | Agent-based read model, compose enrollment and technical binding |
| Session Authorization | Authenticate before binding UID; recheck trust on subsequent messages |
| Outbox | Persist event with enrollment, publish after commit using existing Restate integration |

```mermaid
flowchart TD
  D[Delivery adapters] --> U[Application use cases]
  U --> P[Application ports]
  U --> M[Domain]
  P --> M
  S[Mongo adapters] -->|implement| P
  S --> M
  S --> DB[(MongoDB)]
  W[Composition root] -.-> U
  W -.-> S
```

No framework, Mongo, protobuf or OpAMP imports in domain/application. Restate adapter is a delivery/integration boundary. Use cases depend on narrow interfaces; do not create a generic repository framework.

## 4. Physical model and indexes

Use existing Mongo replica-set transaction support. IDs are non-secret strings; `agent_id` enforces canonical lowercase 36-char UUID (`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, no whitespace or silent lowercasing) per F01. `enrollment_id` is an independent Fleet-generated UUID decoupled from `invitation_id` per F03. Store UTC BSON Date timestamps, not JSON strings. Domain IDs serve as `_id` for the three core collections. Fields below describe required meaning, not exact Go declarations.

```mermaid
erDiagram
  AGENT ||--|{ ENROLLMENT : has
  ENROLLMENT ||--|{ CREDENTIAL : grants
  INVITATION ||--o| ENROLLMENT : authorizes
  ENROLLMENT ||--o{ ATTEMPT : recovery
  AGENT {
    string _id PK
    date registered_at
  }
  ENROLLMENT {
    string _id PK
    string agent_id FK
    string invitation_id FK
    string node_id "optional external reference"
    string status
    date enrolled_at
    date revoked_at
  }
  CREDENTIAL {
    string _id PK
    string enrollment_id FK
    string agent_id FK
    string credential_hash
    string scope
    string status
    date issued_at
    date expires_at
    date revoked_at
    string instance_uid "optional OpAMP only"
  }
```

| Collection | Action and indexes (besides `_id`) |
|---|---|
| `identity_agents` | Add with strict `$jsonSchema` validator; `_id` canonical UUID |
| `identity_enrollments` | Add with strict `$jsonSchema` validator; unique `invitation_id_1`; partial unique `agent_id_active_1` (`status: "ACTIVE"`); partial unique `node_id_active_1` (`node_id: {$type: "string"}, status: "ACTIVE"`); `agent_id_enrolled_at_1` (`agent_id: 1, enrolled_at: -1, _id: -1`) |
| `identity_credentials` | Replace `identity_installations` with strict `$jsonSchema` validator (forbidding `instance_uid` on `otlp.write`); unique `credential_hash_1`; partial unique `enrollment_id_1_scope_active_1` (`status: "ACTIVE"`); partial unique `instance_uid_active_opamp_1` (`instance_uid: {$type: "string"}, scope: "opamp.connect", status: "ACTIVE"`); `enrollment_id_1` |
| `identity_enrollment_invitations` | Preserve operation/invitation/token uniqueness, authenticated principal + idempotency hash; add optional `target_agent_id` bound in fingerprint and `enrollment_id` on redemption |
| `identity_enrollment_attempts` | Preserve unique attempt and TTL; reference exact `enrollment_id`; retain proof/digest and encrypted result |
| `identity_enrollment_invitation_escrow` | Preserve expiry TTL and encrypted secret |
| `identity_enrollment_gates` | Preserve Node `_id`, version/touch fencing; derive active binding from `identity_enrollments` + `identity_credentials`; remove legacy `ChangeGate` fields |
| `identity_enrollment_gate_operations` | Preserve operation `_id`, Node/operation lookup and immutable transition/completion replay outcome; remove legacy `CHANGE` operation support |
| `identity_enrollment_outbox` | Preserve available_at + _id pending delivery query and immutable event identity |
| `identity_schema_migrations`, `identity_installations` | Removed from runtime; startup fails closed without mutating or dropping if either collection is present |

Credential Agent ID is deliberate denormalization for authentication; writes enforce same Agent ID as Enrollment. Only high-entropy token digest stored in credentials; encrypted bounded recovery result/escrow retained under existing protection. Scope required, expiry checked at request time. Partial indexes use explicit status/scope/presence filters; expiry does not change ACTIVE automatically; no rotation until lifecycle policy is defined. TTL only for temporary records; no TTL on canonical Agent/trust history. UID stays on credential in this slice; revisit protocol identity separation before rotation (G01.2/G01.3).

Startup: initialize collections/validators/indexes idempotently, fail readiness on incompatible schema or missing guarantees. Reject legacy DB rather than silently starting against empty new collections beside old data. Developer provisions isolated fresh Fleet database explicitly; Core data is not automatically reset. No production reset, automatic drop, rollback to incompatible binary or migration promised. Fresh deployment requires coordinated Core/Agent re-enrollment if approved. Mongo references are logical, not enforced FKs.

## 5. Transaction and read semantics

```mermaid
sequenceDiagram
  participant A as Agent
  participant F as Fleet application
  participant M as Mongo transaction
  participant R as Restate
  A->>F: exchange (attempt, agent ID, invitation, proof)
  F->>M: check replay, invitation, target and gate
  Note over F,M: New attempt only: register/resolve Agent, create Enrollment and two credentials
  F->>M: redeem invitation, clear escrow, persist encrypted attempt + outbox
  M-->>F: commit or rollback all
  F-->>A: existing response shape
  F->>R: dispatch committed outbox asynchronously
```

Enrollment Store owns transaction; helpers participate in same session context, no nested transactions or remote calls in callback. Retried callback cannot emit external effects; stable operation/attempt/result identities. Revoke and unlink resolve exact generation from captured binding, atomically revoke enrollment and credentials; gate fencing, invitation cancellation and canonical outcome preserved. A replay for an older generation must not revoke a new one. Verification checks strict scope, active/nonexpired credential and valid enrollment/Agent authority; choose consistent read/write strategy, prove revoke races fail closed. Authenticated UID bind and later messages must use exact credential and generation. Registry queries begin at Agent and compose related trust state, not group credential records. Retain existing read response mapping until reviewed cutover; no new parallel query implementation.

## 6. Contracts and interfaces

External contracts (current Fleet source is baseline, not proof of shared acceptance):

| Boundary | G01.1 behavior |
|---|---|
| Agent HTTPS `POST /v1/enrollment/exchanges` | Existing `enrollment_attempt_id`, `agent_id`, `invitation_token`, `recovery_proof`; 201 result includes scoped OpAMP and nested `otlp_credential` |
| Agent HTTPS `POST /v1/enrollment/recoveries` | Existing attempt/Agent/proof; 200 same authorized result; no-store; reject revoked/expired recovery |
| Core internal HTTPS | Existing mTLS invitation (`POST /internal/v1/enrollment/invitations` with optional `target_agent_id`), cancel, operation status, installations list/detail, active Node binding, gate close/complete and unlink endpoints. Legacy `POST /internal/v1/enrollment/nodes/{node_id}/gate` removed; no new revocation HTTP endpoint added |
| Supervisor | Existing OpAMP WSS bearer + authenticated 16-byte UID binding; no new protocol extension |
| OTLP ingress `POST /internal/v1/otlp/credentials/introspect` | Separate trusted gateway client; existing active result and IDs/scope; invalid token 200 active=false; unavailable 503 |
| Restate | Preserve existing CloseGate/Unlink/CompleteGate contract, fence and operation replay; preserve enrollment completed event fields |

HTTP Problem Details, request correlation, bounded payloads, secret redaction and mTLS principals remain. Preserve error semantics: conflict 409, rejected invitation/recovery 401, expired invitation 410, invalid input 400, unavailable 503. Do not expose secrets in read APIs. OpenAPI must describe actual OTLP credential response; review the entire affected wire schema against shared contracts.

Internal interface direction (illustrative, not mandatory signatures):

```mermaid
classDiagram
  class AgentReader {
    <<interface>>
    GetByID(ctx, agentID)
  }
  class EnrollmentStore {
    <<interface>>
    CreateInvitation()
    CancelInvitation()
    Enroll()
    Recover()
  }
  class IdentityVerifier {
    <<interface>>
    Verify(ctx, token)
  }
  class OTLPVerifier {
    <<interface>>
    VerifyOTLP(ctx, token)
  }
  class SessionAuthorizer {
    <<interface>>
    BindAndAuthorize(ctx, principal, uid)
  }
  class MongoAgentRepository
  class MongoEnrollmentStore
  class MongoCredentialStore
  MongoAgentRepository ..|> AgentReader
  MongoEnrollmentStore ..|> EnrollmentStore
  MongoCredentialStore ..|> IdentityVerifier
  MongoCredentialStore ..|> OTLPVerifier
  MongoCredentialStore ..|> SessionAuthorizer
  MongoEnrollmentStore --> MongoAgentRepository : same transaction
  MongoEnrollmentStore --> MongoCredentialStore : same transaction
```

Reuse current `EnrollmentReader`, gate/revoke/unlink ports where sufficient; introduce narrow `AgentReader` registry read. `Principal` replaces `InstallationID` terminology with `AgentID` and carries exact `EnrollmentID` + `CredentialID`; no persistence of `Principal`. `RevokeAgent` and `ChangeGate` are removed; exact-generation `RevokeEnrollment` is the sole revocation mechanism. Existing Core wire `installation_id`/`fleet_binding_id`/`expected_binding_id`/`credential_id` mapping stays mapped to the OpAMP `credential_id` and `EnrollmentCompleted.EventID` remains `"enrollment:" + invitation_id` for G01.1 until G01.2 gRPC cutover.

## 7. Core–Fleet gRPC direction

User proposed gRPC for typed internal communication. Adopt as target: shared versioned Protobuf, Go server / NestJS client, mTLS, deadlines, error mapping, request/operation idempotency. Buf/code generation is recommended, not a frozen toolchain. Shared `.proto` location in `docs/shared/` is proposed subject to shared owner approval. No broad gRPC implementation in G01.1. G01.2 owns lifecycle RPC cutover; G01.6 owns Inventory RPC. Remove superseded internal REST routes only after both sides and tests cut over. Existing Agent HTTPS, OpAMP, OTLP and Restate native invocation remain separate; gRPC does not replace durable workflows. Do not create speculative RPCs or expose generated types in domain/application.

## 8. Decision register and freeze gates

| Decision | Status |
|---|---|
| First-class Agent, existing Identity context, clean architecture, Mongo/Go/Restate unchanged | Frozen (agreed in planning) |
| No legacy data migration or dual implementations; direct refactor & fresh DB cutover without auto-drop (F04) | Frozen — approved 2026-12-07 |
| Canonical lowercase UUID `agent_id` enforced in Fleet (F01) | Frozen — approved 2026-12-07 |
| Targeted re-enrollment via optional `target_agent_id` restricted to previous `node_id`; ordinary invitations new-ID only (F02) | Frozen — approved 2026-12-07 (Core follow-up required for live Core→Agent re-enroll) |
| Independent internal `enrollment_id` while preserving external `fleet_binding_id` / outbox semantics; remove `ChangeGate` and `RevokeAgent`; keep HTTP unlink (F03) | Frozen — approved 2026-12-07 |
| gRPC for Core–Fleet internal communication; phased cutover in G01.2 / G01.6 | Frozen — deferred from G01.1 |
| No separate registration endpoint; no speculative components, rotation or standalone onboarding | Frozen slice scope baseline |

| Gate | Resolution / owner |
|---|---|
| F01 — Shared baseline | **Resolved (2026-12-07):** Inspected `telemetry-agent` (`07fc7337`) and `core-backend` (`824d8caf`). Canonical lowercase 36-char UUID confirmed across `telemetry-agent` and `otlp-ingress`. |
| F02 — Identity reuse | **Resolved in Fleet (2026-12-07):** Fleet implements optional `target_agent_id` restricted to the Agent's previous `node_id`; ordinary invitations reject existing IDs. Cross-repo Core follow-up (`POST /fleet/invitations`, `RequestFleetInvitationUseCase`, `FleetInvitationHttpAdapter`) tracked before cross-repo re-enroll E2E. |
| F03 — Generation/binding | **Resolved (2026-12-07):** Independent internal `enrollment_id` UUID; external `fleet_binding_id` / `expected_binding_id` / `credential_id` remain OpAMP `credential_id` and `event_id` remains `"enrollment:" + invitation_id` until G01.2. Legacy `ChangeGate` and `RevokeAgent` removed; HTTP `/internal/v1/nodes/{node_id}/unlink` retained. |
| F04 — Clean DB cutover | **Approved (2026-12-07):** Clean schema initialization on fresh DB; fail closed on legacy `identity_installations` / `identity_schema_migrations` without dropping or migrating. |

Older architecture docs mention migration/compatibility: local G01.1 clean-break direction supersedes legacy-data preservation for this development slice only, not security, business behavior or shared contract ownership. Update affected local docs; do not edit shared submodule without review. No implementation or tests performed in this planning pass.

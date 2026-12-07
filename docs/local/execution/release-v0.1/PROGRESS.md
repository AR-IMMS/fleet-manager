# Release v0.1 — Progress

Updated: 2026-12-07 after completing G01.2 P1–P5 across `fleet-manager`, `core-backend`, `ar-imms-infra`, and `telemetry-agent` (all local gates, isolated durability crash-recovery suites, and live native Windows E2E stages a–i PASS; remote GitHub Actions CI & Linux runners pending push).

| Item | Status | Evidence / next action |
|---|---|---|
| Business Analysis | 8/8 capabilities reported in prior plan | Product docs |
| G01 planning | Draft ready (F04 clean-break aligned) | Parent `GOAL.md` / `PLAN.md` |
| G01.1 Agent Identity | Local, cross-repo & native E2E complete (`AC01`–`AC18`, `AC20` PASS; `AC19` remote CI pending) | `goal-01-fleet-foundation/g01.1-agent-identity/` (`DESIGN.md` frozen for F01–F04) |
| G01.2 Enrollment & Credential Lifecycle | P1–P5 implemented & verified locally (`AC01`–`AC16` PASS; `AC17` remote CI pending) | `goal-01-fleet-foundation/g01.2-enrollment-lifecycle/VERIFICATION.md` & `PROGRESS.md` |
| G01.3 Session Management | Pending | — |
| G01.4 Observation Management | Pending | — |
| G01.5 Capability Resolution | Pending | — |
| G01.6 Inventory API | Pending | Core–Fleet gRPC reads |
| G01.7 Security & Regression | Pending | — |
| G01.8 Release Verification | Pending | — |
| Custom OTel Distribution | Planned, parallel | Parity verification |
| Core Backend Follow-up | Complete & verified in cross-repo E2E | Targeted `target_agent_id` invitation (`a6a70dad2a0330ed8a1fe4df01d3b069952c8ad8`), canonical UUID validation, verified in native E2E stages g–i |

## G01.1 planning / acceptance

Design freeze gates F01–F04 are resolved in `goal-01-fleet-foundation/g01.1-agent-identity/DESIGN.md`. `fleet-manager` implementation, schema cutover, unit tests, real MongoDB 8 replica-set integration tests, official OpAMP Supervisor `v0.160.0` E2E tests, `core-backend` targeted-invitation support, and live cross-repo native Windows `telemetry-agent` E2E are complete; remote GitHub Actions CI (`quality-gate`, Linux runner, security scans) remains pending push.

| AC | Status | Evidence |
|---|---|---|
| AC01 | PASS | Separate `identity_agents` collection + `domain.Agent` + `AgentReader` / `MongoAgentRepository`; verified by `TestEnrollmentCredentialPairing`, `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents` |
| AC02 | PASS | Atomic first exchange creates `identity_agents`, active `identity_enrollments` with independent `enrollment_id`, and `opamp.connect` + `otlp.write` credentials; verified by `TestEnrollmentCredentialPairing` |
| AC03 | PASS | Fleet + official Supervisor `v0.160.0` + MongoDB restart/reconnect (`TestSupervisorUIDContinuityWithRetainedAndFreshState`) AND live native Windows `agentctl.exe` + Supervisor `v0.160.0` + Collector `0.160.0` restart in E2E stage `d` preserved `agent_id`, `enrollment_id`, and `instance_uid` |
| AC04 | PASS | Same-attempt exchange retry & recovery return original authorized credentials without duplicate resources or outbox events; verified by `TestConcurrentExchangeReplaysOneCredential`, `TestRecoveryCredentialLifecycle`, `TestEnrollmentOutboxAtomicityAndLease` |
| AC05 | PASS | Concurrent duplicate new-`agent_id` exchanges conflict (`ErrEnrollmentConflict`); active Node policy preserved; verified by `TestConcurrentOrdinaryExchangesRejectDuplicateAgentID`, `TestFencedGateCloseRacingExchangeReportsWinningBinding`, `TestSchemaValidatorsAndPartialIndexesEnforceInvariants` |
| AC06 | PASS | Exact-generation revocation revokes both credentials + enrollment while retaining `identity_agents` and trust history; verified by `TestFencedRevocationLifecycle`, `TestEnrollmentCancellationAndAgentCredentialRevocation`, `TestVerifierBindingAndRevocationFence` |
| AC07 | PASS | Fleet targeted re-enrollment (`target_agent_id` on previous `node_id`), Core `RequestFleetInvitationUseCase`, AND live native Windows E2E stages `g`–`i` proved targeted re-enrollment preserving `agent_id` with a new UUIDv4 `enrollment_id`, new `opamp.connect` + `otlp.write` credentials, and retained revoked gen1 history |
| AC08 | PASS | `domain.Agent` and `identity_agents` / `identity_enrollments` (`node_id` optional) represent and read Node-less Agents; verified by `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents`, `TestInstallationLookupIgnoresOTLPRecords` |
| AC09 | PASS | `GetInstallationByAgentID`, `ListInstallations`, and `MongoAgentRepository.GetByID` root in `identity_agents`, return `REVOKED`-only and Node-less states with ascending `agent_id` cursor; verified by `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents` |
| AC10 | PASS | Ordinary invite reuse, missing target, active target, cross-Node reassignment, wrong exchange `agent_id`, and wrong recovery proof fail closed; verified by `TestTargetedReEnrollmentAndOrdinaryReuseRejection`, `TestEnrollmentStoreValidation`, and E2E stage `f` |
| AC11 | PASS | Cross-scope token use (`otlp.write` on OpAMP `Verify`/UID bind, `opamp.connect` on `VerifyOTLP`) fails closed; verified by `TestVerifierBindingAndRevocationFence`, `TestEnrollmentExchangeRecoveryAndGateSerialization` |
| AC12 | PASS | Expired/revoked tokens, revoked enrollments, and missing `identity_agents` records fail closed; verified by `TestVerifierBindingAndRevocationFence`, `TestRecoveryCredentialLifecycle`, `TestCredentialInputsAndUnavailableStoreFailClosed`, and E2E stage `f`/`i` (`401`) |
| AC13 | PASS | Conflicting OTLP credential or outbox failure rolls back transaction with zero partial Agent/Enrollment/Credential/attempt/outbox/gate state; verified by `TestEnrollmentCredentialPairRollback`, `TestEnrollmentOutboxAtomicityAndLease`, `TestTechnicalUnlinkRollback` |
| AC14 | PASS | Delayed `RevokeEnrollment` and `UnlinkInstallation` retries use exact generation anchor and cannot disturb newer active generations; verified by `TestFencedRevocationLifecycle`, `TestTechnicalUnlinkLifecycle`, and `fm11b-recovery.ts` |
| AC15 | PASS | Strict `$jsonSchema` validators + partial/unique indexes enforce canonical lowercase UUID `agent_id`, allowed scopes/statuses, single active enrollment per Agent/Node, and single active credential per `(enrollment_id, scope)`; verified by `TestSchemaValidatorsAndPartialIndexesEnforceInvariants` |
| AC16 | PASS | Removed `Migrate`, `EnsureIndexes`, `StoreActiveCredential`, `RevokeAgent`, `Revoke`, `ChangeGate`, `opampScopeFilter`, `identity_installations`, `identity_schema_migrations`, and legacy unpaired recovery fallbacks; verified by source scan, `go test -race -count=1 ./...`, `TestFencedRevocationRejectsInconsistentPairs` |
| AC17 | PASS | `InitializeSchema` creates validators and indexes idempotently on clean DB and fails closed without mutating legacy or conflicting DBs; verified by `TestInitializeSchemaCreatesValidatorsAndIndexesIdempotently`, `TestConcurrentInitializeSchemaConverges`, `TestInitializeSchemaFailsClosedOnLegacyCollectionsWithoutMutation`, `TestInitializeSchemaFailsClosedOnConflictingIndexOrValidator`, `TestApplicationRunFailsBeforeListenersOnIdentityIndexConflict` |
| AC18 | PASS | Fleet unit/HTTP/OpAMP/Restate/MongoDB replica-set/Supervisor `v0.160.0`, Core 146/146 Jest suites, Infra 26/26 bootstrap tests, Telemetry Agent 53/53 packages, isolated durability (`smoke.ts`, `fleet-api.ts`, `fm11b-boundaries.ts`, `fm11b-recovery.ts`), and live native Windows E2E stages `a`–`i` all PASS |
| AC19 | Partial | Local `gofmt`, LF check (`0` CRLF), max production file `314` LOC (`<= 450`), `go vet`, `go build -buildvcs=false`, `go mod tidy -diff`, `golangci-lint v2.15.0` (`0` issues), Windows race/Mongo/Supervisor tests, Core gates, and Agent Windows race tests PASS; remote GitHub Actions CI (`quality-gate`, Linux runner, `govulncheck`/`gosec`/`gitleaks`) pending push |
| AC20 | PASS | Local architecture (`system-overview.md`, `agent-registration.md`, `identity-verification-and-supervisor-binding.md`), G01/G01.1/G01.2 docs (`VERIFICATION.md`), and OpenAPI specs match implementation; no secrets persisted or leaked (`TestEnrollmentExchangeRecoveryAndGateSerialization` + secret scan `0` hits) |

## G01.2 planning / acceptance

Baseline shared contract revision across `fleet-manager`, `core-backend`, and `telemetry-agent`: `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4` (`telemetry-agent/docs/shared` synchronized on `feat/fleet-implement`).

### Verified Repository Revisions (feat/fleet-implement)

| Repository | Commit SHA | Verification Summary |
|---|---|---|
| `fleet-manager` | `ef0de5555ac2d736cf3fb09972107f063c890773` (over `43226c046e53b48d93b63a4e7893c261004f7e8a`) | `check-proto-gen.ps1`, `go vet`, `go build -buildvcs=false`, `go test -race -count=1 ./...`, `fm11fault` unit/build, MongoDB replica-set (`-tags=integration`), Supervisor `v0.160.0` (5/5), `golangci-lint v2.15.0` (0 issues), LF & LOC (`314 <= 450`), `go mod tidy -diff`, durability & native E2E PASS |
| `core-backend` | `a6a70dad2a0330ed8a1fe4df01d3b069952c8ad8` | `proto:check`, `typecheck`, `lint` (`eslint` + `check-architecture.mjs`), `format:check`, `test:architecture` (4/4), `test:cov --runInBand` (146/146 suites, 764/764 tests), `build`, `fleet-api.ts`, `fm11b-boundaries.ts`, `fm11b-recovery.ts` (7/7), native E2E PASS |
| `ar-imms-infra` | `4995df940c31c202a248646bfd0e7d4846891b02` | `git diff --check`, 26/26 `tests/bootstrap`, `docker compose --env-file deploy/.env -f deploy/compose.yaml -f deploy/compose.local.yaml config --quiet`, isolated `ar-imms-durability` runtime PASS |
| `telemetry-agent` | `b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b` | `docs/shared` @ `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`; `go vet ./...` & `go test -race -count=1 ./...` (53/53 packages) PASS; live native Windows E2E stages `a`–`i` PASS; clean-clone `-buildvcs=true` verified (`vcs.modified=false` without local untracked files) |

> **Reproducibility note (`telemetry-agent` `+dirty` suffix):** E2E `v1/status` reported `agent_version: v0.1.3-0.20261207111904-b165271b96c5+dirty` solely because Go `-buildvcs=true` flags pre-existing untracked local directories (`.local-verification/`, `docs/local/architecture/c4/`, `docs/local/requirements/v0.1.4a-next/ar-imms-telemetry-agent-post-consolidation-review.md`); zero tracked files were modified, and a clean local clone of `b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b` builds cleanly with `vcs.modified=false` (`VERIFICATION.md` section 2).

### G01.2 Acceptance Matrix (AC01–AC17)

| AC | Status | Evidence |
|---|---|---|
| AC01 | PASS | Equal pinned `docs/shared` revision (`04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`) across Fleet, Core & Agent; `fleet-manager/scripts/ci/check-proto-gen.ps1` and `core-backend/scripts/check-proto-gen.mjs` PASS with zero drift |
| AC02 | PASS | `internal/platform/grpcapi.Server` + 8 unary `FleetService` RPCs wired to Core `FleetGrpcClient` over 3-CA mTLS (`18083`/`38083`); verified by cross-process TLS smoke, `fleet-api.ts`, `fm11b-boundaries.ts`, `fm11b-recovery.ts`, and E2E `a`–`i` |
| AC03 | PASS | Untrusted/wrong CA, wrong server hostname, and Ingress CN client cert (`PERMISSION_DENIED`) fail closed in `fleet-grpc-client.tls.spec.ts` & live mTLS smoke; zero insecure fallback (`TestRemovedCoreInternalRestRoutesReturnNotFound` checks removed HTTP) |
| AC04 | PASS | Generated-proto adapters & `fleet-query.dto.ts` + `fleet-invitation.controller.ts` enforce canonical UUID/UUIDv4, presence, enum, timestamp, JS-safe fence, and typed errors without secret leaks (`fleet-grpc-adapters.spec.ts`, `fleet-query.dto.spec.ts`, `fleet-api.ts` 400/404 checks) |
| AC05 | PASS | Ordinary invitation, atomic first exchange, and same-attempt recovery retain idempotency and dual scoped credentials (`TestEnrollmentCredentialPairing`, `TestRecoveryCredentialLifecycle`, `smoke.ts`, E2E stages `a`–`b`) |
| AC06 | PASS | Outbox `schema_version: 2`, Restate snapshot, historical operations, and Core `fleetBindingId` use UUIDv4 `enrollment_id` while Core business `bindingId` remains `fleet:<invitation_id>`; verified by `cross_transport_lifecycle_test.go`, `fleet-api.ts`, and E2E stages `b` & `h` |
| AC07 | PASS | List/detail/active-by-Node queries preserve cursor/filter/absence/conflict handling (`TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents`, `fleet-query.dto.spec.ts`, `fleet-api.ts` returning `400` on non-UUID & `404` on unknown UUID) |
| AC08 | PASS | gRPC & Restate `closeGate`/`completeGate` share persisted operation history and return original snapshot on cross-transport replay (`cross_transport_lifecycle_test.go`, `fm11b-boundaries.ts`) |
| AC09 | PASS | Native v2 Restate unlink verifies exact Node/Agent/Enrollment/operation/fence, atomically revokes both scoped credentials, retains Agent/history, revokes Core binding, and closes/completes gate (`cross_transport_lifecycle_test.go`, E2E stages `e` & `h`) |
| AC10 | PASS | Lost responses, outages, dispatcher lease crashes (`after-claim`, `before-ack`), stale unlink/complete, and Restate crash barriers (`before-commit`, `after-commit`) reconcile cleanly without touching newer generations (`cross_transport_lifecycle_test.go`, `fm11b-recovery.ts` 7/7 scenarios PASS) |
| AC11 | PASS | Core `POST /api/v1/fleet/invitations` accepts optional canonical lowercase UUID `target_agent_id`, stores immutable intent/fingerprint before Fleet create, replays target on lost response, and rejects mismatched replay (`fleet-invitation.controller.spec.ts`, `request-fleet-invitation.use-case.spec.ts`, E2E stage `g`) |
| AC12 | PASS | Same-Node targeted re-enrollment via `agentctl.exe enroll --re-enroll` preserves `agent_id`, issues new UUIDv4 `enrollment_id` + `opamp.connect`/`otlp.write` credentials, and keeps gen1 credentials denied (`cross_transport_lifecycle_test.go`, E2E stages `g`–`i`) |
| AC13 | PASS | Ordinary invite reuse (`409 ENROLLMENT_CONFLICT`), wrong target, active target, cross-Node target, invalid recovery proof (`401 RECOVERY_REJECTED`), and concurrent conflicting exchange fail closed (`cross_transport_lifecycle_test.go`, E2E stage `f`) |
| AC14 | PASS | Signed v2 events & Restate `schema_version: 2` contracts accepted; v1/invalid payloads/bad HMAC rejected (`403`/`400`) while keeping existing `fleet-enrollment-v1:` signing & service names (`enrollment-event.handler` specs, `fleet-api.ts`, `cross_transport_lifecycle_test.go`) |
| AC15 | PASS | Native Windows `agentctl.exe` + official Supervisor `v0.160.0` + Collector `0.160.0` restart preserved `agent_id`/`enrollment_id`/`instance_uid`; OTLP accepted into OTEL Gateway & Prometheus PromQL (`up=1`, advancing `system_cpu_time_seconds_total`, `system_memory_usage_bytes`) in both gen1 & gen2; gen1 token denied (`401`) (E2E stages `c`, `d`, `f`, `i`) |
| AC16 | PASS | Superseded Core-only Fleet HTTP routes (`TestRemovedCoreInternalRestRoutesReturnNotFound` 404), `FleetHttpClient`, `*http-adapter.ts`, and `FLEET_MANAGER_BASE_URL` removed (`test_grpc_cutover_removes_obsolete_transport_settings`); Agent HTTPS, OpAMP, OTLP Ingress introspection, and Supervisor suites (5/5) pass |
| AC17 | Partial | Isolated `ar-imms-durability` Compose + `fleet-api.ts` + `fm11b-boundaries.ts` + `fm11b-recovery.ts`, all mandatory local Fleet/Core/Infra/Windows Agent gates, clean teardown, `PROGRESS.md`, and `VERIFICATION.md` PASS; remote GitHub Actions CI, Linux Agent runner, and remote security scans pending push |

### Phase Summary (G01.2 P1–P5)

- **P1 — Foundation (PASS):** Private mTLS gRPC server & 8 RPCs in `fleet-manager`, `FleetGrpcClient` & adapters in `core-backend`, reproducible `buf` proto checks, 3-CA mTLS negative checks, and `ar-imms-infra` config/bootstrap validation.
- **P2 — Lifecycle Alignment (PASS):** Propagated UUIDv4 `EnrollmentID` across gRPC, reads, gate snapshots, Restate `FleetIdentityLifecycle`, and Event v2 (`fleet_binding_id`); removed credential joins on registry reads; verified `cross_transport_lifecycle_test.go`.
- **P3 — Targeted Enrollment Integration (PASS):** Core `target_agent_id` authorization, pre-RPC persistence, idempotent replay fingerprint differentiation, and cross-repo failure-path tests.
- **P4 — Cutover & Cleanup (PASS):** Removed legacy Core internal Fleet REST routes/adapters/`FLEET_MANAGER_BASE_URL`; migrated `test/integration/fleet-durability/*` to gRPC/v2; updated OpenAPI and architecture docs.
- **P5 — E2E Verification & Gates (PASS locally; remote CI pending):** Passed `telemetry-agent` (53/53 packages), `fleet-manager` Supervisor `v0.160.0` (5/5) + MongoDB replica-set + fault gates, isolated `ar-imms-durability` suites (`smoke.ts`, `fleet-api.ts`, `fm11b-boundaries.ts`, `fm11b-recovery.ts` 7/7), live elevated native Windows `agentctl.exe` E2E stages `a`–`i` with Prometheus PromQL proof, final mandatory gates across all 4 repos (`core-backend` 146/146 suites / 764/764 tests), and isolated environment cleanup (`0` remaining durability containers/volumes; normal `ar-imms` stack untouched). Detailed sanitized logs & runbook in [VERIFICATION.md](goal-01-fleet-foundation/g01.2-enrollment-lifecycle/VERIFICATION.md).

## Release gates

| Gate | Status | Notes |
|---|---|---|
| Contract / ownership | PASS | `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4` pinned across Fleet, Core & Agent; zero proto drift |
| Functional | PASS | G01.1 & G01.2 cross-repo functional, targeted re-enrollment, and crash-recovery flows verified |
| Native E2E | PASS (Windows) | Native Windows `agentctl.exe` + Supervisor `v0.160.0` + Collector `0.160.0` + OTLP + PromQL stages `a`–`i` PASS; Linux runner CI pending push |
| Regression | PASS | Unit, MongoDB replica-set, Supervisor `v0.160.0`, Core 146 suites, Infra 26 tests, Agent 53 packages, and durability suites PASS |
| Architecture | PASS | Domain/application free of transport/driver leaks (`golangci-lint` depguard 0 issues; `check-architecture` 0 new violations; `test:architecture` 4/4) |
| Security | Partial | mTLS, RBAC, scope/target/recovery isolation, Windows credential ACL, and secret redaction tests PASS locally; CI `gosec`/`govulncheck`/`gitleaks` pending push |
| CI/CD | Pending | All local Windows quality gates PASS across all 4 repos; remote GitHub Actions workflows pending push |
| Operational deployment/rollback | Pending | Release-level verification after G01.1–G01.8 |

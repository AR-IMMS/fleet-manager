# Release v0.1 — Progress

Updated: 2026-12-07 after `fleet-manager` G01.1 implementation and local/MongoDB/Supervisor verification. No cross-repo E2E or remote CI check is claimed PASS without execution.

| Item | Status | Evidence / next action |
|---|---|---|
| Business Analysis | 8/8 capabilities reported in prior plan | Product docs |
| G01 planning | Draft ready (F04 clean-break aligned) | Parent `GOAL.md` / `PLAN.md` |
| G01.1 Agent Identity | Fleet implementation complete; Core follow-up & remote CI pending | `goal-01-fleet-foundation/g01.1-agent-identity/` (`DESIGN.md` frozen for F01–F04) |
| G01.2 Enrollment & Credential Lifecycle | P4 complete (REST cutover, cleanup & test migration); P5 E2E & gates next | P1–P4 committed on `feat/fleet-implement`; cross-repo durability & native Agent E2E in P5 |
| G01.3 Session Management | Pending | — |
| G01.4 Observation Management | Pending | — |
| G01.5 Capability Resolution | Pending | — |
| G01.6 Inventory API | Pending | Core–Fleet gRPC reads |
| G01.7 Security & Regression | Pending | — |
| G01.8 Release Verification | Pending | — |
| Custom OTel Distribution | Planned, parallel | Parity verification |
| Core Backend Follow-up | Targeted invitation implemented on `feat/fleet-implement`; cross-repo AC07 E2E in P5 | Added optional canonical lowercase UUID `target_agent_id` in `api/v1/agent-enrollment.yaml`, `FleetInvitationController`, `RequestFleetInvitationUseCase` (+ `replayPendingCreate` & fingerprint), `MongoFleetEnrollmentOperationStore`, and `FleetInvitationGrpcAdapter` |

## G01.1 planning / acceptance

Design freeze gates F01–F04 are resolved in `goal-01-fleet-foundation/g01.1-agent-identity/DESIGN.md`. `fleet-manager` implementation, schema cutover, unit tests, real MongoDB 8 replica-set integration tests, and official OpAMP Supervisor `v0.160.0` E2E tests are complete locally; `core-backend` targeted-invitation support and remote CI/security workflows remain open before full G01.1 sign-off.

| AC | Status | Evidence |
|---|---|---|
| AC01 | PASS | Separate `identity_agents` collection + `domain.Agent` + `AgentReader` / `MongoAgentRepository`; verified by `TestEnrollmentCredentialPairing`, `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents` |
| AC02 | PASS | Atomic first exchange creates `identity_agents`, active `identity_enrollments` with independent `enrollment_id`, and `opamp.connect` + `otlp.write` credentials; verified by `TestEnrollmentCredentialPairing` |
| AC03 | Partial | Fleet + official Supervisor `v0.160.0` + MongoDB restart/reconnect preserve `agent_id` and UID (`TestApplicationRunStartsAuthenticatedOpAMPAndShutsDown`, `TestSupervisorFleetUIDBindingAndFreshStateConflict`, `TestSupervisorUIDContinuityWithRetainedAndFreshState`); live `telemetry-agent` cross-repo E2E pending |
| AC04 | PASS | Same-attempt exchange retry & recovery return original authorized credentials without duplicate resources or outbox events; verified by `TestConcurrentExchangeReplaysOneCredential`, `TestRecoveryCredentialLifecycle`, `TestEnrollmentOutboxAtomicityAndLease` |
| AC05 | PASS | Concurrent duplicate new-`agent_id` exchanges conflict (`ErrEnrollmentConflict`); active Node policy preserved; verified by `TestConcurrentOrdinaryExchangesRejectDuplicateAgentID`, `TestFencedGateCloseRacingExchangeReportsWinningBinding`, `TestSchemaValidatorsAndPartialIndexesEnforceInvariants` |
| AC06 | PASS | Exact-generation revocation revokes both credentials + enrollment while retaining `identity_agents` and trust history; verified by `TestFencedRevocationLifecycle`, `TestEnrollmentCancellationAndAgentCredentialRevocation`, `TestVerifierBindingAndRevocationFence` |
| AC07 | Partial | Fleet targeted re-enrollment (`target_agent_id` on previous `node_id`) verified in `TestTargetedReEnrollmentAndOrdinaryReuseRejection`, `TestEnrollmentCredentialPairing`, `TestRevokedAgentCanReEnrollWithoutLosingCredentialHistory`, `TestTechnicalUnlinkLifecycle`, HTTP tests; cross-repo E2E blocked on `core-backend` follow-up (`target_agent_id`) |
| AC08 | PASS | `domain.Agent` and `identity_agents` / `identity_enrollments` (`node_id` optional) represent and read Node-less Agents; verified by `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents`, `TestInstallationLookupIgnoresOTLPRecords` |
| AC09 | PASS | `GetInstallationByAgentID`, `ListInstallations`, and `MongoAgentRepository.GetByID` root in `identity_agents`, return `REVOKED`-only and Node-less states with ascending `agent_id` cursor; verified by `TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents` |
| AC10 | PASS | Ordinary invite reuse, missing target, active target, cross-Node reassignment, wrong exchange `agent_id`, and wrong recovery proof fail closed; verified by `TestTargetedReEnrollmentAndOrdinaryReuseRejection`, `TestEnrollmentStoreValidation` |
| AC11 | PASS | Cross-scope token use (`otlp.write` on OpAMP `Verify`/UID bind, `opamp.connect` on `VerifyOTLP`) fails closed; verified by `TestVerifierBindingAndRevocationFence`, `TestEnrollmentExchangeRecoveryAndGateSerialization` |
| AC12 | PASS | Expired/revoked tokens, revoked enrollments, and missing `identity_agents` records fail closed; verified by `TestVerifierBindingAndRevocationFence`, `TestRecoveryCredentialLifecycle`, `TestCredentialInputsAndUnavailableStoreFailClosed` |
| AC13 | PASS | Conflicting OTLP credential or outbox failure rolls back transaction with zero partial Agent/Enrollment/Credential/attempt/outbox/gate state; verified by `TestEnrollmentCredentialPairRollback`, `TestEnrollmentOutboxAtomicityAndLease`, `TestTechnicalUnlinkRollback` |
| AC14 | PASS | Delayed `RevokeEnrollment` and `UnlinkInstallation` retries use exact generation anchor and cannot disturb newer active generations; verified by `TestFencedRevocationLifecycle`, `TestTechnicalUnlinkLifecycle` |
| AC15 | PASS | Strict `$jsonSchema` validators + partial/unique indexes enforce canonical lowercase UUID `agent_id`, allowed scopes/statuses, single active enrollment per Agent/Node, and single active credential per `(enrollment_id, scope)`; verified by `TestSchemaValidatorsAndPartialIndexesEnforceInvariants` |
| AC16 | PASS | Removed `Migrate`, `EnsureIndexes`, `StoreActiveCredential`, `RevokeAgent`, `Revoke`, `ChangeGate`, `opampScopeFilter`, `identity_installations`, `identity_schema_migrations`, and legacy unpaired recovery fallbacks; verified by source scan, `go test -race -count=1 ./...`, `TestFencedRevocationRejectsInconsistentPairs` |
| AC17 | PASS | `InitializeSchema` creates validators and indexes idempotently on clean DB and fails closed without mutating legacy or conflicting DBs; verified by `TestInitializeSchemaCreatesValidatorsAndIndexesIdempotently`, `TestConcurrentInitializeSchemaConverges`, `TestInitializeSchemaFailsClosedOnLegacyCollectionsWithoutMutation`, `TestInitializeSchemaFailsClosedOnConflictingIndexOrValidator`, `TestApplicationRunFailsBeforeListenersOnIdentityIndexConflict` |
| AC18 | Partial | Fleet unit (`go test -race -count=1 ./...`), HTTP/OpAMP/Restate, MongoDB replica-set (`-tags=integration`), and Supervisor `v0.160.0` (`-tags=supervisor,integration`) suites pass; cross-repo Core + Agent E2E pending |
| AC19 | Partial | Local `gofmt`, LF check, max production file 314 LOC (<= 450), `go vet`, `go build -buildvcs=false`, `go mod tidy -diff`, `golangci/golangci-lint:v2.15.0` (0 issues), and Windows race unit/Mongo/Supervisor tests pass; remote GitHub Actions CI (`quality-gate`, Linux runner, security scans) pending |
| AC20 | PASS | Local architecture (`system-overview.md`, `agent-registration.md`, `identity-verification-and-supervisor-binding.md`), G01/G01.1 docs, and `fleet.openapi.yaml` match implementation; no secrets persisted in Mongo records (`TestEnrollmentExchangeRecoveryAndGateSerialization`) |

## Verification evidence (2026-12-07)

- Unit tests: `go test -race -count=1 ./...` -> PASS (all packages, exit 0)
- MongoDB 8 replica-set integration: `go test -race -tags=integration -timeout=5m -count=1 -v ./internal/contexts/identity/infrastructure/mongodb/... ./internal/platform/mongodb/...` -> PASS (`23.913s`, `2.926s`)
- Supervisor `v0.160.0` (SHA-256 `df2dfae96d6b711db31675d2deb8493d3dbada8561b25fe575fd90bd7cac8449`) + MongoDB E2E: `go test -race "-tags=supervisor,integration" -timeout=10m -count=1 -v ./tests/supervisor` -> PASS (5/5 tests, `38.624s`)
- Static/style checks: `gofmt -l`, LF line-ending check, `go vet ./...`, `go build -buildvcs=false ./...`, `go mod tidy -diff`, `golangci/golangci-lint:v2.15.0 run ./...` (0 issues), max production `.go` file = 314 LOC

## Release gates

| Gate | Status | Notes |
|---|---|---|
| Contract / ownership | PASS (Fleet local) | Core targeted-invitation contract follow-up recorded |
| Functional | PASS (Fleet) | Cross-repo AC07 E2E pending `core-backend` update |
| Native E2E | Partial | Fleet + Supervisor `v0.160.0` + MongoDB PASS; live Agent E2E pending |
| Regression | PASS (Fleet) | Unit, MongoDB, and Supervisor regressions pass |
| Architecture | PASS | Domain/application free of driver/UUID/HTTP imports (`golangci-lint` depguard 0 issues) |
| Security | Partial | Auth/scope/secret tests pass; CI `gosec`/`govulncheck`/`gitleaks` pending |
| CI/CD | Pending | Local Windows gates pass; remote workflow run pending push |
| Operational deployment/rollback | Pending | Release-level verification after G01.1–G01.8 |

## G01.2 planning / acceptance

Baseline shared contract revision across `fleet-manager`, `core-backend`, and `telemetry-agent`: `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4` (`telemetry-agent/docs/shared` aligned on branch `feat/fleet-implement`).

- **P1 — Foundation (PASS, local + cross-process smoke):**
  - Reproducible buf proto lint/build/drift verification scripts in `fleet-manager` (`scripts/ci/check-proto-gen.ps1`, `scripts/ci/check-proto-gen.sh`) and `core-backend` (`scripts/check-proto-gen.mjs`, `pnpm run proto:check`).
  - `fleet-manager` private mTLS gRPC server (`internal/platform/grpcapi.Server`), `GRPCConfig` (`FLEET_GRPC_LISTEN_ADDRESS`, default `127.0.0.1:18083`), all 8 unary `FleetService` RPCs (`internal/contexts/identity/delivery/grpc`), and `internal/app` wiring (`go vet`, `go build -buildvcs=false`, `go test -race -count=1 ./...`, `golangci-lint v2.15.0` 0 issues).
  - `core-backend` `env.schema.ts` (`FLEET_MANAGER_GRPC_TARGET`), `FleetGrpcClient` (`'grpc.enable_http_proxy': 0`, `OnModuleDestroy`), 3 gRPC adapters, `FleetManagerAdapterModule` wiring, `fleet-grpc-client.tls.spec.ts`, and `fleet-grpc-adapters.spec.ts` (`proto:check`, `typecheck`, `lint`, `format:check`, 8 suites / 67 tests PASS).
  - `ar-imms-infra`: 26/26 `tests/bootstrap` unit tests PASS; `docker compose --env-file deploy/.env -f deploy/compose.yaml -f deploy/compose.local.yaml config --quiet` PASS.
  - Cross-process live mTLS smoke test (Go `grpcapi.Server` + `identity/delivery/grpc.Handler` <-> Node `FleetGrpcClient` + `FleetInstallationGrpcAdapter`): Core CN returns `null` on `NOT_FOUND`, Ingress CN rejected (`PERMISSION_DENIED`), untrusted client CA & wrong server CA rejected at TLS handshake.
- **P2 — Lifecycle Alignment (PASS, local unit + MongoDB replica-set + cross-transport integration):**
  - `fleet-manager`: propagated immutable UUIDv4 `EnrollmentID` across `EnrollmentResult`, `EnrollmentStatusSummary`, `EnrollmentInstallation`, gRPC responses, gate snapshots (`snapshotGate`), and outbox `schema_version: 2` events (`data.fleet_binding_id = enrollment_id`, keeping HMAC prefix `fleet-enrollment-v1:`); removed credential joins on reads; updated `RevokeEnrollment` & `UnlinkInstallation` to resolve and fence directly by UUIDv4 `enrollment_id`; upgraded Restate `FleetIdentityLifecycle` handlers to `schema_version: 2` (rejecting v1, validating UUID/UUIDv4 and JS-safe fence versions); added `tests/integration/cross_transport_lifecycle_test.go`. Verified with `go test -race -count=1 ./...`, MongoDB replica-set `-race -tags=integration` (including `./tests/integration/...`), and `golangci-lint v2.15.0` (0 issues).
  - `core-backend`: upgraded `FleetIdentityLifecycle` workflow requests, `assertCloseResponse` UUID/UUIDv4 checks, `EnrollmentCompletedEvent`, and `decodeEnrollmentEvent` to `schema_version: 2` (rejecting v1 while preserving `fleet-enrollment-v1:` MAC); enforced canonical UUID/UUIDv4 validation in Fleet gRPC adapters (`typecheck`, `lint`, `format:check`, `jest src/modules/agent-management` 22 suites / 158 tests PASS).
- **P3 — Targeted Enrollment Integration (PASS, local unit + MongoDB/gRPC integration):**
  - `core-backend`: added optional canonical lowercase UUID `target_agent_id` across `api/v1/agent-enrollment.yaml`, `FleetInvitationController` (`nodeParamsSchema` rejects empty/whitespace/uppercase/malformed UUID with 400), `RequestFleetInvitationUseCase` (persists `targetAgentId` in `operations.begin` before Fleet create, differentiates ordinary vs targeted idempotency fingerprints, and reuses `targetAgentId` in `replayPendingCreate`), `MongoFleetEnrollmentOperationStore`, and `FleetInvitationGrpcAdapter` (`typecheck`, `lint`, `format:check`, `jest src/modules/agent-management` 22 suites / 161 tests PASS).
  - `fleet-manager`: verified ordinary invite reuse rejection, cross-Node targeted `CreateInvitation` `FailedPrecondition` rejection, wrong-agent rejection, lost-response targeted gRPC replay, targeted re-enrollment, and invalid recovery proof rejection in `tests/integration/cross_transport_lifecycle_test.go` (`go test -race -count=1 ./...`, `-race -tags=integration`, `golangci-lint v2.15.0` 0 issues).
- **P4 — Cutover & Cleanup (PASS, local build, lint, unit, MongoDB integration, and compose validation):**
  - `fleet-manager`: removed Core internal REST handlers (`core_enrollment.go`, `installation_list.go`, `unlink.go`, `unlink_test.go`) and wiring (`CoreClientCN` remains for gRPC/OTLP boundary config; `/internal/v1/otlp/credentials/introspect` preserved for OTLP ingress); updated `fleet.openapi.yaml`, `docs/local/architecture/agent-registration.md`, TLS/HTTP tests (`TestRemovedCoreInternalRestRoutesReturnNotFound`), and MongoDB gate/recovery integration assertions (`EnrollmentID`); verified `check-proto-gen.ps1`, `go vet`, `go build -buildvcs=false`, `go test -race -count=1 ./...`, `golangci-lint v2.15.0` (0 issues), and MongoDB replica-set `-race -tags=integration` (all 3 packages PASS).
  - `core-backend`: removed `FleetHttpClient`, HTTP port adapters (`*http-adapter.ts`), HTTP/TLS client specs, and `FLEET_MANAGER_BASE_URL` env config; migrated `test/integration/fleet-durability/*` to `FleetGrpcClient` (`127.0.0.1:38083`), `identity_enrollments`/`identity_credentials`, UUIDv4 `enrollmentId`, Restate `schema_version: 2`, removed-route `404` checks, and targeted `target_agent_id` re-enrollment (`proto:check`, `typecheck`, `lint`, `format:check`, `test:architecture`, `test:cov --runInBand` 145/145 suites & 759/759 tests PASS, `nest build` PASS).
  - `ar-imms-infra`: verified 26/26 `tests/bootstrap` unit tests PASS and `docker compose --env-file deploy/.env -f deploy/compose.yaml -f deploy/compose.local.yaml config --quiet` PASS with zero remaining active `FLEET_MANAGER_BASE_URL` transport wiring.

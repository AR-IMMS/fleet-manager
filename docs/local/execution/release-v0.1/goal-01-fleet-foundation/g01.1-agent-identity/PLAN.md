# G01.1 — Implementation Plan

Status: design frozen (F01–F04 approved 2026-12-07), implementation starting from WP0/WP1. [GOAL](GOAL.md) · [DESIGN](DESIGN.md). Baseline commits: Fleet `ef2b4c4`, Core `824d8caf`, Telemetry Agent `07fc7337`.

## 1. Required reading (repository root)

| Read | Purpose |
|---|---|
| `AGENTS.md` | Ownership, source-of-truth precedence, workflow |
| `docs/local/development/CODING_POLICY.md`, `QUALITY_GATES.md` | Mandatory standards and acceptance gates |
| `docs/local/product/00-fleet-manager-overview.md`, `00-fleet-glossary.md`, `01-fleet-inventory.md`, `02-agent-lifecycle-management.md` | Product semantics (all under product/) |
| `docs/local/architecture/solution-design/01-high-level-design.md`, `04-repository-structure-proposal.md`, `05-release-readiness.md` | Architecture and release constraints (all under solution-design/) |
| `docs/local/architecture/clean-architecture.md`, `agent-registration.md`, `identity-verification-and-supervisor-binding.md`, `http-response-baseline.md` | Existing architecture, identity and transport (all under architecture/) |
| `docs/shared/contracts/fleet-management/README.md` and C01–C04; `docs/shared/architecture/fleet-management/overview.md` | Accepted shared ownership and reviewed wire contracts; missing from supplied archive |
| Parent G01 `GOAL.md`, `PLAN.md`, release `README.md`, `PROGRESS.md`; this slice's GOAL/DESIGN/PLAN | Scope, evidence, release coordination |
| Core and Telemetry Agent source at reviewed revisions, upstream OpAMP spec when touching protocol | Cross-system verification, not permission to edit other repos |

Read accepted contracts before making external changes; draft contracts are not approved by default. If source/doc conflict, report it and follow the reviewed decision register, not obsolete data migration requirements. No modifications to shared submodule pointer or other repos in Fleet-only work.

## 2. Source impact checklist

Paths below relative to `internal/contexts/identity/` unless stated otherwise. Existing paths checked in archive; ADD names are illustrative. Re-scan callers and tests with `rg` before deleting symbols; list is an impact map, not an exhaustive prescribed diff.

| File / component | Action | Expected change |
|---|---|---|
| `domain/agent.go`, `agent_id.go` | ADD | Minimal Agent and centralized canonical lowercase UUID validation |
| `domain/enrollment.go` | MODIFY | Separate trust generation from invitation and read DTOs; add optional `TargetAgentID`; remove `EnrollmentGate` struct |
| `domain/credential.go` | ADD | Explicit scoped Credential model |
| `domain/principal.go` | MODIFY | `AgentID` and exact `EnrollmentID`/`CredentialID`; replace internal `InstallationID` naming |
| `domain/enrollment_event.go`, `otlp.go` | KEEP | Preserve external mapping (`EventID = "enrollment:" + invitation_id`, `FleetBindingID` = OpAMP `credential_id`) |
| `application/port/agent.go` | ADD | Narrow `AgentReader` registry read interface |
| `application/port/{credential,enrollment,installation_list,lifecycle,unlink}.go` | MODIFY | Registry reads, exact generation and trust semantics; remove `CredentialRevoker` (`RevokeAgent`) and `ChangeGate` |
| `application/usecase/{enrollment,enrollment_support,invitation}.go` | MODIFY | Canonical UUID validation, independent `enrollment_id` UUID, optional `TargetAgentID` in invitation fingerprint |
| `application/usecase/{enrollment_queries,installation_list}.go` | MODIFY | Agent-rooted reads, preserve current API mapping |
| `application/usecase/{authentication,authorization,revocation,unlink,enrollment_gate}.go` | ALIGN | Remove `RevokeAgentCredentialsUseCase` and `Change`; enforce strict scope/expiry/generation |
| `application/usecase/enrollment_dispatcher.go`, `application/port/enrollment_events.go` | KEEP | Existing outbox contract |
| `infrastructure/mongodb/agent_repository.go` | ADD | Agent read/write helpers using transaction context |
| `infrastructure/mongodb/{records,enrollment_store,exchange}.go` | MODIFY | New collections, atomic registration/trust/credential creation, targeted previous-Node re-enrollment |
| `infrastructure/mongodb/{credential_store,recovery}.go` | MODIFY | Strict scope/expiry/generation; remove `identity_installations`, `opampScopeFilter`, `StoreActiveCredential`, `Revoke`/`RevokeAgent`, unpaired recovery |
| `infrastructure/mongodb/{queries,installation_list}.go` | REFACTOR | Registry authority rooted on `identity_agents` instead of grouping credentials |
| `infrastructure/mongodb/{revocation,unlink,gate,gate_operations}.go` | MODIFY | Exact enrollment target, retain Agent, remove `ChangeGate` and pre-FM04 legacy gate compatibility |
| `infrastructure/mongodb/{invitation,escrow,enrollment_outbox}.go` | ALIGN | Target authorization & fingerprint, protected secrets, reliable dispatch |
| `infrastructure/mongodb/{schema,schema_validators}.go` | REPLACE | Replace `migrations.go` + `indexes.go` with fresh schema/validator/index initializer failing closed on legacy DBs |
| `delivery/http/{agent_enrollment,core_enrollment,enrollment,installation_list,otlp_introspection,unlink}.go` | ALIGN | Remove legacy `ChangeGate` route; add optional `target_agent_id`; keep unlink and existing wire shapes |
| `delivery/opamp/{callbacks,connections,server}.go` | ALIGN / KEEP | Canonical `Principal.AgentID()` and existing authentication/UID behavior |
| `delivery/restate/{contracts,lifecycle,enrollment_publisher}.go` | KEEP | Preserve reviewed event/operation behavior; no new workflow |
| `internal/app/{wiring,readiness,router}.go` | MODIFY | Wire `InitializeSchema` and startup readiness, preserve endpoints |
| `internal/platform/httpapi/fleet.openapi.yaml` | MODIFY | Remove `ChangeGate` route; add `target_agent_id`, `otlp_credential`, and OTLP introspection endpoint |
| `docs/local/architecture/`, G01/G01.1 docs | MODIFY | Freeze design, reconcile clean-break scope and stale implementation statements |
| `.golangci.yml`, `go.mod`, CI workflows | KEEP / REVIEW | No new runtime dependency in this slice; preserve gates |

Remove obsolete `identity_installations`, `identity_schema_migrations`, `opampScopeFilter`, `StoreActiveCredential` and unpaired credential helpers, `RevokeAgent`, `ChangeGate` and pre-FM04 legacy gate replay, and legacy recovery/query paths. Replace test fixtures with valid UUIDs and enrolled records. Retain exact-generation `RevokeEnrollment`, `UnlinkInstallation`, and version-fenced gate transitions.

## 3. Execution sequence

```mermaid
flowchart TD
  A[WP0 — Verify baseline and freeze gates] --> B[WP1 — Domain and schema]
  B --> C[WP2 — Atomic enrollment and recovery]
  C --> D[WP3 — Auth, revoke and unlink]
  D --> E[WP4 — Registry reads and cleanup]
  E --> F[WP5 — Regression and native E2E]
  F --> G[WP6 — Review and acceptance evidence]
```

| Work package | Tasks / exit evidence |
|---|---|
| WP0 | Read required docs, record commit/revisions, run baseline tests, resolve F01–F04 before affected work; approve isolated fresh DB. No guessing of wire or ownership. |
| WP1 | Implement minimal domain and fresh schema/indexes, wire readiness; test empty/repeated startup and incompatible DB failure. |
| WP2 | Align exchange transaction, attempts, escrow, outbox; implement reviewed identity authorization; test duplicate/concurrent exchange, rollback, recovery and target reuse. |
| WP3 | Strict OpAMP/OTLP auth, UID bind and expiry, exact-generation revoke/unlink; verify old operation replay cannot affect new enrollment; test unavailable persistence. |
| WP4 | Refactor query paths and internal naming; preserve required wire mapping; remove obsolete code and fixtures; update local docs/OpenAPI. |
| WP5 | Execute complete regression, real Mongo replica set, official Supervisor Windows/Linux, real Agent enrollment/restart/reconnect and OTLP delivery/denial; coordinate Core integration tests. |
| WP6 | Review diff and security, run required gates, record AC01–AC20 evidence and commit references in tracker. Do not mark PASS for skipped checks. |

Keep each work package coherent and buildable. Domain/schema changes may require one coordinated commit with transaction callers; do not publish broken intermediate schemas. Suggested commit subjects: `refactor(identity): establish canonical agent and trust model`, `fix(identity): enforce scoped enrollment and revocation`, `refactor(identity): query agent registry and remove legacy paths`, `test(identity): verify fleet foundation lifecycle`, `docs(identity): record G01.1 acceptance evidence`. Follow actual repo commit policy if more specific. Commit reviewed changes only; no unrequested push or deployment.

## 4. Test design and gates

| Suite / area | Evidence |
|---|---|
| `domain/*_test.go`, `application/usecase/*_test.go` | Invalid ID/principal, ownership policy, scope/errors, gate/revoke logic |
| `mongodb/enrollment_store_integration_test.go`, `enrollment_concurrency_integration_test.go`, `credential_pairing_integration_test.go` | Atomic writes, duplicate attempts/IDs, concurrent enrollment, Node guard, failure injection |
| `mongodb/enrollment_lifecycle_integration_test.go`, `recovery_integration_test.go` | Explicit targeted re-enroll, ordinary invitation rejection, expiry and recovery replay |
| `mongodb/credential_store_integration_test.go`, `credential_store_test.go` | Strict token scope, expiry, UID collision, invalid refs, unavailable store |
| `mongodb/revocation_integration_test.go`, `unlink_integration_test.go`, `gate_operations_integration_test.go` | Exact-generation revoke and gate replay, retain Agent, no stale mutation |
| `mongodb/enrollment_outbox_integration_test.go` | Outbox atomicity, immutable events and retry behavior |
| `mongodb/migrations_integration_test.go` | Replace legacy migration tests with fresh-schema/idempotency/index tests; retain safety assertions |
| Registry query integration (new if needed) | Agent detail/list, revoked-only history, optional Node, secret-free output |
| `delivery/http/`, `delivery/opamp/`, `delivery/restate/` tests | Existing reviewed wire/error/mTLS and UID behavior |
| `tests/supervisor/`, `tests/durability/`, `.github/workflows/supervisor-identity.yml` | Native Supervisor, real replica-set durability; coordinate native Agent + Core + OTLP E2E separately |

Use repo Makefile and CI workflows as authoritative commands. Baseline and final: `make ci`, `make test-integration` (PowerShell/Docker harness) or actual documented equivalent; `make test-int` where environment configured; `make scan-image` and mandatory CI `quality-gate`. `make ci` includes formatting, lint/depguard, tidy, unit/race, build, govulncheck and actionlint; CI also checks Gitleaks, container and native Supervisor. Record actual commands, platform, toolchain, outputs/CI links and commit SHA. Archive requires Go 1.26.11; no execution attempted during this documentation pass. Respect per-file target ≤450 production LOC, redaction, cancellation and bounded work. Do not bypass gates.

## 5. Handoff and release

Coding Agent reads GOAL, DESIGN, PLAN and their references. It chooses exact Go signatures/index names, not domain semantics or external contracts. Stop affected work on a contract blocker, report what is missing, continue only independent safe tasks. No new speculative RPCs, no migration/backfill, no destructive DB reset. New gRPC direction is planned for G01.2/G01.6; no broad transport change in this slice.

Record PASS/FAIL/BLOCKED per acceptance criterion, test and commit evidence; update parent tracker only after verification. G01.8 owns release verification and Infra owns deployment; do not claim G01 or v0.1 shipped after G01.1.

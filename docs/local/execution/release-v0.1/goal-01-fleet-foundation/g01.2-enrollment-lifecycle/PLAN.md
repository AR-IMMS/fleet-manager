# G01.2 — Cross-module implementation plan

**Read first:** [GOAL.md](GOAL.md), [DESIGN.md](DESIGN.md), each repository's `AGENTS.md`, coding policy and quality gates; shared contract index at `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`. The source audit `g01.2-source-audit.md` is a supporting handoff if available, not contract authority. Revalidate paths against actual branches.

## 1. Execution model

| Repository | Branch | Owner / work |
|---|---|---|
| `fleet-manager` | `feat/agent-identity` | Coding Agent A: server, technical binding, native handlers and outbox |
| `core-backend` | `feat/fleet-integration` | Coding Agent B: client, adapters, persisted target, business lifecycle |
| `ar-imms-infra` | `feat/fleet-integration` | Human/integration owner: existing patches, local runtime and coordinated deployment |
| `telemetry-agent` | Existing compatible branch | Verification-first; separate narrow fix only if actual defect found |
| shared-docs | `main`, pinned revision | Contract owner only; no independent edits by A/B |

A and B may read sibling repos but modify only their assigned repository. Do not independently change shared contract/submodule revision, other repos, unrelated working tree files or production deployment. Existing code and tests should be reused. Commit coherent changes at each verified milestone; continue without waiting for approval unless blocked by contract/security/architecture decisions. Human can test committed milestones via separate worktrees. No force push, hook bypass, unapproved remote actions or test weakening.

```mermaid
flowchart TD
    M0[Preflight: contract and infra baseline] --> F1[Fleet: gRPC listener and handlers]
    M0 --> C1[Core: generated client and adapters]
    F1 --> M1[M1: real gRPC mTLS smoke]
    C1 --> M1
    F1 --> F2[Fleet: enrollment generation and v2 lifecycle]
    C1 --> C2[Core: binding and v2 lifecycle]
    M1 --> M2[M2: ordinary lifecycle and durability]
    F2 --> M2
    C2 --> M2
    C2 --> C3[Core: persisted target and replay]
    C3 --> M3[M3: targeted re-enrollment]
    M2 --> M3
    M3 --> M4[M4: native E2E, cleanup and CI]
```

Both tracks may implement independently against the same contract; integrated acceptance requires compatible commits from both. A scaffold or local fixture is not an accepted transport implementation. No temporary production fake RPCs; actual smoke can use a real read (including expected NOT_FOUND) on a fresh DB.

## 2. M0 — Preflight and engineering toolchain

**Reported done:** shared reconciliation/commit, equal Core/Fleet revision, Buf lint/build/generate, Go build and generated package compile, Core typecheck/build, foundation commits, Infra bootstrap tests. Do not redo architecture planning.

**Remaining checks:**

- Record branch HEADs, dirty/staged files and `git -C docs/shared rev-parse HEAD` for consumers. Verify Infra patch commits and actual Agent shared revision if it has the submodule; pin compatible revision only through owner-approved change. Confirm shared proposal markers/contract freeze with owner; stop affected work if actual contract conflicts. Do not stage unrelated files.
- A/B add repeatable generation scripts to their own repos (Windows and Linux CI compatible, e.g. PowerShell 7 or existing cross-platform build tooling), pin Buf/plugins, compare generated outputs to committed files. Run `buf lint`, `buf build`, `buf generate` from canonical proto root; regenerate to temp and check diff. Record actual plugin/runtime versions. Core TS lockfile and Fleet go.mod/go.sum must reproduce builds.
- Document narrowly scoped generated-code LOC/style exceptions; preserve handwritten code policy, compile/typecheck and security gates. Check depguard and generated import boundaries.
- Infra owner verifies existing PKI SAN, EKU, dates, Core CN and mounts; confirm local/durability settings without exposing secrets. Use isolated DBs and Restate state, keep production patch unmerged. Runtime starts only after compatible local builds exist.

Exit: same authoritative schema, reproducible bindings, agreed environment, no blocking contract conflict. M0 prior compile results remain evidence, not runtime PASS.

## 3. Fleet Manager track — Agent A

Paths below relative to `internal/contexts/identity/` unless noted. Modify only necessary consumers; preserve G01.1 identity and recovery implementations.

| WP | Work and file impact | Local acceptance |
|---|---|---|
| F1 — gRPC runtime (M1) | New `delivery/grpc/` and platform listener/TLS; `internal/app/{config,application,wiring,lifecycle,readiness,router}.go`, `internal/platform/config/`, `.env.example`, relevant Compose/build files. Generated Go server; eight handlers translate to existing use cases. | Real mTLS read, wrong/missing/Ingress cert rejected, startup failure cleanup, deadlines, bounded requests and shutdown. |
| F2 — Generation queries (M2) | `domain/enrollment.go`, `application/port/`, `application/usecase/`; `infrastructure/mongodb/{queries,installation_list,records}.go`. Historical operation and registry reads return Enrollment ID directly. | Stable history, representative list/detail, cursor/filters, exact active-by-Node conflict, Node-less and revoked reads. |
| F3 — Durable effects (M2) | `infrastructure/mongodb/{exchange,enrollment_outbox,gate,gate_operations,unlink,revocation}.go`; `domain/enrollment_event.go`; `application/port/{lifecycle,unlink,credential}.go`; `delivery/restate/{contracts,lifecycle,errors,enrollment_publisher}.go` as needed. | Event v2 uses committed generation; exact revoke/unlink, both credential scopes, original gate replay shared across transports, concurrency and rollback faults. |
| F4 — Cleanup/regression (M3–M4) | Keep targeted invite G01.1 logic; verify existing recovery and Agent response. Remove Core-only handlers/routes in `delivery/http/` including obsolete HTTP unlink; retain health, Agent exchange/recovery, Ingress introspection. Update `internal/platform/httpapi/fleet.openapi.yaml`, tests, local architecture docs. | No legacy transport/credential binding, unchanged Agent/Ingress HTTP, no regressions; existing official Supervisor and Mongo tests pass. |

Do not implement session management, rotate credentials or modify Collector/Supervisor ownership. Do not change auth `credential_id` fields. Preserve atomicity and pair checks in exact-generation revocation. Retarget existing test fixtures rather than removing coverage. Update Mongo integration, use case, gRPC/Restate, app lifecycle, HTTP and `tests/supervisor/` suites. Keep failure paths and race tests.

## 4. Core Backend track — Agent B

Paths relative to `src/modules/agent-management/` unless noted. Reuse application ports and existing IAM, asset eligibility, durable workflow and business binding logic.

| WP | Work and file impact | Local acceptance |
|---|---|---|
| C1 — Client/adapters (M1) | `infrastructure/fleet/fleet-manager-adapter.module.ts`; replace `fleet-http-client.ts`, `fleet-invitation.http-adapter.ts`, `fleet-installation.http-adapter.ts`, `fleet-node-enrollment-gate.http-adapter.ts` with generated-client gRPC equivalents; `src/platform/config/env.schema.ts`, config tests, `.env.example`. | Validated config and channel close; real authenticated call; all eight RPCs mapped with explicit presence/status/correlation, deadlines and typed errors. |
| C2 — Binding and native lifecycle (M2) | Review `application/ports/fleet/fleet.types.ts`, `application/enrollment/{enrollment-completed.event,synchronize-fleet-enrollment.use-case}.ts`, `application/binding/`, `application/queries/`, `application/unlink/`, `application/lifecycle/`, Mongo binding projection/read stores; `presentation/restate/{fleet-lifecycle.contract,agent-unlink.workflow,unlink-workflow-policy,enrollment-event-envelope,enrollment-event.handler}.ts`. | Technical `fleetBindingId` = Enrollment ID, business binding ID unchanged; signed v2, v1 rejected, old events harmless, correct native unlink and gate completion. |
| C3 — Targeted intent (M3) | `presentation/fleet-enrollment/fleet-invitation.controller.ts`, `api/v1/agent-enrollment.yaml` (root), `application/enrollment/{request-fleet-invitation.use-case,enrollment-operation.port}.ts`, `application/ports/fleet/fleet-invitation.port.ts`, `infrastructure/mongodb/mongo-fleet-enrollment-operation.store.ts`. | Optional canonical target, immutable persisted operation/fingerprint, replayPendingCreate retains target after timeout/restart; conflicting replay rejected; existing public response stays compatible. |
| C4 — Durability and cleanup (M2–M4) | Replace HTTP test clients in `test/integration/fleet-durability/` (including `fleet-api.ts`, `correctness.ts` and support); `test/agent-unlink.integration*.ts`, related controller/use case/store/adapter/Restate tests, environment/docs/build configs. | Native workflow used for unlink, all prior durability tests retained, no `FLEET_MANAGER_BASE_URL` or obsolete adapters in runtime; Core gates pass. |

Use existing error ports, map EXCHANGED to Core REDEEMED where appropriate; only documented NOT_FOUND becomes null. Validate required messages, timestamps, optional presence and safe integer fence. Unknown mutation result is not rollback. Store `target_agent_id` before invoking Fleet, even on a replay path. No broad domain rewrite, public API redesign, database backfill or changes to unrelated IAM/Asset/Ticket modules. Avoid unnecessarily editing all inspected files if mapping changes suffice.

## 5. Infra and Telemetry Agent integration

**Infra:** existing patches cover `deploy/compose.yaml`, `deploy/compose.durability.yaml`, `deploy/compose.production.yaml`, env templates/bootstrap helper, bootstrap tests and deployment docs. Verify actual configuration with `docker compose ... config --quiet` using repository's documented Compose profiles and env files. Build matching feature branch images locally; verify private 18083 and loopback-only durability 38083. Use existing TLS mounts and valid DNS/SNI identity; never disable hostname verification. Ensure existing Restate registrations point to compatible handler builds. Use new isolated test environment; no volume deletion or production deploy. Keep production image digests unchanged until separately approved coordinated release.

**Telemetry Agent:** no planned source refactor. Verify `cmd/agentctl/fleet_enrollment_command.go`, `internal/identity/fleetenrollment/{application,domain,delivery/http,sqlite}/` against unchanged HTTP contract. Existing CLI `--re-enroll` uses same persisted ID and exchange/recovery flow. Test actual native Windows/Linux install/enroll/restart/re-enroll with official Supervisor v0.160.0 and existing Collector. If compatibility fails, isolate a reproducible defect and request narrow fix; no gRPC dependency or new wire fields. Do not count mock-only Supervisor fixture as full native E2E.

## 6. Milestone handoff and manual verification

| Milestone | Required evidence / testable result | Acceptance coverage |
|---|---|---|
| M0 — Contract & Infra preparation | Equal pinned revision, generated build, reproducibility checks, documented settings and isolated environment. | AC01 |
| M1 — Communication | Start matching Core/Fleet with existing PKI. Core makes actual generated RPC call (e.g. GetAgent on unknown ID -> NOT_FOUND, mapped correctly); health/readiness and negative cert/hostname checks. Validate eight method mappings with automated contract tests; full lifecycle follows. | AC02–04 |
| M2 — Ordinary lifecycle | Create ordinary invite in Core, enroll real Agent, compare historical operation, event and gate snapshot IDs; recovery and native unlink, both credentials denied. Run cross-transport gate replay and v2 event/durability fault tests. | AC04–10, AC14 |
| M3 — Targeted re-enrollment | Create targeted invite from Core for revoked Agent; simulate lost create response and replay; run existing Agent re-enroll; same Agent ID, new Enrollment ID/two credentials, previous history retained. Old event/unlink cannot affect new generation; wrong target and ordinary reuse rejected. | AC10–13 |
| M4 — Native E2E and regression | Real Supervisor/Collector, restart/reconnect, telemetry sink and scoped auth; remove all replaced HTTP paths; rerun relevant regressions, CI/security and docs. | AC15–17 + outstanding ACs |

For each handoff: provide commit SHA(s), commands actually run, expected vs observed results, evidence (redacted logs/database counts/metric queries), remaining blockers and concise manual runbook. Update `docs/local/execution/release-v0.1/PROGRESS.md` in Fleet only (owner consolidates Core evidence); align parent G01 GOAL/PLAN references and explicitly defer rotation. Record G01.1 outstanding ACs when verified. Do not claim full E2E based on mocks, successful readiness, a compile or an old REST run.

### Verification commands (use existing repo wrappers and CI definitions)

| Repo | Minimum checks; consult actual scripts for integration prerequisites |
|---|---|
| Fleet | `go build ./...`, `go vet ./...`, `go mod tidy -diff`, `go test -race -count=1 ./...`, `golangci-lint fmt --diff`, `golangci-lint run` (v2.15.0); real replica-set integration, cross-tag compile and official Supervisor suites. Preserve required Windows/Linux CI and security scans. |
| Core | `pnpm typecheck`, `pnpm build`, existing lint/format/unit/integration/quality gates, updated fleet-durability suite against real compatible stack. |
| Infra | `git diff --check`, `python -m unittest discover -s tests/bootstrap -v`, Compose config/runtime smoke with approved local settings. |
| Agent | Existing native Windows/Linux build/test workflows, actual CLI/Supervisor/Collector verification and OTLP sink evidence. |

Suggested Fleet regression commands (same prior suite shape):

```sh
go test -race -tags=integration -timeout=5m -count=1 ./internal/contexts/identity/infrastructure/mongodb/... ./internal/platform/mongodb/...
go test -race -tags=supervisor,integration -timeout=10m -count=1 ./tests/supervisor
```

Use existing environment/bootstrap scripts to provide replica-set and Supervisor prerequisites. Preserve mandatory CI coverage; use no test bypass. For OTLP verify an identifiable controlled metric is received from the authorized Agent; after revoke verify denial under existing introspection behavior (account for existing cache/session semantics; do not promise new immediate session fencing).

## 7. Exit / release gate

- Complete all acceptance criteria in GOAL. Record exact shared revision and compatible commits; no unresolved critical defects or contract divergence. Ensure gRPC and Restate/event tests agree on Enrollment ID.
- Update existing local docs/AGENTS guidance and parent tracker only where affected, no duplicate wire authority. Shared contract changes require owner approval, new pin and regeneration.
- Commit reviewable feature changes. Push/PR/remote quality-gate according to owner instruction; no automatic production promotion. Both Core and Fleet must pass remote gates before merge/release. Production data/journal cutover and rollback need separate approved plan.
- Next slice: G01.3 Session Management. Credential rotation and future capabilities remain pending.

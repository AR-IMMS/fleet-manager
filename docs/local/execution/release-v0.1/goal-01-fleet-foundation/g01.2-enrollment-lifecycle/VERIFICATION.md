# G01.2 — Verification Report & Reusable Runbook

**Updated:** 2026-12-07  
**Scope:** G01.1 (`AC03`, `AC07`, `AC18`, `AC19` follow-up) and G01.2 (`AC01`–`AC17`) across `fleet-manager`, `core-backend`, `ar-imms-infra`, and `telemetry-agent`.  
**Pinned shared contract revision:** `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4` (`docs/shared` synchronized on `feat/fleet-implement`). The G01.2 target remains proposed for joint freeze.

### Inventory extension status — 2026-12-08

The pinned proto at `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4` defines identity-only `AgentView` and `ListAgents`; it does not include `AgentView.inventory` or inventory-list filters. Those fields exist only in the dirty `docs/shared` working copy, which is not the pinned contract. Fleet and Core's `feat/fleet-implement` branches pin the same revision, and Core's generated TypeScript binding at `a6a70dad2a0330ed8a1fe4df01d3b069952c8ad8` matches the identity-only shape. Fleet's generated Go binding has been restored to the pinned schema. Canonical `shared-docs` `main` at `cfdd2d708a4cbc85853d14bb7f3c5a1b1a78f1c8` keeps the C03 projection and G01.2 contracts proposed; joint approval is not established. Keep the draft out of Fleet handlers and generated output until Core/Fleet owners freeze it and both bindings and adapter tests cover it.

---

## 1. Tested Repository Revisions

All four repositories were verified on branch `feat/fleet-implement` without modifying `docs/shared/`:

| Repository | Verified Commit SHA(s) | Scope / Role in Verification |
|---|---|---|
| `fleet-manager` | `43226c046e53b48d93b63a4e7893c261004f7e8a`, `ef0de5555ac2d736cf3fb09972107f063c890773` | P1–P4 implementation + native E2E + durability fault `Dockerfile` Go `1.26.11-alpine3.23` fix (`fm11b-recovery.ts` & final gates) |
| `core-backend` | `a6a70dad2a0330ed8a1fe4df01d3b069952c8ad8` | P1–P5 gRPC/v2/targeted-invite/UUID-validation & durability fixes (final 146/146 Jest suites, 764/764 tests, `fleet-api.ts`, `fm11b-boundaries.ts`, `fm11b-recovery.ts`) |
| `ar-imms-infra` | `4995df940c31c202a248646bfd0e7d4846891b02` | Compose/PKI/durability topology (26/26 `tests/bootstrap` PASS, `docker compose config --quiet` PASS) |
| `telemetry-agent` | `b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b` | `docs/shared` @ `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`; 53/53 Go packages `go vet` + `go test -race -count=1 ./...` PASS; live native `agentctl.exe` E2E |

---

## 2. `telemetry-agent` `+dirty` Build Suffix Investigation & Reproducibility

During native Windows E2E Stages `c`, `d`, and `i`, `GET http://127.0.0.1:13134/v1/status` reported:

```text
"agent_version": "v0.1.3-0.20261207111904-b165271b96c5+dirty"
```

**Root cause:**
1. Zero tracked files were modified in `telemetry-agent` (`git diff --stat` empty; `git submodule status docs/shared` clean at `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`).
2. Go's default `-buildvcs=true` sets `vcs.modified=true` (producing `+dirty`) whenever `git status` reports untracked files.
3. The local `telemetry-agent` working tree contains three pre-existing untracked local paths: `.local-verification/`, `docs/local/architecture/c4/`, and `docs/local/requirements/v0.1.4a-next/ar-imms-telemetry-agent-post-consolidation-review.md`.

**Reproducibility proof:**  
A local clean clone of `b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b` built with `go build -buildvcs=true ./cmd/agentctl` was inspected via `go version -m`:
- **Clean checkout:** `mod github.com/ar-imms/telemetry-agent v0.1.3-0.20261207111904-b165271b96c5` (`vcs.revision=b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b`, `vcs.modified=false`).
- **After adding a single untracked file:** `mod github.com/ar-imms/telemetry-agent v0.1.3-0.20261207111904-b165271b96c5+dirty` (`vcs.modified=true`).

For release/CI binary builds, always build from a clean worktree or clone of `b165271b96c5dce9d2efe4b80ff3dd1c3a1cc76b` (omitting local untracked folders) so `vcs.modified=false`.

---

## 3. Native Windows End-to-End Evidence (Stages a–i)

Executed against isolated `ar-imms-durability` (`Run ID: 80011804-ed56-4535-8bbe-47b84bffc99e`, `2026-12-07T14:33:36.998Z` – `2026-12-07T14:35:31.932Z`) with real native Windows `agentctl.exe`, official OpAMP Supervisor `v0.160.0`, OpenTelemetry Collector Contrib `0.160.0`, OTLP Ingress, OTEL Gateway, Prometheus, MongoDB 8 replica set, Restate, Core Backend, and Fleet Manager. All tokens and secrets in the raw verification log are `[REDACTED]`.

- **Node ID:** `789bf8a5-c94a-42ec-b258-889a3f048779`
- **Preserved Agent ID:** `f12fb418-6228-45dd-85cc-4403e38112f9`
- **Generation 1:** Enrollment ID `85af335b-c08d-434e-b585-d979bccd0715` / Binding `fleet:FuwBj-AzICg5r95ReJxgaOYS` / OpAMP cred `diP5heogkkHMSqXvmWpBNeho` / OTLP cred `XpOwG26B1AWu8upAA-oM1Eot`
- **Generation 2:** Enrollment ID `48da4809-5cbe-42a4-8293-e788bf5a1c09` / Binding `fleet:9sCFeeL79-D1MzE_1QEpLw4w` / OpAMP cred `K4O-Bvyobj6a3PWtzb2WSf4u` / OTLP cred `jyTnljkKQjdkaMhVJ14dL4rl`
- **Supervisor UID:** `01a250ecb9227cf187c534a3eaad352a`

| Stage | Operation / Check | Observed Result |
|---|---|---|
| **a** | `POST /api/v1/fleet/invitations` (ordinary) | `201 PENDING`, `invitation_id: FuwBj-AzICg5r95ReJxgaOYS`, `invitation_token: [REDACTED]`; Collector `0.160.0` staged (`collector.yaml`) |
| **b** | `agentctl.exe enroll` + Restate Event v2 projection | Exit `0`; Fleet outbox `schema_version: 2` (`data.fleet_binding_id === enrollment_id_1`), delivered in 88ms; Core `core_db_binding.fleetBindingId === enrollment_id_1`, `status: active`, Core installation `ACTIVE` |
| **c** | Supervisor OpAMP + Collector OTLP ingestion | `GET /v1/status` `200` (`healthy`, `collectorState: ready`, `appliedGeneration: 1`); Collector `sent: 155 -> 310` (`send_failed: 0`); Fleet `opamp.connect` bound `instance_uid` & logged `OpAMP connection established` |
| **d** | Native Agent restart + Prometheus PromQL verification | Preserved `agent_id`, `enrollment_id_1`, and `instance_uid`; Fleet reconnected OpAMP; PromQL `up{job="otel-gateway-metrics"} = "1"`, `system_cpu_time_seconds_total` (`state="idle"` `619440.71875 -> 619563.8125`, `state="interrupt"` `2546.78125 -> 2547.9375`), `system_memory_usage_bytes` (`free: 3379863552`, `used: 21729951744`) |
| **e** | Core durable unlink via Restate v2 | `POST /api/v1/fleet/bindings/fleet:FuwBj-AzICg5r95ReJxgaOYS/unlink` -> `202 ACCEPTED`; operation `COMPLETED` in 168ms; Core binding & invitation & installation `revoked`/`REVOKED`; Fleet enrollment `REVOKED` + both `opamp.connect` & `otlp.write` credentials `REVOKED` |
| **f** | Revoked auth & ordinary reuse denial + duplicate unlink replay | Old OTLP `POST /v1/metrics` -> `401 unauthorized`; Collector `send_failed: 155 -> 310` (`sent` unchanged `310`); `POST /v1/enrollment/recoveries` -> `401 RECOVERY_REJECTED`; ordinary `POST /v1/enrollment/exchanges` -> `409 ENROLLMENT_CONFLICT`; duplicate unlink -> `202 COMPLETED`; Fleet logged OpAMP rejection & disconnect |
| **g** | `POST /api/v1/fleet/invitations` (`target_agent_id`) + replay | `201 PENDING` (`invitation_id: 9sCFeeL79-D1MzE_1QEpLw4w`, `[REDACTED]`); replay with same `Idempotency-Key` returned identical `201` (`operation_id` & `invitation_id` matched) |
| **h** | `agentctl.exe enroll --re-enroll` targeted re-enrollment | Exit `0`; kept `agent_id`, created new UUIDv4 `enrollment_id_2`, issued new `opamp.connect` & `otlp.write` `ACTIVE` credentials; gen1 binding & credentials stayed `revoked`/`REVOKED`; Core `binding_2.fleetBindingId === enrollment_id_2` |
| **i** | Gen2 Supervisor OpAMP + Collector OTLP + PromQL + Gen1 check | `v1/status` `healthy` / `ready`; Collector `sent: 155 -> 310` (`send_failed: 0`); Fleet OpAMP bound `instance_uid` on `K4O-Bvyobj6a3PWtzb2WSf4u`; PromQL `system_cpu_time_seconds_total` advancing (`idle` `620343.75 -> 620544.75`, `interrupt` `2553.65625 -> 2556.40625`); gen1 OTLP probe remained `401 unauthorized` |

---

## 4. Isolated Durability Suites (`ar-imms-durability`)

| Suite | Overlay / Image | Outcome | Coverage |
|---|---|---|---|
| `smoke.ts` | `compose.durability.yaml` (`durability`) | PASS | TA1 Restate/Fleet/MongoDB durability smoke |
| `fleet-api.ts` | `compose.fleet-events.durability.yaml` (`durability`) | PASS | D04/D02 real Core public Fleet HTTP + gRPC reads + Event v2 projection + fail-closed RBAC/validation (`400`/`401`/`403`/`404`) |
| `fm11b-boundaries.ts` | `compose.fleet-events.durability.yaml` (`durability`) | PASS | FM11-B TA6/TA8/TA9 Restate boundary, maintenance, concurrency & transaction rollback recovery |
| `fm11b-recovery.ts` | `compose.fleet-events.durability.yaml` + `compose.durability.faults.yaml` (`durability-faults`) | PASS (7/7 scenarios) | TA5 Core outage & dispatcher `after-claim`/`before-ack` crashes; TA7 `close`/`unlink`/`complete` crash barriers (`before-commit`, `after-commit`) |

> **Note (`ar-imms-infra/tests/durability/FLEET-EVENTS.md`):** Technical-only TA2–TA4 runners (`correctness.ts`, `runtime.ts`, `stress.ts`) are intentionally not run while `compose.fleet-events.durability.yaml` is active because automatic Event v2 projection creates Core active bindings that technical-only unlinks do not clear in Core.

---

## 5. Final Mandatory Quality Gates Summary

| Repository | Commands Executed | Result |
|---|---|---|
| `fleet-manager` | `.\scripts\ci\check-proto-gen.ps1`; `go vet ./...`; `go build -buildvcs=false ./...`; `go build -buildvcs=false -tags fm11fault ./cmd/fleet-manager`; `go test -race -count=1 ./...`; `go test -tags fm11fault ./internal/contexts/identity/infrastructure/mongodb -run '^TestDurabilityFaultIsolationAndOneShot$'`; `-race -tags=integration`; `-race -tags=supervisor,integration ./tests/supervisor` (5/5); `go mod tidy -diff`; `golangci-lint fmt --diff`; `golangci-lint run ./...` (v2.15.0, 0 issues); LF & LOC check (`MAX_LOC=314`, `CRLF=0`) | **PASS** locally on Windows (`govulncheck` not installed locally; remote GitHub Actions CI & Linux runner pending push) |
| `core-backend` | `node scripts/check-proto-gen.mjs`; `pnpm typecheck`; `pnpm lint` (ESLint + `check-architecture.mjs`); `pnpm format:check`; `pnpm test:architecture` (4/4); `pnpm test:cov --runInBand` (146/146 suites, 764/764 tests); `pnpm build` | **PASS** locally on Windows (remote CI pending push) |
| `ar-imms-infra` | `git diff --check`; `python -m unittest discover -s tests/bootstrap -v` (26/26); `docker compose --env-file deploy/.env -f deploy/compose.yaml -f deploy/compose.local.yaml config --quiet` | **PASS** |
| `telemetry-agent` | `git submodule status docs/shared` (`04ba464b...`); `go vet ./...`; `go test -race -count=1 ./...` (53/53 packages); clean clone `-buildvcs=true` check (`vcs.modified=false`); elevated native Windows Stages `a`–`i` | **PASS** on Windows (remote Linux Agent workflow pending push) |

---

## 6. Reusable Isolated Verification Runbook

> **Safety rules:** Operate ONLY on Compose project `-p ar-imms-durability` (isolated ports `38080/38081/38082/38083/34319/37017/39070`). Never touch `-p ar-imms` or production databases. On Windows hosts using a local HTTP proxy (`http_proxy`/`https_proxy`), unset proxy variables before `docker compose build`, `curl`/Python loopback calls, and Node `fetch`.

### 6.1 Bring up isolated `ar-imms-durability` (with Event v2 sync)

From `ar-imms-infra/deploy` in PowerShell:

```powershell
Remove-Item Env:http_proxy, Env:https_proxy, HTTP_PROXY, HTTPS_PROXY -ErrorAction SilentlyContinue
..\tests\durability\initialize-fleet-events.ps1
$env:FLEET_BUILD_CONTEXT = '../../fleet-manager'
$env:CORE_BUILD_CONTEXT = '../../core-backend'
$env:OTLP_INGRESS_BUILD_CONTEXT = '../../core-backend'

$dc = @('--env-file','.env','--env-file','env/durability.env','-p','ar-imms-durability',
  '-f','compose.yaml','-f','compose.local.yaml','-f','compose.durability.yaml',
  '-f','compose.fleet-events.durability.yaml')
docker compose @dc config --quiet
docker compose @dc build --pull=false
docker compose @dc up -d
```

Register Restate deployments on isolated admin `http://127.0.0.1:39070` (`http://fleet-manager:9081/`, `http://core-backend:9080/`, `http://fleet-durability-caller:19080/`), run Core migrations & test user seeding, and verify healthy containers before running tests.

### 6.2 Run durability API, boundary, and fault-recovery suites

From `core-backend` (obtain non-secret process env tokens for isolated `:38080` `durability-admin` & `durability-viewer`):

```powershell
$env:DURABILITY_TEST_ENABLED = 'true'
$env:DURABILITY_FLEET_API_ENABLED = 'true'
$env:DURABILITY_FLEET_CA_FILE = '..\ar-imms-infra\generated\pki-three\ca\fleet\root.crt'
$env:DURABILITY_INGRESS_CA_FILE = '..\ar-imms-infra\generated\pki-three\ca\ingress\root.crt'

pnpm exec ts-node -r tsconfig-paths/register test/integration/fleet-durability/fleet-api.ts
pnpm exec ts-node -r tsconfig-paths/register test/integration/fleet-durability/fm11b-boundaries.ts
```

To run `fm11b-recovery.ts`, rebuild/recreate ONLY `fleet-manager` in `-p ar-imms-durability` after confirming zero pending Restate invocations via `POST http://127.0.0.1:39070/query`, adding `-f compose.durability.faults.yaml`, then set `$env:DURABILITY_CRASH_TEST_ENABLED = 'true'` and execute `..\tests\durability\run-fm11b.ps1` (or `pnpm exec ts-node -r tsconfig-paths/register test/integration/fleet-durability/fm11b-recovery.ts`).

### 6.3 Run native Windows Agent E2E (Stages a–i)

1. Build `agentctl.exe` from `telemetry-agent` (`go build -o $env:TEMP\g012-e2e\agentctl.exe ./cmd/agentctl` — use a clean worktree for non-`+dirty` version stamping).
2. Stop any pre-existing host `ar-imms-telemetry-agent` service so loopback port `127.0.0.1:13134` is free.
3. From an **Administrator** PowerShell (required by `credentials/store_windows.go` ACL enforcement):
   - Issue an ordinary invitation (`POST http://127.0.0.1:38080/api/v1/fleet/invitations`), run `agentctl.exe enroll --fleet-origin https://127.0.0.1:38081 ... --provision-supervisor`, start `agentctl.exe run --state-path ...`, and verify `/v1/status`, Collector `/metrics`, and Fleet `opamp.connect`.
   - Restart `agentctl.exe run`, confirm unchanged `agent_id`, `enrollment_id`, and `instance_uid`, and query Prometheus (`up{job="otel-gateway-metrics"}`, `system_cpu_time_seconds_total{agent_id="..."}`, `system_memory_usage_bytes{agent_id="..."}`).
   - Submit Core `POST /api/v1/fleet/bindings/<binding_id>/unlink`, wait for `COMPLETED`, verify OTLP `401`, recovery `401`, and ordinary invite reuse `409`.
   - Issue targeted invitation (`POST /api/v1/fleet/invitations` with `target_agent_id`), verify idempotent replay, run `agentctl.exe enroll --re-enroll`, start Agent, and verify same `agent_id`, new `enrollment_id`, advancing PromQL counters, and continued `401` on gen1 tokens.

### 6.4 Teardown (isolated project ONLY)

```powershell
# Normal shell (stops & deletes ONLY ar-imms-durability containers/volumes/networks)
cd ar-imms-infra\deploy
docker compose @dcFaults down -v --remove-orphans
docker ps --filter 'label=com.docker.compose.project=ar-imms' # verify regular stack untouched

# Administrator PowerShell (removes ACL-protected credential dir created during elevated E2E)
Remove-Item -Recurse -Force "$env:TEMP\g012-e2e"
```

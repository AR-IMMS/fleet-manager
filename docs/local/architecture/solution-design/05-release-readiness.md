# Two-day implementation readiness

**Status:** Proposed time-box; no completion claimed. One owner + AI coding agent, one GOAL/plan, sequential vertical slices. No parallel workstream management. Retain all existing gates from [QUALITY_GATES](../../development/QUALITY_GATES.md) and [CODING_POLICY](../../development/CODING_POLICY.md). The SA estimate of 10–17 person-days is not a two-day guarantee.

| Slice | Scope / exit evidence | Status |
|---|---|---|
| D1.1 | Inspect shared contracts, settle identity/ownership/correlation, document APIs and invariants. Baseline existing enrollment/revoke tests. | Pending |
| D1.2 | Observation ingest, capability/freshness, inventory query; auth/session/revoke regression. | Pending |
| D1.3 | Native config bundle/revision, runtime port, OTel parser/validation/diff; exact distro and protected fields. | Pending |
| D1.4 | Assignment, durable publication/hash mapping, native Supervisor apply/reject/reconnect/rollback; verify OTLP. **Day 1 stop gate.** | Pending |
| D2.1 | Minimal declarative catalog (one receiver + one processor), safe composition and pipeline view. | Pending |
| D2.2 | Frozen target deployment plan, execution tracking, offline deadline, retry/cancel/rollback, error details. | Pending |
| D2.3 | Core/UI thin integration if contracts available; scoped authorization/audit throughout. | Pending |
| D2.4 | Full CI, real Windows/Linux Supervisor/Mongo E2E, regression, release smoke and rollback. **Release gate.** | Pending |
| Stretch | Detect-only compliance; manual sample preview only if isolation/validation gates passed. | Deferred until P0 passes |

## Mandatory gate evidence

| Gate | Evidence |
|---|---|
| Design | Approved ownership, trust-generation/assignment correlation, explicit state transitions, compatibility and API changes before implementing affected slice. |
| Architecture | Extend recursive depguard rules; no direct cross-context imports, no speculative packages, target ≤450 LOC per production file. |
| Local checks | `make ci` (includes format/lint/tidy/test/race/build/audit/actionlint); `make test-integration` with prerequisites; run affected tests after each slice. |
| Native E2E | Existing Supervisor workflows, Windows/Linux, Mongo replica-set integration. Prove real Collector config apply and telemetry separately, invalid config fallback, reconnect/restart, stale report, duplicate request, revoke and rollback. Standalone OTel compatibility remains unclaimed unless tested. |
| Security | Reject unauthorized scope, revoked credential, untrusted UID; no secrets in config diff/logs/audit; bounded validation. Check Gitleaks/govulncheck and Trivy; no bypass. |
| Release | Existing aggregate `quality-gate`, reviewed release image, infra-owned deploy, smoke test and verified rollback. |

Track per slice: commit, commands, result, evidence link, blocker. No checkbox completed on a mock-only test when native evidence is required. If Day 1 fails, reduce catalog/UI/policy scope rather than skip the E2E gate. Deferred: advanced snapshot, vendor adapters, package lifecycle, canary, auto enforcement, remote bundle, approval. Do not call product completion 100% on this slice.

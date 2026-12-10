# G01.2 — Enrollment & Cross-system Contract Alignment

**Parent:** G01 — Agent Fleet Foundation.  
**Status:** Ready for implementation after preflight; runtime acceptance pending.  
**Contract baseline:** shared-docs `04ba464b3aeb1cbabe193e9ad4c9c5b1002d97e4`.  
**Delivery unit:** compatible Fleet Manager + Core Backend + Telemetry Agent + Infra increment.

## 1. Objective

Complete the Identity & Trust Foundation across the real systems. Core can authorize enrollment, Fleet can establish and revoke trust, and the native Agent can enroll again under the same Agent ID when explicitly authorized. Replace synchronous Core–Fleet HTTP with the agreed gRPC API and make every technical binding refer to an immutable Enrollment ID, not a credential.

Reuse the working enrollment, recovery, revocation and Restate workflows. Re-enrollment is the existing enrollment exchange with a new invitation and an authorized existing Agent ID; it is not another service or protocol.

## 2. Scope

| Deliverable | Observable outcome |
|---|---|
| Private gRPC communication | Eight agreed unary RPCs; generated Go and TypeScript bindings; existing three-CA PKI; real Core calls authenticated by Fleet. |
| Enrollment generation alignment | Historical operation, Agent query, gate snapshot, signed event and native unlink refer to the correct Enrollment ID. |
| Targeted invitation | Core authorizes and persists the optional target through issuance and replay; Fleet reuses G01.1 same-Node validation. |
| Durable lifecycle | Existing native Restate handlers and signed enrollment events use v2 semantics; preserve atomicity, fencing, deduplication and recovery. |
| Coordinated cutover | Remove superseded Core-only Fleet HTTP routes/adapters; keep Agent HTTPS, OpAMP, OTLP and ingress introspection. |
| Verification | Test the complete native lifecycle and negative paths; reproducible code generation and mandatory quality gates. |

**Out of scope:** credential rotation, standalone Fleet-only onboarding, cross-Node reassignment, new re-enrollment RPC, expanded Inventory API, new session/fencing architecture (G01.3), observations (G01.4), capability resolution (G01.5), remote config (G02), UI redesign, new PKI or infrastructure services. No migration/backfill, dual schema or permanent dual transport. Production data migration/release is a separate decision; do not delete retained data.

This narrows the original parent G01.2 plan: advanced credential rotation and recovery expansion are deferred, not silently completed. Existing recovery remains mandatory regression coverage. Later slices and parent release gates remain intact.

## 3. Starting evidence (2026-12-07)

| Item | State |
|---|---|
| G01.1 Fleet implementation | Local unit/MongoDB replica-set/official Supervisor v0.160.0 verification reported PASS; cross-repo and remote CI partial. |
| Shared contracts | Reconciled and committed; Core and Fleet report the same revision above. |
| Code generation | Buf lint/build/generate, Fleet Go build/generated package compile, Core typecheck/build reported PASS. Generated foundations committed. |
| Infra | Local/durability and production patches prepared; user reports all infra tests PASS. Verify commits and runtime separately. |
| Runtime | Real gRPC/mTLS, v2 lifecycle, native Agent E2E, reproducibility checks and remote CI not yet verified for G01.2. |

## 4. Acceptance criteria

All criteria are pending until matching G01.2 evidence exists. M0 evidence is preparation, not runtime proof.

| ID | Acceptance result | Verification |
|---|---|---|
| AC01 | Core and Fleet pin the same shared commit; reproducible generated bindings, no handwritten duplicate wire types; compile and drift checks pass. | M0/toolchain |
| AC02 | Fleet exposes eight generated RPCs; real Core client reaches it over private mTLS. Startup/readiness/shutdown behave correctly. | M1/runtime |
| AC03 | Missing/untrusted/expired client cert, wrong server hostname and a valid Ingress client identity cannot authorize Core RPCs; no insecure fallback. | M1/negative TLS |
| AC04 | All RPCs enforce shared validation, presence, enum, timestamp, safe fence, error and retry contracts; no secret exposure. | M1–M2/contract tests |
| AC05 | Ordinary invitation, first exchange and same-attempt recovery retain existing atomicity, idempotency and scoped credentials. | M2/Mongo + E2E |
| AC06 | Event, historical operation and gate snapshot agree on Enrollment ID; Core business binding ID remains distinct. Queries use registry/enrollment rather than credential joins. | M2/integration |
| AC07 | Basic Agent list/detail/active-by-Node queries preserve filter/cursor/absence/conflict behavior; revoked history and Node-less registry reads remain supported. | M2/query tests |
| AC08 | gRPC and native Restate close/complete share operation history; identical cross-transport replay returns original snapshot, not a new acquisition. | M2/durability |
| AC09 | Native v2 unlink checks exact Node/Agent/Enrollment/operation/fence, atomically revokes both scoped credentials, retains Agent/history, finalizes Core binding and releases gate safely. | M2/durability |
| AC10 | Lost responses, retry/restart, stale unlink/complete and delayed/duplicate events do not affect a newer generation; uncertain outcomes reconcile, never reopen blindly. | M2–M3/fault tests |
| AC11 | Core public invitation accepts optional target and persists immutable intent/fingerprint, including target on replay after lost create response; mismatched replay rejected. | M3/Core tests |
| AC12 | Authorized targeted re-enrollment on same Node uses existing Agent HTTP exchange, same Agent ID, new Enrollment ID and two new scoped credentials. Old credentials stay denied. | M3–M4/live E2E |
| AC13 | Ordinary invitation reuse, wrong target, active target, cross-Node reuse, invalid recovery proof and concurrent conflicting exchange fail closed. | M3/security regression |
| AC14 | Signed v2 event and native v2 contracts accepted; v1/invalid payloads rejected at clean cutover. Existing signing, receipt and service names preserved. | M2/contract tests |
| AC15 | Real native Agent/Supervisor reconnect and restart keep identity; authorized OTLP reaches the observability sink; revoked/expired/wrong-scope credentials denied per existing enforcement. | M4/native E2E |
| AC16 | No superseded Core-only HTTP routes/adapters/config or dual runtime contract remains; unchanged Agent/Ingress HTTP and OpAMP regressions pass. | M4/source + wire tests |
| AC17 | Local/durability Compose verified on isolated state; all mandatory Fleet/Core checks, relevant Agent Windows/Linux checks and remote CI/security gates pass; docs and progress updated. | M4/CI + runbook |

## 5. Definition of done

- All AC01–AC17 PASS with commands, commit SHAs and sanitized evidence in release `PROGRESS.md`. Report partial or blocked separately; mock/compile evidence does not prove live interoperability.
- Re-run G01.1 outstanding AC03, AC07, AC18 and AC19 as applicable; update their status only when corresponding evidence exists.
- Review coordinated Core/Fleet/Infra changes on feature branches; no unapproved push, merge, production deploy or destructive state reset.
- Existing coding policies and required quality gates remain mandatory. Only narrowly scoped generated-code style/LOC exemptions may be documented; compilation, drift and security remain required.
- G01.2 completion enables G01.3; it does not mean all G01 or release v0.1 is complete. Production cutover and rollback approval remain separate.

See [DESIGN.md](DESIGN.md) and [PLAN.md](PLAN.md).

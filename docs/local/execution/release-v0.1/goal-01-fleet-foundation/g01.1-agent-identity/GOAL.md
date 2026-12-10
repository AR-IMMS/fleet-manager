# G01.1 — First-class Agent Identity

Status: design frozen, implementation in progress (2026-12-07). Parent: [G01 plan](../PLAN.md).

## Objective

Fleet owns a stable Agent resource independent of credentials, trust generations, protocol sessions and Core assets. Enrollment establishes trust for an Agent; credentials authenticate scoped access. Future fleet capabilities reference `agent_id`, not a credential ID.

## Scope

- Agent Registry inside the existing Identity context; Agent, Enrollment and Credential domain/persistence foundation.
- Align existing enrollment, retry/recovery, authentication, UID binding, revoke, unlink and read queries to this model. Register only on successful enrollment; no independent registration endpoint.
- Clean break on disposable development data: remove obsolete schema/code and use fresh schema initialization. Do not automatically delete a database or introduce backfill, dual writes or migration compatibility.
- Preserve functional behavior and security of existing Core, Agent, OTLP and Restate integration except explicitly approved contract changes. Secure identity reuse is required; ordinary invitations do not authorize an existing ID.

Out of scope: standalone onboarding, credential rotation implementation, new Inventory endpoints, session fencing enhancements, observations, remote config, package delivery, custom OTel distribution, broad gRPC cutover (G01.2/G01.6). No new service or runtime dependency required.

## Acceptance criteria

All criteria require evidence; none are currently PASS.

| ID | Expected result | Verification |
|---|---|---|
| AC01 | Agent is a separate durable resource, not inferred from credentials | Source + DB integration |
| AC02 | First exchange commits one Agent, one active Enrollment, one OpAMP and one OTLP credential | Mongo integration |
| AC03 | Restart and reconnect retain the same Agent ID; no new Agent/Enrollment | Native E2E |
| AC04 | Same-attempt retry/recovery returns the same authorized result; no duplicate resource/event | Integration + replay |
| AC05 | Concurrent enrollments cannot create duplicate Agent or multiple active generations; Node policy still holds | Concurrent Mongo test |
| AC06 | Revocation denies old credentials and retains Agent/history | Lifecycle + auth |
| AC07 | Explicitly authorized targeted re-enrollment retains Agent ID on its previous Node, creates new Enrollment ID and credentials | Fleet lifecycle + Mongo/HTTP tests (Core follow-up tracked separately for cross-repo E2E) |
| AC08 | Registry can represent/read an Agent without Core Node reference; no claim of standalone onboarding | Domain + persistence test |
| AC09 | List/detail Agent existence derives from registry, including revoked-only Agent; no credential grouping as authority | Read integration |
| AC10 | Ordinary invitation, wrong target, ID alone or wrong recovery proof cannot take over an existing Agent | Negative auth tests |
| AC11 | OpAMP and OTLP tokens are restricted to their scope, including UID bind | Negative cross-scope tests |
| AC12 | Expired/revoked credentials and invalid trust fail closed; unavailable verifier is not success | Auth + fault tests |
| AC13 | Failed enrollment leaves no partial Agent, Enrollment, credential, redemption, attempt or outbox | Replica-set fault test |
| AC14 | Retry of old revoke/unlink cannot affect a later generation | Replay/concurrency test |
| AC15 | Required unique/partial indexes and document validation reject invalid writes; reference integrity enforced by transaction | Mongo integration |
| AC16 | No runtime dependency on credential-centric schema or unpaired/unscoped fallback | Source review + negative test |
| AC17 | Empty DB initializes schema and indexes; restart is idempotent; incompatible old DB fails safely without mutation | Startup test |
| AC18 | Existing enrollment/recovery/revoke/unlink, Core/Restate outbox, authenticated OpAMP and OTLP behavior passes regression | Integration + native E2E |
| AC19 | Existing coding policy, dependency rules, security checks and quality-gate pass | CI evidence |
| AC20 | Local docs and reviewed contracts match implementation; no secrets exposed | Contract + source review |

## Definition of done

- AC01–AC20 PASS, with commands, results and evidence recorded in release `PROGRESS.md`; blocked/skipped is not PASS.
- Run real Mongo replica-set integration and official Supervisor Windows/Linux checks; verify real Agent enrollment/restart and OTLP acceptance/rejection. Mock-only evidence cannot establish interoperability.
- Required checks and aggregate `quality-gate` pass; review and commit coherent changes according to repository policy.
- No obsolete implementation kept solely for compatibility. No unapproved changes in other repositories or shared submodule.
- Design freeze gates F01–F04 in DESIGN are resolved (2026-12-07). Core backend follow-up for `target_agent_id` is tracked explicitly; do not mark cross-repository Core→Agent re-enrollment E2E as PASS until Core is updated and verified together.

G01.1 acceptance is not G01 release approval or release-v0.1 completion.

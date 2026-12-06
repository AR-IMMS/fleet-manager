# RFC-0001 — Execution and safety gates

**Status:** Proposed; no implementation choice frozen by this RFC.

| Decision area | Options | Recommendation / review gate |
|---|---|---|
| Deployment durability | MongoDB durable worker with leases/outbox vs reuse Restate | Prefer evaluating existing Restate first; benchmark failure behavior, version compatibility and operational cost. Mongo remains domain truth. No dual state authority. |
| Identity migration | Preserve credential-derived inventory vs first-class Agent | Add stable Agent resource incrementally; preserve IDs/contracts and backfill; prove recovery/revoke/rollback before cutover. |
| Configuration ownership | Full replacement vs protected local + remote composition | Validate current native merge/fallback; no precedence-only security. Protect identity, management endpoints, allowed exporters and secret refs. |
| Correlation | Protocol hash alone vs generation/trust/session-aware mapping | Generation-aware durable mapping; test repeated identical payload, late reports, disconnect and restart. Do not claim protocol carries arbitrary Fleet generation. |
| Policy | Detect-only, full revision enforcement, partial/composed policies | Detect-only first; enforcement gated on conflict, pause/override, drift evidence and authorization. Business scope unchanged. |
| Preview | Handwritten simulation vs isolated actual OTel execution | Manual sample with actual supported processors first; no network/host secrets, resource limits and timeout. Live snapshot extension deferred until security/license/interop tests. |
| Access control | Trust Core alone vs scoped service/actor context | Fleet independently checks operation and scope; choose service identity/delegation contract with Core. No public management API without auth. |
| OTLP introspection | Fail closed vs bounded verified cache | Decide with security owner; test outage, expiry and revoke freshness; never silently accept unknown credentials. |

## Acceptance before implementation freeze

- A versioned config ownership contract and native tests on Windows/Linux: apply, invalid config, fallback, reconnect, one process owner.
- State transition/idempotency contract and crash tests: confirm, dispatch, report, retry, cancel, timeout, supersession and restore.
- Security tests for caller scope, trust generation, revoke, secret redaction, isolation and protected configuration.
- Workflow/DB recovery drill and resource benchmark within PoC limits.
- Select exact libraries, versions and licenses; no vendor interoperability claims without tests.

Deferred to detailed design: schemas, indexes, APIs/events, formal state machines, Restate keys/handlers, retry/deadline policy, policy scheduling, approvals, diagnostic protocol and snapshot wire format. RFC may be split into separate ADRs after review.

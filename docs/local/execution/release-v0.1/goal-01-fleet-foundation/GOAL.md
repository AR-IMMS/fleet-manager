# G01 — Agent Fleet Foundation

**Status:** Proposed; no code or tests executed by planning. **Delivery unit:** Fleet + Agent compatible increment. Product requirements remain in `docs/local/product`.

## Business outcome

An authorized operator or API client can onboard a real AR-IMMS Telemetry Agent, inspect it via Fleet inventory, identify its connection/runtime health/capability evidence, recover connectivity/credentials without duplicating the Agent, and revoke its management access. Existing Core-linked installations continue to work. Deliver through REST API/CLI; full UI not required for this increment.

## Scope and output

| ID | Deliverable | Observable output | Product trace |
|---|---|---|---|
| S01 | Stable Agent resource and clean schema | One canonical UUID inventory identity independent of credential history; clean disposable DB initialization with existing Core/Agent wire lookup preserved | FI-FR01–03, AL-FR03/05/06 |
| S02 | Secure onboarding/recovery/revoke | Existing linked path + Fleet-only onboarding if contract approved; invitation lifecycle, credential protection and history | AL-FR01–09 (supported runtime only) |
| S03 | Authenticated connectivity and session ownership | Last seen, online/offline/unknown, reconnect and revocation evidence | FI-FR05 |
| S04 | Observation ingestion | Runtime description, version, OS/health when reported, effective config inspection when safely supported; freshness/provenance | FI-FR04/06/08, TD-FR01/03/06 |
| S05 | Capability resolution | Supported/unsupported/unknown, separate current eligibility; no unsupported actions advertised | FI-FR07, AL-FR09 |
| S06 | Inventory management API | Overview/list/detail, bounded search/filter/sort/pagination, scoped visibility and stable IDs | FI-FR01–07 |
| S07 | Basic governance and Agent alignment | Scoped operations, durable technical audit, safe local ownership and regression evidence | GA-FR01–05/08/09, TD-FR05 |
| S08 | Shippable foundation | Reviewed artifact, actual native E2E, release notes, migration and smoke evidence | Release readiness |

AL-FR08: baseline issue/recover/expire/revoke must be verified; separate remote credential rotation is only included if approved and tested, otherwise explicitly deferred. FI-FR08 is capability-dependent and sensitive values must not be disclosed. Managed label/group editing, advanced history, pipeline graph and detailed self-monitoring are not release claims in G01. Standalone onboarding means AR-IMMS Agent without Core, not arbitrary third-party clients. If the contract is blocked, G01's target remains incomplete; owner may explicitly approve a narrower Core-linked increment, not silently mark the original scope complete.

## Non-goals

New remote desired config, deployment engine, runtime extension framework beyond minimal needs, configuration catalog/editor, policies, Live Preview, package upgrades, advanced diagnostics, full IAM/approvals, multi-vendor interop. No broad Agent rewrite. A custom OTel distro is a separate parallel track, not an automatic G01 dependency. Existing remote configuration/rollback regression gates still apply as required by release policy.

## Acceptance criteria (required unless explicitly identified as conditional)

All tests use recorded expected outcomes and evidence; `PASS` requires the actual scenario, not a skipped job. Freshness thresholds, time bounds, test fixture sizes and API contract are to be approved before coding; exact values are not invented here.

| ID | Scenario | Expected result / evidence |
|---|---|---|
| AC01 | Initialize fresh schema, repeat startup idempotently, and test startup against legacy collections | Clean schema/validators/indexes initialized; restart idempotent; legacy DB fails closed without auto-drop or mutation; conflicts rejected |
| AC02 | Real clean Windows/Linux amd64 onboarding through supported path | Invitation → exchange → protected credentials → native Supervisor authenticated session; API returns one Agent; record actual client/server artifacts |
| AC03 | Replay invitation/exchange, retry same attempt after lost response, expired/cancelled invite | Same authorized attempt is idempotent; replay/expiry/cancel rejected according to approved contract; no extra Agent or credential pair |
| AC04 | Recover/re-enroll through documented supported path, restart service/Fleet | Stable Agent ID retained where recovery semantics require it; enrollment generation and UID rules respected; superseded credentials cannot authenticate |
| AC05 | Disconnect/reconnect, concurrent/conflicting session, late close/report | Correct current session and last seen; stale session cannot overwrite current evidence; unknown/stale when no valid current evidence |
| AC06 | Revoke connected Agent; try reconnect and report with old credential | Management authorization denied; existing session fenced/closed within approved bound, no unauthorized mutation; history remains; re-enroll follows approved rules |
| AC07 | Native reports, partial reports, old/duplicate messages, invalid UID/oversize, missing fields | Authenticated normalized evidence, correct merge/freshness, bounded inputs, no spoofed identity or stale overwrite; unsupported fields represented truthfully |
| AC08 | Compare capabilities for supported and unsupported clients | Expose actual reported support, server implementation and eligibility distinctly; no remote config server support claimed in G01; missing reports not guessed |
| AC09 | Query list/detail/overview on multiple Agents including revoked/offline | Consistent pagination/filter/sort and totals for caller scope; no duplicate rows per credential, stable identity; unauthorized queries denied |
| AC10 | Audit enroll/recover/revoke/denied operations; inspect logs/API/config evidence | Correlatable actor/action/target/outcome records; accepted ≠ completed; credentials/secrets absent; durable audit behavior verified under failure |
| AC11 | Native Agent restart/upgrade rollback rehearsal, Fleet downtime and reconnect | One Collector owner; no competing config writes in managed mode; existing telemetry behavior measured before/after, not inferred from health; outage/introspection impact recorded |
| AC12 | Existing Core-linked invitation/outbox/unlink regression | Existing wire shape/IDs retained; retries and durable receipt semantics preserved; real Core integration required for production interoperability claim, otherwise BLOCKED |
| AC13 | Fleet-only onboarding (requires approved C01/association/auth contract) | Real AR-IMMS Agent enrolls without Core dependency, can recover/revoke; no fabricated Node ID; data-plane authorization tested separately if used |
| AC14 | Release/staging smoke and rollback | Tested artifacts deployed using approved mechanism; health/readiness, enrolled Agent, observations, inventory, reconnect/revoke, clean DB cutover & image rollback evidence; all applicable existing mandatory gates green |

Negative tests also cover invalid bearer, untrusted UID, credential scope isolation, malformed payload, dependency outage, cancellation and timeouts; use real Mongo replica set for transactional paths and real native Supervisor/Collector for runtime claims. OTLP sink evidence uses a controlled workload/host metric and correct Agent identity; revoke management is not proof telemetry stopped. Document actual Gateway introspection behavior.

## Definition of done / ship gate

- Approved scope, DSD and C01–C04 boundary decisions for affected paths. No unresolved security, identity or migration blockers.
- All in-scope ACs pass; any narrowed feature requires explicit owner-approved scope amendment, not a waived mandatory check. Core-dependent AC12/13 cannot be declared PASS on mock tests.
- Fleet `make ci`, `make test-integration`, required Supervisor workflow and aggregate `quality-gate` pass; Agent existing Windows/Linux CI and relevant live tests pass. Existing release security checks remain mandatory (Gitleaks, govulncheck, Trivy where required). Exact commands and logs captured. No mandatory test skipped.
- Release artifacts and compatibility matrix recorded, install/upgrade/backout runbook exercised, staging smoke passed; existing artifact/release authorization respected. If product-level config/rollback gate cannot pass, foundation is only a CI/staging increment subject to existing policy; not completed v0.1.
- Update `../PROGRESS.md`, local docs/OpenAPI and relevant Agent docs; no unresolved critical defect, no hidden fallback/legacy path change.

**Status now:** none of these acceptance scenarios has been executed for this plan.

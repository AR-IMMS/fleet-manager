# Release v0.1 — Fleet Manager

**Status:** Proposed for review, 2026-12-07. No implementation or release approval implied.
**Owner:** Fleet Manager repository; coordination with Telemetry Agent, Core and Infra.

## Release objective

A usable OpenTelemetry-first Fleet Manager, delivered in verifiable increments. G01 provides the stable, authenticated management foundation. G02 adds native remote configuration. Each increment must produce a tested, deployable artifact and documented evidence; a build alone does not complete a Goal.

| Goal | Outcome | Release planning status |
|---|---|---|
| G01 Fleet Foundation | Enroll, inspect, recover and revoke a real Agent; stable identity, fresh observations, inventory API | This plan |
| G02 Remote Configuration | Apply and roll back native config on real Supervisor; verify telemetry | Next; detailed plan pending |
| G03 Visual Configuration | Declarative catalog, editor and native config generation | Scope decision pending |
| G04 Fleet Deployment | Targeted rollout, per-target evidence, retry/cancel/rollback | Scope decision pending |
| G05–G08 | Preview, diagnostics, policies, advanced governance | Not planned for G01 |

**Release boundary:** propose G01 as an independently shippable foundation increment (tested commit artifact and staging deployment). Do not call that the completed product v0.1. Existing SA `05-release-readiness.md` includes remote configuration, catalog and deployment in its P0 time-box; existing release gates require real config application/rollback. Proposed minimum v0.1 is G01+G02; whether G03/G04 remain mandatory needs owner approval before release scope freeze. Until then, the existing gates and SA scope remain authoritative. Do not weaken CI or silently reclassify a mandatory gate as optional. If a foundation artifact cannot pass all applicable existing publish gates, retain it as a reviewed CI artifact, not a released image.

## Documentation ownership

```text
docs/local/execution/
└── release-v0.1/
    ├── README.md                    # release scope, authority, shared rules
    ├── PROGRESS.md                  # release/Goal status and evidence ledger
    └── goal-01-fleet-foundation/
        ├── GOAL.md                  # outcome, scope, acceptance and ship gate
        └── PLAN.md                  # design decisions, implementation sequence
```

- `execution/` is ordinary tracked content in this repository, **not a Git submodule**. Do not run `git submodule add` for it or edit `.gitmodules` to introduce it.
- `docs/local/product/` retains product requirements; `architecture/solution-design/` retains system-level design; `development/` retains coding/quality policy; `decisions/` retains local ADRs. Reference them, do not copy them into each Goal.
- Existing `docs/local/plans/` contains registration, CI/CD hardening and roadmap material. Do not delete it now: review references, move active execution material into the appropriate release only when approved, update `docs/README.md` and `AGENTS.md` links, preserve historical plans. New Goal plans live only in `execution/`.
- Fleet owns this master plan. Agent repo tracks its own changes/evidence in the same release-relative location if needed, links to Fleet commit/Goal IDs, and does not duplicate the master scope. Agent's existing release/version history remains separate from Fleet v0.1.
- `docs/shared` and Fleet `shared/infra` remain existing submodules. Cross-system wire contracts require their owners' approval; do not silently modify them.

## Common engineering and ship rules

1. Read [coding policy](../../development/CODING_POLICY.md), [quality gates](../../development/QUALITY_GATES.md), [SA HLD](../../architecture/solution-design/01-high-level-design.md), [structure proposal](../../architecture/solution-design/04-repository-structure-proposal.md) and [release readiness](../../architecture/solution-design/05-release-readiness.md). Resolve C01–C04 against initialized shared-docs before coupling repos.
2. One reviewed slice at a time per affected boundary; Fleet and Agent changes may proceed together after an agreed contract. No empty future packages, no unrelated refactoring, no bypass of required tests. Target ≤450 LOC per production file per SA, recursive depguard, ports at boundaries.
3. Preserve current enrollment/revoke, outbox, credentials and wire compatibility until migration is approved and verified. No production secret in docs/tests/evidence. Never use a mock as proof of live interoperability.
4. Run existing CI and applicable native tests per slice; review changes and record exact commit/artifacts, test output, environment and limitations. Publish only tested artifact through existing approved pipeline. Infra owns deployment and rollback; no deployment credentials in Fleet.
5. A release needs compatibility matrix (Fleet commit/image digest, Agent commit/binary digest, Supervisor/Collector version and digest, shared contract commit, migration version), changelog, documented install/upgrade/rollback and staging smoke. No claim of vendor support without actual tests.

## Review decisions still open

| ID | Decision | Gate |
|---|---|---|
| R01 | Final v0.1 scope versus existing SA P0 | Before release scope freeze |
| R02 | Shared contracts and Core compatibility/standalone onboarding | Before affected wire/model changes |
| R03 | Exact distro/security baseline and artifact publishing ownership | Before switching binaries |
| R04 | Required release verification incl. remote config/rollback | Existing gates retained; before any release |

No dates, delivery duration or new package schema are committed by this plan.

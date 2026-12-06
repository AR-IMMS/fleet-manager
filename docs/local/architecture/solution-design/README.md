# Fleet Manager — Solution Architecture v0.1

**Date:** 2026-12-06 · **Status:** HLD direction accepted; technical contracts and implementation freeze pending.

## Deliverables

| Document | Purpose | Status |
|---|---|---|
| [00 — Architecture drivers](00-architecture-drivers.md) | Business traceability and constraints | Draft ready |
| [01 — HLD](01-high-level-design.md) | Context, technologies, dependencies, data flow and deployment | Draft ready |
| [02 — Cost & resources](02-cost-and-resource-estimation.md) | Cloud/license cost, resource budget, effort | Estimated; actual bills/load needed |
| [03 — Risk & contingency](03-risk-and-contingency-plan.md) | Risk matrix, backups, DR, rollback | Draft; drills pending |
| [ADR-0001](adr/0001-runtime-and-extension-boundaries.md) | Runtime extensibility | Accepted direction |
| [ADR-0002](adr/0002-ownership-and-deployment-topology.md) | Ownership and hosting | Accepted direction; hosting proposed |
| [ADR-0003](adr/0003-native-config-and-deployment.md) | Configuration/deployment semantics | Accepted direction |
| [RFC-0001](rfc/0001-execution-and-safety-gates.md) | Outstanding implementation decisions | Proposed |

| [04 — Repository structure proposal](04-repository-structure-proposal.md) | Current ZIP assessment and incremental target tree | Proposed |
| [05 — Release readiness](05-release-readiness.md) | Two-day critical path and existing quality gates | Proposed |

[Product baseline and capability docs](../../product/README.md) · [Current repository coding policy](../../development/CODING_POLICY.md) · [Quality gates](../../development/QUALITY_GATES.md).

## Progress

| Stage | Status |
|---|---|
| Product analysis / capability docs | 8/8 complete (business baseline) |
| Glossary | v0.3 available |
| SA deliverables | 4/4 draft groups prepared |
| Architecture review / acceptance | HLD direction accepted; RFC decisions and evidence pending |
| Detailed component design / contracts | Pending |
| State machines / migration / acceptance tests | Pending |
| Implementation | Not reassessed; no new code executed |

## Review checklist

- [ ] Approve P0/P1/P2 release scope (not change original FR priorities).
- [ ] Review diagrams, ownership and trust boundaries against live infra.
- [ ] Confirm actual monthly bills, Atlas tier, resource baseline and team availability.
- [ ] Resolve RFC decisions, especially config ownership, trust migration and durable execution.
- [ ] Verify licenses/security patches and run native E2E + backup/restore drill.
- [ ] Freeze SA, then detailed design and workstream contracts before coding production changes.

## Source basis and limitations

Read existing product docs: overview v0.2, Capabilities 01–02 (v0.2), 03, updated 04 (Live Preview), 05, 06–08 and Glossary v0.3. This pack consolidates the interim overview without modifying those business docs. Source snapshots checked: `fleet-manager(1).zip` (`go.mod`, `.env.example`, `compose.yaml`, `internal/app/wiring.go`, identity OpAMP callbacks and credential store), `core-backend(2).zip` (`package.json`, `.env.example`), `telemetry-agent(1).tar` (ADR-0005, Supervisor config and artifact pin). Source review is static; no builds, live deployment checks or benchmark runs. Official documentation links are included in relevant files. Architecture drivers, numerical budgets, risk ratings, P0 sequencing and candidate technology decisions are proposals, not claims of user approval or observed performance. No private credentials copied.

## Repository import checkpoint

Imported into Fleet local docs using `fleet-manager(2).zip`. See the structure proposal for current snapshot findings. The original SA research basis and estimates above are preserved; no new runtime verification was performed. Shared submodules were empty in the ZIP, so their accepted contract contents were not revalidated.

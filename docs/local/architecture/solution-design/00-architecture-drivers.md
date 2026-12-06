# Fleet Manager — Architecture Drivers & Constraints

> v0.1 · 2026-12-06 · Proposed SA baseline, pending review

## 1. Goal and scope

Deliver a complete OpenTelemetry-first fleet-management vertical slice for AR-IMMS (up to three managed hosts), while leaving explicit extension points for other runtimes. All eight product capabilities remain in scope of the product vision; they are not all release commitments.

| Driver | Architectural implication | Traceability |
|---|---|---|
| Manage agents without host login | Authenticated outbound control channel; native Supervisor | FI-FR01–08, AL-FR01–09 |
| Change telemetry safely | Native immutable revisions, validation, isolated composition | CM-FR01–10, CI-FR01–10 |
| Reduce repetitive configuration | Declarative catalogs and shared runtime contracts | CI-FR14–15 |
| Understand changes before delivery | Diff, target preview; isolated sample execution later | DM-FR03, CI-FR19–24 |
| Track changes reliably | Per-target execution and correlated evidence | DM-FR04–11 |
| Maintain standards | Dynamic selectors, compliance, controlled remediation | CP-FR01–09 |
| Recover visibility | Fresh health evidence, errors and recovery actions | TD-FR01–06, TD-FR13 |
| Accountability | Scoped authorization, audit, secret protection | GA-FR01–09 |

## 2. Constraints

| Constraint | Effect |
|---|---|
| Existing OVH VPS: 6 vCPU, 12 GB RAM, ~96 GB disk | Co-locate services for PoC; no HA claim; reserve capacity for monitoring and AI |
| MongoDB Atlas and Coolify already selected | Reuse persistence/deployment; actual plan, disk usage and invoices not reverified |
| Windows/Linux amd64 edge | Native interoperability tests on both OSes; pin distribution versions |
| Short review deadline (~1 week from planning context) | Prioritize a runnable slice; estimates are person-days, not promised delivery dates |
| Existing Go Fleet, NestJS Core and Go Agent | Incremental migration; no rewrite of functioning enrollment/revoke |
| Native-first, extensible by design | No universal config DSL, dynamic plugin framework or untested vendor-support claim |
| Security baseline | No plaintext public management; no raw secrets in config views/logs; least privilege |
| Engineering guardrails | Clean boundaries, English comments, ≤450 LOC per file, CI gates; source-of-truth docs |

## 3. Quality attributes and proposed gates

| Attribute | PoC acceptance target (not measured SLA) |
|---|---|
| Correctness | Duplicate delivery does not duplicate side effects; stale reports cannot finalize a newer generation |
| Availability | Collector continues with last known good config during Fleet outage, provided data plane/auth remain available; verify |
| Recovery | Failed apply exposed; local recovery + explicit Fleet rollback tested; infrastructure RPO/RTO in risk plan |
| Performance | 3 concurrent agents; 1 validation/preview job; initial limits and measurement protocol in cost plan |
| Observability | Control metrics/logs/traces available; unknown/stale clearly distinguished |
| Extensibility | OTel implementation passes contract tests; second runtime not required for PoC |
| Security | Revoked credentials rejected, protected config cannot be bypassed, audit recorded for privileged changes |

## 4. Scope priorities (proposed)

- **P0:** Existing enrollment/revoke, identity/observations, native config registry, small declarative catalog, single-agent then bounded multi-agent deployment, rollback, basic diagnostics and authorization/audit.
- **P1:** Rich editor, sample preview, detect-only policies, expanded catalogs, standalone OTel onboarding proof.
- **P2:** Automatic enforcement, production snapshot, advanced diagnostics, approval workflows, rolling/canary rollout, upgrades, other vendor adapters.

P0/P1/P2 are release sequencing proposals; original capability FR priorities are unchanged. Full product completion is not implied by P0.

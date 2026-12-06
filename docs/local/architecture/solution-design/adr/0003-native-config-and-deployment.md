# ADR-0003 — Native configuration and durable deployment intent

**Status:** Accepted product/design direction; persistence transaction and correlation contracts pending RFC-001.

**Problem:** Safe remote changes and reliable tracking across reconnects, failures and rollback.

| Alternative | Benefit | Cost |
|---|---|---|
| Push config immediately, track send status | Minimal implementation | No durable intent; false success and unsafe retries |
| Edge-only configuration management | Offline autonomy | Fleet cannot guarantee controlled changes or track desired state |
| Immutable native revisions + fenced assignments + per-target execution | Traceable and recoverable | Requires correlation and conflict handling |

**Decision:** Third alternative. Configuration Library owns immutable revisions; Catalog produces native changes; Deployment snapshots targets; reconciliation offers only current authorized intent. Supervisor applies native config. Rollback is new authorized intent with a higher generation. Cancel stops undispatched work, not already applied state.

**Consequences:** Persist separate reported/effective/desired/execution state; protocol hash distinct from revision/generation. Validate target trust before offer, reject stale reports, preserve unknown state where evidence insufficient. Deployment success needs matching applied evidence; health and telemetry remain distinct. Policy reuses this execution model, not a parallel writer.

**Traceability:** CM-FR04–10, DM-FR01–11, CP-FR03–09. [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/).

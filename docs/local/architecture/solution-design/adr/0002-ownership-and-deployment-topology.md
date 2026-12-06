# ADR-0002 — Ownership and deployment topology

**Status:** Accepted ownership direction; topology and hosting sizing proposed for review.

**Problem:** Avoid Core/Fleet overlap, duplicated runtime management and excessive infrastructure for a three-host PoC.

| Alternative | Benefit | Cost |
|---|---|---|
| Core owns all telemetry management | Fewer server boundaries | Business/technical coupling, weak standalone Fleet reuse |
| Separate services per capability | Independent scaling | Distributed consistency, deployment overhead and resource cost |
| Core BFF + Fleet modular monolith + native edge | Clear ownership and low operational overhead | Need explicit internal contracts and coordinated changes |

**Decision:** Third alternative. Core owns human IAM and asset/business association; Fleet owns technical identity, configuration and operations. Host Agent owns local prerequisites/protected bootstrap. Native Supervisor is the sole Collector executor in native mode. Reuse MongoDB Atlas and current container infrastructure; no additional broker or Kubernetes for PoC.

**Consequences:** Separate DB principals, explicit trust boundaries and ports. Existing Core-coupled enrollment model must migrate incrementally; do not delete working identity/outbox logic. Data plane separate from control operations but existing OTLP introspection introduces availability dependency. Single VPS is not HA. Verify behavior under outages.

**Traceability:** FI-FR01–08, AL-FR03–09, CM-FR08–09, GA-FR01–04. Agent ADR-0005 and Fleet source snapshot. [OTel management](https://opentelemetry.io/docs/collector/management/).

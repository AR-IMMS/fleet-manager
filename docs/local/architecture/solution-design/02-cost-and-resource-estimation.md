# Cost & Resource Estimation

> v0.1 · Planning envelope, not benchmark or vendor quote. USD/month unless noted.

## 1. Cost model

| Item | Existing / proposed | Monthly estimate |
|---|---|---:|
| OVH VPS | Existing 6 vCPU / 12 GB | Actual invoice V (not provided) |
| MongoDB Atlas | Existing; tier not confirmed | Actual invoice M; $0 only if eligible free tier and within limits |
| Restate | Existing self-hosted direction | $0 incremental license assuming deployed version permits internal use; compute included in VPS |
| OTel / Go / chi | Reuse | $0 expected runtime license; preserve notices |
| UI libraries / Grafana stack | Reuse community-compatible versions | $0 assumed; license/SBOM review before release |
| Off-host encrypted backup | Required; choose existing storage or low-cost provider | $0–5 planning allowance |
| Egress/domain/CI | Existing quotas unknown | $0–5 incremental allowance, exclude overages |
| New vendor APIs, paid plugins | Deferred | $0 in baseline |

**Estimated incremental infrastructure budget: $0–10/month**, conditional on existing capacity, Atlas tier and quotas. Total = V + M + existing ancillary bills + actual incremental spend. No new server assumed. AI API usage, full observability retention and production HA excluded from Fleet budget. Obtain actual invoices and backup-provider quote before approval. Restate server is source-available under BSL according to vendor; confirm exact pinned release and permitted use, not blanket OSS claim. Grafana/Loki/Tempo license obligations and any custom snapshot dependency must be checked against pinned artifacts.

## 2. VPS memory/CPU envelope

Initial simultaneous RAM budgets (GiB, not measured usage); adjust after peak-load test.

| Workload | RAM budget | CPU planning share (vCPU) |
|---|---:|---:|
| Ubuntu, Docker, Coolify, proxy | 1.5 | 0.5 |
| Core + Web | 0.9 | 0.5 |
| Fleet | 0.5 | 0.5 |
| Shared Restate | 1.0 | 0.5 |
| OTLP ingress/gateway | 0.6 | 0.5 |
| Prometheus/Grafana/log/trace stack | 3.0 | 1.5 |
| Analytics/AI services reserve | 2.0 | 1.0 |
| One isolated validation/preview worker | 0.5 | 0.5 |
| Headroom | 2.0 | 0.5 |
| **Total** | **12.0** | **6.0** |

Shares are planning envelopes, not guaranteed reservations or tested limits. Host may report less usable memory. Disable optional preview first if headroom is insufficient; do not rely on swap as normal capacity. AI workload exceeding reserve requires separate sizing or remote execution. Edge per host initial target: Agent+Supervisor+Collector 0.25–0.75 GiB RAM, ≤0.5 vCPU average for basic collection; measure actual distro and integrations. Heavy log workloads excluded.

## 3. Storage and network

| Data | Illustrative assumptions | Size |
|---|---|---:|
| Fleet observations | 3 agents × 1 report/min × 30 d × 2 KiB if retained verbatim | ~253 MiB raw; **do not retain all reports** |
| Latest observation | 3 × 32 KiB | ~96 KiB raw |
| Config revisions | 100 × 64 KiB | ~6.25 MiB raw |
| Audit + execution events | 100/day × 30 d × 2 KiB | ~5.9 MiB raw |
| Control network | 3 × 1 report/min × 2 KiB × 30 d | ~253 MiB/month payload, plus TLS and config transfers |
| Telemetry example | 3 hosts × 10 KiB/s × 86400 s/day × 7 d | ~17.3 GiB raw ingress; storage depends on compression/indexing |

Report sizes and rates are illustrative; store latest observation plus meaningful transitions, cap revisions, diagnostic samples and retention; account for indexes, encryption and backups. Proposed local disk planning: OS/images 20 GiB, Restate/app logs 8 GiB, observability volumes 40 GiB, staging 8 GiB, free headroom remainder (~20 GiB if 96 GiB usable; verify `df`). Keep backups off VPS. No default persistent raw preview snapshots. Measure actual ingestion and retention before enabling additional telemetry sources.

## 4. Implementation effort

| Work package | Estimated person-days | Scope |
|---|---:|---|
| Identity + observation compatibility | 1–2 | Preserve enrollment, stable resource migration and reporting |
| Native registry/handler/toolkit | 2–3 | Revision, diff, native validation |
| Small catalog + composition | 1–2 | One receiver, one processor, protected rules |
| Assignment + deployment + rollback | 2–3 | Bounded execution, offline and correlation |
| Edge E2E / migration | 1–2 | Windows/Linux, negative paths |
| Governance + basic diagnostics | 1–2 | Authorization, audit, evidence |
| UI integration + release/restore drill | 2–3 | Thin usable vertical slice |
| **P0 total** | **10–17 person-days** | Rough engineering estimate, not elapsed days |

Parallel AI coding may reduce elapsed time but review, contracts, integration and security remain serial gates. Full P1/P2 not estimated until spikes complete. Given the review deadline, reduce scope rather than skip native E2E, auth or rollback; reserve 20–30% schedule contingency outside estimates.

## 5. Measurement and scale trigger

Run 3-agent steady load and reconnect burst, concurrent config deploy, 1 validation job, then failure/rollback. Capture RSS, CPU, disk growth, report latency, queue depth, Mongo query/operation rate and telemetry gaps. Proposed alert thresholds: memory >80% sustained, disk >75%, growing queues or repeated export failures. Do not add nodes/brokers without measured bottleneck. Confirm Atlas plan, backup availability, actual usage and bills during architecture review.

References: [Restate pricing](https://restate.dev/pricing), [Restate licensing description](https://restate.dev/), [Atlas backup options](https://www.mongodb.com/docs/atlas/backup-restore-cluster/), [Atlas additional services](https://www.mongodb.com/docs/atlas/billing/additional-services/).

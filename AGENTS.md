# AI Agent Guide — AR-IMMS Fleet Management Server

This repository is the separate Go **Fleet Management Server**. Its scope includes fleet enrollment and credentials, desired Collector configuration, Stack Builder revisions/validation, durable publications, authenticated OpAMP sessions, observations, rollout waves/policies, day-2 operations, OTLP credential rotation, desired-package lookup, and centralized `fleet.audit.>` events. Always keep code and documentation synchronized and verify both against tests.

## Source of truth

0. **Mandatory Policy:** Read [AI Coding Policy](docs/shared/engineering/AI_CODING_POLICY.md) before making any changes. Code and documentation (`docs/shared/` contracts/guides/runbooks and `docs/local/`) are **dual sources of truth** and must always be updated together.
1. [Shared Fleet contract index](docs/shared/contracts/fleet-management/README.md) and [accepted architecture summary](docs/shared/architecture/fleet-management/overview.md).
2. C01 enrollment/identity, C02 configuration, C03 observations, C04 OpAMP integration in that index. Keep **ACCEPTED** ownership separate from **PROPOSED/OPEN** wire details.
3. [Local system overview](docs/local/architecture/system-overview.md), [clean architecture](docs/local/architecture/clean-architecture.md), [coding policy](docs/local/development/CODING_POLICY.md), and [quality gates](docs/local/development/QUALITY_GATES.md).
4. Upstream [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/) and pinned Supervisor behavior for protocol work.

If older shared pages disagree with C01–C04 or the accepted Fleet overview, use the latter and flag the conflict for shared-docs owners. Do not silently change the submodule or treat draft examples as approved APIs.

## Ownership

- **Core (NestJS):** IAM, Node/Asset authority, business authorization and audit; sends authorized typed monitoring intent.
- **Fleet (this service):** invitation/registration and credential authority, desired Collector policy and revision, durable publication, authenticated sessions, observations/freshness, and execution audit.
- **Official OpAMP Supervisor:** sole Collector lifecycle and configuration executor in Fleet-managed native mode.
- **Telemetry Agent:** stable installation identity, protected local credentials, Supervisor provisioning, host evidence, local inventory/health, managed OS exporters, CLI, and existing Core-authorized Operations.

## Non-negotiables

- Keep domain/application independent of OpAMP protobuf, HTTP, framework, and storage packages. Put protocol and persistence behind adapters and ports.
- Authenticate before binding `instance_uid` to `agent_id`; `host_id` is evidence, not identity proof. Fail closed on uncertain authorization and revocation.
- Persist desired state and publication/hash correlation before delivery. Distinguish desired, published, reported applied, effective, Collector ready, and OTLP delivered.
- Preserve reconnect, cancellation, concurrency safety, bounded work, and secret redaction. Never infer application from a send or from a stale hash.
- Keep Core and Fleet persistence separate. Do not implement Supervisor behavior or a second native-mode Collector owner.
- Implement only reviewed contract details. Record unresolved wire/security decisions in the shared contract proposal and seek owner review before coupling code to them.
- Make small, tested changes with failure paths and update relevant documentation.
- **Docs-with-code rule:** Never let code and documentation drift. Update affected OpenAPI specs, gRPC, NATS, and OpAMP contracts, runbooks, and `docs/local/` specs in the same task (or paired `shared-docs` PR) whenever APIs, schemas, env vars, or behavior change.

## Release guardrails

- Preserve Windows/Linux tests, real Supervisor and MongoDB integration, and the aggregate `quality-gate`. Never bypass vulnerability findings or required checks.
- Publish only the tested image from reviewed `dev`/`main` commits; Infra owns deployment, secrets and release manifests.
- Keep shared submodules unchanged for Fleet-only release work. Follow the [CI/CD hardening plan](docs/local/plans/fleet-ci-cd-hardening.md).

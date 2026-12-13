# AR-IMMS Fleet Management Server

Go service for AR-IMMS fleet management. The accepted target architecture gives Fleet authority over installation registration and credentials, desired Collector configuration, revisions and publications, authenticated OpAMP sessions, observed outcomes, and fleet execution audit. **The V2 control plane is implemented across identity/enrollment, runtime capability inspection, configuration revisions & composer, rollout/policies/deployments, and operations (snapshot capture, isolated processor preview, diagnostics, and verified restarts).**

## System boundary

| Component | Owns |
|---|---|
| Core Backend | IAM, Node/Asset binding, business authorization and audit; authorized monitoring intent |
| Fleet Management Server | Fleet credentials, desired policy and durable publications, sessions, observations and execution audit |
| Telemetry Agent | Stable installation UUID, protected credentials, host evidence, local inventory/health, OS exporters and Supervisor provisioning |
| Official OpAMP Supervisor | Collector process and configuration execution in Fleet-managed native mode |
| OTel Collector | Telemetry collection and OTLP export |

Fleet receives authorized management requests from Core over the private mTLS gRPC server (`FleetService`, `AgentRuntimeService`, `ConfigurationService`, `RolloutService`, and `OperationsService`), Agent enrollment exchange/recovery and OTLP credential introspection over HTTPS, and native OpAMP traffic from the official Supervisor over WSS.

## Current implementation

The code provides runtime configuration and lifecycle wiring, an HTTP listener (health/readiness, Agent enrollment exchange/recovery, OTLP credential introspection, and optional embedded OpenAPI/Swagger UI), a private mTLS gRPC server (`127.0.0.1:18083` by default), MongoDB persistence with transaction support, NATS JetStream event publishing/consumers and deployment workers, and a native OpAMP WebSocket/WSS server (`127.0.0.1:4320`, `/v1/opamp` by default). See the [implementation roadmap](docs/shared/integration/fleet-management/implementation-roadmap.md) for target checkpoints and decision gates.

## API documentation for local UAT

Fleet serves an embedded OpenAPI document and Swagger UI only when
`FLEET_API_DOCS_ENABLED=true` is set in its environment before startup:

- OpenAPI document: `GET /openapi.yaml`
- Interactive Swagger UI: `GET /docs/`

For local HTTP development, set `FLEET_API_DOCS_ENABLED=true` in the Fleet
environment before restarting. Open `http://127.0.0.1:8081/docs/` with the
default listener, or `http://127.0.0.1:18081/docs/` with `compose.yaml` (set
the variable in the shell or the Compose `.env` file). Do not expose the docs
listener publicly; when Fleet is reachable beyond loopback, use configured TLS
and restrict access through the deployment network policy. Swagger UI does
not bypass the API's Core client-certificate checks or Agent invitation/recovery
proof.

Swagger lists the enrollment operations for reference, but Fleet only mounts
them when `FLEET_ENROLLMENT_ENABLED=true` has also been configured with all
required security settings; otherwise those paths are unavailable. The
displayed schemas describe this implementation and are marked provisional;
they are not final cross-repository contracts. Use Core's
existing Swagger UI at `http://localhost:<core-port>/api/docs` for the
human-authorized invitation and Core binding synchronization endpoints.

## Repository structure

The [OpAMP server design](docs/local/architecture/opamp-server.md) describes the tested WS/WSS listener component and callback adapter. Runtime activation is configuration-gated; hosted Supervisor/Mongo tests exercise authenticated OpAMP startup, UID binding and shutdown.

| Path | Responsibility |
|---|---|
| `internal/app` | Composition root, application lifecycle, HTTP route wiring, gRPC/OpAMP/NATS runtime wiring, and config façade |
| `internal/contexts/identity` | Invitation/enrollment, credential verification, OpAMP session registry/callbacks, HTTP enrollment & OTLP introspection, and `FleetService` / `AgentRuntimeService` gRPC adapters |
| `internal/contexts/configuration` | Immutable OTel YAML revisions, Secret/Path guards, `otelcol` validation, component catalog/templates/composer, and `ConfigurationService` gRPC adapter |
| `internal/contexts/rollout` | Single-agent assignments, bulk deployments, exact-match policies, drift reconciliation, NATS deployment workers, and `RolloutService` gRPC adapter |
| `internal/contexts/operations` | Bounded telemetry snapshot capture, isolated processor preview, diagnostics/redaction, verified restarts, and `OperationsService` gRPC adapter |
| `internal/platform/*` | Config/env loading, HTTP/gRPC server infrastructure, embedded OpenAPI docs, logging, MongoDB, and NATS JetStream adapters |
| `internal/shared` | Cross-context correlation IDs and structured branch errors |

Domain and application dependencies point inward. Contexts remain isolated and communicate through consumer-owned ports wired by `app`. `platform` and `shared` do not depend on application contexts or `app`. Depguard enforces these import boundaries in `.golangci.yml`; see the [development guide](docs/local/development/DEVELOPMENT.md) before adding packages.

## Read first

1. [Shared Fleet contract index](docs/shared/contracts/fleet-management/README.md) and [accepted architecture overview](docs/shared/architecture/fleet-management/overview.md) — cross-system source of truth.
2. [Local system overview](docs/local/architecture/system-overview.md) and [flows](docs/local/architecture/flows.md) — this repository's interpretation and implementation status.
3. [Clean architecture](docs/local/architecture/clean-architecture.md), [development guide](docs/local/development/DEVELOPMENT.md), [coding policy](docs/local/development/CODING_POLICY.md), and [quality gates](docs/local/development/QUALITY_GATES.md).

## Verify the baseline

```bash
lefthook install
golangci-lint run ./...
go vet ./...
go test -race ./...
go build ./...
go mod tidy -diff
```

The official [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/) governs protocol semantics. The shared C01–C04 contracts govern accepted AR-IMMS ownership; their proposed wire examples are not approved endpoints.

## CI and release

Run `make ci` for local checks (PowerShell 7 and Docker required), `make test-integration` for local integration, and `make scan-image` for production image scanning. The hosted aggregate `quality-gate` includes Windows/Linux tests and pinned Supervisor/Mongo acceptance. Release publishes the same tested image to GHCR, with its digest recorded for Infra. See [quality gates](docs/local/development/QUALITY_GATES.md) and [release hardening plan](docs/local/plans/fleet-ci-cd-hardening.md).

## Local Docker Compose

The base Compose service uses HTTPS on `127.0.0.1:18081` with the local
certificate in `certs/fleet-server.crt`. It joins the external `imms-shared`
network and uses the existing `mongodb` service; start Core's MongoDB service
before Fleet. The base configuration serves health endpoints only and leaves
Agent enrollment and OpAMP disabled.

```bash
docker compose up --build -d fleet-manager
docker compose ps
```

Check readiness at `https://127.0.0.1:18081/health/ready` (the local server
certificate is self-signed). Follow logs with `docker compose logs -f
fleet-manager`.

For the local Core integration, first generate Core's local mTLS files using
the instructions in Core's README and set a private base64-encoded 32-byte
`FLEET_ENROLLMENT_ENCRYPTION_KEY` in this repository's ignored `.env.local`.
Then enable invitation routes and the TLS OpAMP listener with the integration
overlay:

```bash
docker compose -f compose.yaml -f compose.core-integration.yaml up --build -d fleet-manager
```

The integration overlay trusts Core's client CA and publishes OpAMP at
`127.0.0.1:18082`. Stop this service with `docker compose down`.

### Binding identity (`enrollment_id` on `FleetService`)

`FleetService.GetAgent` and `FleetService.GetActiveAgentByNode` return `AgentView`
containing `agent_id`, `trust_status` (`ACTIVE`, `REVOKED`, `UNKNOWN`), optional
`node_id`, and optional `enrollment_id` (UUIDv4, which serves as the Fleet binding
identity for that enrollment generation; `RevokeAgent` fences on `(agent_id, enrollment_id)`).
The legacy internal REST installation lookup routes have been removed in favor of
the mTLS gRPC `FleetService` contract.

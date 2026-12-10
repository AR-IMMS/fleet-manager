# `fleet-sim` — Server-Driven Simulated Fleet Harness

`fleet-sim` simulates `N` concurrent AR-IMMS Telemetry Agents at the OpAMP WebSocket and OTLP/HTTP layers using standard production enrollment, revision authoring, and bulk deployment APIs (Zero-Backdoor).

## Server-Driven Design

Simulated goroutines start `UNASSIGNED` (`effectiveConfig = nil`) and **never** load local Collector files directly as active config. When `--bootstrap-config <path>` is passed, the `fleet-sim` CLI uploads that YAML to Core REST (`POST /api/v1/fleet/revisions`) and triggers a Bulk Deployment (`POST /api/v1/fleet/deployments`), so every `$REMOTE_CONFIG` arrives through the real Fleet Control Plane (Restate + OpAMP).

```mermaid
sequenceDiagram
  autonumber
  actor CLI as fleet-sim CLI
  participant Sim as SimulatedAgent (N goroutines)
  participant Core as Core Backend (REST)
  participant Fleet as Fleet Manager (OpAMP + Restate)
  participant Sink as Local Disk & OTLP Ingress

  Note over CLI,Fleet: Pha 1 — Enroll & Kết nối OpAMP WSS
  CLI->>Core: POST /api/v1/fleet/invitations (N lần)
  Core-->>CLI: invitation_id + one-time token
  CLI->>Fleet: Exchange enrollment token
  Fleet-->>CLI: agent_id + mTLS cert
  CLI->>Sim: Spawn N goroutines (kèm callback OnRemoteConfigApplied)
  Sim->>Fleet: Mở phiên OpAMP WSS (AgentDescription + AvailableComponents)
  Fleet-->>Sim: Connected (trạng thái ban đầu: UNASSIGNED)

  Note over CLI,Sink: Pha 2 — Server-Driven Bootstrap & Hội tụ EFFECTIVE
  CLI->>CLI: Đợi N goroutines Connected (timeout 10s)
  CLI->>Core: POST /api/v1/fleet/revisions (raw_yaml)
  Core->>Fleet: Validate (SecretGuard + ar-imms-otelcol) & lưu Revision
  Core-->>CLI: revision_id (SHA-256)
  CLI->>Core: POST /api/v1/fleet/deployments (Idempotency-Key, revision_id, agent_ids)
  Core->>Fleet: Trigger BulkDeploy -> Restate Workflow
  Fleet->>Sim: Push $REMOTE_CONFIG qua OpAMP WSS
  Sim->>Fleet: Báo APPLYING -> UpdateEffectiveConfig + APPLIED
  Fleet->>Fleet: Khớp effective_hash == desired_hash -> Chốt EFFECTIVE

  par Pha 3 — Quan sát & Kích hoạt Data Plane
    Sim->>Sink: Ghi atomic <dir>/<host.name>/config.yaml (cập nhật cả khi Rollback)
  and
    Sim->>Sink: OTLPEmitter đọc host_metrics & bắn metric -> OTLP Ingress
  end
```

## Sample Collector Config (`ar-imms-otelcol 0.1.0`)

[`configs/host-metrics-default.yaml`](configs/host-metrics-default.yaml) is an authentic OpenTelemetry Collector configuration compiled into `ar-imms-otelcol 0.1.0`:
- `extensions`: `health_check` (`127.0.0.1:13133`), `bearertokenauth/otlp` (`${env:AR_IMMS_OTLP_TOKEN_FILE}`)
- `receivers`: `host_metrics` (`collection_interval: 15s`, `cpu`, `disk`, `filesystem`, `load`, `memory`, `network`, `paging`)
- `processors`: `memory_limiter`, `batch`
- `exporters`: `otlp_http/gateway` (`${env:OTEL_GATEWAY_ENDPOINT}`, `encoding: json`, `compression: none`, `tls.ca_file: ${env:AR_IMMS_OTLP_CA_FILE}`)

## Usage Example

```powershell
go run ./cmd/fleet-sim `
  --count 5 `
  --bootstrap-mode core `
  --core-url http://127.0.0.1:18080 `
  --core-token $env:FLEET_SIM_CORE_TOKEN `
  --fleet-http-url https://127.0.0.1:28081 `
  --opamp-url-override wss://127.0.0.1:28082/v1/opamp `
  --insecure-tls `
  --otlp-endpoint http://127.0.0.1:14319/v1/metrics `
  --bootstrap-config cmd/fleet-sim/configs/host-metrics-default.yaml `
  --config-dump-dir ./tmp-sim-configs `
  --cleanup-on-exit
```

## Inspecting Active Configs (End-User & Operator)

- **Server-side:** Call `GET /api/v1/fleet/agents/:agentId/assignment` to confirm `state: "EFFECTIVE"` and inspect `effective_config_hash` / `desired_revision_id`, then fetch the YAML via `GET /api/v1/fleet/revisions/:revisionId` (`raw_yaml`).
- **Local disk (with `--config-dump-dir <dir>`):** Read `<dir>/<host.name>/config.yaml`; every `$REMOTE_CONFIG` apply or rollback atomically updates the file, and `--cleanup-on-exit` removes `<dir>` on shutdown.

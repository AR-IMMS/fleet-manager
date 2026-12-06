# Capability 07 — Troubleshooting & Diagnostics

> **Status:** Product capability analysis — discussed, working baseline, 2026-12-06.
> **Primary actor:** DevOps Engineer (Operator); authorized support personnel.
> **Related:** [Glossary](00-fleet-glossary.md) · [Fleet Inventory](01-fleet-inventory.md) · [Agent Lifecycle](02-agent-lifecycle-management.md) · [Configuration Management](03-configuration-management.md) · [Component & Integration Management](04-component-and-integration-management.md) · [Deployment Management](05-deployment-management.md) · [Governance & Audit](08-governance-and-audit.md).

Troubleshooting & Diagnostics giúp Operator phát hiện, điều tra và khôi phục các vấn đề của Agent và telemetry pipeline mà không cần truy cập trực tiếp từng host cho mọi sự cố. Không đồng nhất với AI RCA của toàn bộ Data Center.

**Scope:** OpenTelemetry-first, extensible by design. Các diagnostics operations phụ thuộc runtime, client và evidence thực tế; không coi OpAMP mặc định hỗ trợ mọi operation. Tài liệu dừng ở business requirements, chưa freeze interfaces, component boundaries, storage hoặc protocol extension.

## 1. User Problem

| ID | Problem | Impact |
|---|---|---|
| TD-P01 | Agent mất kết nối, không rõ network hay process | Khó chọn cách khôi phục |
| TD-P02 | Agent vẫn connected nhưng telemetry không đến backend | Mất monitoring coverage dù control plane hoạt động |
| TD-P03 | Deployment thất bại, không biết config lỗi ở đâu | Khó sửa hoặc rollback |
| TD-P04 | Agent dùng quá nhiều CPU/RAM hoặc queue bị đầy | Overhead lên workload, nguy cơ mất dữ liệu |
| TD-P05 | Integration lỗi endpoint, credential hoặc dependency | Không nhận được telemetry cần thiết |
| TD-P06 | Thiếu dữ liệu chẩn đoán từ host | Phải SSH/RDP thủ công |
| TD-P07 | Đã sửa lỗi nhưng không biết có phục hồi thực sự không | Đóng sự cố quá sớm |
| TD-P08 | Diagnostics có thể chứa secret hoặc telemetry nhạy cảm | Rủi ro dữ liệu và quyền truy cập |

**Product outcome:** Operator có thể thu thập evidence, xác định phạm vi lỗi, chọn recovery action được phép và kiểm tra kết quả; luôn thấy giới hạn của evidence thay vì kết luận thiếu căn cứ.

## 2. User Stories

ID TD-US và TD-FR được chuẩn hóa mới trong tài liệu này dựa trên các tính năng đã thảo luận; không phải requirement IDs từng được freeze.

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| TD-US01 | Xem health, connectivity và freshness riêng biệt | Visibility | P01, P02 |
| TD-US02 | Xem lỗi configuration và deployment gần đây | Investigation | P03 |
| TD-US03 | Xác định component/pipeline nào có dấu hiệu lỗi | Localization | P02, P05 |
| TD-US04 | Xem Agent self-monitoring metrics | Resource awareness | P04 |
| TD-US05 | Inspect effective configuration và runtime details | Evidence | P03, P05 |
| TD-US06 | Yêu cầu diagnostics từ xa theo capability thực tế | Reduce host access | P06 |
| TD-US07 | Thu thập support bundle được bảo vệ | Support evidence | P06, P08 |
| TD-US08 | Thực hiện recovery action phù hợp | Recovery | P01, P03, P05 |
| TD-US09 | Xác minh Agent và telemetry phục hồi | Verification | P07 |
| TD-US10 | Kiểm tra sample telemetry tại capture point khi được phép | Pipeline investigation | P02, P05, P08 |

## 3. User Workflow

```mermaid
flowchart TD
    A[Agent issue detected] --> B[Inspect health and freshness]
    B --> C[Inspect pipeline and telemetry evidence]
    C --> D[Review config and deployment history]
    D --> E{Enough evidence?}
    E -->|No| F[Request supported diagnostics if authorized]
    F --> G[Inspect results or unavailable reason]
    G --> H[Assess likely cause and confidence]
    E -->|Yes| H
    H --> I[Choose recovery action]
    I --> J[Execute via owning capability]
    J --> K[Verify recovery using fresh evidence]
    K --> L{Recovered?}
    L -->|Yes| M[Record outcome]
    L -->|No| D
```

### 3.1. Agent Health Overview

Ví dụ Operator mở Agent Details của `workstation-01`:

| Dimension | Illustrative status | Evidence needed |
|---|---|---|
| Fleet connection | Connected | Authenticated session/liveness |
| Supervisor | Running | Runtime/process report nếu được cung cấp |
| OTel Collector | Running | Runtime health report |
| Configuration | Applied | Correlated configuration status |
| Telemetry delivery | Errors detected | Export failures hoặc backend evidence |
| Redis integration | Connection refused | Error evidence gắn với receiver/instance |
| Hostmetrics | Healthy | Component health hoặc telemetry evidence thích hợp |

Các giá trị trên là dữ liệu giả lập, không phải report thật. UI cần source, timestamp, freshness và trạng thái unknown/unsupported khi không có bằng chứng. Connected không đồng nghĩa healthy; applied không đồng nghĩa collecting/exporting.

### 3.2. Pipeline Diagnostics

Tái sử dụng Pipeline Graph của Capability 03 để hiển thị trạng thái từng component khi có evidence, không suy luận health chỉ từ YAML wiring.

```mermaid
flowchart LR
    H[Hostmetrics] --> M[Memory limiter]
    D[Docker receiver] --> M
    R[Redis receiver: connection error] --> M
    M --> B[Batch]
    B --> E[OTLP exporter: export failures]
    E --> G[Gateway]
```

Operator có thể mở component lỗi để xem diagnostic message, thời điểm, configuration reference, metrics liên quan và gợi ý kiểm tra. Ví dụ Redis connection refused yêu cầu kiểm tra endpoint/dependency; exporter error yêu cầu kiểm tra gateway connectivity/authentication. Những dấu hiệu này không tự chứng minh root cause.

### 3.3. Agent Self-Monitoring

| Signal / metric | Business purpose |
|---|---|
| Agent/runtime CPU, RAM | Đánh giá overhead |
| Accepted / refused telemetry | Lượng dữ liệu được tiếp nhận hoặc bị từ chối |
| Export failures | Phát hiện lỗi delivery |
| Export queue utilization | Phát hiện backlog |
| Process uptime / restart evidence | Điều tra runtime instability |
| Data throughput | Đánh giá khả năng xử lý |

Sử dụng internal telemetry khi runtime hỗ trợ. Tận dụng Observability Platform để lưu và truy vấn time series; Fleet không phải TSDB. Tên metric, cardinality và coverage phụ thuộc runtime/version và cần xác minh sau.

### 3.4. Remote Diagnostics

| Operation | Expected evidence |
|---|---|
| Inspect configuration | Effective config đã được phép hiển thị |
| Collect Agent logs | Log phục vụ debug, giới hạn thời gian/kích thước |
| Inspect runtime | Version, process, dependencies nếu hỗ trợ |
| Check connectivity | Kết quả kiểm tra endpoint được phép |
| Validate configuration | Validation diagnostics phù hợp revision/runtime |
| Collect support bundle | Tổng hợp evidence đã được xử lý dữ liệu nhạy cảm |
| Inspect telemetry snapshot | Mẫu telemetry tại capture point được authorize |

Operator phải biết operation supported/unsupported, trạng thái request, lỗi, timeout và freshness của kết quả. Agent offline không bảo đảm thu thập được evidence mới; Fleet có thể hiển thị kết quả cũ nếu ghi rõ thời điểm.

Ví dụ nội dung support bundle (illustrative):

```text
diagnostics-agent-001.zip
├── runtime-info.json
├── health-report.json
├── effective-config.yaml
├── collector.log
├── supervisor.log
└── dependency-status.json
```

Support bundle không mặc định chứa mọi file hoặc giá trị secret. Chỉ thu thập dữ liệu cần thiết, trong phạm vi và thời gian được cấp quyền. Không cung cấp arbitrary remote shell.

### 3.5. Snapshot and Live Preview boundary

| Use case | Owning capability | Purpose |
|---|---|---|
| Edit draft processor, run sample before/after | 04 | Live Configuration Preview trước deploy |
| Inspect sample from active pipeline | 07 | Điều tra dữ liệu thực tế tại capture point |
| Deliver changes to production | 05 | Configuration deployment |

Capability 07 có thể tái sử dụng Snapshot Provider của Capability 04, nếu capture point và runtime/client thực sự hỗ trợ. Snapshot là sample, không phải toàn bộ traffic hoặc continuous stream. Không tự ý sửa production pipeline để lấy mẫu; provisioning capture capability là thay đổi riêng cần authorize/deploy. Missing/stale sample không chứng minh zero traffic. Redaction, access control và retention áp dụng cho mọi snapshot.

### 3.6. Recovery Actions

| Action | Owning capability |
|---|---|
| Edit configuration | 03 — Configuration Management |
| Fix integration/processor | 04 — Component & Integration Management |
| Retry or rollback deployment | 05 — Deployment Management |
| Recover enrollment | 02 — Agent Lifecycle Management |
| Restart runtime if supported and authorized | 02 — Agent Lifecycle Management |
| Review policy-related drift/conflict | 06 — Configuration Policies |

Troubleshooting cung cấp evidence và điều hướng action, không tạo execution engine riêng hoặc tự động cấp quyền recovery.

## 4. Functional Requirements

| ID | Requirement | Proposed product priority | Story |
|---|---|---|---|
| TD-FR01 | Agent health, connectivity, freshness details | Must have | US01 |
| TD-FR02 | Configuration and deployment failure details | Must have | US02 |
| TD-FR03 | Effective configuration inspection | Must have | US05 |
| TD-FR04 | Agent self-monitoring evidence view | Must have | US04 |
| TD-FR05 | Authorized recovery actions via owning capabilities | Must have | US08 |
| TD-FR06 | Verify recovery using fresh evidence and expose unknown | Must have | US09 |
| TD-FR07 | Component-level pipeline diagnostics | Should have | US03 |
| TD-FR08 | Remote runtime/dependency inspection | Should have | US05, US06 |
| TD-FR09 | Remote log collection | Advanced | US06 |
| TD-FR10 | Scoped connectivity checks | Advanced | US06 |
| TD-FR11 | Support bundle collection and access | Advanced | US07 |
| TD-FR12 | On-demand telemetry snapshot inspection | Advanced | US10 |
| TD-FR13 | Capability-aware availability and diagnostic request status | Must have for offered operations | US06, US07, US10 |
| TD-FR14 | Automated diagnostic suggestions and pattern detection | Future | US03, US09 |
| TD-FR15 | Policy-based automated recovery | Future | US08 |

Priority được đề xuất khi chuẩn hóa từ ba phase đã thảo luận, không phải release commitment. Sensitive data protection và audit là bắt buộc cho mọi diagnostic operation đã cung cấp (Capability 08).

### 4.1. Business rules

- Evidence phải gắn đúng Agent, runtime/component scope và thời điểm; không dùng stale result như current health.
- Không suy diễn telemetry delivery từ connectivity hoặc configuration applied status.
- Runtime/component unsupported khác Unknown; không hiển thị operation không có khả năng thực hiện như available.
- Diagnostic requests phải được authorize, giới hạn thời gian, payload, tài nguyên và phạm vi truy cập; không chạy arbitrary commands hoặc probe endpoint tùy ý.
- Redact secret và dữ liệu nhạy cảm trước khi chuyển/hiển thị nếu có thể; không thu thập nội dung không thể bảo vệ an toàn.
- Diagnostic output không mặc định được lưu vô thời hạn, log raw hay export ra ngoài; cần retention/access rule ở Governance.
- Recovery action cần authorization riêng; diagnostics access không tự cấp quyền deploy/restart/revoke.
- Xác minh recovery bằng evidence phù hợp với lỗi ban đầu; local process restart không tự chứng minh telemetry đã phục hồi.

## 5. System boundaries — business responsibility only

| Boundary | Responsibility |
|---|---|
| Fleet Inventory / Observation | Cung cấp management observations và evidence freshness |
| Configuration / Catalog | Cung cấp config, graph projection và component context |
| Deployment / Lifecycle | Thực thi authorized recovery operation |
| Observability Platform | Lưu và phục vụ internal telemetry metrics/logs/traces |
| Runtime/Edge | Cung cấp native health, diagnostics, snapshots theo khả năng |
| Governance | Kiểm soát quyền, redaction, retention và audit |

Không chốt diagnostic transport, artifact storage, schema, process isolation hay remote operations framework tại giai đoạn này.

### 5.1. Fleet Troubleshooting vs AR-IMMS AI RCA

| Dimension | Fleet Troubleshooting | AR-IMMS AI RCA |
|---|---|---|
| Subject | Agent và telemetry pipeline | Data Center infrastructure/workloads |
| Example | Redis receiver không kết nối được | Redis quá tải khiến application timeout |
| Evidence | Health reports, internal telemetry, config, diagnostics | Infrastructure metrics, logs, traces, alerts |
| Goal | Khôi phục monitoring | Điều tra nguyên nhân sự cố hạ tầng |
| Owner | Fleet Manager | Analytics & AI Platform |

Hai hệ thống bổ trợ nhau: pipeline failure có thể làm RCA thiếu evidence. Fleet có thể cung cấp coverage/quality evidence cho downstream consumer; không kết luận rằng thiếu telemetry nghĩa là workload healthy.

## 6. Acceptance scenarios (proposed)

| ID | Given / When | Expected business outcome |
|---|---|---|
| TD-AC01 | Agent connected nhưng exporter lỗi | UI hiển thị connectivity và telemetry delivery độc lập |
| TD-AC02 | Configuration deployment failed | Operator truy được revision và failure evidence nếu có |
| TD-AC03 | Runtime không report component health | Graph vẫn có wiring; health hiển thị Unknown hoặc Unsupported phù hợp |
| TD-AC04 | Agent mất kết nối | Evidence cũ có freshness; request mới không giả vờ thành công |
| TD-AC05 | Caller yêu cầu diagnostic không được cấp quyền | Không thực thi, audit phù hợp |
| TD-AC06 | Support output có token/password | Không lộ giá trị nhạy cảm qua UI/log/download |
| TD-AC07 | Snapshot không có dữ liệu mới | Hiển thị missing/stale; không kết luận zero traffic |
| TD-AC08 | Operator rollback sau deployment failure | Dùng Deployment Management, giữ lịch sử và verify kết quả |
| TD-AC09 | Runtime restart thành công nhưng telemetry vẫn lỗi | Recovery chưa được xác minh hoàn toàn |
| TD-AC10 | Diagnostic request vượt giới hạn hoặc không được hỗ trợ | Kết quả rõ ràng; không làm suy giảm production pipeline ngoài scope |

## 7. Scope and open questions

| Proposed phase | Scope |
|---|---|
| Basic Troubleshooting | Health, configuration/deployment errors, effective configuration, self-monitoring, recovery actions |
| Advanced Diagnostics | Component-level health, remote log/inspection, connectivity checks, support bundle, on-demand snapshot |
| Intelligent Troubleshooting | Diagnostic suggestions, failure pattern detection, policy-based recovery |

Cần chốt: evidence mapping theo runtime; metric availability; supported diagnostics operations; snapshot reuse; authorization/redaction; retention; timeouts và payload limits; recovery verification criteria; release scope. Chưa kiểm thử native Supervisor, OpAMP extensions hoặc snapshotprocessor cho các operations mới.

## 8. Conclusion

Troubleshooting giúp Operator hiểu vì sao Agent hoặc telemetry pipeline không hoạt động như mong đợi và chọn recovery action phù hợp. Ưu tiên evidence thật, khả năng thực thi được kiểm chứng và không trộn lẫn với AI RCA hạ tầng.

## References (inherited)

- [OpenTelemetry — Collector internal telemetry](https://opentelemetry.io/docs/collector/internal-telemetry/)
- [OpenTelemetry — OpAMP specification](https://opentelemetry.io/docs/specs/opamp/)
- [Datadog — Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/) (remote diagnostics/flare là nguồn tham khảo về mục đích sản phẩm).
- Capability 04, user-provided Snapshot discussion `Pasted text(20261206-125005).txt`, và discussion Capability 07, 2026-12-06. References không được kiểm chứng lại trong lần tài liệu hóa này.

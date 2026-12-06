# Capability 01 — Fleet Inventory

> **Status:** Capability analysis — working baseline v0.2, 2026-12-06 (OpenTelemetry-first)
> **Primary actor:** DevOps Engineer (Operator)
> **Vocabulary:** [Fleet Glossary](00-fleet-glossary.md)
> **Related:** [Fleet Manager Overview](00-fleet-manager-overview.md) · [Agent Lifecycle Management](02-agent-lifecycle-management.md)

Fleet Inventory giúp Operator quan sát và hiểu toàn bộ telemetry agent đang được quản lý từ một nơi duy nhất. Đây là entry point cho Configuration, Deployment và Troubleshooting. Tài liệu giữ chuỗi User Problem → User Story → User Workflow → Functional Requirements → System Design, chưa chốt physical schema/API.

## 1. User Problem

Một Operator chịu trách nhiệm nhiều host, mỗi host có thể chạy nhiều Agent hoặc distribution/version OTel khác nhau. Baseline kiểm chứng tập trung AR-IMMS Telemetry Agent và standalone OTel Collector + compatible management client; runtime khác là future extension. Khi không có inventory tập trung, họ phải truy cập từng máy để kiểm tra Agent, phiên bản, config và tình trạng hoạt động.

| Problem | Impact |
|---|---|
| FI-P01 — Không biết có bao nhiêu Agent và chúng nằm ở đâu | Thiếu visibility về phạm vi quản lý |
| FI-P02 — Không biết Agent nào đang offline hoặc gặp lỗi | Chậm phát hiện vấn đề giám sát |
| FI-P03 — Không biết version/runtime/config hiện tại | Khó kiểm tra compatibility và chuẩn hóa |
| FI-P04 — Không biết Agent hỗ trợ thao tác từ xa nào | Dễ yêu cầu operation không được hỗ trợ |
| FI-P05 — Khó tìm kiếm/phân loại Agent khi fleet lớn | Tốn công chọn target và quản lý |
| FI-P06 — Không biết Agent đang thu thập gì, thay đổi gì | Khó xác định coverage và điều tra lỗi |

**Product outcome:** Operator có thể biết mình đang quản lý Agent nào, chúng hoạt động thế nào, đang thu thập gì, Agent nào cần xử lý và có thể thao tác gì, trong phạm vi evidence hệ thống thu được.

## 2. User Stories

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| FI-US01 | Xem toàn bộ Agent từ một nơi | Centralized visibility | P01 |
| FI-US02 | Tìm kiếm, lọc và sắp xếp Agent | Tiết kiệm thời gian | P05 |
| FI-US03 | Biết Agent nào cần chú ý | Phát hiện lỗi nhanh | P02 |
| FI-US04 | Xem thông tin chi tiết Agent | Hiểu runtime và config | P03, P06 |
| FI-US05 | Biết Agent hỗ trợ thao tác nào | Tránh operation không hợp lệ | P04 |
| FI-US06 | Gắn label và phân nhóm Agent | Quản lý ở quy mô lớn | P05 |
| FI-US07 | Xem lịch sử thay đổi | Hỗ trợ điều tra | P06 |

ID được thêm prefix FI để không xung đột với các capability sau. FI-US01–07 tương ứng US-01–07 trong trao đổi ban đầu.

## 3. User Workflow

### 3.1. Fleet overview và Agent details

```mermaid
flowchart TD
    A[Open Fleet Inventory] --> B[View Fleet Overview]
    B --> C[Search / Filter / Sort]
    C --> D[Select Agent]
    D --> E[Agent Details]
    E --> F[Inspect Status and Capabilities]
    E --> G[Inspect Configuration]
    E --> H[Inspect Integrations]
    E --> I[Inspect History]
    F --> J[Optional: Troubleshooting]
    G --> K[Optional: Configure / Deploy]
```

1. Operator mở Fleet Overview để xem số Agent đăng ký, trạng thái kết nối và Agent cần chú ý.
2. Tìm kiếm hoặc lọc theo hostname, runtime, OS, version, labels, health hoặc management eligibility.
3. Chọn Agent để xem detail mà không cần SSH vào host.
4. Xem runtime, connectivity, health, capability, config, integration và history nếu có evidence.
5. Chuyển sang action phù hợp: configure, deploy, investigate, hoặc lifecycle management. Inventory không tự thực hiện operation.

### 3.2. UI concept (illustrative)

```text
Fleet Overview
Total agents: 5   Connected: 4   Needs attention: 2
Search agents, runtime, OS...
[All agents] [Issues] [Manageable]
```

| Agent | Runtime | OS | Connection | Health | Config | Management eligibility (illustrative) |
|---|---|---|---|---|---|---|
| worker-01 | OpenTelemetry | Linux | Connected | Healthy | In sync | Remote config supported |
| worker-02 | Standalone OTel (view-only example) | Linux | Connected | Healthy | Unknown | Remote config unsupported in this example |
| database-01 | OpenTelemetry | Windows | Connected | Degraded | Drifted | Remote config supported |
| worker-03 | AR-IMMS Agent | Windows | Disconnected | Unknown | Unknown | Previously reported support; unavailable now |
| gateway-01 | OpenTelemetry | Linux | Connected | Healthy | In sync | Remote config supported |

Dữ liệu và capability trong bảng chỉ là mock UI từ thảo luận, không phải telemetry hoặc kết quả interoperability test. Tất cả row là OTel-based target minh họa; view-only là capability scenario, không tuyên bố một client cụ thể đã tương thích. Bộ đếm Needs attention ở đây dựa trên hai Agent degraded/disconnected; rule tổng hợp cần chốt sau.

Agent Details nên hiển thị:

| Section | Nội dung |
|---|---|
| Overview | Stable identity, hostname, runtime/distribution, OS/architecture, versions, labels |
| Status | Registration, connection, last seen, health, observation freshness |
| Capabilities | Operation nào supported/unsupported/unknown, có được phép thực hiện không |
| Configuration | Effective config, desired/reported status, config error nếu có |
| Integrations | Available components và configured integrations, health/evidence nếu có |
| History | Audit và deployment/lifecycle history từ owner tương ứng |
| Actions | Liên kết tới capability phù hợp, được kiểm tra authorization và eligibility |

### 3.3. Example — Operator kiểm tra Agent gặp lỗi

Operator thấy `database-01` vẫn Connected nhưng health Degraded và config Drifted. Họ mở details, xem config report và lỗi runtime, kiểm tra lần deploy gần nhất, rồi chuyển sang Troubleshooting hoặc Deployment để xử lý. Không cần kết luận máy chủ đã ngừng monitoring chỉ vì Fleet hiển thị Degraded.

## 4. Functional Requirements

| ID | Requirement | Priority | Story |
|---|---|---|---|
| FI-FR01 | Fleet overview và thống kê Agent | Must have | US01, US03 |
| FI-FR02 | List, search, filter, sort Agent | Must have | US02 |
| FI-FR03 | Xem Agent details | Must have | US04 |
| FI-FR04 | Hiển thị runtime, OS, version | Must have | US04 |
| FI-FR05 | Hiển thị connectivity và last seen | Must have | US03, US04 |
| FI-FR06 | Hiển thị runtime health và độ mới dữ liệu | Must have | US03, US04 |
| FI-FR07 | Hiển thị management capabilities | Must have | US05 |
| FI-FR08 | Xem effective configuration nếu Agent hỗ trợ | Must have | US04 |
| FI-FR09 | Quản lý labels và groups | Should have | US06 |
| FI-FR10 | Xem integrations đang hoạt động khi có evidence | Should have | US04 |
| FI-FR11 | Xem lịch sử thay đổi | Should have | US07 |
| FI-FR12 | Read-only OTel pipeline visualization từ native config; cross-Collector topology mở rộng sau | Should have (graph baseline target); Future (topology) | US04 |

Priority là đề xuất product capability, không phải commitment cho sprint hiện tại. FR08/10/12 không được giả định mọi client đều report đủ dữ liệu.

### 4.1. Business Rules — không gộp mọi trạng thái vào một enum

| State | Meaning | Không được suy ra |
|---|---|---|
| Registered | Agent đã được đăng ký trong Fleet | Đang online hoặc healthy |
| Connected | Có control connection hiện tại được xác thực | Collector đang healthy hoặc gửi telemetry thành công |
| Healthy | Có runtime health evidence đủ mới | Tất cả dịch vụ trên host đang healthy |
| Manageable | Operation cụ thể được hỗ trợ và cho phép | Mọi operation đều được hỗ trợ, hoặc Agent offline có thể thực thi ngay |
| In sync | Reported configuration phù hợp desired intent theo contract | Toàn bộ telemetry pipeline hoạt động tốt |
| Unknown | Không đủ evidence để kết luận | Healthy hoặc Failed mặc định |
| Stale | Evidence đã cũ, cần đánh giá freshness | Tự động biến trạng thái cũ thành trạng thái mới |

- Một Agent có thể vẫn gửi telemetry dù mất kết nối Fleet.
- Một Agent có thể Connected nhưng runtime gặp lỗi.
- Một Agent có thể Registered nhưng không hỗ trợ remote configuration.
- Available component không đồng nghĩa đã configured, đang chạy hoặc host có service tương ứng.
- Hostname/reported label không phải trusted identity hoặc authorization scope.
- Không expose effective config chứa secrets cho caller không có quyền; cơ chế redaction cụ thể cần chốt với Governance.

## 5. System Design — logical components

| Requirement | Component | Responsibility |
|---|---|---|
| FI-FR01/03/04 | Agent Registry | Stable Agent identity, metadata và inventory view |
| FI-FR04/06/08/10 | Observation Manager | Ingest/normalize/persist reported runtime evidence |
| FI-FR05 | Connectivity Manager | Session, connection status và last seen |
| FI-FR07 | Capability Resolver | Resolve supported/eligible operations dựa trên reported state, runtime và policy |
| FI-FR02/09 | Labels & Targeting | Managed labels, grouping, filtering và target selection |
| FI-FR01–08/10/11 | Inventory Query API | List/detail/overview và read composition; không sở hữu domain state của context khác |
| FI-FR11/12 | Audit/deployment queries, OTel Runtime Handler / Configuration View Provider | Tích hợp history; parse native config thành graph read-only khi có config evidence |

```mermaid
flowchart TD
    A[Managed Agents] --> B[Connectivity and Protocol Adapters]
    subgraph F[Fleet Manager]
        B --> C[Observation Manager]
        B --> D[Connectivity Manager]
        C --> E[Agent Registry]
        D --> E
        E --> R[Capability Resolver]
        E --> Q[Inventory Query API]
        R --> Q
        L[Labels and Targeting] --> Q
    end
    Q --> I[Core BFF]
    Q --> J[External Platforms]
    I --> K[Fleet Inventory UI]
```

Logical component không đồng nghĩa independent service/package. Observation Management và Capability Resolution có thể nằm trong Registry context. Connectivity là technical boundary phục vụ nhiều capability; chỉ cần tách physical module khi có lý do.

## 6. Observation Manager — phân tích bổ sung

### 6.1. Problem và trách nhiệm

Observation Manager trả lời câu hỏi: **Agent hiện đang chạy như thế nào, hỗ trợ những gì, và đang gặp vấn đề gì?**

Nó quản lý reported runtime state phục vụ control plane, không xử lý CPU/RAM/disk time series, logs hoặc traces của máy chủ. Ngay cả process metrics của chính Agent cũng thuộc telemetry pipeline nếu cần thu thập theo thời gian.

| Responsibility | Ý nghĩa |
|---|---|
| Ingest | Tiếp nhận status report đã đi qua protocol adapter |
| Validate | Kiểm tra identity, enrollment/session context và dữ liệu; không chấp nhận report từ trust cũ |
| Normalize | Chuẩn hóa OTel/OpAMP reports vào Fleet model, giữ evidence cần thiết; mở rộng runtime khác qua adapter sau |
| Merge | Cập nhật field thực sự được report; không coi field vắng mặt là xóa state |
| Persist | Lưu reported state gần nhất và metadata thời điểm/evidence |
| Detect changes | Nhận biết chuyển trạng thái health, config, version, capability |
| Track freshness | Xác định report mới, stale hoặc unknown |
| Notify | Cung cấp state transition cho deployment, troubleshooting hoặc consumer cần thiết |

Không biến Observation Manager thành owner của desired config, deployment workflow, session authentication hay telemetry time-series storage.

### 6.2. Ví dụ với AR-IMMS Telemetry Agent

Agent hiện sử dụng AR-IMMS Host Agent để bootstrap và quản lý native OpAMP Supervisor; Supervisor quản lý Collector trong managed mode. Mô hình sau là hướng tích hợp observation:

```mermaid
flowchart TD
    subgraph H[Host / laptop]
        HOST[AR-IMMS Host Agent] --> SUP[OpAMP Supervisor]
        SUP -->|Manages runtime| COL[OpenTelemetry Collector]
        COL -->|Runtime evidence when available| SUP
    end
    subgraph F[Fleet Manager - Control Plane]
        O[OpAMP Adapter] --> M[Observation Manager]
        O --> C[Connectivity Manager]
        M --> S[Agent Reported State]
        C --> R[Registry View]
        S --> R
        S --> D[Deployment / Reconciliation]
    end
    SUP -->|OpAMP status report| O
    COL -->|OTLP telemetry| DATA[Observability Data Plane]
```

Native OpAMP cung cấp các message/field phục vụ agent management. Không cần phát minh reporting protocol mới nếu client hiện tại đã cung cấp đủ evidence. Cần kiểm tra chính xác phiên bản Supervisor và capability đã bật; không giả định mọi field sau đều được report bởi Telemetry Agent hiện tại.

| Observation group | Ví dụ | OpAMP message/field (conceptual mapping) |
|---|---|---|
| Runtime description | Windows, amd64, OTel Collector, version | `AgentDescription` |
| Runtime health | Collector khỏe/lỗi, component errors nếu có | `ComponentHealth` |
| Capabilities | Remote config, health reporting | `capabilities` |
| Effective configuration | Collector YAML đang sử dụng | `EffectiveConfig` |
| Configuration status | Config đã applied hoặc failed | `RemoteConfigStatus` |
| Available components | hostmetrics, OTLP, Redis, filelog receiver | `AvailableComponents` |
| Package status | Package/version report | `PackageStatuses` |
| Custom capabilities | Operation mở rộng riêng | `CustomCapabilities` |

Tên trên tham chiếu các khái niệm/message của OpAMP; field path, capability flags, semantics theo client/version cần xác minh khi viết contract.

### 6.2.1. Configuration visualization — OTel-first

Operator có thể mở Configuration tab để xem native YAML và pipeline graph được parse từ `service.pipelines`. Graph mô tả wiring khai báo, không chứng minh data flow thực tế. Phân biệt draft/desired và reported effective configuration; nếu effective config không được report hoặc bị stale, hiển thị rõ Unknown/Stale thay vì thay bằng desired revision.

```mermaid
flowchart LR
    C[Reported effective OTel YAML] --> H[OTel Runtime Handler]
    H --> G[Read-only pipeline graph]
    H --> D[Component details]
    C --> N[Native YAML view with redaction]
```

View Provider có thể là responsibility của OTel Runtime Handler, không phải service riêng. Client UI chỉ render projection hoặc native file; không cần universal graph schema cho mọi vendor. Unknown components cần được giữ hoặc đánh dấu không hiểu. Trạng thái health/traffic chỉ được bổ sung từ evidence riêng, không suy từ graph.

### 6.3. Minh họa Agent detail sau khi có observation

```yaml
# Illustrative view, not a real response or final DTO.
agent_id: agent-demo-001
hostname: workstation-01
runtime: opentelemetry-collector
platform:
  os: Windows 11
  architecture: amd64
version: 0.160.0
connection: connected
health: healthy
capabilities:
  remote_configuration: supported
  health_reporting: supported
  effective_configuration: supported
  remote_upgrade: unsupported
configuration:
  remote_status: applied
```

| Component | Availability (demo) | Configured (demo) |
|---|---|---|
| hostmetrics | Available | Yes |
| otlp | Available | Yes |
| redis | Available | No |
| postgresql | Available | No |
| mongodb | Available | No |

Đây là ví dụ minh họa dữ liệu Operator mong muốn, không phải report thu được từ hệ thống. Available components cần evidence về binary/runtime; configured state cần evidence từ config/runtime. Nếu Redis receiver có sẵn, Operator có thể chuẩn bị Redis integration phù hợp, nhưng chưa thể kết luận host chạy Redis hay monitoring thành công.

### 6.4. Observation và Telemetry là hai luồng khác nhau

| | Agent Observation | Telemetry |
|---|---|---|
| Plane | Control Plane | Data Plane |
| Mục đích | Quản lý Agent | Giám sát hệ thống/workload |
| Ví dụ | Version, capability, health, effective config, errors | CPU usage, memory, Redis metrics, logs, traces |
| Transport (AR-IMMS) | OpAMP | OTLP |
| Destination | Fleet Manager | Observability platform |
| Data pattern | Latest state, significant changes | Continuous time series/events/traces |

```mermaid
flowchart LR
    S[Supervisor / management client] -->|OpAMP status| F[Fleet Manager]
    C[Collector / telemetry runtime] -->|OTLP or native export| O[Observability Backend]
```

### 6.5. Ví dụ interaction khi remote config thất bại

```mermaid
sequenceDiagram
    participant D as Deployment Manager
    participant P as Protocol Adapter
    participant A as Agent / Supervisor
    participant O as Observation Manager
    participant R as Registry
    D->>P: Offer authorized desired configuration
    P->>A: Native configuration message
    A-->>P: Configuration status / health report
    P->>O: Normalized observation with session context
    O->>O: Validate freshness and merge evidence
    O->>R: Update reported state
    O-->>D: Relevant observed change
    D->>D: Evaluate execution result against desired generation
```

Observation Manager không tự kết luận deployment thành công chỉ vì Agent gửi `Applied`; Deployment Manager phải đối chiếu target, correlation và các success criteria đã thống nhất. Health và telemetry delivery là evidence riêng.

## 7. Ownership và extension points

| State/resource | Owner (logical) |
|---|---|
| Stable Agent identity | Registry/Identity; canonical boundary cần chốt cùng Lifecycle |
| Runtime observation | Observation Management thuộc Registry context |
| Current connection/session | Connectivity Management |
| Runtime capability report | Observation Management |
| Operation eligibility | Capability Resolver (combine report, runtime support, authorization/policy) |
| Managed labels/groups | Fleet Label & Targeting |
| Desired configuration | Configuration Management |
| Deployment result | Deployment Management |
| AR-IMMS Node/Rack/Site và Asset Association | Core; BFF enrich Fleet response |

Inventory API của Fleet phải dùng được mà không cần Core. Core có thể batch enrich Agent detail với asset context, không tạo registry kỹ thuật thứ hai.

## 8. Current state và design questions

Theo source review trước: Fleet hiện có enrollment/credential records, installation list query, OpAMP authentication và UID binding; Agent registry độc lập, observation ingestion và capability resolution đầy đủ chưa hoàn thiện. Phía Agent đã có native Supervisor renderer với remote config settings. Chưa xác minh status report thực tế bằng E2E trong lượt lưu tài liệu này.

Các vấn đề cần chốt trước implementation:

- Canonical Agent identity và migration khỏi credential-based inventory.
- Session ownership/epoch, stale report handling và freshness threshold.
- OpAMP capability mapping của Supervisor đang dùng; unknown vs unsupported.
- Availability/configured/healthy semantics cho components và integrations.
- Redaction, retention, query pagination/filter/sort contract, overview count semantics.
- Mapping external association vào Core BFF; không phụ thuộc Node cho standalone Agent.

## 9. Acceptance scenarios (đề xuất từ business rules)

| Scenario | Expected behavior |
|---|---|
| Agent enroll nhưng chưa connect | Registered, connectivity chưa connected, health unknown |
| Agent connects, reports description | Đúng stable Agent record được cập nhật, không duplicate |
| Collector healthy report | Health hiển thị đúng evidence và freshness |
| Agent disconnects | Connection đổi trạng thái; không suy ra telemetry stopped |
| Report thiếu optional fields | Không tạo dữ liệu giả hoặc xóa state cũ vô căn cứ |
| Agent không hỗ trợ config | Không cho phép remote config chỉ vì connected |
| Stale session report | Không ghi đè current reported state |
| Search/filter Agent | Trả đúng kết quả, chỉ trong quyền caller |
| Available Redis receiver, chưa configured | Không kết luận Redis đang chạy trên host |
| Core unavailable | Fleet technical inventory vẫn có thể sử dụng qua authorized Management API |
| Standalone OTel connects | Inventory không yêu cầu Node ID; chỉ hiển thị capability thực tế |
| OTel graph | Native configuration được visualize đúng wiring; không giả định traffic/health hoặc mất unknown fields |

Các scenario này là đề xuất kiểm chứng requirement, không phải kết quả test đã chạy. Datadog và runtime khác không thuộc acceptance scope hiện tại.

## 10. Conclusion

Fleet Inventory cung cấp visibility tập trung và đáng tin cậy; mọi trạng thái phải phản ánh đúng evidence. Observation Manager là logical responsibility thuộc Registry, còn protocol adapter và connectivity được tái sử dụng cho các capability khác. Không triển khai một service độc lập chỉ để lưu status report.

Tiếp theo: [Capability 02 — Agent Lifecycle Management](02-agent-lifecycle-management.md).

# Capability 03 — Configuration Management

> **Status:** Capability analysis — working baseline, 2026-12-06; extends v0.2.
> **Primary actor:** DevOps Engineer (Operator)
> **Related:** [Overview](00-fleet-manager-overview.md) · [Glossary](00-fleet-glossary.md) · [Fleet Inventory](01-fleet-inventory.md) · [Component & Integration Management](04-component-and-integration-management.md) · [Design tracker](fleet-design-progress.md)

Configuration Management giúp Operator kiểm soát Agent thu thập gì, xử lý thế nào và gửi dữ liệu đi đâu mà không phải truy cập từng host. Đây là capability sở hữu native configuration, revision và desired assignment; không xây thêm telemetry runtime hoặc một configuration language mới.

**Scope đã thống nhất:** OpenTelemetry-first, OpAMP-first, extensible by design. AR-IMMS Telemetry Agent + native Supervisor là target chính; standalone OTel Collector + compatible Supervisor là target kiểm chứng thứ hai. Runtime khác là extension point, không phải compatibility đã chứng minh. Tài liệu này chi tiết hóa §7.4 của Overview v0.2 và cập nhật quyết định guided editing sau Capability 04. Chưa freeze API, database hoặc Go interfaces.

## 1. User Problem

| ID | Problem | Impact |
|---|---|---|
| CM-P01 | Phải SSH vào từng host để sửa config | Thao tác lặp lại, mất thời gian |
| CM-P02 | Không biết Agent đang chạy config nào | Khó điều tra và xác định phạm vi giám sát |
| CM-P03 | Copy config giữa nhiều máy | Khó tái sử dụng và quản lý phiên bản |
| CM-P04 | Thu thập quá nhiều hoặc sai loại dữ liệu | Tốn tài nguyên, thiếu evidence cần thiết |
| CM-P05 | Config lỗi hoặc không tương thích | Collector có thể ngừng hoạt động |
| CM-P06 | Không có lịch sử/diff và cách phục hồi | Thay đổi thiếu kiểm soát |
| CM-P07 | Khó thay đổi destination hoặc cấu hình routing | Phụ thuộc vào hệ thống nhận telemetry |
| CM-P08 | Native config có nhiều cấu trúc khác nhau | Khó mở rộng runtime và UX |

**Product outcome:** Xem, tạo, chỉnh sửa, kiểm tra, tái sử dụng và triển khai configuration từ xa; biết rõ config mong muốn, config Agent báo cáo đang dùng và kết quả triển khai.

### 1.1. Reference products — bài học từ nghiên cứu trước

| | Datadog Fleet Automation | Bindplane | Fleet Manager |
|---|---|---|---|
| Trọng tâm | Agent features, integrations, logs, tags | Telemetry pipelines | Quản lý native OTel configuration và pipeline |
| Editing | Guided changes và native config trong scope được hỗ trợ | Component/pipeline builder | Native YAML + read-only graph trước; guided editing qua Capability 04 |
| Reuse | Configuration policies và deployment workflow | Configuration resources, component library, rollout | Configuration Library, immutable revisions, declarative catalog |
| Boundary | Agent-specific config và giới hạn security | Chủ yếu OTel Collector ecosystem | Runtime-specific semantics, generic management |

Datadog cho góc nhìn nghiệp vụ Agent; Bindplane cho góc nhìn luồng telemetry. Không sao chép DSL của Bindplane hoặc khẳng định Fleet có feature parity. Không assume native Datadog Agent hỗ trợ OpAMP. Đây là tổng hợp nghiên cứu đã thảo luận, không phải lượt khảo sát sản phẩm mới.

### 1.2. Operator được cấu hình những gì?

| Configuration scope | Ví dụ trong AR-IMMS / OTel | Lưu ý |
|---|---|---|
| Data Collection | hostmetrics (CPU/RAM/disk/network), Docker, Redis/PostgreSQL/MongoDB, file logs, Windows Event Logs, OTLP receiver, collection interval, metric selection | Tùy binary, OS, dependency và quyền local; trace receiver không tự instrument ứng dụng |
| Data Processing | batch, filter, transform, redaction, memory limiter, sampling phù hợp signal | Processor order có ý nghĩa; sampling có giới hạn runtime và topology |
| Data Routing | exporters, destinations, retry, timeout, sending queue | AR-IMMS mặc định OTLP Gateway được authorize; destination thay đổi theo policy |
| Telemetry Metadata | environment, service.name, team, region | Không đồng nhất Fleet Labels với telemetry attributes; bảo vệ trusted Agent/Node identity |
| Runtime Settings | logging level, self-telemetry, performance/health settings được hỗ trợ | Không mặc định cho phép sửa credential, service OS, Supervisor endpoint hoặc cài executable |

Ví dụ Operator muốn giảm log DEBUG, tăng collection interval từ 10s lên 30s và thêm Redis metrics. Họ có thể chỉnh config/pipeline và kiểm tra diff trước khi deploy. Đây là configuration change, không phải arbitrary remote execution.

## 2. User Stories

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| CM-US01 | Xem configuration Agent đang sử dụng | Visibility | P02 |
| CM-US02 | Tạo configuration từ đầu hoặc template | Ease of use | P01, P03 |
| CM-US03 | Thay đổi phạm vi thu thập telemetry | Coverage | P04 |
| CM-US04 | Điều chỉnh processing và routing | Data control | P04, P07 |
| CM-US05 | Tái sử dụng config trên nhiều Agent | Efficiency | P03 |
| CM-US06 | Kiểm tra config hợp lệ và tương thích | Reliability | P05 |
| CM-US07 | Xem diff trước khi deploy | Change control | P05, P06 |
| CM-US08 | Quản lý lịch sử configuration revisions | Traceability | P06 |
| CM-US09 | Khôi phục revision trước | Recovery | P05, P06 |
| CM-US10 | Quản lý configuration qua API | Automation | P01, P08 |

Giữ CM-US01–10 từ buổi phân tích trước. Các traceability mapping là bổ sung tài liệu, không phải yêu cầu mới đã phê duyệt.

## 3. User Workflow

### 3.1. Hai entry points

```mermaid
flowchart TD
    A[Agent Details] --> B[Inspect reported and desired config]
    B --> C[Create draft from selected config]
    D[Configuration Library] --> E[Create or revise reusable config]
    E --> F[Edit native YAML or guided components]
    C --> F
    F --> G[Validate and review diff]
    G --> H{Valid and authorized?}
    H -->|No| F
    H -->|Yes| I[Save immutable revision]
    I --> J[Select compatible targets]
    J --> K[Preview deployment plan]
    K --> L[Confirm deployment]
    L --> M[Track per-target result]
    M --> N[Inspect reported effective config and health]
```

Agent-centric phù hợp khi sửa một Agent; configuration-centric phù hợp khi chuẩn hóa một nhóm. Cả hai sử dụng chung revision và deployment flow. Nếu Agent đang dùng một config được chia sẻ, sửa từ Agent Details không được âm thầm ảnh hưởng các Agent khác: UI phải cho biết phạm vi thay đổi, tạo revision/draft thích hợp và yêu cầu chọn target rõ ràng.

### 3.2. Configuration Library — UI concept

| Configuration | Runtime | Revision (demo) | Assigned Agents (demo) | Purpose |
|---|---|---|---|---|
| Windows Host Monitoring | OTel | 3 | 12 | Host/hardware metrics |
| Linux Host Monitoring | OTel | 5 | 24 | Host metrics, system logs |
| Docker Monitoring | OTel | 2 | 8 | Container metrics/logs |
| Database Monitoring | OTel | 4 | 6 | Database receiver configuration |

Dữ liệu minh họa, không phải production inventory. Tạo revision mới trong Library không tự cập nhật Agent. Chỉ deployment hoặc policy được authorize mới thay desired assignment. Cơ chế policy sẽ phân tích ở Capability 06.

### 3.3. Native editor và visualization

Ví dụ native OTel configuration đơn giản (minh họa, chưa phải config AR-IMMS production):

```yaml
receivers:
  hostmetrics:
    collection_interval: 30s
    scrapers:
      cpu: {}
      memory: {}
processors:
  batch: {}
exporters:
  otlp:
    endpoint: gateway.example.com:4317
service:
  pipelines:
    metrics:
      receivers: [hostmetrics]
      processors: [batch]
      exporters: [otlp]
```

```mermaid
flowchart LR
    subgraph MET[Metrics pipeline - declared configuration]
        H[hostmetrics / CPU and memory] --> B[batch]
        B --> E[otlp / gateway]
    end
```

Client hiển thị native editor, graph và component details. Graph được suy ra từ `service.pipelines` và referenced components. Với nhiều receivers/exporters, graph phải phản ánh fan-in/fan-out; với connectors, phản ánh liên kết giữa signal pipelines; extensions hiển thị riêng. Không xếp tất cả components thành một đường thẳng bất kể wiring thực tế.

| View | Source | Meaning |
|---|---|---|
| Draft graph | Draft native config | Điều Operator đang chỉnh sửa |
| Desired graph | Assigned revision | Điều Fleet muốn Agent áp dụng |
| Effective graph | Reported effective config | Cấu hình Agent báo đang dùng tại thời điểm report |
| Runtime/telemetry health | Observation và data-plane evidence | Không suy ra từ graph tĩnh |

Baseline native editor + read-only graph là vertical slice đầu tiên. Guided add/edit/remove component, reorder processors và dynamic forms là phạm vi tiếp theo đã thống nhất tại Capability 04, không phải universal drag-and-drop builder. Graph canvas có thể tái sử dụng; runtime handler hiểu wiring.

Nếu config dùng custom component hoặc field mà editor không hiểu, bảo toàn nội dung ngoài phạm vi edit hoặc chuyển Native Mode. Không hứa round-trip YAML tùy ý luôn giữ comments/formatting; semantic preservation và explicit warning là điều cần kiểm chứng.

### 3.4. Revision và deployment lifecycle

```mermaid
sequenceDiagram
    actor O as Operator
    participant C as Configuration Management
    participant H as OTel Runtime Handler
    participant D as Deployment Management
    participant A as Assignment / Reconciler
    participant P as OpAMP Adapter
    participant S as Supervisor
    participant R as Observation Manager
    O->>C: Edit configuration draft
    C->>H: Validate bundle and compute diff
    H-->>C: Diagnostics / preview
    O->>C: Save revision
    C-->>O: Immutable revision reference
    O->>D: Preview targets and confirm
    D->>A: Persist authorized desired assignment
    A->>P: Offer remote configuration
    P->>S: Native config payload
    S->>S: Compose / validate / apply / recover
    S-->>P: Report configuration status / health
    P->>R: Normalize observed evidence
    R-->>A: Relevant reported state
    R-->>D: Evidence for target execution
```

Sequence logical, chưa phải wire contract. Agent offline có thể nhận desired config khi reconnect theo contract; không đánh dấu applied chỉ vì message được gửi. Rollback do Operator tạo thay đổi desired mới trỏ tới revision trước; edge automatic rollback là recovery cục bộ và cần report riêng, không tự sửa desired state trên Fleet.

## 4. Functional Requirements

| ID | Requirement | Priority | Story |
|---|---|---|---|
| CM-FR01 | Xem reported effective configuration với freshness | Must have | US01 |
| CM-FR02 | Tạo và quản lý Configuration Library | Must have | US02, US05 |
| CM-FR03 | Hỗ trợ native configuration files/bundles | Must have | US02–04 |
| CM-FR04 | Quản lý immutable configuration revisions | Must have | US08, US09 |
| CM-FR05 | Validate configuration | Must have | US06 |
| CM-FR06 | Kiểm tra runtime/distribution/version compatibility | Must have | US06 |
| CM-FR07 | Xem configuration diff | Must have | US07 |
| CM-FR08 | Gán configuration cho Agent qua authorized operation | Must have | US05 |
| CM-FR09 | Theo dõi desired và reported configuration | Must have | US01, US08 |
| CM-FR10 | Khôi phục revision trước qua deployment | Must have | US09 |
| CM-FR11 | Configuration templates | Should have | US02 |
| CM-FR12 | Guided configuration forms | Should have | US02–04 |
| CM-FR13 | Pipeline visualization | Should have | US01, US03, US04 |
| CM-FR14 | Reusable component library | Xem Capability 04 — đã nâng thành phạm vi mục tiêu | US02, US05 |
| CM-FR15 | Advanced drag-and-drop pipeline builder | Future | US02–04 |

Giữ ID CM-FR01–15. FR14 ban đầu Future, nay đã được mở rộng thành declarative Component & Integration Catalog ở Capability 04; FR12/13 tích hợp với capability đó. Product priority không đồng nghĩa sprint commitment. US10 áp dụng xuyên suốt với authorized Management API; scope chi tiết ở Capability 08.

### 4.1. Business Rules

- Native bundle là source of truth của revision; form/graph là projection hoặc cách chỉnh sửa native config, không phải một nguồn desired state thứ hai.
- Revision đã publish bất biến; draft editing không mutate nội dung revision cũ. Lưu revision không tự deploy.
- Assignment generation tách khỏi revision number và protocol hash; rollback không giảm generation.
- Reported effective config có thể khác remote config vì local composition. Không lấy toàn bộ effective config làm remote payload mặc định.
- Runtime compatibility dựa trên runtime profile, distribution/version, OS, available components, capabilities, policy và target context. Catalog entry không chứng minh component đã có trong binary.
- Validation nhiều lớp: input/schema, native syntax và semantics, target compatibility, security/ownership; edge validate composed config. Syntax valid không đồng nghĩa an toàn hay chạy được.
- Không ghi đè protected identity, credentials, destinations và mandatory pipeline components trái phép. Merge precedence không phải security boundary.
- Không đưa secret plaintext vào preview, diff, audit hoặc response không được authorize. Secret reference không tự provision secret tại host.
- Applied không đồng nghĩa Healthy hoặc Telemetry Delivered. Không suy diễn trạng thái nếu report thiếu hoặc stale.
- Không tự động thay đổi config của Agent khác chỉ vì dùng chung configuration resource. Preview phải chỉ rõ scope và target.

## 5. System Design — logical components

| Requirement | Component | Responsibility |
|---|---|---|
| CM-FR02/03/04 | Configuration Registry | Configuration resources, bundles, revision lifecycle |
| CM-FR01/03/12/13 | Configuration Editor | Client native editor, graph và guided UI |
| CM-FR11/14 | Template / Component & Integration Catalog | Reusable definitions; xem Capability 04 |
| CM-FR05/06 | Runtime Handler + Configuration Validator | Native semantics, compatibility, protected rules, diagnostics |
| CM-FR07 | Configuration Diff | Content/semantic change preview và redaction |
| CM-FR08/09 | Assignment Manager | Authorized desired configuration theo Agent/scope |
| CM-FR09 | Reconciler | Offer current desired state, correlate reports, handle reconnect |
| CM-FR08/10 | Deployment Manager | Plan, confirm, target execution và rollback (Capability 05) |
| CM-FR01/09 | Observation Manager | Reported effective config và status; tái sử dụng Capability 01 |
| CM-US10 | Management API | Authorized access; Core có thể forward/enrich mà không duplicate Fleet state |

```mermaid
flowchart TD
    UI[Native editor / graph / guided UI] --> API[Management API]
    API --> REG[Configuration Registry]
    CAT[Component and Integration Catalog] --> H[OTel Runtime Handler]
    REG --> H
    H --> V[Validation and Diff]
    V --> REV[Immutable Revision]
    REV --> DEP[Deployment Manager]
    DEP --> AS[Assignment Manager]
    AS --> REC[Reconciler]
    REC --> OP[OpAMP Adapter]
    OP --> SUP[Native Supervisor]
    SUP --> COL[Collector]
    SUP --> OBS[Observation Manager]
    OBS --> REC
    OBS --> DEP
    OBS --> UI
```

Logical responsibilities, không tạo một service cho mỗi box. Configuration Registry có thể chứa revision/assignment responsibilities nếu invariants phù hợp; physical ownership chốt sau.

### 5.1. Vendor-neutral native bundle model

```json
{
  "name": "Windows Host Monitoring",
  "runtime_profile": "opentelemetry-collector",
  "revision": 3,
  "files": [
    {"name": "collector.yaml", "content_type": "text/yaml", "content": "..."}
  ]
}
```

Minh họa resource, không phải DTO. Bundle hỗ trợ named files nhưng capability delivery và file semantics tùy runtime. OpAMP configuration map là representation ở protocol boundary; không dùng nó làm toàn bộ domain model.

```mermaid
erDiagram
    CONFIGURATION ||--o{ CONFIGURATION_REVISION : versions
    CONFIGURATION_REVISION ||--|{ NATIVE_FILE : contains
    AGENT ||--o{ CONFIGURATION_ASSIGNMENT : receives
    CONFIGURATION_REVISION ||--o{ CONFIGURATION_ASSIGNMENT : desired
    DEPLOYMENT ||--|{ TARGET_EXECUTION : tracks
    CONFIGURATION_REVISION ||--o{ DEPLOYMENT : references
```

Conceptual model, chưa quyết định số scope, cardinality lưu trữ, collection hay embedded document. Assignment là desired intent; deployment là operation history; report không thuộc revision.

### 5.2. Configuration state vocabulary

| Term | Meaning |
|---|---|
| Configuration Revision | Immutable native content snapshot |
| Content Digest | Định danh content theo canonicalization đã quy định |
| Desired Configuration Assignment | Revision/scope mà Fleet muốn Agent áp dụng |
| Assignment Generation | Monotonic version để fence thay đổi desired |
| Remote Configuration | Native payload cung cấp qua management channel |
| Protocol Config Hash | Correlation field của protocol, không mặc định bằng content digest |
| Reported Effective Configuration | Config runtime báo đang sử dụng |
| Target Execution | Kết quả một lần deploy trên target |
| Last-known-good Configuration | Config có evidence hoạt động phù hợp trước lỗi |

Không giả định hash duy nhất xác định deployment: hai execution có thể dùng cùng content. Correlation với enrollment generation/session và assignment phải chốt ở Capability 05.

### 5.3. Runtime extension và visualization boundary

| Boundary | Ownership |
|---|---|
| Generic Fleet core | Bundles, revisions, assignments, deployments, authorization, audit |
| Runtime Handler | Parse, validate, interpret, compose/render native config |
| Configuration View Provider | Runtime-specific graph/structured read model |
| UI Renderer | Native editor, graph display, guided forms |
| Protocol Adapter | Management intent/report transport; OpAMP là implementation đầu tiên |
| Edge manager | Local composition/application, runtime lifecycle và recovery |

Runtime Handler và Protocol Adapter là extension points độc lập, không bắt buộc 1:1. Shared Runtime Extension Contract, Shared Toolkit và contract tests chi tiết tại Capability 04. Không xây universal DSL, dynamic plugin loader hoặc SDK phân phối ngoài ở release hiện tại.

## 6. AR-IMMS Telemetry Agent — configuration ownership

Review trước ghi nhận `internal/runtime/opamp/config.go` bật remote config, reporting, local + `$REMOTE_CONFIG`, automatic rollback; `configs/profiles/laptop.yaml` là native Collector baseline; `configs/monitoring-profiles/examples/postgresql.yaml` là AR-IMMS discovery/matching intent. Đây là kết quả review được kế thừa, không phải audit hoặc test mới.

```mermaid
flowchart TD
    L[Edge-owned local bootstrap and dependencies] --> S[Native OpAMP Supervisor]
    F[Fleet-owned remote telemetry intent] --> S
    S --> V[Compose and validate runtime configuration]
    V --> E[Effective configuration / Collector]
    E --> R[Reported evidence to Fleet]
    E --> T[Telemetry to authorized gateway]
```

| Scope | Authoritative owner (design direction) |
|---|---|
| Local identity, credentials, bootstrap, dependency lifecycle | Telemetry Agent |
| Protected security baseline | Edge + explicitly authorized policy; authority boundaries need contract |
| Managed receivers/processors/exporters/pipeline intent | Fleet within authorized scope |
| Composition/application and recovery | Native Supervisor/runtime |
| Effective configuration observation | Runtime report via Observation Manager |
| Business Asset Association | Core |

Rủi ro hiện tại: local reconciliation có thể tự tạo receiver sau khi Operator tắt integration từ Fleet. Một scope phải có một authoritative writer. Discovery được giữ lại; chuyển local monitoring intent thành evidence/suggestion hoặc chọn scope local riêng chỉ sau khi contract rõ ràng. Không xóa Configuration/Monitoring context hay đổi enrollment toàn bộ chỉ để implement remote config.

Protected component IDs, merge/replace semantics của pinned Supervisor, mandatory gateway pipeline, secret handling và rollback behavior phải được verify bằng E2E. Không xem remote YAML là trusted chỉ vì đến từ Fleet.

## 7. Acceptance scenarios (proposed)

| Scenario | Expected behavior |
|---|---|
| Save revision | Tạo immutable snapshot; Agent chưa đổi config |
| Edit shared configuration | Không vô tình deploy cho Agent khác |
| View desired vs effective | Phân biệt sources và freshness |
| Valid OTel YAML | Có diagnostics/preview; chỉ eligible target được chọn |
| Missing receiver or incompatible binary | Reject hoặc report not eligible; không silently drop component |
| Protected config change | Reject theo policy; không leak secret trong diagnostics |
| Custom fields in native YAML | Preserve semantics hoặc yêu cầu Native Mode |
| OTel pipeline with connector | Graph phản ánh pipeline wiring, không giả runtime traffic |
| Agent offline | Pending/unknown phù hợp; reconnect theo contract |
| Invalid config at edge | Report failure và recovery evidence nếu có |
| Rollback | Desired generation mới, lịch sử revision và deployment giữ nguyên |
| Repeated same content | Không coi stale hash report là execution success mới |
| Standalone OTel Supervisor | Có thể quản lý config mà không cần Core/Node |
| AR-IMMS local reconciliation | Không tái ghi remote-owned configuration scope |

Đây là acceptance targets, không phải kết quả đã chạy.

## 8. Scope và open questions

Implementation order đề xuất (không phải sprint commitment): (1) native bundle, library/revision, validation, diff, remote apply/report/recovery; (2) read-only OTel graph và guided component editing qua Capability 04; (3) advanced builder/custom catalog import/other runtimes khi có nhu cầu và môi trường test.

- Merge/replace behavior, native validation tooling theo Collector version, protected fields và edge enforcement.
- Draft concurrency, publish semantics, assignment scope, content digest và safe effective config redaction.
- Secret reference provisioning và authorization; không hardcode secret vào template.
- Native graph projection, unknown components, fidelity của guided edit.
- Runtime profile và capability evidence; exact extension interfaces và package structure.
- Deployment plan expiration, per-target correlation, retry/cancel/rollback, policy conflicts (Capabilities 05–06).
- Phối hợp discovery/Monitoring Profile với Fleet-managed config mà không rewrite Agent.

## 9. Conclusion

Configuration Management sở hữu vòng đời nội dung config; Component & Integration Management cung cấp cách xây dựng/chỉnh sửa nội dung đó; Deployment Management thực thi và theo dõi thay đổi. Ba responsibility dùng chung native config và không tạo ba engine riêng.

**Next:** [Capability 04 — Component & Integration Management](04-component-and-integration-management.md).

## References (kế thừa nghiên cứu trước)

- [OpenTelemetry Collector configuration](https://opentelemetry.io/docs/collector/configuration/)
- [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/)
- [Bindplane documentation](https://docs.bindplane.com/)
- [Datadog Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/)
- Baseline v0.2 Overview §7.4, Glossary §7; source review Telemetry Agent và thảo luận Capability 03–04. Không có lượt kiểm chứng web/source/runtime mới khi tạo tài liệu lưu trữ này.

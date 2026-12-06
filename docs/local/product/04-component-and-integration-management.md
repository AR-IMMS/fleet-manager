# Capability 04 — Component & Integration Management

> **Status:** Capability analysis — working baseline, 2026-12-06; revised to include Live Preview; extends v0.2.
> **Primary actor:** DevOps Engineer (Operator)
> **Secondary actor:** Developer extending Fleet Manager
> **Related:** [Overview](00-fleet-manager-overview.md) · [Glossary](00-fleet-glossary.md) · [Configuration Management](03-configuration-management.md) · [Design tracker](fleet-design-progress.md)

Capability 04 ban đầu có tên Integration Management, nay được đổi tên theo quyết định đã thống nhất: **Component & Integration Management**. Operator không chỉ cần cấu hình giám sát Redis, Docker, PostgreSQL, mà còn cần chỉnh sửa receivers, processors, exporters, connectors, extensions và pipeline wiring như trải nghiệm Bindplane.

Integration và component definitions là parameterized configuration boilerplates, không phải một configuration language mới. Native runtime configuration vẫn là source of truth. Capability này xây dựng nội dung config; Capability 03 quản lý revision/assignment; Capability 05 triển khai và theo dõi kết quả. Không tạo configuration engine riêng cho từng capability.

**Scope:** OpenTelemetry-first, OpAMP-first, extensible by design. Các runtime khác chỉ là ví dụ extension; không implement Datadog, Fluent Bit hoặc Alloy trong release hiện tại. Catalog definitions không chứng minh binary có component tương ứng.

## 1. User Problem

| ID | Problem | Impact |
|---|---|---|
| CI-P01 | Muốn giám sát Redis/Docker/database nhưng phải tự học receiver config | Khó onboarding, dễ sai |
| CI-P02 | Mỗi lần thêm component phải tìm tài liệu và viết YAML từ đầu | Lặp lại công việc |
| CI-P03 | Khó hiểu pipeline wiring, processor order và dependency | Config sai hoặc telemetry không đi đúng nơi |
| CI-P04 | Không biết component nào tương thích với Agent binary/OS/version | Deploy lỗi |
| CI-P05 | Dịch vụ đã tồn tại nhưng chưa được cấu hình giám sát | Monitoring gap |
| CI-P06 | Khó chỉnh sửa hoặc remove integration mà không ảnh hưởng config khác | Mất monitoring ngoài ý muốn |
| CI-P07 | Mỗi component/integration mới cần API và UI form riêng | Developer experience kém, maintenance tăng |
| CI-P08 | Runtime khác có format/semantics khác | Extension khó tích hợp, domain dễ coupling |
| CI-P09 | Không biết processor draft sẽ biến đổi hoặc loại bỏ telemetry thế nào trước deploy | Config hợp lệ vẫn có thể gây mất dữ liệu hoặc làm sai monitoring |

**Product outcome:** Operator có thể tạo và sửa configuration bằng catalog, dynamic forms, native editor và pipeline view; Developer có thể mở rộng catalog/runtime theo contract chung và test được mà không viết lại Fleet core.

### 1.1. Reference products

| Product | Điều học được |
|---|---|
| Datadog Fleet Automation | Integration catalog, add/edit/remove integrations, custom logs, phát hiện dịch vụ chưa được giám sát |
| Bindplane | Declarative component resources, sources/processors/destinations, guided editing và telemetry pipeline composition |
| OpenTelemetry | Native component types, IDs, signal pipelines, runtime distribution/version compatibility |

Học UX và extension architecture, không sao chép toàn bộ feature set hay resource DSL. Đây là tổng hợp nghiên cứu trước đó.

## 2. User Stories

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| CI-US01 | Tìm component/integration phù hợp nhu cầu | Discoverability | P01, P02 |
| CI-US02 | Xem compatibility và prerequisites | Safe selection | P04 |
| CI-US03 | Điền tham số bằng guided form | Ease of use | P01, P02 |
| CI-US04 | Thêm, sửa và remove component trong pipeline | Control | P03, P06 |
| CI-US05 | Thay đổi processor order và pipeline connections | Data flow control | P03 |
| CI-US06 | Thêm, sửa, disable/remove integration theo semantics hỗ trợ | Monitoring coverage | P01, P06 |
| CI-US07 | Xem generated native configuration và diff | Transparency | P03, P06 |
| CI-US08 | Biết dịch vụ nào chưa được cấu hình hoặc thiếu telemetry evidence | Coverage visibility | P05 |
| CI-US09 | Kiểm tra configured/collecting/error status | Troubleshooting | P04, P05 |
| CI-US10 | Tái sử dụng component/integration definitions qua API | Automation | P02, P07 |
| CI-US14 | Thử cấu hình draft với sample telemetry, xem input/output trước khi deploy | Safe experimentation | P09 |
| CI-US15 | Lấy mẫu telemetry thực tế từ Agent được phép quản lý | Representative preview | P09 |

| ID | As a Developer, I want to... | Value | Problem |
|---|---|---|---|
| CI-US11 | Thêm declarative definition mà không viết API/UI riêng cho mỗi case đơn giản | Maintainability | P07 |
| CI-US12 | Thêm runtime qua shared contracts và toolkit | Extensibility | P08 |
| CI-US13 | Kiểm tra extension bằng contract/interoperability tests | Reliability | P04, P08 |

Các ID CI-P/US/FR được chuẩn hóa trong lượt tài liệu hóa này; chưa phải contract ID đã được duyệt trước đó.

## 3. User Workflow

### 3.1. Catalog vocabulary

| Term | Meaning | Example |
|---|---|---|
| Component | Thành phần kỹ thuật thuộc runtime | OTel redis receiver, batch processor |
| Component Definition | Metadata, parameters, UI hints, compatibility và native template cho một loại component | Batch Processor definition |
| Component Instance | Component được cấu hình với native ID và settings cụ thể | `batch/metrics` |
| Integration Definition | Boilerplate nghiệp vụ kết hợp một hoặc nhiều component/configuration changes | PostgreSQL Monitoring |
| Integration Instance | Một integration được cấu hình cho target/scope cụ thể, có thể gồm nhiều native components | PostgreSQL tại db-01:5432 |
| Discovered Resource | Tài nguyên thực tế được phát hiện qua discovery evidence | PostgreSQL Docker container |

Definition và instance không đồng nghĩa package đã được cài hoặc monitoring đang thành công. Integration Instance là khái niệm logical; chưa quyết định phải lưu entity riêng hay metadata reference tới config/revision. Không biến integration instance thành source of truth thứ hai.

### 3.2. OTel Component Catalog

| Kind (OTel-specific) | Examples | Purpose |
|---|---|---|
| Receiver | hostmetrics, docker_stats, redis, postgresql, mongodb, filelog, prometheus, otlp | Collect/receive telemetry |
| Processor | batch, memory_limiter, filter, transform, resource, sampling phù hợp signal | Process telemetry |
| Exporter | otlp, prometheus, các exporters tương thích | Send/expose telemetry |
| Connector | forward, spanmetrics | Connect pipelines as exporter and receiver |
| Extension | health_check, file_storage | Runtime support; không nhất thiết nằm trong signal pipeline |

Danh mục ví dụ, không khẳng định toàn bộ đã có trong binary Agent hiện tại. Hardware monitoring có thể cần external exporter hoặc OS dependency, không tự cài thêm executable chỉ vì chọn catalog item. Catalog Definition kind có runtime-specific vocabulary; generic Fleet core không hardcode năm loại OTel thành universal enum cho mọi runtime.

### 3.3. Add Integration — Redis example

```mermaid
flowchart TD
    A[Select configuration draft] --> B[Browse Integration Catalog]
    B --> C[Choose Redis Monitoring]
    C --> D[Inspect compatibility and prerequisites]
    D --> E[Fill dynamic parameters]
    E --> F[Validate parameter values]
    F --> G[Render native component fragment]
    G --> H[Compose into selected metrics pipeline]
    H --> I[Validate full native configuration]
    I --> J[Preview graph and diff]
    J --> K[Save configuration revision]
    K --> L[Select targets / preview / confirm deployment]
    L --> M[Observe per-target result and telemetry evidence]
```

Operator nhập endpoint (ví dụ localhost:6379 nếu service có thể truy cập từ Agent), collection interval, authentication reference nếu cần, chọn pipeline. Native config được render và compose; Operator vẫn có thể xem/sửa YAML. Catalog không tự suy ra localhost đúng cho mọi Docker/network setup.

### 3.4. Edit Pipeline — component-centric workflow

```mermaid
flowchart TD
    A[Open OTel Configuration Editor] --> B[Choose signal pipeline]
    B --> C[Inspect existing components]
    C --> D[Add / Edit / Remove / Reorder]
    D --> E[Pick definition and fill parameters if needed]
    E --> F[Runtime-specific composition]
    F --> G[Validate references, order, compatibility and security]
    G --> H{Valid?}
    H -->|No| D
    H -->|Yes| I[Preview native diff]
    I --> J[Save revision and deploy through shared workflow]
```

UI concept:

```text
Configuration: Host Monitoring (Draft)
Signal pipeline: metrics

Receivers          Processors (ordered)     Exporters
hostmetrics   ─┐   memory_limiter           otlp/gateway [protected]
docker_stats ──┼─> resource ─> batch ─────> OTLP Gateway
redis/cache  ─┘    [+ Add] [Reorder]

[Component Catalog] [Integration Catalog] [Native YAML]
[Validate] [Preview diff] [Save revision] [Deploy]
```

Sơ đồ chỉ minh họa control placement; thứ tự thực tế là memory_limiter → resource → batch. Operator có thể thêm filter, sửa batch, đổi processor order hoặc thêm exporter trong scope được phép. OTel processors được thực thi theo thứ tự khai báo. Receiver/exporter fan-in/fan-out, connector cross-pipeline và extension activation cần runtime-specific semantics, không ép graph thành một đường thẳng.

### 3.5. Integration lifecycle

| Action | Expected behavior |
|---|---|
| Add | Compose native configuration cho integration mới |
| Edit | Thay parameters hoặc component settings đã được xác định |
| Enable / Disable | Thay native config/wiring theo semantics runtime; không giả định universal enabled flag |
| Remove | Loại bỏ phần config thuộc integration, không xóa shared component còn referenced |
| Inspect | Xem desired/effective config và report evidence |
| Verify | Xác minh telemetry thực sự đến data plane |

Mọi thao tác thay đổi đi qua configuration draft/revision và Deployment Management. Disable/remove không đồng nghĩa uninstall receiver binary hay xóa dữ liệu đã lưu.

### 3.6. Integration Definition có thể chứa nhiều components

```mermaid
flowchart TD
    I[PostgreSQL Monitoring Integration]
    I --> R1[PostgreSQL Receiver]
    I --> R2[Filelog Receiver]
    I --> P1[Resource Processor]
    I --> P2[Filter Processor]
    R1 --> P1 --> M[Metrics pipeline destination]
    R2 --> P2 --> L[Logs pipeline destination]
```

Đây là integration minh họa, không khẳng định PostgreSQL logs luôn có file access hoặc path giống nhau. Có thể reuse các Component Definitions trong nhiều Integration Definitions; không duplicate parameters/template nếu có thể compose an toàn.

### 3.7. Live Configuration Preview — kiểm tra tác động trước deploy

Operator muốn thêm Filter Processor để loại bỏ DEBUG logs, hoặc Transform Processor để chuẩn hóa attributes. Native validation chỉ cho biết config có hợp lệ hay không; Live Preview giúp hiểu **dữ liệu sẽ thay đổi thế nào** trên sample được chọn.

| Input (sample logs) | Output với draft filter bỏ DEBUG |
|---|---|
| INFO — Application started | Retained |
| DEBUG — Processing request | Dropped |
| ERROR — Database timeout | Retained |
| DEBUG — Cache lookup | Dropped |
| WARN — High memory usage | Retained |

Kết quả minh họa: 5 records đầu vào, 3 đầu ra, 2 bị loại (40% trên mẫu này). Không suy rộng tỷ lệ đó ra toàn bộ production traffic.

```mermaid
flowchart TD
    A[Edit draft component] --> B{Select sample source}
    B -->|Manual or fixture| C[Sample telemetry]
    B -->|Authorized live sample| S[Request Agent snapshot]
    S --> C
    C --> E[Execute supported draft in isolation]
    A --> E
    E --> V[Before and after / diagnostics]
    V --> Q{Satisfied?}
    Q -->|No| A
    Q -->|Yes| R[Save immutable revision - Capability 03]
    R --> D[Confirm deployment - Capability 05]
```

UI concept: tại Configuration Editor, chọn processor/pipeline stage, chọn signal và sample source, xem sample origin/capture time, sửa draft, chạy preview, đối chiếu input/output và errors. Với live snapshot, cần chỉ rõ Agent và capture point. Khi mẫu stale hoặc không đủ dữ liệu, hiển thị rõ; có thể dùng fixture thay thế. Preview không tự save revision hay deploy.

| Feature | Capability owner |
|---|---|
| Native YAML, graph projection, diff, revision | 03 — Configuration Management |
| Guided component edit, isolated preview, before/after | 04 — Component & Integration Management |
| Preview target/diff, confirm and deliver changes | 05 — Deployment Management |
| Inspect actual runtime sample / diagnose running pipeline | 07 — Troubleshooting & Diagnostics (reuse snapshot when supported) |
| Permission, redaction, audit and retention | 08 — Governance & Audit |

## 4. Functional Requirements

| ID | Requirement | Priority | Story |
|---|---|---|---|
| CI-FR01 | Declarative Component Catalog | Must have | US01, US11 |
| CI-FR02 | Declarative Integration Catalog | Must have | US01, US11 |
| CI-FR03 | Runtime/OS/version/required component compatibility | Must have | US02 |
| CI-FR04 | Parameter schema và validation | Must have | US03, US11 |
| CI-FR05 | UI schema và dynamic form rendering | Must have | US03, US11 |
| CI-FR06 | Native configuration template rendering | Must have | US03, US07 |
| CI-FR07 | Add/edit/remove components | Must have | US04 |
| CI-FR08 | Pipeline composition và processor reordering | Must have | US05 |
| CI-FR09 | Add/edit/disable/remove integrations theo runtime support | Must have | US06 |
| CI-FR10 | Validate composed bundle, preview native diff, save revision | Must have | US07 |
| CI-FR11 | Reusable component bundles | Should have | US01, US10 |
| CI-FR12 | Discovery integration và monitoring gap detection | Should have | US08 |
| CI-FR13 | Integration health/telemetry evidence view | Should have | US09 |
| CI-FR14 | Runtime Extension Contract + Runtime Registry | Must have (engineering) | US12 |
| CI-FR15 | Shared Toolkit + contract test kit | Must have (engineering, incremental) | US11–13 |
| CI-FR16 | Advanced drag-and-drop visual builder | Future | US04, US05 |
| CI-FR17 | Custom catalog import / third-party plugin distribution | Future | US11, US12 |
| CI-FR18 | Automatic discovery-to-configuration policy | Future | US08 |
| CI-FR19 | Preview với sample telemetry nhập thủ công/fixture | Should have | US14 |
| CI-FR20 | Execute supported draft processors trong isolated environment | Should have | US14 |
| CI-FR21 | Before/after visualization, counts và diagnostic results | Should have | US14 |
| CI-FR22 | Live telemetry snapshot từ Agent/capture point được authorize | Advanced | US15 |
| CI-FR23 | Bounded in-memory buffer và on-demand retrieval | Advanced | US15 |
| CI-FR24 | Adaptive snapshot collection theo workload | Future | US15 |

Priority reflects agreed product direction, not a release deadline. UI/API share authorization and validation; US10 is cross-cutting documented API access. Monitoring Gap Detection cần discovery, configuration và telemetry evidence, không chặn native component editing khi chưa có data source.

### 4.1. Business Rules

- Native configuration là source of truth; catalog/template/graph không được trở thành desired config song song.
- Definitions là versioned metadata/template/schema; lưu revision native output không phụ thuộc việc definition sau này thay đổi. Provenance/version pinning là design đề xuất cần contract.
- Parameter schema validation không thay thế native config validation; server phải kiểm tra lại, không tin client.
- Template rendering không nối chuỗi YAML tùy ý từ input. Validate identifiers, serialize/escape typed values theo native format; không chạy arbitrary code từ definition.
- Composition xử lý component IDs, references, signal compatibility, processor order, shared component dependencies, connectors, extensions và conflicts.
- Không xóa hoặc mutate component dùng chung ngoài phạm vi operation. Không sửa protected settings trái phép.
- Preserve unknown/custom native config hoặc yêu cầu Native Mode nếu không thể edit an toàn.
- Catalog availability, runtime component availability, configured state và telemetry delivery là các dimension độc lập.
- Dynamic forms chỉ expose operation/runtime được hỗ trợ và authorize; future runtime không hiển thị như supported.
- Mọi config change dùng chung Configuration Management + Deployment Management; không tạo integration-specific delivery engine.
- Live Preview không mutate production pipeline, desired assignment, revision hoặc deployment state. Việc provision snapshot capability ban đầu (nếu cần) là một thay đổi config có authorization và deployment riêng.
- Preview chỉ chạy scope hỗ trợ, giới hạn resource/time/input size; không chạy receivers/exporters production hoặc cho phép external network/side effects tùy ý. Stateful processors cần evidence và execution semantics phù hợp; unsupported cases phải báo rõ.
- Snapshot là telemetry nhạy cảm: authorization theo Agent/scope, redaction, giới hạn payload, TTL, concurrency/rate, audit metadata và không log raw payload mặc định. Sample missing/stale không được biểu diễn là zero traffic.
- Preview success không chứng minh native config hoàn chỉnh hợp lệ, runtime healthy hay telemetry delivery thành công. Deployment validation và verification vẫn bắt buộc.

## 5. System Design — logical components

| Requirement | Component | Responsibility |
|---|---|---|
| CI-FR01/02/03 | Component & Integration Catalog | Load, validate, list definitions, compatibility metadata |
| CI-FR04/05 | Parameter Schema Validator / Dynamic Form Engine | Typed input and generic UI controls |
| CI-FR06 | Template Renderer | Render runtime-native fragments từ validated input |
| CI-FR07/08/09 | Configuration Composer (runtime-specific) | Apply typed change, wiring, references, dependencies, conflicts |
| CI-FR10 | Runtime Handler / Configuration Management | Validate full config, diff, revision |
| CI-FR12/13 | Monitoring Gap Detector | Compare discovered resources, config and telemetry evidence |
| CI-FR14/15 | Runtime Registry / Contracts / Shared Toolkit | Resolve runtime implementation, shared utilities and tests |
| CI-FR16 | UI Renderer / shared Graph Canvas | Runtime-specific visualization and advanced editing when supported |

```mermaid
flowchart TD
    UI[Configuration Editor] --> CAT[Component and Integration Catalog]
    CAT --> FORM[Dynamic Form Engine]
    FORM --> VAL[Parameter validation]
    CAT --> T[Native Template Renderer]
    VAL --> T
    T --> FRAG[Native config fragment]
    FRAG --> COMP[Runtime-specific Configuration Composer]
    OLD[Existing native draft] --> COMP
    COMP --> V[Full configuration validation and diff]
    V --> R[Configuration Registry / Revision]
    R --> D[Deployment Manager]
    D --> P[OpAMP Adapter]
    P --> A[Agent / Supervisor]
```

Không cần hai Catalog engines. Component và Integration definitions có thể dùng chung loader, schema validator, template renderer, diagnostic model và form engine; integration orchestration có thể gọi nhiều component composition operations. Logical boxes không bắt buộc separate package/service.

### 5.1. Declarative definition model

| Part | Responsibility |
|---|---|
| Metadata | Stable definition ID, name, version, category, description, runtime namespace |
| Compatibility | Distribution/version/OS, required components, prerequisites, signal support |
| Parameter Schema | Type, required fields, default, constraints, secret reference type |
| UI Schema | Labels, help, input widget/order/grouping, conditional display if supported |
| Native Template | Runtime-native config fragment hoặc typed generation input |
| Composition Rules | Cách đưa fragment vào config/pipeline, operation semantics and conflicts |

JSON Schema là candidate cho parameter schema, chưa chốt version/implementation. UI schema không phải authorization. Template engine và exact composition contract còn mở.

Ví dụ simplified Redis Integration Definition (illustrative; không phải final DSL):

```yaml
id: redis
name: Redis Monitoring
version: 1.0.0
category: database
runtime: opentelemetry-collector
requirements:
  components: [redis]
parameters:
  endpoint:
    type: string
    required: true
    default: localhost:6379
  collection_interval:
    type: string
    enum: [10s, 30s, 60s]
    default: 30s
ui:
  endpoint:
    label: Redis endpoint
  collection_interval:
    label: Collection interval
template:
  file: redis.yaml.tmpl
```

`redis.yaml.tmpl` (syntax minh họa từ thảo luận, chưa chọn template engine):

```yaml
receivers:
  redis/{{ .instance_id }}:
    endpoint: "{{ .endpoint }}"
    collection_interval: "{{ .collection_interval }}"
```

Không copy template này nguyên trạng vào production: input cần được encode an toàn theo YAML và instance ID validate. Secret values nên dùng reference được provision riêng; ví dụ `${env:REDIS_PASSWORD}` chỉ có tác dụng nếu runtime/environment hỗ trợ và secret đã tồn tại. Composition rules sẽ quyết định native IDs, pipeline attachment, dependencies, conflict handling. Không giả định template tự làm tất cả các việc đó.

Sau khi render với instance ID `cache`, endpoint `localhost:6379`, interval `30s`:

```yaml
receivers:
  redis/cache:
    endpoint: localhost:6379
    collection_interval: 30s
```

Đây là fragment, chưa active receiver. Composer phải thêm `redis/cache` vào đúng pipeline và validate toàn bộ config. Có thể generate bằng structured YAML nodes thay vì textual templates nếu an toàn hơn; lựa chọn implementation chưa chốt.

### 5.2. Developer workflow — thêm một definition

```text
runtimes/opentelemetry/catalog/
├── components/
│   ├── redis/
│   │   ├── definition.yaml
│   │   └── config.yaml.tmpl
│   └── batch/
│       ├── definition.yaml
│       └── config.yaml.tmpl
└── integrations/
    ├── redis-monitoring/
    │   └── definition.yaml
    └── postgresql-monitoring/
        └── definition.yaml
```

Developer khai báo definition + template/refs, cung cấp fixtures, chạy catalog/render/composition tests, đăng ký catalog qua build-time wiring. Simple definition không cần endpoint mới, UI form riêng, domain modification hoặc OpAMP modification. Complex integration có thể cần runtime-specific composition handler; không ép mọi case vào template language.

## 6. Runtime Extension Architecture — shared contracts and toolkit

Đã thống nhất: runtime có bộ contract và công cụ chung, tránh mỗi vendor viết một kiểu. OTel là reference implementation; chỉ trích xuất abstractions thực sự dùng được. Không cần dynamic plugin framework, external SDK, universal config DSL hoặc empty vendor packages.

```mermaid
flowchart TD
    F[Generic Fleet Core] --> C[Runtime Extension Contracts]
    C --> R[Runtime Registry]
    R --> O[OpenTelemetry Handler - implement]
    R -.-> V[Other runtime handlers - deferred]
    O --> T[Shared Toolkit]
    V -.-> T
    O --> CAT[OTel Catalog Definitions]
    V -.-> CAT2[Runtime-specific Definitions]
    F --> P[Protocol Adapter Boundary]
    P --> OP[OpAMP - implement]
    P -.-> OTHER[Other delivery adapters - deferred]
```

Runtime Handler và Protocol Adapter độc lập. Generic core gọi handler qua capability ports; handler không phải owner revision/deployment và không tự gửi config tới Agent. Protocol adapter encode/decode, deliver intent và normalize reports, không parse OTel pipeline semantics.

### 6.1. Runtime Extension Contract (logical ports)

| Interface / port | Responsibility |
|---|---|
| RuntimeProvider | Runtime Profile và compatibility metadata |
| ConfigParser | Interpret native files khi cần |
| ConfigValidator | Native semantics, target compatibility, diagnostics |
| ConfigComposer | Apply typed config changes |
| ConfigRenderer | Render native bundle |
| ConfigViewProvider | Structured projection, graph hoặc runtime-specific view |
| CatalogProvider | Supply component/integration definitions |

Interface names minh họa, chưa freeze Go API. Không tạo một interface khổng lồ hoặc bắt tất cả runtime implement methods không hỗ trợ. Runtime Registry resolve registered capabilities; operation eligibility còn phụ thuộc reported Agent capability và authorization.

```go
// Illustrative only: types and packages are not finalized.
type RuntimeProvider interface {
    Profile() RuntimeProfile
}

type ConfigValidator interface {
    Validate(ctx context.Context, bundle ConfigBundle,
        target RuntimeTarget) (ValidationResult, error)
}

type ConfigComposer interface {
    Compose(ctx context.Context, bundle ConfigBundle,
        change ConfigChange) (ConfigBundle, error)
}

type ConfigViewProvider interface {
    Describe(ctx context.Context, bundle ConfigBundle) (ConfigView, error)
}
```

ConfigChange không mặc định là universal OTel operation schema. Generic envelope có thể chứa runtime-specific typed change; exact model để technical design. Consumer-owned ports, dependency direction và error model cần chốt dựa trên OTel reference use cases.

### 6.2. Shared Toolkit

| Utility | Purpose | Boundary |
|---|---|---|
| Configuration Bundle | Named files/raw content | Generic data representation |
| Schema Validator | Validate typed parameters/definitions | Shared constraints, not native semantics |
| Template Renderer | Generate config fragments | Safe encoding, runtime-specific template |
| Catalog Loader | Load and validate definitions | Registry and metadata, not binary installation |
| YAML/JSON Utilities | Parse/serialize safe structured data | Not universal merge engine |
| Configuration Diff | Generic content diff, redaction hooks | Semantic diff may be runtime-specific |
| Digest Generator | Deterministic content hash | Not deployment correlation |
| Diagnostic Model | Common errors/warnings with field/file references | Runtime supplies actual evidence |
| Secret Reference | Represent reference without plaintext | Provisioning and secret authorization separate |
| Runtime Test Kit | Shared contract tests and fixtures | Does not replace real runtime interoperability tests |

Build incremental toolkit alongside OTel use cases. Avoid a general-purpose helper framework before working end-to-end implementation. Shared modules must not import a specific runtime; shared abstractions are introduced only when needed.

### 6.3. Frontend extension contract

| Shared UI Toolkit | Runtime-specific responsibility |
|---|---|
| Native Code Editor | Syntax/language support by runtime |
| Dynamic Form Engine | Parameter/UI schema and typed changes |
| Configuration Diff Viewer | Native/semantic diff supplied by handler |
| Graph Canvas | OTel pipeline graph or other runtime graph semantics |
| Catalog Browser | Runtime profile, compatibility and definitions |
| Diagnostics Viewer | Validation result and field paths |
| Deployment Preview | Generic target and change information |

Frontend chooses available editor based on registered runtime profile and server-provided capability metadata. Unknown/native-only runtime must not fake graph support. View metadata does not grant mutation permission. Server validates config edits independently.

### 6.4. Runtime extension examples (deferred)

| Runtime | Native format / model | Handler and UI | Delivery possibility (not verified) |
|---|---|---|---|
| OTel Collector | YAML; receivers/processors/exporters/connectors/extensions | OTel handler, pipeline graph | Native Supervisor + OpAMP |
| Fluent Bit | YAML/classic; inputs/filters/outputs, tags/routes | Native parser/composer, route view | Compatible edge adapter/hot reload integration |
| Grafana Alloy native | Alloy component syntax, references | Alloy parser/composer, component graph | Compatible remote management mechanism |
| Alloy OTel Engine | OTel YAML where supported | Potential reuse of OTel handler with profile-specific validation | OpAMP compatibility requires real tests |
| Datadog Agent | YAML/multiple files, settings/integrations | Settings and integration editor | Vendor Fleet API or compatible edge adapter |

Metadata/parameter schema/forms can be shared. Runtime-specific composition cannot be shared just because two formats use YAML. Other runtimes are not supported claims; availability of a vendor API or reload feature is not proof of direct OpAMP compatibility. No new vendor research or test in this document generation.

### 6.5. Structure illustration (not frozen)

```text
runtimes/
├── contracts/
├── registry/
├── toolkit/
│   ├── configbundle/
│   ├── schema/
│   ├── template/
│   ├── catalog/
│   ├── diff/
│   ├── diagnostics/
│   └── testkit/
└── opentelemetry/
    ├── provider.go
    ├── parser/
    ├── validator/
    ├── composer/
    ├── visualization/
    └── catalog/
        ├── components/
        └── integrations/

protocols/
└── opamp/
```

Không tạo tất cả folder/file trước khi có implementation cần thiết. Structure cuối cùng phải khớp coding policy và modular monolith hiện tại; không yêu cầu tách service hoặc rewrite Telemetry Agent. Source-code extension với build-time wiring là scope hiện tại.

### 6.6. Runtime Contract Test Kit

| Test | Expected property |
|---|---|
| Catalog validation | Invalid ID/schema/template reference rejected |
| Parameter validation | Invalid/missing typed value rejected, UI and server consistent |
| Template rendering | Native output correct, input encoded safely |
| Round-trip / edit preservation | Preserve semantics outside changed scope, fallback if unsupported |
| Composition | No dangling reference, duplicate conflicting ID or accidental shared-component deletion |
| Determinism | Same defined input and version gives consistent output |
| Protected configuration | Reject unauthorized changes; no secret disclosure |
| Diagnostics | Structured useful errors and warnings |
| Registration | Runtime Registry resolves available capabilities, rejects unsupported ones |
| Interoperability | Real compatible Agent accepts, applies, reports and recovers |

Contract tests do not prove runtime compatibility. Use AR-IMMS Telemetry Agent and standalone OTel + Supervisor E2E as two target profiles; only publish tested support. No Datadog mock success claim as evidence of native compatibility.

## 7. Monitoring Coverage and AR-IMMS discovery

```mermaid
flowchart TD
    A[Telemetry Agent discovery evidence] --> G[Monitoring Gap Detector]
    C[Desired and reported configuration] --> G
    T[Observability data-plane evidence] --> G
    G --> S[Coverage and suggested integration]
    S --> O[Operator review]
    O --> I[Guided integration edit]
    I --> D[Shared configuration and deployment flow]
```

| Evidence | Answers |
|---|---|
| Discovery | Có service/resource nào tồn tại? |
| Configuration | Có component và pipeline nào được cấu hình cho service đó? |
| Telemetry | Dữ liệu phù hợp có thực sự đến backend và đủ mới không? |

| Status (UI example) | Meaning |
|---|---|
| Not configured | Có discovered resource và đủ evidence chưa có matching config |
| Configured — unverified | Config evidence có nhưng chưa đủ data-plane confirmation |
| Collecting | Telemetry evidence tương ứng đủ mới |
| Collection error | Có evidence lỗi thu thập/export phù hợp |
| Unknown / stale | Không đủ evidence mới để kết luận |

Ví dụ Node-01 chạy Redis và PostgreSQL. Discovery xác định Redis tồn tại, effective config chưa có Redis receiver tương ứng, Operator thấy suggested integration. PostgreSQL đã configured nhưng có auth error; đó không phải cùng loại gap. Không tự kết luận service đang tồn tại chỉ vì receiver available.

AR-IMMS Agent giữ Inventory/Discovery, local dependencies và Monitoring Profile nếu còn phục vụ nghiệp vụ. Monitoring Profile là AR-IMMS-specific discovery/matching intent, không phải Fleet native config format. Fleet có thể sử dụng evidence để gợi ý integration; Core enrich Asset Association và workload context; Observability Platform cung cấp evidence telemetry. Standalone OTel không bắt buộc implement discovery. Cơ chế report/mapping resource identity và chuyển đổi local reconciliation sang remote-managed authority còn mở; không cho hai writer ghi đè cùng scope.

### 7.1. Live Preview — Snapshot và isolated execution (design direction)

Từ nghiên cứu Bindplane do người dùng cung cấp: Snapshot Processor giữ bản sao telemetry trong RAM và trả mẫu khi được yêu cầu; Transform Agent là môi trường thực thi cô lập áp dụng draft processor. Nghiên cứu mô tả continuous/on-demand adaptive mode để hạn chế overhead. Các threshold cụ thể trong tài liệu nghiên cứu không phải requirement của AR-IMMS, chưa được kiểm chứng lại.

```mermaid
flowchart LR
    subgraph Edge[Production Agent]
        R[Receiver] --> S[Snapshot capture point] --> P[Production processors] --> X[Exporter]
        S -. Bounded copy .-> B[RAM sample buffer]
    end
    B -. Authorized on-demand retrieval .-> F[Fleet preview workflow]
    U[Operator draft and sample selection] --> F
    M[Manual sample / fixture] --> F
    F --> E[Isolated preview execution]
    E --> V[Before / after and diagnostics]
    V --> U
```

Diagram là logical data flow, không chốt service/package, transport extension hoặc vị trí chạy executor. Preview Executor và Snapshot Provider là extension responsibilities đề xuất, có thể dùng chung Runtime Toolkit theo nhu cầu thực tế. Không yêu cầu mọi runtime cung cấp live snapshot.

| Responsibility | Direction |
|---|---|
| Snapshot capture | Copy bounded telemetry tại điểm đã được cấu hình; không thay đổi dữ liệu gốc hoặc block luồng chính khi buffer đầy |
| Snapshot retrieval | On-demand, scoped request, timeout, response size cap; trả capture timestamp, signal, source/capture point, truncation/freshness metadata |
| Preview execution | Dùng implementation OTel thực tế tương thích version; execute draft trên bản sao, không reimplement processor semantics; sandbox, quota, timeout, no production side effects |
| Preview UI | Input/output records, counts, errors, metadata, stale/truncated indicators; không coi sample là toàn bộ traffic |
| Security | Authorize capture/retrieval/preview, redact trước khi truyền nếu phù hợp, short-lived samples, audit metadata; bảo vệ cả config và telemetry secrets |

**Phạm vi ưu tiên:** (1) manual/fixture sample + isolated processor execution + before/after; (2) live snapshot với continuous bounded buffer + on-demand retrieval nếu compatible, đủ điều kiện bảo mật; (3) adaptive collection khi workload thật sự cần. Buffer nên bounded cả record count và bytes; không chốt 100 records hay threshold của Bindplane. Không liên tục stream telemetry sample lên Fleet; primary telemetry vẫn đi qua data plane. Không biến Fleet thành telemetry storage.

OpAMP không mặc định cung cấp snapshot retrieval. Nếu dùng OpAMP, cần supported extension/custom message contract và client implementation; kiểm tra capability, message limits, identity/session fencing, version/compatibility và license của snapshotprocessor trước reuse. Không khẳng định native Supervisor hiện tại có tính năng này. Không yêu cầu redesign Agent; chỉ thêm capture/transport support nếu phase live snapshot được chọn. Capability 07 có thể tái sử dụng snapshot evidence nhưng không sở hữu preview của draft.

## 8. Acceptance scenarios (proposed)

| Scenario | Expected behavior |
|---|---|
| Browse catalog | Chỉ hiển thị rõ supported/unsupported/unknown theo target evidence |
| Add Redis through form | Render native receiver và attach đúng metrics pipeline |
| Add batch/filter processor | Preserve selected processor order and unrelated config |
| Remove shared processor | Block or handle references explicitly; no dangling reference |
| Add connector | Validate both pipeline roles and signal compatibility |
| Enable extension | Configure and activate per native semantics, enforce protected scope |
| Missing component binary | Target not eligible; do not silently install software |
| Malicious/invalid parameter | Reject or safely encode; cannot inject arbitrary config |
| Unknown/custom native fields | Preserve or require Native Mode |
| Integration with secret reference | No plaintext secret in form preview, diff or audit |
| Add a simple definition | No new endpoint or dedicated UI form required |
| Runtime handler not registered | Unsupported; no fake support or auto delivery |
| Configured but no telemetry | Show unverified/unknown or evidence-based error |
| Standalone OTel lacks discovery | Native/catalog editing still works |
| Definition upgraded | Old revision content remains immutable; explicit edit to adopt new definition |
| Preview sample with draft filter | Input/output and dropped count reflect sample; production config and desired state unchanged |
| Preview unsupported processor / signal | Explicit unsupported result; no fake simulation |
| Stateful processor / insufficient sample | Explain limitations or reject unsupported execution; no production side effects |
| Live snapshot unavailable, stale or truncated | Show evidence metadata and limits; manual sample fallback |
| Snapshot/preview exceeds budget | Bound resources, return safe diagnostic; primary telemetry unaffected under tested conditions |
| Unauthorized or sensitive snapshot | Deny unauthorized requests, enforce redaction/retention, no raw payload in audit by default |

Acceptance targets only, not executed tests. Coverage, multi-runtime extension and advanced editor acceptance depend on chosen release scope.

## 9. Decisions and open design questions

| Decision | Status |
|---|---|
| Rename Capability 04 to Component & Integration Management | Agreed |
| Declarative Component and Integration Catalog | Agreed |
| Parameter Schema + UI Schema + Dynamic Form | Agreed |
| Native Templates and runtime-specific Composition | Agreed |
| Native configuration source of truth | Agreed |
| Shared Runtime Extension Contract and Toolkit | Agreed direction |
| Runtime Registry and OTel reference implementation | Agreed direction |
| Contract Test Kit and frontend shared toolkit | Agreed direction |
| OpenTelemetry + OpAMP implementation only | Agreed scope |
| Other vendor adapters, dynamic plugins, external SDK | Deferred |
| Universal configuration/integration DSL | Rejected |
| Live Configuration Preview thuộc Capability 04 | Agreed |
| Manual sample and isolated execution before advanced live snapshot | Proposed priority, consistent with discussion |
| Bounded buffer + on-demand retrieval for mini DC | Proposed implementation direction, not verified |
| Adaptive snapshot collection | Deferred |
| Exact schema, interfaces, persistence and UI contracts | Open |

Open questions:

- Definition schema/version, JSON Schema dialect, UI schema, safe renderer and import/trust policy.
- Component/Integration Instance representation and provenance across native edits, revisions and definition upgrades.
- Runtime capability evidence, required-component catalog source, compatibility and exact native validation tooling.
- Typed config changes, composition rules, component ID allocation, shared references, protected settings, graph projection and round-trip guarantees.
- Integration discovery/reporting, resource identity mapping and telemetry verification across Core/Fleet/Agent/data plane.
- Secret provisioning, redaction, authorization and audit of catalog/config operations.
- Scope of Runtime Registry/ports/toolkit, contract test fixture format and frontend extension contract.
- Preview-supported signals/processors, compatible isolated executor, runtime version matching, stateful semantics, isolation/resource budgets and failure behavior.
- Snapshot capture points, buffer limits, freshness, transport extension and message format, redaction, access control, retention and audit; verify implementation and license before reuse.

## 10. Conclusion

Capability 04 cung cấp bộ công cụ trực quan để xây dựng native configuration, không chỉ cho monitoring integrations mà còn cho toàn bộ OTel pipeline. Component definitions và Integration definitions dùng chung schema/template/form tooling. Runtime Handler hiểu native semantics; generic Fleet core quản lý lifecycle và delivery; OpAMP là protocol adapter hiện tại.

Live Configuration Preview bổ sung khả năng kiểm tra tác động của draft trên sample telemetry trước khi triển khai; nó khác configuration diff, deployment preview và diagnostics của production runtime.

**Next:** [Capability 05 — Deployment Management](05-deployment-management.md) (preview, confirm, per-target execution, correlation, offline/reconnect, retry/cancel/rollback, failure handling). Logical component decomposition và implementation contracts sẽ được review kỹ ở technical design.

## References (kế thừa nghiên cứu trước)

- [Bindplane documentation](https://docs.bindplane.com/)
- [OpenTelemetry Collector configuration](https://opentelemetry.io/docs/collector/configuration/)
- [OpenTelemetry Collector Contrib](https://github.com/open-telemetry/opentelemetry-collector-contrib)
- [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/)
- [Datadog Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/)
- [Fluent Bit documentation](https://docs.fluentbit.io/manual/)
- [Grafana Alloy documentation](https://grafana.com/docs/alloy/latest/)
- User-provided Live Preview/Snapshot research: `Pasted text(20261206-125005).txt`, sections 1–5; [snapshotprocessor package reference](https://pkg.go.dev/github.com/dynatrace/dynatrace-bindplane-otel-contrib/processor/snapshotprocessor). Đây là reference do người dùng cung cấp, không phải kết quả kiểm chứng version/license mới.
- Baseline v0.2 và discussion Capability 03–04. References giữ để tra cứu; không phải nguồn vừa được kiểm chứng lại.

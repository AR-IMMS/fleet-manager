# Fleet Manager — Product & Architecture Overview

> **Status:** v0.2 foundation — capability index refreshed 2026-12-06 (OpenTelemetry-first)
> **Purpose:** Lưu ngữ cảnh sản phẩm, nguyên tắc thiết kế, phạm vi capability và kiến trúc định hướng để tránh context drift trong các buổi thiết kế tiếp theo.
> **Audience:** Product/solution architect, DevOps Engineer, backend engineer, AI coding agent.

Tài liệu này giữ nền tảng product overview v0.2. Đã phân tích và tài liệu hóa đủ 8 capability; xem [tracker](fleet-design-progress.md), [Glossary v0.3](00-fleet-glossary.md) và [SA](../architecture/solution-design/README.md). Các phần logical design và implementation snapshot cũ là historical context, không phải mô tả code hiện tại. Khi khác nhau, dùng capability document mới nhất và SA cho target direction; shared contracts đã được duyệt vẫn có thẩm quyền đối với cross-system boundaries.

## 1. Product vision

**Fleet Manager is an extensible, API-first fleet management platform for OpenTelemetry-based agents, built on open standards and designed for future multi-vendor integration.**

Fleet Manager giúp DevOps Engineer (Operator) quản lý tập trung các telemetry agent mà không cần SSH vào từng host để kiểm tra, thay đổi cấu hình hoặc thực hiện các thao tác bảo trì thường xuyên.

Fleet Manager giữ domain quản lý độc lập với AR-IMMS và observability backend. Phạm vi thực hiện và kiểm chứng hiện tại tập trung vào OpenTelemetry Collector và OpAMP. Hỗ trợ vendor khác là hướng mở rộng bằng code, không phải yêu cầu release hiện tại hay tuyên bố tương thích.

### 1.1. Scope decision — OpenTelemetry-first, extensible by design

| Dimension | Baseline v0.2 |
|---|---|
| Product | Quản lý tập trung telemetry agents dựa trên OpenTelemetry |
| Management protocol | OpAMP là implementation duy nhất được ưu tiên hiện tại |
| Runtime targets | AR-IMMS Telemetry Agent + native Supervisor; standalone OTel Collector + compatible Supervisor là target kiểm chứng thứ hai |
| Native config | OTel YAML, lưu dưới dạng versioned native bundle |
| Visualization | OTel Pipeline Graph read-only trước, native editor; guided editing mở rộng sau |
| Developer extensibility | Runtime Handler, Protocol Adapter và runtime-specific UI; extension bằng source code và build-time wiring |
| Out of scope | Datadog/Fluent Bit adapter, universal DSL, dynamic plugin loader/SDK/marketplace, feature parity đa vendor |

**Extensibility ≠ Compatibility.** Boundary có thể mở rộng không chứng minh runtime khác chạy được. Chỉ đưa runtime/operation vào danh sách supported sau khi kiểm chứng compatibility, authentication, behavior và recovery. Hai target OTel nêu trên là mục tiêu kiểm thử, không phải kết quả chứng nhận.

### 1.2. End user và các bên tích hợp

| Actor | Nhu cầu |
|---|---|
| DevOps Engineer / Operator | Quan sát, cấu hình, quản lý Agent, thực hiện thay đổi an toàn |
| Fleet Administrator | Quản lý quyền truy cập, credentials, runtime hỗ trợ và audit |
| External automation / platform | Sử dụng Management API và nhận integration events |
| Agent / Supervisor | Kết nối, nhận ý định quản lý, thực thi và báo cáo trạng thái |

Tên actor Fleet Administrator là phân vai logic đề xuất; chưa phải role/RBAC contract cuối cùng.

### 1.3. Product value

| Giá trị | Kết quả mong muốn đối với Operator |
|---|---|
| Operational Efficiency | Giảm số lần truy cập host và số thao tác thủ công lặp lại |
| Operational Reliability | Giảm rủi ro khi cấu hình/nâng cấp; biết target nào lỗi; có khả năng khôi phục |
| Monitoring Coverage | Biết Agent đang thu thập gì và phát hiện khoảng trống giám sát khi có đủ evidence |
| Freedom of Choice | Tận dụng OTel runtime tương thích và lựa chọn observability backend phù hợp; vendor khác là hướng mở rộng |
| Governance | Biết ai đã thay đổi gì, phạm vi ảnh hưởng và kết quả |

### 1.4. Product boundaries

Fleet Manager quản lý telemetry agent và hoạt động thu thập telemetry, không phải hệ thống quản trị OS, remote desktop, điều khiển phần cứng, quản lý Docker/Kubernetes tổng quát hoặc lưu trữ metrics/logs/traces.

Fleet có thể cung cấp thông tin trạng thái Agent để hỗ trợ monitoring, nhưng không thay thế observability platform. AR-IMMS vẫn sở hữu nghiệp vụ tài sản, sự cố, bảo trì, ticket và AI/MR hỗ trợ vận hành.

## 2. User problems và architecture drivers

| User problem | Năng lực cần thiết | Driver kiến trúc |
|---|---|---|
| Không biết Agent nào tồn tại và Agent nào lỗi | Inventory & observations | Stable identity, fresh reported state |
| Mất thời gian đưa Agent vào quản lý | Onboarding & enrollment | Runtime-aware onboarding, authenticated enrollment |
| Phải SSH để sửa config | Remote configuration | Native config delivery, outbound Agent connection |
| Agent có distribution/version và capability khác nhau; muốn mở rộng runtime sau này | OTel interoperability trước | Capability-based interfaces, runtime/protocol extension boundaries |
| Dịch vụ chưa được giám sát | Integration management | Discovery evidence + configuration evidence |
| Thay đổi hàng loạt khó theo dõi | Deployment management | Durable per-target execution, partial failure handling |
| Config không đồng nhất | Configuration policies | Desired state, reconciliation, conflict handling |
| Nâng cấp lỗi khiến monitoring ngừng | Lifecycle management | Compatibility, edge recovery, rollback |
| Khó debug Agent từ xa | Diagnostics | Allowed operations, redaction, artifact lifecycle |
| Không biết ai sửa gì | Governance & audit | Authorization, audit trail, accountability |
| Fleet outage ảnh hưởng monitoring | Runtime autonomy | Control/Data Plane separation |
| Nền tảng khác muốn dùng Fleet | Open integration | Stable API, consumer authorization, event boundary |

## 3. Capability map và trình tự phân tích

Mỗi capability phải được phân tích theo chuỗi:

```mermaid
flowchart LR
    P[User Problem] --> S[User Story]
    S --> W[User Workflow]
    W --> F[Functional Requirements]
    F --> D[System Design]
```

Không bắt đầu bằng database collections, class diagram, folder structure hoặc chọn công nghệ rồi tìm lý do để dùng. Một component chỉ được đưa vào khi có requirement và ownership rõ ràng. Các logical component có thể nằm cùng bounded context hoặc deployment unit.

| # | Capability | Câu hỏi của Operator | Trạng thái thiết kế |
|---|---|---|---|
| 01 | Fleet Inventory | Tôi đang quản lý Agent nào? Chúng có khỏe không? | Đã phân tích — [Capability 01](01-fleet-inventory.md) |
| 02 | Agent Lifecycle Management | Làm sao đưa Agent vào, duy trì và ngừng quản lý? | Đã phân tích — [Capability 02](02-agent-lifecycle-management.md) |
| 03 | Configuration Management | Làm sao xem, sửa, tái sử dụng và triển khai cấu hình từ xa? | Đã phân tích — [Capability 03](03-configuration-management.md) |
| 04 | Component & Integration Management | Làm sao chỉnh sửa pipeline, tích hợp monitoring và preview? | Đã phân tích — [Capability 04](04-component-and-integration-management.md) |
| 05 | Deployment Management | Làm sao thực hiện thay đổi hàng loạt an toàn? | Đã phân tích — [Capability 05](05-deployment-management.md) |
| 06 | Configuration Policies | Làm sao duy trì trạng thái mong muốn trên Agent? | Đã phân tích — [Capability 06](06-configuration-policies.md) |
| 07 | Troubleshooting & Diagnostics | Làm sao điều tra Agent gặp lỗi mà không cần vào host? | Đã phân tích — [Capability 07](07-troubleshooting-and-diagnostics.md) |
| 08 | Governance & Audit | Ai được thay đổi gì và lịch sử thay đổi ra sao? | Đã phân tích — [Capability 08](08-governance-and-audit.md) |

### 3.1. Functional scope định hướng

| Capability | Tính năng mục tiêu (không đồng nghĩa đã implement) |
|---|---|
| Fleet Inventory | Overview, list/search/filter, details, runtime version, connectivity, health, capabilities, effective config, labels, groups, integration visibility, history, pipeline/topology |
| Agent Lifecycle | Install/connect existing, invitation, enroll, recovery, credential lifecycle, revoke, version catalog, upgrade, rollback, scheduling, uninstall khi hỗ trợ |
| Configuration | Native OTel YAML editor, read-only pipeline graph, registry, immutable revisions, diff, assignments, validation, remote config |
| Component & Integration | Declarative catalog, dynamic forms, native templates, pipeline editing, Live Preview, monitoring gaps |
| Deployment | Target selection, preview, confirm, per-target tracking, retry, cancel, rollback, rollout strategy |
| Policies | Dynamic selection, compliance, drift detection, detect-only/enforce, conflict handling |
| Diagnostics | Health details, config errors, logs/support bundles đã redaction, remote diagnostics theo capability |
| Governance | Management principals, scoped authorization, audit events, change history, outbound events |

Đây là product scope; chi tiết nghiệp vụ nằm trong 8 capability documents. Không coi product priorities là release scope hoặc wire contracts.

### 3.2. Ví dụ hành trình end-to-end

Operator muốn giám sát Redis trên 20 máy chủ: xác định những máy có Redis và chưa được giám sát (nếu có discovery evidence), chọn Agent phù hợp, chọn integration, nhập tham số, xem trước diff và target, xác nhận deploy, theo dõi từng Agent, retry/rollback khi cần. Nếu muốn duy trì tiêu chuẩn cho Agent mới, tạo policy.

```mermaid
flowchart TD
    A[Discover monitoring gap] --> B[Select eligible agents]
    B --> C[Prepare native integration config]
    C --> D[Preview targets and diff]
    D --> E[Confirm deployment]
    E --> F[Track per-agent results]
    F --> G{Any failure?}
    G -->|Yes| H[Investigate / retry / rollback]
    G -->|No| I[Verify telemetry coverage]
    I --> J[Optional: create policy]
```

## 4. Reference products và định vị

- **Datadog Fleet Automation:** tham khảo Fleet View, Agent Details, configuration/integrations, upgrades, deployment plan, policy, audit, remote flare. Học separation giữa inventory và remote manageability, orchestration và local execution.
- **Bindplane:** tham khảo telemetry pipeline management, configuration resources, version snapshots, OpAMP, targeting và rollout.
- **OpenTelemetry OpAMP:** giao thức mở cho agent management. Dùng native capability và configuration map thay vì phát minh một protocol hoặc configuration DSL mới.

| Dimension | Datadog Fleet Automation | Bindplane | Fleet Manager (target) |
|---|---|---|---|
| Focus | Agent management trong hệ sinh thái Datadog | Telemetry pipeline management | OpenTelemetry-based agent management, extensible by design |
| Runtime | Các runtime được Datadog hỗ trợ | Chủ yếu OTel Collector | OTel Collector + compatible OpAMP client; runtime khác deferred |
| Destination | Datadog-centric | Nhiều backend | Độc lập với data-plane backend |
| Configuration | Theo semantics sản phẩm | Pipeline-oriented | Native OTel YAML + runtime-specific view |
| Integration | API | API | API-first, embeddable |

Bảng này là định vị sản phẩm, không phải benchmark hay tuyên bố tương thích đã được chứng nhận. Không suy đoán backend nội bộ của Datadog hoặc cho rằng Fleet Manager đã ngang mức trưởng thành với hai sản phẩm trên.

## 5. Architecture principles (working baseline)

1. **Vendor-neutral domain, API-first:** Fleet có Management API độc lập; Core là một consumer, không phải dependency bắt buộc. API-first không có nghĩa tất cả endpoint phải công khai Internet.
2. **OpenTelemetry-first, OpAMP implementation:** chỉ implement và test OTel/OpAMP trong baseline hiện tại. Protocol Adapter là extension boundary, không cần xây adapter khác ngay. Không giả định Datadog Agent native kết nối trực tiếp vào OpAMP Server.
3. **Native configuration:** native OTel YAML là nội dung ưu tiên; bundle có thể có nhiều file khi runtime cho phép. Metadata Fleet không thay thế native format. Runtime-specific visualization là projection, không phải universal configuration DSL.
4. **Capability-driven:** chỉ cung cấp operation khi runtime, Agent thực tế, server adapter và quyền quản lý cho phép. Không có evidence thì hiển thị Unknown/Unsupported phù hợp.
5. **Stable agent identity:** Agent là resource độc lập với credential, enrollment generation, protocol identity và session.
6. **External association optional:** Fleet không yêu cầu bắt buộc Node/Rack/Site của AR-IMMS. Asset Association thuộc consumer. Các invariant liên kết kỹ thuật phải được bảo vệ nếu consumer yêu cầu.
7. **Control/Data Plane separation:** Agent tiếp tục thu thập với last-known-good config nếu Fleet offline, runtime và data plane vẫn hoạt động.
8. **Desired / reported / effective / execution state:** tách ý định, bằng chứng Agent báo cáo và tiến độ thực thi. Không coi gửi message thành công là config đã applied.
9. **Asynchronous deployment:** preview target, persist intent, track per-target result, support idempotency, recovery và rollback.
10. **Edge execution:** Fleet quản lý ý định; Supervisor hoặc local lifecycle manager thực hiện thao tác, validate và recovery tại host.
11. **Security & audit by design:** xác thực, authorization, scope, protected config, credential fencing, audit và artifact integrity.
12. **Modular monolith before distributed complexity:** logical boundary không đồng nghĩa microservice. Chỉ thêm infrastructure khi có driver cụ thể.

## 6. System context

```mermaid
flowchart TB
    UI[AR-IMMS Web / MR] --> CORE[Core Backend]
    EXT[CLI / External Platform / Automation] --> API
    CORE -->|Authenticated Management API| API
    subgraph FLEET[Fleet Manager - Control Plane]
        API[Management API and access control]
        DOMAIN[Fleet domain capabilities]
        STATE[Desired / reported state and execution]
        ADAPTER[Connectivity and protocol adapters]
        EVENTS[Integration event publisher]
        API --> DOMAIN --> STATE --> ADAPTER
        DOMAIN --> EVENTS
    end
    EVENTS -->|Durable integration events| CORE
    EVENTS -.-> EXT
    ADAPTER <-->|OpAMP| A[AR-IMMS Agent + Supervisor]
    ADAPTER <-->|Compatible OpAMP client| B[Standalone OTel Collector]
    A --> DATA[Independent observability data plane]
    B --> DATA
```

Agent initiates the control connection; hai chiều trên diagram thể hiện trao đổi message, không yêu cầu Fleet mở kết nối inbound vào host. Diagram chỉ thể hiện hai target OTel. Vendor khác có thể được bổ sung qua extension boundary sau này, không thuộc scope kiểm chứng hiện tại.

### 6.1. Core / Fleet responsibilities

| Core Backend (AR-IMMS) | Fleet Manager (independent technical control plane) |
|---|---|
| Human IAM/RBAC, asset hierarchy | Management principal authorization, Agent identities |
| Node eligibility, Asset Association | Enrollment, credentials, technical association constraints |
| Business workflows (enroll/unlink/decommission) | Runtime metadata, connectivity, observations, capabilities |
| Business policies, maintenance context | Configuration, assignment, deployment, technical policies |
| Asset-enriched BFF views, business audit | Technical audit, package management, diagnostics |

Core có ba vai trò đối với Fleet:

- **Gateway:** explicit allowlisted technical routes, kiểm tra quyền rồi forward request, không duplicate technical domain.
- **BFF:** aggregate Fleet data với Node/Rack/Site để phục vụ UI/MR.
- **Business Orchestrator:** xử lý nghiệp vụ riêng như Node eligibility, enrollment, unlink và maintenance policy.

Fleet tự kiểm tra caller identity, permission/scope và domain invariants; không tin header actor hoặc scope chưa được xác thực. Không truy cập chéo database. Core không sở hữu bản sao technical configuration/deployment state.

## 7. Logical architecture — provisional

```mermaid
flowchart TD
    API[Management API] --> ID[Identity and Lifecycle]
    API --> REG[Registry and Inventory]
    API --> CFG[Configuration and Integration]
    API --> DEP[Deployment]
    API --> POL[Policies]
    API --> PKG[Packages]
    API --> DIA[Diagnostics]
    ID --> REG
    REG --> TGT[Targeting and Capability Resolution]
    CFG --> DEP
    TGT --> DEP
    PKG --> DEP
    POL --> DEP
    DEP --> REC[Reconciliation / Execution]
    DIA --> REC
    CFG --> RT[OTel Runtime Handler]
    REC --> PRO[OpAMP Adapter and sessions]
    PRO --> EDGE[Agent / Supervisor]
    PRO --> OBS[Observation Management]
    OBS --> REG
    OBS --> REC
```

Đây là logical architecture từ buổi review trước, cần hợp nhất lại sau khi phân tích tám capability. Không tạo một module/service cho từng box.

### 7.1. Logical resource vocabulary

| Resource | Trách nhiệm |
|---|---|
| Agent | Stable Fleet identity của một managed runtime |
| Enrollment / enrollment generation | Quan hệ tin cậy có lifecycle, độc lập credential |
| Credential | Phương tiện xác thực, có thể rotate/revoke |
| Protocol Identity / Session | Identity giao thức và kết nối tạm thời |
| Observation | Reported runtime state, freshness và evidence |
| Runtime Profile / Catalog | Runtime type, compatibility, onboarding metadata |
| External Association | Optional opaque reference của consumer; semantics thuộc consumer |
| Configuration / Revision | Native config resource và immutable revision |
| Assignment | Desired config/package state theo Agent và scope |
| Deployment / Target Execution | Một lần triển khai và kết quả từng target |
| Policy | Declarative intent và target selection |
| Package / Package Revision | Artifact/version metadata |
| Diagnostic Request | Remote diagnostic operation và kết quả |
| Management Principal / Audit Event | Caller permissions/scope và lịch sử hành động |

`agents` là vocabulary hướng người dùng thay cho `installations`. Tên collection/API hiện tại không được đổi máy móc; cần migration/compatibility plan. Agent và installation không cần hai aggregate riêng nếu không có lifecycle khác nhau thực sự.

### 7.2. Runtime extension model

| Extension boundary | Responsibility | Current implementation target |
|---|---|---|
| Runtime Profile / Catalog | Runtime, distribution, version, compatibility và onboarding metadata | AR-IMMS và standalone OTel |
| Runtime Handler | Native config parsing, validation, compatibility, diff/interpretation | OTel Runtime Handler |
| Configuration View Provider | Chuyển native config thành read-only structured view/graph; có thể thuộc Runtime Handler | OTel pipeline graph |
| Protocol Adapter | Translate management intent, encode/decode protocol messages và normalize reports | OpAMP Adapter |
| UI Renderer | Hiển thị và chỉnh sửa phù hợp runtime; native editor fallback | OTel graph + YAML editor |
| Edge manager | Apply, process lifecycle, validation/recovery tại host | Native OpAMP Supervisor |

Runtime Handler và Protocol Adapter là hai extension point độc lập, không ánh xạ 1:1. UI renderer không thực hiện delivery; protocol adapter không hiểu semantics của YAML. Fleet core lưu native bundles, revision, assignment và deployment lifecycle, không phụ thuộc schema từng runtime.

```mermaid
flowchart TD
    UI[Native editor / OTel pipeline view] --> API[Management API]
    API --> CFG[Generic Configuration Registry]
    CFG --> H[OTel Runtime Handler]
    H --> V[Validation and graph projection]
    CFG --> D[Deployment and assignment]
    D --> R[Reconciler]
    R --> P[OpAMP Adapter]
    P <--> E[Native Supervisor / compatible client]
    CFG -. Future extension .-> H2[Other Runtime Handler]
    R -. Future extension .-> P2[Other Protocol Adapter]
```

Extension bằng code và wiring tại composition root; không xây plugin loader, SDK hay universal interface lớn. Các port nhỏ chỉ xuất hiện khi requirement thực tế cần. Runtime Profile có thể cung cấp supported editor/view metadata, nhưng contract JSON chưa freeze.

### 7.3. State and reliability

| State/identifier | Meaning |
|---|---|
| Desired state | Ý định quản lý đã persist |
| Reported state | Dữ liệu Agent báo cáo |
| Effective configuration | Cấu hình Agent báo đang dùng; không tự chứng minh telemetry thành công |
| Execution state | Tiến độ và kết quả một deployment/operation |
| Config revision / digest | Immutable content identity |
| Assignment generation | Fencing khi desired state thay đổi |
| Protocol config hash | Correlation với native OpAMP report |
| Enrollment generation / session epoch | Loại bỏ stale trust/session evidence |

Hash không tự mang assignment generation. Cần thiết kế correlation để tránh coi stale report hoặc hai deployment cùng hash là cùng execution. Rollback là thay đổi desired state mới, không giảm generation. Cancel không bảo đảm thu hồi được tác vụ đã bắt đầu. One-time deployment có thể giữ intent để Agent offline nhận khi reconnect, nhưng không mặc định là continuous drift enforcement.

### 7.4. Configuration Management — decisions from Capability 03

Operator muốn kiểm soát **thu thập gì, xử lý thế nào, gửi đi đâu** và biết thay đổi có được áp dụng hay không. Từ Datadog học workflow theo nhu cầu Operator; từ Bindplane học OTel pipeline view. Không sao chép resource DSL của Bindplane.

| Configuration scope | Example |
|---|---|
| Collection | Hostmetrics, Docker, Redis/PostgreSQL, logs, OTLP receivers, interval |
| Processing | Batch, filter, transform, redaction, memory limiter, sampling khi hỗ trợ |
| Routing | Exporters/destinations, retry/queue trong scope được phép |
| Metadata | Telemetry attributes; phân biệt Fleet labels; bảo vệ identity attributes |
| Runtime settings | Logging, self-telemetry, health/performance settings khi được phép |

Hai entry points: Agent Details → Configuration → Edit; Configuration Library → Create/Revise → Select Agents. Cả hai dùng chung validation, diff, preview, confirm, deployment, tracking và rollback. Lưu revision mới không tự thay đổi Agent cho đến khi assignment được cập nhật hợp lệ.

- Native YAML/bundle là source of truth của revision; graph là projection từ `service.pipelines`, receivers, processors, exporters và connectors khi hỗ trợ. Không coi graph là runtime traffic hoặc health evidence. Phân biệt graph của draft/desired với graph của reported effective config.
- Baseline: native editor, read-only graph, component detail/catalog có evidence, immutable revisions, validation, diff, deployment, rollback. Guided forms/visual builder nâng cao sau; không cam kết round-trip tùy ý YAML. Unknown/custom fields phải được giữ nguyên hoặc yêu cầu Native Mode.
- Runtime compatibility và native validation cần kiểm tra distribution/version/OS/components; server kiểm tra authorization và protected settings, edge validate kết quả composition thực tế. Syntax valid không đồng nghĩa compatible hoặc an toàn.
- Local bootstrap, identity, credential, security và dependency lifecycle thuộc edge; remote managed telemetry pipeline intent thuộc Fleet. Một scope có một writer có thẩm quyền. Native Supervisor compose/apply/recover trong managed mode. Merge precedence không phải security boundary.
- AR-IMMS Monitoring Profile là discovery/matching intent riêng, không phải native configuration format bắt buộc của Fleet. Cần chốt cách phối hợp local reconciliation với remote assignments ở Capability 04.
- Các quyết định còn mở: file merge/replace semantics, protected component IDs/pipelines/destinations, secret handling, effective config redaction, assignment scope, validation và report correlation. Không tự động xóa local Configuration context.

## 8. Current implementation vs target architecture

Nguồn: tổng hợp lần review source ZIP `fleet-manager(1).zip`, `core-backend(2).zip` và các trao đổi trước. Không chạy lại source/test trong lúc tạo tài liệu lưu trữ này.

| Area | Kết quả review trước | Target / gap |
|---|---|---|
| Enrollment | Durable invitation, redemption, recovery/idempotency | Giữ correctness, tổng quát hóa onboarding |
| Agent identity | Inventory hiện suy ra từ credential/installation records | First-class Agent registry, independent credential lifecycle |
| Association | Node-specific gate và lifecycle | Optional external association, giữ uniqueness/fencing AR-IMMS |
| Credentials | OpAMP và OTLP credential; revoke | Tách data-plane integration, thiết kế rotation |
| OpAMP | Auth, UID binding, bootstrap callbacks | Report ingestion, capability handling, session/reconciliation |
| Integration events | Outbox + Restate publisher hướng Core | Giữ durability; mở rộng adapter khi có consumer khác |
| Core | Asset Association, lifecycle workflow, Fleet queries/BFF | Giảm coupling và tránh duplicate Fleet domain |
| Config/deployment | Chưa hoàn thiện Fleet-side | Native revision, assignment, delivery, execution tracking |
| Agent edge | Review trước thấy native Supervisor renderer bật remote config, fallback, rollback setting | Xác minh status/merge/rollback của pinned binary bằng E2E |

Các source path đã được đề cập trong review trước: `identity/infrastructure/mongodb/credential_store.go`, `installation_list.go`, `gate.go`; `identity/delivery/opamp/callbacks.go`; `delivery/restate/enrollment_publisher.go`; Core `application/queries/fleet-queries.ts`. Các path ở đây là chỉ dẫn tra cứu rút gọn, không phải line-level audit mới.

Physical architecture hiện dùng Fleet Go, Core NestJS, MongoDB, HTTP/mTLS, OpAMP, Restate/outbox cho durable workflow/event. Giữ các nền tảng này khi phù hợp, không thêm NATS, object storage, multi-replica coordination hoặc service mới chỉ vì future capability tồn tại. Không coi physical deployment đã được xác minh từ lần lưu trữ này.

### 8.1. Vai trò Fleet trong AR-IMMS Data Center và ảnh hưởng Telemetry Agent

| System | Responsibility |
|---|---|
| Core | Asset topology, Node eligibility, Asset Association, incident/ticket/maintenance, human IAM |
| Fleet Manager | Telemetry management control plane: Agent visibility, configuration, deployment, monitoring coverage evidence |
| AR-IMMS Telemetry Agent | Edge bootstrap, discovery, dependencies, local operations; native Supervisor/Collector integration |
| Observability Platform | Nhận và lưu metrics/logs/traces; xác minh telemetry delivery |
| Analytics & AI | Anomaly, correlation, RCA và evidence |
| MR | Hỗ trợ kỹ thuật viên nhận diện và bảo trì asset |

Không redesign toàn bộ Telemetry Agent. Giữ identity, SQLite, protected credential storage, discovery, local inventory, exporters, dependencies, local health/operations, native Supervisor và Collector. Review enrollment contract, Core/Fleet credential ownership, local-vs-remote config authority, discovery reporting và legacy Core enrollment/Gateway dependencies.

Review source `telemetry-agent(1).tar` trong trao đổi trước ghi nhận ADR `docs/local/adr/0005-fleet-management-and-otel-native-ownership.md`, `internal/runtime/opamp/config.go` và mock Fleet E2E `cmd/agentctl/pr09_mockfleet_supervisor_e2e_test.go`. Source có nền tảng native remote config/fallback/rollback và local reconciliation; chưa chứng minh production E2E. Không remove legacy code trước khi trace dependency và kiểm thử migration. AR-IMMS-specific discovery/asset capabilities không trở thành requirement cho standalone OTel.

## 9. Scope và design status

### 9.1. Proposed release baseline (chưa freeze)

Ưu tiên khả năng enroll/revoke, inventory/observations, native remote configuration, deployment tracking/reconnect, local validation/recovery, basic audit, Core integration. Bổ sung native YAML editor và OTel read-only pipeline graph. Kiểm tra AR-IMMS Telemetry Agent và standalone OTel Collector + compatible Supervisor để chứng minh tính độc lập với Core/AR-IMMS. Đây là target acceptance, không phải kết quả đã đạt.

Policy đầy đủ, advanced canary, remote diagnostics, package distribution, scheduled upgrades, multi-vendor adapters, advanced visual builder, cross-Collector topology và scale-out là các extension cần phân tích. Không mặc định must-have của toàn bộ sản phẩm là must-have của sprint hiện tại.

### 9.2. Những vấn đề còn mở

- Canonical Agent identity, recovery/reinstall proof, enrollment generation và migration khỏi credential-centric record.
- External association key, scope uniqueness, Asset Association lifecycle và backward compatibility.
- Runtime catalog/profile contract và tiêu chí công bố runtime tương thích.
- Native OpAMP fields thực tế được Supervisor hiện tại report, status correlation, session fencing và freshness.
- Config ownership/merge precedence, protected settings, native validation, secret handling.
- Deployment/policy semantics, timeout, cancel, retry, rollback, conflicts và audit.
- Northbound OpenAPI, event contracts, authorization scopes, physical schema và acceptance tests.

### 9.3. Design deliverables sau khi đủ capability analysis

1. Domain Model và ubiquitous language.
2. Logical Component Model, ownership và contracts.
3. OpenAPI + Event Contracts.
4. State Machines, invariants, failure scenarios và acceptance criteria.
5. Implementation/migration plan theo vertical slice, sau khi chốt bốn deliverable trên.

## 10. Context handoff cho buổi tiếp theo

- Giữ product vision OpenTelemetry-first, API-first, extensible by design; vendor-neutral domain không đồng nghĩa multi-vendor support đã được kiểm chứng.
- Không tái thiết kế enrollment từ đầu nếu requirement không đòi hỏi.
- Không xem Core là technical source of truth của Fleet.
- Phân biệt requirement, logical component và physical implementation.
- Hoàn thành 8 capability; tiếp tục detailed design và các release gates trong [SA](../architecture/solution-design/README.md).
- Dùng [Glossary](00-fleet-glossary.md) làm vocabulary baseline. Không tự tạo synonym hoặc đổi legacy contract.
- Khi hoàn thành capability mới, cập nhật bảng trạng thái và ghi rõ quyết định mới/thay đổi so với baseline. Chỉ freeze kiến trúc sau khi kiểm chứng toàn bộ capability và các boundary liên quan.

## References

- Hai tài liệu nghiên cứu do người dùng cung cấp: *Phân tích kiến trúc hệ thống Datadog Fleet Automation* và *Nghiên cứu Datadog Fleet Automation: chức năng và giao diện UI/UX*.
- [Datadog Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/)
- [Datadog Fleet Automation API](https://docs.datadoghq.com/api/latest/fleet-automation/)
- [Bindplane Documentation](https://docs.bindplane.com/)
- [OpAMP Specification](https://opentelemetry.io/docs/specs/opamp/)
- Source review trước đó: Fleet Manager, Core Backend và Telemetry Agent. Các link bên ngoài là reference từ các trao đổi trước, không phải lượt xác minh mới.

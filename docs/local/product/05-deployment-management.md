# Capability 05 — Deployment Management

> **Status:** Product capability analysis — agreed direction, working baseline, 2026-12-06.
> **Primary actor:** DevOps Engineer (Operator)
> **Related:** [Overview](00-fleet-manager-overview.md) · [Glossary](00-fleet-glossary.md) · [Agent Lifecycle](02-agent-lifecycle-management.md) · [Configuration Management](03-configuration-management.md) · [Component & Integration Management](04-component-and-integration-management.md)

Deployment Management giúp Operator đưa những thay đổi đã chuẩn bị đến Agent một cách an toàn, có kiểm soát và theo dõi được kết quả. Capability 03 sở hữu configuration và revisions; Capability 04 hỗ trợ xây dựng nội dung config và Live Preview; Capability 05 quản lý quá trình triển khai và kết quả từng Agent.

**Scope:** OpenTelemetry-first, OpAMP-first, extensible by design. Configuration deployment và rollback là trọng tâm. Package upgrade/rollback được giữ làm hướng mở rộng. Tài liệu ưu tiên product workflow và business rules; logical component decomposition, interfaces, database schema và state machines cuối cùng sẽ được thiết kế kỹ khi chuẩn bị code. Không coi đây là implementation contract đã freeze.

## 1. User Problem

Operator muốn triển khai Redis monitoring hoặc thay đổi Filter Processor cho nhiều Agent mà không phải SSH vào từng host.

| ID | Problem | Impact |
|---|---|---|
| DM-P01 | Cập nhật config từng Agent thủ công | Chậm, thiếu nhất quán |
| DM-P02 | Không biết Agent nào tương thích với thay đổi | Deploy thất bại hoặc monitoring gián đoạn |
| DM-P03 | Không biết phạm vi ảnh hưởng trước khi confirm | Thay đổi nhầm Agent hoặc configuration |
| DM-P04 | Một số Agent mất kết nối | Không thể triển khai ngay, khó theo dõi pending targets |
| DM-P05 | Không biết Agent nào thực sự áp dụng config | Nhầm delivery success với application success |
| DM-P06 | Deployment đồng loạt có thể gây gián đoạn | Cần giới hạn concurrency và phạm vi ảnh hưởng |
| DM-P07 | Deployment thất bại một phần | Cần retry/rollback có chọn lọc |
| DM-P08 | Cần dừng rollout khi phát hiện lỗi | Cần cancellation và recovery rõ ràng |
| DM-P09 | Cần thực hiện thay đổi ngoài giờ vận hành | Scheduled deployment |
| DM-P10 | Khó truy vết các thay đổi đã thực hiện | Cần history, actor, target và kết quả |

**Product outcome:** Operator có thể chuẩn bị, review, xác nhận và theo dõi thay đổi trên Fleet mà không mất khả năng kiểm soát từng Agent. Lỗi của một target không mặc định làm thất bại hoặc hoàn tác tất cả target khác.

### 1.1. Reference products

| Product | Điều học được |
|---|---|
| Datadog Fleet Automation | Target selection, configuration changes, preview, deployment history, per-host results và lifecycle operations |
| Bindplane | Versioned configuration, rollout, tiến độ per-agent, triển khai theo giai đoạn |
| OpenTelemetry OpAMP | Delivery of remote configuration, configuration status reports, agent capabilities |

Tổng hợp từ thảo luận/nghiên cứu trước. Không khẳng định các sản phẩm có semantics giống hệt nhau về cancellation, rollback hoặc success criteria. Không có lượt kiểm chứng web mới khi lưu tài liệu này.

## 2. User Stories

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| DM-US01 | Chọn Agent hoặc nhóm Agent cần triển khai | Target control | P01, P03 |
| DM-US02 | Xem trước danh sách target, phạm vi ảnh hưởng và config diff | Transparency | P03 |
| DM-US03 | Kiểm tra compatibility trước khi deploy | Safety | P02 |
| DM-US04 | Chọn chiến lược rollout và giới hạn concurrency | Risk control | P06 |
| DM-US05 | Theo dõi tiến độ và kết quả từng Agent | Visibility | P04, P05 |
| DM-US06 | Dừng deployment đang thực hiện | Risk containment | P08 |
| DM-US07 | Retry những target thất bại | Recovery | P04, P07 |
| DM-US08 | Rollback Agent về cấu hình trước | Recovery | P07, P08 |
| DM-US09 | Xem lịch sử deployment | Accountability | P10 |
| DM-US10 | Lên lịch triển khai khi phù hợp | Operational flexibility | P09 |

DM-US01–10 giữ nguyên ID đã thảo luận. DM-P01–10 được chuẩn hóa khi viết tài liệu để traceability rõ hơn.

## 3. User Workflow

### 3.1. Deployment types và vocabulary

| Type / use case | Example | Scope |
|---|---|---|
| Configuration deployment | Deploy configuration revision mới | V1 |
| Integration change | Add Redis Monitoring | V1; cùng configuration deployment |
| Pipeline change | Add/reorder Filter Processor | V1; cùng configuration deployment |
| Configuration rollback | Restore previous revision | V1; một deployment mới |
| Package upgrade / rollback | Upgrade Collector version, restore previous artifact | Future; cần runtime-specific support |

Không cần tạo deployment type độc lập cho từng receiver, integration hoặc processor. Kết quả thay đổi vẫn là native configuration. Package operations có payload và success criteria riêng; không cố dùng config semantics cho mọi loại operation.

| Term | Meaning |
|---|---|
| Deployment Plan | Kế hoạch thay đổi trước khi confirm: revision, targets, diff, eligibility, strategy |
| Deployment | Một lần triển khai đã được xác nhận và có lịch sử |
| Deployment Target | Agent cụ thể được chọn vào deployment, kèm trust/enrollment context cần thiết |
| Target Execution | Trạng thái/kết quả thực thi trên từng target |
| Rollout Strategy | Cách điều phối thứ tự, nhóm, concurrency và điều kiện mở rộng |
| Retry | Thử lại operation thất bại với authorization và desired intent còn hợp lệ |
| Rollback | Triển khai lại config trước bằng một desired generation mới |
| Cancel | Dừng operation chưa dispatch, hoặc yêu cầu dừng operation đang chạy nếu hỗ trợ |
| Assignment | Desired configuration của Agent/scope, thuộc Capability 03 |

### 3.2. Prepare → review → confirm → track

```mermaid
flowchart TD
    A[Prepare immutable configuration revision] --> B[Select targets]
    B --> C[Validate compatibility and authorization]
    C --> D[Preview deployment plan and diff]
    D --> E[Select rollout strategy]
    E --> F{Confirm?}
    F -->|No| B
    F -->|Yes| G[Persist deployment and target snapshot]
    G --> H[Execute and track per target]
    H --> I{Results}
    I -->|Success| J[Verify runtime health and telemetry evidence]
    I -->|Failure or timeout| K[Inspect errors]
    K --> L[Retry or rollback via authorized action]
```

Operator có thể bắt đầu từ Configuration Library, Agent Details hoặc Component/Integration Editor. Không bắt buộc dùng Live Preview; đây là công cụ tùy chọn của Capability 04 để thử processor draft, không phải điều kiện chứng minh runtime compatibility.

### 3.3. Deployment Plan — xem trước tác động

UI concept (illustrative):

```text
Review Deployment
Configuration: Host Monitoring
Target revision: 4
Changes: + Redis receiver, + metrics pipeline reference

Target             Current revision   Connection    Eligibility
worker-01          3                  Connected     Ready
worker-02          3                  Connected     Ready
database-01        2                  Connected     Ready
worker-03          3                  Disconnected  Wait for connection
gateway-01         3                  Connected     Incompatible

Selected: 4 agents    Online: 3    Offline: 1
Strategy: All at once    Concurrency limit: configurable
[Review diff] [Back] [Confirm deployment]
```

Plan cần hiển thị revision/digest mục tiêu; danh sách Agent và eligibility; current desired configuration, effective config nếu có và freshness; diff theo target hoặc nhóm có cùng baseline; expected protected settings/dependencies; strategy, deadline và tác động dự kiến.

Target offline có thể eligible về compatibility nhưng chưa thể thực thi ngay. Nếu thiếu compatibility evidence, UI phải hiển thị Unknown và áp dụng rule an toàn; không tự coi là Ready. Incompatible target không được deploy. Diff cần redaction và không mặc định mọi Agent có cùng revision cũ.

Khi confirm, recheck authorization, target enrollment context, revision và baseline assumptions; stale plan hoặc thay đổi đáng kể cần refresh/review thay vì âm thầm thêm/bớt target. Exact target snapshot được cố định sau confirm. Agent mới không tự tham gia một one-time deployment. Điều này khác Configuration Policies (Capability 06).

### 3.4. Deployment tracking

```text
Deployment: Redis Monitoring / revision 4
Status: Running
Progress: 6 / 10 targets terminal (60%)

Succeeded                 5
Failed                    1
Applying                  1
Waiting for connection    2
Pending                   1
```

Progress là số target đã có kết quả terminal trên tổng confirmed targets, không phải tỷ lệ thành công. UI hiển thị breakdown; aggregate status có thể phân biệt completed successfully, completed with failures, cancelled và running. Tên enum chưa chốt.

| Target detail | Information |
|---|---|
| Identity | Agent ID, display name, runtime, enrollment context |
| Change | Previous desired revision, target revision, execution reference |
| Status | Pending/waiting/delivering/applying/success/failure, timestamps |
| Evidence | Matching configuration status, diagnostic details, freshness |
| Recovery | Retry/rollback eligibility, reason when unavailable |

Operator xem lỗi cụ thể từng target, chẳng hạn configuration invalid, incompatible runtime, authentication revoked, connection timeout hoặc missing evidence. Không hiển thị secret hoặc toàn bộ raw config/error payload nếu chưa authorize/redact.

### 3.5. Rollout strategies

| Strategy | Behavior | Product scope |
|---|---|---|
| All at once | Tất cả eligible targets được đưa vào execution queue, giới hạn in-flight concurrency | V1 / AR-IMMS PoC |
| Rolling batches | Thực hiện theo batch; đánh giá kết quả trước batch tiếp theo | Should have |
| Canary | Nhóm nhỏ trước, đánh giá gate rồi mở rộng | Should have |
| Scheduled deployment | Bắt đầu tại thời điểm/window được chọn | Future |

```mermaid
flowchart LR
    A[Confirmed target snapshot] --> B[Batch or canary targets]
    B --> C[Execute and evaluate evidence]
    C --> G{Rollout gate passed?}
    G -->|Yes| N[Next authorized batch]
    N --> C
    G -->|No| P[Pause and investigate]
```

Với PoC tối đa vài Node, all-at-once có concurrency limit đã đáp ứng nhu cầu. Chưa cần build advanced canary controller. Success/failure gates, soak time, batch sizing, pause/resume semantics và health criteria sẽ được chốt ở technical design khi chọn scope. Offline target không nên giữ execution slot vô thời hạn; cách cấp slot và deadline cần đặc tả.

### 3.6. Retry, cancel và rollback

| Action | Expected behavior | Không đồng nghĩa |
|---|---|---|
| Retry | Thử lại target thất bại nếu intent vẫn current, enrollment và authorization còn hợp lệ; giữ attempt history | Tạo một revision mới hoặc tự ghi đè thay đổi mới hơn |
| Cancel | Ngừng dispatch target chưa bắt đầu, fence/withdraw pending intent tương ứng; request stop nếu runtime hỗ trợ | Hoàn tác config đã áp dụng |
| Rollback | Chọn revision tốt trước đó và confirm deployment mới; ghi desired generation mới | Giảm generation, sửa history hoặc bảo đảm health tuyệt đối |
| Local recovery | Supervisor/runtime phục hồi local last-known-good theo capability | Fleet desired state tự động được cập nhật |

Ví dụ Node-01 applied revision 4, Node-02 failed, Node-03 offline. Operator có thể cancel Node-03 chưa được thực hiện, retry Node-02 sau khi sửa nguyên nhân (nếu config intent vẫn hợp lệ), hoặc rollback Node-01 về revision 3. Nếu nội dung config cần sửa, tạo revision/deployment mới thay vì mutate revision 4.

Cần xác định per-target rollback baseline vì các Agent có thể bắt đầu từ nhiều revision khác nhau. Rollback target nào phải dùng revision tương thích với target đó, có đủ authorization và evidence. Retry không được replay config đã superseded. Timeout/cancelled không chứng minh Agent chưa apply config: nếu message đã rời server, late report và effective state cần được reconcile, không giả báo đã hoàn tác.

## 4. Functional Requirements

| ID | Requirement | Priority | Story |
|---|---|---|---|
| DM-FR01 | Target selection theo Agent, labels/groups khi hỗ trợ | Must have | US01 |
| DM-FR02 | Target compatibility và authorization check | Must have | US03 |
| DM-FR03 | Deployment plan, target list và configuration diff | Must have | US02 |
| DM-FR04 | Confirm và persist deployment, immutable revision và target snapshot | Must have | US01, US02 |
| DM-FR05 | Per-target execution tracking và aggregate progress | Must have | US05 |
| DM-FR06 | Offline Agent handling với deadline và reconnect | Must have | US05, US07 |
| DM-FR07 | Retry failed targets theo current intent | Must have | US07 |
| DM-FR08 | Configuration rollback qua deployment mới | Must have | US08 |
| DM-FR09 | Cancel pending operations | Must have | US06 |
| DM-FR10 | Deployment history, actor, target và result | Must have | US09 |
| DM-FR11 | Concurrency control | Must have | US04 |
| DM-FR12 | Rolling batches | Should have | US04 |
| DM-FR13 | Canary deployment | Should have | US04 |
| DM-FR14 | Automatic rollout pause theo evidence/gate | Should have | US04, US06 |
| DM-FR15 | Scheduled deployment | Future | US10 |
| DM-FR16 | Package deployment/rollback khi runtime hỗ trợ | Future | US04, US08 |

Priority giữ theo thảo luận đã duyệt; product priority không đồng nghĩa commitment trong sprint hiện tại. Operations cần documented authorized Management API để Core hoặc external consumer tái sử dụng. Governance & Audit sẽ phân tích chi tiết quyền, history retention và audit semantics ở Capability 08.

### 4.1. Business Rules và invariants

- Save/publish configuration revision không tự tạo deployment hoặc thay đổi Agent. Preview (live sample hay plan/diff) không thực hiện production change.
- Deployment được confirm và persist với immutable revision/digest, exact targets, enrollment context và approved strategy; duplicate confirmation/retry cần idempotency.
- Recheck eligibility trước dispatch/reconnect; Agent revoked, re-enrolled hoặc không còn authorized không được nhận intent của trust cũ.
- Một Agent/config scope phải có thứ tự desired changes xác định; serialize hoặc fence concurrent assignments để old execution không ghi đè new intent. Không freeze choice of mechanism.
- Pending offline target có deadline; reconnect chỉ được deliver khi deployment/assignment còn hiệu lực. Expire/cancel phải xử lý pending assignment tương ứng nếu nó đã được persist, không để Reconciler gửi lại ngoài ý muốn.
- Durable state cần survive Fleet restart. Resume không được tạo duplicate logical deployment hoặc execution; transport delivery có thể lặp, nên cần idempotent/fenced effects thay vì hứa exactly-once delivery.
- Target failure không mặc định rollback cả deployment. Rollout strategy/gates có thể dừng target chưa chạy theo policy đã confirm.
- Delivery success không phải apply success. Apply evidence phải match Agent, enrollment/session context, content hash và execution/generation semantics; late report không tự ghi đè kết quả hiện tại.
- Cancellation/timeout của in-flight operation có thể để lại outcome uncertain. Giữ evidence, hiển thị uncertainty, reconcile actual state; không tự đánh dấu rollback hoặc healthy.
- Rollback dùng revision cũ nhưng generation mới. Native revision/hash có thể lặp, không dùng content hash làm execution identity.
- Local recovery không tự giải quyết desired-state conflict. Fleet cần tránh retry vô hạn config lỗi và cung cấp explicit resolution; cơ chế quarantine/suppression/reassignment cần chốt.
- One-time deployment không mặc định continuous drift enforcement. Policy-based enforcement và conflict resolution phân tích ở Capability 06.
- Chỉ execute capability mà runtime, adapter, client và authorization thực tế hỗ trợ; bảo vệ protected config scopes, credentials, required data-plane connectivity.

## 5. System Design — logical direction only

Theo quyết định của người dùng, logical components được giữ ở mức trách nhiệm để xác định boundary; chưa chốt package/service, interface, persistence, workflow engine hoặc state machine production.

### 5.1. Responsibility map

| Responsibility | Logical owner / reuse |
|---|---|
| Native configuration, revision, diff | Capability 03; Configuration Management |
| Guided edit, processor Live Preview | Capability 04; Component & Integration Management |
| Target selection, compatibility | Registry/Targeting, Runtime Handler, Capability Resolver |
| Review plan, confirm, lifecycle, tracking | Deployment Management; planner/manager/query responsibilities |
| Strategy, concurrency, per-target execution | Rollout coordination và target execution responsibilities |
| Desired configuration | Assignment Management; authoritative intent |
| Reconcile current desired vs reported state | Reconciliation responsibility, share with Policies when semantics defined |
| Delivery and protocol reports | OpAMP Adapter; future adapters via separate extension boundary |
| Runtime evidence | Observation Manager; health/config status/effective configuration |
| Native composition, apply, local recovery | Supervisor / Collector / edge runtime |
| Human/business context | Core Gateway/BFF/orchestration; không duplicate technical state |
| Telemetry delivery verification | Observability Platform; Fleet consume relevant evidence |
| Actor/scopes/audit | Governance & Audit |

```mermaid
flowchart TD
    UI[Operator via Core or Management API] --> P[Plan and confirm]
    CFG[Configuration revision and diff] --> P
    REG[Targeting and compatibility] --> P
    P --> D[Durable deployment and per-target tracking]
    D --> A[Authorized desired assignment]
    A --> R[Reconciliation]
    R --> O[OpAMP Adapter]
    O <--> E[Agent / Supervisor]
    O --> OBS[Observation Management]
    OBS --> R
    OBS --> D
    E --> T[Observability Data Plane]
    T -. Verification evidence .-> D
    D --> UI
```

Logical arrows thể hiện data/intent flow, không phải dependency direction của Go packages. Observation Manager không sở hữu deployment outcome; Deployment Management đánh giá execution evidence. Reconciler không tự tạo deployment ngoài authorization.

### 5.2. State dimensions và success criteria

| State/evidence | Meaning |
|---|---|
| Desired assignment | Ý định authorized đã persist |
| Configuration delivered | Message được gửi; chưa chứng minh runtime apply |
| Configuration applied | Matching runtime report xác nhận apply thành công |
| Effective configuration | Cấu hình runtime báo đang sử dụng; có thể gồm local baseline |
| Runtime healthy | Fresh health evidence cho runtime |
| Telemetry verified | Dữ liệu mong muốn thực sự đến backend với freshness phù hợp |
| Target execution | Outcome của operation xác định, độc lập với latest runtime state |

V1 configuration deployment success dựa trên matching applied evidence theo contract được chốt; health/telemetry verification hiển thị riêng và có thể làm gate nếu workflow yêu cầu. Một config đã applied vẫn có thể gây exporter error hoặc monitoring gap. Không đánh đồng `Applied`, `Healthy` và `Collecting`.

Conceptual target execution lifecycle (illustrative only):

```mermaid
stateDiagram-v2
    [*] --> Pending
    Pending --> WaitingForConnection: Offline
    Pending --> Delivering: Authorized and eligible
    WaitingForConnection --> Delivering: Reconnected and still eligible
    Delivering --> Applying: Apply progress if reported
    Delivering --> Succeeded: Matching applied evidence
    Applying --> Succeeded: Matching applied evidence
    Delivering --> Failed: Terminal error
    Applying --> Failed: Runtime error
    WaitingForConnection --> TimedOut: Deadline
    Delivering --> TimedOut: Deadline / outcome uncertain
    Applying --> TimedOut: Deadline / outcome uncertain
    Pending --> Cancelled: Not dispatched
    WaitingForConnection --> Cancelled: Withdraw pending intent
    Pending --> Failed: No longer eligible
    WaitingForConnection --> Failed: No longer eligible
```

Retry attempt và superseded state, terminal outcome uncertainty, late reports, in-flight cancellation, aggregate status sẽ được thiết kế chi tiết sau. Không coi diagram này là exhaustive transition table hoặc mapping trực tiếp vào OpAMP enum; client có thể không report Applying.

### 5.3. Configuration delivery và correlation

```mermaid
sequenceDiagram
    actor U as Operator
    participant D as Deployment Management
    participant A as Assignment / Reconciliation
    participant P as OpAMP Adapter
    participant E as Supervisor / runtime
    participant O as Observation Manager
    U->>D: Confirm plan and exact targets
    D->>D: Persist deployment and target intent
    D->>A: Authorize desired revision for eligible target
    A->>P: Offer current desired config
    P->>E: Remote configuration
    E->>E: Compose, validate, apply or recover
    E-->>P: Remote config status / health / effective config if supported
    P->>O: Normalized evidence with trust context
    O-->>A: Reported state changed
    O-->>D: Relevant execution evidence
    D->>D: Correlate and evaluate outcome
    D-->>U: Per-target progress and result
```

Đây là sequence logic, chưa giải quyết transaction/outbox boundaries. OpAMP remote config hash hỗ trợ đối chiếu content, nhưng không encode deployment ID, assignment generation hoặc enrollment generation. Hai deployment có cùng content hash không mặc định có cùng kết quả. Cần verify actual Supervisor report semantics và lựa chọn fencing/correlation contract trước khi implement.

Khi Agent offline, Fleet giữ durable eligible intent với deadline. Khi reconnect, chỉ offer desired generation còn current; không replay toàn bộ lịch sử deployments. Việc cancel/expire/supersede cần coherent với assignment authority và reconciliation. Không yêu cầu Agent implement Fleet-specific execution state machine nếu native OpAMP evidence đã đủ; nếu chưa đủ, giới hạn semantics hoặc bổ sung contract có kiểm chứng.

## 6. AR-IMMS example và scope

Giả sử Data Center có 3 Node chạy AR-IMMS Telemetry Agent. Operator mở config, thêm Redis monitoring qua Catalog, tùy chọn Live Preview nếu processor thay đổi, save revision 4, review plan và confirm.

| Target | Outcome | Operator action |
|---|---|---|
| Node-01 / Agent A | Applied revision 4 | Kiểm tra health và Redis metrics ở Observability Platform |
| Node-02 / Agent B | Edge validation failed | Xem diagnostics; nếu Supervisor phục hồi thành công thì giữ local last-known-good; sửa config hoặc retry có điều kiện |
| Node-03 / Agent C | Waiting for connection | Reconnect trong thời hạn hoặc cancel pending target |

Lỗi Node-02 không ảnh hưởng Node-01. Node-03 chỉ nhận config khi enrollment, authorization, desired intent và deadline còn phù hợp. Không giả định mọi Node có Redis hoặc receiver binary tương thích. Đây là scenario minh họa, không phải E2E result.

### 6.1. Implementation scope đề xuất

| Phase | Scope |
|---|---|
| V1 — configuration rollout | Immutable revision, exact target plan, eligibility, confirm, per-target status, offline/reconnect, bounded concurrency, retry/cancel/rollback, history |
| Later — advanced rollout | Rolling batches, canary, gates, pause/resume, scheduled windows |
| Future — lifecycle deployment | Package upgrade/rollback, artifact compatibility, signed packages, local execution and recovery |

Giữ MongoDB và existing Restate/outbox infrastructure; xem xét tái sử dụng Restate cho durable Deployment workflows khi driver và failure semantics rõ ràng. Không quyết định Restate là bắt buộc, không thêm message broker hoặc service mới chỉ vì capability này. Native OpAMP Supervisor vẫn là Collector lifecycle owner; cần test merge/validation/recovery và configuration ownership trước release.

## 7. Acceptance scenarios (proposed)

| Scenario | Expected behavior |
|---|---|
| Save config or run Live Preview | No production deployment/assignment mutation |
| Preview mixed target baselines | Correct diff/eligibility; unknown evidence distinguished |
| Stale plan / unauthorized confirmation | Recheck, reject or require refreshed plan |
| Duplicate confirm | No duplicate logical deployment |
| New Agent matches selector after confirm | Not automatically added to one-time deployment |
| Connected eligible Agent | Receives authorized current desired config; matching evidence updates target |
| Offline Agent reconnects before deadline | Receives current intent if still eligible |
| Offline deadline expired or pending target cancelled | No dispatch of withdrawn intent; history retained |
| Partial failure | Independent target results, correct aggregate counts |
| Successful transport but no applied report | Not marked succeeded |
| Stale report / old enrollment / same content hash | No false execution success or overwrite of current state |
| Concurrent deployment | Explicit serialization/fencing; no unintended old config replay |
| Fleet restarts during deployment | Resume durable execution without duplicate logical operation |
| Invalid config, local recovery | Failure and recovery evidence distinguished from desired assignment |
| Retry failed target after superseding change | Reject stale retry or require new plan |
| Rollback mixed baseline targets | Restore selected valid revisions via new desired generations |
| Cancel while delivery is in-flight | No promise of undo; reconcile and surface uncertainty |
| Config applied but telemetry missing | Apply success distinct from health/telemetry verification |
| Standalone OTel + compatible Supervisor | Technical deployment possible without Core/Node once provisioning path is verified |

Acceptance scenarios are design targets, not executed tests. Advanced strategy/package scenarios will be specified when scope is selected.

## 8. Decisions and open design questions

| Decision | Status |
|---|---|
| Deployment Management as shared execution responsibility | Agreed |
| Configuration deployment + rollback as V1 focus | Agreed direction |
| Durable async execution, per-target results | Agreed direction |
| Exact target snapshot after confirmation | Agreed direction |
| Immutable configuration revision | Agreed, inherited Capability 03 |
| Offline wait with deadline | Agreed direction |
| All-at-once with bounded concurrency for PoC | Proposed V1 scope, accepted discussion |
| Retry/cancel/rollback as distinct actions | Agreed direction |
| Native Supervisor + OpAMP | Agreed implementation focus |
| Package upgrades, advanced rollout/scheduling | Deferred / product extension |
| Detailed logical components, state machine, ports, storage, Restate usage | Open; design before coding |

Open questions for technical design:

- Plan lifetime, revalidation, target eligibility and confirm concurrency semantics.
- Transaction boundaries between Deployment and Assignment, idempotency keys, persisted attempts, restart/recovery.
- Assignment generation, enrollment/session fencing, OpAMP hash/status correlation, repeated content and late evidence.
- Offline deadlines, backoff, retry limits, delivery failure classes, in-flight cancellation and outcome uncertainty.
- Desired-state behavior after terminal failure, native rollback, timeout or cancellation; avoid indefinite replay of bad config.
- Rollback baseline retention, shared config scope, mixed target baselines and policy conflict resolution.
- Success criteria per runtime/operation, health/telemetry evidence availability, advanced rollout gates.
- Authorization, audit, redaction, event contracts, history retention, concurrency limits and workflow durability choices.

These questions are not blockers to completing product capability analysis; they are inputs for detailed design and E2E acceptance before implementation. Preserve existing durable enrollment/revoke invariants during migration.

## 9. Conclusion and handoff

Deployment Management turns approved changes into observable execution. It reuses Configuration Management, Component & Integration Management, Runtime Extension Contracts, Agent Registry, Observation Management and OpAMP delivery. It does not own native config semantics or business assets.

**Progress at this handoff:** Capability 01–05 analyzed and documented (5/8); Capability 07 discussed but not yet documented; Capability 06 and 08 pending detailed discussion. Capability 05 product direction accepted; implementation progress not measured here. Logical design to be refined before coding. Next unresolved capability in order: 06 — Configuration Policies.

## References (inherited)

- [Datadog Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/)
- [Bindplane documentation](https://docs.bindplane.com/)
- [OpAMP specification](https://opentelemetry.io/docs/specs/opamp/)
- Capability 01–04 working baseline, previous Deployment Management discussion, AR-IMMS Telemetry Agent source review. No new source audit or runtime tests in this document generation.

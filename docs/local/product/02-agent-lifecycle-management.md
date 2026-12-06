# Capability 02 — Agent Lifecycle Management

> **Status:** Capability analysis — working baseline v0.2, 2026-12-06 (OpenTelemetry-first)
> **Primary actor:** DevOps Engineer (Operator)
> **Vocabulary:** [Fleet Glossary](00-fleet-glossary.md)
> **Related:** [Fleet Manager Overview](00-fleet-manager-overview.md) · [Fleet Inventory](01-fleet-inventory.md)

Fleet Inventory giúp Operator quan sát Agent. Agent Lifecycle Management giúp Operator đưa Agent vào hệ thống, duy trì và kết thúc vòng đời quản lý của Agent một cách an toàn. Tài liệu phân tích nhu cầu người dùng trước, sau đó mới suy ra component; chưa freeze API, persistence schema hoặc state machine.

## 1. User Problem

Operator quản lý nhiều máy chủ, nhiều hệ điều hành và nhiều OTel distributions/versions. Runtime khác chỉ là hướng mở rộng. Họ muốn tận dụng Agent đang có thay vì phải thay toàn bộ telemetry stack để dùng Fleet Manager.

| Problem | Impact |
|---|---|
| AL-P01 — Cài đặt và đăng ký Agent thủ công trên từng máy | Tốn thời gian, onboarding không nhất quán |
| AL-P02 — Agent đã tồn tại nhưng chưa được quản lý | Không tận dụng được hạ tầng hiện có |
| AL-P03 — Không biết đăng ký thành công hay thất bại | Khó xác định Agent nào đã sẵn sàng |
| AL-P04 — Agent mất credential, gặp lỗi hoặc cài lại | Có thể mất khả năng quản lý, tạo duplicate hoặc mất lịch sử |
| AL-P05 — Nhiều Agent dùng phiên bản cũ | Khó bảo trì và nâng cấp hàng loạt |
| AL-P06 — Version mới không tương thích hoặc nâng cấp lỗi | Monitoring có thể bị gián đoạn |
| AL-P07 — Host ngừng hoạt động hoặc bị xâm nhập | Cần thu hồi quyền kết nối và quản lý |
| AL-P08 — Automation platform cần quản lý lifecycle | Không muốn thao tác thủ công qua UI |

**Product outcome:** Operator có thể onboard, connect, recover, maintain, upgrade và offboard Agent từ một nơi, trong phạm vi runtime và operation được hỗ trợ. Release baseline ưu tiên enrollment/revoke và interoperability OTel; remote package upgrade/scheduling là product roadmap, chưa phải yêu cầu release.

## 2. User Stories

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| AL-US01 | Đưa Agent mới vào Fleet | Simplified onboarding | P01 |
| AL-US02 | Kết nối Agent đã được cài đặt | Tận dụng hạ tầng hiện có | P02 |
| AL-US03 | Xem trạng thái đăng ký | Registration visibility | P03 |
| AL-US04 | Khôi phục kết nối Agent | Operational continuity | P04 |
| AL-US05 | Kiểm tra và nâng cấp phiên bản Agent | Version management | P05, P06 |
| AL-US06 | Khôi phục phiên bản trước nếu nâng cấp lỗi | Reliability | P06 |
| AL-US07 | Thu hồi quyền truy cập Agent | Security | P07 |
| AL-US08 | Ngừng quản lý Agent | Offboarding | P07 |
| AL-US09 | Tự động hóa lifecycle qua API | Automation | P08 |

## 3. User Workflow

### 3.1. Onboarding — Install New Agent và Connect Existing Agent

Fleet phải hỗ trợ hai trường hợp khác nhau. Không bắt buộc người dùng cài AR-IMMS Telemetry Agent nếu một runtime hiện có có thể kết nối qua management client/adapter tương thích.

| Install New Agent | Connect Existing Agent |
|---|---|
| Chọn Agent type/distribution | Chọn loại Agent đã có |
| Chọn OS và deployment environment | Kiểm tra version, environment, compatibility |
| Nhận hướng dẫn cài đặt phù hợp | Nhận hướng dẫn tích hợp management client |
| Đăng ký và provision credentials | Xác thực và kết nối Fleet endpoint |
| Xác minh registration, connection và capability | Xác minh identity, connection và capability |

```mermaid
flowchart TD
    A[Add Agent] --> B[Select runtime and environment]
    B --> C{Already installed?}
    C -->|No| D[Get install instructions]
    C -->|Yes| E[Get connection instructions]
    D --> F[Provision enrollment authorization]
    E --> F
    F --> G[Agent authenticates and registers]
    G --> H{Registered successfully?}
    H -->|No| I[Show actionable error / recovery]
    H -->|Yes| J[Verify control connection]
    J --> K[Inspect reported capabilities]
    K --> L[Agent appears in Fleet Inventory]
```

UI cần tách registration success khỏi connection success. Agent đã đăng ký có thể chưa kết nối; không hiển thị healthy hoặc ready nếu chưa đủ evidence.

### 3.2. UI concept — Add Agent

```text
Add Agent

Agent type:
  [ ] AR-IMMS Telemetry Agent
  [ ] OpenTelemetry Collector

Onboarding method:
  [ ] Install new Agent
  [ ] Connect existing Agent

Operating system:
  [ Linux ] [ Windows ] [ Other ]

Onboarding instructions
  Runtime-specific install/connect guidance
  Fleet endpoint and approved enrollment procedure
  Registration and connection verification
```

| Agent type | Onboarding guidance (illustrative) |
|---|---|
| AR-IMMS Telemetry Agent | Install nếu chưa có → tạo invitation → enroll → verify connection |
| OpenTelemetry Collector | Chuẩn bị Collector và OpAMP client tương thích → provision credentials → configure Fleet endpoint → verify capability |
| Other runtime / custom client | Extension only; không hiển thị như một runtime đã hỗ trợ trong onboarding |

UI trên chỉ chứa hai target OTel dự kiến; không phải danh sách Agent đã certified. Không expose Datadog hoặc custom non-OTel client như selectable option trong baseline. Với runtime không có cơ chế redeem invitation của AR-IMMS, Fleet cần một phương thức credential provisioning/enrollment phù hợp với client; contract này còn mở. Không bắt native OpAMP client implement proprietary enrollment flow chỉ để kết nối nếu có phương thức provisioning tương thích.

### 3.3. AR-IMMS onboarding và standalone onboarding

Trong AR-IMMS, Operator muốn gắn Agent với một Node đã đăng ký. Core xác định Node eligibility và business permission. Fleet thực hiện technical enrollment và báo kết quả để Core cập nhật Asset Association.

```mermaid
sequenceDiagram
    actor O as Operator
    participant C as Core Backend
    participant F as Fleet Manager
    participant A as AR-IMMS Agent
    O->>C: Request enrollment for Node
    C->>C: Check permission and Node eligibility
    C->>F: Create scoped invitation
    F-->>C: Invitation and enrollment instructions
    C-->>O: Show instructions
    O->>A: Execute onboarding instructions
    A->>F: Redeem invitation / authenticate
    F->>F: Persist Agent enrollment and credentials
    F-->>A: Enrollment result
    F-->>C: Durable enrollment event
    C->>C: Synchronize Asset Association
    A->>F: Establish OpAMP connection
    A-->>F: Report description and capabilities
```

Đây là logical sequence, không mô tả đầy đủ retry, transaction hoặc API hiện tại. Standalone consumer có thể gọi Management API trực tiếp và dùng onboarding không có Node association. Fleet không phụ thuộc Core để xử lý mọi registration.

### 3.4. Recovery — Khôi phục quyền quản lý

Operator có thể gặp các trường hợp khác nhau:

| Situation | Expected behavior |
|---|---|
| Mất mạng hoặc restart bình thường | Reconnect bằng credential hợp lệ, giữ Agent identity |
| Credential hết hạn hoặc bị mất | Sử dụng recovery/provisioning flow có authorization phù hợp |
| Credential rotation | Thay credential, giữ Agent identity và lịch sử; không tạo Agent mới |
| Reinstall / OS reset | Xác minh ownership/recovery proof trước khi tái sử dụng identity cũ |
| Agent đã revoke | Không tự reconnect bằng credential cũ; yêu cầu enrollment/recovery được cấp quyền lại |

Không đồng nhất mọi trường hợp thành re-enroll. Quy trình xác minh identity sau reinstall/clone là design question cần chốt trước implementation.

### 3.5. Upgrade — Nâng cấp Agent

Ví dụ Operator thấy 20 Agent sử dụng phiên bản cũ. Họ muốn cập nhật phiên bản mà không truy cập từng host và không làm hỏng monitoring.

```mermaid
flowchart TD
    A[Find outdated agents] --> B[Choose target version]
    B --> C[Check compatibility and upgrade capability]
    C --> D[Review deployment plan]
    D --> E{Confirm?}
    E -->|No| F[Return to plan]
    E -->|Yes| G[Deploy now / schedule when supported]
    G --> H[Monitor per-agent results]
    H --> I{Failure?}
    I -->|Yes| J[Investigate / retry / rollback]
    I -->|No| K[Verify reported runtime version and health]
```

Operator cần biết target nào eligible, version hiện tại/mục tiêu, tác động dự kiến, trạng thái từng Agent và lý do thất bại. Upgrade và rollback dùng chung Deployment Management với Configuration Management khi semantics phù hợp. Package Manager chỉ quản lý version/artifact compatibility; không tự xây một deployment engine khác.

Với containerized runtime hoặc vendor-native lifecycle, upgrade mechanism có thể khác. Không mặc định mọi Agent hỗ trợ remote binary replacement hay rollback. Remote upgrade/scheduling là target product feature, không phải chức năng đã sẵn sàng trong AR-IMMS hiện tại.

### 3.6. Offboarding — Ngừng quản lý Agent

| Action | Ý nghĩa | Kết quả |
|---|---|---|
| Disconnect | Ngắt control connection hiện tại | Agent có thể reconnect nếu quyền còn hợp lệ |
| Revoke | Thu hồi quyền xác thực/quản lý | Agent không thể tiếp tục dùng credential/enrollment đã revoke |
| Uninstall | Gỡ phần mềm từ host | Chỉ thực hiện nếu có explicit supported capability và local executor |
| Retire / stop managing (concept) | Kết thúc quan hệ quản lý, giữ lịch sử theo retention | Semantics và quan hệ với revoke cần chốt |

Ví dụ khi host bị xâm nhập, Operator có thể revoke quyền Fleet management từ xa. Fleet cần chặn session và operation đã mất authorization; không tuyên bố xóa phần mềm khỏi host nếu chưa có xác nhận.

**Revoke không mặc định đồng nghĩa uninstall hoặc ngừng gửi telemetry.** Với AR-IMMS, unlink có thể phối hợp thu hồi OTLP credential và Asset Association. Với external observability backend, Fleet chỉ revoke được credential mà nó sở hữu hoặc có quyền quản lý qua integration tương thích.

## 4. Functional Requirements

| ID | Requirement | Priority | Story |
|---|---|---|---|
| AL-FR01 | Chọn loại Agent và phương thức onboarding | Must have | US01, US02 |
| AL-FR02 | Tạo hướng dẫn đăng ký phù hợp runtime/environment | Must have | US01, US02 |
| AL-FR03 | Đăng ký và xác thực Agent | Must have | US01, US02 |
| AL-FR04 | Hủy hoặc hết hạn enrollment invitation | Must have | US01, US07 |
| AL-FR05 | Theo dõi kết quả enrollment | Must have | US03 |
| AL-FR06 | Hỗ trợ đăng ký lại và recovery | Must have | US04 |
| AL-FR07 | Thu hồi quyền quản lý Agent | Must have | US07, US08 |
| AL-FR08 | Quản lý credential lifecycle | Must have | US04, US07 |
| AL-FR09 | Kiểm tra runtime compatibility | Must have | US02, US05 |
| AL-FR10 | Quản lý catalog phiên bản Agent | Should have | US05 |
| AL-FR11 | Remote upgrade và rollback khi hỗ trợ | Should have | US05, US06 |
| AL-FR12 | Scheduled upgrades | Future | US05 |
| AL-FR13 | Remote uninstall khi hỗ trợ | Future | US08 |

AL-US09 (automation qua API) là yêu cầu xuyên suốt: các operation được hỗ trợ phải có documented, authorized Management API phù hợp. Không thêm FR mới thành commitment khi chưa review capability Governance & Audit.

Priority kế thừa từ trao đổi ban đầu và là product priority đề xuất, không phải tất cả đều phải hoàn thành trong một ngày hoặc trên mọi runtime.

### 4.1. Business Rules

- Một host có thể chạy nhiều Agent; hostname không phải stable Agent identity.
- Agent không bắt buộc liên kết với Node/asset của AR-IMMS.
- Restart/reconnect không được tạo Agent mới hoặc enrollment generation mới một cách vô cớ.
- Credential rotation không thay Agent identity hoặc làm mất lịch sử.
- Reinstall/clone không được tự động chiếm identity cũ.
- Revocation chặn credential và session thuộc trust generation cũ; re-enrollment cần authorization hợp lệ.
- Chỉ cung cấp operation mà runtime, adapter, reported capability và permission cho phép.
- Invitation hết hạn/hủy không được redeem để tạo enrollment mới; retry của operation hợp lệ cần semantics idempotent rõ ràng.
- AR-IMMS vẫn giữ invariant một active primary Agent association trên mỗi Node nếu đó là business rule hiện tại; không áp đặt cardinality này cho mọi external platform.
- Upgrade success phải dựa trên runtime-specific evidence, không chỉ kết quả gửi command.

Các invariant về enrollment generation, invite cancellation race và identity recovery phải được kiểm chứng trong contract/state machine. Không dùng các rule cấp cao này như một migration plan tự động.

## 5. System Design — logical components

| Problem / requirement | Component | Responsibility |
|---|---|---|
| AL-FR01/02/09 — runtime khác nhau | Runtime Catalog | Metadata runtime, compatibility, onboarding instructions |
| AL-FR03–06 — đăng ký an toàn | Enrollment Manager | Invitations, registration, recovery, idempotency |
| AL-FR03/05/06/07 — nhận diện xuyên suốt lifecycle | Agent Registry | Stable identity và lifecycle representation |
| AL-FR08/07 — kiểm soát quyền kết nối | Credential Manager | Issue, rotate, expire, revoke credentials |
| AL-FR07/13 — offboarding | Lifecycle Manager | Lifecycle transitions, revocation, retirement coordination |
| AL-FR10/11 — version và artifact | Package Manager | Version catalog, metadata, compatibility và integrity requirements |
| AL-FR11/12/13 — thao tác từ xa | Deployment Manager / operation execution | Async execution, status, rollback và scheduling khi hỗ trợ |
| AL-FR05/09 — runtime evidence | Connectivity / Observation / Capability Resolver | Connection status, reported version/health/capabilities, eligibility |
| AL-US09 — external automation | Management API | Authorized API access, resource contract |

```mermaid
flowchart TD
    U[Operator / External Platform] --> API[Management API]
    subgraph F[Fleet Manager]
        API --> E[Enrollment Manager]
        API --> L[Lifecycle Manager]
        API --> D[Deployment Manager]
        RT[Runtime Catalog] --> E
        RT --> D
        E --> R[Agent Registry]
        E --> C[Credential Manager]
        L --> R
        L --> C
        PK[Package Manager] --> D
        R --> D
        D --> P[Protocol Adapters]
        C --> P
        P --> O[Connectivity / Observation]
        O --> R
    end
    P <--> A[Agent / Supervisor / Lifecycle Manager]
```

Diagram thể hiện logical dependency, không yêu cầu tất cả box triển khai như service. Enrollment Manager, Credential Manager và Lifecycle Manager có thể nằm cùng Identity context. Lifecycle Manager phía Fleet không phải process manager chạy trên host; edge Supervisor/installer mới thực hiện local runtime operations.

### 5.1. Component mới và component tái sử dụng

| Component | Nguồn / hướng sử dụng |
|---|---|
| Agent Registry | Tái sử dụng Capability 01 |
| Connectivity Manager | Tái sử dụng Capability 01 |
| Observation Manager | Tái sử dụng Capability 01 |
| Capability Resolver | Tái sử dụng Capability 01 |
| Runtime Catalog | Capability 02; dùng tiếp cho Configuration/Integration/Deployment |
| Enrollment Manager | Capability 02; giữ nền tảng enrollment hiện tại |
| Credential Manager | Capability 02 |
| Lifecycle Manager | Capability 02 |
| Package Manager | Capability 02; remote package lifecycle mở rộng sau |
| Deployment Manager | Tái sử dụng, sẽ được phân tích đầy đủ tại Capability 05 |
| Governance & Audit | Cross-cutting; phân tích chi tiết tại Capability 08 |

### 5.2. Stable identity và ownership

```mermaid
erDiagram
    AGENT ||--o{ ENROLLMENT : establishes
    ENROLLMENT ||--o{ CREDENTIAL : authorizes
    ENROLLMENT ||--o{ PROTOCOL_IDENTITY : binds
    PROTOCOL_IDENTITY ||--o{ SESSION : connects
    AGENT ||--o{ OBSERVATION : reports
    AGENT ||--o{ EXTERNAL_ASSOCIATION : may_reference
```

Đây là conceptual relation, không phải database schema. `Agent` phải là first-class resource độc lập credential. `Enrollment` đại diện trust generation; `ProtocolIdentity` (ví dụ OpAMP instance UID) và `Session` không thay thế canonical Agent ID. External association là optional opaque reference; Core sở hữu Asset Association và Node semantics.

Physical collection migration, uniqueness, canonical generation ID, identity ownership proof và compatibility với binding/credential ID cũ còn phải chốt.

### 5.3. Lifecycle journey (conceptual, not formal state machine)

```mermaid
flowchart LR
    A[Onboard] --> B[Register]
    B --> C[Operate]
    C --> D[Maintain / Recover]
    D --> C
    C --> E[Offboard / Revoke]
    E -. Authorized re-enrollment .-> A
```

Các bước là user journey, không phải enum lifecycle cuối cùng. Connectivity, health, trust lifecycle, package version và configuration status phải là các dimension độc lập.

## 6. OpenTelemetry-first onboarding và capability boundary

| Runtime / mode | Onboarding | Management scope |
|---|---|---|
| AR-IMMS Telemetry Agent + Supervisor | Invitation-based path hiện tại | Mục tiêu inventory, enrollment/revoke, remote configuration; cần verify |
| Standalone OTel + compatible OpAMP client | Credential provisioning/connect | Theo capability client và adapter được kiểm thử |
| Other runtime (Datadog, Fluent Bit, custom non-OTel) | Deferred; cần compatible client/adapter và provisioning contract | Không thuộc release/test scope; không tuyên bố native compatibility |

Runtime Catalog không chỉ là danh sách tên Agent. Operator cần biết environment/version support, onboarding prerequisites, operation support và các giới hạn đã được kiểm chứng. Capability Resolver kết hợp catalog với reported capability, adapter support và authorization hiện tại.

Không yêu cầu runtime mở rộng sau này chạy chung một installer, một Supervisor hoặc một native config format. Baseline chỉ phát triển OTel + OpAMP. Không xây vendor-specific installer, dynamic plugins hoặc SDK bên thứ ba. Fleet quản lý intent và execution results; local lifecycle manager chịu trách nhiệm thực thi và recovery tại host.

## 7. Đối chiếu source hiện tại (AS-IS vs TO-BE)

Tổng hợp source review trước đó, không thực hiện kiểm thử mới trong lượt lưu tài liệu này.

| Feature | Hiện trạng được ghi nhận | Hướng xử lý |
|---|---|---|
| Invitation-based enrollment | Đã có | Giữ semantics, tổng quát hóa consumer integration |
| Durable enrollment, idempotency, recovery | Đã có nền tảng | Giữ transaction, retry và fencing |
| Credential issuance | Đã có OpAMP/OTLP | Tách trust identity khỏi credential; optional data-plane integration |
| Revocation | Đã có | Giữ invariant, chốt credential/session fencing |
| OpAMP authentication | Đã có | Tái sử dụng, mở rộng report/capability path |
| AR-IMMS Asset Association (legacy binding) | Đã có | Core sở hữu Asset Association, Fleet enforce technical constraints |
| Independent Agent Registry | Cần hoàn thiện | First-class Agent identity, migration khỏi credential-centric model |
| Platform-independent onboarding | Cần điều chỉnh | Management principals, optional association, client-compatible provisioning |
| Runtime Catalog | Cần bổ sung | Chỉ publish compatibility đã xác minh |
| Credential rotation | Cần hoàn thiện | Không làm thay đổi Agent identity/enrollment generation |
| Remote upgrade | Chưa có đầy đủ | Package + Deployment + edge executor, theo capability |

Không rewrite enrollment engine chỉ để đổi tên `installations` hoặc thêm runtime. Tách các trách nhiệm gây coupling, giữ contract correctness hiện tại trong migration.

### 7.1. Telemetry Agent compatibility — keep, refine, verify

Không redesign Agent. Theo review source Telemetry Agent trước đó, native Supervisor đã được chuẩn bị remote config và automatic rollback, có mock Fleet E2E test; chưa thực thi production Fleet E2E. Giữ local identity, bootstrap, credentials, discovery, dependencies, local operations và process ownership của Supervisor.

Cần review contract `node_id` đang bắt buộc trong Fleet enrollment response của AR-IMMS Agent, legacy Core enrollment/Gateway repository và credential source. Standalone OTel không cần implement proprietary AR-IMMS invitation redemption nếu provisioning bằng cơ chế được hỗ trợ. Không đổi identity/revoke semantics hoặc xóa dependency cũ trước khi có compatibility/migration plan.

Kiểm chứng hai đường onboarding: (1) AR-IMMS Telemetry Agent enroll qua Core/Fleet và kết nối native Supervisor; (2) standalone OTel Collector + compatible Supervisor được provision trực tiếp qua Fleet, không có Node hoặc Core. Với cả hai, xác minh identity, connection, actual capabilities, config apply và rollback theo scope đã chọn. Không coi một mock OpAMP client là bằng chứng production compatibility.

## 8. Acceptance scenarios (đề xuất)

| Scenario | Expected behavior |
|---|---|
| Enroll Agent mới | Một Agent identity, enrollment và credential hợp lệ; có registration status |
| Connect existing compatible Agent | Không bắt buộc cài AR-IMMS Host Agent nếu có supported provisioning path |
| Redeem retry / duplicate request | Không tạo duplicate Agent/enrollment ngoài semantics contract |
| Invitation hết hạn/hủy | Không cấp trust mới từ invitation đã mất hiệu lực |
| Restart Agent | Giữ identity, reconnect bằng quyền hợp lệ |
| Rotate credential | Giữ Agent identity và lịch sử; quyền cũ bị xử lý theo rotation contract |
| Revoke Agent | Chặn kết nối và operation thuộc trust đã revoke |
| Re-enroll sau revoke | Authorized generation mới, stale session/event không ghi đè |
| Standalone enrollment | Không cần Node/Rack/Site hoặc Core để quản lý technical Agent |
| Unsupported upgrade | Hiển thị không eligible, không gửi unsupported operation |
| Supported upgrade thất bại | Report failure/recovery; không giả báo version mới đang chạy |
| Offboard external Agent | Không tự tuyên bố đã uninstall hoặc revoke external backend credentials |

Đây là acceptance scenarios để chuẩn bị thiết kế, không phải kết quả test đã chạy. Những scenario remote upgrade/rotation phụ thuộc scope release được chọn. Standalone OTel provisioning là target interoperability cần kiểm chứng; exact auth contract còn mở.

## 9. Open design questions

- Agent ID được provision/verify thế nào, recovery proof và cloned host behavior ra sao?
- Một Agent có nhiều protocol identity/management client hay không? Session fencing được áp dụng thế nào?
- Invitation policy có cho phép nhiều pending invitations trên cùng external association slot không? Race với cancel/revoke xử lý thế nào?
- Canonical enrollment generation ID là gì, compatibility với credential ID/binding ID hiện tại thế nào?
- External association có optional reference và cardinality ra sao? Core–Fleet giữ invariant bằng contract nào?
- Standalone native OpAMP client nhận credential qua phương thức nào? Cách công bố runtime compatibility?
- Phân biệt disconnect, revoke, retire, uninstall, retention và recovery thế nào trong API/state machine?
- Runtime catalog/version catalog có owner và data source nào? Upgrade/package execution cần những evidence gì?
- Quản lý secrets, credential scope/expiry/rotation và audit theo Governance & Audit ra sao?

Không cần giải quyết toàn bộ câu hỏi bằng code ngay. Đây là input cho Domain Model, Component Contracts, OpenAPI/Event Contracts và State Machines sau khi hoàn thành capability analysis.

## 10. Conclusion

Agent Lifecycle Management giúp Operator quản lý trọn vòng đời Agent một cách tập trung, an toàn và trong phạm vi OTel-based Agent đã kiểm chứng, với extension boundary cho runtime khác. Fleet phải hỗ trợ stable identity, authenticated enrollment và lifecycle controls mà không phụ thuộc AR-IMMS Node hoặc một observability backend cụ thể. Cần bảo toàn nền tảng enrollment/revocation đã xây dựng, chỉ refactor những boundary thực sự cản trở product capability.

**Related next capability:** Configuration Management đã được thảo luận; xem [Overview §7.4](00-fleet-manager-overview.md#74-configuration-management--decisions-from-capability-03). Tiếp tục Capability 04 — Integration Management.

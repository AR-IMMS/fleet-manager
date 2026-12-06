# Fleet Manager — Domain Glossary & Naming Convention

**Version:** 0.3 — Consolidated working terminology baseline (8 capabilities; OpenTelemetry-first)
**Date:** 2026-12-06
**Audience:** Operators (DevOps Engineers), product designers, developers, architects and AI coding agents.
**Companion documents:** [System Overview](00-fleet-manager-overview.md) · [01 Fleet Inventory](01-fleet-inventory.md) · [02 Agent Lifecycle](02-agent-lifecycle-management.md) · [03 Configuration](03-configuration-management.md) · [04 Component & Integration](04-component-and-integration-management.md) · [05 Deployment](05-deployment-management.md) · [06 Policies](06-configuration-policies.md) · [07 Diagnostics](07-troubleshooting-and-diagnostics.md) · [08 Governance](08-governance-and-audit.md).

## 1. Purpose and scope

Glossary là từ điển ngôn ngữ chung (ubiquitous language) của Fleet Manager và boundary tích hợp AR-IMMS. Mục đích là để Operator, Developer và Solution Architect hiểu cùng một khái niệm theo cùng một nghĩa, không phải để tạo thêm entity hoặc module cho mỗi từ.

- Ưu tiên thuật ngữ quen thuộc trong công nghiệp, rõ ràng từ góc nhìn người dùng.
- Dùng thuật ngữ chuẩn OpAMP tại protocol boundary; dùng OpenTelemetry semantic conventions cho telemetry/resource attributes khi phù hợp.
- Tham khảo vocabulary sản phẩm của Datadog Fleet Automation và Bindplane; không coi vocabulary của một vendor là tiêu chuẩn bắt buộc cho mọi Agent.
- Các khái niệm như Agent ID, Enrollment Generation, Asset Association và Assignment là quy ước domain được đề xuất cho Fleet; không khẳng định là khái niệm do OpAMP quy định.
- Mỗi thuật ngữ có phạm vi và owner rõ ràng. Không dùng một từ cho nhiều lifecycle khác nhau.
- Định nghĩa ở đây là target semantics. Không tự động đổi API, database, event, state machine hay migration hiện tại theo glossary. Các câu hỏi về identity/recovery, association cardinality và wire compatibility vẫn cần chốt ở design deliverables.

### 1.1. Scope decision v0.3

Fleet Manager là nền tảng API-first cho OpenTelemetry-based agents, extensible by design. Implementation và interoperability target hiện tại là AR-IMMS Telemetry Agent + Supervisor và standalone OTel Collector + compatible Supervisor, dùng OpAMP. Native OTel YAML là source of truth; pipeline graph là projection. Guided editing, Component & Integration Catalog và Live Preview đã được ghi nhận trong product design (Capability 04); không mặc định mọi YAML round-trip hoặc runtime đều được hỗ trợ. Vendor khác là future extension, không phải feature được hỗ trợ hay acceptance requirement hiện tại. Giữ vocabulary generic ở domain boundary; thuật ngữ OTel chỉ áp dụng tại runtime-specific boundary.

### 1.2. Revision notes

- Giữ identity/lifecycle, legacy mappings và protocol terminology từ v0.2.
- Đồng bộ Capability 03–05, bao gồm bản Capability 04 mới nhất có Live Preview.
- Bổ sung Policy, Troubleshooting và Governance vocabulary từ Capability 06–08.
- Tám capability đã có business documentation. Các thuật ngữ không freeze implementation, storage, permission model, policy enforcement hay state enums. Overview v0.2 chưa được sửa trong lần cập nhật này.

## 2. Reference vocabulary — tiêu chuẩn và sản phẩm

| Reference | Tính chất | Áp dụng vào Fleet |
|---|---|---|
| OpenTelemetry OpAMP specification [1] | Open protocol specification | Agent, Supervisor, Client/Server, Instance UID, capabilities, remote/effective config, package status |
| OpenTelemetry semantic conventions [2–4] | Semantic conventions cho telemetry resources | Host, process, service instance, standardized attributes; không thay thế Fleet identity |
| OpenTelemetry Collector management [5] | Reference implementation guidance | Native client hoặc Supervisor, local execution |
| Datadog Fleet Automation [6–9] | Product/API vocabulary | Agents, Fleet View, configuration, integrations, deployments, policies, remote management |
| Bindplane [10–12] | Product/API vocabulary | Agents, configuration, labels, rollout, configuration snapshots |
| Kubernetes [13–14] | Declarative management reference | Desired state, observed status, labels/selectors; không copy nguyên API semantics |
| RFC 5280 [15] | X.509 PKI standard | Certificate và certificate revocation khi sử dụng X.509; không dùng để định nghĩa toàn bộ enrollment lifecycle |

Không có một tiêu chuẩn duy nhất định nghĩa toàn bộ Fleet Manager. Những từ sau là sự kết hợp giữa thuật ngữ công nghiệp và quyết định domain của sản phẩm này.

## 3. Product-facing vocabulary — Operator cần biết

Đây là từ vựng ưu tiên trên UI, user story, hướng dẫn vận hành và product documentation. Tên tiếng Anh là canonical term; tiếng Việt giải thích ý nghĩa, không phải yêu cầu localization cuối cùng.

| Canonical term | Ý nghĩa với Operator | Ví dụ |
|---|---|---|
| Fleet | Tập hợp các Agent được quản lý trong phạm vi đang xét | Fleet của môi trường production |
| Fleet Manager | Nền tảng quản lý tập trung telemetry agents | Quản lý Agent từ một nơi |
| Operator | Người vận hành Agent, thường là DevOps/SRE | Xem trạng thái, triển khai config |
| Agent | Một đơn vị phần mềm thu thập/xử lý/chuyển telemetry được Fleet nhận diện và quản lý | Một Collector trên server A |
| Agent Type | Loại runtime/management mode mà Agent sử dụng | AR-IMMS Telemetry Agent, standalone OTel Collector; vendor khác future |
| Host | Môi trường máy tính nơi phần mềm chạy; có thể là máy vật lý hoặc VM | Laptop Windows, Linux VM |
| Asset | Tài nguyên hạ tầng trong hệ thống nghiệp vụ của consumer | Rack, Node, thiết bị trong AR-IMMS |
| Node | Asset biểu diễn một thiết bị/máy tính được AR-IMMS quản lý | Node-01; không bắt buộc trong Fleet standalone |
| Fleet Inventory | Danh sách và trạng thái Agent | Tìm Agent lỗi, lọc OS/version |
| Agent Details | Thông tin chi tiết một Agent | Runtime, health, config, capabilities |
| Agent Group | Nhóm Agent dùng để tổ chức hoặc chọn mục tiêu | Production collectors; membership có thể tĩnh hoặc theo điều kiện |
| Label | Metadata key-value dùng phân loại, tìm kiếm và targeting | `environment=production` |
| Tag | Metadata theo convention của runtime/vendor hoặc cách gọi phổ biến trên UI | Datadog `team:backend`; có thể normalize nhưng phải giữ semantics gốc |
| Configuration | Tài nguyên mô tả Agent cần hoạt động như thế nào | Host monitoring configuration |
| Configuration Revision | Một phiên bản nội dung cấu hình đã lưu, không sửa trực tiếp | Revision 3 |
| Integration | Khả năng kết nối và thu thập từ một hệ thống/dịch vụ cụ thể | Redis, PostgreSQL, Docker |
| Configuration Template | Cấu hình mẫu có thể tái sử dụng để tạo config | Linux host metrics template |
| Deployment | Một lần triển khai thay đổi đến Agent đã chọn | Bật Redis monitoring cho 20 Agent |
| Deployment Plan | Bản xem trước Agent bị tác động, thay đổi và điều kiện thực thi | Preview config diff trước khi confirm |
| Rollout | Cách phân phối deployment theo nhóm/giai đoạn/thời gian | Canary trước, triển khai phần còn lại sau |
| Rollback | Thực hiện thay đổi khôi phục nội dung hoặc phiên bản trước | Quay về configuration revision 2 |
| Configuration Policy | Quy tắc duy trì trạng thái cấu hình cho một phạm vi Agent | Mọi production Agent phải bật logs |
| Package | Đơn vị phần mềm hoặc addon có thể phân phối/cài đặt | Collector binary package |
| Agent Version | Phiên bản phần mềm Agent thực sự đang chạy hoặc đã report | Collector 0.160.0 (ví dụ) |
| Upgrade | Nâng cấp phiên bản phần mềm Agent | Nâng Collector lên bản được hỗ trợ |
| Diagnostic Request | Yêu cầu thu thập thông tin chẩn đoán có giới hạn | Collect Agent logs |
| Support Bundle | Gói dữ liệu chẩn đoán đã xử lý bí mật phù hợp | Agent logs và runtime details |
| Audit Trail | Lịch sử thao tác quản lý và người thực hiện | Ai triển khai revision 3, khi nào |
| Monitoring Gap | Khoảng trống giữa đối tượng cần giám sát và evidence giám sát hiện có | Có Redis nhưng chưa thu thập Redis metrics |
| Component Catalog | Danh mục component có thể cấu hình theo runtime/compatibility | OTel filter, batch, redis |
| Integration Catalog | Danh mục boilerplate phục vụ mục tiêu giám sát | Redis monitoring |
| Live Configuration Preview | Thử tác động của draft trên sample telemetry trong môi trường cô lập | Before/after filter preview |
| Configuration Compliance | Mức đáp ứng configuration policy theo evidence | Production baseline matched |
| Policy Conflict | Hai policy có intent không tương thích trên cùng scope | Hai revision khác nhau cho một Agent |
| Remediation | Khắc phục sai lệch theo authority và change controls | Corrective deployment |
| Pipeline Diagnostics | Điều tra lỗi trên pipeline đang hoạt động | Export failures |
| Agent Self-Monitoring | Theo dõi chính Agent/runtime qua internal telemetry | Queue utilization |
| Change Approval | Phê duyệt thay đổi theo phạm vi và nội dung cụ thể | Production deployment approval |
| Secret Reference | Tham chiếu tới secret, không phải giá trị secret | `${env:REDIS_PASSWORD}` |

**Quy ước:** dùng `Agents` thay cho `Installations` trên Fleet Inventory; dùng `Agent Type` hoặc `Agent Version` trên UI thay cho Runtime Profile/Package Revision nếu không cần chi tiết kỹ thuật. Không hiển thị generic `Manageable` như cam kết mọi thao tác đều khả dụng; hiển thị khả năng theo action.

## 4. Identity and lifecycle — phân biệt những thuật ngữ dễ nhầm

### 4.1. Core concepts

| Term | Canonical definition | Owner / scope | Không đồng nghĩa với |
|---|---|---|---|
| Agent | Một managed runtime resource có danh tính bền vững trong Fleet, xuyên suốt những lần kết nối và rotate credential hợp lệ | Fleet | Host, process, credential |
| Agent ID (`agent_id`) | Định danh canonical của Agent trong Fleet; duy trì khi reconnect/rotation, tái sử dụng sau reinstall chỉ nếu chứng minh ownership | Fleet | `host.id`, PID, OpAMP UID |
| Installation | Việc hoặc kết quả cài phần mềm tại host; có thể có installation record nếu thực sự cần theo dõi vòng đời cài đặt | Edge/package management | Agent inventory resource |
| Enrollment | Quá trình thiết lập quan hệ tin cậy cho Agent với Fleet; trong domain, enrollment record đại diện một lần/quãng quan hệ tin cậy được cấp quyền | Fleet | Installation, Asset Association, session |
| Enrollment ID (`enrollment_id`) | Định danh của một enrollment record / trust generation, không thay đổi khi rotate credential trong cùng enrollment | Fleet; target convention | Agent ID, credential ID |
| Enrollment Generation | Khái niệm phân biệt trust relationship hiện tại với các lần cấp quyền trước; ID/generation fencing chi tiết cần chốt | Fleet; internal | Assignment generation |
| Enrollment Invitation | Quyền có thời hạn để bắt đầu enrollment theo scope được cấp; invitation ID khác token bí mật | Fleet | Enrollment đã hoàn thành |
| Enrollment Token | Secret bootstrap để redeem invitation hoặc thực hiện flow enrollment tương thích | Fleet / Edge | Credential hoạt động lâu dài |
| Enrollment Attempt | Một lần thử thực hiện enrollment, có thể retry/resume theo contract | Fleet / Edge theo boundary | Enrollment thành công |
| Credential | Phương tiện xác thực hoặc bằng chứng quyền truy cập của principal (token, key/certificate tương ứng cơ chế xác thực) | Issuing authority | Agent identity |
| Credential ID (`credential_id`) | Định danh không phải secret dùng tham chiếu một credential | Issuer | Credential value, enrollment ID |
| Principal | Danh tính đã xác thực của caller: management client, Agent hoặc workload | Authentication boundary | User display name hoặc hostname |
| Protocol Identity | Định danh Agent ở một giao thức quản lý | Protocol adapter / identity boundary | Canonical Agent ID |
| OpAMP Instance UID (`instance_uid`) | Định danh 16 byte của Agent instance theo OpAMP; không phải định danh business asset | OpAMP | Agent ID, session ID, credential |
| Session | Một phiên tương tác/kết nối control channel được xác thực; vòng đời ngắn hơn Agent | Connectivity | Enrollment, Agent lifetime |
| Asset Association | Quan hệ nghiệp vụ giữa Agent và một Asset của consumer | Core/external consumer | Credential binding, enrollment |
| External Reference | Tham chiếu opaque đến resource bên ngoài Fleet, ví dụ namespace/type/id | Consumer semantics; Fleet lưu nếu cần | Fleet sở hữu Node/Rack/Site |
| Association Slot | Vai trò liên kết kỹ thuật tùy chọn để bảo vệ uniqueness, nếu integration yêu cầu | Consumer + Fleet contract | Agent Group, bắt buộc một Agent/host |

OpAMP quy định `instance_uid` giữ nguyên trong vòng đời process theo khuyến nghị của spec và có thể được server yêu cầu thay đổi. Không giả định UID tồn tại xuyên reinstall/restart đối với mọi client. AR-IMMS có thể có behavior persistence riêng, cần test. [1]

Agent là đơn vị quản lý; không giả định mỗi host có đúng một Agent hay mỗi process OS có đúng một Agent resource. Đối với AR-IMMS hiện tại, Host Agent + Supervisor + Collector được xem như một managed unit, không mặc định tạo ba Fleet Agent records. Cardinality giữa Agent và protocol identities cần chốt ở Domain Model.

### 4.2. User actions — động từ chính thức

| Action / UI label | Ý nghĩa | Không được suy ra |
|---|---|---|
| Add Agent | Bắt đầu onboarding: cài mới hoặc kết nối phần mềm có sẵn | Agent đã online |
| Install Agent | Cài phần mềm lên host | Đã được Fleet cấp quyền |
| Enroll Agent | Thực hiện thiết lập trust với Fleet | Đã kết nối thành công hoặc được gắn Asset |
| Register Agent | Đăng ký Agent vào registry; trong UI có thể dùng cho kết quả onboarding, nhưng không đặt một API register thứ hai nếu cùng semantics với enrollment | Installation, reconnect |
| Connect Agent | Thiết lập control connection; UI Connect Existing Agent là workflow onboarding | Tạo Agent identity mới mỗi lần connect |
| Reconnect | Thiết lập lại control connection sau khi gián đoạn | Enrollment mới |
| Recover Agent | Khôi phục quản lý thông qua flow có authorization/proof hợp lệ | Cho phép chiếm Agent ID cũ chỉ dựa hostname |
| Rotate Credential | Thay credential trong scope cho phép, giữ Agent identity | Re-enrollment bắt buộc |
| Cancel Invitation | Hủy quyền bootstrap chưa redeem; concurrent redeem cần xử lý atomically | Revoke Agent đã enroll |
| Disconnect | Kết thúc control connection hiện tại | Thu hồi quyền reconnect |
| Revoke Agent Access | Thu hồi quyền quản lý được cấp; chặn credential/session thuộc scope hoặc enrollment đã revoke | Uninstall, revoke mọi external telemetry credentials |
| Revoke Credential | Vô hiệu hóa credential cụ thể | Mọi credential khác và toàn bộ Agent đều bị revoke |
| Re-enroll | Thiết lập trust mới có authorization, xử lý identity proof theo policy | Reconnect bình thường |
| Link to Asset | Tạo Asset Association trong consumer platform | Enroll Agent lần nữa |
| Unlink from Asset | Kết thúc Asset Association trong consumer platform | Tự động xóa Agent; AR-IMMS có thể quy định workflow revoke đi kèm |
| Stop Managing / Retire Agent | Kết thúc quan hệ quản lý theo policy, giữ lịch sử phù hợp | Hard delete, uninstall; chi tiết retention/revoke cần chốt |
| Uninstall Agent | Gỡ phần mềm tại host khi có executor hỗ trợ | Chỉ cần xóa record trong Fleet |

**Không sử dụng `Remove Agent` cho mọi hành động trên.** Nếu cần button tên đó, confirmation phải mô tả chính xác sẽ revoke, retire, unlink hay uninstall.

### 4.3. Ví dụ AR-IMMS — hai Agent trên một host

```mermaid
flowchart TD
    N[Node / Asset in AR-IMMS] -->|Asset association A| A[Agent A: OTel Collector]
    N -->|Asset association B if allowed| B[Agent B: another runtime]
    A --> E1[Enrollment 1: revoked]
    A --> E2[Enrollment 2: current]
    E2 --> C1[Credential A: old]
    E2 --> C2[Credential B: current]
    E2 --> P[OpAMP instance UID]
    P --> S[Current session]
```

Diagram minh họa semantic separation, không phải ERD và không thay đổi business rule AR-IMMS hiện tại (một active primary telemetry Agent binding trên một Node). Association B chỉ tồn tại nếu consumer cho phép một vai trò khác. Một standalone Agent có thể enroll mà không có Node hay Asset Association.

## 5. Runtime and connectivity — developer vocabulary

| Term | Meaning | Boundary |
|---|---|---|
| Runtime | Phần mềm thực thi chức năng telemetry thực tế | Edge |
| Distribution | Bản phân phối của runtime, có thể có component set khác nhau | Runtime catalog |
| Runtime Profile | Metadata/compatibility của runtime type và distribution, supported formats/operations | Fleet; không phải native config schema |
| Runtime Catalog | Danh mục profile, runtime version và hướng dẫn onboarding tương thích | Fleet |
| Runtime Handler | Logic đặc thù runtime như native parsing, validation, compatibility, interpretation, render hoặc diff | Fleet runtime extension boundary; implementation đầu tiên OTel |
| Configuration View Provider | Responsibility tạo structured view/graph từ native configuration; có thể nằm trong Runtime Handler | Runtime-specific read model; không phải deployment engine |
| Runtime Extension Contract | Small capability-based ports/interfaces mà runtime implementation tuân thủ | Fleet extension boundary; không bắt buộc mọi runtime implement mọi operation |
| Runtime Registry | Đăng ký/resolve runtime implementation và capability ports | Fleet; khác Agent Registry và Runtime Catalog |
| Shared Toolkit | Các utilities dùng lại cho bundle, schema, template, diff, diagnostics, catalog loading và tests | Engineering; phát triển theo nhu cầu, không phải universal runtime semantics |
| Runtime Test Kit | Bộ contract tests cho runtime extension | Khác interoperability tests với Agent thực tế |
| UI Renderer | Client-side component hiển thị graph/form/native files theo runtime | UI; không thay thế server validation |
| Extensibility | Khả năng developer bổ sung runtime/protocol handler và UI bằng code mà không sửa generic lifecycle domain | Design property; không đồng nghĩa compatibility |
| Supported Runtime | Runtime/version/distribution/management mode đã được kiểm chứng theo scope công bố | Compatibility evidence; không chỉ là Runtime Profile có tên |
| Host Agent | Phần mềm AR-IMMS hỗ trợ bootstrap, local security và quản lý Supervisor | AR-IMMS Edge; không bắt buộc với mọi runtime |
| Supervisor | Thành phần quản lý local runtime process, có thể thực hiện OpAMP communication và apply/recovery tùy implementation | Edge |
| Collector | Runtime OpenTelemetry tiếp nhận, xử lý, xuất telemetry | OTel-specific |
| OpAMP | Open Agent Management Protocol — giao thức management, không phải deployment engine | Protocol |
| OpAMP Client | Thành phần thực hiện client-side OpAMP, có thể in-process hoặc Supervisor | Edge |
| OpAMP Server | Thành phần thực hiện server-side OpAMP | Fleet delivery |
| Protocol Adapter | Chuyển đổi intent và report giữa Fleet domain và giao thức cụ thể; độc lập Runtime Handler | Fleet delivery; OpAMP là implementation hiện tại được ưu tiên |
| Connectivity Manager | Theo dõi control connections/session lifecycle và freshness | Fleet |
| Capability | Khả năng hỗ trợ một operation hoặc báo cáo một loại thông tin | Runtime/client/adapter |
| Compatibility | Mức tương thích của runtime version, distribution, platform và thao tác cụ thể | Fleet validation |
| Capability Resolver | Xác định operation được hỗ trợ/cho phép theo profile, adapter, report và policy | Fleet |
| Heartbeat | Tín hiệu liveness của control channel theo contract | Connectivity; không phải health proof của runtime |
| Management Endpoint | Địa chỉ để Agent kết nối control plane | Fleet |
| Telemetry Destination | Đích gửi telemetry, độc lập với management endpoint | Data plane |

`Supported` khác `Authorized` và `Available now`: Agent có thể hỗ trợ remote config nhưng caller không có quyền hoặc Agent đang offline. Không dùng một cờ boolean để che mất lý do thao tác không khả dụng.

## 6. Observation and state

| Term | Meaning | Example / distinction |
|---|---|---|
| Observation | Thông tin Agent báo cáo hoặc evidence đã nhận về runtime/management state | Version, capabilities, health, config status |
| Status Report | Message hoặc nhóm dữ liệu được Agent gửi qua management protocol | Native OpAMP AgentToServer fields |
| Observation Manager | Logical responsibility tiếp nhận, validate, normalize, merge và lưu reported state | Thuộc Registry/Inventory theo working baseline; không bắt buộc service riêng |
| Agent Registry | Authoritative resource catalog cho Agent identity và lifecycle metadata; kết hợp observations để phục vụ inventory | Không suy ra inventory từ credential history trong target model |
| Reported State | Trạng thái gần nhất được báo cáo và lưu cùng source/freshness | Collector báo đang dùng revision/hash X |
| Desired State | Ý định đã lưu mà hệ thống muốn Agent đạt được | Gán revision 4 |
| Effective Configuration | Cấu hình Agent báo thực sự sử dụng sau native composition | Local + remote config; không mặc định verified độc lập |
| Execution State | Tiến độ/kết quả của một operation hoặc deployment target | Pending, applying, succeeded |
| Evidence | Dữ liệu có nguồn và thời điểm hỗ trợ một kết luận | RemoteConfigStatus + protocol hash |
| Freshness | Mức độ mới của evidence theo threshold phù hợp | Health report stale sau thời hạn quy định |
| Drift | Sai khác có evidence giữa desired state và trạng thái quan sát được trong cùng scope | Remote config khác revision mong muốn |
| Reconciliation | Đánh giá và điều chỉnh để state hội tụ về desired intent theo policy | Reconnect rồi nhận config đang pending |
| Compliance | Đáp ứng điều kiện policy đã định nghĩa | Production config matches policy |
| Telemetry | Metrics, logs, traces và các tín hiệu quan sát khác | CPU, RAM, Redis metrics, Collector process metrics |

Observation và Telemetry có thể cùng mô tả Agent, nhưng khác mục đích, lifecycle và storage. Fleet không trở thành time-series monitoring backend chỉ vì Agent có process metrics.

### 6.1. Status dimensions — không dùng một `Agent.status` tổng hợp

| Dimension | Vocabulary minh họa | Câu hỏi |
|---|---|---|
| Registration/trust lifecycle | Registered, Revoked, Retired (semantics cần freeze) | Agent còn được quản lý hợp lệ không? |
| Connectivity | Connected, Disconnected, Unknown | Control connection hiện tại ra sao? |
| Health | Healthy, Degraded, Unhealthy, Unknown | Runtime hoạt động ra sao theo evidence? |
| Freshness | Fresh, Stale, Unknown | Evidence có còn đáng tin theo thời gian? |
| Management eligibility | Supported, Unsupported, Unknown; Authorized/Denied, Available/Unavailable | Operation cụ thể có thực hiện được không? |
| Configuration sync | In sync, Drifted, Pending, Unknown | Desired config và observed config có khớp trong scope? |
| Deployment execution | Pending, Offered, Applying, Succeeded, Failed, Timed out, Cancelled... | Một operation tiến tới đâu? |
| Policy applicability | Applicable, Excluded, Not applicable, Conflict (illustrative) | Agent có thuộc phạm vi policy không? |
| Configuration compliance | Compliant, Non-compliant, Unknown | Fresh evidence có đáp ứng policy không? |
| Remediation execution | Pending, Succeeded, Failed, Blocked (illustrative) | Việc khắc phục tiến tới đâu? |

Đây là vocabulary minh họa cho UI và design, **không phải enum schema cuối cùng**. `Offline` là display synonym cho Disconnected nếu xác định được, không phải Unhealthy. `Applied` chỉ phản ánh config apply evidence, không khẳng định telemetry đã đến destination. `Unknown` (thiếu evidence) khác `Unsupported` (có căn cứ không hỗ trợ). Evidence stale cần giữ thời điểm, không hiển thị như trạng thái fresh.

## 7. Configuration, integration, deployment and policy

Các định nghĩa dưới đây được đồng bộ với Capability 03–08. Đây là domain/product vocabulary, không phải release commitment hay database schema.

| Term | Canonical definition | Distinction |
|---|---|---|
| Native Configuration | Nội dung config theo format và semantics của runtime; OTel YAML trong baseline | Không tạo Fleet DSL thay thế native format |
| Configuration Resource | Logical tài nguyên có tên, runtime scope và lịch sử revisions | Không phải nội dung đang chạy |
| Configuration Bundle | Tập hợp named files/raw content dùng cho một cấu hình, có thể chỉ một file | OpAMP AgentConfigMap là representation ở protocol boundary |
| Configuration Revision | Immutable version của một configuration resource/bundle | Không đồng nhất với version Agent binary |
| Local Configuration | Cấu hình do edge/operator/tool tại host quản lý | Không phải remote config |
| Remote Configuration | Cấu hình Fleet cung cấp qua management channel | Không mặc định replace toàn bộ local config |
| Effective Configuration | Kết quả composition runtime thực sự dùng theo report | Không đồng nhất với remote payload |
| Configuration Assignment | Quan hệ gán desired config cho Agent/scope | Không phải deployment history hay Asset Association |
| Assignment Generation | Monotonic fencing version của một lần thay đổi desired assignment | Không phải revision number; rollback tăng generation |
| Content Digest | Hash xác định chính xác nội dung theo canonicalization quy định | Không định danh lần deployment |
| Protocol Config Hash | Hash dùng correlation của native protocol remote config status | Không mặc định bằng content digest hoặc generation |
| Configuration Diff | So sánh thay đổi config theo runtime semantics | Preview không phải execution result |
| Component Definition | Declarative metadata, compatibility, parameter/UI schema và native template cho một runtime component | Không khẳng định binary hỗ trợ component đó |
| Component Instance | Component đã được khai báo trong native config với identifier/settings cụ thể | Không chứng minh đang chạy hoặc collecting |
| Integration Definition | Reusable operational boilerplate mô tả một hoặc nhiều components/config changes, prerequisites và metadata | Không khẳng định đã chạy trên host |
| Integration Instance | Một occurrence được cấu hình của integration cho mục tiêu cụ thể | Logical concept; persistence model chưa chốt |
| Integration Catalog | Tập hợp Integration Definitions | Không phải configuration engine thứ hai |
| Parameter Schema | Typed inputs và constraints của definition | Không thay thế native validation |
| UI Schema | Presentation hints của guided form | Không cấp authorization |
| Native Template | Native configuration boilerplate có parameters | Không tạo universal DSL |
| Dynamic Form Engine | Shared UI rendering dựa vào parameter/UI schema | Server vẫn validate |
| Configuration Composer | Runtime-specific logic áp dụng thay đổi vào native bundle, bảo vệ references và semantics | Không phải generic YAML merge hoặc deployment engine |
| Integration Configuration | Native configuration bật/tùy chỉnh integration | Sử dụng chung config deployment pipeline |
| Discovery | Thu nhận evidence về đối tượng/runtime/service đang tồn tại | Khác Available Components và enrollment |
| Target | Agent hoặc đối tượng được chọn cho operation | Không nhất thiết toàn bộ Group |
| Selector | Điều kiện tìm targets dựa trên metadata được phép | Không phải danh sách targets cố định |
| Target Snapshot | Tập targets chính xác của deployment đã confirm, kèm scope/generation cần thiết | Không tự mở rộng khi label thay đổi |
| Deployment Plan | Kết quả preview target, compatibility và diff | Không thực hiện side effect apply |
| Deployment | Resource theo dõi một lần thay đổi có scope, thời điểm và kết quả | Không phải package cài đặt hay software deployment của chính Fleet server |
| Deployment Target | Agent cụ thể được chọn cho deployment kèm scope/trust context thích hợp | Khác selector động |
| Target Execution | Trạng thái thực thi deployment trên từng Agent | Aggregate success không che target failure |
| Rollout Strategy | Cách sắp xếp, giới hạn và điều kiện rollout (cũng gọi Deployment Strategy trong tài liệu cũ) | Canary/batches, không phải config nội dung |
| Rollout | Quá trình đưa thay đổi đến targets theo strategy | Không tạo engine thứ hai chỉ vì vendor gọi khác |
| Retry | Thử lại operation/execution theo contract và idempotency | Không mặc định tạo deployment mới |
| Cancel | Ngừng tác vụ còn có thể dừng, theo evidence thực tế | Không bảo đảm thu hồi thay đổi đã áp dụng |
| Rollback | Thực hiện thay đổi mới khôi phục revision/version trước đó | Không xóa lịch sử hay giảm assignment generation |
| Last-known-good Configuration | Cấu hình đã có evidence hoạt động phù hợp trước thay đổi lỗi | Không tự đồng nghĩa revision liền trước |
| Configuration Policy | Declarative intent có scope, điều kiện và enforcement behavior | Deployment là một lần thực thi; policy duy trì intent |
| Package Revision / Version | Phiên bản artifact cụ thể với compatibility và integrity metadata | Không phải config revision |
| Artifact | File/bundle phần mềm hoặc diagnostic output được lưu/phân phối | Không phải Agent resource |
| Remote Operation | Thao tác quản lý từ xa có capability và execution/result contract | Không phải arbitrary shell |

### 7.1. OTel configuration and visualization vocabulary

| Term | Definition | Distinction |
|---|---|---|
| Native Editor | Trình chỉnh sửa native configuration files | Không phải universal visual builder |
| Configuration Projection | Structured read model suy ra từ native config | Không phải source of truth của revision |
| Pipeline Graph | Đồ thị wiring khai báo giữa component trong OTel pipelines | Không phải runtime traffic graph hoặc health evidence |
| Receiver | OTel component nhận/thu thập telemetry | Ví dụ hostmetrics, otlp, redis |
| Processor | OTel component xử lý telemetry trong pipeline | Ví dụ batch, filter, memory_limiter |
| Exporter | OTel component gửi telemetry ra destination | Ví dụ otlp |
| Connector | OTel component nối pipelines, đóng vai trò exporter ở pipeline này và receiver ở pipeline khác | Không đồng nhất với Protocol Adapter |
| Extension | OTel component cung cấp chức năng hỗ trợ runtime, không nhất thiết nằm trong telemetry pipeline | Khác Fleet developer extension point |
| Component Catalog | Tập hợp Component Definitions, scoped theo runtime/compatibility | Catalog definition không chứng minh component binary availability, configured state hoặc health |
| Guided Editing | Chỉnh sửa native config qua dynamic form/runtime-specific editor | Capability 04; preserve unknown fields hoặc fallback Native Mode |
| Protected Configuration | Những trường/component/scope được giới hạn bởi security/ownership contract | Merge order không phải security boundary |
| Configuration Ownership | Quyền quyết định desired config theo scope | Một scope có một authoritative writer; local bootstrap và remote intent khác nhau |
| Monitoring Profile (AR-IMMS) | Local discovery/matching intent để xác định workload cần monitoring | Không phải native Collector YAML, không bắt buộc với standalone Agent |
| Fleet Label | Metadata phục vụ inventory/targeting | Khác telemetry resource attribute |
| Telemetry Attribute | Metadata trên telemetry resource/signal theo runtime/conventions | Không tự trở thành trusted Agent identity |

Runtime Handler hiểu semantics native config, Protocol Adapter vận chuyển intent/report, UI Renderer hiển thị/cho chỉnh sửa. Ba responsibility độc lập; không cần tạo universal configuration schema, dynamic plugin system hoặc vendor-specific engine trước khi có use case và kiểm thử.

### 7.2. Ví dụ: Operator deploy config Redis

```mermaid
flowchart LR
    I[Redis integration definition] --> C[Native configuration]
    C --> R[Configuration revision 3]
    R --> P[Deployment plan]
    S[Target selector] --> P
    P --> D[Confirmed deployment]
    D --> T[Target execution per Agent]
    T --> A[Desired assignment]
    A --> F[Reconciliation and protocol delivery]
    F --> O[Agent observation]
    O --> T
```

Ví dụ: revision 3 của `host-monitoring` được gán với generation 12. Agent báo hash tương ứng đã applied. Nếu rollback về revision 2, assignment generation tăng lên 13; deployment mới có execution history riêng. Các số chỉ minh họa. OpAMP không mặc định report generation của Fleet; correlation contract cần tránh kết luận sai khi lặp hash hoặc report đến trễ.

### 7.3. Live Configuration Preview and snapshot vocabulary

| Term | Meaning | Boundary / distinction |
|---|---|---|
| Live Configuration Preview | Đánh giá tác động của draft config trên sample data trước deployment | Capability 04; không phải deploy hoặc production health proof |
| Sample Telemetry | Một tập records dùng để inspect hoặc preview, có thể là fixture/manual input hoặc live snapshot | Không đại diện toàn bộ traffic |
| Telemetry Snapshot | Mẫu telemetry tại capture point và thời điểm nhất định | Khác Configuration Revision hoặc Target Snapshot |
| Capture Point | Vị trí cụ thể trong pipeline nơi lấy sample | Không tự động có ở mọi runtime |
| Snapshot Provider | Responsibility lấy mẫu khi supported và authorized | Reuse giữa 04/07; chưa freeze transport |
| Snapshot Processor | Runtime-specific component có thể tạo/copy sample | Không phải core OpAMP feature; implementation/license cần xác minh |
| Bounded Buffer | Buffer giới hạn kích thước/số records/tài nguyên | Không mặc định retention vô hạn |
| On-demand Retrieval | Trả snapshot theo yêu cầu được phép | Không stream telemetry liên tục qua control channel |
| Adaptive Snapshot Collection | Điều chỉnh capture behavior theo workload | Future; chưa quyết định thuật toán/threshold |
| Preview Executor | Isolated execution của draft trên sample data | Không có quyền sửa production config hoặc chạy arbitrary side effects |
| Before/After Visualization | Hiển thị input/output và diagnostic results của preview | Không phải configuration diff |
| Deployment Preview | Xem trước revision, targets, diff, eligibility và rollout plan | Capability 05; không phải Live Configuration Preview |

**Naming rule:** luôn qualify `snapshot` theo loại: Telemetry Snapshot, Target Snapshot hoặc configuration snapshot (nếu nói đến vendor terminology). Native revision là immutable configuration content. Preview result không chứng minh toàn bộ pipeline hợp lệ, Agent healthy hay dữ liệu đã export thành công.

### 7.4. Configuration Policy vocabulary

| Term | Meaning | Boundary / distinction |
|---|---|---|
| Target Selector | Điều kiện xác định phạm vi Agent được xét | Deployment freeze target list khi confirm; Policy có scope động |
| Policy Applicability | Việc policy có áp dụng cho Agent trong scope hay không | Không đồng nghĩa compliant hoặc authorized |
| Desired Configuration | Configuration intent policy yêu cầu duy trì | Không phải reported/effective config |
| Configuration Compliance | Mức đáp ứng policy dựa vào evidence trong scope | Không phải full host/security compliance |
| Drift Detection | Phát hiện sai khác có evidence giữa desired và observed state | Stale/missing evidence có thể là Unknown |
| Enforcement Mode | Hành vi policy khi đánh giá sai lệch | Detect only / Enforce, minh họa |
| Detect-only Mode | Đánh giá và report drift, không tự thay đổi config | Không tạo corrective deployment |
| Enforcement | Cho phép khắc phục theo policy còn hiệu lực, authority và eligibility | Không bypass deployment controls |
| Remediation | Hoạt động khắc phục drift | Khác một lần evaluation |
| Corrective Deployment | Deployment được yêu cầu để khắc phục drift | Sử dụng chung Capability 05 |
| Policy Conflict | Các policy intent không tương thích trong cùng scope | Không tự chọn winner nếu chưa có conflict rule |
| Policy Exception | Ngoại lệ được phép cho Agent/scope/period | Khác permission grant |
| Full Configuration Policy | Policy duy trì toàn bộ configuration revision trong scope | Đề xuất để xem xét V1; chưa freeze |
| Partial Configuration Policy | Policy quản lý subset settings/components | Future, cần ownership/composition semantics |
| Remediation Loop | Vòng lặp khắc phục không hội tụ, gây thay đổi lặp lại | Cần guardrails; cách triển khai deferred |

Policy là continuous intent. Assignment là desired relation. Deployment là một lần thực hiện thay đổi. Compliance evaluation không tự tạo quyền và không đồng nghĩa remediation thành công. Disable, override, rollback, selector exit và conflict resolution chưa chốt.

### 7.5. Troubleshooting and diagnostics vocabulary

| Term | Meaning | Boundary / distinction |
|---|---|---|
| Agent Health | Sức khỏe của Agent/runtime theo evidence phù hợp | Khác connectivity và config sync |
| Component Health | Sức khỏe component theo report/evidence được hỗ trợ | Không suy ra từ sự tồn tại trong YAML |
| Pipeline Diagnostics | Điều tra trạng thái và lỗi trong active telemetry pipeline | Capability 07; khác draft preview |
| Agent Self-Monitoring | Theo dõi Agent/runtime qua metrics, logs và status thích hợp | Time series thuộc Observability Platform |
| Internal Telemetry | Telemetry do runtime/Agent tạo về hoạt động của chính nó | Khác telemetry workload thu thập |
| Diagnostic Request | Yêu cầu thu thập evidence có scope, capability và authorization | Không phải arbitrary remote shell |
| Diagnostic Result | Kết quả/evidence của request, có source và freshness | Không phải root-cause conclusion |
| Support Bundle | Gói diagnostic artifacts được thu thập và bảo vệ theo scope | Không mặc định chứa mọi files/secrets |
| Recovery Action | Thao tác khôi phục như retry/rollback/recover/restart khi hỗ trợ | Dùng owning capability; permission riêng |
| Recovery Verification | Xác nhận phục hồi bằng evidence mới và phù hợp với vấn đề | Restart/applied không đủ để khẳng định telemetry recovered |
| Telemetry Delivery Evidence | Evidence về xuất/nhận telemetry tại destination theo scope và thời gian | Khác control channel delivery |
| AI RCA (AR-IMMS) | Điều tra nguyên nhân sự cố Data Center/workload | Không đồng nhất với Fleet troubleshooting |

## 8. Management API, integration and governance

| Term | Meaning |
|---|---|
| Consumer Platform | Hệ thống sử dụng Fleet Management API, ví dụ Core, CLI hoặc platform khác |
| Management Client | Caller kỹ thuật sử dụng Management API với credential và permission tương ứng |
| Management API | Northbound API quản lý tài nguyên Fleet, không bắt buộc public Internet |
| Control Plane | Phần quản lý identity, intent, status, operation và orchestration |
| Data Plane | Phần vận chuyển, xử lý và lưu trữ telemetry; không phụ thuộc Fleet cho mọi lần export |
| API Gateway / Fleet Facade | Core kiểm tra quyền người dùng, chuyển tiếp có chọn lọc technical requests tới Fleet |
| BFF (Backend for Frontend) | Core tổng hợp Fleet technical data với asset/business context cho UI |
| Business Orchestrator | Core thực hiện business workflow riêng như Node eligibility, enrollment, unlink |
| Authentication | Xác minh danh tính caller |
| Authorization | Quyết định caller được thực hiện action trên resource/scope nào |
| Permission | Quyền cụ thể, ví dụ agents:read |
| Scope | Phạm vi cho phép của credential/principal/action; không dùng mơ hồ thay cho label/tenant |
| RBAC | Role-based access control; Core quản lý quyền người dùng AR-IMMS, Fleet kiểm tra quyền management caller |
| Delegated Actor | Danh tính người dùng thay mặt bởi trusted caller theo contract; không tin header tùy ý |
| Governance | Kiểm soát authority, change risk, accountability và dữ liệu nhạy cảm xuyên suốt Fleet |
| Operation Permission | Quyền thực hiện loại action cụ thể; không đồng nghĩa resource scope |
| Agent Management Scope | Phạm vi Agent/resource mà principal được phép quản lý; labels không tự cấp quyền |
| Automation Principal | Principal thực hiện automated operation như policy remediation; authority và provenance phải truy vết được |
| Change Governance | Điều kiện kiểm soát thay đổi theo scope/risk; không thay thế authorization |
| Change Approval | Phê duyệt nội dung/phạm vi thay đổi cụ thể khi tổ chức yêu cầu; không đồng nghĩa execution success |
| Audit Trail | Lịch sử hoạt động có thể truy vết; khác debug logs, config history và deployment execution |
| Audit Event | Record truy vết action, actor, target, thời điểm và kết quả; phân biệt request accepted với final outcome |
| Business Audit | Evidence của thao tác nghiệp vụ tại consumer/Core boundary |
| Technical Audit | Evidence của management operations tại Fleet boundary |
| Secret Reference | Tham chiếu đến secret được resolve qua cơ chế phù hợp; không phải secret value |
| Sensitive Data Protection | Giới hạn truy cập, xử lý và retention của dữ liệu nhạy cảm xuyên suốt UI/API/runtime/artifacts |
| Redaction | Che hoặc loại bỏ nội dung nhạy cảm trước khi lưu/chuyển/hiển thị theo policy |
| Retention | Khoảng thời gian/điều kiện giữ dữ liệu; chưa chốt cụ thể cho audit/snapshot/support bundle |
| Audit Evidence | Records/references đủ để truy vết thao tác; không đồng nghĩa tamper-proof guarantee |
| Domain Event | Sự kiện domain đã xảy ra, ví dụ enrollment hoàn thành |
| Integration Event | Contract sự kiện được publish cho consumer ngoài domain boundary |
| Transactional Outbox | Persist event cùng business mutation để delivery có thể retry; không bảo đảm consumer đã xử lý xong chỉ vì delivery accepted |
| Idempotency | Retry cùng logical request không tạo side effect trùng theo contract |
| Fencing | Loại bỏ thao tác/report thuộc generation hoặc session cũ bằng kiểm tra quyền và version thích hợp |

## 9. OpAMP and OpenTelemetry exact terminology

Đây là protocol mapping tham khảo, không phải cam kết tất cả field đã được client hiện tại gửi. Giữ tên message/field nguyên gốc trong adapters, wire contracts và tests. Không tạo alias dễ nhầm trong domain nếu semantics khác.

| Fleet concept | OpAMP name [1] | Note |
|---|---|---|
| Protocol identity | `AgentToServer.instance_uid`, `ServerToAgent.instance_uid` | 16-byte instance identity; không thay Agent ID |
| Runtime description | `AgentDescription` | Identifying/non-identifying attributes; không mặc định tất cả attribute đáng tin cho authorization |
| Capabilities | `AgentToServer.capabilities`, `CustomCapabilities` | Kiểm tra client support, server adapter support và policy |
| Runtime health | `ComponentHealth` | Vendor-specific status semantics; normalize có evidence |
| Effective config | `EffectiveConfig` | Reported configuration, không phải independent health verification |
| Remote config | `AgentRemoteConfig`, `AgentConfigMap`, `AgentConfigFile` | Named raw files và content type; file merge do runtime quyết định |
| Apply status | `RemoteConfigStatus`, `last_remote_config_hash` | Correlate với offered config, không phải execution ID |
| Available components | `AvailableComponents` | Khả năng component; không chứng minh configured/running |
| Package reporting | `PackageStatuses`, `PackagesAvailable` | Tùy client/version/capability; feature không tự có vì protocol định nghĩa |

OpenTelemetry telemetry attributes (`host.id`, `host.name`, `service.instance.id`, `process.pid`, v.v.) mô tả resource phát telemetry theo semantic conventions [2–4]. Không mặc định các ID này là stable Agent ID hoặc bằng chứng ownership. Không tự tạo chuẩn mới cho những attribute đã có convention phù hợp.

## 10. Naming policy and legacy mapping

### 10.1. Canonical terms across UI, API and domain

| User-facing | Proposed resource/API vocabulary | Developer term |
|---|---|---|
| Agents | `/agents`, `agent_id` | Agent, Agent Registry |
| Enrollment / Add Agent | `/enrollment-invitations`, `/enrollments` | Invitation, Enrollment |
| Agent type | `/runtime-profiles` (nếu cần API) | Runtime Profile |
| Linked Asset / Link to Asset | Core asset association contract | Asset Association |
| Configuration / Revision | `/configurations`, `/configurations/{id}/revisions` | Configuration, ConfigurationRevision |
| Assigned configuration | Agent configuration view / assignment contract | ConfigurationAssignment |
| Deployments | `/deployments` | Deployment, TargetExecution |
| Policies | `/policies` | ConfigurationPolicy |
| Audit history | `/audit-events` | AuditEvent |

Các path chỉ là resource vocabulary đề xuất, không phải approved OpenAPI hay yêu cầu đổi route ngay. API wire style tiếp tục theo coding conventions của từng repo.

### 10.2. Legacy mapping — evidence từ source ZIP

Kiểm tra các ZIP `fleet-manager(1).zip` và `core-backend(2).zip` người dùng cung cấp, cùng ba working baseline documents. Không chạy code/test hoặc xác minh deployment.

| Current identifier | Current meaning / evidence | Target language / rule |
|---|---|---|
| `identity_installations` | Fleet `credential_store.go`: collection chứa agent, node, credential, enrollment, scope, status, instance UID | Credential-centric legacy persistence; không gọi nó là authoritative Agent aggregate mới |
| `installation_id` | Fleet `mongodb/installation_list.go`: aggregation group by `agent_id`, projection `installation_id` lấy từ `agent_id` | `agent_id` ở target Agent API; giữ alias/mapping nếu migration yêu cầu |
| `FleetInstallationPort` / `FleetInstallationQueries` | Core queries technical installation view từ Fleet, compose binding & asset metadata | Agent query/registry vocabulary, Core BFF |
| Core `binding_id` | Core `fleet-queries.ts` dùng `binding.bindingId` để định danh business relation | Asset Association ID / `asset_association_id` là target candidate; không đổi ID value tùy tiện |
| `fleet_binding_id` / `fleetBindingId` | Fleet enrollment outbox tạo lifecycle linkage; Core BFF lookup theo exact generation. Hiện liên quan OpAMP credential ID, không phải Core binding ID | Enrollment reference độc lập với credential là target; cần compatibility mapping, không blind rename thành `enrollment_id` |
| `enrollment_id` | Đã có trong Fleet credential record để nối credential với immutable enrollment generation | Tận dụng semantics này nếu phù hợp; kiểm tra coverage và uniqueness trước migration |
| `node_id` | AR-IMMS asset reference trong enrollment/gate | Giữ ở Core; Fleet target nhận optional External Reference/Association Slot theo contract |
| `UnlinkInstallation` | Fleet lifecycle handler được Core gọi qua Restate, mang expected binding ID và gate version | Giữ behavior hiện có; target contract phải mô tả riêng technical revoke và business unlink |

Source paths (relative to repo):

- Fleet: `internal/contexts/identity/infrastructure/mongodb/credential_store.go`
- Fleet: `internal/contexts/identity/infrastructure/mongodb/installation_list.go`
- Fleet: `internal/contexts/identity/infrastructure/mongodb/enrollment_outbox.go`
- Core: `src/modules/agent-management/application/ports/fleet/fleet-installation.port.ts`
- Core: `src/modules/agent-management/application/queries/fleet-queries.ts`
- Core: `src/modules/agent-management/presentation/restate/fleet-lifecycle.contract.ts`

**Rule:** không dùng `binding` không có qualifier trong new design. `Asset Association` là business relation; `Protocol Identity Binding` nếu cần nói đến mapping giữa credential/principal và protocol UID; `Configuration Assignment` là desired config relation. `Binding` vẫn hợp lệ trong code legacy hoặc trong tên chính thức của chuẩn khác, nhưng luôn giải thích scope.

### 10.3. Rules for documentation and coding agents

1. Dùng canonical product terms trong user stories, UI, requirements và diagrams.
2. Chỉ dùng technical vocabulary khi có nhu cầu thực sự; giải thích lần đầu xuất hiện.
3. Không tạo entity, service hay database collection chỉ vì glossary có một term.
4. Không dùng synonym cho các ID có lifecycle khác nhau. `agent_id`, `enrollment_id`, `credential_id`, `instance_uid`, `asset_association_id` không interchangeable.
5. Không dùng bare `status`, `version`, `binding`, `installation`, `id` ngoài context rõ ràng. Ví dụ `runtime_version`, `config_revision`, `connection_status`.
6. Giữ exact protocol names tại protocol boundary. Native runtime config không bị rewrite sang Fleet DSL.
7. UI phải phân biệt action semantics: disconnect, revoke, unlink, retire, uninstall; báo clearly tác động và giới hạn.
8. Không coi runtime profile, advertised capability hoặc một report là bằng chứng interoperability hoàn chỉnh.
9. Mọi term mới cần mô tả: problem, definition, scope/owner, ví dụ và điều không được đồng nhất. Nếu đã có term đúng nghĩa, tái sử dụng.
10. Khi glossary xung đột tài liệu cũ, review và ghi ADR/contract change có compatibility plan; không silent rename production contracts.

## 11. Context handoff — after Capability 08

| Capability | Core vocabulary | Business responsibility |
|---|---|---|
| 01 Fleet Inventory | Agent, Observation, Capability, Label, Group | Identify and inspect managed Agents |
| 02 Agent Lifecycle | Enrollment, Credential, Session, Protocol Identity | Establish and manage trust/lifecycle |
| 03 Configuration | Native Bundle, Revision, Assignment, Effective Configuration | Manage configuration content and desired intent |
| 04 Component & Integration | Definition, Instance, Catalog, Composer, Live Preview | Build and test configuration content |
| 05 Deployment | Plan, Target Snapshot, Target Execution, Rollout, Rollback | Deliver changes with per-target tracking |
| 06 Configuration Policies | Selector, Compliance, Drift, Remediation, Conflict | Maintain configuration standards continuously |
| 07 Troubleshooting & Diagnostics | Health, Internal Telemetry, Diagnostic Request, Support Bundle | Inspect evidence and recover monitoring |
| 08 Governance & Audit | Principal, Permission, Scope, Approval, Audit Trail, Secret Reference | Control access, changes and accountability |

- Agent là resource chính; Installation là hoạt động/kết quả cài đặt. Enrollment, Credential, Session và OpAMP Instance UID có lifecycle khác nhau.
- Asset Association là business relation thuộc consumer; Fleet không yêu cầu Node mandatory. Giữ legacy mapping và migration questions từ v0.2.
- Revision là immutable content; Assignment là desired intent; Deployment là execution; Policy là continuous intent. Rollback là thay đổi mới, không xóa history.
- Observation, runtime health, telemetry delivery, config compliance và execution result không được gộp thành một status.
- Native config là source of truth; graph/form/catalog là tools/projection. Runtime Handler, Protocol Adapter và UI Renderer độc lập. Shared contracts/toolkit được phát triển theo nhu cầu OTel, không claim multi-vendor compatibility.
- Live Preview thực thi draft trên sample cô lập; production diagnostics kiểm tra evidence hiện tại; deployment mới thay đổi desired intent. Snapshot capability không mặc định có qua OpAMP.
- Governance xuyên suốt capabilities; Core human/business authorization và Fleet technical authorization phải phối hợp, không duplicate IAM.
- Giữ native Supervisor, review configuration ownership và legacy dependencies; không redesign Agent chỉ vì glossary thay đổi.
- Product analysis/documentation 8/8 sau lần cập nhật này. Overview chưa consolidated; system design, state machines, migration, contracts, technology decisions, release scope, implementation và interoperability vẫn cần thực hiện/đánh giá. Không biến glossary thành coding contract.

## 12. References

Official references retained from the terminology review on 2026-12-06; not independently rechecked for this document revision. References provide terminology and patterns, not evidence that Fleet has implemented the described features.

1. [OpenTelemetry — Open Agent Management Protocol Specification](https://opentelemetry.io/docs/specs/opamp/)
2. [OpenTelemetry — Resource semantic conventions](https://opentelemetry.io/docs/specs/semconv/resource/)
3. [OpenTelemetry — Host semantic conventions](https://opentelemetry.io/docs/specs/semconv/resource/host/)
4. [OpenTelemetry — Service semantic conventions](https://opentelemetry.io/docs/specs/semconv/resource/service/)
5. [OpenTelemetry — Collector management](https://opentelemetry.io/docs/collector/management/)
6. [Datadog — Fleet Automation](https://docs.datadoghq.com/agent/fleet_automation/)
7. [Datadog — Fleet Automation API](https://docs.datadoghq.com/api/latest/fleet-automation/)
8. [Datadog — Configure Agents](https://docs.datadoghq.com/agent/fleet_automation/configure_agents/)
9. [Datadog — Configuration Policies](https://docs.datadoghq.com/agent/fleet_automation/configuration_policies/)
10. [Bindplane — Management API](https://docs.bindplane.com/cli-and-api/api)
11. [Bindplane — Rollouts](https://docs.bindplane.com/cli-and-api/api/rollouts)
12. [Bindplane — Feature Guides](https://docs.bindplane.com/feature-guides)
13. [Kubernetes — Objects and desired state](https://kubernetes.io/docs/concepts/overview/working-with-objects/)
14. [Kubernetes — Labels and selectors](https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/)
15. [IETF — RFC 5280: X.509 PKI certificate and CRL profile](https://www.rfc-editor.org/info/rfc5280/)

16. [OpenTelemetry — Collector configuration](https://opentelemetry.io/docs/collector/configuration/) (reference for native YAML and pipeline vocabulary).

17. Fleet Capability 03–08 working documents and user discussions, 2026-12-06; Capability 04 updated Live Preview and user-provided `Pasted text(20261206-125005).txt`. Internal design provenance, not verified runtime support.

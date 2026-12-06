# Capability 08 — Governance & Audit

> **Status:** Product capability analysis — discussed, working baseline, 2026-12-06.
> **Primary actor:** Fleet Administrator; Operator; authorized auditor and integration consumer.
> **Related:** [Overview](00-fleet-manager-overview.md) · [Glossary](00-fleet-glossary.md) · Capability 01–07.

Governance & Audit giúp tổ chức kiểm soát ai được phép thực hiện thay đổi, trên phạm vi Agent nào, với điều kiện gì và chịu trách nhiệm ra sao. Đây là cross-cutting capability, không phải một workflow độc lập đứng sau các capability khác.

**Scope:** API-first, OpenTelemetry-first, extensible by design. Core giữ human IAM và business authorization; Fleet bảo vệ technical management boundary. Tài liệu chỉ mô tả nhu cầu, quyền hạn và business behavior; chưa freeze permission identifiers, role matrix, delegated actor mechanism, approval engine, audit storage hay secret management implementation.

## 1. User Problem

| ID | Problem | Impact |
|---|---|---|
| GA-P01 | Không phải Operator nào cũng được quản lý Production | Unauthorized access hoặc thay đổi nhầm phạm vi |
| GA-P02 | Thay đổi rủi ro cao có thể ảnh hưởng hàng loạt Agent | Mất monitoring coverage, tăng blast radius |
| GA-P03 | Không biết ai thay đổi config, khi nào và vì sao | Thiếu accountability |
| GA-P04 | Không truy được revision/target/result sau sự cố | Khó điều tra và recovery |
| GA-P05 | Config, telemetry sample và diagnostics có secret | Rò rỉ dữ liệu nhạy cảm |
| GA-P06 | External automation cần dùng Management API | Quyền tích hợp quá rộng hoặc không truy vết được |
| GA-P07 | Không thấy thao tác bị từ chối hoặc automation failures | Khó nhận diện misuse và điều tra |
| GA-P08 | Cần xuất evidence phục vụ kiểm tra | Thiếu lịch sử có thể đối chiếu |

**Product outcome:** Mỗi management operation quan trọng có authority, scope, intent và kết quả có thể truy vết. Người dùng được phép vận hành Fleet mà không phải nhận toàn quyền hoặc tiếp cận secret không cần thiết.

## 2. User Stories

| ID | As a Fleet Administrator, I want to... | Value | Problem |
|---|---|---|---|
| GA-US01 | Phân quyền người dùng và hệ thống tích hợp | Least privilege | P01, P06 |
| GA-US02 | Giới hạn phạm vi Agent được quản lý | Scope control | P01 |
| GA-US03 | Kiểm soát những thay đổi có rủi ro cao | Change safety | P02 |
| GA-US04 | Xem lịch sử hoạt động của Fleet | Accountability | P03 |
| GA-US05 | Truy vết configuration changes | Traceability | P03, P04 |
| GA-US06 | Bảo vệ thông tin nhạy cảm | Confidentiality | P05 |
| GA-US07 | Điều tra các thao tác không được phép | Security investigation | P07 |
| GA-US08 | Xuất audit evidence phục vụ kiểm tra | Accountability | P08 |

GA-US01–08 giữ nguyên nội dung đã thảo luận. Problem IDs được chuẩn hóa khi lưu tài liệu.

## 3. User Workflow

### 3.1. Access Control

Quyền được đánh giá theo action, resource và phạm vi được cấp, không chỉ dựa vào việc người dùng đã login. Role names sau là ví dụ UI/business discussion, chưa phải RBAC matrix chính thức.

| Permission example | Viewer | Operator | Administrator |
|---|:---:|:---:|:---:|
| View Agent Inventory | Yes | Yes | Yes |
| View Configuration (redacted as needed) | Yes | Yes | Yes |
| Edit Configuration | — | Yes | Yes |
| Deploy Configuration | — | Yes | Yes |
| Manage Policies | — | — | Yes |
| Revoke Agent | — | — | Yes |
| Manage Access | — | — | Yes |
| View Audit Logs | — | — | Yes |

Mọi quyền trong bảng đều subject to scope và điều kiện áp dụng. Operator Development không mặc định được deploy Production. Quyền xem inventory không tự cấp quyền xem secret hoặc raw diagnostics. Không suy ra authority từ untrusted Agent-reported labels.

```mermaid
flowchart TD
    A[Caller requests management operation] --> B[Identify authenticated caller and actor]
    B --> C[Check operation permission and resource scope]
    C --> D{Authorized?}
    D -->|No| E[Deny and record relevant audit evidence]
    D -->|Yes| F{Extra change control required?}
    F -->|Yes| G[Request approval if enabled]
    G --> H{Approved and still valid?}
    H -->|No| I[Do not execute]
    H -->|Yes| J[Execute via owning capability]
    F -->|No| J
    J --> K[Record intent and actual result]
```

Flow là business view; không xác định middleware, service topology hay storage transaction protocol.

### 3.2. Change Governance

Một tổ chức có thể yêu cầu additional approval cho thay đổi có rủi ro cao: Production configuration, thay đổi telemetry destination, nhiều targets hoặc operation destructive như revoke. Không mặc định mọi deployment đều cần approval.

| Approval review item | Example |
|---|---|
| Requested by | Operator A |
| Target environment | Production |
| Affected agents | 24 |
| Change | Host Monitoring — Revision 3 → 4 |
| Reason | Enable Redis monitoring |
| Change evidence | Native diff, target preview, compatibility results |
| Status | Awaiting approval |

Nếu tổ chức bật approval, người phê duyệt cần xem đúng nội dung và phạm vi được yêu cầu; thay đổi đáng kể về revision/target/authority không được âm thầm sử dụng phê duyệt cũ. Cách invalidation, re-approval, separation of duties và expiry được để mở.

### 3.3. Audit Trail

Operator hoặc auditor được cấp quyền có thể lọc theo actor, action, resource, thời gian và outcome; mở chi tiết để xem liên kết tới revision, deployment, Agent hoặc policy tương ứng.

| Question | Example |
|---|---|
| Who? | Operator A / Core caller / Fleet Policy |
| What? | Deploy configuration |
| When? | 2026-12-06 19:45:12 +07:00 |
| Where? | Authorized Production targets |
| Why? | Enable Redis monitoring (reason nếu có/yêu cầu) |
| What changed? | Revision 3 → 4; reference to diff |
| Result? | 11 succeeded, 1 failed (illustrative) |

| Example audit activity | Actor | Outcome |
|---|---|---|
| Configuration revision saved | Operator A | Succeeded |
| Deployment requested | Operator A | Accepted, not yet applied |
| Deployment finished | Fleet automation acting on request | Partial failure |
| Policy remediation requested | Fleet Policy | Accepted |
| Agent revoked | Administrator | Succeeded |
| Production deployment requested without scope | Operator B | Denied |

Audit phải phân biệt request accepted, operation executing và final outcome; không ghi `Succeeded` chỉ vì request đã được nhận. Technical audit không thay thế configuration history hay per-target execution records; có thể tham chiếu các records đó để truy vết đầy đủ.

### 3.4. Sensitive Configuration Management

Operator cần cấu hình integration mà không nhất thiết đọc giá trị secret thực tế. Ví dụ native OTel configuration tham chiếu biến môi trường:

```yaml
receivers:
  redis/cache:
    endpoint: redis.internal:6379
    password: ${env:REDIS_PASSWORD}
```

Ví dụ chỉ minh họa secret reference, không quyết định secret provisioning hay khả năng resolve biến môi trường của distribution cụ thể.

| Surface | Business requirement |
|---|---|
| Configuration editor / effective config | Không lộ secret cho caller thiếu quyền; hiển thị reference/redacted value khi phù hợp |
| Configuration diff / revisions | Không đưa secret plaintext vào diff/audit export mặc định |
| Live Preview / telemetry snapshots | Authorize capture/data access, redaction và giới hạn retention |
| Logs / diagnostic bundles | Không lộ credentials hoặc dữ liệu ngoài scope |
| API responses / errors | Không echo secret hoặc sensitive payload không cần thiết |
| Audit records | Ghi metadata và references, không lưu raw secrets |

Không coi việc UI mask secret là đủ nếu API vẫn trả plaintext. Secret handling phải nhất quán từ request, persistence, runtime delivery đến output; implementation cụ thể chốt ở detailed design.

### 3.5. External Platform Access

| Consumer | Example permitted purpose |
|---|---|
| AR-IMMS Core | Authorized business workflows và Fleet management requests |
| CI/CD Pipeline | Deploy configuration đã được cho phép |
| External Dashboard | Read inventory trong scope |
| Automation System | Thực hiện operation được cấp quyền |
| AI Investigation Agent | Read authorized diagnostics, đề xuất thay đổi |

AI và automation không mặc định có quyền sửa Production configuration. Khi Policy tự tạo corrective deployment, quyền của automation và policy phải còn hiệu lực; phải truy vết được nguồn intent. Consumer credential không thay thế business authorization của người dùng cuối.

## 4. Functional Requirements

| ID | Requirement | Product priority | Story |
|---|---|---|---|
| GA-FR01 | Authentication & access control | Must have | US01 |
| GA-FR02 | Operation-level permissions | Must have | US01 |
| GA-FR03 | Agent management scope | Must have | US02 |
| GA-FR04 | External consumer access | Must have | US01 |
| GA-FR05 | Audit event recording | Must have | US04 |
| GA-FR06 | Audit search and filtering | Must have | US04, US07 |
| GA-FR07 | Configuration change history | Must have | US05 |
| GA-FR08 | Sensitive data protection | Must have | US06 |
| GA-FR09 | Unauthorized operation tracking | Must have | US07 |
| GA-FR10 | Change approval workflow | Should have | US03 |
| GA-FR11 | Audit export | Should have | US08 |
| GA-FR12 | Advanced compliance reporting | Future | US08 |
| GA-FR13 | Multi-stage approval | Future | US03 |

Requirement IDs và priorities giữ theo discussion. Security baseline và audit cho các operation được cung cấp không được trì hoãn chỉ vì advanced governance chưa vào release.

### 4.1. Business rules

- Access control được thực thi tại trusted server boundary, không chỉ ẩn nút trên frontend.
- Xác thực caller, delegated actor (nếu có), Agent và automation theo đúng trust boundary. Không tin actor header tùy ý.
- Scope được kiểm tra cho read và write; bulk operation không được tác động ngoài phạm vi được cấp.
- Authorization không đồng nghĩa runtime support hoặc availability; phải kiểm tra cả ba khi cần.
- Các thay đổi dài hạn, approval và policy enforcement cần authority còn hiệu lực khi thực thi; exact recheck/fencing semantics để detailed design quyết định.
- Audit bao gồm human actions, technical consumers, automation và relevant denied operations. Ghi kết quả chính xác và liên kết với operation gốc khi có.
- Bảo vệ audit evidence khỏi sửa/xóa trái phép, kiểm soát quyền xem/export và retention. Không tuyên bố tamper-proof nếu chưa có thiết kế/evidence tương ứng.
- Không lưu raw secret, snapshot payload hoặc support bundle trong audit mặc định.
- Approval, nếu bật, không thay thế validation, compatibility hay authorization. Cancellation, retry và rollback cũng là các operation cần audit/authority.

## 5. System boundaries — business responsibility only

### 5.1. Core and Fleet

| AR-IMMS Core | Fleet Manager |
|---|---|
| Quản lý tài khoản người dùng | Xác thực management caller và Agent theo boundary |
| Human authentication | Technical management access control |
| Business roles và Asset permissions | Operation permissions và Agent management scope |
| Asset Association, maintenance workflows | Enrollment, configuration, deployment, diagnostics authorization |
| Business audit | Technical audit |

Core biết user được làm gì với Data Center assets. Fleet biết caller được thực hiện technical operation nào trên Agent. Cần phối hợp hai boundary nhưng không tạo hai hệ thống human IAM trùng lặp; Fleet standalone không phụ thuộc Core để hiểu business assets. Delegation, scope mapping và policy authority chưa freeze.

### 5.2. Cross-cutting responsibility map

```mermaid
flowchart TD
    G[Governance and Audit]
    G --> I[Fleet Inventory: visibility]
    G --> L[Agent Lifecycle: trust and revoke]
    G --> C[Configuration: edit and sensitive data]
    G --> K[Component and Integration: protected changes and preview]
    G --> D[Deployment: authorization and change control]
    G --> P[Configuration Policies: automation authority]
    G --> T[Diagnostics: evidence access and retention]
```

Đây là business responsibility map, không phải package dependency graph. Governance là yêu cầu xuyên suốt; không bắt buộc tất cả logic đi qua một module hoặc microservice duy nhất.

## 6. Acceptance scenarios (proposed)

| ID | Given / When | Expected business outcome |
|---|---|---|
| GA-AC01 | Viewer yêu cầu edit/deploy | Deny; không mutate config |
| GA-AC02 | Operator Development chọn cả Production targets | Không thực hiện ngoài scope; UI/API giải thích rejection phù hợp |
| GA-AC03 | External consumer chỉ có inventory read | Không thực hiện deploy/revoke |
| GA-AC04 | Policy tự khắc phục drift | Audit liên kết automation principal, policy, targets và deployment result |
| GA-AC05 | Deployment accepted nhưng target failed | Audit/history phân biệt accepted và final result |
| GA-AC06 | Configuration/diagnostic chứa secret | Không lộ plaintext qua surface không được authorize |
| GA-AC07 | Production approval được yêu cầu nhưng chưa hợp lệ | Không thực thi operation cần approval |
| GA-AC08 | Nội dung đã được approve thay đổi | Không áp dụng approval cũ trái với approved scope; cần rule re-review |
| GA-AC09 | Auditor lọc lịch sử theo Agent/actor/time | Xem events trong phạm vi quyền, có references tới related resources |
| GA-AC10 | Caller không được phép lấy snapshot/support bundle | Không thực thi hoặc trả sensitive artifact |

## 7. Scope and open questions

| Scope grouping | Proposed features |
|---|---|
| Essential baseline | Authentication, scoped authorization, technical audit, configuration history, secret protection |
| Controlled changes | Approval, audit search/export mở rộng, automation authority management |
| Advanced | Multi-stage approval, advanced compliance reporting |

Chưa chốt role/permission model; Core-Fleet trust and actor delegation; scope source; revocation/recheck semantics; approval triggers; audit durability/retention/integrity; secret reference lifecycle; support bundle/snapshot data retention; export format. Đây là đầu vào cho detailed system design, không phải quyết định triển khai.

## 8. Conclusion and product-analysis handoff

Governance & Audit giúp Fleet có thể vận hành an toàn và có accountability, đồng thời bảo vệ các control-plane operations và telemetry evidence. Sau khi lưu Capability 06–08 và Glossary, toàn bộ 8/8 capability đã có tài liệu business analysis; không đồng nghĩa architecture, implementation hoặc interoperability đã hoàn thành. Overview và các tài liệu trước vẫn cần đồng bộ ở lần baseline consolidation tiếp theo.

## References (inherited)

- Baseline v0.2, Capability 01–07 và discussion Capability 08, 2026-12-06.
- [OpenTelemetry — Collector configuration](https://opentelemetry.io/docs/collector/configuration/) (native configuration vocabulary; chưa kiểm chứng lại trong lượt này).

# Capability 06 — Configuration Policies

> **Status:** Product capability analysis — agreed business direction, 2026-12-06.
> **Primary actor:** DevOps Engineer (Operator); Fleet Administrator.
> **Related:** [Overview](00-fleet-manager-overview.md) · [Glossary](00-fleet-glossary.md) · [Fleet Inventory](01-fleet-inventory.md) · [Configuration Management](03-configuration-management.md) · [Deployment Management](05-deployment-management.md) · [Governance & Audit](08-governance-and-audit.md).

Configuration Policies giúp Operator duy trì tiêu chuẩn cấu hình liên tục trên một phạm vi Agent. Deployment Management thực hiện một thay đổi tại một thời điểm; Policy mô tả trạng thái cần duy trì, kể cả khi có Agent mới hoặc trạng thái thay đổi.

**Scope:** OpenTelemetry-first, extensible by design. Người dùng đã đồng ý với ý tưởng nghiệp vụ; chưa quyết định cách thực hiện enforcement, scheduling, persistence, conflict resolution hay logical component decomposition. Các phương án V1 bên dưới là đề xuất, không phải implementation contract.

## 1. User Problem

| ID | Problem | Impact |
|---|---|---|
| CP-P01 | Agent cùng môi trường nhưng có cấu hình không nhất quán | Monitoring coverage và chất lượng dữ liệu không đồng đều |
| CP-P02 | Agent mới chưa nhận được baseline | Operator phải cấu hình thủ công, dễ bỏ sót |
| CP-P03 | Effective configuration thay đổi ngoài mong đợi | Configuration drift khó phát hiện |
| CP-P04 | Phải kiểm tra compliance từng Agent | Tốn thời gian, khó quản lý Fleet lớn |
| CP-P05 | Production và Development cần tiêu chuẩn khác nhau | Một cấu hình chung không phù hợp mọi Agent |
| CP-P06 | Operator quên khắc phục drift đã biết | Sai lệch kéo dài |
| CP-P07 | Nhiều Policy có thể yêu cầu cấu hình khác nhau | Nguy cơ ghi đè lẫn nhau hoặc gián đoạn giám sát |
| CP-P08 | Cần tạm miễn áp dụng hoặc rollback khi xử lý sự cố | Continuous enforcement có thể cản trở recovery |

**Product outcome:** Operator định nghĩa baseline một lần, xem Agent nào thuộc phạm vi, Agent nào đáp ứng hoặc sai lệch và kiểm soát việc khắc phục theo quyền được cấp.

### 1.1. Reference direction

Datadog Configuration Policies là nguồn tham khảo cho continuous enforcement và targeting; Bindplane là nguồn tham khảo cho configuration assignment và rollout. Fleet giữ mô hình native configuration revision và deployment đã thống nhất, không sao chép nguyên semantics hay chu kỳ thực thi của vendor. Đây là tổng hợp từ discussion trước, không phải kết quả kiểm chứng web mới.

## 2. User Stories

Các ID CP-US01–10 được bổ sung khi tài liệu hóa để liên kết với requirements đã thảo luận.

| ID | As an Operator, I want to... | Value | Problem |
|---|---|---|---|
| CP-US01 | Tạo, cập nhật, enable hoặc disable Policy | Quản lý baseline | P01, P05 |
| CP-US02 | Chọn phạm vi Agent theo labels/groups và xem trước targets | Target control | P02, P05 |
| CP-US03 | Chọn configuration revision cần duy trì | Reproducibility | P01 |
| CP-US04 | Xem compliance và evidence trên từng Agent | Visibility | P03, P04 |
| CP-US05 | Chỉ phát hiện drift mà không tự thay đổi config | Safety | P03 |
| CP-US06 | Cho phép tự khắc phục Agent không compliant khi đủ điều kiện | Automation | P02, P06 |
| CP-US07 | Được cảnh báo khi policies xung đột | Safety | P07 |
| CP-US08 | Xem lịch sử đánh giá và remediation | Accountability | P04, P06 |
| CP-US09 | Tạm miễn áp dụng cho Agent cần maintenance | Operational flexibility | P08 |
| CP-US10 | Kiểm soát tương tác giữa policy, manual deployment và rollback | Recovery | P07, P08 |

## 3. User Workflow

### 3.1. Define → review → activate

| Policy field | Business meaning | Example (illustrative) |
|---|---|---|
| Name | Tên tiêu chuẩn | Production Linux Baseline |
| Target Selector | Điều kiện xác định Agent thuộc phạm vi | `env=production`, `os=linux` |
| Desired Configuration | Nội dung cần duy trì | Host Monitoring — Revision 3 |
| Enforcement Mode | Chỉ phát hiện hoặc cho phép khắc phục | Detect only / Enforce |
| Evaluation Interval | Mong muốn về tần suất đánh giá | 5 phút (ví dụ, chưa chốt) |
| Status | Policy đang được kích hoạt hay không | Enabled / Disabled |
| Exceptions | Agent được miễn theo điều kiện | Agent đang maintenance |

```mermaid
flowchart TD
    A[Define policy and desired revision] --> B[Select target scope]
    B --> C[Preview matched agents and conflicts]
    C --> D[Choose enforcement mode]
    D --> E[Review and activate if authorized]
    E --> F[Observe compliance]
    F --> G[Review drift or remediation results]
    G --> H[Adjust policy or investigate]
```

Target preview chỉ là ảnh chụp tại thời điểm review. Policy đang active có thể đánh giá những Agent mới thuộc selector; từng corrective deployment vẫn có target snapshot riêng theo Capability 05.

### 3.2. Evaluate and remediate

```mermaid
flowchart TD
    A[Evaluate applicable policy] --> B[Resolve matching agents]
    B --> C[Compare desired and fresh reported evidence]
    C --> D{Compliance result}
    D -->|Compliant| E[Record result]
    D -->|Unknown| F[Expose missing or stale evidence]
    D -->|Non-compliant| G{Enforcement mode}
    G -->|Detect only| H[Report drift without changing config]
    G -->|Enforce| I[Check eligibility and conflicts]
    I --> J{Eligible and authorized?}
    J -->|No| K[Report blocked reason]
    J -->|Yes| L[Request corrective deployment]
    L --> M[Track deployment result]
    M --> N[Re-evaluate with fresh evidence]
```

Đây là user workflow, không quy định job scheduler, event transport hay số lần retry. Policy sử dụng chung khả năng triển khai thay đổi; không tạo một con đường bỏ qua deployment controls.

### 3.3. Compliance overview

| Status / display concept | Meaning |
|---|---|
| Compliant | Có evidence phù hợp với yêu cầu Policy trong scope |
| Non-compliant | Có evidence đủ để kết luận sai lệch |
| Pending | Đang chờ đánh giá hoặc khắc phục; UI cần cho biết loại pending |
| Remediation failed | Lần khắc phục có lỗi; không đồng nghĩa mọi evidence hiện tại đều non-compliant |
| Unknown | Thiếu hoặc stale evidence, chưa đủ để kết luận |
| Excluded | Agent thuộc ngoại lệ được phép |

Các tên trên là vocabulary UI minh họa, không phải enum cuối cùng. Compliance result, applicability, evidence freshness và remediation execution là các dimension khác nhau. Config compliant không bảo đảm runtime healthy hoặc telemetry đã được nhận.

### 3.4. Policy conflict and manual changes

Ví dụ một Agent khớp cả Production Baseline (Revision 3) và Database Monitoring (Revision 5). Hai policy cùng yêu cầu toàn bộ config nhưng khác nội dung có thể ghi đè qua lại.

| Approach | Business behavior | Status |
|---|---|---|
| Full Configuration Policy | Duy trì một native configuration revision đầy đủ | Đề xuất đơn giản để xem xét V1 |
| Partial Configuration Policy | Chỉ duy trì component/settings nhất định | Future, cần ownership và composition semantics |
| Overlap restriction | Tối đa một enforcing policy cho cùng Agent/scope; báo conflict thay vì tự ghi đè | Đề xuất, chưa freeze |
| Composition / priority / inheritance | Kết hợp hoặc phân xử nhiều policy | Future, chưa thiết kế |

Operator cần thấy conflict trước khi enforcement tạo thay đổi. Việc disable Policy, thay đổi selector hoặc manual rollback cần có semantics rõ ràng; không tự động giả định xóa configuration đã áp dụng hoặc lập tức enforce lại cấu hình lỗi.

## 4. Functional Requirements

| ID | Requirement | Product priority | Story |
|---|---|---|---|
| CP-FR01 | Create, edit, enable, disable Policy | Must have | US01 |
| CP-FR02 | Dynamic target selector | Must have | US02 |
| CP-FR03 | Assign desired configuration revision | Must have | US03 |
| CP-FR04 | Preview matching Agents | Must have | US02 |
| CP-FR05 | Configuration compliance evaluation | Must have | US04 |
| CP-FR06 | Detect configuration drift | Must have | US04, US05 |
| CP-FR07 | Detect-only mode | Must have | US05 |
| CP-FR08 | Automatic enforcement | Must have | US06 |
| CP-FR09 | Policy conflict detection | Must have | US07, US10 |
| CP-FR10 | Compliance history | Should have | US08 |
| CP-FR11 | Agent exceptions | Should have | US09 |
| CP-FR12 | Partial configuration policies | Future | US03, US07 |
| CP-FR13 | Policy composition and inheritance | Future | US07 |
| CP-FR14 | Scheduled enforcement windows | Future | US09, US10 |

Requirement IDs và priorities giữ theo discussion. Product Must không đồng nghĩa bắt buộc trong release PoC đầu tiên.

### 4.1. Business rules and guardrails

- Policy targeting dựa trên metadata được phép sử dụng; label không tự cấp quyền quản lý Agent.
- Desired configuration phải tham chiếu nội dung xác định được; ưu tiên pin immutable revision, không âm thầm dùng latest chưa được review.
- Detect-only không tạo corrective deployment hoặc thay đổi desired configuration.
- Enforce chỉ khắc phục khi policy còn hiệu lực, có evidence phù hợp, target đủ điều kiện và operation được authorize.
- Agent offline/unknown không được đánh giá mặc định là compliant hoặc non-compliant chỉ vì mất kết nối.
- Policy và manual deployment không được liên tục ghi đè nhau. Cơ chế ownership, pause/exception và conflict resolution cần chốt trước khi bật automatic enforcement.
- Remediation dùng chung deployment tracking, retry/rollback, audit và safety controls; không che giấu thất bại.
- Cần giới hạn việc khắc phục lặp lại, tránh remediation loop; giới hạn cụ thể để detailed design quyết định.

## 5. System boundaries — business responsibility only

| Related capability | Responsibility reused by Policy |
|---|---|
| 01 — Fleet Inventory | Agent identity, labels/groups, observations và capability evidence |
| 03 — Configuration Management | Configuration revisions và desired assignment semantics |
| 04 — Component & Integration | Chuẩn bị nội dung baseline; không tự động sửa config ngoài policy intent |
| 05 — Deployment Management | Thực hiện corrective change và theo dõi target results |
| 07 — Troubleshooting | Điều tra drift hoặc remediation failure |
| 08 — Governance & Audit | Authority, scope, change control, history |

Không chốt component diagram, data schema, policy DSL, workflow engine, interval hay delivery protocol riêng trong tài liệu này.

## 6. AR-IMMS example

| Policy | Example selector | Baseline intent |
|---|---|---|
| Windows Host Baseline | `os=windows` | Host metrics, hardware/Windows logs nếu runtime hỗ trợ |
| Linux Host Baseline | `os=linux` | Host metrics, system logs, batch, OTLP |
| Database Host Baseline | `role=database` | Host monitoring và Redis/PostgreSQL nếu tương thích |
| Development Baseline | `env=development` | Collection frequency phù hợp môi trường dev |

Các selector trên chỉ minh họa; có thể overlap, không phải bộ policy an toàn để bật đồng thời. Khi enroll Agent mới, Operator gắn labels phù hợp rồi xem policy applicability/compliance trước khi cho phép enforcement.

## 7. Acceptance scenarios (proposed)

| ID | Given / When | Expected business outcome |
|---|---|---|
| CP-AC01 | Tạo policy và preview selector | Thấy matching targets, incompatibilities và conflicts nếu đã biết |
| CP-AC02 | Agent mới thuộc selector active | Agent được đánh giá mà không sửa deployment target snapshot cũ |
| CP-AC03 | Detect-only và fresh evidence sai revision | Drift hiển thị; không có corrective change |
| CP-AC04 | Enforce, target hợp lệ và không conflict | Có corrective deployment được theo dõi và audit |
| CP-AC05 | Evidence stale/missing | Hiển thị Unknown, không tuyên bố compliant |
| CP-AC06 | Hai policy có desired intent xung đột | Conflict hiển thị, không tự ghi đè khi chưa có rule được chốt |
| CP-AC07 | Corrective deployment thất bại | Operator thấy lỗi và có thể điều tra; không báo thành công giả |
| CP-AC08 | Manual rollback vì sự cố trên Agent đang enforce | Không tạo vòng lặp rollback/enforce không kiểm soát; semantics cần freeze trước implementation |
| CP-AC09 | Caller thiếu quyền trên target scope | Policy/change không được phép gây tác động ngoài quyền |

## 8. Scope and open questions

| Scope | Proposed delivery grouping |
|---|---|
| Foundation | CRUD, selector, desired revision, compliance, drift, detect-only |
| Continuous enforcement | Corrective deployment, Agent mới, conflict detection, cooldown/limits, exceptions |
| Advanced | Partial policies, composition, inheritance, maintenance windows, advanced rules |

Nhóm trên chỉ là gợi ý phân kỳ. Những vấn đề cần chốt: full/partial scope; overlap semantics; policy lifecycle/versioning; khi disable/leave selector; manual overrides/rollback; fresh evidence và drift comparator; automation authority; remediation approval; cooldown và retry; audit và release scope.

## 9. Conclusion

Configuration Policies duy trì tiêu chuẩn vận hành thay vì chỉ triển khai thủ công. Business direction đã được thống nhất; hướng triển khai và semantics chính xác sẽ được quyết định trong Solution Architecture & System Design.

## References (inherited)

- [Datadog — Configuration Policies](https://docs.datadoghq.com/agent/fleet_automation/configuration_policies/)
- [Bindplane — Rollouts](https://docs.bindplane.com/cli-and-api/api/rollouts)
- Fleet Capability 01, 03, 05 và discussion Capability 06, 2026-12-06. Không kiểm chứng vendor docs mới trong lần tài liệu hóa này.

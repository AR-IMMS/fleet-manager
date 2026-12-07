# G01 — Agent Fleet Foundation: implementation plan

Status: proposed parent update (reconstructed from supplied G01 planning summary). Merge with actual tracked PLAN.md before patch; original parent file was not in Fleet archive. Preserve existing acceptance/release requirements from G01 GOAL.md.

## Slice sequence

| Slice | Fleet deliverable | Agent / integration alignment | Status |
|---|---|---|---|
| G01.1 | First-class Agent Identity; Agent/Enrollment/Credential persistence foundation, strict auth and registry reads | Stable local identity, reviewed authorization, fresh DB and real E2E | Detailed planning candidate: [GOAL](g01.1-agent-identity/GOAL.md), [DESIGN](g01.1-agent-identity/DESIGN.md), [PLAN](g01.1-agent-identity/PLAN.md) |
| G01.2 | Enrollment & Credential Lifecycle; targeted recovery expansion, rotation and generation/binding contract alignment | Core–Fleet lifecycle gRPC cutover and Agent contract review | Pending |
| G01.3 | Session Management, reconnect and fencing | Supervisor connectivity | Pending |
| G01.4 | Observation Management | Runtime reporting, valid evidence | Pending |
| G01.5 | Capability Resolution | Verify advertised operations | Pending |
| G01.6 | Inventory API, gRPC for Core reads | Core inventory integration | Pending |
| G01.7 | Security & Regression | Agent ownership cleanup | Pending |
| G01.8 | Release verification | Native E2E, deployable tested artifacts | Pending |

```mermaid
flowchart LR
  A[Identity] --> B[Enrollment & Credentials] --> C[Sessions] --> D[Observations] --> E[Capabilities] --> F[Inventory] --> G[Security & Regression] --> H[Release Verification]
  J[Agent cleanup / custom OTel distribution] -.-> H
```

Parallel custom distribution work is not a default G01 blocker; require artifact parity and native integration evidence before adoption. No competing native Collector owner.

## Planning updates

- Clean break on disposable development data: no legacy migration/backfill, no dual persistence/query implementation. Fresh DB initialization and explicit authorized reset/re-enrollment only. Preserve business behavior/security and existing approved contracts; no automatic data deletion.
- Move the minimal Enrollment/Credential domain and storage foundation into G01.1 to avoid repeated schema refactoring. G01.2 owns advanced lifecycle, rotation and remaining contract changes. Identity reuse protection is required for G01.1; review Core targeted authorization before implementation.
- gRPC + versioned shared Protobuf is the proposed Core–Fleet internal direction selected in discussion. Plan actual schema/codegen/security and bilateral cutover with G01.2 and G01.6, remove superseded routes after verified transition; retain Agent HTTPS, OpAMP, OTLP and Restate boundaries.
- Use existing Clean Architecture, Go/MongoDB, Restate mechanisms and quality gates. No new service for Agent Registry. Cross-repo approvals required for shared changes.

## Release gates (unchanged intent)

Contract approval, functional acceptance, native E2E, regression, architecture, security, CI/CD and operational deployment/rollback evidence remain mandatory. G01 can ship independently only if its gates pass. Fresh development database cutover is not a production rollback strategy; verify release-level operational safety separately. G01 completion does not imply v0.1 completion (remote configuration and rollback still required by full-release scope). Update parent GOAL references if actual tracked text conflicts with approved clean-break direction; do not silently replace unseen documents.

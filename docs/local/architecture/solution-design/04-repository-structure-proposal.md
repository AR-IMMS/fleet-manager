# Repository structure proposal

**Status:** Proposed placement, not a refactor instruction. **Basis:** `fleet-manager(2).zip` (static inspection). Preserve the current modular monolith and existing CI. Add packages only when a vertical slice needs them.

## 1. Actual baseline

| Source | Finding / consequence |
|---|---|
| `internal/contexts/identity/{domain,application,delivery,infrastructure}` | Only implemented context; enrollment, recovery, revoke/unlink, credential-derived installation queries, Mongo persistence/outbox. Keep it. |
| `internal/contexts/identity/delivery/opamp/callbacks.go` | Authenticates and authorizes UID; bootstrap response has no server capabilities. Remote config and status processing not implemented in this callback. Extend behind injected ports. |
| `internal/app/wiring.go` | Composition root already wires Mongo migrations/indexes, enrollment, Restate handler/publisher and OpAMP. Extend wiring, split by concern only if needed. |
| `internal/platform/httpapi/fleet.openapi.yaml` | Existing health, enrollment, installation and gate/unlink API; new management APIs must update spec. |
| `.golangci.yml` | Rules anticipate configuration and observations; application patterns for those contexts match only direct `application/*.go`, unlike identity recursive patterns. Extend rules for actual subpackages, new contexts, ports and runtime boundary. Verify with lint and forbidden-import fixtures/review. |
| `go.mod` | Go 1.26.11; chi 5.5.0; Mongo driver v2.10.0; Restate SDK 1.2.0; pinned opamp-go; yaml.v3. No replacement stack needed. |
| `tests/supervisor`, `tests/durability`, `.github/workflows` | Existing native integration, durability and release gate infrastructure; expand, do not replace. |
| `docs/shared`, `shared/infra`, `.gitmodules` | Submodules declared; directories empty in ZIP. No access to their contents in this review. Initialize on actual checkout before approving cross-system contract changes. |

`docs/local/architecture/system-overview.md` has an old implementation paragraph saying enrollment is absent; actual routes and wiring are newer. Do not use it as implementation inventory. Existing shared ownership and wire authority remain unchanged.

## 2. Target source tree (incremental)

`[E]` existing, `[P]` add for first usable slice, `[L]` add later if needed. Entries are package boundaries, not a demand to create empty directories.

```text
fleet-manager/
├── cmd/fleet-manager/                      [E]
├── internal/
│   ├── app/                               [E] composition root, router, lifecycle
│   │   └── adapters/                      [P] cross-context bridges if needed
│   ├── contexts/
│   │   ├── identity/                      [E] trust, enrollment, lifecycle, inventory identity
│   │   │   ├── domain/
│   │   │   ├── application/{port,usecase}/
│   │   │   ├── delivery/{http,opamp,restate}/
│   │   │   └── infrastructure/mongodb/
│   │   ├── observations/                  [P] latest reports, freshness, health, capability evidence
│   │   │   ├── domain/
│   │   │   ├── application/{port,usecase}/
│   │   │   ├── delivery/http/
│   │   │   └── infrastructure/mongodb/
│   │   ├── configuration/                 [P] bundles, immutable revisions, assignments, catalog use cases
│   │   │   ├── domain/
│   │   │   ├── application/{port,usecase}/
│   │   │   ├── delivery/http/
│   │   │   └── infrastructure/{mongodb,runtime}/
│   │   ├── deployment/                    [P] plans, target execution, reconciliation, retry/rollback
│   │   │   ├── domain/
│   │   │   ├── application/{port,usecase}/
│   │   │   ├── delivery/http/
│   │   │   └── infrastructure/mongodb/
│   │   ├── policies/                      [L] selectors/compliance, remediation after approval
│   │   └── diagnostics/                   [L] remote diagnostic jobs if required
│   ├── runtimes/                          [P] no vendor imports in Fleet domain
│   │   ├── contracts/                     capability-oriented extension types
│   │   ├── registry/                      explicit registration at startup
│   │   ├── toolkit/                       bundle/diff/schema/template/diagnostics as needed
│   │   └── opentelemetry/                 reference implementation
│   │       ├── parser/
│   │       ├── validator/
│   │       ├── composer/
│   │       ├── visualization/
│   │       └── catalog/                   embedded declarative definitions + templates
│   ├── platform/                          [E] HTTP, Mongo, logging, orchestration, config, env
│   └── shared/                            [E] correlation; only proven stable shared primitives
├── tests/                                 [E] supervisor, durability; extend native config tests
├── scripts/                               [E] existing CI/integration tooling
└── docs/                                  [E + this patch]
```

Brace groups denote sibling directories. No separate registry context in the first slice: stable Agent resource ownership stays within identity; inventory is a read projection composed from identity + observations, not a second authoritative registry. Catalog remains part of configuration; runtime-specific definitions are packaged with the OTel runtime. Basic diagnostics are observations/configuration/deployment queries; basic governance is scoped API authorization and durable feature audit, not a new IAM service. Extract separate contexts only when their business lifecycle requires it. Do not relocate OpAMP transport merely for symmetry. A later shared protocol adapter extraction can be considered if a second protocol actually exists.

## 3. Dependency rules

```mermaid
flowchart TD
    APP[app composition and bridges] --> ID[identity]
    APP --> OBS[observations]
    APP --> CFG[configuration]
    APP --> DEP[deployment]
    APP --> RT[Runtime registry and OTel implementation]
    CA[Configuration runtime adapter] --> CP[Configuration application ports]
    CA --> RT
    RT --> RC[Runtime extension contracts]
    RT --> TK[Runtime toolkit]
    OA[Existing OpAMP delivery] --> IP[Identity auth and injected report/config ports]
    APP --> OA
    APP --> CA
    APP --> PL[platform infrastructure]
```

- Feature application defines its own narrow ports and domain-safe DTOs. App bridges map between contexts; no direct cross-context imports inside domain/application/delivery. Adapter implementations may only use reviewed dependencies; composition root is the integration point.
- `configuration/infrastructure/runtime` implements the configuration-side port by adapting to `runtimes/contracts` and registry. Domain/application do not import OTel, YAML, Mongo or protocol SDK. Avoid a generic global DTO package to dodge depguard.
- Extend existing `identity/delivery/opamp` with narrow injected report/desired-config ports (defined at its boundary); auth and UID binding remain mandatory first. App bridges call observation/configuration/deployment use cases. Do not add a second OpAMP listener or Collector owner.
- Preserve platform as technical infrastructure; no feature imports. Keep Restate SDK in existing host and approved delivery adapters if chosen; update depguard explicitly rather than bypassing it. All new contexts need recursive allow/deny rules for their actual layout.
- Native validation/preview subprocess must be isolated, resource-bounded and exact-distro compatible. No Docker socket or host secrets; no pretend validation. Runtime toolkit grows from implemented use cases.

## 4. Placement by capability

| Capability | P0 placement | Later |
|---|---|---|
| Inventory / Lifecycle | identity + observations + app read composition | independent registry extraction only if justified; vendor onboarding |
| Configuration / Catalog | configuration + runtimes/opentelemetry | live snapshot, richer composer |
| Deployment | deployment + configuration assignment port + existing OpAMP | batch/canary, package deployment |
| Policies | no package until detect-only slice is chosen | enforcement/conflicts |
| Diagnostics | read-side evidence in existing contexts | remote diagnostics jobs |
| Governance | existing auth boundaries + feature audit records | approval, expanded scoped permissions |

## 5. Migration and gate

Keep existing IDs, API routes, credential records, Core enrollment outbox and Restate handlers compatible. If introducing a first-class Agent, decide backfill, uniqueness, recovery/revoke and rollback before migration. Never change wire fields by glossary rename. Existing identity remains the trust source until an approved migration. Resolve C01–C04 before new cross-system API/config ownership, and use the [release tracker](05-release-readiness.md) to prioritize remote config E2E. No code or package moves are included in this docs patch.

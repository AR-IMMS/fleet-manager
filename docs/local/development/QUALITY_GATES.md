# Quality gates — build, review and release

## Pipeline at a glance

```mermaid
flowchart LR
  PR[PR or release] --> S[Static and depguard]
  PR --> T[Linux / Windows and race tests]
  PR --> I[Supervisor and Mongo integration]
  PR --> V[Gitleaks and govulncheck]
  PR --> B[Build image and Trivy]
  S --> G[quality-gate]
  T --> G
  I --> G
  V --> G
  B --> G
  G --> R[Reviewed release to GHCR]
```

## Required for every PR

| Gate | Command or evidence | Fail if |
|---|---|---|
| Formatting | `gofmt -l` on tracked `.go` files yields nothing | Unformatted Go |
| Static checks | `go vet ./...` | Vet errors |
| Lint | `golangci-lint run ./...` | Lint or formatter findings |
| Unit/concurrency | `go test -race ./...` (CI Linux) | Test failure or data race |
| Build | `go build ./...` | Compilation failure |
| Dependencies | `go mod tidy -diff` yields no changes | Inconsistent modules |
| Architecture | Depguard via golangci-lint plus review | Forbidden imports |
| Workflow syntax | actionlint | Invalid Actions workflow |
| Integration | Reusable Supervisor workflow and MongoDB replica set | Required acceptance failure |
| Secret scan | Gitleaks history and clean tracked source | Secret finding |
| Go vulnerabilities | govulncheck on Linux service entrypoint | Reachable vulnerability or scanner error |
| Container | Build, binary/user/entrypoint check and Trivy | HIGH/CRITICAL finding or scanner error |
| Security | Verify auth, redaction, no secrets, bounded input | Unsafe configuration or secret exposure |
| Documentation | Relevant local docs updated; shared proposal reviewed when a cross-system contract changes | Behavior or ownership drift |

**Aggregate check:** `quality-gate` must succeed. Keep existing required checks until their replacements have run and branch protection is updated. A skipped or cancelled mandatory job is not success.

## Required for protocol / connection changes

- Integration tests with the real `opamp-go` client.
- `.github/workflows/supervisor-identity.yml` runs the official Supervisor v0.160.0 UID continuity test on Ubuntu and Windows, plus a Mongo-backed Fleet binding test on Ubuntu. It verifies the binary checksum before execution; local test commands are documented in [identity verification and Supervisor UID binding](../architecture/identity-verification-and-supervisor-binding.md).
- Fake Fleet verifiers are permitted only in tests.
- Multi-client concurrent connections; disconnect/reconnect; rejected auth; revoked credential; duplicate identity/conflicting session.
- Malformed/oversized payload and cancellation/timeout behavior.
- Confirm server capability flags reflect actual supported behavior.

## Required for remote configuration changes

- Durable desired revision, CAS/idempotency and publication/hash mapping before send; restart/reconnect reads persisted authority.
- Client supports/doesn't support remote configuration.
- Offline or interrupted delivery is pending/UNKNOWN with reason, never silently applied or assumed failed.
- Correlate revision and hash to applied/failed reports.
- Old/unknown hash cannot overwrite current revision status.
- Reconnect resynchronizes with latest desired state.
- Verify already-connected update, local/remote/fallback composition, rollback attribution and actual OTLP delivery as separate evidence.

## Required for enrollment and observation changes

- Invitation replay, same-attempt recovery, duplicate host evidence, revoked credential and concurrent publish/revoke paths.
- Agent/UID binding only after authentication; authorization scoped to actual Core or Agent service principal.
- COMPLETE/PARTIAL/FAILED inventory, older snapshot ordering, stale evidence, unknown fields, bounds and secret redaction.
- Draft C01–C04 paths/schemas require owner approval before production interoperability claims.

## Release gate

- All required PR checks pass on protected branch.
- Manual release from reviewed `dev` or `main`; rerun every mandatory gate and export the tested image.
- Publish the same image to GHCR under `sha-<commit>` and record the registry digest. Deploy by digest, not mutable tag.
- Record toolchain and base-image references; pin verified base-image digests before production acceptance.
- Do not suppress findings broadly. Any scoped exception requires evidence, owner approval and expiry. No exceptions are introduced by this change.
- TLS/auth hardening, configuration application and rollback verified against the pinned real Supervisor, Collector and OTLP sink, not just a mock client.
- Release notes: compatibility, migrations, operational risks, rollback plan.

## Continuous delivery policy

CI is required from first PR. Fleet CI publishes artifacts only. Infra owns approved deployment, environment protection, secret provisioning, migrations/readiness verification and rollback. No production deployment credentials belong in this repository.

## Branch protection suggestion

- `main`: pull requests, at least 1 independent review, resolved conversations, linear history, required `quality-gate` check after migration; no bypass by AI bots.
- `dev`: PR preferred; aggregate quality check required after migration; no direct pushes except explicitly approved bootstrap/maintenance.
- Do not enable a required check before its workflow reports the exact check name, or merging may be blocked.

## Evidence template for PR

```text
Problem / intended behavior:
Architecture boundary touched:
Tests run (exact commands + result):
Failure paths covered:
Security / compatibility impact:
Docs / diagrams updated:
Open decisions or limitations:
```

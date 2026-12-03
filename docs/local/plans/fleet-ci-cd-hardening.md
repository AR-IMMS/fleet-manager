# Fleet CI/CD hardening

Baseline: `6dae2ae975df3a95060362e8dc22f8f2f93d133b` (dev). Updated 2026-12-03.

## Scope

Freeze Fleet feature development. Preserve enrollment, credential authority, OpAMP authentication and existing contracts. No remote configuration, observations, schema changes, shared submodule changes or VPS deployment in this patch. Infra owns deployment.

## Acceptance tracker

| ID | Scope | Status / evidence |
|---|---|---|
| F01 | Repository audit | Existing CI and docs audited at baseline |
| F02 | Static and architecture | Baseline Go quality run 46623808774 PASS; new workflow pending |
| F03 | Tests and security | Baseline Supervisor/Mongo run 46623808808 PASS; new security and expanded Mongo checks pending |
| F04 | Container and GHCR | Candidate pipeline authored; image scan, runtime smoke and published digest pending |
| F05 | Aggregate acceptance | Pending hosted CI, negative checks and release verification |

## Implementation decisions

- Preserve existing Linux/Windows Go jobs and pinned Supervisor tests. Reuse Supervisor workflow inside CI; include platform Mongo integration on disposable CI replica set.
- Keep current Go 1.25.5 and Alpine runtime for initial scan; do not upgrade or suppress vulnerabilities without evidence. Compare actual Go binary metadata with source scan toolchain. Pin verified base image digests before production acceptance.
- Scan history and clean tracked source separately; never scan ignored local credentials as CI source. Review fixtures narrowly; rotate any real exposed credential. Submodule contents have their own gates.
- Use `govulncheck` for reachable vulnerabilities and Trivy for the built image. Both must exit successfully. No broad exemptions.
- Verify image user, entrypoint and binary; these are artifact checks, not application startup tests. Verify actual container startup/readiness against isolated Mongo and TLS fixture before final acceptance.
- `release.yml` accepts only `dev`/`main` and publishes the exact tested image. The workflow must exist on the default branch before manual dispatch is available. Branch protection must ensure reviewed commits; publishing does not deploy.

## Verification order

1. `make -j4 -Otarget ci` (PowerShell 7, Docker, Go and golangci-lint installed).
2. `make scan-image`; inspect exact findings and image metadata. Run local integration only on disposable data.
3. Open PR and verify every required job, including real Supervisor, Mongo replica set and aggregate gate. Update old required-check names only after replacement checks exist.
4. Pin verified base image digests; repeat checks after any toolchain or runtime changes. Test container startup and readiness; verify TLS mounts and shutdown in Infra.
5. Merge reviewed code, run release, pull published digest independently and record digest plus CI evidence. Do not claim deployment until Infra CD and remote E2E pass.

## Evidence

Record commit, exact command, environment, result, skipped tests, image digest and open blockers. Existing Go/identity workflows passed at baseline; new workflow and release are NOT RUN at patch creation. No production acceptance is inferred.

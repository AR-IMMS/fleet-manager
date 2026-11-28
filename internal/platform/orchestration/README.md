# Fleet Restate endpoint (FM09–FM10)

The native service `FleetIdentityLifecycle` exposes `CloseEnrollmentGate`,
`UnlinkInstallation` and `CompleteEnrollmentGate`. HTTP and Restate reuse the
same application use cases. MongoDB owns gate and credential state; Restate owns
invocation history. No handler compensates by reopening a gate automatically.

## Activation

The host defaults to disabled. Set `RESTATE_HOST_ENABLED=true` only when Fleet
Enrollment is enabled. Defaults: address `127.0.0.1`, port `9081`, shutdown budget
`5s`. Supply `RESTATE_IDENTITY_KEYS` as comma-separated Restate public keys.
The SDK validates key material and incoming signed requests. Unsigned mode
requires explicit `RESTATE_ALLOW_UNSIGNED_REQUESTS=true` and a loopback IP.
It is suitable only for isolated local tests, not container-to-container traffic.

For centralized Compose, bind `RESTATE_HOST_ADDRESS=0.0.0.0`, keep port 9081 on
an internal network shared with Restate, and do not publish it. Configure the
Restate server signing identity before enabling Fleet. Keep its private signing
key out of Fleet and restrict ingress/admin access. Register the endpoint with
Restate Admin API (`POST /deployments`, URI `http://fleet-manager:9081`, assuming
that DNS service name). Registration is a deployment action, not startup logic.
The local readiness check reports only listener availability, not registration.

The lifecycle definition is ingress-private: invoke it via another trusted
Restate handler (e.g. Core workflow), not directly using ingress curl. Private
visibility does not authorize the original human caller. Core must authorize
before submission; restrict which services can register with the cluster.

## Verification

Run `go mod tidy`, focused orchestration and delivery tests, full regression,
Mongo integration tests and lint. FM11 must exercise discovery/registration on
the actual pinned server, signed and invalid signatures, private ingress,
Go/TypeScript durable RPC, restart, unknown commit outcome and stale replay.
Use only disposable test Node bindings for mutating invocations. Existing
MongoDB integration tests verify persistence invariants, not runtime durability.

SDK v1.2.0 is pinned for the documented native APIs. Server 1.8.1-hotfix.3
compatibility must be validated by real deployment registration and invocation;
the published SDK compatibility table inspected during implementation ends at
server 1.7. Do not deploy until this gate passes.

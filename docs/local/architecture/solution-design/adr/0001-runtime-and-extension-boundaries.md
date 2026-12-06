# ADR-0001 — OpenTelemetry-first and extensible by design

**Status:** Accepted product direction; concrete extension contracts pending design.

**Problem:** Support native configuration and multiple potential runtimes without making Fleet a vendor-specific platform or inventing a universal configuration DSL.

| Alternative | Benefit | Cost |
|---|---|---|
| OTel-specific implementation throughout | Fastest initial coding | Expensive future extraction |
| Universal DSL / dynamic plugin framework | Uniform appearance | Lossy semantics, complexity, plugin security and maintenance |
| Shared contracts/toolkit + native handlers | Reuse with native semantics | Explicit compatibility and adapter tests required |

**Decision:** Third alternative. OTel is the only reference implementation for initial release. Shared bundle/digest/schema/template/diff/diagnostics/testkit extracted incrementally; runtime-specific composer/validation/view. Protocol adapters independent of runtime handlers. Catalog definitions are declarative, not evidence of actual binary capabilities.

**Consequences:** Native configuration remains authoritative. Preserve unsupported fields or reject unsafe edits; do not pretend YAML↔graph is lossless. Alloy, Fluent Bit and Datadog support is deferred until tested. No dynamic plugins or external SDK distribution yet.

**Traceability:** CM-FR03–06, CI-FR01–15. [OTel configuration](https://opentelemetry.io/docs/collector/configuration/).

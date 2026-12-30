# Plugin model (v2)

This document defines Tollarch's **Three-Ring Typed Extension Architecture** and **7-Stage Pipeline** (`internal/ext`). It supersedes the earlier untyped `internal/hooks` event bus and removes the outdated `request/authenticate` (`bail`) contract that conflicted with `INV-09` (`ONE-AUTHZ`) and `INV-16` (`EXT-RESTRICT-ONLY`).

## Trust Rings (Zero-CGO Single Binary Preserved)

Go `.so` plugins (`plugin.Open`) break `CGO_ENABLED=0`, Windows support, and cross-compilation, and `yaegi` retains long-lived VM heaps. Tollarch organizes extensions into three rings instead:

| Ring | Form | Where it runs | Failure domain | Use cases |
| --- | --- | --- | --- | --- |
| **Ring 1** | Compile-time typed Go modules (`Provision` / `Validate` / `Cleanup`) | In-process via `atomic.Pointer` snapshot swap | Panic-contained + bounded timeout | First-party modules & custom enterprise static builds |
| **Ring 2** | Declarative YAML/JSON packs | Validated configuration data (no arbitrary code) | Schema-validated before load | Harness manifests, capability hub packs (`mcp`, `tool`, `skill`) |
| **Ring 3** | Out-of-process HTTP/JSON webhooks & OTLP/HTTP `MeterSink` | Separate process, reached exclusively via injected `INV-12` egress `*http.Client` | Timeout (`<= 3000ms`), redirect denial, response-size cap, circuit breaker | Custom PII/injection guardrails (Python/Rust), dynamic `AuthzNarrow` policy servers, OTLP/webhook telemetry sinks |

*Revisit trigger for embedded Wasm (`wazero`)*: Ring 3 interfaces are transport-agnostic so an optional `wazero` driver can plug into the same seam if air-gapped edge deployments later require single-node filters on `< 256 KB` metadata/text payloads.

## 7-Stage Typed Pipeline

Core owns the `INV-01` spine. Extensions plug into typed slots and **cannot reorder or bypass `QuotaReserve` or settlement**:

| Stage | Scope | Default policy | Contract & safety guarantees |
| --- | --- | --- | --- |
| 1. `AuthzNarrow` | Per-Request | `fail_closed` | Runs **after** core `INV-09` authz. May only narrow (`Allow` -> `Deny`); physically incapable of elevating a core denial (`INV-16`). |
| 2. `InputGuard` | Per-Request | `fail_closed` | **Copy-on-Write raw-byte preservation**: when `Modified == false`, the exact original request byte slice passes untouched, preserving Prompt Cache prefixes, `cache_control`, and `thinking.signature`. |
| 3. `QuotaReserve` | Per-Request (Core spine) | Non-bypassable | Atomic pre-egress budget hold (`ReserveTx`). |
| 4. `RouteNarrow` | Per-Request | `fail_closed` | Filters or re-weights already-entitled candidates from one `INV-15` snapshot. Any unknown/injected candidate ID is dropped by the runner. |
| 5. `AttemptPrepare` | Per-Upstream-Attempt | `fail_closed` | Runs fresh per failover attempt **before** credential/SigV4 signing. No hook executes after signing. |
| 6. `ResponseHeaders` & `StreamTap` | Per-Upstream-Attempt | `fail_open` (headers/observer), `fail_closed` (transformer) | `ResponseHeaders` is the final pre-commit failover checkpoint. `StreamObserver` is read-only/zero-copy (zero TTFT buffering); `StreamTransformer` is opt-in only when frame rewriting is required. |
| 7. `SettleAndEmit` | Per-Request (1:1 guaranteed) | `fail_open` (sinks) | Core synchronously settles attempts and quota holds (`INV-04`), then dispatches an immutable, content-free `MeterEvent` (`INV-08`) into a bounded worker pool with drop/error counters. |

## Mandatory Hook Rules

- **Explicit `FailurePolicy`**: Every hook declares `fail_closed` or `fail_open`; invalid values fail snapshot validation.
- **Bounded Execution**: Synchronous hooks run with `context.WithTimeout` (`<= 3000ms`) and `recover()` panic containment.
- **Graceful Reload**: Config reloads build and validate a new `Snapshot` before `Pipeline.Swap`; previous snapshot `Module.Cleanup()` runs only after all in-flight requests release their reference (protecting long-lived SSE streams).
- **Choke-Point Compliance (`INV-07`, `INV-08`, `INV-12`)**: Ring 3 adapters require an injected `*http.Client` (never `http.DefaultClient`), reject secret auth headers (`Authorization`, `X-Api-Key`, `X-Goog-Api-Key`, `Proxy-Authorization`), block redirects, bound response bytes, and never emit prompt/reply content.
- **OTLP/HTTP Export**: `OTLPMeterSink` emits the standard OTLP/HTTP v1 Logs JSON format directly over the injected egress `*http.Client` with zero ambient `OTEL_*` environment probing.

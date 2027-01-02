# Plugin model (v2)

This guide helps contributors distinguish core policy hooks from plugin extension points. Tollarch has two in-process mechanisms with different jobs:

- **`internal/hooks` runs the core policy.** Entitlement, quota and the ledger are listeners on its bus, and so is the optional conversation archive. New plugins do not register there. Its `request/authenticate`, `request/transform`, `vendor/select` and `response/transform` events are declared, but nothing sends or handles them.
- **`internal/ext` is the interface for plugins**: typed stages with a declared failure policy. An extension can only narrow what core allowed (`INV-16`).

**Only the meter event is connected to requests today.** No configuration loads a module, a hook or a sink yet, so a running gateway has none.

## Trust Rings (Zero-CGO Single Binary Preserved)

Go `.so` plugins (`plugin.Open`) break `CGO_ENABLED=0`, Windows support, and cross-compilation, and `yaegi` retains long-lived VM heaps. Tollarch organizes extensions into three rings instead. Rings 1 and 3 exist as code and cannot be configured yet:

| Ring | Form | Where it runs | Failure domain | Use cases |
| --- | --- | --- | --- | --- |
| **Ring 1** | Compile-time typed Go modules (`Provision` / `Validate` / `Cleanup`) | In-process via `atomic.Pointer` snapshot swap | Panic-contained + bounded timeout | First-party modules & custom enterprise static builds |
| **Ring 2** | Declarative YAML/JSON packs | Validated configuration data (no arbitrary code) | Schema-validated before load | Harness manifests, capability hub packs (`mcp`, `tool`, `skill`) |
| **Ring 3** | Out-of-process HTTP/JSON webhooks & OTLP/HTTP `MeterSink` | Separate process, reached exclusively via injected `INV-12` egress `*http.Client` | Timeout (`<= 3000ms`), redirect denial, response-size cap, circuit breaker | PII/injection guardrails (Python/Rust), `AuthzNarrow` policy servers, OTLP/webhook telemetry sinks |

*Revisit trigger for embedded Wasm (`wazero`)*: Ring 3 interfaces are transport-agnostic so an optional `wazero` driver can plug into the same seam if air-gapped edge deployments later require single-node filters on `< 256 KB` metadata/text payloads.

## 7-Stage Typed Pipeline

Core owns the `INV-01` spine. Extensions plug into typed slots and **cannot reorder or bypass the quota check, the reservation or the settlement**. "Not connected" means that the types and the runner exist and that no request calls them; the contract is what a connection has to keep.

| Stage | Status | Default policy | Contract |
| --- | --- | --- | --- |
| 1. `AuthzNarrow` | Defined, not connected | `fail_closed` | Runs after the core `INV-09` decision and can only turn an allow into a deny. |
| 2. `InputGuard` | Defined, not connected | `fail_closed` | When the request is allowed and no guard modifies the body, the runner returns the same byte slice. |
| 3. Quota and reservation | Core, no extension slot | Cannot be bypassed | The daily quota is checked before a route is chosen. The candidate routes of a model can be looked up earlier, and a request without one ends there. Generation, embeddings and rerank calls reserve against applicable spending limits before each attempt. Audio calls check the budget once without placing a hold. |
| 4. `RouteNarrow` | Defined, not connected | `fail_closed` | Gets a copy of the entitled candidates. Chained hooks strictly intersect, drop unknown or duplicate IDs, and preserve canonical candidate fields. |
| 5. `AttemptPrepare` | Defined, not connected | `fail_closed` | For each upstream attempt, before the credential is added or the request signed. |
| 6. `ResponseHeadersHook`, `StreamObserver`, `StreamTransformer` | Defined, not connected | `fail_open`; `fail_closed` for the transformer | Headers before the reply is committed; stream frames read-only, or rewritten when a transformer is registered. |
| 7. `MeterEvent` | **Connected** | `fail_open` | See below. |

### The meter event

The builtin ledger listener sends one `MeterEvent` for each request record whose write the ledger acknowledged, after the record is stored. It has the request ID, usage, cost and status of that record. Records from elsewhere, such as the seeded history of the demo, have no event.

- **How many**: a request to a managed model normally has one record, whatever the number of attempts. It can have more when the call goes on although the reply to a write that creates its record was lost. Each lost reply can leave one more `pending` record without an event: with a 429 from the first deployment, a success of the second and a lost reply for each of them, there are two such records and one with the status `ok`. Only a record whose write was acknowledged can get an event, and it stays without one when an unknown settlement cannot be read back or the event is dropped. A generation request to a model from a configuration file can have one record per attempt (known gap S1 of `INV-04`), and then has as many events. A refusal without a record, such as malformed JSON, has no event. A successful token count writes no record and has no event either; a refusal of it that is recorded has one.
- **Unknown writes**: when the write that creates a record ends in an error, the record can still be there, because only the reply of the database was lost. The gateway cannot know, so it sends no event for that record and logs the case. The ledger can therefore hold a record without an event.
- **Unknown is not zero**: a missing token count or cost is left out of the event. `cost_incomplete` marks a cost without a fee whose price is unknown. The status `pending` means that the record is still open because its settlement failed. When the gateway does not know how a settlement ended, it reads the record. If that fails too, or the record is gone, it sends no event and logs the case.
- **Log of a missing event**: `meter event left out` with the request ID and one reason: `unacknowledged`, `missing`, `timeout` or `read_failed`. The error of the database stays out of this line, because it can repeat a stored value.
- **No content**: no prompt, reply, error text, secret, client address or task identifier (`INV-08`). `model` is the configured model that the request led to: a managed model by its public name, any other one with its provider, such as `mock/echo`. A static provider can itself be named `managed`; its model `studio` is then `managed/studio`, and the managed model is `studio`. The requested name stays in the ledger, because a wildcard alias accepts any text from the caller.
- **Delivery**: a bounded queue feeds a fixed number of workers. A full queue drops the event and counts it; a sink that fails or panics is counted. Neither changes the reply or the record. Events are not retried, so the ledger stays the source for billing.
- **Shutdown**: after a normal HTTP shutdown the gateway writes the records of the finished requests and tries for at most ten seconds to deliver the queued events. This is no guarantee: a backlog can take longer even when every sink works as it should. What is left then counts as dropped, and the gateway logs the number. An event that was in progress may have reached some of the sinks. A crash or a killed process loses what is queued.
- **Upper limit**: after the records are written, the sinks and the extensions together take at most **eleven seconds**. Ten of them are for the sinks; what they leave is for their last call to return and for the extensions to close. After that the process goes on to exit, even when a sink or a `Module.Cleanup()` is still running. The limit covers the sinks and the cleanup of the extensions. It does not include the time that the log takes for the gateway's own warnings about them: the gateway writes those last, so a slow log delays the exit, but neither the cancellation of the sinks nor the start of the cleanup. Allow for the eleven seconds, and for a slow log, beside the drain time when you size the grace period.
- **Cancellation**: a sink must return when its context ends: three seconds after the call, or at once when the ten seconds of the shutdown are over. The gateway checks this right before each call. A worker that has just passed the check when the time ends can still make that one call, with a context that has already ended. The extensions close only after the last sink call has returned. A sink that never returns keeps its worker, and the cleanup of the extensions then never starts.

## Mandatory Hook Rules

- **Explicit `FailurePolicy`**: Every hook declares `fail_closed` or `fail_open`; invalid values fail snapshot validation.
- **Bounded Execution**: Synchronous hooks run in a goroutine with `context.WithTimeout` (`<= 3000ms`), a hard wait on the caller, and `recover()` panic containment that returns a fixed error without repeating panic values. An active snapshot retains its reference until the hook returns (a released snapshot skips invoking the hook). Hooks receive defensive copies of mutable slices, headers, and frame bytes, and `AuthzNarrow`/`InputGuard` return fixed refusal codes and text.
- **Graceful Reload**: `Pipeline.Swap` replaces the active `Snapshot` with one that is already built and validated. `Module.Cleanup()` of the previous one runs after its last reference is released. Each HTTP request acquires one snapshot reference and holds it until the handler (including any streaming response) finishes; nothing triggers a reload yet.
- **Choke-Point Compliance (`INV-07`, `INV-08`, `INV-12`)**: Ring 3 adapters require an injected `*http.Client` (never `http.DefaultClient`), reject secret auth headers (`Authorization`, `X-Api-Key`, `X-Goog-Api-Key`, `Proxy-Authorization`), block redirects, bound response bytes, and never emit prompt/reply content.
- **OTLP/HTTP Export**: `OTLPMeterSink` emits the standard OTLP/HTTP v1 Logs JSON format directly over the injected egress `*http.Client` with zero ambient `OTEL_*` environment probing.

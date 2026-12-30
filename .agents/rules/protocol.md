# Protocol rules

Status: v2, 2026-12-21.

Read before changing `internal/model`, `internal/gateway/model_dispatch.go`, `decisions_handlers.go`, `routing.go`, `channel_inputs.go`, `responses_inputs.go`, an error writer, or before adding a wire protocol. The file map and the shared function list are in `internal/model/AGENTS.md`.

## P1 Acceptance has four states

| State | Meaning | In code today | Next candidate? | Ledger |
| --- | --- | --- | --- | --- |
| `not_reached` | No connection to the upstream was obtained | `model.ErrProviderNotReached` | Yes | attempt `error` |
| `rejected` | A complete, parseable non-2xx answer | upstream status with an ordinary error | Only without usage: classified refusals of the account or model (rate, balance, key, model, region), and an unclassified 400 or 422 once per other wire format | `error`; reported usage is billed |
| `accepted` | 2xx with content, or any answer that reports usage | `nil` error, or a stream error after output | No | `ok`; `error` when interrupted |
| `unknown` | Transport failure after connecting, truncated or oversized error body, usage in unknown units, 5xx from a managed deployment, cancel with unclear outcome | `model.ErrAcceptanceUnknown` | No | `unknown`, cost pending |

- Decide in this order: acceptance first (may another candidate receive the request?), failure class second (who rests?).
- Another candidate is tried only when all four hold: the request is replayable (no hosted tools, no bound history); fallback is allowed and no deployment is pinned; acceptance is `not_reached`, or `rejected` without usage; nothing is committed to the client and the context is not cancelled.
- Do not widen the set of answers that fail over unless your card is about failover. A 5xx stays `unknown` until an adapter registers "status plus provider error code" as confirmed not accepted, from the provider's documentation.
- A route is one account and one upstream model; its wire formats are not routes. Order routes first (priority, weight, session affinity), formats inside a route second (the caller's own format, then a fixed order). Formats share the route's highest priority and one weight, and a session binds to the route. Health and tool-call tests stay per format. Code: `internal/gateway/route_formats.go`. Check: `TestOneRouteUsesOneFormatForEverySession`, `TestFormatsDoNotAddUpInTheRoundRobin`, `TestFormatsShareTheRoutePriority`, `TestRefusedFormatStaysOnTheRoute`, `TestSessionKeepsItsRouteWhenAFormatIsDisabled`.
- An unclassified 400 or 422 may concern only the wire format: `formatRefused` lets the request try candidates of a format not yet refused, never the same format again and never the next model of a fixed name. Context-length and content refusals stay final. Check: `TestFormatRefusalTriesTheOtherFormat`, `TestFormatRefusalTriesEachFormatOnce`, `TestFormatRefusalWithUsageIsFinal`, `TestFormatRefusedBoundaries`.
- A 200 that hid the tools from the model cannot be detected afterwards. `avoidToolBlindRoutes` keeps requests with tools off a route whose saved tool-call test failed, when another route passed it. Check: `TestToolRequestsAvoidRoutesThatFailedTheToolTest`.
- Only the transport layer reports `not_reached`. An adapter that panics, times out or returns no receipt is `unknown`.
- The same four states bind tool vendors, out-of-process adapters and MCP `tools/call`.

## P2 How a stream ends

| Client protocol | Terminal event | Failure inside the stream |
| --- | --- | --- |
| Chat | `data: [DONE]` | a chunk with a non-null `error` |
| Messages | `message_stop` | an `error` event |
| Responses | `response.completed`, `response.incomplete`, `response.failed` or `response.cancelled`, with a matching `response.status` and a non-empty `response.id` | an `error` event; a failed terminal |
| Gemini | chunk carrying non-empty `candidates[0].finishReason` (or valid `usageMetadata` after content) on clean EOF | a `data:` frame with a non-null `error` or `promptFeedback.blockReason` |

- End of input is never a terminal event by itself (`StreamTerminalVerifier`). A stream that closes without its terminal event is `interrupted`, and the usage read so far is kept.
- A truncated last frame is not delivered: `readSSE` dispatches a frame only on a blank line.
- HTTP 200 with an error envelope is a failure. Check for a real assistant message before any byte goes to the client (`chatCompletionUsage`; `TestNativeCompletionRequiresSuccessEnvelope`).
- After the first byte reached the client the request is never retried. End the stream with the protocol's own error frame.

## P3 Every generation protocol converges through Canonical IR

- All four generation wire protocols (`openai-chat`, `openai-responses`, `anthropic`, `gemini`) and `POST /v1/decisions` converge through the superset `CanonicalRequest`, `CanonicalResponse`, and `CanonicalStreamEvent` hub (`2N + 1` symmetric codecs, never $N^2$ pairwise translators).
- Cross-cutting gateway invariants—S7 shared-credential input validation, modality enforcement, `GUARD1b` text-node redaction, `tollarch:rs1:` HMAC reasoning-envelope unwrapping/sealing, public model projection, and `pricing.Usage` metering—execute once on the Canonical IR rather than branching into separate diagonal passthrough vs. cross-protocol codepaths.
- `internal/model` has no retry loop. The only attempt loop is `dispatchModel` in `internal/gateway`.

## P4 A new protocol passes the contract cases

- Cases: completion; completion without usage; stream; stream without usage; stream with cached tokens; interrupted; interrupted before content; error with usage; 429 without usage; connection refused; disconnect after the request was sent; truncated error body; 200 with an embedded error; client cancel.
- Implementing a new generation protocol requires adding a single symmetric `ProtocolCodec` (`codec_<name>.go`) and registering it in the 16+ cell matrix (`TestMatrix16Cell`) and `TestManagedProtocolMatrix`.
- An unknown protocol is never reported as supporting Chat and Messages.

## P5 Golden SSE files

- Golden streams live in `testdata/` beside their test (`provider_golden_test.go`).
- A golden is bytes captured from a real provider response with identifiers and content replaced. Never write one from memory of a specification.
- Update a golden only in a behavior card, and only through the update switch the golden test documents in its header. Never edit the file by hand.
- Read the diff line by line. Name each changed golden and the reason under Verification. A move-only card produces no golden diff.

## P6 Superset Canonical IR + DialectExt lossless fidelity (no silent semantic drops)

- **No separate byte-passthrough bypass**: Same-protocol and cross-protocol calls alike decode into `CanonicalRequest` and encode via the target `ProtocolCodec` (`ExecuteCanonical`). Same-dialect lossless fidelity is preserved through first-class superset union nodes (`Text`, `Media` [image/audio/PDF], `ToolCall`, `ToolResult`, `Reasoning`, `CacheHint`, `OutputContract`) plus `DialectExt` (`Origin == Target` lossless re-hydration after S7 and Layer-4 parameter negotiation) and surgical `RawFrame` SSE projection (preserving `logprobs`, `annotations`, and vendor extension fields while sealing `tollarch:rs1:` envelopes).
- **Cross-dialect strict allowlist & declarative extensibility**: When `Target != Origin`, `ArbitrateDialectExt` and the target encoder act as strict allowlists. Any semantic extension or capability that cannot be faithfully represented on the target protocol returns `*TranslationError` / `*ResponsesTranslationError` (`ErrRequestTranslation`, `400` before egress, no upstream call). Never silently drop fields that change meaning (tools, thinking, images/documents, tool results, structured output). The `anthropic-beta` header and Anthropic `context_management` only opt into Anthropic features or trim history: another protocol drops them with an `auto_stripped_vendor_param:` warning, and the body fields a beta enables are still arbitrated one by one. Anthropic `thinking` and `output_config.effort` map to the target's reasoning effort; signed Anthropic thinking history replays only on Anthropic, so other protocols drop it with `stripped_foreign_reasoning_envelope`; `output_config.format` with a `json_schema` maps to the target's structured output. Hot-reloadable `WireConstraints` (`AllowedParams`, `VendorOnlyParams`, `DisabledParams`) allow newly introduced stateless provider parameters to pass same-dialect or declared cross-dialect validation without relaxing S7 shared-credential blocks, while negotiable cosmetic or vendor-only modifiers emit `X-Tollarch-Compat-Warnings`.
- **Client-side tool search**: Anthropic hides a tool marked `defer_loading` from the model until a `tool_reference` names it. For another protocol, leave that tool out until it is named and turn the reference into a sentence in the tool result (`resolveDeferredTools`). Anthropic targets keep both fields unchanged. Check: `TestDeferredToolsReachOtherProtocolsOnlyOnceFound`, `TestDeferredToolsStayUnchangedForAnthropic`.
- **No silent fabricated defaults**: Resolve missing required `max_tokens` on Anthropic targets from the deployment/catalog `MaxOutput` when available (`FallbackMaxTokens`), or explicit protocol rules; never invent unverified usage counts (`INV-03`).
- **Full `4×4` matrix + `/v1/decisions`**: All 16 `Client × Upstream` combinations across `openai-chat`, `openai-responses`, `anthropic`, and `gemini` are supported for generation (`generateContent` / `streamGenerateContent`), while `POST /v1/decisions` projects directly onto `CanonicalRequest` with `OutputContract`. Dedicated non-generation endpoints (`countTokens`) remain protocol-native.
- Fields that name provider-side state (`store=true`, `previous_response_id`, `conversation`, `file_id`, `fileData`, `cachedContent`, hosted `tool_search`) are refused under a shared credential at IR validation time: see `.agents/rules/security.md` S7.

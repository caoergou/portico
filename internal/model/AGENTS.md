# internal/model Rules

Package `internal/model` owns the Canonical Intermediate Representation (`ir.go`, `ir_validate.go`, `ir_stream.go`, `ir_execute.go`), symmetric wire-protocol codecs (`codec_chat.go`, `codec_responses.go`, `codec_messages.go`, `codec_gemini.go`, `codec_decision.go`), cross-cutting wire hygiene (`reasoning_envelope.go`, `tool_id_codec.go`, `schema_compiler.go`, `param_negotiation.go`, `supplier_rules.go`), and outbound credentialed HTTP transport (`egress.go`).

## Hard Constraints

1. **Canonical IR hub first (`INV-13`):** Route all generation protocols (`/v1/chat/completions`, `/v1/messages`, `/v1/responses`, Gemini `generateContent`, and `/v1/decisions`) through `CanonicalRequest` / `CanonicalResponse` / `CanonicalStreamEvent`. Preserve 100% same-dialect fidelity via typed superset IR nodes + `DialectExt` when `origin == target`, and enforce strict cross-dialect allowlists (`ErrRequestTranslation` on unrepresentable semantics; `X-Tollarch-Compat-Warnings` on negotiable modifiers)—never silently drop meaning-bearing fields or rewrite caller system prompts/tools (`INV-10`).
2. **Egress choke point (`INV-12`):** All credentialed upstream calls go through `egress.go` with `CheckRedirect` returning `http.ErrUseLastResponse` and bounded response reads (`io.LimitReader`) to prevent credential leaks and memory exhaustion.
3. **Proxy fail-closed (`INV-06`):** If a deployment binds a managed proxy whose profile or credentials cannot be resolved or decrypted, return a structured error immediately; never fall back to `HTTP_PROXY`/`HTTPS_PROXY` environment variables or direct connections.
4. **Streaming & retry fidelity:** Respect per-chunk stream idle timeouts without breaking legitimate slow TTFT, enforce P2 terminal stream verification via `StreamTerminalVerifier`, and preserve structured upstream status / `Retry-After` headers so the gateway router can execute two-level health cooldowns accurately.
5. **Zero secret leakage (`INV-07`, `INV-08`):** Never log upstream API keys, proxy passwords, or raw `Authorization` / `x-api-key` / `x-goog-api-key` headers in errors or trace metadata.

When a change affects model replacement, verify the same supported request on both paths. Include tool results, stream completion and bound conversation state where relevant. Record incompatible cases and their safe outcome. A text probe alone cannot establish compatibility.

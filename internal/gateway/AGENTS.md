# internal/gateway Rules

Package `internal/gateway` owns the HTTP server, mux registration (`gateway.go`), portal & console handlers (`handlers.go`, `console_handlers.go`, `channel_handlers.go`, `auth_handlers.go`, `proxies.go`), model dispatch & routing (`model_dispatch.go`, `routing.go`, `model_access.go`), MCP & Agent Skills endpoints (`mcp_provider.go`, `skills_handlers.go`), and observability (`metrics.go`).

## Hard Constraints

1. **Control-plane vs Data-plane separation (`INV-09`, `INV-10`, `INV-11`):** Keep `/v1/*` and `/mcp/*` caller auth strictly separated from `/admin/*` and `/portal/*` admin/member cookie sessions. Enforce same-origin + JSON `Content-Type` on cookie-mutating endpoints.
2. **Error redaction (`INV-11`):** Return protocol-specific error envelopes with a gateway request ID to callers. Never forward raw upstream 401/403/404 bodies, proxy credentials, or host errors; map upstream auth/availability failures cleanly (`401/403/404 -> 502` on data-plane traffic) and record redacted diagnostics for admin traces only.
3. **No unsealed secrets in state or responses (`INV-07`, `INV-17`):** Mask credentials in all portal GET/list responses and structured logs; persist upstream secrets only via sealed envelopes (`internal/seal`).
4. **No direct `http.Client` bypass (`INV-06`, `INV-12`):** Route upstream model/probe traffic through `internal/model` / shared egress helpers and fail closed if a bound named proxy is missing or cannot unseal.
5. **Parallel editing hygiene:** Do not add unrelated endpoints or refactor sibling handlers when implementing an isolated feature card; adhere strictly to [`docs/invariants.md`](../../docs/invariants.md) and [`.agents/rules/security.md`](../../.agents/rules/security.md).

For access and spending changes, exercise a member and a service account where supported. Check caller identity, the scope of any pause, and whether a rejected request actually left the gateway. Compare the same request ID across views without exposing administrative fields.

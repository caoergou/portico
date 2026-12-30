# Security rules

Status: v1, 2026-12-02.

Read this file before you change any of the following:

- `internal/auth`, `internal/access`, any package named `seal` or `secrets`
- `internal/model/egress.go`, `internal/mcp/upstream.go`, `internal/category/vendors.go`, `internal/catalog/catalog.go`, `internal/provider`
- code that builds an `http.Client`, reads a credential from the environment, or writes an error to a client or to the ledger
- any handler under `/admin/api`, `/portal/api` or `/auth`; `deploy/`; `Dockerfile`

Every rule has three parts: do, don't, how to check. "Target" marks behavior that is not on `main` until the named card lands; do not implement it early, and do not move away from it.

## S1 Secrets (INV-07)

- **Do:** Keep each secret value in one place: an environment variable today, the vault once it exists. State files hold a variable name or a sealed envelope. Show a secret to its owner once, at creation, with `Cache-Control: no-store`; afterwards return a `has_*` flag or a short prefix.
- **Don't:** Log a key, token, proxy password, cookie or session secret, or put one in the ledger, an error message or a URL query. Don't add a new place that reads a credential from the environment. Don't commit fixtures that look like real keys.
- **Check:** Put a marker value in the secret, exercise the feature, then search response bodies, the ledger file, state files and captured logs for the marker: zero hits. Patterns: `TestSelfServiceKeyPersistence`, `TestProbeRejectsFailedInference`.

## S2 Seal and vault (INV-06, INV-17)

`internal/seal` landed in PR #17 (`7cf2fc9`) for managed proxy sealing; the full keyring v2 and `secrets.Vault` for upstream credentials land in `W2B-VAULT-P2`. From then on:

- **Do:** Load the persistent sealing keyring (`prepareKeys` / `seal.NewKeyringFromEnv`) before constructing `Gateway` (`gateway.NewWithRuntime`), encrypt every stored secret through the one keyring, and derive all runtime MAC/redaction subkeys (`PurposeReasoningEnvelope`, `PurposeGuardrailRedact`, `PurposeSessionPin`, `PurposeTraceCorrelation`, `PurposeChannelProbe`) from that root keyring via HKDF-SHA256 domain separation (never raw master key bytes, and never silent per-process `crypto/rand` fallbacks when a persistent keyring or session secret exists). Bind each credential envelope to its kind, its object ID and the origin (scheme, host, port) it will be sent to. When an envelope cannot be opened, mark the deployment not configured, skip it, and log the item ID with the reason class: key missing, key not in the ring, or ciphertext damaged.
- **Don't:** Read the sealing key yourself. Reuse one binding scope for two kinds of secret. Fall back to an unsealed value, the system proxy or a direct connection. Log a value or an envelope. Accept a changed destination origin without the credential being entered again.
- **Check:** Start once without the sealing key and once with a wrong key: the upstream hit counter stays 0 and the log names the item. Move an envelope to another object or another origin: it must not open.

## S3 Outbound HTTP goes through egress (INV-12)

- **Do:** Send every outbound request through the choke point: `model.DoChannelRequest` today, the unified `egress` helper once extracted. Disable redirects on any client that carries a credential. Read every response body through a size limit.
- **Don't:** Use `http.DefaultClient`, `http.Get`, `http.Post` or a new `&http.Client{}` in product code. Call `io.ReadAll` on a response body without a limit. Forward the caller's `Authorization`, `x-api-key` or `Cookie` header upstream.
- **Check:** `grep -rnE 'http\.(DefaultClient|Get\(|Post\(|Client\{)' internal cmd --include='*.go' | grep -v _test.go` lists seven files today: `internal/model/egress.go`, `internal/mcp/upstream.go`, `internal/category/vendors.go`, `internal/catalog/catalog.go`, `internal/gateway/proxy_probe.go`, the `healthcheck` command in `cmd/tollarch-server/main.go`, and the standalone member CLI in `cmd/tollarch/main.go`. The list may shrink (in `W1A-SEC-BASE` and catalog/egress cleanup). It never grows.

## S4 Error redaction (INV-11)

- **Do:** Give a member a fixed gateway message in the protocol's own error envelope, plus the request ID. Keep the upstream status and a redacted summary for the admin trace only. Target: an upstream 401, 403 or 404 reaches the member as 502 with code `upstream_credential_rejected`, `upstream_forbidden` or `upstream_model_unavailable`.
- **Don't:** Return or record `err.Error()` that came from an upstream, the identity provider or the operating system. Name environment variables, base URLs or deployment IDs in member-facing text. Add another error writer; there are five already (see `internal/gateway/AGENTS.md`).
- **Check:** Make the fake upstream answer with a marker sentence, then assert the marker is absent from the response body and from the ledger `error` field. Pattern: `TestSelfhostModelFailuresUseGatewayDiagnostics`.

## S5 Member DTO (INV-11)

- **Do:** Give each member endpoint its own response struct with explicit JSON fields, like `memberUsageRow` in `internal/gateway/handlers.go`. Add a field only when the card says members may see it.
- **Don't:** Serialize `meter.Row`, `meter.Attempt`, `Channel`, `Connection` or `Deployment` to a member. Expose plugin IDs, upstream model names, attempts, skipped channels, egress profiles, provider request IDs, base URLs or credential variable names.
- **Check:** Assert each forbidden key is absent by name. Patterns: `TestMemberUsageProjectsPublicFieldsAndCountsPendingCosts`, `TestPortalsUseRoutableModelProtocols`.

## S6 Admin identity matrix (INV-10)

| Caller, `selfhost` profile | Expected on `/admin/api/*` |
| --- | --- |
| Anonymous | 401 |
| Member session | 403 |
| Any personal key, an admin-group member's included | 403 |
| Admin session | 2xx |

- **Do:** Register a new admin route through the wrapper that rejects key headers under `selfhost` (`channelAdmin` today). Target (SEC0): every cookie-authenticated write, bodyless POSTs included, is same-origin (compare `Origin`, or `Sec-Fetch-Site` when `Origin` is absent, with the configured public URL) and sends `Content-Type: application/json`.
- **Don't:** Wrap a new admin route in `g.auth` or the plain `g.admin`. Accept a session cookie on `/v1/*` or `/mcp` in new code. Relax a `selfhost` check to make the demo profile work.
- **Check:** Add the route to a table test with the five credential cases of `TestSelfhostKeysRequireOIDCSession`.

## S7 Upstream resources under a shared credential

- **Do:** Reject with 400, before egress, any request field that names state stored in the provider account: file IDs, `previous_response_id`, `conversation`, stored prompts, `store: true`, `background: true`, vector stores, item references, cached content. Reject unknown top-level fields and unknown tool types on the Responses entry. When you add a protocol, list its account-level fields in the adapter and add one test case per field.
- **Don't:** Forward an object ID because "the provider will check access". The provider checks the organization's key, not the member.
- **Check:** `TestResponsesInputsKeepSharedProviderResourcesIsolated`, `TestManagedSharedFilesRequireInlineContent`; the upstream hit counter is 0 for every rejected field.

## S8 Audit (INV-18, INV-08)

- **Do:** For every operation that changes configuration, authorization, credentials or identity state, write exactly one audit record in the same transaction as the change. If the audit write fails, refuse the change. Record time, actor subject, authentication method, action, object ID, which fields changed and the request ID.
- **Don't:** Treat the usage ledger as the configuration audit. Store secret values, prompts, replies or tool arguments. For tool arguments keep a keyed digest, the top-level field names and the byte length, nothing else.
- **Check:** Target (AU1): a guard enumerates every write route and asserts one record each. Until it lands, list each new write route under Verification in the pull request.

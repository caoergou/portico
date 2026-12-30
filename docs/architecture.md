# Architecture

This guide helps contributors trace a request through the gateway and find the code that handles each step. Tollarch is a self-hosted AI gateway for managing model access across an organization. It manages calls that pass through it and does not run or observe agents. A person uses a personal key. An unattended job uses a service account with an owner, its own credentials and group-based access. Administrators manage providers, permissions, budgets and diagnostics.

This page describes the source tree. For release scope see the [roadmap](roadmap.md). Start with one instance and SQLite, or read [Multiple replicas on PostgreSQL](guide/multi-replica.md) and [Known limitations](known-limitations.md) before running several PostgreSQL-backed replicas. Search requires a configured vendor and a grant. Image generation and MCP require the experimental capability hub, disabled by default. Shared skills are served to callers that hold a grant.

## What each identifier answers

| Question | Evidence | Boundary |
| --- | --- | --- |
| Who can call? | Authenticated person or service account, grants and key scope | A task marker cannot grant access. An agent owner can change. |
| What can they spend? | Applicable limits, settled spend and outstanding reservations | Several shared limits can cover the same call. Adding them can double count spend. |
| What happened in a run? | Caller-scoped session, logical request IDs and provider attempts | The gateway sees calls that cross it. Read [task attribution limits](guide/inspect-request.md) before using inferred groups. |
| Which model served it? | Requested name, selected target and recorded attempts | Keeping the public name stable cannot guarantee compatibility of tools or bound history. |

For new integrations, keep provider adaptation, task recognition and export formatting separate from mandatory access, reservation, egress and settlement decisions. Claim a plugin capability only after an actual gateway request demonstrates its effect and its failure behavior. See [invariants](invariants.md).

## The request path

For a model call, follow the request ID from authentication to settlement. An OIDC sign-in establishes a console session. The client uses a gateway key for model requests. The review order comes from [INV-01](invariants.md#inv-01-pipeline-order).

1. Identify the person or service account and authorize the requested model.
2. Check the daily quota of the caller. The candidate routes can be looked up before this check, and a request without one ends there.
3. Select a compatible route and recheck access before each attempt. Generation, embeddings and rerank calls reserve against applicable spending limits before each attempt. Audio calls check the budget once without placing a hold. A request can have multiple attempts only when safe to retry.
4. Settle known usage and record the outcome. Keep missing usage or prices visible. A refusal must also be traceable.

Typical responses include `401` for an unknown caller, `403` for a missing entitlement, `400` for unsupported fields, `402 budget_exhausted` for a spending limit and `429` for rate limiting. Use `X-Tollarch-Request-Id` to distinguish a local refusal from a provider failure.

## Symmetric `2N + 1` Canonical IR Data-Plane Hub

Instead of maintaining $O(N^2)$ pairwise protocol translators or bypassing governance with raw byte passthrough, Tollarch converges all four generation dialects—**OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, and Google Gemini**—plus **`POST /v1/decisions`** (`boolean`, `choice`, and weighted `rubric` evaluations) onto one superset intermediate representation (`CanonicalRequest`, `CanonicalResponse`, `CanonicalStreamEvent`):

- **Lossless same-dialect fidelity (`DialectExt` + `RawFrame`)**: When client and upstream share a protocol, `DialectExt` preserves vendor-specific fields and `RawFrame` projects single-emission SSE frames without structural loss—while still enforcing S7 shared-credential blocks, `GUARD1b` reversible secret redaction, `tollarch:rs1:` HMAC reasoning-envelope verification, and monotonic `pricing.Usage` accounting at the IR hub.
- **Deterministic 4×4 cross-dialect translation**: Cross-protocol routes (such as Codex CLI `/v1/responses` on Anthropic `/v1/messages`, or `/v1/decisions` failing over from Claude to OpenAI Responses) translate tool schemas, namespace flattening, streaming content blocks, and sealed `tollarch:rs1:` reasoning envelopes symmetrically, failing closed (`400`) before egress on `StrictFields` that the target dialect cannot represent.
- **Hot-reloadable `WireConstraints`**: Declarative per-model `allowed_params`, `vendor_only_params`, and `disabled_params` let administrators admit newly launched stateless vendor parameters on Day 0 without upgrading the gateway binary or weakening S7 isolation, recording cross-vendor parameter stripping transparently in `X-Tollarch-Compat-Warnings`.

## Modular monolith and storage topology

Tollarch is organized into five internal dependency layers (`L0`–`L4`):

| Layer | Responsibility | Key packages |
|---|---|---|
| `L0` Foundation | HKDF-SHA256 envelope encryption, SQLite WAL & PostgreSQL repositories, OTel GenAI metrics | `internal/seal`, `internal/access`, `internal/db`, `internal/meter` |
| `L1` Transport & Canonical IR | SSRF-guarded egress, `2N + 1` Canonical IR codecs, `WireConstraints`, `models.dev` catalog + sync | `internal/model`, `internal/catalog`, `internal/pricing` |
| `L2` Control & Policy | Local/OIDC auth (`groups_claim`), RBAC, `GUARD1b` reversible secret redaction, `B7` billing policies, audit trail | `internal/auth`, `internal/guardrails`, `internal/provider`, `internal/quota` |
| `L3` Routing & Capabilities | Two-level health cooldown, smooth WRR, HRW Prompt Cache affinity, experimental Capability Hub & MCP | `internal/gateway/routing.go`, `internal/affinity`, `internal/category`, `internal/mcp` |
| `L4` Edge & Embedded UI | Data plane (`/v1/*`, `/v1beta/*`, `/v1/decisions`), control plane (`/admin/api/*`, `/portal/api/*`) & React console | `internal/gateway`, `web/` |

- **Storage:** SQLite WAL uses a single-writer directory lock and pre-upgrade snapshots. PostgreSQL supports several replicas and separate admin and proxy roles: access and guardrail checks read PostgreSQL per request/attempt (guardrail reads have a 1-second budget and fail closed), while routes, fixed model names, and session pauses still refresh on the 1.5-second poll interval. See [Multiple replicas on PostgreSQL](guide/multi-replica.md) and [Upgrade and backup](guide/upgrade-and-backup.md).
- **Logical separation of planes (INV-10)** keeps portal sessions separate from data-plane authentication. A personal key cannot authorize an administrator operation, even when issued to an administrator.

## Portal delivery

`make web` builds the shell, lazy page modules and licensed assets into `internal/gateway/webui/dist`. The Go build embeds that output. A binary built from a clean checkout without the web build serves build instructions. Rebuild the binary after changing the portal.

The gateway serves the shell on page reloads. It marks the shell and unversioned artwork for revalidation and gives content-hashed bundles immutable caching. Old `/legacy` and `/legacy/` bookmarks redirect to `/` with the query discarded. The browser retains the fragment for the shell to resolve. Retired resources return 404.

Setup, invitations and password resets use the same bundle under a separate no-store policy with framing disabled. Before installation the gateway allows the exact scripts, styles and branding needed by setup and blocks API access. Invitation and reset tokens are removed from the browser address before rendering.

## Identity

Tollarch is an OIDC relying party. A dedicated provider client signs people into the portal. Tollarch checks its local identity and key records for each authenticated call. Disabling access at the provider controls future sign-ins. Automatic deactivation of issued gateway keys based on provider events is planned.

## Plugins

A plugin is a manifest plus, when needed, an adapter. See [plugin-manifest.md](plugin-manifest.md) for the manifest and [plugin-model.md](plugin-model.md) for trust rings, extension stages and which of them are connected.

Of the extension stages only the meter event is connected. The builtin ledger listener sends one event for each request record whose write the ledger acknowledged; the seeded records of the demo have none. When the write that creates a record is not acknowledged, the gateway sends no event and logs the request ID. When only the outcome of the settlement is unknown, it tries to read the record back: when it finds the row, the event describes it, and otherwise the gateway sends no event and logs the request ID. A normal HTTP shutdown tries to deliver the queued events for at most ten seconds and drops the rest. The sinks and the extensions together delay the exit by at most eleven seconds, also when a sink ignores cancellation or an extension does not finish its cleanup. The gateway's own log writes about them come on top.

| Kind of plugin | When | Where it runs |
|---|---|---|
| Manifest only | Upstream already speaks a standard protocol: OpenAI-compatible models, remote MCP servers, static skill packs | No new process |
| Adapter | Upstream is a proprietary API; the adapter implements a category interface as a small MCP or HTTP service | Out of process |
| Built-in hook | Entitlement, quota, metering (`internal/hooks`) | In process, maintained by the core team |

## Categories

A category is a versioned standard interface, such as `web-search@1` or `image-generation@1`. A plugin that declares a category is one interchangeable vendor behind it. The data plane picks a vendor by the admin's order and by price. Search skips vendors that cannot meet a spending limit. After sending a search, Tollarch can switch only after a confirmed uncharged refusal. A lost reply stops the search and leaves the hold in place.

| Category | Input | Output |
|---|---|---|
| `web-search@1` | `query`, `max_results`, `depth`, `time_range`, `include_domains` | `results[]` (`title`, `url`, `content`, `published_at`), optional `answer` |
| `image-generation@1` | `prompt`, `size`, `n`, `reference_images[]`, `output_format` | `images[]` (re-hosted URLs), `usage` |

Each category is exposed three ways: as a tool on the MCP endpoint, as a REST endpoint, and as a stand-in tool added to model requests for models that cannot do it natively.

## MCP endpoint

One MCP endpoint aggregates every MCP server a person is entitled to.

- Tools are named `<server>__<tool>`.
- Past a threshold of tools, the endpoint offers `find_tools` and `call_tool` instead of listing everything, so agents without their own tool search don't fill their context.
- Read and write tools are granted separately.
- For servers that act as the employee, Tollarch injects the employee's own OAuth token from the vault on each call, in whatever form the upstream expects.
- Tool annotations are treated as untrusted hints; admins own the read/write classification.
- Tool descriptions are hashed at listing time; a changed description pulls the tool until reviewed.

Section 3 of [api.md](api.md) describes the endpoint, and [plugin-manifest.md](plugin-manifest.md) the manifest of a server.

## Skills

Skills follow the Agent Skills format. The catalog lists each skill's name and description. Agents read the full skill only when a task fits it. Clients without a local copy can fetch skills through the MCP endpoint or pull them as an archive.

## Metering

A meter row records: time, person, gateway key, capability, plugin, and one or more `{dimension, quantity, unit_price, currency}` entries. Quantities come from the request (images sent), the response (credits used, images returned) or a simple count. Prices can be flat or tiered. Chargeback is a group-by over this one table.

## Sandboxes (planned)

A sandbox is a capability whose unit is time. Each session runs in an isolated runtime. Its outbound traffic to models and tools goes back through Tollarch, so the session holds a short-lived token and never a vendor key.

## Multi-role execution & storage seams

The single `tollarch-server` binary supports three roles via `--role` / `TOLLARCH_ROLE`:

- **`all` (default)**: mounts data-plane and control-plane routes in one process (`15s` default drain timeout).
- **`proxy`**: mounts only `/healthz`, `/readyz`, `/metrics`, `/.well-known/*`, `/v1/*`, `/v1beta/*`, and `/mcp`; disables admin/portal/setup/UI routes and background writers; runs `RevisionPoller` (`1.5s` watermark poll, zero Redis) to refresh control-plane caches; defaults to `180s` graceful drain timeout for active SSE streams.
- **`admin`**: mounts portal, admin, auth, connect, setup, UI, and health/metrics routes while skipping inference endpoints; runs singleton background sync/expiry tasks with a `10s` default drain timeout.

Storage access is segmented behind narrow interfaces in `internal/access/repositories.go` (`ConfigRepository`, `IdentityRepository`, `QuotaCoordinator`, `LedgerRetentionStore`), while financial totals aggregate atomically into `usage_window_rollups` inside `meter.SettleAttempt` so raw `ledger_events` can be pruned by retention TTL (`PruneLedgerEvents`).

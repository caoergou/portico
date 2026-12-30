# Plugin manifest reference

> Static plugin manifests live in [`plugins/`](../plugins/) and are loaded at startup by `internal/manifest` (validated via `tollarch-server validate`). Model channels can also be created and rotated directly in the admin portal without writing YAML. Vendor endpoints and reference prices below were checked against public vendor documentation; verify current vendor terms before production billing.

## Fields

| Field | Meaning |
|---|---|
| `id`, `kind`, `name` | Identity. `kind` is `model`, `tool`, `mcp`, `skill` or `sandbox` |
| `category` | Optional, versioned (`web-search@1`, `image-generation@1`). Declares which standard interface the plugin implements |
| `adapter` | Optional built-in or out-of-process adapter name (`tavily`, `exa`, `bocha`, `seedream`, `mock-search`, `mock-image`) |
| `path` | Required for skills. Folder containing `SKILL.md`. Relative paths resolve from the manifest |
| `priority` | Optional integer vendor priority within a category (lower numbers are tried first in category routers, e.g. `10` before fallback `100`) |
| `catalog` | For models: the catalog to sync from (`models.dev`), the provider, and which models |
| `upstream` | Upstream URL, model, field mapping, fixed parameters |
| `provides` | How the capability is exposed: MCP tool, REST path, stand-in tool |
| `supply` | What the company bought: secrets, plan and prepaid allowance, egress route, whether data leaves the region |
| `meter` | List of dimensions. Each says where its quantity comes from and its price (flat or tiered), with currency |
| `post` | Post-processing, such as re-hosting generated images |
| `credential` | `org` (company key), `per_user_oauth`, or `per_user_key` |
| `oauth` | For per-user credentials: the OAuth provider and where to inject the token |
| `tools` | For MCP servers: tool groups (`read`, `write`) that entitlements grant |
| `defaults` | Default entitlement (`everyone`, `request-only`) and quota |

## Model plugins and the models.dev catalog

Model plugins do not hand-copy model lists, context limits or list prices. They point at [models.dev](https://models.dev), an open, community-maintained catalog of models across 300+ providers. Tollarch syncs it the way models.dev recommends for light clients: a small index with a content hash per provider, then only the provider files that changed.

models.dev separates facts about a model (`models/<lab>/<model>`) from how a provider serves it (`providers/<provider>/models/<model>`: pricing, cache, reasoning controls). Tollarch follows the same split. The catalog says what a model is and what it lists at. `supply` says what your company actually pays: a contract price in `price_override` wins over the list price. Model IDs follow the catalog's `provider/model` form.

The catalog's pricing is richer than a flat per-token price. It covers input, output, reasoning and cache tokens separately, plus time-of-day multipliers. Tollarch's meter takes that structure as is (`price: { from: catalog }`) and does not flatten it.

Example: [plugins/model/deepseek.yaml](../plugins/model/deepseek.yaml).

## Example 1: a web search API (adapter, `web-search@1`)

**POST `/v1/search`** requires a search plugin and a grant for `tool:web-search` or `*`. It works with the experimental switch off.

[Tavily Search API](https://docs.tavily.com/documentation/api-reference/endpoint/search) · [Credits & Pricing](https://docs.tavily.com/documentation/api-credits) · 2026-12-01

<details>
<summary>View the Tavily manifest</summary>

```yaml
id: search-tavily
kind: tool
category: web-search@1
adapter: tavily
priority: 10
name: Tavily web search
upstream:
  url: https://api.tavily.com/search          # POST, Bearer tvly-…
  map: { depth: search_depth, max_results: max_results, time_range: time_range,
         include_domains: include_domains, include_usage: true }
provides: { mcp_tool: web_search, rest: /v1/search, stand_in: web_search }
supply:
  api_key: { secret: true }
  plan: { name: pay-as-you-go, free_monthly: 1000 }
  egress: proxy-overseas
  data_leaves_region: true
meter:
  - dim: credit
    quantity: response.usage.credits          # basic = 1, advanced = 2
    price: { currency: USD, per_unit: 0.008 }
credential: org
defaults: { entitled: everyone, quota: { credits_per_day: 200 } }
```

</details>

### Search adapter comparison

All three adapters forward `query` unchanged.

| `web-search@1` | [Tavily](../plugins/tool/tavily.yaml) | [Exa](../plugins/tool/exa.yaml) | [Bocha](../plugins/tool/bocha.yaml) |
| --- | --- | --- | --- |
| `max_results` | 1–20 | `numResults` 1–20 | `count` 1–20 |
| `max_results` absent or 0 | Omitted | 10 | 10 |
| `depth` | `search_depth` (`basic`, `advanced`, or omitted) | `basic` or omitted → Lite, `advanced` → Auto | `basic` or omitted only |
| `time_range` | `day`, `week`, `month`, `year` | `startPublishedDate`, UTC cutoff | `freshness`, e.g. `oneWeek` |
| `include_domains` | Array | `includeDomains` array, up to 1,200 | `include` string, up to 100 comma-separated domains |
| `results[].content` | `content` | Joined highlights or text | Summary or snippet |
| `answer` | If present | Omitted | Omitted |
| List price | USD 0.008 per credit | USD 0.004 Lite or 0.007 Auto, plus 0.001 per returned result beyond 10 | CNY 0.036 per completed call, even with zero hits |

- **Dates** · Tavily, Exa and Bocha accept `day`, `week`, `month`, `year` (Exa looks back 1, 7, 30, 365 days). No end date or domain exclusions.
- **Invalid options** · The [router](../internal/category/category.go) checks vendor options before reserving quota or sending the query. When the first vendor rejects them (for example Bocha first with `advanced`), it returns HTTP **400** (`invalid_request`) without resting the vendor. After an earlier vendor fails, an incompatible backup is skipped without resting it or replacing the earlier error.
- **Fallback** · Under a limit, Tollarch skips a vendor if it cannot price the maximum charge. After a complete Tavily refusal without usage or results (for example 429), a backup can try. A lost reply, 500, 432 or 433 keeps the hold and stops fallback. The [Tavily reference](https://docs.tavily.com/documentation/api-reference/endpoint/search) gives no guarantee that 432 or 433 is free (checked 2026-12-27).

Load a manifest and set its server key. Check the system proxy before using Exa or Bocha.

### Exa web search

- **Key** `TOLLARCH_SECRET_SEARCH_EXA_API_KEY` → `https://api.exa.ai/search`
- **Meter** counts completed calls and extra results even without `costDollars`. Highlights only, no paid AI summaries.
- **Fallback after a response** requires a confirmed [error](https://exa.ai/docs/admin/error-codes) of 429 `RATE_LIMIT_EXCEEDED` or 503 `SERVICE_OVERLOADED`. Usage, cost or results rule out a retry.

[Search API](https://exa.ai/docs/reference/search) · [Developer pricing](https://exa.ai/docs/reference/pricing) · 2026-12-24 · Excludes free credits and negotiated rates.

### Bocha web search

- **Key** `TOLLARCH_SECRET_SEARCH_BOCHA_API_KEY` → `https://api.bocha.cn/v1/web-search`
- **Residency** remains unknown. [Privacy policy §5.1](https://open.bocha.cn/privacy-policy) covers domestic storage of personal information collected domestically. The manifest omits `data_leaves_region`.
- **Fallback after a response** requires a confirmed rate refusal.

[Web Search](https://docs.bocha.cn/api/web-search) · [Pay-as-you-go pricing](https://docs.bocha.cn/pricing) · 2026-12-24 · Resource packs can change the rate.

## Example 2: an image generation API (adapter, `image-generation@1`)

Source: [Doubao Seedream 5.5 tutorial](https://docs.volcengine.com/docs/ark/seedream-5-5?lang=zh), [Volcano Ark model pricing](https://docs.volcengine.com/docs/ark/model-pricing?lang=zh). The path matches OpenAI's `images/generations`. The `size` values (`2K`) and the default watermark differ, so this is a thin adapter rather than a manifest-only plugin.

```yaml
id: image-seedream
kind: tool
category: image-generation@1
adapter: seedream
priority: 10
name: Doubao Seedream 5.5
upstream:
  url: https://ark.cn-beijing.volces.com/api/v3/images/generations
  model: doubao-seedream-5-5-261028
  map: { prompt: prompt, size: size, reference_images: image, output_format: output_format }
  fixed: { response_format: url, watermark: false }
provides: { mcp_tool: generate_image, rest: /v1/images/generations }
supply:
  api_key: { secret: true }
  egress: direct
  data_leaves_region: false
meter:
  - dim: input_image
    quantity: count(request.reference_images)
    price: { currency: CNY, per_unit: 0.05 }
  - dim: output_image
    quantity: count(response.data)
    price:
      currency: CNY
      tiers: [ { max_pixels: 2.61e6, per_unit: 0.13 }, { max_pixels: 4.63e6, per_unit: 0.23 } ]
post: { rehost: object-storage }
credential: org
defaults: { entitled: request-only, quota: { output_image_per_month: 300 } }
```

## Example 3: an MCP server acting as the employee (manifest only, per-user OAuth)

Source: [Feishu remote MCP for developers](https://open.feishu.cn/document/mcp_open_tools/developers-call-remote-mcp-server?lang=zh-CN). The upstream takes the user's token in `X-Lark-MCP-UAT`. It exposes only the tools named in `X-Lark-MCP-Allowed-Tools`. Tollarch fills both headers per caller from the vault and the caller's entitlements.

```yaml
id: mcp-feishu-docs
kind: mcp
name: Feishu docs
upstream:
  url: https://mcp.feishu.cn/mcp
supply:
  oauth_app: { app_id: "…", app_secret: { secret: true } }
credential: per_user_oauth
oauth:
  provider: feishu
  inject: { header: X-Lark-MCP-UAT }
tools:
  read:  [search-user, get-user, fetch-file, search-doc, fetch-doc, list-docs, get-comments]
  write: [create-doc, update-doc, add-comments]
meter:
  - dim: call
    quantity: 1
    price: { currency: CNY, per_unit: 0 }
defaults: { entitled: everyone, tools: read }
```

## Example 4. Share a skill

[`plugin_dirs`](../examples/demo/tollarch.yaml) → [`skill-release.yaml`](../examples/demo/plugins/skill-release.yaml) → `path` → [`SKILL.md`](../examples/demo/skills/release-checklist/SKILL.md)

1. **Register** the folder with a `kind: skill` manifest. Tollarch skips standalone `SKILL.md` files.
2. **Grant** the plugin ID in the reader group with `allow: ["skill:skill-release-checklist"]`. External MCP tools need separate grants.
3. **Check** `GET /v1/skills`, then `GET /v1/skills/{id}` by ID or name (`release-checklist`). For authenticated readers without a grant, the skill stays hidden and direct reads return **404**.

## What writing these taught us

- One call can cost a variable amount (search depth, image resolution), so `meter` needs dimensions with quantity sources and tiers, not a flat per-call price.
- Buying is more than a price: free allowances, prepaid plans, egress routes and data residency all belong in `supply`.
- Per-user credentials need an injection target, because each upstream wants the token in a different place.
- Write tools need their own grant.

Browse [vendor manifests](../plugins/) and [demo manifests](../examples/demo/plugins/).

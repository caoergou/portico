# API Reference

Tollarch separates **data-plane** endpoints (authenticated with a `tla_...` personal key) from **control-plane** endpoints (authenticated with an OIDC browser session cookie). Every HTTP response—refusals included—returns an `X-Tollarch-Request-Id` header (`INV-05`).

---

## 1. Authentication & Plane Isolation (`INV-10`, `INV-16`)

| Surface | Path Prefix | Accepted Credentials | Rejected Credentials |
|---|---|---|---|
| **Data plane** | `/v1/*`, `/v1beta/*`, `/mcp` | `Authorization: Bearer tla_...` (also `x-api-key: tla_...` on `/v1/messages*`, and `x-goog-api-key: tla_...` on `/v1beta/models*`) | Browser session cookies alone (`401`); URL query `?key=` on `/v1beta/*` (`400` before auth) |
| **Discovery** | `/.well-known/agent-skills/index.json` | `Authorization: Bearer tla_...` (also `x-api-key: tla_...`). The index lists the skills that the caller may use. | No key, or a browser session cookie alone (`401`) |
| **Member portal** | `/portal/api/*` | Same-origin OIDC session cookie (`__Host-` over HTTPS); `POST/PUT/DELETE` require same-origin + `Content-Type: application/json` | Cross-origin browser writes (`403`) |
| **Admin console** | `/admin/api/*` | Signed-in admin session cookie under `selfhost` | Anonymous (`401`), non-admin sessions (`403`), personal keys (`403`) |
| **Health & metrics** | `/healthz`, `/readyz`, `/metrics` | Loopback on `/metrics`, or `Authorization: Bearer $TOLLARCH_METRICS_TOKEN` | Unauthenticated non-loopback `/metrics` (`401`/`403`) |

`/healthz` says that the process runs. `/readyz` answers `503` once the process could not write a request to the usage ledger. It records no further request after that, so repair the storage and restart it.

`/readyz` does not ask the database. All replicas share it, so all of them would leave the load balancer at the same moment. Clients would then get a refused connection or an error page of the proxy instead of `503 ledger_unavailable` with `X-Should-Retry: true`, and a session or key could not be told from an invalid one. Watch the database itself, or this error code, to learn of an outage.

---

### First-run setup and local sign-in

Without a config file, `tollarch-server serve` listens on `:8080`. In the Docker image, mount separate volumes at `/var/lib/tollarch` and `/keys`. The image sets `TOLLARCH_DATABASE=/var/lib/tollarch/tollarch.db`, which takes precedence over `TOLLARCH_DATA_DIR`. The standalone binary defaults to `/data/tollarch.db` and `/keys` (override the directories with `TOLLARCH_DATA_DIR` and `TOLLARCH_KEYS_DIR`). The `tollarch-server setup-token` command reads the current setup code inside the container. The code expires after one hour; restart an uninitialized instance to generate another one.

- `GET /setup` serves the setup page. Before installation, `/admin/api/*`, `/portal/api/*`, `/v1/*` and `/v1beta/*` return `503` with error type `setup_required`.
- `POST /setup` accepts same-origin JSON with `token`, `publicURL`, `name` (optional), `email` and `password` (at least 10 characters). Success creates the first administrator, sets a session cookie, and returns `backup_available`. The setup page then closes to new visits.
- `POST /setup/backup` accepts same-origin JSON (`{}`) and the administrator session. It returns the generated credential key as a one-time download. A second download or a request after a restart returns `404`; closing the page only hides the download button, and the backup stays available to that signed-in administrator session until it is downloaded or Tollarch restarts. Keep it outside the data volume. Keys supplied by configuration are not available through this endpoint.
- `POST /auth/password/login` accepts same-origin JSON with `email` and `password`. It returns `204` with a session cookie, `401` for invalid credentials, `429` when attempts are limited, or `503` while the accounts cannot be read.
- On **`429 try_later`**, wait the number of seconds in **`Retry-After`** before retrying the first-run setup (`POST /setup`), a login, accepting an invite or resetting a password.
- `POST /auth/logout` also works for local sessions. For a cookie with a session ID, it ends that session on the server, cancels the member's unused connect codes and approved command-line sign-ins, writes one `session.end` audit record and answers `204` (also without a session). A cookie issued before sign-in recording has no session ID, so `POST /auth/logout` removes the cookie and cancels unused connect codes (writing `connect_code.revoke_unused` when any were cancelled) but cannot end that session on the server: copies work for up to 12 hours unless ended at once with `POST /portal/api/session/sign-out-others` (**Sign out everywhere else**) or **Sign out everywhere**. `POST /auth/logout` always removes the cookie of a same-origin request. `503 session_not_ended` means that this browser is signed out, but Tollarch could not read or write its records: a copy of the cookie works until the session is over or somebody ends it, and unused connect codes stay valid until they expire.

To verify a locally built image, choose two unused volume names for an isolated check. For example, run `docker run --rm --pull=never -p 127.0.0.1:8080:8080 -v tollarch-check-data:/var/lib/tollarch -v tollarch-check-keys:/keys <image>`. Open `http://localhost:8080/setup`; `/healthz` should return `200` and `/v1/models` should return `503 setup_required` before setup.

### Local account links

- `POST /admin/api/invites` accepts `{ "email": "name@example.com", "group": "members" }`. The group must be a configured non-admin group. The response includes `url` and `expires_at`; share the URL privately with the invitee. It expires after seven days.
- `POST /admin/api/people/{user}/password-reset` accepts an empty JSON object and returns a link that expires in one hour. The link can only reset an enabled local account.
- The link page sends the token in same-origin JSON to `POST /auth/invite/accept` or `POST /auth/password/reset`, with a new `password`. A successfully used link cannot be reused. A reset ends prior browser sessions and leaves personal keys active. Disabling revokes personal keys and pending reset links.
- The code in an account link is in the URL fragment; Tollarch receives it only in the request body. The page clears the fragment after opening it. Refreshing that page shows “Link unavailable”; open the original link again if it is still valid. Local and OIDC accounts with the same email are distinct identities.

If a local account’s password leaked:

1. Disable the account.
2. Restore the account so you can issue a reset link.
3. Immediately issue a reset link and share it privately with the user.
4. After the user sets a new password, revoke every personal key created since the restore, or disable and restore the account once more to revoke all its keys.

The old password still works after the first restore until the user sets a new password. A password reset leaves personal keys active, including any created in that interval. A second disable invalidates sessions, so the user must sign in again after the account is restored.

### Upstream accounts

Administrators can search the local catalog across providers with
`GET /admin/api/model-catalog?sort=newest&q=...` without a provider filter.
It returns up to 40 distinct models, with retired entries last. An exact ID is never cut off. A model counts as retired when every listing of its maker says so, whatever a seller says. Within each
group exact IDs come first, followed by the
makers’ own listings, then other sellers, newest first within each group.
Search by model, provider or release date. Spaces, dots and hyphens match
one another. Include the seller’s prefix to
find a specific listing of the same model. An empty query
shows recent releases. Check `available` and `truncated` before interpreting
the list. A result identifies a catalog entry, not a price quote for the account.

`GET /admin/api/connections` returns each account's supplier ID in `provider`.
Multiple accounts can share a supplier ID. Tollarch uses the registry ID for a
registered endpoint. For a custom endpoint, administrators can supply a
`provider` matching `[a-z0-9-]{2,32}`. Registry IDs are reserved for their
registered endpoints. On creation, Tollarch derives a default from the account
name when the field is omitted. A name that maps to a registry ID gets a
`custom-` prefix, for example `custom-openai`. If no ID can be derived from
the name, Tollarch uses a stable ID derived from the account ID.

When an endpoint changes to a different registered provider, Tollarch uses the
new registry ID. When it changes from a registered endpoint to a custom
endpoint, Tollarch derives a new ID from the name unless the administrator
supplies a valid custom ID. An omitted field preserves an existing custom ID
for a custom endpoint. At startup, existing custom accounts without a supplier
ID receive the account-derived fallback, and registry IDs saved against
custom endpoints are replaced under these same rules.

`POST /admin/api/connections` and `PUT /admin/api/connections/{id}` return
`400` for a malformed ID or an ID that conflicts with the endpoint.
Send the current `revision` on a PUT.
A stale revision returns `409`. Each successful write creates one audit event,
which names every changed setting with its earlier and its new value.

`POST /admin/api/connections/{id}/publish` requires the account's numeric
`revision` from `GET /admin/api/connections` in the JSON body, even when
staging models with `"probe": false`. For example, if the account is at
revision 3, send `{"models":["model-a"],"revision":3,"probe":false}` to
stage a new model. A missing or `null` revision returns `400`. If the
revision is already stale when Tollarch checks the account, it returns
`409`. Both checks run before any write or provider call.

A concurrent change during a probe can also cause a `409` when Tollarch
tries to enable the model. In that case the probe has run and the new
deployment may already be saved as disabled. On `409`, reload the account
and check its deployments before publishing again.

A PUT needs `id`, `revision`, `name` and `base_url`; without `name` or
`base_url` it returns `400`. `credential_env`, `proxy` and `default_groups`
become empty when it leaves them out. `deployments` has to name every route of the
account with its own `revision`, or the answer is `400`. A field that is left out
of a route becomes empty, and `enabled` becomes `false`, so send each route as
`GET` returned it. These settings keep their saved value when a PUT leaves them
out:

| Field | Values | To return to the default |
|---|---|---|
| `billing_mode` | `paygo`, `subscription_quota` (usage tracked, plan fee separate), `free_pool` | `"paygo"` |
| `cost_factor_bps` | Contract multiplier in basis points, `0` to `1000000`; `8000` is 0.80 of the price of the catalog or of the provider's list. A price set by an administrator is not multiplied | `10000` |
| `preferred_currency` | Three-letter code of the catalog price to prefer, such as `CNY` | `""` |
| `official_pricing` | `{"currency":"CNY","rate_micros":7200000}`: the account charges the makers' official prices, see [below](#an-account-that-charges-official-prices) | `null` |
| `rate_card`, also of a route | Price of the account, or of one route | `"clear_rate_card": true` |
| `icon` | Brand, shape or PNG data URL | `""` |
| `api_key` | Provider key; `GET` never returns it | `""` |
| `provider`, `auto_sync`, and `weight`, also of a route | | Send the value you want |

A route in `GET /admin/api/connections` and `GET /admin/api/channels` has
`disabled_at` while it is off and the gateway knows when it became off,
either turned off or created off. Editing the route while it stays off keeps
that time; enabling it clears the field. Writes cannot set it. Routes saved
disabled by an older version omit it until they are turned off again.

`null` also returns the first three to their default.

### An account that charges official prices

Some resellers charge the official price of the maker times one fixed multiplier, in their own currency. State this once on the account instead of a price for each model:

```json
{"cost_factor_bps": 9000, "official_pricing": {"currency": "CNY", "rate_micros": 7200000}}
```

`rate_micros` is what the contract charges for one USD, in millionths of `currency`; for `USD` it is `1000000`. It is not the exchange rate of the spending limits. The price starts from what the maker publishes:

| The maker's entry has | Price |
|---|---|
| A price published in `currency` | that price `× cost_factor_bps / 10000` |
| Otherwise, a price published in USD | that price `× cost_factor_bps / 10000 × rate_micros / 1000000` |
| Neither | No automatic official price |

The catalog keeps an official price with six decimals for a million tokens. The terms start from that saved price, and each amount is rounded once, after the multiplier and, for a price in USD, the rate. A positive one never becomes zero. This includes context tiers and cache prices. Only peak prices qualify. When the provider reports cache writes by lifetime, each quantity uses its own contracted rate. Reservations cover the higher rate. The public catalog states a price in another currency only where the maker publishes it. Its USD amounts for sites in China, Volcengine and Tencent are converted from CNY, so they do not count as published.

Send `cost_factor_bps` (1 to 1000000) with `official_pricing`. Use a three-letter currency code and an integer `rate_micros` from 1 to 1000000000000. To turn the setting off, `"official_pricing": null` is enough. A missing, zero, malformed or out-of-range multiplier, currency or rate returns `400`. While the setting is on, the `rate_card` of the account is saved but not used, and it applies again when the setting is off. A write that omits `official_pricing` keeps it. A write of any account returns `409` when another replica changed an account in the meantime; read again and repeat it.

A model gets the price when exactly one entry of its maker fits its name. Letter case does not count, and a dot and a dash are the same: `gpt.5.5` is `gpt-5.5`. In front of a `/` may stand the maker: the ID of one of its lists, as in `openai/gpt-5.5`, or `x-ai`, `z-ai`, `mistralai` or `tencent`. Of a maker with two sites, the one that publishes in `currency` counts, whatever the prefix names. When the model itself has no such entry, its accepted `base_model` is tried. These names get no price on their own:

- a name with another prefix, a region or a version, such as `vip/gpt-5.5`, `gpt-5.5-v2:0` or `global.anthropic.claude-sonnet-4-6-v1:0`;
- a dated version, such as `deepseek-v4-pro-0813`, that only `deepseek-v4-pro` has a price for;
- a model whose maker publishes neither in `currency` nor in USD;
- a name with an addition such as `-high`, `:free` or `:thinking`, and a name that two makers or two entries share.

With the policy enabled, `suppliers` has no `official_offers` for this account. Neither supplier endpoint accepts a new manual official price. An existing choice stays linked and takes precedence over an automatic match. The contract applies to the linked entry, including a converted USD quote if that was the selection. A custom `rate_card` for a route takes precedence over both. Without a match or a saved choice, the usual provider, catalog and accepted model sources still apply. If none provides a price, calls subject to a spending limit skip the route. An unknown cache price leaves a request that needs it unpriced. Other requests can still be charged.

`POST /admin/api/connections/{id}/official-pricing/preview` shows the effect and saves nothing. Send the `revision` of the account and the settings that decide a price, as in the write: `provider`, `base_url`, `credential_env`, `billing_mode`, `cost_factor_bps`, `preferred_currency` and `official_pricing`. Billing settings left out of the draft keep their saved values. As on save, omitting `provider` lets Tollarch infer it from the address. The console saves the setting only after it showed this preview; the API does not require one.

`models` has one entry for each route of the account, `route_id`, with its `protocol`, its `price`, the price `before`, and a `result`. Two routes of one model can have different prices. For names that the account does not have yet, send `models` as in the publish endpoint. The answer is then about the routes that they would get, without a `route_id`. `price.official_pricing.list_price` has the amounts before the multiplier and the rate, and `from` is their currency. That is the currency in which the maker publishes, unless `converted` is `true`: then the catalog converted them to USD, and `from` is `USD`.

| `result` | Meaning |
|---|---|
| `official` | The official price applies |
| `own` | The price set for the model stays |
| `other` | No official price applies, so the next source does: `source` is `provider`, `catalog` or `base_model`, with the multiplier and in its own currency. The `rate_card` of the account does not count. With `billing_mode` `free_pool` or `subscription_quota` it is `plan`, and every amount is zero |
| `unmatched` | No usable price. For a matching name, `published_in` lists the currencies the maker publishes, if known |

`missing_rate` names a currency that has no exchange rate, so spending limits in another currency refuse its prices.

### Subscription distribution consent

An administrator approves one upstream for the organization's use. **Models**
owns caller permissions. A new member with an applicable grant can use the
approved models. A service account needs its own grant and a decision that
covers automation. Current key permissions, budgets and model grants still
apply. A personal seat is unsuitable for this workflow.

1. Save a `subscription_quota` account with an API key stored by Tollarch.
   Enable the intended deployments. Saving, discovery and testing do not grant
   callers access. A provider test may still incur a charge. An environment
   variable alone has no verifiable key revision.
2. Read `GET /admin/api/connections`. The account's `subscription` includes
   `state` (`none`, `approved`, `revoked` or `unknown`), `revision`,
   `subscription_id`, `plan`, `notice` and `current_notice_sha256`.
   Inspect `restricted`, `attention`, `plan_fee` and `terms_url` when present. An unreadable decision
   or an endpoint identified as restricted cannot authorize a call.
3. With an administrator session, send the account and decision revisions to
   `POST /admin/api/connections/{id}/subscription-preview`. This read makes no
   provider request. For example, send `{"revision":3,"consent_revision":0}`.
   Inspect `targets` for the effective addresses, protocols, upstream models,
   public names and fixed-name revisions. `current` and `eligible` show existing
   access. `changed_targets` and `changed_slots` flag changes. No recipient list
   is accepted. A response with `can_approve: false` requires checking model
   access, `needs_saved_key`, `restricted_target` and `blocked`. The deployment
   operator uses `review_scope` to verify [the agreement](#subscription-agreement-file).
   Read the preview again after installing the file. Check `agreement` and
   `changed_agreement` before approving.
4. Check the provider agreement for this endpoint, region, product, intended
   users and automation. Unauthorized use can cause throttling, suspension,
   account loss or charges. Confirm that the plan stops at the limit, including
   automatic credit purchases and prepaid deductions. Tollarch cannot switch off
   those provider settings or verify the contract. Leave access off if uncertain.
   `paid_first` lists existing higher-priority metered routes.
   `protected_names` identifies names protected against automatic metered fallback.
5. Send the decision alone to `PUT /admin/api/connections/{id}`. Supply the
   returned preview, exact notice digest and observed `automation` flag. Only
   confirm `automation: true` if the provider allows those service accounts.

```json
{
  "id": "plan",
  "revision": 3,
  "subscription_consent": {
    "action": "approve",
    "operation_id": "06d48270a85743fa8851491e88d329c1",
    "revision": 0,
    "preview": "<preview>",
    "provider_authorized": true,
    "stops_at_limit": true,
    "automation": false,
    "acknowledge_risk": true,
    "notice_sha256": "<current_notice_sha256>"
  }
}
```

Use a fresh `operation_id` (16 random bytes encoded as 32 lowercase hex digits)
for each approval or withdrawal. The API accepts an omitted ID but cannot
recover the result by ID in that case. After a lost reply, first read
`GET /admin/api/connections/{id}/subscription-operations/{operation_id}`.
The console keeps the reference in the current tab across reloads. Retry the
read on network failure. A committed receipt returns `approved` or `revoked`
and its decision `revision`, even after a later change. `unconfirmed` with
revision 0 means no committed receipt was found. A write may still be in
flight. Read the current account before making another decision. A stale
preview or duplicate ID returns HTTP 409. Each change has one audit record. Withdrawal needs no preview, approval
flags or provider call. Use the latest revisions, for example
`{"id":"plan","revision":3,"subscription_consent":{"action":"revoke","revision":1,"operation_id":"8f7229d3eb3c4f9ba19df09ff607eaab"}}`.
New attempts stop. Calls already sent can still consume allowance.

Approval covers the reviewed account, credential revision, endpoint, target,
protocol, fixed names and usage conditions. A change outside the approval
requires review. A subscription attempt ends the request even on a refusal.
Priority changes and removing the last subscription cannot silently make a
protected name metered. This also covers a removed fixed name reused as
a provider-qualified name. Use a separate name for independent metered access.
To change the original account to metered billing, withdraw first and explicitly
save `billing_mode: "paygo"` on that account. Check prices before doing so.

#### Subscription agreement file

The deployment operator checks the organization's forwarding rights and
provider controls. In **Providers → Subscriptions**, download the verification
form or copy the binding and destinations from `review_scope`. Keep these exact
values. The example below uses a fictional plan. Use the provider's actual
terms, date of review, region, expiry and billing settings.

```json
{
  "schema": 1,
  "binding": "sub_0123456789abcdef0123456789abcdef",
  "targets": [
    {"endpoint":"https://api.example.org/v1","upstream":"studio","protocol":"openai-chat"}
  ],
  "product": "Studio Team",
  "region": "EU",
  "terms_url": "https://example.org/terms",
  "reviewed": "2026-10-01",
  "expires_at": "2027-10-01T00:00:00Z",
  "use": "organization_members",
  "overage": "provider_stop",
  "automatic_purchase": "off",
  "balance_debit": "off",
  "plan_fee": {"micros":12500000,"currency":"USD","period":"month"}
}
```

- Set `TOLLARCH_SUBSCRIPTION_DIR` to a directory mounted read-only on each
  gateway process, for example `/etc/tollarch/subscriptions`. Place the record
  there as `<binding>.json` (regular file, at most 32 KiB, no keys or personal
  data). Keep write access with the deployment operator. Replace files
  atomically. The gateway rechecks them without restarting. The local demo
  supplies a simulated record for its own loopback provider only.
- `reviewed` is a UTC date through today. `expires_at` is an RFC 3339 instant.
  Use the registered HTTPS terms URL when available. Include every enabled
  destination. Only choose `organization_members_and_services` if the contract
  also permits automated use. A service account with access to a members-only
  model stops use through this source, including for administrators.
- Require a provider-enforced stop with both purchases and balance debits off.
  The file records the operator's verification. It cannot change the provider
  settings or override a provider restriction. Omit `plan_fee` if unknown.
  A zero amount means confirmed free. The example records USD 12.50 per month.
  Use integer millionths, three uppercase currency letters and one of `hour`,
  `day`, `week`, `month`, `year` or `term`. Keep the fixed fee separate from
  estimated request amounts.
- `blocked` or `attention` can flag `unverified`, `outside_agreement`, `expired`,
  `extra_cost`, `automation_conflict` or a `changed` agreement. Correct the
  provider conditions first, then refresh the review. A new key requires a
  new binding. Model permissions can return `subscription_stop_groups` and
  `GET /admin/api/slots` can return `subscription_models` to warn about edits
  before saving. Even a backup change revises the fixed name.

#### Managing interchangeable accounts

To approve a second source for a public model, verify the provider agreement
for each source. Include the [instance](#checking-the-actual-usage-source)
and a top-level `"shared_routing":{"authorized":true,"data_policy":"standard"}`
in each record only when permitted. Use an opaque policy identifier that
represents the actual handling requirements. The issuer, organization,
region, allowed use, data policy, terms host, upstream model and endpoint
scheme and hostname must agree. Each exact address and protocol still needs
approval. Editing a deployment temporarily does not release its earlier
approval. Withdraw obsolete approvals first.

The account preview's `routing` rows show each model's `before` and `after`
account counts. `limits_before` and `limits_after` count distinct known
allowances. Missing counts mean the relationships are unknown. Two keys
for the same verified account and project give it one routing share.
A fresh, verified report that blocks a shared allowance excludes its
consumers. The provider hard stop remains mandatory. A report cannot
reserve the last unit across clients.

1. Read `GET /admin/api/subscription-controls` as an administrator. Save
   the top-level `revision` and the selected control's `kind` (`model` or
   `account`), `id`, `paused`, `can_resume` and `preview`.
2. Check `connections` for equivalent credentials. Each entry in `models`
   compares `available` with `after` and lists the affected connections in
   `stopping`, `restoring`, `held` or `unavailable`. Check `independent` for
   other paths. A preview grants no additional paid path.
3. Send `PUT /admin/api/subscription-controls` with the reviewed values
   and the desired new state. For example,
   `{"kind":"model","id":"studio-pro","paused":true,"revision":2,"preview":"<preview>"}`.
   On a conflict, refresh the preview before deciding again. Resume only
   when `can_resume` is true. The shared demo keeps these writes disabled.

A model pause includes future subscription sources for the same public name.
An account pause covers its other models and equivalent credentials. Both
survive restarts, quota resets and credential refreshes. Requests already
sent can still incur costs. Resuming one scope leaves the other intact.

A complete conversation may move to an eligible account before dispatch.
A request with provider-bound history needs its original valid binding.
If it is lost, start a new conversation. Once sent, a subscription attempt
cannot be replayed through a different account or a metered backup.

#### Checking the actual usage source

The administrator's `GET /admin/api/usage` groups model requests under
`by_user_funding`. Its latest 100 records use the same selection. Set
`user` to a person or a service account ID. The owner of a service account
has a separate history. For example, open
`GET /admin/api/audit?user=bob&model=studio&from=2026-12-01&to=2026-12-07`.
The `funding` groups cover all matching pages. To reproduce a spending month,
use `usage_period.from` and `usage_period.to` from `GET /admin/api/people`,
or `review.month_start` and `review.month_end` for a service account.
Use the timestamps unchanged. The end instant is excluded.

- Choose one group with `funding=sub_…` using the full ID. Other groups are
  `paygo`, `free_pool`, `unknown` and `mixed`. A request belongs to one group.
  Provider probes, administrator tests and confirmed local refusals have no
  share. A local refusal remains searchable with `funding=unsent`.
- Choose `subscription=sub_…` to include all requests that reached this
  subscription. A mixed request remains one request. The selected quantities
  come from its own attempts. A partial amount is available only when all
  attempts reconcile to the whole receipt in the settlement currency.
  Otherwise the amount stays pending. Whole-request native charges and
  exchange rates cannot be assigned to individual attempts.
- Use these filters with `user`, `model`, `from` and `to` on the usage,
  audit, audit CSV, billing and FOCUS endpoints. Open
  `/admin/api/audit?request_id=…` for the complete original receipt.
  The audit CSV retains `funding_mode`, `subscription_id`, `subscription_label`
  and all participating `subscription_ids` (space separated).
  `selected_subscription_id` and `selected_deployment_ids` identify which
  attempts contributed the filtered measures. The original provider and
  deployment columns still describe the request. FOCUS prefixes these
  fields with `x_tollarch_`.

The deployment operator may include an optional `instance` in the
[agreement file](#subscription-agreement-file) when the provider has
verified these relationships.

```json
{
  "instance": {
    "issuer": "example", "organization": "lab", "subscription": "s17",
    "account": "account-b", "project": "research", "allowances": ["weekly"]
  }
}
```

Use opaque identifiers matching `[a-z][a-z0-9-]{0,63}`. All five identity
fields are required together. The optional list accepts up to 32 distinct
allowances. Keep credentials, names and email addresses out of these fields.
For another verified account on the same plan keep the terms host, issuer,
organization, region and subscription reference unchanged. Give a replacement
subscription a new identifier. Each credential still requires its own
approval. Without instance evidence a history is local to the key binding
and reviewed agreement. A change to either starts a separate history.

The dispatch record includes the product, account, approval revision and any
verified resource references. Renaming or withdrawing an account leaves
previous requests unchanged. A shared allowance identifies an eligible
resource. Only a provider receipt can establish a debit. Members see the
public model, their own use and applicable charges. The funding fields are
administrator-only.

For individual subscription attempts, `funding.route_reason` records why
the gateway selected the account. For example, `reused` means the prior
account remained eligible, `released_missing` means it left the candidate
set and `miss_new` means there was no prior preference. An absent reason
is unknown. Only reported `cache_read_tokens` and `cache_write_tokens`
describe provider cache use.

For subscription settlement, `subscription_estimate` gives the estimated
amount in whole units by currency, for example `{"USD":0.000284}`. A successful
text request with one sent subscription attempt and a known zero marginal
charge uses its recorded `funding.metered_equivalent`. Tollarch fixes the
metered rate table at dispatch and selects any time-based discount at
response completion. The estimate uses reported token and cache usage
and the matching context tier. Later price changes leave old estimates unchanged.
Plan fees are excluded.

The field appears on administrator audit rows, in `funding` groups, in
`by_user_funding` and at the top level of the audit response. The top-level
amount covers all matching subscriptions before pagination. Totals keep
currencies separate and exclude metered API charges. A missing reference
price, an unresolved cost, a real charge or multiple sent attempts make
the corresponding estimate unavailable. An incomplete subscription group
or a mixed request involving a subscription also suppresses the subtotal.
An absent field means no estimate is available.

The audit CSV appends `subscription_estimate` and
`subscription_estimate_currency`. FOCUS uses `x_tollarch_subscription_estimate`
and `x_tollarch_subscription_estimate_currency`. Amounts have six decimal
places. Both cells stay blank when unavailable. Estimates do not change
billed amounts, budgets, provider allowances or member usage records.

### Plugins and subscription reports

Open **Plugins** as an administrator to search by type, name or publisher.
The file-managed models, tools and other plugins appear here for inventory.
Manage them in the gateway configuration. Optional signed packages have a
separate lifecycle. Choose **Provider** to find the **Subscription** subtype.
The permission is separate. A `usage.read` entry can only read local reports.
Review the publisher, signing key fingerprint, documentation, permissions and
package digest before installation. Confirm that the provider
permits data collection and the intended use. Tollarch cannot guarantee plugin
safety or prevent suspension.

1. The operator stages signed `<id>.tollarch.json` files in
   `TOLLARCH_EXTENSION_DIR` and sets `TOLLARCH_EXTENSION_PUBLIC_KEY` to the
   base64-encoded DER public key (Ed25519, SubjectPublicKeyInfo). Use the same
   read-only mount and key on every replica. Keep the signing key offline.
   Only trusted collectors should write under `reports/`.
2. `GET /admin/api/extensions` lists verified offers, rejected count, installations,
   bindings and a limited inventory of configured plugins. `PUT` takes the current
   `revision`, `plugin` (the offer ID), `digest` and `action`. Both `install` and
   `enable` require the verified `origin` and `acknowledge_risk: true`.
   Installation enables just the selected entry. Sibling entries stay inactive.
   `disable` pauses all of its reports. `remove` requires detaching them first.
   A missing or replaced package pauses reads until the pinned version returns
   or the operator reviews and installs the replacement.
   On the public demo and on the local simulator without a staged catalog,
   `demo: true` enables a walkthrough in one tab. The report list includes a
   separate `sample` snapshot. These examples never appear in verified offers,
   installations, report bindings or routing decisions. Public writes stay disabled.
3. Under **Providers → Subscriptions → Usage and resets**, choose an enabled
   provider, enter the local report name and optionally select accounts that
   share this allowance. The list of `eligible` IDs is determined by the host
   from the product, regional preset, saved credential and billing mode.
   Check that the report actually covers these accounts. A matching display
   name cannot establish ownership. Reports can stand alone. For example,
   `team` reads `reports/team.usage.json`. Store no credentials or user IDs in
   report names. Reports cannot authorize access, set prices, execute code,
   sign in, spend resets or send model traffic.
4. `GET /admin/api/subscription-providers` returns the current `revision`,
   enabled `providers` and `reports`. `PUT` takes `revision`, `plugin` and
   `action`. Use `connect` with `source` and optional `accounts` (each `id`
   and `revision`). `disconnect`, `preload` and `pause` take a report `link` ID.
   `preload` requires `acknowledge_risk: true` and samples local data at startup
   and every five minutes. Collectors run separately. `pause` stops background
   reads. Viewing the report still reads the latest file. Reauthorize with the
   provider if the report says `reauth`. The console rechecks the local file at
   the next window or grant change and at `usage.valid_until`. A source that
   has expired supplies no current balance. Renaming a connection preserves
   its link. Replacing its stored key, provider or endpoint detaches the account
   from the report. Verify the source and reconnect the report to restore it.
5. Sign the exact bytes of a schema 2 payload with Ed25519. Base64-encode
   them and the signature separately as `payload` and `signature` in the
   package. Use a distinct package ID and stable entry IDs. The offer and
   report ID is `<package>.<entry>`. The gateway pins the SHA-256 fingerprints
   of the DER signing key and the payload. A publisher label is descriptive.
   Changing the trusted key requires a new review even for identical bytes.

#### Author a provider preset

A provider can publish an optional preset independently of its reader.
Use the same signing procedure and a separate entry. Each entry requests
exactly one capability. This complete payload uses the reviewed Tencent
Cloud enterprise preset in Guangzhou.

```json
{
  "schema": 2, "id": "tencent-enterprise", "publisher": "Example", "version": "1.0.0",
  "entries": [{
    "id": "guangzhou", "kind": "provider", "subtype": "subscription", "contract": 1,
    "name": "Enterprise Token Plan", "aliases": [], "vendor": "tencent-tokenhub", "product": "enterprise",
    "regions": ["china"], "terms": "https://cloud.tencent.com/document/product/1823/130659",
    "reviewed": "2026-01-01",
    "capabilities": {"inference": {"driver": "host-preset", "preset": "tencent-token-plan"}}
  }]
}
```

1. Build and sign the payload. Check the staged offer in `GET /admin/api/extensions`.
   Its `host_preset` supplies the plan, `openai-chat` protocol and endpoint
   `https://tokenhub.tencentmaas.com/plan/v3` from the host registry. A package
   cannot supply executable code, an address, a key, a login or extra headers.
   The host rejects an unsupported preset, region, terms URL or permission
   combination. Test with a missing signature, altered payload and extra
   permission. Check that each invalid file increments the rejected count and
   produces no offer. The reference tests are in `internal/extension/preset_test.go`
   and `internal/gateway/extension_binding_test.go`.
2. Review and install the entry, then choose **Connect subscription**.
   Installation sends no provider request and creates no account or model.
   A subscription draft created from this entry stores the selected plugin.
   For the API, include `subscription_preset` with the offer ID as `id` and
   the installed `activation` on the initial `prepare_subscription` write.
   Use the verification form to pass the `provider_plugin` object to the operator.
   It is also available in **Details → Plugin reference**. Check `id` (the offer ID),
   `origin`, `digest`,
   `version` and `activation`. Use the verified instance issuer `tencent-tokenhub`,
   product `enterprise`, region `china` and the approved terms above. Verify
   that the organization is entitled to use this exact target and the selected
   models. A subscription still needs a separate approval. A direct connection
   without a provider plugin uses its own agreement. Withdrawal preserves a
   preset account’s origin. Reapproving the same account still requires the
   selected plugin. To use a direct subscription, add it separately.
3. Before changing an installed preset review `dependencies[id].connections`
   and submit its `preview` with the current extension revision. Reload on a
   conflict. Disable stops new calls through this entry. Accepted calls can
   complete. Withdraw dependent approvals before removal.
4. To change versions, stage the signed package with the same identity and
   permission. Calls through a missing pinned artifact stop. Review the new
   version, terms and target. Send `action: "replace"` with the new digest,
   origin and acknowledgement, plus `previous` set to the installed digest.
   Detach any linked reports before replacing a reader. To roll back, stage
   the original artifact and repeat the review. Switching versions or enabling
   a preset creates a new activation. Update the deployment reference and
   approve the subscription again before sending new requests.

#### Example provider declaration

Save the signed envelope as `workspace-grants.tollarch.json`. The payload can
contain 1 to 32 entries. The host validates the whole package before offering
any entry. Keep the envelope within 32 KiB. The following is a synthetic
payload for a report that can be read without a provider account.

```json
{
  "schema": 2, "id": "workspace-grants", "publisher": "Example", "version": "2.0.0",
  "entries": [{
    "id": "usage", "kind": "provider", "subtype": "subscription", "contract": 1,
    "name": "Workspace credits", "aliases": ["Daily limits"],
    "vendor": "workspace", "product": "allowances", "regions": ["standalone"],
    "terms": "https://example.org/terms", "reviewed": "2026-12-27",
    "capabilities": {"usage.read": {"driver": "local-report-v1", "source": "export"}}
  }]
}
```

The source describes how the separate collector obtained the data (`export`
or `api`). Neither option grants network access. Unknown kinds, subtypes,
contracts, drivers, fields and extra permissions invalidate the package.
For each entry test a valid sample, a missing or stale report and a rejected
sample. Stage a replacement and confirm the previous installation is paused.
Restore the exact pinned artifact to roll back. A disabled entry stays disabled.
To choose a different version, disconnect its reports, remove the old entry
and review the replacement. These actions leave provider accounts unchanged.

A collector writes one report per distinct allowance and package. Replace it
atomically. Use a stable opaque `resource` for that allowance and UTC timestamps.
Here is a synthetic report with one reset grant shared by two windows.

```json
{
  "plugin": "workspace-grants.usage", "resource": "studio", "state": "ok",
  "observed_at": "2026-12-27T12:00:00Z", "valid_until": "2026-12-27T13:00:00Z",
  "overage": "off",
  "windows": [
    {"id": "daily", "kind": "fixed", "unit": "requests", "used": 60, "total": 100,
     "start": "2026-12-27T00:00:00Z", "end": "2026-12-28T00:00:00Z"},
    {"id": "rolling", "kind": "rolling", "unit": "credits", "used": 12, "total": 40,
     "next_restore": "2026-12-27T12:30:00Z"}
  ],
  "resets": [{"id": "gift", "count": 2, "available": true,
              "covers": ["daily", "rolling"], "expires_at": "2026-12-31T00:00:00Z"}]
}
```

The fixed window used 60% halfway through its period, 10 percentage points
ahead of an even pace. Two compatible observations one minute to one hour
apart support a recent rate and estimated depletion. These samples are local to
each process. A new period or a decrease in consumption breaks the comparison.
The two resets cover both windows, so the count is two. Omit `resets` for an
unknown count and send `[]` for a confirmed zero. A reset may be unavailable
until a condition is met. Expired grants are excluded.
`reset_count` counts unexpired grants once across all windows.
`available_resets` counts only currently usable resets. The latter is `null`
if a nonempty grant has unknown availability or the report omits grants. A `usage` window has no
known total. A `bonus` window can expire independently. Never infer available
credit from a stale or missing report.

#### Verify a shared allowance

1. Use an operator-approved collector. Set `origin` to `import`, `provider_api`
   or `local_estimate`. Only an explicit import or provider API
   report can advance or revoke a shared reading. A missing origin stays unknown. Preserve the supplier's
   observation time. An estimate is displayed separately and cannot advance
   a supplier's observation or determine how many accounts are ready.
2. Put the collector's opaque `entitlement_ref` in `instance.allowances` of
   the operator agreement for every account covered by that same entitlement.
   Verify the supplier, organization, product and region before approval.
   Each ID is a lowercase slug up to 64 characters. Never put supplier keys
   or personal identifiers in these fields. An unscoped daily report or a
   reading without a reliable entitlement can stand alone.
3. Select an approved account in **Connect report**. Put the corresponding
   `attribution.allowance_refs` value in the report as `allowance_ref`.
   Tollarch checks both identifiers against the approved agreement. Identical
   labels, account selection and a matching source name cannot prove ownership.
   A separate entitlement needs a separate source. The connected report
   pins the allowance reference. Reconnect to change it. A linked receipt
   has one billing subject. Split private account and shared organization
   balances into separate reports with separate entitlement IDs. A scoped
   allowance must match every approved consumer's account or project.
4. Check `reports[].models` for each model's `enabled`, `total`, `available`
   and binding `limit`. An unknown count is null. Duplicate credentials for
   one account and project count once. A second source for one verified
   allowance may point to the first in `shared_with`. The main view links
   to request history by `subscription_ids`. A fixed window supplies the
   request interval. A report can cover clients outside this gateway.

When an account draws on several resources, set `instance.limit_policy`
to `simultaneous` only if all apply together. Approve the revised agreement.
A verified exhausted window on any required resource blocks that consumer.
`limit.binding_source` identifies a different report when it supplies the
binding window. An incomplete set of readings cannot establish recovery.
If the relationship is unknown, omit the policy. Balances stay visible
and the model's available count stays unknown. Reports never enable a route.

Windows can specify a `scope` of `organization`, `project`, `account`, `model`
or `tool`. Use the corresponding reviewed `subject_ref` for account and
project limits, upstream names in `models`, and an opaque `tool` ID for tool
limits. Specify a timezone such as `Asia/Shanghai` and a `schedule` of
`calendar`, `anniversary` or `first_use` for a fixed or resetting window.
For a rolling window, set `rolling_seconds` only when the supplier states
the duration (1 second to 366 days). The next partial release alone does
not establish the duration. A `currency` unit also needs a three-letter currency code. Concurrency,
tokens, images, requests and credits remain separate. List the applicable
`debit_order` using `included`, `bonus`, `shared`, `prepaid`, `metered` and
`stop` in the supplier's actual order. A reported order never changes
spending permissions. Use `series` to identify a change of plan or period.

A reset can specify `usable` separately from `count`, `automatic`,
`restarts_period` and a supplier-confirmed `consumed_at`. The report keeps
expired batches in `expired_resets`. The model's `limit.covering_resets`
counts individual batches usable across every known blocking window.
Check `limit.recheck` for the latest known recovery boundary. A rolling
release may return only part of the allowance.

The gateway stores an observation timestamp and digests for each reader and
verified allowance. Repeated reads cannot extend the supplier deadline.
Disputed values at one time stay unavailable until a newer reading resolves
them. A reader failure affects only its own report. Send `state: unavailable`
with `withdrawn: true` only for supplier-confirmed loss of the exact
entitlement. That observation invalidates older balances even after its
display deadline. Absence from a different export cannot prove withdrawal.
No report grants access or enforces a spending limit.

### Account pools

**Providers → Account pools** saves named selections of existing accounts.
Adding, removing or regrouping accounts leaves routing, existing grants and
pricing unchanged. A missing account is flagged even when its ID has been
reused. To stop new subscription calls, withdraw approval on the account.
To pause all its models, use the provider's pause action. Pool membership
does not authorize cross-account scheduling or a paid backup.

`GET /admin/api/account-pools` returns `revision` and `pools`.
`POST /admin/api/account-pools` and `PUT /admin/api/account-pools/{id}` take
the list revision, `name` and `accounts` containing each account's `id` and
`revision`. `DELETE /admin/api/account-pools/{id}` takes the list revision.
Concurrent changes return a conflict. Refresh the list and review it again.

## 2. Model Inference Endpoints

All four wire protocols share one authorization check, resilient candidate router (health cooldowns + smooth weighted round-robin), and SQLite two-phase microdollar settlement.

| Method & Path | Wire Format | Auth Header | Notes |
|---|---|---|---|
| `POST /v1/chat/completions` | OpenAI Chat Completions (JSON & SSE `stream: true`) | `Authorization: Bearer <key>` | Lossless `DialectExt` + `RawFrame` projection on Chat upstreams and symmetric Canonical IR translation to Responses, Messages, and Gemini; supports `provider` routing (`order`, `only`, `ignore`, `allow_fallbacks`) |
| `POST /v1/responses` | OpenAI Responses (JSON & SSE `stream: true`) | `Authorization: Bearer <key>` | Lossless `DialectExt` + `RawFrame` projection on Responses upstreams and Canonical IR translation to Chat, Messages (Codex on Claude with `tollarch:rs1:` reasoning round-trip), and Gemini; rejects S7 shared-account stateful fields (`store: true`, `previous_response_id`, file IDs) before egress |
| `POST /v1/messages` | Anthropic Messages (JSON & SSE `stream: true`) | `x-api-key: <key>` or `Authorization: Bearer <key>` + `anthropic-version` | Lossless `DialectExt` + `RawFrame` projection on Anthropic upstreams (preserving native `thinking` / `redacted_thinking` & `cache_control`) and Canonical IR translation to Chat, Responses, and Gemini |
| `POST /v1/messages/count_tokens` | Anthropic Token Counting | `x-api-key: <key>` or `Authorization: Bearer <key>` | Estimates or forwards token counting for authorized models |
| `GET /v1/models` | OpenAI Model List | `Authorization: Bearer <key>` | Lists only models currently routable and authorized for the caller. Leaves out a model without a price when a call would be refused with `unpriced_model`: a limit of the member, a shared group limit or an amount of the key applies |
| `POST /v1beta/models/{model}:generateContent` | Google Gemini Native (JSON) | `x-goog-api-key: <key>` or `Authorization: Bearer <key>` | Lossless `DialectExt` projection on Gemini upstreams and Canonical IR translation to Chat, Responses, and Anthropic Messages; supports `<model>` and `<supplier>/<model>` addressing |
| `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` | Google Gemini Native (SSE) | `x-goog-api-key: <key>` or `Authorization: Bearer <key>` | Streams Gemini SSE frames across native Gemini and translated Chat/Responses/Messages upstreams; never replays after first output or reported usage |
| `POST /v1beta/models/{model}:countTokens` | Google Gemini Token Counting | `x-goog-api-key: <key>` or `Authorization: Bearer <key>` | Forwards native token counting for authorized Gemini models |
| `GET /v1beta/models` | Google Gemini Model List | `x-goog-api-key: <key>` or `Authorization: Bearer <key>` | Lists only authorized, routable models that support the native `gemini` protocol |

`POST /v1/chat/completions`, `POST /v1/responses`, `POST /v1/messages`, `POST /v1/messages/count_tokens`, `POST /v1/embeddings`, `POST /v1/rerank`, `POST /v1/decisions`, and `POST /v1beta/models/*` accept a single `Content-Encoding: gzip` (or `x-gzip`) or `identity` header. Wire bytes stay metered in `body_bytes`. Both wire and decoded bodies enforce the endpoint limit (16 MiB, 1 MiB for `/v1/decisions`, or 256 KiB in the public demo), and decoded bodies enforce a 100:1 expansion ratio bound above 64 KiB (`413 request_too_large`). Corrupt or truncated `gzip` payloads return `400 invalid_request`; unsupported, empty, malformed, or stacked encodings return `415 unsupported_content_encoding` with `Accept-Encoding: gzip`.

### Native Gemini request rules

- Send your personal key in the `x-goog-api-key` or `Authorization: Bearer` header. Any `/v1beta/*` request carrying a `?key=` query parameter (including an empty `?key=`) is rejected with `400` and an `X-Tollarch-Request-Id` before authentication so personal keys never appear in URLs or logs.
- `x-goog-api-key` is a data-plane credential only; sending it to `/admin/api/*` under `selfhost` returns `403`.
- Fields referencing provider-side account state (`cachedContent` / `cached_content`, `fileData` / `file_data`, and file/vector-store tool entries such as `fileSearch` or `retrieval`) are rejected with `400` and an `X-Tollarch-Request-Id` before egress. Duplicate JSON keys in the request body are rejected with `400`. Supply media inline via `inlineData` (subject to the model channel's input modality policy).
- Requests using server-hosted tools (such as `googleSearch`, `codeExecution`, or `urlContext`) are never replayed to standby deployments, and requests without a known charge bound are refused when a spend limit applies.
- Only `GET /v1beta/models`, `POST /v1beta/models/{model}:generateContent`, `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` (the `alt=sse` query parameter is required for streaming), and `POST /v1beta/models/{model}:countTokens` are accepted under `/v1beta/*`; other methods, paths, or actions return a `400`/`404`/`405` error with `X-Tollarch-Request-Id`.

### Routing & Diagnostic Headers

- `X-Tollarch-Session-Pin` is returned on every successful reply from a managed model. It is an opaque token that names neither the deployment nor the account. To keep a multi-turn session with signed or encrypted reasoning, or other provider-bound history, on the deployment that produced it, send the latest value back in `X-Tollarch-Channel` (or under its own name, `X-Tollarch-Session-Pin`). A pin is bound to the member and the public model, is valid for 24 hours and is renewed on each pinned success. It never grants access: authorization is checked before every attempt as usual. Pins are signed with a key derived from the session secret: without a stable session secret of at least 32 bytes, shared by every replica, a pin works only on the replica that issued it and ends when that replica restarts.
- A pin that cannot be used, because it is malformed, expired, issued to another member or model, or excluded by `provider.only` or `provider.ignore`, is refused with `400 invalid_session_pin` before anything is sent upstream. Administrators may also put a deployment ID of the requested model in `X-Tollarch-Channel`; members cannot. The refusal is recorded under its request ID like other model refusals.
- If the pinned deployment is later disabled, the pinned request gets `503 no_vendor` and nothing is sent; if the deployment is deleted or moved to another public model, the pin gets `400 invalid_session_pin`. Start a new conversation in either case.
- Provider-bound history sent to a public model with several deployments and no pin is refused with `400 session_pin_required`. Naming the supplier in `provider.only` or `<supplier>/<model>` does not satisfy it, because one supplier can have several accounts.
- `X-Tollarch-Request-Id` identifies the request for trace lookup. Following an upstream attempt, `X-Tollarch-Provider` identifies the supplier that served the response or produced the final upstream failure. `X-Tollarch-Fallback-From` lists suppliers of earlier failed attempts in attempt order, with duplicate IDs removed. Custom supplier IDs for subscriptions and prepaid pools can contain account names. Tollarch omits those IDs from supplier headers and per-supplier price lists. Responses refused before an upstream attempt have no supplier headers. When the gateway-wide member provider visibility setting (`show_providers`) is set to `false`, `X-Tollarch-Provider` and `X-Tollarch-Fallback-From` are omitted from all responses while `X-Tollarch-Request-Id` is always preserved.
- `X-Tollarch-Session-Id` or `X-Tollarch-Run-Id` says which task a request belongs to. Send one of them, once, with the same value for every request of the task: up to 4096 bytes, without spaces, control characters or commas. A value counts only for the member or service account that sends it, and Tollarch stores a keyed hash of it, not the value. An administrator can see the requests and the cost of the task under **Task sessions** and pause it. Requests with both headers, or with a value that is not valid, belong to no task.
- Without these headers, Tollarch uses the session that a client names itself: `conversation` in the body, the session of Claude Code (`X-Claude-Code-Session-Id` or `metadata.user_id`), `X-Opencode-Session-Id` of recent versions of OpenCode, and the session of Codex (`session_id` in `X-Codex-Turn-Metadata`, or else `Session-Id`, which versions before 0.131 call `session_id`), in this order. `prompt_cache_key` and headers for the cache, such as `X-Session-Affinity`, name no task, because independent runs can share them. A request without a task is charged and limited as usual, but it cannot be paused as part of one.

Tollarch reads task headers after authentication, before reading the body of a
model request, decision, embedding, rerank, audio, search, image or console
trial. If the upload stops or times out, its billing record keeps the caller's
billing group and any task ID from the headers. Filter the billing report or
CSV by `run_id` to find the request with a zero charge. A marker sent only
in the body cannot identify an incomplete upload.

After a complete upload, model generation and decisions routed through a
generation model also check the body for client session markers. For example,
if the only markers are two different Claude Code session IDs in the header
and metadata, a complete request has no task. An incomplete upload keeps
the header's task.
Native decisions, embeddings, rerank, audio, search, images, HTTP skill reads
and `POST /mcp` use only headers. Token counting checks headers and body
markers after decoding. Failed uploads to `POST /mcp` and token counting
endpoints leave no billing record.

The **Task sessions** view includes recorded image generation, MCP tool calls and
skill reads when they carry the task marker. Each step has its own request ID,
time and charge status. The list shows the model name when a task also has
model requests. A task with only image, MCP or skill steps cannot start a pause.
A model request or web search can make the task eligible for a pause.

If a model request fails during upload, it adds no step to **Task sessions**.
It cannot start a session on its own. You can still pause or resume an
existing session that includes the same task ID.

The request body's `provider` object uses supplier IDs for `only`, `ignore`
and `order`. A supplier ID has 2 to 32 lowercase letters, digits or hyphens;
any other value is refused with `400 invalid_provider_id` before routing. `only` restricts the eligible suppliers, `ignore` excludes
suppliers, and `order` expresses a preference within a managed priority tier.
All eligible accounts of a matching supplier can serve the request.
`allow_fallbacks: false` limits Tollarch to one candidate. When `show_providers` is `false`, any request body carrying a `provider` field is rejected before egress with `400 provider_routing_disabled` without disclosing candidate existence.

A managed model can also be addressed as `<supplier>/<model>`. This keeps the
public model's authorization and usage aggregation, while restricting routing
and any permitted failover to enabled accounts with that supplier ID. The
ledger's `requested_model` retains the caller's original spelling.
`provider.only` and `provider.ignore` are intersected with the named supplier;
an empty intersection returns `400 provider_conflict`. `allow_fallbacks: true`
does not widen the candidate set beyond the named supplier, and
`allow_fallbacks: false` still prevents a second attempt. A session pin for a
deployment outside the named supplier returns `400 invalid_session_pin`.
Unknown supplier-qualified names have the same response as other unknown model
names. When `show_providers` is `false`, `<supplier>/<model>` addressing is
disabled and returns the exact same error status and message as an unknown
model across all inference and portal try endpoints. `/v1/models` continues to list only the existing canonical model IDs.
Saving an account or route whose supplier-qualified name collides with a static
plugin model is rejected with the conflicting name in the validation message.

**Breaking change.** Replace internal account and deployment IDs in
`provider.only`, `provider.ignore` and `provider.order` with supplier IDs.
The two supplier response headers now return supplier IDs.

### Gateway error codes

OpenAI endpoints use an `error` object with `message`, `type`, `param` and `code`. Anthropic endpoints keep the top-level `type: "error"` and the protocol-specific `error.type`. Catalog responses add `error.code` where needed, `error.next_step` and the Tollarch `request_id` at the top level and inside `error`. Use `code` for program logic. `message` includes the next step for clients that only display that field. Set `Accept-Language` to `zh` or `en`; English is the default.

Every model API error response (across OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, and Gemini native formats, including errors returned before a stream starts) says what a client can do next:

- **`X-Should-Retry`** says whether to send the same request again. The OpenAI and Anthropic SDKs and Claude Code obey it.
  - `true`: no provider accepted the request, and waiting is enough.
  - `false`: a provider accepted the request, may have begun an answer or reported usage, so a second one could run and cost twice; or the answer stays the same until somebody changes something.
  - No header: Tollarch cannot tell. The client decides by the HTTP status, as with any other API; the SDKs send 408, 409, 429 and every 5xx again. The table [Depends on what happened](#depends-on-what-happened) gives the reason for each such case.
- **`Retry-After`** is the number of seconds to wait, whenever Tollarch knows it: a provider named it, the services rest, too many requests run at once, or a daily limit or a pause ends at a known time. An HTTP date from a provider is passed on as it is. A `false` comes with a time in one case only: `quota_exhausted` and `session_paused` end later than an automatic retry should wait, which is more than five minutes. Send the request again after that time.
- **`X-Tollarch-Request-Id`** is the unique identifier for trace lookup.

When a caller supplies an unknown model name, Tollarch responds with `400 invalid_request` and `There is no model "<name>".` (localized to `zh-CN` when requested). If a close match exists among models and fixed names the caller is entitled to use and that are currently available, the message appends `Did you mean "<candidate>"?`. Suggestions never include unentitled or unavailable models. While provider names are hidden from members, a suggestion never holds one. A model that exists but is not open to the caller gets `403 not_entitled`, which leads members to **Models & limits**, where they can ask for access. The exception is a model of the configuration file that is asked for without its provider: it gets the answer of an unknown name.

#### Worth sending again (`X-Should-Retry: true`)

| HTTP status | `error.code` | `Retry-After` | When it applies |
|---|---|---|---|
| 408 | `upload_incomplete` | — | The request body did not arrive completely, or took too long. This also holds when the part that arrived is a complete request, for example complete JSON or a complete audio form. No provider was called. |
| 409 | `reservation_released` | — | An administrator released this request's spending hold, so its remaining attempts are refused before egress. Send a new request. |
| 429 | `principal_rate_limited` | Yes | Too many requests are running at the same time. Wait for active requests to finish. |
| 429 | `batch_throttled` | Yes | Remaining model capacity is reserved for interactive sessions. Wait until capacity resets. |
| 503 | `rate_limited` | Yes | All eligible services are temporarily paused. Wait until the estimated recovery time. |
| 503 | `ledger_unavailable` | — | Tollarch could not read its own records: the key or session, its limits and permissions, or its usage. |
| 429 | `public_demo_visitor_limit` | Yes | This address has used its share of public demo traffic. Try again at 00:00 UTC. |
| 503 | `public_demo_day_limit` | Yes | The public demo has used its daily traffic allowance. Try again at 00:00 UTC. |

`401` means that the store was read and does not accept the caller. While the store cannot be read, every key gets `503 ledger_unavailable`, keys of the configuration file too, and nothing is sent to a provider. The same goes for the console: a session stays valid and works again afterwards, unless its owner signs out, and `POST /auth/password/login` does not count the attempt as wrong. Requests to `/api/v1/*` with a token or key get `503 store_unavailable`. The log of the gateway has the reason.

Before sending a model request to another provider, Tollarch checks the key or console session again. An expired key or session stops the request. For text generation, embeddings and reranking, Tollarch also checks the current spending limits before each attempt. Audio requests check those limits once, at the start.

For embeddings and reranking, Tollarch uses the price it read before sending the request to calculate both the hold and the final charge. Under a spending limit it reserves enough for the full input. Reranking counts the query once per document, even if you ask for only the top result. If Tollarch cannot bound the cost, it refuses the request before sending it. If the provider reports additional units with no known price, the cost stays pending.

#### Depends on what happened

| HTTP status | `error.code` | What happened | `X-Should-Retry` |
|---|---|---|---|
| 502, or the provider's status | `upstream_error` | A provider answered 429, or gave the answer that it documents for "overloaded", without usage | `true`, with the provider's `Retry-After` |
| 502 | `upstream_error` | No provider could be reached | `true` |
| 502, or the provider's status | `upstream_error` | A provider accepted the request (HTTP 2xx), but its answer broke off, is too large or cannot be read; or it reported usage for the failed request. This holds for embeddings, rerank, audio, decisions and token counts too | `false` |
| 400, 402, 413 or 422 | `upstream_error` | A provider refused the content of the request, or its account has no credit left (402) | `false`; no client sends these again on its own |
| 429 | `upstream_error` | The provider account has no credit left | Not sent: another account may take the next request, or an administrator has to act |
| 408, 409 and others | `upstream_error` | The provider's answer does not say whether trying again helps | Not sent |
| 502, or the provider's status | `upstream_error` | A request for embeddings, rerank or audio, or a token count in the Anthropic format, got a server error or no answer. A second one leaves nothing behind at the provider, so the client may choose | Not sent |
| 5xx | `upstream_error` | A provider from a configuration file failed. Tollarch itself tries the next one after such an answer | Not sent, whatever the next provider answers short of accepting the request |
| 502 | `upstream_credential_rejected`, `upstream_forbidden`, `upstream_model_unavailable` | The provider refused the account, its access or the model | Not sent: another account may take the next request, or an administrator has to act |
| 503 | `no_vendor` | The settings of the service changed while the request was on its way to it | `true` |
| 503 | `no_vendor` | No service is available for this request | Not sent: Tollarch does not know when one is back |
| 503 | `guardrail_policy_unavailable` | Tollarch could not read the policy for this attempt | `true` if no earlier attempt suggests acceptance. Accepted counts and reported usage mean `false`. An inconclusive server error can leave the header absent |
| 503 | `guardrail_policy_unavailable` | The saved guardrail policy is damaged | `false`: every request is refused until an administrator replaces the policy |
| 200 | `server_error`, `rate_limit_exceeded`, `server_overloaded`, `invalid_api_key`, `insufficient_permissions` | The provider failed after the answer had begun. The code is in the event `response.failed` or `error` of an OpenAI Responses stream. `invalid_api_key` means the provider account, not the personal key | Not sent: the headers left before the failure. What arrived may have been charged |

**If Tollarch tried several providers**, read both headers together. Tollarch withholds raw provider error bodies.

- **Do not resend** after acceptance, reported usage or an unknown outcome. A server error alone can leave the decision to the client.
- **Wait** if an eligible provider was busy and the next model failed a check such as pricing. If the first provider said `429` with **7 seconds** and the next said `401` with a day, the wait is **7 seconds**. A missing wait stays missing.
- **Change the request or limit** if the same policy blocks every provider or the caller cannot afford any model.

#### Change something first (`X-Should-Retry: false`)

| HTTP status | `error.code` | `Retry-After` | When it applies |
|---|---|---|---|
| 400 | `secret_detected` | Only on `true` | Tollarch blocked this attempt. An earlier provider may have received the request. If only this route is blocked, an eligible provider that was busy can still give `true` and its own delay. For a native count, only an earlier private route can justify waiting after a route-specific guardrail refusal. A key found by the counting scan blocks every route, including private ones. |
| 400 | `invalid_request` | — | The request body is invalid, or the model name is unknown or unavailable. |
| 400 | `request_cost_unbounded` | — | A spending limit applies, but Tollarch could not estimate the maximum cost. For gateway search, ask an administrator to check the search price. For model requests, set an output token limit, simplify the input or remove tools without a known maximum cost. |
| 400 | `unsupported_request_format` | — | Tollarch cannot translate this request to a format the model accepts. |
| 400 | `invalid_session_pin`, `session_pin_required` | — | The session pin cannot be used for this request, or provider-bound history needs the pin from the reply that produced it. |
| 400 | `provider_conflict` | — | The supplier named in the model is excluded by `provider.only` or `provider.ignore`. |
| 400 | `provider_routing_disabled` | — | This installation does not let requests choose a supplier. Remove `provider`. |
| 400 | `invalid_provider_field_type`, `empty_provider_field`, `unknown_provider_field`, `too_many_provider_entries`, `invalid_provider_id`, `duplicate_provider_entry`, `conflicting_provider_filters` | — | The `provider` object is not valid. The message names the field. |
| 400 | `invalid_request_error` | — | A field of the request has a wrong type or value. `error.param` names it. |
| 400 | `context_length_exceeded` | — | The conversation is longer than the model can read. The Anthropic and Gemini formats have no such code; their message says it. |
| 400 | `max_tokens_required` | — | A Responses request to a model of the Anthropic format needs `max_output_tokens`. |
| 400 | `unsupported_feature`, `unsupported_parameter` | — | The model's API format has no equivalent for a field of the request, or the model does not accept it. `error.param` names it. |
| 400 | `conflicting_token_limits` | — | The request sets both `max_tokens` and `max_completion_tokens`. |
| 400 | `invalid_reasoning_effort`, `unsupported_reasoning_effort`, `conflicting_reasoning_controls` | — | The reasoning effort is unknown, thinking cannot be turned off for this model, or two settings contradict each other. |
| 400 | `unsupported_model_input`, `image_input_disabled` | — | The model does not accept part of the request input, or image input is disabled for this model. |
| 400 | `video_input_disabled` | — | Video input is turned off for this model. |
| 400 | `video_link_unsupported` | — | The address of a video is not a public web link, or it names an uploaded file. Use an `http` or `https` address that is open to everyone and holds no user name, or put the clip into the request as base64 data. A signed link is a public link. |
| 400 | `video_type_unsupported` | — | The clip is not base64 data with a video type. |
| 401 | `unauthenticated` | — | The session or key is missing or invalid, the key has been revoked, or the account is disabled. |
| 402 | `budget_exhausted` | — | The spending budget has been reached. The message shows spent and limit in the original currency, each to two decimal places, except for a shared group limit. When a request with a video can cost more than a whole limit, the message shows both amounts instead, and `resets_at` is missing, because waiting does not help. Or spending is paused, and `error.reason` is `paused`. |
| 403 | `public_demo_not_available` | — | The [public demo](demo.md#public-demo) refuses actions outside its allowed routes, changes that lock out demo users and destinations other than simulated providers. Use a demo key for `/v1/*` and `/mcp`. |
| 403 | `public_demo_full` | — | The public demo has no room for another key or group, or for more changes until its next reset. |
| 403 | `not_entitled` | — | The caller does not have access. |
| 403 | `zdr_policy_blocked` | — | No zero-data-retention service is available for this request. |
| 404 | `not_found` | — | The selected limits settings target is unavailable. Refresh the list before retrying. |
| 404 | `experimental_capability_hub_disabled` | — | MCP and image generation are turned off on this installation. |
| 409 | `conflict` | — | The limits settings revision is stale. Reload the settings before reapplying the change. |
| 413 | `request_too_large` | — | The request body exceeds the size limit. |
| 413 | `video_too_large` | — | The clip is larger than 8 MiB. |
| 415 | `unsupported_content_encoding` | — | The `Content-Encoding` header is not supported on this endpoint. Send the body uncompressed or compressed with `gzip`. |
| 429 | `quota_exhausted` | Yes | The daily usage limit has been reached. `true` in the last five minutes before the reset. |
| 429 | `session_paused` | Yes | This task is paused and no request was sent to the provider. `true` in the last five minutes of the pause. |
| 502 | `upstream_outcome_unknown` | — | A provider may have accepted the request, but its answer broke off or was unclear. It may have run and been charged. |
| 502 | `incompatible_tool_history` | — | The provider refused the thinking and tool history of the conversation after it had accepted the request. |
| 502 | `invalid_decision_output` | — | The model answered `POST /v1/decisions` in the wrong form, and the answer was charged. |
| 503 | `unpriced_model` | — | An applicable spend limit requires a model price. Ask an administrator to set a price. |
| 503 | `missing_exchange_rate` | — | A fixed exchange rate needed to check the budget is missing. Ask an administrator to add the rate in Settings. |
| 503 | `guardrail_policy_unusable` | — | The saved guardrail policy is damaged. Only `GET /admin/api/guardrails` answers with this code. |
| 503 | `setup_required` | — | Tollarch setup is incomplete. |

Budget, daily quota and cooldown refusals include `error.limit_source` (for example, `group.month`, `group.day` or `provider.cooldown`) and `error.resets_at` (RFC 3339). Budget refusals provide the reset time without a `Retry-After` header; clients should let the caller decide whether to wait or ask an administrator to adjust the budget.

The source of a budget refusal is `person`, `group` (the limit per member), `everyone` or `group_pool` (the shared group limit), followed by `.day`, `.week` or `.month`. The refusal of a shared group limit has no amounts, because they tell what other members spent; only a video that can cost more than the whole limit names that limit. The limit of a key is `key.total`; it never resets, so `error.resets_at` is absent. While spending is paused, `error.reason` is `paused` and `error.resets_at` is absent, because only an administrator ends a pause. A pause is reported before any other limit and before a missing price or exchange rate.

For `unsupported_request_format`, the message names the unsupported request item when it can be safely identified. OpenAI responses also put the associated request field in `error.param` when available; otherwise `param` is `null`.

**Request lookup:** Use `X-Tollarch-Request-Id` to find recorded model refusals such as budget exhaustion in member usage or the administrator's Requests page. Authentication failures, unknown model names that cannot be resolved, malformed bodies rejected before recording, and setup refusals receive a response ID but have no usage or Requests entry. Errors handled outside the catalog, such as a failure after a stream starts, may have a different response shape.

---

### Provider-hosted web search

Tollarch includes built-in catalog pricing rules for verified direct supplier endpoints:

| Supplier | Protocol | Tool(s) | Unit & price | Wire cap field | Default cap |
| --- | --- | --- | --- | --- | --- |
| [Anthropic](https://platform.claude.com/docs/en/agents-and-tools/tool-use/web-search-tool) | `anthropic` | `web_search_20250305`, `web_search_20260209`, `web_search_20260318` | `per_call`, `$0.01` (`$10 / 1,000`, USD) | `max_uses` | `8` |
| [OpenAI](https://developers.openai.com/api/docs/guides/tools-web-search) | `openai-responses` | `web_search` | `per_call`, `$0.01` (`$10 / 1,000`, USD) | `max_tool_calls` | `8` |
| [DeepSeek](https://api-docs.deepseek.com/) | `openai-responses` | `web_search` | `per_call`, `$0` (explicit USD) | `max_tool_calls` | `8` |
| [Gemini](https://ai.google.dev/gemini-api/docs/pricing) | `gemini` | `google_search` | `per_query`, `$0.014` (`$14 / 1,000`, USD) | none | `10` |
| [Alibaba Cloud Model Studio (China)](https://help.aliyun.com/zh/model-studio/web-search) (`alibaba-cn`, `alibaba-coding-plan-cn`) | `openai-chat` | `enable_search` | `per_call`, `¥0.004` (`¥4 / 1,000`, CNY) | none | `10` |

Sources checked 2026-12-30. Global Alibaba Cloud endpoints stay unpriced by default. The account’s cost factor applies to catalog search fees just as it does to tokens. Subscription and free-pool accounts settle search at zero marginal charge.

Administrators can also set a per-deployment or per-account `rate_card.search_per_call_microdollars` override (for Gemini `google_search`, the override applies per query, matching `per_query` billing). On custom `openai-responses` relays with a search rate override, Tollarch injects `max_tool_calls` under spending limits; the relay must honor that field to prevent overdraft.

When a spending limit applies, Tollarch allows recognized, priced, same-protocol hosted search tools using a bounded pessimistic hold:

`hold = token_hold(base_input + cap × context_buffer_tokens_per_search, output, copies) + cap × copies × unit_fee`

- For wire-capped tools (`max_uses`, `max_tool_calls`), Tollarch honors a caller-supplied cap up to `hosted_search.max_cap`, or injects `default_cap` only when a spending limit holds the request.
- For non-wire-capped tools (`google_search`, `enable_search`), Tollarch reserves using the empirical default cap (`10`, or `hosted_search.default_cap`) when `hosted_search.strict_zero_overdraft` is `false` (default), or refuses with `400 request_cost_unbounded` when `true`. On Bailian, `search_options` can affect actual upstream call counts, so enable `strict_zero_overdraft` if you require a hard provider-enforced cap.
- Token rates and positive search fees must share the same currency; mismatches fail closed with `400 request_cost_unbounded`.
- Automatic search models (`sonar`, `sonar-*`, `:online`, `openrouter/fusion`, `openrouter/fusion-*`, `gpt-4o-search`, `gpt-4o-mini-search`, `gpt-5-search-api`, `*-search-api`, `*-search-preview`), unpriced relays or tool versions (such as `web_search_preview`), mixed or vendor-specific search declarations, server-state handles, remote MCP servers, and cross-protocol search requests are refused with `400 request_cost_unbounded`. Use `POST /v1/search` with a group grant for lower cost, cross-model use, or failover.
- Once a hosted search attempt leaves the gateway, Tollarch never replays or fails over to another candidate.

Configure bounds under `hosted_search` in YAML or via environment variables:

| Setting (YAML / env) | Default | Allowed range |
| --- | --- | --- |
| `hosted_search.default_cap` / `TOLLARCH_HOSTED_SEARCH_DEFAULT_CAP` | `8` (wire-capped) / `10` (non-wire-capped) | `1`–`max_cap` |
| `hosted_search.max_cap` / `TOLLARCH_HOSTED_SEARCH_MAX_CAP` | `20` | `1`–`100` |
| `hosted_search.context_buffer_tokens_per_search` / `TOLLARCH_HOSTED_SEARCH_CONTEXT_BUFFER_TOKENS` | `8192` | `0`–`262144` |
| `hosted_search.strict_zero_overdraft` / `TOLLARCH_HOSTED_SEARCH_STRICT_ZERO_OVERDRAFT` | `false` | `true` / `false` |

Anthropic Messages reports a cumulative `usage.server_tool_use.web_search_requests`. OpenAI Responses reports completed `web_search_call` items with action `search` (repeated item IDs count once). Gemini extracts the query count from `groundingMetadata.webSearchQueries` without storing query text.

A missing report, a relay without a price, or an unsupported price leaves a separate `unpriced_search_fee` marker in the dimensions. When token costs are settled, `charge`, `cost_status` and the billing CSV’s `x_tollarch_charge` show that marker. Otherwise they describe the missing token usage or price. Known token costs still count toward limits. Totals count these requests among incomplete costs. On an interrupted stream, reported searches still contribute to the subtotal. A zero at the start of a Messages stream needs a final `message_stop`. If some Responses search calls failed or lack an action, Tollarch charges the completed searches and flags the missing fee. Opening a page or finding text on it adds no search fee. A complete Responses output without a `web_search_call` and a complete Messages reply with `server_tool_use: null` also count as zero. In management request records, read `cost_status` even when `cost_pending` is false. The value `unpriced_search_fee` means the settled amount excludes the search fee.

## 3. Member Self-Inspection, Tools, MCP & Skills

| Method & Path | Purpose |
|---|---|
| `GET /v1/me/limits` | Returns caller identity, key metadata, allowed models, the existing soft monthly spend summary, and an array of effective personal, group and everyone spend `limits` (not shared group limits or the key's own limit). |
| `GET /portal/api/me/limits` | Returns the caller's effective spend limits, including shared group limits (and the key's own limit when called with a personal key). Accepts a browser session or a personal member key (`tla_...`). |
| `POST /mcp` (`GET` / `DELETE` `/mcp`) | Streamable HTTP MCP endpoint aggregating all granted category tools and upstream MCP servers (`<server>__<tool>`). Switches to on-demand `find_tools` / `call_tool` above 40 tools. An incomplete body returns **`408`**. A body over 4 MiB returns **`413`**. Both responses carry `X-Tollarch-Request-Id` and a plain-text message. No tool runs. |
| `POST /v1/search` | Counts toward the same task and respects its pause when sent with the same session or run header. Executes `web-search@1` (`query`, `max_results`, `depth`, `time_range`, `include_domains`) across configured search vendors. Under a spending limit, each attempt needs a reservation for its maximum charge. An unknown maximum returns `400 request_cost_unbounded`. Only a confirmed refusal or a failure before sending permits fallback. An uncertain outcome keeps its hold and returns `502 upstream_outcome_unknown` with `X-Should-Retry: false`. Tollarch skips a vendor with no price or exchange rate if a limit needs it. [Tavily Search](https://docs.tavily.com/documentation/api-reference/endpoint/search) (checked 2026-12-27) does not guarantee that 432 and 433 are free. Both stop fallback, as do 500 and lost replies. A complete refusal such as 400, 401, 403, 422 or 429 without usage or results allows another vendor. |
| `POST /v1/images/generations` | Executes `image-generation@1` (`prompt`, `size`, `n`, `reference_images`, `output_format`) and meters input/output images by tier. |
| `GET /.well-known/agent-skills/index.json` | RFC 8615 Agent Skills discovery index with `sha256:` content digests (`agentskills.io` compatible). |
| `GET /v1/skills` | Lists authorized `SKILL.md` packages for the caller. |
| `GET /v1/skills/{id}` | Reads a skill's `SKILL.md` manifest and file list (metered). |
| `GET /v1/skills/{id}/files/{path...}` | Downloads a supporting file inside an authorized skill folder. |
| `GET /v1/skills.tar.gz` | Downloads all authorized skills as a `.tar.gz` archive. |
| `GET /v1/skills/pull.sh` | Shell installer (`curl -fsSL .../v1/skills/pull.sh \| TOLLARCH_API_KEY=... sh`) syncing authorized skills into `~/.claude/skills` and `~/.agents/skills`. |

A task pause also covers skill reads carrying the same caller's task marker.
The API and portal return `429 session_paused` for an authorized skill and
its files. This also applies to an archive that contains authorized skills.
With no authorized skills, the archive stays empty. MCP `get_skill` returns a tool error with a request
ID. A refused read returns no file and costs nothing. A blocked archive has
one refusal record under the first authorized skill in the download.
Listing authorized skills still works.

---

### Spend limits

In the `GET /v1/me/limits` response, each entry in `limits` has `layer` (`person`, `group` or `everyone`), `period`, `currency`, `source` (`personal`, the group ID or `everyone`), `label` (the group name, for `group`), `limit`, `spent`, `held`, `remaining`, `unpriced_requests`, `used_is_lower_bound`, and RFC 3339 `starts_at` and `resets_at`, between which requests count. It returns only the limit of the person, the group or everyone—never shared group limits (`group_pool`) or the limit of the key (`key`). `not_counted` has what the person spent in the period that counts toward no limit, as an amount for each currency in whole units; it is absent when there is none. The four amounts are integers in millionths of the entry's currency. Unknown amounts are `null`. The endpoint uses only the authenticated caller's limits and usage. The existing monthly fields continue to report the legacy summary, for the month of the limits.

`GET /portal/api/me/limits` returns a single `limits` array with the same entries except for `source`, plus any enabled shared group limits (`group_pool`) and, when called with a personal key that has its own limit, that key's limit (`key`). On a `group` or `group_pool` entry, `default_group: true` lets the portal translate the label of the built-in group when the gateway has confirmed it has no saved name. If the field is absent, use the supplied label, even if it reads `selfhost`. The field is absent from `GET /v1/me/limits`. The portal always uses the authenticated caller and ignores any `user` query parameter. Anonymous requests receive `401`, and mixing a session cookie with an API key header receives `403`. When spending is paused for the person or the group, or the default for everyone is zero, and shared group limits cannot be read, it still returns `200` with only that entry and `"shared_limits_unknown": true`. Responses carry `Cache-Control: no-store` and `X-Tollarch-Request-Id`.

An empty array means no spend limit applies. A positive `remaining` amount may still be too small to reserve the estimated maximum cost of the next request.

| Limit | Whose requests count? |
|---|---|
| Member | The member's own requests. To match unknown costs in `GET /portal/api/usage`, use `cost=uncounted`, `from=starts_at` and `to=resets_at` with the actual timestamps. |
| Shared group (`group_pool`) | All current members and service accounts in the group, including disabled accounts. This scope applies to both amounts and counts. |
| Key (`key`) | Lifetime spend of this key, with no `starts_at`. Holds also count against every key of the member while a request has no record, or if a legacy record has only a key name. |

**Admin provider tests** appear in the ledger separately. Their costs do not count toward personal or shared group limits. These tests are excluded from `unpriced_requests`.

**Unknown costs.** `unpriced_requests` counts finished requests whose costs remain unknown. It excludes running requests, exempt model calls and calls that could not have been charged. See [Known and unknown costs](#known-and-unknown-costs).

- When these requests exist, `spent` excludes them and is a lower bound. Both `held` and `remaining` reflect live holds.
- Holds normally expire 24 hours after the request starts. Running requests renew them. A client cancellation with no reported usage and an unknown cost leaves a hold for two minutes after the request ends.
- If any finished request with an unknown cost no longer holds money, `used_is_lower_bound` is `true` and `remaining` is an upper bound.
- A missing exchange rate leaves `spent`, `held` and `remaining` unknown.
- A failed policy or ledger read returns `503 ledger_unavailable`. This includes calls subject to a shared limit when the gateway cannot determine group membership.

| Admin endpoint (`GET` and `PUT`) | JSON returned by `GET` and accepted by `PUT` |
|---|---|
| `/admin/api/limits/everyone` | `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":500000000}]}` |
| `/admin/api/limits/groups/{group}` | `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":5000000}]}`; `GET` adds `"paused":false` |
| `/admin/api/limits/members/{user}` | `{"revision":0,"limits":[{"period":"weekly","currency":"USD","amount":20000000}]}`; `GET` adds `"paused":false` |
| `/admin/api/limits/models/{model}` | `{"revision":0,"quota_exempt":false}` |
| `/admin/api/limits/settings` | `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14},"display_currency":"USD"}}` |

Use an admin session. Each `PUT` replaces the target's entire document, returns its new revision, and writes one audit event in the same transaction. Start with `GET` and use its `revision`. A stale revision returns `409` without saving or auditing the write.

YAML `groups.<group>.budget` supplies one `monthly` limit per positive configured amount. A YAML budget of `0` means no limit. A runtime `amount: 0` blocks every call subject to the limit. Runtime amounts are integers from `0` through `9007199254740991`. Use `USD` or an uppercase currency code that has a fixed exchange rate in the active settings. A group or member write with a missing rate returns `400`.

`exchange_rates` gives USD per one unit of each other currency, for example `"CNY": 0.14`. `display_currency` is `USD` or a currency that has a rate; it only changes how the console shows amounts. A write that omits `display_currency` keeps the saved value, and one that names a currency without a rate returns `400`. `GET /portal/api/me` returns the active setting as `"currency":{"display":"USD","rates":{"CNY":0.14}}`.

A route price (`rate_card`) is stored in the currency the administrator entered, such as `USD` or `CNY`; saved prices are never converted or rewritten. When a request settles, Tollarch converts its cost to USD at the rate in force at that moment and stores the original currency, the original amount and the rate with the row. A later rate change never changes a settled row, and limits count a settled row at its stored rate. A priced request whose currency has no rate stays in its own currency and is never added to USD totals. Under a spend limit, a route whose price, maximum charge or limit currency needs a missing rate is refused before it is sent with `503 missing_exchange_rate`. A cost of zero, such as that of a subscription, needs no rate in any currency.

One rule decides the token price of a managed model for holds, settlement, the console, the member's model list and exports. The first source that knows both the input and the output price applies, and `price_source` in the ledger, the billing CSV and the admin API names it:

| Order | `price_source` | Price |
| --- | --- | --- |
| 1 | `rate_card` | Set by an administrator for the route, or else for the account. The one of the account does not count for a route with a chosen official price, nor while the account charges official prices. Nothing else changes it. The ledger and the billing CSV also use it for a price that contains the cost factor of the account |
| 2 | `official:<list>` | The price that the maker of the model publishes, after an administrator chose it for the model or stated that the [account charges official prices](#an-account-that-charges-official-prices). A choice for the model comes first. `<list>` is the maker's list in the public catalog, such as `official:openai` |
| 3 | `provider` | Stated by the provider's own model list. `read_at` is when the list was read |
| 4 | `catalog` | The public catalog, bundled or synced. `read_at` is the date of the catalog; a price in another currency than USD has none |
| 5 | `base_model` | The price of another model of the same provider, after an administrator accepted it. `base_model` names it |
| 6 | `unknown` | None of them. The cost stays unknown |

An official price is a link to an entry of the catalog, not a copy: a change of the catalog changes the price of later requests. It never applies without a choice for the model or for the account, because a reseller can charge another amount. It is always the peak price, contains the cost factor of the account and keeps its name when it does. When an entry that was chosen for a model leaves the catalog, the price is unknown, and no other source takes its place. A model that an account matched by itself goes on with the next source, which can have another amount and currency. Nothing announces that; the `source` of the route and `price_source` in the ledger and the billing CSV show it. `catalog:<list>` stands for a link to a list that is not the maker's; only the upgrade from a version without official prices creates one. The part of a model name before `/`, as in `google/gemini-2.5-pro`, does not choose a list, except on an [account that charges official prices](#an-account-that-charges-official-prices) when it is the maker of the model.

A provider's list is used only where the provider documents its prices with their currency: OpenRouter. A price with an unknown unit, billing item or condition, such as an hour of the day, is unknown as a whole, and the catalog's price applies. Reading the list again changes the price of later requests only; a failed read, or a list that no longer states a price, keeps the last one. A changed price is written to the change history as `list_price` and `list_cache_price`. For an account that charges official prices, a daily refresh of its model list also writes the makers' changes, as `official_list_price` (input and output), `official_list_cache_price` (ordinary reads and writes) and `official_list_explicit_cache_price` (explicit reads and one-hour writes), in the currency of the source quote. Cache prices that the list leaves out come from the catalog only when both state the same input and output prices. A price is in USD unless the account asks for another currency that the catalog has.

Some catalog prices depend on the hour, for example those of DeepSeek. The price is then the peak price, and `off_peak` in `model_summaries` holds the `peak` hours in UTC, the calendar of public `holidays` that count as off-peak, the factors in basis points and a `label` in English and Chinese. A request is settled by the time its response ended, and its hold uses the peak price. A settled request keeps its cost.

In `model_summaries`, `price`, `off_peak`, `supplier_status` and `supplier_note` describe one supplier of the model, and `first_supplier` names it by `connection_id` and `upstream_model`. It is the first supplier in routing order that is on and that no setting stops, such as a missing key; it stays the same while requests pass over it for a time. A format that is off does not count for the order. `suppliers` lists the suppliers of each model in that order. `health_verdict` sums them up for each provider account (see [Health of the providers](#health-of-the-providers)).

The bundled catalog holds the price of a standard request: no batch, the standard service tier, the provider's global endpoint. A model whose price depends on a condition that Tollarch does not know has no price. An announced price applies from its date on, 00:00 UTC. A synced catalog in the models.dev v1 format cannot state hours, announced prices and some models. For those, the bundled price stays; an entry with its own `off_peak` or `prices` replaces it.

A price of zero for input and output counts only when it is declared: the model ID contains the word `free`, or `internal/catalog/free_models.json` lists the model with the page that says so. Price lists also have a zero for a fee by song, second or request, for a router, and for a price they do not know. The rule covers OpenRouter's list, the bundled catalog and a synced catalog, except providers that the bundled catalog does not have. In OpenRouter's list, a zero for the output alone counts for embeddings, reranking and decisions.

`POST /admin/api/models/rename` takes `model` (old name), `name` (new name), `routes` (every route with its `id` and `revision`), and `fixed_names` (every fixed name that uses the old name as primary or fallback, even when `update_fixed_names` is false). An omitted list counts as empty. Set `update_fixed_names` to true to repoint these names and `merge` to true to join an existing model. Success returns `{"ok":true,"name":"new-name"}`. A different list returns 409 with `error.code` set to `fixed_names_changed`, the current list in `error.fixed_names` and the request ID in `error.request_id`. Nothing is saved. Review the names before trying again. A 409 with `error.code` set to `model_name_taken` asks for confirmation before merging. A 409 with `error.type` set to `conflict` and no code means the routes or their bindings changed. Reload them before retrying.

For a subscription region in `GET /admin/api/channels`, `default_billing_mode` is
`subscription_quota`. The region can also include `subscription_terms` and
`restricted: true`. Use these to show restrictions before collecting credentials.
Availability in the catalog grants no access. Approval still requires the gateway
to check the agreement, credential, destinations, callers and billing.

Subscription onboarding sends `prepare_subscription: true` on both account writes.
The first saves disabled models and the second prepares their exact revisions
for review. Neither sends an inference request. A stale routing snapshot or a
model name that could displace an existing API returns HTTP 409 before commit.
Resolve a name conflict with a distinct public name. If the response is lost,
look up the original account ID before retrying with that same ID. The console
retains only the ID in tab storage.

**Replace a model behind a fixed name.** Use an administrator session and send same-origin JSON for writes and reviews.

1. `GET /admin/api/slots` lists fixed names in `slots` with their `revision`, `primary_model`, ordered `fallback_models` and, when available, the `previous` binding.
2. `POST /admin/api/slots/review` takes the existing `name` and `revision` plus the proposed `primary_model` and `fallback_models`. Omit the list to keep it or send `[]` to clear it. The response compares `current` and `proposed`, with 30 days of `traffic`, compatibility `checks`, `allowed` and blocking `reasons`. The review sends no provider requests.
3. If `allowed` is true, confirm each `unknown` entry in `checks`. Send the plan to `PUT /admin/api/slots` with `review_token` set to the returned `token`. List each confirmed key once in `acknowledged_checks`, for example `["tools", "context"]`. On `409`, reload and review again.
4. To restore, review the exact previous order at the current revision with `"rollback": true`. Send the same flag, the new token and any confirmations in the PUT.

**Direct edit.** Omitting both `review_token` and `acknowledged_checks` on an ordinary PUT skips the replacement review. The revision and target checks still apply. Removing a target leaves conversations pinned to it unable to continue (`400 invalid_session_pin`).

`GET /admin/api/channels` returns the price of every route with its source. When the amounts contain the cost factor of the account, `cost_factor_bps` holds it, and `source`, `read_at` and `base_model` still say where the price comes from; `base_model` is present only while the price of that model applies. In `suppliers`, `unpriced` marks a provider without a price, `price_offer` is the price of the model without its date (`model-max` for `model-max-0902`) that an administrator can accept, with its own `source` (`provider` or `catalog`) and `read_at`, and `own_price` with `price_without_own` says which price applies after the own or the official one is removed. `official_offers` lists the prices that the maker publishes for the provider model: `list` with `id`, `name`, `display_names`, `site` (`china` or `global`, when the maker has a list for each) and `official`, the `model` on that list, `undated` when the maker has a price only for the model without the date, `peak_only` when the entry has prices by the hour that a chosen official price does not use, and `price` with the cost factor. It is absent when the maker is not certain, when no price is complete, for an account at the maker itself, for an [account that charges official prices](#an-account-that-charges-official-prices), and for a subscription or a free pool. `official_price` is the current choice in the same form (also absent on a subscription or a free pool); its `price` is `null` when the entry left the catalog. A `price` with a link has `source` `official` or `catalog`, its `list` and, as `base_model`, the model on it. `unpriced_effect` of a provider says what follows while it has no price, or would have none without its own; it has the values below. In `model_summaries`, `unpriced_effect` is set while a model is on and one of its providers has no price: `refused` (members with a spend limit do not see the model in their lists and get `503 unpriced_model`), `skipped` (their requests pass over that provider) or `unknown_cost` (the model is exempt from limits). `missing_rate`, in both, is the currency of a price in use that has no exchange rate, while a limit in another currency applies to somebody and the model is not exempt from limits: such a provider answers these callers with `503 missing_exchange_rate`, or their requests pass over it. A limit in the currency of the price needs no rate. In `model_summaries`, `missing_rates` lists each such currency once in routing order, for example `["EUR", "CNY"]`. The singular `missing_rate` keeps the first entry for older clients. Both fields are omitted when no rate is missing. `missing_rate_unknown` is `true` when the rates, the limits or the exemption of a model with such a price could not be read. An absent `missing_rate` then says nothing, and a model whose exemption could not be read keeps its `missing_rate`. A model that a caller cannot use because of a missing rate is left out of the caller's lists, like one without a price. `PUT /admin/api/suppliers` accepts `base_model` in `settings`; an empty text removes it, and a model without a known price at that provider returns `400`. `official_price` (`{"list":"openai","model":"gpt-5.5"}`) chooses one of the offers and removes an own price; anything else than an offer returns `400`, and so does a `rate_card` beside it (`POST /admin/api/suppliers/test` applies the same check). `PUT /admin/api/suppliers/official-prices` chooses for 1 to 200 models of one provider: `{"models":[{"routes":[{"id":"…","revision":3}],"official_price":{"list":"openai","model":"gpt-5.5"}}]}`, where `routes` names every API format of the model, as in `PUT /admin/api/suppliers`. It saves all of them or none, with one record in the change history. Routes that already have the same official price link are left out; a model with another price by then, or that changed since its revision, returns `409`. `clear_official_price` removes the choice, and so do an own price and another provider model. The other writes of an account or a route keep the choice; they can repeat it in `official_price` but not change it. `inputs` in `settings` turns single kinds of input on or off, such as `{"video": true}`; `image` and `video` are possible, and a kind that is left out stays as it is.

YAML `timezone` and `exchange_rates` supply the gateway defaults. These defaults have revision `0`. A saved runtime document takes precedence for that target across restarts and YAML edits. An empty group list replaces its YAML limits with an empty list. A member starts with no personal limits. Saving an empty member list restores the defaults for every period.

Periods are `daily`, `weekly` (Monday at midnight) and `monthly` (calendar month). For each period, Tollarch takes the limit per member of the group that allows the most, with amounts in different currencies compared at the fixed exchange rates. All amounts that one group sets for a period apply together, so its lowest one counts in the comparison; of equal limits, the group whose ID comes first applies. When the comparison needs a missing rate, the highest amount of each currency applies. A personal limit may be higher or lower than that. Personal entries replace all limits per member for the same period. A personal entry `{"period":"monthly","unlimited":true}` sets that period free of the limit per member and the default for everyone; it has no currency or amount and is refused elsewhere. A period without a personal entry or a limit per member takes the default for everyone, which never covers service accounts.

#### Pause spending

`PUT /admin/api/limits/members/{user}/pause` and `PUT /admin/api/limits/groups/{group}/pause` take `{"revision":<current>,"paused":true|false}` and return the same document as `GET` on the limits: `{"revision":2,"limits":[...],"paused":true}`.

- A paused member is refused with `402 budget_exhausted` and the `error.reason` `paused`, except by a model with `quota_exempt`.
- Pausing a group pauses its limit per member, not the whole group. Every amount of it counts as `0`, and so does the month when it does not limit the month. The order of the levels stays the same, so a pause never makes a limit wider, but it does not stop every member of the group. Requests continue for a member when, in each period that the pause covers, something else decides: a personal limit or a personal choice of no limit, or the limit per member of another group. To stop one person in any case, pause that member.
- `limits` keeps the limits from before the pause. Resuming restores exactly these: none, amounts, or no limit. A group that follows its YAML budget follows it again, later changes of the file included. Saving limits while paused changes what applies after the resume and does not resume; an amount of `0` in such a write returns `400`.
- The limits and the pause share one `revision`. A stale one returns `409`, so a resume never brings back limits that someone else has replaced.
- Each change writes one audit record, `quota.spending.pause` or `quota.spending.resume`. A request for the state that is already in force changes and records nothing.
- `limits` is `null` when a zero amount was stored without the earlier limits, by an older version or by a `PUT` of the limits with `amount: 0`. They are not known then: resuming returns `400` until an administrator has saved the limits that should apply.
- An older version of Tollarch reads a paused document as amounts of `0` and refuses the same requests. For a group that was resumed to its YAML budget, it uses the amounts from the time of the resume.

`GET /admin/api/entitlements` lists the same `limits` for each group, with `limits_paused`.

#### Limits of one member

`GET /admin/api/limits/members/{user}/policy` says which limits apply to a member and why. With `limits=<JSON array>` it gives the same answer for these personal limits without saving them; `limits=[]` shows what the member inherits. The array has the form that `PUT` accepts, and the same values return `400`, with `param` set to `currency` when a currency has no exchange rate.

```json
{
  "user": "bob", "revision": 1, "timezone": "UTC",
  "paused": false,
  "limits": [],
  "groups": [{"id": "eng", "name": "Engineering"}], "groups_unknown": false,
  "periods": [{
    "period": "monthly",
    "personal": {"status": "none", "limits": []},
    "group": {"status": "set", "limits": [{"currency": "USD", "amount": 50000000, "group": "eng", "group_name": "Engineering"}]},
    "everyone": {"status": "set", "limits": [{"currency": "USD", "amount": 30000000}]},
    "source": "group",
    "in_effect": [{"layer": "group", "period": "monthly", "currency": "USD", "limit": 50000000, "spent": 43000000, "held": 0, "remaining": 7000000,
      "unpriced_requests": 0, "starts_at": "2026-12-01T00:00:00Z", "resets_at": "2027-01-01T00:00:00Z", "label": "Engineering", "state": "near", "used_percent": 86, "group": "eng", "used_is_lower_bound": false}]
  }],
  "shared": [{"layer": "group_pool", "period": "monthly", "currency": "USD", "limit": 300000000, "spent": 180000000, "held": 0, "remaining": 120000000,
    "unpriced_requests": 0, "starts_at": "2026-12-01T00:00:00Z", "resets_at": "2027-01-01T00:00:00Z", "label": "Engineering", "state": "ok", "used_percent": 60, "group": "eng", "used_is_lower_bound": false}],
  "state": "near",
  "next_request_refused": false,
  "missing_exchange_rates": []
}
```

- `periods` always has `monthly`, `weekly` and `daily`, in this order. The `status` of a level is `none` (it says nothing, so the next level decides), `set`, `unlimited` (personal only), `paused` (an amount of `0`) or `unknown`. Of several groups, `group` names the one whose amount applies among the groups. `not_compared` is `true` when several groups limit the period and a missing exchange rate keeps their amounts from being compared. The highest amount of each currency applies then, and `in_effect` lists all of them.
- `source` is the level that applies: `person`, `group`, `everyone`, `none` or `unknown`. With `person` and an empty `in_effect`, an administrator chose no limit.
- The entries of `in_effect` and `shared` have the fields of `limits` in `GET /admin/api/people`. `shared` lists the shared group limits, which apply as well. It is `null` when one of them, or the groups, could not be read.
- `state` is the `limit_state` of `GET /admin/api/people`. When the groups or a shared limit could not be read, both are `unknown` unless a refusal is certain: a personal pause, or a limit with nothing left that applies in any case. Without the groups, that is only a personal limit or a shared limit of a group that is known.
- `next_request_refused` is `true` when a limit that applies has nothing left or spending is paused, and `null` when it cannot be told: the groups, a shared limit or an amount is unknown, or a currency in `missing_exchange_rates` has no rate. `false` does not guarantee that the maximum cost of a request will fit. The limit of a single key is not part of the answer.
- While `paused` is `true`, `limits` and `periods` are the ones that apply after spending resumes. When these are not known, `limits` is `null` and every `source` is `unknown`.
- With `groups_unknown`, `groups` can be incomplete, and `source` is `unknown` for every period that no personal limit decides. The gateway goes on with the groups it can read, so it can refuse a request while the answer here is `unknown`.
- An unknown member and a service account return `404`: a service account has no personal limits. A failed read returns `503 ledger_unavailable`.

#### Limit previews

`GET /admin/api/limits/everyone/preview` reports the current state: `without_limit` members and `service_accounts_without_limit`. With `limits=<JSON array>` it also evaluates that proposal without saving it: `affected`, `refused` (a changed limit is already reached), `newly_refused` (of these, the members whose requests no limit refuses now), `unlimited` (left without any limit), `unknown` (members whose groups could not be read, not counted elsewhere) and up to 20 affected `members`.

`GET /admin/api/limits/groups/{group}/preview?limits=<JSON array>` answers the same for proposed limits per member of one group, without the two lists of the current state. `limits` is required. Service accounts of the group count as members here. A personal limit and a wider limit of another group stay in force, so their members are not affected. While spending of the group is paused, the proposal affects nobody. An unknown group returns `404`, and a currency without an exchange rate returns `400`.

`GET /admin/api/budget-pools/{group}/preview?pool=<JSON>` takes the body of `PUT /admin/api/budget-pools/{group}` and answers with that shared limit as `GET` would after the save: spent and held amounts in its currency and a state for each period. `blocks` is `true` when saving refuses requests that the saved shared limit accepts.

`GET /admin/api/budget-pools/{group}/use` says who used it up. `limits` has an entry for each amount that is set, with the fields of a `group_pool` entry in `GET /admin/api/people`. Its `callers` are the members and service accounts of the group with something that counts in that period, the highest amount first: `user`, `spent` and `held` in millionths of the currency of the limit, and `unpriced_requests`, the finished requests whose cost is unknown. The amounts add up to `spent` and `held` of the entry. They are `null` when an exchange rate is missing. Without a shared limit `limits` is empty.

A shared limit has a `revision`, which grows with every write and is `0` while none is stored. Send the one you read with `PUT` to refuse the write with `409 conflict` when someone else saved in between; the preview answers the same. Without `revision`, the last write applies.

#### Enforcement

When settled spend plus holds reaches the limit, further calls subject to that limit are blocked. A model reservation may use all remaining headroom. Every model attempt, including a standby, checks the active policy in its reservation transaction.

The gateway uses one IANA time zone, `UTC` by default. In the period containing a time-zone change, each limit counts from the earlier of the old and new period starts and resets at the next boundary in the new zone. Later periods use the new zone alone. Fixed rates are USD per unit of foreign currency and are used for quota checks only. The ledger keeps the original currency and amount.

The model setting uses the canonical ID, such as `openai/gpt-5.4` or `managed/company-chat`. Unknown model IDs return `404 not_found` on `GET` and `PUT` without echoing the ID. A model `PUT` body is exactly `{"revision":<current>,"quota_exempt":true|false}`; a missing, null or non-Boolean `quota_exempt`, an unknown field, trailing content or a negative revision returns `400` and writes no audit record. Each accepted write leaves one audit record whose summary is `quota_exempt=true` or `quota_exempt=false`. An unpriced model returns `503 unpriced_model` before egress if the caller has an applicable spend limit and the model is subject to it. The error directs the caller to ask an administrator. Callers with no applicable spend limit may use unpriced models, and any unknown cost stays unknown in the ledger.

A model with `quota_exempt: true` skips spend-limit checks and creates no hold. Tollarch reads the flag before each outbound attempt, inside the same transaction used for reservation decisions. A revoked exemption takes effect before a standby can go out, and a granted one releases the request's hold when the earlier attempt was not charged. A standby for a different model with a different exemption status is skipped, so one ledger row never mixes the two. The ledger preserves reported usage and any known cost. `GET /admin/api/usage` includes `quota_exempt: true` on exempt rows, and each attempt records the flag it used. The row flag follows the billed attempt. Admin billing includes this spend, and model and tool spend limits exclude exempt charges. Daily token and call quotas still apply. SQLite adds `ledger_events.quota_exempt` with `ALTER TABLE ADD COLUMN`, defaulting existing rows to false. This additive column is the only schema change for this feature; `user_version` is unchanged.

#### Live holds

`GET /admin/api/limits/members/{user}/holds` lists the member's holds that still count against a limit: `{"holds":[{"request_id":"...","currency":"USD","amount":1234,"held_until":"<RFC 3339>","state":"unconfirmed","model":"...","started_at":"<RFC 3339>","ended_at":"<RFC 3339>"}]}`. `state` is `running` until the request ends, then `unconfirmed` while its cost is unknown; `ended_at` is absent while it runs. `amount` is in millionths of `currency`; a hold stops counting at `held_until`: 2 minutes after the end of a request that its client canceled without reported usage, otherwise 24 hours after the request started. A request that is still running keeps its hold, however long it runs. The list carries no request content.

`DELETE /admin/api/limits/members/{user}/holds/{request_id}` releases one live hold and returns `{"released":{...}}` with `request_id`, `currency`, `amount` and `held_until`. The release runs in one transaction with settlement and writes one audit record (`quota.hold.release`, summary `request_id=<id>`). An unknown member, an unknown or expired request ID, a hold owned by another member, or a second release returns `404 not_found` without an audit record. An attempt already in flight still settles its real spend. When that cost is unknown (acceptance unknown, or success without usage), releasing the hold frees its capacity and the ledger row stays marked cost-pending. Later attempts of the same request that need a hold return `409 reservation_released` before egress.

Both endpoints require an admin session. Anonymous callers get `401`; member sessions and any API key get `403` in every profile.

### Member client setup

| Method & Path | Request | Response |
|---|---|---|
| `GET /portal/api/models` | Signed-in portal session | `200` with the member's granted `models`, `soft_budget` summary, and `show_providers`. When a spending limit leaves the list empty for lack of a usable price, administrator sessions and administrator keys from the configuration file get `price_blocked: true` and `price_block_reason`. Set a model price in Models for `price`, set an exchange rate in Settings for `exchange_rate`, or edit the provider configuration for `config_price`. Members get neither field. Each model includes its `model_type`, when a catalog knows it, and its token `price` (and `prices_by_provider` for multi-provider managed models when `show_providers` is `true`). `codex_web_search` is `true` when every ready route (and every primary and fallback target of a fixed slot, failing closed when any target has no enabled route) supports bounded direct or search-priced Responses `web_search` under spending limits. A model whose price is missing, or has no exchange rate, is left out while a limit of the member or of a group needs the price. `video` says whether the member can send a clip to the model; see below. `GET /v1/models` also counts the amount of the key that asks, so such a key can list fewer models than this page shows. |
| `POST /portal/api/connect-codes` | Signed-in portal session and same-origin JSON request (`{}`) | `201` with `code`, `expires_at`, and the HTTPS setup `command` when available. Codes expire after ten minutes; a member can have up to three unredeemed codes (`429` at the limit). |
| `POST /connect/login` | JSON `{"name":"laptop","system":"Ubuntu 24.04"}`, no credentials | `201` with `code` (for the link `/cli/login?code=…`), `secret` (for the terminal only), `expires_at`, `expires_in` and `interval` in seconds. `429` when 30 sign-ins from one source or 1000 overall are less than ten minutes old. |
| `POST /connect/login/poll` | JSON `{"secret":"…"}` | `200` with `status`: `pending`, `denied`, `expired`, `cancelled` or `used`. After the member allows it, `201` once with `status`, `key` and `account`. `404` for an unknown secret. |
| `POST /connect/login/cancel` | JSON `{"secret":"…"}` | `200` with the final `status`. The link stops working. |
| `POST /portal/api/cli-login/lookup` | Signed-in portal session and same-origin JSON `{"code":"K7QF-29XM"}` | `200` with `status` set to `pending`, `name`, `system`, `address` (the terminal's IP address, absent when the gateway cannot tell), `address_same` (compared with the caller), `address_location` (see [Location of an address](#location-of-an-address)), `started_at`, `expires_at` and `expires_in`. `404` for any unknown or closed code. |
| `POST /portal/api/cli-login/allow`, `…/deny` | Signed-in portal session and same-origin JSON `{"code":"K7QF-29XM"}` | `204`. Only a successful `allow` returns `X-Tollarch-Cli-Key-Id`, the 32-character lowercase hexadecimal ID of the key that this terminal can collect. Use it to filter your own usage. The ID cannot sign in, collect a key or authorize a request. The same `404` as lookup for any unknown or closed code. |
| `POST /connect/exchange` | JSON `{"code":"…","hostname":"laptop","client":"codex"}`; client is `claude`, `codex`, or `api` | `201` with `key`, `models` (callable IDs, protocols, and `codex_web_search`), `claude` and `codex` (paths, snippets and omission reasons), and `examples` (curl, Python OpenAI SDK and Node). `model` and, for Claude Code, `opus_model`, `sonnet_model`, `haiku_model` and `subagent_model` are optional. What is not named gets the model that **Client setup** recommends. |
| `GET /connect.sh` | No credentials | POSIX shell setup. `--dry-run` shows a credential-free preview, `--client claude` or `--client codex` selects a client, and `--restore` restores the original files. `--install-only` installs `tollarch` without setting up a client. |
| `GET /connect.ps1` | No credentials | The same for PowerShell. |
| `GET /install.sh` | No credentials | The same script with another entry: installs `tollarch`, adds its folder to `PATH` once and signs in. Options: `--no-login`, `--no-modify-path` and `--allow-http`. |
| `GET /install.ps1` | No credentials | The same for PowerShell: `-NoLogin`, `-NoModifyPath` and `-AllowHttp`. |

Each model's `price` gives `input`, `output`, `cache_read`, and `cache_write` in the stated `currency` per million tokens. Managed models use the highest-priority route that is enabled and configured. Prices use the billing rate resolution for that route or static model. If no managed route qualifies, or either the input or output rate is unknown, `price` is `null`. The price can come from the provider's list, the public catalog or an accepted other model as well as from an administrator. `official` is `true` for a price that the maker of the model publishes; `list` then names the maker, but only when `show_providers` is `true`. Cache rates can be `null` when unknown, and `0` denotes a known zero unit price for the member. An `embedding` or `rerank` model returns no tokens, so its `output` is usually `0`; the console then shows the input price alone. After failover, a standby route may be billed at a different rate than the displayed price. When `show_providers` is `true` and a managed model has multiple distinct addressable suppliers, `prices_by_provider` lists deduplicated `{provider, price}` entries in priority order. When `show_providers` is `false`, `prices_by_provider` is omitted, supplier suffixes are stripped from display names, and `data_leaves_region` is preserved.

`video` is present when something is known about video for the model. `accepted` is the verdict: `true` when the member can send a clip now. Otherwise `blocked` gives the reason:

| `blocked` | Meaning |
|---|---|
| `policy` | An administrator has not turned on video for the model. |
| `format` | The model is reached only through API formats that carry no clip. |
| `spending_paused` | Spending is paused for the member or their group. The limit of a key has no pause. |
| `spending_limit` | A spending limit applies to the member, and the price or the longest input of the model is not known, so the cost of a clip has no upper bound. |
| `spending_limit_too_low` | The price of the longest input of the model, which Tollarch sets aside for a clip, is higher than a whole limit of the member, of a group or of the key. |
| `unknown` | Neither the catalog nor a video test says that the model accepts video. |
| `unavailable` | No provider of the model is available. |

`api_formats` lists the formats in which the member can send a clip to the model: `openai-chat`, `anthropic` or `gemini`. While a spending limit applies, formats whose cost has no upper bound or is higher than a whole limit are left out. `catalog_supported` and `route_allowed` say what the catalog and the settings of the providers allow, `audio_track` whether the catalog also names audio, and `probe_status` with `probe_format`, `probe_checked_at` and `probe_request_id` gives the last video test: `verified`, `failed`, `unsupported` or `unknown`.

`tollarch login` uses the five sign-in routes above. Open the link or type the code at `/cli/login`. Each gateway replica accepts up to 30 lookups and decisions combined per member per minute, then returns `429`. An expired, cancelled or answered code gets the same response as an unknown code. The short code cannot collect a key. Only the terminal holding the secret can do so, once, after a signed-in member approves. The gateway stores digests of both and creates the key when the terminal collects it. Its name is `<name>-tollarch`. Personal keys and service accounts cannot allow a sign-in. Sign-out and offboarding withdraw a sign-in that was allowed but not collected. The configuration audit records `cli_login.allow`, `cli_login.deny` and `cli_login.collect`; the last one names the new key.

Connect codes remain for scripts and for `tollarch` versions without `login`. The portal no longer shows them.

A connect code is a bearer credential for the member who issued it. Keep it private, send it only in the exchange body, and use HTTPS. Exchange returns the new key once with `Cache-Control: no-store`; its display name is `<hostname>-<client>`. Invalid, expired and redeemed codes return `401`. After 20 failed exchanges in a minute, the gateway returns `429` for that IPv4 address or IPv6 `/64`. Clients behind one proxy may share the limit. Successful exchanges do not count. Script download and exchange require an explicit `public_url`; HTTP exchange responses include a warning.

Sign-out and account offboarding revoke unused connect codes. To find keys created by exchange in the configuration audit, filter by `action=connect_code.exchange` and `target_kind=api_key`; `target_id` is the personal key ID.

For automatic setup, copy the returned command (for example, `curl --proto '=https' -fsS 'https://tollarch.example/connect.sh' | sh -s 3</dev/tty`) which signs in through the browser when it installs the current `tollarch`. To use the code instead, download the script and pass the code through stdin, or provide `TOLLARCH_CONNECT_CODE` through the environment. Without `/dev/tty` (for example, with `ssh -T` or in CI), download the script and pass the code on stdin. Do not include the code in argv. For local HTTP setup, download the script and explicitly pass `--allow-http` only on a trusted network. If both clients are installed, append `-- --client claude` or `-- --client codex` to the command. The installer uses Python 3, backs up existing files before writing, and stops if it detects edited Tollarch settings unless `--force` is set. For Codex, the key is in `~/.codex/tollarch.env`, and Codex 0.118 or later reads it from there in every terminal. JSON files do not support marker comments; the installer tracks managed JSON keys in its local state file.

For manual setup, replace `<TOLLARCH_API_KEY>` in the Claude Code snippet before saving it. The Codex snippet of the exchange and the API examples read `TOLLARCH_API_KEY` from the environment; `tollarch setup codex` writes settings that do not need it. Both keep native web search enabled when every route of the selected model supports bounded direct or search-priced Responses `web_search` under spending limits, and otherwise write `web_search = "disabled"`. Codex configuration is omitted if none of the member's granted models can serve the Responses API.

---

## 4. FinOps Billing Export & Observability

| Method & Path | Audience | Format & Semantics |
|---|---|---|
| `GET /admin/api/usage/export.csv` | Admin session | Streams a **FinOps FOCUS v1.3** compatible billing CSV from a consistent SQLite snapshot. `BilledCost` and `EffectiveCost` use `BillingCurrency`. Proven-unbilled refusals and unpriced skill reads export `0.000000` with `x_tollarch_cost_pending=false`; unconfirmed calls, failed MCP tool calls, missing prices and damaged records stay pending (`INV-03`). |
| `GET /admin/api/first-request` | Admin session | `guide_open` is true until a client gets a model answer or a successful model request with no recorded origin is found, regardless of the period or administrator. A missing origin closes the guide without making `answered` true. With `?guide=1` a cached closure returns `guide_open: false` and omits `latest`. It includes `answered: true` only for a known client answer. If only a legacy answer is known, it omits `answered`. Omit the parameter to read the current client records. Concurrent readers share in-flight client reads and searches for legacy answers. If the caller that started a read disconnects, the remaining callers share a new attempt. The guide reuses a negative result for up to one minute, so a newly restored legacy answer can take that long to close it. New client answers are checked on every uncached read. Each process remembers a closed guide independently until restart, including across a backup restore without a restart. Default limits are optional. The console uses `preference` to remember who hid the guide in this browser. Administrators get the same value as `guide_preference` in `GET /portal/api/me`, so a hidden guide checks once when Overview opens and offers to reopen only while setup is unfinished. The guide asks about model requests of clients (`origin=client`, `type=model`), at any time. `answered` is `true` when one was answered, as with `status=answered` of the request records. `latest`, absent without such a request, has its `request_id`, its `outcome` (`answered`, `unanswered`, `rejected`, `canceled`, `unsent` or `pending`) and `canceled`. It reads only as many records as it needs. A record that cannot be read gives `503`, never `answered: false`. |
| `GET /admin/api/audit` & `GET /admin/api/audit.csv` | Admin session | Queries request traces and configuration audit records. Both apply the same request filters to every record: `request_id`, `user`, `type` (see [Type of a request](#type-of-a-request)), `capability` (part of the name, for example `model:`, which includes the tests of a model), `status` (`ok`, `error`, `denied`, `pending`, `unknown`, or one recorded status such as `aborted`, or `failure` for what the overview counts as failed: `error` without requests that the client canceled, and `unknown`; `unsent` for requests that reached no provider; or `provider_failure` for requests that failed at a provider, or at the one in `account`, also when another provider answered them, see [Health of the providers](#health-of-the-providers); or `answered`, `unanswered`, `canceled` or `rejected`, see [Administrator model metrics](#administrator-model-metrics)), `cost` (see [Known and unknown costs](#known-and-unknown-costs)), `model` (exact name), `account` (provider account ID), `provider_model` (exact model ID at the provider), `client` (one `client` value), `origin` (`client`, `trial`, `test` or `all`; see [Origin of a request](#origin-of-a-request)), `ip` (one complete address, in any notation; anything else returns `400` with `param` set to `ip`), `multiple=1` (more than one attempt), `q` (part of a request ID, model, member or name of a service account), `from` and `to`, and `since` and `until` (RFC 3339, end excluded). `from` and `to` each accept a UTC date, which is a whole day (`to` includes it), or an RFC 3339 time, which is exact (`to` excludes it). Send exact times to select a day of another time zone: 23 December in UTC+8 is `from=2026-12-22T16:00:00Z&to=2026-12-23T16:00:00Z`. Any other value returns `400`. The chart intervals are counted from `from`; without it from `day_start` (RFC 3339, a moment at which a day starts for the reader), else they follow UTC. The CSV writes UTC timestamps in its first column, `time_utc`. Both take `limit` (at most 500 for the JSON list) and `offset`. The JSON list also returns `matched` (records on all pages), `hidden_tests` and `unknown_origin` (see [Origin of a request](#origin-of-a-request)), `summary` (counts and chart intervals of the selection, not narrowed by `since` and `until`: `calls`, `failed`, `stopped` for requests that were canceled, refused or never sent, and `unknown` for those that still run; a request to a model counts by the table in [Administrator model metrics](#administrator-model-metrics), another one by its status, where an unknown outcome is a failure, as on the overview) and `choices` (the models, accounts and clients recorded in the period for that `capability` and `origin`, whatever the other filters are, and `service_account` with its `id` when `user` is one). `search_incomplete` is `true` when the names of service accounts could not be read for `q` and requests of service accounts were left out, so that some may be missing; the CSV cannot say so and returns `503` instead. Each request trace carries `client`, `client_version` and `client_ip`, also when it was refused; in the JSON, `client_ip_location` comes with the address (see [Location of an address](#location-of-an-address)). `service_account` says who sent it when that was a service account (see [Who a service account is](#who-a-service-account-is)). `client` is one of the values in [Member Keys & Session Sign-Out](#6-member-keys--session-sign-out), `client_version` holds only digits and dots, and a field that is not known is absent. Records written by earlier versions have no `client_ip`, and it is removed after `ip_retention_days` (default 90). The CSV has the same three, followed by `cost_status`, `origin`, `tested`, `funding_mode`, `subscription_id` and `subscription_label`. A request trace that did not succeed carries `cause` (see [Why a request did not succeed](#why-a-request-did-not-succeed)). `kind=config` returns only the records of the change history (see [Change history](#change-history)). Without `kind`, the JSON list also returns records of the change history as `config_events`, with their number in `config_matched`; `include_config=0` (or `false`) leaves both out and does not read them. The CSV and `kind=config` ignore `include_config`. |
| `GET /admin/api/directory/names` | Admin session | The names for the IDs in request traces: `people` (`user` and `name` of every member) and `service_accounts` (`id` and `name` of every service account, disabled ones included). `name` is the same as in `GET /admin/api/people`. `service_accounts` is absent when it could not be read. When the members could not all be read, the answer is `503` with the type `ledger_unavailable` instead of a shorter list. It reads no usage and no limits, and is sent with `Cache-Control: no-store`. |
| `GET /metrics` | Prometheus / OTel collector | Exposes OpenTelemetry GenAI `v0.1.0` metrics (`gen_ai_client_token_usage`, `gen_ai_client_operation_duration_seconds`), and Tollarch's own metrics (`tollarch_*`). Cooldowns and soft budgets are counters: `tollarch_channel_cooldowns_total`, and `tollarch_soft_budget_alerts_total` for each successful model request of a member who has used 80% or more of a soft monthly budget in USD in this UTC month. A soft budget in another currency is not counted here. |
| `GET /admin/api/stats/upstreams?from=&to=` | Admin session | Attempt counts, success rates, latency, costs, current cooldown, and daily series by upstream account. |
| `GET /admin/api/stats/routing?from=&to=` | Admin session | Failover pairs with counts by reason and billing state. |

### Reconciliation by billing group

`GET /admin/api/usage/billing` returns settled totals in integer micro-units grouped by billing group and billing currency, with up to 100 request records for drilling down. Use `offset` to page through the request records. For an open period, pass the same fixed `to` timestamp on every page to keep newer requests out of the selection. Totals always cover the full selection. Use the same query on `GET /admin/api/usage/export.csv` to download the selection. Both accept UTC `month=YYYY-MM` or `from` and `to` as UTC dates (`YYYY-MM-DD`) or RFC 3339 timestamps with explicit offsets. For all retained history, pass `range=all` with no bounds. For a one-sided selection, pass `range=open` with only `from` or only `to`. Otherwise the billing report requires both bounds, supplied together by `month` or set through `from` and `to`. The CSV can omit the time range. A date includes the whole UTC day. Timestamp bounds include `from` and exclude `to`. Each request belongs to the period in which it started, even when it settles later or other requests in its task fall into another period.

Both endpoints accept one `billing_state` value. Choose `settled`, `estimated`, `zero`, `not_billed`, `unpriced`, `unpriced_search_fee`, `pending` or `running`. For example, `?month=2026-12&billing_state=pending` selects finished requests whose charge is still unknown. Use `running` for requests still in progress. The filter applies to the selected amounts before grouping and pagination. Omit the parameter or leave it empty for all states. Unknown or repeated values return HTTP 400.

`billing_state=zero` includes requests covered by subscriptions. Add `subscription_zeros=exclude` to match **Known zero** on the Billing tab. Both endpoints reject this option with any other state. Refusals recorded as `not_billed` stay separate even when their cost is zero.

Use `billing_state=estimated` to reconcile a settled amount that includes an estimate. A request with `state` set to `estimated` contributes its amount once to `settled_micros` in its billing currency. The count is in `requests.estimated` in each group and overall. Match the request ID to the FOCUS CSV, where `x_tollarch_cost_estimated` is `true` and `x_tollarch_cost_pending` is `false`. A missing price or an unknown amount alone never establishes an estimate.

On this billing endpoint, `subscription_estimate_micros` on a request,
a group or the overall totals is a map of currency to integer micro-units.
It follows the [subscription estimate](#subscription-distribution-consent)
rules and uses the same selection as the billed totals. For example,
`{"USD":284}` matches `0.000284` in the FOCUS estimate column.
`subscription_zero_requests` counts subscription requests with a known
zero marginal charge in each group and overall. These requests stay in
`requests.zero`. A missing price can leave this count visible without an
estimate. The optional `funding` on each model record identifies its
historical source. Subscription estimates have no effect on `settled_micros` or
`cost_micros`.

Use `billing_group_id` for one billing group or `unallocated=true` for requests without recorded attribution. The `by_group` object uses the empty string key (`""`) for Unallocated requests. Add `user` for a member or service-account ID, `run_id` for a recorded task correlation ID, or `request_id` for one request. Known amounts are summed within their stored billing currency. A request in the state `unpriced_search_fee` counts with its token amount. A task can span billing groups and currencies, so keep the same filters when comparing its totals.

The Tollarch CSV columns, in order, are `x_tollarch_request_id`, `x_tollarch_user_id`, `x_tollarch_key_id`, `x_tollarch_deployment_id`, `x_tollarch_status`, `x_tollarch_price_source`, `x_tollarch_cost_pending`, `x_tollarch_principal_kind`, `x_tollarch_billing_group_id`, `x_tollarch_run_id`, `x_tollarch_native_cost`, `x_tollarch_native_currency`, `x_tollarch_fx_rate`, `x_tollarch_funding_mode`, `x_tollarch_subscription_id`, `x_tollarch_subscription_label`, `x_tollarch_subscription_estimate`, `x_tollarch_subscription_estimate_currency`, `x_tollarch_subscription_ids`, `x_tollarch_selected_subscription_id`, `x_tollarch_selected_deployment_ids`, `x_tollarch_charge`, `x_tollarch_admin_test`, `x_tollarch_quota_exempt`, and `x_tollarch_cost_estimated`. Read fields by header. Eight funding fields precede the charge and test flags. The native columns give the original amount, its currency and the billing currency per native unit. `x_tollarch_cost_pending` is `false` for a settled charge (including `unpriced_search_fee`, where the settled token amount is exported and `x_tollarch_charge` flags the excluded search fee) and for every `not_billed` request whose record proves that nothing can have been charged: a request that was never sent (such as one refused at a spending limit or an MCP server that could not be reached), a request that never connected to a provider or that a provider refused without usage (for example with `400`, `429`, a classified `503`/`529` or a classified inline error in HTTP `200` before any first byte and without client cancellation), and an unpriced skill file served by Tollarch itself. Each of these has the known cost zero: its cost cells hold `0.000000` with its currency, `x_tollarch_charge` is `not_billed`, its subscription estimate cells stay blank, and `GET /admin/api/usage/billing` reports it with `cost_micros` `0`, `currency` and `state` `not_billed`. It adds nothing to `settled_micros`, not even a currency, and never enters `subscription_estimate_micros` or `subscription_zero_requests`. Its `x_tollarch_price_source` stays as recorded. For every other request without a settled charge, `x_tollarch_cost_pending` is `true`, the cost cells are empty and the JSON request omits the amount fields. That includes a call that an MCP server or its tool answered with an error (also when the client left after that answer), an unclassified `5xx`, an attempt that had its first byte or was ended by the client, a request with status `unknown` or `pending`, and any record whose stored attempts, skipped routes or quantities cannot be read or contradict a zero charge (such as a recorded token count or non-zero amount). `x_tollarch_charge` gives the reason (see [Known and unknown costs](#known-and-unknown-costs)).

`GET /admin/api/billing-groups/{id}` reads a person's or service account's primary billing group and revision. `PUT` to that path with `{"primary_billing_group_id":"eng","revision":"<revision>"}` to assign a known group. Use an empty group ID to allocate future charges to Unallocated. A stale revision returns 409. Tollarch snapshots the caller's primary billing group before metering a request — right after authentication for model, decision, embedding, rerank, audio, search, image, console trial, and HTTP skill requests — and leaves past rows untouched when the assignment changes. Exceptions: `POST /mcp` resolves it once after the call is parsed and reaches a metered tool; token counting (`POST /v1/messages/count_tokens`, `POST /v1beta/models/{model}:countTokens`) resolves it only when recording a refusal; and administrator tests (`POST /admin/api/channels/{id}/probe`, `POST /admin/api/channels/{id}/feature-probes`, `POST /admin/api/connections/{id}/publish`, `POST /admin/api/suppliers/test`) and older requests without a recorded billing group appear in Unallocated. Group membership and `primary_billing_group_id` are managed independently. Moving a caller between groups leaves the billing group as assigned. Upgrades preserve existing values, including ones that older group-assignment flows may have filled automatically. Those values have the same stored form as explicit administrator assignments.

Reconciliation includes administrator tests and quota-exempt traffic by default. Use `tests=exclude` on both endpoints to omit administrator tests. Shared budget pool `spent` uses actual group membership and excludes both administrator tests and quota-exempt traffic. A running request or a refusal contributes no settled spend. A refusal, a known zero charge and an unknown charge have distinct verdicts. Active reservation holds are read from the budget pools API and do not enter billing totals or CSV costs. Reconciliation covers retained request rows.

### Type of a request

In the CSV exports of the request records and of the bill, a text cell that starts with `'` or that a spreadsheet would read as a formula (`=`, `+`, `-`, `@`, tab, CR, or LF, including after leading whitespace) is prefixed with `'`. This also changes values such as `@cf/meta/llama-3` (exported as `'@cf/meta/llama-3`) and `'-sales` (exported as `''-sales`). A reader restores the stored value by removing one leading `'` when a cell starts with one.

`GET /admin/api/audit` and `GET /admin/api/audit.csv` select the same calls by `type`. Omit it to include every type. An unsupported value returns `400` with `param` set to `type`.

| `type` | What the request used |
|---|---|
| `model` | A model, including a trial or a provider test when the [origin filter](#origin-of-a-request) includes it. |
| `images` | Image generation. |
| `search` | Web search. |
| `mcp` | An MCP server. |
| `skill` | A skill file. |
| `other` | Any other recorded capability. |

Each JSON request record includes its `type`. For an MCP server or skill, `tool_name` gives its current display name when available. The `model` filter and `choices.models` cover model requests only.

The JSON list includes `choices.types` when the period and capability include a call of another type, across all origins and pages. It offers `model`, `images`, `search` and `mcp`, plus `skill` and `other` when recorded. The CSV keeps the original `capability` column.

### Origin of a request

Every request trace says why the request was made. The gateway decides it by the route that the request came in on. No header or field of a request can set it.

| `origin` | Meaning |
|---|---|
| `client` | A client or program called the API. |
| `trial` | A signed-in member tried a model in the console. It counts as the member's own use. |
| `test` | An administrator tested a provider. `user` is the administrator who ran it. `tested` is `route`, or the feature that was tested: `tool_call`, `vision`, `video`, `structured_output`, `streaming`, `disconnect` or `reasoning`. |

`GET /admin/api/audit` and its CSV leave tests out unless `origin` asks for them:

- Without `origin`, the selection has everything except tests, and `hidden_tests` is the number of tests that match the same filters. With `since` or `until`, both are about that interval.
- `origin=all` adds exactly those tests. `client`, `trial` and `test` select one kind. Any other value returns `400` with `param` set to `origin`.
- With `request_id`, the record is returned whatever its origin is.

Records from earlier versions have no `origin`, except tests, which are recognized by their stored name and have no `tested`. A test from before the model was recorded has no `requested_model`. A record without an origin is never guessed: it is in the selection without `origin` and with `origin=all`, but not with `client` or `trial`. `unknown_origin` is the number of such records that match the other filters.

### Attempt statistics

Both endpoints return `X-Tollarch-Request-Id`. Anonymous callers receive `401`; member sessions and personal keys receive `403`. Invalid ranges return `400`; unreadable ledger data returns `503`.

The UTC interval is `[from, to)`, based on the ledger request timestamp. Bounds accept RFC 3339 or `YYYY-MM-DD`; a date-only `to` includes that entire UTC date. `to` defaults to now; `from` defaults to midnight at the start of the 30-day chart. Responses echo the effective `from` and `to` as UTC timestamps. The maximum range is 90 days; wider, empty, or inverted ranges return `400`.

Use the live window for polling. Historical queries stream an indexed SQLite snapshot on a separate read-only WAL connection. Ledger writes can continue, but a long-running snapshot can delay WAL recycling and temporarily increase disk usage.

**Upstreams** also returns `daily_from` (`YYYY-MM-DD`) and an `upstreams` array sorted by `upstream_id`. IDs come from the recorded connection, or fall back to `deployment:<id>` or `plugin:<id>` when a connection ID was not recorded. Configured connections are included even with no attempts. Each entry has:

| Field | Meaning |
|---|---|
| `requests`, `succeeded`, `failed`, `success_rate` | Actual attempts in the interval, and which of them succeeded and failed among those that say something about the provider: an attempt that the client ended, or a refusal of the request itself, counts on neither side (see [Health of the providers](#health-of-the-providers)). `null` without such attempts. A request can contribute to multiple upstreams. |
| `p50_latency_ms`, `p95_latency_ms` | Nearest-rank percentiles over positive millisecond samples. No usable sample yields `null`; recorded `0` cannot distinguish missing latency from a sub-millisecond measurement. |
| `failovers_out` | Transitions from this account after an unsuccessful attempt. Matches the total of outgoing routing pairs for the same interval. |
| `cost`, `pending_cost_rows` | Known subtotals by currency and the number of attempts with unknown cost, such as attempts with missing usage, a missing price, or an unknown outcome. A refused call does not count, also before a switch. The rule is that of `not_billed` in the request records. Known free usage contributes zero in its currency. A pending attempt can still contribute known dimensions. |
| `cooldown_state`, `cooldown_until` | Current runtime snapshot, independent of the interval. The state is `credential_paused`, `cooldown`, `half_open`, or `healthy`, in that order of precedence across deployments; `null` means no current deployment state. The expiry is the latest for the selected active cooldown state, otherwise `null`. |
| `daily` | 30 attempt counts, oldest first, with zero-filled days. The chart ends at `to` and can show activity before a narrower `from`. |
| `requests_by_model` | Attempt counts keyed by recorded upstream model. Attempts without a model still count toward `requests`. |
| `ttft_p50_ms`, `ttft_p95_ms` | Nearest-rank percentiles of `first_byte_ms`, measured up to the first bytes the gateway writes to the client. Those bytes can precede the first text token. |
| `output_tps_p50`, `output_tps_p95` | Nearest-rank percentiles of output tokens per second: `output_tokens / ((latency_ms - first_byte_ms) / 1000)`. |
| `speed_samples` | Number of attempts used for all four speed percentiles. |
| `models` | One entry per recorded `upstream_model` in the interval, sorted by model ID. Each entry has the five streaming speed fields and the model timing fields below. Attempts without a model ID contribute only to account-level speed. |
| `top_failure_reasons` | Up to five `{reason, count}` entries for attempts that failed at the provider, highest count first. Ties sort by reason. |
| `recent_failed_request_ids` | Up to ten distinct gateway request IDs, newest first, with an attempt that failed at this upstream. |

Speed metrics use successful attempts with recorded `stream: true`, a known first-byte time, a positive output-token count, and a positive interval from first byte to completion. Old attempts without `stream` are excluded. All five speed fields are `null` where there are no samples. The two P95 values point in opposite directions: `ttft_p95_ms` is the slow end (95% of samples are at or below it), while `output_tps_p95` is the fast end (95% of samples are at or below that speed). Use `output_tps_p50` for a typical speed. The numerator uses the upstream-reported output total (`completion_tokens` for Chat, `output_tokens` for Messages and Responses), regardless of pricing. Reasoning tokens count only if included in that total; no reasoning detail is added or subtracted. Exact percentiles retain numeric samples per account and model during the query.

Model entries and the public model summaries in `GET /admin/api/channels` also report the following fields. Administrator tests are excluded.

| Field | Meaning |
|---|---|
| `total_p50_ms` | Median positive duration of successful attempts on successful requests, including waiting, across streaming and non-streaming calls. Missing durations stay unknown. |
| `speed_status` | With at least 20 paired streaming samples the status is `known`. With 1 to 19 it is `few`. Other values are `no_stream`, `stream_failed` (streaming was asked for, but only other requests succeeded), `missing_usage`, `no_success` and `unmeasured` (such as older records without a stream flag). Absent when there is no history to assess. |
| `non_stream_tps_p50` | Median of per-request average rates (`output_tokens / (latency_ms / 1000)`) for successful, explicitly non-streaming requests with reported output and positive duration. Available only with at least 20 such rates and fewer than 20 paired streaming samples. It includes waiting and must stay separate from streaming speed comparisons. |

**Routing** returns `pairs`, sorted by `from` and then `to`. Each pair has the source and destination upstream IDs (`from`, `to`), `count`, `reasons`, and three billing counts: `billed`, `unbilled`, and `billing_unknown`. A pair requires adjacent recorded attempts for different upstreams in one request; candidates skipped before dispatch do not count. Each reason count describes the source attempt: `credential_rejected` (401, 403), `rate_limited` (429), `timeout` (408, 504), `5xx` (other 5xx), or `other`. Only observed reasons appear. A transport failure without a recorded timeout status cannot be classified as a timeout.

Billing counts refer to the source attempt. A positive known subtotal counts as billed. A known zero cost or a call that could not have been charged counts as unbilled. This includes a refusal without usage: a status such as 429, or a server error that the provider documents as a refusal. Any other server error remains unknown. Other indeterminate cases count as `billing_unknown`. These counts describe ledger evidence, not an upstream invoice. The ledger does not retain a history of cooldown transitions.

### Live upstream window

`GET /admin/api/stats/upstreams?window=1h&bucket=1m` returns the last 60 minutes of attempt traffic through the same admin-session endpoint. Use duration values such as `1h` or `5m`. `window` must be a positive multiple of `bucket`, up to `24h`. `bucket` defaults to `1m` and must be a whole number of minutes. Omit `from` and `to` in live mode. The routing endpoint remains a historical pair breakdown.

The response has `from`, `to`, `bucket_seconds`, `overall`, and `upstreams`. Each `upstreams` entry has `upstream_id`, `buckets`, and `cooldown_remaining_seconds`. `overall` and each `buckets` array contain `{requests, errors, failovers}` in chronological order, with zero counts for empty buckets. Bucket `i` starts at `from + i × bucket_seconds` and excludes its end. `from` is exactly `window` before `to`. Errors count attempts that failed at the provider, including those with an unknown outcome, but not those that the client ended. Failovers count outgoing transitions between different upstreams. `overall` also includes attempts without a recorded upstream ID.

Cooldown seconds are rounded up to the next whole second and use the longest active cooldown on the account. A current account with no active cooldown returns `0`; an account without a current deployment state returns `null`. Live buckets contain traffic counts only; use the historical response to read costs.

### Overview range and request flows

**`GET /admin/api/overview?from=<YYYY-MM-DD>&to=<YYYY-MM-DD>`**

- **Dates.** Send both UTC dates or neither. The range includes both days. Reversed dates, a missing bound or a range longer than five calendar years return `400`.
- **Trend.** The response echoes `from` and `to`. For up to 60 days, `bucket` is `day`. For longer ranges, it is `week` and each `daily` entry uses the Monday of that week.
- **Totals.** See `calls`, `errors`, `cost`, `pending_cost_rows`, `daily`, `by_person`, `by_group`, `by_capability` and `by_plugin`. Provider tests stay out of `cost` and `pending_cost_rows` overall and in `daily`, `by_person` and `by_group`. Their known cost goes in `test_cost`.
- **Pending work.** `pending_requests` and `held_tools` are absent when Tollarch cannot count them.

**Can I use the group totals?**

- **`by_group_incomplete: true`** means Tollarch could not read all memberships or assign some requests. Group headcounts or charges may be incomplete. The range totals still include those requests.
- **`by_group`** counts each member or service account request once under its recorded billing group (`billing_group_id`), even if that group no longer exists. Without one, Tollarch uses the caller's first non-admin group, or the first group if all are admin groups.
- Without a recorded group, requests from ungrouped callers or deleted accounts stay out of `by_group`. This alone leaves `by_group_incomplete` false.
- If the caller's groups are unreadable, even in part, Tollarch skips that fallback. If one service account's groups cannot be read, the fallback is unavailable for all service accounts.
- **`people`** counts current human members only. A deleted group has `0`.

**Monthly budget**

- `budget.month` and `budget.month_timezone` follow the limits calendar regardless of the requested dates. `month_start` appears only if a time zone change left the budget month starting at a different time from the calendar month.
- `budget.members` returns each member's `spent` by currency, `pending_cost_rows` and `limit_state` as in `GET /admin/api/people`.
- Only the first 50 people in `by_person` get `limits`. The deciding limit comes first, followed by other reached limits, monthly member limits and the shared group limit closest to its ceiling.
- `budget.near_budget` lists active members' monthly limits in state `near` or `reached`. Its `spent` includes holds. Readable limits still appear when `limit_state` is `unknown`.

`GET /admin/api/overview/status` returns what the overview shows besides the figures of a range, without reading the request records of a period: `channels` and `channel_status` (state and cooldown of each route), `preset_credentials`, `accounts` with their models, `people` with their groups and `monthly_budget`, `groups`, the counts `pending_requests` and `drifted_count` (tools whose definition changed), and `guardrail_alert` while the stored guardrail policy is not in order (see [Safety guardrails](#8-safety-guardrails)). It never returns a credential. A count that could not be read is absent, not `0`. `groups_unknown` marks a member whose groups could not be read, so `groups` may be incomplete; when the monthly limit depends on them, `monthly_budget_unknown` is `true` and `monthly_budget` is absent. Each entry in `groups` keeps its ID in `name` and includes `display_name` when a nonblank name is stored. Group totals use the ID, since two groups can share a display name. If the limits or the stored group list cannot be read, the answer is `503 ledger_unavailable`. Only an administrator session can call it.

Without `from` and `to` the response is the one the endpoint has always given: every figure covers the current UTC month up to today, and `daily` keeps its fixed trend of the last 14 days. A caller that wants one range to drive the whole page sends both bounds.

`GET /admin/api/stats/flows?from=&to=` accepts the same range in place of `window`. The two are mutually exclusive, and an incomplete or invalid range returns `400`. Alerts always describe the current moment and do not follow the range.

Each flow has an `outcome`: `ok`, `error`, `running` for a request that has not ended, or `unsent` for a request that reached no provider. An `unsent` flow also carries `cause`, so a request that could not be converted is not counted as a refusal. A request that a crash of the gateway interrupted is an `error`, because the provider may have received it. `served_by` names the providers that answered, so it leaves out `running` and `unsent`. Each flow resolves `group` by the same rule as `by_group` (recorded billing group when present, otherwise the caller's current group for both members and service accounts); when no billing group was recorded and the caller's groups could not be read, `group_unknown` is `true` instead of treating the caller as having no group.

### Pending work

`GET /admin/api/pending` says what waits for an administrator. Every admin page reads it for the number in the sidebar, so it adds up no request records. Only an administrator session can call it.

```json
{
  "actionable": [
    { "kind": "access_request", "id": "9f2c…" },
    { "kind": "service_account_request", "id": "7a3b…" },
    { "kind": "guardrail" },
    { "kind": "route", "id": "openai-main-1" },
    { "kind": "model", "id": "gpt-5", "reasons": ["unpriced", "missing_rate"] }
  ],
  "watch": [
    { "kind": "tool_change", "id": "docs/search" },
    { "kind": "service_account_owner", "id": "svc_…" }
  ],
  "unknown": []
}
```

One entry is one item of the inbox. The number in the sidebar is the length of `actionable`:

| `kind` | What waits |
| --- | --- |
| `access_request` | A request for access without a decision |
| `service_account_request` | A pending application to create a service account |
| `guardrail` | The stored guardrail policy is not in order. It has no `id`; `guardrail_alert` in `GET /admin/api/overview/status` has the details |
| `route` | A route that is on and does not answer, or that is off together with every other route of its account or model. `failing` in `channel_status` marks the same routes |
| `provider_change` | A new candidate, changed quote or dated retirement for an account with automatic refresh enabled |
| `model` | A model that is on while a provider has no price (`unpriced`), or with a price that no spending limit can count (`missing_rate`). A model with both is one entry |

`GET /admin/api/provider-changes` returns `items` and the account names in `unchecked`. Pass `?model=<public name>` to narrow the items. Each item gives an opaque `id`, account and provider model, source, first observation and last successful read, previous and new terms, current prices by public model, whether every route already uses the new price (`applies`) and the models with a route that does not (`behind`), fixed names, permitted groups and request counts by caller in the last 30 days. The optional estimate compares the same recorded token quantities at the two published prices in millionths of one currency. Missing usage or incomparable prices leave it null. A first successful read at a new address sets the baseline. Price and retirement notices include configured models and those used in the last 30 days. The source is `list`, `catalog` or the selected official list and model. A member's optional `id` accompanies a display name. `excluded` counts requests with unknown cost, omitted from the estimate. `cache_unknown` explains a null estimate when a separate cache rate cannot be attributed. Usage is cached for up to 30 seconds, until a decision or directory read. A failed or partial read puts `provider_change` in `unknown`. A missing model has status `unchecked` and does not count as retired.

Send `PUT /admin/api/provider-changes` with `{"id":"…","decision":"accept"}` to acknowledge the observation or `"decision":"later"` to move it to `watch` for 24 hours. Both require an administrator session and write one audit record. A stale decision returns 409. Read the list again before deciding. Neither action changes billing, permissions or routing. A new observation with different terms replaces the previous proposal for that model, source and kind.

`watch` holds what the inbox lists without counting it: `tool_change` for a tool whose definition changed and `service_account_owner` for a service account that needs an owner (`needs_owner` in `GET /admin/api/service-accounts`). Limits that are nearly used are not in it, because that needs the request records of their period. For members, read `budget.near_budget` in `GET /admin/api/overview`. For groups, `daily_state`, `weekly_state` and `monthly_state` in `GET /admin/api/budget-pools` give the verdict on each shared limit that is set: `ok`, `near` (from 80%), `reached` or `unknown`. The Inbox shows shared group limit alerts (`near` or `reached`) in their own section from these verdicts, outside both groups and not counted in the badge.

`unknown` names each `kind` that could not be read, or not completely. Entries of that kind may be missing, so do not present their number as a total.

`GET /admin/api/drift` returns the changed tools in `drifted`, by `<server>/<tool>`. While they cannot be read it answers `503 ledger_unavailable`. Calls of the tools of MCP servers are refused during that time, and `GET /portal/api/me` marks all of these tools as `held`. The same goes for a single tool while its change cannot be saved; only the replica that saw the change knows of it then. `POST /admin/api/drift/{server}/{tool}` with `{"pending": "…"}` accepts the version that you have read and leaves a record in the change history. `pending` is the value of that version in `drifted`; without it the answer is `400`. When the tool has changed again since then, the answer is `409` and nothing is accepted.

### Health of the providers

The gateway gives one verdict on each provider account, and the overview, **System health**, the list of providers and the page of a provider show that verdict. It is `health_verdict` in `GET /admin/api/channels`, `GET /admin/api/stats/flows` and `GET /admin/api/stats/events`. It is about the present and never follows the range of a page.

**Period.** The 24 hours before the answer, `[from, to)`.

**What counts.** Each request to a model counts once for every account that was called for it. The last call there that says something about the provider decides:

- It is a success when the provider answered.
- It is a failure when the provider could not be reached, did not answer, broke off or gave an unusable answer, rejected the key, had no balance left, did not have the model, refused the region, was too busy or limited the rate, or answered with a server error. It stays a failure of this account when another provider answered the request afterwards.
- It says nothing when the client ended the request, or when the provider refused the request itself, such as an invalid parameter, a text that is too long or refused content.

Requests that Tollarch did not send do not count, and neither do administrators' tests.

**Thresholds.** From 20 counted requests on, an account is `warning` at a failure rate of 5% and `degraded` at 20%. The same applies to each of its models. The answer echoes the values in `min_samples`, `warn_threshold` and `crit_threshold`.

`providers` has every account, the worst first. `connection` is its ID, as in the `account` filter of `GET /admin/api/audit`, and `state` is the first of these that applies:

| `state` | Meaning |
| --- | --- |
| `disabled` | All its models are off. |
| `credential_error` | A key is missing, cannot be read or was rejected, so requests pass over the account. |
| `cooldown` | Requests pass over one of its models until `cooldown_until`, or longer. |
| `unknown` | The request records could not be read, or the account has no model and its failure rate is below the thresholds. |
| `failing` | `failing` of its `models` that are on fail: the latest test failed, a setting stops every call, or the last three requests, or all there were in 30 days, failed at the provider. |
| `degraded`, `warning` | The failure rate of the last 24 hours, of the account or of one of its models. `worst_model` names the model when its rate decides. The rate of the account includes calls to models that it no longer has. |
| `working` | The latest result of its models is a success. |
| `untested` | No result in 30 days. |

While `state` is `disabled`, `disabled_at` gives the start of the account's
current period with all routes off. This can be the time the last active
route was disabled, archived or moved to another account. For an account
created with all routes off it is the creation time. Adding an inactive
route or removing a route that was already off does not reset the time.
The field is absent if the transition was never recorded, even if all the
original routes have since been replaced. The same rule applies to a model
on an account.

`requests`, `failures`, `failure_rate`, `top_cause` and `top_cause_count` are the figures of the last 24 hours, and `p50_latency_ms` and `p95_latency_ms` how long the calls took, from 20 requests on. `status=provider_failure` in `GET /admin/api/audit`, with the `account`, `type=model` and the `from` and `to` of the verdict, lists exactly the requests of `failures`; `provider_model` narrows the list to one model of the account. A model provider from the configuration file has `from_config: true`. Removing a required key leaves the provider visible as `credential_error` while it has results in the last 30 days, unless its manifest is removed from the configuration. Without a counted request in the last 24 hours, the gateway uses the last 30 days of results for the state alone. No result in 30 days means `untested`. If the records cannot be read it is `unknown`.

`state` of the whole verdict is `unreachable` while an alert is active (`alert_count`, and `reachable` is `false`), else the state of the worst account while that is `failing`, `degraded` or `warning`. While no account has 20 requests, all accounts are judged together by the same thresholds, and with fewer than 20 requests in total the state is `insufficient_samples`. Otherwise it is `healthy`, or `unknown` when the request records could not be read. One damaged record of the last 30 days is enough for that. The rest of the three answers does not depend on it, and all three keep the last results they could read for up to one hour. `provider_requests`, `provider_failures`, `failure_rate`, `top_cause` and `top_cause_count` count each request once over all accounts. `unsent_requests` is how many model requests reached no provider.

`suppliers` in `GET /admin/api/channels` judges each model of an account the same way: its `status` is `degraded` or `warning` instead of `working` at these rates, and `recent` has its figures.

The failure rate of `GET /admin/api/overview` is about its own range and counts every failed request, also one that Tollarch did not send. `failure_level` is `warning` or `degraded` by the same thresholds, `insufficient_samples` below 20 requests, else `healthy`.

### Known and unknown costs

When a Chat Completions, Responses, Messages or Gemini stream breaks after output reaches the caller, Tollarch keeps the provider's reported quantities, including explicit zeroes. For missing token counts it can use the text of the input and the output already written to the caller. It estimates one token per four ASCII characters rounded up, plus one per other Unicode character. It rounds the output once across all delivered events. It keeps no text in the ledger.

An estimate is a partial view of the charge. It cannot reveal hidden reasoning, unreported cache discounts or what the provider generated after disconnection. It requires a usable price. There is no estimate before output, for an unreadable receipt, or when missing input counts would have to be guessed from media, remote state or tools. An interrupted request still has a failure or cancellation outcome. The settled amount counts once against applicable spending limits. Tollarch releases the reservation, never replays the interrupted request and leaves earlier records unchanged.

The request list, request CSV and task steps identify an estimated amount with `cost_estimated`. In the request list and My usage, `cost=estimated` selects these requests. The management API exposes `cost_estimated` in `GET /api/v1/requests` and `estimated_requests` in `GET /api/v1/usage`. The latter counts requests included in the totals. A missing marker means the record carries no estimate. It tells you nothing by itself about settlement or price.

The gateway decides once per request whether its cost is known. `pending_cost_rows` in `GET /admin/api/overview`, `GET /admin/api/people` and in `by_user` and `by_service_account` of `GET /admin/api/usage` counts requests with any unknown part of the cost, and `cost=unknown` in `GET /admin/api/audit` lists exactly those. `status=unsent` in `GET /admin/api/audit` lists requests that never reached a provider (matching the unsent count in `GET /admin/api/stats/flows`). Administrators' tests are in neither: the counts leave them out, and so does the list without `origin` (see [Origin of a request](#origin-of-a-request)). The two lists by capability in `GET /admin/api/usage` do count tests, in rows of their own whose `capability` starts with `channel:probe/`.

| `cost` | Requests |
| --- | --- |
| `estimated` | The settled amount includes an estimate of usage missing from a provider receipt. |
| `known` | The amount is known. A known free price counts too. |
| `not_billed` | Nothing can have been charged: refused by Tollarch, never connected to a provider, or refused by the provider without usage, for example with HTTP `429`. A status from `500` on counts only with an error that the provider documents as a refusal, and not after content has arrived. A failed call of an MCP tool costs nothing too (see [Calls of MCP tools](#calls-of-mcp-tools)). Skill files count too, because Tollarch serves them itself. In the billing CSV and `GET /admin/api/usage/billing`, these export a known zero (`0.000000`, `x_tollarch_cost_pending=false`, `cost_micros: 0`) except a failed MCP tool call that reached its server and any damaged or contradictory record, which stay pending. |
| `unknown` | Any of the five reasons below. |
| `unpriced_search_fee` | The subtotal excludes a provider-hosted search fee. Known token charges still count toward limits. |
| `unpriced` | The model or tool has no price. |
| `no_usage` | The provider answered but did not report usage. |
| `ended` | The request ended before its usage was known, for example because the client canceled or the connection broke. The provider may have charged for it. |
| `running` | The request has not ended. |
| `uncounted` | Finished requests with costs missing in whole or in part from a member’s `spent` amount: `unpriced_search_fee`, `unpriced`, `no_usage` and `ended`, without administrators' tests and requests of models that do not count toward limits (`quota_exempt`). No request has this as its verdict. |

Any other value returns `400` with `param` set to `cost`. Each request in the JSON list and in the CSV names its verdict in `cost_status`. `charge` is the same verdict in the words of the pages, for administrators and members: `not_billed`, `unpriced_search_fee`, `unpriced` or `pending` (which stands for `no_usage`, `ended` and `running`), and absent when the amount is known. It is in the JSON list, in `GET /admin/api/stats/model`, `GET /admin/api/stats/events` and `GET /portal/api/usage`, in the steps of a task session (`GET /portal/api/sessions/{id}` and `GET /admin/api/sessions/{id}`) and, as `x_tollarch_charge`, in the billing export. The totals of a task session count `unpriced_search_fee`, `unpriced` and `pending` requests in `pending_cost_rows`, the `unpriced` ones also in `unpriced_rows`, and leave `not_billed` ones out of both and out of every amount. While `cost` asks for unknown costs, the JSON list also returns `cost_reasons`, one entry for each reason that occurs: `reason`, `requests`, `held` (requests that still hold money against a limit; absent when the holds could not be read) and `items` (`model`, `requests`, `account` with the name of the provider account, and `can_set_price` for an unpriced model that exists here). They cover everything that the other filters match, also when `cost` asks for a single reason. With `uncounted` they cover only the listed requests. A price that is set later applies to new requests; the cost of earlier ones is not calculated again.

### Calls of MCP tools

A tool can have a price for each call. Only a call that the tool completed has this price and counts toward a limit.

| What happened | `status` | `cause` | Cost |
| --- | --- | --- | --- |
| The tool answered. | `ok` | none | The price of the tool. |
| The server could not be reached, so the call was not sent. | `error` | `unreachable` | `not_billed` |
| The server did not open a session, for example because it refused the credential, so the call was not sent. | `error` | `tool_not_opened` | `not_billed` |
| The server refused the call: with a JSON-RPC error for this call, or with a complete answer whose HTTP status is a refusal below `500`, such as `400`, `401`, `403`, `404` or `429`. | `error` | `tool_failed`, or `canceled` when the client left | `not_billed` |
| The tool ran and reported `isError`. | `error` | `tool_failed` | `not_billed` |
| The call was sent, and nothing says whether the tool ran: no complete answer came in time, the answer belongs to another call, breaks off or is not the result of a tool, or it has another HTTP status, such as `502` or `504` from something in front of the server. | `unknown` | `uncertain`, or `canceled` when the client left | Not known (`ended`). No amount is charged or counted toward a limit, and the request is listed beside the limit as one with an unknown cost. |

A daily number of calls (`quota`) is a limit of its own. Every call that was sent uses one, also when it failed or when nobody knows whether the tool ran. A call that was not sent uses none. When the session of a server ends during a call, Tollarch opens a new one and sends the call again. That is still one call, and it counts as sent also when no new session can be opened.

The member reads what failed and what to do, with the request ID, in English or in Chinese by `Accept-Language`. Some refusals by Tollarch itself, such as a missing permission or a reached limit, are in English only. The HTTP status of an error and its text, with the address of the server when the text names it, stay in the request record for administrators, whether or not members see the names of providers. Credentials and everything that repeats what the member sent are removed from this text before it is stored; when it cannot be compared with the request, or when an HTTP error holds a JSON-RPC message that is not about this call, it is left out. The text, pictures and audio that a tool returns with `isError` still reach the member and are not recorded. Every block of the answer reaches the member with all the fields that the server sent, also an embedded resource, a link to one and a block of a type that Tollarch does not know. That includes an address in it, as in the text of a tool, whether or not members see the names of providers. Tollarch offers no `resources/read`, so a client can open a link only when it can reach the address itself.

### A member's own requests

`GET /portal/api/usage` lists the requests of the signed-in member. No parameter selects another member. Every figure covers all requests that match, not only the listed ones. `month_start` is the time at which the current month of the limits began.

| Parameter | Meaning |
| --- | --- |
| `from`, `to` | The period. Each is a UTC date, which is a whole day (`to` includes it), or an RFC 3339 time, which is exact (`to` excludes it). Together they span at most five years, as for the overview. |
| `day_start` | When a day starts for the reader. Send it once for every day between `from` and `to`, in order, as RFC 3339 times with the reader's offset, for example `2026-11-01T00:00:00-04:00` and then `2026-11-02T00:00:00-05:00`. The first one equals `from`. The gateway takes the date of a day from its offset and has no time-zone rule of its own. Without `day_start` a day has 24 hours from `from`. |
| `hourly=1` | One entry for each hour in `buckets`, for a period of at most 25 hours. |
| `model`, `client`, `key` | The model name as the member sees it, the client and the key ID, each exact. |
| `status` | `ok`, `error`, `denied`, `pending`, `unknown`, or `failed` for everything but `ok`. `failed=1` is the same as `status=failed`. |
| `q` | Part of the request ID, the model name as the member sees it, the key name or the client. `claude code` finds `claude-code`. |
| `request_id` | One request, by its complete, case-sensitive ID. An unknown ID, another member's request and an administrator test return an empty list. A blank or repeated ID returns `400`. In the console, `/usage?record=<id>` opens the record. Send the time of the request as `from` and `to` too when it is known: without a period the whole history is searched. |
| `sort`, `dir` | `time` (the default), `cost` or `duration`; `desc` (the default) or `asc`. |
| `limit`, `offset` | Rows of `recent`. `limit` is from 1 to 500; any other value, also one above 500, gives 50. |

An unsupported `status`, `sort` or `dir` and an incomplete list of `day_start` return `400` with a hint and with the parameter in `param`. So does an invalid period, without `param`: `from` must be before `to`, and a period that is too long is refused, not shortened.

The response contains:

- `recent`: the listed requests, and `matched`: how many match.
- `summary`: `calls`, `unsuccessful`, `cost` by currency, `tokens`, and two counts of requests whose cost is not known, `pending_cost_rows` and `unpriced_rows`. In both the summary and each bucket, `unknown_search_fees` counts the subset of pending rows with known token cost and an unknown search fee. It is omitted when zero.
- `buckets`: one entry for each day or hour, with `day` (its date, or its hour in the offset of the first `day_start`) and `time` (its start in UTC). It is empty without both `from` and `to`.
- `choices`: the `models`, `clients` and `keys` of the period. Only `request_id` narrows them. A name that would show a hidden provider is left out.
- `most_expensive`: the request with the highest cost. It is absent when no cost compares.
- `slot_names`: the names among the models that are fixed model names.

Costs compare in USD at the configured `exchange_rates`. When all known costs of the requests that match are in one currency, they compare in that one, also without a rate. A request that is unpriced, not settled yet, or in a currency that does not compare is never `most_expensive` and comes last when sorting by `cost`, in both directions. `summary.unranked_rows` counts these requests. When the exchange rates cannot be read, the response is `503 ledger_unavailable`.

With none of these parameters except `key`, the response keeps its earlier form: the latest `n` requests (50 by default, at most 500) and `totals`, and with `key` also `key_month`.

### Why a request did not succeed

The gateway decides one cause per request, and the overview, the request record and the member's usage read the same verdict. A cause is one of `limit`, `price`, `bound` (no maximum charge under a limit), `rate` (a limit needs a missing exchange rate), `access`, `policy`, `guardrail` (the guardrail policy could not be loaded, so nothing was checked or sent), `paused`, `format` (the request cannot be converted to the provider's API format), `input`, `history` (signed history belongs to another provider), `credential`, `no_route`, `busy`, `canceled`, `unreachable`, `uncertain`, `provider`, `tool_failed` (an MCP server or its tool answered with an error), `tool_not_opened` (an MCP server did not open a session) or `unknown`. A provider's own error text never selects a limit or access cause.

`GET /portal/api/usage` gives the member a `reason` they can act on: `request_refused` (the provider answered 400 or 422), `budget_exceeded`, `spending_paused`, `policy_blocked`, `guardrail_unavailable`, `not_entitled`, `unsupported_format`, `unsupported_input`, `video_input_disabled`, `video_link_unsupported`, `video_type_unsupported`, `video_too_large`, `history_unavailable`, `temporarily_unavailable`, `canceled`, `provider_failed`, `tool_failed` (an MCP tool reported an error), `tool_unavailable` (the call was not sent to the MCP server) or `outcome_unknown`, and for a refusal `session_paused` or `unpriced_model`. Other causes carry no `reason`. The recorded error text is never sent to the member. With `cost=uncounted` the endpoint lists only the caller's requests that are missing from `spent` of a limit (see [Known and unknown costs](#known-and-unknown-costs)); any other `cost` returns `400`. Each row also has `sent` (whether a provider was called; for an MCP tool only when it answered with an error) and facts of the call when they were measured: `stream`, `first_token_ms` (only when one provider call was made), `output_tps` (answers of at least one second), `tries` (the number of provider calls, when more than one) and `cache_saved` (what the cache saved compared with the input price, by currency).

### Change history

`GET /admin/api/audit?kind=config` returns the configuration records as `rows`, newest first, with `matched` (records on all pages). It takes `actor`, `action`, `target_kind` (one or several, separated by commas), `target_id`, `request_id`, `from`, `to`, `limit` and `offset`, and:

- `label`: one or several labels. `label` names what a change did. It is the recorded `action`, except where one action covers several kinds of change: `channel.enable` and `channel.disable` when a `channel.update` only turned one route on or off, and `settings.billing.update` for the display currency, exchange rates and time zone.
- `q`: part of a name, an ID, a value or a request ID that the row shows. `cost_factor_bps` is compared as a multiplier (`1.2`), and the places in `route_rank` as `#2 → #1`; every other value as it was recorded.
- `q_labels`: the texts of a page that contain the search, by key, separated by spaces: `action.<label>`, `kind.<target_kind>`, `field.<field>`, `failure.<code>`, `summary.<label>`, `on`, `off`, `enabled`, `disabled`, `status.<value>`, `billing.<billing_mode>`, `guardrail.<guardrail_action>`, `rule.<kind>`, `unlimited`, `billing_group.unassigned`, `unknown`, `device.unknown`, `replaced`, `route.primary` or `route.backup`. The texts exist only in the dictionaries of the console. A page therefore sends the keys of those that match, and the gateway finds the records that show them. A record matches when `q` or `q_labels` does.

A record may carry `target_name` (the name at that time), `changes` (each with `field`, optional `subject` for a route inside an account write, `from` and `to`; a changed secret has `replaced: true` and no value), `more_changes` when a write changed more than 50 fields, and `failure` (a stable code for a sync that did not succeed). `named: true` marks a change whose `from` and `to` hold the names of members at that time; earlier versions recorded IDs there, which the answer replaces by the present names. `actor_name` is the present name of who made the change, and `target_person` that of the member it was about, when the record holds no name. Records written by earlier versions have only `changed_fields` and `summary`.

### Request events and current alerts

`GET /admin/api/stats/events` requires an administrator session. Anonymous callers receive `401`, member sessions and API keys receive `403`. A ledger read failure returns `503 ledger_unavailable`. Responses carry `X-Tollarch-Request-Id` and `Cache-Control: no-store`.

The response contains `as_of` (UTC), `alerts`, `events` and `truncated`. Each alert reports the current account `name`, public `model`, routing `state`, `remaining_seconds`, `backups` and `members_affected` from the overview. `backups` lists the accounts that answer the model now (`connection` and `name`). It contains the account of the alert itself when another of its endpoints answers. An account that routing keeps from the request is not a backup: a paid route behind a subscription, or a subscription without a valid approval. `direct_fails` and `fixed_names` follow the same rules. An alert with `state: disabled` has `disabled_at` when the time is known: when this model became off on this account. When every model of the account is off, the provider's own time is `disabled_at` in `health_verdict`. System health and Overview use these times to say why a disabled provider or model is off and since when. Alerts do not establish the cause or time of a past incident.

The latest 100 matching requests in the 24 hours ending at `as_of` appear newest first, with ties ordered by ascending `request_id`. More matches set `truncated` to true. Unfinished requests, rows without a request ID and ordinary successes are excluded.

- Each event includes `request_id`, `time`, `model`, `kind`, final `status` (`ok`, `error`, `denied` or `unknown`), `cost`, `pending` and `attempts`, and when recorded the ID of the caller (`user`) and the `client`. `user_name` is the present name of the member; it is absent when no member has this ID any more. For a service account, `service_account` stands in its place (see [Who a service account is](#who-a-service-account-is)).
- `failover` means a failed model attempt followed by an attempt on a different upstream. The final result can still be `ok`. Unsuccessful channel probes are `probe`. Model refusals are `quota` for exhausted budgets or quotas and `denied` otherwise. If a quota blocks a standby after a failed attempt, the event is `quota` with final status `error` and the actual attempt and billing state intact. Other unsuccessful model calls are `failure`.
- `cost` holds known request totals by currency in ordinary units. `charge` says why the amount is not known (see [Known and unknown costs](#known-and-unknown-costs)). `unbilled` (the request cannot have been charged) and `pending` (incomplete accounting) say less and stay for older clients. Each recorded attempt has `name` (current account, recorded supplier or empty), `status`, optional `http_status` and `latency_ms` in dispatch order. Skipped candidates do not appear.

### Route health history

`GET /admin/api/stats/health-history` requires an administrator session. Anonymous callers receive `401`, member sessions and API keys receive `403`. A failed history read returns `503 health_history_unavailable`. Every response carries `X-Tollarch-Request-Id` and `Cache-Control: no-store`.

The response contains `as_of` (UTC), `events` and `truncated`. It includes the latest 100 changes in the preceding 24 hours, including both endpoints. Changes appear in descending order of occurrence time, then descending numeric `id`. More matches set `truncated` to true. Request events have a separate limit.

Each event includes `id`, `time` (UTC), `name` (current account name or an empty string if unavailable), `model` (public model at the time) and `state`. A metered request also supplies its Tollarch `request_id`. Unmetered operations such as Gemini `countTokens` omit it.

A route enters `cooldown` or `credential_paused` when routing suspends it. Extending an active wait creates no new event. At expiry the route can be tried again. Only a successful attempt that clears the suspension records `healthy`. Refreshing the page and restarting the gateway create no events.

An independent SQLite table retains history across restarts. Each write batch removes rows older than 24 hours. Recording runs asynchronously and can lag or lose entries on a write failure, queue overflow or abrupt shutdown. These entries have no effect on billing or retries.

## 5. Service Accounts

A service account authenticates model calls with its own `tla_` keys. Its groups govern model access, limits per member and shared group limits. The default limit for everyone excludes service accounts. A service key cannot sign in or access `/portal/api/*` or `/admin/api/*`. Send management writes as same-origin JSON requests using a browser session.

### Member requests and keys

In **Personal keys** (`/keys`), an active member can request a service account. A pending or rejected request creates no account or key. Approval creates the account and gives the requester authority to issue and revoke its keys while they manage it.

| Method and path | JSON body | Success |
|---|---|---|
| `GET /portal/api/service-accounts` | — | `200`, current managed `service_accounts` and the member's own `requests`. If only request history is unavailable, `requests` is `null` and the member can still manage keys. An empty history returns `[]`. |
| `POST /portal/api/service-accounts` | `revision: 0`, `name` | `201`, pending request at revision `1` |
| `POST /portal/api/service-accounts/{id}/keys` | Account `revision`, `name` | `201`, new `revision`, key `meta` and plaintext `key` |
| `DELETE /portal/api/service-accounts/{id}/keys/{key}` | Account `revision` | `200`, new `revision`. Use the key ID from `meta.id` |

Each managed account includes `id`, `name`, `revision`, `disabled` and active `keys` with `id`, `name` and `prefix`. Request history includes `id`, `name`, `revision` and `status` (`pending`, `approved` or `rejected`). It stays visible to the requester after a transfer. A key write for any account outside the member's current management returns `404`. A disabled account still allows its owner to revoke keys. Issuing a key for it returns `404`.

### Administrator review and ownership

Approve applications and manage ownership in **Members** → **Service accounts** (`/people?services`). The routes below require an administrator session. Anonymous requests, including those with an invalid Bearer key and no session, return `401`. Member sessions and valid API keys return `403`.

Append the listed suffix to `/admin/api/service-accounts`. For list and create, use the base path with no trailing slash.

| Method | Suffix | JSON body | Success |
|---|---|---|---|
| `GET` | — | — | `200`, `service_accounts` with account and active key metadata, and pending `requests`. If the approval queue cannot be read, `requests` is `null` and the account list remains available. An empty queue returns `[]`. |
| `POST` | — | `revision: 0`, `name`, `owner`, `groups` | `201`, account at revision `1`. Set `owner` to the signed-in administrator |
| `PUT` | `/{id}` | Current `revision`, `name`, `owner`, `groups` | `200`, replaces account metadata. Supply an active administrator or keep the current active owner whose management was delegated |
| `POST` | `/{id}/transfer` | Current `revision`, `owner` | `200`, updated account. Choose an active member |
| `POST` | `/{id}/keys` | Current `revision`, `name` | `201`, `revision`, key `meta`, and plaintext `key` |
| `DELETE` | `/{id}/keys/{key}` | Current `revision` | `200`, new `revision`. Use the key ID from `meta.id` |
| `POST` | `/{id}/disable` | Current `revision` | `200`, updated account. Existing keys stop authenticating |
| `POST` | `/{id}/enable` | Current `revision` | `200`, updated account. Unrevoked keys work again |

Each account includes its owner and access groups. When available, `review` includes its last request, `last_refusal` as in `GET /admin/api/people`, known spend this month by currency, unknown-cost counts, effective limits and any billing group assignment.

The administrator's pending `requests` include `id`, `name`, `requester`, `status`, `revision` and `account_id`. Use the request's ID and revision to approve or reject it.

| Method and path | JSON body | Success |
|---|---|---|
| `POST /admin/api/service-account-requests/{id}/approve` | Request `revision`, `groups` | `200`, approved request with the new `account_id` |
| `POST /admin/api/service-account-requests/{id}/reject` | Request `revision` | `200`, rejected request with an empty `account_id` |

The applicant must be active at approval. An administrator cannot decide their own request. Each successful write records one audit event and starts or advances the affected revision. A stale revision or a request that already has a decision returns `409`. Reload the current state before retrying. The key-issuing response shows plaintext once and sends `Cache-Control: no-store`.

An enabled account needs handover if its owner is offboarded or if a legacy administrator owner loses administrator rights. The administrator list marks such accounts with `needs_owner`. `GET /admin/api/overview` lists those accounts and their recorded owners in `service_accounts_needing_owner`. The inbox shows handover items for enabled accounts.

The administrator list sets `needs_delegation` to `true` when the current owner remains an active member, has lost administrator rights and still needs explicit delegation. An administrator can use `/{id}/transfer` with that member as the owner to grant key management, even while the account is disabled. Delegation through approval or transfer stays valid while the owner remains active.

Transfer preserves the account's existing keys, access groups, billing assignment and request history. Offboarding the owner also leaves existing service keys active. Disabling the account blocks later authentication, including for models exempt from limits. Work already sent to a provider can finish and be charged. Re-enabling restores unrevoked keys.

`GET /admin/api/usage` lists member totals in `by_user` and `by_user_capability`, with separate `by_service_account` and `by_service_account_capability` totals. `cost` and `pending_cost_rows` in `by_user` leave out provider tests, whose known cost is in `test_cost`; `calls` and `quantities` include them. `by_user_capability` lists the tests under a name of their own, which starts with `channel:probe/`, with their cost in `cost`. Totals include `principal_kind`; CSV rows identify the same distinction in `x_tollarch_principal_kind` (`human` or `service`).

### Who a service account is

Answers for administrators keep the ID of a service account in `user` and add `service_account`, its state at the time of the answer: `{"name": "Report job"}`, also when it is disabled; `{"deleted": true}`; or `{}` when the names could not be read. Request traces, task sessions, request events and the flows of `GET /admin/api/stats/flows` have it. It is absent for a person, and members never get it. Exports have only the ID. A record that has no `principal_kind` counts as `service` when its `user` has the form of a service account ID, in every answer and export.

### Portal sign-in methods

`GET /auth/info` reports the enabled portal sign-in methods in `methods`: `password`, `oidc`, or `gateway_key`. An empty list means no method is enabled. `session_keys` describes the session requirement for key management.

Before password, OIDC, key or local demo sign-in, the console sends its current origin in the `X-Tollarch-Console-Origin` request header on `GET /auth/info`. This optional header helps diagnose an address mismatch. It grants no access. Password submission, public demo sign-in and console writes with a session cookie use the browser’s `Origin` header.

When the console origin differs from the configured public URL, Tollarch returns HTTP `403` with `error.type` and `error.code` both set to `origin_mismatch`. The response includes `request_id` and the configured origin in `error.expected_origin`. The server logs both origins with that request ID. Never forward credentials to another origin automatically.

Tollarch gives this diagnostic only when the reported origin matches the request’s host and port. If present, `Sec-Fetch-Site` must have a single value of `same-origin`. Without it, the scheme must also match. Cross-site requests and requests without sufficient evidence receive no address.

---

## 6. Member Keys & Session Sign-Out

Tollarch tracks each stored API key's most recent client category in `last_client`, updated alongside `last_used_at` on data-plane authentication. Raw `User-Agent` headers are never stored, logged, or returned.

Allowed `last_client` values are fixed: `claude-code`, `codex`, `cursor`, `gemini-cli`, `opencode`, `pi`, `deepseek-harness`, `openai-sdk`, `anthropic-sdk`, `curl`, `other` (a client Tollarch does not know) and `none` (the request named no client). Request records use the same values; an absent `client` means it was not recorded. Keys that have never been used omit `last_client` (and `last_used_at`).

### Member endpoints

- `GET /portal/api/keys` returns the signed-in member's active personal keys. `cli_computers` counts the computers whose `tollarch login` key is still valid; it is absent when the gateway cannot tell. Each item includes `id`, `user`, `name`, `prefix`, `created`, optional `last_used`, optional `last_client` and `last_used_ip` (both may be absent), and `last_used_ip_location` together with the address (see [Location of an address](#location-of-an-address)). A limit of a key (`expires_at`, `allowed_models`, `sub_budget_micros` with `sub_budget_currency`, `ip_allowlist_cidr`) is absent when it is not set. `limits_unreadable: true` means that the saved limits are damaged: none of them is returned, and every request with the key gets `503 ledger_unavailable` until the member revokes it and creates a new one. Key hashes and plaintext secrets are never returned.
- `POST /portal/api/session/sign-out-others` requires an active browser session cookie with same-origin JSON (`{}`). Anonymous requests return `401`; API keys return `403` in every profile without authenticating or updating key usage metadata. Every response, including refusals, carries `Cache-Control: no-store` and `X-Tollarch-Request-Id`. It advances the caller's session version, cancels unused connect codes and approved command-line sign-ins, writes one `session.sign_out_others` audit record with both, and reissues the current browser's session cookie preserving its exact original expiration timestamp (never extending expiry). Previously issued browser sessions immediately return `401`; personal API keys remain active. A session that somebody else ends while the request runs gets `401` and ends nothing. Response: `200 {"signed_out_others": true}`.
- `GET /portal/api/sign-ins` lists the caller's own browser sessions and signed-in computers (see [Sign-ins and devices](#sign-ins-and-devices)). `POST /portal/api/sign-ins/{id}/end` with `{}` ends one of them, also the one that asks, cancels the caller's unused connect codes and writes one `session.end` audit record, which names `connect_codes` when some were cancelled: `200 {"ended": true, "id": "<id>"}`; `404` for a session that is over, unknown or someone else's. Both need a browser session and refuse API keys like `sign-out-others`.

### Sign-ins and devices

Every sign-in in a browser starts a session with a random ID in its cookie. The database has only a digest of it, which is the `id` below. `GET /portal/api/sign-ins` answers for the caller, `GET /admin/api/people/{user}/sign-ins` for a member:

```json
{
  "last_sign_in": {"at": "2026-12-24T01:12:00Z", "method": "single_sign_on"},
  "recorded_since": "2026-12-20T08:00:00Z",
  "kept_days": 90,
  "browsers": [{
    "id": "3b1f…", "browser": "Chrome", "system": "Windows", "method": "single_sign_on",
    "address": "203.0.113.7", "address_location": {},
    "signed_in_at": "2026-12-24T01:12:00Z", "last_active_at": "2026-12-24T03:40:00Z", "current": true
  }],
  "ended": [],
  "computers": [{
    "key_id": "k_42", "name": "alice-laptop", "system": "Ubuntu 24.04",
    "address": "198.51.100.4", "address_location": {},
    "signed_in_at": "2026-12-19T09:00:00Z", "last_used_at": "2026-12-24T03:41:00Z"
  }],
  "browsers_truncated": false,
  "ended_truncated": false,
  "last_request_at": "2026-12-24T03:41:00Z"
}
```

- `browsers` are the sessions that still work and `ended` those that do not, the latest first and at most 200 of each. `browsers_truncated` and `ended_truncated` say that there are more. `current` marks the session that asks, which always comes first. `browser` and `system` come from a fixed list; each is absent when it was not recognized, and the `User-Agent` header itself is not stored.
- `method` is `password`, `single_sign_on`, `invitation` (the account was created with an invitation link) or `setup` (the first administrator).
- `last_active_at` is written at most every 5 minutes, and `address` is the last known client address of the session. When a request could show the address of a proxy (it came through one of the `trusted_proxies` without a usable client address, or through a proxy that is not one of them), `address` is not replaced—it stays at the earlier known address, or stays absent if no client address has been known for the sign-in. A sign-in is removed `kept_days` (`ip_retention_days`) after its last activity.
- `recorded_since` is present when an earlier version, which did not record sign-ins, ran within that time, also in between after a return to it, or on SQLite before `migrate-to-postgres`. Its sessions are not listed, also those that began at such a replica during a rolling upgrade. Signing out everywhere ends them too. Without `last_sign_in` there is none since then, or none within `kept_days` when `recorded_since` is absent.
- `last_request_at` is the time of the member's last request to a model or a tool, without administrator tests. It is absent when there is none.
- `computers` are the keys of approved `tollarch login` requests that still work. A computer that signed in twice has two. Revoke the key `key_id` to sign one out. `system` is absent for a login approved by an earlier version.
- Any part that cannot be read fails the whole answer with `503 store_unavailable`.

The next request of an ended session gets `401` on every replica. Signing out everywhere, disabling a member, and a password change or reset end all sessions of the member.

### Location of an address

Every address in a response comes with its location: `client_ip_location` beside `client_ip`, `last_used_ip_location` beside `last_used_ip`, and `address_location` beside `address`. Whoever may not see an address does not get its location either. The gateway looks it up in data inside its binary when it answers. It sends the address to nobody and stores no location, so nothing about it remains once the address is removed.

| Value | Meaning |
|---|---|
| `{"country": "US", "area": "Mountain View, California", "operator": "Google LLC"}` | A public IPv4 address. `country` is an ISO 3166-1 code; `area` and `operator` (the network it belongs to) are absent when they are not known, and are in Chinese for addresses in China. The place is approximate: a VPN, a proxy or a cloud server shows its exit. |
| `{"internal": true}` | A private, loopback, link-local or shared (`100.64.0.0/10`) address. |
| `{}` | No location data, as for every public IPv6 address. |
| absent | The address itself is absent. |

The CSV and `tollarch-server requests` have addresses without a location.

### Admin endpoints

All these endpoints require an administrator browser session in every profile (`401` anonymous, `403` member session or any API key without updating key usage metadata; `POST` routes require same-origin `Content-Type: application/json`), and return `Cache-Control: no-store` and `X-Tollarch-Request-Id` on both success and refusal responses.

| Method & Path | Request | Response | Audit |
|---|---|---|---|
| `GET /admin/api/people/{user}/keys` | — | `200 {"keys": [...]}` with allowlisted fields (`id`, `name`, `prefix`, `created_at`, `last_used_at?`, `last_client?`, `last_used_ip?`, `last_used_ip_location?`, `service_account`, `expires_at?`, `allowed_models?`, `sub_budget_micros?`, `sub_budget_currency?`, `ip_allowlist_cidr?`, `limits_unreadable?`); limit fields are omitted when the key has no such limit, and a key whose saved limits cannot be read returns `limits_unreadable: true` without limit fields; `404` if `{user}` is unknown | — |
| `POST /admin/api/people/{user}/keys/{id}/revoke` | `{}` | `200 {"revoked": true, "id": "<id>"}` revoking a personal key or a service-account key owned by `{user}`; `404` if unknown or already revoked | `person.key.revoke` |
| `POST /admin/api/people/{user}/sign-out` | `{}` | `200 {"user": "<user>", "signed_out": true}` invalidating all existing browser sessions and revoking unused connect codes for `{user}` without revoking API keys; `404` if `{user}` is unknown | `person.session.sign_out` |
| `GET /admin/api/people/{user}/sign-ins` | — | `200` with the browser sessions and computers of `{user}` (see [Sign-ins and devices](#sign-ins-and-devices)); `404` if `{user}` is unknown | — |
| `POST /admin/api/people/{user}/sign-ins/{id}/end` | `{}` | `200 {"ended": true, "id": "<id>"}` ending one browser session of `{user}` and revoking their unused connect codes; `404` if it is over, unknown or belongs to someone else | `person.session.end` |

`GET /admin/api/people` returns `people`, `everyone_limit_set`, `limits_timezone` (the IANA name of the zone whose days, weeks and months the limits count) and `service_accounts` (the `id` and `name` of every service account, disabled ones included). `name` is what every page calls a member: the name, else the email, else the ID. A name or an email saved at sign-in comes before that of the configuration file. `everyone_limit_set` and `service_accounts` are absent when they could not be read; `limits_timezone` is then `UTC`, the zone that the amounts of this month use in that case. `month_start` is there only when this month does not start with its first day, as in `GET /admin/api/overview`. For each person, `admin` says whether they administer Tollarch, by a group or by the sign-in settings. `joined` says how they came to be here: `config` (the configuration file), `local_account` (first setup or an invitation) or `single_sign_on`, and is absent when no record tells; `added_at` says when, if that is known. `limits` lists every limit that applies, the closest to being reached first. An entry has the fields of `GET /v1/me/limits` except `source`, plus `group` (the ID of the group that sets it), `used_percent` (spent and held; `null` when unknown), `used_is_lower_bound` (`true` when a request in `unpriced_requests` holds no money any more, so that `used_percent` leaves it out) and `state`: `paused`, `reached`, `near` (from 80%), `ok` or `unknown`. `GET /admin/api/audit` with `user`, `cost=uncounted`, `from` as `starts_at` and `to` as `resets_at` lists exactly the requests that `unpriced_requests` of an entry counts. A `group_pool` entry counts the whole group, which that list cannot select. `limit_state` is the state of the first entry; without any limit it is `none`, `exempt` (an administrator chose no limit for this person) or `unknown` (the limits could not be read). When the saved limits of one of their groups are damaged, requests of its members are refused, and only what their personal limits say is certain: `paused` or `reached` by one of these stands, and everything else is `unknown`. `spent` is what the person's requests of this month are known to have cost, in the zone of `limits_timezone`, and `test_cost` is the cost of their provider tests, which `spent` leaves out. The `unpriced_requests` of the person counts the requests of the same month whose cost is unknown, running ones included. `last_seen` is the time of the latest request and `last_client` its client. When a limit refused that request, `last_refusal` has its `request_id` and `cause`: `limit`, `key_limit` (the limit of a key) or `spending_paused`. If the last request failed and its attempt list is unreadable, `last_refusal.cause` is `unknown` when the recorded error alone cannot establish whether a limit blocked it. Use `request_id` to inspect that request. This says nothing about the current limit. The list has no addresses. `monthly_budget_unknown` is `true` when the limits of a member could not be read, or when their groups or the limits of a group could not be read and no monthly limit of their own decides; `monthly_budget` is then absent, which does not mean that there is no limit.

`GET /admin/api/entitlements` returns `groups`, `grants` (permissions of single people), `default_groups` and `configured_models`, the models of the configuration file with `public_model`, `price` and, when known, `display_name`, `family`, `model_type` and `context`. For each group, `allow` is the list of grants as written; `access` and `member_limits` are what they mean, decided by the checks that a request goes through:

```json
{
  "access": {
    "all_models": false,
    "providers": [{"id": "mock", "name": "Mock"}],
    "patterns": ["managed/gpt-*"],
    "models": ["managed/gpt-6", "mock/echo"],
    "configured": ["managed/gpt-6", "mock/echo"],
    "web_search": true,
    "search_configured": true,
    "search_available": true,
    "other": ["tool:web-search"],
    "revision": "5f0c1c4f6d2b9a7e8c3d4e5f60718293"
  },
  "member_limits": [
    {"layer": "group", "period": "monthly", "currency": "USD", "amount": 50000000},
    {"layer": "everyone", "period": "weekly", "currency": "USD", "amount": 10000000}
  ]
}
```

`models` lists the existing models that members of the group may use: `managed/<name>` for the connected providers, `<provider>/<model>` for the configuration file. `configured` are those of them that the configuration file allows, so the portal cannot take them away. `all_models`, `providers` and `patterns` also cover models added later: the provider `managed` stands for all connected providers, and `patterns` has the grants with a wildcard that the first two do not cover. A grant for a single model that does not exist appears in none of them. `revision` changes when the grants that the portal issued to this group change, and when any model is removed or renamed. `other` has the permissions that are not about models. `member_limits` is what someone in only this group has without a personal limit, in millionths, with the layer it comes from; a period that is missing has no limit. When the grants or limits cannot be read, the request fails with `503`.

`PUT /admin/api/groups/{group}/models` changes which models of connected providers the group may use. `search_available` reports whether a search provider can currently take a request. The optional boolean `web_search` grants or withdraws gateway search in the same transaction, even with no model edits. Omit it to keep the grant. Read `access.web_search` for the effective group permission and `access.search_configured` for a read-only configuration grant. A key’s model list only restricts models. The endpoint takes the `revision` of the group's `access` and the models as `access.models` names them:

```json
{"revision": "5f0c1c4f6d2b9a7e8c3d4e5f60718293", "add": ["managed/claude-9"], "remove": ["managed/gpt-embed"]}
```

It saves everything or nothing, in one transaction with one `group.models.update` audit record that names every added and removed model, and answers `200 {"revision": "<new>"}`. Other groups keep their access, and a change of another group is no conflict. A refusal writes nothing: `409 access_changed` when this group's access changed since it was read, or a model was removed or renamed since then (its name can belong to another model now), `400 configured_model` for a model that the configuration file decides, `400 unknown_model` for a model that does not exist (removing a model takes it away from every group), `400 admin_group` (administrators may use every model) and `404 unknown_group`. It needs an administrator browser session with same-origin JSON (`401` anonymous, `403` for a member session or any API key).

**`PUT /admin/api/groups/{group}/members`** replaces the members added by administrators. Send `{"members": ["alice", "bob"]}`. Include everyone who joined through organization sign-in.

- **`404`** with `error.type` set to **`unknown_group`** — Choose an existing group. No people are created and no memberships change.
- **`400`** — Check for missing sign-in members, empty IDs, leading or trailing spaces, or service account IDs. The whole update is rejected.
- **`200`** — Tollarch matches IDs exactly and creates a person for each new ID. It returns `{"group_id": "<group>", "members": [...]}` and records one `group.members.update` audit event.

`DELETE /admin/api/grants/{user}/{permission}` removes one person's individual grant. Supply exactly one of these query parameters.

- `?revision=<revision>` uses the grant's `revision` from `GET /admin/api/entitlements`. If another grant replaced it, Tollarch returns `409` and leaves the new grant in place. Reload and review it before trying again.
- `?request=<id>` undoes only the grant made by that access request's approval. It leaves a pre-existing or later grant in place.

An empty, missing or repeated selector, or sending both, returns `400`. If no matching grant exists, the response is `404`.

`GET /admin/api/people/{user}/models` says which models a member can use now and what gives them, decided by the checks that a request goes through:

```json
{
  "user": "bob", "disabled": false, "groups_unknown": false,
  "models": [{"id": "managed/gpt-6", "groups": ["engineering"], "grant": true, "administrator": false}]
}
```

- `id` is `managed/<name>`, or `<provider>/<model>` for a model of the configuration file, as in `access.models` of a group.
- `groups` are the member's groups that give the model, `grant` is a permission of this person, and `administrator` is an administrator named by the sign-in settings, outside an administrators group.
- A disabled member can use nothing, so `models` is empty. With `groups_unknown`, `models` can be incomplete.
- An unknown member returns `404`. When the permissions cannot be read, the answer is `503 ledger_unavailable`.

`GET /admin/api/people/{user}/keys` includes active personal keys (`service_account: false`) and active keys of service accounts owned by `{user}` (`service_account: true`), and never returns key hashes or plaintext values.

---

## 7. Member Provider Visibility

Administrators control whether members can see upstream supplier identities through a gateway-wide setting `show_providers` (default `true`). Admin endpoints under `/admin/api/*` always display real suppliers and account metadata.

| Method & Path | Request | Response | Audit |
|---|---|---|---|
| `GET /admin/api/settings/member-visibility` | — | `200 {"show_providers": true, "revision": 0}` | — |
| `PUT /admin/api/settings/member-visibility` | `{"show_providers": false, "revision": 0}` | `200 {"show_providers": false, "revision": 1}`; stale revision returns `409`; a gateway without an attached state store returns `503 ledger_unavailable` with a request ID and changes nothing, because no audit record could be written | `settings.member_visibility.update` |

Both endpoints require an administrator browser session in every profile (`401` anonymous, `403` member session or any API key header without updating key usage metadata; `PUT` requires same-origin `Content-Type: application/json`), return `Cache-Control: no-store` and `X-Tollarch-Request-Id`, and reject unknown fields or negative revisions with `400`.

Use the full name returned by the Gemini model list for generation, streaming and token counting. A static model name can contain multiple path segments.

When `show_providers` is `false`:
- Static model names keep their original spelling. When a managed model shares its bare name with a static model, the catalog gives it a qualified name such as `managed/echo`. Each additional collision with a static name adds another `managed/` prefix. Use the capability ID supplied by the portal to request access.
- `GET /portal/api/me` and `GET /portal/api/models` return `"show_providers": false`. Model and tool capabilities redact supplier/vendor fields (`plugin` becomes `"managed"`, `provider` and `vendors` are omitted) while preserving `data_leaves_region`.
- `GET /portal/api/models` omits `prices_by_provider`, keeps the highest-priority route's `price`, strips supplier affixes from display names, and redacts static plugin provider prefixes.
- `GET /v1/models` sets `owned_by` to `"managed"` for all entries, and `GET /v1beta/models`, `GET /v1/me/limits`, `POST /connect/exchange`, and `POST /portal/api/try` redact supplier identifiers.
- `<supplier>/<model>` addressing returns the same error status and message as an unknown model, request-body `provider` routing objects return `400 provider_routing_disabled` before egress, and `X-Tollarch-Provider` / `X-Tollarch-Fallback-From` response headers are omitted across all inference responses.
- Both `POST /portal/api/try` and `POST /v1/messages/count_tokens` return `400 provider_routing_disabled` when the top-level `provider` field is present, including when its value is `null`. A refused `POST /portal/api/try` body does not echo the submitted `model`, so it matches the refusal for an unknown model once the request ID is normalized. When `show_providers` is `true` both endpoints keep ignoring `provider`.
- The gateway loads the setting from the state store before serving traffic. Each inference or portal test request uses one visibility decision throughout routing and response handling. A slash inside an authorized public model name remains part of the name in hidden mode. If the stored value cannot be read (for example a damaged row) and has not been loaded successfully since the store was attached, members get the hidden behavior and the read is retried on the next request; it never falls back to showing suppliers.

### Administrator model metrics

`GET /admin/api/stats/model?model=<name>&period=7d` requires an administrator
session. It counts requests by the exact public model recorded at dispatch, even
after a rename or removal. It excludes administrator tests. A missing name or
unsupported period returns `400`. `24h` is the last 24 hours in hourly buckets,
`7d` (the default) and `30d` are today and the 6 or 29 UTC days before in daily
buckets. For buckets that are days of another time zone, send `day_start` once
for every day of the period, in order, as RFC 3339 times with the reader's
offset, the first one not after its start. The period stays the same, so the
first bucket can be shorter. A missing day returns `400`. All figures and the
two lists of up to ten recent requests use the same interval, including `from`
and excluding `to`. `members`, `rows` and `failed_rows` have the `name` of the
sender, which is missing for someone who is no longer in the directory. Unknown
costs remain separate from known subtotals. Median settled cost,
p95 duration and streaming medians each require at least 20 samples of the
corresponding measurement. `cached_input_share` needs 5 requests that reported
their cached input, and `cache_input_reports` counts them. `failovers` is how
often a request was sent on to a backup.

Each request is in exactly one of these counts. They read a call as
[Health of the providers](#health-of-the-providers) does, and the last call that
says something about a provider decides:

| Count | Requests | `status` in `GET /admin/api/audit` |
| --- | --- | --- |
| `successful` | A provider answered, the first one or a backup. | `answered` |
| `failed` | It failed at a provider and no other one answered, also when the outcome is not known, for example after a crash of the gateway. | `unanswered` |
| `canceled` | The client ended it. | `canceled` |
| `rejected` | The provider refused the request itself, for example a text that is too long. | `rejected` |
| `unsent` | It reached no provider, for example because of a spending limit or a permission. | `unsent` |
| `running` | It has not ended. | `pending` |

The success rate is `successful` divided by `successful` and `failed`; the others
say nothing about a provider. `causes` and `failed_rows` are about `failed`.
`requests_30d` and `success_rate_30d` of `model_summaries` in
`GET /admin/api/channels` are `requests` and the success rate of `period=30d`.
`pending_cost_rows_30d` there counts calls with an unknown cost as in `GET /admin/api/stats/upstreams`, while
`pending_cost_rows` here counts requests.

On `/admin/api/audit` and `/admin/api/audit.csv`, pass those exact bounds and
`resolved_model=<name>` to open the same requests. The existing `model` filter
still selects the name the client asked for. Add the `status` of the table for
one count, `cause` for a reason, or `sample` for one measurement (`spend`,
`median_cost`, `cache`, `total`, `streaming` or `non_stream`).

All three endpoints accept `attempt_account`. This selects the last attempt
by the named provider account per request. Its usage and duration are
independent of retries elsewhere, and the counts above are about the calls to
that account alone, so its `failed` has the requests of
`status=provider_failure`, also those that a backup answered. A request that a
crash interrupted has no call on record, so it is only in the counts without
`attempt_account`. A total settled on a request is used only for a single
attempt. The records, detail panel and CSV keep the full request. The existing
`account` filter still selects any participation.

`GET /admin/api/channels?model_metrics=1` adds instance-wide measurements to
`model_summaries` for the model manager. Each managed request counts once,
even if it used more than one account. Attribution uses the public model name
recorded at dispatch. Probes, requests without attempts, canceled requests and
indeterminate outcomes are excluded.

- `sample_count_30d` counts known, settled USD amounts over the preceding 30 days, including explicit zeroes and billed failures. At 20 or more samples, `median_cost_microdollars_30d` gives the median per request in microdollars. It may include half a microdollar.
- `availability_count_7d` counts requests with a known outcome and a known final attempt over the preceding seven days. At 20 or more samples, `availability_7d` gives the fraction that succeeded, from 0 to 1. This measure does not require a known cost.

If the snapshot cannot be read, the additional fields are omitted. The member
catalog and billing calculations are unchanged.

---

## 8. Safety Guardrails

The guardrail looks for keys and personal data in requests to models before they leave the gateway. It never changes a link to a video: a key or a match of a custom pattern in it refuses the request with `secret_detected`, whatever `action` replaces elsewhere, `audit` only counts it, and personal data stays. The key ID in `X-Amz-Credential`, `AWSAccessKeyId`, `X-Goog-Credential`, `GoogleAccessId`, `OSSAccessKeyId` and `x-oss-credential` of such a link is no finding. The endpoints require an administrator browser session, return `Cache-Control: no-store` and `X-Tollarch-Request-Id`, and reject unknown fields with `400`.

| Method & Path | Request | Response |
|---|---|---|
| `GET /admin/api/guardrails` | — | The policy, its `revision` and `rules` |
| `PUT /admin/api/guardrails` | `{"action":"redact_restore","off_kinds":["STRIPE_KEY"],"revision":3}` | The saved policy in the same form. A stale `revision` returns `409`. The change history gets one `settings.guardrails.update` record |
| `POST /admin/api/guardrails/dry-run` | `{"text":"...","policy":{"off_kinds":["STRIPE_KEY"]}}` | What the saved policy, with the given fields replaced, would do to `text`. Nothing is saved or sent |

`action` is required in `PUT`. A field that is left out keeps its stored value, also when several changes arrive at once.

| Field | Meaning |
|---|---|
| `action` | `redact_restore`, `redact_only`, `block`, `audit` or `off`. It applies to every kind |
| `off_kinds` | The kinds that are not checked. `[]` turns all of them on. Key kinds added by a later version start on; personal data kinds added by a later version start off for policies saved before that change with `enable_pii: true` (see below) |
| `enable_secrets` | Checks for keys, default `true`. It cannot be turned off while the guardrail is on, because Tollarch keys are always checked. A policy saved without it by an earlier version keeps working. The trial follows the same rule |
| `enable_pii` | Checks for personal data, default `false`. With `true`, every kind of personal data that is not in `off_kinds` is checked |
| `exempt_private_channel` | Skips providers marked as internal, default `true` |
| `custom_patterns` | More patterns to look for, as Go regular expressions |

Kinds of keys are `PRIVATE_KEY`, `AWS_ACCESS_KEY`, `GITHUB_TOKEN`, `AI_KEY`, `GOOGLE_KEY`, `SLACK_TOKEN`, `STRIPE_KEY`, `TOLLARCH_KEY` and `DATABASE_URL`. Kinds of personal data are grouped by data type: `EMAIL` (`email`); `CN_PHONE`, `INTL_PHONE` and `US_PHONE` (`phone`); `CN_ID` and `US_SSN` (`id_number`); `BANK_CARD` and `IBAN` (`bank_account`). An unknown kind or `TOLLARCH_KEY` in `off_kinds` returns `400`, and nothing is saved. In a text that contains a diff (a line that starts with `@@ -`, `diff --git` or a fenced block opened with ```` ```diff ````), a `+` at the start of a line directly followed by four or more digits is read as an added line, so `INTL_PHONE` does not match it; a mainland China mobile number written this way still matches `CN_PHONE`. In text without such a marker the same line matches `INTL_PHONE` when it has 8 to 15 digits (exactly 11 for `+1` and `+7`; in a `+1` number the area code and the exchange code must each start with 2 to 9 and not end in `11`). A short number that follows an international phone number after a space can be covered with it. `US_PHONE` and `US_SSN` are recognised by their separators, not by the surrounding text. A North American phone number or US Social Security number written as digits only is not recognised, and other values with the same separators do match: a row range `250-500-1000` matches `US_PHONE`, and `100-12-2024` matches `US_SSN`.

Each entry of `rules` has `category`, `personal`, `group` (for personal data: `email`, `phone`, `id_number` or `bank_account`), `checked` (this policy looks for it now), `selected` (the choice, which also holds while `action` is `off`) and `can_turn_off`. `turned_off_by` and `turned_off_at` say who turned a kind off.

**Upgrade rule for new personal data kinds.** A stored policy records the generation of built-in personal data kinds it knew when saved. When a policy saved before `INTL_PHONE`, `US_PHONE`, `US_SSN` and `IBAN` existed is read with `enable_pii: true`, those four kinds count as off in memory without writing to the database, so every replica running a build with these kinds enforces the same policy and `GET`, `dry-run` and partial `PUT` keep checking only what the policy checked before. The first write that does not send `off_kinds` persists those four kinds in it and advances the generation, also when it turns `enable_pii` off, so turning `enable_pii` back on leaves them off. A write that sends `off_kinds` replaces the list: a kind it does not name is checked whenever `enable_pii` is on. When a policy saved before this change already had `enable_pii: false` (or on a fresh installation where personal data checks start off), turning `enable_pii` on afterwards enables all built-in personal data kinds unless listed in `off_kinds`. An older binary does not know `kinds_version` or the four new kinds: if it saves the policy, it drops `kinds_version` (causing newer replicas to treat the policy as generation 1 and switch the four new kinds off again) and drops unknown kinds such as `IBAN` from `off_kinds`. `kinds_version` is internal: `GET` does not return it, and `PUT` and `dry-run` refuse it with `400`.

A kind that is off is not redacted, refused or counted, in any API format, with or without streaming, and also when the request is translated. A text that matches two kinds stays covered by the one that is on. Two checks do not depend on the mode: a model name that contains any kind of key is always refused, and token counting refuses every kind of key that is not in `off_kinds`, also while `action` is `off` or `enable_secrets` is `false`.

While the stored policy cannot be read or is not valid, `GET` and the trial return `503` instead of a policy that may differ from it. The gateway logs the reason once, without the content of the policy. With SQLite, a process that has read a valid policy continues to enforce it; a process without a previously valid policy refuses model attempts subject to the guardrail. On PostgreSQL, the gateway confirms the stored policy before each guarded model attempt, including native token counts and administrator probes that send a prompt, retrieval input or tool result. Each request waits for the policy for at most one second, which includes waiting for a database connection. Requests that wait at the same time share a read. A request never gets the result of a read that began before the request asked, so it can wait for a read in progress and then for the next one. PostgreSQL also confirms the policy before returning a local token estimate. With SQLite, a token count is checked when it arrives and before each provider, but not again before a local estimate. If the gateway cannot confirm the policy or finds it damaged, it returns HTTP `503` with `guardrail_policy_unavailable`. No provider call is made for the refused attempt. A locally refused probe records its request ID without a provider charge and preserves earlier capability results.

The retry advice takes earlier attempts into account, as described under [Gateway error codes](#gateway-error-codes). A damaged policy rules out an automatic retry. An Anthropic counting response accepted without a count stops provider fallback. If the gateway can return an estimate, it marks it with `X-Tollarch-Token-Count-Source: estimate` and `X-Should-Retry: false`. A non-2xx provider answer with reported usage, or a result whose acceptance is unknown, cannot become an estimate. Neither can a 2xx answer that has an error, a count that is not valid, or a body that cannot be read, also when another provider answered `404` before: the client gets `502 upstream_error` with `X-Should-Retry: false`. Both counting formats check the policy before they pass over a route that is paused, as other model requests do.

When the saved policy is damaged, unreadable or read too slowly for some requests, `GET /admin/api/channels`, `/admin/api/overview`, `/admin/api/overview/status`, `/admin/api/stats/flows` and `/admin/api/stats/events` have a `guardrail_alert`, and the inbox, the overview and the system health page show it. `state` is `unusable` (damaged) or `unreadable`, and `enforced` is `blocked` or `previous_valid`. A PostgreSQL replica reporting its own guardrail failure always reports `enforced: "blocked"`. With several processes on one database, `other_process` is `true` when another one refuses requests; Tollarch knows that from the requests it recorded in the last five minutes. A record does not name the process that refused, so `other_process` is left out while the answering process itself cannot read the policy or finds it damaged. A refusal recorded before the answering process last refused a request for want of the policy, or less than three seconds after that, is not counted. When a request on a PostgreSQL replica is refused because its second ends, the replica reports `unreadable` and `blocked` even if every read succeeds. Requests that get the policy in time are still served, and the alert ends when no request has run out of time for one minute. When reads overlap, the alert follows the one that started last. Overlapping reads of a healthy store can be refused without raising an alert.

When the policy is not valid, the answer to `GET` has `error.code` `guardrail_policy_unusable`, the `revision` to replace, `enforced` (`blocked` or `previous_valid`) and `saved`: what can still be read, without the text of any pattern. A field that is missing in `saved` cannot be read. `patterns_kept` counts the custom patterns that still work, and `patterns_damaged` has the places of the others in the list, from 1. `min_score` is `0` when every match counts.

`PUT` with `"replace_damaged": true` replaces a policy that is not valid. It starts from the strictest policy, so a field that is left out turns every kind on, personal data and internal providers included, and keeps the custom patterns that still work. `min_score` starts at `0`, so every match counts. The change history compares the new policy with what could be read of the old one, and says `unknown` for the rest. For a valid policy, `replace_damaged` changes nothing. Without it, a `PUT` that names every invalid field makes the policy valid again.

In `GET /admin/api/audit`, `guardrail_unchecked` lists the kinds that were off when the request was sent. It is recorded with the request and does not change with the policy. Personal data is left out while `enable_pii` is `false`. In the change history, each kind that was turned on or off is one change with `field` `guardrail_kind` and the kind as `subject`.

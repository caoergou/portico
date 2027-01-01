# Spend limits and billing

## Set one monthly limit for a teammate and an agent

The **shared group limit** counts both accounts’ spending on all non-exempt models this month, including before they joined. **Default limit for everyone** excludes service accounts. A personal **No limit** setting leaves the shared limit in effect.

1. Admins open **Members** → **Groups & limits** → **New group**. **Everyone in the group gets access**, so name a dedicated non-admin group Research → **Create group**.
2. **Set limits** → switch from **Limit per member** to **Shared group limit** → **Turn on shared group limit**. Enter the **Monthly** amount. Review the currency and impact → **Save shared group limit**.
3. Under **Models**, choose **No models** → select only the approved model. Check that it’s priced and [subject to limits](#in-the-admin-api) → **Save**. Other groups’ grants still apply.
4. **Members** → teammate’s name → **Manage** beside Group → add Research. This takes effect immediately.
5. **Service accounts** → **Manage** → **Groups** → **Edit groups** → add Research → check owner → **Save groups**.

<a id="check-a-shared-group-limit"></a>

**Verify** the same group, period and amount under **Also limited by** on the teammate’s page and **Manage** → **Usage, limits and billing** on the service account. [Verify access and both charges](#verify-in-console).

## Why was a request blocked with money left?

> $100 monthly limit − $90 settled − $8 held = **$2 available**

A $3 hold before the first attempt for either caller triggers `402 budget_exhausted`. Tollarch blocks the request before it reaches the provider. There’s no charge.

- **Members** can check the balance and reset time in **Models & limits**. Reduce the maximum output length or wait for more funds.
- **Need help?** Open the request in **My usage** → **Ask an administrator**. Agent owners can share the `X-Tollarch-Request-Id`. Keep keys and conversations private.
- **Admins** can [check the limit and holds at the time](inspect-request.md#402-which-limit-blocked-the-request) by request ID. Only an admin can resume spending. A key’s lifetime limit never resets.

## In the portal

<details markdown="1">
<summary markdown="block">

### How do I verify access and both charges in the console?

</summary>

<a id="verify-in-console"></a>

**Who else has access?** In **Models** for Research, click the count → **Allowed**. Check **Also allowed for**, then **Individual permissions** below the **Groups & limits** table. Other grants may allow more people to use the model. Confirm who relies on them before changing access.

**Both calls may cost money.** Finish admin tests and wait for holds to clear. Keep membership and the billing period unchanged. Avoid other traffic.

1. Note the monthly amount used by Research in **Groups & limits**. Have the teammate and agent each call the model once from their own client, with the personal and service keys respectively.
2. **Request records** → **Individual requests** → **Origin** → **Client requests**. Find the two calls by time, caller and model. Check success, cost and request ID in each record.
3. Wait for both charges to settle and holds to clear. Refresh **Groups & limits**. In one currency, **the increase equals the sum of the two charges** before rounding.

**Rounded amounts?** In **Request records**, select **Export CSV** and match both rows by request ID. The CSV omits group balance snapshots. [Check exact totals or test with curl](member-setup.md#check-both-callers).

</details>

<details markdown="1">
<summary markdown="block">

### How can admins change limits or pause spending?

</summary>

<a id="for-administrators"></a>

- Review trends in **Overview** (`/overview`). **Members** (`/people`) → **Paused or at limit** lists active members whose spending is paused or who have reached a limit, including a shared one. On a phone, open **Filters** and choose **Paused or at limit** under **Status**. A request can be refused even with money left if it would cost more than the remaining amount. Open a name to see the active rule, its source and holds for each period.
- **Closest limit** compares spend plus holds with the cap. A shared limit shows the name of its group. Select it to see who used it up, people and service accounts. When a limit refused the last request of somebody, the row says so and opens that request. Members who have reached a limit appear first, followed by those at 80% or more, then those without a limit.
- Select **Change limit** to use the group or everyone default, **Set an amount** or choose **No limit**. **Use the default** clears a no-limit choice for just one period. Review what will be left and whether the next request will fit. If another admin saved first, load the current limits.
- Change **Default limit for everyone** or a group’s **Limit per member** under **Groups & limits**. Review how many people will be affected and how many have already reached the new amount. Saving requires confirmation if it would block new requests. Leave an amount blank to clear that default.

No service account yet? Ask the teammate to [request one](member-setup.md#agent). An admin [selects Research at approval](member-setup.md#approve-account) and checks the shared limit before the owner issues a key.

**To pause spending**, open **…** on the member’s page → **Pause spending**. The limits stay in place. **Resume spending** applies the last saved amounts, including edits made during the pause. If the original limits are unknown, select **Check limits** and save them before resuming.

Pausing a group’s limit per member can leave a personal rule or another group’s limit in effect. Members can still call exempt models. To stop access entirely, check permissions and revoke the relevant keys or disable the account.

</details>

<details markdown="1">
<summary markdown="block">

### Where can members check their spend and key limits?

</summary>

<a id="for-members"></a>

- **Models & limits** (`/connect`) → **Spending limits** shows active limits, holds, balances and reset times. The time zone switch in the sidebar only changes the displayed time.
- Sort **My usage** (`/usage`) by cost to find the most expensive requests. Filters and sorting cover the selected period. Totals add known costs and count requests with unknown costs separately.
- **Personal keys** (`/keys`) lists each key’s calls and spend this month. Enter a key limit in the display currency. Tollarch saves and checks it in USD. It counts that key’s lifetime spend and holds. Until a request has a record, or if an old record has only a key name, the hold counts against every key of that member.

Run `tollarch status` for shared limits and the current key’s own limit. The endpoint below returns only the active personal, group per-member or everyone limits with holds and reset times. Use your gateway address and personal key.

```sh
printf 'Authorization: Bearer %s\n' "$TOLLARCH_API_KEY" |
  curl -q -fsS -H @- https://ai.example.com/v1/me/limits
```

</details>

<details markdown="1">
<summary markdown="block">

### What counts as spent

</summary>

**Spent this month** adds known costs from a person’s requests, including the known portion of interrupted requests. Holds appear separately. Compare the same person and billing month in **Overview**, **Members**, **Models & limits** and **My usage**.

- Limits reset in the gateway’s time zone. After a zone change, the month may start before the first. Check the start time shown. **Overview** filters by UTC day, **My usage** by the time zone selected in the sidebar.
- Spend includes exempt model costs and known amounts from requests with an unknown outcome or incomplete cost. The figure beside a personal limit shows how much is excluded from that limit.
- **Overview** and **Members** separate provider tests from personal spend. These tests can cost money but do not count toward the shared group limit.

</details>

<details markdown="1">
<summary markdown="block">

### How can admins export the bill and check a billing group’s spend?

</summary>

Open **Request records** → **Billing** (`/traces?view=billing`) to reconcile a period in your selected time zone. Pick a period and optional filters (billing group, **Unallocated**, member or service account, and whether to include administrator tests). To see one task, click its ID in the **Requests** table. The CSV column `x_tollarch_run_id` has the same value. Inspect settled totals per billing group and billing currency, and select **Export CSV** to download the matching FinOps FOCUS v1.3 file for that exact selection. **Settings** → **Instance & sign-in** → **Export CSV** → **Billing (FOCUS)** downloads the unfiltered bill for the entire gateway. Share only the rows a recipient may see.

Choose **Billing state** or select a count below **Settled total**. For example, select **Not settled yet** to find finished requests whose charges are still unknown. Select the same count again to remove that filter. The group totals and **Export CSV** cover all matching requests across every page. **Known zero** excludes requests covered by subscriptions.

If a stream stops after you receive output, Tollarch uses the provider's counts first. When a count is missing, it can estimate the charge from measurable input and the output delivered so far at the model's price. An estimate counts toward spending limits and releases the hold. Your request still shows that it was interrupted. Hidden reasoning, cache discounts and output generated after you disconnect can make the provider's bill differ. If no output arrived or a missing count or price cannot be established, there is no estimate. Earlier requests are unchanged.

Choose **Estimated** to see which charges in the settled total include an estimate. Match each request ID to the CSV column `x_tollarch_cost_estimated`. A value of `true` means the amount already counts toward the total. Do not add it again. Request records, My usage, member details and Task sessions also identify estimates. A charge that is still unknown stays outside the settled total.

**Subscription estimate** shows the metered value of subscription use alongside the settled amount. It stays separate from the bill. Check the same estimate for a billing group or an individual request. The group and period estimates cover every page. An incomplete estimate is unavailable. The FOCUS CSV has separate columns for the estimated amount and currency.

1. Match periods, time zones, currencies and the treatment of administrator tests and exempt models. Settled totals stay in each request’s stored billing currency (different currencies are never added together). Converted charges show their native amount, currency and snapshot exchange rate alongside the settled amount. Below the total, a neutral **No charge** line counts requests that cost nothing (**not billed** and **known zero** outside subscription coverage), and an amber **Not in this total** line counts only requests outside the total (**unpriced**, **not settled yet** and **in progress**). A request with a settled token amount and an unknown search fee is in the total with its token amount: its state is **Search fee not included**, and a line below the total counts these requests.
2. Count each request once on the bill even when several shared limits apply. Assign a person’s **billing group** on their member page (`/people/<id>` → **Group and permissions** → **Billing group**) and a service account’s under **Members** → **Service accounts** → **Manage** → **Billing group**. A billing group changes no model access and no limit. A change applies to later requests only and leaves a Change history entry. Unassigned callers and older rows without a recorded billing group appear under **Unallocated**.
3. A request keeps the billing group recorded for it. Tollarch reads the caller's primary billing group right after authentication for model, search, image, and HTTP skill requests; MCP calls read it once after the call is parsed and reaches a metered tool, token counting reads it only when recording a refusal, and administrator tests always appear under Unallocated.

Which totals include administrator tests and quota-exempt traffic:

- **Request records → Billing** (`/traces?view=billing`, `GET /admin/api/usage/billing`) and the **FOCUS CSV** (`GET /admin/api/usage/export.csv`) include **both administrator tests and quota-exempt traffic by default**. Select **Administrator tests → Excluded** (or pass `tests=exclude`) to omit administrator tests while keeping quota-exempt traffic.
- **Overview** (`/overview`) and **Members** (`/people`) include quota-exempt traffic in member spend and keep administrator tests separate.
- **Shared group limits** (**Members** → **Groups & limits**, `GET /admin/api/budget-pools`) follow **current group membership** (moving a caller moves its spend for the period) and exclude **both administrator tests and quota-exempt traffic**.

Use `GET /admin/api/usage/export.csv?month=YYYY-MM` for one UTC month, or `?from=<RFC3339>&to=<RFC3339>` for exact times in any time zone. Each request belongs to the period in which it started, even if it settles after the period boundary or other requests in the same task fall into another period.

</details>

## How limits, reservations, and billing work

<details markdown="1">
<summary markdown="block">

### Which limits apply when a caller has several?

</summary>

<a id="layers-periods-timezone-and-exchange-rates"></a>

**For each period**, use the first rule set below. If all three are empty, the caller has no personal cap for that period.

1. **Personal limit**. It can be higher or lower than the default, or explicitly **No limit**. Clear the personal settings to restore defaults.
2. **Limit per member**. Each group member gets a separate allowance, including service accounts. The highest group allowance wins. Compare currencies at fixed rates. If one group sets several amounts for a period, all apply and the lowest enters the comparison. With a required rate missing, the highest amount in each currency applies.
3. **Default limit for everyone**. This covers people only. Installation and upgrades leave it unset.

**Shared group limits and key limits apply independently.** Every check must pass. With a $150 personal limit, a $100 group limit per member and only $20 left in the shared limit, the person can spend at most another $20.

Disabled accounts’ spend for the period still counts. If Tollarch cannot establish group membership, for example for a deleted service account with spend this month, the shared amount is unknown. A failed policy or ledger read blocks the affected requests.

</details>

<details markdown="1">
<summary markdown="block">

### When do limits reset? How do currencies work?

</summary>

- The gateway uses one IANA time zone, `UTC` by default. Daily, weekly and monthly limits reset at midnight each day, on Monday or on the first of the month respectively.
- **Settings** (`/settings`) → **Instance & sign-in** → **Currency and exchange rates**. The console takes **1 USD in CNY**. The API and configuration file take the reciprocal rate. **Display currency** changes the display only. Use USD or a currency with a rate for limits.
- Prices keep their original currency. When Tollarch sets money aside for an attempt, it uses the exchange rate from that reservation to settle the charge in USD, even if the rate changes before the provider replies. A new reservation uses the new rate. Without a reservation, the rate at settlement applies. The ledger retains the original amount, currency and rate. Later changes leave settled charges intact. Currencies without a rate stay separate.
- When a limit needs a missing exchange rate and no other provider has a usable price, the model is hidden and calls return `503 missing_exchange_rate`. Look in **Inbox** or on the model page for the missing rate. Same-currency checks and zero costs require no conversion.

</details>

<details markdown="1">
<summary markdown="block">

### Which limit caused a 402? When does a hold end?

</summary>

<a id="pre-request-reservation-and-release"></a>

Check `error.limit_source`. Examples include `person.day` for a daily personal limit, `group.month` for a monthly limit per member, `everyone.month` for the monthly default and `group_pool.month` for a shared monthly limit.

- A shared-limit refusal usually hides group amounts from the caller. Look for `error.resets_at` on periodic limits. A lifetime key limit (`key.total`) and a pause (`error.reason` of `paused`) have no reset time.
- Before each attempt, including a switch to a backup, Tollarch checks limits and reserves money in one database transaction. For text, it estimates the cost from the input bound, maximum output and applicable prices. Once the cost is known, Tollarch records the charge and releases the hold in one transaction.
- Actual cost can differ from the estimate, especially for [video with audio](../known-limitations.md). If the video estimate exceeds the entire limit, the message gives both amounts. A reset will not help.

**The member’s page** separates running requests from those that ended with unknown costs. Expand the latter for the time, model, amount held, automatic release time and request record.

- After a cancellation, Tollarch settles a known cost immediately. With no reported usage and an unknown cost, the hold ends **2 minutes after the request ends**. Running requests keep their holds.
- For canceled requests with reported usage that cannot be priced, restarts or inconclusive 5xx responses, holds normally expire **24 hours after the request started**. Long requests renew holds. Check the release time shown.
- An admin can choose **Release** earlier. The charge stays unknown and the provider may still bill it, so actual spend could exceed the limit.

</details>

<details markdown="1">
<summary markdown="block">

### What do Unpriced, Pending and Not billed mean?

</summary>

<a id="known-spend-and-pending-records"></a>

- **Unpriced** means a price is missing. With a spending limit and no usable price, the model is hidden and direct calls return `503 unpriced_model`.
- **Pending** means the request is running or the provider has yet to report complete usage. The cost may stay unknown.
- **Not billed** covers local refusals, unsent requests, failed attempts to reach the provider and skill files served by Tollarch.

A dash (—) is an unknown rate. Only an explicit zero is free. Add a missing price to fix the issue. If an admin sets `quota_exempt: true` via the API, the model skips spending checks and holds. Tollarch still records usage and known costs and enforces daily call and token quotas.

</details>

<details markdown="1">
<summary markdown="block">

### Where a price comes from

</summary>

The model page names the source. Holds, bills and exports use the first source below with both input and output prices.

1. **Custom** uses the admin’s rates. Select **Remove custom price** to see the next price or the effect of leaving the model unpriced before saving.
2. **Official price** follows the maker’s public catalog entry selected for the model or [matched automatically](connect-provider.md#charge-the-makers-official-prices) for the account.
3. **From the provider** uses OpenRouter’s model list and shows when Tollarch read it. Other providers’ lists lack documented prices with currencies.
4. **Public catalog** ships with each release. Check automatic updates in **Settings** → **Model catalog**. Set `TOLLARCH_CATALOG_URL=https://models.dev/api.json` for updates every 6 hours. Rates the feed cannot express, such as hourly pricing, keep the bundled values and dates. A zero rate requires an explicit free offer.
5. **Priced as** another model can match `model-max-0902` with `model-max`. Check the price, source and date before selecting **Use this price**.

Sources 2 through 5 include the provider account’s contract multiplier. The page shows the adjusted price. For missing rates, check **Inbox** or **Models** → **Unpriced**. When entering prices, include cache hit and cache creation rates so requests with cached tokens have a known cost.

Catalog prices default to USD. For many models the catalog also has the CNY price that the maker publishes on its own platform in China: Alibaba Cloud (Beijing), DeepSeek, MiniMax, Moonshot AI, StepFun, Tencent, Volcengine and Zhipu AI. Some DeepSeek models at Alibaba Cloud and Volcengine have one too. Temporary discounts are not included. Set the exchange rate first, then edit the provider account’s **More settings** → **Preferred catalog currency**. Models without a CNY price stay in USD, such as those with a separate price for audio input.

</details>

<details markdown="1">
<summary markdown="block">

### Use the official price for a reseller

</summary>

If the account [charges official prices](connect-provider.md#charge-the-makers-official-prices), Tollarch matches models automatically. If a matched entry disappears, the next available price source applies.

With automatic matching off, open the price on the provider or model page. Match the maker and site your reseller uses. Prices in China and elsewhere can differ. Use **Custom price** or **Contract multiplier** if the reseller charges a different amount.

- For several models, select **Choose official prices for models without a price** on the provider page. Select models individually or by maker. If any changed in the meantime, nothing is saved and your selections remain.
- An official price uses peak rates. When the provider omits maximum input or output lengths, Tollarch uses the same catalog entry to estimate requests with video or no stated output limit.
- Enter rates manually if the maker is unknown. If the selected entry leaves the catalog, the model becomes unpriced until you choose again.

With the setting off, a name like `google/gemini-2.5-pro` does not select a price. Older prices derived from names are preserved. See [upgrade notes](upgrade-and-backup.md#prices-of-model-names-with-a-prefix).

</details>

<details markdown="1">
<summary markdown="block">

### Prices by the hour

</summary>

DeepSeek and some DeepSeek models on Alibaba Cloud Model Studio cost half as much off-peak. Peak hours are 01:00–04:00 and 06:00–10:00 UTC (09:00–12:00 and 14:00–18:00 in Beijing), Monday to Friday. Public holidays in China count as off-peak.

Tollarch reserves at peak rates and settles when the response **ends**. Alibaba Cloud documents this timing. DeepSeek does not specify the cutoff. Custom prices and official prices selected for resellers stay the same throughout the day.

</details>

<details markdown="1">
<summary markdown="block">

### Configuration and Admin API

</summary>

<a id="in-tollarchyaml"></a>

**Group budgets from configuration** set a monthly limit per member. This `tollarch.yaml` excerpt sets the time zone, exchange rate and a monthly USD 50 per member of Research. It grants no model access. The sample `CNY: 0.14` means USD 0.14 per CNY.

```yaml
timezone: Asia/Shanghai
exchange_rates:
  CNY: 0.14
groups:
  research:
    budget:
      USD: 50
```

<a id="in-the-admin-api"></a>

**Check model exemptions.** The group panel shows prices. As an admin, use the canonical model ID in `GET /admin/api/limits/models/{model}` and verify that `quota_exempt` is `false`.

**The Admin API** requires an admin session. Runtime changes override YAML defaults and survive restarts. Read the current `revision` with `GET` and include it in `PUT`. On a stale revision (`409`), reload and review the changes. Applied changes appear in the audit log.

**Shared group limit** uses `GET` or `PUT /admin/api/budget-pools/{group}`. Turn on `shared_pool_enabled` and set `shared_pool_currency` and `shared_pool_monthly_micros`. Amounts are in millionths of the currency. Use a positive monthly limit. Zero removes the limit for that period. Preview the impact with `GET /admin/api/budget-pools/{group}/preview?pool=…`.

All the paths below start with `/admin/api/limits/`. See the [API parameters](../api.md#spend-limits).

- Use `GET` or `PUT` on `settings` for time zone and exchange rates, or `models/{model}` for `quota_exempt`.
- Use `GET` or `PUT` on `everyone`, `groups/{group}` or `members/{user}` for default, group per-member or personal limits respectively. A zero YAML budget leaves the period uncapped. A runtime `amount: 0` blocks calls subject to that limit.
- For `GET`, append `/preview?limits=[…]` to the everyone or group path to preview changes. Append `/policy` to a member path to see active rules and `?limits=[…]` to try proposed amounts.
- Use `PUT` on a member or group path with `/pause` and set `paused` to keep limits when pausing or resuming. Writing `amount: 0` directly to a personal or per-member group limit discards the original limits. Save them again before resuming.
- Use `GET members/{user}/holds` to list holds and `DELETE members/{user}/holds/{request_id}` to release one.

</details>

[Connect a teammate or service account](member-setup.md) · [Inspect a request](inspect-request.md) · [Roadmap](../roadmap.md) · [简体中文](limits-and-billing.zh-CN.md)

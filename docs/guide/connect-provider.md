Getting started · 2 / 3 · [简体中文](connect-provider.zh-CN.md)

# Connect your first provider

> This guide describes the source tree. See the [roadmap](../roadmap.md) for the first public release checks.

Start with one model to verify access, price, and a successful call. **Save and test** sends a real request and may incur charges.

## Before sharing a Coding Plan through the API

Check the terms for the exact provider, plan, region and client. Forwarding a subscription, sharing it with colleagues or automating calls may violate the agreement and lead to restrictions, suspension or a ban. For example, [Alibaba Cloud's FAQ](https://help.aliyun.com/zh/model-studio/coding-plan-faq) restricts sharing personal plans.

Importing, saving or testing a new subscription grants no access. A preset or risk acknowledgement grants no extra rights. Portico blocks approval for plans it identifies as restricted. Check the contract even when no restriction appears.

1. Open **Providers → Add provider → Subscription access** (`/vendors/new/subscription`). Choose a plan, or select **Other · Organization API agreement** and verify the HTTPS address. Restricted plans show their terms without asking for a key. For an eligible plan enter its organization API key and model IDs. Presets use OpenAI Chat. For a custom address choose the protocol first. If an API already uses the model name, give the subscription a separate name. Choose **Save and review**. This saves the account without testing the provider, granting model permissions or approving distribution.
2. Review the saved account. You can return to it under **Providers → Subscriptions → Accounts**. Use **Models** to change who can use each model. Check the actual address, upstream model, fixed names and any metered primary. Expand the counts to see who already has model access. Future members follow the same model permissions.
3. Check the plan, region, eligible callers, fee and expiry. If evidence is missing, choose **Download verification form**, follow the operator steps below and reopen the review. For a service account conflict, choose a model with suitable permissions under **Models**. Check that the provider stops at the limit with auto-purchase and balance debit off. Choose **Approve access** once.
4. In **Overview**, click the member’s name. Under **Usage source**, select a subscription to see its requests for the same dates. Two plans can share a name. Use the short reference to tell them apart. Open a request to check the actual account. A zero request cost does not confirm the provider deducted any allowance.
5. **Withdraw access** stops new calls on that subscription. Requests already sent may consume quota. History stays available. A different key, destination or fixed name needs review. See the [API contract](../api.md#subscription-distribution-consent).

After a disconnect, choose **Retry** to check the original operation. Review the current state after refreshing. Even a backup change requires a fresh review of that fixed name.

**Subscription** and **Metered API** identify each usage source. A request that never left Portico stays in the log and does not affect the shares.

Open a member’s page or expand **Usage, limits and billing** for a service account. Under **Usage source this month**, select a row to review the same requests and dates. The count follows the caller. Requests by a service account stay with that account. Open a request to check the actual account and expand **Account selection details** for the recorded resources.

Open the **estimated amount** in the request details to see how Portico values subscription use. It applies the model’s metered rates at the time of the call to reported usage, including cached tokens. The subscription estimate excludes plan fees and does not debit a budget. The subtotal covers every page of the filtered results and appears only when all subscription usage can be valued. Metered API charges stay separate.

**Subscriptions → Usage and resets** shows linked, read-only reports. On a fixed window, the tick shows even use at the time of the reading. If the fill passes the tick, usage is ahead of that pace. Unexpired resets can include unavailable grants. Open **Resets** to check the limits of each grant. Automatic reads sample a local file every five minutes without sending model calls or spending resets.

**Available 0 / 20 · 18 enabled** means that the supplier limits currently block all 18 enabled accounts for the model. Check the limiting window first. If the weekly allowance is empty, a short-window reset alone cannot restore access. A rolling window shows only the next partial release. A dash means the evidence is incomplete. This estimate of capacity cannot guarantee a successful call.

Use the account ID to distinguish identical names. After replacing a key, verify the report and reconnect it. The page checks for a fresh local reading when the current one expires.

Members keep their existing key and model name. They see their usage and unit prices. The account pool, billing arrangement and plan fee are visible only to administrators.

Portico records token usage separately from the plan fee. It does not switch a subscription request to a metered backup. An existing metered primary shown during review and separate metered model names keep their own prices. A name protected at approval stays protected after an account is removed.

### Add or pause a second account

Use **Subscription access** again and select the same public model. Verify
that both agreements [permit switching](../api.md#managing-interchangeable-accounts).
Check the preview before approval. If available accounts increase from one
to two while allowances stay at one, the accounts share a limit.

Under **Subscriptions**, open an account to see the affected models.
**Pause account** stops it across models. **Pause model subscriptions**
also covers accounts you add later. Review who will stop or resume, then
confirm. Requests already sent can still consume quota. Restoring a model
leaves individually paused accounts stopped.

Portico prefers the previous eligible account for an ongoing conversation.
If a provider requires the original conversation and it is unavailable,
start a new one. In request details, expand **Account selection details** for
the reason. Cache usage comes from the provider separately.

### Verify the agreement as the deployment operator

Set `PORTICO_SUBSCRIPTION_DIR` to a directory mounted read-only on every gateway, for example `/etc/portico/subscriptions`. Use the [agreement file example](../api.md#subscription-agreement-file). Keep the downloaded filename, binding and destinations. Omit keys. Verify the plan, region, HTTPS terms URL, review date and expiry with the provider.

When your provider confirms that two accounts draw from the same subscription, use the [optional instance fields](../api.md#subscription-agreement-file) in each account’s agreement. Keep the subscription ID for a verified renewal and change it for a replacement. Without this evidence, Portico keeps each key and agreement separate.

Set `use` to `organization_members`, or to `organization_members_and_services` when automation is explicitly permitted. Set `overage` to `provider_stop` and both `automatic_purchase` and `balance_debit` to `off` only after checking the provider enforces those conditions. The file cannot change the provider settings.

Omit `plan_fee` if unknown. A USD 12.50 monthly fee is `{"micros":12500000,"currency":"USD","period":"month"}`. Install the form as a regular file in that directory and refresh the review. Review expired or changed terms again. Download a fresh form after replacing a key.

### Connect through a provider plugin

In **Plugins → Provider**, look for **Subscription · Model calls**. Review the publisher, destination and terms. After installation choose **Connect subscription** to open that plan. Download the verification form with its plugin reference and send it to the operator for [review](../api.md#author-a-provider-preset). Verify the plugin and version before granting access. **Usage only** plugins can read reports independently.

Disabling a plugin stops new calls. Select an affected account to review or withdraw access. After a version change or reactivation, update the reference and approve again.

## Add a usage report

In the public demo or a local demo without a staged catalog, open **Plugins → Studio usage · Demo → Review and install**. Check the read-only access, select **Install demo plugin**, then **Connect sample report**. This tab shows a sample weekly limit. No package is downloaded and nothing changes on the gateway. Disconnect the sample before removing the plugin.

Open **Plugins** and choose **Provider**. Look for **Subscription** and the
**Usage only** permission. You can also search for a vendor or product.
Check the source, permissions, terms and signing key, then install the entry.
Choose **Connect a report** and enter the name supplied by your operator.
Select accounts only if they share this allowance. You can read a report
on its own. Installing a reader never opens model access or signs anyone in.

For shared balances, compare the supplier entitlement with the organization's approved agreement. Select a verified account under **Connect report** and copy its **Allowance reference** to the collector. When the references match, Portico counts the shared balance once. Open **Requests** to compare the gateway records for that period. The supplier may include other clients or report later.

An account can have both private and shared limits. Connect one report per billing resource. If several limits apply together, the last one to recover determines when to check again. If their relationship is unknown, check the supplier terms before relying on the available count.

For a daily export, leave accounts blank. Check the report date and usage. A daily total gives no current balance.

## Import an existing configuration

1. As an administrator, open **Providers → Add provider → API access**. Paste only the fields you need into the key field. Smart Paste reads JSON from Claude Code, OpenCode, Cline or Roo Code, Codex TOML, `.env`, `curl` and supported cloud IAM credentials offline in your browser. Pasting alone sends no key or probe.
2. Check the provider and **Region**. For example, choose **Bailian Public (China)** for a mainland metered account. Personal coding plans cannot supply the organization.
3. Below the key, confirm both **Target origin** (scheme, host and port) and **Outbound proxy** before selecting **Fetch models** or **Save and test**. Either action can send your key. Change the proxy under **More settings** if needed.
4. Confirm **Settlement mode** for metered or free API usage. If Smart Paste recognizes a subscription address, follow the link to the matching plan and enter its key there. Only the public plan identifier is carried over.

| Purchase | Settlement mode | What Portico records |
| --- | --- | --- |
| Metered service | Pay-as-you-go (`paygo`) | Usage at catalog or custom rates. For 20% off catalog prices, enter `0.80` under **Contract multiplier** |
| Fixed-fee plan permitting API forwarding for your organization | Subscription / Coding Plan (`subscription_quota`) | Actual usage and an estimated settlement at the metered rates recorded for the call. The fixed fee is separate |
| Dedicated free allowance | Free / trial quota (`free_pool`) | Token usage at zero cost. A missing price alone does not qualify a model for this mode |

**A reseller that charges official prices.** Some resellers charge the maker's official price times one fixed multiplier. After adding the provider, open **Edit provider → More settings → Billing policy** and turn on **Charges the makers' official prices**. Enter the multiplier and choose the currency that the provider charges. For a currency other than USD, also enter how much of it your contract counts for 1 USD. For a quotation of 7.2 CNY per official dollar, enter `1`, `CNY` and `7.2`.

Portico then works out the price of each model from the public catalog:

| The maker publishes | Price at a multiplier of 0.9, charged in CNY at 7.2 |
| --- | --- |
| A price in the currency you chose, such as 12 CNY | 12 × 0.9 = 10.8 CNY. The rate of the contract plays no part |
| No price in that currency, but one in USD, such as 5 USD | 5 × 0.9 × 7.2 = 32.4 CNY |
| Neither of the two | No official price by itself. When the catalog has an amount that it converted to USD, you can confirm that one |

The currency of the contract decides which price list counts. `qwen3.8-max`, for example, has a CNY price on the Chinese site of its maker, and a contract in CNY uses it. A contract in HKD uses the USD price of the global site, times the rate.

An official price is always the peak price. Long-context and cache prices are worked out in the same way. The public catalog keeps each price with six decimals for a million tokens. The contract starts from that saved price, and the result is rounded once, after the multiplier and, for a price in USD, the rate. When the public catalog changes a price, the new one applies to later requests.

**Which models get the price by themselves.** Portico looks for the model ID of the provider, then for the model whose price you accepted for it. Letter case does not count, and a dot and a dash are the same: `gpt.5.5` is `gpt-5.5`. The maker may stand in front, as in `openai/gpt-5.5`. It has to be the maker's ID in the catalog or one of the names `x-ai`, `z-ai`, `mistralai` and `tencent`. Exactly one entry has to fit.

**Which models you confirm.** A prefix that is not the maker, a region, a version of a cloud, or a date without a price of its own can mean another price. Examples are `vip/gpt-5.5`, `global.anthropic.claude-sonnet-4-6-v1:0` and `deepseek-v4-pro-0813`. Portico names the candidate and waits for you. It names one only when your contract can use its amount: a price in the currency of the contract, or one in USD. A name with an addition such as `-high` or `:free` has no candidate, as in `vip/gpt-5.5-high`.

Before you save, the form lists the price of every model with its currency, its source and the amounts of the maker. When the API formats of a model have different prices, each has a line. Check them against the quotation, above all whether the reseller starts from a CNY price or from a converted USD price. For the other models:

- A price that you set for a model stays. If you chose an official price for a model earlier, it is now worked out with the multiplier, the currency and the rate of the provider.
- Without a match, the price from the provider, the public catalog or an accepted other model applies, times the multiplier and in its own currency. It can be another currency than the one of your contract.
- To confirm candidates, save, then select **Confirm official prices** on the provider's page. The list has every model with a candidate, also when another price applies now. Each line shows the price now and the one after, and the models without a price come first. The number on the button counts only those, so it goes away once every candidate without a price is dealt with. Nothing is ticked in advance, and ticking all models of a maker leaves out those with a custom price. When you tick such a model by itself, confirming replaces the custom price.
- For a model without a price and without a candidate, save, then select **Set price** in its row on the provider's page. The row says why there is no price. Type the amounts in the currency beside the fields, which is the one of your contract. They are charged as typed, without the multiplier.

While a provider charges official prices, its default prices are not used, and the form hides them. The saved ones stay and apply again when you turn the setting off.

Set an exchange rate for the currency in **Settings**. Without one, members whose limit is in another currency cannot use these prices.

**Off-peak rates** apply automatically to pay-as-you-go catalog prices. A custom price overrides both the schedule and the contract multiplier.

If you maintain a catalog, check the provider, region and [catalog example](https://github.com/caoergou/portico/blob/main/internal/catalog/enrichment_test.go) for your Portico version. For a model with a single `off_peak` window, 09:00–11:00 in Beijing is 01:00–03:00 UTC. Count minutes from midnight UTC. Set `start_minute_utc` to `60` (inclusive) and `end_minute_utc` to `180` (exclusive). For half-price input and output, set both `input_bps` and `output_bps` to `5000`. If your version lists `peak` windows instead, those mark full-price hours.

## Enter a key manually and grant access

If you imported a configuration, continue at step 3. Once the model is enabled, members of authorized groups can see it under **Models & limits**. A new subscription route also requires approval for those members. If you publish a fixed model name, use it when [checking client setup](member-setup.md). You can set [shared group limits](limits-and-billing.md) separately.

1. Sign in as an administrator, open **Providers** (`/vendors`) and select **Add provider → API access**.
2. **Choose a provider and paste its API key**:
   - Pick a built-in provider preset (**OpenAI**, **Anthropic**, **Google Gemini**, **Azure OpenAI**, **DeepSeek**, and others) or **Custom compatible API**, and give the account a display name.
   - Paste the provider API key. Portico seals it with AES-256-GCM bound to that provider's origin and never shows the plaintext key again. Changing a provider origin requires re-entering the key.
   - Built-in presets use their reserved provider IDs. For a custom compatible endpoint, the portal derives a lowercase provider ID automatically from the display name; if you need a specific custom ID (`[a-z0-9-]{2,32}`), set `provider` via the Admin API.
   - **Native Google Gemini**: the **Google Gemini** preset knows the OpenAI-compatible endpoint (`/v1beta/openai`) and the native endpoint (`/v1beta`). A published model gets one route per API format the provider supports, shown as one row, so Gemini CLI and the Google GenAI SDK can use the native `/v1beta/models*` paths without extra settings.
3. **Select models, review pricing, and choose group access**:
   - Pick models discovered from the provider or from the `models.dev` catalog, or enter a provider model ID manually. The newest generation of each line stays open unless the whole line is over a year behind the latest release of its kind. **Select all current** leaves out **Earlier models** even when expanded. Search or filter to include them. Retired models stay separate.
   - For a private ID, open **Enter model ID**. Type the ID your provider gave you. Search for the matching catalog model by name, provider or release date and select it before you choose **Add**. The results favor the maker’s listing. Type the seller’s full model ID to find its listing. Selecting a model saves its ID, not a price. For an ID outside the catalog, choose **Use this ID**. The model supplies capabilities and limits. At a provider that charges official prices, the price editor in the model row shows the price that applies without one of your own. At others, the page cannot show it before you save. After you choose **Add**, set a price in the model row, or save and check the price Portico uses on the provider’s page. Members with spending limits cannot use unpriced models.
   - Review the pre-filled input, output, and cache-read prices (per 1M tokens). A price is kept in the currency you enter, such as CNY for a mainland supplier; set its exchange rate in **Settings**. Without one, members whose spending limit is in another currency cannot use the price. **Edit price** sets a contract price.
   - Later, the model's page names the source of each price: **Custom**, the **Official price** of the maker, **From the provider**, **Public catalog** or **Priced as** another model. **Remove custom price** under **Settings** says first which price then applies. Save applies the removal with your other edits. Cancel discards them together. If someone else saved first, compare the saved settings with your draft, then keep your edits or discard them. Only the fields that you changed are kept, and keeping them still requires Save. If the currency of the saved price changed, enter your amounts again. For a provider that resells models, the price form offers the official price of the maker. A model without a price says what follows from it; see [Where a price comes from](limits-and-billing.md#where-a-price-comes-from).
   - For your own use, leave **Open to groups** empty, and remove any group that is already selected. You can continue if it says “No member groups available.” To share new models, select the groups that need them, or open the models later in **Members** → **Groups & limits**. Existing model names keep their current group rules.
4. Select **Save and test**. Portico sends one small verification probe (capped at 64 output tokens) to each newly added model. When all probes in the batch succeed, the saved models are enabled automatically; if any probe fails, the newly saved models remain disabled until repaired and re-tested.

## Multiple accounts, failover, and `<provider>/<model>`

### Several providers for one model

When two or more providers serve the same model, the model's page lists one row per provider in order: **First choice**, **Backup 1**, and so on. Move a row up or down to change the order; the whole order is saved in one change. A provider that serves the model in several API formats still has one row, with the formats as labels. **Remove from this provider** takes the model off that provider; past requests keep their records.

- Requests go to the first choice; a backup is tried only when the first choice cannot answer before a response starts.
- A failed subscription attempt ends the request, even on a refusal that would allow another route for pay-as-you-go traffic.
- Portico fails over to another eligible route only on safe pre-acceptance errors (for example, HTTP `429` with no reported usage).
- Portico **never** replays a request once output has reached the client, usage was reported, or provider acceptance is unknown.

### Pinning a provider with `<provider>/<model>`

Members normally send the canonical model name listed by `/v1/models` (for example `gpt-5.4` or `gemini-2.5-pro`). When a model has routes across multiple providers, a caller can target one provider explicitly by writing `<provider>/<model>` (for example `openai/gpt-5.4` or `gemini/gemini-2.5-pro`):

- Authorization and usage rollups still follow the canonical model name.
- Routing and any permitted failover stay strictly within enabled accounts of that named provider.
- If the request also specifies `provider.only` or `provider.ignore` in the body and the intersection with the named provider is empty, Portico returns `400 provider_conflict` before egress.

## When the provider changes a model or price

1. Open **Inbox → Provider changes**, or select **Open in Inbox** beside the price on a model’s page. Automatic refresh reports new candidates, changed quotes and dated retirements. A missing model may reflect limited permissions.
2. Open a notice. Check the affected fixed names, groups with access and request counts by member or service account over the last 30 days.
3. Check the current price and its source. The provider may already charge the new rate. A catalog refresh or upgrade can change future charges before the next list check.
4. **Close notice** removes it from Inbox. **Remind me in 24 hours** moves it to **For your information** and keeps it on the model’s page. Neither action changes billing, past charges, access or fixed names.

**How to read the figures**

- **Coverage.** Price and retirement notices cover configured models and those used in the last 30 days. The first successful read at each address sets a baseline. Existing retirement dates create no notice. Nor do manual reads with automatic refresh off.
- **Price changes.** Inbox compares the first and latest quotes. Returning to the original price clears the notice. Switching to a subscription or free pool clears price notices. Returning to pay-as-you-go starts a new baseline at the next read.
- **Estimate.** Portico prices the same usage at both published rates, excluding custom rates and discounts. It counts unknown costs separately and omits them from the estimate. Different currencies or no usable records mean no estimate.

## Replace a model behind a fixed name

**Administrator** → **Models → Fixed model names**, or open the fixed name in a retirement notice.

1. **Edit** → choose a model and fallback order → **Review change**. For a suggested successor, select **Review [model name]**. Review sends no tests.
2. Compare **Current** and **Proposed** providers, prices, groups and limits. Expand the caller counts for the last 30 days.
3. Check tools, streaming, context and conversation continuity. Ask the client owner about each **Unknown** item before checking its box.
4. **Confirm replacement** keeps the same address and fixed name. New requests use the reviewed order. If the review expires, reload and review again.

**Direct model ID?** Update that client separately. Get approval for any charges before testing a tool call and a follow-up with the intended client.

**Before you switch**

- **Unknown.** Tool use comes from requests that declared tools in the last 30 days. Older records may lack this information. Wait for pending requests to finish.
- **Tools or streaming unverified.** On the proposed model, open the provider menu → **Test tools, images and more**. Text alone cannot verify tools. Get approval for possible charges before selecting **Test feature**.
- **Subscription approval.** Keep the current order. Under **Providers → Subscriptions → Accounts**, check the fixed names and paid destinations. Approval of the old order does not cover a replacement.
- **Incompatible.** Check API formats, input size, access and limits. Choose another model.
- **Pinned conversations.** Removing their target stops them with HTTP 400. The previous model is not added as a fallback.
- **Skip review** bypasses compatibility checks. Use it only after checking access and limits yourself.

**After the change**

- Select **View last change**, then **Refresh** in the page header. Check failures since the change within the last 30 days. Open **Latest failure** for the request.
- **Restore previous models** requires a fresh check of the original order and a recent success on an available route for the previous first choice. If the old model is gone, keep the current order and select **Check providers**.

## In YAML config

For Git-managed configuration, you can also declare static models as YAML manifests in a directory listed under `plugin_dirs` in `portico.yaml` (`plugins/` is loaded automatically only when both `plugin_dirs` and `optional_plugin_dirs` are unset):

```yaml
# plugins/model/deepseek.yaml
id: model-deepseek
kind: model
name: DeepSeek
catalog:
  source: models.dev
  provider: deepseek
  models: "*"
upstream:
  url: https://api.deepseek.com
  protocol: openai-chat
supply:
  api_key: { secret: true }
  price_override: {}
meter:
  - dim: tokens
    quantity: response.usage
    price: { from: catalog }
credential: org
defaults: { entitled: everyone }
```

Supply the secret via the environment variable `PORTICO_SECRET_<ID>_API_KEY` (uppercase, with hyphens replaced by underscores—for `model-deepseek`, set `PORTICO_SECRET_MODEL_DEEPSEEK_API_KEY`).

Validate your configuration and manifests before restarting Portico:

```sh
portico-server validate -config portico.yaml
```

---

[← Install](install.md) · [Connect people and agents →](member-setup.md)

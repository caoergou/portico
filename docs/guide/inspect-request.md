# Inspect a request

**`402 budget_exhausted`? Don’t retry yet.** **The blocked attempt costs nothing.** If a fallback was blocked, look up earlier attempts by request ID. Completed steps and retries may cost money.

Once spending is enabled and the hold fits, **retry only the unfinished step**. [Check when to retry](#402-which-limit-blocked-the-request).

Send your admin the **full request ID and error code** privately. Omit chats, code, keys and logs.

## In the portal

- **Member** · Search by ID and date in **My usage**. Open the request for next steps. When shown, **Ask an administrator** copies a message.
- **Service account owner** · Check status and key names in **Personal keys** → **My service accounts**. Your usage excludes the agent’s calls. An admin can check them.
- **Administrator** · **Request records** → **Individual requests** → paste the full ID → **Enter**. Check the caller, reason and cost.

<details markdown="1">
<summary markdown="block">

### Get the request ID

</summary>

- Copy `X-Tollarch-Request-Id` from the gateway response headers or `request_id` from a JSON error. For an agent, use the response from the failed step.
- **My usage** (`/usage`) also lets you copy the ID from a request. The message for an administrator includes the model, time, result and record link. It omits request content and keys. Send it yourself after copying.
- **An ID but no record?** Check the account, date range and filters. Early refusals can have an ID without a usage entry or request record. These include authentication failures (`401`), incomplete setup (`503`), unknown model names and malformed JSON rejected before recording.

</details>

## Retries and charges

<details markdown="1">
<summary markdown="block">

### 402 · Check limits and holds

</summary>

<a id="402-which-limit-blocked-the-request"></a>

**Check all attempts for the request.** The blocked attempt never left Tollarch. Check the results and costs of any earlier attempts before trying again.

1. Administrators compare **Limit at the time**, **Spent**, **Already reserved** and **This request needed**. For example, $100 minus $90 spent and $8 reserved leaves $2. A $3 reservation fails.
2. Follow **View current limit** or **View key** when available. The settings may have changed. Today’s balance cannot tell you how much was available if an older record lacks details.
3. Admins check agent limits under **Members** → **Service accounts** → **Manage** → **Usage, limits and billing**.

Members can check their balance and reset time in **Models & limits**. A **Shared group limit** refusal omits group amounts from the member’s record.

**When can I retry?** If `X-Should-Retry` is `false`, avoid automatic retries. If it is `true`, respect `Retry-After`. With no hint, check the outcome first.

**Which limit?** Look for `error.limit_source` in the response.

- For a periodic limit, wait for a hold to clear or the limit to reset at `error.resets_at`. You can also reduce the maximum output length or ask an administrator to [review the limits](limits-and-billing.md). The reservation must fit every applicable limit.
- If `error.reason` is `paused`, ask an admin to check the source. For a zero default, adjust the default or the personal limit. For a paused person or group, verify the saved limits before selecting **Resume spending**.
- `key.total` is the key’s lifetime spending cap. It never resets. Check how much is left on that key.

</details>

<details markdown="1">
<summary markdown="block">

### 408 · Did the upload finish?

</summary>

**Tollarch’s `upload_incomplete` means this attempt never reached a provider.** Check your connection and the client’s timeout before retrying. A proxy can also return a timeout. If you only saw a disconnect or a proxy error, check the request record before sending the same work again.

**Administrator** · If the request appears in **Request records**, open it and check **Upload from client**. This shows the bytes Tollarch read and how long that took. If a proxy collected the body first, the client may have waited much longer.

**No record?** Token counts, for example, can return this error without a request record. Look for `body_bytes` and `upload_ms` in the gateway log by request ID or by time and path. If there is a proxy, check its status and timing too.

#### Clients in another region

At 20 KiB/s, uploading 2 MiB takes about 102 seconds. Tollarch allows 10 seconds for headers, then keeps an active upload open while bytes arrive at or above 4096 bytes per second (15 seconds initial grace and 15 minutes total ceiling by default), configurable via `upload.min_bytes_per_sec` / `TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC` and `upload.max_duration` / `TOLLARCH_UPLOAD_MAX_DURATION`. Model POST requests also accept `Content-Encoding: gzip`, and inbound cleartext HTTP/2 (`h2c`) multiplexes concurrent turns. At 20 KiB/s a 2 MiB upload completes under the default progress rule, though a nearby buffering proxy still helps on lossy links or strict client and proxy timeouts.

For a team far from the gateway, a trusted HTTPS reverse proxy near the team can **buffer the request** before forwarding it over a faster link. This can prevent the timeout. The client still has to upload the whole request.

- Forward the model paths your clients use under `/v1/` and `/v1beta/` (Gemini). For monitoring, use `GET /healthz` for liveness and `GET /readyz` for readiness. Keep sign-in, setup codes and the console on the main address.
- Use HTTPS from the client to the proxy and from the proxy to the gateway’s HTTPS endpoint. Preserve the method, path, query, credentials and [gateway’s `Host` header](install.md#public-url-https-reverse-proxy-and-trusted-proxies). Keep credentials and request content out of logs. Restrict access to temporary files if the proxy buffers to disk.
- Check the client and proxy timeouts and body size limits. Disable automatic retries of model calls. Turn **response buffering off** so streamed tokens arrive as they are generated.

Use a simulated provider to compare a small request with a larger one on the same route. Compare the time the client waited with the upload time Tollarch recorded.

</details>

<details markdown="1">
<summary markdown="block">

### Other errors · 401, 403, 429, 502, 503

</summary>

| Gateway error | Next step |
| --- | --- |
| 401 `unauthenticated` | Check that the key is valid and the account is enabled. |
| 403 `not_entitled` | Members can request access under **Models & limits**. For an agent, ask an administrator to check its groups and [grant model access](member-setup.md#grant-model). |
| 429 `quota_exhausted` | Wait for the daily usage limit to reset. |
| 429 `session_paused` | Select **Resume** in **Task sessions**. For an admin pause, ask an admin to resume. You can also wait for expiry. |
| 502 `upstream_outcome_unknown` | The provider may have run and billed the call. Check the record to avoid running it twice. |
| 503 `unpriced_model` | An administrator can check and set the price in **Models** → **Unpriced**. |

Check the [gateway error code](../api.md#gateway-error-codes). For model calls, avoid automatic retries when `X-Should-Retry` is `false`. When it is `true`, observe `Retry-After` if present. If the retry advice is missing, check the outcome first.

</details>

<details markdown="1">
<summary markdown="block">

### Can a cancellation or timeout cost money?

</summary>

**Yes.** Check whether the provider received the request, then look at the charge.

- **Not billed** · Tollarch stopped the request before sending it, or the provider refused it without reporting usage, for example with HTTP `429`. These refusals stay out of the unknown cost counts on **Providers** and **Models**.
- **An amount** · Review the usage and cost breakdown. For a model added in the console, a backup provider’s charge appears in the same record.
- **Pending** · Check the amount still held and when it will be released. Releasing a hold restores available budget. Check the provider invoice for the actual charge.

Administrators can select the unknown cost count on **Overview** or choose **Cost** → **Unknown** in **Request records**. Select a reason to see its requests. Keep unknown amounts separate from zero.

| Reason | What to check |
| --- | --- |
| **Unpriced** | Open the model and set a price. It applies only to new requests. |
| **No usage reported** | Review the providers and models listed. |
| **Ended early** | The client canceled or the call broke off before usage was known. Check how many requests still hold funds. |
| **Still running** | Check again after the request ends. |

The last three show **Pending** for cost. A finished request explains why.

</details>

<details markdown="1">
<summary markdown="block">

### How do I set a run ID and compare costs?

</summary>

<a id="trace-one-run-of-a-job"></a>

The client picks a new ID for each run. For one weekly report, the agent adds the `X-Tollarch-Run-Id: report-42` header to both requests. Tollarch returns a distinct `X-Tollarch-Request-Id` for each one.

| Run ID | Step | Example request ID |
| --- | --- | --- |
| `report-42` | Summary succeeded | `req_week_01` |
| `report-42` | Report refused | `req_week_02` |

For the second step, send `req_week_02` to your administrator. [Got a 402? Check the limit](#402-which-limit-blocked-the-request).

**Compare weekly reports** in **My usage** for your calls or **Request records** as an administrator. Ask an admin about agent runs.

Pick a period covering both runs → **Task sessions** → open this run → **Compare with an earlier run** → select last week’s report from the same caller. The runs must not overlap.

<details markdown="1">
<summary markdown="block">

#### Find cost differences by model or step

</summary>

Start with the costliest request to check latency, cache usage and failures.

- Check the currency. Totals include known charges only. **At least** means that a cost is unknown, but the difference is at least this much. **Costs incomplete** means that nobody can tell yet which run cost more. Shares use this run’s known costs.
- A request without a recorded model shows its amounts and is **not compared**. Label its step to compare it.
- Requests are grouped by model by default. To compare steps, select **Label steps**, give matching requests the same label and select **Apply labels**. Labels last only for this comparison.

</details>

<details markdown="1">
<summary markdown="block">

#### Mark a run and pause new requests

</summary>

- Use a fresh opaque ID per run. It applies only to the member or service account sending it. Tollarch stores a hash of the marker. Keep the request ID for looking up a single call.
- Send the run header once per request and omit `X-Tollarch-Session-Id`. Use up to 4096 bytes without spaces, commas or control characters. Keep names, keys and prompts out of IDs. See the [API reference](../api.md).
- For models added in the console, provider attempts for one call share a request ID. A statically configured model without a hold can have a different request ID for each attempt.
- Open the marked run in **Task sessions**. Image generation, MCP tool calls and skill reads appear alongside model requests and web searches. Use a step’s request ID to check its charge in the CSV. Only a task with a model request or web search can be paused.
- **Before pausing**, check for a distinct run or session ID. A shared prompt cache key cannot identify a job. Time-window estimates cannot be paused or used for exact cost allocation.
- A pause blocks later matching requests. Calls already sent may still incur charges. Tollarch cannot stop an external job. Check the system running it for completion and output quality.
- A paused task cannot read authorized skill files or download an archive containing them with the same run or session ID. HTTP returns `429 session_paused`. The MCP tool `get_skill` returns an error with a request ID. The refused read costs nothing. Resume the task or wait for the pause to expire before trying again.

</details>

</details>

## Administrator checks

<details markdown="1">
<summary markdown="block">

### Filter requests, tests and CSV exports

</summary>

In **Request records** (`/traces`), search by ID, member, model or service account name. If Tollarch cannot read service account names, matches may be missing and the CSV for that search is unavailable.

- Select a period. Filter by result, cost, type, member, model, provider, client, origin, IP address or **Several attempts**. On a phone, select **Filters**. Use × to remove one filter. **Clear filters** preserves the search and dates.
- Search and filters cover all pages, including tool calls. Select a chart bar to narrow the period. **Export CSV** includes all matching records.
- Switch between your browser’s time zone and **UTC** at the bottom of the sidebar. **Today** and selected dates follow this choice. Select a time to see and copy both zones. Filtered links preserve exact start and end times. CSV column `time_utc` always uses UTC.

**Who sent it?**

- **Client requests** come from clients or programs. **Trials** are members trying a model in the console. Older records with no origin appear by default. Filtering by either origin shows a separate count of records with unknown origin.
- An **Administrator test** uses a fixed prompt. The member column names who ran it. Feature tests also name the feature. Select **All tests of this model** on a model page or open the record from a test result.
- The list, chart and CSV omit tests by default. Select **Show** to add them or **Origin** → **Administrator tests** for tests alone. Figures on **Overview** that count tests open the list with tests included. The unknown cost count excludes them.

</details>

<details markdown="1">
<summary markdown="block">

### Read the record and the provider’s reply

</summary>

Rows show time, member, model, client and IP, input and output tokens, duration and cost. Input includes cached tokens. A green dot means success. An extra line flags a failure, several attempts or redaction.

Open a row. The headline shows the provider’s HTTP status or who ended the request and when. It distinguishes client cancellation, a provider disconnect and a gateway timeout. Below it are the model, time and duration.

- **Where it came from** · Check the member, key name, client, version and IP. **Other client** means unrecognized. **Not provided** means the caller named no client. On a member’s page, **View requests** opens their records. Each key shows its last client and address.
- **Service account** · Its name opens the account in **Members** → **Service accounts**. A **Deleted service account** has only its ID.
- **How it was called** · Check both protocols, any conversion, request URL and provider model ID. Select the model name to open its page.
- **Adjusted for this provider** · A conversion from Anthropic to OpenAI format can affect cost, the answer or neither. Changes are grouped by impact. Copy **Technical codes** for a bug report.
- **What happened** · Review providers tried in order, status codes, timing, reasons and skipped providers. For an interruption, check the time of each step.
- **Original reply from the provider** · Review the status line, headers and redacted error body. See “Privacy boundary” below for what is kept. An administrator test also shows the test request with its key removed.
- **Usage** and **Other information** · Review tokens, cost breakdown, request IDs, provider account, network path and why Tollarch stayed with one provider. Older records flag missing data.

Use the button beside the request ID to copy it. **Copy link** at the top shares the record with another administrator.

</details>

<details markdown="1">
<summary markdown="block">

### Is a provider failing or slow?

</summary>

- **System health** (`/status`) shows alerts, status changes and recent failures with their causes. Select a provider’s 24-hour failure count for the matching requests. **Overview**, **Providers** and the provider page show the same status.
- An alert for a provider or model that is turned off says why it is off and, when known, since when.
- With 20 counted requests for a provider or one of its models, failure rates of 5% and 20% trigger **Some failures** and **Failing often** respectively. Client cancellations, content refusals, unsent requests and administrator tests stay out of this rate.
- A model can show **Failing** after the latest test failed or the last three requests failed at the provider. See [provider health rules](../api.md#health-of-the-providers).
- Open a provider in **Providers** for each model’s request count, success rate, **First token** and **Output speed** over 30 days. Streaming speed needs 20 measured samples. Non-streaming estimates include waiting time.

</details>

<details markdown="1">
<summary markdown="block">

### Choose what the guardrail checks

</summary>

**Secret protection** in the record shows what happened at the time. For example, a Stripe key listed as unchecked means that check was off then. Later settings leave the record unchanged.

1. Open **Settings** → **Safety guardrails** (`/settings?tab=guardrails`). Pick the action for all kinds, such as reversible redaction, blocking, recording only or turning checks off.
2. Toggle individual key kinds and personal data groups. By default Tollarch checks all key types and leaves personal data checks off. It always checks Tollarch keys while the guardrail is on.
    - **Email address** (`EMAIL`).
    - **Phone number**: mainland China mobile numbers (`CN_PHONE`), international numbers with `+` and a country code (`INTL_PHONE`), and North American numbers with brackets or hyphens (`US_PHONE`). In a text that contains a diff (a line that starts with `@@ -`, `diff --git` or a fenced block opened with ```` ```diff ````), a `+` at the start of a line directly followed by four or more digits is read as an added line, so `INTL_PHONE` does not match it; a mainland China mobile number written this way still matches `CN_PHONE`. In text without such a marker the same line matches `INTL_PHONE` when it has 8 to 15 digits (exactly 11 for `+1` and `+7`; in a `+1` number the area code and the exchange code must each start with 2 to 9 and not end in `11`). A short number that follows an international phone number after a space can be covered with it.
    - **ID number**: mainland China resident IDs (`CN_ID`) and US Social Security numbers with hyphens (`US_SSN`).
    - **Bank card and account**: payment card numbers (`BANK_CARD`) and IBANs with valid check digits (`IBAN`).

    `US_PHONE` and `US_SSN` are recognised by their separators, not by the surrounding text. A North American phone number or US Social Security number written as digits only is not recognised, and other values with the same separators do match: a row range `250-500-1000` matches `US_PHONE`, and `100-12-2024` matches `US_SSN`.

3. Paste a made-up example in **Try it** to preview the choices before saving.
4. Review the warning at the bottom for what will go to the provider unchanged. Select **Save guardrail policy**.

**Not checked** lists disabled kinds and notes that phone and ID numbers in other formats, and bank account numbers other than IBAN, are not recognised. A personal data group with only some formats enabled shows **Partly on** and lists what is checked. Its switch first turns on every format, then turns all of them off, then goes back to the saved choice. Text that also matches an enabled kind still gets that check. **Change history** (`/changes`) records each change and who made it.

</details>

<details markdown="1">
<summary markdown="block">

### In the API

</summary>

Use an administrator session for these [API calls](../api.md).

- One record · `GET /admin/api/audit?request_id=<id>&limit=1`
- Request CSV · `GET /admin/api/audit.csv?from=<YYYY-MM-DD>&to=<YYYY-MM-DD>&model=<name>&status=error`
- Latency, first token and output speed · `GET /admin/api/stats/upstreams?from=<YYYY-MM-DD>&to=<YYYY-MM-DD>`. For the last 60 minutes use `?window=1h&bucket=1m` instead.
- Switches to backups · `GET /admin/api/stats/routing?from=<YYYY-MM-DD>&to=<YYYY-MM-DD>`

CSV date filters select whole UTC days. RFC 3339 timestamps select exact times and exclude the `to` instant.

After an outbound model attempt, `X-Tollarch-Provider` identifies the provider that responded or produced the final error. `X-Tollarch-Fallback-From` lists earlier failed provider IDs in order without duplicates. Hiding providers omits both headers and keeps the request ID.

</details>

<details markdown="1">
<summary markdown="block">

### Privacy boundary

</summary>

Tollarch keeps conversations, tool arguments and model replies out of usage records, CSV exports and server logs. Members see sanitized errors. Personal keys, provider keys and proxy credentials stay out of logs, request records and errors.

<details markdown="1">
<summary markdown="block">

#### Provider error bodies

</summary>

- Only administrators can read a stored error reply. Its body is limited to 64 KiB and deleted with the record. Server logs get only the status and error code.
- Before storage, Tollarch replaces keys with **Key removed**. It compares the reply with the member’s request and replaces matching text with **Member input removed**. It can detect shortened, escaped and partial quotes.
- When comparison is unsafe for audio uploads, large requests, non-text replies or possible model output, the body is omitted. The record says why. A failed write leaves settlement intact.
- Translations, summaries, rewording, Base64 and altered letters can escape detection. Without quotes, the comparison can miss words under 12 letters, phrases under about 12 letters containing a common word, fewer than 4 Chinese characters or numbers under 6 digits.
- A provider can also embed model output in an HTTP error of 400 or higher. That text can remain. Limit administrator access to people allowed to read it.

</details>

<details markdown="1">
<summary markdown="block">

#### Source addresses

</summary>

- Records include the client’s name from a fixed list, its version using digits and dots, and its source IP. The raw `User-Agent` is never stored, logged or displayed.
- Only administrators see other people’s addresses in request records, the request CSV and member keys. The server command `tollarch-server requests` also shows them. Members see the last address of each key they own. Member lists and metrics contain no addresses.
- Behind a reverse proxy, list it in [`trusted_proxies`](install.md) or the address shown is the proxy’s. Select a public IPv4 address for the estimated country, region, city and network operator. VPNs, proxies and cloud servers show the exit location.
- Private networks show **Internal address**. Missing results, including IPv6, show **No location data**. Tollarch uses local data on demand, stores no location and sends the address to no third party.

</details>

<details markdown="1">
<summary markdown="block">

#### Sign-ins and retention

</summary>

- By default Tollarch removes the IP after 90 days and keeps the request. **Not recorded** can also mean an older version did not collect it. A key’s last address expires 90 days after it was last seen, even for active keys.
- Browser records include browser, system, sign-in method and time, last activity (updated at most every 5 minutes) and last known IP. A possible proxy address is ignored.
- Members can review and end sessions in **Account**. Administrators use the member’s page. Sign-out is immediate. Records and addresses remain for the same period after last activity.
- Computers using `tollarch login` show their name, system and key’s last address. **Change history** records who ended a session, its browser and system, and the key name and system on CLI sign-in (`cli_login.collect`). These entries contain no IP and stay indefinitely.
- Set `ip_retention_days` in `tollarch.yaml` or `TOLLARCH_IP_RETENTION_DAYS` to 1–3650 days. Tollarch checks at startup and hourly. Database backups keep the data they held.

</details>

</details>

[Spend limits and billing](limits-and-billing.md) · [Upgrade and backup](upgrade-and-backup.md) · [Roadmap](../roadmap.md) · [简体中文](inspect-request.zh-CN.md)

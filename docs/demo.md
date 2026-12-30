# A five-minute tour of the local demo

[简体中文](demo.zh-CN.md)

Run `tollarch-server --demo -listen 127.0.0.1:8080` and open [localhost:8080](http://localhost:8080). A fictional team and its weekly report share the gateway. The providers are simulated. You need no provider key and pay nothing. Ctrl+C stops the demo and deletes its data.

## 1. Follow the weekly report as Alice

Sign in as **Alice**. **Overview** opens on the last 30 UTC days. In **Members** → **Service accounts**, find **Weekly report**. Alice owns it. Under **Groups & limits**, open **Data**. The same monthly limit applies to Priya and the report.

In **Request records**, search for `Weekly report`. Open the refused request. The report used the OpenAI SDK. Check the monthly limit, spending and holds at the time of the refusal. What remained could not cover the next request. No provider received it and there was no charge. Close the details and select **Task sessions**. Choose **Last 7 days** in the period menu. Open the **Weekly report** run with 9 requests. A $0.005 search and seven file requests count against the shared Data limit. The last was refused.

## 2. Find out who noticed a provider problem

In **Inbox**, select **Inspect provider** beside **Demo Reserve**. Alice paused that route after the provider rejected its key. **System health** shows that member requests for `demo-qwen4-max` can go to Demo OpenAI. In **Request records**, search for `Alex Rivera` and select **Several attempts**. On a phone, open **Filters**, set **Several attempts** to **Two or more** and show the results. Open the `demo-qwen4-max` row. The first attempt returned 401 and the second succeeded. Alex got an answer.

## 3. Compare Bob's view

In a private window, sign in as **Bob**. In the public demo, **Command line** shows how to set up a client on your own gateway. The public demo does not distribute the program.

In **My usage**, keep **Last 7 days**. Find Bob's refused request and copy its ID. In Alice's window, paste the ID into **Request records** and open the result. A guardrail stopped it before it reached a provider. Stay in Alice's window. Close the details, replace the ID with `Bob Builder` and open the row marked **1 redacted**. Below **What is checked**, the record explains how the gateway replaced a key and restored it in the reply.

## 4. Inspect a longer task

In Alice's **Request records**, open **Task sessions** and choose **Last 7 days** in the period menu. Open Bob's `tollarch/coding` task with the `workshop` key and 26 requests. Bob can open the same task under **My usage** → **Task sessions**.

- Open step 9. The first provider returned 429 and the backup answered.
- Step 17 cost $1.29, 49.1% of the comparable cost. None of its 488,180 input tokens came from the cache.
- Bob canceled step 22 before the provider reported usage. Its cost is pending. In Bob's window, **Ask an administrator** copies a message with a link to the request.

Return to the timeline and select **Compare with an earlier run**. Choose the previous run with `bob-laptop`. A step returned 503 and its cost is also unknown. Compare the known amounts and the number of unsettled steps.

## Explore models and prices

In Bob's **Models & limits**, open `demo-gemini-4-hydrogen`, which also reads video. Demo Google simulates the reply. In Alice's **Request records**, find Alex's calls to `demo-gpt-6-3-astra`. Open the step with 300,000 input tokens. Above 272,000 tokens the higher prices apply to both input and output.

`tollarch/coding` tries Demo Claude Sonnet 5.6 first and Demo GPT-6.2 Sol as backup. `tollarch/fast` tries Demo Claude Haiku 5.5 first and Demo GPT-6 Luna as backup. Alice also uses Demo Claude Opus 5.6. Demo Reserve converts the catalog price of Qwen4 Max to CNY at the demo rate of $0.14 per yuan.

## Try a switch in the local demo

Run the printed `curl` command as it is. Bob's request goes to the first provider. Then change `Hello` to `Hello [TRIGGER_429]` and run it again. As Alice, refresh **Request records** and open the second request. The first provider returned 429 and the backup answered. Bob can see both requests in **My usage**.

Find the new switch in **System health** under **Recent failures and switches**. This list covers 24 hours. In **Request records**, Maya, Alex and Alice take turns sending a request every eight minutes.

Next, [install Tollarch](guide/install.md) and [connect a provider](guide/connect-provider.md).

## Console screenshots

From the repository root, use Node 22.12 or later, Chromium or Google Chrome, and the Go and web dependencies already installed for this checkout. The command builds locally without downloads. Set `CHROMIUM` to the browser executable if it is not on your path. Use a new or empty output folder each time.

```sh
OUT=shots node scripts/console-shots.mjs
BASE=HEAD PAGES=people,traces OUT=review node scripts/console-shots.mjs
```

Bob opens the member pages and Alice opens the administrator pages. Each page has two PNGs, English in light mode at 1440 × 900 and Chinese in dark mode at 375 × 812. A browser error, failed request, missing heading or horizontal overflow fails the run. In the `BASE` version it only prints a warning. The regular checks verify [the list](../scripts/fixtures/console-pages.json) against the routes without starting a browser. For `PAGES`, omit the leading slash and replace any other slash with a hyphen, as in `connect-tools`.

Use a trusted local `BASE` commit that supports `-demo-time` and has the same web lockfile. The command builds it in a temporary directory. Open `index.html` in the output folder for changed pictures side by side. The originals are in `before` and `after`. Compare on the same machine with the same browser and fonts.

The command sets both clocks to 2026-12-15 10:00 UTC and displays the temporary localhost port as 8080 in the pictures. History IDs and visible key prefixes are stable. Credentials and session IDs stay random and out of view. To inspect the server data alone, run `tollarch-server --demo -listen 127.0.0.1:8080 -demo-time 2026-12-15T10:00:00Z`. This stops the background task. A normal browser keeps its own clock. The flag requires a loopback IP and refuses a public URL, a configuration file or a real database.

## Public demo

Use `TOLLARCH_DEMO_PUBLIC_URL` only on a dedicated demo host. Remove it from a real gateway. The public demo refuses to start with `-config`, `TOLLARCH_CONFIG`, a PostgreSQL address, or a database file of a gateway at `TOLLARCH_DATABASE` or in `TOLLARCH_DATA_DIR`. The path that the image sets by itself does no harm. Set `TOLLARCH_DEMO_PUBLIC_URL` to the HTTPS origin behind your proxy, then run `tollarch-server demo`. The equivalent flag is `-public-url`. Never expose the writable local demo. Set `TOLLARCH_DEMO_COMMIT` to the source revision if the host does not provide `RENDER_GIT_COMMIT`.

Everyone shares one fictional team. Other visitors can see your changes. Never enter real keys or personal information. As Bob (Member), create a key and send a request to a simulated provider. Open it in **My usage**, switch to Alice (Administrator), check the request ID and change Bob’s limit. The demo reaches only simulated providers. Sign-in settings, proxy changes and integration tokens are unavailable.

The free host sleeps after 15 minutes without visitors and wakes with fresh data. The server replaces its temporary store after 24 hours of service and on restart. After seven runs it exits with an error to release memory. Configure the host to restart it on failure. Refresh pages manually for new records.

Between resets the demo accepts up to 10,000 changes and calls that use a method other than GET. It holds up to 10 providers, 40 models, 500 keys that are not revoked and 20 groups. With `TOLLARCH_DEMO_CLIENT_ADDRESS_HEADER` configured, one address can make up to 100 changes in the console. Names and texts must be short. People cannot be added. Guardrails accept up to 20 patterns of 256 characters each. Nested repeats are unavailable.

Each address can make 60 writes per minute, including calls to `/v1/*` and `/mcp`. A request body can be up to 256 KiB. Each address can have 64 requests in progress, including those waiting. Console API reads share eight slots, up to three per address. A read waits up to ten seconds for a slot before receiving 429. Set `TOLLARCH_DEMO_CLIENT_ADDRESS_HEADER` only to a header the proxy overwrites. Otherwise visitors behind the same proxy share its limit of 600 requests a minute and 64 at once. Responses share 170 MiB per UTC day; each counts its body and 1 KiB for the headers. With the header configured, each address can use up to 25 MiB of that total. After that, the server returns 429 with a Retry-After header until midnight UTC. When the shared allowance runs out, the server returns 503 until 00:00 UTC. Readiness checks stay available.

For the public demo of `caoergou/tollarch`, [Render](../deploy/paas/README.md#daily-update) watches `demo-verified`. A daily workflow advances that branch to a checked main commit. After creation, enter the HTTPS address Render shows (it may add a suffix if the name is taken) and verify the proxy header before opening access. Verify `/readyz` and the shared demo notice before sharing the address.

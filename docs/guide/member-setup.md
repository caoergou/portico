# Connect a teammate or a service account

<div class="setup-flow" id="choose-the-identity-first">
  <p><a href="#in-the-portal"><strong>Teammate</strong> Personal key</a></p>
  <p><a href="#agent"><strong>Agent</strong> Service account key</a></p>
  <p><a href="#share-a-budget-with-a-colleague-and-an-agent"><code>tollarch/research</code> <strong>Shared limit for Research</strong></a></p>
</div>

## Setup

<details markdown="1">
<summary markdown="block">

### Teammate · Accept an invitation and set up Cursor or a CLI

</summary>

<a id="teammate-client-setup-pick-a-client-copy"></a>

<a id="in-the-portal"></a>

Open the invitation. If prompted, enter a password → **Set password & enter**. For single sign-on, choose **Continue with your organization**.

Open **Client setup**. It opens automatically after sign-in if you have no keys or requests. Choose your client. In step 2, select **Change** to adjust the model, system or setup method.

- **Cursor** → [Set up Cursor manually](#cursor). You need public HTTPS and three values for Cursor.
- **Command line** (if available) → check your system → **Copy** → run in a terminal. If no computer is signed in, copy the install command first. When the browser opens, verify the device and code → **Allow** → follow the steps on that page.
- **SDK or curl** → [Create a personal key](#sdk-key).

**Requests may cost money.** Send a short message with the selected model. In **My usage**, look for **Succeeded** at that time.

</details>

<details markdown="1">
<summary markdown="block">

### Owner · **My service accounts** → **Request account**

</summary>

<a id="agent"></a>

1. **Personal keys** → **My service accounts** → enter “Weekly research” as the purpose → **Request account**.
2. Ask an administrator to open **Members** → **Service accounts** → **Review** → select Research → **Approve and create**.
3. Ask the admin to check the shared limit. Return to **My service accounts** → **Issue key** → name it → **Issue key** → **Copy key**.

**The full key appears once.** Save it in the job’s secret manager.

You run the agent. Its [service account](../api.md#5-service-accounts) cannot sign in to the console.

</details>

<details markdown="1">
<summary markdown="block">

### Admin · **Groups & limits** → **Set limits**

</summary>

<a id="share-a-budget-with-a-colleague-and-an-agent"></a>

Both accounts already exist? [Set a shared group limit](limits-and-billing.md).

**1. Set the limit for Research**

- **Members** → **Groups & limits** → choose a non-admin group with only approved members and service accounts. To add one, select **New group** → enter “Research” → **Create group**.
- **Set limits** → **Shared group limit** → **Turn on shared group limit**.
- Choose a period and enter the approved amount in the currency shown. Review the impact → **Save shared group limit**.

<details markdown="1">
<summary markdown="block">

#### 2. Admin · Grant model access

</summary>

<a id="grant-model"></a>

- Reuse a model or open **Providers** → [**Add provider**](connect-provider.md). Check the destination and proxy before using a provider key approved for shared access.
- Select **Fetch models** if available. Choose a priced Chat Completions model subject to limits. Under **Open to groups**, keep only approved groups including Research.
- **The test may cost money.** Select **Save and test**. Check that it passes and the model is enabled.
- For the example below, select **Models** → **Fixed model names** → **Add fixed model name** → enter `tollarch/research` → select the target → **Bind model**.
- **Groups & limits** → select **No models** or the count under **Models** for Research → check the target → **Save**.

</details>

<details markdown="1">
<summary markdown="block">

#### 3. Admin · Invite a teammate and approve an account

</summary>

<a id="approve-account"></a>

- **Existing teammate** → **Members** → select their name → **Manage** next to groups → **Add group…** → Research. Changes apply immediately. Organization users must sign in once first.
- **New password user** → **Members** → **Invite** → enter email and select the group. The panel shows how many models the group can use and the limit for each member; to change that limit without leaving the panel, select **Set limit for each member** and save (the group cannot be switched while its limit edits are unsaved). Then select **Create invite link** (the link is copied automatically; if the browser blocks copying, select **Copy link**). Share it privately.
- **Service accounts** → **Review** → select Research → **Approve and create**. The applicant becomes the owner. Applicants cannot approve their own requests.
- To own the account yourself as an admin, select **New service account** → enter a name and group → **Create service account**.

**Before issuing keys** open the teammate’s name, then the account’s **Manage** → **Usage, limits and billing**. Check for the same [shared group limit](limits-and-billing.md), period and amount.

Check the remaining balance and per-member limits. If amounts are unknown or missing, check membership and the saved limit first. The default for everyone excludes service accounts.

</details>

</details>

## Search through the gateway

Send the same `X-Tollarch-Session-Id` on model calls and searches to see their combined cost in **Task sessions**. Pausing that session stops new searches too.

If your group has `tool:web-search` and an administrator configured a search provider, send `{"query":"example"}` to `POST /v1/search` with your key. A search can cost money. A key’s model list does not restrict search, but its spending limit applies. Tollarch reserves the maximum charge under each applicable limit and settles the actual cost. If the outcome is unknown, check the request ID before trying again.

When a spending limit applies, Tollarch allows recognized, priced, same-protocol provider-hosted search using bounded pessimistic holds (`max_uses` or `max_tool_calls` capped automatically when omitted). Unpriced relays, automatic search models, mixed tools, cross-protocol requests, and non-wire-capped tools under `hosted_search.strict_zero_overdraft: true` are refused with `400 request_cost_unbounded`. Use `POST /v1/search` with a group grant for lower cost, cross-model use, or failover.

Tollarch includes built-in prices for direct Anthropic (`web_search_20250305`, `web_search_20260209`, `web_search_20260318`), OpenAI Responses (`web_search`), DeepSeek Responses (`web_search`, explicit `$0`), Gemini (`google_search`, per query), and Bailian China (`enable_search`, CNY). Administrators can also set `rate_card.search_per_call_microdollars`. Unrecognized versions such as `web_search_preview` have no built-in price. When only the search fee is missing, `tollarch usage` shows “Search fee not included” beside the amount.

In **Members**, open the model permissions of a group, change **Web search** and save. Only the configuration file can withdraw a grant it supplies. In the demo Alice can see the Weekly report service account’s search in **Request records**. Bob’s own usage excludes that cost.

## Verification and help

<details markdown="1">
<summary markdown="block">

### Did both calls count toward the shared limit?

</summary>

<a id="check-both-callers"></a>

Already using a client? [Verify access and both charges in the console](limits-and-billing.md#verify-in-console). The steps below use curl.

**Verify both callers with client requests.** Admin tests can cost money. Tollarch lists those costs separately and excludes them from the shared group limit.

1. Note Research usage in **Groups & limits**. Set `TOLLARCH_API_KEY` separately for each caller with its own key.
2. Replace the example address with the public gateway address. Run once per caller. **Each call may cost money.** Save both `X-Tollarch-Request-Id` values.

```sh
printf 'Authorization: Bearer %s\n' "$TOLLARCH_API_KEY" |
  curl -q -sS -i -H @- -H 'Content-Type: application/json' \
    https://ai.example.com/v1/chat/completions \
    -d '{"model":"tollarch/research","max_tokens":32,
         "messages":[{"role":"user","content":"Reply OK"}]}'
```

3. **Request records** → **Individual requests** → paste the full ID → **Enter**. [Check both records](inspect-request.md) for a successful **Client request** to `tollarch/research`, one by the teammate and one by Weekly research.
4. Refresh **Groups & limits**. With the same period, currency and members, no other calls and no outstanding holds, **the increase equals both settled charges combined**.

**Several requests in one run?** The client sends the same [`X-Tollarch-Run-Id`](inspect-request.md#trace-one-run-of-a-job) for that run. The gateway returns a separate `X-Tollarch-Request-Id` for each request.

**Rounded amount?**

- For a monthly limit, read `GET /admin/api/budget-pools/{group}` before and after the calls.
- Wait for `held_monthly_micros` to reach zero. Compare `spent_monthly_micros` in millionths of the currency. Missing amounts are unknown.

</details>

<details markdown="1">
<summary markdown="block">

### Missing model or refused request

</summary>

<a id="resume-after-a-problem"></a>

| API response | Next step |
|---|---|
| 401 `unauthenticated` | Check that the key is valid and the service account is enabled. |
| 402 `budget_exhausted` | Ask an admin to look up the ID in **Request records** and [check when to retry](inspect-request.md#402-which-limit-blocked-the-request). |
| 403 `not_entitled` | An admin can check group membership and [grant model access](#grant-model). A fixed name grants no access. |
| 503 `unpriced_model` | An admin can check the rate and add it under **Models** → **Unpriced**. |

**Retry only the failed step.** Keep existing accounts and keys when fixing a missing grant or price. See [tool limits](../known-limitations.md) for web search and MCP.

</details>

<details markdown="1">
<summary markdown="block">

### Transfer ownership or disable an agent

</summary>

- **Transfer** As an admin, open **Service accounts** → **Manage** → choose an active owner → **Confirm transfer**. Existing keys still work. Rotate any keys the previous owner may have kept.
- **Disable** **Manage** → **Disable** → confirm. All keys stop working. The owner can still revoke keys. Re-enabling restores keys that remain valid.
- **Test disabling only on an unused test account.** Retry each call once. Expect 401 for the agent and 200 for the teammate. Successful requests may cost money.

</details>

## Client configurations

<details markdown="1">
<summary markdown="block">

### Installation, sign-in and keys

</summary>

<details markdown="1">
<summary markdown="block">

#### Command line · Install and sign in

</summary>

<a id="command-line"></a>

In **Client setup**, step 2 starts with the install command while no computer is signed in: select **Copy**. For another computer, select **Install it first** → **Copy** on `/cli`. If there’s no download for your system, [use manual setup](#manual-setup).

Replace `https://ai.example.com` with your gateway URL.

**macOS / Linux**

```sh
curl -fsS https://ai.example.com/install.sh | sh
```

**Windows PowerShell**

```powershell
irm https://ai.example.com/install.ps1 | iex
```

1. Open the one-time link from the terminal within 10 minutes. Over SSH, open it on another computer.
2. Check the computer and code. Select **Allow** only for a sign-in you started. If unsure, select **Deny**.
3. Return to the terminal. Type `y` when asked to set up your client. If you skipped the client or want to use the selected model, expand **Optional setup** in **Client setup** and run the `tollarch setup` command.
4. Keep the approval page open. It checks for a successful model request with the new computer key. If you have not sent one yet, open that client and send a message. **This may cost money.** For other settings, select **Choose another client or model**.

- Your key stays private in your user configuration directory. The terminal never prints it.
- `tollarch` backs up each client and writes the same key to its files. New terminals need no extra variables.
- For a manual download, select **Other ways to install**.

</details>

<details markdown="1">
<summary markdown="block">

#### Ask an assistant · Copy the prompt

</summary>

<a id="ask-an-assistant"></a>

1. **Client setup** → choose your client → **Change** → **Ask an assistant** → **Copy**. Paste the prompt with your model and tier settings. **Keep keys and codes out of chat.**
2. Ask it to read `/connect/agent.md` on the gateway in the prompt and preview changes with `--dry-run`. Check the device and code before approving your own sign-in.
3. **Tests may cost money.** On approval, the assistant uses `tollarch` to back up and apply settings, runs a short test and shows how to undo changes.

Copy **To undo it later** to restore settings. For Cursor or systems without a `tollarch` download, the wizard shows **Manual setup** directly.

</details>

<details markdown="1">
<summary markdown="block">

#### Manual setup · Create or replace a personal key

</summary>

<a id="manual-setup"></a>

Choose your client in **Client setup**. If needed, select **Change** → **Manual setup**.

**New key from Personal keys** → **Copy and set up a client** opens **Client setup** with the new key in the command or configuration.

**Key you saved earlier** → Replace `YOUR_TOLLARCH_API_KEY` on the client computer.

| Client | No key | **Lost your key?** |
| --- | --- | --- |
| Codex, Gemini CLI, DeepSeek Harness | **Create key & copy command** | **Create new key & copy command** |
| Other clients | **Create key & copy ready config** | **Create new key & copy config** |

- **Command** → Run it in your terminal, then save the settings in the file shown.
- **Config** → Paste it in the client.
- **The full key appears once.** Changing clients, models or systems keeps it in memory. Return to the client where you created it to copy it again. Hiding the key, leaving the page or reloading clears it. If copying fails, select **Retry copy** or save the text by hand before hiding it or leaving.

**Personal keys** (`/keys`) → **Create key** suggests this computer’s name. Optionally set expiry, models, spending limit (display currency) or source addresses.

Check last use (time, client, address), monthly requests, spend and limits. Select a key name for its requests in **My usage**.

Open the row menu → **Replace** → choose when to **Revoke the old key** → **Replace key**. If you choose **Immediately**, the old key stops working at once. Otherwise, update clients before the grace period ends. Replacing the key again ends the previous grace period.

</details>

<details markdown="1">
<summary markdown="block">

#### Verify setup · No matching request?

</summary>

<a id="check-the-setup"></a>

- **Claude Code, Codex and Cursor** support automatic checks. Select **Start checking** if needed, keep the page visible and send a message within 10 minutes. After that, select **Keep checking** to go on.
- With **Command line** or **Ask an assistant**, open the new request to check which key the client used.
- In **Manual setup**, the check uses the new key automatically. If asked, choose your saved key under **Verify setup**. If you see a previous success, select **Check a new request**.
- In **My usage**, match the time, client and model. Look for the original fixed model name even if a backup answered. **Used before** marks a past success.
- Missing a model? Ask an administrator to check group access. See **Models & limits → Your models** (`/connect`) for status, capabilities and context window.
- Input and output rates are per million tokens. A dash means unknown. Only zero means free.

</details>

<details markdown="1">
<summary markdown="block">

#### Commands · Switch models, check limits or restore settings

</summary>

| Action | Command |
|---|---|
| Sign in again | `tollarch login` |
| Set up Claude Code | `tollarch setup claude` |
| Choose a model | `tollarch setup claude --model 'claude-sonnet-4-5'` |
| Check remaining limits and which applies first | `tollarch status` |
| Check monthly spend and recent requests | `tollarch usage` |
| List models and prices | `tollarch models` |
| Restore settings | `tollarch reset claude` |
| Update the tool | `tollarch update` |

- **Preview** — Add `--dry-run` to see the model, address and file changes without writing them.
- **Default model** — Your last compatible choice, then a fixed name like `tollarch/coding`, then a non-lightweight model. The portal uses the same recommendations.
- **Test** — Running the command after `Verify:` sends one short request that may cost money.

</details>

<details markdown="1">
<summary markdown="block">

#### Installer options, repairs and removal

</summary>

The installer downloads over HTTPS and checks `/connect/bin/SHA256SUMS`. No administrator rights required. Without a terminal, it only installs.

| Shell | PowerShell | Effect |
|---|---|---|
| `--no-login` | `-NoLogin` | Install only |
| `--no-modify-path` | `-NoModifyPath` | Leave your path unchanged |
| `--allow-http` | `-AllowHttp` | Accept HTTP on trusted networks only |

Put shell options after `sh -s --`. The portal adds the HTTP option on HTTP-only gateways.

For PowerShell, use `& ([scriptblock]::Create((irm https://ai.example.com/install.ps1))) -NoLogin`.

**Repair an older version**

- Asked for a connect code? Run the installer again. Existing keys and settings stay in place.
- For broken Codex, Pi, Gemini CLI or `dsh` settings, run `tollarch update` and repeat the original setup command with any previous `--model` choice.
- Missing change records or manual edits can trigger a `--force` prompt. Check the backup and save your edits first. `reset` restores files to their state before setup.

**Remove**

1. Run `tollarch reset --all` to restore all clients and delete the local key. Under **Personal keys**, select **Revoke** for `<computer>-tollarch`.
2. Delete `~/.local/bin/tollarch` or `%LOCALAPPDATA%\Tollarch\bin\tollarch.exe`.
3. If the installer changed `PATH`, remove `# Added by the tollarch installer` and the next line from each listed profile. Include login profiles for Bash on Linux.
4. On Windows, remove `%LOCALAPPDATA%\Tollarch\bin` from your user `Path`.

</details>

</details>

<details markdown="1">
<summary markdown="block">

### Coding clients

</summary>

Replace `https://ai.example.com` with your gateway's public URL. Use a compatible model ID from **Client setup** and fill in your personal key locally.

<details markdown="1">
<summary markdown="block">

#### Claude Code · settings.json

</summary>

<a id="claude-code"></a>

Run `tollarch setup claude`. For manual setup, merge `env` into `~/.claude/settings.json` and restart Claude Code. The Messages URL **omits `/v1`**.

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://ai.example.com",
    "ANTHROPIC_AUTH_TOKEN": "tla_...",
    "ANTHROPIC_MODEL": "claude-sonnet-4-5"
  }
}
```

Or set `TOLLARCH_API_KEY` and launch from the terminal.

```sh
ANTHROPIC_BASE_URL='https://ai.example.com' \
ANTHROPIC_API_KEY="$TOLLARCH_API_KEY" \
claude --model claude-sonnet-4-5
```

</details>

<details markdown="1">
<summary markdown="block">

#### Codex · config.toml

</summary>

<a id="codex"></a>

**Automatic setup** — On Codex 0.118 or later, run `tollarch setup codex` to update `config.toml`, then run `codex`.

**Manual setup** — Requires Codex 0.134 or later. On Windows, copy the commands from **Client setup**. On macOS or Linux, save the key first.

```sh
(umask 077; mkdir -p ~/.codex && touch ~/.codex/tollarch.env && chmod 600 ~/.codex/tollarch.env &&
  printf 'export TOLLARCH_API_KEY=%s\n' 'tla_...' > ~/.codex/tollarch.env)
```

Create `~/.codex/tollarch.config.toml`. The Responses URL **includes `/v1`**. The `auth` command reads the key automatically.

```toml
model = "gpt-5.4"
model_provider = "tollarch"
web_search = "disabled"

[model_providers.tollarch]
name = "Tollarch"
base_url = "https://ai.example.com/v1"
wire_api = "responses"

[model_providers.tollarch.auth]
command = "sh"
args = ["-c", ". \"$HOME/.codex/tollarch.env\" && printf %s \"$TOLLARCH_API_KEY\""]
```

Remove any old `[profiles.tollarch]` section from `config.toml`. Run `codex --profile tollarch`.

- **Models** — Use an authorized OpenAI or Claude model. For non-OpenAI models, use local context compaction.
- **400** — When translating to Messages, Tollarch rejects `previous_response_id`, `conversation` and background mode before forwarding.
- **Web search** — `tollarch setup codex` keeps native web search enabled when every route of the selected model supports bounded Responses web search (such as priced direct OpenAI/DeepSeek Responses routes, capped automatically under spending limits), and writes `web_search = "disabled"` for Claude, cross-protocol, or unpriced routes. Manual setup defaults to `web_search = "disabled"` for safety; set `web_search = "live"` for priced direct OpenAI/DeepSeek Responses models or when no spending limit applies. Automatic setup preserves your own manual choice.
- **Model list** — `codex exec` may report `failed to refresh available models`. This does not affect the request.

</details>

<details markdown="1">
<summary markdown="block">

#### Cursor · HTTPS

</summary>

<a id="cursor"></a>

**Public HTTPS required.** Cursor relays requests through its cloud. If your gateway is private, contact your admin first.

1. **Client setup** → **Cursor**. To switch models, select **Change** → **Default model**.
2. No personal key yet? Select **Create key & copy ready config**. You can also use an existing personal key. **The full key appears once. Keep the configuration private.**
3. In Cursor **Settings → Models**, enter the copied values one at a time.

| Cursor | From the configuration |
| --- | --- |
| **Override OpenAI Base URL** | Enable it and enter the full address, including the supplied `/v1` |
| **OpenAI API Key** | Your personal key |
| **Model** | Enable the exact model ID |

**Testing may cost money.** Send a short message. In **My usage**, look for **Succeeded** for that model and time. [Missing request?](#check-the-setup)

</details>

<details markdown="1">
<summary markdown="block">

#### OpenCode · opencode.json

</summary>

<a id="opencode"></a>

Run `tollarch setup opencode` or merge the **Manual setup** settings into `~/.config/opencode/opencode.json`.

</details>

<details markdown="1">
<summary markdown="block">

#### Pi · models.json

</summary>

<a id="pi"></a>

Run `tollarch setup pi` or merge the **Manual setup** provider into `~/.pi/agent/models.json`. In Pi, use `/model` to choose a model.

</details>

<details markdown="1">
<summary markdown="block">

#### DeepSeek Harness (dsh)

</summary>

<a id="deepseek-harness"></a>

For `dsh` 0.3.0 or later, run `tollarch setup dsh`. In **Manual setup**, run the command to save the key in `~/.dsh/.env`, then append the settings to `~/.dsh/cordis.patch.yml`.

</details>

<details markdown="1">
<summary markdown="block">

#### Gemini CLI

</summary>

<a id="gemini-cli-and-google-genai-sdk"></a>

Run `tollarch setup gemini-cli`. For manual setup, add the key and address to `~/.gemini/.env`. **Omit `/v1beta`**.

```sh
GEMINI_API_KEY=tla_...
GOOGLE_GEMINI_BASE_URL=https://ai.example.com
```

Merge these settings into `~/.gemini/settings.json`. `chat-base` omits `topK` and thinking settings that cannot be translated for non-Gemini models.

```json
{
  "security": { "auth": { "selectedType": "gemini-api-key" } },
  "model": { "name": "gemini-2.5-pro" },
  "modelConfigs": {
    "customAliases": {
      "chat-base": {
        "extends": "base",
        "modelConfig": { "generateContentConfig": { "temperature": 1, "topP": 0.95 } }
      }
    }
  }
}
```

Use a trusted folder. If it has a local `.env` file, Gemini CLI reads only that environment file.

</details>

</details>

<details markdown="1">
<summary markdown="block">

### SDKs and curl

</summary>

Replace `https://ai.example.com` with your gateway's public URL. Use a compatible model ID from **Client setup** and fill in your personal key locally.

<details markdown="1">
<summary markdown="block">

#### SDKs and curl · Set your personal key

</summary>

<a id="sdk-key"></a>

For personal API access, select **Personal keys** → **Create key** → enter a name → **Create** → **Copy key**.

Replace `tla_...` in the terminal where you run the examples. **Keep your key out of chat and version control.**

```sh
export TOLLARCH_API_KEY="tla_..."
```

</details>

<details markdown="1">
<summary markdown="block">

#### OpenAI SDK · Chat Completions

</summary>

<a id="openai-sdk-and-cursor"></a>

Chat Completions and Responses URLs **include `/v1`**. Send `Authorization: Bearer tla_...`.

```sh
export OPENAI_BASE_URL="https://ai.example.com/v1"
export OPENAI_API_KEY="$TOLLARCH_API_KEY"
```

```python
import os
import httpx
from openai import OpenAI

client = OpenAI(
    base_url="https://ai.example.com/v1",
    api_key=os.environ["TOLLARCH_API_KEY"],
    max_retries=0,
    http_client=httpx.Client(follow_redirects=False),
)
reply = client.chat.completions.create(
    model="gpt-5.4",
    messages=[{"role": "user", "content": "Say hello in one sentence."}],
)
print(reply.choices[0].message.content)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Anthropic SDK · Messages

</summary>

<a id="anthropic-sdk"></a>

The Messages URL **omits `/v1`**. Send `x-api-key: tla_...` or `Authorization: Bearer tla_...`.

```sh
export ANTHROPIC_BASE_URL="https://ai.example.com"
export ANTHROPIC_API_KEY="$TOLLARCH_API_KEY"
```

```python
import os
import httpx
from anthropic import Anthropic

client = Anthropic(
    base_url="https://ai.example.com",
    api_key=os.environ["TOLLARCH_API_KEY"],
    max_retries=0,
    http_client=httpx.Client(follow_redirects=False),
)
msg = client.messages.create(
    model="claude-sonnet-4-5",
    max_tokens=256,
    messages=[{"role": "user", "content": "Say hello in one sentence."}],
)
print(msg.content[0].text)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Google GenAI SDK · Python

</summary>

<a id="google-genai-sdk"></a>

With `google-genai`, **omit `/v1beta`** from `base_url`. Set `api_version="v1beta"` separately.

For custom models without an output cap, set `max_output_tokens` so Tollarch can estimate maximum cost under a monthly limit.

```python
import os
from google import genai
from google.genai import types

client = genai.Client(
    api_key=os.environ["TOLLARCH_API_KEY"],
    http_options=types.HttpOptions(
        base_url="https://ai.example.com",
        api_version="v1beta",
        client_args={"follow_redirects": False},
        retry_options=types.HttpRetryOptions(attempts=1),
    ),
)
resp = client.models.generate_content(
    model="gemini-2.5-pro",
    contents="Say hello in one sentence.",
    config=types.GenerateContentConfig(max_output_tokens=256),
)
print(resp.text)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Gemini API · curl

</summary>

<a id="gemini-api"></a>

Use `x-goog-api-key: tla_...` or `Authorization: Bearer tla_...`. **Keep keys in headers.** Even with a header, `?key=` returns 400 before authentication, including empty or mixed-case variants.

```sh
curl -q --max-redirs 0 --retry 0 -fsSL 'https://ai.example.com/v1beta/models/gemini-2.5-pro:generateContent' \
  -H "x-goog-api-key: $TOLLARCH_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"contents":[{"role":"user","parts":[{"text":"Say hello in one sentence."}]}],"generationConfig":{"maxOutputTokens":256}}'
```

Use `gemini-2.5-pro` or specify the provider with `gemini/gemini-2.5-pro`.

- `GET /v1beta/models`
- `POST /v1beta/models/{model}:generateContent`
- `POST /v1beta/models/{model}:streamGenerateContent?alt=sse`
- `POST /v1beta/models/{model}:countTokens`

</details>

</details>

[Connect a provider](connect-provider.md) · [Spend limits](limits-and-billing.md) · [Roadmap](../roadmap.md) · [简体中文](member-setup.zh-CN.md)

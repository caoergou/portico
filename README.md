# Tollarch

**A self-hosted AI gateway for teams. Give people and scheduled jobs separate keys, share a spending limit and trace costs by request ID.**

> **Preview.** The `edge` image follows development on `main`. For a specific build, check [Releases](https://github.com/caoergou/tollarch/releases). The first release target is v0.1.0.

[简体中文](README.zh-CN.md) · [Website](https://tollarch.itseric.dev/) · [Open the demo](https://tollarch-demo.onrender.com) · [Deploy with AI](#deploy-with-ai) · [Try it locally](#try-tollarch) · [Documentation](#documentation)

The shared demo may take a minute to wake up. Others can see your changes. Data resets regularly. Never enter real keys or personal information.

Try it locally with Docker Engine 28 or newer. The demo uses simulated providers. Keep it on this computer and use fictional data only. [Open the demo](http://localhost:8080/auth/login) after startup.

```sh
docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo
```

Connect each provider once and keep its key on the gateway. Teammates use their own Tollarch keys in tools like Claude Code and Codex CLI. A scheduled job uses a service account with an owner.

[![Where does your AI budget go? Follow a request through Tollarch.](docs/media/tollarch-cinetic-poster.png)](https://tollarch.itseric.dev/media/tollarch-cinetic-intro.mp4)

[Watch the 31-second silent demo to see why the weekly report stopped](https://tollarch.itseric.dev/media/tollarch-cinetic-intro.mp4) · [Check the weekly report’s nine requests](docs/guide/shared-budget.md)

## What it does

**Access.** Open models to a group. Turn off one person's key without touching anyone else's.

![Groups with the models each can use, the limit per member and a shared group limit](docs/media/console-groups-en.png)

**Spending.** Set limits for a person or a whole group. A request that would go over the limit is refused before it is sent.

![Overview of a month: confirmed spend, requests, failures and daily spend by model](docs/media/console-overview-en.png)

**Records.** Search a request ID to see who sent it, which provider was tried, why it failed and what it cost.

![Details of one refused request: the limit at the time, what was spent and what the request needed](docs/media/console-request-en.png)

**Your tools and providers.** `tollarch setup` configures Claude Code, Codex CLI, Gemini CLI, OpenCode and others. Connect OpenAI, Anthropic, Gemini, DeepSeek, Bedrock, Azure or your own OpenAI-compatible endpoint. [Full list](docs/providers-and-clients.md)

The screenshots show the demo with invented people and simulated providers.

## What it is not

- **Not a chat app.** Tollarch has no chat interface. People bring their own client.
- **Not a reseller.** No top-ups, prepaid credits, redemption codes or payment processing. If you sell credits to users, a gateway such as New API or One API is built for that. See [Choosing an AI gateway](docs/comparison.md).
- **Not an agent runtime.** Tollarch sees only the requests that pass through it. It does not run, schedule or monitor agents.
- **Not finished.** Remote MCP servers and image generation are experimental and off by default. [Known limitations](docs/known-limitations.md)

## How it is built

- **Small to run.** One program and one SQLite file on a single host. PostgreSQL and Helm are there when you need several replicas.
- **Few settings.** One provider, one person and no platform team are enough to start. Routing, proxies and retries stay optional.
- **Refuse before sending.** When the limit blocks an attempt before Tollarch sends it, that attempt costs nothing. Earlier attempts may still cost money.
- **Unknown is not zero.** A cost that cannot be confirmed is shown as unknown, never as free.
- **Your content stays yours.** Tollarch neither archives member conversations nor logs their content. Administrators can review their own test requests and up to 64 KiB of a provider's error reply after redaction. If Tollarch cannot check the reply against the request, it discards the reply body. Redaction can miss text embedded in an error.
- **One edition.** Sign-in, audit and limits are all in the same [Apache-2.0](LICENSE) source.

## Try Tollarch

The [hosted demo](https://tollarch-demo.onrender.com) needs no sign-up. It may take a minute to wake up. While you wait, [follow a weekly report and check its charges](docs/demo.md).

Start the local preview with the [Docker command above](#tollarch).

1. Open the [local demo](http://localhost:8080/auth/login) as **Bob**. In **My usage**, open a request and copy its ID.
2. Open the same link in a private window as **Alice**. Search for the ID in **Request records**. Compare what the administrator can see with Bob’s view.
3. Open **Members** → **Groups & limits** to see which models a group can use and how much its members can spend together.

Keep the demo on localhost and use only sample data. Stopping the container clears your changes.

## Deploy with AI

To build from source, copy this prompt into a coding assistant with terminal access on your computer. It starts a persistent instance with local accounts. If you already have a local `tollarch` image, need company sign-in (OIDC) or plan to share the server, [use the installation guide](docs/guide/install.md#start-a-new-instance).

```text
Deploy a new Tollarch instance on this computer with local accounts.
Use a local Docker engine. Stop if Docker is unavailable or remote,
port 8080 is busy, or the image tag, container or either volume exists.
Do not change existing resources, open public ports or create tunnels.

Build tollarch:latest from https://github.com/caoergou/tollarch.git
Run it detached as tollarch with --pull=never and without --demo.
Publish only 127.0.0.1:8080:8080 and use two new named volumes.
Mount tollarch-data:/var/lib/tollarch and tollarch-keys:/keys.

Wait up to 90 seconds for http://localhost:8080/readyz to return
200 with ready and /setup to return 200. Report any failure.
On success give me http://localhost:8080/setup and show me the command
docker exec tollarch tollarch-server setup-token without running it.
I will create the admin and back up the sealing key myself.
Never read or print secrets or call a provider. Show how to stop and
restart the container while keeping both volumes.
```

Run the setup command yourself in a private terminal. Keep the code out of chat. Once you have created the administrator and backed up the sealing key, [connect a provider](docs/guide/connect-provider.md).

## Make your first real call

If you already finished setup with the AI prompt, continue at step 3.

You can be your own administrator and invite colleagues later. **To sign in through OIDC, do not follow these steps.** Use the [installation guide](docs/guide/install.md#start-a-new-instance) before the first start, because an instance set up with local accounts cannot switch.

1. Stop the demo. On a fresh host, prepare a local image named `tollarch` for the commands below. If `tollarch:latest` already exists, check its origin before reusing it and skip the tagging command. The preview can change between pulls. Use new volumes only. If `tollarch-data` or `tollarch-keys` already exists, stop and read the [installation guide](docs/guide/install.md#start-a-new-instance).

   ```sh
   docker pull ghcr.io/caoergou/tollarch:edge && docker tag ghcr.io/caoergou/tollarch:edge tollarch
   ```

   Start the persistent instance without the demo flag.

   ```sh
   docker run -d --pull=never --name tollarch -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys tollarch
   ```

2. Run `docker exec tollarch tollarch-server setup-token` to read the setup code. It waits up to 10 seconds for the server to write it. Open the [setup page](http://localhost:8080/setup), create the administrator and download the credential sealing key. Store it away from this host.
3. [Connect a provider](docs/guide/connect-provider.md) and check the model price. Tests and calls can cost money.
4. In **Models & limits**, open the model. Under **Try model**, select **Send**. After the reply, open **My usage** and check the request ID and cost. The provider test alone leaves no personal request here.
5. In **Client setup**, choose an installed client such as Claude Code or Codex CLI and select **Command line**.
   - **First computer:** copy and run the **Install command**. Open the one-time link and check the computer and code. Select **Allow** only for a sign-in you started. Return to the terminal and enter `y` when asked to configure your client.
   - **Already signed in on this computer:** copy and run the **Setup command**. For another computer or a manual setup, follow the [client guide](docs/guide/member-setup.md#command-line).
6. Follow **Verify setup** to send a short message from the client. Return to **My usage** and check the cost of the new requests by time and model. One message can produce several requests.

To change a setting or upgrade later, follow the [installation guide](docs/guide/install.md#change-settings-later). On a host that runs for other people, use [Compose](docs/guide/install.md#use-compose-when-the-host-runs-for-other-people): it adds a read-only root file system, dropped capabilities and automatic restarts.

Before inviting remote users, set up HTTPS. People use personal keys. For a scheduled job or agent, [create a service account](docs/guide/member-setup.md) and assign an owner.

[Web search through the gateway](docs/guide/member-setup.md#search-through-the-gateway) needs a search provider and group access. When a spending limit applies, Tollarch blocks provider-hosted search it recognizes.

## Documentation

- [Providers and clients](docs/providers-and-clients.md) · [API reference](docs/api.md)
- [Limits and billing](docs/guide/limits-and-billing.md) · [Investigate a request](docs/guide/inspect-request.md)
- [Known limitations](docs/known-limitations.md) · [Roadmap](docs/roadmap.md) · [Choosing an AI gateway](docs/comparison.md)

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Apache-2.0](LICENSE)

# Tollarch

**A self-hosted AI gateway for teams. Give people and scheduled jobs separate keys, share a spending limit and trace costs by request ID.**

[简体中文](README.zh-CN.md) · [Website](https://tollarch.itseric.dev/) · [Documentation](#documentation) · [Release candidate v0.1.0-rc.1](https://github.com/caoergou/tollarch/releases/tag/v0.1.0-rc.1)

[Try online](https://tollarch-demo.onrender.com) without installing anything. The demo may take a minute to wake up. Everyone shares the data and it resets regularly. Never enter real keys or personal information.

## Start locally with one command

Use a private terminal on a computer running Docker Engine 28+ (cmd or PowerShell 7+ on Windows). For new installations only. If you have a Tollarch container, existing volumes or need company sign-in, read the [installation guide](docs/guide/install.md) first.

```sh
docker run -d --name tollarch --restart unless-stopped -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys ghcr.io/caoergou/tollarch:v0.1.0-rc.1 && docker exec tollarch tollarch-server setup-token
```

Docker pulls the image and creates two persistent volumes. Only localhost can reach the published port. Keep the setup code on the last line private. Use `docker stop tollarch` and `docker start tollarch` for later runs.

## Make your first real call

1. **Create your administrator and back up the key.** Enter the private code from your terminal on the [setup page](http://localhost:8080/setup). Download the one-time credential sealing key backup and keep it safe off this computer.
2. **Connect one provider.** In **Providers → Add provider → API access**, enter your API key. Verify the destination and choose **Fetch models** to load the list automatically. If unsupported, enter a model ID. Pick one model, check price and access, then **Save and test**. Tests and requests may cost money.
3. **Send your first request.** In **Models & limits**, open the model and select **Try model → Send**. After the reply, open **My usage** to check the request ID and cost. The provider test is separate. An unknown cost does not mean the request was free.

[Provider instructions](docs/guide/connect-provider.md#enter-a-key-manually-and-grant-access) · [Troubleshooting and advanced installation](docs/guide/install.md)

### Optional client setup

1. In **Client setup**, choose an installed client such as Claude Code or Codex CLI and select **Command line**.
   - **First computer:** copy and run the **Install command**. Open the one-time link and check the computer and code. Select **Allow** only for a sign-in you started. Return to the terminal and enter `y` when asked to configure your client.
   - **Already signed in on this computer:** copy and run the **Setup command**. For another computer or a manual setup, follow the [client guide](docs/guide/member-setup.md#command-line).
2. Follow **Verify setup** to send a short message from the client. Return to **My usage** and check the cost of the new requests by time and model. One message can produce several requests.

Before inviting remote users, set up HTTPS. People use personal keys. For a scheduled job or agent, [create a service account](docs/guide/member-setup.md) and assign an owner.

[Web search through the gateway](docs/guide/member-setup.md#search-through-the-gateway) needs a search provider and group access. When a spending limit applies, Tollarch blocks provider-hosted search it recognizes.

Connect each provider once and keep its key on the gateway. Teammates use their own Tollarch keys in tools like Claude Code and Codex CLI. A scheduled job uses a service account with an owner.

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

The [hosted demo](https://tollarch-demo.onrender.com) needs no sign-up. It may take a minute to wake up. [Compare the same request as a member and an administrator](docs/demo.md).

For a temporary demo, free port 8080 first. Use Docker Engine 28 or newer. The demo uses simulated providers. Keep it on this computer and use fictional data only. [Open the demo](http://localhost:8080/auth/login) after startup.

```sh
docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo
```

1. Open the [local demo](http://localhost:8080/auth/login) as **Bob**. In **My usage**, open a request and copy its ID.
2. Open the same link in a private window as **Alice**. Search for the ID in **Request records**. Compare what the administrator can see with Bob’s view.
3. Open **Members** → **Groups & limits** to see which models a group can use and how much its members can spend together.

Keep the demo on localhost and use only sample data. Stopping the container clears your changes.

## Documentation

- [Providers and clients](docs/providers-and-clients.md) · [API reference](docs/api.md)
- [Limits and billing](docs/guide/limits-and-billing.md) · [Investigate a request](docs/guide/inspect-request.md)
- [Known limitations](docs/known-limitations.md) · [Roadmap](docs/roadmap.md) · [Choosing an AI gateway](docs/comparison.md)

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Apache-2.0](LICENSE)

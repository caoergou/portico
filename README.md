# Portico

**A self-hosted AI gateway for your organization. Decide who can use which models, cap what they spend and look up what a request did.**

If you are the person colleagues ask for API keys, connect each provider once and keep its key on the gateway. Everyone gets a Portico key of their own and keeps using the tools they already have.

- **Access.** Open models to a group. Turn off one person's key without touching anyone else's.
- **Spending.** Set limits for a person or a whole group. A request that would go over the limit is refused before it is sent.
- **Records.** Search a request ID to see which provider was tried, why it failed and what it cost.
- **Your tools and providers.** `portico setup` configures Claude Code, Codex CLI, Gemini CLI, OpenCode and others. Connect OpenAI, Anthropic, Gemini, DeepSeek, Bedrock, Azure or your own OpenAI-compatible endpoint. [Full list](docs/providers-and-clients.md)

[简体中文](README.zh-CN.md) · [Open the demo](https://portico-demo-1jbz.onrender.com) · [Try it locally](#try-portico)

![Example of a canceled request. The member sees a pending cost. The administrator sees that the backup provider reported no usage.](docs/media/request-en.png)

## Try Portico

The [hosted demo](https://portico-demo-1jbz.onrender.com) needs no sign-up. It may take a minute to wake up.

To run it on your own computer, you need Git and Docker. The first build downloads dependencies. Providers are simulated, so you need no API key.

```sh
git clone https://github.com/caoergou/portico.git
cd portico
docker build -t portico:local .
docker run --rm -p 127.0.0.1:8080:8080 portico:local --demo
```

1. Open the [local demo](http://localhost:8080/auth/login) as **Bob**. In **My usage**, open a request and copy its ID.
2. Open the same link in a private window as **Alice**. Search for the ID in **Request records**. Compare what the administrator can see with Bob’s view.
3. Open **Members** to see which models a group can use and how much its members can spend together.

Keep the demo on localhost and use only sample data. Stopping the container clears your changes.

## Make your first real call

You can be your own administrator and invite colleagues later.

1. Stop the demo. Follow the [single-host installation guide](docs/guide/install.md) with fresh volumes. Choose local accounts or OIDC before first startup. Back up the credential sealing key.
2. [Connect a provider](docs/guide/connect-provider.md) and check the model price. Tests and calls can cost money.
3. In **Client setup**, choose a client such as Claude Code or Codex CLI. Follow the setup instructions and send a short message, then check **My usage** for the request and its cost.

Before inviting remote users, set up HTTPS. People use personal keys. For a scheduled job or agent, [create a service account](docs/guide/member-setup.md) and assign an owner.

## Scope and limits

**This is an early version.** There is no packaged release yet, so you build from source, and things can still change between commits. The first release, v0.1.0, will cover models and web search. [Gateway search](docs/guide/member-setup.md#search-through-the-gateway) needs a search provider and group access. When a spending limit applies, Portico blocks provider-hosted search it recognizes. Remote MCP servers and image generation are experimental and off by default.

Portico sees only requests that pass through it. It cannot run, schedule or monitor agents. Bring your own client. Portico has no chat interface, resale features or payment processing.

## Documentation

- [Providers and clients](docs/providers-and-clients.md) · [API reference](docs/api.md)
- [Limits and billing](docs/guide/limits-and-billing.md) · [Investigate a request](docs/guide/inspect-request.md)
- [Known limitations](docs/known-limitations.md) · [Roadmap](docs/roadmap.md) · [Compare gateways](docs/comparison.md)

All features are in one open-source edition under [Apache-2.0](LICENSE).

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md)

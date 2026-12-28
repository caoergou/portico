# Choosing an AI gateway for your team

[简体中文](comparison.zh-CN.md)

Start with a task you do every week. Several gateways manage keys, connect to multiple providers, and track usage. Try onboarding a teammate or investigating a bill to see where the workflows differ.

## Shortlist by task

| Your main job | Options to explore | What to check |
| --- | --- | --- |
| Give teammates and unattended jobs access under a shared limit | [Portico member setup](guide/member-setup.md), [New API](https://www.newapi.ai/zh/ai-gateway), [LiteLLM](https://www.litellm.ai/) | Can a member connect independently? Which credentials must you share? |
| Call different providers from an application | [LiteLLM SDK and proxy](https://github.com/BerriAI/litellm), [Portkey Gateway](https://github.com/Portkey-AI/gateway) | What changes in your SDK? Test streaming, tools, and conversation history |
| Manage channels, tokens, groups, and credit distribution | [New API](https://github.com/QuantumNous/new-api), [One API](https://github.com/songquanpeng/one-api) | Do the pricing and grouping rules fit? Do you need top-ups or redemption codes? |
| Manage models and MCP services together | [Higress](https://higress.cn/ai-gateway/), [Bifrost](https://www.getmaxim.ai/bifrost) | Which edition supports your needs? Can your team operate that deployment? |

## Run the same trial

1. Give a colleague and a scheduled job separate access to the same model. Record setup time, required choices and which steps need help.
2. Set a shared limit. Check who can see the available balance and how a hold affects it. Export the bill and check one request by ID.
3. Pick a failed call. Ask the member to share only its request ID. Can an administrator tell a gateway refusal from a provider failure? How does an unknown cost appear?
4. Replace a model in a test group. Count the clients that need reconfiguration and verify a tool call before widening access.

Portico fits an organization that wants to run its own gateway, with one administrator who grants model access without distributing provider credentials. One person can use it alone. Portico does not run or schedule agents. SQLite works on a single host. Your team handles HTTPS, backups and upgrades. Chat and payments require separate products.

These links describe each project's intended use. Record the exact version, deployment mode, and license for each trial. For instance, [LiteLLM's OIDC guide](https://docs.litellm.ai/docs/proxy/admin_ui_sso) describes licensing by user count. Check the version you plan to deploy.

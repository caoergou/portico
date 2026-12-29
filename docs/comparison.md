# Choosing an AI gateway for your team

[简体中文](comparison.zh-CN.md)

Start with a task you do every week. Try onboarding a teammate or investigating a bill to see where the workflows differ.

## Shortlist by task

We checked the linked project documentation on **29 December 2026**. The table suggests what to try. We have not tested these gateways side by side.

| Task | Project docs | What to check |
| --- | --- | --- |
| Give a teammate and a scheduled job separate keys under one spending limit | [Portico shared group limit](guide/limits-and-billing.md), [LiteLLM team budgets](https://docs.litellm.ai/docs/proxy/team_budgets) | Which calls count toward the limit? When does the gateway block the next call? |
| Call different providers from an application | [LiteLLM SDK and proxy](https://github.com/BerriAI/litellm), [Portkey Gateway](https://github.com/Portkey-AI/gateway) | What changes in your SDK? Test streaming, tools and conversation history. |
| Manage provider channels and distribute access tokens with quotas | [New API](https://www.newapi.ai/en/ai-gateway), [One API](https://github.com/songquanpeng/one-api/blob/main/README.en.md) | Does a quota apply to a token, an account or a group? Do you need top-ups or redemption codes? |
| Manage models and MCP services together | [Higress](https://github.com/higress-group/higress), [Bifrost](https://www.getmaxim.ai/bifrost) | Which edition supports your needs? Can your team operate that deployment? |

## Run the same trial

In the [Portico weekly report example](guide/shared-budget.md), a job stops on step nine. The first eight requests still count against the shared limit. Try tracing the charges in each gateway you evaluate.

1. [Give a colleague and a scheduled job separate access](guide/member-setup.md) to the same model. Record setup time, required choices and which steps need help.
2. Set a shared limit. Check who can see the balance and how a hold affects it. Export the bill and check one request by ID.
3. Pick a failed call. Ask the member to share only its request ID. Can an administrator tell a gateway refusal from a provider failure? How does an unknown cost appear?
4. Replace a model in a test group. Count the clients that need reconfiguration and verify a tool call before widening access.

Record the version, deployment mode and license for each trial. Mark any step you could not verify. For example, check the user count and version requirements in [LiteLLM's Admin UI OIDC guide](https://docs.litellm.ai/docs/proxy/admin_ui_sso) before planning single sign-on.

Portico fits an organization that wants to run its own gateway, with one administrator who grants model access without distributing provider credentials. One person can use it alone. Portico does not run or schedule agents. SQLite works on a single host. Your team handles HTTPS, backups and upgrades. Chat and payments require separate products.

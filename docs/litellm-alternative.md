# Evaluating Tollarch as a LiteLLM alternative

[简体中文](litellm-alternative.zh-CN.md)

If your team already uses LiteLLM virtual keys, start with one question. Can an administrator explain why a colleague's next request was refused while the team still had money left? Use one request ID and one export to test the answer before moving clients.

## Which workflow matters?

- **Embedding a library in your app.** [LiteLLM documents a Python SDK and a proxy](https://github.com/BerriAI/litellm). If the application depends on SDK features, keep a working SDK path during the evaluation. Tollarch runs as a [separate gateway service](guide/install.md).
- **Keeping provider keys on one host.** LiteLLM documents [virtual keys](https://docs.litellm.ai/docs/proxy/virtual_keys). Tollarch uses [personal and service account keys](guide/member-setup.md) and supports a single host with SQLite. Decide who will own each unattended credential.
- **Sharing a spending limit.** Compare [LiteLLM team budgets](https://docs.litellm.ai/docs/proxy/team_budgets) with [Tollarch group limits](guide/limits-and-billing.md). Ask how ongoing calls affect the next one, how unknown charges appear and how to trace an individual attempt.

We checked the linked documentation on 30 December 2026. These are documented workflows. We did not benchmark the two products or verify identical enforcement behavior.

## Run a small migration trial

1. Record the existing model name, request format and client settings. Keep the old route available. Use a test group and simulated traffic first.
2. In Tollarch, grant one model to a member and a service account. Set a shared limit and confirm it applies to both. Keep real provider credentials out of the clients.
3. [Trace the weekly report](guide/shared-budget.md). Eight simulated requests cost $0.898 in that example. The ninth was refused before dispatch. Look for the same request IDs and charges in the administrator's export.
4. For a live trial, agree on a small spend first. Run a fresh, harmless request from each client. Confirm the actual caller, model, completion status and cost. A single client action may produce several calls. Do not replay production work on two routes.
5. Verify streaming and a harmless tool call before inviting more users. If the outputs, charges or access differ from what you expected, restore the previous client settings and revoke the trial keys.

## Decide whether to move

Keep your existing path if a required SDK feature, protocol or billing export fails the trial. If the shared balance and request records reconcile, try [Claude Code or Codex](guide/coding-budget.md) with a small group. For a broader shortlist, see [gateway selection](comparison.md).

# Compare New API, Portkey, Bifrost and Tollarch on one task

[简体中文](gateway-trial.zh-CN.md)

A teammate and a service account use the same model. Can you disable one without interrupting the other? Pick a gateway to try based on the decision you need to make.

## Which gateway should I try first?

| Start with | Documented capability | What to verify in your installation |
| --- | --- | --- |
| [New API](https://github.com/QuantumNous/new-api) | Users, groups, quotas and usage logs. The quick start uses SQLite. | Restrict a token to the test model and find the corresponding usage entry. |
| [Portkey Gateway](https://github.com/Portkey-AI/gateway) | Local startup with npx and routing from the OpenAI SDK. | Change the destination in a test client. Check the model name, response format and streaming. |
| [Bifrost](https://github.com/maximhq/bifrost) | Virtual keys and hierarchical budget management. | Use two keys under a shared budget. Record which limit applies when both calls run together. |
| [Tollarch](guide/member-setup.md) | Personal and service accounts can share a [group limit](guide/limits-and-billing.md). | Disable the test service account. Verify that a new call from the member can still succeed. |

Sources checked on 30 December 2026. These are suggested tests. We have not run a head-to-head trial. Confirm the edition and license that cover each feature. See the [deployment and sign-in matrix](comparison.md).

## What should I record?

Use simulated requests or an approved test budget. Note the product version, enabled features and model price. Keep a separate record for each caller. For each attempt, record the policy in force, amount held, result, amount settled and reference you can find in the export. Leave unavailable amounts unknown.

For example, two $3 holds cannot both fit into $5 of remaining credit at once. Watch whether both requests reached the provider, whether one waited or was refused, and what the balance became after settlement. A budget field in a settings page alone cannot answer that question.

## Before turning off the old route

Revoke only the service account's trial credential. Verify that the person can still call the model and that the service account's previous charges remain attributable. If this requires changing everyone's key, include that disruption in the decision. See [how to investigate an unexpected charge](guide/agent-budget.md).

# Tollarch at a glance

[简体中文](facts.zh-CN.md)

Tollarch is a self-hosted AI gateway for teams. Keep provider keys on the gateway. Give each person and service account its own key, share a budget and trace costs by request ID. People keep using their own clients.

## What do I need to run it?

| Decision | How Tollarch works | Where to verify |
| --- | --- | --- |
| License | Apache-2.0 | [License text](https://github.com/caoergou/tollarch/blob/main/LICENSE) |
| Server | One Go executable with an embedded console. Start with the v0.1.0-rc.1 Docker image on Linux amd64 or arm64. Source builds are also available. | [Installation](guide/install.md) |
| Storage | SQLite by default on one host. Use PostgreSQL for multiple replicas. | [Replica requirements](guide/multi-replica.md) |
| Sign-in | Local accounts by default. Built-in OIDC requires no extra Tollarch license. Choose before first start. | [OIDC setup](guide/install.md#optional-oidc-sign-in) |
| Access | Grant models to people and service accounts. A shared limit can cover both. | [Access and keys](guide/member-setup.md) |
| Spend | Check the estimated hold against applicable limits before a provider attempt. Settle reported usage when costs are known. | [Limits and billing](guide/limits-and-billing.md) |
| Investigation | Find a request by its response header `X-Tollarch-Request-Id`. Review attempts and any missing cost information. | [Inspect a request](guide/inspect-request.md) |

## What does a limit cover?

A limit covers eligible requests that pass through the gateway. Direct calls with a provider key bypass it. Tollarch can refuse a new attempt. It cannot terminate a process on another machine or undo earlier charges. A missing price or incomplete usage can leave the provider's final charge unknown. Read the [operational limits](known-limitations.md) before using a report for accounting.

## How can I check this without paying a provider?

[Compare requests against a shared budget](guide/shared-budget.md) and match the request IDs to the exported rows. The example explains why a refused step can cost zero while the job still has a bill. For deployment questions, see the [FAQ](faq.md). For other gateways, start with the [comparison](comparison.md).

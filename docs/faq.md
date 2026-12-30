# Tollarch FAQ

[简体中文](faq.zh-CN.md)

## Can I start alone and invite colleagues later?

Yes. Start as the administrator on one host. Connect a provider, make one model available and try a personal key. Later, invite people with their own accounts and grant access to that model. Keep unattended jobs on [service accounts with a named owner](guide/member-setup.md). You can revoke one caller's key without replacing everyone else's.

## Can I switch from local accounts to company SSO later?

An instance initialized with local accounts cannot switch to OIDC in place. If company login is a requirement, [configure OIDC](guide/install.md#optional-oidc-sign-in) before the first start. Plan for HTTPS, backups and upgrades on your own infrastructure.

## Why did a request fail with money left?

Imagine a $100 monthly limit, $90 spent and $8 reserved by calls still in flight. Only $2 is available. A new attempt needing $3 receives `402 budget_exhausted` before dispatch. Wait for holds to clear or check whether a smaller maximum output fits. [Inspect the limit at the time of refusal](guide/inspect-request.md) before retrying.

## Is every failed request free?

No. A local refusal before the first dispatch costs nothing. Earlier attempts on the same request may already have incurred charges. If a stream stops without usage, the cost may stay unknown. Check each attempt with its request ID. Avoid retrying an operation whose outcome is uncertain. See the [billing limits](known-limitations.md).

## Why do shared spend and the billing export differ?

The shared limit uses the group's **current members** and includes eligible spending from before they joined in the current period. Billing keeps the billing group recorded at request time. Moving a person can therefore change the live balance while leaving past billing rows intact. [Compare the period, currency and request IDs](guide/limits-and-billing.md).

## Does Tollarch stop a runaway agent?

It can block further calls that pass through the gateway when a limit applies. Stop the process in its own scheduler if it keeps retrying. For an incident, share the request ID and error code privately with the administrator. Omit messages, credentials and full logs. See [how to trace a job](guide/inspect-request.md).

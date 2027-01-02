# Why was a request refused?

A refusal before the first attempt costs nothing. If a provider received an earlier attempt, check that attempt separately. A missing usage report leaves the cost unknown.

## Find the request

1. [Open the hosted demo](https://tollarch.itseric.dev/#demo) or [run it locally](https://tollarch.itseric.dev/#quickstart). The demo uses simulated providers.
2. Sign in as **Bob**. In **My usage**, open a refused request and copy its request ID.
3. Sign in as **Alice** in a private window. Paste the ID into **Request records**. Check the reason for the refusal and whether any attempt reached a provider.

## Check the limit and the bill

If a shared limit blocked the request, compare the amount needed with the amount left at that moment. Subtract both settled spend and outstanding holds from the group limit. A hold reserves funds while a request is in progress.

In the local demo, open **Request records** → **Billing**. Choose a period that includes the request and select **Export CSV**. Find the ID in `x_tollarch_request_id`. For a request refused before any provider attempt, `x_tollarch_charge` reads `not_billed`.

[Set a shared group limit](limits-and-billing.md) · [Look up a request ID](inspect-request.md) · [Take the full demo tour](../demo.md)

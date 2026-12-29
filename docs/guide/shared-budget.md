# If a job hits its budget on step nine, do the first eight still count?

**Yes.** In this Portico demo, the first eight requests cost **$0.898** in total. The ninth costs **$0**. Portico refused it before sending it to a provider. The earlier charges still count against the team's monthly limit.

Priya and the **Weekly report** service account share the **Data** group budget. Before sending a request, Portico checks how much it needs to reserve. On step nine, the amount left after spending and existing holds was too small.

## Read the bill

| Weekly report | Cost in USD |
| --- | ---: |
| Step 1 · One search | 0.005 |
| Steps 2–8 · Seven file requests | 0.893 |
| Step 9 · Refused before dispatch | 0.000 |
| **Total for this run** | **0.898** |

The demo simulates providers. No money changes hands. These figures come from a local run with the demo clock set to 15 December 2026 at 10:00 UTC. The billing report and CSV matched on all nine request IDs. Amounts can vary with the demo date.

## Check the nine requests yourself

1. [Open the demo](https://eric.run.place/portico/#demo) or [run it locally](https://eric.run.place/portico/#quickstart). Sign in as **Alice**, the administrator.
2. Under **Members** → **Service accounts**, find **Weekly report**. Alice owns it. In **Groups & limits**, open **Data** to see the shared monthly limit.
3. In **Request records**, search for `Weekly report`. Open the refused request and check the limit, spending and holds at the time.
4. Close the details and select **Task sessions** → **Last 7 days**. Open the **Weekly report** run with nine requests. Eight settled. The last one is marked `not_billed` in the billing export.

A request that fails **after** reaching a provider can still cost money. If the provider has yet to report usage, leave that cost pending until you can confirm it.

[Set a shared group limit](limits-and-billing.md) · [Look up a request ID](inspect-request.md) · [Take the full demo tour](../demo.md)

# Share a team budget across Claude Code and Codex

[简体中文](coding-budget.zh-CN.md)

Give each developer a separate personal key and put the people in one group with a monthly limit. The group counts eligible requests from either client. For unattended builds use an approved service account with an owner. Keep provider keys on the gateway.

## Set the boundary as an administrator

1. [Connect a provider](connect-provider.md). Check the model's price and the [client formats](../providers-and-clients.md) it accepts. Choose a compatible model for each tool.
2. In **Members** → **Groups & limits**, create a group for the pilot. Select **Shared group limit**, enter the approved monthly amount and confirm the currency. Grant only the required models. Check for exemptions and grants from other groups.
3. Invite the two developers and add them to the group. Check **Also limited by** for both. Eligible spend earlier this month can already count toward the balance. [Review the starting amount](limits-and-billing.md).

## Set up one client as a developer

Follow [installation and sign-in](member-setup.md) on your own computer. Check the gateway address and selected model. Run just the setup command for your tool and restart it.

| Tool | Configure | Restore the previous settings |
| --- | --- | --- |
| Claude Code | `tollarch setup claude` | `tollarch reset claude` |
| Codex 0.118 or later | `tollarch setup codex` | `tollarch reset codex` |

Run `tollarch status` to check limits. Restoring settings can send the next call to your previous provider. Revoke unused trial keys separately under **Personal keys**.

## Check the first bill

**Live calls can cost money.** For a free walkthrough use the [demo with simulated providers](shared-budget.md). For a pilot, keep other traffic idle and have each person send a short message. A client can issue several model requests. Find each one under **My usage** and send only the request IDs privately to the administrator.

After the holds clear, the administrator checks **Request records** and compares the increase in shared spend with the eligible settled amounts for the same period and currency. Exclude administrator probes. If a client succeeded but nothing appears, check the selected destination and account before trying again. If a cost is missing, [inspect the request](inspect-request.md) before drawing conclusions.

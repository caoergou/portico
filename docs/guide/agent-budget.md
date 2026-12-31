# What to do when an agent keeps spending

[简体中文](agent-budget.zh-CN.md)

If you see repeated paid calls from a scheduled job, stop the job in its scheduler. Tollarch controls new requests through the gateway. It cannot stop the process or cancel an operation the provider already accepted.

## Contain the next call

- **Job owner.** Pause retries at the source. Keep the request ID, time and error code. Do not post credentials or prompts. Check whether the job also has a direct provider connection.
- **Administrator.** Find the caller in **Request records**. Verify the owner before disabling the affected [service account](member-setup.md). Other jobs using it will also lose access. Leave unrelated personal keys alone.
- **Before restarting.** Use a separate service account for this job. Grant only the needed models. Confirm the account has an applicable [limit](limits-and-billing.md). The default limit for people does not cover service accounts.

## Explain the charge

Use the gateway's `X-Tollarch-Request-Id` to inspect each request. If you supply a fresh `X-Tollarch-Run-Id` for a job run, reuse that marker across its requests and change it for the next run. Check which calls were really part of this run before adding them up.

| Evidence | Interpretation | Next step |
| --- | --- | --- |
| First attempt refused locally with `402 budget_exhausted` | No provider charge for that attempt | Check spent, held and required amounts before retrying. |
| A fallback was refused | An earlier attempt may have cost money | Review all attempts under the request ID. |
| The provider may have accepted a call but usage is missing | Charge unknown | Check the provider's records before replaying any work. |

## Resume only unfinished work

In the [simulated weekly report](shared-budget.md), eight requests had already cost $0.898 when the ninth was refused. Restarting from the beginning could repeat the first eight charges. After fixing the limit and checking that the first eight steps completed, resume at the refused step if the job supports it. Keep retries bounded in the job itself and [check the next request](inspect-request.md).

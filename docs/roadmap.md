# Roadmap

[简体中文](roadmap.zh-CN.md)

Tollarch helps an organization manage model access: who may call, how much they may spend and what happened. Two kinds of work come first. One reduces what an administrator has to repeat. The other shortens the time one person needs from install to a first request.

## Available in the current source

[Run the local demo](https://github.com/caoergou/tollarch/blob/main/README.md#try-tollarch) with simulated providers or [start a self-hosted instance](guide/install.md). Inspect the same call from two roles. Try personal keys, service accounts with an owner, shared group limits, task sessions, billing reconciliation by billing group, the billing CSV and fixed model names. Read the [current limitations](known-limitations.md) before connecting real users.

- [Review provider changes](guide/connect-provider.md#when-the-provider-changes-a-model-or-price) in Inbox. See who used a model before acting on a new price or retirement date.
- [Replace a model behind a fixed name](guide/connect-provider.md#replace-a-model-behind-a-fixed-name). Check client needs, access and fallback order before you confirm.
- [Compare two runs](guide/inspect-request.md#how-do-i-set-a-run-id-and-compare-costs) from the same caller by model or labelled step.

**The first public release target is v0.1.0. It has no date yet.** Try the [v0.1.0-rc.1 Docker command](guide/install.md). After code is merged or an issue is closed, still check that the version you installed includes the capability.

## Checks before the first public release

All **8 checks** must pass before release. Expand a check for the steps.

<details markdown="1">
<summary markdown="block">

### First request on an empty host

</summary>

- A **first-time user** works without help. Target **five minutes** from choosing a local install on a clean Docker host with a provider key ready to receiving a real reply and checking its cost. Include the first image download and key backup. Record time and where help was needed. Simulated calls do not count.
- Docker → connect a **real provider** → send a request.
- Run `tollarch setup` → send a client request → check both costs in **My usage**.
- Repeat the client test end to end for all six one-command clients.

</details>

<details markdown="1">
<summary markdown="block">

### A colleague and a service account

</summary>

- Make one call each against **one shared group limit**.
- Find the service account’s owner and transfer management.
- Stop either caller independently. Confirm a service account without a limit is easy to spot.

</details>

<details markdown="1">
<summary markdown="block">

### Reconcile a billing group

</summary>

- Change a caller’s primary billing group. Only **later requests** should move.
- For one period, match the console total to the **billing CSV**. Count every charge once, under the group recorded when the request arrived.

</details>

<details markdown="1">
<summary markdown="block">

### Search fees

</summary>

- **Gateway search** → grant access to a group in the console. Verify reservation before dispatch, with the experimental switch off.
- **Provider search** → verify pricing uses the provider’s reported usage for at least the two most used API formats. Match a known fee to the ledger and CSV.
- Mark unknown tool fees as **unpriced** and the request total as **incomplete**.
- In the demo, find a service-account job that uses search.

</details>

<details markdown="1">
<summary markdown="block">

### Try the shared demo

</summary>

- **Use fictional data. Other visitors can see edits.**
- **Member** → create a key → call a simulated provider.
- **Administrator** → find the request by ID → change the member’s limit.
- Check the next request uses the new limit. After an automatic reset, verify the original limit returns.

</details>

<details markdown="1">
<summary markdown="block">

### Subscription risks

</summary>

- Before enabling access, explain **who can use it**, the terms and the risk of suspension.
- Identify any **billable fallback** and show how to revoke access.

</details>

<details markdown="1">
<summary markdown="block">

### Check the launch pages

</summary>

- Run the demo to verify each claim on the first screen of the **README** and website.
- Check comparisons against the [four product rules](https://github.com/caoergou/tollarch/blob/main/PRODUCT.md#how-we-describe-tollarch).

</details>

<details markdown="1">
<summary markdown="block">

### Check the release image tag

</summary>

- Before publishing **v0.1.0**, confirm the old image package with that tag is gone. A conflicting revision stops publication.

</details>

**Checks already completed**

- A shared prompt cache key no longer counts as a session marker. Requests with no marker at all can still appear as a time-window estimate, which cannot be paused.
- Three replicas sharing one PostgreSQL 16 database passed the acceptance run for next-request access and guardrail enforcement, fail-closed guardrail reads, concurrent spend limits, and mid-stream crash recovery, with a Helm values file for three replicas on PostgreSQL ([Multiple replicas on PostgreSQL](guide/multi-replica.md)).
- Replicas poll every 1.5 seconds for provider routes, fixed names, session pauses and member visibility. On PostgreSQL, requests also check a cached fixed name’s revision before choosing a route. New names may wait for the next successful poll. See [Known limitations](known-limitations.md) for cache affinity, multi-region deployment and PostgreSQL failover.

## After the release, at a steady pace

After the first release, finish one of these every few weeks.

1. **More clients set up with one command.** Cursor, Cline, Roo Code and others have only a configuration to copy today.
2. **New models usable on the day they launch.** Keep the model catalog and the provider presets current.
3. **Providers in China and Coding Plans.** Complete presets and prices. Compare one day of peak and off-peak DeepSeek charges with the Alibaba Cloud bill at the same exchange rate. Target a difference of at most 2%.
4. **Moving in from another gateway.** Import existing providers, members and keys.
5. **Contributing a provider preset.** One manifest is enough for a pull request. See the [contributing guide](https://github.com/caoergou/tollarch/blob/main/CONTRIBUTING.md).

## Next version

- **Remote tool servers and image generation.** They are behind `TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB`, which is off by default.
- **A role limited to one billing group.** Let a budget owner see their billing group's spend without becoming a gateway administrator.

## Out of scope

Tollarch does not run, schedule or observe an agent. Sandboxes, local tools, loop detection and tool servers that need each person's own sign-in belong to the layer that runs the agent. Chat interfaces, prepaid credits, payment processing and quota resale are also out of scope.

## When the order changes

If a first-time user still needs help to send a first request, simplify that step first. If a team cannot reconcile a real bill, solve attribution before offering savings advice. Invest more in directory sync and experimental tools only after several teams repeatedly meet a specific need.

[Describe your use case](https://github.com/caoergou/tollarch/issues/new?template=use-case.yml) with the role, the recurring task, the step that blocked you and the expected outcome. Do not include credentials or conversation content.

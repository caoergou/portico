# Product scope

**Tollarch is an open-source, self-hosted AI gateway for managing model access across an organization.** One administrator connects providers once, decides who may call which model and how much each caller may spend, and can explain any call afterwards.

## Who chooses it

The first adopter is technical and runs the gateway part-time. Typically this is the engineer colleagues already ask for API keys. They can use Docker and read a log. They have no dedicated AI platform team.

Three groups meet at the gateway.

| Group | What they do | What Tollarch gives them today |
| --- | --- | --- |
| Administrator | Deploys the gateway, connects providers, grants access, sets limits and investigates | Creates and approves service accounts, sets their access and transfers or disables them. Group limits, billing export and request records also require an administrator session. |
| Callers | A person uses a personal key in their own client. An unattended job such as an agent uses a service account with an accountable owner. | Self-service setup, effective limits, their own usage and a request ID to share. Members can request service accounts and manage keys for the accounts assigned to them. |
| Budget owners | Answer for what a team spends. They may have no technical role. | Answers through the administrator. A role limited to one billing group does not exist yet. |

**One person is a supported starting point.** A single developer can act as their own administrator: connect several providers, set up their clients with one command and see what they spend. The same instance later serves a team without a migration.

A team with one provider and no shared access or cost problem may be better served by that provider's own console.

## What Tollarch manages and what it leaves alone

Tollarch manages calls that pass through it. It does not run, schedule or observe an agent. It cannot tell when a job starts, whether it succeeded or how to stop its process.

**The test for scope:** a resource the organization holds a credential for and receives a bill for belongs in Tollarch. How a task executes belongs to the runtime that executes it.

| Area | Decision |
| --- | --- |
| Model calls | Core. Access, limits, reservation, settlement and request records. |
| Search | In scope for the first public release. Gateway-hosted search leaves the experimental switch, reserves funds before it calls out and can be granted to groups in the console. Search hosted by a model provider is priced from the usage the provider reports, on at least the two most used API formats. A request whose tool fee cannot be priced is marked as such and never shown as fully accounted. |
| Remote tool servers and image generation | Next version. They stay behind the experimental switch until then. |
| Agent runtime, sandboxes, local tools, loop detection, tool servers that need each person's own sign-in | Out of scope. |
| Orchestration, end-user chat, resale, payment processing, automatic purchasing | Out of scope. |

A task is what the caller or its client names as one, through a run or session marker. A shared cache key is not a marker. Requests without a marker may appear as a time-window estimate. An estimate is labelled as one and can never be paused or used for exact allocation. Add no further inference. A task pause blocks later matching requests. It cannot stop an external process or reverse a charge.

## What we want users to accomplish

| Decision | Outcome to design for | Evidence to ask for |
| --- | --- | --- |
| Can I get this running myself? | One person goes from an empty host to a first request, then sets up a client with one command. | Time from install to first request for a first-time user. Record every step that needed help. |
| Can I give someone access today? | The administrator picks the provider, recipients and limit. Advanced routing stays optional. | One real client call per identity, separate revocation and the correct effective limit. An admin probe alone proves less. |
| Can I explain this bill? | A shared group limit refuses a request before it leaves. Each charge records the billing group it belonged to when it happened. | Select a period, explain an expensive call and a refusal, and reconcile known charges by request ID. Change a caller's primary billing group and confirm earlier charges stay where they were. |
| Can I keep this working next month? | Routine provider changes require little repeated configuration. Keep a stable model name when callers are compatible. | Explain the impact on callers, access and spend before changing policy. Exercise an incompatible client and a failed switch. |

These are product goals. The [roadmap](docs/roadmap.md) separates today's source behavior from work still to verify. The [provider matrix](docs/providers-and-clients.md), [API](docs/api.md) and [operational limits](docs/known-limitations.md) own the details.

One of these goals describes work in progress. A shared group limit is computed over a group's current members, so moving a caller between groups moves its spend for the period. Billing is recorded separately, with the caller's billing group at the time of the request. An administrator assigns this group on the page of a member or in a service account's settings, reconciles a period under **Request records** → **Billing** and exports the same selection as CSV.

## Decisions that guide trade-offs

- **Make the ordinary path short.** Start with one host, one provider and one useful model. Keep a single-instance SQLite path. Preserve explicit choices about where credentials go, who gains access and what can cost money.
- **Preserve the difference between a person and a service account.** A service account can outlive its owner. A group may grant access or enforce a shared limit. Those facts alone do not establish a billing group.
- **Make uncertainty visible.** One task may include many logical requests. A request may have several provider attempts. Treat grouping confidence independently of charge status. Label a group that comes from a time window as an estimate. Show an unknown charge as unknown.
- **Automate discovery on authorized sources.** Show who is affected and what changed. Require a deliberate decision for new spending rules, wider access or a model replacement. A provider can change its price before review. Never rewrite past charges or present stale prices as guaranteed.
- **Keep subscription access explicit.** Retain Coding Plan API access for permitted uses. Explain provider-specific sharing, automation and account suspension risks before distribution. A warning cannot confer permission.
- **Protect trust.** The core ledger does not store conversation bodies. A redacted provider error can be retained for administrators under [INV-08](docs/invariants.md#inv-08-no-content-at-rest). Keep authorization, egress, reservation and settlement mandatory for extensions.

## First public release

The target version is **v0.1.0**. It follows a period of running our own deployment and has no date. The [installation guide](docs/guide/install.md) starts with the versioned Docker release candidate. Source builds are also available.

Reach comes first at launch. The hook is a team story with a one-command demo: a colleague and a service account under one shared limit, seen from the member and the administrator. A separate single-user mode is not planned.

Release prerequisites:

- One person completes the path from an empty host to a first request without help.
- A colleague and a service account each make a call under one shared limit, and either can be stopped alone.
- Each charge records its billing group at request time.
- Search is governed as described above, and the demo includes a service-account job that uses search.
- One replica on SQLite is the default; several replicas behind PostgreSQL have an acceptance suite in the repository ([Multiple replicas on PostgreSQL](docs/guide/multi-replica.md), run by hand) and the limits listed in [known limitations](docs/known-limitations.md).
- The hosted demo lets visitors change shared sample data and resets it regularly.
- The old image package that carries the `v0.1.0` tag is gone before the release is published. Otherwise the release workflow stops at its revision check.

The launch pages for the README and the site are written close to release. Every sentence on their first screen must be reproducible in the demo.

## How we describe Tollarch

The README and site may compare Tollarch with named alternatives under four rules. Compare only facts that can be checked today, such as license, presence of a feature or deployment shape. Give each claim a source and the date it was checked. Check every claim again before a release. Never use another project's security incident as a selling point.

## How to choose the next iteration

Prefer the smallest change that removes a recurring setup step, explains a disputed charge or prevents a costly mistake. Treat incorrect billing, unexpected permission changes and unsafe task controls as release blockers for the affected workflow.

After launch, watch how long a first-time user needs to reach a first request, how many visitors to the demo go on to install, and how many issues come from people outside the project. A pilot with five first-time administrators, four of whom connect a colleague and a service account to one shared limit in ten minutes, is an observation to make after launch. Use consented observations and synthetic examples in public reports.

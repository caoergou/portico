# Portico: notes for coding agents

Portico is a self-hosted AI gateway for managing model access across an organization. It manages calls that pass through it and does not run, schedule or observe agents. Read [PRODUCT.md](PRODUCT.md) for decisions, [DESIGN.md](DESIGN.md) for interaction rules and [the roadmap](docs/roadmap.md) for proposed outcomes. Keep the distinction between people, service accounts and the applications that call the gateway.

## Before you start

1. Read this file, [LESSONS.md](LESSONS.md), the relevant [invariants](docs/invariants.md) and the files in the [routing table](#routing-table-read-before-you-touch). Check the current branch, local changes and existing issues.
2. Use the maintainer's request, an issue or a scoped task card as the brief. Respect any explicit file or permission limits. A private planning card is optional for public contributors.
3. Identify **who is affected, what they need to decide, the current evidence, the smallest change and a failure case**. For example, two jobs may share a cache key. Pausing one must leave the other running. State which role, action and result will prove the change.
4. Establish the baseline using [the gate](#the-gate). Record pre-existing failures separately and preserve the user's work.

## Where work happens

Issues, branches, pull requests and review records live in this repository, and all of them are public. Branch from `main`, open a pull request, let CI run the full gate, and merge by squash. Before you start on an issue, look for a claim in it and write your own. Red line 12 applies to issues, pull requests and review comments as it does to commits.

## How to iterate

- Prefer removing a repeated setup step to adding a setting. When a new control is necessary, explain the safe default, who can change it, the impact on cost or access and how to recover. Include an ordinary API or unattended caller when a change is client-independent.
- Use a real entry point and simulated providers for reproducible evidence. Verify both the positive case and the failure that matters. Compare user-visible results across roles, the ledger and exports when they describe the same event. Keep synthetic examples separate from observed results.
- Keep the issue as the source of progress. The roadmap records user outcomes and release checks. The guide describes behavior a reader can exercise at its stated revision. Link the issue when a capability is planned. A closed issue is insufficient release evidence.
- Finish with what changed for the user, evidence, remaining limits and any follow-up decision. Keep credentials, real prompts and private planning references out of public artifacts.

## Map

| Path | Contents |
| --- | --- |
| `cmd/portico-server` | Server binary entry: `serve`, `demo`, `validate`, `db`, `migrate-to-postgres`, `setup-token`, `healthcheck`, `version`, `mock-mcp` |
| `cmd/portico` | Member CLI binary entry: `login`, `setup`, `reset`, `status`, `usage`, `models`, `update`, `version` |
| `internal/gateway` | HTTP routes, auth wrappers, model dispatch, channel store, proxy store, admin and portal APIs. Own [AGENTS.md](internal/gateway/AGENTS.md) |
| `internal/gateway/portal.go` | Serves the embedded React console and the build instructions when web assets are absent |
| `web/` | The React console, account pages and licensed artwork. `make web` builds into `internal/gateway/webui/dist` for `go:embed`. Own [AGENTS.md](web/AGENTS.md) |
| `internal/model` | Chat Completions, Messages, Responses and Gemini, translation, usage extraction, outbound choke point. Own [AGENTS.md](internal/model/AGENTS.md) |
| `internal/pricing`, `internal/meter` | Usage to priced dimensions; the ledger |
| `internal/access`, `internal/auth`, `internal/seal` | Principals, keys, grants, quota; OIDC sign-in and session; AES-256-GCM credential sealing |
| `internal/provider`, `internal/catalog` | Built-in provider registry and credential origins; `models.dev` model catalog |
| `internal/mcp`, `internal/category`, `internal/skills`, `internal/hooks` | MCP entry and upstreams; search and image vendors; skill distribution; hook bus |
| `internal/manifest`, `internal/config`, `internal/envyaml` | Plugin manifest types; YAML config; `!env` values |
| `plugins/`, `examples/demo/` | Shipped manifests; the demo config `make check` validates |
| `deploy/`, `Dockerfile` | Helm chart, self-host bundle, image |
| `docs/` | [invariants.md](docs/invariants.md), architecture, roadmap and plugin docs, generated site |
| `scripts/` | Portal Node tests, site and icon generators |
| `.agents/rules/` | Topic rules, reached through the routing table |
| `PRODUCT.md`, `DESIGN.md` | Authoritative product boundaries, user flows, visual tokens and component specs |

## The gate

- **Documentation only.** Check examples against the current commands, links and anchors in both languages, then run `git diff --check`. For pages served from `docs/`, install the pinned Python-Markdown with `python3 -m pip install -r scripts/requirements-site.txt`, run `make site` and include the generated output. `make check-site` confirms that the pages match their sources, and CI runs it. Inspect desktop and mobile renders. Apply F13 for site visuals; new wording in a guide needs no screenshots. CI runs the full gate for it as for any pull request; you need not run it yourself.
- **Application or tooling changes.** Run the whole `make check-fast` target before and after changes. Run the full `make check` with the race detector for money, access, credentials, outbound calls, storage or concurrency on a suitable dedicated machine. PostgreSQL tests require `PORTICO_TEST_POSTGRES_URL`. Preserve every guard. Report any failure or skipped coverage.
- **Shared machines.** Follow [the scheduling rules](#several-agents-on-one-machine). The CI run of the pull request is the full merge gate for code changes.

### Before a merge: the full gate

**Code changes require a green full gate before merge.** The [`ci` workflow](.github/workflows/ci.yml) runs the parts of `make check` side by side on clean machines, with `make vulncheck`, `make check-site` and the image check, for every pull request into `main`. Its `check-main` result is required for a merge and passes only when every part did, the image check and the multi-replica run included. A change to documentation alone runs it too. A run starts when a pull request into `main` is opened, reopened, pushed to, or marked ready for review. A run that starts while the pull request is a draft skips the parts and fails `check-main`. Editing the title, the description or the base branch starts no run of the gate; only the picture check in [`visual-evidence`](.github/workflows/visual-evidence.yml) reads the description and runs again. After you move a pull request from another base to `main`, push, or close and reopen it, to start the run. A branch from before 2026-12-29 reports the earlier name, `check`: merge `origin/main` into it to get `check-main`.

1. Commit, and merge the current `origin/main` into your branch, so that the run covers what will be on `main`.
2. Push the branch and open or update the pull request. Red line 11 applies to this push like to any other: when you may not push, say in your report that the run is missing, and leave it to the person who gave you the task.
3. Read the result with `gh pr checks`.
4. The run starts PostgreSQL 18 and includes the PostgreSQL tests. To run them yourself, set `PORTICO_TEST_POSTGRES_URL` for `make check-tests`.
5. After a failure, read the log and run the failing part by itself: `make check-web`, `make check-go`, `make check-tests` or `make check-site`. Repair the cause and push to the same branch. Never repeat a failed run without a change: a test that fails now and then is a fault to report.
6. After a success, write the commit and the address of the run into the Verification section of the pull request.

A run covers one commit. After a new commit, or when `main` has changed the same files, run it again.

### Several agents on one machine

When multiple contributors share a machine these scheduling rules replace the local full run. Many full runs side by side have used up its memory and stopped each other.

1. **Heavy commands wait for a turn.** Run `go build`, `go vet`, `go test`, `tsc`, `vitest`, `eslint`, `vite`, `make site` and `make check-site` through `scripts/shared_machine.sh run <command>`. Exit code 75 means that nothing ran.
2. **Test here only what you touch.** The race detector, the whole of `internal/gateway`, PostgreSQL and the image belong to the full gate.
3. **Reuse what is there.** In a new worktree, `scripts/shared_machine.sh deps` provides `web/node_modules` and `scripts/shared_machine.sh web` the built console. Never use a symlink for `web/node_modules`: `tsc -b` keeps its state in it and then passes with type errors.
4. **Do not repeat a green check.** A commit with a green run is not tested again, a reviewer included, who runs only what proves a finding.
5. **Say what you take on.** Before you start, look for a claim in the issue and write your own, with the files that others may change too. Write again when you pause and when you finish. Post it yourself only when you are authorized to write to the issue. Otherwise hand the text to the person who gave you the task.
6. **Stop only what you started**, by its process ID, never by a name.

## Red lines

Each line names the invariants it protects. Full statements and guard tests are in [docs/invariants.md](docs/invariants.md).

1. **Keep the pipeline order**: identify, authorize, reserve, route and attempt, settle, record. Every response, refusals included, carries a request ID. (INV-01, INV-05)
2. **Never replay** a request once output reached the client, the upstream reported usage, or acceptance is unknown. Requests with hosted tools or bound history go to the first candidate only. (INV-02)
3. **Unknown is not zero, empty or success.** A failed read, a failed parse, a missing price and missing usage stay unknown. Known usage only grows. (INV-03, INV-04)
4. **All outbound HTTP goes through the egress choke point.** A missing proxy or a credential that cannot be opened skips the deployment; it never falls back to the system proxy or a direct connection. A credential is sent only to the origin it is bound to. (INV-06, INV-12, INV-17)
5. **No secret and no request or reply content** in logs, the ledger, responses, error messages or the data volume. The only exception is the redacted error reply that INV-08 describes. (INV-07, INV-08)
6. **One authorization decision** for listing and calling, rechecked before every outbound attempt. Admin routes answer 401 to anonymous callers and 403 to member sessions and personal keys. Member responses are built from allowlisted fields. (INV-09, INV-10, INV-11)
7. **Every configuration write carries a revision and leaves exactly one audit record.** Extensions may only narrow access. (INV-15, INV-16, INV-18)
8. **One rule, one implementation.** Before fixing a bug, grep for its siblings and fix them in the same change, with a test that fails when the fix is reverted. (INV-13)
9. **The frontend displays what the backend decided.** Interpolation is escaped by default, English and Chinese key sets match, forms stay within the configuration budget. (INV-14, INV-19)
10. **Never weaken the gate.** No `t.Skip`, no deleted or loosened assertion, no edit to `Makefile`, CI or rule files unless the approved scope names them.
11. **Stay inside the approved scope.** Respect file allowlists. Adding a Go module requires explicit approval and review under the **4-Gate Go Dependency Policy** (1. **Deep Module Ratio**: hides complex, battle-tested standard machinery behind a narrow API instead of reinventing protocols/parsers; 2. **`CGO_ENABLED=0` Purity**: cross-compiles cleanly on Linux/macOS/Windows `amd64`/`arm64`; 3. **Choke-Point Compliance** (`INV-07`, `INV-12`, `INV-17`): accepts injected `*http.Client`/`http.RoundTripper`, never probes ambient host creds/IMDS or `http.DefaultClient`, never logs secrets/payloads; 4. **License & Supply-Chain Hygiene** (`INV-20`): permissive Apache-2.0-compatible license, no AGPL/GPL, bounded transitive tree). npm dependencies are allowed only in `web/`, pinned to exact versions in `package.json` and `package-lock.json`; a new one needs its reason in the PR and the maintainer's approval. Push, open a PR, merge, tag or call a paid provider only when authorized for that action. Note unrelated problems in your report; do not fix them.
12. **Clean room.** New API is AGPL: borrow its design, never copy or line-by-line adapt its code, tests or comments. Nothing committed here names internal systems, people or private paths. (INV-20)

## Routing table: read before you touch

| You touch | Read first |
| --- | --- |
| Any `.go` file in `internal/gateway` | `internal/gateway/AGENTS.md` |
| Failover, retry, candidates, the attempt loop, health | `internal/gateway/AGENTS.md`, INV-01 to INV-06, `.agents/rules/protocol.md` |
| `internal/model`, any wire protocol, SSE, translation | `internal/model/AGENTS.md`, `.agents/rules/protocol.md` |
| `internal/pricing`, `internal/meter`, usage structs, quota, budget, ledger rows | `.agents/rules/billing.md` |
| `internal/auth`, `internal/access`, `internal/seal`, secrets, proxies, any `http.Client`, any `/admin/api` or `/portal/api` handler, any error writer, `internal/mcp`, `internal/category`, `internal/catalog`, `deploy/` | `.agents/rules/security.md` |
| `web/`, portal delivery or any user-visible text | `web/AGENTS.md`, `.agents/rules/frontend.md`, `PRODUCT.md`, `DESIGN.md` |
| Moving code between files or packages | `.agents/rules/refactor.md` |
| `Makefile`, `.github/`, rule files | Only when explicitly in scope. Identify the authority and the changed rules in the PR |

## When a decision is needed

Stop the affected work if it would exceed the approved scope, change the expected behavior of an unrelated test, introduce an unapproved dependency, expose sensitive data, or weaken a guard. Report the specific conflict, the smallest safe next step and the evidence. Never include a secret in a failure report. Work on independent, authorized items can continue.

Stop and report in these cases too. Do not guess past them.

- The gate or a guard test is red before your first edit.
- The same check has failed twice and you have no new evidence.
- You find a real secret in the repository or in test output.
- The brief contradicts itself, an invariant or these rules, or a rule file disagrees with its guard test.

A report states what you tried, the exact failing output, the commit you are on and the question that blocks you.

## Commits and pull requests

- Keep a change reviewable by user outcome. Split unrelated work and isolate mechanical moves. Regenerated pages belong with their sources. Use Conventional Commits in English.
- A commit that changes logic stays under about 400 changed lines. A move-only commit has no line limit but contains nothing except the move (see `.agents/rules/refactor.md`). A pull request has no size limit for now: the maintainer paused it on 2026-12-27 for a period of fast iteration.
- Use the [PR template](.github/pull_request_template.md). List the actual commands, results, skipped checks and changed assumptions once in the PR. Link the issue, describe the counterexample and note any explicitly authorized rule changes. There is no changelog: the pull request title becomes the release note, and upgrade steps that an operator must take go into the [upgrade guide](docs/guide/upgrade-and-backup.md#steps-for-each-release).
- Follow the [visual evidence requirements](.agents/rules/frontend.md) for the console, portal delivery and site visuals. Never commit PR screenshots to the product branch.
- **No pull request is merged with fewer than two rounds of adversarial review.** Each round reviews one commit and names it. The rounds may read different revisions. The last round reads the commit that will be merged, so a commit pushed after it needs a new round first, except the merge of `main` described below. A reviewer is a different model from the author and leaves the branch under review untouched. For a fix, somebody watches its regression test fail with the fix reverted: the reviewer does this in a scratch copy, or checks the recorded output of that run. For access, cost, storage or protocol changes the reviewer also checks the applicable invariants. The author cannot approve their own work. A green gate does not replace a round.
- **What blocks a merge.** A finding blocks when the branch introduced it and it breaks an invariant, a statement the change makes in the documentation, or behavior that a user or a caller can observe. A fault that `main` already has is recorded as an issue and does not block. A round says for each finding which of the two it is.
- **A merge of `main` after the last round** needs no new round when it conflicted only in generated pages and CI is green on the merge commit. The two-round minimum stays.

## Roles

The person responsible for design decides scope and acceptance. Implementation follows the agreed behavior. Review checks the resulting diff against that behavior. Record unresolved trade-offs for the maintainer. A documentation change or issue does not itself authorize changes to runtime behavior, publishing or merging.

## Design work

Any change to what a user sees follows the impeccable flow (shape, implement, detect on the running page, screenshot matrix + Before/After PR visual comparison, sign-off) described in [.agents/rules/frontend.md](.agents/rules/frontend.md).

## Tool loading

Agent tools load nested instructions differently. Open the files in the routing table and any additional reading named in the brief.

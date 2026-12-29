# Contributing to Portico

Start with [who runs Portico](PRODUCT.md) and the [current release checks](docs/roadmap.md). A report about where a first-time administrator got stuck is useful even if you do not write Go.

## Ways to help right now

| You have | Do this | Where |
|---|---|---|
| 5 minutes | Describe how you give a colleague or agent access and check what it costs | [Use case issue](https://github.com/caoergou/portico/issues/new?template=use-case.yml) |
| 15 minutes | Try the [local demo](README.md#try-portico) and share the first step where you needed help | [Design feedback issue](https://github.com/caoergou/portico/issues/new?template=design-feedback.yml) |
| 30 minutes | Write a plugin manifest for a model or search vendor you use | Pull request to [`plugins/`](plugins/) |
| An idea | Start a conversation before it becomes a proposal | [Discussions](https://github.com/caoergou/portico/discussions) |

Use synthetic examples. Leave out prompts, credentials and internal addresses. Report [security concerns privately](SECURITY.md).

Issues labeled [`good first issue`](https://github.com/caoergou/portico/labels/good%20first%20issue) are small and self-contained.

## Writing a plugin manifest

For an integration, describe the workflow it unlocks and check whether the [manifest format](docs/plugin-manifest.md) can express it. Mark experimental capabilities clearly. Validate the request path before claiming a provider works.

1. Copy one of the files in [`plugins/`](plugins/) to `plugins/<kind>/<vendor>.yaml`.
2. Fill it in from the vendor's **public** documentation. Put links to the endpoint and pricing pages in the comment at the top, along with the date you read them.
3. If the format cannot express something about this vendor, that is the most useful thing you can report. Write it in the pull request description.
4. Never include real keys, tokens or internal URLs.

## Proposing a design change

Small changes can go straight to a pull request against `docs/`. For anything that changes a concept, a hook or the manifest format:

1. Open a design feedback issue describing the problem first. Leave the solution for later.
2. Once there is rough agreement, send a pull request that updates the affected docs.
3. Note in the pull request what you considered and rejected.

## Code

### Build and run

You need the Go version and toolchain declared in [go.mod](go.mod) and Node.js 22.12 or newer with npm. Node builds the web console in `web/` and runs the portal tests. Without Node, `go build` still works and the binary serves a page that asks you to run `make web`.

| Command | What it does |
|---|---|
| `make web` | Installs the pinned npm packages and builds the web console into `internal/gateway/webui/dist`. Run it before `make build` |
| `make build` | Builds `bin/portico-server` and `bin/portico` |
| `make run` | Builds, then starts the gateway with the demo config and a mock MCP server |
| `make check-fast` | The same list as `make check` without the race detector. Run it for application and tooling changes |
| `make check` | The full gate: formatting, the web console build, lint, type check and tests, vet, race tests, the portal tests, demo config validation |

### The gate

For documentation, check both languages, links, examples and `git diff --check`. If the published site changes, run `python3 -m pip install -r scripts/requirements-site.txt` and `make site`, and include the regenerated pages. `make check-site` tells you whether the pages match their sources, and CI runs it. Check the narrow and wide layouts. See [visual evidence](.agents/rules/frontend.md) for the PR comparison. A maintainer can help publish screenshots if you work from a fork.

For application or tooling changes, follow [the verification rules](AGENTS.md#the-gate). Report the baseline, results and skipped coverage. Keep failures reproducible. The CI run of your pull request is the full merge check.

See the [repository map](AGENTS.md#map) for package responsibilities and [How to add a language](docs/adding-a-language.md) for localization.

### Opening a pull request

1. For anything larger than a small fix, open an issue first so the approach is agreed before the code.
2. Work on a branch. Keep one pull request to one purpose; moving code and changing behavior go in separate commits.
3. Write commit titles as [Conventional Commits](https://www.conventionalcommits.org/) in English, for example `fix(gateway): keep usage from failed responses`. There is no changelog. The title of the pull request becomes the release note, so write it for the person who upgrades.
4. A fix comes with a test that fails without it.
5. Fill in the pull request template. The Verification section lists the commands you actually ran and what they printed; checks you did not run go under "Not run".
6. Do not add a Go module or an npm package without discussing it in an issue first.
7. Update the affected guides in both languages. Update both READMEs when a public promise, a first step or a limitation changes. Keep proposed behavior in the issue and roadmap until readers can try it. When an operator has to do something to upgrade, add the step to the [upgrade guide](docs/guide/upgrade-and-backup.md#steps-for-each-release).

### Updating the bundled model catalog

The server binary carries a snapshot of [models.dev](https://models.dev), `internal/catalog/models_dev_snapshot.json`. The [`catalog-sync`](.github/workflows/catalog-sync.yml) workflow compares it with models.dev every Tuesday. When the data differs, the workflow pushes the new snapshot to the branch `bot/catalog-snapshot` and describes the changes in the issue "Update the bundled models.dev snapshot". The rest is up to a maintainer:

1. **Read the changed prices in the issue.** Portico charges with these prices, and anybody can propose a change to models.dev. Compare a surprising price with the provider's own page.
2. **Open a pull request** with the link in the issue, and write `Closes #` with the number of the issue in it. The gate and the review rounds apply as for any pull request.
3. **Correct the tests that the new data contradicts.** Some tests in `internal/catalog` and `internal/gateway` state prices, dates and models of the snapshot. Check the new value at its source, then push the correction to the same branch.

- **To start a run by hand**, run `gh workflow run catalog-sync.yml`, or use **Actions** → **catalog-sync** → **Run workflow**. A run without a change says so and closes the issue.
- **Without an open pull request, each run replaces the branch** with `main` and one commit. Open the pull request before you add a commit, or the next run removes it.
- **With an open pull request, no run touches the branch.** A push would replace commits that were reviewed and corrections that you added. The run leaves a comment in the issue. After the merge, the next run proposes what is left.
- **The workflow opens no pull request itself.** The settings of this repository do not let it, and the gate of such a pull request would wait until somebody with write access [approves its runs](https://docs.github.com/en/actions/concepts/security/github_token).
- **A failed run changes nothing** when models.dev does not answer or the generator refuses its data. When GitHub fails between the branch and the issue, the next run repairs the issue.
- **GitHub turns off the schedule** after 60 days without activity in the repository. [Enable the workflow again](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/disable-and-enable-workflows#enabling-a-workflow) under **Actions**.

An announced price that reaches its date is not a change: the snapshot has it with its date, and the server applies it on that day. For the summary without a size limit, run this in a checkout:

```bash
git fetch origin main bot/catalog-snapshot
git show origin/main:internal/catalog/models_dev_snapshot.json > /tmp/old.json
git show origin/bot/catalog-snapshot:internal/catalog/models_dev_snapshot.json > /tmp/new.json
python3 scripts/catalog_snapshot_diff.py /tmp/old.json /tmp/new.json --full /tmp/changes.md
```

### What every change must respect

[`docs/invariants.md`](docs/invariants.md) lists twenty rules with the tests that guard them: for example, a request that an upstream may have accepted is never replayed, unknown usage or price is never recorded as zero, and secrets never reach logs or responses. A pull request names the invariants it touches.

Portico is licensed under Apache-2.0. Some gateways it is compared with are AGPL or GPL. Learn from their design, but do not copy or adapt their code, tests or comments.

### If you contribute with a coding agent

Start with one outcome from [the roadmap](docs/roadmap.md) or an issue describing a concrete problem. Include the role, current behavior, an example that should work and one that should fail safely. A public issue is sufficient context. You are responsible for changes made with a coding agent. Have it read the following files in order.

1. [`AGENTS.md`](AGENTS.md): the map, the red lines, the routing table and when to stop.
2. [`LESSONS.md`](LESSONS.md): mistakes already made here.
3. [`docs/invariants.md`](docs/invariants.md).
4. The topic rules under [`.agents/rules/`](.agents/rules/) and the `AGENTS.md` inside the package it will change, as the routing table directs.

## Language

English is the working language for issues and pull requests so everyone can follow. Chinese is welcome too; someone will help translate.

## Conduct

Be kind and assume good faith. See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).

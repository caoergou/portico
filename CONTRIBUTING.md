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

The server binary carries a snapshot of [models.dev](https://models.dev), `internal/catalog/models_dev_snapshot.json`. Every Tuesday the [`catalog-sync`](.github/workflows/catalog-sync.yml) workflow compares it with models.dev. When they differ, the workflow puts the new snapshot on the branch `bot/catalog-snapshot` and describes the changes in the issue "Update the bundled models.dev snapshot". You take over from there:

1. **Check the prices in the issue.** Portico charges with them, and anybody can propose a change to models.dev. Compare a surprising price with the provider's own page. The issue lists the changed prices that fit and says how many it leaves out. To print every change, run this in a clone of this repository:

   ```bash
   bash scripts/catalog_sync.sh report
   ```

2. **If models.dev has a wrong price, do not merge.** [Report it to models.dev](https://github.com/anomalyco/models.dev/issues) and wait. Close the pull request if you opened one; step 5 says when to delete the branch. Do not edit the snapshot by hand. The next run proposes the data of its day, so check that price again.
3. **Open the pull request** with the link in the issue. Two rounds of review apply, as for any pull request. Fill in the template like this:
   - Title: `chore(catalog): update the models.dev snapshot to <date>`. First line: `Closes #` with the number of the issue.
   - What changed for the user: the date of the new snapshot, and how many prices, models and providers changed. The issue has the numbers.
   - Invariants touched: `none`, only data changes. Card type: behavior.
   - Verification: the CI run, and how you checked the prices.
   - Counter-examples: one row for each test that you corrected, or `N/A` when there is none.
   - Visual Evidence and Design check: `N/A — no frontend or site visual changes`. Docs synced: not needed, only data changes.
4. **When the gate fails, correct the test.** Some tests in `internal/catalog` and `internal/gateway` state prices, dates and models of the snapshot. Check the new value at its source first. These commands get the branch and send your correction. The second one also replaces an old local branch of the same name:

   ```bash
   git fetch origin +refs/heads/bot/catalog-snapshot:refs/remotes/origin/bot/catalog-snapshot
   git switch --no-track -C bot/catalog-snapshot refs/remotes/origin/bot/catalog-snapshot
   # correct the test and commit it, then:
   git push origin HEAD:refs/heads/bot/catalog-snapshot
   ```

   You can push without a risk: no run replaces a branch that ends with somebody else's commit.
5. **Squash and merge.** `Closes #` closes the issue. This repository is set to delete the branch after a merge, so there is nothing to clean up. If you pushed to the branch and then close the pull request without a merge, delete the branch yourself. Otherwise the next runs leave it alone and propose nothing new.

What a run does:

- **It replaces the branch** only when the branch ends with the workflow's own commit and the run finds no open pull request from it. When there is no branch, it makes one. Otherwise it leaves the branch and writes in the issue why, and what to do. When there is no open issue, it opens one for that; name it after `Closes #` as well.
- **It closes the issue** when the snapshot on `main` already has the current data.
- **It fails and changes nothing** when models.dev does not answer or the generator refuses its data. When it fails after the push, the branch is new and the issue is not; start another run.
- **It opens no pull request.** The settings of this repository do not let it, and the gate of such a pull request would wait until somebody with write access [approves its runs](https://docs.github.com/en/actions/concepts/security/github_token).

To start a run by hand, use `gh workflow run catalog-sync.yml`, or **Actions** → **catalog-sync** → **Run workflow**. GitHub turns the schedule off after 60 days without activity in the repository. [Enable the workflow again](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/disable-and-enable-workflows#enabling-a-workflow) under **Actions**.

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

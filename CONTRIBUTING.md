# Contributing to Tollarch

Start with [who runs Tollarch](PRODUCT.md) and the [current release checks](docs/roadmap.md). A report about where a first-time administrator got stuck is useful even if you do not write Go.

## Ways to help right now

| You have | Do this | Where |
|---|---|---|
| 5 minutes | Describe how you give a colleague or agent access and check what it costs | [Use case issue](https://github.com/caoergou/tollarch/issues/new?template=use-case.yml) |
| 15 minutes | Try the [local demo](README.md#try-tollarch) and share the first step where you needed help | [Design feedback issue](https://github.com/caoergou/tollarch/issues/new?template=design-feedback.yml) |
| 30 minutes | Write a plugin manifest for a model or search vendor you use | Pull request to [`plugins/`](plugins/) |
| An idea | Start a conversation before it becomes a proposal | [Discussions](https://github.com/caoergou/tollarch/discussions) |

Use synthetic examples. Leave out prompts, credentials and internal addresses. Report [security concerns privately](SECURITY.md).

Issues labeled [`good first issue`](https://github.com/caoergou/tollarch/labels/good%20first%20issue) are small and self-contained.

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
| `make build` | Builds `bin/tollarch-server` and `bin/tollarch` |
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

The server binary carries a snapshot of [models.dev](https://models.dev), `internal/catalog/models_dev_snapshot.json`. Tollarch uses it as [one source of prices](docs/guide/limits-and-billing.md#where-a-price-comes-from). It has the data of the day it was made. What models.dev changes or announces later is not in it until a maintainer updates it. A price that the snapshot already has for a later date takes effect on that date without an update.

The workflow [`catalog-sync`](.github/workflows/catalog-sync.yml) is scheduled for every Tuesday. It makes a new snapshot from models.dev and compares it with the one on `main`. When they differ, the issue "Update the bundled models.dev snapshot" gets the list of changes and the steps below.

You need write access, a clone of this repository without uncommitted changes, Python 3 and the [GitHub CLI](https://cli.github.com). Step 4 also needs `make`, `jq` and the Go version under [Build and run](#build-and-run).

Until step 3 sends your branch to GitHub, your changes are in your clone only. When a command of step 2 or 3 fails, find the cause and start again from step 2.

1. **Check the changed prices in the issue.** models.dev takes proposals from the public. Compare a surprising price with the price page of the provider. For Anthropic, check the one-hour cache write rate separately. The snapshot lists the default rate. The [one-hour rule](internal/catalog/catalog_overlays.json) is outside this comparison. If models.dev is wrong, stop here: [report it there](https://github.com/anomalyco/models.dev/issues), leave the issue open and do not edit the snapshot by hand. Start again when models.dev has the right price. The issue says how much its list leaves out. The run printed the complete list into its log, and the issue links to it. GitHub's default is to keep logs [for 90 days](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/enabling-features-for-your-repository/managing-github-actions-settings-for-a-repository#configuring-the-retention-period-for-github-actions-artifacts-and-logs-in-your-repository). When the log is gone, start another run.
2. **Make the new snapshot.** In the clone, run:

   ```bash
   git fetch origin main &&
   git switch --no-track -c "catalog-snapshot-$(date -u +%F)" FETCH_HEAD &&
   python3 scripts/gen_catalog_snapshot.py &&
   git show HEAD:internal/catalog/models_dev_snapshot.json |
   python3 scripts/catalog_snapshot_diff.py /dev/stdin internal/catalog/models_dev_snapshot.json --full /dev/stdout
   ```

   This reads models.dev again, so your list can differ from the one in the issue. Go by your list: it compares your snapshot with the `main` that your branch starts from. Check the prices in it that are not in the issue. For a second try on the same day, give the branch another name: the commands stop when it is taken.

   **If the last line is `changed=false`, stop here.** The list then says `No differences.` The snapshot is identical or differs only in the day or digests. Do not commit it or go on to step 3. The new branch stays local, with no new commit. The snapshot file may be unchanged.

3. **Commit the snapshot and open the pull request:**

   ```bash
   git commit -m "chore(catalog): update the models.dev snapshot to $(date -u +%F)" -- internal/catalog/models_dev_snapshot.json &&
   git push -u origin HEAD &&
   gh pr create --web
   ```

   The last command opens a form in the browser. Fill it in like this:
   - Title: the subject of the commit. First line: `Closes #` with the number of the issue.
   - What changed for the user: the date of the new snapshot, and how many prices, models and providers changed. Your list starts with these numbers.
   - Invariants touched: `none`, only data changes. Card type: behavior.
   - Verification: give the final commit, the link to its CI run, the commands and their results, any skipped checks, and how you checked the prices.
   - Counter-examples: one row for each test that you corrected, or `N/A` when there is none.
   - Visual Evidence and Design check: `N/A — no frontend or site visual changes`. Docs synced: not needed, only data changes.
4. **If the gate fails in a test that states a price,** check the new price on the price page of the provider, and correct the test. Then run the tests of the gate on your machine, commit and send the correction:

   ```bash
   make check-tests &&
   git commit -a -m "test(catalog): follow the new published prices" &&
   git push
   ```

5. **Squash and merge** only when `check-main` passes on the final commit and [two rounds of review](AGENTS.md#commits-and-pull-requests) have passed. `Closes #` tells GitHub to close the issue with the merge.

To compare again before Tuesday, start a run under **Actions** → **catalog-sync** → **Run workflow**, or with `gh workflow run catalog-sync.yml`. This is what a run sends to GitHub:

| The new snapshot and the one on `main` | Is the issue open? | What the run writes |
|---|---|---|
| Different | Yes | Replaces the text of the issue with the current list |
| Different | No | Opens the issue |
| Same | Yes | Replaces the text with "There is nothing to update" and closes the issue, in one request |
| Same | No | Nothing |

- **"Different" means any difference in the data** but the day and the digests of a snapshot. Values are compared as they are written, so `1` and `1.0` differ, and so do `1e2` and `100`, or `null` and a missing key. An announced price that has reached its date is a difference, too, even when models.dev has not changed.
- **The issue** is the open one with that title that `github-actions[bot]` wrote. When there are several, a run takes the one with the lowest number.
- **A run sends at most one write, as the last command of its last step.** A run that fails before that has not changed the issue: when models.dev does not answer, when the generator refuses the data, or when the snapshots cannot be compared or the issues cannot be read. When the write gets an error or no answer, the run fails, too, but GitHub may have taken the write. The next run compares again and does what the table says then.
- **The token of a run may only read the code and write issues.** So a run commits nothing and leaves the pull request to a maintainer. The step that reads models.dev does not get the token.

GitHub's documentation says that it turns off the schedule of a public repository [after 60 days without activity](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule). [Enable the workflow again](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/disable-and-enable-workflows#enabling-a-workflow) under **Actions**.

### What every change must respect

[`docs/invariants.md`](docs/invariants.md) lists twenty rules with the tests that guard them: for example, a request that an upstream may have accepted is never replayed, unknown usage or price is never recorded as zero, and secrets never reach logs or responses. A pull request names the invariants it touches.

Tollarch is licensed under Apache-2.0. Some gateways it is compared with are AGPL or GPL. Learn from their design, but do not copy or adapt their code, tests or comments.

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

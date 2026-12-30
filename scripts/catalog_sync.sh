#!/usr/bin/env bash
# Say in one issue whether the bundled models.dev snapshot needs an update. These are
# the two steps of .github/workflows/catalog-sync.yml, in a checkout of main:
#
#   scripts/catalog_sync.sh build <folder>   compare main with models.dev, write the text
#   scripts/catalog_sync.sh issue <folder>   put the text into the issue
#
# "build" makes a new snapshot from models.dev and compares it with the one on main.
# "issue" sends at most one write to GitHub, as its last command. CONTRIBUTING.md,
# "Updating the bundled model catalog", has the table and the part of the maintainer.
#
# "build" reads data from models.dev and gets no token. "issue" gets the token and
# hands the text of "build" to gh. Neither of them commits or sends anything to a branch.
set -euo pipefail

snapshot=internal/catalog/models_dev_snapshot.json
title="Update the bundled models.dev snapshot"
bot="github-actions[bot]"
repo=${GITHUB_REPOSITORY:?}
site=${GITHUB_SERVER_URL:?}/$repo

# The log shows names from models.dev, and the runner obeys a line that starts
# with "::". One stream, so that nothing comes before the line that stops this.
no_commands_in_the_log() {
  exec 2>&1
  local token
  token=$(openssl rand -hex 16)
  echo "::stop-commands::$token"
  # shellcheck disable=SC2064
  trap "echo '::$token::'" EXIT
}

day() { python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["captured_at"])' "$1"; }

# The issue has the commands of CONTRIBUTING.md. This prints one block of that section,
# by its number.
commands() {
  awk -v wanted="$1" '
    /^### / { here = ($0 == "### Updating the bundled model catalog") }
    here && /^ *```bash$/ { block++ }
    here && block == wanted { print }
    here && block == wanted && /^ *```$/ { found = 1; exit }
    END { exit !found }' CONTRIBUTING.md
}

build() {
  no_commands_in_the_log
  mkdir -p "$work"
  rm -f -- "${work:?}/result"
  python3 scripts/gen_catalog_snapshot.py --output "$work/snapshot.json"
  python3 scripts/catalog_snapshot_diff.py "$snapshot" "$work/snapshot.json" --summary "$work/summary.md" --full "$work/full.md" >"$work/result.new"
  cat "$work/full.md" "$work/result.new"

  commit=$(git rev-parse --short HEAD)
  ours=$(day "$snapshot")
  theirs=$(day "$work/snapshot.json")
  run=$site/actions/runs/${GITHUB_RUN_ID:?}
  guide=$site/blob/main/CONTRIBUTING.md#updating-the-bundled-model-catalog
  case $(cat "$work/result.new") in
    changed=true)
      make_snapshot=$(commands 1)
      open_pull_request=$(commands 2)
      correct_a_test=$(commands 3)
      differs >"$work/text.md"
      cat "$work/summary.md" >>"$work/text.md"
      ;;
    changed=false) up_to_date >"$work/text.md" ;;
    *) echo "unexpected result of the comparison"; return 1 ;;
  esac
  mv "$work/result.new" "$work/result"
}

# The two texts of the issue. "build" sets their variables.

differs() {
  cat <<END
**The bundled models.dev snapshot needs an update: a new one has other data.** The server binary carries a snapshot of [models.dev](https://models.dev). Tollarch uses it as [one source of prices]($site/blob/main/docs/guide/limits-and-billing.md#where-a-price-comes-from). The one on \`main\` has the data of the day it was made, $ours. What models.dev changed or announced later is not in it. A price that it already has for a later date takes effect on that date without an update.

The workflow \`catalog-sync\` wrote this issue. It is scheduled for every Tuesday. It does not open a pull request, because its token may only read the code and write issues.

**How to update.** You need write access, a clone of this repository without uncommitted changes, Python 3 and the [GitHub CLI](https://cli.github.com). Step 4 also needs \`make\`, \`jq\` and the Go version under [Build and run]($site/blob/main/CONTRIBUTING.md#build-and-run).

Until step 3 sends your branch to GitHub, your changes are in your clone only. When a command of step 2 or 3 fails, find the cause and start again from step 2.

1. **Check the changed prices in the list at the end.** models.dev takes proposals from the public. Compare a surprising price with the price page of the provider. For Anthropic, check the one-hour cache write rate separately. The snapshot lists the default rate. The [one-hour rule]($site/blob/main/internal/catalog/catalog_overlays.json) is outside this comparison. If models.dev is wrong, stop here: [report it there](https://github.com/anomalyco/models.dev/issues) and leave this issue open. Start again when models.dev has the right price.
2. **Make the new snapshot.** In the clone, run:

$make_snapshot

   This reads models.dev again, so your list can differ from the one in this issue. Go by your list: it compares your snapshot with the \`main\` that your branch starts from. Check the prices in it that are not in this issue. For a second try on the same day, give the branch another name: the commands stop when it is taken.

   **If the last line is \`changed=false\`, stop here.** The list then says \`No differences.\` The snapshot is identical or differs only in the day or digests. Do not commit it or go on to step 3. The new branch stays local, with no new commit. The snapshot file may be unchanged.
3. **Commit the snapshot and open the pull request:**

$open_pull_request

   The last command opens a form in the browser. Write \`Closes #\` with the number of this issue into the description. [How to fill in the rest]($guide).
4. **If the gate fails in a test that states a price,** check the new price on the price page of the provider, and correct the test. Then run the tests of the gate on your machine, commit and send the correction:

$correct_a_test

5. **Squash and merge** only when \`check-main\` passes on the final commit and [two rounds of review]($site/blob/main/AGENTS.md#commits-and-pull-requests) have passed. \`Closes #\` tells GitHub to close this issue with the merge.

A later run that finds a difference replaces this text with its own list. One that finds none closes this issue. To start a run now, open [**Actions** → **catalog-sync**]($site/actions/workflows/catalog-sync.yml) and press **Run workflow**.

**What differs.** This compares the snapshot on \`main\` at commit [\`$commit\`]($site/commit/$commit), made on $ours, with a new one made from models.dev on $theirs. The list is cut to fit into an issue and says how much it leaves out. The run printed the complete list into [its log]($run).

END
}

up_to_date() {
  cat <<END
**There is nothing to update.** The snapshot on \`main\` at commit [\`$commit\`]($site/commit/$commit), made on $ours, has the same data as a new one made from models.dev on $theirs.

The workflow \`catalog-sync\` wrote this text and closed the issue with it. It is scheduled for every Tuesday. A run that finds a difference opens a new issue. [How this works]($guide) · [The log of the run]($run)
END
}

# The issue of earlier runs. Anybody can open one with the same title, so the author decides.
find_issue() {
  gh api --paginate "repos/$repo/issues?state=open&per_page=100" \
    --jq ".[] | select(.title == \"$title\" and .user.login == \"$bot\" and .pull_request == null) | .number" | sort -n | sed -n 1p
}

# A line for the log, before the write. None follows the write, so a log that fails
# after it does not change the exit code.
say() { echo "$*" || true; }

# The write is the last command. When it gets an error or no answer, the run fails, but
# GitHub may have taken it. The next run compares again.
write_issue() {
  local result issue text=$work/text.md
  result=$(cat "$work/result")
  issue=$(find_issue)
  case $result/${issue:-none} in
    changed=true/none)
      say "The new snapshot differs from the one on main. Opening an issue."
      gh api "repos/$repo/issues" -f title="$title" -F body=@"$text" --silent
      ;;
    changed=true/*)
      say "The new snapshot differs from the one on main. Writing the list into issue #$issue."
      gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" --silent
      ;;
    changed=false/none) say "The new snapshot has the data of the one on main, and no issue is open. Nothing to write." ;;
    changed=false/*)
      say "The new snapshot has the data of the one on main. Closing issue #$issue."
      # The text and the state in one request.
      gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" -f state=closed -f state_reason=completed --silent
      ;;
    *) echo "unexpected result of the comparison" >&2; return 1 ;;
  esac
}

work=${2-}
case ${1-}${work:+ in a folder} in
  "build in a folder") build ;;
  "issue in a folder") write_issue ;;
  *) sed -n '2,6s/^# \{0,1\}//p' "$0" >&2; exit 64 ;;
esac

#!/usr/bin/env bash
# Say in one issue whether the bundled models.dev snapshot needs an update. These are
# the two steps of .github/workflows/catalog-sync.yml, in a checkout of main:
#
#   scripts/catalog_sync.sh build <folder>   compare main with models.dev, write the text
#   scripts/catalog_sync.sh issue <folder>   put the text into the issue
#
# What a run does follows from main, models.dev and the open issue alone, and it is at
# most one write, the last thing in the run. CONTRIBUTING.md, "Updating the bundled
# model catalog", has the table and the part of the maintainer.
#
# "build" reads data from models.dev and has no token. "issue" has the token and only
# hands the files of "build" to gh. Neither changes the repository.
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

# The commands for the maintainer are in CONTRIBUTING.md and only there. This prints
# one block of that section, by its number.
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
**The bundled prices and models are out of date: models.dev has other data now.** The server binary carries a snapshot of [models.dev](https://models.dev), and Portico charges with the prices in it. They stay as they are until a maintainer updates the snapshot.

The workflow \`catalog-sync\` wrote this issue. It runs every Tuesday. It does not open a pull request itself, because the settings of this repository do not let a workflow do that.

**How to update.** You need write access, a clone of this repository without uncommitted changes, Python 3 and the [GitHub CLI](https://cli.github.com).

1. **Check the changed prices in the list at the end.** Anybody can propose a change to models.dev. Compare a surprising price with the price page of the provider. If models.dev is wrong, stop here: [report it there](https://github.com/anomalyco/models.dev/issues) and leave this issue open. Go on when the wrong price is no longer in the list.
2. **Make the new snapshot.** In the clone, run:

$make_snapshot

   This reads models.dev again, so your snapshot can be newer than the list in this issue. The last command prints the list for your snapshot. That one counts, because it is what your pull request changes. Check the prices that are new in it.
3. **Commit the snapshot and open the pull request:**

$open_pull_request

   The last command opens a form in the browser. Write \`Closes #\` with the number of this issue into the description. [How to fill in the rest]($guide).
4. **If the gate fails in a test that states a price,** check the new price on the price page of the provider, and correct the test. Then run the tests of the gate on your machine, commit and send the correction:

$correct_a_test

5. **Squash and merge** after [two rounds of review]($site/blob/main/AGENTS.md#commits-and-pull-requests). The merge closes this issue.

Until then, each run replaces this text with the current list. A run closes the issue when models.dev and \`main\` have the same data. To start a run now, open [**Actions** → **catalog-sync**]($site/actions/workflows/catalog-sync.yml) and press **Run workflow**.

**What differs.** This compares the snapshot on \`main\` at commit [\`$commit\`]($site/commit/$commit), made on $ours, with models.dev on $theirs. The list is cut to the size of an issue and says how much it leaves out. [The log of the run]($run) has every change.

END
}

up_to_date() {
  cat <<END
**There is nothing to update.** The snapshot on \`main\` at commit [\`$commit\`]($site/commit/$commit), made on $ours, has the same data as models.dev on $theirs.

The workflow \`catalog-sync\` wrote this and closed the issue. It compares the two every Tuesday, and opens a new issue when they differ. [How this works]($guide) · [The log of the run]($run)
END
}

# The issue of earlier runs. Anybody can open one with the same title, so the author decides.
find_issue() {
  gh api --paginate "repos/$repo/issues?state=open&per_page=100" \
    --jq ".[] | select(.title == \"$title\" and .user.login == \"$bot\" and .pull_request == null) | .number" | sort -n | sed -n 1p
}

write_issue() {
  local result issue text=$work/text.md
  result=$(cat "$work/result")
  issue=$(find_issue)
  case $result/${issue:-none} in
    changed=true/none)
      gh api "repos/$repo/issues" -f title="$title" -F body=@"$text" --silent
      echo "models.dev differs from main. Opened an issue."
      ;;
    changed=true/*)
      gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" --silent
      echo "models.dev differs from main. Wrote the list into issue #$issue."
      ;;
    changed=false/none) echo "main has the data of models.dev, and no issue is open. Nothing to write." ;;
    changed=false/*)
      # One request, so that the issue never says one thing and is in the other state.
      gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" -f state=closed -f state_reason=completed --silent
      echo "main has the data of models.dev. Closed issue #$issue."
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

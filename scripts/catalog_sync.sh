#!/usr/bin/env bash
# Propose an update of the bundled models.dev snapshot. Run by
# .github/workflows/catalog-sync.yml in a checkout of main:
#
#   scripts/catalog_sync.sh build <folder>    make the new snapshot and its summary
#   scripts/catalog_sync.sh publish <folder>  update the branch and the issue
#
# The result is one branch and one issue, never a pull request. The settings of
# the repository do not let a workflow open one, and the gate of such a pull
# request would wait until somebody with write access approves its runs:
# https://docs.github.com/en/actions/concepts/security/github_token
# CONTRIBUTING.md, "Updating the bundled model catalog", is the maintainer's side.
set -euo pipefail

snapshot=internal/catalog/models_dev_snapshot.json
branch=bot/catalog-snapshot
title="Update the bundled models.dev snapshot"
bot="github-actions[bot]"
repo=${GITHUB_REPOSITORY:?}
site=${GITHUB_SERVER_URL:?}/$repo
run="$site/actions/runs/${GITHUB_RUN_ID:?}"

build() {
  # The log shows names from models.dev, and the runner obeys a line that starts
  # with "::". One stream, so that nothing comes before the line that stops this.
  exec 2>&1
  local token
  token=$(openssl rand -hex 16)
  echo "::stop-commands::$token"
  # shellcheck disable=SC2064
  trap "echo '::$token::'" EXIT
  mkdir -p "$work"
  rm -f -- "$work/result"
  python3 scripts/gen_catalog_snapshot.py --output "$work/snapshot.json"
  python3 scripts/catalog_snapshot_diff.py "$snapshot" "$work/snapshot.json" --summary "$work/summary.md" \
    --full "$work/full.md" --full-at "The log of [the run]($run) has all of them." >"$work/result.new"
  cat "$work/full.md"
  mv "$work/result.new" "$work/result"
}

# The issue of earlier runs. Anybody can open one with the same title, so the author decides.
find_issue() {
  gh api --paginate "repos/$repo/issues?state=open&per_page=100" \
    --jq ".[] | select(.title == \"$title\" and .user.login == \"$bot\" and .pull_request == null) | .number" | sort -n | sed -n 1p
}

# An open pull request from the branch of this repository, not from a fork.
find_pull() {
  gh api --paginate "repos/$repo/pulls?state=open&head=${repo%%/*}:$branch&per_page=100" \
    --jq ".[] | select(.head.ref == \"$branch\" and .head.repo.full_name == \"$repo\") | .number" | sort -n | sed -n 1p
}

open_issue() { gh api "repos/$repo/issues" -f title="$title" -F body=@"$1" --jq .number; }
comment() { gh api "repos/$repo/issues/$1/comments" -F body=@"$2" --silent; }

# The text of the issue; $1 is its number, once it has one.
proposal() {
  cat <<END
[models.dev](https://models.dev) differs from the snapshot in this repository. The branch [\`$branch\`]($site/tree/$branch) has the new snapshot, as one commit on top of \`main\`.

1. Read the changed prices below. Portico charges with these prices, and anybody can propose a change to models.dev. Compare a surprising one with the provider's own price page.
2. [Open the pull request]($site/compare/main...$branch?expand=1) and write \`Closes #${1:-<the number of this issue>}\` in it.
3. Some tests state prices and models of the snapshot. When the gate fails on one, check the new value at its source, then correct the test in the same pull request.

Each run replaces the branch until a pull request is open from it. [How this works]($site/blob/main/CONTRIBUTING.md#updating-the-bundled-model-catalog) · [This run]($run)

END
  cat "$work/summary.md"
}

publish() {
  local result issue pull day text=$work/text.md
  result=$(cat "$work/result")
  # Read everything first: when GitHub does not answer, nothing has changed yet.
  issue=$(find_issue)
  pull=$(find_pull)
  case $result in
    changed=false)
      echo "The snapshot is up to date."
      if [ -n "$issue" ]; then
        echo "The snapshot on \`main\` has the current data of models.dev, so there is nothing to update.${pull:+ Pull request #$pull is still open.} [Run]($run)" >"$text"
        comment "$issue" "$text"
        gh api -X PATCH "repos/$repo/issues/$issue" -f state=closed -f state_reason=completed --silent
        echo "Closed issue #$issue."
      fi
      return
      ;;
    changed=true) ;;
    *) echo "unexpected result of the comparison: $result" >&2; return 1 ;;
  esac

  if [ -n "$pull" ]; then
    cat >"$text" <<END
models.dev differs from the snapshot on \`main\`, and this run did not update the branch \`$branch\`: pull request #$pull is open from it. A push would replace commits that were reviewed and fixes that a maintainer added.

After #$pull is merged or closed, the next run proposes what is left. [The run]($run) has the current summary.
END
    if [ -n "$issue" ]; then comment "$issue" "$text"; else issue=$(open_issue "$text"); fi
    echo "Pull request #$pull is open, so the branch stays as it is. Issue #$issue says so."
    return
  fi

  day=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["captured_at"])' "$work/snapshot.json")
  cp -- "$work/snapshot.json" "$snapshot"
  git -c user.name="$bot" -c user.email="41898282+$bot@users.noreply.github.com" \
    commit -q -m "chore(catalog): update the models.dev snapshot to $day" -- "$snapshot"
  git push -q --force origin "HEAD:refs/heads/$branch"
  if [ -z "$issue" ]; then
    proposal "" >"$text"
    issue=$(open_issue "$text")
  fi
  proposal "$issue" >"$text"
  gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" --silent
  echo "Updated the branch $branch and issue #$issue."
}

work=${2:?folder}
case $1 in
  build | publish) "$1" ;;
  *) sed -n '2,6s/^# \{0,1\}//p' "$0" >&2; exit 64 ;;
esac

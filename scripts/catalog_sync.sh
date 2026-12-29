#!/usr/bin/env bash
# Propose an update of the bundled models.dev snapshot.
#
#   scripts/catalog_sync.sh report            print every change that the branch proposes
#
# The next two are the steps of .github/workflows/catalog-sync.yml, in a checkout of main:
#
#   scripts/catalog_sync.sh build <folder>    make the new snapshot and its report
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
email="41898282+$bot@users.noreply.github.com"

report() {
  local folder
  folder=$(mktemp -d)
  # shellcheck disable=SC2064
  trap "rm -rf -- '$folder'" EXIT
  # Full names on both sides: a clone with --depth=1 follows only one branch.
  git fetch -q origin "+refs/heads/main:refs/remotes/origin/main" "+refs/heads/$branch:refs/remotes/origin/$branch"
  git show "refs/remotes/origin/main:$snapshot" >"$folder/old.json"
  git show "refs/remotes/origin/$branch:$snapshot" >"$folder/new.json"
  python3 scripts/catalog_snapshot_diff.py "$folder/old.json" "$folder/new.json" --full "$folder/full.md" >"$folder/result"
  cat "$folder/full.md"
}

# Reads models.dev, so the workflow gives this step no token.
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
  python3 scripts/catalog_snapshot_diff.py "$snapshot" "$work/snapshot.json" --summary "$work/summary.md" --full "$work/full.md" >"$work/result.new"
  cat "$work/full.md"
  mv "$work/result.new" "$work/result"
}

# git with the token of the job, for this one server and not in the arguments.
remote_git() {
  # shellcheck disable=SC2016
  GIT_TERMINAL_PROMPT=0 git -c credential.helper= \
    -c "credential.$GITHUB_SERVER_URL.helper="'!f() { if [ "$1" = get ]; then echo username=x-access-token; echo "password=$GH_TOKEN"; fi; }; f' "$@"
}

# The commit at the end of the branch on GitHub, or nothing.
remote_tip() { remote_git ls-remote origin "refs/heads/$branch" | awk -v ref="refs/heads/$branch" '$2 == ref { print $1 }'; }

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

open_issue() { gh api "repos/$repo/issues" -f title="$title" -F body=@"$text" --jq .number; }
comment() { gh api "repos/$repo/issues/$issue/comments" -F body=@"$text" --silent; }

# The text of the issue. It is written once per run, so it cannot state its own number.
proposal() {
  cat <<END
[models.dev](https://models.dev) differs from the snapshot in this repository. The branch [\`$branch\`]($site/tree/$branch) has the new snapshot, as one commit on top of \`main\`.

1. **Check the prices below.** Portico charges with them, and anybody can propose a change to models.dev. Compare a surprising price with the provider's own page. If models.dev is wrong, do not merge: [report it there](https://github.com/anomalyco/models.dev/issues) and wait. The next run proposes the data of its day.
2. **[Open the pull request]($site/compare/main...$branch?expand=1).** Write \`Closes #\` with the number of this issue in the description, so that the merge closes this issue. [What to write in the template]($guide). Two rounds of review apply, as always.
3. **When the gate fails,** a test states an old price or model. Get the branch, correct the test, then push. After your push no run replaces the branch:

   \`\`\`bash
   git fetch origin +refs/heads/$branch:refs/remotes/origin/$branch
   git switch --no-track -C $branch refs/remotes/origin/$branch
   # correct the test and commit it, then:
   git push origin HEAD:refs/heads/$branch
   \`\`\`
4. **Squash and merge.** This repository is set to delete the branch then. If you pushed to the branch and close the pull request without a merge, delete the branch yourself: no run replaces a branch that ends with your commit.

This issue lists the changed prices that fit and says how many it leaves out. [The log of the run]($run) has every change, and so has \`bash scripts/catalog_sync.sh report\` in a clone.

END
  cat "$work/summary.md"
}

# Say why the branch stays as it is, and what to do: in the open issue, or in a new one.
leave_branch() {
  cat >"$text" <<END
models.dev differs from the snapshot on \`main\`. This run did not touch the branch [\`$branch\`]($site/tree/$branch): $1

**What to do:** $2

[The log of the run]($run) has every change between \`main\` and models.dev of today.
END
  if [ -n "$issue" ]; then
    comment
  else
    cat >>"$text" <<END

Write \`Closes #\` with the number of this issue in the description of the pull request, so that the merge closes this issue. [How to take over an update]($guide)
END
    issue=$(open_issue)
  fi
  echo "The branch $branch stays as it is. Issue #$issue says why: $1"
}

publish() {
  repo=${GITHUB_REPOSITORY:?}
  site=${GITHUB_SERVER_URL:?}/$repo
  run=$site/actions/runs/${GITHUB_RUN_ID:?}
  guide=$site/blob/main/CONTRIBUTING.md#updating-the-bundled-model-catalog
  text=$work/text.md
  local result tip pull day last=
  result=$(cat "$work/result")
  # Read everything first: when GitHub does not answer, nothing has changed yet.
  issue=$(find_issue)
  tip=$(remote_tip)
  if [ -n "$tip" ]; then
    remote_git fetch -q --depth=1 origin "+refs/heads/$branch:refs/catalog-sync/tip"
    tip=$(git rev-parse refs/catalog-sync/tip)
    last=$(git log -1 --format='%an <%ae> %cn <%ce>' "$tip")
  fi
  pull=$(find_pull)

  case $result in
    changed=false)
      echo "The snapshot is up to date."
      if [ -n "$issue" ]; then
        echo "The snapshot on \`main\` has the current data of models.dev, so there is nothing to update.${pull:+ Pull request #$pull is still open.} [Run]($run)" >"$text"
        comment
        gh api -X PATCH "repos/$repo/issues/$issue" -f state=closed -f state_reason=completed --silent
        echo "Closed issue #$issue."
      fi
      return
      ;;
    changed=true) ;;
    *) echo "unexpected result of the comparison: $result" >&2; return 1 ;;
  esac

  if [ -n "$pull" ]; then
    leave_branch "pull request #$pull is open from it." \
      "finish #$pull. To get a new proposal instead, close it without a merge and delete the branch. The next run makes a new one."
    return
  fi
  local choice="[open a pull request from the branch]($site/compare/main...$branch?expand=1), or delete the branch, and the next run makes a new one."
  if [ -n "$tip" ] && [ "$last" != "$bot <$email> $bot <$email>" ]; then
    leave_branch "its last commit is not from this workflow." "$choice"
    return
  fi

  day=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["captured_at"])' "$work/snapshot.json")
  cp -- "$work/snapshot.json" "$snapshot"
  git -c user.name="$bot" -c user.email="$email" commit -q -m "chore(catalog): update the models.dev snapshot to $day" -- "$snapshot"
  # The lease holds the push to the commit that was checked above. Without one, the branch must not exist.
  if ! remote_git push -q --force-with-lease="refs/heads/$branch:$tip" origin "HEAD:refs/heads/$branch"; then
    last=$(remote_tip)
    if [ "$last" = "$tip" ]; then
      echo "GitHub refused the push, and the branch has not changed." >&2
      return 1
    elif [ "$last" != "$(git rev-parse HEAD)" ]; then
      leave_branch "somebody changed it during the run." "$choice"
      return
    fi
  fi

  proposal >"$text"
  if [ -n "$issue" ]; then
    gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" --silent
  else
    issue=$(open_issue)
  fi
  echo "Updated the branch $branch and issue #$issue."
}

case ${1-} in
  report) report ;;
  build | publish) work=${2:?folder}; "$1" ;;
  *) sed -n '2,9s/^# \{0,1\}//p' "$0" >&2; exit 64 ;;
esac

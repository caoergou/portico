#!/usr/bin/env bash
# Propose an update of the bundled models.dev snapshot. These are the steps of
# .github/workflows/catalog-sync.yml, in a checkout of main with its history:
#
#   scripts/catalog_sync.sh build <folder>     make the new snapshot, compare it with main
#   scripts/catalog_sync.sh branch <folder>    make the branch, when there is none
#   scripts/catalog_sync.sh describe <folder>  compare the branch with main, write the text
#   scripts/catalog_sync.sh issue <folder>     put the text into the issue
#
# Two rules keep a run simple. A branch that exists is never changed, whoever made
# it. And the text of the issue follows from the branch, main and models.dev, so
# each run writes it again and repairs what an earlier run left half done.
# CONTRIBUTING.md, "Updating the bundled model catalog", has the table of all cases
# and the maintainer's side.
#
# "build" and "describe" read data from models.dev and have no token. "branch" and
# "issue" have the token. They only hand the files of the other two to git and gh.
#
# No step opens a pull request. The settings of the repository do not let a
# workflow open one, and the gate of such a pull request would wait until somebody
# with write access approves its runs:
# https://docs.github.com/en/actions/concepts/security/github_token
set -euo pipefail

snapshot=internal/catalog/models_dev_snapshot.json
branch=bot/catalog-snapshot
title="Update the bundled models.dev snapshot"
bot="github-actions[bot]"
repo=${GITHUB_REPOSITORY:?}
site=${GITHUB_SERVER_URL:?}/$repo
export GIT_TERMINAL_PROMPT=0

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

# Prints changed=true or changed=false. $1 and $2 are snapshots, the rest are options.
compare() { python3 scripts/catalog_snapshot_diff.py "$@"; }

build() {
  no_commands_in_the_log
  mkdir -p "$work"
  rm -f -- "${work:?}/upstream" "${work:?}/action"
  python3 scripts/gen_catalog_snapshot.py --output "$work/snapshot.json"
  python3 -c 'import json, sys; print("chore(catalog): update the models.dev snapshot to", json.load(open(sys.argv[1]))["captured_at"])' "$work/snapshot.json" >"$work/message"
  compare "$snapshot" "$work/snapshot.json" >"$work/upstream.new"
  mv "$work/upstream.new" "$work/upstream"
  echo "models.dev compared with main: $(cat "$work/upstream")"
}

# git without any credential. The repository is public.
git_without_token() { git -c credential.helper= "$@"; }

# git with the token of the job, for this one server and not in the arguments.
git_with_token() {
  # shellcheck disable=SC2016
  git -c credential.helper= \
    -c "credential.$GITHUB_SERVER_URL.helper="'!f() { if [ "$1" = get ]; then echo username=x-access-token; echo "password=$GH_TOKEN"; fi; }; f' "$@"
}

# The commit at the end of the branch on GitHub, or nothing.
remote_tip() { git_without_token ls-remote "$site" "refs/heads/$branch" | awk -v ref="refs/heads/$branch" '$2 == ref { print $1 }'; }

make_branch() {
  local upstream tip
  upstream=$(cat "$work/upstream")
  tip=$(remote_tip)
  if [ -n "$tip" ]; then
    echo "The branch $branch exists, so it stays as it is."
    return
  fi
  case $upstream in
    changed=false) echo "main has the data of models.dev, so there is nothing to propose."; return ;;
    changed=true) ;;
    *) echo "unexpected result of the comparison" >&2; return 1 ;;
  esac
  cp -- "$work/snapshot.json" "$snapshot"
  git -c user.name="$bot" -c user.email="41898282+$bot@users.noreply.github.com" commit -q -F "$work/message" -- "$snapshot"
  # The empty lease: the push passes only when the branch still does not exist.
  if ! git_with_token push -q --force-with-lease="refs/heads/$branch:" "$site" "HEAD:refs/heads/$branch"; then
    tip=$(remote_tip)
    if [ -z "$tip" ]; then
      echo "GitHub refused the push, and there is no branch $branch." >&2
      return 1
    fi
    echo "Somebody made the branch $branch during this run, so it stays as it is."
    return
  fi
  echo "Made the branch $branch."
}

# What cannot be computed is neither "the same" nor "different": the job fails.
cannot() {
  echo "Cannot describe the branch $branch: $1. No issue was changed. Look at the branch, correct it or delete it, then start another run."
  exit 1
}

read_snapshot() { git show "$1:$snapshot" >"$2" || cannot "there is no snapshot in commit $1"; }

describe() {
  no_commands_in_the_log
  local tip base upstream commits commit result same= text=$work/text.md
  run=$site/actions/runs/${GITHUB_RUN_ID:?}
  guide=$site/blob/main/CONTRIBUTING.md#updating-the-bundled-model-catalog
  rm -f -- "${work:?}/action"
  if [ "$(git rev-parse --is-shallow-repository)" != false ]; then cannot "this checkout does not have the whole history of main"; fi
  git_without_token fetch -q "$site" "+refs/heads/main:refs/catalog-sync/main" || cannot "main could not be fetched"
  read_snapshot refs/catalog-sync/main "$work/main.json"
  upstream=$(compare "$work/main.json" "$work/snapshot.json") || cannot "the snapshot on main cannot be compared with models.dev"
  tip=$(remote_tip) || cannot "the branches could not be read"

  if [ -z "$tip" ]; then
    if [ "$upstream" != changed=false ]; then cannot "models.dev differs from main, and the branch is not there"; fi
    echo "There is no branch $branch, and main has the data of models.dev."
    up_to_date >"$text"
    echo close >"$work/action"
    return
  fi

  git_without_token fetch -q "$site" "+refs/heads/$branch:refs/catalog-sync/branch" || cannot "it could not be fetched"
  tip=$(git rev-parse refs/catalog-sync/branch)
  base=$(git merge-base refs/catalog-sync/main "$tip") || cannot "it has no commit in common with main"
  read_snapshot "$tip" "$work/branch.json"
  read_snapshot "$base" "$work/base.json"
  # What the pull request shows: from the commit where the branch left main.
  result=$(compare "$work/base.json" "$work/branch.json" --summary "$work/summary.md" --full "$work/full.md") ||
    cannot "its snapshot in commit $tip cannot be compared with the one in commit $base"
  if [ "$result" = changed=false ]; then same=$base; fi
  # A squash does not move that commit. So look for the data of the branch in every
  # snapshot that main has had since then.
  commits=$(git log --reverse --format=%H "$base..refs/catalog-sync/main" -- "$snapshot") || cannot "the history of main could not be read"
  for commit in $commits; do
    read_snapshot "$commit" "$work/version.json"
    result=$(compare "$work/version.json" "$work/branch.json") || cannot "its snapshot in commit $tip cannot be compared with the one in commit $commit"
    if [ "$result" = changed=false ]; then same=$commit; fi
  done

  tip=$(git rev-parse --short "$tip")
  if [ -z "$same" ]; then
    printf 'A merge of the branch %s at commit %s changes this:\n\n' "$branch" "$tip"
    cat "$work/full.md"
    base=$(git rev-parse --short "$base")
    proposal >"$text"
    echo write >"$work/action"
    return
  fi
  same=$(git rev-parse --short "$same")
  echo "The snapshot at the end of the branch $branch, commit $tip, has the same data as the one in commit $same of main."
  if [ "$upstream" = changed=false ]; then
    echo "main has the data of models.dev."
    up_to_date >"$text"
    echo close >"$work/action"
  else
    echo "models.dev differs from main. There is no new proposal while the branch exists."
    please_delete >"$text"
    echo write >"$work/action"
  fi
}

# The texts of the issue. "describe" sets their variables.

how_to_delete() {
  cat <<END
Delete the branch with this command in a clone, or with the trash icon in [the list of branches]($site/branches/all?query=$branch):

\`\`\`bash
git push origin --delete $branch
\`\`\`
END
}

proposal() {
  cat <<END
The server binary carries a snapshot of [models.dev](https://models.dev). Without an update, its prices and models stay those of an earlier day. The branch [\`$branch\`]($site/tree/$branch) has another snapshot. This issue says what a merge of it changes: it compares the end of the branch, commit \`$tip\`, with commit [\`$base\`]($site/commit/$base) of \`main\`, where the branch started.

1. **Check the prices below.** Portico charges with them, and anybody can propose a change to models.dev. Compare a surprising price with the price page of the provider. If models.dev is wrong, do not merge: [report it there](https://github.com/anomalyco/models.dev/issues), and leave this issue open. When models.dev is right again, get newer data as described below.
2. **[Open the pull request]($site/compare/main...$branch?expand=1).** Write \`Closes #\` with the number of this issue in the description, so that the merge closes this issue. [What to write in the template]($guide). [Two rounds of review]($site/blob/main/AGENTS.md#commits-and-pull-requests) apply.
3. **When the gate fails,** a test holds a published price on purpose. Check the new value on the price page of the provider first. Then get the branch, correct the test and push:

   \`\`\`bash
   git fetch origin +refs/heads/$branch:refs/remotes/origin/$branch
   git switch --no-track -C $branch refs/remotes/origin/$branch
   # correct the test and commit it, then:
   git push origin HEAD:refs/heads/$branch
   \`\`\`
4. **Squash and merge.** This repository is set to delete the branch after a merge.

**To get newer data, delete the branch.** No run changes a branch that exists, so neither the branch nor the list below follows models.dev. The next run makes a new branch and writes this issue again: on Tuesday, or when you [start it by hand]($site/actions/workflows/catalog-sync.yml). GitHub closes an open pull request when its branch is deleted.

$(how_to_delete)

The list has the changed prices that fit and says how many it leaves out. [The log of the run]($run) has every change.

END
  cat "$work/summary.md"
}

please_delete() {
  cat <<END
**Please delete the branch [\`$branch\`]($site/tree/$branch).** The workflow makes no new proposal while it exists.

- The branch ends with commit \`$tip\`. The snapshot there has the same data as the one in commit [\`$same\`]($site/commit/$same) of \`main\`, so \`main\` has already had it.
- models.dev differs from the snapshot on \`main\` now. No run changes or deletes a branch that exists, so that difference is not proposed.

$(how_to_delete)

After that, the next run makes a new branch and writes the new proposal into this issue. It comes on Tuesday, or when you [start it by hand]($site/actions/workflows/catalog-sync.yml).

[How this works]($guide) · [The log of this run]($run)
END
}

up_to_date() {
  echo "The snapshot on \`main\` has the current data of models.dev, so there is nothing to update. [The log of this run]($run)"
  if [ -n "$same" ]; then
    cat <<END

The branch [\`$branch\`]($site/tree/$branch) still exists. Its snapshot, in commit \`$tip\`, has the same data as the one in commit [\`$same\`]($site/commit/$same) of \`main\`. $(how_to_delete)
END
  fi
}

# The issue of earlier runs. Anybody can open one with the same title, so the author decides.
find_issue() {
  gh api --paginate "repos/$repo/issues?state=open&per_page=100" \
    --jq ".[] | select(.title == \"$title\" and .user.login == \"$bot\" and .pull_request == null) | .number" | sort -n | sed -n 1p
}

write_issue() {
  local text=$work/text.md action issue
  action=$(cat "$work/action")
  issue=$(find_issue)
  case $action in
    write)
      if [ -n "$issue" ]; then
        gh api -X PATCH "repos/$repo/issues/$issue" -F body=@"$text" --silent
      else
        issue=$(gh api "repos/$repo/issues" -f title="$title" -F body=@"$text" --jq .number)
      fi
      echo "Wrote issue #$issue."
      ;;
    close)
      if [ -z "$issue" ]; then
        echo "No issue is open, so there is nothing to write."
        return
      fi
      gh api "repos/$repo/issues/$issue/comments" -F body=@"$text" --silent
      gh api -X PATCH "repos/$repo/issues/$issue" -f state=closed -f state_reason=completed --silent
      echo "Closed issue #$issue."
      ;;
    *) echo "unexpected action" >&2; return 1 ;;
  esac
}

work=${2-}
case ${1-}${work:+ in a folder} in
  "build in a folder") build ;;
  "branch in a folder") make_branch ;;
  "describe in a folder") describe ;;
  "issue in a folder") write_issue ;;
  *) sed -n '2,8s/^# \{0,1\}//p' "$0" >&2; exit 64 ;;
esac

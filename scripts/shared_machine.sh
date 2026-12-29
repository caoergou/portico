#!/usr/bin/env bash
# For a machine on which several people or agents work in worktrees of this
# repository. The rules are in AGENTS.md, "Several agents on one machine".
#
#   scripts/shared_machine.sh run [-C <folder>] <command...>
#       Wait for a turn, then run one heavy command: go build, vet or test, tsc,
#       vitest, eslint, vite, make site, make check-site.
#         RUN_MAX=600    seconds the command may take, counted from its start
#         RUN_WAIT=1200  seconds to wait for the turn; exit 75: nothing ran
#   scripts/shared_machine.sh deps
#       Give this worktree its web/node_modules: hard links to the files of the
#       main worktree, which take almost no space. npm ci when that cannot work.
#   scripts/shared_machine.sh web
#       Put the web console into internal/gateway/webui/dist for go:embed. All
#       worktrees with the same content of web/ share one build.
set -euo pipefail
self=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$self")/.." && pwd)

# Up to three commands run at a time: the first place is always there, the second
# and the third only while 8 and 11 GB of memory are free. -trimpath lets all
# worktrees use the same entries of the Go build cache.
run() {
  if [ "${1-}" = -C ]; then cd -- "${2:?}"; shift 2; fi
  [ $# -gt 0 ] || usage
  export GOFLAGS="-trimpath -buildvcs=false -p=3" GOMAXPROCS=4 SHARDS=1
  if ! command -v flock >/dev/null || ! command -v timeout >/dev/null || [ ! -r /proc/meminfo ]; then
    echo "shared_machine.sh: no queue on this system, running at once" >&2
    exec "$@"
  fi
  local end=$((SECONDS + ${RUN_WAIT:-1200})) place status waits=
  while :; do
    for place in "/tmp/portico-heavy-check.lock 0" "/tmp/portico-heavy-check-2.lock 8" "/tmp/portico-heavy-check-3.lock 11"; do
      [ "$(awk '/^MemAvailable/ { print int($2 / 1048576) }' /proc/meminfo)" -ge "${place#* }" ] || continue
      exec 9>>"${place% *}"
      if flock -n 9; then
        status=0
        # 9>&-: a program that a stopped test leaves behind must not keep the place.
        nice -n 10 timeout -s KILL "${RUN_MAX:-600}" "$@" 9>&- || status=$?
        exit "$status"
      fi
      exec 9>&-
    done
    [ "$SECONDS" -lt "$end" ] || { echo "shared_machine.sh: no turn in ${RUN_WAIT:-1200} s, nothing ran" >&2; exit 75; }
    [ -n "$waits" ] || echo "shared_machine.sh: waiting for a turn" >&2
    waits=1
    sleep 2
  done
}

# Not a symlink: tsc -b keeps its state in node_modules/.tmp, and through a
# shared folder a worktree with type errors passes when another one ran before.
deps() {
  local main to=$root/web/node_modules cache
  if [ -L "$to" ]; then echo "$to is a symlink: delete it, then run this again" >&2; exit 1; fi
  if [ -e "$to" ]; then echo "$to is already there, nothing done"; return; fi
  rm -rf -- "$to.new" # left by a run that was stopped
  main=$(git -C "$root" worktree list --porcelain | sed -n '1s/^worktree //p')/web
  if [ -d "$main/node_modules" ] && cmp -s "$main/package-lock.json" "$root/web/package-lock.json" &&
    cp -al "$main/node_modules" "$to.new" 2>/dev/null; then
    for cache in .tmp .vite .vite-temp .vitest-cache .cache; do rm -rf -- "$to.new/$cache"; done
    mv "$to.new" "$to"
    echo "$to: hard links to $main/node_modules"
  else
    rm -rf -- "$to.new"
    npm --prefix "$root/web" ci --no-audit --no-fund
  fi
}

web() {
  local out=$root/internal/gateway/webui/dist cache key
  if [ -n "$(git -C "$root" status --porcelain -- web)" ]; then
    echo "web/ has changes that are not committed: building without the cache" >&2
    bash "$self" run npm --prefix "$root/web" run build
    return
  fi
  key=$(git -C "$root" rev-parse HEAD:web)
  cache=${XDG_CACHE_HOME:-$HOME/.cache}/portico-web-dist
  mkdir -p "$cache"
  # Whoever comes second waits for the build of the first.
  exec 8>>"$cache/$key.lock"
  if command -v flock >/dev/null; then flock 8; fi
  if [ ! -f "$cache/$key/index.html" ]; then
    bash "$self" run npm --prefix "$root/web" run build 8>&-
    # Under another name first, so that a stopped copy never looks complete.
    rm -rf -- "$cache/$key.new"
    cp -R "$out" "$cache/$key.new"
    mv "$cache/$key.new" "$cache/$key"
    echo "$out: built, kept as $key"
  else
    rm -rf -- "$out"
    cp -R "$cache/$key" "$out"
    touch "$cache/$key"
    echo "$out: reused $key"
  fi
  : >"$out/.gitkeep" # committed, so that Go can embed the folder without a build
  find "$cache" -mindepth 1 -maxdepth 1 -mtime +14 -exec rm -rf -- {} +
}

usage() { sed -n '2,16s/^# \{0,1\}//p' "$self" >&2; exit 64; }

case ${1-} in
  run) shift; run "$@" ;;
  deps | web) [ $# -eq 1 ] || usage; "$1" ;;
  *) usage ;;
esac

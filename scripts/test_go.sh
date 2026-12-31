#!/bin/sh
# Runs every Go test; "make check" calls this. Most tests of internal/gateway run
# one after another and take longer than all other packages together, so that
# package is compiled once and its tests are divided among several processes.
#   RACE=-race   run with the race detector
#   SHARDS=4     number of gateway batches, by default one per CPU and at most four
#   SHARD_JOBS=2 run at most two of those batches at once (default: all)
#   PART=others  only the other packages; PART=gateway only that package (default: all)
#   SHARD_ONLY="0 1" only these gateway batches, so that several machines can share them
# More batches than workers let a free worker pick up another batch without
# keeping an extra copy of the test binary and database fixtures in memory.
set -eu
race=${RACE-}
cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)
shards=${SHARDS:-$(( cpus < 4 ? cpus : 4 ))}
jobs=${SHARD_JOBS:-$shards}
part=${PART:-all}
case "$part" in
  all|others|gateway) ;;
  *) echo "PART must be all, others or gateway" >&2; exit 2 ;;
esac
for count in "$shards" "$jobs"; do
  case "$count" in
    0*|*[!0-9]*|'') echo "SHARDS and SHARD_JOBS must be positive integers" >&2; exit 2 ;;
  esac
done
batches=$(awk -v n="$shards" 'BEGIN { for (i = 0; i < n; i++) print i }')
only=
if [ -n "${SHARD_ONLY+set}" ]; then
  only=1
  set -f # the list is words, never file name patterns
  seen=" "
  for i in $SHARD_ONLY; do
    case "$i" in
      0|[1-9]|[1-9][0-9]|[1-9][0-9][0-9]) ;;
      *) echo "SHARD_ONLY must list batch numbers without leading zeros: $i" >&2; exit 2 ;;
    esac
    [ "$i" -lt "$shards" ] || { echo "SHARD_ONLY names batch $i of $shards" >&2; exit 2; }
    case "$seen" in *" $i "*) echo "SHARD_ONLY names batch $i twice" >&2; exit 2 ;; esac
    seen="$seen$i "
  done
  set +f
  [ "$seen" != " " ] || { echo "SHARD_ONLY names no batch" >&2; exit 2; }
  batches=$seen # checked: numbers below $shards, each once
fi
pkg=internal/gateway
out=$PWD/bin/test-go # each run overwrites the files of the run before it
mkdir -p "$out"

compile=
if [ "$part" != others ]; then
  # shellcheck disable=SC2086 # an empty RACE is no argument
  go test $race -c -o "$out/gateway.test" "./$pkg" &
  compile=$!
fi
others=0
if [ "$part" != gateway ]; then
  if go list ./... >"$out/pkgs.raw"; then
    grep_status=0
    grep -v "/$pkg\$" "$out/pkgs.raw" >"$out/pkgs" || grep_status=$?
    if [ "$grep_status" -gt 1 ]; then
      echo "failed to filter package list" >&2
      others=1
    elif [ ! -s "$out/pkgs" ]; then
      echo "go list ./... returned no packages outside $pkg" >&2
      others=1
    else
      # Well below timeout-minutes of test-packages in ci.yml, so that a test
      # that hangs prints its goroutines before the job is cancelled.
      # shellcheck disable=SC2046,SC2086
      go test $race -timeout 20m $(cat "$out/pkgs") || others=1
    fi
  else
    echo "go list ./... failed" >&2
    others=1
  fi
fi
[ "$part" != others ] || exit "$others"
wait "$compile"

cd "$pkg"
if ! "$out/gateway.test" -test.list '.*' >"$out/all.raw"; then
  echo "$pkg: test discovery failed" >&2
  exit 1
fi
grep_status=0
grep -E '^(Test|Example|Fuzz)' "$out/all.raw" >"$out/all" || grep_status=$?
if [ "$grep_status" -gt 1 ]; then
  echo "$pkg: failed to filter test list" >&2
  exit 1
elif [ ! -s "$out/all" ]; then
  echo "$pkg: test discovery returned no tests" >&2
  exit 1
fi
export out shards
# xargs and not "&": a shell lets background processes ignore SIGINT, and some
# tests press Ctrl-C. The flags are those that "go test" passes to a test binary.
printf '%s\n' $batches | xargs -P "$jobs" -I '{}' sh -c '
  echo unfinished >"$out/status.$1"
  awk -v n="$shards" -v i="$1" "NR % n == i" "$out/all" >"$out/names.$1" || exit 0
  status=0
  "$out/gateway.test" -test.paniconexit0 -test.timeout 30m -test.v \
    -test.run "^($(paste -s -d "|" "$out/names.$1"))\$" >"$out/out.$1" 2>&1 || status=$?
  echo "$status" >"$out/status.$1"' process '{}'

# Counted from the whole list and not from the name files, so that a batch
# whose names were never written is missed.
want=$(awk -v n="$shards" -v b=" $(echo $batches) " 'index(b, " " NR % n " ") { c++ } END { print c + 0 }' "$out/all")
failed=0 ran=0 skipped=0
for i in $batches; do
  n=$(grep -acE '^--- (PASS|FAIL|SKIP): ' "$out/out.$i" || true)
  ran=$((ran + n))
  # This worktree can contain output from a previous run with more batches.
  k=$(grep -ac '^--- SKIP: ' "$out/out.$i" || true)
  skipped=$((skipped + k))
  if [ "$(cat "$out/status.$i")" != 0 ]; then
    failed=1
    # Only what the failed tests wrote. A line belongs to the test that "go test"
    # named last. The log of the gateway stays in the file.
    awk '/^=== / { split($3, part, "/"); name = part[1]; next }
         /^ *--- (PASS|SKIP): / || /^20[0-9][0-9]\/[0-9][0-9]\/[0-9][0-9] / { next }
         { if (/^ *--- FAIL: /) { split($3, part, "/"); name = part[1]; failed[name] }
           if (/^(panic|fatal error): / || /^WARNING: DATA RACE/) failed[name]
           text[name] = text[name] $0 "\n" }
         END { for (name in failed) printf "%s\n", text[name] }' "$out/out.$i"
    echo "process $i ended with $(cat "$out/status.$i"); all of its output is in $out/out.$i"
  fi
done
if [ "$failed" = 0 ] && [ "$ran" -ne "$want" ]; then
  echo "$pkg: only $ran of $want tests ran"
  failed=1
fi
if [ "$failed" = 0 ]; then
  if [ -n "$only" ]; then
    echo "ok  	$pkg	$want tests in $(echo $batches | wc -w) of $shards batches, $skipped skipped"
  else
    echo "ok  	$pkg	$want tests in $shards processes, $skipped skipped"
  fi
  [ -n "${TOLLARCH_TEST_POSTGRES_URL-}" ] || echo "PostgreSQL tests were skipped: TOLLARCH_TEST_POSTGRES_URL is not set"
else
  echo "FAIL	$pkg"
fi
exit $((failed | others))

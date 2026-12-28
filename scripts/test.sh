#!/usr/bin/env bash
# Run every Go test, the orchestrator's in several processes at once.
#
# internal/orchestrator holds most of the suite's time, and its tests replace
# package variables and the environment, so they cannot run in parallel within
# one process. This deals them over TEST_SHARDS processes (default 4) next to
# the other packages. Every test go test lists is in exactly one of them.
#
# Usage: scripts/test.sh
#   TEST_SHARDS=<n>  processes for the orchestrator's tests
set -euo pipefail

cd "$(dirname "$0")/.."
shards="${TEST_SHARDS:-4}"
case "$shards" in
'' | *[!0-9]* | 0*)
	echo "test: TEST_SHARDS must be a number from 1" >&2
	exit 2
	;;
esac
flags=(-trimpath -timeout 20m)
big=./internal/orchestrator

tmp="$(mktemp -d "${TMPDIR:-/tmp}/tests.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

# Listing also builds the package, which the processes below then share.
go test "${flags[@]}" -list . "$big" >"$tmp/list"
grep -E '^(Test|Example|Fuzz)' "$tmp/list" >"$tmp/names"
others="$(go list ./... | grep -v '/internal/orchestrator$')"

pids=()
# shellcheck disable=SC2086 # one package per word
go test "${flags[@]}" $others >"$tmp/out.0" 2>&1 &
pids[0]=$!
i=1
while [ "$i" -le "$shards" ]; do
	names="$(awk -v n="$shards" -v i="$i" 'NR % n == i % n' "$tmp/names" | paste -s -d '|' -)"
	if [ -n "$names" ]; then
		go test "${flags[@]}" -run "^($names)\$" "$big" >"$tmp/out.$i" 2>&1 &
		pids[i]=$!
	fi
	i=$((i + 1))
done

status=0
for i in "${!pids[@]}"; do
	wait "${pids[$i]}" || status=1
	cat "$tmp/out.$i"
done
echo "test: $(wc -l <"$tmp/names" | tr -d ' ') orchestrator tests in $shards processes"
exit "$status"

#!/usr/bin/env bash
# Runs internal/agent's tests as two concurrent go test processes, for CI's
# Windows leg and its race job (docs/DEVELOPMENT.md, "Checks"). One process
# runs the tests whose names match PATTERN (-run), the other every other
# test (-skip, the same pattern), so each test runs in exactly one half, a
# new one included, with no list to keep. Each process has its own package
# variables and its own 20-minute limit. Then each half's output passes
# through scripts/testtimes, which prints its slowest tests, and the script
# fails when either half failed or its report could not be written, naming it.
#
#   bash scripts/test-agent-halves.sh [PACKAGE]
#
# PACKAGE defaults to ./internal/agent/; AGENT_HALF_PATTERN overrides the
# pattern (default '^Test[A-E]', which splits the time on Windows about
# evenly). AGENT_HALF_FLAGS holds more flags for go test, such as -race.
set -uo pipefail

pkg=${1:-./internal/agent/}
pattern=${AGENT_HALF_PATTERN:-'^Test[A-E]'}
read -ra flags <<<"${AGENT_HALF_FLAGS:-}"
out=$(mktemp -d) || exit
trap 'rm -rf "$out"' EXIT

# Build once, so the two halves do not compile the package side by side.
go test ${flags[@]+"${flags[@]}"} -count=1 -run '^$' "$pkg" >/dev/null || exit

listed=$(go test ${flags[@]+"${flags[@]}"} -list '.' "$pkg" | grep -c '^Test')
go test ${flags[@]+"${flags[@]}"} -count=1 -timeout 20m -json -run "$pattern" "$pkg" >"$out/1" 2>&1 &
p1=$!
go test ${flags[@]+"${flags[@]}"} -count=1 -timeout 20m -json -skip "$pattern" "$pkg" >"$out/2" 2>&1 &
p2=$!
wait "$p1"
s1=$?
wait "$p2"
s2=$?

fail=0
for h in 1 2; do
  if [ "$h" = 1 ]; then flag=-run status=$s1; else flag=-skip status=$s2; fi
  echo "=== half $h: $flag '$pattern' $pkg"
  if ! go run ./scripts/testtimes -top 20 <"$out/$h"; then
    echo "test-agent-halves: half $h's report could not be written" >&2
    fail=1
  fi
  if [ "$status" != 0 ]; then
    echo "test-agent-halves: half $h ($flag '$pattern') failed with exit status $status"
    fail=1
  fi
done
echo "test-agent-halves: go test -list names $listed tests in $pkg"
exit "$fail"

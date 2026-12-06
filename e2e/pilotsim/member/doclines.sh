#!/bin/sh
# doclines.sh IN RAN ID...: runs each docs/BRING-UP.md line the runner wrote
# as IN/ID.line, in order, with sh and no terminal, and records ID in RAN
# after its line succeeded. The line's standard output is kept in IN/ID.out,
# for the runner's checks of what it printed, and printed too, also when
# the line fails, with the line's exit code. A missing or
# empty line file is the runner's fault, never a step run: it stops before
# anything is recorded for it, as a failed line does (e2e/docsteps,
# docstep verify).
set -eu
in=$1 ran=$2
shift 2
for id do
  line=$(cat "$in/$id.line") && [ -n "$line" ] ||
    { echo "doclines.sh: no command line for step $id in $in" >&2; exit 1; }
  rc=0
  sh -c "$line" < /dev/null > "$in/$id.out" || rc=$?
  cat "$in/$id.out"
  [ "$rc" = 0 ] || exit "$rc"
  echo "$id" >> "$ran"
done

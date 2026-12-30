#!/usr/bin/env bash
# Tests of the choice of the simulation's cases (select.sh and the options
# of scripts/pilot-sim.sh): what is refused, before any tool or container is
# used; the order; and F7's companion. CI runs it; it needs only bash.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
pass=0
failures=0
ok() { pass=$((pass + 1)); }
bad() { failures=$((failures + 1)); echo "FAIL: $*"; }

# The tools the runner uses, as stand-ins that record that they were called.
mkdir "$work/bin"
for tool in docker go python3 ps curl; do
  printf '#!/bin/sh\necho "%s $*" >> "%s/called"\nexit 9\n' "$tool" "$work" > "$work/bin/$tool"
  chmod +x "$work/bin/$tool"
done

# refused WHAT TEXT ARGS...: the script exits 2 with one line that has TEXT,
# calls no tool and makes no output directory. SKIPF is its skip variable.
SKIPF=
refused() {
  local what=$1 text=$2 rc=0
  shift 2
  rm -rf "$work/called" "$work/out"
  AICREW_SIM_SKIP_FAULT=$SKIPF PATH="$work/bin:$PATH" bash "$root/scripts/pilot-sim.sh" -out "$work/out" "$@" > "$work/said" 2>&1 || rc=$?
  if [ "$rc" = 2 ] && [ "$(wc -l < "$work/said")" = 1 ] && grep -qF -- "$text" "$work/said" &&
    [ ! -e "$work/called" ] && [ ! -e "$work/out" ]; then
    ok
  else
    bad "$what: exit $rc, called: $(cat "$work/called" 2>/dev/null || echo nothing), it said:"
    sed 's/^/  | /' "$work/said"
  fi
}
refused "no value" "needs a list" -cases
refused "an empty list" "the list is empty" -cases ""
refused "a comma alone" "an empty name" -cases ,
refused "a comma at the end" "an empty name" -cases R1,
refused "a comma at the start" "an empty name" -cases ,R1
refused "two commas" "an empty name" -cases R1,,P2
refused "an unknown name" "no case X9" -cases R1,X9
refused "a name in lower case" "no case r1" -cases r1
refused "a part of a case" "no case F1-claim-request" -cases F1-claim-request
refused "a pattern" "no case" -cases 'P*'
refused "an option for a value" "no case -keep" -cases -keep
refused "a space after a comma" "a space in" -cases "R1, P2"
refused "a space between names" "a space in" -cases "P2 P5"
refused "a line break" "a space in" -cases $'R1\nP2'
refused "a space alone" "a space in" -cases " "
refused "a repeated name" "R1 is given twice" -cases R1,P2,R1
refused "-cases twice" "-cases is given twice" -cases R1 -cases P2
refused "with -upgrade" "not with -upgrade" -cases R1 -upgrade
refused "with -queue" "not with -upgrade" -queue -cases R1
SKIPF=R1
refused "with a skipped fault" "not with -upgrade" -cases R1
SKIPF=

# chosen LIST WANT [NOTE...]: LIST gives the cases WANT and one line of notes
# for each NOTE, in that order and with its text, and no other.
chosen() {
  local list=$1 want=$2 got notes note line rc=0 same=yes
  got=$(set -Eeuo pipefail; . "$here/select.sh"; choose "$list"; printf '%s|%s' "$CHOSEN" "$CHOSEN_NOTES") || rc=$?
  notes=${got#*|} got=${got%%|*}
  shift 2
  [ "$(grep -c . <<<"$notes")" = $# ] || same=no
  for note in "$@"; do
    IFS= read -r line || same=no
    [[ $line == *"$note"* ]] || same=no
  done <<<"$notes"
  if [ "$rc" = 0 ] && [ "$got" = "$want" ] && [ $same = yes ]; then
    ok
  else
    bad "$list: exit $rc, cases '$got' (want '$want'), notes '$notes' (want: $*)"
  fi
}
chosen R1 "R1"
chosen P2,R1 "P2 R1"
chosen R1,P2 "P2 R1" "in the order of the whole run: P2 R1"
chosen E1,E2 "E2 E1" "in the order"
chosen P3,R1,L1 "L1 R1 P3" "in the order"
chosen L2 "L2"
chosen R1,L2,L1 "L1 L2 R1" "in the order"
chosen F7 "F4 F7" "case F4 runs too"
chosen F8,F7 "F4 F8 F7" "case F4 runs too"
chosen F7,M1,U1 "U1 M1 F4 F7" "in the order of the whole run: U1 M1 F7" "case F4 runs too"
chosen F7,R1 "F4 F7 R1" "case F4 runs too"
chosen F4,F7 "F4 F7"
chosen E1,F7 "E1 F7"
chosen F6,F7 "F6 F7"

# The list names every case the scripts define, once, and nothing else.
. "$here/select.sh"
defined=$(sed -n 's/^case_\([a-z][0-9]\)() {$/\1/p' "$here/cases.sh" "$here/faults.sh" | tr '[:lower:]' '[:upper:]' | sort)
if [ "$(tr ' ' '\n' <<<"$CASES" | sort)" = "$defined" ]; then ok; else
  bad "select.sh's CASES is '$CASES'; the scripts define: $(tr '\n' ' ' <<<"$defined")"
fi
# NO_ATTEMPT is the cases before F7 that file no task and call no helper that does.
for c in ${CASES%% F7*}; do
  body=$(sed -n "/^case_${c,,}() {\$/,/^}\$/p" "$here/cases.sh" "$here/faults.sh")
  makes=yes
  grep -qE '^ *(offered|file_task|new_task|pinned)\b' <<<"$body" || makes=no
  listed=yes
  among "$c" "$NO_ATTEMPT" || listed=no
  if [ "$makes" != "$listed" ]; then ok; else bad "case $c: makes an attempt: $makes; in select.sh's NO_ATTEMPT: $listed"; fi
done

echo "select_test: $pass passed, $failures failed"
[ "$failures" = 0 ]

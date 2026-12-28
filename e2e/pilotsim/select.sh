# shellcheck shell=bash
# The simulation's cases and the choice of them, scripts/pilot-sim.sh
# -cases LIST (docs/E2E-PILOT-SIM.md, "Which run a pull request needs").
# Sourced by scripts/pilot-sim.sh before it builds or starts anything;
# select_test.sh tests it.

# CASES: every case, in the order of the whole run. The order matters in
# three places: E2 checks that aicrewd's host has no architect directory,
# which E1 makes; R1 removes the independent member, which other cases use;
# P3 leaves the coordinator and the worker held, with a cost in the store.
CASES="P2 P5 P4 E2 E1 O1 O2 U1 M1 P1 F1 F2 F3 F4 F5 F6 F8 F7 L1 L2 R1 P3"
# NO_ATTEMPT: the cases before F7 that make no attempt, and so leave no
# coordination proof for F7's scan.
NO_ATTEMPT="U1 M1 F8"

among() { case " $2 " in *" $1 "*) return 0 ;; esac; return 1; }

# in_order NAMES: CHOSEN is NAMES in the order of the whole run.
in_order() {
  local c
  CHOSEN=
  for c in $CASES; do
    if among "$c" "$1"; then CHOSEN="$CHOSEN${CHOSEN:+ }$c"; fi
  done
}

# choose LIST: CHOSEN is the cases of LIST (names with a comma between) in
# the order of the whole run, and CHOSEN_NOTES what the run says about them,
# a line each. A list it refuses gets one line and status 2.
CHOSEN= CHOSEN_NOTES=
choose() {
  local rest=$1, name given="" c
  if [ -z "$1" ]; then
    echo "pilot-sim: -cases: the list is empty; the cases are: $CASES" >&2
    return 2
  fi
  while [ -n "$rest" ]; do
    name=${rest%%,*} rest=${rest#*,}
    case $name in
      '') printf 'pilot-sim: -cases: an empty name in %q\n' "$1" >&2; return 2 ;;
      *[[:space:]]*) printf 'pilot-sim: -cases: a space in %q; write the names with a comma alone between them\n' "$1" >&2; return 2 ;;
    esac
    if ! among "$name" "$CASES"; then
      printf 'pilot-sim: -cases: there is no case %q; the cases are: %s\n' "$name" "$CASES" >&2
      return 2
    fi
    if among "$name" "$given"; then
      echo "pilot-sim: -cases: $name is given twice" >&2
      return 2
    fi
    given="$given${given:+ }$name"
  done
  CHOSEN_NOTES=
  in_order "$given"
  [ "$CHOSEN" = "$given" ] || CHOSEN_NOTES="the chosen cases run in the order of the whole run: $CHOSEN"$'\n'
  if among F7 "$given"; then
    for c in ${CASES%% F7*}; do
      if among "$c" "$given" && ! among "$c" "$NO_ATTEMPT"; then return 0; fi
    done
    in_order "$given F4"
    CHOSEN_NOTES="${CHOSEN_NOTES}case F4 runs too: F7 scans for an attempt's coordination proofs, and no chosen case before it makes an attempt"$'\n'
  fi
}

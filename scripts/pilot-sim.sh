#!/usr/bin/env bash
# The pilot simulation (docs/E2E-PILOT-SIM.md; design
# docs/DESIGN-PILOT-SIMULATION.md). On Linux with Docker:
#
#   [AICREW_SIM_SKIP_FAULT=CASE] [AICREW_SIM_IGNORE_MEMORY=1]
#   [AICREW_SIM_HANG=SCENARIO[:SECONDS]] scripts/pilot-sim.sh [-cases LIST] [-keep] [-out DIR]
#   [PILOTSIM_PREVIOUS=vX.Y.Z] scripts/pilot-sim.sh -upgrade [-below-minimum] [-keep] [-out DIR]
#
# It removes a leftover stack, checks the host's available memory against
# what a run needs (AICREW_SIM_IGNORE_MEMORY=1 runs anyway), builds this
# tree's binaries, stages the image contexts, brings the compose stack up,
# does the operator's steps (the hub's project, process
# and peer; aicrewd's hub and team; Gitea's accounts, labels and
# repositories; each member's aimem user, token and invitation), hands each
# member and stub its input files, and runs the smoke check, the stubs'
# fixture pull requests, two cycles from a filed task to DONE, checking
# each step read-only (e2e/pilotsim/cycle.py), the pilot cases P1 to P5,
# the escalation case E1, the message case M1, the lost-entry case L1, the lost-host case L2, the removal case R1 and the fault cases F1 to F8 through the fault
# proxies (e2e/pilotsim/cases.py, faults.sh), each a fault on a cycle of its
# own. A case the
# board tracks as a gap is checked expected-to-fail, and its outcome is
# listed in OUT/expected-to-fail.txt. AICREW_SIM_SKIP_FAULT=CASE runs only
# that case (for a fault case's part, its case up to that part), without its
# fault, and is green only when the case's checks
# fail where its absence should show. It brings the stack down and
# removes its volumes unless -keep is given. Exit 0: a healthy stack whose
# stubs serve the review protocol and CI that verify-delivery reads, and
# whose scripted members take a filed task to DONE with its delivery record; otherwise
# non-zero with the containers' logs.
#
# -cases LIST (R1,P2) runs the setup, the smoke check, the stubs' fixtures
# and the chosen cases alone, without the two cycles, in the order of the
# whole run (e2e/pilotsim/select.sh; docs/E2E-PILOT-SIM.md, "Which run a
# pull request needs").
#
# -upgrade runs the upgrade scenario instead of the cycles and the cases
# (docs/E2E-PILOT-SIM.md, "The upgrade scenario"): the previous release,
# from its downloaded release assets laid out as an aiforge export, is
# installed by its own installers; one cycle runs; aicrewd and each member
# are upgraded to this tree's build by this tree's installers, the way an
# operator upgrades; the first cycle's records in aicrewd, aimem and the
# homes must read unchanged; a second cycle runs, and the first cycle's
# records are compared again after it. The previous release is the newest
# published vX.Y.Z tag merged into HEAD and not on HEAD itself (e2e/
# pilotsim/cmd/simupgrade), or PILOTSIM_PREVIOUS for a run by hand.
#
# -upgrade -below-minimum starts instead from the pinned pair of
# `simupgrade below-minimum`, an aicrew release with an aimem below this
# tree's minimum: after the upgrade each member's check must be blocked on
# aimem with the instruction to install the tested aimem from the export,
# the coordinator is offered a turn in that state and what it does is
# recorded, and the printed instruction, run as printed, must bring check
# to supported before the second cycle.
#
# Every scenario (the setup, the smoke check, the fixtures, each cycle and
# each case) has a bound of its own: a watchdog stops the run's commands
# there, and the run fails. The whole run has none.
# AICREW_SIM_HANG=SCENARIO[:SECONDS] hangs a scenario after the setup, with
# its bound set to SECONDS if given, to test the bound. Each run writes OUT/report.jsonl from its events (e2e/pilotsim/cmd/simreport)
# and copies the containers' logs and the member homes' docs, logs and
# state beside it.
#
# No secret is printed or passed as an argument: tokens and codes go from
# the container that makes them to the one that reads them through a pipe,
# into owner-only files.
set -Eeuo pipefail
# fail writes here, also from a check whose output waitfor discards.
exec 3>&2

usage() { echo "usage: scripts/pilot-sim.sh [-cases LIST | -upgrade [-below-minimum] | -queue] [-keep] [-out DIR]" >&2; exit 2; }
. "$(dirname "$0")/../e2e/pilotsim/select.sh"
LIST=
KEEP=
QUEUE=
OUT=
UPGRADE=
BELOW=
# Set by export_previous where the previous release's join takes --reviewer.
PREVIOUS_REVIEWER=
while [ $# -gt 0 ]; do
  case "$1" in
    -keep) KEEP=1 ;;
    -upgrade) UPGRADE=1 ;;
    -below-minimum) BELOW=1 ;;
    -queue) QUEUE=1 ;;
    -cases)
      [ $# -ge 2 ] || { echo "pilot-sim: -cases needs a list of cases, such as R1,P2" >&2; exit 2; }
      [ -z "$LIST" ] || { echo "pilot-sim: -cases is given twice" >&2; exit 2; }
      choose "$2"
      LIST=$2
      shift
      ;;
    -out) [ $# -ge 2 ] || usage; OUT=$2; shift ;;
    *) usage ;;
  esac
  shift
done

# The skip-the-fault cases (docs/E2E-PILOT-SIM.md, "The pilot cases" and
# "The fault cases").
SKIP_CASES="P1 P2 P2-open P3 P4 P5 E1 O2 U1 M1 L1 L2 R1 F1-claim-request F1-claim-reply F1-transfer-request F1-transfer-reply F1-update-request
F1-update-reply F1-finalize-request F1-finalize-reply F2-grant F2-begin F2-settle F3-launcher F3-aicrewd F3-hub F4-second
F4-busy F4-race F4-lost F5-stale F5-replay F5-resume F5-delay F6-release F6-cancel F6-unreachable F8-short F8-long F7-leak"
SKIP=${AICREW_SIM_SKIP_FAULT:-}
case " $(echo $SKIP_CASES) " in
  *" $SKIP "*) [ "$SKIP" = "${SKIP%%[[:space:]]*}" ] || { echo "pilot-sim: AICREW_SIM_SKIP_FAULT names one case" >&2; exit 2; } ;;
  *) [ -z "$SKIP" ] || { echo "pilot-sim: AICREW_SIM_SKIP_FAULT=$SKIP is not one of:" $SKIP_CASES >&2; exit 2; } ;;
esac
[ -z "$UPGRADE" ] || [ -z "$SKIP" ] || { echo "pilot-sim: -upgrade runs no case; AICREW_SIM_SKIP_FAULT is not for it" >&2; exit 2; }
[ -z "$LIST" ] || { [ -z "$UPGRADE" ] && [ -z "$QUEUE" ] && [ -z "$SKIP" ]; } ||
  { echo "pilot-sim: -cases runs chosen cases; not with -upgrade, -queue or AICREW_SIM_SKIP_FAULT" >&2; exit 2; }
# A skipped fault runs only its case: F1-claim-request runs F1.
[ -z "$SKIP" ] || CHOSEN=${SKIP%%-*}
[ -z "$BELOW" ] || [ -n "$UPGRADE" ] || { echo "pilot-sim: -below-minimum is a run of -upgrade" >&2; exit 2; }
[ -z "$QUEUE" ] || { [ -z "$UPGRADE" ] && [ -z "$SKIP" ]; } ||
  { echo "pilot-sim: -queue runs the queue scenario alone; not with -upgrade or AICREW_SIM_SKIP_FAULT" >&2; exit 2; }
[ -z "$BELOW" ] || [ -z "${PILOTSIM_PREVIOUS:-}" ] ||
  { echo "pilot-sim: -below-minimum starts from its pinned pair; PILOTSIM_PREVIOUS is not for it" >&2; exit 2; }

ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT=${OUT:-$ROOT/.work/pilotsim}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
STAGE=$OUT/stage
COMPOSE=$ROOT/e2e/pilotsim/compose.yaml
LOGS=$OUT/logs
SIM=$ROOT/e2e/pilotsim
for tool in docker go python3 ps; do
  command -v "$tool" >/dev/null || { echo "pilot-sim: $tool is required" >&2; exit 2; }
done
HANG=${AICREW_SIM_HANG:-}
case $HANG in
  *:*) case ${HANG#*:} in
         '' | *[!0-9]* | 0*) echo "pilot-sim: AICREW_SIM_HANG is SCENARIO[:SECONDS]" >&2; exit 2 ;;
       esac ;;
esac
# TOOLS holds the host's report tool and the watchdog's files for this run.
TOOLS=$(mktemp -d)
SIMREPORT=$TOOLS/simreport
(cd "$ROOT" && go build -trimpath -o "$SIMREPORT" ./e2e/pilotsim/cmd/simreport) ||
  { echo "pilot-sim: the report tool did not build" >&2; rm -rf "$TOOLS"; exit 2; }
# docstep reads docs/BRING-UP.md's marked lines (e2e/docsteps): the runner
# runs the document's own command lines.
DOCSTEP=$TOOLS/docstep
(cd "$ROOT" && go build -trimpath -o "$DOCSTEP" ./e2e/docsteps/cmd/docstep) ||
  { echo "pilot-sim: the docstep tool did not build" >&2; rm -rf "$TOOLS"; exit 2; }
SIMUPGRADE=$TOOLS/simupgrade
PREVIOUS=
if [ -n "$UPGRADE" ]; then
  (cd "$ROOT" && go build -trimpath -o "$SIMUPGRADE" ./e2e/pilotsim/cmd/simupgrade) ||
    { echo "pilot-sim: the upgrade tool did not build" >&2; rm -rf "$TOOLS"; exit 2; }
  # -below-minimum starts from its pinned pair (below), so a shallow
  # checkout without the release tags runs it too.
  [ -n "$BELOW" ] || PREVIOUS=$("$SIMUPGRADE" previous "$ROOT") || { rm -rf "$TOOLS"; exit 2; }
fi
# The operator's nudges outside a case that the second cycle's audit check
# allows (cycle.py): only the below-minimum run sets it, after its nudge.
# PILOTSIM_BINDING_MOVED: the upgrade runs' move of the binding allows its
# own operator calls there (move_binding).
export PILOTSIM_OFFERED_NUDGES=0 PILOTSIM_BINDING_MOVED=0
# The commit this tree's members are built from: a worker home that runs
# it follows this tree's guidance, which leaves the submit to gates-green
# (cycle.py).
PILOTSIM_BUILD_COMMIT=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || true)
export PILOTSIM_BUILD_COMMIT
# The run's start: the members' tokens are issued after it, and live
# tokens expire after it (bringup.py access).
PILOTSIM_STARTED=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# An earlier run's report and snapshots go: each snapshot is taken once.
rm -rf "$OUT/docsteps.ran" "$OUT/checks.ran" "$OUT/lines-"* "$OUT/events.jsonl" "$OUT/report.jsonl" "$OUT/homes" "$OUT"/cycle-* "$OUT"/case-* "$OUT"/upgrade-*
# ev TYPE KEY=VALUE...: one event of the run's report.
ev() { "$SIMREPORT" event "$OUT" "$@" || echo "pilot-sim: the report's $1 event was not recorded" >&3; }

# The tested releases, from aicrew's supported set.
tested() {
  python3 -c 'import json,sys; r=json.load(open(sys.argv[1]))["components"][sys.argv[2]]["ranges"]; print(r[-1]["tested"])' \
    "$ROOT/internal/agent/supported.json" "$1"
}
PILOTSIM_AIMEM_VERSION=$(tested aimem)
PILOTSIM_AISKILLS_VERSION=$(tested ai-skills)
# The client the members' image installs (aicrew-simclient prints it).
PILOTSIM_CLIENT_VERSION=$(tested claude)
# The members' own aimem: the tested one, or for -below-minimum the pinned
# start's, below the minimum (the hub keeps the tested one, as a team's hub
# is upgraded first).
PILOTSIM_MEMBER_AIMEM_VERSION=$PILOTSIM_AIMEM_VERSION
if [ -n "$BELOW" ]; then
  below=$("$SIMUPGRADE" below-minimum) || { echo "pilot-sim: simupgrade below-minimum" >&2; rm -rf "$TOOLS"; exit 2; }
  read -r PREVIOUS PILOTSIM_MEMBER_AIMEM_VERSION <<<"$below"
fi
export PILOTSIM_STAGE=$STAGE PILOTSIM_AIMEM_VERSION PILOTSIM_AISKILLS_VERSION PILOTSIM_MEMBER_AIMEM_VERSION

dc() { docker compose -f "$COMPOSE" "$@"; }
step() { printf '==> %s\n' "$*"; }

# ---- staging -----------------------------------------------------------------
stage() {
  rm -rf "$STAGE"
  mkdir -p "$STAGE"
  cp -r "$SIM/ca" "$SIM/hub" "$SIM/aicrewd" "$SIM/member" "$SIM/stub" "$SIM/proxy" "$STAGE/"
  # The images install from prebuilt/ (this tree), or, for -upgrade, from
  # export/ (the previous release): the other stays empty. -upgrade keeps
  # this tree's build and installers in upgrade/, which the runner copies
  # into the containers in place of a download.
  mkdir -p "$STAGE/aicrewd/export" "$STAGE/member/export" "$STAGE/hub/aimem-release"
  local arch tree=$STAGE
  arch=$(docker version --format '{{.Server.Arch}}')
  [ -z "$UPGRADE" ] || tree=$STAGE/upgrade
  mkdir -p "$STAGE/aicrewd/prebuilt" "$STAGE/member/prebuilt" "$tree/aicrewd/prebuilt" "$tree/member/prebuilt"
  build() { (cd "$ROOT" && GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -trimpath -o "$1" "$2"); }
  step "building this tree's binaries (linux/$arch)"
  build "$tree/aicrewd/prebuilt/aicrewd" ./cmd/aicrewd
  build "$tree/aicrewd/prebuilt/aicrew" ./cmd/aicrew
  build "$tree/member/prebuilt/aicrew-agent" ./cmd/aicrew-agent
  # What Go stamped in it: the version line its members print (bringup.py versions).
  go version -m "$tree/member/prebuilt/aicrew-agent" > "$OUT/agent-build.txt" || fail "go version -m of the staged aicrew-agent"
  build "$tree/member/prebuilt/aicrew" ./cmd/aicrew
  build "$STAGE/member/claude" ./e2e/pilotsim/cmd/aicrew-simclient
  build "$STAGE/ca/simca" ./e2e/pilotsim/cmd/simca
  build "$STAGE/stub/simstub" ./e2e/pilotsim/cmd/simstub
  build "$STAGE/proxy/simproxy" ./e2e/pilotsim/cmd/simproxy
  (cd "$tree/member/prebuilt" && sha256sum aicrew-agent aicrew > SHA256SUMS)
  cp "$ROOT/install-aicrewd.sh" "$STAGE/aicrewd/"
  cp "$ROOT/boot.sh" "$STAGE/member/"
  if [ -n "$UPGRADE" ]; then
    cp "$ROOT/install-aicrewd.sh" "$tree/aicrewd/"
    cp "$ROOT/boot.sh" "$tree/member/"
    export_previous "$arch"
  fi
  step "fetching aimem v$PILOTSIM_AIMEM_VERSION and its install-hub.sh (the installer checks the asset in sim-aimem)"
  local base="https://github.com/BlackVS/aimem/releases/download/v$PILOTSIM_AIMEM_VERSION"
  curl -fsSL "$base/aimem-linux-$arch" -o "$STAGE/hub/aimem-release/aimem-linux-$arch"
  curl -fsSL "$base/SHA256SUMS" -o "$STAGE/hub/aimem-release/SHA256SUMS"
  curl -fsSL "https://raw.githubusercontent.com/BlackVS/aimem/v$PILOTSIM_AIMEM_VERSION/install-hub.sh" \
    -o "$STAGE/hub/install-hub.sh"
  # The ai-skills release the hub's administrator imports (the hub serves
  # it to the members, whose join installs it), checked here as aimem's
  # import checks it again.
  step "fetching ai-skills v$PILOTSIM_AISKILLS_VERSION's release archive for the hub's import"
  local skills="https://github.com/BlackVS/aiskills/releases/download/v$PILOTSIM_AISKILLS_VERSION"
  mkdir -p "$STAGE/aiskills"
  curl -fsSL "$skills/aiskills-$PILOTSIM_AISKILLS_VERSION.tar.gz" -o "$STAGE/aiskills/aiskills-$PILOTSIM_AISKILLS_VERSION.tar.gz"
  curl -fsSL "$skills/SHA256SUMS" -o "$STAGE/aiskills/SHA256SUMS"
  (cd "$STAGE/aiskills" && sha256sum --ignore-missing -c SHA256SUMS >/dev/null) ||
    { echo "pilot-sim: the ai-skills archive does not match its SHA256SUMS" >&2; exit 2; }
}

# export_previous ARCH: the previous release's assets, as its installers
# download them, laid out as an aiforge export (format 1) in both image
# contexts, with the tested aimem release beside it as an export holds it
# (the members' check after the upgrade names it in its instruction when
# their aimem is below the minimum). The installers check every file
# against the release's SHA256SUMS; nothing of the release is built here.
export_previous() {
  local base="https://github.com/BlackVS/aicrew/releases/download/$PREVIOUS" dir=$STAGE/export a
  local aimem="https://github.com/BlackVS/aimem/releases/download/v$PILOTSIM_AIMEM_VERSION"
  step "fetching aicrew $PREVIOUS's release assets as an aiforge export (the release the scenario upgrades from)"
  mkdir -p "$dir/aicrew/$PREVIOUS" "$dir/aimem/v$PILOTSIM_AIMEM_VERSION"
  for a in SHA256SUMS install-aicrewd.sh boot.sh "aicrewd-linux-$1" "aicrew-linux-$1" "aicrew-agent-linux-$1"; do
    curl -fsSL "$base/$a" -o "$dir/aicrew/$PREVIOUS/$a" ||
      fail "aicrew $PREVIOUS: its release asset $a could not be downloaded ($base/$a)"
  done
  for a in SHA256SUMS boot.sh install.sh aimem-opencode.ts "aimem-linux-$1"; do
    curl -fsSL "$aimem/$a" -o "$dir/aimem/v$PILOTSIM_AIMEM_VERSION/$a" ||
      fail "aimem v$PILOTSIM_AIMEM_VERSION: its release asset $a could not be downloaded ($aimem/$a)"
  done
  printf 'aiforge-export 1\naicrew %s\naimem v%s\n' "$PREVIOUS" "$PILOTSIM_AIMEM_VERSION" > "$dir/MANIFEST"
  cp -r "$dir/." "$STAGE/aicrewd/export/"
  cp -r "$dir/." "$STAGE/member/export/"
  # Whether the release's join takes --reviewer (v0.11.4 on) is read from
  # its own usage, not from a version: a later release keeps the flag.
  # The binary runs here, so it is checked against the release's
  # SHA256SUMS first, as its installers check it in the containers.
  local agent="$dir/aicrew/$PREVIOUS/aicrew-agent-linux-$1" usage
  (cd "$dir/aicrew/$PREVIOUS" && grep " \*\{0,1\}aicrew-agent-linux-$1\$" SHA256SUMS | sha256sum -c --status) ||
    fail "aicrew $PREVIOUS: aicrew-agent-linux-$1 does not match its SHA256SUMS"
  chmod +x "$agent"
  usage=$("$agent" join --help 2>&1) || true
  case $usage in
    *"usage: aicrew-agent join"*) ;;
    *) fail "aicrew $PREVIOUS: its aicrew-agent printed no join usage" ;;
  esac
  case $usage in *"--reviewer HOST=ACCOUNT"*) PREVIOUS_REVIEWER=1 ;; esac
}

# ---- failure and teardown ----------------------------------------------------
collect() {
  mkdir -p "$LOGS"
  local s
  for s in $(dc ps -a --services 2>/dev/null || true); do
    dc logs --no-color "$s" > "$LOGS/$s.log" 2>&1 || true
  done
}
fail() {
  # In a command substitution, leave the report to the script itself.
  [ "$BASHPID" = "$$" ] || exit 1
  trap - ERR
  trap '' TERM
  stop_watchdog
  local what="$*"
  [ ! -s "$STOPPED" ] || what="the run was stopped at $(cat "$STOPPED")"
  ev fail scenario="$SCENARIO" what="$what"
  echo "pilot-sim: FAILED${SCENARIO:+ in $SCENARIO}: $what" >&3
  collect
  dc ps -a >&3 2>&1 || true
  local s
  for s in $(dc ps -a --services 2>/dev/null || true); do
    echo "---- $s (last 40 lines; all in $LOGS/$s.log)" >&3
    tail -n 40 "$LOGS/$s.log" >&3 || true
  done
  # A turn's own error is in its record, not in serve's log: a worker's
  # turn without the toolchain says which step is missing there.
  for s in coordinator worker indep; do
    echo "---- sim-$s: the last turn errors (logs/turns.jsonl)" >&3
    dc exec -T -u member "sim-$s" sh -c 'jq -r "select((.error // \"\") != \"\") | .error" $1/logs/turns.jsonl 2>/dev/null | tail -n 3' sh "$(mhome "$s")" >&3 2>/dev/null || true
  done
  exit 1
}
# homes: each member home's docs, logs and state (no credential lives there).
homes() {
  local role
  for role in coordinator worker indep; do
    mkdir -p "$OUT/homes/$role"
    dc exec -T -u member "sim-$role" sh -c 'cd "$1" && find docs logs state -type f 2>/dev/null | tar -cf - -T -' sh "$(mhome "$role")" \
      2>/dev/null | tar -C "$OUT/homes/$role" -xf - 2>/dev/null || true
  done
}
# ---- the project's own Docker resources (docs/E2E-PILOT-SIM.md, "On a shared Docker host")
# DOCKER_PROJECT is compose.yaml's `name`, which the stack's containers, volumes
# and network carry as their compose project label. The checks below read
# only what carries it, or what the stack's own containers mount, never the
# host's whole list.
DOCKER_PROJECT=pilotsim
OWN_VOLUMES=$OUT/own-volumes.txt
# own_volumes: every volume a container of the stack mounts carries the
# project's label, so none of them is anonymous; their names are recorded
# for the check after the teardown.
own_volumes() {
  local id ids mounts name dest vol bad=""
  : > "$OWN_VOLUMES"
  ids=$(dc ps -aq) || fail "the stack's containers could not be listed for the volume check"
  for id in $ids; do
    mounts=$(docker inspect -f '{{$n := .Name}}{{range .Mounts}}{{if eq .Type "volume"}}{{$n}} {{.Destination}} {{.Name}}{{println}}{{end}}{{end}}' "$id") ||
      fail "the mounts of container $id could not be read for the volume check"
    while read -r name dest vol; do
      [ -n "$vol" ] || continue
      echo "$vol" >> "$OWN_VOLUMES"
      [ "$(docker volume inspect -f '{{index .Labels "com.docker.compose.project"}}' "$vol" 2>/dev/null)" = "$DOCKER_PROJECT" ] ||
        bad="$bad ${name#/}:$dest"
    done <<<"$mounts"
  done
  sort -u -o "$OWN_VOLUMES" "$OWN_VOLUMES"
  [ -z "$bad" ] || fail "a volume of the stack carries no project label (an anonymous volume):$bad; name it in compose.yaml"
}
# leftovers: after the teardown, what is still there of the project's own:
# containers, volumes and networks with its label, and the volumes the run
# recorded. One line each. It runs inside $( ) without errexit, so each
# listing returns on its own failure: a list that could not be read is not
# an empty one.
leftovers() {
  docker ps -aq --filter "label=com.docker.compose.project=$DOCKER_PROJECT" | sed 's/^/container /' || return
  docker volume ls -q --filter "label=com.docker.compose.project=$DOCKER_PROJECT" | sed 's/^/volume /' || return
  docker network ls -q --filter "label=com.docker.compose.project=$DOCKER_PROJECT" | sed 's/^/network /' || return
  local vol
  [ -s "$OWN_VOLUMES" ] || return 0
  while read -r vol; do
    ! docker volume inspect "$vol" >/dev/null 2>&1 || echo "volume $vol"
  done < "$OWN_VOLUMES"
}
finish() {
  local code=$?
  set +e
  trap - ERR
  trap '' TERM
  stop_watchdog
  collect
  homes
  # The teardown and its check come before the report's end event, so that
  # a run that leaves something of its own ends with a failing code there too.
  if [ -z "$KEEP" ]; then
    dc down -v --remove-orphans >/dev/null 2>&1 || true
    local left
    if ! left=$(leftovers | sort -u); then
      echo "pilot-sim: FAILED: the project's own resources could not be listed after the teardown" >&3
      ev fail scenario="$SCENARIO" what="the project's own resources could not be listed after the teardown"
      code=1
    elif [ -n "$left" ]; then
      echo "pilot-sim: FAILED: the teardown left the project's own resources:" >&3
      echo "$left" | sed 's/^/  /' >&3
      ev fail scenario="$SCENARIO" what="the teardown left the project's own resources"
      code=1
    fi
  fi
  ev end code="$code"
  if ! "$SIMREPORT" write "$OUT" "$KNOWN_DIR/secrets"; then
    echo "pilot-sim: the report ($OUT/report.jsonl) could not be written" >&3
    [ "$code" != 0 ] || code=1
  fi
  rm -rf "$KNOWN_DIR" "$TOOLS"
  if [ -n "$KEEP" ]; then
    # Each value shell-quoted, so the printed commands can be pasted as they
    # are, also for an output directory or a checkout with spaces.
    local dcq
    printf -v dcq 'PILOTSIM_STAGE=%q PILOTSIM_AIMEM_VERSION=%q PILOTSIM_MEMBER_AIMEM_VERSION=%q PILOTSIM_AISKILLS_VERSION=%q docker compose -f %q' \
      "$STAGE" "$PILOTSIM_AIMEM_VERSION" "$PILOTSIM_MEMBER_AIMEM_VERSION" "$PILOTSIM_AISKILLS_VERSION" "$COMPOSE"
    echo "pilot-sim: -keep: the stack is still up; inspect it with:" >&3
    echo "  $dcq ps" >&3
    echo "pilot-sim: remove it, with its volumes, with:" >&3
    echo "  $dcq down -v --remove-orphans" >&3
  fi
  exit "$code"
}

# memory_check: the host's available memory against what a run needs
# (docs/E2E-PILOT-SIM.md, "A dedicated host"): the compose services' limits
# and the Go build beside them. AICREW_SIM_IGNORE_MEMORY=1 runs anyway.
SIM_MIN_AVAILABLE_MIB=4096
memory_check() {
  local avail
  avail=$(awk '/^MemAvailable:/ {print int($2 / 1024)}' /proc/meminfo 2>/dev/null || true)
  if [ -n "$avail" ] && [ "$avail" -ge "$SIM_MIN_AVAILABLE_MIB" ]; then
    return 0
  fi
  local what="no MemAvailable in /proc/meminfo"
  [ -z "$avail" ] || what="$avail MiB available"
  if [ "${AICREW_SIM_IGNORE_MEMORY:-}" = 1 ]; then
    step "the host has $what; a run needs $SIM_MIN_AVAILABLE_MIB MiB, and AICREW_SIM_IGNORE_MEMORY=1 runs it anyway"
    return 0
  fi
  echo "pilot-sim: the host has $what; a run needs $SIM_MIN_AVAILABLE_MIB MiB (AICREW_SIM_IGNORE_MEMORY=1 runs it anyway)" >&2
  exit 2
}

# ---- the bounds ------------------------------------------------------------------
# begin NAME SECONDS: the scenario NAME starts, bounded to SECONDS, and the
# one before it ended green. The watchdog reads the bound from BOUND.
SCENARIO=
BOUND=$TOOLS/bound
STOPPED=$TOOLS/stopped
begin() {
  local name=$1 secs=$2 hang=
  case $HANG in "$name") hang=1 ;; "$name":*) hang=1 secs=${HANG#*:} ;; esac
  [ -z "$SCENARIO" ] || ev scenario_end name="$SCENARIO" result=PASS
  SCENARIO=$name
  echo "$(($(date +%s) + secs)) $name $secs" > "$BOUND"
  ev scenario_start name="$name" bound_seconds="$secs"
  if [ -n "$hang" ]; then
    step "AICREW_SIM_HANG=$HANG: scenario $name hangs in sim-aicrewd until its bound of ${secs}s"
    dc exec -T sim-aicrewd sleep 86400
  fi
}
# descendants PID SKIP: the processes under PID, except SKIP and those under it.
descendants() {
  local c
  for c in $(ps -o pid= --ppid "$1" 2>/dev/null); do
    [ "$c" = "$2" ] && continue
    echo "$c"
    descendants "$c" "$2"
  done
}
# watchdog: at the open scenario's bound, it names the bound in
# STOPPED and stops the runner's commands; the runner then fails. Compose
# is left to the runner's teardown, which keeps it under -keep.
watchdog() {
  trap - ERR EXIT TERM
  set +eE
  local now end name secs why pids
  while sleep 2; do
    kill -0 "$MAIN" 2>/dev/null || exit 0
    now=$(date +%s) why=
    if read -r end name secs < "$BOUND" 2>/dev/null && [ "$now" -ge "$end" ]; then
      why="scenario $name's bound of ${secs}s"
    fi
    [ -n "$why" ] || continue
    echo "$why" > "$STOPPED"
    kill -TERM "$MAIN" 2>/dev/null
    pids=$(descendants "$MAIN" "$BASHPID")
    # shellcheck disable=SC2086 # one PID per word
    [ -z "$pids" ] || kill -TERM $pids 2>/dev/null
    sleep 5
    pids=$(descendants "$MAIN" "$BASHPID")
    # shellcheck disable=SC2086 # one PID per word
    [ -z "$pids" ] || kill -KILL $pids 2>/dev/null
    exit 0
  done
}
WATCHDOG=
stop_watchdog() {
  [ -z "$WATCHDOG" ] || kill "$WATCHDOG" 2>/dev/null || true
  WATCHDOG=
}

# waitfor WHAT SECONDS CMD...: runs CMD until it succeeds, at most SECONDS.
waitfor() {
  local what=$1 limit=$2 i
  shift 2
  for ((i = 0; i < limit; i += 2)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  fail "$what did not happen within ${limit}s"
}

# ---- the parties' commands -----------------------------------------------------
# The hub's admin, on the hub's host.
hub() { dc exec -T -u aimem -e HOME=/home/aimem -e PATH=/home/aimem/.local/bin:/usr/bin:/bin sim-aimem "$@"; }
identity() {
  hub aimem identity "$@" --hub https://sim-aimem:8440 --admin-token-file /home/aimem/admin.token \
    --hub-ca-file /sim/tls/ca.pem
}
# The operator, on aicrewd's host.
OPS_HOME=/home/sessiond
op() {
  dc exec -T -u sessiond -e HOME=$OPS_HOME -e PATH=$OPS_HOME/aicrew/bin:/usr/local/bin:/usr/bin:/bin \
    -e AICREW_URL=https://sim-aicrewd:9443 \
    -e AICREW_TLS_TRUST_MODE=spki_sha256 -e "AICREW_TLS_TRUST_VALUE=$PIN_SIM_AICREWD" \
    -e AICREW_OPERATOR_TOKEN_FILE=$OPS_HOME/aicrew/etc/operator.token sim-aicrewd "$@"
}
# into SERVICE USER PATH: standard input into an owner-only file there. The
# runner keeps what it moves in KNOWN_DIR, owner only, for case F7's scan of
# the run for its secrets, and removes it when the run ends.
KNOWN_DIR=$OUT/.known
rm -rf "$KNOWN_DIR"
(umask 077 && mkdir -p "$KNOWN_DIR" && : > "$KNOWN_DIR/secrets")
into() {
  local f
  f=$(mktemp "$KNOWN_DIR/in.XXXXXX")
  cat > "$f"
  { cat "$f"; echo; } >> "$KNOWN_DIR/secrets"
  dc exec -T -u "$2" "$1" sh -c 'umask 077 && cat > "$1"' sh "$3" < "$f"
  rm -f "$f"
}
# px PROXY ARGS...: simproxy in sim-px-PROXY, where its control API listens.
px() { dc exec -T "sim-px-$1" simproxy "${@:2}"; }
gitea() { dc exec -T -u git sim-gitea gitea --config /data/gitea/conf/app.ini "$@"; }
json_field() { python3 -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }

# ---- docs/BRING-UP.md's lines ---------------------------------------------------
# The runner runs the document's command lines as the document writes them,
# read by their markers (e2e/docsteps), with the placeholders filled in;
# each step it ran is recorded in OUT/docsteps.ran, and a full run checks
# at its end that it ran every step its scenario declares
# (e2e/docsteps/scenarios.json). Where the simulation differs from the
# document, docs/E2E-PILOT-SIM.md says how and why ("Where the simulation
# differs from the document").
#
# Each "Check:" sentence of the document has a check marker, and
# e2e/docsteps/checks.json names the scenarios that assert it: the runner
# records a check in OUT/checks.ran once its assertion held, and a full run
# checks at its end that it asserted every check its scenario declares.
# The upgrade scenarios bring the team up with the previous release, which
# the document does not describe: there only the hub's aimem and the
# upgrade's rerun of join, this tree's, are checked.
# docline ID [docstep options]: step ID's line, filled in.
docline() { "$DOCSTEP" line -doc "$ROOT/docs/BRING-UP.md" -id "$@"; }
# doc RUNNER DIR ID [docstep options]: step ID's line run by RUNNER (op,
# hub) in DIR, its output on stdout.
doc() {
  local runner=$1 dir=$2 id=$3 line
  shift 3
  line=$(docline "$id" "$@") || fail "docs/BRING-UP.md: no line for step $id"
  "$runner" sh -c 'cd "$1" && eval "$2"' sh "$dir" "$line" || return
  echo "$id" >> "$OUT/docsteps.ran"
}
# asserted ID...: the document's checks ID held in this run (OUT/checks.ran).
asserted() { printf '%s\n' "$@" >> "$OUT/checks.ran"; }
# mhome ROLE: the member's home, join's default for its label
# (~/aicrew/agents/LABEL); sim-indep's label is independent.
mhome() {
  local label=$1
  [ "$label" != indep ] || label=independent
  echo "/home/member/aicrew/agents/$label"
}
# member_doc ROLE ID [docstep options]: step ID's line, as the member's
# input file /sim/in/ID.line for member.sh.
member_doc() {
  local role=$1 id=$2
  shift 2
  docline "$id" "$@" | dc exec -T -u member "sim-$role" sh -c 'cat > "$1"' sh "/sim/in/$id.line" ||
    fail "docs/BRING-UP.md: step $id for sim-$role"
}
# member_reports ROLE: what the member's document lines printed (doclines.sh
# keeps each in /sim/in/ID.out): the versions of step 5 and join's report
# of step 6; then its check as text, which says what its --json said
# (mcheck, before this), with no warning naming the project and each
# project verified.
member_reports() {
  local role=$1 d=$OUT/lines-$1 id
  mkdir -p "$d"
  for id in agent-version aimem-version client-version join; do
    dc exec -T -u member "sim-$role" cat "/sim/in/$id.out" > "$d/$id.out" || fail "sim-$role: what step $id printed"
  done
  python3 "$SIM/bringup.py" versions "$d" "$PILOTSIM_MEMBER_AIMEM_VERSION" "$PILOTSIM_CLIENT_VERSION" "$PILOTSIM_BUILD_COMMIT" \
    "$OUT/agent-build.txt" ||
    fail "sim-$role: the versions of step 5 ($d)"
  dc exec -T -u member "sim-$role" ls "$(mhome "$role")/.claude/skills" > "$d/skills.txt" ||
    fail "sim-$role: the skills in its home"
  python3 "$SIM/bringup.py" join "$d/join.out" sim-gitea:3000 "sim-$role" "$PROJECT" "$d/skills.txt" \
    "$PILOTSIM_AISKILLS_VERSION" ||
    fail "sim-$role: join's report ($d/join.out, the home's skills $d/skills.txt)"
  mcheck_text "$role" > "$d/check.txt" || fail "aicrew-agent check is not green in sim-$role (report: $d/check.txt)"
  # The project and repository the hub was given, with write access ("the hub" below).
  python3 "$SIM/bringup.py" same "$d/check.txt" "$OUT/check-$role.json" "$PROJECT" "$REPO_URL" sim-gitea:3000 "sim-$role" write ||
    fail "sim-$role: check's text and its --json ($d/check.txt, $OUT/check-$role.json)"
}
# mcheck_text ROLE: the document's check as a person runs it, in the
# member's home; check's own exit code.
mcheck_text() {
  local line
  line=$(docline check -set "HOME=$(mhome "$1")") || fail "docs/BRING-UP.md: no line for step check"
  dc exec -T -u member "sim-$1" sh -c "$line"
}
# mcheck ROLE: the document's check with its --json, in the member's home;
# check's own exit code.
mcheck() {
  local line rc=0
  line=$(docline check -set "HOME=$(mhome "$1")" -add --json) || fail "docs/BRING-UP.md: no line for step check"
  dc exec -T -u member "sim-$1" sh -c "$line" || rc=$?
  [ "$rc" != 0 ] || echo check >> "$OUT/docsteps.ran"
  return "$rc"
}
# mrejoin ROLE: the document's rerun of join on the member's linked home,
# which refreshes its layout and files; no service, as in member.sh.
mrejoin() {
  local line
  line=$(docline join-rerun -set "HOME=$(mhome "$1")") || fail "docs/BRING-UP.md: no line for step join-rerun"
  dc exec -T -u member -e AICREW_NO_SERVICE=1 "sim-$1" sh -c "$line" > "$OUT/rejoin-$1.txt" 2>&1 ||
    fail "aicrew-agent join --home on sim-$1's linked home ($OUT/rejoin-$1.txt)"
  echo join-rerun >> "$OUT/docsteps.ran"
}
# mupgrade_join ROLE: the document's rerun of join in an upgrade, on the
# member's home, with its JSON report in $OUT/upgrade-join-ROLE.json (its
# progress lines in .txt); no
# service, as in member.sh. What the report should say is derived from the
# home's files before and after the rerun (rerun.py,
# $OUT/upgrade-join-ROLE.before and .after), by the rules rerun.py's
# docstring names with their source in the product.
mupgrade_join() {
  local line rev=()
  home_files "$1" > "$OUT/upgrade-join-$1.before" || fail "sim-$1: the home's files before the rerun of join"
  # A previous release whose join predates --reviewer joined the
  # coordinator without it, which the launcher's check on Gitea needs
  # (BRING-UP.md, step 6); one that has it already gave it.
  [ "$1" != coordinator ] || rev=(-add "--reviewer FORGE_HOST=ACCOUNT" -set FORGE_HOST=sim-gitea:3000 -set ACCOUNT=sim-hands)
  line=$(docline join-upgrade -set "HOME=$(mhome "$1")" "${rev[@]}") || fail "docs/BRING-UP.md: no line for step join-upgrade"
  dc exec -T -u member -e AICREW_NO_SERVICE=1 "sim-$1" sh -c "$line" > "$OUT/upgrade-join-$1.json" 2> "$OUT/upgrade-join-$1.txt" ||
    fail "the upgrade's rerun of join on sim-$1 ($OUT/upgrade-join-$1.json, $OUT/upgrade-join-$1.txt)"
  echo join-upgrade >> "$OUT/docsteps.ran"
  home_files "$1" > "$OUT/upgrade-join-$1.after" || fail "sim-$1: the home's files after the rerun of join"
  python3 "$SIM/rerun.py" "$OUT/upgrade-join-$1.json" "$OUT/upgrade-join-$1.before" "$OUT/upgrade-join-$1.after" ||
    fail "sim-$1: the upgrade's rerun of join reported other changes than the home's files show ($OUT/upgrade-join-$1.json)"
  asserted rerun-after-upgrade
}
# home_files ROLE: the digests of the member home's own files, as sha256sum
# prints them, leaving out its clones, worktrees, credentials, logs and
# state.
home_files() {
  dc exec -T -u member "sim-$1" sh -c 'cd "$1" && find . \( -path ./repos -o -path ./worktrees -o -path ./creds -o -path ./logs -o -path ./state \) -prune -o -type f -print0 | sort -z | xargs -0 sha256sum' sh "$(mhome "$1")"
}
# The per-operation files, by operation, as aimem 0.21.0 to 0.23.0's
# `peer provision` wrote them (docs/DEVELOPMENT.md, "Binding a hub").
PEROP_FILES="identity.redeem:aimem-redeem.token reservation.read:aimem-read.token team.register:aimem-team-register.token
team.read:aimem-team-read.token board.read:aimem-board-read.token review.read:aimem-review-read.token"
# standin_binding (the upgrade runs): the directory a hub provisioned
# before aimem 0.24.0 left, which the release the run starts from reads.
# The tested aimem's provision writes one peer credential only, so the run
# registers the peer and issues one credential for each operation into its
# file, then writes aimem-hub-id. A stand-in for an older hub's
# provisioning, not an operator step (docs/E2E-PILOT-SIM.md, "Where the
# simulation differs from the document").
standin_binding() {
  local pair hid
  identity peer register aicrew-service --endpoint https://sim-px-peer:9443/v1/crew/introspect \
    --peer-trust-pin "$PIN_SIM_AICREWD" >/dev/null || fail "the stand-in binding: aimem identity peer register"
  hub sh -c 'umask 077 && mkdir -p /home/aimem/peer' || fail "the stand-in binding: the directory"
  for pair in $PEROP_FILES; do
    identity cred issue aicrew-service --operation "${pair%%:*}" --expires 30d --output "/home/aimem/peer/${pair#*:}" \
      >/dev/null || fail "the stand-in binding: aimem identity cred issue --operation ${pair%%:*}"
  done
  hid=$(identity peer list | sed -n 's/^aicrew-service  enabled  hub \([0-9a-f-]*\)$/\1/p')
  [ -n "$hid" ] || fail "the stand-in binding: aimem identity peer list names no hub ID for aicrew-service"
  hub sh -c 'umask 077 && printf "%s\n" "$1" > /home/aimem/peer/aimem-hub-id' sh "$hid" ||
    fail "the stand-in binding: aimem-hub-id"
}
# gate_binding WHEN: aicrew gate --json for the cycle's attempt into
# $OUT/upgrade-gate-WHEN.json, and its board gates as they are before or
# after the binding's move (bringup.py gatebinding). The pull request is
# open at the accepted head, so the board's gates are read; the answer is
# not merge, since the hub merges on GitHub only. Before the move the check
# also reads the hub entry the start release's `aicrew hub add` wrote
# ($OUT/upgrade-aicrewd-before.json, file names only): G8 says that the
# binding has no review.read credential only when that entry names no
# review.read file, as before v0.12.0.
gate_binding() {
  local rc=0 attempt config=()
  store_copy "$OUT/upgrade-gate-store" || fail "a copy of aicrewd's store for the gate"
  attempt=$(python3 "$SIM/cycle.py" attempt "$OUT/upgrade-gate-store" "$TASK") ||
    fail "cycle $CYCLE's task $TASK has no attempt in aicrewd's store"
  if [ "$1" = before ]; then
    op cat $OPS_HOME/aicrew/etc/aicrewd.json > "$OUT/upgrade-aicrewd-before.json" ||
      fail "aicrewd.json before the binding's move"
    config=("$OUT/upgrade-aicrewd-before.json")
  fi
  op aicrew gate --json "$attempt" > "$OUT/upgrade-gate-$1.json" 2> "$OUT/upgrade-gate-$1.txt" || rc=$?
  case $rc in 0 | 3 | 4) ;; *) fail "aicrew gate $attempt exited $rc ($OUT/upgrade-gate-$1.txt)" ;; esac
  python3 "$SIM/bringup.py" gatebinding "$OUT/upgrade-gate-$1.json" "$1" "${config[@]}" ||
    fail "aicrew gate $attempt $1 the binding's move ($OUT/upgrade-gate-$1.json)"
}
# move_binding (the second cycle's review hold, AT_REVIEW): after the
# upgrade, the hub's binding moves to one peer
# credential as docs/DEVELOPMENT.md ("Moving a hub to one peer credential")
# and docs/MERGE-RULE.md tell the operator: the rerun of `aimem identity
# peer provision` with the same arguments, which writes aimem-peer.token
# beside the per-operation files, that file carried to aicrewd's host,
# `aicrew hub add` with the entry's flags, and a restart of aicrewd. The
# gate is read before and after; it reads the board only with a forge
# identity, which the operator sets first (DEVELOPMENT.md, "The hub's forge
# identities"). On Gitea the merge job leaves every pull request for a
# person all the same (forge_kind).
move_binding() {
  local since
  # cycle.py's audit check allows the move's operator calls from here on.
  export PILOTSIM_BINDING_MOVED=1
  step "the binding's move: the forge identity, the gate before, provision again, hub add, the restart, the gate after"
  op aicrew forge-identity set --project "$PROJECT" --forge gitea --host sim-gitea:3000 --kind token \
    --account operator --secret-file $OPS_HOME/forge-operator.token > "$OUT/upgrade-forge-identity.txt" 2>&1 ||
    fail "aicrew forge-identity set ($OUT/upgrade-forge-identity.txt)"
  # The warning comes from this tree's aicrewd alone: the release the run
  # started from has no such line, so any in the log is the upgraded one's.
  dc logs --no-color sim-aicrewd > "$OUT/upgrade-aicrewd-unmoved.log" 2>&1 || fail "aicrewd's log before the move"
  grep -qF 'no task.read credential' "$OUT/upgrade-aicrewd-unmoved.log" ||
    fail "the upgraded aicrewd did not warn that the per-operation binding has no task.read credential ($OUT/upgrade-aicrewd-unmoved.log)"
  gate_binding before
  identity peer provision aicrew-service --endpoint https://sim-px-peer:9443/v1/crew/introspect \
    --peer-trust-pin "$PIN_SIM_AICREWD" --output-dir /home/aimem/peer --expires 30d > "$OUT/upgrade-provision.txt" 2>&1 ||
    fail "the rerun of aimem identity peer provision ($OUT/upgrade-provision.txt)"
  grep -qF 'are not read once the team service uses aimem-peer.token' "$OUT/upgrade-provision.txt" ||
    fail "the rerun of provision did not name the per-operation files ($OUT/upgrade-provision.txt)"
  hub tar -C /home/aimem/peer -cf - aimem-peer.token |
    dc exec -T -u root sim-aicrewd sh -c 'umask 077 && tar -C /home/sessiond/peer -xf - && chown sessiond:sessiond /home/sessiond/peer/aimem-peer.token' ||
    fail "aimem-peer.token to aicrewd's host"
  hub rm -rf /home/aimem/peer
  op aicrew hub add main --config $OPS_HOME/aicrew/etc/aicrewd.json --base-url https://sim-px-hub:8440 \
    --tls-trust-mode spki_sha256 --tls-trust-value "$PIN_SIM_AIMEM" --cred-dir $OPS_HOME/peer > "$OUT/upgrade-hub-add.txt" 2>&1 ||
    fail "aicrew hub add with aimem-peer.token ($OUT/upgrade-hub-add.txt)"
  grep -qF 'per-operation files in the directory are not used' "$OUT/upgrade-hub-add.txt" ||
    fail "aicrew hub add did not say that the per-operation files are not used ($OUT/upgrade-hub-add.txt)"
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  dc restart sim-aicrewd >/dev/null
  waitfor "aicrewd's restart after the move" 120 op curl -fs --cacert /sim/tls/ca.pem https://sim-aicrewd:9443/healthz
  dc logs --no-color --since "$since" sim-aicrewd > "$OUT/upgrade-aicrewd-moved.log" 2>&1 ||
    fail "aicrewd's log after the move"
  if grep -qF 'no task.read credential' "$OUT/upgrade-aicrewd-moved.log"; then
    fail "aicrewd still warns that the binding has no task.read credential after the move ($OUT/upgrade-aicrewd-moved.log)"
  fi
  gate_binding after
  ev observation task="$TASK" what="the hub's binding moved from the per-operation files to one peer credential (provision again, hub add, restart); aicrew gate reads the board's gates without the binding's sentences"
}
# upgraded_delivery: after the upgrade, the cycle's delivery is the
# coordinator's launcher's, on the guidance and settings the rerun wrote:
# the launcher logged the confirmed delivery of #PULL, the stand-in ran no
# check of it, and the coordinator's turn settings deny edits of the skills
# (anchored at the home with ./, as turn settings are). The stand-in
# records each run of its check in the handoff before the verdict
# (aicrew-simclient's checkRecord), so the handoff is read first and a
# record of #PULL, whatever that check answered, fails the step.
upgraded_delivery() {
  local h doc
  h=$(mhome coordinator)
  dc logs --no-color sim-coordinator 2>&1 | grep -F 'msg="the delivery is confirmed"' |
    grep -qF "pull=https://sim-gitea:3000/operator/pilot/pulls/$PULL" ||
    fail "cycle $CYCLE: the coordinator's launcher logged no confirmed delivery of #$PULL after the upgrade"
  doc=$(dc exec -T -u member sim-coordinator cat "$h/docs/HANDOFF.md") ||
    fail "cycle $CYCLE: the upgraded coordinator's docs/HANDOFF.md could not be read"
  case $doc in
    *"verify-delivery run for https://sim-gitea:3000/operator/pilot/pulls/$PULL."*)
      fail "cycle $CYCLE: the stand-in coordinator ran the delivery check of #$PULL after the upgrade" ;;
  esac
  dc exec -T -u member sim-coordinator grep -qF "Your launcher takes this step itself" "$h/docs/ROLES.md" ||
    fail "cycle $CYCLE: the upgraded coordinator's docs/ROLES.md is not this tree's guidance"
  dc exec -T -u member sim-coordinator grep -qF 'Edit(./.claude/skills/**)' "$h/.claude/turn-settings-coordinator.json" ||
    fail "cycle $CYCLE: the upgraded coordinator's turn settings do not deny edits of the skills"
  ev observation task="$TASK" what="after the upgrade and the rerun of join, the coordinator's launcher confirmed the delivery of #$PULL; the stand-in ran no check, and the home has this tree's guidance and turn settings"
}
# docsteps_verify SCENARIO: the run executed every step SCENARIO declares;
# the members' own runs are in their containers.
docsteps_verify() {
  local role
  for role in coordinator worker indep; do
    dc exec -T -u member "sim-$role" sh -c 'cat "$HOME/docsteps.ran" 2>/dev/null || true' >> "$OUT/docsteps.ran"
  done
  "$DOCSTEP" verify -scenarios "$ROOT/e2e/docsteps/scenarios.json" -scenario "$1" -ran "$OUT/docsteps.ran" ||
    fail "the run did not execute every docs/BRING-UP.md step scenario $1 declares"
  "$DOCSTEP" asserted -checks "$ROOT/e2e/docsteps/checks.json" -scenario "$1" -ran "$OUT/checks.ran" ||
    fail "the run did not assert every docs/BRING-UP.md check scenario $1 declares"
}

MAIN=$$
trap finish EXIT
trap 'fail "line $LINENO exited $?"' ERR
trap 'fail "a TERM signal"' TERM
watchdog &
WATCHDOG=$!
ev run aicrew_commit="$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)" \
  aimem_version="$PILOTSIM_AIMEM_VERSION" aiskills_version="$PILOTSIM_AISKILLS_VERSION" \
  os="$(uname -s)" arch="$(uname -m)" docker="$(docker version --format '{{.Server.Version}}' 2>/dev/null || echo unknown)" \
  skip="$SKIP" hang="$HANG" ${LIST:+cases="$CHOSEN"} ${UPGRADE:+scenario=upgrade previous_release="$PREVIOUS"} \
  ${BELOW:+member_aimem_version="$PILOTSIM_MEMBER_AIMEM_VERSION"}
[ -z "$CHOSEN_NOTES" ] || while read -r note; do step "$note"; done <<<"${CHOSEN_NOTES%$'\n'}"
begin setup 1800
# A stack an earlier -keep run left up would refuse this run's accounts,
# and holds memory the check below counts.
dc down -v --remove-orphans >/dev/null 2>&1 || true
rm -f "$OWN_VOLUMES"
memory_check
stage
step "building the images"
dc build --quiet || fail "the images did not build"
step "starting sim-ca, sim-aimem, sim-aicrewd, sim-gitea and the fault proxies"
dc up -d --wait --wait-timeout 300 sim-aimem sim-aicrewd sim-gitea sim-px-aimem sim-px-crew sim-px-peer sim-px-hub sim-px-forge ||
  fail "the services did not become healthy"
set -a
eval "$(hub cat /sim/tls/pins.env | grep -E '^PIN_[A-Z_]+=sha256-[A-Za-z0-9+/]+=*$')"
set +a
[ -n "${PIN_SIM_AIMEM:-}" ] && [ -n "${PIN_SIM_AICREWD:-}" ] || fail "sim-ca wrote no pins"

# ---- Gitea: the accounts, their tokens, the repository -------------------------------
step "Gitea: the operator, the members and the stubs, their tokens, the repositories, the labels and the process"
for user in operator sim-coordinator sim-worker sim-indep sim-hands sim-ci; do
  admin=()
  [ "$user" = operator ] && admin=(--admin)
  gitea admin user create --username "$user" --email "$user@example.test" --random-password \
    --must-change-password=false "${admin[@]}" >/dev/null
done
gitea admin user generate-access-token --username operator --token-name sim --scopes all --raw |
  into sim-aicrewd sessiond $OPS_HOME/forge-operator.token
forge() { # METHOD PATH [JSON]: the operator's Gitea API call, from aicrewd's host
  op sh -c 'curl -fsS --cacert /sim/tls/ca.pem -X "$1" -H "Authorization: token $(cat "$HOME/forge-operator.token")" \
    -H "Content-Type: application/json" ${3:+-d "$3"} "https://sim-gitea:3000/api/v1$2"' sh "$@"
}
# pilot is the team's repository; fixture holds the stubs' fixture pull
# requests. The external-review labels exist on both, as a real reviewer's
# site has them before anyone asks for a review.
for repo in pilot fixture; do
  forge POST /user/repos '{"name":"'$repo'","auto_init":true,"default_branch":"main"}' >/dev/null
  for user in sim-coordinator sim-worker sim-indep sim-hands sim-ci; do
    forge PUT "/repos/operator/$repo/collaborators/$user" '{"permission":"write"}' >/dev/null
  done
  for label in review-this hands-reviewing hands-reviewed; do
    forge POST "/repos/operator/$repo/labels" '{"name":"'$label'","color":"#0e8a16"}' >/dev/null
  done
done
# process is the project's process repository, public as an operator
# publishes one: the hub imports its set from it, the members' automations
# read their points from it.
forge POST /user/repos '{"name":"process","auto_init":true,"default_branch":"main","private":false}' >/dev/null
# The manifest pins the skills the image no longer carries, at the tested
# ai-skills release, which the hub's set below holds.
pinned_manifest() {
  python3 -c 'import json,sys
m = json.load(open(sys.argv[1]))
m["skills"] = [{"name": n, "version": sys.argv[2], "source": "release"} for n in ("oh-code-review", "verify-delivery")]
print(json.dumps(m, indent=2))' "$SIM/hub/process/process/manifest.json" "$PILOTSIM_AISKILLS_VERSION"
}
for f in process/manifest.json process/HANDBOOK.md; do
  if [ "$f" = process/manifest.json ]; then content=$(pinned_manifest | base64 -w0); else content=$(base64 -w0 < "$SIM/hub/process/$f"); fi
  forge POST "/repos/operator/process/contents/$f"     '{"content":"'"$content"'","message":"add '$f'","branch":"main"}' >/dev/null
done
PROCESS_URL=https://sim-gitea:3000/operator/process.git
PROCESS_COMMIT=$(forge GET /repos/operator/process/branches/main | python3 -c 'import json,sys; print(json.load(sys.stdin)["commit"]["id"])')

# ---- the hub: project, process, repository, peer ---------------------------------
step "the hub: the project, its process and repository, and aicrewd's peer"
PROJECT=pilot
REPO_URL=https://sim-gitea:3000/operator/pilot.git
hub aimem tasks on -p "$PROJECT" >/dev/null
# The skills set, by the hub administrator's documented import on the hub's
# host (docs/BRING-UP.md); the members' joins install from it.
hub mkdir -p /home/aimem/aiskills
for f in "aiskills-$PILOTSIM_AISKILLS_VERSION.tar.gz" SHA256SUMS; do
  hub sh -c 'cat > "/home/aimem/aiskills/$1"' sh "$f" < "$STAGE/aiskills/$f"
done
doc hub /home/aimem/aiskills skills-import >/dev/null || fail "aimem skills import on the hub's host"
doc hub /home/aimem skills-list > "$OUT/skills-list.txt" || fail "aimem skills list --hub"
grep -q oh-code-review "$OUT/skills-list.txt" || fail "aimem skills list --hub names no oh-code-review ($OUT/skills-list.txt)"
asserted skills-listed
# The sim's process repository has no tag, so the commit is selected with
# --commit (aimem 0.10.17 takes a bare commit only with it).
hub aimem process select "$PROCESS_URL" "$PROCESS_COMMIT" process/manifest.json --commit -p "$PROJECT" >/dev/null
hub aimem project repo set --project "$PROJECT" --kind gitea --url "$REPO_URL" --access write >/dev/null
if [ -n "$UPGRADE" ]; then
  standin_binding
else
  identity peer provision aicrew-service --endpoint https://sim-px-peer:9443/v1/crew/introspect \
    --peer-trust-pin "$PIN_SIM_AICREWD" --output-dir /home/aimem/peer --expires 30d >/dev/null
fi
# The peer's credentials move to aicrewd's host as the operator moves them.
hub tar -C /home/aimem -cf - peer |
  dc exec -T -u root sim-aicrewd sh -c 'umask 077 && tar -C /home/sessiond -xf - && chown -R sessiond:sessiond /home/sessiond/peer'
# The upgrade runs keep the hub's copy for the move's rerun of provision
# (move_binding), which takes the directory the hub was provisioned into.
[ -n "$UPGRADE" ] || hub rm -rf /home/aimem/peer
HUB_ID=$(op cat $OPS_HOME/peer/aimem-hub-id)

# ---- aicrewd: the hub, the team, the introspection credential ----------------------
step "aicrewd: aicrew hub add, team setup and the hub's introspection credential"
# aicrewd reaches the hub through sim-px-hub (case F6-unreachable).
op aicrew hub add main --config $OPS_HOME/aicrew/etc/aicrewd.json --base-url https://sim-px-hub:8440 \
  --tls-trust-mode spki_sha256 --tls-trust-value "$PIN_SIM_AIMEM" --cred-dir $OPS_HOME/peer >/dev/null
dc restart sim-aicrewd >/dev/null
waitfor "aicrewd's restart" 60 op curl -fs --cacert /sim/tls/ca.pem https://sim-aicrewd:9443/healthz
TEAM=crew
doc op $OPS_HOME status > "$OUT/status-empty.json" || fail "aicrew status before the team"
asserted status-answers
setup_out=$(doc op $OPS_HOME team-setup -set "PROJECT=$PROJECT" || true)
# The grant as the document writes it, on the hub's host, with the hub's
# private CA (the document's addition); its SERVICE is the peer the line
# team setup printed names, as the operator reads it there.
peer=$(printf '%s\n' "$setup_out" | sed -n 's/^[[:space:]]*aimem identity team grant .*--peer \([^[:space:]]*\).*/\1/p' | head -n 1)
[ -n "$peer" ] || fail "aicrew team setup printed no grant with its --peer: $setup_out"
doc hub /home/aimem hub-grant -set "SERVICE=$peer" -set "PROJECT=$PROJECT" -set HUB_URL=https://sim-aimem:8440 \
  -set ADMIN_TOKEN_FILE=/home/aimem/admin.token -add "--hub-ca-file FILE" -set FILE=/sim/tls/ca.pem >/dev/null ||
  fail "aimem identity team grant"
doc op $OPS_HOME team-setup -set "PROJECT=$PROJECT" > "$OUT/team-setup-rerun.txt" || fail "aicrew team setup, second run"
if [ -z "$UPGRADE" ]; then
  python3 "$SIM/bringup.py" granted "$OUT/team-setup-rerun.txt" "$TEAM" ||
    fail "aicrew team setup's rerun does not say that every project is granted ($OUT/team-setup-rerun.txt)"
  asserted setup-rerun-granted
fi
TEAM_ID=$(doc op $OPS_HOME team-show | json_field id) || fail "aicrew team show"
# The project's toolchain, by the operator's documented step (docs/BRING-UP.md),
# before any member joins: a worker's launcher records the team's projects
# when it starts, and its turns run the project's tests only with it.
doc op $OPS_HOME team-toolchain -set "PROJECT=$PROJECT" >/dev/null || fail "aicrew team toolchain"
[ "$(doc op $OPS_HOME team-show | python3 -c 'import json,sys; print(json.load(sys.stdin).get("toolchains", {}).get(sys.argv[1], ""))' "$PROJECT")" = dev-go ] ||
  fail "aicrew team show does not name dev-go for project $PROJECT after aicrew team toolchain"
asserted toolchain-added
ev observation task= what="the operator selected the toolchain dev-go for project $PROJECT with aicrew team toolchain, and aicrew team show names it"
op aicrew hub-credential issue -hub "$HUB_ID" --output $OPS_HOME/introspection.token >/dev/null
op cat $OPS_HOME/introspection.token | into sim-aimem aimem /home/aimem/introspection.token
op rm -f $OPS_HOME/introspection.token

# ---- the stubs: their tokens, the scenario, their start ------------------------------
step "sim-hands and sim-ci: their tokens and the scenario"
# scenario JSON: the stubs' scenario file, replaced by a rename so a stub
# never reads half of it (DESIGN-PILOT-SIMULATION section 2.5). It carries
# the next generation, and returns once both stubs acknowledge it: a poll
# that read the old scenario has finished by then, so what the runner does
# next meets the new one.
GENERATION=0
acked() { [ "$(dc exec -T sim-hands cat "/sim/scenario/$1.ack" 2>/dev/null)" = "$GENERATION" ]; }
scenario() {
  GENERATION=$((GENERATION + 1))
  printf '{"generation":%d,%s\n' "$GENERATION" "${1#\{}" | dc exec -T sim-hands sh -c \
    'cat > /sim/scenario/scenario.json.new && mv /sim/scenario/scenario.json.new /sim/scenario/scenario.json'
  waitfor "sim-hands taking scenario $GENERATION" 120 acked hands
  waitfor "sim-ci taking scenario $GENERATION" 120 acked ci
}
SCENARIO_REPOS='"repos":["operator/pilot","operator/fixture"],"poll_seconds":1'
dc up -d sim-hands sim-ci >/dev/null
for stub in hands ci; do
  gitea admin user generate-access-token --username "sim-$stub" --token-name sim --scopes all --raw |
    into "sim-$stub" stub /sim/in/forge.token
done
scenario "{$SCENARIO_REPOS}"

# ---- the members ---------------------------------------------------------------------
step "the members: aimem users and tokens, invitations, and their input files"
# The roles' services and their aicrew roles: sim-indep is the team's
# independent member.
declare -A AICREW_ROLE=([coordinator]=coordinator [worker]=worker [indep]=independent)
# member_lines ROLE: the lines member.sh runs, the document's step 5 and 6,
# for a member of this tree's release or the upgrade scenario's previous
# one; the below-minimum run's start predates the document's form and
# joins in the simulation's own (member.sh). sim-indep joins with the
# document's pinned alternative (spki_sha256), the others by ca_dns with
# the simulation's CA in the system trust.
member_lines() {
  local role=$1 per=${AICREW_ROLE[$1]} alt=()
  [ -z "$BELOW" ] || return 0
  [ "$role" != indep ] || alt=(-alt -set "PIN=${PIN_SIM_AICREWD#sha256-}")
  local v=(-set AICREWD=sim-px-crew -set PORT=9443 -set HUB=sim-px-aimem:8440
    -set FORGE_HOST=sim-gitea:3000 "${alt[@]}")
  member_doc "$role" agent-version
  member_doc "$role" aimem-version
  member_doc "$role" client-version
  member_doc "$role" preflight "${v[@]}"
  # The coordinator's launcher checks the delivery on Gitea, which counts
  # the external review only from the account it is told. The upgrade
  # scenario's members join with the previous release: with --reviewer
  # where its join takes it (export_previous), else without.
  local rev=()
  [ "$role" != coordinator ] || { [ -n "$UPGRADE" ] && [ -z "$PREVIOUS_REVIEWER" ]; } ||
    rev=(-add "--reviewer FORGE_HOST=ACCOUNT" -set ACCOUNT=sim-hands)
  member_doc "$role" join -per "$per" "${v[@]}" -add "--aimem-ca-file hub-ca.pem" -add "--code-file PATH" -set PATH=invite.code     "${rev[@]}"
}
dc up -d sim-coordinator sim-worker sim-indep sim-architect >/dev/null
own_volumes
# The team is paused for the bring-up, as the document's step 1 offers,
# and resumed in its step 9 once every member is ready (below).
doc op $OPS_HOME team-pause-bring-up >/dev/null || fail "aicrew team pause for the bring-up"
for role in coordinator worker indep; do
  svc=sim-$role
  per=${AICREW_ROLE[$role]}
  hub mkdir -p "/home/aimem/members/$per"
  uid=$(doc hub "/home/aimem/members/$per" user-add -per "$per" | json_field id) || fail "aimem access user-add for $per"
  doc hub "/home/aimem/members/$per" member-token -per "$per" >/dev/null || fail "aimem access token-issue-user for $per"
  rights=$(hub stat -c %a "/home/aimem/members/$per/member.token") || fail "the rights of $per's aimem token file"
  [ "$rights" = 600 ] || fail "$per's aimem token file has mode $rights, not owner-only 600"
  hub cat "/home/aimem/members/$per/member.token" | into "$svc" member /sim/in/member.token
  hub rm -rf "/home/aimem/members/$per"
  hub cat /sim/tls/ca.pem | into "$svc" member /sim/in/hub-ca.pem
  gitea admin user generate-access-token --username "sim-$role" --token-name sim --scopes all --raw |
    into "$svc" member /sim/in/forge.token
  op mkdir -p "$OPS_HOME/invite-$per"
  doc op "$OPS_HOME/invite-$per" invitation-issue -per "$per" -set "HUB_ID=$HUB_ID" -set "USER_ID=$uid" >/dev/null ||
    fail "aicrew invitation issue for $per"
  op cat "$OPS_HOME/invite-$per/invite.code" | into "$svc" member /sim/in/invite.code
  op rm -rf "$OPS_HOME/invite-$per"
  member_lines "$role"
  # ca_dns trusts the system roots: the simulation's CA joins them, as a
  # private CA joins a host's trust (docs/E2E-PILOT-SIM.md, "Where the
  # simulation differs from the document").
  dc exec -T -u root "$svc" sh -c 'cp /sim/tls/ca.pem /usr/local/share/ca-certificates/pilotsim-ca.crt && /usr/sbin/update-ca-certificates >/dev/null' ||
    fail "the simulation CA into $svc's system trust"
  dc exec -T -u member "$svc" touch /sim/in/ready
done
doc hub /home/aimem access-list > "$OUT/access-list.txt" || fail "aimem access list"
python3 "$SIM/bringup.py" access "$OUT/access-list.txt" "$PILOTSIM_STARTED" crew-coordinator crew-worker crew-independent ||
  fail "aimem access list does not show each member's user with its token ($OUT/access-list.txt)"
asserted member-user-token
doc op $OPS_HOME invitation-list > "$OUT/invitation-list.json" || fail "aicrew invitation list"
if [ -z "$UPGRADE" ]; then
  python3 "$SIM/bringup.py" invitations "$OUT/invitation-list.json" "$TEAM" any coordinator worker independent ||
    fail "aicrew invitation list does not show each invitation's state ($OUT/invitation-list.json)"
  asserted invitation-state
fi

# ---- the smoke check -------------------------------------------------------------------
# verify-delivery as the coordinator's client finds it (the sim client's
# skillFile): the home's skills, which join installs from the hub, then the
# user's, where the upgrade scenario's previous release has them.
VERIFY_DELIVERY='p=/home/member/aicrew/agents/coordinator/.claude/skills/verify-delivery/verify_delivery.py
[ -f "$p" ] || p="$HOME/.claude/skills/verify-delivery/verify_delivery.py"
python3 "$p"'
begin smoke 900
step "the smoke check"
# served SERVICE: its serve passed the model probe and is in session (the
# turn loop's line comes after the entry); a member that exited
# (a failed join), or whose serve exited 2 (member.sh), fails the run at
# once.
served() {
  local log
  if dc ps -a --status exited --services 2>/dev/null | grep -qx "$1"; then
    fail "$1 exited before serving"
  fi
  log=$(dc logs --no-color "$1" 2>&1 || true)
  if grep -q 'member.sh: serve exited 2' <<<"$log"; then
    fail "$1's serve exited 2 before serving"
  fi
  grep -q 'msg="the turn loop runs"' <<<"$log"
}
for role in coordinator worker indep; do
  waitfor "sim-$role's serve, its model probe and its entry" 600 served "sim-$role"
  mcheck "$role" > "$OUT/check-$role.json" ||
    fail "aicrew-agent check is not green in sim-$role (report: $OUT/check-$role.json)"
  # Under -upgrade this check is the previous release's, which knows only its
  # own tested set (smoke.py, `previous`); the check after the upgrade is strict.
  python3 "$SIM/smoke.py" check "$OUT/check-$role.json" "$PILOTSIM_AISKILLS_VERSION" ${UPGRADE:+previous} ||
    fail "sim-$role's check report ($OUT/check-$role.json)"
  [ -n "$UPGRADE" ] || member_reports "$role"
done
for role in coordinator worker indep; do
  [ -n "$BELOW" ] || mrejoin "$role"
done
doc op $OPS_HOME status > "$OUT/status.json" || fail "aicrew status"
python3 "$SIM/smoke.py" status "$OUT/status.json" coordinator worker independent || fail "aicrew status ($OUT/status.json)"
if [ -z "$UPGRADE" ]; then
  # Step 6's check: every invitation redeemed (join's report, above);
  # step 9's: the team lists its members, and each member's check is ready
  # with its projects verified (the loop above).
  doc op $OPS_HOME invitation-list > "$OUT/invitation-list-joined.json" || fail "aicrew invitation list after the joins"
  python3 "$SIM/bringup.py" invitations "$OUT/invitation-list-joined.json" "$TEAM" redeemed coordinator worker independent ||
    fail "aicrew invitation list after the joins ($OUT/invitation-list-joined.json)"
  asserted join-report forge-token-deferred preflight-exit tool-versions
  doc op $OPS_HOME team-show > "$OUT/team-show-joined.json" || fail "aicrew team show after the joins"
  python3 "$SIM/bringup.py" team "$OUT/team-show-joined.json" "$TEAM" \
    coordinator="$OUT/lines-coordinator/join.out" worker="$OUT/lines-worker/join.out" ||
    fail "aicrew team show does not list the coordinator and the worker ($OUT/team-show-joined.json)"
  asserted team-ready toolchain-shown
fi
# Every member is ready: the team paused for the bring-up resumes (step 9).
doc op $OPS_HOME team-resume >/dev/null || fail "aicrew team resume after the bring-up"
dc exec -T -u member sim-coordinator sh -c \
  "$VERIFY_DELIVERY"' --help >/dev/null' ||
  fail "verify_delivery.py --help does not run in sim-coordinator"
# ---- the stubs' fixture pull requests ---------------------------------------------------
begin fixtures 600
step "the stubs: fixture pull requests that verify-delivery confirms, refuses on a failed CI, and a moved head"
FIX=/repos/operator/fixture
REVIEW_THIS=$(forge GET "$FIX/labels" | python3 -c \
  'import json,sys; print(next(l["id"] for l in json.load(sys.stdin) if l["name"]=="review-this"))')
# The coordinator's own fixture token, beside its home, for its local
# review comment and verify-delivery.
gitea admin user generate-access-token --username sim-coordinator --token-name fixture --scopes all --raw |
  into sim-coordinator member /home/member/fixture-forge.token
coord() { dc exec -T -u member -e GITEA_TOKEN_FILE=/home/member/fixture-forge.token sim-coordinator "$@"; }
# fixture_commit BRANCH NAME: a commit adding NAME on BRANCH (from main the first time).
fixture_commit() {
  local from=""
  forge GET "$FIX/branches/$1" >/dev/null 2>&1 || from=',"branch":"main","new_branch":"'$1'"'
  [ -n "$from" ] || from=',"branch":"'$1'"'
  forge POST "$FIX/contents/$2" '{"content":"'"$(printf '%s\n' "$2" | base64 -w0)"'","message":"add '$2'"'"$from"'}' >/dev/null
}
# fixture_pr BRANCH: opens the pull request with one commit and asks for a review; prints its number.
fixture_pr() {
  fixture_commit "$1" "$1.txt" || return
  local n
  n=$(forge POST "$FIX/pulls" '{"head":"'$1'","base":"main","title":"fixture '$1'"}' | json_field number) || return
  forge POST "$FIX/issues/$n/labels" '{"labels":['$REVIEW_THIS']}' >/dev/null || return
  echo "$n"
}
# pr_field N KEY[.KEY]: one field of pull request N.
pr_field() {
  forge GET "$FIX/pulls/$1" | python3 -c '
import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1].split("."):
    v = v[k]
print(v)' "$2"
}
labels_of() { forge GET "$FIX/pulls/$1" | python3 -c 'import json,sys; print(" ".join(sorted(l["name"] for l in json.load(sys.stdin)["labels"])))'; }
# hands_comments N: the sim-hands review headers on pull request N, one per line.
hands_comments() {
  forge GET "$FIX/issues/$1/comments" | python3 -c '
import json, sys
for c in json.load(sys.stdin):
    if c["user"]["login"] == "sim-hands":
        print(c["body"].splitlines()[0])'
}
reviewed() { hands_comments "$1" | grep -qx "\[hands-bot review\] reviewed at head $2" && [ "$(labels_of "$1")" = hands-reviewed ]; }
ci_state() { forge GET "$FIX/commits/$1/status" | python3 -c '
import json, sys
s = [x for x in json.load(sys.stdin)["statuses"] if x["context"] == "sim-ci"]
print(s[0]["status"] if s else "none")'; }
ci_is() { [ "$(ci_state "$1")" = "$2" ]; }
# deliver N HEAD CI: the local review, both stubs' results, the operator's merge; prints the merge commit.
deliver() {
  waitfor "sim-hands's review of #$1" 120 reviewed "$1" "$2"
  waitfor "sim-ci's $3 status on #$1" 120 ci_is "$2" "$3"
  printf '[oh-code-review (high) review] reviewed at head %s\n\nVERDICT\nREADY_FOR_HUMAN_MERGE\n' "$2" |
    python3 -c 'import json,sys; print(json.dumps({"body": sys.stdin.read()}))' |
    coord sh -c 'curl -fsS --cacert /sim/tls/ca.pem -X POST -H "Authorization: token $(cat "$GITEA_TOKEN_FILE")" \
      -H "Content-Type: application/json" -d @- "https://sim-gitea:3000/api/v1/repos/operator/fixture/issues/$1/comments"' sh "$1" >/dev/null
  forge POST "$FIX/pulls/$1/merge" '{"Do":"merge"}' >/dev/null
  local merge
  merge=$(pr_field "$1" merge_commit_sha)
  waitfor "sim-ci's $3 status on the merge commit of #$1" 120 ci_is "$merge" "$3"
}
# verify N: verify-delivery, unchanged, as the coordinator runs it; writes $OUT/verify-N.json, returns its exit code.
verify() {
  coord sh -c "$VERIFY_DELIVERY"' \
    --pr "https://sim-gitea:3000/operator/fixture/pulls/$1" --api-base https://sim-gitea:3000/api/v1 \
    --review-author local=sim-coordinator --review-author external=sim-hands' sh "$1" > "$OUT/verify-$1.json"
}

# 1. Served by both stubs and merged by the operator: confirmed, with the three evidence kinds.
n=$(fixture_pr confirmed)
deliver "$n" "$(pr_field "$n" head.sha)" success
verify "$n" || fail "verify-delivery did not confirm fixture #$n ($OUT/verify-$n.json)"
python3 - "$OUT/verify-$n.json" <<'PY' || fail "fixture #$n: the delivery record ($OUT/verify-$n.json)"
import json, sys
d = json.load(open(sys.argv[1]))
kinds = sorted({e["kind"] for e in d.get("evidence", [])})
assert d["verdict"] == "confirmed", d["verdict"]
assert kinds == ["human_merge", "post_merge_ci", "reviewed_head"], kinds
PY

# 2. The scenario fails the CI: not_confirmed, on post_merge_ci.
scenario "{$SCENARIO_REPOS,\"ci\":{\"state\":\"failure\"}}"
n=$(fixture_pr failed-ci)
deliver "$n" "$(pr_field "$n" head.sha)" failure
code=0
verify "$n" || code=$?
[ "$code" = 3 ] || fail "verify-delivery exited $code, not 3 (not_confirmed), for fixture #$n ($OUT/verify-$n.json)"
python3 - "$OUT/verify-$n.json" <<'PY' || fail "fixture #$n: the refusal ($OUT/verify-$n.json)"
import json, sys
d = json.load(open(sys.argv[1]))
checks = {c["name"]: c["status"] for c in d["checks"]}
assert d["verdict"] == "not_confirmed" and "evidence" not in d, d["verdict"]
assert checks["post_merge_ci"] == "failed", checks
PY
scenario "{$SCENARIO_REPOS}"

# 3. A push while hands-reviewing is on: no review for either head, the labels released; a new request is served.
scenario "{$SCENARIO_REPOS,\"hands\":{\"review_seconds\":15}}"
n=$(fixture_pr moved)
first=$(pr_field "$n" head.sha)
reviewing() { [ "$(labels_of "$1")" = hands-reviewing ]; }
waitfor "sim-hands taking #$n" 60 reviewing "$n"
fixture_commit moved moved-2.txt
second=$(pr_field "$n" head.sha)
[ "$first" != "$second" ] || fail "fixture #$n: the push did not move the head"
released() { local labels; labels=$(labels_of "$1") && [ -z "$labels" ]; }
waitfor "sim-hands releasing #$n" 60 released "$n"
comments=$(hands_comments "$n") || fail "fixture #$n: sim-hands's comments could not be read"
[ -z "$comments" ] || fail "fixture #$n: sim-hands reviewed a moved head: $comments"
scenario "{$SCENARIO_REPOS}"
forge POST "$FIX/issues/$n/labels" '{"labels":['$REVIEW_THIS']}' >/dev/null
waitfor "sim-hands's review of #$n at its new head" 120 reviewed "$n" "$second"
[ "$(hands_comments "$n" | wc -l)" = 1 ] || fail "fixture #$n: more than one review: $(hands_comments "$n")"

# ---- the cycle: from a filed task to its delivery record ---------------------------------
if [ -z "$CHOSEN" ]; then
  step "the cycle, twice: a filed task carried to DONE by the scripted members, with a rework, the operator's merge and the delivery record"
fi
member_id() {
  python3 -c 'import json,sys; print(next(m["agent_id"] for t in json.load(open(sys.argv[1])) for m in t["members"] if m["label"] == sys.argv[2]))' \
    "$OUT/status.json" "$1"
}
WORKER_ID=$(member_id worker)
COORD_ID=$(member_id coordinator)
INDEP_ID=$(member_id independent)
# hubapi METHOD PATH [JSON]: the hub's API as its admin, on the hub's host;
# a write's idempotency key names the cycle.
hubapi() {
  hub sh -c 'curl -fsS --cacert /sim/tls/ca.pem -X "$1" -H "Authorization: Bearer $(cat "$HOME/admin.token")" \
    -H "Content-Type: application/json" ${3:+-H "Idempotency-Key: sim-cycle-$4-$1-$2"} ${3:+-d "$3"} "https://sim-aimem:8440$2"' \
    sh "$1" "$2" "${3:-}" "${CYCLE:-0}"
}
# member pause|resume ROLE [REASON]: the operator's hold on a member's
# turns; member nudge ROLE NOTE: the operator's wake of a member.
member() {
  local id=$WORKER_ID
  [ "$2" = coordinator ] && id=$COORD_ID
  [ "$2" = indep ] && id=$INDEP_ID
  if [ "$1" = nudge ]; then
    op aicrew member nudge --team "$TEAM_ID" --agent "$id" --note "$3" >/dev/null
  else
    op aicrew member "$1" --team "$TEAM_ID" --agent "$id" ${3:+--reason "$3"} >/dev/null
  fi
}
# turn_mark ROLE: "running N" or "idle N", N the turns the home recorded.
turn_mark() {
  dc exec -T -u member "sim-$1" python3 -c '
import json, os, sys
h = sys.argv[1]
try:
    st = json.load(open(h + "/state/turns.json"))
except FileNotFoundError:
    st = {}
log = h + "/logs/turns.jsonl"
n = sum(1 for _ in open(log)) if os.path.exists(log) else 0
print("running" if st.get("running") else "idle", n)' "$(mhome "$1")"
}
# idle ROLE: the member runs no turn, and recorded none, over two seconds:
# a pause stops the next turn, not the current one (seq 678).
idle() {
  local a b
  a=$(turn_mark "$1") && sleep 2 && b=$(turn_mark "$1") && [ "$a" = "$b" ] && [ "${a%% *}" = idle ]
}
# hold ROLE REASON: pauses the member and waits until its turn has ended.
# With REPORTS (the members' launchers report the pause they obey), the
# document's pause --wait waits, and the home's own turn record must then
# agree that no turn runs; without it (the previous release's members, in
# the upgrade scenario before the upgrade) the home's record alone.
REPORTS=1
hold() {
  if [ -z "$REPORTS" ]; then
    member pause "$1" "$2"
    waitfor "sim-$1's turn to end" 300 idle "$1"
    return
  fi
  local label=$1 out
  [ "$label" != indep ] || label=independent
  out=$(doc op $OPS_HOME member-pause-wait -set "MEMBER=$label" -set "REASON=$2" 2>&1 >/dev/null) ||
    fail "aicrew member pause --wait for sim-$1: $out"
  case "${out##*$'\n'}" in *": idle since "*) ;; *) fail "pause --wait for sim-$1 did not end idle: $out" ;; esac
  asserted pause-wait-idle
  idle "$1" || fail "sim-$1 ran a turn after pause --wait said it was idle"
}
# store_copy DIR: a copy of aicrewd's store in DIR. aicrewd keeps writing
# while a member is paused, and tar exits 1 when a file changed as it read
# it: such a copy is taken again.
store_copy() {
  local i
  for i in 1 2 3 4 5; do
    rm -rf "$1" && mkdir -p "$1"
    if op tar -C "$OPS_HOME/aicrew/lib" -cf - . 2>/dev/null | tar -C "$1" -xf -; then return 0; fi
    sleep 1
  done
  return 1
}
# quiet_copy DIR: DIR/store, a copy of aicrewd's store in which no message
# to the coordinator or the worker about the task is delivered and not
# acked (cycle.py quiet, the predicate the step's checks fail on), retaken
# once a second. The last copy starts within QUIET_SECONDS of the wait's
# start, and its own retries (store_copy) may take a few seconds more. A
# member that is not held may be inside a turn that read a message and acks
# it before it ends; the checks read this same copy, so a message delivered
# after it cannot fail them, and one still not acked in the last copy fails
# them as before. Only for the snapshots cycle.py
# check reads: a case's own checks may expect such a message (P1, U1).
QUIET_SECONDS=60
quiet_copy() {
  local end=$((SECONDS + QUIET_SECONDS))
  while :; do
    store_copy "$1/store" || return 1
    [ -n "$TASK" ] || return 0
    if python3 "$SIM/cycle.py" quiet "$1" >/dev/null; then return 0; fi
    [ "$SECONDS" -lt "$end" ] || return 0
    sleep 1
  done
}
# peek: the task's attempt as STATE/PHASE PULLS, from a copy of aicrewd's store.
peek() {
  store_copy "$CYC/peek" && python3 "$SIM/cycle.py" state "$CYC/peek" "$TASK"
}
at() { [[ "$(peek)" == $1 ]]; }
PILOT=/repos/operator/pilot
# pilot_field KEY[.KEY]: one field of the cycle's pull request.
pilot_field() {
  forge GET "$PILOT/pulls/$PULL" | python3 -c '
import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1].split("."):
    v = v[k]
print(v)' "$1"
}
# reworked: sim-hands returned an older head, and the worker pushed a new one.
# The head is read before the pipe: a docker exec inside the pipe's command
# substitution would read the pipe, which is the comments' JSON.
reworked() {
  local head
  head=$(pilot_field head.sha) || return 1
  forge GET "$PILOT/issues/$PULL/comments" | python3 -c '
import json, re, sys
for c in json.load(sys.stdin):
    m = re.match(r"\[hands-bot review\] reviewed at head (\S+)", c["body"])
    if m and "\nRETURN_TO_IMPLEMENTATION" in c["body"] and m.group(1) != sys.argv[1]:
        sys.exit(0)
sys.exit(1)' "$head"
}
pilot_ci_is() { [ "$(forge GET "$PILOT/commits/$1/status" | json_field state)" = "$2" ]; }
# take STEP [quiet]: the step's read-only copy of the four places (cycle.py)
# in D=CYC/STEP; quiet takes the store's copy with quiet_copy.
take() {
  local d=$CYC/$1 role f
  D=$d
  # A snapshot is never taken twice: the report compares each with the one before.
  [ ! -e "$d" ] || fail "the $1 step's snapshot $d is taken already"
  mkdir -p "$d/aimem" "$d/forge"
  printf '{"task":"%s","worker":"%s","coordinator":"%s","indep":"%s","first_head":"%s"}\n' "$TASK" "$WORKER_ID" \
    "$COORD_ID" "${INDEP_ID:-}" "${FIRST:-}" > "$d/ids.json"
  if [ "${2:-}" = quiet ]; then
    quiet_copy "$d" || fail "no stable copy of aicrewd's store for the $1 step"
  else
    store_copy "$d/store" || fail "no stable copy of aicrewd's store for the $1 step"
  fi
  op aicrew status --team "$TEAM_ID" > "$d/status.json" || fail "aicrew status for the $1 step"
  ev step scenario="$SCENARIO" step="$1" snapshot="${d#"$OUT"/}"
  [ -n "$TASK" ] || { take_proxies "$d"; take_homes "$d"; return 0; }
  hubapi GET "/v1/tasks/$TASK" > "$d/aimem/task.json"
  hubapi GET "/v1/tasks/$TASK/comments" > "$d/aimem/comments.json"
  hubapi GET "/v1/tasks/$TASK/history" > "$d/aimem/history.json"
  hub aimem reservation recover status --task "$TASK" --hub https://sim-aimem:8440 \
    --admin-token-file /home/aimem/admin.token --hub-ca-file /sim/tls/ca.pem > "$d/aimem/reservation.json"
  if [ -n "${PULL:-}" ]; then
    forge GET "$PILOT/pulls/$PULL" > "$d/forge/pull.json"
    forge GET "$PILOT/issues/$PULL/comments" > "$d/forge/comments.json"
    forge GET "$PILOT/pulls/$PULL/commits" > "$d/forge/commits.json"
    forge GET "$PILOT/commits/$(pilot_field head.sha)/status" > "$d/forge/head-status.json"
    [ -z "${FIRST:-}" ] || forge GET "$PILOT/commits/$FIRST/status" > "$d/forge/first-status.json"
    [ -z "${MERGE:-}" ] || forge GET "$PILOT/commits/$MERGE/status" > "$d/forge/status.json"
  fi
  [ ! -f "$CYC/verify.json" ] || cp "$CYC/verify.json" "$d/verify.json"
  [ ! -f "$CYC/facts.json" ] || cp "$CYC/facts.json" "$d/facts.json"
  take_proxies "$d"
  take_homes "$d"
}
# take_proxies DIR: each fault proxy's request log.
take_proxies() {
  local p
  mkdir -p "$1/proxy"
  for p in aimem crew peer hub forge; do
    px "$p" log > "$1/proxy/$p.jsonl" || fail "sim-px-$p's request log"
  done
}
# take_homes DIR: each home's turn records, guard log, turn state, handoff,
# automation records and docs/ROLES.md, and the worker's check report: the
# worker's guidance and effective automations say who submits (cycle.py).
# A file the home does not have is copied empty, as the checks read it, and
# named in DIR/homes/missing.txt, one "ROLE FILE" per line; a copy that fails
# otherwise stops the run.
take_homes() {
  local d=$1 role f rc
  mkdir -p "$d/homes"
  : > "$d/homes/missing.txt"
  for role in coordinator worker indep; do
    mkdir -p "$d/homes/$role"
    for f in logs/turns.jsonl logs/guard.jsonl docs/HANDOFF.md state/turns.json logs/automations.jsonl docs/ROLES.md \
      logs/sim-inputs.jsonl; do
      rc=0
      dc exec -T -u member "sim-$role" sh -c '[ -f "$1" ] || exit 3; cat "$1"' sh "$(mhome "$role")/$f" \
        > "$d/homes/$role/${f##*/}" || rc=$?
      case $rc in
      0) ;;
      3) echo "$role $f" >> "$d/homes/missing.txt" ;;
      *) fail "the copy of sim-$role's $f exited $rc ($d/homes/$role/${f##*/})" ;;
      esac
    done
  done
  mcheck worker > "$d/homes/worker/check.json" || true
}
# snapshot STEP [CASE]: take the step, then its cycle checks (for a case's
# cycle, at the step done).
snapshot() {
  take "$1" quiet
  if python3 "$SIM/cycle.py" check "$1" "$D" ${2:+"$2"}; then
    ev check snapshot="${D#"$OUT"/}" result=passed
  else
    ev check snapshot="${D#"$OUT"/}" result=failed
    fail "cycle $CYCLE: the checks after the $1 step (snapshot $D)"
  fi
}
# file_task: the cycle's task, READY on the board as the operator files it.
file_task() {
  TASK=$(hubapi POST "/v1/projects/$PROJECT/tasks" '{"title":"Pilot simulation cycle task '"$CYCLE"'","objective":"Add the file sim/TASK.md to the repository through a reviewed pull request.","acceptance_criteria":"The pull request adds one file, and the external review and CI pass at its head.","non_goals":"Everything else.","state":"READY","blocker":"","dependencies":[],"candidate_refs":[],"evidence_refs":[],"next_action":"Triage it.","archived":false}' |
    json_field id)
}
# merge: the operator merges the pull request as a person once its gates
# are green; MERGE is its merge commit.
# merge: the operator's merge as a person. aicrewd's merge job merges
# nothing on Gitea: once the coordinator accepted, it leaves the pull request
# for a person with one escalation of category merge (MERGE-RULE.md, "The
# merge on the hub"), which the operator answers before merging.
merge_left() {
  store_copy "$CYC/peek" && MERGE_ESC=$(python3 "$SIM/cycle.py" merge_escalation "$CYC/peek" "$TASK")
}
merge() {
  waitfor "aicrewd's merge escalation for #$PULL" 120 merge_left
  [ "$MERGE_ESC" = "- no_job" ] || op aicrew escalations answer --id "${MERGE_ESC%% *}" --decision "merge it yourself" \
    --rationale "The operator merges the pull request on the forge." > "$CYC/merge-answer.json" 2> "$CYC/merge-mirror.txt" ||
    fail "aicrew escalations answer for the merge escalation of #$PULL ($CYC/merge-mirror.txt)"
  [ "$MERGE_ESC" = "- no_job" ] || ev observation task="$TASK" what="the merge job left #$PULL for a person: ${MERGE_ESC#* }"
  forge POST "$PILOT/pulls/$PULL/merge" '{"Do":"merge"}' >/dev/null
  MERGE=$(pilot_field merge_commit_sha)
}
# settled: every message to a member about the task is acked (cycle.py).
settled() { store_copy "$CYC/peek" && python3 "$SIM/cycle.py" settled "$CYC/peek" "$TASK"; }
# delivered: the members are done with the finalized attempt, and the
# runner's own verify-delivery, as the coordinator ran it, is the record the
# attempt and the task must carry.
delivered() {
  waitfor "the coordinator's delivery and finalize" 300 at 'closed/finalized *'
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  waitfor "sim-worker's turn to end" 120 idle worker
  # The finalize's lifecycle message wakes a turn of its own, seconds after
  # the finalizing turn ended: the step is done once the members have acked
  # every message about the task and that turn has ended too.
  waitfor "the members' acks of every message about the task" 120 settled
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  waitfor "sim-worker's turn to end" 120 idle worker
  coord sh -c "$VERIFY_DELIVERY"' \
    --pr "https://sim-gitea:3000/operator/pilot/pulls/$1" --api-base https://sim-gitea:3000/api/v1 \
    --review-author local=sim-coordinator --review-author external=sim-hands' sh "$PULL" > "$CYC/verify.json" ||
    fail "cycle $CYCLE: verify-delivery did not confirm #$PULL ($CYC/verify.json)"
}
# cycle N: one task from the board to DONE (docs/E2E-PILOT-SIM.md, "The cycle").
# Each step's state is held for its checks by pausing a member, as the
# operator can, until its turn has ended; its turns resume after them.
cycle() {
  begin "cycle-$1" 900
  CYCLE=$1 CYC=$OUT/cycle-$1 PULL= MERGE= FIRST=
  rm -rf "$CYC"
  mkdir -p "$CYC"
  # sim-hands returns a pull request's first review, and every review takes
  # longer than three of the launcher's turn gaps: a waiting worker is
  # neither stalled nor blocked (seq 676).
  scenario "{$SCENARIO_REPOS,\"hands\":{\"first_verdict\":\"RETURN_TO_IMPLEMENTATION\",\"review_seconds\":50}}"
  hold worker "the cycle's offer checks"
  file_task
  waitfor "the coordinator's triage and offer of task $TASK" 300 at 'offered/* 0'
  snapshot offer
  member resume worker
  waitfor "the worker's accept" 300 at 'running/working *'
  hold worker "the cycle's accept checks"
  snapshot accept
  member resume worker
  waitfor "the worker's pull request" 300 at 'running/working 1'
  hold worker "the cycle's pull request checks"
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  snapshot pull
  # The coordinator is held from here to the submit's checks.
  hold coordinator "the cycle's submit checks"
  member resume worker
  waitfor "sim-hands's return and the worker's rework of #$PULL" 300 reworked
  hold worker "the cycle's rework checks"
  snapshot rework
  member resume worker
  waitfor "the worker's submit" 300 at 'running/submitted 1'
  hold worker "the cycle's submit checks"
  snapshot submit
  member resume worker
  member resume coordinator
  waitfor "the coordinator's review" 300 at 'running/accepted 1'
  hold coordinator "the operator's merge"
  snapshot review
  # The upgrade scenario's move of the hub's binding (move_binding), while
  # the pull request is open at the accepted head and the coordinator is
  # held: the gate reads the board's gates only then.
  [ -z "${AT_REVIEW:-}" ] || "$AT_REVIEW"
  # The operator merges as a person once the gates are green, and sim-ci
  # reports on the merge commit before the coordinator's next turn.
  merge
  waitfor "sim-ci's status on the merge commit of #$PULL" 120 pilot_ci_is "$MERGE" success
  snapshot merge
  member resume coordinator
  delivered
  snapshot done
}

# ---- the upgrade scenario (DESIGN-PILOT-SIMULATION sections 3 and 9) ----------------------
# installed SERVICE USER PATH: the sha256 of an installed binary.
installed() { dc exec -T -u "$2" "$1" sha256sum "$3" | cut -d' ' -f1; }
# digest FILE: the sha256 of a file on the runner's host.
digest() { sha256sum "$1" | cut -d' ' -f1; }
# into_container SERVICE DIR: DIR's files into the container at
# /opt/aicrew-upgrade, running or stopped: the copy stands for the
# operator's download of the new release.
into_container() { docker cp "$2/." "$(dc ps -aq "$1")":/opt/aicrew-upgrade; }
# recheck: cycle.py's checks of the step done on the snapshot D, which reads
# the first cycle again.
recheck() {
  if python3 "$SIM/cycle.py" check done "$D"; then
    ev check snapshot="${D#"$OUT"/}" result=passed
  else
    ev check snapshot="${D#"$OUT"/}" result=failed
    fail "the first cycle's delivery no longer checks in snapshot $D"
  fi
}
# same BEFORE AFTER [-grown]: the first cycle's records in aicrewd, aimem
# and the homes read the same in both snapshots (simupgrade same).
same() {
  local report=$OUT/upgrade-same-${2##*/}.txt last
  "$SIMUPGRADE" same "$1" "$2" ${3:+"$3"} > "$report" 2>&1 ||
    fail "the first cycle's records changed between ${1#"$OUT"/} and ${2#"$OUT"/} ($report): $(head -n 5 "$report")"
  last=$(tail -n 1 "$report") || fail "the report of simupgrade same ($report)"
  ev observation task="$TASK" what="$last"
}
# upgrade: aicrewd, then each member, to this tree's build through this
# tree's installers, with every member held and idle. The installers' command lines are
# the ones the first install ran (e2e/pilotsim/aicrewd/aicrewd.sh,
# e2e/pilotsim/member/Dockerfile), each with the new release's files.
upgrade() {
  begin upgrade 900
  local role svc since restarted up=$STAGE/upgrade arch_bin
  arch_bin=$(docker version --format '{{.Server.Arch}}')
  for role in coordinator worker indep; do hold "$role" "the upgrade"; done
  take upgrade-before quiet
  recheck
  [ "$(installed sim-aicrewd sessiond $OPS_HOME/aicrew/bin/aicrewd)" = "$(digest "$STAGE/export/aicrew/$PREVIOUS/aicrewd-linux-$arch_bin")" ] ||
    fail "sim-aicrewd does not run aicrewd $PREVIOUS before the upgrade"
  # aicrewd: stopped, given the new release's files, started. With
  # AICREW_NO_SERVICE=1 the installer refuses while aicrewd answers, and
  # aicrewd is the container's own process here: aicrewd.sh runs the
  # installer at the start, before it starts aicrewd (an operator's host
  # stops and starts the service it chose instead).
  step "the upgrade: aicrewd $PREVIOUS to this tree's build, through install-aicrewd.sh"
  dc stop sim-aicrewd >/dev/null
  into_container sim-aicrewd "$up/aicrewd"
  dc start sim-aicrewd >/dev/null
  waitfor "aicrewd's start after the upgrade" 120 op curl -fs --cacert /sim/tls/ca.pem https://sim-aicrewd:9443/healthz
  [ "$(installed sim-aicrewd sessiond $OPS_HOME/aicrew/bin/aicrewd)" = "$(digest "$up/aicrewd/prebuilt/aicrewd")" ] ||
    fail "sim-aicrewd does not run this tree's aicrewd after the upgrade"
  op sh -c 'ls "$HOME"/aicrew/lib/aicrew.db.backup-* "$HOME"/aicrew/bin/aicrewd.prev' >/dev/null 2>&1 ||
    fail "the installer left no store backup and no aicrewd.prev in sim-aicrewd"
  ev observation task="$TASK" what="aicrewd upgraded from $PREVIOUS to this tree's build by install-aicrewd.sh; the store backup and aicrewd.prev are kept"
  old_launcher_enters
  for role in coordinator worker indep; do
    svc=sim-$role
    step "the upgrade: $svc's aicrew-agent $PREVIOUS to this tree's build, through boot.sh"
    [ "$(installed "$svc" member /home/member/.local/bin/aicrew-agent)" = "$(digest "$STAGE/export/aicrew/$PREVIOUS/aicrew-agent-linux-$arch_bin")" ] ||
      fail "$svc does not run aicrew-agent $PREVIOUS before the upgrade"
    into_container "$svc" "$up/member"
    dc exec -T -u member -e AICREW_PREBUILT_DIR=/opt/aicrew-upgrade/prebuilt -e AICREW_NO_SERVICE=1 "$svc"       bash /opt/aicrew-upgrade/boot.sh > "$OUT/upgrade-boot-$role.log" 2>&1 ||
      fail "boot.sh did not upgrade $svc ($OUT/upgrade-boot-$role.log)"
    [ "$(installed "$svc" member /home/member/.local/bin/aicrew-agent)" = "$(digest "$up/member/prebuilt/aicrew-agent")" ] ||
      fail "$svc's aicrew-agent is not this tree's build after boot.sh"
    # docs/BRING-UP.md, "Upgrading a member": the rerun of join writes the
    # home's managed files, which the new binary does not rewrite.
    [ -n "$BELOW" ] || mupgrade_join "$role"
    # serve keeps the old binary until it starts again: the restart stands
    # for an installed member's service restart (with AICREW_NO_SERVICE=1
    # boot.sh does not restart it).
    since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    restarted=$SECONDS
    dc restart "$svc" >/dev/null
    served_since() { dc logs --no-color --since "$since" "$svc" 2>&1 | grep -q 'msg="the turn loop runs"'; }
    if [ -n "$BELOW" ]; then
      below_check "$role" "$since" "$restarted"
      continue
    fi
    waitfor "$svc's serve on the new aicrew-agent" 300 served_since
    mcheck "$role" > "$OUT/upgrade-check-$role.json" ||
      fail "aicrew-agent check is not green in $svc after the upgrade ($OUT/upgrade-check-$role.json)"
    python3 "$SIM/smoke.py" check "$OUT/upgrade-check-$role.json" "$PILOTSIM_AISKILLS_VERSION" ||
      fail "$svc's check report after the upgrade ($OUT/upgrade-check-$role.json)"
    python3 "$SIM/bringup.py" denyrules "$OUT/upgrade-check-$role.json" ||
      fail "$svc's check after the rerun and the restart says that managed deny rules are missing ($OUT/upgrade-check-$role.json)"
  done
  if [ -n "$BELOW" ]; then
    ev observation task="$TASK" what="each member's aicrew-agent upgraded from $PREVIOUS to this tree's build by boot.sh; aicrew-agent check is blocked on aimem $PILOTSIM_MEMBER_AIMEM_VERSION with the instruction to install aimem $PILOTSIM_AIMEM_VERSION from the export"
  else
    ev observation task="$TASK" what="each member's aicrew-agent upgraded from $PREVIOUS to this tree's build by boot.sh; aicrew-agent check is green"
  fi
  take upgrade-after quiet
  recheck
  same "$CYC/upgrade-before" "$CYC/upgrade-after"
  [ -z "$BELOW" ] || below_turn_and_fix
  for role in coordinator worker indep; do member resume "$role"; done
}
# old_launcher_enters: the independent member's launcher, still $PREVIOUS,
# starts anew against this tree's aicrewd: it leaves its session and enters
# another one, which its own requests confirm (CREW-CONTRACT.md, "A session is
# confirmed by its token").
old_launcher_enters() {
  local before
  step "the upgrade: sim-indep's aicrew-agent $PREVIOUS enters the upgraded aicrewd anew"
  before=$(indep_held) || fail "the independent member has no confirmed session after aicrewd's upgrade ($OUT/upgrade-state.json)"
  dc restart -t 30 sim-indep >/dev/null
  entered_anew() { local now; now=$(indep_held) && [ "$now" != "$before" ]; }
  waitfor "sim-indep in another session, confirmed, on aicrew-agent $PREVIOUS" 180 entered_anew
  ev observation task="$TASK" what="sim-indep's aicrew-agent $PREVIOUS entered the upgraded aicrewd anew, and its requests confirmed the session"
}
# indep_held: the ID of the independent member's session, which must be
# confirmed. The members are paused here, so their state says only that.
indep_held() {
  op aicrew team state --team "$TEAM_ID" > "$OUT/upgrade-state.json" && python3 -c 'import json,sys
s = [m.get("session") for m in json.load(open(sys.argv[1]))["members"] if m["label"] == "independent"][0]
sys.exit(1) if not s or s.get("unconfirmed") else print(s["id"])' "$OUT/upgrade-state.json"
}
# below_check ROLE SINCE STARTED (-below-minimum): what the member's serve
# does after the restart (at SINCE, when $SECONDS was STARTED), recorded and
# not required, and check, which must be blocked on aimem with the exact
# instruction (smoke.py below).
below_check() {
  local svc=sim-$1 rc=0 probe="no probe line" settled=no cur log= deadline=$(($3 + 120)) seen runs
  # The probe's outcome is serve's line for it (internal/agent/serve.go
  # serveModel, cmd/aicrew-agent's exit 2 on an unavailable model); none
  # within the deadline is no evidence of a probe, not a failed one. The
  # probe's line comes before the loop's line or serve's exit (member.sh's
  # line, written once serve has exited), so the wait goes on for one of
  # them. A log read after the deadline is not counted.
  while [ "$SECONDS" -lt "$deadline" ]; do
    cur=$(dc logs --no-color --since "$2" "$svc" 2>&1 || true)
    [ "$SECONDS" -le "$deadline" ] || break
    log=$cur
    probe=$(probe_outcome "$log")
    if [ "$probe" != "no probe line" ] &&
      grep -q -e 'msg="the turn loop runs"' -e 'member.sh: serve exited' <<<"$log"; then
      settled=yes
      break
    fi
    sleep 2
  done
  {
    echo "serve's model probe after the restart: $probe (within 120 s)"
    runs=$(serve_runs "$svc") || runs="(the process list could not be read)"
    echo "serve running: $runs"
    # The second source: serve's own line that its turn loop runs.
    echo "serve's log since the restart says the turn loop runs: $(grep -q 'msg="the turn loop runs"' <<<"$log" && echo yes || echo no) (the loop's line or serve's exit within 120 s: $settled)"
    echo "serve's log since the restart, read within 120 s:"
    tail -n 40 <<<"$log"
  } > "$OUT/upgrade-below-serve-$1.txt"
  seen=$(head -n 3 "$OUT/upgrade-below-serve-$1.txt" | tr '\n' ';') ||
    fail "the record of $svc after the upgrade ($OUT/upgrade-below-serve-$1.txt)"
  ev observation task="$TASK" what="$svc after the upgrade with aimem below the minimum: $seen"
  mcheck "$1" > "$OUT/upgrade-check-$1.json" || rc=$?
  [ "$rc" != 0 ] || fail "aicrew-agent check exited 0 in $svc with aimem below the minimum ($OUT/upgrade-check-$1.json)"
  python3 "$SIM/smoke.py" below "$OUT/upgrade-check-$1.json" "$ROOT/internal/agent/supported.json" \
    "$PILOTSIM_MEMBER_AIMEM_VERSION" /opt/aicrew-export > "$OUT/upgrade-instruction-$1.txt" ||
    fail "$svc's check report with aimem below the minimum ($OUT/upgrade-check-$1.json)"
}
# serve_runs SERVICE: yes when an aicrew-agent serve runs in it. The image
# has no procps: the process list is read from /proc.
serve_runs() {
  dc exec -T -u member "$1" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\0" " " < "$f"; echo; done 2>/dev/null | grep -q "^[^ ]*aicrew-agent serve " && echo yes || echo no'
}
# serving_since SERVICE SINCE: its serve, started at SINCE, passed the model
# probe and is in session; a serve that exited 2 since fails the run at once.
serving_since() {
  local log
  log=$(dc logs --no-color --since "$2" "$1" 2>&1 || true)
  if grep -q 'member.sh: serve exited 2' <<<"$log"; then
    fail "$1's serve exited 2 after it started again"
  fi
  grep -q 'msg="the turn loop runs"' <<<"$log"
}
# probe_outcome LOG: the model probe's outcome as serve logged it.
probe_outcome() {
  case $1 in
    *'the turn model is not available'*) echo "ran: the model is not available (serve exits 2)" ;;
    *'the turn model could not be verified'*) echo "ran: the model could not be verified (the loop starts)" ;;
    *'the turn model is available'*) echo "ran: the model is available" ;;
    *) echo "no probe line" ;;
  esac
}
# below_turn_and_fix (-below-minimum): the coordinator, resumed while its
# check is blocked, is offered a turn by the operator's nudge, and what it
# does is recorded from its turn log, serve's log and a snapshot of the
# store and the homes (upgrade-offered); then it is held again. Each member
# then runs the instruction its check printed, as printed and nothing else,
# and its check must be green; a member whose serve stopped (exit 2) has its
# service started again, as the operator starts a stopped service
# (`aicrew-agent service start`, cmd/aicrew-agent/service.go) once check is
# green, and must serve before the members resume.
below_turn_and_fix() {
  local role svc since before after deadline runs up ran=no seen instruction
  before=$(turn_mark coordinator)
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  member resume coordinator
  deadline=$((SECONDS + 120))
  member nudge coordinator "an offered turn while aimem is below the minimum"
  # The audit keeps this nudge: the second cycle's checks allow it (cycle.py).
  export PILOTSIM_OFFERED_NUDGES=1
  # A sample taken after the deadline is not counted.
  while [ "$SECONDS" -lt "$deadline" ]; do
    after=$(turn_mark coordinator)
    [ "$SECONDS" -le "$deadline" ] || break
    if [ "$after" != "$before" ]; then ran=yes; break; fi
    sleep 2
  done
  hold coordinator "the below-minimum instruction"
  after=$(turn_mark coordinator)
  {
    echo "a turn was offered (operator nudge) while check was blocked; turns before: ${before#* }, after: ${after#* }; a turn started within 120 s: $ran"
    echo "the coordinator's last turn record:"
    dc exec -T -u member sim-coordinator sh -c 'tail -n 1 /home/member/aicrew/agents/coordinator/logs/turns.jsonl 2>/dev/null || true'
    echo "serve's log since the nudge:"
    dc logs --no-color --since "$since" sim-coordinator 2>&1 | tail -n 40
  } > "$OUT/upgrade-below-turn.txt"
  take upgrade-offered
  seen=$(head -n 1 "$OUT/upgrade-below-turn.txt") || fail "the record of the coordinator's turn ($OUT/upgrade-below-turn.txt)"
  ev observation task="$TASK" what="$seen"
  for role in coordinator worker indep; do
    svc=sim-$role
    step "the below-minimum instruction in $svc, as check printed it"
    instruction=$(cat "$OUT/upgrade-instruction-$role.txt") || fail "no instruction from check for $svc ($OUT/upgrade-instruction-$role.txt)"
    [ -n "$instruction" ] || fail "check printed an empty instruction for $svc ($OUT/upgrade-instruction-$role.txt)"
    dc exec -T -u member "$svc" bash -c "$instruction" > "$OUT/upgrade-below-fix-$role.log" 2>&1 ||
      fail "the instruction check printed did not run in $svc ($OUT/upgrade-below-fix-$role.log)"
    # The upgrade's rerun of join, once aimem is at the minimum.
    mupgrade_join "$role"
    runs=$(serve_runs "$svc") || fail "the process list of $svc could not be read after the instruction"
    case $runs in
      yes) fixed_check "$role"; continue ;;
      no) ;;
      *) fail "the process list of $svc after the instruction: $runs" ;;
    esac
    step "$svc's service started again after the instruction: its serve had stopped"
    since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    deadline=$((SECONDS + 300))
    up=no
    dc restart "$svc" >/dev/null
    # Elapsed time, and a sample read after the deadline is not counted.
    while [ "$SECONDS" -lt "$deadline" ]; do
      if serving_since "$svc" "$since"; then
        [ "$SECONDS" -gt "$deadline" ] || up=yes
        break
      fi
      sleep 2
    done
    [ "$up" = yes ] || fail "$svc's serve was not in session within 300 s after it started again"
    fixed_check "$role"
    ev observation task="$TASK" what="$svc's serve had stopped after the upgrade, and the instruction check printed names no service start: the run started its service again after the instruction (dc restart, the operator's start of a stopped service), and it serves"
  done
  ev observation task="$TASK" what="the instruction check printed, run as printed in each member, brought check to supported (aimem $PILOTSIM_AIMEM_VERSION)"
}
# fixed_check ROLE: the member's check after the printed instruction, with
# its serve in session: ready on the tested aimem.
fixed_check() {
  mcheck "$1" > "$OUT/upgrade-check-fixed-$1.json" ||
    fail "aicrew-agent check is not green in sim-$1 after the instruction ($OUT/upgrade-check-fixed-$1.json)"
  python3 "$SIM/smoke.py" check "$OUT/upgrade-check-fixed-$1.json" "$PILOTSIM_AISKILLS_VERSION" ||
    fail "sim-$1's check report after the instruction ($OUT/upgrade-check-fixed-$1.json)"
}
# kept: after the second cycle, the first cycle's records read again: the
# homes' logs may only have grown.
kept() {
  begin upgrade-kept 300
  CYCLE=1 CYC=$OUT/cycle-1 TASK=$C1_TASK PULL=$C1_PULL MERGE=$C1_MERGE FIRST=$C1_FIRST
  take after-cycle-2 quiet
  recheck
  same "$CYC/upgrade-before" "$CYC/after-cycle-2" -grown
}

# ---- the members' hub names (aicrew task R4, criterion 6) -------------------------------
# hub_names: each member's launcher ensured the hub name of its membership
# after its entry and every resume, and logged it (internal/agent/teamname.go):
# LABEL.TEAM, at hub:LABEL.TEAM. The hub runs the tested aimem, whose
# team.names the credential aicrewd's hub entry carries (aimem identity peer
# provision lists every peer operation). The ordinary run reads every
# member's log, and resumes no session. The upgrade runs' members start
# before the binding's move, while it cannot carry team.names: there each
# member shows the once-per-run refusal in its log, and aicrewd's store holds
# no name and no right of the team. After the move each member's serve is
# restarted, as an operator does once the binding carries team.names, and its
# launcher ensures the name at that start.
hub_names() {
  local role name since
  begin team-name 300
  if [ -n "$UPGRADE" ]; then
    step "the members' hub names: refused under the per-operation binding, ensured after the move at the restart of each serve"
    for role in coordinator worker indep; do
      dc logs --no-color "sim-$role" > "$OUT/serve-$role-unmoved.log" 2>&1 || fail "the log of sim-$role"
      python3 "$SIM/hubname.py" -refused "$OUT/serve-$role-unmoved.log" >/dev/null ||
        fail "sim-$role's launcher did not log the refusal of its hub name under the per-operation binding ($OUT/serve-$role-unmoved.log)"
    done
    store_copy "$OUT/upgrade-rights/before" || fail "a copy of aicrewd's store before the members' restarts"
    python3 "$SIM/teamrights.py" none "$OUT/upgrade-rights/before" "$TEAM_ID" ||
      fail "aicrewd's store holds names or rights of the team before the members' restarts ($OUT/upgrade-rights/before)"
    for role in coordinator worker indep; do
      since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
      dc restart "sim-$role" >/dev/null
      waitfor "a hub-name answer in sim-$role's log after the restart of its serve" 300 name_answered "sim-$role" "$since"
      dc logs --no-color --since "$since" "sim-$role" > "$OUT/serve-$role.log" 2>&1 || fail "the log of sim-$role since its restart"
      name=$(python3 "$SIM/hubname.py" "$OUT/serve-$role.log" "${AICREW_ROLE[$role]}" "$TEAM") ||
        fail "sim-$role's launcher logged no hub name of its membership after the restart ($OUT/serve-$role.log)"
      ev observation task= what="sim-$role's launcher logged that it goes on without a hub name (team_names_no_credential) while the binding was the per-operation files, and ensured the hub name $name at the restart of its serve after the move"
    done
  else
    step "the members' hub names, as each member's launcher ensured them"
    for role in coordinator worker indep; do
      dc logs --no-color "sim-$role" > "$OUT/serve-$role.log" 2>&1 || fail "the log of sim-$role"
      name=$(python3 "$SIM/hubname.py" "$OUT/serve-$role.log" "${AICREW_ROLE[$role]}" "$TEAM") ||
        fail "sim-$role's launcher logged no hub name of its membership ($OUT/serve-$role.log)"
      ev observation task= what="sim-$role's launcher ensured the hub name $name"
    done
  fi
  ev scenario_end name="$SCENARIO" result=PASS
  SCENARIO=
}
# name_answered SERVICE SINCE: its launcher logged a definitive hub-name
# answer since SINCE: the name, or that it goes on without one.
name_answered() {
  local log
  log=$(dc logs --no-color --since "$2" "$1" 2>&1 || true)
  grep -qF -e 'msg="the hub name is ensured"' -e 'msg="the member goes on without a hub name"' <<<"$log"
}

# team_rights (the upgrade runs, after hub_names): the team was made by a
# release that knows no directions, and its members have had their next
# starts. aicrewd gave the default direction's rights with no command of the
# operator: `aicrew team mail show` says applied, aicrewd's store holds the
# names and the given rights and no direction the operator changed, and the
# hub takes the coordinator's message to the worker.
team_rights() {
  local lead worker indep
  begin team-rights 600
  CYCLE=team-rights CYC=$OUT/upgrade-rights
  step "the rights of a team from $PREVIOUS after its members' next starts"
  lead=$(hubname coordinator) && worker=$(hubname worker) && indep=$(hubname indep) || fail "the members' hub names"
  waitfor "the default direction on the hub" 300 directions mail-default.txt \
    "coordinator -> all: on (default), applied: 2 rights on the hub"
  store_copy "$CYC/given" || fail "a copy of aicrewd's store with the rights"
  python3 "$SIM/teamrights.py" given "$CYC/given" "$TEAM_ID" "$lead" \
    "$COORD_ID=$lead" "$WORKER_ID=$worker" "$INDEP_ID=$indep" ||
    fail "aicrewd's store does not hold the default direction's rights ($CYC/given)"
  round_trip coordinator worker upgrade-first "The first message after the upgrade."
  ev observation task= what="the team made by $PREVIOUS had no hub name and no right before its members' restarts after the binding's move; after them aicrewd gave the default direction's rights ($lead to $worker and $indep) with no command of the operator, and the coordinator's message to the worker and its reply passed the hub"
  ev scenario_end name="$SCENARIO" result=PASS
  SCENARIO=
}

if [ -n "$QUEUE" ]; then
  # The queue scenario in place of the cycles and the cases (e2e/pilotsim/queue.sh).
  . "$SIM/queue.sh"
elif [ -n "$UPGRADE" ]; then
  # The previous release's launchers do not report the pause they obey.
  REPORTS=
  cycle 1
  C1_TASK=$TASK C1_PULL=$PULL C1_MERGE=$MERGE C1_FIRST=$FIRST
  upgrade
  REPORTS=1
  AT_REVIEW=move_binding
  cycle 2
  AT_REVIEW=
  upgraded_delivery
  kept
  . "$SIM/mail.sh"
  hub_names
  team_rights
  docsteps_verify "pilot-sim-upgrade${BELOW:+-below-minimum}"
elif [ -z "$CHOSEN" ]; then
  cycle 1
  cycle 2
fi

# ---- the pilot cases (DESIGN-PILOT-SIMULATION section 6) --------------------------------
[ -n "$UPGRADE" ] || [ -n "$QUEUE" ] || . "$SIM/cases.sh"

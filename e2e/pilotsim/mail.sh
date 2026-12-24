# shellcheck shell=bash
# Messages between the members' hub names, for the message and removal cases
# (cases.sh) and the upgrade runs' team-rights scenario
# (scripts/pilot-sim.sh), sourced by both. CYCLE names the case or scenario
# in a failure, and CYC is the directory its records are kept in.

# member_scenario ROLE JSON: the member's scenario (aicrew-simclient), replaced
# by a rename, and only while the member is held and its turn has ended.
member_scenario() {
  printf '%s\n' "$2" | dc exec -T -u root "sim-$1" sh -c 'cat > /sim/scenario/member.json.new &&
    chmod 644 /sim/scenario/member.json.new && mv /sim/scenario/member.json.new /sim/scenario/member.json'
}
# mail_of ROLE: the member's record of its messages, copied to the case. Text
# of an entry that the client could not read fails the case at once, by the
# line; the copy has the whole text.
mail_of() {
  local why rc=0
  dc exec -T -u member "sim-$1" cat "$(mhome "$1")/logs/sim-mail.jsonl" > "$CYC/mail-$1.jsonl" || return 1
  why=$(python3 "$SIM/mailcheck.py" unread "$CYC/mail-$1.jsonl") || rc=$?
  [ "$rc" != 3 ] || fail "case $CYCLE: sim-$1: $why ($CYC/mail-$1.jsonl)"
  return "$rc"
}
mail_sent() { mail_of "$1" && python3 "$SIM/mailcheck.py" sent "$CYC/mail-$1.jsonl" "$2"; }
# mail_reached FROM TO KEY TEXT: the message of FROM to TO made its round trip.
mail_reached() {
  mail_of "$1" && mail_of "$2" &&
    python3 "$SIM/mailcheck.py" reached "$CYC/mail-$2.jsonl" "$CYC/mail-$1.jsonl" "$3" "$4"
}
# directions FILE STATE [ID OPTION...]: the document's line ID, mail-show
# without one, prints the direction whose line is STATE.
directions() {
  local file=$1 want=$2
  shift 2
  doc op /home/sessiond "${@:-mail-show}" > "$CYC/$file" && grep -qxF "$want" "$CYC/$file"
}
# send_turn FROM TO KEY TEXT: a turn of FROM that sends the message to TO, a
# hub name, or hub:cN#SEQ for a reply. No message between hub names wakes a
# member: the operator's notes give the turns.
send_turn() {
  hold "$1" "case $CYCLE: its message"
  member_scenario "$1" '{"mail":{"to":"'"$2"'","key":"'"$3"'","text":"'"$4"'"}}'
  member resume "$1"
  member nudge "$1" "case $CYCLE: send $3"
}
# round_trip FROM TO KEY TEXT: the message from FROM to TO and the reply back.
round_trip() {
  local name
  name=$(hubname "$2") || fail "case $CYCLE: sim-$2's hub name"
  send_turn "$1" "hub:$name" "$3" "$4"
  waitfor "the $1's message $3" 120 mail_sent "$1" "$3"
  member nudge "$2" "case $CYCLE: a turn that has $3"
  waitfor "the $2's reply to $3" 120 mail_replied "$1" "$2" "$3"
  member nudge "$1" "case $CYCLE: a turn that has the reply to $3"
  waitfor "message $3 in the $2's turn and its reply in the $1's" 120 mail_reached "$1" "$2" "$3" "$4"
}
hubname() { printf '%s.%s' "${AICREW_ROLE[$1]}" "$TEAM" | tr '[:upper:]' '[:lower:]'; }
# mail_replied FROM TO KEY: TO sent a reply to FROM's KEY.
mail_replied() {
  mail_of "$1" && mail_of "$2" &&
    python3 "$SIM/mailcheck.py" replied "$CYC/mail-$2.jsonl" "$CYC/mail-$1.jsonl" "$3"
}

"""The pilot simulation's checks of docs/BRING-UP.md's "Check:" sentences on
what the document's lines printed (e2e/docsteps/checks.json names each
sentence's check; task 01a22d8d-fe1d). Each compares the output with the
value the run knows, not only its form.

  bringup.py granted OUT TEAM       team setup's rerun printed "every project is
                                    granted to team TEAM" (check setup-rerun-granted)
  bringup.py access OUT USER...     aimem access list shows each USER enabled, with
                                    a token of its own named after it
                                    (member-user-token)
  bringup.py invitations JSON TEAM STATE LABEL...
                                    aicrew invitation list shows each LABEL's
                                    invitation of team TEAM once, every invitation
                                    with one of the product's states; with STATE
                                    other than "any", each LABEL's is in STATE
                                    (invitation-state, join-report)
  bringup.py versions DIR AIMEM CLIENT COMMIT
                                    DIR's agent-version.out is this tree's build
                                    (COMMIT), aimem-version.out is aimem AIMEM and
                                    client-version.out is CLIENT (tool-versions)
  bringup.py join OUT HOST ACCOUNT PROJECT INSTALLED
                                    join's report: ready, the forge HOST provisioned
                                    for ACCOUNT, and one skills: line for PROJECT
                                    whose installed lines name exactly the skills
                                    INSTALLED lists, one per line (join-report)
  bringup.py archinit OUT DIR       architect init ends with the ready line naming
                                    DIR and the line naming the credential's place
                                    in DIR/creds/ (architect-init-lines)
  bringup.py merges JSON TASK PULL  aicrew merges lists task TASK's attempt once,
                                    naming pull request PULL (architect-session-start)
  bringup.py escalations JSON ID    aicrew escalations list --open lists ID, a full
                                    id or the short form wait prints, once
                                    (architect-session-start)
  bringup.py team JSON TEAM ROLE... aicrew team show is team TEAM's and lists a
                                    member of each ROLE (team-ready)
  bringup.py denyrules JSON         aicrew-agent check --json after the upgrade's
                                    rerun and restart has no notice that the
                                    managed deny rules are missing
                                    (rerun-after-upgrade)
  bringup.py same TEXT JSON PROJECT aicrew-agent check's text and --json say the
                                    same: status ready, the warnings, the turn
                                    model available, each forge row and each
                                    project row column by column; no warning names
                                    PROJECT and each project is verified
                                    (team-ready, toolchain-shown)

Exit 0 when the output holds, 1 with the reasons otherwise, 2 on usage.
"""
import json
import os
import re
import sys


def lines(path):
    with open(path) as f:
        return f.read().splitlines()


def load(path):
    with open(path) as f:
        return json.load(f)


def granted(path, team):
    want = "every project is granted to team %s" % team
    return [] if want in lines(path) else ["no line %r in team setup's rerun" % want]


def access(path, users):
    out = lines(path)
    head = [n for n, l in enumerate(out) if l.split()[:4] == ["USER", "STATE", "GROUPS", "TOKENS"]]
    if len(head) != 1:
        return ["%d user tables in the access list" % len(head)]
    rows = {}
    for l in out[head[0] + 1:]:
        f = l.split(None, 3)
        if len(f) < 4:
            break
        rows[f[0]] = (f[1], f[3])
    errs = []
    for u in users:
        if u not in rows:
            errs.append("%s is not listed" % u)
            continue
        state, tokens = rows[u]
        if state != "enabled":
            errs.append("%s is %s" % (u, state))
        if not re.match(re.escape(u) + r" \([a-z]+, \d{4}-\d\d-\d\d \d\d:\d\dZ\)", tokens):
            errs.append("%s has no token of its own: %r" % (u, tokens))
    return errs


INVITATION_STATES = ("issued", "redeemed", "revoked", "locked")


def invitations(path, team, state, labels):
    invs = [i for i in load(path) or [] if i.get("team_name") == team]
    errs = []
    for i in invs:
        if i.get("state") not in INVITATION_STATES:
            errs.append("invitation %s has the state %r" % (i.get("id"), i.get("state")))
    for label in labels:
        states = [i.get("state") for i in invs if i.get("label") == label]
        if len(states) != 1:
            errs.append("%s's invitation of team %s is listed %d times" % (label, team, len(states)))
        elif state != "any" and states[0] != state:
            errs.append("%s's invitation is %s, not %s" % (label, states[0], state))
    return errs


def versions(d, aimem, client, commit):
    c = re.escape(commit[:12])
    want = {
        "agent-version": re.compile(r"aicrew-agent v\d+\.\d+\.\d+-(?:0\.)?\d{14}-%s(?:\+dirty)? \(%s(?:, modified)?\)" % (c, c)),
        "aimem-version": re.compile(re.escape("aimem v" + aimem)),
        "client-version": re.compile(re.escape(client + " (Claude Code)")),
    }
    errs = [] if len(commit) >= 12 else ["the build's commit %r is not known" % commit]
    for name, re_ in want.items():
        got = lines(os.path.join(d, name + ".out"))
        if len(got) != 1 or not re_.fullmatch(got[0]):
            errs.append("%s printed %r" % (name, got))
    return errs


INSTALLED = re.compile(r"  installed (\S+) \S+ \(\S+\) for \S+: \.claude/skills/(\S+)")


def join(path, host, account, project, installed):
    out = lines(path)
    errs = []
    if not out or out[0] != "status: ready":
        errs.append("the report does not start with 'status: ready': %r" % out[:1])
    if not any(l.startswith("forge %s: provisioned, account %s," % (host, account)) for l in out):
        errs.append("no line naming forge %s provisioned for %s" % (host, account))
    head = "skills: from the hub for project %s, " % project
    at = [n for n, l in enumerate(out) if l.startswith("skills: ")]
    if len(at) != 1 or not out[at[0]].startswith(head):
        return errs + ["the skills: lines are not one line %r: %r" % (head, [out[n] for n in at])]
    named = []
    for l in out[at[0] + 1:]:
        m = INSTALLED.fullmatch(l)
        if not m:
            break
        if m.group(1) != m.group(2):
            errs.append("an installed line names %s and the directory %s" % (m.group(1), m.group(2)))
        named.append(m.group(1))
    want = sorted(l.strip() for l in lines(installed) if l.strip())
    if not want or sorted(named) != want:
        errs.append("the skills: lines name %r, the home has %r" % (sorted(named), want))
    return errs


def archinit(path, d):
    out = [l for l in lines(path) if l.strip()]
    ready = "aicrew: the architect directory is ready; start Claude Code in %s" % d
    cred = re.compile(r"aicrew: put the architect credential in (%s/creds/[^/:\s]+): .* --output (\S+)" % re.escape(d))
    if len(out) < 2 or out[-2] != ready:
        return ["the output's line before the last is not %r: %r" % (ready, out[-2:])]
    m = cred.fullmatch(out[-1])
    if not m or m.group(1) != m.group(2):
        return ["the last line does not name the credential's place in %s/creds/: %r" % (d, out[-1])]
    return []


def merges(path, task, pull):
    listed = [m for m in load(path) or [] if (m.get("task") or {}).get("task_id") == task]
    if len(listed) != 1:
        return ["task %s is listed %d times" % (task, len(listed))]
    row = listed[0]
    ref = re.search(r"/pulls?/(\d+)$", row.get("result_ref") or "")
    errs = []
    if not ref or ref.group(1) != pull:
        errs.append("task %s's result %r is not pull request %s" % (task, row.get("result_ref"), pull))
    if row.get("pull") is not None and str(row["pull"].get("number")) != pull:
        errs.append("task %s's pull request is %r, not %s" % (task, row["pull"].get("number"), pull))
    return errs


def escalations(path, esc):
    ids = [e.get("id") for e in load(path) or []]
    found = [i for i in ids if i == esc or (i or "").startswith(esc + "-")]
    return [] if len(found) == 1 else ["escalation %s is listed %d times: %r" % (esc, len(found), ids)]


def team(path, name, roles):
    d = load(path)
    errs = [] if d.get("name") == name else ["the team is %r, not %s" % (d.get("name"), name)]
    have = [m.get("role") for m in d.get("members") or []]
    return errs + ["no member of role %s: %r" % (r, have) for r in roles if r not in have]


# The notice check gives when .claude/settings.json lacks managed deny
# rules: its start and the words after the counts, as the format in
# checker.checkDenyRules in internal/agent/check_installation.go writes
# them. bringup_test.py fails when that source no longer has them.
DENY_SOURCE = "internal/agent/check_installation.go"
DENY_NOTICE = (".claude/settings.json lacks ", " managed deny rules (first: ")


def denyrules(js):
    notices = load(js).get("notices") or []
    return ["a notice of missing deny rules: %s" % n for n in notices
            if n.startswith(DENY_NOTICE[0]) and DENY_NOTICE[1] in n]


def table(out, columns):
    """The rows under the header line that names columns, cut at each
    column's start in the header (check pads each column to a fixed width).
    The rows end at a line whose first cell is empty or holds a space."""
    words = " ".join(columns).split()
    at = [n for n, l in enumerate(out) if l.split() == words]
    if len(at) != 1:
        return None
    h = out[at[0]]
    starts, pos = [], 0
    for c in columns:
        pos = h.index(c, pos)
        starts.append(pos)
        pos += len(c)
    rows = []
    for l in out[at[0] + 1:]:
        cells = [l[s:e].strip() for s, e in zip(starts, starts[1:] + [len(l)])]
        if not cells[0] or re.search(r"\s", cells[0]):
            break
        rows.append(cells)
    return rows


FORGE = ["forge host", "account", "purpose", "state"]
PROJECT = ["project", "repository", "host", "account", "required", "access", "token", "state"]


def same(text, js, project):
    out = lines(text)
    d = load(js)
    errs = []
    if d.get("status") != "ready" or "status: ready" not in out:
        errs.append("status: text %r, JSON %r, not ready" % ([l for l in out if l.startswith("status: ")], d.get("status")))
    warnings = [l[len("warning: "):] for l in out if l.startswith("warning: ")]
    if warnings != (d.get("warnings") or []):
        errs.append("warnings: text %r, JSON %r" % (warnings, d.get("warnings")))
    for w in warnings:
        if re.search(r"(?<![\w.-])%s(?![\w-])" % re.escape(project), w):
            errs.append("a warning names project %s: %s" % (project, w))
    m = d.get("turn_model") or {}
    want = "turn model: " + (m.get("configured") or "(the client's default)")
    if m.get("resolved"):
        want += " -> " + m["resolved"]
    want += " (%s)" % m.get("state")
    if m.get("state") != "available" or want not in out:
        errs.append("the turn model is not %r and available" % want)
    forge = table(out, FORGE)
    want = [[f.get("host"), f.get("account"), f.get("purpose"), f.get("state")] for f in d.get("forge") or []]
    if forge != want:
        errs.append("forge rows: text %r, JSON %r" % (forge, want))
    projects = table(out, PROJECT)
    want = [[p.get("project"), p.get("repository"), p.get("host"), p.get("account") or "(none)", p.get("required"),
             p.get("access") or "-", p.get("token") or "-", p.get("state")] for p in d.get("projects") or []]
    if not want:
        errs.append("the JSON has no project")
    if projects != want:
        errs.append("project rows: text %r, JSON %r" % (projects, want))
    for p in d.get("projects") or []:
        if p.get("state") != "verified":
            errs.append("project %s, %s: %s, not verified" % (p.get("project"), p.get("repository"), p.get("state")))
    return errs


COMMANDS = {
    "granted": (2, lambda a: granted(a[0], a[1])),
    "access": (2, lambda a: access(a[0], a[1:])),
    "invitations": (4, lambda a: invitations(a[0], a[1], a[2], a[3:])),
    "versions": (4, lambda a: versions(*a[:4])),
    "join": (5, lambda a: join(*a[:5])),
    "archinit": (2, lambda a: archinit(a[0], a[1])),
    "merges": (3, lambda a: merges(*a[:3])),
    "escalations": (2, lambda a: escalations(a[0], a[1])),
    "team": (3, lambda a: team(a[0], a[1], a[2:])),
    "denyrules": (1, lambda a: denyrules(a[0])),
    "same": (3, lambda a: same(*a[:3])),
}
EXACT = {"granted", "versions", "join", "archinit", "merges", "escalations", "denyrules", "same"}


def main(argv):
    cmd = COMMANDS.get(argv[0] if argv else "")
    if cmd is None or len(argv) - 1 < cmd[0] or (argv[0] in EXACT and len(argv) - 1 != cmd[0]):
        print(__doc__, file=sys.stderr)
        return 2
    errs = cmd[1](argv[1:])
    for e in errs:
        print("bringup:", e, file=sys.stderr)
    return 1 if errs else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

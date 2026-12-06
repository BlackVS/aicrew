"""The pilot simulation's checks of docs/BRING-UP.md's "Check:" sentences on
what the document's lines printed (e2e/docsteps/checks.json names each
sentence's check; task 01a22d8d-fe1d).

  bringup.py granted OUT TEAM       team setup's rerun printed "every project is
                                    granted to team TEAM" (check setup-rerun-granted)
  bringup.py access OUT USER...     aimem access list shows each user enabled,
                                    with a live token of its own (member-user-token)
  bringup.py invitations JSON [LABEL...]
                                    aicrew invitation list shows a state for each
                                    invitation; each LABEL's is redeemed
                                    (invitation-state, join-report)
  bringup.py versions DIR AIMEM     DIR's agent-version.out, aimem-version.out and
                                    client-version.out print a version each, aimem's
                                    AIMEM (tool-versions)
  bringup.py join OUT HOST ACCOUNT PROJECT
                                    join's report: ready, the forge host provisioned
                                    for ACCOUNT, and the skills: lines (join-report)
  bringup.py archinit OUT           architect init ends with the ready line and the
                                    credential's line (architect-init-lines)
  bringup.py merges JSON TASK PULL  aicrew merges lists task TASK's attempt, with
                                    pull request PULL where it names one
                                    (architect-session-start)
  bringup.py escalations JSON ID    aicrew escalations list --open lists ID, a full
                                    id or the short form wait prints, once
                                    (architect-session-start)
  bringup.py team JSON ROLE...      aicrew team show lists a member of each ROLE
                                    (team-ready)
  bringup.py denyrules JSON         aicrew-agent check --json after the upgrade's
                                    rerun and restart has no notice that the
                                    managed deny rules are missing
                                    (rerun-after-upgrade)
  bringup.py same TEXT JSON PROJECT aicrew-agent check's text and --json say the
                                    same, with no warning naming PROJECT and each
                                    project verified (team-ready, toolchain-shown)

Exit 0 when the output holds, 1 with the reasons otherwise.
"""
import json
import os
import re
import sys


def lines(path):
    with open(path) as f:
        return f.read().splitlines()


def granted(path, team):
    want = "every project is granted to team %s" % team
    return [] if want in lines(path) else ["no line %r in team setup's rerun" % want]


def access(path, users):
    rows = {}
    for l in lines(path):
        f = l.split()
        if len(f) >= 4 and f[1] in ("enabled", "disabled"):
            rows[f[0]] = (f[1], " ".join(f[3:]))
    errs = []
    for u in users:
        if u not in rows:
            errs.append("%s is not listed" % u)
        elif rows[u][0] != "enabled" or not rows[u][1].startswith(u + " ("):
            errs.append("%s: %s, tokens %r" % (u, rows[u][0], rows[u][1]))
    return errs


def invitations(path, labels):
    with open(path) as f:
        invs = json.load(f) or []
    errs = []
    if not invs:
        errs.append("no invitation is listed")
    for i in invs:
        if not i.get("state"):
            errs.append("invitation %s has no state" % i.get("id"))
    for label in labels:
        states = [i.get("state") for i in invs if i.get("label") == label]
        if "redeemed" not in states:
            errs.append("%s's invitation is not redeemed: %r" % (label, states))
    return errs


VERSIONS = {
    "agent-version": re.compile(r"aicrew-agent v\d+\.\d+\.\d+\S*( \(\S+\))?"),
    "client-version": re.compile(r"\d+\.\d+\.\d+ \(Claude Code\)"),
}


def versions(d, aimem):
    errs = []
    for name, want in list(VERSIONS.items()) + [("aimem-version", re.compile(re.escape("aimem v" + aimem)))]:
        got = lines(os.path.join(d, name + ".out"))
        if len(got) != 1 or not want.fullmatch(got[0]):
            errs.append("%s printed %r" % (name, got))
    return errs


def join(path, host, account, project):
    out = lines(path)
    errs = []
    if "status: ready" not in out:
        errs.append("no line 'status: ready'")
    if not any(l.startswith("forge %s: provisioned, account %s" % (host, account)) for l in out):
        errs.append("no line naming forge %s provisioned for %s" % (host, account))
    head = "skills: from the hub for project %s, " % project
    at = [n for n, l in enumerate(out) if l.startswith(head)]
    if len(at) != 1:
        errs.append("%d lines %r" % (len(at), head))
    elif not out[at[0] + 1:at[0] + 2] or not out[at[0] + 1].startswith("  installed "):
        errs.append("the skills: line names nothing installed")
    return errs


def archinit(path):
    out = [l for l in lines(path) if l.strip()]
    if len(out) < 2 or not out[-2].startswith("aicrew: the architect directory is ready") \
            or not out[-1].startswith("aicrew: put the architect credential in "):
        return ["the output does not end with the ready line and the credential's line: %r" % out[-2:]]
    return []


def merges(path, task, pull):
    with open(path) as f:
        listed = [m for m in json.load(f) or [] if (m.get("task") or {}).get("task_id") == task]
    if len(listed) != 1:
        return ["task %s is listed %d times" % (task, len(listed))]
    seen = listed[0].get("pull")
    if seen is not None and seen.get("number") != int(pull):
        return ["task %s's pull request is %r, not %s" % (task, seen.get("number"), pull)]
    return []


def escalations(path, esc):
    with open(path) as f:
        ids = [e.get("id") for e in json.load(f) or []]
    found = [i for i in ids if i == esc or (i or "").startswith(esc + "-")]
    return [] if len(found) == 1 else ["escalation %s is listed %d times: %r" % (esc, len(found), ids)]


def team(path, roles):
    with open(path) as f:
        have = [m.get("role") for m in json.load(f).get("members") or []]
    return ["no member of role %s: %r" % (r, have) for r in roles if r not in have]


def denyrules(js):
    with open(js) as f:
        notices = json.load(f).get("notices") or []
    return ["a notice of missing deny rules: %s" % n for n in notices if "managed deny rules" in n]


def same(text, js, project):
    out = lines(text)
    with open(js) as f:
        d = json.load(f)
    errs = []
    if "status: %s" % d.get("status") not in out:
        errs.append("the text has no line 'status: %s'" % d.get("status"))
    warnings = [l[len("warning: "):] for l in out if l.startswith("warning: ")]
    if warnings != (d.get("warnings") or []):
        errs.append("warnings: text %r, JSON %r" % (warnings, d.get("warnings")))
    for w in warnings:
        if "project %s " % project in w:
            errs.append("a warning names project %s: %s" % (project, w))
    model = d.get("turn_model") or {}
    if not any(l.startswith("turn model: ") and l.endswith("(%s)" % model.get("state")) for l in out):
        errs.append("the text's turn model line does not say %r" % model.get("state"))
    rows = [l.split() for l in out]
    for f in d.get("forge") or []:
        if [f.get("host"), f.get("account"), f.get("purpose"), f.get("state")] not in [r[:4] for r in rows]:
            errs.append("the text has no forge row %r" % f)
    projects = d.get("projects") or []
    if not projects:
        errs.append("the JSON has no project")
    for p in projects:
        if not any(r[:2] == [p.get("project"), p.get("repository")] and r[-1] == p.get("state") for r in rows):
            errs.append("the text has no project row %r" % p)
        if p.get("state") != "verified":
            errs.append("project %s, %s: %s, not verified" % (p.get("project"), p.get("repository"), p.get("state")))
    return errs


COMMANDS = {
    "granted": (2, lambda a: granted(a[0], a[1])),
    "access": (2, lambda a: access(a[0], a[1:])),
    "invitations": (1, lambda a: invitations(a[0], a[1:])),
    "versions": (2, lambda a: versions(a[0], a[1])),
    "join": (4, lambda a: join(*a[:4])),
    "archinit": (1, lambda a: archinit(a[0])),
    "merges": (3, lambda a: merges(*a[:3])),
    "escalations": (2, lambda a: escalations(a[0], a[1])),
    "team": (2, lambda a: team(a[0], a[1:])),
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

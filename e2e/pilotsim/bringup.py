"""The pilot simulation's checks of docs/BRING-UP.md's "Check:" sentences on
what the document's lines printed (e2e/docsteps/checks.json names each
sentence's check; task 01a22d8d-fe1d). Each compares the output with the
value the run knows, not only its form.

  bringup.py granted OUT TEAM       team setup's rerun printed "every project is
                                    granted to team TEAM" (check setup-rerun-granted)
  bringup.py access OUT SINCE USER...
                                    aimem access list shows each USER enabled, with
                                    a user token named after it that expires after
                                    SINCE (the run's start, YYYY-MM-DDTHH:MM:SSZ)
                                    (member-user-token)
  bringup.py invitations JSON TEAM STATE LABEL...
                                    aicrew invitation list shows each LABEL's
                                    invitation of team TEAM once, every invitation
                                    with one of the product's states; with STATE
                                    other than "any", each LABEL's is in STATE
                                    (invitation-state, join-report)
  bringup.py versions DIR AIMEM CLIENT COMMIT BUILD
                                    DIR's agent-version.out is the line of the
                                    staged agent, as BUILD (its go version -m)
                                    gives it, built from COMMIT; aimem-version.out
                                    is aimem AIMEM and client-version.out is CLIENT
                                    (tool-versions)
  bringup.py join OUT HOST ACCOUNT PROJECT INSTALLED SKILLS
                                    join's report: ready, the forge HOST provisioned
                                    for ACCOUNT, and one skills: line for PROJECT
                                    whose installed lines name exactly the skills
                                    INSTALLED lists, one per line, each of the
                                    ai-skills release SKILLS (join-report)
  bringup.py archinit OUT DIR       architect init ends with the ready line naming
                                    DIR and the line naming DIR's credential file,
                                    the one the seat reads (architect-init-lines)
  bringup.py merges JSON TASK URL   aicrew merges lists task TASK's attempt once,
                                    with the pull request at URL, open
                                    (architect-session-start)
  bringup.py escalations JSON ID    aicrew escalations list --open lists ID, a full
                                    id or the short form wait prints, once
                                    (architect-session-start)
  bringup.py team JSON TEAM ROLE=JOIN...
                                    aicrew team show is team TEAM's, the team each
                                    JOIN report names, and its one member of each
                                    ROLE is the agent JOIN names (team-ready)
  bringup.py denyrules JSON         aicrew-agent check --json after the upgrade's
                                    rerun and restart has no notice that the
                                    managed deny rules are missing
                                    (rerun-after-upgrade)
  bringup.py gatebinding JSON before CONFIG | JSON after
                                    aicrew gate --json for an attempt whose
                                    pull request is open read the board's
                                    gates G7, G8 and G10; before the
                                    binding's move G10 says the binding has no
                                    task.read credential, and G8 that it has
                                    no review.read one when aicrewd.json
                                    CONFIG's hub entry main names no
                                    review.read file, else G8 is the read's
                                    answer that a person merges;
                                    after it no gate says
                                    either (the upgrade scenario's move)
  bringup.py same TEXT JSON PROJECT REPOSITORY HOST ACCOUNT REQUIRED
                                    aicrew-agent check's text is, line by line,
                                    the report its --json gives, as check prints
                                    it; one status line, ready; the turn model
                                    available; no warning names PROJECT; and the
                                    project table is one row, PROJECT's
                                    REPOSITORY on HOST for ACCOUNT, REQUIRED
                                    access, verified, its token too (team-ready,
                                    toolchain-shown)

Exit 0 when the output holds, 1 with the reasons otherwise, 2 on usage.
"""
import json
import os
import re
import sys
from datetime import datetime


def lines(path):
    with open(path) as f:
        return f.read().splitlines()


def load(path):
    with open(path) as f:
        return json.load(f)


def granted(path, team):
    want = "every project is granted to team %s" % team
    out = lines(path)
    said = [l for l in out if "granted to team" in l]
    # cmd/aicrew/teamsetup.go prints it last, and only when every project is granted.
    return [] if said == [want] and out[-1] == want else ["the rerun's grant lines are %r, not %r last" % (said, want)]


def access(path, since, users):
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
        n = sum(1 for l in out if l.split()[:1] == [u])
        if n > 1:
            errs.append("%s is listed %d times" % (u, n))
        if u not in rows:
            errs.append("%s is not listed" % u)
            continue
        state, tokens = rows[u]
        if state != "enabled":
            errs.append("%s is %s" % (u, state))
        live = [t for t in TOKEN.findall(tokens)
                if t[0] == u and t[1] == "user" and datetime.strptime(t[2], "%Y-%m-%d %H:%M") > since]
        if not live:
            errs.append("%s has no user token of its own that expires after %s: %r" % (u, since, tokens))
    return errs


# A token in the TOKENS column: NAME (KIND, YYYY-MM-DD HH:MMZ), its expiry.
TOKEN = re.compile(r"(\S+) \(([a-z]+), (\d{4}-\d\d-\d\d \d\d:\d\d)Z\)")


def utc(stamp):
    """A time the caller passes, as date -u +%Y-%m-%dT%H:%M:%SZ prints it."""
    return datetime.strptime(stamp, "%Y-%m-%dT%H:%M:%SZ")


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


def build(path):
    """The module version, commit and modified flag that `go version -m`
    printed for the staged agent (path)."""
    info = {}
    for l in lines(path):
        f = l.split("\t")
        if len(f) >= 4 and f[1] == "mod":
            info["version"] = f[3]
        elif len(f) == 3 and f[1] == "build" and "=" in f[2]:
            k, v = f[2].split("=", 1)
            info[k] = v
    return info


def versions(d, aimem, client, commit, buildinfo):
    b = build(buildinfo)
    errs = []
    if not commit or b.get("vcs.revision") != commit:
        errs.append("the staged agent's commit %r is not the run's %r" % (b.get("vcs.revision"), commit))
    # The line version.Info.Line prints, from what Go stamped in the build.
    v = b.get("version")
    agent = "aicrew-agent %s (%s%s)" % (v if v and v != "(devel)" else "dev", (b.get("vcs.revision") or "")[:12],
                                        ", modified" if b.get("vcs.modified") == "true" else "")
    want = {"agent-version": agent, "aimem-version": "aimem v" + aimem, "client-version": client + " (Claude Code)"}
    for name, line in want.items():
        got = lines(os.path.join(d, name + ".out"))
        if got != [line]:
            errs.append("%s printed %r, not %r" % (name, got, line))
    return errs


INSTALLED = re.compile(r"  installed (\S+) \S+ \(\S+\) for \S+: \.claude/skills/(\S+)")


def join(path, host, account, project, installed, skills):
    out = lines(path)
    errs = []
    status = [l for l in out if l.startswith("status: ")]
    if not out or out[0] != "status: ready" or status != ["status: ready"]:
        errs.append("the report's status lines are %r, not 'status: ready' first and alone" % status)
    # join prints a reason only for a blocked report (internal/agent/join.go).
    errs += ["the report gives a blocker's %r" % l for l in out if l.startswith("reason: ")]
    forge = [l for l in out if l.startswith("forge %s:" % host)]
    if len(forge) != 1 or not forge[0].startswith("forge %s: provisioned, account %s," % (host, account)):
        errs.append("the lines on forge %s are %r, not one provisioned for %s" % (host, forge, account))
    head = "skills: from the hub for project %s, " % project
    at = [n for n, l in enumerate(out) if l.startswith("skills: ")]
    if len(at) != 1 or not out[at[0]].startswith(head):
        return errs + ["the skills: lines are not one line %r: %r" % (head, [out[n] for n in at])]
    named = []
    for n, l in enumerate(out[at[0] + 1:], at[0] + 1):
        m = INSTALLED.fullmatch(l)
        if not m:
            stray = [x for x in out[n:] if x.startswith("  installed ")]
            if stray:
                errs.append("installed lines after the skills: lines: %r" % stray)
            break
        want = "  installed %s %s (release) for claude: .claude/skills/%s" % (m.group(1), skills, m.group(1))
        if l != want:
            errs.append("an installed line is %r, not %r" % (l, want))
        named.append(m.group(1))
    want = sorted(l.strip() for l in lines(installed) if l.strip())
    if not want or sorted(named) != want:
        errs.append("the skills: lines name %r, the home has %r" % (sorted(named), want))
    return errs


# Where the seat reads the architect credential, in its directory: the
# constant CredentialFile in internal/architect/architect.go.
# bringup_test.py fails when that source no longer has it.
ARCH_SOURCE = "internal/architect/architect.go"
ARCH_CREDENTIAL = "creds/aicrew.architect"


def archinit(path, d):
    out = [l for l in lines(path) if l.strip()]
    cred = "%s/%s" % (d, ARCH_CREDENTIAL)
    want = ["aicrew: the architect directory is ready; start Claude Code in %s" % d,
            "aicrew: put the architect credential in %s: `aicrew architect credential issue --label LABEL"
            " --output FILE`, FILE being that file" % cred]
    return [] if out[-2:] == want else ["the output does not end with %r: %r" % (want, out[-2:])]


def merges(path, task, url):
    """url: the pull request's page, https://HOST/OWNER/REPO/pulls/N."""
    listed = [m for m in load(path) or [] if (m.get("task") or {}).get("task_id") == task]
    if len(listed) != 1:
        return ["task %s is listed %d times" % (task, len(listed))]
    row = listed[0]
    errs = []
    if row.get("result_ref") != url:
        errs.append("task %s's result %r is not %s" % (task, row.get("result_ref"), url))
    pull = row.get("pull")
    if pull is not None:
        number = url.rsplit("/", 1)[-1]
        if (str(pull.get("number")), pull.get("url"), pull.get("state")) != (number, url, "open"):
            errs.append("task %s's pull request is %r, not %s open" % (task, pull, url))
    return errs


def escalations(path, esc):
    listed = load(path) or []
    ids = [e.get("id") for e in listed]
    found = [e for e in listed if e.get("id") == esc or (e.get("id") or "").startswith(esc + "-")]
    if len(found) != 1:
        return ["escalation %s is listed %d times: %r" % (esc, len(found), ids)]
    # An answered escalation carries its answer (internal/store/escalations.go).
    return [] if "answer" not in found[0] else ["escalation %s is answered: %r" % (esc, found[0]["answer"])]


JOINED = re.compile(r"agent: (\S+)  team: (\S+)")


def team(path, name, joins):
    """joins: ROLE=JOIN, the join report of the member that joined as ROLE;
    its "agent: ID  team: ID" line names the member and the team."""
    d = load(path)
    errs = [] if d.get("name") == name else ["the team is %r, not %s" % (d.get("name"), name)]
    for j in joins:
        role, report = j.split("=", 1)
        said = [l for l in lines(report) if l.startswith("agent: ")]
        m = [JOINED.fullmatch(l) for l in lines(report)[1:2] if said == [l]]
        if not m or not m[0]:
            errs.append("the join report %s names no agent and team" % report)
            continue
        agent, team_id = m[0].groups()
        if d.get("id") != team_id:
            errs.append("the team's id is %r, %s's join names %s" % (d.get("id"), role, team_id))
        have = [x.get("agent_id") for x in d.get("members") or [] if x.get("role") == role]
        if have != [agent]:
            errs.append("the members of role %s are %r, not the one that joined, %s" % (role, have, agent))
        roles = [x.get("role") for x in d.get("members") or [] if x.get("agent_id") == agent]
        if roles != [role]:
            errs.append("%s is a member as %r, not only as %s" % (agent, roles, role))
    return errs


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


# The gate check's words for a binding of the per-operation files: G10's
# sentence (internal/gatecheck/hubgates.go, ErrNoTaskRead) and the reason
# G8 and G9 give when the binding cannot read reviews
# (internal/server/reviews.go, reviewNoReviewRead).
GATE_SOURCE = ("internal/gatecheck/hubgates.go", "internal/server/reviews.go")
NO_TASK_READ = "the hub binding has no task.read credential: move it to one peer credential (aicrew hub add)"
NO_REVIEW_READ = "no_review_read_credential"
# G8 after a read in the scenario's state before the move: the attempt is
# held, its authors are mapped and no review is counted (hubgates.go,
# internalNone).
READ_NONE_PERSON = "no holder of the reviewer or architect role in the team is outside the authors: a person merges"
# The board's gates, which the check reads only after G1 and G3 (the
# forge identity and the pull request's read).
BOARD_GATES = ("G7 external review", "G8 internal review", "G10 size")
# The texts of a board gate that was not read (internal/gatecheck/gatecheck.go
# and hubgates.go): the check stopped before it ("not read", "not read: ..."),
# the hub's peer reads are absent, or the read was refused or failed. Before
# the move G8 is such a failed read, with NO_REVIEW_READ as its reason, when
# the start release's hub entry names no review.read file (a start before
# v0.12.0, whose `aicrew hub add` did not know the file); a start whose entry
# names it reads the reviews before the move, and G8 is then READ_NONE_PERSON.
NOT_READ = ("not read", "the hub's peer reads are not configured",
            "the hub's board read gives no typed size for the task")
READ_FAILED = ("could not be read", "cannot be read")
# The hub entry the scenario's `aicrew hub add main` writes.
HUB_ENTRY = "main"


def review_read_of(config):
    """Whether aicrewd.json's hub entry HUB_ENTRY names a review.read file,
    and why not when that cannot be told: (True|False, "") or (None, why).
    The entry is what the start release's `aicrew hub add` wrote; before
    the move it holds the per-operation files only."""
    try:
        hubs = load(config).get("aimem_hubs") or []
    except (OSError, ValueError) as e:
        return None, "the config could not be read: %s" % e
    entries = [h for h in hubs if isinstance(h, dict) and h.get("name") == HUB_ENTRY]
    if len(entries) != 1:
        return None, "the config names it %d times, not once" % len(entries)
    if entries[0].get("peer_token_file"):
        return None, "it names peer_token_file already"
    return bool(entries[0].get("review_read_token_file")), ""


def gatebinding(js, when, config=None):
    if when not in ("before", "after"):
        return ["the moment is %r, not before or after" % when]
    if (when == "before") != (config is not None):
        return ["the hub's config is given before the move only"]
    review_read, entry_err = review_read_of(config) if config is not None else (None, "")
    res = {}
    errs = []
    # opapi.GateAnswer, as aicrew gate --json prints it.
    for r in load(js).get("gates") or []:
        if r.get("gate") in res:
            errs.append("gate %s is answered twice" % r.get("gate"))
        res[r.get("gate")] = r.get("text") or ""
    for g in BOARD_GATES:
        t = res.get(g)
        if t is None:
            errs.append("no answer for %s" % g)
        elif not t or t in NOT_READ or t.startswith("not read:"):
            errs.append("%s was not read: %r" % (g, t))
        elif when == "after" and any(w in t for w in READ_FAILED):
            errs.append("%s was not read after the move: %s" % (g, t))
    if when == "before":
        if res.get("G10 size") != NO_TASK_READ:
            errs.append("G10 does not say that the binding has no task.read credential: %r" % res.get("G10 size"))
        g8 = res.get("G8 internal review") or ""
        if review_read is None:
            errs.append("the hub entry %r before the move: %s" % (HUB_ENTRY, entry_err))
        elif not review_read and NO_REVIEW_READ not in g8:
            errs.append("G8 does not say that the binding has no review.read credential: %r" % g8)
        elif review_read and g8 != READ_NONE_PERSON:
            errs.append("G8 is not the answer of a read, though the hub entry names a review.read file: %r" % g8)
    else:
        for g, t in sorted(res.items()):
            if NO_TASK_READ in t or NO_REVIEW_READ in t:
                errs.append("%s still says the binding lacks a credential: %s" % (g, t))
    return errs


def render(d):
    """The text aicrew-agent check prints for its JSON report d, line by
    line, as cmd/aicrew-agent/check.go prints it: the status, printWarnings,
    printCheck and printServiceCheck."""
    out = ["status: %s" % d.get("status")]
    out += ["warning: %s" % w for w in d.get("warnings") or []]
    out.append("aicrew-agent: %s" % (d.get("aicrew_agent") or {}).get("version"))
    o = d.get("operator_cli")
    if o is not None:
        out.append("aicrew (operator CLI): %s (%s)" % (o.get("version") or "not found", o.get("state")))
    for c in d.get("components") or []:
        found = c.get("found") or ("" if c.get("state") == "missing" else c.get("detail"))
        out.append("%s: %s (%s)" % (c.get("name"), found or "not found", c.get("state")))
    for c in d.get("clients") or []:
        mcp = ", aimem MCP " + c["aimem_mcp"] if c.get("aimem_mcp") else ""
        out.append("%s: %s (%s)%s" % (c.get("name"), c.get("found") or "not found", c.get("state"), mcp))
    m = d.get("turn_model")
    if m is not None:
        resolved = " -> " + m["resolved"] if m.get("resolved") else ""
        out.append("turn model: %s%s (%s)" % (m.get("configured") or "(the client's default)", resolved, m.get("state")))
    disk = d.get("home_disk")
    if disk is not None:
        out.append("home disk: %.1f GiB free of %.1f GiB (%d%%)" % (
            disk["free_bytes"] / 2**30, disk["total_bytes"] / 2**30, disk["free_percent"]))
    if d.get("host_load") is not None:
        out.append("host load limit: threads: %d" % d["host_load"]["threads"])
    if d.get("entry") is not None:
        out.append("entry: %s" % d["entry"].get("line"))
    # hub_name.lines are the section's lines as the text prints them, the
    # first under its label (internal/agent/checkhubname.go).
    for n, l in enumerate((d.get("hub_name") or {}).get("lines") or []):
        out.append("  " + l if n else "hub name: " + l)
    row = "%-28s %-24s %-11s %s"
    if d.get("forge"):
        out.append(row % ("forge host", "account", "purpose", "state"))
        out += [row % (f.get("host"), f.get("account"), f.get("purpose"), f.get("state")) for f in d["forge"]]
    row = "%-20s %-44s %-24s %-20s %-8s %-8s %-12s %s"
    if d.get("projects"):
        out.append(row % ("project", "repository", "host", "account", "required", "access", "token", "state"))
        out += [row % (p.get("project"), p.get("repository"), p.get("host"), p.get("account") or "not found",
                       p.get("required"), p.get("access") or "-", p.get("token") or "-", p.get("state"))
                for p in d["projects"]]
    a = d.get("automations")
    if a is not None:
        out.append("automations of attempt %s:" % a["attempt"] if a.get("attempt") else
                   "automations (the release's defaults; no open attempt names a process pin):")
        if not a.get("entries"):
            out.append("  none")
        else:
            out.append("  %-24s %-28s %-10s %s" % ("name", "runs at", "source", "commit"))
        for e in a.get("entries") or []:
            at = ", ".join([e.get("point") or ""] + (e.get("events") or []))
            at = (at[2:] if at.startswith(", ") else at) or "-"
            command = "  " + " ".join(e["command"]) if e.get("command") else ""
            out.append("  %-24s %-28s %-10s %s%s" % (e.get("name"), at, e.get("source"), e.get("commit") or "-", command))
    out += ["notice: %s" % n for n in d.get("notices") or []]
    out += ["to do: %s" % i for i in d.get("instructions") or []]
    s = d.get("service") or {}
    if s.get("status") is not None:
        out.append("service: %s: %s (%s)" % (s["status"].get("name"), s.get("state"), s["status"].get("manager")))
    elif s.get("detail"):
        out.append("service: %s (%s)" % ((s.get("state") or "").replace("_", " "), s["detail"]))
    else:
        out.append("service: %s" % s.get("state"))
    if s.get("to_do"):
        out.append("to do: %s" % s["to_do"])
    return out


def same(text, js, project, repository, host, account, required):
    out = lines(text)
    d = load(js)
    errs = []
    status = [l for l in out if l.startswith("status: ")]
    if d.get("status") != "ready" or status != ["status: ready"]:
        errs.append("status: text %r, JSON %r, not ready" % (status, d.get("status")))
    # A blocker sets reason, and a client's missing skills are one
    # (checker.block in internal/agent/check.go); the text prints neither.
    if "reason" in d:
        errs.append("the JSON gives a blocker's reason: %r" % d["reason"])
    for c in d.get("clients") or []:
        if c.get("missing_skills"):
            errs.append("client %s misses the skills %r" % (c.get("name"), c["missing_skills"]))
    # The two are of different moments: a refresh of the session between them
    # gives the last contact another time, and the disk's free room changes.
    out, want = [[re.sub(r"[\d.]+ GiB free of ([\d.]+ GiB) \(\d+%\)", r"FREE of \1",
                         re.sub(r"^(entry: in session, last contact with aicrewd at )\S+$", r"\1TIME", l)) for l in ls]
                 for ls in (out, render(d))]
    if out != want:
        n = next((i for i, (a, b) in enumerate(zip(out, want)) if a != b), min(len(out), len(want)))
        errs.append("the text is not the JSON's report from line %d: %r, the JSON's %r" % (n + 1, out[n:n + 1], want[n:n + 1]))
    for w in d.get("warnings") or []:
        if re.search(r"(?<![\w.-])%s(?![\w-])" % re.escape(project), w):
            errs.append("a warning names project %s: %s" % (project, w))
    if (d.get("turn_model") or {}).get("state") != "available":
        errs.append("the turn model is not available: %r" % d.get("turn_model"))
    # The run sets one project with one repository (scripts/pilot-sim.sh,
    # "the hub"); its row is the one the sentence says is verified.
    want = {"project": project, "repository": repository, "host": host, "account": account,
            "required": required, "state": "verified", "token": "verified"}
    rows = [{k: p.get(k) for k in want} for p in d.get("projects") or []]
    if rows != [want]:
        errs.append("the project rows are %r, not the run's one %r" % (rows, want))
    return errs


COMMANDS = {
    "granted": (2, lambda a: granted(a[0], a[1])),
    "access": (3, lambda a: access(a[0], utc(a[1]), a[2:])),
    "invitations": (4, lambda a: invitations(a[0], a[1], a[2], a[3:])),
    "versions": (5, lambda a: versions(*a[:5])),
    "join": (6, lambda a: join(*a[:6])),
    "archinit": (2, lambda a: archinit(a[0], a[1])),
    "merges": (3, lambda a: merges(*a[:3])),
    "escalations": (2, lambda a: escalations(a[0], a[1])),
    "team": (3, lambda a: team(a[0], a[1], a[2:])),
    "denyrules": (1, lambda a: denyrules(a[0])),
    "gatebinding": (2, lambda a: gatebinding(*a)),
    "same": (7, lambda a: same(*a[:7])),
}
EXACT = {"granted", "versions", "join", "archinit", "merges", "escalations", "denyrules", "same"}
# The commands with an optional argument, by their most arguments.
MOST = {"gatebinding": 3}


def main(argv):
    cmd = COMMANDS.get(argv[0] if argv else "")
    if (cmd is None or len(argv) - 1 < cmd[0] or (argv[0] in EXACT and len(argv) - 1 != cmd[0])
            or len(argv) - 1 > MOST.get(argv[0], len(argv))):
        print(__doc__, file=sys.stderr)
        return 2
    errs = cmd[1](argv[1:])
    for e in errs:
        print("bringup:", e, file=sys.stderr)
    return 1 if errs else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

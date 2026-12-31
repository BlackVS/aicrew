"""Tests of bringup.py on outputs as the simulation's run printed them.

Each check's clauses have a test here that gives it a well-formed wrong
output; the pull request's table names them (task 01a22d8d-fe1d).
"""
import contextlib
import io
import json
import os
import shutil
import tempfile
import unittest
from datetime import datetime

import bringup

ACCESS = """PROJECT  GRANTED  TOKEN                  USER  SCOPE  EXPIRES
pilot    (none)   (none that can write)

USER              STATE    GROUPS  TOKENS
crew-coordinator  enabled  -       crew-coordinator (user, 2027-03-06 19:58Z)
crew-worker       enabled  -       crew-worker (user, 2027-03-06 19:58Z)

disabled users and revoked or expired tokens are hidden; --all shows them, --json prints the whole document
"""

INVITATIONS = [
    {"id": "i-1", "team_name": "crew", "label": "coordinator", "state": "redeemed"},
    {"id": "i-2", "team_name": "crew", "label": "worker", "state": "issued"},
    {"id": "i-3", "team_name": "other", "label": "independent", "state": "redeemed"},
]

SINCE = datetime(2026, 12, 6, 19, 50)

COMMIT = "a8442b5c819884881f75578bc0f07834b7d61239"
AGENT = "aicrew-agent v0.0.0-20261206195545-a8442b5c8198 (a8442b5c8198)"
# go version -m of the staged agent, as it prints it.
BUILD = ("x/aicrew-agent: go1.26.0\n"
         "\tpath\tgithub.com/BlackVS/aicrew/cmd/aicrew-agent\n"
         "\tmod\tgithub.com/BlackVS/aicrew\tv0.0.0-20261206195545-a8442b5c8198\t\n"
         "\tbuild\t-trimpath=true\n"
         "\tbuild\tvcs=git\n"
         "\tbuild\tvcs.revision=a8442b5c819884881f75578bc0f07834b7d61239\n"
         "\tbuild\tvcs.time=2026-12-06T19:55:45Z\n"
         "\tbuild\tvcs.modified=false\n")

JOIN = """status: ready
agent: a-1  team: t-1
forge sim-gitea:3000: provisioned, account sim-worker, creds/sim-gitea-3000.sim-worker.repo-write
skills: from the hub for project pilot, inside the team's conversation c-1
  installed oh-code-review 1.43.0 (release) for claude: .claude/skills/oh-code-review
  installed verify-delivery 1.43.0 (release) for claude: .claude/skills/verify-delivery
aicrew-agent: v0.0.0-20261206195545-a8442b5c8198
"""
SKILLS = "oh-code-review\nverify-delivery\n"

ARCH_DIR = "/home/sessiond/aicrew/architect"
ARCH = """aicrew: the architect directory is ready; start Claude Code in /home/sessiond/aicrew/architect
aicrew: put the architect credential in /home/sessiond/aicrew/architect/creds/aicrew.architect: `aicrew architect credential issue --label LABEL --output FILE`, FILE being that file
"""

PULLS = "https://sim-gitea:3000/operator/pilot/pulls/"
MERGE = {"task": {"task_id": "t-1"}, "result_ref": "https://sim-gitea:3000/operator/pilot/pulls/6",
         "pull": {"number": 6, "url": "https://sim-gitea:3000/operator/pilot/pulls/6", "state": "open"}}

CHECK_TEXT = """status: ready
aicrew-agent: v0.0.0-20261206195545-a8442b5c8198
aicrew (operator CLI): v0.0.0-20261206195545-a8442b5c8198 (same)
aimem: aimem v0.11.5 (supported)
ai-skills: 1.43.0 (supported)
claude: 2.1.286 (Claude Code) (supported), aimem MCP connected
turn model: (the client's default) -> aicrew-sim (available)
forge host                   account                  purpose     state
sim-gitea:3000               sim-worker               repo-write  verified
project              repository                                   host                     account              required access   token        state
pilot                https://sim-gitea:3000/operator/pilot.git    sim-gitea:3000           sim-worker           write    write    verified     verified
automations (the release's defaults; no open attempt names a process pin):
  name                     runs at                      source     commit
  review-request           after-push, forge.changed    release    release v0.0.0-20261206195545-a8442b5c8198
  ci-rerun                 ci-failed                    release    release v0.0.0-20261206195545-a8442b5c8198
notice: this home runs under an OS user
service: unavailable (no supported service manager: systemctl not found)
to do: start the member in a terminal with: aicrew-agent serve --home /home/member/aicrew/agents/worker
"""

# The JSON report of the same check, as check --json prints it (fields the
# text does not print included).
CHECK_JSON = {
    "status": "ready",
    "aicrew_agent": {"version": "v0.0.0-20261206195545-a8442b5c8198", "commit": COMMIT, "go": "go1.25.14"},
    "components": [
        {"name": "aimem", "found": "aimem v0.11.5", "state": "supported", "required": "0.11.0 or later"},
        {"name": "ai-skills", "found": "1.43.0", "state": "supported", "required": "1.26.1 or later",
         "detail": "installed in /home/member/aicrew/agents/worker/.claude/skills"}],
    "clients": [{"name": "claude", "found": "2.1.286 (Claude Code)", "state": "supported", "required": "2.1.283 or later",
                 "path": "/usr/local/bin/claude", "aimem_mcp": "connected"}],
    "forge": [{"host": "sim-gitea:3000", "account": "sim-worker", "purpose": "repo-write", "state": "verified"}],
    "projects": [{"project": "pilot", "repository": "https://sim-gitea:3000/operator/pilot.git", "host": "sim-gitea:3000",
                  "account": "sim-worker", "required": "write", "access": "write", "token": "verified", "state": "verified"}],
    "automations": {"entries": [
        {"name": "review-request", "source": "release", "script": "review-request.star", "point": "after-push",
         "events": ["forge.changed"], "commit": "release v0.0.0-20261206195545-a8442b5c8198", "digest": "fca5e279043b8452"},
        {"name": "ci-rerun", "source": "release", "script": "ci-rerun.star", "point": "ci-failed",
         "commit": "release v0.0.0-20261206195545-a8442b5c8198", "digest": "0b1c2d3e4f5a6b7c"}]},
    "operator_cli": {"path": "/home/member/.local/bin/aicrew", "version": "v0.0.0-20261206195545-a8442b5c8198", "state": "same"},
    "turn_model": {"configured": "", "resolved": "aicrew-sim", "state": "available"},
    "notices": ["this home runs under an OS user"],
    "service": {"state": "unavailable", "detail": "no supported service manager: systemctl not found",
                "to_do": "start the member in a terminal with: aicrew-agent serve --home /home/member/aicrew/agents/worker"},
}


class Files(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)

    def write(self, name, content):
        p = os.path.join(self.dir, name)
        with open(p, "w") as f:
            f.write(content if isinstance(content, str) else json.dumps(content))
        return p


class Granted(Files):
    def test_the_line(self):
        self.assertEqual(bringup.granted(self.write("o", "granted: pilot\nevery project is granted to team crew\n"), "crew"), [])

    def test_another_team(self):
        self.assertTrue(bringup.granted(self.write("o", "every project is granted to team other\n"), "crew"))

    def test_no_line(self):
        self.assertTrue(bringup.granted(self.write("o", "granted: pilot\n"), "crew"))

    def test_another_grant_line_after_it(self):
        self.assertTrue(bringup.granted(self.write(
            "o", "every project is granted to team crew\nevery project is granted to team crex\n"), "crew"))

    def test_not_the_last_line(self):
        self.assertTrue(bringup.granted(self.write("o", "every project is granted to team crew\ngranted: pilot\n"), "crew"))


class Access(Files):
    def check(self, text, users=("crew-worker", "crew-coordinator"), since=SINCE):
        return bringup.access(self.write("a", text), since, list(users))

    def test_an_expired_token(self):
        self.assertTrue(self.check(ACCESS.replace("crew-worker (user, 2027-03-06 19:58Z)",
                                                  "crew-worker (user, 2000-03-06 19:58Z)")))

    def test_a_token_that_expires_before_the_run_started(self):
        self.assertTrue(self.check(ACCESS, since=datetime(2027, 3, 6, 19, 58)))
        self.assertEqual(self.check(ACCESS, since=datetime(2027, 3, 6, 19, 57)), [])

    def test_a_token_of_another_kind(self):
        self.assertTrue(self.check(ACCESS.replace("crew-worker (user,", "crew-worker (agent,")))

    def test_the_start_as_the_run_passes_it(self):
        self.assertEqual(bringup.utc("2026-12-06T19:50:07Z"), datetime(2026, 12, 6, 19, 50, 7))

    def test_users_and_their_tokens(self):
        self.assertEqual(self.check(ACCESS), [])

    def test_a_user_not_listed(self):
        self.assertTrue(self.check(ACCESS, ["crew-independent"]))

    def test_disabled(self):
        self.assertTrue(self.check(ACCESS.replace("crew-worker       enabled", "crew-worker       disabled")))

    def test_no_token(self):
        self.assertTrue(self.check(ACCESS.replace("crew-worker (user, 2027-03-06 19:58Z)", "-")))

    def test_another_users_token(self):
        self.assertTrue(self.check(ACCESS.replace("crew-worker (user, 2027-03-06 19:58Z)",
                                                  "crew-coordinator (user, 2027-03-06 19:58Z)")))

    def test_a_user_listed_twice(self):
        # The architect's field pass: a disabled row, then an enabled one.
        row = "crew-worker       enabled  -       crew-worker (user, 2027-03-06 19:58Z)\n"
        self.assertTrue(self.check(ACCESS.replace(row, row.replace("enabled ", "disabled") + row)))
        self.assertTrue(self.check(ACCESS + row.replace("enabled ", "disabled")))

    def test_a_user_only_in_the_project_table(self):
        self.assertTrue(self.check(ACCESS.replace("pilot    (none)", "crew-independent    (none)"), ["crew-independent"]))


class Invitations(Files):
    def check(self, invs, state, labels):
        return bringup.invitations(self.write("i", invs), "crew", state, labels)

    def test_states(self):
        self.assertEqual(self.check(INVITATIONS, "any", ["coordinator", "worker"]), [])
        self.assertEqual(self.check(INVITATIONS, "redeemed", ["coordinator"]), [])

    def test_a_label_not_listed(self):
        self.assertTrue(self.check(INVITATIONS, "any", ["coordinator", "worker", "reviewer"]))

    def test_another_teams_invitation(self):
        self.assertTrue(self.check(INVITATIONS, "any", ["independent"]))

    def test_listed_twice(self):
        self.assertTrue(self.check(INVITATIONS + [dict(INVITATIONS[1], id="i-4")], "any", ["worker"]))

    def test_a_state_the_product_has_not(self):
        self.assertTrue(self.check([dict(INVITATIONS[0], state="pending")], "any", ["coordinator"]))

    def test_no_state(self):
        bad = dict(INVITATIONS[0])
        del bad["state"]
        self.assertTrue(self.check([bad], "any", ["coordinator"]))

    def test_not_redeemed(self):
        self.assertTrue(self.check(INVITATIONS, "redeemed", ["coordinator", "worker"]))


class Versions(Files):
    def check(self, agent=AGENT, aimem="aimem v0.11.5", client="2.1.286 (Claude Code)", commit=COMMIT, build=BUILD):
        self.write("agent-version.out", agent + "\n")
        self.write("aimem-version.out", aimem + "\n")
        self.write("client-version.out", client + "\n")
        return bringup.versions(self.dir, "0.11.5", "2.1.286", commit, self.write("build.txt", build))

    def test_the_builds(self):
        self.assertEqual(self.check(), [])
        dirty = BUILD.replace("a8442b5c8198\t", "a8442b5c8198+dirty\t").replace("vcs.modified=false", "vcs.modified=true")
        self.assertEqual(self.check(agent="aicrew-agent v0.0.0-20261206195545-a8442b5c8198+dirty (a8442b5c8198, modified)",
                                    build=dirty), [])
        tagged = BUILD.replace("v0.0.0-20261206195545-a8442b5c8198", "v0.11.8-0.20261206195545-a8442b5c8198")
        self.assertEqual(self.check(agent="aicrew-agent v0.11.8-0.20261206195545-a8442b5c8198 (a8442b5c8198)",
                                    build=tagged), [])

    def test_a_wrong_agent_version(self):
        self.assertTrue(self.check(agent="aicrew-agent v9.9.9 (a8442b5c8198)"))
        self.assertTrue(self.check(agent="aicrew-agent v0.11.7 (7a537f8526c0)"))

    def test_a_wrong_version_of_the_same_commit(self):
        self.assertTrue(self.check(agent="aicrew-agent v9.9.9-20261206195545-a8442b5c8198 (a8442b5c8198)"))
        self.assertTrue(self.check(agent="aicrew-agent v0.0.0-20261206000000-a8442b5c8198 (a8442b5c8198)"))
        self.assertTrue(self.check(agent="aicrew-agent v0.0.0-20261206195545-a8442b5c8198 (a8442b5c8198, modified)"))

    def test_another_builds_agent(self):
        self.assertTrue(self.check(agent="aicrew-agent v0.0.0-20261206195545-bad48a6c09dc (bad48a6c09dc)"))

    def test_a_staged_agent_of_another_commit(self):
        self.assertTrue(self.check(commit="bad48a6c09dc4d0e8a0b7e4c0f3d2a1b0c9d8e7f"))

    def test_a_wrong_client_version(self):
        self.assertTrue(self.check(client="9.9.9 (Claude Code)"))

    def test_a_wrong_aimem_version(self):
        self.assertTrue(self.check(aimem="aimem v0.11.6"))

    def test_an_extra_line(self):
        self.assertTrue(self.check(client="2.1.286 (Claude Code)\n2.1.287 (Claude Code)"))

    def test_the_build_unknown(self):
        self.assertTrue(any("not the run's" in e for e in self.check(commit="")))
        self.assertTrue(self.check(build=""))


class Join(Files):
    def check(self, text=JOIN, skills=SKILLS, account="sim-worker", release="1.43.0"):
        return bringup.join(self.write("j", text), "sim-gitea:3000", account, "pilot", self.write("s", skills), release)

    def test_a_skill_of_another_release(self):
        self.assertTrue(self.check(release="1.44.0"))
        self.assertTrue(self.check(JOIN.replace("verify-delivery 1.43.0", "verify-delivery 1.42.0")))

    def test_a_skill_from_another_source_or_for_another_client(self):
        self.assertTrue(self.check(JOIN.replace("verify-delivery 1.43.0 (release)", "verify-delivery 1.43.0 (local)")))
        self.assertTrue(self.check(JOIN.replace("(release) for claude: .claude/skills/verify-delivery",
                                                "(release) for codex: .claude/skills/verify-delivery")))

    def test_the_report(self):
        self.assertEqual(self.check(), [])

    def test_a_join_that_asked_for_no_name(self):
        # Its line stands after the installed lines and is no fault of the report.
        line = "hub name: not ensured by this join: a member of this home holds a session in the team\n"
        last = [l for l in JOIN.splitlines(True) if l.startswith("  installed ")][-1]
        self.assertEqual(self.check(JOIN.replace(last, last + line)), [])

    def test_not_ready(self):
        self.assertTrue(self.check(JOIN.replace("status: ready", "status: blocked")))

    def test_ready_only_further_down(self):
        self.assertTrue(self.check(JOIN.replace("status: ready\n", "status: blocked\n", 1) + "status: ready\n"))

    def test_ready_and_a_blocked_line(self):
        # The architect's field pass: ready first, blocked further down.
        self.assertTrue(self.check(JOIN + "status: blocked\n"))

    def test_a_blockers_reason(self):
        self.assertTrue(self.check(JOIN.replace("status: ready\n", "status: ready\nreason: claude_skills\n")))

    def test_another_line_on_the_forge(self):
        line = "forge sim-gitea:3000: provisioned, account sim-worker, creds/sim-gitea-3000.sim-worker.repo-write\n"
        self.assertTrue(self.check(JOIN.replace(line, line + line.replace("provisioned", "failed"))))
        self.assertTrue(self.check(JOIN + line.replace("sim-worker,", "sim-other,")))

    def test_an_installed_line_after_the_skills_lines(self):
        self.assertTrue(self.check(JOIN + "  installed verify-delivery 1.42.0 (release) for claude: .claude/skills/verify-delivery\n"))

    def test_another_account(self):
        self.assertTrue(self.check(account="sim-coordinator"))

    def test_not_provisioned(self):
        self.assertTrue(self.check(JOIN.replace(": provisioned,", ": unchanged,")))

    def test_another_project(self):
        self.assertTrue(self.check(JOIN.replace("project pilot", "project other")))

    def test_a_skill_left_out(self):
        self.assertTrue(self.check(JOIN.replace(
            "  installed verify-delivery 1.43.0 (release) for claude: .claude/skills/verify-delivery\n", "")))

    def test_a_skill_the_home_has_not(self):
        self.assertTrue(self.check(skills="oh-code-review\n"))

    def test_another_directory(self):
        self.assertTrue(self.check(JOIN.replace(".claude/skills/verify-delivery", ".claude/skills/other")))

    def test_two_skills_lines(self):
        self.assertTrue(self.check(JOIN + "skills: from the hub for project pilot, again\n"))

    def test_no_skills_in_the_home(self):
        self.assertTrue(self.check(skills=""))


class ArchInit(Files):
    def check(self, text, d=ARCH_DIR):
        return bringup.archinit(self.write("a", text), d)

    def test_the_last_two_lines(self):
        self.assertEqual(self.check("aicrew: wrote x\n" + ARCH), [])

    def test_another_directory_ready(self):
        self.assertTrue(self.check(ARCH.replace("start Claude Code in /home/sessiond/aicrew/architect",
                                                "start Claude Code in /tmp/elsewhere")))

    def test_the_credential_elsewhere(self):
        self.assertTrue(self.check(ARCH.replace("credential in /home/sessiond/aicrew/architect/creds/aicrew.architect:",
                                                "credential in /tmp/creds/aicrew.architect:")))

    def test_a_command_with_another_output(self):
        self.assertTrue(self.check(ARCH.replace("--output FILE", "--output /tmp/aicrew.architect")))

    def test_another_file_in_creds(self):
        self.assertTrue(self.check(ARCH.replace("creds/aicrew.architect", "creds/other.architect")))

    def test_the_file_is_the_seats(self):
        # The file the checker names is the one the seat reads.
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
        with open(os.path.join(root, bringup.ARCH_SOURCE)) as f:
            self.assertIn('const CredentialFile = "%s"\n' % bringup.ARCH_CREDENTIAL, f.read())

    def test_swapped(self):
        a, b = ARCH.splitlines()
        self.assertTrue(self.check(b + "\n" + a + "\n"))

    def test_a_line_after(self):
        self.assertTrue(self.check(ARCH + "aicrew: one more\n"))


class Merges(Files):
    def check(self, rows, pull="6"):
        return bringup.merges(self.write("m", rows), "t-1", PULLS + pull)

    def test_the_task_and_its_pull_request(self):
        self.assertEqual(self.check([MERGE, {"task": {"task_id": "t-2"}}]), [])
        no_pull = dict(MERGE)
        del no_pull["pull"]
        self.assertEqual(self.check([no_pull]), [])

    def test_another_pull_request(self):
        self.assertTrue(self.check([MERGE], "7"))

    def test_no_reference_to_a_pull_request(self):
        bare = {"task": {"task_id": "t-1"}}
        self.assertTrue(self.check([bare]))

    def test_a_result_of_another_pull_request(self):
        other = dict(MERGE, result_ref=PULLS + "7")
        del other["pull"]
        self.assertTrue(self.check([other]))

    def test_the_same_number_in_another_repository(self):
        other = dict(MERGE, result_ref="https://sim-gitea:3000/operator/fixture/pulls/6")
        self.assertTrue(self.check([other]))
        del other["pull"]
        self.assertTrue(self.check([other]))
        self.assertTrue(self.check([dict(MERGE, pull=dict(MERGE["pull"], url="https://sim-gitea:3000/operator/fixture/pulls/6"))]))

    def test_a_pull_detail_of_another_number(self):
        self.assertTrue(self.check([dict(MERGE, pull=dict(MERGE["pull"], number=7))]))

    def test_a_pull_request_that_no_longer_waits(self):
        for state in ("closed", "merged"):
            self.assertTrue(self.check([dict(MERGE, pull=dict(MERGE["pull"], state=state))]), state)

    def test_listed_twice(self):
        self.assertTrue(self.check([MERGE, MERGE]))

    def test_not_listed(self):
        self.assertTrue(self.check([]))
        self.assertTrue(bringup.merges(self.write("n", "null"), "t-1", PULLS + "6"))


class Escalations(Files):
    def test_the_open_list(self):
        p = self.write("g", [{"id": "e-0"}, {"id": "e-1"}])
        self.assertEqual(bringup.escalations(p, "e-1"), [])
        self.assertTrue(bringup.escalations(p, "e-2"))
        self.assertTrue(bringup.escalations(self.write("e", []), "e-1"))
        self.assertTrue(bringup.escalations(self.write("f", "null"), "e-1"))

    def test_the_short_id(self):
        full = self.write("h", [{"id": "01a24c9d-429a-7868-bd9f-abd01bc99bb5"}, {"id": "01a24c9d-4290-0000"}])
        self.assertEqual(bringup.escalations(full, "01a24c9d-429a"), [])
        self.assertEqual(bringup.escalations(full, "01a24c9d-429a-7868-bd9f-abd01bc99bb5"), [])
        self.assertTrue(bringup.escalations(full, "01a24c9d-42"))
        self.assertTrue(bringup.escalations(full, "01a24c9d"))

    def test_answered(self):
        # The architect's field pass: the product marks an answered
        # escalation by its answer (internal/store/escalations.go).
        p = self.write("a", [{"id": "e-1", "answer": {"decision": "x", "rationale": "y"}}])
        self.assertTrue(bringup.escalations(p, "e-1"))


class Team(Files):
    def check(self, d, joins=None):
        if joins is None:
            joins = {"coordinator": JOIN.replace("a-1", "a-0"), "worker": JOIN}
        return bringup.team(self.write("t", d), "crew", ["%s=%s" % (r, self.write(r, j)) for r, j in joins.items()])

    def team(self, **kw):
        d = {"id": "t-1", "name": "crew", "members": [{"agent_id": "a-0", "role": "coordinator"},
                                                       {"agent_id": "a-1", "role": "worker"},
                                                       {"agent_id": "a-2", "role": "independent"}]}
        d.update(kw)
        return d

    def test_the_members_that_joined(self):
        self.assertEqual(self.check(self.team()), [])

    def test_a_role_missing(self):
        self.assertTrue(self.check(self.team(members=[{"agent_id": "a-0", "role": "coordinator"},
                                                      {"agent_id": "a-1", "role": "independent"}])))

    def test_another_team(self):
        self.assertTrue(self.check(self.team(name="other")))
        self.assertTrue(self.check(self.team(id="t-2")))

    def test_another_agent_in_the_role(self):
        self.assertTrue(self.check(self.team(members=[{"agent_id": "a-0", "role": "coordinator"},
                                                      {"agent_id": "a-9", "role": "worker"}])))

    def test_two_members_of_a_role(self):
        self.assertTrue(self.check(self.team(members=[{"agent_id": "a-0", "role": "coordinator"},
                                                      {"agent_id": "a-1", "role": "worker"},
                                                      {"agent_id": "a-3", "role": "worker"}])))

    def test_a_join_report_without_its_agent(self):
        self.assertTrue(self.check(self.team(), {"coordinator": "status: ready\n", "worker": JOIN}))

    def test_a_join_report_with_two_agent_lines(self):
        self.assertTrue(self.check(self.team(), {"coordinator": JOIN.replace("a-1", "a-0"),
                                                 "worker": JOIN.replace("agent: a-1  team: t-1\n",
                                                                        "agent: a-1  team: t-1\nagent: a-2  team: t-1\n")}))

    def test_the_agent_in_another_role_too(self):
        self.assertTrue(self.check(self.team(members=self.team()["members"] + [{"agent_id": "a-1", "role": "independent"}])))


class GateBinding(Files):
    def answer(self, **texts):
        base = {"G7 external review": "not a gate: the project requires no external review",
                "G8 internal review": "no internal review at the head",
                "G10 size": "the task has no size set"}
        base.update({k.replace("_", " "): v for k, v in texts.items()})
        return {"attempt_id": "a1", "repository": "operator/pilot", "number": 1, "head": "a" * 40, "answer": "unknown",
                "gates": [{"gate": g, "value": "unknown", "text": t} for g, t in base.items()]}

    def before(self):
        return self.answer(G8_internal_review="the task's review records could not be read: " + bringup.NO_REVIEW_READ,
                           G10_size=bringup.NO_TASK_READ)

    # The hub entry `aicrew hub add main` writes from the per-operation
    # files: a start before v0.12.0 names no review.read file, v0.12.0's
    # names one.
    def config(self, review_read=False, name="main", **more):
        entry = {"name": name, "hub_id": "h1", "base_url": "https://sim-px-hub:8440",
                 "redemption_token_file": "/p/aimem-redeem.token", "read_token_file": "/p/aimem-read.token",
                 "team_register_token_file": "/p/aimem-team-register.token",
                 "team_read_token_file": "/p/aimem-team-read.token", "board_read_token_file": "/p/aimem-board-read.token"}
        if review_read:
            entry["review_read_token_file"] = "/p/aimem-review-read.token"
        entry.update(more)
        return self.write("config-%s-%s" % (name, review_read), {"service_id": "s1", "aimem_hubs": [entry]})

    def gate_before(self, doc, config=None):
        return bringup.gatebinding(self.write("gate", doc), "before", config or self.config())

    def test_before_the_move(self):
        self.assertEqual(self.gate_before(self.before()), [])
        # A binding that already reads is not the state before the move.
        self.assertTrue(self.gate_before(self.answer()))
        self.assertTrue(self.gate_before(self.answer(G10_size=bringup.NO_TASK_READ)))
        d = self.answer(G8_internal_review=self.before()["gates"][1]["text"])
        self.assertTrue(self.gate_before(d))

    def test_before_the_move_from_an_entry_with_review_read(self):
        # v0.12.0's hub add names the review.read file: G8 reads the task's
        # reviews before the move, and only task.read is missing. In the
        # scenario's state (held attempt, mapped authors, nothing counted)
        # the read has one answer.
        rr = self.config(review_read=True)
        self.assertEqual(self.gate_before(self.answer(G8_internal_review=bringup.READ_NONE_PERSON,
                                                      G10_size=bringup.NO_TASK_READ), rr), [])
        # Any other G8 fails and names what it said: the answer given without
        # a read (an author without a verified identity), the sentence of a
        # missing review.read credential, a failed read, no read at all, and
        # the other answers of a read, which the scenario's state does not give.
        for g8 in ("an author of the pull request has no verified aimem identity, so no internal review can be counted",
                   self.before()["gates"][1]["text"], "the task's review records could not be read: forbidden",
                   "the internal reviews could not be counted: " + bringup.NO_REVIEW_READ, "not read", "",
                   "no internal review is counted at " + "a" * 40,
                   "internal review READY at %s from u1" % ("a" * 40),
                   bringup.READ_NONE_PERSON + " "):
            errs = self.gate_before(self.answer(G8_internal_review=g8, G10_size=bringup.NO_TASK_READ), rr)
            self.assertTrue(errs, g8)
            self.assertTrue(any(repr(g8) in e for e in errs), (g8, errs))
        # G10 is the same for both entries.
        self.assertTrue(self.gate_before(self.answer(), rr))

    def test_the_entry_before_the_move(self):
        d = self.before()
        # No entry main, two of them, a moved one, or no readable config:
        # nothing tells which G8 is right.
        self.assertTrue(self.gate_before(d, self.config(name="other")))
        two = self.write("two", {"aimem_hubs": [{"name": "main"}, {"name": "main"}]})
        self.assertTrue(self.gate_before(d, two))
        self.assertTrue(self.gate_before(d, self.config(peer_token_file="/p/aimem-peer.token")))
        self.assertTrue(self.gate_before(d, os.path.join(self.dir, "absent.json")))
        self.assertTrue(self.gate_before(d, self.write("bad", "{")))
        # The config is given before the move and only then.
        self.assertTrue(bringup.gatebinding(self.write("a", d), "before"))
        self.assertTrue(bringup.gatebinding(self.write("b", self.answer()), "after", self.config()))
        # The command takes it as its third argument, and no more.
        g = self.write("g", d)
        self.assertEqual(bringup.main(["gatebinding", g, "before", self.config()]), 0)
        self.assertEqual(bringup.main(["gatebinding", self.write("h", self.answer()), "after"]), 0)
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(bringup.main(["gatebinding", g, "before", self.config(), "x"]), 2)
            self.assertEqual(bringup.main(["gatebinding", g]), 2)

    def test_the_entry_keys_are_the_products(self):
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
        with open(os.path.join(root, "internal", "svcconfig", "config.go")) as f:
            src = f.read()
        for key in ("aimem_hubs", "review_read_token_file", "peer_token_file"):
            self.assertIn('json:"%s,omitempty"' % key, src)

    def test_after_the_move(self):
        self.assertEqual(bringup.gatebinding(self.write("a", self.answer()), "after"), [])
        self.assertTrue(bringup.gatebinding(self.write("b", self.before()), "after"))
        # Either sentence alone, on any gate, is still the old binding.
        self.assertTrue(bringup.gatebinding(self.write("c", self.answer(G10_size=bringup.NO_TASK_READ)), "after"))
        self.assertTrue(bringup.gatebinding(self.write("d", self.answer(
            G9_architect_review="the task's review records could not be read: " + bringup.NO_REVIEW_READ)), "after"))

    def test_the_board_must_be_read(self):
        # A check that stopped at G1 or G3 reads no board gate, so it shows
        # neither state.
        for t in ("not read: the hub's forge identity is not usable", "the hub's peer reads are not configured",
                  "not read: the pull request is not open at the requested head"):
            d = self.answer(G7_external_review=t, G8_internal_review=t, G10_size=t)
            self.assertTrue(bringup.gatebinding(self.write("a", d), "after"))
        d = self.answer()
        d["gates"] = [r for r in d["gates"] if r["gate"] != "G10 size"]
        self.assertTrue(bringup.gatebinding(self.write("b", d), "after"))
        d = self.answer()
        d["gates"].append({"gate": "G10 size", "value": "pass", "text": "size S"})
        self.assertTrue(bringup.gatebinding(self.write("c", d), "after"))
        self.assertTrue(bringup.gatebinding(self.write("d", self.answer()), "later"))
        # A gate the check did not reach, or whose read the hub refused or
        # failed, shows no read: the bare "not read", an empty or absent text,
        # the absent typed size, and after the move a failed read.
        for t in ("not read", "", None, "the hub's board read gives no typed size for the task"):
            for when in ("before", "after"):
                d = self.before() if when == "before" else self.answer()
                d["gates"][0]["text"] = t
                self.assertTrue(bringup.gatebinding(self.write("e", d), when, *([self.config()] if when == "before" else [])),
                                (t, when))
        for g, t in (("G7_external_review", "the project's review gates record could not be read: 403"),
                     ("G7_external_review", "the project's review gates record cannot be read through the hub's peer read"),
                     ("G8_internal_review", "the task's review records could not be read: forbidden"),
                     ("G10_size", "the task's size could not be read: 403")):
            self.assertTrue(bringup.gatebinding(self.write("f", self.answer(**{g: t})), "after"), t)
        d = self.answer(G7_external_review="the project's review gates record could not be read: 403",
                        G8_internal_review="the task's review records could not be read: forbidden",
                        G10_size="the task's size could not be read: 403")
        self.assertTrue(bringup.gatebinding(self.write("g", d), "after"))

    def test_the_document_is_the_products(self):
        # The key the gates are under, as the product's type names it.
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
        with open(os.path.join(root, "internal", "opapi", "opapi.go")) as f:
            self.assertIn('Gates      []GateResult `json:"gates"`', f.read())
        # A document under another key holds no gate.
        d = self.answer()
        d["results"] = d.pop("gates")
        self.assertTrue(bringup.gatebinding(self.write("a", d), "after"))

    def test_the_words_are_the_products(self):
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
        with open(os.path.join(root, bringup.GATE_SOURCE[0])) as f:
            self.assertIn('errors.New("' + bringup.NO_TASK_READ + '")', f.read())
        with open(os.path.join(root, bringup.GATE_SOURCE[1])) as f:
            self.assertIn('reviewNoReviewRead = "' + bringup.NO_REVIEW_READ + '"', f.read())
        # The texts of a gate that was not read, as the check writes them.
        with open(os.path.join(root, "internal", "gatecheck", "gatecheck.go")) as f:
            self.assertIn('Text: "' + bringup.NOT_READ[0] + '"}', f.read())
        with open(os.path.join(root, bringup.GATE_SOURCE[0])) as f:
            src = f.read()
        self.assertIn('"' + bringup.NOT_READ[1] + '"', src)
        self.assertIn('sizeNotCarried  = "' + bringup.NOT_READ[2] + '"', src)
        self.assertIn('the project\'s review gates record ' + bringup.READ_FAILED[0] + ': %s', src)
        self.assertIn('the task\'s size ' + bringup.READ_FAILED[0] + ': %s', src)
        self.assertIn('the task\'s review records ' + bringup.READ_FAILED[0] + ': %s', src)
        self.assertIn('the project\'s review gates record ' + bringup.READ_FAILED[1] + ' through', src)
        # G8 after a read that counted nothing, and the answer the check
        # gives without a read when an author is not mapped.
        self.assertIn('k.a.set(GateInternal, Person, "' + bringup.READ_NONE_PERSON + '")', src)
        self.assertIn('"an author of the pull request has no verified aimem identity, so no internal review can be counted"',
                      src)


class DenyRules(Files):
    def test_the_notice(self):
        self.assertEqual(bringup.denyrules(self.write("a", {"notices": ["this home runs under an OS user"]})), [])
        self.assertEqual(bringup.denyrules(self.write("b", {"status": "ready"})), [])
        self.assertTrue(bringup.denyrules(self.write("c", {"notices": [
            ".claude/settings.json lacks 2 of the 30 managed deny rules (first: Bash(rm -rf:*)), so Claude Code"]})))

    def test_the_phrase_is_the_products(self):
        # The notice's words, as the product's format has them: a rewording
        # there fails here instead of turning the check off.
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
        with open(os.path.join(root, bringup.DENY_SOURCE)) as f:
            src = f.read()
        fmt = bringup.DENY_NOTICE[0] + "%d of the %d" + bringup.DENY_NOTICE[1]
        self.assertIn('c.notice(fmt.Sprintf("' + fmt, src)
        # The format, filled in, is what the checker finds.
        notice = fmt.replace("%d", "2", 1).replace("%d", "30", 1) + "Bash(rm -rf:*)), so Claude Code"
        self.assertTrue(bringup.denyrules(self.write("d", {"notices": [notice]})))

    def test_a_reworded_notice_is_not_the_products(self):
        # What the architect's break-it pass used: the checker does not find
        # it, and the test above is what keeps the phrase the product's.
        self.assertEqual(bringup.denyrules(self.write("e", {"notices": ["the deny rules aicrew manages are missing"]})), [])


def changed(old, new):
    assert old in CHECK_TEXT, old
    return CHECK_TEXT.replace(old, new)


def json_with(**kw):
    d = json.loads(json.dumps(CHECK_JSON))
    d.update(kw)
    return d


class Same(Files):
    def check(self, text=CHECK_TEXT, js=None):
        return bringup.same(self.write("t", text), self.write("j", js if js is not None else CHECK_JSON), "pilot",
                            "https://sim-gitea:3000/operator/pilot.git", "sim-gitea:3000", "sim-worker", "write")

    def agreed(self, **row):
        # The text and the JSON give the same report, with the project row changed.
        js = json_with(projects=[dict(CHECK_JSON["projects"][0], **row)])
        return self.check("\n".join(bringup.render(js)) + "\n", js)

    def test_text_and_json(self):
        self.assertEqual(self.check(), [])
        warn = "project other has no toolchain selected"
        self.assertEqual(self.check(changed("status: ready\n", "status: ready\nwarning: %s\n" % warn), json_with(warnings=[warn])), [])

    # The host's two lines, as TestPrintHost has them. The free room of the
    # text and of the JSON may differ, the disk's size and the limit may not.
    def test_host_lines(self):
        model = "turn model: (the client's default) -> aicrew-sim (available)\n"
        js = json_with(home_disk={"free_bytes": 3 << 30, "total_bytes": 40 << 30, "free_percent": 7, "low": True},
                       host_load={"threads": 4})
        host = "home disk: 3.0 GiB free of 40.0 GiB (7%)\nhost load limit: threads: 4\n"
        self.assertIn(host, "\n".join(bringup.render(js)) + "\n")
        self.assertEqual(self.check(changed(model, model + host), js), [])
        self.assertEqual(self.check(changed(model, model + host.replace("3.0 GiB free", "2.9 GiB free")), js), [])
        self.assertTrue(self.check(changed(model, model + host.replace("of 40.0", "of 41.0")), js))
        self.assertTrue(self.check(changed(model, model + host.replace("threads: 4", "threads: 5")), js))
        self.assertTrue(self.check(CHECK_TEXT, js))

    # The hub name's section: the text cmd/aicrew-agent prints and the JSON of
    # the same home (internal/agent/checkhubname.go): bound, its key waiting
    # for the deny rule, and no record yet.
    HUB_NAMES = [
        ("hub name: hub:worker.crew (recorded 2026-12-21T18:50:58Z)\n"
         "  key file present\n"
         "  the last binding step succeeded at 2026-12-21T18:50:58Z\n"
         "  local aimem service: answering (v0.28.0)\n",
         {"state": "named", "name": "worker.crew", "address": "hub:worker.crew", "key": "kept", "key_file": "present",
          "deny_rule": "present", "bound_at": "2026-12-21T18:50:58.1Z", "recorded_at": "2026-12-21T18:50:58Z",
          "lines": ["hub:worker.crew (recorded 2026-12-21T18:50:58Z)", "key file present",
                    "the last binding step succeeded at 2026-12-21T18:50:58Z", "local aimem service: answering (v0.28.0)"],
          "service": {"state": "answering", "version": "v0.28.0"}}),
        ("hub name: hub:worker.crew (recorded 2026-12-21T18:50:58Z)\n"
         "  no key file\n"
         "  at the last ensure the key waited: the home's deny rule for the key files is absent\n",
         {"state": "named", "name": "worker.crew", "address": "hub:worker.crew", "key": "waiting", "key_file": "absent",
          "deny_rule": "absent", "recorded_at": "2026-12-21T18:50:58Z",
          "lines": ["hub:worker.crew (recorded 2026-12-21T18:50:58Z)", "no key file",
                    "at the last ensure the key waited: the home's deny rule for the key files is absent"]}),
        ("hub name: no hub name yet: the member's next start or `aicrew-agent join` ensures it\n",
         {"state": "pending", "lines": ["no hub name yet: the member's next start or `aicrew-agent join` ensures it"]}),
    ]

    def test_the_hub_name(self):
        model = "turn model: (the client's default) -> aicrew-sim (available)\n"
        for text, js in self.HUB_NAMES:
            with self.subTest(js["lines"][0]):
                self.assertEqual(self.check(changed(model, model + text), json_with(hub_name=js)), [])
                # One of the two without the section, and a line left out.
                self.assertTrue(self.check(CHECK_TEXT, json_with(hub_name=js)))
                self.assertTrue(self.check(changed(model, model + text)))
                self.assertTrue(self.check(changed(model, model + text), json_with(hub_name=dict(js, lines=js["lines"][:-1]))))

    def test_the_last_contact(self):
        # The two reports are of different moments, so only the time of a
        # contact in session may differ.
        model = "turn model: (the client's default) -> aicrew-sim (available)\n"
        lead = "in session, last contact with aicrewd at "
        js = json_with(entry={"status": "ready", "line": lead + "2026-12-27T10:00:00Z"})
        for at in ("2026-12-27T10:00:00Z", "2026-12-27T10:10:00Z"):
            self.assertEqual(self.check(changed(model, model + "entry: " + lead + at + "\n"), js), [])
        self.assertTrue(self.check(CHECK_TEXT, js))
        self.assertTrue(self.check(changed(model, model + "entry: " + lead + "2026-12-27T10:00:00Z; more\n"), js))
        self.assertTrue(self.check(changed(model, model + "entry: not in session\n"), js))

    def test_blocked(self):
        self.assertTrue(self.check(changed("status: ready", "status: blocked"), json_with(status="blocked")))

    def test_status_differs(self):
        self.assertTrue(self.check(changed("status: ready", "status: blocked")))

    def test_a_line_the_json_does_not_give(self):
        # The same report: every line the text prints is the JSON's.
        for old, new in (("aimem: aimem v0.11.5", "aimem: aimem v0.11.4"),
                         ("v0.0.0-20261206195545-a8442b5c8198 (same)", "v0.0.0-20261206195545-a8442b5c8198 (older)"),
                         ("ci-failed                    release", "ci-failed                    process"),
                         ("notice: this home runs under an OS user", "notice: this home runs under another OS user"),
                         ("service: unavailable", "service: running"),
                         ("--home /home/member/aicrew/agents/worker", "--home /home/member/aicrew/agents/other")):
            self.assertTrue(self.check(changed(old, new)), new)
        self.assertTrue(self.check(CHECK_TEXT + "notice: one more\n"))
        self.assertTrue(self.check(changed("  ci-rerun ", "  other ").replace("ci-rerun", "other")))

    def test_a_json_field_the_text_does_not_print(self):
        js = json_with(aicrew_agent=dict(CHECK_JSON["aicrew_agent"], go="go1.26.0"))
        self.assertEqual(self.check(js=js), [])

    def test_ready_and_a_blocked_line(self):
        self.assertTrue(self.check(CHECK_TEXT + "status: blocked\n"))
        self.assertTrue(self.check(changed("status: ready\n", "status: blocked\nstatus: ready\n")))

    def test_a_blocker_the_text_does_not_print(self):
        # checker.block sets reason; a client's missing skills are a blocker.
        self.assertTrue(self.check(js=json_with(reason="claude_skills")))
        clients = [dict(CHECK_JSON["clients"][0], missing_skills=["oh-code-review"])] + CHECK_JSON["clients"][1:]
        self.assertTrue(self.check(js=json_with(clients=clients)))

    def test_a_warning_in_the_text_only(self):
        self.assertTrue(self.check(changed("status: ready\n", "status: ready\nwarning: x\n")))

    def test_a_warning_naming_the_project(self):
        for warn in ("project pilot has no toolchain selected", "pilot: no toolchain selected",
                     "no toolchain for https://sim-gitea:3000/operator/pilot.git"):
            self.assertTrue(self.check(changed("status: ready\n", "status: ready\nwarning: %s\n" % warn),
                                       json_with(warnings=[warn])), warn)

    def test_the_turn_model_unavailable(self):
        self.assertTrue(self.check(changed("(available)", "(unavailable)"),
                                   json_with(turn_model=dict(CHECK_JSON["turn_model"], state="unavailable"))))

    def test_the_turn_model_differs(self):
        self.assertTrue(self.check(changed("-> aicrew-sim", "-> other-model")))

    def test_a_forge_state_differs(self):
        self.assertTrue(self.check(changed("repo-write  verified", "repo-write  refused")))

    def test_a_forge_row_missing(self):
        self.assertTrue(self.check(changed(
            "sim-gitea:3000               sim-worker               repo-write  verified\n", "")))

    def test_the_project_state_column_missing(self):
        self.assertTrue(self.check(changed("verified     verified\n", "verified\n")))

    def test_a_project_column_differs(self):
        self.assertTrue(self.check(changed("write    write    verified", "write    read     verified")))

    def test_an_extra_project_row(self):
        row = [l for l in CHECK_TEXT.splitlines() if l.startswith("pilot ")][0]
        self.assertTrue(self.check(changed(row + "\n", row + "\n" + row.replace("pilot ", "other ", 1) + "\n")))

    def test_not_verified(self):
        self.assertTrue(self.check(changed("verified     verified", "verified     unverified"),
                                   json_with(projects=[dict(CHECK_JSON["projects"][0], state="unverified")])))

    def test_no_project(self):
        self.assertTrue(self.check(js=json_with(projects=[])))

    def test_another_repository_in_both(self):
        self.assertEqual(self.agreed(), [])
        self.assertTrue(self.agreed(repository="https://sim-gitea:3000/operator/fixture.git"))

    def test_an_extra_row_for_another_repository_in_both(self):
        row = CHECK_JSON["projects"][0]
        js = json_with(projects=[row, dict(row, repository="https://sim-gitea:3000/operator/fixture.git")])
        self.assertTrue(self.check("\n".join(bringup.render(js)) + "\n", js))

    def test_another_value_beside_the_repository_in_both(self):
        # Each value the run sets with the repository: the project, the forge's
        # host, the member's account, the access it needs; and the token's state.
        for row in (dict(project="other"), dict(host="other-gitea:3000"), dict(account="sim-coordinator"),
                    dict(required="read"), dict(token="not_checked"), dict(state="insufficient")):
            self.assertTrue(self.agreed(**row), row)


class Main(unittest.TestCase):
    def test_usage(self):
        for argv in ([], ["nosuch"], ["granted", "x"], ["join", "a", "b", "c", "d", "e"], ["same", "a", "b", "c"], ["same", "a", "b", "c", "d", "e", "f", "g", "h"],
                     ["escalations", "a"], ["merges", "a", "b"], ["archinit", "a"], ["versions", "a", "b", "c", "d"],
                     ["invitations", "a", "b", "c"], ["team", "a", "b"], ["access", "a", "b"],
                     ["join", "a", "b", "c", "d", "e", "f", "g"], ["versions", "a", "b", "c", "d", "e", "f"]):
            self.assertEqual(bringup.main(argv), 2, argv)


if __name__ == "__main__":
    unittest.main()

"""Tests of bringup.py on outputs as the simulation's run printed them.

Each check's clauses have a test here that gives it a well-formed wrong
output; the pull request's table names them (task 01a22d8d-fe1d).
"""
import json
import os
import shutil
import tempfile
import unittest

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

COMMIT = "a8442b5c819884881f75578bc0f07834b7d61239"
AGENT = "aicrew-agent v0.0.0-20261206195545-a8442b5c8198 (a8442b5c8198)"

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
aicrew: put the architect credential in /home/sessiond/aicrew/architect/creds/aicrew.architect: aicrew architect credential issue --label LABEL --output /home/sessiond/aicrew/architect/creds/aicrew.architect
"""

MERGE = {"task": {"task_id": "t-1"}, "result_ref": "https://sim-gitea:3000/operator/pilot/pulls/6",
         "pull": {"number": 6, "url": "https://sim-gitea:3000/operator/pilot/pulls/6", "state": "open"}}

CHECK_TEXT = """status: ready
aicrew-agent: v0.0.0-20261206195545-a8442b5c8198
claude: 2.1.286 (Claude Code) (supported), aimem MCP connected
turn model: (the client's default) -> aicrew-sim (available)
forge host                   account                  purpose     state
sim-gitea:3000               sim-worker               repo-write  verified
project              repository                                   host                     account              required access   token        state
pilot                https://sim-gitea:3000/operator/pilot.git    sim-gitea:3000           sim-worker           write    write    verified     verified
automations (the release's defaults; no open attempt names a process pin):
  name                     runs at                      source     commit
notice: this home runs under an OS user
service: unavailable (no supported service manager: systemctl not found)
"""

CHECK_JSON = {
    "status": "ready",
    "turn_model": {"configured": "", "resolved": "aicrew-sim", "state": "available"},
    "forge": [{"host": "sim-gitea:3000", "account": "sim-worker", "purpose": "repo-write", "state": "verified"}],
    "projects": [{"project": "pilot", "repository": "https://sim-gitea:3000/operator/pilot.git", "host": "sim-gitea:3000",
                  "account": "sim-worker", "required": "write", "access": "write", "token": "verified", "state": "verified"}],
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


class Access(Files):
    def check(self, text, users=("crew-worker", "crew-coordinator")):
        return bringup.access(self.write("a", text), list(users))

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
    def check(self, agent=AGENT, aimem="aimem v0.11.5", client="2.1.286 (Claude Code)", commit=COMMIT):
        self.write("agent-version.out", agent + "\n")
        self.write("aimem-version.out", aimem + "\n")
        self.write("client-version.out", client + "\n")
        return bringup.versions(self.dir, "0.11.5", "2.1.286", commit)

    def test_the_builds(self):
        self.assertEqual(self.check(), [])
        self.assertEqual(self.check(agent="aicrew-agent v0.11.8-0.20261206195545-a8442b5c8198+dirty (a8442b5c8198, modified)"), [])

    def test_a_wrong_agent_version(self):
        self.assertTrue(self.check(agent="aicrew-agent v9.9.9 (a8442b5c8198)"))
        self.assertTrue(self.check(agent="aicrew-agent v0.11.7 (7a537f8526c0)"))

    def test_another_builds_agent(self):
        self.assertTrue(self.check(agent="aicrew-agent v0.0.0-20261206195545-bad48a6c09dc (bad48a6c09dc)"))

    def test_a_wrong_client_version(self):
        self.assertTrue(self.check(client="9.9.9 (Claude Code)"))

    def test_a_wrong_aimem_version(self):
        self.assertTrue(self.check(aimem="aimem v0.11.6"))

    def test_an_extra_line(self):
        self.assertTrue(self.check(client="2.1.286 (Claude Code)\n2.1.287 (Claude Code)"))

    def test_the_build_unknown(self):
        self.assertTrue(any("not known" in e for e in self.check(commit="")))


class Join(Files):
    def check(self, text=JOIN, skills=SKILLS, account="sim-worker"):
        return bringup.join(self.write("j", text), "sim-gitea:3000", account, "pilot", self.write("s", skills))

    def test_the_report(self):
        self.assertEqual(self.check(), [])

    def test_not_ready(self):
        self.assertTrue(self.check(JOIN.replace("status: ready", "status: blocked")))

    def test_ready_only_further_down(self):
        self.assertTrue(self.check(JOIN.replace("status: ready\n", "status: blocked\n", 1) + "status: ready\n"))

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
        self.assertTrue(self.check(ARCH.replace("--output /home/sessiond/aicrew/architect/creds/aicrew.architect",
                                                "--output /tmp/aicrew.architect")))

    def test_swapped(self):
        a, b = ARCH.splitlines()
        self.assertTrue(self.check(b + "\n" + a + "\n"))

    def test_a_line_after(self):
        self.assertTrue(self.check(ARCH + "aicrew: one more\n"))


class Merges(Files):
    def check(self, rows, pull="6"):
        return bringup.merges(self.write("m", rows), "t-1", pull)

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
        other = dict(MERGE, result_ref="https://sim-gitea:3000/operator/pilot/pulls/7")
        del other["pull"]
        self.assertTrue(self.check([other]))

    def test_a_pull_detail_of_another_number(self):
        self.assertTrue(self.check([dict(MERGE, pull=dict(MERGE["pull"], number=7))]))

    def test_listed_twice(self):
        self.assertTrue(self.check([MERGE, MERGE]))

    def test_not_listed(self):
        self.assertTrue(self.check([]))
        self.assertTrue(bringup.merges(self.write("n", "null"), "t-1", "6"))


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


class Team(Files):
    def check(self, d):
        return bringup.team(self.write("t", d), "crew", ["coordinator", "worker"])

    def test_the_roles(self):
        self.assertEqual(self.check({"name": "crew", "members": [{"role": "coordinator"}, {"role": "worker"}]}), [])

    def test_a_role_missing(self):
        self.assertTrue(self.check({"name": "crew", "members": [{"role": "coordinator"}, {"role": "independent"}]}))

    def test_another_team(self):
        self.assertTrue(self.check({"name": "other", "members": [{"role": "coordinator"}, {"role": "worker"}]}))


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
        return bringup.same(self.write("t", text), self.write("j", js if js is not None else CHECK_JSON), "pilot")

    def test_text_and_json(self):
        self.assertEqual(self.check(), [])
        warn = "project other has no toolchain selected"
        self.assertEqual(self.check(changed("status: ready\n", "status: ready\nwarning: %s\n" % warn), json_with(warnings=[warn])), [])

    def test_blocked(self):
        self.assertTrue(self.check(changed("status: ready", "status: blocked"), json_with(status="blocked")))

    def test_status_differs(self):
        self.assertTrue(self.check(changed("status: ready", "status: blocked")))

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


class Main(unittest.TestCase):
    def test_usage(self):
        for argv in ([], ["nosuch"], ["granted", "x"], ["join", "a", "b", "c", "d"], ["same", "a", "b", "c", "d"],
                     ["escalations", "a"], ["merges", "a", "b"], ["archinit", "a"], ["versions", "a", "b", "c"],
                     ["invitations", "a", "b", "c"], ["team", "a", "b"]):
            self.assertEqual(bringup.main(argv), 2, argv)


if __name__ == "__main__":
    unittest.main()

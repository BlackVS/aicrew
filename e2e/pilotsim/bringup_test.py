"""Tests of bringup.py on outputs as the simulation's run printed them."""
import json
import os
import shutil
import tempfile
import unittest

import bringup

ACCESS = """PROJECT  GRANTED  TOKEN                  USER  SCOPE  EXPIRES
pilot    (none)   (none that can write)

USER              STATE    GROUPS  TOKENS
crew-coordinator  enabled  -       crew-coordinator (user, 2027-03-06 16:12Z)
crew-worker       enabled  -       crew-worker (user, 2027-03-06 16:12Z)

disabled users and revoked or expired tokens are hidden; --all shows them, --json prints the whole document
"""

JOIN = """status: ready
agent: a-1  team: t-1
forge sim-gitea:3000: provisioned, account sim-worker, creds/sim-gitea-3000.sim-worker.repo-write
skills: from the hub for project pilot, inside the team's conversation c-1
  installed oh-code-review 1.43.0 (release) for claude: .claude/skills/oh-code-review
  installed verify-delivery 1.43.0 (release) for claude: .claude/skills/verify-delivery
aicrew-agent: v0.0.0-20261206161101-bad48a6c09dc
"""

CHECK_TEXT = """status: ready
aicrew-agent: v0.0.0-20261206161101-bad48a6c09dc
turn model: (the client's default) -> aicrew-sim (available)
forge host                   account                  purpose     state
sim-gitea:3000               sim-worker               repo-write  verified
project              repository                                   host                     account              required access   token        state
pilot                https://sim-gitea:3000/operator/pilot.git    sim-gitea:3000           sim-worker           write    write    verified     verified
"""

CHECK_JSON = {
    "status": "ready",
    "turn_model": {"state": "available"},
    "forge": [{"host": "sim-gitea:3000", "account": "sim-worker", "purpose": "repo-write", "state": "verified"}],
    "projects": [{"project": "pilot", "repository": "https://sim-gitea:3000/operator/pilot.git", "state": "verified"}],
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
        p = self.write("o", "granted: pilot\nevery project is granted to team crew\n")
        self.assertEqual(bringup.granted(p, "crew"), [])
        self.assertTrue(bringup.granted(p, "other"))
        self.assertTrue(bringup.granted(self.write("o2", "granted: pilot\n"), "crew"))


class Access(Files):
    def test_users_and_their_tokens(self):
        p = self.write("a", ACCESS)
        self.assertEqual(bringup.access(p, ["crew-worker", "crew-coordinator"]), [])
        self.assertTrue(bringup.access(p, ["crew-independent"]))
        q = self.write("b", ACCESS.replace("crew-worker (user, 2027-03-06 16:12Z)", "-"))
        self.assertTrue(bringup.access(q, ["crew-worker"]))
        r = self.write("c", ACCESS.replace("crew-worker       enabled", "crew-worker       disabled"))
        self.assertTrue(bringup.access(r, ["crew-worker"]))


class Invitations(Files):
    def test_states_and_redeemed(self):
        invs = [{"id": "1", "label": "worker", "state": "redeemed"}, {"id": "2", "label": "independent", "state": "issued"}]
        p = self.write("i", invs)
        self.assertEqual(bringup.invitations(p, []), [])
        self.assertEqual(bringup.invitations(p, ["worker"]), [])
        self.assertTrue(bringup.invitations(p, ["independent"]))
        self.assertTrue(bringup.invitations(self.write("j", [{"id": "1", "label": "worker"}]), []))
        self.assertTrue(bringup.invitations(self.write("k", []), []))


class Versions(Files):
    def test_each_prints_a_version(self):
        self.write("agent-version.out", "aicrew-agent v0.0.0-20261206161101-bad48a6c09dc (bad48a6c09dc)\n")
        self.write("aimem-version.out", "aimem v0.11.5\n")
        self.write("client-version.out", "2.1.286 (Claude Code)\n")
        self.assertEqual(bringup.versions(self.dir, "0.11.5"), [])
        self.assertTrue(bringup.versions(self.dir, "0.11.6"))
        self.write("agent-version.out", "aicrew-agent v0.11.7\n")
        self.assertEqual(bringup.versions(self.dir, "0.11.5"), [])
        for name, bad in (("agent-version.out", "aicrew-agent\n"), ("client-version.out", "claude\n"),
                          ("client-version.out", "")):
            with open(os.path.join(self.dir, name)) as f:
                keep = f.read()
            self.write(name, bad)
            self.assertTrue(bringup.versions(self.dir, "0.11.5"), name)
            self.write(name, keep)


class Join(Files):
    def test_the_report(self):
        p = self.write("j", JOIN)
        self.assertEqual(bringup.join(p, "sim-gitea:3000", "sim-worker", "pilot"), [])
        self.assertTrue(bringup.join(p, "sim-gitea:3000", "sim-coordinator", "pilot"))
        for old, new in (("status: ready", "status: blocked"), (": provisioned,", ": unchanged,"),
                         ("  installed oh-code-review", "  kept oh-code-review"), ("project pilot", "project other")):
            self.assertTrue(bringup.join(self.write("k", JOIN.replace(old, new)), "sim-gitea:3000", "sim-worker", "pilot"), old)


class ArchInit(Files):
    def test_the_last_two_lines(self):
        ok = "aicrew: wrote x\naicrew: the architect directory is ready; start Claude Code in /d\naicrew: put the architect credential in /d/creds: x\n"
        self.assertEqual(bringup.archinit(self.write("a", ok)), [])
        lines = ok.splitlines()
        self.assertTrue(bringup.archinit(self.write("b", "\n".join([lines[0], lines[2], lines[1]]))))
        self.assertTrue(bringup.archinit(self.write("c", ok + "aicrew: one more\n")))


class Merges(Files):
    def test_the_task_and_its_pull_request(self):
        p = self.write("m", [{"task": {"task_id": "t-1"}, "pull": {"number": 7}}, {"task": {"task_id": "t-2"}}])
        self.assertEqual(bringup.merges(p, "t-1", "7"), [])
        self.assertTrue(bringup.merges(p, "t-1", "8"))
        self.assertEqual(bringup.merges(p, "t-2", "9"), [])
        self.assertTrue(bringup.merges(p, "t-3", "7"))
        self.assertTrue(bringup.merges(self.write("n", []), "t-1", "7"))
        self.assertTrue(bringup.merges(self.write("o", "null"), "t-1", "7"))


class Escalations(Files):
    def test_the_open_list(self):
        p = self.write("g", [{"id": "e-0"}, {"id": "e-1"}])
        self.assertEqual(bringup.escalations(p, "e-1"), [])
        self.assertTrue(bringup.escalations(p, "e-2"))
        full = self.write("g", [{"id": "01a24c9d-429a-7868-bd9f-abd01bc99bb5"}, {"id": "01a24c9d-4290-0000"}])
        self.assertEqual(bringup.escalations(full, "01a24c9d-429a"), [])
        self.assertEqual(bringup.escalations(full, "01a24c9d-429a-7868-bd9f-abd01bc99bb5"), [])
        self.assertTrue(bringup.escalations(full, "01a24c9d-42"))
        self.assertTrue(bringup.escalations(full, "01a24c9d"))
        self.assertTrue(bringup.escalations(self.write("e", []), "e-1"))
        self.assertTrue(bringup.escalations(self.write("f", "null"), "e-1"))


class Team(Files):
    def test_the_roles(self):
        p = self.write("t", {"members": [{"role": "coordinator"}, {"role": "worker"}]})
        self.assertEqual(bringup.team(p, ["coordinator", "worker"]), [])
        self.assertTrue(bringup.team(self.write("u", {"members": [{"role": "coordinator"}]}), ["coordinator", "worker"]))


class Same(Files):
    def test_text_and_json(self):
        t, j = self.write("t", CHECK_TEXT), self.write("j", CHECK_JSON)
        self.assertEqual(bringup.same(t, j, "pilot"), [])
        warn = "project pilot has no toolchain selected: this worker does not run its build"
        cases = [
            (CHECK_TEXT.replace("status: ready", "status: blocked"), CHECK_JSON),
            (CHECK_TEXT.replace("(available)", "(unavailable)"), CHECK_JSON),
            (CHECK_TEXT.replace("repo-write  verified", "repo-write  refused"), CHECK_JSON),
            (CHECK_TEXT.replace("status: ready\n", "status: ready\nwarning: %s\n" % warn), dict(CHECK_JSON, warnings=[warn])),
            (CHECK_TEXT.replace("status: ready\n", "status: ready\nwarning: x\n"), CHECK_JSON),
            (CHECK_TEXT.replace("verified     verified", "verified     unverified"),
             dict(CHECK_JSON, projects=[dict(CHECK_JSON["projects"][0], state="unverified")])),
            (CHECK_TEXT, dict(CHECK_JSON, projects=[])),
        ]
        for text, js in cases:
            self.assertTrue(bringup.same(self.write("t2", text), self.write("j2", js), "pilot"), text)
        other = dict(CHECK_JSON, warnings=["project other has no toolchain selected"])
        self.assertEqual(bringup.same(self.write("t3", CHECK_TEXT.replace("status: ready\n",
                         "status: ready\nwarning: project other has no toolchain selected\n")), self.write("j3", other), "pilot"), [])


class DenyRules(Files):
    def test_the_notice(self):
        self.assertEqual(bringup.denyrules(self.write("a", {"notices": ["this home runs under an OS user"]})), [])
        self.assertEqual(bringup.denyrules(self.write("b", {"status": "ready"})), [])
        self.assertTrue(bringup.denyrules(self.write("c", {"notices": [
            ".claude/settings.json lacks 2 of the 30 managed deny rules (first: Bash(rm -rf:*)), so Claude Code"]})))


class Main(unittest.TestCase):
    def test_usage(self):
        for argv in ([], ["nosuch"], ["granted", "x"], ["join", "a", "b", "c"], ["same", "a", "b", "c", "d"],
                     ["escalations", "a"], ["merges", "a", "b"]):
            self.assertEqual(bringup.main(argv), 2, argv)


if __name__ == "__main__":
    unittest.main()

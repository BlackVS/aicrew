"""Tests of teamrights.py: python3 e2e/pilotsim/teamrights_test.py"""
import contextlib
import io
import os
import sqlite3
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import teamrights  # noqa: E402

NAMES = {"a-c": "coordinator.crew", "a-w": "worker.crew", "a-i": "independent.crew"}
ARGS = ["coordinator.crew"] + ["%s=%s" % kv for kv in NAMES.items()]


class Store(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = tmp.name
        self.sql("CREATE TABLE team_names (team_id, agent_id, name)")
        self.sql("CREATE TABLE team_rights (team_id, to_agent, to_name, sender, given, again, refusal)")
        self.sql("CREATE TABLE team_directions (team_id, from_kind, to_kind, enabled)")

    def sql(self, q, *args):
        db = sqlite3.connect(os.path.join(self.dir, "aicrew.db"))
        db.execute(q, args)
        db.commit()
        db.close()

    def fill(self):
        for agent, name in NAMES.items():
            self.sql("INSERT INTO team_names VALUES ('t', ?, ?)", agent, name)
            if agent != "a-c":
                self.sql("INSERT INTO team_rights VALUES ('t', ?, ?, 'coordinator.crew', 1, 0, '')", agent, name)

    def run_it(self, *argv):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = teamrights.main(list(argv))
        return code, err.getvalue()

    def given(self, *args):
        return self.run_it("given", self.dir, "t", *(args or ARGS))

    def fails(self, text):
        code, err = self.given()
        self.assertEqual(code, 1, err)
        self.assertIn(text, err)

    def test_none(self):
        self.assertEqual(self.run_it("none", self.dir, "t"), (0, ""))
        self.fill()
        self.assertEqual(self.run_it("none", self.dir, "other")[0], 0)
        self.assertEqual(self.run_it("none", self.dir, "t")[0], 1)

    def test_none_with_a_name_alone(self):
        self.sql("INSERT INTO team_names VALUES ('t', 'a-w', 'worker.crew')")
        self.assertEqual(self.run_it("none", self.dir, "t")[0], 1)

    def test_given(self):
        self.fill()
        self.assertEqual(self.given(), (0, ""))

    def test_no_rights(self):
        self.fill()
        self.sql("DELETE FROM team_rights")
        self.fails("no right of coordinator.crew to write to worker.crew")

    def test_a_missing_name(self):
        self.fill()
        self.sql("DELETE FROM team_names WHERE agent_id = 'a-i'")
        self.fails("the store has the hub names")

    def test_a_missing_right(self):
        self.fill()
        self.sql("DELETE FROM team_rights WHERE to_agent = 'a-i'")
        self.fails("no right of coordinator.crew to write to independent.crew")

    def test_a_right_not_given(self):
        for change in ("given = 0", "again = 1", "refusal = 'name_not_found'"):
            with self.subTest(change):
                self.setUp()
                self.fill()
                self.sql("UPDATE team_rights SET %s WHERE to_agent = 'a-w'" % change)
                self.fails("the right of coordinator.crew to write to worker.crew is not given")

    def test_another_right(self):
        self.fill()
        self.sql("INSERT INTO team_rights VALUES ('t', 'a-c', 'coordinator.crew', 'worker.crew', 1, 0, '')")
        self.fails("a right of worker.crew to write to coordinator.crew, which no direction asks for")

    def test_an_operators_direction(self):
        self.fill()
        self.sql("INSERT INTO team_directions VALUES ('t', 'coordinator', 'all', 1)")
        self.fails("the operator changed the team's directions")
        self.assertEqual(self.run_it("none", self.dir, "t")[0], 1)

    def test_usage(self):
        self.assertEqual(self.run_it()[0], 2)
        self.assertEqual(self.run_it("given", self.dir, "t", "coordinator.crew")[0], 2)
        self.assertEqual(self.given("other.crew", *ARGS[1:])[0], 2)


if __name__ == "__main__":
    unittest.main()

"""Unit tests of cycle.py: the rule for who submits (task 01a2113d-fa1e), the coordinator's turn records (01a22f17-4756)
and the quiet snapshot (01a1fe21-02d9).

    python3 e2e/pilotsim/cycle_test.py
"""
import json
import os
import contextlib
import io
import shutil
import sqlite3
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cycle  # noqa: E402

# A copy of v0.11.3's worker guidance on submitting, which predates
# `forge pr review` (#285): the worker submits itself.
EARLIER_ROLES = """## Work turn

- Submit the pull request with `aicrew-agent step submit` once its gates are green.
"""

# This tree's and v0.11.5's wording, as the release's join writes it.
LAUNCHER_ROLES = """## Work turn

- Post your own review with `aicrew-agent forge pr` (%s), and leave the
  submit to the launcher where gates-green is in the set.
""" % cycle.REVIEW_GUIDANCE

BUILD = "1111111111111111111111111111111111111111"
RELEASE = "6c2aeb51fbc41abb2efd553af37ac76da659b62f"


def home(root, roles, commit, version, gates_green="release"):
    """A cycle's submit snapshot with the worker's check report and
    docs/ROLES.md; gates_green is the automation's source, or None for a
    report that lists no gates-green."""
    snap = os.path.join(root, "cycle-1", "submit")
    worker = os.path.join(snap, "homes", "worker")
    os.makedirs(worker)
    entries = [{"name": "review-request", "source": "release"}]
    if gates_green is not None:
        entries.append({"name": "gates-green", "source": gates_green})
    rep = {"aicrew_agent": {"version": version, "commit": commit}, "automations": {"entries": entries}}
    with open(os.path.join(worker, "check.json"), "w", encoding="utf-8") as f:
        json.dump(rep, f)
    if roles is not None:
        with open(os.path.join(worker, "ROLES.md"), "w", encoding="utf-8") as f:
            f.write(roles)
    return snap


class LauncherSubmits(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        os.environ["PILOTSIM_BUILD_COMMIT"] = BUILD

    def tearDown(self):
        import shutil
        shutil.rmtree(self.root, ignore_errors=True)

    def check(self, snap, case, want, why=""):
        got, reason = cycle.launcher_submits(snap, case)
        self.assertEqual((got, reason == ""), (want, why == ""), reason)
        if why:
            self.assertIn(why, reason)

    def test_earlier_release_submits_itself(self):
        # v0.11.3: gates-green is in its set, but its guidance has the
        # worker submit.
        self.check(home(self.root, EARLIER_ROLES, "a" * 40, "v0.11.3"), "", False)

    def test_previous_release_leaves_it_to_the_launcher(self):
        # v0.11.5, the release the upgrade scenario starts from: not this
        # tree's build, and the launcher submits.
        self.check(home(self.root, LAUNCHER_ROLES, RELEASE, "v0.11.5"), "", True)

    def test_this_build_leaves_it_to_the_launcher(self):
        self.check(home(self.root, LAUNCHER_ROLES, BUILD, "v0.11.5-dev"), "", True)

    def test_f1_submits_itself(self):
        self.check(home(self.root, LAUNCHER_ROLES, BUILD, "v0.11.5-dev"), "F1", False)

    def test_gates_green_disabled_or_absent(self):
        self.check(home(os.path.join(self.root, "a"), LAUNCHER_ROLES, BUILD, "x", gates_green="disabled"), "", False)
        self.check(home(os.path.join(self.root, "b"), LAUNCHER_ROLES, BUILD, "x", gates_green=None), "", False)

    def test_no_guidance_read_is_unknown(self):
        self.check(home(self.root, None, RELEASE, "v0.11.5"), "", False, why="no docs/ROLES.md of the worker")

    def test_a_later_snapshot_reads_the_submit_snapshot(self):
        # A step after the submit (here the cycle's done) reads the worker
        # as the submit snapshot saw it, as after an upgrade.
        home(self.root, LAUNCHER_ROLES, RELEASE, "v0.11.5")
        done = os.path.join(self.root, "cycle-1", "done")
        os.makedirs(done)
        self.check(done, "", True)


class HandoffGrowing(unittest.TestCase):
    """The parts of the coordinator's handoff that the brief bounds."""

    def test_without_a_heading_the_first_paragraph_is_the_header(self):
        doc = "# Handoff\n\nThe intro.\n- a line\n"
        self.assertEqual(cycle.handoff_growing(doc), len("The intro.\n- a line"))

    def test_from_the_first_section_on(self):
        doc = "# Handoff\n\nThe intro.\n\n## Decisions\n\n- one\n"
        self.assertEqual(cycle.handoff_growing(doc), len("## Decisions\n\n- one"))

    def test_the_bound(self):
        doc = "# Handoff\n\n" + "- é\n" * 2000
        self.assertGreater(cycle.handoff_growing(doc), cycle.HANDOFF_GROWING)
        self.assertEqual(cycle.handoff_growing("# Handoff"), 0)

    def test_the_check_is_the_regular_cycles(self):
        doc = "# Handoff\n\n" + "- a note\n" * 1000
        self.assertEqual(len(cycle.handoff_bound_errors(doc, "")), 1)
        self.assertEqual(cycle.handoff_bound_errors(doc, "P1"), [])
        self.assertEqual(cycle.handoff_bound_errors("# Handoff\n\n- a note\n", ""), [])


class TurnRecords(unittest.TestCase):
    """The coordinator's turn records of this build (task 01a22f17-4756)."""

    NOTHING = {"result": False, "why": "a message it was started for was acknowledged", "steps": 1}

    def test_an_earlier_release_then_this_build(self):
        turns = [{"id": "old"}, {"id": "t1", "changed_nothing": self.NOTHING, "brief_messages": ["m1", "m2"], "causes": [
            {"message": "m1", "kind": "action.needed", "subjects": [{"kind": "pull", "row": "A4"}]},
            {"message": "m2", "kind": "lifecycle", "row": "lifecycle"},
            {"message": "m3", "kind": "lifecycle", "unread": True}]}]
        self.assertEqual(cycle.turn_record_errors(turns), [])

    def test_none_of_this_build(self):
        self.assertEqual(len(cycle.turn_record_errors([{"id": "old"}])), 1)

    def test_a_later_record_without_the_fields_or_a_row(self):
        turns = [{"id": "t1", "changed_nothing": self.NOTHING}, {"id": "t2"},
                 {"id": "t3", "changed_nothing": self.NOTHING, "causes": [
                     {"message": "m1", "kind": "action.needed", "subjects": [{"kind": "answer"}]}]}]
        errs = cycle.turn_record_errors(turns)
        self.assertEqual(len(errs), 2, errs)
        self.assertIn("turn t2 has no changed_nothing", errs[0])
        self.assertIn("message m1 has no row", errs[1])

    def test_a_brief_message_missing_from_the_causes(self):
        turns = [{"id": "t1", "changed_nothing": self.NOTHING, "brief_messages": ["m1", "m2"], "causes": [
            {"message": "m1", "kind": "message", "row": "message"}]},
                 {"id": "t2", "changed_nothing": self.NOTHING, "brief_messages": ["m3"]}]
        errs = cycle.turn_record_errors(turns)
        self.assertEqual(len(errs), 2, errs)
        self.assertIn("turn t1: message m2 of its brief", errs[0])
        self.assertIn("turn t2: message m3 of its brief", errs[1])


class QuietSnapshot(unittest.TestCase):
    """The wait before a snapshot (quiet) and the check's message part (unacked) read one predicate,
    over the attempt the check reads (task 01a1fe21-02d9)."""
    T, C, W, X = "task", "coord", "work", "indep"

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d, True)
        os.makedirs(os.path.join(self.d, "store"))
        with open(os.path.join(self.d, "ids.json"), "w") as f:
            json.dump({"task": self.T, "coordinator": self.C, "worker": self.W, "indep": self.X}, f)
        self.db = sqlite3.connect(os.path.join(self.d, "store", "aicrew.db"))
        self.db.executescript("""
            CREATE TABLE attempts (id TEXT, task_id TEXT, created_at TEXT);
            CREATE TABLE messages (id TEXT, seq INTEGER, kind TEXT, task_id TEXT, attempt_id TEXT);
            CREATE TABLE message_recipients (message_id TEXT, agent_id TEXT, first_delivered_at TEXT,
                                             acknowledged_at TEXT);
            INSERT INTO attempts VALUES ('a1', 'task', '1'), ('a2', 'task', '2'), ('b1', 'other', '1');""")
        self.addCleanup(self.db.close)
        self.seq = 0

    def send(self, to, delivered, acked, attempt="a2", task=None):
        self.seq += 1
        m = "m%d" % self.seq
        self.db.execute("INSERT INTO messages VALUES (?, ?, 'lifecycle', ?, ?)", (m, self.seq, task, attempt))
        self.db.execute("INSERT INTO message_recipients VALUES (?, ?, ?, ?)", (m, to, delivered, acked))
        self.db.commit()
        return m

    def test_a_delivered_message_not_acked_is_what_both_read(self):
        self.send(self.C, "t1", None)
        self.send(self.W, "t1", "", task=self.T, attempt=None)
        self.assertEqual(cycle.quiet(self.d), [(1, "lifecycle"), (2, "lifecycle")])
        self.assertEqual(cycle.unacked(self.db, self.C, "a2", self.T), [(1, "lifecycle")])

    def test_acked_undelivered_and_others_are_quiet(self):
        m = self.send(self.C, "t1", None)
        self.send(self.W, None, None)                  # a held member's: not delivered
        self.send(self.W, "", None)
        self.send(self.X, "t1", None)                  # another member
        self.send(self.C, "t1", None, attempt="b1")    # another task's attempt
        self.send(self.C, "t1", None, attempt="a1")    # an earlier attempt, which the check does not read
        self.assertEqual(cycle.quiet(self.d), [(1, "lifecycle")])
        self.db.execute("UPDATE message_recipients SET acknowledged_at = 't2' WHERE message_id = ?", (m,))
        self.db.commit()
        self.assertEqual(cycle.quiet(self.d), [])
        self.assertEqual(cycle.main(["quiet", self.d]), 0)

    def test_the_check_fails_exactly_where_the_wait_would_go_on(self):
        not_acked = "was delivered and not acked"
        self.send(self.C, "t0", "t0")
        self.send(self.W, "t0", "t0")
        cases = [(self.C, "t1", None), (self.W, "t1", ""), (self.W, None, None), (self.X, "t1", None),
                 (self.C, "t1", None, "a1")]
        for c in cases:
            m = self.send(*c[:3], **({"attempt": c[3]} if len(c) > 3 else {}))
            errs = [e for e in cycle.message_errors(self.db, cycle.loadj(self.d, "ids.json"), "a2", self.T, "accept")
                    if not_acked in e]
            self.assertEqual(bool(errs), bool(cycle.quiet(self.d)), (c, errs))
            self.db.execute("DELETE FROM message_recipients WHERE message_id = ?", (m,))
            self.db.commit()
        self.assertEqual(cycle.message_errors(self.db, cycle.loadj(self.d, "ids.json"), "a2", self.T, "accept"), [])

    def test_no_attempt_is_quiet(self):
        self.db.execute("DELETE FROM attempts WHERE task_id = 'task'")
        self.send(self.C, "t1", None, task=self.T, attempt=None)
        self.db.commit()
        self.assertEqual(cycle.quiet(self.d), [])


class AuditOperations(unittest.TestCase):
    """Who may have called an operation in the store's audit (audit_errors)."""

    def errors(self, kind, caller, op, case):
        db = sqlite3.connect(":memory:")
        self.addCleanup(db.close)
        db.execute("CREATE TABLE audit (caller_kind TEXT, caller_id TEXT, operation TEXT)")
        db.execute("INSERT INTO audit VALUES (?, ?, ?)", (kind, caller, op))
        return cycle.audit_errors(db, {"coordinator": "coord", "worker": "work"}, case)

    def test_a_direction_of_the_teams_mail(self):
        op = "team.set_direction"
        self.assertEqual(self.errors("operator", "op", op, "P1"), [])
        self.assertEqual(self.errors("operator", "op", op, ""), ["aicrewd: the audit has the operator call " + op])
        for case in ("P1", ""):
            self.assertEqual(self.errors("agent", "work", op, case), ["aicrewd: a member called %s as agent" % op])

    def test_the_other_kinds(self):
        self.assertEqual(self.errors("operator", "op", "team.create", ""), [])
        self.assertEqual(self.errors("operator", "op", "agent.remove", "P1"),
                         ["aicrewd: the audit has the operator call agent.remove"])
        self.assertEqual(self.errors("agent", "coord", "attempt.offer", ""), [])
        self.assertEqual(self.errors("operator", "work", "attempt.offer", "P1"),
                         ["aicrewd: the audit has the operator call attempt.offer"])


class LatestAttempt(unittest.TestCase):
    """cycle.py attempt STORE_DIR TASK: the task's latest attempt, through the command line."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d)
        db = sqlite3.connect(os.path.join(self.d, "aicrew.db"))
        db.executescript("""
            CREATE TABLE attempts (id TEXT, task_id TEXT, created_at TEXT);
            INSERT INTO attempts VALUES ('a1', 't1', '2026-12-18T07:00:00Z');
            INSERT INTO attempts VALUES ('a2', 't1', '2026-12-18T07:05:00Z');
            INSERT INTO attempts VALUES ('b1', 't2', '2026-12-18T07:10:00Z');
        """)
        db.commit()
        db.close()

    def run_cli(self, task):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = cycle.main(["attempt", self.d, task])
        return rc, out.getvalue().strip()

    def test_the_latest(self):
        self.assertEqual(self.run_cli("t1"), (0, "a2"))
        self.assertEqual(self.run_cli("t2"), (0, "b1"))

    def test_none(self):
        self.assertEqual(self.run_cli("t3"), (1, ""))


class MergeJobEra(unittest.TestCase):
    """The merge job's checks apply to a cycle whose merge step's store had
    the job (task 01a2607b-3504): a first cycle read again after the upgrade
    predates it."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def store(self, step, with_job):
        path = os.path.join(self.tmp, "cycle-1", step, "store")
        os.makedirs(path)
        db = sqlite3.connect(os.path.join(path, "aicrew.db"))
        db.execute("CREATE TABLE attempts (id TEXT)")
        if with_job:
            db.execute("CREATE TABLE merge_jobs (attempt_id TEXT)")
        db.commit()
        return os.path.join(self.tmp, "cycle-1", step), db

    def test_upgrade_after_reads_the_merge_step(self):
        self.store("merge", False)
        d, db = self.store("upgrade-after", True)
        self.addCleanup(db.close)
        self.assertFalse(cycle.merge_job_era(d, db))

    def test_job_at_the_merge_step(self):
        self.store("merge", True)
        d, db = self.store("done", True)
        self.addCleanup(db.close)
        self.assertTrue(cycle.merge_job_era(d, db))

    def test_before_the_merge_step_reads_its_own_store(self):
        d, db = self.store("accept", True)
        self.addCleanup(db.close)
        self.assertTrue(cycle.merge_job_era(d, db))

    def test_the_merge_step_itself(self):
        d, db = self.store("merge", False)
        self.addCleanup(db.close)
        self.assertFalse(cycle.merge_job_era(d, db))


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""queuerecord.py's record on a made-up store and homes: python3 e2e/pilotsim/queuerecord_test.py."""
import json
import os
import sqlite3
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import queuerecord  # noqa: E402

T1, T2 = "01a10000-0000-7000-8000-0000000000t1", "01a10000-0000-7000-8000-0000000000t2"
W, C = "agent-worker", "agent-coordinator"


def store(d, second_offered):
    os.makedirs(os.path.join(d, "store"))
    db = sqlite3.connect(os.path.join(d, "store", "aicrew.db"))
    db.executescript("""
        CREATE TABLE attempts (id TEXT, task_id TEXT, state TEXT, phase TEXT, created_at TEXT, updated_at TEXT, delivery_at TEXT);
        CREATE TABLE attempt_steps (attempt_id TEXT, operation TEXT, outcome TEXT, refusal TEXT, settled_at TEXT);
        CREATE TABLE messages (id TEXT, seq INTEGER, kind TEXT, task_id TEXT, text TEXT, created_at TEXT);
        CREATE TABLE message_recipients (message_id TEXT, agent_id TEXT, first_delivered_at TEXT, acknowledged_at TEXT);
    """)
    db.execute("INSERT INTO attempts VALUES ('A1', ?, 'closed', 'finalized', '2026-12-04T10:00:00.000000000Z', '', "
               "'2026-12-04T10:20:00.000000000Z')", (T1,))
    db.execute("INSERT INTO attempt_steps VALUES ('A1', 'finalize', 'committed', '', '2026-12-04T10:20:05.000000000Z')")
    db.execute("INSERT INTO messages VALUES ('m1', 7, 'lifecycle', ?, 'Attempt A1 finalized.', '2026-12-04T10:20:06.000000000Z')", (T1,))
    db.execute("INSERT INTO message_recipients VALUES ('m1', ?, '2026-12-04T10:20:08.000000000Z', '2026-12-04T10:20:09.000000000Z')", (C,))
    if second_offered:
        db.execute("INSERT INTO attempts VALUES ('A2', ?, 'running', 'working', '2026-12-04T10:21:00.000000000Z', '', '')", (T2,))
    db.commit()


def homes(d, second_offered):
    for role in ("coordinator", "worker"):
        os.makedirs(os.path.join(d, "homes", role))
    turns = {"coordinator": [{"id": "c1", "trigger": "message", "started_at": "2026-12-04T10:20:07.5Z",
                              "ended_at": "2026-12-04T10:20:10Z", "causes": [{"kind": "lifecycle", "row": "L10"}]}],
             "worker": []}
    if second_offered:
        turns["worker"].append({"id": "w1", "trigger": "message", "task": {"task_id": T2},
                                "started_at": "2026-12-04T10:21:02Z", "ended_at": "2026-12-04T10:21:04Z"})
    for role, rs in turns.items():
        with open(os.path.join(d, "homes", role, "turns.jsonl"), "w") as f:
            f.writelines(json.dumps(r) + "\n" for r in rs)
    with open(os.path.join(d, "homes", "coordinator", "sim-inputs.jsonl"), "w") as f:
        f.write(json.dumps({"at": "2026-12-04T10:20:07.9Z", "role": "coordinator", "prompt": "No open attempt.",
                            "inbox": {"messages": [{"id": "m1", "text": "Attempt A1 finalized."}]}}) + "\n")
    with open(os.path.join(d, "homes", "coordinator", "ROLES.md"), "w") as f:
        f.write("# Roles\n")
    with open(os.path.join(d, "ids.json"), "w") as f:
        json.dump({"worker": W, "coordinator": C,
                   "runner": [{"at": "2026-12-04T10:19:00.000000Z", "what": "the operator merged #3 (T1)"}]}, f)


class Record(unittest.TestCase):
    def run_record(self, second_offered):
        d = tempfile.mkdtemp()
        store(d, second_offered)
        homes(d, second_offered)
        return queuerecord.record(d, T1, T2), d

    def test_second_offered(self):
        out, d = self.run_record(True)
        self.assertEqual(out["first_delivery_confirmed"], "2026-12-04T10:20:00.000000000Z")
        self.assertEqual(out["second_offer"], "2026-12-04T10:21:00.000000000Z")
        self.assertEqual(out["second_first_worker_turn"], "2026-12-04T10:21:02.000000000Z")
        self.assertEqual(out["turns_between"], {"coordinator": 1, "worker": 1})
        whats = [e["what"] for e in out["timeline"]]
        # The window starts at the delivery: the runner's merge before it is not in it.
        self.assertFalse(any("merged" in w for w in whats), whats)
        self.assertTrue(any(w.startswith("message seq 7 (lifecycle, T1) to the coordinator") for w in whats), whats)
        # The stamps of different precision sort as the times do.
        at = [e["at"] for e in out["timeline"]]
        self.assertEqual(at, sorted(at))
        self.assertEqual(out["wake_after_delivery"]["at"], "2026-12-04T10:20:07.9Z")
        self.assertFalse(out["wake_after_delivery"]["t2_in_inbox"])
        with open(os.path.join(d, "record.md")) as f:
            md = f.read()
        self.assertIn("second offer: 2026-12-04T10:21:00.000000000Z", md)
        self.assertIn("--- the coordinator's prompt at that wake ---\nNo open attempt.", md)

    def test_second_never_offered(self):
        out, _ = self.run_record(False)
        self.assertEqual(out["second_offer"], "")
        self.assertEqual(out["second_first_worker_turn"], "")
        self.assertEqual(out["turns_between"], {"coordinator": 1, "worker": 0})

    def test_offer_verdict_by_the_stores_times(self):
        d = tempfile.mkdtemp()
        store(d, True)  # T1 delivered at 10:20:00, T2's attempt created at 10:21:00
        s = os.path.join(d, "store")
        start = queuerecord.delivered(s, T1)
        self.assertEqual(start, "2026-12-04T10:20:00.000000000Z")
        self.assertEqual(queuerecord.offer(s, T2, start, 60), "offered")
        self.assertEqual(queuerecord.offer(s, T2, start, 59), "offered late (60.000000000 s)")
        self.assertEqual(queuerecord.offer(s, T2, "2026-12-04T10:20:59.5Z", 1), "offered")
        # The comparison is in whole nanoseconds: one past the bound is late.
        self.assertEqual(queuerecord.offer(s, T2, "2026-12-03T10:21:00Z", 86400), "offered")
        self.assertEqual(queuerecord.offer(s, T2, "2026-12-03T10:20:59.999999999Z", 86400),
                         "offered late (86400.000000001 s)")
        self.assertEqual(queuerecord.delivered(s, T2), "")
        d2 = tempfile.mkdtemp()
        store(d2, False)
        self.assertEqual(queuerecord.offer(os.path.join(d2, "store"), T2, start, 600), "not offered")

    def test_created_reads_the_uuid7_time(self):
        # A task the hub made at 06:55:33.564 (a real ID of a run).
        self.assertEqual(queuerecord.created("01a23fd6-38bc-7000-838d-82917020835b"), "2026-12-04T06:55:33.564000000Z")

    def test_a_stopped_part_with_one_task_filed(self):
        d = tempfile.mkdtemp()
        store(d, False)
        homes(d, False)
        with open(os.path.join(d, "stopped.txt"), "w") as f:
            f.write("the operator could not file the second task")
        out = queuerecord.record(d, T1, "")
        self.assertEqual(out["stopped"], "the operator could not file the second task")
        self.assertFalse(out["wake_after_delivery"]["t2_in_prompt"])
        with open(os.path.join(d, "record.md")) as f:
            md = f.read()
        self.assertIn("T2 (not filed)", md)
        self.assertIn("the part stopped: the operator could not file the second task", md)

    def test_ts_pads_the_fraction(self):
        self.assertEqual(queuerecord.ts("2026-12-04T10:20:07Z"), "2026-12-04T10:20:07.000000000Z")
        self.assertEqual(queuerecord.ts("2026-12-04T10:20:07.5Z"), "2026-12-04T10:20:07.500000000Z")
        self.assertLess(queuerecord.ts("2026-12-04T10:20:07Z"), queuerecord.ts("2026-12-04T10:20:07.1Z"))


if __name__ == "__main__":
    unittest.main()

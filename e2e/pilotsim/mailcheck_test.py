"""python3 e2e/pilotsim/mailcheck_test.py"""
import contextlib
import copy
import io
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mailcheck  # noqa: E402

COORD = [
    {"event": "hook", "point": "SessionStart", "exit": 0},
    {"event": "sent", "session": "s1", "key": "m1", "exit": 0, "result": "sent hub:c1#1 from hub:coordinator.crew"},
    {"event": "received", "session": "s2", "point": "SessionStart", "message": "hub:c1#2", "from": "hub:worker.crew", "text": "Reply to hub:c1#1"},
]
WORKER = [
    {"event": "hook", "point": "SessionStart", "exit": 0},
    {"event": "received", "point": "SessionStart", "message": "hub:c1#1", "from": "hub:coordinator.crew",
     "reply_required": True, "text": "one"},
    {"event": "sent", "key": "reply-hub:c1#1", "exit": 0, "result": "sent hub:c1#2 from hub:worker.crew"},
]


class Reached(unittest.TestCase):
    def check(self, worker, coordinator):
        return mailcheck.reached(worker, coordinator, "m1", "one")

    def test_the_round_trip(self):
        self.assertEqual(self.check(WORKER, COORD), [])

    def test_each_part_left_out(self):
        for n in (1, 2):
            self.assertTrue(self.check(WORKER[:n] + WORKER[n + 1:], COORD), "worker line %d" % n)
            self.assertTrue(self.check(WORKER, COORD[:n] + COORD[n + 1:]), "coordinator line %d" % n)

    def test_each_part_changed(self):
        for who, n, change in ((0, 0, {"exit": 1}), (1, 0, {"exit": -1}), (0, 1, {"point": "Stop"}), (0, 1, {"text": "two"}),
                               (0, 1, {"from": "hub:x"}), (0, 1, {"reply_required": False}), (0, 2, {"exit": 1}),
                               (0, 2, {"result": ""}), (1, 1, {"exit": 1}), (1, 2, {"text": "else"}), (1, 2, {"from": "hub:x"})):
            both = copy.deepcopy([WORKER, COORD])
            both[who][n].update(change)
            self.assertTrue(self.check(*both), (who, n, change))

    def test_the_reply_is_in_a_later_turn(self):
        for n, session in ((2, "s1"), (2, ""), (1, ""), (1, "s2")):
            coordinator = copy.deepcopy(COORD)
            coordinator[n]["session"] = session
            self.assertTrue(self.check(WORKER, coordinator), (n, session))
        self.assertTrue(self.check(WORKER, [COORD[0], COORD[2], COORD[1]]), "the reply before the message")

    def test_a_messages_address(self):
        with tempfile.TemporaryDirectory() as d:
            files = []
            for name, events in (("to", WORKER), ("from", COORD)):
                files.append(os.path.join(d, name))
                with open(files[-1], "w", encoding="utf-8") as f:
                    f.writelines(json.dumps(e) + "\n" for e in events)
            out = io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(mailcheck.main(["address", files[1], "m1"]), 0)
                self.assertEqual(mailcheck.main(["sent", files[1], "m1"]), 0)
                self.assertEqual(mailcheck.main(["address", files[1], "m2"]), 1)
                self.assertEqual(mailcheck.main(["replied", *files, "m1"]), 0)
                self.assertEqual(mailcheck.main(["replied", *files, "m2"]), 1)
            self.assertEqual(out.getvalue(), "hub:c1#1\n")

    def test_a_failed_send_repeated_later(self):
        failed = {"event": "sent", "key": "m1", "exit": 1, "error": "no service"}
        self.assertEqual(self.check(WORKER, [failed] + COORD), [])
        self.assertIsNone(mailcheck.sent([failed], "m1"))


class Unread(unittest.TestCase):
    def test_unread(self):
        self.assertEqual(mailcheck.unread(WORKER + COORD), [])
        e = {"event": "unread", "point": "SessionStart", "bytes": 1252, "error": 'a line the client does not know: "x"',
             "output": "{}"}
        got = mailcheck.unread(WORKER + [e])
        self.assertEqual(len(got), 1)
        for part in ("SessionStart", "1252 bytes", 'does not know: "x"'):
            self.assertIn(part, got[0])


class Refused(unittest.TestCase):
    # The line the hub and the home's service gave in a run of the case.
    ERROR = ("send: error: the hub refused the call: no recipient can be reached, so nothing was stored: "
             "no name worker.crew is registered")

    def check(self, *events):
        return mailcheck.refused([{"event": "hook", "point": "SessionStart", "exit": 0}, *events], "m0", "worker.crew")

    def test_refused(self):
        no = {"event": "sent", "key": "m0", "exit": 1, "error": self.ERROR}
        self.assertEqual(self.check(no), [])
        self.assertEqual(self.check(no, no), [])

    def test_not_refused(self):
        no = {"event": "sent", "key": "m0", "exit": 1, "error": self.ERROR}
        self.assertTrue(self.check())
        self.assertTrue(self.check(dict(no, key="m1")))
        self.assertTrue(self.check(no, {"event": "sent", "key": "m0", "exit": 0, "result": "sent hub:c1#1 from hub:x"}))
        for error in ("send: error: aimem service unreachable", self.ERROR.replace("worker", "other"), ""):
            self.assertTrue(self.check(dict(no, error=error)), error)


if __name__ == "__main__":
    unittest.main()

"""outage_test.py: the checks of case F8 (cases.py f8_short, f8_long) on the launchers' logs.

    python3 e2e/pilotsim/outage_test.py
"""
import json
import os
import tempfile
import unittest

import cases

T = "time=2026-12-26T10:00:00.000Z level="
AWAY = "aimem team-session refresh failed: aimem: the handle was not verified: hub unreachable: EOF"
IN = T + 'INFO msg="in session" session=s1 team=t1 generation=%d'
TRY = T + 'INFO msg="the hub could not verify the new handle" try=%d reason="' + AWAY + '"'
OK = T + 'INFO msg="the hub verified the new handle" try=3'
START = T + 'INFO msg="turn started" turn=u1 trigger=x conversation=c1'
END = T + 'INFO msg="turn ended" turn=u1 outcome=finished cost_usd=0'
NOT_HELD = T + 'WARN msg="the team session is no longer held" error="the hub could not verify the new handle ' \
    'before the old one ended (tries: 6): ' + AWAY + '"'
STOPPED = T + 'ERROR msg=stopped error="' + AWAY + '"'


class F8(unittest.TestCase):
    def errors(self, check, role, case, log, turns=(), drops=2):
        with tempfile.TemporaryDirectory() as top:
            d = os.path.join(top, "snap")
            os.makedirs(os.path.join(d, "proxy"))

            def put(path, text):
                with open(os.path.join(top, path), "w", encoding="utf-8") as f:
                    f.write(text)
            put("mark-" + role, "2\n")
            put("serve-%s.log" % role, "\n".join([IN % 1, "old"] + log) + "\n")
            put("turn.txt", "c1\n")
            put("turns-worker.jsonl", "".join(json.dumps(t) + "\n" for t in turns))
            put("snap/proxy/aimem.jsonl", (json.dumps({"case": case, "outcome": "dropped_request"}) + "\n") * drops)
            errs = []
            check(d, None, None, None, lambda ok, what: ok or errs.append(what))
            return errs

    def short(self, log, outcome="finished", drops=2):
        return self.errors(cases.f8_short, "worker", "F8-short", log,
                           [{"id": "u1", "conversation": "c1", "outcome": outcome}], drops)

    def long(self, log):
        return self.errors(cases.f8_long, "indep", "F8-long", log)

    def test_short(self):
        good = [START, TRY % 1, TRY % 2, OK, END]
        self.assertEqual(self.short(good), [])
        for name, log in {
            "one failed try": [START, TRY % 1, OK, END],
            "never verified": [START, TRY % 1, TRY % 2, END],
            "the turn ended before the hub was back": [START, TRY % 1, END, TRY % 2, OK],
            "the turn started after the outage": [TRY % 1, TRY % 2, OK, START, END],
            "an error line": [START, TRY % 1, TRY % 2, STOPPED, OK, END],
            "another session": [START, TRY % 1, TRY % 2, OK, IN % 2, END],
            "today's launcher": [START, END, NOT_HELD, STOPPED, IN % 2],
        }.items():
            with self.subTest(name):
                self.assertTrue(self.short(log))
        self.assertTrue(self.short(good, outcome="stopped"))
        self.assertTrue(self.short(good, drops=0))

    def test_long(self):
        self.assertEqual(self.long([TRY % 1, TRY % 2, NOT_HELD, STOPPED, STOPPED, IN % 3]), [])
        for name, log in {
            "bridged": [TRY % 1, TRY % 2, OK],
            "not resumed": [TRY % 1, TRY % 2, NOT_HELD, STOPPED],
            "another session": [TRY % 1, TRY % 2, NOT_HELD, STOPPED, (IN % 3).replace("s1", "s2")],
            "the same generation": [TRY % 1, TRY % 2, NOT_HELD, STOPPED, IN % 1],
            "no further try": [TRY % 1, NOT_HELD, STOPPED, IN % 2],
            "no error at the exit": [TRY % 1, TRY % 2, NOT_HELD, IN % 2],
        }.items():
            with self.subTest(name):
                self.assertTrue(self.long(log))

    def test_said(self):
        with tempfile.TemporaryDirectory() as top:
            log = os.path.join(top, "log")
            with open(log, "w", encoding="utf-8") as f:
                f.write("a\nb\na\n")
            self.assertEqual(cases.main(["said", log, "0", "2", "a"]), 0)
            self.assertEqual(cases.main(["said", log, "1", "2", "a"]), 1)


if __name__ == "__main__":
    unittest.main()

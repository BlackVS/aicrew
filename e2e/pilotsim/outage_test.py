"""outage_test.py: the checks of case F8 (cases.py f8_short, f8_long) on the launchers' logs, and the end of
a run without one part's fault (faults.sh, case_f8), with stand-ins for the runner's helpers.

    python3 e2e/pilotsim/outage_test.py
"""
import json
import os
import shutil
import subprocess
import sys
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
LOST = T + 'WARN msg="the team session is no longer held" error="aimem could not be run"'
STOPPED = T + 'ERROR msg=stopped error="' + AWAY + '"'

OTHER = T + 'INFO msg="turn started" turn=u2 trigger=x conversation=c2'

# case_f8 as a run without the fault of SKIP meets it. Each member's log is
# LOGS/ROLE: its first two lines are there at the mark, the rest comes with
# the first pause, and each pause takes 200 seconds of the runner's clock.
SKIP_RUN = r"""
set -Eeuo pipefail
cd "$1"
SKIP=$2 SIM=. OUT=$3 CYC=$3 LOGS=$3 BROKEN=$4 DROPPED=$5 LATER=
python3() { "$PYTHON" "$@"; }
sleep() { SECONDS=$((SECONDS + 200)); LATER=1; }
ev() { :; }
step() { :; }
fail() { echo "FAILED: $*" >&3; exit 1; }
skipped() { echo "failed as expected: $1 at $2" >&3; exit 0; }
reach() { fail "the ordinary run's wait was reached"; }
case_start() { :; }
hold() { :; }
member() { :; }
member_scenario() { :; }
waitfor() { :; }
px() {
  [ "$*" = "aimem log" ] || { echo rule-1; return; }
  echo '{"case":"","outcome":"forwarded"}'
  [ -z "$DROPPED" ] || echo "{\"case\":\"$DROPPED\",\"outcome\":\"dropped_request\"}"
}
docker() { echo 192.0.2.1; }
dc() {
  case $1 in
  logs)
    if [ -n "$LATER" ]; then cat "$LOGS/${4#sim-}"; else head -n 2 "$LOGS/${4#sim-}"; fi
    [ "$4" != "$BROKEN" ] || [ -z "$LATER" ] ;;
  exec) case "$*" in *" cat "*) echo c1 ;; esac ;;
  esac
}
exec 3>&1
. ./faults.sh
case_f8
echo "the case went on" >&3
"""


@unittest.skipUnless(os.name == "posix" or os.environ.get("SIM_TEST_BASH"), "needs bash")
class LeftOut(unittest.TestCase):
    ENDED = {"worker": [TRY % 1, TRY % 2, OK], "indep": [TRY % 1, TRY % 2, NOT_HELD, STOPPED, IN % 3]}

    def run_without(self, part, own, other=None, broken=False, dropped=None):
        dropped = {"F8-short": "F8-long", "F8-long": "F8-short"}[part] if dropped is None else dropped
        role, second = ("worker", "indep") if part == "F8-short" else ("indep", "worker")
        with tempfile.TemporaryDirectory() as top:
            for name, log in ((role, own), (second, self.ENDED[second] if other is None else other)):
                with open(os.path.join(top, name), "w", encoding="utf-8", newline="\n") as f:
                    f.write("\n".join([IN % 1, TRY % 1] + log) + "\n")
            bash = os.environ.get("SIM_TEST_BASH") or shutil.which("bash")
            here = os.path.dirname(os.path.abspath(__file__))
            p = subprocess.run([bash, "-c", SKIP_RUN, "bash", here.replace("\\", "/"), part, top.replace("\\", "/"),
                                "sim-" + role if broken else "", dropped],
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8",
                               env=dict(os.environ, PYTHON=sys.executable.replace("\\", "/")))
            return p.returncode, p.stdout

    def test_both_parts(self):
        for part in ("F8-short", "F8-long"):
            with self.subTest(part + ": no failed verification"):
                code, out = self.run_without(part, [OTHER])
                self.assertEqual((code, out.strip()), (0, "failed as expected: %s at outage" % part))
            for name, log in {
                "one failed try": [OTHER, TRY % 1, OK],
                "the whole outage": [TRY % 1, TRY % 2, NOT_HELD, STOPPED],
                "a launcher that does not try again": [NOT_HELD],
            }.items():
                with self.subTest(part + ": " + name):
                    code, out = self.run_without(part, log)
                    self.assertEqual(code, 1, out)
                    self.assertIn("has a failed verification without the case's fault", out)
            with self.subTest(part + ": the reading of the log fails"):
                code, out = self.run_without(part, [OTHER], broken=True)
                self.assertEqual(code, 1, out)
                self.assertIn("'s log", out)
            with self.subTest(part + ": the other part's fault never shows"):
                code, out = self.run_without(part, [OTHER], other=[OTHER])
                self.assertEqual(code, 1, out)
                self.assertIn("the other part's fault did not show", out)
            unrelated = [LOST] if part == "F8-short" else self.ENDED["worker"]
            for dropped in ("", part):
                with self.subTest(part + ": the other part's event without its fault", dropped=dropped):
                    code, out = self.run_without(part, [OTHER], other=unrelated, dropped=dropped)
                    self.assertEqual(code, 1, out)
                    self.assertIn("so its event had another cause", out)

    def test_a_log_shorter_than_the_mark(self):
        with tempfile.TemporaryDirectory() as top:
            log, mark = os.path.join(top, "log"), os.path.join(top, "mark")
            with open(mark, "w") as f:
                f.write("2\n")
            for text, code in (("a\nb\n", 0), ("a\n", 1), ("", 1)):
                with open(log, "w") as f:
                    f.write(text)
                self.assertEqual(cases.main(["quiet", log, mark]), code, text)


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

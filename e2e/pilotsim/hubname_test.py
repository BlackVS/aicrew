"""Tests of hubname.py: python3 e2e/pilotsim/hubname_test.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import hubname  # noqa: E402

T = "sim-indep-1  | time=2026-12-21T10:00:00.000Z level=INFO "
OK = T + 'msg="the hub name is ensured" name=independent.crew address=hub:independent.crew created=true'
AGAIN = T + 'msg="the hub name is ensured" name=independent.crew address=hub:independent.crew created=false'


class Check(unittest.TestCase):
    def errs(self, text, label="independent", team="crew"):
        return hubname.check(text, label, team)[1]

    def test_ensured(self):
        self.assertEqual(self.errs(OK), [])
        self.assertEqual(self.errs(OK + "\n" + AGAIN), [])
        self.assertEqual(hubname.check(OK, "Independent", "Crew"), ("independent.crew", []))

    def test_quoted_values(self):
        line = T + 'msg="the hub name is ensured" name="independent.crew" address="hub:independent.crew" created=true'
        self.assertEqual(self.errs(line), [])

    def test_none(self):
        self.assertEqual(self.errs(""), ["no line says the hub name is ensured"])
        self.assertTrue(self.errs(T + 'msg="in session" session=s1'))

    def test_another_name(self):
        self.assertTrue(self.errs(OK.replace("independent.crew", "worker.crew")))
        self.assertTrue(self.errs(OK + "\n" + AGAIN.replace("name=independent.crew", "name=other.crew")))

    def test_address(self):
        self.assertTrue(self.errs(OK.replace("address=hub:independent.crew", "address=independent.crew")))
        self.assertTrue(self.errs(OK.replace(" address=hub:independent.crew", "")))

    def test_created(self):
        self.assertTrue(self.errs(OK.replace("created=true", "created=yes")))
        self.assertTrue(self.errs(OK.replace(" created=true", "")))

    def test_refusals(self):
        refused = T + 'msg="the hub name was not ensured" code=name_outcome_unknown'
        once = T + 'msg="the member goes on without a hub name" code=team_names_unsupported'
        self.assertEqual(self.errs(OK + "\n" + refused), [])
        self.assertTrue(self.errs(refused))
        self.assertTrue(self.errs(once))
        self.assertTrue(self.errs(OK + "\n" + once))

    def test_other_fields_named_alike(self):
        line = OK + ' surname=x'
        self.assertEqual(self.errs(line), [])


NOCRED = T + ('msg="the member goes on without a hub name" code=team_names_no_credential '
              'next_action="The operator moves the binding to one peer credential."')


class Refused(unittest.TestCase):
    def test_refused(self):
        self.assertEqual(hubname.refused(NOCRED), [])
        self.assertEqual(hubname.refused(T + 'msg="in session"\n' + NOCRED + "\n" + NOCRED), [])

    def test_none(self):
        self.assertEqual(hubname.refused(""), ["no line says the member goes on without a hub name"])
        self.assertTrue(hubname.refused(T + 'msg="the hub name was not ensured" code=team_names_no_credential'))

    def test_another_code(self):
        self.assertTrue(hubname.refused(NOCRED.replace("team_names_no_credential", "team_names_unsupported")))
        self.assertTrue(hubname.refused(NOCRED.replace("code=team_names_no_credential", "code=team_names_no_credential_x")))
        self.assertTrue(hubname.refused(NOCRED + "\n" + NOCRED.replace("no_credential", "unsupported")))

    def test_ensured(self):
        self.assertTrue(hubname.refused(NOCRED + "\n" + OK))

    def test_main(self):
        self.assertEqual(hubname.main(["-refused"]), 2)
        self.assertEqual(hubname.main(["-refused", "a", "b"]), 2)


if __name__ == "__main__":
    unittest.main()

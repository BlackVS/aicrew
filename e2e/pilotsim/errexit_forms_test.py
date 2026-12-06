"""Unit tests of errexit_forms.py, the check of the places in the simulation runner's scripts where
errexit does not see a failed command, and of its baseline (task 01a24057-effd).

    python3 e2e/pilotsim/errexit_forms_test.py

SHAPES is the check's table: each shape with one line it reports (and the forms it reports) and one
line it does not. The pull request's description carries the same table.
"""
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import errexit_forms as ef  # noqa: E402

# (shape, a line the check reports, its forms, a line it does not report)
SHAPES = [
    ("cond: a command in a condition", 'f || g', ["cond"], '[ -n "$x" ] || g'),
    ("cond: if, while and until", "if grep -q x f; then :; fi", ["cond"], "while read -r a; do :; done < f"),
    ("cond: a leading !", "! f", ["cond"], "if ! [ -f x ]; then :; fi"),
    ("cond: a pipeline before ||", "f | grep -q x || g", ["cond"], "f | grep -q x"),
    ("cond: every member of the pipeline", "f | read -r a || g", ["cond"], 'read -r a <<<"$x" || g'),
    ("cond: every command of a group or a subshell before || or &&", '{ v=$(f); g "$v"; } || fail x', ["cond"],
     "{ f; g; }"),
    ("cond: every command of if, a loop or case before || or &&", "for x in a b; do f; done || h", ["cond"],
     "for x in a b; do f; done"),
    ("arg: a substitution in an argument", 'echo "$(false)"', ["arg"], "x=$(false)"),
    ("arg: a backtick substitution", "echo `f`", ["arg"], r'echo "\`f\`"'),
    ("arg: a process substitution", "read -r a b < <(f) || g", ["arg", "cond"], 'read -r a b <<<"$x" || g'),
    ("arg: a process substitution in an assignment", "input=<(false)", ["arg"], "input=$(false)"),
    ("arg: a substitution in a for list", "for f in $(ls); do :; done", ["arg"], "for f in a b; do :; done"),
    ("arg: an unquoted here-document", "cat <<EOF\n$(false)\nEOF", ["arg"], "cat <<'EOF'\n$(false)\nEOF"),
    ("list: two substitutions in one command of assignments", "a=$(f) b=$(g)", ["list"], "a=1 b=$(g)"),
    ("list: local, export, declare or readonly", "local v=$(f)", ["list"], "local v; v=$(f)"),
    ("new: an assignment-shaped argument", "echo count=$(false)", ["arg"], "count=$(false)"),
    ("H1: a test with a substitution is reported", '[ -z "$(f)" ] || g', ["arg", "cond"], '[ -z "$x" ] || g'),
    ("H3: NAME=$( ) before && is reported", "v=$(f) && g", ["cond"], 'v=$(f) || fail "no v"'),
    ("H5: a name outside CANNOT_FAIL", 'echo "$(basename x)"', ["arg"], 'echo "$(date +%s)"'),
    ("H5: one command, not two over lines", 'echo "$(printf ok\nfalse)"', ["arg"], 'echo "$(printf ok)"'),
    ("H5: a pipeline of a listed name", 'echo "$(date | tr a b)"', ["arg"], 'cmd > "$(mhome w)/f"'),
]


def forms(src):
    return [f for _, fs, _ in ef.hits_text(src + "\n") for f in fs]


class Shapes(unittest.TestCase):
    def test_each_shape_reported_and_not(self):
        for shape, bad, want, good in SHAPES:
            with self.subTest(shape=shape):
                self.assertEqual(sorted(set(forms(bad))), sorted(want), bad)
                self.assertEqual(forms(good), [], good)

    def test_the_named_list(self):
        self.assertEqual(ef.CANNOT_FAIL, ("date", "dirname", "pwd", "printf", "mhome", "reservation_path"))
        for name in ef.CANNOT_FAIL:
            self.assertEqual(forms('echo "$(%s x)"' % name), [], name)
        for name in ("echo", "cat", "basename", "head"):
            self.assertEqual(forms('echo "$(%s x)"' % name), ["arg"], name)

    def test_inside_a_substitution(self):
        # A condition inside $( ) is a condition too, and a listed name inside a substitution is not reported.
        self.assertEqual(forms('g "$(f || true)"'), ["arg", "cond"])
        self.assertEqual(sorted(set(forms('ROOT=$(cd "$(dirname "$0")/.." && pwd)'))), ["cond"])

    def test_what_is_not_a_command(self):
        for src in ("case $x in\n  *) g ;;\nesac", 'f() { [ -z "$x" ]; }', "f &", "echo $((1 + 2))",
                    "# f || g", "echo 'f || g'", 'echo "f || g"'):
            with self.subTest(src=src):
                self.assertEqual(forms(src), [])

    def test_a_here_document_inside_a_substitution_or_a_continued_line(self):
        # The body follows the line that opened it; the places after it are still read.
        src = ("x=$(cat <<'EOF'\nit's unbalanced\nEOF\n)\nf || g\n"
               "h <<EOF ||\n$(false)\nEOF\n  g\nk || g\n")
        hits = ef.hits_text(src)
        self.assertEqual([(line, fs) for line, fs, _ in hits],
                         [(5, ["cond"]), (6, ["cond"]), (7, ["arg"]), (10, ["cond"])])

    def test_compound_commands(self):
        # (source, the reported lines and forms): every compound command that can stand where a command does.
        for src, want in [
            ("( f; { g; h; } ) || k", [(1, ["cond"])]),
            ("{\n  f\n  g\n} || h", [(2, ["cond"]), (3, ["cond"])]),
            ("{ f; g; } | h || k", [(1, ["cond"])]),
            ("f | { true; } || k", [(1, ["cond"])]),   # a compound command as a pipeline's member: f is conditioned
            ("! {\n  f\n  g\n}", [(2, ["cond"]), (3, ["cond"])]),
            ("if [ -n x ]; then\n  f\nfi || h", [(2, ["cond"])]),
            ("if [ -n x ]; then\n  f\nfi", []),
            ("while f; do\n  g\ndone", [(1, ["cond"])]),
            ("case $x in\n  a) f ;;\n  b|c) g ;;\nesac || h", [(2, ["cond"]), (3, ["cond"])]),
            ("case $x in\n  a) f ;;\nesac", []),
            ("fn() {\n  f\n}\nfn || h", [(4, ["cond"])]),
            ("{ f\n  done\n  g; } || k", [(1, ["cond"]), (3, ["cond"])]),  # a closer with no opener closes nothing
            ("case $x in\n  a)\n    f ;;\nesac || h", [(3, ["cond"])]),     # a pattern is not a command
            ("! (\n  f\n)\ng", [(2, ["cond"])]),                              # a ! before a subshell
            ("if {\n  for x in a; do\n    f\n  done\n  g\n}; then\n  h\nfi\nk",
             [(2, ["cond"]), (3, ["cond"]), (5, ["cond"])]),                 # a loop inside a condition
            ("if for x in a; do\n  f\ndone\n  g\nthen\n  h\nfi\nk", [(2, ["cond"]), (4, ["cond"])]),  # and after it
        ]:
            with self.subTest(src=src):
                self.assertEqual([(line, fs) for line, fs, _ in ef.hits_text(src + "\n")], want)

    def test_arithmetic_in_a_string_keeps_the_rest_of_the_file(self):
        hits = ef.hits_text('echo "$(($(date +%s) + 1))"\nf || g\n')
        self.assertEqual([(line, fs) for line, fs, _ in hits], [(2, ["cond"])])

    def test_a_line_the_check_cannot_read_is_reported(self):
        # A span that does not close inside its line is reported, and the lines after it are still read.
        orig = ef.closed
        ef.closed = lambda code: "BROKEN" not in code
        try:
            hits = ef.hits_text("echo BROKEN\nf || g\n")
        finally:
            ef.closed = orig
        self.assertEqual([(line, fs) for line, fs, _ in hits], [(1, ["unread"]), (2, ["cond"])])
        self.assertFalse(ef.closed("echo $(f"))
        self.assertTrue(ef.closed("echo $(f) <(g) $((1 + 2))"))

    def test_what_hides_no_line_after_it(self):
        # A here-string, an ANSI-C string with an escaped quote, a pipeline or a list continued on the next
        # line: the lines after them are still read.
        for src, want in [
            ('read -r state <<<"ready"\necho "$(false)"', [(2, ["arg"])]),
            ("echo $'it\\'s'\nf || g", [(2, ["cond"])]),
            ("f |\n  read -r a || g", [(1, ["cond"])]),
            ("f |\n\n  read -r a || g", [(1, ["cond"])]),
            ("f &&\n  read -r a || g", [(1, ["cond"])]),
        ]:
            with self.subTest(src=src):
                self.assertEqual([(line, fs) for line, fs, _ in ef.hits_text(src + "\n")], want)

    def test_a_here_document_opens_only_where_bash_opens_one(self):
        # << is a shift inside (( )), and the delimiter is the whole word, its quotes removed: the line
        # after each, whose only form is cond, is still read.
        for src in [
            "bits=$((1 << width))",
            "(( x = 1 << k ))",
            'echo "$((1 << k))"',
            "cat <<END-OF-DATA\nx\nEND-OF-DATA",
            "cat <<END.X\nx\nEND.X",
            'cat <<E"ND"\n$(x)\nEND',
            "x=$(cat <<END-X\na\nEND-X\n)",
            "f &&\n  cat <<END.X\na\nEND.X",
            "cat <<-END\n\tx\n\tEND",
            "cat <<END\n\tEND\n END\nEND \nEND",
        ]:
            with self.subTest(src=src):
                want = [(src.count("\n") + 2, ["cond"])]
                if src.startswith("f &&"):
                    want = [(1, ["cond"])] + want
                self.assertEqual([(line, fs) for line, fs, _ in ef.hits_text(src + "\nprobe || recover\n")],
                                 want)

    def test_a_delimiter_line_ends_the_body_only_as_bash_compares_it(self):
        # The line must equal the word; only <<- drops leading tabs. A body line with blanks around the
        # word is body text, and an opener's text in the body after it is no opener.
        src = "cat <<'A'\n A\ncat <<'B'\nA\nprobe || recover\ncat <<'B'\nB\n"
        self.assertEqual([(line, fs) for line, fs, _ in ef.hits_text(src)], [(5, ["cond"])])

    def test_an_opener_at_the_end_without_a_newline_is_unread(self):
        for src in ["cat <<END", "x=1\ncat <<END", "f || g\ncat <<'END'"]:
            with self.subTest(src=src):
                hits = dict((line, fs) for line, fs, _ in ef.hits_text(src))
                self.assertIn("unread", hits.get(src.count("\n") + 1, []))

    def test_a_span_that_never_ends_is_reported_where_it_starts(self):
        # A here-document without its delimiter, << without a word, or a quote, string or substitution
        # that never closes runs to the end: its first line is reported as unread, never passed.
        for src in ["cat <<END\nx", "cat <<", "echo 'x", 'echo "x', "echo $'x", "echo `x", "echo $(x",
                    "[[ $a << $b ]]"]:
            with self.subTest(src=src):
                hits = ef.hits_text("x=1\n" + src + "\nprobe || recover\n")
                self.assertIn("unread", dict((line, fs) for line, fs, _ in hits).get(2, []))

    def test_a_joined_line_counts_from_its_first_line(self):
        hits = ef.hits_text("x=1\nf ||\n  g\n")
        self.assertEqual([(line, fs) for line, fs, _ in hits], [(2, ["cond"])])


PROBE = "probe || recover"
# (stated limit, a sample with it, the line reported, a near miss): each sample ends with PROBE.
LIMITS = [
    (1, "f |# it's\n" + PROBE + "\n# don't", 1, "f & # it's\n" + PROBE),
    (1, "f &# it's\n" + PROBE, 1, "(f) # it's\n" + PROBE),
    (1, "(f)# it's\n" + PROBE, 1, 'echo "${#x}" $#\n' + PROBE),
    (1, "x=$(f)#x\n" + PROBE, 1, "x=$(f) #x\n" + PROBE),
    (2, "((cd x); y)\n" + PROBE, 1, "for ((i = 0; i < n; i += 2)); do :; done\n" + PROBE),
    (2, "v=$((cd x); y)\n" + PROBE, 1, "for (( i = 0; i < n; i++ )); do :; done\n" + PROBE),
    (2, "(( a + \\\nb ))\n" + PROBE, 1, "for ((;;)); do break; done\n" + PROBE),
    (2, 'echo "$((cd x); y)"\n' + PROBE, 1, "x=$((a + (b * 2)))\n" + PROBE),
    (2, "((cd x); y)\n" + PROBE, 1, "(( n > 0 )) && f\n" + PROBE),
    (2, "((cd x); y)\n" + PROBE, 1, "( (cd x); y)\n" + PROBE),
    (3, "cat <<EOF\na \\\nEOF\nx\nEOF\n" + PROBE, 2, "cat <<EOF\na \\\\\nEOF\n" + PROBE),
    (3, "cat <<-EOF\n\ta \\\\\\\n\tEOF\n" + PROBE, 2, "cat <<'EOF'\na \\\nEOF\n" + PROBE),
    (3, "cat <<EOF\na \\\nEOF\nx\nEOF\n" + PROBE, 2, 'cat <<"EOF"\na \\\nEOF\n' + PROBE),
    (3, "cat <<EOF\na \\\nEOF\nx\nEOF\n" + PROBE, 2, "cat <<\\EOF\na \\\nEOF\n" + PROBE),
]
# A single quote inside a double-quoted ${ } is not a stated limit: bash (5.2 and 5.3) pairs it, and so
# does the reader, over lines too; each keeps the PROBE line after it.
PAIRED = ["x=\"${y:-'a'}\"", "echo \"${u:-a\nb'c'}\"", "echo \"${y#'a'}\"", "echo \"${y/'a'/b}\""]


class StatedLimits(unittest.TestCase):
    def lint(self, script):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d, True)
        s, b = os.path.join(d, "s.sh"), os.path.join(d, "base.tsv")
        with open(s, "w", encoding="utf-8", newline="\n") as f:
            f.write(script + "\n")
        open(b, "w").close()
        err, sys.stderr = sys.stderr, tempfile.TemporaryFile("w+")
        try:
            code = ef.main(["--baseline", b, s])
            sys.stderr.seek(0)
            return code, s, sys.stderr.read()
        finally:
            sys.stderr.close()
            sys.stderr = err

    def test_each_limit_fails_the_lint_with_its_shape_and_line(self):
        for shape, bad, line, good in LIMITS:
            with self.subTest(sample=bad):
                self.assertEqual([(l, k) for l, k, _ in ef.limits_text(bad + "\n")], [(line, shape)])
                code, path, err = self.lint(bad)
                self.assertEqual(code, 1)
                self.assertIn("%s:%d: stated limit %d, %s" % (path, line, shape, ef.LIMITS[shape]), err)

    def test_a_near_miss_is_no_limit_and_keeps_the_probe(self):
        for _, _, _, good in LIMITS:
            with self.subTest(sample=good):
                self.assertEqual(ef.limits_text(good + "\n"), [])
                self.assertIn((["cond"], PROBE), [(f, t) for _, f, t in ef.hits_text(good + "\n")])

    def test_a_paired_quote_in_a_double_quoted_expansion_keeps_the_probe(self):
        for src in PAIRED:
            with self.subTest(sample=src):
                text = src + "\n" + PROBE + "\n"
                self.assertEqual(ef.limits_text(text), [])
                self.assertEqual([(f, t) for _, f, t in ef.hits_text(text)], [(["cond"], PROBE)])

    def test_the_runner_has_no_stated_limit(self):
        for rel in ef.RUNNER:
            self.assertEqual(ef.limits(os.path.join(ef.ROOT, rel)), [], rel)


class Baseline(unittest.TestCase):
    def lint(self, script, baseline):
        d = tempfile.mkdtemp()
        s, b = os.path.join(d, "s.sh"), os.path.join(d, "base.tsv")
        with open(s, "w", encoding="utf-8", newline="\n") as f:
            f.write(script)
        with open(b, "w", encoding="utf-8", newline="\n") as f:
            f.write(baseline.replace("FILE", s))
        devnull = open(os.devnull, "w")
        err, sys.stderr = sys.stderr, devnull
        try:
            return ef.main(["--baseline", b, s])
        finally:
            sys.stderr = err
            devnull.close()

    def test_held_places_pass(self):
        self.assertEqual(self.lint("f || g\nf || g\n", "H2\tFILE\tf || g\nH2\tFILE\tf || g\n"), 0)

    def test_a_new_place_fails(self):
        self.assertEqual(self.lint("f || g\nh || g\n", "H2\tFILE\tf || g\n"), 1)
        self.assertEqual(self.lint("f || g\nf || g\n", "H2\tFILE\tf || g\n"), 1)  # a second, same text

    def test_a_stale_entry_fails(self):
        self.assertEqual(self.lint("f || g\n", "H2\tFILE\tf || g\nH2\tFILE\th || g\n"), 1)

    def test_an_entry_without_a_pattern_fails(self):
        self.assertEqual(self.lint("f || g\n", "NEW\tFILE\tf || g\n"), 1)
        self.assertEqual(self.lint("f || g\n", "H9\tFILE\tf || g\n"), 1)

    def test_write_keeps_patterns_and_marks_new(self):
        d = tempfile.mkdtemp()
        s, b = os.path.join(d, "s.sh"), os.path.join(d, "base.tsv")
        with open(s, "w", encoding="utf-8", newline="\n") as f:
            f.write("f || g\nh || g\n")
        with open(b, "w", encoding="utf-8", newline="\n") as f:
            f.write("H7\t%s\tf || g\nH2\t%s\tgone || g\n" % (s, s))
        self.assertEqual(ef.main(["--write-baseline", b, s]), 0)
        with open(b, encoding="utf-8") as f:
            rows = [l.split("\t")[0] + " " + l.split("\t")[2] for l in f.read().splitlines() if not l.startswith("#")]
        self.assertEqual(rows, ["H7 f || g", "NEW h || g"])

    def test_the_repository_baseline_holds(self):
        devnull = open(os.devnull, "w")
        err, sys.stderr = sys.stderr, devnull
        try:
            self.assertEqual(ef.main(["--baseline", os.path.join(HERE, "errexit_baseline.tsv")]), 0)
        finally:
            sys.stderr = err
            devnull.close()


if __name__ == "__main__":
    unittest.main()

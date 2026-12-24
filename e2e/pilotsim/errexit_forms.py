"""errexit_forms.py: the places in a Bash script where errexit does not see a command's failure.

    python3 e2e/pilotsim/errexit_forms.py FILE...                     # print every reported place
    python3 e2e/pilotsim/errexit_forms.py --baseline BASE FILE...     # the lint: fail on a change
    python3 e2e/pilotsim/errexit_forms.py --write-baseline BASE FILE...  # regenerate BASE

The logical lines are read as one script and split into commands, inside command substitutions too, and four
forms are found:

  cond  a command run in a condition: before ||, && or a pipe that ends in one of them, after a leading !,
        or between if, elif, while or until and its then or do; and every command inside a compound command
        ({ }, ( ), if, for, while, until or case, over lines too) that stands in such a place
  arg   a command substitution whose status nobody reads: a backtick one, or any $( ) other than the whole
        right side of an assignment that is a command of its own (in an argument, an assignment-shaped
        argument such as `echo count=$(false)`, a string, a redirection, a [ test ], a for list or a case word)
  list  an assignment whose status is not the substitution's: two or more $( ) in one command of
        assignments, or local, export, declare or readonly NAME=...$( )
  unread  a line whose $( ), <( ) or (( )) does not close inside it: the line is reported, and the rest of
        the script is read without it; and a line where a quote, a $'...' string, a backtick or a
        here-document starts and never ends, or a << has no word: there the rest is not read

Three shapes are harmless by construction and are not reported:
  - a test in a condition (`[`, `[[`, test, true, false, :, read or (( ))) with no $( ) in that command;
  - an assignment with no $( ), and NAME=$( ) as a command of its own whose failure goes to `||`;
  - a substitution of one simple command named in CANNOT_FAIL.
Every other place is reported. A reported place that is harmless is written in the baseline with the pattern
that says why (PATTERNS); the lint fails on a reported place that the baseline does not hold, on a baseline
entry that no reported place matches, and on an entry whose pattern is not one of PATTERNS. Entries are keyed
by file and by the logical line's text with its spaces collapsed, not by line number.

A small tokenizer reads the script: single quotes are literal, double quotes are literal except their
$( ) and ${ }, comments and here-documents are skipped (a here-document opens where bash opens one, never
inside (( )), and ends at its whole delimiter word), continuation lines (a trailing backslash, ||, && or |)
are joined, and $(( )) and (( )) are arithmetic, not a command. A command run with & is not reported: its
status is read at its wait. Each reported place prints FILE:LINE: FORMS: the line, with LINE the first line of the
joined command line.

It is a heuristic reader, not a Bash parser. docs/E2E-PILOT-SIM.md ("Failed commands") names its known
limits, LIMITS here: shapes it reads otherwise than bash, so that it can lose later lines without a report.
A separate pass finds each of them (limits_text) and the lint fails on any, naming the shape and the line.
Where it cannot tell, it reports (an arithmetic span still open at its line's end, a # after |, & or ) even
inside quotes), and it changes no place's forms."""
import bisect
import os
import re
import sys


META = " \t\n;&|<>()"
UNREAD = "$( unread"    # the code of a line the check cannot read; closed() is false for it


def heredoc_word(src, i):
    """The word after the << at src[i], as bash reads it: up to an unquoted metacharacter, its quotes
    removed. Returns (delimiter, quoted, dash), quoted when any part of it is quoted and dash for <<-, or
    None without a word."""
    dash = src.startswith("<<-", i)
    i += 3 if dash else 2
    while i < len(src) and src[i] in " \t":
        i += 1
    tag, quoted = [], False
    while i < len(src) and src[i] not in META:
        ch = src[i]
        if ch == "\\" and i + 1 < len(src):
            tag.append(src[i + 1])
            quoted = True
            i += 2
        elif ch in "'\"":
            j = src.find(ch, i + 1)
            if j < 0:
                return None
            tag.append(src[i + 1:j])
            quoted = True
            i = j + 1
        else:
            tag.append(ch)
            i += 1
    return ("".join(tag), quoted, dash) if tag else None


def scan_text(src, limits=None):
    """The logical lines: (line, code, text, substitutions, backticks). With a list in limits, each place
    of stated limit 2 or 3 (LIMITS) that the reader meets is added to it as (line, shape, text): an
    arithmetic span it opens that does not close on its line, and a here-document body line that ends in
    a backslash under an unquoted delimiter."""
    out = []        # (line, forms, text) per logical line
    i, n, line = 0, len(src), 1
    stack = []      # contexts: "'" '"' "$'" "$(" "${" "`" "((" "("
    cur, code, subs, start, ticks = [], [], 0, 1, False
    heredocs = []   # (delimiter, quoted, dash, the opener's logical line)
    bad = set()     # logical lines the check cannot read: a span that never ends starts there

    def limit2(k):
        if limits is not None and arithmetic_unclosed(src, k):
            b = src.rfind("\n", 0, k) + 1
            e = src.find("\n", k)
            limits.append((line, 2, src[b:e if e >= 0 else n].strip()))

    def flush():
        nonlocal cur, code, subs, start, ticks
        text = "".join(cur).strip()
        c = "".join(code)
        if text and not text.startswith("#"):
            out.append((start, c, text, subs, ticks))
        cur, code, subs, ticks = [], [], 0, False
        start = line + 1

    while i < n:
        ch = src[i]
        top = stack[-1] if stack else ""
        if top == "'":
            cur.append(ch)
            code.append(" ")
            if ch == "'":
                stack.pop()
            if ch == "\n":
                line += 1
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            if src[i + 1] == "\n" and top != "'":  # a continuation: join
                cur.append(" ")
                code.append(" ")
                line += 1
                i += 2
                continue
            cur.append(src[i:i + 2])
            code.append("  ")
            i += 2
            continue
        if top == "$'":  # an ANSI-C string: a backslash escapes, above all a quote
            cur.append(ch)
            code.append(" ")
            if ch == "'":
                stack.pop()
            if ch == "\n":
                line += 1
            i += 1
            continue
        if top == "`":  # a backtick substitution: read as one opaque command
            cur.append(ch)
            code.append(" ")
            if ch == "`":
                stack.pop()
            if ch == "\n":
                line += 1
            i += 1
            continue
        if top == '"':
            if ch == '"':
                stack.pop()
            elif src.startswith("$((", i):     # arithmetic: its parentheses are code, its $( ) commands
                limit2(i + 1)
                stack.append("((")
                cur.append("$((")
                code.append("$((")
                i += 3
                continue
            elif src.startswith("$(", i):
                stack.append("$(")
                subs += 1
                cur.append("$(")
                code.append("$(")
                i += 2
                continue
            elif src.startswith("${", i):
                stack.append("${")
            elif ch == "`":
                stack.append("`")
                ticks = True
            if ch == "\n":
                line += 1
            cur.append(ch)
            code.append(" " if ch not in "\n" else " ")
            i += 1
            continue
        # code context: top level, $( ) or ${ }
        if ch == "#" and (i == 0 or src[i - 1] in " \t\n;(") and top != "${":
            j = src.find("\n", i)
            j = n if j < 0 else j
            i = j
            continue
        if src.startswith("$'", i):
            stack.append("$'")
            cur.append("$'")
            code.append("  ")
            i += 2
            continue
        if ch == "'":
            stack.append("'")
        elif ch == '"':
            stack.append('"')
        elif ch == "`":
            stack.append("`")
            ticks = True
        elif src.startswith("$((", i):
            limit2(i + 1)
            stack.append("((")
            cur.append("$((")
            code.append("$((")
            i += 3
            continue
        elif src.startswith("$(", i):
            stack.append("$(")
            subs += 1
            cur.append("$(")
            code.append("$(")
            i += 2
            continue
        elif src.startswith("${", i):
            stack.append("${")
        elif src.startswith("((", i) and top in ("", "$("):    # an arithmetic command: << there is a shift
            limit2(i)
            stack.append("((")
            cur.append("((")
            code.append("((")
            i += 2
            continue
        elif ch == "(" and top in ("((", "("):
            stack.append("(")
        elif ch == ")" and top in ("$(", "("):
            stack.pop()
        elif src.startswith("))", i) and top == "((":
            stack.pop()
            cur.append("))")
            code.append("))")
            i += 2
            continue
        elif ch == "}" and top == "${":
            stack.pop()
        elif src.startswith("<<<", i):     # a here-string: one operator, never a here-document's start
            cur.append("<<<")
            code.append("<<<")
            i += 3
            continue
        elif src.startswith("<<", i) and top in ("", "$("):     # never inside (( )): there << is a shift
            word = heredoc_word(src, i)
            if word:
                heredocs.append(word + (start,))
            else:
                bad.add(start)      # no word bash would read: reported, never guessed
        if ch == "\n":
            ends = not stack and not "".join(code).rstrip().endswith(("||", "&&", "|"))
            if ends:
                flush()
            else:
                cur.append(ch)
                code.append(ch)
            line += 1
            i += 1
            # Each here-document's body starts after the line that opened it, also inside $( ) or a
            # continued command line, and is skipped.
            for tag, quoted, dash, opener in heredocs:
                while i < n:
                    j = src.find("\n", i)
                    j = n if j < 0 else j
                    body, i = src[i:j], j + 1
                    line += 1
                    if (body.lstrip("\t") if dash else body) == tag:    # as bash compares it
                        break
                    if limits is not None and not quoted and odd_backslashes(body):
                        limits.append((line - 1, 3, body.strip()))
                    if not quoted and re.search(r"\$\((?!\()|`", body):  # it runs when the body is read
                        out.append((line - 1, 'echo "$(here-document)"', body.strip(), 1, False))
                else:
                    bad.add(opener)     # the body runs to the end: the opener is reported, never a pass
            heredocs = []
            if ends:
                start = line
            continue
        cur.append(ch)
        code.append(ch)
        i += 1
    if stack:
        bad.add(start)          # a quote, string or substitution that never ends runs to the end
    for *_, opener in heredocs:
        bad.add(opener)         # an opener on the last line, with no newline after it: no body ever
    flush()
    out = [(s, UNREAD, *rest[1:]) if s in bad else (s, *rest) for s, *rest in out]
    return sorted(out, key=lambda o: o[0])


def odd_backslashes(body):
    """Whether the line ends in an odd number of backslashes: bash joins it with the next one."""
    return (len(body) - len(body.rstrip("\\"))) % 2 == 1


# The stated limits (docs/E2E-PILOT-SIM.md, "Failed commands"): shapes the reader reads otherwise than
# bash. A single quote inside a double-quoted ${ } is not one: the reader pairs it, as bash does.
LIMITS = {
    1: "a # directly after |, & or ) (bash starts a comment there, the check does not)",
    2: "a (( that does not close as arithmetic on its line (bash can read it as nested subshells)",
    3: "a line ending in an odd number of trailing backslashes in a here-document with an unquoted delimiter "
       "(bash joins it before it compares the delimiter, the check does not)",
}
SHAPE1 = re.compile(r"[|&)]#")


def arithmetic_unclosed(src, i):
    """Whether the (( at src[i], which the reader opens as arithmetic, does not close as arithmetic on its
    line: its parentheses must come back to the (( only at a )) before the line's end."""
    end = src.find("\n", i)
    end = len(src) if end < 0 else end
    depth, j = 2, i + 2
    while j < end:
        if src[j] == "(":
            depth += 1
        elif src[j] == ")":
            depth -= 1
            if depth == 1:
                return src[j + 1:j + 2] != ")"     # closed by one ): two subshells to bash
        j += 1
    return True                                     # still open at the line's end: not sure, so reported


def limits_text(src):
    """The stated limits in the script: (line, shape, text), shape a key of LIMITS. Shape 1 is read on the
    raw lines, quotes, comments and here-document bodies included; shapes 2 and 3 where the reader opens an
    arithmetic span or a here-document."""
    found = []
    scan_text(src, found)
    for n, raw in enumerate(src.split("\n"), 1):
        if SHAPE1.search(raw):
            found.append((n, 1, raw.strip()))
    return sorted(set(found))


def limits(path):
    with open(path, encoding="utf-8") as f:
        return limits_text(f.read())


def scan(path):
    with open(path, encoding="utf-8") as f:
        return scan_text(f.read())


CANNOT_FAIL = ("date", "dirname", "pwd", "printf", "mhome", "reservation_path")
TESTS = ("[", "[[", "test", "true", "false", ":", "read")
PATTERNS = {
    "H2": "a checked branch or a predicate: the failure goes to the handler after || (fail, exit, return, a "
          "status kept, or a deliberate || true), to the other branch of if, while, until or !, or is the "
          "predicate's false answer; the condition is one command, a wrapper of one command, or a function "
          "whose every step is checked",
    "H4": "diagnostics written after the verdict is fixed (collect, fail, finish, the watchdog): a failure "
          "loses a log, not a verdict",
    "H6": "text only: a message's words, a value a constant's words make, or a deliberate fallback value",
    "H7": "a comparison or an input that fails safe: an empty result does not match the expected value, or "
          "makes the command it feeds fail, so the run fails instead of passing",
}
KEYWORDS_COND = ("if", "elif", "while", "until")
KEYWORDS_BODY = ("then", "do", "else")
KEYWORDS_SKIP = ("fi", "done", "esac", "{", "}", "in")
ASSIGN = re.compile(r"^[A-Za-z_]\w*(\[[^]]*\])?\+?=")
DECL = ("local", "export", "declare", "readonly", "typeset")


def close_of(code, i):
    """The index after the ) that closes the ( at code[i]."""
    depth = 0
    while i < len(code):
        if code[i] == "(":
            depth += 1
        elif code[i] == ")":
            depth -= 1
            if depth == 0:
                return i + 1
        i += 1
    return len(code) + 1        # not closed: past the end, which closed() tells apart


def closed(code):
    """Whether every $( ), <( ), >( ) and (( )) of the code closes inside it."""
    i = 0
    while True:
        i = code.find("(", i)
        if i < 0:
            return True
        if (code.startswith("$(", i - 1) or code.startswith("((", i) or code.startswith("<(", i - 1) or
                code.startswith(">(", i - 1)):
            e = close_of(code, i)
            if e > len(code):
                return False
            i = e
        else:
            i += 1


def continued(code, i):
    """Whether the newline at code[i] continues a pipeline: a | before it, past blanks only. (After || or
    && the next command is conditioned by the operator itself.)"""
    j = i - 1
    while j >= 0 and code[j] in " \t\n":
        j -= 1
    return j >= 0 and code[j] == "|"


def tokens(code):
    """The code's top-level parts: ("text", s, e) spans and ("op", op) separators; a newline is an op."""
    out, i, n, start = [], 0, len(code), 0

    def cut(e):
        if code[start:e].strip():
            out.append(("text", start, e))

    while i < n:
        ch = code[i]
        if ch == "(" and (code.startswith("$(", i - 1) or code.startswith("((", i) or code.startswith("<(", i - 1) or
                          code.startswith(">(", i - 1) or code.startswith("()", i)):
            i = close_of(code, i)
            continue
        two = code[i:i + 2]
        if two in ("||", "&&", ";;"):
            cut(i)
            out.append(("op", two))
            i += 2
            start = i
            continue
        if ch == "&" and (code[i - 1:i] in (">", "<") or code[i + 1:i + 2] == ">"):
            i += 1
            continue
        if ch == "\n" and continued(code, i):
            i += 1                  # a pipeline continued on the next line
            continue
        if ch in "|;&()\n":
            cut(i)
            out.append(("op", ch))
            i += 1
            start = i
            continue
        i += 1
    cut(n)
    return out


OPENERS = {"if": "fi", "while": "done", "until": "done", "for": "done", "case": "esac", "{": "}", "(": ")"}
CLOSERS = ("fi", "done", "esac", "}")


def commands(code):
    """Each command of the code as [text, conditioned, the operator after it, its offset in code].

    A command is conditioned when errexit ignores its failure: it runs before || or &&, after a leading !,
    in the condition of if, elif, while or until, or anywhere inside a compound command (a { } group, a
    ( ) subshell, if, a loop or case) that itself stands in such a place; pipelines' members included."""
    parts, cmds, in_cond = tokens(code), [], False
    pipe, pipe_cond, closed = [], False, []
    groups = []         # open compound commands: [closing word, first command, negated, the outer state]
    bang = False        # a ! alone before a ( subshell
    pattern = False     # reading a case arm's pattern, up to its )

    def end_pipeline(op):
        nonlocal pipe, pipe_cond, closed
        cond = pipe_cond or op in ("||", "&&")
        for k in pipe:
            cmds[k][1] = cond
        for s, e in closed:     # a compound command closed in this pipeline: all of it, as its members
            if cond:
                for k in range(s, e):
                    cmds[k][1] = True
        if pipe:
            cmds[pipe[-1]][2] = op
        pipe, pipe_cond, closed = [], False, []

    def open_group(closer, negated):
        # The compound command is one member of the pipeline it stands in: that pipeline waits for it.
        nonlocal pipe, pipe_cond, closed
        if not pipe and in_cond:
            pipe_cond = True
        groups.append([closer, len(cmds), negated, (pipe, pipe_cond, closed, in_cond)])
        pipe, pipe_cond, closed = [], False, []

    def close(word):
        nonlocal pipe, pipe_cond, closed, in_cond
        if all(g[0] != word for g in groups):
            return                      # a closer with no opener: leave the open ones as they are
        while groups:
            closer, s, neg, outer = groups.pop()
            if closer == word:
                end_pipeline("")
                pipe, pipe_cond, closed, in_cond = outer
                closed.append((s, len(cmds)))
                if neg:
                    for k in range(s, len(cmds)):
                        cmds[k][1] = True
                return

    for part in parts:
        if part[0] == "op":
            op = part[1]
            if pattern:
                if op == ")":
                    pattern = False
                continue
            if op == "(":
                open_group(")", bang)
                bang = False
                continue
            bang = False
            if op == ")":
                close(")")
                continue
            if op != "|":
                end_pipeline(op)
            if op == ";;" and groups and groups[-1][0] == "esac":
                pattern = True
            continue
        text = code[part[1]:part[2]].strip()
        if pattern:
            if not re.match(r"^esac(\s|$)", text):
                continue                # a case pattern, not a command
            pattern = False
        negated, bang = bang, False
        while text:
            m = re.match(r"^(\S+)(\s+|$)", text)
            word = m.group(1)
            if word in ("if", "while", "until"):
                open_group(OPENERS[word], negated)
                in_cond = True
            elif word == "elif":
                in_cond = True
            elif word in KEYWORDS_BODY:
                in_cond = False
            elif word == "{":
                open_group("}", negated)
            elif word in CLOSERS:
                close(word)
            elif word == "!":
                negated = True
            elif word not in KEYWORDS_SKIP and not re.match(r"^[A-Za-z_][\w-]*\(\)$", word):
                break
            text = text[m.end():]
        if not text:
            bang = negated and word == "!"
            continue
        if word in ("for", "case"):
            cmds.append([text, False, "", part[1]])   # a for list or a case word: only its substitutions
            open_group(OPENERS[word], negated)
            pattern = word == "case"
            continue
        if negated or (not pipe and in_cond):
            pipe_cond = True
        cmds.append([text, False, "", part[1]])
        pipe.append(len(cmds) - 1)
    end_pipeline("")
    return cmds


def substitutions(text):
    """The top-level $( ), <( ) and >( ) of a command: (start, end, inner text)."""
    out, i = [], 0
    while True:
        m = re.compile(r"\$\(|(?<![<>])[<>]\(").search(text, i)
        if not m:
            return out
        j = m.start()
        e = close_of(text, j + 1)
        if text.startswith("$((", j):   # arithmetic: only the $( ) inside it are commands
            i = j + 3
            continue
        out.append((j, e, text[j + 2:e - 1]))
        i = e


def words(text):
    """The command's words, a $( ) counted as part of the word it stands in."""
    masked, i = [], 0
    for s, e, _ in substitutions(text):
        masked.append(text[i:s] + "$" + "x" * (e - s - 1))
        i = e
    return ("".join(masked) + text[i:]).split()


def cannot_fail(inner):
    inner = inner.strip()
    if "$(" in inner or re.search(r"[|;&<>`\n]", inner):    # one simple command: no separator
        return False
    w = words(inner)
    return bool(w) and w[0] in CANNOT_FAIL


def forms_of(code):
    return forms_of_commands(commands(code))


def forms_of_commands(cmds):
    forms = set()
    for text, cond, after, _ in cmds:
        subs = substitutions(text)
        w = words(text)
        first = w[0] if w else ""
        if first in DECL:
            if subs:
                forms.add("list")       # the status is the builtin's, never the substitution's
        elif w and all(ASSIGN.match(x) for x in w):
            # A command of assignments returns its last substitution's status: any other is unseen.
            if any(not cannot_fail(x[2]) for x in subs[:-1]):
                forms.add("list")
            if cond and after != "||" and any(not cannot_fail(x[2]) for x in subs):
                forms.add("cond")
            if any(text[s] in "<>" and not cannot_fail(x) for s, _, x in subs):
                forms.add("arg")        # a process substitution: the assignment holds its file name, not its status
        else:
            if cond and (subs or not (first in TESTS or first.startswith("(("))):
                forms.add("cond")
            if any(not cannot_fail(x[2]) for x in subs):
                forms.add("arg")
        for _, _, inner in subs:
            forms |= forms_of(inner)
    return forms


HEREDOC = 'echo "$(here-document)"'


def hits_text(src):
    """The reported places: (line, forms, text). The logical lines are read as one script, so a compound
    command that spans lines is seen whole; a here-document's body is read on its own."""
    lines = scan_text(src)
    # A line whose spans do not close is not joined: read with the rest, it would hide every later line.
    unread = {start for start, code, _, _, _ in lines if not closed(code)}
    script = [(start, code) for start, code, _, _, _ in lines if code != HEREDOC and start not in unread]
    joined, offsets = "", []
    for _, code in script:
        offsets.append(len(joined))
        joined += code + "\n"
    per = {start: [] for start, _ in script}
    for cmd in commands(joined):
        per[script[bisect.bisect_right(offsets, cmd[3]) - 1][0]].append(cmd)
    out = []
    for start, code, text, _, ticks in lines:
        if start in unread:
            forms = {"unread"}          # the check cannot read this line: a reported place, never a pass
        else:
            forms = forms_of(code) if code == HEREDOC else forms_of_commands(per[start])
        if ticks:
            forms.add("arg")            # a backtick substitution's status is never read
        if forms:
            out.append((start, sorted(forms), re.sub(r"\s+", " ", text)))
    return out


def hits(path):
    with open(path, encoding="utf-8") as f:
        return hits_text(f.read())


def read_baseline(path):
    entries, bad = [], []
    with open(path, encoding="utf-8") as f:
        for n, raw in enumerate(f, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) != 3 or parts[0] not in PATTERNS:
                bad.append("%s:%d: not PATTERN<TAB>FILE<TAB>TEXT with a pattern of %s" % (path, n, ", ".join(PATTERNS)))
                continue
            entries.append(tuple(parts))
    return entries, bad


# The simulation runner's scripts, which the lint reads when no FILE is given (repository-relative).
RUNNER = ("scripts/pilot-sim.sh", "e2e/pilotsim/cases.sh", "e2e/pilotsim/mail.sh", "e2e/pilotsim/faults.sh", "e2e/pilotsim/queue.sh",
          "e2e/pilotsim/restart.sh", "e2e/pilotsim/restart_test.sh")
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
HEADER = ("# The places errexit_forms.py reports in the simulation runner's scripts that are harmless, one per line:\n"
          "# PATTERN, FILE and the line's text with its spaces collapsed, separated by tabs. PATTERNS in\n"
          "# errexit_forms.py and docs/E2E-PILOT-SIM.md (\"Failed commands\") give each pattern's reason.\n"
          "# Regenerate it with: python3 e2e/pilotsim/errexit_forms.py --write-baseline e2e/pilotsim/errexit_baseline.tsv\n"
          "# A place it did not hold comes in as NEW, which the lint refuses until a pattern replaces it.\n")


def main(argv):
    mode, base = "print", None
    if argv[:1] in (["--baseline"], ["--write-baseline"]):
        if len(argv) < 2:
            print("usage: errexit_forms.py [--baseline BASE | --write-baseline BASE] [FILE...]", file=sys.stderr)
            return 2
        mode, base, argv = argv[0][2:], argv[1], argv[2:]
    files = [(p, p) for p in argv] or [(os.path.join(ROOT, p), p) for p in RUNNER]
    found = [(name, line, forms, text) for path, name in files for line, forms, text in hits(path)]
    stated = ["%s:%d: stated limit %d, %s: %s" % (name, line, shape, LIMITS[shape], text)
              for path, name in files for line, shape, text in limits(path)]
    if mode == "print":
        for name, line, forms, text in found:
            print("%s:%d: %s: %s" % (name, line, ",".join(forms), text))
        for msg in stated:
            print(msg)
        return 1 if stated else 0
    entries, bad = read_baseline(base) if os.path.exists(base) else ([], [])
    if mode == "write-baseline":
        tags = {}
        for tag, name, text in entries:
            tags.setdefault((name, text), []).append(tag)
        with open(base, "w", encoding="utf-8", newline="\n") as f:
            f.write(HEADER)
            for name, line, forms, text in found:
                have = tags.get((name, text))
                f.write("%s\t%s\t%s\n" % (have.pop(0) if have else "NEW", name, text))
        for msg in stated:
            print(msg, file=sys.stderr)
        return 1 if stated else 0
    left = {}
    for tag, name, text in entries:
        left.setdefault((name, text), []).append(tag)
    fail = list(bad) + stated
    for name, line, forms, text in found:
        if left.get((name, text)):
            left[(name, text)].pop()
        else:
            fail.append("%s:%d: %s: a place errexit does not see, not in %s: %s" % (name, line, ",".join(forms), base, text))
    for (name, text), tags in sorted(left.items()):
        for _ in tags:
            fail.append("%s: an entry that no reported place of %s matches any more: %s" % (base, name, text))
    for msg in fail:
        print(msg, file=sys.stderr)
    return 1 if fail else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

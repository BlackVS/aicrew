"""errexit_forms.py FILE...: every place in a Bash script where errexit does not see a command's failure,
in three forms. It is a search, and it reports a superset: each hit is then changed or stated as harmless.

  cond  a command run in a condition: if, elif, while, until, ||, && or a leading !
  arg   a command substitution whose status nobody reads: any $( ) other than the whole right side of a
        lone NAME=$( ) assignment (in an argument, in a string, in a redirection, in a [ test ])
  list  an assignment whose status is not the substitution's: two or more NAME=$( ) on one line, or
        local, export, declare or readonly NAME=...$( )

A small tokenizer reads the script: single quotes are literal, double quotes are literal except their
$( ) and ${ }, comments and here-documents are skipped, continuation lines (a trailing backslash, ||, && or |) are
joined, and $(( )) is arithmetic, not a command. Each hit prints
FILE:LINE: FORMS: the line, with LINE the first line of the joined command line."""
import re
import sys


def scan(path):
    src = open(path, encoding="utf-8").read()
    out = []        # (line, forms, text) per logical line
    i, n, line = 0, len(src), 1
    stack = []      # contexts: "'" '"' "$(" "${"
    cur, code, subs, start, depth0_subs = [], [], 0, 1, []
    heredocs = []

    def flush():
        nonlocal cur, code, subs, start, depth0_subs
        text = "".join(cur).strip()
        c = "".join(code)
        if text and not text.startswith("#"):
            out.append((start, c, text, subs, depth0_subs))
        cur, code, subs, depth0_subs = [], [], 0, []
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
        if top == '"':
            if ch == '"':
                stack.pop()
            elif src.startswith("$(", i):
                stack.append("$(")
                subs += 1
                cur.append("$(")
                code.append("$(")
                i += 2
                continue
            elif src.startswith("${", i):
                stack.append("${")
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
        if ch == "'":
            stack.append("'")
        elif ch == '"':
            stack.append('"')
        elif src.startswith("$(", i) and not src.startswith("$((", i):
            stack.append("$(")
            subs += 1
            if not stack[:-1]:
                depth0_subs.append(len(code))
            cur.append("$(")
            code.append("$(")
            i += 2
            continue
        elif src.startswith("${", i):
            stack.append("${")
        elif ch == ")" and top == "$(":
            stack.pop()
        elif ch == "}" and top == "${":
            stack.pop()
        elif src.startswith("<<", i) and not src.startswith("<<<", i):
            m = re.match(r"<<-?\s*(['\"]?)([A-Za-z_]\w*)\1", src[i:])
            if m:
                heredocs.append(m.group(2))
        if ch == "\n":
            if not stack and not "".join(code).rstrip().endswith(("||", "&&", "|")):
                flush()
                line += 1
                i += 1
                for tag in heredocs:  # skip each here-document's body
                    while i < n:
                        j = src.find("\n", i)
                        j = n if j < 0 else j
                        body, i = src[i:j], j + 1
                        line += 1
                        if body.strip() == tag:
                            break
                heredocs = []
                start = line
                continue
            line += 1
        cur.append(ch)
        code.append(ch)
        i += 1
    flush()
    return out


ONE = re.compile(r"^\s*[A-Za-z_]\w*=\$\(.*\)\s*$")
COND = re.compile(r"(^|[\s;(&|])(if|elif|while|until)\s|\|\||&&|(^|[;{(&|]\s*)!\s")
NAMEASSIGN = re.compile(r"(?:^|\s)[A-Za-z_]\w*=\$\(")
DECL = re.compile(r"^\s*(local|export|declare|readonly)\b[^;]*=[^;\s]*\$\((?!\()")

for path in sys.argv[1:]:
    for start, code, text, subs, top in scan(path):
        forms = []
        if COND.search(code):
            forms.append("cond")
        if subs and not (subs == 1 and ONE.match(code)) and not (len(NAMEASSIGN.findall(code)) == subs and
                                                              not COND.search(code) and not DECL.match(code)):
            forms.append("arg")
        if len(NAMEASSIGN.findall(code)) >= 2 or DECL.match(code):
            forms.append("list")
        if forms:
            print("%s:%d: %s: %s" % (path, start, ",".join(forms), re.sub(r"\s+", " ", text)[:160]))

"""hubname.py LOG LABEL TEAM: the member's launcher log shows the hub name its
launcher ensured after its entry and resumes (aicrew task R4, criterion 6).

LOG is the member container's log (docker compose logs), where the launcher's
text log lines stand. Every line "the hub name is ensured" must name the name
aimem registers for the membership, LABEL.TEAM lowercased (aimem's
HubEnsureTeam), with the address hub:NAME; there must be at least one. A line
"the member goes on without a hub name" fails the check too: the
simulation's hub carries team.names. A refusal that a later ensure retries
("the hub name was not ensured") does not: the fault cases cut the hub
between ensures. Prints the name on success; exit 1 with the reasons
otherwise, 2 on a usage error."""
import re
import sys

ENSURED = 'msg="the hub name is ensured"'
WITHOUT = 'msg="the member goes on without a hub name"'
FIELD = re.compile(r'(?:^|\s)(name|address|created)=("(?:[^"\\]|\\.)*"|\S+)')


def fields(line):
    out = {}
    for k, v in FIELD.findall(line.split(ENSURED, 1)[1]):
        out[k] = v[1:-1] if v.startswith('"') else v
    return out


def check(text, label, team):
    want = (label + "." + team).lower()
    errs, seen = [], 0
    for line in text.splitlines():
        if WITHOUT in line:
            errs.append("the launcher did not ensure a hub name: " + line.strip())
        if ENSURED not in line:
            continue
        seen += 1
        f = fields(line)
        if f.get("name") != want:
            errs.append("a hub name %r, not %r: %s" % (f.get("name"), want, line.strip()))
        if f.get("address") != "hub:" + want:
            errs.append("the address %r, not %r" % (f.get("address"), "hub:" + want))
        if f.get("created") not in ("true", "false"):
            errs.append("no created=true|false: " + line.strip())
    if not seen:
        errs.append("no line says the hub name is ensured")
    return want, errs


def main(argv):
    if len(argv) != 3:
        print(__doc__, file=sys.stderr)
        return 2
    with open(argv[0], encoding="utf-8", errors="replace") as f:
        name, errs = check(f.read(), argv[1], argv[2])
    for e in errs:
        print("hubname:", e, file=sys.stderr)
    if errs:
        return 1
    print(name)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

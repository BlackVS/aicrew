"""teamrights.py none STORE TEAM_ID: aicrewd's store (a copy of its directory)
holds no hub name and no right of the team.
teamrights.py given STORE TEAM_ID SENDER AGENT_ID=NAME...: the store holds
exactly the hub names of these agents, and exactly the rights of the default
direction, from the name SENDER to each other name, each one given.

Both need the team's table of directions to be empty: a direction has a row
once the operator turned it on or off, and the default one has none until
then. So rights that are there came with no command of the operator. Exit 0,
or 1 with the reasons, or 2 on a usage error."""
import os
import sqlite3
import sys


def check(store, team, want, sender=""):
    db = sqlite3.connect(os.path.join(store, "aicrew.db"))
    try:
        names = dict(db.execute("SELECT agent_id, name FROM team_names WHERE team_id = ?", (team,)).fetchall())
        rights = db.execute("SELECT to_agent, to_name, sender, given, again, refusal FROM team_rights WHERE team_id = ?",
                            (team,)).fetchall()
        rows = db.execute("SELECT from_kind, to_kind, enabled FROM team_directions WHERE team_id = ?", (team,)).fetchall()
    finally:
        db.close()
    errs = []
    if names != want:
        errs.append("the store has the hub names %r, not %r" % (names, want))
    due = {(agent, name, sender) for agent, name in want.items() if name != sender}
    have = {r[:3] for r in rights}
    errs += ["no right of %s to write to %s" % (s, n) for _, n, s in sorted(due - have)]
    errs += ["a right of %s to write to %s, which no direction asks for" % (s, n) for _, n, s in sorted(have - due)]
    errs += ["the right of %s to write to %s is not given: given=%s again=%s refusal=%r" % (s, n, given, again, refusal)
             for _, n, s, given, again, refusal in sorted(rights) if (given, again, refusal) != (1, 0, "")]
    if rows:
        errs.append("the operator changed the team's directions: %r" % rows)
    return errs


def main(argv):
    if len(argv) == 3 and argv[0] == "none":
        want, sender = {}, ""
    elif len(argv) > 5 and argv[0] == "given" and all("=" in a for a in argv[4:]):
        want, sender = dict(a.split("=", 1) for a in argv[4:]), argv[3]
        if sender not in want.values():
            print("teamrights: the sender %s is none of the agents' names" % sender, file=sys.stderr)
            return 2
    else:
        print(__doc__, file=sys.stderr)
        return 2
    errs = check(argv[1], argv[2], want, sender)
    for e in errs:
        print("teamrights:", e, file=sys.stderr)
    return 1 if errs else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

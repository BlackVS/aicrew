"""mailcheck.py unread FILE: each entry of the member printed nothing, or text
in which the client knew every line about a message. Exit 3, with what it did
not know on standard output, where one did not.
mailcheck.py sent FILE KEY: the member sent the scenario's message KEY.
mailcheck.py refused FILE KEY NAME: the hub refused KEY each time it was sent,
with its answer that no name NAME is registered.
mailcheck.py replied WORKER COORDINATOR KEY: the worker sent its reply to it.
mailcheck.py reached WORKER COORDINATOR KEY TEXT: that message was in the
worker's turn at its SessionStart point, whole, and the worker's reply to it
was in a later turn of the coordinator: in another session than the one that
sent the message, and after it.

WORKER, COORDINATOR and FILE are the homes' logs/sim-mail.jsonl, which the
stand-in client writes (e2e/pilotsim/cmd/aicrew-simclient/mail.go): what the
delivery entries of .claude/settings.json printed at each point, and what
the member sent with aimem's tool. `reached` also needs every entry of both
files to have exited 0. Exit 0, or 1 with the reasons, or 2 on a usage
error."""
import json
import re
import sys

SENT = re.compile(r"^sent (hub:c\d+#\d+) from (hub:\S+)")


def load(path):
    with open(path, encoding="utf-8") as f:
        return [json.loads(l) for l in f if l.strip()]


def sent(events, key):
    """The address of the message KEY and its sender's, or None: a repeat
    of a sent message answers the same one."""
    for e in events:
        m = SENT.match(e.get("result", "")) if e["event"] == "sent" and e.get("key") == key and not e.get("exit") else None
        if m:
            return m.group(1), m.group(2)
    return None


def unread(events):
    return ["the entry at %s printed %s bytes and the client could not read them: %s (all of it is the output of the "
            "unread event)" % (e.get("point"), e.get("bytes"), e.get("error")) for e in events if e["event"] == "unread"]


def refused(events, key, name):
    tries = [e for e in events if e["event"] == "sent" and e.get("key") == key]
    end = "the hub refused the call: no recipient can be reached, so nothing was stored: no name %s is registered" % name
    if not tries:
        return ["no message %s was tried" % key]
    return ["message %s: exit %s: %s" % (key, e.get("exit"), e.get("error", "")) for e in tries
            if not e.get("exit") or not e.get("error", "").endswith(end)]


def reached(worker, coordinator, key, text):
    errs = ["%s's entry at %s exited %s: %s" % (who, e.get("point"), e.get("exit"), e.get("error", ""))
            for who, events in (("the worker", worker), ("the coordinator", coordinator))
            for e in events if e["event"] == "hook" and e.get("exit") != 0]
    first = sent(coordinator, key)
    if not first:
        return errs + ["the coordinator sent no message " + key]
    ref, sender = first
    got = [e for e in worker if e["event"] == "received" and e.get("message") == ref]
    if not got:
        return errs + ["%s reached no turn of the worker" % ref]
    if got[0].get("point") != "SessionStart":
        errs.append("%s first reached the worker at %s, not SessionStart" % (ref, got[0].get("point")))
    if (got[0].get("from"), got[0].get("text"), got[0].get("reply_required")) != (sender, text, True):
        errs.append("%s reached the worker as %r" % (ref, got[0]))
    answer = sent(worker, "reply-" + ref)
    if not answer:
        return errs + ["the worker sent no reply to " + ref]
    at = next(n for n, e in enumerate(coordinator) if sent([e], key))
    turn = coordinator[at].get("session")
    back = [e for e in coordinator[at + 1:] if e["event"] == "received" and e.get("message") == answer[0]]
    if not back:
        return errs + ["the reply %s reached no turn of the coordinator after its message" % answer[0]]
    if not turn or not back[0].get("session") or back[0]["session"] == turn:
        errs.append("the reply reached the coordinator in session %r, and its message was sent in %r: not a later turn"
                    % (back[0].get("session"), turn))
    if (back[0].get("from"), back[0].get("text")) != (answer[1], "Reply to " + ref):
        errs.append("the reply reached the coordinator as %r" % back[0])
    return errs


def main(argv):
    if len(argv) == 2 and argv[0] == "unread":
        lines = unread(load(argv[1]))
        print("; ".join(lines), end="")
        return 3 if lines else 0
    if len(argv) == 3 and argv[0] == "sent":
        errs = [] if sent(load(argv[1]), argv[2]) else ["no message %s was sent" % argv[2]]
    elif len(argv) == 4 and argv[0] == "refused":
        errs = refused(load(argv[1]), argv[2], argv[3])
    elif len(argv) == 4 and argv[0] == "replied":
        first = sent(load(argv[2]), argv[3])
        errs = [] if first and sent(load(argv[1]), "reply-" + first[0]) else ["no reply to %s was sent" % argv[3]]
    elif len(argv) == 5 and argv[0] == "reached":
        errs = reached(load(argv[1]), load(argv[2]), argv[3], argv[4])
    else:
        print(__doc__, file=sys.stderr)
        return 2
    for e in errs:
        print("mailcheck:", e, file=sys.stderr)
    return 1 if errs else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

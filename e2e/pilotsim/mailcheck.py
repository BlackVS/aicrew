"""mailcheck.py unread FILE: each entry of the member printed nothing, or text
in which the client knew every line about a message. Exit 3, with what it did
not know on standard output, where one did not.
mailcheck.py sent FILE KEY: the member sent the scenario's message KEY.
mailcheck.py address FILE KEY: the same, and prints the message's address.
mailcheck.py refused FILE KEY NAME: the hub refused KEY each time it was sent,
with its answer that no name NAME is registered.
mailcheck.py replied TO FROM KEY: TO sent its reply to the message KEY of FROM.
mailcheck.py reached TO FROM KEY TEXT: that message was in a turn of TO at
its SessionStart point, whole, and TO's reply to it was in a later turn of
FROM: in another session than the one that sent the message, and after it.

TO, FROM (the recipient's and the sender's) and FILE are the homes' logs/sim-mail.jsonl, which the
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


def reached(recipient, sender_events, key, text):
    errs = ["%s's entry at %s exited %s: %s" % (who, e.get("point"), e.get("exit"), e.get("error", ""))
            for who, events in (("the recipient", recipient), ("the sender", sender_events))
            for e in events if e["event"] == "hook" and e.get("exit") != 0]
    first = sent(sender_events, key)
    if not first:
        return errs + ["the sender sent no message " + key]
    ref, sender = first
    got = [e for e in recipient if e["event"] == "received" and e.get("message") == ref]
    if not got:
        return errs + ["%s reached no turn of the recipient" % ref]
    if got[0].get("point") != "SessionStart":
        errs.append("%s first reached the recipient at %s, not SessionStart" % (ref, got[0].get("point")))
    if (got[0].get("from"), got[0].get("text"), got[0].get("reply_required")) != (sender, text, True):
        errs.append("%s reached the recipient as %r" % (ref, got[0]))
    answer = sent(recipient, "reply-" + ref)
    if not answer:
        return errs + ["the recipient sent no reply to " + ref]
    at = next(n for n, e in enumerate(sender_events) if sent([e], key))
    turn = sender_events[at].get("session")
    back = [e for e in sender_events[at + 1:] if e["event"] == "received" and e.get("message") == answer[0]]
    if not back:
        return errs + ["the reply %s reached no turn of the sender after its message" % answer[0]]
    if not turn or not back[0].get("session") or back[0]["session"] == turn:
        errs.append("the reply reached the sender in session %r, and its message was sent in %r: not a later turn"
                    % (back[0].get("session"), turn))
    if (back[0].get("from"), back[0].get("text")) != (answer[1], "Reply to " + ref):
        errs.append("the reply reached the sender as %r" % back[0])
    return errs


def main(argv):
    if len(argv) == 2 and argv[0] == "unread":
        lines = unread(load(argv[1]))
        print("; ".join(lines), end="")
        return 3 if lines else 0
    if len(argv) == 3 and argv[0] in ("sent", "address"):
        found = sent(load(argv[1]), argv[2])
        errs = [] if found else ["no message %s was sent" % argv[2]]
        if found and argv[0] == "address":
            print(found[0])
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

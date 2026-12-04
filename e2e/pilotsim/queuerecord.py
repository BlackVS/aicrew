#!/usr/bin/env python3
"""The queue scenario's record (docs/E2E-PILOT-SIM.md, "The queue scenario").

    queuerecord.py state STORE TASK          the task's latest attempt as STATE/PHASE, or none
    queuerecord.py delivered STORE TASK      when the task's attempt's delivery was confirmed, or nothing
    queuerecord.py offer STORE TASK START SECS   whether the task's first attempt came within SECS of START,
                                             by the store's own time: offered, offered late (N s), or not offered
    queuerecord.py created TASK              the task's creation on the board, from its UUIDv7 ID (milliseconds)
    queuerecord.py record DIR FIRST SECOND   DIR/record.md and DIR/record.json from DIR's copies

DIR holds the scenario's read-only copies: store/ (aicrewd's store), homes/ROLE/
(turns.jsonl, sim-inputs.jsonl, automations.jsonl, HANDOFF.md, ROLES.md),
aimem/TASK-*.json (each task, its history and comments) and ids.json (the
member IDs, the tasks and the runner's own actions with their times).

The record is the timeline from the first task's confirmed delivery to the
second task's first worker turn: every message aicrewd wrote, every attempt
step, every turn of each member with what started it, and the runner's own
actions. A turn of a member is what a model turn would be: the stand-ins run
none, so the count of turns is the count of model turns a real team spends.
"""
import datetime
import json
import os
import sqlite3
import sys


def loadj(path, default=None):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except FileNotFoundError:
        return default


def lines(path):
    try:
        with open(path, encoding="utf-8") as f:
            return [json.loads(l) for l in f if l.strip()]
    except FileNotFoundError:
        return []


def state(store, task):
    db = sqlite3.connect(os.path.join(store, "aicrew.db"))
    rows = db.execute("SELECT state, phase FROM attempts WHERE task_id = ? ORDER BY created_at, id", (task,)).fetchall()
    return "%s/%s" % rows[-1] if rows else "none"


def delivered(store, task):
    db = sqlite3.connect(os.path.join(store, "aicrew.db"))
    rows = db.execute("SELECT delivery_at FROM attempts WHERE task_id = ? AND delivery_at != '' ORDER BY delivery_at",
                      (task,)).fetchall()
    return rows[0][0] if rows else ""


def nanos(stamp):
    """Nanoseconds since the epoch of a UTC RFC 3339 stamp, at the stamp's own precision."""
    t = ts(stamp)
    whole = datetime.datetime.strptime(t[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
    return int(whole.timestamp()) * 10**9 + int(t[20:29])


def created(task):
    """The board's creation time of a task: aimem's IDs are UUIDv7, whose first 48 bits are the
    milliseconds since the epoch at which the hub made the task."""
    ms = int(task.replace("-", "")[:12], 16)
    when = datetime.datetime.fromtimestamp(ms // 1000, datetime.timezone.utc)
    return "%s.%03d000000Z" % (when.strftime("%Y-%m-%dT%H:%M:%S"), ms % 1000)


def offer(store, task, start, secs):
    """The verdict on the task's first offer, from the store's time of its first attempt."""
    db = sqlite3.connect(os.path.join(store, "aicrew.db"))
    row = db.execute("SELECT created_at FROM attempts WHERE task_id = ? ORDER BY created_at LIMIT 1", (task,)).fetchone()
    if not row:
        return "not offered"
    delay = nanos(row[0]) - nanos(start)
    return "offered" if delay <= int(secs) * 10**9 else "offered late (%d.%09d s)" % divmod(delay, 10**9)


def ts(s):
    """A sortable UTC time from aicrewd's, the launcher's and the runner's RFC 3339 stamps, all in UTC:
    the fraction padded to nine digits, so the strings sort as the times do."""
    s = (s or "").replace("+00:00", "Z")
    if not s.endswith("Z") or "T" not in s:
        return s
    body = s[:-1]
    sec, _, frac = body.partition(".")
    return "%s.%sZ" % (sec, (frac + "000000000")[:9])


def events(d, ids):
    """Every event of the run, from the stores and the homes, as (time, source, text, extra)."""
    db = sqlite3.connect(os.path.join(d, "store", "aicrew.db"))
    db.row_factory = sqlite3.Row
    name = {ids["worker"]: "worker", ids["coordinator"]: "coordinator"}
    task = {t: "T%d" % (i + 1) for i, t in enumerate(ids["tasks"]) if t}
    out = []
    for a in db.execute("SELECT id, task_id, state, phase, created_at, updated_at, delivery_at FROM attempts ORDER BY created_at"):
        t = task.get(a["task_id"], a["task_id"])
        out.append((ts(a["created_at"]), "aicrewd", "attempt %s on %s created (now %s/%s)" % (a["id"], t, a["state"], a["phase"]), {}))
        if a["delivery_at"]:
            out.append((ts(a["delivery_at"]), "aicrewd", "the delivery of %s's attempt confirmed" % t, {}))
    for s in db.execute("""SELECT s.operation, s.outcome, s.refusal, s.settled_at, a.task_id FROM attempt_steps s
                           JOIN attempts a ON a.id = s.attempt_id ORDER BY s.settled_at"""):
        out.append((ts(s["settled_at"]), "aicrewd", "step %s on %s settled: %s%s" % (
            s["operation"], task.get(s["task_id"], s["task_id"]), s["outcome"], " (%s)" % s["refusal"] if s["refusal"] else ""), {}))
    for m in db.execute("""SELECT m.seq, m.kind, m.task_id, m.text, m.created_at, r.agent_id, r.first_delivered_at, r.acknowledged_at
                           FROM messages m JOIN message_recipients r ON r.message_id = m.id ORDER BY m.seq"""):
        who = name.get(m["agent_id"])
        if who is None:
            continue
        out.append((ts(m["created_at"]), "aicrewd", "message seq %d (%s%s) to the %s: %s" % (
            m["seq"], m["kind"], ", " + task[m["task_id"]] if m["task_id"] in task else "", who, m["text"][:300]),
            {"delivered": m["first_delivered_at"], "acked": m["acknowledged_at"]}))
    for role in ("coordinator", "worker"):
        for r in lines(os.path.join(d, "homes", role, "turns.jsonl")):
            t = task.get(((r.get("task") or {}).get("task_id")), "")
            causes = ", ".join(("%s %s" % (c.get("kind", ""), c.get("row", ""))).strip() for c in r.get("causes") or [])
            out.append((ts(r.get("started_at")), role, "turn %s started (trigger %s%s%s)" % (
                r.get("id", "?"), r.get("trigger", "?"), ", " + t if t else "", "; causes " + causes if causes else ""),
                {"ended": r.get("ended_at"), "ms": r.get("duration_ms"), "outcome": r.get("outcome"),
                 "summary": (r.get("summary") or "")[:400], "error": r.get("error", "")}))
    for a in ids.get("runner", []):
        out.append((ts(a["at"]), "runner", a["what"], {}))
    out.sort(key=lambda e: e[0])
    return out


def window(evs, start, end):
    return [e for e in evs if start <= e[0] and (not end or e[0] <= end)]


def first(evs, pred):
    return next((e for e in evs if pred(e)), None)


def wake_inputs(d, after):
    """The coordinator's inputs at its first turn after the time `after`: its prompt and its inbox."""
    for r in lines(os.path.join(d, "homes", "coordinator", "sim-inputs.jsonl")):
        if ts(r.get("at")) > after:
            return r
    return None


def record(d, t1, t2):
    ids = loadj(os.path.join(d, "ids.json"), {})
    ids["tasks"] = [t1, t2]
    evs = events(d, ids)
    delivered = first(evs, lambda e: e[1] == "aicrewd" and e[2] == "the delivery of T1's attempt confirmed")
    offer2 = first(evs, lambda e: e[1] == "aicrewd" and e[2].startswith("attempt ") and " on T2 created" in e[2])
    turn2 = first(evs, lambda e: e[1] == "worker" and ", T2" in e[2] and offer2 and e[0] >= offer2[0])
    start = delivered[0] if delivered else ""
    end = turn2[0] if turn2 else ""
    between = window(evs, start, end) if start else []
    turns = [e for e in between if e[1] in ("coordinator", "worker") and e[2].startswith("turn ")]
    wake = wake_inputs(d, start) if start else None
    roles_md = ""
    try:
        with open(os.path.join(d, "homes", "coordinator", "ROLES.md"), encoding="utf-8") as f:
            roles_md = f.read()
    except FileNotFoundError:
        pass
    prompt = (wake or {}).get("prompt", "")
    inbox = json.dumps((wake or {}).get("inbox"))
    stopped = ""
    try:
        with open(os.path.join(d, "stopped.txt"), encoding="utf-8") as f:
            stopped = f.read().strip()
    except FileNotFoundError:
        pass
    out = {
        "tasks": {"T1": t1, "T2": t2},
        "stopped": stopped,
        "first_delivery_confirmed": start,
        "second_offer": offer2[0] if offer2 else "",
        "second_first_worker_turn": end,
        "turns_between": {"coordinator": sum(1 for e in turns if e[1] == "coordinator"),
                          "worker": sum(1 for e in turns if e[1] == "worker")},
        "wake_after_delivery": {
            "at": (wake or {}).get("at", ""),
            "t2_in_prompt": bool(t2) and t2 in prompt, "t2_in_inbox": bool(t2) and t2 in inbox,
            "t2_in_roles_md": bool(t2) and t2 in roles_md,
        },
        "timeline": [{"at": e[0], "who": e[1], "what": e[2], **e[3]} for e in (between if start else evs)],
    }
    with open(os.path.join(d, "record.json"), "w", encoding="utf-8") as f:
        json.dump(out, f, indent=1)
    with open(os.path.join(d, "record.md"), "w", encoding="utf-8") as f:
        f.write("T1 %s, T2 %s\n\n" % (t1 or "(not filed)", t2 or "(not filed)"))
        if stopped:
            f.write("the part stopped: %s\n\n" % stopped)
        f.write("first delivery confirmed: %s\nsecond offer: %s\nsecond task's first worker turn: %s\n" % (
            start or "never", out["second_offer"] or "never", end or "never"))
        f.write("turns between: %(coordinator)d of the coordinator, %(worker)d of the worker\n" % out["turns_between"])
        f.write("the coordinator's wake after the delivery at %(at)s: T2 in the prompt %(t2_in_prompt)s, "
                "in the inbox %(t2_in_inbox)s, in ROLES.md %(t2_in_roles_md)s\n\n" % out["wake_after_delivery"])
        for e in out["timeline"]:
            extra = {k: v for k, v in e.items() if k not in ("at", "who", "what") and v}
            f.write("%s %-11s %s%s\n" % (e["at"], e["who"], e["what"], "  " + json.dumps(extra) if extra else ""))
        if wake:
            f.write("\n--- the coordinator's prompt at that wake ---\n%s\n--- its inbox ---\n%s\n" % (prompt, inbox))
    return out


def main(argv):
    if len(argv) == 3 and argv[0] == "state":
        print(state(argv[1], argv[2]))
        return 0
    if len(argv) == 2 and argv[0] == "created":
        print(created(argv[1]))
        return 0
    if len(argv) == 3 and argv[0] == "delivered":
        print(delivered(argv[1], argv[2]))
        return 0
    if len(argv) == 5 and argv[0] == "offer":
        print(offer(argv[1], argv[2], argv[3], int(argv[4])))
        return 0
    if len(argv) == 4 and argv[0] == "record":
        out = record(argv[1], argv[2], argv[3])
        print("second offer: %s; turns between: %s" % (out["second_offer"] or "never", out["turns_between"]))
        return 0
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

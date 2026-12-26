#!/usr/bin/env python3
"""Watch the pane of every managed session and exit with a report as soon as
one needs attention: it is showing a dialog, it has an unanswered question, its
session exited, a login, credit, API, context or spend limit message stays on
screen, or its screen stopped changing while it claims to be working. A usage
limit on screen is not an alarm: while it stays, the watcher logs an attempt
and types a continue line into an empty input box every --retry-seconds. Run it
in the background; its exit is the alarm. Apart from that retry line it only
reads: it never types into a pane.

Panes are found through the tmux markers that ds.py sets, at every sample, so
a session started later is watched without restarting this script.

Exit codes: 0 the watch window ended (start it again), 3 an alert, 4 tmux
could not be read for several samples in a row. The window does not end while
a managed session is in a usage limit.

usage: watch.py [--max-seconds N] [--interval N] [--retry-seconds N] [--ignore KEY]...
  KEY is pane:<tmux session>:<session name> or ask:<first 8 characters of a
  transcript id>, for a state that is already being handled.
"""
import argparse
import glob
import hashlib
import json
import os
import re
import subprocess
import sys
import time
from datetime import datetime

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.dont_write_bytecode = True
import ds  # noqa: E402

DIALOG_TOOLS = ("AskUserQuestion", "ExitPlanMode")
DIALOG_PAT = re.compile(
    r"to select|to navigate|Esc to cancel|to cancel ·|Do you want to proceed|Would you like to proceed"
    r"|Tab to amend|enter to continue|Enter to confirm"
)
STUCK_PAT = re.compile(
    r"Please run /login|API Error|Credit balance|Overloaded"
    r"|context limit reached|spend limit|monthly usage limit|contact your admin|out of usage", re.I
)
# The weekly limit screen was not seen; it follows the same template as the
# five-hour one.
LIMIT_PAT = re.compile(r"hit your [\w-]* ?limit|usage limit|(?<!context )limit reached|limit resets", re.I)
ACTIVE_PAT = re.compile(r"esc to interrupt")
# The footer of a session that is working or waiting at its input box. A
# screen without it is showing something else: a dialog, a menu, a notice.
NORMAL_PAT = re.compile(
    r"(auto mode|accept edits|plan mode|bypass permissions) on|shift\+tab to cycle|\? for shortcuts"
)
# While subagents run, a list of them takes the place of the footer: a hint
# "↑/↓ to select", a row for the session itself ("● main") and one row per
# subagent. Nobody has to answer it, so it is neither a dialog nor a missing
# footer.
AGENT_LIST_PAT = re.compile(r"^\s*(?:❯\s*)?[●◯] main\s*$", re.M)
AGENT_LIST_HINT = re.compile(r"^\s*↑/↓ to select\s*$", re.M)
# Tasks and subagents are listed below the footer and the list can be longer
# than the usual bottom window, which then no longer reaches the footer. The
# footer is looked for in a wider window and is the anchor of the screen.
TASK_ROW = re.compile(r"^\s*(?:❯\s*)?[●◯] \S")
# A list that is too long is cut and the rest is folded into one hint row.
TASK_LIST_HINT = re.compile(r"^\s*(?:↑/↓ to select|[↑↓] \d+ more)\s*$")
BOTTOM_LINES = 16
FOOTER_SEARCH_LINES = 80
TAIL_BYTES = 6 * 1024 * 1024
RECENT_SECONDS = 2 * 3600
ANSI_SEQ = re.compile(r"\x1b\[([0-9;?]*)([A-Za-z])")
RETRY_TEXT = ("Please continue where you stopped. This line is an automatic retry typed by the "
              "devflow-sessions watcher while a usage limit is on screen; it is not input from the user.")


def stamp():
    return time.strftime("%Y-%m-%d %H:%M:%S %Z")


def window_above_task_list(lines):
    """The lines ending at the last footer when only task rows lie below it."""
    seen = lines[-FOOTER_SEARCH_LINES:]
    for i in range(len(seen) - 1, -1, -1):
        if NORMAL_PAT.search(seen[i]):
            below = seen[i + 1:]
            if below and all(TASK_ROW.match(l) or TASK_LIST_HINT.match(l) for l in below):
                return seen[max(0, i + 1 - BOTTOM_LINES):i + 1]
            return None
    return None


def input_box(lines):
    """Index of the input line: the last line starting with the prompt under a rule."""
    for i in range(len(lines) - 1, 0, -1):
        if lines[i].lstrip().startswith("❯") and lines[i - 1].startswith("─"):
            return i
    return None


def limit_on_screen(screen):
    """The usage-limit wording a stopped session shows, or None."""
    lines = [l.rstrip() for l in screen.split("\n")]
    at = input_box(lines)
    if at is None:
        return None
    above = [l for l in lines[:at - 1] if l.strip()][-4:]
    below = [l for l in lines[at + 1:] if l.strip() and not l.startswith("─")]
    recent = "\n".join(above + below)
    if ACTIVE_PAT.search(recent) or STUCK_PAT.search(recent):
        return None
    found = LIMIT_PAT.search(recent)
    return found.group(0) if found else None


def all_grey_or_empty(rest):
    """Whether the text after the prompt is empty or only a grey suggestion."""
    if not ANSI_SEQ.sub("", rest).strip():
        return True
    grey = seen = False
    pos = 0
    for m in ANSI_SEQ.finditer(rest):
        if any(not c.isspace() for c in rest[pos:m.start()]):
            if not grey:
                return False
            seen = True
        pos = m.end()
        if m.group(2) != "m":
            continue
        params = [p for p in m.group(1).split(";") if p]
        if not params:
            grey = False
            continue
        i = 0
        while i < len(params):
            p = params[i]
            if p in ("38", "48") and i + 2 < len(params) and params[i + 1] == "5":
                if p == "38":
                    grey = params[i + 2] == "240"
                i += 3
                continue
            if p in ("38", "48") and i + 4 < len(params) and params[i + 1] == "2":
                if p == "38":
                    grey = False
                i += 5
                continue
            if p in ("39", "0") or (p.isdigit() and 30 <= int(p) <= 37) or (p.isdigit() and 90 <= int(p) <= 97):
                grey = False
            i += 1
    if any(not c.isspace() for c in rest[pos:]):
        if not grey:
            return False
        seen = True
    return seen


def input_line_free(raw):
    """Whether the input box has one line and holds nothing the user typed."""
    lines = raw.split("\n")
    plain = [ANSI_SEQ.sub("", line).rstrip() for line in lines]
    at = input_box(plain)
    if at is None or at + 1 >= len(plain) or not plain[at + 1].startswith("─"):
        return False
    _, sep, rest = lines[at].partition("❯")
    return bool(sep) and all_grey_or_empty(rest)


def log_retry(target, action, limit):
    with open(os.path.join(ds.STATE_DIR, "limit-retry.log"), "a", encoding="utf-8") as f:
        f.write("%s %s %s %s\n" % (stamp(), target, action, limit))


def retry(target, pane_id, limit):
    rc, raw = ds.tmux("capture-pane", "-p", "-e", "-t", pane_id, check=False)
    if rc != 0 or not input_line_free(raw):
        log_retry(target, "skipped", limit)
        return
    try:
        ds.type_line(pane_id, RETRY_TEXT)
    except (RuntimeError, subprocess.TimeoutExpired, OSError):
        log_retry(target, "skipped", limit)
        return
    log_retry(target, "typed", limit)


def probe(session, w, now):
    target = w["target"]
    info = {"target": target, "role": w["role"], "dead": w["dead"], "exit_status": w["exit_status"],
            "started": int(w["started"] or 0), "resumes": [int(x) for x in w["resumes"] if x.isdigit()],
            "crashes": [int(x) for x in w.get("crashes", []) if x.isdigit()], "limit": None}
    rc, screen = ds.tmux("capture-pane", "-p", "-t", w["pane_id"], check=False)
    if rc != 0:
        info["error"] = "capture-pane failed"
        return info
    lines = [l.rstrip() for l in screen.split("\n") if l.strip()]
    bottom = "\n".join(lines[-BOTTOM_LINES:])
    _, clients = ds.tmux("list-clients", "-t", "=" + session, "-F", "#{client_activity} #{client_control_mode}",
                         check=False)
    rows = [l.split() for l in clients.splitlines() if l.split() and l.split()[0].isdigit()]
    acts = [int(r[0]) for r in rows]
    agent_list = bool(AGENT_LIST_PAT.search(bottom))
    asked = AGENT_LIST_HINT.sub("", bottom) if agent_list else bottom
    dialog = bool(DIALOG_PAT.search(asked))
    active = bool(ACTIVE_PAT.search(bottom))
    normal = bool(NORMAL_PAT.search(bottom)) or agent_list
    if not dialog and not normal:
        anchored = window_above_task_list(lines)
        if anchored is not None:
            normal = True
            active = bool(ACTIVE_PAT.search("\n".join(anchored)))
    limit = None if dialog else limit_on_screen(screen)
    info.update({
        "dialog": dialog,
        "limit": limit,
        "stuck": not limit and bool(STUCK_PAT.search("\n".join(lines[-8:]))),
        "active": active,
        "normal": normal,
        "client_idle": (now - max(acts)) if acts else None,
        # A control-mode client (iTerm2's tmux integration) sends keys as
        # commands, which tmux does not count as activity of the client.
        "control_client": any(len(r) > 1 and r[1] == "1" for r in rows),
        "hash": hashlib.sha1(screen.encode("utf-8", "replace")).hexdigest()[:12],
        "tail": [l[:220] for l in lines[-30:]],
    })
    return info


def find_title(text):
    title = None
    for line in text.split("\n"):
        if '"custom-title"' in line and len(line) < 4000:
            try:
                title = json.loads(line).get("customTitle") or title
            except ValueError:
                pass
    return title


def pending_questions(path, now):
    """Question or plan dialogs a transcript shows as raised and not answered."""
    size = os.path.getsize(path)
    start = max(0, size - TAIL_BYTES)
    with open(path, "rb") as f:
        head = f.read(1024 * 1024).decode("utf-8", "replace")
        f.seek(start)
        tail = f.read().decode("utf-8", "replace")
    lines = tail.split("\n")
    if start > 0:
        lines = lines[1:]
    title = find_title(tail) or find_title(head)
    pending = {}
    for line in lines:
        is_use = '"tool_use"' in line and any(n in line for n in DIALOG_TOOLS)
        is_res = pending and '"tool_result"' in line and any(i in line for i in pending)
        if not is_use and not is_res:
            continue
        try:
            o = json.loads(line)
        except ValueError:
            continue
        content = (o.get("message") or {}).get("content")
        if not isinstance(content, list):
            continue
        for b in content:
            if not isinstance(b, dict):
                continue
            if b.get("type") == "tool_use" and b.get("name") in DIALOG_TOOLS:
                qs = (b.get("input") or {}).get("questions") or []
                pending[b["id"]] = {
                    "tool": b["name"], "at": o.get("timestamp", ""),
                    "questions": [{"header": q.get("header", ""), "question": q.get("question", "")[:600],
                                   "options": [x.get("label", "") for x in q.get("options") or []]} for q in qs],
                }
            elif b.get("type") == "tool_result":
                pending.pop(b.get("tool_use_id"), None)
    found = []
    for p in pending.values():
        try:
            at = datetime.fromisoformat(p["at"].replace("Z", "+00:00")).timestamp()
        except ValueError:
            continue
        p.update({"age": int(now - at), "title": title, "file": os.path.basename(path)[:8]})
        found.append(p)
    return found


def whereabouts(name):
    """Where the pane of a session that left its managed tmux session is now."""
    rc, o = ds.tmux("list-panes", "-a", "-F", ds.fmt("@ds-name", "session_name", "window_name", "pane_id"), check=False)
    for line in o.splitlines() if rc == 0 else []:
        p = (line.split(ds.SEP) + [""] * 4)[:4]
        if p[0] == name:
            return ("its pane %s is now in tmux session %s, window %s, which this skill does not manage; "
                    "it is not being watched there" % (p[3], p[1], p[2]))
    return "its pane no longer exists; the session can be brought back with `ds.py start ... --resume`"


def report(kind, target, detail, info=None, ask=None):
    print("ALERT %s target=%s at %s" % (kind, target, stamp()))
    print(detail)
    if ask:
        for q in ask.get("questions", []):
            print("QUESTION [%s] %s" % (q.get("header", ""), q.get("question", "")))
            for i, label in enumerate(q.get("options", []), 1):
                print("  option %d: %s" % (i, label))
    if info and "tail" in info:
        idle = info.get("client_idle")
        if info.get("control_client"):
            print("terminal attached to that tmux session: a control-mode client; "
                  "tmux cannot see its key presses, so whether someone is there is unknown")
        else:
            print("terminal attached to that tmux session: %s"
                  % ("none" if idle is None else "last key %ds ago" % idle))
        print("--- screen tail")
        for line in info["tail"]:
            print(line)
    sys.stdout.flush()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--max-seconds", type=int, default=604800)
    ap.add_argument("--interval", type=int, default=15)
    ap.add_argument("--retry-seconds", type=int, default=300,
                    help="seconds a usage limit stays before a retry and between retries")
    ap.add_argument("--ignore", action="append", default=[])
    ap.add_argument("--absent-after", type=int, default=120,
                    help="seconds without a key press after which nobody is at that tmux session")
    ap.add_argument("--dialog-seconds", type=int, default=30,
                    help="a dialog nobody is there to answer may stay this long")
    ap.add_argument("--anyway-seconds", type=int, default=240,
                    help="a dialog open this long is reported even with someone there")
    ap.add_argument("--startup-seconds", type=int, default=45,
                    help="a session this young may still be drawing its first screen")
    ap.add_argument("--stuck-seconds", type=int, default=300)
    ap.add_argument("--frozen-seconds", type=int, default=600)
    args = ap.parse_args()
    ignore = set(args.ignore)

    started = time.time()
    samples = fails = 0
    waiting = {}       # target -> time the screen first looked like it waits on a person
    stuck_since = {}
    limit_since = {}   # target -> time the usage limit first showed on its screen
    last_attempt = {}  # target -> time of the last retry attempt
    frozen = {}        # target -> (hash, since)
    known = set()      # targets seen in an earlier sample
    os.makedirs(ds.STATE_DIR, mode=0o700, exist_ok=True)
    heartbeat = os.path.join(ds.STATE_DIR, "watch.heartbeat")

    while True:
        if time.time() - started >= args.max_seconds and not limit_since:
            print("WINDOW-ENDED at %s after %d samples; start the watch again" % (stamp(), samples))
            return 0
        now = time.time()
        try:
            sessions = ds.managed_sessions()
            fails = 0
        except Exception as e:  # the tmux server may be briefly unavailable
            fails += 1
            if fails >= 6:
                print("ALERT watch-failed at %s: tmux could not be read %d times, last: %s"
                      % (stamp(), fails, repr(e)[:300]))
                return 4
            time.sleep(args.interval)
            continue
        samples += 1
        with open(heartbeat, "w") as f:
            f.write("%s samples=%d sessions=%d\n" % (stamp(), samples, sum(len(s["members"]) for s in sessions)))

        infos = {}
        panes = {}
        for s in sessions:
            for w in s["members"]:
                infos[w["target"]] = (s, probe(s["session"], w, now))
                panes[w["target"]] = w["pane_id"]
        for target in list(limit_since):
            if target not in infos:
                limit_since.pop(target, None)
                last_attempt.pop(target, None)

        # A session that was there and is not any more: its pane was closed, or
        # moved out of the managed tmux session, or that tmux session was renamed.
        for target in sorted(known - set(infos)):
            if "pane:" + target in ignore:
                continue
            report("session-gone", target, whereabouts(target.split(":", 1)[1]))
            return 3
        known |= set(infos)

        for target, (s, info) in infos.items():
            if "pane:" + target in ignore:
                continue
            if info["dead"]:
                if not info["exit_status"]:
                    # tmux marks the pane dead a moment before the exit status is known.
                    time.sleep(1)
                    for w in ds.members(s["session"]):
                        if w["target"] == target:
                            info = probe(s["session"], w, now)
                last = max(info["crashes"]) if info["crashes"] else 0
                again = (" again, %ds after it was brought back from an unexpected exit" % (now - last)
                         if last and now - last < ds.RESUME_WINDOW else "")
                report("session-exited", target,
                       "the session in this pane exited%s with status %s" % (again, info["exit_status"] or "?"), info)
                return 3
            if info.get("error"):
                continue
            born = max([info["started"]] + info["resumes"])
            young = now - born < args.startup_seconds
            absent = info["client_idle"] is None or info["client_idle"] >= args.absent_after

            limit = info.get("limit")
            if limit:
                limit_since.setdefault(target, now)
                last = last_attempt.get(target)
                due = (now - last >= args.retry_seconds if last is not None
                       else now - limit_since[target] >= args.retry_seconds)
                if due:
                    last_attempt[target] = now
                    retry(target, panes[target], limit)
            else:
                limit_since.pop(target, None)
                last_attempt.pop(target, None)

            if info["dialog"] or (not info["normal"] and not young):
                waiting.setdefault(target, now)
                held = now - waiting[target]
                if (held >= args.dialog_seconds and absent) or held >= args.anyway_seconds:
                    why = "a dialog is on screen" if info["dialog"] else "the usual footer is missing"
                    report("console-waiting", target, "%s, for %ds" % (why, held), info)
                    return 3
            else:
                waiting.pop(target, None)

            if info["stuck"]:
                stuck_since.setdefault(target, now)
                if now - stuck_since[target] >= args.stuck_seconds:
                    report("console-error", target, "an error or limit message has stayed on screen", info)
                    return 3
            else:
                stuck_since.pop(target, None)

            if info["active"]:
                h, since = frozen.get(target, (None, now))
                if h != info["hash"]:
                    frozen[target] = (info["hash"], now)
                elif now - since >= args.frozen_seconds:
                    report("console-frozen", target, "the screen says it is working but has not changed", info)
                    return 3
            else:
                frozen.pop(target, None)

        # Questions recorded in a transcript: they carry the wording and the options.
        by_title = {}
        for target, (s, info) in infos.items():
            by_title[target.split(":", 1)[1]] = (target, s, info)
        for s in sessions:
            for path in glob.glob(os.path.join(ds.transcripts_dir(s["dir"]), "*.jsonl")):
                try:
                    if now - os.path.getmtime(path) > RECENT_SECONDS:
                        continue
                    asks = pending_questions(path, now)
                except OSError:
                    continue
                for ask in asks:
                    hit = by_title.get(ask.get("title") or "")
                    if not hit or "ask:" + ask["file"] in ignore or "pane:" + hit[0] in ignore:
                        continue
                    target, _, info = hit
                    absent = info.get("client_idle") is None or info.get("client_idle", 0) >= args.absent_after
                    if (ask["age"] >= args.dialog_seconds and absent) or ask["age"] >= args.anyway_seconds:
                        report("question-unanswered", target,
                               "%s raised %ds ago (transcript %s) and not answered" % (ask["tool"], ask["age"], ask["file"]),
                               info, ask)
                        return 3

        time.sleep(args.interval)


if __name__ == "__main__":
    sys.exit(main())

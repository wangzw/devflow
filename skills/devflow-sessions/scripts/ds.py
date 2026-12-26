#!/usr/bin/env python3
"""Create and look after devflow architect and engineer sessions in tmux.

One tmux session per project and one pane per Claude Code session. An architect
and an engineer created as a pair share a window, side by side; a session
created alone gets a window of its own or a pane where the caller says. What
this script knows is stored in tmux options on the tmux session and on each
pane, so there is no state file to get out of date.

A Claude Code session is addressed as <tmux session>:<its name>, whichever
window and pane it is in.

Commands print one JSON object on stdout. Exit codes: 0 done, 2 bad usage,
3 refused (the message says why), 4 a tool this needs failed.

Run `ds.py <command> --help` for the options of a command.
"""
import argparse
import glob
import json
import os
import re
import secrets
import shlex
import subprocess
import sys
import time
import urllib.request

SKILL_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
LAUNCHER = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.realpath(__file__)))),
                        "devflow-workflow", "scripts", "cr.sh")
LAUNCHER_MISSING = "devflow-workflow is not installed beside this skill: %s is missing or not executable"
STATE_DIR = os.path.expanduser(os.environ.get("DS_STATE_DIR", "~/.local/state/devflow-sessions"))
SOCKET = os.environ.get("DS_TMUX_SOCKET", "")  # tests use a private tmux server
DEVFLOW_URL = os.environ.get("DEVFLOW_URL", "http://127.0.0.1:40700").rstrip("/")
CLAUDE_HOME = os.path.expanduser(os.environ.get("CLAUDE_CONFIG_DIR", "~/.claude"))
WIDTH, HEIGHT = "200", "50"
NAME_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,62}$")
ROLES = ("architect", "engineer")
RESUME_WINDOW = 600   # seconds in which a second unexpected exit counts as a loop
SEP = "<|>"   # tmux escapes control characters in format output, so the separator is printable


class Refused(Exception):
    pass


def out(obj, code=0):
    print(json.dumps(obj, ensure_ascii=False, indent=1))
    sys.exit(code)


def tmux(*args, check=True):
    server = ["-S" if "/" in SOCKET else "-L", SOCKET] if SOCKET else []
    cmd = ["tmux"] + server + list(args)
    r = subprocess.run(cmd, capture_output=True, text=True, timeout=20)
    if check and r.returncode != 0:
        raise RuntimeError("tmux %s: %s" % (" ".join(args[:3]), r.stderr.strip()[:300]))
    return r.returncode, r.stdout


def fmt(*fields):
    return SEP.join("#{%s}" % f for f in fields)


def git(project_dir, *args):
    r = subprocess.run(["git", "-C", project_dir] + list(args), capture_output=True, text=True, timeout=20)
    return r.stdout.strip() if r.returncode == 0 else ""


def project_of(project_dir):
    """The tmux session name and the owner/repo of a project directory."""
    root = git(project_dir, "rev-parse", "--show-toplevel")
    if not root:
        raise Refused("%s is not inside a git repository" % project_dir)
    name = os.path.basename(root).lower()
    name = re.sub(r"[^a-z0-9-]", "-", name).strip("-")
    url = git(root, "remote", "get-url", "origin")
    m = re.search(r"[:/]([^/:]+)/([^/]+?)(?:\.git)?$", url)
    repo = "%s/%s" % (m.group(1), m.group(2)) if m else ""
    return root, name, repo


def launcher_ready():
    return os.path.isfile(LAUNCHER) and os.access(LAUNCHER, os.X_OK)


def require_launcher():
    if not launcher_ready():
        raise Refused(LAUNCHER_MISSING % LAUNCHER)


def dashboard():
    with urllib.request.urlopen(DEVFLOW_URL + "/api/v1/dashboard", timeout=10) as r:
        return json.load(r)


def session_exists(name):
    rc, _ = tmux("has-session", "-t", "=" + name, check=False)
    return rc == 0


def session_opts(name):
    _, o = tmux("display-message", "-p", "-t", "=" + name + ":",
                fmt("@ds-managed", "@ds-dir", "@ds-topic", "@ds-manager"))
    managed, directory, topic, manager = (o.rstrip("\n").split(SEP) + [""] * 4)[:4]
    return {"managed": managed == "1", "dir": directory, "topic": topic, "manager": manager}


def members(session):
    """The Claude Code sessions this skill runs in a tmux session, one per pane.

    Everything about a session is an option of its pane, so that two sessions
    can share a window. A pane without @ds-name is not one of them.
    """
    # The colon matters: without it tmux first looks for a window of that name
    # in whatever session it takes as current, and lists that session instead.
    _, o = tmux("list-panes", "-s", "-t", "=" + session + ":",
                "-F", fmt("@ds-name", "@ds-role", "@ds-claude", "@ds-mode", "@ds-prompt", "@ds-settings",
                          "@ds-started", "@ds-resumes", "pane_dead", "pane_dead_status",
                          "pane_current_command", "pane_pid", "pane_id", "@ds-exit", "@ds-crashes",
                          "window_name"))
    rows = []
    for line in o.splitlines():
        p = (line.split(SEP) + [""] * 16)[:16]
        if not p[0]:
            continue
        rows.append({
            "name": p[0], "role": p[1], "claude": p[2], "mode": p[3], "prompt": p[4], "settings": p[5],
            "started": p[6], "resumes": [x for x in p[7].split(",") if x],
            "crashes": [x for x in p[14].split(",") if x], "dead": p[8] == "1",
            "exit_status": p[13] or p[9], "command": p[10], "pid": p[11], "pane_id": p[12],
            "window": p[15], "target": "%s:%s" % (session, p[0]),
        })
    return rows


def window_names(session):
    _, o = tmux("list-windows", "-t", "=" + session, "-F", "#{window_name}")
    return o.splitlines()


def managed_sessions():
    rc, o = tmux("list-sessions", "-F", fmt("session_name", "@ds-managed"), check=False)
    if rc != 0:
        return []
    names = [l.split(SEP)[0] for l in o.splitlines() if l.split(SEP)[-1] == "1"]
    result = []
    for n in names:
        s = session_opts(n)
        s["session"] = n
        s["members"] = members(n)
        result.append(s)
    return result


def find_member(target):
    session, _, name = target.partition(":")
    if not session_exists(session):
        raise Refused("no tmux session %s" % session)
    s = session_opts(session)
    if not s["managed"]:
        raise Refused("tmux session %s was not created by this skill" % session)
    for m in members(session):
        if m["name"] == name:
            m["session"] = session
            m["dir"] = s["dir"]
            return m
    raise Refused("no session %s of this skill in tmux session %s" % (name, session))


def transcripts_dir(project_dir):
    return os.path.join(CLAUDE_HOME, "projects", re.sub(r"[^A-Za-z0-9]", "-", project_dir))


def session_titles(project_dir):
    """Map the custom title of each Claude Code session of a project to its id."""
    titles = {}
    for path in glob.glob(os.path.join(transcripts_dir(project_dir), "*.jsonl")):
        title = None
        try:
            size = os.path.getsize(path)
            with open(path, "rb") as f:
                head = f.read(1024 * 1024)
                f.seek(max(0, size - 4 * 1024 * 1024))
                tail = f.read()
            for chunk in (head, tail):
                for line in chunk.decode("utf-8", "replace").split("\n"):
                    if '"custom-title"' in line and len(line) < 4000:
                        try:
                            title = json.loads(line).get("customTitle") or title
                        except ValueError:
                            pass
        except OSError:
            continue
        if title:
            prev = titles.get(title)
            if prev is None or os.path.getmtime(path) > prev[1]:
                titles[title] = (os.path.basename(path)[:-6], os.path.getmtime(path))
    return {t: v[0] for t, v in titles.items()}


def taken_names(project_dir):
    """Names already in use: devflow sessions, sessions in tmux panes, Claude Code titles."""
    taken = {}
    try:
        for s in dashboard().get("sessions") or []:
            if s.get("name"):
                taken[s["name"]] = "a session registered with devflow"
    except Exception as e:  # the caller decides whether devflow being down matters
        taken["__devflow_error__"] = repr(e)[:200]
    rc, o = tmux("list-panes", "-a", "-F", "#{@ds-name}", check=False)
    if rc == 0:
        for n in o.split():
            taken.setdefault(n, "a session in a tmux pane")
    for t in session_titles(project_dir):
        taken.setdefault(t, "a Claude Code session of this project")
    return taken


def free_name(base, taken):
    if base not in taken:
        return base
    n = 2
    while "%s-%d" % (base, n) in taken:
        n += 1
    return "%s-%d" % (base, n)


def cmd_check(a):
    root, project, repo = project_of(a.project_dir)
    res = {"project_dir": root, "tmux_session": project, "repository": repo, "problems": []}
    rc, v = tmux("-V", check=False)
    res["tmux"] = v.strip()
    res["launcher"] = LAUNCHER
    if not launcher_ready():
        res["problems"].append(LAUNCHER_MISSING % LAUNCHER)
    try:
        d = dashboard()
        res["devflow"] = DEVFLOW_URL
        res["registered"] = repo in (d.get("projects") or [])
        if not res["registered"]:
            res["problems"].append("%s is not registered with devflow; `devflow project add %s` registers it"
                                   % (repo or "this repository", root))
    except Exception as e:
        res["devflow"] = None
        res["problems"].append("the devflow service does not answer at %s: %s" % (DEVFLOW_URL, repr(e)[:160]))
    if session_exists(project):
        s = session_opts(project)
        res["existing_tmux_session"] = "managed" if s["managed"] else "NOT created by this skill"
        if not s["managed"]:
            res["problems"].append("a tmux session named %s exists and was not created by this skill" % project)
        else:
            res["topic"], res["manager"] = s["topic"], s["manager"]
    if not res.get("topic"):
        # The name of a new control topic: the project and a random part.
        res["new_topic"] = "%s-%s" % (project, secrets.token_hex(4))
    out(res)


def cmd_names(a):
    root, project, _ = project_of(a.project_dir)
    slug = (a.slug or "default").lower()
    if not NAME_RE.match(slug):
        raise Refused("the slug must be lower-case letters, digits and hyphens: %r" % a.slug)
    taken = taken_names(root)
    res = {"slug": slug, "names": {}, "taken": {}}
    for role in ROLES:
        base = "%s-%s-%s" % (project, role, slug)
        name = free_name(base, taken)
        res["names"][role] = name
        if name != base:
            res["taken"][base] = taken[base]
    # The window a pair shares: the session names without the role.
    res["window"] = free_name("%s-%s" % (project, slug),
                              set(window_names(project)) if session_exists(project) else set())
    if "__devflow_error__" in taken:
        res["warning"] = "devflow could not be asked for its sessions: " + taken["__devflow_error__"]
    out(res)


def render_prompt(role, topic, manager):
    with open(os.path.join(SKILL_DIR, "assets", "prompt-%s.md" % role)) as f:
        text = f.read()
    if not topic:
        with open(os.path.join(SKILL_DIR, "assets", "prompt-no-peers.md")) as f:
            block = f.read()
        text = re.sub(r"<!-- peers:start -->.*?<!-- peers:end -->\n?", block, text, flags=re.S)
    text = text.replace("<!-- peers:start -->\n", "").replace("<!-- peers:end -->\n", "")
    return text.replace("{{TOPIC}}", topic).replace("{{MANAGER}}", manager)


SANDBOX_SWITCHES = {"enabled": True, "failIfUnavailable": True, "allowUnsandboxedCommands": True}


def sandbox_defaults():
    """What every engineer's sandbox allows on top of the sandbox's own
    defaults, whatever the project is written in or built with: git runs
    outside it, and the user's XDG cache, state and data directories are
    writable, except for the few places of the development environment itself."""
    cache = os.environ.get("XDG_CACHE_HOME") or "~/.cache"
    state = os.environ.get("XDG_STATE_HOME") or "~/.local/state"
    data = os.environ.get("XDG_DATA_HOME") or "~/.local/share"
    return {"excludedCommands": ["git *"],
            "filesystem": {"allowWrite": [cache, state, data],
                           "denyWrite": [os.path.join(data, "devflow"), os.path.join(state, "devflow"), STATE_DIR,
                                         os.path.join(data, "claude"), os.path.join(state, "claude")]}}


def merge_sandbox(base, extra):
    """Merge a project's additions into the sandbox settings: lists are joined,
    objects merged key by key, other values taken from the addition."""
    for k, v in extra.items():
        if isinstance(v, dict):
            merge_sandbox(base.setdefault(k, {}), v)
        elif isinstance(v, list):
            cur = base.setdefault(k, [])
            cur += [x for x in v if x not in cur]
        else:
            base[k] = v
    return base


def engineer_settings(project):
    """Sandbox settings for an engineer that runs with permission prompts bypassed.

    The sandbox is on, the session does not start without it, and a command
    leaves it only when the session asks for that on the command itself.
    Additions the user agreed to for one project live in
    <state>/<project>/sandbox-extra.json, written as the content of the
    `sandbox` settings object, and are merged into sandbox_defaults(); they
    cannot change the three switches.
    """
    sandbox = sandbox_defaults()
    extra_path = os.path.join(STATE_DIR, project, "sandbox-extra.json")
    if os.path.isfile(extra_path):
        with open(extra_path) as f:
            extra = json.load(f)
        merge_sandbox(sandbox, {k: v for k, v in extra.items() if k not in SANDBOX_SWITCHES})
    fs = sandbox.get("filesystem") or {}
    if "allowWrite" in fs:
        # A write path must exist on Linux, or the sandbox fails to start.
        fs["allowWrite"] = [v for v in fs["allowWrite"] if os.path.isdir(os.path.expanduser(v))]
    if "denyWrite" in fs:
        # A deny path that does not exist makes the sandbox put a placeholder
        # there, which can block the host from creating that directory for the
        # first time. Nothing in a missing directory can be damaged, and the
        # settings are regenerated at every planned restart, so the directory is
        # protected from the next one after it exists.
        fs["denyWrite"] = [v for v in fs["denyWrite"] if os.path.exists(os.path.expanduser(v))]
    sandbox.update(SANDBOX_SWITCHES)
    return {"sandbox": sandbox}


def launch_command(w):
    """The shell command a pane runs. A login shell gives it the user's usual PATH.

    The shell stays around the session instead of exec'ing it, so that it can
    record the exit status itself: tmux 3.4 sometimes marks a pane dead without
    ever reporting the status of the process that ran in it.
    """
    parts = ["env", "CR_CLAUDE=" + w["claude"], "DEVFLOW_URL=" + DEVFLOW_URL, LAUNCHER, w["role"]]
    if w.get("resume_id"):
        parts += ["--resume", w["resume_id"]]
    else:
        parts += ["--model", "default"]
    parts += ["--name", w["name"]]
    if w["mode"] == "bypass":
        parts += ["--dangerously-skip-permissions"]
        if w.get("settings"):
            parts += ["--settings", w["settings"]]
    else:
        parts += ["--permission-mode", "auto"]
    parts += ["--append-system-prompt-file", w["prompt"]]
    inner = ("sleep 1; " + " ".join(shlex.quote(p) for p in parts) + "; code=$?; "
             'tmux set-option -p -t "$TMUX_PANE" @ds-exit "$code" 2>/dev/null; '
             "printf '\\n[devflow-sessions] %s exited with status %s at %s\\n' "
             + shlex.quote(w["name"]) + ' "$code" "$(date \'+%Y-%m-%d %H:%M:%S\')"; exit "$code"')
    return "bash -lc " + shlex.quote(inner)


def cmd_start(a):
    root, project, _ = project_of(a.project_dir)
    if a.role not in ROLES:
        raise Refused("the role is architect or engineer")
    if not NAME_RE.match(a.name):
        raise Refused("a session name is lower-case letters, digits and hyphens: %r" % a.name)
    require_launcher()
    resume_id = ""
    if a.resume:
        # Bring back a session whose pane no longer exists (closed by hand, or
        # lost with the tmux server): the same Claude Code session in a new pane.
        rc, o = tmux("list-panes", "-a", "-F", "#{@ds-name}", check=False)
        if rc == 0 and a.name in o.split():
            raise Refused("%s still has a pane; an exited session is resumed in place with `resume`" % a.name)
        resume_id = session_titles(root).get(a.name, "")
        if not resume_id:
            raise Refused("no Claude Code session titled %s under %s" % (a.name, transcripts_dir(root)))
    else:
        taken = taken_names(root)
        if a.name in taken:
            raise Refused("the name %s is already in use by %s" % (a.name, taken[a.name]))
    exists = session_exists(project)
    # Where the pane goes: beside a session that is there, in a window that is
    # named, or in a window of its own.
    current = members(project) if exists else []
    window, anchor = a.window, None
    if a.beside:
        anchor = next((m for m in current if m["name"] == a.beside), None)
        if anchor is None:
            raise Refused("no session %s of this skill in tmux session %s to place it beside" % (a.beside, project))
        if window and window != anchor["window"]:
            raise Refused("%s is in window %s, not %s" % (a.beside, anchor["window"], window))
        window = anchor["window"]
    window = window or a.name
    if not NAME_RE.match(window):
        raise Refused("a window name is lower-case letters, digits and hyphens: %r" % window)
    if anchor is None and exists and window in window_names(project):
        inside = [m for m in current if m["window"] == window]
        if not inside:
            raise Refused("window %s of tmux session %s holds no session of this skill" % (window, project))
        anchor = inside[-1]
    if exists:
        s = session_opts(project)
        if not s["managed"]:
            raise Refused("a tmux session named %s exists and was not created by this skill" % project)
        topic, manager = s["topic"], s["manager"]
        if a.manager and manager and a.manager != manager:
            raise Refused("tmux session %s records %s as the address to trust, not %s" % (project, manager, a.manager))
        topic = topic or a.topic or ""
        manager = manager or a.manager or ""
        if a.topic and a.manager and not s["topic"] and not s["manager"]:
            for k, v in (("@ds-topic", topic), ("@ds-manager", manager)):
                tmux("set-option", "-t", "=" + project + ":", k, v)
    else:
        topic, manager = a.topic or "", a.manager or ""
    if bool(topic) != bool(manager):
        raise Refused("give both --topic and --manager, or neither when peers is not available")

    state = os.path.join(STATE_DIR, project)
    os.makedirs(state, mode=0o700, exist_ok=True)
    prompt_path = os.path.join(state, a.name + ".prompt.md")
    with open(prompt_path, "w") as f:
        f.write(render_prompt(a.role, topic, manager))
    mode = "bypass" if a.role == "engineer" else "auto"
    settings_path = ""
    if mode == "bypass":
        settings_path = os.path.join(state, a.name + ".settings.json")
        with open(settings_path, "w") as f:
            json.dump(engineer_settings(project), f, indent=1)
    w = {"name": a.name, "role": a.role, "claude": a.claude, "mode": mode,
         "prompt": prompt_path, "settings": settings_path, "resume_id": resume_id}
    command = launch_command(w)
    new_pane = ("-d", "-P", "-F", "#{pane_id}")
    if not exists:
        _, o = tmux("new-session", *new_pane, "-s", project, "-n", window, "-x", WIDTH, "-y", HEIGHT,
                    "-c", root, command)
        for k, v in (("@ds-managed", "1"), ("@ds-dir", root), ("@ds-topic", topic), ("@ds-manager", manager)):
            tmux("set-option", "-t", "=" + project + ":", k, v)
        placed = "new tmux session"
    elif anchor is None:
        _, o = tmux("new-window", *new_pane, "-t", "=" + project + ":", "-n", window, "-c", root, command)
        placed = "new window"
    else:
        _, o = tmux("split-window", *new_pane, "-h" if a.split == "right" else "-v", "-t", anchor["pane_id"],
                    "-c", root, command)
        placed = "%s %s" % ("right of" if a.split == "right" else "below", anchor["name"])
    pane_id = o.strip()
    if anchor is None:
        # A new window takes the size of the most recently active terminal of
        # the whole tmux server, also one attached to another tmux session,
        # whatever size was asked for. Set the size once, then drop the manual
        # policy that resize-window leaves behind, so that the window follows a
        # terminal that attaches to its own session later.
        tmux("resize-window", "-t", pane_id, "-x", WIDTH, "-y", HEIGHT, check=False)
        tmux("set-option", "-w", "-u", "-t", pane_id, "window-size", check=False)
        # A window's panes stay after their session exits, and the window keeps the name it was given.
        for k, v in (("remain-on-exit", "on"), ("automatic-rename", "off"), ("allow-rename", "off")):
            tmux("set-option", "-w", "-t", pane_id, k, v)
    # The pane keeps its own copy of remain-on-exit: the user may move it to a
    # window this script did not create, and it must still stay after its
    # session exits, or the exit could be neither seen nor resumed.
    tmux("set-option", "-p", "-t", pane_id, "remain-on-exit", "on")
    for k, v in (("@ds-name", a.name), ("@ds-role", a.role), ("@ds-claude", a.claude), ("@ds-mode", mode),
                 ("@ds-prompt", prompt_path), ("@ds-settings", settings_path),
                 ("@ds-started", str(int(time.time()))), ("@ds-resumes", ""), ("@ds-crashes", ""),
                 ("@ds-exit", "")):
        tmux("set-option", "-p", "-t", pane_id, k, v)
    out({"started": "%s:%s" % (project, a.name), "role": a.role, "mode": mode, "claude": a.claude,
         "window": window, "placed": placed, "pane": pane_id, "resumed_session": resume_id or None,
         "topic": topic, "manager": manager, "prompt_file": prompt_path, "settings_file": settings_path,
         "attach": "tmux attach -t %s" % project})


def cmd_list(a):
    out({"sessions": managed_sessions()})


def cmd_screen(a):
    m = find_member(a.target)
    _, text = tmux("capture-pane", "-p", "-t", m["pane_id"])
    lines = [l.rstrip() for l in text.split("\n")]
    while lines and not lines[-1]:
        lines.pop()
    print("\n".join(lines[-a.lines:]))


def cmd_keys(a):
    m = find_member(a.target)
    for k in a.keys:
        tmux("send-keys", "-t", m["pane_id"], k)
        time.sleep(0.15)
    out({"sent": a.keys, "to": a.target})


def type_line(pane_id, text):
    tmux("send-keys", "-l", "-t", pane_id, text)
    time.sleep(0.3)
    tmux("send-keys", "-t", pane_id, "Enter")


def cmd_say(a):
    m = find_member(a.target)
    type_line(m["pane_id"], a.text)
    out({"typed": len(a.text), "to": a.target})


def cmd_resume(a):
    w = find_member(a.target)
    if not w["dead"]:
        raise Refused("%s is still running; for a restart the user arranged, have it exit first" % a.target)
    now = int(time.time())
    # Only unexpected exits count towards the loop guard: a restart the user
    # arranged says nothing about whether the session keeps crashing.
    crashes = [int(x) for x in w["crashes"] if x.isdigit() and now - int(x) < RESUME_WINDOW]
    if crashes and not (a.again or a.planned):
        raise Refused("%s exited again %d s after it was last brought back from an unexpected exit; "
                      "report this instead of resuming" % (a.target, now - max(crashes)))
    require_launcher()
    sid = session_titles(w["dir"]).get(w["name"])
    if not sid:
        raise Refused("no Claude Code session titled %s under %s" % (w["name"], transcripts_dir(w["dir"])))
    w["resume_id"] = sid
    # A restart the user arranged is when a project's sandbox additions reach
    # the session. A recovery from an unexpected exit changes no setting.
    refreshed = False
    if a.planned and w["settings"]:
        with open(w["settings"], "w") as f:
            json.dump(engineer_settings(a.target.split(":", 1)[0]), f, indent=1)
        refreshed = True
    pid = w["pane_id"]
    _, last = tmux("capture-pane", "-p", "-t", pid)
    tmux("set-option", "-p", "-t", pid, "@ds-exit", "")
    tmux("respawn-pane", "-k", "-t", pid, "-c", w["dir"], launch_command(w))
    resumes = [int(x) for x in w["resumes"] if x.isdigit()]
    tmux("set-option", "-p", "-t", pid, "@ds-resumes", ",".join(str(x) for x in (resumes + [now])[-5:]))
    if not a.planned:
        tmux("set-option", "-p", "-t", pid, "@ds-crashes", ",".join(str(x) for x in (crashes + [now])[-5:]))
    out({"resumed": a.target, "planned": bool(a.planned), "settings_refreshed": refreshed,
         "session_id": sid, "exit_status": w["exit_status"],
         "last_screen": [l.rstrip() for l in last.split("\n") if l.strip()][-25:]})


def cmd_close(a):
    m = find_member(a.target)
    tmux("kill-pane", "-t", m["pane_id"])
    out({"closed": a.target, "was_running": not m["dead"]})


def cmd_note(a):
    """Record the peers topic and the trusted address on a managed tmux session."""
    if not session_exists(a.session) or not session_opts(a.session)["managed"]:
        raise Refused("no managed tmux session %s" % a.session)
    tmux("set-option", "-t", "=" + a.session + ":", "@ds-topic", a.topic)
    tmux("set-option", "-t", "=" + a.session + ":", "@ds-manager", a.manager)
    out(session_opts(a.session))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("check", help="what is in place for a project and what is missing")
    p.add_argument("--project-dir", default=os.getcwd())
    p.set_defaults(fn=cmd_check)

    p = sub.add_parser("names", help="default session names for a slug, checked against names in use")
    p.add_argument("--project-dir", default=os.getcwd())
    p.add_argument("--slug", default="default")
    p.set_defaults(fn=cmd_names)

    p = sub.add_parser("start", help="start one session in a pane: a window of its own unless a place is given")
    p.add_argument("--project-dir", default=os.getcwd())
    p.add_argument("--role", required=True)
    p.add_argument("--name", required=True)
    p.add_argument("--claude", default="claude", help="the command cr.sh runs, without arguments")
    p.add_argument("--topic", default="", help="the peers control topic; omit when peers is not available")
    p.add_argument("--manager", default="", help="the peers sender address the session is to trust")
    p.add_argument("--window", default="",
                   help="the window to put it in: created when it is not there, split when it is; "
                        "default: a window named after the session")
    p.add_argument("--beside", default="",
                   help="the session whose pane is split to make room; default: the last one in the window")
    p.add_argument("--split", choices=("right", "below"), default="right",
                   help="where the new pane goes when a pane is split")
    p.add_argument("--resume", action="store_true",
                   help="the session exists and its pane is gone: resume it by its name in a new pane")
    p.set_defaults(fn=cmd_start)

    p = sub.add_parser("list", help="every managed tmux session and the sessions in it")
    p.set_defaults(fn=cmd_list)

    p = sub.add_parser("screen", help="print what a session's pane shows")
    p.add_argument("target", help="<tmux session>:<session name>")
    p.add_argument("--lines", type=int, default=45)
    p.set_defaults(fn=cmd_screen)

    p = sub.add_parser("keys", help="press keys in a session's pane, by tmux key name: Enter Escape Up Down Tab 1 2 ...")
    p.add_argument("target")
    p.add_argument("keys", nargs="+")
    p.set_defaults(fn=cmd_keys)

    p = sub.add_parser("say", help="type a line into a session's input box and press Enter")
    p.add_argument("target")
    p.add_argument("--text", required=True)
    p.set_defaults(fn=cmd_say)

    p = sub.add_parser("resume", help="bring a session that exited back in its pane")
    p.add_argument("target")
    p.add_argument("--planned", action="store_true",
                   help="this is a restart the user arranged, not a recovery from an unexpected exit")
    p.add_argument("--again", action="store_true", help="resume although it exited again within minutes")
    p.set_defaults(fn=cmd_resume)

    p = sub.add_parser("close", help="remove a session's pane; only when the user says so")
    p.add_argument("target")
    p.set_defaults(fn=cmd_close)

    p = sub.add_parser("note", help="record the control topic and trusted address on a tmux session")
    p.add_argument("session")
    p.add_argument("--topic", required=True)
    p.add_argument("--manager", required=True)
    p.set_defaults(fn=cmd_note)

    a = ap.parse_args()
    try:
        a.fn(a)
    except Refused as e:
        print(json.dumps({"refused": str(e)}, ensure_ascii=False), file=sys.stderr)
        sys.exit(3)
    except (RuntimeError, subprocess.TimeoutExpired, OSError) as e:
        print(json.dumps({"failed": repr(e)[:400]}, ensure_ascii=False), file=sys.stderr)
        sys.exit(4)


if __name__ == "__main__":
    main()

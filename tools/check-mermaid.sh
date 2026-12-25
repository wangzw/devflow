#!/usr/bin/env bash
# Check that every Mermaid diagram in Markdown files under the given directories parses and renders.
# Usage: tools/check-mermaid.sh [-j jobs] directory...
# The job count can also be set with CHECK_MERMAID_JOBS; the default is the number of CPUs.
# Temporary files live in a directory under .workflow/tmp/ of the checkout containing this
# script, whatever TMPDIR is; it is removed on every exit. mmdc runs in that directory with a
# relative TMPDIR: the browser binds a socket under TMPDIR, and an absolute path in a worktree
# is longer than the socket path limit allows. XDG_CONFIG_HOME points into the directory too,
# so the browser's crash report database does not go to ~/.config.
set -euo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)
tmp_base=$root/.workflow/tmp

if ! mkdir -p -- "$tmp_base"; then
  echo "Cannot create $tmp_base" >&2
  exit 1
fi
out=$(mktemp -d "$tmp_base/devflow-check-mermaid.XXXXXX") || {
  echo "Cannot create the temporary directory under $tmp_base" >&2
  exit 1
}
checker=""

cleanup() {
  local status=$?
  if [ -z "$out" ] || [[ $out != "$tmp_base"/?* || $out == */../* ]]; then
    echo "Not removing the temporary directory '$out': it is not under $tmp_base/" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$out"; then
    echo "Cannot remove the temporary directory '$out'" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
interrupt() {
  if [ -n "$checker" ]; then
    kill -TERM "$checker" 2>/dev/null || true
    wait "$checker" 2>/dev/null || true
  fi
  exit 1
}
trap cleanup EXIT
trap interrupt INT TERM HUP

python3 -I - "$out" "$@" <<'PY' &
import concurrent.futures
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import threading

USAGE = "Usage: tools/check-mermaid.sh [-j jobs] directory..."

out_dir = sys.argv[1]
argv = sys.argv[2:]

jobs_spec = os.environ.get("CHECK_MERMAID_JOBS", "").strip()
dirs = []
i = 0
while i < len(argv):
    arg = argv[i]
    if arg in ("-h", "--help"):
        print(USAGE)
        sys.exit(0)
    if arg in ("-j", "--jobs"):
        if i + 1 >= len(argv):
            print(f"{arg} requires a job count\n{USAGE}", file=sys.stderr)
            sys.exit(2)
        jobs_spec = argv[i + 1]
        i += 2
    elif arg.startswith("--jobs="):
        jobs_spec = arg.split("=", 1)[1]
        i += 1
    elif arg.startswith("-") and arg != "-":
        print(f"Unknown argument: {arg}\n{USAGE}", file=sys.stderr)
        sys.exit(2)
    else:
        dirs.append(arg)
        i += 1

if not dirs:
    print(USAGE, file=sys.stderr)
    sys.exit(2)

if jobs_spec:
    try:
        jobs = int(jobs_spec)
    except ValueError:
        jobs = 0
    if jobs <= 0:
        print(f"Job count must be a positive integer: {jobs_spec}", file=sys.stderr)
        sys.exit(2)
else:
    jobs = os.cpu_count() or 1

for directory in dirs:
    if not os.path.isdir(directory):
        print(f"Directory not found: {directory}", file=sys.stderr)
        sys.exit(2)

mmdc = shutil.which("mmdc")
if not mmdc:
    print("mmdc not found; install mermaid-cli first.", file=sys.stderr)
    sys.exit(1)

browser = os.environ.get("PUPPETEER_EXECUTABLE_PATH", "").strip()
if browser and not os.access(browser, os.X_OK):
    print(f"PUPPETEER_EXECUTABLE_PATH is not an executable file: {browser}", file=sys.stderr)
    sys.exit(2)

mmdc_args = [os.path.abspath(mmdc)]
ci = os.environ.get("CI", "").strip()
if ci and ci.lower() != "false":
    # GitHub's Ubuntu images restrict user namespaces with AppArmor, so Chromium's
    # sandbox cannot start there; pass --no-sandbox only in CI and keep the default
    # sandbox configuration locally.
    puppeteer_config = os.path.join(out_dir, "puppeteer-config.json")
    with open(puppeteer_config, "w", encoding="utf-8") as f:
        json.dump({"args": ["--no-sandbox"]}, f)
    mmdc_args += ["-p", puppeteer_config]

FENCE_OPEN = re.compile(r"^([ \t]*)(`{3,}|~{3,})(.*)$")
FENCE_CLOSE = re.compile(r"^[ \t]*(`{3,}|~{3,})[ \t]*$")


def extract_blocks(path):
    with open(path, encoding="utf-8") as f:
        text = f.read()
    lines = text.splitlines(keepends=True)
    blocks = []
    i = 0
    while i < len(lines):
        stripped = lines[i].rstrip("\r\n")
        match = FENCE_OPEN.match(stripped)
        if not match:
            i += 1
            continue
        indent = match.group(1)
        fence = match.group(2)
        info = match.group(3).strip()
        start_line = i + 1
        j = i + 1
        body = []
        while j < len(lines):
            closing = FENCE_CLOSE.match(lines[j].rstrip("\r\n"))
            if (
                closing
                and closing.group(1)[0] == fence[0]
                and len(closing.group(1)) >= len(fence)
            ):
                break
            body.append(lines[j])
            j += 1
        if info == "mermaid":
            if indent:
                body = [
                    line[len(indent):] if line.startswith(indent) else line
                    for line in body
                ]
            blocks.append(
                {
                    "index": len(blocks) + 1,
                    "line": start_line,
                    "body": "".join(body),
                }
            )
        i = j + 1
    return blocks


paths = []
seen = set()
for directory in dirs:
    for root, subdirs, names in os.walk(directory):
        subdirs.sort()
        for name in sorted(names):
            if not name.lower().endswith((".md", ".markdown")):
                continue
            path = os.path.join(root, name)
            key = os.path.realpath(path)
            if key in seen:
                continue
            seen.add(key)
            paths.append(path)

targets = []
total = 0
for path in paths:
    try:
        blocks = extract_blocks(path)
    except (OSError, UnicodeError) as exc:
        print(f"Failed to read Markdown file: {path}: {exc}", file=sys.stderr)
        sys.exit(1)
    if blocks:
        targets.append((path, blocks))
        total += len(blocks)

if total == 0:
    print(f"No Mermaid diagrams found: {', '.join(dirs)}", file=sys.stderr)
    sys.exit(1)


def summarize(result):
    text = (result.stderr or result.stdout or "").strip()
    if not text:
        return f"mmdc exited with code {result.returncode}"
    lines = text.splitlines()
    shown = "\n".join(lines[:30])
    if len(lines) > 30:
        shown += "\n..."
    return shown


# Not "tmp": a process whose current directory is / would resolve that to /tmp.
MMDC_TMPDIR = "devflow-mmdc-tmp"
os.makedirs(os.path.join(out_dir, MMDC_TMPDIR), exist_ok=True)
mmdc_env = {k: v for k, v in os.environ.items() if k != "PUPPETEER_TMP_DIR"}
for name in ("PUPPETEER_EXECUTABLE_PATH", "PUPPETEER_CACHE_DIR"):
    if mmdc_env.get(name, "").strip():
        mmdc_env[name] = os.path.abspath(mmdc_env[name].strip())
mmdc_env["TMPDIR"] = MMDC_TMPDIR
mmdc_env["XDG_CONFIG_HOME"] = os.path.join(out_dir, "xdg-config")

running = set()
running_lock = threading.Lock()
interrupted = threading.Event()


def run_mmdc(args):
    """Runs mmdc in a session of its own, so that an interrupt can signal its process group.
    puppeteer starts the browser detached, in a group of its own that this group does not
    include; the browser ends through the TERM handling of puppeteer inside mmdc."""
    with running_lock:
        if interrupted.is_set():
            raise OSError("interrupted")
        proc = subprocess.Popen(
            args,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            start_new_session=True,
            cwd=out_dir,
            env=mmdc_env,
        )
        running.add(proc)
    try:
        stdout, stderr = proc.communicate()
    finally:
        with running_lock:
            running.discard(proc)
    return subprocess.CompletedProcess(args, proc.returncode, stdout, stderr)


def interrupt(signum, frame):
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, signal.SIG_IGN)
    interrupted.set()
    with running_lock:
        procs = list(running)
    for proc in procs:
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except OSError:
            pass
    for proc in procs:
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            # An mmdc killed without handling TERM leaves its browser running.
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                pass
            proc.wait()
    os._exit(1)


for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
    signal.signal(signum, interrupt)


def render_block(path, block, work):
    source = os.path.join(work, f"diagram-{block['index']}.mmd")
    target = os.path.join(work, f"diagram-{block['index']}.svg")
    body = block["body"]
    with open(source, "w", encoding="utf-8") as f:
        f.write(body if body.endswith("\n") else body + "\n")
    result = run_mmdc([*mmdc_args, "-i", source, "-o", target, "-q"])
    if result.returncode != 0:
        return [
            f"{path}: diagram {block['index']} (line {block['line']}) failed to render\n{summarize(result)}"
        ]
    return []


def render_file(path, blocks, file_no):
    work = os.path.join(out_dir, f"file-{file_no}")
    os.makedirs(work, exist_ok=True)

    errors = []
    for block in blocks:
        if not block["body"].strip():
            # mmdc does not report an error for some empty diagrams, but the output
            # is blank, so check for them separately.
            errors.append(
                f"{path}: diagram {block['index']} has an empty body (line {block['line']})"
            )

    if errors:
        for block in blocks:
            if block["body"].strip():
                errors.extend(render_block(path, block, work))
        return errors

    output = os.path.join(work, "out.md")
    result = run_mmdc([*mmdc_args, "-i", os.path.abspath(path), "-o", output, "-a", work, "-j", "1", "-q"])
    rendered = []
    if result.returncode == 0:
        rendered = [
            name
            for name in os.listdir(work)
            if re.fullmatch(r"out-\d+\.svg", name)
        ]
        if len(rendered) == len(blocks):
            return []

    # When file-level rendering fails or the rendered diagram count is wrong,
    # render each diagram separately to locate the exact file and diagram.
    for block in blocks:
        errors.extend(render_block(path, block, work))
    if not errors:
        if result.returncode != 0:
            errors.append(f"{path}: rendering failed\n{summarize(result)}")
        else:
            errors.append(
                f"{path}: rendered {len(rendered)} diagrams, expected {len(blocks)}"
            )
    return errors


def check_target(item):
    file_no, (path, blocks) = item
    try:
        return render_file(path, blocks, file_no)
    except OSError as exc:
        return [f"{path}: check failed: {exc}"]


errors = []
with concurrent.futures.ThreadPoolExecutor(
    max_workers=min(jobs, len(targets))
) as pool:
    futures = [
        pool.submit(check_target, (file_no, target))
        for file_no, target in enumerate(targets, 1)
    ]
    for future in futures:
        errors.extend(future.result())

if errors:
    print(f"Found {len(errors)} Mermaid diagram problem(s):", file=sys.stderr)
    for error in errors:
        print(error, file=sys.stderr)
        print(file=sys.stderr)
    sys.exit(1)

print(f"Checked {total} Mermaid diagrams in {len(targets)} files, all passed.")
PY
checker=$!
wait "$checker"

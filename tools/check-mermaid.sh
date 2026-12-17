#!/usr/bin/env bash
# Check that every Mermaid diagram in Markdown files under the given directories parses and renders.
# Usage: tools/check-mermaid.sh [-j jobs] directory...
# The job count can also be set with CHECK_MERMAID_JOBS; the default is the number of CPUs.
set -euo pipefail

out=$(mktemp -d "${TMPDIR:-/tmp}/devflow-check-mermaid.XXXXXX")

exec python3 -I - "$out" "$@" <<'PY'
import concurrent.futures
import json
import os
import re
import shutil
import subprocess
import sys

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

mmdc_args = [mmdc]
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
    print(f"Output directory: {out_dir}", file=sys.stderr)
    sys.exit(1)


def summarize(result):
    text = (result.stderr or result.stdout or "").strip()
    if not text:
        return f"mmdc exited with code {result.returncode}"
    lines = text.splitlines()
    shown = "\n".join(lines[:10])
    if len(lines) > 10:
        shown += "\n..."
    return shown


def render_block(path, block, work):
    source = os.path.join(work, f"diagram-{block['index']}.mmd")
    target = os.path.join(work, f"diagram-{block['index']}.svg")
    body = block["body"]
    with open(source, "w", encoding="utf-8") as f:
        f.write(body if body.endswith("\n") else body + "\n")
    result = subprocess.run(
        [*mmdc_args, "-i", source, "-o", target, "-q"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    if result.returncode != 0:
        return [
            f"{path}: diagram {block['index']} failed to render\n{summarize(result)}"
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
    result = subprocess.run(
        [*mmdc_args, "-i", path, "-o", output, "-a", work, "-j", "1", "-q"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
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
    print(f"Output directory: {out_dir}", file=sys.stderr)
    sys.exit(1)

print(f"Checked {total} Mermaid diagrams in {len(targets)} files, all passed.")
print(f"Output directory: {out_dir}")
PY

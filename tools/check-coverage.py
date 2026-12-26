#!/usr/bin/env python3
"""Check that PRD requirement ids and the design document coverage mapping table match one to one."""

import json
import re
import sys
from collections import Counter
from pathlib import Path

PRD_DIR = Path("docs/prd/features")
COVERAGE_DOC = Path("docs/design/modules/design-testing.md")
CONFIG_FILE = Path(__file__).resolve().parent / "testdata" / "check-coverage" / "config.json"

with CONFIG_FILE.open(encoding="utf-8") as config_file:
    COVERAGE_HEADING = json.load(config_file)["coverage_heading"]

REQ_PATTERN = r"REQ-[A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)*-\d+"
PRD_HEADING_RE = re.compile(rf"^###[ \t]+({REQ_PATTERN})[ \t]*$")
COVERAGE_HEADING_RE = re.compile(
    r"^ {0,3}###[ \t]+" + re.escape(COVERAGE_HEADING) + r"[ \t]*$"
)
ATX_HEADING_RE = re.compile(r"^ {0,3}(#{1,6})(?:[ \t]+.*|[ \t]*)$")
TABLE_SEPARATOR_RE = re.compile(r"^[\s|:-]+$")
REQ_RE = re.compile(rf"(?<![A-Za-z0-9_-]){REQ_PATTERN}(?![A-Za-z0-9_-])")
REQ_TOKEN_START_RE = re.compile(r"(?<![A-Za-z0-9_])REQ-", re.IGNORECASE)
CELL_SEPARATORS_RE = re.compile(r"[\s、,，;；`]+")
FENCE_OPEN_RE = re.compile(r"^( {0,3})(`{3,}|~{3,})(.*)$")
SETEXT_UNDERLINE_RE = re.compile(r"^ {0,3}(?:=+|-+)[ \t]*$")
LIST_ITEM_REQ_RE = re.compile(r"^(?:[-+*]|\d{1,9}[.)])[ \t]+(?:\*\*|`|\[)?REQ-", re.IGNORECASE)
BLOCKQUOTE_RE = re.compile(r"^>")


def read_lines(path):
    return path.read_text(encoding="utf-8").splitlines()


def strip_line_comments(raw, in_comment):
    """Remove HTML comments from one line, ignoring markers inside code spans."""
    out = []
    i = 0
    length = len(raw)
    while i < length:
        if in_comment:
            end = raw.find("-->", i)
            if end < 0:
                return "".join(out), True
            in_comment = False
            i = end + 3
            continue
        if raw[i] == "`":
            run_end = i
            while run_end < length and raw[run_end] == "`":
                run_end += 1
            run = run_end - i
            close = None
            scan = run_end
            while scan < length:
                if raw[scan] == "`":
                    close_end = scan
                    while close_end < length and raw[close_end] == "`":
                        close_end += 1
                    if close_end - scan == run:
                        close = close_end
                        break
                    scan = close_end
                else:
                    scan += 1
            if close is None:
                out.append(raw[i:run_end])
                i = run_end
            else:
                out.append(raw[i:close])
                i = close
            continue
        if raw.startswith("<!--", i):
            out.append(" ")
            in_comment = True
            i += 4
            continue
        next_tick = raw.find("`", i)
        next_comment = raw.find("<!--", i)
        candidates = [pos for pos in (next_tick, next_comment) if pos >= 0]
        if not candidates:
            out.append(raw[i:])
            break
        next_pos = min(candidates)
        out.append(raw[i:next_pos])
        i = next_pos
    return "".join(out), in_comment


def scan_markdown(lines):
    """Return non-fence lines with HTML comments stripped and unclosed fences."""
    entries = []
    fence_errors = []
    fence = None
    in_comment = False
    for lineno, raw in enumerate(lines, 1):
        if fence is not None:
            if fence[0].match(raw):
                fence = None
            continue
        text, in_comment = strip_line_comments(raw, in_comment)
        opener = FENCE_OPEN_RE.match(text)
        if opener:
            marker = opener.group(2)
            info = opener.group(3)
            if not (marker[0] == "`" and "`" in info):
                closer = re.compile(
                    rf"^ {{0,3}}{re.escape(marker[0])}"
                    rf"{{{len(marker)},}}[ \t]*$"
                )
                fence = (closer, lineno, text)
                continue
        entries.append((lineno, text))
    if fence is not None:
        _, opening_line, opening_text = fence
        fence_errors.append((opening_line, opening_text.strip()))
    return entries, fence_errors


def split_table_cells(line):
    text = line.strip()
    if text.startswith("|"):
        text = text[1:]
    if text.endswith("|"):
        text = text[:-1]
    return [cell.strip() for cell in text.split("|")]


def is_block_requirement_attempt(line, next_line):
    """Whether the line sits where a requirement heading is expected."""
    stripped = line.lstrip(" \t")
    if stripped.startswith("#"):
        return True
    if LIST_ITEM_REQ_RE.match(stripped):
        return True
    if BLOCKQUOTE_RE.match(stripped):
        return True
    if REQ_TOKEN_START_RE.match(stripped):
        return True
    if next_line is not None and SETEXT_UNDERLINE_RE.match(next_line):
        return True
    return False


def is_prose_reference(line, found):
    """Whether the line is prose whose REQ- tokens all name defined ids."""
    ids = REQ_RE.findall(line)
    remainder = REQ_RE.sub("", line)
    if REQ_TOKEN_START_RE.search(remainder):
        return False
    if not ids:
        return False
    return all(req in found for req in ids)


def collect_prd_requirements(root):
    prd_dir = root / PRD_DIR
    if not prd_dir.is_dir():
        return set(), [], [f"Requirements directory not found: {PRD_DIR}"]

    duplicate_errors = []
    parse_errors = []
    pending = []
    found = {}
    paths = sorted(
        prd_dir.rglob("*.md"), key=lambda path: path.relative_to(root).as_posix()
    )

    for path in paths:
        rel = path.relative_to(root)
        entries, fence_errors = scan_markdown(read_lines(path))
        for lineno, opening_text in fence_errors:
            parse_errors.append(
                f"{rel}:{lineno} unterminated code fence: {opening_text}"
            )
        for index, (lineno, line) in enumerate(entries):
            if not line.strip():
                continue
            if not REQ_TOKEN_START_RE.search(line):
                continue
            match = PRD_HEADING_RE.match(line)
            if match:
                req = match.group(1)
                if req in found:
                    first = found[req]
                    duplicate_errors.append(
                        f"Duplicate PRD requirement {req}: {first[0]}:{first[1]} and {rel}:{lineno}"
                    )
                else:
                    found[req] = (str(rel), lineno)
                continue
            next_line = None
            if index + 1 < len(entries):
                next_lineno, next_text = entries[index + 1]
                if next_lineno == lineno + 1:
                    next_line = next_text
            pending.append((str(rel), lineno, line, next_line))

    for rel, lineno, line, next_line in pending:
        if (not is_block_requirement_attempt(line, next_line)
                and is_prose_reference(line, found)):
            continue
        parse_errors.append(
            f"{rel}:{lineno} requirement heading cannot be parsed: {line.strip()}"
        )
    return set(found), duplicate_errors, parse_errors


def collect_coverage_requirements(root):
    doc = root / COVERAGE_DOC
    if not doc.is_file():
        return [], [f"Coverage mapping document not found: {COVERAGE_DOC}"]

    entries, fence_errors = scan_markdown(read_lines(doc))
    doc_errors = [
        f"{COVERAGE_DOC}:{lineno} unterminated code fence: {opening_text}"
        for lineno, opening_text in fence_errors
    ]

    heading_lines = [
        lineno
        for lineno, line in entries
        if COVERAGE_HEADING_RE.match(line)
    ]
    if not heading_lines:
        return [], doc_errors + [
            f'No "### {COVERAGE_HEADING}" section found in {COVERAGE_DOC}'
        ]
    if len(heading_lines) > 1:
        lines = ", ".join(str(lineno) for lineno in heading_lines)
        return [], doc_errors + [
            f'The "### {COVERAGE_HEADING}" section appears {len(heading_lines)} times in {COVERAGE_DOC}: lines {lines}'
        ]

    in_section = False
    row_count = 0
    occurrences = []
    parse_errors = []

    for lineno, line in entries:
        if not in_section:
            if COVERAGE_HEADING_RE.match(line):
                in_section = True
            continue
        heading = ATX_HEADING_RE.match(line)
        if heading:
            if len(heading.group(1)) <= 3:
                break
            if REQ_TOKEN_START_RE.search(line):
                parse_errors.append(
                    f"{COVERAGE_DOC}:{lineno} cannot parse line in coverage mapping section: "
                    f"{line.strip()}"
                )
            continue
        if "|" in line and not TABLE_SEPARATOR_RE.match(line):
            row_count += 1
            row_bad = False
            for cell in split_table_cells(line):
                ids = REQ_RE.findall(cell)
                occurrences.extend((req, lineno) for req in ids)
                remainder = CELL_SEPARATORS_RE.sub("", REQ_RE.sub("", cell))
                if remainder and REQ_TOKEN_START_RE.search(remainder):
                    row_bad = True
            if row_bad:
                parse_errors.append(
                    f"{COVERAGE_DOC}:{lineno} cannot parse row in coverage mapping table: "
                    f"{line.strip()}"
                )
            continue
        if REQ_TOKEN_START_RE.search(line):
            parse_errors.append(
                f"{COVERAGE_DOC}:{lineno} cannot parse line in coverage mapping section: "
                f"{line.strip()}"
            )

    if row_count == 0:
        return [], doc_errors + parse_errors + [
            f"No table in the coverage mapping section of {COVERAGE_DOC}"
        ]
    return occurrences, doc_errors + parse_errors


def check(root):
    prd_set, duplicate_errors, prd_parse_errors = collect_prd_requirements(root)
    occurrences, doc_errors = collect_coverage_requirements(root)

    errors = duplicate_errors + prd_parse_errors + doc_errors
    if errors:
        return None, errors, 2 if duplicate_errors else 1

    if not prd_set and not occurrences:
        return None, ["Neither PRD nor coverage table contains any requirement id"], 1

    table_counts = Counter(req for req, _ in occurrences)
    table_set = set(table_counts)
    table_lines = {}
    for req, lineno in occurrences:
        table_lines.setdefault(req, []).append(lineno)

    missing = sorted(prd_set - table_set)
    duplicates = sorted(req for req, count in table_counts.items() if count > 1)
    unknown = sorted(table_set - prd_set)

    problems = []
    if missing:
        problems.append(("missing coverage", missing))
    if duplicates:
        problems.append(("duplicates", duplicates))
    if unknown:
        problems.append(("in table but not defined in PRD", unknown))

    return {
        "prd_count": len(prd_set),
        "table_count": len(occurrences),
        "duplicates": duplicates,
        "table_lines": table_lines,
        "problems": problems,
    }, [], 1


def main():
    root = Path(__file__).resolve().parent.parent
    result, errors, exit_code = check(root)
    if errors:
        print("Coverage check failed:", file=sys.stderr)
        for error in errors:
            print(f"  - {error}", file=sys.stderr)
        return exit_code

    if not result["problems"]:
        print(
            f"Coverage check passed: all {result['prd_count']} requirements are covered and appear exactly once."
        )
        return 0

    print("Coverage check failed:", file=sys.stderr)
    for label, ids in result["problems"]:
        print(f"{label}: ", file=sys.stderr)
        for req in ids:
            if label == "duplicates":
                occurrences = result["table_lines"][req]
                lines = ", ".join(
                    str(no) for no in sorted(set(occurrences))
                )
                print(
                    f"  - {req} (appears {len(occurrences)} times in the coverage table, "
                    f"lines {lines})",
                    file=sys.stderr,
                )
            else:
                print(f"  - {req}", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())

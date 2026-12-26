#!/usr/bin/env python3
"""Check that Go test shards and CI test targets cover every runnable test exactly once.

Test-name shards select exact top-level test names with -run, while the L2 rest shards
select disjoint package lists. This guard reads the Makefile and CI workflow, discovers
every runnable test in each test-name sharded package, and fails if a test is missing
from the shards, assigned twice, or unknown to the package; it also fails if the L2
rest package shards do not partition every rest package exactly once, and the scenario
package shards do not partition every scenarios package exactly once.

Supported CI workflow YAML subset
---------------------------------
The workflow parser is a deliberately small, indentation-aware reader rather than a
general YAML parser. Anything outside the subset below fails the guard instead of
being silently skipped:

- Only spaces are accepted for indentation; tabs are rejected.
- Top-level keys are limited to name, on, permissions, concurrency, and jobs. The
  preamble keys are not otherwise inspected. jobs: must be the last top-level
  section, and its value must be a block mapping rather than an inline value.
- Job IDs are mapping keys at two spaces. Job properties at four spaces are limited
  to name, runs-on, timeout-minutes, needs, if, strategy, and steps. The scalar
  properties (name, runs-on, timeout-minutes, if) take one non-empty single-line
  value; the block properties are needs (a sequence at six spaces), strategy
  (fail-fast plus matrix.target, a sequence at ten spaces), and steps.
- Each step starts at six spaces with "- " and accepts properties at eight spaces:
  name, uses, run, env, with, if, and id. Every step must have a name. name, uses,
  if, and id are single-line scalars. env is a mapping at ten spaces with single-line
  values; a step may have at most one env block, and duplicate env keys are rejected.
  with is a mapping at ten spaces; a step may have at most one with block, duplicate
  with keys are rejected, and a with value may be a block scalar ("|", "|-", ">",
  ">-") with content indented more than ten spaces. run is either a single-line
  scalar or a block scalar ("|", "|-", ">", ">-") with content indented to at least
  ten spaces. A single-line run may be plain or a simple single- or double-quoted
  YAML scalar; quoted run scalars are decoded before shell scanning (single-quote
  doubling and the escapes \\, \", \n, \r, \t are supported, other escapes fail).
- Comments and blank lines are ignored where YAML comments are expected: full-line
  comments and trailing comments on single-line property values and sequence entries
  (outside quotes, or after a quoted scalar) are stripped. Comments inside block
  scalar content are preserved. Inline comments on mapping keys and YAML
  anchors/aliases are not supported.
- Shell scripts in run: steps are scanned with a small shell lexer that understands
  quoting, comments, line continuations, heredocs, here-strings, command separators,
  subshell grouping, command substitutions, backticks, and GitHub ${{ ... }}
  expressions. Command substitutions and backticks keep a placeholder word so their
  argument slot is preserved while their inner commands are scanned too; a candidate
  command word containing such a placeholder or an unresolved "$" fails loudly. It
  strips leading assignments and common wrappers (env, sudo, command, builtin, exec,
  nohup, time, xargs, and shell control words, including path-qualified wrapper and
  make invocations) using per-wrapper option arity, parses aggregated short options
  character by character, consumes xargs arguments only for independent-value options
  (--max-lines is attached-only, --process-slot-var takes a separate value), and skips
  a lone env "-" as -i. Every env -S / --split-string form (separate or attached value,
  clustered short options containing S, --split-string=..., and unambiguous long-option
  abbreviations such as --s or --split) is rejected as an unsupported subset construct
  instead of being parsed; GNU env split-string quoting and escape rules are not
  emulated. Nested shell invocations (sh, bash, dash, zsh, ksh, including path-qualified
  forms and those reached through wrappers) and eval in command position are rejected as
  unsupported subset constructs rather than parsing their option and script grammar.
  Sudo shell-launching options (-s, -i, --shell, --login, including clustered short
  options and unambiguous long-option abbreviations) are rejected as unsupported subset
  constructs instead of being skipped as boolean options. Unsupported launchers
  (timeout, nice, su, and find with -exec, -execdir, -ok, or -okdir) are rejected as
  unsupported subset constructs. command -v and -V are treated as lookup-only, so the
  remaining words are not analyzed as an executed command. It rejects banned full Go
  test targets in any simple or compound command, and a conservative fail-safe scan
  over each run script's shell text (quoted strings, command substitutions, backticks,
  heredoc bodies, and word fragments, excluding shell comments) rejects a standalone
  banned full target (check-go, check-go-l2, or check-go-l3, with surrounding characters
  that are not alphanumeric or hyphen) regardless of command position or wrapper. Make
  goals containing unresolved shell variables, command substitutions, backticks, or
  unknown GitHub expressions fail loudly.

Makefile recipes are read with tab-based recipe lines, backslash continuations, and
shlex word splitting. Checked targets must have exactly one go test command.
"""

import re
import shlex
import subprocess
import sys
from pathlib import Path

SHARD_GO_TIMEOUT = "8m"
SERVICES_GO_TIMEOUT = "8m"
SCENARIOS_GO_TIMEOUT = "8m"
TRAIN_GO_TIMEOUT = "6m"
LEDGER_GO_TIMEOUT = "5m"
LEDGER_JOB_TIMEOUT = 7
SHARD_JOB_TIMEOUT = "10"

# (label, package, shard targets ordered as reported)
SHARDED_PACKAGES = [
    ("L3", "./internal/host/l3", ["check-go-l3-1", "check-go-l3-2"]),
    (
        "dashboard",
        "./internal/testkit/l2/dashboard",
        ["check-go-l2-dashboard-1", "check-go-l2-dashboard-2"],
    ),
]
FULL_PACKAGE_TARGETS = {
    "./internal/host/l3": "check-go-l3",
}
L2_FULL_TARGET = "check-go-l2"
L2_FULL_PACKAGES = [
    "./internal/testkit",
    "./internal/testkit/changelogtest",
    "./internal/testkit/l2/...",
    "./internal/testkit/sandbox",
    "./internal/testkit/dbtest",
    "./internal/testkit/fakegithub",
    "./internal/testkit/testclock",
    "./internal/testkit/evals/...",
]
L2_DASHBOARD_PACKAGE = "./internal/testkit/l2/dashboard"
L2_TRAIN_TARGET = "check-go-l2-train"
L2_TRAIN_PACKAGE = "./internal/testkit/l2/train"
# (label, target, explicit package patterns); together the rest shards must cover
# every L2 package except dashboard and train exactly once.
L2_REST_SHARDS = [
    (
        "observe",
        "check-go-l2-rest",
        [
            "./internal/testkit/l2/observe",
        ],
    ),
    (
        "core",
        "check-go-l2-rest-2",
        [
            "./internal/testkit",
            "./internal/testkit/l2/notices",
            "./internal/testkit/l2/telemetry",
        ],
    ),
    (
        "support",
        "check-go-l2-rest-3",
        [
            "./internal/testkit/changelogtest",
            "./internal/testkit/l2/contract",
            "./internal/testkit/l2/query",
            "./internal/testkit/l2/session",
            "./internal/testkit/l2/stats",
            "./internal/testkit/sandbox",
            "./internal/testkit/dbtest",
            "./internal/testkit/fakegithub",
            "./internal/testkit/testclock",
            "./internal/testkit/evals/...",
        ],
    ),
]
L2_REST_TARGETS = [target for _, target, _ in L2_REST_SHARDS]
L2_MATRIX_TARGETS = [
    "check-go-l2-dashboard-1",
    "check-go-l2-dashboard-2",
    "check-go-l2-train",
    *L2_REST_TARGETS,
]
# (label, target, explicit package list); together the shards must cover every
# package under ./internal/testkit/scenarios/... exactly once.
SCENARIOS_SHARDS = [
    (
        "anomalies",
        "check-go-scenarios-1",
        [
            "./internal/testkit/scenarios/anomalies",
            "./internal/testkit/scenarios/stats",
            "./internal/testkit/scenarios/replayreads",
        ],
    ),
    (
        "notices",
        "check-go-scenarios-2",
        [
            "./internal/testkit/scenarios/notices",
            "./internal/testkit/scenarios/landing",
            "./internal/testkit/scenarios/completion",
        ],
    ),
    (
        "faults",
        "check-go-scenarios-3",
        [
            "./internal/testkit/scenarios/faults",
            "./internal/testkit/scenarios/scene",
            "./internal/testkit/scenarios/content",
        ],
    ),
]
SCENARIOS_MATRIX_TARGETS = [target for _, target, _ in SCENARIOS_SHARDS]
SCENARIOS_PACKAGE_PATTERN = "./internal/testkit/scenarios/..."
LEDGER_PACKAGES = [
    "./internal/ledger/...",
    "./internal/reconcile/...",
    "./internal/dbtx/...",
]
SERVICES_PACKAGES = [
    "./cmd/devflow",
    "./internal/apperr",
    "./internal/clock",
    "./internal/dashboard",
    "./internal/host",
    "./internal/hostload",
    "./internal/mdtext",
    "./internal/notify/...",
    "./internal/peers/...",
    "./internal/session",
    "./internal/stats/...",
    "./internal/telemetry",
    "./internal/testkit/browser",
    "./internal/worker",
]
EXPECTED_JOB_IDS = {
    "repo-checks",
    "go-static",
    "go-test-external",
    "go-test-ledger",
    "go-test-scenarios",
    "go-test-l2",
    "go-test-l3",
    "go-test-services",
    "go-test-observe",
    "go-test-train",
    "go-test-l1",
    "go-test-perf-notice",
    "check",
}
EXPECTED_JOB_TIMEOUTS = {
    "repo-checks": 8,
    "go-static": 7,
    "go-test-external": 6,
    "go-test-ledger": LEDGER_JOB_TIMEOUT,
    "go-test-scenarios": 10,
    "go-test-l2": 10,
    "go-test-l3": 10,
    "go-test-services": 10,
    "go-test-observe": 9,
    "go-test-train": 8,
    "go-test-l1": 9,
    "go-test-perf-notice": 4,
    "check": 2,
}

TOP_LEVEL_KEYS = {"name", "on", "permissions", "concurrency", "jobs"}
JOB_KEYS = {"name", "runs-on", "timeout-minutes", "needs", "if", "strategy", "steps"}
JOB_SCALAR_KEYS = {"name", "runs-on", "timeout-minutes", "if"}
JOB_BLOCK_KEYS = {"needs", "strategy", "steps"}
STEP_KEYS = {"name", "uses", "run", "env", "with", "if", "id"}
BLOCK_SCALARS = {"|", "|-", ">", ">-"}
BANNED_FULL_TARGETS = {"check-go", "check-go-l2", "check-go-l3"}
MAKE_VALUE_OPTIONS = {
    "-C",
    "-f",
    "-o",
    "-W",
    "-I",
    "--directory",
    "--file",
    "--makefile",
    "--old-file",
    "--what-if",
    "--include-dir",
}
SHELL_CONTROL_WORDS = {
    "if",
    "then",
    "elif",
    "else",
    "fi",
    "for",
    "while",
    "until",
    "do",
    "done",
    "case",
    "esac",
    "in",
    "{",
    "}",
    "!",
    "local",
    "export",
    "unset",
    "shift",
    "return",
    "exit",
    "set",
}
SHELL_WRAPPERS = {"env", "sudo", "command", "builtin", "exec", "nohup", "time", "xargs"}
ENV_SPLIT_STRING_LONG = "--split-string"
SUDO_SHELL_SHORT_OPTIONS = {"-s", "-i"}
SUDO_SHELL_LONG_OPTIONS = ("--shell", "--login")
UNSUPPORTED_LAUNCHERS = {"timeout", "nice", "su"}
FIND_EXEC_OPTIONS = {"-exec", "-execdir", "-ok", "-okdir"}
BANNED_TARGET_RE = re.compile(
    r"(?<![A-Za-z0-9-])(?:check-go-l2|check-go-l3|check-go)(?![A-Za-z0-9-])"
)
WRAPPER_VALUE_OPTIONS = {
    "env": {"-u", "-C", "--unset", "--chdir"},
    "sudo": {
        "-u",
        "-g",
        "-C",
        "-D",
        "-p",
        "-r",
        "-t",
        "-T",
        "-U",
        "-h",
        "-o",
        "--user",
        "--group",
        "--close-from",
        "--chdir",
        "--prompt",
        "--role",
        "--type",
        "--command-timeout",
        "--other-user",
        "--host",
        "--option",
    },
    "command": set(),
    "builtin": set(),
    "exec": {"-a"},
    "nohup": set(),
    "time": {"-o", "-f", "--output", "--format"},
    "xargs": {
        "-n",
        "-P",
        "-I",
        "-L",
        "-s",
        "-d",
        "-E",
        "-a",
        "-J",
        "-R",
        "--max-args",
        "--max-procs",
        "--max-chars",
        "--delimiter",
        "--arg-file",
        "--process-slot-var",
    },
}
# Short options whose optional value is only accepted when attached to the token.
WRAPPER_OPTIONAL_ATTACHED_SHORT_OPTIONS = {
    "xargs": {"-i", "-e", "-l"},
}
SHELL_REDIRECT_RE = re.compile(r"^[0-9]*(?:<<<|<<-|<<|>>|>&|<&|<>|>\||>|<)$")
SHELL_HEREDOC_RE = re.compile(r"^[0-9]*(?:<<|<<-)$")
SHELL_SUBSTITUTION_PLACEHOLDER = "$(...)"
SHELL_OPERATORS = (
    "<<<",
    "<<-",
    "&&",
    "||",
    ";;",
    "<<",
    ">>",
    ">&",
    "<&",
    "<>",
    ">|",
    "&>",
    ";",
    "|",
    "&",
    "(",
    ")",
    "<",
    ">",
)


class GuardError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise GuardError(message)


def strip_yaml_comment(value):
    value = value.rstrip()
    if not value:
        return value
    if value[0] in ("'", '"'):
        quote = value[0]
        index = 1
        while index < len(value):
            char = value[index]
            if quote == "'":
                if char == "'":
                    if index + 1 < len(value) and value[index + 1] == "'":
                        index += 2
                        continue
                    rest = value[index + 1 :].strip()
                    if not rest or rest.startswith("#"):
                        return value[: index + 1]
                    return value
            else:
                if char == "\\":
                    index += 2
                    continue
                if char == '"':
                    rest = value[index + 1 :].strip()
                    if not rest or rest.startswith("#"):
                        return value[: index + 1]
                    return value
            index += 1
        return value
    for index, char in enumerate(value):
        if char == "#" and (index == 0 or value[index - 1] in " \t"):
            return value[:index].rstrip()
    return value


def decode_run_scalar(value, job):
    if not value.startswith(("'", '"')):
        return value
    quote = value[0]
    require(
        len(value) >= 2 and value.endswith(quote),
        f"ci.yml: job {job}: unterminated quoted run scalar {value!r}",
    )
    inner = value[1:-1]
    result = []
    index = 0
    if quote == "'":
        while index < len(inner):
            char = inner[index]
            if char == "'":
                require(
                    index + 1 < len(inner) and inner[index + 1] == "'",
                    f"ci.yml: job {job}: invalid single quote in run scalar {value!r}",
                )
                result.append("'")
                index += 2
                continue
            result.append(char)
            index += 1
        return "".join(result)
    escapes = {"\\": "\\", '"': '"', "n": "\n", "r": "\r", "t": "\t"}
    while index < len(inner):
        char = inner[index]
        require(
            char != '"',
            f"ci.yml: job {job}: unescaped double quote in run scalar {value!r}",
        )
        if char == "\\":
            require(
                index + 1 < len(inner),
                f"ci.yml: job {job}: dangling backslash in run scalar {value!r}",
            )
            escape = inner[index + 1]
            require(
                escape in escapes,
                f"ci.yml: job {job}: unsupported escape \\{escape} in run scalar {value!r}",
            )
            result.append(escapes[escape])
            index += 2
            continue
        result.append(char)
        index += 1
    return "".join(result)


def makefile_recipe(lines, target):
    found = []
    index = 0
    while index < len(lines):
        if re.match(r"^" + re.escape(target) + r"(?=[\s:])", lines[index]):
            recipe = []
            cursor = index + 1
            while cursor < len(lines):
                line = lines[cursor]
                if line.startswith("\t"):
                    recipe.append(line)
                    cursor += 1
                elif not line.strip():
                    cursor += 1
                else:
                    break
            found.append(recipe)
            index = cursor
        else:
            index += 1
    require(
        len(found) == 1,
        f"Makefile: expected exactly one {target} target, found {len(found)}",
    )
    return found[0]


def makefile_phony(lines):
    names = []
    index = 0
    while index < len(lines):
        line = lines[index]
        if line.startswith(".PHONY:"):
            entry = line[len(".PHONY:") :].strip()
            while entry.endswith("\\"):
                entry = entry[:-1]
                index += 1
                require(index < len(lines), ".PHONY continuation has no next line")
                entry += " " + lines[index].strip()
            names.extend(entry.split())
        index += 1
    return set(names)


def parse_recipe(recipe, target):
    logical_lines = []
    pending = ""
    for raw in recipe:
        line = raw.lstrip("\t").strip()
        if not line:
            continue
        if pending:
            line = pending + " " + line
            pending = ""
        if line.endswith("\\"):
            pending = line[:-1].rstrip()
            continue
        logical_lines.append(line)
    if pending:
        logical_lines.append(pending)
    commands = []
    for line in logical_lines:
        try:
            tokens = shlex.split(line)
        except ValueError as exc:
            raise GuardError(f"{target}: cannot parse recipe line {line!r}: {exc}") from exc
        if tokens:
            commands.append(tokens)
    return commands


def go_test_commands(commands, target):
    result = []
    for tokens in commands:
        if len(tokens) >= 2 and tokens[0] == "go" and tokens[1] == "test":
            result.append(tokens[2:])
        else:
            raise GuardError(f"{target}: expected only go test commands, found {tokens!r}")
    return result


def single_go_test(recipe, target):
    commands = go_test_commands(parse_recipe(recipe, target), target)
    require(
        len(commands) == 1,
        f"{target}: expected exactly one go test command, found {len(commands)}",
    )
    return commands[0]


def take_flag_value(args, index, name, target):
    arg = args[index]
    if arg == name:
        require(index + 1 < len(args), f"{target}: {name} has no value")
        return args[index + 1], index + 2
    return arg.split("=", 1)[1], index + 1


def parse_go_test_args(args, target):
    parsed = {
        "race": False,
        "count": None,
        "timeout": None,
        "runs": [],
        "packages": [],
    }
    index = 0
    while index < len(args):
        arg = args[index]
        if arg == "-race":
            parsed["race"] = True
            index += 1
        elif arg == "-count" or arg.startswith("-count="):
            require(parsed["count"] is None, f"{target}: duplicate -count flag")
            parsed["count"], index = take_flag_value(args, index, "-count", target)
        elif arg == "-timeout" or arg.startswith("-timeout="):
            require(parsed["timeout"] is None, f"{target}: duplicate -timeout flag")
            parsed["timeout"], index = take_flag_value(args, index, "-timeout", target)
        elif arg == "-run" or arg.startswith("-run="):
            value, index = take_flag_value(args, index, "-run", target)
            parsed["runs"].append(value)
        elif arg == "$(GO_TEST_FLAGS)":
            index += 1
        elif arg.startswith("-"):
            raise GuardError(f"{target}: unexpected go test flag {arg!r}")
        elif arg.startswith("./"):
            parsed["packages"].append(arg)
            index += 1
        else:
            raise GuardError(f"{target}: unexpected go test argument {arg!r}")
    return parsed


def check_common_flags(parsed, target, timeout):
    require(parsed["race"], f"{target}: missing -race")
    require(parsed["count"] == "1", f"{target}: expected -count=1, found {parsed['count']!r}")
    require(
        parsed["timeout"] == timeout,
        f"{target}: expected -timeout {timeout}, found {parsed['timeout']!r}",
    )


def discover_tests(root, package):
    completed = subprocess.run(
        ["go", "-C", str(root), "list", "-f", "{{.Dir}}", package],
        capture_output=True,
        text=True,
    )
    if completed.returncode != 0:
        raise GuardError(
            f"go list failed for {package}: {completed.stderr.strip() or completed.stdout.strip()}"
        )
    package_dir = Path(completed.stdout.strip())
    require(package_dir.is_dir(), f"{package}: generated directory {package_dir} does not exist")
    tests = set()
    for path in sorted(package_dir.glob("*_test.go")):
        for line in path.read_text(encoding="utf-8").splitlines():
            match = re.match(r"^\s*func (Test\w+)\(", line)
            if match and match.group(1) != "TestMain":
                tests.add(match.group(1))
    require(tests, f"{package}: no runnable test functions found")
    return tests


def go_list_packages(root, patterns, context):
    completed = subprocess.run(
        ["go", "-C", str(root), "list", *patterns],
        capture_output=True,
        text=True,
    )
    if completed.returncode != 0:
        raise GuardError(
            f"go list failed for {context}: {completed.stderr.strip() or completed.stdout.strip()}"
        )
    packages = [line.strip() for line in completed.stdout.splitlines() if line.strip()]
    require(packages, f"{context}: go list returned no packages")
    require(
        len(packages) == len(set(packages)),
        f"{context}: go list returned duplicate packages: {', '.join(sorted(packages))}",
    )
    return set(packages)


def check_no_relaxed_timeout(recipe, target):
    for tokens in parse_recipe(recipe, target):
        for token in tokens:
            require(
                token not in ("15m", "20m"),
                f"{target}: 15m/20m timeout is not allowed, found {token!r}",
            )


def unescape_make_dollars(raw, target):
    result = []
    index = 0
    while index < len(raw):
        char = raw[index]
        if char != "$":
            result.append(char)
            index += 1
            continue
        require(
            index + 1 < len(raw) and raw[index + 1] == "$",
            f"{target}: -run pattern has an unescaped single '$': {raw!r}",
        )
        result.append("$")
        index += 2
    return "".join(result)


def check_shards(root, make_lines):
    summaries = []
    for label, package, targets in SHARDED_PACKAGES:
        discovered = discover_tests(root, package)
        owners = {}
        for target in targets:
            recipe = makefile_recipe(make_lines, target)
            check_no_relaxed_timeout(recipe, target)
            args = single_go_test(recipe, target)
            parsed = parse_go_test_args(args, target)
            check_common_flags(parsed, target, SHARD_GO_TIMEOUT)
            require(
                parsed["packages"] == [package],
                f"{target}: expected only package {package}, found {parsed['packages']!r}",
            )
            require(
                all("..." not in pattern and "*" not in pattern for pattern in parsed["packages"]),
                f"{target}: wildcard package is not allowed",
            )
            require(
                len(parsed["runs"]) == 1,
                f"{target}: expected exactly one -run pattern, found {len(parsed['runs'])}",
            )
            pattern = unescape_make_dollars(parsed["runs"][0], target)
            require("/" not in pattern, f"{target}: -run pattern must not contain '/'")
            match = re.fullmatch(r"\^\((Test\w+(?:\|Test\w+)*)\)\$", pattern)
            require(
                match is not None,
                f"{target}: -run pattern must be an anchored alternation of exact test names",
            )
            names = match.group(1).split("|")
            duplicates_in_pattern = sorted({name for name in names if names.count(name) > 1})
            require(
                not duplicates_in_pattern,
                f"{target}: duplicate test names in -run pattern: {', '.join(duplicates_in_pattern)}",
            )
            unknown = sorted(name for name in names if name not in discovered)
            require(not unknown, f"{target}: -run pattern names unknown tests: {', '.join(unknown)}")
            try:
                compiled = re.compile(pattern)
            except re.error as exc:
                raise GuardError(f"{target}: invalid -run pattern: {exc}") from exc
            matched = {name for name in discovered if compiled.fullmatch(name)}
            require(matched, f"{target}: -run pattern matches no tests")
            require(
                matched == set(names),
                f"{target}: -run pattern matches tests outside its exact name list",
            )
            for name in matched:
                owners.setdefault(name, []).append(target)
        missing = sorted(discovered - set(owners))
        require(not missing, f"{label} tests not covered by any shard: {', '.join(missing)}")
        repeated = sorted(name for name, assigned in owners.items() if len(assigned) > 1)
        require(not repeated, f"{label} tests covered by multiple shards: {', '.join(repeated)}")
        counts = [str(len([name for name, assigned in owners.items() if target in assigned])) for target in targets]
        summaries.append(f"{label} {len(discovered)} -> {'/'.join(counts)}")
    return summaries


def check_targets(root, make_lines):
    summaries = []
    phony = makefile_phony(make_lines)
    for target in (
        "check-go-l2",
        "check-go-l2-dashboard-1",
        "check-go-l2-dashboard-2",
        "check-go-l2-train",
        *L2_REST_TARGETS,
        "check-go-l3",
        "check-go-l3-1",
        "check-go-l3-2",
        *SCENARIOS_MATRIX_TARGETS,
    ):
        require(target in phony, f"Makefile: .PHONY must include {target}")

    for package, target in FULL_PACKAGE_TARGETS.items():
        recipe = makefile_recipe(make_lines, target)
        check_no_relaxed_timeout(recipe, target)
        args = single_go_test(recipe, target)
        parsed = parse_go_test_args(args, target)
        require(parsed["race"], f"{target}: missing -race")
        require(parsed["count"] == "1", f"{target}: expected -count=1")
        require(
            parsed["timeout"] is None,
            f"{target}: full local target must keep Go's default timeout, found {parsed['timeout']!r}",
        )
        require(not parsed["runs"], f"{target}: full target must not use -run")
        require(
            parsed["packages"] == [package],
            f"{target}: expected only package {package}, found {parsed['packages']!r}",
        )

    l2_recipe = makefile_recipe(make_lines, L2_FULL_TARGET)
    check_no_relaxed_timeout(l2_recipe, L2_FULL_TARGET)
    l2_args = single_go_test(l2_recipe, L2_FULL_TARGET)
    l2 = parse_go_test_args(l2_args, L2_FULL_TARGET)
    require(l2["race"], f"{L2_FULL_TARGET}: missing -race")
    require(l2["count"] == "1", f"{L2_FULL_TARGET}: expected -count=1")
    require(
        l2["timeout"] is None,
        f"{L2_FULL_TARGET}: full target must keep Go's default timeout, found {l2['timeout']!r}",
    )
    require(not l2["runs"], f"{L2_FULL_TARGET}: full target must not use -run")
    require(
        sorted(l2["packages"]) == sorted(L2_FULL_PACKAGES),
        f"{L2_FULL_TARGET}: package list changed from expected base list: "
        + ", ".join(l2["packages"]),
    )

    full_packages = go_list_packages(root, L2_FULL_PACKAGES, L2_FULL_TARGET)
    dashboard_packages = go_list_packages(root, [L2_DASHBOARD_PACKAGE], "L2 rest shards")
    train_packages = go_list_packages(root, [L2_TRAIN_PACKAGE], L2_TRAIN_TARGET)
    require(
        dashboard_packages <= full_packages and train_packages <= full_packages,
        f"{L2_FULL_TARGET}: full package set must include dashboard and train packages",
    )
    expected_rest = full_packages - dashboard_packages - train_packages
    actual_rest = set()
    rest_counts = []
    for label, target, expected_packages in L2_REST_SHARDS:
        rest_recipe = makefile_recipe(make_lines, target)
        check_no_relaxed_timeout(rest_recipe, target)
        rest_args = single_go_test(rest_recipe, target)
        rest = parse_go_test_args(rest_args, target)
        check_common_flags(rest, target, SHARD_GO_TIMEOUT)
        require(not rest["runs"], f"{target}: must not use -run")
        require(
            sorted(rest["packages"]) == sorted(expected_packages),
            f"{target}: package list changed from expected explicit {label} rest list: "
            + ", ".join(rest["packages"]),
        )
        require(
            "./internal/testkit/l2/..." not in rest["packages"],
            f"{target}: must not include ./internal/testkit/l2/...",
        )
        require(
            L2_DASHBOARD_PACKAGE not in rest["packages"]
            and L2_TRAIN_PACKAGE not in rest["packages"],
            f"{target}: must exclude dashboard and train packages",
        )
        packages = go_list_packages(root, rest["packages"], target)
        repeated = sorted(actual_rest & packages)
        require(
            not repeated,
            f"{target}: packages covered by more than one rest shard: {', '.join(repeated)}",
        )
        actual_rest |= packages
        rest_counts.append(str(len(packages)))
    require(
        actual_rest == expected_rest,
        "L2 rest shards: package set differs from full L2 set minus dashboard and train: "
        f"missing={sorted(expected_rest - actual_rest)!r} "
        f"extra={sorted(actual_rest - expected_rest)!r}",
    )

    train_recipe = makefile_recipe(make_lines, L2_TRAIN_TARGET)
    check_no_relaxed_timeout(train_recipe, L2_TRAIN_TARGET)
    train_args = single_go_test(train_recipe, L2_TRAIN_TARGET)
    train = parse_go_test_args(train_args, L2_TRAIN_TARGET)
    check_common_flags(train, L2_TRAIN_TARGET, SHARD_GO_TIMEOUT)
    require(
        not train["runs"],
        f"{L2_TRAIN_TARGET}: must not use -run; the full train package runs in one job",
    )
    require(
        train["packages"] == [L2_TRAIN_PACKAGE],
        f"{L2_TRAIN_TARGET}: expected only package {L2_TRAIN_PACKAGE}, found {train['packages']!r}",
    )
    train_tests = discover_tests(root, L2_TRAIN_PACKAGE)
    summaries.append(f"train {len(train_tests)} -> {len(train_tests)} (full package)")
    summaries.append(f"rest {len(actual_rest)} packages -> {'/'.join(rest_counts)} (package shards)")

    check_recipe = makefile_recipe(make_lines, "check-go")
    check_no_relaxed_timeout(check_recipe, "check-go")
    for tokens in parse_recipe(check_recipe, "check-go"):
        for index, token in enumerate(tokens):
            if token == "-timeout" or token.startswith("-timeout="):
                raise GuardError("check-go: must not set a timeout")

    ledger_recipe = makefile_recipe(make_lines, "check-go-ledger")
    check_no_relaxed_timeout(ledger_recipe, "check-go-ledger")
    ledger_args = single_go_test(ledger_recipe, "check-go-ledger")
    ledger = parse_go_test_args(ledger_args, "check-go-ledger")
    check_common_flags(ledger, "check-go-ledger", LEDGER_GO_TIMEOUT)
    require(not ledger["runs"], "check-go-ledger: must not use -run")
    require(
        sorted(ledger["packages"]) == sorted(LEDGER_PACKAGES),
        "check-go-ledger: package list changed from expected base list: "
        + ", ".join(ledger["packages"]),
    )

    services_recipe = makefile_recipe(make_lines, "check-go-services")
    check_no_relaxed_timeout(services_recipe, "check-go-services")
    services_args = single_go_test(services_recipe, "check-go-services")
    services = parse_go_test_args(services_args, "check-go-services")
    check_common_flags(services, "check-go-services", SERVICES_GO_TIMEOUT)
    require(not services["runs"], "check-go-services: must not use -run")
    require(
        "./internal/host" in services["packages"],
        "check-go-services: missing ./internal/host",
    )
    require(
        "./internal/host/..." not in services["packages"],
        "check-go-services: must not include ./internal/host/...",
    )
    require(
        "./internal/host/l3" not in services["packages"],
        "check-go-services: must not include ./internal/host/l3",
    )
    require(
        sorted(services["packages"]) == sorted(SERVICES_PACKAGES),
        "check-go-services: package list changed from expected base list: "
        + ", ".join(services["packages"]),
    )

    train_go_recipe = makefile_recipe(make_lines, "check-go-train")
    check_no_relaxed_timeout(train_go_recipe, "check-go-train")
    train_go_args = single_go_test(train_go_recipe, "check-go-train")
    train_go = parse_go_test_args(train_go_args, "check-go-train")
    check_common_flags(train_go, "check-go-train", TRAIN_GO_TIMEOUT)
    require(not train_go["runs"], "check-go-train: must not use -run")
    require(
        train_go["packages"] == ["./internal/train/..."],
        "check-go-train: expected only package ./internal/train/..., found "
        + ", ".join(train_go["packages"]),
    )

    expected_scenarios = go_list_packages(
        root, [SCENARIOS_PACKAGE_PATTERN], "scenarios shards"
    )
    actual_scenarios = set()
    scenario_counts = []
    for label, target, expected_packages in SCENARIOS_SHARDS:
        scenarios_recipe = makefile_recipe(make_lines, target)
        check_no_relaxed_timeout(scenarios_recipe, target)
        scenarios_args = single_go_test(scenarios_recipe, target)
        scenarios = parse_go_test_args(scenarios_args, target)
        check_common_flags(scenarios, target, SCENARIOS_GO_TIMEOUT)
        require(not scenarios["runs"], f"{target}: must not use -run")
        require(
            sorted(scenarios["packages"]) == sorted(expected_packages),
            f"{target}: package list changed from expected explicit {label} scenario list: "
            + ", ".join(scenarios["packages"]),
        )
        require(
            all(
                "..." not in pattern and "*" not in pattern
                for pattern in scenarios["packages"]
            ),
            f"{target}: wildcard package is not allowed",
        )
        packages = go_list_packages(root, scenarios["packages"], target)
        repeated = sorted(actual_scenarios & packages)
        require(
            not repeated,
            f"{target}: packages covered by more than one scenario shard: {', '.join(repeated)}",
        )
        actual_scenarios |= packages
        scenario_counts.append(str(len(packages)))
    require(
        actual_scenarios == expected_scenarios,
        "scenarios shards: package set differs from ./internal/testkit/scenarios/...: "
        f"missing={sorted(expected_scenarios - actual_scenarios)!r} "
        f"extra={sorted(actual_scenarios - expected_scenarios)!r}",
    )
    summaries.append(
        f"scenarios {len(expected_scenarios)} packages -> {'/'.join(scenario_counts)} "
        "(package shards)"
    )
    return summaries


def parse_ci_jobs(path):
    lines = path.read_text(encoding="utf-8").splitlines()
    for line in lines:
        require(
            not line.startswith("\t") and not line.lstrip(" ").startswith("\t"),
            f"ci.yml: tab indentation is not supported: {line!r}",
        )
    top_keys = []
    jobs_index = None
    for index, line in enumerate(lines):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent != 0:
            continue
        match = re.match(r"^([A-Za-z0-9_-]+):(?:\s*(.*?))?\s*$", line)
        require(match is not None, f"ci.yml: unrecognized top-level line: {line!r}")
        key, value = match.group(1), strip_yaml_comment(match.group(2) or "")
        require(key in TOP_LEVEL_KEYS, f"ci.yml: unrecognized top-level key {key!r}")
        require(key not in top_keys, f"ci.yml: duplicate top-level key {key!r}")
        top_keys.append(key)
        if key == "jobs":
            require(value == "", f"ci.yml: jobs must be a block mapping, found {value!r}")
            jobs_index = index
    require(jobs_index is not None, "ci.yml: jobs section not found")
    require(
        top_keys[-1] == "jobs",
        "ci.yml: jobs must be the last top-level section",
    )
    jobs = {}
    current = None
    for line in lines[jobs_index + 1 :]:
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent == 0:
            raise GuardError(f"ci.yml: content after jobs section is not supported: {line!r}")
        require(indent >= 2, f"ci.yml: unexpected indentation: {line!r}")
        if indent == 2:
            match = re.match(r"^  ([A-Za-z0-9_-]+):\s*$", line)
            require(match is not None, f"ci.yml: unrecognized line in jobs section: {line!r}")
            current = match.group(1)
            require(current not in jobs, f"ci.yml: duplicate job {current}")
            jobs[current] = []
        else:
            require(current is not None, f"ci.yml: content before first job: {line!r}")
            jobs[current].append(line)
    require(jobs, "ci.yml: no jobs parsed")
    return jobs


def validate_job_block(block, job):
    seen = set()
    index = 0
    while index < len(block):
        line = block[index]
        if not line.strip() or line.lstrip().startswith("#"):
            index += 1
            continue
        require(
            not line.startswith("\t") and not line.lstrip(" ").startswith("\t"),
            f"ci.yml: job {job}: tab indentation is not supported: {line!r}",
        )
        indent = len(line) - len(line.lstrip(" "))
        require(
            indent == 4,
            f"ci.yml: job {job}: unrecognized indentation at job level: {line!r}",
        )
        match = re.match(r"^    ([A-Za-z0-9_-]+):(?:\s*(.*?))?\s*$", line)
        require(match is not None, f"ci.yml: job {job}: unrecognized job property line {line!r}")
        key, value = match.group(1), strip_yaml_comment(match.group(2) or "")
        require(key in JOB_KEYS, f"ci.yml: job {job}: unrecognized job property {key!r}")
        require(key not in seen, f"ci.yml: job {job}: duplicate job property {key!r}")
        seen.add(key)
        index += 1
        if key in JOB_BLOCK_KEYS:
            require(
                value == "",
                f"ci.yml: job {job}: {key} must be a block, found inline value {value!r}",
            )
            nested = []
            while index < len(block):
                child = block[index]
                if not child.strip() or child.lstrip().startswith("#"):
                    nested.append(child)
                    index += 1
                    continue
                child_indent = len(child) - len(child.lstrip(" "))
                if child_indent <= 4:
                    break
                nested.append(child)
                index += 1
            require(
                any(item.strip() and not item.lstrip().startswith("#") for item in nested),
                f"ci.yml: job {job}: {key} block is empty",
            )
            continue
        require(key in JOB_SCALAR_KEYS, f"ci.yml: job {job}: unsupported job property {key!r}")
        require(value != "", f"ci.yml: job {job}: {key} has no value")
        require(
            value not in BLOCK_SCALARS and not value.startswith("|") and not value.startswith(">"),
            f"ci.yml: job {job}: {key} must be a single-line scalar",
        )
        lookahead = index
        while lookahead < len(block):
            nxt = block[lookahead]
            if not nxt.strip() or nxt.lstrip().startswith("#"):
                lookahead += 1
                continue
            nxt_indent = len(nxt) - len(nxt.lstrip(" "))
            require(
                nxt_indent <= 4,
                f"ci.yml: job {job}: {key} does not support nested content: {nxt!r}",
            )
            break


def job_property(block, job, key):
    pattern = re.compile(r"^    " + re.escape(key) + r":\s*(.*?)\s*$")
    values = [
        strip_yaml_comment(match.group(1)) for line in block if (match := pattern.match(line))
    ]
    require(
        len(values) == 1,
        f"ci.yml: job {job} must have exactly one {key} property, found {len(values)}",
    )
    return values[0]


def job_timeout(block, job):
    value = job_property(block, job, "timeout-minutes")
    require(value.isdigit(), f"ci.yml: job {job} has invalid timeout-minutes {value!r}")
    return int(value)


def job_needs(block, job):
    indices = [index for index, line in enumerate(block) if line == "    needs:"]
    require(len(indices) == 1, f"ci.yml: job {job} must have exactly one needs property")
    needs = []
    index = indices[0] + 1
    while index < len(block):
        line = block[index]
        if not line.strip() or line.lstrip().startswith("#"):
            index += 1
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent <= 4:
            break
        require(
            indent == 6 and line.startswith("      - "),
            f"ci.yml: job {job}: unrecognized needs entry {line!r}",
        )
        entry = strip_yaml_comment(line[8:].strip())
        require(entry, f"ci.yml: job {job}: empty needs entry")
        needs.append(entry)
        index += 1
    require(needs, f"ci.yml: job {job} has empty needs")
    require(len(needs) == len(set(needs)), f"ci.yml: job {job} has duplicate needs entries")
    return needs


def job_matrix(block, job):
    starts = [index for index, line in enumerate(block) if line == "    strategy:"]
    require(len(starts) == 1, f"ci.yml: job {job} must have exactly one strategy block")
    fail_fast = None
    targets = None
    matrix_seen = False
    index = starts[0] + 1
    while index < len(block):
        line = block[index]
        if not line.strip() or line.lstrip().startswith("#"):
            index += 1
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent <= 4:
            break
        require(indent == 6, f"ci.yml: job {job}: unexpected strategy indentation: {line!r}")
        match = re.match(r"^      fail-fast:\s*(.*?)\s*$", line)
        if match:
            require(fail_fast is None, f"ci.yml: job {job}: duplicate fail-fast")
            fail_fast = strip_yaml_comment(match.group(1))
            require(fail_fast != "", f"ci.yml: job {job}: empty fail-fast")
            index += 1
            continue
        require(
            line == "      matrix:",
            f"ci.yml: job {job}: unrecognized strategy property {line!r}",
        )
        require(not matrix_seen, f"ci.yml: job {job}: duplicate matrix block")
        matrix_seen = True
        index += 1
        targets = []
        target_seen = False
        while index < len(block):
            matrix_line = block[index]
            if not matrix_line.strip() or matrix_line.lstrip().startswith("#"):
                index += 1
                continue
            matrix_indent = len(matrix_line) - len(matrix_line.lstrip(" "))
            if matrix_indent <= 6:
                break
            require(
                matrix_indent == 8 and matrix_line == "        target:",
                f"ci.yml: job {job}: unrecognized matrix property {matrix_line!r}",
            )
            require(not target_seen, f"ci.yml: job {job}: duplicate matrix target property")
            target_seen = True
            index += 1
            while index < len(block):
                target_line = block[index]
                if not target_line.strip() or target_line.lstrip().startswith("#"):
                    index += 1
                    continue
                target_indent = len(target_line) - len(target_line.lstrip(" "))
                if target_indent <= 8:
                    break
                require(
                    target_indent == 10 and target_line.startswith("          - "),
                    f"ci.yml: job {job}: unrecognized matrix target entry {target_line!r}",
                )
                target = strip_yaml_comment(target_line[12:].strip())
                require(target, f"ci.yml: job {job}: empty matrix target")
                require(
                    target not in targets,
                    f"ci.yml: job {job}: duplicate matrix target {target!r}",
                )
                targets.append(target)
                index += 1
            require(targets, f"ci.yml: job {job}: matrix target list is empty")
    require(fail_fast is not None, f"ci.yml: job {job}: missing fail-fast")
    require(targets is not None, f"ci.yml: job {job}: missing matrix target list")
    return fail_fast, targets


def job_steps(block, job):
    starts = [index for index, line in enumerate(block) if line == "    steps:"]
    require(len(starts) == 1, f"ci.yml: job {job} must have exactly one steps property")
    index = starts[0] + 1
    steps_block = []
    while index < len(block):
        line = block[index]
        if line.strip() and not line.lstrip().startswith("#"):
            indent = len(line) - len(line.lstrip(" "))
            if indent <= 4:
                break
        steps_block.append(line)
        index += 1
    steps = []
    index = 0
    while index < len(steps_block):
        line = steps_block[index]
        if not line.strip() or line.lstrip().startswith("#"):
            index += 1
            continue
        require(
            line.startswith("      - "),
            f"ci.yml: job {job}: unrecognized content under steps: {line!r}",
        )
        end = index + 1
        while end < len(steps_block):
            candidate = steps_block[end]
            if not candidate.strip() or candidate.lstrip().startswith("#"):
                end += 1
                continue
            indent = len(candidate) - len(candidate.lstrip(" "))
            if indent <= 6:
                break
            end += 1
        steps.append(parse_step(steps_block[index:end], job))
        index = end
    return steps


def parse_step(chunk, job):
    first = chunk[0]
    require(first.startswith("      - "), f"ci.yml: job {job}: malformed step {first!r}")
    normalized = ["        " + first[8:]] + chunk[1:]
    step = {
        "raw": "\n".join(chunk),
        "name": None,
        "run": None,
        "uses": None,
        "env": {},
        "if": None,
        "id": None,
    }
    seen_env = False
    seen_with = False
    seen_with_keys = set()
    index = 0
    while index < len(normalized):
        line = normalized[index]
        if not line.strip() or line.lstrip().startswith("#"):
            index += 1
            continue
        require(
            not line.startswith("\t") and not line.lstrip(" ").startswith("\t"),
            f"ci.yml: job {job}: tab indentation is not supported: {line!r}",
        )
        match = re.match(r"^        ([A-Za-z0-9_-]+):(?:\s*(.*?))?\s*$", line)
        require(
            match is not None,
            f"ci.yml: job {job}: unrecognized step line {line!r}",
        )
        key, value = match.group(1), strip_yaml_comment(match.group(2) or "")
        require(key in STEP_KEYS, f"ci.yml: job {job}: unrecognized step property {key!r}")
        index += 1
        if key in ("name", "uses", "if", "id"):
            require(step[key] is None, f"ci.yml: job {job}: duplicate step {key}")
            require(value != "", f"ci.yml: job {job}: empty step {key}")
            require(
                value not in BLOCK_SCALARS
                and not value.startswith("|")
                and not value.startswith(">"),
                f"ci.yml: job {job}: step {key} must be a single-line scalar",
            )
            step[key] = value
        elif key == "run":
            require(step["run"] is None, f"ci.yml: job {job}: duplicate step run")
            if value in BLOCK_SCALARS:
                lines = []
                while index < len(normalized):
                    block_line = normalized[index]
                    if not block_line.strip():
                        lines.append("")
                        index += 1
                        continue
                    indent = len(block_line) - len(block_line.lstrip(" "))
                    if indent <= 8:
                        break
                    require(
                        indent >= 10,
                        f"ci.yml: job {job}: run block line must be indented at least ten "
                        f"spaces: {block_line!r}",
                    )
                    lines.append(block_line[10:])
                    index += 1
                require(
                    any(item.strip() for item in lines),
                    f"ci.yml: job {job}: run block scalar is empty",
                )
                if value.startswith(">"):
                    folded = []
                    paragraph = []
                    for item in lines:
                        if item.strip():
                            paragraph.append(item.strip())
                        else:
                            if paragraph:
                                folded.append(" ".join(paragraph))
                                paragraph = []
                            folded.append("")
                    if paragraph:
                        folded.append(" ".join(paragraph))
                    step["run"] = "\n".join(folded).strip()
                else:
                    step["run"] = "\n".join(lines).strip()
            elif value.startswith("|") or value.startswith(">"):
                raise GuardError(
                    f"ci.yml: job {job}: unsupported run block scalar style {value!r}"
                )
            else:
                require(value != "", f"ci.yml: job {job}: empty step run")
                step["run"] = decode_run_scalar(value, job)
        elif key == "env":
            require(not seen_env, f"ci.yml: job {job}: duplicate step env block")
            seen_env = True
            require(value == "", f"ci.yml: job {job}: inline env is not supported")
            while index < len(normalized):
                env_line = normalized[index]
                if not env_line.strip():
                    index += 1
                    continue
                if env_line.lstrip().startswith("#"):
                    index += 1
                    continue
                indent = len(env_line) - len(env_line.lstrip(" "))
                if indent <= 8:
                    break
                require(indent == 10, f"ci.yml: job {job}: unexpected env line {env_line!r}")
                env_match = re.match(
                    r"^          ([A-Za-z_][A-Za-z0-9_]*):\s*(.*?)\s*$", env_line
                )
                require(
                    env_match is not None,
                    f"ci.yml: job {job}: unrecognized env line {env_line!r}",
                )
                env_key, env_value = env_match.groups()
                env_value = strip_yaml_comment(env_value)
                require(env_key not in step["env"], f"ci.yml: job {job}: duplicate env {env_key!r}")
                require(env_value != "", f"ci.yml: job {job}: empty env value for {env_key!r}")
                require(
                    env_value not in BLOCK_SCALARS
                    and not env_value.startswith("|")
                    and not env_value.startswith(">"),
                    f"ci.yml: job {job}: env value for {env_key!r} must be a single-line scalar",
                )
                step["env"][env_key] = env_value
                index += 1
        elif key == "with":
            require(not seen_with, f"ci.yml: job {job}: duplicate step with block")
            seen_with = True
            require(value == "", f"ci.yml: job {job}: inline with is not supported")
            while index < len(normalized):
                with_line = normalized[index]
                if not with_line.strip():
                    index += 1
                    continue
                if with_line.lstrip().startswith("#"):
                    index += 1
                    continue
                indent = len(with_line) - len(with_line.lstrip(" "))
                if indent <= 8:
                    break
                require(indent == 10, f"ci.yml: job {job}: unexpected with line {with_line!r}")
                with_match = re.match(
                    r"^          ([A-Za-z0-9_-]+):(?:\s*(.*?))?\s*$", with_line
                )
                require(
                    with_match is not None,
                    f"ci.yml: job {job}: unrecognized with line {with_line!r}",
                )
                with_key = with_match.group(1)
                with_value = strip_yaml_comment(with_match.group(2) or "")
                require(
                    with_key not in seen_with_keys,
                    f"ci.yml: job {job}: duplicate with key {with_key!r}",
                )
                seen_with_keys.add(with_key)
                index += 1
                if with_value in BLOCK_SCALARS:
                    nested = []
                    while index < len(normalized):
                        nested_line = normalized[index]
                        if not nested_line.strip():
                            nested.append("")
                            index += 1
                            continue
                        nested_indent = len(nested_line) - len(nested_line.lstrip(" "))
                        if nested_indent <= 10:
                            break
                        require(
                            nested_indent >= 12,
                            f"ci.yml: job {job}: with block line must be indented at least "
                            f"twelve spaces: {nested_line!r}",
                        )
                        nested.append(nested_line[12:])
                        index += 1
                    require(
                        any(item.strip() for item in nested),
                        f"ci.yml: job {job}: with block scalar for {with_key!r} is empty",
                    )
                elif with_value.startswith("|") or with_value.startswith(">"):
                    raise GuardError(
                        f"ci.yml: job {job}: unsupported with block scalar style {with_value!r}"
                    )
                else:
                    require(with_value != "", f"ci.yml: job {job}: empty with value for {with_key!r}")
        else:
            raise GuardError(f"ci.yml: job {job}: unrecognized step property {key!r}")
    require(step["name"] is not None, f"ci.yml: job {job}: step is missing name")
    return step


def is_shell_redirect(token):
    return token == "&>" or SHELL_REDIRECT_RE.match(token) is not None


def is_heredoc_operator(token):
    return SHELL_HEREDOC_RE.match(token) is not None


def scan_shell(text, start, stop, job, fail_safe_chunks=None):
    commands = []
    tokens = []
    token_chars = []
    in_word = False
    quote = None
    expect_heredoc = None
    pending_heredocs = []

    def finish_token():
        nonlocal token_chars, in_word, expect_heredoc
        if not in_word and not token_chars:
            return
        word = "".join(token_chars)
        token_chars = []
        in_word = False
        if fail_safe_chunks is not None:
            fail_safe_chunks.append(word)
        if expect_heredoc is not None:
            pending_heredocs.append((word, expect_heredoc))
            expect_heredoc = None
        else:
            tokens.append(word)

    def finish_command():
        nonlocal tokens
        finish_token()
        require(
            expect_heredoc is None,
            f"ci.yml: job {job}: heredoc operator has no delimiter in run command",
        )
        if tokens:
            commands.append(tokens)
        tokens = []

    index = start
    length = len(text)
    while index < length:
        char = text[index]
        if quote == "'":
            if char == "'":
                quote = None
            else:
                token_chars.append(char)
            index += 1
            continue
        if quote == '"':
            if char == "\\":
                require(index + 1 < length, f"ci.yml: job {job}: dangling backslash in run command")
                nxt = text[index + 1]
                if nxt == "\n":
                    index += 2
                    continue
                if nxt in '$`"\\':
                    token_chars.append(nxt)
                else:
                    token_chars.append("\\")
                    token_chars.append(nxt)
                index += 2
                continue
            if char == '"':
                quote = None
                index += 1
                continue
            if char == "$" and index + 1 < length and text[index + 1] == "(":
                inner, index = scan_shell(
                    text, index + 2, ")", job, fail_safe_chunks
                )
                commands.extend(inner)
                token_chars.append(SHELL_SUBSTITUTION_PLACEHOLDER)
                in_word = True
                continue
            if text.startswith("${{", index):
                end = text.find("}}", index + 3)
                require(
                    end != -1,
                    f"ci.yml: job {job}: unterminated GitHub expression in run command",
                )
                token_chars.append(text[index : end + 2])
                index = end + 2
                continue
            if char == "`":
                inner, index = scan_shell(
                    text, index + 1, "`", job, fail_safe_chunks
                )
                commands.extend(inner)
                token_chars.append(SHELL_SUBSTITUTION_PLACEHOLDER)
                in_word = True
                continue
            token_chars.append(char)
            index += 1
            continue
        if char == "\\":
            require(index + 1 < length, f"ci.yml: job {job}: dangling backslash in run command")
            nxt = text[index + 1]
            if nxt == "\n":
                index += 2
                continue
            token_chars.append(nxt)
            in_word = True
            index += 2
            continue
        if char == "'":
            quote = "'"
            in_word = True
            index += 1
            continue
        if char == '"':
            quote = '"'
            in_word = True
            index += 1
            continue
        if char == "`":
            if stop == "`":
                finish_command()
                return commands, index + 1
            inner, index = scan_shell(
                text, index + 1, "`", job, fail_safe_chunks
            )
            commands.extend(inner)
            token_chars.append(SHELL_SUBSTITUTION_PLACEHOLDER)
            in_word = True
            continue
        if char == "$" and index + 1 < length and text[index + 1] == "(":
            inner, index = scan_shell(
                text, index + 2, ")", job, fail_safe_chunks
            )
            commands.extend(inner)
            token_chars.append(SHELL_SUBSTITUTION_PLACEHOLDER)
            in_word = True
            continue
        if text.startswith("${{", index):
            end = text.find("}}", index + 3)
            require(
                end != -1,
                f"ci.yml: job {job}: unterminated GitHub expression in run command",
            )
            token_chars.append(text[index : end + 2])
            in_word = True
            index = end + 2
            continue
        if char == "#" and not in_word and not token_chars:
            while index < length and text[index] != "\n":
                index += 1
            continue
        if char in " \t\r":
            finish_token()
            index += 1
            continue
        if char == "\n":
            finish_command()
            index += 1
            if pending_heredocs:
                while pending_heredocs:
                    delimiter, strip_tabs = pending_heredocs.pop(0)
                    found = False
                    while index < length:
                        line_end = text.find("\n", index)
                        if line_end == -1:
                            line = text[index:]
                            index = length
                        else:
                            line = text[index:line_end]
                            index = line_end + 1
                        if fail_safe_chunks is not None:
                            fail_safe_chunks.append(line)
                        comparable = line.lstrip("\t") if strip_tabs else line
                        if comparable == delimiter:
                            found = True
                            break
                    require(
                        found,
                        f"ci.yml: job {job}: unterminated heredoc {delimiter!r} in run command",
                    )
            continue
        if stop is not None and char == stop:
            finish_command()
            return commands, index + 1
        operator = next((op for op in SHELL_OPERATORS if text.startswith(op, index)), None)
        if operator is None:
            token_chars.append(char)
            in_word = True
            index += 1
            continue
        if (
            in_word
            and operator in SHELL_OPERATORS
            and operator not in (";", "&&", "||", "|", "&", ";;", "(", ")")
            and "".join(token_chars).isdigit()
        ):
            digits = "".join(token_chars)
            token_chars = []
            in_word = False
            tokens.append(digits + operator)
            if operator in ("<<", "<<-"):
                expect_heredoc = operator == "<<-"
            index += len(operator)
            continue
        finish_token()
        if operator in (";", "&&", "||", "|", "&", ";;", "(", ")"):
            finish_command()
            index += len(operator)
            continue
        tokens.append(operator)
        if operator in ("<<", "<<-"):
            expect_heredoc = operator == "<<-"
        index += len(operator)
    finish_command()
    require(stop is None, f"ci.yml: job {job}: unterminated shell substitution in run command")
    return commands, index


def shell_commands(script, job, fail_safe_chunks=None):
    commands, _ = scan_shell(script, 0, None, job, fail_safe_chunks)
    return commands


def command_without_redirections(tokens, job, source):
    words = []
    index = 0
    while index < len(tokens):
        token = tokens[index]
        if not is_shell_redirect(token):
            words.append(token)
            index += 1
            continue
        if is_heredoc_operator(token):
            index += 1
            continue
        require(
            index + 1 < len(tokens),
            f"ci.yml: job {job}: redirection {token!r} has no target in command {source!r}",
        )
        index += 2
    return words


def make_goals(words, job, source):
    goals = []
    index = 0
    while index < len(words):
        token = words[index]
        if token == "--":
            index += 1
            while index < len(words):
                candidate = words[index]
                if re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", candidate):
                    index += 1
                    continue
                if "$" in candidate and candidate != "${{ matrix.target }}":
                    raise GuardError(
                        f"ci.yml: job {job}: unrecognized make target expression {candidate!r} "
                        f"in command {source!r}"
                    )
                if candidate:
                    goals.append(candidate)
                index += 1
            break
        if token in MAKE_VALUE_OPTIONS:
            require(
                index + 1 < len(words),
                f"ci.yml: job {job}: make option {token!r} has no value in command {source!r}",
            )
            index += 2
            continue
        if any(token.startswith(option + "=") for option in MAKE_VALUE_OPTIONS):
            index += 1
            continue
        if token.startswith("-"):
            index += 1
            continue
        if re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", token):
            index += 1
            continue
        if "$" in token and token != "${{ matrix.target }}":
            raise GuardError(
                f"ci.yml: job {job}: unrecognized make target expression {token!r} "
                f"in command {source!r}"
            )
        if token:
            goals.append(token)
        index += 1
    return goals


def is_env_split_string_long_option(option):
    name = option.partition("=")[0]
    return name == ENV_SPLIT_STRING_LONG or (
        len(name) >= 3 and ENV_SPLIT_STRING_LONG.startswith(name)
    )


def reject_env_split_string(option, job, source):
    raise GuardError(
        f"ci.yml: job {job}: unsupported env -S/--split-string form {option!r} "
        f"in command {source!r}"
    )


def is_sudo_shell_long_option(option):
    name = option.partition("=")[0]
    if name in SUDO_SHELL_LONG_OPTIONS:
        return True
    return len(name) >= 4 and any(
        target.startswith(name) for target in SUDO_SHELL_LONG_OPTIONS
    )


def reject_sudo_shell_option(option, job, source):
    raise GuardError(
        f"ci.yml: job {job}: unsupported subset construct: sudo shell-launching option "
        f"{option!r} in command {source!r}"
    )


def command_make_invocations(tokens, job, source):
    words = command_without_redirections(tokens, job, source)
    while words:
        first = words[0]
        if re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", first) or first in SHELL_CONTROL_WORDS:
            words = words[1:]
            continue
        if SHELL_SUBSTITUTION_PLACEHOLDER in first or (
            "$" in first and first != "${{ matrix.target }}"
        ):
            raise GuardError(
                f"ci.yml: job {job}: unrecognized command expression {first!r} "
                f"in command {source!r}"
            )
        command_name = first.rsplit("/", 1)[-1]
        if command_name in SHELL_WRAPPERS:
            wrapper = command_name
            value_options = WRAPPER_VALUE_OPTIONS[wrapper]
            short_value_options = {
                option
                for option in value_options
                if len(option) == 2 and option.startswith("-") and not option.startswith("--")
            }
            optional_attached = WRAPPER_OPTIONAL_ATTACHED_SHORT_OPTIONS.get(wrapper, set())
            lookup_only = False
            words = words[1:]
            while words and words[0].startswith("-") and (
                words[0] != "-" or wrapper == "env"
            ):
                option = words[0]
                words = words[1:]
                if option == "--":
                    break
                if option.startswith("--"):
                    if wrapper == "env" and is_env_split_string_long_option(option):
                        reject_env_split_string(option, job, source)
                    if wrapper == "sudo" and is_sudo_shell_long_option(option):
                        reject_sudo_shell_option(option, job, source)
                    name, separator, value = option.partition("=")
                    if separator:
                        continue
                    if option in value_options:
                        require(
                            words,
                            f"ci.yml: job {job}: wrapper {wrapper} option {option!r} has no "
                            f"value in command {source!r}",
                        )
                        value = words[0]
                        words = words[1:]
                    continue
                chars = option[1:]
                position = 0
                while position < len(chars):
                    short = "-" + chars[position]
                    rest = chars[position + 1 :]
                    if wrapper == "env" and short == "-S":
                        reject_env_split_string(option, job, source)
                    if wrapper == "sudo" and short in SUDO_SHELL_SHORT_OPTIONS:
                        reject_sudo_shell_option(short, job, source)
                    if wrapper == "command" and short in ("-v", "-V"):
                        lookup_only = True
                        position += 1
                        continue
                    if short in short_value_options:
                        if rest:
                            value = rest
                        else:
                            require(
                                words,
                                f"ci.yml: job {job}: wrapper {wrapper} option {short!r} has no "
                                f"value in command {source!r}",
                            )
                            value = words[0]
                            words = words[1:]
                        break
                    if short in optional_attached:
                        break
                    position += 1
            if lookup_only:
                return []
            while words and re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", words[0]):
                words = words[1:]
            continue
        if command_name in UNSUPPORTED_LAUNCHERS:
            raise GuardError(
                f"ci.yml: job {job}: unsupported subset construct: unsupported launcher "
                f"{command_name!r} in command {source!r}"
            )
        if command_name == "find":
            if any(word in FIND_EXEC_OPTIONS for word in words[1:]):
                raise GuardError(
                    f"ci.yml: job {job}: unsupported subset construct: find -exec form "
                    f"in command {source!r}"
                )
            return []
        if command_name in ("sh", "bash", "dash", "zsh", "ksh"):
            raise GuardError(
                f"ci.yml: job {job}: unsupported subset construct: nested shell "
                f"invocation {command_name!r} in command {source!r}"
            )
        if command_name == "eval":
            raise GuardError(
                f"ci.yml: job {job}: unsupported subset construct: eval invocation "
                f"in command {source!r}"
            )
        if command_name in ("make", "gmake"):
            return [make_goals(words[1:], job, source)]
        return []
    return []


def shell_make_invocations(script, job, fail_safe_chunks=None):
    invocations = []
    for tokens in shell_commands(script, job, fail_safe_chunks):
        invocations.extend(command_make_invocations(tokens, job, script))
    return invocations


def check_fail_safe_banned_targets(fail_safe_chunks, job, source):
    for chunk in fail_safe_chunks:
        match = BANNED_TARGET_RE.search(chunk)
        if match is not None:
            raise GuardError(
                f"ci.yml: job {job}: fail-safe banned target scan found standalone "
                f"{match.group(0)!r} in command {source!r}"
            )


def job_make_invocations(block, job):
    invocations = []
    for step in job_steps(block, job):
        if step["run"] is not None:
            invocations.extend(shell_make_invocations(step["run"], job))
    return invocations


def check_ci(path, make_lines):
    jobs = parse_ci_jobs(path)
    actual_ids = set(jobs)
    missing_jobs = sorted(EXPECTED_JOB_IDS - actual_ids)
    unexpected_jobs = sorted(actual_ids - EXPECTED_JOB_IDS)
    require(not missing_jobs, f"ci.yml: missing jobs: {', '.join(missing_jobs)}")
    require(not unexpected_jobs, f"ci.yml: unexpected jobs: {', '.join(unexpected_jobs)}")

    for job, block in jobs.items():
        validate_job_block(block, job)

    all_steps = {job: job_steps(block, job) for job, block in jobs.items()}
    for job, block in jobs.items():
        expected_name = job
        if job in ("go-test-l3", "go-test-l2", "go-test-scenarios"):
            expected_name = f"{job} (${{{{ matrix.target }}}})"
        name = job_property(block, job, "name")
        require(name == expected_name, f"ci.yml: job {job} name is {name!r}, expected {expected_name!r}")
        timeout = job_timeout(block, job)
        require(
            timeout == EXPECTED_JOB_TIMEOUTS[job],
            f"ci.yml: job {job} timeout-minutes is {timeout}, expected {EXPECTED_JOB_TIMEOUTS[job]}",
        )

    l3_block = jobs["go-test-l3"]
    fail_fast, targets = job_matrix(l3_block, "go-test-l3")
    require(fail_fast == "false", f"ci.yml: go-test-l3 fail-fast is {fail_fast!r}")
    expected_targets = SHARDED_PACKAGES[0][2]
    require(
        targets == expected_targets,
        f"ci.yml: go-test-l3 matrix targets are {targets!r}, expected {expected_targets!r}",
    )

    l3_steps = all_steps["go-test-l3"]
    require(
        any(step["uses"] and step["uses"].startswith("actions/checkout@") for step in l3_steps),
        "ci.yml: go-test-l3 is missing checkout step",
    )
    setup_steps = [
        step for step in l3_steps if step["uses"] and step["uses"].startswith("actions/setup-go@")
    ]
    require(len(setup_steps) == 1, "ci.yml: go-test-l3 must have one setup-go step")
    require(
        "cache: false" in setup_steps[0]["raw"],
        "ci.yml: go-test-l3 setup-go must set cache: false",
    )
    restore_steps = [
        step
        for step in l3_steps
        if step["uses"] and step["uses"].startswith("actions/cache/restore@")
    ]
    require(len(restore_steps) == 2, "ci.yml: go-test-l3 must have module and build cache restore steps")
    require(
        any("env.GO_MOD_CACHE" in step["raw"] for step in restore_steps),
        "ci.yml: go-test-l3 is missing Go module cache restore",
    )
    require(
        any("env.GO_BUILD_CACHE" in step["raw"] for step in restore_steps),
        "ci.yml: go-test-l3 is missing Go build cache restore",
    )
    require(
        not any(step["uses"] and step["uses"].startswith("actions/cache/save@") for step in l3_steps),
        "ci.yml: go-test-l3 must not save caches",
    )
    build_steps = [
        step
        for step in l3_steps
        if step["run"] == 'go build -race -tags l3test -o "$RUNNER_TEMP/devflow-l3" ./cmd/devflow'
    ]
    require(len(build_steps) == 1, "ci.yml: go-test-l3 must prebuild the L3 devflow binary")
    run_steps = [step for step in l3_steps if step["run"] == "make ${{ matrix.target }}"]
    require(len(run_steps) == 1, "ci.yml: go-test-l3 must run make ${{ matrix.target }}")
    require(
        run_steps[0]["env"].get("DEVFLOW_L3_TEST_BINARY") == "${{ runner.temp }}/devflow-l3",
        "ci.yml: go-test-l3 must set DEVFLOW_L3_TEST_BINARY to the prebuilt binary",
    )
    require(
        l3_steps.index(build_steps[0]) < l3_steps.index(run_steps[0]),
        "ci.yml: go-test-l3 must build the binary before running the shard",
    )

    l2_block = jobs["go-test-l2"]
    l2_fail_fast, l2_targets = job_matrix(l2_block, "go-test-l2")
    require(l2_fail_fast == "false", f"ci.yml: go-test-l2 fail-fast is {l2_fail_fast!r}")
    require(
        l2_targets == L2_MATRIX_TARGETS,
        f"ci.yml: go-test-l2 matrix targets are {l2_targets!r}, expected {L2_MATRIX_TARGETS!r}",
    )

    l2_steps = all_steps["go-test-l2"]
    require(
        any(step["uses"] and step["uses"].startswith("actions/checkout@") for step in l2_steps),
        "ci.yml: go-test-l2 is missing checkout step",
    )
    l2_setup_steps = [
        step for step in l2_steps if step["uses"] and step["uses"].startswith("actions/setup-go@")
    ]
    require(len(l2_setup_steps) == 1, "ci.yml: go-test-l2 must have one setup-go step")
    require(
        "cache: false" in l2_setup_steps[0]["raw"],
        "ci.yml: go-test-l2 setup-go must set cache: false",
    )
    l2_restore_steps = [
        step
        for step in l2_steps
        if step["uses"] and step["uses"].startswith("actions/cache/restore@")
    ]
    require(
        len(l2_restore_steps) == 2,
        "ci.yml: go-test-l2 must have module and build cache restore steps",
    )
    require(
        any("env.GO_MOD_CACHE" in step["raw"] for step in l2_restore_steps),
        "ci.yml: go-test-l2 is missing Go module cache restore",
    )
    require(
        any("env.GO_BUILD_CACHE" in step["raw"] for step in l2_restore_steps),
        "ci.yml: go-test-l2 is missing Go build cache restore",
    )
    require(
        not any(step["uses"] and step["uses"].startswith("actions/cache/save@") for step in l2_steps),
        "ci.yml: go-test-l2 must not save caches",
    )
    l2_run_steps = [step for step in l2_steps if step["run"] == "make ${{ matrix.target }}"]
    require(len(l2_run_steps) == 1, "ci.yml: go-test-l2 must run make ${{ matrix.target }}")

    scenarios_block = jobs["go-test-scenarios"]
    scenarios_fail_fast, scenarios_targets = job_matrix(
        scenarios_block, "go-test-scenarios"
    )
    require(
        scenarios_fail_fast == "false",
        f"ci.yml: go-test-scenarios fail-fast is {scenarios_fail_fast!r}",
    )
    require(
        scenarios_targets == SCENARIOS_MATRIX_TARGETS,
        f"ci.yml: go-test-scenarios matrix targets are {scenarios_targets!r}, "
        f"expected {SCENARIOS_MATRIX_TARGETS!r}",
    )
    scenarios_steps = all_steps["go-test-scenarios"]
    require(
        any(
            step["uses"]
            and step["uses"].startswith("actions/checkout@")
            and "ref: ${{ github.event.pull_request.head.sha || github.sha }}"
            in step["raw"]
            for step in scenarios_steps
        ),
        "ci.yml: go-test-scenarios must check out the pull request head",
    )
    scenarios_setup_steps = [
        step
        for step in scenarios_steps
        if step["uses"] and step["uses"].startswith("actions/setup-go@")
    ]
    require(
        len(scenarios_setup_steps) == 1,
        "ci.yml: go-test-scenarios must have one setup-go step",
    )
    require(
        "cache: false" in scenarios_setup_steps[0]["raw"],
        "ci.yml: go-test-scenarios setup-go must set cache: false",
    )
    scenarios_restore_steps = [
        step
        for step in scenarios_steps
        if step["uses"] and step["uses"].startswith("actions/cache/restore@")
    ]
    require(
        len(scenarios_restore_steps) == 2,
        "ci.yml: go-test-scenarios must have module and build cache restore steps",
    )
    require(
        any("env.GO_MOD_CACHE" in step["raw"] for step in scenarios_restore_steps),
        "ci.yml: go-test-scenarios is missing Go module cache restore",
    )
    require(
        any("env.GO_BUILD_CACHE" in step["raw"] for step in scenarios_restore_steps),
        "ci.yml: go-test-scenarios is missing Go build cache restore",
    )
    require(
        not any(
            step["uses"]
            and step["uses"].startswith("actions/cache/save@")
            for step in scenarios_steps
        ),
        "ci.yml: go-test-scenarios must not save caches",
    )
    scenarios_run_steps = [
        step for step in scenarios_steps if step["run"] == "make ${{ matrix.target }}"
    ]
    require(
        len(scenarios_run_steps) == 1,
        "ci.yml: go-test-scenarios must run make ${{ matrix.target }}",
    )
    require(
        scenarios_run_steps[0]["name"] == "Run make ${{ matrix.target }}",
        "ci.yml: go-test-scenarios run step must be named Run make ${{ matrix.target }}",
    )
    require(
        all(
            step is scenarios_run_steps[0] or step["name"] == "Locate Go caches"
            for step in scenarios_steps
            if step["run"] is not None
        ),
        "ci.yml: go-test-scenarios must run only make ${{ matrix.target }}",
    )

    services_runs = [
        step["run"] for step in all_steps["go-test-services"] if step["run"] is not None
    ]
    require(
        "make check-go-services" in services_runs,
        "ci.yml: go-test-services must run make check-go-services",
    )

    save_count = 0
    for job, block in jobs.items():
        lines = [line for line in block if "actions/cache/save@" in line]
        save_count += len(lines)
        if job != "go-test-services":
            require(not lines, f"ci.yml: job {job} must not save caches")
    require(
        save_count == 2,
        f"ci.yml: go-test-services must keep its two cache save steps, found {save_count}",
    )

    for job, steps in all_steps.items():
        invocations = []
        run_scripts = []
        for step in steps:
            if step["run"] is not None:
                fail_safe_chunks = []
                invocations.extend(
                    shell_make_invocations(step["run"], job, fail_safe_chunks)
                )
                run_scripts.append((step["run"], fail_safe_chunks))
        targets = [goal for goals in invocations for goal in goals]
        forbidden = sorted(set(targets) & BANNED_FULL_TARGETS)
        require(
            not forbidden,
            f"ci.yml: job {job} must not invoke full targets: {', '.join(forbidden)}",
        )
        if job in ("go-test-l3", "go-test-l2", "go-test-scenarios"):
            require(
                "${{ matrix.target }}" in targets,
                f"ci.yml: job {job} must run matrix targets",
            )
            require(
                targets == ["${{ matrix.target }}"],
                f"ci.yml: job {job} must run only matrix targets, found {targets!r}",
            )
        for source, fail_safe_chunks in run_scripts:
            check_fail_safe_banned_targets(fail_safe_chunks, job, source)

    check_block = jobs["check"]
    check_steps = all_steps["check"]
    needs = job_needs(check_block, "check")
    expected_needs = sorted(EXPECTED_JOB_IDS - {"check"})
    require(
        sorted(needs) == expected_needs,
        f"ci.yml: check.needs is {needs!r}, expected {expected_needs!r}",
    )
    require(
        any(line.strip() == "if: always()" for line in check_block),
        "ci.yml: check job must keep if: always()",
    )
    success_steps = [
        step for step in check_steps if step["name"] == "Verify all required jobs succeeded"
    ]
    require(
        len(success_steps) == 1,
        "ci.yml: check job must have one success verification step",
    )
    success_step = success_steps[0]
    require(
        success_step["env"].get("NEEDS") == "${{ toJSON(needs) }}",
        "ci.yml: check success verification step must receive NEEDS from needs",
    )
    require(
        success_step["run"] is not None
        and 'info.get("result")' in success_step["run"]
        and "sys.exit(1)" in success_step["run"],
        "ci.yml: check success verification step must fail when a needed job did not succeed",
    )
    commit_steps = [step for step in check_steps if step["name"] == "Run commit checks"]
    require(
        len(commit_steps) == 1,
        "ci.yml: check job must have one commit check step",
    )
    commit_step = commit_steps[0]
    require(
        commit_step["run"] == 'make check-commits BASE="$BASE"',
        "ci.yml: check commit step must run make check-commits BASE=\"$BASE\"",
    )
    require(
        commit_step["env"].get("BASE") == "${{ github.event.pull_request.base.sha }}",
        "ci.yml: check commit step must receive BASE from the pull request base",
    )
    require(
        commit_step["if"] == "github.event_name == 'pull_request'",
        "ci.yml: check commit step must run only on pull_request",
    )

    for _, _, shard_targets in SHARDED_PACKAGES:
        for target in shard_targets:
            makefile_recipe(make_lines, target)


def main():
    if len(sys.argv) != 2:
        print("usage: tools/check-go-shards.py <repo-root>", file=sys.stderr)
        return 2
    root = Path(sys.argv[1])
    makefile = root / "Makefile"
    ci_path = root / ".github" / "workflows" / "ci.yml"
    if not makefile.is_file():
        print(f"Shard guard failed: Makefile not found: {makefile}", file=sys.stderr)
        return 1
    if not ci_path.is_file():
        print(f"Shard guard failed: workflow not found: {ci_path}", file=sys.stderr)
        return 1
    try:
        make_lines = makefile.read_text(encoding="utf-8").splitlines()
        summaries = check_shards(root, make_lines)
        summaries.extend(check_targets(root, make_lines))
        check_ci(ci_path, make_lines)
    except GuardError as exc:
        print(f"Shard guard failed: {exc}", file=sys.stderr)
        return 1
    print(
        "Check passed: "
        + "; ".join(summaries)
        + f"; ledger {LEDGER_JOB_TIMEOUT}m job/{LEDGER_GO_TIMEOUT} Go; scenarios 10m job/{SCENARIOS_GO_TIMEOUT} Go; services 10m job/8m Go; CI L2/L3/scenarios wiring valid."
    )


if __name__ == "__main__":
    sys.exit(main())

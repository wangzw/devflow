#!/usr/bin/env bash
# Tests for tools/check-plan-tests.sh: plan lines that invoke package-wide, shard-wide or
# suite-wide test entry points must be reported with their line numbers and exit 1, while
# static checks, named tests and commit checks pass with exit 0.
# The temporary directory is created under .workflow/tmp/ of the checkout that contains this
# script, ignoring TMPDIR, and removed on every exit.
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
check="$root/tools/check-plan-tests.sh"

failures=0
status=0
output=""

fail() {
  printf '%s\n' "$*" >&2
  failures=$((failures + 1))
}

tmp_base=$root/.workflow/tmp
mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-plan-tests.XXXXXX")
echo "Temporary directory: $work"

cleanup() {
  local status=$?
  if [ -z "$work" ] || [[ $work != "$tmp_base"/?* || $work == */../* ]]; then
    echo "Not removing the temporary directory '$work': it is not under $tmp_base/" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$work"; then
    echo "Cannot remove the temporary directory '$work'" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

# run_check <label> [argument...] runs the checker and leaves its status and combined
# output for the assertions below.
run_check() {
  shift
  status=0
  output=$("$check" "$@" 2>&1) || status=$?
}

expect_status() {
  local label="$1" expected="$2"
  if [ "$status" -ne "$expected" ]; then
    fail "$label: expected exit status $expected, got $status"
    printf '%s\n' "$output" >&2
  fi
}

expect_line() {
  local label="$1" line="$2"
  if [[ "$output" != *"$line"* ]]; then
    fail "$label: output is missing expected text: $line"
    printf '%s\n' "$output" >&2
  fi
}

expect_no_text() {
  local label="$1" text="$2"
  if [[ "$output" == *"$text"* ]]; then
    fail "$label: output contains unexpected text: $text"
    printf '%s\n' "$output" >&2
  fi
}

expect_last_line_explains_fix() {
  local label="$1" last
  last=$(printf '%s\n' "$output" | tail -n 1)
  if [[ "$last" != *"-run '^(TestA|TestB)$'"* ]]; then
    fail "$label: last output line does not explain the named-test fix: $last"
  fi
}

bad_make="$work/bad-make.md"
cat >"$bad_make" <<'EOF'
# Bad make plan

- Run `make -C <checkout> check-go-l2-train` before submitting.
EOF

run_check "bad make" "$bad_make"
expect_status "bad make" 1
expect_line "bad make" "line 3: - Run \`make -C <checkout> check-go-l2-train\` before submitting."
expect_last_line_explains_fix "bad make"

fenced_make="$work/fenced-make.md"
cat >"$fenced_make" <<'EOF'
# Fenced plan

```bash
make -C <checkout> check-go-l3-1
```
EOF

run_check "fenced make" "$fenced_make"
expect_status "fenced make" 1
expect_line "fenced make" "line 4: make -C <checkout> check-go-l3-1"
expect_last_line_explains_fix "fenced make"

good="$work/good.md"
cat >"$good" <<'EOF'
# Good plan

- Static: `make -C <checkout> check-go-static`.
- Contract: `make -C <checkout> check-train-contract`.
- Targeted: `go test ./internal/train -run '^(TestA|TestB)$'`.
- Commits: `make -C <checkout> check-commits BASE=<base>`.
EOF

run_check "good plan" "$good"
expect_status "good plan" 0
if [ -n "$output" ]; then
  fail "good plan: expected no output, got: $output"
fi

go_test_no_run="$work/go-test-no-run.md"
cat >"$go_test_no_run" <<'EOF'
# Go test plan

- Package without -run: `go test ./internal/metrics`.
EOF

run_check "go test without -run" "$go_test_no_run"
expect_status "go test without -run" 1
expect_line "go test without -run" "line 3: - Package without -run: \`go test ./internal/metrics\`."
expect_last_line_explains_fix "go test without -run"

mixed="$work/mixed.md"
cat >"$mixed" <<'EOF'
# Mixed plan

- Static: `make -C <checkout> check-go-static`.
- Wide make: `make -C <checkout> check-go-l2-rest`.
- Targeted: `go test ./internal/train -run '^(TestA|TestB)$'`.
- Wide go test: `go test ./internal/metrics`.
- Commits: `make -C <checkout> check-commits BASE=<base>`.
EOF

run_check "mixed plan" "$mixed"
expect_status "mixed plan" 1
expect_line "mixed plan" "line 4: - Wide make: \`make -C <checkout> check-go-l2-rest\`."
expect_line "mixed plan" "line 6: - Wide go test: \`go test ./internal/metrics\`."
expect_no_text "mixed plan" "line 3:"
expect_no_text "mixed plan" "line 5:"
expect_no_text "mixed plan" "line 7:"
expect_last_line_explains_fix "mixed plan"
if [ "${#output}" -eq 0 ]; then
  fail "mixed plan: expected hit lines and the fix line"
fi

run_check "multiple files" "$good" "$bad_make"
expect_status "multiple files" 1
expect_line "multiple files" "line 3: - Run \`make -C <checkout> check-go-l2-train\` before submitting."
expect_last_line_explains_fix "multiple files"

run_check "help" -h
expect_status "help" 0
expect_line "help" "Usage: tools/check-plan-tests.sh"

if [ "$failures" -ne 0 ]; then
  echo "$failures counterexample(s) did not behave as expected." >&2
  exit 1
fi

echo "All counterexample tests for the plan test check passed."

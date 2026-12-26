#!/usr/bin/env bash
# Tests for tools/check-coverage.py: a list item that mentions a requirement id mid-line passes,
# a list item written where a requirement heading belongs still fails, and the repository passes.
# The temporary directory is created under .workflow/tmp/ of the checkout that contains this script,
# ignoring TMPDIR, and removed on every exit.
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
data="$root/tools/testdata/check-coverage"

tmp_base=$root/.workflow/tmp
mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-check-coverage.XXXXXX")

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

failures=0

# run_case <name> <prd fixture> <expected: pass|fail> [expected error text]
run_case() {
  local name=$1 prd=$2 expected=$3 text=${4:-}
  local fixture="$work/$name" output status=0
  mkdir -p -- "$fixture/tools/testdata/check-coverage" "$fixture/docs/prd/features" "$fixture/docs/design/modules"
  cp -- "$root/tools/check-coverage.py" "$fixture/tools/"
  cp -- "$data/config.json" "$fixture/tools/testdata/check-coverage/"
  cp -- "$data/$prd" "$fixture/docs/prd/features/prd.md"
  cp -- "$data/coverage-table.md" "$fixture/docs/design/modules/design-testing.md"
  output=$(python3 -I "$fixture/tools/check-coverage.py" 2>&1) || status=$?
  if [ "$expected" = pass ] && [ "$status" -ne 0 ]; then
    echo "FAIL $name: expected a pass, got exit $status" >&2
    printf '%s\n' "$output" >&2
    failures=$((failures + 1))
  elif [ "$expected" = fail ] && { [ "$status" -eq 0 ] || [[ $output != *"$text"* ]]; }; then
    echo "FAIL $name: expected an error containing '$text', got exit $status" >&2
    printf '%s\n' "$output" >&2
    failures=$((failures + 1))
  else
    echo "ok $name"
  fi
}

run_case list-item-reference prd-list-reference.md pass
run_case bare-list-item prd-bare-item.md fail "requirement heading cannot be parsed: - REQ-a-001"
run_case bold-list-item prd-bold-item.md fail "requirement heading cannot be parsed: - **REQ-a-001**"

repo_status=0
repo_output=$(python3 -I "$root/tools/check-coverage.py" 2>&1) || repo_status=$?
if [ "$repo_status" -ne 0 ]; then
  echo "FAIL repository documents: exit $repo_status" >&2
  printf '%s\n' "$repo_output" >&2
  failures=$((failures + 1))
else
  echo "ok repository documents"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures case(s) failed" >&2
  exit 1
fi
echo "All check-coverage cases passed."

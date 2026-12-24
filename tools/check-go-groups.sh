#!/usr/bin/env bash
# Check that the check-go-* CI test groups cover every Go package exactly once,
# so a package added without assigning it to a group cannot skip CI.
# Usage: tools/check-go-groups.sh
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
makefile="$root/Makefile"

if [ ! -f "$makefile" ]; then
  printf 'Makefile not found: %s\n' "$makefile" >&2
  exit 2
fi

group_targets=(
  check-go-external
  check-go-ledger
  check-go-scenarios-1
  check-go-scenarios-2
  check-go-scenarios-3
  check-go-l1
  check-go-l2
  check-go-l3
  check-go-services
  check-go-observe
  check-go-train
  check-go-perf-notice
)

recipe_for_target() {
  local target="$1"
  awk -v target="$target" '
    $0 ~ "^" target "( |:)" { in_target = 1; next }
    in_target && substr($0, 1, 1) == "\t" { sub(/^\t+/, ""); print; next }
    in_target && /^[[:space:]]*$/ { next }
    in_target { exit }
  ' "$makefile"
}

declare -A owner=()
covered=()
duplicates=()

for target in "${group_targets[@]}"; do
  patterns=()
  while IFS= read -r line; do
    read -ra tokens <<<"$line"
    if [ "${#tokens[@]}" -lt 2 ] || [ "${tokens[0]}" != "go" ] || [ "${tokens[1]}" != "test" ]; then
      continue
    fi
    # A -run recipe tests a subset of one package and does not cover a package group.
    has_run=0
    for token in "${tokens[@]}"; do
      if [ "$token" = "-run" ] || [[ "$token" == -run=* ]]; then
        has_run=1
        break
      fi
    done
    if [ "$has_run" -eq 1 ]; then
      continue
    fi
    for token in "${tokens[@]}"; do
      if [[ "$token" == ./* ]]; then
        patterns+=("$token")
      fi
    done
  done < <(recipe_for_target "$target")

  if [ "${#patterns[@]}" -eq 0 ]; then
    printf 'No full-package go test command found for %s.\n' "$target" >&2
    exit 1
  fi

  if ! output=$(go -C "$root" list "${patterns[@]}"); then
    printf 'go list failed for %s: %s\n' "$target" "${patterns[*]}" >&2
    exit 1
  fi

  declare -A target_seen=()
  while IFS= read -r pkg; do
    if [ -z "$pkg" ] || [ -n "${target_seen[$pkg]+x}" ]; then
      continue
    fi
    target_seen["$pkg"]=1
    if [ -n "${owner[$pkg]+x}" ]; then
      duplicates+=("$pkg (${owner[$pkg]} and $target)")
      continue
    fi
    owner["$pkg"]=$target
    covered+=("$pkg")
  done <<<"$output"
done

if ! all_output=$(go -C "$root" list ./...); then
  printf 'go list ./... failed.\n' >&2
  exit 1
fi

declare -A expected_nonperf=()
declare -A expected_perf=()
while IFS= read -r pkg; do
  if [ -z "$pkg" ]; then
    continue
  fi
  case "$pkg" in
    */internal/testkit/perf|*/internal/testkit/perf/*)
      expected_perf["$pkg"]=1
      ;;
    *)
      expected_nonperf["$pkg"]=1
      ;;
  esac
done <<<"$all_output"

missing=()
unexpected=()
nonperf_count=0
perf_count=0

for pkg in "${covered[@]}"; do
  if [ -n "${expected_nonperf[$pkg]+x}" ]; then
    nonperf_count=$((nonperf_count + 1))
  elif [ -n "${expected_perf[$pkg]+x}" ]; then
    perf_count=$((perf_count + 1))
  else
    unexpected+=("$pkg")
  fi
done

for pkg in "${!expected_nonperf[@]}"; do
  if [ -z "${owner[$pkg]+x}" ]; then
    missing+=("$pkg")
  fi
done
for pkg in "${!expected_perf[@]}"; do
  if [ -z "${owner[$pkg]+x}" ]; then
    missing+=("$pkg")
  fi
done

failed=0
report() {
  local title="$1"
  shift
  printf '%s\n' "$title" >&2
  local sorted=()
  mapfile -t sorted < <(printf '%s\n' "$@" | sort)
  for item in "${sorted[@]}"; do
    printf '  %s\n' "$item" >&2
  done
  failed=1
}

if [ "${#duplicates[@]}" -gt 0 ]; then
  report 'Go packages covered by more than one check-go-* group:' "${duplicates[@]}"
fi
if [ "${#missing[@]}" -gt 0 ]; then
  report 'Go packages not covered by any check-go-* group:' "${missing[@]}"
fi
if [ "${#unexpected[@]}" -gt 0 ]; then
  report 'Check-go-* groups cover packages outside go list ./...:' "${unexpected[@]}"
fi

if [ "$failed" -ne 0 ]; then
  exit 1
fi

if ! python3 -I "$script_dir/check-go-shards.py" "$root"; then
  exit 1
fi

printf 'Check passed: %d Go packages covered exactly once (%d non-perf, %d perf).\n' "$((nonperf_count + perf_count))" "$nonperf_count" "$perf_count"

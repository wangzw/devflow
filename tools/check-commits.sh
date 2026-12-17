#!/usr/bin/env bash
# Check whether <base>..HEAD contains pending commits (fixup!/squash!/amend!) or merge commits.
# Usage: tools/check-commits.sh <base>
set -euo pipefail

usage="Usage: tools/check-commits.sh <base>"

if [[ $# -ne 1 ]]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

base=$1

if ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
  printf 'Base is not a valid commit: %s\n%s\n' "$base" "$usage" >&2
  exit 2
fi

if ! git rev-parse --verify --quiet "HEAD^{commit}" >/dev/null; then
  printf 'The repository has no HEAD commit.\n' >&2
  exit 2
fi

if ! shallow=$(git rev-parse --is-shallow-repository); then
  printf 'Could not determine whether the repository is shallow; git failed.\n' >&2
  exit 1
fi

case $shallow in
  false) ;;
  true)
    printf 'The repository is a shallow clone; the commit history is incomplete, cannot reliably check %s..HEAD.\n' "$base" >&2
    exit 1
    ;;
  *)
    printf 'Could not determine whether the repository is shallow: git returned %s.\n' "$shallow" >&2
    exit 1
    ;;
esac

range="${base}..HEAD"

if ! count=$(git rev-list --count "$range"); then
  printf 'git rev-list failed; cannot count commits in %s.\n' "$range" >&2
  exit 1
fi

if ! log_output=$(git --no-pager log --reverse --format='%H%x09%P%x09%s' "$range"); then
  printf 'git log failed; cannot inspect commits in %s.\n' "$range" >&2
  exit 1
fi

pending=()
merges=()

while IFS= read -r line; do
  if [[ -z $line ]]; then
    continue
  fi
  hash=${line%%$'\t'*}
  rest=${line#*$'\t'}
  parents=${rest%%$'\t'*}
  subject=${rest#*$'\t'}

  case $subject in
    fixup!*|squash!*|amend!*)
      pending+=("${hash} ${subject}")
      ;;
  esac

  parent_count=0
  if [[ -n $parents ]]; then
    read -r -a parent_list <<<"$parents"
    parent_count=${#parent_list[@]}
  fi
  if (( parent_count > 1 )); then
    merges+=("${hash} ${subject}")
  fi
done <<<"$log_output"

if (( ${#pending[@]} == 0 && ${#merges[@]} == 0 )); then
  if (( count == 1 )); then
    printf 'Commit check passed: 1 commit in %s..HEAD, no pending or merge commits.\n' "$base"
  else
    printf 'Commit check passed: %d commits in %s..HEAD, no pending or merge commits.\n' "$count" "$base"
  fi
  exit 0
fi

printf 'Commit check failed: %d problem(s) in %s..HEAD\n' "$(( ${#pending[@]} + ${#merges[@]} ))" "$base" >&2

if (( ${#pending[@]} > 0 )); then
  printf 'Pending commits (subject starts with fixup!/squash!/amend!):\n' >&2
  for item in "${pending[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
fi

if (( ${#merges[@]} > 0 )); then
  printf 'Merge commits:\n' >&2
  for item in "${merges[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
fi

exit 1

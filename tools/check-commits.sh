#!/usr/bin/env bash
# Check <base>..HEAD. Without an option, pending commits (fixup!/squash!/amend!) and merge commits
# are rejected: this is the check of a merge segment. With --work-branch, merge commits, squash!
# commits and pending commits without a single target in the range are rejected: this is the check
# of a work branch whose pending commits are folded when the merge segment is built.
# Usage: tools/check-commits.sh [--work-branch] <base>
set -euo pipefail

usage="Usage: tools/check-commits.sh [--work-branch] <base>"

work_branch=false
if [[ $# -eq 2 && $1 == --work-branch ]]; then
  work_branch=true
  shift
fi

if [[ $# -ne 1 || $1 == -* ]]; then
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

if [[ $work_branch == true ]]; then
  hashes=()
  subjects=()
  is_pending=()
  merges=()
  squashes=()
  missing=()
  ambiguous=()
  empty_amends=()
  accepted=0

  while IFS= read -r line; do
    if [[ -z $line ]]; then
      continue
    fi
    hash=${line%%$'\t'*}
    rest=${line#*$'\t'}
    parents=${rest%%$'\t'*}
    subject=${rest#*$'\t'}
    index=${#hashes[@]}
    hashes+=("$hash")
    subjects+=("$subject")
    is_pending+=(0)

    read -r -a parent_list <<<"$parents"
    if (( ${#parent_list[@]} > 1 )); then
      merges+=("${hash} ${subject}")
      continue
    fi

    target=$subject
    prefixed=false
    while [[ $target == "fixup! "* || $target == "amend! "* ]]; do
      prefixed=true
      target=${target#*! }
      target=${target#"${target%%[![:space:]]*}"}
    done

    if [[ $target == "squash! "* || $target == squash!* ]]; then
      squashes+=("${hash} ${subject}")
      continue
    fi
    if [[ $prefixed == false ]]; then
      if [[ $subject == fixup!* || $subject == amend!* ]]; then
        is_pending[index]=1
        missing+=("${hash} ${subject}")
      fi
      continue
    fi
    is_pending[index]=1

    if [[ $subject == "amend! "* ]]; then
      if ! body=$(git --no-pager log -1 --format=%b "$hash"); then
        printf 'git log failed; cannot read the body of %s.\n' "$hash" >&2
        exit 1
      fi
      if [[ -z ${body//[[:space:]]/} ]]; then
        empty_amends+=("${hash} ${subject}")
        continue
      fi
    fi

    matches=0
    for (( j = 0; j < index; j++ )); do
      if (( is_pending[j] == 0 )) && [[ ${subjects[j]} == "$target" ]]; then
        matches=$((matches + 1))
      fi
    done
    if (( matches > 1 )); then
      ambiguous+=("${hash} ${subject}")
      continue
    fi
    if (( matches == 1 )); then
      accepted=$((accepted + 1))
      continue
    fi

    missing+=("${hash} ${subject}")
  done <<<"$log_output"

  problems=$(( ${#merges[@]} + ${#squashes[@]} + ${#missing[@]} + ${#ambiguous[@]} + ${#empty_amends[@]} ))
  if (( problems == 0 )); then
    if (( count == 1 )); then
      commits_text="1 commit"
    else
      commits_text="${count} commits"
    fi
    if (( accepted == 1 )); then
      pending_text="1 pending commit"
    else
      pending_text="${accepted} pending commits"
    fi
    printf 'Commit check passed (work branch): %s in %s..HEAD, %s with a target in the range, no merge commits.\n' "$commits_text" "$base" "$pending_text"
    exit 0
  fi

  printf 'Commit check failed (work branch): %d problem(s) in %s..HEAD\n' "$problems" "$base" >&2
  report() {
    local title=$1
    shift
    if (( $# > 0 )); then
      printf '%s\n' "$title" >&2
      local item
      for item in "$@"; do
        printf '  - %s\n' "$item" >&2
      done
    fi
  }
  (( ${#merges[@]} == 0 )) || report 'Merge commits:' "${merges[@]}"
  (( ${#squashes[@]} == 0 )) || report 'squash! commits (folding would open an editor; rewrite as fixup! or amend!):' "${squashes[@]}"
  (( ${#ambiguous[@]} == 0 )) || report 'Target not unique (several commits in the range have this title; write the correction as an ordinary commit):' "${ambiguous[@]}"
  (( ${#missing[@]} == 0 )) || report 'No target in the range (write the exact title of an earlier commit of the range that is not a pending commit; a commit hash is not accepted):' "${missing[@]}"
  (( ${#empty_amends[@]} == 0 )) || report 'amend! commits with an empty body (the body becomes the new message of the target):' "${empty_amends[@]}"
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

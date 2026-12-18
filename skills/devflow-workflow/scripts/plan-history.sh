#!/usr/bin/env bash
# Archive a copy of a plan under .workflow/plan-history/<issue>/<UTC time>-<digest>.md.
# The digest is the first 8 hex characters of the SHA-256 of the file content.
# Run from the project root. The script reads only the plan file and writes only
# under .workflow/plan-history; it does not access git or the network.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: plan-history.sh <issue-number> <plan-file>

Copy a plan to .workflow/plan-history/<issue-number>/<UTC time>-<SHA-256 prefix>.md.
The UTC time is written as 20261218T031500 and the digest is the first 8 hex
characters of the SHA-256 of the plan file content. When the latest archived copy
for the issue has the same digest, no new copy is written.

Run this in the project root. The plan file is not modified.
EOF
}

die() {
  printf 'plan-history.sh: %s\n' "$1" >&2
  exit "${2:-1}"
}

if [ "$#" -eq 1 ]; then
  case "$1" in
    -h | --help)
      usage
      exit 0
      ;;
  esac
fi

if [ "$#" -ne 2 ]; then
  usage >&2
  exit 2
fi

issue=$1
plan=$2

case "$issue" in
  '' | *[!0-9]*) die "issue number must contain digits only: $issue" 2 ;;
esac

if [ ! -f "$plan" ]; then
  die "plan file not found: $plan" 1
fi
if [ ! -r "$plan" ]; then
  die "plan file is not readable: $plan" 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  if ! hash_line=$(sha256sum <"$plan"); then
    die "could not read plan file: $plan" 1
  fi
elif command -v shasum >/dev/null 2>&1; then
  if ! hash_line=$(shasum -a 256 <"$plan"); then
    die "could not read plan file: $plan" 1
  fi
else
  die "sha256sum or shasum is required" 1
fi

hash=${hash_line%% *}
case "$hash" in
  '' | *[!0-9a-f]*) die "could not compute SHA-256 digest: $plan" 1 ;;
esac
if [ "${#hash}" -lt 8 ]; then
  die "SHA-256 digest is shorter than 8 characters: $plan" 1
fi
digest=${hash:0:8}

if ! now=$(date -u +%Y%m%dT%H%M%S); then
  die "could not get the current UTC time" 1
fi
case "$now" in
  [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]) ;;
  *) die "unexpected UTC time format: $now" 1 ;;
esac

history_dir=".workflow/plan-history/$issue"

if [ -e "$history_dir" ] && [ ! -d "$history_dir" ]; then
  die "history path exists and is not a directory: $history_dir" 1
fi

latest_file=
latest_time=
if [ -d "$history_dir" ]; then
  for archived in "$history_dir"/*.md; do
    [ -f "$archived" ] || continue
    name=${archived##*/}
    case "$name" in
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f].md) ;;
      *) continue ;;
    esac
    file_time=${name%%-*}
    if [ -z "$latest_file" ]; then
      latest_file=$archived
      latest_time=$file_time
      continue
    fi
    if [[ "$file_time" > "$latest_time" ]]; then
      latest_file=$archived
      latest_time=$file_time
    elif [[ "$file_time" = "$latest_time" && "$archived" -nt "$latest_file" ]]; then
      latest_file=$archived
      latest_time=$file_time
    fi
  done
fi

if [ -n "$latest_file" ]; then
  latest_name=${latest_file##*/}
  latest_base=${latest_name%.md}
  latest_digest=${latest_base##*-}
  if [ "$latest_digest" = "$digest" ]; then
    exit 0
  fi
fi

if ! mkdir -p -- "$history_dir"; then
  die "could not create history directory: $history_dir" 1
fi

target="$history_dir/$now-$digest.md"
if ! cp -- "$plan" "$target"; then
  die "could not write plan archive: $target" 1
fi

printf '%s\n' "$target"

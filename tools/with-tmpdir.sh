#!/usr/bin/env bash
# Runs a command with TMPDIR and GOTMPDIR pointing at a new directory under .workflow/tmp/
# of the checkout that contains this script, ignoring the caller's TMPDIR, and removes the
# directory when the command ends. INT, TERM, HUP and QUIT sent to the script reach the
# command and its descendants as the same signal; processes that leave the command's
# process group are not stopped.
# Usage: tools/with-tmpdir.sh <command> [<argument>...]
#        tools/with-tmpdir.sh -c '<command line>' [<argument>...]    (make SHELL form)
set -uo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P) || exit 1
root=$(dirname -- "$script_dir")
tmp_base=$root/.workflow/tmp

if [ "$#" -eq 0 ] || { [ "$1" = -c ] && [ "$#" -lt 2 ]; }; then
  echo "Usage: with-tmpdir.sh <command> [<argument>...] | with-tmpdir.sh -c '<command line>' [<argument>...]" >&2
  exit 2
fi

if ! mkdir -p -- "$tmp_base"; then
  echo "Cannot create the temporary directory base '$tmp_base'" >&2
  exit 1
fi
if ! work=$(mktemp -d "$tmp_base/devflow-run.XXXXXX"); then
  echo "Cannot create a temporary directory under $tmp_base/" >&2
  exit 1
fi

child=""

wait_gone() {
  local i
  for ((i = 0; i < $2; i++)); do
    kill -0 -- "-$1" 2>/dev/null || return 0
    sleep 0.1
  done
  return 1
}

# stop_group sends the signal to the command's process group, then TERM after 10 seconds
# and KILL 2 seconds later if processes remain.
stop_group() {
  local pg=${child:-${!:-}}
  [ -n "$pg" ] || return 0
  kill -s "$1" -- "-$pg" 2>/dev/null || return 0
  wait_gone "$pg" 100 && return 0
  kill -s TERM -- "-$pg" 2>/dev/null
  wait_gone "$pg" 20 && return 0
  kill -s KILL -- "-$pg" 2>/dev/null
}

cleanup() {
  local status=$?
  trap '' INT TERM HUP QUIT
  stop_group TERM
  if [ -z "$work" ] || [[ $work != "$tmp_base"/?* || $work == */../* ]]; then
    echo "Not removing the temporary directory '$work': it is not under $tmp_base/" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$work" 2>/dev/null && ! { chmod -R u+rwX -- "$work" && rm -rf -- "$work"; }; then
    echo "Cannot remove the temporary directory '$work'" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}

on_signal() {
  trap '' INT TERM HUP QUIT
  stop_group "$1"
  exit "$2"
}

trap cleanup EXIT
trap 'exit 141' PIPE
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM
trap 'on_signal HUP 129' HUP
trap 'kill -s QUIT -- "-${child:-${!:-}}" 2>/dev/null' QUIT

echo "Temporary directory: $work" >&2
export TMPDIR=$work GOTMPDIR=$work

set -m
if [ "$1" = -c ]; then
  /bin/sh -c "${@:2}" &
else
  "$@" &
fi
child=$!
set +m

wait_child() {
  local ret
  while wait "$child"; ret=$?; kill -0 "$child" 2>/dev/null; do :; done
  return "$ret"
}
wait_child

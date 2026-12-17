#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage:
  cr.sh <role> --name <session-name> [other claude options]                 start a new session
  cr.sh <role> --resume [session-name or session-id] [other claude options] resume a session

Start or resume a devflow-workflow session in the current directory. The role is architect or engineer.

Session names can be any format, such as architect-a or engineer-1, and must be unique on this machine.
Resume from the directory where the session was originally started. If you omit the session name, or the name is not unique, choose from the list.
Passing --name when resuming renames the session.

Environment variables:
  DEVFLOW_URL  address of the devflow service, default http://127.0.0.1:40700
  CR_CLAUDE    claude command or path to run, without arguments, default claude
EOF
}

die() {
  echo "cr.sh: $1" >&2
  exit "${2:-2}"
}

role=${1:-}
case "$role" in
  -h | --help)
    usage
    exit 0
    ;;
  architect | engineer) shift ;;
  '')
    usage >&2
    exit 2
    ;;
  *) die "unknown role ${role}; the role must be architect or engineer" ;;
esac

name=
named=0
resumed=0
forked=0
expect_name=0
for arg in "$@"; do
  if [ "$expect_name" -eq 1 ]; then
    name=$arg
    expect_name=0
    continue
  fi
  case "$arg" in
    --) die "-- is not allowed in arguments; the opening message is provided by this script" ;;
    -n | --name)
      named=1
      expect_name=1
      ;;
    --name=*)
      named=1
      name=${arg#--name=}
      ;;
    -r | --resume | --resume=*) resumed=1 ;;
    --fork-session) forked=1 ;;
    -c | --continue) die "${arg} is not supported; it does not select a role; use --resume to resume a specific session" ;;
  esac
done

if [ "$named" -eq 0 ] && [ "$resumed" -eq 0 ]; then
  die "A new session needs --name to set the session name, for example cr.sh $role --name $role-1; use --resume to resume"
fi
if [ "$named" -eq 1 ]; then
  case "$name" in
    '' | -*) die "--name needs a session name after it" ;;
  esac
fi

script=$(readlink -f -- "${BASH_SOURCE[0]}")
skill_dir=$(dirname -- "$(dirname -- "$script")")
for file in SKILL.md "references/$role.md" assets/mcp.json; do
  [ -f "$skill_dir/$file" ] || die "$skill_dir/${file} is missing; the devflow-workflow skill is not fully installed" 1
done

DEVFLOW_SESSION=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
DEVFLOW_URL=${DEVFLOW_URL:-http://127.0.0.1:40700}
DEVFLOW_URL=${DEVFLOW_URL%/}
export DEVFLOW_SESSION DEVFLOW_URL

if ! curl --silent --fail --noproxy '*' --max-time 5 --output /dev/null "$DEVFLOW_URL/health"; then
  die "devflow service did not respond (${DEVFLOW_URL}). Start the service and run again" 1
fi

prompt="You are the ${role} for this project and work according to the devflow-workflow skill. After every start, resume, context clear, or context compaction, read $skill_dir/SKILL.md and $skill_dir/references/$role.md in full from the beginning before doing anything else. When a scheduled notification check prompt arrives, follow the notification-checking steps in SKILL.md."

if [ "$resumed" -eq 1 ] && [ "$forked" -eq 0 ]; then
  prompt="${prompt} This session is a resumed session; the first time you register the session name after starting, set takeover to true."
  opening="This is a resumed session. Follow the session start and resume steps in SKILL.md, then continue with the work assigned to you."
else
  opening="This is a new session. Follow the session start and resume steps in SKILL.md."
fi

# --mcp-config accepts multiple values and must be followed by another option; put the opening message last, separated by --
exec "${CR_CLAUDE:-claude}" \
  --mcp-config "$skill_dir/assets/mcp.json" \
  --settings '{"permissions": {"allow": ["mcp__devflow"]}}' \
  --append-system-prompt "$prompt" \
  "$@" \
  -- "$opening"

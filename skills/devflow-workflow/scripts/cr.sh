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

Extra system prompt text goes in the other options as --append-system-prompt <text> or --append-system-prompt-file <file>, each as often as needed. cr.sh appends the texts, in the order written, after the role prompt and passes claude a single --append-system-prompt. Write them again when resuming.

To give one session extra settings, pass --settings <file-or-json> among the other options, at most once. cr.sh merges it with its own settings into the single --settings it passes to claude, and keeps its own permission rules and telemetry variables. Merging needs python3. Write it again when resuming.

Environment variables:
  DEVFLOW_URL        address of the devflow service, default http://127.0.0.1:40700
  DEVFLOW_TELEMETRY  set to 0 to turn off telemetry for the session, default on
  CR_CLAUDE          claude command or path to run, without arguments, default claude

A wrapper script named by CR_CLAUDE that appends its own system prompt should use --append-system-prompt-file; it takes effect together with the --append-system-prompt of cr.sh. Its own --append-system-prompt or --settings comes before those of cr.sh and is overridden by them.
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
extra_prompts=()
settings_given=0
settings_value=
rest=()

add_prompt_file() {
  local content
  if ! content=$(cat 2>/dev/null <"$2"); then
    die "$1: cannot read file $2"
  fi
  [ -z "$content" ] || extra_prompts+=("$content")
}

take_settings() {
  [ "$settings_given" -eq 0 ] || die "--settings was given more than once; only one is accepted, so merge them into one file or JSON object first"
  settings_given=1
  settings_value=$1
}

while [ "$#" -gt 0 ]; do
  arg=$1
  shift
  if [ "$expect_name" -eq 1 ]; then
    name=$arg
    expect_name=0
    rest+=("$arg")
    continue
  fi
  case "$arg" in
    --append-system-prompt | --append-system-prompt-file)
      [ "$#" -gt 0 ] || die "${arg} needs a value after it"
      if [ "$arg" = --append-system-prompt ]; then
        [ -z "$1" ] || extra_prompts+=("$1")
      else
        add_prompt_file "$arg" "$1"
      fi
      shift
      continue
      ;;
    --append-system-prompt=*)
      [ -z "${arg#--append-system-prompt=}" ] || extra_prompts+=("${arg#--append-system-prompt=}")
      continue
      ;;
    --append-system-prompt-file=*)
      add_prompt_file --append-system-prompt-file "${arg#--append-system-prompt-file=}"
      continue
      ;;
    --settings)
      [ "$#" -gt 0 ] || die "--settings needs a file or JSON object after it"
      take_settings "$1"
      shift
      continue
      ;;
    --settings=*)
      take_settings "${arg#--settings=}"
      continue
      ;;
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
  rest+=("$arg")
done
# ${rest[@]+...} keeps an empty array from failing under set -u on bash before 4.4.
set -- ${rest[@]+"${rest[@]}"}

if [ "$named" -eq 0 ] && [ "$resumed" -eq 0 ]; then
  die "A new session needs --name to set the session name, for example cr.sh $role --name $role-1; use --resume to resume"
fi
if [ "$named" -eq 1 ]; then
  case "$name" in
    '' | -*) die "--name needs a session name after it" ;;
  esac
fi

resolve_script() {
  local path=$1 dir target hops=0
  while [ -L "$path" ]; do
    hops=$((hops + 1))
    if [ "$hops" -gt 40 ]; then
      return 1
    fi
    target=$(readlink "$path") || return 1
    case "$target" in
      /*) path=$target ;;
      *) path=$(dirname -- "$path")/$target ;;
    esac
  done
  dir=$(CDPATH='' cd -P -- "$(dirname -- "$path")" 2>/dev/null && pwd -P) || return 1
  printf '%s/%s\n' "$dir" "$(basename -- "$path")"
}
if ! script=$(resolve_script "${BASH_SOURCE[0]}"); then
  die "cannot resolve script path ${BASH_SOURCE[0]}" 1
fi
skill_dir=$(dirname -- "$(dirname -- "$script")")
for file in SKILL.md "references/$role.md" assets/mcp.json; do
  [ -f "$skill_dir/$file" ] || die "$skill_dir/${file} is missing; the devflow-workflow skill is not fully installed" 1
done

DEVFLOW_SESSION=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
DEVFLOW_URL=${DEVFLOW_URL:-http://127.0.0.1:40700}
DEVFLOW_URL=${DEVFLOW_URL%/}
export DEVFLOW_SESSION DEVFLOW_URL

telemetry_enabled=1
if [ "${DEVFLOW_TELEMETRY:-}" = 0 ]; then
  telemetry_enabled=0
fi
unset DEVFLOW_TELEMETRY

telemetry_settings_env=
append_telemetry() {
  local name=$1 value=$2 escaped hex char n
  export "$name=$value"
  escaped=$value
  escaped=${escaped//\\/\\\\}
  escaped=${escaped//\"/\\\"}
  for n in {1..31}; do
    printf -v hex '%02x' "$n"
    printf -v char '%b' "\\x$hex"
    escaped=${escaped//"$char"/\\u00$hex}
  done
  if [ -n "$telemetry_settings_env" ]; then
    telemetry_settings_env="${telemetry_settings_env}, "
  fi
  telemetry_settings_env="${telemetry_settings_env}\"${name}\": \"${escaped}\""
}

if [ "$telemetry_enabled" -eq 1 ]; then
  resource_attributes="devflow.session=$DEVFLOW_SESSION"
  if [ -n "${OTEL_RESOURCE_ATTRIBUTES:-}" ]; then
    resource_attributes="${OTEL_RESOURCE_ATTRIBUTES},${resource_attributes}"
  fi
  append_telemetry CLAUDE_CODE_ENABLE_TELEMETRY 1
  append_telemetry OTEL_METRICS_EXPORTER otlp
  append_telemetry OTEL_LOGS_EXPORTER otlp
  append_telemetry OTEL_TRACES_EXPORTER none
  append_telemetry OTEL_EXPORTER_OTLP_PROTOCOL http/protobuf
  append_telemetry OTEL_EXPORTER_OTLP_METRICS_ENDPOINT "$DEVFLOW_URL/otel/v1/metrics"
  append_telemetry OTEL_EXPORTER_OTLP_LOGS_ENDPOINT "$DEVFLOW_URL/otel/v1/logs"
  append_telemetry OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE delta
  append_telemetry OTEL_LOG_USER_PROMPTS 0
  append_telemetry OTEL_LOG_ASSISTANT_RESPONSES 0
  append_telemetry OTEL_LOG_TOOL_DETAILS 0
  append_telemetry OTEL_LOG_TOOL_CONTENT 0
  append_telemetry OTEL_LOG_RAW_API_BODIES 0
  append_telemetry OTEL_LOG_MANAGED_SETTINGS 0
  append_telemetry OTEL_METRICS_INCLUDE_ACCOUNT_UUID false
  append_telemetry OTEL_METRICS_INCLUDE_VERSION true
  append_telemetry OTEL_RESOURCE_ATTRIBUTES "$resource_attributes"
fi

settings='{"permissions": {"allow": ["mcp__devflow", "mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"]}'
if [ -n "$telemetry_settings_env" ]; then
  settings="${settings}, \"env\": {${telemetry_settings_env}}"
fi
settings="${settings}}"

if [ "$settings_given" -eq 1 ]; then
  command -v python3 >/dev/null 2>&1 || die "--settings needs python3 to merge it with the settings of this script, and python3 was not found"
  merge_program=$(
    cat <<'PY'
import json, math, sys


def fail(message):
    print(message)
    sys.exit(1)


def reject_constant(name):
    raise ValueError("the constant " + name + " is not allowed in JSON")


def parse_float(text):
    number = float(text)
    if math.isinf(number):
        raise ValueError("the number " + text + " is out of range")
    return number


def merge(caller, own):
    merged = dict(caller)
    for key, value in own.items():
        if isinstance(merged.get(key), dict) and isinstance(value, dict):
            merged[key] = merge(merged[key], value)
        elif isinstance(merged.get(key), list) and isinstance(value, list):
            seen = set()
            items = []
            for item in merged[key] + value:
                token = json.dumps(item, sort_keys=True)
                if token not in seen:
                    seen.add(token)
                    items.append(item)
            merged[key] = items
        else:
            merged[key] = value
    return merged


value = sys.argv[1]
if value.lstrip().startswith("{"):
    text = value
else:
    try:
        with open(value, encoding="utf-8") as handle:
            text = handle.read()
    except (OSError, UnicodeDecodeError) as error:
        fail("cannot read the file " + value + ": " + str(error))
try:
    caller = json.loads(text, parse_constant=reject_constant, parse_float=parse_float)
    if not isinstance(caller, dict):
        fail("the value must be a JSON object")
    result = json.dumps(merge(caller, json.loads(sys.argv[2])), allow_nan=False)
except RecursionError:
    fail("the value is nested too deeply")
except ValueError as error:
    fail("the value is not valid JSON: " + str(error))
print(result)
PY
  )
  if ! merged=$(python3 -I -c "$merge_program" "$settings_value" "$settings"); then
    die "--settings: ${merged:-merging failed}"
  fi
  settings=$merged
fi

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
for part in ${extra_prompts[@]+"${extra_prompts[@]}"}; do
  prompt="${prompt}"$'\n\n'"${part}"
done

export CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1
export CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1

# --mcp-config accepts multiple values and must be followed by another option; put the opening message last, separated by --
exec "${CR_CLAUDE:-claude}" \
  --mcp-config "$skill_dir/assets/mcp.json" \
  --settings "$settings" \
  --append-system-prompt "$prompt" \
  "$@" \
  -- "$opening"

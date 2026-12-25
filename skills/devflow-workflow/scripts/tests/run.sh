#!/usr/bin/env bash
# Tests for cr.sh: a stand-in replaces claude and records the environment variables and arguments it receives.
# Usage: bash this-file. Needs curl and python3 and a git checkout of the repository. The temporary directory is created under .workflow/tmp/ of the checkout that contains this script, ignoring TMPDIR, and removed on every exit.
set -uo pipefail

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
cr=$here/../cr.sh
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
if ! root=$(git -C "$here" rev-parse --show-toplevel) ||
  ! git -C "$here" ls-files --error-unmatch -- "$(basename -- "$0")" >/dev/null; then
  echo "$here is not in a git checkout that tracks this script: run it from a git checkout of the repository" >&2
  exit 1
fi
root=$(CDPATH='' cd -- "$root" && pwd -P)
tmp_base=$root/.workflow/tmp
if ! mkdir -p -- "$tmp_base" || ! tmp_base=$(CDPATH='' cd -- "$tmp_base" && pwd -P) ||
  ! work=$(mktemp -d "$tmp_base/devflow-cr-test.XXXXXX"); then
  echo "cannot create a temporary directory under $tmp_base" >&2
  exit 1
fi
passed=0
failed=0

# Removes only the directory this script created, on every exit.
cleanup() {
  local status=$?
  [ -z "${server:-}" ] || kill "$server" 2>/dev/null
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

# Stand-in: write each DEVFLOW_ environment variable, each telemetry environment variable, each Claude Code switch the script exports and each argument on its own line. That record assumes arguments without newlines; a value that can contain them, such as the merged system prompt, is read from the NUL-delimited record in $CR_TEST_OUT.args.
cat >"$work/claude" <<'EOF'
#!/usr/bin/env bash
{
  env | grep -E '^(DEVFLOW_[A-Z]+|CLAUDE_CODE_ENABLE_TELEMETRY|CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG|CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS|OTEL_[A-Z0-9_]+)='
  for arg in "$@"; do printf 'arg:%s\n' "$arg"; done
} >"$CR_TEST_OUT"
printf '%s\0' "$@" >"$CR_TEST_OUT.args"
EOF
chmod +x "$work/claude"

# Reader for the NUL-delimited argument record, which keeps multi-line arguments whole.
# count <file> <arg>: how many arguments equal arg; prefixed <file> <text>: how many arguments start with text; value <file> <arg>: the argument after the first one equal to arg; has <file> <text>: exit 0 when an argument equals text; after <file> <arg>: the arguments after arg and its value, joined by |.
cat >"$work/args.py" <<'EOF'
import sys
args = open(sys.argv[1], "rb").read().decode().split("\0")[:-1]
cmd, arg = sys.argv[2], sys.argv[3]
if cmd == "count":
    print(args.count(arg))
elif cmd == "prefixed":
    print(sum(a.startswith(arg) for a in args))
elif cmd == "value":
    sys.stdout.write(args[args.index(arg) + 1])
elif cmd == "has":
    sys.exit(0 if arg in args else 1)
elif cmd == "after":
    sys.stdout.write("|".join(args[args.index(arg) + 2:]))
EOF

# Service that returns 200 only for /health, with a system-assigned port.
cat >"$work/health.py" <<'EOF'
import http.server, sys
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200 if self.path == "/health" else 404)
        self.end_headers()
    def log_message(self, *args):
        pass
server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(sys.argv[1], "w") as out:
    out.write(str(server.server_port))
server.serve_forever()
EOF
python3 -I "$work/health.py" "$work/port" &
server=$!
for _ in $(seq 50); do
  [ -s "$work/port" ] && break
  sleep 0.1
done
url=http://127.0.0.1:$(cat "$work/port")

telemetry_names=(
  CLAUDE_CODE_ENABLE_TELEMETRY
  OTEL_METRICS_EXPORTER
  OTEL_LOGS_EXPORTER
  OTEL_TRACES_EXPORTER
  OTEL_EXPORTER_OTLP_PROTOCOL
  OTEL_EXPORTER_OTLP_METRICS_ENDPOINT
  OTEL_EXPORTER_OTLP_LOGS_ENDPOINT
  OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE
  OTEL_LOG_USER_PROMPTS
  OTEL_LOG_ASSISTANT_RESPONSES
  OTEL_LOG_TOOL_DETAILS
  OTEL_LOG_TOOL_CONTENT
  OTEL_LOG_RAW_API_BODIES
  OTEL_LOG_MANAGED_SETTINGS
  OTEL_METRICS_INCLUDE_ACCOUNT_UUID
  OTEL_METRICS_INCLUDE_VERSION
  OTEL_RESOURCE_ATTRIBUTES
)
mkdir -p "$work/home"
# Tools the launched session may call without a permission prompt: the devflow tools, and the three peers tools that read its own address, join the service's topic and send messages to other sessions.
allow_json='["mcp__devflow", "mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"]'
run_path=${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}
env_extra=()

# run <directory> <args...>: run cr.sh in the directory with an empty environment apart from PATH, HOME and env_extra; results go to status, err, and $work/out.<number>.
# The standard input is the runner's own unless use_stdin names a file.
count=0
run() {
  local dir=$1
  shift
  count=$((count + 1))
  out=$work/out.$count
  if [ -n "${use_stdin-}" ]; then exec 3<"$use_stdin"; else exec 3<&0; fi
  err=$(CDPATH='' cd -- "$dir" && env -i PATH="$run_path" HOME="$work/home" "${env_extra[@]}" CR_CLAUDE="$work/claude" CR_TEST_OUT="$out" DEVFLOW_URL="${use_url-$url}" bash "$cr" "$@" 2>&1 >/dev/null <&3)
  status=$?
  exec 3<&-
}

ok() {
  passed=$((passed + 1))
}

bad() {
  failed=$((failed + 1))
  echo "failed: $1"
}

# Compare one environment variable.
env_is() {
  if grep -Fxq -- "$2=$3" "$out" 2>/dev/null; then ok; else bad "$1: $2 should be $3, got $(grep "^$2=" "$out" 2>/dev/null)"; fi
}

env_absent() {
  if grep -q "^$2=" "$out" 2>/dev/null; then bad "$1: $2 should not be set, got $(grep "^$2=" "$out" 2>/dev/null)"; else ok; fi
}

# Compare the DEVFLOW_ and telemetry environment variable names recorded for the run.
env_names_are() {
  local label=$1 expected=$2 names
  names=$(sed -n 's/^\([A-Z][A-Z0-9_]*\)=.*/\1/p' "$out" | grep -E '^(DEVFLOW_|CLAUDE_CODE_ENABLE_TELEMETRY$|OTEL_)' | sort)
  if [ "$names" = "$expected" ]; then ok; else bad "$label: environment variables set: $names"; fi
}

settings_of() {
  grep -A1 -Fx 'arg:--settings' "$out" 2>/dev/null | tail -1 | sed 's/^arg://'
}

session_of() {
  sed -n 's/^DEVFLOW_SESSION=//p' "$out"
}

# The telemetry environment expected for a session, one NAME<TAB>VALUE per line.
telemetry_expected() {
  local base_url=$1 session=$2 existing_attributes=${3:-} resource_attributes
  if [ -n "$existing_attributes" ]; then
    resource_attributes="$existing_attributes,devflow.session=$session"
  else
    resource_attributes="devflow.session=$session"
  fi
  printf '%s\t%s\n' \
    CLAUDE_CODE_ENABLE_TELEMETRY 1 \
    OTEL_METRICS_EXPORTER otlp \
    OTEL_LOGS_EXPORTER otlp \
    OTEL_TRACES_EXPORTER none \
    OTEL_EXPORTER_OTLP_PROTOCOL http/protobuf \
    OTEL_EXPORTER_OTLP_METRICS_ENDPOINT "$base_url/otel/v1/metrics" \
    OTEL_EXPORTER_OTLP_LOGS_ENDPOINT "$base_url/otel/v1/logs" \
    OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE delta \
    OTEL_LOG_USER_PROMPTS 0 \
    OTEL_LOG_ASSISTANT_RESPONSES 0 \
    OTEL_LOG_TOOL_DETAILS 0 \
    OTEL_LOG_TOOL_CONTENT 0 \
    OTEL_LOG_RAW_API_BODIES 0 \
    OTEL_LOG_MANAGED_SETTINGS 0 \
    OTEL_METRICS_INCLUDE_ACCOUNT_UUID false \
    OTEL_METRICS_INCLUDE_VERSION true \
    OTEL_RESOURCE_ATTRIBUTES "$resource_attributes"
}

# Check the same telemetry environment in both the launch environment and the --settings env, and the Claude Code switches the script exports to the launch environment only.
check_telemetry_env() {
  local label=$1 session=$2 existing_attributes=${3:-} expected key value settings
  expected=$(telemetry_expected "$url" "$session" "$existing_attributes")
  while IFS=$'\t' read -r key value; do
    env_is "$label launch env" "$key" "$value"
  done <<<"$expected"
  env_is "$label launch env" CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG 1
  env_is "$label launch env" CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS 1
  settings=$(settings_of)
  if python3 -I - "$settings" "$expected" "$allow_json" <<'PY'
import json, sys
try:
    settings = json.loads(sys.argv[1])
except Exception:
    sys.exit(1)
expected = {}
for line in sys.argv[2].splitlines():
    key, value = line.split("\t", 1)
    expected[key] = value
if set(settings) != {"permissions", "env"}:
    sys.exit(1)
if settings["permissions"] != {"allow": json.loads(sys.argv[3])}:
    sys.exit(1)
if settings["env"] != expected:
    sys.exit(1)
PY
  then ok; else bad "$label --settings env: $settings"; fi
}

check_settings_without_env() {
  local label=$1 settings
  settings=$(settings_of)
  if python3 -I -c 'import json,sys; sys.exit(json.loads(sys.argv[1]) != {"permissions": {"allow": json.loads(sys.argv[2])}})' "$settings" "$allow_json"; then ok; else bad "$label --settings: $settings"; fi
}

# Fail with an exit code, without starting claude; the error contains the expected text.
rejected() {
  if [ "$status" -eq "$2" ] && [ ! -e "$out" ] && [[ $err == *"$3"* ]]; then
    ok
  else
    bad "$1: exit code ${status}, output $err"
  fi
}

# A directory name with spaces still starts normally.
mkdir -p "$work/My Project"
run "$work/My Project" architect --name architect-a
if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "directory with spaces: exit code ${status}, $err"; fi

# Arguments for a new session.
dir=$work/plain
mkdir -p "$dir"
run "$dir" architect --name architect-a --model opus
env_is "new session" DEVFLOW_URL "$url"
names=$(grep -o '^DEVFLOW_[A-Z]*' "$out" | sort | tr '\n' ' ')
if [ "$names" = "DEVFLOW_SESSION DEVFLOW_URL " ]; then ok; else bad "variables set by the script: $names"; fi
# Every variable referenced by the MCP config must be set by the script; otherwise Claude Code sends ${variable} through literally.
for name in $(grep -oE '[{][A-Z_]+[}]' "$here/../../assets/mcp.json" | tr -d '{}' | sort -u); do
  if grep -q "^$name=." "$out"; then ok; else bad "MCP config references unset variable $name"; fi
done
first=$(grep '^DEVFLOW_SESSION=' "$out")
session=$(session_of)
if [[ $session =~ ^[0-9a-f]{32}$ ]]; then ok; else bad "session key format: $first"; fi
args=$(sed -n 's/^arg://p' "$out")
case $args in
  --mcp-config*/assets/mcp.json*--settings*mcp__devflow*--append-system-prompt*architect.md*"--name
architect-a
--model
opus
--
This is a new session."*) ok ;;
  *) bad "new session arguments: $args" ;;
esac
# The devflow tools and the three peers tools are allowed, and the telemetry environment is set in both places.
check_telemetry_env "new session" "$session"
# An unattended session reads its peers address, joins the topic and messages other sessions without a prompt; no other peers tool is allowed.
peers_allowed() {
  python3 -I -c 'import json,sys; a = json.loads(sys.argv[1])["permissions"]["allow"]; sys.exit([t for t in a if t.startswith("mcp__peer")] != ["mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"])' "$(settings_of)"
}
if peers_allowed; then ok; else bad "new session does not allow exactly the peers list_agents, join_topic and send_message tools: $(settings_of)"; fi
expected_names=$( { telemetry_expected "$url" "$session"; printf 'DEVFLOW_SESSION\t%s\nDEVFLOW_URL\t%s\n' "$session" "$url"; } | cut -f1 | sort)
env_names_are "new session" "$expected_names"
role_text() {
  grep -A1 -Fx 'arg:--append-system-prompt' "$out" 2>/dev/null | tail -1
}
if role_text | grep -q 'architect-a'; then bad "role prompt mentions session name"; else ok; fi
# Only a resumed session takes over the original name directly.
if role_text | grep -q 'set takeover to true'; then bad "new session role prompt mentions takeover"; else ok; fi

# Telemetry endpoints use DEVFLOW_URL, including after removing a trailing slash.
use_url=$url/
run "$dir" engineer --name engineer-1
use_url=$url
env_is "trailing slash URL" DEVFLOW_URL "$url"
check_telemetry_env "trailing slash URL" "$(session_of)"

# Existing resource attributes are kept and devflow.session is appended.
env_extra=('OTEL_RESOURCE_ATTRIBUTES=service.name=devflow,deployment.environment=test')
run "$dir" architect --name architect-b
env_extra=()
check_telemetry_env "existing resource attributes" "$(session_of)" "service.name=devflow,deployment.environment=test"

# Empty resource attributes get only the session item.
env_extra=('OTEL_RESOURCE_ATTRIBUTES=')
run "$dir" engineer --name engineer-2
env_extra=()
check_telemetry_env "empty resource attributes" "$(session_of)"

# Control characters in environment values are escaped in the --settings JSON.
control_attributes=$'a\bb\fc\x01d\ne\rf\tg"h\\i\x1fj'
env_extra=("OTEL_RESOURCE_ATTRIBUTES=$control_attributes")
run "$dir" architect --name architect-control
env_extra=()
if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "control characters: exit code ${status}, $err"; fi
control_session=$(session_of)
control_expected="${control_attributes},devflow.session=${control_session}"
control_settings=$(settings_of)
if python3 -I - "$control_settings" "$control_expected" "$allow_json" <<'PY'
import json, sys
try:
    settings = json.loads(sys.argv[1])
except Exception:
    sys.exit(1)
if set(settings) != {"permissions", "env"}:
    sys.exit(1)
if settings["permissions"] != {"allow": json.loads(sys.argv[3])}:
    sys.exit(1)
if settings["env"].get("OTEL_RESOURCE_ATTRIBUTES") != sys.argv[2]:
    sys.exit(1)
PY
then ok; else bad "control characters --settings: $control_settings"; fi

# Other OTEL variables supplied by the caller reach claude unchanged and are not added to the --settings env.
env_extra=('OTEL_SERVICE_NAME=devflow-test' 'OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318')
run "$dir" engineer --name engineer-otel
env_extra=()
env_is "inherited OTEL variables" OTEL_SERVICE_NAME devflow-test
env_is "inherited OTEL variables" OTEL_EXPORTER_OTLP_ENDPOINT http://127.0.0.1:4318
check_telemetry_env "inherited OTEL variables" "$(session_of)"
otel_session=$(session_of)
expected_names=$( { telemetry_expected "$url" "$otel_session"; printf 'DEVFLOW_SESSION\t%s\nDEVFLOW_URL\t%s\nOTEL_SERVICE_NAME\tdevflow-test\nOTEL_EXPORTER_OTLP_ENDPOINT\t%s\n' "$otel_session" "$url" http://127.0.0.1:4318; } | cut -f1 | sort)
env_names_are "inherited OTEL variables" "$expected_names"

# Variables in the test runner's environment do not leak into runs.
OTEL_SERVICE_NAME=host-test run "$dir" engineer --name engineer-host-env
env_absent "host environment isolation" OTEL_SERVICE_NAME
expected_names=$( { telemetry_expected "$url" "$(session_of)"; printf 'DEVFLOW_SESSION\t%s\nDEVFLOW_URL\t%s\n' "$(session_of)" "$url"; } | cut -f1 | sort)
env_names_are "host environment isolation" "$expected_names"

# DEVFLOW_TELEMETRY=0 leaves telemetry variables out of both places.
env_extra=(DEVFLOW_TELEMETRY=0)
run "$dir" engineer --name engineer-3
env_extra=()
if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "telemetry off: exit code ${status}, $err"; fi
for name in "${telemetry_names[@]}"; do
  env_absent "telemetry off" "$name"
done
env_absent "telemetry off" DEVFLOW_TELEMETRY
env_is "telemetry off" DEVFLOW_URL "$url"
env_is "telemetry off" CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG 1
env_is "telemetry off" CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS 1
if [[ $(session_of) =~ ^[0-9a-f]{32}$ ]]; then ok; else bad "telemetry off session key: $(session_of)"; fi
check_settings_without_env "telemetry off"
env_names_are "telemetry off" "$(printf '%s\n' DEVFLOW_SESSION DEVFLOW_URL | sort)"

# MCP events are on whatever value the caller's environment has.
for value in 0 ""; do
  label=${value:-empty}
  env_extra=(CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS="$value")
  run "$dir" engineer --name engineer-3
  env_extra=()
  if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "caller MCP events $label: exit code ${status}, $err"; fi
  env_is "caller MCP events $label" CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS 1
done

# Session names can be any format and are passed to claude unchanged.
for name in architect-a Engineer_1 "my session" backend; do
  run "$dir" engineer --name "$name"
  if [ "$status" -eq 0 ] && grep -Fxq -- "arg:$name" "$out"; then ok; else bad "session name ${name}: exit code ${status}, $err"; fi
done

# Resume arguments are passed to claude unchanged, and the session key is new.
run "$dir" engineer --resume engineer-1 --model opus
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *engineer.md*"--resume
engineer-1
--model
opus
--
This is a resumed session."*) ok ;;
  *) bad "resume arguments: $args" ;;
esac
if [ "$(grep '^DEVFLOW_SESSION=' "$out")" != "$first" ]; then ok; else bad "session key did not change on resume"; fi
check_telemetry_env "resume" "$(session_of)"
if peers_allowed; then ok; else bad "resumed session does not allow exactly the peers list_agents, join_topic and send_message tools: $(settings_of)"; fi
if role_text | grep -q 'set takeover to true'; then ok; else bad "resumed role prompt does not mention takeover: $(role_text)"; fi
run "$dir" engineer --resume
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *"--resume
--
This is a resumed session."*) ok ;;
  *) bad "arguments from choosing a session from the list: $args" ;;
esac
run "$dir" engineer --resume engineer-1 --name engineer-9
if grep -q 'This is a resumed session' "$out" 2>/dev/null; then ok; else bad "renaming on resume: $err"; fi
# A session forked with --fork-session on resume is a new session and does not take over the original name.
run "$dir" engineer --resume engineer-1 --fork-session
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *"--resume
engineer-1
--fork-session
--
This is a new session."*) ok ;;
  *) bad "--fork-session arguments: $args" ;;
esac
check_telemetry_env "fork resume" "$(session_of)"
if role_text | grep -q 'set takeover to true'; then bad "--fork-session role prompt mentions takeover"; else ok; fi

# Caller-supplied system prompt text is merged into the single inline --append-system-prompt.
prompt_count() { python3 -I "$work/args.py" "$out.args" count "$1"; }
prompt_value() { python3 -I "$work/args.py" "$out.args" value "$1"; }
arg_present() { python3 -I "$work/args.py" "$out.args" has "$1"; }
# Exactly one argument starts with --append-system-prompt, and it is that option itself: neither the option with = nor --append-system-prompt-file reached claude.
single_prompt_option() { [ "$(python3 -I "$work/args.py" "$out.args" prefixed --append-system-prompt)" = 1 ] && [ "$(prompt_count --append-system-prompt)" = 1 ]; }
run "$dir" engineer --name engineer-1
base_prompt=$(prompt_value --append-system-prompt)
run "$dir" engineer --name engineer-1 --append-system-prompt "caller text"
if [ "$(prompt_count --append-system-prompt)" = 1 ]; then ok; else bad "inline option: expected exactly one --append-system-prompt, got $(prompt_count --append-system-prompt)"; fi
if [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"caller text" ]; then ok; else bad "inline option: merged prompt: $(prompt_value --append-system-prompt)"; fi
if arg_present "caller text"; then bad "inline option: caller text is still a separate argument"; else ok; fi
printf 'text from file\n' >"$work/extra.md"
run "$dir" engineer --name engineer-1 --append-system-prompt-file "$work/extra.md"
if [ "$(prompt_count --append-system-prompt-file)" = 0 ]; then ok; else bad "file option: --append-system-prompt-file was passed to claude"; fi
if [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"text from file" ]; then ok; else bad "file option: merged prompt: $(prompt_value --append-system-prompt)"; fi
# The = spelling is handled the same way.
run "$dir" engineer --name engineer-1 --append-system-prompt=caller=text --append-system-prompt-file="$work/extra.md"
if single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"caller=text"$'\n\n'"text from file" ]; then ok; else bad "= spelling: $(prompt_value --append-system-prompt)"; fi
# Inline and file texts interleave in the order written, after the role prompt.
printf 'file two\n\nwith blank line\n\n' >"$work/extra2.md"
run "$dir" engineer --name engineer-1 --append-system-prompt one --append-system-prompt-file "$work/extra.md" --append-system-prompt=three --append-system-prompt-file="$work/extra2.md" --append-system-prompt five
expected=$base_prompt$'\n\n'"one"$'\n\n'"text from file"$'\n\n'"three"$'\n\n'"file two"$'\n\n'"with blank line"$'\n\n'"five"
if single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$expected" ]; then ok; else bad "several texts: $(prompt_value --append-system-prompt)"; fi
# A resumed session keeps the takeover sentence first, then the caller texts.
run "$dir" engineer --resume engineer-1 --append-system-prompt "caller text"
resume_prompt=$(prompt_value --append-system-prompt)
case $resume_prompt in
  "$base_prompt This session is a resumed session;"*"set takeover to true."$'\n\n'"caller text") ok ;;
  *) bad "resume with caller text: $resume_prompt" ;;
esac
# Values that look like options are text, not options.
run "$dir" engineer --name engineer-1 --append-system-prompt -- --append-system-prompt -c --append-system-prompt-file "$work/extra.md"
if [ "$status" -eq 0 ] && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"--"$'\n\n'"-c"$'\n\n'"text from file" ]; then ok; else bad "option-like values: exit code ${status}, $err"; fi
# A value that names an option neither resumes nor renames the session.
run "$dir" engineer --name engineer-1 --append-system-prompt --resume
if [ "$status" -eq 0 ] && single_prompt_option && [[ $(prompt_value --append-system-prompt) == "$base_prompt"$'\n\n'"--resume" ]] && [ "$(prompt_count --resume)" = 0 ]; then ok; else bad "value --resume: exit code ${status}, $err"; fi
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--name|engineer-1|--|This is a new session."*) ok ;;
  *) bad "value --resume: arguments: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac
run "$dir" engineer --name engineer-1 --append-system-prompt --name
if [ "$status" -eq 0 ] && single_prompt_option && [[ $(prompt_value --append-system-prompt) == "$base_prompt"$'\n\n'"--name" ]] && [ "$(prompt_count --name)" = 1 ]; then ok; else bad "value --name: exit code ${status}, $err"; fi
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--name|engineer-1|--|This is a new session."*) ok ;;
  *) bad "value --name: arguments: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac
# Empty text and empty files add nothing.
: >"$work/empty.md"
run "$dir" engineer --name engineer-1 --append-system-prompt "" --append-system-prompt-file "$work/empty.md" --append-system-prompt=
if single_prompt_option && [ "$(prompt_count --append-system-prompt-file)" = 0 ] && [ "$(prompt_value --append-system-prompt)" = "$base_prompt" ]; then ok; else bad "empty texts: $(prompt_value --append-system-prompt)"; fi
# Errors name the option and do not start claude.
run "$dir" engineer --name engineer-1 --append-system-prompt
rejected "--append-system-prompt without a value" 2 "cr.sh: --append-system-prompt needs a value"
run "$dir" engineer --name engineer-1 --append-system-prompt-file
rejected "--append-system-prompt-file without a value" 2 "cr.sh: --append-system-prompt-file needs a value"
run "$dir" engineer --name engineer-1 --append-system-prompt-file "$work/no-such-file.md"
rejected "missing prompt file" 2 "cr.sh: --append-system-prompt-file: cannot read file"
run "$dir" engineer --name engineer-1 --append-system-prompt-file="$work/no-such-file.md"
rejected "missing prompt file with =" 2 "cr.sh: --append-system-prompt-file: cannot read file"
# A value of - is a file name, never the standard input: with text on the standard input, a missing file named - is still an error, and a file named - in the directory is read.
printf 'text from stdin\n' >"$work/stdin.txt"
use_stdin=$work/stdin.txt
run "$dir" engineer --name engineer-1 --append-system-prompt-file -
rejected "prompt file - is not the standard input" 2 "cr.sh: --append-system-prompt-file: cannot read file"
run "$dir" engineer --name engineer-1 --append-system-prompt-file=-
rejected "prompt file=- is not the standard input" 2 "cr.sh: --append-system-prompt-file: cannot read file"
mkdir -p "$work/dash"
printf 'text from dash file\n' >"$work/dash/-"
run "$work/dash" engineer --name engineer-1 --append-system-prompt-file -
if [ "$status" -eq 0 ] && single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"text from dash file" ]; then ok; else bad "file named -: exit code ${status}, $err"; fi
unset use_stdin
# These errors come before the service is contacted: with no service running they still exit 2, not 1.
use_url=http://127.0.0.1:9
run "$dir" engineer --name engineer-1 --append-system-prompt
rejected "--append-system-prompt without a value, service not running" 2 "cr.sh: --append-system-prompt needs a value"
run "$dir" engineer --name engineer-1 --append-system-prompt-file
rejected "--append-system-prompt-file without a value, service not running" 2 "cr.sh: --append-system-prompt-file needs a value"
run "$dir" engineer --name engineer-1 --append-system-prompt-file "$work/no-such-file.md"
rejected "missing prompt file, service not running" 2 "cr.sh: --append-system-prompt-file: cannot read file"
unset use_url
# The other arguments keep their order and are passed unchanged.
run "$dir" engineer --model opus --append-system-prompt "caller text" --name engineer-1 --append-system-prompt-file "$work/extra.md" --fork-session --resume engineer-1
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--model|opus|--name|engineer-1|--fork-session|--resume|engineer-1|--|This is a new session."*) ok ;;
  *) bad "other arguments: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac

# A caller's --settings is merged with the script's own settings into the single --settings claude receives.
# one_settings <label> <caller value>: exactly one argument starts with --settings and it is --settings itself, so neither the = spelling nor a second option reached claude; the caller's value is not an argument of its own.
one_settings() {
  local label=$1 caller=$2 prefixed
  prefixed=$(python3 -I "$work/args.py" "$out.args" prefixed --settings)
  if [ "$prefixed" = 1 ] && [ "$(prompt_count --settings)" = 1 ]; then ok; else bad "$label: expected exactly one --settings argument, got $prefixed starting with --settings and $(prompt_count --settings) equal to it"; fi
  if arg_present "$caller"; then bad "$label: the caller's --settings value was passed on its own"; else ok; fi
}

# settings_holds <label> <python expression over the parsed --settings value s>
settings_holds() {
  local settings
  settings=$(settings_of)
  if python3 -I -c 'import json, sys; s = json.loads(sys.argv[1]); sys.exit(not eval(sys.argv[2]))' "$settings" "$2"; then ok; else bad "$1: $settings"; fi
}

script_rules_kept='all(r in s["permissions"]["allow"] for r in ["mcp__devflow", "mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"])'
telemetry_kept='s["env"]["CLAUDE_CODE_ENABLE_TELEMETRY"] == "1" and s["env"]["OTEL_METRICS_EXPORTER"] == "otlp"'

caller_json='{"sandbox": {"enabled": true}}'
run "$dir" engineer --name engineer-1 --settings "$caller_json"
one_settings "caller --settings" "$caller_json"
settings_holds "caller --settings merged" 's["sandbox"]["enabled"] is True'
settings_holds "caller --settings keeps the script rules" "$script_rules_kept"
settings_holds "caller --settings keeps telemetry" "$telemetry_kept"

run "$dir" engineer --name engineer-1 --settings="$caller_json"
one_settings "caller --settings=" "$caller_json"
settings_holds "caller --settings= merged" 's["sandbox"]["enabled"] is True'

run "$dir" engineer --name engineer-1 --model opus --settings="$caller_json" --fork-session
one_settings "caller --settings= among other arguments" "$caller_json"
settings_holds "caller --settings= among other arguments merged" 's["sandbox"]["enabled"] is True'
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--name|engineer-1|--model|opus|--fork-session|--|This is a new session."*) ok ;;
  *) bad "arguments around --settings=: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac

# A value that does not start with { is a file path; the path itself is not passed to claude.
printf '%s\n' '{"model": "opus", "sandbox": {"enabled": true}}' >"$work/caller.json"
run "$dir" engineer --name engineer-1 --settings "$work/caller.json"
one_settings "caller settings file" "$work/caller.json"
settings_holds "caller settings file merged" 's["model"] == "opus" and s["sandbox"]["enabled"] is True'
settings_holds "caller settings file keeps the script rules" "$script_rules_kept"
settings_holds "caller settings file keeps telemetry" "$telemetry_kept"
run "$dir" engineer --name engineer-1 --model opus --settings="$work/caller.json" --fork-session
one_settings "caller --settings=file" "$work/caller.json"
if grep -Fq -- "$work/caller.json" "$out"; then bad "caller --settings=file: the path was passed to claude"; else ok; fi
settings_holds "caller --settings=file merged" 's["model"] == "opus" and s["sandbox"]["enabled"] is True'
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--name|engineer-1|--model|opus|--fork-session|--|This is a new session."*) ok ;;
  *) bad "arguments around --settings=file: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac

# Lists are joined with the caller's items first and without duplicates, including duplicates inside the caller's own list.
run "$dir" engineer --name engineer-1 --settings '{"permissions": {"allow": ["Bash(ls)", "mcp__devflow", "Bash(ls)"], "deny": ["Bash(rm)"]}}'
settings_holds "caller permission lists" 's["permissions"]["allow"] == ["Bash(ls)", "mcp__devflow", "mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"] and s["permissions"]["deny"] == ["Bash(rm)"]'

# For a key both sides set to a plain value, the script's value wins; the caller's other env variables stay.
run "$dir" engineer --name engineer-1 --settings '{"env": {"CLAUDE_CODE_ENABLE_TELEMETRY": "0", "MY_VAR": "x"}}'
settings_holds "caller env" 's["env"]["CLAUDE_CODE_ENABLE_TELEMETRY"] == "1" and s["env"]["MY_VAR"] == "x"'
settings_holds "caller env keeps the other telemetry variables" "$telemetry_kept"

# The caller's keys come first and non-ASCII characters are written as \uXXXX escapes.
run "$dir" engineer --name engineer-1 --settings '{"note": "caf'$'\xc3\xa9'$'", "sandbox": {}}'
if [ "$(python3 -I -c 'import json, sys; print(list(json.loads(sys.argv[1]))[:2] == ["note", "sandbox"], sys.argv[1].isascii() and "\\u00e9" in sys.argv[1])' "$(settings_of)")" = "True True" ]; then ok; else bad "caller key order and escapes: $(settings_of)"; fi

# With telemetry off the result has no telemetry variables, only the caller's env.
env_extra=(DEVFLOW_TELEMETRY=0)
run "$dir" engineer --name engineer-1 --settings '{"env": {"MY_VAR": "x"}}'
env_extra=()
one_settings "caller --settings, telemetry off" '{"env": {"MY_VAR": "x"}}'
settings_holds "caller --settings, telemetry off" 's["env"] == {"MY_VAR": "x"}'
settings_holds "caller --settings, telemetry off, keeps the script rules" "$script_rules_kept"

# Resuming merges the same way, and the other arguments keep their order.
run "$dir" engineer --resume engineer-1 --model opus --settings "$caller_json" --fork-session
one_settings "resume with --settings" "$caller_json"
settings_holds "resume with --settings merged" 's["sandbox"]["enabled"] is True'
settings_holds "resume with --settings keeps the script rules" "$script_rules_kept"
settings_holds "resume with --settings keeps telemetry" "$telemetry_kept"
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  "--resume|engineer-1|--model|opus|--fork-session|--|This is a new session."*) ok ;;
  *) bad "arguments around --settings on resume: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac

# Both options on one command line, in either order: each reaches claude exactly once with its own content.
run "$dir" engineer --name engineer-1 --append-system-prompt "caller text" --settings "$caller_json" --model opus
one_settings "prompt then settings" "$caller_json"
settings_holds "prompt then settings merged" 's["sandbox"]["enabled"] is True and "mcp__devflow" in s["permissions"]["allow"]'
if single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"caller text" ]; then ok; else bad "prompt then settings: $(prompt_value --append-system-prompt)"; fi
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  *"--name|engineer-1|--model|opus|--|This is a new session."*) ok ;;
  *) bad "prompt then settings: arguments: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac
run "$dir" engineer --name engineer-1 --settings "$caller_json" --append-system-prompt "caller text" --model opus
one_settings "settings then prompt" "$caller_json"
settings_holds "settings then prompt merged" 's["sandbox"]["enabled"] is True and "mcp__devflow" in s["permissions"]["allow"]'
if single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"caller text" ]; then ok; else bad "settings then prompt: $(prompt_value --append-system-prompt)"; fi
case $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt) in
  *"--name|engineer-1|--model|opus|--|This is a new session."*) ok ;;
  *) bad "settings then prompt: arguments: $(python3 -I "$work/args.py" "$out.args" after --append-system-prompt)" ;;
esac

# The value of --append-system-prompt is text even when it is --settings, and the script's own --settings is unchanged.
run "$dir" engineer --name engineer-1 --append-system-prompt --settings
if [ "$status" -eq 0 ] && single_prompt_option && [ "$(prompt_value --append-system-prompt)" = "$base_prompt"$'\n\n'"--settings" ]; then ok; else bad "prompt text --settings: exit code ${status}, $err"; fi
if [ "$(python3 -I "$work/args.py" "$out.args" prefixed --settings)" = 1 ] && [ "$(prompt_count --settings)" = 1 ]; then ok; else bad "prompt text --settings: expected exactly one --settings argument"; fi
check_telemetry_env "prompt text --settings" "$(session_of)"

# Without a caller --settings the script's own value is passed unchanged, and python3 is not needed.
mkdir -p "$work/nopython"
for tool in bash env od tr dirname basename readlink curl cat; do
  ln -sf "$(command -v "$tool")" "$work/nopython/$tool"
done
saved_run_path=$run_path
run_path=$work/nopython
env_extra=(DEVFLOW_TELEMETRY=0)
run "$dir" engineer --name engineer-1
env_extra=()
if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "no --settings without python3: exit code ${status}, $err"; fi
if [ "$(settings_of)" = '{"permissions": {"allow": ["mcp__devflow", "mcp__peer__list_agents", "mcp__peer__join_topic", "mcp__peer__send_message"]}}' ]; then ok; else bad "no --settings: $(settings_of)"; fi
run_path=$saved_run_path

# A bad --settings fails with exit code 2 before claude starts.
run "$dir" engineer --name engineer-1 --settings "$caller_json" --settings "$caller_json"
rejected "two --settings" 2 "cr.sh: --settings was given more than once"
run "$dir" engineer --name engineer-1 --settings "$caller_json" --settings="$caller_json"
rejected "--settings and --settings=" 2 "cr.sh: --settings was given more than once"
run "$dir" engineer --name engineer-1 --settings
rejected "--settings without a value" 2 "cr.sh: --settings needs a file or JSON object"
run "$dir" engineer --name engineer-1 --settings "$work/no-such-file.json"
rejected "--settings file that does not exist" 2 "cr.sh: --settings: cannot read the file"
printf '%s\n' '{"sandbox": ' >"$work/broken.json"
run "$dir" engineer --name engineer-1 --settings "$work/broken.json"
rejected "--settings file with invalid JSON" 2 "cr.sh: --settings: the value is not valid JSON"
run "$dir" engineer --name engineer-1 --settings '{"sandbox": '
rejected "--settings inline invalid JSON" 2 "cr.sh: --settings: the value is not valid JSON"
printf '%s\n' '["a"]' >"$work/array.json"
run "$dir" engineer --name engineer-1 --settings "$work/array.json"
rejected "--settings file that is not an object" 2 "cr.sh: --settings: the value must be a JSON object"
run "$dir" engineer --name engineer-1 --settings -c
rejected "--settings value that looks like an option" 2 "cr.sh: --settings: cannot read the file -c"
run "$dir" engineer --name engineer-1 --settings '{"a": NaN}'
rejected "--settings with NaN" 2 "cr.sh: --settings: the value is not valid JSON"
run "$dir" engineer --name engineer-1 --settings '{"a": [Infinity]}'
rejected "--settings with Infinity" 2 "cr.sh: --settings: the value is not valid JSON"
run "$dir" engineer --name engineer-1 --settings '{"a": -Infinity}'
rejected "--settings with -Infinity" 2 "cr.sh: --settings: the value is not valid JSON"
run "$dir" engineer --name engineer-1 --settings '{"a": 1e400}'
rejected "--settings with a number out of range" 2 "cr.sh: --settings: the value is not valid JSON"
python3 -I -c 'print("{\"a\": " + "[" * 1000000 + "]" * 1000000 + "}")' >"$work/deep.json"
run "$dir" engineer --name engineer-1 --settings "$work/deep.json"
rejected "--settings nested too deeply" 2 "cr.sh: --settings: the value is nested too deeply"
if [ -n "$err" ] && [[ $err != *$'\n'* ]]; then ok; else bad "--settings nested too deeply: standard error is not one line: $(printf '%s' "$err" | head -c 300)"; fi
run_path=$work/nopython
run "$dir" engineer --name engineer-1 --settings "$caller_json"
run_path=$saved_run_path
rejected "--settings without python3" 2 "cr.sh: --settings needs python3"

# The same errors happen before the service is contacted: with nothing listening they still exit with code 2, not 1.
use_url=http://127.0.0.1:9
run "$dir" engineer --name engineer-1 --settings "$caller_json" --settings "$caller_json"
rejected "two --settings, service not running" 2 "cr.sh: --settings was given more than once"
run "$dir" engineer --name engineer-1 --settings
rejected "--settings without a value, service not running" 2 "cr.sh: --settings needs a file or JSON object"
run_path=$work/nopython
run "$dir" engineer --name engineer-1 --settings "$caller_json"
run_path=$saved_run_path
rejected "--settings without python3, service not running" 2 "cr.sh: --settings needs python3"
run "$dir" engineer --name engineer-1 --settings "$work/broken.json"
rejected "--settings file with invalid JSON, service not running" 2 "cr.sh: --settings: the value is not valid JSON"
run "$dir" engineer --name engineer-1 --settings '{"a": NaN}'
rejected "--settings with NaN, service not running" 2 "cr.sh: --settings: the value is not valid JSON"
unset use_url

# Run through a symlink.
ln -s "$here/../cr.sh" "$work/link.sh"
direct=$cr
cr=$work/link.sh
run "$dir" engineer --name=engineer-1
config=$(grep -A1 -Fx 'arg:--mcp-config' "$out" 2>/dev/null | tail -1 | sed 's/^arg://')
if [ -f "$config" ]; then ok; else bad "MCP config not found when run through a symlink: $config $err"; fi
cr=$direct

# Symlink resolution works with a macOS-style readlink that accepts only a single plain path.
real_readlink=$(command -v readlink)
cat >"$work/readlink" <<EOF
#!/usr/bin/env bash
if [ "\$#" -ne 1 ] || [ "\${1#-}" != "\$1" ]; then
  echo "readlink: illegal option" >&2
  exit 1
fi
exec "$real_readlink" "\$1"
EOF
chmod +x "$work/readlink"
mkdir -p "$work/rel/start" "$work/rel/sub" "$work/My Link Dir"
rel_to_cr=$(python3 -I -c 'import os, sys; print(os.path.relpath(sys.argv[1], sys.argv[2]))' "$cr" "$work/rel/start")
ln -s "$rel_to_cr" "$work/rel/start/link.sh"
ln -s ../start/link.sh "$work/rel/sub/hop.sh"
ln -s ../rel/sub/hop.sh "$work/My Link Dir/space hop.sh"
saved_run_path=$run_path
run_path="$work:$run_path"
for link in "$work/link.sh" "$work/rel/sub/hop.sh" "$work/My Link Dir/space hop.sh"; do
  cr=$link
  run "$dir" engineer --name=engineer-1
  config=$(grep -A1 -Fx 'arg:--mcp-config' "$out" 2>/dev/null | tail -1 | sed 's/^arg://')
  if [ "$status" -eq 0 ] && [ -e "$out" ] && [ -f "$config" ]; then ok; else bad "symlink with portable readlink ($link): exit code ${status}, MCP config ${config} $err"; fi
done
cr=$direct
run_path=$saved_run_path

# A broken symlink fails before launching claude.
ln -s "$work/no-such-dir/cr.sh" "$work/broken.sh"
cr=$work/broken.sh
run "$dir" engineer --name engineer-1
if [ "$status" -ne 0 ] && [ ! -e "$out" ]; then ok; else bad "broken symlink: exit code ${status}, $err"; fi
cr=$direct

# Error cases.
run "$dir"
rejected "missing role" 2 "Usage"
run "$dir" tester --name tester-1
rejected "unknown role" 2 "unknown role tester"
run "$dir" engineer
rejected "new session without a session name" 2 "--name"
run "$dir" engineer --name
rejected "--name without a value" 2 "needs a session name after it"
run "$dir" engineer --name --model opus
rejected "--name followed by another option" 2 "needs a session name after it"
run "$dir" engineer --name=
rejected "--name= without a value" 2 "needs a session name after it"
run "$dir" engineer --continue
rejected "--continue" 2 "is not supported"
run "$dir" engineer --name engineer-1 -- hello
rejected "-- in arguments" 2 "not allowed in arguments"
use_url=http://127.0.0.1:9
run "$dir" engineer --name engineer-1
rejected "service not running" 1 "did not respond"
use_url=$url/none
run "$dir" engineer --name engineer-1
rejected "wrong address" 1 "did not respond"
unset use_url

run "$dir" --help
if [ "$status" -eq 0 ] && [ ! -e "$out" ]; then ok; else bad "--help: exit code $status"; fi

echo "passed ${passed}, failed ${failed}"
[ "$failed" -eq 0 ]

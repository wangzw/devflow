#!/usr/bin/env bash
# Tests for cr.sh: a stand-in replaces claude and records the environment variables and arguments it receives.
# Usage: bash this-file. Needs curl and python3. Temporary directories stay in /tmp.
set -uo pipefail

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
cr=$here/../cr.sh
work=$(mktemp -d /tmp/devflow-cr-test.XXXXXX)
work=$(CDPATH='' cd -- "$work" && pwd -P)
passed=0
failed=0

# Stand-in: write each DEVFLOW_ environment variable and each argument on its own line; arguments do not contain newlines.
cat >"$work/claude" <<'EOF'
#!/usr/bin/env bash
{
  env | grep -E '^DEVFLOW_[A-Z]+='
  for arg in "$@"; do printf 'arg:%s\n' "$arg"; done
} >"$CR_TEST_OUT"
EOF
chmod +x "$work/claude"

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
trap 'kill "$server" 2>/dev/null' EXIT
for _ in $(seq 50); do
  [ -s "$work/port" ] && break
  sleep 0.1
done
url=http://127.0.0.1:$(cat "$work/port")

# run <directory> <args...>: run cr.sh in the directory; results go to status, err, and $work/out.<number>.
count=0
run() {
  local dir=$1
  shift
  count=$((count + 1))
  out=$work/out.$count
  err=$(CDPATH='' cd -- "$dir" && CR_CLAUDE=$work/claude CR_TEST_OUT=$out DEVFLOW_URL=${use_url-$url} bash "$cr" "$@" 2>&1 >/dev/null)
  status=$?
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

# Fail with an exit code, without starting claude; the error contains the expected text.
rejected() {
  if [ "$status" -eq "$2" ] && [ ! -e "$out" ] && [[ $err == *"$3"* ]]; then
    ok
  else
    bad "$1: exit code ${status}, output $err"
  fi
}

# A directory name with spaces, outside a git repository, still starts normally.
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
if [[ $first =~ ^DEVFLOW_SESSION=[0-9a-f]{32}$ ]]; then ok; else bad "session key format: $first"; fi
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
# Only the devflow tools are allowed, without changing the session's other settings.
settings=$(grep -A1 -Fx 'arg:--settings' "$out" | tail -1 | sed 's/^arg://')
if python3 -I -c 'import json,sys; sys.exit(json.loads(sys.argv[1]) != {"permissions": {"allow": ["mcp__devflow"]}})' "$settings"; then ok; else bad "--settings content: $settings"; fi
role_text() {
  grep -A1 -Fx 'arg:--append-system-prompt' "$out" 2>/dev/null | tail -1
}
if role_text | grep -q 'architect-a'; then bad "role prompt mentions session name"; else ok; fi
# Only a resumed session takes over the original name directly.
if role_text | grep -q 'set takeover to true'; then bad "new session role prompt mentions takeover"; else ok; fi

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
if role_text | grep -q 'set takeover to true'; then bad "--fork-session role prompt mentions takeover"; else ok; fi

# Run through a symlink.
ln -s "$here/../cr.sh" "$work/link.sh"
direct=$cr
cr=$work/link.sh
run "$dir" engineer --name=engineer-1
config=$(grep -A1 -Fx 'arg:--mcp-config' "$out" 2>/dev/null | tail -1 | sed 's/^arg://')
if [ -f "$config" ]; then ok; else bad "MCP config not found when run through a symlink: $config $err"; fi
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

echo "passed ${passed}, failed ${failed}, temporary directory $work"
[ "$failed" -eq 0 ]

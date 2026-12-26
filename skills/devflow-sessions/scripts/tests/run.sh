#!/usr/bin/env bash
# Mechanical tests of ds.py and watch.py. They use a private tmux server, a
# private state directory, a throwaway git repository, fake-claude.sh in place
# of claude and a stand-in devflow service, so no real session is started and
# neither the user's own tmux nor a devflow service running on this machine is
# touched. ds.py starts sessions through the cr.sh of the same checkout.
# Usage: bash this-file. Needs tmux, python3 and a git checkout of the
# repository. Everything the tests create, the private tmux server's socket
# included, lives in one temporary directory under .workflow/tmp/ of the
# checkout that contains this script, ignoring TMPDIR, and is removed on every
# exit.
set -u

here=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
skill=$(dirname -- "$(dirname -- "$here")")
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
if ! checkout=$(git -C "$here" rev-parse --show-toplevel) ||
  ! git -C "$here" ls-files --error-unmatch -- "$(basename -- "${BASH_SOURCE[0]}")" >/dev/null; then
  echo "$here is not in a git checkout that tracks this script: run it from a git checkout of the repository" >&2
  exit 1
fi
checkout=$(CDPATH='' cd -- "$checkout" && pwd -P)
tmp_base=$checkout/.workflow/tmp
if ! mkdir -p -- "$tmp_base" || ! tmp_base=$(CDPATH='' cd -- "$tmp_base" && pwd -P) ||
  ! root=$(mktemp -d "$tmp_base/ds.XXXXXX"); then
  echo "cannot create a temporary directory under $tmp_base" >&2
  exit 1
fi
export TMUX_TMPDIR="$root"
export DS_TMUX_SOCKET="$root/s"

# Stops the private tmux server and every background process of this script,
# the stand-in service included, then removes only the directory this script
# created, on every exit.
cleanup() {
  local status=$? jobs_left
  [ ! -S "$DS_TMUX_SOCKET" ] || tmux -S "$DS_TMUX_SOCKET" kill-server 2>/dev/null
  mapfile -t jobs_left < <(jobs -p)
  if [ "${#jobs_left[@]}" -gt 0 ]; then
    kill "${jobs_left[@]}" 2>/dev/null
    wait "${jobs_left[@]}" 2>/dev/null
  fi
  if [ -z "$root" ] || [[ $root != "$tmp_base"/?* || $root == */../* ]]; then
    echo "Not removing the temporary directory '$root': it is not under $tmp_base/" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$root"; then
    echo "Cannot remove the temporary directory '$root'" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

if ! command -v tmux >/dev/null; then
  echo "tmux is not on PATH: these tests need it" >&2
  exit 1
fi
socket_bytes=$(printf '%s' "$DS_TMUX_SOCKET" | LC_ALL=C wc -c)
socket_bytes=$((socket_bytes))
if [ "$socket_bytes" -gt 107 ]; then
  echo "the tmux socket path $DS_TMUX_SOCKET is $socket_bytes bytes, longer than the limit of 107 bytes for a Unix socket: run the tests in a worktree with a shorter name" >&2
  exit 1
fi

# A stand-in devflow service: cr.sh asks /health before it starts a session,
# and ds.py reads the registered projects and the sessions in use from
# /api/v1/dashboard.
cat >"$root/devflow.py" <<'EOF'
import http.server, json, sys
DASHBOARD = json.dumps({"sessions": [], "projects": ["example/demo-proj"]}).encode()
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/health":
            self.send_response(200)
            self.end_headers()
        elif self.path == "/api/v1/dashboard":
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(DASHBOARD)))
            self.end_headers()
            self.wfile.write(DASHBOARD)
        else:
            self.send_response(404)
            self.end_headers()
    def log_message(self, *args):
        pass
server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(sys.argv[1], "w") as out:
    out.write(str(server.server_port))
server.serve_forever()
EOF
python3 -I "$root/devflow.py" "$root/port" &
for _ in $(seq 50); do
  [ -s "$root/port" ] && break
  sleep 0.1
done
if [ ! -s "$root/port" ]; then
  echo "the stand-in devflow service did not start" >&2
  exit 1
fi
DEVFLOW_URL="http://127.0.0.1:$(cat "$root/port")"
export DEVFLOW_URL

export DS_STATE_DIR="$root/state"
export XDG_CACHE_HOME="$root/cache"
mkdir -p "$XDG_CACHE_HOME"
export CLAUDE_CONFIG_DIR="$root/claude"
fake="$here/fake-claude.sh"
proj="$root/demo-proj"
pass=0
fail=0

ds() { python3 -I "$skill/scripts/ds.py" "$@"; }
watch() { python3 -I "$skill/scripts/watch.py" "$@"; }
retry_log="$DS_STATE_DIR/limit-retry.log"
arch_in="$CLAUDE_CONFIG_DIR/projects/$(printf '%s' "$proj" | sed 's/[^A-Za-z0-9]/-/g')/demo-proj-architect-default.input.txt"
retry_text='Please continue where you stopped. This line is an automatic retry typed by the devflow-sessions watcher while a usage limit is on screen; it is not input from the user.'
retry_lines() { if [ -f "$retry_log" ]; then wc -l <"$retry_log" | tr -d ' '; else echo 0; fi; }
retry_new() { if [ -f "$retry_log" ] && [ "$(retry_lines)" -gt "$1" ]; then tail -n "+$(( $1 + 1 ))" "$retry_log"; fi; }
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; [ -n "${2:-}" ] && printf '     %s\n' "$2"; }
has() { case "$1" in *"$2"*) ok "$3" ;; *) bad "$3" "wanted: $2 | got: $(printf '%s' "$1" | head -c 300)" ;; esac; }
code() { if [ "$1" -eq "$2" ]; then ok "$3"; else bad "$3" "exit $1, wanted $2"; fi; }

git init -q "$proj"
git -C "$proj" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
git -C "$proj" remote add origin git@github.com:example/demo-proj.git

o=$(ds check --project-dir "$proj")
has "$o" '"registered": true' "check finds the project registered with the devflow service"
has "$o" '"problems": []' "check lists no problem when the launcher and the devflow service are in place"
has "$o" "\"launcher\": \"$checkout/skills/devflow-workflow/scripts/cr.sh\"" "check names the launcher of devflow-workflow beside the skill"
case "$o" in *'"new_topic": "demo-proj-'[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'"'*) ok "a new control topic is named after the project plus a random part" ;; *) bad "a new control topic is named after the project plus a random part" "got: $(printf '%s' "$o" | grep topic)" ;; esac
o=$(ds names --project-dir "$proj"); has "$o" '"architect": "demo-proj-architect-default"' "default architect name"
has "$o" '"engineer": "demo-proj-engineer-default"' "default engineer name"
has "$o" '"window": "demo-proj-default"' "default window name for a pair"
o=$(ds names --project-dir "$proj" --slug Dashboard 2>&1); has "$o" 'demo-proj-architect-dashboard' "slug is lower-cased"

# A pair shares one window: the architect's pane on the left, the engineer's on
# the right. A session is addressed as <tmux session>:<its name>, whichever
# window and pane it is in.
W=demo-proj-default
A=demo-proj:demo-proj-architect-default
E=demo-proj:demo-proj-engineer-default
tm() { tmux -S "$DS_TMUX_SOCKET" "$@"; }
geo() { tm list-panes -s -t demo-proj: -F '#{@ds-name} #{window_name} #{pane_left} #{pane_top}' | awk -v n="$1" '$1 == n {print $2, $3, $4}'; }
o=$(ds start --project-dir "$proj" --role architect --name demo-proj-architect-default --window "$W" --claude "$fake" \
  --topic demo-proj-1a2b --manager 'tester@host#abcdef' 2>&1); has "$o" "\"started\": \"$A\"" "architect started"
has "$o" "\"window\": \"$W\"" "the architect opens the pair's window"
o=$(ds start --project-dir "$proj" --role engineer --name demo-proj-engineer-default --window "$W" --claude "$fake" 2>&1)
has "$o" "\"started\": \"$E\"" "engineer joins the existing tmux session"
has "$o" '"placed": "right of demo-proj-architect-default"' "the engineer's pane goes to the right of the architect's"
has "$o" '"topic": "demo-proj-1a2b"' "engineer inherits the recorded topic"
# Another tmux session, the most recently used one, has a window that carries
# the project's name, as a user's own session may. It stays for the rest of
# the tests: a target must mean the tmux session, never that window.
tm new-session -d -s trap -n demo-proj 'sleep 900'
# A terminal of another size is attached to that other session in control
# mode and has reported its size, as iTerm2 does. Its input stays open for the
# life of this script through file descriptor 9.
mkfifo "$root/cc.in"
tm -C attach -t trap <"$root/cc.in" >/dev/null 2>&1 &
exec 9>"$root/cc.in"
printf 'refresh-client -C 80,25\n' >&9
sleep 5
o=$(ds list); has "$o" '"name": "demo-proj-engineer-default"' "a window elsewhere with the project's name does not hide the sessions"

code "$(tm list-windows -t demo-proj | wc -l)" 1 "a pair shares one window"
code "$(tm list-panes -t "demo-proj:$W" | wc -l)" 2 "the window has one pane per session"
has "$(geo demo-proj-architect-default)" "$W 0 0" "the architect's pane is on the left"
g=$(geo demo-proj-engineer-default)
case "$g" in "$W 0 0" | "") bad "the engineer's pane is beside it" "got: $g" ;; "$W "*" 0") ok "the engineer's pane is beside it" ;; *) bad "the engineer's pane is beside it" "got: $g" ;; esac

o=$(ds screen "$A"); has "$o" 'auto mode on' "architect runs in auto mode"
has "$o" 'model=default' "a new architect starts with the default model"
p=$(cat "$DS_STATE_DIR/demo-proj/demo-proj-architect-default.prompt.md")
t=$(cat "$CLAUDE_CONFIG_DIR"/projects/*/demo-proj-architect-default.prompt.txt)
has "$t" "$p" "the architect's claude command carries the supplementary prompt text"
has "$o" 'prompt-inline' "the launcher's own role prompt is still passed"
o=$(ds screen "$E"); has "$o" 'bypass permissions on' "engineer runs with prompts bypassed"
has "$o" 'model=default' "a new engineer starts with the default model"
has "$o" 'settings' "engineer got a settings file"
has "$p" 'tester@host#abcdef' "prompt names the trusted address"
has "$p" 'demo-proj-1a2b' "prompt names the topic"
has "$p" '无人值守' "architect prompt sets unattended mode"
p=$(cat "$DS_STATE_DIR/demo-proj/demo-proj-engineer-default.prompt.md")
case "$p" in *无人值守*) bad "engineer prompt does not mention unattended mode" ;; *) ok "engineer prompt does not mention unattended mode" ;; esac
s=$(cat "$DS_STATE_DIR/demo-proj/demo-proj-engineer-default.settings.json")
has "$s" '"allowUnsandboxedCommands": true' "an engineer's command may leave the sandbox when it asks to"
has "$s" '"git *"' "every engineer runs git outside the sandbox"
has "$s" "\"$XDG_CACHE_HOME\"" "every engineer may write the user's cache directory"
has "$s" '"enabled": true' "engineer runs in a sandbox"
has "$s" '"failIfUnavailable": true' "engineer fails without a sandbox"
o=$(ds list); has "$o" '"manager": "tester@host#abcdef"' "tmux session records the trusted address"
o=$(ds check --project-dir "$proj"); has "$o" '"topic": "demo-proj-1a2b"' "check gives the recorded topic"
case "$o" in *new_topic*) bad "no new topic is offered when one is recorded" ;; *) ok "no new topic is offered when one is recorded" ;; esac
n=$(tm list-windows -t demo-proj -F '#{window_name} #{automatic-rename} #{remain-on-exit}' | grep -c "^$W 0 on\$")
code "$n" 1 "the window keeps its name and its panes stay after exit"

watch --interval 1 --max-seconds 4 --startup-seconds 1 >"$root/w1.out" 2>&1; code $? 0 "watch is quiet while both sessions look normal"

ds say "$A" --text dialog >/dev/null; sleep 1
watch --interval 1 --max-seconds 30 --dialog-seconds 2 --startup-seconds 1 >"$root/w2.out" 2>&1; code $? 3 "watch raises an alarm for a dialog"
has "$(cat "$root/w2.out")" "ALERT console-waiting target=$A" "the alarm names the window"
has "$(cat "$root/w2.out")" 'May I push the branch?' "the alarm shows the screen"
watch --interval 1 --max-seconds 3 --dialog-seconds 1 --startup-seconds 1 --ignore "pane:$A" >/dev/null 2>&1; code $? 0 "an ignored window raises no alarm"
ds say "$A" --text normal >/dev/null; sleep 1
watch --interval 1 --max-seconds 3 --dialog-seconds 1 --startup-seconds 1 >/dev/null 2>&1; code $? 0 "watch is quiet again after the dialog is answered"
# While subagents run, a list of them replaces the usual footer and carries a
# "to select" hint. That is not a dialog and nobody has to answer it.
ds say "$A" --text agents >/dev/null; sleep 1
watch --interval 1 --max-seconds 5 --dialog-seconds 1 --startup-seconds 1 >"$root/w2b.out" 2>&1; code $? 0 "the list of running subagents is not a dialog"
ds say "$A" --text normal >/dev/null; sleep 1
# Background tasks list below the footer, longer than the bottom window and
# without a "main" row: the footer is still on screen and still the anchor.
ds say "$A" --text tasks >/dev/null; sleep 1
watch --interval 1 --max-seconds 5 --dialog-seconds 1 --startup-seconds 1 >"$root/w2c.out" 2>&1; code $? 0 "a long list of background tasks is not a missing footer"
watch --interval 1 --max-seconds 10 --dialog-seconds 60 --startup-seconds 1 --frozen-seconds 2 >"$root/w2d.out" 2>&1; code $? 3 "a long task list under an unchanging working screen is frozen"
has "$(cat "$root/w2d.out")" "ALERT console-frozen target=" "the alarm says the screen is frozen"
ds say "$A" --text tasks-dialog >/dev/null; sleep 1
watch --interval 1 --max-seconds 30 --dialog-seconds 2 --startup-seconds 1 >"$root/w2e.out" 2>&1; code $? 3 "text other than tasks below the footer still raises an alarm"
has "$(cat "$root/w2e.out")" "ALERT console-waiting target=$A" "the alarm for the dialog under the list names the window"
ds say "$A" --text normal >/dev/null; sleep 1
# Tasks folded into a "↓ 1 more" row are still tasks.
ds say "$A" --text tasks-more >/dev/null; sleep 1
watch --interval 1 --max-seconds 5 --dialog-seconds 1 --startup-seconds 1 >"$root/w2f.out" 2>&1; code $? 0 "a task list with a folded more row is not a missing footer"
ds say "$A" --text normal >/dev/null; sleep 1
# A usage limit is not an error the watcher raises, nor is an old limit notice
# above a working session; an expired login is still an error.
ds say "$A" --text limit >/dev/null; sleep 1
watch --interval 1 --max-seconds 5 --stuck-seconds 2 --startup-seconds 1 >"$root/w2g.out" 2>&1 &
wp=$!
sleep 3
ds say "$A" --text normal >/dev/null
wait "$wp"; code $? 0 "a usage limit on screen is not an alarm"
before=$(retry_lines)
ds say "$A" --text limit-old >/dev/null; sleep 1
watch --interval 1 --max-seconds 5 --stuck-seconds 2 --startup-seconds 1 --retry-seconds 1 >"$root/w2h.out" 2>&1; code $? 0 "an old limit notice is not a limit while the session works"
code "$(retry_lines)" "$before" "an old limit notice writes no retry"
ds say "$A" --text login >/dev/null; sleep 1
watch --interval 1 --max-seconds 30 --stuck-seconds 2 --startup-seconds 1 >"$root/w2i.out" 2>&1; code $? 3 "an expired login still raises an alarm"
has "$(cat "$root/w2i.out")" "ALERT console-error target=$A" "the alarm for an expired login names the window"
ds say "$A" --text normal >/dev/null; sleep 1

ds say "$A" --text limit >/dev/null; sleep 1
: >"$arch_in"
before=$(retry_lines)
watch --interval 1 --max-seconds 3 --retry-seconds 2 --startup-seconds 1 >"$root/w2j.out" 2>&1 &
wp=$!
for _ in $(seq 40); do
  [ "$(retry_lines)" -gt "$before" ] && break
  kill -0 "$wp" 2>/dev/null || break
  sleep 0.25
done
ds say "$A" --text normal >/dev/null
wait "$wp"; code $? 0 "during a usage limit the watcher types the retry into an empty input box"
has "$(cat "$arch_in")" "$retry_text" "the retry line reaches the session"
has "$(retry_new "$before")" "$A typed" "the retry is logged as typed"
case "$(cat "$root/w2j.out")" in *typed*|*skipped*) bad "the retry is logged and not printed" ;; *) ok "the retry is logged and not printed" ;; esac

ds say "$A" --text limit-hint >/dev/null; sleep 1
: >"$arch_in"
before=$(retry_lines)
watch --interval 1 --max-seconds 3 --retry-seconds 2 --startup-seconds 1 >"$root/w2k.out" 2>&1 &
wp=$!
for _ in $(seq 40); do
  [ "$(retry_lines)" -gt "$before" ] && break
  kill -0 "$wp" 2>/dev/null || break
  sleep 0.25
done
ds say "$A" --text normal >/dev/null
wait "$wp"; code $? 0 "grey suggestion text counts as an empty input box"
has "$(cat "$arch_in")" "$retry_text" "the watcher typed the retry over the grey suggestion"
has "$(retry_new "$before")" "$A typed" "the grey suggestion retry is logged as typed"

ds say "$A" --text limit-typed >/dev/null; sleep 1
: >"$arch_in"
before=$(retry_lines)
watch --interval 1 --max-seconds 3 --retry-seconds 2 --startup-seconds 1 >"$root/w2l.out" 2>&1 &
wp=$!
for _ in $(seq 40); do
  [ "$(retry_lines)" -gt "$before" ] && break
  kill -0 "$wp" 2>/dev/null || break
  sleep 0.25
done
ds say "$A" --text normal >/dev/null
wait "$wp"; code $? 0 "the retry is skipped and logged while the input box holds the user's text"
if [ -s "$arch_in" ]; then bad "the watcher leaves the input box alone while it holds the user's text" "got: $(cat "$arch_in")"; else ok "the watcher leaves the input box alone while it holds the user's text"; fi
has "$(retry_new "$before")" "$A skipped" "the skipped retry is logged"

ds say "$A" --text limit >/dev/null; sleep 1
watch --interval 1 --max-seconds 2 --retry-seconds 60 --startup-seconds 1 >"$root/w2m.out" 2>&1 &
wp=$!
sleep 4
if kill -0 "$wp" 2>/dev/null; then ok "the watch window does not expire while a session is in a usage limit"; else bad "the watch window does not expire while a session is in a usage limit" "watcher exited before the limit was gone"; fi
ds say "$A" --text normal >/dev/null
wait "$wp"; code $? 0 "the watch ends by its window once the limit is gone"
has "$(cat "$root/w2m.out")" "WINDOW-ENDED" "the watch reports its window ended after the limit"

ds say "$E" --text 'exit 7' >/dev/null; sleep 2
watch --interval 1 --max-seconds 20 >"$root/w3.out" 2>&1; code $? 3 "watch raises an alarm when a session exits"
has "$(cat "$root/w3.out")" "ALERT session-exited target=$E" "the alarm names the exited window"
has "$(cat "$root/w3.out")" 'status 7' "the alarm gives the exit status"
o=$(ds screen "$A"); has "$o" 'auto mode on' "the other session of the pair keeps running"
case "$(ds list)" in *'"exit_status": "7"'*'"exit_status": "7"'*) bad "an exit status belongs to one pane only" ;; *) ok "an exit status belongs to one pane only" ;; esac
ds resume "$A" >/dev/null 2>&1; code $? 3 "a running session is not resumed"
o=$(ds resume "$E" 2>&1); code $? 0 "an exited session is resumed in place"
has "$o" '"resumed"' "resume reports what it did"
sleep 5
o=$(ds screen "$E"); has "$o" 'resumed ' "the resumed window runs the same session id"
has "$o" 'title demo-proj-engineer-default' "the resumed session keeps its name"
case "$o" in *model=*) bad "a session resumed in place keeps its own model" ;; *) ok "a session resumed in place keeps its own model" ;; esac
ds say "$E" --text 'exit 1' >/dev/null; sleep 2

# A copy of ds.py with no devflow-workflow beside it: the launcher is found
# beside the skill, never on PATH, so it is reported and nothing is started.
# The pane of $E is dead here, so resume reaches the launcher check, and
# --again takes the loop guard out of the way.
nl="$root/no-launcher/devflow-sessions/scripts"
mkdir -p "$nl"
cp "$skill/scripts/ds.py" "$nl/ds.py"
nlds() { python3 -I "$nl/ds.py" "$@"; }
o=$(nlds check --project-dir "$proj")
has "$o" 'devflow-workflow is not installed beside this skill' "check reports a skill with no devflow-workflow beside it"
o=$(nlds start --project-dir "$proj" --role engineer --name demo-proj-engineer-nolauncher --claude "$fake" 2>&1); code $? 3 "start is refused when devflow-workflow is not beside the skill"
if [ -e "$DS_STATE_DIR/demo-proj/demo-proj-engineer-nolauncher.prompt.md" ]; then bad "a refused start writes no prompt file"; else ok "a refused start writes no prompt file"; fi
o=$(nlds resume "$E" --again 2>&1); code $? 3 "resume is refused when devflow-workflow is not beside the skill"
has "$o" 'devflow-workflow is not installed beside this skill' "the refusal to resume says what is missing"

o=$(ds resume "$E" 2>&1); code $? 3 "a second exit within minutes is not resumed"
has "$o" 'report this instead' "the refusal says to report"

# Sandbox additions the user agreed to reach a session at a restart the user
# arranged, and only then: recovering from an unexpected exit changes nothing.
mkdir -p "$root/extra-dir" "$root/xdg-state/devflow" "$root/xdg-state/claude" "$root/xdg-data/devflow" "$root/xdg-data/claude"
printf '{"filesystem": {"allowWrite": ["%s", "%s/missing"], "denyWrite": []}, "network": {"allowAllUnixSockets": true}, "excludedCommands": ["docker *"], "allowUnsandboxedCommands": false, "enabled": false, "failIfUnavailable": false}\n' \
  "$root/extra-dir" "$root" >"$DS_STATE_DIR/demo-proj/sandbox-extra.json"
sf="$DS_STATE_DIR/demo-proj/demo-proj-engineer-default.settings.json"
o=$(ds resume "$E" --again 2>&1); code $? 0 "an exited engineer is brought back on purpose"
case "$(cat "$sf")" in *extra-dir*) bad "recovering from an unexpected exit leaves the settings alone" ;; *) ok "recovering from an unexpected exit leaves the settings alone" ;; esac
sleep 5
ds say "$E" --text 'exit 0' >/dev/null; sleep 2
o=$(XDG_STATE_HOME="$root/xdg-state" XDG_DATA_HOME="$root/xdg-data" ds resume "$E" --planned 2>&1); code $? 0 "an engineer is restarted as the user arranged"
has "$o" '"settings_refreshed": true' "resume reports that it rewrote the settings"
s=$(cat "$sf")
has "$s" "\"$root/xdg-state\"" "every engineer may write the user's state directory"
has "$s" "\"$root/xdg-data\"" "every engineer may write the user's data directory"
deny() { python3 -I -c 'import json, sys; print("\n".join(json.load(open(sys.argv[1]))["sandbox"]["filesystem"]["denyWrite"]))' "$1"; }
want=$(printf '%s\n' "$root/xdg-data/devflow" "$root/xdg-state/devflow" "$DS_STATE_DIR" "$root/xdg-data/claude" "$root/xdg-state/claude")
if [ "$(deny "$sf")" = "$want" ]; then ok "the development environment's own places stay read-only, whatever the project adds"; else bad "the development environment's own places stay read-only, whatever the project adds" "got: $(deny "$sf" | tr '\n' ' ')"; fi
has "$s" '"docker *"' "a planned restart picks up the project's sandbox additions"
has "$s" '"git *"' "an addition is joined to what every engineer gets"
has "$s" '"allowAllUnixSockets": true' "nested additions are merged"
has "$s" "$root/extra-dir" "an existing write path is kept"
case "$s" in *missing*) bad "a write path that does not exist is left out" ;; *) ok "a write path that does not exist is left out" ;; esac
has "$s" '"allowUnsandboxedCommands": true' "additions cannot keep a command inside the sandbox"
has "$s" '"enabled": true' "additions cannot switch the sandbox off"
has "$s" '"failIfUnavailable": true' "additions cannot let a session start without the sandbox"
sleep 4
ds say "$E" --text 'exit 0' >/dev/null; sleep 2
o=$(XDG_STATE_HOME="$root/xdg-state" XDG_DATA_HOME="$root/no-xdg-data" ds resume "$E" --planned 2>&1); code $? 0 "an engineer is restarted again as the user arranged"
s=$(cat "$sf")
has "$s" "\"$root/xdg-state\"" "the state directory stays writable when the data directory is missing"
case "$s" in *"\"$root/no-xdg-data\""*) bad "a data directory that does not exist is not writable" ;; *) ok "a data directory that does not exist is not writable" ;; esac
want=$(printf '%s\n' "$root/xdg-state/devflow" "$DS_STATE_DIR" "$root/xdg-state/claude")
if [ "$(deny "$sf")" = "$want" ]; then ok "a read-only place that does not exist is left out, the others stay"; else bad "a read-only place that does not exist is left out, the others stay" "got: $(deny "$sf" | tr '\n' ' ')"; fi
sleep 4

ds say "$A" --text 'exit 0' >/dev/null; sleep 2
o=$(ds resume "$A" --planned 2>&1); code $? 0 "a restart the user arranged is resumed"
has "$o" '"planned": true' "resume reports that it was planned"
sleep 5
ds say "$A" --text 'exit 3' >/dev/null; sleep 2
o=$(ds resume "$A" 2>&1); code $? 0 "an unexpected exit right after a planned restart is still resumed"
sleep 5
ds say "$A" --text 'exit 4' >/dev/null; sleep 2
o=$(ds resume "$A" 2>&1); code $? 3 "a second unexpected exit within minutes is not resumed"
o=$(ds resume "$A" --again 2>&1); code $? 0 "the refusal can be overridden on purpose"
sleep 4

o=$(ds start --project-dir "$proj" --role architect --name demo-proj-architect-default --claude "$fake" 2>&1); code $? 3 "a name in use is refused"
o=$(ds names --project-dir "$proj"); has "$o" 'demo-proj-architect-default-2' "the next default name avoids the one in use"
o=$(ds start --project-dir "$proj" --role architect --name Bad_Name --claude "$fake" 2>&1); code $? 3 "an upper-case name is refused"

# One session on its own: a window of its own unless the caller names a place.
S1=demo-proj-engineer-solo
S2=demo-proj-architect-solo
o=$(ds start --project-dir "$proj" --role engineer --name "$S1" --claude "$fake" 2>&1)
has "$o" '"placed": "new window"' "a single session gets a window of its own by default"
has "$o" "\"window\": \"$S1\"" "that window is named after the session"
code "$(tm display-message -p -t "demo-proj:$S1" '#{window_width}')" 200 "a new window gets the size asked for, whatever terminal is attached elsewhere"
code "$(tm list-windows -t demo-proj | wc -l)" 2 "the tmux session now has two windows"
o=$(ds start --project-dir "$proj" --role architect --name "$S2" --beside "$S1" --split below --claude "$fake" 2>&1)
has "$o" "\"placed\": \"below $S1\"" "a single session can be placed below another"
has "$(geo "$S1")" "$S1 0 0" "the neighbour keeps the top of its window"
g=$(geo "$S2")
case "$g" in "$S1 0 0" | "") bad "the new pane is in the neighbour's window, underneath" "got: $g" ;; "$S1 0 "*) ok "the new pane is in the neighbour's window, underneath" ;; *) bad "the new pane is in the neighbour's window, underneath" "got: $g" ;; esac
o=$(ds start --project-dir "$proj" --role architect --name demo-proj-architect-lost --beside no-such-session --claude "$fake" 2>&1)
code $? 3 "a place beside a session that does not exist is refused"
o=$(ds start --project-dir "$proj" --role architect --name demo-proj-architect-lost --window "$W" --beside "$S1" --claude "$fake" 2>&1)
code $? 3 "a window and a neighbour that disagree are refused"
tm new-window -d -t demo-proj: -n not-ours 'sleep 60'
o=$(ds start --project-dir "$proj" --role architect --name demo-proj-architect-lost --window not-ours --claude "$fake" 2>&1)
code $? 3 "a window that holds no session of this skill is not split"

# The user may rearrange the windows while the sessions run. Inside the tmux
# session a pane may go anywhere: it is found by its own marks, not by its
# window, and it stays after its session exits wherever it was moved to.
pane_of() { tm list-panes -s -t demo-proj: -F '#{@ds-name} #{pane_id}' | awk -v n="$1" '$1 == n {print $2}'; }
tm break-pane -d -s "$(pane_of demo-proj-engineer-default)" -t demo-proj: -n loose
o=$(ds screen "$E"); has "$o" 'bypass permissions on' "a session moved into a window of its own is still read"
ds say "$E" --text 'exit 0' >/dev/null; sleep 2
has "$(ds list)" '"dead": true' "its pane stays after the session exits, also in a window the skill did not create"
o=$(ds resume "$E" --planned 2>&1); code $? 0 "and it is resumed in place there"
sleep 4
tm join-pane -d -h -s "$(pane_of demo-proj-engineer-default)" -t "$(pane_of demo-proj-architect-default)"
o=$(ds screen "$E"); has "$o" 'bypass permissions on' "a session moved back beside the other is still read"

# A pane that leaves the managed tmux session, or disappears, is an alarm.
watch --interval 1 --max-seconds 25 --startup-seconds 1 >"$root/w4.out" 2>&1 &
wp=$!
sleep 3
tm join-pane -d -s "$(pane_of "$S1")" -t trap:
wait "$wp"; code $? 3 "watch raises an alarm when a pane is moved to another tmux session"
has "$(cat "$root/w4.out")" "ALERT session-gone target=demo-proj:$S1" "the alarm names the session that left"
has "$(cat "$root/w4.out")" 'tmux session trap' "the alarm says where its pane is now"
tm join-pane -d -s "$(tm list-panes -a -F '#{@ds-name} #{pane_id}' | awk -v n="$S1" '$1 == n {print $2}')" -t demo-proj:
o=$(ds screen "demo-proj:$S1"); has "$o" 'bypass permissions on' "moved back, the session is managed again"
watch --interval 1 --max-seconds 25 --startup-seconds 1 >"$root/w5.out" 2>&1 &
wp=$!
sleep 3
tm kill-pane -t "$(pane_of "$S2")"
wait "$wp"; code $? 3 "watch raises an alarm when a session's pane disappears"
has "$(cat "$root/w5.out")" "ALERT session-gone target=demo-proj:$S2" "the alarm names the session that is gone"

# A session whose pane is gone is brought back in a new pane, with the same session id.
o=$(ds start --project-dir "$proj" --role engineer --name "$S1" --resume --claude "$fake" 2>&1)
code $? 3 "a session that still has a pane is not started a second time"
o=$(ds start --project-dir "$proj" --role architect --name "$S2" --resume --claude "$fake" 2>&1)
has "$o" "\"started\": \"demo-proj:$S2\"" "a session whose pane is gone is brought back"
sleep 5
o=$(ds screen "demo-proj:$S2"); has "$o" 'resumed ' "the new pane runs the same Claude Code session"
has "$o" "title $S2" "and keeps its name"
case "$o" in *model=*) bad "a session taken back keeps its own model" ;; *) ok "a session taken back keeps its own model" ;; esac

other="$root/other-proj"
git init -q "$other"
git -C "$other" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
tm new-session -d -s other-proj 'sleep 60'
o=$(ds start --project-dir "$other" --role architect --name other-proj-architect-default --claude "$fake" 2>&1)
code $? 3 "a tmux session this skill did not create is left alone"
ds screen other-proj:0 >/dev/null 2>&1; code $? 3 "an unmanaged tmux session cannot be read through the skill"

# A tmux session created without a topic gets one recorded when a later start gives it.
late="$root/late-proj"
git init -q "$late"
git -C "$late" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
o=$(ds start --project-dir "$late" --role architect --name late-proj-architect-default --claude "$fake" 2>&1)
has "$o" '"started": "late-proj:late-proj-architect-default"' "a tmux session is created without a topic"
o=$(ds start --project-dir "$late" --role engineer --name late-proj-engineer-default --claude "$fake" \
  --topic late-proj-1a2b --manager 'tester@host#abcdef' 2>&1)
has "$o" '"started": "late-proj:late-proj-engineer-default"' "a start with a topic joins the tmux session that has none"
o=$(ds check --project-dir "$late")
has "$o" '"topic": "late-proj-1a2b"' "start records the topic on an existing tmux session that had none"
has "$o" '"manager": "tester@host#abcdef"' "start records the address to trust on an existing tmux session that had none"
case "$o" in *new_topic*) bad "no new topic is offered once start has recorded one" ;; *) ok "no new topic is offered once start has recorded one" ;; esac

nb=$(tm list-panes -t "demo-proj:$W" | wc -l)
o=$(ds close "$A" 2>&1); has "$o" '"closed"' "close removes a session's pane"
code "$(tm list-panes -t "demo-proj:$W" | wc -l)" $((nb - 1)) "the other sessions in that window keep their panes"
o=$(ds screen "$E"); has "$o" 'bypass permissions on' "and keep running"
o=$(ds close "demo-proj:$S2" 2>&1); has "$o" '"closed"' "closing the last pane of a window works"
case "$(tm list-windows -t demo-proj -F '#{window_name}')" in *"$S2"*) bad "a window without panes is gone" ;; *) ok "a window without panes is gone" ;; esac

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]

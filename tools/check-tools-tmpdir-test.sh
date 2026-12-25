#!/usr/bin/env bash
# Tests that tools/check-mermaid.sh, tools/build-release.sh, tools/build-release-test.sh and
# tools/release-test.sh build their temporary directory under the .workflow/tmp/ of the
# checkout that contains them whatever TMPDIR is, stop when it cannot be created, remove
# exactly that directory on every exit, refuse to remove a directory outside .workflow/tmp/,
# and hand it to the tools they start. mmdc, go and git are stand-ins; each script runs from a
# copy inside a small tree of its own, so no real browser, build or full test run is needed.
set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)
tmp_base=$root/.workflow/tmp
real_mktemp=$(command -v mktemp)
real_rm=$(command -v rm)

mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-tools-tmpdir-test.XXXXXX")
echo "Temporary directory: $work"

failures=0
fail() {
  printf '%s\n' "$*" >&2
  failures=$((failures + 1))
}

# bg_run_pid and bg_stub_file name the background run of the TERM cases and the file that holds
# the pid of its stand-in tool; cleanup ends both before it removes the directory.
bg_run_pid=""
bg_stub_file=""

cleanup() {
  local status=$? stub
  if [ -n "$bg_run_pid" ] && kill -0 "$bg_run_pid" 2>/dev/null; then
    stub=$(cat -- "$bg_stub_file" 2>/dev/null || true)
    case $stub in
      '' | *[!0-9]* | 0*) ;;
      *) kill -TERM "$stub" 2>/dev/null || true ;;
    esac
    kill -TERM "$bg_run_pid" 2>/dev/null || true
    wait "$bg_run_pid" 2>/dev/null || true
  fi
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

bin_mktemp=$work/bin-mktemp
bin_mmdc=$work/bin-mmdc
bin_go=$work/bin-go
bin_git=$work/bin-git
bin_rm=$work/bin-rm
mkdir -p -- "$bin_mktemp" "$bin_mmdc" "$bin_go" "$bin_git" "$bin_rm"

# mktemp records its arguments, then fails (fail), returns a given directory (guard) or runs
# the real one.
cat >"$bin_mktemp/mktemp" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$@" >>"$MKTEMP_LOG"
case ${MKTEMP_MODE:-} in
  fail)
    echo "mktemp: stand-in failure" >&2
    exit 1
    ;;
  guard)
    mkdir -p -- "$GUARD_TARGET"
    printf '%s\n' "$GUARD_TARGET"
    ;;
  *) exec "$REAL_MKTEMP" "$@" ;;
esac
FAKE

# mmdc renders every mermaid fence of the input file to out-N.svg in the -a directory, or the
# single input to the -o file. MMDC_MODE=fail makes it fail, hang makes it record its pid and
# sleep.
cat >"$bin_mmdc/mmdc" <<'FAKE'
#!/usr/bin/env bash
in=""
out=""
art=""
cfg=""
while [ "$#" -gt 0 ]; do
  case $1 in
    -i) in=$2; shift 2 ;;
    -o) out=$2; shift 2 ;;
    -a) art=$2; shift 2 ;;
    -p) cfg=$2; shift 2 ;;
    *) shift ;;
  esac
done
exists=no
[ -d "${TMPDIR-}" ] && exists=yes
printf 'mmdc PWD=%s TMPDIR=%s EXISTS=%s XDG=%s IN=%s OUT=%s CFG=%s PEXE=%s PCACHE=%s PTMP=%s\n' \
  "$PWD" "${TMPDIR-}" "$exists" "${XDG_CONFIG_HOME-}" "$in" "$out" "$cfg" \
  "${PUPPETEER_EXECUTABLE_PATH-}" "${PUPPETEER_CACHE_DIR-}" "${PUPPETEER_TMP_DIR-}" >>"$TOOL_LOG"
[ -z "$cfg" ] || cat -- "$cfg" >"$TOOL_LOG.cfg"
case ${MMDC_MODE:-} in
  fail)
    echo "mmdc: stand-in failure" >&2
    exit 1
    ;;
  hang)
    echo $$ >"$STUB_PID"
    exec sleep 30
    ;;
esac
if [ -n "$art" ]; then
  n=$(grep -c '^```mermaid' "$in" || true)
  i=1
  while [ "$i" -le "$n" ]; do
    : >"$art/out-$i.svg"
    i=$((i + 1))
  done
else
  : >"$out"
fi
FAKE

# go builds fake binaries. GO_MODE=fail makes build fail, hang makes it record its pid and
# sleep; FAKE_OTHER is a directory it creates during the first build.
cat >"$bin_go/go" <<'FAKE'
#!/usr/bin/env bash
if [ "${1:-}" = -C ]; then
  shift 2
fi
cmd=$1
shift
case $cmd in
  env)
    case ${1:-} in
      GOHOSTOS) echo linux ;;
      GOHOSTARCH) echo amd64 ;;
    esac
    ;;
  build)
    printf 'go build TMPDIR=%s GOTMPDIR=%s\n' "${TMPDIR-}" "${GOTMPDIR-}" >>"$TOOL_LOG"
    case ${GO_MODE:-} in
      fail)
        echo "go: stand-in failure" >&2
        exit 1
        ;;
      hang)
        echo $$ >"$STUB_PID"
        exec sleep 30
        ;;
    esac
    binary=""
    ldflags=""
    while [ "$#" -gt 0 ]; do
      case $1 in
        -o) binary=$2; shift 2 ;;
        -ldflags) ldflags=$2; shift 2 ;;
        *) shift ;;
      esac
    done
    version=${ldflags##*version=}
    printf '#!/bin/sh\nprintf "%%s\\n" "%s"\n' "$version" >"$binary"
    chmod +x -- "$binary"
    printf 'GOOS=%s\nGOARCH=%s\n' "$GOOS" "$GOARCH" >"$binary.meta"
    if [ -n "${FAKE_OTHER:-}" ]; then
      mkdir -p -- "$FAKE_OTHER"
      echo keep >"$FAKE_OTHER/keep"
    fi
    ;;
  version)
    . "$2.meta"
    printf '%s: go1.27.4\n\tbuild GOOS=%s\n\tbuild GOARCH=%s\n' "$2" "$GOOS" "$GOARCH"
    ;;
esac
FAKE

# git records the call, then fails (the default) or hangs. A fixture tree for release-test.sh
# also needs the scripts it tests.
cat >"$bin_git/git" <<'FAKE'
#!/usr/bin/env bash
printf 'git %s\n' "$*" >>"$TOOL_LOG"
if [ "${GIT_MODE:-}" = hang ]; then
  echo $$ >"$STUB_PID"
  exec sleep 30
fi
echo "git: stand-in failure" >&2
exit 1
FAKE
# rm fails when RM_FAIL=1.
cat >"$bin_rm/rm" <<'FAKE'
#!/usr/bin/env bash
if [ "${RM_FAIL:-}" = 1 ]; then
  exit 1
fi
exec "$REAL_RM" "$@"
FAKE

# The scripts that release-test.sh runs are stand-ins too: they fail at once, or hang when
# GIT_MODE=hang.
cat >"$bin_git/script" <<'FAKE'
#!/usr/bin/env bash
if [ "${GIT_MODE:-}" = hang ]; then
  echo $$ >"$STUB_PID"
  exec sleep 30
fi
exit 99
FAKE
chmod +x -- "$bin_git/script" "$bin_mktemp/mktemp" "$bin_rm/rm" "$bin_mmdc/mmdc" "$bin_go/go" "$bin_git/git"

kinds=(mm br bt rt)
rel_of() {
  case $1 in
    mm) echo tools/check-mermaid.sh ;;
    br) echo tools/build-release.sh ;;
    bt) echo tools/build-release-test.sh ;;
    rt) echo tools/release-test.sh ;;
  esac
}
purpose_of() {
  case $1 in
    mm) echo check-mermaid ;;
    br) echo build-check ;;
    bt) echo build-release-test ;;
    rt) echo release-test ;;
  esac
}

# make_tree <name> <kind> creates the tree $work/<name> holding a copy of the script of the
# kind, with what that script needs to reach its first temporary file.
make_tree() {
  local dir=$work/$1 kind=$2 rel
  rel=$(rel_of "$kind")
  mkdir -p -- "$dir/tools" "$work/$1.cwd"
  cp -p -- "$root/$rel" "$dir/$rel"
  case $kind in
    mm)
      mkdir -p -- "$dir/docs"
      printf '# Doc\n\n\140\140\140mermaid\ngraph TD\n  A --> B\n\140\140\140\n' >"$dir/docs/a.md"
      ;;
    bt)
      cp -p -- "$root/tools/build-release.sh" "$dir/tools/build-release.sh"
      ;;
    rt)
      for rel in check-release-tag publish-release; do
        cp -p -- "$bin_git/script" "$dir/tools/$rel.sh"
      done
      ;;
    br)
      mkdir -p -- "$dir/skills/devflow-workflow/assets" "$dir/skills/devflow-workflow/scripts"
      printf 'skill\n' >"$dir/skills/devflow-workflow/SKILL.md"
      printf 'rules: []\n' >"$dir/skills/devflow-workflow/rules.yaml"
      printf '{}\n' >"$dir/skills/devflow-workflow/assets/mcp.json"
      printf '#!/bin/sh\n' >"$dir/skills/devflow-workflow/scripts/cr.sh"
      chmod +x -- "$dir/skills/devflow-workflow/scripts/cr.sh"
      mkdir -p -- "$dir/skills/devflow-sessions/assets" "$dir/skills/devflow-sessions/scripts"
      printf 'sessions\n' >"$dir/skills/devflow-sessions/SKILL.md"
      for asset in prompt-architect.md prompt-engineer.md prompt-no-peers.md; do
        printf 'prompt\n' >"$dir/skills/devflow-sessions/assets/$asset"
      done
      for script in ds.py watch.py; do
        printf '#!/usr/bin/env python3\n' >"$dir/skills/devflow-sessions/scripts/$script"
        chmod +x -- "$dir/skills/devflow-sessions/scripts/$script"
      done
      git -C "$dir" init -q
      git -C "$dir" config user.name devflow-test
      git -C "$dir" config user.email devflow-test@example.com
      git -C "$dir" config commit.gpgsign false
      git -C "$dir" add -- tools skills
      git -C "$dir" commit -q -m fixture
      ;;
  esac
}

# set_cmd <name> <kind> [VAR=value...] sets run_cmd to the command that runs the script of the
# kind from tree <name>, with the stand-in tools first in PATH and an empty directory of its own
# as TMPDIR. RELDIR=1 runs check-mermaid.sh from the root of the tree with the relative
# argument docs; otherwise the argument is absolute and the current directory is empty. The
# directory the command is to run in is left in run_dir.
run_cmd=()
run_dir=""
set_cmd() {
  local name=$1 kind=$2 rel stub_path reldir=0 extra=() arg
  shift 2
  for arg in "$@"; do
    if [ "$arg" = RELDIR=1 ]; then
      reldir=1
    else
      extra+=("$arg")
    fi
  done
  rel=$(rel_of "$kind")
  run_dir=$work/$name.cwd
  case $kind in
    mm) stub_path=$bin_mmdc ;;
    br) stub_path=$bin_go ;;
    *) stub_path=$bin_git ;;
  esac
  run_cmd=(env
    "PATH=$bin_rm:$bin_mktemp:$stub_path:$PATH"
    "TMPDIR=$work/$name.tmpdir"
    "REAL_MKTEMP=$real_mktemp"
    "REAL_RM=$real_rm"
    "MKTEMP_LOG=$work/$name.mktemp"
    "TOOL_LOG=$work/$name.tools"
    "STUB_PID=$work/$name.pid"
    ${extra[@]+"${extra[@]}"}
    bash "$work/$name/$rel")
  case $kind in
    mm)
      if [ "$reldir" = 1 ]; then
        run_dir=$work/$name
        run_cmd+=(docs)
      else
        run_cmd+=("$work/$name/docs")
      fi
      ;;
    br) run_cmd+=(0.1.0 "$work/$name.dist") ;;
  esac
  mkdir -p -- "$work/$name.tmpdir"
  : >"$work/$name.mktemp"
  : >"$work/$name.tools"
}

# list_dir <dir> prints the names in the directory, each followed by a space; nothing when
# it does not exist.
list_dir() {
  local entry
  for entry in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    if [ -e "$entry" ] || [ -L "$entry" ]; then
      printf '%s ' "${entry##*/}"
    fi
  done
}

# leaked <name> lists what a run left in the TMPDIR it was given.
leaked() {
  list_dir "$work/$1.tmpdir"
}

# run_tree <name> <kind> [VAR=value...] runs the script; the exit status is left in $status
# and the output in $work/<name>.{out,err}.
status=0
run_tree() {
  local name=$1
  set_cmd "$@"
  status=0
  (
    CDPATH='' cd -- "$run_dir" || exit 1
    "${run_cmd[@]}" >"$work/$name.out" 2>"$work/$name.err" </dev/null
  ) || status=$?
}

# remaining <name> lists what is left in the tree's .workflow/tmp/.
remaining() {
  list_dir "$work/$1/.workflow/tmp"
}

errtext() {
  head -c 400 "$work/$1.err" 2>/dev/null || true
}

alive() {
  [ -n "$1" ] && kill -0 "$1" 2>/dev/null
}

# check_tool_tmpdir <rel> <purpose> <name> checks that the first tool call of run <name> got
# a TMPDIR that is the script's own directory directly under the tree's .workflow/tmp/.
check_tool_tmpdir() {
  local line tool_tmp
  line=$(head -n 1 "$work/$3.tools")
  tool_tmp=${line#* TMPDIR=}
  tool_tmp=${tool_tmp%% *}
  if [ "$(dirname -- "$tool_tmp")" != "$work/$3/.workflow/tmp" ] || [[ $(basename -- "$tool_tmp") != devflow-$2.* ]]; then
    fail "$1: the tool's TMPDIR is not the script's temporary directory: $line"
  fi
}

# field <line> <KEY> prints the value of KEY=value in a stand-in tool's log line.
field() {
  local v=${1#* "$2"=}
  printf '%s' "${v%% *}"
}

# check_mmdc_call <name> checks the first mmdc call of run <name>: it runs in the script's own
# temporary directory with a relative TMPDIR that exists below it, an XDG_CONFIG_HOME below it
# (where the browser keeps its crash report database), and absolute paths.
check_mmdc_call() {
  local line cwd tmpdir
  line=$(head -n 1 "$work/$1.tools")
  cwd=$(field "$line" PWD)
  tmpdir=$(field "$line" TMPDIR)
  if [ "$(dirname -- "$cwd")" != "$work/$1/.workflow/tmp" ] || [[ $(basename -- "$cwd") != devflow-check-mermaid.* ]]; then
    fail "tools/check-mermaid.sh: mmdc does not run in the script's temporary directory: $line"
  fi
  case $tmpdir in
    '' | /* | .. | ../* | */../* | */..)
      fail "tools/check-mermaid.sh: mmdc's TMPDIR is not a relative path below its directory: $line"
      ;;
  esac
  if [ "$(field "$line" EXISTS)" != yes ]; then
    fail "tools/check-mermaid.sh: mmdc's TMPDIR does not exist: $line"
  fi
  if [[ $(field "$line" XDG) != "$cwd"/?* ]]; then
    fail "tools/check-mermaid.sh: mmdc's XDG_CONFIG_HOME is not below the script's temporary directory: $line"
  fi
  case $(field "$line" IN) in
    /*) ;;
    *) fail "tools/check-mermaid.sh: mmdc's input is not an absolute path: $line" ;;
  esac
  case $(field "$line" OUT) in
    /*) ;;
    *) fail "tools/check-mermaid.sh: mmdc's output is not an absolute path: $line" ;;
  esac
}

for kind in "${kinds[@]}"; do
  rel=$(rel_of "$kind")
  purpose=$(purpose_of "$kind")

  # Behaviours 1 and 2: the template, and stopping when no directory can be made.
  name=fail_$kind
  make_tree "$name" "$kind"
  run_tree "$name" "$kind" MKTEMP_MODE=fail
  want="$work/$name/.workflow/tmp/devflow-$purpose.XXXXXX"
  if ! grep -qxF -- "$want" "$work/$name.mktemp"; then
    fail "$rel: the mktemp template is not $want; recorded: $(tr '\n' ' ' <"$work/$name.mktemp")"
  fi
  if [ "$status" -eq 0 ]; then
    fail "$rel: expected a non-zero exit status when mktemp fails"
  fi
  if ! grep -qi 'temporary directory' "$work/$name.err"; then
    fail "$rel: stderr does not say the temporary directory could not be created: $(errtext "$name")"
  fi
  if [ -n "$(find "$work/$name.cwd" -mindepth 1 -print -quit)" ]; then
    fail "$rel: files were written into the current directory"
  fi
  if [ -n "$(leaked "$name")" ]; then
    fail "$rel: something was written to TMPDIR: $(leaked "$name")"
  fi
  if [ -s "$work/$name.tools" ]; then
    fail "$rel: a tool was started although no temporary directory could be created: $(tr '\n' ' ' <"$work/$name.tools")"
  fi

  # Behaviour 7: a directory outside .workflow/tmp/ is never removed. A tool stand-in that
  # fails at once ends the two test scripts early.
  name=guard_$kind
  make_tree "$name" "$kind"
  mkdir -p -- "$work/$name.victim"
  : >"$work/$name.victim/sentinel"
  run_tree "$name" "$kind" MKTEMP_MODE=guard "GUARD_TARGET=$work/$name.victim"
  if [ ! -e "$work/$name.victim/sentinel" ]; then
    fail "$rel: the script removed a directory that is not under .workflow/tmp/"
  fi
  if [ "$status" -eq 0 ]; then
    fail "$rel: a run whose directory was not removed exited with status 0"
  fi
  if ! grep -q 'Not removing' "$work/$name.err"; then
    fail "$rel: stderr does not explain why the directory was not removed: $(errtext "$name")"
  fi

  # Behaviour 5: TERM removes the directory and ends the tool it started.
  name=term_$kind
  make_tree "$name" "$kind"
  case $kind in
    mm) set_cmd "$name" "$kind" MMDC_MODE=hang ;;
    br) set_cmd "$name" "$kind" GO_MODE=hang ;;
    *) set_cmd "$name" "$kind" GIT_MODE=hang ;;
  esac
  other=""
  if [ "$kind" != br ]; then
    other=$work/$name/.workflow/tmp/other-run
    mkdir -p -- "$other"
    echo keep >"$other/keep"
  fi
  (
    CDPATH='' cd -- "$run_dir" || exit 1
    exec "${run_cmd[@]}" >"$work/$name.out" 2>"$work/$name.err" </dev/null
  ) &
  run_pid=$!
  bg_run_pid=$run_pid
  bg_stub_file=$work/$name.pid
  for _ in $(seq 100); do
    [ -s "$work/$name.pid" ] && break
    sleep 0.1
  done
  stub_pid=$(cat "$work/$name.pid" 2>/dev/null || true)
  if [ -z "$stub_pid" ]; then
    fail "$rel: the stand-in tool was never started"
  fi
  kill -TERM "$run_pid" 2>/dev/null || true
  if [ "$kind" != mm ] && alive "$stub_pid"; then
    # A foreground child of a script holds back its trap, so end it too, as a terminal does.
    kill -TERM "$stub_pid" 2>/dev/null || true
  fi
  for _ in $(seq 100); do
    alive "$run_pid" || break
    sleep 0.1
  done
  if alive "$run_pid"; then
    kill -KILL "$run_pid" 2>/dev/null || true
    fail "$rel: the script did not end after TERM"
  fi
  status=0
  wait "$run_pid" || status=$?
  bg_run_pid=""
  if [ "$status" -eq 0 ]; then
    fail "$rel: expected a non-zero exit status after TERM"
  fi
  if [ "$kind" = br ]; then
    want_left=""
  else
    want_left="other-run "
  fi
  if [ "$(remaining "$name")" != "$want_left" ]; then
    fail "$rel: expected only '$want_left' in .workflow/tmp/ after TERM, found: $(remaining "$name")"
  fi
  if [ -n "$other" ] && [ "$(cat "$other/keep" 2>/dev/null || true)" != keep ]; then
    fail "$rel: the other run's directory was changed after TERM"
  fi
  if [ -n "$(leaked "$name")" ]; then
    fail "$rel: something was written to TMPDIR: $(leaked "$name")"
  fi
  if alive "$stub_pid"; then
    kill -KILL "$stub_pid" 2>/dev/null || true
    fail "$rel: the tool it started was still running after the script ended"
  fi
done

# Behaviours 3, 4, 6 and 8 for the two scripts that run a tool to completion.
for kind in mm br; do
  rel=$(rel_of "$kind")
  purpose=$(purpose_of "$kind")
  case $kind in
    mm) fail_env=MMDC_MODE=fail ;;
    br) fail_env=GO_MODE=fail ;;
  esac

  name=ok_$kind
  make_tree "$name" "$kind"
  other=$work/$name/.workflow/tmp/other-run
  if [ "$kind" = mm ]; then
    mkdir -p -- "$other"
    echo keep >"$other/keep"
    run_tree "$name" "$kind" RELDIR=1
  else
    run_tree "$name" "$kind" "FAKE_OTHER=$other"
  fi
  if [ "$status" -ne 0 ]; then
    fail "$rel: expected the run with working tools to pass: $(errtext "$name")"
  fi
  if [ -n "$(leaked "$name")" ]; then
    fail "$rel: something was written to TMPDIR: $(leaked "$name")"
  fi
  if [ "$(remaining "$name")" != "other-run " ]; then
    fail "$rel: expected only the other run's directory in .workflow/tmp/ after a passing run, found: $(remaining "$name")"
  fi
  if [ "$(cat "$other/keep" 2>/dev/null || true)" != keep ]; then
    fail "$rel: the other run's directory was changed"
  fi

  # Behaviour 8: go gets the script's own directory as TMPDIR and GOTMPDIR; mmdc gets the
  # environment and paths check_mmdc_call describes, here with a relative directory argument.
  if [ "$kind" = mm ]; then
    check_mmdc_call "$name"
  else
    check_tool_tmpdir "$rel" "$purpose" "$name"
    line=$(head -n 1 "$work/$name.tools")
    tool_tmp=${line#* TMPDIR=}
    tool_tmp=${tool_tmp%% *}
    if [[ $line != *" GOTMPDIR=$tool_tmp" ]]; then
      fail "$rel: the tool's GOTMPDIR is not its TMPDIR: $line"
    fi
  fi

  name=bad_$kind
  make_tree "$name" "$kind"
  run_tree "$name" "$kind" "$fail_env"
  if [ "$status" -eq 0 ]; then
    fail "$rel: expected a non-zero exit status when the tool fails"
  fi
  if [ -n "$(remaining "$name")" ] || [ -n "$(leaked "$name")" ]; then
    fail "$rel: the temporary directory was not removed after a failure: $(remaining "$name")$(leaked "$name")"
  fi
  if [ "$kind" = mm ]; then
    for text in a.md 'diagram 1' 'line 3'; do
      if ! grep -qF -- "$text" "$work/$name.err"; then
        fail "$rel: the failure message does not say '$text': $(errtext "$name")"
      fi
    done
  elif ! grep -q 'linux-amd64' "$work/$name.err"; then
    fail "$rel: the failure message does not name the platform: $(errtext "$name")"
  fi
done

# Under CI the script passes a puppeteer configuration that keeps --no-sandbox.
name=ci_mm
make_tree "$name" mm
run_tree "$name" mm CI=true
if [ "$status" -ne 0 ]; then
  fail "tools/check-mermaid.sh: expected the run under CI to pass: $(errtext "$name")"
fi
cfg=$(field "$(head -n 1 "$work/$name.tools")" CFG)
case $cfg in
  /*) ;;
  *) fail "tools/check-mermaid.sh: under CI mmdc got no absolute puppeteer configuration path: '$cfg'" ;;
esac
if ! grep -qF -- '--no-sandbox' "$work/$name.tools.cfg" 2>/dev/null; then
  fail "tools/check-mermaid.sh: under CI the puppeteer configuration lacks --no-sandbox"
fi

# A relative PUPPETEER_EXECUTABLE_PATH and PUPPETEER_CACHE_DIR reach mmdc as absolute paths
# resolved against the caller's directory; PUPPETEER_TMP_DIR does not reach it.
name=pup_mm
make_tree "$name" mm
mkdir -p -- "$work/$name/bin-rel"
printf '#!/bin/sh\n' >"$work/$name/bin-rel/chrome"
chmod +x -- "$work/$name/bin-rel/chrome"
run_tree "$name" mm RELDIR=1 PUPPETEER_EXECUTABLE_PATH=bin-rel/chrome PUPPETEER_CACHE_DIR=cache-rel \
  "PUPPETEER_TMP_DIR=$work/$name.puppeteer-tmp"
if [ "$status" -ne 0 ]; then
  fail "tools/check-mermaid.sh: expected the run with relative puppeteer paths to pass: $(errtext "$name")"
fi
line=$(head -n 1 "$work/$name.tools")
if [ "$(field "$line" PEXE)" != "$work/$name/bin-rel/chrome" ]; then
  fail "tools/check-mermaid.sh: a relative PUPPETEER_EXECUTABLE_PATH did not reach mmdc as an absolute path: $line"
fi
if [ "$(field "$line" PCACHE)" != "$work/$name/cache-rel" ]; then
  fail "tools/check-mermaid.sh: a relative PUPPETEER_CACHE_DIR did not reach mmdc as an absolute path: $line"
fi
if [ -n "$(field "$line" PTMP)" ]; then
  fail "tools/check-mermaid.sh: PUPPETEER_TMP_DIR reached mmdc: $line"
fi

# Behaviour 9: a directory that cannot be removed fails a run that would have passed.
name=rm_mm
make_tree "$name" mm
run_tree "$name" mm RM_FAIL=1
if [ "$status" -eq 0 ]; then
  fail "tools/check-mermaid.sh: a passing run exited with status 0 although its directory could not be removed"
fi
if ! grep -qi 'cannot remove' "$work/$name.err"; then
  fail "tools/check-mermaid.sh: stderr does not say the temporary directory could not be removed: $(errtext "$name")"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed." >&2
  exit 1
fi
echo "All checks passed."

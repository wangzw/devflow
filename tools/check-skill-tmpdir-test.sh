#!/usr/bin/env bash
# Tests that the skill and tools test scripts build their temporary directory under the
# .workflow/tmp/ of the checkout that contains them whatever TMPDIR and the current
# directory are, that the skill scripts, which have no errexit, stop instead of writing
# anything when the directory cannot be created or they are not in a checkout of this
# repository, and that every script removes its own temporary directory, and only that
# one, on every exit, and does not pass when it could not.
set -euo pipefail

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)
tmp_base=$root/.workflow/tmp

mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-tmpdir-test.XXXXXX")
elsewhere=$work/elsewhere
mkdir -p -- "$elsewhere"
echo "Temporary directory: $work"

failures=0
fail() {
  printf '%s\n' "$*" >&2
  failures=$((failures + 1))
}

cleanup() {
  local status=$?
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

fake_bin="$work/bin"
mkdir -p -- "$fake_bin"
cat >"$fake_bin/mktemp" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$@" >>"$MKTEMP_LOG"
echo "mktemp: stand-in failure" >&2
exit 1
FAKE
chmod +x -- "$fake_bin/mktemp"

# run_failing_mktemp <name> <script> [cwd] runs the script with the failing mktemp, with
# cwd (default: the empty directory $work/<name>.cwd) as its current directory and
# $elsewhere as TMPDIR. It leaves the exit status, stdout, stderr and recorded mktemp
# arguments in $work/<name>.{status,out,err,log}.
run_failing_mktemp() {
  local name=$1 script=$2 status=0
  local cwd=${3:-$work/$name.cwd}
  mkdir -p -- "$cwd"
  : >"$work/$name.log"
  (
    CDPATH='' cd -- "$cwd" || exit 1
    PATH="$fake_bin:$PATH" TMPDIR="$elsewhere" MKTEMP_LOG="$work/$name.log" \
      bash "$script" >"$work/$name.out" 2>"$work/$name.err" </dev/null
  ) || status=$?
  printf '%s\n' "$status" >"$work/$name.status"
}

# template_recorded <name> <template> succeeds when the failing mktemp of run <name> was
# given exactly this template.
template_recorded() {
  local arg
  while IFS= read -r arg; do
    if [[ $arg == "$2" ]]; then
      return 0
    fi
  done <"$work/$1.log"
  return 1
}

scripts=(
  skills/devflow-workflow/scripts/tests/run.sh
  skills/devflow-workflow/scripts/tests/plan-history.sh
  tools/check-skill-text-test.sh
  tools/check-skill-notify-subscription-test.sh
  skills/devflow-sessions/scripts/tests/run.sh
)
templates=(
  devflow-cr-test.XXXXXX
  devflow-plan-history-test.XXXXXX
  devflow-skill-text.XXXXXX
  devflow-skill-notify-subscription.XXXXXX
  ds.XXXXXX
)

for i in "${!scripts[@]}"; do
  rel=${scripts[$i]}
  name=${rel//\//_}
  run_failing_mktemp "$name" "$root/$rel"

  if ! template_recorded "$name" "$tmp_base/${templates[$i]}"; then
    fail "$rel: the mktemp template is not $tmp_base/${templates[$i]}; recorded: $(tr '\n' ' ' <"$work/$name.log")"
  fi

  status=$(cat "$work/$name.status")
  if [ "$status" -eq 0 ]; then
    fail "$rel: expected a non-zero exit status when mktemp fails"
  fi
  if [[ $rel == skills/* ]] && ! grep -qi 'temporary directory' "$work/$name.err"; then
    fail "$rel: stderr does not say the temporary directory could not be created: $(head -c 300 "$work/$name.err")"
  fi
  leftovers=$(find "$work/$name.cwd" -mindepth 1 -print -quit)
  if [ -n "$leftovers" ]; then
    fail "$rel: files were written into the current directory: $leftovers"
  fi
done

# The current directory belongs to another checkout; the script looks at its own location.
other=$work/other-checkout
mkdir -p -- "$other"
git -C "$other" init -q
run_failing_mktemp other_cwd "$root/${scripts[1]}" "$other"
if ! template_recorded other_cwd "$tmp_base/${templates[1]}"; then
  fail "${scripts[1]}: run from another checkout, the mktemp template is not $tmp_base/${templates[1]}; recorded: $(tr '\n' ' ' <"$work/other_cwd.log")"
fi
if [ -e "$other/.workflow" ]; then
  fail "${scripts[1]}: run from another checkout, .workflow was created there"
fi

# The skill scripts run from a copy where no git repository contains them, or where the
# repository containing them does not track them, and must stop before creating anything.
for layout in noparent untracked; do
  for rel in "${scripts[@]}"; do
    [[ $rel == skills/* ]] || continue
    name=${layout}_${rel//\//_}
    copy="$work/$name.tree"
    mkdir -p -- "$copy/$(dirname -- "$rel")" "$work/$name.cwd"
    cp -- "$root/$rel" "$copy/$rel"
    if [ "$layout" = untracked ]; then
      git -C "$copy" init -q
      printf '/*\n' >"$copy/.gitignore"
    fi
    status=0
    (
      CDPATH='' cd -- "$work/$name.cwd" || exit 1
      GIT_CEILING_DIRECTORIES="$work" TMPDIR="$elsewhere" \
        bash "$copy/$rel" >"$work/$name.out" 2>"$work/$name.err" </dev/null
    ) || status=$?
    if [ "$status" -eq 0 ]; then
      fail "$rel ($layout): expected a non-zero exit status outside a checkout of this repository"
    fi
    if ! grep -qi 'git checkout' "$work/$name.err"; then
      fail "$rel ($layout): stderr does not say it must run in a checkout of the repository: $(head -c 300 "$work/$name.err")"
    fi
    created=$(find "$work/$name.cwd" "$elsewhere" -mindepth 1 -print -quit)
    if [ -z "$created" ]; then
      created=$(find "$copy" -name .workflow -print -quit)
    fi
    if [ -n "$created" ]; then
      fail "$rel ($layout): something was created outside a checkout of this repository: $created"
    fi
  done
done

# make_checkout <name> [file...] creates a git checkout $work/<name> tracking copies of the
# given repository files.
make_checkout() {
  local dir="$work/$1" rel
  shift
  mkdir -p -- "$dir"
  git -C "$dir" init -q
  for rel in "$@"; do
    mkdir -p -- "$dir/$(dirname -- "$rel")"
    cp -- "$root/$rel" "$dir/$rel"
  done
  if [ "$#" -gt 0 ]; then
    git -C "$dir" add -- "$@"
  fi
}

# run_in <name> <script> runs a script of checkout $work/<name> from the empty directory
# $work/<name>.cwd, with $elsewhere as TMPDIR and the remaining arguments as extra
# environment assignments. It leaves the exit status in $status and the output in
# $work/<name>.{out,err}.
run_in() {
  local name=$1 script=$2
  shift 2
  mkdir -p -- "$work/$name.cwd"
  status=0
  (
    CDPATH='' cd -- "$work/$name.cwd" || exit 1
    env TMPDIR="$elsewhere" "$@" bash "$work/$name/$script" >"$work/$name.out" 2>"$work/$name.err" </dev/null
  ) || status=$?
}

# Two scripts without errexit and one with it, as small checkouts they can run in.
ph=skills/devflow-workflow/scripts/tests/plan-history.sh
ns=tools/check-skill-notify-subscription-test.sh
ds=skills/devflow-sessions/scripts/tests/run.sh

# quick_checkout <name> <script> <status> creates a checkout $work/<name> tracking a copy of
# the script that exits with <status> as soon as it has installed its cleanup, so that only
# the cleanup runs and not the script's own cases.
quick_checkout() {
  make_checkout "$1" "$2"
  awk -v n="$3" '{ print } /^trap .exit 1. INT TERM HUP$/ { print "exit " n }' "$root/$2" >"$work/$1/$2"
}

# The directory cannot be created because .workflow is a file.
for rel in "$ph" "$ns" "$ds"; do
  name=blocked_${rel//\//_}
  make_checkout "$name" "$rel"
  : >"$work/$name/.workflow"
  run_in "$name" "$rel"
  if [ "$status" -eq 0 ]; then
    fail "$rel: expected a non-zero exit status when .workflow/tmp cannot be created"
  fi
  if [[ $rel == skills/* ]] && ! grep -qi 'temporary directory' "$work/$name.err"; then
    fail "$rel: stderr does not say the temporary directory could not be created: $(head -c 300 "$work/$name.err")"
  fi
  leftovers=$(find "$work/$name.cwd" -mindepth 1 -print -quit)
  if [ -n "$leftovers" ]; then
    fail "$rel: files were written into the current directory: $leftovers"
  fi
done

# Every exit removes the script's own temporary directory and leaves the directory of
# another run in the same .workflow/tmp/ alone.
for name in exit_ok_ph exit_ok_ns exit_ok_ds exit_fail_ph exit_fail_ns exit_fail_ds; do
  case $name in
    *_ph) script=$ph ;;
    *_ds) script=$ds ;;
    *) script=$ns ;;
  esac
  case $name in
    exit_ok_*) quick_checkout "$name" "$script" 0 ;;
    *) quick_checkout "$name" "$script" 3 ;;
  esac
  mkdir -p -- "$work/$name/.workflow/tmp/other-run"
  run_in "$name" "$script"
  if [[ $name == exit_ok_* && $status -ne 0 ]]; then
    fail "$name: expected the script to pass: $(head -c 300 "$work/$name.err")"
  fi
  if [[ $name == exit_fail_* && $status -eq 0 ]]; then
    fail "$name: expected the script to fail"
  fi
  remaining=$(ls -1A "$work/$name/.workflow/tmp" 2>/dev/null || true)
  if [ "$remaining" != other-run ]; then
    fail "$name: expected only the other run's directory to remain in .workflow/tmp/, found: $(printf '%s' "$remaining" | tr '\n' ' ')"
  fi
done

# run.sh also has to stop its stand-in server on exit; a second EXIT trap for that would
# replace the cleanup. A stand-in cr.sh that exits at once makes every case fail quickly,
# which does not matter here; the summary line shows that the run reached its end.
run_sh=skills/devflow-workflow/scripts/tests/run.sh
make_checkout exit_run_sh "$run_sh"
printf '#!/usr/bin/env bash\nexit 0\n' >"$work/exit_run_sh/skills/devflow-workflow/scripts/cr.sh"
run_in exit_run_sh "$run_sh"
if ! grep -q '^passed [0-9]*, failed [0-9]*' "$work/exit_run_sh.out"; then
  fail "$run_sh: the run did not reach its summary line: $(head -c 300 "$work/exit_run_sh.err")"
fi
remaining=$(ls -A "$work/exit_run_sh/.workflow/tmp" 2>/dev/null || true)
if [ -n "$remaining" ]; then
  fail "$run_sh: its temporary directory was not removed on exit: $(printf '%s' "$remaining" | tr '\n' ' ')"
fi

# A cleanup that cannot remove the directory says so and makes a passing run fail.
rm_bin="$work/rm-bin"
mkdir -p -- "$rm_bin"
printf '#!/usr/bin/env bash\nexit 1\n' >"$rm_bin/rm"
chmod +x -- "$rm_bin/rm"
for kind in ph ns ds; do
  name=rmfail_$kind
  script=${!kind}
  quick_checkout "$name" "$script" 0
  run_in "$name" "$script" PATH="$rm_bin:$PATH"
  if [ "$status" -eq 0 ]; then
    fail "$name: a passing run exited with status 0 although its directory could not be removed"
  fi
  if ! grep -qi 'cannot remove' "$work/$name.err"; then
    fail "$name: stderr does not say the temporary directory could not be removed: $(head -c 300 "$work/$name.err")"
  fi
done

# .workflow is a symbolic link to a directory of the checkout at another depth.
quick_checkout symlink_ph "$ph" 0
mkdir -p -- "$work/symlink_ph/deeper/real-workflow/tmp"
ln -s deeper/real-workflow "$work/symlink_ph/.workflow"
run_in symlink_ph "$ph"
remaining=$(ls -A "$work/symlink_ph/deeper/real-workflow/tmp" 2>/dev/null || true)
if [ -n "$remaining" ]; then
  fail "symlink_ph: the temporary directory was not removed behind a .workflow symbolic link: $remaining"
fi
if grep -q 'Not removing' "$work/symlink_ph.err"; then
  fail "symlink_ph: the cleanup refused to remove its directory behind a .workflow symbolic link: $(head -c 300 "$work/symlink_ph.err")"
fi

# A path outside .workflow/tmp/, or .workflow/tmp/ itself, is never removed.
guard_bin="$work/guard-bin"
mkdir -p -- "$guard_bin"
cat >"$guard_bin/mktemp" <<'FAKE'
#!/usr/bin/env bash
mkdir -p -- "$GUARD_TARGET"
printf '%s\n' "$GUARD_TARGET"
FAKE
chmod +x -- "$guard_bin/mktemp"
for case in ph:victim ns:.workflow/tmp ds:victim; do
  kind=${case%%:*}
  target=${case#*:}
  name=guard_$kind
  script=${!kind}
  quick_checkout "$name" "$script" 0
  mkdir -p -- "$work/$name/$target"
  : >"$work/$name/$target/sentinel"
  run_in "$name" "$script" PATH="$guard_bin:$PATH" GUARD_TARGET="$work/$name/$target"
  if [ ! -e "$work/$name/$target/sentinel" ]; then
    fail "$name: the script removed $target, which is not under .workflow/tmp/"
  fi
  if [ "$status" -eq 0 ]; then
    fail "$name: a passing run exited with status 0 although its directory was not removed"
  fi
  if ! grep -q 'Not removing' "$work/$name.err"; then
    fail "$name: stderr does not explain why $target was not removed: $(head -c 300 "$work/$name.err")"
  fi
done

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed." >&2
  exit 1
fi
echo "All checks passed."

#!/usr/bin/env bash
# Tests that the skill and tools test scripts build their temporary directory under TMPDIR,
# and that the two scripts without errexit stop when mktemp fails instead of writing into
# the current directory. A stand-in mktemp records its arguments and always fails.
set -euo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)

work=$(mktemp -d "${TMPDIR:-/tmp}/devflow-tmpdir-test.XXXXXX")
echo "Temporary directory: $work"

failures=0
fail() {
  printf '%s\n' "$*" >&2
  failures=$((failures + 1))
}

cleanup() {
  local status=$?
  if [ "$status" -eq 0 ] && [ "$failures" -eq 0 ]; then
    rm -rf -- "$work"
    echo "Removed temporary directory: $work"
  else
    echo "Temporary directory kept for inspection: $work" >&2
  fi
}
trap cleanup EXIT

fake_bin="$work/bin"
mkdir -p -- "$fake_bin"
cat >"$fake_bin/mktemp" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$@" >>"$MKTEMP_LOG"
echo "mktemp: stand-in failure" >&2
exit 1
FAKE
chmod +x -- "$fake_bin/mktemp"

# run_failing_mktemp <name> <script> runs the script with the failing mktemp, with
# $work/<name>.cwd (empty) as its current directory and $work/<name>.tmpdir as TMPDIR.
# It leaves the exit status, stdout, stderr and recorded mktemp arguments in
# $work/<name>.{status,out,err,log}.
run_failing_mktemp() {
  local name=$1 script=$2 status=0
  local cwd="$work/$name.cwd" custom_tmp="$work/$name.tmpdir"
  mkdir -p -- "$cwd" "$custom_tmp"
  : >"$work/$name.log"
  (
    CDPATH='' cd -- "$cwd" || exit 1
    PATH="$fake_bin:$PATH" TMPDIR="$custom_tmp" MKTEMP_LOG="$work/$name.log" \
      bash "$script" >"$work/$name.out" 2>"$work/$name.err" </dev/null
  ) || status=$?
  printf '%s\n' "$status" >"$work/$name.status"
}

scripts=(
  skills/devflow-workflow/scripts/tests/run.sh
  skills/devflow-workflow/scripts/tests/plan-history.sh
  tools/check-skill-text-test.sh
  tools/check-skill-notify-subscription-test.sh
)

for rel in "${scripts[@]}"; do
  name=${rel//\//_}
  run_failing_mktemp "$name" "$root/$rel"

  custom_tmp="$work/$name.tmpdir"
  template_ok=0
  while IFS= read -r arg; do
    if [[ $arg == "$custom_tmp"/* ]]; then
      template_ok=1
    fi
  done <"$work/$name.log"
  if [ "$template_ok" -eq 0 ]; then
    fail "$rel: the mktemp template does not start with TMPDIR ($custom_tmp); recorded: $(tr '\n' ' ' <"$work/$name.log")"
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

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed." >&2
  exit 1
fi
echo "All checks passed."

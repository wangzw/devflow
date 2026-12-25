#!/usr/bin/env bash
# Tests for plan-history.sh: a fake date sets the UTC time. Needs a git checkout of the repository; the temporary directory is created under .workflow/tmp/ of the checkout that contains this script, ignoring TMPDIR, and removed on every exit.
set -uo pipefail

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
scripts_dir=$(CDPATH='' cd -- "$here/.." && pwd -P)
script=$scripts_dir/plan-history.sh
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
if ! root=$(git -C "$here" rev-parse --show-toplevel) ||
  ! git -C "$here" ls-files --error-unmatch -- "$(basename -- "$0")" >/dev/null; then
  echo "$here is not in a git checkout that tracks this script: run it from a git checkout of the repository" >&2
  exit 1
fi
root=$(CDPATH='' cd -- "$root" && pwd -P)
tmp_base=$root/.workflow/tmp
if ! mkdir -p -- "$tmp_base" || ! tmp_base=$(CDPATH='' cd -- "$tmp_base" && pwd -P) ||
  ! work=$(mktemp -d "$tmp_base/devflow-plan-history-test.XXXXXX"); then
  echo "cannot create a temporary directory under $tmp_base" >&2
  exit 1
fi

passed=0
failed=0

# Removes only the directory this script created, on every exit.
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

ok() {
  passed=$((passed + 1))
}

bad() {
  failed=$((failed + 1))
  echo "failed: $1" >&2
}

fake_bin=$work/fake-bin
mkdir -p "$fake_bin"
cat >"$fake_bin/date" <<'EOF'
#!/usr/bin/env bash
if [ "$#" -eq 2 ] && [ "$1" = "-u" ] && [ "$2" = "+%Y%m%dT%H%M%S" ]; then
  cat "$FAKE_DATE_STATE"
else
  printf 'unexpected date arguments: %s\n' "$*" >&2
  exit 1
fi
EOF
chmod 755 "$fake_bin/date"

state=$work/now
out=$work/out
err=$work/err
status=0

set_now() {
  printf '%s\n' "$1" >"$state"
}

file_digest() {
  local path=$1 line
  if command -v sha256sum >/dev/null 2>&1; then
    line=$(sha256sum <"$path")
  else
    line=$(shasum -a 256 <"$path")
  fi
  printf '%s\n' "${line%% *}"
}

run_in() {
  local dir=$1
  shift
  (
    CDPATH='' cd -- "$dir" &&
      PATH="$fake_bin:$PATH" FAKE_DATE_STATE="$state" "$script" "$@"
  ) >"$out" 2>"$err"
  status=$?
}

count_archives() {
  local dir=$1 n=0 f
  for f in "$dir"/*.md; do
    [ -f "$f" ] || continue
    n=$((n + 1))
  done
  printf '%s\n' "$n"
}

check_file() {
  local label=$1 path=$2 expected=$3
  if [ -f "$path" ]; then ok; else bad "$label: missing $path"; fi
  if [ -f "$path" ] && cmp -s -- "$path" "$expected"; then
    ok
  else
    bad "$label: content of $path differs from $expected"
  fi
}

check_only_archives() {
  local label=$1 project=$2 expected=$3 actual want
  actual=$(find "$project" -type f | LC_ALL=C sort)
  want=$(printf '%s\n' "$expected" | LC_ALL=C sort)
  if [ "$actual" = "$want" ]; then
    ok
  else
    bad "$label: files under $project are not only the archive files: $actual"
  fi
}

# Missing arguments and invalid inputs fail without writing anything.
error_project=$work/error-project
mkdir -p "$error_project"

run_in "$error_project"
if [ "$status" -eq 2 ] && grep -q 'Usage:' "$err"; then ok; else bad "no arguments: exit $status, $err"; fi

run_in "$error_project" 41
if [ "$status" -eq 2 ] && grep -q 'Usage:' "$err"; then ok; else bad "one argument: exit $status, $err"; fi

run_in "$error_project" 41 "$work/missing.md" extra
if [ "$status" -eq 2 ] && grep -q 'Usage:' "$err"; then ok; else bad "three arguments: exit $status, $err"; fi

run_in "$error_project" 41 "$work/missing.md"
if [ "$status" -eq 1 ] && grep -q 'plan file not found' "$err"; then ok; else bad "missing plan file: exit $status, $err"; fi

run_in "$error_project" abc "$work/missing.md"
if [ "$status" -eq 2 ] && grep -q 'digits only' "$err"; then ok; else bad "invalid issue number: exit $status, $err"; fi

mkdir -p "$work/plan-dir"
run_in "$error_project" 41 "$work/plan-dir"
if [ "$status" -eq 1 ] && grep -q 'plan file not found' "$err"; then ok; else bad "plan path is a directory: exit $status, $err"; fi

if [ ! -e "$error_project/.workflow" ]; then ok; else bad "error cases wrote .workflow"; fi

run_in "$error_project" --help
if [ "$status" -eq 0 ] && grep -q 'Usage:' "$out"; then ok; else bad "--help: exit $status, $err"; fi
if [ ! -e "$error_project/.workflow" ]; then ok; else bad "--help wrote .workflow"; fi

# First write: paths and a plan file with spaces, UTC time and SHA-256 prefix in the name.
project="$work/My Project"
mkdir -p "$project"
plans="$work/Plan Files"
mkdir -p "$plans"
plan1="$plans/unit 12 plan.md"
plan2="$plans/unit 12 plan v2.md"
cat >"$plan1" <<'EOF'
# Unit 12 plan
Draft one.
EOF
cat >"$plan2" <<'EOF'
# Unit 12 plan
Draft two.
EOF

digest1=$(file_digest "$plan1")
digest2=$(file_digest "$plan2")
short1=${digest1:0:8}
short2=${digest2:0:8}

time1=20261218T031500
set_now "$time1"
run_in "$project" 41 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "first write: exit $status, $err"; fi

archive_dir="$project/.workflow/plan-history/41"
file1="$archive_dir/$time1-$short1.md"
check_file "first write" "$file1" "$plan1"
case "${file1##*/}" in
  [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f].md) ok ;;
  *) bad "archive file name format: ${file1##*/}" ;;
esac
if [ "$(file_digest "$plan1")" = "$digest1" ]; then ok; else bad "plan file changed during first write"; fi
check_only_archives "first write" "$project" "$file1"

# The same content at a later time is not written again.
time2=20261218T031600
set_now "$time2"
run_in "$project" 41 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "duplicate content: exit $status, $err"; fi
if [ "$(count_archives "$archive_dir")" = "1" ]; then ok; else bad "duplicate content created another file"; fi
check_only_archives "duplicate content" "$project" "$file1"

# Two plan versions produce two files with their own time and digest.
time3=20261218T032000
set_now "$time3"
run_in "$project" 41 "$plan2"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "second version: exit $status, $err"; fi
file2="$archive_dir/$time3-$short2.md"
check_file "second version" "$file2" "$plan2"
if [ "$(count_archives "$archive_dir")" = "2" ]; then ok; else bad "two versions did not produce two files"; fi
check_file "first version after second" "$file1" "$plan1"
check_only_archives "two versions" "$project" "$(printf '%s\n%s' "$file1" "$file2")"

# Archiving content equal to an older version still writes when the latest version differs.
time4=20261218T033000
set_now "$time4"
run_in "$project" 41 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "third version: exit $status, $err"; fi
file3="$archive_dir/$time4-$short1.md"
check_file "third version repeats first content" "$file3" "$plan1"
if [ "$(count_archives "$archive_dir")" = "3" ]; then ok; else bad "third version did not add a third file"; fi

# The latest version is the third one; repeating it is a no-op.
time5=20261218T034000
set_now "$time5"
run_in "$project" 41 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "duplicate latest: exit $status, $err"; fi
if [ "$(count_archives "$archive_dir")" = "3" ]; then ok; else bad "duplicate latest created another file"; fi

# Another issue with the same content has its own history and latest digest.
time6=20261218T035000
set_now "$time6"
run_in "$project" 42 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "other issue: exit $status, $err"; fi
file_other="$project/.workflow/plan-history/42/$time6-$short1.md"
check_file "other issue" "$file_other" "$plan1"
if [ "$(count_archives "$archive_dir")" = "3" ]; then ok; else bad "other issue changed issue 41 files"; fi
if [ "$(count_archives "$project/.workflow/plan-history/42")" = "1" ]; then ok; else bad "other issue did not get one file"; fi

# Two different plans saved in the same second have distinct names.
time7=20261218T040000
set_now "$time7"
run_in "$project" 43 "$plan1"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "same-second first plan: exit $status, $err"; fi
run_in "$project" 43 "$plan2"
if [ "$status" -eq 0 ] && [ ! -s "$err" ]; then ok; else bad "same-second second plan: exit $status, $err"; fi
if [ "$(count_archives "$project/.workflow/plan-history/43")" = "2" ]; then ok; else bad "same-second plans collided"; fi
file_s1="$project/.workflow/plan-history/43/$time7-$short1.md"
file_s2="$project/.workflow/plan-history/43/$time7-$short2.md"
if [ "$file_s1" != "$file_s2" ] && [ -f "$file_s1" ] && [ -f "$file_s2" ]; then ok; else bad "same-second file names are not distinct"; fi

check_only_archives "final state" "$project" "$(printf '%s\n%s\n%s\n%s\n%s\n%s' "$file1" "$file2" "$file3" "$file_other" "$file_s1" "$file_s2")"

# Install the skill into a temporary HOME following references/setup.md, then
# run the bare command that references/architect.md gives from a project root.
skill_root=$(CDPATH='' cd -- "$scripts_dir/.." && pwd -P)
architect_doc="$skill_root/references/architect.md"
setup_doc="$skill_root/references/setup.md"

if grep -Fq 'plan-history.sh <issue 号> <计划文件>' "$architect_doc"; then ok; else bad "architect.md does not call plan-history.sh by name"; fi

install_home=$work/install-home
mkdir -p -- "$install_home/.claude/skills"
cp -a -- "$skill_root" "$install_home/.claude/skills/devflow-workflow"
install_commands=$work/setup-install.sh
awk '
  /^## 每台机器/ { in_machine = 1; next }
  in_machine && /^## / { exit }
  in_machine && /^[[:space:]]*```sh[[:space:]]*$/ { inside = 1; next }
  in_machine && inside && /^[[:space:]]*```[[:space:]]*$/ { exit }
  in_machine && inside { print }
' "$setup_doc" > "$install_commands"
if [ -s "$install_commands" ]; then ok; else bad "setup.md has no sh commands under 每台机器"; fi
if (
  HOME=$install_home
  PATH="$fake_bin:$install_home/.local/bin:/usr/local/bin:/usr/bin:/bin"
  export HOME PATH
  bash "$install_commands"
) >"$out" 2>"$err"; then ok; else bad "setup.md install commands failed: $(cat "$err")"; fi
if [ -x "$install_home/.local/bin/cr.sh" ] && [ -x "$install_home/.local/bin/plan-history.sh" ]; then
  ok
else
  bad "setup.md links are missing or not executable"
fi

install_project=$work/install-project
mkdir -p -- "$install_project"
install_plan=$work/install-plan.md
cat >"$install_plan" <<'EOF'
# Installed plan
Archived through the documented command.
EOF
set_now 20261218T050000
install_digest=$(file_digest "$install_plan")
install_short=${install_digest:0:8}
if (
  CDPATH='' cd -- "$install_project" &&
    HOME=$install_home PATH="$fake_bin:$install_home/.local/bin:/usr/local/bin:/usr/bin:/bin" \
      FAKE_DATE_STATE="$state" plan-history.sh 44 "$install_plan"
) >"$out" 2>"$err"; then
  ok
else
  bad "documented plan-history.sh command failed: $(cat "$err")"
fi
install_archive="$install_project/.workflow/plan-history/44/20261218T050000-$install_short.md"
check_file "documented install archive" "$install_archive" "$install_plan"

echo "passed ${passed}, failed ${failed}"
[ "$failed" -eq 0 ]

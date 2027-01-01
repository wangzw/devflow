#!/usr/bin/env bash
# Tests for tools/check-commits.sh: the merge segment usage, usage errors, the work branch usage,
# and that the commits the work branch usage accepts fold cleanly with git rebase --autosquash,
# both on the base they were written on and after a plain replay onto a newer base.
# The temporary directory is created under .workflow/tmp/ of the checkout that contains this script,
# ignoring TMPDIR, and removed on every exit.
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
tool="$root/tools/check-commits.sh"

tmp_base=$root/.workflow/tmp
mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-check-commits.XXXXXX")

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

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Tester GIT_AUTHOR_EMAIL=tester@example.com
export GIT_COMMITTER_NAME=Tester GIT_COMMITTER_EMAIL=tester@example.com

failures=0
repo=
out=
status=0

fail() {
  echo "FAIL $1: $2" >&2
  [ -z "$out" ] || printf '%s\n' "$out" >&2
  failures=$((failures + 1))
}

# new_repo <name>: a fresh repository with a base commit; sets repo and base.
new_repo() {
  repo="$work/$1"
  git init -q -b main "$repo"
  git -C "$repo" commit -q --allow-empty -m "base commit"
  base=$(git -C "$repo" rev-parse HEAD)
}

# commit <file> <subject> [body]: commits a new line in <file>.
commit() {
  echo "$2" >>"$repo/$1"
  git -C "$repo" add -- "$1"
  if [ $# -ge 3 ]; then
    git -C "$repo" commit -q -m "$2" -m "$3"
  else
    git -C "$repo" commit -q -m "$2"
  fi
}

# run <args...>: runs the tool in $repo, sets out (stdout and stderr) and status.
run() {
  status=0
  out=$(env -C "$repo" "$tool" "$@" 2>&1) || status=$?
}

# expect <name> <status> [text]
expect() {
  local name=$1 want=$2 text=${3:-}
  if [ "$status" -ne "$want" ]; then
    fail "$name" "expected exit $want, got $status"
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    fail "$name" "expected output containing '$text'"
  else
    echo "ok $name"
  fi
}

# 1. Merge segment usage.
new_repo default-plain
commit a.txt "feat: one"
commit a.txt "feat: two"
run "$base"
expect default-plain-passes 0 "Commit check passed: 2 commits in $base..HEAD, no pending or merge commits."

for prefix in fixup squash amend; do
  new_repo "default-$prefix"
  commit a.txt "feat: one"
  commit a.txt "$prefix! feat: one"
  pending=$(git -C "$repo" rev-parse HEAD)
  run "$base"
  expect "default-rejects-$prefix" 1 "$pending $prefix! feat: one"
done

new_repo default-merge
commit a.txt "feat: one"
git -C "$repo" switch -q -c side "$base"
commit b.txt "feat: side"
git -C "$repo" switch -q main
git -C "$repo" merge -q --no-ff -m "merge side" side
merge=$(git -C "$repo" rev-parse HEAD)
run "$base"
expect default-rejects-merge 1 "$merge merge side"

# 2. Usage errors.
new_repo usage
commit a.txt "feat: one"
run
expect usage-no-argument 2
run "$base" extra
expect usage-extra-argument 2
run --bogus "$base"
expect usage-unknown-option 2
run --work-branch
expect usage-option-only 2
run --work-branch "$base" extra
expect usage-option-extra-argument 2
run not-a-commit
expect usage-base-not-a-commit 2
run --work-branch not-a-commit
expect usage-work-branch-base-not-a-commit 2

# 3. Work branch usage accepts.
# build_accepted <name>: a range covering every accepted form; sets repo and base.
build_accepted() {
  new_repo "$1"
  commit a.txt "feat: one"
  commit b.txt "feat: two"
  commit c.txt "feat: three"
  commit d.txt "feat: four"
  commit e.txt "fixup! feat: one"
  git -C "$repo" commit -q --allow-empty --fixup="$(git -C "$repo" rev-parse HEAD)"
  git -C "$repo" commit -q --allow-empty -m "amend! feat: two" -m "feat: two, reworded"
  git -C "$repo" commit -q --allow-empty -m "fixup! feat: two"
}

new_repo accept-fixup
commit a.txt "feat: one"
commit a.txt "fixup! feat: one"
run --work-branch "$base"
expect accept-fixup 0 "Commit check passed (work branch): 2 commits in $base..HEAD, 1 pending commit with a target in the range, no merge commits."

new_repo accept-amend
commit a.txt "feat: one"
git -C "$repo" commit -q --allow-empty -m "amend! feat: one" -m "feat: one, reworded"
run --work-branch "$base"
expect accept-amend 0 "1 pending commit with a target"

new_repo accept-fixup-of-fixup
commit a.txt "feat: one"
commit a.txt "fixup! feat: one"
git -C "$repo" commit -q --allow-empty --fixup="$(git -C "$repo" rev-parse HEAD)"
git -C "$repo" log -1 --format=%s | grep -q '^fixup! fixup! feat: one$' || fail accept-fixup-of-fixup "git did not write a stacked prefix"
run --work-branch "$base"
expect accept-fixup-of-fixup 0 "2 pending commits with a target"

new_repo reject-hash
commit a.txt "feat: one"
commit a.txt "feat: two"
git -C "$repo" commit -q --allow-empty -m "fixup! $(git -C "$repo" rev-parse --short=10 HEAD~1)"
run --work-branch "$base"
expect reject-hash 1 "No target in the range"

new_repo accept-amend-then-fixup
commit a.txt "feat: one"
git -C "$repo" commit -q --allow-empty -m "amend! feat: one" -m "feat: one, reworded"
git -C "$repo" commit -q --allow-empty -m "fixup! feat: one"
run --work-branch "$base"
expect accept-amend-then-fixup 0 "3 commits in $base..HEAD, 2 pending commits with a target"

new_repo work-branch-singular
commit a.txt "feat: one"
run --work-branch "$base"
expect work-branch-singular 0 "Commit check passed (work branch): 1 commit in $base..HEAD, 0 pending commits with a target in the range, no merge commits."

# 4. Work branch usage rejects.
new_repo reject-squash
commit a.txt "feat: one"
commit a.txt "squash! feat: one"
run --work-branch "$base"
expect reject-squash 1 "squash! feat: one"

new_repo reject-squash-no-space
commit a.txt "feat: one"
commit a.txt "squash!feat: one"
run --work-branch "$base"
expect reject-squash-no-space 1 "squash!feat: one"

new_repo reject-fixup-squash
commit a.txt "feat: one"
commit a.txt "fixup! squash! feat: one"
run --work-branch "$base"
expect reject-fixup-squash 1 "fixup! squash! feat: one"

new_repo reject-base-target
commit a.txt "feat: one"
commit a.txt "fixup! base commit"
run --work-branch "$base"
expect reject-base-target 1 "No target in the range"

new_repo reject-title-prefix
commit a.txt "feat: one and more"
commit a.txt "fixup! feat: one"
run --work-branch "$base"
expect reject-title-prefix 1 "No target in the range"

new_repo reject-later-target
commit a.txt "fixup! feat: one"
commit a.txt "feat: one"
run --work-branch "$base"
expect reject-later-target 1 "No target in the range"

new_repo reject-no-space
commit a.txt "feat: one"
commit a.txt "fixup!feat: one"
run --work-branch "$base"
expect reject-no-space 1 "No target in the range"

new_repo reject-duplicate-title
commit a.txt "feat: same"
commit b.txt "feat: same"
commit a.txt "fixup! feat: same"
run --work-branch "$base"
expect reject-duplicate-title 1 "Target not unique"
git -C "$repo" reset -q --hard HEAD~1
git -C "$repo" commit -q --allow-empty -m "fixup! $(git -C "$repo" rev-parse --short=10 HEAD~1)"
run --work-branch "$base"
expect reject-duplicate-title-by-hash 1 "No target in the range"

new_repo reject-empty-amend
commit a.txt "feat: one"
git -C "$repo" commit -q --allow-empty -m "amend! feat: one"
run --work-branch "$base"
expect reject-empty-amend 1 "empty body"

new_repo reject-merge
commit a.txt "feat: one"
git -C "$repo" switch -q -c side "$base"
commit b.txt "feat: side"
git -C "$repo" switch -q main
git -C "$repo" merge -q --no-ff -m "merge side" side
run --work-branch "$base"
expect reject-merge 1 "Merge commits"

# 5. The two usages meet: what the work branch usage accepts folds without an editor.
build_accepted fold
run "$base"
expect fold-default-rejects-each-pending 1
pending_lines=$(git -C "$repo" log --format='%H %s' "$base..HEAD" | grep -E '^[0-9a-f]+ (fixup|amend)!' || true)
if [ -z "$pending_lines" ]; then
  fail fold-default-lists-each-pending "no pending commits found in the range"
else
  while IFS= read -r pending_line; do
    if [[ $out != *"$pending_line"* ]]; then
      fail fold-default-lists-each-pending "the default usage does not list '$pending_line'"
    fi
  done <<<"$pending_lines"
fi
run --work-branch "$base"
expect fold-work-branch-accepts 0 "4 pending commits"
tip=$(git -C "$repo" rev-parse HEAD)
rebase_status=0
env -C "$repo" env GIT_SEQUENCE_EDITOR=: GIT_EDITOR=false git rebase -q -i --autosquash "$base" >/dev/null 2>&1 || rebase_status=$?
if [ "$rebase_status" -ne 0 ]; then
  out=$(git -C "$repo" status 2>&1 || true)
  fail fold-rebase "rebase exited $rebase_status"
else
  echo "ok fold-rebase"
fi
run "$base"
expect fold-default-passes 0 "Commit check passed: 4 commits"
if git -C "$repo" diff --quiet "$tip" HEAD; then
  echo "ok fold-same-tree"
else
  out=
  fail fold-same-tree "the folded tree differs from the tree before folding"
fi

# 6. The same range folds on a newer base: the merge segment is replayed onto the next base first.
build_accepted nb
nb_tip=$(git -C "$repo" rev-parse HEAD)
git -C "$repo" switch -q -c nb "$base"
commit nb.txt "main: unrelated"
nb_base=$(git -C "$repo" rev-parse HEAD)
git -C "$repo" switch -q --detach "$nb_tip"
replay_status=0
git -C "$repo" rebase -q --onto "$nb_base" "$base" >/dev/null 2>&1 || replay_status=$?
if [ "$replay_status" -ne 0 ]; then
  out=$(git -C "$repo" status 2>&1 || true)
  fail nb-replay "replay exited $replay_status"
else
  echo "ok nb-replay"
fi
replayed=$(git -C "$repo" rev-parse HEAD)
rebase_status=0
env -C "$repo" env GIT_SEQUENCE_EDITOR=: GIT_EDITOR=false git rebase -q -i --autosquash "$nb_base" >/dev/null 2>&1 || rebase_status=$?
if [ "$rebase_status" -ne 0 ]; then
  out=$(git -C "$repo" status 2>&1 || true)
  fail nb-fold-rebase "rebase exited $rebase_status"
else
  echo "ok nb-fold-rebase"
fi
run "$nb_base"
expect nb-fold-default-passes 0 "Commit check passed: 4 commits"
if git -C "$repo" diff --quiet "$replayed" HEAD; then
  echo "ok nb-fold-same-tree"
else
  out=
  fail nb-fold-same-tree "the folded tree differs from the replayed tree"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures case(s) failed" >&2
  exit 1
fi
echo "All check-commits cases passed."

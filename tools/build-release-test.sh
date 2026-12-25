#!/usr/bin/env bash
# Tests for tools/build-release.sh: pre-compile rejections and stubbed build behavior.
set -euo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)
source_build="$root/tools/build-release.sh"

tmp_base=$root/.workflow/tmp
if ! mkdir -p -- "$tmp_base"; then
  echo "Cannot create $tmp_base" >&2
  exit 1
fi
work=$(mktemp -d "$tmp_base/devflow-build-release-test.XXXXXX") || {
  echo "Cannot create the temporary directory under $tmp_base" >&2
  exit 1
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
export TMPDIR=$work
echo "临时目录：$work"

failures=0
case_output=""
case_status=0

fail() {
  printf '%s\n' "$*" >&2
  failures=$((failures + 1))
}

expect_status() {
  local label=$1 expected=$2
  if [ "$case_status" -ne "$expected" ]; then
    printf '用例 %s 应当以退出码 %d 结束，实际以 %d 结束。\n%s\n' "$label" "$expected" "$case_status" "$case_output" >&2
    failures=$((failures + 1))
  fi
}

expect_output_contains() {
  local label=$1 expected=$2
  if [[ "$case_output" != *"$expected"* ]]; then
    printf '用例 %s 的输出里没有“%s”：\n%s\n' "$label" "$expected" "$case_output" >&2
    failures=$((failures + 1))
  fi
}

run_capture() {
  set +e
  case_output=$("$@" 2>&1)
  case_status=$?
  set -e
}

make_repo() {
  local dir=$1
  mkdir -p -- "$dir/tools" "$dir/skills/devflow-workflow/assets" \
    "$dir/skills/devflow-workflow/scripts" "$dir/skills/devflow-sessions/assets" \
    "$dir/skills/devflow-sessions/scripts" "$dir/cmd/devflow"
  cp -p -- "$source_build" "$dir/tools/build-release.sh"
  printf 'skill\n' > "$dir/skills/devflow-workflow/SKILL.md"
  printf 'rules: []\n' > "$dir/skills/devflow-workflow/rules.yaml"
  printf '{}\n' > "$dir/skills/devflow-workflow/assets/mcp.json"
  printf '#!/bin/sh\nprintf "cr\\n"\n' > "$dir/skills/devflow-workflow/scripts/cr.sh"
  chmod +x -- "$dir/skills/devflow-workflow/scripts/cr.sh"
  printf 'sessions\n' > "$dir/skills/devflow-sessions/SKILL.md"
  for asset in prompt-architect.md prompt-engineer.md prompt-no-peers.md; do
    printf 'prompt\n' > "$dir/skills/devflow-sessions/assets/$asset"
  done
  for script in ds.py watch.py; do
    printf '#!/usr/bin/env python3\n' > "$dir/skills/devflow-sessions/scripts/$script"
    chmod +x -- "$dir/skills/devflow-sessions/scripts/$script"
  done
  printf 'package main\n\nfunc main() {}\n' > "$dir/cmd/devflow/main.go"
  git -C "$dir" init -q
  git -C "$dir" config user.name devflow-test
  git -C "$dir" config user.email devflow-test@example.com
  git -C "$dir" config commit.gpgsign false
  git -C "$dir" add \
    tools/build-release.sh \
    skills/devflow-workflow/SKILL.md \
    skills/devflow-workflow/rules.yaml \
    skills/devflow-workflow/assets/mcp.json \
    skills/devflow-workflow/scripts/cr.sh \
    skills/devflow-sessions/SKILL.md \
    skills/devflow-sessions/assets/prompt-architect.md \
    skills/devflow-sessions/assets/prompt-engineer.md \
    skills/devflow-sessions/assets/prompt-no-peers.md \
    skills/devflow-sessions/scripts/ds.py \
    skills/devflow-sessions/scripts/watch.py \
    cmd/devflow/main.go
  git -C "$dir" commit -q -m 'test fixture'
}

fake_bin="$work/fake-bin"
mkdir -p -- "$fake_bin"
cat > "$fake_bin/go" <<'FAKE_GO'
#!/usr/bin/env bash
printf '反例测试不应调用 go：%s\n' "$*" >&2
exit 99
FAKE_GO
chmod +x -- "$fake_bin/go"

repo="$work/repo"
make_repo "$repo"
target_build="$repo/tools/build-release.sh"

expect_failure() {
  local label=$1 expected_status=$2 expected_text=$3
  shift 3
  run_capture env PATH="$fake_bin:$PATH" "$target_build" "$@"
  if [ "$case_status" -ne "$expected_status" ]; then
    printf '反例 %s 应当以退出码 %d 结束，实际以 %d 结束。\n%s\n' "$label" "$expected_status" "$case_status" "$case_output" >&2
    failures=$((failures + 1))
    return
  fi
  if [ -n "$expected_text" ] && [[ "$case_output" != *"$expected_text"* ]]; then
    printf '反例 %s 的输出里没有“%s”：\n%s\n' "$label" "$expected_text" "$case_output" >&2
    failures=$((failures + 1))
  fi
}

expect_absent() {
  local label=$1 path=$2
  if [ -e "$path" ]; then
    printf '反例 %s 不应建立输出目录：%s\n' "$label" "$path" >&2
    failures=$((failures + 1))
  fi
}

expect_failure "没有参数" 2 "用法"
expect_failure "只有一个参数" 2 "用法" "0.1.0"

three_out="$work/three-args/out"
expect_failure "参数多于两个" 2 "用法" "0.1.0" "$three_out" "$work/extra"
expect_absent "参数多于两个" "$three_out"

empty_version_out="$work/empty-version/out"
expect_failure "空版本" 2 "版本不合法" "" "$empty_version_out"
expect_absent "空版本" "$empty_version_out"

expect_failure "空输出目录" 2 "输出目录不能为空" "0.1.0" ""

invalid_index=0
for bad_version in "v0.1.0" "0.1" "0.1.0-" "0.1.0-rc_1" "0.1.0+build" "1.2.3.4" " 0.1.0" "0.1.0 "; do
  invalid_index=$((invalid_index + 1))
  invalid_out="$work/invalid-version-$invalid_index/out"
  expect_failure "版本 $bad_version" 2 "版本必须匹配" "$bad_version" "$invalid_out"
  expect_absent "版本 $bad_version" "$invalid_out"
done

existing="$work/existing"
mkdir -p -- "$existing/nested"
printf 'keep\n' > "$existing/keep.txt"
printf 'hidden\n' > "$existing/.hidden"
printf 'nested\n' > "$existing/nested/file.txt"
before_copy="$work/existing-before"
cp -a -- "$existing" "$before_copy"
before_list=$(CDPATH='' cd -- "$existing" && find . -print | LC_ALL=C sort)

expect_failure "输出目录已有文件" 1 "已有文件" "0.1.0" "$existing"
expect_failure "候选版本已有文件" 1 "已有文件" "0.1.0-rc.1" "$existing"
expect_failure "开发版本已有文件" 1 "已有文件" "0.0.0-dev.0123456789ab" "$existing"

after_list=$(CDPATH='' cd -- "$existing" && find . -print | LC_ALL=C sort)
if [ "$before_list" != "$after_list" ] || ! diff -r -- "$before_copy" "$existing" >/dev/null; then
  printf '用例 输出目录已有文件 改动了原有文件：%s\n' "$existing" >&2
  failures=$((failures + 1))
fi

file_out="$work/output-is-file"
printf 'original\n' > "$file_out"
expect_failure "输出路径是文件" 1 "不是目录" "0.1.0" "$file_out"
if [ "$(cat "$file_out")" != "original" ]; then
  printf '反例 输出路径是文件 改动了原有文件：%s\n' "$file_out" >&2
  failures=$((failures + 1))
fi

dirty_repo="$work/dirty-repo"
make_repo "$dirty_repo"
printf 'changed\n' >> "$dirty_repo/skills/devflow-workflow/SKILL.md"
target_build="$dirty_repo/tools/build-release.sh"
dirty_out="$work/dirty-out"
expect_failure "工作区有未提交的改动" 1 "未提交的改动" "0.1.0" "$dirty_out"
if [ -d "$dirty_out" ] && [ -n "$(ls -A -- "$dirty_out")" ]; then
  printf '反例 工作区有未提交的改动 不应写出文件：%s\n' "$dirty_out" >&2
  failures=$((failures + 1))
fi

untracked_repo="$work/untracked-repo"
make_repo "$untracked_repo"
printf 'note\n' > "$untracked_repo/note.txt"
target_build="$untracked_repo/tools/build-release.sh"
untracked_out="$work/untracked-out"
expect_failure "工作区有未跟踪文件" 1 "未提交的改动" "0.1.0" "$untracked_out"

fake_ok="$work/fake-go-bin"
mkdir -p -- "$fake_ok"
cat > "$fake_ok/go" <<'FAKE_GO_OK'
#!/usr/bin/env bash
set -euo pipefail
: "${FAKE_GO_LOG:?}"
printf '%s\n' "$*" >> "$FAKE_GO_LOG"

if [ "${1:-}" = "-C" ]; then
  shift 2
fi
cmd=$1
shift

case "$cmd" in
  env)
    case "${1:-}" in
      GOHOSTOS) printf '%s\n' "${FAKE_GO_HOSTOS:-linux}" ;;
      GOHOSTARCH) printf '%s\n' "${FAKE_GO_HOSTARCH:-amd64}" ;;
      GOOS) printf '%s\n' "${GOOS:-linux}" ;;
      GOARCH) printf '%s\n' "${GOARCH:-amd64}" ;;
      *)
        printf 'unexpected go env: %s\n' "${1:-}" >&2
        exit 98
        ;;
    esac
    ;;
  build)
    binary=""
    ldflags=""
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -o)
          binary=$2
          shift 2
          ;;
        -ldflags)
          ldflags=$2
          shift 2
          ;;
        *)
          shift
          ;;
      esac
    done
    version=${ldflags##*version=}
    goos=${GOOS:-}
    goarch=${GOARCH:-}
    if [ -z "$binary" ] || [ -z "$version" ] || [ -z "$goos" ] || [ -z "$goarch" ]; then
      printf 'fake go build 参数不完整。\n' >&2
      exit 97
    fi
    mkdir -p -- "$(dirname -- "$binary")"
    if [ "$goos-$goarch" = "${FAKE_GO_HOSTOS:-linux}-${FAKE_GO_HOSTARCH:-amd64}" ]; then
      cat > "$binary" <<EOF
#!/bin/sh
if [ "\${1:-}" = version ]; then
  printf '%s\n' '$version'
  exit 0
fi
exit 1
EOF
    else
      cat > "$binary" <<'EOF'
#!/bin/sh
printf 'Exec format error\n' >&2
exit 126
EOF
    fi
    chmod +x -- "$binary"
    printf 'GOOS=%s\nGOARCH=%s\n' "$goos" "$goarch" > "$binary.fake-meta"
    ;;
  version)
    if [ "${1:-}" != "-m" ] || [ -z "${2:-}" ]; then
      printf 'unexpected go version: %s\n' "$*" >&2
      exit 96
    fi
    meta=${2}.fake-meta
    if [ ! -f "$meta" ]; then
      printf 'missing fake metadata: %s\n' "$meta" >&2
      exit 96
    fi
    goos=""
    goarch=""
    while IFS='=' read -r key value; do
      case "$key" in
        GOOS) goos=$value ;;
        GOARCH) goarch=$value ;;
      esac
    done < "$meta"
    printf '%s: go1.27.4\n' "$2"
    printf '\tpath github.com/wangzw/devflow/cmd/devflow\n'
    printf '\tmod github.com/wangzw/devflow (devel)\n'
    printf '\tbuild GOOS=%s\n' "$goos"
    printf '\tbuild GOARCH=%s\n' "$goarch"
    ;;
  *)
    printf 'unexpected go command: %s\n' "$cmd" >&2
    exit 95
    ;;
esac
FAKE_GO_OK
chmod +x -- "$fake_ok/go"

check_build_flags() {
  local label=$1 log=$2 total good
  total=$(grep -Fc -- ' build -trimpath ' "$log" || true)
  good=$(grep -Fc -- ' build -trimpath -buildvcs=false ' "$log" || true)
  if [ "$total" -ne 4 ] || [ "$good" -ne 4 ]; then
    printf '用例 %s 的 go build 调用缺少 -buildvcs=false：总调用 %s，带该参数 %s。\n%s\n' "$label" "$total" "$good" "$(cat "$log")" >&2
    failures=$((failures + 1))
  fi
}

stub_repo="$work/stub-repo"
make_repo "$stub_repo"
git -C "$stub_repo" config tar.umask 0002
stub_build="$stub_repo/tools/build-release.sh"
base_log="$work/stub-base.log"
: > "$base_log"
base_out="$work/stub-base-out"

run_capture env PATH="$fake_ok:$PATH" FAKE_GO_LOG="$base_log" GOOS=darwin GOARCH=arm64 \
  "$stub_build" 0.1.0 "$base_out"
expect_status "跨平台环境变量下构建" 0
if [ "$case_status" -eq 0 ]; then
  check_build_flags "跨平台环境变量下构建" "$base_log"
  if ! grep -Fqx -- 'env GOHOSTOS' "$base_log" || ! grep -Fqx -- 'env GOHOSTARCH' "$base_log"; then
    printf '用例 跨平台环境变量下构建 没有用 go env GOHOSTOS/GOHOSTARCH 选择本机程序：\n%s\n' "$(cat "$base_log")" >&2
    failures=$((failures + 1))
  fi
  if grep -Fqx -- 'env GOOS' "$base_log" || grep -Fqx -- 'env GOARCH' "$base_log"; then
    printf '用例 跨平台环境变量下构建 仍在用 go env GOOS/GOARCH：\n%s\n' "$(cat "$base_log")" >&2
    failures=$((failures + 1))
  fi
  if [ "$("$base_out/devflow-0.1.0-linux-amd64" version)" != "0.1.0" ]; then
    printf '用例 跨平台环境变量下构建 的自查没有运行 linux-amd64 程序。\n' >&2
    failures=$((failures + 1))
  fi
fi

inside_repo="$work/stub-repo-inside"
git clone -q "$stub_repo" "$inside_repo"
git -C "$inside_repo" config tar.umask 0022
git -C "$inside_repo" tag v0.1.0
inside_build="$inside_repo/tools/build-release.sh"
inside_log="$work/stub-inside.log"
: > "$inside_log"
inside_out="$inside_repo/dist"

run_capture env PATH="$fake_ok:$PATH" FAKE_GO_LOG="$inside_log" GOOS=darwin GOARCH=arm64 \
  "$inside_build" 0.1.0 "$inside_out"
expect_status "输出在仓库内且有本地标签" 0
if [ "$case_status" -eq 0 ]; then
  check_build_flags "输出在仓库内且有本地标签" "$inside_log"
  if ! cmp -s -- "$base_out/checksums.txt" "$inside_out/checksums.txt"; then
    printf '用例 输出在仓库内且有本地标签 的 checksums.txt 与基准不同：\n%s\n%s\n' \
      "$(cat "$base_out/checksums.txt")" "$(cat "$inside_out/checksums.txt")" >&2
    failures=$((failures + 1))
  fi
  skill_listing=$(tar -tvzf "$inside_out/devflow-workflow-0.1.0.tar.gz")
  if ! printf '%s\n' "$skill_listing" | grep -Fq -- '-rw-rw-r--'; then
    printf '用例 输出在仓库内且有本地标签 的 skill 包权限受 tar.umask 影响：\n%s\n' "$skill_listing" >&2
    failures=$((failures + 1))
  fi
  if ! printf '%s\n' "$skill_listing" | grep -Fq -- '-rwxrwxr-x'; then
    printf '用例 输出在仓库内且有本地标签 的可执行权限受 tar.umask 影响：\n%s\n' "$skill_listing" >&2
    failures=$((failures + 1))
  fi
  if [ ! -f "$inside_out/devflow-sessions-0.1.0.tar.gz" ]; then
    printf 'case inside-repo-with-local-tag: the devflow-sessions archive was not produced.\n' >&2
    failures=$((failures + 1))
  else
    sessions_listing=$(tar -tvzf "$inside_out/devflow-sessions-0.1.0.tar.gz")
    if ! printf '%s\n' "$sessions_listing" | grep -Fq -- '-rw-rw-r--'; then
      printf 'case inside-repo-with-local-tag: devflow-sessions archive permissions are affected by tar.umask:\n%s\n' "$sessions_listing" >&2
      failures=$((failures + 1))
    fi
    if ! printf '%s\n' "$sessions_listing" | grep -Fq -- '-rwxrwxr-x'; then
      printf 'case inside-repo-with-local-tag: devflow-sessions executable permissions are affected by tar.umask:\n%s\n' "$sessions_listing" >&2
      failures=$((failures + 1))
    fi
  fi
  if [ "$(wc -l < "$inside_out/checksums.txt")" -ne 6 ] ||
    ! grep -Fq -- 'devflow-sessions-0.1.0.tar.gz' "$inside_out/checksums.txt"; then
    printf 'case inside-repo-with-local-tag: checksums.txt must have six lines including the devflow-sessions archive:\n%s\n' "$(cat "$inside_out/checksums.txt")" >&2
    failures=$((failures + 1))
  fi
fi

nonexec_repo="$work/nonexec-repo"
make_repo "$nonexec_repo"
chmod -x -- "$nonexec_repo/skills/devflow-sessions/scripts/ds.py"
git -C "$nonexec_repo" add --chmod=-x skills/devflow-sessions/scripts/ds.py
git -C "$nonexec_repo" commit -q -m 'drop the executable bit'
nonexec_log="$work/stub-nonexec.log"
: > "$nonexec_log"
run_capture env PATH="$fake_ok:$PATH" FAKE_GO_LOG="$nonexec_log" \
  "$nonexec_repo/tools/build-release.sh" 0.1.0 "$work/nonexec-out"
expect_status "devflow-sessions ds.py not executable" 1
expect_output_contains "devflow-sessions ds.py not executable" "devflow-sessions/scripts/ds.py is missing or not executable"

nosessions_repo="$work/nosessions-repo"
make_repo "$nosessions_repo"
git -C "$nosessions_repo" rm -q -r skills/devflow-sessions
git -C "$nosessions_repo" commit -q -m 'drop devflow-sessions'
nosessions_log="$work/stub-nosessions.log"
: > "$nosessions_log"
run_capture env PATH="$fake_ok:$PATH" FAKE_GO_LOG="$nosessions_log" \
  "$nosessions_repo/tools/build-release.sh" 0.1.0 "$work/nosessions-out"
expect_status "no devflow-sessions in the repository" 1
expect_output_contains "no devflow-sessions in the repository" "Cannot package skills/devflow-sessions"

if [ "$failures" -ne 0 ]; then
  printf '构建脚本测试失败：%d 个用例没有通过。\n' "$failures" >&2
  exit 1
fi

printf '构建脚本测试通过。\n'

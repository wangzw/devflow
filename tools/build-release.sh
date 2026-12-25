#!/usr/bin/env bash
# Build release binaries and the devflow-workflow and devflow-sessions skill archives for a version.
# Usage: tools/build-release.sh <version> <output-dir>
# Temporary files live in a directory under .workflow/tmp/ of the checkout containing this
# script, whatever TMPDIR is; it is removed on every exit.
set -euo pipefail

usage='用法：tools/build-release.sh <版本> <输出目录>'
version_pattern='^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

if [ "$#" -ne 2 ]; then
  printf '%s\n' "$usage" >&2
  printf '版本必须匹配 %s，不带开头的 v。\n' "$version_pattern" >&2
  exit 2
fi

version=$1
out=$2

if ! [[ "$version" =~ $version_pattern ]]; then
  printf '版本不合法：%s\n' "$version" >&2
  printf '版本必须匹配 %s，不带开头的 v，例如 0.1.0 或 0.1.0-rc.1。\n' "$version_pattern" >&2
  exit 2
fi

if [ -z "$out" ]; then
  printf '输出目录不能为空。\n%s\n' "$usage" >&2
  exit 2
fi

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)

if [ -e "$out" ]; then
  if [ ! -d "$out" ]; then
    printf '输出路径不是目录：%s\n' "$out" >&2
    exit 1
  fi
  existing=$(ls -A -- "$out") || {
    printf '无法读取输出目录：%s\n' "$out" >&2
    exit 1
  }
  if [ -n "$existing" ]; then
    printf '输出目录里已有文件，不覆盖也不删除：%s\n' "$out" >&2
    exit 1
  fi
else
  if ! mkdir -p -- "$out"; then
    printf '无法建立输出目录：%s\n' "$out" >&2
    exit 1
  fi
fi

out_dir=$(CDPATH='' cd -- "$out" && pwd -P)

if ! worktree_status=$(git -C "$root" status --porcelain); then
  printf '无法检查工作区状态。\n' >&2
  exit 1
fi
if [ -n "$worktree_status" ]; then
  printf '工作区有未提交的改动，程序和 skill 将不是同一份源码：\n%s\n' "$worktree_status" >&2
  exit 1
fi

tmp_base=$root/.workflow/tmp
if ! mkdir -p -- "$tmp_base"; then
  printf 'Cannot create %s\n' "$tmp_base" >&2
  exit 1
fi
check_dir=$(mktemp -d "$tmp_base/devflow-build-check.XXXXXX") || {
  printf 'Cannot create the temporary directory under %s\n' "$tmp_base" >&2
  exit 1
}

cleanup() {
  local status=$?
  if [ -z "$check_dir" ] || [[ $check_dir != "$tmp_base"/?* || $check_dir == */../* ]]; then
    printf "Not removing the temporary directory '%s': it is not under %s/\n" "$check_dir" "$tmp_base" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$check_dir"; then
    printf "Cannot remove the temporary directory '%s'\n" "$check_dir" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
export TMPDIR=$check_dir GOTMPDIR=$check_dir

platforms=(
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
)

for platform in "${platforms[@]}"; do
  goos=${platform%% *}
  goarch=${platform#* }
  binary="$out_dir/devflow-$version-$goos-$goarch"
  if ! CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go -C "$root" build -trimpath -buildvcs=false \
    -ldflags "-s -w -X github.com/wangzw/devflow/internal/host.version=$version" \
    -o "$binary" ./cmd/devflow; then
    printf '构建失败：%s-%s\n' "$goos" "$goarch" >&2
    exit 1
  fi
done

skill_archive="$out_dir/devflow-workflow-$version.tar.gz"
commit=$(git -C "$root" rev-parse --verify HEAD) || {
  printf '无法取得当前提交。\n' >&2
  exit 1
}
if ! git -C "$root/skills/devflow-workflow" -c tar.umask=0002 archive --format=tar --prefix=devflow-workflow/ "$commit" | gzip -n > "$skill_archive"; then
  printf '打包 skill 失败。\n' >&2
  exit 1
fi

sessions_archive="$out_dir/devflow-sessions-$version.tar.gz"
if ! git -C "$root/skills/devflow-sessions" -c tar.umask=0002 archive --format=tar --prefix=devflow-sessions/ "$commit" | gzip -n > "$sessions_archive"; then
  printf 'Cannot package skills/devflow-sessions\n' >&2
  exit 1
fi

host_goos=$(go env GOHOSTOS) || {
  printf '无法读取 GOHOSTOS。\n' >&2
  exit 1
}
host_goarch=$(go env GOHOSTARCH) || {
  printf '无法读取 GOHOSTARCH。\n' >&2
  exit 1
}
host_binary="$out_dir/devflow-$version-$host_goos-$host_goarch"
if [ ! -f "$host_binary" ]; then
  printf '自查失败：找不到本机平台 %s-%s 的程序：%s\n' "$host_goos" "$host_goarch" "$host_binary" >&2
  exit 1
fi
if ! "$host_binary" version > "$check_dir/version.out" 2> "$check_dir/version.err"; then
  printf '自查失败：无法运行本机程序 version：%s\n' "$host_binary" >&2
  cat "$check_dir/version.err" >&2
  exit 1
fi
printf '%s\n' "$version" > "$check_dir/version.expected"
if ! cmp -s "$check_dir/version.out" "$check_dir/version.expected"; then
  actual=$(cat "$check_dir/version.out")
  printf '自查失败：本机程序 version 输出为“%s”，期望“%s”。\n' "$actual" "$version" >&2
  exit 1
fi

for platform in "${platforms[@]}"; do
  goos=${platform%% *}
  goarch=${platform#* }
  binary="$out_dir/devflow-$version-$goos-$goarch"
  if [ ! -f "$binary" ]; then
    printf '自查失败：缺少构建产物：%s\n' "$binary" >&2
    exit 1
  fi
  if ! info=$(go version -m "$binary" 2>&1); then
    printf '自查失败：无法读取构建信息：%s\n%s\n' "$binary" "$info" >&2
    exit 1
  fi
  actual_goos=$(printf '%s\n' "$info" | awk '$1 == "build" && index($2, "GOOS=") == 1 { print substr($2, 6); exit }')
  actual_goarch=$(printf '%s\n' "$info" | awk '$1 == "build" && index($2, "GOARCH=") == 1 { print substr($2, 8); exit }')
  if [ "$actual_goos" != "$goos" ] || [ "$actual_goarch" != "$goarch" ]; then
    printf '自查失败：%s 的 GOOS/GOARCH 为 %s/%s，期望 %s/%s。\n' "$binary" "$actual_goos" "$actual_goarch" "$goos" "$goarch" >&2
    exit 1
  fi
done

if ! listing=$(tar -tzf "$skill_archive"); then
  printf '自查失败：无法列出 skill 包：%s\n' "$skill_archive" >&2
  exit 1
fi
while IFS= read -r entry; do
  if [ -z "$entry" ]; then
    continue
  fi
  case "$entry" in
    devflow-workflow|devflow-workflow/*) ;;
    *)
      printf '自查失败：skill 包的顶层目录不是 devflow-workflow：%s\n' "$entry" >&2
      exit 1
      ;;
  esac
done <<EOF_LIST
$listing
EOF_LIST

extract_dir="$check_dir/skill"
mkdir -p -- "$extract_dir"
if ! tar -xzf "$skill_archive" -C "$extract_dir"; then
  printf '自查失败：无法解开 skill 包：%s\n' "$skill_archive" >&2
  exit 1
fi
skill_root="$extract_dir/devflow-workflow"
for required in SKILL.md rules.yaml assets/mcp.json; do
  if [ ! -f "$skill_root/$required" ]; then
    printf '自查失败：skill 包缺少 devflow-workflow/%s。\n' "$required" >&2
    exit 1
  fi
done
if [ ! -f "$skill_root/scripts/cr.sh" ] || [ ! -x "$skill_root/scripts/cr.sh" ]; then
  printf '自查失败：skill 包里的 devflow-workflow/scripts/cr.sh 不存在或不可执行。\n' >&2
  exit 1
fi

if ! sessions_listing=$(tar -tzf "$sessions_archive"); then
  printf 'Self-check failed: cannot list %s\n' "$sessions_archive" >&2
  exit 1
fi
while IFS= read -r entry; do
  if [ -z "$entry" ]; then
    continue
  fi
  case "$entry" in
    devflow-sessions|devflow-sessions/*) ;;
    *)
      printf 'Self-check failed: the devflow-sessions archive has an entry outside devflow-sessions/: %s\n' "$entry" >&2
      exit 1
      ;;
  esac
done <<EOF_SESSIONS_LIST
$sessions_listing
EOF_SESSIONS_LIST

sessions_extract_dir="$check_dir/sessions"
mkdir -p -- "$sessions_extract_dir"
if ! tar -xzf "$sessions_archive" -C "$sessions_extract_dir"; then
  printf 'Self-check failed: cannot extract %s\n' "$sessions_archive" >&2
  exit 1
fi
sessions_root="$sessions_extract_dir/devflow-sessions"
for required in SKILL.md assets/prompt-architect.md assets/prompt-engineer.md assets/prompt-no-peers.md; do
  if [ ! -f "$sessions_root/$required" ]; then
    printf 'Self-check failed: the devflow-sessions archive lacks devflow-sessions/%s\n' "$required" >&2
    exit 1
  fi
done
for script in ds.py watch.py; do
  if [ ! -f "$sessions_root/scripts/$script" ] || [ ! -x "$sessions_root/scripts/$script" ]; then
    printf 'Self-check failed: devflow-sessions/scripts/%s is missing or not executable\n' "$script" >&2
    exit 1
  fi
done

hash_files() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    printf '找不到 sha256sum 或 shasum。\n' >&2
    return 1
  fi
}

if ! (
  cd -- "$out_dir" || exit 1
  hash_files \
    "devflow-$version-linux-amd64" \
    "devflow-$version-linux-arm64" \
    "devflow-$version-darwin-amd64" \
    "devflow-$version-darwin-arm64" \
    "devflow-workflow-$version.tar.gz" \
    "devflow-sessions-$version.tar.gz"
) > "$out_dir/checksums.txt"; then
  printf '生成校验和失败。\n' >&2
  exit 1
fi

printf '已构建 %s 的发布文件，位于 %s\n' "$version" "$out_dir"

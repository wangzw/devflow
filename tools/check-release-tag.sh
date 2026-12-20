#!/usr/bin/env bash
# Check a release tag before building: format, origin/main ancestry, release notes, and a successful check run.
# Usage: tools/check-release-tag.sh <tag>
set -euo pipefail

usage='用法：tools/check-release-tag.sh <标签>'
version_pattern='^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

if [ "$#" -ne 1 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

tag=$1

case "$tag" in
  v*) ;;
  *)
    printf '标签名必须以 v 开头：%s\n' "$tag" >&2
    exit 1
    ;;
esac

version=${tag#v}
if ! [[ "$version" =~ $version_pattern ]]; then
  printf '标签名必须是 v 加上符合要求的版本号：%s\n' "$tag" >&2
  exit 1
fi

commit=$(git rev-parse --verify HEAD) || {
  printf '无法取得当前提交。\n' >&2
  exit 1
}

if ! git merge-base --is-ancestor "$commit" origin/main; then
  printf '标签所在的提交不在 origin/main 上：%s（%s）\n' "$tag" "$commit" >&2
  exit 1
fi

notes_path="docs/releases/$tag.md"
if ! notes_entry=$(git ls-tree "$commit" -- "$notes_path" 2>/dev/null); then
  printf '无法读取提交 %s 中的发布说明路径：%s\n' "$commit" "$notes_path" >&2
  exit 1
fi

if [ -z "$notes_entry" ]; then
  printf '提交 %s 中没有发布说明文件：%s\n' "$commit" "$notes_path" >&2
  exit 1
fi

read -r notes_mode notes_type notes_object _ <<EOF_NOTES_ENTRY
$notes_entry
EOF_NOTES_ENTRY

if [ "$notes_type" != blob ] || [ "$notes_mode" = 120000 ]; then
  printf '发布说明路径不是普通文件：%s（%s，模式 %s）\n' "$notes_path" "$commit" "$notes_mode" >&2
  exit 1
fi

if ! notes_content=$(git cat-file -p "$notes_object" 2>/dev/null); then
  printf '无法读取发布说明：%s（%s）\n' "$notes_path" "$commit" >&2
  exit 1
fi

if [[ "$notes_content" != *[![:space:]]* ]]; then
  printf '发布说明必须包含非空白字符：%s（%s）\n' "$notes_path" "$commit" >&2
  exit 1
fi

if [ -z "${GH_REPO:-}" ]; then
  printf '未设置 GH_REPO。\n' >&2
  exit 1
fi

if ! check_count=$(gh api "repos/$GH_REPO/commits/$commit/check-runs?check_name=check" \
  --jq '[.check_runs[] | select(.name == "check" and .conclusion == "success")] | length'); then
  printf '无法查询提交 %s 的检查记录。\n' "$commit" >&2
  exit 1
fi

case "$check_count" in
  ''|*[!0-9]*)
    printf '检查记录查询结果无法解析：%s\n' "$check_count" >&2
    exit 1
    ;;
esac

if [ "$check_count" -eq 0 ]; then
  printf '提交 %s 没有名为 check、结论为 success 的检查记录，标签要打在通过了检查的提交上：%s\n' "$commit" "$tag" >&2
  exit 1
fi

printf '%s\n' "$version"

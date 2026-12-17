#!/usr/bin/env bash
# 检查 <基准>..HEAD 中是否有待整理提交（fixup!/squash!/amend!）或合并提交。
# 用法：tools/check-commits.sh <基准>
set -euo pipefail

usage="用法：tools/check-commits.sh <基准>"

if [[ $# -ne 1 ]]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

base=$1

if ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
  printf '基准不是有效的提交：%s\n%s\n' "$base" "$usage" >&2
  exit 2
fi

if ! git rev-parse --verify --quiet "HEAD^{commit}" >/dev/null; then
  printf '当前仓库没有 HEAD 提交。\n' >&2
  exit 2
fi

if ! shallow=$(git rev-parse --is-shallow-repository); then
  printf '无法判断仓库是否为浅克隆，git 命令失败。\n' >&2
  exit 1
fi

case $shallow in
  false) ;;
  true)
    printf '当前仓库是浅克隆，提交历史不完整，无法可靠检查 %s..HEAD。\n' "$base" >&2
    exit 1
    ;;
  *)
    printf '无法判断仓库是否为浅克隆：git 返回 %s。\n' "$shallow" >&2
    exit 1
    ;;
esac

range="${base}..HEAD"

if ! count=$(git rev-list --count "$range"); then
  printf 'git rev-list 失败，无法统计 %s 的提交数。\n' "$range" >&2
  exit 1
fi

if ! log_output=$(git --no-pager log --reverse --format='%H%x09%P%x09%s' "$range"); then
  printf 'git log 失败，无法检查 %s 的提交。\n' "$range" >&2
  exit 1
fi

pending=()
merges=()

while IFS= read -r line; do
  if [[ -z $line ]]; then
    continue
  fi
  hash=${line%%$'\t'*}
  rest=${line#*$'\t'}
  parents=${rest%%$'\t'*}
  subject=${rest#*$'\t'}

  case $subject in
    fixup!*|squash!*|amend!*)
      pending+=("${hash} ${subject}")
      ;;
  esac

  parent_count=0
  if [[ -n $parents ]]; then
    read -r -a parent_list <<<"$parents"
    parent_count=${#parent_list[@]}
  fi
  if (( parent_count > 1 )); then
    merges+=("${hash} ${subject}")
  fi
done <<<"$log_output"

if (( ${#pending[@]} == 0 && ${#merges[@]} == 0 )); then
  printf '提交检查通过：%s..HEAD 共 %d 个提交，没有待整理提交或合并提交。\n' "$base" "$count"
  exit 0
fi

printf '提交检查失败：%s..HEAD 中有 %d 个问题\n' "$base" "$(( ${#pending[@]} + ${#merges[@]} ))" >&2

if (( ${#pending[@]} > 0 )); then
  printf '待整理的提交（标题以 fixup!/squash!/amend! 开头）：\n' >&2
  for item in "${pending[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
fi

if (( ${#merges[@]} > 0 )); then
  printf '合并提交：\n' >&2
  for item in "${merges[@]}"; do
    printf '  - %s\n' "$item" >&2
  done
fi

exit 1

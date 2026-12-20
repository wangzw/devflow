#!/usr/bin/env bash
# Publish or repair a GitHub release for a tag from files built for a specific commit.
# Usage: tools/publish-release.sh <tag> <dist-dir> <build-commit>
set -euo pipefail

usage='用法：tools/publish-release.sh <标签> <输出目录> <构建提交>'
version_pattern='^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

fail() {
  printf '%s\n' "$*" >&2
  exit 1
}

if [ "$#" -ne 3 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

tag=$1
dist_dir=$2
build_commit=$3

if [ -z "$tag" ] || [ -z "$dist_dir" ] || [ -z "$build_commit" ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

if [ -z "${GH_REPO:-}" ]; then
  fail '未设置 GH_REPO。'
fi

if [ ! -d "$dist_dir" ]; then
  fail "发布文件目录不存在：$dist_dir"
fi

files=("$dist_dir"/*)
if [ ! -e "${files[0]}" ]; then
  fail "发布文件目录里没有文件：$dist_dir"
fi

run_attempt=${GITHUB_RUN_ATTEMPT:-1}
case "$run_attempt" in
  ''|*[!0-9]*)
    fail "GITHUB_RUN_ATTEMPT 不是正整数：$run_attempt"
    ;;
esac

case "$tag" in
  v*) ;;
  *)
    fail "标签名必须以 v 开头：$tag"
    ;;
esac

case "$tag" in
  */*|*\\*|*..*)
    fail "标签名不能包含路径分隔符或 ..：$tag"
    ;;
esac

if ! [[ "${tag#v}" =~ $version_pattern ]]; then
  fail "标签名必须是 v 加上符合要求的版本号：$tag"
fi

notes_file="docs/releases/$tag.md"
if [ -L "$notes_file" ] || [ ! -f "$notes_file" ]; then
  fail "发布说明不存在或不是普通文件：$notes_file"
fi
if [ ! -r "$notes_file" ]; then
  fail "发布说明无法读取：$notes_file"
fi
if ! grep -q '[^[:space:]]' "$notes_file"; then
  fail "发布说明为空或只有空白：$notes_file"
fi

if ! tag_ref=$(gh api "repos/$GH_REPO/git/ref/tags/$tag" \
  --jq '.object.type + " " + .object.sha'); then
  fail "无法读取远端标签：$tag"
fi
IFS=' ' read -r object_type object_sha _ <<EOF_TAG_REF
$tag_ref
EOF_TAG_REF

depth=0
while [ "$object_type" != commit ]; do
  if [ "$object_type" != tag ]; then
    fail "远端标签 $tag 指向无法识别的对象类型：$object_type"
  fi
  depth=$((depth + 1))
  if [ "$depth" -gt 5 ]; then
    fail "远端标签 $tag 的解引用层数过多。"
  fi
  if ! tag_object=$(gh api "repos/$GH_REPO/git/tags/$object_sha" \
    --jq '.object.type + " " + .object.sha'); then
    fail "无法读取远端标签对象：$tag（$object_sha）"
  fi
  IFS=' ' read -r object_type object_sha _ <<EOF_TAG_OBJECT
$tag_object
EOF_TAG_OBJECT
done

if [ "$object_sha" != "$build_commit" ]; then
  fail "远端标签 $tag 指向提交 $object_sha，与构建的提交 $build_commit 不同，不发布。"
fi

if release_view=$(gh release view "$tag" --json isDraft,assets 2>&1); then
  release_exists=true
else
  case "$release_view" in
    *"not found"*|*"Not Found"*) release_exists=false ;;
    *) fail "无法查询发布 $tag：$release_view" ;;
  esac
fi

prerelease=false
case "${tag#v}" in
  *-*) prerelease=true ;;
esac

if [ "$release_exists" = true ]; then
  is_draft=$(gh release view "$tag" --json isDraft --jq '.isDraft') ||
    fail "无法读取发布 $tag 的草稿状态。"
  case "$is_draft" in
    true|false) ;;
    *) fail "发布 $tag 的草稿状态无法识别：$is_draft" ;;
  esac
  asset_names=$(gh release view "$tag" --json assets --jq '.assets[].name') ||
    fail "无法读取发布 $tag 的文件列表。"

  if [ "$is_draft" != true ] && [ -n "$asset_names" ] && [ "$run_attempt" -le 1 ]; then
    fail "发布 $tag 已经公开并且已有文件，只有重新运行（GITHUB_RUN_ATTEMPT 大于 1）才允许覆盖，当前为 $run_attempt。"
  fi

  gh release upload "$tag" "${files[@]}" --clobber

  edit_args=(--notes-file "$notes_file")
  if [ "$is_draft" = true ]; then
    edit_args+=(--draft=false)
  fi
  if [ "$prerelease" = true ]; then
    edit_args+=(--prerelease)
  fi
  gh release edit "$tag" "${edit_args[@]}"
else
  create_args=(--title "$tag" --verify-tag --notes-file "$notes_file")
  if [ "$prerelease" = true ]; then
    create_args+=(--prerelease)
  fi
  gh release create "$tag" "${files[@]}" "${create_args[@]}"
fi

final_draft=$(gh release view "$tag" --json isDraft --jq '.isDraft') ||
  fail "无法核对发布 $tag 的草稿状态。"
if [ "$final_draft" != false ]; then
  fail "发布校验失败：发布 $tag 仍是草稿。"
fi

final_assets=$(gh release view "$tag" --json assets --jq '.assets[].name') ||
  fail "无法核对发布 $tag 的文件列表。"
for file in "${files[@]}"; do
  name=${file##*/}
  if ! printf '%s\n' "$final_assets" | grep -Fxq -- "$name"; then
    fail "发布校验失败：发布 $tag 缺少文件 $name。"
  fi
done

printf '已发布 %s。\n' "$tag"

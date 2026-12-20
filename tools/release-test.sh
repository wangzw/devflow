#!/usr/bin/env bash
# Tests for tools/check-release-tag.sh, tools/publish-release.sh and the release workflow.
set -euo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(CDPATH='' cd -- "$script_dir/.." && pwd -P)
check_tag="$root/tools/check-release-tag.sh"
publish="$root/tools/publish-release.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/devflow-release-test.XXXXXX")
echo "临时目录：$work"

failures=0
case_output=""
case_stdout=""
case_stderr=""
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

expect_output_lacks() {
  local label=$1 unexpected=$2
  if [[ "$case_output" == *"$unexpected"* ]]; then
    printf '用例 %s 的输出里不应出现“%s”：\n%s\n' "$label" "$unexpected" "$case_output" >&2
    failures=$((failures + 1))
  fi
}

expect_stdout_empty() {
  local label=$1
  if [ -n "$case_stdout" ]; then
    printf '用例 %s 的标准输出应当为空：\n%s\n' "$label" "$case_stdout" >&2
    failures=$((failures + 1))
  fi
}

expect_stdout_equals() {
  local label=$1 expected=$2
  if [ "$case_stdout" != "$expected" ]; then
    printf '用例 %s 的标准输出为“%s”，期望“%s”。\n' "$label" "$case_stdout" "$expected" >&2
    failures=$((failures + 1))
  fi
}

expect_stderr_contains() {
  local label=$1 expected=$2
  if [[ "$case_stderr" != *"$expected"* ]]; then
    printf '用例 %s 的标准错误里没有“%s”：\n%s\n' "$label" "$expected" "$case_stderr" >&2
    failures=$((failures + 1))
  fi
}

expect_stderr_empty() {
  local label=$1
  if [ -n "$case_stderr" ]; then
    printf '用例 %s 的标准错误应当为空：\n%s\n' "$label" "$case_stderr" >&2
    failures=$((failures + 1))
  fi
}

run_capture() {
  set +e
  case_output=$("$@" 2>&1)
  case_status=$?
  set -e
}

run_capture_in() {
  local dir=$1
  shift
  set +e
  case_output=$(CDPATH='' cd -- "$dir" && "$@" 2>&1)
  case_status=$?
  set -e
}

split_index=0

run_capture_split_in() {
  local dir=$1
  shift
  split_index=$((split_index + 1))
  local err_file="$work/case-stderr-$split_index"
  set +e
  case_stdout=$(CDPATH='' cd -- "$dir" && "$@" 2>"$err_file")
  case_status=$?
  set -e
  case_stderr=$(cat -- "$err_file")
  case_output="$case_stdout$case_stderr"
}

gh_bin="$work/gh-bin"
mkdir -p -- "$gh_bin"
cat > "$gh_bin/gh" <<'FAKE_GH'
#!/usr/bin/env bash
set -e
: "${FAKE_GH_STATE_DIR:?}"
: "${FAKE_GH_LOG:?}"
printf '%s\n' "$*" >> "$FAKE_GH_LOG"

for arg in "$@"; do
  if [ "$arg" = "--generate-notes" ]; then
    printf 'unexpected option: --generate-notes\n' >&2
    exit 93
  fi
done

if [ "${1:-}" = api ]; then
  endpoint=${2:-}
  case "$endpoint" in
    */git/ref/tags/*)
      if [ "${FAKE_GH_TAG_TYPE:-commit}" = tag ]; then
        printf 'tag %s\n' "${FAKE_GH_TAG_OBJECT_SHA:?}"
      else
        printf 'commit %s\n' "${FAKE_GH_TAG_SHA:?}"
      fi
      ;;
    */git/tags/*)
      printf 'commit %s\n' "${FAKE_GH_TAG_SHA:?}"
      ;;
    */check-runs*)
      if [ "${FAKE_GH_API_STATUS:-0}" -ne 0 ]; then
        printf 'api failed\n' >&2
        exit "$FAKE_GH_API_STATUS"
      fi
      printf '%s\n' "${FAKE_GH_CHECK_RESULT:-1}"
      ;;
    *)
      printf 'unexpected api endpoint: %s\n' "$endpoint" >&2
      exit 97
      ;;
  esac
  exit 0
fi

if [ "${1:-}" = release ]; then
  sub=${2:-}
  shift 2
  tag=${1:-}
  case "$sub" in
    view)
      shift
      if [ "$(cat "$FAKE_GH_STATE_DIR/exists")" != 1 ]; then
        printf 'release %s not found\n' "$tag" >&2
        exit 1
      fi
      json=""
      jq=""
      while [ "$#" -gt 0 ]; do
        case "$1" in
          --json)
            json=$2
            shift 2
            ;;
          --jq)
            jq=$2
            shift 2
            ;;
          *)
            shift
            ;;
        esac
      done
      case "$json|$jq" in
        "isDraft|.isDraft") cat "$FAKE_GH_STATE_DIR/draft" ;;
        "assets|.assets[].name") cat "$FAKE_GH_STATE_DIR/assets" ;;
        "isDraft,assets|") printf '{}\n' ;;
        *)
          printf 'unexpected release view: %s %s\n' "$json" "$jq" >&2
          exit 96
          ;;
      esac
      ;;
    create)
      shift
      prerelease=false
      assets_new=()
      : > "$FAKE_GH_STATE_DIR/notes"
      while [ "$#" -gt 0 ]; do
        arg=$1
        shift
        case "$arg" in
          --title)
            if [ "$#" -eq 0 ]; then
              printf 'missing value for --title\n' >&2
              exit 92
            fi
            shift
            ;;
          --notes-file)
            if [ "$#" -eq 0 ]; then
              printf 'missing value for --notes-file\n' >&2
              exit 92
            fi
            cp -- "$1" "$FAKE_GH_STATE_DIR/notes"
            shift
            ;;
          --prerelease) prerelease=true ;;
          --verify-tag) ;;
          --*) ;;
          *) assets_new+=("$(basename -- "$arg")") ;;
        esac
      done
      printf '1\n' > "$FAKE_GH_STATE_DIR/exists"
      printf 'false\n' > "$FAKE_GH_STATE_DIR/draft"
      printf '%s\n' "$prerelease" > "$FAKE_GH_STATE_DIR/prerelease"
      : > "$FAKE_GH_STATE_DIR/assets"
      for name in "${assets_new[@]}"; do
        printf '%s\n' "$name" >> "$FAKE_GH_STATE_DIR/assets"
      done
      sort -u -o "$FAKE_GH_STATE_DIR/assets" "$FAKE_GH_STATE_DIR/assets"
      ;;
    upload)
      shift
      if [ "$(cat "$FAKE_GH_STATE_DIR/exists")" != 1 ]; then
        printf 'release %s not found\n' "$tag" >&2
        exit 1
      fi
      for arg in "$@"; do
        case "$arg" in
          --*) ;;
          *)
            name=$(basename -- "$arg")
            if [ "${FAKE_GH_DROP_ASSET:-}" != "$name" ]; then
              printf '%s\n' "$name" >> "$FAKE_GH_STATE_DIR/assets"
            fi
            ;;
        esac
      done
      sort -u -o "$FAKE_GH_STATE_DIR/assets" "$FAKE_GH_STATE_DIR/assets"
      ;;
    edit)
      shift
      : > "$FAKE_GH_STATE_DIR/notes"
      while [ "$#" -gt 0 ]; do
        arg=$1
        shift
        case "$arg" in
          --notes-file)
            if [ "$#" -eq 0 ]; then
              printf 'missing value for --notes-file\n' >&2
              exit 92
            fi
            cp -- "$1" "$FAKE_GH_STATE_DIR/notes"
            shift
            ;;
          --draft=false)
            if [ "${FAKE_GH_IGNORE_EDIT_DRAFT:-0}" != 1 ]; then
              printf 'false\n' > "$FAKE_GH_STATE_DIR/draft"
            fi
            ;;
          --prerelease) printf 'true\n' > "$FAKE_GH_STATE_DIR/prerelease" ;;
          --*) ;;
        esac
      done
      ;;
    *)
      printf 'unexpected release command: %s\n' "$sub" >&2
      exit 95
      ;;
  esac
  exit 0
fi

printf 'unexpected gh command: %s\n' "$*" >&2
exit 94
FAKE_GH
chmod +x -- "$gh_bin/gh"

make_dist() {
  local dir=$1 version=$2 platform
  mkdir -p -- "$dir"
  for platform in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    printf 'binary-%s\n' "$platform" > "$dir/devflow-$version-$platform"
  done
  printf 'skill\n' > "$dir/devflow-workflow-$version.tar.gz"
  printf 'checksums\n' > "$dir/checksums.txt"
}

dist_010="$work/dist-0.1.0"
dist_rc="$work/dist-0.2.0-rc.1"
make_dist "$dist_010" 0.1.0
make_dist "$dist_rc" 0.2.0-rc.1

commit_a=0123456789abcdef0123456789abcdef01234567
commit_b=fedcba9876543210fedcba9876543210fedcba98
tag_object=1111111111111111111111111111111111111111

release_repo="$work/release-repo"
mkdir -p -- "$release_repo/docs/releases"
cat > "$release_repo/docs/releases/v0.1.0.md" <<'NOTES_010'
# devflow 0.1.0

发布说明第一行：“中文双引号”与 'single'，以及 "double"。

第二行含反引号 `devflow release` 与路径 `docs/releases/v0.1.0.md`。

```sh
gh release edit v0.1.0 --notes-file "docs/releases/v0.1.0.md"
```
NOTES_010
notes_010="$release_repo/docs/releases/v0.1.0.md"
cat > "$release_repo/docs/releases/v0.2.0-rc.1.md" <<'NOTES_RC'
# devflow 0.2.0-rc.1

候选版本发布说明，使用 `docs/releases/v0.2.0-rc.1.md` 作为正文。

第二行：“引号”与 'single'。
NOTES_RC
notes_rc="$release_repo/docs/releases/v0.2.0-rc.1.md"

case_index=0
new_state() {
  local label=$1
  case_index=$((case_index + 1))
  case_dir="$work/case-$case_index-$label"
  state_dir="$case_dir/state"
  gh_log="$case_dir/gh.log"
  publish_dir="$release_repo"
  mkdir -p -- "$state_dir"
  printf '0\n' > "$state_dir/exists"
  printf 'false\n' > "$state_dir/draft"
  printf 'false\n' > "$state_dir/prerelease"
  : > "$state_dir/assets"
  : > "$state_dir/notes"
  : > "$gh_log"
  tag_type=commit
  tag_sha=$commit_a
  tag_object_sha=""
  ignore_edit_draft=0
  drop_asset=""
}

seed_release() {
  local exists=$1 draft=$2
  printf '%s\n' "$exists" > "$state_dir/exists"
  printf '%s\n' "$draft" > "$state_dir/draft"
  : > "$state_dir/assets"
  : > "$state_dir/notes"
}

seed_assets() {
  local version=$1 platform
  for platform in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    printf 'devflow-%s-%s\n' "$version" "$platform" >> "$state_dir/assets"
  done
  printf 'devflow-workflow-%s.tar.gz\n' "$version" >> "$state_dir/assets"
  printf 'checksums.txt\n' >> "$state_dir/assets"
}

run_publish() {
  local tag=$1 dist=$2 build_commit=$3 attempt=$4
  run_capture_in "$publish_dir" env \
    PATH="$gh_bin:$PATH" \
    GH_REPO=wangzw/devflow \
    GITHUB_RUN_ATTEMPT="$attempt" \
    FAKE_GH_STATE_DIR="$state_dir" \
    FAKE_GH_LOG="$gh_log" \
    FAKE_GH_TAG_TYPE="$tag_type" \
    FAKE_GH_TAG_SHA="$tag_sha" \
    FAKE_GH_TAG_OBJECT_SHA="$tag_object_sha" \
    FAKE_GH_IGNORE_EDIT_DRAFT="$ignore_edit_draft" \
    FAKE_GH_DROP_ASSET="$drop_asset" \
    "$publish" "$tag" "$dist" "$build_commit"
}

log_contains() {
  local label=$1 pattern=$2
  if ! grep -Fq -- "$pattern" "$gh_log"; then
    printf '用例 %s 的 gh 调用里没有“%s”：\n%s\n' "$label" "$pattern" "$(cat "$gh_log")" >&2
    failures=$((failures + 1))
  fi
}

log_absent() {
  local label=$1 pattern=$2
  if grep -Fq -- "$pattern" "$gh_log"; then
    printf '用例 %s 的 gh 调用里不应出现“%s”：\n%s\n' "$label" "$pattern" "$(cat "$gh_log")" >&2
    failures=$((failures + 1))
  fi
}

log_before() {
  local label=$1 first=$2 second=$3 first_line second_line
  first_line=$(grep -nF -- "$first" "$gh_log" | head -n 1 | cut -d: -f1 || true)
  second_line=$(grep -nF -- "$second" "$gh_log" | head -n 1 | cut -d: -f1 || true)
  if [ -z "$first_line" ] || [ -z "$second_line" ]; then
    printf '用例 %s 的调用顺序缺少“%s”或“%s”：\n%s\n' "$label" "$first" "$second" "$(cat "$gh_log")" >&2
    failures=$((failures + 1))
  elif [ "$first_line" -ge "$second_line" ]; then
    printf '用例 %s 中“%s”应在“%s”之前：\n%s\n' "$label" "$first" "$second" "$(cat "$gh_log")" >&2
    failures=$((failures + 1))
  fi
}

state_file_equals() {
  local label=$1 file=$2 expected=$3 actual
  actual=$(cat "$state_dir/$file")
  if [ "$actual" != "$expected" ]; then
    printf '用例 %s 的发布状态 %s 为“%s”，期望“%s”。\n' "$label" "$file" "$actual" "$expected" >&2
    failures=$((failures + 1))
  fi
}

expect_notes_file() {
  local label=$1 expected=$2
  if ! cmp -s -- "$state_dir/notes" "$expected"; then
    printf '用例 %s 记录的发布说明与 %s 不一致。\n' "$label" "$expected" >&2
    failures=$((failures + 1))
  fi
}

expect_notes_empty() {
  local label=$1
  if [ -s "$state_dir/notes" ]; then
    printf '用例 %s 不应记录发布说明：\n%s\n' "$label" "$(cat "$state_dir/notes")" >&2
    failures=$((failures + 1))
  fi
}

expect_no_gh_calls() {
  local label=$1
  if [ -s "$gh_log" ]; then
    printf '用例 %s 不应调用 gh：\n%s\n' "$label" "$(cat "$gh_log")" >&2
    failures=$((failures + 1))
  fi
}

expect_no_release_writes() {
  local label=$1
  log_absent "$label" "release create"
  log_absent "$label" "release upload"
  log_absent "$label" "release edit"
  log_absent "$label" "--generate-notes"
}

expect_assets_complete() {
  local label=$1 version=$2 platform
  for platform in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    if ! grep -Fxq -- "devflow-$version-$platform" "$state_dir/assets"; then
      printf '用例 %s 的发布里缺少文件 devflow-%s-%s。\n' "$label" "$version" "$platform" >&2
      failures=$((failures + 1))
    fi
  done
  if ! grep -Fxq -- "devflow-workflow-$version.tar.gz" "$state_dir/assets"; then
    printf '用例 %s 的发布里缺少 skill 包。\n' "$label" >&2
    failures=$((failures + 1))
  fi
  if ! grep -Fxq -- "checksums.txt" "$state_dir/assets"; then
    printf '用例 %s 的发布里缺少 checksums.txt。\n' "$label" >&2
    failures=$((failures + 1))
  fi
}

new_state "no-release"
seed_release 0 false
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "没有发布" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "没有发布" "release create v0.1.0"
  log_contains "没有发布" "--title v0.1.0"
  log_contains "没有发布" "--verify-tag"
  log_contains "没有发布" "--notes-file docs/releases/v0.1.0.md"
  log_absent "没有发布" "--generate-notes"
  log_absent "没有发布" "--prerelease"
  log_absent "没有发布" "release edit"
  log_before "没有发布" "git/ref/tags/v0.1.0" "release create v0.1.0"
  state_file_equals "没有发布" draft false
  expect_notes_file "没有发布" "$notes_010"
  expect_assets_complete "没有发布" 0.1.0
fi

new_state "notes-multiline"
seed_release 0 false
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "多行中文发布说明" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "多行中文发布说明" "--notes-file docs/releases/v0.1.0.md"
  log_absent "多行中文发布说明" "--generate-notes"
  expect_notes_file "多行中文发布说明" "$notes_010"
fi

new_state "leftover-draft"
seed_release 1 true
seed_assets 0.1.0
printf 'devflow-0.1.0-linux-amd64\n' > "$state_dir/assets"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "遗留草稿" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "遗留草稿" "release upload v0.1.0"
  log_contains "遗留草稿" "--clobber"
  log_contains "遗留草稿" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md --draft=false"
  log_absent "遗留草稿" "release create"
  log_absent "遗留草稿" "--prerelease"
  log_absent "遗留草稿" "--generate-notes"
  log_before "遗留草稿" "release upload v0.1.0" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md --draft=false"
  state_file_equals "遗留草稿" draft false
  expect_notes_file "遗留草稿" "$notes_010"
  expect_assets_complete "遗留草稿" 0.1.0
fi

new_state "published-rerun"
seed_release 1 false
seed_assets 0.1.0
run_publish v0.1.0 "$dist_010" "$commit_a" 2
expect_status "已公开的重新运行" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "已公开的重新运行" "release upload v0.1.0"
  log_contains "已公开的重新运行" "--clobber"
  log_contains "已公开的重新运行" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md"
  log_absent "已公开的重新运行" "release create"
  log_absent "已公开的重新运行" "--draft=false"
  log_absent "已公开的重新运行" "--prerelease"
  log_absent "已公开的重新运行" "--generate-notes"
  log_before "已公开的重新运行" "release upload v0.1.0" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md"
  state_file_equals "已公开的重新运行" draft false
  expect_notes_file "已公开的重新运行" "$notes_010"
  expect_assets_complete "已公开的重新运行" 0.1.0
fi

new_state "published-no-assets"
seed_release 1 false
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "已公开但没有文件" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "已公开但没有文件" "release upload v0.1.0"
  log_contains "已公开但没有文件" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md"
  log_absent "已公开但没有文件" "release create"
  log_absent "已公开但没有文件" "--draft=false"
  log_absent "已公开但没有文件" "--prerelease"
  log_absent "已公开但没有文件" "--generate-notes"
  log_before "已公开但没有文件" "release upload v0.1.0" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md"
  state_file_equals "已公开但没有文件" draft false
  expect_notes_file "已公开但没有文件" "$notes_010"
  expect_assets_complete "已公开但没有文件" 0.1.0
fi

new_state "published-new-run"
seed_release 1 false
seed_assets 0.1.0
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "已公开的新运行" 1
expect_output_contains "已公开的新运行" "只有重新运行"
expect_output_contains "已公开的新运行" "GITHUB_RUN_ATTEMPT"
expect_no_release_writes "已公开的新运行"
expect_notes_empty "已公开的新运行"
state_file_equals "已公开的新运行" draft false
expect_assets_complete "已公开的新运行" 0.1.0

new_state "tag-moved-lightweight"
seed_release 0 false
tag_sha=$commit_b
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "标签被移动" 1
expect_output_contains "标签被移动" "与构建的提交"
expect_output_lacks "标签被移动" "发布说明"
log_contains "标签被移动" "git/ref/tags/v0.1.0"
log_absent "标签被移动" "release view"
expect_no_release_writes "标签被移动"
expect_notes_empty "标签被移动"

new_state "tag-moved-annotated"
tag_type=tag
tag_object_sha=$tag_object
tag_sha=$commit_b
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "附注标签被移动" 1
expect_output_contains "附注标签被移动" "与构建的提交"
expect_output_lacks "附注标签被移动" "发布说明"
log_contains "附注标签被移动" "git/ref/tags/v0.1.0"
log_contains "附注标签被移动" "git/tags/$tag_object"
expect_no_release_writes "附注标签被移动"
expect_notes_empty "附注标签被移动"

new_state "prerelease-create"
tag_type=tag
tag_object_sha=$tag_object
tag_sha=$commit_a
seed_release 0 false
run_publish v0.2.0-rc.1 "$dist_rc" "$commit_a" 1
expect_status "候选版本新建" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "候选版本新建" "release create v0.2.0-rc.1"
  log_contains "候选版本新建" "--notes-file docs/releases/v0.2.0-rc.1.md"
  log_absent "候选版本新建" "--notes-file docs/releases/v0.2.0.md"
  log_absent "候选版本新建" "--generate-notes"
  log_contains "候选版本新建" "--prerelease"
  log_contains "候选版本新建" "git/tags/$tag_object"
  state_file_equals "候选版本新建" draft false
  state_file_equals "候选版本新建" prerelease true
  expect_notes_file "候选版本新建" "$notes_rc"
  expect_assets_complete "候选版本新建" 0.2.0-rc.1
fi

new_state "prerelease-draft"
seed_release 1 true
run_publish v0.2.0-rc.1 "$dist_rc" "$commit_a" 1
expect_status "候选版本遗留草稿" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "候选版本遗留草稿" "release upload v0.2.0-rc.1"
  log_contains "候选版本遗留草稿" "--clobber"
  log_contains "候选版本遗留草稿" "release edit v0.2.0-rc.1 --notes-file docs/releases/v0.2.0-rc.1.md --draft=false --prerelease"
  log_absent "候选版本遗留草稿" "--generate-notes"
  log_before "候选版本遗留草稿" "release upload v0.2.0-rc.1" "release edit v0.2.0-rc.1 --notes-file docs/releases/v0.2.0-rc.1.md --draft=false --prerelease"
  state_file_equals "候选版本遗留草稿" draft false
  state_file_equals "候选版本遗留草稿" prerelease true
  expect_notes_file "候选版本遗留草稿" "$notes_rc"
  expect_assets_complete "候选版本遗留草稿" 0.2.0-rc.1
fi

new_state "prerelease-rerun"
seed_release 1 false
seed_assets 0.2.0-rc.1
run_publish v0.2.0-rc.1 "$dist_rc" "$commit_a" 2
expect_status "候选版本重新运行" 0
if [ "$case_status" -eq 0 ]; then
  log_contains "候选版本重新运行" "release upload v0.2.0-rc.1"
  log_contains "候选版本重新运行" "--clobber"
  log_contains "候选版本重新运行" "release edit v0.2.0-rc.1 --notes-file docs/releases/v0.2.0-rc.1.md --prerelease"
  log_absent "候选版本重新运行" "--draft=false"
  log_absent "候选版本重新运行" "--generate-notes"
  log_before "候选版本重新运行" "release upload v0.2.0-rc.1" "release edit v0.2.0-rc.1 --notes-file docs/releases/v0.2.0-rc.1.md --prerelease"
  state_file_equals "候选版本重新运行" prerelease true
  expect_notes_file "候选版本重新运行" "$notes_rc"
  expect_assets_complete "候选版本重新运行" 0.2.0-rc.1
fi

new_state "final-still-draft"
seed_release 1 true
ignore_edit_draft=1
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "最终核对仍是草稿" 1
expect_output_contains "最终核对仍是草稿" "仍是草稿"
log_contains "最终核对仍是草稿" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md --draft=false"
log_absent "最终核对仍是草稿" "--generate-notes"
expect_notes_file "最终核对仍是草稿" "$notes_010"

new_state "final-missing-asset"
seed_release 1 true
drop_asset=checksums.txt
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "最终核对缺少文件" 1
expect_output_contains "最终核对缺少文件" "缺少文件"
expect_output_contains "最终核对缺少文件" "checksums.txt"
log_contains "最终核对缺少文件" "release edit v0.1.0 --notes-file docs/releases/v0.1.0.md --draft=false"
log_absent "最终核对缺少文件" "--generate-notes"
expect_notes_file "最终核对缺少文件" "$notes_010"

new_state "notes-missing"
publish_dir="$work/repo-notes-missing"
mkdir -p -- "$publish_dir/docs/releases"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "缺少发布说明" 1
expect_output_contains "缺少发布说明" "发布说明不存在或不是普通文件：docs/releases/v0.1.0.md"
expect_no_release_writes "缺少发布说明"
expect_notes_empty "缺少发布说明"

new_state "notes-empty"
publish_dir="$work/repo-notes-empty"
mkdir -p -- "$publish_dir/docs/releases"
: > "$publish_dir/docs/releases/v0.1.0.md"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "空发布说明" 1
expect_output_contains "空发布说明" "发布说明为空或只有空白：docs/releases/v0.1.0.md"
expect_no_release_writes "空发布说明"
expect_notes_empty "空发布说明"

new_state "notes-whitespace"
publish_dir="$work/repo-notes-whitespace"
mkdir -p -- "$publish_dir/docs/releases"
printf '  \n\t\n' > "$publish_dir/docs/releases/v0.1.0.md"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "空白发布说明" 1
expect_output_contains "空白发布说明" "发布说明为空或只有空白：docs/releases/v0.1.0.md"
expect_no_release_writes "空白发布说明"
expect_notes_empty "空白发布说明"

new_state "notes-directory"
publish_dir="$work/repo-notes-directory"
mkdir -p -- "$publish_dir/docs/releases/v0.1.0.md"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "发布说明是目录" 1
expect_output_contains "发布说明是目录" "发布说明不存在或不是普通文件：docs/releases/v0.1.0.md"
expect_no_release_writes "发布说明是目录"
expect_notes_empty "发布说明是目录"

new_state "notes-symlink"
publish_dir="$work/repo-notes-symlink"
mkdir -p -- "$publish_dir/docs/releases"
printf '# devflow 0.1.0\n\n链接目标内容\n' > "$publish_dir/docs/releases/notes-target.md"
ln -s notes-target.md "$publish_dir/docs/releases/v0.1.0.md"
run_publish v0.1.0 "$dist_010" "$commit_a" 1
expect_status "发布说明是符号链接" 1
expect_output_contains "发布说明是符号链接" "发布说明不存在或不是普通文件：docs/releases/v0.1.0.md"
expect_no_gh_calls "发布说明是符号链接"
expect_no_release_writes "发布说明是符号链接"
expect_notes_empty "发布说明是符号链接"

path_repo="$work/repo-tag-path"
mkdir -p -- "$path_repo/docs/releases"
printf '  \n\t\n' > "$path_repo/docs/releases/v0.1.0-rc..1.md"

new_state "tag-slash"
publish_dir="$path_repo"
run_publish "v0.1.0/extra" "$dist_010" "$commit_a" 1
expect_status "标签含斜杠" 1
expect_output_contains "标签含斜杠" "标签名不能包含路径分隔符或 .."
expect_output_lacks "标签含斜杠" "发布说明"
expect_no_gh_calls "标签含斜杠"
expect_notes_empty "标签含斜杠"

new_state "tag-double-dot"
publish_dir="$path_repo"
run_publish "v0.1.0-rc..1" "$dist_010" "$commit_a" 1
expect_status "标签含双点" 1
expect_output_contains "标签含双点" "标签名不能包含路径分隔符或 .."
expect_output_lacks "标签含双点" "发布说明"
expect_no_gh_calls "标签含双点"
expect_notes_empty "标签含双点"

new_state "publish-tag-unprefixed"
run_publish 0.1.0 "$dist_010" "$commit_a" 1
expect_status "发布标签不以 v 开头" 1
expect_output_contains "发布标签不以 v 开头" "标签名必须以 v 开头：0.1.0"
expect_no_gh_calls "发布标签不以 v 开头"
expect_notes_empty "发布标签不以 v 开头"

new_state "publish-tag-bad-version"
run_publish v0.1 "$dist_010" "$commit_a" 1
expect_status "发布标签版本写法不合法" 1
expect_output_contains "发布标签版本写法不合法" "标签名必须是 v 加上符合要求的版本号：v0.1"
expect_no_gh_calls "发布标签版本写法不合法"
expect_notes_empty "发布标签版本写法不合法"

tag_repo="$work/tag-repo"
mkdir -p -- "$tag_repo/docs/releases/v0.3.2.md"
git -C "$tag_repo" init -q
git -C "$tag_repo" config user.name devflow-test
git -C "$tag_repo" config user.email devflow-test@example.com
git -C "$tag_repo" config commit.gpgsign false
printf 'base\n' > "$tag_repo/file.txt"
cat > "$tag_repo/docs/releases/v0.1.0.md" <<'TAG_NOTES_010'
# devflow 0.1.0

标签检查使用的发布说明。
TAG_NOTES_010
cat > "$tag_repo/docs/releases/v0.2.0-rc.1.md" <<'TAG_NOTES_RC'
# devflow 0.2.0-rc.1

候选版本的发布说明。
TAG_NOTES_RC
printf '   \n\t\n' > "$tag_repo/docs/releases/v0.3.1.md"
printf '不是发布说明\n' > "$tag_repo/docs/releases/v0.3.2.md/placeholder.txt"
printf '没有 v 前缀的发布说明\n' > "$tag_repo/docs/releases/0.3.3.md"
ln -s v0.1.0.md "$tag_repo/docs/releases/v0.3.5.md"
git -C "$tag_repo" add file.txt docs/releases/v0.1.0.md docs/releases/v0.2.0-rc.1.md docs/releases/v0.3.1.md docs/releases/v0.3.2.md/placeholder.txt docs/releases/0.3.3.md docs/releases/v0.3.5.md
git -C "$tag_repo" commit -q -m base
base_sha=$(git -C "$tag_repo" rev-parse HEAD)
git -C "$tag_repo" checkout -q -b side
printf 'side\n' > "$tag_repo/side.txt"
git -C "$tag_repo" add side.txt
git -C "$tag_repo" commit -q -m side
side_sha=$(git -C "$tag_repo" rev-parse HEAD)
git -C "$tag_repo" update-ref refs/remotes/origin/main "$base_sha"
git -C "$tag_repo" checkout -q --detach "$side_sha"
tag_state="$work/tag-state"
mkdir -p -- "$tag_state"
tag_log="$work/tag.log"
: > "$tag_log"

run_check_tag() {
  local tag=$1 check_result=$2
  run_capture_split_in "$tag_repo" env \
    PATH="$gh_bin:$PATH" \
    GH_REPO=wangzw/devflow \
    FAKE_GH_STATE_DIR="$tag_state" \
    FAKE_GH_LOG="$tag_log" \
    FAKE_GH_CHECK_RESULT="$check_result" \
    "$check_tag" "$tag"
}

expect_no_check_runs() {
  local label=$1
  if grep -Fq -- "check-runs" "$tag_log"; then
    printf '用例 %s 不应查询检查记录：\n%s\n' "$label" "$(cat "$tag_log")" >&2
    failures=$((failures + 1))
  fi
}

run_check_tag v0.1.0 1
expect_status "标签不在 origin/main" 1
expect_stdout_empty "标签不在 origin/main"
expect_stderr_contains "标签不在 origin/main" "不在 origin/main"
expect_no_check_runs "标签不在 origin/main"

git -C "$tag_repo" checkout -q --detach "$base_sha"
: > "$tag_log"

run_check_tag v0.1.0 0
expect_status "check 没有通过" 1
expect_stdout_empty "check 没有通过"
expect_stderr_contains "check 没有通过" "check"
expect_stderr_contains "check 没有通过" "success"
if ! grep -Fq -- "commits/$base_sha/check-runs" "$tag_log"; then
  printf '用例 check 没有通过 没有查询提交 %s 的检查记录：\n%s\n' "$base_sha" "$(cat "$tag_log")" >&2
  failures=$((failures + 1))
fi

: > "$tag_log"
run_check_tag v0.1.0 1
expect_status "标签通过检查" 0
expect_stdout_equals "标签通过检查" "0.1.0"
expect_stderr_empty "标签通过检查"

: > "$tag_log"
run_check_tag v0.2.0-rc.1 1
expect_status "候选版本标签通过检查" 0
expect_stdout_equals "候选版本标签通过检查" "0.2.0-rc.1"
expect_stderr_empty "候选版本标签通过检查"

: > "$tag_log"
run_check_tag 0.1.0 1
expect_status "标签不以 v 开头" 1
expect_stdout_empty "标签不以 v 开头"
expect_stderr_contains "标签不以 v 开头" "标签名必须以 v 开头"
if [ -s "$tag_log" ]; then
  printf '用例 标签不以 v 开头 不应调用 gh：\n%s\n' "$(cat "$tag_log")" >&2
  failures=$((failures + 1))
fi

: > "$tag_log"
run_check_tag v0.1 1
expect_status "标签版本写法不合法" 1
expect_stdout_empty "标签版本写法不合法"
expect_stderr_contains "标签版本写法不合法" "标签名必须是 v 加上符合要求的版本号"
if [ -s "$tag_log" ]; then
  printf '用例 标签版本写法不合法 不应调用 gh：\n%s\n' "$(cat "$tag_log")" >&2
  failures=$((failures + 1))
fi

: > "$tag_log"
run_check_tag v0.3.0 1
expect_status "缺少发布说明的标签" 1
expect_stdout_empty "缺少发布说明的标签"
expect_stderr_contains "缺少发布说明的标签" "docs/releases/v0.3.0.md"
expect_stderr_contains "缺少发布说明的标签" "没有发布说明文件"
expect_no_check_runs "缺少发布说明的标签"

: > "$tag_log"
run_check_tag v0.3.1 1
expect_status "空白发布说明的标签" 1
expect_stdout_empty "空白发布说明的标签"
expect_stderr_contains "空白发布说明的标签" "docs/releases/v0.3.1.md"
expect_stderr_contains "空白发布说明的标签" "空白"
expect_no_check_runs "空白发布说明的标签"

: > "$tag_log"
run_check_tag v0.3.2 1
expect_status "发布说明是目录的标签" 1
expect_stdout_empty "发布说明是目录的标签"
expect_stderr_contains "发布说明是目录的标签" "docs/releases/v0.3.2.md"
expect_stderr_contains "发布说明是目录的标签" "不是普通文件"
expect_no_check_runs "发布说明是目录的标签"

: > "$tag_log"
run_check_tag v0.3.3 1
expect_status "缺少带 v 前缀的发布说明" 1
expect_stdout_empty "缺少带 v 前缀的发布说明"
expect_stderr_contains "缺少带 v 前缀的发布说明" "docs/releases/v0.3.3.md"
expect_stderr_contains "缺少带 v 前缀的发布说明" "没有发布说明文件"
expect_no_check_runs "缺少带 v 前缀的发布说明"

: > "$tag_log"
run_check_tag v0.3.5 1
expect_status "发布说明是符号链接的标签" 1
expect_stdout_empty "发布说明是符号链接的标签"
expect_stderr_contains "发布说明是符号链接的标签" "docs/releases/v0.3.5.md"
expect_stderr_contains "发布说明是符号链接的标签" "不是普通文件"
expect_no_check_runs "发布说明是符号链接的标签"

printf '# devflow 0.3.4\n\n工作区里的未跟踪说明。\n' > "$tag_repo/docs/releases/v0.3.4.md"
: > "$tag_log"
run_check_tag v0.3.4 1
expect_status "工作区有未跟踪说明但提交没有" 1
expect_stdout_empty "工作区有未跟踪说明但提交没有"
expect_stderr_contains "工作区有未跟踪说明但提交没有" "docs/releases/v0.3.4.md"
expect_stderr_contains "工作区有未跟踪说明但提交没有" "没有发布说明文件"
expect_no_check_runs "工作区有未跟踪说明但提交没有"

mv -- "$tag_repo/docs/releases/v0.2.0-rc.1.md" "$work/workspace-deleted-v0.2.0-rc.1.md"
: > "$tag_log"
run_check_tag v0.2.0-rc.1 1
expect_status "工作区删除了发布说明的标签" 0
expect_stdout_equals "工作区删除了发布说明的标签" "0.2.0-rc.1"
expect_stderr_empty "工作区删除了发布说明的标签"
if ! grep -Fq -- "commits/$base_sha/check-runs" "$tag_log"; then
  printf '用例 工作区删除了发布说明的标签 没有查询提交 %s 的检查记录：\n%s\n' "$base_sha" "$(cat "$tag_log")" >&2
  failures=$((failures + 1))
fi

workflow="$root/.github/workflows/release.yml"
check_job_checkout() {
  local job=$1 block
  block=$(awk -v job="$job" '
    $0 ~ "^  " job ":$" { in_job=1; next }
    in_job && /^  [^ ]/ { in_job=0 }
    in_job { print }
  ' "$workflow")
  if [ -z "$block" ]; then
    printf '用例 release.yml 的 %s job 不存在或为空。\n' "$job" >&2
    failures=$((failures + 1))
    return
  fi
  if printf '%s\n' "$block" | grep -qE 'tools/[A-Za-z0-9._-]+\.sh' &&
    ! printf '%s\n' "$block" | grep -qE 'uses: actions/checkout@'; then
    printf '用例 release.yml 的 %s job 调用了仓库脚本却没有检出仓库：\n%s\n' "$job" "$block" >&2
    failures=$((failures + 1))
  fi
}
check_job_checkout build
check_job_checkout publish

if [ "$failures" -ne 0 ]; then
  printf '发布脚本测试失败：%d 个用例没有通过。\n' "$failures" >&2
  exit 1
fi

printf '发布脚本测试通过。\n'

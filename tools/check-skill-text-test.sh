#!/usr/bin/env bash
# 对 tools/check-skill-text.sh 做反例测试：复制一份 skill 目录改成各种错误，
# 断言检查脚本失败并报告预期的文件和报错文字；原目录和符号链接应当通过。
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
check="$root/tools/check-skill-text.sh"
source_dir="$root/skills/devflow-workflow"

work=$(mktemp -d /tmp/devflow-skill-text.XXXXXX)
echo "临时目录：$work"

if ! baseline_output=$("$check" "$source_dir" 2>&1); then
  echo "原目录应当通过检查，实际失败：" >&2
  printf '%s\n' "$baseline_output" >&2
  exit 1
fi

source_link="$work/source-link"
ln -s -- "$source_dir" "$source_link"
if ! link_output=$("$check" "$source_link" 2>&1); then
  echo "符号链接指向的原目录应当通过检查，实际失败：" >&2
  printf '%s\n' "$link_output" >&2
  exit 1
fi

failures=0
case_dir=""
tick="\`"

new_case() {
  case_dir="$work/$1"
  cp -a -- "$source_dir" "$case_dir"
}

expect_failure() {
  local label="$1" expected_file="$2" expected_text="$3"
  local target="${4:-$case_dir}"
  local output status found line

  set +e
  output=$("$check" "$target" 2>&1)
  status=$?
  set -e

  if [ "$status" -eq 0 ]; then
    echo "反例 $label 应当失败，实际通过" >&2
    failures=$((failures + 1))
    return
  fi
  found=0
  while IFS= read -r line; do
    if [[ "$line" == *"$expected_file"* && "$line" == *"$expected_text"* ]]; then
      found=1
    fi
  done <<<"$output"
  if [ "$found" -ne 1 ]; then
    echo "反例 $label 的输出里没有预期的文件和报错：$expected_file / $expected_text" >&2
    printf '%s\n' "$output" >&2
    failures=$((failures + 1))
  fi
}

new_case tool-name
sed -i "s/${tick}ledger\.show${tick}/${tick}ledger.shwo${tick}/g" "$case_dir/SKILL.md"
expect_failure "改错反引号里的工具名" "$case_dir/SKILL.md" "工具名 ledger.shwo 不在接口清单里"

new_case unknown-notify-tool
sed -i "s/${tick}notify\.list${tick}/${tick}notify.watch${tick}/g" "$case_dir/SKILL.md"
expect_failure "清单里没有的 notify 工具" "$case_dir/SKILL.md" "工具名 notify.watch 不在接口清单里"

new_case engineer-tool-name
sed -i "s/${tick}notify\.list${tick}/${tick}notify.lsit${tick}/g" "$case_dir/references/engineer.md"
expect_failure "改错 engineer 文件里的工具名" "$case_dir/references/engineer.md" "工具名 notify.lsit 不在接口清单里"

new_case display-name
sed -i 's/mcp__devflow__ledger_record/mcp__devflow__ledger_recrod/g' "$case_dir/SKILL.md"
expect_failure "写错显示名" "$case_dir/SKILL.md" "显示名 mcp__devflow__ledger_recrod 不在接口清单里"

new_case diagram-name
sed -i 's/A->>D: ledger\.create/A->>D: ledger.creat/' "$case_dir/SKILL.md"
expect_failure "写错图上不带反引号的工具名" "$case_dir/SKILL.md" "工具名 ledger.creat 不在接口清单里"

new_case notification-row
sed -i "/^|[[:space:]]*${tick}unit-ended${tick}：/d" "$case_dir/references/architect.md"
expect_failure "删掉 architect 通知表的一行" "$case_dir/references/architect.md" "通知表缺少 unit-ended"

new_case engineer-notification-row
sed -i "/^|[[:space:]]*${tick}unit-landed${tick}：/d" "$case_dir/references/engineer.md"
expect_failure "删掉 engineer 通知表的一行" "$case_dir/references/engineer.md" "通知表缺少 unit-landed"

new_case anomaly-row
sed -i "/^|[[:space:]]*${tick}branch-missing${tick}：/d" "$case_dir/references/engineer.md"
expect_failure "删掉 engineer 异常表的一行" "$case_dir/references/engineer.md" "异常表缺少 branch-missing"

new_case architect-anomaly-row
sed -i "/^|[[:space:]]*${tick}external-unreadable${tick}：/d" "$case_dir/references/architect.md"
expect_failure "删掉 architect 异常表的一行" "$case_dir/references/architect.md" "异常表缺少 external-unreadable"

new_case docs-text
printf '\n另外参见 docs/design/modules/design-skill.md 的说明。\n' >> "$case_dir/SKILL.md"
expect_failure "不带链接的 docs/ 文字" "$case_dir/SKILL.md" "出现禁止的引用 docs/"

new_case docs-link
printf '\n见[设计文档](../docs/design/modules/design-skill.md)。\n' >> "$case_dir/SKILL.md"
expect_failure "指向 docs 的相对链接" "$case_dir/SKILL.md" "../docs/design/modules/design-skill.md 指向 skill 目录之外"

new_case outside-link
printf '\n见[设计文档](../design/modules/design-skill.md)。\n' >> "$case_dir/SKILL.md"
expect_failure "不含 docs/ 的目录外相对链接" "$case_dir/SKILL.md" "../design/modules/design-skill.md 指向 skill 目录之外"

new_case absolute-link
printf '\n见[主机配置](/etc/hosts)。\n' >> "$case_dir/SKILL.md"
expect_failure "绝对路径链接" "$case_dir/SKILL.md" "相对链接 /etc/hosts 指向 skill 目录之外"

new_case missing-link
printf '\n见[不存在的文件](references/does-not-exist.md)。\n' >> "$case_dir/SKILL.md"
expect_failure "指向目录内不存在文件的链接" "$case_dir/SKILL.md" "references/does-not-exist.md 指向的文件不存在"

new_case req-ref
printf '\n参见 REQ-workflow-001。\n' >> "$case_dir/SKILL.md"
expect_failure "需求编号 REQ-" "$case_dir/SKILL.md" "出现禁止的引用 REQ-workflow-001"

new_case adr-ref
printf '\n参见 ADR-0001。\n' >> "$case_dir/SKILL.md"
expect_failure "ADR 编号" "$case_dir/SKILL.md" "出现禁止的引用 ADR-0001"

new_case ref-ref
printf '\n参见 REF-design-1。\n' >> "$case_dir/SKILL.md"
expect_failure "REF 编号" "$case_dir/SKILL.md" "出现禁止的引用 REF-design-1"

new_case error-code
sed -i "s/${tick}not-registered${tick}/${tick}not-registerd${tick}/g" "$case_dir/SKILL.md"
expect_failure "错误码写错（多出）" "$case_dir/SKILL.md" "启动错误表多出 not-registerd"
expect_failure "错误码写错（缺少）" "$case_dir/SKILL.md" "启动错误表缺少 not-registered"

new_case anomaly-heading
sed -i 's/^## 收到异常$/## 收到异常情况/' "$case_dir/references/engineer.md"
expect_failure "改异常标题" "$case_dir/references/engineer.md" "找不到二级标题 收到异常"

new_case anomaly-no-table
awk '
  /^## 收到异常$/ { skip = 1; print; next }
  skip && /^## / { skip = 0 }
  !skip { print }
' "$case_dir/references/architect.md" > "$case_dir/references/architect.md.new"
mv -- "$case_dir/references/architect.md.new" "$case_dir/references/architect.md"
expect_failure "标题之后没有表" "$case_dir/references/architect.md" "二级标题 收到异常 之后没有表格"

new_case symlink-target
printf '\n另见 docs/design/modules/design-skill.md。\n' >> "$case_dir/SKILL.md"
symlink_case="$work/symlink-case"
ln -s -- "$case_dir" "$symlink_case"
expect_failure "通过符号链接目录传参" "$case_dir/SKILL.md" "出现禁止的引用 docs/" "$symlink_case"

if [ "$(id -u)" -ne 0 ]; then
  new_case unreadable
  if chmod 000 "$case_dir/references/setup.md"; then
    expect_failure "不可读文件（grep 退出 2）" "$case_dir/references/setup.md" "读取禁止的引用失败（grep 退出 2）"
    expect_failure "不可读文件（awk 失败）" "$case_dir/references/setup.md" "读取工具名失败（awk 退出 2）"
  fi
fi

empty_dir="$work/no-markdown"
mkdir -- "$empty_dir"
expect_failure "目录里没有 Markdown 文件" "$empty_dir" "没有找到 Markdown 文件" "$empty_dir"

if [ "$failures" -ne 0 ]; then
  echo "反例测试有 $failures 个用例不符合预期。临时目录：$work" >&2
  exit 1
fi

echo "skill 正文检查脚本的反例测试全部通过。临时目录：$work"

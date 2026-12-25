#!/usr/bin/env bash
# Counterexample tests for tools/check-skill-notify-subscription.sh: copy the skill
# directory, break one subscription rule anchor at a time, and assert that the checker
# fails with the expected file and missing anchor; the original directory should pass.
# The temporary directory is created under .workflow/tmp/ of the checkout that contains this script, ignoring TMPDIR,
# and removed on every exit.
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
check="$root/tools/check-skill-notify-subscription.sh"
source_dir="$root/skills/devflow-workflow"

failures=0
tmp_base=$root/.workflow/tmp
mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-skill-notify-subscription.XXXXXX")
echo "Temporary directory: $work"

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

if ! baseline_output=$("$check" "$source_dir" 2>&1); then
  echo "The original directory should pass, but failed:" >&2
  printf '%s\n' "$baseline_output" >&2
  failures=1
  exit 1
fi

case_dir=""

new_case() {
  case_dir="$work/$1"
  cp -a -- "$source_dir" "$case_dir"
}

replace_literal() {
  local file="$1" old="$2" new="$3"
  LC_ALL=C awk -v old="$old" -v new="$new" '
    {
      line = $0
      out = ""
      while ((at = index(line, old)) > 0) {
        out = out substr(line, 1, at - 1) new
        line = substr(line, at + length(old))
      }
      print out line
    }
  ' "$file" > "$file.tmp"
  mv -- "$file.tmp" "$file"
}

expect_failure() {
  local label="$1" expected_text="$2"
  local target="$case_dir/SKILL.md"
  local output status found line

  set +e
  output=$("$check" "$case_dir" 2>&1)
  status=$?
  set -e

  if [ "$status" -eq 0 ]; then
    echo "Case $label should fail but passed" >&2
    failures=$((failures + 1))
    return
  fi
  found=0
  while IFS= read -r line; do
    if [[ "$line" == *"$target"* && "$line" == *"$expected_text"* ]]; then
      found=1
    fi
  done <<<"$output"
  if [ "$found" -ne 1 ]; then
    echo "Case $label output is missing the expected file and missing anchor: $target / $expected_text" >&2
    printf '%s\n' "$output" >&2
    failures=$((failures + 1))
  fi
}

expect_broken() {
  local label="$1" old="$2" new="$3" expected_text="$4"

  new_case "$label"
  replace_literal "$case_dir/SKILL.md" "$old" "$new"
  expect_failure "$label" "$expected_text"
}

expect_broken open-notify-event "\`notify.event\`" "\`notify.events\`" "\`notify.event\`"
expect_broken open-mcp-events "McpEvents" "McpEvent" "McpEvents"
expect_broken open-client-capability "客户端明确提供订阅 MCP 事件的手段" "客户端提供订阅 MCP 事件的方式" "客户端明确提供订阅 MCP 事件的手段"
expect_broken open-without-capability "没有这种手段的不打开" "没有这种手段也可以打开" "没有这种手段的不打开"
expect_broken open-server-unsupported "不当作服务端不支持" "当作服务端不支持" "不当作服务端不支持"

expect_broken open-then-query "打开订阅之后立即照常查询一次" "打开订阅之后不查询" "打开订阅之后立即照常查询一次"
expect_broken polling-while-open "订阅开着时定时查询照常进行" "订阅开着时不再定时查询" "订阅开着时定时查询照常进行"

expect_broken pushed-parameter "\`pushed\`" "\`pushd\`" "\`pushed\`"
expect_broken woken-parameter "\`woken\`" "\`wokne\`" "\`woken\`"
expect_broken after-parameter "\`after\`" "\`aftre\`" "\`after\`"
expect_broken payload-number "载荷的 \`number\`" "载荷的 \`id\`" "载荷的 \`number\`"
expect_broken several-events-once "接连收到几个事件而只查询一次的" "接连收到几个事件时" "接连收到几个事件而只查询一次的"
expect_broken several-events-largest "写其中最大的编号" "写其中最小的编号" "写其中最大的编号"
expect_broken push-after-last "\`after\` 只写最近一份查询应答的 \`last\`" "\`after\` 写推送编号" "\`after\` 只写最近一份查询应答的 \`last\`"
expect_broken push-not-in-after "推送的编号不写进 \`after\`" "推送的编号写进 \`after\`" "推送的编号不写进 \`after\`"
expect_broken push-not-in-woken "推送的编号也不写进 \`woken\`" "推送的编号也写进 \`woken\`" "推送的编号也不写进 \`woken\`"
expect_broken wake-message-not-in-pushed "唤醒消息里的编号不写进 \`pushed\`" "唤醒消息里的编号写进 \`pushed\`" "唤醒消息里的编号不写进 \`pushed\`"
expect_broken woken-and-pushed-together "同时带 \`woken\` 和 \`pushed\`" "只带 \`woken\`" "同时带 \`woken\` 和 \`pushed\`"

expect_broken payload-details-omitted "\`details_omitted: true\`" "\`details_omitted: false\`" "\`details_omitted: true\`"
expect_broken payload-text-truncated "通知文本被截断" "通知文本完整" "通知文本被截断"
expect_broken payload-query-authoritative "以查询返回的为准" "以推送的载荷为准" "以查询返回的为准"
expect_broken truncated-active "\`truncated\` 为真的 \`active\`" "\`truncated\` 为假的 \`active\`" "\`truncated\` 为真的 \`active\`"
expect_broken truncated-requery "也照常查询一次通知" "不再查询通知" "也照常查询一次通知"

expect_broken taken-over-code "\`-32024\`" "\`-32025\`" "\`-32024\`"
expect_broken taken-over-reason "\`urn:devflow:taken-over\`" "\`urn:devflow:other\`" "\`urn:devflow:taken-over\`"
expect_broken taken-over-cancel-task "停下，取消查询通知的定时任务" "停下，保留查询通知的定时任务" "停下，取消查询通知的定时任务"
expect_broken taken-over-tell-user "告诉用户，不自己重新登记" "保持沉默，不自己重新登记" "告诉用户，不自己重新登记"
expect_broken taken-over-no-resubscribe "不重新订阅" "重新订阅" "不重新订阅"
expect_broken taken-over-old-numbers "不把旧编号当作新查询" "把旧编号当作新查询" "不把旧编号当作新查询"

expect_broken other-end-polls "不因此停下，定时查询照常进行" "因此停下，不再定时查询" "不因此停下，定时查询照常进行"
expect_broken other-end-client-resubscribe "重新订阅交给客户端" "自己重新订阅" "重新订阅交给客户端"

expect_broken no-peers-session "没有 peers 工具、没有上报 peers 地址的会话" "有 peers 工具、有上报 peers 地址的会话" "没有 peers 工具、没有上报 peers 地址的会话"
expect_broken no-peers-valid-subscription-wake "打开有效的订阅仍然是唤醒通道" "打开有效的订阅不是唤醒通道" "打开有效的订阅仍然是唤醒通道"

expect_broken clear-ends-subscription "\`/clear\` 会结束 Claude Code 的订阅" "\`/clear\` 之后保留 Claude Code 的订阅" "\`/clear\` 会结束 Claude Code 的订阅"
expect_broken compact-no-second-subscription "拿不准订阅还在不在的，不新建第二个订阅" "拿不准订阅还在不在的，也新建一个订阅" "拿不准订阅还在不在的，不新建第二个订阅"
expect_broken clear-compact-reopen-condition "订阅已经结束，或者客户端明确确认当前没有有效订阅的，才重新打开" "随时重新打开" "订阅已经结束，或者客户端明确确认当前没有有效订阅的，才重新打开"
expect_broken approval-on-the-spot "只在用户能当场批准时打开" "随时打开" "只在用户能当场批准时打开"
expect_broken approval-not-after-resume "其他时候都不打开，包括恢复、\`/clear\` 和压缩上下文之后" "其他时候也打开，包括恢复、\`/clear\` 和压缩上下文之后" "其他时候都不打开，包括恢复、\`/clear\` 和压缩上下文之后"

new_case missing-notify-heading
replace_literal "$case_dir/SKILL.md" '## 查询通知' '## 查询通知规则'
expect_failure missing-notify-heading 'heading not found: 查询通知'

if [ "$failures" -ne 0 ]; then
  echo "$failures counterexample(s) did not behave as expected." >&2
  exit 1
fi

echo "All counterexample tests for the skill notify subscription check passed."

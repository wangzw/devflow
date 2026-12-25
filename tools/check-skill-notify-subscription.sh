#!/usr/bin/env bash
# Check that the notification subscription rules under the "## 查询通知" section of
# SKILL.md keep the anchors required by the skill subscription behavior.
# Usage: tools/check-skill-notify-subscription.sh [skill directory]
set -euo pipefail

usage="Usage: tools/check-skill-notify-subscription.sh [skill directory]"

if [ "$#" -gt 1 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

skill_dir="${1:-skills/devflow-workflow}"
if [ ! -d "$skill_dir" ]; then
  printf 'Directory not found: %s\n' "$skill_dir" >&2
  exit 2
fi

skill_md="$skill_dir/SKILL.md"

errors=()
add_error() {
  errors+=("$1")
}

# Take the section whose level-two heading is exactly "查询通知", up to the next
# level-two heading or the end of the file. A missing heading exits 3.
extract_notify_section() {
  local file="$1"
  awk '
    BEGIN { in_section = 0; found = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^##([ \t]|$)/) {
        if (in_section) {
          exit 0
        }
        h = line
        sub(/^##/, "", h)
        sub(/^[ \t]+/, "", h)
        sub(/[ \t]+$/, "", h)
        if (h == "查询通知") {
          in_section = 1
          found = 1
        }
        next
      }
      if (in_section) {
        print line
      }
    }
    END {
      if (!found) {
        exit 3
      }
    }
  ' "$file"
}

labels=(
  "open condition: notify.event event source"
  "open condition: McpEvents capability"
  "open condition: client explicitly provides subscription MCP event capability"
  "open condition: do not open without capability"
  "open condition: do not treat as server unsupported"
  "open order: query once immediately after opening"
  "open order: scheduled polling continues while subscription is open"
  "push query: pushed parameter"
  "push query: woken parameter"
  "push query: after parameter"
  "push query: notification number from payload number"
  "push query: several events queried once"
  "push query: several events use largest number"
  "push query: after writes latest query response last"
  "push query: push number not written to after"
  "push query: push number not written to woken"
  "push query: wake message number not written to pushed"
  "push query: woken and pushed can be sent together"
  "payload: details_omitted flag"
  "payload: truncated push text"
  "payload: query result is authoritative"
  "truncated: active with truncated flag"
  "truncated: query once as usual"
  "taken-over: error code -32024"
  "taken-over: reason urn:devflow:taken-over"
  "taken-over: stop and cancel scheduled query task"
  "taken-over: tell user and do not re-register"
  "taken-over: do not resubscribe"
  "taken-over: do not treat old numbers as a new query"
  "other end: do not stop, scheduled polling continues"
  "other end: resubscription handled by client"
  "no peers: session without peers tools or reported address"
  "no peers: valid subscription is still a wake channel"
  "clear: the Claude Code subscription ends with /clear"
  "compaction: no second subscription when unsure"
  "clear or compaction: reopen only after the subscription ended or the client confirms none"
  "approval: open only when the user can approve on the spot"
  "approval: do not open after resume, clear or compaction"
)
anchors=(
  "\`notify.event\`"
  "McpEvents"
  "客户端明确提供订阅 MCP 事件的手段"
  "没有这种手段的不打开"
  "不当作服务端不支持"
  "打开订阅之后立即照常查询一次"
  "订阅开着时定时查询照常进行"
  "\`pushed\`"
  "\`woken\`"
  "\`after\`"
  "载荷的 \`number\`"
  "接连收到几个事件而只查询一次的"
  "写其中最大的编号"
  "\`after\` 只写最近一份查询应答的 \`last\`"
  "推送的编号不写进 \`after\`"
  "推送的编号也不写进 \`woken\`"
  "唤醒消息里的编号不写进 \`pushed\`"
  "同时带 \`woken\` 和 \`pushed\`"
  "\`details_omitted: true\`"
  "通知文本被截断"
  "以查询返回的为准"
  "\`truncated\` 为真的 \`active\`"
  "也照常查询一次通知"
  "\`-32024\`"
  "\`urn:devflow:taken-over\`"
  "停下，取消查询通知的定时任务"
  "告诉用户，不自己重新登记"
  "不重新订阅"
  "不把旧编号当作新查询"
  "不因此停下，定时查询照常进行"
  "重新订阅交给客户端"
  "没有 peers 工具、没有上报 peers 地址的会话"
  "打开有效的订阅仍然是唤醒通道"
  "\`/clear\` 会结束 Claude Code 的订阅"
  "拿不准订阅还在不在的，不新建第二个订阅"
  "订阅已经结束，或者客户端明确确认当前没有有效订阅的，才重新打开"
  "只在用户能当场批准时打开"
  "其他时候都不打开，包括恢复、\`/clear\` 和压缩上下文之后"
)

if [ ! -f "$skill_md" ]; then
  add_error "$skill_md: file not found"
elif notify_section=$(extract_notify_section "$skill_md"); then
  for i in "${!anchors[@]}"; do
    anchor="${anchors[$i]}"
    label="${labels[$i]}"
    if [[ "$notify_section" != *"$anchor"* ]]; then
      add_error "$skill_md: missing notify subscription anchor for $label: $anchor"
    fi
  done
else
  status=$?
  case "$status" in
    3) add_error "$skill_md: heading not found: 查询通知" ;;
    *) add_error "$skill_md: failed to read section after heading: 查询通知 (awk exited $status)" ;;
  esac
fi

if [ "${#errors[@]}" -gt 0 ]; then
  printf 'Skill notify subscription check found %d problem(s):\n' "${#errors[@]}" >&2
  printf '  %s\n' "${errors[@]}" >&2
  exit 1
fi

printf 'Skill notify subscription check passed: %s\n' "$skill_dir"

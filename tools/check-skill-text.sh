#!/usr/bin/env bash
# 检查 skill 正文与接口清单是否一致：工具名、登记错误码、各角色文件里通知和异常的种类，
# 以及正文不引用 skill 目录之外的文档。
# 用法：tools/check-skill-text.sh [skill 目录]
set -euo pipefail

usage="用法：tools/check-skill-text.sh [skill 目录]"

if [ "$#" -gt 1 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

skill_dir="${1:-skills/devflow-workflow}"
if [ ! -d "$skill_dir" ]; then
  printf '目录不存在：%s\n' "$skill_dir" >&2
  exit 2
fi

root_real=$(realpath -e -- "$skill_dir")

errors=()
add_error() {
  errors+=("$1")
}

# 工具名出自 docs/design/modules/design-session.md、docs/design/modules/design-ledger.md、
# docs/design/modules/design-notify.md、docs/design/modules/design-reconcile.md 的“外部接口契约”；
# 配置项 reconcile.rules 出自 docs/design/modules/design-host.md“配置”。
allowed_tools=(
  session.register session.rename
  ledger.create ledger.update ledger.record ledger.delete ledger.decide ledger.raise ledger.resolve ledger.show
  notify.watch
  reconcile.list reconcile.dismiss
)
declare -A allowed_tool_set=()
declare -A allowed_display_set=()
for tool in "${allowed_tools[@]}"; do
  allowed_tool_set["$tool"]=1
  allowed_display_set["${tool//./_}"]=1
done
allowed_tool_set["reconcile.rules"]=1

is_allowed_tool() {
  [ -n "${allowed_tool_set[$1]+x}" ]
}

is_allowed_display_name() {
  [ -n "${allowed_display_set[$1]+x}" ]
}

# 找表规则：取二级标题恰好等于 heading 的那一节，到下一个二级标题或文件末尾为止；
# 取这一节里的第一张 Markdown 表格，跳过表头和分隔行，对每个数据行取第一列，
# 若该列含全角冒号“：”就只取第一个“：”之前的部分，输出其中所有反引号括起的名字。
# 找不到标题以 3 退出，找到标题但该节没有表格以 4 退出。
extract_table_names() {
  local file="$1" heading="$2"
  awk -v heading="$heading" '
    BEGIN { seen = 0; found_heading = 0; found_table = 0; in_table = 0; row = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^##([ \t]|$)/) {
        if (seen) {
          if (!found_table) {
            exit 4
          }
          exit 0
        }
        h = line
        sub(/^##/, "", h)
        sub(/^[ \t]+/, "", h)
        sub(/[ \t]+$/, "", h)
        if (h == heading) {
          seen = 1
          found_heading = 1
        }
        next
      }
      if (!seen) {
        next
      }
      if (!in_table) {
        if (line ~ /^[ \t]*\|/) {
          in_table = 1
          found_table = 1
          row = 0
        }
        next
      }
      if (line !~ /^[ \t]*\|/) {
        exit 0
      }
      row++
      if (row == 1) {
        next
      }
      tmp = line
      gsub(/[|: \t-]/, "", tmp)
      if (tmp == "") {
        next
      }
      cell = line
      sub(/^[ \t]*\|/, "", cell)
      bar = index(cell, "|")
      if (bar > 0) {
        cell = substr(cell, 1, bar - 1)
      }
      colon = index(cell, "：")
      if (colon > 0) {
        cell = substr(cell, 1, colon - 1)
      }
      while (match(cell, /`[^`]+`/)) {
        print substr(cell, RSTART + 1, RLENGTH - 2)
        cell = substr(cell, RSTART + RLENGTH)
      }
    }
    END {
      if (!found_heading) {
        exit 3
      }
      if (!found_table) {
        exit 4
      }
    }
  ' "$file"
}

check_table_names() {
  local file="$1" heading="$2" label="$3"
  shift 3
  local expected=("$@")
  local names status actual name
  local -A actual_set
  local -A expected_set
  actual_set=()
  expected_set=()

  if [ ! -f "$file" ]; then
    add_error "$file：文件不存在"
    return 0
  fi

  if names=$(extract_table_names "$file" "$heading"); then
    :
  else
    status=$?
    case "$status" in
      3) add_error "$file：找不到二级标题 $heading" ;;
      4) add_error "$file：二级标题 $heading 之后没有表格" ;;
      *) add_error "$file：读取二级标题 $heading 的表格失败" ;;
    esac
    return 0
  fi

  actual=$(printf '%s\n' "$names" | sed '/^$/d' | LC_ALL=C sort -u)

  while IFS= read -r name; do
    if [ -n "$name" ]; then
      actual_set["$name"]=1
    fi
  done <<<"$actual"

  for name in "${expected[@]}"; do
    expected_set["$name"]=1
    if [ -z "${actual_set[$name]+x}" ]; then
      add_error "$file：$label缺少 $name"
    fi
  done

  while IFS= read -r name; do
    if [ -n "$name" ] && [ -z "${expected_set[$name]+x}" ]; then
      add_error "$file：$label多出 $name"
    fi
  done <<<"$actual"
}

# 取每个 mcp__devflow__<名字>（单独的前缀除外）以及以四个前缀开头的带点名字，
# 包括图上不带反引号的写法。输出行号、类型和名字，类型是 display 或 dotted。
extract_tool_names() {
  local file="$1"
  awk '
    BEGIN { prefix = "mcp__devflow__" }
    {
      line = $0
      sub(/\r$/, "", line)

      rest = line
      while (match(rest, prefix "[A-Za-z0-9_]+")) {
        print NR "\tdisplay\t" substr(rest, RSTART + length(prefix), RLENGTH - length(prefix))
        rest = substr(rest, RSTART + RLENGTH)
      }

      rest = line
      while (match(rest, /(ledger|session|notify|reconcile)\.[A-Za-z0-9_]+/)) {
        before = (RSTART > 1) ? substr(rest, RSTART - 1, 1) : ""
        if (before !~ /[A-Za-z0-9_-]/) {
          print NR "\tdotted\t" substr(rest, RSTART, RLENGTH)
        }
        rest = substr(rest, RSTART + RLENGTH)
      }
    }
  ' "$file"
}

check_tool_names() {
  local file="$1"
  local refs status line_no kind name

  if refs=$(extract_tool_names "$file"); then
    :
  else
    status=$?
    add_error "$file：读取工具名失败（awk 退出 $status）"
    return 0
  fi

  while IFS=$'\t' read -r line_no kind name; do
    if [ -z "$line_no" ]; then
      continue
    fi
    case "$kind" in
      display)
        if ! is_allowed_display_name "$name"; then
          add_error "$file：第 $line_no 行显示名 mcp__devflow__$name 不在接口清单里"
        fi
        ;;
      dotted)
        if ! is_allowed_tool "$name"; then
          add_error "$file：第 $line_no 行工具名 $name 不在接口清单里"
        fi
        ;;
    esac
  done <<<"$refs"
}

# 正文不能出现 docs/、需求编号、ADR 编号和 REF- 编号。
extract_forbidden_refs() {
  local file="$1"
  grep -nEo 'docs/|REQ-[A-Za-z0-9-]+|ADR-[A-Za-z0-9-]+|REF-[A-Za-z0-9-]+' -- "$file"
}

check_forbidden_refs() {
  local file="$1"
  local refs status result line_no match

  if refs=$(extract_forbidden_refs "$file"); then
    :
  else
    status=$?
    if [ "$status" -eq 1 ]; then
      return 0
    fi
    add_error "$file：读取禁止的引用失败（grep 退出 $status）"
    return 0
  fi

  while IFS= read -r result; do
    if [ -z "$result" ]; then
      continue
    fi
    line_no="${result%%:*}"
    match="${result#*:}"
    add_error "$file：第 $line_no 行出现禁止的引用 $match"
  done <<<"$refs"
}

extract_links() {
  local file="$1"
  awk '
    function trim(t) {
      sub(/^[ \t]+/, "", t)
      sub(/[ \t]+$/, "", t)
      return t
    }
    function clean(t,    s) {
      s = trim(t)
      if (s ~ /^<.*>/) {
        sub(/^</, "", s)
        sub(/>.*$/, "", s)
        return s
      }
      sub(/[ \t].*$/, "", s)
      return s
    }
    {
      line = $0
      sub(/\r$/, "", line)
      rest = line
      while (match(rest, /\]\([^)]*\)/)) {
        target = substr(rest, RSTART + 2, RLENGTH - 3)
        print NR "\t" clean(target)
        rest = substr(rest, RSTART + RLENGTH)
      }
      if (match(line, /^[ \t]*\[[^]]+\]:[ \t]*/)) {
        rest = substr(line, RSTART + RLENGTH)
        target = clean(rest)
        if (target != "") {
          print NR "\t" target
        }
      }
    }
  ' "$file"
}

check_relative_links() {
  local file="$1"
  local dir links status line_no target path resolved

  dir=$(dirname -- "$file")
  if links=$(extract_links "$file"); then
    :
  else
    status=$?
    add_error "$file：读取相对链接失败（awk 退出 $status）"
    return 0
  fi

  while IFS=$'\t' read -r line_no target; do
    if [ -z "$target" ]; then
      continue
    fi
    case "$target" in
      \#*)
        continue
        ;;
    esac
    if [[ "$target" =~ ^[A-Za-z][A-Za-z0-9+.-]*: ]]; then
      continue
    fi
    path="${target%%#*}"
    if [ -z "$path" ]; then
      continue
    fi
    case "$path" in
      /*)
        add_error "$file：第 $line_no 行的相对链接 $target 指向 skill 目录之外"
        continue
        ;;
    esac
    resolved=$(realpath -m -- "$dir/$path")
    if [ "$resolved" = "$root_real" ]; then
      add_error "$file：第 $line_no 行的相对链接 $target 指向 skill 目录本身"
    elif [[ "$resolved" != "$root_real"/* ]]; then
      add_error "$file：第 $line_no 行的相对链接 $target 指向 skill 目录之外"
    elif [ ! -f "$resolved" ]; then
      add_error "$file：第 $line_no 行的相对链接 $target 指向的文件不存在"
    fi
  done <<<"$links"
}

markdown_files=()
file_list=""
file_list_ok=0
status=0
if file_list=$(find "$root_real" -type f \( -name '*.md' -o -name '*.markdown' \) | LC_ALL=C sort); then
  file_list_ok=1
else
  status=$?
  add_error "查找 Markdown 文件失败（find 退出 $status）：$root_real"
fi
if [ "$file_list_ok" -eq 1 ]; then
  if [ -n "$file_list" ]; then
    mapfile -t markdown_files <<<"$file_list"
  fi
  if [ "${#markdown_files[@]}" -eq 0 ]; then
    add_error "没有找到 Markdown 文件：$root_real"
  fi
fi

for file in "${markdown_files[@]}"; do
  check_tool_names "$file"
  check_forbidden_refs "$file"
  check_relative_links "$file"
done

skill_md="$root_real/SKILL.md"
architect_md="$root_real/references/architect.md"
engineer_md="$root_real/references/engineer.md"

# 错误码出自 docs/design/modules/design-session.md“错误与失败语义”和“登记和改名的全部情况”。
check_table_names "$skill_md" "会话启动和恢复" "启动错误表" \
  not-registered name-in-use taken-over already-registered \
  no-session-key project-mismatch unknown-project unknown-session

# 通知种类出自 docs/design/modules/design-notify.md“事件与接收者”。
check_table_names "$architect_md" "收到通知" "通知表" \
  dependency-met dependency-unmet task-units-ended unit-ended issue-comment \
  pending-resolved target-ci-failed target-ci-recovered anomaly

check_table_names "$engineer_md" "收到通知" "通知表" \
  dependency-met dependency-unmet unit-landed pending-resolved anomaly

# 异常种类出自 docs/design/modules/design-reconcile.md“异常的种类”。
check_table_names "$architect_md" "收到异常" "异常表" \
  issue-unrecorded issue-closed-early issue-left-open issue-reopened \
  issue-state-mismatch ref-unrecorded target-commit-unrecorded \
  commits-after-submit landed-commit-missing dependency-never-met overdue \
  previous-mismatch commit-mismatch condition-unmet external-unreadable rules-invalid

check_table_names "$engineer_md" "收到异常" "异常表" \
  issue-left-open issue-state-mismatch ref-left-behind commits-after-submit \
  branch-missing landed-commit-missing overdue previous-mismatch \
  commit-mismatch condition-unmet

if [ "${#errors[@]}" -gt 0 ]; then
  printf 'skill 正文检查发现 %d 个问题：\n' "${#errors[@]}" >&2
  printf '  %s\n' "${errors[@]}" >&2
  exit 1
fi

printf 'skill 正文检查通过：%s\n' "$skill_dir"

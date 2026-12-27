#!/usr/bin/env bash
# Check that skill prose matches the interface lists: tool names, registered error codes,
# notification and anomaly kinds in each role file, and that prose does not reference
# documents outside the skill directory.
# Usage: tools/check-skill-text.sh [skill directory]
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
data_file="$script_dir/testdata/check-skill-text/config.tsv"
declare -A text_data=()
while IFS=$'\t' read -r key value; do
  case "$key" in
    '' | '#'*) continue ;;
  esac
  text_data["$key"]=$value
done <"$data_file"

usage="Usage: tools/check-skill-text.sh [skill directory]"

if [ "$#" -gt 1 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

skill_dir="${1:-skills/devflow-workflow}"
if [ ! -d "$skill_dir" ]; then
  printf 'Directory not found: %s\n' "$skill_dir" >&2
  exit 2
fi

root_real=$(realpath -e -- "$skill_dir")

errors=()
add_error() {
  errors+=("$1")
}

# Tool names come from the external interface contract sections of
# docs/design/modules/design-session.md, docs/design/modules/design-ledger.md,
# docs/design/modules/design-notify.md, docs/design/modules/design-reconcile.md,
# and docs/design/modules/design-train.md; the event source name notify.event comes
# from the notify.event section of docs/design/modules/design-notify.md and is not
# an MCP tool, so it is allowed as a dotted name only and has no display name;
# the config items reconcile.rules and peers.enabled come from the configuration
# section of docs/design/modules/design-host.md.
allowed_tools=(
  session.register session.rename session.handover session.retire
  ledger.create ledger.update ledger.record ledger.delete ledger.decide ledger.correct ledger.raise ledger.resolve ledger.start_wait ledger.end_wait ledger.link_agent ledger.unlink_agent ledger.show
  notify.events
  reconcile.list reconcile.dismiss
  train.status train.claim train.release train.segment train.submit train.cancel train.retry train.accept
  train.report train.sync train.pause train.resume
  train.config
)
# The only peers tools a session calls, from the session start and resume section of
# docs/design/modules/design-skill.md; no wildcard may stand for them.
allowed_peer_tools=(list_agents join_topic send_message)
declare -A allowed_tool_set=()
declare -A allowed_display_set=()
declare -A devflow_display_set=()
for tool in "${allowed_tools[@]}"; do
  allowed_tool_set["$tool"]=1
  allowed_display_set["mcp__devflow__${tool//./_}"]=1
  devflow_display_set["mcp__devflow__${tool//./_}"]=1
done
for tool in "${allowed_peer_tools[@]}"; do
  allowed_display_set["mcp__peer__$tool"]=1
done
allowed_tool_set["reconcile.rules"]=1
allowed_tool_set["peers.enabled"]=1
# notify.event is the MCP event source from design-notify.md, not a tool; keep it out
# of allowed_tools and allowed_display_set so mcp__devflow__notify_event is rejected.
allowed_tool_set["notify.event"]=1
for identifier in \
  train.enabled train.allowed-targets train.max-targets train.train-capacity \
  train.poll-interval train.failure-timeout train.submit-window-timeout train.max-concurrent-jobs \
  train.self-hosted-labels train.history-retention train.event-retention \
  train.cleanup-interval train.projects train.default-target train.github train.observe; do
  allowed_tool_set["$identifier"]=1
done

is_allowed_tool() {
  [ -n "${allowed_tool_set[$1]+x}" ]
}

is_allowed_display_name() {
  [ -n "${allowed_display_set[$1]+x}" ]
}

is_allowed_display_prefix() {
  local prefix="$1" name
  for name in "${!devflow_display_set[@]}"; do
    if [[ "$name" == "$prefix"* ]]; then
      return 0
    fi
  done
  return 1
}

# Table rule: take the section whose level-two heading is exactly heading, up to the
# next level-two heading or the end of the file; take the first Markdown table in the
# section, skip the header and separator rows, and take the first column of each data
# row; if that column contains a full-width colon, take only the part before the first
# colon, and print all names in backticks in it. A missing heading exits 3; a heading
# with no table exits 4.
extract_table_names() {
  local file="$1" heading="$2" colon="${text_data[colon]}"
  awk -v heading="$heading" -v colon="$colon" '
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
      colon_at = index(cell, colon)
      if (colon_at > 0) {
        cell = substr(cell, 1, colon_at - 1)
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
    add_error "$file: file not found"
    return 0
  fi

  if names=$(extract_table_names "$file" "$heading"); then
    :
  else
    status=$?
    case "$status" in
      3) add_error "$file: heading not found: $heading" ;;
      4) add_error "$file: no table after heading: $heading" ;;
      *) add_error "$file: failed to read table after heading: $heading" ;;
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
      add_error "$file: $label is missing $name"
    fi
  done

  while IFS= read -r name; do
    if [ -n "$name" ] && [ -z "${expected_set[$name]+x}" ]; then
      add_error "$file: $label has extra $name"
    fi
  done <<<"$actual"
}

# Extract every MCP display name mcp__<server>__<name> (except a prefix on its own),
# where the server name may contain single underscores such as mcp__peer_mcp__list_agents
# and the first double underscore after it separates server and tool,
# including a trailing * wildcard such as mcp__devflow__train_* or mcp__peer__*,
# and dotted names beginning with one of the four tool prefixes, train, peers or
# peer, including forms in diagrams without backticks; dotted names inside http(s)
# URLs are host or path parts and are skipped. Print line number, kind, and name,
# where kind is display or dotted.
extract_tool_names() {
  local file="$1"
  awk '
    {
      line = $0
      sub(/\r$/, "", line)

      rest = line
      while (match(rest, /mcp__[A-Za-z0-9-]+(_[A-Za-z0-9-]+)*__([A-Za-z0-9_]+\*?|\*)/)) {
        print NR "\tdisplay\t" substr(rest, RSTART, RLENGTH)
        rest = substr(rest, RSTART + RLENGTH)
      }

      rest = line
      gsub(/https?:\/\/[A-Za-z0-9._~:\/?#@!$&*+,;=%-]+/, " ", rest)
      while (match(rest, /(ledger|session|notify|reconcile)\.[A-Za-z0-9_]+|(train|peers?)\.[A-Za-z0-9_-]+/)) {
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
    add_error "$file: failed to read tool names (awk exited $status)"
    return 0
  fi

  while IFS=$'\t' read -r line_no kind name; do
    if [ -z "$line_no" ]; then
      continue
    fi
    case "$kind" in
      display)
        if [[ "$name" == *'*' ]]; then
          if ! is_allowed_display_prefix "${name%\*}"; then
            add_error "$file: line $line_no: display name $name is not in the interface list"
          fi
        elif ! is_allowed_display_name "$name"; then
          add_error "$file: line $line_no: display name $name is not in the interface list"
        fi
        ;;
      dotted)
        if ! is_allowed_tool "$name"; then
          add_error "$file: line $line_no: tool name $name is not in the interface list"
        fi
        ;;
    esac
  done <<<"$refs"
}

# Prose must not contain docs/, requirement ids, ADR ids, or REF- ids.
# Absolute http(s) URLs are matched as one token and skipped by the caller, so
# a link to an online repository document is allowed while a local docs/ path
# or a relative link outside the skill directory is still rejected.
extract_forbidden_refs() {
  local file="$1"
  grep -nEo 'https?://[^][()<>[:space:]]+|docs/|REQ-[A-Za-z0-9-]+|ADR-[A-Za-z0-9-]+|REF-[A-Za-z0-9-]+' -- "$file"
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
    add_error "$file: failed to read forbidden references (grep exited $status)"
    return 0
  fi

  while IFS= read -r result; do
    if [ -z "$result" ]; then
      continue
    fi
    line_no="${result%%:*}"
    match="${result#*:}"
    if [[ "$match" == http://* || "$match" == https://* ]]; then
      continue
    fi
    add_error "$file: line $line_no: forbidden reference $match"
  done <<<"$refs"
}

# The old query offset wording is obsolete; skill prose must use the latest
# notify.events response's last number instead.
extract_old_query_wording() {
  local file="$1"
  grep -nF '最后收到的编号' -- "$file"
}

check_old_query_wording() {
  local file="$1"
  local refs status result line_no

  if refs=$(extract_old_query_wording "$file"); then
    :
  else
    status=$?
    if [ "$status" -eq 1 ]; then
      return 0
    fi
    add_error "$file: failed to read old query wording (grep exited $status)"
    return 0
  fi

  while IFS= read -r result; do
    if [ -z "$result" ]; then
      continue
    fi
    line_no="${result%%:*}"
    add_error "$file: line $line_no: old query wording 最后收到的编号 is no longer allowed"
  done <<<"$refs"
}

extract_claude_worktrees() {
  local file="$1"
  grep -nF '.claude/worktrees' -- "$file"
}

check_claude_worktrees() {
  local file="$1"
  local refs status result line_no

  if refs=$(extract_claude_worktrees "$file"); then
    :
  else
    status=$?
    if [ "$status" -eq 1 ]; then
      return 0
    fi
    add_error "$file: failed to read worktree paths (grep exited $status)"
    return 0
  fi

  while IFS= read -r result; do
    if [ -z "$result" ]; then
      continue
    fi
    line_no="${result%%:*}"
    add_error "$file: line $line_no: .claude/worktrees is no longer allowed; worktrees go under .workflow/worktrees/"
  done <<<"$refs"
}

# Worktree row rule: in the section whose level-two heading is exactly heading, some
# table row has "worktree" in its first column and ".workflow/worktrees/" in its
# second column. A missing heading exits 3; a section without such a row exits 1.
check_worktree_row_in_section() {
  local file="$1" heading="$2" status

  if [ ! -f "$file" ]; then
    add_error "$file: file not found"
    return 0
  fi

  if awk -v heading="$heading" '
    BEGIN { in_section = 0; seen = 0; found = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^##([ \t]|$)/) {
        h = line
        sub(/^##/, "", h)
        sub(/^[ \t]+/, "", h)
        sub(/[ \t]+$/, "", h)
        in_section = (h == heading)
        if (in_section) {
          seen = 1
        }
        next
      }
      if (!in_section || line !~ /^[ \t]*\|/) {
        next
      }
      n = split(line, cells, "|")
      if (n >= 3 && index(cells[2], "worktree") > 0 && index(cells[3], ".workflow/worktrees/") > 0) {
        found = 1
      }
    }
    END {
      if (!seen) {
        exit 3
      }
      if (!found) {
        exit 1
      }
    }
  ' "$file"; then
    return 0
  else
    status=$?
  fi
  case "$status" in
    1) add_error "$file: $heading has no worktree row under .workflow/worktrees/" ;;
    3) add_error "$file: heading not found: $heading" ;;
    *) add_error "$file: failed to read worktree row in section: $heading (awk exited $status)" ;;
  esac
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
    add_error "$file: failed to read relative links (awk exited $status)"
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
        add_error "$file: line $line_no: relative link $target points outside the skill directory"
        continue
        ;;
    esac
    resolved=$(realpath -m -- "$dir/$path")
    if [ "$resolved" = "$root_real" ]; then
      add_error "$file: line $line_no: relative link $target points to the skill directory itself"
    elif [[ "$resolved" != "$root_real"/* ]]; then
      add_error "$file: line $line_no: relative link $target points outside the skill directory"
    elif [ ! -f "$resolved" ]; then
      add_error "$file: line $line_no: relative link $target points to a file that does not exist"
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
  add_error "failed to find Markdown files (find exited $status): $root_real"
fi
if [ "$file_list_ok" -eq 1 ]; then
  if [ -n "$file_list" ]; then
    mapfile -t markdown_files <<<"$file_list"
  fi
  if [ "${#markdown_files[@]}" -eq 0 ]; then
    add_error "no Markdown files found: $root_real"
  fi
fi

for file in "${markdown_files[@]}"; do
  check_tool_names "$file"
  check_forbidden_refs "$file"
  check_old_query_wording "$file"
  check_claude_worktrees "$file"
  check_relative_links "$file"
done

# Section rule: take the section whose level-two heading is exactly heading, up to the
# next level-two heading or the end of the file, and print every line as number, tab,
# text. A missing heading exits 3.
extract_section_lines() {
  local file="$1" heading="$2"
  awk -v heading="$heading" '
    BEGIN { seen = 0; found = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^##([ \t]|$)/) {
        if (seen) {
          exit 0
        }
        h = line
        sub(/^##/, "", h)
        sub(/^[ \t]+/, "", h)
        sub(/[ \t]+$/, "", h)
        if (h == heading) {
          seen = 1
          found = 1
        }
        next
      }
      if (seen) {
        print NR "\t" line
      }
    }
    END {
      if (!found) {
        exit 3
      }
    }
  ' "$file"
}

# The session-exit section of SKILL.md must name the tools that record and carry out the
# user's answer.
check_section_literals() {
  local file="$1" heading="$2"
  shift 2
  local lines status literal
  if [ ! -f "$file" ]; then
    add_error "$file: file not found"
    return 0
  fi
  if lines=$(extract_section_lines "$file" "$heading"); then
    :
  else
    status=$?
    case "$status" in
      3) add_error "$file: heading not found: $heading" ;;
      *) add_error "$file: failed to read section: $heading" ;;
    esac
    return 0
  fi
  for literal in "$@"; do
    if ! grep -qF -- "\`$literal\`" <<<"$lines"; then
      add_error "$file: section $heading is missing $literal"
    fi
  done
}

# The swap-architect section must hand the records over as a whole, so it must not edit
# owners one by one with ledger.update.
check_section_forbids() {
  local file="$1" heading="$2" literal="$3"
  local lines status line_no text
  if [ ! -f "$file" ]; then
    add_error "$file: file not found"
    return 0
  fi
  if lines=$(extract_section_lines "$file" "$heading"); then
    :
  else
    status=$?
    case "$status" in
      3) add_error "$file: heading not found: $heading" ;;
      *) add_error "$file: failed to read section: $heading" ;;
    esac
    return 0
  fi
  while IFS=$'\t' read -r line_no text; do
    if [ -n "$line_no" ] && [[ "$text" == *"$literal"* ]]; then
      add_error "$file: line $line_no: $literal is not allowed in section $heading"
    fi
  done <<<"$lines"
}

skill_md="$root_real/SKILL.md"
architect_md="$root_real/references/architect.md"
engineer_md="$root_real/references/engineer.md"

# Error codes come from the error and failure semantics and session registration and rename sections of docs/design/modules/design-session.md.
check_table_names "$skill_md" "${text_data[section_start]}" "startup error table" \
  not-registered name-in-use taken-over already-registered \
  no-session-key project-mismatch unknown-project unknown-session

# Wait kinds come from the ledger.start_wait section of docs/design/modules/design-ledger.md.
check_table_names "$skill_md" "${text_data[section_waits]}" "wait table" \
  answer load conflict external

# Notification kinds come from the events and recipients section of docs/design/modules/design-notify.md.
# Each role file lists the kinds sent to that role: the train notifications go to the
# owner and assignee of the segment's unit and to every owner and open-unit assignee
# of the project, so both roles receive them. submit-window-granted is sent only to
# the session that claimed the window, so it is listed only in the engineer file.
check_table_names "$architect_md" "${text_data[section_notice]}" "notification table" \
  dependency-met dependency-unmet task-units-ended unit-ended issue-comment \
  issue-comments-before pending-resolved wait-load-started target-ci-failed target-ci-recovered \
  segment-failed segment-voided segment-blocked \
  target-breakage-opened target-breakage-closed target-paused target-resumed \
  target-changed-externally target-missing target-capacity-available anomaly

check_table_names "$engineer_md" "${text_data[section_notice]}" "notification table" \
  dependency-met dependency-unmet unit-landed submit-window-granted pending-resolved \
  segment-failed segment-voided segment-blocked \
  target-breakage-opened target-breakage-closed target-paused target-resumed \
  target-changed-externally target-missing target-capacity-available anomaly

# Anomaly kinds come from the anomaly kinds section of docs/design/modules/design-reconcile.md.
check_table_names "$architect_md" "${text_data[section_anomaly]}" "anomaly table" \
  issue-unrecorded issue-closed-early issue-left-open issue-reopened \
  issue-state-mismatch ref-unrecorded ref-left-behind target-commit-unrecorded \
  commits-after-submit landed-commit-missing dependency-never-met \
  unit-start-dependency-gap unit-work-items-open \
  wait-conflict-ended wait-load-idle wait-overdue overdue \
  previous-mismatch commit-mismatch condition-unmet content-incorrect \
  approval-content-changed \
  origin-unrecorded origin-unknown origin-conflict \
  parallelism-imbalance shared-idle-prerequisite size-drift task-closeout-gate long-dependency-chain \
  external-unreadable rules-invalid notification-shelved

check_table_names "$engineer_md" "${text_data[section_anomaly]}" "anomaly table" \
  issue-left-open issue-state-mismatch ref-left-behind commits-after-submit \
  branch-missing landed-commit-missing \
  wait-conflict-ended wait-load-idle wait-overdue overdue \
  previous-mismatch commit-mismatch condition-unmet content-incorrect \
  approval-content-changed unit-work-items-open

check_worktree_row_in_section "$skill_md" "${text_data[section_locations]}"
check_section_literals "$skill_md" "${text_data[section_exit]}" ledger.resolve session.handover session.retire
check_section_forbids "$architect_md" "${text_data[section_swap_architect]}" ledger.update

if [ "${#errors[@]}" -gt 0 ]; then
  printf 'Skill text check found %d problem(s):\n' "${#errors[@]}" >&2
  printf '  %s\n' "${errors[@]}" >&2
  exit 1
fi

printf 'Skill text check passed: %s\n' "$skill_dir"

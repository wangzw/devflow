#!/usr/bin/env bash
# Counterexample tests for tools/check-skill-text.sh: copy the skill directory, break
# it in various ways, and assert that the checker fails with the expected file and
# message; the original directory and a symlink should pass.
# The temporary directory is created under .workflow/tmp/ of the checkout that contains this script, ignoring TMPDIR,
# and removed on every exit.
set -euo pipefail

script_dir=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
root=$(dirname -- "$script_dir")
check="$root/tools/check-skill-text.sh"
source_dir="$root/skills/devflow-workflow"

declare -A data=()
read_tsv() {
  local file="$1" key value
  while IFS=$'\t' read -r key value; do
    case "$key" in
      '' | '#'*) continue ;;
    esac
    data["$key"]=$value
  done <"$file"
}
read_tsv "$root/tools/testdata/check-skill-text/config.tsv"
read_tsv "$root/tools/testdata/check-skill-text/samples.tsv"
colon="${data[colon]}"

failures=0
tmp_base=$root/.workflow/tmp
mkdir -p -- "$tmp_base"
work=$(mktemp -d "$tmp_base/devflow-skill-text.XXXXXX")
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

# The copies below start from a base that satisfies the two session-exit anchors whatever
# the state of the checked-out skill: the exit section is replaced with one that names all
# three literals, and the swap-architect section loses its ledger.update lines.
drop_section() {
  local file="$1" heading="$2"
  awk -v heading="$heading" '
    /^##([ \t]|$)/ {
      h = $0
      sub(/^##[ \t]*/, "", h)
      sub(/[ \t]+$/, "", h)
      skip = (h == heading)
    }
    !skip { print }
  ' "$file" >"$file.new"
  mv -- "$file.new" "$file"
}

replace_exit_section() {
  local dir="$1" body="$2"
  drop_section "$dir/SKILL.md" "${data[section_exit]}"
  printf '\n## %s\n\n%s\n' "${data[section_exit]}" "$body" >>"$dir/SKILL.md"
}

base_dir="$work/base"
cp -a -- "$source_dir" "$base_dir"
replace_exit_section "$base_dir" "${data[exit_section_all]}"
awk -v heading="${data[section_swap_architect]}" '
  /^##([ \t]|$)/ {
    h = $0
    sub(/^##[ \t]*/, "", h)
    sub(/[ \t]+$/, "", h)
    in_section = (h == heading)
  }
  in_section { gsub(/`ledger\.update`/, "`ledger.show`") }
  { print }
' "$base_dir/references/architect.md" >"$base_dir/references/architect.md.new"
mv -- "$base_dir/references/architect.md.new" "$base_dir/references/architect.md"

if ! baseline_output=$("$check" "$base_dir" 2>&1); then
  echo "The base directory should pass, but failed:" >&2
  printf '%s\n' "$baseline_output" >&2
  exit 1
fi

source_link="$work/source-link"
ln -s -- "$base_dir" "$source_link"
if ! link_output=$("$check" "$source_link" 2>&1); then
  echo "The base directory through a symlink should pass, but failed:" >&2
  printf '%s\n' "$link_output" >&2
  exit 1
fi

case_dir=""
tick="\`"

new_case() {
  case_dir="$work/$1"
  cp -a -- "$base_dir" "$case_dir"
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
    echo "Case $label should fail but passed" >&2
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
    echo "Case $label output is missing the expected file and error: $expected_file / $expected_text" >&2
    printf '%s\n' "$output" >&2
    failures=$((failures + 1))
  fi
}

new_case tool-name
sed -i "s/${tick}ledger\.show${tick}/${tick}ledger.shwo${tick}/g" "$case_dir/SKILL.md"
expect_failure "misspelled tool name in backticks" "$case_dir/SKILL.md" "tool name ledger.shwo is not in the interface list"

new_case unknown-notify-tool
sed -i "s/${tick}notify\.events${tick}/${tick}notify.plain${tick}/g" "$case_dir/SKILL.md"
expect_failure "unknown notify tool" "$case_dir/SKILL.md" "tool name notify.plain is not in the interface list"

new_case notify-event-source
printf '\n%s\n' "${tick}notify.event${tick}" >> "$case_dir/SKILL.md"
if ! notify_event_output=$("$check" "$case_dir" 2>&1); then
  echo "Case notify-event-source should pass but failed:" >&2
  printf '%s\n' "$notify_event_output" >&2
  failures=$((failures + 1))
fi

new_case notify-event-display-name
printf '\n%s\n' "${tick}mcp__devflow__notify_event${tick}" >> "$case_dir/SKILL.md"
expect_failure "notify.event display name" "$case_dir/SKILL.md" "display name mcp__devflow__notify_event is not in the interface list"

new_case removed-notify-tool
sed -i "s/${tick}notify\.events${tick}/${tick}notify.list${tick}/g" "$case_dir/SKILL.md"
expect_failure "removed notify.list tool" "$case_dir/SKILL.md" "tool name notify.list is not in the interface list"

new_case engineer-tool-name
sed -i "s/${tick}notify\.events${tick}/${tick}notify.evnets${tick}/g" "$case_dir/references/engineer.md"
expect_failure "misspelled tool name in engineer file" "$case_dir/references/engineer.md" "tool name notify.evnets is not in the interface list"

new_case removed-train-events-tool
sed -i "s/${tick}train\.segment${tick}/${tick}train.events${tick}/g" "$case_dir/references/engineer.md"
expect_failure "removed train.events tool" "$case_dir/references/engineer.md" "tool name train.events is not in the interface list"

new_case removed-train-event-source
printf '\n%s\n' "${tick}train.event${tick} ${tick}train.watch${tick}" >> "$case_dir/SKILL.md"
expect_failure "removed train.event source" "$case_dir/SKILL.md" "tool name train.event is not in the interface list"
expect_failure "removed train.watch route" "$case_dir/SKILL.md" "tool name train.watch is not in the interface list"

new_case display-name
sed -i 's/mcp__devflow__ledger_record/mcp__devflow__ledger_recrod/g' "$case_dir/SKILL.md"
expect_failure "misspelled display name" "$case_dir/SKILL.md" "display name mcp__devflow__ledger_recrod is not in the interface list"

new_case train-display-name
sed -i 's/mcp__devflow__train_status/mcp__devflow__train_stauts/g' "$case_dir/SKILL.md"
expect_failure "misspelled train display name" "$case_dir/SKILL.md" "display name mcp__devflow__train_stauts is not in the interface list"

new_case train-tool-name
sed -i "s/${tick}train\.status${tick}/${tick}train.stauts${tick}/g" "$case_dir/SKILL.md"
expect_failure "misspelled train tool name" "$case_dir/SKILL.md" "tool name train.stauts is not in the interface list"

new_case peer-display-name
sed -i 's/mcp__peer__list_agents/mcp__peer__list_agent/g' "$case_dir/references/setup.md"
expect_failure "misspelled peers display name" "$case_dir/references/setup.md" "display name mcp__peer__list_agent is not in the interface list"

new_case peer-server-name
sed -i 's/mcp__peer__join_topic/mcp__peers__join_topic/g' "$case_dir/references/setup.md"
expect_failure "peers display name with a wrong server name" "$case_dir/references/setup.md" "display name mcp__peers__join_topic is not in the interface list"

new_case peer-other-tool
printf '\n%s\n' "${tick}mcp__peer__send_file${tick} ${tick}mcp__peer__*${tick}" >> "$case_dir/SKILL.md"
expect_failure "peers tool a session does not call" "$case_dir/SKILL.md" "display name mcp__peer__send_file is not in the interface list"
expect_failure "peers display name wildcard" "$case_dir/SKILL.md" "display name mcp__peer__* is not in the interface list"

new_case peer-server-underscore
printf '\n%s\n' "${tick}mcp__peer_mcp__list_agents${tick} ${tick}mcp__peer_mcp__*${tick}" >> "$case_dir/SKILL.md"
expect_failure "server name with an underscore" "$case_dir/SKILL.md" "display name mcp__peer_mcp__list_agents is not in the interface list"
expect_failure "wildcard after a server name with an underscore" "$case_dir/SKILL.md" "display name mcp__peer_mcp__* is not in the interface list"

new_case peers-config-item
sed -i "s/${tick}peers\.enabled${tick}/${tick}peers.enable${tick}/g" "$case_dir/references/setup.md"
expect_failure "misspelled peers.enabled config item" "$case_dir/references/setup.md" "tool name peers.enable is not in the interface list"

new_case peer-config-item
sed -i "s/${tick}peers\.enabled${tick}/${tick}peer.enabled${tick}/g" "$case_dir/references/setup.md"
expect_failure "peers.enabled config item with a singular section" "$case_dir/references/setup.md" "tool name peer.enabled is not in the interface list"

new_case peers-url-allowed
printf '\n%s\n' "${data[peers_url]}" >> "$case_dir/SKILL.md"
if ! peers_url_output=$("$check" "$case_dir" 2>&1); then
  echo "Case peers-url-allowed should pass but failed:" >&2
  printf '%s\n' "$peers_url_output" >&2
  failures=$((failures + 1))
fi

new_case peers-url-then-config-item
printf '\n%s\n' "${data[peers_url]}" >> "$case_dir/SKILL.md"
sed -i "s/${tick}peers\.enabled${tick}/${tick}peers.enable${tick}/g" "$case_dir/SKILL.md"
expect_failure "misspelled config item after a URL on the same line" "$case_dir/SKILL.md" "tool name peers.enable is not in the interface list"

new_case allowed-correct-tool
printf '\n%s %s\n' "\`ledger.correct\`" "\`mcp__devflow__ledger_correct\`" >> "$case_dir/SKILL.md"
if ! allowed_output=$("$check" "$case_dir" 2>&1); then
  echo "Case allowed-correct-tool should pass but failed:" >&2
  printf '%s\n' "$allowed_output" >&2
  failures=$((failures + 1))
fi

new_case diagram-name
sed -i 's/A->>D: ledger\.create/A->>D: ledger.creat/' "$case_dir/SKILL.md"
expect_failure "misspelled tool name in diagram without backticks" "$case_dir/SKILL.md" "tool name ledger.creat is not in the interface list"

new_case notification-row
sed -i "/^|[[:space:]]*${tick}unit-ended${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted notification row in architect file" "$case_dir/references/architect.md" "notification table is missing unit-ended"

new_case architect-wait-load-started-row
sed -i "/^|[[:space:]]*${tick}wait-load-started${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted wait-load-started row in architect file" "$case_dir/references/architect.md" "notification table is missing wait-load-started"

new_case wait-row
sed -i "/^|[[:space:]]*${tick}load${tick}[[:space:]]*|/d" "$case_dir/SKILL.md"
expect_failure "deleted wait row in skill file" "$case_dir/SKILL.md" "wait table is missing load"

new_case engineer-notification-row
sed -i "/^|[[:space:]]*${tick}unit-landed${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted notification row in engineer file" "$case_dir/references/engineer.md" "notification table is missing unit-landed"

new_case engineer-train-notification-row
sed -i "/^|[[:space:]]*${tick}segment-blocked${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted train notification row in engineer file" "$case_dir/references/engineer.md" "notification table is missing segment-blocked"

new_case architect-train-notification-row
sed -i "/^|[[:space:]]*${tick}target-capacity-available${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted train notification row in architect file" "$case_dir/references/architect.md" "notification table is missing target-capacity-available"

new_case architect-comments-before-row
sed -i "/^|[[:space:]]*${tick}issue-comments-before${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted issue-comments-before row in architect file" "$case_dir/references/architect.md" "notification table is missing issue-comments-before"

new_case engineer-extra-notification-row
sed -i "s/^|[[:space:]]*${tick}unit-landed${tick}${colon}/| ${tick}issue-comments-before${tick}${colon}/" "$case_dir/references/engineer.md"
expect_failure "notification row for a kind the engineer does not receive" "$case_dir/references/engineer.md" "notification table has extra issue-comments-before"

new_case anomaly-row
sed -i "/^|[[:space:]]*${tick}branch-missing${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted anomaly row in engineer file" "$case_dir/references/engineer.md" "anomaly table is missing branch-missing"

new_case architect-anomaly-row
sed -i "/^|[[:space:]]*${tick}external-unreadable${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing external-unreadable"

new_case architect-shelved-anomaly-row
sed -i "/^|[[:space:]]*${tick}notification-shelved${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted notification-shelved anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing notification-shelved"

new_case architect-origin-unrecorded-anomaly-row
sed -i "/^|[[:space:]]*${tick}origin-unrecorded${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted origin-unrecorded anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing origin-unrecorded"

new_case architect-origin-unknown-anomaly-row
sed -i "/^|[[:space:]]*${tick}origin-unknown${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted origin-unknown anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing origin-unknown"

new_case architect-origin-conflict-anomaly-row
sed -i "/^|[[:space:]]*${tick}origin-conflict${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted origin-conflict anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing origin-conflict"

new_case engineer-content-anomaly-row
sed -i "/^|[[:space:]]*${tick}content-incorrect${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted content anomaly row in engineer file" "$case_dir/references/engineer.md" "anomaly table is missing content-incorrect"

new_case architect-content-anomaly-row
sed -i "/^|[[:space:]]*${tick}content-incorrect${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted content anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing content-incorrect"

new_case architect-wait-conflict-ended-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-conflict-ended${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted wait-conflict-ended anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing wait-conflict-ended"

new_case architect-wait-load-idle-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-load-idle${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted wait-load-idle anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing wait-load-idle"

new_case architect-wait-overdue-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-overdue${tick}${colon}/d" "$case_dir/references/architect.md"
expect_failure "deleted wait-overdue anomaly row in architect file" "$case_dir/references/architect.md" "anomaly table is missing wait-overdue"

new_case engineer-wait-conflict-ended-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-conflict-ended${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted wait-conflict-ended anomaly row in engineer file" "$case_dir/references/engineer.md" "anomaly table is missing wait-conflict-ended"

new_case engineer-wait-load-idle-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-load-idle${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted wait-load-idle anomaly row in engineer file" "$case_dir/references/engineer.md" "anomaly table is missing wait-load-idle"

new_case engineer-wait-overdue-anomaly-row
sed -i "/^|[[:space:]]*${tick}wait-overdue${tick}${colon}/d" "$case_dir/references/engineer.md"
expect_failure "deleted wait-overdue anomaly row in engineer file" "$case_dir/references/engineer.md" "anomaly table is missing wait-overdue"

new_case docs-text
printf '\n%s\n' "${data[docs_text]}" >> "$case_dir/SKILL.md"
expect_failure "docs/ text without a link" "$case_dir/SKILL.md" "forbidden reference docs/"

new_case docs-link
printf '\n%s\n' "${data[docs_link]}" >> "$case_dir/SKILL.md"
expect_failure "relative link to docs" "$case_dir/SKILL.md" "../docs/design/modules/design-skill.md points outside the skill directory"

new_case docs-url-allowed
printf '\n%s\n' "${data[docs_url]}" >> "$case_dir/SKILL.md"
if ! docs_url_output=$("$check" "$case_dir" 2>&1); then
  echo "Case docs-url-allowed should pass but failed:" >&2
  printf '%s\n' "$docs_url_output" >&2
  failures=$((failures + 1))
fi

new_case outside-link
printf '\n%s\n' "${data[outside_link]}" >> "$case_dir/SKILL.md"
expect_failure "relative link outside the skill directory without docs/" "$case_dir/SKILL.md" "../design/modules/design-skill.md points outside the skill directory"

new_case absolute-link
printf '\n%s\n' "${data[absolute_link]}" >> "$case_dir/SKILL.md"
expect_failure "absolute path link" "$case_dir/SKILL.md" "relative link /etc/hosts points outside the skill directory"

new_case missing-link
printf '\n%s\n' "${data[missing_link]}" >> "$case_dir/SKILL.md"
expect_failure "link to missing file inside the directory" "$case_dir/SKILL.md" "references/does-not-exist.md points to a file that does not exist"

new_case req-ref
printf '\n%s\n' "${data[req_ref]}" >> "$case_dir/SKILL.md"
expect_failure "requirement id REQ-" "$case_dir/SKILL.md" "forbidden reference REQ-workflow-001"

new_case adr-ref
printf '\n%s\n' "${data[adr_ref]}" >> "$case_dir/SKILL.md"
expect_failure "ADR id" "$case_dir/SKILL.md" "forbidden reference ADR-0001"

new_case ref-ref
printf '\n%s\n' "${data[ref_ref]}" >> "$case_dir/SKILL.md"
expect_failure "REF id" "$case_dir/SKILL.md" "forbidden reference REF-design-1"

new_case error-code
sed -i "s/${tick}not-registered${tick}/${tick}not-registerd${tick}/g" "$case_dir/SKILL.md"
expect_failure "misspelled error code (extra)" "$case_dir/SKILL.md" "startup error table has extra not-registerd"
expect_failure "misspelled error code (missing)" "$case_dir/SKILL.md" "startup error table is missing not-registered"

new_case anomaly-heading
sed -i "s/^## ${data[section_anomaly]}$/## ${data[anomaly_heading_changed]}/" "$case_dir/references/engineer.md"
expect_failure "renamed anomaly heading" "$case_dir/references/engineer.md" "heading not found: ${data[section_anomaly]}"

new_case anomaly-no-table
awk -v heading="## ${data[section_anomaly]}" '
  $0 == heading { skip = 1; print; next }
  skip && /^## / { skip = 0 }
  !skip { print }
' "$case_dir/references/architect.md" > "$case_dir/references/architect.md.new"
mv -- "$case_dir/references/architect.md.new" "$case_dir/references/architect.md"
expect_failure "no table after heading" "$case_dir/references/architect.md" "no table after heading: ${data[section_anomaly]}"

new_case old-query-wording
printf '%s\n' "查询通知时 after 写最后收到的编号。" >> "$case_dir/SKILL.md"
old_query_line=$(grep -nF '最后收到的编号' "$case_dir/SKILL.md" | head -n 1 | cut -d: -f1)
expect_failure "old query wording in SKILL.md" "$case_dir/SKILL.md" "line $old_query_line: old query wording 最后收到的编号 is no longer allowed"

locations_heading="${data[section_locations]}"

insert_worktree_row() {
  local file="$1" row="$2"
  awk -v heading="## $locations_heading" -v row="$row" '
    /^## / { in_section = ($0 == heading) }
    { print }
    in_section && !done && /^\|[-| ]+\|$/ { print row; done = 1 }
  ' "$file" >"$file.new"
  mv -- "$file.new" "$file"
  if ! grep -qxF -- "$row" "$file"; then
    echo "Could not insert the worktree row into $file" >&2
    failures=$((failures + 1))
  fi
}

strip_worktree_rows() {
  sed -i '/^|[^|]*worktree[^|]*|[^|]*\.workflow\/worktrees\//d' "$1"
}

new_case claude-worktrees-path
printf '\n%s\n' "${data[claude_worktrees_line]}" >> "$case_dir/references/engineer.md"
claude_worktrees_line_no=$(grep -nF '.claude/worktrees' "$case_dir/references/engineer.md" | tail -n 1 | cut -d: -f1)
expect_failure "role file mentions .claude/worktrees" "$case_dir/references/engineer.md" "line $claude_worktrees_line_no: .claude/worktrees is no longer allowed; worktrees go under .workflow/worktrees/"

new_case worktree-row-missing
insert_worktree_row "$case_dir/SKILL.md" "${data[worktree_row]}"
strip_worktree_rows "$case_dir/SKILL.md"
expect_failure "no worktree row in the working file location table" "$case_dir/SKILL.md" "$locations_heading has no worktree row under .workflow/worktrees/"

new_case worktree-row-other-section
strip_worktree_rows "$case_dir/SKILL.md"
printf '\n%s\n\n%s\n' "${data[other_section_heading]}" "${data[worktree_row]}" >> "$case_dir/SKILL.md"
expect_failure "worktree row in another section" "$case_dir/SKILL.md" "$locations_heading has no worktree row under .workflow/worktrees/"

new_case worktree-row-wrong-path
strip_worktree_rows "$case_dir/SKILL.md"
insert_worktree_row "$case_dir/SKILL.md" "${data[worktree_row_wrong_path]}"
expect_failure "worktree row whose location is not under .workflow/worktrees/" "$case_dir/SKILL.md" "$locations_heading has no worktree row under .workflow/worktrees/"

new_case worktree-location-ok
find "$case_dir" -type f -name '*.md' -exec sed -i 's#\.claude/worktrees#.workflow/worktrees#g' {} +
strip_worktree_rows "$case_dir/SKILL.md"
insert_worktree_row "$case_dir/SKILL.md" "${data[worktree_row]}"
if ! worktree_ok_output=$("$check" "$case_dir" 2>&1); then
  echo "Case worktree-location-ok should pass but failed:" >&2
  printf '%s\n' "$worktree_ok_output" >&2
  failures=$((failures + 1))
fi

new_case symlink-target
printf '\n%s\n' "${data[docs_text]}" >> "$case_dir/SKILL.md"
symlink_case="$work/symlink-case"
ln -s -- "$case_dir" "$symlink_case"
expect_failure "directory passed through a symlink" "$case_dir/SKILL.md" "forbidden reference docs/" "$symlink_case"

new_case exit-tools-allowed
printf '\n%s\n' "${data[handover_tools]}" >> "$case_dir/references/architect.md"
if ! exit_tools_output=$("$check" "$case_dir" 2>&1); then
  echo "Case exit-tools-allowed should pass but failed:" >&2
  printf '%s\n' "$exit_tools_output" >&2
  failures=$((failures + 1))
fi

new_case exit-tool-misspelled
printf '\n%s\n' "${data[handover_tool_misspelled]}" >> "$case_dir/references/architect.md"
expect_failure "misspelled session.handover" "$case_dir/references/architect.md" "tool name session.hand_over is not in the interface list"

new_case exit-section-missing
drop_section "$case_dir/SKILL.md" "${data[section_exit]}"
expect_failure "SKILL.md without the session-exit section" "$case_dir/SKILL.md" "heading not found: ${data[section_exit]}"

new_case exit-section-no-retire
replace_exit_section "$case_dir" "${data[exit_section_no_retire]}"
expect_failure "session-exit section without session.retire" "$case_dir/SKILL.md" "section ${data[section_exit]} is missing session.retire"

new_case exit-section-no-resolve
replace_exit_section "$case_dir" "${data[exit_section_no_resolve]}"
expect_failure "session-exit section without ledger.resolve" "$case_dir/SKILL.md" "section ${data[section_exit]} is missing ledger.resolve"

new_case exit-section-no-handover
replace_exit_section "$case_dir" "${data[exit_section_no_handover]}"
expect_failure "session-exit section without session.handover" "$case_dir/SKILL.md" "section ${data[section_exit]} is missing session.handover"

new_case exit-section-complete
replace_exit_section "$case_dir" "${data[exit_section_all]}"
if ! exit_complete_output=$("$check" "$case_dir" 2>&1); then
  echo "Case exit-section-complete should pass but failed:" >&2
  printf '%s\n' "$exit_complete_output" >&2
  failures=$((failures + 1))
fi

new_case swap-architect-update
swap_line=$(grep -n "^## ${data[section_swap_architect]}$" "$case_dir/references/architect.md" | cut -d: -f1)
sed -i "${swap_line}a\\
${data[swap_owner_line]}" "$case_dir/references/architect.md"
expect_failure "ledger.update in the swap-architect section" "$case_dir/references/architect.md" "line $((swap_line + 1)): ledger.update is not allowed in section ${data[section_swap_architect]}"

new_case swap-architect-update-elsewhere
other_line=$(grep -n "^## ${data[section_withdraw]}$" "$case_dir/references/architect.md" | cut -d: -f1)
sed -i "${other_line}a\\
${data[swap_owner_line]}" "$case_dir/references/architect.md"
if ! elsewhere_output=$("$check" "$case_dir" 2>&1); then
  echo "Case swap-architect-update-elsewhere should pass but failed:" >&2
  printf '%s\n' "$elsewhere_output" >&2
  failures=$((failures + 1))
fi

new_case swap-architect-section-missing
drop_section "$case_dir/references/architect.md" "${data[section_swap_architect]}"
expect_failure "architect file without the swap-architect section" "$case_dir/references/architect.md" "heading not found: ${data[section_swap_architect]}"

if [ "$(id -u)" -ne 0 ]; then
  new_case unreadable
  if chmod 000 "$case_dir/references/setup.md"; then
    expect_failure "unreadable file (grep exits 2)" "$case_dir/references/setup.md" "failed to read forbidden references (grep exited 2)"
    expect_failure "unreadable file (awk fails)" "$case_dir/references/setup.md" "failed to read tool names (awk exited 2)"
  fi
fi

empty_dir="$work/no-markdown"
mkdir -- "$empty_dir"
expect_failure "directory has no Markdown files" "$empty_dir" "no Markdown files found" "$empty_dir"

if [ "$failures" -ne 0 ]; then
  echo "$failures counterexample(s) did not behave as expected." >&2
  exit 1
fi

echo "All counterexample tests for the skill text check passed."

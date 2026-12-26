#!/usr/bin/env bash
# A stand-in for the claude command, for the mechanical tests only. It draws
# the screens the watcher looks for and obeys one-word lines typed into it:
#   dialog    show a question dialog instead of the usual footer
#   normal    go back to the usual screen
#   agents    show the list of running subagents that replaces the footer
#   tasks     show a long list of background tasks below the footer, no "main" row
#   tasks-dialog  the same list with the text of a dialog below it
#   tasks-more    the same list with a folded "↓ 1 more" row in the middle, and a "main" row
#   limit     show a usage limit notice with the input box and the usual footer
#   limit-old show the limit notice above the input box while the session works
#   login     show an expired login notice above the input box
#   exit N    exit with status N
# It also leaves a transcript with the session title, as claude does, so that
# resuming by title can be tested. It never talks to a model. The system prompt
# text it was given, from --append-system-prompt and from the file named by
# --append-system-prompt-file, is saved as <title>.prompt.txt beside the
# transcript.
set -u

name=
resume=
mode="auto mode on"
flags=
prompt=
prev=
for arg in "$@"; do
  case "$prev" in
    --name | -n) name=$arg ;;
    --resume | -r) resume=$arg ;;
    --model) flags="$flags model=$arg" ;;
    --append-system-prompt) prompt=$prompt$arg$'\n' ;;
    --append-system-prompt-file) prompt=$prompt$(cat -- "$arg")$'\n' ;;
  esac
  case "$arg" in
    --dangerously-skip-permissions) mode="bypass permissions on"; flags="$flags skip-permissions" ;;
    --permission-mode) flags="$flags permission-mode" ;;
    --append-system-prompt-file) flags="$flags prompt-file" ;;
    --append-system-prompt) flags="$flags prompt-inline" ;;
    --settings) flags="$flags settings" ;;
  esac
  prev=$arg
done

dir=${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$(printf '%s' "$PWD" | sed 's/[^A-Za-z0-9]/-/g')
mkdir -p "$dir"
printf '%s' "$prompt" > "$dir/$name.prompt.txt"
if [ -n "$resume" ]; then
  id=$resume
  state="resumed $resume"
else
  id=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  state="new session"
fi
printf '{"type":"custom-title","customTitle":"%s"}\n' "$name" >> "$dir/$id.jsonl"

draw_normal() {
  clear
  printf 'fake claude: %s, title %s\nflags:%s\n\n> \n\n  ⏵⏵ %s (shift+tab to cycle)\n' "$state" "$name" "$flags" "$mode"
}
draw_dialog() {
  clear
  printf 'fake claude: %s, title %s\n\n ☐ Push\n\n May I push the branch?\n\n ❯ 1. Yes\n   2. No\n\n Enter to select · ↑/↓ to navigate · Esc to cancel\n' "$state" "$name"
}

draw_agents() {
  clear
  printf 'fake claude: %s, title %s\n\n> \n\n  ↑/↓ to select\n\n❯ ● main\n  ◯ general-purpose  reading a file   1m 2s\n' "$state" "$name"
}

draw_tasks() {
  clear
  printf 'fake claude: %s, title %s\n\n> \n\n  ⏵⏵ bypass permissions on · 25 background tasks · esc to interrupt · ↓ to manage\n' "$state" "$name"
  for i in $(seq 1 25); do printf '  ◯ unit-work-items-%d  running   %dm\n' "$i" "$i"; done
}
draw_tasks_dialog() {
  draw_tasks
  printf '\n May I push the branch?\n\n ❯ 1. Yes\n   2. No\n'
}

draw_tasks_more() {
  clear
  printf 'fake claude: %s, title %s\n\n> \n\n  ⏵⏵ bypass permissions on · 21 background tasks · esc to interrupt · ↓ to manage\n' "$state" "$name"
  printf '  ● main\n'
  for i in $(seq 1 5); do printf '  ◯ general-purpose  reading a file   %dm\n' "$i"; done
  printf '  ↓ 1 more\n'
  for i in $(seq 1 20); do printf '  ◯ unit-work-items-%d  running   %dm\n' "$i" "$i"; done
}

draw_limit() {
  clear
  printf 'fake claude: %s, title %s\n\n' "$state" "$name"
  printf "You've hit your 5-hour limit · resets 5:50pm (Asia/Shanghai)\n"
  printf '∷ Usage limit reached · set to continue automatically at 5:50pm\n\n'
  printf '────────────────────────────────────────────────\n'
  printf '❯ \n'
  printf '────────────────────────────────────────────────\n'
  printf '⚠ Usage limit reached · limit resets 5:50pm · clau.de/wrap-up\n'
  printf 'Continuing automatically at 5:50pm · esc to cancel\n\n'
  printf '  ⏵⏵ %s (shift+tab to cycle)\n' "$mode"
}
draw_limit_old() {
  clear
  printf 'fake claude: %s, title %s\n\n' "$state" "$name"
  printf "You've hit your 5-hour limit · resets 5:50pm (Asia/Shanghai)\n"
  printf '∷ Usage limit reached · set to continue automatically at 5:50pm\n\n'
  printf '────────────────────────────────────────────────\n'
  printf '❯ \n'
  printf '────────────────────────────────────────────────\n'
  printf '  ⏵⏵ %s · esc to interrupt (shift+tab to cycle)\n' "$mode"
}
draw_login() {
  clear
  printf 'fake claude: %s, title %s\n\n' "$state" "$name"
  printf 'Please run /login to sign in again.\n\n'
  printf '────────────────────────────────────────────────\n'
  printf '❯ \n'
  printf '────────────────────────────────────────────────\n\n'
  printf '  ⏵⏵ %s (shift+tab to cycle)\n' "$mode"
}

draw_normal
while IFS= read -r line; do
  case "$line" in
    dialog) draw_dialog ;;
    normal) draw_normal ;;
    agents) draw_agents ;;
    tasks) draw_tasks ;;
    tasks-dialog) draw_tasks_dialog ;;
    tasks-more) draw_tasks_more ;;
    limit) draw_limit ;;
    limit-old) draw_limit_old ;;
    login) draw_login ;;
    exit\ *) exit "${line#exit }" ;;
    *) draw_normal ;;
  esac
done

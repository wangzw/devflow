#!/usr/bin/env bash
# 文字是中文，弯引号是有意写的；紧跟中文的变量要写成 ${名字}，否则 bash 3.2 会把后面的字当成变量名
# shellcheck disable=SC1111
set -euo pipefail

usage() {
  cat <<'EOF'
用法：
  cr.sh <角色> --name <会话名> [claude 的其他参数]              新启动
  cr.sh <角色> --resume [会话名或会话编号] [claude 的其他参数]  恢复

在当前目录启动或恢复一个 devflow-workflow 会话。角色是 architect 或 engineer。

会话名不限写法，例如 architect-a、engineer-1，在本机不能重复。
恢复时在原来启动它的目录里执行；不写会话名，或者名字不唯一时，从列表里选。
恢复时另写 --name，会话就换成新的名字。

环境变量：
  DEVFLOW_URL  devflow 服务的地址，缺省是 http://127.0.0.1:40700
  CR_CLAUDE    要执行的 claude 命令或路径，不含参数，缺省是 claude
EOF
}

die() {
  echo "cr.sh: $1" >&2
  exit "${2:-2}"
}

role=${1:-}
case "$role" in
  -h | --help)
    usage
    exit 0
    ;;
  architect | engineer) shift ;;
  '')
    usage >&2
    exit 2
    ;;
  *) die "没有角色 ${role}，只有 architect 和 engineer" ;;
esac

name=
named=0
resumed=0
forked=0
expect_name=0
for arg in "$@"; do
  if [ "$expect_name" -eq 1 ]; then
    name=$arg
    expect_name=0
    continue
  fi
  case "$arg" in
    --) die "参数里不能有 --，开场的话由脚本给出" ;;
    -n | --name)
      named=1
      expect_name=1
      ;;
    --name=*)
      named=1
      name=${arg#--name=}
      ;;
    -r | --resume | --resume=*) resumed=1 ;;
    --fork-session) forked=1 ;;
    -c | --continue) die "不支持 ${arg}，它不分角色；用 --resume 恢复指定的会话" ;;
  esac
done

if [ "$named" -eq 0 ] && [ "$resumed" -eq 0 ]; then
  die "新启动要用 --name 写会话名，例如 cr.sh $role --name $role-1；恢复用 --resume"
fi
if [ "$named" -eq 1 ]; then
  case "$name" in
    '' | -*) die "--name 后面没有写会话名" ;;
  esac
fi

script=$(readlink -f -- "${BASH_SOURCE[0]}")
skill_dir=$(dirname -- "$(dirname -- "$script")")
for file in SKILL.md "references/$role.md" assets/mcp.json; do
  [ -f "$skill_dir/$file" ] || die "找不到 $skill_dir/${file}，devflow-workflow skill 没有装完整" 1
done

DEVFLOW_SESSION=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
DEVFLOW_URL=${DEVFLOW_URL:-http://127.0.0.1:40700}
DEVFLOW_URL=${DEVFLOW_URL%/}
export DEVFLOW_SESSION DEVFLOW_URL

if ! curl --silent --fail --noproxy '*' --max-time 5 --output /dev/null "$DEVFLOW_URL/health"; then
  die "devflow 服务没有应答（${DEVFLOW_URL}）。先启动服务，再执行一次" 1
fi

prompt="你是这个项目的 ${role}，按 devflow-workflow skill 工作。每次启动、恢复、清空和压缩上下文之后，先从头读完 $skill_dir/SKILL.md 和 $skill_dir/references/$role.md，再做别的事。收到定时查询通知的提示时，按 SKILL.md 的“查询通知”处理。"

if [ "$resumed" -eq 1 ] && [ "$forked" -eq 0 ]; then
  prompt="${prompt}这个会话是恢复的，启动之后第一次登记会话名时，takeover 写 true。"
  opening="这是恢复的会话。按 SKILL.md 的“会话启动和恢复”做，然后继续轮到你处理的工作。"
else
  opening="这是新会话。按 SKILL.md 的“会话启动和恢复”做。"
fi

# --mcp-config 接受多个值，后面必须紧跟另一个选项；开场的话放在最后，用 -- 隔开
exec "${CR_CLAUDE:-claude}" \
  --mcp-config "$skill_dir/assets/mcp.json" \
  --settings '{"permissions": {"allow": ["mcp__devflow"]}}' \
  --append-system-prompt "$prompt" \
  "$@" \
  -- "$opening"

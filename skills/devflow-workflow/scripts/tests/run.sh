#!/usr/bin/env bash
# cr.sh 的测试：用替身代替 claude，记下它得到的环境变量和参数。
# 用法：bash 执行本文件。需要 curl 和 python3。临时目录留在 /tmp。
set -uo pipefail

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
cr=$here/../cr.sh
work=$(mktemp -d /tmp/devflow-cr-test.XXXXXX)
work=$(CDPATH='' cd -- "$work" && pwd -P)
passed=0
failed=0

# 替身：把 DEVFLOW_ 开头的环境变量、每个参数各写一行，参数里的换行不会出现
cat >"$work/claude" <<'EOF'
#!/usr/bin/env bash
{
  env | grep -E '^DEVFLOW_[A-Z]+='
  for arg in "$@"; do printf 'arg:%s\n' "$arg"; done
} >"$CR_TEST_OUT"
EOF
chmod +x "$work/claude"

# 只对 /health 返回 200 的服务，端口由系统分配
cat >"$work/health.py" <<'EOF'
import http.server, sys
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200 if self.path == "/health" else 404)
        self.end_headers()
    def log_message(self, *args):
        pass
server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(sys.argv[1], "w") as out:
    out.write(str(server.server_port))
server.serve_forever()
EOF
python3 -I "$work/health.py" "$work/port" &
server=$!
trap 'kill "$server" 2>/dev/null' EXIT
for _ in $(seq 50); do
  [ -s "$work/port" ] && break
  sleep 0.1
done
url=http://127.0.0.1:$(cat "$work/port")

# run <目录> <参数…>：在目录里执行 cr.sh，结果放进 status、err 和 $work/out.<序号>
count=0
run() {
  local dir=$1
  shift
  count=$((count + 1))
  out=$work/out.$count
  err=$(CDPATH='' cd -- "$dir" && CR_CLAUDE=$work/claude CR_TEST_OUT=$out DEVFLOW_URL=${use_url-$url} bash "$cr" "$@" 2>&1 >/dev/null)
  status=$?
}

ok() {
  passed=$((passed + 1))
}

bad() {
  failed=$((failed + 1))
  echo "失败：$1"
}

# 比较一个环境变量
env_is() {
  if grep -Fxq -- "$2=$3" "$out" 2>/dev/null; then ok; else bad "$1：$2 应为 $3，实际 $(grep "^$2=" "$out" 2>/dev/null)"; fi
}

# 报错退出，没有启动 claude，错误里有指定的文字
rejected() {
  if [ "$status" -eq "$2" ] && [ ! -e "$out" ] && [[ $err == *"$3"* ]]; then
    ok
  else
    bad "$1：退出码 ${status}，输出 $err"
  fi
}

# 目录名有空格和中文、不在 git 仓库里，都照常启动
mkdir -p "$work/我的 项目"
run "$work/我的 项目" architect --name architect-a
if [ "$status" -eq 0 ] && [ -e "$out" ]; then ok; else bad "有空格和中文的目录：退出码 ${status}，$err"; fi

# 新启动的参数
dir=$work/plain
mkdir -p "$dir"
run "$dir" architect --name architect-a --model opus
env_is "新启动" DEVFLOW_URL "$url"
names=$(grep -o '^DEVFLOW_[A-Z]*' "$out" | sort | tr '\n' ' ')
if [ "$names" = "DEVFLOW_SESSION DEVFLOW_URL " ]; then ok; else bad "脚本设定的变量：$names"; fi
# MCP 配置引用的变量，脚本都要设定，否则 Claude Code 把 \${变量名} 原样发出去
for name in $(grep -oE '[{][A-Z_]+[}]' "$here/../../assets/mcp.json" | tr -d '{}' | sort -u); do
  if grep -q "^$name=." "$out"; then ok; else bad "MCP 配置引用了没有设定的变量 $name"; fi
done
first=$(grep '^DEVFLOW_SESSION=' "$out")
if [[ $first =~ ^DEVFLOW_SESSION=[0-9a-f]{32}$ ]]; then ok; else bad "标识的格式：$first"; fi
args=$(sed -n 's/^arg://p' "$out")
case $args in
  --mcp-config*/assets/mcp.json*--settings*mcp__devflow*--append-system-prompt*architect.md*"--name
architect-a
--model
opus
--
这是新会话"*) ok ;;
  *) bad "新启动的参数：$args" ;;
esac
# 只放行 devflow 的工具，不改会话的其他设置
settings=$(grep -A1 -Fx 'arg:--settings' "$out" | tail -1 | sed 's/^arg://')
if python3 -I -c 'import json,sys; sys.exit(json.loads(sys.argv[1]) != {"permissions": {"allow": ["mcp__devflow"]}})' "$settings"; then ok; else bad "--settings 的内容：$settings"; fi
role_text() {
  grep -A1 -Fx 'arg:--append-system-prompt' "$out" 2>/dev/null | tail -1
}
if role_text | grep -q 'architect-a'; then bad "角色说明里写了会话名"; else ok; fi
# 只有恢复的会话直接接替原来的名字
if role_text | grep -q 'takeover'; then bad "新启动的角色说明里写了接替"; else ok; fi

# 会话名不限写法，原样交给 claude
for name in architect-a Engineer_1 "我的 会话" 后端; do
  run "$dir" engineer --name "$name"
  if [ "$status" -eq 0 ] && grep -Fxq -- "arg:$name" "$out"; then ok; else bad "会话名 ${name}：退出码 ${status}，$err"; fi
done

# 恢复的参数原样交给 claude，标识是新的
run "$dir" engineer --resume engineer-1 --model opus
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *engineer.md*"--resume
engineer-1
--model
opus
--
这是恢复的会话"*) ok ;;
  *) bad "恢复的参数：$args" ;;
esac
if [ "$(grep '^DEVFLOW_SESSION=' "$out")" != "$first" ]; then ok; else bad "恢复时标识没有换"; fi
if role_text | grep -q 'takeover 写 true'; then ok; else bad "恢复的角色说明里没有写接替：$(role_text)"; fi
run "$dir" engineer --resume
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *"--resume
--
这是恢复的会话"*) ok ;;
  *) bad "从列表里选的参数：$args" ;;
esac
run "$dir" engineer --resume engineer-1 --name engineer-9
if grep -q '这是恢复的会话' "$out" 2>/dev/null; then ok; else bad "恢复时改名：$err"; fi
# 恢复时用 --fork-session 另建的会话是新会话，不接替原来的名字
run "$dir" engineer --resume engineer-1 --fork-session
args=$(sed -n 's/^arg://p' "$out")
case $args in
  *"--resume
engineer-1
--fork-session
--
这是新会话"*) ok ;;
  *) bad "--fork-session 的参数：$args" ;;
esac
if role_text | grep -q 'takeover'; then bad "--fork-session 的角色说明里写了接替"; else ok; fi

# 经符号链接执行
ln -s "$here/../cr.sh" "$work/link.sh"
direct=$cr
cr=$work/link.sh
run "$dir" engineer --name=engineer-1
config=$(grep -A1 -Fx 'arg:--mcp-config' "$out" 2>/dev/null | tail -1 | sed 's/^arg://')
if [ -f "$config" ]; then ok; else bad "经符号链接执行找不到 MCP 配置：$config $err"; fi
cr=$direct

# 报错的情况
run "$dir"
rejected "没有写角色" 2 "用法"
run "$dir" tester --name tester-1
rejected "角色写错" 2 "没有角色 tester"
run "$dir" engineer
rejected "新启动没有写会话名" 2 "--name"
run "$dir" engineer --name
rejected "--name 后面没有值" 2 "没有写会话名"
run "$dir" engineer --name --model opus
rejected "--name 后面是别的选项" 2 "没有写会话名"
run "$dir" engineer --name=
rejected "--name= 后面没有值" 2 "没有写会话名"
run "$dir" engineer --continue
rejected "--continue" 2 "不支持 --continue"
run "$dir" engineer --name engineer-1 -- hello
rejected "参数里有 --" 2 "不能有 --"
use_url=http://127.0.0.1:9
run "$dir" engineer --name engineer-1
rejected "服务没有运行" 1 "没有应答"
use_url=$url/none
run "$dir" engineer --name engineer-1
rejected "地址不对" 1 "没有应答"
unset use_url

run "$dir" --help
if [ "$status" -eq 0 ] && [ ! -e "$out" ]; then ok; else bad "--help：退出码 $status"; fi

echo "通过 ${passed}，失败 ${failed}，临时目录 $work"
[ "$failed" -eq 0 ]

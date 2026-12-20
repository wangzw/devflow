# devflow

devflow 让几个 Claude Code 会话在同一台机器上分工完成开发工作。它由两部分组成：一个在本机常驻的服务，为会话记账、通知和对账，并给人提供只读的 Dashboard；一个名为 devflow-workflow 的 skill，规定 architect 和 engineer 两种会话怎样一起开发。

合并段的检查和落地由 [merge-train](https://github.com/wangzw/merge-train) 负责，每个使用这套流程的项目都要另外安装它。

## 需要什么

- Linux 或 macOS，amd64 或 arm64。
- git 2.41 或更新的版本、curl，以及已经登录的 GitHub CLI（`gh auth login`）。改动规模按提交读 `.gitattributes`，更早的版本上算不出来，服务的其他功能照常。启动脚本 `cr.sh` 用 curl 检查服务是否应答。
- Claude Code 2.1.330 或更新的版本，更早的版本里查询通知的定时任务 7 天就到期。
- develop-convention skill。devflow 的发布包只有 devflow-workflow 这个 skill，develop-convention 要按下面“安装”一节手动安装。

## 安装

从 [Releases](https://github.com/wangzw/devflow/releases) 取得同一个版本的程序、skill 和校验和。`platform` 取 `linux-amd64`、`linux-arm64`、`darwin-amd64`、`darwin-arm64` 之一：用 `uname -sm` 查看系统，`Linux` 加 `x86_64` 是 `linux-amd64`，`Linux` 加 `aarch64` 是 `linux-arm64`，`Darwin` 加 `x86_64` 是 `darwin-amd64`，`Darwin` 加 `arm64` 是 `darwin-arm64`。下面以 Linux amd64 的 0.1.0 版为例：

```sh
version=0.1.0
platform=linux-amd64
dir=$(mktemp -d /tmp/devflow-install.XXXXXX)
gh release download "v$version" --repo wangzw/devflow --dir "$dir" \
  --pattern "devflow-$version-$platform" \
  --pattern "devflow-workflow-$version.tar.gz" \
  --pattern checksums.txt
(cd "$dir" && grep -F -e "devflow-$version-$platform" -e "devflow-workflow-$version.tar.gz" checksums.txt | sha256sum --check)
```

macOS 上把最后一行的 `sha256sum` 换成 `shasum -a 256`。

安装程序和 skill：

```sh
mkdir -p ~/.local/bin ~/.claude/skills
install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
tar -xzf "$dir/devflow-workflow-$version.tar.gz" -C ~/.claude/skills
~/.local/bin/devflow version
```

devflow 的发布包只有 devflow-workflow 这个 skill。develop-convention 是另一个 skill，要手动安装：从 https://github.com/wangzw/develop-convention 克隆仓库，运行其中的 `scripts/install.sh develop-convention`，默认装到 `~/.claude/skills/develop-convention`：

```sh
git clone https://github.com/wangzw/develop-convention.git "$dir/develop-convention"
(cd "$dir/develop-convention" && scripts/install.sh develop-convention)
```

用 `CLAUDE_SKILLS_DIR` 或安装脚本的 `--dest` 指定 skills 目录时，两个 skill 要装到同一个目录。

写配置 `~/.config/devflow/config.yaml`。规则文件随 skill 安装，必须写明它的位置：

```sh
mkdir -p ~/.config/devflow
cat > ~/.config/devflow/config.yaml <<'EOF'
reconcile:
  rules: ~/.claude/skills/devflow-workflow/rules.yaml
EOF
```

其余配置都有缺省值，见 [host 模块的设计](docs/design/modules/design-host.md#配置)。

## 让服务一直运行

先在前台试一次 `~/.local/bin/devflow serve`。没有报错就按 Ctrl-C 停掉，再交给系统托管；`serve` 成功时不会自己返回。

Linux 用 systemd。先建立目录，再把下面的内容写进 `~/.config/systemd/user/devflow.service`，`PATH` 要含有 `git` 和 `gh` 所在的目录：

```sh
mkdir -p ~/.config/systemd/user ~/.local/state/devflow
cat > ~/.config/systemd/user/devflow.service <<'EOF'
[Unit]
Description=devflow

[Service]
ExecStart=%h/.local/bin/devflow serve
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
StandardError=append:%h/.local/state/devflow/stderr.log

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now devflow
loginctl enable-linger
```

最后一行使服务在退出登录之后继续运行。

macOS 用 launchd。先建立目录，再把下面的内容写进 `~/Library/LaunchAgents/io.github.wangzw.devflow.plist`，其中的 `/Users/me` 换成自己的主目录：

```sh
mkdir -p ~/Library/LaunchAgents
cat > ~/Library/LaunchAgents/io.github.wangzw.devflow.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>io.github.wangzw.devflow</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/me/.local/bin/devflow</string>
    <string>serve</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardErrorPath</key>
  <string>/Users/me/Library/Logs/devflow.log</string>
</dict>
</plist>
EOF
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/io.github.wangzw.devflow.plist
```

启动失败的原因写在上面的标准错误文件里，运行日志在 `~/.local/share/devflow/logs/devflow.log`。Dashboard 的地址是 <http://127.0.0.1:40700/>。

服务不做身份认证，缺省只监听本机。改成其他机器能连上的地址之前，先看[安全边界](docs/design/architecture.md#安全边界)。

## 开始使用

登记项目，目标分支不是 GitHub 的默认分支时加上 `--target <分支>`：

```sh
~/.local/bin/devflow project add /path/to/project
```

然后在项目的目录里用启动脚本启动会话。会话必须用它启动，否则看不到 devflow 的工具：

```sh
~/.claude/skills/devflow-workflow/scripts/cr.sh architect --name architect-a
~/.claude/skills/devflow-workflow/scripts/cr.sh engineer --name engineer-1
```

项目第一次使用时，architect 会照 skill 里的[项目的准备](skills/devflow-workflow/references/setup.md)逐项检查。

## 升级

先升级服务，再更新 skill，因为新的规则文件可能用到旧的服务不认识的写法。升级之后不能退回旧版本，旧的程序不认识新的数据库。

1. 照“安装”的第一步取得新版本，设好 `version`、`platform` 和 `dir`。
2. 停止服务，换上新程序，再启动。

   Linux 用 systemd：

   ```sh
   systemctl --user stop devflow
   install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
   systemctl --user start devflow
   ```

   macOS 用 launchd。`launchctl bootout` 可能在旧进程退出之前返回，等旧进程退出之后再执行 `bootstrap`：

   ```sh
   launchctl bootout "gui/$(id -u)/io.github.wangzw.devflow"
   install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
   # 等旧进程退出之后再执行下一行
   launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/io.github.wangzw.devflow.plist
   ```

3. 把原来的 skill 目录移到别处，再解开新的。移走整个目录，旧版本里已经删掉的文件才不会留下。

   ```sh
   mv ~/.claude/skills/devflow-workflow "$dir/devflow-workflow-old"
   tar -xzf "$dir/devflow-workflow-$version.tar.gz" -C ~/.claude/skills
   ```

4. 让正在运行的会话重读 skill。`scripts/cr.sh` 和 `assets/mcp.json` 都没有改动时，重读 skill 就够了：会话不用重启，服务恢复之后会自己接着使用。改动过其中之一时，重读 skill 不会更新启动时传入的参数、环境变量和 MCP 配置，要退出正在运行的会话，再用 `cr.sh <角色> --resume` 恢复（脚本完整路径是 `~/.claude/skills/devflow-workflow/scripts/cr.sh`）。可以用下面的命令和移走的旧目录比较这两个文件：

   ```sh
   diff -u "$dir/devflow-workflow-old/scripts/cr.sh" ~/.claude/skills/devflow-workflow/scripts/cr.sh
   diff -u "$dir/devflow-workflow-old/assets/mcp.json" ~/.claude/skills/devflow-workflow/assets/mcp.json
   ```

## 从源码构建

需要 Go，版本见 `go.mod`。

```sh
go build ./cmd/devflow
```

## 文档

- [需求](docs/prd/README.md)
- [设计](docs/design/README.md)
- [术语表](docs/glossary.md)

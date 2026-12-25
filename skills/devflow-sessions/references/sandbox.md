# engineer 的沙箱

engineer 以跳过权限确认的方式启动，shell 命令默认在沙箱内运行。受限的只有 shell 命令，Read、Edit、Write 和 MCP 工具不受沙箱限制。

下面都是在 Linux、Claude Code 2.1.352 上实测的结果，版本变了要重新核对。它们是供你判断“缺哪一项”用的事实，不是给会话的规定：遇到限制时怎样干活，由会话自己定。

## 默认状态

每个 engineer 的设置由 `ds.py` 生成，对所有项目相同，不看项目用什么语言、什么工具：

- 沙箱启用，沙箱不可用时会话不启动。
- 命令默认在沙箱内运行。会话在某一条命令上设 `dangerouslyDisableSandbox` 时，那一条不进沙箱，不弹出询问。
- 直接以 `git` 开头的命令不进沙箱，限度见下。
- 用户的缓存目录在沙箱内可写：`$XDG_CACHE_HOME`，没有设时是 `~/.cache`。

留在沙箱里的命令：

| 能做 | 做不成 |
|---|---|
| 写项目目录、缓存目录和会话自己的临时目录（`$TMPDIR`） | 写 `/tmp` 的其他位置、主目录的其他位置、别的项目 |
| 走 HTTPS 访问 GitHub，包括 `gh` 和凭据助手 | 读 `~/.ssh` 下的私钥，所以走 SSH 的远端用不了 |
| 访问外网 | 访问宿主机回环地址上的服务 |
| 小范围的构建和测试 | 写缓存目录之外的构建缓存和模块缓存 |
| 在独立克隆里建分支、提交、推送 | 写主仓库的 `.git/worktrees`、`.git/config`、`.git/hooks` |
| | 启动 Chrome：它要写自己的配置目录，还要创建本地套接字 |

做不成的这些，会话可以让那一条命令不进沙箱来做。实测过的是在 linked worktree 里用 `git -C <相对路径>` 暂存和提交。

沙箱内有命令在运行时，项目根目录下会出现一批 0 字节的占位文件，例如 `.bashrc`、`.gitconfig`、`.claude/settings.json`，这是沙箱给受保护路径建的挂载点。命令结束后它们自己消失。在它们存在期间，主仓库的 `git status` 会把它们显示成未跟踪的文件，这时不要去删，也不要据此判断仓库不干净。

## 放行项

某个项目或这台机器特有的需要，写进那个项目的 `sandbox-extra.json`，命令留在沙箱里也能做：

| 做不成的事 | 写进 `sandbox-extra.json` 的内容 | 实测 |
|---|---|---|
| 走 SSH 拉取和推送 | `filesystem.allowRead` 加私钥文件，`network.allowedDomains` 加 `github.com` | 两项一起加后可用，没有分开试过 |
| 写缓存目录之外的构建缓存和模块缓存 | `filesystem.allowWrite` 加那个目录 | 可用。目录必须已经存在，`ds.py` 会略去不存在的 |
| 项目的检查脚本把临时目录写死在 `/tmp` | `filesystem.allowWrite` 加 `/tmp` | 可用。这是为了让现有的检查能跑，更彻底的办法是改那些脚本 |
| 启动 Chrome | `filesystem.allowWrite` 加它的配置目录，`network.allowAllUnixSockets: true` | 可用。不放套接字时 Chrome 崩溃 |

`network.allowAllUnixSockets` 没有更细的档位：放开之后，沙箱内的命令能连本机任何套接字，包括 Docker 和 tmux 的。报给用户时要说明这一点。

## git 命令不进沙箱的限度

`excludedCommands` 里的 `git *` 让直接以 `git` 开头的命令在沙箱外运行，例如 `git worktree add <相对路径>`、`git fetch`、`git push`。下面这些仍然留在沙箱里，把 `cd *`、`git -C *`、`git -C <目录>/*` 也列进去没有用：

- `git -C <目录> …`
- `cd <目录> && git …`
- worktree 路径写成绝对路径的 `git worktree add`

只写 `git`、不带 ` *` 的条目不匹配任何命令。

主仓库的 `.git/worktrees`、`.git/config`、`.git/hooks` 是沙箱的固定保护，加进 `filesystem.allowWrite` 没有用；要写进去，命令得不进沙箱。所以留在沙箱里的那几种写法要在 linked worktree 里暂存、提交，得在那一条命令上设 `dangerouslyDisableSandbox`。

## 先试再重启

候选设置先在一份临时克隆上试通，再去重启会话。做法：

1. 在 `~/.local/state/devflow-sessions/` 下克隆项目，把候选设置写成一个设置文件，三项开关照 engineer 的写。
2. 在克隆里运行 `claude -p --model haiku --dangerously-skip-permissions --settings <设置文件> -- "<让它原样运行哪些命令>"`，让它只运行你给的命令。
3. 结果从沙箱外核对：文件有没有建出来，提交有没有进去，不只看它的回答。
4. 试完删掉克隆。

临时克隆不要放在 `/tmp` 下，那里的会话临时目录本来就可写，会干扰结论。

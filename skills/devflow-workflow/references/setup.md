# 项目的准备

每台机器和每个项目各准备一次。architect 在项目第一次使用这套流程时逐项检查，缺的补上或请用户补上；以后启动会话时发现缺了一部分，例如换了一台机器，再做一次。准备好之前不派发单元。

## 每台机器

都由用户做：

1. 用 `git --version` 检查。需要 git 2.41 或更新的版本：改动规模按提交读 `.gitattributes`，更早的版本上算不出来，服务的其他功能照常。没有 git 或版本低于 2.41 的，先安装或升级到 2.41 或更新的版本，再继续后面的步骤。
2. 安装 devflow 服务和这个 skill，步骤见 https://github.com/wangzw/devflow 的说明。两者用同一个版本：skill 是 `~/.claude/skills/devflow-workflow` 这个目录，规则文件在它里面，随它一起安装和更新。更新时先升级服务，再换掉整个目录，然后让会话重读 skill 并重建查询通知的定时任务。服务先支持订阅和 `pushed`，skill 再提示打开订阅。Claude Code 用 2.1.330 或更新的版本，更早的版本里查询通知的定时任务 7 天就到期；要用通知订阅的，用 2.1.345 或更新的版本，见下面的“通知订阅”。devflow 只有一个服务和一个名为 `devflow` 的 MCP 服务；合并列车（train）和观察面（observe）都是服务内的模块，默认启用，可在配置里显式关闭，没有另外的服务需要安装、启动或配置 `.mcp.json`。
3. 在服务的配置 `~/.config/devflow/config.yaml` 里写明规则文件的位置，需要时调整模块开关，例如：

   ```yaml
   reconcile:
     rules: ~/.claude/skills/devflow-workflow/rules.yaml
   ```

   合并列车和观察面默认启用：配置文件里没有 `train` 或 `observe` 段，或者段里没写 `enabled`，都按启用处理，不需要显式写 `enabled: true`。要关闭的，显式设置顶层 `train.enabled: false` 或 `observe.enabled: false`；启用时全部已登记项目使用 train 模块，其余配置项见下面的“合并列车”。观察面依赖合并列车：有效配置里 observe 启用而 train 关闭时按 `config-error` 拒绝启动，关闭合并列车时要同时设置 `observe.enabled: false`，服务不会自动关闭观察面。观察面配置全部在顶层 `observe.*`，不在 `train.*` 下，见下面的“观察面”。`train.*`、`observe.*` 和其余配置即使模块关闭也会校验，非法配置按 `config-error` 拒绝启动。观察指标仍是可选：`observe.metrics` 缺省为 `false`，在默认启用的观察面上设置 `observe.metrics: true` 即可，不需要重复写 `observe.enabled: true`；显式设置 `observe.enabled: false` 时同时设置 `observe.metrics: true` 仍按 `config-error` 拒绝启动。配置不从环境变量取值，GitHub 凭据也不在配置里。
4. GitHub 凭据使用本机 `gh auth login` 的登录，由服务共享客户端在第一次访问 GitHub 时按需执行 `gh auth token --hostname github.com` 取得；服务启动本身不请求 token，也不要求已经登录。确认托管程序的 `PATH` 含有 `git` 和 `gh` 所在的目录；没有登录时第一次需要访问 GitHub 的操作返回 `auth-error`，重新登录后下一轮继续。不需要 token 环境变量或配置项。
5. 运行 `devflow serve --config ~/.config/devflow/config.yaml`（不写 `--config` 时用缺省路径），让它开机之后一直在运行。`devflow serve` 在前台运行，启动前会校验配置、检查数据库并按需迁移；托管配置由用户自行安装，devflow 不提供 `devflow setup` 或 `serve --daemon` 之类的安装命令。启动之后用 `curl -sS http://127.0.0.1:40700/health` 检查服务是否应答。服务只有一个进程、一个 SQLite 数据库、一个监听和一个名为 `devflow` 的 MCP 服务，train 和 observe 模块不会另起进程或端口。
6. 升级、迁移和回退：升级时先换服务，再换 skill；旧程序不认识新的迁移，不能只把程序换回旧版本继续使用同一个数据库。已有非空数据库且 schema 指纹缺失或变化时，`devflow serve` 和 `devflow migrate --config <配置文件>` 都会先在 `<data-dir>/backups/state-<UTC>.db` 保存迁移安全快照，再执行迁移，按 `host.backup-keep`（缺省 5）保留最新的若干份；迁移安全快照只用于升级回退，不是通用账备份。已有非空数据库首次在默认配置下启动时，会先保存一份迁移安全快照，再应用 train 迁移，schema 指纹随之改变；空数据库首次启动不保存快照，之后重复启动不再保存。已有 train 迁移记录的数据目录显式关闭 `train.enabled` 后，启动和 `devflow migrate` 仍接受已记录的 train 迁移，已发布的 train 迁移和 schema 指纹作为休眠 schema 保留，待执行的 train 迁移照常应用，已有的 train 表和记录不删除也不改写，train 运行时不装配；没有 train 迁移记录的新数据库在关闭 train 时只建基线 schema，不建 train 表。没有待定 train 迁移时，开关切换和重新启用 train 都不需要额外的迁移、安全快照或指纹变化；存在待定 train 迁移并执行时迁移集合变化，按正常迁移流程先保存一次性安全快照并更新指纹。需要离线迁移时先停止服务，再运行 `devflow migrate --config <文件>`，它和 `serve` 使用同一把数据目录锁。升级、备份、回退以及旧配置键的对应关系见仓库的[迁移指南](https://github.com/wangzw/devflow/blob/main/docs/migration.md)。
7. 把这个 skill 的 `scripts/cr.sh` 和 `scripts/plan-history.sh` 放到 PATH 上方便执行的地方，例如 `~/.local/bin`，建符号链接就行。两个脚本在安装目录里已经有执行权限，符号链接沿用这个权限；复制而不建符号链接时，用 `install -m 0755` 保留执行权限。`~/.local/bin` 不在 PATH 里时，先把它加进去，architect 在项目根目录运行 `plan-history.sh` 时靠它找到脚本。服务换过监听地址的，执行 `cr.sh` 之前设定 `DEVFLOW_URL`，例如 `http://127.0.0.1:40800`。

   ```sh
   mkdir -p ~/.local/bin
   ln -s ~/.claude/skills/devflow-workflow/scripts/cr.sh ~/.local/bin/cr.sh
   ln -s ~/.claude/skills/devflow-workflow/scripts/plan-history.sh ~/.local/bin/plan-history.sh
   ```
8. 可选：要让服务有新通知时唤醒会话，并让会话之间经 peers 发消息，在本机装 peers，步骤见 https://peers.zhanwei.wang 的说明，让它的 Broker 一直运行，并在 Claude Code 里装上它的 MCP 适配器，会话里就有流程用到的 `list_agents`、`join_topic` 和 `send_message` 三个工具。服务的 `peers.enabled` 缺省为 `true`，不需要另外配置。没有装 peers，或者把 `peers.enabled` 设为 `false` 的，会话照常工作；客户端提供订阅手段且打开了 `notify.event` 订阅的会话仍可收推送，两者都没有时只靠定时查询得知通知。没有装 peers 的会话与别的会话之间用 Claude Code 自带的会话消息。

### 遥测出口

用 `cr.sh` 启动和恢复的会话默认打开遥测，发给 `DEVFLOW_URL` 的 `/otel/v1/metrics` 和 `/otel/v1/logs`。脚本把遥测变量同时放进启动环境和 `--settings` 的 `env`，不要为这些会话在 Claude Code 的设置里另配遥测出口。`--settings` 的优先级高于用户、项目和本地设置，用户设置里同名的遥测变量以 `--settings` 为准，因此另配的出口对用 `cr.sh` 启动的会话不起作用；用户的其他设置照常生效。要把遥测同时发往别处的，不在 Claude Code 的设置里另配出口，而在本机装一个转发程序，由它把遥测分发给 devflow 服务和别的去处。

托管设置优先于 `--settings`。托管设置固定了遥测出口的机器上，脚本设的出口压不过托管设置，服务收不到遥测，Dashboard 把这个会话显示为没有收到遥测，会话照常工作；需要收到遥测的，由管理托管设置的人修改。

执行 `cr.sh` 之前设 `DEVFLOW_TELEMETRY=0`，脚本不在启动环境和 `--settings` 的 `env` 里设遥测变量，会话照常工作，服务收不到它的遥测。例如：

```sh
DEVFLOW_TELEMETRY=0 cr.sh engineer --name engineer-1
```

devflow 自身的观察指标在设置 `observe.metrics: true` 时提供（observe 默认启用，不需要另外写 `observe.enabled: true`；显式关闭 observe 时设置 `observe.metrics: true` 按 `config-error` 拒绝），指标名为 `devflow_*` 和 `devflow_observe_*`，OTel 仪器作用域为 `devflow`，`service.name` 缺省为 `devflow`，可在可选的 `observability.otel.service-name` 中配置；指标只在 `api` 端点的 `/api/v1/observe/metrics` 暴露，不提供 ops `/metrics`。

### 通知订阅

用 `cr.sh` 启动和恢复的会话，启动环境里都有 `CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1`，它打开 Claude Code 的 MCP 事件，会话因此能订阅服务推送的通知。执行 `cr.sh` 之前已经设了这个变量的，不论值是什么，脚本都改成 `1`；`DEVFLOW_TELEMETRY=0` 不影响它。脚本只把它设在启动环境里，不放进 `--settings` 的 `env`。

订阅还要满足 Claude Code 的其他条件，都出自它的文档：Claude Code 2.1.345 或更新的版本；用 claude.ai 的 Pro、Max 或 Ultra 账号登录；在本机终端里交互运行，Code Mode 关着；不经 LLM 网关，功能开关的拉取开着；所用的模型支持自动模式。条件不满足的会话里没有订阅的工具，照常靠 peers 唤醒和定时查询得知通知。更早的版本遇到这个变量会怎样，文档没有写。

每次打开订阅，Claude Code 都弹出授权提示要用户批准，权限设置放行不了，跳过权限提示和 `dontAsk` 模式下打不开（文档，没有试）。所以会话只在两种时候打开订阅：新会话确认预授权时用户答应打开，或者用户在对话里要求打开。退出和清空上下文都会结束订阅（文档，没有试），压缩上下文之后订阅还在不在，文档没有写；恢复、清空和压缩上下文之后会话都不再打开，没有人看着的会话不会停在这个提示上。会话连续响应 20 次事件而用户一直没有发消息的，Claude Code 不再响应事件（文档，没有试），服务随后把订阅判为失效，改经 peers 唤醒。出处是 https://code.claude.com/docs/en/ 下讲 MCP、权限模式和环境变量的几页。

### 追加系统提示词

要给用 `cr.sh` 启动的会话追加系统提示词，例如由另一个会话替用户启动 architect 和 engineer 时写明加入哪个 peers 话题，把 Claude Code 自己的 `--append-system-prompt <文本>` 或 `--append-system-prompt-file <文件>` 写在 `cr.sh` 的其他参数里，可以写多个。例如：

```sh
cr.sh engineer --name engineer-1 --append-system-prompt-file ~/.config/devflow/engineer-extra.md
```

脚本把这些文本按写的次序接在角色说明后面，合成一个 `--append-system-prompt` 交给 `claude`，角色说明不会被顶掉。脚本不记这些文本，恢复会话时照样再写一遍。选项后面没有值，或者文件读不了，脚本报错退出，不启动会话。

`CR_CLAUDE` 指向包装脚本，而包装脚本自己也要追加系统提示词的，用 `--append-system-prompt-file` 传，它与脚本的 `--append-system-prompt` 同时生效。包装脚本自己写的 `--append-system-prompt` 和 `--settings` 排在脚本的前面，Claude Code 对重复的这两个选项只取最后一个，所以会被脚本的顶掉。

### 追加设置

要给用 `cr.sh` 启动的一个会话单独加设置，例如只为这个会话打开沙箱，把 Claude Code 自己的 `--settings <文件或 JSON>` 写在 `cr.sh` 的其他参数里，只能写一个。例如：

```sh
cr.sh engineer --name engineer-1 --settings '{"sandbox": {"enabled": true}}'
```

脚本自己也用 `--settings` 放行 devflow 的工具和设遥测变量，而 Claude Code 对重复的 `--settings` 只取最后一个，所以脚本把调用方的与自己的合并成一个再交给 `claude`：两边都是对象的键逐键合并，两边都是列表的键把列表接在一起，其余同名的键以脚本的为准。脚本放行的规则和遥测变量因此都还在；调用方写的同名遥测变量不起作用，要关掉遥测仍然用 `DEVFLOW_TELEMETRY=0`。合并要用 `python3`，只在写了 `--settings` 时需要。脚本不记这份设置，恢复会话时照样再写一遍。

值不是一个合法的 JSON 对象、文件读不了、写了两个 `--settings`，或者本机没有 `python3`，脚本报错退出，不启动会话。

### 在沙箱里启动 engineer

由另一个会话替用户启动并看护的 engineer，可以跳过权限提示（`--dangerously-skip-permissions`），同时在 Claude Code 的沙箱里运行。skill 对沙箱的定位是：防止 agent 意外弄坏开发环境，不是严格的安全限制，Claude Code 的文档也说它不是安全边界；它不能妨碍 engineer 正常工作。沙箱只能用设置打开：把设置写在一个文件里，照上面“追加设置”一节经 `cr.sh` 传入，恢复会话时两个选项照样再写一遍。例如：

```sh
cr.sh engineer --name engineer-1 --dangerously-skip-permissions --settings ~/.config/devflow/engineer-sandbox.json
```

沙箱挡住正常工作时，有两种做法：放宽设置，把要写、要读的位置或要连的主机列进去，换了设置要重启会话，见本节末尾“换设置要重启会话”一点；或者让那一条命令不进沙箱，在那一条 Bash 调用上设 `dangerouslyDisableSandbox: true`，下文简称设参数。可以设参数的命令：

- git 的写命令，不论在项目根目录运行还是指向 worktree，一律一开始就设参数，不先在沙箱里试：建删 worktree 和分支、`git worktree prune`，在 worktree 里暂存、提交、切换、拣选、变基、撤销，推送和删除远端分支。指向 worktree 的 git 命令（`git -C .workflow/worktrees/<名字> …`）连只读的 `status`、`diff`、`log` 也一律设参数，免得分辨读写。写法见下表和表后 `excludedCommands` 的一段。
- git 以外的命令，只限计划或项目规定的检查、测试、构建入口，例如项目 `CLAUDE.md` 列的检查、`make` 的目标、计划写的定向验证，而且报错明显来自沙箱：写不进、`Read-only file system`、`socket()` 不允许、连不上。两条都符合的，设参数运行那一条，在交回的结果里写明哪条命令、被挡在哪里。不是这些入口、会写到项目目录和工具缓存目录以外的命令，不设参数，照下一段报告。要写 `/tmp` 的入口不设参数，照下文“写 `/tmp`”一条做。

不改流程去绕开沙箱：不改用 Agent 工具的 worktree 隔离或独立克隆这类别的做法，不跳过该做的检查，不把挡住的那一步留给用户。engineer 自己改不了设置，把被挡住的命令、报错原文和要放开的位置告诉替它启动的会话或用户；设参数运行的入口，同一种情形反复出现的，也请用户把它作为项目特有的需要加进设置。

下文每条说法都注明依据，依据有三种。“试过”指在 Claude Code 2.1.352、Linux（aarch64）上试过，共三次。第一次在 2026-12-25：一个跳过权限提示、在沙箱里运行的 engineer 在 devflow 仓库里做完了几个单元的实施、推送、上车和清理，当时用户设置和项目设置里沙箱都关着，沙箱只来自 `--settings`。后两次在 2026-12-25 到 26：第二次，这个 engineer 直接派出的和经 Workflow 派出的、不用 worktree 隔离的 subagent，在 `.workflow/worktrees/` 下的 worktree 里试了建、用、删，设置改成 `allowUnsandboxedCommands: true` 之后又试了设参数；engineer 主会话自己设参数运行过的，只有项目根目录的 `git fetch` 和 `git branch --no-track`。第三次，看护 engineer 的会话在一个临时克隆上试了下面这份通用的设置，结果来自它的转述，没有另外复现。“文档”指只来自 Claude Code 的文档，没有试，出处是 https://code.claude.com/docs/en/ 下讲沙箱、设置、worktree 和权限模式的几页。“Claude Code 给模型的沙箱说明”指 2.1.352 在会话和 subagent 的系统提示里写给模型的沙箱规则，照它的原意写，没有另外试。经 `cr.sh` 合并设置这一步由脚本测试覆盖，没有用真实的会话试：第一次试的时候 `cr.sh` 还不能合并调用方的设置，设置是由另一个 `--settings` 直接给的。下文提到的 Go、`golangci-lint`、浏览器和 `make` 目标都来自 devflow 仓库，是试过的例子，不是每个项目都要的设置。

设置文件的例子，对所有项目相同：

```json
{
  "sandbox": {
    "enabled": true,
    "failIfUnavailable": true,
    "allowUnsandboxedCommands": true,
    "filesystem": {
      "allowWrite": ["~/.cache"]
    },
    "excludedCommands": ["git *"]
  }
}
```

`allowWrite` 列工具写缓存的目录，即 XDG 缓存目录（Linux 上是 `~/.cache`），设了 `XDG_CACHE_HOME` 的写它指的实际路径。这样不用按语言逐个列工具的缓存，devflow 用到的 Go 构建缓存和 `golangci-lint` 的缓存都在它下面（试过的例子，当时分别放开的是这两个子目录）。macOS 等平台上工具多把缓存写在别处，要按平台放开。Linux 上列进去的目录要先存在（文档）。第三次试过：沙箱里写 `~/.cache` 成功，写主目录的别处被挡住。项目或机器特有的需要另外加，不放进通用的例子：工具把缓存或数据写在缓存目录以外的，起浏览器的检查要的配置目录和 unix 套接字，留在沙箱里的推送和抓取要的私钥文件和 git 主机，都按这个项目、这台机器实际被挡住的情形加，见下表和表后“在沙箱里做不成的事”。worktree 建在项目根目录的 `.workflow/worktrees/` 下，临时文件和试验副本也在项目目录里，不用另外放行，也不依赖 `/tmp` 和 `TMPDIR`。

有的工具写不了缓存时只告警不失败，放开整个缓存目录之后不再有这类告警。devflow 的例子：`golangci-lint` 写不了 `~/.cache/golangci-lint` 时，`make check-go-static` 一次打出几千行 `Failed to persist facts to cache`，检查照常通过；把这个目录列进 `allowWrite` 之后一行也没有了（试过，它在 `~/.cache` 下面）。

| 流程要做的事 | 怎样做 | 依据 |
|---|---|---|
| 打开沙箱，起不来就不启动 | `enabled`、`failIfUnavailable` | 试过 |
| 让一条命令不进沙箱 | `allowUnsandboxedCommands: true`，再在那一条 Bash 调用上设参数；没设的命令照旧在沙箱里运行，跳过权限提示时设了也不询问。Claude Code 给模型的沙箱说明要它只在命令因沙箱失败之后才设这个参数，除非用户明确要求；skill 写明一开始就设参数的命令，就是用户的明确要求，写给 subagent 的提示词也照这个意思写明，免得它照沙箱说明先在沙箱里试一次 | 试过：engineer 直接派出、不用隔离的 subagent 设了参数的 `git -C <worktree>` 的 `add`、`restore --staged`、`commit`、`switch`、`cherry-pick`、`rebase --onto` 都成功，不弹询问；经 Workflow 派出的 subagent 设参数运行 `git branch --no-track`、`git worktree add`、`git -C <worktree>` 的 `add` 和 `commit`、`git worktree remove`、`git worktree prune -n -v`，也都成功，不弹询问；engineer 主会话设参数运行的 `git fetch` 和 `git branch --no-track` 也一样，它没有设参数在 worktree 里运行过写命令；第三次用通用设置试的 `add`、`commit` 也一样。没设参数的同一条报 `Read-only file system` |
| 经 SSH 抓取，推送工作分支和合并段分支，删除远端分支 | 一开始就设参数，在沙箱之外运行。留在沙箱里的，要 `allowRead` 列推送用的私钥文件、`allowedDomains` 列 git 主机，这两项是机器特有的，按需加。推送不加 `-u`。改写过提交的分支先用 `git push origin --delete <分支>` 删掉再推，`--force` 没有试 | 试过：留在沙箱里、没有 `allowRead` 时报 `Permission denied (publickey)`；文档写的是把 `allowRead` 放进用户设置，放在 `--settings` 里也生效。`allowedDomains` 一项是文档，没有试去掉它。通用设置下设参数推送没有试 |
| `gh` | 不用另外设置：`gh` 的凭据在沙箱里仍可读，跳过权限提示时没有列进 `allowedDomains` 的主机也能连（文档） | 试过：`gh issue view`、`gh issue edit`、`gh issue close`、`gh api`、`gh pr list` |
| 构建和测试 | `allowWrite` 列工具写缓存的目录，工具写到别处的按项目另外加 | 试过的例子：devflow 放开 Go 的构建缓存 `~/.cache/go-build` 和模块缓存 `~/go/pkg/mod` 之后，`go build`、`go vet`、`go test` 都通过；不放开时一个小包的编译和测试也通过。模块缓存不在 `~/.cache` 下，通用设置下要下载模块的构建没有试 |
| 监听回环地址的测试 | 不用另外设置：在同一条命令里起服务再连它 | 试过 |
| 项目的检查和测试的临时文件 | 项目的入口把临时文件放进所在检出的 `.workflow/tmp/` 的，不用另外设置，在项目根目录和 worktree 里都一样 | 试过：把 `TMPDIR` 指到一个空目录再运行 `make check-skill`，那个目录仍是空的，`/tmp` 下没有新增，`.workflow/tmp/` 下没有留下东西；在 worktree 里运行的 `make -C .workflow/worktrees/<名字> check-skill` 和 `check-go-static` 通过，临时目录在那个 worktree 的 `.workflow/tmp/` 下，跑完不留。这几个 `make` 目标是 devflow 的 |
| 建 worktree | 在项目根目录单独一条运行 `git worktree add .workflow/worktrees/<名字> <分支>`，分离检出的写 `git worktree add --detach .workflow/worktrees/<名字> <提交>`，一开始就设参数。git 自己建 `.workflow/worktrees/`，起点写提交哈希时不写 `.git/config` | 试过：第二次没设参数、单独一条的两种写法都靠 `git *` 在沙箱之外建成，经 Workflow 派出的 subagent 设了参数的第一种写法也建成了；第三次用通用设置建 worktree 也成功了，转述里没有说是哪种写法 |
| 建分支 | `git branch --no-track <分支> <提交>`，一开始就设参数，没设的留在沙箱里也能成功。要在已有的 worktree 里换到新分支的，再用 `git -C .workflow/worktrees/<名字> switch <分支>` 切过去。不用 `switch -c` 建，原因见下文“在 worktree 里用 git” | 试过 |
| 在 worktree 里改文件、暂存、提交、切换、拣选、变基、撤销暂存 | 工作目录留在项目根目录：Edit、Write 按绝对路径改 worktree 里的文件，git 命令写成 `git -C .workflow/worktrees/<名字> …`，一开始就设参数 | 试过，同“让一条命令不进沙箱”一行。不带 `--staged` 的 `restore` 设了参数没有试 |
| 删除 worktree 和本地分支 | 在项目根目录单独一条、用相对路径、不带 `--force` 运行 `git worktree remove .workflow/worktrees/<名字>`，再 `git branch -d <分支>`，都一开始就设参数。被拒绝时照 [engineer 的“删除 worktree”](engineer.md#删除-worktree) 做 | 试过：没设参数、单独一条的删除靠 `git *` 在沙箱之外运行，worktree 干净时直接删掉，`.git/worktrees/` 下不留管理目录，里面有自己的后台命令在运行也删得掉。经 Workflow 派出的 subagent 设了参数的 `git worktree remove` 同样删得掉；它设了参数的 `git worktree prune -n -v` 空跑成功，那时没有可清的项，设了参数真正清掉一项没有试 |

`excludedCommands` 里的 `git *` 让单独一条的 git 命令在沙箱之外运行，是没设参数时的保底：没设参数的 `git worktree add`、`git worktree remove` 能成功靠的是它，同一条后面接上 `2>&1 | tail -5; git -C … log` 就失败，是因为整条留在了沙箱里。试过仍留在沙箱里的写法：带 `-C` 的，路径写相对路径和绝对路径都一样；带 `--git-dir` 和 `--work-tree`、路径写相对路径的，以及只带 `--git-dir=<绝对路径>` 的；带 `GIT_DIR`、`GIT_WORK_TREE` 环境变量前缀的；带 `-c <键>=<值>` 的；目标写绝对路径的 `git worktree add`；后面像上面那样把重定向、管道和别的命令连在一起接上的。只接重定向、只接管道、只接别的命令，以及带绝对路径的 `--git-dir` 加 `--work-tree`，都没有单独试。文档另说带 `cd`、命令替换或重定向的，以及与没有列进去的命令写在一起的，也留在沙箱里。所以要靠它出沙箱的命令必须单独一条、路径写相对路径，不带 `-C`、`-c`、`--git-dir`、`--work-tree` 和环境变量前缀，后面什么都不接：不接 `2>&1`、`| tail` 这类重定向和管道，不接 `;`、`&&` 和别的命令。要看输出的，原样看，不截尾。写不成这样的，设参数。留在沙箱里的 `status`、`diff`、`log`、`git branch --no-track` 照样能做（试过）；留在沙箱里的 `git ls-remote`、`git fetch`、`git push` 要上表那两项机器特有的设置。

在沙箱里做不成的事，以及改用的办法：

- 在 worktree 里用 git。主仓库的 `.git/worktrees` 在沙箱里只读：留在沙箱里的 `git worktree add` 报 `Read-only file system`；留在沙箱里的 `git worktree remove` 删了检出目录，删不掉管理目录，报的也是它；指向 worktree、要写它的管理目录的 `add`、`commit`、`switch`、`cherry-pick`、`rebase`、`restore` 同样报 `Read-only file system`（都试过）。`switch -c` 还会半途失败：分支建出来了，写 `HEAD.lock` 失败，检出没有切过去，设上参数重跑又报分支已存在（试过）。所以指向 worktree 的 git 命令一开始就设参数，建删 worktree 用上表的写法，建分支用 `git branch --no-track`，不用 `switch -c`。在沙箱里失败过的 git 写命令，不直接设上参数重跑：先用 `git worktree list --porcelain`、`git branch --list <分支>` 和 `git -C .workflow/worktrees/<名字> status` 看它留下了什么，处理之后再运行。
- 把工作目录换进 worktree。没有用隔离派出的 subagent 用 `EnterWorktree` 传 `path` 进 `.workflow/` 下的 worktree，被拒绝；Agent 工具也没有指定工作目录的参数（试过）。所以会话和 subagent 的工作目录都留在项目根目录，用绝对路径改文件，用 `git -C`、`make -C` 这类参数在 worktree 里运行命令。Agent 工具的 worktree 隔离、`EnterWorktree` 和 `--worktree` 建的 worktree 不在 `.workflow/` 下，也不用。
- 写 `.git/config`。沙箱里 `.git/config` 和 `.git/hooks` 不可写（试过，文档也这样说）。在沙箱里以远端分支为起点建分支时要写跟踪配置，报 `could not lock config file .git/config: File exists`，退出码不是 0，分支建出来了但没有跟踪配置（试过）。改用 `git branch --no-track <分支> <提交>`，推送不加 `-u`（试过）。任何一条沙箱里的命令运行期间（后台的也算），`.git/config.lock` 有一个占位，这时不论在沙箱之内还是之外运行的 `git branch -d`、`-D`，都多出 `error: could not lock config file .git/config` 和 `warning: update of config-file failed` 两行，分支照样删掉，`.git/config` 没有变；没有沙箱里的命令在运行时没有这两行（试过）。`git push -u`、`git branch -m` 没有试；文档的办法是在 Claude Code 之外运行这类命令。
- 在别的 worktree 里删 worktree，或者让占位按忽略处理再删。以前在用隔离的 subagent 自己的 worktree 里，用绝对路径 `git worktree remove` 别的 worktree，检出目录删掉了，`.git/worktrees` 下的记录删不掉，报 `Device or resource busy`，它占着的分支也删不掉（试过）；在项目根目录用相对路径删，即使 worktree 里有命令在运行也没有这个报错（试过）。用 `git -c core.excludesFile=<文件> worktree remove` 让占位按忽略处理，这个办法不行：带 `-c` 的留在沙箱里，检出目录删了，管理目录删不掉，要 `git worktree prune` 收尾（试过）。
- 从 Bash 连本机的 devflow 服务，例如 `curl "$DEVFLOW_URL/health"`。连不上，设了 `network.allowAllUnixSockets: true` 也一样（试过）；文档说 Linux 上每条沙箱里的命令有自己的回环地址。会话照常用 devflow 和 peers 的 MCP 工具，不受影响（试过），不需要从 Bash 连。
- 写 `/tmp`。会话和 subagent 不往 `/tmp` 写文件，见 [SKILL.md 的“工作文件的位置”](../SKILL.md#工作文件的位置)，照流程做事也用不到它；设参数不能用来写它。通用设置没有放开 `/tmp`，沙箱里写 `/tmp` 下的别处写不进（试过）。沙箱里的 `TMPDIR` 却是 `/tmp/claude-<uid>`，在可写的名单里，所以写 `TMPDIR` 的工具不会被挡住，只是悄悄写到了 `/tmp` 下（Claude Code 给模型的沙箱说明，`TMPDIR` 的值试过）。项目的检查、测试、构建入口分两种情形：会写 `TMPDIR` 的，先照 SKILL.md 把 `TMPDIR` 和工具自己认的临时目录变量指到 `.workflow/tmp/<用途>/` 下再运行；写死 `/tmp` 的，是项目的缺陷，报告出来，作为项目的单元改成写在项目目录里，不靠设参数绕过去，也不为它在设置里放开 `/tmp`。
- 需要浏览器的检查。浏览器要写自己的配置目录、要建 unix 套接字，起不来时报写不了配置目录，以及 `socket()` 不允许（试过）。这是项目特有的需要，把浏览器的配置目录列进 `allowWrite`，并设 `network.allowAllUnixSockets: true` 之后能通过（试过，devflow 的 Mermaid 检查起的是 Chrome for Testing，配置目录是 `~/.config/google-chrome-for-testing`，那一次 `/tmp` 也放开了）。
- 用 GPG 签名提交。`~/.gnupg` 在沙箱里缺省不可读，签名会失败（文档，没有试）。

与这种启动方式有关的四点：

- 换设置要重启会话。这次换设置都是让会话退出，再带着新的设置恢复（试过）。经 `--settings` 设的沙箱键，会话里的 `/sandbox` 改不了，它报 `Sandbox settings can't be changed here`（试过），文档的办法也是改了 `--settings` 再重启。不重启而直接改设置文件的结果没有试。
- 跳过权限提示的会话用不上 `notify.event` 订阅：文档说这种模式下订阅 MCP 事件仍要询问或者直接拒绝，没有人看着的会话等不到批准。这样的 engineer 靠 peers 唤醒和定时查询得知通知（文档，没有试）。
- 沙箱里的命令运行期间出现在项目根目录的占位文件。这期间，受保护而不存在的名字各放一个 0 字节、只读（444）的普通文件，本该是目录的名字也是文件，命令结束就没有了（试过）。放的位置是会话的启动目录、当前目录和两者之间的各级目录（Claude Code 给模型的沙箱说明），engineer 和它的 subagent 的这几个目录都是项目根目录。2.1.352 上看到的名字：项目根目录的 `.bash_profile`、`.bashrc`、`.gitconfig`、`.gitmodules`、`.idea`、`.profile`、`.ripgreprc`、`.vscode`、`.zprofile`、`.zshrc`，`.claude/` 下的 `agents`、`commands`、`hooks`、`launch.json`、`loop.md`、`output-styles`、`routines`、`settings.json`、`skills`、`workflows`，以及 `.git/config.lock`（试过）；`.mcp.json` 和 `.claude/settings.local.json` 在 devflow 仓库里本来就有，没有占位，项目里没有这两个文件的也会有它们的占位（没有试）。命令用 `-C` 或 `env -C` 指向 worktree 时，占位也只出现在项目根目录，worktree 里没有（试过）。这期间 `git status` 会多出未跟踪的条目。暂存时只按文件名暂存，不用 `git add -A` 和 `git add .`，这两种写法会把占位文件当成普通的空文件带进提交（没有试）。不要删它们，也不要为它们加忽略规则。沙箱里的 git 读不了 `.gitmodules` 的占位，会打一行 `warning: unable to access '…/.gitmodules': Permission denied`，不影响命令的结果（试过）。`.git/config.lock` 的占位让同一时刻的 `git branch -d`、`-D` 多出两行告警，见上文写 `.git/config` 一条。
- 以 worktree 为工作目录运行过命令之后留在 worktree 里的占位文件。会话或 agent 的工作目录就是 worktree 时，例如用 Agent 工具的 worktree 隔离派出的 subagent，占位放进 worktree，命令结束之后留在磁盘上，git 认作未跟踪的文件，`git worktree remove` 因此拒绝。2026-12-25 用户清理用隔离建的 worktree 时见过；以 worktree 为工作目录运行命令的情形没有试，第二次试的时候 `EnterWorktree` 被拒绝，从来没有以 worktree 为工作目录运行过。工作目录照上文留在项目根目录、不换进 worktree 的，不会出现这一种（试过）。以前留下的 worktree 里遇到的，照 [engineer 的“删除 worktree”](engineer.md#删除-worktree) 逐个核对之后用 `rm` 删掉，再删 worktree，不用 `--force`，也不为它们加忽略规则。

## 每个项目

| 准备 | 谁做 | 缺少时 |
|---|---|---|
| 登记项目，见下面的“登记项目” | 用户 | 会话的调用被拒绝，错误列出已登记的项目 |
| 忽略工作目录 | architect | 工作分支上有没提交的文件，不能送审 |
| issue 类型和标签 | architect，得到用户授权之后 | 改不了 issue 的状态，出现状态对不上的异常 |
| 合并列车（train）：默认启用，不需要在配置里写明；确认本机 `gh auth login` 可用。要关闭时在配置里设置 `train.enabled: false`，并同时设置 `observe.enabled: false` | 用户 | 未登录时第一次需要访问 GitHub 的操作返回 `auth-error`，单元批准之后上不了车；显式关闭后不能上车，architect 也无法确认合并列车是否恢复接收 |
| 观察面（observe）：默认启用，不需要在配置里写明；要用指标再设置 `observe.metrics: true`。要关闭时设置 `observe.enabled: false` | 用户 | 显式关闭时 observe 路由返回 404，Dashboard 的 Trains 面板按关闭状态显示 |
| 对外命令要不要询问 | 用户 | 没有人看着的会话停在授权提示上 |

### 登记项目

用户在服务运行时执行 `devflow project add <项目的路径>`。目标分支不是 GitHub 的默认分支时，加上 `--target <分支>`，写错了认不出落地。仓库改名之后再执行一次，并把本机各个克隆的 `origin` 改成新地址，服务不接受旧名字。测试会写入的配套仓库（例如端到端测试用的沙盒）也用 `devflow project add` 登记，服务才会核对它的遗留。它没有条目，异常没有接收者。

train 和 observe 共用这份项目登记，不另建项目表；`devflow project add` 调用正在运行的服务，不需要改配置或重启服务。一个服务管理全部项目；登记新项目后，train 和 observe 都能解析它。`train` 工具省略 `project` 时使用会话的默认项目，没有会话的 HTTP 调用必须显式给出 `project`；observe 的四个 JSON 路由必须显式给出 `project`，不读取会话默认项目，`/api/v1/observe/metrics` 的 `project` 可选。

### 忽略工作目录

用 `git check-ignore -q .workflow/` 检查。没有忽略的，把 `/.workflow/` 加进 `$(git rev-parse --git-common-dir)/info/exclude`，全部 worktree 都生效。它只在本机有效，不算修改项目，加上就能开始工作。要写进项目 `.gitignore` 的，作为普通的单元去做。

### issue 类型和标签

develop-convention 的 `references/setup.md` 列出了需要的 issue 类型、状态标签和关闭原因的标签。它们是平台上的设置，不是项目内容，architect 得到用户授权之后自己建。

### 合并列车

合并列车（train）是 devflow 服务内的模块，默认启用；显式设置顶层 `train.enabled: false` 后关闭。启用时全部已登记项目都使用它；没有项目级 `enabled` 开关。观察面依赖合并列车，关闭合并列车时要同时关闭观察面。`train.enabled` 是唯一的全局开关；其余配置使用顶层 `train.*`，可用 `train.projects.<owner/repo>` 按项目覆盖除 `enabled` 和 `projects` 以外的键，项目键按已登记项目的 `owner/repo` 忽略大小写匹配。

| 键 | 缺省 | 含义 |
|---|---|---|
| `train.enabled` | `true` | 全局开关；显式设为 `false` 时 train 运行时不装配，train 路由和 MCP 工具不提供，也没有合并列车产生的通知；目标分支 CI 的 `target-ci-failed` 和 `target-ci-recovered` 不由合并列车产生，照常发出；数据库里已有 train 迁移记录时，已发布的 train 迁移和 schema 指纹作为休眠 schema 保留，已有 train 表和记录不变，待执行的 train 迁移照常应用；没有 train 迁移记录的新数据库只保留基线 schema，不建 train 表 |
| `train.allowed-targets` | 项目的目标分支 | 允许的 target 分支模式列表；单独的 `*` 匹配任意分支，其余按 `path.Match` 匹配 |
| `train.max-targets` | `64` | 每个项目已注册 target 的上限，取 1 到 1000 |
| `train.train-capacity` | `8` | 每个 target 未落地合并段的上限，至少 1 |
| `train.poll-interval` | `20s` | GitHub 轮询间隔，必须大于 0 |
| `train.failure-timeout` | `30m` | 失败合并段等待动作的超时，必须大于 0 |
| `train.submit-window-timeout` | `5m` | 提交窗口的时限，必须大于 0 |
| `train.max-concurrent-jobs` | 不限制 | GitHub-hosted job 并发上限，给出时至少 1 |
| `train.self-hosted-labels` | 空 | self-hosted runner 标签列表；标签不能为空、不能重复，也不能与 `hosted` 同名（忽略大小写） |
| `train.history-retention` | `2160h` | 已结束合并段历史的保留期，至少 `720h` |
| `train.event-retention` | `2160h` | 事件保留期，至少 `720h` |
| `train.cleanup-interval` | `1h` | 清理周期，至少 `1m` |

`train.default-target`、`train.github.*`、`train.observe.*`、嵌套 `projects` 和未知键都按 `config-error` 拒绝；GitHub 坐标来自项目登记，API 地址来自 `external.github-api`，凭据由共享客户端懒加载。有效默认 target 始终是已登记项目的目标分支。即使 `train.enabled=false`，`train.*` 也会解析和校验，非法配置使启动以退出码 2 结束；有效配置里 observe 启用而 train 关闭时同样按 `config-error` 拒绝。修改配置后需要重启服务才生效；已有 train 迁移记录的数据目录再显式关闭 `train.enabled` 时，启动和 `devflow migrate` 照上面的休眠规则保留 train schema，不删除也不改写已有的 train 表和记录；没有待定 train 迁移时，开关切换和重新启用 train 都不需要额外的迁移、安全快照或指纹变化，存在待定 train 迁移并执行时按正常迁移流程保存一次性安全快照并更新指纹。

train 工具通过同一个 `devflow` MCP 服务提供，显示名为 `mcp__devflow__train_*`；每个工具接受可选 `project`（`owner/repo`），省略时使用会话的默认项目，HTTP 调用没有会话时必须显式提供。合并列车没有事件流接口，合并段的结果和目标分支的变化作为通知发给会话。工具错误统一使用 `internal/apperr.Error`，`type` 的唯一前缀为 `urn:devflow:<code>`，错误码来自最终 29-code 目录。

### 观察面

观察面（observe）也是 devflow 服务内的模块，默认启用；显式设置顶层 `observe.enabled: false` 后关闭，关闭时不装配 observe，也不暴露任何 observe 路由、中间件、`internal/metrics` 模块或 OTel 回调。观察面依赖合并列车：有效配置里 observe 启用而 train 关闭时按 `config-error` 拒绝启动，缺省配置下关闭 train 也要同时设置 `observe.enabled: false`。配置全部位于顶层 `observe.*`，不是 `train.*` 的子键：

| 键 | 缺省 | 含义 |
|---|---|---|
| `observe.enabled` | `true` | observe 模块开关；显式设为 `false` 时关闭模块、路由、中间件、metrics 模块或 OTel 回调；启用 observe 要求 train 也启用 |
| `observe.page-size` | `200` | 变更页单次返回的最大事件数，取 1 到 1000 |
| `observe.report-window` | `24h` | `observe.report` 省略 `since` 时的默认窗口，取 `1h` 到 `696h` |
| `observe.metrics` | `false` | 是否注册 `/api/v1/observe/metrics`、采集指标并装配观察中间件与 OTel 回调；默认 `false`，设为 `true` 时在默认启用的 observe 上直接生效，不需要重复写 `observe.enabled=true`；显式 `observe.enabled=false` 时设为 `true` 按 `config-error` 拒绝 |
| `observe.metrics-timeout` | `2s` | 指标收集每次读取 train 的超时，必须大于 0 |

`observe.*` 即使 `observe.enabled=false` 也会校验，`observe.metrics=true` 而 `observe.enabled=false` 按 `config-error` 拒绝启动。observe 启用（缺省即为启用）而 `observe.metrics=false` 时只注册四个只读 JSON 路由，指标端点和 OTel 回调不装配，`/api/v1/observe/metrics` 返回 404。observe 和 `observe.metrics` 都为 true 时才注册 `/api/v1/observe/metrics` 并采集指标。

observe 只有 GET 路由，前缀为 `/api/v1/observe`，不导出 MCP 工具：

| 操作 | 路径 | `project` |
|---|---|---|
| `observe.trains` | `GET /api/v1/observe/trains` | 必填 |
| `observe.train` | `GET /api/v1/observe/trains/{target}` | 必填 |
| `observe.changes` | `GET /api/v1/observe/trains/{target}/changes` | 必填 |
| `observe.report` | `GET /api/v1/observe/report` | 必填 |
| `observe.metrics` | `GET /api/v1/observe/metrics` | 可选，省略时采集全部已登记项目 |

四个 JSON 路由的 `project` 必须显式给出，不读取会话默认项目；缺少、格式不合法或不存在时返回 `invalid-argument` 或 `unknown-project`。`observe.metrics` 的 `project` 可选，省略时采集全部已登记项目，每个样本都带 `project`（`owner/repo`）标签；`observe.metrics` 只在 `api` 端点提供，不提供 ops `/metrics`。

observe 与遥测的对外名称如下，旧名称不再保留：

| 项 | 名称 |
|---|---|
| JSON schema | `devflow.observe.*`：`devflow.observe.fleet/v1`、`devflow.observe.train/v1`、`devflow.observe.changes/v1`、`devflow.observe.report/v1`；通用头中的 schema 为 `devflow.observe/v1` |
| 内容协商 | `Accept: application/vnd.devflow.observe+json; version=1`；省略 `Accept` 或版本参数时取 1，版本不是 1 时以 `invalid-argument` 拒绝并附支持的 schema |
| 事件 schema key | `devflow.observe.event/v` 加主版本号，当前为 `devflow.observe.event/v1`，由事件外封装的 `schema` 表达；payload 另带正整数 `schema_version`，当前为 1 |
| 应答头 | `X-Devflow-Observe-Schema`、`X-Devflow-Observe-Cursor`；`ETag`、`Cache-Control`、`Retry-After`、`Content-Type` 和 `Accept` 的原有语义保持不变 |
| 指标名 | `devflow_*`（报告直方图与进程直方图）和 `devflow_observe_*`（observe 计数器），共 29 项，统一带 `project`（`owner/repo`）标签 |
| OpenTelemetry | 仪器作用域为 `devflow`，`service.name` 缺省为 `devflow`，可在可选 `observability.otel.service-name` 中配置 |

observe OpenAPI fragment 延后到 phase 4：Task 3 的 `/openapi.json` 不包含 observe 路径，也不新增 observe MCP 工具；将来加入的 fragment 使用上面的新 schema、Accept 和应答头名称，仍然不暴露 MCP 工具。observe 的完整生产实现由遥测 phase 1 #420 与任务 A #468（#469–#471）提供；本 skill 只说明配置和使用方式。

Dashboard 的 Trains 面板通过只读 observe HTTP 接口读取数据；默认配置下 observe 启用且 train 数据可用，面板直接显示。显式关闭 observe 时面板读取 observe 路由得到 404，按关闭状态显示。

### 对外命令

流程会执行下面这些对外命令。没有人看着的会话遇到询问就停住，口头授权不能让 Claude Code 不再询问。要不要放行、怎样放行，由用户决定。devflow 自己的工具（包括默认启用的 `mcp__devflow__train_*`），以及 peers 的 `mcp__peer__list_agents`、`mcp__peer__join_topic` 和 `mcp__peer__send_message`，由启动脚本放行，会话读唯一地址、加入专用话题和给别的会话发消息都不停在授权提示上；peers 的 MCP 适配器在 Claude Code 里用的不是 `peer` 这个名字的，这三个工具的显示名随之不同，由用户在自己的设置里放行。会话不用 peers 的其他工具，启动脚本也不放行它们。

| 角色 | 命令，项目用不到的不算 |
|---|---|
| architect | `gh issue create`、`gh issue edit`、`gh issue comment`、`gh issue close`、`gh issue reopen`；用 `gh api` 设定 issue 类型和子 issue；`gh label create`；devflow 的 `train.status`、`train.segment`、`train.report` 和 `train.cancel` |
| engineer | 推送合并段的分支；`git push origin --delete <分支>`；`gh issue create`（为时好时坏的测试开 Bug issue 的授权保留；新分工下这类 issue 由 architect 调查和处理）、`gh issue edit`、`gh issue comment`、`gh issue close`；`gh pr close`；devflow 的 `train.status`、`train.claim`、`train.release`、`train.segment`、`train.report`、`train.submit`、`train.retry`、`train.accept`、`train.cancel` 和 `train.sync`；部署命令 |

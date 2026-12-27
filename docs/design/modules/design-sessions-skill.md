# sessions-skill 模块

sessions-skill 模块是名为 devflow-sessions 的 skill，源文件在 `skills/devflow-sessions`，与 devflow 服务和 devflow-workflow 一起交付。它由一个 Claude Code 会话使用，这个会话称为[看护会话](../../glossary.md)：替用户在 tmux（[REF-tmux](../../references.md)）里用 [skill](design-skill.md#启动脚本) 模块的启动脚本 `cr.sh` 创建 architect 和 engineer 会话，盯住它们的控制台，在它们停住时处理。它不在服务里，对服务只读：只读取 Dashboard 的数据接口，不调用 MCP 工具，也不登记会话。可以把它看成一个替用户守在终端前的值班员：会话建在 tmux 的 pane 里，值班员的一个后台进程每隔几秒扫一遍所有 pane，发现哪个停了就叫值班员过去处理。

先读核心概念和[走查](#走查)，再读[看护的判断](#看护的判断)和[意外退出的恢复](#意外退出的恢复)；[外部接口契约](#外部接口契约)和[核心数据结构](#核心数据结构)供查阅。

## 核心概念

看护靠一个后台进程 `watch.py`，它的退出就是报警。[看护会话](../../glossary.md)用后台方式启动它，它一退出，看护会话就醒来处理，处理完再启动它。这样做的原因是：停在对话框上的会话不处理任何消息、评审和通知，自己发不出求助，等它来找看护会话等不到，所以必须有一个独立于会话的进程盯着它的屏幕。`watch.py` 不是只读的进程：受管会话停在用量限额上时，它每 5 分钟往输入框打一行重试，因为看护会话多半也在同一个限额里，等它醒来处理等不到；其余时候它只读，不向任何 pane 输入。

受管会话的一切记在 tmux 的 pane 和 session 选项上，没有另外的状态文件。脚本按 pane 上的 `@ds-name` 找会话，不看它在哪个 window，所以用户在同一个 tmux session 里拖动 pane、拆分或合并 window 之后，脚本照样找得到、读得了屏、恢复得了它。状态目录里只存长期使用的文件：补充提示词、engineer 的设置和用户同意过的沙箱放行项，这些文件丢了可以重建，不决定会话在哪里。

## 职责

- 在 tmux 里为一个项目创建 architect 或 engineer 会话：一对会话放进同一个 window 的两个 pane，architect 在左，engineer 在右；单独的会话放在用户答复的位置（REQ-supervision-001、REQ-supervision-002、REQ-supervision-004）。
- 创建之前问用户会话的名字和各自的启动命令，单独创建时还问位置和派发关系（REQ-supervision-003、REQ-supervision-006、REQ-supervision-008、REQ-supervision-017）。
- 按 `<项目>-<角色>-<slug>` 给出全小写、避开在用名字的缺省会话名（REQ-supervision-007、REQ-supervision-023、REQ-supervision-024、REQ-supervision-025），名字最终由用户在创建时确定。
- 为每个会话写出补充提示词，只写用户定下的事，其中包括预授权已全部同意（REQ-supervision-009、REQ-supervision-010、REQ-supervision-011、REQ-supervision-012）。
- 为每个 engineer 生成设置：跳过权限确认，shell 命令在沙箱内运行，沙箱不可用时不启动，沙箱的缺省放行项对所有项目相同，沙箱不作为严格的安全限制（REQ-supervision-013、REQ-supervision-026、REQ-supervision-027、REQ-supervision-014、REQ-supervision-030）。
- 创建之后告诉 architect 和 engineer 谁派发给谁（REQ-supervision-016、REQ-supervision-028）。
- 提供读屏、按键和在输入框打字的命令，让[看护会话](../../glossary.md)能在对话框前答复。
- 用 `watch.py` 发现受管会话停在对话框上或者退出（REQ-supervision-021、REQ-supervision-029），以及[看护的判断](#看护的判断)列出的其他需要处理的情形，并报警。
- 受管会话停在用量限额上时自动重试，每 5 分钟一次（REQ-supervision-032）；看护会话定时自检，确认看护在正常运行，并在自己碰上用量限额之后把看护接回来（REQ-supervision-033）。
- 受管会话做完一个单元或一大块工作之后请求，或者用户要求时，确认它空闲后用 `ds.py say` 打入 `/clear` 或 `/compact` 清空或压缩它的上下文，不停止或重启会话（REQ-supervision-034）。
- 会话意外退出时，在原处用同一个会话编号恢复它，不等用户安排（REQ-supervision-019）。同一个会话几分钟内再次意外退出的，不再恢复，由看护会话报告用户：这是看护会话的做法，反复退出说明不是偶发，交给用户安排。
- 用户安排的重启，更新 engineer 的设置之后恢复会话，不计入连续的意外退出（REQ-supervision-020）。
- 用户安排永久关闭一个会话时，先请会话照 [skill](design-skill.md) 的“主动退出”注销自己，确认注销成功再关掉它的 pane；它没有注销的不关，告诉用户，由用户决定。
- [控制话题](../../glossary.md)的名字为 `<项目>-<随机串>`，并记在 tmux session 上，供以后的创建和看护沿用（REQ-supervision-018）。

### 非职责

- 替会话干活：改项目的代码和文档，登记账，处理异常，回答评审，都不做。
- 规定会话怎样工作：工作目录建在哪里、开几个、先做哪个，由会话照 devflow-workflow 定；architect 和 engineer 的流程归 [skill](design-skill.md)。
- 效率问题：会话闲着、依赖排成长串、批准后迟迟不上车，靠改进 devflow 解决，看护会话发现后告诉用户。
- 替受管会话转述或处理发给它们的异常和通知：它们是会话自己的事，看护会话只看它是不是卡住了。
- 登记会话、调用服务的 MCP 工具、冒用会话的身份调用服务：服务一侧的记账归 [session](design-session.md) 和 [ledger](design-ledger.md)。
- 决定会话的数量、名字和启动命令，决定计划内的重启、升级和关闭：这些由用户定。
- 某条命令是否不进沙箱：由会话自己在那条命令上决定，看护会话只生成沙箱的缺省设置，并在用户同意之后加入放行项。

## 外部接口契约

### 文件

| 文件 | 内容 | 谁在什么时候读 |
|---|---|---|
| `SKILL.md` | 看护会话的流程：创建会话的步骤、看护、定时自检、报警后的处理、自己判断的界线、意外退出、只在用户安排时做的事、给会话带话、自己恢复之后怎样接回看护、不做的事 | [看护会话](../../glossary.md)，在用户要创建或管理会话以及自己恢复上下文之后 |
| `references/screens.md` | 启动时和运行中拦路画面的识别依据、按键的办法 | 看护会话，处理报警读屏时 |
| `references/sandbox.md` | engineer 沙箱的缺省状态、能做和做不成的事、各项放行项的写法、先试再重启的办法 | 看护会话，engineer 报告沙箱拦下正当操作时 |
| `assets/prompt-architect.md` | architect 的补充提示词模板，含无人值守一节 | `ds.py`，创建 architect 时 |
| `assets/prompt-engineer.md` | engineer 的补充提示词模板，不含无人值守一节 | `ds.py`，创建 engineer 时 |
| `assets/prompt-no-peers.md` | 没有 peers 时替换 peers 段的文字 | `ds.py`，创建会话而没有控制话题时 |
| `scripts/ds.py` | 创建、查看、读屏、按键、恢复和关闭会话 | 看护会话执行 |
| `scripts/watch.py` | 监视所有受管会话的 pane，发现需要处理的情况就退出；受管会话停在用量限额上时往输入框打重试 | 看护会话在后台执行 |
| `scripts/tests/run.sh` | `ds.py` 和 `watch.py` 的脚本测试，用替身的 `claude` 和 devflow 服务，临时目录建在所在检出的 `.workflow/tmp/` 下 | 修改脚本之后执行，由 `make check-skill` 运行 |
| `scripts/tests/fake-claude.sh` | 测试用的替身 `claude` | `scripts/tests/run.sh` |

仓库里的 `skills/devflow-sessions` 是源文件，安装位置只是副本，规定同 [skill](design-skill.md#文件)。skill 安装之后读不到本仓库的设计文档，所以正文不链接 `docs/`。

两份 skill 装在同一个 skills 目录下：`ds.py` 按自己的真实路径找 `<本 skill 目录的上一级>/devflow-workflow/scripts/cr.sh`，不经 `PATH`。

### `ds.py`

所有子命令的目标写成 `<tmux session>:<会话名>`，其中 tmux session 的名字是项目目录的名字：项目的 git 根目录的目录名，小写，不是字母、数字和连字符的字符换成连字符，再去掉首尾的连字符。目标不依赖会话在哪个 window 和 pane。除 `screen` 打印屏幕文本外，每个子命令在标准输出打印一个 JSON 对象。

| 子命令 | 选项 | 输出的键 |
|---|---|---|
| `check` | `--project-dir`，缺省当前目录 | `project_dir`、`tmux_session`、`repository`、`tmux`、`launcher`、`devflow`（服务连不上时为 `null`）、`problems`；服务连得上时有 `registered`；tmux session 已存在时有 `existing_tmux_session`，它是本 skill 建的时另有 `topic` 和 `manager`，没记话题时 `topic` 是空串；没有记着的话题时，包括还没有 tmux session，有 `new_topic` |
| `names` | `--project-dir`，`--slug`，缺省 `default` | `slug`、`names`（按角色）、`taken`（缺省名已由谁占用）、`window`（一对会话共用的 window 名）；服务连不上时有 `warning` |
| `start` | `--project-dir`，`--role`，`--name`，`--claude`，`--topic`，`--manager`，`--window`，`--beside`，`--split`，`--resume` | `started`、`role`、`mode`、`claude`、`window`、`placed`、`pane`、`resumed_session`、`topic`、`manager`、`prompt_file`、`settings_file`、`attach` |
| `list` | 无 | `sessions`：每个受管的 tmux session 及其中的会话 |
| `screen` | 目标，`--lines`，缺省 45 | 无 JSON，打印 pane 屏幕的最后若干行 |
| `keys` | 目标，一个或几个 tmux 键名 | `sent`、`to` |
| `say` | 目标，`--text` | `typed`、`to` |
| `resume` | 目标，`--planned`，`--again` | `resumed`、`planned`、`settings_refreshed`、`session_id`、`exit_status`、`last_screen` |
| `close` | 目标 | `closed`、`was_running` |
| `note` | tmux session 名，`--topic`，`--manager` | 记录之后该 tmux session 的选项 |

`start` 的 `--claude` 缺省 `claude`，`--split` 取 `right` 或 `below`，缺省 `right`。`--window` 给出要放进的 window，不存在时新建，存在时在其中最后一个会话的旁边分出 pane。`--beside` 给出要分开的会话。两者都不给时，会话独占一个以会话名命名的 window。话题和地址先取 tmux session 记着的值：记着的，沿用记着的话题和地址，给了 `--topic` 也不用它，不给 `--topic` 和 `--manager` 时同样沿用；`--manager` 与记着的地址不同时拒绝；都没记着的，才用 `--topic` 和 `--manager`。这样定下的话题和地址要么都有，要么都没有，都没有表示没有 peers。新建 tmux session 时，`start` 把话题和地址记在 session 上；已有的 session 没记话题和地址、这次给了 `--topic` 和 `--manager` 的，`start` 同样把它们记到 session 上。`note` 仍可单独补记。新建的会话在启动命令里带 `--model default`，以默认模型启动，创建时不问模型；`--resume` 恢复的会话不带 `--model`，沿用它自己的模型。`--resume` 用于 pane 已不存在的会话，它和新建一样重写这个会话的补充提示词文件，engineer 的设置文件也照当前的缺省值和 `sandbox-extra.json` 重写。`resume --planned` 表示用户安排的重启，`--again` 表示明知几分钟内再次退出仍要恢复。

退出码：0 完成；2 用法错误；3 拒绝执行，原因以 `{"refused": ...}` 写在标准错误；4 所需的工具失败，以 `{"failed": ...}` 写在标准错误。

### `watch.py`

`watch.py` 每隔 `--interval` 秒（缺省 15）采样一次所有受管会话，发现需要处理的情况就退出，退出就是报警。它只在受管会话停在用量限额上时向那个 pane 的输入框输入一行，其余时候只读：那一行固定是 `Please continue where you stopped. This line is an automatic retry typed by the devflow-sessions watcher while a usage limit is on screen; it is not input from the user.`，后面加回车。只有输入框为空、并且输入行下一行是横线（单行的输入框）时才打。输入框为空指提示符后面去掉转义序列之后没有字，或者看得见的字全是 `38;5;240` 前景色（Claude Code 灰色的输入建议）。提示符后面有别的字、输入行下一行不是横线或者读屏失败时跳过，只记日志；被 `--ignore` 的会话不重试。重试只写状态目录的 `limit-retry.log`，不往标准输出打印。报警在标准输出，第一行是 `ALERT <种类> target=<目标> at <时刻>`，随后是原因、问题的原文和选项（有时）、连着该 tmux session 的终端的情况和屏幕最后几十行。

| 报警 | 含义 |
|---|---|
| `console-waiting` | 屏幕上是对话框，或者底部缺少正常的状态行 |
| `question-unanswered` | 会话记录里有提出了还没回答的问题，报警里带原文和选项 |
| `session-exited` | 会话退出了，pane 还在 |
| `session-gone` | 记得见过的会话不在受管的 tmux session 里了，报警写明它现在在哪里 |
| `console-error` | 登录失效、余额不足、API 错误这类信息一直留在屏幕上；用量限额不算 |
| `console-frozen` | 屏幕显示在工作，但很久没有变化 |

选项 `--max-seconds`（缺省 604800）、`--interval`、`--retry-seconds`（300）、`--ignore <键>`（可重复，键是 `pane:<tmux session>:<会话名>` 或 `ask:<会话记录编号的前 8 个字符>`，用来不再报正在处理的状态）、`--absent-after`（120）、`--dialog-seconds`（30）、`--anyway-seconds`（240）、`--startup-seconds`（45）、`--stuck-seconds`（300）、`--frozen-seconds`（600）。每次采样把时刻、采样次数和会话数写进状态目录根下的 `watch.heartbeat`，供看护会话确认它还在跑。

退出码：0 监视窗口到期且没有受管会话停在用量限额上，标准输出写 `WINDOW-ENDED`，需要重新启动；3 报警；4 连续 6 次读不到 tmux，标准输出写 `ALERT watch-failed`。

### 环境变量

| 变量 | 用途 | 缺省 |
|---|---|---|
| `DS_STATE_DIR` | 状态目录 | `~/.local/state/devflow-sessions` |
| `DS_TMUX_SOCKET` | 测试用的私有 tmux 服务：值里有 `/` 时是套接字文件的绝对路径，交给 `tmux -S`；没有 `/` 时是 `tmux -L` 的名字 | 不设，用用户缺省的 tmux 服务 |
| `DEVFLOW_URL` | 读 Dashboard 数据接口的地址，也传给 pane 里的 `cr.sh` | `http://127.0.0.1:40700` |
| `CLAUDE_CONFIG_DIR` | 找 Claude Code 会话记录的目录 | `~/.claude` |
| `XDG_CACHE_HOME` | engineer 沙箱里可写的缓存目录 | `~/.cache` |
| `XDG_STATE_HOME` | engineer 沙箱里可写的状态目录 | `~/.local/state` |
| `XDG_DATA_HOME` | engineer 沙箱里可写的数据目录 | `~/.local/share` |

### 状态目录和 tmux 选项

状态目录 `~/.local/state/devflow-sessions/` 下：

| 文件 | 内容 | 谁写 |
|---|---|---|
| `<项目>/<会话名>.prompt.md` | 这个会话的补充提示词 | `ds.py start`，创建时写，`start --resume` 接回时重写 |
| `<项目>/<会话名>.settings.json` | engineer 的设置，内容是 `{"sandbox": {...}}` | `ds.py start`，创建时写，`start --resume` 接回时重写；`ds.py resume --planned` 重写 |
| `<项目>/sandbox-extra.json` | 用户同意的该项目的沙箱放行项 | 看护会话，用户同意之后 |
| `watch.heartbeat` | 最近一次采样的时刻、次数和会话数 | `watch.py` |
| `limit-retry.log` | 用量限额期间每次尝试追加一行：`<时刻> <目标> typed <限额文字>` 或 `<时刻> <目标> skipped <限额文字>`。时刻用 `watch.py` 的 `stamp()`，限额文字是屏幕上匹配到的那一段 | `watch.py`，只追加，不轮转 |

`sandbox-extra.json` 的内容是 Claude Code 设置里 `sandbox` 对象的内容（[REF-claude-code-settings](../../references.md)、[REF-claude-code-sandbox](../../references.md)），并进缺省设置：对象逐键合并，列表接起来并去重，其他值取放行项里的。`enabled`、`failIfUnavailable` 和 `allowUnsandboxedCommands` 三项开关改不了，永远是 `true`。`filesystem.allowWrite` 里不存在的目录略去，因为 Linux 上写路径不存在时沙箱起不来。

tmux 选项：tmux session 上有 `@ds-managed`、`@ds-dir`、`@ds-topic`、`@ds-manager`；每个 pane 上有 `@ds-name`、`@ds-role`、`@ds-claude`、`@ds-mode`、`@ds-prompt`、`@ds-settings`、`@ds-started`、`@ds-resumes`、`@ds-crashes`、`@ds-exit`。这些选项名、状态目录里的文件名和格式是持久格式：以后的版本要能接着管旧版本建出的会话，不改名字，不改格式。

### 补充提示词模板

模板里的占位符：`{{TOPIC}}` 是控制话题，`{{MANAGER}}` 是看护会话在 peers 上的完整地址。从 `<!-- peers:start -->` 到 `<!-- peers:end -->` 的一段是 peers 段，创建时没有控制话题的，整段换成 `assets/prompt-no-peers.md` 的内容，其余的标记行去掉。peers 段让会话加入控制话题，并只完全信任同时满足两个条件的消息：发送者逐字等于 `{{MANAGER}}`，并且用 `list_agents` 查 `{{TOPIC}}` 时这个发送者在话题里。两个模板都写明启动时的预授权不用询问，architect 的模板另有无人值守一节，engineer 的没有。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| devflow-workflow 的 `scripts/cr.sh`（[skill](design-skill.md#启动脚本)） | 在 pane 里启动会话 | 本 skill 目录的上一级下的 `devflow-workflow/scripts/cr.sh`。用到 `<角色> --name <名字>`、`--model default`（只在新建时）、`--resume <编号>`、`--permission-mode auto`、`--dangerously-skip-permissions`、`--settings <文件>`、`--append-system-prompt-file <文件>`，以及环境变量 `CR_CLAUDE` 和 `DEVFLOW_URL`。靠 `cr.sh` 把补充提示词接在角色说明之后、把 engineer 的设置与自己的合并成一个。不在时 `check` 把它列为问题，`start` 和 `resume` 以退出码 3 拒绝 |
| devflow 服务的 `GET /api/v1/dashboard`（[dashboard](design-dashboard.md)） | `projects[]` 判断项目是否登记；`sessions[].name` 避开在用的名字；`sessions[].no_telemetry_received` 判断会话的遥测有没有到 | 只读。数据接口只供网页使用，不保证稳定；读不到时 `check` 报问题，`names` 给出警告，`start` 照常开 pane，但 pane 里的 `cr.sh` 查不到服务就退出，会话起不来 |
| peers（[REF-peers](../../references.md)） | [看护会话](../../glossary.md)用 `list_agents` 读自己的地址，`join_topic` 加入[控制话题](../../glossary.md)，`send_message` 给会话带话 | 可选。脚本不调用 peers，由 `SKILL.md` 的流程调用；没有 peers 时不建控制话题，带话改为 `ds.py say` |
| tmux | 承载会话：session、window、pane 和各种选项 | 用到 pane 选项、`respawn-pane`、`resize-window`、`window-size` 和控制模式的客户端，实测 3.4。缺省用用户平时的 tmux 服务 |
| Claude Code（[REF-claude-code-cli](../../references.md)、[REF-claude-code-permission-modes](../../references.md)） | 会话的命令行参数、auto 和跳过权限确认两种模式、`--settings` 的合并、engineer 的沙箱 | 沙箱的行为在 Linux 上实测，版本变了要重新核对 |
| Claude Code 的会话记录文件 | 按标题找会话编号，找没回答的提问 | 没有公开文档，依赖三件事：`<CLAUDE_CONFIG_DIR>/projects/<项目目录里非字母数字换成连字符>/*.jsonl`；其中含 `custom-title` 的行里的 `customTitle` 是会话名；`AskUserQuestion` 和 `ExitPlanMode` 的 `tool_use` 行，以及按 `tool_use_id` 对应的 `tool_result` 行。读头部 1 MiB 和尾部若干 MiB，格式变了这几处会失灵 |
| Python 3 标准库 | 全部脚本 | 不用第三方包。`watch.py` 导入同目录的 `ds`，导入前关闭字节码写入，不往 skill 目录写文件 |

依赖的方向符合架构不变量：skill 依赖服务的只读数据接口，服务的代码不依赖 skill。

## UML 图

下图画一个受管会话的 pane 在看护下的生命周期。

```mermaid
stateDiagram-v2
    state "运行" as running
    state "已退出，pane 留着" as exited
    state "pane 不见了" as gone
    state "挪出了受管的 tmux session" as moved

    [*] --> running: ds.py start
    running --> exited: 会话意外退出
    running --> exited: 用户安排的重启或永久退出，会话自己退出
    exited --> running: ds.py resume，原地恢复
    exited --> running: ds.py resume --planned，engineer 先更新设置，再原地恢复
    running --> gone: pane 关掉了，或者主机重启后 tmux 整个没了
    exited --> gone: pane 关掉了
    running --> moved: 用户把 pane 挪到别的 tmux session
    moved --> running: 用户把 pane 挪回来
    gone --> running: ds.py start --resume，在新 pane 里接回
    running --> [*]: ds.py close
    exited --> [*]: ds.py close
```

恢复的约束：同一个会话在 600 秒之内第二次意外退出，`ds.py resume` 拒绝，不再恢复，由[看护会话](../../glossary.md)报告用户，这是看护会话的做法。用户安排的重启不计入这个判断。architect 没有设置文件，`resume --planned` 对它只是原地恢复。`moved` 状态下会话还活着，但不在看护之下，看护会话只告诉用户它现在在哪里，由用户挪回，不自己动用户的窗口。同一个 tmux session 内的挪动、拆分和合并不改变状态，图里没有画。

## 核心数据结构

### 状态一览

状态是[看护会话](../../glossary.md)从 tmux 的选项和 pane 的情况推出来的，没有存下来的状态字段。

| 状态 | 一句话含义 | 当前动作 | 直觉画面 |
|---|---|---|---|
| 运行 | pane 里的进程在跑 | `watch.py` 每隔几秒读屏，看有没有对话框、错误和凝固的画面；会话停在用量限额上时每隔一个重试周期往输入框打一行重试 | 值班员隔着玻璃看着屏幕 |
| 已退出，pane 留着 | 进程结束，pane 因 `remain-on-exit` 保留，`@ds-exit` 记着退出码 | 看护会话读最后的画面，用 `resume` 在原 pane 里恢复，或者报告用户 | 灯灭了，但房间还在 |
| pane 不见了 | 按 `@ds-name` 找不到这个会话的 pane | 看护会话用 `start --resume` 在新 pane 里接回；找不到会话记录时报告用户 | 房间没了，人还在名册上 |
| 挪出了受管的 tmux session | pane 还在，但不在这个项目的 tmux session 里 | 看护会话只告诉用户它在哪里，不看护 | 人搬去了隔壁楼 |

### 选项和文件

[状态目录和 tmux 选项](#状态目录和-tmux-选项)已经列出全部选项和文件。下面几个选项的含义不能从名字看出：

- `@ds-resumes` 是最近 5 次恢复的时刻，`@ds-crashes` 是最近 5 次意外退出之后恢复的时刻，都是逗号分隔的秒数。`resume` 靠 `@ds-crashes` 判断连续意外退出；用户安排的重启只进 `@ds-resumes`。
- `@ds-exit` 由 pane 里的 shell 在会话退出后写入，恢复时清空。tmux 3.4 有时把 pane 标为已退出却不报告退出码，所以 shell 自己记录。
- window 创建时设 `remain-on-exit on`、`automatic-rename off`、`allow-rename off`；每个 pane 另存一份 `remain-on-exit on`，用户把 pane 挪进别的 window 之后它仍会保留。

## 核心算法与流程

### 走查

成对创建 `demo` 项目的一对会话。初始状态：`demo` 的 git 根目录 `/work/demo`，没有叫 `demo` 的 tmux session，状态目录里没有 `demo/`，devflow 已登记 `example/demo`，Dashboard 里没有会话。

1. `ds.py check --project-dir /work/demo`：`launcher` 是同一 skills 目录下的 `cr.sh`，`registered` 为 `true`，`problems` 为空；没有记着的[控制话题](../../glossary.md)，返回 `new_topic`，形如 `demo-1a2b3c4d`。[看护会话](../../glossary.md)调用 `list_agents` 取自己的地址，`join_topic` 加入这个话题。
2. `ds.py names --project-dir /work/demo --slug default`：返回 `demo-architect-default`、`demo-engineer-default` 和 window 名 `demo-default`。用户确认名字和两个启动命令之后继续。
3. `ds.py start --role architect --name demo-architect-default --topic demo-1a2b3c4d --manager <地址> --window demo-default`：写出状态目录 `demo/demo-architect-default.prompt.md`（含无人值守一节）；没有 tmux session，执行 `new-session -s demo -n demo-default -x 200 -y 50`，pane 里运行 `bash -lc` 包着的 `cr.sh architect --name demo-architect-default --permission-mode auto --append-system-prompt-file <提示词>`；tmux session 上写 `@ds-managed=1`、`@ds-dir=/work/demo`、`@ds-topic`、`@ds-manager`；window 设置 `remain-on-exit` 等；pane 上写 `@ds-name` 等选项。
4. `ds.py start --role engineer --name demo-engineer-default ... --window demo-default`：写出 `demo/demo-engineer-default.prompt.md` 和 `demo/demo-engineer-default.settings.json`；window 已存在，在 architect 的 pane 右边执行 `split-window -h`，pane 里运行 `cr.sh engineer --name demo-engineer-default --dangerously-skip-permissions --settings <设置文件> --append-system-prompt-file <提示词>`。
5. 之后 `ds.py list` 显示一个受管的 tmux session `demo`，两个会话共用 window `demo-default`；看护会话启动 `watch.py` 之后，`watch.heartbeat` 开始更新。

### 创建时的询问和派发关系

看护会话照 `SKILL.md` 落实 REQ-supervision-003、REQ-supervision-004、REQ-supervision-006、REQ-supervision-008、REQ-supervision-016、REQ-supervision-017 和 REQ-supervision-028，下面的选项、推荐项和说法都是看护会话的做法：

- 创建之前，把要问的事合在一次提问里：每个会话的名字，以 `ds.py names` 给出的缺省名作选项；每个会话的启动命令，architect 和 engineer 分开问，选项是“用 `claude` 吗”，用户可以输入别的命令。`ds.py start --claude` 的缺省值也是 `claude`。
- 只创建一个会话时另问两件事。一是放在哪里：单独一个 window，或者放进某个已有会话所在的 window，在它的右边或下边；和它有派发关系的会话已经在这个项目里时，把放在那个会话右边列为推荐项。二是谁派发给谁：把项目里已有的会话列出来让用户选，可以多选。
- 会话都启动之后，用给会话带话的办法说明派发关系：告诉 architect 这个 engineer 的名字和用户允许它派发任务，告诉 engineer 哪个 architect 会派发给它；只创建一个会话时，照用户的答复对新会话和用户选的每个会话各说一遍。补充提示词里不写对方的名字。
- 给会话带话：有控制话题时用 peers 的 `send_message`，转达用户的指示时写明是用户说的，照原话转；没有 peers 时用 `ds.py say` 把原话打进会话的输入框。

### 起名

缺省名是 `<项目>-<角色>-<slug>`，slug 全小写，只含字母、数字和连字符，没说做什么时用 `default`。名字在用的有三个来源：devflow Dashboard 的 `sessions[].name`，tmux pane 的 `@ds-name`，Claude Code 会话记录里的标题。缺省名已有人用时在后面加 `-2`、`-3`，取第一个没人用的。一对会话共用的 window 名是 `<项目>-<slug>`，同样避开已有的 window 名。`start` 对新会话再检查一遍，名字在用的拒绝；`--resume` 恢复已有会话不查。

### 看护的判断

`watch.py` 每次采样按下面的次序判断，一旦有一项成立就报警并退出：先对全部会话查有没有不见了的，再逐个会话依次查退出、等人答复、错误、用量限额和画面凝固，最后查会话记录里没回答的提问。用量限额不报警，只触发重试。读不到某个 pane 的屏幕时，这一次不对它的屏幕下判断。

1. 在以前的采样里见过的会话这一次找不到：报 `session-gone`，并按 `@ds-name` 在全部 tmux session 里找它现在的位置。
2. pane 已退出：报 `session-exited`；退出码还没记下时先等 1 秒再读。该会话上次从意外退出恢复之后不到 600 秒又退出的，报警里写明“again”和相隔的秒数。
3. 屏幕底部 16 行出现对话框的文字，或者启动 45 秒之后底部缺少正常的状态行：开始计时。计时达到 30 秒而连着该 tmux session 的终端已经 120 秒没有按键（或者没有终端连着），或者达到 240 秒不论有没有人，报 `console-waiting`。后台任务或子代理运行时，状态行下面多出一张列表，可能有几十行，不一定有 `● main` 行，不算对话框也不算缺状态行。底部 16 行里没有对话框也没有状态行时，在最后 80 个非空行里找最后一处状态行，它下面全是任务或子代理的列表行时仍算正常（列表行太多时折成一行 `↓ N more`，向上滚动后是 `↑ N more`，这一行也算列表行），并以它为锚判断是否在工作；状态行下面有别的文字的照旧计时。连着的是 tmux 的控制模式客户端（iTerm2 的集成）时，它的按键 tmux 看不到，报警里写明是否有人在场不知道。
4. 最后 8 行里出现登录失效、余额不足、API 错误、上下文用尽和花费限额一类的文字，持续 300 秒：报 `console-error`。用量限额不在其内。

用量限额指 5 小时限额和 7 天限额，屏幕上是 `5-hour limit`、`weekly limit` 一类。判断时先找输入框：输入行是最后一个去掉行首空白后以 `❯` 开头、上一行以 `─` 开头的行；看的是它上方横线之上最后 4 个非空行，加上输入行下面不是横线的非空行，找不到输入框的不算限额。这片范围按正则 `hit your [\w-]* ?limit|usage limit|(?<!context )limit reached|limit resets` 匹配限额文字，不分大小写，其中 `limit reached` 带后顾 `(?<!context )`，`Context limit reached` 不算用量限额。匹配到的不报警，记为停在用量限额上。以下几种不算限额：这片范围里有 `esc to interrupt`（主线程在工作，留在会话记录里的旧提示不算，输入框上下都查）；屏幕上是对话框；这片范围里有 `STUCK_PAT` 的文字（报警优先）。`STUCK_PAT` 保留 `Please run /login`、`API Error`、`Credit balance`、`Overloaded`，加上 `context limit reached` 和花费限额一类的 `spend limit`、`monthly usage limit`、`contact your admin`、`out of usage`。

停在用量限额上的会话从某次采样起记下时刻：限额持续满一个重试周期，或者离上一次尝试满一个重试周期时，尝试一次；限额从屏幕上消失就忘掉时刻。重试周期由 `--retry-seconds` 定，缺省 300 秒，所以第一次要等限额持续满 5 分钟。尝试前带 `-e` 再读一次这个 pane，按输入框为空的判断决定打不打那一行固定文字并回车；打了记 `typed`，跳过记 `skipped`，读屏失败也记 `skipped`，被 `--ignore` 的会话不重试。每次尝试往状态目录的 `limit-retry.log` 追加一行，格式见[状态目录和 tmux 选项](#状态目录和-tmux-选项)，不轮转：7 天、每 5 分钟一次、几个会话，合起来几千行。

5. 屏幕写着 `esc to interrupt` 而内容的摘要 600 秒没有变化：报 `console-frozen`。
6. 最近 2 小时内修改过的会话记录里有 `AskUserQuestion` 或 `ExitPlanMode` 的调用，没有对应的结果，并且提出至少 30 秒（无人在场）或 240 秒（有人在场）：报 `question-unanswered`，带问题原文和各个选项。

读不到 tmux 的采样不算会话的问题，连续 6 次读不到才以退出码 4 退出。监视窗口默认七天（604800 秒）：窗口到期时看护会话若也在限额里，没有人能重新启动 `watch.py`。到期时只要还有受管会话停在用量限额上就接着跑，等限额都消失后再按窗口退出；确实到期退出的，由看护会话的定时自检重新启动。

收到报警之后，看护会话读屏、判断、处理，当场告诉用户它问的原话、怎么答的和依据，然后重新启动 `watch.py`。判断分下面几类，这是看护会话的做法，不是用户对每一个具体操作的要求：

- 直接同意：这个角色照流程本来就要做、而且不出它自己项目的操作，例如在自己的工作目录和分支上读写、构建、测试，推送自己的工作分支，调用 devflow 的工具。纯提示性的画面照提示按键。
- 直接否决，并让它换个做法或者跳过：越出本项目或本角色的事，例如动别的项目，强推或直接改目标分支，删除不是自己创建的分支和数据，改权限设置、hook、`CLAUDE.md` 和 skill 文件，读取凭据，使用 sudo，或者遭到拦截之后换一种方式达到同样的效果。
- 不替用户定，但不让它停着：不能撤销又不在预授权之内的动作（发版、部署、对外发布）否决这一次，让会话登记成待用户决定的事项，继续做别的；需求和设计上的取舍让它按推荐的、可以撤销的方案先做，同时登记成待用户决定的事项；只有用户能解决的事，例如登录失效、余额不足，通知用户并告诉会话原因；用量限额不在此列，由 `watch.py` 自动重试。

解阻不等于同意：否决，或者回答“这件事留给用户”，同样让会话继续工作。看护会话把 REQ-supervision-012 的预授权理解为会话启动时列出的那一批，全部同意；之后新冒出来的授权照上面的分类处理。

### 看护会话的定时自检

看护会话在开始看护时（`SKILL.md` 创建步骤启动 `watch.py` 的同时），以及恢复、清空或压缩上下文之后，用 `CronCreate` 挂一个每 30 分钟运行一次的定时任务，分钟避开整点和半点，例如 `13,43 * * * *`。建之前先用 `CronList` 查有没有，有了不重复建。定时任务的提示词写明这是 devflow-sessions 的定时自检，让触发时照这一节做。这个定时任务只活在当次会话，不存盘，会话结束就没了，所以恢复之后要重建。Claude Code 的循环定时任务有天数上限，到期前最后一次触发会注明是最后一次，见到就另建一个。

每次自检确认这几样：`watch.py` 在跑；`watch.heartbeat` 的时刻在最近一两分钟内，心跳新鲜时不再另起一个，两个同时跑会各打一遍重试；受管会话都活着（`ds.py list`）；逐个用 `ds.py screen` 读屏；看 `limit-retry.log` 最近几行，例如一直 `skipped` 的会话去读它的屏；devflow 服务健康；看护会话现在的 peers 地址与各 tmux session 记录的 `manager` 一致。发现问题照对应的一节处理，`watch.py` 不在就启动。

看护会话自己碰上用量限额时什么也做不了，限额解除后的第一次自检照上面查一遍，把看护接回来，再把限额期间发生的事告诉用户。这是看护会话的做法，不是用户对每一个具体操作的要求。

### 意外退出的恢复

`ds.py resume <目标>` 在 pane 已退出时执行：

1. 取该会话的 `@ds-crashes`，留下 600 秒以内的。非空，又没有 `--again` 或 `--planned` 的，拒绝：这说明不是偶发，报告用户，不再恢复。
2. 按会话名在会话记录里找标题相同的会话，取它的编号；找不到的拒绝。同名的取最近修改的。
3. 带 `--planned` 的，先用当前的缺省值和 `sandbox-extra.json` 重写这个会话的设置文件。
4. 清空 `@ds-exit`，用 `respawn-pane -k` 在该会话的项目目录里重新运行同一条启动命令，只多一个 `--resume <编号>`，不带 `--model`，会话沿用它自己的模型；启动命令、补充提示词文件和设置文件都取自 pane 上记下的路径，所以想换设置要先改好那个文件。
5. 追加这次的时刻到 `@ds-resumes`；不是 `--planned` 的，也追加到 `@ds-crashes`。

pane 已不存在的，用 `ds.py start --resume`，带上原来的角色、名字、启动命令、话题和地址，位置照创建时的办法定：它拒绝名字仍有 pane 的会话，按标题找到会话编号，在新 pane 里启动。

### 计划内重启和沙箱放行

用户安排重启一个会话时，看护会话先停掉 `watch.py`，让会话自己选好时点，等它空闲后用 `ds.py say` 打 `/exit`，会话退出之后 `ds.py resume <目标> --planned`，再启动 `watch.py`。放宽 engineer 沙箱的放行项经用户同意之后写进 `sandbox-extra.json`，在下一次 `resume --planned` 时进入设置，所以重启要用户安排；pane 不见了、用 `start --resume` 接回的会话，接回时也带上它。拿不准某一项有没有用的，先在要试的项目的 `.workflow/tmp/<用途>/` 下的临时克隆上用候选设置试，试完删掉，再重启会话。

### 清空或压缩上下文

受管会话做完一个单元或一大块工作之后经 peers 请求，或者用户要求时，看护会话对它清空或压缩上下文，不用等用户另行安排，也不停止或重启会话（REQ-supervision-034）。先用 `ds.py screen` 确认它空闲：屏幕是平常的状态行，没有 `esc to interrupt`，没有后台任务和子代理的列表，没有对话框，输入框为空或只有灰色建议。确认之后用 `ds.py say` 打入 `/clear`（进展都在账和 issue 上，不需要保留对话历史）或 `/compact`（还要留这一轮的要点）中请求写明的一种，再告诉用户。会话在工作、停在对话框上或者输入框不空时不打，稍后再读屏。`/clear` 会结束订阅，查询通知的定时任务要由会话照 devflow-workflow 重建，看护会话不代做；`/exit` 的计划内重启仍只在用户安排时做。

### 关闭会话

用户说关闭一个会话时，看护会话让这个会话永久退出：先告诉它是用户安排它退出、不再回来，请它照 devflow-workflow 的“主动退出”注销自己，确认注销成功之后再调用 `ds.py close <目标>` 关掉它的 pane。确认的办法是它回复已经注销，或者 Dashboard 的会话列表里已经没有它。它没有注销的，不关它的 pane，把它说的告诉用户，由用户决定。有计划的重启不是永久退出，照上一节做，不请会话注销；意外退出照旧恢复。

### engineer 的设置

设置的内容是一个 `sandbox` 对象。缺省部分对所有项目相同，不看项目的语言和工具：`excludedCommands` 为 `["git *"]`，让直接以 `git` 开头的命令不进沙箱；`filesystem.allowWrite` 为 `XDG_CACHE_HOME`（没有设置时是 `~/.cache`）、`XDG_STATE_HOME`（`~/.local/state`）和 `XDG_DATA_HOME`（`~/.local/share`）。配置目录 `XDG_CONFIG_HOME` 不放，里面有登录凭据和设置，误写会弄坏开发环境。`filesystem.denyWrite` 列出开发环境自己的几处，它们在上面放开的目录之下，仍保持只读：`<data>/devflow`（devflow 服务的数据目录）、`<state>/devflow`（服务日志和升级回滚备份）、`ds.py` 的状态目录 `STATE_DIR`、`<data>/claude` 和 `<state>/claude`（Claude Code 本身），其中 `<data>`、`<state>` 是 `XDG_DATA_HOME` 和 `XDG_STATE_HOME` 取到的目录。这几处装着开发环境自己的账、设置和 Claude Code 的各个版本，误写或误删会弄坏环境；`STATE_DIR` 里有各项目的 `sandbox-extra.json` 和每个 engineer 的设置文件，可写就等于 engineer 能放宽自己的沙箱。不存在的禁写路径略去：沙箱会在那个位置放占位，沙箱命令运行期间宿主机上也看得到，可能挡住宿主机第一次建这个目录；不存在的目录里没有东西可弄坏，设置在每次有计划重启时重新生成，目录建好后的下一次重启就受保护。再合并 `sandbox-extra.json`，略去不存在的可写目录，最后写入三项开关：`enabled`、`failIfUnavailable`、`allowUnsandboxedCommands` 都是 `true`。这些放行项和沙箱内能做什么、做不成什么的实测见 `references/sandbox.md`，不在这里重复。

## 错误与失败语义

`ds.py` 拒绝执行，退出码 3，标准错误写明原因，调用方改正之后可以重试：

- 启动脚本不在：`start`、`resume` 拒绝。
- 路径不在 git 仓库里；角色不是 architect 或 engineer；会话名或 window 名不是小写字母、数字和连字符；slug 不合规。
- `start`：devflow 会话、tmux pane 或 Claude Code 会话记录已经用了这个名字；`--beside` 的会话不在受管的 tmux session 里，或者与 `--window` 不在同一个 window；指定的 window 里没有本 skill 的会话；已有同名的 tmux session 但不是本 skill 建的；`--manager` 与 tmux session 记着的不同；合并 tmux session 记着的值之后，话题和地址只有其中一个；`--resume` 时名字仍有 pane，或者会话记录里没有这个标题。
- `resume`：会话还在运行；几分钟内再次意外退出而没有 `--again` 或 `--planned`；会话记录里没有这个标题。
- 目标的 tmux session 不存在或不是本 skill 建的，里面没有这个名字的会话。

工具失败，退出码 4：找不到 tmux 命令，tmux 命令返回错误，超过 20 秒没有返回，或者读写文件失败。没有装 tmux 时 `check` 和 `start` 都以退出码 4 失败，看护会话不创建会话，把原因告诉用户。

服务连不上：`check` 把它列进 `problems`，仍以退出码 0 返回，由看护会话告诉用户；`names` 照常给出名字，只加一条 `warning`，名字因此可能没有避开服务里的会话；`start` 读服务只为核对名字有没有人用，读不到时由另外两个来源核对，照常开出 pane，但 pane 里的 `cr.sh` 启动前查服务的 `/health`，查不到就以 1 退出，会话起不来，pane 留着，`watch.py` 随后报 `session-exited`。项目没有登记也只列进 `problems`，登记与否由用户定。

`watch.py` 的退出码 4 表示 tmux 连续 6 次读不到，例如 tmux 服务没了。这时看护会话告诉用户，不自动重建会话；主机重启之后 tmux 整个没了的，会话按 pane 不见了的办法逐个接回。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 核对前提和项目的准备情况 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `cmd_check` |
| 缺省会话名，避开在用的名字 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `cmd_names`、`taken_names`、`free_name` |
| 创建会话，成对放在同一个 window，单独的放在指定位置 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `cmd_start` |
| 补充提示词的生成 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `render_prompt` |
| engineer 的沙箱设置，放行项的合并 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `engineer_settings`、`sandbox_defaults`、`merge_sandbox` |
| 读屏、按键、打字、关闭、记录控制话题 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `cmd_screen`、`cmd_keys`、`cmd_say`、`cmd_close`、`cmd_note` |
| 意外退出的恢复和连续退出的拒绝，计划内重启 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `cmd_resume` |
| 按 pane 选项找会话，挪动 pane 之后照样管理 | 已实现 | `skills/devflow-sessions/scripts/ds.py` `members`、`find_member` |
| 监视会话并报警 | 已实现 | `skills/devflow-sessions/scripts/watch.py` `main` |
| 用量限额的识别和自动重试 | 已实现 | `skills/devflow-sessions/scripts/watch.py` `probe`、`main` |
| 会话记录里没回答的提问 | 已实现 | `skills/devflow-sessions/scripts/watch.py` `pending_questions` |
| 脚本测试 | 已实现 | `skills/devflow-sessions/scripts/tests/run.sh` |

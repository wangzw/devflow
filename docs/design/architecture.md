# 架构

devflow 由一个本机常驻的服务和两份 skill 组成。服务记账、通知、对账，接收会话的遥测，提供只读的 Dashboard、回放、统计和可选的合并列车与观察面；第一份 skill 名为 devflow-workflow，规定 architect 和 engineer 两种会话的流程，并用规则文件把流程的预期交给服务；第二份名为 devflow-sessions，由[看护会话](../glossary.md)替用户在 tmux 里创建这两种会话并盯住它们的控制台，见 [sessions-skill](modules/design-sessions-skill.md)。服务用 Go 编写，配置、日志、SQLite、HTTP、MCP 和探针都用 speed 的模块（[REF-speed](../references.md)）。会话通过单一 MCP 服务 `devflow`（`/mcp`）使用服务（[REF-mcp](../references.md)），人通过浏览器看 Dashboard。

## 概览

### 核心概念

本文用到的项目、条目、事件、通知、异常和遥测等词，含义见[术语表](../glossary.md)。

```mermaid
block-beta
    columns 5
    space:2
    block:agents:3
        columns 3
        architect["architect"] space engineer["engineer"]
        space skill["按 skill 的流程工作"] space
    end
    space:5
    dashboard["Dashboard"] space ledger["记账"] space notify["通知"]
    space:5
    human(["人"]) space reconcile["对账"] space telemetry["遥测"]
    space:5
    stats["统计"] space external["外部系统：GitHub、git、CI 等"]:3

    engineer --> architect
    architect -- "互发消息" --> engineer
    agents -- "登记事实" --> ledger
    notify -- "通知" --> agents
    ledger -- "展示" --> dashboard
    dashboard --> human
    ledger -- "状态变化" --> notify
    ledger -- "记录" --> reconcile
    reconcile -- "异常" --> notify
    reconcile -- "异常" --> dashboard
    external -- "实际情况" --> reconcile
    external -- "落地" --> ledger
    external -- "变化" --> notify
    agents -- "Claude Code 发出" --> telemetry
    ledger -- "agent 归属" --> telemetry
    ledger -- "经过" --> stats
    telemetry -- "token" --> stats
    reconcile -- "冲突的说明" --> stats
    stats -- "统计命令" --> human
```

箭头是信息的去向。派发、送审、退回、提问这类交接由会话自己发消息，不经过服务；提问要等答复的，会话另在账上登记一条等待记录，只写谁在等谁、为什么。需要判断的事由会话或用户决定，服务只登记、通知和核对，不提示下一步，也不改正它发现的问题。

| 概念 | 关系 | 生命周期与范围 |
|---|---|---|
| 项目 | 对应一个 GitHub 仓库和它在本机的几个克隆，条目都属于某个项目 | 登记一次；仓库改名后重新登记，编号不变 |
| 会话 | 登记人、owner、assignee 和通知的接收者都指向它 | 名字不变就是同一个会话；标识每次启动都换 |
| 条目 | 依赖、事件、决策、待定事项、等待记录、agent 归属、引入于和统计信息都指向它 | 长期保留，结束之后可以重新开始 |
| 事件 | 属于一个条目，条目的当前状态和依赖是否满足都由它推导；另外带着为什么做、做了多少 | 影响推导的内容登记之后不修改，登记错的可以删除，删除之后不参与推导，但仍能查到；自报内容可以更正，更正之前的保留 |
| 等待记录 | 由会话登记，属于一个条目或只属于项目，写明谁在等谁或等什么；不参与推导；reconcile 按它扣除所属条目的计时 | 长期保留；会话结束它，条目开工、上车或结束时服务结束其中不再成立的，结束之后不再打开 |
| agent 归属 | 由会话登记，把一个 Workflow 运行或 subagent 对到一个单元或工作项；遥测据此把 token 算到单元，对账据此把 subagent 的 worktree 分支算到单元 | 长期保留；登记错的撤销，撤销留痕 |
| 引入于和代码追溯 | 引入于由 architect 登记在 Bug 修复单元上，写引入缺陷的单元或未查明；代码追溯由服务在单元落地之后算一次，结果连同证据保存 | 长期保留；引入于可以修改，保留修改前后的内容；每次落地一份追溯 |
| 外部情况 | 服务最近一次读到的 issue、分支、worktree、PR、目标分支和 CI | 每次观察之后更新，可以随时重新读取 |
| 变化记录 | 账和外部情况每发生一次别的模块关心的变化就追加一条，通知和对账按次序处理 | 追加之后不修改；服务重启之后从上次处理到的地方继续 |
| 通知 | 由账的变化、外部变化、合并列车的事件或异常产生，发给由条目或合并段得出的会话；会话轮询取得，服务保存每个会话的已读位置和交出位置；会话有有效的订阅时，订阅也把通知推送给它，peers（[REF-peers](../references.md)）的唤醒消息和订阅的推送只让会话来得更早，确认只经查询 | 保留期内可以重新取得；编号是它在变更日志流上的位置，删除之后不复用 |
| 异常 | 每次核对都重新得出，不属于账 | 从发现到情况消失或说明原因 |
| 规则文件 | 由 skill 提供，对账照着它核对流程 | 随 skill 更新，改动后自动生效 |
| 遥测 | 由 Claude Code 在后台发出，按会话标识归到会话名下，模型请求的 token 按 agent 归属算到单元；不属于账，不参与推导、通知和对账 | 原始遥测满保留期删除；每个会话每天的汇总，每个会话每天的调度开销、算到归属上的和没有归属的 token，以及单元的 token 长期保留；服务停着期间的丢失，不补收 |

账保存会话登记的事实；外部情况保存服务自己看到的事实。两者分开存放，对账才有东西可以比对。会话填写的内容可能有错，所以能从 git 和账上得出的都由服务自己得出，只能由会话填写的尽量有另一个来源可以核对，没有的标明是哪个会话写的。异常不是事实，所以不记入账，只有说明原因时，原因作为决策记入账。

### 设计主线

| 问题 | 机制 | 展开位置 |
|---|---|---|
| 会话退出或压缩上下文之后，别人要知道它做到哪里 | 会话登记事件，当前状态由事件推导 | [ledger](modules/design-ledger.md) |
| 会话恢复之后要接着负责原来的条目 | 名字代表身份，标识只说明这次调用来自谁（[ADR-session-key-and-name](../adr/adr-session-key-and-name.md)） | [session](modules/design-session.md) |
| 空闲的会话要得知发生的事 | 通知先保存下来，会话定时调用 `notify.events`，带[最近一份查询应答的 `last`](../glossary.md) 来查询；服务保存每个会话的[已读位置](../glossary.md)和[交出位置](../glossary.md)，会话带来的编号不大于交出位置才采用，否则从已读位置之后返回（[ADR-notify-polling](../adr/adr-notify-polling.md)）。通知编号是通知在 speed 变更日志流上的位置（[ADR-notify-numbers-on-changelog](../adr/adr-notify-numbers-on-changelog.md)） | [notify](modules/design-notify.md)、[skill](modules/design-skill.md#查询通知) |
| 轮询的周期长，会话得知太晚 | [唤醒通道](../glossary.md)是[有效的订阅](../glossary.md)和 peers，两条按通知分工：会话打开 MCP 事件订阅 `notify.event` 的，订阅把发给它的通知推送给它（[ADR-mcp-push-events](../adr/adr-mcp-push-events.md)）；peers 启用、会话有有效地址的，订阅没有写出的通知由服务经[专用话题](../glossary.md)发一条只写编号的消息[唤醒](../glossary.md)它（[ADR-peers-wake](../adr/adr-peers-wake.md)）。两条都没有的会话只靠轮询。唤醒通道生效的会话把轮询拉长。轮询不是唤醒通道，它始终可用，唤醒通道只缩短延迟 | [notify](modules/design-notify.md)、[peers](modules/design-peers.md)、[session](modules/design-session.md) |
| 合并段的结果和目标分支的变化要让有关的会话得知 | `train` 的事件作为 `notify` 的一个变化来源，接收者按事件的种类得出：合并段的通知发给账上上车记录所属单元的 owner 和 assignee，以及提交合并段的会话；目标分支的通知发给项目里条目的 owner 和未结束单元的 assignee；引起这件事的会话不收，`target-capacity-available` 除外。合并段的历史用 `train.segment` 查 | [notify](modules/design-notify.md)、[train](modules/design-train.md) |
| 一条变化反复处理失败时，后面的通知不能跟着停下 | 连续失败的变化[搁置](../glossary.md)起来定时重试，`reconcile` 为它提出异常 | [notify](modules/design-notify.md)、[reconcile](modules/design-reconcile.md) |
| 落地不能依赖某个会话在场 | 服务观察目标分支，登记过的合并段末端进入目标分支就登记落地（[ADR-landing-from-target](../adr/adr-landing-from-target.md)） | [ledger](modules/design-ledger.md)、[external](modules/design-external.md) |
| 服务随时可能停止，通知不能丢 | 变化先写进数据库，处理位置与处理结果在同一个事务里提交 | 数据流、数据一致性与事务边界 |
| 会话会漏做、做错或停住 | 定时把外部情况、账和规则文件相互比对，提出异常 | [reconcile](modules/design-reconcile.md) |
| 单元越做越大，一轮评审审不透，architect 自己不一定察觉 | 规则文件写出规模上限，对账拿账上的计划规模和改动规模比较，超过的提示 owner；只提示不拒绝，再拆还是说明原因由 owner 决定，说明之后不再提示 | [reconcile](modules/design-reconcile.md#规模上限) |
| 会话停下来等别人或等条件时，账上只看到一段空白 | 会话登记等待记录，服务在条目开工、上车和结束时结束不再成立的，对账核对它是否还成立、开得是否太久 | [ledger](modules/design-ledger.md#等待记录)、[reconcile](modules/design-reconcile.md#等待记录) |
| 流程改变时不改服务 | 流程的预期写在规则文件里，服务不认识流程 | [skill](modules/design-skill.md)、[reconcile](modules/design-reconcile.md) |
| 会话停在对话框上没人答，一对会话都停工，而它自己发不出求助 | [看护会话](../glossary.md)在 tmux 里用 devflow-workflow 的启动脚本创建会话，监视它们的控制台，在能判断的范围内答复；它不在服务里，对服务只读 | [sessions-skill](modules/design-sessions-skill.md) |
| 账上看不到会话内部的经过，而遥测的量比账大得多 | 服务接收会话的遥测，存进同一个数据库（[ADR-telemetry-in-service](../adr/adr-telemetry-in-service.md)）；处理函数只放进队列，一个写者分批写入，不挡住记账 | [telemetry](modules/design-telemetry.md) |
| 一个会话同时做几个单元，遥测分不出 token 花在哪个单元上 | 会话登记它启动的 Workflow 和派出的 subagent 为哪个条目工作，写者顺着请求带的 agent 编号找到最近一级登记（[ADR-tokens-by-agent-link](../adr/adr-tokens-by-agent-link.md)） | [telemetry](modules/design-telemetry.md#token-的归属)、[ledger](modules/design-ledger.md#ledgerlink_agent) |
| 用户要看清一段时间里的经过，改进流程 | 回放把账、等待、异常和遥测按时间放在一起播放；统计命令按项目和日期给出单元和会话的数字，以及缺陷出自哪些单元 | [dashboard](modules/design-dashboard.md#回放)、[stats](modules/design-stats.md) |
| 缺陷来源每次统计都重新追溯是浪费，提交也可能已经清除 | architect 建立 Bug 修复单元时登记引入于；单元落地之后服务追溯一次并保存，对账比较两处，统计只读存好的结果 | [ledger](modules/design-ledger.md#代码追溯)、[reconcile](modules/design-reconcile.md#缺陷来源)、[stats](modules/design-stats.md#缺陷来源) |
| 会话要把合并请求交给本机队列，且把写 GitHub 限制在最小范围 | `train.enabled` 缺省为 `true`，显式 `false` 关闭；装配 `train` 模块时使用共享 GitHub 客户端，每个项目一个 `Service`，只对检查请求、落地和清理写 GitHub | [train](modules/design-train.md)、[github](modules/design-github.md) |
| 用户和运维要查看合并列车状态、变化、报告和指标，指标按需开启 | observe 把 train 的读取结果投影为带版本的视图、游标变更、报告和 Prometheus 文本；`observe.enabled` 缺省为 `true`（显式 `false` 关闭，且启用要求 train 启用），`observe.metrics` 缺省为 `false`，指标只在 `api` 端点提供 | [observe](modules/design-observe.md) |
| 读不到外部系统时，看起来像一切正常 | 读不到本身就是一条异常，期间暂停依赖它的核对和计时 | 失败与降级 |

## 模块依赖图

```mermaid
graph TD
    host["host"] --> dashboard["dashboard"]
    host --> observe["observe"]
    observe --> train["train"]
    observe --> external["external"]
    host --> stats["stats"]
    host --> train["train"]
    dashboard --> reconcile["reconcile"]
    dashboard --> notify
    reconcile --> notify["notify"]
    notify --> ledger["ledger"]
    ledger --> session["session"]
    dashboard --> telemetry["telemetry"]
    stats --> reconcile
    stats --> telemetry
    telemetry --> ledger
    session --> external["external"]
    session -->|启用 peers 时| peers["peers"]
    train --> session
    train --> external
    notify -->|启用 train 时| train
    notify --> session
    notify --> external
    notify -->|启用 peers 时| peers
    host -->|启用 peers 时| peers
    peers --> broker["peers Broker"]
    host --> speed["speed 的模块"]
    notify -->|changelog.Log、changelog.Starter，可选 events.Registry| speed
    external --> remote["GitHub 和 git 仓库"]
    reconcile -->|读取 rules.yaml| skill["skill"]
    sessions["sessions-skill"] -->|用启动脚本 cr.sh 启动会话| skill
    sessions -->|只读 GET /api/v1/dashboard| dashboard
    testing["testing"] -.-> host
```

箭头从依赖的一方指向它依赖的一方。图中只画相邻的依赖，每个模块可以依赖它下面的任何一个业务模块，不能依赖上面的。除 `peers` 外，业务模块都使用 speed 的 HTTP 和数据库模块，图中只画出由 `host` 装配；`peers` 只有进程内接口，不访问数据库。`notify` 另外依赖 speed 的 `changelog.db` 模块交付的 `changelog.Log` 和 `changelog.Starter`（speed `pkg/changelog/changelog.go`），在调用方的事务里把通知追加到变更日志流，并在升级时接续流的位置；它可选地依赖 speed mcp 模块的 `events.Registry`，取到时登记事件类型 `notify.event` 的来源。`notify` 还可选地依赖 `metrics` 模块的 `metrics.Recorder`，取到时记通知的交付时延，取不到时不记；`metrics` 只在观察面与指标同时启用时装配，图中不画。`external` 是唯一在本机执行 git 命令、访问项目克隆的模块实现，也是 GitHub 与 git 访问的唯一提供方；`internal/external/github` 是 `external` 与 `train` 共用的唯一 GitHub 客户端实现，不另设子包。`train` 通过 `external` 做段校验与差异读取，并经共享客户端读写 GitHub；共享客户端的写操作只供 `train` 在启用时用于检查请求、落地和清理，其余读取保持只读。`external` 自己只读观察，也不保存 train 的目标队列、合并段或清理状态。`train` 模块缺省由 `host` 装配（`train.enabled` 缺省 `true`），显式 `train.enabled: false` 才从运行时模块列表去掉，配置即使关闭也会校验；显式关闭时模块列表、MCP 工具、路由、`notify` 的 train 事件来源和后台工作都与未接入合并列车时相同，全新或纯基线数据目录的迁移和 schema 指纹也不含 train，已有数据目录记录了 train 迁移时已发布的 train 迁移仍作为休眠 schema 参与迁移和指纹，pending train 迁移照常执行，表和记录保留。`observe` 是只读投影，直接调用 `train.ManagerService` 解析项目后的 `Service` 读取视图、事件、报告与配置，也读取 `external` 的项目列表；它不持有 train 状态、不写数据库、不调用 GitHub，缺省由 `host` 装配在 `stats` 之后、`dashboard` 之前（`observe.enabled` 缺省 `true`），显式 `observe.enabled: false` 时才不装配；有效的 observe 启用要求 train 启用，train 关闭而 observe 仍有效启用时按配置错误拒绝启动，不自动关闭 observe。`observe.metrics` 缺省仍为 `false`；metrics 为 true 时要求 observe 但有效启用（缺省 observe 启用时可直接开启，显式 `observe.enabled=false` 时按配置错误拒绝），只有两者都为 true 才装配 `internal/metrics`、观察中间件与 OTel 回调，指标只挂 `api` 端点的 `/api/v1/observe/metrics`，不提供 ops `/metrics`。`LoadConfig` 给出这些生产缺省值；Go 零值 `Config{}` 与测试 Harness 仍显式保持基线关闭，这是测试隔离基线，不是生产缺省。`reconcile` 只读取 skill 的规则文件，服务的代码不依赖 skill。`sessions-skill` 不在服务里，服务的代码不依赖它；它经 HTTP 只读 Dashboard 的数据接口，不调用 MCP 工具。`testing` 用虚线，表示只在测试中装配。

`telemetry` 在 `ledger` 之上：它调用 `ledger` 读 agent 归属，调用 `session` 认出会话，被 `dashboard` 和 `stats` 调用，与 `notify`、`reconcile` 和 `observe` 互不调用。`stats` 只被 `host` 调用，读取 `reconcile`、`ledger`、`telemetry`、`session` 和 `external`，与 `dashboard`、`notify` 和 `observe` 互不调用；它从 `reconcile` 只读冲突的异常是否说明过原因。`observe` 只读取 `train` 和 `external`，不依赖 `dashboard`，与 `stats`、`telemetry`、`ledger`、`notify`、`reconcile` 互不调用；`train` 也不依赖 `observe`。

`peers` 在最下层，是仓库里唯一导入 peers SDK 的包，不依赖任何业务模块；`peers.enabled` 缺省为 `true`，显式 `false` 时不装配。`session` 从它取得专用话题的名字，`notify` 经它列出专用话题、向会话发送唤醒消息。`notify` 在 train 启用时读取 `train` 的事件和提交合并段的会话，`train` 不依赖 `notify` 和 `ledger`。`notify` 另外向下调用 `ledger` 找合并段所属的单元和未结束单元的 assignee，调用 `session` 列出全部会话记录、读会话保存的 peers 地址、取得订阅者的标识被接替时关闭的通道，调用 `external` 数出一个 issue 上两个处理位置之间已经处理过的评论。`reconcile` 经 `Shelved` 读取 `notify` 搁置的变化，`dashboard` 经 `ReadStates` 和 `Shelved` 读取会话最近一次查询的时间、已读位置、交出位置、[未读](../glossary.md)条数、最早未读时间、最早[未交出](../glossary.md)时间、唤醒状态和认不出项目的搁置的变化。`notify` 要知道异常是否还开着，但它在 `reconcile` 之下：它声明接口 `AnomalyStates`，由 `reconcile` 实现，`notify` 不导入 `reconcile`；`notify` 先于 `reconcile` 构造，`host` 在两个模块都构造完、启动之前把实现交给 `notify`，见 [host](modules/design-host.md#对业务模块的约定)。

`host` 按依赖由 speed 的 Kahn 排序启动业务模块，启用全部模块时实际顺序为 `external`、`peers`、`session`、`ledger`、`telemetry`、`train`、`notify`、`observe`、`reconcile`、`dashboard`、`stats`，停止顺序相反；`external` 在 `peers` 之前启动，`peers` 在 `session` 和 `notify` 之前启动，speed 的 `changelog.db` 排在 `notify` 之前，`notify` 的迁移阶段在 `session` 和 `changelog.db` 之后（[host](modules/design-host.md)）；这只是启动的次序，不是调用。

上层需要下层的数据时直接调用；下层发生的变化由上层自己来取，下层不调用上层。

## 逻辑部署架构

```mermaid
graph TD
    subgraph machine["开发机"]
        sessions["Claude Code 会话"] -->|MCP| service["devflow 服务"]
        sessions -->|OTLP，遥测| service
        browser["浏览器"] -->|HTTP，只读| service
        cli["devflow 命令行"] -->|HTTP，登记项目、只读的统计| service
        service --> data[("数据目录：数据库、日志、迁移安全快照、schema 指纹、专用话题")]
        service -->|读取，抓取目标分支；落地写入| clones["本机的克隆和 worktree"]
        service -->|只读| rules["skill 的 rules.yaml"]
        sessions -->|提交、分支、worktree| clones
        service -->|peers SDK：登记、列出专用话题、发送唤醒| broker["peers Broker"]
        sessions -->|peers 工具：读出地址、加入专用话题、互发消息| broker
        broker -->|唤醒消息、会话之间的消息| sessions
        service -.->|MCP 事件订阅 notify.event 的推送| sessions
        supervisor["看护会话"] -->|tmux：创建 pane，用 cr.sh 起会话，读屏，发送按键| tmux["tmux"]
        tmux -->|pane 里运行| sessions
        supervisor -->|HTTP，只读 Dashboard 的数据接口| service
        supervisor -->|peers 工具：控制话题里的消息| broker
        broker -->|控制话题里的消息| sessions
    end
    service -->|读；检查请求、落地与清理写| github["GitHub"]
    sessions -->|issue、评论、PR| github
```

一台机器只有一个服务进程，管理全部已登记的项目（REQ-operations-001、REQ-operations-002）。服务由操作系统托管，不随会话退出（REQ-operations-003）。运行期间数据库只由服务进程打开，命令行登记项目时调用服务的接口。

peers Broker 是本机另外安装的进程，不归服务管理。服务启用 peers 时作为一个 agent 登记到 SDK 缺省选中的本机 Broker，与会话的 peers 适配器用的是同一个，Broker 不在或连不上时服务照常运行，只是没有 peers 唤醒（REQ-operations-032）。话题名在已配对的 Broker 之间通用，专用话题的名字带随机串，不同机器上的服务和会话因此各在各的话题里，见 [peers](modules/design-peers.md)。

[看护会话](../glossary.md)是用户自己的一个 Claude Code 会话，不是服务的一部分，也不登记到服务。它经 tmux 在 pane 里用 devflow-workflow 的启动脚本创建 architect 和 engineer 会话，读它们的屏幕，在它们停住时发送按键；它经 HTTP 只读服务的 Dashboard 数据接口，用来判断项目是否登记、避开在用的会话名；它和它创建的会话经 peers 工具在[控制话题](../glossary.md)里互发消息，控制话题与服务的专用话题不是同一个。没有 Broker 时看护会话照常创建和监视会话，只是不建控制话题。详见 [sessions-skill](modules/design-sessions-skill.md)。

服务直接使用项目在本机的克隆，不另存仓库。本地的分支、worktree 和没有推送的提交从克隆里读；目标分支在远端有变化时，用 `git fetch` 抓取这一个分支，再判断合并段有没有落地。服务在本机克隆里不创建提交，不改动分支和工作区；合并列车落地只在启用合并列车时通过 GitHub API 更新目标引用、检查请求和合并段分支，未启用时服务对 GitHub 只读，见 [external](modules/design-external.md#读取远端)。

devflow 是单一的服务进程：同一个进程、同一个 SQLite 数据库和同一个 MCP 服务（`devflow`，监听 `/mcp`）承载记账、通知、对账、遥测以及缺省装配、可显式关闭的合并列车和观察面，不启动独立的合并列车进程，也不配置独立的 MCP 服务。所有 train 工具以 operationId 在 `devflow` 服务下以 `mcp__devflow__train_*` 提供。同一 MCP 服务只声明一个事件类型 `notify.event`，由 `notify` 声明，推送发给订阅会话的通知，守卫是不导出为工具的只读操作 `notify.state`；train 不声明事件类型（[ADR-mcp-push-events](../adr/adr-mcp-push-events.md)）。`notify.events` 是唯一的轮询接口，合并段的结果和目标分支的变化也作为通知经它交给会话，train 没有自己的事件接口。合并段的提交、检查和落地由服务内的 `train` 模块配合共享 GitHub 客户端完成；会话仍通过工具提交合并段并登记上车。合并列车缺省装配（`train.enabled` 缺省 `true`），装配时注册其路由、MCP 工具、`notify` 的 train 事件来源、迁移和 schema 指纹贡献，所有已登记项目都使用 train 模块；显式 `train.enabled: false` 关闭时不装配 train 运行时，路由、MCP 工具、`notify` 的 train 事件来源和后台工作都不存在，已有数据目录记录了 train 迁移时已发布的 train 迁移仍以休眠 schema 参与迁移和指纹，表和记录保留。`observe` 也缺省装配（`observe.enabled` 缺省 `true`），显式 `observe.enabled: false` 才关闭；观察面启用要求合并列车启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按配置错误拒绝启动，不自动关闭 observe。`observe.metrics` 缺省为 `false`；观察面缺省启用时 `observe.metrics: true` 可直接开启指标，显式关闭 observe 时仍按配置错误拒绝；只有观察面与指标同时启用时才装配 `metrics` 模块、观察中间件和 OTel 回调，显式关闭时不暴露 observe 路由、MCP 工具、metrics 模块、中间件或 OTel。缺省配置在已有非空基线数据库上首次启动会先保存一次迁移安全快照，再执行 train 迁移并更新 schema 指纹；空数据库不创建备份。Task 3 不发布 observe 的 OpenAPI 路径，未来 phase 4 的 fragment 使用确认的 `devflow.observe.*` 名称且仍不暴露 MCP 工具。

## 模块间调用关系

下表是模块之间的全部接口，列出由谁提供、谁使用和调用的含义。签名、参数和返回写在提供接口的模块的文档里。

| 提供方 | 接口 | 使用方 | 含义 |
|---|---|---|---|
| `external` | 登记项目、加入克隆 | `host`、`session` | 按本机路径登记或更新项目；由会话所在的目录得出克隆和项目，把克隆记入项目 |
| `external` | 查项目 | 全部业务模块 | 按名字、不分大小写地找到项目；没有登记的报错并列出已登记的 |
| `external` | 共享 GitHub 客户端 | `train` | `internal/external/github`；`external` 与 `train` 共用同一实现，`train` 用它读取和写入检查请求、目标分支与清理，写操作只在 train 启用时可用（`train.enabled` 缺省 `true`，显式 `false` 关闭）；`external` 不保存任何 train 状态 |
| `external` | 外部情况 | `ledger`、`notify`、`reconcile`、`stats` | 最近一次观察的结果，以及每个来源最近读成功的那一轮开始的时刻和读不到的时段 |
| `external` | 外部变化 | `ledger`、`notify` | 新评论、目标分支移动、目标分支 CI 的结束、失败和恢复，按次序读取 |
| `external` | 已处理的评论 | `notify` | `notify` 给出一个 issue、external 处理位置的上下界和要排除的序号，返回下界之后、上界及之前、不在排除之列的评论的条数和最近一条的时间；排除的是 `notify` 搁置的外部变化 |
| `external` | 有评论的 issue | `notify` | 升级时列出有升级之前的评论的每个 issue，`notify` 在迁移阶段为它们各建一条评论位置 |
| `external` | 查提交 | `ledger`、`reconcile` | 提交是否存在、是否在目标分支上，哪些提交从某个提交不可达，一个合并段含哪些提交 |
| `external` | 改动规模 | `ledger` | 一段改动有几个提交，代码、测试、文档和生成的文件各增加、删除多少行 |
| `external` | 立即观察 | `reconcile` | 不等下一轮，马上重新读取一个项目 |
| `external` | 写入的提交 | `ledger` | 一个提交改掉和删掉的行在它之前由哪些提交写入，供代码追溯 |
| `session` | 识别调用者 | 全部提供工具的模块 | 一次请求来自哪个会话、默认指哪个项目；observe 的 JSON 路由不使用会话默认项目 |
| `session` | 查会话 | `ledger`、`notify`、`reconcile`、`dashboard`、`stats` | 名字与会话编号互查，编号用于保存，名字用于显示；最近一次登记名字的时刻；`CurrentOf`：编号当前由哪个会话负责，`notify` 和 `reconcile` 用它把已经注销的会话的接收者改投给接手的会话，`ledger` 用它在拒绝写入已经注销的会话时写明最终接手的会话 |
| `session` | 会话记录和 peers 地址 | `notify` | 列出全部会话记录，供每个会话的查询记录和唤醒状态逐条给出；一个会话保存的 peers 地址，以及全部会话的地址；`Displaced`：请求上下文里的标识的接替通道，这个标识被接替的事务提交之后关闭，订阅据此不再匹配并立即结束 |
| `ledger`、`notify` | 移交步骤 | `session` | 按用户的答复移交或注销离线会话时，在 `session` 的写事务里执行的一步：`ledger` 转条目、派发和开着的等待记录，`notify` 重发未读通知；会话主动退出前注销自己时同样执行；接口 `HandoverStep` 由 `session` 声明，`host` 在全部模块构造之后、启动之前交给 `session` |
| `session` | 由标识查会话 | `telemetry` | 标识属于哪个会话，已被接替的标识也算 |
| `telemetry` | 最近收到遥测的时刻 | `dashboard` | 每个会话最近一次收到并写入的遥测是什么时候到达的 |
| `telemetry` | 回放的活动和明细 | `dashboard` | 会话按时间段的活动、每日汇总、原始的明细、每天丢弃的条数，以及原始遥测从什么时候起还在 |
| `telemetry` | token 和会话的用量 | `dashboard`、`stats` | 每条 agent 归属的 token，以及按天的合计；会话按天的调度开销、算到归属上的和没有归属的 token、请求次数和按工具名的调用 |
| `telemetry` | 接收地址 | `host` | 挂在 `otel` 端点上的处理函数 |
| `ledger` | 查询账 | `notify`、`reconcile`、`dashboard`、`stats`、`telemetry` | 条目和推导出来的当前状态、事件和它们的自报内容、改动规模、依赖是否满足、待定事项、决策、等待记录、agent 归属、引入于和代码追溯的结果、统计信息，以及本机有没有进行中的工作 |
| `ledger` | 一段时间的经过 | `dashboard`、`stats` | 时间段里的事件和它们登记的起因，某一时刻各条目的状态，按结束的时刻选出的条目 |
| `ledger` | 账的变化 | `notify`、`reconcile`、`telemetry` | 登记和更正的事件、得出的改动规模、依赖变为满足或不满足、任务的单元全部结束、待定事项有结果、agent 归属的登记和撤销，按次序读取 |
| `ledger` | 提交属于哪个单元 | `notify`、`reconcile` | 由登记过的合并段和落地提交得出；`notify` 另外按 train 合并段的分支和末端提交找到登记了上车、没有删除的单元 |
| `ledger` | 未结束单元的 assignee | `notify` | 一个项目里未结束单元的 assignee，供目标分支的通知 |
| `ledger` | 条目的写法 | `reconcile` | 把条目编号和 issue 的写法换成条目 |
| `ledger` | 登记决策 | `reconcile` | 说明异常的原因时，在同一个事务里记入账 |
| `ledger` | 服务提出的问题 | `notify` | 会话标为离线时，`notify` 在自己的写事务里提出一条要用户决定的待定事项，会话回来或注销时结掉，与 `reconcile` 调用登记决策相同，仍是一张表一个模块写；`notify` 提问时在事务之外列出 peers 专用话题，判断会话的 peers 地址够不够得着 |
| `notify` | 发出通知 | `reconcile` | 在同一个事务里，把一组同类异常作为一条通知追加到变更日志流并保存下来；`notify` 从变更日志得知提交，由它唤醒接收者，调用方在提交之后不调用 `notify` |
| `notify` | 搁置的变化 | `reconcile`、`dashboard` | 处理器搁置的全部变化和各自所属的项目；`reconcile` 据此提出 `notification-shelved`，`dashboard` 显示认不出项目的 |
| `notify` | 会话的查询和唤醒 | `dashboard` | 每条会话记录最近一次调用 `notify.events` 的时间、已读位置、交出位置、未读条数、最早未读时间、最早未交出时间和唤醒状态 |
| `reconcile` | 异常的状态 | `notify` | 一组异常编号里已经说明原因或已经消失的；接口由 `notify` 声明、`reconcile` 实现，`host` 在两个模块都构造完、启动之前交给 `notify`；没有交给时 `notify` 省略 `closed_anomalies` |
| `reconcile` | 当前的异常 | `dashboard` | 异常清单，包括服务自己的故障 |
| `reconcile` | 自报内容的质量 | `dashboard` | 近一段时间应当写的、漏写的、不一致的处数和更正的次数 |
| `reconcile` | 异常的历史和停机的时段 | `dashboard` | 一段时间里成为过异常的全部异常，以及服务没有运行的时段 |
| `reconcile` | 冲突的说明 | `stats` | Bug 修复单元的引入于与代码追溯冲突的异常是否说明过原因，以及原因 |
| `train` | `ManagerService` 与按项目的 `Service` | `host`、`observe` | 由 `host` 装配、按项目解析；`observe` 只调用状态、事件、报告和配置的只读读取；`ManagerService` 还提供 Start、Stop、Resolve |
| `train` | 事件来源 | `notify` | 按 `train_events` 的编号顺序读某个编号之后的事件，带所属项目和引起事件的会话；合并段的事件另带合并段的分支、末端提交和提交它的会话，这几项读自事件行的内部列，不依赖合并段记录；仍保留的最早编号和最新编号；事件写入之后的信号 |
| `train` | 目标不可用区间 | `reconcile` | `TargetUnavailableReader`：按项目和 target 只读返回目标不可用的区间，使用调用方传入的事务，不写库、不访问 GitHub；`train.enabled: false` 时没有提供者，`reconcile` 把它当作可选依赖 |
| `train` | 合并段检查耗时 | `dashboard` | `CheckDurationReader`：按项目只读返回各合并段第一次检查从最早开始到最晚结束的用时，使用调用方传入的事务，不写库、不访问 GitHub；`train.enabled: false` 时没有提供者，`dashboard` 把它当作可选依赖，CI 耗时照没有记录显示 |
| `peers` | 专用话题 | `session` | `Topic`：专用话题的名字，放进登记和改名的应答 |
| `peers` | 列出和发送 | `notify` | `Registered`：服务是否已经登记到 Broker 并加入专用话题；`OnRegistered`：每次登记成功时调用的回调，回调都返回之后 `Registered` 才为真，回调里不调用本模块的方法，见 [peers](modules/design-peers.md)；`Members`：专用话题里除服务自己之外的[唯一地址](../glossary.md)；`Send`：向一个地址发送一条消息，区分目标不在、目标不在同一个话题和消息没写进去这几种错误 |
| `observe` | 只读观察接口 | `host`、Dashboard/CLI 的 HTTP 调用方 | `api` 端点的四个 JSON 只读路由和可选的 Prometheus 指标路由；不导出为 MCP 工具，不持有状态 |
| `dashboard` | 网页文件 | `host` | 用来装配网页的端点 |
| `stats` | 统计接口和渲染 | `host` | 两个只读接口挂在 `api` 端点上；命令行用它的渲染函数输出表格和 CSV |

推导只做一次：当前状态、是否已结束、依赖是否满足、正被哪一步的依赖挡住和平时用时都由 `ledger` 算出，其他模块不从事件重新推导。

下面是单元落地之后的调用次序，落地的通知编号是 42：

```mermaid
sequenceDiagram
    participant G as GitHub 和 git
    participant X as external
    participant L as ledger
    participant N as notify
    participant E as engineer-1
    participant R as reconcile
    X->>G: 查询远端，目标分支有变化时抓取
    X->>X: 同一事务：更新外部情况，追加“目标分支移动”
    X-->>L: 唤醒
    L->>X: 上车之后没有下车和落地的合并段，末端在不在目标分支上
    L->>L: 同一事务：登记 landed、用时，追加账的变化
    L-->>N: 唤醒
    N->>N: 同一事务：查表、追加到变更日志流得到编号 42、保存通知和名单、前移处理位置
    N-->>E: 从变更日志得知提交之后经 peers 唤醒：New notifications up to 42. Call notify.events with woken=42.
    L-->>R: 唤醒
    R->>R: 下一轮核对时，分支和 issue 还没有清理
    E->>N: notify.events：after 写最近一份查询应答的 last，因唤醒而来的另带 woken=42
    N-->>E: 立即返回：单元落地，交出位置前移到 42
    Note over R: 超过宽限时间仍没有清理才提出异常
```

图中的会话没有有效的订阅。会话有有效的订阅时，订阅把 42 号通知作为 `notify.event` 的事件推送给它，给它的 peers 唤醒等满一个合并周期，到期时 42 号已由订阅写出的不再经 peers 唤醒；会话因推送的事件而来查询时，`after` 照样写最近一份查询应答的 `last`，另带 `pushed=42`。`woken` 只写 peers 唤醒消息里的编号，`pushed` 只写推送的事件的编号，两者都不作 `after`，见 [notify](modules/design-notify.md)。

模块之间的唤醒只让下一步尽快开始，不携带内容，漏掉也不影响结果：`ledger`、`notify` 和 `reconcile` 启动时和之后定时从自己的处理位置继续读取。对会话的唤醒同样只缩短延迟：没有生效的唤醒通道或者唤醒没有到达的会话，下一次轮询取得同样的通知，见 [notify](modules/design-notify.md)。

## 数据流

```mermaid
flowchart LR
    tools["会话调用工具"] --> ledger["账"]
    observe["external 定时观察"] --> facts["外部情况"]
    observe --> echanges["外部变化"]
    echanges -->|落地、CI 耗时| ledger
    ledger --> lchanges["账的变化"]
    lchanges --> lookup["notify 查表"]
    echanges -->|评论、CI 失败和恢复| lookup
    tevents["train 的事件"] -->|合并段失败、作废和落地被拒，目标分支的变化，列车空出位置| lookup
    lookup --> notifications["通知和名单"]
    lookup -->|连续失败的| shelf["搁置的变化"]
    ledger --> check["reconcile 核对"]
    facts --> check
    shelf --> check
    rules["rules.yaml"] --> check
    check --> anomalies["异常清单"]
    anomalies -->|新出现的| notifications
    notifications --> push["唤醒：订阅推送 notify.event"]
    notifications -->|订阅没有写出的| wake["唤醒：peers 消息"]
    notifications --> list["会话用 notify.events 查询"]
    push --> list
    wake --> list
    ledger --> page["Dashboard"]
    anomalies --> page
    list -->|最近一次查询、已读位置和交出位置| page
    notifications -->|未读和未交出| page
    otlp["Claude Code 发出遥测"] --> queue["telemetry 的队列"]
    queue -->|写者分批| tstore["原始遥测和汇总"]
    lchanges -->|agent 归属| tstore
    tstore -->|最近收到的时刻| page
    ledger --> replay["回放"]
    anomalies --> replay
    tstore -->|活动和明细| replay
    ledger --> statsn["统计命令"]
    tstore -->|token 和用量| statsn
    facts -->|issue 的类型| statsn
    anomalies -->|冲突的说明| statsn
```

通知的来源如下：

- 账的变化。会话登记一件事，`ledger` 在写入的事务里比较前后的推导结果，把依赖变为满足或不满足、任务的单元全部结束一并追加为变化。变化在当时就已确定，之后账再改变也不影响它，`notify` 不需要自己推导。
- 外部变化。`external` 按历史增量读取上一位置之后的评论和目标分支上结束的 CI，追加新评论、CI 失败和恢复，见 [external](modules/design-external.md)。落地不从这里直接通知，先由 `ledger` 登记，再作为账的变化通知。
- train 的事件。启用 train 时，`train` 写入事件之后发信号，`notify` 立即处理其中合并段失败、作废和落地被拒，目标分支的变化，以及满员的列车空出位置。合并段落地不从这里通知，由 `ledger` 登记落地之后作为账的变化通知。
- 异常。`reconcile` 核对之后，把新出现的异常交给 `notify` 保存为通知。

`notify` 处理每条变化时查[事件与接收者的表](modules/design-notify.md)，按事件的种类得出名单：账的变化、外部变化和异常取条目当时的 owner 和 assignee；train 的合并段事件取账上上车记录所属单元的 owner 和 assignee，再加上提交合并段的会话；train 的目标分支事件取项目里条目的 owner 和未结束单元的 assignee；train 的事件去掉引起它的会话，`target-capacity-available` 除外。名单为空的不产生通知，也不占用编号。同一条变化持续处理失败的，`notify` 把它[搁置](../glossary.md)，继续处理后面的变化，`reconcile` 为有搁置的变化的项目提出异常。

通知在保存它的事务里追加到变更日志流 `notify.notifications`，编号就是它在流上的位置（[ADR-notify-numbers-on-changelog](../adr/adr-notify-numbers-on-changelog.md)）；通知的内容只在 `notify` 的表里，查询读表，不读变更日志。通知提交之后，接收者有有效的订阅的，订阅把通知推送给它；`notify` 从变更日志得知提交，经 peers 唤醒有有效地址、订阅没有写出这条通知的接收者，见 [notify](modules/design-notify.md)。会话查询时带最近一份查询应答的 `last`，服务为每个会话保存已读位置、交出位置和最近一次查询的时间；推送和唤醒都不改变它们。Dashboard 显示每个会话最近一次查询的时间、未读条数和最早未读时间，并按最早未交出时间标出需要关注的会话。

异常有两种触发方式：每个核对周期核对全部项目；账的变化里出现任务完成时，立即核对这个任务和它的单元。立即核对之前先重新观察一次外部系统，因为清理和关闭 issue 刚刚发生。

遥测走另一条路：Claude Code 每隔几秒把一批指标和事件发到 `otel` 端点，`telemetry` 认出会话、筛掉不保存的内容之后放进内存里的队列，由它的写者分批写入，写入时按账上的 agent 归属把模型请求的 token 算到单元。遥测不产生变化记录，不进入通知和对账。Dashboard 用它判断会话有没有收到遥测，统计里的 Token usage 用它算单元的 token，回放用它画会话的忙闲，统计命令用它算单元和会话的 token。

## 跨切面设计

### 调用者和项目

会话的每个请求都带一个请求头，由启动脚本在启动会话时放进环境变量，再由 MCP 配置引用：

| 请求头 | 内容 | 缺少时 |
|---|---|---|
| `Devflow-Session` | 会话标识 | 工具一律拒绝（REQ-session-003） |

标识必须由请求头带：每次调用都要用到它，而会话压缩上下文之后可能忘记，subagent 也不知道。会话所在的目录和项目只在登记名字时用一次，由会话作为参数传给 `session.register`，服务把它们与仓库的 `origin` 和以前的登记互相核对，对不上就拒绝，通过之后记在会话上。

遥测不经过 MCP，不带这个请求头。启动脚本把同一个标识写进遥测的资源属性 `devflow.session`，`telemetry` 由它找到会话，见 [telemetry](modules/design-telemetry.md#会话标识)。

哪些值按缺少处理见 [session](modules/design-session.md#请求头)。speed 的 MCP 模块把工具调用转成同一进程内的 HTTP 请求，请求头原样保留，所以 `session` 只在一处读取请求头。MCP 事件订阅的请求 `events/stream` 同样经过 `session` 的中间件，订阅者由它写进请求上下文的标识认出；speed 打开订阅和定期核对时重放守卫 `notify.state`，重放带着同样的请求头，中间件不把它记为工具调用，见 [session](modules/design-session.md#请求头)。subagent 的请求头与主会话相同，调用自然算在会话名下（REQ-session-013）。

一次调用指哪个项目，依次由参数里带项目的条目写法、参数 `project`、会话登记时的项目决定（REQ-session-014）。三处都只接受全名，由 `external` 统一查找。`train` 的 HTTP 路由和 MCP 工具沿用这个规则：`project` 查询参数可省略并由会话默认项目补齐，没有会话的 HTTP 调用必须显式给出 project；项目不存在返回 `not-found`，格式或参数不合法返回 `invalid-argument`。`observe` 的四个 JSON 路由必须显式给出 `project`，不读取会话默认项目；`observe.metrics` 的 `project` 可选，省略时采集全部已登记项目，并在每个样本上带 `project`（`owner/repo`）标签。

登记人只取自请求头得出的会话，工具没有填写登记人或时间的参数（REQ-ledger-012）。服务自己登记的事没有登记人，显示为“service”。

### 错误模型

工具失败时返回统一错误响应（`application/problem+json`），MCP 客户端看到的是标为错误的工具结果。所有模块（包括 `train` 和 `observe`）只用一种错误类型 `internal/apperr.Error`。`type` 的唯一前缀是 `urn:devflow:` 加错误码，`detail` 用英文写明原因和有关的值，例如已登记的项目有哪些。每个错误码在 `internal/apperr` 的统一目录里对应一个状态码和默认标题；没有另外指定标题的错误用这个默认标题。下表是全部 29 个错误码：

`apperr.Error` 保留 `Code`、`Detail` 和 `Cause`，另外可带发生处的 `Title`、放在错误响应顶层的扩展字段 `Extensions`，以及响应头 `Headers`。配置校验错误不单独成类型：`apperr.NewConfigError` 返回错误码为 `config-error` 的 `*apperr.Error`，`ConfigParts()` 取出键、值和原因，错误文字仍是 `config-error: <key> (<value>): <reason>`。`host` 只注册一个 `speedhttp.ErrorResponder`，由 `apperr.Module()` 提供，扩展字段、响应头和 JSON 编码都由它写出，`train` 和 `observe` 的错误也交给它。同一个 `apperr.Responder` 还提供可选的 `speedhttp.FailureGrader`，接管 speed 对 operation 返回失败的日志分级：已由 `apperr.Handler` 记录过的 `*Error` panic 不再记录；请求上下文因 `context.Canceled` 结束时，匹配 `context.Canceled` 的错误记 Debug，`context.DeadlineExceeded` 不按调用方取消处理；错误链含 `*apperr.Error` 时，未知码和 `internal` 记 Error，已知非 internal 码带 `Cause` 或被包装、join 时记 Warn，直接返回且没有 `Cause` 时不记；错误链不含 `*apperr.Error` 时沿用 speed 的默认分级。`apperr.Handler` 把普通错误归一为 internal `*Error`，对包装、join 或带外层状态码的错误返回内部包装类型，保留完整外层错误文字和 devflow 状态码，直接返回的 `*Error` 保持原指针。`apperr.Handler` 只保留 `*Error` panic 的一次日志（带堆栈），返回失败不再重复记录；裸 gin 路由的 `apperr.Fail` 仍自行记录。入口端点是 `otel` 的请求由同一个响应器写 `google.rpc.Status` 的 protobuf，`Content-Type` 为 `application/x-protobuf`：端点由 `speedhttp.EntryOf(ctx)` 读出，端点名取自共享常量 `apperr.OTLPEndpointName`；HTTP 状态取自 `Problem.Status`，小于 200 或大于 599 时仍归为 500；`message` 依次取非空的 `Detail`、`Title` 和状态文字，不带 `Cause`、扩展字段或会话标识；`Status` 的 `code` 和 `details` 不设置；`Error.Headers` 中的其他响应头照常写出，`Content-Type` 由响应器设置。其他端点和上下文中没有 Entry 的调用仍写 `application/problem+json`。`EntryOf` 报告的是请求进入本进程时的入口端点，从其他端点经进程内派发转到 `otel` 的请求仍按来源端点写 `application/problem+json`。`github.Error`（`internal/external/github.Error`）留在共享客户端内部，不引入 `apperr`；在 `train` 边界映射成 `*apperr.Error`：`Auth` 映射到 `auth-error`，`RateLimited` 映射到 `rate-limited` 并保留 `Retry-After`，`BranchProtected` 映射到 `branch-protected`（409），`NotFound` 映射到 `not-found`，`Conflict` 映射到 `conflict`，其余映射到 `github-error`。`external` 也通过共享客户端读取 GitHub，它的 GitHub 读取失败在 `external` 边界映射为 `external-unavailable`（仓库或分支不存在等确定的调用输入错误映射为 `invalid-argument`），取得凭据失败映射为 `auth-error`，不会产生 train 的 `conflict`、`branch-protected` 或 `rate-limited` 等错误码。依赖不可用时统一用 `external-unavailable`。

| 错误码 | 状态码 | 默认标题 | 含义 |
|---|---|---|---|
| `invalid-argument` | 400 | `Bad Request` | 参数缺少、写法不对、取值不在范围内，或者上下级不符合三层关系 |
| `event-not-applicable` | 400 | `Bad Request` | 事件不用于这种条目 |
| `no-session-key` | 401 | `Unauthorized` | 请求没有会话标识 |
| `not-registered` | 401 | `Unauthorized` | 标识没有登记过名字，请先登记 |
| `taken-over` | 410 | `Gone` | 这个名字已被别的会话登记，当前的标识失效 |
| `name-in-use` | 409 | `Conflict` | 名字属于在线的会话，而调用没有写明接替；或者改名的新名字已经存在 |
| `already-registered` | 409 | `Conflict` | 标识已经登记了名字，不能再用另一个名字登记，也不能再接回另一个会话 |
| `project-mismatch` | 409 | `Conflict` | 会话登记时写的目录、项目和名字互相对不上 |
| `unknown-project` | 404 | `Not Found` | 项目没有登记 |
| `unknown-session` | 404 | `Not Found` | 没有这个名字的会话 |
| `not-recorded` | 404 | `Not Found` | issue 没有登记过 |
| `not-found` | 404 | `Not Found` | 条目、事件、决策、待定事项、等待记录、agent 归属或异常的编号不存在；`train` 找不到通用资源时也用它 |
| `commit-not-found` | 422 | `Unprocessable Entity` | 全部克隆和远端都没有这个提交 |
| `issue-taken` | 409 | `Conflict` | issue 已经对应另一个条目 |
| `dependency-cycle` | 409 | `Conflict` | 依赖成环 |
| `already-resolved` | 409 | `Conflict` | 待定事项已经有另一个结果 |
| `not-dismissible` | 409 | `Conflict` | 这种异常不能说明原因后去掉 |
| `external-unavailable` | 502 | `Bad Gateway` | 必须读取外部系统才能完成，而现在读不到 |
| `stopping` | 503 | `Service Unavailable` | 服务正在停止，或者合并列车管理器正在停止 |
| `internal` | 500 | `Internal Server Error` | 服务内部出错，账没有改变 |
| `cursor-expired` | 410 | `cursor expired` | 事件游标已过期，扩展字段给出最早可用和最新的游标 |
| `invalid-state` | 409 | `invalid state` | 条目当前状态不允许这次操作，扩展字段给出相关合并段 |
| `conflict` | 409 | `conflict` | 操作与目标分支、队列或容量冲突，扩展字段说明具体冲突 |
| `github-error` | 502 | `GitHub request failed` | 访问 GitHub 失败 |
| `timeout` | 504 | `timeout` | 等待超时 |
| `auth-error` | 502 | `GitHub authentication failed` | 取得 GitHub 凭据失败 |
| `rate-limited` | 503 | `GitHub rate limited` | GitHub 限流，响应头 `Retry-After` 给出等待秒数 |
| `branch-protected` | 409 | `branch protected` | 目标分支保护拒绝更新，例如必需检查未通过 |
| `config-error` | 500 | `configuration error` | 配置值无效，错误文字列出键、值和原因 |

speed 只按状态码核对一个操作的答复有没有声明，不核对问题类型；没有声明的状态码改答 500，问题类型随之丢掉。`apperr.Responses()` 因此含一项不限定问题类型的 410，同时覆盖 `taken-over` 和 `cursor-expired`；应答列表取自它的操作都声明 410，认定调用者的操作对被接替的标识答出的 `taken-over` 原样到达会话。observe 按游标读的操作用自己的 `cursor-expired` 那一项取代通用的 410。`train` 的 `train.claim` 和 `train.release` 要求能认出的会话，`taken-over` 原样返回，这两个操作声明 410；其余 train 操作认定调用者时把 `taken-over` 按没有会话处理，对外不答它，不声明 410，见 [session](modules/design-session.md)。按错误码判断的地方读问题类型，不受状态码影响。

一项需要同步到 GitHub 的 train 操作要么提交本地事务并留下可对账的意图，要么不改变本地状态；外部动作结果未知时由下一 tick 按持久化意图核实。`train.accept` 只修改本地 SQLite 中的合并段状态并追加 `segment_passed` 事件，不修改 GitHub 检查结果，也不绕过分支保护；GitHub 声明 `required_status_checks` 的严格模式下，必需检查未通过或缺失会让落地被拒绝为 `branch-protected`，默认灵活模式在 GitHub 未声明必需检查时按观察到的检查评估，失败段经 `train.accept` 放行后下一次 tick 可正常落地。

一次调用要么全部生效，要么全部不生效。违反流程不是错误，照样登记，由对账提出（REQ-ledger-014）。

### 安全边界

- 服务不做身份认证，也不加密。缺省监听 `127.0.0.1`，只有本机能连上；用户可以改成别的地址，这时能连上的人都能看到全部内容，也能登记和删除，开放给谁由用户决定。会话标识只用来区分会话，不是密码。
- `Host` 请求头是别的域名的请求一律拒绝，恶意网页不能把自己的域名解析到服务的地址来访问它，见 [host](modules/design-host.md#监听与时限)。改变状态的工具都要求 `Devflow-Session`，网页的跨站请求带不上它。登记项目的接口由命令行调用，不要求会话标识，所以另外拒绝带 `Origin` 请求头的请求。
- 读取 GitHub 使用 REST API（[REF-github-rest](../references.md)）和本机 GitHub CLI 的登录（[REF-github-cli](../references.md)）。共享 GitHub 客户端（`internal/external/github`）由 `external` 与 `train` 共用；合并列车启用时，它只在 `train` 的检查请求、落地和清理中写 GitHub，这是服务对 GitHub 只读的唯一例外，其他模块仍只读。凭据由共享客户端懒加载 `gh auth token --hostname github.com`，只在内存和子进程环境里，不写进数据库、配置和日志；`external` 不保存 train 状态。
- Dashboard 的路由只接受读取请求。回放、统计、observe 和 observe metrics 的接口同样只读，不需要会话标识，不导出为 MCP 工具；observe 的 JSON 路由要求显式 `project`，metrics 可选 `project` 并在样本上标出项目；能连上监听地址的人都能看到会话用量、缺陷来源、合并列车视图和指标。
- 接收遥测的地址同样没有认证，只保存带已知会话标识的记录，不认识的丢弃。监听地址不是本机回环时，会话标识随遥测和 MCP 请求一样在网络上明文传输。遥测里的提示词、回复、工具的参数和输出、费用、skill 名，以及账号和机器的信息都不保存，见 [telemetry](modules/design-telemetry.md#保存的内容)。
- issue、评论和提交说明来自外部，通知和 Dashboard 只把它们当作文字展示。
- 订阅 `notify.event` 只推送发给订阅会话的通知，订阅者由请求头的会话标识认出；守卫 `notify.state` 对没有登记的标识拒绝打开，对被接替的标识拒绝打开并结束已有的订阅。守卫只读，不改任何表，不导出为 MCP 工具。
- 服务经 peers 发出的消息只写通知编号，或者请会话重新上报地址，不带通知的内容；伪造这样的消息，后果是会话多查询一次或多上报一次；发给已经被接替、还在运行的旧进程时，它重新上报得到 `taken-over` 而停下，它本来就该停。服务对发给它的 peers 消息一律不接收。会话的 peers 地址对服务是不透明的字符串，不写进日志，见 [peers](modules/design-peers.md)、[session](modules/design-session.md#peers-地址)。

### 数据一致性与事务边界

除数据目录里的 `peers.topic` 文件外，全部持久化的数据在同一个 SQLite 数据库里。每张表只由一个模块写入，其他模块需要写入时，调用它提供的方法，并传入自己的事务。

以下各项必须在同一个事务里完成：

1. 登记的内容、由它得出的用时、推导结果的变化，以及追加的变化记录。
2. 外部情况的更新和追加的外部变化。
3. 处理一条变化得到的结果和前移的处理位置。崩溃之后，这条变化要么已经处理，要么重新处理，不会产生两份结果（REQ-notice-028）。搁置一条变化时，记进搁置表和前移处理位置同样在一个事务里。任务完成引起的立即核对例外：它的位置只放在内存里，中途停止的不重做，由定时核对按宽限时间提出，见 [reconcile](modules/design-reconcile.md#并发与事务边界)。
4. 新异常标为已通知和它的通知。
5. 说明原因得到的决策和异常的去除。
6. 一批原始遥测和由它更新的汇总、token 的归属合计。遥测的写事务不涉及账的表，账的写事务也不涉及遥测的表；遥测的写者读 agent 归属和账的变化用单独的只读事务，处理到的位置与重新计算的结果同事务提交。
7. 通知追加到变更日志流、写入通知和名单。事务撤销时三者一起消失，不会留下没有通知的日志，库里也不会有两条同号的通知。
8. 一次 `notify.events` 的已读位置、交出位置、查询时间和返回的通知的首次交付时刻。

变更日志的表只由 speed 的 `changelog.db` 写入，`notify` 经 `changelog.Log` 在调用方的事务里追加。`changelog.Log` 只接受开在它所用的连接池上的事务，所以 `internal/dbtx` 给事务换上的每一种连接池包装都让 speed 认出事务所在的连接池，见 [notify](modules/design-notify.md)。

访问 GitHub、执行 git 命令和经 peers 发送消息都不得在事务里进行，否则会挡住其他写入。需要外部情况才能登记的，先查清，再开事务，在事务里重新检查账上的条件。通知的唤醒和推送都在保存它的事务提交之后才发出，没有提交的通知不唤醒任何会话，也不推送。

`external` 读不到外部系统时，提交是否存在可能没有答案。这时照常登记，因为只有不可能属实的内容才拒绝。

核对在一个只读事务里读取账和外部情况，两边因此是同一时刻的内容。外部情况比账旧最多一个观察间隔，由此产生的短暂不一致落在宽限时间之内（REQ-reconcile-004）。

### 并发模型

- 工具调用并发处理。写事务由 SQLite 逐个执行，开始时就取得写锁，所以先检查后写入之间不会插入别的写入。
- 业务模块的后台工作有：`external` 的观察、`session` 的最近一次调用的持久保存和离线标记、`notify` 对离线会话的提问、`ledger` 的落地登记和改动规模的计算、`ledger` 的代码追溯、`notify` 的变化处理、搁置的变化的重试和唤醒的发送、每个订阅的推送（由 speed 的事件来源适配器进行）、`peers` 向 Broker 的登记和重连、`reconcile` 的核对、`telemetry` 的写入、归属的重新计算和清理。每个只有一个执行者；观察可以同时进行几个项目，同一个项目不重叠。
- 接收遥测的处理函数并发执行，不写数据库，只把记录放进 `telemetry` 的队列。
- `notify` 按次序处理变化，前一条提交之后才处理后一条，所以通知编号的次序就是处理的次序（REQ-notice-024）。编号是变更日志流的位置，按提交次序可见，按编号读出的不漏也不重。账的变化、外部变化和 train 的事件各有自己的次序和处理位置，相互之间按发生时间先后处理；搁置的变化重试成功时，按重试的时刻得到编号。
- 工具都在有限的时间内应答。要等外部系统的调用，在会话断开连接或者服务开始停止时立即结束等待。

### 时间

- 时间都取自注入的时钟，保存为 UTC，对外用 RFC 3339 并带本机时区。测试用可控的时钟代替。
- 事件的登记时间是服务收到调用的时刻，计时都用它。会话可以另外写明发生时间，只用来还原经过。CI 的起止、issue 的关闭和重开、评论的时间取 GitHub 给出的时间。
- 计时从开始的时刻算起，减去不计时的时段。不计时的时段有四种：条目的待定事项没有结果，依赖挡住了当前这一步，读不到计时所依赖的外部系统，服务没有运行。服务没有运行包括进程停止和电脑休眠，这期间会话无法登记，不能算作停住。

### 失败与降级

服务停着时，会话的调用立即得到连接失败（REQ-operations-015）。恢复之后，标识、名字、账和处理位置都在数据库里，已经打开的会话继续调用就行（REQ-operations-016）。各部分这样恢复：

| 部分 | 恢复的办法 |
|---|---|
| 登记和查询 | 一次调用没有完成就没有留下任何内容；会话重试，重复登记返回原来那条（REQ-ledger-015） |
| 外部观察 | 评论从上次的位置、目标分支的 CI 从上次的位置和还没结束的运行的跟踪表按历史继续读取，停机多久都从位置继续，读不完的分几轮读，停机期间结束的 CI 结果照样产生失败和恢复；只有位置无法解析时从当前时刻重新定基线；从不按历史读取 CI 的版本升级之后，第一次启动按定基线处理，升级之前还没结束的运行直接记进跟踪表，见 [external](modules/design-external.md)；目标分支直接比较停机前后的末端（REQ-operations-017、REQ-operations-035） |
| 落地 | 对全部登记过上车、之后没有下车和落地的合并段重新判断，不依赖停机期间的变化 |
| 通知 | 从处理位置继续；已读位置和交出位置在数据库里，不受重启影响；启动时重试一次搁置的变化，并给每个有查询之后新增通知的会话补发一次唤醒的信号，`peers` 每次登记成功时 `notify` 先列一次专用话题，再补发一次；没收到的由会话下一次查询取得 |
| 唤醒 | peers 的 Broker 不在或连不上时 peers 通道不生效，`peers` 在后台重连；地址的失效状态只在内存里，重启之后由 `notify` 在 `peers` 每次登记成功之后列出的专用话题重新得出：保存的地址不在列表里的一律判为失效，话题重新生成、话题文件丢失、数据库换回和 Broker 重启之后够不着的地址都这样认出。订阅在服务停止时全部结束，由客户端带最后收到的事件的游标重新订阅；打开的订阅的计数、[写出记录](../glossary.md)和订阅的失效状态只在内存里，重启之后为空，按没有失效开始，此前写出而会话还没有查询过的通知经 peers 唤醒。写出记录按订阅记，一个订阅结束或它的标识被接替时，它写出的编号不再免发，`notify` 当即补发一次唤醒的信号，照常经过发送之前的判断；标识被接替时，旧标识名下订阅的失效状态作废。期间会话照常轮询 |
| 对账 | 发现时间、已通知和已说明的记录保留；停机的时段不计时 |
| 遥测 | 停机期间会话发出的遥测丢失，不补收；恢复之后照常接收，按会话标识归到原来的会话 |
| train | 启用的 train 从 SQLite 恢复快照、事件与 pending 动作，由下一 tick 核实 GitHub head、重试持久化意图；observe 不持有状态，不需要恢复 |

启动时先检查数据库，执行迁移（必要时先保存迁移安全快照），再启动各模块，最后打开监听。`notify` 在每次启动的迁移阶段把变更日志流接续到本库发出过的最大编号之后；流的位置大于 0 而小于这个编号的，拒绝启动，错误写明两个值，不重发已发出过的编号（REQ-notice-067，[ADR-notify-numbers-on-changelog](../adr/adr-notify-numbers-on-changelog.md)）。监听不等第一次观察完成，GitHub 读不到不影响启动。每个来源在启动之后第一次读成功之前，依赖它的核对暂不进行。`devflow migrate` 使用同一数据目录锁和同一迁移、备份、指纹逻辑离线执行，不打开监听、不读取 GitHub 凭据；train 迁移缺省随启用状态加入迁移清单和 schema 指纹，显式关闭时全新或纯基线数据目录不含 train 迁移，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema。

服务连续几次读不到一个来源时，由 `reconcile` 提出异常，发给受影响项目所有条目的 owner，并显示在 Dashboard 上；记账和与这个来源无关的通知照常（REQ-operations-018、REQ-operations-019、REQ-operations-020）。恢复之后自动划掉（REQ-operations-021）。

规则文件改坏时，继续使用上一份有效的内容；启动时就没有有效内容的，暂停流程规则的核对。两种情况都提出异常，其他功能不受影响。

服务没有通用的账备份；在数据库已存在且有内容、schema 指纹缺失或与当前迁移集不同时，启动和 `devflow migrate` 会先保存一份迁移安全快照到 `<data-dir>/backups/state-<UTC>.db`，按 `host.backup-keep` 只保留最近的若干份。数据库损坏时拒绝启动（REQ-operations-029），用户移走损坏的文件之后从空的账开始：用户重新登记项目，会话重新登记名字，没有结束的条目由会话按对账列出的异常补登。已经结束的条目、决策、待定事项和统计不重建，见 [host](modules/design-host.md#数据库损坏)。从备份恢复或从空库重建之后，变更日志流的位置会复用，新通知可能与此前发出过的通知同号：会话带来的编号大于恢复出的交出位置的不采用，应答标明 `reset`，从已读位置之后返回；订阅的事件 ID 含通知的保存时刻，同号的新通知不被客户端当作见过的事件丢掉（REQ-notice-070），见 [notify](modules/design-notify.md)。

### 可观测性

- 日志写进数据目录，记录每次工具调用的会话、项目、工具名和错误码，由 `session` 写；还记录每轮观察和核对的用时、读外部系统的失败、遥测每批写入的用时和丢弃的条数，以及 train 和 observe 的错误与收集失败，由各模块写。会话标识、凭据和遥测的内容不写进日志。
- speed 的探针报告进程和数据库能否提供服务。读不到 GitHub 不影响探针，它由异常表示。
- 工作的进展和异常在 Dashboard 上看；合并列车状态、变化、报告和指标通过缺省启用的 observe 提供（`observe.enabled` 缺省 `true`，显式 `false` 关闭）。有效的 observe 启用时装配 observe，只有 observe 与 `observe.metrics` 同时为 true 时装配共享 `internal/metrics`、观察中间件和 OTel 回调；指标只在 `api` 端点的 `/api/v1/observe/metrics` 以 Prometheus 文本提供，不提供 ops `/metrics`。指标名称统一为 `devflow_*` / `devflow_observe_*` 共 30 项，均带 `project`（`owner/repo`）标签；其中 `devflow_notification_delivery_seconds` 由 `notify` 记录，是通知从保存到第一次交给每个接收会话的时延，按交付途径区分，不属于项目的通知不记，见 [observe](modules/design-observe.md)；OTel 仪器作用域为 `devflow`，`service.name` 默认 `devflow` 且可配置。`observe.metrics` 缺省仍为 `false`；观察面启用要求合并列车启用，关闭 train 时必须同时设置 `observe.enabled: false`，否则按配置错误拒绝启动。显式关闭 observe 时不暴露 observe 路由、模块、中间件、metrics 模块或 OTel。Go 零值 `Config{}` 与测试 Harness 仍显式保持基线关闭，这是测试隔离基线，不是生产缺省。

### 性能与容量目标

- 会话登记之后 1 秒之内，接收者查询就能得到由它产生的通知。空闲的会话没有生效的唤醒通道时每 2 分钟查询一次，有的每 10 分钟一次，所以唤醒没有到达时，通知最晚也在 10 分钟之内取得；唤醒通道只缩短这个延迟。周期由 skill 规定，见 [skill](modules/design-skill.md#查询通知)。
- 外部变化在一个观察间隔加一次读取的时间之内发现。
- 查询工具和 Dashboard 的数据接口在 1 万个条目、10 万个事件的账上，P95 不超过 200 毫秒。
- 遥测在接收时，会话登记的写入延迟 P99 比没有遥测时增加不超过 100 毫秒；正常情况下单次登记不超过 250 毫秒。
- 遥测按几个项目、每个项目一个 architect 一个 engineer 加上它们派出的 agent 估计，平时每天 1 万到 3 万条、5 到 20 MB，忙的时候 5 万到 10 万条、30 到 60 MB；原始遥测保留 90 天时，数据库大约 0.5 到 2 GB。
- 回放的数据接口在上述的账、外加 30 天每天 3 万条遥测的数据库上，每天的遥测集中在当天活跃的 3 个会话上，30 个会话各活跃 3 天，遥测属性条条不同：时间段一天的第一页 P95 不超过 500 毫秒，31 天的第一页不超过 2 秒（REQ-replay-040）；事件和会话各自分页，每页最多 2000 件事、20 个会话，事件列表和会话列表各自序列化之后最多 1 MiB，多的续取；一件事本身超过 1 MiB 的是例外，这一页的事件只有它。条目、等待记录、待定事项和异常这些不分页的列表只在第一页返回，受项目和时间段限制，不计入分页的上限。
- 回放页面在浏览器里的目标是非功能需求 REQ-replay-031 至 REQ-replay-034：事件的显示时刻只解析一次，从拿到全部数据到画完的用时，画完之后拖动播放头、缩放和播放时单个任务的用时，以及页面高度不随数据变化。压测数据的规模、测量环境和用时的数值都写在这几条需求里。
- 统计接口统计 30 天，在同样的数据库上 P95 不超过 1 秒。缺陷来源只读存好的结果，30 天里有 200 个 Bug 修复单元时 P95 不超过 500 毫秒。
- 代码追溯在单元落地之后由后台的执行者进行，每次 `Blame` 最长 30 秒，一件落地每一轮最长 2 分钟，没有追溯完的以后再算，不推迟落地的登记。
- 读取 GitHub 使用条件请求，没有变化的内容不消耗配额。剩余配额不足时拉长间隔，不影响其他程序使用同一个账号。

### 以 speed 的能力为前提

speed 没有、不够用或者行为不对的地方，devflow 不自己补一套，需求提给 speed。与提给 speed 的能力重叠的部分，设计和实现都等 speed，不先自建再替换；speed 不阻塞的部分先做（[ADR-speed-capabilities](../adr/adr-speed-capabilities.md)）。下表列出等 speed 的全部部分和各自等的是什么，各模块文档在相关处引用本节。

| 等 speed 的部分 | 等的是什么 |
|---|---|
| 通知编号的接续 | 从没追加过的变更日志流能从给定位置接续：speed `pkg/changelog/changelog.go` 的 `changelog.Starter`，由 `changelog.db` 交付，`StartAfter` 只在流的 `Latest` 为 0 时设定起点，`Latest` 已等于给定位置的不改变任何东西、返回 nil，其余的流返回包装 `changelog.ErrStarted` 的错误。devflow 固定的 speed 版本升到含它的版本之后，已有通知的库才能接续 |
| `notify.event` 订阅 | 事件来源适配器能为每个订阅要求立即重新核对、得知写出结果、在订阅结束时释放为它建立的状态：speed `pkg/changelog/eventsource/eventsource.go` 的 `eventsource.Subscription`，由 `Options.Open` 为每个订阅返回，必需的筛选函数 `Match` 之外有可选的 `Recheck`、`Written` 和 `Close`。`Recheck` 让订阅的流立即执行一次守卫核对，订阅是否继续仍由守卫的答复决定；`Written` 报告写出了哪些事件；`Close` 在流关闭时、每一次 `Written` 返回之后调用一次。devflow 固定的 speed 版本升到含它的版本之后，订阅才能实现 |

## 架构不变量

1. 依赖只从上往下：`host`、`dashboard`、`observe`、`stats`、`reconcile`、`notify`、`telemetry`、`ledger`、`train`、`session`、`external`、`peers`；条件装配的 `observe`、`train`、`peers` 未启用时不存在。`telemetry` 只调用 `ledger` 和 `session`，只被 `dashboard` 和 `stats` 调用；`stats` 只被 `host` 调用；`observe` 只调用 `train` 和 `external`，只被 `host` 装配；`train` 只调用 `session` 和 `external`（含共享 GitHub 客户端），只被 `host`、`observe`、`notify`、`dashboard`、`reconcile` 调用，其中 `dashboard` 经 `CheckDurationReader`、`reconcile` 经 `TargetUnavailableReader` 只读调用，两者都是可选依赖；`peers` 不调用任何业务模块，只被 `host`、`session`、`notify` 调用；`notify` 不导入 `reconcile`，异常的状态经 `host` 注入的 `AnomalyStates` 读取；`session` 不导入 `ledger` 和 `notify`，移交和注销的步骤经 `host` 注入的 `HandoverStep` 调用，两者在 `session` 的事务里写自己的表，仍是一张表由一个模块写（不变量第 4 条）。下层不调用上层。
2. 除合并列车的检查请求、落地和清理外，服务对 GitHub 只读；共享 GitHub 客户端仅供 `train` 在启用时（`train.enabled` 缺省 `true`，显式 `false` 关闭）于这些操作中写 GitHub 的分支、检查和引用，这是唯一写入例外；显式关闭 train 时服务仍只读 GitHub。在用户的 git 仓库里只读取和抓取目标分支，不创建提交，不改动分支和工作区。
3. 只有 `external` 实现和暴露 GitHub 和 git 访问；`internal/external/github` 是 `external` 与 `train` 共用的唯一 GitHub 客户端实现，共享客户端的写操作只供 `train` 使用；`train` 只经共享客户端访问 GitHub，`external` 不保存 train 状态，其他业务模块不直接导入 GitHub 或 git 客户端。
4. 一张表只有一个模块写入。
5. 当前状态、是否已结束和依赖是否满足不保存，只由 `ledger` 从事件推导。
6. 服务的代码里没有流程的次序、时限和 issue 应有的状态，这些只出现在规则文件里。
7. 工具、Dashboard、回放和统计的内容里没有下一步该做什么。
8. 会话在账和通知里存编号，名字只存一份。
9. 变化记录和处理结果同事务提交，事务里不访问外部系统。
10. 数据库只由持有单例锁的进程打开。
11. 接收遥测的处理函数不写数据库；遥测只由 `telemetry` 的一个写者分批写入。
12. `observe` 只投影 `train` 的只读结果，不持有 train 状态、不写表、不调用 GitHub；observe 路由与中间件在有效的 `observe.enabled`（缺省 `true`，显式 `false` 关闭）下装配，metrics 与 OTel 只在 `observe.metrics` 同时为 `true` 时装配；observe 启用要求 train 启用，二者关系由配置校验保证。
13. 服务不约定也不解释会话名，任何功能都不靠会话名去对应别的系统里的名字；会话的 peers 地址对服务是不透明的字符串。
14. 只有 `peers` 导入 peers SDK。
15. 会话要得知的事只有一份数据，即通知：读取、订阅和唤醒都围绕通知编号，查询的 `number`、唤醒消息里的编号和订阅的游标是同一个数，即通知在变更日志流上的位置；服务不另给会话提供与它平行的事件接口；轮询始终可用。
16. 服务运行期间，会话的已读位置和交出位置只由 `notify.events` 的应答和被采用的 `after` 改变，升级时 `notify` 的 Migrate 阶段为已有会话设定初值；订阅的推送、peers 唤醒和守卫核对都不改变它们，确认只经查询。
17. devflow-sessions 对服务只读：只读取 Dashboard 的数据接口，不调用 MCP 工具，也不以受管会话的身份调用服务。

## 实现状态

| 模块 | 状态 |
|---|---|
| [host](modules/design-host.md) | 部分实现 |
| [dashboard](modules/design-dashboard.md) | 部分实现 |
| [stats](modules/design-stats.md) | 已实现 |
| [observe](modules/design-observe.md) | 部分实现 |
| [train](modules/design-train.md) | 部分实现 |
| [github](modules/design-github.md) | 已实现 |
| [reconcile](modules/design-reconcile.md) | 部分实现 |
| [notify](modules/design-notify.md) | 部分实现 |
| [telemetry](modules/design-telemetry.md) | 已实现 |
| [ledger](modules/design-ledger.md) | 部分实现 |
| [session](modules/design-session.md) | 部分实现 |
| [external](modules/design-external.md) | 部分实现 |
| [peers](modules/design-peers.md) | 部分实现 |
| [skill](modules/design-skill.md) | 部分实现 |
| [sessions-skill](modules/design-sessions-skill.md) | 已实现 |
| [testing](modules/design-testing.md) | 部分实现 |

状态说明：

observe：#420、#468 的 #469 至 #471；缺省装配，显式 `observe.enabled: false` 关闭，OpenAPI fragment 延后 phase 4。

train：缺省装配，显式 `train.enabled: false` 关闭；已有 train 迁移时关闭只停运行时、schema 休眠。

github：`internal/external/github` 共享客户端，external 与 train 共用。

peers：`internal/peers` 模块与专用话题文件；host 装配与 `peers.enabled` 在 #726。

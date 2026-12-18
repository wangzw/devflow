# dashboard 模块

`dashboard` 给用户看三件事：有什么在等人处理，工作进展到哪里，大概还要多久。它是最上层的业务模块，从 [ledger](design-ledger.md)、[reconcile](design-reconcile.md)、[telemetry](design-telemetry.md)、[session](design-session.md) 和 [external](design-external.md) 读取数据，拼成一份 JSON，再由一个静态网页显示。它没有自己的表，也没有任何修改的接口。心智模型是：近 30 天统计按查询范围、最大变化序号、本机日期、窗口边界、窗口起点本机日期、各项目 target-ci 指标中位数、次数指纹和各项目自报内容的质量缓存，最近完成按查询范围、最大变化序号、本机日期和窗口边界缓存，其余内容每次刷新都重新拍一张全景照片。

## 职责

- 提供一个网页，在一页里显示全部项目，也可以只看一个。
- 提供网页用的数据接口，在一个只读事务里读出全部区块的内容。
- 计算近 30 天统计的数值和走势。
- 把网页文件嵌入二进制，交给 `host` 装配。

### 非职责

- [待定事项](../../glossary.md)的答复和[异常](../../glossary.md)的处理。用户在任意一个会话里告诉 Agent，由会话登记。
- 推导当前状态、依赖和平时用时，由 `ledger` 负责；判断异常，由 `reconcile` 负责。
- 合并列车的排队位置和检查结果，到 merge-train 里看（REQ-dashboard-017）。
- 监听、端点和对 `Host` 请求头的检查，由 [host](design-host.md) 负责。
- 主动提醒用户。

## 外部接口契约

### 网页

网页在监听地址的根路径上，由 speed 的 webui 模块（[REF-speed](../../references.md)）提供，文件随二进制嵌入，不从其他地址加载任何资源。`host` 用本模块导出的文件系统构造 webui。

地址里的查询参数 `project` 写项目全名，表示只看这个项目，例如 `/?project=example/app`；不写就显示全部。选择写在地址里，刷新页面和保存书签都不丢（REQ-dashboard-002、REQ-dashboard-003）。

### 数据接口

`GET /api/v1/dashboard`，参数 `project` 可以不写，写了没有登记的项目返回 `unknown-project`。它不需要会话标识，也不导出为 MCP 工具。应答带 `Cache-Control: no-store`，顶层字段如下：

| 字段 | 内容 |
|---|---|
| `now` | 读取的时刻，网页用它计算“多久了” |
| `projects[]` | 全部已登记项目的名字，用于切换，不受 `project` 影响 |
| `waiting[]` | 等人处理 |
| `active` | 正在进行，`{tasks[], units[]}` |
| `anomalies[]` | 异常 |
| `stats[]` | 统计，每个项目一项 |
| `finished[]` | 最近完成 |
| `decisions[]` | 最近决策 |
| `sessions[]` | 会话 |

条目写成 `{id, kind, title, issue, status}`，会话写当前的名字，时间是 RFC 3339。每一项都带 `project`，全部项目放在一页时能看出属于哪个。

这份数据只供网页使用，字段随网页一起改变，不对其他程序保证稳定。

### 只读

数据接口只登记 GET，网页的端点只应答 GET 和 HEAD，其他方法返回 405（REQ-dashboard-001）。页面上没有表单和按钮能改变账、异常或外部系统，只有切换项目和展开内容的操作。

网页不需要登录，能连上监听地址的人都能打开，见[安全边界](../architecture.md#安全边界)。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 条目和当前状态、依赖、待定事项、决策、开着的等待记录、统计信息、平时用时 | 不重新推导 |
| [reconcile](design-reconcile.md) | `Current`，当前的异常；`ContentQuality`，自报内容的质量 | — |
| [telemetry](design-telemetry.md) | `LastReceived`，每个会话最近一次收到遥测的时刻 | 不读遥测的其他内容 |
| [session](design-session.md) | 会话的名字和登记名字的时刻 | — |
| [external](design-external.md) | `List`，已登记的项目 | 只读数据库里的内容，不引起对 GitHub 和 git 的读取 |
| speed | 声明数据接口，提供静态网页，开只读事务 | webui 独占网页的端点，所以数据接口放在 `api` 端点上 |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。

## UML 图

网页和数据分开，网页只在打开时加载一次，之后每次刷新只取数据。

```mermaid
sequenceDiagram
    participant B as 浏览器
    participant W as webui
    participant D as dashboard
    participant M as ledger 等模块
    B->>W: GET /，带 project
    W-->>B: 网页文件
    loop 每 5 秒
        B->>D: GET /api/v1/dashboard
        D->>M: 一个只读事务，读取各区块
        M-->>D: 同一时刻的内容
        D-->>B: JSON
        B->>B: 更新各区块
    end
    Note over B: 读取失败时保留上一次的内容，写明是什么时候的
```

## 核心算法与流程

### 走查

项目 example/app 有任务 9，它的 6 个单元里 11 和 13 已落地，其余没有结束。没有任务的单元 21 进行中，单元 22 已派发。只看 example/app 时，一次读取得到：

| 账上和别处的情况 | 出现在哪里 | 显示 |
|---|---|---|
| 单元 19 已派发，有一个没有结果的待定事项“Deploy to the test environment?” | Waiting for someone | Decision needed、Deploy to the test environment?、Context、Options、Recommendation、Unit 19、3 hours |
| 任务 9 没有结束 | In progress，第一行 | 6 units, 2 landed |
| 单元 12 在 40 分钟之前上车，`boarded` 之后的平时用时是 45 分钟 | 任务 9 之下 | Boarded, engineer-1, 40 minutes, usual 45 minutes |
| 单元 17 进行中，开工之后的用时只有 3 次记录 | 任务 9 之下 | In progress, engineer-2, 1 hour 20 minutes, no usual duration |
| 单元 18 已派发，等单元 17 落地才能开工 | 任务 9 之下 | Dispatched, engineer-2, waiting for Unit 17 to land |
| 单元 19 的待定事项 | 任务 9 之下 | Dispatched, engineer-1, Waiting for a decision: Deploy to the test environment? |
| 单元 21 进行中 | In progress，各任务之后 | In progress, engineer-1, 2 hours, usual 1 hour |
| 没有任务的单元 22 已派发 25 分钟，engineer-2 登记了等本机负载，原因是两个单元的端到端测试占满了核数 | In progress，单元 21 之后 | Dispatched, engineer-2, 25 minutes, usual 20 minutes; Waiting for machine load: two end-to-end test runs use all cores, 25 minutes |
| issue #57 没有登记，1 小时之前发现 | Anomalies | Anomaly: issue not recorded、issue example/app#57 (Add CSV export) is open and has no recorded item、discovered 1 hour ago |

### 各区块的内容

区块从上到下的次序是 Waiting for someone、In progress、Anomalies、Statistics、Recently finished、Recent decisions、Sessions（REQ-dashboard-005）。没有内容的区块仍然显示，写明“None”，这样能看出是真的没有，不是没有读到。

| 区块 | 取哪些 | 排序 |
|---|---|---|
| Waiting for someone | `ledger.Pendings` 里没有结果的 | 等得最久的在前 |
| In progress | 没有结束的任务；没有结束的单元，以及它们所属的任务，任务已结束也列出 | 先是各任务，按项目和编号；再是没有任务的单元，按项目和编号 |
| Anomalies | `reconcile.Current` | 发现得早的在前（REQ-dashboard-012） |
| Statistics | 近 30 天的用时、退回、CI、token 和自报内容的质量 | 按项目，再按单元经过的次序 |
| Recently finished | 7 天以内结束、现在仍是已结束的任务和单元，包括撤回的（REQ-dashboard-014） | 最近结束的在前 |
| Recent decisions | 7 天以内的 `ledger.Decisions`，包括说明异常原因得到的（REQ-dashboard-015） | 最近的在前 |
| Sessions | 负责没有结束的任务或单元的会话，在所看的项目里登记了不属于任何条目、还开着的等待记录的会话，以及 7 天以内在所看的项目里登记过名字的会话；看全部项目时，加上 7 天以内登记过名字或者登记过账的 | 按名字 |

各区块的字段：

- 等人处理区块“Waiting for someone”里的待定事项写问题、“Context”、“Options”、“Recommendation”、“Raised by”、“Item”和“Waiting”（REQ-dashboard-006）。`decision` 与 `blocker` 分别写作“Decision needed”和“Resolution needed”，其他写“Pending item”。
- 最近决策区块“Recent decisions”写问题、“Decided by”、“Options”、“Choice”、“Reason”、“How to undo”、“Recorded by”、“Time”和“Item”。“Decided by”写“User”或“Agent”；用户的决定没有选项、理由和撤销办法的，不显示这几项（REQ-dashboard-019）。更正过的写“Corrected”和最近一次更正的时间。
- 会话区块“Sessions”写它作为 owner 和作为 assignee 负责的没有结束的单元（“Units as owner”和“Units as assignee”），以及最近一次登记的时刻（“Last recorded”），取自 `ledger.LastRecorded`（REQ-dashboard-016），登记和结束等待记录也算。还没有登记过账的写“Never”，另写登记名字的时刻（“Name registered”），取自 `session.All`。这些时刻不表示会话是否在运行。它登记的、不属于任何条目的开着的等待记录写在“Waiting”之下，写法与正在进行的一行相同（REQ-dashboard-021）。登记名字满 10 分钟，`telemetry.LastReceived` 却没有晚于登记名字的时刻的，写“No telemetry received”（REQ-dashboard-022）。它只陈述事实，不是异常：会话按用户的意思退出了遥测，或者设置有误，都会这样，服务分不清。名字被接替之前的进程在接替之后仍发来遥测的，也算收到。`LastReceived` 只计已经写入的遥测，写入的队列积压时，刚登记满 10 分钟的会话可能短暂地误标为没有收到，写入跟上之后标记消失，这样的延迟可以接受。只登记了名字、没有单元和等待的会话，7 天之内也列在 Sessions 里，所以同样能标出。
- 服务读不到外部系统，也是异常区块里的一条（REQ-operations-019）。期间其他区块照常显示，内容可能比实际情况旧。

### 正在进行的一行

任务一行写标题、issue、owner 和 `ledger.Summary` 的汇总文字，以及任务上开着的等待记录。任务没有状态和用时。单元一行写以下内容（REQ-dashboard-008、REQ-dashboard-009）：

1. 当前状态和负责的会话。派发过的写 assignee，没有派发的写 owner。
2. 在这个状态多久了，从 `StatusAt` 算起。换 engineer 不重新算，因为单元停在这个状态的时间没有变。
3. 平时要多久。取 `ledger.Usual`，`from` 是当前状态，`to` 为空，也就是同一个项目的单元离开这个状态的用时的中位数；记录不满 5 次时写“no usual duration”（REQ-dashboard-010）。不写明 `to`，是因为下一件事应当是什么只有规则文件知道。
4. 下一步被挡住时，用在等什么代替第 2 项和第 3 项（REQ-dashboard-011）。`ledger.Blocked` 不为空的，逐条写没有满足的依赖，例如“waiting for Unit 17 to land”；这个单元有没有结果的待定事项的，写“Waiting for a decision: ”或“Waiting for someone to resolve: ”和它的问题。两种都有就都写。
5. 单元和它的工作项上开着的等待记录，逐条写种类、等谁或等什么、原因和已经等了多久，从等待记录登记开始的时刻算起（REQ-dashboard-020）。种类写作“Waiting for an answer from <会话>”“Waiting for machine load”“Waiting because of a conflict with <条目>”和“Waiting for an external condition”，工作项上的在前面加工作项的标题。等待记录不代替第 2 项和第 3 项，因为登记了等待并不说明这一步不该计时。

### 统计

时间范围是从现在往回 30 天，按记录写入的时刻判断（REQ-dashboard-013）。每个项目分开计算，不同项目的中位数合在一起没有意义。

| 统计 | 数值 | 数据 |
|---|---|---|
| Time per phase | 中位数和次数 | `ledger.Metrics` 里名字是 `<前一件事>..<这件事>` 的，按条目种类和前一件事分组，所以“In progress”的单元和工作项分开。去掉到 `withdrawn` 的，以及从结束的状态开始的 |
| Returns | 次数 | `ledger.EventsSince` 给出的 `returned` 事件，包括补登的 |
| CI duration | 中位数和次数 | 名字是 `target-ci` 的 |
| Token usage | 总和 | 名字是 `tokens` 的 |
| Reported content | 应当写的、漏写的、不一致的处数和更正的次数（REQ-dashboard-018） | `reconcile.ContentQuality` |

走势按本机时区的日期分成每天一个点，用同样的算法得出当天的数值。没有记录的日子没有点，Returns 和 Token usage 写零。Reported content 只有数值，没有走势，因为漏写和不一致说的是现在的情况，过去某一天还差几处没有保存。

Time per phase 与“平时要多久”的数据来源相同，范围不同：前者只看 30 天，用来看变化；后者用全部记录，用来判断这一次是快是慢。

### 刷新

网页每 5 秒取一次数据（REQ-dashboard-004），上一次没有返回时不发下一次。一次读取 10 秒没有返回，按读取失败处理。读取失败时保留已经显示的内容，在页面顶部写明“Cannot reach the service”和内容是什么时候的，继续按间隔重试，恢复之后自动更新。数据已经读到、只有网页文件 `/trend.js` 或 `/render.js` 加载失败时，页面写明“The page did not load completely; it will reload automatically”（状态 `incomplete`，样式同 `stale`）；第一次失败只显示提示，下一次读到数据时再试一次加载，仍然失败才重新载入。地址不变，选中的项目因此保留；加载成功后重新计数。两次重新载入至少间隔 60 秒，上一次的时刻记在 `sessionStorage`，记录的时刻晚于现在时当作没有记录；`sessionStorage` 不可用时只显示提示，不自动重新载入。期间数据也没有读到的，仍按“Cannot reach the service”处理，等服务恢复之后再判断，不自动重新载入。

标题、评论、背景和说明文字来自会话和外部，网页一律作为文字插入，不解释成 HTML，并用内容安全策略禁止执行页面文件之外的脚本。

## 错误与失败语义

| 情况 | 网页上看到什么 |
|---|---|
| `project` 没有登记 | 数据接口返回 `unknown-project`，页面写明“Project is not registered”或“Project <名称> is not registered”，并列出可选的项目 |
| 服务停着 | 已经打开的页面保留上一次的内容，写明“Cannot reach the service”和时间；新打开的连接失败 |
| 读取数据库失败 | 数据接口返回 `internal`，处理与服务停着相同 |
| 没有登记过项目 | 各区块都为空，区块写明“None”，页面顶部状态写明“No projects registered” |

一次读取要么返回全部区块，要么整个失败，不返回缺少一部分的内容，否则空的区块会被误认为没有事情。

## 并发与事务边界

全部区块在同一个只读事务里读取，内容是同一时刻的：同一个单元不会既在“In progress”又在“Recently finished”。只读事务不取写锁，不挡住会话的登记。近 30 天统计和最近完成缓存在内存里。最近完成的缓存键包括查询范围、账的最大变化序号、本机日期和窗口边界；近 30 天统计的缓存键在它们之外，还包括窗口起点的本机日期、各项目 target-ci 指标中位数、次数的指纹和各项目自报内容的质量。键一致、当前时刻仍在有效期内的，直接使用上次的结果；其余区块每次请求都重新读取。几个页面同时打开互不影响。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 数据接口 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/module.go` |
| 统计 | 已实现 | `internal/dashboard/stats.go` |
| 自报内容的质量 | 已实现 | `internal/reconcile/quality.go`、`internal/dashboard/data.go`、`internal/dashboard/stats.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js` |
| 决定的来源和更正 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/web/render.js` |
| 没有收到遥测的会话 | 未实现 | — |
| 开着的等待记录 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css` |
| 网页 | 已实现 | `internal/dashboard/web/`、`internal/dashboard/webfs.go` |

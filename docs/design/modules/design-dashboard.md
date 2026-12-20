# dashboard 模块

`dashboard` 给用户看三件事：有什么在等人处理，工作进展到哪里，大概还要多久。它是最上层的业务模块，从 [ledger](design-ledger.md)、[reconcile](design-reconcile.md)、[telemetry](design-telemetry.md)、[session](design-session.md) 和 [external](design-external.md) 读取数据，拼成一份 JSON，再由一个静态网页显示。它没有自己的表，也没有任何修改的接口。心智模型是：近 30 天统计按查询范围、最大变化序号、本机日期、窗口边界、窗口起点本机日期、各项目 target-ci 指标中位数、次数指纹和各项目自报内容的指纹缓存，最近完成按查询范围、最大变化序号、本机日期和窗口边界缓存，未结束条目和挡住它们的依赖按查询范围、最大变化序号、本机日期和窗口边界缓存，平时用时按项目、条目种类、离开的状态和最大变化序号缓存，其余内容每次刷新都重新拍一张全景照片。

另有一个[回放](../../glossary.md)页面，按时间播放一个项目一段时间里的经过。它的数据取自同样几个模块，外加 `telemetry` 按时间段的活动和明细、`reconcile` 的异常历史和停机时段；单元的阶段和会话没有活动时的说明由本模块算出，起因只显示账上登记的，播放在浏览器里进行。

## 职责

- 提供一个网页，在一页里显示全部项目，也可以只看一个。
- 提供网页用的数据接口，在一个只读事务里读出全部区块的内容。
- 计算近 30 天统计的数值和走势。
- 提供回放页面、它的数据接口和遥测明细接口，为回放算出单元的阶段和会话没有活动时的说明（REQ-replay-001 至 REQ-replay-021）。
- 把网页文件嵌入二进制，交给 `host` 装配。

### 非职责

- [待定事项](../../glossary.md)的答复和[异常](../../glossary.md)的处理。用户在任意一个会话里告诉 Agent，由会话登记。
- 推导当前状态、依赖和平时用时，由 `ledger` 负责；判断异常，由 `reconcile` 负责。
- 合并列车的排队位置和检查结果，到 merge-train 里看（REQ-dashboard-017）。
- 按日期范围统计单元和会话、找缺陷来源，由 [stats](design-stats.md) 负责。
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

### 回放页面

回放页面在 `/replay/`，是同一个 webui 里的另一个页面文件。参数写在地址里，刷新页面和保存书签都不丢（REQ-replay-019）：`project` 写项目全名；`from` 和 `to` 写 RFC 3339 的时刻，不写时是此刻之前 24 小时到此刻（REQ-replay-002）。

页面顶部有项目的选择，可选的项目取自数据接口的 `projects[]`；有时间段的选择，可以直接填起止时刻，也可以选最近一天、最近七天和最近 31 天。改了选择就改写地址，再重新读取。Dashboard 主页面的顶部和每个项目上有进入回放的链接，带上项目；回放页面有回到主页面的链接，带上同一个项目（REQ-replay-020）。

| 情况 | 页面显示 |
|---|---|
| 地址里没有 `project` | 项目的选择和“Choose a project”，不播放 |
| 项目没有登记 | “Project <名称> is not registered”和项目的选择，不播放 |
| 一个项目都没有登记 | “No projects registered”，不播放 |
| 时间段不合法或超过 31 天 | 数据接口的说明和时间段的选择，不播放 |

### 回放的数据接口

`GET /api/v1/replay`，参数 `project`、`from`、`to` 与页面相同；另有 `after` 和 `sessions_after`，用来续取事件和会话。它与 Dashboard 的数据接口一样不需要会话标识，不导出为 MCP 工具，只登记 GET，应答带 `Cache-Control: no-store`。

| 字段 | 内容 |
|---|---|
| `now`、`from`、`to` | 读取的时刻和这次的时间段 |
| `projects[]` | 全部已登记项目的名字，供页面选择 |
| `bucket_seconds` | 会话活动按多长切段，见[回放](#回放) |
| `raw_since` | 原始遥测从什么时刻起还在，取自 `telemetry.RawSinceTx`，在请求的只读事务里读取 |
| `items[]` | 时间段里有经过的条目，以及 `from` 时已经建立、还没有结束的条目，写法同上，另带上级 |
| `initial[]` | `from` 时还没有结束的条目各自的状态，`{item, status, since, rework}`，取自 `ledger.StatusAt` |
| `events[]` | 显示时刻在时间段里的事，`{id, at, occurred_at, display_at, by, item, event, commit, note, reason, causes, corrected_at, backfilled}`；`at` 是登记的时刻，`occurred_at` 是写明的发生时间，`display_at` 是显示时刻，排序、续取和画在哪里都用它；`causes` 是账上登记的起因，每一项是 `{kind, id, text, deleted}`，与 `ledger.show` 的写法相同，由 `EventsBetween` 一并给出，不要求它指向的条目在 `items[]` 里；没有登记起因的为空，页面写明没有起因（REQ-replay-009） |
| `next` | 事件超过一页的上限时，是下一页的游标，写明这一页最后一件事的显示时刻和事件编号，下一次带 `after` 续取；取完时为空 |
| `waits[]` | 显示的起止区间与时间段有重叠的等待记录，写法同 `ledger.show` |
| `pendings[]`、`decisions[]` | 从提出到有结果的区间与时间段有重叠的待定事项；时间段里登记的决策，每条带 `corrections[]`，是这项决策的更正，每项 `{at, by, why, before}`，写法同 `ledger.show` 的 `corrections`，没有更正时为空数组 |
| `anomalies[]` | `reconcile.History` 给出的异常，`{id, kind, item, text, recipients, raised_at, dismissed_at, dismiss_reason, dismiss_decision, cleared_at}`；`recipients` 是提出时的接收者，`dismiss_decision` 是说明原因时记入账的那条决策 |
| `gaps[]` | 服务没有运行的时段，`{from, to}` |
| `sessions[]` | 这一页的会话，每个 `{session, buckets[], days[]}`：`buckets[]` 是时间段里不早于 `raw_since` 的部分的各段，`{start, active_seconds, requests, errors, tool_calls, tool_failures, compactions, subagents, tokens}`，没有记录的段不列出；`days[]` 是时间段里整天早于 `raw_since` 的日子的每日汇总，每天一份，`raw_since` 所在的那一天不在里面 |
| `sessions_next` | 会话超过一页的上限时，是下一页从哪个会话名开始，下一次带 `sessions_after` 续取；取完时为空 |
| `drops[]` | 时间段里每天每种原因丢弃的遥测条数，不分会话 |

事件和会话分开分页：续取事件的请求只返回 `events[]` 和 `next`，续取会话的请求只返回 `sessions[]` 和 `sessions_next`，都另带 `now`、`from` 和 `to`。其余字段，即 `projects[]`、`bucket_seconds`、`raw_since`、`items[]`、`initial[]`、`waits[]`、`pendings[]`、`decisions[]`、`anomalies[]`、`gaps[]` 和 `drops[]`，不分页，只在第一页返回：它们受项目和最长 31 天的时间段限制，不计入分页的上限。只读，写法与 Dashboard 的数据接口一样只供网页使用，不保证稳定。

### 遥测明细接口

`GET /api/v1/replay/telemetry`，参数 `session` 写会话名，`from`、`to` 写时刻，跨度最长一天，另有 `after` 用来续取。返回 `{records[], next}`：这段时间里这个会话的模型请求和工具调用，也就是 `api_request`、`api_error` 和 `tool_result` 三种原始事件，按时刻和编号排列，其他事件和指标不返回；`api_error` 是失败的模型请求，带着错误信息，属于 REQ-replay-018 说的模型请求，每页最多 500 条，每条是名字、时刻和保存的属性，不含对话和工具的内容（REQ-replay-018）。还有没取完的，`next` 是 `{at, id}`，页面带 `after` 接着取。早于 `raw_since` 的时段没有结果。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 条目和当前状态、依赖、待定事项、决策、开着的等待记录、统计信息、平时用时、agent 归属；回放另用 `EventsBetween`、`StatusAt`，带时间段的 `Waits` 和 `Pendings`，`Decisions`、`DecisionCorrections`、`GetMany` | 不重新推导 |
| [reconcile](design-reconcile.md) | `Current`，当前的异常；`ContentQuality`，自报内容的质量；回放另用 `History` 和 `Gaps` | — |
| [telemetry](design-telemetry.md) | `LastReceived`，每个会话最近一次收到遥测的时刻；`LinkTokensByDay`，统计的 Token usage；回放另用 `RawSinceTx`、`Buckets`、`Daily`、`Details` 和 `Drops` | 主页面只用前两个；回放用的读取在请求的只读事务里调用 |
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
| Token usage | 总和，另按四类分开 | `ledger.AgentLinks` 取这个项目各条目上的全部 agent 归属，包括撤销了的，`telemetry.LinkTokensByDay` 按天相加（REQ-dashboard-023）。撤销了的归属只剩过了保留期、没有改算走的那部分。会话登记事件时上报的 `tokens` 不用 |
| Reported content | 应当写的、漏写的、不一致的处数和更正的次数（REQ-dashboard-018） | `reconcile.ContentQuality` |

走势按本机时区的日期分成每天一个点，用同样的算法得出当天的数值。没有记录的日子没有点，Returns 和 Token usage 写零。Reported content 只有数值，没有走势，因为漏写和不一致说的是现在的情况，过去某一天还差几处没有保存。

Time per phase 与“平时要多久”的数据来源相同，范围不同：前者只看 30 天，用来看变化；后者用全部记录，用来判断这一次是快是慢。

### 刷新

网页每 5 秒取一次数据（REQ-dashboard-004），上一次没有返回时不发下一次。一次读取 10 秒没有返回，按读取失败处理。读取失败时保留已经显示的内容，在页面顶部写明“Cannot reach the service”和内容是什么时候的，继续按间隔重试，恢复之后自动更新。数据已经读到、只有网页文件 `/trend.js` 或 `/render.js` 加载失败时，页面写明“The page did not load completely; it will reload automatically”（状态 `incomplete`，样式同 `stale`）；第一次失败只显示提示，下一次读到数据时再试一次加载，仍然失败才重新载入。地址不变，选中的项目因此保留；加载成功后重新计数。两次重新载入至少间隔 60 秒，上一次的时刻记在 `sessionStorage`，记录的时刻晚于现在时当作没有记录；`sessionStorage` 不可用时只显示提示，不自动重新载入。期间数据也没有读到的，仍按“Cannot reach the service”处理，等服务恢复之后再判断，不自动重新载入。

标题、评论、背景和说明文字来自会话和外部，网页一律作为文字插入，不解释成 HTML，并用内容安全策略禁止执行页面文件之外的脚本。

### 回放

回放 example/app 在 12 月 17 日 10:00 到 18:00 的经过，跨度不到一天，所以会话按 60 秒切段：

| 账和遥测里的情况 | 回放上看到的 |
|---|---|
| 单元 18 的开工没有写起因，两分钟之前单元 17 落地，使它的开工依赖满足 | 开工写明没有起因，不按依赖或前一件事去猜 |
| 合并列车使单元 17 落地，服务登记落地 | 落地的起因是引起它的那次上车，这是服务确知、登记在账上的 |
| engineer-1 在 11:00 登记单元 15 等本机负载，11:25 开工时服务结束了这条记录 | 等待记录画成 11:00 到 11:25 的一段，写明种类、等什么和原因；经过里有开始和结束两条，都归 engineer-1；engineer-1 一行这段时间没有遥测，写明在等；单元 15 从 11:25 起是实现中 |
| architect-a 在 12:00 提出待定事项，12:10 登记用户的答复；13:00 提出 #41 没有关的异常，接收者是 engineer-1；13:05 engineer-1 说明原因；13:20 异常消失 | 经过里依次是待定事项的提出和结果、异常的提出、说明原因和消失五条，说明原因的那条带着原因，记入账的那条决策不另列；只看 engineer-1 时有异常的三条，只看 architect-a 时有待定事项的两条 |
| 服务在 15:49 到 16:52 没有运行 | 各会话一行这段时间写明不知道，不写没有收到遥测 |
| engineer-1 在 14:10 那一分钟有 6 次模型请求、3 次工具调用，另有一次上下文压缩 | 那一段画成忙；点开它，遥测明细接口返回这 9 条，没有压缩那一条 |
| 时间段换成 100 天之前的一天 | 会话一行只有当天的合计，单元的行和经过照常 |
| 单元 12 在 9:40 开工，10:00 时仍在实施 | 单元 12 的一行从 10:00 开头就是实现中，开头的计数里算它 |
| engineer-2 在 18:20 补登一件开工，插在 17:50 登记的送审之前，写明发生在 17:30 | 这件事出现在 17:30，标明补登 |
| engineer-1 在 15:00 登记送审，写明发生在 14:40，排在最后 | 这件事出现在 14:40，同样标明补登 |

一次读取的步骤：

一件事和一条等待记录的显示时刻，写了发生时间的用发生时间，没有写的用登记的时刻；待定事项、决策和异常没有发生时间，用登记的时刻。筛选、排序、续取和画在哪里，都用显示时刻。

1. 检查参数。没有 `project`，`to` 不晚于 `from`，或者跨度超过 31 天，返回 `invalid-argument`，最后一种写明最长 31 天（REQ-replay-003）。
2. 按跨度定 `bucket_seconds`：一天以内 60 秒（REQ-replay-012），五天以内 300 秒，再长 3600 秒。每个会话因此最多约 1500 段。
3. 在一个只读事务里读：`EventsBetween` 按显示时刻取事件，到上限为止，取不完的给 `next`；`StatusAt` 取 `from` 时还没有结束的条目的状态，放进 `initial`，它的次序与 `EventsBetween` 相同，所以页面从 `initial` 往后推出的状态与事件的先后一致；`Waits` 和 `Pendings` 按时间段取起止区间与它重叠的等待记录和待定事项，等待记录的区间用显示时刻，没有结束的区间算到现在；`Decisions` 取时间段里的决策，`DecisionCorrections` 取这些决策的更正；`reconcile.History` 和 `Gaps`；用到的条目用 `GetMany`。事件的起因由 `EventsBetween` 连同说明文字一并给出，不另外读取。
4. 会话取第 3 步返回的记录里出现的全部会话：`events[]` 的 `by`；`waits[]` 的 `started_by` 和 `ended_by`，服务结束的取 `started_by`；`pendings[]` 的 `raised_by` 和 `resolved_by`；`decisions[]` 的 `by`；`anomalies[]` 的提出时接收者 `recipients`；再加上有经过的条目和 `initial` 里的条目的 owner 和 assignee。去掉重复的，按名字排列，到上限为止，多的给 `sessions_next`。经过按会话筛选时每一条都归到其中一个会话，所以这些会话即使在时间段里没有登记过别的事也要列出，例如只结束过别人的、不属于任何条目的等待记录，只答复过待定事项，或者只收到过异常的会话。
5. 会话的遥测按 `raw_since` 分开（REQ-replay-017）：时间段里不早于 `raw_since` 的部分用 `telemetry.Buckets`，按段画；整天早于 `raw_since` 的日子用 `Daily` 取这一天的汇总，整天只显示汇总。`raw_since` 所在的那一天只取一侧：晚于它的部分按段画；早于它的部分标“Raw telemetry deleted”，不画数，也不在时间线上用那天的每日汇总，因为那天的汇总含有晚于 `raw_since` 的请求，再加上按段的数会重复计算。例如 `raw_since` 是 9 月 19 日 15:00：时间段是当天 16:00 到 18:00 的，全部按段画；是当天 9:00 到 18:00 的，9:00 到 15:00 标原始遥测已删除，15:00 到 18:00 按段画，`days[]` 为空；是 9 月 18 日 0:00 到 19 日 18:00 的，18 日显示当天的汇总，19 日照前一种。

事件和会话各自分页，上限都是“最多”：每页的 `events[]` 最多 2000 件、序列化之后最多 1 MiB，每页的 `sessions[]` 最多 20 个、序列化之后最多 1 MiB，先到哪个就停在哪里。服务端逐件加入事件，累加 `events[]` 序列化之后的字节数，再加一件就会超过 1 MiB 时停下，给出 `next`；会话同样按 `sessions[]` 自己的大小累加，给出 `sessions_next`。不分页的字段不计入这两个上限。事件页至少含一件事，会话页至少含一个会话，续取因此总能前进。一件事本身就超过 1 MiB 的是例外：这一页的 `events[]` 只有它。一个会话的段数由 `bucket_seconds` 限定，最多约 1500 段，每段几百字节，加上最多 31 天的汇总，不到 1 MiB，所以会话没有这样的例外。没有记录的段不列出，遥测只给按段的合计，明细另由遥测明细接口取。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

页面从 `initial` 的状态开始，按事件依次往后推，把单元每一刻的状态画成阶段（REQ-replay-004）；时间段开始之前就在进行的单元从开头画起。计数卡数的也是这几种，开头的计数包括 `initial` 里的单元（REQ-replay-007）：

| 当前状态 | 阶段 | 计入 |
|---|---|---|
| Created、Dispatched、Reopened | 不画 | — |
| In progress，最近一次建立或重新开始之后还没有送审或批准过 | 实现中 | 在实施 |
| In progress，最近一次建立或重新开始之后送审或批准过，包括没有退回、自己要改而再次开工的；Returned | 返工 | 在实施只算 In progress |
| Submitted | 等评审 | 等评审 |
| Approved、Boarded、Unboarded | 已批准等落地 | 已批准还没有落地 |
| Landed、Completed、Withdrawn | 在这一刻画标记，之后不画 | — |

一件事画在它的显示时刻。两种事标明补登（REQ-replay-021）：带 `before` 插到已有的事之前的，也就是 `backfilled` 为真的；写了发生时间、而发生时间早于登记时刻的，即使排在最后。

经过由页面把几类记录合在一起，只留显示时刻在 `[from, to)` 里的，按显示时刻排列；显示时刻相同的，按事件、等待记录、待定事项、决策、异常的次序，同一类再按编号，同一条记录的开始和结束、提出和结果时刻相同的，开始在前、结束在后（REQ-replay-010、REQ-replay-016）。“全部”里每一条都出现；按会话筛选时，每一条归下表的会话：

| 经过里的一条 | 显示时刻 | 归哪个会话 |
|---|---|---|
| 事件 | 发生时间，没有写的用登记的时刻 | 登记人；服务登记的不归任何会话，只在“全部”里 |
| 等待的开始 | `start_occurred_at`，没有的用 `started_at` | `started_by` |
| 等待的结束 | `end_occurred_at`，没有的用 `ended_at` | `ended_by`；服务结束的归登记人 |
| 待定事项的提出 | `raised_at` | `raised_by` |
| 待定事项的结果 | `resolved_at` | `resolved_by` |
| 决策 | `at` | `by` |
| 异常的提出、说明原因、消失 | `raised_at`、`dismissed_at`、`cleared_at` | 提出时的接收者，即 `recipients`，三条相同 |

等待的两条和会话一行上的等待段都写明种类、等谁或等什么，以及原因（REQ-replay-015）。说明异常的原因时账上会多一条决策，它就是那条异常的“说明原因”：按 `dismiss_decision` 对应，显示在说明原因的那一条上，带着原因，不另列为决策。几条异常一起说明原因、共用一条决策的，经过里合成一条“说明原因”，列出这几条异常，决策只出现这一次。

会话一行的每一段，有遥测记录的画成忙（REQ-replay-011）。深浅由活跃秒数、模型请求数和工具调用次数三项综合得出：页面取完全部会话之后，每一项除以这个时间段里全部会话、全部段的这一项的最大值，最大值为零的按零计，再取三者的平均值。深浅分五档，按平均值落档：不超过 0.2 的是第一档，平均值为零而有记录的段也在这一档；大于 0.2、不超过 0.4 的是第二档；依此类推，大于 0.8 的是第五档。非零的低值同样按区间落档。所以连续活动、活跃秒数都满的几段里，请求和工具调用多的颜色更深。等待记录另外按自己的起止区间画成一段，画在登记人的一行上，独立于按遥测切的段：与忙的段可以叠在一起，不被遥测盖住，所以会话在等的时候仍在活动也看得出来（REQ-replay-015）。没有遥测记录的段按下面的次序取第一个成立的说明，都按区间是否与这一段重叠判断，不看现在的状态（REQ-replay-013、REQ-replay-014）：与服务没有运行的时段重叠，写不知道；与这个会话登记的一条等待记录的起止区间重叠，写在等，等答复的记录因此画在提问的一方、也就是在等的那个会话的一行上；与它提出的一个待定事项从提出到有结果的区间重叠，写在等用户决定；其余写没有收到遥测。还没有结束的等待记录和待定事项，区间算到现在。丢弃的计数不分会话，写在那一天上方的说明里。

播放在浏览器里进行，按时间走：每秒前进的时长可以选 1、3、10 或 60 分钟，当前时刻之前的事出现在经过里；上一件、下一件跳到前后最近的事的时刻；拖动时间轴跳到任意时刻（REQ-replay-005、REQ-replay-006）。经过可以按会话筛选（REQ-replay-010）。事件和会话取不完时，页面分别带 `after` 和 `sessions_after` 依次续取，全部取完才开始播放。

## 错误与失败语义

| 情况 | 网页上看到什么 |
|---|---|
| `project` 没有登记 | 数据接口返回 `unknown-project`，页面写明“Project is not registered”或“Project <名称> is not registered”，并列出可选的项目 |
| 服务停着 | 已经打开的页面保留上一次的内容，写明“Cannot reach the service”和时间；新打开的连接失败 |
| 读取数据库失败 | 数据接口返回 `internal`，处理与服务停着相同 |
| 没有登记过项目 | 各区块都为空，区块写明“None”，页面顶部状态写明“No projects registered” |

一次读取要么返回全部区块，要么整个失败，不返回缺少一部分的内容，否则空的区块会被误认为没有事情。

回放的数据接口另有：没有 `project`、时间段倒置或超过 31 天，返回 `invalid-argument`；项目没有登记，返回 `unknown-project`。这两种错误的应答都带 `projects[]`，页面靠它显示项目的选择；遥测明细接口的会话没有登记过，返回 `unknown-session`；`to` 不晚于 `from`，或者跨度超过一天，返回 `invalid-argument`。回放页面在这些情况下的显示见[回放页面](#回放页面)；读取失败时写明原因，不播放。

## 并发与事务边界

全部区块在同一个只读事务里读取，内容是同一时刻的：同一个单元不会既在“In progress”又在“Recently finished”。只读事务不取写锁，不挡住会话的登记。近 30 天统计、最近完成、未结束条目、挡住未结束单元的依赖和平时用时缓存在内存里。最近完成的缓存键包括查询范围、账的最大变化序号、本机日期和窗口边界；近 30 天统计的缓存键在它们之外，还包括窗口起点的本机日期、各项目 target-ci 指标中位数、次数的指纹和各项目自报内容的指纹，指纹由 `reconcile.ContentQualityFingerprint` 给出；查缓存前只算指纹，命中时跳过 `ContentQuality`，指纹变化或缓存过期时才重新计算自报内容的质量；未命中时先算指纹再计算统计，写缓存前用 reconcile 服务的 `ContentQualityRulesVersion` 重检内存里的规则快照，查询失败不写缓存；未结束条目和挡住它们的依赖使用同样的查询范围、最大变化序号、本机日期和窗口边界；平时用时的缓存键是项目、条目种类、离开的状态和账的最大变化序号。键一致、当前时刻仍在有效期内的，直接使用上次的结果，平时用时只看最大变化序号；其余区块每次请求都重新读取。Token usage 取自遥测，遥测写入时账的变化序号不变，所以它不进这份缓存，每次重新读取。几个页面同时打开互不影响。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

回放的每次读取也在一个只读事务里，不缓存。续取的几页各在自己的事务里，时间段的结束晚于读取时刻的，后几页可能多出之后登记的事。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 数据接口 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/module.go` |
| 统计 | 已实现 | `internal/dashboard/stats.go` |
| 自报内容的质量 | 已实现 | `internal/reconcile/quality.go`、`internal/dashboard/data.go`、`internal/dashboard/stats.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js`、`internal/reconcile/content_fingerprint.go` |
| 决定的来源和更正 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/web/render.js` |
| 没有收到遥测的会话 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js` |
| 开着的等待记录 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css` |
| 网页 | 已实现 | `internal/dashboard/web/`、`internal/dashboard/webfs.go` |
| 统计里按 agent 归属的 Token usage | 已实现 | `internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/web/render.js` |
| 回放页面 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/app.js`、`internal/dashboard/web/replay/`、`internal/host/replay_page.go` |
| 回放的数据接口和遥测明细接口 | 已实现 | `internal/dashboard/module.go`、`internal/dashboard/replay.go`、`internal/dashboard/replay_wire.go`、`internal/dashboard/replay_telemetry.go` |

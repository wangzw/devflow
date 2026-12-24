# notify 模块

`notify` 位于 `internal/notify`，在 `ledger`、`train` 和 [peers](design-peers.md)（[REF-peers](../../references.md)）之上、`reconcile` 之下。它按次序处理账的变化、外部变化和合并列车的事件，查表得出每个事件发给谁，把[通知](../../glossary.md)和名单保存下来，会话用 `notify.events` 来取；通知产生之后，notify 经 peers 消息[唤醒](../../glossary.md)接收的会话（[ADR-peers-wake](../../adr/adr-peers-wake.md)）。它不推导依赖是否满足，不发现异常，不记录会话读到了哪里，也不规定会话多久来查、收到之后做什么。可以把它看成一个分信的人：来一件事，查一次名册，编号入柜，收信的人定时来取；留了门铃的，有信时再按一下门铃。

先读核心概念、职责和[事件与接收者](#事件与接收者)，再读核心算法与流程开头的走查，然后读[查询](#查询)和[唤醒](#唤醒)。其余各节供实现和查证时使用。

## 核心概念

产生和取得是分开的两半，中间只隔着数据库里的通知表。

产生的一半只有一个执行者。它从 `ledger`、`external` 和 `train` 取下一条变化，在一个事务里保存得到的通知并前移这个来源的处理位置。没有提交就等于没有处理，重启之后再来一次；提交了就不会再处理，所以通知不丢也不重（REQ-notice-028）。一条变化反复处理失败时，执行者把它[搁置](../../glossary.md)，不让它挡住后面的变化。

取得的一半由会话驱动。会话定时来查，带来自己最后收到的编号；服务立即返回编号更大的、发给它的通知，没有就返回空列表（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。服务不记录谁收到了哪里，只记每个会话最近一次查询的时间，所以会话退出、服务重启和连接断开都只是让会话晚一点来取。

轮询不是[唤醒通道](../../glossary.md)，它始终可用，是不丢通知的保证；唤醒通道只缩短延迟。唤醒通道只有 peers 一条：peers 启用且会话有有效地址的，通知产生之后服务发一条消息让它来查；其余的会话没有唤醒通道，只靠自己定时来查。唤醒消息只叫会话来查，通知本身仍由查询取得。服务不声明 MCP 事件类型，没有订阅推送，见[以 speed 的能力为前提](../architecture.md#以-speed-的能力为前提)。

## 职责

- 处理账的变化、外部变化和合并列车的事件，按[事件与接收者](#事件与接收者)得出名单，保存通知并编号（REQ-notice-024、REQ-notice-058）。
- 按处理的次序决定一条评论是单独通知还是计入条目登记时的汇总（REQ-notice-007、REQ-notice-052）。
- 把持续处理失败的变化搁置并定时重试，使后面的变化照常产生通知（REQ-notice-049、REQ-notice-050），重试产生的通知标明 `delayed`（REQ-notice-051）；向 `reconcile` 提供搁置的变化。
- 为 `reconcile` 保存异常的通知（REQ-notice-011），读取时标出其中已经不再开着的异常（REQ-notice-048）。
- 提供 `notify.events`，立即返回发给本会话的新通知（REQ-notice-001），并记下每个会话最近一次查询的时间。
- 通知提交之后、服务启动时和每次登记到 Broker 成功之后，经 peers 给接收的会话发唤醒消息，判断地址和唤醒是否失效（REQ-notice-041、REQ-notice-043 至 REQ-notice-046、REQ-notice-059 至 REQ-notice-061）。
- 向 `dashboard` 提供每个会话最近一次查询的时间和唤醒状态（`ReadStates`），以及认不出项目的搁置的变化（`Shelved`）。
- 删除超过保留期的通知。

### 非职责

- 判断依赖满足、任务的单元全部结束和条目结束，由 [ledger](design-ledger.md) 负责。
- 读取评论和 CI，由 [external](design-external.md) 负责。
- 检查、作废和落地合并段，判断目标分支的状态，由 [train](design-train.md) 负责。train 只提供事件，发给谁由 notify 决定。
- 发现异常，规定异常发给谁，以及有搁置的变化时提出的异常，由 [reconcile](design-reconcile.md) 负责。
- 传递会话之间的消息，由会话自己发送。派发、送审、退回和批准因此不产生通知（REQ-notice-013）。
- 向 Broker 登记、持有[专用话题](../../glossary.md)、列出话题里的 agent 和发送消息，由 [peers](design-peers.md) 负责。发给服务的 peers 消息一律不接收（REQ-notice-056），notify 只发不收。
- 保存会话上报的 peers 地址，由 [session](design-session.md) 负责。
- 记录会话收到或处理到哪里，由会话自己记住。
- 会话什么时候查询、空闲时多久查询一次、收到通知和唤醒消息之后做什么，见 [skill](design-skill.md)。
- 判断会话[在线](../../glossary.md)，由 [session](design-session.md) 负责。
- 展示最近一次查询的时间和唤醒状态，由 [dashboard](design-dashboard.md) 负责。

## 外部接口契约

### 供其他模块调用

```go
type Notice struct {
    Project    external.ProjectID // 0 表示不属于某一个项目
    Item       ledger.ItemID      // 0 表示没有条目
    Event      string
    Text       string
    Data       json.RawMessage    // 异常写 {"anomalies": [编号]}
    Recipients []session.SessionID
    At         time.Time          // 事情发生的时刻
}

// AnomalyStates 由 notify 声明、reconcile 实现，notify 不导入 reconcile。
type AnomalyStates interface {
    Closed(tx *gorm.DB, ids []int64) ([]int64, error)
}

type Wake string

const (
    WakePeers       Wake = "peers"
    WakeIneffective Wake = "ineffective"
    WakeNone        Wake = "none"
)

type ReadState struct {
    Session       session.SessionID
    LastQueriedAt *time.Time // 从没有查询过时为空
    Wake          Wake
}

type ShelvedChange struct {
    Project       external.ProjectID // 0 表示认不出项目
    Source        string             // ledger、external 或 train
    Seq           int64
    Attempts      int
    LastError     string
    FirstFailedAt time.Time
    LastFailedAt  time.Time
}

type Service interface {
    Publish(tx *gorm.DB, n Notice) (int64, error)
    Published()
    SetAnomalyStates(a AnomalyStates)
    ReadStates(tx *gorm.DB) ([]ReadState, error)
    Shelved(tx *gorm.DB) ([]ShelvedChange, error)
}
```

| 方法 | 语义 |
|---|---|
| `Publish` | 在调用方的事务里保存一条通知和名单，返回编号，编号怎样取见[编号](#编号)。名单先去掉重复的和空缺的；剩下为空时不保存，返回 0（REQ-notice-012、REQ-notice-018）。事务提交之后，接收者查询就能得到 |
| `Published` | `Publish` 的调用方在事务提交之后调用，让 notify 为新提交的通知发出[提交之后的信号](#提交之后的信号)。不调用的，信号最多晚 1 分钟 |
| `SetAnomalyStates` | 设置 `AnomalyStates` 的实现。speed 先构造 notify、后构造 `reconcile`，所以 [host](design-host.md) 在 speed 的 Init 阶段调用它一次，这时两个模块的实例都已构造、都还没有启动；启动之后不再调用。没有设置时，通知对象省略 `closed_anomalies` |
| `AnomalyStates.Closed` | 给出 `ids` 里已经说明原因或已经消失的异常编号，查不到的编号不返回，见[已经结束的异常](#已经结束的异常)。实现在 [reconcile](design-reconcile.md) |
| `ReadStates` | 每条会话记录一行：最近一次调用 `notify.events` 的时间（`queried_at`）和唤醒状态。会话记录由 [session](design-session.md) 的 `All` 列出，没有 `notify_reads` 记录的会话 `LastQueriedAt` 为空。会话记录、`LastQueriedAt` 和保存的地址在调用方的事务里读出；`Wake` 由保存的地址和内存里的状态得出，取值见[唤醒状态](#唤醒状态) |
| `Shelved` | 搁置表里的全部变化，含来源、序号、项目、失败次数、最近一次的错误、首次和最近一次失败的时间，认不出项目的 `Project` 为 0。`reconcile` 用它按项目提出异常，`dashboard` 用它显示 `Project` 为 0 的变化 |

### notify.events

`GET /api/v1/notify/events`，查一次就返回，不等待新的通知。它不要求会话在某个项目里，返回发给本会话的全部项目的通知。它是唯一的轮询接口。

| 参数 | 含义 |
|---|---|
| `after` | 可选，通知编号。返回编号大于它的通知（REQ-notice-025）。不写，或者大于现有的最大编号，返回保留期内的全部（REQ-notice-026） |
| `woken` | 可选，正整数。会话因为收到服务的 peers [唤醒消息](#唤醒消息)而来查询时，照常带自己保存的 `after`，另带 `woken`，写消息里的那个编号。它只用来确认唤醒送到了，不影响返回哪些通知，见[唤醒失效](#唤醒失效) |

```json
{
  "notifications": [
    {
      "number": 61,
      "at": "2026-12-16T15:02:10+08:00",
      "project": "example/app",
      "event": "unit-landed",
      "item": {
        "id": 12,
        "kind": "unit",
        "title": "Use default on truncation",
        "issue": "example/app#41",
        "status": "Landed"
      },
      "text": "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
      "recipients": ["engineer-1"]
    }
  ],
  "last": 61,
  "wake": true
}
```

| 字段 | 含义 |
|---|---|
| `notifications` | 按编号从小到大，一次最多 100 条，正文合计最多 32 KiB，但至少一条 |
| `last` | 本次返回的最大编号，下一次作为 `after`；没有通知时省略 |
| `more` | 还有没返回的通知时为 `true`，否则省略。带上 `last` 再查询就得到 |
| `wake` | 布尔，始终出现。`true` 表示这个会话现在有一条唤醒通道生效（REQ-notice-039），条件见[唤醒的条件](#唤醒的条件) |
| `report_peers_address` | 服务需要会话重新上报 peers 地址时为 `true`，否则省略（REQ-notice-044） |

通知对象的字段：

| 字段 | 含义 |
|---|---|
| `number`、`at`、`project`、`event`、`text`、`recipients` | 编号、事情发生的时刻、项目、事件、正文和名单。`project` 不属于某一个项目时省略 |
| `item` | 条目，没有条目时省略 |
| `anomalies` | 只在 `event` 是 `anomaly` 时有，是这条通知包含的异常编号，用于 `reconcile.dismiss` |
| `closed_anomalies` | `anomalies` 里读取时已经不再开着的编号，包括自行消失的和已经说明原因的；没有时省略（REQ-notice-048） |
| `train` | 只在来自 train 事件的通知里有，含 `target`、`event_id`，针对合并段的通知另有 `segment_id`（REQ-notice-034），例如 `{"target": "main", "event_id": 812, "segment_id": 31}` |
| `delayed` | 这条通知由[搁置](#搁置)之后的重试产生时为 `true`，否则省略（REQ-notice-051）。它说的事可能已经过时 |

没有新通知时，应答是一个空列表加上 `wake`，省去 `last` 和 `more`，会话继续用原来的编号。空闲的会话反复查询，大多数应答都是这一种：

```json
{"notifications": [], "wake": false}
```

错误码用到 `no-session-key`、`not-registered`、`taken-over` 和 `invalid-argument`，含义见[错误模型](../architecture.md#错误模型)。`after` 为负数或不是整数、`woken` 不是正整数时返回 `invalid-argument`。`woken` 与服务 5 分钟内发给这个会话的编号都不相符的，不报错，忽略。

### 唤醒消息

经 peers 发给会话的消息只有两种，都不带通知的内容：

| 消息 | 文本 | 会话收到之后 |
|---|---|---|
| 唤醒 | `New notifications up to <N>. Call notify.events with woken=<N>.`，`<N>` 是这次唤醒所含通知里最大的编号 | 调用一次 `notify.events`，照常带自己保存的 `after`，另带 `woken=<N>`。`<N>` 只写进 `woken`，不当作 `after` |
| 重新上报地址 | `Report your peers address again.` | 重新读自己的[唯一地址](../../glossary.md)，调用 `session.rename`，`to` 写自己现在的名字，不写 `from`，带上 `peers_address`；应答有 `peers_topic` 的再加入一次。得到 `taken-over` 的停下 |

伪造唤醒的后果只是一次空查询。伪造重新上报的消息，后果是多上报一次地址；发给已经被接替的旧进程时，后果是它得到 `taken-over` 而停下，它本来就该停。重新上报不用 `session.register`：它能建立和接回会话，一个已经被接替、还在运行的旧进程会借它把会话抢回去；`session.rename` 对被接替的标识返回 `taken-over`，见 [session](design-session.md)。返回 `not-registered` 的按启动时的办法重新登记。会话收到之后怎样做见 [skill](design-skill.md)。

稳定性：以上签名、工具的参数和返回、事件的取值和两种消息的文本是契约。正文是给会话读的文字，其他程序不得解析。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 账的变化（`Changes`、`Subscribe`），条目和它的 owner、assignee，待定事项，提交属于哪个单元（`UnitOf`），项目全部条目的 owner（`Owners`），合并段属于哪些单元（`UnitsOfSegment`），项目里未结束单元的 assignee（`OpenUnitAssignees`） | 只读，不从事件重新推导 |
| [session](design-session.md) | 识别调用者，把会话编号换成名字，列出全部会话记录（`All`，`ReadStates` 用），读一个会话的 peers 地址（`PeersAddress`），列出全部会话的地址（`PeersAddresses`） | 通知里只存编号；只读，在调用方的事务里调用 |
| [external](design-external.md) | 外部变化（`Changes`、`Subscribe`），项目，一个 issue 上处理位置在上下界之间、不在搁置表里的评论的条数和最近一条的时间（`IssueComments`），评论变化的序号不大于给定位置的评论所在的全部 issue（`CommentedIssues`，只在 Migrate 阶段补建每个 issue 的评论位置时用） | 只在事务里读，不触发观察 |
| [train](design-train.md) | 合并列车的事件（按 `train_events` 的编号顺序，带所属项目和引起事件的会话；合并段的事件另带这个合并段的分支、末端提交和提交它的会话）、仍保留的最早编号和最新编号，以及事件写入之后的信号，即 `ManagerService` 的 `SourceEvents`、`SourceBounds` 和 `Subscribe`，约定见 [train](design-train.md#notify-的事件来源) | 只读；train 关闭时没有这个依赖，也没有这个来源 |
| [peers](design-peers.md) | `Service` 的 `Registered()`、`OnRegistered(f func())`、`Members(ctx)` 和 `Send(ctx, address, text)`，错误 `ErrNotRegistered`、`ErrNotFound`、`ErrNotVisible`、`ErrInboxUnwritable`。登记成功指服务的 agent 已经登记到 Broker 并且已经加入专用话题，两步都完成才算；`OnRegistered` 登记的回调在每次登记成功时调用，包括断开之后重新登记，回调都返回之后 `Registered()` 才读得到真 | `peers.enabled` 为 `false` 时不装配，peers 通道不生效；`Members` 和 `Send` 不在数据库事务里调用 |
| speed 的 HTTP、MCP 和数据库模块（[REF-speed](../../references.md)） | 提供工具，保存通知 | 工具的应答是普通的 JSON，不用推送 |

`reconcile` 和 `dashboard` 在 notify 之上，调用它的进程内接口：`reconcile` 用 `Publish`、`Published` 和 `Shelved`，`dashboard` 用 `ReadStates` 和 `Shelved`。notify 读异常的状态只经它声明的 `AnomalyStates`，实现在 `reconcile` 的 `Closed`，由 [host](design-host.md) 在 Init 阶段经 `SetAnomalyStates` 交给它，所以 notify 不导入 `reconcile`。peers 的 `Service`（`peers.enabled` 为 `false` 时为空）也由 host 装配时交给它。依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。

## UML 图

```mermaid
sequenceDiagram
    participant E as engineer-1
    participant W as notify.events
    participant P as 处理变化
    participant K as 唤醒
    participant B as peers
    participant D as 数据库
    E->>W: after=60
    W->>D: 同一写事务：识别调用者，查编号大于 60 的通知，更新 queried_at
    D-->>W: 没有
    W-->>E: 立即返回空列表，wake=true
    P->>D: 同一事务：保存 61 号和名单，前移处理位置
    P->>K: 提交之后：engineer-1 有新通知，最大编号 61
    K->>D: 只读事务：读 engineer-1 的地址，61 号保存在它的 queried_at 之后
    K->>B: 发给 engineer-1 的地址：New notifications up to 61. Call notify.events with woken=61.
    B-->>E: 唤醒消息
    E->>W: after=60，woken=61
    W->>D: 同一写事务：查编号大于 60 的通知，更新 queried_at
    D-->>W: 61 号
    W-->>E: 返回，last=61，确认唤醒送到
    Note over E: 处理 61 号，下一次带 after=61
```

查询不等新的通知，保存通知也不等会话的下一次查询；两者都是写事务，SQLite 同时只有一个写事务，所以一次查询和一次保存按先后进行。查询之后才提交的通知由提交之后的信号唤醒会话，或者由下一次查询取得。识别调用者、查通知和更新查询时间在同一个事务里，所以已被接替的会话取不到发给这个名字的通知。唤醒消息只叫会话来查，会话带的 `after` 仍是它自己保存的编号。

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `notifications` | 一条通知 | `number`、`project_id`、`item_id`、`event`、`at`、`text`、`data`、`created_at` |
| `notification_recipients` | 一条通知的一个接收者 | `number`、`session_id` |
| `notify_positions` | 一个来源处理到哪里 | `stream`（`ledger`、`external` 或 `train`）、`seq` |
| `notify_reads` | 一个会话最近一次查询的时间 | `session_id`、`queried_at` |
| `notify_shelved` | 一条搁置的变化 | `stream`、`seq`、`project_id`、`attempts`、`last_error`、`first_failed_at`、`last_failed_at` |
| `notify_issue_marks` | 一个 issue 上的评论已经算到哪里 | `project_id`、`issue`、`seq`，`seq` 是 `external` 的处理位置 |

`at` 是事情发生的时刻，对外显示；`created_at` 是保存的时刻，用来计算保留期，并与会话的 `queried_at` 比较。两者可能相差很久，例如停机期间的评论，按 `at` 计算会在会话读到之前就过期。

`data` 保存产生通知时项目的名字，条目的种类、标题、issue 和状态，异常的编号，来自 train 的通知的 `target`、`event_id` 和 `segment_id`，以及搁置之后重试产生的通知的 `delayed`。仓库改名之后，已保存的通知仍写原来的名字。正文和 `data` 保存之后不再改变，所以先后来取的接收者看到的内容相同（REQ-notice-022）；`closed_anomalies` 在读取时算出，不写回 `data`。会话名是例外：名单存编号，返回时换成当前的名字，与 Claude Code 里的会话名一致（REQ-session-002、REQ-session-009）。正文里因此不写会话名。

`notify_reads` 为每个会话保存 `queried_at`：最近一次以这个会话的身份调用 `notify.events` 的时间。应答没有 `more` 时取这次查询的时刻；应答带 `more` 时只取到返回的最后一条通知的 `created_at`，没有返回的通知不因为这次查询而算作已经取走。新的值早于已经保存的值时不变。它按会话的内部编号存放，改名和接替之后仍是同一条记录，不随通知的保留期删除，也不随通知级联删除。它起初是空的，会话第一次调用 `notify.events` 时建立它的记录；没有记录的会话按从没查询过处理。

查询之后新增的通知，指发给这个会话、保存时刻 `created_at` 不早于它的 `queried_at` 的通知；从没查询过的会话，发给它的通知都算。和 `queried_at` 同一时刻保存的通知按新增算，多发一次唤醒的代价只是一次空查询。notify 用它决定每一次唤醒发不发和启动、登记成功时给谁补发信号，见[唤醒](#唤醒)。它只看时间，不表示会话处理到了哪里。

`notify_issue_marks` 为每个 issue 记一个 `external` 处理位置，表示这个 issue 上的评论已经算到哪里，用法见[评论和条目的登记](#评论和条目的登记)。

notify 用嵌入的迁移文件改变已有的库，已经发布的 `0001_notifications.sql` 不修改：

- 新增的迁移重建 `notify_positions`：按原来的结构建一张 `stream` 的取值多出 `train` 的新表，把原有的 `ledger` 和 `external` 两行原样搬进去，删去旧表，再把新表改成原来的名字。SQLite 改不了已有的 `CHECK` 约束，所以只能重建。升级之后处理 train 的事件，写入 `stream` 为 `train` 的位置。
- 建立空的 `notify_reads`。升级之后第一次启动时，已有的会话都还没有记录，按从没查询过处理。
- 建立 `notify_shelved` 和 `notify_issue_marks`。建立 `notify_issue_marks` 的迁移另外写入一行待补的记号：`project_id` 为 0、`issue` 为 0，`seq` 取这一刻 `notify_positions` 里 `external` 的位置，没有的为 0。项目编号 0 不对应任何项目，这一行只表示“升级之前的评论还没有建位置”。

迁移文件不读 `external` 的表，所以每个 issue 的位置由 notify 在 speed 的 Migrate 阶段补上。全部模块声明的迁移文件由 speed 的数据库模块在它自己的 Migrate 里执行；notify 依赖数据库模块和 `external`，它的 Migrate 在两者之后调用，这时 `external` 的迁移也已经执行完。notify 的 Migrate 每次启动都看一次待补的记号，有记号的，在一个写事务里：

1. 用 `external.CommentedIssues` 读出 `external_issue_comments` 里 `issue-comment` 变化的序号不大于记号的 `seq` 的评论所在的 issue，即升级之前追加过评论变化的每一个 issue，不论当时有没有条目带着它。
2. 为每个这样的 issue 建一行，`seq` 取记号的 `seq`；已经有行的不动。
3. 删去记号。

离线执行 `devflow migrate` 只执行迁移文件，不调用模块的 Migrate，记号留到下一次启动服务时补。所以升级之后第一次处理到“条目带上了这个 issue”这件事之前，位置都已经建好，升级之前处理过的评论都不进汇总（REQ-notice-052）：其中处理时条目已经带着 issue 的，升级之前单独通知过；条目还没有带上 issue 的，升级之前没有通知，升级之后也不计入汇总，这一点接受。之后 issue 从条目上去掉再写回，或者换到别的条目，这些评论同样不进汇总。

下面这些状态只放在内存里，服务重启之后清空：

- 每个会话的唤醒：上一条发送成功的唤醒的编号和时刻，5 分钟内发给它的唤醒编号，合并中、等着到期发送的编号，peers 唤醒是否判为失效。
- 每个会话判为失效的地址；在这一次运行里出现在专用话题的列表里的地址。
- 已经发过重新上报请求的地址，最近一次受每分钟限制的列出专用话题的时间，最近一次登记成功之后的那一次列出是否已经做完。
- 正在重试、还没有搁置的那条变化第一次失败的时刻。

## 核心算法与流程

### 走查

初始状态：单元 12 属于任务 9，assignee 是 engineer-1；单元 15 等单元 12 落地才能开工，没有派发，owner 是 architect-a。最大的通知编号是 60，`notify_positions` 是 `ledger: 310`、`external: 200`、`train: 800`。engineer-1 最后收到的是 60 号，architect-a 最后收到的是 58 号，两者此后都查询过，各有一条 `notify_reads` 记录。peers 启用，服务已经登记到 Broker；engineer-1 上报过有效的 peers 地址，architect-a 没有。

| 步骤 | 发生了什么 | 提交之后的数据库 |
|---|---|---|
| 1 | `external` 看到目标分支移动，追加外部变化 201 | 通知不变 |
| 2 | `notify` 取出 201。`target-moved` 不在对照表里，只前移位置 | `external: 201` |
| 3 | `ledger` 登记单元 12 落地，在同一个事务里追加账的变化 311：`event`，落地；312：`dependency-met`，单元 15 的开工 | 通知不变 |
| 4 | `notify` 处理 311：单元 12 有上级，只有 `unit-landed`，发给 assignee | 通知 61，名单 engineer-1，`ledger: 311` |
| 5 | 提交之后，engineer-1 得到信号“最大编号 61”。它的地址有效，notify 经 peers 发唤醒，文本带 61 | 不变 |
| 6 | engineer-1 还没来查询，处理 312 的事务提交之前服务被杀掉 | 仍是 `ledger: 311`，没有 62 号 |
| 7 | 服务重启。61 号保存在 engineer-1 的 `queried_at` 之后，notify 对它补发信号“最大编号 61”，这时 peers 还没有登记到 Broker，这一次不发。peers 登记成功之后，notify 先列一次专用话题，engineer-1 的地址在列表里；再补发一次，经 peers 唤醒，文本带 61 | 不变 |
| 8 | 处理器从 312 继续：单元 15 没有派发，发给 owner。architect-a 没有唤醒通道，不发唤醒 | 通知 62，名单 architect-a，`ledger: 312` |
| 9 | engineer-1 带 `after=60` 和 `woken=61` 查询，返回 61 号，`last` 是 61，这次唤醒确认送到 | engineer-1 的 `queried_at` 更新为这一刻 |
| 10 | architect-a 到了下一次轮询，带 `after=58` 查询，返回 62 号 | architect-a 的 `queried_at` 更新为这一刻 |

一件事引起两个事件，得到两个编号和各自的名单（REQ-notice-023）。architect-a 在通知产生之后很久才来查询，也没有丢（REQ-notice-027）。第 6 步之前 engineer-1 收到过一次唤醒但还没有查询，61 号仍是查询之后新增的通知，所以重启之后再唤醒一次（REQ-notice-059）。两个会话手里的编号由它们自己保存，服务只记最近一次查询的时间。

### 事件与接收者

下表是全部的通知。没有列出的变化只前移处理位置，其中包括派发、送审、退回、批准和 issue 的关闭与重开（REQ-notice-013、REQ-notice-017），以及合并列车的过程事件（REQ-notice-033）。

| 通知的 `event` | 由什么产生 | 接收者 | 去掉引起这件事的会话 |
|---|---|---|---|
| `dependency-met` | 账的变化 `dependency-met` | 等待的条目：派发过的是 assignee，没有派发的是 owner（REQ-notice-002） | 否 |
| `dependency-unmet` | 账的变化 `dependency-unmet` | 同上 | 否 |
| `unit-landed` | 账的变化 `event`，单元落地 | 单元的 assignee（REQ-notice-003） | 是 |
| `task-units-ended` | 账的变化 `children-ended` | 任务的 owner（REQ-notice-004） | 否 |
| `unit-ended` | 账的变化 `event`，没有上级的单元落地、完成或撤回 | 单元的 owner（REQ-notice-006） | 是 |
| `issue-comment` | 外部变化 `issue-comment`，处理它时 issue 对应的条目已经登记，见[评论和条目的登记](#评论和条目的登记) | 条目的 owner（REQ-notice-007） | 不适用 |
| `issue-comments-before` | 处理条目登记这件事时，它的 issue 上有已经处理过的评论，见[评论和条目的登记](#评论和条目的登记) | 同 `issue-comment`（REQ-notice-052） | 否 |
| `pending-resolved` | 账的变化 `pending-resolved` | 条目的 owner 和 assignee；没有条目的，是提出它的会话（REQ-notice-009） | 是 |
| `target-ci-failed` | 外部变化 `target-ci-failed` | 项目全部条目的 owner，包括已结束的条目，去掉重复的（REQ-notice-010） | 不适用 |
| `target-ci-recovered` | 外部变化 `target-ci-recovered` | 同上 | 不适用 |
| `segment-failed` | train 事件 `segment_failed` | 合并段规则（REQ-notice-014、REQ-notice-031） | 是 |
| `segment-voided` | train 事件 `segment_voided` | 合并段规则 | 是 |
| `segment-blocked` | train 事件 `segment_blocked` | 合并段规则（REQ-notice-054） | 是 |
| `target-breakage-opened` | train 事件 `target_breakage_opened` | 目标分支规则（REQ-notice-032） | 是 |
| `target-breakage-closed` | train 事件 `target_breakage_closed` | 目标分支规则 | 是 |
| `target-paused` | train 事件 `target_paused` | 目标分支规则 | 是 |
| `target-resumed` | train 事件 `target_resumed` | 目标分支规则 | 是 |
| `target-changed-externally` | train 事件 `target_changed_externally` | 目标分支规则 | 是 |
| `target-missing` | train 事件 `target_missing` | 目标分支规则 | 是 |
| `target-capacity-available` | train 事件 `target_capacity_available` | 目标分支规则（REQ-notice-055） | 否 |
| `anomaly` | `reconcile` 调用 `Publish` | 由 `reconcile` 给出（REQ-notice-011） | 否 |

得出名单的规则：

1. 接收者取处理这条变化时条目的 owner 和 assignee，所以换人之后的通知发给新的会话（REQ-notice-019）。工作项用所属单元的 owner、assignee 和是否派发过。
2. 引起一件事的会话自己知道这件事，所以上表最后一列为“是”的去掉它（REQ-notice-015）。账的变化里，引起它的是登记这件事的会话。train 的事件里，引起它的是事件来源给出的引起事件的会话，由 train 在会话调用引起事件时记下：自己取消合并段、自己暂停或恢复目标分支的会话不收这条通知。`target-capacity-available` 例外，不去掉引起它的会话（REQ-notice-055）：一个会话取消自己的合并段空出了位置，它自己可能正有别的提交因为列车已满在等。依赖和单元全部结束是推导出来的，登记的会话不一定想得到，所以照发（REQ-notice-016）。由服务自己引起的事和没有会话的 HTTP 调用引起的事没有引起它的会话，不去掉任何会话。调用方自报的 `requested_by` 是文本，不用来定接收者。
3. 名单只列实际发给的会话，表示发给了谁，不表示对方已经看到。去掉之后为空的不产生通知，也不占用编号。
4. 任务已经结束的不产生 `children-ended`，由 `ledger` 保证（REQ-notice-005）。
5. CI 的失败和恢复只表示检查的结果。合并列车能不能继续接收，以 [train](design-train.md) 为准（REQ-architect-035）。
6. 会话和用户使用同一个 GitHub 账号，分不出评论是谁写的，所以新评论一律通知 owner，包括会话自己写的。
7. 补登的落地、完成和撤回，只有成为条目最近一件改变状态的事时，才产生 `unit-landed` 和 `unit-ended`。它之后还有别的事改变过状态的，条目不是因为它而结束，不产生。补登引起的依赖变化照常通知。
8. 处理变化 `event` 时，这件事已经删除的，不产生通知。删除引起的依赖变化照常通知，已经保存的通知不收回。
9. 来自 train 的通知，事件名是 train 事件类型把下划线换成连字符。`segment_accepted`、`segment_retry_requested`、`run_started`、`run_finished` 和 `segment_passed` 是过程事件或者由调用方自己引起，不产生通知；`segment_landed` 也不产生，落地由账上的 `unit-landed` 通知（REQ-notice-033）。`segment_blocked` 在同一个合并段第一次被保护规则拒绝和拒绝原因变了时才有，`target_capacity_available` 在目标分支上未结束的合并段从不小于 `train_capacity` 降到小于它、目标分支没有失效时才有，这两件事何时产生由 [train](design-train.md) 决定，notify 照事件通知，不另去重。
10. 合并段规则：调用 `ledger.UnitsOfSegment`，用事件带来的项目、合并段的分支和末端提交找单元，即有一件未删除的 `boarded`、分支和末端提交都与合并段相同的单元。找到的发给这些单元的 owner 和 assignee，再加上提交这个合并段的会话；找不到单元的只发给提交它的会话；两者都没有的不产生通知（REQ-notice-014、REQ-notice-031）。提交它的会话由 train 在接收合并段时记下，没有会话的 HTTP 调用留空。事件来源从事件行读出分支、末端提交和提交它的会话，合并段记录清理之后仍然读得到。之后按第 2 条去掉引起事件的会话。只找到一个单元的，通知的条目是它；找到几个的，条目为空，正文逐个写明。
11. 目标分支规则：这个项目全部条目的 owner（`ledger.Owners`），范围与 `target-ci-failed` 相同，再加上这个项目里未结束单元的 assignee（`ledger.OpenUnitAssignees`），去掉重复的（REQ-notice-032）。
12. 目标分支被外部改动或者消失时，受连累的合并段各有一条 `segment-voided`，目标分支另有一条 `target-changed-externally` 或 `target-missing`。两条说的是不同的事，都发。
13. 来自 train 的通知不带失败证据，带 `train` 字段，由会话用 `train.segment` 读合并段的详情（REQ-notice-034）。`segment-blocked` 针对合并段，带 `segment_id`；`target-capacity-available` 针对目标分支，不带。

### 评论和条目的登记

`external` 只读评论，不认识条目，评论属于哪个条目由处理器在处理时决定。规则只看处理的次序，不看评论是什么时候写的：

1. 处理一条外部变化 `issue-comment` 时，这个 issue 对应的条目已经登记的，产生 `issue-comment`，并按第 4 条把这个 issue 在 `notify_issue_marks` 里的位置推进到这条变化的序号；还没有登记的，只前移处理位置，不产生通知，也不推进这个 issue 的位置（REQ-notice-007）。
2. 条目已经登记，指处理器已经处理完“条目带上了这个 issue”这件事，即建立带这个 issue 的条目的 `event`（`created`），或者给条目写上这个 issue 的 `item-updated`。账上已经有这个条目，而这条变化还在 `ledger` 处理位置之后，或者还在搁置表里的，按还没有登记处理。处理器用 `ledger.Changes` 读处理位置之后的账的变化、用搁置表里的账的变化来判断。
3. 处理“条目带上了这个 issue”这件事时，处理器调用 `external.IssueComments`，下界是这个 issue 在 `notify_issue_marks` 里的位置，没有记录的取 0，上界是这一刻的 `external` 处理位置，另外传入搁置表里的外部变化序号，得到下界之后、上界及之前已经处理过的评论的条数和最近一条的创建时间。条数大于 0 的，产生一条 `issue-comments-before`，接收者与 `issue-comment` 相同（REQ-notice-052）。不论条数，这个 issue 的位置都按第 4 条推进到上界。
4. 推进一个 issue 的位置时，不越过这个 issue 上处理还搁置着的评论：搁置表里有这个 issue 的 `issue-comment` 变化的，位置只推进到其中序号最小的一条之前；推进的目标不比现有的位置大的，位置不变。搁置表里来源是 `external` 的变化属于哪个 issue，用 `external.Changes` 读出。

这个 issue 上没有搁置的评论时，下界和上界之间的评论处理时条目都还没有登记，所以都没有产生通知，由汇总计入；之后处理的评论，处理时条目已经登记，各自产生 `issue-comment`。issue 从条目上去掉又写回来，或者换到另一个条目，下界是这个 issue 已经算到的位置，单独通知过的和汇总过的评论不再进汇总，搁置的评论带来的例外见下面的代价。搁置的登记变化重试成功时，按重试那一刻的 `external` 处理位置汇总，搁置期间处理的评论也计入。搁置的评论不算处理过，汇总不计入，位置也停在它之前；它重试成功时按那时条目是否已经登记处理：已经登记的单独通知，没有登记的不产生通知，留给以后的汇总。代价是：位置停在搁置的评论之前的期间，排在它之后、已经单独通知或者计入汇总的评论，在 issue 从条目上去掉又写回来之后的下一次汇总里会再计一次，这一点接受。除这种重复之外，每条评论要么计入汇总，要么单独通知，不会两头落空，也不会重复。项目登记之前的评论 `external` 不读取，也不计入。

### 处理变化

```mermaid
flowchart TB
    start["启动、收到信号，或者过了 1 分钟"] --> peek["从每个来源各取下一条"]
    peek --> any{"有没有"}
    any -->|没有| start
    any -->|有| pick["取发生时刻最早的一条，相同时按账的变化、外部变化、train 事件的次序"]
    pick --> tx["开始事务：查条目和接收者，写正文，保存通知和名单，前移这个来源的位置"]
    tx --> done{"提交成功"}
    done -->|是| signal["发出提交之后的信号"]
    signal --> peek
    done -->|否| count{"同一条从第一次失败起超过 10 分钟"}
    count -->|否| retry["隔一段时间重试同一条"]
    retry --> tx
    count -->|是| shelve["同一事务：记进搁置表，前移这个来源的位置"]
    shelve --> peek
```

每条变化用一个事务，前一条提交之后才处理后一条，所以编号的次序就是处理的次序。同一个来源严格按序号处理，发生时刻只用来决定来源之间谁先。

来源有三个，各有自己的处理位置：`ledger` 的账的变化，`external` 的外部变化，以及 train 模块启用时 `train` 的事件。train 的事件来源由 [train](design-train.md) 提供：按 `train_events` 的编号升序跨全部项目读取某个编号之后的事件，每条带所属项目和引起事件的会话；合并段的事件另带这个合并段的分支、末端提交和提交它的会话。这几项读自事件行的内部列，不依赖合并段记录，合并段记录清理之后仍然读得到。每一种合并段事件都有这几列。notify 用到的分支、末端提交、提交合并段的会话和引起事件的会话都取自 `SourceEvent` 里读自这几列的字段，`segment_voided` 的载荷里同样带着的 `branch` 和 `head` 不用；正文里的其他内容，例如作废的原因、暂停的原因和容量，取自 `SourceEvent.Payload`。各种事件的载荷不因内部列而改变，见 [train](design-train.md)。提供方是 `ManagerService` 的 `SourceEvents`、`SourceBounds` 和 `Subscribe`，返回 `SourceEvent`，读取在 notify 的事务里进行，约定见 [train](design-train.md#notify-的事件来源)。`SourceBounds` 给出仍保留的最早编号和最新编号，`Subscribe` 给出事件写入之后的信号。train 关闭时没有第三个来源，处理器只看另外两个，已保存的 `train` 处理位置留着不动，来源是 `train` 的搁置的变化怎样处理见[搁置](#搁置)。收到 train 的信号，处理器立即处理，不等 1 分钟。train 的事件保留期远长于处理延迟；处理位置的下一条已经清理，即处理位置加一小于仍保留的最早编号时，从保留的最早一条继续，并记录警告。处理位置为 0 的不记警告：它是写入时 `train_events` 还没有事件，`SourceBounds` 给出的最新编号为 0，从保留的最早一条开始就是照常处理。还没有 `train` 处理位置时，notify 在 Migrate 阶段经 `SourceBounds` 取当时的最新编号写入 `train` 处理位置，不补发以前的事件。Migrate 阶段早于各模块的 Start，所以 train 启动时追加的事件，例如升级之后第一次启动的 `target_capacity_available`，都在这个位置之后，照常处理。train 关闭时不写，重新启用之后第一次启动的 Migrate 阶段补写。

处理失败时重试同一条，从 1 秒起逐次加倍，最长 1 分钟。同一条连续处理失败，包括 panic，从第一次失败起超过 10 分钟仍不成功的，就[搁置](#搁置)它，接着处理后面的变化；10 分钟之内恢复的短暂故障不搁置。

### 编号

`notifications.number` 是 `INTEGER PRIMARY KEY AUTOINCREMENT`。`reconcile` 的通知在它自己的事务里经 `Publish` 用同一张表编号。SQLite 同时只有一个写事务，所以编号按通知产生的次序递增，不会交错（REQ-notice-024）。删除通知之后编号也不复用。

搁置之后重试产生的通知，编号比在它之后处理的变化产生的通知大，所以在这里编号的次序不等于发生的次序。会话带着之前收到的编号查询，这个编号小于重试产生的编号，照样得到它（REQ-notice-058）。

### 搁置

同一条变化连续处理失败，包括 panic，从第一次失败起超过 10 分钟仍不成功的，处理器把它[搁置](../../glossary.md)：在同一个事务里把它记进 `notify_shelved` 并推进这个来源的处理位置，然后继续处理后面的变化（REQ-notice-049）。10 分钟之内恢复的短暂故障不搁置。第一次失败的时刻只在内存里记，服务重启之后从头算。记进搁置表的事务本身失败时，仍按处理失败重试同一条。搁置表保存来源、序号、项目、失败次数、最近一次的错误、首次和最近一次失败的时间。

搁置时记下它属于哪个项目：账的变化取条目的项目，外部变化和 train 事件取它们自带的项目；得不出项目的记 0。

搁置的变化每小时重试一次，服务启动时也重试一次。重试和第一次处理用同样的规则，接收者和正文按重试时的账得出。成功时在同一个事务里保存通知并把它移出搁置表（REQ-notice-050），这样产生的通知带 `delayed: true`（REQ-notice-051），因为它说的事可能已经过时；失败时次数加一，更新最近一次的错误和时间。重试成功的通知编号见[编号](#编号)。

搁置超过 7 天仍然失败的变化丢弃：这一次重试仍失败而首次失败已经在 7 天之前的，在一个事务里把它移出搁置表，写一条错误日志，写明来源、序号、项目和最近一次的错误，不产生通知。

train 关闭时没有第三个来源，来源是 `train` 的搁置的变化读不到事件，每小时和启动时的那一轮都不重试它们，失败次数和最近一次的错误也不变，它们留在搁置表里。7 天的期限照常计算：每一轮里，首次失败已经在 7 天之前的，按上一段丢弃并写错误日志。`Shelved` 照常返回它们，`notification-shelved` 照常反映。train 重新启用之后，它们和其他搁置的变化一样重试。

`reconcile` 经 `Shelved` 读搁置表，每个有搁置的变化的项目提出一条 `notification-shelved`；搁置表里这个项目的变化清空之后，不论是重试成功还是丢弃，异常自动消失，见 [reconcile](design-reconcile.md)。项目为 0 的搁置的变化只写日志，并由 [dashboard](design-dashboard.md) 显示。异常的通知由 `reconcile` 用 `Publish` 直接保存，不经过处理器，所以不会被搁置的变化挡住。

### 正文

正文的第一行写发生了什么，以后每行写一项关键信息，不写下一步该做什么（REQ-notice-020、REQ-notice-021）。编号、时间、条目和名单在各自的字段里，正文不重复编号、时间和名单。

条目写作 `Unit 12 (example/app#41 Use default on truncation)`，没有 issue 的省去 issue，下表用 `{条目}` 代表它。提交写前 7 位。

| `event` | 第一行 | 以后各行 |
|---|---|---|
| `dependency-met` | `{条目}: dependencies blocking start are all satisfied` | `Cause: {条目} Landed`；由改动依赖引起的写 `Cause: dependency changed`；由删除引起的写 `Cause: {条目} deleted the mistakenly registered Approved` |
| `dependency-unmet` | `{条目}: dependencies blocking start are no longer satisfied` | 起因，同上 |
| `unit-landed` | `{条目} landed` | 提交，例如 `Commit a1b2c3d` |
| `task-units-ended` | `all units of {条目} have ended` | `ledger.Summary` 给出的汇总，例如 `6 units, 5 landed, 1 withdrawn` |
| `unit-ended` | `{条目} ended: Landed` | 提交，或者撤回的原因，例如 `Reason: plan no longer needed` |
| `issue-comment` | `{条目} has a new issue comment` | `Author: ...`、`Link: ...`、`Comment: ...`，评论取前 500 个字 |
| `issue-comments-before` | `{条目} has earlier issue comments` | 条数和最近一条的创建时间，例如 `3 comments, latest at 2026-12-16T14:20:00+08:00` |
| `pending-resolved` | `Pending item 5 has a resolution: {待定事项的问题}` | `Resolution: ...` |
| `target-ci-failed` | `Target branch main CI failed` | 提交和它属于哪个单元，不属于任何单元的也写明；失败的检查；链接。例如 `Commit a1b2c3d, in {条目}` 或 `Commit a1b2c3d, not in any unit`、`Failed checks: ...`、`Link: ...` |
| `target-ci-recovered` | `Target branch main CI recovered` | 提交，例如 `Commit a1b2c3d` |
| `segment-failed` | `Segment 31 on main failed checks` | 单元，找到几个写几行，例如 `Unit: {条目}`；分支和末端提交，例如 `Branch: ...`、`Head a1b2c3d` |
| `segment-voided` | `Segment 31 on main voided: timeout` | `Detail: ...`，没有时省去；单元、分支和末端提交，同上 |
| `segment-blocked` | `Segment 31 on main blocked: branch_protected` | `Detail: ...`，没有时省去；单元、分支和末端提交，同上 |
| `target-breakage-opened` | `Target main is broken` | 失败的检查和最近一次通过的提交，例如 `Failing: ...`、`Last passed a1b2c3d` |
| `target-breakage-closed` | `Target main is no longer broken` | 修复它的合并段，例如 `Fixed by segment 35, head a1b2c3d`；`fixed_by.segment_id` 为 0 表示没有合并段落地、由外部修复，写外部修复文案，例如 `Fixed externally, head a1b2c3d`，不输出 segment 0 |
| `target-paused` | `Target main paused` | `Reason: ...`、`Requested by: ...` |
| `target-resumed` | `Target main resumed` | 同上 |
| `target-changed-externally` | `Target main changed outside the merge train` | `From a1b2c3d to e4f5a6b`、`Voided segments: 31, 32` |
| `target-missing` | `Target main no longer exists` | `Last head a1b2c3d`、`Voided segments: 31, 32` |
| `target-capacity-available` | `Target main has free capacity again` | 未结束的合并段数和容量，例如 `Open segments: 3 of 4` |
| `anomaly` | 由 `reconcile` 给出 | 由 `reconcile` 给出 |

限制上车的依赖把“start”换成“boarding”。起因用状态显示名，取自变化里记下的事件，不查当前状态，因为处理时状态可能又变了；事件为 `started` 时写“restarted”，由删除引起的写“deleted the mistakenly registered start”，其他事件仍用状态显示名。提交属于哪个单元由 `ledger.UnitOf` 得出。评论、作废和拒绝的说明、暂停的原因和 `requested_by` 是外部写入的文字，原样放进正文，不解释其中的内容。

正文最长 8 KiB，超过的在整行处截断，最后一行写明省略了几行，例如“1 more line omitted”或“3 more lines omitted”。第一行自己就超过的，或者第一行连同最后一行放不下的，在字符边界截断。一次核对发现许多同类异常时会遇到，`anomalies` 仍列出全部编号（REQ-reconcile-033）。

### 查询

一次 `notify.events` 的读写在一个短的写事务里完成：

1. 识别调用者，失败就以这个错误结束。
2. `after` 大于现有的最大编号时按没有写处理。账重新建立之后编号从头开始，会话手里的编号可能比现有的都大，照原样比较会漏掉通知。
3. 按编号从小到大，取编号大于 `after`、名单里有本会话的通知，到上限为止；后面还有的，`more` 为真。
4. 更新这个会话的 `queried_at`：`more` 为假时取这一刻，为真时取返回的最后一条通知的 `created_at`；比已经保存的值早的不变；没有记录的建立记录。
5. 带了 `woken` 的，按[唤醒失效](#唤醒失效)核对它是不是服务 5 分钟内发给这个会话的编号。
6. 这个会话的地址判为失效的，用 session 的 `PeersAddress` 读它现在保存的地址，按[地址失效和恢复](#地址失效和恢复)第 8 条核对。
7. 把名单里的编号换成会话现在的名字，算出 `closed_anomalies`。

事务提交之后，第 6 步需要再列一次专用话题的，在事务之外列出一次；然后算出 `wake` 和 `report_peers_address`，返回。

同一个会话同时查询几次，各得各的结果，`queried_at` 取其中较晚的值。查询之后，`queried_at` 之前保存的通知都不再算查询之后新增的通知，服务不再为它们发唤醒，所以通知返回之后不再提醒（REQ-notice-030）。会话带着同一个 `after` 再来，得到的是同样的通知，所以应答在途中丢失时，会话再查一次就能补上。

### 唤醒

#### 提交之后的信号

通知提交之后，notify 对每个接收会话发出一个内部信号“有新通知，最大编号 N”，提交之前不发。处理器在自己的事务提交之后发；`reconcile` 这类 `Publish` 的调用方在事务提交之后调用 `Published`。发信号的执行者记着已经发过信号的最大编号，每次读出编号更大的、已经提交的通知和名单，按接收者取最大编号。SQLite 同时只有一个写事务，编号按提交的次序递增，所以这样读不漏也不重。它每分钟也自己读一次，调用方没有调用 `Published` 的，信号最多晚 1 分钟。

服务启动时，这个最大编号取现有通知的最大编号，同时对每个有查询之后新增通知的会话补发一次信号，编号取其中最大的一条。查询之后新增的通知按 `notify_reads` 的 `queried_at` 在一个只读事务里按会话读出，没有记录的会话按从没查询过算。重启之前已经保存、还没来得及发信号的通知，因此不用等到下一次轮询（REQ-notice-059）。升级之后第一次启动，`notify_reads` 是空的，发给已有会话、仍保留的通知都算查询之后新增的，各补发一次；这时还没有会话上报过 peers 地址，不会发出唤醒。

peers 登记到 Broker 是后台进行的，服务启动时可能还没有登记，启动时的那一次补发对 peers 通道就会落空。登记成功指服务的 agent 已经登记并且已经加入专用话题，两步都完成才算。peers 每次登记成功之后，包括断开之后重新登记，调用 `OnRegistered` 登记的回调，回调都返回之后 `Registered()` 才读得到真。回调只在内存里记下这次登记之后的列出还没有做完，再通知 notify 自己的执行者，立即返回，由执行者做登记之后的处理（REQ-notice-059、REQ-notice-061）。这一次列出做完之前，notify 不发任何唤醒，见[发送之前的判断](#经-peers-发唤醒)；这期间被拦下的信号由第 2 步的补发带上，补发覆盖全部有查询之后新增通知的会话，所以不丢：

1. 先按[地址失效和恢复](#地址失效和恢复)第 4 条列一次专用话题，够不着的保存的地址因此在第一次发送之前就判为失效。列出出错的写日志，这一次列出也算做完，照常补发。
2. 再对这时有查询之后新增通知的会话补发一次信号，从没查询过的会话，发给它的通知都算。

notify 在自己的 `Start` 里先登记回调，再把启动时的补发交给执行者；启动时记为登记之后的列出还没有做完。peers 不为登记回调之前发生的登记补调回调，所以执行者做启动时的补发时，`Registered()` 已经为真的，按登记成功做登记之后的处理，同样先列出、后补发，列出做完之前不发唤醒。登记成功恰好发生在登记回调和读 `Registered()` 之间的，登记之后的处理做两次，第二次补发的信号由[发送之前的判断](#经-peers-发唤醒)拦下，不会发出重复的唤醒。

这个信号驱动 peers 唤醒。

#### 唤醒的条件

[唤醒通道](../../glossary.md)只有 peers 一条（[ADR-peers-wake](../../adr/adr-peers-wake.md)）。`peers` 模块装配并且已经登记到 Broker（`Registered()` 为真），会话保存了 peers 地址而且地址没有判为失效的，有信号给它时，服务经 peers 唤醒它（REQ-notice-041）。peers 唤醒判为失效不影响这一条。其余的会话没有唤醒通道，只靠轮询，服务不发唤醒。

`wake` 为 `true` 的条件：上一段经 peers 唤醒的条件都成立，而且 peers 唤醒没有判为[失效](#唤醒失效)。它与[唤醒状态](#唤醒状态)为 `peers` 等价。`wake` 只报告状态，空闲时多久查询一次由 [skill](design-skill.md) 规定。

#### 经 peers 发唤醒

列出专用话题（`Members(ctx)`，不含服务自己）和发送（`Send(ctx, address, text)`）由 [peers](design-peers.md) 模块的 `Service` 完成，notify 决定发给谁、什么时候发、发什么。会话的地址经 [session](design-session.md) 的 `PeersAddress` 读取。

- 消息是[唤醒消息](#唤醒消息)里的唤醒，只写最大编号和一句“请带上 woken=N 调用 notify.events”，不带通知的内容。
- 同一个会话 15 秒内最多发一条（REQ-notice-043）。第一条立即发；之后 15 秒内来的信号合并，到期时发一条，编号取期间最大的。发送失败的那一条不算已经发出：它不占 15 秒的限频，合并时比较的上一条唤醒只取发送成功的，所以 Broker 断开又重新登记时补发的信号照常立即发出。
- 每一次发送之前都判断一次，立即发的、合并之后发的和启动、登记成功时补发的都一样：服务没有登记到 Broker、最近一次登记成功之后的那一次列出还没有做完、会话没有保存地址或者保存的地址已经判为失效的，不发；发给这个会话、编号比上一条发送成功的唤醒更大的通知一条也没有的，不发；这些通知都早于会话的 `queried_at` 保存的，即会话在它们保存之后已经查询过，也不发。这时保存的地址、`queried_at` 和这些通知在一个短的只读事务里读出，唤醒发往这时保存的地址，`Send` 在事务之外调用。
- 文本带编号。发送之前的判断保证编号比上一条发送成功的唤醒更大，所以同一次运行里相邻两条不会相同。服务重启之后，内存里没有上一条唤醒，启动或登记成功时补发的一条可能和重启之前的最后一条相同；两条相隔不到 30 秒时会话一侧丢弃后一条，而 `Send` 照样成功。这条唤醒得不到确认，按[唤醒失效](#唤醒失效)判为失效，由轮询补上，这一点接受。
- 发送失败不重试，写日志，由轮询补上。`Send` 的结果按[地址失效和恢复](#地址失效和恢复)第 2 条分四种处理：`ErrNotFound` 和 `ErrNotVisible` 判地址失效；`ErrInboxUnwritable` 和其他错误，包括 `ErrNotRegistered`，不判地址失效，按[唤醒失效](#唤醒失效)立即判 peers 唤醒失效。
- 唤醒失效的会话照常发唤醒，见[唤醒失效](#唤醒失效)。

#### 地址失效和恢复

会话的[唯一地址](../../glossary.md)由名字、消歧标识和 Broker 指纹组成，换进程和改名都会让它变，同名的会话重启之后地址也不同。

1. 会话在启动、恢复和改名时重新上报，由 [session](design-session.md) 保存，这是地址保持有效的主要途径。
2. `Send` 的结果分四种：
   - `ErrNotFound`，即 peers 的 `not_found`：目标已经不在，进程退出了或者地址换了。地址判为失效。
   - `ErrNotVisible`，即 `not_visible`：目标还在，但和服务不在同一个话题，可能是刚上报还没来得及加入、服务换了话题，或者会话离开了话题。地址判为失效，由第 8 条恢复：会话已经加入的，服务登记在 Broker 上、这一分钟里还没有列过专用话题时，它下一次查询当场恢复，否则等之后的查询或者下一次列出；没有加入的得到 `report_peers_address: true`，重新上报并加入。所以不设宽限期，刚上报就被判为失效的会话只多一次核对。
   - `ErrInboxUnwritable`，即 `inbox_unwritable`：这一次没能写进会话，原因可能是暂时的。不判地址失效，算发送出错，按[唤醒失效](#唤醒失效)处理。
   - 其他错误，包括服务这时没有登记到 Broker 的 `ErrNotRegistered`：不判地址失效，按[唤醒失效](#唤醒失效)处理。
3. 列出专用话题（`Members`）的结果统一处理，不论是谁触发的：保存的地址在列表里的，记为在这一次运行里出现过，并清除它的失效状态；不在列表里而此前出现过的，判为失效；不在列表里也没有出现过的不动，它可能还没来得及加入。保存的地址用 session 的 `PeersAddresses` 在一个只读事务里读出。
4. 服务每次登记成功之后列一次专用话题，这一次例外：列出之前已经保存的地址，不在列表里的一律判为失效，不论此前有没有出现过；在列表里的照第 3 条处理。这一次列出做完之前不发任何唤醒，见[提交之后的信号](#提交之后的信号)，所以服务重启、Broker 重启、话题重新生成、话题文件丢失、数据库换回之后，够不着的地址在第一次发送之前就认出来，不需要记住话题是不是换过。这时被误判的地址，例如会话的适配器还没重新连上，由第 8 条在会话下一次查询时恢复。
5. 列出专用话题在发送之前和发送出错之后触发，最多每分钟一次；有信号要送给一个地址失效的会话时，也算发送之前。第 4 条登记成功之后的那一次不受这个限制。
6. 地址失效而服务已经登记到 Broker 的会话，`notify.events` 的应答带 `report_peers_address: true`（REQ-notice-044）；服务没有登记时不要求重新上报，重新上报也恢复不了唤醒，登记成功之后由第 4 条重新判断。地址失效的会话 `wake` 不因 peers 而为 `true`。失效状态和出现过的记录按地址记，会话上报了别的地址，两种记录都不再适用。它们只放在内存里，服务重启之后由第 4 条重新得出。
7. 列出专用话题时看到没有绑定到任何会话记录的唯一地址，即不在 session 的 `PeersAddresses` 列出的地址里，notify 给每个这样的地址发一次[重新上报地址](#唤醒消息)的消息。同一个地址在服务的一次运行里只发一次（REQ-notice-045）。
8. 地址判为失效的会话来查询时，notify 在查询的事务里用 `PeersAddress` 读它现在保存的地址：与判为失效的那个不同的，失效状态不再适用；相同的，服务已经登记到 Broker（`Registered()` 为真）时，在事务提交之后按第 5 条每分钟最多一次的限制再列一次专用话题，按第 3 条处理结果，地址在里面的清除失效状态，这次应答就不带 `report_peers_address`。这一分钟里已经列过的，或者服务没有登记到 Broker 的，不再列，失效状态不变。session 不需要回头通知 notify。
9. 会话收到重新上报的消息，或者看到 `report_peers_address: true`，就重新读自己的唯一地址，调用 `session.rename`，`to` 写自己现在的名字，不写 `from`，带上 `peers_address`；应答有 `peers_topic` 的再加入一次，重复加入在 Broker 上按成功处理，不产生重复的成员和投递。读不到地址、改名或者加入失败的，不因此停住，下一次应答仍要求重新上报时再做，见 [skill](design-skill.md)。

#### 唤醒失效

会话因为唤醒消息来查询时带 `woken`，服务据此确认唤醒送到了，不靠查询的时间去猜。notify 在内存里为每个会话记着最新一条唤醒的编号和发送成功的时刻，以及 5 分钟内发给它的全部唤醒编号。计时只看最新的一条。

- `Send` 出错而没有判地址失效的，即 `ErrInboxUnwritable`、`ErrNotRegistered`（服务这时没有登记到 Broker）和其他错误，见[地址失效和恢复](#地址失效和恢复)第 2 条，peers 唤醒立即判为失效（REQ-notice-060）。
- `Send` 成功之后 5 分钟内，没有收到这个会话带着 5 分钟内发给它的某个编号的 `woken` 查询，peers 唤醒判为失效（REQ-notice-046）。期间又发出新的一条，计时从新的一条重新开始，此前各条不再计时。所以先后发出 61 和 62、会话只带着 `woken=62` 来查询的，不判失效。
- 判为失效之后，`wake` 为 `false`，会话回到较短的轮询周期，通知照常发唤醒。服务收到一次 `woken` 等于它在 5 分钟内发给这个会话的某个编号的查询，状态恢复，此前各条不再计时；超过 5 分钟才带回来的 `woken` 不算。不带 `woken` 的查询不能恢复它，因为这时会话本来就按较短的周期在查。
- `woken` 与服务 5 分钟内发给这个会话的编号都不相符的，忽略。

这个状态只在内存里，服务重启之后按没有失效开始。唤醒发送失败和唤醒失效都写日志并体现在 `wake` 和唤醒状态上，不另设计数。

#### 唤醒状态

`ReadStates` 和 [dashboard](design-dashboard.md) 给出的唤醒状态是下面三个取值之一，按表中的次序取第一个成立的：

| 取值 | 条件 | `wake` | 怎样离开 |
|---|---|---|---|
| `peers` | peers 启用，服务已经登记到 Broker，会话保存了地址而且地址没有判为失效，peers 唤醒没有判为失效 | `true` | 服务与 Broker 断开，地址判为失效，或者唤醒判为失效 |
| `ineffective` | peers 启用，会话保存了地址而且地址没有判为失效，但服务没有登记到 Broker，或者 peers 唤醒判为失效 | `false` | 服务重新登记成功而且唤醒没有判为失效；或者收到相符的 `woken` 而且服务已经登记 |
| `none` | 其余：peers 关闭，会话没有保存地址，或者地址判为失效 | `false` | peers 关闭的，把 `peers.enabled` 设为 `true` 并重启服务；peers 启用的，会话上报了地址或者上报了别的地址，或者判为失效的地址出现在列出的专用话题里 |

服务没有登记到 Broker 时不发唤醒，会话从 `ineffective` 回到 `peers` 不需要 `woken`；发送返回 `ErrNotRegistered` 而判为唤醒失效的，要等登记成功之后发出的下一条唤醒，会话带着它的编号查询之后才恢复；会话这时有查询之后新增的通知的，这一条由登记成功时补发的信号带来，没有的，由下一条发给它的通知带来。

### 已经结束的异常

`anomaly` 通知的 `closed_anomalies` 在读取时算出：`anomalies` 里此刻已经不在清单上开着的编号，包括自行消失的和已经说明原因的（REQ-notice-048）。查询在读通知的同一个事务里调用 `AnomalyStates.Closed`，清单里查不到的编号不列入；还没有经 `SetAnomalyStates` 设置实现时不调用，`closed_anomalies` 省略。已保存的正文和 `data` 不变；同一时刻读取的接收者得到相同的结果，先后读取的可能不同，因为其间可能有异常消失或者说明了原因。

### 保留

通知从保存的时刻起保留一段时间，由 [host](design-host.md) 的配置 `notify.retention` 给出。每小时删除一次过期的通知和名单。编号不复用，删除不影响递增。`notify_reads` 不随之删除。带着过期编号来的会话，得到还保留着的全部通知，更早的已经不能取得，由它查询账和异常得知现状。

## 错误与失败语义

| 情况 | 结果 |
|---|---|
| 服务停着 | 调用立即连接失败。恢复之后会话照常查询，按编号补齐，不用重新登记名字（REQ-operations-016） |
| 服务停着期间的外部变化 | `external` 和 `ledger` 恢复后追加变化，照常产生通知（REQ-operations-017） |
| 处理变化时出错，包括 panic | 重试同一条，后面的等着；从第一次失败起超过 10 分钟仍不成功的搁置，后面的接着处理。已保存的通知照常能查到 |
| 搁置的变化重试仍失败 | 留在搁置表里，次数加一，下一小时再试 |
| 搁置超过 7 天仍然失败 | 移出搁置表，写一条错误日志，不产生通知 |
| train 关闭时有来源是 `train` 的搁置的变化 | 不重试，留在搁置表里，`notification-shelved` 照常反映；首次失败满 7 天的丢弃；train 重新启用之后照常重试 |
| train 的处理位置不为 0，而它的下一条已经清理 | 从保留的最早一条继续，记录警告 |
| 变化指向的条目没有 owner 或 assignee | 只发给其余的接收者，都没有的不产生通知 |
| 合并段找不到登记了上车的单元 | 只发给提交它的会话；也没有提交它的会话的，不产生通知 |
| `peers` 关闭 | peers 通道不生效，`wake` 为 `false`；通知照常产生和查询。全部会话的唤醒状态都是 `none`，保存过地址的也一样 |
| `peers` 启用，而本机没有 Broker、连不上、版本对不上 | peers 通道不生效，`wake` 为 `false`；通知照常产生和查询（REQ-notice-047）。会话保存了有效地址而服务没有登记的，唤醒状态是 `ineffective` |
| `Send` 返回 `ErrNotFound` 或 `ErrNotVisible` | 写日志，不重试；地址判为失效，不再经 peers 唤醒这个会话，唤醒状态是 `none`。会话下一次查询时按[地址失效和恢复](#地址失效和恢复)第 8 条核对：保存的地址已经换成另一个的恢复；地址没换，服务已经登记到 Broker、这一分钟里还没有列过专用话题的当场列出，地址在里面的恢复。其余的失效状态不变：服务已经登记到 Broker 的，应答带 `report_peers_address: true`，会话重新上报并加入之后，上报的是另一个地址的在下一次查询时恢复，地址没换的等此后第一次列出专用话题看到它时恢复，查询触发的列出每分钟最多一次；服务没有登记的，应答不带 `report_peers_address`，登记成功之后由第 4 条重新判断 |
| `Send` 返回 `ErrInboxUnwritable` 或其他错误，包括 `ErrNotRegistered` | 写日志，不重试，由轮询补上；地址不判失效，peers 唤醒立即判为失效，`wake` 为 `false`，唤醒状态是 `ineffective`；收到相符的 `woken` 才恢复 |
| 服务登记成功之后列出专用话题，保存的地址不在列表里 | 地址判为失效，此后与 `Send` 返回 `ErrNotFound` 时相同 |
| 唤醒发送成功之后 5 分钟没有相符的 `woken` 查询 | `wake` 变为 `false`，唤醒状态是 `ineffective`，之后照常发唤醒；收到相符的 `woken` 才恢复 |

`notify.events` 只改变本会话的查询时间和内存里的唤醒确认，可以随意重复调用：带同一个 `after` 再来，得到同样的通知。

## 并发与事务边界

- 处理变化的执行者只有一个。保存通知、保存名单、推进 issue 的位置和前移处理位置在同一个事务里；搁置一条变化和前移处理位置在同一个事务里。
- `Publish` 使用调用方的事务，与异常标为已通知一起提交或一起撤销；提交之后由调用方调用 `Published`。SQLite 同时只有一个写事务，所以两次保存不会取到同一个编号。
- 每次查询用一个短的写事务：识别调用者、读通知、读异常的状态和更新 `queried_at` 在一起。
- 发信号的执行者只有一个，读已经提交的通知，不在任何写事务里发出信号或者调用 peers。
- Migrate 阶段补建每个 issue 的评论位置用一个写事务：读待补的记号、经 `external.CommentedIssues` 读 issue、建行和删去记号在一起，中途失败的整个撤销，下一次启动重来。
- Migrate 阶段写 `train` 的初始处理位置用一个写事务：`notify_positions` 里没有 `train` 一行时，读 `SourceBounds` 给出的最新编号并写入；已有这一行的不动。
- 唤醒状态、失效状态和出现过的记录在内存里，由各自的锁保护；查询读它们算出 `wake` 和 `report_peers_address`，不等待发送。查询只在会话的地址判为失效、保存的地址与判为失效的相同、服务已经登记到 Broker、而且这一分钟还没有列过时，在写事务提交之后等一次列出专用话题，用查询请求的 context 调用 `Members`；列出出错的，失效状态不变。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 处理账的变化和外部变化，得出名单 | 已实现 | `internal/notify/processor.go`、`internal/notify/recipients` |
| 编号和保存 | 已实现 | `internal/notify/publish.go` |
| 保留期 | 已实现 | `internal/notify/retention.go` |
| 升级的迁移：重建 `notify_positions`，`notify_reads`、`notify_shelved` 和 `notify_issue_marks`，Migrate 阶段补建每个 issue 的评论位置 | 已实现 | `internal/notify/migrate.go`、`internal/notify/module.go`、`internal/notify/migrations/sqlite/0002_notify_positions_shelved.sql`、`0003_notify_issue_marks.sql`、`0004_notify_reads.sql` |
| train 事件作为第三个来源和 train 通知 | 已实现 | `internal/notify/processor.go`、`internal/notify/handle_train.go`、`internal/notify/train_source.go`、`internal/notify/recipients/train.go`、`internal/notify/recipients/train_text.go` |
| 按处理次序判断评论的条目是否已经登记，`issue-comments-before` | 已实现 | `internal/notify/comments.go`、`internal/notify/handle.go`、`internal/notify/migrate.go`、`internal/notify/recipients`、`internal/notify/publish.go`、`internal/notify/migrations/sqlite/0003_notify_issue_marks.sql` |
| 搁置 | 已实现 | `internal/notify/processor.go`、`internal/notify/shelve.go`、`internal/notify/publish.go` |
| `notify.events` 和最近一次查询的时间 | 已实现 | `internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/readstate.go`、`internal/notify/migrations/sqlite/0004_notify_reads.sql` |
| 提交之后的信号和经 peers 唤醒 | 已实现 | `internal/notify/wake.go`、`internal/notify/wake_send.go`、`internal/notify/wake_state.go`、`internal/notify/wake_address.go`、`internal/notify/wake_registration.go`、`internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/readstate.go` |
| `closed_anomalies` | 已实现 | `internal/notify/anomaly.go`、`internal/notify/service.go`、`internal/notify/page.go`、`internal/reconcile/closed.go`、`internal/host/latebind.go` |
| `ReadStates` 的最近一次查询时间和 `Shelved` | 已实现 | `internal/notify/readstate.go`、`internal/notify/shelve.go`、`internal/notify/readstate_test.go`、`internal/notify/shelve_test.go` |
| `ReadStates` 的唤醒状态投影 | 未实现 | `internal/notify/readstate.go` 的 `wakeOf` 仍是 `WakeNone` 占位，待 N2 |

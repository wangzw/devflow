# notify 模块

`notify` 位于 `internal/notify`，在 `ledger`、`train` 和 [peers](design-peers.md)（[REF-peers](../../references.md)）之上、`reconcile` 之下。它按次序处理账的变化、外部变化和合并列车的事件，查表得出每个事件发给谁，把[通知](../../glossary.md)和名单保存下来，以 speed（[REF-speed](../../references.md)）变更日志流上的位置作[通知编号](../../glossary.md)；会话用 `notify.events` 来取，服务为每个会话保存[已读位置](../../glossary.md)和[交出位置](../../glossary.md)。通知产生之后，notify 经 MCP 事件订阅 `notify.event` 把它推送给打开了订阅的会话（[ADR-mcp-push-events](../../adr/adr-mcp-push-events.md)），经 peers 消息[唤醒](../../glossary.md)订阅没有写出这条通知的会话（[ADR-peers-wake](../../adr/adr-peers-wake.md)）。它不推导依赖是否满足，不发现异常，也不规定会话多久来查、收到之后做什么。可以把它看成一个分信的人：来一件事，查一次名册，编号入柜，收信的人定时来取，取信时说清读到了哪一封；订了送信的，有信时送一份抄件过去；抄件没送出的，留了门铃的再按一下门铃。

先读核心概念、职责和[事件与接收者](#事件与接收者)，再读核心算法与流程开头的走查，然后读[编号](#编号)、[查询](#查询)、[订阅](#订阅)和[唤醒](#唤醒)。其余各节供实现和查证时使用。

## 核心概念

产生和取得是分开的两半，中间只隔着数据库里的通知表和变更日志流。

产生的一半只有一个执行者。它从 `ledger`、`external` 和 `train` 取下一条变化，在一个事务里向变更日志流 `notify.notifications` 追加一个日志项、以它的位置为编号保存得到的通知，并前移这个来源的处理位置。没有提交就等于没有处理，重启之后再来一次；提交了就不会再处理，所以通知不丢也不重（REQ-notice-028）。一条变化反复处理失败时，执行者把它[搁置](../../glossary.md)，不让它挡住后面的变化。

取得的一半由会话驱动。会话定时来查，带来[最近一份查询应答的 `last`](../../glossary.md)；服务立即返回编号更大的、发给它的通知，没有就返回空列表（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。服务为每个会话保存[已读位置](../../glossary.md)和[交出位置](../../glossary.md)。会话带来的编号不大于交出位置的才采用，已读位置随之前移；大于交出位置的，服务不知道它对应什么，从已读位置之后返回并标明没有采用（[ADR-notify-numbers-on-changelog](../../adr/adr-notify-numbers-on-changelog.md)）。会话丢了编号，不带编号来查，同样从已读位置之后得到它没有确认的通知。所以会话退出、服务重启和连接断开都只是让会话晚一点来取。

轮询不是[唤醒通道](../../glossary.md)，它始终可用，是不丢通知的保证；唤醒通道只缩短延迟。唤醒通道有两条，按通知分工，不按会话二选一：会话有[有效的订阅](../../glossary.md)的，通知提交之后经订阅推送给它；订阅没有写出的通知，peers 启用且会话有有效地址的，服务发一条 peers 消息让它来查。两条都没有的会话只靠自己定时来查。推送和唤醒消息都不确认通知，不改变已读位置和交出位置，确认只经查询；推送的事件和唤醒消息里的编号都不作查询带的编号。

## 职责

- 处理账的变化、外部变化和合并列车的事件，按[事件与接收者](#事件与接收者)得出名单，保存通知，以变更日志流 `notify.notifications` 上的位置编号；升级时让流接续升级之前发出过的编号（REQ-notice-024、REQ-notice-058、REQ-notice-067）。
- 按处理的次序决定一条评论是单独通知还是计入条目登记时的汇总（REQ-notice-007、REQ-notice-052）。
- 会话的责任移交给另一个会话时，把发给原会话的未读通知作为新通知重发给接收的会话，标明原来的接收者和编号（REQ-notice-076）。
- 把持续处理失败的变化搁置并定时重试，使后面的变化照常产生通知（REQ-notice-049、REQ-notice-050），重试产生的通知标明 `delayed`（REQ-notice-051）；向 `reconcile` 提供搁置的变化。
- 为 `reconcile` 保存异常的通知（REQ-notice-011），读取时标出其中已经不再开着的异常（REQ-notice-048）。
- 提供 `notify.events`，立即返回发给本会话的新通知（REQ-notice-001）；按会话带来的编号和保存的交出位置决定采不采用，保存每个会话的已读位置、交出位置和最近一次查询的时间（REQ-notice-025、REQ-notice-026、REQ-notice-064、REQ-notice-065、REQ-notice-068）。
- 声明 MCP 事件类型 `notify.event` 和它的守卫 `notify.state`，把发给订阅会话的通知推送给它，推送不改变已读位置和交出位置；会话被接替时立即结束被接替的标识上的订阅（REQ-notice-066、REQ-notice-069 至 REQ-notice-072）。
- 通知提交之后、服务启动时、每次登记到 Broker 成功之后，以及会话的订阅结束、被接替或判为失效时，经 peers 给接收的会话发唤醒消息，会话有有效的订阅时不为订阅已经写出的通知发；判断地址、peers 唤醒和订阅的推送是否失效（REQ-notice-041、REQ-notice-043 至 REQ-notice-046、REQ-notice-059 至 REQ-notice-061、REQ-notice-073、REQ-notice-074）。
- 记下每条通知第一次交给每个接收会话的时刻，记录交付时延（REQ-observability-011）。
- 向 `dashboard` 提供每个会话的已读位置、交出位置、[未读](../../glossary.md)条数、最早未读时间、最早[未交出](../../glossary.md)时间、最近一次查询的时间和唤醒状态（`ReadStates`，REQ-dashboard-061、REQ-dashboard-062），以及认不出项目的搁置的变化（`Shelved`）。
- 删除超过保留期的通知，并给变更日志流声明同样的保留期。
- 会话标为[离线](../../glossary.md)时，经 `ledger` 向用户提出它会不会回来、工作要不要移交的问题；会话回来或注销时，把没有答复的问题结掉（REQ-ledger-103、REQ-ledger-104）。

### 非职责

- 判断依赖满足、任务的单元全部结束和条目结束，由 [ledger](design-ledger.md) 负责。
- 读取评论和 CI，由 [external](design-external.md) 负责。
- 检查、作废和落地合并段，判断目标分支的状态，由 [train](design-train.md) 负责。train 只提供事件，发给谁由 notify 决定。
- 发现异常，规定异常发给谁，以及有搁置的变化时提出的异常，由 [reconcile](design-reconcile.md) 负责。
- 传递会话之间的消息，由会话自己发送。派发、送审、退回和批准因此不产生通知（REQ-notice-013）。
- 向 Broker 登记、持有[专用话题](../../glossary.md)、列出话题里的 agent 和发送消息，由 [peers](design-peers.md) 负责。发给服务的 peers 消息一律不接收（REQ-notice-056），notify 只发不收。
- 保存会话上报的 peers 地址，由 [session](design-session.md) 负责。
- 判断会话处理完了哪些通知，由会话负责：服务只按会话带来的编号前移已读位置，不从查询、推送或唤醒推断。
- 会话什么时候查询、空闲时多久查询一次、带哪个编号、打不打开订阅、收到通知、推送的事件和唤醒消息之后做什么，见 [skill](design-skill.md)。
- 判断会话[在线](../../glossary.md)，由 [session](design-session.md) 负责。
- 认出被接替的标识、关闭它的接替通道、守卫重放不记账，由 [session](design-session.md) 负责。
- 分配和清理变更日志的位置，由 speed 的 `changelog.db` 模块负责；订阅的传输、心跳、游标、截断和守卫的定期核对，由 speed 的 MCP 模块负责。
- 展示未读条数、最近一次查询的时间和唤醒状态，决定会话是否需要关注，由 [dashboard](design-dashboard.md) 负责。
- 交付时延指标的目录、分桶和输出，由 [observe](design-observe.md) 和 `metrics` 负责。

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
    WakeSubscription Wake = "subscription"
    WakePeers        Wake = "peers"
    WakeIneffective  Wake = "ineffective"
    WakeNone         Wake = "none"
)

type ReadState struct {
    Session           session.SessionID
    Acked             int64      // 已读位置，没有 notify_reads 记录的为 0
    Offered           int64      // 交出位置，没有 notify_reads 记录的为 0
    Unread            int        // 未读条数
    OldestUnreadAt    *time.Time // 最早未读时间，没有未读时为空
    OldestUnofferedAt *time.Time // 最早未交出时间，没有未交出时为空
    LastQueriedAt     *time.Time // 从没有查询过时为空
    Wake              Wake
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
    SetAnomalyStates(a AnomalyStates)
    HandOver(tx *gorm.DB, from, to, by session.Session, at time.Time) (session.HandoverResult, error)
    ReadStates(tx *gorm.DB) ([]ReadState, error)
    Shelved(tx *gorm.DB) ([]ShelvedChange, error)
}
```

| 方法 | 语义 |
|---|---|
| `Publish` | 在调用方的事务里向流 `notify.notifications` 追加一个日志项，以它的位置为编号保存一条通知和名单，返回编号，见[编号](#编号)。名单先把已经[注销](../../glossary.md)的会话经 `session.CurrentOf` 换成最终接手的会话，没有接手的去掉，再去掉重复的和空缺的；剩下为空时不追加、不保存，返回 0（REQ-notice-012、REQ-notice-018、REQ-notice-075）。`CurrentOf` 出错时返回错误，什么都不保存。调用方的事务须是 `internal/dbtx` 的写事务。事务提交之后，接收者查询就能得到；[提交之后的信号](#提交之后的信号)由 notify 从变更日志得知，调用方不另行通知 |
| `SetAnomalyStates` | 设置 `AnomalyStates` 的实现。speed 先构造 notify、后构造 `reconcile`，所以 [host](design-host.md) 在 speed 的 Init 阶段调用它一次，这时两个模块的实例都已构造、都还没有启动；启动之后不再调用。没有设置时，通知对象省略 `closed_anomalies` |
| `HandOver` | 实现 `session` 的 `HandoverStep`：在 `session` 的写事务里，把发给 `from`、编号大于它的已读位置的通知重发给 `to`，规则见[移交时重发未读通知](#移交时重发未读通知)；`to` 的编号为零时只数未读，什么都不写。不自行提交 |
| `AnomalyStates.Closed` | 给出 `ids` 里已经说明原因或已经消失的异常编号，查不到的编号不返回，见[已经结束的异常](#已经结束的异常)。实现在 [reconcile](design-reconcile.md) |
| `ReadStates` | 每条会话记录一行：已读位置（`acked`）、交出位置（`offered`）、未读条数、最早未读时间、最早未交出时间、最近一次调用 `notify.events` 的时间（`queried_at`）和唤醒状态。会话记录由 [session](design-session.md) 的 `All` 列出，没有 `notify_reads` 记录的会话 `Acked`、`Offered` 为 0，`LastQueriedAt` 为空。会话记录、`Wake` 以外的各项和保存的地址在调用方的事务里读出，算法见[未读和未交出](#未读和未交出)；`Wake` 由保存的地址和内存里的状态得出，取值见[唤醒状态](#唤醒状态) |
| `Shelved` | 搁置表里的全部变化，含来源、序号、项目、失败次数、最近一次的错误、首次和最近一次失败的时间，认不出项目的 `Project` 为 0。`reconcile` 用它按项目提出异常，`dashboard` 用它显示 `Project` 为 0 的变化 |

### notify.events

`GET /api/v1/notify/events`，查一次就返回，不等待新的通知。它不要求会话在某个项目里，返回发给本会话的全部项目的通知。它是唯一的轮询接口。

| 参数 | 含义 |
|---|---|
| `after` | 可选，通知编号，写[最近一份查询应答的 `last`](../../glossary.md)。不大于本会话的交出位置的采用：返回编号大于它的通知，已读位置取它与 `after` 中较大的（REQ-notice-025）。大于交出位置的不采用：从已读位置之后返回，应答带 `reset`（REQ-notice-064）。不写的，从已读位置之后返回（REQ-notice-026）。规则见[查询](#查询) |
| `woken` | 可选，正整数，只写 peers [唤醒消息](#唤醒消息)里的编号。会话因为收到唤醒消息而来查询时，`after` 照常带最近一份查询应答的 `last`，另带 `woken`。它只与经 peers 发给这个会话的编号核对，用来确认 peers 唤醒送到了，不影响返回哪些通知，不改变已读位置和交出位置（REQ-notice-065），见[唤醒失效](#唤醒失效) |
| `pushed` | 可选，正整数，只写 [`notify.event`](#notifyevent) 推送的事件的通知编号，即载荷的 `number`。会话因为收到推送的事件而来查询时，`after` 照常带最近一份查询应答的 `last`，另带 `pushed`；接连收到几个事件而只查询一次的，写其中最大的。它只与这个会话的[写出记录](../../glossary.md)核对，用来确认订阅的推送到了会话，不影响返回哪些通知，不改变已读位置和交出位置（REQ-notice-066、REQ-notice-074），见[订阅的确认和失效](#订阅的确认和失效)。`woken` 和 `pushed` 互不影响，可以同时带 |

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
| `last` | 本次返回的最大编号，没有通知时省略。带不带 `reset` 都一样：它不大于更新之后的交出位置，下一次查询带它作 `after` 必定采用 |
| `more` | 编号大于 `last`、发给本会话的通知还有时为 `true`，否则省略。带上 `last` 再查询就得到；带 `reset` 时含义相同 |
| `reset` | 带来的 `after` 没有采用时为 `true`，否则省略。为 `true` 时，返回的通知从服务保存的已读位置之后读起，可能只到带来的编号之前，其中可能有会话处理过的；返回空列表而带 `reset` 的，已读位置之后没有发给它的通知，会话手里的编号作废（REQ-notice-064） |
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
| `handed_over` | 这条通知由[移交](#移交时重发未读通知)时的重发产生时是对象，否则省略（REQ-notice-076）：`from` 是原来的接收者的会话名，`number` 是原来那条通知的编号，两个都必有。它说的事原来的接收者可能已经处理过，也可能已经过时 |

没有新通知而 `after` 采用了的，应答是一个空列表加上 `wake`，省去 `last`、`more` 和 `reset`，会话下一次仍带原来的编号。空闲的会话反复查询，大多数应答都是这一种：

```json
{"notifications": [], "wake": false}
```

带来的 `after` 没有采用、已读位置之后又没有发给它的通知的，应答是空列表加上 `reset`，会话丢掉手里的编号，之后不带 `after` 查询，直到某份应答给出 `last`：

```json
{"notifications": [], "reset": true, "wake": true}
```

错误码用到 `no-session-key`、`not-registered`、`taken-over` 和 `invalid-argument`，含义见[错误模型](../architecture.md#错误模型)；应答列表取自 `apperr.Responses()`，`taken-over` 答 410。`after` 为负数或不是整数、`woken` 或 `pushed` 不是正整数时返回 `invalid-argument`。`woken` 与服务 5 分钟内经 peers 发给这个会话的编号都不相符的，`pushed` 与这个会话的写出记录里的编号都不相符的，不报错，忽略。

### 唤醒消息

经 peers 发给会话的消息只有两种，都不带通知的内容：

| 消息 | 文本 | 会话收到之后 |
|---|---|---|
| 唤醒 | `New notifications up to <N>. Call notify.events with woken=<N>.`，`<N>` 是这次唤醒所含通知里最大的编号 | 调用一次 `notify.events`，`after` 照常带最近一份查询应答的 `last`，另带 `woken=<N>`。`<N>` 只写进 `woken`，不当作 `after`，也不写进 `pushed` |
| 重新上报地址 | `Report your peers address again.` | 重新读自己的[唯一地址](../../glossary.md)，调用 `session.rename`，`to` 写自己现在的名字，不写 `from`，带上 `peers_address`；应答有 `peers_topic` 的再加入一次。得到 `taken-over` 的停下 |

伪造唤醒的后果只是一次空查询。伪造重新上报的消息，后果是多上报一次地址；发给已经被接替的旧进程时，后果是它得到 `taken-over` 而停下，它本来就该停。重新上报不用 `session.register`：它能建立和接回会话，一个已经被接替、还在运行的旧进程会借它把会话抢回去；不写 `from` 的 `session.rename` 对被接替的标识返回 `taken-over`，见 [session](design-session.md)。返回 `not-registered` 的按启动时的办法重新登记。会话收到之后怎样做见 [skill](design-skill.md)。

`notify.event` 推送的事件不是唤醒消息：会话因推送的事件而来查询时，把事件的通知编号写进 `pushed`，不写进 `woken`。

### notify.event

notify 在自己描述符的 `Resources` 里声明一个 MCP 事件类型（speed 的 `events.Type`），把通知推送给打开了订阅的会话（[ADR-mcp-push-events](../../adr/adr-mcp-push-events.md)）：

| 字段 | 取值 |
|---|---|
| `Name` | `notify.event` |
| `Servers` | `devflow`，即 `internal/host/http.go` 的 `mcpServerName` |
| `Description` | 英文，写明：事件是发给订阅会话的通知，与 `notify.events` 返回的通知对象相同；推送不确认，确认只经 `notify.events` 的 `after`；载荷超过 16 KiB 时裁剪并标 `details_omitted` |
| `Arguments` | `{"type": "object", "properties": {}, "additionalProperties": false}` |
| `Payload` | 通知对象的 JSON Schema：`notify.events` 的通知对象（含可省略的 `handed_over`），另加可省略的布尔字段 `details_omitted`。由 Go 类型经 speed 的 `eventsgen.Schema` 生成，提交为 JSON 文件，生成测试守住两者一致 |
| `Guard` | [`notify.state`](#notifystate) |

notify 把 speed 的 `events.Registry` 列为可选依赖，在 Init 里取到就登记 `notify.event` 的来源，取不到就跳过，这时没有订阅推送。

订阅的契约：

- 订阅者由请求头 `Devflow-Session` 认定，与工具调用相同。订阅只推送名单里有订阅会话的通知（REQ-notice-069），每条通知一个事件。
- 事件的载荷是同一条通知经 `notify.events` 的渲染得出的通知对象：名单换成当前的名字，`closed_anomalies` 在推送时算出。载荷编码之后最长 16384 字节，超过的按[载荷裁剪](#载荷裁剪)裁剪，带 `details_omitted: true`，完整内容用 `notify.events` 读（REQ-notice-072）。`details_omitted` 只在裁剪过时出现。
- 事件的 ID 是通知编号的十进制串、一个 `-`、通知 `created_at` 的 UTC Unix 纳秒数的十进制串，例如 `61-1797400930123456789`。同一条通知每次推送 ID 相同；数据库从备份恢复或从空库重建之后复用编号的新通知，保存时刻不同，ID 也不同（REQ-notice-070）。
- 事件的游标是通知编号。事件的时刻是日志项追加的时刻，不是 `created_at`，两者在同一个事务里取。
- 不带游标打开的，只推之后提交的通知；带游标的从游标之后推，截断和 `maxAge` 照 speed 的约定，见[打开、截断和 maxAge](#打开截断和-maxage)。
- 推送不确认通知，不改变已读位置、交出位置和 `queried_at`（REQ-notice-066）。
- 被接替的标识打不开订阅；会话被接替时，被接替的标识上的订阅立即以 `terminated` 结束，错误码 -32024，`error.data.reason` 为 `urn:devflow:taken-over`（REQ-notice-071），见[接替](#接替)。

### notify.state

`notify.event` 的守卫。speed 在订阅打开时和订阅期间定期重放它，按答复决定准许、继续或结束订阅。

| 项 | 取值 |
|---|---|
| 路由 | `GET /api/v1/notify/state`，operationId `notify.state`，没有参数，`Public` |
| OpenAPI 片段 | 写进 notify 的 `http.Spec` 片段，与路由一起提交。speed 在 MCP 模块的 Init 里按 operationId 只在各模块 `http.Spec` 的文档里找守卫，找不到时 Init 失败，服务启动中止。片段里的守卫是 `GET`，成功答 `application/json`，没有必需参数 |
| 导出 | 片段里这个操作不带 MCP 导出扩展，不导出为 MCP 工具；会话要知道的已在 `notify.events` 里 |
| 成功 | 200，`application/json`，`{"session": "<当前会话名>"}` |
| 失败 | 应答列表取自 `apperr.Responses()`，含 410 |
| 处理 | 在一个只读事务里调用 session 的 `Require`，成功即答 200。不写任何表，不改已读位置、交出位置、`queried_at` 和 `delivered_at`，不发信号 |

speed 对守卫答复的换算：

| 情形 | 答复 | 打开时 | 订阅期间 |
|---|---|---|---|
| 标识是当前标识 | 200 | 准许 | 继续 |
| 没有标识，或标识没有登记 | 401 `no-session-key`、`not-registered` | 拒绝，-32024 | 只写最终结果，不写 `terminated` |
| 标识被接替 | 410 `taken-over` | 拒绝，-32024，`error.data.reason` 为 `urn:devflow:taken-over` | `terminated` -32024，同样的 `reason`，再写最终结果 |
| 数据库出错 | 500 `internal` | 拒绝，-32603 | 记一行 Warn，订阅继续，下一次照常核对 |

守卫重放经过会话中间件时不写调用日志、不记调用时间，见 [session](design-session.md)。

稳定性：以上签名、工具的参数和返回、事件的取值、两种消息的文本、`notify.event` 的名字、载荷的结构、事件 ID 的构成和 `notify.state` 的路由与答复是契约。正文是给会话读的文字，其他程序不得解析。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 账的变化（`Changes`、`Subscribe`），条目和它的 owner、assignee，待定事项，提交属于哪个单元（`UnitOf`），项目全部条目的 owner（`Owners`），合并段属于哪些单元（`UnitsOfSegment`），项目里未结束单元的 assignee（`OpenUnitAssignees`）；离线会话的提问另读没结束的条目（`List`）、开着的等待记录（`Waits`）和会话最近一次记账的时刻（`LastRecorded`），提问和结掉用 `RaiseSessionQuestion`、`ResolveSessionQuestion` | 除这两个写入方法外只读，不从事件重新推导；两个写入方法在 notify 自己的写事务里调用 |
| [session](design-session.md) | 识别调用者（`Require`，查询、守卫和订阅的打开都用），把会话编号换成名字，列出全部会话记录（`All`，`ReadStates`、Migrate 阶段和离线会话的提问用，提问读其中的离线标记、最近一次调用、注销和移交），读一个会话的 peers 地址（`PeersAddress`），列出全部会话的地址（`PeersAddresses`），取得请求上下文里的标识的接替通道（`Displaced`，订阅用） | 通知里只存编号；除 `Displaced` 之外只读，在调用方的事务里调用；`Displaced` 在内存里，不在事务里调用 |
| [external](design-external.md) | 外部变化（`Changes`、`Subscribe`），项目和它的当前全名（交付时延样本的 `project` 标签），一个 issue 上处理位置在上下界之间、不在搁置表里的评论的条数和最近一条的时间（`IssueComments`），评论变化的序号不大于给定位置的评论所在的全部 issue（`CommentedIssues`，只在 Migrate 阶段补建每个 issue 的评论位置时用） | 只在事务里读，不触发观察 |
| [train](design-train.md) | 合并列车的事件（按 `train_events` 的编号顺序，带所属项目和引起事件的会话；合并段的事件另带这个合并段的分支、末端提交和提交它的会话）、仍保留的最早编号和最新编号，以及事件写入之后的信号，即 `ManagerService` 的 `SourceEvents`、`SourceBounds` 和 `Subscribe`，约定见 [train](design-train.md#notify-的事件来源) | 只读；train 关闭时没有这个依赖，也没有这个来源 |
| [peers](design-peers.md) | `Service` 的 `Registered()`、`OnRegistered(f func())`、`Members(ctx)` 和 `Send(ctx, address, text)`，错误 `ErrNotRegistered`、`ErrNotFound`、`ErrNotVisible`、`ErrInboxUnwritable`。登记成功指服务的 agent 已经登记到 Broker 并且已经加入专用话题，两步都完成才算；`OnRegistered` 登记的回调在每次登记成功时调用，包括断开之后重新登记，回调都返回之后 `Registered()` 才读得到真 | `peers.enabled` 为 `false` 时不装配，peers 通道不生效；`Members` 和 `Send` 不在数据库事务里调用；离线会话的提问在事务之外列出专用话题 |
| speed 的 `changelog.db` 模块 | `changelog.Log`：`Append` 追加日志项、`Latest` 读流的最高位置、`Read` 按位置读、`Changed` 得知提交；speed `pkg/changelog/changelog.go` 的 `changelog.Starter`：`StartAfter` 让流从给定位置接续，只在流的 `Latest` 为 0 时设定起点，`Latest` 已等于给定位置的不改变任何东西、返回 nil，其余的流，包括被保留清理删空的流，返回包装 `changelog.ErrStarted` 的错误。两者由 `changelog.db` 排他交付，是同一个实例 | 必需；`Append` 和 `StartAfter` 在 `internal/dbtx` 的写事务里调用，见[数据一致性与事务边界](../architecture.md#数据一致性与事务边界)；notify 不读写 `changelog.db` 的表 |
| speed 的 MCP 事件订阅 | `events.Registry` 登记 `notify.event` 的来源；来源由事件来源适配器 `eventsource.New` 建在流 `notify.notifications` 上，`Options.Open` 为每个订阅返回 speed `pkg/changelog/eventsource/eventsource.go` 的 `eventsource.Subscription`，带 `Match`、`Recheck`、`Written` 和 `Close` | `events.Registry` 可选，取不到时不登记来源，没有订阅推送 |
| `metrics` | `metrics.Recorder`，记交付时延样本 | 可选，取法与 [train](design-train.md) 相同；取不到时用空实现，`delivered_at` 照写 |
| speed 的 HTTP、MCP 和数据库模块 | 提供工具和守卫，保存通知 | 工具的应答是普通的 JSON；推送只经 MCP 事件订阅，传输、心跳、游标、截断和守卫的定期核对由 speed 完成 |

`reconcile` 和 `dashboard` 在 notify 之上，调用它的进程内接口：`reconcile` 用 `Publish` 和 `Shelved`，`dashboard` 用 `ReadStates` 和 `Shelved`。notify 读异常的状态只经它声明的 `AnomalyStates`，实现在 `reconcile` 的 `Closed`，由 [host](design-host.md) 在 Init 阶段经 `SetAnomalyStates` 交给它，所以 notify 不导入 `reconcile`。peers 的 `Service`（`peers.enabled` 为 `false` 时为空）也由 host 装配时交给它。依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。

## UML 图

会话没有订阅、经 peers 唤醒时：

```mermaid
sequenceDiagram
    participant E as engineer-1
    participant W as notify.events
    participant P as 处理变化
    participant L as changelog.db
    participant K as 唤醒
    participant B as peers
    participant D as 数据库
    E->>W: after=60
    W->>D: 同一写事务：识别调用者，60 不大于交出位置 60，采用；查编号大于 60 的通知，更新 queried_at
    D-->>W: 没有
    W-->>E: 立即返回空列表，wake=true
    P->>L: 同一事务：向 notify.notifications 追加，得到位置 61
    P->>D: 同一事务：保存 61 号和名单，前移处理位置
    L-->>K: 提交之后 Changed 的通道关闭
    K->>D: 读编号大于 60 的已提交通知：engineer-1 有 61 号
    K->>D: 只读事务：读 engineer-1 的地址，61 号保存在它的 queried_at 之后
    K->>B: 发给 engineer-1 的地址：New notifications up to 61. Call notify.events with woken=61.
    B-->>E: 唤醒消息
    E->>W: after=60，woken=61
    W->>D: 同一写事务：采用 60，返回 61 号，交出位置取 61，写 61 号的 delivered_at，更新 queried_at
    D-->>W: 61 号
    W-->>E: 返回，last=61，确认唤醒送到
    Note over E: 处理 61 号，下一次带 after=61，已读位置随之前移到 61
```

会话有有效的订阅时：

```mermaid
sequenceDiagram
    participant C as engineer-1
    participant M as speed 的 MCP 事件订阅
    participant S as notify.state
    participant O as notify 的来源
    participant K as 唤醒
    participant W as notify.events
    C->>M: 订阅 notify.event，不带游标，带 Devflow-Session
    M->>S: 守卫重放
    S-->>M: 200
    M->>O: 打开：取接替通道，认定会话，记进计数
    O-->>M: eventsource.Subscription：Match、Recheck、Written、Close
    Note over M: 起点是流的最高位置 61
    C->>W: after=61
    W-->>C: 空列表，wake=true
    Note over K: 62 号提交，engineer-1 有有效的订阅，信号开始 15 秒的合并
    M->>O: Match 62：名单里有 engineer-1，读表，渲染，裁剪
    M-->>C: 事件，ID 为 62 和保存时刻的纳秒数，游标 62
    M->>O: Written：62
    O->>O: 62 记进这个订阅的写出记录，再写 delivered_at，提交之后记 subscription 样本
    Note over K: 合并到期：62 在写出记录里，不发 peers 唤醒
    C->>W: after=61，pushed=62
    W-->>C: 62 号，last=62；pushed 与写出记录相符，订阅仍是有效的订阅
```

查询不等新的通知，保存通知也不等会话的下一次查询；两者都是写事务，SQLite 同时只有一个写事务，所以一次查询和一次保存按先后进行。查询之后才提交的通知由订阅推送或提交之后的信号唤醒会话，或者由下一次查询取得。识别调用者、查通知、更新已读位置、交出位置和查询时间、写 `delivered_at` 在同一个事务里，所以已被接替的会话取不到发给这个名字的通知。推送和唤醒消息都只让会话来查，不改变已读位置和交出位置；会话带的 `after` 始终是最近一份查询应答的 `last`，推送和唤醒里的编号分别写进 `pushed` 和 `woken`。发信号的执行者和订阅的适配器各自经 `Changed` 得知提交；合并的 15 秒让订阅先写出，写出了的通知不再经 peers 唤醒。

notify 按会话和它当时的标识记着订阅的状态：

```mermaid
stateDiagram-v2
    [*] --> 没有计数的订阅
    没有计数的订阅 --> 有效的订阅: 打开成功，记进计数
    有效的订阅 --> 有效的订阅: 一个计数的订阅 Close，还有别的计数的订阅
    有效的订阅 --> 判为失效: 任何一次未确认的写出满 5 分钟，其间没有相符的 pushed
    判为失效 --> 有效的订阅: 查询带回写出记录里的编号作 pushed
    判为失效 --> 判为失效: 断开重连，其间计数的订阅没有全部结束
    有效的订阅 --> 没有计数的订阅: 计数的订阅全部 Close，或标识被接替
    判为失效 --> 没有计数的订阅: 计数的订阅全部 Close，或标识被接替
```

每个订阅有自己的写出记录，随这个订阅的 `Close` 丢掉；会话的写出记录是它计数的订阅各自记录的并集。判为失效的计时不另存，取自会话的写出记录里未确认的写出，每一次各自计 5 分钟，期间又写出新的通知不重新计时，写出它的订阅结束之后这次写出不再计时，见[订阅的确认和失效](#订阅的确认和失效)。一个计数的订阅 `Close`、标识被接替和判为失效，都在发生的那一刻补发一次信号，不论会话是否离开有效的订阅，见[订阅结束、接替和失效时的补发](#订阅结束接替和失效时的补发)。判为失效的订阅不关闭，事件照常写出，只是不再免发 peers 唤醒。失效状态在同一个标识下计数的订阅全部 `Close` 时清除，在标识被接替时作废，所以会话再打开的订阅和接替它的进程打开的订阅都从有效的订阅开始；断开重连而计数的订阅没有全部结束的，已经判为失效的状态保留。状态只在内存里，服务重启之后从没有计数的订阅开始。

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `notifications` | 一条通知 | `number`（流 `notify.notifications` 上的位置）、`project_id`、`item_id`、`event`、`at`、`text`、`data`、`created_at` |
| `notification_recipients` | 一条通知的一个接收者 | `number`、`session_id`、`delivered_at` |
| `notify_positions` | 一个来源处理到哪里 | `stream`（`ledger`、`external` 或 `train`）、`seq` |
| `notify_reads` | 一个会话的已读位置、交出位置和最近一次查询的时间 | `session_id`、`acked`、`offered`、`queried_at` |
| `notify_shelved` | 一条搁置的变化 | `stream`、`seq`、`project_id`、`attempts`、`last_error`、`first_failed_at`、`last_failed_at` |
| `notify_issue_marks` | 一个 issue 上的评论已经算到哪里 | `project_id`、`issue`、`seq`，`seq` 是 `external` 的处理位置 |

`at` 是事情发生的时刻，对外显示；`created_at` 是保存的时刻，用来计算保留期，并与会话的 `queried_at` 比较。两者可能相差很久，例如停机期间的评论，按 `at` 计算会在会话读到之前就过期。

`data` 保存产生通知时项目的名字，条目的种类、标题、issue 和状态，异常的编号，来自 train 的通知的 `target`、`event_id` 和 `segment_id`，搁置之后重试产生的通知的 `delayed`，以及移交时重发的通知的 `handed_over`（原来的接收者的会话编号和原来的通知编号）。仓库改名之后，已保存的通知仍写原来的名字。正文和 `data` 保存之后不再改变，所以先后来取的接收者看到的内容相同（REQ-notice-022）；`closed_anomalies` 在读取时算出，不写回 `data`。会话名是例外：名单存编号，返回时换成当前的名字，与 Claude Code 里的会话名一致（REQ-session-002、REQ-session-009）。正文里因此不写会话名。

流 `notify.notifications` 的每个日志项对应一条通知，位置就是通知编号，内容只有：

| 字段 | 取值 |
|---|---|
| `Kind` | 通知的 `event`，例如 `unit-landed` |
| `Key` | 空 |
| `Tenant` | 空，devflow 没有租户 |
| `Data` | `{"recipients": [<会话内部编号>, ...]}`，编号升序 |

`Data` 只放接收者的内部编号，供订阅不读表就跳过不相干的日志项。正文和其余内容只在 `notifications` 和 `notification_recipients` 里，查询、未读、渲染和订阅都读这两张表；流的表属于 `changelog.db`，notify 不读写。

`notify_reads` 每个会话一行：

| 列 | 含义 |
|---|---|
| `session_id` | 会话内部编号，主键 |
| `acked` | 已读位置：会话确认处理完的最大编号。只增不减，缺省 0 |
| `offered` | 交出位置：`notify.events` 的应答交给这个会话的最大编号。只增不减，缺省 0；服务运行期间只有 `notify.events` 的应答改变它，升级时由 Migrate 阶段设定初值 |
| `queried_at` | 最近一次以这个会话的身份调用 `notify.events` 的时间。可空，空表示从没查询过 |

`acked` 不大于 `offered`。推送、唤醒消息和守卫都不改这一行。`queried_at` 在应答没有 `more` 时取这次查询的时刻；应答带 `more` 时只取到返回的最后一条通知的 `created_at`，没有返回的通知不因为这次查询而算作已经取走。新的值早于已经保存的值时不变。行按会话的内部编号存放，改名和接替之后仍是同一行，不随通知的保留期删除，也不随通知级联删除。会话第一次调用 `notify.events` 时建立它的行；没有行的会话 `acked` 和 `offered` 为 0，按从没查询过处理。`session_id` 为 0 的行是升级的记号，不对应会话，见下文的迁移。

`notification_recipients.delivered_at` 是这条通知第一次交给这个接收会话的时刻，可空，写入之后不再改变，用法见[交付时延](#交付时延)。它不参与确认，也不参与唤醒的判断。

查询之后新增的通知，指发给这个会话、保存时刻 `created_at` 不早于它的 `queried_at` 的通知；从没查询过的会话，发给它的通知都算。和 `queried_at` 同一时刻保存的通知按新增算，多发一次唤醒的代价只是一次空查询。notify 用它决定每一次唤醒发不发，以及启动、登记成功和订阅结束、接替、失效时给谁补发信号，见[唤醒](#唤醒)。它只看时间，与已读位置和交出位置无关。

`notify_issue_marks` 为每个 issue 记一个 `external` 处理位置，表示这个 issue 上的评论已经算到哪里，用法见[评论和条目的登记](#评论和条目的登记)。

notify 用嵌入的迁移文件改变已有的库，已经发布的 `0001_notifications.sql` 不修改：

- 新增的迁移重建 `notify_positions`：按原来的结构建一张 `stream` 的取值多出 `train` 的新表，把原有的 `ledger` 和 `external` 两行原样搬进去，删去旧表，再把新表改成原来的名字。SQLite 改不了已有的 `CHECK` 约束，所以只能重建。升级之后处理 train 的事件，写入 `stream` 为 `train` 的位置。
- `notify_reads` 由已有的迁移建立，列是 `session_id` 和可空的 `queried_at`。在这个迁移之后新增的一个迁移做三件事：`notify_reads` 加列 `acked` 和 `offered`，都是 `INTEGER NOT NULL DEFAULT 0`，`queried_at` 不变；写入一行升级的记号：`session_id` 为 0，`acked` 为 0，`offered` 为 M，`queried_at` 为空，M 是 `sqlite_sequence` 里 `notifications` 的值，即本库发出过的最大编号，没有这一行时为 0；`notification_recipients` 加可空列 `delivered_at`，已有的行写成所属通知的 `created_at`：升级之前的通知按已经交付处理，不产生时延样本。
- 建立 `notify_shelved` 和 `notify_issue_marks`。建立 `notify_issue_marks` 的迁移另外写入一行待补的记号：`project_id` 为 0、`issue` 为 0，`seq` 取这一刻 `notify_positions` 里 `external` 的位置，没有的为 0。项目编号 0 不对应任何项目，这一行只表示“升级之前的评论还没有建位置”。

迁移文件不读 `external` 的表，所以每个 issue 的位置由 notify 在 speed 的 Migrate 阶段补上。全部模块声明的迁移文件由 speed 的数据库模块在它自己的 Migrate 里执行；notify 依赖数据库模块和 `external`，它的 Migrate 在两者之后调用，这时 `external` 的迁移也已经执行完。notify 的 Migrate 每次启动都看一次待补的记号，有记号的，在一个写事务里：

1. 用 `external.CommentedIssues` 读出 `external_issue_comments` 里 `issue-comment` 变化的序号不大于记号的 `seq` 的评论所在的 issue，即升级之前追加过评论变化的每一个 issue，不论当时有没有条目带着它。
2. 为每个这样的 issue 建一行，`seq` 取记号的 `seq`；已经有行的不动。
3. 删去记号。

离线执行 `devflow migrate` 只执行迁移文件，不调用模块的 Migrate，记号留到下一次启动服务时补。所以升级之后第一次处理到“条目带上了这个 issue”这件事之前，位置都已经建好，升级之前处理过的评论都不进汇总（REQ-notice-052）：其中处理时条目已经带着 issue 的，升级之前单独通知过；条目还没有带上 issue 的，升级之前没有通知，升级之后也不计入汇总，这一点接受。之后 issue 从条目上去掉再写回，或者换到别的条目，这些评论同样不进汇总。

notify 的 Migrate 每次启动还做下面的步骤，都在 session 和 `changelog.db` 的 Migrate 之后，步骤之间互不依赖，各自可以重做：

1. 有升级的记号的，在一个写事务里：对 session 的 `All` 列出的每个会话，没有行的建立一行，`acked` 为 0，`offered` 取记号的 `offered`，`queried_at` 为空；有行的，`offered` 取它与记号的 `offered` 中较大的，`acked` 和 `queried_at` 不变；删去记号。中途失败的整个撤销，下一次启动重来。迁移文件不读 session 的表，所以已有会话的行由这一步补上。
2. 按[接续](#接续)让流接续升级之前的编号。

离线执行 `devflow migrate` 不调用模块的 Migrate，这些步骤同样留到下一次启动服务时做，其间服务不运行，不产生通知。

第 1 步之后每个已有会话的 `offered` 都是 M、`acked` 都是 0（[ADR-notify-polling](../../adr/adr-notify-polling.md)）：加列时两列都是 0，`offered` 由第 1 步定为记号的值 M。会话在升级之前拿到的编号都不大于 M，升级之后照常采用，升级之前没有查询过的会话也一样（REQ-notice-068）；不带 `after` 的查询返回保留期内的全部。新建的行 `queried_at` 为空，按从没查询过处理，规则照常。

升级之后，一个会话第一次带采用的 `after` 查询之前，它的未读是保留期内发给它的全部，Dashboard 显示这个数；运行着的会话下一次轮询就消除，没在运行的会话一直显示，直到它回来查询或者这些通知过了保留期。升级之前的通知编号都不大于 M，不是未交出的，不让会话被标为需要关注。新编号超过 M 之前，任何不大于 M 的编号对每个已有会话都采用，即使没有交给过它，后果同[查询](#查询)里会话拿错编号确认的情形。

下面这些状态只放在内存里，服务重启之后清空：

- 发信号的执行者已经发过信号的最大编号。
- 每个会话的唤醒：上一条发送成功的唤醒的编号和时刻，5 分钟内经 peers 发给它的唤醒编号，合并中、等着到期发送的编号，peers 唤醒是否判为失效。
- 每个会话打开的订阅：每个订阅的标识、接替通道和这个订阅的[写出记录](../../glossary.md)，即它 5 分钟内写出的通知编号、各自记录的时刻和通知的保存时刻，见[打开的订阅的计数](#打开的订阅的计数)。
- 按会话和标识记的订阅失效状态和最近一次确认：订阅的推送是否判为失效，会话在这个标识下最近一次带相符 `pushed` 的查询的时刻。判为失效的计时不另存，由写出记录和最近一次确认得出，见[订阅的确认和失效](#订阅的确认和失效)。
- 每个会话判为失效的地址；在这一次运行里出现在专用话题的列表里的地址。
- 已经发过重新上报请求的地址，最近一次受每分钟限制的列出专用话题的时间，最近一次登记成功之后的那一次列出是否已经做完。
- 正在重试、还没有搁置的那条变化第一次失败的时刻。

## 核心算法与流程

### 走查

产生、查询和 peers 唤醒。初始状态：单元 12 属于任务 9，assignee 是 engineer-1；单元 15 等单元 12 落地才能开工，没有派发，owner 是 architect-a。流 `notify.notifications` 的最高位置是 60，`notify_positions` 是 `ledger: 310`、`external: 200`、`train: 800`。engineer-1 的 `notify_reads` 是 `acked` 60、`offered` 60，architect-a 的是 `acked` 58、`offered` 58，两者此后都查询过。两个会话都没有订阅。peers 启用，服务已经登记到 Broker；engineer-1 上报过有效的 peers 地址，architect-a 没有。

| 步骤 | 发生了什么 | 提交之后的数据库 |
|---|---|---|
| 1 | `external` 看到目标分支移动，追加外部变化 201 | 通知不变 |
| 2 | `notify` 取出 201。`target-moved` 不在对照表里，只前移位置 | `external: 201` |
| 3 | `ledger` 登记单元 12 落地，在同一个事务里追加账的变化 311：`event`，落地；312：`dependency-met`，单元 15 的开工 | 通知不变 |
| 4 | `notify` 处理 311：单元 12 有上级，只有 `unit-landed`，发给 assignee。同一个事务里向流追加，得到位置 61 | 流的最高位置 61；通知 61，名单 engineer-1，`ledger: 311` |
| 5 | 提交之后 `Changed` 的通道关闭，发信号的执行者读出 61 号，engineer-1 得到信号“最大编号 61”。它没有订阅，地址有效，notify 经 peers 发唤醒，文本带 61 | 不变 |
| 6 | engineer-1 还没来查询，处理 312 的事务提交之前服务被杀掉 | 仍是 `ledger: 311`，没有 62 号 |
| 7 | 服务重启。61 号保存在 engineer-1 的 `queried_at` 之后，notify 对它补发信号“最大编号 61”，这时 peers 还没有登记到 Broker，这一次不发。peers 登记成功之后，notify 先列一次专用话题，engineer-1 的地址在列表里；再补发一次，经 peers 唤醒，文本带 61 | 不变 |
| 8 | 处理器从 312 继续：单元 15 没有派发，发给 owner。architect-a 没有唤醒通道，不发唤醒 | 通知 62，名单 architect-a，`ledger: 312` |
| 9 | engineer-1 带 `after=60` 和 `woken=61` 查询。60 不大于交出位置 60，采用；返回 61 号，`last` 是 61，这次唤醒确认送到 | engineer-1：`acked` 60，`offered` 61，`queried_at` 为这一刻；61 号对 engineer-1 的 `delivered_at` 为这一刻，记一个 `poll_after_wake` 样本 |
| 10 | engineer-1 处理完 61 号，下一次轮询带 `after=61`，采用，没有新通知 | engineer-1：`acked` 61 |
| 11 | architect-a 压缩上下文之后记错了编号，带 `after=75` 查询。75 大于交出位置 58，不采用；从已读位置 58 之后返回 62 号，带 `reset: true`，`last` 是 62 | architect-a：`acked` 58，`offered` 62；62 号对 architect-a 的 `delivered_at` 为这一刻，记一个 `poll` 样本 |
| 12 | architect-a 先看现状再处理 62 号，下一次带 `after=62`，采用 | architect-a：`acked` 62 |

一件事引起两个事件，得到两个编号和各自的名单（REQ-notice-023）。architect-a 在通知产生之后很久才来查询，也没有丢（REQ-notice-027）。第 6 步之前 engineer-1 收到过一次唤醒但还没有查询，61 号仍是查询之后新增的通知，所以重启之后再唤醒一次（REQ-notice-059）。第 9 步的 `woken` 不改变已读位置（REQ-notice-065）；`last` 只前移交出位置，已读位置要等会话下一次带上它才前移，其间 61 号对 engineer-1 是未读而不是未交出。第 11 步带来的编号大于交出位置，服务不采用，从已读位置之后返回，没有跳过 62 号（REQ-notice-064）。

订阅、推送和接替。初始状态接着上表：流的最高位置 62，engineer-1 的 `acked` 和 `offered` 都是 61，地址有效；engineer-1 的客户端提供订阅 MCP 事件的手段。

| 步骤 | 发生了什么 | 提交之后的数据库和内存 |
|---|---|---|
| 1 | engineer-1 不带游标打开 `notify.event` 的订阅。守卫 `notify.state` 答 200；打开时取得标识的接替通道，认定会话，记进计数；speed 以流的最高位置 62 为起点 | 表不变；内存：engineer-1 有一个计数的订阅，唤醒状态 `subscription` |
| 2 | engineer-1 打开之后立即照常查询，带 `after=61`，没有新通知 | engineer-1：`acked` 61，`queried_at` 为这一刻 |
| 3 | 一条发给 engineer-1 的通知提交。它有有效的订阅，信号不立即发，开始 15 秒的合并 | 通知 63，名单 engineer-1，流的最高位置 63 |
| 4 | 订阅的适配器经 `Changed` 得知提交，`Match`：名单里有 engineer-1，读表、渲染，不超过 16384 字节；写出事件，ID 是 `63-` 加 63 号保存时刻的纳秒数，游标 63。speed 调用这个订阅的 `Written`：先把 63 记进这个订阅的写出记录，再写 `delivered_at` | 63 号对 engineer-1 的 `delivered_at` 为这一刻，提交之后记一个 `subscription` 样本；`notify_reads` 不变；内存：这个订阅的写出记录里有 63 |
| 5 | 合并到期：63 在会话的写出记录里，不发 peers 唤醒 | 不变 |
| 6 | engineer-1 的旧进程还没来查询，另一个进程以 engineer-1 写明接替登记，上报自己的 peers 地址。接替提交之后，session 关闭旧标识的接替通道：旧订阅从此不匹配任何日志项，不再计数 | engineer-1 的地址换成新进程的；内存：旧订阅还在表里，不计数，它的写出记录不在会话的并集里，旧标识名下的失效状态和最近一次确认作废 |
| 7 | 标识被接替，notify 当即补发信号：63 号保存在 `queried_at` 之后，没有进行中的合并，会话没有有效的订阅，立即判断，经 peers 发往新进程的地址，文本带 63 | 不变 |
| 8 | 旧订阅的 `Recheck` 交出已关闭的通道，speed 立即执行守卫，`notify.state` 答 410，旧订阅以 `terminated` -32024 结束，`reason` 是 `urn:devflow:taken-over`；speed 随后调用它的 `Close` | 内存：旧订阅连同它的写出记录从表里去掉，接替通道释放，不再补发 |
| 9 | 新进程不带 `after`、带 `woken=63` 查询：从已读位置 61 之后返回 63 号，`last` 是 63，唤醒确认送到 | engineer-1：`acked` 61，`offered` 63；63 号的 `delivered_at` 已有值，不再记样本 |

第 2 步的查询取回打开之前的未读，订阅只推之后提交的通知。第 4 步只推发给 engineer-1 的通知，推送不改变已读位置和交出位置（REQ-notice-066、REQ-notice-069）。第 6 步之后接替提交之后的通知不再推给被接替的标识，第 8 步它上面的订阅立即结束（REQ-notice-071）。第 7 步订阅推送过的 63 号由补发经 peers 唤醒新进程（REQ-notice-073），不等旧订阅的 `Close`。第 9 步新进程手里没有编号，不带 `after`，服务从已读位置之后返回，旧进程收到过推送而没有确认的 63 号没有丢。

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
| `wait-load-started` | 账的变化 `wait-started`，种类是 `load` 的才有 | 条目现在的 owner（REQ-notice-077） | 是 |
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
| `submit-window-granted` | train 事件 `submit_window_granted`（`queued` 为真） | 窗口规则（REQ-notice-078） | 否 |
| `anomaly` | `reconcile` 调用 `Publish` | 由 `reconcile` 给出（REQ-notice-011） | 否 |

得出名单的规则：

1. 接收者取处理这条变化时条目的 owner 和 assignee，所以换人之后的通知发给新的会话（REQ-notice-019）。工作项用所属单元的 owner、assignee 和是否派发过。
2. 引起一件事的会话自己知道这件事，所以上表最后一列为“是”的去掉它（REQ-notice-015）。账的变化里，引起它的是登记这件事的会话。train 的事件里，引起它的是事件来源给出的引起事件的会话，由 train 在会话调用引起事件时记下：自己取消合并段、自己暂停或恢复目标分支的会话不收这条通知。`target-capacity-available` 例外，不去掉引起它的会话（REQ-notice-055）：一个会话取消自己的合并段空出了位置，它自己可能正有别的提交因为列车已满在等。`submit-window-granted` 也是例外，不去掉引起它的会话：引起它的是释放、提交数够或 tick 到期，引起的会话不是接收者。依赖和单元全部结束是推导出来的，登记的会话不一定想得到，所以照发（REQ-notice-016）。由服务自己引起的事和没有会话的 HTTP 调用引起的事没有引起它的会话，不去掉任何会话。调用方自报的 `requested_by` 是文本，不用来定接收者。
3. 名单只列实际发给的会话，表示发给了谁，不表示对方已经看到。去掉之后为空的不产生通知，也不占用编号。
4. 任务已经结束的不产生 `children-ended`，由 `ledger` 保证（REQ-notice-005）。
5. CI 的失败和恢复只表示检查的结果。合并列车能不能继续接收，以 [train](design-train.md) 为准（REQ-architect-035）。
6. 会话和用户使用同一个 GitHub 账号，分不出评论是谁写的，所以新评论一律通知 owner，包括会话自己写的。
7. 补登的落地、完成和撤回，只有成为条目最近一件改变状态的事时，才产生 `unit-landed` 和 `unit-ended`。它之后还有别的事改变过状态的，条目不是因为它而结束，不产生。补登引起的依赖变化照常通知。
8. 处理变化 `event` 时，这件事已经删除的，不产生通知。删除引起的依赖变化照常通知，已经保存的通知不收回。
9. 来自 train 的通知，事件名是 train 事件类型把下划线换成连字符。`segment_accepted`、`segment_retry_requested`、`run_started`、`run_finished` 和 `segment_passed` 是过程事件或者由调用方自己引起，不产生通知；`segment_landed` 也不产生，落地由账上的 `unit-landed` 通知（REQ-notice-033）。提交窗口的三种事件里只有交接时的授予产生通知，申请排队、立即授予和窗口结束都不产生。`segment_blocked` 在同一个合并段第一次被保护规则拒绝和拒绝原因变了时才有，`target_capacity_available` 在目标分支上未结束的合并段从不小于 `train_capacity` 降到小于它、目标分支没有失效时才有，这两件事何时产生由 [train](design-train.md) 决定，notify 照事件通知，不另去重。
10. 合并段规则：调用 `ledger.UnitsOfSegment`，用事件带来的项目、合并段的分支和末端提交找单元，即有一件未删除的 `boarded`、分支和末端提交都与合并段相同的单元。找到的发给这些单元的 owner 和 assignee，再加上提交这个合并段的会话；找不到单元的只发给提交它的会话；两者都没有的不产生通知（REQ-notice-014、REQ-notice-031）。提交它的会话由 train 在接收合并段时记下，没有会话的 HTTP 调用留空。事件来源从事件行读出分支、末端提交和提交它的会话，合并段记录清理之后仍然读得到。之后按第 2 条去掉引起事件的会话。只找到一个单元的，通知的条目是它；找到几个的，条目为空，正文逐个写明。
11. 目标分支规则：这个项目全部条目的 owner（`ledger.Owners`），范围与 `target-ci-failed` 相同，再加上这个项目里未结束单元的 assignee（`ledger.OpenUnitAssignees`），去掉重复的（REQ-notice-032）。
12. 目标分支被外部改动或者消失时，受连累的合并段各有一条 `segment-voided`，目标分支另有一条 `target-changed-externally` 或 `target-missing`。两条说的是不同的事，都发。
13. 来自 train 的通知不带失败证据，带 `train` 字段，由会话用 `train.segment` 读合并段的详情（REQ-notice-034）。`segment-blocked` 针对合并段，带 `segment_id`；`target-capacity-available` 针对目标分支，不带；`submit-window-granted` 也针对目标分支，不带 `segment_id`。
14. 按上面的规则得出接收者之后，`Publish` 把其中已经注销的会话换成最终接手的会话，只注销不移交的去掉，重复的合为一个。账的变化、外部变化、train 事件和 reconcile 的异常都经 `Publish`，所以都照此改投；已经保存的通知和名单不改写（REQ-notice-075）。
15. 窗口规则（REQ-notice-078）：只发给事件来源给出的 `window_session_id` 那个会话，即得到窗口的会话；为空时不产生通知。不去掉引起这件事的会话。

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
    pick --> tx["开始事务：查条目和接收者，写正文，向流追加日志项，以它的位置为编号保存通知和名单，前移这个来源的位置"]
    tx --> done{"提交成功"}
    done -->|是| signal["发信号的执行者和订阅经 Changed 得知提交"]
    signal --> peek
    done -->|否| count{"同一条从第一次失败起超过 10 分钟"}
    count -->|否| retry["隔一段时间重试同一条"]
    retry --> tx
    count -->|是| shelve["同一事务：记进搁置表，前移这个来源的位置"]
    shelve --> peek
```

每条变化用一个事务，前一条提交之后才处理后一条，所以编号的次序就是处理的次序。同一个来源严格按序号处理，发生时刻只用来决定来源之间谁先。

来源有三个，各有自己的处理位置：`ledger` 的账的变化，`external` 的外部变化，以及 train 模块启用时 `train` 的事件。train 的事件来源由 [train](design-train.md) 提供：按 `train_events` 的编号升序跨全部项目读取某个编号之后的事件，每条带所属项目和引起事件的会话；合并段的事件另带这个合并段的分支、末端提交和提交它的会话；提交窗口的事件另带这个窗口的会话 `window_session_id`。这几项读自事件行的内部列，不依赖合并段记录，合并段记录清理之后仍然读得到。每一种合并段事件都有这几列；每一种提交窗口事件都有 `window_session_id` 这一列，窗口记录清理之后仍然读得到。notify 用到的分支、末端提交、提交合并段的会话、引起事件的会话和得到窗口的会话都取自 `SourceEvent` 里读自这几列的字段，`segment_voided` 的载荷里同样带着的 `branch` 和 `head` 不用；正文里的其他内容，例如作废的原因、暂停的原因和容量，取自 `SourceEvent.Payload`。各种事件的载荷不因内部列而改变，见 [train](design-train.md)。提供方是 `ManagerService` 的 `SourceEvents`、`SourceBounds` 和 `Subscribe`，返回 `SourceEvent`，读取在 notify 的事务里进行，约定见 [train](design-train.md#notify-的事件来源)。`SourceBounds` 给出仍保留的最早编号和最新编号，`Subscribe` 给出事件写入之后的信号。train 关闭时没有第三个来源，处理器只看另外两个，已保存的 `train` 处理位置留着不动，来源是 `train` 的搁置的变化怎样处理见[搁置](#搁置)。收到 train 的信号，处理器立即处理，不等 1 分钟。train 的事件保留期远长于处理延迟；处理位置的下一条已经清理，即处理位置加一小于仍保留的最早编号时，从保留的最早一条继续，并记录警告。处理位置为 0 的不记警告：它是写入时 `train_events` 还没有事件，`SourceBounds` 给出的最新编号为 0，从保留的最早一条开始就是照常处理。还没有 `train` 处理位置时，notify 在 Migrate 阶段经 `SourceBounds` 取当时的最新编号写入 `train` 处理位置，不补发以前的事件。Migrate 阶段早于各模块的 Start，所以 train 启动时追加的事件，例如升级之后第一次启动的 `target_capacity_available`，都在这个位置之后，照常处理。train 关闭时不写，重新启用之后第一次启动的 Migrate 阶段补写。

处理失败时重试同一条，从 1 秒起逐次加倍，最长 1 分钟。同一条连续处理失败，包括 panic，从第一次失败起超过 10 分钟仍不成功的，就[搁置](#搁置)它，接着处理后面的变化；10 分钟之内恢复的短暂故障不搁置。

### 编号

notify 在自己描述符的 `Resources` 里声明一个变更日志流（speed 的 `changelog.Stream`）：名字 `notify.notifications`，保留期取 host 的配置 `notify.retention`，与通知表相同。全部通知共用这一个流；`changelog.db` 在构造时收集流名，一次运行内固定，流不随会话增减。流由 `changelog.db` 保存：一次追加写入一个日志项，它在流上有一个位置。位置在流内从 1 起严格递增，按提交顺序可见；保留清理不让流的最高位置（`Latest`）变小，删除之后位置不复用。

通知编号就是这条通知的日志项在流上的位置（[ADR-notify-numbers-on-changelog](../../adr/adr-notify-numbers-on-changelog.md)）。`Publish` 校验、去掉名单里重复和空缺的接收者、组装 `data` 之后，写表之前，在调用方的事务里调用 `Log.Append(tx, "notify.notifications", ...)` 追加一个日志项，把返回的位置作为 `notifications.number` 显式写入，再写 `notification_recipients`。名单为空的不追加，不写表，返回 0。`notifications.number` 的列定义不变，显式写入的编号使 `sqlite_sequence` 里 `notifications` 的值跟到写入过的最大编号。

追加与写表在同一个事务里：事务回滚时日志项和行一起消失；回滚占过的位置可能由下一次追加复用，库里不会有两条同号的通知。追加在写表之前，因为编号要先拿到才能写行；devflow 只用 SQLite，写事务开始时就独占写锁，追加之后再写表不延长任何等待。一个事务里多次 `Publish` 的，各追加一次，位置依次递增。`Append` 用 speed 的 `PoolOf` 核对调用方的事务开在 `changelog.db` 所用的连接池上，取不到或不同的返回 `ErrOtherDatabase`；通知的发布方，即处理器、搁置的重试和 `reconcile`，都在 `internal/dbtx` 的 `Write` 里调用 `Publish`。`internal/dbtx` 给事务换上的每一种连接池包装都实现 `gorm.GetDBConnector`，`GetDBConn` 返回这个事务开始时所在的 `*sql.DB`，同时保持 `gorm.TxCommitter`，使 `PoolOf` 在 dbtx 的事务里返回原来的连接池。事务里不另套替换 `Statement.ConnPool` 的包装，否则 `GetDBConn` 在外层不可见，`Append` 得到 `ErrOtherDatabase`。

`reconcile` 的通知在它自己的事务里经 `Publish` 追加到同一个流，所以编号按提交的次序递增，不会交错（REQ-notice-024）。`notify.events` 里的 `number`、唤醒消息里的编号和订阅的游标是同一个数。

搁置之后重试产生的通知，编号比在它之后处理的变化产生的通知大，所以在这里编号的次序不等于发生的次序。会话带着最近一份查询应答的 `last` 查询，这个编号小于重试产生的编号，照样得到它（REQ-notice-058）。

#### 接续

升级之前的通知编号 1 到 M 来自 `AUTOINCREMENT`，没有日志项；流从没追加过时 `Latest` 为 0，第一次追加会返回 1，与已有的编号冲突。notify 每次启动在 Migrate 阶段接续流，使升级之后的编号大于升级之前本库发出过的全部编号，含已按保留期删除的（REQ-notice-067）：

1. 读 M：`sqlite_sequence` 里 `notifications` 的值，没有这一行时为 0。M 是本库发出过的最大编号，保留期删除不让它变小，所以不取 `MAX(number)`。
2. M 为 0 时什么也不做，不读 `Latest`。
3. M 大于 0 时，在一个 `dbtx.Write` 的事务里读流的 `Latest`：
   - `Latest` 等于 0：流从没追加过，也没定过起点。调用 speed `pkg/changelog/changelog.go` 的 `changelog.Starter` 的 `StartAfter(tx, "notify.notifications", M)`，此后 `Latest` 等于 M，下一次追加返回 M 加 1。
   - `Latest` 不小于 M：跳过。流已经定过起点或者已经在用，包括接续之后、第一条通知产生之前再次启动，以及日志项全部过了保留期之后启动。
   - `Latest` 大于 0 而小于 M：启动失败，错误写明 M 和 `Latest` 两个值，不调用 `StartAfter`，不改动流。照常启动会把编号 `Latest` 加 1 到 M 再发一次。
4. 读 `Latest` 或调用 `StartAfter` 出错的，启动失败。

`StartAfter` 只在流的 `Latest` 为 0 时设定起点；`Latest` 已等于给定位置的不改变任何东西，返回 nil；其余的流，包括被保留清理删空的流，返回包装 `changelog.ErrStarted` 的错误。第 3 步先读 `Latest`，所以接续可以重做，不会触发它。Migrate 阶段在各模块的 Start 之前，这时还没有任何 `Publish`。升级之前的通知没有日志项，`notify.events` 照常从表里返回它们；流的保留下限是 M 加 1，没有指向它们的游标。

#### 从备份恢复和从空库重建

`notify_reads`、通知表和流在同一个库文件里，从备份恢复出来的是同一时刻的状态。恢复之后流的位置会复用，新通知从恢复出的 `Latest` 加 1 起编号，可能与恢复之前发出过的编号相同。

- 查询：会话手里的编号来自恢复之前的应答，大于恢复出的交出位置的，不采用，带 `reset`，从恢复出的已读位置读起，会话处理之后用新的 `last` 确认。不大于恢复出的交出位置的，备份时这个编号已经交给它，指的是同一条通知，照常采用。
- 推送：恢复要重启服务，订阅都已结束，客户端带恢复之前的游标 C 重新订阅。适配器只在第一次读日志读不到日志项、而且 C 大于读取那一刻的 `Latest` 时截断。重新订阅之前，恢复之后产生的通知已经使 `Latest` 不小于 C 的，适配器从 C 之后读，不截断：编号在恢复出的 `Latest` 和 C 之间（含 C）的新通知不推送，也不标 `truncated`，不在写出记录里，按[经 peers 发唤醒](#经-peers-发唤醒)唤醒，或由会话之后的查询取回。C 仍大于 `Latest` 的，按截断处理，会话收到截断之后查询一次。
- 事件 ID：恢复之后复用编号、编号大于 C 的新通知保存时刻不同，ID 不同，客户端不会当作见过的丢掉（REQ-notice-070）；备份里本来就有、此前推送过的通知 ID 不变，客户端丢掉它是对的。复用编号的新通知恰好与旧库里同号的那条保存时刻相同的（系统时钟调回时可能），ID 相同，客户端丢掉它，这条通知由会话之后的查询取回。

从空库重建时，`notify_reads` 为空，各会话的交出位置为 0，任何大于 0 的 `after` 都不采用，带 `reset`，从 0 读起；会话本来就要重新登记。`sqlite_sequence` 为空，M 为 0，不接续，编号从 1 起。推送和事件 ID 同恢复，恢复出的 `Latest` 换成 0。

恢复之后，会话没有收到那份带 `reset` 的应答，或者收到了而没处理就丢了上下文，之后别的应答又使交出位置追过会话手里恢复之前的编号的，会话再带着这个编号来时采用，已读位置越过恢复之后编号不大于它、会话没处理的通知，按这个编号读取时也跳过它们。带 `reset` 的应答本身只在小于这个编号的通知里没有发给它的时候才可能使交出位置追过它，这时跳过的至多是编号恰好等于它的那一条（[查询](#查询)第 4 步，[ADR-notify-numbers-on-changelog](../../adr/adr-notify-numbers-on-changelog.md)）。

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
| `wait-load-started` | `{条目} is waiting for local load` | `Wait 12`、`Registered by: engineer-1`、`Reason: ...`；取样成功时在原因之后再加一行，例如 `Load at registration: 13.20 on 128 CPUs, 92% of memory available` |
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
| `submit-window-granted` | `Submit window on main granted` | `Tag: #41`（为空时省去）、`Next base a1b2c3d`、`Expires at 2026-12-26T15:04:05+08:00` |
| `anomaly` | 由 `reconcile` 给出 | 由 `reconcile` 给出 |

限制上车的依赖把“start”换成“boarding”。起因用状态显示名，取自变化里记下的事件，不查当前状态，因为处理时状态可能又变了；事件为 `started` 时写“restarted”，由删除引起的写“deleted the mistakenly registered start”，其他事件仍用状态显示名。提交属于哪个单元由 `ledger.UnitOf` 得出。评论、作废和拒绝的说明、暂停的原因和 `requested_by` 是外部写入的文字，原样放进正文，不解释其中的内容。

正文最长 8 KiB，超过的在整行处截断，最后一行写明省略了几行，例如“1 more line omitted”或“3 more lines omitted”。第一行自己就超过的，或者第一行连同最后一行放不下的，在字符边界截断。一次核对发现许多同类异常时会遇到，`anomalies` 仍列出全部编号（REQ-reconcile-033）。

### 查询

一次 `notify.events` 的读写在一个短的写事务里完成：

1. 识别调用者，失败就以这个错误结束。`after` 为负数或不是整数、`woken` 或 `pushed` 不是正整数时返回 `invalid-argument`。
2. 读这个会话的 `notify_reads` 行。没有行的按 `acked`、`offered` 为 0、`queried_at` 为空看待。
3. 定起点：
   - 不带 `after`：起点是 `acked`，`acked` 不变（REQ-notice-026）。
   - `after` 不大于 `offered`：采用。起点是 `after`，`acked` 取它与 `after` 中较大的（REQ-notice-025）。
   - `after` 大于 `offered`：不采用。起点是 `acked`，`acked` 不变，应答带 `reset: true`（REQ-notice-064）。
4. 按编号从小到大，取编号大于起点、名单里有本会话的通知，到单页上限为止。`after` 不采用、而编号大于 `acked` 且小于这个 `after` 的通知里有发给本会话的，只取编号小于 `after` 的；没有的照常取。编号大于这一页最后一条（没有返回通知时大于起点）、发给本会话的通知还有时，`more` 为真，不论它们是否小于 `after`。
5. 返回了通知的，`offered` 取它与 `last` 中较大的。
6. 更新 `queried_at`：`more` 为假时取这一刻，为真时取返回的最后一条通知的 `created_at`；比已经保存的值早的不变。没有行的在这一步建立行，`acked`、`offered`、`queried_at` 取本次的结果。
7. 按[交付时延](#交付时延)写返回的通知的 `delivered_at`。
8. 带了 `woken` 的，按[唤醒失效](#唤醒失效)只与经 peers 发给这个会话的编号核对；带了 `pushed` 的，按[订阅的确认和失效](#订阅的确认和失效)与这个会话的写出记录核对。两项核对互不影响，`woken` 和 `pushed` 都带的各自核对，都不改变 `acked` 和 `offered`（REQ-notice-065、REQ-notice-066）。
9. 这个会话的地址判为失效的，用 session 的 `PeersAddress` 读它现在保存的地址，按[地址失效和恢复](#地址失效和恢复)第 8 条核对。
10. 把名单里的编号换成会话现在的名字，算出 `closed_anomalies`。

事务提交之后，第 9 步需要再列一次专用话题的，在事务之外列出一次；然后算出 `wake` 和 `report_peers_address`，按[交付时延](#交付时延)记样本，返回。

`after` 为 0 时总是采用，返回保留期内的全部。`after` 小于 `acked` 时同样采用，从 `after` 之后返回，`acked` 不变小。通知因保留期删除不算不采用：`after` 不大于 `offered`、它之后的一部分通知已经删除的，从保留的最早一条照常返回，不带 `reset`。

采用的条件是 `after` 不大于 `offered`（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。例如 architect-a 的 `acked` 是 58、`offered` 是 62，它带 `after=75` 来，不采用，返回 58 之后、75 之前发给它的通知，带 `reset: true` 和 `last`；会话先看现状再处理，下一次带这个 `last`。

第 4 步对不采用的 `after` 只取小于它的通知，使应答在途中丢失时重试仍不采用：这时 `last` 小于 `after`，`offered` 不会因这份应答达到 `after`，会话带同一个 `after` 再来，仍得到 `reset` 和同样的通知。小于 `after` 的通知里没有发给它的，照常取，`offered` 可能越过 `after`，重试时采用；这时起点 `after` 之后的照常返回，跳过的至多是编号恰好等于 `after`、发给它的那一条。

会话不按 [skill](design-skill.md) 拿最近一份查询应答的 `last`，而拿推送的编号、唤醒消息里的编号或者记错的编号确认，这个编号恰好不大于 `offered` 的，比它小、会话没处理的通知随之确认掉；这个编号大于 `offered` 而得到 `reset`、应答在途中丢失、重试时采用的，跳过的同样至多是编号等于它的那一条（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。

推送和唤醒消息不改变 `notify_reads`。交出位置担保编号不大于它、发给本会话的通知都在某份交给它的应答里，推送给不出这个担保：不带游标的订阅从流的末尾起推，打开之前的未读不推；截断、`maxAge` 越过和因过大跳过的事件，以及写出而客户端没收到的事件，都会在推出的编号之下留下会话没拿到的通知。`queried_at` 也只由查询改变：订阅写出了的通知由写出记录排除在 peers 唤醒之外，推送若前移 `queried_at`，[订阅结束、接替和失效时的补发](#订阅结束接替和失效时的补发)就会排除写出了而没有到模型的通知。

SQLite 同时只有一个写事务，同一个会话同时查询几次时依次执行，各按读到的行判断；`acked` 和 `offered` 都只增不减，结果与先后无关，`queried_at` 取其中较晚的值。查询之后，`queried_at` 之前保存的通知都不再算查询之后新增的通知，服务不再为它们发唤醒，所以通知返回之后不再提醒（REQ-notice-030）。会话带着同一个采用的 `after` 再来，得到的是同样的通知，所以应答在途中丢失时，会话再查一次就能补上。

### 未读和未交出

[未读](../../glossary.md)和[未交出](../../glossary.md)按 `acked` 和 `offered` 算，已按保留期删除的通知不算。最早未读时间是未读通知里最早的 `created_at`，最早未交出时间是未交出通知里最早的 `created_at`。最早未读时间和最早未交出时间都取保存时刻而不取 `at`：`at` 是事情发生的时刻，可能早得多。

`ReadStates` 在调用方的只读事务里由 notify 自己的表算出这些值和 `LastQueriedAt`：`notification_recipients` 连接 `notifications`，左连接 `notify_reads`，按会话取编号大于 `acked`（没有行的取 0）的行数和最小的 `created_at`，以及编号大于 `offered`（没有行的取 0）的最小的 `created_at`。这是一条按会话分组的查询，不读变更日志。

已读位置只在会话下一次带 `after` 查询时前移，比拿到通知晚一个轮询周期或一整轮工作，所以未读只供显示；Dashboard 判断会话是否需要关注用最早未交出时间（REQ-dashboard-061、REQ-dashboard-062），见 [dashboard](design-dashboard.md)。

### 交付时延

`notification_recipients.delivered_at` 只在为空时写，写成功的每一行在事务提交之后记一个样本（REQ-observability-011）：

| 途径 | 何时写 | 写的值 | `channel` |
|---|---|---|---|
| `notify.events` 返回这条通知 | 查询的写事务里 | 这次查询的时刻 | 请求带 `woken` 或 `pushed` 的为 `poll_after_wake`，不论是否相符；其余为 `poll` |
| 订阅写出这条通知 | 写出回报的写事务里，见[写出回报](#写出回报) | 那一刻 | `subscription` |

因推送而来的查询带 `pushed`，它返回的那条通知的 `delivered_at` 已由写出回报写过的，不再记样本；写出回报的写事务失败而留空的，由这次查询写入，记 `poll_after_wake`。从较早的游标重新订阅、同一事件再写出一次的，`delivered_at` 已有值，不再记。每个接收者对每条通知至多一个样本，不论经哪条途径、以什么次序交出。写出不等于收到：客户端丢掉的事件也写了 `delivered_at` 并记了样本，会话之后经查询取回时不再记。

样本记进指标 `devflow_notification_delivery_seconds`：值是 `delivered_at` 减 `created_at` 的秒数，小于 0 取 0；标签 `project` 是通知所属项目的当前全名 `owner/repo`，按 `notifications.project_id` 经 external 在写 `delivered_at` 的事务里读出，`channel` 取上表的值。样本在事务提交之后记录，回滚的不记。`project_id` 为 0 的通知照写 `delivered_at`，不记样本，因为指标的每个样本都要有合法的 `project` 标签。指标的类型、分桶和输出见 [observe](design-observe.md)。notify 取不到 `metrics.Recorder` 时用空实现，`delivered_at` 照写。

### 订阅

`notify.event` 的来源用 speed 的事件来源适配器 `eventsource.New` 建在流 `notify.notifications` 上，不另加包装。选项：`Log` 是 notify 取得的 `changelog.Log`，`DB` 是数据库模块交付的句柄，`Stream` 是 `notify.notifications`，`PageSize` 是 100，`Open` 见[认出订阅者](#认出订阅者)。适配器在 `Changed` 上得知提交，按位置读日志项，对每个日志项调用订阅的 `Match`，把匹配的事件写给客户端。

#### 来源和钩子

`Open` 为每个订阅返回一个 `eventsource.Subscription`（speed `pkg/changelog/eventsource/eventsource.go` `Subscription`），notify 填全它的四个字段 `Match`、`Recheck`、`Written` 和 `Close`。它们是 `Open` 里的闭包，只属于这一次订阅，直接用 `Open` 为这个订阅取得的会话内部编号、标识、接替通道和这个订阅的写出记录；`Options` 上没有钩子。适配器只在订阅给了 `Recheck` 时让它的流实现 speed 的 `events.Rechecker`，给了 `Written` 时实现 `events.WriteReporter`。同一个订阅的钩子一次只调用一个，不同订阅的可能同时调用。

- `Match`：筛选函数，见[筛选和事件](#筛选和事件)。
- `Recheck`：交出这个订阅的接替通道。通道没关闭时交出它；关闭之后交出一次，此后交出 nil。这满足 speed 对 `Rechecker` 的约定，已关闭的通道交出一次之后换掉；speed 在交出的通道关闭时立即执行一次守卫，订阅是否继续仍由守卫的答复决定。
- `Written`：先把写出的编号记进这个订阅的写出记录，再写 `delivered_at`，见[写出回报](#写出回报)。
- `Close`：speed 在流关闭时调用一次，而且在每一次 `Written` 返回之后。按[打开的订阅的计数](#打开的订阅的计数)把订阅连同它的写出记录从表里去掉，释放接替通道。`Open` 为这个订阅建立的状态都在 `Close` 里释放，不挂在 `Open` 收到的上下文上。被 `Source.Open` 拒绝的订阅没有流，它的 `Close` 不会调用，所以 `Open` 在自己失败时释放已经取得的通道。

#### 认出订阅者

devflow 的 MCP 服务和 session 的会话中间件都装在 `api` 端点。`events/stream` 请求经过会话中间件，标识写进请求上下文；`Open` 的上下文带着端点链写下的值，订阅打开时定下，之后不刷新。请求头 `Devflow-Session` 不以 `mcp-` 开头，speed 把它复制进守卫重放。

`Open(ctx, caller, arguments)`：

1. `caller` 的账户和租户在 devflow 恒为空，不使用。`arguments` 恒为 `{}`，没声明的属性在守卫之前已由 speed 拒绝。
2. 调用 session 的 `Displaced(ctx)`，取得请求上下文里的标识的接替通道和释放函数。通道已经关闭的，释放，返回普通错误，客户端得到 -32603。
3. 在一个只读事务里调用 session 的 `Require`，得到会话内部编号和标识。失败的释放通道，返回普通错误，客户端得到 -32603。守卫刚准许，这只在守卫之后发生了接替或者账重新建立时出现，客户端重开时由守卫答 410 或 401。
4. 把订阅记进[打开的订阅的表](#打开的订阅的计数)，从这一刻起计数；`Close` 调用时去掉，通道在 `Close` 里释放。
5. 返回 `eventsource.Subscription`，四个字段见[来源和钩子](#来源和钩子)。

先取通道、后认定调用者，接替在哪一刻提交都没有漏洞。在第 2 步之前提交的，第 3 步读到接替，打开失败。在第 2 步之后提交的，session 在提交之后关闭第 2 步取得的通道：第 3 步读在提交之后的，打开失败；读在提交之前的，订阅从此不匹配、不计数。

speed 先调用 `Open`、后取起点：不带游标的，`Open` 返回之后才读 `Latest` 定起点，所以计数先于起点。计数之前提交的通知，信号到来时会话还没有有效的订阅，照常经 peers 唤醒。计数之后、定起点之前提交的通知不大于起点，不推送，不在写出记录里，在合并到期时经 peers 唤醒，或由会话打开之后的那次查询取回。

#### 筛选和事件

`Match` 对一个日志项：

1. 订阅的接替通道已经关闭的，不匹配。
2. 解码 `Data.recipients`，不含订阅会话的，不匹配。解码失败的不匹配，记一条错误日志，写明位置。
3. 在一个只读事务里按编号等于日志项的位置读出通知和名单，读不到（已按保留期删除）的不匹配。适配器调用 `Match` 时它自己的事务已经结束，可以读 notify 的表。
4. 用 `notify.events` 的同一个渲染得出通知对象：名单换成当前的名字，`closed_anomalies` 在这时算出。
5. 按[载荷裁剪](#载荷裁剪)裁剪。
6. 给出事件：ID 按 [notify.event](#notifyevent) 的构成，取表里保存的 `created_at`；载荷是第 5 步的结果。游标由适配器给出，就是位置。

跳过日志项的只有两种情形：第 2 步 `Data` 解码失败，和第 3 步通知的行已按保留期删除。其余的失败，包括第 3 步读通知的事务出错、第 4 步取会话名出错和读异常状态出错（`AnomalyStates.Closed`），`Match` 一律把错误返回给 speed，每次失败记一条错误日志。订阅打开之后，speed 把 `Match` 返回的错误当作暂时失败，按退避重试这次读取，从 1 秒起、最长 30 秒，不跳过这条日志项，不推进游标（speed `pkg/changelog/eventsource/eventsource.go` `Match`，`pkg/mcp/events_subscription.go`），所以故障消除之后这条通知照常推送，不丢也不重。重试期间这条通知不在写出记录里，照常在合并到期时经 peers 唤醒，见[经 peers 发唤醒](#经-peers-发唤醒)；故障消除之后订阅推出它，会话对同一条通知收到 peers 唤醒和推送各一次，多查询一次，通知不丢。带游标打开时第一页在打开阶段读取，这次读取里 `Match` 返回错误的，speed 不重试，打开失败，客户端得到 -32603，由客户端重新打开；这时 `Open` 已经成功，speed 随后调用这个订阅的 `Close`，照[打开的订阅的计数](#打开的订阅的计数)处理并补发，这条通知同样不在写出记录里。

#### 打开、截断和 maxAge

打开、截断和 `maxAge` 完全按 speed 的约定，notify 不另立规则：

- 不带游标：起点是流的 `Latest`，即整个流的最高位置，只推之后提交的通知。打开之前的未读由会话打开之后的那次查询取回。
- 带游标：先读一页。游标写法不合、早于保留下限减 1，或者第一次读日志读不到日志项而游标大于读取那一刻的 `Latest` 的，这一页截断，游标为保留下限减 1；speed 先写 `active`，`truncated` 为真，再从那里读。位置在恢复或重建之后复用，`Latest` 追过旧游标之后，适配器认不出这个游标来自旧库，见[从备份恢复和从空库重建](#从备份恢复和从空库重建)。
- 保留下限是整个流的，不按会话：一个会话自己的通知一条没删，游标落在下限之前也截断，后果只是会话多查询一次。
- `maxAge` 只在带游标时生效，换成打开时刻减去 `maxAge` 的时间下限，与日志项的追加时刻比较；读取越过了属于这个订阅的日志项的，这一页截断。
- 截断、`maxAge` 越过和因过大跳过的事件只让推送少了，通知不丢，也不因此确认：会话收到截断之后查询一次取回，这些通知不在写出记录里，照常经 peers 唤醒。
- 升级之前的编号 1 到 M 没有日志项，保留下限是 M 加 1，没有指向它们的游标。

#### 接替

session 为每个标识提供接替通道（`Displaced`，见 [session](design-session.md)），标识被替换的事务提交之后关闭它。接替发生时：

1. 接替的事务提交，session 关闭旧标识的接替通道。
2. 旧标识的订阅从此不匹配任何日志项，也不再计数，接替提交之后的通知不再推给它（REQ-notice-071）；它们写出的编号离开会话的写出记录，旧标识名下的失效状态和最近一次确认作废，notify 给会话补发一次信号，见[打开的订阅的计数](#打开的订阅的计数)。
3. `Recheck` 交出已关闭的通道，speed 立即执行一次守卫，`notify.state` 答 410，订阅以 `terminated` -32024 结束，`error.data.reason` 为 `urn:devflow:taken-over`。
4. 守卫无法判定时，例如答 500，订阅照 speed 的规则继续到下一次定期核对，其间不匹配任何日志项。
5. 订阅结束时 speed 调用 `Close`，订阅从表里去掉，通道释放。

订阅的结束一律由守卫的答复决定，来源不自行结束订阅，所以客户端得到的是 -32024 和 `taken-over` 的原因。接替提交之前已经通过筛选、提交之后才写出的那一条事件，送到被接替的进程；推送不确认，接替它的进程照常经查询取到这条通知。

#### 写出回报

`Written` 每次收到一页里写出的事件，每个事件的编号取事件游标的十进制值，游标就是位置，也就是编号；事件 ID 中的编号与游标不一致、不是正整数或保存时刻不能解析的单个事件，记一条 Warn 并跳过，其余有效事件照常处理，同一页里重复的编号只记一次。对一次回报按次序做两件事：

1. 把回报里的编号记进这个订阅的写出记录，记录的时刻是 `Written` 收到回报时 notify 时钟的读数，同一个编号再写出的取较晚的一次；每个编号同时记下通知的保存时刻，取自事件 ID 里 `created_at` 的纳秒数（[notify.event](#notifyevent)），用来认定未确认的写出。[peers 唤醒的免发](#经-peers-发唤醒)、[订阅的确认和判为失效的计时](#订阅的确认和失效)都看会话的写出记录，即会话计数的订阅各自写出记录的并集；不同订阅写出同一编号的，并集取 `WrittenAt` 较晚的一条，并集计入写出的时刻距当前恰好 5 分钟的记录，更早的不计入。这个订阅的接替通道已经关闭的照样记，但它的写出记录不在会话的并集里，这次回报既不免发 peers 唤醒，也不参与判为失效的计时。
2. 然后开一个写事务，把订阅会话这一行的 `delivered_at` 在为空时写成这一刻；写成功的行在事务提交之后各记一个 `subscription` 样本，`project` 照[交付时延](#交付时延)读出。

先记写出记录、后开事务写 `delivered_at`，所以数据库里看得到 `delivered_at` 的通知，一定已经在写出记录里，查询带的 `pushed` 不会因为两者的先后而被忽略。写事务失败的不撤回写出记录，记一条 Warn，`delivered_at` 留空，之后由查询写入，记 `poll` 或 `poll_after_wake`。写出回报不确认，不改 `notify_reads`。

`Written` 的上下文有 30 秒的调用限制，订阅结束不取消它。订阅停下时，speed 仍对最后一页已经写出的事件调用一次 `Written`，可能在 `Open` 收到的上下文结束之后。这时 `Close` 还没有调用，订阅还在表里，这次回报照上面两步处理。`Close` 在每一次 `Written` 返回之后才调用，订阅的写出记录随 `Close` 丢掉，丢掉之后不会再有回报填回。

#### 载荷裁剪

载荷按编码之后的字节数判断，编码用 `encoding/json` 的 `Marshal`，与 speed 编码载荷相同。它把 `<`、`>`、`&` 和控制字符写成 6 字节的转义，正文按原始字节最长 8 KiB，编码之后最坏接近 48 KiB；有的 MCP 客户端把载荷与用户提示拼在一起，超过 32 KiB 就丢掉这个事件，而 speed 只在超过 `mcp.max-event-bytes`（缺省 1 MiB）时跳过。上限是 16384 字节（REQ-notice-072）：

1. 编码完整的通知对象，不超过上限的照原样发出。
2. 超过的，置 `details_omitted: true`，把 `text` 换成它最长的、在字符边界截断的前缀，使编码之后不超过上限。
3. `text` 为空仍超过的，再去掉 `anomalies` 和 `closed_anomalies`。
4. 仍超过的，载荷只留 `number`、`at`、`event` 和 `details_omitted`。

`handed_over` 与 `delayed` 一样，完整和缩减的载荷都带着，最小的载荷不带。

#### 打开的订阅的计数

notify 在内存里按会话记着打开的订阅，每个订阅一项：打开时的标识、接替通道和这个订阅的写出记录。`Open` 成功时加入，`Close` 调用时去掉。计数的订阅是在表里、接替通道没有关闭的那些，即打开时的标识仍是会话的当前标识；接替通道已经关闭的订阅在 `Close` 之前还在表里，但不计数。表只在进程内，重启清空。

notify 为每个订阅等它的接替通道关闭，并在 `Close` 时处理。下面两种情形各在发生的那一刻处理，不等查询或信号：

1. 计数的订阅调用 `Close`：这个订阅连同它的写出记录从表里去掉，它写出的编号从此不在会话的写出记录里；释放接替通道；重新得出会话有没有有效的订阅；按[订阅结束、接替和失效时的补发](#订阅结束接替和失效时的补发)补发。这个标识下由此不再有计数的订阅的，按[订阅的确认和失效](#订阅的确认和失效)清除这个标识名下的失效状态；最近一次确认不清除。
2. 一个标识的接替通道关闭：这个标识下的订阅都不再计数，它们写出的编号从此不在会话的写出记录里；按[订阅的确认和失效](#订阅的确认和失效)作废这个标识名下的失效状态和最近一次确认，不看这些订阅有没有 `Close`；重新得出会话有没有有效的订阅；补发一次。之后这些订阅的 `Close` 只把它们从表里去掉、释放通道，不再补发。

这两种处理、`Written` 记写出记录、查询核对 `pushed` 和更新最近一次确认、判为失效的核对和发送之前的判断读写出记录，都在这个会话的同一把锁里做。

同一个会话的订阅数不设上限。每个订阅收到全部匹配的事件，ID 相同，同一个会话开着几个客户端时各自去重。计数的订阅是有效的订阅的前提，有效的订阅决定唤醒通道、`wake` 和唤醒状态；计数的订阅的结束和接替触发补发，见[唤醒](#唤醒)。

### 唤醒

#### 提交之后的信号

通知提交之后，notify 对每个接收会话发出一个内部信号“有新通知，最大编号 N”，提交之前不发。信号一律由发信号的执行者从变更日志得知，处理器、搁置的重试和 `reconcile` 提交之后都不另行通知。执行者用 notify 其余后台循环所用的 `internal/worker.Loop`，间隔 1 分钟；另有一个协程反复先取 `Log.Changed("notify.notifications")` 的新通道，再调用循环的 `Wake`，然后等这个通道关闭。执行者记着已经发过信号的最大编号，每次读出编号更大的、已经提交的通知和名单，按接收者取最大编号。`Changed` 只是提示，可能晚一个 `changelog.db.poll-interval`（缺省 1 秒），也可能没有新日志项时关闭；执行者读的是 notify 自己的通知表和名单表，编号按提交的次序递增，所以按编号读不漏也不重，每分钟自己读的那一次兜住丢失的提示。

服务启动时，这个最大编号取现有通知的最大编号，同时对每个有查询之后新增通知的会话补发一次信号，编号取其中最大的一条。查询之后新增的通知按 `notify_reads` 的 `queried_at` 在一个只读事务里按会话读出，没有行或者 `queried_at` 为空的会话按从没查询过算。重启之前已经保存、还没来得及发信号的通知，因此不用等到下一次轮询（REQ-notice-059）。升级不清除会话保存的 peers 地址。升级之后已有会话都有 `notify_reads` 的行，`queried_at` 保留原值，Migrate 阶段补建的行即从没查询过的会话 `queried_at` 为空；启动时的补发照常按 `queried_at` 判断，符合经 peers 唤醒条件的照常发。

peers 登记到 Broker 是后台进行的，服务启动时可能还没有登记，启动时的那一次补发对 peers 通道就会落空。登记成功指服务的 agent 已经登记并且已经加入专用话题，两步都完成才算。peers 每次登记成功之后，包括断开之后重新登记，调用 `OnRegistered` 登记的回调，回调都返回之后 `Registered()` 才读得到真。回调只在内存里记下这次登记之后的列出还没有做完，再通知 notify 自己的执行者，立即返回，由执行者做登记之后的处理（REQ-notice-059、REQ-notice-061）。这一次列出做完之前，notify 不发任何唤醒，见[发送之前的判断](#经-peers-发唤醒)；这期间被拦下的信号由第 2 步的补发带上，补发覆盖全部有查询之后新增通知的会话，所以不丢：

1. 先按[地址失效和恢复](#地址失效和恢复)第 4 条列一次专用话题，够不着的保存的地址因此在第一次发送之前就判为失效。列出出错的写日志，这一次列出也算做完，照常补发。
2. 再对这时有查询之后新增通知的会话补发一次信号，从没查询过的会话，发给它的通知都算。

notify 在自己的 `Start` 里先登记回调，再把启动时的补发交给执行者；启动时记为登记之后的列出还没有做完。peers 不为登记回调之前发生的登记补调回调，所以执行者做启动时的补发时，`Registered()` 已经为真的，按登记成功做登记之后的处理，同样先列出、后补发，列出做完之前不发唤醒。登记成功恰好发生在登记回调和读 `Registered()` 之间的，登记之后的处理做两次，第二次补发的信号由[发送之前的判断](#经-peers-发唤醒)拦下，不会发出重复的唤醒。

这个信号驱动 peers 唤醒。订阅的推送不靠它：订阅的适配器自己在 `Changed` 上得知提交。

#### 唤醒的条件

[唤醒通道](../../glossary.md)是订阅和 peers，两条通道按通知分工，不按会话二选一（[ADR-peers-wake](../../adr/adr-peers-wake.md)）。notify 按会话有没有[计数的订阅](#打开的订阅的计数)、订阅有没有[判为失效](#订阅的确认和失效)判断它有没有[有效的订阅](../../glossary.md)：有计数的订阅、而且没有判为失效时才有。会话有有效的订阅的，推送本身就是唤醒。订阅没有写出的通知仍经 peers 唤醒：`peers` 模块装配并且已经登记到 Broker（`Registered()` 为真），会话保存了 peers 地址而且地址没有判为失效的，有信号给它时，服务经 peers 唤醒它（REQ-notice-041）；会话有有效的订阅时，信号按[经 peers 发唤醒](#经-peers-发唤醒)合并，订阅已经写出的通知不发。peers 唤醒判为失效不影响这一条。两条都没有的会话只靠轮询，服务不发唤醒。

`wake` 为 `true` 的条件：会话有有效的订阅；或者经 peers 唤醒它的条件都成立，即 `peers` 已经登记到 Broker、会话保存的地址没有判为失效，而且 peers 唤醒没有判为[失效](#唤醒失效)。它与[唤醒状态](#唤醒状态)为 `subscription` 或 `peers` 等价。调用 `notify.events` 的会话已经通过身份核对，它的标识就是当前标识，计数的订阅就是这个标识打开的。`wake` 只报告状态，空闲时多久查询一次由 [skill](design-skill.md) 规定。

#### 经 peers 发唤醒

列出专用话题（`Members(ctx)`，不含服务自己）和发送（`Send(ctx, address, text)`）由 [peers](design-peers.md) 模块的 `Service` 完成，notify 决定发给谁、什么时候发、发什么。会话的地址经 [session](design-session.md) 的 `PeersAddress` 读取。

- 消息是[唤醒消息](#唤醒消息)里的唤醒，只写最大编号和一句“请带上 woken=N 调用 notify.events”，不带通知的内容。
- 同一个会话 15 秒内最多发一条（REQ-notice-043）。会话没有有效的订阅时，第一条立即发；之后 15 秒内来的信号合并，到期时发一条，编号取期间最大的。会话有有效的订阅时，给它的信号一律不立即发：这时没有进行中的合并的，这条信号开始一次 15 秒的合并，第一条信号也一样；合并期间来的信号并入，编号取期间最大的；到期时做发送之前的判断，按到期那一刻会话有没有有效的订阅判断。启动和登记成功时的补发同样进入合并。这 15 秒让订阅先写出：发信号的执行者和订阅的适配器都在 `Changed` 上得知提交，`Written` 在写出之后调用。发送失败的那一条不算已经发出：它不占 15 秒的限频，合并时比较的上一条唤醒只取发送成功的，所以 Broker 断开又重新登记时，会话没有有效的订阅的，补发的信号照常立即发出。会话有有效的订阅时，到期判断之后没有发的同样不算发出，不占 15 秒的限频，下一条信号重新开始一次合并。
- 每一次发送之前都判断一次，立即发的、合并之后发的和启动、登记成功、订阅结束、接替、失效时补发的都一样：服务没有登记到 Broker、最近一次登记成功之后的那一次列出还没有做完、会话没有保存地址或者保存的地址已经判为失效的，不发；发给这个会话、编号比上一条发送成功的唤醒更大的通知一条也没有的，不发；这些通知都早于会话的 `queried_at` 保存的，即会话在它们保存之后已经查询过，也不发；会话这一刻有有效的订阅，而且这些通知的编号都在这个会话的写出记录里的，也不发。其中有一条不在写出记录里的，照常发，编号照常取。这时保存的地址、`queried_at` 和这些通知在一个短的只读事务里读出，写出记录在内存里，读出之后核对；唤醒发往这时保存的地址，`Send` 在事务之外调用。`delivered_at` 不参与这个判断。
- 文本带编号。发送之前的判断保证编号比上一条发送成功的唤醒更大，所以同一次运行里相邻两条不会相同。服务重启之后，内存里没有上一条唤醒，启动或登记成功时补发的一条可能和重启之前的最后一条相同；两条相隔不到 30 秒时会话一侧丢弃后一条，而 `Send` 照样成功。这条唤醒得不到确认，按[唤醒失效](#唤醒失效)判为失效，由轮询补上，这一点接受。
- 发送失败不重试，写日志，由轮询补上。`Send` 的结果按[地址失效和恢复](#地址失效和恢复)第 2 条分四种处理：`ErrNotFound` 和 `ErrNotVisible` 判地址失效；`ErrInboxUnwritable` 和其他错误，包括 `ErrNotRegistered`，不判地址失效，按[唤醒失效](#唤醒失效)立即判 peers 唤醒失效。
- 唤醒失效的会话照常发唤醒，见[唤醒失效](#唤醒失效)。

会话有有效的订阅时，订阅没有写出的通知因此都在至多一个合并周期之后经 peers 唤醒，例如：不带游标打开时计数之后、定起点之前提交的，恢复或重建之后带旧游标重新订阅时不推送的，启动补发晚于客户端重新订阅时停机之前提交的，截断、`maxAge` 越过和因过大跳过的，`Match` 因读取出错而由 speed 重试期间的（[筛选和事件](#筛选和事件)）。会话没有可用的 peers 地址或者 peers 不可用的，这些通知由轮询取回，周期按应答的 `wake`。写出回报的写事务失败、`delivered_at` 留空的，通知照样在写出记录里，照常不发。

写出记录只留 5 分钟内写出的编号，更早写出的通知不再免发，照常判断：会话在它们保存之后查询过的不发，没有查询过的经 peers 唤醒。一次未确认的写出满 5 分钟的那一刻，notify 先核对、后把它从写出记录里去掉：核对时没有相符的 `pushed` 的，订阅判为失效，这条通知和在它之后写出的通知由那一刻的补发经 peers 唤醒，见[订阅的确认和失效](#订阅的确认和失效)；会话其实已经从推送得知它们、只是还没有查询的，对已经推送过的通知多收到一次唤醒，多查询一次，通知不丢。写出记录在服务重启时是空的；它是会话计数的订阅各自写出记录的并集，一个订阅 `Close` 或被接替时，它写出的编号就离开并集，不论会话还开着别的订阅（[打开的订阅的计数](#打开的订阅的计数)）。所以服务重启之后，或者写出它们的订阅断开之后，此前写出而会话还没有查询过的通知不再免发，由启动和登记成功时的补发、[订阅结束、接替和失效时的补发](#订阅结束接替和失效时的补发)或合并到期时的判断经 peers 唤醒；会话已经从推送得知它们的，多查询一次，通知不丢。

合并的 15 秒从第一条信号算起，合并期间后到的信号离到期可能不足 15 秒。到期时订阅还没写出它带来的通知，或者 `Written` 还没收到它的，这条通知不在写出记录里，照常经 peers 唤醒，随后订阅又推出它，会话对同一条通知收到推送和 peers 唤醒各一次，多查询一次，通知不丢。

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

会话因为 peers 唤醒消息来查询时带 `woken`，服务据此确认 peers 唤醒送到了，不靠查询的时间去猜。notify 在内存里为每个会话记着最新一条唤醒的编号和发送成功的时刻，以及 5 分钟内经 peers 发给它的全部唤醒编号。计时只看最新的一条。`woken` 只与经 peers 发出的编号核对，等于订阅写出的某个编号也不确认订阅；`pushed` 只与写出记录核对，不确认 peers 唤醒。

- `Send` 出错而没有判地址失效的，即 `ErrInboxUnwritable`、`ErrNotRegistered`（服务这时没有登记到 Broker）和其他错误，见[地址失效和恢复](#地址失效和恢复)第 2 条，peers 唤醒立即判为失效（REQ-notice-060）。
- `Send` 成功之后 5 分钟内，没有收到这个会话带着 5 分钟内发给它的某个编号的 `woken` 查询，peers 唤醒判为失效（REQ-notice-046）。期间又发出新的一条，计时从新的一条重新开始，此前各条不再计时。所以先后发出 61 和 62、会话只带着 `woken=62` 来查询的，不判失效。
- 判为失效之后，会话没有有效的订阅的，`wake` 为 `false`，会话回到较短的轮询周期；有有效的订阅的，`wake` 仍为 `true`。通知照常发唤醒。服务收到一次 `woken` 等于它在 5 分钟内经 peers 发给这个会话的某个编号的查询，状态恢复，此前各条不再计时；超过 5 分钟才带回来的 `woken` 不算。不带 `woken` 的查询不能恢复它，只带 `pushed` 的也一样（REQ-notice-046、REQ-notice-060）。
- `woken` 与服务 5 分钟内经 peers 发给这个会话的编号都不相符的，忽略。

这个状态只在内存里，服务重启之后按没有失效开始。唤醒发送失败和唤醒失效都写日志并体现在 `wake` 和唤醒状态上，不另设计数。

#### 订阅的确认和失效

服务判断不了推送有没有到模型：写出回报说的是事件交给了连接并刷出，不是客户端收到。订阅比照[唤醒失效](#唤醒失效)确认，时限同为 5 分钟，所凭的参数是 `pushed`，不是 `woken`（REQ-notice-074）。计时与唤醒失效不同：唤醒失效只看最新的一条唤醒，期间发出新的一条就从新的一条重新计时；订阅的计时取自写出记录，每一次未确认的写出各自计 5 分钟：

- [写出记录](../../glossary.md)按订阅记：每个订阅的写出记录放在这个订阅自己的状态里，由它的 `Written` 记入（[写出回报](#写出回报)），留这个订阅 5 分钟内写出的通知编号、各自写出的时刻和通知的保存时刻，写出满 5 分钟的编号从记录里去掉；随这个订阅的 `Close` 一起丢掉。会话的写出记录是它计数的订阅各自写出记录的并集：接替通道已经关闭的订阅不在并集里，它写出的编号从接替提交、通道关闭那一刻起不再免发；已经 `Close` 的订阅也不在。[经 peers 发唤醒](#经-peers-发唤醒)的免发和本节的确认都看这个并集。
- 查询带的 `pushed` 等于这个会话的写出记录里某个编号的，相符，确认订阅有效；不相等的忽略，不报错。核对在[查询](#查询)第 8 步。
- 失效状态和最近一次确认按会话和标识记。最近一次确认是会话在这个标识下最近一次带相符 `pushed` 的查询的时刻，没有确认过的取无穷早。一次相符的 `pushed` 确认此前的全部写出：最近一次确认更新为这次查询的时刻。写出记录里的编号不因确认而去掉，写出满 5 分钟之前仍按[经 peers 发唤醒](#经-peers-发唤醒)免发。
- 判为失效的计时不单独保存，由会话的写出记录和最近一次确认得出。会话的写出记录里的一个编号，同时满足两条才算未确认的写出：这次写出的时刻晚于最近一次确认；这条通知的保存时刻 `created_at` 不早于最近一次确认。保存时刻早于最近一次确认的通知，确认它的那次查询已经把它交给了会话，之后再写出的，例如从较早的游标重新订阅，或者同一个会话的另一个客户端晚一步写出，不算未确认的写出，客户端按事件 ID 丢掉这个重复的事件也不会使订阅判为失效。[经 peers 发唤醒](#经-peers-发唤醒)的免发不看这两条，仍只看编号在不在写出记录里。
- 每一次未确认的写出各自计时：其中任何一次写出满 5 分钟，notify 在那一刻核对，其间没有相符的 `pushed` 的，会话在这个标识下判为失效，不等查询或信号，也不因为期间又写出新的通知而推迟。这次核对时，满 5 分钟的这次写出仍算在写出记录里，核对之后才去掉。所以写出而没有确认、会话在它们保存之后还没有查询过的通知，最迟由写出满 5 分钟那一刻的补发经 peers 唤醒。没有未确认的写出时不计时，也不判为失效：写出它的订阅结束或被接替、编号离开会话的写出记录之后，这次写出不再计时。已经判为失效的不再重复判定。先后写出 61 和 62、会话在 61 写出满 5 分钟之前只带 `pushed=62` 来查询的，不判失效；订阅 A 写出 61 之后客户端先打开订阅 B、再关闭 A 的，61 随 A 的 `Close` 离开写出记录，会话之后带回的 `pushed=61` 不相符、被忽略，61 的写出也不再计时，B 没有写出的，订阅不判为失效。
- 标识被接替时，即它的接替通道关闭时，旧标识名下的失效状态和最近一次确认作废，不看旧订阅有没有 `Close`；接替它的进程以自己的标识打开的订阅从没有失效开始。同一个标识下，会话没有计数的订阅时，失效状态清除，此后打开的订阅从没有失效开始；这时会话的写出记录为空，不计时、不判为失效。最近一次确认不随之清除，保留到这个标识被接替：这样客户端先关闭订阅、再重新打开，从较早的游标再次写出已经确认过的通知时，它们的保存时刻早于最近一次确认，不算未确认的写出。订阅断开重连、其间这个标识下计数的订阅没有全部结束的，已经判为失效的状态保留：这是同一个客户端，收到相符的 `pushed` 才恢复。
- 判为失效之后，订阅不再是有效的订阅：[经 peers 发唤醒](#经-peers-发唤醒)里对有效的订阅的合并和免发不再适用，信号照常经 peers 发；`wake` 和唤醒状态按 `peers`、`ineffective`、`none` 各行取值。订阅本身不关闭，事件照常写出，写出照常记进写出记录。判为失效的那一刻按[订阅结束、接替和失效时的补发](#订阅结束接替和失效时的补发)补发一次信号，已经写出而没有确认的通知因此经 peers 唤醒。写一条日志。
- 收到一次 `pushed` 等于写出记录里某个编号的查询，调用者标识名下判为失效的状态清除，订阅恢复为有效的订阅。超过 5 分钟才带回的 `pushed` 不算；不带 `pushed` 的查询不能确认也不能恢复订阅，只带 `woken` 的也一样，即使 `woken` 与某个写出的编号相同。
- 写出记录、失效状态和最近一次确认只在内存里，由[打开的订阅的计数](#打开的订阅的计数)所说的会话的锁保护；查询读它们算出 `wake`，不等待发送。服务重启之后写出记录为空，按没有失效开始。

订阅判为失效的原因可能是客户端不把事件交给模型，也可能是会话执行的一步超过 5 分钟、其间没有处理推送的事件。一步超过 5 分钟而判为失效的，按补发对同一条通知再经 peers 唤醒一次；此后到订阅恢复之前，订阅照常写出，信号照常经 peers 发，会话对同一条通知可能收到推送和 peers 唤醒各一次。会话处理推送的事件、带回相符的 `pushed`，订阅即恢复，后果是多查询一次，通知不丢。写出而客户端丢掉的事件同理：写出它的订阅还开着、会话的订阅有效期间，这条通知在写出记录里，不经 peers 唤醒，由会话之后的查询取回；写出它的订阅先结束的，结束时的补发使这条通知经 peers 唤醒；会话因此一直没有带回相符的 `pushed` 的，订阅判为失效，补发使这条通知经 peers 唤醒。

会话不按 [skill](design-skill.md) 把 peers 唤醒消息里的编号写进 `pushed`，而订阅已经判为失效、照常写出了这条通知的，这个编号在写出记录里，订阅由此恢复为有效的订阅；客户端不把事件交给模型的，此后订阅写出的通知不经 peers 唤醒，要等订阅再一次判为失效、补发之后才经 peers 唤醒，延误至多 5 分钟，通知不丢。

#### 订阅结束、接替和失效时的补发

下列每一种情形发生时，notify 给会话补发一次信号（REQ-notice-073）：会话的一个计数的订阅结束（`Close`）；会话的一个标识被接替，即它的接替通道关闭，这个标识下的订阅合起来补发一次；会话的订阅判为失效。会话从有有效的订阅变为没有是其中的特例，不另作触发。补发在情形发生的那一刻交出，不等查询或信号：订阅结束和接替由[打开的订阅的计数](#打开的订阅的计数)得知，判为失效由[订阅的确认和失效](#订阅的确认和失效)的计时得知。

补发的信号编号取发给它、保存时刻不早于它的 `queried_at` 的通知里最大的，`queried_at` 为空的取发给它的全部；没有这样的通知不发。它与提交之后的信号一样处理：这一刻有进行中的合并还没到期的，并入这次合并，到期时按[经 peers 发唤醒](#经-peers-发唤醒)判断；没有进行中的合并、会话还有有效的订阅的，开始一次 15 秒的合并；会话没有有效的订阅的，立即照常做发送之前的判断，不看写出记录。

补发的是一个内部信号，不是一条唤醒消息。它照常经过发送之前的判断和 15 秒限频：发给这个会话、编号比上一条发送成功的唤醒更大的通知一条也没有的，不发；15 秒内的信号合并成一条。所以多补发一次不会多发唤醒：会话的两个订阅先后结束、计数由 2 变 1 再变 0 的，第二次补发时没有比上一条唤醒更新的通知就不发，同一条通知不会因为两次补发收到两条 peers 唤醒。

订阅写出了的通知不经 peers 唤醒，写出又不等于会话已经取走。写出它们的订阅结束、被接替或判为失效之后，这些通知不再免发，由这次补发经 peers 唤醒，会话在它们保存之后查询过的，发送之前的判断不发。订阅断开重连的，旧订阅写出而没有确认的通知在旧订阅结束那一刻离开写出记录，不再计时，由这次补发经 peers 唤醒，不等 5 分钟。接替之后，接替它的进程由这次补发经 peers 唤醒，唤醒发往它上报的地址。

#### 唤醒状态

`ReadStates` 的 `Wake` 和 [dashboard](design-dashboard.md) 的 `sessions[].wake` 取同一个值，是下表的取值之一，按表中的次序取第一个成立的：

| 取值 | 条件 | `wake` | 怎样离开 |
|---|---|---|---|
| `subscription` | 会话有有效的订阅 | `true` | 计数的订阅全部关闭、标识被接替，或者订阅判为失效 |
| `peers` | peers 启用，服务已经登记到 Broker，会话保存了地址而且地址没有判为失效，peers 唤醒没有判为失效 | `true` | 服务与 Broker 断开，地址判为失效，或者唤醒判为失效 |
| `ineffective` | peers 启用，会话保存了地址而且地址没有判为失效，但服务没有登记到 Broker，或者 peers 唤醒判为失效 | `false` | 服务重新登记成功而且唤醒没有判为失效；或者收到相符的 `woken` 而且服务已经登记 |
| `none` | 其余：peers 关闭，会话没有保存地址，或者地址判为失效 | `false` | peers 关闭的，把 `peers.enabled` 设为 `true` 并重启服务；peers 启用的，会话上报了地址或者上报了别的地址，或者判为失效的地址出现在列出的专用话题里 |

订阅判为失效、关闭或者标识被接替的会话按 `peers`、`ineffective`、`none` 各行取值；这时唤醒状态由 `subscription` 变为其中之一，不表示客户端出了故障。服务没有登记到 Broker 时不发唤醒，会话从 `ineffective` 回到 `peers` 不需要 `woken`；发送返回 `ErrNotRegistered` 而判为唤醒失效的，要等登记成功之后发出的下一条唤醒，会话带着它的编号查询之后才恢复；会话这时有查询之后新增的通知的，这一条由登记成功时补发的信号带来，没有的，由下一条发给它的通知带来。

### 已经结束的异常

`anomaly` 通知的 `closed_anomalies` 在读取时算出：`anomalies` 里此刻已经不在清单上开着的编号，包括自行消失的和已经说明原因的（REQ-notice-048）。查询在读通知的同一个事务里调用 `AnomalyStates.Closed`，清单里查不到的编号不列入；还没有经 `SetAnomalyStates` 设置实现时不调用，`closed_anomalies` 省略。已保存的正文和 `data` 不变；同一时刻读取的接收者得到相同的结果，先后读取的可能不同，因为其间可能有异常消失或者说明了原因。

### 移交时重发未读通知

`HandOver` 在 `session` 的写事务里执行（[ADR-session-handover](../../adr/adr-session-handover.md)）。

`to` 不为零时：

1. 读 `from` 的已读位置，没有 `notify_reads` 行的算 0。
2. 按编号从小到大取出发给 `from`、编号大于这个位置、接收者里没有 `to` 的通知。
3. 每条照原样作为新通知发给 `to`，名单只有 `to`：`event`、`project`、`item`、`at`、正文照抄，异常通知照抄 `anomalies`，带 train 元数据的和带 `delayed` 的照抄；另记 `handed_over`，写 `from` 的编号和原来的编号。经与 `Publish` 相同的路径保存，编号取流 `notify.notifications` 的新位置，所以大于库里已有的全部编号，次序与原来相同。
4. 填 `Notifications` 为重发的条数。

不改任何会话的已读位置和交出位置，不改原来的通知和名单。原来的通知仍属于 `from`，随它的记录一起留在库里，直到过保留期。`data` 里存原会话的编号，读取时换成名字（[架构不变量](../architecture.md#架构不变量)第 8 条）；`from` 的记录已经注销，名字照旧显示。

`to` 的编号为零时什么都不写，`Unread` 填编号大于 `from` 的已读位置的通知数，这些通知不再发给任何会话。

重发的通知提交之后与其他通知一样触发信号，经唤醒通道让 `to` 来读。

### 保留

通知从保存的时刻起保留一段时间，由 [host](design-host.md) 的配置 `notify.retention` 给出。每小时删除一次过期的通知和名单。流 `notify.notifications` 声明同样的保留期，日志项由 `changelog.db` 按它自己的周期清理。编号不复用，删除不影响递增。`notify_reads` 不随之删除。带着过期编号来的会话，`after` 不大于交出位置的照常采用，得到还保留着的全部通知，不带 `reset`；更早的已经不能取得，由它查询账和异常得知现状。

两边的清理时刻错开，各自处理：日志项已清理而行还在的，`notify.events` 只读表，照常返回；行已删除而日志项还在的，订阅的筛选读不到行，跳过这个日志项。

### 离线会话的提问

模块选项 `OfflineAfter` 为零时不装配这项后台工作，不提问；缺省 30 分钟只在 host 的配置 `session.offline-after` 里，与 session 的离线标记用同一个值。

后台工作每分钟一轮，只读和写分开：

1. 在只读事务里读出全部会话；有离线的会话时，再读出没结束的条目（owner 的和 assignee 的）、开着的等待记录和未读通知数，按下面的提问条件筛出离线会话；然后用一次读取取得关于会话的问题，即全部没有结果的问题，以及结果时刻不早于筛出的会话里最早的 `OfflineSince`（一个都没有筛出的取当前时刻）的问题；由此定下要问的会话和要结掉的问题。
2. 有要问的、而且 peers 已经装配并登记到 Broker 的，在事务之外调用一次 `Members`。
3. 在写事务里重新核对第 1 步的条件，再提出和结掉。

提问条件：会话标为离线、没有注销，名下有没结束的条目、它登记的开着的等待记录或未读通知，有开着的等待记录在等它答复（`waited_session` 是它），或者最近 7 天登记过名字或记过账；记账要经调用，所以最近一次成功调用在 7 天之前的会话不再读记账的时刻，`LastCallAt` 为空的照常读；`last_call_at` 由后台每分钟成批写入、模块停止时补写，而记账立即提交，服务崩溃时两者差得更多，所以这一条按保存间隔近似，只影响恰在 7 天边界上的会话；这段离线里还没有问过，即没有一条提出时刻不早于它的 `OfflineSince` 的问题。所以每段离线最多问一次：服务重启不改变这一点，用户答复了会回来之后，会话回来又再离线之前也不再问。这个条件不同于 [dashboard](design-dashboard.md) 收录会话的条件：例如离线会话名下只有未读通知，它登记的等待记录都挂在条目上，或者只有别的会话在等它答复，Dashboard 不因此收录它，这里照样问。问题挂在会话的默认项目；没有默认项目的，挂在它名下第一个没结束的条目的项目；都没有的不问。

要结掉的问题：有一条没有结果的问题，而会话已经不再离线，`resolution` 写它最近一次成功调用的时刻；或者会话已经注销，`resolution` 写注销的时刻、执行的会话和移交给了谁。会话回来之后又离线，没有结果的问题的提出时刻早于这段离线的 `OfflineSince` 的，同样按回来结掉；它符合提问条件的，同一轮再为这段离线提出新的问题。每个会话同时只有一条没有结果的问题，所以写事务里先结掉旧的，再提新的。

问题由服务用英文生成，不写会话标识和 peers 地址的原文。`question` 写会话从什么时刻起没有调用 devflow、标为离线，它会不会回来，不会的话工作要不要移交、交给哪个会话。`context` 写最近一次成功调用的时刻（升级之前的写不知道），名下没结束的条目（owner 的和 assignee 的各多少，列出前几个的 issue 号和标题），开着的等待记录分两项写：它登记的条数，以及在等它答复的条数（`waited_session` 是它）；再写未读通知数，以及 peers 地址的状态：

| 状态 | 条件 | 写法 |
|---|---|---|
| 够得着 | 保存的地址在专用话题的成员里 | 它的 peers 适配器还连着，进程可能只是卡住，不一定已经退出 |
| 够不着 | 服务已经登记到 Broker，而保存的地址不在成员里，或者没有保存地址 | 够不着 |
| 不知道 | 没有装配 peers、服务没有登记到 Broker，或者列话题失败 | 不知道 |

`context` 是 Markdown：上面每一项事实各写成一个 `- ` 列表项；空一行，接一段候选说明，没有候选会话时在冒号后写 `none`；有候选会话时再空一行，接候选会话的 `- ` 列表。这样渲染出来每项事实、每个候选会话各占一行（[账上文字的格式](design-ledger.md#账上文字的格式)）。服务自己写的问题不受字数上限约束。

`options` 有 `It will come back`；候选的接收会话每个一项，`It will not come back; hand its work over to <名字>`；不论名下有没有没结束的东西，最后都加上 `It will not come back; retire it without a hand-over`。候选的接收会话是默认项目与它相同、没有注销、没有标为离线的会话，各附名下没结束的条目里是 owner 的和是 assignee 的各多少。`recommendation` 留空，服务分不出会话会不会回来。

问题不通知任何会话：提出人为空，结果的通知名单为空；记下答复的会话就是执行答复的会话。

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
| 启动时流的 `Latest` 大于 0 而小于 M | 启动失败，错误写明 M 和 `Latest` 两个值，流不改动，见[接续](#接续) |
| 启动时读 `Latest` 或调用 `StartAfter` 出错 | 启动失败 |
| `Append` 出错，包括调用方的事务不在 `changelog.db` 的连接池上 | `Publish` 返回错误，调用方的事务撤销；处理器按处理失败重试 |
| `after` 大于交出位置 | 不采用，从已读位置之后返回，应答带 `reset: true`，见[查询](#查询) |
| `peers` 关闭 | peers 通道不生效；会话没有有效的订阅时 `wake` 为 `false`，有有效的订阅时仍为 `true`；通知照常产生和查询。没有有效的订阅的会话唤醒状态都是 `none`，保存过地址的也一样 |
| `peers` 启用，而本机没有 Broker、连不上、版本对不上 | peers 通道不生效；会话没有有效的订阅时 `wake` 为 `false`，有有效的订阅时仍为 `true`；通知照常产生和查询（REQ-notice-047）。没有有效的订阅、保存了有效地址而服务没有登记的会话，唤醒状态是 `ineffective` |
| `Send` 返回 `ErrNotFound` 或 `ErrNotVisible` | 写日志，不重试；地址判为失效，不再经 peers 唤醒这个会话；会话没有有效的订阅时唤醒状态是 `none`。会话下一次查询时按[地址失效和恢复](#地址失效和恢复)第 8 条核对：保存的地址已经换成另一个的恢复；地址没换，服务已经登记到 Broker、这一分钟里还没有列过专用话题的当场列出，地址在里面的恢复。其余的失效状态不变：服务已经登记到 Broker 的，应答带 `report_peers_address: true`，会话重新上报并加入之后，上报的是另一个地址的在下一次查询时恢复，地址没换的等此后第一次列出专用话题看到它时恢复，查询触发的列出每分钟最多一次；服务没有登记的，应答不带 `report_peers_address`，登记成功之后由第 4 条重新判断 |
| `Send` 返回 `ErrInboxUnwritable` 或其他错误，包括 `ErrNotRegistered` | 写日志，不重试，由轮询补上；地址不判失效，peers 唤醒立即判为失效；会话没有有效的订阅时 `wake` 为 `false`，唤醒状态是 `ineffective`，有有效的订阅时 `wake` 仍为 `true`；收到相符的 `woken` 才恢复 |
| 服务登记成功之后列出专用话题，保存的地址不在列表里 | 地址判为失效，此后与 `Send` 返回 `ErrNotFound` 时相同 |
| 唤醒发送成功之后 5 分钟没有相符的 `woken` 查询 | peers 唤醒判为失效；会话没有有效的订阅时 `wake` 变为 `false`，唤醒状态是 `ineffective`，有有效的订阅时 `wake` 仍为 `true`；之后照常发唤醒；收到相符的 `woken` 才恢复，带 `pushed` 的查询不恢复它 |
| 订阅的一次未确认的写出满 5 分钟，其间没有相符的 `pushed` 查询 | 订阅判为失效，不关闭，事件照常写出；当即补发一次信号；`wake` 和唤醒状态按 peers 的情况取 `peers`、`ineffective` 或 `none`，信号照常经 peers 发；收到相符的 `pushed` 才恢复，带 `woken` 的查询不恢复它 |
| 被接替的标识打开订阅 | 守卫答 410，打开被拒，-32024，`error.data.reason` 为 `urn:devflow:taken-over` |
| 订阅期间标识被接替 | 订阅立即以 `terminated` -32024 结束，`reason` 同上；接替它的进程由补发经 peers 唤醒 |
| 守卫答 500 | 打开时拒绝，-32603；订阅期间记一行 Warn，订阅继续，不匹配被接替的标识的日志项，下一次照常核对 |
| 打开时接替通道已经关闭，或认定调用者失败 | 打开失败，-32603；客户端重开时由守卫答 410 或 401 |
| 筛选时 `Data.recipients` 解码失败，或通知行已按保留期删除 | 不匹配，跳过这个日志项；解码失败的记一条错误日志，写明位置 |
| 筛选时读通知的事务、取会话名或读异常状态出错 | `Match` 把错误返回给 speed，每次失败记一条错误日志；订阅打开之后，speed 按退避重试这次读取，不跳过这个日志项，不推进游标，故障消除之后这条通知照常推送，恰好一次；其间它不在写出记录里，在合并到期时经 peers 唤醒。带游标打开时第一页读取出错的，打开失败，客户端得到 -32603，这个订阅的 `Close` 照常补发 |
| 写出回报的写事务失败 | 记一条 Warn，`delivered_at` 留空，之后由查询写入；写出记录已经先记下，不撤回 |
| 写出回报中单个事件的 ID 或游标解析失败 | 记一条 Warn，写明事件 ID 和游标，跳过这个事件，其余有效事件照常处理；不写这个事件的 `delivered_at`，不记样本 |
| `Close` 之后到达的写出回报 | 记一条 Warn，忽略；不记写出记录，不写 `delivered_at`，不记样本 |
| 离线会话的提问列专用话题失败 | 记一条 Warn，问题照常提出，peers 地址的状态写不知道 |
| 离线会话的提问一轮里读取或写入出错 | 这一轮不提出也不结掉任何问题，写事务已经开始的整个撤销；后台工作记一条错误日志，不立即重试，下一分钟的一轮从头再做 |

`notify.events` 只改变本会话的已读位置、交出位置和查询时间，返回的通知的 `delivered_at`，以及内存里的唤醒和订阅的确认，可以随意重复调用：带同一个采用的 `after` 再来，得到同样的通知；带同一个不采用的 `after` 再来，结果见[查询](#查询)第 4 步。

## 并发与事务边界

- 处理变化的执行者只有一个。保存通知、保存名单、推进 issue 的位置和前移处理位置在同一个事务里；搁置一条变化和前移处理位置在同一个事务里。
- `Publish` 使用调用方的事务，向流追加日志项、保存通知和名单与异常标为已通知一起提交或一起撤销。调用方的事务是 `internal/dbtx` 的写事务，所以 `Append` 认得出它所在的连接池。SQLite 同时只有一个写事务，所以两次保存不会取到同一个位置。
- 每次查询用一个短的写事务：识别调用者、读 `notify_reads`、读通知、更新 `acked`、`offered` 和 `queried_at`、写 `delivered_at`、读异常的状态在一起。同一个会话同时查询几次时依次执行，`acked` 和 `offered` 只增不减，结果与先后无关。交付时延的样本在事务提交之后记录。
- 发信号的执行者只有一个，在 `Changed` 上等待，读已经提交的通知，不在任何写事务里发出信号或者调用 peers。
- `HandOver` 使用调用方的事务，与 `Publish` 相同：重发的通知和名单随移交的事务一起提交或一起撤销。
- 守卫 `notify.state` 用一个只读事务，不写任何表。
- 订阅的打开先取接替通道、后在一个只读事务里认定调用者；`Match` 在适配器的事务结束之后，用自己的只读事务读通知和名单，读取出错时把错误返回给 speed 重试。
- 订阅的状态在 `Open` 里建立，在 `Close` 里释放，不挂在 `Open` 收到的上下文上；`Close` 在这个订阅每一次 `Written` 返回之后才调用。
- `Written` 先把编号记进这个订阅的写出记录，再开一个写事务写 `delivered_at`，样本在提交之后记录；写事务失败不撤回写出记录。
- 打开的订阅的表、每个订阅的写出记录、按会话和标识记的失效状态和最近一次确认在内存里，由会话的同一把锁保护：`Close` 和接替通道关闭的处理、`Written` 记写出记录、查询核对 `pushed` 和更新最近一次确认、判为失效的核对和发送之前的判断读写出记录都在这把锁里做，所以判为失效的核对看到的写出记录和最近一次确认与接替、`Close` 的处理不交错。查询读写出记录核对 `pushed`、算出 `wake`，不等待发送。
- Migrate 阶段补建 `notify_reads` 的行用一个写事务：读记号、经 session 的 `All` 读会话、建行或提高 `offered`、删去记号在一起，中途失败的整个撤销。
- Migrate 阶段接续流用一个 `dbtx.Write` 的写事务：读 `Latest` 和调用 `StartAfter` 在一起；`StartAfter` 与另一个事务里的 `Append` 在同一个流上依次执行。
- Migrate 阶段补建每个 issue 的评论位置用一个写事务：读待补的记号、经 `external.CommentedIssues` 读 issue、建行和删去记号在一起，中途失败的整个撤销，下一次启动重来。
- Migrate 阶段写 `train` 的初始处理位置用一个写事务：`notify_positions` 里没有 `train` 一行时，读 `SourceBounds` 给出的最新编号并写入；已有这一行的不动。
- 唤醒状态、地址和 peers 唤醒的失效状态、出现过的记录在内存里，由各自的锁保护；查询读它们算出 `wake` 和 `report_peers_address`，不等待发送。查询只在会话的地址判为失效、保存的地址与判为失效的相同、服务已经登记到 Broker、而且这一分钟还没有列过时，在写事务提交之后等一次列出专用话题，用查询请求的 context 调用 `Members`；列出出错的，失效状态不变。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 处理账的变化和外部变化，得出名单 | 已实现 | `internal/notify/processor.go`、`internal/notify/recipients` |
| 保存通知和名单 | 已实现 | `internal/notify/publish.go` |
| 通知编号取流 `notify.notifications` 的位置，升级时接续 | 已实现 | `internal/notify/module.go`、`internal/notify/publish.go`、`internal/notify/stored.go`、`internal/notify/migrate.go`、`internal/notify/processor.go`、`internal/notify/shelve.go`、`internal/notify/wake.go` |
| 通知表的保留期 | 已实现 | `internal/notify/retention.go` |
| 离线会话的提问 | 已实现 | `internal/notify/session_question.go`、`internal/notify/module.go`、`internal/notify/service.go` |
| 流 `notify.notifications` 的保留期 | 已实现 | `internal/notify/module.go` |
| 升级的迁移：重建 `notify_positions`，`notify_reads`、`notify_shelved` 和 `notify_issue_marks`，Migrate 阶段补建每个 issue 的评论位置 | 已实现 | `internal/notify/migrate.go`、`internal/notify/module.go`、`internal/notify/migrations/sqlite/0002_notify_positions_shelved.sql`、`0003_notify_issue_marks.sql`、`0004_notify_reads.sql` |
| 建立 `notify_reads` 的迁移之后新增的迁移：`notify_reads` 加列 `acked`、`offered` 并写入升级的记号，`notification_recipients` 加列 `delivered_at`，Migrate 阶段补建每个会话的 `notify_reads` 行 | 已实现 | `internal/notify/migrations/sqlite/0005_notify_read_positions.sql`、`internal/notify/migrate_reads.go`、`internal/notify/module.go`、`internal/notify/migrate_test.go`、`internal/notify/module_test.go` |
| train 事件作为第三个来源和 train 通知 | 已实现 | `internal/notify/processor.go`、`internal/notify/handle_train.go`、`internal/notify/train_source.go`、`internal/notify/recipients/train.go`、`internal/notify/recipients/train_text.go` |
| 提交窗口交接时的授予通知（`submit-window-granted`） | 已实现 | `internal/notify/recipients/events.go`、`internal/notify/recipients/train.go`、`internal/notify/recipients/train_text.go`、`internal/notify/handle_train.go`、`internal/notify/publish.go`；测试 `internal/notify/recipients/train_test.go`（`TestTrainEventNames`、`TestFromTrainMapping`、`TestFromTrainPayloadDecode`）、`internal/notify/recipients/train_text_test.go`（`TestTrainTextSubmitWindowGranted`）、`internal/notify/handle_train_test.go`（`TestHandleTrainNotifications`）、`internal/notify/publish_test.go`（`TestPublishAcceptsEveryEvent`、`TestPublishAcceptsTrainNotifications`）、`internal/notify/train_integration_test.go`（`TestTrainNotificationIntegration`） |
| 按处理次序判断评论的条目是否已经登记，`issue-comments-before` | 已实现 | `internal/notify/comments.go`、`internal/notify/handle.go`、`internal/notify/migrate.go`、`internal/notify/recipients`、`internal/notify/publish.go`、`internal/notify/migrations/sqlite/0003_notify_issue_marks.sql` |
| 移交时重发未读通知（`HandOver`）和 `handed_over` | 已实现 | `internal/notify/handover.go`、`internal/notify/types.go`、`internal/notify/service.go`、`internal/notify/stored.go`、`internal/notify/publish.go`、`internal/notify/page.go`、`internal/notify/event_payload.go`、`internal/notify/openapi/notify_events.json`、`internal/notify/openapi/notify_event_payload.json` |
| 搁置 | 已实现 | `internal/notify/processor.go`、`internal/notify/shelve.go`、`internal/notify/publish.go` |
| `notify.events` 和最近一次查询的时间 | 已实现 | `internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/readstate.go`、`internal/notify/migrations/sqlite/0004_notify_reads.sql` |
| `notify.events` 的 `pushed` 确认：`pushed` 只接受正整数，不改变返回的通知、`last`、`more`、`reset`、`acked`、`offered` 和 `queried_at`；查询在会话锁内用订阅写出记录的并集核对 `pushed`，相符时把最近一次确认更新为查询时刻并清除这个标识的失效状态，不相符的忽略且不报错；`woken` 和 `pushed` 各自核对，`woken` 不确认或恢复订阅，`pushed` 不确认 peers 唤醒 | 已实现 | `internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/types.go`、`internal/notify/subscription_wake_state.go`、`internal/notify/openapi/notify_events.json`；测试 `internal/notify/events_test.go`、`internal/notify/subscription_wake_query_test.go`（`TestSubscriptionWakeQueryPushedValidation`、`TestSubscriptionWakeQueryPushedPreservesResponse`、`TestSubscriptionWakePushed`、`TestSubscriptionWakeQueryPushedBodyBytes`）、`internal/notify/subscription_wake_state_test.go`（`TestSubscriptionWakeConfirmMatching`、`TestSubscriptionWakeConfirmBoundary`、`TestSubscriptionWakeConfirmOldWriteAfterConfirm`）、`internal/testkit/l2/contract/notify_events_test.go`（`TestNotifyEventsPushedToolSchemaAndOpenAPI`、`TestNotifyEventsPushedMCPAndHTTPContract`）、`internal/testkit/l2/notices/subscription_wake_test.go`（`TestNotifySubscriptionWakePushed*`、`TestNotifySubscriptionWakeInvalidArgumentsKeepState`） |
| 已读位置、交出位置和 `reset` | 已实现 | `internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/page.go`、`internal/notify/readstate.go`、`internal/notify/read_positions_test.go`、`internal/testkit/notify_read_positions_test.go` |
| 提交之后的信号和经 peers 唤醒 | 已实现 | `internal/notify/wake.go`、`internal/notify/wake_send.go`、`internal/notify/wake_state.go`、`internal/notify/wake_address.go`、`internal/notify/wake_registration.go`、`internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/readstate.go` |
| 交付时延：`delivered_at` 和 `devflow_notification_delivery_seconds` | 已实现 | `internal/notify/delivery.go`、`internal/notify/events.go`、`internal/metrics/catalog.go`、`internal/observe/metrics_collect.go` |
| 守卫 `notify.state` 的路由、只读检查和 OpenAPI 片段 | 已实现 | `internal/notify/state.go`、`internal/notify/module.go`、`internal/notify/openapi/notify_state.json` |
| `notify.event` 订阅：在 `Resources` 声明事件类型，在 Init 中可选登记 `events.Registry` 来源，`Open` 认出订阅会话并拒绝未登记或已接替的标识，`Match` 按接收者名单和接替通道筛选并渲染通知，事件 ID 由通知编号和通知保存时刻的 UTC Unix 纳秒组成，载荷编码超过 16 KiB 时裁剪并标 `details_omitted`，按表项和接替通道计算打开的订阅计数并在 `Close` 释放 | 已实现 | `internal/notify/event.go`、`internal/notify/event_payload.go`、`internal/notify/payload_trim.go`、`internal/notify/match.go`、`internal/notify/subscription.go`、`internal/notify/page.go`、`internal/notify/module.go`、`internal/notify/openapi/notify_event_payload.json` |
| 订阅的 `Recheck`、`Written`、`Close` 和写出记录：`Recheck` 交出接替通道，通道关闭后交出一次，此后交出 nil；每个订阅按 5 分钟保留窗口记录写出的通知编号、写出时刻和通知的保存时刻，事件 ID 与游标解析失败的单个事件记日志跳过，会话并集只取仍在打开表中、未 `Close` 且接替通道未关闭的订阅，不同订阅写出同一编号取 `WrittenAt` 较晚的一条；接替通道关闭时从计数和会话并集去掉该订阅；`Close` 丢弃该订阅的写出记录、移除表项、停止等待并释放接替通道；`Written` 先记写出记录，再用同一次回报取到的时刻写 `notification_recipients.delivered_at` 并在提交后记 `channel="subscription"` 的 `devflow_notification_delivery_seconds` 样本，写事务失败保留记录且不采样，`Close` 后到达的 `Written` 失效；状态不挂在 `Open` 上下文上 | 已实现 | `internal/notify/subscription.go`、`internal/notify/subscription_recheck.go`、`internal/notify/subscription_written.go`、`internal/notify/subscription_delivery.go`、`internal/notify/delivery.go` |
| 订阅的确认和失效，按写出记录免发 peers 唤醒，订阅结束、接替和失效时的补发 | 已实现 | `internal/notify/subscription_wake_state.go`、`internal/notify/subscription_wake_send.go`、`internal/notify/subscription_backfill.go`、`internal/notify/wake_send.go`、`internal/notify/wake.go`、`internal/notify/subscription.go`、`internal/notify/events.go`、`internal/notify/query.go`、`internal/notify/module.go`、`internal/notify/service.go`；测试 `internal/notify/subscription_wake_state_test.go`、`internal/notify/subscription_wake_send_test.go`、`internal/notify/subscription_backfill_test.go`、`internal/notify/subscription_wake_query_test.go`、`internal/testkit/scenarios/notices/subscription_wake_test.go`（`TestNotifySubscriptionWake*`）、`internal/testkit/l2/notices/subscription_wake_test.go`（`TestNotifySubscriptionWakePushed*`） |
| `closed_anomalies` | 已实现 | `internal/notify/anomaly.go`、`internal/notify/service.go`、`internal/notify/page.go`、`internal/reconcile/closed.go`、`internal/host/latebind.go` |
| `ReadStates` 的最近一次查询时间和 `Shelved` | 已实现 | `internal/notify/readstate.go`、`internal/notify/shelve.go`、`internal/notify/readstate_test.go`、`internal/notify/shelve_test.go` |
| `ReadStates` 的未读和未交出 | 已实现 | `internal/notify/readstate.go`、`internal/notify/readstate_test.go`、`internal/testkit/notify_harness_test.go` |
| `ReadStates` 的唤醒状态投影 | 已实现 | `internal/notify/readstate.go`、`internal/notify/wake_state.go`、`internal/notify/subscription_wake_state.go`、`internal/notify/types.go`、`internal/notify/events.go`、`internal/notify/query.go`；测试 `internal/notify/readstate_test.go`（`TestReadStatesWakeSubscription`）、`internal/notify/subscription_wake_query_test.go`（`TestSubscriptionWakeReadStates`、`TestSubscriptionWakeQueryWake`）、`internal/notify/wake_state_test.go`、`internal/notify/subscription_wake_state_test.go`、`internal/testkit/l2/dashboard/subscription_wake_test.go` |

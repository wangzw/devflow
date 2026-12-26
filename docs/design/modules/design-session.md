# session 模块

`session` 回答一个问题：这次调用是哪个[会话](../../glossary.md)发出的，指哪个项目。它在 [external](design-external.md) 和 [peers](design-peers.md) 之上、[ledger](design-ledger.md) 之下，保存会话的名字、当前的标识和会话上报的 peers（[REF-peers](../../references.md)）地址，提供登记和改名两个工具，并让其他模块得到调用者。它不保存条目由谁负责，也不知道会话是 architect 还是 engineer。心智模型是：编号代表会话，名字可以改，标识每次启动都换；按用户的答复，离线会话的责任可以移交给另一个会话，记录随之注销；会话也可以在用户安排的主动退出前注销自己。

## 核心概念

会话与服务之间没有长期的连接，每次工具调用都是独立的请求。启动脚本给每次启动的会话一个新的标识，会话的每个请求都带着它；会话启动之后登记一次名字，同时写明自己所在的目录和项目，服务核对之后，把标识对应到一条会话记录（[ADR-session-key-and-name](../../adr/adr-session-key-and-name.md)）。

账和通知里保存会话记录的编号。会话退出再恢复时标识变了，用原来的名字登记就接回同一个编号，负责的条目和没收到的通知都还在。改名只改这一条记录里的名字，以前的记录随之显示新名字。

会话意外退出之后可能不回来，只有用户知道。用户答复一个离线的会话不回来、要交给另一个会话时，执行答复的会话调用 `session.handover`：离线会话现在的责任，即条目的 owner 和单元的 assignee、开着的等待记录、没读的通知，转给用户指定的会话，它登记过的事件、决策和待定事项仍算在它名下，它的记录随之注销。不回来而且名下没有没结束的东西的，用户答复不移交，调用 `session.retire` 只注销。注销这个工具还可以由会话在用户安排的主动退出前对自己调用，只要名下没有没结束的东西，此时不要求它已经标为离线；注销别的在线会话仍被拒绝，移交时交出自己仍被拒绝。注销的记录不能再登记、接回、移交或注销，名字不能再用，原标识之后一律答 `taken-over`。移交或注销别的会话时，服务只核对它已经标为离线、之后没有再调用过服务，不判断它会不会回来；意外退出照旧等满离线时限标为离线、由服务问用户（[ADR-session-handover](../../adr/adr-session-handover.md)，REQ-session-030、REQ-session-031、REQ-session-032）。

移交不同于合并。合并把一条记录的全部编号改成另一条的，以前登记的事从此显示另一个名字；移交不改任何已经登记的事的登记人，只改现在谁负责。两条记录仍是两条，原记录注销之后名字照旧显示在历史里。

## 职责

- 从请求头读出标识，会话不需要在参数里写自己是谁（REQ-session-001）。
- 用标识找到会话，没有标识、没有登记或者已被接替的，返回能区分的错误。
- 登记名字：建立新会话，或者让新的标识接回已有的会话。
- 核对会话登记时写的目录、项目和名字，互相对不上的拒绝（REQ-session-019、REQ-session-020）。
- 改名，包括退出之后换了名字再启动的情况。
- 保存会话在登记和改名时上报的 peers 地址，按[写入规则](#peers-地址)覆盖、保持或清空，经 `PeersAddress` 和 `PeersAddresses` 交给 [notify](design-notify.md) [唤醒](../../glossary.md)会话（[ADR-peers-wake](../../adr/adr-peers-wake.md)，REQ-session-022、REQ-session-023、REQ-session-024、REQ-session-025）。
- 服务有[专用话题](../../glossary.md)时，即装配了 `peers` 而且话题名可用，在登记和改名的应答里返回它的名字（REQ-session-026）。
- 记下每个标识最近一次成功调用的时刻，由此判断会话是否[在线](../../glossary.md)。另按会话记录持久保存最近一次成功调用的时刻，满离线时限没有成功调用的标为[离线](../../glossary.md)，再次成功调用时清掉标记（REQ-session-033）。
- 判断重名：先登记的会话在线，而后来的没有写明接替，就拒绝后来的；否则由后来的接替。
- 给出一次调用默认指哪个项目，并把会话所在的克隆交给 `external` 记入项目（REQ-operations-012）。
- 在编号和名字之间转换，供其他模块保存和显示。
- 认出[注销](../../glossary.md)的记录：拒绝用它的标识调用、用它的名字登记和改名；给出编号对应的接手会话（`CurrentOf`），供其他模块改投（REQ-session-029）。
- 由标识找到会话，已被接替的标识也算，供 [telemetry](design-telemetry.md) 把遥测归到会话名下（REQ-telemetry-002）。
- 按用户的答复移交和注销离线的会话，以及会话主动退出时注销自己：在一个写事务里核对、注销原记录，并依次调用 ledger 和 notify 装配进来的[移交步骤](#进程内接口)，提交之后做各步骤交回的后续处理（REQ-session-030、REQ-session-031、REQ-session-032）。
- 为每个标识提供接替通道，标识被替换的那次登记或改名提交之后立即关闭它，供 [notify](design-notify.md) 结束被接替的标识上的订阅（REQ-notice-071）。
- 为每次工具调用写一条日志，含会话名、项目、工具名（speed 的 operation ID）、状态码和错误码；订阅的守卫重放不写日志，也不算调用。

### 非职责

- 生成标识，让会话启动之后自动登记，由启动脚本完成，见 [skill](design-skill.md)（REQ-session-015、REQ-session-016、REQ-session-017）。
- 发现用户在界面上改了名字，由会话在处理收到的通知之前核对，见 [skill](design-skill.md)（REQ-session-018）。
- 判断同名的两个会话是不是同一个会话重新启动，由会话问用户，见 [skill](design-skill.md)（REQ-workflow-040）。
- 读出会话自己的 peers 地址、加入专用话题，由会话按 [skill](design-skill.md) 完成。
- 解释 peers 地址。地址是不透明的字符串，`session` 不解析它，也不拿它和会话名比较；地址是否失效、是否唤醒，由 [notify](design-notify.md) 判断。
- 生成和保存专用话题，由 [peers](design-peers.md) 负责。
- 把还在运行的会话的个别条目交给另一个会话，由 [ledger](design-ledger.md) 负责，改名不是换人；按用户的答复移交离线会话的全部责任，由本模块发起，条目、等待记录和通知的改动由 ledger 和 notify 的移交步骤完成。
- 规定或检查名字的写法，写法不限。
- 防范本机上冒用标识的进程，见[安全边界](../architecture.md#安全边界)。

## 外部接口契约

### 请求头

请求头只有一个 `Devflow-Session`，见[调用者和项目](../architecture.md#调用者和项目)。读取的规则如下：

- 空值，以及以 `${` 开头、以 `}` 结尾的值，都按缺少处理。后一种是环境变量没有设置时 Claude Code 原样发出的写法。
- 读取请求头的中间件挂在 `api` 端点上，把读到的内容和一份可写的调用记录放进请求的上下文，不拒绝请求。MCP 的 `initialize` 和 `tools/list` 因此不需要标识，拒绝由各工具调用 `Require` 时作出。

同一个中间件在处理函数返回之后写工具调用的日志，并记下最近一次成功调用的时刻：

- 工具名取 speed 向请求上下文写入的 operation ID，在处理函数返回后用 `speedhttp.OperationOf` 读取，不由路由路径推算。MCP 工具名就是各自的 operation ID，train 的工具也按 operation ID 记录。
- 会话名优先取 `Require`、`session.register` 和 `session.rename` 成功时写进调用记录的名字；没有写下而带了会话标识的，日志按标识查出名字；标识缺失、是占位符或查不到时写“not registered”；查名字不改变在线状态。项目由 `ProjectOf` 写入，一次调用里有几次的记第一次，没有调用它的用会话的默认项目。会话标识和 peers 地址不写进日志。
- 错误码取自应答的 problem document。应答里没有错误码而状态码是 500 的，记为 `internal`。客户端在应答之前断开的另外标明。
- 只记 speed 在进程内转发的那次请求，也就是 `EntryOf` 的 `Derived` 为真的。外层的 `/mcp` 请求状态总是 200，不记。普通路由或未匹配路由的派生请求、在到达 operation 之前被中间件拒绝的请求，以及声明为空 operation ID 的派生请求，不写工具调用日志，也不记成功调用；应答、响应头和响应体以及处理函数的行为不变。写了工具没有声明的参数名的调用，在转发之前就被 speed 拒绝，不在这份日志里；请求体不符合声明的在转发之后才被拒绝，记为 `invalid-argument`。
- 写进日志的请求里，认出了会话而且应答不是错误的，算标识的一次成功调用。不论哪个工具都算，subagent 的调用也算，因为它们用同一个标识。
- speed 为 MCP 事件订阅执行的守卫重放也是带 `Derived` 标记的进程内请求。`mcp.GuardCheckOf(ctx)` 为真的请求，中间件照旧把标识写进请求上下文，`Require` 要用它，然后直接执行后续处理并返回，不写工具调用日志，不记成功调用；答复不因此改变。订阅打开时和订阅期间的定期核对因此不使会话变为在线。这是 speed 对 `GuardCheckOf` 准许的唯一用法。
- 中间件不拒绝被接替的标识。`events/stream` 和其他 MCP 传输层请求不是操作，在中间件里拒绝会使整个 MCP 连接失败；是否答 `taken-over` 由各操作认定调用者时判断，订阅的打开由 notify 的守卫 `notify.state` 判断。

### `session.register`

`POST /api/v1/session/register`，登记本会话的名字。

| 字段 | 必填 | 含义 |
|---|---|---|
| `name` | 是 | 会话在 Claude Code 里的会话名（REQ-session-002）。只检查不为空，比较时区分大小写 |
| `directory` | 见下文 | 会话所在目录的绝对路径，可以是仓库的子目录或 worktree |
| `project` | 见下文 | 这个目录所属的项目，`owner/repo` |
| `takeover` | 否 | 布尔值，不写算 `false`。`true` 表示同名的会话在线时也由本会话接替（REQ-session-021）；同名的会话不在线、没有同名的会话，或者这个名字已经是自己的，写不写结果都一样 |
| `peers_address` | 否 | 会话用 peers 的 `list_agents` 读到的自己的[唯一地址](../../glossary.md) `self_unique_address`。不超过 1024 字节，不含控制字符，否则返回 `invalid-argument`；空字符串按没有写处理。怎样保存见 [peers 地址](#peers-地址) |

`directory` 和 `project` 一起写。会话不在 git 仓库里的，两个都不写，登记之后没有默认项目，每次调用都要写明项目。只写一个的返回 `invalid-argument`，因为少了一个就无法核对。空字符串按没有写处理。

目录和项目都由会话填写，可能写错，服务拿它们与实际情况和以前的登记互相核对：

| 核对 | 对不上时 |
|---|---|
| `directory` 存在，而且在 git 仓库里 | `invalid-argument` |
| 这个仓库的 `origin` 就是 `project` | `project-mismatch`，`detail` 写明目录实际属于哪个项目（REQ-session-019） |
| 项目登记过 | `unknown-project`（REQ-operations-009） |
| 名字以前登记过的，那次的项目与这次相同。两次都没有项目也算相同 | `project-mismatch`，`detail` 写明名字属于哪个项目的会话（REQ-session-020） |

最后一项用来发现用错了名字。恢复会话要在原来启动它的目录里做，所以同一个名字换了项目再来登记，多半是误用了别的会话的名字，接替过去会让那个会话失去自己的条目。同一个标识用自己的名字再次登记时不核对这一项，它可以借此更新目录和项目。

有一项对不上，名字也不登记，写了 `takeover` 也一样，`peers_address` 也不保存。返回 `{name, project, directory, peers_topic}`，`project` 用 GitHub 的大小写。`peers_topic` 是服务的[专用话题](../../glossary.md)的名字，会话用 peers 的 `join_topic` 加入它；没有装配 [peers](design-peers.md)，或者它的 `Topic()` 为空串时省略；`Topic()` 为空串说明数据目录里的 `peers.topic` 这一次运行读不出或写不进，服务没有专用话题，登记照常成功。核对通过的目录，它所属的克隆记入项目（REQ-operations-012）。

### `session.rename`

`POST /api/v1/session/rename`，把会话的名字改为 `to`。

| 字段 | 必填 | 含义 |
|---|---|---|
| `to` | 是 | 新名字，要求与 `name` 相同 |
| `from` | 否 | 上次登记的名字。会话退出之后换了名字再启动时写，改名的同时完成登记（REQ-session-011） |
| `directory`、`project`、`takeover` | 写 `from` 时与 `session.register` 相同 | 没有写 `from` 时不能写。`takeover` 针对的是名为 `from` 的会话 |
| `peers_address` | 否 | 与 `session.register` 相同，写不写 `from` 都可以写 |

返回 `{name, project, directory, peers_topic}`，`peers_topic` 与 `session.register` 相同。由 `from` 完成登记的，核对与 `session.register` 相同，名字一项核对的是 `from`。`from` 是自己现在的名字的，不核对名字一项。标识已经登记过的，目录和项目只用来核对，不改动登记时保存的内容。没有写 `from` 时，`takeover` 写 `false` 与没有写相同。

两个工具都不需要先登记，也不要求有项目。作为 MCP 工具调用时，参数放在 `body` 对象里。

### `session.handover`

`POST /api/v1/session/handover`，把一个离线会话现在的全部责任移交给另一个会话，并注销它的记录。任何登记过的、没有注销的会话都可以调用，移交给谁由参数写明，不一定是调用者；被移交的会话就是调用者自己时被拒绝。

| 字段 | 必填 | 含义 |
|---|---|---|
| `from` | 是 | 要移交的会话记录现在的名字，区分大小写 |
| `to` | 是 | 接收的会话现在的名字，用户指定的那一个；可以就是调用者 |

返回的字段都必有，计数为零也写：

| 字段 | 含义 |
|---|---|
| `from`、`to` | 两条记录的名字 |
| `by` | 调用者的名字 |
| `retired_at` | 注销的时刻，RFC 3339，带本机时区 |
| `owned` | owner 由原会话改为接收的会话的条目数，任务和单元都算，已结束的在内 |
| `assigned` | assignee 由原会话改为接收的会话的单元数，已结束的在内 |
| `waits` | 改为由接收的会话登记、或者改为问接收的会话的开着的等待记录数 |
| `waits_ended` | 由服务结束而没有改写的开着的等待记录数：改写之后会变成自己等自己的，以及改写之后与已有的开着的记录相同的 |
| `pending` | 原会话提出、还没有结果的待定事项数，仍记在原会话名下 |
| `notifications` | 作为新通知重新发给接收的会话的未读通知数 |

### `session.retire`

`POST /api/v1/session/retire`，只注销一个会话，不移交。可以注销一个已经标为离线的会话，也可以由会话在用户安排的主动退出前对自己调用；两种都要求名下没有没结束的东西。注销别的在线会话仍被拒绝。

| 字段 | 必填 | 含义 |
|---|---|---|
| `name` | 是 | 要注销的会话记录现在的名字；可以就是调用者自己的名字 |

返回 `{name, by, retired_at, ended, unread}`，都必有。`by` 是调用者，注销自己时是被注销的会话自己。`ended` 是仍写着它是 owner 或 assignee 的已结束条目数，留在原记录上；`unread` 是它没读的通知数，不再发给任何会话。

### 移交和注销的核对

两个工具按下面的次序核对，第 2 步起都在一个写事务里，被拒绝的什么都不改，没有可以跳过的参数：

1. 认定调用者，没有标识、没有登记或已被接替的按 `Require` 返回；调用者自己的记录已经注销的答 `taken-over`。
2. 参数为空，或者 `from` 与 `to` 相同：`invalid-argument`，`detail` 写明是哪一个。
3. 名字没有记录：`unknown-session`，`detail` 与 `ByName` 相同。
4. 被移交或注销的记录已经注销：`invalid-state`，`detail` 写明交给了谁、什么时候。
5. 它没有标为离线，或者标为离线之后又成功调用过：`invalid-state`，`detail` 写明最近一次成功调用的时刻，以及不能跳过。又调用过，指内存里它现在的标识的最近调用时刻，或者保存的最近一次调用的时刻，晚于标为离线的时刻。调用者就是被移交的那条记录的，同样 `invalid-state`，`detail` 写明调用者就是这个会话、它还在运行，标为离线之后的第一次调用也不放行。只注销而且被注销的记录就是调用者时，跳过这一步，不要求它标为离线；注销别的会话时仍照本步核对。
6. 移交时接收的会话已经注销，或者标为离线之后没有再成功调用过：`invalid-state`。接收的会话就是调用者的，这次调用说明它在运行，即使标为离线也不拒绝。
7. 移交时两条记录的默认项目不同：`project-mismatch`，`detail` 写明两边各是哪个项目；两边都没有项目算相同。
8. 移交的步骤没有装配：`internal`。
9. 注销原记录，依次执行步骤。只注销时，步骤判断名下有没有没结束的东西：原会话是没结束的条目的 owner、是已派发而没结束的单元的 assignee，或者有它登记的、问它的开着的等待记录，返回 `invalid-state`，`detail` 写明各有多少，要改用移交；注销自己时同样核对。未读通知和已结束的条目不挡。

注销原记录写入 `retired_at`、`retired_by`（调用者）和 `handed_over_to`（只注销时为空），把原来的标识写进 `displaced_keys`，`key` 换成不会重复的占位值，清空 `peers_address`；名字、项目、目录和登记时刻不变。

移交出去的范围：只转现在和以后的责任，不改过去。原会话登记的事件、决策、待定事项、已结束的等待记录、已经发出的通知的名单、变更日志里的登记人、遥测、agent 归属和专用话题都不动。条目、等待记录、待定事项和通知各怎样处理，见 [ledger](design-ledger.md) 的[移交](design-ledger.md#移交)和 [notify](design-notify.md) 的[移交时重发未读通知](design-notify.md#移交时重发未读通知)。

### 进程内接口

```go
type Session struct {
    ID           SessionID
    Name         string
    Project      external.ProjectID // 默认项目，没有时为零
    Directory    string             // 登记时所在的目录，没有时为空
    RegisteredAt time.Time          // 最近一次登记名字的时刻
    PeersAddress string             // 会话上报的 peers 地址，没有时为空
    RetiredAt    time.Time          // 注销的时刻，没有注销时为零
    RetiredBy    SessionID          // 执行注销的会话，没有时为零
    HandedOverTo SessionID          // 接手它的工作的会话，没有移交时为零
    LastCallAt   time.Time          // 最近一次成功调用的时刻，没有时为零
    OfflineSince time.Time          // 标为离线的时刻，没有时为零
}

type Caller struct {
    Session Session
    Key     string
}

type Service interface {
    Require(ctx context.Context, tx *gorm.DB) (Caller, error)
    ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error)
    ByName(tx *gorm.DB, name string) (Session, error)
    Names(tx *gorm.DB, ids []SessionID) (map[SessionID]string, error)
    All(tx *gorm.DB) ([]Session, error)
    ByKey(tx *gorm.DB, key string) (SessionID, bool, error)
    PeersAddress(tx *gorm.DB, id SessionID) (string, error)
    PeersAddresses(tx *gorm.DB) (map[SessionID]string, error)
    Displaced(ctx context.Context) (<-chan struct{}, func())
    CurrentOf(tx *gorm.DB, ids []SessionID) (map[SessionID]SessionID, error)
    SetHandoverSteps(steps ...HandoverStep)
}

type HandoverStep interface {
    HandOver(tx *gorm.DB, from, to, by Session, at time.Time) (HandoverResult, error)
}

type HandoverResult struct {
    Owned, Assigned, Waits, WaitsEnded, Pending, Notifications, Ended, Unread int
    AfterCommit func()
}
```

| 方法 | 结果 |
|---|---|
| `Require` | 当前请求的会话。失败时返回 `no-session-key`、`not-registered` 或 `taken-over`。提供工具的模块都先调用它，`session.register` 和 `session.rename` 除外。`train.claim` 和 `train.release` 也调用它并要求能认出的会话，三种错误原样返回；其余 train 操作调用它来记下调用的会话，返回这三种错误时按没有会话处理，不拒绝调用，因为那些操作接受不带会话的 HTTP 调用 |
| `ProjectOf` | `explicit` 不为空就用它，否则用会话登记时的项目（REQ-session-014）。两处都没有返回 `invalid-argument`，项目没有登记返回 `unknown-project` |
| `ByName` | 按名字找会话，用于把参数里的名字换成编号。找不到返回 `unknown-session`，`detail` 列出已有的名字 |
| `Names` | 编号对应的当前名字。其他模块只在生成返回内容时调用，不保存得到的名字（REQ-session-009） |
| `All` | 全部会话，按名字排序，带登记名字的时刻，供 Dashboard 显示还没有登记过账的会话，也供 `notify` 的 `ReadStates` 为每条会话记录给出一行，包括从没查询过、没有 peers 地址的会话，以及 `notify` 在 Migrate 阶段为每个已有会话补建[已读位置](../../glossary.md)和[交出位置](../../glossary.md) |
| `ByKey` | 标识是某个会话现在的标识，或者在 `displaced_keys` 里，返回那个会话；没有登记过的返回没有找到，不是错误。它不改变最近一次成功调用的时刻，所以遥测不使会话变为在线 |
| `PeersAddress` | 一个会话保存的 peers 地址，没有保存时为空字符串；编号不存在返回 `unknown-session`。`notify` 用它得出唤醒消息发往哪里 |
| `PeersAddresses` | 全部保存了 peers 地址的会话和各自的地址，没有地址的会话不在结果里。`notify` 用它判断专用话题里哪些地址没有绑定到会话记录 |
| `CurrentOf` | 每个非零编号当前由哪个会话负责。没有注销的映射到自己；移交出去的沿接手的会话一路找到最后接手的、没有注销的会话；只注销不移交的映射到零；不存在的编号映射到自己。零编号不在结果里，空输入返回空映射。`notify` 和 `reconcile` 用它改投（REQ-notice-075、REQ-reconcile-087），`ledger` 用它拒绝写入注销的会话并写明最终接手的会话（REQ-ledger-101），`train` 的 `train.claim`、`train.release` 和 `train.submit` 用它按接手关系认定调用者对未结束提交窗口的归属（REQ-queue-016、REQ-queue-018、REQ-queue-019） |
| `SetHandoverSteps` | 设置移交和注销要依次执行的步骤，由 host 在全部模块构造之后、启动之前调用一次，再次调用以后一次为准；没有调用时两个工具返回 `internal` |
| `Displaced` | 请求上下文里的标识的接替通道和一个释放函数，规则见[接替通道](#接替通道)。通道关闭表示这个标识已被替换。`notify` 在打开订阅时取得它，在这个订阅的 `Close` 里释放；打开失败的由打开时自己释放 |

`PeersAddress`、`PeersAddresses`、`All` 和 `CurrentOf` 是本模块给 `notify`、`reconcile`、`ledger` 和 `train` 的约定，只读，可以在调用方的事务里调用。`ByName`、`All` 和 `Require` 返回的会话带着注销和离线的字段，注销的记录照常返回，由调用方决定怎样用。地址按[写入规则](#peers-地址)保存的原样返回，本模块不判断它是否失效。`Displaced` 不访问数据库，不在事务里调用；调用方先取通道、后调用 `Require` 认定调用者，接替在哪一刻提交都由其中一步发现。

`HandoverStep` 由 session 声明、ledger 和 notify 实现，session 不导入它们，与 notify 声明 `AnomalyStates`、由 reconcile 实现的方式相同；区别是步骤在 session 的写事务里写自己的表，仍是一张表由一个模块写。`HandOver` 在调用方的事务里执行，不提交；`from` 是被移交或注销的会话在注销之前读出的样子，`RetiredAt` 为零，而事务里它的行已经注销；`to` 是接收的会话，`by` 是执行的会话，`at` 是各步共用的同一个时刻。`to` 的编号为零表示只注销：步骤什么都不改，原会话名下还有它要转走的没结束的东西的，返回 `invalid-state`，`detail` 写明有什么。各步只填自己的计数，`Pending` 只在移交时填，`Ended` 和 `Unread` 只在只注销时填；`AfterCommit` 可以为空，事务提交之后由 session 调用一次。

会话编号在数据库里永不复用，会话记录不删除，其他模块可以长期保存编号。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [external](design-external.md) | 由目录得出克隆和项目，查找项目，加入克隆 | 只依赖下层，符合[架构不变量](../architecture.md#架构不变量) |
| [peers](design-peers.md) | `Service` 的 `Topic()`，取得专用话题的名字，放进应答的 `peers_topic` | 可选。没有装配或 `Topic()` 为空串时应答省略 `peers_topic`，`peers_address` 照常保存 |
| `internal/clock` | 登记名字、被接替和最近一次成功调用的时刻 | 测试时换成可控的时钟 |
| `internal/worker` | 离线的后台工作 | 只依赖下层，符合[架构不变量](../architecture.md#架构不变量) |
| speed（[REF-speed](../../references.md)） | 声明两个工具，挂载中间件，访问数据库，写日志；中间件用 `mcp.GuardCheckOf` 认出订阅的守卫重放 | MCP 工具调用转成进程内的 HTTP 请求时，请求头原样保留；不以 `mcp-` 开头的 `Devflow-Session` 也复制进守卫重放 |
| MCP（[REF-mcp](../../references.md)） | 会话调用工具的协议 | 不依赖协议层的会话编号 |

## UML 图

下图是一个标识与一条会话记录的关系。同一时刻一条记录只有一个当前标识，被接替的标识不会自动恢复；记录被移交或注销之后，原标识永远不回到当前。

```mermaid
stateDiagram-v2
    state "没有登记" as fresh
    state "当前标识" as current
    state "已被接替" as displaced
    state "属于注销的记录" as retired
    [*] --> fresh: 启动脚本生成标识
    fresh --> current: 登记名字，或者带 from 改名
    current --> current: 用原来的名字再登记，改名
    current --> displaced: 另一个标识登记了同一个名字
    current --> retired: 记录被移交或注销
    displaced --> retired: 记录被移交或注销
    displaced --> current: 再次登记成功
```

`/clear` 和压缩上下文不启动新的进程，标识不变，一直停在“当前标识”（REQ-session-012）。subagent 与主会话用同一个标识，调用都算在会话名下（REQ-session-013）。服务重启不改变任何标识的状态，因为四种状态都由数据库里的记录得出（REQ-operations-016）。

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `sessions` | 一个会话 | `id`、`name`、`key`、`project_id`、`directory`、`registered_at`、`peers_address`、`retired_at`、`retired_by`、`handed_over_to`、`last_call_at`、`offline_since`。`name` 和 `key` 各自唯一，`peers_address` 和后五列可空 |
| `displaced_keys` | 一个被接替的标识 | `key`、`session_id`、`at` |

`registered_at` 在 `session.register` 成功和带 `from` 的 `session.rename` 完成登记时更新，用原来的名字再登记也更新。

已经发布的 `0001_sessions.sql` 没有 `peers_address`，也不修改。新增一个迁移文件给 `sessions` 加上可空的 `peers_address` 列，不改动已有的行：升级之后已有的会话记录这一列为空，会话下一次登记或改名时上报；在这之前服务不经 peers 唤醒它们。

迁移文件 `0003_sessions_retire_presence.sql` 给 `sessions` 加上后五列，都可空，不改动已有的行：升级之后已有的会话记录这五列为空。`retired_at`、`retired_by`、`handed_over_to` 由注销写入，`last_call_at` 是会话最近一次成功调用的时刻，`offline_since` 是会话被标为离线的时刻，这两列由标记离线的功能写入，本模块只读。

注销的记录仍是一条会话记录，不删除：`retired_at` 记下注销的时刻，`retired_by` 记下执行的会话，移交的在 `handed_over_to` 记下接手的会话；它原来的标识进入 `displaced_keys`，`key` 换成占位值，`peers_address` 清空。名字不变，也不能再登记或作为改名的目标，所以账里它登记过的事照旧显示这个名字。

`displaced_keys` 用来区分 `taken-over` 和 `not-registered`：前者说明名字已由别的会话使用，会话应当停下；后者说明还没有登记，登记就行。两张表都不清理。

每个标识最近一次成功调用的时刻在内存里，标识被接替时去掉。服务启动时它是空的，所以每个会话到第一次成功调用为止都不在线；它只用于判断重名。按会话记录的最近一次成功调用的时刻和离线标记存在 `sessions` 的 `last_call_at`、`offline_since` 两列，都可空，写法见[离线](#离线)。

接替通道的表也只在内存里，按标识记着一个通道和它的持有者数，重启清空；重启之后没有存活的订阅，不需要恢复它。表里的通道都有持有者，条数不超过打开着和正在打开的订阅数。

## 核心算法与流程

### 走查

下面是 engineer-1 从启动到换名字恢复，中途被误用名字的过程。

| 发生了什么 | 结果 | `sessions` | `displaced_keys` |
|---|---|---|---|
| 标识 `7f3a` 登记 engineer-1 | 建立会话 2 | 2：engineer-1、`7f3a` | 空 |
| 会话查询过通知，几分钟之后标识 `88b0` 登记 engineer-1，没有写 `takeover` | 拒绝，`name-in-use`，写明 engineer-1 最近一次调用的时刻 | 不变 | 空 |
| 会话退出，随即恢复，用标识 `c210` 登记 engineer-1，`takeover` 为 `true` | 接回会话 2 | 2：engineer-1、`c210` | `7f3a` |
| 会话改名为 engineer-9 | 改名 | 2：engineer-9、`c210` | `7f3a` |
| 会话退出，以 engineer-5 启动，标识 `e519` 改名，`from` 写 engineer-9，`takeover` 为 `true` | 接回会话 2 并改名 | 2：engineer-5、`e519` | `7f3a`、`c210` |

条目的 assignee 始终是编号 2，查询时依次显示 engineer-1、engineer-9 和 engineer-5。

### 离线

离线用于问用户会话会不会回来和移交它的工作，在线只用于判断重名，两者各自判断，互不替代。离线时限由服务配置的 `session.offline-after` 给出，缺省 30 分钟，缺省值只在 host 的配置里（REQ-operations-037）。模块选项 `OfflineAfter` 为零时不装配下面的后台工作，不标离线，也不保存最近一次调用的时刻；重名判断的窗口这时仍是 30 分钟，大于零时与离线时限取同一个值。

后台工作每分钟一轮。每一轮先在只读事务里读出没有注销的会话记录，按下面两条定下要写什么；有要写的，再开一个写事务，在里面重读一遍，按重读的结果写入，没有要写的就不开写事务：

1. 内存里有新的成功调用的会话，把最近一次调用的时刻写进 `last_call_at`，只往后改。
2. 没有注销、没有标为离线的会话，从 `last_call_at`、内存里的最近一次调用的时刻和这次模块启动的时刻三者中最晚的算起，满离线时限的，把 `offline_since` 写成那个时刻加离线时限。

服务没有运行的时段不算没有调用：升级之前的记录 `last_call_at` 为空，停机之前的调用早于这次启动，起算点都是这次启动。这与[计时规则](../architecture.md)一致，服务停机、电脑休眠时会话无法登记，不能算作停住。

已经标为离线的会话一有成功调用，中间件在一个小的写事务里写 `last_call_at` 并清掉 `offline_since`，不等下一轮。哪些会话正标为离线，后台工作在内存里留一份，中间件按它判断要不要写，平时的调用不多一次写入；这一份在模块启动时先从库里同步读出，之后每轮更新，启动之后、第一轮之前回来的会话因此也立即清掉标记。模块停止时先把内存里没有写进库的最近调用时刻写一次。登记和带 `from` 的改名成功算一次调用，守卫重放和遥测不算。登记或带 `from` 的改名用新的标识接回离线的会话记录时，在它自己的写事务里清掉 `offline_since`，并把 `last_call_at` 写成这一刻，同样不等下一轮；`OfflineAfter` 为零时只清标记，不写 `last_call_at`。

标记存在库里，服务重启之后仍在，直到会话再次成功调用。注销的记录不标、不清，也不再写最近调用：中间件和后台工作都跳过注销的记录，注销之后 `offline_since` 和 `last_call_at` 保持注销时的值；一次调用在注销之前成功、到注销之后才记下的，同样不改这两列。

### 登记和改名的全部情况

标识有四种情况：“没有登记”是数据库里没有它，“当前”是它属于某条没有注销的会话记录，“已被接替”是它在 `displaced_keys` 里、那条记录没有注销，“属于注销的记录”是它等于注销的记录的占位 `key`，或者在 `displaced_keys` 里、那条记录已经注销，即那条记录原来的标识和更早被接替的标识。没有标识的调用在查表之前就返回 `no-session-key`（REQ-session-003）。标识属于注销的记录的，目录和项目仍先核对：目录和项目对不上的得到 `project-mismatch`，项目没有登记的得到 `unknown-project`；这两项通过之后，不再核对名字以前登记的项目与这次是否相同，直接得到 `taken-over`。表中其余各行说的是目录、项目和名字都已核对通过之后的结果，对不上的在此之前拒绝，什么都不变。表中的“可以接替”指这个会话不在线，或者这次调用的 `takeover` 为 `true`；“不能接替”指它在线，而这次调用没有写 `takeover` 或写了 `false`。

| 调用 | 标识 | 名字 | 结果 |
|---|---|---|---|
| `register(N)`，或 `rename(T)`，带不带 `from` 都一样 | 属于注销的记录 | 任意，N 或 F 是那条记录自己的名字也一样 | `taken-over`，写不写 `takeover` 都一样，什么都不变（REQ-session-029） |
| `register(N)` | 没有登记，或已被接替 | 没有名为 N 的会话 | 建立会话，名字是 N |
| `register(N)` | 没有登记，或已被接替 | 有名为 N 的会话，可以接替 | 接回这个会话，它原来的标识改为已被接替（REQ-session-005、REQ-session-007、REQ-session-021） |
| `register(N)` | 没有登记，或已被接替 | 有名为 N 的会话，不能接替 | `name-in-use`，什么都不变（REQ-session-006） |
| `register(N)` | 没有登记，或已被接替 | 名为 N 的会话已经注销 | `name-in-use`，写不写 `takeover` 都一样，什么都不变（REQ-session-029） |
| `register(N)` | 当前 | 自己的名字就是 N | 成功，更新目录、项目和登记名字的时刻 |
| `register(N)` | 当前 | 自己的名字不是 N | `already-registered`，提示改用 `session.rename`（REQ-session-008） |
| `rename(T)` | 没有登记 | 任意 | `not-registered` |
| `rename(T)` | 已被接替 | 任意 | `taken-over` |
| `rename(T, from: F)` | 没有登记，或已被接替 | 没有名为 F 的会话 | `unknown-session` |
| `rename(T, from: F)` | 没有登记，或已被接替 | 名为 F 的会话已经注销 | `name-in-use`，写不写 `takeover` 都一样，什么都不变（REQ-session-029） |
| `rename(T, from: F)` | 没有登记，或已被接替 | 名为 F 的会话不能接替 | `name-in-use` |
| `rename(T, from: F)` | 没有登记，或已被接替 | 名为 F 的会话可以接替，T 是另一个会话的名字 | `name-in-use` |
| `rename(T, from: F)` | 没有登记，或已被接替 | 名为 F 的会话可以接替，T 就是 F 或者没有会话使用 | 接回名为 F 的会话并改名为 T |
| `rename(T)`，带不带 `from` 都一样 | 当前 | 自己的名字已经是 T，`from` 没有写、就是 T，或者没有名为 F 的会话 | 成功，名字和登记不变；上报了 `peers_address` 的按 [peers 地址](#peers-地址) 覆盖 |
| `rename(T, from: F)` | 当前 | 自己的名字已经是 T，而 F 是另一个会话的名字 | `already-registered`，没有接回名为 F 的会话 |
| `rename`，没有 `from`，或 `from` 是自己的名字 | 当前 | T 是另一个会话的名字 | `name-in-use`，两个会话都不变（REQ-session-010） |
| `rename`，没有 `from`，或 `from` 是自己的名字 | 当前 | 没有会话使用 T | 改名 |
| `rename(T, from: F)` | 当前 | 自己的名字既不是 F 也不是 T | `already-registered` |

改名的新名字只要有会话记录就拒绝，不论那个会话在不在线、有没有注销，也不论有没有写 `takeover`。接受的话，两条记录就要合并，以前登记的事会算到另一个会话名下。

移交不违反两条记录不合并。合并改的是登记人，移交改的是现在谁负责：原记录和它的名字仍在，原会话登记过的事仍显示原来的名字，接收的会话仍是它自己的记录。注销之后的原记录不能再登记，名字不再用，所以不会出现两条记录抢同一个名字的情形（[ADR-session-handover](../../adr/adr-session-handover.md)）。

自己的名字已经等于 `to`，而 `from` 已经不存在的，算已经完成，所以接回成功、应答却没有送到时，重试得到成功。

换了名字恢复的会话，如果先用新名字 T 登记，就会建立一个新会话，原来的条目还在名为 F 的会话名下。这时再写 `from` 改名，得到 `already-registered`，因为两条记录不能合并。恢复的办法是先用不带 `from` 的 `session.rename` 把误建的会话改成别的名字，让出 T；退出之后用启动脚本恢复，得到新的标识；再调用 `rename(T, from: F)`，`takeover` 为 `true`。

已被接替的会话仍然可以再次登记。它收到 `taken-over` 之后应当停下并告诉用户，这是 skill 的规定；用户关掉另一个会话、让它重新登记时，服务按上表处理。

误用名字的会话接替成功之后，不能靠给它改名来纠正：改名改的是被接替的那条会话记录，原来的条目和通知会跟着它走，原来的会话再登记只得到一个空的新会话。所以要先关掉误用名字的会话，再让原来的会话重新登记，`takeover` 为 `true`，因为对方刚关掉，还算在线。

误用名字的会话已经改成别的名字 M 的，也先关掉它。原来的会话这时不用 `session.register`，改用 `session.rename`，`to` 写原来的名字，`from` 写 M，`takeover` 为 `true`，接回原来的会话记录并改回名字。已经登记出一个空会话的，按换了名字恢复时先误建了会话的办法接回，`from` 写 M。

### peers 地址

`sessions.peers_address` 只由成功的登记和改名写入，失败的调用不改变它。下表的“新的标识”指这次调用让没有登记或已被接替的标识成为一条会话记录的当前标识，包括建立会话、恢复、接替，以及带 `from` 接回会话的 `session.rename`。

| 调用 | 上报了 `peers_address` | 没有上报 |
|---|---|---|
| 用新的标识登记或接回会话 | 保存上报的地址（REQ-session-022） | 清空（REQ-session-023） |
| 当前标识用自己的名字再次 `session.register` | 覆盖（REQ-session-025） | 不变（REQ-session-024） |
| 当前标识的 `session.rename`，包括名字已经是 `to` 而什么都不改的成功 | 覆盖 | 不变 |

[唯一地址](../../glossary.md)由 agent 的名字、消歧标识和 Broker 的指纹组成，换进程和改名都会让它变，所以会话在启动、恢复和改名时重新上报。新的标识说明会话换了进程，旧进程的地址不再属于它，没有上报就清空；没有装 peers 的会话从不上报，服务也就不唤醒它。

服务请会话重新上报地址时，会话调用 `session.rename`，`to` 写自己现在的名字，不写 `from`，带上 `peers_address`，会话一侧的做法见 [skill](design-skill.md)。按[登记和改名的全部情况](#登记和改名的全部情况)：当前标识得到成功，地址被覆盖，应答带着 `peers_topic`；已被接替的标识得到 `taken-over`，不接回会话，地址不变；没有登记的标识得到 `not-registered`。不写 `from` 的 `session.rename` 不建立会话，也不接回会话。

地址对服务是不透明的字符串：`session` 只检查长度和控制字符，不解析它，不拿它和会话名比较，也不要求不同会话的地址互不相同。`notify` 判断地址失效时不改这个字段，失效只记在 `notify` 的内存里，见 [notify](design-notify.md)。

### 一次登记

1. 从请求头读出标识，没有就拒绝。
2. 写了目录和项目的，用 `external.Locate` 得出目录所属的克隆和它的项目全名，与 `project` 比较，不分大小写。它要执行 git，所以放在事务之外。
3. 开写事务，用 `external.Find` 查找项目，核对名字以前的项目，再按上表判断并写入。接回会话时，把原来的标识写进 `displaced_keys`，把 `sessions.key` 改为新的标识；新的标识原来在 `displaced_keys` 里的，一并删除。
4. 在同一个事务里写入会话的项目和目录，按 [peers 地址](#peers-地址)的规则写入地址，用 `external.AddClone` 把克隆记入项目。
5. 提交之后，装配了 `peers` 的，取 `Topic()` 放进应答的 `peers_topic`，空串时省略。

### 接替通道

`Displaced(ctx)` 的规则：

- 返回请求上下文里的标识的接替通道。同一个标识在通道关闭之前每次返回同一个；这个标识在表里没有通道的，新建一个打开的。上下文里没有标识的，返回一个已关闭的通道。
- 每次调用算这个通道的一个持有者，调用方用完调用返回的释放函数，同一个释放函数只算一次。最后一个持有者释放时，这个通道从表里删去，不论关闭与否；释放只删去它取得的那个通道。

`session.register` 和 `session.rename` 的写事务都经 `internal/session/register.go` `commitClaim` 提交。每次提交成功之后，session 按次序做两件事，与取通道和释放互斥：

1. 结果里有被替换的旧标识的，这个旧标识有通道就关闭它，通道留到最后一个持有者释放；没有通道的不记，此后对它取通道的调用方在 `Require` 里读到接替。替换标识只有接回会话一条路（`reconnectSessionRow`），旧标识离线时不写明接替也会被替换，所以不论调用者有没有写 `takeover`，都看结果里有没有被替换的旧标识。
2. 请求带的标识此刻就是当前标识，它在表里还有已关闭的通道的（旧订阅还没结束），从表里删去，持有者手里的仍是已关闭的；之后再取得到新的打开的通道。这不论走的是哪条路：被接替的标识写明接替重新登记，用一个没有记录的名字登记，在旧标识离线时不写明接替登记，或经带 `from` 的 `session.rename` 接回。

## 错误与失败语义

错误的格式和状态码见[错误模型](../architecture.md#错误模型)。下表是本模块返回的错误和 `detail` 的内容。

| 错误码 | 什么时候 | `detail` |
|---|---|---|
| `no-session-key` | 没有 `Devflow-Session`，或者按缺少处理 | `session has no identifier; start it with the startup script` |
| `not-registered` | 标识没有登记，调用了登记和改名以外的工具（REQ-session-004），或者改名时没有写 `from` | `register first` |
| `taken-over` | 标识已被接替，或者标识属于已经注销的记录，包括等于注销的记录的占位 `key` | 标识属于注销的记录的，写明它已经注销、移交给了哪个会话（接手的会话现在的名字，没有移交的写没有）和注销的时刻，要它停下并告诉用户；其余的：名字已被别的会话登记，写明接替的那条会话记录现在的名字；如果是对方误用了名字，先关掉对方，不要给它改名，再让本会话写明接替、重新登记；写明的名字与本会话原来的不同，说明对方已经改名，关掉之后用带 `from` 和 `takeover` 的 `session.rename` 接回，`from` 写这个名字 |
| `name-in-use` | 见上一节的表，包括名字的记录已经注销 | 写明名字，以及是正在使用、已有记录还是已经注销。改名的新名字有记录的写已有记录，那条记录注销了也一样；登记的名字或改名的 `from` 的记录已经注销的，写已经注销，并写明写 `takeover` 也不能用它。正在使用的，写明那个会话最近一次成功调用的时刻，以及确认是同一个会话时用 `takeover` 接替 |
| `already-registered` | 见上一节的表 | 现在登记的名字。用另一个名字登记的，提示改用 `session.rename`；写了 `from` 的，写明名为 `from` 的仍是另一个会话，没有接回 |
| `unknown-session` | `from`、owner 或 assignee 写的名字不存在 | 已有的名字 |
| `project-mismatch` | 目录、项目和名字互相对不上 | 写明哪两项对不上，以及实际的值 |
| `unknown-project` | 项目没有登记 | 已登记的项目 |
| `invalid-state` | `session.handover` 和 `session.retire`：注销别的会话或移交时，被注销或移交的会话没有标为离线或之后又调用过；移交时调用者就是被移交的会话；已经注销；接收的会话已经注销；接收的会话标为离线而不是调用者本人；只注销时名下还有没结束的东西 | 写明是哪一种，具体内容见[移交和注销的核对](#移交和注销的核对) |
| `invalid-argument` | 名字为空，目录不存在或者不在 git 仓库里，目录和项目只写了一个，需要项目而没有写明，或者 `peers_address` 超过 1024 字节、含控制字符 | 缺少或写错的是哪一项；`peers_address` 写错时不回显它的值 |

`taken-over` 的状态码是 410 `Gone`。对被接替的标识答 `taken-over` 的是 `Require` 和 `ProjectOf`，以及不写 `from` 的 `session.rename`；经 `Require` 和 `ProjectOf` 认定调用者的有 ledger 和 reconcile 的工具、`notify.events`、守卫 `notify.state`，以及 `train.claim` 和 `train.release`。`session.register` 不认定调用者，被接替的标识写明接替重新登记正是它的用途，它不答 `taken-over`。这些操作的应答列表都取自 `apperr.Responses()`，其中有一项不限定问题类型的 410，所以都声明了 410；speed 把没有声明的状态码改答 500 并丢掉问题类型，会话就认不出 `taken-over`。`train` 的 `train.claim` 和 `train.release` 要求能认出的会话，`taken-over` 原样返回，这两个操作声明 410；其余 train 操作把 `taken-over` 按没有会话处理（见 `Require` 一行），不对外答它，也不声明 410。

服务刚启动时没有会话在线，这时用同一个名字登记会接替成功。原来的会话在服务恢复之后成功调用一次，重名的保护随即恢复。

## 并发与事务边界

- 登记和改名各在一个写事务里完成，先检查后写入之间不会插入别的登记。登记和带 `from` 的改名在写事务里就把新标识记为刚刚调用过，事务没有提交的去掉。所以两个标识同时登记一个新名字时，后执行的看到前一个建立的会话在线，没有写 `takeover` 的得到 `name-in-use`。
- 最近一次成功调用的时刻由一把锁保护，持有时不访问数据库，所以可以在写事务里读取。
- 离线的后台工作每一轮只在有要写的时候开写事务，写入之前在这个写事务里重读，只读事务和写事务之间别的写入因此不会被盖掉；中间件清离线标记的写入在调用返回之前的一个写事务里，只发生在会话从离线回来的那一次调用；用新的标识接回离线记录时，清标记与登记或改名在同一个写事务里。
- 原来的会话在判断与提交之间又有调用成功的，照样被接替，它的下一次调用得到 `taken-over`。
- `Require` 每次都查数据库，不缓存，接替和改名对下一次调用立即生效。
- 移交和注销在一个写事务里完成：核对、注销原记录、各步骤依次执行，任何一步出错整体撤销，原样返回错误，被拒绝的调用什么都不改。事务持有与登记和改名相同的提交锁，认定调用者必须仍是当前标识。提交之后，session 去掉原标识在内存里的最近调用时刻，关闭它的接替通道，再调用各步骤交回的 `AfterCommit`。
- 两次移交或注销同一条记录，写事务逐个执行，后执行的得到 `invalid-state`。原进程在移交或别的会话注销它之前回来调用的，这次调用之后再移交或注销的得到 `invalid-state`；移交或注销先提交的，原进程的下一次调用得到 `taken-over`，它的写入不生效；会话注销自己之后，它再调用工具同样得到 `taken-over`。服务只挡得住工具调用，挡不住还在运行的进程写 worktree，所以移交或注销别的会话的会话要先确认原进程已经退出，见 [skill](design-skill.md)。
- 接替通道的表由一把锁保护，取通道、释放和提交之后的两件事（[接替通道](#接替通道)）都在这把锁里做，持有时不访问数据库。关闭旧标识的通道在登记或改名的事务提交之后，所以通道关闭时接替已经对 `Require` 可见。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 请求头的读取和调用者的识别 | 已实现 | `internal/session/middleware.go`、`internal/session/service.go` |
| 工具调用的日志 | 已实现 | `internal/session/middleware.go` |
| 最近一次成功调用和在线的判断 | 已实现 | `internal/session/service.go`、`internal/session/middleware.go` |
| 最近一次调用的持久保存和离线标记 | 已实现 | `internal/session/presence.go`、`internal/session/module.go`、`internal/session/middleware.go` |
| 登记、接替和改名 | 已实现 | `internal/session/register.go`、`internal/session/rename.go`、`internal/session/tools.go` |
| 目录和项目的核对，默认项目，加入克隆 | 已实现 | `internal/session/tools.go`、`internal/session/register.go`、`internal/session/service.go` |
| 加上 `sessions.peers_address` 的迁移，peers 地址的保存和 `peers_topic` 的返回 | 已实现 | `internal/session/migrations/sqlite/0002_sessions_peers_address.sql`、`internal/session/register.go`、`internal/session/rename.go`、`internal/session/tools.go`、`internal/session/module.go` |
| `PeersAddress` 和 `PeersAddresses` | 已实现 | `internal/session/service.go` |
| 守卫重放不写日志、不记成功调用 | 已实现 | `internal/session/middleware.go` |
| `Displaced` 和接替通道 | 已实现 | `internal/session/displaced.go`、`internal/session/register.go`、`internal/session/rename.go`、`internal/session/types.go`、`internal/session/service.go` |
| 注销的记录的认定和拒绝，`CurrentOf`，`sessions` 的注销和离线字段 | 已实现 | `internal/session/migrations/sqlite/0003_sessions_retire_presence.sql`、`internal/session/service.go`、`internal/session/register.go`、`internal/session/rename.go`、`internal/session/types.go` |
| 移交和注销：`session.handover`、`session.retire`（包括会话自己注销自己）、`HandoverStep` 和 `SetHandoverSteps` | 已实现 | `internal/session/handover.go`、`internal/session/handover_step.go`、`internal/session/tools.go`、`internal/session/module.go` |
| `taken-over` 答 410，各操作声明 410 | 已实现 | `internal/apperr/apperr.go`、`internal/session/service.go`、`internal/session/middleware.go`、`internal/observe/handlers.go`、`internal/host/openapi_responses_test.go`、`internal/observe/response_declarations_test.go`、`internal/testkit/l2/contract/openapi_responses_test.go` |

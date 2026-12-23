# peers 模块

`peers` 位于 `internal/peers`，是最下层的业务模块，也是仓库里唯一导入 peers SDK 的包（[REF-peers](../../references.md)）。它把服务作为一个 agent 登记到本机的 peers Broker，持有服务自己生成的[专用话题](../../glossary.md)，并替 `notify` 列出话题里的 agent、向会话发送消息。它不决定什么时候[唤醒](../../glossary.md)谁，不保存会话的地址，也不解释地址和会话名。可以把它看成服务的一部电话：电话号码和拨号归它，打给谁、说什么由 `notify` 决定。

## 核心概念

peers 让本机和已配对机器上的 agent 互发消息。它是服务的[唤醒通道](../../glossary.md)之一，另一条是会话的[有效的订阅](../../glossary.md)，两条通道按通知分工：`notify` 产生通知之后，经本模块给有有效地址的会话发一条只写编号的短消息，会话收到之后调用 `notify.events`（[ADR-peers-wake](../../adr/adr-peers-wake.md)）；会话有有效的订阅时，已经在它的[写出记录](../../glossary.md)里的通知不经本模块唤醒，其余照常经本模块唤醒，见 [notify](design-notify.md)。这条通道只缩短延迟，不保证送达：发不出去、会话没有收到，都由轮询补上。

专用话题是服务与会话会合的地方。服务不用 peers 按 git 仓库推出的默认话题，而在首次启动时生成一个名字，写进数据目录，以后每次启动沿用。话题名在已配对的 Broker 之间通用，名字带随机串，不同机器上的服务和会话因此不会并进同一个话题。会话从 `session.register` 或 `session.rename` 的应答得知话题名，自己加入；服务列出话题里的 agent，就能看出保存的会话[唯一地址](../../glossary.md)还在不在。

## 职责

- 服务启动时读出数据目录里的 `peers.topic`；文件不存在就生成话题名并原子写入，以后每次启动沿用（REQ-operations-033）；内容不合格式时重新生成一个，写一条警告日志，照常启动；文件读不出或写不进时，这一次运行里 peers 通道不生效，写一条警告日志，照常启动（REQ-operations-036）。话题重新生成之后不记录话题换过。
- 以 agent 名字 `devflow-service` 把服务登记到 SDK 缺省选中的本机 Broker，并加入专用话题。Broker 不在、连不上或者与 SDK 的版本对不上时，在后台按 SDK 的方式重连，不使服务的启动失败（REQ-operations-032、REQ-operations-034）。
- 向 `session` 提供专用话题的名字，由它放进 `session.register` 和 `session.rename` 应答的 `peers_topic`（REQ-session-026）。
- 向 `notify` 报告服务现在是否已经登记成功，即 agent 已经登记到 Broker 并且已经加入专用话题；每次登记成功，包括断开之后重新登记成功，在两步都完成之后向 `notify` 发出信号。
- 替 `notify` 列出专用话题里各 agent 的唯一地址。
- 替 `notify` 向一个唯一地址发送一条文字消息，只发一次，把 SDK 的 `not_found`、`not_visible`、`inbox_unwritable` 各自映射为本模块的错误，与其他错误分开返回。
- 丢弃发给服务的全部 peers 消息，不交给任何模块。

### 非职责

- 决定唤醒哪个会话、什么时候发、消息写什么，合并和限制发送，判断地址失效和唤醒失效，以及报告唤醒状态，由 [notify](design-notify.md) 负责。
- 保存会话的 peers 地址和它的写入规则，由 [session](design-session.md) 负责。
- 解释地址和名字。地址对本模块是不透明的字符串，原样交给 SDK；本模块不从地址读出会话名，也不拿 agent 的名字去对应会话。
- 让会话读出自己的唯一地址、加入专用话题，由会话按 [skill](design-skill.md) 调用 peers 的 `list_agents` 和 `join_topic` 完成。
- 安装 Broker、在机器之间配对，由用户负责。
- 读取 `peers.enabled`、决定是否装配本模块，由 [host](design-host.md) 负责。

## 外部接口契约

本模块没有 HTTP 路由和 MCP 工具，只有进程内接口：

```go
type Service interface {
    Topic() string
    Registered() bool
    OnRegistered(f func())
    Members(ctx context.Context) ([]string, error)
    Send(ctx context.Context, address, text string) error
}

var (
    ErrNotRegistered   error // 服务现在没有登记成功
    ErrNotFound        error // Broker 上没有这个地址的 agent
    ErrNotVisible      error // 这个地址的 agent 还在，但与服务不在同一个话题
    ErrInboxUnwritable error // 这一次消息没能写进这个地址
)
```

| 方法 | 结果 |
|---|---|
| `Topic` | 专用话题的名字。`Start` 之后始终可用，与服务是否登记到 Broker 无关；`peers.topic` 读不出或写不进的这一次运行里为空串 |
| `Registered` | 服务现在是否已经登记成功：agent 已经登记到 Broker，并且已经加入专用话题，两步都完成才为真。连接断开、Broker 重启或版本对不上时为假，重新登记成功之后为真 |
| `OnRegistered` | 登记一个回调。服务每次登记成功，包括启动之后的第一次和断开之后的重新登记，在后台的登记工作里依次调用已登记的回调，回调都返回之后 `Registered` 才读得到真；正在调用回调期间调用的 `Members` 和 `Send`，等回调都返回之后再按已登记执行。所以调用方在回调里记下的状态，早于它读到登记成功。回调要立即返回，不得等 Broker 或数据库，也不得调用本模块的方法，否则挡住重连。登记回调之前发生的登记不补调，所以调用方先登记回调，再读 `Registered` |
| `Members` | 专用话题里除服务自己以外各 agent 的唯一地址。没有登记成功时返回 `ErrNotRegistered` |
| `Send` | 向 `address` 发送 `text`，只发一次，不重试。SDK 返回 `not_found`、`not_visible` 和 `inbox_unwritable` 时分别返回 `ErrNotFound`、`ErrNotVisible` 和 `ErrInboxUnwritable`，调用方用 `errors.Is` 判断；没有登记成功时返回 `ErrNotRegistered`；其他错误包装之后返回 |

`Send` 成功只表示 Broker 把消息写进了对方的会话，不表示对方读到或处理了。peers 不保存消息，也不重发。向已经退出的进程的地址发送得到 `ErrNotFound`；会话重启之后唯一地址不同，旧地址同样得到 `ErrNotFound`。地址的 agent 还在、但与服务没有共同的话题时得到 `ErrNotVisible`，例如会话上报了地址还没加入专用话题、仍在旧的专用话题里，或者离开了专用话题。`ErrInboxUnwritable` 只说明这一次没有写进去，原因可能是暂时的。本模块只区分错误，地址是否失效由 `notify` 判断。

`session` 只用 `Topic()`；`notify` 用 `Registered()`、`OnRegistered(f)`、`Members(ctx)` 和 `Send(ctx, address, text)`，并按 `ErrNotRegistered`、`ErrNotFound`、`ErrNotVisible`、`ErrInboxUnwritable` 区分错误。`notify` 在自己的 `Start` 里先登记回调，再做启动时的补发；回调记下登记之后的列出还没有做完，再通知 notify 自己的执行者，由它先列一次专用话题，再把启动时的补发再做一次。这次列出做完之前 notify 不发唤醒，登记之前因为没有登记而落空的唤醒和这期间被拦下的唤醒由这次补发带上，见 [notify](design-notify.md#提交之后的信号)。

`peers.enabled` 为假时本模块不装配，`session` 和 `notify` 得到的 `Service` 为空，按没有 peers 处理：服务不向 Broker 登记，`session.register` 和 `session.rename` 的应答没有 `peers_topic`，会话没有[有效的订阅](../../glossary.md)时没有唤醒通道，只靠轮询，见 [host](design-host.md#对业务模块的约定)。`Topic()` 为空串时 `session` 同样不在应答里放 `peers_topic`。

稳定性：以上签名和错误的区分是本模块与 `session`、`notify` 之间的契约。SDK 的导出 API 声明为不稳定，它的变化只改本模块。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| peers SDK `github.com/wangzw/peers/pkg/peers` | 登记 agent，加入和列出话题，发送消息 | 仓库里只有本模块导入它。SDK 要求 Go 1.27，它与 Broker 按同一个发布版本配套 |
| speed（[REF-speed](../../references.md)） | 模块的装配和启停，写日志 | 本模块不访问数据库 |

本模块不依赖任何业务模块，在业务模块依赖顺序的最低一层；`session` 和 `notify` 向下依赖它，符合[架构不变量](../architecture.md#架构不变量)。数据目录的路径由 `host` 在构造时传入，本模块只读写其中的 `peers.topic`。连接哪个 Broker 由 SDK 的缺省选择决定，与会话的 peers 适配器选中的是同一个，没有配置项。

## UML 图

下图是会话加入专用话题、之后被唤醒的过程，7 是之后发给这个会话的一条通知的编号，会话[最近一份查询应答的 `last`](../../glossary.md) 是 5。唤醒消息里的 7 只写进 `woken`，不作 `after`。服务的登记与会话无关，在任何会话登记之前进行；会话的地址经 `session` 保存，本模块不经手。会话对 Broker 的调用经它自己的 peers 工具发出。

```mermaid
sequenceDiagram
    participant S as 会话
    participant B as Broker
    participant SE as session
    participant P as peers
    participant N as notify
    P->>B: 以 devflow-service 登记，加入专用话题
    S->>B: list_agents，读出 self_unique_address
    S->>SE: session.register，带 peers_address
    SE->>P: Topic()
    SE-->>S: 应答带 peers_topic
    S->>B: join_topic，加入专用话题
    N->>P: Send(地址, New notifications up to 7. Call notify.events with woken=7.)
    P->>B: 发送
    B-->>S: 消息写进会话
    S->>N: notify.events，带 after=5 和 woken=7
```

下图是服务在 Broker 上的登记状态。`Registered` 只在“已登记”时为真；“已连上”是 agent 已经登记到 Broker、还没有加入专用话题的状态。离开“已登记”的原因和进入“不生效”的原因都不让服务停止。“不生效”只在 `peers.topic` 读不出或写不进时进入，这一次运行里不再离开。

```mermaid
stateDiagram-v2
    state "未登记" as down
    state "已连上" as connected
    state "已登记" as up
    state "不生效" as off
    [*] --> down: Start 读出或生成专用话题
    [*] --> off: peers.topic 读不出或写不进
    off --> [*]: Stop
    down --> down: 连不上，按 SDK 的退避重试；版本对不上，等这条连接断开再重连
    down --> connected: agent 登记到 Broker
    connected --> connected: 加入专用话题失败，退避之后再加入
    connected --> up: 加入专用话题，调用 OnRegistered 的回调
    connected --> down: 连接断开或 Broker 重启
    up --> down: 连接断开或 Broker 重启
    up --> [*]: Stop
    connected --> [*]: Stop
    down --> [*]: Stop
```

## 核心数据结构

`peers.topic` 是数据目录里的文本文件，位置见 [host](design-host.md#数据目录)：

| 项 | 规定 |
|---|---|
| 内容 | 话题名一行：`devflow-` 加 16 位小写十六进制随机串，例如 `devflow-3f9a0c7be21d4458`，末尾可以有一个换行 |
| 权限 | 0600 |
| 写入 | 只在文件不存在或内容不合格式时写入：先写同一目录里的临时文件并同步到磁盘，再改名为 `peers.topic` |

文件不在数据库里：移走损坏的 `state.db` 从空的账开始时话题名不变，迁移安全快照只复制数据库，不包含它。`peers.enabled` 为假时本模块不读、不写也不删除这个文件。

## 核心算法与流程

### 启动和登记

1. `Start` 读 `peers.topic`。文件不存在就生成话题名并写入；存在而内容不符合上节的格式，同样生成一个新的话题名覆盖写入，并写一条警告日志，写明文件路径。
2. 文件读不出或写不进时，`Start` 写一条警告日志，写明路径，不启动后台的登记工作：这一次运行里 `Topic` 为空串，`Registered` 始终为假，`Members` 和 `Send` 返回 `ErrNotRegistered`。
3. 其余情况下，`Start` 启动后台的登记工作之后返回，不等 Broker。`Start` 不因 peers 的任何故障失败。
4. 后台以固定的 agent 名字 `devflow-service` 连接 SDK 缺省选中的本机 Broker，不在 `AgentOptions.Topics` 里预置专用话题。连不上的按 SDK 的退避重试；版本对不上时 SDK 留着这条连接，等它断开再重连，期间不按退避重试，本模块写一条警告日志；登记之后连接断开的，回到未登记，照样重连。
5. SDK 每次报告 agent 登记完成，本模块在 SDK 的登记回调（`OnRegistered`）里加入专用话题。加入失败的退避之后再加入，期间 `Registered` 为假；连接在这期间断开的，回到第 4 步。加入成功才算登记成功：依次调用 `OnRegistered` 登记的回调，回调都返回之后才把 `Registered` 置为真，这期间调用的 `Members` 和 `Send` 等到置为真之后再执行。重连后的成员恢复依赖 SDK 内存中的话题成员关系，本模块每次都按上面的步骤重新加入专用话题。
6. SDK 交给服务的消息一律丢弃。

话题重新生成，或者 `peers.topic` 丢失之后重新生成时，启动之前已经上报地址的会话还在旧话题里，服务够不着它们。本模块不记录话题换过：`notify` 在每次登记成功之后列出专用话题，这些会话的地址不在列表里，判为失效，它们下一次查询被要求重新上报；会话按 [skill](design-skill.md) 调用 `session.rename` 重新上报，从应答得到新的话题名并加入，见 [notify](design-notify.md)。数据库换回、服务重启和 Broker 重启之后够不着的地址，由同一次列出认出。

## 错误与失败语义

| 情况 | 结果 |
|---|---|
| 本机没有 Broker，或者连不上 | 服务照常启动和运行。`Registered` 为假，`Members` 和 `Send` 返回 `ErrNotRegistered`，后台按 SDK 的退避重连 |
| SDK 与 Broker 的版本对不上 | 服务照常启动和运行，`Registered` 为假，写警告日志。SDK 留着这条连接，等它断开，例如 Broker 换了版本重启，再重连 |
| 加入专用话题失败 | `Registered` 为假，退避之后再加入，不调用 `OnRegistered` 登记的回调 |
| Broker 重启 | 连接断开，回到未登记，重连之后重新登记、加入专用话题，并调用 `OnRegistered` 登记的回调 |
| 发送返回 `not_found`、`not_visible` 或 `inbox_unwritable` | 返回 `ErrNotFound`、`ErrNotVisible` 或 `ErrInboxUnwritable`，由 `notify` 判断地址失效和唤醒失效 |
| 其他发送错误 | 包装之后返回，不重试 |
| `peers.topic` 内容不符合格式 | 生成新的话题名覆盖写入，写警告日志，服务照常启动；旧话题里的会话由 [notify](design-notify.md) 在登记成功之后列出专用话题认出，它们下一次查询被要求重新上报地址，从重新上报的应答得到新话题 |
| `peers.topic` 不存在 | 生成话题名写入，不写警告，服务照常启动；数据目录里原来有这个文件而丢失的，本模块分不出来，同样处理，旧话题里的会话由 [notify](design-notify.md) 在登记成功之后列出专用话题认出，它们下一次查询被要求重新上报地址 |
| `peers.topic` 读不出或写不进 | 写警告日志，写明路径，服务照常启动；这一次运行里 peers 通道不生效，`Topic` 为空串，`Registered` 为假 |
| 有 agent 向服务发消息 | 丢弃 |

## 并发与事务边界

- 本模块不访问数据库，不参与任何事务。`Members` 和 `Send` 要等 Broker 应答，调用方不得在数据库事务里调用它们。
- `Service` 的方法都可以并发调用。
- `Stop` 取消后台的登记工作，断开与 Broker 的连接，等它返回。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 专用话题的生成与 `peers.topic` | 已实现 | `internal/peers/topic.go` |
| 登记到 Broker、加入专用话题与重连 | 已实现 | `internal/peers/adapter_sdk.go`、`internal/peers/service.go`、`internal/peers/registration.go` |
| 列出专用话题与发送消息 | 已实现 | `internal/peers/members.go`、`internal/peers/send.go` |
| 丢弃发给服务的消息 | 已实现 | `internal/peers/adapter_sdk.go` |

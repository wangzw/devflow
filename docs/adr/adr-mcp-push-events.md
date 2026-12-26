# 会话只订阅通知，合并列车不另设事件推送

## 背景

会话需要知道合并段的结果和目标分支的变化。MCP 客户端只在界面显示进度通知（`notifications/progress`），不把进度交给模型，空闲的会话在等待期间不能据此醒来（[ADR-notify-polling](adr-notify-polling.md)）。MCP events 扩展（[REF-mcp-events](../references.md)）提供 `events/list` 与 `events/stream`：客户端发现事件类型并保持订阅，事件到达时叫醒空闲的会话。speed（[REF-speed](../references.md)）的 mcp 模块按这个扩展提供事件类型的声明和订阅。

会话要知道的事只有一份数据：通知。账、外部系统和合并列车的变化都由服务写成通知，按编号保存，发给有关的会话，会话用 `notify.events` 读取。合并列车是服务内的组件，不是独立的服务。devflow 每台机器一个进程，所有项目共用一个名为 `devflow` 的 MCP 服务。

speed 提供推送通知的订阅所需的能力：事件来源适配器 `eventsource.New` 从变更日志流读出事件，`Options.Open` 为每个订阅返回的 `eventsource.Subscription` 除筛选函数 `Match` 之外带可选的 `Recheck`、`Written` 和 `Close`，应用由它们要求立即重新核对订阅、得知写出了哪些事件、在订阅结束时释放为它建立的状态（speed `pkg/changelog/eventsource/eventsource.go`）。实现要求 devflow 依赖的 speed 版本含这些接口（[ADR-speed-capabilities](adr-speed-capabilities.md)）。

客户端的支持情况：opencode 2.5.1 的空闲唤醒与事件送达已验证。Claude Code 的订阅由内置 `McpEvents` 工具发起，需要 2.1.345 及以上、`CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1`、claude.ai Pro、Max 或 Ultra 登录与非 `bypassPermissions`、`dontAsk` 的权限模式，并由用户逐条批准；Team 登录在管理员默认 `disableMcpEvents` 时不可用。

## 考虑过的选项

### 每个模块各有事件类型，按项目和 target 订阅

train 声明自己的事件类型 `train.event`，会话按项目和 target 分别订阅合并列车的事件，通知另有订阅。

**否决**：一个会话要为通知和它关心的每个项目、每个 target 各开一个订阅，订阅的数量随项目和 target 增加，每个订阅还要各自补读漏掉的部分。合并列车是服务内的组件，它的结果作为通知送达，不需要与通知平行的推送。

### 保留进度通知或 HTTP 的 SSE 路由

保留 `train.watch`：MCP 客户端经一次不返回的工具调用收进度通知，非 MCP 客户端读 HTTP 的 SSE 流。

**否决**：进度通知只在界面显示，不交给模型，叫不醒等待中的会话。HTTP 的 SSE 路由没有使用方：Dashboard 轮询 `GET /api/v1/dashboard` 和观察面的只读视图，不读事件流，要按位置回读合并列车事件的调用方读 `observe.changes`，会话走 MCP。保留它就多一条推送路径，要单独维护会话的识别、截断和排空。

### 唯一的事件类型 notify.event

`devflow` MCP 服务下只声明一个事件类型 `notify.event`，推送发给订阅会话的通知。

**采纳**，见决策。

## 决策

采纳唯一的事件类型 `notify.event`。

- 会话的订阅只有 `notify.event` 一个，由 `notify` 声明。事件来源用 speed 的事件来源适配器从变更日志流 `notify.notifications` 读出，不另写推送；事件的游标是流的位置，也就是通知编号（[ADR-notify-numbers-on-changelog](adr-notify-numbers-on-changelog.md)）。
- 订阅只推送发给订阅会话的通知，载荷与 `notify.events` 返回的同一条通知相同，编码之后超过 16 KiB 的裁剪并标明，完整内容由查询取得。
- 事件 ID 是通知编号、一个 `-` 和通知保存时刻的 UTC Unix 纳秒数，同一条通知每次推送 ID 相同，库从备份恢复或从空库重建之后同号的新通知 ID 不同。
- 守卫是只读操作 `notify.state`，不导出为 MCP 工具：当前标识准许，没有登记的标识拒绝，被接替的标识答 `taken-over`，打开被拒或订阅结束时客户端得到被接替的原因。会话被接替时，被接替的标识上的订阅立即重新核对，守卫答 `taken-over`，订阅随之结束，接替提交之后的通知不再推给它；订阅不由事件来源自己以结束事件终止，谁能订阅只由守卫判定。
- 推送不确认，确认只经 `notify.events` 的 `after`（[ADR-notify-polling](adr-notify-polling.md)）。推送也不改变会话的[已读位置](../glossary.md)和[交出位置](../glossary.md)。
- 服务判断不了推送有没有到模型，凭会话因推送而来查询时带回的推送编号 `pushed` 确认订阅：还开着的订阅写出的通知里，写出时刻晚于会话最近一次确认、通知保存时刻 `created_at` 不早于那次确认的，是未确认的写出；每一次未确认的写出各自计时限，其中任何一次写出满时限仍没有带回相符的 `pushed` 的，订阅在那一刻判为失效，不因为期间又写出新的通知而推迟，回到 peers 唤醒，带回相符的 `pushed` 才恢复；peers 唤醒带回的 `woken` 只确认 peers 唤醒，不确认也不恢复订阅（[ADR-peers-wake](adr-peers-wake.md)）。
- train 不声明事件类型，没有 `train.event`，也没有 HTTP 的 `train.watch` 路由。

## 后果

合并列车的结果和其他通知一样，经 `notify.events` 读取，有[有效的订阅](../glossary.md)的会话也经 `notify.event` 收到推送。推送本身就是[唤醒](../glossary.md)；订阅没有写出的通知仍经 peers（[REF-peers](../references.md)）唤醒，两条[唤醒通道](../glossary.md)按通知分工（[ADR-peers-wake](adr-peers-wake.md)），两条都没有的会话只靠轮询。截断、越过时间下限和丢失的推送只让会话多查询一次，通知不丢。

**接受的代价：**

- 订阅要客户端支持 MCP events 扩展，并在协商到 MCP `2026-07-28` 时携带 `io.modelcontextprotocol/events` 能力；不支持的客户端只能靠 peers 唤醒或轮询。Team 登录的 Claude Code 用不了订阅。
- 用 `tools/call` 调用 `train.watch` 的流程失效，得到未知工具的协议错误；读 HTTP SSE 流的调用方没有替代的推送。
- 合并列车不发通知的过程事件没有任何推送，要看过程的调用方读 `train.status` 或 `observe.changes`；Dashboard 不读事件，轮询观察面的只读视图。
- 写出不等于客户端收到，也不等于到了模型。客户端不把事件交给模型的，或者会话执行的一步超过确认时限、其间没有处理推送的事件的，订阅判为失效，同一条通知再经 peers 唤醒一次，会话多查询一次。
- 订阅打开之后筛选通知时读取出错的，speed 退避重试这次读取，不跳过这条通知；其间它照常经 peers 唤醒，故障消除之后又推送，会话对同一条通知多查询一次。带游标打开时第一页读取出错的，打开失败，由客户端重新打开。
- 不带游标打开的订阅从流的末尾推起，打开之前的[未读](../glossary.md)由会话打开之后的那次查询取回。
- 库从备份恢复或从空库重建之后，客户端带旧游标重新订阅之前新通知已使流的位置不小于这个游标的，编号不大于游标的新通知不推送，也不标截断，由 peers 唤醒或之后的查询取回。新通知恰好与旧库里同号的那条保存时刻也相同的（系统时钟调回时可能），事件 ID 相同，客户端丢掉它，由之后的查询取回。
- 接替提交之前已经通过筛选、提交之后才写出的那一条事件送到被接替的进程；接替它的进程照常经查询取到这条通知。
- 裁剪过的推送只带通知的一部分，会话要再查询才能看到全文。

## 失效条件

- MCP events 扩展或协议修订改变事件发现、订阅帧或错误语义。
- 出现需要直接接收合并列车事件推送的非 MCP 使用方。

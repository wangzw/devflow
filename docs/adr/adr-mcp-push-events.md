# 会话只订阅通知，合并列车不另设事件推送

## 背景

会话需要知道合并段的结果和目标分支的变化。MCP 客户端只在界面显示进度通知（`notifications/progress`），不把进度交给模型，空闲的会话在等待期间不能据此醒来（[ADR-notify-polling](adr-notify-polling.md)）。MCP events 扩展（[REF-mcp-events](../references.md)）提供 `events/list` 与 `events/stream`：客户端发现事件类型并保持订阅，事件到达时叫醒空闲的会话。speed（[REF-speed](../references.md)）的 mcp 模块按这个扩展提供事件类型的声明和订阅。

会话要知道的事只有一份数据：通知。账、外部系统和合并列车的变化都由服务写成通知，按编号保存，发给有关的会话，会话用 `notify.events` 读取。合并列车是服务内的组件，不是独立的服务。devflow 每台机器一个进程，所有项目共用一个名为 `devflow` 的 MCP 服务。

推送通知的订阅以 speed 现在没有的几项能力为前提（[ADR-speed-capabilities](adr-speed-capabilities.md)）。

客户端的支持情况：opencode 2.5.1 的空闲唤醒与事件送达已验证。Claude Code 的订阅由内置 `McpEvents` 工具发起，需要 2.1.345 及以上、`CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1`、claude.ai Pro、Max 或 Ultra 登录与非 `bypassPermissions`、`dontAsk` 的权限模式，并由用户逐条批准；Team 登录在管理员默认 `disableMcpEvents` 时不可用。

## 考虑过的选项

### 每个模块各有事件类型，按项目和 target 订阅

train 声明自己的事件类型 `train.event`，会话按项目和 target 分别订阅合并列车的事件，通知另有订阅。

**否决**：一个会话要为通知和它关心的每个项目、每个 target 各开一个订阅，订阅的数量随项目和 target 增加，每个订阅还要各自补读漏掉的部分。合并列车是服务内的组件，它的结果作为通知送达，不需要与通知平行的推送。

### 保留进度通知或 HTTP 的 SSE 路由

保留 `train.watch`：MCP 客户端经一次不返回的工具调用收进度通知，非 MCP 客户端读 HTTP 的 SSE 流。

**否决**：进度通知只在界面显示，不交给模型，叫不醒等待中的会话。HTTP 的 SSE 路由没有使用方：Dashboard 和观察面按位置读 `observe.changes`，会话走 MCP。保留它就多一条推送路径，要单独维护会话的识别、截断和排空。

### 唯一的事件类型 notify.event

`devflow` MCP 服务下只声明一个事件类型 `notify.event`，推送发给订阅会话的通知。

**采纳**，见决策。

## 决策

采纳唯一的事件类型 `notify.event`。

- 会话的订阅只有 `notify.event` 一个。它的设计和实现等 speed 提供所需的能力（[ADR-speed-capabilities](adr-speed-capabilities.md)）；在那之前服务不声明任何 MCP 事件类型。
- train 不声明事件类型，没有 `train.event`，也没有 HTTP 的 `train.watch` 路由。

## 后果

合并列车的结果和其他通知一样，经 `notify.events` 读取。`notify.event` 实现之前没有订阅推送，[唤醒](../glossary.md)只有经 peers（[REF-peers](../references.md)）一条[唤醒通道](../glossary.md)（[ADR-peers-wake](adr-peers-wake.md)），其余的会话只靠轮询。

**接受的代价：**

- 订阅要客户端支持 MCP events 扩展，并在协商到 MCP `2026-07-28` 时携带 `io.modelcontextprotocol/events` 能力；不支持的客户端只能靠 peers 唤醒或轮询。Team 登录的 Claude Code 用不了订阅。
- 用 `tools/call` 调用 `train.watch` 的流程失效，得到未知工具的协议错误；读 HTTP SSE 流的调用方没有替代的推送。
- 合并列车不发通知的过程事件没有任何推送，要看过程的调用方读 `train.status`，Dashboard 读 `observe.changes`。

## 失效条件

- MCP events 扩展或协议修订改变事件发现、订阅帧或错误语义。
- 出现需要直接接收合并列车事件推送的非 MCP 使用方。

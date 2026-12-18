# telemetry 模块

`telemetry` 位于 `internal/telemetry`。它只调用 [session](design-session.md)，只被 [dashboard](design-dashboard.md) 调用，与 [ledger](design-ledger.md)、[notify](design-notify.md) 和 [reconcile](design-reconcile.md) 互不调用。它接收用启动脚本启动的会话由 Claude Code 发出的[遥测](../../glossary.md)（[REF-claude-code-monitoring](../../references.md)），按资源属性里的会话标识认出会话，只留下白名单里的内容，分批写进数据库，并维护每个会话每天的汇总和原始遥测的保留期。它不认识条目和事件，不提供 MCP 工具，除了“有没有收到”之外不向 Dashboard 提供遥测的内容。可以把它看成一间只收熟人来信的收发室：信先放进筐里，每隔几秒整批归档，归档时顺手记进每天的流水账，原件存满保留期就销毁，流水账一直留着。

先读核心概念、[保存的内容](#保存的内容)和走查；接收地址、表和错误供查阅。

## 核心概念

接收和写入分成两半，中间是内存里的队列。接收的一半在 HTTP 处理函数里：解码，认出会话，按白名单筛掉不保存的内容，放进队列，立即应答，不写数据库。写入的一半只有一个后台写者：它每隔几秒取出一批，在一个短的写事务里插入原始遥测并更新汇总，两批之间留出间隔。遥测由服务接收、与账存在同一个数据库里（[ADR-telemetry-in-service](../../adr/adr-telemetry-in-service.md)），这样安排使遥测再多，记账的写事务也不用久等写锁。

遥测是尽力而为的。队列满了、标识对不上、服务停着，遥测就丢，只按天和原因记下丢了多少。工作的事实仍以账和[等待记录](../../glossary.md)为准；以后回放时，丢弃的计数和 [reconcile](design-reconcile.md) 记下的服务没有运行的时段，说明哪一段的遥测不全。

保存的内容是白名单：只有[保存的内容](#保存的内容)列出的指标、事件和属性才写入，其余一律丢掉，Claude Code 以后增加的种类和属性也一样，要保存就先改这张表。

## 职责

- 提供接收地址 `/otel/v1/metrics` 和 `/otel/v1/logs`，按 OTLP 的 HTTP 方式和 protobuf 编码应答（[REF-otlp](../../references.md)）。
- 按资源属性 `devflow.session` 里的会话标识找到会话，已被接替的标识也算（REQ-telemetry-001、REQ-telemetry-002）。还没有登记的标识先暂存在内存里，登记之后再归属（REQ-telemetry-003）；没有标识的和一直没有登记的丢弃并计数（REQ-telemetry-004）。
- 只保存白名单里的指标、事件和属性（REQ-telemetry-005 至 REQ-telemetry-012）。
- 分批写入原始遥测，在同一个事务里更新每个会话每天的汇总；重复送来的同一条只算一次（REQ-telemetry-013）。
- 每天删除超过保留期的原始遥测，汇总不删（REQ-telemetry-014、REQ-telemetry-015、REQ-telemetry-016）。
- 队列满或写入失败时丢弃遥测并计数，不挡住记账（REQ-telemetry-017）。
- 给 Dashboard 提供每个会话最近一次收到遥测的时刻（REQ-dashboard-022）。

### 非职责

- 打开遥测，设定出口和带会话标识的资源属性，由启动脚本负责，见 [skill](design-skill.md#启动脚本)（REQ-telemetry-018、REQ-telemetry-019、REQ-telemetry-020）。
- 认出标识属于哪个会话，会话的登记、接替和改名，由 [session](design-session.md) 负责。
- 监听、端点的前缀和 `Host` 请求头的检查，由 [host](design-host.md) 负责。
- 用遥测回放和统计。
- 接收 trace，接收没有经过启动脚本启动的会话的遥测，补收服务停止期间的遥测。

## 外部接口契约

### 接收地址

| 地址 | 请求体 |
|---|---|
| `POST /otel/v1/metrics` | `ExportMetricsServiceRequest` |
| `POST /otel/v1/logs` | `ExportLogsServiceRequest` |

请求和应答都是二进制的 protobuf，`Content-Type` 为 `application/x-protobuf`；请求体可以用 gzip 压缩，写明 `Content-Encoding: gzip`（[REF-otlp](../../references.md)）。两个地址在 `host` 的 `otel` 端点上，不经过 `session` 的中间件，不要求 `Devflow-Session` 请求头，不导出为 MCP 工具，也不列进 `/openapi.json`。会话标识由请求体里的资源属性带来。

| 情况 | 应答 |
|---|---|
| `Content-Type` 不是 `application/x-protobuf` | 415 |
| 请求体超过 4 MiB，或者解压之后超过 16 MiB | 413 |
| 解不开 | 400 |
| 服务正在停止 | 503 |
| 全部收下，包括暂存的和不在白名单里而不保存的 | 200，`partial_success` 不设 |
| 处理请求时就丢弃了一部分 | 200，`partial_success` 写明这次丢弃的条数（`rejected_data_points` 或 `rejected_log_records`）和英文的原因 |

应答之后才丢弃的不再告诉客户端，只计入 `telemetry_drops` 和日志，见[筛选与限量](#筛选与限量)。按 OTLP 的规定，客户端对部分成功和除 408、429、502、503、504 以外的失败都不重发。服务只在停止时返回 503。原因里不写会话标识。

### 会话标识

资源属性 `devflow.session` 的值就是会话的 `DEVFLOW_SESSION`，由启动脚本放进 `OTEL_RESOURCE_ATTRIBUTES`。Claude Code 把这里的属性既放在资源上，也放在每个数据点和事件上（[REF-claude-code-monitoring](../../references.md)），服务只读资源上的。空值，以及以 `${` 开头、以 `}` 结尾的值，按没有处理。

### 供其他模块调用

```go
type Service interface {
    // 每个会话最近一次收到、并已写入的遥测的接收时刻，取自长期保留的 telemetry_sessions；没有的不在结果里
    LastReceived(tx *gorm.DB, sessions []session.SessionID) (map[session.SessionID]time.Time, error)
}
```

接收时刻是请求到达服务的时刻，取自服务的时钟，先暂存、后归属的遥测也用它到达的时刻。`dashboard` 用它判断会话登记之后有没有收到遥测。原始遥测和汇总的表只由本模块读写，以后的回放和统计通过本模块另加的接口读取。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [session](design-session.md) | `ByKey`，由标识找到会话，包括已被接替的标识 | 只依赖下层，符合[架构不变量](../architecture.md#架构不变量) |
| `internal/clock` | 接收时刻、批写的间隔、暂存的到期、每天清理的时刻 | 测试时换成可控的时钟 |
| speed（[REF-speed](../../references.md)） | 登记路由，访问数据库，写日志 | 处理函数只开只读事务 |
| OTLP（[REF-otlp](../../references.md)）的 protobuf 定义 | 解码请求，编码应答 | — |
| Claude Code（[REF-claude-code-monitoring](../../references.md)） | 发出遥测的一方 | 指标和事件的名字、属性以它的说明为准 |

## UML 图

```mermaid
sequenceDiagram
    participant C as Claude Code
    participant H as 接收的处理函数
    participant S as session
    participant Q as 队列和暂存
    participant W as 写者
    participant D as 数据库
    C->>H: POST /otel/v1/logs，大约每 5 秒一次
    H->>H: 解码，取出 devflow.session，按白名单筛选
    H->>S: ByKey(标识)，只读事务
    alt 找到会话
        H->>Q: 带着会话编号放进队列
    else 还没有登记
        H->>Q: 按标识暂存，10 分钟到期
    end
    H-->>C: 200，处理时就丢弃的写在 partial_success 里
    loop 每 5 秒，或者攒满一批
        W->>Q: 取出一批；暂存里已经登记的标识换成会话编号
        W->>D: 一个写事务：建立新的 run，插入原始遥测，更新汇总和最近收到的时刻
        W->>W: 提交之后，才把新的 run 记进标识到 run 的缓存
    end
```

处理函数不取写锁，应答不等写入。写者是遥测各表唯一的写入者，清理也由它在两批之间执行，所以遥测从不同时占用两个写事务。

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `telemetry_runs` | 一个会话标识送来的遥测。会话每启动或恢复一次换一个标识，所以一行大致对应 Claude Code 的一个进程 | `id`、`session_id`、`first_received_at`、`last_received_at` |
| `telemetry_events` | 一条事件 | `id`、`run_id`、`session_id`、`name`、`sequence`、`at`、`received_at`、`attrs`。`run_id` 和 `sequence` 一起唯一 |
| `telemetry_points` | 一个指标的一个数据点 | `id`、`run_id`、`session_id`、`metric`、`start_at`、`at`、`value`、`attrs`、`attrs_hash`。`run_id`、`metric`、`attrs_hash`、`start_at` 和 `at` 一起唯一 |
| `telemetry_daily` | 一个会话一天的汇总 | `session_id`、`day`，以及下文的各个数 |
| `telemetry_daily_tokens` | 一个会话一天里一个模型一类 token 的合计 | `session_id`、`day`、`model`、`type`、`tokens` |
| `telemetry_daily_tools` | 一个会话一天里一个工具的调用 | `session_id`、`day`、`tool_name`、`calls`、`failures`、`duration_ms` |
| `telemetry_sessions` | 一个会话最近一次收到遥测的时刻 | `session_id`、`last_received_at` |
| `telemetry_drops` | 一天里一种原因丢弃的条数 | `day`、`reason`、`records` |
| `telemetry_state` | 清理的进度 | `last_cleanup_at`、`last_retention` |

- 会话标识不写进任何一张表。标识到会话编号、标识到 `telemetry_runs` 的对应都只在内存里，服务重启之后，同一个标识再送来遥测就得到新的一行 run。
- `sequence` 是事件的 `event.sequence`，Claude Code 在每个进程里递增；`at` 是事件的 `event.timestamp`，数据点的 `at` 是它的结束时刻，`start_at` 是开始时刻。`attrs` 是白名单里的属性，JSON 对象。
- `day` 是 `at` 在本机时区的日期。
- `telemetry_daily` 的数：最早和最晚的 `at`，启动次数，按 `user` 和 `cli` 分的活跃秒数，模型请求数、请求出错数、拒绝数、重试用尽数，工具调用数和失败数，权限决定的接受数和拒绝数，增加和删除的代码行数，提交数，PR 数，上下文压缩的次数和压缩前后 token 的合计，子 agent 的个数和总耗时，提示的次数和长度的合计。
- token 的合计取自指标 `claude_code.token.usage`，不从请求事件相加，因为 Claude Code 说明 token 的合计以这个指标为准（[REF-claude-code-monitoring](../../references.md)）。启动脚本要求按增量报告这个指标，所以每个数据点直接加进合计。
- `telemetry_runs`、`telemetry_events` 和 `telemetry_points` 按保留期删除；`telemetry_daily`、`telemetry_daily_tokens`、`telemetry_daily_tools`、`telemetry_sessions` 和 `telemetry_drops` 长期保留，所以过了保留期，`LastReceived` 仍有结果。

### 保存的内容

各指标保存值和下列属性：

| 指标 | 保存的属性 |
|---|---|
| `claude_code.session.count` | `start_type` |
| `claude_code.lines_of_code.count` | `type`、`model` |
| `claude_code.pull_request.count`、`claude_code.commit.count` | 无 |
| `claude_code.token.usage` | `type`、`model`、`query_source`、`speed`、`effort`、`agent.name`、`mcp_server.name`、`mcp_tool.name` |
| `claude_code.code_edit_tool.decision` | `tool_name`、`decision`、`source`、`language` |
| `claude_code.active_time.total` | `type` |

各事件保存下列属性：

| 事件 | 保存的属性 |
|---|---|
| `user_prompt` | `prompt_length`、`delivery.mode`、`command_source` |
| `assistant_response` | `response_length`、`model`、`request_id`、`tool_use_id`、`query_source` |
| `tool_result` | `tool_name`、`tool_use_id`、`request_id`、`success`、`duration_ms`、`error_type`、`decision_type`、`decision_source`、`tool_input_size_bytes`、`tool_result_size_bytes`、`mcp_server_scope` |
| `api_request` | `model`、`duration_ms`、`ttft_ms`、`input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_creation_tokens`、`cache_creation_5m_tokens`、`cache_creation_1h_tokens`、`request_id`、`client_request_id`、`request_status`、`speed`、`query_source`、`effort`、`agent.name`、`mcp_server.name`、`mcp_tool.name` |
| `api_error` | `model`、`status_code`、`duration_ms`、`attempt`、`request_id`、`client_request_id`、`speed`、`query_source`、`effort`、`agent.name`、`mcp_server.name`、`mcp_tool.name` |
| `api_refusal` | `model`、`request_id`、`query_source`、`speed`、`attempt`、`effort`、`server_fallback_hop`、`has_category`、`category`、`has_explanation`、`agent.name`、`mcp_server.name`、`mcp_tool.name` |
| `api_retries_exhausted` | `model`、`status_code`、`total_attempts`、`total_retry_duration_ms`、`speed` |
| `tool_decision` | `tool_name`、`tool_use_id`、`request_id`、`decision`、`tool_source`、`source`、`classifier_verdict`、`permission_mode` |
| `permission_mode_changed` | `from_mode`、`to_mode`、`trigger` |
| `compaction` | `trigger`、`success`、`duration_ms`、`pre_tokens`、`post_tokens`、`precompute_reuse` |
| `subagent_completed` | `agent_type`、`agent.source`、`is_built_in`、`is_async`、`total_tokens`、`total_tool_uses`、`duration_ms`、`model`、`final_model`、`model_swapped` |
| `mcp_server_connection` | `status`、`transport_type`、`server_scope`、`duration_ms`、`error_code`、`is_plugin` |
| `internal_error` | `error_name`、`error_code` |
| `hook_execution_start` | `hook_event`、`num_hooks` |
| `hook_execution_complete` | `hook_event`、`num_hooks`、`num_success`、`num_blocking`、`num_non_blocking_error`、`num_cancelled`、`total_duration_ms` |
| `plugin_loaded` | `plugin.scope`、`enabled_via`、`has_hooks`、`has_mcp` |
| `auth` | `action`、`success` |

事件和数据点另外保存这几个通用属性：`app.version`、`terminal.type`，以及只出现在事件上的 `prompt.id`、`agent_id`、`parent_agent_id` 和 `workflow.run_id`。`event.timestamp` 和 `event.sequence` 存进 `at` 和 `sequence`。

`api_request` 记录每次模型请求，包括失败和取消的请求；请求失败时另有对应的 `api_error` 事件，记录状态码和尝试次数，不带 token。

不保存的有以下几类，满足其中一条的属性或种类一律丢掉，Claude Code 打开了相应的导出也一样：

- 对话和工具的内容（REQ-telemetry-010）：提示词、回复、工具的参数、输入和输出、出错的全文，事件 `api_request_body`、`api_response_body`、`managed_settings_resolved`。
- 费用和 skill 名（REQ-telemetry-011）：指标 `claude_code.cost.usage`，属性 `cost_usd`、`cost_usd_micros`、`skill.name`，事件 `skill_activated`。
- 身份和机器（REQ-telemetry-012）：`user.*`、`organization.id`、`session.id`、`ccr.*`、`host.*`、`vcs.*`、`workspace.host_paths`、`client.platform`，以及 `OTEL_RESOURCE_ATTRIBUTES` 里 `devflow.session` 以外的键。
- 名字可能指向本机的配置、而本模块用不到的：`plugin.name`、`marketplace.name`、`plugin_id_hash`、`command_name`、`hook_name`、`server_name`、`workflow.name`。
- 不在指标和事件的保存表里的指标、事件和属性，例如 `safety_event`、`at_mention`、`feedback_survey`。

属性的值超过 200 个字符的不保存，换成空值，防止名单里的属性意外带出内容。

## 核心算法与流程

### 走查

engineer-1 用启动脚本启动，标识是 `7f3a`。初始状态：遥测的各表都是空的。

| 时刻 | 发生了什么 | 内存里 | 写入之后的表 |
|---|---|---|---|
| 10:00:05 | 一批事件到达：`user_prompt`（序号 1）、`api_request`（序号 2，输入 9000、输出 600 token）。`ByKey` 找不到 `7f3a` | 两条暂存在 `7f3a` 下，10:10:05 到期 | 不变 |
| 10:00:30 | engineer-1 登记名字，得到会话 2 | 不变 | 不变 |
| 10:00:35 | 写者取批，发现 `7f3a` 已属于会话 2 | 暂存清空；事务提交之后，写者的缓存记下 `7f3a` 对应 run 5 | `telemetry_runs`：5，会话 2，最早和最晚收到都是 10:00:05。`telemetry_events`：序号 1、2。`telemetry_daily`：提示 1 次，请求 1 次。`telemetry_sessions`：会话 2 最近收到 10:00:05 |
| 10:00:40 | 一批事件到达：`tool_result`（`Bash`，失败，序号 3）、`api_request`（序号 4）、`assistant_response`（序号 5） | 放进队列 | 10:00:45 写入：事件多 3 条；请求 2 次；`telemetry_daily_tools`：`Bash` 调用 1 次、失败 1 次；run 5 和会话 2 最近收到 10:00:40 |
| 10:01:00 | 一批指标到达：`claude_code.token.usage` 三个增量数据点，输入 21000、输出 1500、读缓存 30000 | 放进队列 | `telemetry_points` 3 条；`telemetry_daily_tokens` 各类相应增加；run 5 和会话 2 最近收到 10:01:00 |
| 10:01:03 | 同一批指标因客户端超时重发 | 放进队列 | 三个数据点与已有的重复，插入不生效，汇总不变 |
| 10:11:00 | Dashboard 读取 | — | `LastReceived` 从 `telemetry_sessions` 给出 10:01:00，晚于会话 2 登记名字的 10:00:30，不标“没有收到遥测” |

### 认出会话

1. 从每个 `ResourceLogs` 或 `ResourceMetrics` 的资源属性取出 `devflow.session`。没有的，这部分记录丢弃，原因记为 `no-session-key`。
2. 处理函数先查自己缓存的标识到会话编号，没有就在只读事务里调用 `session.ByKey`，找到的记进缓存。记录带着标识和会话编号放进队列，标识只在内存里。缓存最多 1000 个标识，最久没用的先去掉，去掉之后再用 `ByKey` 查。处理函数不建立 run。
3. 找不到的按标识暂存，每条从到达起 10 分钟到期，暂存合计最多 5000 条或 8 MiB。超过时，新到的丢弃，原因记为 `buffer-full`。
4. 写者每一轮都用 `ByKey` 重查暂存里的标识。已经登记的，记录带着会话编号转入队列，run 在写入时建立；到期仍没有登记的丢弃，原因记为 `unregistered`。

标识被接替之后，旧进程仍可能发来遥测，`ByKey` 找到的是同一个会话，所以照样归在它名下（REQ-telemetry-002）。暂存只在内存里，服务停止时里面的记录丢弃。有序停止时按 `stopped` 计入丢弃的条数；进程被杀时不计。

### 筛选与限量

- 按[保存的内容](#保存的内容)筛选。不在白名单里的种类不保存，按收下应答，丢弃计数的原因记为 `not-kept`，以便看出 Claude Code 新增了什么。
- 一个请求最多处理 10000 条记录，多出的丢弃，原因记为 `too-many`。
- 每个标识每分钟最多 3000 条记录，按令牌桶计算，超过的丢弃，原因记为 `rate-limited`。
- 队列合计最多 50000 条或 32 MiB，满了的丢弃，原因记为 `queue-full`。

`no-session-key`、`too-many`、`rate-limited`、`buffer-full` 和 `queue-full` 在处理请求时就能确定，写进这次应答的 `partial_success`。`unregistered`、`write-failed` 和 `stopped` 在应答之后才发生，只计入 `telemetry_drops` 和日志。`not-kept` 按收下应答。每种原因都计入 `telemetry_drops`。

### 写入

写者每 5 秒醒来一次，队列攒满 200 条或 256 KiB 时提前醒来。每一轮：

1. 重查暂存，见[认出会话](#认出会话)第 4 步。
2. 从队列取出最多 200 条、256 KiB。
3. 开一个写事务：给这一批里写者缓存中没有的标识建 `telemetry_runs` 的行；逐条插入原始遥测，与已有的重复时不插入；只为真正插入的记录更新汇总；更新 run 和 `telemetry_sessions` 的最近收到时刻；把这一轮的丢弃计数加进 `telemetry_drops`。
4. 事务超过 50 毫秒的，下一轮的批量减半，不少于 20 条；连续三轮不超过的，逐步恢复到 200 条。
5. 至少等 100 毫秒再开下一个事务，让记账的写事务先取得写锁。

写事务失败的，例如等锁超过 5 秒或磁盘写满，这一批丢弃，原因记为 `write-failed`，写一条警告日志，不重试，免得积压越滚越大。

写者自己缓存标识到 run 的对应，只在写事务提交之后才把新建的 run 记进缓存；事务失败的不记，所以缓存里不会有指向不存在的 run 的对应。只有写者建立 run，同一个标识的几个请求同时到达，也只在写者这里建一次。这份缓存最多 1000 个标识，最久没用的先去掉。

重复送来的同一条由唯一约束挡住：事件按 run 和序号，数据点按 run、指标、属性和起止时刻。服务重启之后，或者写者的缓存去掉了这个标识之后，同一个标识对应新的 run，所以恰好跨越这一刻的重发会再算一次。

### 清理

每天本机时间 4 点清理一次。服务启动时，`last_cleanup_at` 早于 24 小时之前的，或者配置的保留期比 `last_retention` 短的，立即在后台补做一次，不挡启动和 `/ready`；所以保留期改短之后重启，不用等到 4 点（REQ-telemetry-015）。清理由写者在两批之间执行：

1. 删除 `at` 早于“现在减保留期”的原始事件和数据点，每次最多 1000 行，各用一个写事务，之间至少等 100 毫秒。
2. 删除已经没有原始遥测、最晚收到早于“现在减保留期”的 `telemetry_runs`。
3. 一轮最多 10 分钟，没有删完的，10 分钟之后再做一轮，直到删完。删完之后写 `last_cleanup_at` 和这次用的保留期 `last_retention`。

汇总在写入原始遥测的同一个事务里更新，删除时不用重算，汇总因此不受删除影响（REQ-telemetry-016）。保留期是配置项 `telemetry.retention`，见 [host](design-host.md#配置)（REQ-telemetry-014、REQ-telemetry-015）。

清理不整理数据库文件：删除空出的页由以后的写入使用，文件大小停在保留期内的水位。要缩小文件，先停下服务，手工整理之后再启动。

## 错误与失败语义

- 接收地址的应答见[接收地址](#接收地址)。服务停着时连接失败，Claude Code 在后台导出，会话不受影响，这段时间的遥测丢失；它在自己那一侧怎样重试和丢弃，以 Claude Code 为准，由验收确认。
- 遥测的写入失败只丢遥测，不影响记账和查询（REQ-telemetry-017）。
- 日志按批记录写入的耗时和每种原因丢弃的条数，不写会话标识，也不写遥测的内容。
- 数据库损坏、用户从空的账重新开始时，遥测随之丢失，见 [host](design-host.md#数据库损坏)。

## 并发与事务边界

- 接收的处理函数并发执行，只开只读事务，不写数据库。处理函数的标识到会话的缓存、暂存和队列在内存里，由一把锁保护，持锁时不访问数据库。标识到 run 的缓存只由写者使用。
- 写者是遥测各表唯一的写入者，写入和清理不同时进行。遥测的写事务不涉及账的表，账的写事务也不涉及遥测的表。
- 写事务开始时取得写锁，与其他模块一样等锁最多 5 秒。
- 停止时，`host` 先不再接收请求；写者再把队列里剩下的写完，最多 5 秒，没有写完的和暂存里的按 `stopped` 计数丢弃。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 接收地址、解码和应答 | 未实现 | — |
| 认出会话和暂存 | 未实现 | — |
| 白名单和限量 | 未实现 | — |
| 批量写入和汇总 | 未实现 | — |
| 清理 | 未实现 | — |
| `LastReceived` | 未实现 | — |

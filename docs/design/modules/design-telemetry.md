# telemetry 模块

`telemetry` 位于 `internal/telemetry`。它调用 [ledger](design-ledger.md) 和 [session](design-session.md)，被 [dashboard](design-dashboard.md) 和 [stats](design-stats.md) 调用，与 [notify](design-notify.md) 和 [reconcile](design-reconcile.md) 互不调用。它接收用启动脚本启动的会话由 Claude Code 发出的[遥测](../../glossary.md)（[REF-claude-code-monitoring](../../references.md)），按资源属性里的会话标识认出会话，只留下白名单里的内容，分批写进数据库，并维护每个会话每天的汇总和原始遥测的保留期。它还按账上的 [agent 归属](../../glossary.md)把模型请求的 token 算到单元上，并给回放和统计提供读取的方法。它不推导条目的状态，不提供 MCP 工具。可以把它看成一间只收熟人来信的收发室：信先放进筐里，每隔几秒整批归档，归档时顺手记进每天的流水账，按信封上写的部门记进各部门的账页，原件存满保留期就销毁，流水账和账页一直留着。

先读核心概念、[保存的内容](#保存的内容)和走查，再读 [token 的归属](#token-的归属)；接收地址、表和错误供查阅。

## 核心概念

接收和写入分成两半，中间是内存里的队列。接收的一半在 HTTP 处理函数里：解码，认出会话，按白名单筛掉不保存的内容，放进队列，立即应答，不写数据库。写入的一半只有一个后台写者：它每隔几秒取出一批，在一个短的写事务里插入原始遥测并更新汇总，两批之间留出间隔。遥测由服务接收、与账存在同一个数据库里（[ADR-telemetry-in-service](../../adr/adr-telemetry-in-service.md)），这样安排使遥测再多，记账的写事务也不用久等写锁。

遥测是尽力而为的。队列满了、标识对不上、服务停着，遥测就丢，只按天和原因记下丢了多少。工作的事实仍以账和[等待记录](../../glossary.md)为准；以后回放时，丢弃的计数和 [reconcile](design-reconcile.md) 记下的服务没有运行的时段，说明哪一段的遥测不全。

保存的内容是白名单：只有[保存的内容](#保存的内容)列出的指标、事件和属性才写入，其余一律丢掉，Claude Code 以后增加的种类和属性也一样，要保存就先改这张表。

模型请求的事件带着发出它的 agent、上级 agent 和所在 Workflow 运行的编号，但不带单元。会话启动 Workflow 或派出 subagent 之后，把编号登记为 agent 归属；写者写入一次请求时，顺着这几个编号找最近一级登记过的，把 token 算到那条归属上，找不到的分成主会话的[调度开销](../../glossary.md)和[没有归属的 token](../../glossary.md)（[ADR-tokens-by-agent-link](../../adr/adr-tokens-by-agent-link.md)）。归属登记得晚、或者撤销了，写者按账的变化把原始遥测还在的请求重新算一遍。按归属和按天的合计长期保留，原始遥测删除之后单元的 token 仍在。

## 职责

- 提供接收地址 `/otel/v1/metrics` 和 `/otel/v1/logs`，按 OTLP 的 HTTP 方式和 protobuf 编码应答（[REF-otlp](../../references.md)）。
- 按资源属性 `devflow.session` 里的会话标识找到会话，已被接替的标识也算（REQ-telemetry-001、REQ-telemetry-002）。还没有登记的标识先暂存在内存里，登记之后再归属（REQ-telemetry-003）；没有标识的和一直没有登记的丢弃并计数（REQ-telemetry-004）。
- 只保存白名单里的指标、事件和属性（REQ-telemetry-005 至 REQ-telemetry-012）。
- 序号缺失或无效的事件丢弃并计数，不保存，也不当作重复，显式 0 和负数是有效序号（REQ-telemetry-029）。
- 分批写入原始遥测，在同一个事务里更新每个会话每天的汇总；重复送来的同一条只算一次（REQ-telemetry-013）。
- 每天删除超过保留期的原始遥测，汇总不删（REQ-telemetry-014、REQ-telemetry-015、REQ-telemetry-016）。
- 队列满或写入失败时丢弃遥测并计数，不挡住记账（REQ-telemetry-017）。
- 给 Dashboard 提供每个会话最近一次收到遥测的时刻（REQ-dashboard-022）。
- 把每次模型请求的 token 算到最近一级登记了 agent 归属的条目上，主会话自己的记作调度开销，其余记作没有归属的 token（REQ-telemetry-022、REQ-telemetry-023、REQ-telemetry-024）。
- 按归属和按会话每天长期保存这些合计（REQ-telemetry-025）；归属补登或撤销之后，重新计算原始遥测还在的请求（REQ-telemetry-026、REQ-telemetry-027、REQ-telemetry-028）。
- 给回放提供会话按时间段的活动、每天的汇总、明细和丢弃的计数，给统计提供每条归属的 token 和会话的用量。

### 非职责

- 打开遥测，设定出口和带会话标识的资源属性，由启动脚本负责，见 [skill](design-skill.md#启动脚本)（REQ-telemetry-018、REQ-telemetry-019、REQ-telemetry-020）。
- 认出标识属于哪个会话，会话的登记、接替和改名，由 [session](design-session.md) 负责。
- 登记和撤销 agent 归属，由 [ledger](design-ledger.md#ledgerlink_agent) 负责。
- 监听、端点的前缀和 `Host` 请求头的检查，由 [host](design-host.md) 负责。
- 回放的页面和统计的计算，由 [dashboard](design-dashboard.md) 和 [stats](design-stats.md) 负责。
- 接收 trace，接收没有经过启动脚本启动的会话的遥测，补收服务停止期间的遥测。

## 外部接口契约

### 接收地址

| 地址 | 请求体 |
|---|---|
| `POST /otel/v1/metrics` | `ExportMetricsServiceRequest` |
| `POST /otel/v1/logs` | `ExportLogsServiceRequest` |

请求和应答都是二进制的 protobuf，`Content-Type` 为 `application/x-protobuf`；请求体可以用 gzip 压缩，写明 `Content-Encoding: gzip`（[REF-otlp](../../references.md)）。两个地址在 `host` 的 `otel` 端点上，不经过 `session` 的中间件，不要求 `Devflow-Session` 请求头，不导出为 MCP 工具，也不列进 `/openapi.json`。会话标识由请求体里的资源属性带来。

所有 4xx 和 5xx 应答的响应体都是 `google.rpc.Status` 的 protobuf，`Content-Type` 为 `application/x-protobuf`；只填 `message`，不设置 `code` 和 `details`。`otel` 端点上的 403、404 和 405 也由同一个响应器写成这种结构。接收处理返回的固定英文 `message` 是：415 为 `unsupported Content-Type`，413 为 `request body too large`，400 为 `invalid request payload`，500 为 `internal service error`，503 为 `the service is stopping`；里面没有会话标识或内部原因。服务只支持 protobuf，因此即使客户端用 `application/json` 发请求，415 的应答体仍是 protobuf 的 `Status`。

| 情况 | 应答 |
|---|---|
| `Content-Type` 不是 `application/x-protobuf` | 415 |
| 请求体超过 4 MiB，或者解压之后超过 16 MiB | 413 |
| 解不开 | 400 |
| 服务正在停止 | 503 |
| 全部收下，包括暂存的和不在白名单里而不保存的 | 200，`partial_success` 不设 |
| 处理请求时就丢弃了一部分 | 200，`partial_success` 写明这次丢弃的条数（`rejected_data_points` 或 `rejected_log_records`）和英文的原因 |

同时满足多种情况时，先返回 503，再返回 415，再返回 413 或 400；判断顺序与请求用 `Content-Length` 还是分块传输无关。`otel` 端点把 `max-body-bytes` 设为 0 关闭端点的请求体上限，请求体上限由处理函数在检查停止和 `Content-Type` 之后读取请求体时执行。应答之后才丢弃的不再告诉客户端，只计入 `telemetry_drops` 和日志，见[筛选与限量](#筛选与限量)。按 OTLP 的规定，客户端对部分成功和除 408、429、502、503、504 以外的失败都不重发。服务只在停止时返回 503。原因里不写会话标识。

### 会话标识

资源属性 `devflow.session` 的值就是会话的 `DEVFLOW_SESSION`，由启动脚本放进 `OTEL_RESOURCE_ATTRIBUTES`。Claude Code 把这里的属性既放在资源上，也放在每个数据点和事件上（[REF-claude-code-monitoring](../../references.md)），服务只读资源上的。空值、以 `${` 开头并以 `}` 结尾的值，以及超过 256 字节的值，按没有处理。

### 供其他模块调用

```go
type Tokens struct{ Input, Output, CacheRead, CacheCreation int64 }

type Day string // 本机日期，写作 YYYY-MM-DD

type DaySummary struct {
    Day                                       Day
    ActiveSeconds                             float64
    Requests, Errors, ToolCalls, ToolFailures int
    Compactions, Subagents                    int
    Tokens                                    Tokens
}

type DayDrops struct {
    Day    Day
    Reason string // 丢弃的原因，例如 queue-full、write-failed、unregistered
    Count  int
}

type Record struct {
    ID    int64          // telemetry_events 的编号
    Name  string         // api_request、api_error 或 tool_result
    At    time.Time      // 事件的 event.timestamp
    Attrs map[string]any // 保存的内容里的属性
}

type Cursor struct {
    At time.Time // 上一页最后一条的时刻
    ID int64     // 上一页最后一条的编号
}

type Bucket struct {
    Start                                       time.Time
    ActiveSeconds                               float64 // claude_code.active_time.total 落在这一段的值
    Requests, Errors, ToolCalls, ToolFailures   int
    Compactions, Subagents                      int
    Tokens                                      Tokens // 由模型请求的事件相加
}

type Usage struct {
    Overhead, Attributed, Unattributed Tokens
    Requests                           int
    Tools                              []ToolUse // {Name, Calls, Failures}
}

// 按归属类别分开的 token：调度开销、算到归属上的、没有归属的
type AttributionTokens struct {
    Overhead, Attributed, Unattributed Tokens
}

type Service interface {
    // 每个会话最近一次收到、并已写入的遥测的接收时刻，取自长期保留的 telemetry_sessions；没有的不在结果里
    LastReceived(tx *gorm.DB, sessions []session.SessionID) (map[session.SessionID]time.Time, error)
    // 原始遥测从这个时刻起还在：“现在减保留期”和清理水位中较晚的一个
    RawSince() time.Time
    // 与 RawSince 相同，在调用方的只读事务 tx 里读清理水位；读失败返回错误
    RawSinceTx(tx *gorm.DB) (time.Time, error)
    // 会话在 [from, to) 里的各段：width 是整分钟的倍数时，段从 from 和 RawSince 中较晚的一个所在的整分钟起，每 width 一段，第一段的 Start 可能早于它不到一分钟，各段只计 [from, to) 里不早于 RawSince 的记录；其他 width 从 from 起逐条读原始遥测。没有任何记录的段不在结果里
    Buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration) (map[session.SessionID][]Bucket, error)
    // 会话在这几天的每日汇总，即 telemetry_daily 和按天的 token
    Daily(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID][]DaySummary, error)
    // 一个会话在 [from, to) 里的 api_request、api_error 和 tool_result 事件，按时刻和编号排列，从游标 after 之后取最多 limit 条；还有更多时返回下一页的游标
    Details(tx *gorm.DB, s session.SessionID, from, to time.Time, after *Cursor, limit int) ([]Record, *Cursor, error)
    // 这几天每种原因丢弃的条数
    Drops(tx *gorm.DB, from, to Day) ([]DayDrops, error)
    // 每条 agent 归属算得的 token 合计，没有请求的为零
    LinkTokens(tx *gorm.DB, links []ledger.LinkID) (map[ledger.LinkID]Tokens, error)
    // 这些归属在这几天里每天的 token 合计，没有请求的日子不在结果里
    LinkTokensByDay(tx *gorm.DB, links []ledger.LinkID, from, to Day) (map[Day]Tokens, error)
    // 会话在这几天的调度开销、算到归属上的、没有归属的 token，请求次数和按工具名的调用
    SessionUsage(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID]Usage, error)
    // 传入的会话合计后按本机日期和归属类别给出 token；空输入、倒置范围返回空表，没有记录的日子不在结果里
    SessionTokensByDay(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[Day]AttributionTokens, error)
}
```

接收时刻是请求到达服务的时刻，取自服务的时钟，先暂存、后归属的遥测也用它到达的时刻。`dashboard` 用 `LastReceived` 判断会话登记之后有没有收到遥测，用 `LinkTokensByDay` 得出统计里 Token usage 按 agent 归属的部分，用 `SessionTokensByDay` 得出项目会话的主会话和没有归属的 subagent 的 token，用 `RawSinceTx`、`Buckets`、`Daily`、`Details` 和 `Drops` 回放；`stats` 用 `LinkTokens` 和 `SessionUsage` 统计。原始遥测和汇总的表只由本模块读写。

`RawSince` 和 `RawSinceTx` 取“现在减保留期”和清理水位 `cleaned_until` 中较晚的一个：`RawSinceTx` 在调用方的只读事务里读水位，读失败返回错误；`RawSince` 自己开只读事务读取，读失败时退回“现在减保留期”，只作为独立辅助。保留期改长之后，“现在减保留期”变早，而那段时间的原始遥测已经删掉，水位使它不被当成还在：例如保留期从 90 天改成 180 天并重启，100 天之前的日子仍只有每日汇总。`Buckets` 读 `telemetry_minutes` 和两头不满一分钟的原始遥测，`Details` 只读原始遥测，两者都只给不早于这个时刻的部分，`from` 早于它的部分没有结果，调用方改用 `Daily`。`Details` 只查 `api_request`、`api_error` 和 `tool_result` 三种事件，也就是模型请求和工具调用，其他事件和指标的数据点都不返回。`Record` 是一条事件的名字、时刻和[保存的内容](#保存的内容)里的属性，不含任何不保存的内容（REQ-replay-018）。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | `AgentLinks`，没有撤销的 agent 归属；`Changes`，按次序读取 `agent-linked` 和 `agent-unlinked` | 只在写事务之外的只读事务里读取，写事务不涉及账的表 |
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
| `telemetry_events` | 一条事件 | `id`、`run_id`、`session_id`、`name`、`sequence`、`at`、`received_at`、`attrs`、`agent_id`、`workflow_run_id`、`attributed`、`link_id`。`run_id` 和 `sequence` 一起唯一 |
| `telemetry_agents` | 一个进程里出现过的一个 agent | `run_id`、`agent_id`、`parent_agent_id`、`workflow_run_id`，`run_id` 和 `agent_id` 一起唯一 |
| `telemetry_points` | 一个指标的一个数据点 | `id`、`run_id`、`session_id`、`metric`、`start_at`、`at`、`value`、`attrs`、`attrs_hash`。`run_id`、`metric`、`attrs_hash`、`start_at` 和 `at` 一起唯一 |
| `telemetry_daily` | 一个会话一天的汇总 | `session_id`、`day`，以及下文的各个数 |
| `telemetry_daily_tokens` | 一个会话一天里一个模型一类 token 的合计 | `session_id`、`day`、`model`、`type`、`tokens` |
| `telemetry_daily_tools` | 一个会话一天里一个工具的调用 | `session_id`、`day`、`tool_name`、`calls`、`failures`、`duration_ms` |
| `telemetry_sessions` | 一个会话最近一次收到遥测的时刻 | `session_id`、`last_received_at` |
| `telemetry_link_tokens` | 一条 agent 归属在一个会话一天里的一类 token；请求次数只记在 `"type" = 'input'` 的行 | `link_id`、`session_id`、`day`、`type`、`tokens`、`requests` |
| `telemetry_daily_split` | 一个会话一天里调度开销、算到归属上的、没有归属的一类 token；请求次数只记在 `"type" = 'input'` 的行 | `session_id`、`day`、`attributed`、`type`、`tokens`、`requests` |
| `telemetry_minutes` | 一个会话一分钟里收到的原始遥测的合计，供回放按段读取 | `session_id`、`minute`（UTC 整分钟）、`records`、`requests`、`errors`、`tool_calls`、`tool_failures`、`compactions`、`subagents`、四类 token、`active_seconds`，`session_id` 和 `minute` 一起唯一 |
| `telemetry_drops` | 一天里一种原因丢弃的条数 | `day`、`reason`、`records` |
| `telemetry_state` | 清理的进度，读到的账的变化的位置 | `last_cleanup_at`、`last_retention`、`cleaned_until`、`ledger_seq` |

- 会话标识不写进任何一张表。标识到会话编号、标识到 `telemetry_runs` 的对应都只在内存里，服务重启之后，同一个标识再送来遥测就得到新的一行 run。
- `sequence` 是事件的 `event.sequence`，合法值是 int64（含 0 和负数）、int64 范围内的有限 double（小数截断）和能解析为 int64 的十进制字符串；缺失或无效的值不保存，按 `invalid-sequence` 丢弃（REQ-telemetry-029）。Claude Code 在每个进程里递增；`at` 是事件的 `event.timestamp`，数据点的 `at` 是它的结束时刻，`start_at` 是开始时刻。`attrs` 是白名单里的属性，JSON 对象。
- `day` 是 `at` 在写入时本机时区的日期。
- `telemetry_daily` 的数：最早和最晚的 `at`，启动次数，按 `user` 和 `cli` 分的活跃秒数，模型请求数、请求出错数、拒绝数、重试用尽数，工具调用数和失败数，权限决定的接受数和拒绝数，增加和删除的代码行数，提交数，PR 数，上下文压缩的次数和压缩前后 token 的合计，subagent 的个数和总耗时，提示的次数和长度的合计。
- token 的合计取自指标 `claude_code.token.usage`，不从请求事件相加，因为 Claude Code 说明 token 的合计以这个指标为准（[REF-claude-code-monitoring](../../references.md)）。启动脚本要求按增量报告这个指标，所以每个数据点直接加进合计。
- `telemetry_events` 的 `agent_id` 和 `workflow_run_id` 从 `attrs` 抄出，供按编号查找；`attributed` 和 `link_id` 只写在 `api_request` 上，`attributed` 取 `overhead`、`link` 或 `unattributed`，是 `link` 时 `link_id` 是 agent 归属的编号。按 `(session_id, at)`、`(agent_id)`、`(workflow_run_id)` 和 `(name, id)` 建索引；归属重新计算再按 `(name, agent_id, id)`、`(name, workflow_run_id, id)`、`(run_id, agent_id, name, id)` 和 `(name, attributed, link_id, id)` 建索引，让四个过滤分支分别按索引查找。
- `telemetry_agents` 由带 `agent_id` 的事件写入，记下它的上级和所在的 Workflow 运行，供顺着上级查找归属。按 `(agent_id)`、`(workflow_run_id)` 和 `(run_id, parent_agent_id)` 建索引。
- `telemetry_link_tokens` 和 `telemetry_daily_split` 的 token 由 `api_request` 的四类 token 相加，与取自指标的 `telemetry_daily_tokens` 来源不同，两者可能对不上（[ADR-tokens-by-agent-link](../../adr/adr-tokens-by-agent-link.md)）。`telemetry_link_tokens` 按 `(link_id, session_id, day)` 分组，`telemetry_daily_split` 按 `(session_id, day, attributed)` 分组；每组的 `requests` 只记在 `"type" = 'input'` 的行，其他类型的行恒为 0，整组 `SUM(requests)` 就是这组的请求次数。`tokens` 和 `requests` 都为 0 的行删除。
- `telemetry_minutes` 的数与回放逐条计算的口径相同：`records` 是这一分钟插入的事件（不论名字）和数据点（不论指标）的条数，有一条就有这一行；`requests`、`errors`、`tool_calls`、`compactions`、`subagents` 依次是 `api_request`、`api_error`、`tool_result`、`compaction`、`subagent_completed` 的条数，`tool_failures` 是其中按[工具调用的成败](#工具调用的成败)判为失败的 `tool_result` 条数；四类 token 由 `requestTokens` 从 `api_request` 读取；`active_seconds` 是指标 `claude_code.active_time.total` 各数据点的值之和。事件按 `at`、数据点按结束时刻 `at` 归到分钟。
- `telemetry_runs`、`telemetry_events`、`telemetry_points`、`telemetry_agents` 和 `telemetry_minutes` 按保留期删除；`telemetry_daily`、`telemetry_daily_tokens`、`telemetry_daily_tools`、`telemetry_sessions`、`telemetry_link_tokens`、`telemetry_daily_split` 和 `telemetry_drops` 长期保留，所以过了保留期，`LastReceived`、`LinkTokens` 和 `SessionUsage` 仍有结果（REQ-telemetry-025）。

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

`api_request` 记录每次模型请求，包括失败和取消的请求；请求失败时另有对应的 `api_error` 事件，记录状态码和尝试次数，不带 token。真实 `api_request` 不使用 `success` 或 `ok`，成功、失败和取消看事件名和 `request_status` 字符串。回放页的模型请求结果因此以 `api_error` 和 `request_status` 为准，其余按成功显示；现有回放页不扩大这次修改范围，`requestResult` 仍只把布尔 `success`、`ok` 当作结果属性，不解析字符串形式；新的回放页（#778）要求接受布尔和字符串两种形式，且不依赖这两个字段。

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
2. 处理函数先查自己缓存的标识到会话编号，没有就在只读事务里调用 `session.ByKey`，找到的记进缓存。记录带着标识和会话编号放进队列，标识只在内存里。缓存最多 1000 个标识，最久没用的先去掉，去掉之后再用 `ByKey` 查。写者写一批时，在写事务里用 `ByKey` 重新确认这一批每个标识当前属于哪个会话，并把结果写回处理函数的缓存；缓存里的旧对应因此不会把遥测写进原来不属于这个标识的会话。处理函数不建立 run。
3. 找不到的按标识暂存，每条从到达起 10 分钟到期，暂存合计最多 5000 条或 8 MiB。超过时，新到的丢弃，原因记为 `buffer-full`。
4. 写者每一轮都用 `ByKey` 重查暂存里的标识。已经登记的，记录带着会话编号转入队列，run 在写入时建立；到期仍没有登记的丢弃，原因记为 `unregistered`。

标识被接替之后，旧进程仍可能发来遥测，`ByKey` 找到的是同一个会话，所以照样归在它名下（REQ-telemetry-002）。暂存只在内存里，服务停止时里面的记录丢弃。有序停止时按 `stopped` 计入丢弃的条数；进程被杀时不计。

### 筛选与限量

- 按[保存的内容](#保存的内容)筛选。不在白名单里的种类不保存，按收下应答，丢弃计数的原因记为 `not-kept`，以便看出 Claude Code 新增了什么。
- 通过白名单的事件再检查序号：缺失、布尔、非标量、NaN、±Inf、越界 double 和无法解析为 int64 的字符串都无效，事件丢弃，原因记为 `invalid-sequence`；指标点不检查序号。
- 一个请求最多处理 10000 条记录，多出的丢弃，原因记为 `too-many`。解码前先按 protobuf 的线格式统计记录数，超过上限的记录只计数，不逐条构造消息。
- 每个标识每分钟最多 3000 条记录，按令牌桶计算，超过的丢弃，原因记为 `rate-limited`。令牌桶最多保留 4096 个标识，满了先去掉最久没用的；空闲满 1 分钟的桶从最久没用的开始清掉，新标识不遍历全部桶。
- 队列合计最多 50000 条或 32 MiB，满了的丢弃，原因记为 `queue-full`。

同一条记录先看会话标识，再看事件种类和白名单，最后看序号：没有标识的记 `no-session-key`，未保存的种类记 `not-kept`，通过白名单的事件才可能记 `invalid-sequence`。`no-session-key`、`invalid-sequence`、`too-many`、`rate-limited`、`buffer-full` 和 `queue-full` 在处理请求时就能确定，写进这次应答的 `partial_success`。处理请求时已经确定的丢弃（包括 `not-kept`），随后因为查会话失败或请求取消返回 500 的，仍计入 `telemetry_drops`。`unregistered`、`write-failed` 和 `stopped` 在应答之后才发生，只计入 `telemetry_drops` 和日志。`not-kept` 按收下应答。每种原因都计入 `telemetry_drops`。

### 写入

写者每 5 秒醒来一次，队列攒满 200 条或 256 KiB 时提前醒来。每一轮：

1. 重查暂存，见[认出会话](#认出会话)第 4 步。
2. 开一个只读事务，从 `ledger_seq` 之后读出 `agent-linked` 和 `agent-unlinked`，更新内存里的归属表，见 [token 的归属](#token-的归属)。
3. 从队列取出最多 200 条、256 KiB。
4. 开一个写事务：给这一批里写者缓存中没有的标识建 `telemetry_runs` 的行；逐条插入原始遥测，与已有的重复时不插入；带 `agent_id` 的事件写进 `telemetry_agents`；只为真正插入的记录更新汇总和它所在分钟的 `telemetry_minutes`，`api_request` 另外按归属加进 `telemetry_link_tokens` 或 `telemetry_daily_split`；更新 run 和 `telemetry_sessions` 的最近收到时刻；把这一轮的丢弃计数加进 `telemetry_drops`。这个写事务里，四类 token 分别加到各自类型的行上，`requests` 只在 `"type" = 'input'` 的行加 1，其他类型的行恒为 0；算到归属上的请求在 `telemetry_link_tokens` 的该归属组和 `telemetry_daily_split` 的 `attributed = 'link'` 组各加一次，调度开销和没有归属的只在 `telemetry_daily_split` 的对应组加一次。加减之后 `tokens` 和 `requests` 都为 0 的行删除；没有 token 的请求只在 input 行留下 `tokens = 0`、`requests = 1`。
5. 事务超过 50 毫秒的，下一轮的批量减半，不少于 20 条；连续三轮不超过的，逐步恢复到 200 条。
6. 至少等 100 毫秒再开下一个事务，让记账的写事务先取得写锁。

写事务失败的，例如等锁超过 5 秒或磁盘写满，这一批丢弃，原因记为 `write-failed`，写一条警告日志，不重试，免得积压越滚越大。停止预算打断的写入批次不计 `write-failed`，按 `stopped` 计数。

写者自己缓存标识到 run 的对应，只在写事务提交之后才把新建的 run 记进缓存；事务失败的不记，所以缓存里不会有指向不存在的 run 的对应。只有写者建立 run，同一个标识的几个请求同时到达，也只在写者这里建一次。这份缓存最多 1000 个标识，最久没用的先去掉。

重复送来的同一条由唯一约束挡住，只对有效序号的事件生效：事件按 run 和序号，数据点按 run、指标、属性和起止时刻；无效序号的事件在接收时已经丢弃，不会进入唯一约束。服务重启之后，或者写者的缓存去掉了这个标识之后，同一个标识对应新的 run，所以恰好跨越这一刻的重发会再算一次。

### 工具调用的成败

工具调用的成败只取自 `tool_result` 的 `success` 属性。写入汇总和按段回放使用同一口径：布尔 `true`、`false` 和恰好是小写 `"true"`、`"false"` 的字符串是有效值；属性缺失、空字符串、大小写或空白不同、其他字符串以及数字都算无效。无效值不计为失败，这次调用仍计入调用次数。回放明细里的 `toolResult` 采用同样的解析，有效值显示 success 或 failure；缺失或无效显示 unknown，带 `error_type` 时显示 failure。

失败数有两条独立的计算路径。写入时，`StoreBatch` 只在事件真正插入之后，把 `tool_result` 按 `day` 加进 `telemetry_daily.tool_calls`、`tool_failures` 和 `telemetry_daily_tools` 的 `calls`、`failures`；重复送达的事件不重复计数。`Daily` 读 `telemetry_daily.tool_failures` 作为每天汇总的 `ToolFailures`，`/api/v1/replay` 在 `sessions[].days[].tool_failures` 返回；`SessionUsage` 按日期范围汇总 `telemetry_daily_tools.failures`，给 `stats` 报告的 `sessions[].tools[].failures`、表格和 CSV 使用。Dashboard 的统计只读 token，不用这个字段。查询时，`Buckets` 和 `BucketsWithRawSince` 读写入时记下的 `telemetry_minutes`，两头不满一分钟的部分读原始 `telemetry_events`，只统计不早于 `RawSince` 的记录，把每段的失败数放进 `Bucket.ToolFailures`，`/api/v1/replay` 在 `sessions[].buckets[].tool_failures` 返回；回放页目前只用 `tool_calls`，没有显示这两处失败数。回放明细接口 `/api/v1/replay/telemetry` 返回原始 `tool_result`，由回放页按上面的口径显示结果。

按日汇总只在写入时更新，清理不回改汇总。旧版本没有把字符串 `"false"` 计为失败，这些历史汇总由单向迁移 `0004_backfill_tool_failures.sql` 在升级时重算：它把同一会话仍保留的原始 `tool_result` 事件按 `at` 落在哪一行 `telemetry_daily` 的 `first_at` 到 `last_at` 区间归到那一行，不按当前时区重新分天，所以写入之后本机时区改变的部署仍能还原原来的日期归属。区间重叠的会话整体跳过。只有映射到的每日调用数与 `telemetry_daily.tool_calls` 一致、每工具调用数与 `telemetry_daily_tools.calls` 完全一致且双方工具行互相对应的日期，才把失败数精确重算为布尔 `false` 和字符串 `"false"` 的条数，不累加；其他日期保持原值。原始事件已过保留期、被清理或只剩部分的日期无法恢复，保留原来的汇总，不补造数据。迁移不改变表结构，新增迁移文件会改变 schema 指纹，升级前按 host 的迁移流程保存迁移安全快照。

### 数值属性

写入每日汇总的非 token 数值属性经过 `attrFloatValue`（`prompt_length`、`pre_tokens`、`post_tokens` 由 `attrInt` 读取，`duration_ms` 由 `attrFloat` 读取）：JSON 数字和有限十进制数值字符串都有效。数值字符串的语法是可选的 `+` 或 `-`，一个或多个数字并最多有一个小数点（例如 `123`、`-12.5`、`.5`、`1.`、`01`），可再接一个 `e` 或 `E`、可选的 `+` 或 `-` 和一个或多个数字（例如 `1e+2`、`1e-2`）；不接受下划线、十六进制浮点、首尾空白、空字符串、其他文本、布尔值以及 `NaN`、`±Inf` 等非有限写法。数值字符串的尾数最多 19 位有效数字：从第一个非零数字到末尾的数字个数（含末尾的 0，不含前导 0、符号、小数点和指数；全为 0 时记 0 位）；超过 19 位的字符串按缺失处理，写入和 `0005` 迁移都拒绝，以免 SQLite 把文本转成 REAL 时在 19 位之后与 Go 的 `strconv.ParseFloat` 取整不同。写入和 `0005` 迁移逐位一致的范围是这类最多 19 位有效数字的数值字符串，以及 Go 编码产生的规范 JSON 数字（例如 `encoding/json` 输出的浮点数最短表示）；手写或外部产生、超出 double 精度的 JSON 数字字面量由 SQLite 的 JSON 解析取整，可能和 Go 不同，例如 `{"prompt_length":0.49999999999999997225}` 在 Go 里解析为 0.5 并取整为 1，`0005` 按 SQLite 解析出的 `0.49999999999999994` 取整为 0，`duration_ms` 也记成 `0.49999999999999994`。`attrInt` 先按同样的规则取有限值，再四舍五入为整数，四舍五入后超出 int64 范围的值按缺失处理；舍入和 Go 的 `math.Round` 一样 .5 远离 0，`±0.49999999999999994` 舍入为 0。`attrFloat` 取浮点值。非有限的浮点属性在接收时已经被白名单丢掉，数值字符串里的非有限写法在读取时仍按缺失处理。`attrSuccess` 只接受布尔值和恰好为 `"true"`、`"false"` 的字符串，口径与[工具调用的成败](#工具调用的成败)一致。`requestTokens` 读取 `api_request` 的 token 属性，只经过 `attrJSONInt` 接受 JSON 数字；字符串形式的 token 属性按 0 计，见下文。

受影响和读取这些属性的地方如下：

- `telemetry_daily.prompt_length` 由 `user_prompt.prompt_length` 相加得到，`telemetry_daily.compaction_pre_tokens` 和 `telemetry_daily.compaction_post_tokens` 由 `compaction.pre_tokens`、`compaction.post_tokens` 相加得到，`telemetry_daily.subagent_duration_ms` 由 `subagent_completed.duration_ms` 相加得到。写入时用 `attrInt` 或 `attrFloat`，数值字符串以前按 0 计。`Daily` 只返回请求数、错误数、工具调用和失败数、压缩次数、subagent 个数和 token，不返回这几列，所以回放和统计目前不显示它们。
- `telemetry_daily_tools.duration_ms` 按工具名累加 `tool_result.duration_ms`，也受原来只认数字的影响。`SessionUsage` 只读 `telemetry_daily_tools.calls` 和 `failures`，stats 报告目前不显示工具耗时。
- `telemetry_link_tokens.tokens` 和 `telemetry_daily_split.tokens` 来自 `api_request` 的四类 token，由 `requestTokens` 读取，只接受 JSON 数字；字符串形式的 token 属性按 0 计，不参与写入或归属重算。`LinkTokens`、`LinkTokensByDay`、`SessionUsage` 和 `SessionTokensByDay` 读这两张表，供 stats 报告的 Token usage、Dashboard 的统计和会话用量使用；它们只按 `type` 汇总 `SUM(tokens)`，不读这两列的 `requests`，`SessionUsage.Requests` 仍取 `telemetry_daily.api_requests`。`requests` 只记在 `"type" = 'input'` 的行，其他类型恒为 0，整组 `SUM(requests)` 就是请求数，按请求条数增加，不受数值解析影响。
- 回放的 `Buckets` 和 `BucketsWithRawSince` 每段的 token 来自 `api_request`，写入时加进 `telemetry_minutes`，两头不满一分钟的部分读原始事件，返回在回放接口的 `sessions[].buckets[].tokens`；段的 token 同样由 `requestTokens` 读取，只接受 JSON 数字，字符串形式的四类 token 属性按 0 计（回放测试验证字符串 token 属性不计入每段 token 的预期）。`Details` 原样返回保存的属性，由回放页读取。回放页的 `attrNumber` 本来就接受数字和数值字符串，耗时、token、`status_code` 和 `attempt` 的显示不受影响；`requestResult` 的布尔限制见上。
- 其余数值属性只保存在原始事件里，不进入按日汇总，例如 `assistant_response.response_length`、`tool_result.tool_input_size_bytes` 和 `tool_result_size_bytes`、`api_request` 的 `duration_ms`、`ttft_ms`、`cache_creation_5m_tokens`、`cache_creation_1h_tokens`，以及 `api_error`、`api_refusal`、`api_retries_exhausted`、`subagent_completed`、`mcp_server_connection`、`hook_execution_start`、`hook_execution_complete` 里的数值。布尔属性里，只有 `tool_result.success` 进入汇总；`compaction.success` 和其他开关（如 `is_plugin`、`has_hooks`、`has_mcp`、`is_async`、`is_built_in`、`model_swapped`）只保存原始事件，目前没有解析规则。原始事件里，`tool_result.success` 和 `compaction.success` 是字符串，其余开关是 JSON 布尔值。

原始事件里，`compaction`、`mcp_server_connection`、`tool_result` 和 `user_prompt` 的上述数值属性是纯十进制整数字符串，`api_request` 的四类 token 和 `subagent_completed.duration_ms` 是 JSON 数字；没有看到带小数、科学记数法或非法的数值字符串。`telemetry_daily_tokens` 的 token 来自指标数据点的值，不是属性，不受这个问题影响。

历史汇总只在写入时累加，清理不回改。修改前写入的 `telemetry_daily`、`telemetry_daily_tools`、`telemetry_link_tokens` 和 `telemetry_daily_split` 仍是旧值，数值字符串当时按 0 计入。升级时，单向迁移 `0005_recompute_numeric_summaries.sql` 按 `0004_backfill_tool_failures.sql` 的带守卫方式，从仍保留的原始事件重算四类核心汇总：`telemetry_daily.prompt_length` 取 `user_prompt.prompt_length`，`telemetry_daily.compaction_pre_tokens` 和 `compaction_post_tokens` 取 `compaction.pre_tokens`、`post_tokens`，`telemetry_daily.subagent_duration_ms` 取 `subagent_completed.duration_ms`，`telemetry_daily_tools.duration_ms` 按工具名取 `tool_result.duration_ms`。事件按会话和 `telemetry_daily` 行的 `first_at` 到 `last_at` 区间归到原来的日期，不按当前时区重新分天；区间重叠、相接或时间无法解析的会话整体跳过，无法唯一归到一行的也跳过。迁移里的数值字符串解析与 Go 一致：接受上面语法（包括最多 19 位有效数字）的有限十进制数值字符串，下划线、十六进制浮点、首尾空白、空字符串、布尔值、非有限值、超过 19 位有效数字和其他非法文本按缺失处理并计为 0；JSON 数字由 SQLite 解析，只有 Go 编码产生的规范 JSON 数字保证与 Go 一致，超出 double 精度的 JSON 数字字面量见上文。`attrInt` 的列先按上面的规则取整，超出 int64 范围的值也计为 0，迁移按事件编号顺序累加并在 int64 边界饱和，避免 SQLite 整数求和溢出导致迁移中止。写入时 Go 在每个 `StoreBatch` 内按事件顺序饱和累加这一批的增量，再把批增量饱和加到已存的汇总行上；原始事件不保存批次边界，所以迁移无法还原 Go 的分批。为保证重算结果和 Go 一致，只要某个指标的一天满足下面任一条件，迁移就跳过该指标这一天并保留已存值：按事件编号顺序累加时有任何一步饱和；或者这一天该指标的所有正数之和超过 int64 上界；或者所有负数之和低于 int64 下界。把正数或负数分别归入同一批就可能让批内增量饱和，从而和按事件编号顺序累加的结果不同；反过来，如果这个指标这一天按事件编号顺序累加不饱和，正数之和不超过上界且负数之和不低于下界，那么任意批次划分的批内累加和跨批相加都不会越界，结果等于各事件取整值之和，和 Go 一致。只有对应的映射条数守卫通过才替换：`prompt_length` 要求映射到的 `user_prompt` 条数等于 `prompts`，压缩前后 token 要求 `compaction` 条数等于 `compactions`，`subagent_duration_ms` 要求条数等于 `subagents`，工具耗时要求映射到的 `tool_result` 总数等于 `tool_calls`，且每工具调用数与 `telemetry_daily_tools.calls` 双向一致（已存工具行里 `calls = 0` 的行在“已存工具行都能在原始事件里找到”的反向检查中被忽略；如果原始事件里没有该工具，更新语句也不会改它的耗时）；某一项不匹配时只保留该项原值，其他守卫通过的列照常重算。写入时先在每一个 `StoreBatch` 内按事件顺序累加这一批的增量，再把批增量一次加到已存的汇总行上，跨批逐批相加；迁移里的 `subagent_duration_ms` 和工具耗时等浮点列用 SQLite 的 `SUM` 累加，它使用补偿求和。这个求和顺序差异在浮点耗时列上可以改变末位：例如单批写入的 `0.1`、`0.2`、`0.3` 得到 `0.6000000000000001`，迁移的补偿求和得到 `0.6`，所以原本正确的浮点耗时行也可能发生末位变化，不能保证逐位不变。整数列在未被跳过的指标上，重算结果与 Go 逐批写入的结果一致；被跳过的指标保留已存值，不会把本来正确的行改成事件编号顺序累加的结果；非目标列和 token 表仍保持原值。原始事件默认保留 90 天（`telemetry.retention`），已过保留期、被清理或只剩部分的日期无法恢复，保留原来的汇总，不补造数据。`telemetry_link_tokens` 和 `telemetry_daily_split` 的 token 历史不在这次重算范围内，仍保持旧值；历史行里的字符串 token 当时按 0 写入，`requestTokens` 现在也把字符串 token 按 0 计，所以升级后做归属重算不会从这些旧行里扣出负数，但这些旧行仍缺少原本没有计入的字符串 token；本地原始事件里 `api_request` 的四类 token 是 JSON 数字，没有观察到字符串形式。迁移不改变 schema 和原始事件，新增迁移文件会改变 schema 指纹，升级前按 host 的迁移流程保存迁移安全快照。

`telemetry_link_tokens` 和 `telemetry_daily_split` 的 `requests` 列在修改前每类 token 行各记了完整请求数。按 `"type" = 'input'` 只记一次的新约定，升级时由单向迁移 `0007_normalize_request_counts.sql` 修正历史行：它按组取 `MAX(requests)`，把它移到 `"type" = 'input'` 的行，其他类型的行置 0；组内有正数但没有 input 行的，补一行 `tokens = 0` 的 input 行；最后删掉 `tokens = 0 AND requests = 0` 的行。取 `MAX(requests)` 不取 `SUM(requests) / 4`，因为迁移前的组可能只有部分类型的行，此时 `SUM / 4` 会截断，而每一行存的是完整请求数，`MAX` 仍能取到。不从原始事件重算，因为过了保留期的原始事件已经删除，而旧行每一行都存了完整请求数，足以还原。迁移是单向数据迁移，不改表结构、列、主键和索引，也不动原始事件；开始和结束都删掉临时表，可以重复执行。新增迁移文件会改变 schema 指纹，升级前按 host 的迁移流程保存迁移安全快照。

### token 的归属

写者在内存里保存一张归属表：没有撤销的 agent 归属，由 `kind` 和 `ref` 查到归属的编号。服务启动时用 `ledger.AgentLinks` 读入全部没有撤销的，之后每一轮读 `ledger_seq` 之后的 `agent-linked` 和 `agent-unlinked` 来更新（[写入](#写入)第 2 步）。

写入一条 `api_request` 时，按下面的次序找归属，找到第一个就停（REQ-telemetry-022）：

1. 事件的 `agent_id` 登记了 `agent` 归属的，归到它。
2. 顺着 `telemetry_agents` 从这个 agent 往上找，哪一级的上级登记了 `agent` 归属，就归到它；最多找 16 级，遇到找过的编号就停。
3. 事件的 `workflow_run_id`，或者找过的各级 agent 记下的所在 Workflow 运行，登记了 `workflow` 归属的，归到它。
4. 事件没有 `agent_id` 的是主会话自己的请求，记作调度开销（REQ-telemetry-023）。
5. 其余记作没有归属的 token（REQ-telemetry-024）。

匹配按编号精确相等：`agent` 归属的 `ref` 等于事件的 `agent_id` 或顺着找到的某一级上级的编号，`workflow` 归属的 `ref` 等于事件的 `workflow_run_id` 或找过的各级 agent 记下的所在 Workflow 运行。主会话登记一个 Workflow 运行或一个 subagent 的上级之后，内层 agent 靠事件带的 `workflow.run_id` 和 `parent_agent_id` 归到同一条归属，不要求逐条登记（REQ-workflow-105）。

一次请求只落在一处，所以几级嵌套的 agent 都登记了，也不会重复计数。找到归属的，四类 token 加进 `telemetry_link_tokens` 这条归属、这个会话、这一天的行；调度开销和没有归属的加进 `telemetry_daily_split`；算到归属上的也在 `telemetry_daily_split` 里按会话和天记一份，`SessionUsage` 直接读它，`SessionTokensByDay` 按天读这张表的调度开销、算到归属上的和没有归属的三类合计。`requests` 只加在每组 `"type" = 'input'` 的行，每组加 1 次：算到归属上的在 `telemetry_link_tokens` 的该归属组和 `telemetry_daily_split` 的 `attributed = 'link'` 组各加一次，调度开销和没有归属的只在 `telemetry_daily_split` 的对应组加一次。事件的 `attributed` 和 `link_id` 记下这次的结果。单元的合计由 `stats` 把单元和它的工作项上的归属相加，本模块不认识单元，所以单元重新开始之后新登记的归属照样加到同一个单元上（REQ-telemetry-028）。

上级关系来自同一个进程里先到的事件。一个 agent 的请求比它的上级关系先到的，这次请求按当时知道的找，之后上级关系到了也不重算。

读到 `agent-linked` 或 `agent-unlinked` 之后，写者重新计算原始遥测里受影响的请求（REQ-telemetry-026、REQ-telemetry-027）：

1. 更新归属表。
2. 找出 `agent_id` 或 `workflow_run_id` 等于这个编号的 `api_request`，以及 `telemetry_agents` 里以这个 agent 为各级上级的 agent 发出的 `api_request`。
3. 对每一条按上面的次序重新找归属。与 `attributed`、`link_id` 不同的，从原来的合计减去、加进新的合计，请求数按同样的方式只减加 input 行，再改写这两列。每个写事务最多改 1000 条，两个写事务之间与写入一样至少等 100 毫秒。
4. 全部改完，在最后一个写事务里把 `ledger_seq` 前移到这条变化。

重新计算只看原始遥测还在的请求，过了保留期的保持原来的结果。所以一条撤销了的归属，在 `telemetry_link_tokens` 里可能还留着过了保留期的那部分，`LinkTokens` 和 `LinkTokensByDay` 照样给出；使用方把单元上的全部归属、包括撤销了的相加，单元的合计才与会话按天记下的算到归属上的 token 一致（REQ-telemetry-027）。重新计算到一半服务停止的，下次启动从 `ledger_seq` 重新处理这条变化；已经改过的请求再找一次得到同样的结果，不会重复加减。重新计算和写入一样按组只加减 input 行的 `requests`，`tokens` 和 `requests` 都归零的行删除。

例如 engineer-1 的会话编号是 2：

| 时刻 | 发生了什么 | 写入之后 |
|---|---|---|
| 10:00 | engineer-1 启动 Workflow 运行 `wf_3a9c`，登记到单元 15，得到归属 7 | 归属表多 `wf_3a9c`，没有要重算的请求 |
| 10:01 | 运行里的 `a41c` 发出请求，1000 token，带 `workflow.run_id` | `a41c` 没有登记，也没有上级，找到 `wf_3a9c`：归属 7 多 1000 |
| 10:02 | `a41c` 派出 `a5d0`，`a5d0` 的请求 500 token | `telemetry_agents` 记下 `a5d0` 的上级是 `a41c`；往上找到 `wf_3a9c`，归属 7 多 500 |
| 10:05 | engineer-1 把 `a5d0` 登记到工作项 41，得到归属 8 | 重算 10:02 那条：归属 7 减 500，归属 8 加 500 |
| 10:06 | 主会话自己的请求 300 token | 会话 2 当天的调度开销多 300 |
| 10:07 | engineer-1 派出 `a9b1`，没有登记，它的请求 200 token | 会话 2 当天没有归属的 token 多 200 |

单元 15 的 token 是归属 7 和归属 8 的合计 1500。

### 回放的分钟汇总

回放按段显示会话的忙闲，段最短一分钟。逐条读原始遥测的用时随会话的遥测条数增长，每条都要解码属性，忙的会话一天有几万条，达不到[性能目标](../architecture.md#性能与容量目标)（REQ-replay-040）。所以写者在写入原始遥测的同一个事务里，把每条真正插入的记录加进它所在分钟的 `telemetry_minutes`，`Buckets` 和 `BucketsWithRawSince` 按分钟读取。

读取时下界 `lower` 取 `from` 和 `RawSince` 中较晚的一个。`width` 是整分钟的倍数时，段从 `lower` 所在的整分钟起，每 `width` 一段；`[lower, to)` 里完整的分钟读 `telemetry_minutes`，`lower` 之后和 `to` 之前不满一分钟的两头读原始事件和数据点，所以各段只计 `[lower, to)` 里的记录，第一段的 `Start` 可能比 `lower` 早不到一分钟。`width` 不是整分钟的倍数时，仍从 `from` 起逐条读原始遥测。一段里只要有一条记录，不论名字和指标，这一段就在结果里。

升级时，单向迁移 `0008_replay_minutes.sql` 把已有的原始遥测一次补进 `telemetry_minutes`，口径与写入相同：token 只接受 JSON 数字，四舍五入取整，超出 int64 的按 0 计；`success` 是布尔 `false` 或字符串 `"false"` 的 `tool_result` 算失败。`active_seconds` 先按分钟相加、再按段相加，次序与逐条相加不同，末位可能不同。各类 token 之和到 int64 上下限时停在上下限，不报错，迁移的回填和写入的累加都这样处理。迁移改变 schema 指纹，升级前按 host 的迁移流程保存迁移安全快照。

### 清理

每天本机时间 4 点清理一次。服务启动时，`last_cleanup_at` 早于 24 小时之前的，或者配置的保留期比 `last_retention` 短的，立即在后台补做一次，不挡启动和 `/ready`；所以保留期改短之后重启，不用等到 4 点（REQ-telemetry-015）。清理由写者在两批之间执行：

1. 先把这一轮的截止时刻“现在减保留期”写进清理水位 `cleaned_until`，比已有的早时不改，所以水位只前进不后退；再按 `at` 从早到晚删除早于截止时刻的原始事件和数据点，两张表都删到同一个截止时刻，再删除整分钟早于截止时刻的 `telemetry_minutes`，每次最多 1000 行，各用一个写事务，之间至少等 100 毫秒。水位在删除之前写入，删到一半停下时，水位之前的原始遥测已经不完整，`RawSince` 也不会早于它。清理按 `at` 从早到晚删除，所以删到一半停下时，剩下的原始遥测从最老一条起仍是连续的。升级到有水位的版本之后第一次启动时，不论保留期改没改、上次清理是什么时候，先无条件初始化一次水位，取下面三个时刻中最晚的一个：事件表最老一条剩余的时刻，数据点表最老一条剩余的时刻，以及有 `last_cleanup_at` 和 `last_retention` 时前者减后者。空的表不参与比较；但一张表空、另一张不空的，说明空的那张已经删过、删到哪里不知道，用另一张表最新一条的时刻代替它参与比较。三个都没有的，按没有清理过处理，水位留空，`RawSince` 就是“现在减保留期”。取最晚的，是因为旧版的一轮清理可能在事件表已经删到截止、数据点表还落在后面时中断，只看一张表会把已经删掉的时段当成还在。之后每轮清理都在开始删除之前记下这一轮的水位。所以旧版按 90 天清理过、升级之后保留期改为 180 天并重启，100 天之前的日子仍只有每日汇总。
2. 删除已经没有原始遥测、最晚收到早于“现在减保留期”的 `telemetry_runs`，连同它在 `telemetry_agents` 里的行。
3. 一轮最多 10 分钟，没有删完的，10 分钟之后再做一轮，直到删完。删完之后写 `last_cleanup_at` 和这次用的保留期 `last_retention`。

汇总在写入原始遥测的同一个事务里更新，删除时不用重算，汇总因此不受删除影响（REQ-telemetry-016）。保留期是配置项 `telemetry.retention`，见 [host](design-host.md#配置)（REQ-telemetry-014、REQ-telemetry-015）。截止时刻不是整分钟时，它所在的那一分钟在 `telemetry_minutes` 里保留，但这一分钟里早于截止时刻的原始遥测已经删掉，回放读到那一分钟时读原始遥测，不用它的合计；截止时刻恰好是整分钟时，那一分钟的原始遥测都还在，回放照常读它的合计。

清理不整理数据库文件：删除空出的页由以后的写入使用，文件大小停在保留期内的水位。要缩小文件，先停下服务，手工整理之后再启动。

## 错误与失败语义

- 接收地址的应答见[接收地址](#接收地址)。服务停着时连接失败，Claude Code 在后台导出，会话不受影响，这段时间的遥测丢失；它在自己那一侧怎样重试和丢弃，以 Claude Code 为准，由验收确认。
- 遥测的写入失败只丢遥测，不影响记账和查询（REQ-telemetry-017）。
- 日志按批记录写入的耗时和每种原因丢弃的条数，不写会话标识，也不写遥测的内容。
- 数据库损坏、用户从空的账重新开始时，遥测随之丢失，见 [host](design-host.md#数据库损坏)。

## 并发与事务边界

- 接收的处理函数并发执行，只开只读事务，不写数据库。处理函数的标识到会话的缓存、暂存和队列在内存里，由一把锁保护，持锁时不访问数据库。标识到 run 的缓存只由写者使用。
- 写者是遥测各表唯一的写入者，写入、归属的重新计算和清理不同时进行。遥测的写事务不涉及账的表，账的写事务也不涉及遥测的表；写者读 agent 归属和账的变化用单独的只读事务，在写事务之前。
- 回放和统计的读取方法在调用方的只读事务里执行，与写者并行。归属正在重新计算时，读到的是已经提交的那几批，一次统计里单元和会话的数可能差着还没改完的那部分。
- 写事务开始时取得写锁，与其他模块一样等锁最多 5 秒；停止排空和收尾写等待写锁的时间计入停止预算。
- 停止时，`host` 先不再接收请求；写者最多用 5 秒写完队列里剩下的记录。写者给收尾的丢弃计数写留出预算，把排空后剩下的队列和暂存、以及因停止而没写完的批次按 `stopped` 计数写进 `telemetry_drops`；等写锁到预算届满仍拿不到的，记警告日志，这些计数不落库。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 接收地址、解码、序号校验和应答 | 已实现 | `internal/telemetry/receive.go`、`internal/telemetry/otlp.go`、`internal/telemetry/queue.go`、`internal/telemetry/module.go`、`internal/host` |
| 认出会话和暂存 | 已实现 | `internal/telemetry/receive.go`、`internal/telemetry/queue.go`、`internal/telemetry/writer.go` |
| 白名单和限量 | 已实现 | `internal/telemetry/whitelist.go`、`internal/telemetry/queue.go`、`internal/telemetry/receive.go` |
| 批量写入和汇总 | 已实现 | `internal/telemetry/writer.go`、`internal/telemetry/store.go` |
| 工具成败解析和历史失败重算 | 已实现 | `internal/telemetry/store.go`、`internal/telemetry/replay.go`、`internal/telemetry/migrations/sqlite/0004_backfill_tool_failures.sql`、`internal/dashboard/web/replay/model.js`、`internal/dashboard/web/replay/log.js`、`internal/dashboard/web/replay/timeline.js` |
| 数值属性解析和历史汇总重算 | 已实现 | `internal/telemetry/store.go`、`internal/telemetry/attribution.go`、`internal/telemetry/replay.go`、`internal/telemetry/migrations/sqlite/0005_recompute_numeric_summaries.sql` |
| 清理 | 已实现 | `internal/telemetry/cleanup.go`、`internal/telemetry/writer.go`、`internal/host/config.go` |
| `LastReceived` | 已实现 | `internal/telemetry/sessions.go`、`internal/telemetry/module.go` |
| token 的归属和重新计算 | 已实现 | `internal/telemetry/attribution.go`、`internal/telemetry/recompute.go`、`internal/telemetry/store.go`、`internal/telemetry/writer.go`、`internal/telemetry/migrations/sqlite/0002_agent_attribution.sql`、`internal/telemetry/migrations/sqlite/0003_recompute_indexes.sql`、`internal/telemetry/migrations/sqlite/0006_recompute_affected_indexes.sql`、`internal/telemetry/migrations/sqlite/0007_normalize_request_counts.sql` |
| 回放的分钟汇总 | 已实现 | `internal/telemetry/minutes.go`、`internal/telemetry/store.go`、`internal/telemetry/cleanup.go`、`internal/telemetry/replay.go`、`internal/telemetry/migrations/sqlite/0008_replay_minutes.sql` |
| 回放和统计的读取 | 已实现 | `internal/telemetry/replay.go`、`internal/telemetry/watermark.go`、`internal/telemetry/cleanup.go`、`internal/telemetry/writer.go`、`internal/telemetry/module.go`、`internal/telemetry/reads.go`、`internal/telemetry/sessions.go` |

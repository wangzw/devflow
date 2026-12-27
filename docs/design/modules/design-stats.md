# stats 模块

`stats` 位于 `internal/stats`，给用户的统计命令提供数据：按项目和日期统计期间结束的单元、项目整体和有关的会话，并列出期间落地的 [Bug 修复单元](../../glossary.md)的[缺陷来源](../../glossary.md)。它在 [host](design-host.md) 之下，读取 [reconcile](design-reconcile.md)、[ledger](design-ledger.md)、[telemetry](design-telemetry.md)、[session](design-session.md) 和 [external](design-external.md)，自己没有表，不提供 MCP 工具，也不写任何东西。心智模型是现翻账本出报表：每次请求都从数据库里存好的账、遥测、快照和异常清单重新算一遍，不访问 GitHub 和 git，算完就交出去，不另存一份。

先读职责和走查，再读[各项怎样得出](#各项怎样得出)和[缺陷来源](#缺陷来源)；接口的字段供查阅。

## 职责

- 提供统计接口：选出日期范围里结束的单元，为每个单元算出计划规模、改动规模、评审、各段用时、等待和被挡住的时长、token 用量，再算出项目一层的中位数和合计，以及有关会话的用量（REQ-stats-001 至 REQ-stats-010）。
- 提供缺陷来源接口：列出日期范围里落地的 Bug 修复单元，读出登记的[引入于](../../glossary.md)和存好的[代码追溯](../../glossary.md)结果，比较两处，给出结论，写明冲突是否说明过原因（REQ-stats-014 至 REQ-stats-020）。
- 提供把两种应答渲染成表格和 CSV 的函数，供命令行使用（REQ-stats-011）。

### 非职责

- 解析命令行、取得服务的地址、服务没有运行时报错，由 [host](design-host.md) 负责（REQ-stats-012）。
- 推导当前状态和各段用时，由 `ledger` 负责；按 [agent 归属](../../glossary.md)把 token 算到单元，由 `telemetry` 负责。
- 登记引入于、在落地之后做代码追溯，由 `ledger` 负责；提出冲突、保存说明的原因，由 `reconcile` 负责。统计时不重新追溯，也不读 issue 的正文。
- 按时间播放经过，由 [dashboard](design-dashboard.md) 的回放负责。
- 判断数字的好坏，替用户在两处来源之间选出一个。

## 外部接口契约

两个接口都只登记 GET，挂在 `host` 的 `api` 端点上，不要求会话标识，不导出为 MCP 工具（REQ-stats-013）。应答是 JSON，带 `Cache-Control: no-store`。字段供命令行渲染，随命令行一起改变，不对其他程序保证稳定。

两个接口的参数相同：

| 参数 | 必填 | 含义 |
|---|---|---|
| `project` | 是 | 项目全名 |
| `from`、`to` | 否 | 本机日期，写作 `YYYY-MM-DD`，两头都含 |

日期范围总是 30 个本机日历日，除非两头都写（REQ-stats-002）：

| 写了什么 | 范围 |
|---|---|
| 都不写 | `to` 是今天，`from` 是 `to` 往前数第 29 天 |
| 只写 `from` | `to` 是 `from` 往后数第 29 天 |
| 只写 `to` | `from` 是 `to` 往前数第 29 天 |
| 都写 | 照写的，长短不限 |

`from` 晚于 `to`、日期写法不对，返回 `invalid-argument`；项目没有登记，返回 `unknown-project`。

数值字段没有值时，JSON 写 `null`，表格和 CSV 的这一格留空，不写成零。中位数在个数为偶数时取中间两个的平均。

### 统计

`GET /api/v1/stats` 返回 `{project, from, to, units, summary, sessions}`。条目写成 `{id, kind, title, issue, status}`，会话写当前的名字，注销的会话也列出并带 `retired`，时间是 RFC 3339。

`units[]` 是期间结束的单元，按结束的时刻排列，每一项：

| 字段 | 内容 |
|---|---|
| `item` | 单元 |
| `ended`、`ended_at` | 怎样结束，`landed`、`completed` 或 `withdrawn`，以及结束的时刻 |
| `plan` | `{work_items, longest_chain, first_batch, declared_items, code_lines, files}`，取自当前生命周期里最近一件带计划数的派发或计划变更，没有的项为 `null`（REQ-stats-003） |
| `submitted`、`landed` | 最后一次送审和落地的改动规模，写法与 `ledger.show` 的 `size` 相同；没有这件事时为 `null`（REQ-stats-004） |
| `review` | `{rounds, returned_items, handled_items}`（REQ-stats-005） |
| `phases[]` | `{name, seconds, count}`，`name` 是 `<前一件事>..<这件事>`（REQ-stats-006） |
| `waits` | `{answer, load, conflict, external}`，每种是 `{seconds, count}`（REQ-stats-007） |
| `blocked` | `{start, board, pending}`，被开工依赖、上车依赖挡住，以及有待定事项没有结果的秒数（REQ-stats-007） |
| `tokens` | `{input, output, cache_read, cache_creation, links}`，`links` 是没有撤销的 agent 归属个数（REQ-stats-008） |

`summary` 是项目一层：`counts` 写落地、完成、撤回各几个；其余每个数值字段写 `{median, total}`，只算落地和完成的单元（REQ-stats-010）。

`sessions[]` 是两类会话的并集：期间结束的单元现在的 owner 和 assignee，以及默认项目是本项目、期间有用量的会话，注销的会话也包括在内。没有用量的会话只在作为 owner 或 assignee 时列出；默认项目为空的会话和属于别的项目的会话，也只作为 owner 或 assignee 时列出。每一项（REQ-stats-009）：

| 字段 | 内容 |
|---|---|
| `session` | 会话 |
| `retired` | 会话是否已注销，注销的为 `true`，否则为 `false`，始终写出 |
| `tokens` | `{total, overhead, attributed, unattributed}`，每一项是一组 `{input, output, cache_read, cache_creation, total}`，四类和它们的合计；`total` 一组的每个数等于后三组相应的数之和（REQ-stats-009） |
| `requests` | 模型请求的次数，取自 `telemetry_daily.api_requests`，与归属表 `telemetry_link_tokens`、`telemetry_daily_split` 里的 `requests` 列无关 |
| `tools[]` | `{name, calls, failures}`，按工具名 |

### 缺陷来源

`GET /api/v1/stats/origins` 返回 `{project, from, to, units}`。`units[]` 是日期范围里落地的 Bug 修复单元，按落地的时刻排列，每一项（REQ-stats-014）：

| 字段 | 内容 |
|---|---|
| `item` | 单元 |
| `issue` | `{number, title, created_at}`，取自快照 |
| `landed_at` | 期间里最近一次落地登记的时刻 |
| `introduced_by` | `{state, items[], unknown}`。`state` 取 `units`、`unknown` 或 `unrecorded`：写了单元的，`items[]` 是这些单元，可以属于其他项目；未查明的，`unknown` 是原因；没有登记的两项都为空（REQ-stats-016） |
| `trace` | 期间里最近一次落地的追溯，`{state, detail, traced_at, fixes[], units[], unmatched[]}`，各字段的取值与 [`ledger.show`](design-ledger.md#ledgershow) 的代码追溯相同。`state` 为 `pending` 时，`detail` 与 `ledger.show` 一样分三种情况：修复提交还没有定出的是“fix commits not known yet”，`fixes[]` 为空；有待算的修复提交的，取第一个待算的提交的原因；其余只剩未尝试的是“not traced yet”。`fixes[]` 列出每个修复提交和它自己的状态，已经算好或算不出的照列，还没有算的为 `untried`。`units[]` 和 `unmatched[]` 在整件算好之前为空，还没有尝试过的 `traced_at` 为 `null`（REQ-stats-017、REQ-stats-018） |
| `status` | `agree`、`recorded-only`、`traced-only`、`conflict` 或 `none`（REQ-stats-019） |
| `common[]` | 两处共同的单元 |
| `dismissal` | 只在 `conflict` 上有，`{dismissed, reason, at}`：冲突的异常是否说明过原因、原因和说明的时刻，没有说明的后两项为空。说明之后引入于或追溯又变了的，以及列出的不是单元当前那次落地的，都按没有说明（REQ-stats-020） |

### 渲染

```go
func RenderTable(w io.Writer, r Report) error
func RenderCSV(w io.Writer, r Report, table string) error // table 是 units、summary 或 sessions
func RenderOriginsTable(w io.Writer, r OriginsReport) error
func RenderOriginsCSV(w io.Writer, r OriginsReport) error
```

JSON 就是接口的应答原样输出。表格输出整份结果：统计依次是单元、项目和会话三张表，缺陷来源是一张单元的表；会话表的第一列是 `session`，第二列是 `retired`，token 只显示四组各自的合计，分类在 JSON 和 CSV 里。CSV 一次输出一张表：统计按 `table` 选单元、项目或会话，会话表的 `session` 后是 `retired`，token 每组五列，即输入、输出、读缓存、写缓存和合计，四组共二十列，加上前两列和最后的 `requests`、`tools`，共 24 列；缺陷来源只有单元一张，每个单元一行，几个单元或提交写在同一格里、用空格分开。表格和 CSV 都由这几个函数从同一份 `Report` 或 `OriginsReport` 生成，所以 CSV 的每张表与 JSON 里对应的部分内容相同（REQ-stats-011）。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [reconcile](design-reconcile.md) | `OriginConflicts`，冲突的异常是否说明过原因和说明时的依据；`OriginBasis`，由现在的引入于和追溯算出依据 | 只读事务 |
| [ledger](design-ledger.md) | `List`（按结束的时刻）、`Events`、`Metrics`、`SizeOfMany`（一次取最近送审和落地两件事件的规模）、`Waits`、`BlockedSpans`、`PendingSpans`、`AgentLinks`、`GetMany`；`EventsSince`、`OriginsFrom`、`Origins`、`Traces` | 只读事务，不重新推导 |
| [telemetry](design-telemetry.md) | `LinkTokens`，每条 agent 归属的 token；`SessionUsage`，会话按天的用量 | 只读事务 |
| [session](design-session.md) | `All`，返回全部会话的编号、当前名字、默认项目和注销时刻 | — |
| [external](design-external.md) | `Find`；`Get`，按项目编号读项目名，只读本地库；`Facts`，快照里 issue 的类型、标题和提出时间 | 只读快照，不访问 GitHub 和 git |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。

## UML 图

缺陷来源在一个只读事务里读完存好的结果：

```mermaid
sequenceDiagram
    participant C as devflow stats origins
    participant S as stats
    participant L as ledger
    participant X as external
    participant R as reconcile
    C->>S: GET /api/v1/stats/origins
    S->>L: 只读事务：期间落地的单元，OriginsFrom
    S->>X: 同一事务：Facts，只留 issue 类型是 Bug 的
    S->>L: 同一事务：Origins 和 Traces
    S->>R: 同一事务：OriginConflicts
    S->>S: 比较两处来源，得出结论
    S-->>C: JSON
```

引入于随建立或修改单元登记，每次落地各有一份追溯，统计只读存好的结果。

## 核心数据结构

```go
type Report struct {
    Project  string
    From, To string // YYYY-MM-DD
    Units    []UnitRow
    Summary  Summary
    Sessions []SessionRow
}

type OriginsReport struct {
    Project  string
    From, To string
    Units    []OriginRow
}
```

各字段与[外部接口契约](#外部接口契约)的 JSON 一一对应。`Report` 和 `OriginsReport` 是命令行读到的应答解码之后的结构，渲染函数只读它们。

## 核心算法与流程

### 走查

项目 example/app，统计 12 月 1 日到 7 日。

单元 15 在 12 月 5 日落地。它的事件和账上的其他记录：

| 账上的记录 | 统计里的结果 |
|---|---|
| 派发时服务记下计划规模 6、3、3，会话报 6 个工作项、900 行、14 个文件；12 月 2 日计划变更，改为 7、3、4 和 7 个、1000 行、15 个文件 | `plan` 取计划变更时的 7、3、4、7、1000、15 |
| 送审两次，第二次的改动规模代码增加 820、删除 160 行；落地的改动规模相同 | `submitted` 和 `landed` 都是这一份 |
| 退回两次，`returned-items` 是 3 和 1；两次再送审，`handled-items` 是 3 和 1 | `review` 是 2 轮、4 个、4 个 |
| 用时统计信息里 `started..submitted` 两条，10800 秒和 3600 秒 | `phases` 里 `started..submitted` 是 14400 秒、2 次 |
| 单元 15 等本机负载 25 分钟，工作项 41 等答复 40 分钟 | `waits.load` 1500 秒、1 次，`waits.answer` 2400 秒、1 次 |
| 派发之后被开工依赖挡住 2 小时，有一个待定事项 1 小时没有结果 | `blocked` 是 7200、0、3600 |
| agent 归属：`wf_3a9c` 到单元 15，`a7f20e` 到工作项 41，`a1b2` 到工作项 42 已撤销，它的请求原始遥测还在，已全部改算走 | `tokens` 是三条归属在遥测里的合计，`a1b2` 那条为零；`links` 是 2 |

缺陷来源：

| 单元 | 引入于 | 期间里最近一次落地的追溯 | 结论 |
|---|---|---|---|
| 70，#60 | 单元 15，example/lib 的单元 8 | `ready`：9c1 改掉 12 行，10 行由单元 15 落地的提交写入，2 行由直接推送的 5e2 写入 | `agree`，共同的是单元 15；单元 8 只在引入于里，5e2 列在 `unmatched` |
| 71，#61 | 未查明，“logs incomplete” | `ready`：单元 12 写入的 4 行 | `traced-only` |
| 72，#62 | 没有登记 | `pending`，刚落地 | `none` |
| 74，#64 | 单元 15 | `unavailable`，“merge commit” | `recorded-only` |
| 75，#65 | 单元 18 | `ready`：1d0 改掉 6 行，都由单元 12 的 77e 写入 | `conflict`，`dismissal` 写明已说明和原因 |
| 76，#66 | 单元 15 | `ready`：单元 12 写入的 3 行 | `conflict`，没有说明 |
| 84，#68 | 单元 15 | `ready`：单元 15 写入的 5 行 | `agree` |

单元 60 在启用之前建立，单元 80 的 issue 类型是 Task，都不列出。单元 84 落地之后又重新开始，现在没有结束，照样列出；单元 70 在期间里落地两次，按第二次列出。

### 选出单元

单元的结束时刻落在 `from` 当天 0 点到 `to` 第二天 0 点之间（本机时区）的入选，由 `ledger.List` 按项目、种类、已结束和结束时刻的范围选出。结束之后又重新开始、现在没有结束的不入选；重新开始之后再次结束的，按最近一次结束。

### 各项怎样得出

全部在一个只读事务里读取，各单元的数是同一时刻的。

| 字段 | 怎样得出 |
|---|---|
| `plan` | 当前生命周期（最近一次 `created` 或 `reopened` 之后）里最近一件带计划数的 `dispatched` 或 `replanned` 的统计信息：`plan-work-items`、`plan-longest-chain`、`plan-first-batch` 由服务写入，`plan-declared-items`、`plan-code-lines`、`plan-files` 由会话上报。带计划数指有 `plan-code-lines`、`plan-review-lines`、`plan-files`、`plan-declared-items` 中至少一项（按有没有这个键判断，值为零也算）；六项都出自这一件事，换 engineer 的再派发不报计划数，因为计划没有变；重新开始之后没有再报的为 `null`，这一点与 `phases` 包括重新开始之前不同 |
| `submitted`、`landed` | 按次序最近一件 `submitted` 和 `landed`，用 `SizeOfMany` 一次取这两件事件的规模。状态不是 `ready` 的照写状态，不写数 |
| `review` | `returned` 的件数，全部 `returned` 上 `returned-items` 的和，全部 `submitted` 上 `handled-items` 的和 |
| `phases` | 单元自己的事件上名字是 `<前一件事>..<这件事>` 的统计信息，按名字求和、计数，包括重新开始之前的 |
| `waits` | `Waits` 取单元和它的工作项上的等待记录，每条的时长是结束减开始，用登记的时刻 |
| `blocked` | `BlockedSpans` 分别取开工和上车两步，`PendingSpans` 取待定事项，都从单元最近一次建立或重新开始算起；没有结束的段算到单元结束 |
| `tokens` | `AgentLinks` 取单元和它的工作项上的全部 agent 归属，包括撤销了的，`telemetry.LinkTokens` 给出每条的 token，相加。撤销了的归属只剩过了保留期、没有改算走的那部分（[telemetry](design-telemetry.md#token-的归属)），所以这样相加与会话的 `attributed` 一致 |

`summary` 的中位数和合计只算落地和完成的单元，撤回的单元在 `counts` 里计数：撤回的单元只做了一部分，放进中位数会把它拉低。一个字段在某个单元上为 `null` 时，这个单元不参加这个字段的中位数和合计；一个字段在全部单元上都为 `null` 的，中位数和合计也为 `null`。

`sessions` 列出两类会话的并集。必列的是入选单元现在的 owner 和 assignee，去掉重复的，没有用量的也列出。`session.All` 读出全部会话，包括已注销的；默认项目是本项目的会话（`session.Project`）加入候选，编号为零的跳过。必列会话和这些候选去重后，对它们调用一次 `telemetry.SessionUsage`，按 `from` 到 `to` 的每一天相加。非必列会话在期间有用量才列出：调度开销、算到归属上的、没有归属的三组 token 各自的输入、输出、读缓存和写缓存任一不为零，或模型请求次数不为零，或 `tools[]` 任一项的调用或失败次数不为零。用量本身仍不分项目，一个会话同时为别的项目工作时，那部分也算在里面；默认项目为空的会话和属于别的项目的会话不会因为有用量加入，是 owner 或 assignee 时照旧列出。会话名取 `session.All` 的结果，查不到时为空串。`retired` 在注销时刻不为空时写 `true`；注销只改会话记录的 `key`、`retired_at`、`retired_by` 和 `handed_over_to`，名字、默认项目、目录和登记时刻不变，所以已注销会话仍归原项目。`total` 是调度开销、算到归属上的和没有归属的三项之和。会话的请求次数取自 `telemetry_daily.api_requests`，由 `SessionUsage.Requests` 给出，不按归属表里的 `requests` 相加。会话按名字排列，名字相同的按编号。

### 缺陷来源

全部在一个只读事务里读取，不访问 GitHub 和 git，不重新追溯（REQ-stats-015）：

1. 用 `ledger.EventsSince` 取这个项目在 `from` 当天 0 点之后登记的 `landed`，留下登记的时刻早于 `to` 第二天 0 点的，按单元分组，每个单元取期间里 `EventRecord.Position` 最大的那次落地，也就是按账上的次序最晚的一次，不按登记的先后，用 `before` 补登的较早的落地因此不会取代它；留下编号大于 `ledger.OriginsFrom` 的单元。不论单元现在的状态，落地之后重新开始的、撤回的照样列出；期间里没有落地的单元不列出，因为没有落地就没有修复提交。
2. 用 `external.Facts` 取快照里的 issue，留下类型是 Bug 的单元，取出 issue 的标题和提出时间。快照里还没有这个 issue 的不列出。
3. 用 `ledger.Origins` 和 `ledger.Traces` 读出引入于和追溯，追溯取期间里最近一次落地的那一份，它不一定是单元当前的一份；还没有算好的照存好的取值写出。
4. 按下一节比较。结论是冲突的：列出的追溯不是单元当前那次落地的，一律写没有说明，不计算依据；是当前的，用 `reconcile.OriginConflicts` 读出这条异常，它说明过原因，而且 `reconcile.OriginBasis` 由现在的引入于和这份追溯算出的依据与 `DismissedBasis` 相同，才写已说明，否则写没有说明（REQ-stats-020）。例如说明之后引入于从单元 18 改为单元 19，追溯仍是单元 12，下一次核对之前运行统计，结论仍是冲突，写没有说明。

请求的用时随期间落地的 Bug 修复单元增长，与 git 和 GitHub 无关，目标见[性能与容量目标](../architecture.md#性能与容量目标)。

### 比较两处来源

记引入于的单元为 I，追溯对到的单元为 T。未查明和没有登记的，I 为空；追溯是 `pending` 或 `unavailable` 的，T 为空；`unmatched` 不算在 T 里。一处“有”，指它至少有一个单元：

| I | T | 结论 |
|---|---|---|
| 没有 | 没有 | `none` |
| 有 | 没有 | `recorded-only` |
| 没有 | 有 | `traced-only` |
| 有 | 有，与 I 有共同的单元 | `agree`，`common` 写共同的单元，只在一边的照常列在各自那一处 |
| 有 | 有，与 I 没有共同的单元 | `conflict` |

两处分别列在 `introduced_by` 和 `trace` 里，结论只是把两处放在一起看，不改动任何一处（REQ-stats-019）。冲突时，`trace` 已经带着修复提交、写入的提交和行数，供用户判断（REQ-stats-017）。这张表与 [reconcile](design-reconcile.md#缺陷来源) 判断 `origin-conflict` 的条件相同，所以列出的是当前那次落地时，统计里的冲突对账都会提出；列出的是较早一次落地时，对账不核对它。

## 错误与失败语义

| 情况 | 应答 |
|---|---|
| 参数不合法 | `invalid-argument`，`detail` 写明哪个参数 |
| 项目没有登记 | `unknown-project` |
| 追溯待算或算不出 | 不算错误，`trace.state` 写明，`detail` 写原因（REQ-stats-018） |
| 服务正在停止 | `stopping` |

两个接口都不改变账、遥测、异常清单和外部系统，重复请求得到同一时刻的同样结果，失败之后可以直接重试。

## 并发与事务边界

- 统计在一个只读事务里读完账和遥测，不访问外部系统，不取写锁，不挡住记账。
- 缺陷来源同样在一个只读事务里读完账、快照和异常清单，不访问外部系统，读到的引入于、追溯和说明是同一时刻的。
- 不缓存结果，几个请求同时进行互不影响。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 统计接口 | 已实现 | `internal/stats/report.go`、`internal/stats/http.go`、`internal/stats/module.go` |
| 缺陷来源接口 | 已实现 | `internal/stats/origins.go`、`internal/stats/http.go`、`internal/stats/module.go` |
| 渲染 | 已实现 | `internal/stats/render.go` |

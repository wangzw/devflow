# observe 模块

> 生产归属：telemetry phase 1 #420 提供 `internal/metrics` 与最小 `internal/observe`；#468 的 #469 至 #471 完成视图、报告、changes、计数器与中间件；Task 3 的 3.4 至 3.6、3.10 只补测试/Harness，不拥有生产实现。observe OpenAPI fragment 延后到 phase 4，Task 3 的 `/openapi.json` 不包含 observe 路径，也不新增 observe MCP 工具。

observe 是 devflow 服务内的只读观察面，代码目录为 `internal/observe`，缺省由 host 装配（加载配置时 `observe.enabled` 缺省 `true`）；显式配置 `observe.enabled: false` 才关闭。观察面启用要求合并列车启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按配置错误拒绝启动，不自动关闭 observe；`observe.metrics` 缺省仍为 `false`。它把 train 的只读读取结果投影成 dashboard、CLI 与 HTTP 调用方消费的数据：当前视图、cursor 增量、报告、指标与日志字段。它不持有合并列车状态，不写 target，不调用 GitHub，也不产生事件。心智模型是：train 的状态是唯一真相，observe 只做带版本号的投影。

阅读顺序：核心概念与职责给出边界；外部接口契约与依赖是调用方与实现方之间的约定；UML 图与核心数据结构给出数据形状；核心算法与流程给出 cursor、投影、聚合与指标的计算；错误与失败语义、并发与事务边界用于最后自检。走查在核心算法与流程开头，给出一次 dashboard 拉取与长轮询的 cursor 变化。

## 核心概念

本模块围绕只读投影组织。合并列车、合并段、下一基点、作废、失败动作与断枝按[术语表](../../glossary.md)的定义使用。train 的 SQLite 持有合并列车状态，target actor 串行执行状态变更，observe 不复制这份状态；每次请求只经 train `Service` 的只读读取方法取得当前快照、事件或报告，再按消费者需要重新组织。快照、报告与配置对应 train 的 GET operation；事件和事件位置由 train 在进程内提供，没有对应的对外 operation 或应答字段。投影不增加状态读取路径，也不产生新的写路径。

投影面向 dashboard、CLI 与观测者。dashboard 需要稳定的 JSON 形状、可缓存的视图与增量游标；CLI 需要可脚本化的报告与指标；观测者需要固定字段的日志。这些消费者不应依赖 train 的内部表结构，也不应直接查询 GitHub。observe 因此把 train 的只读读取方法当作唯一输入，把输出固定为本文列出的端点、JSON 字段、事件 payload、指标名与日志字段。

事件契约单独版本化。train 产生事件，observe 读取事件并加上观察面的外封装；事件 payload 的 `schema_version` 标识主版本，同一主版本只允许追加字段与新增事件类型，删除、改名、改类型或改语义必须进入新的主版本。消费方按主版本选择请求的版本，按 cursor 读取增量。

observe 端点不推送。train 不对外提供事件的订阅、事件流或读取工具；会话从[通知](design-notify.md)得知合并段的结果和目标分支的变化。observe 为 dashboard、CLI 等 HTTP 调用方提供按 cursor 拉取与长轮询，是 train 事件对外唯一的按位置回读途径，保留期内的事件都能从这里取得（REQ-observability-008）。

## 职责

- 把 `train.status` 的 target 快照投影为 `TrainView`，计算每个合并段的展示阶段、阻塞摘要与已等待时长。
- 把 `train.config` 与各 target 的 `train.status` 投影为 `FleetView`，给出 target 来源、队列深度、失败数、断枝与暂停标志。
- 把 train 在进程内提供的事件投影为带 `cursor`、`schema` 与稳定 payload 的变更页，提供长轮询与分页。
- 定义事件 schema 的主版本、兼容规则与 payload 稳定面，并在读取时校验与映射。
- 把 `train.report` 投影为单 target 或跨 target 的报告，计算合计、加权首轮通过率、合并中位耗时、断枝时长与 CI 优化指标。
- 定义指标集合，从快照、报告与进程内指标记录器生成 gauge、counter 与 histogram，经 OpenTelemetry 上报，并以 Prometheus 文本格式暴露同一组样本。
- 在 `observe.enabled` 与 `observe.metrics` 同时为 true 时注册接口耗时观察中间件，记录 operation 处理耗时与长轮询等待；中间件在 `c.Next()` 之后经 `speedhttp.OperationOf` 读取 operationId，只对 `train.*` 与 `observe.*` 的 operation 路由计量一次。`project` 标签只取已登记项目的规范名称：请求带 `project` 查询参数时按该值经只读 `external.Find` 大小写不敏感解析，为空、格式不合法、未登记或解析失败时跳过记录且不回退会话项目；未带查询参数时只有 `train.*` 可使用会话项目并经同样解析，`observe.*` 与全项目指标抓取不记录。解析到已登记项目后，所有 HTTP 状态（包括 400、404 与 5xx）都记录一次；缺少记录器或计数器依赖、跳过路径与未匹配请求不调用解析，未匹配路由、普通路由与其他模块 operation 不记录。
- 定义 observe 自己的结构化日志字段与记录，不改变 speed log 的格式、目的地与脱敏；值形态脱敏仍由 speed log 负责，规则含启动时登记的 GitHub token 形态。
- 注册只读 HTTP 端点，直接经 `train.ManagerService` 解析项目并调用对应 `Service` 的只读 operation。
- observe OpenAPI fragment 延后到 phase 4；Task 3 的 `/openapi.json` 不包含 observe 路径。未来 fragment 使用 `devflow.observe.*` 名称、确认的 Accept/头和新错误契约，不暴露 MCP 工具。

### 非职责

- 合并段状态机、接收、检查调度、失败动作、落地与断枝，由 train 负责。
- 任何写 operation，由 train 负责；observe 没有 POST、PUT、PATCH 或 DELETE 路由。
- GitHub REST 与 Actions 调用，由 train 负责。
- 把 train 的事件变成发给会话的通知，由 [notify](design-notify.md) 负责；observe 不推送、不持有订阅，也不把 observe 端点导出为 MCP 工具。
- 事件的产生与持久化，由 train 内部的流水 `train_events` 负责；observe 只读取。
- 判断失败原因与选择失败动作，由调用方与 train 负责（[ADR-failure-attribution-in-session](../../adr/adr-failure-attribution-in-session.md)）；observe 只投影失败证据。
- `train.sync` 对账，由 train 负责（REQ-observability-007）；observe 不触发对账。
- dashboard 的 HTML、图形、交互与接入，由 dashboard 负责；observe 只提供只读 operation 与数据。
- 告警规则与告警后端，由部署方负责。
- 日志的格式、目的地、级别过滤与脱敏，由 speed 的 log 模块负责；值形态规则含 `external` 与 `train` 启动时登记的 GitHub token 形态。
- 认证与授权。服务只监听回环地址，observe 的 operation 声明为公开；引入远程访问时由 speed 的 authn 模块承担。
- 配置的真相，由 speed 的 config 模块负责；observe 只读取 `observe.*`。

## 术语表

| 术语 | English | 适用范围 | 定义 |
|---|---|---|---|
| 观察面 | observation surface | 本模块 | observe 对外提供的只读视图、变更流、指标与日志字段的合称。 |
| 投影 | projection | 本模块 | 从 train 的读取 operation 结果派生 dashboard 数据的过程，不复制状态。 |
| 视图 | view | 本模块 | 由 train 快照按消费者需要组织出的 JSON 结构。 |
| 变更页 | change page | 本模块 | 一次 cursor 增量读取返回的事件集合。 |
| 外封装 | envelope | 本模块 | 事件在 observe 输出中的固定外层，含 cursor、schema、type、at、target、segment_id 与 payload。 |

## 外部接口契约

### 通用约定

所有端点都是 GET，声明为公开，路径前缀为 `/api/v1/observe`。请求与应答为 JSON，指标端点除外。错误统一使用 `internal/apperr.Error`，`type` 为 `urn:devflow:` 加错误码，不新增错误码。

observe 的每个请求直接经 `train.ManagerService` 解析项目并读取 `Service` 的只读操作，不经过 HTTP `ManagerService`，也不读取 train 的 SQLite 表、不查询 GitHub。请求继承调用方上下文，调用方断开时 train 事件读取的等待随之取消。读取 `train.status` 首次注册 target 时由 train 读取远端 head 并写 `train_targets`，这是 train 的行为，不构成 observe 的写路径。

observe 端点只提供 HTTP，不导出为 MCP 工具。MCP 调用方使用 `mcp__devflow__train_*` 工具；dashboard 与 CLI 走本文的 HTTP 端点。Task 3 不注册 observe OpenAPI 路径；phase 4 的未来 fragment 使用 `devflow.observe.*` schema、`application/vnd.devflow.observe+json`、`X-Devflow-Observe-Schema`/`X-Devflow-Observe-Cursor`，且仍然不暴露 MCP 工具。

端点版本用 `Accept: application/vnd.devflow.observe+json; version=1` 协商；省略 `Accept` 或省略版本参数时取 1。请求的主版本不是 1 时当前以 `invalid-argument` 拒绝（保留 406 语义设计），附支持的 schema 信息。事件主版本由事件 payload 的 `schema_version` 单独表达，事件 schema key 为 `devflow.observe.event/v`，payload 的 `schema_version` 与端点版本无关。

通用应答头：

| 头 | 值 |
|---|---|
| `Content-Type` | `application/json; charset=utf-8`；指标端点为 `text/plain; version=0.0.4; charset=utf-8` |
| `X-Devflow-Observe-Schema` | `devflow.observe/v1` |
| `X-Devflow-Observe-Cursor` | `observe.train` 返回的 cursor；变更页用应答体的 `next_cursor` |
| `ETag` | `observe.train` 为弱 ETag，写成 `W/"<64 位小写十六进制 SHA-256>"`；摘要对 `TrainView` 各合并段的 `age_seconds` 置零后的 JSON 编码计算；`If-None-Match` 命中返回 304，无应答体 |
| `Cache-Control` | `no-store` |

### operation

| 操作名 | 方法与路径 | 请求 | 成功应答 | 需求 |
|---|---|---|---|---|
| `observe.trains` | `GET /api/v1/observe/trains` | 必填 `project` | `FleetView` | REQ-observability-001、REQ-observability-006 |
| `observe.train` | `GET /api/v1/observe/trains/{target}` | 路径参数 `target`、必填 `project` | `TrainView` | REQ-observability-001、REQ-observability-002 |
| `observe.changes` | `GET /api/v1/observe/trains/{target}/changes` | 路径参数 `target`、必填 `project`、`cursor`、`wait` | `ChangePage` | REQ-observability-003、REQ-observability-004、REQ-observability-008、REQ-observability-010 |
| `observe.report` | `GET /api/v1/observe/report` | 必填 `project`、可选 `target`、可选 `since` | `ReportView` | REQ-observability-005 |
| `observe.metrics` | `GET /api/v1/observe/metrics` | 可选 `project`、可选 `target`，仅 `observe.enabled && observe.metrics` 时注册 | Prometheus 文本 | REQ-observability-001、REQ-observability-005 |

路径参数中的 `target` 与 train 使用同一编码：`/` 写作 `~`，例如 `integ/release-1` 写作 `integ~release-1`；服务解析路径时还原。查询参数中的 `target` 使用原名。JSON observe 路由的 `project` 必须显式给出，不读取会话默认项目；`observe.metrics` 省略 `project` 时采集全部已登记项目。

### `observe.trains`

返回所有已知 target 的摘要。target 列表来自 `train.config` 的 `targets`，每项的 `name` 投影为 `target`，`source` 原样投影。请求没有参数。

`FleetView`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `schema` | string | `devflow.observe.fleet/v1` |
| `targets` | array | `FleetEntry`，按 `target` 字典序排列 |

`FleetEntry`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `target` | string | target 分支名 |
| `source` | string | `configured` 或 `implicit`，来自 `train.config` |
| `phase` | string | `idle`、`running`、`failed`、`broken`、`paused` 或 `unknown` |
| `cursor` | integer | 该 target 当前事件 cursor，由 train 在进程内与快照同一次读取给出 |
| `head` | string | target head |
| `next_base` | string | 下一基点 |
| `open_segments` | integer | 未落地合并段数 |
| `failed_segments` | integer | 未落地且 `state=failed` 的合并段数 |
| `broken` | bool | 是否处于断枝 |
| `paused` | bool | 是否手动暂停 |
| `observed_at` | time | 快照时间 |

单个 target 的 `train.status` 读取失败时，该 target 仍出现在 `targets` 中，`phase` 为 `unknown`，其余字段为空或零，`observed_at` 为零时间；失败原因写入日志，不写入应答。全部 target 都读取失败时返回 `external-unavailable` 502。`train.config` 读取失败时返回 `external-unavailable` 502。

### `observe.train`

返回一个 target 的当前视图。observe 直接读取 `train.status(target)`；target 不匹配 `allowed-targets` 时返回 `invalid-argument` 400，远端分支不存在时返回 `not-found` 404。

`observe.train` 的 `ETag` 是弱 ETag，写成 `W/"<64 位小写十六进制 SHA-256>"`，由应答内容算出：复制 `TrainView`，在副本中把每个 `SegmentView` 的 `age_seconds` 置零，对副本做 JSON 编码，再对编码结果取 SHA-256。`target`、`cursor`、`observed_at`、各合并段的状态与明细等字段都参与计算；只有 `age_seconds` 的值不参与，它随调用时间变化，不代表视图内容变化。排除 `age_seconds` 后内容相同则两次应答的 ETag 相同，`If-None-Match` 按弱比较匹配，带不带 `W/` 的同一摘要都命中并返回 304；304 没有应答体，客户端按本地保存的 `accepted_at` 与当前时间重算 `age_seconds`。任一其他字段变化时 ETag 不同，携带旧值的 `If-None-Match` 不命中，返回 200 与新应答体。

`TrainView`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `schema` | string | `devflow.observe.train/v1` |
| `target` | string | target 分支名 |
| `cursor` | integer | 该 target 当前事件 cursor，由 train 在进程内与快照同一次读取给出 |
| `observed_at` | time | `train.status.observed_at` |
| `head` | string | target head |
| `next_base` | string | 下一基点 |
| `phase` | string | 按本文的优先级计算 |
| `segments` | array | `SegmentView`，按接收顺序 |
| `breakage` | null 或 object | `since`、`failing`、`last_passed` |
| `paused` | null 或 object | `since`、`reason` |
| `resources` | array | `ResourceView`，按 `kind`、`pool` 排序 |

`SegmentView`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `id` | integer | 合并段 id，也是接收顺序 |
| `position` | integer | 在未落地合并段中的位置，从 1 开始 |
| `kind` | string | `segment` 或 `urgent` |
| `branch` | string | 合并段分支名 |
| `base` | string | 合并段 base |
| `head` | string | 合并段 head |
| `state` | string | `accepted`、`checking`、`passed` 或 `failed` |
| `phase` | string | `queued`、`checking`、`waiting`、`ready`、`blocked` 或 `failed` |
| `tag` | string | 不透明关联标识 |
| `check_pr` | null 或 integer | 检查请求号，来自 `train.status` 的 `check_pr`；检查请求还没开出时为 null，字段必有 |
| `requested_by` | string | 提交方标识 |
| `accepted_at` | time | 接收时间 |
| `age_seconds` | integer | `now - accepted_at`，小于零时取 0 |
| `blocker` | object | `reason` 与 `detail`，来自 `train.status` 的 `blocked_by` 与 `blocked_detail` |
| `failure` | null 或 object | 失败证据，原样投影 `train.status` 的 `failure` |

`ResourceView`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `pool` | string | runner label 或 `hosted` |
| `kind` | string | `self-hosted` 或 `hosted` |
| `online` | integer | self-hosted 在线数；hosted 为 0 |
| `busy` | integer | self-hosted 忙碌数，包含全部在跑检查；hosted 为 0 |
| `pending` | integer | 本服务已放行但 GitHub 快照尚未反映的预约数；没有预约时为 0 |
| `max_concurrent_jobs` | null 或 integer | hosted 并发上限；self-hosted 为 `null` |
| `in_progress` | integer | hosted 在跑的 job 数；self-hosted 为 0 |
| `available` | null 或 integer | 扣除 `pending` 后的可用量；hosted 未设上限时为 `null` |

target 的 `phase` 按以下优先级取第一个成立的取值：

1. `paused`：`paused` 非空。
2. `broken`：`breakage` 非空。
3. `failed`：任一未落地合并段 `state=failed`。
4. `running`：`segments` 非空。
5. `idle`：其余情况。

### `observe.changes`

按 cursor 读取事件增量。`cursor` 是上一次应答的 `next_cursor`；省略时从当前最新 cursor 开始，不重放历史。`wait` 是最长等待秒数，取值 0 到 30，默认 0。

`observe.changes` 是 train 事件对外唯一的按位置回读路径：observe 经 `Service` 的进程内事件读取取得 `train_events` 里的事件，不调用任何 train operation。该位置之后有事件已被清理时透传 `cursor-expired`。train 的事件变成发给会话的通知由 [notify](design-notify.md) 读取同一份流水完成，不经过 observe。

`ChangePage`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `schema` | string | `devflow.observe.changes/v1` |
| `cursor` | integer | 请求的 cursor；省略时为开始读取时的最新 cursor |
| `next_cursor` | integer | 本页最后一个事件的 cursor；没有事件时等于 `cursor` |
| `has_more` | bool | 是否因分页上限还有未返回的事件 |
| `event_schema` | null 或 string | 遇到不支持主版本事件时的 schema，写作 `devflow.observe.event/v<主版本>`；没有遇到时为 `null` |
| `supported_schema` | string | 服务支持的事件 schema，当前为 `devflow.observe.event/v1` |
| `unsupported_event_id` | null 或 integer | 遇到不支持主版本的事件 id；没有时为 `null` |
| `events` | array | `Change`，按 cursor 升序；兼容前缀仍交付 |

`Change`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `cursor` | integer | 事件的 `id`，对调用方不透明 |
| `schema` | string | 事件外封装的 schema，当前为 `devflow.observe.event/v1` |
| `type` | string | 事件类型，取值见下表 |
| `at` | time | 事件时间 |
| `target` | string | target 分支名 |
| `segment_id` | null 或 integer | 段级事件的合并段 id；target 级事件为 `null` |
| `known` | bool | 是否为当前主版本已知的事件类型 |
| `payload` | object | 事件字段，至少含整数 `schema_version` |

`payload` 的映射规则：原事件的顶层定位字段 `id`、`type`、`at`、`segment_id` 进入外封装；`target` 由请求路径填入；其余顶层字段进入 `payload`。原事件没有 `schema_version` 时按 1 读取并补入 `payload`；`schema_version` 必须为正整数，否则按不支持的事件处理。`payload` 中未知字段原样保留。train 事件行的内部列（`segment_branch`、`segment_head`、`segment_session_id`、`actor_session_id`、`window_session_id`）不在 train 交给 observe 的事件里，`observe.changes` 不输出它们。

事件 payload 的稳定面：

| 事件类型 | `payload` 稳定字段 |
|---|---|
| `segment_accepted` | `schema_version`、`kind`、`branch`、`base`、`head`、`tag`、`requested_by`；urgent 时另有 `reason`、`voided_segments` |
| `segment_retry_requested` | `schema_version`、`requested_by`、`run_ids` |
| `run_started` | `schema_version`、`run_id`、`run_url`、`trigger`、`started_at` |
| `run_finished` | `schema_version`、`run_id`、`run_url`、`verdict`、`conclusion`、`started_at`、`ended_at`、`failed_jobs`、`failed_tests` |
| `segment_failed` | `schema_version`、`run_ids`、`failure` |
| `segment_passed` | `schema_version`、`run_ids`、`accepted_failure`、`reason` |
| `segment_voided` | `schema_version`、`branch`、`head`、`reason`、`reason_detail`、`by`、`next_base` |
| `segment_blocked` | `schema_version`、`blocked_by`、`detail` |
| `segment_landed` | `schema_version`、`base`、`head`、`landed_at`、`duration_seconds` |
| `target_breakage_opened` | `schema_version`、`since`、`failing`、`last_passed` |
| `target_breakage_closed` | `schema_version`、`since`、`closed_at`、`fixed_by`（含 `segment_id` 与 `head`；断枝期间没有合并段落地时 `segment_id` 为 0，`head` 为通过的 target head） |
| `target_paused` | `schema_version`、`since`、`reason`、`requested_by` |
| `target_resumed` | `schema_version`、`since`、`reason`、`requested_by` |
| `target_changed_externally` | `schema_version`、`previous_head`、`new_head`、`voided_segments` |
| `target_missing` | `schema_version`、`last_head`、`voided_segments` |
| `target_capacity_available` | `schema_version`、`open`、`capacity` |
| `submit_window_claimed` | `schema_version`、`window_id`、`tag`、`requested_by`、`position` |
| `submit_window_granted` | `schema_version`、`window_id`、`tag`、`requested_by`、`next_base`、`expires_at`、`queued` |
| `submit_window_ended` | `schema_version`、`window_id`、`tag`、`requested_by`、`end_reason`、`segments`、`submitted`、`submitted_segment_id` |

上表是 v1 已知的事件类型，`known` 为 `true`；`segment_blocked` 是段级事件，外封装带 `segment_id`；`target_capacity_available` 与三种提交窗口事件是 target 级事件，`segment_id` 为 `null`；这些事件和其他事件一样经 `observe.changes` 按位置回读（REQ-observability-010）。事件的触发条件与语义由 [train 模块](design-train.md)定义；上表固定 observe 对每种已知类型输出的 `payload` 字段集合。

`payload` 的字段来自 train 的 `Event` 的 JSON 编码：train 按事件类型写出它的全部载荷字段，零值也写出（见 [train 模块](design-train.md)的“进程内的事件读取”）；observe 取走进入外封装的 `id`、`type`、`at`、`segment_id` 与 `target`，其余照搬，`schema_version` 写为 1。所以每种已知类型的 `payload` 就是上表的字段，值为零或空的字段也在，例如 `segment_passed` 的 `accepted_failure` 为假时是 `false`，`segment_voided` 总带被作废合并段的 `branch` 与 `head`；唯一的例外是普通提交的 `segment_accepted` 不带 `reason` 与 `voided_segments`。事件行的内部列不在其中。逐类型核对 `observe.changes` 输出的 `payload` 字段集合与上表相同、零值字段也在的测试是 `internal/observe/changes_payload_test.go` 的 `TestChangesProjectedPayloadFieldsMatchStableTable`。新增事件类型在同一主版本内属于兼容变更，`known` 为 `false`，`payload` 原样返回。

### `observe.report`

返回一个 target 或全部 target 的报告。`target` 省略时聚合 `train.config` 中的全部 target。`since` 为 RFC3339 时间，省略时取当前时间减去 `observe.report-window`；早于 30 天前或晚于当前时间返回 `invalid-argument` 400。

`ReportView`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `schema` | string | `devflow.observe.report/v1` |
| `from` | time | 各 target 报告 `from` 的最小值；没有 target 时为请求的 `since` 或默认窗口起点 |
| `to` | time | 各 target 报告 `to` 的最大值 |
| `targets` | array | `TargetReport`，按 `target` 字典序排列 |
| `total` | object | 聚合后的 `ReportTotals` |
| `errors` | array | 单个 target 读取失败时的 `target` 与 `cause`；成功时为空数组 |

`TargetReport`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `target` | string | target 分支名 |
| `landed` | array | 每项含 `segment_id`、`tag`、`base`、`head`、`landed_at`、`duration_seconds`、`check_pr`；`check_pr` 是检查请求号，必有，没有检查请求时为 `null`，原样取自 `train.report` |
| `voided` | array | 每项含 `segment_id`、`tag`、`reason`、`reason_detail`、`voided_at` |
| `checks` | object | `runs`、`passed`、`failed`、`median_run_seconds` |
| `rates` | object | `first_pass`、`first_pass_numerator`、`first_pass_denominator`、`median_time_to_land_seconds` |
| `breakages` | array | 每项含 `since`、`failing`；已关闭时含 `closed_at` |
| `retries` | integer | 窗口内 `train.retry` 操作接受次数 |
| `urgent_inserts` | integer | 窗口内 `kind=urgent` 合并段的接收数 |
| `performance` | object | `histograms` 与 `jobs`，原样复制 `train.report`；`jobs` 按 required check 名称分组 |
| `has_more` | object | 各列表是否因 train.report 的 limit 截断，原样复制 |

`landed`、`voided` 的 `tag` 由 `train.report` 原样转来，没有时为空字符串；取值见 [train 模块](design-train.md)的 `train.report` 一节。

`ReportTotals`：

| 字段 | 类型 | 含义 |
|---|---|---|
| `landed` | integer | 各 target 完整窗口的落地数之和；来自完整窗口聚合，不因 `TargetReport.landed` 列表截断而减少 |
| `voided_by_reason` | object | 按 `reason` 统计的完整窗口作废数；来自完整窗口聚合，不因 `voided` 列表截断而减少 |
| `check_runs` | integer | 各 target `checks.runs` 之和 |
| `check_passed` | integer | 各 target `checks.passed` 之和 |
| `check_failed` | integer | 各 target `checks.failed` 之和 |
| `first_pass` | number | 各 target `rates.first_pass_numerator` 之和除以 `first_pass_denominator` 之和；分母为 0 时省略 |
| `first_pass_numerator` | integer | 各 target `rates.first_pass_numerator` 之和 |
| `first_pass_denominator` | integer | 各 target `rates.first_pass_denominator` 之和 |
| `median_time_to_land_seconds` | integer | 汇总各 target 完整窗口 landed 时长后的中位数；不因列表截断而偏移 |
| `open_breakages` | integer | 完整窗口中与窗口相交且没有 `closed_at` 的断枝数；不因 `breakages` 列表截断而减少 |
| `breakage_seconds` | integer | 完整窗口中与窗口相交的已关闭断枝的 `closed_at` 与 `since` 之差的秒数之和；不因列表截断而减少 |
| `retries` | integer | 各 target `retries` 之和 |
| `urgent_inserts` | integer | 各 target `urgent_inserts` 之和 |

`ReportTotals` 不聚合 `performance` 的直方图与 `jobs`；这些明细按 `TargetReport.performance` 查看，Prometheus 指标也按 target 给出。

### `observe.metrics`

返回 Prometheus 文本格式的当前样本，**仅通过 `api` 端点的 `/api/v1/observe/metrics` 暴露，不提供 ops `/metrics`**。`project` 可选，省略时采集全部已登记项目；`target` 可选，省略时返回该项目全部 target。每个样本都带 `project`（`owner/repo`）标签，下表标签列省略 `project`。显式 `observe.enabled=false` 时路由不存在；观察面缺省启用（或显式启用）而 `observe.metrics=false` 时不注册该端点（404）。正文按指标名与标签排序，保证同一状态下的输出稳定。

指标定义：

| 指标名 | 类型 | 单位 | 标签 | 来源与计算 |
|---|---|---|---|---|
| `devflow_open_segments` | gauge | 1 | `target`、`state` | 按 `TrainView.segments[].state` 计数；`state` 取 `accepted`、`checking`、`passed`、`failed`，缺省为 0 |
| `devflow_queue_depth` | gauge | 1 | `target` | `TrainView.segments` 的长度 |
| `devflow_blocked_segments` | gauge | 1 | `target`、`reason` | 按 `blocker.reason` 计数；`reason` 取 `failure_pending`、`branch_protected`、`breakage`、`paused`、`resources`、`predecessor_not_landed`、`waiting_for_check`、`none`，缺省为 0 |
| `devflow_target_broken` | gauge | 1 | `target` | `breakage` 非空为 1，否则为 0 |
| `devflow_target_paused` | gauge | 1 | `target` | `paused` 非空为 1，否则为 0 |
| `devflow_oldest_segment_age_seconds` | gauge | s | `target`、`state` | 同状态未落地合并段的最大 `age_seconds`；没有该状态时为 0 |
| `devflow_resources_available` | gauge | 1 | `target`、`pool` | `ResourceView.available`；值为 `null` 时不输出该样本 |
| `devflow_first_pass_ratio` | gauge | 1 | `target` | `TargetReport.rates.first_pass`；没有已落地合并段时不输出 |
| `devflow_time_to_land_seconds` | gauge | s | `target` | `TargetReport.rates.median_time_to_land_seconds`；没有已落地合并段时不输出 |
| `devflow_last_observed_timestamp_seconds` | gauge | s | `target` | `TrainView.observed_at` 的 Unix 秒 |
| `devflow_landed_30d` | gauge | 1 | `target` | `train.report` 默认 30 天窗口内 `TargetReport.landed` 的长度 |
| `devflow_voided_30d` | gauge | 1 | `target`、`reason` | 30 天窗口内 `TargetReport.voided` 按 `reason` 计数 |
| `devflow_check_runs_30d` | gauge | 1 | `target`、`result` | 30 天窗口内 `result` 取 `passed`、`failed`、`other`；`other` 为 `runs - passed - failed`，小于 0 时取 0 |
| `devflow_retries_30d` | gauge | 1 | `target` | 30 天窗口内 `train.retry` 操作接受次数，取 `TargetReport.retries` |
| `devflow_urgent_inserts_30d` | gauge | 1 | `target` | 30 天窗口内 urgent 合并段接收数，取 `TargetReport.urgent_inserts` |
| `devflow_check_run_duration_seconds` | histogram | s | `target`、`result` | 检查运行耗时，`result` 取 `passed`、`failed`、`other`；`actions` 里有该 run id 的 `cancel_run` 动作且 `conclusion` 为 `cancelled` 的运行不计入 |
| `devflow_check_duration_seconds` | histogram | s | `target`、`result` | 单个 required check-run 的耗时，`result` 同上；Actions job 与同名 check-run 对应 |
| `devflow_check_wait_seconds` | histogram | s | `target`、`kind` | 合并段从接收到首次检查运行开始的时间，`kind` 取 `segment`、`urgent`；段作废之后才出现第一个检查运行的，不计入 |
| `devflow_land_wait_seconds` | histogram | s | `target` | 合并段从检查通过到落地的时间 |
| `devflow_failure_wait_seconds` | histogram | s | `target`、`action` | 失败合并段从进入 `failed` 到调用方动作、超时或间接作废的等待，`action` 取 `retry`、`accept`、`cancel`、`timeout`、`superseded`、`urgent_insert`、`target_changed`、`branch_changed`、`target_missing` |
| `devflow_segment_duration_seconds` | histogram | s | `target`、`kind`、`outcome` | 合并段从接收到结束的总耗时，`outcome` 取 `landed`、`voided` |
| `devflow_breakage_duration_seconds` | histogram | s | `target` | 断枝从打开到关闭的持续时间 |
| `devflow_operation_duration_seconds` | histogram | s | `project`、`operation`、`status` | operation 处理耗时，不含长轮询等待；`operation` 取 operationId，`status` 为 HTTP 状态码 |
| `devflow_events_wait_seconds` | histogram | s | `project`、`operation` | 长轮询实际等待时长，`operation` 取 `observe.changes` |
| `devflow_github_request_duration_seconds` | histogram | s | `project`、`method`、`outcome` | 每次 GitHub REST 请求耗时，`method` 为 Client 方法名，`outcome` 取 `ok`、`error`、`not_declared`；`not_declared` 仅用于 `RequiredChecks` 读取分支保护或 ruleset 时被视为该来源未声明的 404 与套餐不可用 403；不含限流门等待 |
| `devflow_tick_duration_seconds` | histogram | s | `target` | 每个 target 的 tick 从取得工作锁到结束的耗时 |
| `devflow_notification_delivery_seconds` | histogram | s | `project`、`channel` | 一条通知从保存到第一次交给一个接收会话的时延，即 `notification_recipients.delivered_at` 减 `notifications.created_at`，小于 0 取 0；`project` 是通知所属项目的当前全名，`channel` 取 `subscription`、`poll_after_wake`、`poll`。每个接收者对每条通知至多一个样本，不属于项目的通知不记；由 [notify](design-notify.md) 在写 `delivered_at` 的事务提交之后记录（REQ-observability-011） |
| `devflow_observe_requests_total` | counter | 1 | `project`、`operation`、`status` | 本进程处理的 observe 请求数，按操作名与 HTTP 状态码 |
| `devflow_observe_events_delivered_total` | counter | 1 | `project`、`type` | 本进程通过变更页交付的事件数 |
| `devflow_observe_schema_incompatible_total` | counter | 1 | `project`、`target`、`event_type` | 本进程遇到不支持主版本的次数 |

直方图的固定分桶如下，表中的数值为秒上界，最后隐含 `+Inf`：

| 指标 | 上界 |
|---|---|
| `devflow_operation_duration_seconds` | 0.005、0.01、0.025、0.05、0.1、0.25、0.5、1、2.5、5、10、30 |
| `devflow_events_wait_seconds` | 0.1、0.5、1、2.5、5、10、20、30 |
| `devflow_github_request_duration_seconds` | 0.05、0.1、0.25、0.5、1、2.5、5、10、20 |
| `devflow_tick_duration_seconds` | 0.001、0.005、0.01、0.05、0.1、0.5、1、5 |
| `devflow_notification_delivery_seconds` | 0.1、0.5、1、5、15、30、60、120、300、600、1800、3600、14400 |
| `devflow_check_run_duration_seconds`、`devflow_check_duration_seconds`、`devflow_segment_duration_seconds` | 5、15、30、60、120、300、600、1200、1800、3600、7200 |
| `devflow_check_wait_seconds`、`devflow_land_wait_seconds`、`devflow_failure_wait_seconds` | 1、5、15、30、60、120、300、600、1800 |
| `devflow_breakage_duration_seconds` | 60、300、600、1800、3600、14400、86400 |

`operation` 标签取 operationId。MCP 工具调用重放的 HTTP 请求按对应 operation 计一次，MCP 传输层请求不在 operation 路由，不另计；observe 经 `ManagerService` 直接读取 train，不发起 HTTP operation 重放，因此不重复计量。长轮询 operation 的处理耗时不包含实际等待，等待时长单独记入 `devflow_events_wait_seconds`。订阅 `notify.event` 的 `events/stream` 请求是 MCP 传输层请求，不计量；订阅的守卫 `notify.state` 及其重放不带 `train.` 或 `observe.` 前缀，观察中间件同样不计量。

指标集合使用 gauge、counter 与 histogram。比率限制在 0 到 1；时长、计数与年龄小于 0 时取 0。`devflow_*_30d` 与报告直方图是 30 天窗口快照，不保证单调；`devflow_observe_*` 计数器与进程内直方图（operation、events wait、github request、tick、notification delivery）由本进程维护，重启后归零。报告直方图按窗口内完成事件计算，分桶与上表一致。

OpenTelemetry 映射：gauge 映射为可观察 gauge，counter 映射为可观察 counter；进程内直方图由记录器的 `RecordHistogram` 直接写入带相同桶边界的同步 OTel Histogram 仪器，不在收集回调里重放累计桶。30 天窗口的报告直方图只在 Prometheus 文本输出，不写入 OTel 回调，避免窗口快照被重复累加。仪器作用域名为 `devflow`，属性名与标签名相同。observe 从注册表取 `speed` observability 模块交付的 `MeterProvider`，为 gauge 与 counter 注册收集回调；该能力缺席时跳过 OpenTelemetry 注册，Prometheus 端点仍按本文计算并输出。

Prometheus 文本由同一个收集函数生成，不依赖 OpenTelemetry 导出器。每个指标输出一行 `# HELP` 与一行 `# TYPE`，随后输出样本；直方图输出 `_bucket`（带 `le` 标签，最后一条为 `+Inf`）、`_sum` 与 `_count`；标签值按 Prometheus 文本格式转义；浮点数用最短往返表示，整数不带小数点。target 过滤与 `observe.train` 使用同一校验：不匹配 `allowed-targets` 返回 400，不存在返回 404。单个 target 收集失败时省略该 target 的样本并写日志；target 集合非空且全部收集失败时返回 `external-unavailable` 502；target 集合为空时返回 200 空文本。`train.config` 读取失败时返回 `external-unavailable` 502。

### 日志字段

observe 经 speed log 的 `Named("observe")` 取得 logger，模块名写入 `module` 属性。共享 `internal/metrics` 也经 speed log 的 `Named("metrics")` 取得 logger，模块名写入 `module=metrics`；它不改变日志格式、目的地、级别过滤与脱敏。追踪模块在请求路径上绑定的 `trace_id` 与 `span_id` 原样保留。observe 不改变日志格式、目的地、级别过滤与脱敏；脱敏仍由 speed log 处理，值形态规则含启动时登记的 GitHub token 形态。

领域字段：

| 字段 | 类型 | 含义 |
|---|---|---|
| `operation` | string | `observe.trains`、`observe.train`、`observe.changes`、`observe.report` 或 `observe.metrics` |
| `target` | string | target 分支名 |
| `cursor` | integer | 请求的 cursor |
| `next_cursor` | integer | 应答的 cursor |
| `latest_cursor` | integer | 当前最新事件 cursor |
| `supported_schema` | string | 本服务支持的事件主版本 |
| `event_type` | string | 事件类型 |
| `event_schema` | string | 事件外封装的 schema |
| `segment_id` | integer | 合并段 id |
| `wait_seconds` | number | 请求的长轮询等待秒数 |
| `duration_ms` | integer | 一次读取或一次收集的耗时 |
| `error_type` | string | 失败的类别 |
| `cause` | string | 失败原因文本，不含请求体、查询串或凭据 |

observe 与共享 `internal/metrics` 写出的记录：

| 消息 | 级别 | 字段 | 触发 |
|---|---|---|---|
| `observe.train_read_failed` | error | `operation`、`target`、`cause` | 读取 train operation 失败，或返回统一错误响应 |
| `observe.schema_incompatible` | warn | `target`、`event_type`、`event_schema`、`cursor` | 事件主版本高于本服务支持的主版本 |
| `observe.report_target_failed` | warn | `target`、`cause` | 单个 target 的报告读取失败 |
| `observe.metrics_collect_failed` | warn | `target`、`cause` | 单个 target 的指标收集失败 |
| `OTel histogram instrument creation failed; recording in-process only` | warn | `metric`、`error` | OTel histogram 仪器创建失败；每个指标只写一次，之后回退为进程内记录 |

请求本身的访问日志由 speed http 写出，observe 不重复记录。

### 配置

observe 配置位于顶层 `observe.*`，由 [host](design-host.md) 解析和校验；即使 `observe.enabled` 为 false 也会校验键值和类型。

| 键 | 默认 | 含义 |
|---|---|---|
| `observe.enabled` | `true` | 是否装配 observe 模块并注册四个 JSON GET 路由；缺省启用（省略 `observe` 段或其中 `enabled` 时取 `true`），显式 `false` 关闭时不装配模块、不注册任何 observe 路由或中间件、不装配 metrics 模块或 OTel 回调；有效的 observe 启用要求 train 启用 |
| `observe.page-size` | `200` | 变更页单次返回的最大事件数，取 1 到 1000 |
| `observe.report-window` | `24h` | `observe.report` 省略 `since` 时的默认窗口，取 1h 到 696h |
| `observe.metrics` | `false` | 是否注册 `/api/v1/observe/metrics`、采集指标并注册观察中间件与 OTel 回调；为 true 时要求 observe 有效启用（缺省启用时可直接开启，显式 `observe.enabled=false` 时按 `config-error` 拒绝） |
| `observe.metrics-timeout` | `2s` | 指标收集单次读取 train 的超时，必须大于 0 |

启动时校验：`page-size` 取 1 到 1000，`report-window` 取 1h 到 696h，`metrics-timeout` 大于 0；`observe.metrics=true` 而 `observe.enabled=false` 按 `config-error` 拒绝启动；有效的 `observe.enabled` 为 `true` 而 `train.enabled` 为 `false` 时也按 `config-error` 拒绝启动，提示关闭合并列车时必须同时设置 `observe.enabled: false`，不自动关闭 observe。缺省配置（未写 `train.enabled` 与 `observe.enabled`）装配 observe 模块、四个只读 JSON 路由和观察中间件，但不采集指标或注册 OTel 回调；需要指标时只加 `observe.metrics: true` 即可。显式 `observe.enabled=false` 时 observe 路由不存在，请求返回 404，也不装配 observe、中间件、metrics 模块或 OTel。`observe.enabled=true` 而 `observe.metrics=false` 时只注册四个 JSON 路由，指标端点不注册（请求由 speed http 返回 404），也不采集指标或注册 OTel 回调。Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭，这是测试隔离基线，不是生产缺省；测试覆盖缺省启用、显式关闭和休眠 train schema。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| `train.ManagerService` | 按项目解析 `Service`，直接调用 `train.status`、`train.report`、`train.config` 的只读接口，以及进程内的 `StatusWithCursor` 与 `ReadEvents`：前者与快照同一次读出当前事件位置，后者按目标分支读事件（签名见 [train](design-train.md) 的“进程内的事件读取”） | 直接调用 `Service`，不经过 HTTP 层；事件和事件位置没有对应的对外 operation，也不经过任何应答字段；当前事件位置与 `train.status` 的快照同一次读取；按项目隔离；可并发读取；调用方上下文控制长轮询 |
| train 的读取接口 | 视图、变更、报告与 target 列表的唯一数据来源 | 直接调用 `Service` 的读取方法；不读取 train 的 SQLite 表，不依赖 train 的执行细节 |
| speed `log` | `Named("observe")`、上下文 logger、字段绑定 | 不定义格式与目的地，不绕过脱敏；值形态规则含 GitHub token 形态 |
| speed `observability` 的 `MeterProvider` | OpenTelemetry 指标上报 | 可选；缺席时跳过上报，指标端点仍工作 |
| 共享 `internal/metrics` 记录器与读取器 | 保存接口、长轮询等待、GitHub 请求、tick 与通知交付时延的直方图，并提供 Prometheus/OTel 共享指标目录；不是参考实现 metrics 包的移植 | `observe.enabled && observe.metrics` 时由宿主装配 `metrics.Module()`；经可选 speed `log.Logger` 的 `Named("metrics")` 取得 logger，未提供时回退 `speedlog.Default` 且不写全局 slog；不持久化，重启归零 |
| `internal/clock` | 计算 `age_seconds`、默认报告窗口与指标时间戳 | 测试注入 |

依赖方向满足[架构](../architecture.md)的不变量：observe 依赖 speed 的 http、log 与 observability，依赖 `train.ManagerService` 的只读能力；train 不依赖 observe。共享 `internal/metrics` 由宿主在 observe/metrics 启用时装配并注入；train、notify、共享 GitHub 客户端与 observe 只依赖其记录接口，notify 把它列为可选依赖，取不到时用空实现；observe 直接读取其进程内直方图。observe 自身不读取 train 的 SQLite 表，只在枚举已登记项目与解析项目规范名称时分别经 `external.List` 与 `external.Find` 做只读查询；它不写数据库、不调用 git、不调用 GitHub；读取接口由 train 执行，首次 `train.status` 可能让 train 注册 target 并读取远端 head。observe 直接读取 `Service` 的只读结果，不经过 HTTP operation 路由，因此不会重复计量。

## UML 图

### dashboard 拉取

dashboard 先取视图，再按 cursor 长轮询变更。视图与变更页都经 observe 的端点进入，observe 通过 `train.ManagerService` 解析项目并直接调用 `Service` 的读取方法；`train.status` 直接读数据库快照，不经过 target actor；observe 不接触 GitHub。

```mermaid
sequenceDiagram
    participant D as dashboard
    participant O as observe
    participant M as train.ManagerService
    participant T as train.Service
    participant DB as SQLite

    D->>O: GET /api/v1/observe/trains/main?project=acme/app
    O->>M: Resolve(project)
    M-->>O: Service
    O->>T: StatusWithCursor(target=main)
    T->>DB: 只读事务读快照与 train_targets.last_cursor
    DB-->>T: target head、next_base、segments、事件位置
    T-->>O: 快照与事件位置
    O-->>D: TrainView、ETag、X-Devflow-Observe-Cursor
    loop cursor 长轮询
        D->>O: GET /changes?project=acme/app&cursor=1842&wait=30
        O->>T: ReadEvents(target=main, since=1842, wait=30)
        alt 有新事件
            T-->>O: 事件数组与 next_cursor
            O-->>D: ChangePage、next_cursor
        else 等待超时
            T-->>O: 空事件数组与原 cursor
            O-->>D: 空 ChangePage、原 cursor
        end
    end
```

长轮询在调用方断开时取消：observe 把请求上下文交给 train，train 的等待随之结束，observe 不写错误日志。视图与变更页的读取都不加锁，多个 dashboard 可以并发拉取。

### 事件 schema 版本演进

同一主版本只允许兼容变更；删除、改名、改类型或改语义进入新的主版本。服务只读取自己声明的主版本，遇到更高的主版本时停在兼容边界。

```mermaid
stateDiagram-v2
    state "v1（当前）" as v1
    state "v2" as v2
    [*] --> v1
    v1 --> v1: 追加字段、增加事件类型
    v1 --> v2: 删除、改名、改类型或改语义
    v2 --> [*]
```

`v1` 的自环表示同一主版本内的兼容变更：消费方忽略未知字段，未知事件类型以 `known=false` 原样交付。进入 `v2` 需要同时提供新的读取契约；本服务在 `supported_schema` 为 `devflow.observe.event/v1` 时遇到 `v2` 事件，停止当前页并以 200 交付兼容前缀、`unsupported_event_id` 与最后一个可读事件的 `next_cursor`，不跳过不能解析的事件。

## 核心数据结构

```go
type Cursor int64

type Change struct {
    Cursor    Cursor         `json:"cursor"`
    Schema    string         `json:"schema"`
    Type      string         `json:"type"`
    At        time.Time      `json:"at"`
    Target    string         `json:"target"`
    SegmentID *int64         `json:"segment_id"`
    Known     bool           `json:"known"`
    Payload   map[string]any `json:"payload"`
}

type MetricSample struct {
    Name      string
    Type      string            // gauge、counter 或 histogram
    Labels    map[string]string
    Value     float64
    Histogram *HistogramSample
}

type HistogramSample struct {
    Bounds []float64
    Counts []uint64 // 与 Bounds 等长加一，按上界累计，最后一项为 +Inf
    Sum    float64
    Count  uint64
}
```

数据结构的不变量：

- `Change.Cursor` 在一次变更页内严格递增；`ChangePage.NextCursor` 等于最后一个已交付事件的 cursor，没有事件时等于请求的 cursor。
- `TrainView.Cursor` 等于 train 在进程内给出的该 target 当前事件位置；`TrainView.ObservedAt` 等于 `train.status.observed_at`。两者与快照的其他字段在同一次读取内取得，不跨两次读取拼接。
- `Change.Payload["schema_version"]` 为正整数；原事件缺失该字段时按 1 读取；非正整数按不支持主版本处理。`Change.Schema` 由主版本决定，当前固定为 `devflow.observe.event/v1`。
- `MetricSample.Name` 取自指标定义表，`Labels` 的键取自该表声明的标签集合；标签值不包含合并段 id、提交 SHA 或自由文本，避免无界基数。`target` 标签的数量由 `train.max-targets` 限定。检查或 job 名称不进入 Prometheus 标签，只保留在报告 JSON 与 MCP 结果中。
- `HistogramSample.Bounds` 取指标定义表的固定分桶，`Counts` 按上界累计；`Count` 等于最后一项，也等于 `+Inf` 桶计数。
- `ReportView.Total` 来自完整窗口聚合，列表未截断时才等于 `targets` 对应字段之和；`median_time_to_land_seconds` 由完整窗口 landed 时长计算，不由各 target 的中位数再平均。

### 进程内指标记录器

共享组件位于 `internal/metrics`，不依赖任何业务模块；宿主在 `observe.enabled` 与 `observe.metrics` 同时为 true 时装配 `metrics.Module()`，并把它的记录器和读取器交给 observe、train，train 再传给共享 GitHub 客户端；notify 把 `metrics.Recorder` 列为可选依赖，取法与 train 相同。共享组件经可选 speed `log.Logger` 的 `Named("metrics")` 取得 logger，未提供时回退 `speedlog.Default` 且不写全局 slog。观察中间件、train、notify、github 与 observe 都只依赖这个包，业务模块之间不互相 import。

```go
type Labels map[string]string

type Recorder interface {
    RecordHistogram(name string, labels Labels, seconds float64)
}

type Histogram struct {
    Name   string
    Labels Labels
    Bounds []float64
    Counts []uint64
    Sum    float64
    Count  uint64
}

type Reader interface {
    Histograms() []Histogram
}
```

- `RecordHistogram` 按指标定义表校验指标名、标签键与标签值；未知名称、未知标签或非法值丢弃样本，不 panic，不阻塞调用方。合法样本同时写入进程内累计桶与可用的同步 OTel Histogram 仪器，OTel 不通过收集回调重放桶。
- 记录器按指标名与标签组合保存累计桶计数与和，并发安全；标签组合数由固定枚举、`allowed-targets` 与已登记项目集合限定，`train.max-targets` 限制动态 target 记录总数；检查或 job 名称不进入记录器。
- `Histograms` 返回按指标名与标签排序的副本；进程内直方图随进程生命周期，重启后归零。
- observe 在 serve 装配时向 `api` 端点注册 `StageObserve` 观察中间件。中间件在 `c.Next()` 返回后经 `speedhttp.OperationOf` 读取本次请求实际匹配的 operationId，仅当取得非空 ID 且带 `train.` 或 `observe.` 前缀时记录指标；未匹配路由、普通路由、其他模块 operation 与空 operationId 都不记录，MCP 传输层与静态路由因此不计入。MCP 工具调用重放的 operation 路由按目标 operation 计一次；observe 经 `ManagerService` 直接读取 train，不经过 HTTP operation 路由，因此这些读取不重复计入 operation 指标。中间件在上下文中放入一个可变的 wait 计量器，`observe.changes` 的 handler 向它累加实际等待秒数；中间件从总耗时扣除后记入 operation 耗时，等待时长单独记入 events wait。`project` 标签只在解析到已登记项目后记录其规范名称：带 `project` 查询参数时使用该查询值（即使为空或格式不合法也不回退会话项目），经只读 `external.Find` 大小写不敏感解析；不带查询参数时仅 `train.*` 可经 `session.ProjectFromContext` 取得会话项目并经同样解析，`observe.*` 与全项目指标抓取不记录。未登记、格式不合法或查询失败时跳过直方图与计数器的记录，响应不变；解析成功后按实际 HTTP 状态记录一次，包括绑定失败、不支持的 Accept 与未知 target 等 400、404、5xx 响应。缺少记录器与计数器依赖、跳过路径、未匹配路由或 operation 被过滤时不调用项目解析。变更页的 `devflow_observe_events_delivered_total` 与 `devflow_observe_schema_incompatible_total` 使用 `train.status` 写入调用上下文的规范项目名，无法取得时退回请求项目名。
- 观察面未有效启用或 `observe.metrics` 为 false 时不装配 `metrics.Module()`、不注册中间件，宿主注入空记录器；train 与共享 GitHub 客户端收到 nil 或空实现时跳过记录，notify 取不到记录器时用空实现，照写 `delivered_at`。`observe.metrics` 缺省仍为 `false`，显式关闭 observe 时也走同一路径。

## 核心算法与流程

### 走查

初始状态：target `main` 的最新事件 cursor 为 1842，dashboard 没有本地 cursor。

1. dashboard 调用 `observe.trains`，得到 `main` 的 `cursor=1842`、`open_segments=2`、`phase=running`。
2. dashboard 调用 `observe.train`，得到 `TrainView`，`cursor=1842`，应答头 `ETag: W/"<64 位小写十六进制 SHA-256>"`。dashboard 保存 `cursor` 与各合并段的 `accepted_at`。
3. dashboard 调用 `observe.changes?cursor=1842&wait=30`。observe 经 `Service` 的进程内事件读取，从 1842 之后读取并最多等待 30 秒。此时事件 1843 为 `segment_failed`，1844 为 `segment_voided`，train 立即返回两条事件。observe 输出 `next_cursor=1844`、`has_more=false`，dashboard 更新本地 cursor。
4. dashboard 再次调用 `observe.changes?cursor=1844&wait=30`。30 秒内没有新事件，train 返回空数组；observe 输出 `cursor=1844`、`next_cursor=1844`、`events=[]`。
5. dashboard 根据 1843 的失败证据调用 train 的 `train.retry`。这条写路径不经过 observe。下一次 `observe.train` 读到合并段回到 `checking`，`phase=checking`。

### 视图投影

1. 调用 train 的 `StatusWithCursor`，在同一次读取里取得该 target 的 `train.status` 快照与当前事件位置。失败时按错误表映射，不返回部分视图。
2. 把 train.status 的 target 级字段映射到 `TrainView`：`target`、`next_base`、`resources`、`observed_at` 原样，`cursor` 取上一步的事件位置；`target_head` 映射为 `head`；`broken` 映射为 `breakage`；`paused` 的 `false` 写 `null`，对象原样。
3. 遍历 `segments`，按接收顺序生成 `SegmentView`：`segment_id` 映射为 `id`，`blocked_by` 与 `blocked_detail` 映射为 `blocker.reason` 与 `blocker.detail`，其余字段原样。`age_seconds` 取当前时间与 `accepted_at` 之差，小于零时取 0。
4. 计算每个合并段的 `phase`：
   - `state=accepted` 为 `queued`。
   - `state=checking` 为 `checking`。
   - `state=failed` 为 `failed`。
   - `state=passed` 且 `blocked_by=predecessor_not_landed` 为 `waiting`。
   - `state=passed` 且 `blocked_by=none` 为 `ready`。
   - `state=passed` 且其余阻塞原因为 `blocked`。
5. 把 `resources` 的对象按键展开为 `ResourceView` 数组。键等于 `hosted` 时 `kind=hosted`，否则 `kind=self-hosted`、`pool` 取键名。数组按 `kind`、`pool` 排序。
6. 按 target `phase` 的优先级计算 `TrainView.phase`。
7. 生成弱 `ETag`：复制 `TrainView`，在副本中把每个 `SegmentView` 的 `age_seconds` 置零后做 JSON 编码，取编码结果的 SHA-256，写成 `W/"<64 位小写十六进制串>"`。`If-None-Match` 按弱比较命中时返回 304；客户端用 `accepted_at` 重算 `age_seconds`。

`observe.trains` 对每个 target 执行一次与视图投影第 1 步相同的读取，只取摘要字段；单个 target 失败时写 `observe.train_read_failed` 并继续。target 列表来自 `train.config`，`name` 复制为 `target`，`source` 原样复制。

### cursor 增量与长轮询

1. 解析 `cursor` 前先经 `Service` 的进程内读取取得该 target 当前最新事件位置 `latest`。`cursor` 省略时以 `latest` 为起点，立即返回空事件数组；提供 `cursor` 时继续下一步。
2. 校验 `cursor` 为不小于 0 的整数。`cursor` 大于 `latest` 时返回 `invalid-argument` 400，附 `latest_cursor`。
3. 解析 `wait`。低于 0 或高于 30 时返回 `invalid-argument` 400。
4. 调用 `Service` 的 `ReadEvents`，`Since` 为 `cursor`，`Wait` 为 `wait` 秒，`Limit` 为 `observe.page-size`。请求上下文继承调用方上下文。train 返回 `cursor-expired` 时，observe 原样返回 410，附 `oldest_supported_cursor` 与 `latest_cursor`；train 的 `has_more` 只表示还有未返回的事件，observe 按自己的 `page-size` 截断并设置本页 `has_more`。
5. 对每条事件：
   - 读取 `payload.schema_version`，缺失按 1；不是正整数时与大于 1 同等处理。
   - 主版本大于 1 时停止本页，已映射的兼容前缀事件照常放进 `events` 并以 200 返回；`unsupported_event_id` 为该事件 id，`event_schema` 记为 `devflow.observe.event/v<主版本>`（无法解析时为 `null`），`supported_schema=devflow.observe.event/v1`，`has_more=true`，`next_cursor` 为最后一个兼容事件的 cursor；首个事件即不支持时 `next_cursor` 等于请求的 `cursor`，`events` 为空。调用方据此升级后从同一 cursor 重试。
   - 主版本等于 1 时映射为 `Change`；`type` 不在 v1 事件表内时 `known=false`，`payload` 原样返回。
6. 按 cursor 升序取前 `observe.page-size` 条。还有未返回的事件时 `has_more=true`，`next_cursor` 为最后一条已返回事件的 cursor；不得跳过未返回的事件推进 cursor。
7. 没有事件时返回空数组，`next_cursor` 等于请求的 cursor。

cursor 是事件 id，对调用方不透明；调用方只保存 `next_cursor` 并原样回传。observe 不设独立的事件保留窗口，cursor 的有效范围由 train 的事件保留期决定；该位置之后有事件已被清理时返回 `cursor-expired`，调用方用当前视图的 cursor 重新开始；保留范围内不因为新事件而跳过中间事件。

### 报告聚合

1. 确定 target 集合。请求给出 `target` 时只取该 target，不存在时返回 `not-found`；省略时取 `train.config` 的 `targets`。`train.config` 读取失败时返回 `external-unavailable` 502。
2. 对每个 target 读取 train 内部完整窗口聚合（`train.ReportWithAggregate`，与 `train.report` 同一只读事务、截断前同时产出报告与聚合）。单个失败写入 `errors` 并继续，不计入 `targets` 或 `total`；全部失败返回 `external-unavailable` 502。
3. 对每个成功报告，复制 `landed`、`voided`、`checks`、`rates`、`breakages`、`retries`、`urgent_inserts`、`performance` 与 `has_more`，形成 `TargetReport`；列表照旧按 train 的 limit 截断并保留 `has_more`。
4. 计算 `ReportTotals.landed` 为各 target 完整聚合的 landed 时长数量之和；`check_runs`、`check_passed`、`check_failed`、`retries`、`urgent_inserts` 为对应字段之和。
5. 计算 `voided_by_reason`：合并各 target 完整聚合的按原因作废计数。
6. 计算 `first_pass_numerator` 与 `first_pass_denominator` 为各 target 对应字段之和；分母大于 0 时 `first_pass = numerator / denominator`，否则省略 `first_pass`。
7. 计算 `median_time_to_land_seconds`：汇总各 target 完整聚合的 landed 时长，排序后取中位数；元素个数为偶数时取中间两个的平均值并向下取整。
8. 计算 `open_breakages` 与 `breakage_seconds`：对各 target 完整聚合求和；完整窗口中与窗口相交的断枝里，没有 `closed_at` 的计入开放数，有 `closed_at` 的取 `closed_at - since` 的秒数，小于 0 时取 0。
9. `from` 取各 target 报告 `from` 的最小值；没有 target 时取请求的 `since` 或默认窗口起点。`to` 取各 target 报告 `to` 的最大值。

### 指标计算

1. 解析项目和 target 集合：`project` 显式给出时只采集该项目，省略时通过项目列表枚举全部已登记项目；`target` 显式给出时只采集该项目允许且已登记的 target，省略时采集每个项目的全部 target。对每个 target 在 `observe.metrics-timeout` 内调用 `train.status` 与 `train.report`（省略 `since`，取默认 30 天窗口）。单个 target 失败时记录 `observe.metrics_collect_failed` 并跳过；显式给出单个 project 或 target 时对应错误立即返回；所有 target 都失败时返回 `external-unavailable` (502)；没有 target 时返回 200 空文本。进程内指标记录器直接读取当前快照。
2. 从 `TrainView` 计算 gauge：未落地合并段数、队列深度、阻塞分布、断枝、暂停、最老合并段年龄、可用资源、最近观测时间。
3. 从 `TargetReport` 计算 30 天窗口的 gauge：首轮通过率、合并中位耗时、已落地数、按原因作废数、检查运行数、重试操作数、urgent 插入数。
4. 把 `TargetReport.performance.histograms` 转成 `HistogramSample`，每个样本带 `project`（`owner/repo` 形式的已登记项目规范名称）与 `target` 标签；把进程内指标记录器的 operation、长轮询等待、GitHub 请求、tick 与通知交付时延直方图转成同样的样本，哪些指标是进程内直方图由 `internal/observe/metrics_collect.go` `metricsIsProcessHistogram` 判定，不在其中的进程内样本不输出到 `observe.metrics` 和 OTel。`project` 与 `target` 过滤只作用于带对应标签的样本；没有 `target` 标签的进程内样本按项目过滤后照常输出。
5. 把每个样本写入 `MetricSample`。Prometheus 渲染器按指标名、标签名与标签值排序输出，同一组标签只输出一次。
6. 仅在 `observe.enabled && observe.metrics` 时，OpenTelemetry 收集回调调用同一个收集函数，把 gauge 与 counter 样本交给对应可观察仪器，仪器作用域为 `devflow`，`service.name` 缺省为 `devflow`（可配置）；进程内直方图由共享 `internal/metrics` 的 `RecordHistogram` 在记录时同步写入 OTel Histogram，30 天窗口直方图只在 Prometheus 文本输出，不在回调中重放。回调不等待长轮询，也不持有锁；单个 target 失败只影响该 target 的观测值。
7. `devflow_observe_*` 计数器与进程内直方图由处理请求的代码以原子操作累加；仅在 metrics 启用时启用计数器和观察中间件；进程重启后归零。全部 30 项指标定义位于共享 `internal/metrics` 的统一目录，名称为 `devflow_*` / `devflow_observe_*`，每项都要求 `project` 标签且值为 `owner/repo` 形式的已登记项目规范名称；无法解析为已登记项目的请求不产生保留的进程内直方图与计数器系列。

## 错误与失败语义

| 条件 | 错误 `type` | HTTP | 应答附加字段 | 行为 |
|---|---|---|---|---|
| `project` 缺失、格式不合法或不存在 | `urn:devflow:invalid-argument` 或 `urn:devflow:unknown-project` | 400 / 404 | 无 | JSON 路由必须显式给出 `project=owner/repo`，不使用会话默认项目 |
| `target` 不匹配 `allowed-targets` | `urn:devflow:invalid-argument` | 400 | `target`、`allowed_targets` | 不改变状态 |
| `target` 远端不存在，或报告未收录该 target | `urn:devflow:not-found` | 404 | 无 | 不改变状态 |
| `cursor`、`wait`、`since` 格式或取值不合法 | `urn:devflow:invalid-argument` | 400 | 出错字段与允许范围 | 不改变状态 |
| `cursor` 大于当前最新 cursor | `urn:devflow:invalid-argument` | 400 | `latest_cursor` | 调用方从视图重新取 cursor |
| 该位置之后有事件已被清理 | `urn:devflow:cursor-expired` | 410 | `oldest_supported_cursor`、`latest_cursor` | 调用方重新取视图并从当前 cursor 开始 |
| 请求的 `Accept` 版本不受支持 | `urn:devflow:invalid-argument` | 400（设计保留 406 语义） | `supported_schemas` | 不改变状态。`application/vnd.devflow.observe+json` 只是 `Accept` 协商的媒体类型；成功响应的 `Content-Type` 按通用应答头为 `application/json; charset=utf-8` |
| 事件主版本高于服务支持的主版本 | 无 | 200 | 兼容前缀 `events`、`event_schema`、`supported_schema`、`unsupported_event_id`、`has_more=true`、`next_cursor` | 变更页停在兼容边界并交付兼容前缀；调用方升级后从同一 cursor 重试 |
| train 快照尚未建立或读取依赖不可用 | `urn:devflow:external-unavailable` | 502 | `Retry-After`（适用时） | 服务启动后短暂出现或 train 不可用，调用方重试 |
| train 返回带最终错误码的 `apperr.Error`（400、404、410 等） | 原错误 `type` | 原状态码 | 原字段 | 原样透传，不写 `observe.train_read_failed`，不映射为 502 |
| train 读取失败、传输失败、上下文取消或返回 5xx | `urn:devflow:external-unavailable` | 502 | 无内部错误文本 | 写 `observe.train_read_failed`，调用方重试；`stopping` 保留为 503 |
| 配置值非法（例如 `observe.metrics=true` 但 `observe.enabled=false`，或有效的 observe 启用而 train 被关闭） | `urn:devflow:config-error` | 500 | 无 | 启动前由 host 拒绝启动，写明键与值 |
| 读取时 train 正在停机排空或服务停止 | `urn:devflow:stopping` | 503 | `Retry-After` | 写日志，调用方重试 |
| 报告的全部 target 读取失败 | `urn:devflow:external-unavailable` | 502 | `errors` 列出各 target 的失败 | 写日志；部分失败时仍返回 200 |
| 指标的全部 target 收集失败 | `urn:devflow:external-unavailable` | 502 | 无 | 写日志；部分成功时仍返回 200 文本 |
| 长轮询在 `wait` 内没有事件 | 无 | 200 | 空 `events`、原 `next_cursor` | 正常结果，不是错误 |
| 调用方断开长轮询 | 无 | 无应答 | 无 | 取消读取请求，不写错误日志 |
| `If-None-Match` 命中 | 无 | 304 | 无 | 不返回应答体 |
| 未知事件类型 | 无 | 200 | `known=false`、原 `payload` | 兼容变更，原样交付 |
| `payload.schema_version` 缺失 | 无 | 200 | 按 1 处理 | 兼容旧事件 |
| 单页事件超过 `page-size` | 无 | 200 | `has_more=true`、`next_cursor` | 调用方立即用 `next_cursor` 继续 |

错误码只使用架构已定义的最终 29-code 目录：train 读取依赖不可用映射为 `external-unavailable` 502，该位置之后有事件已被清理时保留 `cursor-expired` 410，等待超时保留 `timeout` 504。所有错误都来自 `internal/apperr.Error`，唯一前缀 `urn:devflow:`，不新增旧类型、旧前缀或兼容别名。observe 的操作的应答列表取自 `apperr.Responses()`，其中通用的 410 一项不限定问题类型；按游标读的操作另有自己的 `cursor-expired` 410（`internal/observe/handlers.go` `observeCursorExpiredFailure`），按 `speedhttp.Failures` 取代通用的那一项，410 仍有声明。observe 的操作不认定调用的会话，不答 `taken-over`。`supported_schemas` 的当前取值为 `["devflow.observe/v1"]`。

## 并发与事务边界

observe 不持有可变共享状态，也不加锁。每个请求独立构造自己的读取请求、缓冲应答与投影结果；`train.ManagerService` 可并发调用，多个 dashboard 与 CLI 可以同时读取。

长轮询占一个处理协程与一次 train 读取，等待上限为 30 秒。调用方断开时，请求上下文取消，train 进程内事件读取的等待随之结束。http listener 的 drain timeout 必须大于 30 秒，否则停机时会截断仍在等待的变更页请求。

指标收集在 OpenTelemetry 回调或 Prometheus 请求中执行，使用 `observe.metrics-timeout` 限时，不等待长轮询。收集失败只影响该次观测值，不阻塞后续请求。

observe 没有写事务。它只通过只读连接经 `external.List` 枚举已登记项目、经 `external.Find` 解析项目规范名称，不读取 train 表、不更新任何表、不创建或删除分支，也不直接触发 GitHub；调用 `train.status` 首次注册 target 时由 train 执行远端读取与记录创建。投影的输入是 train 读取 operation 的一次应答；train 在同一时刻的快照是它的读一致性边界。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 合并列车视图与 target 摘要 | 已实现 | `internal/observe/views.go` `projectTrainView`、`internal/observe/handlers.go` `handleTrain`、`internal/observe/handlers.go` `handleTrains`、`internal/observe/views.go` `fleetEntryFromStatus` |
| cursor 变更流、长轮询、schema 版本与兼容校验 | 已实现 | `internal/observe/changes.go` `handleChanges`、`projectEvents`、`parseSchemaVersion`、`parseCursor`、`parseWait`、`isKnownEventType`；#468 的 #469 至 #471 |
| 报告投影与跨 target 聚合 | 已实现 | `internal/observe/report.go` `handleReport`、`internal/observe/report.go` `projectTargetReport`、`internal/observe/report.go` `computeReportTotals`、`internal/observe/report.go` `reportTargets` |
| 指标目录、OpenTelemetry 上报、计数器与 Prometheus 端点 | 已实现 | `internal/metrics/catalog.go`（`catalogOperationValues` 含 `train.segment`、无 `train.events`，`catalogEventsWaitOperationValues` 仅含 `observe.changes`，`catalogEventTypeValues` 为 19 类并含 `segment_blocked`、`target_capacity_available` 与三种提交窗口事件）、`internal/metrics/recorder.go`、`internal/observe/counters.go`、`internal/observe/otel.go` `registerOTel`、`internal/observe/metrics_collect.go`、`internal/observe/metrics_endpoint.go` `handleMetrics`、`internal/observe/prometheus.go` `renderPrometheus`；#420 + #468 + #722 |
| 观察中间件 | 已实现 | `internal/observe/middleware.go` `newObserveMiddleware`（`c.Next()` 后经 `speedhttp.OperationOf` 取得 operationId；仅记录 `train.*`/`observe.*`，`train.segment` 按普通 operation 耗时计量，只有 `observe.changes` 记 events wait；`project` 标签经 `internal/observe/reader.go` `newProjectResolver` 解析为已登记规范名称）；仅在 observe 与 metrics 同时启用时注册；#468 的 #469 至 #471 + #722 |
| 进程内按目标分支读事件和当前事件位置 | 已实现 | `internal/train/event_read.go` `Service.ReadEvents`、`internal/train/status.go` `Service.StatusWithCursor`、`internal/observe/reader.go` `managerTrainReader`（`ReadEvents`、`StatusWithCursor`）、`internal/observe/changes.go` `handleChanges`/`projectEvents`；测试 `internal/train/read_events_test.go`（`TestReadEventsSixteenEventKindsAndInternalColumns` 等）、`internal/observe/reader_test.go`（`TestManagerTrainReaderResolvesProjectAndClearsRequestProject`、`TestManagerTrainReaderMapsDownstreamErrorsToAppErr`）、`internal/observe/changes_test.go`（`TestObserveChangesLongPollProjectionAndHeaders`、`TestChangesEventTypesAndErrors` 等）、`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`、`internal/testkit/l2/observe/observability_stream_report_test.go`（`TestObservabilityEventsIncrementalPagination`、`TestObservabilityEventsLongPoll`） |
| 通知交付时延指标 `devflow_notification_delivery_seconds` | 已实现 | `internal/notify/delivery.go`、`internal/notify/events.go`、`internal/metrics/catalog.go`、`internal/observe/metrics_collect.go`、`internal/observe/metrics_endpoint.go`、`internal/observe/otel.go` |
| 指标目录含 `devflow_notification_delivery_seconds`、共 30 项 | 已实现 | `internal/metrics/catalog.go`、`internal/metrics/catalog_test.go`、`internal/observe/metrics_collect.go`、`internal/observe/metrics_endpoint_test.go` |
| `segment_blocked` 与 `target_capacity_available` 作为已知类型投影，逐类型核对 `payload` 字段集合的测试 | 已实现 | `internal/observe/changes.go` `projectEvents`/`isKnownEventType`；`internal/observe/changes_payload_test.go` 的 `TestChangesProjectedPayloadFieldsMatchStableTable`、`internal/testkit/l2/observe/observability_changes_events_test.go` 的 `TestObservabilityChangesNewEventTypes` |
| observe OpenAPI fragment | 未实现 | 延后到 phase 4；Task 3 不生成也不合并 observe 路径，未来 fragment 使用 `devflow.observe.*` 且不暴露 MCP 工具 |
| 结构化日志字段与 observe 记录 | 已实现 | `internal/observe/handlers.go` `logObserveReadFailed`、`internal/observe/changes.go` `logSchemaIncompatible`、`internal/observe/metrics_collect.go` `logCollectFailed`、`internal/observe/report.go` `warnTargetFailed` |

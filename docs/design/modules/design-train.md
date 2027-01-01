# train 模块

`train` 位于 `internal/train`，是 devflow 单服务内的合并列车模块，由 `Manager` 与每个已登记项目对应的项目内 `Service` 组成。每个项目的 `Service` 持有该项目的合并段队列，提供查询、提交、失败动作与落地接口，按 target 串行接收合并段并调度检查。服务只有一个进程、一个 SQLite 数据库和一个名为 `devflow` 的 MCP 服务；train 模块缺省由 [host](design-host.md) 装配（加载配置时 `train.enabled` 缺省 `true`），显式配置 `train.enabled: false` 才关闭运行时，启用后所有已登记项目都使用 train，没有按项目单独开关。观察面启用要求合并列车启用，关闭合并列车时必须同时设置 `observe.enabled: false`，否则按配置错误拒绝启动，不自动关闭 observe。它不构建合并段、不做 rebase、不做 cherry-pick（[ADR-rebase-in-session](../../adr/adr-rebase-in-session.md)）；这些工作由会话完成。心智模型是：会话查询下一基点并构建合并段，服务只校验合并段与下一基点的线性关系，然后按接收顺序检查与落地。

阅读顺序：核心概念与职责给出边界；外部接口契约与依赖是调用方与服务之间的约定；状态一览、核心算法与流程是实现的依据；错误与失败语义、并发与事务边界用于最后自检。走查给出一次并发提交与落地的状态变化。

## 核心概念

模块围绕乐观提交组织。会话通过 `train.status` 查询下一基点，在本地把工作分支 rebase 成一个线性合并段，推送到远端，再通过 `train.submit` 提交。服务只做一次线性校验：普通提交的 base 必须等于下一基点，urgent 提交的 base 必须是有效插入点；head 必须是 base 的线性后代。校验通过就接收并更新下一基点；线性语义校验失败（不是线性后代或含 merge commit）返回 409 与下一基点，会话基于新的下一基点重新构建；git 执行失败返回 502 `github-error`，不带扩展字段；校验等待超时返回 502 `submission timed out`，等待限流窗口超时返回 503 `rate-limited`。

接收之后，合并段成为一个独立的检查与落点单位。检查通过的合并段按接收顺序落地；前面的合并段失败或作废时，后面的合并段一并作废，下一基点回退，会话重新提交（[ADR-no-bisection](../../adr/adr-no-bisection.md)）。服务不拆分合并段，也不把多个会话的工作分支组合成新分支。

### devflow 单服务集成

- `train` 通过 speed 的 `Provides` 能力提供 `*ManagerService`（`Start(ctx)`、`Stop(ctx)`、`Resolve(ctx, project)`），`Resolve` 返回该项目对应的 `*Service`。`Manager` 随项目登记变化创建、替换或停止运行时；显式关闭时 `host` 不装配 train 运行时模块，train 路由、MCP 工具、notify 的 train 事件来源和后台工作都不存在；全新或纯基线数据目录的迁移和 schema 指纹也不含 train，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema 并照常执行 pending train 迁移。不引入独立的 `modcontract` 或参考实现 `internal/version`。
- 所有 train HTTP operation 位于 `/api/v1/trains`，挂在 `api` 端点；MCP 服务为 `devflow`（路径 `/mcp`），每个 operation 都按 operationId 导出为工具，在 Claude Code 中以 `mcp__devflow__` 前缀调用。train 不提供事件流接口；事件只写进 train 内部的流水 `train_events`，由 observe 在进程内读取，并作为 [notify](design-notify.md) 的一个事件来源。会话用 `notify.events` 读取通知，从中得知合并段的结果和目标分支的变化，notify 另经 peers（[REF-peers](../../references.md)）和会话的订阅[唤醒](../../glossary.md)会话；train 不声明 MCP 事件类型，服务唯一的 MCP 事件类型是 notify 声明的 `notify.event`（[ADR-mcp-push-events](../../adr/adr-mcp-push-events.md)）。
- 项目范围：每个 train operation 都接受可选查询参数 `project=owner/repo`；省略时使用当前会话的默认项目，HTTP 调用没有会话时必须显式提供。项目无效或无法解析返回 400 `invalid-argument`，项目不存在返回 404 `not-found`。`ManagerService.Resolve`、会话和 `external` 共同完成项目解析；请求在项目解析后只操作该项目的数据；每个项目的 `Service` 在同一个服务进程和同一个 SQLite 数据库中隔离持有该项目的队列、容量与事件状态，项目之间只共享进程、SQLite 连接池与指标记录器，不共享队列、容量或事件。`observe` 等模块直接通过 `ManagerService` 解析项目，不经过 HTTP 重放。
- 配置：`train.enabled` 是唯一的全局开关（缺省 true，显式 false 关闭）；其余 train 设置可按全局 `train.*` 给出，并由 `train.projects.<owner/repo>` 按项目覆盖（匹配忽略大小写）。项目级 `enabled` 不允许，`train.default-target` 不再支持；有效默认 target 始终是该已登记项目的目标分支。GitHub 坐标取自项目登记，API 地址取自 `external.github-api`，凭据通过共享客户端的懒加载 `gh auth token --hostname github.com` 获取；train 配置不包含 `github.*` 或 `observe.*`。train 配置即使显式关闭 train 也会校验，非法键或值在启动前报 `config-error`；有效的 observe 启用而 train 被关闭时也按 `config-error` 拒绝启动。
- 统一错误：train 对外只使用 `internal/apperr.Error`、最终 29-code 目录和唯一的 `urn:devflow:<code>` 前缀；旧的错误码与类型已收敛到最终目录。共享 GitHub 客户端内部的 `github.Error` 在 train 边界映射：`Auth` 映射到 `auth-error`，`RateLimited` 映射到 `rate-limited`（保留 `Retry-After`），`BranchProtected` 映射到 `branch-protected`（状态 409），`NotFound` 映射到 `not-found`，`Conflict` 映射到 `conflict`，其余映射到 `github-error`；`external` 的读取失败映射为 `external-unavailable` 或 `invalid-argument`，不引入旧别名。每个 train operation 的响应声明都包含 `stopping` 503；服务停止打断 `Sync` 时返回 500 `internal`。
- 真实指标由共享 `internal/metrics` 记录，指标名为 `devflow_*`（报告直方图和进程直方图）与 `devflow_observe_*`（observe 计数器），统一带 `project`（`owner/repo`）标签；train 只接收可选的 `metrics.Recorder`，缺省 noop，不移植参考实现自带的 metrics 包。OTel 作用域为 `devflow`，`service.name` 缺省为 `devflow` 且可配置。
- 迁移和运维：train 缺省启用，其迁移和 schema 指纹贡献缺省声明；缺省配置首次启动已有非空基线数据库时，host 先保存一次迁移安全快照，再执行 train 迁移并写入新的 schema 指纹；空数据库首次启动不创建备份，重复启动不再备份。显式 `train.enabled: false` 时，全新或纯基线数据目录不包含 train 迁移和指纹；已记录 train 迁移的数据目录让已发布的 train 迁移作为休眠 schema 留在迁移清单和指纹集内，pending train 迁移照常执行，表和记录保留；没有尚未执行的 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在尚未执行的 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹；重新启用 train 同理，无尚未执行的迁移时不产生多余的备份或指纹变化。详细配置、迁移、备份和 observe 缺省启用约定见 [host](design-host.md#配置) 与 [observe](design-observe.md#配置)。

## 职责

- 提供 `train.status`、`train.segment`、`train.report` 等查询：`train.status` 返回 target head、下一基点、已接收未落地的合并段与资源状态，`train.segment` 按合并段编号返回单个合并段的结果。
- 把事件追加进 `train_events` 流水，在事件行的内部列记下合并段的分支、末端提交、提交它的会话和引起事件的会话，在事务提交后发出事件信号；在进程内向 observe 提供按目标分支读事件和当前事件位置，向 notify 提供事件来源。
- 接收 `train.submit`，校验 target 模式（[ADR-dynamic-targets](../../adr/adr-dynamic-targets.md)）、合并段分支、base 与下一基点的关系、线性历史，记录合并段与提交它的会话并更新下一基点。
- 按接收顺序与资源容量启动检查运行，创建 check request，轮询 GitHub 的检查结果。
- 判定检查结果；失败时暂停该合并段并收集证据，等待调用方选择 retry、accept 或 cancel（[ADR-failure-attribution-in-session](../../adr/adr-failure-attribution-in-session.md)）。
- 执行 retry、accept 或 cancel；作废一个合并段时一并作废后续合并段并回退下一基点，在合并段记录里写下作废的原因、细节与时刻。
- 为每个 target 记着它是否满员，未落地合并段数变化之后与服务启动时按当时生效的容量重新判断，由满员变为不满时追加 `target_capacity_available`。
- 按 target 管理提交窗口，记录申请、持有、排队和结束。
- 按接收顺序落地合并段，快进更新 target，清理 check request 与合并段分支。
- 检测 target 自身的断枝，暂停接收新合并段；断枝修复经 `train.submit` 的 urgent 模式插队并落地。
- 记录外部动作的意图与结果，启动时对账。
- 生成 target 快照与合并列车报告。

### 非职责

- 监听端口、解析 HTTP、挂载路由与中间件，这些由 speed 的 http 模块负责。
- 应答 MCP 协议与生成工具清单，这些由 speed 的 mcp 模块负责。
- 把事件变成通知、决定通知发给谁、唤醒会话，这些由 [notify](design-notify.md) 负责；train 不声明 MCP 事件类型，不知道哪些事件产生通知。
- 建立数据库连接、执行迁移、管理连接池与字段加密，这些由 speed 的 db 模块负责；`train` 只声明自己拥有的迁移。
- 判断一个分支是否已验收，或管理 issue 与 workflow 状态。提交请求只记录 `requested_by` 与不透明的 `tag`。
- 判断失败原因。调用方根据证据选择 retry、accept 或 cancel，模块只收集证据并执行动作。
- 构建合并段、rebase 工作分支、解决冲突。合并段由会话构建并推送，服务只校验。
- 决定业务优先级。合并段按接收顺序处理，先提交先接收。
- 运行检查本身，检查在 GitHub Actions 上执行。
- 实现 GitHub 平台自带的 merge queue。平台队列可用时，本模块不参与。

## 外部接口契约

### HTTP operation

每个 operation 以 `http.NewOperation` 声明，带 `http.ExportTool(http.Tool{Servers: []string{"devflow"}})`，因此同时是 HTTP 端点与 MCP 工具。成功应答都是 JSON。路径前缀为 `/api/v1/trains`。错误统一使用 `internal/apperr.Error`，由唯一响应器写出最终错误 JSON；operation 声明为公开，服务只监听回环地址。每个 operation 都接受可选查询参数 `project=owner/repo`，省略时使用当前会话默认项目，HTTP 无会话时必须显式提供；项目无法解析返回 400 `invalid-argument`，不存在返回 404 `not-found`。

除特别说明外，下表每个 operation 的请求都可带可选 `project` 查询参数，操作只作用于解析出的项目。

| operationId | 方法与路径 | 请求 | 成功应答 |
|---|---|---|---|
| `train.status` | `GET /api/v1/trains/targets/{target}/status` | 路径参数 `target` | `target`、`target_head`、`next_base`、`segments`、`resources`、`broken`、`paused`、`submit_window`、`observed_at`；`segments` 含每个未落地合并段的完整状态 |
| `train.segment` | `GET /api/v1/trains/segments/{id}` | 路径参数 `id` | `segment_id`、`target`、`branch`、`base`、`head`、`tag`、`state`、`accepted_failure`、`failed`，按状态另带 `voided`、`landed_at`、`failure` |
| `train.submit` | `POST /api/v1/trains/submit` | `target`、`branch`、`head`、`base`、`tag`、`requested_by`、可选 `mode`、条件 `reason` | `segment_id`、`state`、`position`、`accepted_at`、`voided_segments` |
| `train.cancel` | `POST /api/v1/trains/segments/{id}/cancel` | 路径参数 `id`；`reason`、`requested_by` | `voided_segments`、`next_base` |
| `train.retry` | `POST /api/v1/trains/segments/{id}/retry` | 路径参数 `id`；`requested_by` | `state` |
| `train.accept` | `POST /api/v1/trains/segments/{id}/accept` | 路径参数 `id`；`reason`、`requested_by` | `state` |
| `train.report` | `GET /api/v1/trains/targets/{target}/report` | 可选 `since` | 结构化报告，JSON |
| `train.sync` | `POST /api/v1/trains/targets/{target}/sync` | 路径参数 `target` | `observed_at` |
| `train.pause` | `POST /api/v1/trains/targets/{target}/pause` | `reason`、`requested_by` | `state`、`since`、`reason` |
| `train.resume` | `POST /api/v1/trains/targets/{target}/resume` | 可选 `reason`、`requested_by` | `state` |
| `train.claim` | `POST /api/v1/trains/targets/{target}/claim` | 路径参数 `target`；`requested_by`、可选 `tag`、`segments` | `window_id`、`state`、`segments`、`position`、`next_base`、`expires_at`、`holder` |
| `train.release` | `POST /api/v1/trains/targets/{target}/release` | 路径参数 `target` | `window_id`、`state`、`end_reason` |
| `train.config` | `GET /api/v1/trains/config` | 无 | 生效配置与来源 |

写 operation 只把请求投递给 actor，在事务提交后返回，不等待检查或落地完成。之后的检查失败、作废、落地被保护规则拒绝、列车空出位置与目标分支的变化由 [notify](design-notify.md) 以通知告知会话；会话要看一个合并段的结果用 `train.segment`，要看当前队列用 `train.status`。

路径参数中的 `target` 用 `~` 代替 `/`，例如 `integ/release-1` 写作 `integ~release-1`；服务解析路径时还原为分支名。请求体与查询参数中的 `target` 使用原名。

路径在 `/api/v1/trains/` 之后的那一段只用固定的词：`submit`、`config`、`segments`、`targets`。按合并段编号的路由在 `/api/v1/trains/segments/{id}` 之下，按 target 的路由在 `/api/v1/trains/targets/{target}/` 之下。同一个位置不会既有固定的词又有参数，所以任何名字的 target 都够得着自己的路由，包括名叫 `segments`、`submit`、`config`、`targets` 的，train 不为 target 的名字另立规则。speed 的 http 模块在同一位置上固定的词优先于参数，而且固定的词下面还有参数子段时不回头匹配参数；上面的路径不需要这种回头匹配。

### 契约文件与 MCP 工具

operation 的 Go 声明是唯一来源。`internal/train/spec.go` 中每个 operation 的 Summary、Description、请求类型、应答类型与 Response 集合生成两份对外契约，生成结果入库并由测试逐字节比对：

- `internal/train/openapi/train.json`：OpenAPI 3.1 fragment，由 `speed/http/openapigen` 从 operation 声明生成，包含路径、参数、请求与应答的 components schema、每个 operation 可能返回的错误状态与共享 `Problem` schema。
- `internal/train/mcp/tools.json`：MCP 工具清单，由 speed 的 `mcp/manifest` 从 `http.Spec` 与 operation 的 `http.ExportTool` 注解构建，列出每个工具的名称、description、annotations、输入 schema 与成功应答媒体类型，工具由单一 MCP 服务 `devflow` 提供（在 Claude Code 中以 `mcp__devflow__` 前缀调用）。测试通过 speed mcp 列出工具并与清单比较。

错误响应由 `internal/apperr` 的唯一响应器写出：`Content-Type: application/problem+json`，固定字段 `type`（唯一前缀 `urn:devflow:<错误码>`）、`title`、`status`、`detail`；错误表列出的附加字段（如 `next_base`、`insert_points`、`allowed_targets`）是该 operation 的扩展属性，在 fragment 中按状态声明。错误码来自最终 29-code 目录，不保留旧错误包、旧前缀或兼容别名。每个 operation 的 Response 集合封闭，只列实际可能出现的成功与错误状态。

所有 train operation 都导出为 MCP 工具，工具名等于 operationId，输入 schema 取自 operation 请求。普通工具的成功结果为 JSON 文本；失败结果为 `isError=true`，文本来源不同：重放到达目标 operation 且应答非 2xx 时，文本是目标 HTTP 应答体原文，train 的错误为统一错误响应；重放分派被拒或 MCP 服务自身的名册读取失败时，文本是 speed mcp 生成的 503 基础错误响应；speed mcp 在重放前拒绝或应答体超过 `mcp.max-result-bytes` 时，文本是纯文本错误，不是统一错误响应。调用不在清单中的未知工具由 MCP SDK 作为 JSON-RPC/HTTP 协议错误拒绝，不产生工具结果。各类失败文本的完整区分见下文“错误与失败语义”的入口错误表。工具注解在 `ExportTool` 中显式声明：

| operation | ReadOnly | Destructive | Idempotent |
|---|---|---|---|
| `train.status`、`train.segment`、`train.report`、`train.config` | true | false | true |
| `train.submit` | false | true | true |
| `train.cancel` | false | true | false |
| `train.retry`、`train.accept` | false | false | false |
| `train.sync`、`train.pause` | false | false | true |
| `train.resume` | false | false | false |
| `train.claim` | false | false | true |
| `train.release` | false | false | false |

工具 description 至少说明 operation 改变的状态、是否触发 GitHub 动作与可能返回的主要错误码。observe 端点只提供 HTTP，不导出 MCP 工具；observe OpenAPI fragment 延后到 phase 4，Task 3 的 `/openapi.json` 不包含 observe 路径，未来 fragment 使用 `devflow.observe.*` 且不暴露 MCP 工具。

### `train.status`

`GET /api/v1/trains/targets/{target}/status`。返回一个 target 的当前快照。请求路径参数 `target`，可带 `project` 查询参数，没有 body。服务启动时为该项目的目标分支（`train.Config.DefaultTarget` 由项目登记的 target branch 得出，不是可配置的 `train.default-target`）建立记录；远端 head 在首次 tick 或请求读取，分支不存在时记录存在但查询返回 `not-found`，不阻塞启动。其他 target 在第一次 `train.status` 或 `train.submit` 时，如果匹配 `allowed-targets` 且远端分支存在，建立记录并读取 target head；不匹配返回 `invalid-argument`，远端不存在返回 `not-found`。已注册 target 数达到 `train.max-targets` 时，新 target 返回 `conflict` 并带 `max_targets`，已有 target 继续使用。

对已登记且有效的 target，`train.status` 不经过 target actor，在一个只读 SQLite 事务里读取 target 行、未落地合并段以及失败证据、保护详情、待完成检查与断枝等运行期数据。事务以 `BEGIN DEFERRED` 开启，不获取写锁，其他连接持有写锁时仍能返回。target 的登记、恢复与有效性校验仍由 `actorFor` 完成；未登记、失效或没有基线的 target 可能因此访问 GitHub。资源仲裁者的容量数据与每个合并段的资源阻塞在事务结束后读取，`train.status` 不会在持有数据库连接时等待仲裁者的锁。

远端 target 分支在运行中消失时，tick 写入 `targets.invalid_at`、作废所有未落地合并段（`reason=target_missing`）、停止调度并经 pending actions 取消关联运行与关闭 check request，追加 `target_missing` 事件（payload 含 `target`、`last_head`、`voided_segments`），释放全部资源预约。失效期间 `status`、`submit` 返回 `not-found`；之后若远端分支重新出现，这些入口先查 `BranchHead`，存在时清除 `invalid_at` 并重新读取 head，恢复参与调度。

应答字段：

| 字段 | 类型 | 含义 |
|---|---|---|
| `target` | string | target 分支名 |
| `target_head` | string | 服务已知的远端 target head |
| `next_base` | string | 最后一个未落地合并段的 head；队列为空时等于 `target_head` |
| `segments` | array | 未落地合并段，按接收顺序。每项含 `segment_id`、`kind`、`branch`、`base`、`head`、`state`、`check_pr`、`tag`、`requested_by`、`accepted_at`、`blocked_by`、`blocked_detail`、`failure`。`failure` 只在 `state=failed` 时给出 |
| `resources` | object | 资源可用量。self-hosted 按 label 给出 `online`、`busy`、`pending`、`available`；hosted 给出 `max_concurrent_jobs`、`in_progress`、`pending`、`available`，未设上限时 `available` 为 `null`。`busy` 与 `in_progress` 包含仓库内全部在跑的检查；`pending` 是本服务已放行但 GitHub 快照尚未反映的预约，`available` 已扣除它 |
| `broken` | null 或 object | `null` 表示正常；对象含 `since`、`failing`、`last_passed` |
| `paused` | false 或 object | `false` 表示未暂停；对象含 `since`、`reason` |
| `submit_window` | null 或 object | 没有未结束的提交窗口时为 `null`；否则含 `holder` 与 `waiting`。`holder` 为持有窗口的会话，含 `tag`、`requested_by`、`segments`（申请的段数）、`submitted`（已接收的段数）、`granted_at` 与 `expires_at`，没有 `held` 窗口时为 `null`；`waiting` 按 `claimed_at`、`id` 升序排列排队的会话，每项含 `tag`、`requested_by` 与 `claimed_at`，没有时为空数组；已结束的窗口不出现 |
| `observed_at` | time | 快照里的 target head 最近一次从 GitHub 记录下来的时间，由周期 tick、sync 与落地更新；提交校验也会读 GitHub，但不更新它。不是本次查询的时间；可能早于本次调用，也可能早于同一应答里合并段的 `accepted_at` |

`blocked_by` 的取值为 `failure_pending`、`branch_protected`、`breakage`、`paused`、`resources`、`predecessor_not_landed`、`waiting_for_check`、`none`。它按这个顺序取第一个成立的阻塞原因；`blocked_detail` 给出具体数值、规则名或关联 id。阻塞原因只在 `train.status` 的段上给出，`train.segment` 不带阻塞原因。

| 取值 | 成立条件 | `blocked_detail` |
|---|---|---|
| `failure_pending` | `state=failed` | `null` |
| `branch_protected` | `state=passed` 且最近一次落地被保护规则拒绝 | 规则名或错误消息 |
| `breakage` | target 断枝且 `state=accepted`、`kind=segment` | 断枝 `since` 与失败检查 |
| `paused` | target 手动暂停且 `state` 为 `accepted`、`checking` 或 `passed` | `since` 与暂停 `reason` |
| `resources` | `state=accepted` 且资源仲裁者未放行 | `pool`、`demand`、`available` 或 `pool_conflict` |
| `predecessor_not_landed` | `state=passed` 且存在更早的未作废未落地合并段 | 前序合并段 id |
| `waiting_for_check` | `state=checking` 且未命中暂停 | 尚未完成的 required check 数或名称 |
| `none` | 其余可立即推进的段 | `null` |

```json
{
  "target": "main",
  "target_head": "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a",
  "next_base": "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0",
  "segments": [
    {
      "segment_id": 41,
      "kind": "segment",
      "branch": "train/main/20261214-093000",
      "base": "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a",
      "head": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
      "state": "passed",
      "check_pr": 101,
      "tag": "issue-61",
      "requested_by": "engineer/session-a",
      "accepted_at": "2026-12-14T09:31:02Z",
      "blocked_by": "none",
      "blocked_detail": null,
      "failure": null
    },
    {
      "segment_id": 42,
      "kind": "segment",
      "branch": "train/main/20261214-093500",
      "base": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
      "head": "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7",
      "state": "failed",
      "check_pr": 102,
      "tag": "issue-66",
      "requested_by": "engineer/session-b",
      "accepted_at": "2026-12-14T09:35:40Z",
      "blocked_by": "failure_pending",
      "blocked_detail": null,
      "failure": {
        "checks": [
          {
            "check": "unit",
            "app_id": 15368,
            "source": "check_run",
            "run_id": 902,
            "job": "unit",
            "tests": ["TestCacheEviction"],
            "conclusion": "failure",
            "state": null,
            "log_url": "https://github.com/example/project/actions/runs/902",
            "target_url": null
          }
        ],
        "diff_files": ["internal/cache/eviction.go"],
        "diff_file_count": 1,
        "attempts": 1
      }
    },
    {
      "segment_id": 43,
      "kind": "segment",
      "branch": "train/main/20261214-093900",
      "base": "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7",
      "head": "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0",
      "state": "checking",
      "check_pr": 103,
      "tag": "issue-70",
      "requested_by": "engineer/session-c",
      "accepted_at": "2026-12-14T09:39:12Z",
      "blocked_by": "waiting_for_check",
      "blocked_detail": "2 required checks pending",
      "failure": null
    }
  ],
  "resources": {
    "self-hosted-linux": { "online": 8, "busy": 2, "pending": 1, "available": 5 },
    "hosted": { "max_concurrent_jobs": 20, "in_progress": 6, "pending": 2, "available": 12 }
  },
  "broken": null,
  "paused": false,
  "submit_window": {
    "holder": {
      "tag": "issue-70",
      "requested_by": "engineer/session-c",
      "segments": 2,
      "submitted": 1,
      "granted_at": "2026-12-14T09:39:00Z",
      "expires_at": "2026-12-14T09:44:00Z"
    },
    "waiting": [
      {
        "tag": "issue-61",
        "requested_by": "engineer/session-a",
        "claimed_at": "2026-12-14T09:40:00Z"
      }
    ]
  },
  "observed_at": "2026-12-14T09:40:05Z"
}
```

`next_base` 是会话构建下一个合并段时使用的 `base`。`segments` 只列未落地的合并段；单个合并段不论是否已落地或已作废，都用 `train.segment` 按编号查询，已结束合并段的汇总与指标用 `train.report`。合并段是 `base..head` 的线性区间，可以包含多个提交和多个工作分支；具体提交不展开，需要时用 `git log base..head` 查看。`resources` 是调度参考，不是提交许可；提交时服务按当时的资源与容量重新判定。`failure` 给出失败证据，调用方据此选择 `train.retry`、`train.accept` 或 `train.cancel`。

快照来自 SQLite，不是实时的 GitHub 查询。GitHub 不可达时仍返回上次轮询的结果。`observed_at` 是快照里的 target head 最近一次从 GitHub 记录下来的时间，由周期 tick、sync 与落地更新，提交校验也会读 GitHub，但不更新它；它不是本次查询的时间，可能早于本次调用，也可能早于同一应答里合并段的 `accepted_at`。查询不锁下一基点，提交时服务会再次校验；下一基点在查询后前进是正常情况，提交返回 409 并给出新的 `next_base`。

同一个应答中的未落地合并段、`next_base`、`broken` 与 `paused` 来自同一个事务快照，`next_base` 与列出的最后一个未落地合并段的 `head` 一致；队列为空时 `next_base` 是 `last_landed_head`，通常等于 `target_head`。一次 `train.status` 可能读到 tick 尚未全部提交时的持久化状态，例如 `observed_at` 已更新时，某个合并段的状态仍反映上一轮 tick；单个应答内部一致。

`train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.pause`、`train.resume`、`train.claim` 与 `train.release` 都在事务提交后才返回；在任一操作返回之后发起的 `train.status` 一定能看到它写入的结果。

### `train.segment`

`GET /api/v1/trains/segments/{id}`。按合并段编号返回一个合并段的结果，不论它是否已经结束。请求路径参数 `id`，可带 `project` 查询参数，省略时用会话的默认项目，没有 body。合并段编号在整个服务里全局递增，查询按项目限定：编号不存在、属于别的项目，或者记录已按 `train.history-retention` 清理，都返回 404 `not-found`；`id` 不是正整数返回 400 `invalid-argument`。查询不经过 target actor，在一个只读 SQLite 事务里读取合并段行与失败证据，不访问 GitHub；target 已失效时，它下面的合并段照常可查。

应答字段：

| 字段 | 类型 | 含义 |
|---|---|---|
| `segment_id` | integer | 合并段编号 |
| `target` | string | target 分支名 |
| `branch` | string | 合并段分支名 |
| `base` | string | 合并段的 base |
| `head` | string | 合并段的末端提交 |
| `tag` | string | 提交时传给 `train.submit` 的 `tag` 原值，没有时为空字符串 |
| `state` | string | `accepted`、`checking`、`passed`、`failed`、`landed` 或 `voided` |
| `accepted_failure` | boolean | 经 `train.accept` 带着失败通过时为 `true` |
| `voided` | object | 只在 `state=voided` 时出现，含 `reason`（取值同 `segment_voided` 的 `reason`）、`reason_detail` 与作废时间 `at`，依次读自 `train_segments` 的 `void_reason`、`void_reason_detail` 与 `voided_at` |
| `landed_at` | time | 只在 `state=landed` 时出现 |
| `failed` | boolean | 这个合并段自己的检查失败现在是否成立 |
| `failure` | object | 只在 `failed` 为 `true` 时出现，结构与 `train.status` 段上的 `failure` 相同，即 `segment_failed` 事件里的失败证据 |

`voided` 的三项只读合并段记录，不读事件。合并段作废时，作废它的事务把原因、细节与时刻写进这三列，取值与同一事务追加的 `segment_voided` 的 `reason`、`reason_detail` 和 `at` 相同；之后没有任何路径改写它们。事件按 `train.event-retention` 清理之后，只要合并段记录还在 `train.history-retention` 之内，`voided` 的三项不变。升级之前已经作废的合并段由迁移回填，见“数据库迁移”；回填不到的，`voided` 只带 `at`，`reason` 与 `reason_detail` 为空字符串。

`failed` 在检查失败、合并段进入 `failed` 时置为 `true`，`train.retry` 与 `train.accept` 之后置为 `false`，作废不改变它。因 `timeout` 作废的合并段，`failed` 为 `true` 表示它自己的检查失败，为 `false` 表示它受前序合并段的失败连累；其他原因作废时，`failed` 表示作废之前它自己的检查失败是否成立。`failure` 只给出最近一次进入 `failed` 时的证据，重试之前留下的失败证据不返回：重试后作废的合并段 `failed` 为 `false`，不带 `failure`。

会话用这个查询判断一个合并段因何作废、读取失败证据，以及取得合并段的分支名。

```json
{
  "segment_id": 42,
  "target": "main",
  "branch": "train/main/20261214-093500",
  "base": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
  "head": "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7",
  "tag": "issue-66",
  "state": "voided",
  "accepted_failure": false,
  "voided": {
    "reason": "timeout",
    "reason_detail": "",
    "at": "2026-12-14T10:12:10Z"
  },
  "failed": true,
  "failure": {
    "checks": [
      {
        "check": "unit",
        "app_id": 15368,
        "source": "check_run",
        "run_id": 902,
        "job": "unit",
        "tests": ["TestCacheEviction"],
        "conclusion": "failure",
        "state": null,
        "log_url": "https://github.com/example/project/actions/runs/902",
        "target_url": null
      }
    ],
    "diff_files": ["internal/cache/eviction.go"],
    "diff_file_count": 1,
    "attempts": 1
  }
}
```

### `train.submit`

请求体：

| 字段 | 类型 | 必填 | 含义 |
|---|---|---|---|
| `target` | string | 是 | target 分支名，匹配 `allowed-targets` 中的一个模式 |
| `branch` | string | 是 | 远端合并段分支名，必须以 `train/<target>/` 开头，不能是 target 本身 |
| `head` | string | 是 | 合并段头的提交 SHA |
| `base` | string | 是 | 普通模式下必须等于下一基点；urgent 模式下是插入点，target head 或任一未落地合并段的 head |
| `tag` | string | 否 | 不透明关联标识，服务只存储、回带，不解释 |
| `requested_by` | string | 是 | 提交方自报的标识文本，写入记录与事件，不用来认定提交的会话 |
| `mode` | string | 否 | `normal`（默认）或 `urgent` |
| `reason` | string | 条件 | `mode=urgent` 时必填，写入事件与审计 |

请求示例：

```json
{
  "target": "main",
  "branch": "train/main/20261214-093900",
  "head": "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0",
  "base": "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7",
  "tag": "issue-70",
  "requested_by": "engineer/session-c"
}
```

普通模式下 `base` 来自 `train.status` 返回的 `next_base`；urgent 模式下 `base` 是插入点。`head` 是会话构建出的合并段头。

服务在校验之前经 [session](design-session.md) 从请求上下文取得调用的会话：operation 在送交 actor 之前调用 `session.Service.Require`，得到调用者时取它的 `Session.ID`；返回 `no-session-key`、`not-registered` 或 `taken-over` 时编号为空，提交照常校验和接收，train 不因会话拒绝调用。这个编号既记作提交这个合并段的会话（`train_segments.session_id`），也用来判断提交窗口的持有者；编号为空的提交按不是窗口持有者对待。这个记录不出现在任何应答里；这个合并段的事件写入时把它记进事件行的内部列 `segment_session_id`（见“事件”一节），经事件来源交给 notify，用来选定合并段通知的接收者（[notify](design-notify.md)）；`requested_by` 不参与这个选择。幂等命中时保留原记录的会话，不改写。

校验顺序：

1. `target` 匹配 `allowed-targets`，否则 `invalid-argument`；target 不以 `train/` 开头，否则 `invalid-argument`，不登记这个 target；target 分支在远端存在，否则 `not-found`。
2. `branch` 在远端存在，且当前 head 等于请求的 `head`。分支不存在为 `not-found`；head 不同为 `conflict`，应答带 `actual_head`。
3. `branch` 以 `train/<target>/` 开头且不等于 target，否则 `invalid-argument`。分支不存在、head 不同、target 不存在与分支前缀不符合拒绝时，只要有未落地合并段正在使用该分支，应答都带 `branch_in_flight`。
4. 幂等短路：同一 `target`、`branch` 与 `head` 的未落地合并段已存在时，若请求 `mode` 与该段 `kind` 一致，返回该段的 `segment_id`、原 `state`、`position`、`accepted_at` 与空 `voided_segments`，不再执行后面的校验，也不重复取消后续合并段。
5. 普通模式：这个 target 有 `held` 提交窗口且持有者不是调用的会话时返回 409 `conflict`，标题 `submit window is held`，`detail` 为 `another session holds the submit window for this target; claim the window and submit when it is granted`，带 `window_holder`（持有者的 `tag`、`requested_by` 与 `expires_at`）和 `next_base`；调用者自己的窗口在排队时同样返回这个应答，认不出调用者的提交按不是持有者对待。持有者按 session 的接手关系认定，先用 `CurrentOf` 把窗口行的 `session_id` 换成当前接手它的会话再比较。urgent 模式不做这项检查。这一步拒绝之后不执行后面的校验，也不读 git。
6. 同一 `branch` 存在未落地合并段时返回 `conflict`，应答带 `branch_in_flight`：同一 `target` 且 head 相同而 `mode` 与已有段 `kind` 不同（detail 为 `branch already has an open segment with a different mode`），以及 head 不同（不分 `target`）的都在这一步；调用方先用 `train.cancel` 取消旧合并段。
7. 普通模式：`base` 等于下一基点，否则 `conflict`，带 `next_base` 与 `current_target_head`；target 处于断枝或暂停时返回 `invalid-state`；未落地合并段数达到 `train-capacity` 时返回 `conflict`，带 `capacity`，列车空出位置时服务追加 `target_capacity_available`。
8. urgent 模式：`reason` 非空，否则 `invalid-argument`；target 暂停时返回 `invalid-state`，断枝不阻止 urgent；`base` 是有效插入点，即 target head 或某个未落地合并段的 head，否则 `conflict`，应答带 `next_base` 与 `insert_points`；计算插入点之后将被作废的段集合后，若 `未落地段数 - 被作废段数 + 1 > train-capacity`，返回 `conflict`，带 `capacity`；插入点之后含有落地结果未定（存在 pending `land` 意图，推送正在进行或已经发出而结果未知）的合并段时返回 `invalid-state`，应答带 `landing_segment_id`，提交没有接收。以该合并段的 head 为插入点不受影响。
9. `head` 是 `base` 的线性后代：`base` 可达 `head`，且 `base..head` 中没有 merge commit。不是线性后代返回 `conflict`，标题 `head is not a linear descendant of base`；含 merge commit 返回 `conflict`，标题 `history contains a merge commit`；urgent 模式在这两种 `conflict` 中附 `next_base` 与 `insert_points`。git 执行失败返回 502 `github-error`，标题 `linear validation failed`，`detail` 为 `could not validate linear history`，不带扩展字段，urgent 模式也不带；服务写一条 WARN，带 git 的错误文本，应答里不带。git 执行失败包括启动失败、fetch 失败、`merge-base` 退出码不是 0 或 1、`rev-list` 出错、fetch 成功后本地仍缺少 `base` 或 `head`、没有配置仓库路径。只有不是线性后代与含 merge commit 返回 409。

提交从进入 `train.submit` 到应答的总时限为 60 秒，覆盖 target 登记、读取 GitHub、等待 fetch 锁、执行 git 与在 actor 队列里等待，使用真实时间。写事务还没有开始时，时限到期没有接收合并段：

- 正在等待 GitHub 限流窗口时返回 503 `rate-limited`，`Retry-After` 为到窗口打开的剩余秒数，向上取整，不写日志。
- 其他情况返回 502 `github-error`，标题 `submission timed out`，`detail` 见下，每次提交写一条 ERROR 日志。

到期时已经得到的确定结果照常返回，例如 404、409 与凭据错误。在 actor 队列里等待时到期，接收任务从队列移除，不会执行。写事务已经开始时，服务等它结束并返回真实结果，总耗时可以超过 60 秒；事务因上下文结束而回滚时返回 502。调用方自己的截止时间与取消不属于这一时限，应答与日志沿用原有规则；等待限流窗口时调用方自己的截止时间仍返回 `github-error` 超时，不返回 503。登记锁的持有者在等待限流、本提交在等待这把锁时，也返回 502。

502 超时应答：

```json
{
  "type": "urn:devflow:github-error",
  "title": "submission timed out",
  "status": 502,
  "detail": "the submission did not finish within 60 seconds; the segment was not accepted. Repeat the same request."
}
```

服务只在合并段落地时删除提交登记的 `train/<target>/` 分支。提交被拒绝时，分支没有登记，由调用方删除；例外是应答带 `branch_in_flight` 的请求，此时有未落地合并段正在使用该分支，不能删除。取消或作废的合并段，分支由调用方删除。

服务行为：

普通模式：

1. 写入 `train_segments` 行，`kind=segment`，状态 `accepted`，`accepted_at` 取当前时间，`session_id` 取提交的会话。
2. 更新 `targets.next_base` 为 `head`。
3. 追加 `segment_accepted` 事件，payload 带 `segment_id`、`kind`、`branch`、`base`、`head`、`tag`、`requested_by`。
4. 调用者持有这个 target 的提交窗口时，窗口的 `submitted` 加 1，`segment_id` 记下这次接收的合并段；`submitted` 达到申请的 `segments` 时，按“结束和交接”以 `submitted` 结束窗口并交给下一个排队的会话，事件顺序为 `segment_accepted`、`submit_window_ended`、`submit_window_granted`；没达到的窗口照旧持有，到期时刻不变，不追加窗口事件。调用者没有持有窗口时不做这一步。
5. 在同一个事务里按“事件”一节重新判断这个 target 是否满员，写回 `train_targets.at_capacity`。
6. 事务提交之后，在该 target 的 actor 上排一次资源调度，规则与“一个 tick”的第 9 步相同，不读 GitHub，operation 不等它。没有启动的合并段由下一次 tick 调度。这次调度只使用已记录的 target 状态与容量快照，不执行“一个 tick”的第 1、2、8 步；外部改动、分支变化或断枝在 tick 观察到之前，合并段可能先启动一次检查。

urgent 模式不看提交窗口：别人持有时照常接收，持有者的 urgent 提交不计数，也不结束窗口，窗口的 `submitted`、`segment_id` 与到期时刻都不变。

1. 找到插入点之后的所有未落地合并段，经 `github.CancelRun` 停止它们的检查运行，经 `github.CloseCheckRequest` 关闭它们的 check request，把它们标记为作废，并为每一段追加 `segment_voided` 事件，`reason=urgent_insert`。
2. 写入 `train_segments` 行，`kind=urgent`，状态 `accepted`，`accepted_at` 取当前时间，`session_id` 取提交的会话。
3. 更新 `targets.next_base` 为 `head`，因为插入点之后的合并段都已取消，urgent 合并段成为最后一个未落地合并段。
4. 追加 `segment_accepted` 事件，payload 带 `segment_id`、`kind=urgent`、`branch`、`base`、`head`、`tag`、`requested_by`、`reason`、`voided_segments`。
5. 在同一个事务里按“事件”一节，以这个事务的净变化重新判断这个 target 是否满员，写回 `train_targets.at_capacity`，由满员变为不满时追加 `target_capacity_available`。
6. 事务提交之后，在该 target 的 actor 上排一次资源调度，规则与“一个 tick”的第 9 步相同，不读 GitHub，operation 不等它。urgent 合并段可以立即进入检查，落地仍按 `segment_id` 顺序等待前面的合并段；没有启动的合并段由下一次 tick 调度。这次调度同样只使用已记录的 target 状态与容量快照，不执行“一个 tick”的第 1、2、8 步；外部改动或分支变化在 tick 观察到之前，urgent 合并段可能先启动一次检查。

成功应答：

| 字段 | 含义 |
|---|---|
| `segment_id` | 合并段 id，也是接收顺序 |
| `state` | `accepted`；幂等命中时为原记录的状态 |
| `position` | 在未落地合并段中的位置，从 1 开始 |
| `accepted_at` | 合并段的接收时间，UTC；幂等命中时为原记录的时间 |
| `voided_segments` | urgent 插入时一并作废的合并段 id；普通模式为空数组 |

普通成功示例：

```json
{
  "segment_id": 43,
  "state": "accepted",
  "position": 3,
  "accepted_at": "2026-12-14T09:39:12Z",
  "voided_segments": []
}
```

urgent 请求示例：

```json
{
  "target": "main",
  "branch": "train/main/20261214-100000",
  "head": "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0",
  "base": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
  "tag": "hotfix-123",
  "requested_by": "engineer/session-a",
  "mode": "urgent",
  "reason": "security fix must land before queued work"
}
```

urgent 成功示例：

```json
{
  "segment_id": 44,
  "state": "accepted",
  "position": 2,
  "accepted_at": "2026-12-14T10:00:08Z",
  "voided_segments": [42, 43]
}
```

示例中插入点是 41 的 head。42 与 43 一并作废，44 插在 41 后面，落地顺序为 41、44。

下一基点在查询后前进时返回 409：

```json
{
  "type": "urn:devflow:conflict",
  "title": "base is stale",
  "status": 409,
  "detail": "base must equal next_base",
  "next_base": "d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3",
  "current_target_head": "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a"
}
```

会话拿新的 `next_base` 重新构建合并段，推送后再次提交。

urgent 的 `base` 不是有效插入点时返回 409：

```json
{
  "type": "urn:devflow:conflict",
  "title": "base is not an insert point",
  "status": 409,
  "detail": "urgent base must be the target head or the head of an open segment",
  "next_base": "d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3",
  "insert_points": [
    "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a",
    "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
    "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7"
  ]
}
```

`insert_points` 是 target head 与所有未落地合并段 head 的列表，会话据此选择插入点。

幂等：同一 `branch` 与 `head` 的未落地合并段已存在时返回原记录，urgent 模式不重复取消后续合并段。同一 `branch` 的 head 已变化时按规则 4 返回 409，不做替换。

### `train.cancel`

取消一个未落地的合并段，用于会话撤回提交。请求只有路径参数 `segment_id`，body 含 `reason` 与必填的 `requested_by`。

```http
POST /api/v1/trains/segments/42/cancel
Content-Type: application/json
```

```json
{
  "reason": "target moved; rebuilding against new next_base",
  "requested_by": "engineer/session-b"
}
```

服务行为：

1. 校验合并段存在且未落地。已落地或已作废返回 `invalid-state`，合并段不存在返回 `not-found`。该段的落地结果未定（第一个未落地段为 `passed` 且存在 pending `land` 意图，推送正在进行或已经发出而结果未知）时返回 `invalid-state`，应答带 `landing_segment_id`，取消没有执行；取消它后面的合并段照常执行，下一基点回退到该段 head。
2. 经 `github.CancelRun` 停止该合并段与所有后续合并段的检查运行，经 `github.CloseCheckRequest` 关闭它们的 check request。
3. 把这些合并段的 state 改为 `voided`，写入 `ended` 与 `void_reason`、`void_reason_detail`、`voided_at`，并为每一段追加 `segment_voided` 事件；取消目标所在的段 `reason=cancelled`，后续合并段 `reason=superseded`。请求里的 `reason` 写入 `segments.why`，`segment_voided` payload 的 `reason_detail` 与 `void_reason_detail` 取该文本。同一个事务按“事件”一节重新判断 target 是否满员。作废合并段时在同一个事务里把它的 pending `land` 意图记为 `failed`、`error_kind=segment-ended`。
4. 下一基点回退到前一个未落地合并段的 head；前面没有未落地合并段时回退到 target head。
5. 不删除这些合并段的分支。服务只在合并段落地后删除提交时登记的 `train/<target>/` 分支；取消或作废的合并段，分支由调用方删除。提交被拒绝时分支没有登记，由调用方删除，例外是应答带 `branch_in_flight` 的请求，此时分支仍被未落地合并段使用，不能删除。

成功应答：

| 字段 | 含义 |
|---|---|
| `voided_segments` | 一并作废的合并段 id，按接收顺序 |
| `next_base` | 回退后的下一基点 |

```json
{
  "voided_segments": [42, 43],
  "next_base": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78"
}
```

`voided_segments` 包含该合并段与所有后续合并段。后续合并段的 base 链在取消后失效，不能继续保留。

错误示例：

```json
{
  "type": "urn:devflow:invalid-state",
  "title": "landing result is unknown",
  "status": 409,
  "detail": "the landing of segment 41 may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds.",
  "landing_segment_id": 41
}
```

```json
{
  "type": "urn:devflow:invalid-state",
  "title": "segment already landed",
  "status": 409,
  "detail": "a landed segment cannot be cancelled"
}
```

```json
{
  "type": "urn:devflow:not-found",
  "title": "segment not found",
  "status": 404
}
```

### `train.retry`

重跑一个失败合并段的检查。请求只有路径参数 `segment_id` 与必填的 `requested_by`。服务只接受 `state=failed` 的合并段，否则 `invalid-state`；target 处于暂停，或 target 断枝且该段是普通段时，也返回 `invalid-state`。urgent 合并段不受断枝限制。

服务在一个事务里完成接受边界：找出所有包含失败 required check 的 workflow run；若没有关联 workflow run（失败只来自 commit status），返回 `invalid-state`，合并段保持 `failed`，调用方只能 accept 或 cancel。否则把合并段改为 `checking`，清除它的失败标记，追加一条 `segment_retry_requested` 事件（payload 含 `segment_id`、`requested_by` 与本次重跑的 `run_ids`），并为每个 run 写入一条 `actions.kind=rerun_failed_jobs` 的 pending 意图，记录重跑前的 `run_attempt`。事务提交后返回 `state=checking`；各 run 的 `RerunFailedJobs` 由动作执行器逐个调用，作为独立 actions 记录对账。部分 run 调用失败时动作保持 pending，由下一 tick 按 `WorkflowRun(runID)` 的 attempt 与 `MayHaveSucceeded` 对账后补发，不重复调用已生效的 run，也不产生第二条 `segment_retry_requested`。同 run 内其他失败 job 随 GitHub 的 run 粒度一并重跑，但不进入失败证据。重跑启动后追加 `run_started` 事件，`trigger=retry`。重跑后再次失败时，合并段回到 `failed`，失败证据更新。重跑通过后，合并段照常进入 `passed` 并按顺序落地，不需要再调用 `train.accept`。返回 `state`。

```json
{
  "requested_by": "engineer/session-b"
}
```

```json
{
  "state": "checking"
}
```

### `train.accept`

接受一个失败合并段的失败，不重跑。请求只有路径参数 `segment_id`，body 含 `reason` 与必填的 `requested_by`。服务只接受 `state=failed` 的合并段，否则 `invalid-state`。

服务把合并段改为 `passed`，记录接受的失败与 `reason`，清除它的失败标记，追加 `segment_passed` 事件，payload 带 `accepted_failure=true` 与 `reason`，之后按正常顺序等待落地。返回 `state`。

```json
{
  "reason": "known flaky test, tracked in issue 52",
  "requested_by": "engineer/session-b"
}
```

```json
{
  "state": "passed"
}
```

`accept` 是调用方对失败的显式接受。`train.accept` 只用于调用方决定带着这次失败落地、不要求一次通过的运行，例如已登记的间歇性失败。服务不判断测试是否间歇，也不要求 issue 号；调用方把理由写进 `reason`，由 workflow 自己维护关联记录。

`train.cancel` 也可以用于失败合并段：作废该段与所有后续合并段，返回 `voided_segments` 与 `next_base`。

### `train.report`

`GET /api/v1/trains/targets/{target}/report?since=<时间>&limit=<条数>`。`since` 为 RFC3339 时间；省略时取当前时间减 30 天；早于 30 天前或晚于当前时间返回 `invalid-argument`。`limit` 默认 200、最大 1000，限制 `landed`、`voided`、`breakages` 每个列表返回的最近条目数；应答的 `has_more` 对象分别标记各列表是否被截断，聚合指标仍按完整窗口计算。返回已结束合并段的历史与指标，应答是 JSON，不提供 Markdown 渲染。

字段包括 `target`、`from`、`to`、`landed`、`voided`、`checks`、`rates`、`breakages`、`retries`、`urgent_inserts`、`performance` 与 `has_more`。`landed` 每项含 `segment_id`、`tag`、`base`、`head`、`landed_at`、`duration_seconds`、`check_pr`，`base..head` 是落地提交范围；`check_pr` 是该合并段的检查请求号，必有，合并段从没开出检查请求时为 `null`，落地后检查请求已关闭，号码仍保留，与 `train.status` 的 `segments[].check_pr` 同名同义；`voided` 每项含 `segment_id`、`tag`、`reason`（枚举）、`reason_detail`（自由文本）、`voided_at`；`breakages` 每项含 `since`、`failing`，已关闭时含 `closed_at`。`tag` 取提交时传给 `train.submit` 的 `tag` 原值，不截断也不转换，长度不设上限，很长的 `tag` 会让应答变大；MCP 调用超过 `mcp.max-result-bytes` 时，用 `limit` 或 `since` 缩小范围。提交时未提供 `tag`，或已作废的合并段记录已按 `train.history-retention` 清理时，`tag` 为空字符串，字段不省略，也不返回 `null`；记录已清理只在保留期边界上出现：`train.history-retention` 最短 30 天，与报告窗口相同。已作废的合并段记录缺失时，该作废条目仍照常返回。

统计口径：`checks.runs` 是窗口内结束的工作流运行数，计入所属合并段判定之后才结束的运行，也计入判定前在检查中结束的运行；服务自己停掉的运行不计入 `checks` 的任何字段与 `devflow_check_run_duration_seconds`，判断条件是 `actions` 里有该 run id 的 `cancel_run` 动作，不论动作状态，且运行的 `conclusion` 为 `cancelled`。run 开始满 24 小时仍未结束的，服务不再跟踪，其 `ended` 保持为空，不计入 `checks`。`checks.passed` 与 `checks.failed` 按运行的判定结果计数，`cancelled` 按失败归类，但服务自己停掉的运行已排除；`checks.median_run_seconds` 是这些运行 `ended_at - started_at` 的中位数。`performance.jobs` 在每个检查完成时计数，因此仍在运行的工作流里已完成的检查只出现在后者。`landed[].duration_seconds = landed_at - accepted_at`，向下取整到秒。`rates.first_pass = first_pass_numerator / first_pass_denominator`，其中分母是窗口内已落地的合并段数，分子是其中第一次检查运行即通过、未发生 retry 或 accept 的合并段数；没有已落地段时两个字段为 0，`first_pass` 省略。`rates.median_time_to_land_seconds` 是已落地 `duration_seconds` 的中位数，偶数取中间两值平均并向下取整。`retries` 是窗口内 `train.retry` 操作接受的次数，按 `segment_retry_requested` 事件计数；一次操作重跑多个 run 仍计一次。`urgent_inserts` 是窗口内 `kind=urgent` 合并段的接收数，按 `segment_accepted` 事件计数。计数与直方图按事件发生时间或检查完成时间落在 `[from, to]` 统计。

`performance` 供优化 CI 使用，包含 `histograms` 与 `jobs`：

- `histograms` 是数组，每项含 `name`、`labels`、`bounds`、`counts`、`sum_seconds`、`count`、`p50_seconds`、`p90_seconds`、`p99_seconds`。`name` 取固定集合 `devflow_check_run_duration_seconds`、`devflow_check_duration_seconds`、`devflow_check_wait_seconds`、`devflow_land_wait_seconds`、`devflow_failure_wait_seconds`、`devflow_segment_duration_seconds`、`devflow_breakage_duration_seconds`；`labels` 与该指标在 observe 表中的除 `target` 外标签完全一致（`result` 取 `passed`、`failed`、`other`，`kind` 取 `segment`、`urgent`，`action` 取 `retry`、`accept`、`cancel`、`timeout`、`superseded`、`urgent_insert`、`target_changed`、`branch_changed`、`target_missing`，`outcome` 取 `landed`、`voided`）；`bounds` 是秒上界，与 observe 模块的固定分桶相同；`counts` 长度比 `bounds` 多一，逐项累计，最后一项为 `+Inf`。
- `jobs` 是按 required check 名称分组的数组，每项含 `name`、`runs`、`passed`、`failed`、`median_seconds`、`p90_seconds`，按 `median_seconds` 降序、`name` 升序排列，供定位慢检查。耗时取 required check-run 的 `StartedAt` 与 `CompletedAt`；Actions 中 job 与同名 check-run 一一对应，非 Actions 检查也按 check-run 计入，不另分 job。检查名称只出现在报告 JSON 与 MCP 结果中，不作为 Prometheus 标签。

`train.report` 导出为 MCP 工具，`performance` 与 `jobs` 随该工具返回，不新增 operation；列表截断通过 `limit` 与 `has_more` 控制，客户端缩小 `since` 窗口读取更旧条目。会话通过 MCP 调用 `train.report` 读取这些 CI 优化明细。

```json
{
  "target": "main",
  "from": "2026-12-14T00:00:00Z",
  "to": "2026-12-14T12:00:00Z",
  "landed": [
    {
      "segment_id": 41,
      "tag": "issue-61",
      "base": "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a",
      "head": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
      "landed_at": "2026-12-14T09:40:02Z",
      "duration_seconds": 540,
      "check_pr": 118
    }
  ],
  "voided": [
    {
      "segment_id": 42,
      "tag": "issue-66",
      "reason": "cancelled",
      "reason_detail": "cancelled by caller",
      "voided_at": "2026-12-14T09:45:00Z"
    }
  ],
  "checks": { "runs": 8, "passed": 6, "failed": 2, "median_run_seconds": 420 },
  "rates": {
    "first_pass": 0.75,
    "first_pass_numerator": 3,
    "first_pass_denominator": 4,
    "median_time_to_land_seconds": 900
  },
  "breakages": [],
  "retries": 2,
  "urgent_inserts": 1,
  "has_more": { "landed": false, "voided": false, "breakages": false },
  "performance": {
    "histograms": [
      {
        "name": "devflow_check_run_duration_seconds",
        "labels": { "result": "passed" },
        "bounds": [5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200],
        "counts": [0, 0, 0, 1, 2, 4, 5, 6, 6, 6, 6, 6],
        "sum_seconds": 1680,
        "count": 6,
        "p50_seconds": 180,
        "p90_seconds": 420,
        "p99_seconds": 540
      }
    ],
    "jobs": [
      { "name": "unit", "runs": 8, "passed": 6, "failed": 2, "median_seconds": 300, "p90_seconds": 420 }
    ]
  }
}
```

### `train.sync`

`POST /api/v1/trains/targets/{target}/sync`。手动触发一次对账，重新读取 GitHub 的检查与分支状态并推进一次 tick。它是写 operation 的例外：已有 tick 在执行时先等它结束，再跑完整的一轮，等待与执行都计入 30 秒。超时或调用方断开时立即应答，超时返回 `timeout` 504；504 只表示没有等到结果，已经开始的 tick 继续执行，可能已经写入部分结果，到期时仍在等锁或登记的这一轮不再执行，调用方用 `train.status` 确认。成功完成后返回新的 `observed_at`。

```json
{ "observed_at": "2026-12-14T09:46:00Z" }
```

正常运行时不需要调用。用于调试、怀疑轮询卡住，或修好落地权限后立即重试。重复调用没有额外效果。

### `train.pause`

`POST /api/v1/trains/targets/{target}/pause`，body 含 `reason` 与必填的 `requested_by`。停止接收任何新合并段（含 urgent）、启动新检查与落地已通过合并段；已在检查的合并段继续完成并记录结果，结果等待恢复后处理。首次暂停追加 `target_paused` 事件；target 已暂停时是幂等空操作，返回现有 `state`、`since` 与 `reason`，不追加事件。应答在存在落地结果未定的合并段（推送正在进行或已经发出而结果未知）时带可选字段 `landing_segment_id`，表示暂停之前发出的推送可能已经生效；每次调用都按当前状态重新计算，包括重复暂停，字段消失表示已有结果；该合并段可能在 `target_paused` 之后记为 `landed`。

```json
{ "state": "paused", "since": "2026-12-14T09:50:00Z", "reason": "GitHub incident" }
```

断枝是服务自动进入的暂停，有独立的 `broken` 状态与恢复条件；`train.pause` 是手动暂停，用 `train.resume` 解除。

### `train.resume`

`POST /api/v1/trains/targets/{target}/resume`，可选 `reason` 与必填的 `requested_by`。解除手动暂停，恢复接收、调度与落地；target 未暂停时返回 `invalid-state`。追加 `target_resumed` 事件。应答 `state` 取 `running` 或 `broken`：恢复后 target 仍处于断枝时返回 `broken`。

```json
{ "state": "running" }
```

`resume` 不解除断枝。断枝要等 target head 从 `broken_head` 前进且新 head 的 required checks 全部完成并通过才清除；断枝仍在时 `state` 为 `broken`。

### `train.claim`

`POST /api/v1/trains/targets/{target}/claim`。为一个 target 申请[提交窗口](../../glossary.md)。调用方必须是能认出的会话，认不出时拒绝并原样返回会话的错误：缺会话键返回 401 `no-session-key`，会话标识未登记返回 401 `not-registered`，会话标识已被接替或属于已注销的记录返回 410 `taken-over`，都不写窗口行。target 校验与 `train.status` 相同，只在需要登记新 target 时读 GitHub；暂停、断枝和容量不在这里判断，仍由 `train.submit` 判断。

请求路径参数 `target`，可带 `project` 查询参数。请求体字段：

| 字段 | 类型 | 必填 | 含义 |
|---|---|---|---|
| `tag` | string | 否 | 不透明关联标识，原样回带 |
| `requested_by` | string | 是 | 自报的调用方标识，校验同 `train.submit` |
| `segments` | integer | 否 | 这个窗口里要连续提交的合并段数，缺省 1，取值 1 到该 target 的 `train_capacity`；越界返回 400 `invalid-argument`，`detail` 写明上限 |

服务行为：

1. 调用的会话在这个 target 上已有未结束的窗口（`waiting` 或 `held`）时原样返回它，不改 `tag`、`requested_by` 与 `segments`，也不追加事件；`position` 与 `next_base` 按当前状态计算。判断窗口是否属于调用的会话时按 session 的接手关系，先用 `CurrentOf` 把窗口行的 `session_id` 换成当前接手它的会话再比较，窗口行里的 `session_id` 不改写。
2. 没有 `held` 窗口时，新窗口直接为 `held`，`granted_at` 取事务时间，`expires_at` 为 `granted_at` 加 `train.submit-window-timeout`，追加 `submit_window_granted` 事件，`queued` 为 `false`，`next_base` 取当时的下一基点。
3. 已有 `held` 窗口时，新窗口为 `waiting`，`position` 为它前面有几个窗口，持有者算一个，从 1 开始，追加 `submit_window_claimed` 事件。

持有的窗口到期由 tick 结束并交接，见“一个 tick”的第 6 步。读 GitHub 失败、target 缺失或落地结果未定而中止的那一轮 tick 不执行这一步，等下一轮完整的 tick，所以窗口实际可能多持有一个轮询周期。

应答字段：

| 字段 | 类型 | 含义 |
|---|---|---|
| `window_id` | integer | 窗口编号 |
| `state` | string | `held` 或 `waiting` |
| `segments` | integer | 申请的段数 |
| `position` | integer | `held` 时为 0；`waiting` 时为前面还有几个（持有者算一个），从 1 开始 |
| `next_base` | string 或 null | `held` 时为当时的下一基点，`waiting` 时为 `null` |
| `expires_at` | time 或 null | `held` 时为到期时刻，`waiting` 时为 `null` |
| `holder` | object 或 null | `waiting` 时为持有者的 `tag`、`requested_by` 与 `expires_at`，`held` 时为 `null` |

持有时的应答：

```json
{
  "window_id": 7,
  "state": "held",
  "segments": 2,
  "position": 0,
  "next_base": "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78",
  "expires_at": "2026-12-14T09:44:00Z",
  "holder": null
}
```

排队时的应答：

```json
{
  "window_id": 8,
  "state": "waiting",
  "segments": 1,
  "position": 1,
  "next_base": null,
  "expires_at": null,
  "holder": {
    "tag": "issue-70",
    "requested_by": "engineer/session-a",
    "expires_at": "2026-12-14T09:44:00Z"
  }
}
```

### `train.release`

`POST /api/v1/trains/targets/{target}/release`。释放调用的会话在 target 上未结束的窗口，排队中的窗口也可以释放。调用方必须是能认出的会话，会话错误与 `train.claim` 相同，原样返回且不改变窗口。请求路径参数 `target`，可带 `project` 查询参数，没有请求体。

服务行为：

1. 调用者在这个 target 上没有未结束的窗口时返回 404 `not-found`，标题 `submit window not found`，调用方按窗口已经结束处理。找调用者的窗口时同样按 session 的接手关系认定归属。
2. 有未结束的窗口时以 `released` 结束它，按下面的“结束和交接”处理。

应答字段：

| 字段 | 类型 | 含义 |
|---|---|---|
| `window_id` | integer | 结束的窗口编号 |
| `state` | string | 固定为 `ended` |
| `end_reason` | string | 固定为 `released` |

```json
{
  "window_id": 7,
  "state": "ended",
  "end_reason": "released"
}
```

#### 结束和交接

窗口以 `submitted`、`released` 或 `expired` 结束时，在同一个事务里写 `state=ended`、`end_reason` 与 `ended_at`，追加 `submit_window_ended` 事件，`segments` 与 `submitted` 取窗口行里的值，`submitted_segment_id` 取窗口行里最近一次接收的合并段，没有接收过时为 `null`。结束的是 `held` 窗口时，同一事务把这个 target 最早申请的 `waiting` 窗口（按 `claimed_at`，相同时按 `id`）改为 `held`，`granted_at` 取当前时间，`expires_at` 为 `granted_at` 加 `train.submit-window-timeout`，追加 `submit_window_granted` 事件，`queued` 为 `true`，`next_base` 取当时的下一基点；没有排队的窗口时不做别的。

### `train.config`

`GET /api/v1/trains/config`。返回生效配置与来源，不包含 GitHub token。

```json
{
  "default_target": "main",
  "allowed_targets": ["main", "integ/*"],
  "max_targets": 64,
  "targets": [
    { "name": "main", "source": "configured" },
    { "name": "integ/release-1", "source": "implicit" }
  ],
  "train_capacity": 8,
  "poll_interval": "20s",
  "failure_timeout": "30m0s",
  "submit_window_timeout": "5m0s",
  "max_concurrent_jobs": 20,
  "self_hosted_labels": ["self-hosted-linux"],
  "history_retention": "2160h0m0s",
  "event_retention": "2160h0m0s",
  "cleanup_interval": "1h0m0s"
}
```

`source` 为 `configured` 或 `implicit`。用来排查配置漂移，或确认临时集成分支是否命中模式。

### 进程内的事件读取

`train_events` 是 train 内部的流水，没有对外的读取接口。train 在进程内向 [observe](design-observe.md) 和 [notify](design-notify.md) 提供读取，都不经过 HTTP operation，也不经过任何应答里的位置字段。给 notify 的事件来源见下节。

给 observe 的约定是项目内 `*Service` 的两个方法，observe 经 `ManagerService.Resolve` 取得 `*Service` 后调用：

```go
// 与 train.status 同一个只读事务读出快照和这个 target 的当前事件位置
func (s *Service) StatusWithCursor(ctx context.Context, in StatusRequest) (StatusResponse, int64, error)

// 按 target 读事件，供 observe.changes 使用
func (s *Service) ReadEvents(ctx context.Context, q EventsQuery) (EventsPage, error)

type EventsQuery struct {
    Target string
    Since  *int64        // 排他起点；为空时从这个 target 的当前事件位置开始，不重放历史
    Wait   time.Duration // 0 到 30 秒
    Limit  int           // 1 到 1000；为零时取 200
    Until  *int64        // 闭区间上界；为空时读到当前事件位置
}

type EventsPage struct {
    Events     []Event // 按 ID 升序
    NextCursor int64   // 最后一条的 ID；没有事件时等于起点
    HasMore    bool    // NextCursor 之后还有没返回的事件
}

// 一条事件：ID、Type、At、Target 取事件行的同名列，其余字段从 train_events.payload 解码；
// JSON 编码由 MarshalJSON 写出，字段标签只决定解码和不属于这个类型的字段
type Event struct {
    ID            int64     `json:"id"`
    Type          string    `json:"type"`
    At            time.Time `json:"at"`
    Target        string    `json:"target"`
    SchemaVersion int       `json:"schema_version"`

    SegmentID       int64            `json:"segment_id,omitempty"`
    Kind            string           `json:"kind,omitempty"`
    Branch          string           `json:"branch,omitempty"`
    Base            string           `json:"base,omitempty"`
    Head            string           `json:"head,omitempty"`
    Tag             string           `json:"tag,omitempty"`
    RequestedBy     string           `json:"requested_by,omitempty"`
    Reason          string           `json:"reason,omitempty"`
    ReasonDetail    string           `json:"reason_detail,omitempty"`
    By              string           `json:"by,omitempty"`
    NextBase        string           `json:"next_base,omitempty"`
    VoidedSegments  []int64          `json:"voided_segments,omitempty"`
    RunIDs          []int64          `json:"run_ids,omitempty"`
    RunID           int64            `json:"run_id,omitempty"`
    RunURL          string           `json:"run_url,omitempty"`
    Trigger         string           `json:"trigger,omitempty"`
    StartedAt       time.Time        `json:"started_at,omitzero"`
    EndedAt         time.Time        `json:"ended_at,omitzero"`
    Verdict         string           `json:"verdict,omitempty"`
    Conclusion      string           `json:"conclusion,omitempty"`
    FailedJobs      []string         `json:"failed_jobs,omitempty"`
    FailedTests     []string         `json:"failed_tests,omitempty"`
    Failure         *FailureEvidence `json:"failure,omitempty"`
    AcceptedFailure bool             `json:"accepted_failure,omitempty"`
    LandedAt        time.Time        `json:"landed_at,omitzero"`
    DurationSeconds int64            `json:"duration_seconds,omitempty"`
    Since           time.Time        `json:"since,omitzero"`
    ClosedAt        time.Time        `json:"closed_at,omitzero"`
    Failing         []FailureCheck   `json:"failing,omitempty"`
    LastPassed      string           `json:"last_passed,omitempty"`
    FixedBy         *FixedBy         `json:"fixed_by,omitempty"`
    PreviousHead    string           `json:"previous_head,omitempty"`
    NewHead         string           `json:"new_head,omitempty"`
    LastHead        string           `json:"last_head,omitempty"`
    BlockedBy       string           `json:"blocked_by,omitempty"`
    Detail          string           `json:"detail,omitempty"`
    Open            int              `json:"open,omitempty"`
    Capacity        int              `json:"capacity,omitempty"`
    WindowID           int64     `json:"window_id,omitempty"`
    Position           int       `json:"position,omitempty"`
    Segments           int       `json:"segments,omitempty"`
    Submitted          int       `json:"submitted,omitempty"`
    ExpiresAt          time.Time `json:"expires_at,omitzero"`
    Queued             bool      `json:"queued,omitempty"`
    EndReason          string    `json:"end_reason,omitempty"`
    SubmittedSegmentID *int64    `json:"submitted_segment_id,omitempty"`
}

// 写出 id、type、at、target、schema_version 与这个类型的全部载荷字段，零值也写出
func (e Event) MarshalJSON() ([]byte, error)

// 按字段标签把一个事件对象解码进 Event
func (e *Event) UnmarshalJSON(data []byte) error

type FixedBy struct {
    SegmentID int64  `json:"segment_id"`
    Head      string `json:"head"`
}

// 失败证据，与 train.status 段上的 failure 和 train.segment 的 failure 相同
type FailureEvidence struct {
    Checks        []FailureCheck `json:"checks"`
    DiffFiles     []string       `json:"diff_files"` // 最多 100 条
    DiffFileCount int            `json:"diff_file_count"`
    Attempts      int            `json:"attempts"`
}

type FailureCheck struct {
    Check      string   `json:"check"`
    AppID      int64    `json:"app_id"` // 没有绑定 app 时为零
    Source     string   `json:"source"` // check_run 或 commit_status
    RunID      *int64   `json:"run_id"`
    Job        *string  `json:"job"`
    Tests      []string `json:"tests"`
    Conclusion *string  `json:"conclusion"`
    State      *string  `json:"state"`
    LogURL     *string  `json:"log_url"`
    TargetURL  *string  `json:"target_url"`
}
```

- `StatusWithCursor` 的第一个返回值与 `train.status` 的应答相同，target 的登记、校验和错误也与 `train.status` 相同；第二个返回值是 `train_targets.last_cursor`，与快照在同一个只读事务里读出，不跨两次读取拼接。observe 用这个位置作为视图的起点。
- `ReadEvents` 只读已登记的 target，未登记或已失效的返回 `not-found`。没有新事件且 `Wait` 大于 0 时，在该 target 的事件唤醒或等待到期时返回，调用方上下文结束时立即返回。每页另受 512 KiB 字节预算限制，先到条数或预算即停，单条事件已在 256 KiB 内，至少返回一条。`Since` 小于该 target 的 `cleaned_event_id` 时返回 `cursor-expired`，附 `oldest_supported_cursor` 与 `latest_cursor`；`Since` 大于当前事件位置、`Wait` 或 `Limit` 越界时返回 `invalid-argument`。
- `Event` 的字段是“事件”一节全部载荷结构的字段的并集，同名字段类型相同，只有 `Failure`、`FixedBy` 与 `SubmittedSegmentID` 在 `Event` 里是指针，不属于这个类型时为空。从事件行解码出的 `Event`，不属于这个类型的字段都是零值。
- `Event` 的 JSON 编码就是事件对象，由 `MarshalJSON` 分两步写出。第一步按字段标签编码：`id`、`type`、`at`、`target`、`schema_version` 总是写出，其余字段标签里的 `omitempty` 与 `omitzero` 去掉值为零的字段，不属于这个类型的字段因此不写。第二步按事件类型，把它的载荷结构里第一步没有写出的字段逐个补上，零值也写出：`target_capacity_available` 的 `open` 为 0 时写 `"open": 0`，`segment_passed` 的 `accepted_failure` 为假时写 `false`，`reason` 为空时写 `""`，切片为空时写 `[]`，`segment_failed` 的 `failure` 与 `target_breakage_closed` 的 `fixed_by` 为空时写各字段取零值的对象，`submit_window_granted` 的 `queued` 为假时写 `false`，`submit_window_ended` 的 `submitted` 为 0 时写 `0`、`submitted_segment_id` 为空时写 `null`。所以一条事件的 JSON 里，属于这个类型的载荷字段都在，不属于的都不在。唯一的例外是 `segment_accepted`：`reason` 与 `voided_segments` 只在 `kind` 为 `urgent` 时补上。“事件”一节列出的 19 种类型之外的类型只做第一步。逐类型核对零值字段写出的测试是 `TestEventDocumentedZeroValues`，覆盖全部 19 种类型，包括 `segment_blocked`（`blocked_by` 与 `detail` 为空字符串）与 `target_capacity_available`（`open` 与 `capacity` 为 0）。
- 段级事件用 `segment_id` 定位，target 级事件用 `target` 与相关 commit 定位。事件行的内部列不在 `Event` 里，`MarshalJSON` 也不写出它们。

事件 `id` 取 `train_events.id`，在整个服务的项目和 target 之间全局递增，跨重启有效；不同项目和 target 的 id 不连续，跳号不代表丢事件。

### notify 的事件来源

train 模块启用时，`ManagerService` 向 notify 提供 train 的事件作为第三个来源，与账的变化、外部变化并列（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。notify 自己保存处理到的事件编号；train 不知道 notify 的位置，也不知道哪些事件会产生通知。train 关闭时没有这个来源，休眠的 `train_events` 表不被读取：来源是 train 的[搁置](../../glossary.md)的变化读不到事件，不重试，留在 notify 的搁置表里，7 天的期限照常计算，到期丢弃；train 重新启用之后照常重试。搁置的规则见 [notify](design-notify.md)。

事件来源是 `ManagerService` 的三个方法，notify 在 train 装配时从注册表取得 `ManagerService`：

```go
type ManagerService interface {
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
    Resolve(ctx context.Context, project string) (*Service, error)

    // 编号大于 after 的事件，跨全部项目和 target 按 ID 升序，最多 limit 条
    SourceEvents(tx *gorm.DB, after int64, limit int) ([]SourceEvent, error)
    // 仍保留的最早编号和已经分配过的最新编号；表里没有事件时 oldest 为 latest 加一
    SourceBounds(tx *gorm.DB) (oldest, latest int64, err error)
    // 写入事件的事务提交之后收到一个空值，表示有新事件
    Subscribe() <-chan struct{}
}

type SourceEvent struct {
    ID               int64              // train_events.id
    Project          external.ProjectID // 由 train_events.repo 得出
    Target           string             // train_events.target
    Type             string             // train_events.type
    At               time.Time          // train_events.at
    Payload          json.RawMessage    // train_events.payload 原文，即追加事件时平铺写入的载荷结构
    SegmentID        int64              // 载荷的 segment_id；target 级事件为零
    SegmentBranch    string             // train_events.segment_branch；target 级事件为空
    SegmentHead      string             // train_events.segment_head；target 级事件为空
    SegmentSessionID session.SessionID  // train_events.segment_session_id；为空时为零
    ActorSessionID   session.SessionID  // train_events.actor_session_id；为空时为零
    WindowSessionID  session.SessionID  // train_events.window_session_id；为空时为零
}
```

- `SourceEvents` 在调用方给的事务里读取，不经过 actor，不访问 GitHub。`train_events.repo` 的取值是 `project:<项目编号>`，事件来源把它换成 `external.ProjectID`。分支、末端提交和会话编号读自事件行的内部列，不依赖合并段记录，合并段记录按 `train.history-retention` 清理之后照样读得到。
- `SourceBounds` 的最新编号是已经分配过的最大事件编号，取全部 `train_targets.last_cursor` 的最大值：事件清理不改动 `last_cursor`，表里的事件都已清理时它也不回到零；从来没有写过事件时为零。最早编号是 `train_events` 里最小的 `id`，表里没有事件时是最新编号加一，即下一条事件的编号。
- 最新编号供 notify 在还没有 train 处理位置时定下起点：notify 在 speed 的 Migrate 阶段经 `SourceBounds` 取它写入，见 [notify](design-notify.md#处理变化)。Migrate 阶段早于 train 的 Start，所以 train 启动时追加的事件，例如升级之后第一次启动的 `target_capacity_available`，都在这个起点之后，照常处理。
- 最早编号供 notify 判断位置之后有没有事件已经清理。train 追加事件失败时整个事务回滚，编号不留空缺，表里编号的空缺只由清理产生，所以位置加一小于最早编号时，位置与最早编号之间的事件已经清理；位置加一等于最早编号时没有清理过，包括表里从来没有事件、位置为零而第一条事件编号为一的情形。
- `Subscribe` 返回的通道只表示有新事件，不带内容，写入事件的事务提交之后发出，多次写入可以合并成一次，也可能丢失。notify 收到就处理，不等自己的周期；丢失时由 notify 的周期处理补上，读取以 notify 自己保存的编号为准。

事件按 `train.event-retention` 清理，最短保留 30 天，远长于 notify 的处理延迟；清理不等待 notify 的处理位置。处理位置落进已清理范围时 notify 怎样继续，见 [notify](design-notify.md)。

### 配置

train 配置位于顶层 `train.*`，由 [host](design-host.md) 统一解析、补缺省值并校验。`train.enabled` 缺省 `true`（省略 `train` 段或其中 `enabled` 时取 `true`），显式 `false` 才关闭；关闭时 `host` 不装配 train 运行时模块，不注册 train 路由与 MCP 工具，notify 没有 train 事件来源，也不创建 Manager 或后台 GitHub 工作；全新或纯基线数据目录没有 train 迁移和 schema 指纹贡献，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema，pending train 迁移照常执行，表和记录保留。启用后所有已登记项目都使用 train，每个项目有独立的 `Service`，没有项目级 `enabled` 开关。有效观察面启用要求 train 启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。配置分全局设置和 `train.projects.<owner/repo>` 覆盖：项目键必须是有效的 `owner/repo` 全名，匹配忽略大小写，不能重复；项目覆盖支持除 `enabled`、`projects` 之外的同一组键，未匹配已登记项目的覆盖不生效。

| 键 | 缺省 | 含义 |
|---|---|---|
| `train.enabled` | `true` | 全局开关；缺省启用，省略或空值取 `true`，显式 `false` 关闭；只在顶层接受，项目级拒绝 |
| `train.allowed-targets` | 项目目标分支 | 允许作为 target 的分支名模式列表；`*` 匹配任意分支，其他模式按 `path.Match` 匹配且 `*` 不跨 `/`；为空时缺省为项目 target branch，target 级 CI 由 GitHub 分支保护与 workflow 决定 |
| `train.max-targets` | `64` | 每个项目允许注册的 target 记录上限，取 1 到 1000 |
| `train.train-capacity` | `8` | 每个 target 同时未落地的合并段上限，至少 1；调高之后重启，重启之前满员、按新容量不满的 target 在启动时追加 `target_capacity_available`，见“事件” |
| `train.poll-interval` | `20s` | GitHub 轮询间隔，大于 0 |
| `train.failure-timeout` | `30m` | 失败合并段等待动作的上限，大于 0 |
| `train.submit-window-timeout` | `5m` | 提交窗口的时限，大于 0；可按项目覆盖 |
| `train.max-concurrent-jobs` | 未设置 | GitHub-hosted 并发上限；未设置不限制，设置时至少 1 |
| `train.self-hosted-labels` | 未设置 | 自动发现的 self-hosted runner label；非空、去重且不含 `hosted` |
| `train.history-retention` | `90d`（`2160h`） | 已结束历史记录保留期，最短 `30d`（`720h`） |
| `train.event-retention` | `90d`（`2160h`） | `train_events` 的保留期，最短 `30d`（`720h`） |
| `train.cleanup-interval` | `1h` | 保留期清理周期，至少 `1m` |

`train.default-target` 不再支持，出现时按未知键拒绝并说明有效默认目标总是已登记项目的 target branch。`train.github.*`、`train.observe.*` 也不接受：GitHub 坐标来自项目登记、API 地址来自 `external.github-api`、凭据由共享客户端懒加载；observe 配置全部位于顶层 `observe.*`。`train.projects` 下只接受上表除 `enabled` 与 `projects` 外的键，嵌套 `projects` 和未知键报 `config-error`，错误写明完整键路径和原值。

配置值启动前校验：`poll-interval`、`failure-timeout` 与 `submit-window-timeout` 大于 0；`train-capacity` 至少为 1；`max-concurrent-jobs` 未设置或至少为 1；`max-targets` 取 1 到 1000；`self-hosted-labels` 非空、去重且不含 `hosted`；`allowed-targets` 每个模式非空且可被 `path.Match` 解析；`history-retention` 与 `event-retention` 不小于 `720h`；`cleanup-interval` 至少为 `1m`。任一不满足或无法解析时按 `config-error` 终止启动。即使显式关闭 train 也会解析并校验 train 键，非法配置仍拒绝启动；有效的 observe 启用而 train 关闭时按 `config-error` 拒绝启动。Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭，`train.enabled` 为 `false`；生产缺省由 `LoadConfig` 补上。有效配置由 host 的 `EffectiveTrainConfig(project)` 依次按 `train.DefaultConfig()`、项目 target branch、全局 `train.*` 和匹配项目的 `train.projects.<owner/repo>` 覆盖的顺序生成，再规范化并校验；`allowed-targets` 未设置时取项目 target branch。

`allowed-targets` 中，单独的 `*` 是 match-all，匹配任意分支名，包括带 `/` 的名称；其他模式按 `path.Match` 匹配，其中的 `*` 不跨 `/`。临时集成分支匹配模式后，第一次 `train.status` 或 `train.submit` 时自动注册，不需要改配置文件。target 级 CI 由项目的分支保护与 workflow 决定，合并列车不保存 target 覆盖。

### 数据保留与清理

保留期由 train 模块的一个项目级维护循环执行，周期为 `cleanup-interval`。每轮清理在独立事务里分批删除，每批最多 1000 行，避免长时间占用 SQLite 写锁；清理失败写日志并在下个周期重试，不改变合并列车状态。

1. 删除 `ended` 早于 `now - history-retention` 的 `landed` 或 `voided` 合并段，并级联删除它们的 `runs`、`check_runs`、`failures`。
2. 删除 `finished` 早于 `now - history-retention` 且 `status` 为 `done` 或 `failed` 的 `actions`；`pending` 动作永不删除。例外：对仍处于未结束 `passed` 合并段的最近一条 `branch-protected` 失败 `land` 动作，即使超过保留期也保留，用于 `segment_blocked` 去重和状态显示；该合并段结束（落地或作废）后按正常保留期清理。
3. 删除 `at` 早于 `now - event-retention` 的 `events`；同一事务里按 `repo`、`target` 汇总本批删除的最大事件 id，把每个受影响 target 的 `cleaned_event_id` 更新为原值与此 id 中较大的一个。
4. 删除 `state='ended'` 且 `ended_at` 早于 `now - event-retention` 的提交窗口行；`waiting` 与 `held` 的提交窗口永不删除。
5. 未落地合并段、它们关联的 `runs` 与 `check_runs`、`targets` 记录永不删除。备份文件由 host 的 `host.backup-keep` 单独清理。

`train_target_unavailable` 保存的目标不可用区间是持久历史，不随 `train_events`、`train_segments`、`train_actions` 或 target 记录的清理删除。对应事件被保留期清理、合并段被删除之后，区间仍留在表中并继续供 reconcile 读取；清理循环不处理这张表。

事件清理不改动合并段记录：作废的原因、细节与时刻在 `train_segments` 的 `void_reason`、`void_reason_detail`、`voided_at` 里，随合并段记录保留到 `history-retention` 到期，`train.segment` 在这段时间里返回的 `voided` 不变。

`targets.cleaned_event_id` 记录该 target 已被清理事件的最大 id，新登记的 target 为 0；旧数据库升级时，有保留事件的 target 取最小事件 id 减一，没有保留事件的 target 取 `last_cursor`。进程内按位置读取在 `since` 小于该值时报告位置已过期：`oldest_supported_cursor` 等于该值，`latest_cursor` 取 `targets.last_cursor`；`since` 等于或大于该值不过期，没有事件时也一样；`since` 大于 `latest_cursor` 按参数错误拒绝。target 失效后又恢复时该值保留。observe.changes 把过期报告为 `cursor-expired`，调用方怎样重新开始见 [observe](design-observe.md)。

升级时的回填取保守值，原因是升级时无法知道旧版本是否清理过事件；这个值等于升级前的判断，升级后最多多报一次位置过期，但不会掩盖真实的丢失。已知限制：升级前最后一次清理若删除了时间较早、id 较大的一条事件，同时保留了时间较晚、id 较小的一条事件，两条时间与 id 不同序的事件就跨过了这次清理，回填值会小于实际清理位置；`since` 落在回填值与实际清理位置之间时不会报告位置过期，那一次丢失可能不被发现。回滚到旧版本后再升级时，旧版本清理事件不更新该列，重新升级前需对每个 target 再执行一次保守回填，取 `cleaned_event_id` 当前值与保守值中的较大者；保守值在有保留事件时取最小事件 id 减一，没有保留事件时取 `last_cursor`。

### 事件

事件类型有 `segment_accepted`、`segment_retry_requested`、`run_started`、`run_finished`、`segment_failed`、`segment_passed`、`segment_voided`、`segment_blocked`、`segment_landed`、`target_breakage_opened`、`target_breakage_closed`、`target_paused`、`target_resumed`、`target_changed_externally`、`target_missing`、`target_capacity_available`、`submit_window_claimed`、`submit_window_granted`、`submit_window_ended`。每种事件都写进 `train_events`，经进程内读取对 `observe.changes` 和 notify 的事件来源可见。下表的“用途”说明事件记录的事实；哪些事件产生通知、发给谁，由 [notify](design-notify.md) 决定。

| 事件 | 触发 | payload 要点 | 用途 |
|---|---|---|---|
| `segment_accepted` | `train.submit` 校验通过，合并段写入 `accepted` | `segment_id`、`kind`、`branch`、`base`、`head`、`tag`、`requested_by`；urgent 时另有 `reason` 与 `voided_segments` | 提交已接收；urgent 时同时告知取消的后续合并段 |
| `segment_retry_requested` | `train.retry` 接受重跑请求 | `segment_id`、`requested_by`、`run_ids` | 记录一次重试操作；一次操作重跑多个 run 仍只有一条 |
| `run_started` | tick 或 run 跟踪循环首次观察到属于该合并段的 required workflow run 或新的 run attempt | `segment_id`、`run_id`、`run_url`、`trigger`（`initial` 或 `retry`）、`started_at`（取 GitHub run 的开始时间） | 合并段进入检查；用 `run_url` 查看日志；check request 已创建但尚无 run 时不发此事件；作废段查找在 `segment_voided` 之后发现新 run 时由 run 跟踪循环追加（失败段重试回到 `checking` 后新 attempt 的 `run_started` 另计） |
| `run_finished` | 对应 run 的 attempt 完成，或 run 跟踪循环补记其完成 | `segment_id`、`run_id`、`run_url`、`verdict`、`conclusion`、`started_at`、`ended_at`、`failed_jobs`、`failed_tests` | 记录原始运行结果；合并段状态由后续事件给出；可能晚于合并段的判定、落地或作废 |
| `segment_failed` | required checks 失败，合并段进入 `failed` | `segment_id`、`run_ids`、`failure`，含按失败检查项分组的证据、diff 文件与尝试次数 | 合并段等待 retry、accept 或 cancel |
| `segment_passed` | 检查通过，或 `train.accept` 后回到 `passed`，或重跑通过 | `segment_id`、`run_ids`、`accepted_failure`、`reason` | 检查阶段结束，等待前序合并段落地 |
| `segment_voided` | 取消、urgent 插入、失败超时、target 外部改动、target 缺失、分支内容变化、前序合并段失效 | `segment_id`、`branch`、`head`、`reason`（`cancelled`、`superseded`、`timeout`、`target_changed`、`urgent_insert`、`branch_changed`、`target_missing`）、`reason_detail`、`by`、`next_base` | 合并段已作废；按 `next_base` 重新提交 |
| `segment_blocked` | 已通过的合并段落地时被目标分支的保护规则拒绝，落地记录步骤把推送结果记为 `branch-protected`；同一个合并段进入 `passed` 之后第一次被拒绝时一条，`blocked_by` 变了再一条 | `segment_id`、`blocked_by`、`detail` | 合并段保持 `passed`，等保护规则修好或调用方处理；`blocked_by` 与 `train.status` 段上的取值相同，只有 `branch_protected` 一种，`detail` 是 GitHub 的消息 |
| `segment_landed` | 前序全部落地，且推送成功或 tick 核实 target head 等于或包含该合并段 head | `segment_id`、`target`、`base`、`head`、`landed_at`、`duration_seconds` | 内容已进入 target，生命周期结束 |
| `target_breakage_opened` | target head 自身检查失败 | `target`、`since`、`failing`、`last_passed` | 暂停普通提交，准备 urgent 修复 |
| `target_breakage_closed` | target head 从 `broken_head` 前进且新 head 的 required checks 全部完成并通过，修复可以来自合并段落地或外部推进 | `target`、`since`、`closed_at`、`fixed_by`（含 `segment_id` 与 `head`；断枝期间没有合并段落地时 `segment_id` 为 0，`head` 为通过的 target head） | 恢复正常接收与调度 |
| `target_paused` | `train.pause` 停止接收与调度 | `target`、`since`、`reason`、`requested_by` | 人工冻结；已在检查的合并段继续 |
| `target_resumed` | `train.resume` 解除手动暂停 | `target`、`since`、`reason`、`requested_by` | 恢复接收与调度 |
| `target_changed_externally` | tick 核实后判定 target head 发生外部直接改动，即不等于 `last_landed_head` 且不属于本服务自己的落地 | `target`、`previous_head`、`new_head`、`voided_segments` | 所有未落地合并段失效，按新的 target head 重新提交 |
| `target_missing` | tick 读到 target 分支不存在 | `target`、`last_head`、`voided_segments` | target 失效，未落地段作废，记录保留 |
| `target_capacity_available` | 一个有效 target 由满员变为不满：未落地合并段数变化之后，或服务启动时按当时生效的 `train_capacity` 重新判断 | `target`、`open`、`capacity` | 列车空出位置，因容量已满被拒绝的提交可以重新提交 |
| `submit_window_claimed` | `train.claim` 时这个 target 已有 `held` 窗口，新窗口进入 `waiting` | `window_id`、`tag`、`requested_by`、`position` | 记录一次提交窗口申请与排队位置 |
| `submit_window_granted` | 没有 `held` 窗口时的 `train.claim` 直接授出，以及窗口结束后的交接 | `window_id`、`tag`、`requested_by`、`next_base`、`expires_at`、`queued` | 窗口已授出；`queued=true` 表示由排队轮到，交给排队的会话 |
| `submit_window_ended` | `train.release` 释放、普通提交接收达到申请的段数，或 tick 发现窗口到期 | `window_id`、`tag`、`requested_by`、`end_reason`、`segments`、`submitted`、`submitted_segment_id` | 窗口结束；`end_reason` 取 `submitted`、`released` 或 `expired` |

`train.claim` 与 `train.release` 的操作，以及结束和交接的规则由 #1192 提供；到期随 #1185 提供。

段级事件的 payload 带 `segment_id` 定位合并段，其余字段按上表；`segment_accepted` 与 `segment_voided` 的 payload 带合并段的 `branch` 与 `head`，`segment_landed` 带 `head`，其余段级事件不带。notify 要用的合并段分支与末端提交一律读事件行的内部列，不从 payload 取，见下文。每条事件的 payload 另带整数 `schema_version`，当前为 1；同一主版本只追加字段与事件类型，删除、改名或改变语义进入新的主版本。断枝事件、`target_changed_externally`、`target_capacity_available` 与三种提交窗口事件是 target 级事件，用 `target` 定位，不带 `segment_id`；断枝事件与 `target_changed_externally` 另带相关 commit。

每种事件的载荷结构如下。追加事件时 train 把载荷结构的字段平铺成一个 JSON 对象写进 `train_events.payload`，`schema_version` 写为 1；进程内读取把它解码进“进程内的事件读取”一节的 `Event`，`Event.Target` 取事件行的 `target` 列。urgent 提交的 `segment_accepted` 总是写出 `reason` 与 `voided_segments`，普通提交省略这两项。

```go
type SegmentAcceptedPayload struct { // segment_accepted
    Target         string  `json:"target,omitempty"`
    SchemaVersion  int     `json:"schema_version,omitempty"`
    SegmentID      int64   `json:"segment_id"`
    Kind           string  `json:"kind"` // segment 或 urgent
    Branch         string  `json:"branch"`
    Base           string  `json:"base"`
    Head           string  `json:"head"`
    Tag            string  `json:"tag,omitempty"`
    RequestedBy    string  `json:"requested_by"`
    Reason         string  `json:"reason,omitempty"`
    VoidedSegments []int64 `json:"voided_segments,omitempty"`
}

type SegmentRetryRequestedPayload struct { // segment_retry_requested
    Target        string  `json:"target,omitempty"`
    SchemaVersion int     `json:"schema_version,omitempty"`
    SegmentID     int64   `json:"segment_id"`
    RequestedBy   string  `json:"requested_by"`
    RunIDs        []int64 `json:"run_ids"`
}

type RunStartedPayload struct { // run_started
    Target        string    `json:"target,omitempty"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    SegmentID     int64     `json:"segment_id"`
    RunID         int64     `json:"run_id"`
    RunURL        string    `json:"run_url"`
    Trigger       string    `json:"trigger"` // initial 或 retry
    StartedAt     time.Time `json:"started_at"`
}

type RunFinishedPayload struct { // run_finished
    Target        string    `json:"target,omitempty"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    SegmentID     int64     `json:"segment_id"`
    RunID         int64     `json:"run_id"`
    RunURL        string    `json:"run_url"`
    Verdict       string    `json:"verdict"` // passed、failed 或 other
    Conclusion    string    `json:"conclusion"`
    StartedAt     time.Time `json:"started_at"`
    EndedAt       time.Time `json:"ended_at"`
    FailedJobs    []string  `json:"failed_jobs"`
    FailedTests   []string  `json:"failed_tests"`
}

type SegmentFailedPayload struct { // segment_failed
    Target        string          `json:"target,omitempty"`
    SchemaVersion int             `json:"schema_version,omitempty"`
    SegmentID     int64           `json:"segment_id"`
    RunIDs        []int64         `json:"run_ids"`
    Failure       FailureEvidence `json:"failure"`
}

type SegmentPassedPayload struct { // segment_passed
    Target          string  `json:"target,omitempty"`
    SchemaVersion   int     `json:"schema_version,omitempty"`
    SegmentID       int64   `json:"segment_id"`
    RunIDs          []int64 `json:"run_ids"`
    AcceptedFailure bool    `json:"accepted_failure"`
    Reason          string  `json:"reason,omitempty"`
}

type SegmentVoidedPayload struct { // segment_voided
    Target        string `json:"target,omitempty"`
    SchemaVersion int    `json:"schema_version,omitempty"`
    SegmentID     int64  `json:"segment_id"`
    Branch        string `json:"branch"`
    Head          string `json:"head"`
    Reason        string `json:"reason"`
    ReasonDetail  string `json:"reason_detail"`
    By            string `json:"by"`
    NextBase      string `json:"next_base"`
}

type SegmentBlockedPayload struct { // segment_blocked
    Target        string `json:"target,omitempty"`
    SchemaVersion int    `json:"schema_version,omitempty"`
    SegmentID     int64  `json:"segment_id"`
    BlockedBy     string `json:"blocked_by"` // branch_protected
    Detail        string `json:"detail"`
}

type SegmentLandedPayload struct { // segment_landed
    Target          string    `json:"target,omitempty"`
    SchemaVersion   int       `json:"schema_version,omitempty"`
    SegmentID       int64     `json:"segment_id"`
    Base            string    `json:"base"`
    Head            string    `json:"head"`
    LandedAt        time.Time `json:"landed_at"`
    DurationSeconds int64     `json:"duration_seconds"`
}

type TargetBreakageOpenedPayload struct { // target_breakage_opened
    Target        string         `json:"target"`
    SchemaVersion int            `json:"schema_version,omitempty"`
    Since         time.Time      `json:"since"`
    Failing       []FailureCheck `json:"failing"`
    LastPassed    string         `json:"last_passed"`
}

type TargetBreakageClosedPayload struct { // target_breakage_closed
    Target        string    `json:"target"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    Since         time.Time `json:"since"`
    ClosedAt      time.Time `json:"closed_at"`
    FixedBy       FixedBy   `json:"fixed_by"`
}

type TargetPausedPayload struct { // target_paused
    Target        string    `json:"target"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    Since         time.Time `json:"since"`
    Reason        string    `json:"reason"`
    RequestedBy   string    `json:"requested_by"`
}

type TargetResumedPayload struct { // target_resumed
    Target        string    `json:"target"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    Since         time.Time `json:"since"` // 被解除的暂停的开始时间
    Reason        string    `json:"reason,omitempty"`
    RequestedBy   string    `json:"requested_by"`
}

type TargetChangedExternallyPayload struct { // target_changed_externally
    Target         string  `json:"target"`
    SchemaVersion  int     `json:"schema_version,omitempty"`
    PreviousHead   string  `json:"previous_head"`
    NewHead        string  `json:"new_head"`
    VoidedSegments []int64 `json:"voided_segments"`
}

type TargetMissingPayload struct { // target_missing
    Target         string  `json:"target"`
    SchemaVersion  int     `json:"schema_version,omitempty"`
    LastHead       string  `json:"last_head"`
    VoidedSegments []int64 `json:"voided_segments"`
}

type TargetCapacityAvailablePayload struct { // target_capacity_available
    Target        string `json:"target"`
    SchemaVersion int    `json:"schema_version,omitempty"`
    Open          int    `json:"open"`
    Capacity      int    `json:"capacity"`
}

type SubmitWindowClaimedPayload struct { // submit_window_claimed
    Target        string `json:"target"`
    SchemaVersion int    `json:"schema_version,omitempty"`
    WindowID      int64  `json:"window_id"`
    Tag           string `json:"tag"`
    RequestedBy   string `json:"requested_by"`
    Position      int    `json:"position"`
}

type SubmitWindowGrantedPayload struct { // submit_window_granted
    Target        string    `json:"target"`
    SchemaVersion int       `json:"schema_version,omitempty"`
    WindowID      int64     `json:"window_id"`
    Tag           string    `json:"tag"`
    RequestedBy   string    `json:"requested_by"`
    NextBase      string    `json:"next_base"`
    ExpiresAt     time.Time `json:"expires_at"`
    Queued        bool      `json:"queued"`
}

type SubmitWindowEndedPayload struct { // submit_window_ended
    Target             string `json:"target"`
    SchemaVersion      int    `json:"schema_version,omitempty"`
    WindowID           int64  `json:"window_id"`
    Tag                string `json:"tag"`
    RequestedBy        string `json:"requested_by"`
    EndReason          string `json:"end_reason"` // submitted、released 或 expired
    Segments           int    `json:"segments"`
    Submitted          int    `json:"submitted"`
    SubmittedSegmentID *int64 `json:"submitted_segment_id"`
}
```

每条事件行在 `payload` 列之外另有五个内部列，在追加事件的同一个事务里写入。内部列是另加的，不改变任何一种事件的 payload：每种事件的 payload 就是上面的载荷结构，`segment_voided` 的 payload 带 `branch` 与 `head`，取值与这一行的 `segment_branch`、`segment_head` 相同，`observe.changes` 照样输出这两个载荷字段。给 observe 的进程内读取不返回内部列，`observe.changes` 也不输出它们，只有 notify 的事件来源读它们：

- `segment_branch`、`segment_head`、`segment_session_id`：合并段的事件，即带 `segment_id` 的事件，写入时取这个合并段当时的分支、末端提交与 `train_segments.session_id`；target 级事件三项都为空。
- `actor_session_id`：由某个会话的调用引起的事件写入时取这个会话的编号，即 `train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.pause`、`train.resume`、`train.claim` 与 `train.release` 在自己的事务里追加的事件，包括 urgent 提交作废后续合并段的 `segment_voided`、这些事务追加的 `target_capacity_available` 与 `train.submit` 数够申请的段数或 `train.release` 结束持有窗口时交接追加的 `submit_window_granted`。`train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.pause` 与 `train.resume` 的会话取法与 `train_segments.session_id` 相同：operation 调用 `session.Service.Require`，返回 `no-session-key`、`not-registered` 或 `taken-over` 时为空；`train.claim` 与 `train.release` 要求能认出的会话，这些错误原样返回，不写事件。tick、run 跟踪循环、失败超时与启动时的满员判断等服务自己追加的事件为空，`train.sync` 推进的 tick 追加的事件同样为空。
- `window_session_id`：提交窗口的事件，即 payload 带大于 0 的 `window_id` 的事件，写入时在同一个事务里按 `repo` 与 `id` 读窗口行，取它的 `session_id`；读不到窗口时为空。其他事件为空。

列的类型：`segment_branch` 与 `segment_head` 是 `TEXT NOT NULL DEFAULT ''`，为空即空字符串；`segment_session_id`、`actor_session_id` 与 `window_session_id` 是可空的 `INTEGER`，为空即 `NULL`。升级之前写入的事件行五列都为空；还没有 train 处理位置时，notify 在 Migrate 阶段经 `SourceBounds` 取当时的最新编号作为起点，见“notify 的事件来源”，所以不读这些行，而升级之后第一次启动时 train 追加的事件都在起点之后。

`segment_blocked` 不重复：落地记录步骤把推送结果记为 `branch-protected` 时，在同一个事务里找这个合并段最近一次被保护规则拒绝的落地，即 `error_kind` 是 `branch-protected` 的最近一条已结束的 `land` 意图；以 `rate-limited`、`github-error`、`not-sent` 等临时失败结束的意图不参加比较。找到的那次拒绝与这次的 `blocked_by` 相同时不追加；没有找到，或 `blocked_by` 不同时追加一条，`detail` 取这次的 GitHub 消息。合并段离开 `passed` 之后重新算，比较只看它最近一次进入 `passed` 之后的落地。拒绝原因指 `blocked_by`，不比较 `detail`，只有 GitHub 消息变了不算拒绝原因变了。`blocked_by` 只有 `branch_protected` 一种取值，所以同一个合并段每次进入 `passed` 之后最多追加一条 `segment_blocked`。此前有结果未知的尝试、意图保持 pending 时没有记为 `branch-protected`，不追加。保护规则修好后合并段落地，照常追加 `segment_landed`。

`target_capacity_available` 由每个 target 的满员记录产生。`train_targets.at_capacity` 记着这个 target 最近一次判断时是否满员；满员指未落地合并段数不小于判断时生效的 `train_capacity`。`train_capacity` 可以按项目改小，重启之后未落地合并段数可能超过它，所以满员用“不小于”。下面两种时机重新判断，判断在一个写事务里数出未落地合并段数、写回 `at_capacity`：

- 改变未落地合并段数的事务，在同一个事务里判断：接收合并段（普通与 urgent 提交）、落地记录（包括 tick 核实 target head 时补记的落地）、取消、urgent 插入、失败超时、分支变化、target 外部改动与 target 缺失的作废事务。urgent 提交在一个事务里作废插入点之后的合并段并接收自己，按这个事务的净变化判断。
- 项目的 `Service` 启动时，对这个项目每个已登记且有效的 target 各判断一次，用这次启动生效的 `train_capacity`。项目在服务运行中登记、`Manager` 为它建立 `Service` 时同样判断。

记录由满员变为不满、而且 target 有效（`invalid_at` 为空）时，同一个事务追加一条 `target_capacity_available`；由不满变为满员，或者前后相同，只写回记录，不追加。target 缺失的作废事务把记录写为不满，不追加，这时提交返回 `not-found`，列车并不能接收合并段；启动时不判断已经失效的 target。所以容量从 5 调高到 10 之后重启，一个有 5 个未落地合并段、重启之前满员的 target 在启动的判断里追加一条，`open` 为 5、`capacity` 为 10，因容量被拒绝而等待的会话由此得知可以重新提交。追加的事件里 `open` 是判断时的未落地合并段数，`capacity` 是判断时生效的 `train_capacity`。新登记的 target，`at_capacity` 起始为不满。升级时已有的 target，有未落地合并段的起始为满员，没有的起始为不满；升级之后第一次启动的判断里，起始为满员、按当时生效的 `train_capacity` 不满的有效 target 追加一条，其中包括升级之前其实并不满的 target，按满员判断仍满员的只写回记录。所以升级之前已经满员、因容量被拒绝而等待的会话，在升级时调高容量的情况下同样得知可以重新提交。一个事务最多追加一条，排在这个事务的其他事件之后。

检查中结束的 run 在同一 tick 内先发 `run_finished`，再发 `segment_failed` 或 `segment_passed`；`run_finished` 也可能晚于段的判定、落地或作废，由 run 跟踪循环追加；`run_started` 由 run 跟踪循环在作废段查找中追加时，可能晚于 `segment_voided`。`segment_voided` 每个作废合并段一条；urgent 插入时，插入点之后的合并段都用 `reason=urgent_insert`。事件追加写入；事务提交之后，target actor 唤醒在该 target 上等待的进程内读取，并向事件来源 `Subscribe` 的通道发出有新事件的信号。每条事件的 `at` 取写入该事件的事务时间，按 `id` 顺序不倒退。tick 记录的 `observed_at` 是这一轮开始读 target head 的时间，可能早于同一轮写入的事件；落地写入的 `observed_at` 取该提交的事务时间。

事件负载预算：`reason` 与 `reason_detail` 最大 1024 字节，超过的请求返回 `invalid-argument`；`failure.diff_files` 最多 100 条并附 `diff_file_count`，完整列表留在 `failures` 表；单条事件 JSON 控制在 256 KiB 以内。

`segment_voided` 的字段取值统一如下：`by` 取触发方的 `requested_by`（`cancel`、urgent 插入），自动路径为 `system`；`reason_detail` 对调用方请求取请求里的 `reason`，自动路径为空字符串；同一次级联作废的所有事件携带相同的最终 `next_base`（`cancel`、`timeout`、`branch_changed` 为前一个未落地段 head 或 target head；`urgent_insert` 为 urgent 段 head；`target_changed` 为新 target head）。

### 数据库迁移

模块拥有 `train_targets`、`train_segments`、`train_runs`、`train_check_runs`、`train_failures`、`train_actions`、`train_events`、`train_target_unavailable`、`train_submit_windows` 九张表，迁移文件在 `internal/train/migrations/sqlite`，随模块声明，由 speed 的 db 模块执行。初始迁移建立全部原有表与索引，后续迁移只增不改。

记下提交的会话、作废记录、满员记录与事件行内部列的迁移只加列，加在已有表的末尾，再回填：

| 表 | 新增列 | 已有行的取值 |
|---|---|---|
| `train_segments` | `session_id INTEGER`（可空） | `NULL`：升级之前提交的合并段没有记下会话 |
| `train_segments` | `void_reason TEXT NOT NULL DEFAULT ''`、`void_reason_detail TEXT NOT NULL DEFAULT ''`、`voided_at DATETIME`（可空） | `state='voided'` 的行回填，其余行保持缺省 |
| `train_targets` | `at_capacity BOOLEAN NOT NULL DEFAULT 0` | 同一 `repo` 与 `target` 下有 `ended` 为空的 `train_segments` 行的为 `1`，其余为 `0`；升级之后第一次启动的满员判断写入实际值，由 `1` 变为不满的有效 target 追加 `target_capacity_available`，见“事件” |
| `train_events` | `segment_branch TEXT NOT NULL DEFAULT ''`、`segment_head TEXT NOT NULL DEFAULT ''`、`segment_session_id INTEGER`、`actor_session_id INTEGER`、`window_session_id INTEGER`（后三列可空） | 保持缺省，不回填 |

作废记录的回填在同一个迁移里用 SQL 完成：对每个 `state='voided'` 的合并段，`voided_at` 取它的 `ended`；在 `train_events` 里找 `repo` 相同、`type='segment_voided'`、载荷的 `segment_id` 等于它的编号的事件，取 `id` 最大的一条，`void_reason` 与 `void_reason_detail` 取载荷的 `reason` 与 `reason_detail`（以 `json_extract` 读出）。事件已被清理、找不到的，这两列保持空字符串，`train.segment` 的 `voided` 只带 `at`。迁移不读 GitHub，也不改动事件行。

迁移 `0003_train_target_unavailable.sql` 新建 `train_target_unavailable` 表、普通索引和开放行的部分唯一索引，并只在升级时为本项目仍然有效（`invalid_at` 为空）且条件当前活跃的 target 种入开放区间：`broken`（`broken_at` 非空或 `broken_head` 非空）、`paused`（`paused` 为真）、`full`（`at_capacity` 为真）。`broken` 与 `paused` 的起点依次尝试最近一条对应开启事件（`target_breakage_opened`、`target_paused`）载荷里的 `since`、`train_targets` 的 `broken_at` 或 `paused_since`、迁移执行时刻；事件已被保留期清理或载荷缺少 `since` 时逐级回退。`full` 没有开始事件，起点取迁移执行时刻，作为未知起点的保守回退；不在升级时猜测更早的时间。失效 target 不种入任何区间；迁移之前已经关闭的旧历史不回填，也不为它们补算。种子不修改 `train_targets` 的状态列、不追加事件，同一 `(repo, target, condition)` 已有开放行时不重复插入。`0001` 与 `0002` 保持不变；`0003` 属于已发布的 train 迁移，train 关闭但数据目录记录过 train 迁移时仍作为休眠 schema 参与迁移和指纹。

迁移 `0004_train_submit_windows.sql` 新建 `train_submit_windows` 表，保存提交窗口的申请、持有、排队和结束，并给 `train_events` 加可空列 `window_session_id INTEGER`。表含 `id`、`repo`、`target`、`session_id`、`tag`、`requested_by`、`segments`、`submitted`、`state`、`end_reason`、`claimed_at`、`granted_at`、`expires_at`、`ended_at` 与 `segment_id`：`segments` 至少为 1，`submitted` 在 0 到 `segments` 之间；`state` 取 `waiting`、`held` 或 `ended`，`end_reason` 取 `submitted`、`released` 或 `expired`；表级 CHECK 要求 `state` 为 `ended` 当且仅当 `end_reason` 与 `ended_at` 非空，`held` 要求 `granted_at` 与 `expires_at` 非空，`waiting` 的 `submitted` 为 0，`segment_id` 非空当且仅当 `submitted` 大于 0，`end_reason` 为 `submitted` 时 `submitted` 等于 `segments`。部分唯一索引 `idx_train_submit_windows_held` 为 `(repo, target) WHERE state = 'held'`，同一 target 至多一个持有者；`idx_train_submit_windows_open_session` 为 `(repo, target, session_id) WHERE state IN ('waiting', 'held')`，同一会话在同一 target 上至多一个未结束窗口；普通索引 `(repo, target, state, claimed_at, id)` 服务排队顺序，`(repo, ended_at)` 服务清理。表不设外键，`segment_id` 只记录最近一次接收的合并段编号，历史清理删掉合并段之后它照样留着。`train_events.window_session_id` 保持缺省，不回填；迁移不种入任何行，也不改动 `0001` 至 `0003`。

### 稳定性

operation 的路径、请求字段与应答字段是对外契约，改变它们要同时更新调用方。事件类型与载荷经 `observe.changes` 与 notify 的通知间接对外可见，同属契约。配置键同样是对外契约。`internal/train` 的 Go 类型与包内函数不承诺稳定；speed 能看到的 `core.Module`、`http.Spec` 与迁移声明，以及 observe 与 notify 使用的进程内事件读取和事件来源，是模块边界。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| speed `config` | 读取 `train.*` 与 `http`、`mcp`、`db` 配置 | 只读，启动时读取；修改后重启生效 |
| speed `log` | 运行日志 | 由 host 统一写入数据目录的 `logs/devflow.log` |
| speed `db` 与 `db.sqlite` | 连接、迁移、事务 | 模块只使用交付的 `*gorm.DB` |
| speed `http` | 注册 operation 与路由 | 不直接监听 |
| [session](design-session.md) | `ProjectOf` 解析调用会话的默认项目；`Require` 取得调用的会话编号，记作提交合并段的会话和引起事件的会话；`CurrentOf` 把窗口行申请的会话换成当前接手它的会话，供 `train.claim`、`train.release` 与 `train.submit` 判断窗口归属 | 只读；`Require` 返回 `no-session-key`、`not-registered` 或 `taken-over` 时，`train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.pause` 与 `train.resume` 不拒绝调用，记下的会话留空，`train.claim` 与 `train.release` 要求能认出的会话，错误原样返回 |
| git 命令行（经 `external` 接口） | `ls-remote`、`fetch`、`merge-base`、`rev-list`、`diff` | 只读与图关系判断；校验与对账时已 fetch `base` 与 `head`，`diff --name-only` 用于失败证据；diff 失败记日志并返回空列表，不改变失败判定；不构建合并段，不 push |
| 共享 GitHub 客户端（`internal/external/github`） | 按 required checks 过滤的 check-runs、commit statuses、workflow runs 与 job，refs、pull request、actions、runners、job 日志与 run 取消 | 由 external 提供，external 与 train 共用同一实现；写操作仅供 train；凭据懒加载并只在进程内缓存 |
| 时钟接口 | 记录时间与退避 | 测试注入 |
| 共享 `internal/metrics` 记录器 | 记录 tick 耗时、GitHub 请求与 operation 直方图 | 宿主在 observe/metrics 启用时注入，缺省 noop；指标名为 `devflow_*`，带 `project` 标签；不移植参考 metrics 包；不持久化，重启归零 |

依赖方向符合[架构](../architecture.md)的不变量：`train` 依赖 speed 的入口与存储模块，反向不成立；`train` 不依赖 notify 与 ledger，notify 向下依赖 `train` 读取事件来源，observe 向下依赖 `train` 读取进程内事件，dashboard 经可选的 `CheckDurationReader` 只读 `train`，reconcile 经 `TargetUnavailableReader` 只读 `train`；项目仓库与 GitHub 是进程外边界，所有写入都先有 `actions` 意图记录。

## UML 图

### 实体关系

```mermaid
classDiagram
    class Target {
        +string Repo
        +string Name
        +string NextBase
        +string LastLandedHead
        +time BrokenAt
        +bool Paused
        +bool AtCapacity
    }
    class Segment {
        +int ID
        +string Branch
        +string Kind
        +string Base
        +string Head
        +string Tag
        +string RequestedBy
        +int SessionID
        +string State
        +time FailedAt
        +string VoidReason
        +string VoidReasonDetail
        +time VoidedAt
        +int CheckPR
    }
    class Run {
        +int ID
        +string Verdict
        +string URL
    }
    class Action {
        +int ID
        +string Kind
        +string Status
    }
    class SubmitWindow {
        +int ID
        +string Repo
        +string Target
        +int SessionID
        +string Tag
        +string RequestedBy
        +int Segments
        +int Submitted
        +string State
        +string EndReason
        +time ClaimedAt
        +time GrantedAt
        +time ExpiresAt
        +time EndedAt
        +int SegmentID
    }
    Target "1" --> "*" Segment
    Target "1" --> "*" SubmitWindow
    Segment "1" --> "*" Run
    Segment "1" --> "*" Action
```

一个 target 拥有多个合并段，合并段 id 是接收顺序。合并段拥有检查运行、失败证据与动作记录；`SessionID` 是提交它的会话编号，可为空，`FailedAt` 非空表示它自己的检查失败现在成立，`VoidReason`、`VoidReasonDetail` 与 `VoidedAt` 只在作废时写入、之后不变。target 也拥有多个提交窗口，同一时刻至多一个处于 `held`。target 的 `next_base` 指向最后一个未落地合并段，`last_landed_head` 是发现外部改动的基线，`AtCapacity` 是最近一次判断时它是否满员。

### 合并段生命周期

```mermaid
stateDiagram-v2
    [*] --> accepted: train.submit 接收
    accepted --> checking: 资源足够，创建 check request
    accepted --> voided: cancel、urgent 插入、target 缺失或外部变化
    checking --> passed: 检查运行通过
    checking --> failed: 检查运行失败
    checking --> voided: cancel、urgent 插入、分支变化、target 缺失或外部变化
    failed --> voided: cancel、超时、前序作废、urgent 插入、target 缺失或外部变化
    failed --> checking: retry
    failed --> passed: accept
    passed --> landed: 所有未作废的前序合并段已落地并快进
    passed --> voided: cancel、前序作废、urgent 插入、分支变化、target 缺失或外部变化
    landed --> [*]
    voided --> [*]
```

合并段有 `accepted`、`checking`、`passed`、`failed`、`landed`、`voided` 六个状态。`failed` 表示检查失败后等待调用方选择 retry、accept 或 cancel。合并段进入 `landed` 或 `voided` 后结束，`ended` 在同一事务里写入。

### 一次提交与检查

```mermaid
sequenceDiagram
    participant S as 会话
    participant O as train operation
    participant A as target actor
    participant T as 对账 tick
    participant G as 项目 git
    participant GH as GitHub
    participant DB as SQLite
    S->>O: train.status(target)
    O->>DB: 只读事务读快照
    DB-->>O: target_head, next_base, segments
    O-->>S: target_head, next_base, segments
    S->>G: 从 next_base 构建合并段，rebase 工作分支
    S->>GH: push 合并段分支
    S->>O: train.submit(base, head, branch)
    O->>GH: 读 target 与合并段分支 head
    O->>DB: 只读事务读快照并判定
    O->>G: git 线性校验，缺少提交时 fetch
    O->>A: 送交接收任务
    A->>DB: 写事务重读并判定，写 segments、next_base 与事件
    A-->>O: segment_id, state=accepted
    O-->>S: segment_id, state=accepted
    A->>GH: 创建 check request
    loop 每个 tick
        T->>GH: 按 required checks 查询 check-runs、commit statuses 与 workflow runs
        GH-->>T: 状态与结论
        T->>A: 提交检查记录与状态
        A->>DB: 写事务重读后写检查运行记录与事件
    end
    T->>A: 认领落地，提交 land 意图与 unknown_at
    A->>DB: 写事务写 actions（pending）
    T->>GH: 在 actor 之外推送 target（30 秒时限）
    GH-->>T: 推送结果
    T->>A: 记录推送结果
    A->>DB: 写事务更新 segments(landed) 与事件
```

会话构建合并段与服务检查是两段独立的路径；会话经服务端的 `train.status` operation 读取 SQLite 快照，不经过 target actor。`train.submit` 的远端 head 读取、快照判定与 git 线性校验在 operation 中执行，接收任务交给 target actor 在一个写事务里重新判定并写入。服务在构建与检查阶段只读取合并段分支做校验，不修改它；合并段落地后删除分支。target 分支只在检查通过且前序合并段全部落地之后更新。tick 在 actor 之外查询 GitHub 并执行落地推送，落地的认领与记录经 actor 的事务提交，落地状态由这些事务写入。

## 核心数据结构

### 数据表

| 表 | 关键列 | 说明 |
|---|---|---|
| `train_targets` | `repo, target, next_base, last_landed_head, last_cursor, cleaned_event_id, invalid_at, broken_at, broken_head, fix_segment_id, paused, updated, at_capacity` | 每个 target 一行。`repo` 是 `project:<项目编号>`；`next_base` 是最后一个未落地合并段的 head；`last_cursor` 是该 target 最近一条事件的 id，只在进程内使用；`cleaned_event_id` 是该 target 已被清理事件的最大 id，新 target 为 0；`invalid_at` 非空表示远端分支缺失、记录无效；`broken_head` 是断枝打开时的 target head；`fix_segment_id` 是断枝期间最近一次落地的合并段 id，断枝期间没有合并段落地时为空；`at_capacity` 是最近一次判断时是否满员，见“事件” |
| `train_segments` | `id, repo, target, branch, kind, base, head, tag, requested_by, state, check_pr, accepted_at, ended, why, accepted_failure, failed_at, session_id, void_reason, void_reason_detail, voided_at` | 合并段记录。`id` 自增，即接收顺序；`kind` 为 `segment` 或 `urgent`；`why` 是取消或作废请求给出的自由文本原因；`failed_at` 在进入 `failed` 时写入，retry 与 accept 时清空，作废不改变，`train.segment` 的 `failed` 由它得出；`session_id` 是提交它的会话编号，没有会话的 HTTP 提交为空；`void_reason`、`void_reason_detail` 与 `voided_at` 在作废的事务里写入，取值与这一段的 `segment_voided` 相同，未作废时为空，`train.segment` 的 `voided` 由它们得出 |
| `train_runs` | `id, segment_id, github_run_id, run_attempt, url, started, ended, verdict, demand_json` | 每个包含 required check 的检查运行与重跑一行；无关 workflow 的 run 不记录 |
| `train_check_runs` | `id, run_id, check_run_id, name, app_id, conclusion, started, completed` | 每个关联 run 的 check-run 一行，按 `check_run_id` 去重；时间取 GitHub 的时间，用于 job 耗时与慢检查统计 |
| `train_failures` | `id, segment_id, run_id NULL, source, check_name, app_id, context, test, job, conclusion, state, log_url, target_url, evidence` | 失败证据，不判断类别；`run_id` 允许为空以容纳 commit status 失败 |
| `train_actions` | `id, repo, target, kind, intent, result, status, created, finished` | 外部动作的意图与结果。`kind` 取 `create_check_request`、`close_check_request`、`delete_branch`、`land`、`cancel_run`、`rerun_failed_jobs`；`intent` 记录目标标识（如 run id、branch、sha、重跑前 attempt），`result` 记录确认结果 |
| `train_events` | `id, repo, target, at, type, payload, segment_branch, segment_head, segment_session_id, actor_session_id, window_session_id` | 追加写的事件流水，只在进程内读取；后五列是 `payload` 之外另加的内部列，`observe.changes` 不输出，只供 notify 的事件来源读取，见“事件”一节 |
| `train_submit_windows` | `id, repo, target, session_id, tag, requested_by, segments, submitted, state, end_reason, claimed_at, granted_at, expires_at, ended_at, segment_id` | 提交窗口记录。`session_id` 是申请的会话，`segments` 是申请的段数，`submitted` 是已接收的段数；`state` 取 `waiting`、`held` 或 `ended`，`end_reason` 取 `submitted`、`released` 或 `expired`，未结束时为空；`segment_id` 是最近一次接收的合并段，没有接收过时为空；不设外键 |
| `train_target_unavailable` | `id, repo, target, condition, started_at, ended_at` | 项目 target 的不可用区间；`repo` 为 `project:<项目编号>`，`condition` 为 `broken`、`paused` 或 `full`，`ended_at` 为空表示条件仍持续；同一 `(repo, target, condition)` 至多一个开放行；不设外键或级联，不随 target、segment、event、action 清理删除 |

上表是数据库里的表名。本文其余各节提到这些表时省略前缀 `train_`，例如 `segments.ended` 指 `train_segments.ended`。

`segments.ended` 非空当且仅当 `state` 为 `landed` 或 `voided`。未落地合并段按 `id` 升序排列，`targets.next_base` 等于最后一个未落地合并段的 `head`；全部落地时等于 `last_landed_head`。`actions` 的 `status` 为 `pending`、`done` 或 `failed`，恢复时只重新对账 `pending`。

`events.id` 使用 `INTEGER PRIMARY KEY AUTOINCREMENT`，删除旧事件后序列不回退，跨重启有效。追加事件时在同一事务里更新 `targets.last_cursor`；它是进程内按位置读取的最新位置，不出现在任何 operation 应答里。事件清理不修改 `last_cursor`，但在同一事务里推进该 target 的 `cleaned_event_id`；它是进程内按位置读取的 `oldest_supported_cursor`，`since` 小于它时报告位置已过期。notify 的事件来源按 `events.id` 跨 target 读取，仍保留的最早编号取表中最小的 `id`，最新编号取全部 `targets.last_cursor` 的最大值，表里没有事件时最早编号是最新编号加一，见“notify 的事件来源”。

约束与索引：

- `targets` 唯一键 `(repo, target)`。
- `segments` 主键 `id`；对未结束行建部分唯一索引 `(repo, branch) WHERE ended IS NULL`，保证同一分支跨 target 只有一个未落地合并段；普通索引 `(target, state, id)` 与 `(ended)`。
- `runs` 主键 `id`；唯一键 `(github_run_id, run_attempt)`；外键 `segment_id → segments.id ON DELETE CASCADE`；索引 `(segment_id)`、`(started)`、`(ended)`。
- `check_runs` 主键 `id`；唯一键 `(run_id, check_run_id)`；外键 `run_id → runs.id ON DELETE CASCADE`；索引 `(name, completed)`。
- `failures` 的 `run_id` 可为空，外键 `run_id → runs.id ON DELETE CASCADE`；索引 `(run_id)`、`(segment_id)`。
- `actions` 普通索引 `(status, created)`；不设外键，外部动作可以跨合并段。
- `events` 主键 `id` 为 `INTEGER PRIMARY KEY AUTOINCREMENT`；索引 `(target, id)` 与 `(at)`，分别服务按 target 的位置读取与保留期清理；notify 的事件来源按主键顺序读取。
- `submit_windows` 主键 `id`；对 `state='held'` 的行建部分唯一索引 `idx_train_submit_windows_held`，为 `(repo, target) WHERE state = 'held'`，同一 target 同一时刻至多一个持有者；对未结束行建部分唯一索引 `idx_train_submit_windows_open_session`，为 `(repo, target, session_id) WHERE state IN ('waiting', 'held')`，同一会话在同一 target 上至多一个未结束窗口；普通索引 `(repo, target, state, claimed_at, id)` 与 `(repo, ended_at)`；不设外键，`segment_id` 只记录最近一次接收的合并段编号。
- `target_unavailable` 主键 `id`；普通索引 `(repo, target, started_at, id)`；对开放行建部分唯一索引 `(repo, target, condition) WHERE ended_at IS NULL`，同一 target 的 `broken`、`paused`、`full` 可以同时开放；不设外键。
- 连接启用 `foreign_keys=1`（DSN 已包含），清理依靠级联删除子表。迁移只增不改：初始迁移建立全部表与索引，每次结构变化新增一个迁移文件，不写回滚迁移；升级前的备份由 host 模块负责。

### 目标不可用区间

`train_target_unavailable` 由 train 在每个 target 的状态变更事务里维护，reconcile 经 `TargetUnavailableReader` 只读使用，不直接查询这张表。

- 记录条件：只记录有效 target（`invalid_at` 为空）的 `broken`（`broken_at` 非空或 `broken_head` 非空）、`paused`（`paused` 为真）和 `full`（`at_capacity` 为真）。`target_missing`、未登记 target、达到登记上限、资源不足等不开启区间。
- 同一事务：`targetActor.commitWithHooks` 在状态变更和必要的容量重判之后、追加事件之前比较变更前后的 target 行，并在同一个数据库事务里打开或关闭区间；区间与状态、事件的写入要么一起提交，要么一起回滚。转换时刻取本事务最后一条非零事件的时间，没有事件时取容量重判使用的时间，再没有时用时钟当前时间；target 失效时取 `invalid_at`。
- 起点与关闭：有效 target 从没有某条件变为有时打开一条开放行。`broken` 与 `paused` 从有效 target 新开时，起点取本次新开的时间（与开启事件的 `since`、`paused_since` 一致）；`full` 取转换时刻；失效后重新登记的 target 从返回时刻重新开始，不把失效期间并入旧区间。同一条件已有开放行时不重复插入；条件消失时以转换时刻关闭，转换时刻早于起点（时钟回退）时把结束时间钳到起点，不写负长度区间。target 失效（包括 `target_missing`）时关闭全部开放行，失效期间不再打开。
- 重启与清理：区间已持久化，重启、多次 tick 和无状态变化的操作不改变已提交的区间；清理事件、合并段和动作不删除区间。
- 读取：`TargetUnavailableReader` 接口的 `TargetUnavailable(tx, project, target)` 由 `Manager` 实现，只使用调用方传入的事务，按 `repo = project:<项目编号>` 和传入的 target 返回全部区间，按 `started_at`、`id` 升序，开放区间的 `End` 为零值；无记录、项目为 0、空 target 或 target 未登记时返回空切片和空错误，`tx` 为空或数据库出错时返回错误。读取不写库、不访问 GitHub、不触发 target actor。不同条件的重叠区间全部返回，由 reconcile 统一裁剪合并。
- 模块提供：`train.Module` 的 `Provides` 给出 `ManagerService`、`TargetUnavailableReader` 和 `CheckDurationReader`，由同一个 `*Manager` 实现；`ManagerService` 的 `Start`、`Stop`、`Resolve` 方法不变。`train.enabled=false` 时 host 不装配 train 运行时，只保留迁移的 `MigrationModule` 不提供读取者。

### 合并段检查耗时

`CheckDurationReader` 的 `CheckDurations(tx, project, since)` 给出一个项目各合并段第一次检查的用时，dashboard 的统计经它只读使用，不直接查询 `train_runs`。`train_runs` 的一行是 GitHub 一个工作流运行的一次尝试，唯一键为 `(github_run_id, run_attempt)`；重试失败的检查用 `rerun_failed_jobs`，在同一个运行上加一次尝试，不另起运行，写入时不大于 0 的尝试号记为 1。

- 第一次检查：合并段 `run_attempt` 为 1 的全部 `train_runs` 行。人在 GitHub 上整体重跑得到的更大的尝试号同样不计入。
- 返回条件：第一次检查的全部运行都有 `started` 和 `ended`，且没有结论为 `cancelled` 的运行，并且 `Ended` 不早于 `since`。有运行没结束、缺开始或结束时刻、或结论为 `cancelled` 的合并段不返回：作废的合并段会取消还在跑的运行，耗时偏短。合并段的状态（落地、作废、失败）和其余结论不限。
- 值：`CheckDuration` 的 `Segment` 是 `train_segments.id`，`Started` 是第一次检查各运行最早的 `started`，`Ended` 是最晚的 `ended`，都是 UTC。SQLite 的 `MIN`、`MAX` 会丢掉时间列的类型，按行读出后在 Go 里聚合。
- 范围与顺序：按 `repo = project:<项目编号>` 取这个项目全部 target 的合并段；`Ended` 没有上界，晚于查询时刻的也返回；按 `Ended`、`Segment` 升序。
- 失败与边界：项目为 0 或没有记录时返回空切片和空错误，`tx` 为空或数据库出错时返回错误。读取只使用调用方传入的事务，不写库、不访问 GitHub、不触发 target actor。
- 保留：清理历史时删合并段，`train_runs` 随之级联删除；历史保留期缺省 90 天、最短 30 天，覆盖本机 30 个日历日的统计窗口。

### 状态一览

| 状态 | 一句话含义 | 服务在做什么 | 直觉画面 |
|---|---|---|---|
| 已接收 | 通过了线性校验，等待检查资源。 | 按接受顺序与资源可用量决定何时启动检查。 | 合并段已挂上合并列车，等待检测。 |
| 检查中 | 检查运行在跑或等待 GitHub 返回。 | 轮询 check-runs 与 workflow runs，写检查运行记录。 | 合并段停在检测线上。 |
| 已通过 | 检查通过，等待前序合并段落地。 | 等待前序落地，检查 target 基线。 | 检测合格，排队等发车。 |
| 已失败 | 检查失败，等待调用方选择 retry、accept 或 cancel。 | 收集失败证据并暂停该合并段。 | 检测亮红灯，等待判定。 |
| 已落地 | target 已快进到合并段头。 | 清理 check request 与合并段分支。 | 合并段已并入干线。 |
| 已作废 | 合并段已放弃。 | 后续合并段一并作废，下一基点回退。 | 合并段退回编组区。 |

## 核心算法与流程

### 走查

初始状态：target `main` 的 head 为 `T0`，下一基点为 `T0`，没有未落地合并段。

1. 会话 A 调用 `train.status`，得到 `target_head=T0`、`next_base=T0`。
2. 会话 A 从 `T0` 构建合并段分支，把工作分支 rebase 到 `T0`，推送，得到 head `A1`。
3. 会话 A 调用 `train.submit(target=main, branch=segment/a, base=T0, head=A1)`。服务校验通过，写入合并段 1，状态 `accepted`，`next_base=A1`，事件 `segment_accepted`。
4. 会话 B 在 A 提交后查询 `train.status`，得到 `next_base=A1`。B 从 `A1` 构建合并段，head 为 `B1`，提交。服务接收合并段 2，`next_base=B1`。
5. 资源足够，合并段 1 启动检查，状态 `checking`，创建 check request。
6. 检查通过，合并段 1 状态 `passed`。target head 仍为 `T0`，等于合并段 1 的 base，服务用 `sha=A1`、`force=false` 更新 target，合并段 1 状态 `landed`，事件 `segment_landed`。
7. 合并段 2 的检查通过，target head 为 `A1`，等于它的 base，服务更新 target 到 `B1`，合并段 2 状态 `landed`，事件 `segment_landed`。

并发冲突：会话 B 若在 A 提交前查询到 `next_base=T0`，提交 `base=T0` 的合并段。A 先接收后，B 的提交返回 409，带 `next_base=A1`。B 基于 `A1` 重新构建 head `B2`，再次提交，服务接收。

### 一个 tick

作废一个已有检查运行的合并段统一包含三步：经 `github.CancelRun` 停止它的检查运行，经 `github.CloseCheckRequest` 关闭它的 check request，然后把状态改为 `voided`、写 `ended` 与 `void_reason`、`void_reason_detail`、`voided_at`，并追加 `segment_voided` 事件；三列取这条事件的 `reason`、`reason_detail` 与事务时间，任何作废路径都在同一个事务里写它们。`CancelRun` 以 workflow run 为单位，同 run 内不属于 required check 的 job 也随运行停止；服务只取消关联到该合并段的 run，不取消无关 workflow 的 run。尚未启动检查的合并段没有前两步。作废不删除分支，作废合并段的分支由调用方删除。作废之后 10 分钟内才出现的 run 由 run 跟踪循环取消，见“判定之后的检查运行”。

tick 取得 target 的工作锁后按固定顺序执行，每次写入是 actor 的一个事务：

1. 记下读取开始时间后读远端 target head。target 分支不存在时写入 `targets.invalid_at`，按统一作废清理作废所有未落地合并段（`reason=target_missing`），释放全部资源预约，追加 `target_missing` 事件，停止后续步骤。第一个未落地合并段是 `passed` 且存在 pending `land` 意图时，该段称为落地结果未定。tick 先在写事务之外读取 target 行、第一个未落地合并段与该 `land` 意图；需要判断祖先关系时也在事务之外完成，优先使用本地 `git merge-base --is-ancestor`，缺少本地对象或出错时调用 `github.CompareCommits`，总时限 15 秒。随后开写事务，重新读取这三项并取事务内的时间；段的 id 与 `head`、意图的 id 与 `unknown_at`、`last_landed_head` 中任何一项与判断祖先关系时不同，本轮不写数据、返回无错误，下一轮重新判断。写事务内不运行 git，也不访问 GitHub。按读到的 head 处理：

   | 读到的 target head | 处理 |
   |---|---|
   | 等于第一个未落地且 `passed` 的合并段的 head，不论有没有意图、是否暂停 | 在同一个事务里写 `target_head` 并记 `landed`，复用 `completeLandingTx`，然后继续本轮；没有意图但 head 恰好等于该段 head 时同样处理 |
   | 等于 `last_landed_head`，有落地结果未定的合并段 | 读取开始时间距 `unknown_at` 满 45 秒时把意图记为 `failed`、`error_kind=unconfirmed`，本轮落地阶段可以重新写意图再推；不满时意图保持 pending，本轮落地阶段沿用它再推一次 |
   | 其他值，没有落地结果未定的合并段 | 按外部直接改动处理：作废所有未落地合并段，每段追加 `segment_voided`、`reason=target_changed`，`next_base` 与 `last_landed_head` 设为新的 target head，事件 `target_changed_externally` |
   | 其他值，且包含段的 head | 在同一个事务里先记 `landed`，再按外部改动处理；`target_changed_externally` 的 `previous_head` 是段的 head，`voided_segments` 不含该段 |
   | 其他值，且与段的 head 分叉 | 意图记 `failed`、`error_kind=unconfirmed`，按外部改动处理 |
   | 其他值，是段的 head 的祖先，或者判断不了 | 不满 45 秒时本轮到此结束，返回无错误并写 WARN；满 45 秒时意图记 `failed`、`error_kind=unconfirmed`，按外部改动处理并写 WARN |

   读取得到的 `observed_at` 与传给后续阶段的 `tickState` 的 `At`、`ObservedAt` 都用读 target head 的开始时间；写入 `observed_at` 时只增不减，已有的值更晚就保留。事件的 `at`、作废时间与落地写入的 `observed_at` 用事务内的时间；`failure-timeout` 与提交窗口到期的比较使用本轮读取开始时间。一个事务里写多个事件时使用同一个事务内的时间，顺序为 `segment_landed`、`segment_voided`、`target_changed_externally`、`target_capacity_available`。记 `landed` 后释放资源预约并唤醒清理动作。
2. 对每节未落地合并段查远端分支 head。分支不存在或与记录的 `head` 不同时，作废该合并段与后续合并段；该段 `reason=branch_changed`，后续段 `reason=superseded`；`next_base` 回退，每段追加 `segment_voided`。落地结果未定的合并段遇到分支不存在或 head 不符时，本轮既不作废也不推送，继续检查后面的合并段；意图结束后按 `branch_changed` 作废。
3. 对 `checking` 合并段按 required checks 身份查询 check request head 的 check-runs、commit statuses 与 workflow runs，只把 required check 及其所属 run、check-run 记录与 job 写入检查运行记录与 `check_runs` 表；`All=true` 时取全部检查。每个首次观察到的 required workflow run 或新 attempt 追加一条 `run_started` 事件。检查轮询提交观察时，若对应 run 行在库里已经有 `ended` 且这次观察没有结束它，就不再为该 run 所属 check suite 插入或更新 `check_runs` 行；任何后续观察都不能把 `completed` 已有值的行改回未完成。
4. 判定检查运行。任一 required check 尚未完成时保持 `checking`；全部完成后，全部通过则 `passed`，任一失败则 `failed` 并写入失败证据，追加 `segment_failed` 事件。
5. 处理失败动作：`failed` 合并段等待调用方选择 retry、accept 或 cancel；超过 `failure-timeout` 时按上文的作废清理作废该段与所有后续合并段，每段 `reason=timeout`，下一基点回退。
6. 持有窗口到期：这个 target 的 `held` 提交窗口的 `expires_at` 不晚于本轮读取开始时间时，按“结束和交接”以 `expired` 结束并交给下一个排队的会话；`expires_at` 晚于读取开始时间的不变，没有持有窗口时不做。
7. 落地队首的 `passed` 合并段，分认领、推送、记录三步。target 暂停时不落地。认领是一次 actor 提交，重新检查落地条件并写入或沿用 `land` 意图与事务内的 `unknown_at`；推送在 actor 之外，在推送时限内以 `force=false` 更新 ref；记录是另一次 actor 提交，按“落地”一节的规则写入推送结果。认领与记录两次提交在 actor 里。结果为未知时意图保持 pending，本轮不报错。成功后写 `landed`，清理资源，更新 `next_base` 与 `last_landed_head`；若 target 处于断枝，同时把 `fix_segment_id` 设为该合并段 id。
8. 检查 target head 自身的 completed checks。失败时直接进入断枝，写入 `targets.broken_at`、`broken_head` 与失败详情，清除 `fix_segment_id`，暂停接收，追加 `target_breakage_opened` 事件；target head 已从 `broken_head` 前进且新 head 的 required checks 全部完成并通过时关闭断枝，`fixed_by` 的 `head` 取该 target head，`segment_id` 取最近落地段 `fix_segment_id`，断枝期间没有合并段落地时为 0，追加 `target_breakage_closed` 事件并清除 `broken_head` 与 `fix_segment_id`。
9. 调度检查：把待启动的 `accepted` 合并段提交给资源仲裁者；target 暂停时全部等待，target 断枝时只有 `kind=urgent` 的合并段参与准入，普通合并段等待断枝恢复。仲裁者按项目级容量与预约放行，被放行的段启动检查并改为 `checking`，未被放行的段保持 `accepted` 并记录资源阻塞。接收合并段之后单独执行这一步；恢复 target、接受合并段和取消合并段之后不执行。单独执行时只使用已记录的 target 状态与容量快照，不执行第 1、2、8 步；外部改动、分支变化或断枝在 tick 观察到之前，合并段可能先启动一次检查；断枝打开后，已在检查的普通合并段仍继续检查与落地。

   启动检查时排入的 `create_check_request` 意图带检查请求的标题和正文。标题是清理后的 `tag`、一个空格和 `Check merge segment <branch>`；`tag` 清理后为空时，标题只有 `Check merge segment <branch>`。清理把 `tag` 里的控制字符换成空格，连续空白并成一个空格，去掉首尾空白；清理后的 `tag` 超过 64 字节时截短，结果含 `…` 在内不超过 64 字节并以 `…` 结尾；整个标题超过 256 字节时从末尾截到不超过 256 字节；截断都落在 UTF-8 字符边界上。正文第一行是 `Check request for merge segment <id>: <base>..<head> targeting <target>`；清理后的 `tag` 逐字为 `#N`（`N` 是正整数）时，另起一行 `Issue: #N`，其余情况正文只有第一行。正文不原样放入 `tag`，也不写 `Closes #N` 一类关闭关键词：GitHub 识别正文里的 `Fixes #5` 一类关闭关键词，`tag` 原样进入正文可能在落地时关掉 issue；标题不识别关闭关键词，所以标题照旧带 `tag`。`tag` 仍是不透明字符串，服务只判断清理后是否逐字为 `#N`，不要求它是 issue 号。只有新排入的意图按这个规则生成标题和正文，已排入的意图和已开的检查请求不改。
10. 各步的写入分别在事务中提交，追加事件并刷新观测快照。
11. 轮末清理：不属于第一个未落地且 `passed` 的合并段的 pending `land` 意图，段已 `landed` 的记 `done`，其余记 `failed`、`error_kind=segment-ended`；无法解析的意图同样记 `failed`、`segment-ended`。作废合并段时已在同一个事务里结束该段的 `land` 意图。

每次 tick 从取得工作锁到结束的耗时记录到进程内直方图 `devflow_tick_duration_seconds`，标签为 `target`。

### 线性校验

`train.submit` 在接收前执行：

1. 普通模式下 `base` 等于 `targets.next_base`；urgent 模式下 `base` 是 target head 或某个未落地合并段的 head。
2. 远端 `branch` 的 head 等于请求的 `head`。
3. `git merge-base --is-ancestor <base> <head>` 成立。
4. `git rev-list --merges <base>..<head>` 为空，路径上没有 merge commit。
5. 同一 `branch` 没有未落地合并段。

服务只读取远端分支并做图关系判断，不修改合并段内容。远端 head 与线性关系在 target actor 之外校验；校验期间同一 target 的暂停、取消与其他提交不再等待。接收时 target actor 在一个写事务里重新读取并检查下一基点、容量、暂停、断枝与同名分支，通过后在同一事务里写入合并段、下一基点与事件。校验期间下一基点已变的提交返回 409 `base is stale`，应答带新的 `next_base` 与 `current_target_head`。

### 检查判定

服务读取 target 分支的 branch protection 与 rulesets，取两者 required status checks 的并集；来源返回 404，或返回 403 且消息精确匹配 GitHub 套餐不可用文案时，视为该来源未声明。没有保护规则时，check request 上的所有检查都算必须通过。

合并段的检查读取 check request head 上的检查。`All=true` 时 `CheckRuns` 以空过滤读取 head 上的全部 check-run；声明了 required checks 时，`CheckRuns` 同样以空过滤读取全部 check-run，服务先按本段 required checks 的 context 与 app 身份保留候选，再按检查请求分支过滤，最后取每个身份最新一条。整次判定的 `CheckRuns` 读取由按身份逐个请求变为一次全量读取，多页时按页请求；超过 `maxCheckRunsPerCommit` 时沿用全量读取的错误。`CommitStatuses` 只取未绑定 app 的 required check 的 context，没有这类检查且 `All=true` 不成立时不调用。`WorkflowRuns` 按 head 与候选 check-run 的 `CheckSuiteID` 过滤，不按 pull request 或事件名限定，结果用于确认每个 check suite 的 `HeadBranch` 并作为检查运行观察的来源；合并段有非空检查请求分支且存在候选 check-run 时，每次判定读取一次并复用，即使 commit status 时间更新也不跳过，没有候选 check-run 时不调用。绑定 app 的 required check 只由 `AppID` 相同的 check-run 满足；未绑定 app 的 required check 可由同名 commit status 满足，同一 context 取 `CreatedAt` 最新一条，与 check-run 比较时只使用本分支保留下来的 check-run；没有保护规则时 commit status 也计入必须通过的检查。

合并段判定在分支过滤完成后才做最新检查选择、commit status 覆盖比较、outcomes 与失败证据。判定采用所属 check suite 的 workflow run `HeadBranch` 等于检查请求分支的 check-run，也采用没有关联 workflow run 或所属运行 `HeadBranch` 为空的 check-run；同一 head 上其他分支的 check suite 的 check-run 在判定前剔除，不参与判定，不写入检查运行记录，不进入失败证据，其 workflow run 与 job 也不进入观察记录或待完成运行。分支归属优先于 pull request 关联：`HeadBranch` 等于检查请求分支的运行即使 `PullRequests` 列表不含当前检查请求也保留并观察，`PullRequests` 只在 `HeadBranch` 为空时作为回退条件；这类同分支运行的 `RunJobs` 可能多读取一次。检查请求上无关 workflow 产生的 check-run、commit status、run 与 job 不参与判定，不写入检查运行记录，不进入失败证据，服务也不重跑或取消它们。失败证据只取 required check 对应的失败检查与 job；同一个 run 内的其他 job 不写入证据。`WorkflowRuns` 请求失败时判定返回错误，本轮保持原状态。

`All=true` 时，判定还要求关联的 workflow run 全部 `completed`。任一关联 workflow run 的 `status` 不是 `completed`（如 `queued`、`in_progress`、`waiting`）时保持 `checking`，即使已出现的 check-run 与 commit status 全部成功；未完成的 workflow run 计入待完成检查数与待完成名称，名称取 workflow run 名，为空时取 `workflow run <id>`，同一 workflow run 只计一次。关联 workflow run 全部 `completed` 后按全部 check-run 与 commit status 判定，全部成功为 `passed`，任一失败为 `failed`；workflow run 的 `conclusion` 不参与判定，check-run 的结论按原有规则处理。声明了 required checks 时只看必需的检查，必需检查全部完成并成功即 `passed`，不等待同一 workflow run 中的其他作业。这条规则处理 GitHub 按作业依赖延迟创建 check-run 的情况：先完成的作业已产生成功 check-run，依赖它的作业的 check-run 稍后才会出现，期间只有关联 workflow run 的未完成状态表明检查尚未齐全。

target head 的检查采用相同的身份规则。声明了 required checks 时 `CheckRuns` 按每个 required check 的身份查询 `filter=latest`，按身份判定，不因触发事件排除；检查运行的 job 与失败证据只映射到 `push` 事件触发的 run。没有保护规则（`All=true`）时，只保留由 `push` 事件 run 的 check suite 关联的 check-run，加上该 commit 上的全部 commit status；`schedule`、`workflow_dispatch`、`release` 等其他事件的 run 及其 check-run 不参与断枝判定。项目在 target 上运行的其他 push workflow 仍在这份全量集合中；项目要排除它们，需要在分支保护或 ruleset 声明 required checks。非 Actions app 的 check-run 没有 workflow run，在 `All=true` 时不归入 push 触发集合；声明为 required check 时按身份参与判定。pending 或 in_progress 不改变断枝状态，只有 completed 失败才开断枝。`All=true` 时关联的 push workflow run 未完成时判定保持 `checking`，不开也不关断枝，全部 `completed` 后再按全部检查判定；声明了 required checks 时只看必需的检查，不等待同一 workflow run 中的其他作业。target head 同样按这条规则处理 GitHub 按作业依赖延迟创建 check-run 的情况。

全部 required check 完成，且 `All=true` 时关联 workflow run 也全部 `completed` 后，才判定：全部通过时合并段 `passed`，任一失败进入 `failed`，仍有未完成时保持 `checking`（REQ-checking-003）。超时由项目 workflow 的 `timeout-minutes` 决定，GitHub 返回 `timed_out`，服务按失败处理。

### 判定之后的检查运行

检查判定之后仍有两件事要由项目级 run 跟踪循环完成：补记判定之后才结束的 run 的结束时间，取消段作废之后才出现的 run。循环是项目级的，一个服务一个，所有 target 共用；它不放进 tick，因为 tick 里的请求会推迟判定与落地，而周期 tick 在一个协程里逐个处理 target，一个请求变慢会推迟所有 target。循环在 actor 之外访问 GitHub，写入时经 actor 提交一次，在事务里重新检查它依赖的行；取得 actor 只用 `actorByTarget`，不用 `ensureActor`，没有 actor 时跳过这一项，不做查询也不读取 GitHub。到期表与下次查询时间只放在进程内存里，不写数据库。

run 跟踪循环按下面的期限与间隔查询：

| 名称 | 取值 | 从什么时候算起 |
|---|---|---|
| 跟踪期限 | 24 小时 | run 的 `started`；它为空时用段的 `accepted_at` |
| 跟踪间隔 | run 已开始时长的十分之一，最短是 `train.poll-interval`，最长是 10 分钟；`train.poll-interval` 大于 10 分钟时取 `train.poll-interval` | 上一次查询 |
| 查找期限 | 10 分钟 | 段的 `ended` |
| 查找间隔 | 1 分钟；`train.poll-interval` 更大时取 `train.poll-interval` | 段的 `ended`：按间隔对齐，超过查找期限时截到期限，期限之后不再查找 |
| 每轮上限 | 5 项 | 一个 run 的一次查询算一项，一个作废段的一次查找算一项 |

run 跟踪的候选是 `ended` 为空、所属段属于本项目且 target 已登记并有效、在跟踪期限之内，并且段的状态不是 `checking` 或同一 `github_run_id` 已有更大的 `run_attempt` 的 `runs` 行。每一轮把新出现的候选立即排期，到期项按到期时间升序最多取 5 项。run 项每处理一项不论结果都从处理完的时间起按跟踪间隔重新排期；作废段项按段 `ended` 对齐到查找间隔，首轮之后的下一次查找可能不足一个查找间隔，下一次对齐点超过查找期限时截到期限，期限之后不再查找。循环读取每个 attempt 的当前状态，读到 attempt 已结束时在事务里重新读取该行，`ended` 仍为空才写入结束时间、判定与结论，并追加一条 `run_finished`；`failed_jobs` 与 `failed_tests` 取该行已有值，不再读取 job 与日志。一个 attempt 的结束是事实，段这时回到 `checking` 也照样补记。读不到 actor 或提交返回 actor 已停止时重新排期，不写日志；`not-found` 在本进程内不再查询并写 INFO；其他错误写 WARN 并结束本轮，未处理的项下一轮再处理。`run_started` 与 `run_finished` 的含义仍是观察到 run 开始与 attempt 完成，与段是否已经结束无关，载荷不变。

处理 run 项时先确认目标有 actor；没有 actor 时静默重新排期，不查询 `check_runs`，也不读取 GitHub。有 actor 且 attempt 已结束时，run 跟踪先用只读查询查看这条 run 的 `check_runs` 行有没有 `completed` 为空的行。没有这样的行时不读取 GitHub 的 check-run，行为与上面相同；有未完成的行且 `HeadSHA` 非空时，按 `HeadSHA` 不带过滤读取该提交的全部 check-run。读取失败（包括 `not-found`）时写 WARN `train run follow-up failed`，重新排期，不提交 run 结束，下一轮重试；这里的 `not-found` 按读取失败重试，不套用 run 查询的停止规则；`HeadSHA` 为空时跳过这次读取，未完成行保持原状，run 结束照常补记。在补记 run 结束的同一个事务里，重读该 run 行，`ended` 非空时不动该行；随后对本 run 的 `check_runs` 行中 `completed` 为空的行按 `check_run_id` 匹配刚读到的 check-run：找到且该项已 `completed` 并有 `completed_at` 时，只用 GitHub 的 `status`、`conclusion`、`started_at`、`completed_at` 更新该行的 `state`、`conclusion`、`started`、`completed`，保留原有 `name`、`app_id`、`run_id`、`segment_id`；匹配到但还没 `completed` 或 `completed_at` 为空时，不写这一行，也不在本轮补记 run 结束，重新排期，下一轮重新读取后再判断，期限到点仍等不到终态则按现有期限规则不再跟踪；找不到时保持原状；已经完成的行不动。补全这些行不写事件，也不插入 GitHub 返回而库里没有的 check-run；补记只更新本次 run 的已有行，不修补其他 run 遗留的未完成行。更新检查行后再按现有逻辑写 run 的结束、判定与 `run_finished`。检查轮询提交较晚的观察时遵守同一不变量：已结束 run 的后续观察不插入未完成行，也不把 `completed` 已有值的行改回未完成。

跟踪一个 run 的请求数，按默认的 20 秒轮询间隔计算，每次查询是一个请求。attempt 已结束且这条 run 有 `completed` 为空的 `check_runs` 行、`HeadSHA` 非空时，每个处理该 run 的到期轮次各读取一次该提交的 check-run，直到补记成功或跟踪期限到点；没有未完成的行时不发这个请求。下表中的请求数只计 attempt 查询：

| run 开始 1 分钟后段被判定，run 的总时长 | 请求数 | 结束之后最多多久被记录 |
|---|---|---|
| 10 分钟 | 16 | 1 分钟 |
| 30 分钟 | 27 | 3 分钟 |
| 2 小时 | 41 | 10 分钟 |
| 6 小时 | 65 | 10 分钟 |
| 一直不结束 | 24 小时内约 175 个，之后为零 | 不记录 |

跟踪期限取 24 小时，因为 GitHub 托管的 job 最长执行 6 小时，自托管的 job 最多排队 24 小时，而一个 run 最长可以存在 35 天。满 24 小时仍没有结束的 run 不再查询，写一条 WARN，带 `segment_id`、`run_id` 与 attempt，`ended` 保持为空，不计入报告；首次扫描时就已过期的 run 也写这条 WARN，每个进程里每个 run 在候选集合中最多写一条，run 离开候选集合后清除记录。服务停机超过 24 小时，期间结束的 run 不再补记；升级之前留下的、开始超过 24 小时的记录也不补记。

作废段的查找同时满足下面的条件：状态是 `voided`，在查找期限之内，target 已登记而且有效；有过检查请求，即 `check_pr` 非空，或有一个 `created` 不早于段 `ended` 的 `close_check_request` 动作且意图里的 `segment_id` 是它，后一种对应作废时检查请求正在创建、`check_pr` 没有写入；同一项目里没有 id 更大、分支和 `head` 都相同的段，不论那个段的 target 与状态，有的话新出现的 run 分不清属于哪一个。查找与 run 的查询共用一张到期表、同一个每轮上限和同一张错误处理表。查找期限是段 `ended` 后 10 分钟，到点的那一轮仍可查找，期限之后不再查找这个段。

处理一个作废段时，先按 `head` 与 `pull_request` 事件查询 workflow run，留下 `HeadBranch` 等于段的分支、尚未结束且 `(ID, attempt)` 在 `runs` 表里没有记录的 run，`attempt` 小于 1 时按 1 处理。没有这样的 run 时重新排期。随后读取 target 的 required checks 与段 head 的 check-runs，过滤方式与检查判定相同，只留下 `CheckSuiteID` 与某个返回的 check-run 相同的 run；没有时重新排期。最后在一个事务里重新检查段、target、上面没有新段的条件与每个 run 是否已有记录，对仍然符合的 run 插入 `runs` 行，`verdict` 是 `other`，`demand_json` 是 `{}`，追加一条 `run_started`；同一 `run_id` 在该段下已有处于 `pending` 的 `cancel_run` 动作时不再写第二条；`done` 或 `failed` 的旧动作不阻止写新动作。写新动作时意图与作废动作相同，并唤醒动作执行器；提交后对每条新动作写一条 INFO，带 `segment_id` 与 `run_id`。找到 run 之后查找继续到期限为止，同一个段可能还有别的 run 或新的 attempt；新插入的行由 run 跟踪补记结束。

查找只取 `pull_request` 事件，因为 push 等其他事件触发的 run 不是服务启动的检查。同一个提交可能已经出现在 target 上，target 的 push run 有相同的 head 与同名检查，取消它会让 target 进入断枝；段的分支上若配置了 push 触发的 workflow，它也不是服务启动的检查。查找按 `HeadBranch` 与段的分支关联，不按 pull request 编号过滤，也不看 `PullRequests`，因为检查请求在作废时已经关闭，而 `pull_requests` 可能只列出仍然打开的 pull request。

tick 读到的新 run 在写入之前段被作废时，tick 的提交看到段已结束或不再处于 `checking`，丢弃这一轮结果，随后由查找取消这个 run。tick 不覆盖已经结束的 run：它在提交事务里重新读取同一个 attempt 的行，库里已有 `ended` 而刚读到的 run 还没有结束时，保留库里的 `ended`、`verdict` 与 `conclusion`，其他列照常更新，不产生事件；两边都已结束时与原来相同。反过来不需要额外处理，补记只更新 `ended` 为空的行。

所有的读取都是条件请求，没有变化时 GitHub 返回 304，不消耗主配额，只消耗服务自己的令牌桶。查找一个作废段在 10 分钟内最多 11 次；没有新 run 时每次一个请求，有新 run 时另外读取 target 的 required checks 与段 head 的 check-run，一般是 2 个请求加上每个 required check 一个。整个服务每小时最多处理 900 项，令牌桶每小时补充 4000 个。

已接受的限制：required check 的 job 要等别的 job 完成才创建时，作废之后服务在它出现之前认不出这个 run，也不取消它。

### 资源调度

每个项目只有一个资源仲裁者，由 train 模块的一个 goroutine 持有；同一项目的全部 target actor 共用它。target actor 不再各自按快照放行检查，而是把待启动的 `accepted` 合并段提交给仲裁者，由仲裁者串行决定哪些段启动检查。

容量快照由轮询器每个轮询周期读取一次，所有 target 共用。self-hosted 的在线数与 busy 来自 `GET /repos/{owner}/{repo}/actions/runners`，`self-hosted-labels` 可选过滤；hosted 的并发上限来自 `max-concurrent-jobs`，`in_progress` 来自仓库内 queued 与 in_progress 的 job 数；未配置上限时 `available` 为 `null`，仲裁者不因 hosted 容量阻塞，由 GitHub 自行排队。

仲裁者维护内存中的预约表，每条预约含 `target`、`segment_id`、`pool`、`demand`、`state`、`run_id`、`created_at`。`pool` 为 `hosted` 或 self-hosted label；`state` 为 `pending` 或 `visible`。检查获准时写 `pending` 预约；只有对应 job 真正出现在该 pool 的 GitHub 占用计数中时才转为 `visible`：hosted job 出现在 queued 或 in_progress 计数中，self-hosted job 达到 in_progress 且所在 runner 的 busy 计数已包含它；仅 run 或 check-run 可见不构成转换。检查结束、取消、作废、启动检查失败、非法意图或 `create_check_request` 永久失败回退为 `accepted`，以及 `create_check_request` 在已不活跃合并段上完成查找时删除预约：查到 open pull request 经 `finalizeCreatedCheckRequest` 释放，未查到或查找失败经现有释放检查释放。活跃合并段上的 `create_check_request` 瞬时失败或缺少 GitHub 客户端，以及非法意图或永久失败回退未成功时保留预约；已不活跃合并段缺少 GitHub 客户端时也保持 `pending` 并保留预约。`create_check_request` 动作的执行器在释放预约前，在 actor 的提交里重新读取合并段：段仍在 `checking`，或是等待启动的 `accepted` 且本次提交没有改动它，不释放；段不存在、已经结束、为 `passed` 或 `failed`，或本次提交把它从 `checking` 退回 `accepted`，释放。`pending` 超过 3 个轮询周期仍不可见时标记为待对账并保持占用，`pending` 与 `available` 的计算不变；tick 对账时只处理仍然存在的预约：对应合并段存在、未结束且为 `checking` 或 `accepted` 时恢复为等价 `pending` 预约并刷新过期窗口，否则释放，读取候选后已经释放的预约不再重建。对账期间 job 出现在快照中时，该预约只从 `pending` 转为 `visible`，或在缺失时由检查运行观察重建为 `visible`，不重复扣减或重复计入。服务重启时从全部 `checking` 合并段与 `runs` 重建预约，GitHub 快照已包含的 job 记为 `visible`，其余记为 `pending`。

有效占用按 pool 计算，`pending` 只计 GitHub 快照尚未反映的本服务预约，`visible` 已包含在 `busy` 或 `in_progress` 中，不重复扣减：

```
self-hosted: capacity[label] = online[label]
             effective_busy[label] = busy[label] + pending[label]
             available[label] = online[label] - busy[label] - pending[label]
hosted:      effective_usage = in_progress + pending[hosted]
             available = max-concurrent-jobs - in_progress - pending[hosted]
fits(segment) = 对每个需要的 pool，demand <= available
```

快照本身的占用已超过上限时，`available` 仍按上述公式计算，可为负；待对账预约沿用的占用计入不改变该口径。

`demand` 是最近一次同 target 检查运行实际使用的 job 数，按 pool 分别记录。每个 self-hosted job 的 label 集合必须恰好命中一个已配置 pool；命中多个或一个都不命中时不启动该段，`blocked_detail` 记为 `pool_conflict`。仲裁者在读取 Runners 时若发现同一 online runner 同时带有多个已配置 pool 的 label，同样按配置冲突阻断该 pool 的调度并记录错误，避免同一物理 runner 被多个 pool 重复计入容量。首次运行每个需要的 pool 按 1 估算。

准入顺序由仲裁者对全部 target 的候选段统一排序：urgent 段优先，其次按 `accepted_at` 升序，再按 target 名与 segment id 升序。仲裁者逐个尝试 `fits`，满足则写预约并通知 target actor 启动检查，不满足则跳过该段继续尝试后面的段；不要求同一个 target 中前面的合并段先检查，落地仍按 `id` 顺序。未被放行的段保持 `accepted`，`blocked_by=resources`，`blocked_detail` 给出 `pool`、`demand` 与 `available`。启动检查失败或 `create_check_request` 永久失败并成功回退时释放预约；调度只在仲裁者中发生，其他状态转换仍由各 target actor 串行处理。

### 落地

前置条件：合并段为 `passed`，所有 id 更小且未作废的合并段都已 `landed`，target head 等于合并段 base。落地分认领、推送、记录三步，全程持有该 target 的工作锁：

1. 认领（claim）。一次 actor 提交。先取得 GitHub 客户端，客户端缺失时返回错误且不写意图。在同一个事务里重新检查全部条件：target 行存在、没有失效、没有暂停；第一个未落地段为 `passed`；target head 等于该段 `base`（`target_head` 为空时用 `last_landed_head`）；没有更早的未落地段阻塞；该段不在本轮看到分支已变的段集合中。`tickState` 的其他字段不作为判断依据。任一条件不满足时不写数据，返回无错误，落地阶段结束。条件满足时写入或沿用 pending 的 `land` 意图：没有 pending 意图时新写一个，`unknown_at` 取事务内的时间，`PrevUnknownAt` 为空；已有 pending 意图时沿用，`unknown_at` 改为事务内的时间，改之前的 `unknown_at` 作为 `PrevUnknownAt` 交给记录步骤，旧意图没有 `unknown_at` 时用 `created` 代替。`Base` 与 `Head` 取自事务里读到的合并段。一轮 tick 最多认领一次。
2. 推送（push）。在 actor 之外，用 tick 的上下文派生 30 秒时限，调用一次 `UpdateRef`：`PATCH /repos/{owner}/{repo}/git/refs/heads/{target}`，`sha` 为合并段 head，`force=false`。时限从认领提交之后开始算。最后一次尝试结果未知时，`UpdateRef` 在剩余时间内读一次分支 head，等于推送的 `sha` 时返回成功。停机时服务上下文先取消，推送立即中断，得到裸的上下文错误，按结果未知处理。认领与推送之间不持有数据库连接、仲裁者的锁与 `scheduleMu`。
3. 记录（record）。另一次 actor 提交，使用不可取消的上下文，停机或调用方离开时已经得到的结果也写入。除结果未知外，先在事务里重新读取意图与合并段；意图不是 pending，或合并段不是未结束的 `passed` 时，不写数据并返回错误。推送结果按下表写入；只有 `*github.Error` 且 `MayHaveSucceeded` 为假才算确定失败，裸的上下文错误和其他错误都按未知处理。确定失败都以此前没有结果未知的尝试为前提；此前有结果未知的尝试时，把 `unknown_at` 恢复为 `PrevUnknownAt`，意图保持 pending。冲突不阻止以后的落地：下一轮先核实 target head，已被推进的按外部改动处理，回到 `base` 的重新推送。记录的提交失败时返回错误，意图保持 pending，`unknown_at` 是本次认领的时间，下一轮 tick 按结果未定的落地核实。成功写入之后释放资源预约并唤醒动作执行器。

   取消、暂停、取消后续段、恢复、重试、接受、普通提交与 urgent 提交和落地的先后关系：

   | 操作提交的时刻 | 结果 |
   |---|---|
   | 认领之前 | 操作生效；认领发现条件不满足，不推送 |
   | 认领之后、记录之前 | 取消该段，或用 urgent 提交作废该段，立即返回 409，带 `landing_segment_id`；暂停立即生效，应答带 `landing_segment_id`；取消后面的段、恢复、重试、接受与普通提交照常生效 |
   | 记录之后 | 已落地则取消返回 `segment already landed`；推送确定失败则照常作废 |

   外部推送与落地同时发生时，`force=false` 使 GitHub 拒绝非快进更新，服务不覆盖外部提交。

   推送结果按下表写入：

   | 结果 | 写入 | tick 的返回 |
   |---|---|---|
   | 成功 | 在事务里把合并段改为 `landed`，写 `ended`，更新 `last_landed_head`；队列为空时 `next_base` 等于 `last_landed_head`，否则保持最后一个未作废合并段的 head；追加事件，关闭 check request、删除合并段分支，写 `actions` 结果 | 无错误 |
   | 结果未知 | 不提交，意图保持 pending，写一条 WARN | 无错误 |
   | 冲突，读到的 head 既不是 base 也不是合并段 head | `failed`，`error_kind=conflict`，记录 `conflict_head` | 无错误 |
   | 冲突，读到的 head 等于 base 或没有读到 | `failed`，`error_kind=github-error` | 无错误，写 WARN |
   | 分支保护、凭据、不存在 | `failed`，`error_kind` 依次为 `branch-protected`、`auth-error`、`not-found`；记为 `branch-protected` 时按“事件”一节的不重复规则追加 `segment_blocked`；此前有结果未知的尝试时意图保持 pending | 依次返回 `branch-protected`、`auth-error`、`not-found` 错误响应；此前有结果未知的尝试时无错误 |
   | 限流应答 | `failed`，`error_kind=rate-limited` | 无错误，写 WARN |
   | 其他小于 500 的应答 | `failed`，`error_kind=github-error` | 无错误，写 WARN |
   | 没有发出 | `failed`，`error_kind=not-sent` | 无错误，写 WARN |

推送失败后不唤醒动作执行器，由下一个 tick 重试。落地结果未定时，取消和 urgent 提交都不得作废该合并段；tick 按“一个 tick”一节的规则核实 target head。target 分支不存在导致作废时，作废事务同时把该意图记为 `failed`、`error_kind=segment-ended`。

`land` 意图只由 tick 处理；动作执行器列出待办动作时不返回 `land`，启动时仍按全部 pending 动作执行一次 tick，未完成的落地由该 tick 核实。

### 失败动作

检查运行失败后，服务不判断原因，只做三件事：

1. 合并段改为 `failed`，把失败证据写入 `failures` 表，追加 `segment_failed` 事件。
2. 证据放进 `train.status` 该合并段的 `failure` 字段：`checks` 数组按失败检查项分组，每项含 `check`、`app_id`、`source`（`check_run` 或 `commit_status`）、可空的 `run_id`、`job`、`tests`、`conclusion`、`state`、`log_url`、`target_url`；另有 `diff_files`、`diff_file_count` 与 `attempts`。只收集 required check 的失败项，无关 workflow 的失败不进入证据。失败的测试名从失败 job 的日志末尾最多 1 MiB 提取。截断落在窗口首行前缀中间时，先剔除残缺的 GitHub Actions 时间戳或 ANSI 转义前缀，保留该行的完整失败标记。每行先去掉 ANSI 转义、行尾 `\r` 与首尾空白，再去掉一个可选的 GitHub Actions 行首时间戳前缀及常见日志级别前缀并修剪空白；随后在规范化行首匹配内置失败标记，包括 Go test 的 `--- FAIL:`、Jest 与 Vitest 的 `✕`、`●` 与 `×`（并去掉尾随耗时，含 Vitest 无括号的 `12ms`、`1.5s` 形式）、pytest 的 `FAILED` 以及通用的 `FAIL:`，名称中的可打印引号字符保留；Maven 与 Gradle 的行尾 `FAILED` 和 Maven 行尾的 `<<< FAILURE!` 按各自位置匹配；命令回显与 shell 行、`XFAIL:`、Gradle 任务与构建状态行，以及 `Tests run:`、`Failures: N`、`Errors: N` 形状的 Maven 摘要行不产生测试名；名称去重后最多保留 50 个。无法识别时不猜测，`tests` 为空，job 名、conclusion 与 `log_url` 仍然保留；日志读取或解析失败不改变合并段判定。`failures` 表对每个识别出的测试写一行，无法识别时写一行 `test` 为空；commit status 失败没有 run 与 job，`run_id`、`job`、`log_url` 为空，只填 `check`、`state` 与 `target_url`。diff 文件用 `git diff --name-only <base>..<head>` 计算，事件中最多带 100 条并附 `diff_file_count`，完整列表留在 `failures` 表。
3. 合并段停在 `failed`，等待调用方选择动作。

调用方的动作：

| 动作 | 服务行为 |
|---|---|
| `train.retry` | 重跑包含失败 required check 的 run 的失败 job，合并段回到 `checking`。 |
| `train.accept` | 合并段回到 `passed`，记录接受的失败与理由。 |
| `train.cancel` | 作废该合并段与所有后续合并段，下一基点回退。 |

服务不判断测试是否间歇，不要求 issue 号，也不区分基础设施失败与代码失败。调用方根据证据自行判断，并把理由写在请求里。失败合并段超过 `failure-timeout` 没有动作时，作废该合并段与所有后续合并段，每段追加 `segment_voided`、`reason=timeout`，下一基点回退。

### 断枝

target head 上按 required checks 身份过滤后的 completed checks 出现失败时，服务直接进入断枝：写入 `targets.broken_at`、`broken_head` 与失败 job，清除 `fix_segment_id`，暂停接收普通合并段与启动普通合并段的检查，追加 `target_breakage_opened` 事件。urgent 合并段仍可提交并检查。已在检查的合并段继续：通过则按正常顺序落地并更新 `fix_segment_id`，失败则停下等待动作；普通段落地本身不关闭断枝。断枝修复经 `train.submit` 的 `mode=urgent` 进入：base 选择 target head 或任意插入点，服务接收后取消插入点之后的合并段，urgent 合并段按顺序检查与落地。urgent 不要求 target 处于断枝，断枝修复只是它的一个用例。只有 target head 已从 `broken_head` 前进且新 head 的 required checks 全部完成并通过后清除断枝；修复可以来自合并段落地，也可以来自外部推进 target head。`target_breakage_closed` 的 `fixed_by` 取 `{segment_id: fix_segment_id, head: target head}`，断枝期间没有合并段落地、由外部推进修复的 `segment_id` 为 0，`head` 为通过的 target head；恢复接收（REQ-landing-008）。

### 崩溃恢复

启动时读取所有 `actions.status=pending` 的记录与所有未结束的合并段，按 `actions.kind` 逐个向 GitHub 对账，确认已生效的写 `done`，未生效的重新执行或保持 pending：

- `land`：不由动作执行器处理，启动时的 tick 核实 target head；head 等于合并段 head 时补记 `landed` 与 `done`，其余按落地结果未定的规则处理。
- `create_check_request`：按 branch 与 base 只读查找 GitHub 是否已有 open pull request。活跃合并段查到即补记结果，否则重新创建；合并段已不活跃时只查找、不创建，查到即补记结果并排入去重的 `close_check_request`，未查到写 `done` 并释放预约；查找失败按瞬时与永久失败分类，缺少 GitHub 客户端保持 `pending`。
- `close_check_request`：open pull request 的查询结果为空即已关闭，写 `done`；否则关闭。
- `delete_branch`：远端分支不存在（`not-found`）即已删除，写 `done`；分支 head 与意图记录的 `head` 不同时不删除，写 `done` 并记 INFO；意图没有 `head` 时照旧删除。对账时已经读过分支 head，不重复读取。
- `cancel_run`：用 `WorkflowRun(runID)` 查状态；已结束、已取消、不存在或取消返回 409 即视为完成，否则调用 `CancelRun`。
- `rerun_failed_jobs`：用 `WorkflowRun(runID)` 比较当前 `RunAttempt` 与 intent 记录的重跑前 attempt；attempt 已增加即已生效，写 `done`；未增加则按 `MayHaveSucceeded` 与 attempt 决定补发一次，仍不确定时保持 pending 到下一 tick。

检查运行按合并段记录的 check request 重新查询状态。`accepted` 合并段重新进入调度；`checking` 合并段重新查询检查运行；`passed` 合并段等待前序落地；`failed` 合并段保持等待动作，超过 `failure-timeout` 按超时作废。对账完成后执行一次完整 tick。服务重启后，run 跟踪循环在第一轮查询未结束的 run；作废段的查找期限仍从段的 `ended` 算起。

### 运行时概览

`Manager` 为每个已登记项目建立一个 `Service`，随着项目登记变化创建、替换或停止项目内服务。启用后所有已登记项目都使用合并列车，没有按项目单独开关。`Manager.Start` 校验项目配置并建立运行时，等待 GitHub 的工作放在后台，不阻塞启动。`Manager.Stop` 取消同步循环和运行中的操作，在有界的清理时限内等待各项目服务停止；超时后管理器保持停止中，下一次 `Stop` 继续收尾。

每个 `Service` 负责一个项目内的目标分支。目标分支各有一个 actor，actor 逐个执行任务，使提交和目标修改不会交错；开启检查、同步和定时 tick 通过工作锁与 actor 协调。`Sync` 等待一次 tick 完成，最多等 30 秒，超时返回 `timeout`，并且不写审计事件。合并段从 `accepted` 进入 `checking`，检查完成后成为 `passed` 或 `failed`，也可以 `voided`；落地后成为 `landed`。

tick 读取目标分支的提交和必需检查，观察 check run、commit status 和 workflow run，按结果推进合并段。失败的合并段收集失败的检查、job 日志里的失败测试和改动文件列表，写入 `train_failures` 和 `segment_failed` 事件。对失败段执行 `train.accept` 只修改本地 SQLite：把合并段改成 `passed`，记录 `accepted_failure` 和原因，追加 `segment_passed`，不访问 GitHub，也不改变检查结果。

合并段的检查和清理通过 `train_actions` 中的 pending 动作完成，包括创建检查请求、关闭检查请求、删除分支和取消运行。动作执行器按创建次序处理到期的动作，失败时按退避时间重试。落地意图由目标 tick 核对，落地成功后在一个事务里更新目标分支和合并段，追加 `segment_landed`，并写入 `delete_branch` 和 `close_check_request` 两个清理动作。

最终对外错误统一使用共享的 `internal/apperr.Error` 和 `urn:devflow:<code>` 命名空间，不保留旧错误包、旧前缀或兼容别名。train 的错误值已迁到该契约，本文件按最终契约记录。每个 train 操作的响应声明都包含 `stopping` 的 503。服务停止打断 `Sync` 时返回 500，错误码 `internal`，标题 `Internal Server Error`，`detail` 为 `internal server error`；管理器停止中拒绝新操作时返回 503，错误码 `stopping`，标题 `Service Unavailable`，`detail` 为 `train is stopping`。

### 容量轮询

`newCapacityPoller(s, arb)` 只在 `s == nil` 或 `arb == nil` 时返回 nil。其余情况，包括没有配置 `SelfHostedLabels` 也没有配置 `MaxConcurrentJobs` 的默认配置，都会构造容量轮询器。`New` 构造服务时不做 GitHub、凭据或 goroutine 工作，轮询器在 `Start` 之后才启动。

轮询器每隔 `PollInterval` 刷新一次容量，未配置时使用 20 秒，`Start` 先等一个间隔再刷新，重复 `Start` 不会多起循环。`Stop` 取消循环并等待退出，`WaitIdle` 等待正在进行的刷新结束并等待 arbiter 队列清空。

每轮刷新都读取 hosted 的 `InProgressJobs` 数量；配置了 `SelfHostedLabels` 时同时读取 self-hosted runner 容量。读取成功后更新 arbiter 快照，失败时记录警告并保留原快照。无论快照是否更新成功，每轮都调用 `ExpirePending(now, interval)`，把过期的 pending reservation 通过对应目标 actor 的 try-tick 交还，默认配置下也会执行。

测试覆盖：

- `TestTickExtensionRegistrationAndWiring`、`TestCapacityPollerDisabledConfiguration`、`TestCapacityPollerRefreshUpdateAndStop`、`TestCapacityPollerWaitIdleAndHandBackExpired`、`TestCapacityPollerDefaultConfigHandsBackExpired`
- `TestBootstrapRuntimeRebuildReconcileAndIdempotence`、`TestBootstrapRuntimeErrorPathsAndStartLifecycle`
- `TestTickHookRegistrationPreservesSiblingHooks`

### 停机与 pending 动作

后台扩展的启动和停止次序固定为 `[cleanupLoop, actionExecutor, capacityPoller, runFollower]`。`Service.Stop` 先取消服务工作上下文，等待正在进行的 `Sync` 工作、tick 和启动 goroutine，再按上述次序停止扩展，最后让各目标 actor 退出。停止被调用方的截止时间打断时返回错误并保留停止中状态；tick 释放后再次调用 `Stop` 可以完成清理。

动作执行器停止后不再启动 worker，`Kick` 不生效，`ReconcilePending` 返回 `errServiceStopping`，`WaitIdle` 不处理待执行的行。`Enqueue` 拒绝独立写入，包括 `tx == nil` 和传入根数据库连接的情况，返回 `errServiceStopping` 并且不写行。由调用方活动事务持有的写入仍然允许，判断依据是底层连接为 SQL 事务（`txIsTransaction`）。这类行在调用方提交前不可见，提交后保持 pending，回滚则不留行。

停机期间，落地完成事务里的清理动作、`startCheck` 写入的 `create_check_request`、run-follower 写入的 `cancel_run` 以及重试等事务内动作都可以随调用方事务提交。提交后的 pending 行在停机期间不调用处理函数或 GitHub，重启后按动作执行器顺序各处理一次。落地完成、检查开始、run-follower 取消和组合重启的测试分别是 `TestStopPreservesLandingCleanupPendingActions`、`TestStopPreservesStartCheckPendingAction`、`TestStopPreservesRunFollowerCancelPendingAction` 和 `TestStopRestartProcessesTxPendingActions`。

从参考实现迁入并适配的停止和 tick 测试覆盖：

- `TestStopInterruptsBlockedTickAndRestartLands`：`Stop` 在时限内打断阻塞的 tick，`TickNow` 返回 `errServiceStopping`，新服务在同一数据库上可以落地该合并段。
- `TestStartContextCancelInterruptsSyncWithServiceStopLog`：取消 `Start` 的上下文会打断正在运行的 `Sync`，返回 500 内部错误，只记录一条 INFO 日志 `train sync interrupted by service stop`，不记录 ERROR 或 `train request canceled by caller`，停止后 `Cancel` 仍然可用。
- `TestStopTimesOutWhileTickIgnoresCancellation`：tick 忽略取消时 `Stop` 超时返回 `context.DeadlineExceeded`，释放 tick 后第二次 `Stop` 成功，不残留 actor goroutine。
- `TestStopInterruptsBlockedTickAndWaitingSync`：`Stop` 同时释放阻塞的 tick 和等待工作锁的 `Sync`，等待的 `Sync` 返回 500，目标分支末端读取次数保持为 1。

动作执行器停止与事务写入的测试见 `TestActionExecutorAllowsTxEnqueueWhileStopped`、`TestActionExecutorRejectsStandaloneEnqueueWhileStopped`、`TestActionExecutorStoppedTxRollback`，以及既有的 `TestActionExecutorStopAndAfterStopBehavior`、`TestActionExecutorStopWhileWorking`、`TestActionHandlerStoppingSuppressesCall`、`TestActionQueueEnqueueTransactionCommitAndRollback`。

### 必需检查保护与落地

分支保护是可选的：目标分支可以有分支保护但不声明 `required_status_checks`，也可以没有分支保护。未声明或不存在时，共享 GitHub 客户端返回 `RequiredChecks{All: true}`，`Checks` 和 `Sources` 为空（见 [external](design-external.md)）；`train` 按默认灵活模式运行，train 仍执行并评估提交上观察到的全部 check run 和 commit status，`train.accept` 之后的下一次 tick 可以正常落地，不出现 `blocked_by=branch_protected`。严格模式由 GitHub 的 `required_status_checks` 声明选择，不需要新增 train 配置项。目标分支声明并强制执行必需检查时，GitHub 对不满足要求的更新引用请求返回 422；带保护标记的 403 也归为 `BranchProtected`。

共享 GitHub 客户端把带保护标记的 403，以及以下必需检查保护消息和大小写、空白差异的等价写法归类为 `BranchProtected`：`Required status check "<name>" is failing.`、`Required status check "<name>" is expected.`、`Required status check "<name>" is queued.`、`Required status checks must pass`。共享客户端内部的 `github.Error` 不引入 `apperr`，分类细节见 [external](design-external.md)。

`train` 在边界把 `BranchProtected` 映射为共享的 `apperr.Error`：错误码 `branch-protected`，类型 `urn:devflow:branch-protected`，状态 409，统一目录标题 `branch protected`，`detail` 为 GitHub 返回的消息。不沿用旧前缀，也不提供兼容别名。目标分支声明并强制执行必需检查时，失败、缺失或排队中的必需检查都仍被拒绝，落地和 `train.accept` 都不能绕过它。

严格模式下，落地被必需检查保护拒绝时，land 动作记录为失败，`error_kind` 为 `branch-protected`，结果里保留 GitHub 消息；合并段保持 `passed` 且不结束；目标分支的 `target_head`、`last_landed_head` 和 `next_base` 都不变；不产生 `segment_landed` 事件，第一次被拒绝时产生 `segment_blocked` 事件；`status` 中该段显示 `blocked_by=branch_protected`，`blocked_detail` 为 GitHub 消息。保护规则修好或必需检查通过后，下一次 tick 会重新认领并创建新的落地动作。`train.accept` 只把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，不改变 GitHub 上的检查结果，也不绕过分支保护，之后的落地仍按 GitHub 是否拒绝更新引用判断；只有 GitHub 以 422 因分支保护或必需检查拒绝落地，或以带保护标记的 403 拒绝时，才走 `branch-protected`。落地因保护被拒绝时也不产生失败或作废事件；[notify](design-notify.md) 把 `segment_blocked` 变成 `segment-blocked` 通知。engineer 从 `segment-blocked` 通知得知保护，怎样处理由 [skill](design-skill.md) 规定：收到通知、合并段仍是 `passed` 而 `blocked_by=branch_protected` 时立即处理，engineer 告诉 architect 目标分支声明了必需检查保护（严格模式），不得再放行或自行取消，等 architect 答复。合并段这时是 `passed`，`train.retry` 只接受 `failed` 的合并段，所以 architect 的答复是取消后用同一批准重建：engineer 用 `train.cancel` 取消后重建上车，新合并段重新运行必需检查；新合并段落地再被保护规则拒绝的，按“事件”一节的规则产生它自己的 `segment_blocked`。已经知道目标分支声明了必需检查保护的（事先知道 GitHub 声明了 `required_status_checks`，或者读到过 `blocked_by=branch_protected`），engineer 不得调用 `train.accept`，通知 architect 并等它答复后照答复处理。

`RequiredChecks.All=true` 时，目标分支检查只看关联 `push` workflow run 的 check run；项目没有 push 触发的工作流检查时，目标检查保持 `checking`，不打开断枝。需要目标断枝的项目应让目标分支声明必需检查，或者让 CI 在目标分支产生 push 检查。

测试见 `TestLandingRequiredStatusCheckProtected`、`TestLandingProtectionWithoutRequiredStatusChecks`、`TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun`、`TestRequiredChecksMergeAndSources`、`TestRequiredChecksErrors`、`TestProtectionAndRulesetReads` 和 `TestPushRestrictionAndRequiredCheck422`：`TestLandingRequiredStatusCheckProtected` 验证严格模式下必需检查 422 阻止落地以及 `train.accept` 只修改 SQLite、不绕过分支保护；`TestLandingProtectionWithoutRequiredStatusChecks` 验证保护存在但没有必需检查、保护不存在时接受失败的合并段在 `train.accept` 后能正常落地；`TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun` 固定 `All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`；`TestRequiredChecksMergeAndSources` 覆盖 `required_status_checks` 为 `null`、字段省略、空对象、保护端点 404 和 ruleset 无声明时返回 `All=true` 且无来源，声明必需检查时保留身份与来源；`TestRequiredChecksErrors` 覆盖保护端点和 ruleset 的错误传播以及 404 处理；FakeGitHub 测试覆盖空必需检查保护或无保护时允许更新引用，声明必需检查时失败、排队或缺失返回 422。

### 上车和合并段检查

批准之后，engineer 或它启动的上车 subagent 在临时 worktree 或临时分支上，从 `train.status` 读到的目标分支最新 `next_base` 出发重放本单元提交，不改动已批准的工作分支；机械性冲突在合并段上用推理解决，并在登记 `boarded` 的 `note` 写明冲突和解决理由，直接提交合并段（REQ-engineer-022、REQ-engineer-050）。批准即上车授权，上车时不再送审或取得新批准；推送之前只对合并段做一次基础检查，不运行测试（REQ-workflow-082）。

`train.status` 或 `train.submit` 返回 `not-found` 时，是目标分支不存在或没有登记；`train.submit` 的目标不在允许列表里或返回 `max_targets` 时，是目标分支登记不了。engineer 遇到这些情况停止上车并告诉 architect，不重新构建也不重新提交。`train.submit` 收到的每个合并段都进入合并列车队列。train 为每个新合并段运行目标分支要求的全部必需检查，不因合并段基于最新 `next_base` 重建、解决冲突或使用同一批准而跳过检查，也不复用旧合并段或批准前的检查结果（REQ-workflow-061）。

检查失败时，修正前后已批准的行为和测试的预期都不变的机械问题，例如格式、lint、导入、编译错误或漏掉的生成文件，由 engineer 在同一批准下修正后重建合并段：上车变基或冲突解决引入的见 REQ-engineer-029，工作分支上原有的同样处理（REQ-engineer-055）。失败合并段仍是开着的，不能直接修改它或对同一分支重复提交，engineer 先 `train.cancel` 停掉它、登记 `unboarded`，再从最新 `next_base` 重建并重新提交。合并段由工作分支上批准的提交重放、折叠之后的结果和此前加的机械修正组成，修正作为单独的提交放在最上面，不参与折叠；每次重建都从批准的提交出发，对着当前的 `next_base` 重新解决冲突、重新折叠（REQ-engineer-074），再从最近一次上车的合并段分支上取来仍需要的修正提交，不重放最近一次的合并段本身。最近一次上车的合并段分支是修正的存放处，用同一批准重建时，旧合并段分支等新合并段被接收之后再删，单元落地时由 train 删除最后那个合并段分支（REQ-engineer-055）。每次重新提交都重新运行全部必需检查。修正要改测试的预期或阈值、行为、公开接口、范围或验收标准的，以及失败说明已批准行为有缺陷的，由 engineer 同样先下车并按返工返回 architect（REQ-engineer-029、REQ-engineer-055）。`internal/train` 的提交、检查和落地逻辑不因这套流程改变。

### 有意偏差

下面两条是宿主有意保留的偏差，不是遗漏。除非宿主重新决定，不应改回参考实现的行为；本设计文档保留并展开这两条。

1. 时长取下限时，非正数归零。`internal/train/runtime_helpers.go` 的 `floorReportDurationSeconds` 在 `d <= 0` 时返回 0，正数向零取整到秒。参考实现在负数时向下取整，会产生负的 `duration_seconds`。`AcceptedAt` 晚于落地时刻的时钟偏差因此在 `segment_landed` 事件和报告里都得到 `duration_seconds=0`，报告的直方图和中位数也不会出现负数。测试见 `TestWI5RuntimeHelpersFloorReportDuration`、`TestLandingNegativeDurationClampsToZero` 和 `TestReportNegativeDurationClampsToZero`。
2. 构建失败证据时遇到上下文取消，不写入不完整的失败记录。`internal/train/evidence.go` 的 `buildSegmentFailure` 在提取改动文件时遇到上下文取消或截止时间错误会返回错误，`internal/train/check_lifecycle.go` 的 `finalizeCheckFailed` 将其作为上下文错误返回，不提交事务。合并段因此保持 `checking`，不产生 `train_failures`、`segment_failed` 事件或部分 diff，下一次正常的 tick 会重新尝试并记录完整的失败证据。非上下文的 diff 读取错误仍带着空 diff 继续记录失败。测试见 `TestEvidenceBuildSegmentFailureCanceled`、`TestEvidenceDiffFailure`、`TestEvidenceBuildSegmentFailure`、`TestCheckLifecycleContextAndStopping`、`TestCheckLifecycleCanceledFinalizeLeavesChecking` 和 `TestCheckLifecycleCanceledFinalizeRetriesOnNextTick`。

## 错误与失败语义

对外只使用共享的 `internal/apperr.Error`，错误码来自最终 29-code 目录，`type` 使用唯一前缀 `urn:devflow:<code>`；不保留旧错误包、旧前缀或兼容别名。共享 GitHub 客户端内部的 `github.Error` 在 train 边界映射：`Auth` 映射到 `auth-error`，`RateLimited` 映射到 `rate-limited`（保留 `Retry-After`），`BranchProtected` 映射到 `branch-protected`，`NotFound` 映射到 `not-found`，`Conflict` 映射到 `conflict`，其余映射到 `github-error`；上下文取消或截止时间错误按 `errors.Is` 保留，推送结果未知时按 `MayHaveSucceeded` 或未知结果处理。`external` 的读取失败在边界映射为 `external-unavailable` 或 `invalid-argument`；不可用的外部依赖统一映射为 `external-unavailable`。配置错误折叠为 `apperr.NewConfigError` 返回的 `config-error`，`ConfigParts()` 给出键、值与原因。

| 错误码 | 触发 | 调用方可见的行为 |
|---|---|---|
| `invalid-argument` | 字段缺失、类型错误、取值不合法、`train.claim` 的 `segments` 超出 1 到 `train_capacity` 的范围、项目无法解析、target 不匹配 `allowed-targets`、`train.submit` 的 target 以 `train/` 开头 | 400，不改变状态，不登记 target；target 不匹配时带 `target` 与 `allowed_targets`；提交因分支前缀被拒绝且该分支有未落地合并段时带 `branch_in_flight`；`segments` 超出范围时 `detail` 写明上限 |
| `not-found` | 项目不存在、target、合并段或分支不存在、释放时没有未结束的窗口 | 404，不改变状态；提交因 target 或分支不存在被拒绝且该分支有未落地合并段时带 `branch_in_flight`；`train.release` 没有未结束的窗口时标题为 `submit window not found` |
| `no-session-key`、`not-registered`、`taken-over` | `train.claim` 与 `train.release` 的调用方认不出会话：缺会话键、会话标识未登记，或会话标识已被接替或属于已注销的记录 | 401、401、410，按 `session.Service.Require` 的错误原样返回，不改变状态；只有这两个 operation 返回这些错误 |
| `invalid-state` | 取消已落地或已作废的合并段、取消落地结果未定的合并段、用 urgent 提交作废落地结果未定的合并段、对非 `failed` 合并段 retry 或 accept、对只由 commit status 失败的合并段或没有关联 workflow run 的合并段 retry、target 暂停或普通段断枝时 retry、target 暂停时提交、恢复未暂停的 target | 409，不改变状态；取消或 urgent 提交遇到落地结果未定时带 `landing_segment_id` |
| `conflict` | 别的会话持有提交窗口、base 不等于下一基点、urgent 的 base 不是有效插入点、head 不是 base 的线性后代、同一分支已有未落地合并段、未落地合并段达到容量上限、已注册 target 达到 `max-targets`、远端 head 不一致 | 409，按触发返回 `next_base`、`window_holder`、`current_target_head`、`insert_points`、`actual_head`、`branch_in_flight`、`capacity` 或 `max_targets` |
| `github-error` | GitHub 5xx、网络失败、应答解码失败、未映射到其他错误码的 4xx 与 422、提交时 git 执行失败、提交超过 60 秒且不属于等待限流 | 502；提交超过 60 秒记为 `submission timed out` 并写一条 ERROR 日志，git 执行失败记为 `linear validation failed` 并写一条 WARN 日志；读操作与外部动作的意图保留为 `pending`，下一 tick 重试；落地推送不唤醒动作执行器，由下一 tick 重试，推送结果按“落地”一节的规则写入，结果未知时意图保持 pending，确定失败时记为 `failed`；`RerunFailedJobs` 例外，见下 |
| `external-unavailable` | 读取 `external` 的克隆、提交关系或改动信息失败且无法完成当前读取 | 502；提交和同步需要的远端校验失败不改变状态；本地已有结果时按该操作自身的失败语义处理 |
| `timeout` | 手动对账在 30 秒内未完成 | 504，客户端可以重试；`train.sync` 立即应答，已经开始的 tick 继续执行，可能已经写入部分结果，到期时仍在等锁或登记的这一轮不再执行，调用方用 `train.status` 确认 |
| `auth-error` | 凭据无效或权限不足 | 502，不重试，要求修复凭据 |
| `rate-limited` | GitHub 返回 429、剩余配额为零，或提交等待限流窗口超过 60 秒 | 503，按重置时间等待；提交等待超过 60 秒时 `Retry-After` 为到窗口打开的剩余秒数，向上取整，不写日志 |
| `branch-protected` | 落地时 target 受保护且未获准（GitHub 返回 422 或带保护标记的 403） | 409；合并段保持 `passed`，第一次被拒绝时追加 `segment_blocked`，`train.status` 的 `blocked_by=branch_protected`、`blocked_detail` 给 GitHub 消息；`train.sync` 返回该错误，权限修复后重试；`train.accept` 只修改本地 SQLite 且不绕过保护 |
| `stopping` | 服务或管理器正在停止，拒绝新操作；每个 operation 的响应声明都包含此码 | 503；`detail` 为 `train is stopping` |
| `internal` | 服务内部错误；停止打断 `Sync` 时也返回此码 | 500，标题 `Internal Server Error`，`detail` 为 `internal server error` |
| `config-error` | 配置无效（包括 train 配置在关闭时校验失败） | 500，指出键路径与原值；启动前由 host 拒绝启动 |

GitHub 的 5xx 与网络错误按指数退避重试，退避上限取 `min(train.poll-interval, 20s)`；4xx 除 422 的快进冲突外都不自动重试。落地推送不由动作执行器重试，遇到临时错误后等下一个 tick；`submit` 对同一 target、branch 与 head 的未落地合并段幂等；`cancel` 对已作废合并段返回 `invalid-state`。`RerunFailedJobs` 不套用通用重试：结果未知时先按 run attempt 与 `actions` 记录对账，确认未生效才补发，避免同一 job 重跑两次。

GitHub 不可达期间，GET operation 仍从 SQLite 返回已持久化的快照与合并段，进程内的事件读取与 notify 的事件来源照常读取已写入的事件。本地状态写 operation（`pause`、`resume`、`accept`、`cancel`、`retry`）在本地事务推进并留下 pending actions，等 GitHub 恢复后由动作执行器对账补做；需要同步远端校验的 `submit` 与 `sync` 返回 `github-error` 502，不改状态。落地结果未定的合并段要等 GitHub 恢复并由 tick 核实或超过等待期后才能取消；取消该段与用 urgent 提交作废该段立即返回 409，不等待推送结果。

请求因调用方取消而结束、错误为 `context.Canceled` 时记 INFO；因超过时限而结束、错误为 `context.DeadlineExceeded` 时记 ERROR；同一错误链同时包含两者时按超时记 ERROR。`train.sync` 自己的 30 秒到期按超时记一条 ERROR `train request context ended`，被停机中断的 `train.sync` 记一条 INFO `train sync interrupted by service stop`，不记 ERROR；后台因调用方到期或断开而放弃的等待与登记不写日志。提交超过 60 秒的 502 写一条 ERROR，git 执行失败写一条 WARN；503 限流应答不写日志。

### 入口错误与失败文本

HTTP 绑定与 MCP 重放共享同一组 operation 声明，但错误来源不同；直接 HTTP 的请求体媒体类型拒绝与 MCP 重放的缺失 body 必须区分。

| 场景 | 入口 | 调用方可见结果 |
|---|---|---|
| 声明请求体的 operation 缺少 `Content-Type` 或使用错误媒体类型 | 直接 HTTP | 415，在进入 handler 前由 HTTP 绑定拒绝；这不是统一 `apperr` 应答，不携带 `urn:devflow:` 错误码 |
| `Content-Type: application/json` 但 body 为空字节 | 直接 HTTP | 400 `urn:devflow:invalid-argument` 错误响应，由 HTTP 绑定在进入 handler 前拒绝，不带 `detail` |
| `Content-Type: application/json` 且 body 为 `{}` 或缺少必填字段 | 直接 HTTP | 400 `urn:devflow:invalid-argument` 错误响应，由 handler 校验产生，带 `detail` |
| 声明必填请求体的 operation 的工具参数为 `{}`、缺 `body` 字段或 `body: null` | MCP 重放 | speed mcp 对声明 requestBody 的 operation 始终设置 `Content-Type: application/json`，没有 body 字节时不伪造 body；HTTP 绑定在进入 handler 前返回 operation 声明的 400 `urn:devflow:invalid-argument` 错误响应，不带 `detail`。与直接 HTTP 空字节 body 比较 status 与错误 `type`，不比较 `detail` 字节 |
| 缺必填 path 参数、path 段为空或 `.`/`..` 或含 `/`、未声明参数（包括多余 `body`）、query 参数的 JSON 形状不符（标量声明的参数传对象、数组或 `null`，数组声明的参数传 `null`、对象或含非标量元素的数组） | MCP 重放前 | `isError=true` 纯文本，命名参数或条件；不发出 HTTP 重放，不是统一错误响应，不含 `urn:devflow:`；拒绝文本不回显参数值或请求头，不泄漏凭据 |
| path 或 query 传入 JSON 数字或布尔 | MCP 重放 | speed mcp 按 JSON 字面值转写为文本（数字 `123` 写作 `"123"`，布尔 `true` 写作 `"true"`），交由 HTTP operation 绑定判定，不按输入 schema 做严格类型校验；数值 `target` 转写为文本后由 `allowed-targets` 校验，只有被拒的 target 返回 400 `invalid-argument` 错误响应，允许的数值 target 继续走常规 200/404/409 处理；范围内的数值 query 参数可被接受 |
| 重放目标返回非 2xx | MCP 重放 | `isError=true`，文本是目标 HTTP 应答体原文；train 错误为统一错误响应，例如不允许的 target 返回 400 `invalid-argument`，不存在的 target 返回 404 `not-found`；应答体为空时退化为 `<status> <status text>` 纯文本 |
| 应答体超过 `mcp.max-result-bytes` | MCP 重放 | `isError=true` 纯文本，指出结果上限字节数；不包装为错误响应 |
| 重放分派被拒（端点未接受请求）或 MCP 服务自身的名册读取失败 | MCP 重放 | speed mcp 返回 503 基础错误响应；train 不导出 project-addressed 工具，名册读取失败不在 train 工具中触发 |
| 调用未知工具（如 `train.nope`） | MCP 协议 | MCP SDK 返回 JSON-RPC/HTTP 协议错误，客户端报告为 transport/protocol rejection；不是工具结果，不是错误响应；会话保持可用，devflow 不拦截 |

所有工具共用 operation 重放路径。项目解析在进入具体 operation 之前完成，返回 `invalid-argument`、`not-found` 或 `stopping` 等最终 `apperr.Error`，不改变项目数据。

## 并发与事务边界

每个 target 一个 actor，actor 持有该 target 的邮箱与事件唤醒信号，状态保存在 SQLite。actor 的任务包含数据库事务与内存操作。轮询在 actor 之外访问 GitHub，写入时在事务里重新检查所依赖的行，行已变化则放弃该项。落地分认领、推送、记录三步：认领与记录各是 actor 的一次提交，推送在 actor 之外调用 `UpdateRef`，两次提交之间不持有数据库连接、仲裁者的锁与 `scheduleMu`。每个 target 有一把工作锁，tick 与落地全程持有；提交、取消、暂停、恢复、重试、接受、动作执行器与 target 登记不拿这把锁，actor 的任务里也不取工作锁。调用方在消息排队时放弃请求，actor 撤回该消息，请求返回上下文错误，操作不执行，空出的邮箱位置立即可用；消息已开始执行时，请求等待操作结束并返回实际结果。`train.sync` 是例外：到期或断开时立即应答，正在等锁或登记的一轮不再执行，已经开始的 tick 继续执行并可能已经写入部分结果，调用方用 `train.status` 确认。读 operation 直接读取数据库，不把读取投递给 actor：`train.status`、`train.segment`、`train.report` 与 `train.config` 读取持久化数据。`train.status`、`train.segment` 与 `train.report` 使用只读 SQLite 事务，事务以 `BEGIN DEFERRED` 开启，不获取写锁，其他连接持有写锁时仍能返回。`train.status` 在已登记且有效的 target 调用时，在一个只读事务里读取 target 行、未落地合并段与运行期数据；`train.segment` 在一个只读事务里读取合并段行与它最近一次失败的证据；`train.report` 在一个只读事务里读取 target 行与报告所需的合并段、运行、检查与事件记录；`train.config` 读取配置与已登记 target。进程内按位置读取事件时，每页在一个只读事务里读取位置边界与事件，等待时经 target actor 取得事件唤醒信号；notify 的事件来源 `SourceEvents` 与 `SourceBounds` 在 notify 给出的事务里读取，不经过 actor。这些读取都不调用 GitHub、不写 train 的表。事件提交后 actor 唤醒该 target 上等待的读取并向 `Subscribe` 的通道发出有新事件的信号；改变未落地合并段数的写事务在同一个事务里重新判断满员记录；target 失效退场与 actor 停止也唤醒等待的读取。target 的登记、恢复与有效性校验在 actor 之外读取 GitHub，写入由 target actor 在一个事务里重新判定后提交。资源仲裁者的容量数据与每个合并段的资源阻塞在事务结束后读取，`train.status` 不会在持有数据库连接时等待仲裁者的锁。会话在 actor 之外构建合并段；提交的远端读取与线性校验在 actor 之外执行，接收时由 target actor 在一个写事务里重新判定并接收，下一基点的读取、比较与更新在同一个事务里完成。

同一个 `train.status` 应答的未落地合并段、`next_base`、`broken` 与 `paused` 来自同一事务快照，`next_base` 与列出的最后一个未落地合并段的 `head` 一致；队列为空时是 `last_landed_head`，通常等于 `target_head`。应答可能反映 tick 尚未全部提交时的状态，例如 `observed_at` 已更新时，某个合并段仍处于上一轮 tick 的状态，但单个应答内部一致。`train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.pause`、`train.resume`、`train.claim` 与 `train.release` 都在事务提交后才返回，之后发起的 `train.status` 一定能看到结果。

状态更新与事件追加在同一个 SQLite 事务里提交。外部动作在事务之外执行：先提交 `actions` 意图，再执行开 pull request、更新 ref 或清理，最后在另一个事务里写结果。这个顺序保证崩溃恢复能看到未完成的动作。pending 的 `land` 意图表示推送正在进行，或者已经发出而结果未知；它存在时该合并段视为落地结果未定，取消与 urgent 提交不把它作废；作废合并段时在同一个事务里结束它的 `land` 意图。合并段分支的创建与推送由会话完成，不在服务的动作清单里。

服务对项目 git 只做读取、校验与 ref 更新，不改变工作树。会话构建合并段时使用自己的 worktree，路径带合并段标识，不会互相覆盖。不同 target 的 actor 并行，检查启动经项目级资源仲裁者串行准入，其他状态转换由各自 actor 串行处理；它们共享同一个 SQLite 连接池，写事务由 SQLite 串行化；读操作与进程内事件读取的只读事务不获取写锁。保留期清理由项目级维护循环在同一数据库上分批执行。run 跟踪循环在 actor 之外访问 GitHub，不取工作锁，写入经 actor 提交一次，在事务里重新检查它依赖的行；它的到期表只放在内存里。http listener 的 drain timeout 必须大于进程内按位置读取的 30 秒等待上限，`observe.changes` 的请求在这段等待里，否则停机时会截断正在等待事件的请求。所有项目的 `Service` 在同一个服务进程和同一个 SQLite 数据库中运行；项目之间只共享进程、SQLite 连接池与指标记录器，每个项目的合并段队列、资源容量与事件状态各自隔离，不跨项目共享。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 合并段队列与线性校验 | 已实现 | `internal/train/queue.go` `Submit`、`internal/train/engine.go` `actorFor`、`internal/train/runtime_helpers.go`、`internal/train/migrations.go` `trainMigrations` |
| 检查集成与失败动作 | 已实现 | `internal/train/checks.go` `evaluateSegmentChecks`、`internal/train/evidence.go` `buildSegmentFailure`、`internal/train/failure_timeout.go` `stageFailureTimeout`、`internal/train/service_failure_actions.go` `Retry`、`internal/train/service_failure_actions.go` `Accept`、`internal/external/github/read_checks.go` `CheckRuns`、`internal/external/github/write_checks.go` `EnsureCheckRequest` |
| 落地与断枝 | 已实现 | `internal/train/landing.go` `stageLanding`、`internal/train/landing.go` `claimLanding`、`internal/train/landing.go` `recordLanding`、`internal/train/breakage.go` `stageBreakage`、`internal/train/breakage.go` `applyBreakageFailure`、`internal/train/breakage.go` `applyBreakagePassed` |
| `train.segment` 查询 | 已实现 | `internal/train/segment_query.go` `Service.Segment`、`internal/train/types.go` `SegmentRequest`/`SegmentResponse`/`SegmentVoided`、`internal/train/spec.go` `trainSegmentsOperation`、`internal/train/http_ops.go` `segment` |
| 按 target 的路由位于 `/api/v1/trains/targets/{target}/` 之下 | 已实现 | `internal/train/spec.go` `pathStatus`/`pathReport`/`pathSync`/`pathPause`/`pathResume`、`internal/train/routes.go` `registerRoutes` |
| 记下提交合并段的会话 | 已实现 | `internal/train/submit.go` `Submit`、`internal/train/caller_session.go` `setCallerSession`、`internal/train/store.go` `insertSegment`、`internal/train/migrations/sqlite/0002_train_events_notifications.sql` |
| 事件行的内部列：合并段的分支、末端提交、提交它的会话与引起事件的会话 | 已实现 | `internal/train/store.go` `fillEventSegmentColumns`、`internal/train/store.go` `appendEventsWithSession`、`internal/train/caller_session.go`、`internal/train/actor.go` `commit`、`internal/train/migrations/sqlite/0002_train_events_notifications.sql` |
| notify 的事件来源 | 已实现 | `internal/train/source.go` `SourceEvent`/`Manager.SourceEvents`/`Manager.SourceBounds`、`internal/train/manager.go` `Manager.Subscribe`、`internal/notify/train_source.go`；测试 `internal/train/source_test.go`（`TestSourceEvents`、`TestSourceBounds`、`TestSourceEventsInterfaceFreeze`）、`internal/train/subscribe_test.go`（`TestManagerSubscribeChannelsSignalsAndCoalescing` 等）、`internal/train/source_integration_test.go`（`TestSourceIntegrationUnstartedManagerSnapshot`、`TestSourceIntegrationManagerSubmitSignalOrder`、`TestSourceIntegrationSixteenEventKindsReadPath`）、`internal/notify/train_source_test.go`（`TestTrainSourceEventsAndBoundsUseCallerTransaction` 等） |
| 事件只在进程内读取，operation 应答不带事件位置 | 已实现 | `internal/train/event_read.go` `Service.ReadEvents`、`internal/train/status.go` `Service.StatusWithCursor`、`internal/train/types.go` `EventsQuery`/`EventsPage`/`Event`、`internal/train/spec.go`、`internal/train/openapi/train.json`、`internal/train/mcp/tools.json` |
| `segment_blocked` 与 `target_capacity_available` 事件 | 已实现 | `internal/train/segment_blocked.go` `appendSegmentBlockedIfNeededTx`、`internal/train/landing.go` `stageLanding`、`internal/train/capacity.go` `recheckCapacityTx`、`internal/train/types.go` |
| 每个 target 的满员记录与启动时的满员判断 | 已实现 | `internal/train/capacity.go` `recheckCapacityTx`、`internal/train/capacity.go` `recheckStartupCapacity`、`internal/train/actor.go` `commit`、`internal/train/engine.go` `Start`、`internal/train/migrations/sqlite/0002_train_events_notifications.sql` |
| 目标不可用区间记录 | 已实现 | `internal/train/unavailable.go`、`internal/train/actor.go` `commitWithHooks`、`internal/train/migrations/sqlite/0003_train_target_unavailable.sql` |
| 目标不可用区间读取与模块提供 | 已实现 | `internal/train/unavailable_read.go` `TargetUnavailableReader`/`Manager.TargetUnavailable`、`internal/train/module.go` |
| 合并段检查耗时读取与模块提供 | 已实现 | `internal/train/check_duration_read.go` `CheckDurationReader`/`Manager.CheckDurations`、`internal/train/module.go` |
| 合并段记录里作废的原因、细节与时刻及其回填 | 已实现 | `internal/train/queue.go` `voidSegmentsTx`、`internal/train/models.go` `segmentRow`、`internal/train/store.go` `updateSegment`、`internal/train/migrations/sqlite/0002_train_events_notifications.sql` |
| 单服务 Manager/ManagerService、项目范围与配置 | 已实现 | `internal/train/module.go` `Module`、`internal/train/manager.go` `Manager`/`ManagerService`、`internal/train/config.go`、`internal/host/config.go` `EffectiveTrainConfig` |
| 共享 GitHub 客户端边界与必需检查保护 | 已实现 | `internal/train/errors.go` 错误边界映射、`internal/external/github/read_meta.go`、`internal/external/github/write_refs.go`、`internal/train/landing.go` |
| 共享 metrics Recorder | 已实现 | `internal/metrics`、`internal/train/manager.go` `projectMetricsRecorder`；缺省 noop，不引入参考 metrics 包；#420 |
| 提交窗口的表、事件、配置与状态字段 | 已实现 | `internal/train/migrations/sqlite/0004_train_submit_windows.sql`、`internal/train/submit_window.go` `submitWindowRow`、`internal/train/models.go` `eventRow`、`internal/train/types.go` `Event`/`SubmitWindowStatus`、`internal/train/store.go` `fillEventWindowColumn`、`internal/train/source.go` `SourceEvent`、`internal/train/status.go`、`internal/train/config.go`、`internal/host/config.go`、`internal/train/cleanup.go`、`internal/observe/changes.go` `isKnownEventType`、`internal/metrics/catalog.go` `catalogEventTypeValues`、`internal/train/openapi/train.json`、`internal/train/mcp/tools.json` |
| 提交窗口的申请、释放和交接 | 已实现 | `internal/train/submit_window_ops.go` `Service.Claim`/`Service.Release`、`internal/train/submit_window.go` `endSubmitWindowTx`/`handOverSubmitWindowTx`、`internal/train/types.go` `ClaimRequest`/`ClaimResponse`/`ReleaseRequest`/`ReleaseResponse`/`SubmitWindowHolder`、`internal/train/spec.go` `trainClaimOperation`/`trainReleaseOperation`、`internal/train/routes.go`、`internal/train/http_ops.go`、`internal/train/openapi/train.json`、`internal/train/mcp/tools.json` |
| 提交窗口在提交中的执行、计数和 tick 到期 | 已实现 | `internal/train/submit.go` `Submit`/`decideSubmit`、`internal/train/submit_window.go` `endSubmitWindowTx`、`internal/train/submit_window_expiry.go` `stageSubmitWindowExpiry`、`internal/train/tick_pipeline.go` `ExtendTick`、`internal/train/types.go` `ConflictErrorBody`、`internal/train/spec.go` `trainSubmitOperation`、`internal/train/openapi/train.json`、`internal/train/mcp/tools.json` |

# target 管理

## 问题陈述

target 通常是项目的目标分支，但集成分支会临时出现、用完即删。项目需要在不改配置的情况下纳入临时 target，同时限制可以写哪些分支。

## 范围

- 项目目标分支作为默认 target，以及允许的 target 模式。
- 临时 target 的自动纳入与记录保留。
- target 的暂停与恢复。

### 范围之外

- 分支保护与仓库权限的配置。
- target 分支的创建与删除。
- 业务优先级。
- 项目目标分支的登记与改名，见[运行与恢复](prd-operations.md)。

## 参与者

- 项目维护者：登记项目目标分支，声明允许的 target 模式，暂停或恢复 target。
- engineer 会话：向 target 提交合并段。
- devflow 服务：在 train 模块启用时（`train.enabled` 缺省 `true`，显式 `false` 关闭运行时）为每个已登记项目维护 target 记录；同一服务进程管理全部项目。

## 功能需求

### REQ-targets-001

项目登记时的目标分支必须作为该项目的默认 target，用于服务启动时建立初始 target 记录与配置默认值；默认 target 必须匹配允许的模式。train 配置不提供单独的默认 target 键。

- **验收**：默认 target 来自项目登记的目标分支，写入 `train.default-target` 按未知键拒绝；默认 target 的远端分支不存在时服务仍可启动，但对该 target 的查询、提交或订阅返回 `not-found`，不阻塞其他 target；所有 operation 显式携带 target。
- **状态**：已实现
- **端到端测试**：`internal/host/train_config_test.go` `TestEffectiveTrainConfigAllowedTargetsDefault`、`internal/host/train_config_test.go` `TestTrainConfigInvalidKeys`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostConfigErrorsMatrix`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsAutoRegistrationAndDisallowed`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsRecoveryFirstCall`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceMultiTargetConcurrency`

### REQ-targets-002

项目必须声明允许作为 target 的分支模式。

- **验收**：`train.allowed-targets` 未设置时等于项目的目标分支；单独的 `*` 匹配任意分支（包括带 `/` 的名称），其他模式按 `path.Match` 匹配，模式不能为空且必须合法。系统不能接收、查询或落地不在允许模式内的 target；模式可按全局配置并由 `train.projects.<owner/repo>` 按项目覆盖，匹配忽略大小写。
- **状态**：已实现
- **端到端测试**：`internal/host/train_config_test.go` `TestTrainConfigAllKeysGlobalAndProject`、`internal/host/train_config_test.go` `TestTrainConfigValidBoundaries`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSegmentAndTargetRules`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsAutoRegistrationAndDisallowed`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsMaxTargets`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceMultiTargetConcurrency`

### REQ-targets-003

匹配允许模式且远端存在的 target 必须能在第一次查询、提交或事件订阅时自动纳入，不需要修改配置。

- **验收**：新建一个匹配模式的集成分支后，第一次查询、提交或事件订阅即可使用该 target，配置文件不变；首次订阅由 Guard 重放 `train.status` 自动注册 target；`train.config` 与观测视图区分配置声明的 `configured` 与自动纳入的 `implicit`。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsAutoRegistrationAndDisallowed`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsRecoveryFirstCall`、`internal/testkit/l2/train/mcp_events_test.go` `TestMCPEventsAutoRegistersTarget`、`internal/testkit/l2/train/mcp_events_test.go` `TestMCPEventsDisallowedAndMissingTarget`

### REQ-targets-004

系统必须拒绝不匹配允许模式的 target，并返回该 target 与允许的模式。

- **验收**：使用不匹配的 target 时，调用方收到 `invalid-argument` 拒绝和上述信息，系统状态不变；已注册 target 数达到 `train.max-targets` 时，新 target 被拒绝并返回 `conflict` 与 `max_targets`，已有 target 继续使用；项目不存在时返回 `not-found`。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsAutoRegistrationAndDisallowed`、`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsMaxTargets`、`internal/testkit/l2/train/mcp_events_test.go` `TestMCPEventsDisallowedAndMissingTarget`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSegmentAndTargetRules`

### REQ-targets-005

target 记录必须在临时分支删除后保留。

- **验收**：临时分支删除后，target 记录仍在，不再参与调度，已建立的事件订阅在读出 `target_missing` 后结束，未落地合并段作废并释放资源，再次查询或提交返回 `not-found`；分支重新出现后，第一次查询、提交或订阅重新纳入。已经清理的事件游标不因 target 失效而丢失。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_targets_followup_test.go` `TestDynamicTargetsBranchRemovalLifecycle`、`internal/testkit/l2/train/mcp_events_test.go` `TestMCPEventsTargetRemoved`

### REQ-targets-006

项目维护者必须能暂停一个 target 的接收与调度。

- **验收**：暂停后系统不再接收任何新合并段（含 urgent），不启动新检查，也不落地已通过合并段；已在检查的合并段继续完成并记录结果；暂停状态可查询。暂停之前已经发出的落地可能仍然成功，暂停应答给出该合并段的标识；暂停不延长已经开始的失败超时；先于 tick 的 GitHub 请求返回，不等待被阻塞的同步操作。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumePauseIntakeSchedulingAndLanding`、`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumeKeepsBreakage`、`internal/testkit/l2/train/caller_actions_test.go` `TestPauseResumeL2Path`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingPauseReportsSegmentID`、`internal/testkit/l2/train/failure_timeout_test.go` `TestFailureTimeout`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledPauseStillApplies`

### REQ-targets-007

项目维护者必须能恢复一个暂停的 target。

- **验收**：恢复后普通合并段重新可以接收、调度与落地；恢复状态可查询，仍处于断枝时恢复应答标明断枝状态；恢复操作在 GitHub 变慢或配额用完时仍及时生效，调用方断开时已经开始的事务仍真实完成。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumePauseIntakeSchedulingAndLanding`、`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumeKeepsBreakage`、`internal/testkit/l2/train/caller_actions_test.go` `TestPauseResumeL2Path`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledResumeStillApplies`

### REQ-targets-008

暂停不得中断已经在跑的检查。

- **验收**：暂停时正在跑的检查继续到结束；系统仍记录它们的结果；暂停不改变已接收合并段的检查请求。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumePauseIntakeSchedulingAndLanding`、`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumeKeepsBreakage`、`internal/testkit/l2/train/caller_actions_test.go` `TestPauseResumeL2Path`

### REQ-targets-009

恢复不得自动解除断枝。

- **验收**：target 处于断枝时，恢复操作只解除手动暂停；断枝仍保持，直到 target 检查重新通过。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumeKeepsBreakage`

## 外部接口需求

- target 相关 operation 为 `train.status`、`train.submit`、`train.events`、`train.watch`、`train.pause`、`train.resume`、`train.sync` 和 `train.config`，位于 `/api/v1/trains` 与 `devflow` MCP 工具；`train.watch` 仅 HTTP SSE。HTTP 调用没有会话时必须显式提供 `project=owner/repo`；MCP 与会话可省略而使用会话默认项目。
- 路径参数中的 `target` 用 `~` 代替 `/`，例如 `integ/release-1` 写作 `integ~release-1`；请求体与查询参数中的 `target` 使用原名。
- `train.config` 返回生效配置与每个 target 的来源（`configured` 或 `implicit`），不返回 GitHub 凭据；`train.status` 返回 target 当前末端、下一基点、未落地合并段、资源、断枝、暂停和游标。
- 配置位于顶层 `train.*` 与 `train.projects.<owner/repo>`；项目级 `enabled` 与嵌套 `projects` 不接受；`train.default-target`、`train.github.*`、`train.observe.*` 按未知键以 `config-error` 拒绝；即使显式关闭 train 配置也会校验；有效的 observe 启用而 train 关闭时按 `config-error` 拒绝启动，关闭 train 时必须同时设置 `observe.enabled: false`。
- 错误统一使用 `apperr.Error` 与 `urn:devflow:<code>` 最终 29-code 目录；不匹配模式、不存在、达到上限和状态冲突分别返回 `invalid-argument`、`not-found`、带 `max_targets` 的 `conflict`、`invalid-state`。

## 约束

- target 记录属于已登记项目；不同项目同名 target 的队列、容量、事件和游标互相隔离。
- 模式匹配规则：单独的 `*` 匹配任意分支名，其他模式按 `path.Match` 匹配且 `*` 不跨 `/`。
- 分支保护、必需检查与 target 级 CI 由项目在 GitHub 上声明；合并列车不保存 target 覆盖配置。

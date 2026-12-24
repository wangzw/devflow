# 落地与断枝

## 问题陈述

检查通过的合并段必须按接收顺序、快进地进入 target。target 自身的检查失败时，系统必须暂停普通工作并提供修复路径。

## 范围

- 按顺序快进落地。
- 前序落地与作废对后续合并段的影响。
- 落地被目标分支的保护规则拒绝时的记录。
- 绕过合并列车直接修改 target 时的处理。
- 断枝的进入、修复与退出。

### 范围之外

- 回滚已经落地的内容；它作为新的紧急修复提交处理。
- 分支保护与仓库权限的配置。
- target 分支的创建与删除。
- 把落地、断枝和目标分支的变化告知会话，见[通知](prd-notice.md)。

## 参与者

- 项目维护者：处理落地权限与断枝修复。
- engineer 会话：提交紧急修复。
- GitHub Actions：执行 target 与合并段的检查。
- devflow 服务：在 train 模块启用时（`train.enabled` 缺省 `true`，显式 `false` 关闭运行时）通过共享 GitHub 客户端更新 target 分支、关闭检查请求并清理合并段分支。

## 功能需求

### REQ-landing-001

检查通过的合并段必须按接收顺序落地。

- **验收**：只有前序未作废合并段全部落地后，当前合并段才落地；落地后 target 末端等于该合并段的末端。不同 target 的合并段可以并行推进，但仍受共享容量约束。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/resources_test.go` `TestResourcesMultiTargetContention`、`internal/testkit/l2/train/caller_actions_test.go` `TestRetryFailedSegmentL2Path`、`internal/testkit/l2/train/caller_actions_test.go` `TestAcceptFailedSegmentL2Path`

### REQ-landing-002

前序合并段未落地时，当前合并段不得落地。

- **验收**：前序未落地时，当前合并段保持等待，target 不变；快照中的阻塞原因标为 `predecessor_not_landed` 并带前序标识。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`

### REQ-landing-003

前序合并段作废时，后续未落地合并段必须一并作废。

- **验收**：前序段作废后，依赖它的后续段全部作废，落点回退；作废后出现的检查运行仍记录为已取消，但不改变后续未落地段的状态。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestCancelCascade`、`internal/testkit/l2/train/run_after_test.go` `TestRunAppearingAfterVoid`

### REQ-landing-004

落地必须是快进，不得覆盖 target 上已有的新提交。

- **验收**：target 在合并段基于的落点之后有新提交时，系统拒绝落地，target 保持不变；服务按本地 git 祖先关系与 GitHub compare 后备判断，不覆盖已有内容，随后按对账规则恢复。落地请求结果丢失时保持未知结果，不重复落地，取消请求被拒绝，`train.sync` 能确认结果。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestNonFastForwardLandingConflictReconciles`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingEndToEnd`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingLocalGitAncestry`

### REQ-landing-005

target 发生绕过合并列车的直接修改时，系统必须作废所有未落地合并段并采用新的 target 末端作为落点。

- **验收**：检测到外部修改后，所有未落地段作废，新落点等于 target 当前末端，事件记录旧末端与新末端；系统自己的落地不得判为外部修改，包括结果一度未知的落地。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestExternalChangeVoidsOpenSegments`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingEndToEnd`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingLocalGitAncestry`

### REQ-landing-006

target 自身的检查失败时，系统必须进入断枝并暂停普通提交与普通检查。

- **验收**：target 检查失败后，普通合并段不再接收，也不启动新检查；断枝状态可查询，快照显示断枝起点、失败检查与上次通过的信息。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestUnrelatedWorkflow`、`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`

### REQ-landing-007

断枝期间，紧急合并段仍必须能够提交和检查。

- **验收**：断枝期间提交紧急合并段，系统接收它并进入检查，它排在指定插入点之后并作废插入点之后的原未落地段；系统拒绝普通提交。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`、`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertAtTargetHeadVoidsOpenQueue`

### REQ-landing-008

target head 从断枝起点前进且新 head 的检查重新通过后，系统必须退出断枝并恢复普通提交；修复可以来自合并段落地，也可以来自外部推进 target head。

- **验收**：合并段落地或外部推进 target head 后，target head 从断枝起点前进且新 head 的 required checks 全部完成并通过，断枝关闭，普通提交重新可用；断枝期间没有合并段落地时同样关闭；恢复动作不得自动解除断枝，必须等 target head 前进且新 head 的检查重新通过才关闭。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`、`internal/train/breakage_external_test.go` `TestBreakageExternalTickClosureAndSubmit`、`internal/train/event_test.go` `TestEventBreakageClosedExternalFixedBySerialization`

### REQ-landing-009

落地后系统必须提供落地的合并段、落地提交范围与落地时间。

- **验收**：调用方能从报告读到落地合并段、落地提交范围与落地时间；报告与事件都包含 `base` 与 `head`、`landed_at` 和耗时。会话怎样得知落地，见[通知](prd-notice.md)。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/retention_test.go` `TestRetention`

### REQ-landing-010

落地后系统必须清理该合并段的检查请求与临时分支。

- **验收**：落地后检查请求关闭，临时分支删除；target 上的提交不受影响；清理动作中断或结果未知时，重启后按持久化动作对账，不重复破坏目标分支内容。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryLandingCleanupActions`

### REQ-landing-011

已通过的合并段落地被目标分支的保护规则拒绝时，系统必须记下一条阻塞事件；同一个合并段的阻塞原因不变时不重复记。

- **验收**：目标分支声明了必需检查，合并段通过后落地被 GitHub 以必需检查保护拒绝：合并段保持通过，target 不变，事件里出现一条 `segment_blocked`，带合并段编号、阻塞原因 `branch_protected` 与 GitHub 的消息，经 `observe.changes` 读得到；快照里该段的阻塞原因同样是 `branch_protected`。之后的 tick 再次以同样的原因被拒绝，不产生新的 `segment_blocked`，GitHub 的消息与上一次不同也不产生；两次拒绝之间有一次落地因限流或网络错误失败，之后再以同样的原因被拒绝，也不产生；保护修好后合并段照常落地。会话怎样得知落地被拒绝，见[通知](prd-notice.md)。
- **状态**：已实现
- **端到端测试**：`internal/train/segment_blocked_test.go` `TestSegmentBlocked`、`internal/testkit/l1/train/protection_test.go` `TestProtectionRejectsLanding`、`internal/testkit/l2/observe/observability_changes_events_test.go` `TestObservabilityChangesNewEventTypes`

## 外部接口需求

- 落地由 train 在 tick、提交后的推进与 `train.sync` 中内部推进；调用方通过 `/api/v1/trains` 和 `devflow` MCP 工具（`train.status`、`train.submit`、`train.cancel`、`train.sync` 等）查询状态、提交或同步，项目由可选 `project` 解析，HTTP 无会话时必须显式提供。
- 共享 GitHub REST 客户端只在 train 启用时的检查请求、落地和清理中写入 GitHub：更新 target ref 使用 `sha` 与 `force=false` 的 compare-and-swap，关闭检查请求，删除已登记的合并段分支；这是服务对 GitHub 只读的唯一例外，显式关闭 train 时服务保持只读。
- 落地拒绝与错误经 train 边界映射为 `apperr.Error`（`type` 为 `urn:devflow:<code>`）：GitHub 分支保护或必需检查拒绝映射为 409 `branch-protected`，GitHub 不可达、认证失败、限流分别映射为 `github-error`（502）、`auth-error`（502）、`rate-limited`（503，保留 `Retry-After`），停止期间返回 `stopping`（503），其余按最终 29-code 目录映射；不使用旧错误类型或前缀。非快进拒绝保留 target 原内容，按对账规则恢复，不把未知落地结果误报为已落地。

## 约束

- target 分支必须保持线性历史，不允许合并提交；禁止强制覆盖 target 上已有的提交。
- 落地必须按接收顺序推进；前序失败、作废或外部修改会级联影响后续未落地合并段。
- 分支保护与仓库权限由项目维护者在 GitHub 配置；默认灵活模式下未声明 required checks 时不因缺少保护拒绝，声明 `required_status_checks` 的严格模式下必需检查未通过或缺失时拒绝为 `branch-protected`。
- 服务不自动回滚已经落地的内容，需要恢复时由会话提交新的紧急修复合并段。

# 检查与失败动作

## 问题陈述

合并段必须由项目 CI 检查。检查失败后，engineer 需要根据失败证据选择重跑、接受或作废；系统不判断失败原因。

## 范围

- 为合并段触发项目 CI。
- 按项目声明的 required checks 判定检查结果。
- 检查失败后的重跑、接受与取消。
- 失败超时处理。

### 范围之外

- CI 的构建、测试与 runner 管理。
- 失败原因的分类与间歇测试的识别。
- issue 的创建与状态管理。
- 落地与断枝的处理，见[落地与断枝](prd-landing.md)。
- 把检查失败和作废告知会话，见[通知](prd-notice.md)。

## 参与者

- engineer 会话：读取失败证据，选择重试、接受或取消。
- GitHub Actions：执行项目 CI。
- 项目维护者：维护项目 CI 与 required checks。
- devflow 服务：在 train 模块启用时（`train.enabled` 缺省 `true`，显式 `false` 关闭运行时）通过共享 GitHub 客户端创建检查请求、读取 job 与日志，并重跑失败的 job。

## 功能需求

### REQ-checking-001

系统必须为每个接收的合并段触发项目 CI 检查。

- **验收**：每个开始检查的合并段都有一个对应的检查请求，该请求在合并段接收后、获得资源准入时创建；资源不足、暂停或断枝等待中的已接收合并段可以没有检查请求。正常和紧急提交在接收后立即开始检查，不等待下一次轮询；轮询间隔按配置推进检查。检查请求的标题以合并段的 `tag` 开头（工作流约定 `tag` 写 issue 号，如 `#41`），合并段没有 `tag` 时标题不带；标题不超过 GitHub 的长度上限。`tag` 逐字为 `#N` 时，检查请求的正文另起一行链到该 issue。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceSubmitStartsCheck`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformancePollInterval`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSourcesUnionAndSingleSources`、`internal/testkit/l1/train/resources_test.go` `TestResourcesReservationRelease`、`internal/testkit/l1/train/resources_test.go` `TestResourcesRunLevelChecks`

### REQ-checking-002

系统必须使用项目声明的 required checks 判定合并段是否通过，不得维护自己的检查清单。

- **验收**：分支保护或 ruleset 声明 required checks 时，只有这些检查参与判定；两者都有时取并集，只有一种来源时用这一种来源，分支保护读取受限而无法读取时退回 ruleset 的 required checks；同一检查有多次运行时以最新一次为准，并区分 check run、commit status 与 app 绑定关系。没有保护规则时，检查请求上的全部检查都算必须通过。GitHub 以 422 因必需检查拒绝落地或以带保护标记的 403 拒绝时映射为 `branch-protected`，不绕过保护。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/host/l3/train_normal_journey_test.go` `TestUnrelatedWorkflow`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSourcesPlanUnavailableProtection`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSourcesUnionAndSingleSources`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksBindingAndCommitStatusIdentity`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksQueryFilterUsesLatest`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSegmentAndTargetRules`、`internal/testkit/l1/train/protection_test.go` `TestProtectionRejectsLanding`、`internal/testkit/l1/train/protection_test.go` `TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`

### REQ-checking-003

检查尚未全部完成时，系统不得把合并段判定为通过或失败。

- **验收**：仍有 required check 未完成，或者分页读取没有取全时，合并段保持检查中，不进入通过或失败；检查判定之后才结束的 workflow run 在之后被补记，不影响已形成的判定。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/run_after_test.go` `TestRunEndingAfterDecision`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSourcesPlanUnavailableProtection`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksSourcesUnionAndSingleSources`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksBindingAndCommitStatusIdentity`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksQueryFilterUsesLatest`

### REQ-checking-004

全部 required check 完成后，任一 required check 失败时，合并段必须停在失败状态，等待调用方选择动作。

- **验收**：失败后合并段不再自动通过或落地，直到调用方选择重试、接受或取消，或超过配置时限按失败超时规则自动作废。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_failure_resources_test.go` `TestRetryFailure`、`internal/testkit/l2/train/failure_timeout_test.go` `TestFailureTimeout`、`internal/testkit/l1/train/checks_sources_test.go` `TestChecksQueryFilterUsesLatest`

### REQ-checking-005

合并段停在失败状态时，系统必须提供失败 job、测试、结论、日志链接与相对落点的变更文件。

- **验收**：调用方查询失败合并段时能读到上述证据，足以判断失败是否与变更相关；日志尾部最长保留 1 MiB，重复的失败测试去重并有上限，变更文件在事件载荷中有上限，日志格式不匹配时保留 job 与结论等元数据，缺少 diff 时有后备证据并记录边界。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_failure_resources_test.go` `TestRetryFailure`、`internal/host/l3/train_normal_journey_test.go` `TestUnrelatedWorkflow`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceLogFormats`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceTailTruncatesToOneMiB`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceDedupAndLimit`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceDiffFilesCappedInEvent`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceNoMatchPreservesMetadata`、`internal/testkit/l1/train/failure_evidence_test.go` `TestFailureEvidenceMissingDiffFallback`

### REQ-checking-006

调用方必须能重跑失败合并段中的失败 job。

- **验收**：重跑后失败的 job 重新执行，合并段回到检查中；重跑只覆盖失败的 job 集合，不重跑整轮；调用方断开时已经开始的事务仍真实完成并记录结果；重跑不等待 tick、提交与落地的网络操作。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_failure_resources_test.go` `TestRetryFailure`、`internal/host/l3/train_normal_journey_test.go` `TestUnrelatedWorkflow`、`internal/host/l3/train_branch_invariants_test.go` `TestBranchInvariants`、`internal/testkit/l2/train/caller_actions_test.go` `TestRetryFailedSegmentL2Path`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledRetryStillApplies`

### REQ-checking-007

调用方必须能接受失败，让合并段继续走向落地。

- **验收**：接受后合并段进入通过状态并等待前序落地；系统记录接受理由；接受只改变 train 的本地记录与事件，不改 GitHub 上的检查结果，也不绕过分支保护；接受操作在 GitHub 变慢或配额用完时仍及时生效，调用方断开时已经开始的事务仍真实完成。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_failure_resources_test.go` `TestAcceptFailure`、`internal/testkit/l2/train/caller_actions_test.go` `TestAcceptFailedSegmentL2Path`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledAcceptStillApplies`、`internal/testkit/l2/train/failure_timeout_test.go` `TestFailureTimeout`、`internal/testkit/l1/train/protection_test.go` `TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`

### REQ-checking-008

调用方必须能取消失败合并段。

- **验收**：取消后失败合并段与所有后续未落地段作废，下一基点回退；取消不等待被阻塞的 tick 或同步，调用方断开时已经开始的事务仍真实完成。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestCancelCascade`、`internal/host/l3/train_branch_invariants_test.go` `TestBranchInvariants`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`

### REQ-checking-009

失败合并段超过配置的时限没有动作时，系统必须作废该合并段与所有后续未落地合并段。

- **验收**：超过 `train.failure-timeout` 时限后，该段与后续段都作废，下一基点回退；事件记录超时作废；已接受的合并段不再超时，手动暂停不延长已开始的失败时限；作废之后才出现的检查运行仍被记录并取消一次，但不计入报告中的检查运行与等待直方图。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/failure_timeout_test.go` `TestFailureTimeout`、`internal/testkit/l2/train/run_after_test.go` `TestRunAppearingAfterVoid`

### REQ-checking-010

重跑后再次失败时，合并段必须重新停在失败状态，并提供更新后的证据。

- **验收**：第二次失败后合并段仍为失败，证据包含新的检查结果与尝试次数。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_failure_resources_test.go` `TestRetryFailure`、`internal/testkit/l2/train/caller_actions_test.go` `TestRetryFailedSegmentL2Path`

### REQ-checking-011

按编号查询一个合并段时，系统必须说明这个合并段自己的检查失败现在是否成立，成立时给出它最近一次失败的证据。

- **验收**：检查失败的合并段查询结果为失败成立并带失败证据；重试或接受之后为不成立，不带证据，重试之前的证据不再返回；作废不改变这一项，所以超时作废的合并段中，自己失败的为成立并带证据，受前序失败连累的为不成立。
- **状态**：已实现
- **端到端测试**：`internal/train/segment_query_test.go` `TestSegmentQueryStates`、`internal/testkit/l2/train/segment_query_test.go` `TestSegmentQueryL2`

## 外部接口需求

- `train.status`、`train.segment`、`train.retry`、`train.accept`、`train.cancel` 通过 `/api/v1/trains` 与 `devflow` MCP 工具提供；项目由可选 `project` 解析，HTTP 无会话时必须显式提供。
- 共享 GitHub 客户端位于 `internal/external/github`，由 external 提供，external 与 train 共用同一实现；它只在 train 启用时用于检查请求、落地和清理的写入（train 缺省启用，显式 `train.enabled: false` 关闭），读取 required checks、runner、workflow run、job 与日志。
- GitHub 客户端内部的 `github.Error` 在 train 边界映射为共享 `apperr.Error`：`Auth` 映射为 `auth-error`（502），`RateLimited` 映射为 `rate-limited`（503，保留 `Retry-After`），`BranchProtected` 映射为 `branch-protected`（409），`NotFound` 映射为 `not-found`（404），`Conflict` 映射为 `conflict`（409），其余映射为 `github-error`（502）。上下文取消和超时保留为 `timeout`/`stopping` 等最终目录错误，不出现旧错误类型或别名。

## 约束

- 项目托管在 GitHub，CI 在 GitHub Actions 上执行；required checks 来自分支保护与 ruleset，取两者并集；两者都没有时，检查请求上的全部检查都算必须通过。
- 失败原因由调用方判断，系统只收集证据并执行调用方选择的重试、接受或取消；服务不得自动决定失败动作。
- 检查调度受 target 容量、暂停与断枝状态约束；暂停不中断已经在跑的检查，已经在跑的结果继续记录。

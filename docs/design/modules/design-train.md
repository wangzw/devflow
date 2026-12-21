# train 模块

`train` 位于 `internal/train`，是合并列车的运行时。它为每个已登记项目维护一个项目内服务，管理目标队列、合并段的检查请求、落地和清理，并通过 [external](design-external.md) 的共享 GitHub REST 客户端读写 GitHub。模块默认关闭，只有配置里设置 `train.enabled: true` 时才由 [host](design-host.md) 装配；未启用时服务行为与未接入合并列车时相同。启用后，对 GitHub 的写操作只用于检查请求、落地时更新目标分支引用，以及清理分支和检查请求。

完整的合并列车设计文档属于任务 3，目前尚未完成。本文件补审计修复涉及的运行时约定、必需检查保护和两条有意偏差，并列出对应测试。

## 运行时概览

`Manager` 为每个已登记项目建立一个 `Service`，随着项目登记变化创建、替换或停止项目内服务。启用后所有已登记项目都使用合并列车，没有按项目单独开关。`Manager.Start` 校验项目配置并建立运行时，等待 GitHub 的工作放在后台，不阻塞启动。`Manager.Stop` 取消同步循环和运行中的操作，在有界的清理时限内等待各项目服务停止；超时后管理器保持停止中，下一次 `Stop` 继续收尾。

每个 `Service` 负责一个项目内的目标分支。目标分支各有一个 actor，actor 逐个执行任务，使提交、监听注册和目标修改不会交错；开启检查、同步和定时 tick 通过工作锁与 actor 协调。`Sync` 等待一次 tick 完成，最多等 30 秒，超时返回 `timeout`，并且不写审计事件。合并段从 `accepted` 进入 `checking`，检查完成后成为 `passed` 或 `failed`，也可以 `voided`；落地后成为 `landed`。

tick 读取目标分支的提交和必需检查，观察 check run、commit status 和 workflow run，按结果推进合并段。失败的合并段收集失败的检查、job 日志里的失败测试和改动文件列表，写入 `train_failures` 和 `segment_failed` 事件。对失败段执行 `train.accept` 只修改本地 SQLite：把合并段改成 `passed`，记录 `accepted_failure` 和原因，追加 `segment_passed`，不访问 GitHub，也不改变检查结果。

合并段的检查和清理通过 `train_actions` 中的 pending 动作完成，包括创建检查请求、关闭检查请求、删除分支和取消运行。动作执行器按创建次序处理到期的动作，失败时按退避时间重试。落地意图由目标 tick 核对，落地成功后在一个事务里更新目标分支和合并段，追加 `segment_landed`，并写入 `delete_branch` 和 `close_check_request` 两个清理动作。

最终对外错误统一使用共享的 `internal/apperr.Error` 和 `urn:devflow:<code>` 命名空间，不保留旧错误包、旧前缀或兼容别名。train 的错误值已迁到该契约，本文件按最终契约记录。每个 train 操作的响应声明都包含 `stopping` 的 503，`train.watch` 的流前失败也通过 `apperr` 的同一个响应器返回。服务停止打断 `Sync` 时返回 500，错误码 `internal`，标题 `Internal Server Error`，`detail` 为 `internal server error`；管理器停止中拒绝新操作时返回 503，错误码 `stopping`，标题 `Service Unavailable`，`detail` 为 `train is stopping`。

## 容量轮询

`newCapacityPoller(s, arb)` 只在 `s == nil` 或 `arb == nil` 时返回 nil。其余情况，包括没有配置 `SelfHostedLabels` 也没有配置 `MaxConcurrentJobs` 的默认配置，都会构造容量轮询器。`New` 构造服务时不做 GitHub、凭据或 goroutine 工作，轮询器在 `Start` 之后才启动。

轮询器每隔 `PollInterval` 刷新一次容量，未配置时使用 20 秒，`Start` 先等一个间隔再刷新，重复 `Start` 不会多起循环。`Stop` 取消循环并等待退出，`WaitIdle` 等待正在进行的刷新结束并等待 arbiter 队列清空。

每轮刷新都读取 hosted 的 `InProgressJobs` 数量；配置了 `SelfHostedLabels` 时同时读取 self-hosted runner 容量。读取成功后更新 arbiter 快照，失败时记录警告并保留原快照。无论快照是否更新成功，每轮都调用 `ExpirePending(now, interval)`，把过期的 pending reservation 通过对应目标 actor 的 try-tick 交还，默认配置下也会执行。

测试覆盖：

- `TestTickExtensionRegistrationAndWiring`、`TestCapacityPollerDisabledConfiguration`、`TestCapacityPollerRefreshUpdateAndStop`、`TestCapacityPollerWaitIdleAndHandBackExpired`、`TestCapacityPollerDefaultConfigHandsBackExpired`
- `TestBootstrapRuntimeRebuildReconcileAndIdempotence`、`TestBootstrapRuntimeErrorPathsAndStartLifecycle`
- `TestTickHookRegistrationPreservesSiblingHooks`

## 停机与 pending 动作

后台扩展的启动和停止次序固定为 `[cleanupLoop, actionExecutor, capacityPoller, runFollower]`。`Service.Stop` 先取消服务工作上下文，等待正在进行的 `Sync` 工作、tick 和启动 goroutine，再按上述次序停止扩展，最后让各目标 actor 退出。停止被调用方的截止时间打断时返回错误并保留停止中状态；tick 释放后再次调用 `Stop` 可以完成清理。

动作执行器停止后不再启动 worker，`Kick` 不生效，`ReconcilePending` 返回 `errServiceStopping`，`WaitIdle` 不处理待执行的行。`Enqueue` 拒绝独立写入，包括 `tx == nil` 和传入根数据库连接的情况，返回 `errServiceStopping` 并且不写行。由调用方活动事务持有的写入仍然允许，判断依据是底层连接为 SQL 事务（`txIsTransaction`）。这类行在调用方提交前不可见，提交后保持 pending，回滚则不留行。

停机期间，落地完成事务里的清理动作、`startCheck` 写入的 `create_check_request`、run-follower 写入的 `cancel_run` 以及重试等事务内动作都可以随调用方事务提交。提交后的 pending 行在停机期间不调用处理函数或 GitHub，重启后按动作执行器顺序各处理一次。落地完成、检查开始、run-follower 取消和组合重启的测试分别是 `TestStopPreservesLandingCleanupPendingActions`、`TestStopPreservesStartCheckPendingAction`、`TestStopPreservesRunFollowerCancelPendingAction` 和 `TestStopRestartProcessesTxPendingActions`。

从参考实现迁入并适配的停止和 tick 测试覆盖：

- `TestStopInterruptsBlockedTickAndRestartLands`：`Stop` 在时限内打断阻塞的 tick，`TickNow` 返回 `errServiceStopping`，新服务在同一数据库上可以落地该合并段。
- `TestStartContextCancelInterruptsSyncWithServiceStopLog`：取消 `Start` 的上下文会打断正在运行的 `Sync`，返回 500 内部错误，只记录一条 INFO 日志 `train sync interrupted by service stop`，不记录 ERROR 或 `train request canceled by caller`，停止后 `Cancel` 仍然可用。
- `TestStopTimesOutWhileTickIgnoresCancellation`：tick 忽略取消时 `Stop` 超时返回 `context.DeadlineExceeded`，释放 tick 后第二次 `Stop` 成功，不残留 actor goroutine。
- `TestStopInterruptsBlockedTickAndWaitingSync`：`Stop` 同时释放阻塞的 tick 和等待工作锁的 `Sync`，等待的 `Sync` 返回 500，目标分支末端读取次数保持为 1。

动作执行器停止与事务写入的测试见 `TestActionExecutorAllowsTxEnqueueWhileStopped`、`TestActionExecutorRejectsStandaloneEnqueueWhileStopped`、`TestActionExecutorStoppedTxRollback`，以及既有的 `TestActionExecutorStopAndAfterStopBehavior`、`TestActionExecutorStopWhileWorking`、`TestActionHandlerStoppingSuppressesCall`、`TestActionQueueEnqueueTransactionCommitAndRollback`。

## 必需检查保护与落地

分支保护是可选的：目标分支可以有分支保护但不声明 `required_status_checks`，也可以没有分支保护。未声明或不存在时，共享 REST 客户端返回 `RequiredChecks{All: true}`，`Checks` 和 `Sources` 为空（见 [external](design-external.md)）；`train` 按默认灵活模式运行，merge-train 仍执行并评估提交上观察到的全部 check run 和 commit status，`train.accept` 之后的下一次 tick 可以正常落地，不出现 `blocked_by=branch_protected`。严格模式由 GitHub 的 `required_status_checks` 声明选择，不需要新增 train 配置项。目标分支声明并强制执行必需检查时，GitHub 对不满足要求的更新引用请求返回 422；带保护标记的 403 也归为 `BranchProtected`。

共享 REST 客户端把带保护标记的 403，以及以下必需检查保护消息和大小写、空白差异的等价写法归类为 `BranchProtected`：`Required status check "<name>" is failing.`、`Required status check "<name>" is expected.`、`Required status check "<name>" is queued.`、`Required status checks must pass`。REST 客户端内部的 `github.Error` 不引入 `apperr`，分类细节见 [external](design-external.md)。

`train` 在边界把 `BranchProtected` 映射为共享的 `apperr.Error`：错误码 `branch-protected`，类型 `urn:devflow:branch-protected`，状态 409，统一目录标题 `branch protected`，`detail` 为 GitHub 返回的消息。不沿用旧前缀，也不提供兼容别名。目标分支声明并强制执行必需检查时，失败、缺失或排队中的必需检查都仍被拒绝，落地和 `train.accept` 都不能绕过它。

严格模式下，落地被必需检查保护拒绝时，land 动作记录为失败，`error_kind` 为 `branch-protected`，结果里保留 GitHub 消息；合并段保持 `passed` 且不结束；目标分支的 `target_head`、`last_landed_head` 和 `next_base` 都不变；不产生 `segment_landed` 事件；`status` 中该段显示 `blocked_by=branch_protected`，`blocked_detail` 为 GitHub 消息。保护规则修好或必需检查通过后，下一次 tick 会重新认领并创建新的落地动作。`train.accept` 只把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，不改变 GitHub 上的检查结果，也不绕过分支保护，之后的落地仍按 GitHub 是否拒绝更新引用判断；只有 GitHub 以 422 因分支保护或必需检查拒绝落地，或以带保护标记的 403 拒绝时，才走 `branch-protected`。落地因保护被拒绝时不产生 `segment_landed`、失败或作废事件，流程靠等待的 subagent 读 `train.status` 发现保护：每轮 `train.events` 返回和等候到期都读一次 `train.status`，看到合并段仍是 `passed` 而 `blocked_by=branch_protected` 时立即交回；engineer 告诉 architect 目标分支声明了必需检查保护（严格模式），取消合并段并用同一批准重建，新合并段重新运行必需检查。已经知道目标分支声明了必需检查保护的（事先知道 GitHub 声明了 `required_status_checks`，或者读到过 `blocked_by=branch_protected`），engineer 不再放行。

`RequiredChecks.All=true` 时，目标分支检查只看关联 `push` workflow run 的 check run；项目没有 push 触发的工作流检查时，目标检查保持 `checking`，不打开断枝。需要目标断枝的项目应让目标分支声明必需检查，或者让 CI 在目标分支产生 push 检查。

测试见 `TestLandingRequiredStatusCheckProtected`、`TestLandingProtectionWithoutRequiredStatusChecks`、`TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun`、`TestRequiredChecksMergeAndSources`、`TestRequiredChecksErrors`、`TestProtectionAndRulesetReads` 和 `TestPushRestrictionAndRequiredCheck422`：`TestLandingRequiredStatusCheckProtected` 验证严格模式下必需检查 422 阻止落地以及 `train.accept` 只修改 SQLite、不绕过分支保护；`TestLandingProtectionWithoutRequiredStatusChecks` 验证保护存在但没有必需检查、保护不存在时接受失败的合并段在 `train.accept` 后能正常落地；`TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun` 固定 `All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`；`TestRequiredChecksMergeAndSources` 覆盖 `required_status_checks` 为 `null`、字段省略、空对象、保护端点 404 和 ruleset 无声明时返回 `All=true` 且无来源，声明必需检查时保留身份与来源；`TestRequiredChecksErrors` 覆盖保护端点和 ruleset 的错误传播以及 404 处理；FakeGitHub 测试覆盖空必需检查保护或无保护时允许更新引用，声明必需检查时失败、排队或缺失返回 422。

## 上车和合并段检查

批准之后，engineer 或它启动的上车 subagent 在临时 worktree 或临时分支上，从 `train.status` 读到的目标分支最新 `next_base` 出发重放本单元提交，不改动已批准的工作分支；机械性冲突在合并段上用推理解决，并在登记 `boarded` 的 `note` 写明冲突和解决理由，直接提交合并段（REQ-engineer-022、REQ-engineer-050）。批准即上车授权，上车时不再送审或取得新批准，不因变基、解决冲突或修正机械问题重新运行本地测试。

`train.status` 或 `train.submit` 返回 `not-found` 时，是目标分支不存在或没有登记；`train.submit` 的目标不在允许列表里或返回 `max_targets` 时，是目标分支登记不了。engineer 遇到这些情况停止上车并告诉 architect，不重新构建也不重新提交。`train.submit` 收到的每个合并段都进入合并列车队列。merge-train 为每个新合并段运行目标分支要求的全部必需检查，不因合并段基于最新 `next_base` 重建、解决冲突或使用同一批准而跳过检查，也不复用旧合并段或批准前的检查结果（REQ-workflow-061）。

检查失败时，修正前后已批准的行为和测试的预期都不变的机械问题，例如格式、lint、导入、编译错误或漏掉的生成文件，由 engineer 在同一批准下修正后重建合并段：上车变基或冲突解决引入的见 REQ-engineer-029，工作分支上原有的同样处理（REQ-engineer-055）。失败合并段仍是开着的，不能直接修改它或对同一分支重复提交，engineer 先 `train.cancel` 停掉它、登记 `unboarded`，再从最新 `next_base` 重建并重新提交。合并段由工作分支上批准的提交和此前加的机械修正组成，修正作为单独的提交放在最上面；每次重建都从批准的提交出发，对着当前的 `next_base` 重新解决冲突，再从最近一次上车的合并段分支上取来仍需要的修正提交，不重放最近一次的合并段本身。最近一次上车的合并段分支是修正的存放处，用同一批准重建时，旧合并段分支等新合并段被接收之后再删，单元落地时由 merge-train 删除最后那个合并段分支（REQ-engineer-055）。每次重新提交都重新运行全部必需检查。修正要改测试的预期或阈值、行为、公开接口、范围或验收标准的，以及失败说明已批准行为有缺陷的，由 engineer 同样先下车并按返工返回 architect（REQ-engineer-029、REQ-engineer-055）。`internal/train` 的提交、检查和落地逻辑不因这套流程改变。

## 有意偏差

下面两条是宿主有意保留的偏差，不是遗漏。除非宿主重新决定，不应改回参考实现的行为；任务 3 的完整设计文档会保留并展开这两条。

1. 时长取下限时，非正数归零。`internal/train/runtime_helpers.go` 的 `floorReportDurationSeconds` 在 `d <= 0` 时返回 0，正数向零取整到秒。参考实现在负数时向下取整，会产生负的 `duration_seconds`。`AcceptedAt` 晚于落地时刻的时钟偏差因此在 `segment_landed` 事件和报告里都得到 `duration_seconds=0`，报告的直方图和中位数也不会出现负数。测试见 `TestWI5RuntimeHelpersFloorReportDuration`、`TestLandingNegativeDurationClampsToZero` 和 `TestReportNegativeDurationClampsToZero`。
2. 构建失败证据时遇到上下文取消，不写入不完整的失败记录。`internal/train/evidence.go` 的 `buildSegmentFailure` 在提取改动文件时遇到上下文取消或截止时间错误会返回错误，`internal/train/check_lifecycle.go` 的 `finalizeCheckFailed` 将其作为上下文错误返回，不提交事务。合并段因此保持 `checking`，不产生 `train_failures`、`segment_failed` 事件或部分 diff，下一次正常的 tick 会重新尝试并记录完整的失败证据。非上下文的 diff 读取错误仍带着空 diff 继续记录失败。测试见 `TestEvidenceBuildSegmentFailureCanceled`、`TestEvidenceDiffFailure`、`TestEvidenceBuildSegmentFailure`、`TestCheckLifecycleContextAndStopping`、`TestCheckLifecycleCanceledFinalizeLeavesChecking` 和 `TestCheckLifecycleCanceledFinalizeRetriesOnNextTick`。

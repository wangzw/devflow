# 提交与队列

## 问题陈述

多个已验收的工作分支等待落地时，需要按顺序提交，避免重复检查和反复 rebase，并允许紧急修复插入到队列中间。

## 范围

- 已验收工作分支作为合并段的提交。
- 普通提交的落点校验与接收顺序。
- 紧急合并段的插入。
- 合并段的取消。

### 范围之外

- 分支是否已验收；这由 engineer 会话与项目维护者判断。
- 工作分支的 rebase 与冲突解决。
- 业务优先级与紧急程度的判断。
- 合并段的检查和落地，见[检查与失败动作](prd-checking.md)和[落地与断枝](prd-landing.md)。

## 参与者

- engineer 会话：构建并提交合并段，取消尚未落地的合并段。
- 项目维护者：决定允许的 target 与落点。
- devflow 服务：在 train 模块启用时（`train.enabled` 缺省 `true`，显式 `false` 关闭运行时），在服务进程内接收、校验和排队合并段。

## 功能需求

### REQ-queue-001

提交者必须能把一个已验收的工作分支作为合并段提交到指定 target。

- **验收**：提交成功返回合并段标识、接收时间与排队位置；接收时间以 UTC 的 RFC3339Nano 形式保存，在提交、快照和幂等重放中一致；服务不会检查未验收的内容。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/submit_accepted_at_test.go` `TestSubmitAcceptedAtNonUTCClock`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceSubmitStartsCheck`

### REQ-queue-002

系统必须按接收顺序排列同一 target 的合并段。

- **验收**：先后提交的两个合并段在快照中的顺序与提交顺序一致，落地也按这个顺序；不同 target 的合并段受容量约束时可以并发检查和推进，不会互相覆盖顺序。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/resources_test.go` `TestResourcesMultiTargetContention`、`internal/testkit/l1/train/resources_test.go` `TestResourcesMultiTargetAdmission`

### REQ-queue-003

普通提交必须声明它所基于的落点；系统必须拒绝基于过期落点的提交，并返回当前落点。

- **验收**：落点前进后提交旧落点，系统返回 409 `conflict` 并带 `next_base`；调用方可以据此重建并再次提交。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestConcurrentSubmitStaleBaseLinearAndBranchInvariants`

### REQ-queue-004

系统必须拒绝与当前落点没有线性关系的普通提交。

- **验收**：提交的提交历史不是当前落点的后代，或路径上包含合并提交时，系统拒绝并返回当前落点；校验不受本机 hostile git 配置和 `GIT_*` 环境变量影响。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestConcurrentSubmitStaleBaseLinearAndBranchInvariants`、`internal/host/l3/train_branch_invariants_test.go` `TestBranchInvariants`、`internal/testkit/l1/train/linear_hostile_test.go` `TestLinearHostileGitConfig`

### REQ-queue-005

提交者必须能取消一个尚未落地的合并段。

- **验收**：取消成功后，该合并段不再出现在未落地列表中，也不会落地。该段的落地可能已经发出而结果未知时，系统拒绝取消并说明原因；结果确定后，该段要么已落地，要么可以取消。取消操作不等待被阻塞的 `train.sync` 或 GitHub 请求。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestCancelCascade`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingEndToEnd`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingCancelLaterSegmentSucceeds`、`internal/testkit/l2/train/caller_actions_test.go` `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`

### REQ-queue-006

取消一个合并段必须同时取消它之后的所有未落地合并段，并把落点回退到前一个未落地合并段的末端。

- **验收**：取消中间合并段后，该段与所有后续段都作废；新落点等于前一个未落地段的末端，前面没有未落地段时等于 target 当前末端。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestCancelCascade`

### REQ-queue-007

提交者必须能插入一个紧急合并段，并指定它插在 target 当前末端或某个未落地合并段的末端之后。

- **验收**：提交紧急合并段后，它排在指定插入点之后；插入点之后的原未落地段全部作废。其中有落地结果未知的段时，系统拒绝提交并给出该段的标识；插入点在 target 当前末端时，所有原未落地段作废。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`、`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertAtTargetHeadVoidsOpenQueue`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingEndToEnd`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingUrgentSubmitResponses`

### REQ-queue-008

系统必须拒绝插入点不在 target 当前末端或未落地合并段末端的紧急提交。

- **验收**：使用其他提交作为插入点时，系统拒绝并返回可用的插入点；落地结果未知的合并段作为参照时按紧急提交的未知落地规则处理。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingUrgentSubmitResponses`

### REQ-queue-009

同一分支已有不同内容的未落地合并段时，系统必须拒绝新的提交，直到旧合并段取消或落地。

- **验收**：同一分支以新内容再次提交时，系统拒绝；旧合并段取消或落地后，可以再次提交。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_cancel_concurrency_test.go` `TestConcurrentSubmitStaleBaseLinearAndBranchInvariants`、`internal/host/l3/train_branch_invariants_test.go` `TestBranchInvariants`

### REQ-queue-010

系统必须记录每个合并段的提交者与调用方提供的关联标识，并在快照与事件中回带。

- **验收**：合并段快照始终带 `requested_by` 与 `tag`；`segment_accepted` 事件带这两项，其余段级事件带 `segment_id` 与 `target` 供关联；服务不解释关联标识的含义，也不据此判断是否已验收。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/submit_accepted_at_test.go` `TestSubmitAcceptedAtNonUTCClock`

## 外部接口需求

- train 的提交、取消、状态、配置和同步 operation 都位于服务唯一的 HTTP 监听上，HTTP 路径前缀为 `/api/v1/trains`，同时经名为 `devflow` 的 MCP 服务（`/mcp`）以 `mcp__devflow__train_*` 工具提供；`train.watch` 只提供 HTTP SSE。
- 每个 train operation 都接受可选查询参数 `project=owner/repo`；省略时使用当前会话的默认项目，HTTP 调用没有会话时必须显式提供。项目无效返回 `invalid-argument`，不存在返回 `not-found`。
- 错误统一使用 `internal/apperr.Error`，`type` 为 `urn:devflow:<code>`，错误码来自最终 29-code 目录；参数错误或 target 不在允许模式内返回 `invalid-argument`（400），项目或 target 不存在返回 `not-found`（404），队列已满返回带 `capacity` 扩展的 409 `conflict`，落点过期返回带 `next_base` 的 409 `conflict`，状态冲突返回 `invalid-state`（409），不返回旧错误包或旧前缀。GitHub 客户端的错误只在 train 边界映射为 `apperr.Error`。

## 约束

- 项目托管在 GitHub，CI 在 GitHub Actions 上执行；target 分支必须保持线性历史，不允许合并提交。
- 服务缺省装配合并列车模块（`train.enabled` 缺省 `true`），显式 `train.enabled: false` 才关闭；关闭时没有 train 路由、工具、事件来源和后台工作，全新或纯基线数据目录没有 train 迁移和 schema 指纹，已有数据目录记录了 train 迁移时已发布的 train 迁移仍作为休眠 schema 参与迁移和指纹，pending train 迁移照常执行，表和记录保留。
- 项目之间只共享服务进程与数据库连接，不共享队列、容量或事件；同一项目中不同 target 的队列与事件按 target 隔离。

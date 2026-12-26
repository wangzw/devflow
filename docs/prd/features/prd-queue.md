# 提交与队列

## 问题陈述

多个已验收的工作分支等待落地时，需要按顺序提交，避免重复检查和反复 rebase，并允许紧急修复插入到队列中间。

## 范围

- 已验收工作分支作为合并段的提交。
- 普通提交的落点校验与接收顺序。
- 紧急合并段的插入。
- 合并段的取消。
- 队列从满到空出位置时的记录。
- 提交前的提交窗口：申请、排队、连续提交几段、释放和时限。

### 范围之外

- 分支是否已验收；这由 engineer 会话与项目维护者判断。
- 工作分支的 rebase 与冲突解决。
- 业务优先级与紧急程度的判断。
- 合并段的检查和落地，见[检查与失败动作](prd-checking.md)和[落地与断枝](prd-landing.md)。
- 把合并段的结果告知会话，见[通知](prd-notice.md)。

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

### REQ-queue-011

系统必须记下提交每个合并段的会话；提交者自报的标识文本不得用来认定提交的会话。

- **验收**：会话 engineer-1 提交一个合并段，`requested_by` 写成 engineer-2；该合并段找不到对应单元时，它的检查失败通知发给 engineer-1，不发给 engineer-2（通知的接收者见[通知](prd-notice.md)）。没有会话的 HTTP 提交不记会话，照常接收。同一分支与末端的重复提交保留第一次记下的会话。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-queue-012

调用方必须能按合并段编号查询一个合并段，不论它尚未落地、已落地还是已作废。

- **验收**：查询返回合并段的 target、分支、base、末端提交、关联标识和当前状态，以及是否带着失败被接受；已作废的另给出作废原因、调用方给的原因文字和作废时间，已落地的另给出落地时间。一个合并段经 `train.cancel` 作废之后，把时间推进到超过 `train.event-retention`、未超过 `train.history-retention`，事件已经清理，再查询它，作废原因、原因文字和作废时间与作废当时查询的结果相同。服务升级之前作废的合并段，作废事件在升级时仍保留的，升级之后查询给出与事件相同的作废原因和原因文字；作废事件在升级之前已经清理的，只给出作废时间，作废原因与原因文字为空。编号属于别的项目、不存在，或记录已过历史保留期时返回 `not-found`；查询不改变任何状态，GitHub 不可达时照常返回。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-queue-013

一个有效 target 由满员变为不满时，系统必须记下一条列车空出位置的事件；满员指未落地合并段数不少于当时生效的容量上限。未落地合并段数减少和重启时调高容量上限，都可能让 target 由满员变为不满。服务从不记录是否满员的版本升级时，有未落地合并段的 target 必须按升级之前满员对待，升级之前满员、升级时调高容量上限的 target 因此同样记下这条事件。target 已经失效时不得记。

- **验收**：`train.train-capacity` 为 2，target 上已有两个未落地合并段，第三个提交因队列已满被拒绝；其中一个落地或作废之后，事件里出现一条 `target_capacity_available`，带 target、当时的未落地合并段数 1 与容量 2，经 `observe.changes` 读得到；之后未落地合并段数从 1 降到 0 时不再产生。同样的两个未落地合并段、第三个提交被拒绝之后，把 `train.train-capacity` 改为 3 并重启服务，启动之后事件里出现一条带未落地合并段数 2 与容量 3 的 `target_capacity_available`，再提交第三个合并段被接收；容量不变的重启不产生。容量改小之后重启，未落地合并段数超过容量，再一次落到容量以下时同样产生一条。target 分支被删除、未落地合并段全部作废时不产生。从不记录是否满员的版本升级：升级之前 `train.train-capacity` 为 2，target 上有两个未落地合并段，第三个提交被拒绝；升级时把容量改为 3，升级之后第一次启动，事件里出现一条带未落地合并段数 2 与容量 3 的 `target_capacity_available`；同一项目里另一个升级之前只有一个未落地合并段的 target，升级之后第一次启动也产生一条，带未落地合并段数 1 与容量 3；没有未落地合并段的 target 不产生；之后容量不变的重启都不产生。会话怎样得知可以重新提交，见[通知](prd-notice.md)。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-queue-014

系统必须允许全局和按项目设置提交窗口的时限，缺省 5 分钟，必须大于 0；调用方必须能读到生效的时限。

- **验收**：不设置时 `train.config` 的 `submit_window_timeout` 为 `5m0s`；项目覆盖为 `2m` 时那个项目读到 `2m0s`，其他项目仍是缺省；设为 `0s` 时启动按 `config-error` 拒绝，写明键路径和原值。
- **状态**：已实现
- **端到端测试**：`internal/host/train_config_test.go` `TestTrainConfigAllKeysGlobalAndProject`、`TestTrainConfigInvalidValues`；`internal/train/config_op_test.go` `TestConfigResponseEffectiveConfig`

### REQ-queue-015

调用方必须能从 target 的快照看到提交窗口：谁持有、申请了几段、已经接收几段、什么时候到期，以及按申请先后排队的会话。

- **验收**：engineer-1 持有窗口、申请 2 段、已接收 1 段，engineer-2、engineer-3 先后排队，`train.status` 的 `submit_window` 给出 engineer-1 的 `tag`、`requested_by`、`segments` 2、`submitted` 1、`granted_at`、`expires_at`，`waiting` 依次是 engineer-2、engineer-3；没有未结束的窗口时为 `null`；已结束的窗口不出现。
- **状态**：已实现
- **端到端测试**：`internal/train/status_test.go` `TestStatusSubmitWindow`、`internal/testkit/l2/train/submit_window_test.go` `TestSubmitWindowClaimReleaseL2`

### REQ-queue-016

会话必须能为一个 target 申请提交窗口，写明要连续提交的段数，缺省为 1，最多为容量上限；同一 target 同一时刻只有一个持有者，后来的按申请先后排队；同一会话重复申请得到原来的窗口；认不出会话的申请必须拒绝。

- **验收**：engineer-1 申请得到持有；engineer-2、engineer-3 先后申请，排在第 1、第 2 位，看得到持有者的 `tag`、`requested_by` 和到期时刻；engineer-2 再申请仍是原来的窗口和排位；段数为 0 或超过容量的申请被拒绝；没有会话的 HTTP 申请返回 `no-session-key`；目标分支暂停或满员时照样能申请。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/submit_window_test.go` `TestSubmitWindowClaimReleaseL2`

### REQ-queue-017

没有持有者时申请必须立即得到窗口，持有的窗口结束时排在最前的会话必须同时得到窗口；得到时给出当时的下一基点，到期时刻为得到时刻加时限，并记下事件。

- **验收**：engineer-1 申请时立即得到，应答带 `next_base` 和到期时刻，事件里有一条 `queued` 为假的 `submit_window_granted`；engineer-1 释放，engineer-2 同时得到窗口，事件里有一条 `queued` 为真的 `submit_window_granted`，到期时刻从这时算起。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/submit_window_test.go` `TestSubmitWindowClaimReleaseL2`

### REQ-queue-018

会话必须能释放自己在一个 target 上持有或排队的窗口；释放持有的窗口必须交给下一个排队的会话；没有窗口时返回不存在。

- **验收**：engineer-1 释放持有的窗口，事件里有一条原因为 `released` 的 `submit_window_ended`，带申请的段数和已接收的段数，engineer-2 得到窗口；engineer-3 释放排队中的窗口，只退出队列，不产生授予；再释放一次返回 `not-found`。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/submit_window_test.go` `TestSubmitWindowClaimReleaseL2`

### REQ-queue-019

别的会话持有一个 target 的提交窗口时，系统必须拒绝其他会话以普通方式提交到这个 target，写明持有者和当前下一基点；持有者的提交被接收时，系统必须计入窗口，数够申请的段数时结束窗口并交给下一个排队的会话；紧急提交不受窗口影响。

- **验收**：engineer-1 持有窗口，engineer-2 以普通方式提交被拒，应答带 engineer-1 的 `tag`、`requested_by`、到期时刻和 `next_base`；没有会话的提交同样被拒；engineer-1 申请 2 段，第一段被接收之后窗口仍归它、到期时刻不变，第二段被接收之后窗口结束、原因为 `submitted`，排队的 engineer-2 同时得到窗口；engineer-1 以过时的基点提交被拒时窗口不变；engineer-3 的紧急提交在 engineer-1 持有期间照常接收；没有人持有窗口时提交照旧先到先接收。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/submit_window_test.go` `TestSubmitWindowSubmitL2`

### REQ-queue-020

持有的窗口到了到期时刻，系统必须结束它并交给下一个排队的会话。

- **验收**：时限 5 分钟，engineer-1 得到窗口后提交了 2 段中的 1 段、之后没有动作，下一个轮询周期内窗口以 `expired` 结束，事件写明已接收 1 段和那一段的编号，排队的 engineer-2 得到窗口，到期时刻从得到时算起；engineer-1 之后再提交得到 `submit window is held`。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l1/train/submit_window_test.go` `TestSubmitWindowExpiresOnTick`

## 外部接口需求

- train 的提交、取消、按编号查询、状态、配置、同步以及申请和释放提交窗口的 operation 都位于服务唯一的 HTTP 监听上，HTTP 路径前缀为 `/api/v1/trains`，同时经名为 `devflow` 的 MCP 服务（`/mcp`）以 `mcp__devflow__train_*` 工具提供。
- 每个 train operation 都接受可选查询参数 `project=owner/repo`；省略时使用当前会话的默认项目，HTTP 调用没有会话时必须显式提供。项目无效返回 `invalid-argument`，不存在返回 `not-found`。
- 错误统一使用 `internal/apperr.Error`，`type` 为 `urn:devflow:<code>`，错误码来自最终 29-code 目录；参数错误或 target 不在允许模式内返回 `invalid-argument`（400），项目或 target 不存在返回 `not-found`（404），队列已满返回带 `capacity` 扩展的 409 `conflict`，落点过期返回带 `next_base` 的 409 `conflict`，别的会话持有提交窗口返回带 `window_holder` 与 `next_base` 的 409 `conflict`，标题 `submit window is held`，状态冲突返回 `invalid-state`（409）；申请和释放提交窗口要求能认出的会话，缺会话键或会话标识未登记返回 401，会话标识已被接替或已注销返回 410，错误原样沿用 `no-session-key`、`not-registered` 与 `taken-over`，不返回旧错误包或旧前缀。GitHub 客户端的错误只在 train 边界映射为 `apperr.Error`。

## 约束

- 项目托管在 GitHub，CI 在 GitHub Actions 上执行；target 分支必须保持线性历史，不允许合并提交。
- 服务缺省装配合并列车模块（`train.enabled` 缺省 `true`），显式 `train.enabled: false` 才关闭；关闭时没有 train 路由、工具、事件来源和后台工作，全新或纯基线数据目录没有 train 迁移和 schema 指纹，已有数据目录记录了 train 迁移时已发布的 train 迁移仍作为休眠 schema 参与迁移和指纹，pending train 迁移照常执行，表和记录保留。
- 项目之间只共享服务进程与数据库连接，不共享队列、容量或事件；同一项目中不同 target 的队列与事件按 target 隔离。

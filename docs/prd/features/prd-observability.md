# 观测与报告

## 问题陈述

调用方需要知道 target 当前状态、每个合并段为什么没有推进、发生了什么变化，以及过去一段时间的落地与失败情况；Dashboard、CLI 和外部观测者也必须读到稳定的视图、事件、报告与指标。

## 范围

- target 快照与单段阻塞原因。
- 增量事件的按位置回读。
- 已结束合并段的历史、报告与指标。
- [通知](../../glossary.md)从保存到第一次交给接收会话的时延指标。
- 生效配置与 target 来源。
- observe 只读 HTTP 投影与缺省启用、显式关闭的装配边界。

### 范围之外

- dashboard 的视觉设计。
- 指标后端、告警规则与告警系统。
- 通过 observe 修改合并列车状态或触发对账。
- observe OpenAPI fragment；phase 4 才加入，Task 3 的 `/openapi.json` 不包含 observe 路径。

## 参与者

- engineer 会话：读取状态与失败证据，从[通知](prd-notice.md)得知合并段的结果和目标分支的变化。
- 项目维护者：查看配置、历史与断枝。
- 观测者：通过 Dashboard、CLI 或只读 HTTP 端点读取状态、报告与指标。
- devflow 服务：train 模块在启用时（缺省启用，显式关闭时停用运行时）提供状态与事件，observe 模块缺省启用（显式 `observe.enabled: false` 关闭，启用要求 train 启用），把 train 的只读读取结果投影为只读视图、报告与指标。

## 功能需求

### REQ-observability-001

调用方必须能查询 target 的当前末端、下一落点、未落地合并段、可用资源、断枝与暂停状态。

- **验收**：一次查询返回上述全部内容，且与最近一次检查结果一致；`train.status` 返回当前快照，`observe.trains` 返回所有已知 target 的 FleetView，`observe.train` 返回单个 target 的 TrainView。JSON observe 路由为 `GET /api/v1/observe/trains` 与 `GET /api/v1/observe/trains/{target}`，必须显式给出 `project`，不读取会话默认项目；应答带 `devflow.observe.fleet/v1` 或 `devflow.observe.train/v1` schema、`X-Devflow-Observe-Schema` 与 `X-Devflow-Observe-Cursor` 头。`observe.train` 的 ETag 为弱 ETag，忽略各合并段的 `age_seconds` 计算，命中 `If-None-Match` 时返回 304 且无应答体。单个 target 读取失败时 fleet 中该项 `phase` 为 `unknown`，全部失败返回 `external-unavailable` 502。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainsContract`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainsPartialFailure`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainsAllFailed`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainContract`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainBreakageView`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainETag`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveViewsTwoProjectIsolation`、`internal/observe/handlers_test.go` `TestObserveTrainsFullFleetView`、`internal/observe/handlers_test.go` `TestObserveTrainFullViewAndETag`、`internal/observe/handlers_test.go` `TestObserveTrainIfNoneMatch304AndHeaders`、`internal/observe/views_test.go` `TestProjectTrainViewMapping`、`internal/observe/views_test.go` `TestFleetEntryFromStatus`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceMultiTargetConcurrency`、`internal/testkit/l2/train/status_availability_test.go` `TestStatusAvailabilityWhileGitHubRequestIsSlow`、`internal/testkit/l2/train/resources_test.go` `TestResourcesMultiTargetContention`、`internal/testkit/l2/train/resources_test.go` `TestResourcesSelfHostedCapacity`、`internal/testkit/l2/train/resources_test.go` `TestResourcesProjectIsolation`、`internal/testkit/l2/train/resources_test.go` `TestResourcesGrowth`、`internal/testkit/l1/train/resources_test.go` `TestResourcesCapacityFormulas`、`internal/testkit/l1/train/resources_test.go` `TestResourcesPendingVisible`、`internal/testkit/l1/train/resources_test.go` `TestResourcesDemandPerPool`、`internal/testkit/l1/train/resources_test.go` `TestResourcesPendingExpiry`、`internal/testkit/l1/train/resources_test.go` `TestResourcesReservationRelease`、`internal/testkit/l1/train/resources_test.go` `TestResourcesRestartRebuild`、`internal/testkit/l1/train/resources_test.go` `TestResourcesRunLevelChecks`

### REQ-observability-002

调用方必须能查询每个未落地合并段没有推进的原因。

- **验收**：每个未落地段都带一个阻塞原因和对应数值或关联标识，按固定优先级取第一个成立的原因，包括失败待动作、分支保护、断枝、暂停、资源不足、前序未落地和等待检查；对应数值或标识写入阻塞详情，例如资源池与可用量、前序合并段 id、未完成 required check 数或保护规则消息。观测视图保留相同的阻塞原因与详情。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainBreakageView`、`internal/observe/views_test.go` `TestSegmentPhaseMapping`、`internal/observe/views_test.go` `TestTargetPhasePriority`、`internal/observe/views_test.go` `TestProjectBreakagePausedResources`、`internal/testkit/l2/train/resources_test.go` `TestResourcesMultiTargetContention`、`internal/testkit/l2/train/resources_test.go` `TestResourcesAdmissionOrdering`、`internal/testkit/l2/train/resources_test.go` `TestResourcesSelfHostedCapacity`、`internal/testkit/l1/train/resources_test.go` `TestResourcesCapacityFormulas`、`internal/testkit/l1/train/resources_test.go` `TestResourcesPendingVisible`、`internal/testkit/l1/train/resources_test.go` `TestResourcesDemandPerPool`、`internal/testkit/l1/train/resources_test.go` `TestResourcesPoolConflict`、`internal/testkit/l1/train/resources_test.go` `TestResourcesMultiTargetAdmission`、`internal/testkit/l1/train/resources_test.go` `TestResourcesRunLevelChecks`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingPauseReportsSegmentID`

### REQ-observability-003

调用方必须能读取自某个位置之后的增量事件。

- **验收**：在事件保留期内，使用上次返回的位置继续读取，不重复也不遗漏其后的变化；没有新变化时返回空结果；该位置之后有事件已被清理时 `observe.changes` 返回 `cursor-expired` 与可用位置。`observe.changes` 使用 `GET /api/v1/observe/trains/{target}/changes`，必须显式给出 `project`；`cursor` 省略时从当前最新位置开始，`wait` 取 0 到 30 秒，`next_cursor` 为下一页起点，`has_more` 标明分页截断，事件 schema key 为 `devflow.observe.event/v` 并带 `schema_version`。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_report_changes_test.go` `TestObserveChangesContract`、`internal/testkit/l2/train/retention_test.go` `TestRetention`、`internal/observe/handlers_test.go` `TestObserveChangesMinimalContractAndParsing`、`internal/observe/handlers_test.go` `TestObserveRoutesPreserveCursorExpiredAndTimeout`、`internal/observe/http_contract_test.go` `TestObserveEventsPreserveCursorExpiredAndTimeout`、`internal/observe/http_contract_test.go` `TestObserveParseCursorWaitSinceAndDecodeTarget`

### REQ-observability-004

事件必须覆盖合并段接收、检查开始与结束、失败、重试、接受、作废、落地、target 暂停、恢复、断枝开关与外部改动。

- **验收**：上述每一类变化都产生一个可读事件，事件带 target 与相关合并段的定位信息；事件类型至少包括 `segment_accepted`、`segment_retry_requested`、`run_started`、`run_finished`、`segment_failed`、`segment_passed`、`segment_voided`、`segment_landed`、`target_breakage_opened`、`target_breakage_closed`、`target_paused`、`target_resumed`、`target_changed_externally`、`target_missing`。`observe.changes` 输出固定外封装字段（`cursor`、`schema`、`type`、`at`、`target`、`segment_id`、`known`、`payload`），`payload` 保留已知稳定字段和未知字段。每种已知类型的 `payload` 带这种事件的全部字段，值为零或空的字段也带上，例如 `segment_voided` 带被作废合并段的 `branch` 与 `head`，`segment_passed` 的 `accepted_failure` 为假时带 `false`；提交合并段的会话和引起事件的会话不出现在 `payload` 里。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_report_changes_test.go` `TestObserveChangesContract`、`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/host/l3/train_cancel_concurrency_test.go` `TestCancelCascade`、`internal/host/l3/train_cancel_concurrency_test.go` `TestPauseResumePauseIntakeSchedulingAndLanding`、`internal/host/l3/train_external_urgent_test.go` `TestUrgentInsertionAndBreakageLifecycle`、`internal/host/l3/train_external_urgent_test.go` `TestExternalChangeVoidsOpenSegments`、`internal/host/l3/train_external_urgent_test.go` `TestNonFastForwardLandingConflictReconciles`、`internal/testkit/l2/train/run_after_test.go` `TestRunEndingAfterDecision`、`internal/testkit/l2/train/run_after_test.go` `TestRunAppearingAfterVoid`、`internal/observe/handlers_test.go` `TestObserveChangesMinimalContractAndParsing`、`internal/host/l3/train_targets_followup_test.go` `TestReportPerformance`、`internal/train/event_test.go` `TestEventDocumentedZeroValues`、`internal/observe/changes_payload_test.go` `TestChangesProjectedPayloadFieldsMatchStableTable`

### REQ-observability-005

调用方必须能查询已结束合并段的历史与指标。

- **验收**：报告包含落地范围（每项带 `base` 与 `head`）、作废与取消原因、检查运行次数与时长、首轮通过率、提交到落地的耗时和断枝历史，每个落地与作废条目都带提交时的 `tag`；还包含重试操作次数、urgent 插入次数、检查运行与 required check 耗时分布、检查等待、落地等待、失败等待、合并段总耗时与断枝时长。检查运行的次数与时长包括合并段判定之后才结束的运行，不包括服务自己停掉的运行。`duration_seconds = landed_at - accepted_at`；`first_pass` 的分母为已落地合并段数，分子为首次检查运行即通过且未 retry 或 accept 的已落地段数，报告同时返回分子与分母。CI 优化明细随报告的 MCP 工具 `train.report` 返回；`observe.report` 聚合单 target 或全部 target 并保留合计与 `errors`。指标通过 `GET /api/v1/observe/metrics` 以 Prometheus 文本提供，也可上报 OpenTelemetry；指标名只为 `devflow_*` 与 `devflow_observe_*`，统一带 `project=owner/repo` 标签且标签值使用已登记项目的规范名称，未解析到已登记项目或格式不合法的观察请求不保留指标系列，OTel 作用域为 `devflow`，`service.name` 缺省为 `devflow` 且可配置。指标路由只在 observe 有效启用且 `observe.metrics=true` 时注册（缺省 observe 启用时只设置 `observe.metrics: true` 即可），运行在 `api` 端点，不提供 ops `/metrics`；省略 `project` 时采集全部已登记项目。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_report_changes_test.go` `TestObserveReportContract`、`internal/testkit/l2/observe/observe_report_changes_test.go` `TestObserveReportEmptyView`、`internal/testkit/l2/train/retention_test.go` `TestRetention`、`internal/testkit/l2/train/run_after_test.go` `TestRunEndingAfterDecision`、`internal/testkit/l2/train/run_after_test.go` `TestRunAppearingAfterVoid`、`internal/host/l3/train_targets_followup_test.go` `TestReportPerformance`、`internal/host/l3/train_targets_followup_test.go` `TestRunFollowupMetricsAllowWorkflowRunAttempt`、`internal/observe/handlers_test.go` `TestObserveReportMinimalContractAndSinceValidation`、`internal/observe/handlers_test.go` `TestObserveReportFullViewSingleAndCrossTarget`、`internal/observe/handlers_test.go` `TestObserveReportPartialFailureErrors`、`internal/observe/handlers_test.go` `TestObserveReportAllFailedAndConfigErrors`、`internal/observe/handlers_test.go` `TestObserveReportSinceTargetAndProjectValidation`、`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsEndpointPrometheusContentTypeAndEmpty`、`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsEndpointProjectAndTargetFilters`、`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsEndpointFailureAndDisabled`、`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsEndpointAcceptNegotiation`、`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsReportSamplesPrometheusAndFilters`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectGaugesFromStatusAndReportWithProjectLabels`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectReportHistogramsValidatedAgainstCatalog`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectProcessHistogramsFromReader`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectAllProjectsAndProjectFilter`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectPartialAndTotalFailure`、`internal/observe/metrics_collect_test.go` `TestMetricsCollectTimeoutAndAppErrMapping`、`internal/observe/prometheus_test.go` `TestRenderPrometheusMetricFamiliesHelpAndType`、`internal/observe/otel_test.go` `TestObserveOTelCallbackScopeAndInstrumentDefinitions`、`internal/observe/otel_test.go` `TestObserveOTelCallbackObservesProjectLabeledSamples`、`internal/metrics/catalog_test.go` `TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata`、`internal/metrics/catalog_test.go` `TestCatalogUsesDevflowMetricNamesOnly`、`internal/train/report_test.go` `TestReportValidationAndDefaultWindow`、`internal/train/report_test.go` `TestReportSegmentTags`、`internal/train/report_test.go` `TestReportFirstPassRates`、`internal/train/report_test.go` `TestReportChecksExcludesTargetHeadAndMedian`、`internal/train/report_test.go` `TestReportRetriesUrgentByEvents`、`internal/train/report_test.go` `TestReportBreakagesOpenClosedAndWindow`、`internal/train/report_test.go` `TestReportChecksExcludeServiceCancelledRuns`

### REQ-observability-006

调用方必须能查询生效配置与每个 target 的来源。

- **验收**：查询结果区分配置声明的 target 与自动纳入的 target，但不返回 GitHub 凭据；`train.config` 返回 `default_target`、`allowed_targets`、`max_targets`、每个 target 的 `source`（`configured` 或 `implicit`）及全部生效 train 配置；`observe.trains` 的每个 `FleetEntry` 也带 `source`。配置包含全局 `train.*` 与按项目覆盖后的有效值，但绝不包含 token 或凭据内容。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observe_views_test.go` `TestObserveTrainsContract`、`internal/testkit/l2/observe/observe_views_test.go` `TestObserveViewsTwoProjectIsolation`、`internal/observe/handlers_test.go` `TestObserveTrainsFullFleetView`、`internal/host/train_config_test.go` `TestTrainConfigAllKeysGlobalAndProject`、`internal/host/train_config_test.go` `TestEffectiveTrainConfigPrecedenceAndIsolation`、`internal/host/train_integration_test.go` `TestTrainIntegrationLazyAuth`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostDaemonManagedAndLayout`、`internal/observe/http_contract_test.go` `TestObserveCauseTextRedactsCredentials`

### REQ-observability-007

调用方必须能手动触发一次对账。

- **验收**：触发后系统重新读取 GitHub 与远端分支状态，并返回这次对账后的观测时间；`train.sync` 等待当前 tick 并在结束后返回 tick 之后的观测时间，到期或断开时立即应答且未开始的 tick 不再执行，已经开始的 tick 继续执行并可能已写入部分结果，调用方用 `train.status` 确认；同步超时返回 504 `timeout` 并保留状态，tick 结果先于超时到达时返回成功。observe 不触发对账，继续只读 `train.status` 与事件。
- **状态**：已实现
- **端到端测试**：`internal/train/sync_test.go` `TestSyncWaitsForTickAndReturnsPostTickObservedAt`、`internal/train/sync_test.go` `TestSyncTimeoutReturns504AndKeepsState`、`internal/train/sync_test.go` `TestSyncResultWinsOverTimeout`、`internal/train/sync_test.go` `TestSyncRecoversInvalidTarget`、`internal/train/sync_test.go` `TestSyncValidationAndUnregisteredTarget`、`internal/train/sync_test.go` `TestSyncProjectIsolation`、`internal/testkit/l2/train/unknown_landing_test.go` `TestUnknownLandingEndToEnd`、`internal/testkit/l2/train/caller_actions_test.go` `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`、`internal/testkit/l2/train/status_availability_test.go` `TestStatusAvailabilityWhileGitHubRequestIsSlow`

### REQ-observability-008

合并列车的事件必须只经 `observe.changes` 对外按位置回读；train 不得对外提供事件订阅、事件流或事件读取工具，会话从[通知](prd-notice.md)得知合并段的结果和目标分支的变化。

- **验收**：MCP 的 `tools/list` 里没有读取合并列车事件的工具，服务不声明合并列车的 MCP 事件类型，HTTP 上没有读取或流式推送合并列车事件的 train 路由；`observe.changes` 仍按位置返回保留期内的事件，取用和断开都不改变合并段、检查与落地状态；observe 端点不导出 MCP 工具，事件 schema key 为 `devflow.observe.event/v`，Task 3 的 `/openapi.json` 不包含 observe 路径。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-observability-009

系统必须按配置的保留期清理已结束的历史与事件，未落地的合并段与待完成的外部动作不得删除。

- **验收**：超过 `train.history-retention`（缺省 90 天，最短 30 天）的已结束合并段、检查运行、失败证据、完成的外部动作被清理；超过 `train.event-retention`（缺省 90 天，最短 30 天）的事件按 `train.cleanup-interval`（缺省 1 小时，最短 1 分钟）清理；未落地合并段与 pending 动作保留；清理不影响未完成的合并段状态；清理在同一事务里推进 `cleaned_event_id`；`observe.changes` 在位置之后有事件已被清理时返回 `cursor-expired`，位置等于 `cleaned_event_id` 仍然有效；事件编号与 target 游标在清理后继续递增。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/retention_test.go` `TestRetention`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBCascadeCleanupDeletesChildren`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBEventSequenceSurvivesCleanup`、`internal/testkit/l2/observe/observe_report_changes_test.go` `TestObserveChangesContract`、`internal/observe/handlers_test.go` `TestObserveRoutesPreserveCursorExpiredAndTimeout`、`internal/observe/http_contract_test.go` `TestObserveEventsPreserveCursorExpiredAndTimeout`

### REQ-observability-010

已通过的合并段落地时被目标分支的保护规则拒绝，以及目标分支上未结束的合并段从满员降到容量以下时，系统产生的事件必须同样经 `observe.changes` 按位置回读，事件类型分别是 `segment_blocked` 和 `target_capacity_available`。

- **验收**：已通过的合并段落地时被目标分支的保护规则拒绝，`observe.changes` 返回一条 `segment_blocked`，带 target 和合并段编号，`known` 为真，`payload` 带 `blocked_by` 和 `detail`；满员的目标分支上一个合并段落地，未结束的合并段降到容量以下，`observe.changes` 返回一条 `target_capacity_available`，带 target，合并段编号为空，`known` 为真，`payload` 带 `open` 和 `capacity`；两条事件都在保留期内按位置读得到，读取不改变合并段和目标分支的状态。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/observe/observability_changes_events_test.go` `TestObservabilityChangesNewEventTypes`

### REQ-observability-011

系统必须记录每条通知从保存到第一次交给每个接收会话的时延，按交付途径区分：订阅推送、会话因唤醒消息或推送的事件而来的查询、其余查询。每个接收会话对每条通知至多记一次，不论经哪条途径、以什么次序交出；不属于任何项目的通知不记。

- **验收**：`observe.metrics` 开启时，engineer-1 查询取到单元 12 落地的通知，`devflow_notification_delivery_seconds` 在 `channel="poll"` 下多一个样本，带这条通知所属项目的 `project`；再次取到同一条，样本数不变。engineer-2 带唤醒编号的查询取到的通知记在 `channel="poll_after_wake"` 下。订阅推送给 engineer-3 的通知记在 `channel="subscription"` 下，engineer-3 随后因这次推送查询取到同一条，不再记。不属于任何项目的通知被取到之后，没有样本。服务升级之前已经产生的通知，升级之后被取到时不记样本。查询以错误结束、没有返回通知时，不记样本，之后成功取到这条通知时照常记一次。`observe.metrics` 关闭时，查询通知照常。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/notices/delivery_metrics_test.go` `TestNotificationDeliveryMetricsPollAndNoRepeat`、`TestNotificationDeliveryMetricsWokenChannel`、`TestNotificationDeliveryMetricsDisabledStillDelivers`、`TestNotificationDeliveryMetricsCatalogOutput`，`internal/notify/delivery_test.go` `TestEventsDeliveryFirstQueryWritesDeliveredAtAndPollSample`、`TestEventsDeliveryWokenQueryUsesPollAfterWakeChannel`、`TestEventsDeliveryDoesNotSampleRepeatedOrAlreadyDeliveredRows`、`TestEventsDeliverySampleOnlyAfterCommitRollsBackOnProjectionError`、`TestEventsDeliverySkipsZeroProjectAndResolvesCurrentProjectName`、`TestEventsDeliveryChannelConstants`、`TestEventsDeliveryWithoutRecorderStillWritesDeliveredAt`、`TestEventsDeliverySkipsRowsBackfilledByMigration`、`TestEventsDeliveryClampsNegativeLatencyToZero`、`TestEventsDeliveryProjectLookupFailure`，`internal/metrics/catalog_test.go` `TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata`，`internal/observe/metrics_collect_test.go` `TestMetricsCollectProcessHistogramsFromReader`，`internal/observe/metrics_endpoint_test.go` `TestObserveMetricsEndpointNotificationDeliveryHistogram`，`internal/notify/module_test.go` `TestNotifyModuleOptionalMetricsRecorder`，`internal/testkit/l2/notices/subscription_test.go` `TestNoticeSubscriptionWrittenReport`、`TestNoticeSubscriptionWrittenFailure`，`internal/testkit/l2/observe/observe_metrics_subscription_test.go` `TestObserveMetricsNotificationDeliverySubscription`，`internal/notify/subscription_wake_state_test.go` `TestSubscriptionWakeStateTracksWrittenUnionAndAllCandidate`、`TestSubscriptionWakeStateEffective`，`internal/testkit/scenarios/notices/subscription_wake_test.go` `TestNotifySubscriptionWakeMetrics`，`internal/testkit/l2/observe/subscription_delivery_metrics_test.go` `TestObserveSubscriptionDeliveryMetricsChannels`；上述为服务侧测试，真实会话端到端验收未完成

## 数据需求

- 合并列车状态以 train 的 SQLite 表为准；observe 只读投影，不复制状态，不产生事件。观测视图从 train 的只读快照、事件与报告派生，不直接读取 GitHub。
- 事件外封装包含 `cursor`、`schema`、`type`、`at`、`target`、`segment_id`、`known` 与 `payload`；事件 schema key 为 `devflow.observe.event/v`，payload 带正整数 `schema_version`，同一主版本只允许追加字段与新增事件类型，删除、改名、改类型或改语义必须进入新的主版本。已知事件类型的稳定字段按 train 事件类型固定，未知类型保留原 payload 并标 `known=false`。落地被保护规则拒绝时的 `segment_blocked` 和列车空出位置时的 `target_capacity_available` 也是已知类型，经 `observe.changes` 照常交付，它们的产生条件见[落地与断枝](prd-landing.md)和[提交与队列](prd-queue.md)。
- 指标集合固定为 `devflow_*`（报告直方图与进程直方图）和 `devflow_observe_*`（observe 计数器），统一带 `project=owner/repo` 标签，标签值为已登记项目的规范名称；中间件与计数器只在项目解析为已登记项目后记录，未解析到已登记项目或格式不合法的请求不创建保留的指标系列；指标可由共享 `internal/metrics` 记录器收集，OTel 作用域为 `devflow`，`service.name` 缺省为 `devflow` 且可配置。Prometheus 输出按指标族排序并正确转义标签。
- 观测请求、指标采样与日志不得泄露 GitHub 凭据；错误原因中的凭据脱敏，`train.config` 与观测视图不返回 token。

## 外部接口需求

- observe 只提供只读 HTTP 端点，全部为 GET，路径前缀 `/api/v1/observe`：`observe.trains`（`GET /api/v1/observe/trains`）、`observe.train`（`GET /api/v1/observe/trains/{target}`）、`observe.changes`（`GET /api/v1/observe/trains/{target}/changes`）、`observe.report`（`GET /api/v1/observe/report`）和仅在有效的 `observe.enabled` 与 `observe.metrics` 同时为 true 时注册的 `observe.metrics`（`GET /api/v1/observe/metrics`）。前四个 JSON 路由的 `project` 必填且不使用会话默认项目；`observe.metrics` 的 `project` 可选，省略时采集全部已登记项目并带 `project` 标签。
- 端点版本用 `Accept: application/vnd.devflow.observe+json; version=1` 协商；省略 `Accept` 或省略版本取 1；请求的主版本不是 1 时以 `invalid-argument` 拒绝并附支持的 schema 信息。通用应答头包括 `Content-Type: application/json; charset=utf-8`（指标为 `text/plain; version=0.0.4; charset=utf-8`）、`X-Devflow-Observe-Schema: devflow.observe/v1`、`X-Devflow-Observe-Cursor`、弱 ETag、`Cache-Control: no-store`。`observe.train` 的弱 ETag 对 `TrainView` 各合并段 `age_seconds` 置零后的 JSON 编码取 SHA-256；`If-None-Match` 命中返回 304 且无应答体。
- observe 直接通过 `train.ManagerService` 解析项目，调用 train 的只读 status、report 与 config operation，并在进程内读取 train 的事件和事件位置，不经过 HTTP 重放，不读取 train 的 SQLite 表，不查询 GitHub，不持有状态，也不提供任何写入路由或 MCP 工具。每个请求继承调用方上下文，调用方断开时长轮询随之取消。
- 所有对外错误只用 `internal/apperr.Error`，`type` 为 `urn:devflow:<code>`，错误码来自最终 29-code 目录：参数或版本不合法返回 `invalid-argument`（400），项目或目标不存在返回 `not-found`（404），事件位置过期返回 `cursor-expired`（410），下游读取失败或超时返回 `external-unavailable`（502），等待超时返回 `timeout`（504），服务停止返回 `stopping`（503），其余按目录映射。共享 GitHub 客户端的内部错误只在 train 边界把 `github.Error` 映射为 `apperr.Error`，observe 不直接接触该类型。
- observe 不新增 OpenAPI 路径、不在 Task 3 的 `/openapi.json` 注册端点；phase 4 的未来 fragment 使用 `devflow.observe.*` 名称、确认的 Accept 与头，并且不暴露 MCP 工具。MCP 调用方使用 `mcp__devflow__train_*` 工具。
- 配置全部位于顶层 `observe.*`：`observe.enabled`（缺省 `true`，省略或空段落视为启用，显式 `false` 关闭）、`observe.page-size`（缺省 `200`，取 `1` 到 `1000`）、`observe.report-window`（缺省 `24h`，取 `1h` 到 `696h`）、`observe.metrics`（缺省 `false`，为 `true` 时要求 observe 有效启用；缺省 observe 启用时可直接设为 `true`，显式 `observe.enabled=false` 时按 `config-error` 拒绝）、`observe.metrics-timeout`（缺省 `2s`，必须大于 `0`）。配置即使在显式 `observe.enabled=false` 时也校验；有效的 `observe.enabled=true` 而 `train.enabled=false` 时按 `config-error` 拒绝启动，提示关闭 train 时必须同时设置 `observe.enabled: false`，不自动关闭 observe；其他非法配置同样按 `config-error` 拒绝启动。缺省配置（train 也缺省启用）装配 observe 模块、四个只读 JSON 路由与观察中间件，但不装配 metrics 模块或 OTel 回调（`observe.metrics` 缺省 `false`）；显式 `observe.enabled: false` 时不装配 observe 模块、路由、中间件、metrics 模块或 OTel 回调。Go 零值 `Config{}` 与测试 Harness 仍显式保持基线关闭，这是测试隔离基线，不是生产缺省。

## 约束

- 服务面向单用户本机使用，默认只监听回环地址；observe 不引入认证或授权，能连上监听地址的人都能读取视图、报告与指标。
- observe 缺省启用（`observe.enabled` 缺省 `true`），显式 `false` 才关闭；观察面启用要求 train 启用，train 关闭时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。`observe.metrics` 缺省 `false`，为 `true` 时依赖观察面有效启用。显式关闭时观测端点返回 404，且不注册任何 observe 路由、中间件、metrics 模块或 OTel 回调；已有数据目录记录了 train 迁移时，关闭 train 只停用运行时，已发布的 train 迁移作为休眠 schema 保留在迁移和指纹集内。
- 指标只在 `api` 端点的 `/api/v1/observe/metrics` 暴露，不提供 ops `/metrics`；不移植参考实现自带的 metrics 包，统一使用共享 `internal/metrics`。
- observe 的读取失败不改变 train 状态；单个 target 读取失败不影响 fleet 中其他 target 的展示，但全部失败时返回 `external-unavailable`。
- `observe.changes` 的读取不改变合并段、检查或落地状态；调用方断开或读取较慢只影响该调用自身。

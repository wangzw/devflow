# 合并列车运行与部署

## 问题陈述

合并列车在 engineer 会话之外持续检查并落地合并段，必须和 devflow 的账、通知、Dashboard 一样由同一个本机服务运行。运行数据要留在服务自己的数据目录，只在本机暴露，配置可核对且重启后生效；服务需要访问 GitHub CI，调用方不应持有 GitHub 凭据，崩溃、GitHub 不可达或调用方放弃请求时也不能丢失已接收的合并段。

## 范围

- devflow 单服务内的 train 模块：同一进程、SQLite 数据库、MCP 服务与监听。
- 合并列车的状态、锁、日志与临时文件所在位置。
- HTTP、MCP 与 MCP events 入口，项目范围和统一错误契约。
- 配置加载、重启生效与监听范围。
- GitHub 访问、懒加载凭据、崩溃恢复、GitHub 不可达与慢请求时的调用方动作。

### 范围之外

- 多租户、公网部署与多机共享。
- 模型推理与自动失败决策。
- GitHub 账号、仓库权限与分支保护的配置。
- 生成或管理 launchd plist、systemd unit 等托管配置。
- 导入旧独立状态目录；服务只读取 `<data-dir>/state.db`。
- observe 的视图、报告、指标与缺省启用/显式关闭细节，见[观测与报告](prd-observability.md)。

## 参与者

- 项目维护者或用户：安装托管配置、启动和停止服务、登记项目与目标分支、修改配置。
- engineer 会话：通过 `devflow` MCP 或 HTTP 调用合并列车。
- devflow 服务：持有单例锁、数据库、监听和缺省装配、可显式关闭的 train/observe 模块，按配置装配。
- GitHub 与 GitHub Actions：提供检查状态、runner 状态、仓库操作与 CI 执行。

## 功能需求

### REQ-train-operations-003

合并列车的状态、锁、日志、迁移安全快照与临时文件必须位于 devflow 服务的数据目录，项目克隆只用于只读校验与取出提交，不在克隆里写入运行数据。

- **验收**：服务数据目录只有锁、SQLite 数据库及其 WAL/SHM、schema 指纹、日志和迁移所需备份；目录权限为 0700，文件为 0600；项目克隆和远端在服务操作后保持干净；train 缺省启用，其表和迁移缺省声明并加入 schema 指纹，缺省配置首次启动已有非空基线数据库时迁移前由 host 保存一次安全快照并更新指纹，空数据库不备份，重复启动不备份也不改变指纹；显式关闭 `train.enabled: false` 时，全新或纯基线数据目录保持纯基线，已有数据目录记录了 train 迁移时已发布的 train 迁移仍作为休眠 schema 留在迁移清单和指纹集内，pending train 迁移照常执行，已有表和记录保留且不自动删除；没有待定 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在待定 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹，重新启用 train 同理，无待定迁移时不产生多余备份或指纹变化；旧独立服务留下的状态目录不导入。`devflow setup` 与 `serve --daemon` 不再提供，服务不改写用户的 launchd/systemd 配置。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostDaemonManagedAndLayout`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostLockAndMigrate`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostMigrateBackupAndFailure`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainProjectIsolation`、`internal/host/l3/train_fixture_test.go` `TestTrainFixtureTwoProjectIsolation`、`internal/testkit/l1/train/linear_hostile_test.go` `TestLinearHostileGitConfig`

### REQ-train-operations-004

调用方必须能通过 HTTP 接口、MCP 工具与 MCP events 事件订阅入口访问 train 能力；服务只有一个进程、一个名为 `devflow` 的 MCP 服务和一套 `/api/v1/trains` 路由。

- **验收**：普通能力通过 HTTP 与 MCP 工具调用结果一致；HTTP 路径前缀 `/api/v1/trains` 挂在 `api` 端点，MCP 服务为 `devflow`（`/mcp`），Claude Code 的工具名为 `mcp__devflow__train_*`。`train.watch` 只提供 HTTP SSE，不是 MCP 工具；事件订阅入口提供 `events/list` 与 `events/stream`，事件来源为 `train.event`，事件模型与 `train.events` 一致。项目范围由可选查询参数或 MCP 会话默认项目解析，HTTP 没有会话时必须显式提供 `project=owner/repo`；项目无效返回 400 `invalid-argument`，不存在返回 404 `not-found`。observe 端点只提供 HTTP，不导出为 MCP 工具；Task 3 的 `/openapi.json` 不包含 observe 路径。对外错误统一使用 `internal/apperr.Error`、最终 29-code 目录和唯一 `urn:devflow:<code>` 前缀；共享 GitHub 客户端内部的 `github.Error` 只在 train 边界映射为 `apperr.Error`，`external` 的读取失败映射为 `external-unavailable` 或 `invalid-argument`，服务停止时各 operation 可返回 `stopping`（503）。显式关闭 train 时，没有 train 路由、MCP 工具、`train.event` 和后台工作；全新或纯基线数据目录也没有 train 迁移和 schema 指纹贡献，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema 参与迁移和指纹。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/contract_manifest_test.go` `TestContractManifestOpenAPI`、`internal/testkit/l2/train/contract_manifest_test.go` `TestContractManifestToolsList`、`internal/testkit/l2/train/contract_manifest_test.go` `TestContractManifestEventsList`、`internal/testkit/l2/train/contract_manifest_test.go` `TestContractManifestEventGuardAndServer`、`internal/testkit/l2/train/entry_equivalence_test.go` `TestEntryEquivalenceOperationsMatch`、`internal/testkit/l2/train/entry_equivalence_test.go` `TestEntryEquivalenceWriteOperationsMatch`、`internal/testkit/l2/train/entry_equivalence_test.go` `TestEntryEquivalenceProblemDocuments`、`internal/testkit/l2/train/entry_equivalence_test.go` `TestEntryEquivalenceWatchStream`、`internal/testkit/l2/train/entry_equivalence_test.go` `TestEntryEquivalenceEmptyResultsAcrossSubscriptions`、`internal/testkit/l2/train/mcp_error_contract_test.go` `TestMCPErrorReplayAppErrorAndScalarLiterals`、`internal/testkit/l2/train/mcp_missing_body_test.go` `TestMCPMissingBodyReturnsOperationError`、`internal/host/train_integration_test.go` `TestTrainIntegrationOpenAPIAndMCPTools`、`internal/host/train_integration_test.go` `TestTrainIntegrationHTTPProjectScope`、`internal/host/train_integration_test.go` `TestTrainIntegrationTwoProjectsIsolation`、`internal/host/train_integration_test.go` `TestTrainIntegrationDisabledDefaultBaseline`

### REQ-train-operations-005

服务必须在启动时读取当前配置；修改配置后在下一次启动时生效，运行期间保持旧配置。train 的全局与项目配置、observe 的顶层配置即使模块关闭也会校验。

- **验收**：修改允许的 target、容量、轮询或资源设置并重启服务后，新设置生效；重启前保持旧设置。`train.enabled` 缺省 `true`（省略、空值或没有 `enabled` 键时启用），显式 `false` 关闭；其余 `train.*` 按全局设置并由 `train.projects.<owner/repo>` 按项目覆盖（匹配忽略大小写）；项目级 `enabled`、嵌套 `projects`、未知键（含 `train.default-target`、`train.github.*`、`train.observe.*`）和非法取值均按 `config-error` 拒绝；未匹配已登记项目的覆盖不生效。`observe.enabled` 缺省 `true`，显式 `false` 关闭；观察面有效启用要求 train 启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。`observe.metrics` 缺省仍为 `false`；默认观察面启用时只设置 `observe.metrics: true` 即可，显式 `observe.enabled: false` 与 `observe.metrics: true` 一起时按 `config-error` 拒绝；observe 配置全部位于顶层 `observe.*`。配置不从环境变量取值，服务不提供配置热更新（规则文件内容例外）。显式关闭 train 时不会把已记录的 train 迁移当作不认识的迁移拒绝：已发布的 train 迁移作为休眠 schema 保留，pending train 迁移照常执行，表和记录保留；没有待定 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在待定 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹；全新或纯基线数据目录保持纯基线，重新启用 train 同理，无待定迁移时不产生多余备份或指纹变化。Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭，不是生产缺省。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/config_reload_test.go` `TestConfigReload`、`internal/host/train_config_test.go` `TestTrainConfigDefaultsAndEffective`、`internal/host/train_config_test.go` `TestTrainConfigAllKeysGlobalAndProject`、`internal/host/train_config_test.go` `TestTrainConfigEnabledDefaultAndExplicit`、`internal/host/train_config_test.go` `TestTrainConfigEnabledInvalidValues`、`internal/host/train_config_test.go` `TestTrainConfigEnabledProjectRejected`、`internal/host/train_config_test.go` `TestEffectiveTrainConfigPrecedenceAndIsolation`、`internal/host/train_config_test.go` `TestEffectiveTrainConfigUnmatchedOverrideIgnored`、`internal/host/train_config_test.go` `TestTrainConfigInvalidKeys`、`internal/host/train_config_test.go` `TestTrainConfigInvalidValues`、`internal/host/train_config_test.go` `TestTrainConfigErrorOrdering`、`internal/host/config_observe_test.go` `TestConfigObserveDefaults`、`internal/host/config_observe_test.go` `TestConfigObserveValidationErrors`、`internal/host/config_observe_test.go` `TestConfigObserveMetricsRequiresEnabled`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostConfigErrorsMatrix`、`internal/host/l3/train_fixture_test.go` `TestTrainFixtureConfigAndBridge`；显式关闭 `train.enabled` 的配置覆盖以及已记录 train 迁移的数据目录关闭后仍正常启动并保留休眠 schema，由 host 集成测试按行为覆盖

### REQ-train-operations-006

合并列车与 observe 必须共用服务的唯一监听，缺省只监听本机回环地址；用户显式改地址时按配置监听，并承担非回环监听的访问边界。

- **验收**：缺省监听地址为 `127.0.0.1:40700`，从非回环地址无法连接；本机调用方可以连接。服务只有一个名为 `main` 的监听，`api` 端点承载 `/api`、`/mcp`、Dashboard 数据、回放和统计接口，train 与 observe 不另开端口；`ops` 端点只有 `/health`、`/ready`、`/openapi.json`，不提供 `/metrics`。显式配置的地址和端口被采用，端口不能为 0；所有端点校验 `Host` 请求头，非本机主机名或 IP 返回 403。服务不做身份认证，改成其他机器能连上的地址时，能连上的人都能读取和写入。
- **状态**：已实现
- **端到端测试**：`internal/host/config_test.go` `TestConfigDefaultsOnlyRules`、`internal/host/config_test.go` `TestConfigDottedListenerKeys`、`internal/host/start_test.go` `TestStartAddrAndLock`、`internal/host/http_test.go` `TestListenerEndpoints`、`internal/host/http_test.go` `TestListenerLocalHostname`、`internal/observe/module_test.go` `TestObserveModuleRegistersFiveAPIRoutes`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostConfigBoundaryValues`、`internal/host/l3/train_fixture_test.go` `TestTrainFixtureProcessLifecycle`

### REQ-train-operations-007

服务必须能在崩溃后恢复未完成的检查请求、落地、重跑与清理动作，不重复落地，不丢失已接收合并段。

- **验收**：在检查请求创建、落地更新引用、清理动作、取消运行或重跑失败 job 的过程中终止服务，重启后按持久化意图对账：结果已生效的不再重复执行，未生效的只执行一次，结果未知的保持待核实；已接收合并段按原顺序保留并继续落地。数据库约束、部分唯一索引、级联清理和事件序列在重启及清理后仍成立；资源预约与待完成动作在重启时重建。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryLandWalkthrough`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryLandNotApplied`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryCheckRequestCreate`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryLandingCleanupActions`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryCancelRun`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryRerunFailedJobs`、`internal/host/l3/train_crash_recovery_test.go` `TestCrashRecoveryPreservesAcceptedSegments`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBConstraintsSchemaMetadata`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBPartialUniqueAndRuntimeDedup`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBCascadeCleanupDeletesChildren`、`internal/testkit/l1/train/db_constraints_test.go` `TestDBEventSequenceSurvivesCleanup`、`internal/testkit/l1/train/resources_test.go` `TestResourcesRestartRebuild`

### REQ-train-operations-008

服务必须能从 GitHub 读取 required checks、runner 状态，并能重跑失败的 job；共享 GitHub 客户端只在 train 的检查请求、落地和清理中写入 GitHub。

- **验收**：服务能按项目声明判定检查，能发现可用的 self-hosted runner 并按标签汇总容量，能重跑失败 job；共享 GitHub 客户端位于 `internal/external/github`，由 external 提供，external 与 train 共用同一实现，写入仅限创建/关闭 check request、更新 target ref 与删除合并段分支，其他模块仍只读。GitHub 写入遇到限流保留 `Retry-After`，结果未知的动作不自动重发而是按意图对账；显式关闭 train 时服务保持对 GitHub 只读，不启用任何 train 写入操作。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsRequiredChecksRunnersAndRerun`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaults429RateLimitRecoversToFailure`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsActionRetryBackoffWindows`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaults5xxRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsTimeoutRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubUnreachableMatrix`、`internal/testkit/l2/train/resources_test.go` `TestResourcesSelfHostedCapacity`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformancePollInterval`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`

### REQ-train-operations-009

调用方不得需要持有 GitHub 凭据；GitHub 凭据只存在于服务进程内存与 `gh` 子进程环境，不在配置、数据库、日志或错误文字中。

- **验收**：调用方只使用服务提供的 MCP 或 HTTP 接口；共享客户端按需通过 `gh auth token --hostname github.com` 取得凭据并缓存，执行时去掉 `GH_TOKEN` 与 `GITHUB_TOKEN`，只使用本机已保存的登录；没有独立 token 环境变量或配置项。凭据只在内存和子进程环境里，配置、SQLite、日志、错误响应与报告均不返回凭据；错误中的秘密统一脱敏为 `[masked]`。服务启动本身不请求 GitHub token，也不因本机未登录而拒绝启动。
- **状态**：已实现
- **端到端测试**：`internal/host/train_integration_test.go` `TestTrainIntegrationLazyAuth`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostDaemonManagedAndLayout`、`internal/external/token_test.go` `TestTokenLazyAndCached`、`internal/external/token_test.go` `TestTokenFailureWrapsAuthAndRedacts`、`internal/external/token_test.go` `TestTokenConcurrentCallsShareCache`、`internal/observe/http_contract_test.go` `TestObserveCauseTextRedactsCredentials`

### REQ-train-operations-010

GitHub 不可达或变慢时，系统必须保留已接受状态，读取接口仍能返回持久化快照，并在恢复后继续；写操作按意图保留并在恢复后重试。

- **验收**：GitHub 返回 5xx、超时、分页失败、异常分页、认证失败或限流时，不丢失已接收合并段，不把读不到当成没有异常；`train.status` 等只读查询从 SQLite 快照返回，不被慢 GitHub 请求阻塞；恢复后继续检查、落地或失败处理。`external` 读取失败映射为 `external-unavailable` 或 `invalid-argument`；train 边界的 GitHub 错误分别映射为 `auth-error`（502）、`rate-limited`（503，保留 `Retry-After`）、`github-error`（502）、`branch-protected`（409）、`not-found`（404）、`conflict`（409），其余按最终 29-code 目录处理。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaults5xxRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsAuthErrorRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsPageFailureRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsPageFailureBoundedAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaults429RateLimitRecoversToFailure`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsTimeoutRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsRequiredChecksRunnersAndRerun`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubUnreachableMatrix`、`internal/testkit/l2/train/status_availability_test.go` `TestStatusAvailabilityWhileGitHubRequestIsSlow`、`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/train/sync_test.go` `TestSyncMapsGitHubErrorsToProblems`、`internal/train/sync_test.go` `TestSyncMapsBranchProtectedError`

### REQ-train-operations-011

缺少或失效的 GitHub 凭据不得阻止服务启动；需要访问 GitHub 时才取得凭据，取不到时返回 `auth-error` 并保留状态，修复登录后继续。

- **验收**：本机没有 GitHub 登录时，`serve` 正常启动并打开监听，不提前执行 `gh auth token`，登记项目、查询账和读取已有快照照常；第一次需要访问 GitHub 的操作返回 502 `auth-error`，错误文字不泄露秘密，已接收的合并段保留；用户重新登录后，下一次轮询或同步继续并完成检查或落地。`devflow migrate` 与项目登记所需凭据行为与 host/external 一致；此约定取代参考基线“缺少 GitHub 凭据时以配置错误退出”的行为。
- **状态**：已实现
- **端到端测试**：`internal/host/train_integration_test.go` `TestTrainIntegrationLazyAuth`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsAuthErrorRetainsAndResumes`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaults429RateLimitRecoversToFailure`、`internal/external/token_test.go` `TestTokenFailureWrapsAuthAndRedacts`、`internal/external/token_test.go` `TestTokenLazyAndCached`、`internal/external/register_test.go` `TestRegisterAuthenticatesOnce`、`internal/external/register_test.go` `TestRegisterCredentialsNotLeaked`

### REQ-train-operations-012

配置不合法时服务必须在打开监听、装配模块之前以退出码 2 失败并写明是哪一项；服务不生成 systemd unit 或 launchd plist，托管由用户安装。

- **验收**：写错监听地址、`train.*`、`observe.*`、数据目录或规则文件位置后启动 `serve`，进程以退出码 2 结束，标准输出为空，标准错误包含 `invalid configuration file <路径>:` 以及出错的键、值和原因，配置文件和项目保持原样，数据目录不留下运行状态和锁以外的文件，GitHub 不会收到请求。`devflow setup` 与 `serve --daemon` 被拒绝；数据目录迁移、`devflow migrate` 与 `serve` 共用单例锁和 schema 指纹。用户按 host 文档自行安装 launchd 或 systemd 配置，非零退出码由托管程序重启，正常停止的退出码为 0。
- **状态**：已实现
- **端到端测试**：`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostConfigErrorsMatrix`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostConfigBoundaryValues`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostDaemonManagedAndLayout`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostLockAndMigrate`、`internal/host/l3/train_host_lifecycle_test.go` `TestTrainHostMigrateBackupAndFailure`、`internal/host/config_test.go` `TestConfigInvalidCases`、`internal/host/start_test.go` `TestStartOrderAndLock`

### REQ-train-operations-013

调用方放弃请求时，系统不得在之后执行它，也不得把已执行的操作报告为失败。`train.sync` 是例外：到期或断开时立即应答，正在等锁或登记的 tick 不再执行，已经开始的 tick 继续执行并可能已经写入部分结果，调用方用 `train.status` 确认。

- **验收**：放弃时尚未执行的操作（提交、取消、暂停、恢复、重试、接受）不再执行；已经开始的操作返回真实结果，并在事务内照常提交，不因调用方断开回滚；没有调用方取消日志。`train.sync` 按上述例外处理，超时返回 504 `timeout` 并保留状态，tick 先完成时返回其后的游标与观测时间。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledPauseStillApplies`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledResumeStillApplies`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledRetryStillApplies`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledAcceptStillApplies`、`internal/testkit/l2/train/given_up_actions_test.go` `TestGivenUpCanceledSubmitStillAccepted`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubUnreachableMatrix`、`internal/train/given_up_actions_test.go` `TestActorAbandonedQueuedCancelDoesNotVoid`、`internal/train/given_up_actions_test.go` `TestPauseCanceledDuringCommitReturnsTrueResult`、`internal/train/given_up_actions_test.go` `TestCancelCascadeRollsBackWhenContextCanceledBetweenSegments`

### REQ-train-operations-014

GitHub 或 git 变慢时，取消、暂停、恢复、重试与接受必须及时生效。

- **验收**：GitHub 请求延迟、超时或配额用完期间，这些操作不等待 tick、提交与落地的网络操作，在超时时间内返回；取消落地结果未知的合并段时立即得到没有执行的答复；`train.status` 等只读查询仍可在慢 GitHub 请求期间返回快照；同步等待被阻塞时，取消等写操作不被同步阻塞。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/train/status_availability_test.go` `TestCallerActionsWhileGitHubIsSlow`、`internal/testkit/l2/train/status_availability_test.go` `TestStatusAvailabilityWhileGitHubRequestIsSlow`、`internal/testkit/l2/train/caller_actions_test.go` `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`、`internal/testkit/l2/train/caller_actions_test.go` `TestPauseResumeL2Path`、`internal/testkit/l2/train/caller_actions_test.go` `TestRetryFailedSegmentL2Path`、`internal/testkit/l2/train/caller_actions_test.go` `TestAcceptFailedSegmentL2Path`、`internal/testkit/l2/train/performance_timeout_test.go` `TestEventsTimeout`、`internal/testkit/l1/train/github_faults_test.go` `TestGitHubFaultsTimeoutRetainsAndResumes`

## 旧引用迁移映射

参考基线原有的 operations 编号按下表收敛到 devflow 的新位置；表中旧编号只作迁移记录，不作为当前有效契约。

| 旧引用（参考基线编号） | 新需求 | 处理说明 |
|---|---|---|
| operations 001 | `REQ-operations-001`、`REQ-operations-002`、`REQ-operations-003` | 每项目独立进程改为单服务进程管理全部项目；单例、项目隔离与会话退出后继续运行合并入既有 devflow 需求。 |
| operations 002 | `REQ-operations-001` | 同一项目的单实例约束并入整机单服务约束。 |
| operations 003 | `REQ-train-operations-003` | 项目目录内的状态、锁、日志与临时文件改为服务数据目录与 SQLite；项目克隆只读。 |
| operations 004 | `REQ-train-operations-004` | 保留 HTTP/MCP/events 入口，按单服务、单一 `devflow` MCP 和统一错误契约重写。 |
| operations 005 | `REQ-train-operations-005` | 保留启动读取配置、重启生效；补充 train 全局/项目覆盖和 observe 配置校验。 |
| operations 006 | `REQ-train-operations-006` | 保留缺省回环监听；改为单一监听由 train 与 observe 共用，显式配置其他地址时允许并明确安全边界。 |
| operations 007 | `REQ-train-operations-007` | 保留崩溃恢复，并纳入单服务 SQLite 约束和迁移备份。 |
| operations 008 | `REQ-train-operations-008` | 保留 required checks、runner 与失败 job 重跑；写入经共享 GitHub 客户端且只在 train 启用时可用。 |
| operations 009 | `REQ-train-operations-009` | 保留调用方不持有 GitHub 凭据；改为懒加载 `gh auth token`，不在配置/数据库/日志中保存。 |
| operations 010 | `REQ-train-operations-010` | 保留 GitHub 不可达时保留状态并恢复；补充只读快照与错误边界映射。 |
| operations 011 | `REQ-train-operations-011` | 由“缺凭据以配置错误退出”改为“无凭据可启动，GitHub 操作返回 502 `auth-error`”。 |
| operations 012 | `REQ-train-operations-012` | 不再生成 systemd unit；保留配置错误退出码 2，托管配置由用户安装，非零退出码由托管程序重启。 |
| operations 013 | `REQ-train-operations-013` | 保留放弃请求语义与 `train.sync` 例外，改用新套件测试。 |
| operations 014 | `REQ-train-operations-014` | 保留慢 GitHub/git 时调用方动作及时生效，并补充只读查询与同步隔离。 |

devflow 既有的运行与恢复需求编号保持不变；本表只把参考基线中重叠或仅属于合并列车运行的事项映射到既有需求或新的合并列车运行需求编号。

## 数据需求

- 全部持久化数据位于 `<data-dir>/state.db`（缺省 `~/.local/share/devflow/state.db`）及同目录 WAL/SHM；train 表包括 target、未落地合并段、历史合并段、检查运行、失败证据、外部动作意图、事件与清理游标。`<data-dir>/devflow.lock` 是单例锁，`schema.fingerprint` 记录当前模块迁移集指纹，`backups/state-<UTC>.db` 是迁移安全快照（按 `host.backup-keep` 保留，缺省 5 份），`logs/devflow.log` 是 JSON 日志。
- 数据目录与备份目录权限为 0700，文件为 0600；数据不含 GitHub 凭据。临时 target 记录在分支删除后保留但不参与调度；未落地合并段、关联检查运行与事件保留规则见[观测与报告](prd-observability.md)的保留期需求。
- 旧独立服务的状态目录（例如 `.merge-train/state.db`）不导入、不读取项目、配置或凭据；host 只读取当前数据目录中的 `state.db`。

## 外部接口需求

- 命令行：`devflow serve --config` 前台运行、`devflow migrate --config` 离线迁移、`devflow project add <路径>` 登记项目、`devflow stats` / `stats origins` 和 `devflow version`；不提供 `setup` 或守护进程安装命令，不生成 launchd systemd 配置。
- 配置：顶层 `host.*`、`external.*`、`reconcile.*`、`notify.*`、`telemetry.*`、`observe.*`、`train.*`、`observability.*`、`http.listeners.main.*`、`log.*`；`train` 与 `observe` 键在模块关闭时也校验。`train` 配置见 [target 管理](prd-targets.md) 与 [观测与报告](prd-observability.md)，GitHub 坐标来自项目登记，API 地址来自 `external.github-api`，凭据懒加载。
- HTTP 与 MCP：服务唯一的 HTTP 监听提供 `api`、`ops`、`otel` 和 `dashboard` 端点；train 路由在 `api` 的 `/api/v1/trains`，MCP 服务 `devflow` 在 `/mcp`；observe 路由在 `/api/v1/observe`，只读且不导出 MCP。`train.watch` 只提供 HTTP SSE；`train.event` 提供 MCP events 订阅。
- GitHub：共享 GitHub 客户端位于 `internal/external/github`，由 external 提供，external 与 train 共用同一实现；读取 checks、required checks、workflow run、job、日志、runner 与仓库信息，写入仅限检查请求、落地 ref 更新与清理；凭据通过 `gh auth token --hostname github.com` 懒加载，去掉环境中的 `GH_TOKEN`/`GITHUB_TOKEN` 后只使用本机登录。
- 错误：统一使用 `internal/apperr.Error`、最终 29-code 目录和唯一 `urn:devflow:<code>` 前缀；`github.Error` 只在 train 边界映射，`external` 读取失败映射为 `external-unavailable` 或 `invalid-argument`；不返回旧错误类型或旧前缀。

## 约束

- 系统面向单用户本机使用，不面向公网或多租户；服务不加密数据库，也不做身份认证。
- 服务不生成或管理 launchd plist、systemd unit；托管程序由用户安装，非零退出码重启、正常停止退出码为 0、标准错误写入文件，`PATH` 包含 `git` 与 `gh`。
- 项目托管在 GitHub，CI 在 GitHub Actions 上执行；target 分支必须保持线性历史，不允许合并提交；仓库能使用 GitHub 平台自带的 merge queue 时，使用平台队列而不是本模块。
- `train.enabled` 与 `observe.enabled` 缺省均为 `true`（加载配置时省略、空段落或没有 `enabled` 键时启用），显式 `false` 才关闭；缺省配置装配 train/observe 并注册相关路由、工具、事件、observe 中间件及 train 迁移和 schema 指纹，但 `observe.metrics` 缺省仍为 `false`，只在显式设为 `true` 时装配 metrics/OTel 回调。离线迁移与 `serve` 一致：缺省配置首次在已有非空基线数据库上启动先保存一次迁移安全快照并执行 train 迁移、更新指纹，空库不备份，重复启动不备份。观察面启用要求 train 启用，`train.enabled: false` 必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe；显式关闭 train 时，已有数据目录记录的已发布 train 迁移作为休眠 schema 保留在迁移和指纹集内，pending train 迁移照常执行，全新或纯基线数据目录保持纯基线。Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭，这是测试隔离基线，不是生产缺省。
- 参考基线的错误契约已收敛到共享 `apperr.Error` 和最终 29-code 目录；本文件不保留旧错误包、旧错误前缀或旧错误码别名。

## 假设与依赖

- 项目 CI 在检查请求的 pull request 上运行；required checks 由项目分支保护与 ruleset 声明，取两者并集；两者都没有时，检查请求上的全部检查都算必须通过。
- 工作分支的 rebase 与冲突解决由 engineer 会话完成，服务只校验合并段的线性关系、调度检查和落地。
- 本项目只覆盖 devflow 单服务内的合并列车运行约束；合并列车队列、检查、落地与 target 细节分别见对应能力文档，observe 的投影与指标见[观测与报告](prd-observability.md)。

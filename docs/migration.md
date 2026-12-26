# 从 merge-train 迁移到 devflow

本文说明怎样把按项目运行的 merge-train 服务迁到 devflow 单服务，以及升级、回退和 observe 配置变化的操作办法。merge-train 的名称只在本文的历史迁移说明里出现；当前的结构和配置以[架构](design/architecture.md)与 [host 模块](design/modules/design-host.md)为准。

## 迁移前后的变化

| 方面 | merge-train | devflow |
|---|---|---|
| 进程与数据 | 每个项目一个服务进程，状态在项目目录的 `.merge-train/` | 每台机器一个 `devflow serve`，账、遥测和合并列车状态都在 `<data-dir>/state.db`，缺省数据目录为 `~/.local/share/devflow` |
| MCP | 每个项目有自己的 `/mcp/train`，`setup` 写入 `.mcp.json` | 单一 MCP 服务 `devflow`，路径 `/mcp`，train 工具名为 `mcp__devflow__train_*`；会话由启动脚本传入 MCP 配置，服务不写 `.mcp.json` |
| 配置文件 | 项目内的 `.merge-train/config.yaml`，可用 `MERGE_TRAIN_CONFIG` 和 `MERGE_TRAIN_GLOBAL_CONFIG` 指定 | `~/.config/devflow/config.yaml`，用 `--config` 指定；配置不从环境变量取值 |
| GitHub 凭据 | 环境变量 `MERGE_TRAIN_GITHUB_TOKEN`，缺失时拒绝启动 | 共享客户端按需执行 `gh auth token --hostname github.com`；启动时不请求 token，第一次访问 GitHub 时才取得，没有 token 环境变量或配置项 |
| 项目登记 | `setup` 从 `origin` 推出 `github.owner` 和 `github.repo` 写入项目配置 | 服务启动后用 `devflow project add <路径> [--target <分支>]` 登记；仓库坐标取自登记，`external.github-api` 是 API 地址 |
| 错误响应 | 旧前缀和旧错误类型 | 只用 `internal/apperr.Error`、最终 29-code 目录和唯一的 `urn:devflow:<code>` 前缀 |
| 观察面 | 配置中的 `observe.train-endpoint` 和默认装配 | 顶层 `observe.*`，缺省启用；显式设置 `observe.enabled: false` 才关闭，启用要求 train 启用；`observe.metrics` 缺省 `false` |

## 从 merge-train 迁移的步骤

1. 停止全部 merge-train 服务，并移除或替换原有的 systemd、launchd 托管配置。停止之前处理仍在队列里或正在检查的合并段，需要保留的工作在迁移后重新提交。merge-train 的旧状态不导入，项目登记、队列、target、历史、事件、检查请求和待处理动作都不会带过来；目标分支上已经落地的内容不受影响。
2. 安装 devflow 程序和 devflow-workflow skill，按[安装与运行](../README.md)配置托管程序。
3. 写 `~/.config/devflow/config.yaml`。从旧项目配置中取出需要的值，按本文的配置参考改成 devflow 的键。不要继续使用旧配置文件，也不要把它复制到新数据目录：devflow 只接受自己表中的键，未知键按 `config-error` 拒绝启动。
4. 准备 GitHub 登录并调整托管配置。删掉托管单元里的 `EnvironmentFile=.../merge-train/github.env` 和 `MERGE_TRAIN_GITHUB_TOKEN`，确认程序的 `PATH` 含有 `git` 与 `gh` 所在的目录，运行 `gh auth login` 登录本机账号。服务启动不要求已经登录；没有登录时第一次访问 GitHub 的操作返回 `auth-error`，重新登录后下一轮继续。
5. 准备数据目录。可以先运行 `devflow migrate --config <配置文件>` 离线建立数据库并执行迁移，也可以直接启动服务让 `serve` 做同样的事。新数据目录为空，不读取旧项目目录下的 `.merge-train/`，也不从里面读取项目、配置或凭据。
6. 启动服务后逐个登记项目：

   ```sh
   devflow project add /path/to/project
   devflow project add /path/to/other --target release
   ```

   `--target` 不写时，新项目取 GitHub 的默认分支；已登记的项目重新登记时保留原来的目标分支。一个服务管理全部项目，登记新项目不需要改配置或重启服务。`project add` 调用正在运行的服务，不打开数据库，也不取得数据目录锁。

7. 退出旧会话，按新的 skill 启动脚本重新启动会话。MCP 配置只在会话启动时读取，旧会话手里的 `/mcp/train` 配置不会自动换成 `/mcp`。新的会话工具名是 `mcp__devflow__train_*`；旧版的 `train.events`、`train.watch`、`train.event` 和合并列车应答里的 `cursor` 字段已删除，没有替代的事件订阅工具。合并段的检查失败、作废、落地结果和目标分支变化由通知告知，用 `notify.events` 查询；单个合并段用 `train.segment` 查询，队列状态用 `train.status` 查询。旧的通知查询名 `notify.list` 也已删除，统一改为 `notify.events`，没有兼容别名；服务与 skill 要按同一版本一起切换，旧会话的查询通知定时任务按新 skill 的提示词重建，见下文“通知和合并列车接口的变化”。
8. 合并列车、观察面与 peers 缺省启用，不需要显式开启；需要关闭时在配置中设置 `train.enabled: false`、`observe.enabled: false` 或 `peers.enabled: false`，关闭合并列车时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe；peers 不依赖其他开关；`observe.metrics` 缺省仍为 `false`，需要指标时设 `observe.metrics: true`（观察面保持启用即可）。启用原因、依赖和门控见下文，改配置后重启服务生效。
9. peers 默认启用时，服务启动会连接 SDK 缺省选中的本机 peers Broker；会话的上报地址和加入专用话题由新 skill 在启动、恢复和改名时完成，不需要手工创建话题。`peers.topic` 由服务首次启动时生成在数据目录，Broker 未运行、版本对不上或 `peers.topic` 读不出、写不进都不阻止启动，只是 peers 通道不生效；`peers.enabled: false` 时不装配 peers，也不读写或删除 `peers.topic`。

## 旧配置键的对应关系

| 旧配置或环境变量 | devflow 中的位置 | 说明 |
|---|---|---|
| `host.backup-keep` | `host.backup-keep` | 迁移安全快照保留的最新份数，缺省 5，至少 1 |
| 项目 `.merge-train/` 下的数据库和日志 | `host.data-dir` | 缺省 `~/.local/share/devflow`，数据库和日志都位于该目录；旧数据目录不导入 |
| `github.owner`、`github.repo` | 项目登记 | 用 `devflow project add` 从仓库的 `origin` 读取，不再写进配置 |
| `github.base-url` | `external.github-api` | 缺省 `https://api.github.com`，只接受该地址和本机回环地址 |
| `train.default-target` | `devflow project add --target` | 不再支持，出现在配置里按未知键拒绝；有效默认 target 始终是已登记项目的目标分支 |
| `train.allowed-targets` 及其他 `train.*` | 顶层 `train.*` | 键名相同，取值和约束见下文；可按 `train.projects.<owner/repo>` 覆盖 |
| `observe.train-endpoint` | 无 | 删除；observe 直接经 `train.ManagerService` 读取，不经过 HTTP 重放 |
| `observe.page-size`、`observe.report-window`、`observe.metrics`、`observe.metrics-timeout` | 顶层 `observe.*` | 键名相同，但 `observe.enabled` 是新的总开关，缺省 `true`（显式 `false` 关闭，启用要求 train 启用）；`observe.metrics` 缺省仍为 `false` |
| `host.daemon`、`host.mcp-client-name`、`http.listeners.loopback`、`http.endpoints`、`ops.endpoint`、`mcp.servers.train`、`db.sqlite.dsn`、`log.outputs` | 无 | 由 devflow 固定或改为固定位置；监听、端点、MCP 路径、数据库路径和日志位置不能再用旧结构配置 |
| `MERGE_TRAIN_GITHUB_TOKEN` | 无 | 删除；改用本机 `gh auth login` 的登录，共享客户端懒加载 `gh auth token --hostname github.com`，执行前去掉 `GH_TOKEN` 和 `GITHUB_TOKEN` |
| `MERGE_TRAIN_CONFIG`、`MERGE_TRAIN_GLOBAL_CONFIG` | 无 | 删除；配置只从 `--config` 指定的文件读取，缺省 `~/.config/devflow/config.yaml`，不读取环境变量 |

devflow 中可写的配置都列在 [host 模块的配置表](design/modules/design-host.md#配置)里。只写规则文件即可使用缺省启用的合并列车、观察面与 peers；需要显式固定或关闭时，按如下写法（省略 `train`、`observe` 或 `peers` 段、空值或没有 `enabled` 键视为启用，显式 `false` 才关闭）：

```yaml
reconcile:
  rules: ~/.claude/skills/devflow-workflow/rules.yaml
host:
  data-dir: ~/.local/share/devflow
  backup-keep: 5
external:
  github-api: https://api.github.com
train:
  enabled: true
observe:
  enabled: true
peers:
  enabled: true
```

关闭合并列车时要同时写 `train.enabled: false` 与 `observe.enabled: false`，否则观察面仍有效启用而 train 关闭，启动按 `config-error` 拒绝；不会自动关闭 observe。`peers.enabled` 不依赖 train 或 observe 开关，可与它们分别启停。Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭（不启用 train、observe 与 peers），不是配置文件的生产缺省。

监听地址不是缺省值时，`http.listeners.main` 下的 `address`、`write-timeout` 和 `drain-timeout` 三项必须一起写出，少写一项会拒绝启动。日志写在 `<data-dir>/logs/devflow.log`，级别用 `log.level` 配置。端点、MCP 服务和网页的挂载位置固定在程序里，不能配置。

## train.* 配置

train 配置位于顶层 `train.*`，由 host 统一解析、补缺省值并校验。`train.enabled` 是唯一的全局开关，缺省 `true`（省略、空值或没有 `enabled` 键时启用，显式 `false` 关闭）。关闭时不装配 train 运行时模块，train 路由、MCP 工具、`notify` 的 train 事件来源和后台工作都不存在；全新或纯基线数据目录也没有 train 迁移和 schema 指纹贡献，已有数据目录记录了 train 迁移时已发布的 train 迁移仍作为休眠 schema 留在迁移清单和指纹集内，表和记录保留。启用后全部已登记项目都使用 train，没有项目级 `enabled` 开关。

| 键 | 缺省 | 含义 |
|---|---|---|
| `train.enabled` | `true` | 全局开关，只在顶层接受；省略或空值取 `true`，显式 `false` 关闭 |
| `train.allowed-targets` | 项目的目标分支 | 允许的 target 分支模式列表；单独的 `*` 匹配任意分支，其余按 `path.Match` 匹配，模式不能为空且必须是合法模式 |
| `train.max-targets` | `64` | 每个项目已注册 target 的上限，取 1 到 1000 |
| `train.train-capacity` | `8` | 每个 target 未落地合并段的上限，至少 1 |
| `train.poll-interval` | `20s` | GitHub 轮询间隔，必须大于 0 |
| `train.failure-timeout` | `30m` | 失败合并段等待动作的超时，必须大于 0 |
| `train.submit-window-timeout` | `5m` | 提交窗口的时限，必须大于 0 |
| `train.max-concurrent-jobs` | 不限制 | GitHub-hosted job 并发上限，给出时至少 1 |
| `train.self-hosted-labels` | 空 | self-hosted runner 标签列表；标签不能为空、不能重复，也不能与 `hosted` 同名（忽略大小写） |
| `train.history-retention` | `2160h` | 已结束合并段历史的保留期，至少 `720h` |
| `train.event-retention` | `2160h` | 事件保留期，至少 `720h` |
| `train.cleanup-interval` | `1h` | 清理周期，至少 `1m` |
| `train.projects.<owner/repo>` | 无 | 按项目覆盖除 `enabled` 和 `projects` 之外的上述键 |

`train.projects.<owner/repo>` 的项目键按已登记项目的 `owner/repo` 忽略大小写匹配，重复的项目键拒绝；嵌套 `projects`、未知键、`train.default-target`、`train.github.*` 和 `train.observe.*` 都按 `config-error` 拒绝。GitHub 坐标来自项目登记，API 地址来自 `external.github-api`，凭据由共享客户端懒加载，train 配置里没有这些项。

即使显式 `train.enabled=false`，`train.*` 也会解析和校验，非法键或值在启动前按 `config-error` 拒绝，进程以退出码 2 结束。有效的 observe 启用而 `train.enabled: false` 时同样按 `config-error` 拒绝启动，提示同时设置 `observe.enabled: false`，不自动关闭 observe。修改 train 配置后需要重启服务才生效。项目级没有 `enabled`，有效默认 target 始终是该项目登记的目标分支。

train 的表和迁移缺省随合并列车启用而声明并参与 schema 指纹。缺省配置首次在已有非空基线数据库上启动时，先保存一次迁移安全快照，再执行 train 迁移并更新 `schema.fingerprint`；空数据库首次启动执行全部迁移但不创建备份，重复启动不备份也不改变指纹。已经有 train 迁移记录的数据目录再显式关闭 `train.enabled` 时，启动和 `devflow migrate` 不会把已记录的 train 迁移视为不认识的迁移而拒绝，也不会删除或改写已有的 train 表：train 运行时模块不装配，已发布的 train 迁移仍留在迁移清单和指纹集内（休眠 schema），未执行的 pending train 迁移照常执行，已有表和记录保留；没有待定 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在待定 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹；之后重新启用 train 同理，无待定迁移时不产生多余的备份或指纹变化。全新或只有基线的数据目录显式关闭 train 时保持纯基线，不创建 train 表。Go 零值 `Config{}` 与测试 Harness 仍显式保持基线关闭，这是测试隔离基线，不是生产缺省。

## observe.* 配置与行为

observe 的配置全部位于顶层 `observe.*`，由 host 解析和校验。缺省配置装配 observe、四个只读 JSON 路由和观察中间件；`observe.metrics` 缺省仍为 `false`，不装配 `internal/metrics` 模块或 OTel 回调，需要指标时只设置 `observe.metrics: true` 即可。

| 键 | 缺省 | 含义 |
|---|---|---|
| `observe.enabled` | `true` | observe 模块开关；缺省启用（省略、空值或没有 `enabled` 键时取 `true`），显式 `false` 关闭；关闭时不装配模块、路由、中间件、metrics 模块或 OTel 回调；有效的 observe 启用要求 train 启用 |
| `observe.page-size` | `200` | 变更页单次返回的最大事件数，取 1 到 1000 |
| `observe.report-window` | `24h` | `observe.report` 省略 `since` 时的默认窗口，取 `1h` 到 `696h` |
| `observe.metrics` | `false` | 是否注册 `/api/v1/observe/metrics`、采集指标并装配观察中间件与 OTel 回调；为 `true` 时要求 observe 有效启用（缺省启用时可直接开启，显式 `observe.enabled=false` 时按 `config-error` 拒绝） |
| `observe.metrics-timeout` | `2s` | 指标收集每次读取 train 的超时，必须大于 0 |

即使显式 `observe.enabled=false`，observe 的键也会校验；`observe.metrics=true` 而 `observe.enabled=false` 按 `config-error` 拒绝启动。有效的 `observe.enabled` 为 `true` 而 `train.enabled` 为 `false` 时也按 `config-error` 拒绝启动，提示关闭合并列车时必须同时设置 `observe.enabled: false`，不自动关闭 observe。显式 `observe.enabled=false` 时 observe 路由不存在，请求返回 404。观察面启用而 `observe.metrics=false` 时只注册四个只读 JSON 路由，指标端点不注册，请求返回 404，也不采集指标或注册 OTel 回调。观察面与指标同时为 true 时才装配共享 `internal/metrics`、观察中间件和 OTel 回调。

observe 只有 GET 路由，路径前缀为 `/api/v1/observe`，不导出为 MCP 工具：

| 操作 | 路径 | `project` |
|---|---|---|
| `observe.trains` | `GET /api/v1/observe/trains` | 必填 |
| `observe.train` | `GET /api/v1/observe/trains/{target}` | 必填 |
| `observe.changes` | `GET /api/v1/observe/trains/{target}/changes` | 必填 |
| `observe.report` | `GET /api/v1/observe/report` | 必填 |
| `observe.metrics` | `GET /api/v1/observe/metrics` | 可选，省略时采集全部已登记项目 |

四个 JSON 路由的 `project` 必须显式给出，不读取会话默认项目；缺少、格式不合法或不存在时返回 `invalid-argument` 或 `unknown-project`。`observe.metrics` 的 `project` 可选，省略时采集全部已登记项目，每个样本都带 `project`（`owner/repo`）标签。`observe.metrics` 只在 `api` 端点提供，不提供 ops `/metrics`。旧的 `observe.train-endpoint` 已删除，没有对应项；observe 直接经 `train.ManagerService` 解析项目并调用 train 的只读接口。

### 最终名称与接口约定

observe 与遥测对外使用下列名称，旧名称不再保留：

| 项 | 名称 |
|---|---|
| JSON schema | 统一使用 `devflow.observe.*` 名称：`devflow.observe.fleet/v1`、`devflow.observe.train/v1`、`devflow.observe.changes/v1`、`devflow.observe.report/v1`；通用头中的 schema 为 `devflow.observe/v1` |
| 内容协商 | `Accept: application/vnd.devflow.observe+json; version=1`；省略 `Accept` 或版本参数时取 1，版本不是 1 时以 `invalid-argument` 拒绝并附支持的 schema |
| 事件 schema key | `devflow.observe.event/v` 加主版本号，当前为 `devflow.observe.event/v1`，由事件外封装的 `schema` 表达；payload 另带正整数 `schema_version`，当前为 1 |
| 应答头 | `X-Devflow-Observe-Schema`、`X-Devflow-Observe-Cursor`；`ETag`、`Cache-Control`、`Retry-After`、`Content-Type` 和 `Accept` 的原有语义保持不变 |
| 指标名 | `devflow_*`（报告直方图与进程直方图）和 `devflow_observe_*`（observe 计数器），共 30 项，统一带 `project`（`owner/repo`）标签 |
| OpenTelemetry | 仪器作用域为 `devflow`，`service.name` 缺省为 `devflow`，可在可选 `observability.otel.service-name` 中配置 |

observe OpenAPI fragment 延后到 phase 4。当前 Task 3 的 `/openapi.json` 不包含 observe 路径，也不新增 observe MCP 工具；将来加入的 fragment 使用上面的新 schema、Accept 和应答头名称，仍然不暴露 MCP 工具。

Dashboard 的 Trains 面板通过只读 observe HTTP 接口读取数据，不改变 `/api/v1/dashboard` 和 `/api/v1/replay` 的原有字段、路径和只读语义。面板的详细契约以 [dashboard 设计](design/modules/design-dashboard.md)和 [Dashboard PRD](prd/features/prd-dashboard.md)中由 #472 补充的文档为准，本文不重复。缺省配置下 observe 启用，面板默认有数据，按项目显示 target 状态和最近落地；显式 `observe.enabled: false` 时面板读取 observe 路由得到 404，保持安全不可用回退，不伪造数据。

## peers.* 配置与行为

peers 配置位于顶层 `peers.*`，只接受 `peers.enabled`，缺省 `true`（省略、空值或没有 `enabled` 键时启用，显式 `false` 关闭），不依赖 `train.enabled` 或 `observe.enabled`。启用时服务连接 SDK 缺省选中的本机 Broker，与会话的 peers 适配器用的是同一个，没有选择 Broker 的配置项；服务以 `devflow-service` 登记并加入专用话题。关闭时不装配 peers 模块，服务不向 Broker 登记，`session.register` 和 `session.rename` 的应答没有 `peers_topic`，会话没有有效的订阅时没有唤醒通道，只靠轮询，数据目录里已有的 `peers.topic` 保持原样。

| 键 | 缺省 | 含义 |
|---|---|---|
| `peers.enabled` | `true` | peers 唤醒模块开关；缺省启用（省略 `peers` 段或其中 `enabled` 时取 `true`），显式 `false` 关闭；不依赖 train 或 observe 开关 |

启用 peers 时，本机没有 Broker、连不上或版本对不上，或者 `peers.topic` 读不出、写不进，服务都照常启动，写警告日志，只是这一次运行里 peers 通道不生效，服务在后台按 SDK 的方式重连。`peers.topic` 的格式、位置和备份规则见下文“数据目录”。

## 通知和合并列车接口的变化

- 通知查询现在只有 `notify.events` 一个入口，旧名 `notify.list` 已删除，没有兼容别名。它立即返回发给本会话的新通知，不等待；`after` 写最近一份查询应答的 `last`，`woken`、`pushed` 分别用于确认 peers 唤醒和订阅推送，应答的主要字段有 `notifications`、`last`、`more`、`reset`、`wake` 和需要时出现的 `report_peers_address`，通知对象可能带 `delayed`、`closed_anomalies` 等字段，完整语义见 [notify 设计](design/modules/design-notify.md#notifyevents)。
- 旧的合并列车事件接口 `train.events`、`train.watch`、`train.event` 和对应的 MCP 事件订阅已删除，合并列车工具的应答也不再带旧字段 `cursor`。合并段的检查失败、作废、被保护规则挡住和落地结果，以及目标分支的变化，由通知送达并经 `notify.events` 查询；单个合并段的详情用 `train.segment` 查询，队列状态用 `train.status` 查询。
- 因为改名和删除不保留兼容别名，服务与 skill 必须按同一版本一起切换；只换其中一个时，旧一侧调用的接口会不存在，或新一侧调用的接口旧服务不认识。仍在运行的会话要重新加载 skill，并删掉查询通知的定时任务，按新提示词重建，否则旧定时任务会继续调用已删除的接口而失败。

## 数据目录、备份与迁移

### 数据目录

devflow 的数据目录由 `host.data-dir` 指定，缺省 `~/.local/share/devflow`。目录布局如下：

```
<data-dir>/
├── devflow.lock
├── state.db
├── state.db-wal
├── state.db-shm
├── schema.fingerprint
├── peers.topic
├── backups/
│   └── state-<UTC>.db
└── logs/devflow.log
```

数据目录和 `backups/` 的权限是 0700，文件是 0600。项目克隆只用于只读校验和取出提交，不在项目目录保存运行状态、锁、日志或临时文件。merge-train 留下的项目内 `.merge-train/` 目录不由 devflow 读取或删除，可以自行归档或清理；其中的 `state.db`、配置和凭据不导入，`host` 只读取 `<data-dir>/state.db`。旧状态不会被自动转换，项目需要重新用 `devflow project add` 登记。

`peers.topic` 是专用话题名文件，内容是一行话题名，格式为 `devflow-` 加 16 位小写十六进制随机串，权限 0600，末尾可以有一个换行。启用 peers 时，服务在启动读出它：不存在时生成并原子写入，内容不符合格式时重新生成并覆盖写入，写一条写明路径的警告日志，之后每次启动沿用；读不出或写不进时写警告日志，这一次运行里 peers 通道不生效，服务照常启动。`peers.enabled: false` 时本模块不读、不写也不删除它。它不在数据库里：迁移安全快照只复制数据库，不包含它，移走 `state.db` 从空的账重新开始时它保持不变，专用话题名因此跨重启和账的重建保持不变。

### 迁移安全快照与 schema 指纹

`schema.fingerprint` 记录当前模块迁移文件集的 SHA-256 指纹。train 迁移缺省随合并列车启用而声明并参与指纹；显式 `train.enabled: false` 时，全新或纯基线数据目录不含 train 迁移和指纹贡献，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema 参与指纹，pending train 迁移照常执行。

启动和 `devflow migrate` 使用同一套迁移、备份和指纹逻辑：

| 数据库情况 | 行为 |
|---|---|
| 数据库不存在或为空 | 建立新数据库，执行全部迁移，不创建备份目录，成功后写入 `schema.fingerprint` |
| 迁移记录与程序相同且指纹一致 | 直接启动或执行迁移，不备份 |
| 程序有新的迁移，或非空数据库的 schema 指纹缺失、不同 | 先在 `<data-dir>/backups/state-<UTC>.db` 保存迁移安全快照，再按模块依赖次序执行迁移；成功后写入新的 `schema.fingerprint` |
| 数据库记录里有程序不认识的迁移 | 数据由更新的版本写入，拒绝启动或迁移，不改动数据库 |

缺省配置首次在已有非空基线数据库上启动时，train 迁移是程序新增的迁移且 schema 指纹变化，按上表先保存一次迁移安全快照，再执行 train 迁移并写入新指纹；空数据库首次启动执行全部迁移，不创建备份目录；重复启动迁移集和指纹一致，不再备份。已有数据库记录过 train 迁移时，显式 `train.enabled: false` 不会把已发布的 train 迁移当作不认识的迁移拒绝启动：train 运行时模块不装配，已发布的 train 迁移仍留在迁移清单和指纹集（休眠 schema），pending train 迁移照常执行，已有表和记录保留；没有待定 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在待定 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹；重新启用 train 同理，无待定迁移时不产生多余的备份或指纹变化。全新或只有基线的数据目录显式关闭 train 时保持纯基线，不创建 train 表。

迁移安全快照使用 SQLite 备份，按 `host.backup-keep` 只保留最新的若干份（缺省 5，至少 1）。同一秒已有同名快照时顺延到下一秒，不覆盖已有文件。迁移中途失败时保留快照和旧指纹，错误写明失败的文件和快照路径；排除原因后下一次启动或 `devflow migrate` 从失败的文件继续。备份目录不存在时不会仅因启动而创建，只有需要保存迁移快照时才建立。迁移安全快照只复制 `state.db`，不包含 `schema.fingerprint`、`peers.topic` 和日志；`peers.topic` 不在数据库备份内，回退并移走数据库后它保持不变。

迁移安全快照只用于升级回退，不是通用账备份。devflow 不提供通用账备份命令；账损坏时拒绝启动，由用户决定是否移走文件从空的账重建，见 [host 模块的数据库损坏](design/modules/design-host.md#数据库损坏)。

### devflow migrate

`devflow migrate --config <文件>` 在数据目录的单例锁下离线执行全部已声明的迁移。它不打开监听、不启动业务模块、不读取 GitHub 凭据，只注册声明了迁移的模块，也不启动 peers、不创建或改写 `peers.topic`；缺省配置包含 train 迁移和 schema 指纹，显式 `train.enabled: false` 时按休眠规则处理：全新或纯基线数据目录不含 train 迁移，已记录 train 迁移的数据目录保留已发布的 train 迁移在迁移清单和指纹集内，pending train 迁移照常执行。`serve` 和 `devflow migrate` 不能同时使用同一数据目录。

`migrate` 使用与 `serve` 相同的 `DefaultModules` 选择，所以 train 迁移缺省参与迁移清单和指纹；显式关闭 train 时全新或纯基线数据目录不参与，已记录 train 迁移的数据目录保留已发布的 train 迁移。退出码 0 表示成功，2 表示参数或配置不合法，1 表示锁占用、数据库检查、备份或迁移失败。启动服务前先运行 `devflow migrate` 或让 `serve` 自行迁移，结果相同。

## 错误契约与项目范围

对外错误统一使用 `internal/apperr.Error`，响应仍为 `application/problem+json`，`type` 的唯一前缀是 `urn:devflow:<code>`，错误码来自[架构中的最终 29-code 目录](design/architecture.md#错误模型)，`detail` 写英文原因和有关的值。不保留旧错误包、旧错误前缀或旧错误码别名。配置错误由 `apperr.NewConfigError` 返回 `config-error`，错误文字列出键、值和原因。

共享 GitHub 客户端内部的 `github.Error` 只在 train 边界映射为 `apperr.Error`：`Auth` 映射为 `auth-error`（502），`RateLimited` 映射为 `rate-limited`（503，保留 `Retry-After`），`BranchProtected` 映射为 `branch-protected`（409），`NotFound` 映射为 `not-found`（404），`Conflict` 映射为 `conflict`（409），其余映射为 `github-error`（502）。`external` 自己的读取失败在 `external` 边界映射为 `external-unavailable` 或 `invalid-argument`；服务停止时相关 operation 可返回 `stopping`（503），等待超时保留 `timeout`（504）。

train 的 HTTP 路由和 MCP 工具（`train.status`、`train.segment`、`train.submit`、`train.cancel`、`train.retry`、`train.accept`、`train.report`、`train.sync`、`train.pause`、`train.resume`、`train.config`、`train.claim`、`train.release`）接受可选的 `project=owner/repo` 查询参数；省略时使用当前会话的默认项目，没有会话的 HTTP 调用必须显式提供。项目格式不合法返回 400 `invalid-argument`，项目不存在返回 404 `not-found`。train 没有事件订阅工具，也就没有订阅参数里必填 `project`、`target` 的 Guard schema。observe 的四个 JSON 路由同样要求显式 `project`；`observe.metrics` 的 `project` 可选，省略时覆盖全部已登记项目并在样本上标出项目。

迁移后的调用方需要按新约定处理：

- MCP 工具从旧的单独服务名改为 `mcp__devflow__*`，train 工具为 `mcp__devflow__train_*`；不再有 `/mcp/train`。
- 通知查询入口改为 `notify.events`，旧 `notify.list`、`train.events`、`train.watch`、`train.event` 和合并列车应答的 `cursor` 字段已删除；合并段的检查失败、作废、被保护规则挡住和落地结果以及目标分支变化用 `notify.events` 查询，单个合并段用 `train.segment` 查询，队列用 `train.status` 查询。
- observe 端点只走 HTTP，不导出 MCP 工具；客户端按 `urn:devflow:` 前缀和 29-code 目录解析错误，不再识别旧前缀或旧别名。
- 项目用 `devflow project add` 登记后，全部模块共用这份项目登记；train 和 observe 不另建项目表。

## 升级与回退

### 升级 devflow

程序和 skill 在同一次发布里一起给出，版本相同。新规则文件用到旧服务不认识的写法时，先升级服务再更新 skill；次序反了会出现 `rules-invalid` 异常，升级服务后自动消失。发布改变服务与 skill 之间的契约、改名或删除工具和字段时（例如 `notify.list` 改名为 `notify.events`，或删除合并列车事件接口和应答的 `cursor` 字段），服务和 skill 必须按同一版本一起切换；旧 skill 和旧会话里的查询通知定时任务会继续调用已经不存在的接口，升级后要重新加载 skill，并删掉旧定时任务、按新提示词重建。升级后不能只把程序换回旧版本继续使用同一个数据库，旧程序不认识新的迁移。

1. 停止服务。
2. 替换程序，按[升级步骤](../README.md#upgrading)替换 skill。
3. 可以选择先运行 `devflow migrate --config <文件>` 离线迁移，也可以直接启动服务。离线的 `devflow migrate` 不启动业务模块和 peers，也不创建 `peers.topic`。已有非空数据库且 schema 指纹变化时，两个入口都会先保存迁移安全快照；从旧版本升级到缺省启用 train/observe 的版本时，已有非空基线数据库会因新增 train 迁移先保存一次迁移安全快照并写入新指纹，空数据库不备份，重复启动不再备份。
4. 启动服务，确认迁移成功；运行中的会话按 README 的说明重新加载或重启，并重建查询通知的定时任务。

旧版本的状态目录和配置不会自动导入，devflow 只读取当前 `host.data-dir` 下的数据库。

### 回退 devflow 升级

迁移安全快照只保存升级前的数据库，不保存升级之后写入的状态，也不保存 `schema.fingerprint` 和 `peers.topic`。`peers.topic` 不在数据库里，回退步骤不运行 `devflow migrate`，也不改写它；回退时它留在数据目录中，不用复制、恢复或删除，专用话题名保持不变。需要回退到升级前的程序和数据时：

1. 停止服务，确认服务进程已退出。
2. 如需保留当前状态，先把当前数据目录中的 `state.db`、`state.db-wal`、`state.db-shm` 和 `schema.fingerprint` 复制到别处。
3. 把当前的 `state.db`、`state.db-wal`、`state.db-shm` 移走。
4. 把选中的 `backups/state-<UTC>.db` 复制为 `<data-dir>/state.db`。快照是单个 SQLite 文件，没有对应的 WAL 和共享内存文件。
5. 换回升级前的程序，并把 `schema.fingerprint` 恢复到升级前的值；升级前的旧版本没有该文件时删除它。升级前如果预计需要回退，应自行复制 `state.db` 和 `schema.fingerprint`，因为迁移安全快照不包含指纹文件。
6. 启动旧程序，确认数据可用。

回退到旧版本后再次升级时，旧版本清理事件不更新 train 的 `cleaned_event_id`。重新升级前需要按 [train 模块的数据保留与清理](design/modules/design-train.md#数据保留与清理)对每个 target 重新执行保守回填，避免把已经清理的事件位置当成可读位置。

### 回到 merge-train

devflow 不把数据导回 merge-train。回到旧服务需要恢复旧的 merge-train 程序、项目配置和 `MERGE_TRAIN_GITHUB_TOKEN`，并移除 devflow 的托管配置。devflow 没有改写项目下的 `.merge-train/` 目录，但它在账、遥测和 train 中产生的新状态不会出现在旧服务里；devflow 已经落地到目标分支的提交、删除的分支和关闭的检查请求是 GitHub 和目标分支上的实际变化，需要自行核对和清理。旧服务里未完成的合并段要在恢复后重新确认，必要时重新提交。

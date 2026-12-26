# host 模块

`host` 是 `cmd/devflow` 和 `internal/host` 的实现，也是进程的入口。它解析命令行，读取配置，保证同一个数据目录只有一个服务，在迁移之前检查数据库是否完好，再装配其余模块，按次序启动和停止。账里存什么、怎样观察和核对，都由别的模块决定。`host` 先保证进程唯一、配置有效、数据库完好，别的模块才开始工作；监听打开之后，它只负责停止服务。

首次阅读依次看核心概念、命令行、配置、监听与时限，再看启动与停止序列和走查。配置项的表是全部缺省值的出处，供查阅；错误与失败语义、并发与事务边界用于最后核对。

## 核心概念

speed（[REF-speed](../../references.md)）的模块在装配时一次读完配置、打开数据库并执行迁移，中途没有插入别的步骤的机会。迁移不能撤销，两个进程同时打开数据库又会各做一遍观察和通知。单例锁、配置校验和数据库的检查因此都在装配之前完成，任何一项不成立就不装配。

除会话订阅 `notify.event` 的事件流之外，服务的工具调用和接口都在有限的时间内应答：通知以会话查询为准（[ADR-notify-polling](../../adr/adr-notify-polling.md)），经 peers（[REF-peers](../../references.md)）和订阅的[唤醒](../../glossary.md)只缩短得知的时间。监听因此给写应答设了时限；停止时先不再接收请求，等正在处理的结束，再停止业务模块。事件流长时间不返回，speed 的 `mcp` 模块为它清除写应答的时限，并在排空开始时自行结束它，它不受写应答时限的约束，也不拖长停止。

## 职责

- 解析命令行，执行 `serve`、`migrate`、`project add`、`stats`、`stats origins` 和 `version`。
- 读取并校验配置，补上缺省值，交给各模块；不合法时指出是哪个键，拒绝启动（REQ-operations-014）。`train.enabled` 与 `observe.enabled` 在加载配置时缺省为 `true`，显式 `false` 才关闭；有效的 `observe.enabled=true` 要求 `train.enabled=true`，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。`train` 与 `observe` 的键即使模块关闭也会校验，`observe.metrics=true` 要求 observe 有效启用（缺省启用时可直接开启，显式 `observe.enabled=false` 时拒绝）。`peers.enabled` 在加载配置时缺省为 `true`，显式 `false` 才关闭，不依赖其他开关（REQ-operations-030、REQ-operations-031）。
- 用文件锁保证同一个数据目录只有一个服务进程或离线迁移进程（REQ-operations-001）。
- 启动时检查数据库，损坏的和由更新的版本写入的都拒绝启动；完好的执行新的迁移，原来的内容不变（REQ-operations-024、REQ-operations-029）。数据库已有内容且 schema 指纹缺失或变化时，先保存迁移安全快照，再执行迁移；迁移成功后写入 `schema.fingerprint`。
- 提供 `devflow migrate`，在同一把数据目录锁下离线执行迁移，不打开监听、不启动业务服务、不读取 GitHub 凭据。
- 装配全部模块，注入时钟，按配置决定是否装配 `peers`、`train`、`observe`、`metrics` 与可观测性模块，按次序启动和停止。
- 按配置打开监听，固定端点和各项时限，拒绝 `Host` 是别的域名的请求。
- 提供登记项目的接口，供命令行调用（REQ-operations-006）。

### 非职责

- 识别项目、读取 GitHub 和 git，由 [external](design-external.md) 负责。`host` 只把路径交给它。
- 各张表的结构和迁移文件的内容，由拥有这些表的模块负责。
- 规则文件的格式和内容，由 [reconcile](design-reconcile.md) 负责。`host` 只核对文件存在。
- 通用账备份，以及修复损坏的数据库。迁移安全快照只用于升级回退，不是通用账备份；账丢失之后从空的账开始，由对账和会话重建，见[数据库损坏](#数据库损坏)。
- 写出 launchd 或 systemd 的配置，以及安装和更新 skill。
- 配置的热更新。修改配置之后重启才生效；规则文件的内容例外，由 `reconcile` 重新读取。

## 外部接口契约

### 命令行

| 命令 | 参数 | 行为 |
|---|---|---|
| `devflow serve` | `--config` | 在前台运行服务，收到停止信号之后有序停止 |
| `devflow migrate` | `--config` | 使用相同数据目录和单例锁离线执行全部已声明的迁移；必要时先保存迁移安全快照，不打开监听、不读 GitHub 凭据；`train` 缺省启用并包含 train 迁移和 schema 指纹，显式 `train.enabled: false` 时全新或纯基线数据库不含 train 迁移，已记录 train 迁移的数据库保留已发布的 train 迁移作为休眠 schema |
| `devflow project add <路径>` | `--target <分支>`、`--config` | 登记或更新一个项目，输出项目名和目标分支 |
| `devflow stats` | `--project <全名>`、`--from <日期>`、`--to <日期>`、`--format table\|json\|csv`、`--table units\|summary\|sessions`、`--config` | 输出一个项目在日期范围里的统计（REQ-stats-001） |
| `devflow stats origins` | `--project <全名>`、`--from <日期>`、`--to <日期>`、`--format table\|json\|csv`、`--config` | 输出日期范围里落地的 [Bug 修复单元](../../glossary.md)的缺陷来源（REQ-stats-014） |
| `devflow version` | 无 | 输出版本号 |

发布的程序在构建时写入版本号，与标签去掉开头的 `v` 相同。自己从源码构建的，版本取自 Go 的构建信息。

`--config` 缺省为 `~/.config/devflow/config.yaml`。退出码 0 表示成功，1 表示运行失败，2 表示参数或配置不合法，130 表示停止途中又收到停止信号而立即退出。失败的原因写到标准错误。服务以 `invalid-argument` 拒绝 `project add` 时，退出码也是 2。`devflow migrate` 的配置或参数错误同样以 2 结束；锁占用、数据库检查、备份或迁移失败以 1 结束。`migrate` 使用和 `serve` 相同的 `DefaultModules` 选择模块，所以 train 迁移缺省参与迁移清单和 schema 指纹，显式 `train.enabled: false` 时按休眠规则处理：全新或纯基线数据目录不参与，已记录 train 迁移的数据目录保留已发布的 train 迁移。

`--target` 不写时，新项目用 GitHub 的默认分支，已登记的项目保留原来的目标分支（REQ-operations-025、REQ-operations-026）。

`project add` 把路径变成绝对路径，从配置里读出监听地址，调用正在运行的服务；监听全部地址（`0.0.0.0` 或 `::`）时用本机地址。服务没有运行时失败，不自己打开数据库。仓库改名之后再执行一次，就更新项目名（REQ-operations-010）。一个服务管理全部项目，登记新的项目不需要改配置，也不需要重启（REQ-operations-002）。

`stats` 和 `stats origins` 同样从配置里读出监听地址，调用 [stats](design-stats.md) 的只读接口，不打开数据库。`--project` 必须写；日期写作 `YYYY-MM-DD`，范围由服务按 [stats](design-stats.md#外部接口契约) 的规则补齐。`--format` 缺省为 `table`：`table` 和 `json` 输出整份结果，`json` 把应答原样写到标准输出，`table` 和 `csv` 用 `stats` 的渲染函数生成。`csv` 一次输出一张表，`stats` 用 `--table` 选，缺省为 `units`；`--table` 与 `table`、`json` 一起写，或者写在 `stats origins` 上，按参数不合法以退出码 2 结束，写明它只用于 `stats` 的 `csv`。服务没有运行时以退出码 1 结束，标准错误写明连不上的地址（REQ-stats-012）；服务以 `invalid-argument` 拒绝时，退出码是 2。

### 配置

配置文件是 YAML，只接受下表的键。时长用 Go 的写法，30 天写作 `720h`。

| 键 | 缺省 | 含义 |
|---|---|---|
| `host.data-dir` | `~/.local/share/devflow` | 数据目录，必须在本机的文件系统上 |
| `host.backup-keep` | `5` | 迁移安全快照保留的最新份数，必须至少为 `1` |
| `external.poll-interval` | `1m` | 观察外部系统的间隔 |
| `external.github-api` | `https://api.github.com` | GitHub API 的地址；只接受 `https://api.github.com`（可带路径前缀）和本机回环地址（`127.0.0.0/8`、`::1`、`localhost`）的 http 或 https 地址，不支持企业版 GitHub，也不能包含用户信息、查询或片段 |
| `reconcile.rules` | 没有，必须给出 | 规则文件的路径，文件必须存在（REQ-operations-013） |
| `reconcile.interval` | `1m` | 核对的间隔，也用来得出服务没有运行的时段，见 [reconcile](design-reconcile.md#一次核对) |
| `reconcile.grace` | `20m` | 宽限时间，要留够清理的时间，见下文 |
| `notify.retention` | `720h` | 通知的保留期 |
| `session.offline-after` | `30m` | 会话标为[离线](../../glossary.md)的离线时限，必须大于 `10m`，不是时长或不大于下限的值按 `config-error` 拒绝启动，错误写明键、值和下限（REQ-operations-037）；`LoadConfig` 给出缺省值，同一个值交给 [session](design-session.md#离线) 和 [notify](design-notify.md#离线会话的提问)。Go 零值 `Config{}` 不启用离线标记和提问 |
| `telemetry.retention` | `2160h` | 原始[遥测](../../glossary.md)的保留期，最短 `24h`，见 [telemetry](design-telemetry.md#清理)（REQ-telemetry-014、REQ-telemetry-015） |
| `observe.enabled` | `true` | observe 模块开关；缺省启用（省略 `observe` 段或其中 `enabled` 时取 `true`），显式 `false` 关闭。关闭时不装配 observe，不注册 observe 路由、中间件、metrics 模块或 OTel 回调；有效的 observe 启用要求 train 启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动 |
| `observe.page-size` | `200` | 变更页单次返回的最大事件数，取 `1` 到 `1000` |
| `observe.report-window` | `24h` | `observe.report` 省略 `since` 时的默认窗口，取 `1h` 到 `696h` |
| `observe.metrics` | `false` | 是否注册 `/api/v1/observe/metrics`、采集指标并装配观察中间件与 OTel 回调；为 `true` 时要求 observe 有效启用（缺省启用时可直接开启，显式 `observe.enabled=false` 时按 `config-error` 拒绝启动） |
| `observe.metrics-timeout` | `2s` | 指标收集每次读取 train 的超时，必须大于 `0` |
| `train.enabled` | `true` | 合并列车模块开关；缺省启用（省略 `train` 段或其中 `enabled` 时取 `true`），显式 `false` 关闭。关闭时不装配 `train` 运行时模块，train 路由、MCP 工具、`notify` 的 train 事件来源和后台工作都不存在；全新或纯基线数据目录也不含 train 迁移和 schema 指纹贡献，已记录 train 迁移的数据库保留已发布的 train 迁移作为休眠 schema 参与迁移和指纹，pending train 迁移照常执行，表和记录保留；启用后所有登记项目使用 train 模块 |
| `train.allowed-targets` | 未设置时等于项目的目标分支 | 允许的 target 分支模式列表；单独的 `*` 匹配任意分支，其余按 `path.Match`，模式不能为空且必须是合法模式；可在 `train.projects.<owner/repo>` 覆盖 |
| `train.max-targets` | `64` | 每个项目已注册 target 上限，取 `1` 到 `1000`；可覆盖 |
| `train.train-capacity` | `8` | 每个 target 的未落地合并段上限，至少为 `1`；可覆盖 |
| `train.poll-interval` | `20s` | GitHub 轮询间隔，必须大于 `0`；可覆盖 |
| `train.failure-timeout` | `30m` | 失败合并段等待动作的超时，必须大于 `0`；可覆盖 |
| `train.submit-window-timeout` | `5m` | 提交窗口的时限，必须大于 `0`；可覆盖 |
| `train.max-concurrent-jobs` | 不限制 | GitHub-hosted job 并发上限，给出时必须至少为 `1`；可覆盖 |
| `train.self-hosted-labels` | 空 | self-hosted runner 标签列表，空表示不发现；标签不能为空、不能与 `hosted` 同名（忽略大小写）且不能重复；可覆盖 |
| `train.history-retention` | `2160h` | 已结束合并段历史的保留期，至少 `720h`（30 天）；可覆盖 |
| `train.event-retention` | `2160h` | 事件保留期，至少 `720h`（30 天）；可覆盖 |
| `train.cleanup-interval` | `1h` | 清理周期，至少 `1m`；可覆盖 |
| `train.projects.<owner/repo>` | 无 | 按项目覆盖上述除 `enabled` 和 `projects` 之外的 train 键；项目键按已登记项目的 `owner/repo` 忽略大小写匹配，重复（忽略大小写）拒绝；嵌套 `projects`、未知键、`train.default-target`、`train.github.*` 和 `train.observe.*` 都按 `config-error` 拒绝 |
| `peers.enabled` | `true` | 经 peers 唤醒会话的开关；缺省启用（省略 `peers` 段或其中 `enabled` 时取 `true`），显式 `false` 关闭。关闭时不装配 [peers](design-peers.md)：服务不向 Broker 登记，`session.register` 和 `session.rename` 的应答没有 `peers_topic`，会话没有[有效的订阅](../../glossary.md)时没有[唤醒通道](../../glossary.md)，只靠轮询。启用时连接 SDK 缺省选中的本机 Broker，与会话的 peers 适配器用的是同一个，没有选择 Broker 的配置项；本机没有 Broker、连不上或版本对不上，或者 `peers.topic` 读不出或写不进时，照常启动 |
| `observability.otel`、`observability.otlp`、`observability.stdout` | 未设置 | 可选的 speed 可观测性模块配置，只接受这三个映射；`otlp` 和 `stdout` 隐含 `otel`；嵌套键和类型由 speed 校验；`observability.otel.service-name` 省略或为空时由 host 注入 `devflow`，作用域名为 `devflow` |
| `http.listeners.main.address` | `127.0.0.1:40700` | 监听地址，端口不能为 0。服务不做身份认证，改成其他机器能连上的地址之前，先看[安全边界](../architecture.md#安全边界) |
| `http.listeners.main.write-timeout` | `5m` | 写应答的时限，要比最长的调用长，见[监听与时限](#监听与时限) |
| `http.listeners.main.drain-timeout` | `10s` | 停止时等待请求结束的时限 |
| `log.level` | `info` | 日志级别 |

路径写绝对路径，或者以 `~/` 开头。所有时长都必须大于零，并按各自键的范围校验。`train` 的全局和项目配置即使 `train.enabled=false` 也会解析和校验；`train` 不接受项目级的 `enabled`，有效默认 target 始终是该已登记项目的目标分支，不再有可配置的 `train.default-target`。train 的 GitHub 坐标来自项目登记，API 地址来自 `external.github-api`，凭据由共享客户端懒加载，不存在 `train.github.*` 或 `train.observe.*` 配置。observe 的配置全部位于顶层 `observe.*`，即使 `observe.enabled=false` 也会校验；有效的 `observe.enabled=true` 要求 `train.enabled=true`，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe；`observe.metrics=true` 需要 observe 有效启用（缺省启用时可直接开启，显式 `observe.enabled=false` 时拒绝）。上述 `true` 缺省只由加载配置（`LoadConfig`）补上；Go 零值 `Config{}` 与测试 Harness 保持显式基线关闭（不启用 train、observe 与 peers），这是测试隔离基线，不是生产缺省。Harness 要用 peers 时注入 `FakePeers` 代替 peers 的 `Service`，不连接本机真实的 Broker，见 [testing](design-testing.md)。可选的 `observability` 段只接受 speed 的 `otel`、`otlp`、`stdout` 映射，默认配置不设置该段，因此不装配 OTel。其余都用缺省值时，配置只有一项：

```yaml
reconcile:
  rules: <devflow-workflow 的目录>/rules.yaml
```

更换地址或端口时，`main` 下的三项要一起写出，因为 speed 用配置文件里的 `http.listeners` 整个替换缺省值。漏写 `write-timeout` 会得到 speed 的 30 秒，登记项目可能来不及应答，所以少写一项就拒绝启动：

```yaml
http:
  listeners:
    main: {address: 127.0.0.1:40800, write-timeout: 5m, drain-timeout: 10s}
```

会话一侧的地址由启动脚本给出，更换地址或端口时一起改，见 [skill](design-skill.md)。

宽限时间的缺省值按落地之后的清理来定：空闲的会话最晚在最长的轮询周期 10 分钟之后得知单元落地，[查询通知](design-skill.md#查询通知)的定时任务刚建立时最晚大约 15 分钟，得知之后还要时间清理分支和关闭 issue。

数据库和日志的位置由数据目录得出，端点、MCP 服务和网页的挂载位置写在程序里，都不能配置。`host` 先从配置读出数据目录，取得锁之后用 `LoadConfig` 校验全部配置，再用校验过的值生成运行中的 speed 模块所读的配置文档，运行中的模块不读用户的文件。

`LoadConfig` 和运行配置文档的加载都经 speed 的配置模块。speed 每加载一次，就为这次登记的模块的每个敏感项在标准错误写一行，说明它的值来自哪一层，不写出值。配置里有 `observability.otlp` 时两次加载都登记 otlp 模块，`devflow serve` 的标准错误上敏感项 `observability.otlp.headers` 那一行因此出现两次，内容相同；`devflow migrate`、`project add`、`stats` 和 `stats origins` 只在读配置文件的那一次加载里登记 otlp 模块，各写一次。两次都保留：每一行对应一次实际的加载，启动在两次加载之间失败时，第一次写出的那一行仍在标准错误上。

配置不从环境变量取值，也不设环境变量的前缀，包括 GitHub 凭据；共享 GitHub 客户端只使用本机 `gh auth token --hostname github.com` 的登录，不在配置中提供 token 项。会话的环境里有 `DEVFLOW_SESSION` 等变量，在会话里执行 `devflow` 命令时，它们不应当影响配置。

规则文件不存在时拒绝启动，内容不合法时照常启动，由 `reconcile` 提出 `rules-invalid` 异常。

### 监听与时限

服务只有一个监听，名为 `main`，按路径的前缀分给下列端点：

| 端点 | 前缀 | 内容 |
|---|---|---|
| `api` | `/api`、`/mcp` | 各模块的接口，MCP 服务 `devflow`，登记项目，Dashboard 和回放的数据，统计。`session` 的中间件挂在这里 |
| `ops` | `/health`、`/ready`、`/openapi.json` | speed 的探针和接口文档 |
| `otel` | `/otel` | 接收会话的遥测，见 [telemetry](design-telemetry.md#接收地址)。不挂 `session` 的中间件，会话标识由请求体带来 |
| `dashboard` | `/` | speed 的 `webui` 模块提供的网页。它的通配路由占满整个端点，别的路由不能登记在这里 |

`host` 在每个端点的防护阶段登记一层中间件：`Host` 请求头是 IP 地址、`localhost` 或本机主机名的请求通过，其余返回 403，端口不限。MCP 的工具调用转成进程内的请求时沿用原来的 `Host`，同样通过。

`otel` 端点上的失败，包括 `host` 的 guard 返回的 403、未匹配路径或方法返回的 404 和 405，以及处理请求时的错误，都由唯一的 `ErrorResponder` 写成 OTLP Status（`google.rpc.Status` 的 protobuf，`Content-Type` 为 `application/x-protobuf`）；其他端点的错误仍是 `application/problem+json`。`otel` 端点的 `max-body-bytes` 仍是 0，请求体上限和判定顺序由遥测处理函数执行，见 [telemetry](design-telemetry.md#接收地址)。

| 时限 | 值 | 说明 |
|---|---|---|
| 读请求头、读请求 | 10 秒、30 秒 | speed 的缺省值，只限制请求的读取，不会打断已经读完、正在处理的调用 |
| 写应答 | 5 分钟 | 从读完请求头算起，到期之后应答写不出去。登记项目是最长的调用，它要读取几次 GitHub，再连接一次远端 |
| 连接空闲 | 120 秒 | 从一个请求结束算起，正在处理的请求不算空闲 |
| 排空 | 10 秒 | 从停止接收请求算起，到期仍没有结束的请求被切断 |
| 工具应答体 | 1 MiB | speed 的缺省值，超过时调用以错误结果结束 |

写应答的时限到期时，处理函数不会因此结束。要等外部系统的处理函数因此必须同时等三件事：自己的结果、请求的上下文取消、`http.Draining`。客户端断开时请求的上下文取消；服务开始停止时 `http.Draining` 可读，处理函数随即返回 `stopping`。访问 GitHub 和执行 git 的时限由 `external` 自己设。

### 登记项目的接口

`POST /api/v1/projects`，请求体 `{path, target?}`，返回 `{name, target}`，失败时返回[架构](../architecture.md#错误模型)的错误码。处理函数只调用 `external` 的登记项目。它不导出为 MCP 工具，也不要求会话标识，因为调用者是用户的命令行。

这是唯一不要求会话标识而会改变状态的接口，所以带 `Origin` 请求头的请求一律返回 403：命令行不带它，网页发出的 POST 请求一定带着它。

### 对业务模块的约定

`host` 按固定次序装配业务模块：启用 peers 时最先装配 `peers`，然后是 `external`、`session`，启用 train 时插入 `train`，然后是 `ledger`、`notify`、`reconcile`、`telemetry`、`stats`，启用 observe 时插入 `observe`，最后是 `dashboard` 与内嵌网页的 `webui`。缺省配置启用 peers、train 与 observe。`host` 把数据目录的路径传给 `peers` 的构造函数，再把 `peers` 的 `Service` 交给 `session` 和 `notify`，`peers.enabled: false` 时交的是空值；`notify` 在 train 启用时读取 `train` 的事件，在 peers 启用时经 `peers` 唤醒会话，两者都是可选的依赖，缺少时 `notify` 照常装配。`reconcile` 实现 `notify` 声明的接口 `AnomalyStates`，`notify` 不导入 `reconcile`；接口和设置它的方法 `SetAnomalyStates` 见 [notify](design-notify.md#供其他模块调用)。`reconcile` 依赖 `notify`，speed 按依赖次序先构造 `notify`、后构造 `reconcile`，`notify` 构造时还拿不到这个实现，所以它是晚绑定的：`host` 另外登记一个只有 `Init` 的装配模块，依赖 `notify` 和 `reconcile` 的服务，在它的 `Init` 里取出两者，调用 `SetAnomalyStates` 把 `reconcile` 的实现交给 `notify`。speed 先构造全部模块，再依次执行全部模块的 `Init`，最后才执行 `Start`，所以设置发生在两个模块都构造完之后、任何模块启动之前。没有设置时 `notify` 省略 `closed_anomalies`。`session` 的移交和注销经同一类晚绑定：`HandoverStep` 由 `session` 声明，`ledger` 和 `notify` 实现，`session` 先于它们构造，所以 `host` 在同一个只有 `Init` 的装配模块里，取出 `session`、`ledger` 和 `notify` 的服务，调用 `SetHandoverSteps(ledger, notify)`，次序先 `ledger` 后 `notify`；设置发生在全部模块构造完之后、任何模块启动之前，接口见 [session](design-session.md#进程内接口)。没有设置时 `session.handover` 和 `session.retire` 返回 `internal`。显式 `peers.enabled: false` 时 `peers` 构造函数不会被调用，数据目录里已有的 `peers.topic` 保持原样。显式 `train.enabled: false` 时 `train` 构造函数不会被调用，模块列表、路由、MCP 工具、`notify` 的 train 事件来源和后台工作都与未接入合并列车时相同；全新或纯基线数据目录的迁移和指纹也不含 train，已记录 train 迁移的数据目录保留已发布的 train 迁移作为休眠 schema，仍参与迁移和指纹且 pending train 迁移照常执行。显式 `observe.enabled: false` 时不调用 observe 构造函数、不注册任何 observe 路由或中间件、不装配 `metrics` 模块；有效的 observe 启用而 train 关闭的组合在配置校验阶段按 `config-error` 拒绝，不会走到装配。只有 observe 有效启用且 `observe.metrics` 为 true 时，`host` 才把共享 `internal/metrics` 的 `metrics.Module()` 加入运行，注入 observe、train 和 notify，并让 train 传给共享 GitHub 客户端；只有两者同时为 true 时才注册 observe 观察中间件和 OTel 回调。`observability` 段设置后，`host` 仅装配所选 speed `otel`/`otlp`/`stdout` 模块并注入 `service.name` 缺省值 `devflow`；默认配置不设置该段。`host` 的端点路由和 `/api/v1/observe/metrics` 只在 observe/metrics 相应启用时出现，不提供 ops `/metrics`。

speed 的变更日志模块 `changelog.db` 总是装配，不随任何开关变化。它在 `internal/host/modules.go` `DefaultModules` 给出的模块列表里，这份列表同时用于运行、`devflow migrate`、schema 指纹（`internal/host/fingerprint.go` `computeFingerprintModules`）和数据库检查的已知迁移（`internal/host/dbcheck.go` `declaredMigrations`），所以它的迁移集由数据库模块施加，进入指纹和已知迁移，与业务模块的迁移相同。它的配置取 speed 的缺省值，`changelog.db.poll-interval` 为 1 秒，`changelog.db.retire-every` 为 1 小时，devflow 不为它新增配置键。`notify` 声明流 `notify.notifications`，从 `changelog.db` 取得 `changelog.Log` 和 speed `pkg/changelog/changelog.go` 的 `changelog.Starter`，两者都是必需的依赖，由同一个实例交付；speed 按依赖次序先启动 `changelog.db`，再启动 `notify`。`notify` 把 `metrics.Recorder` 和 speed 的 `events.Registry` 列为可选依赖：只有 `metrics` 模块装配时它取得记录器，否则用空实现；取得 `events.Registry` 时登记 `notify.event` 的事件来源，取不到时跳过，见 [notify](design-notify.md)。

每个业务模块登记为一个 speed 模块，名字与包名相同，用 speed 的依赖声明写出它用到的下层模块。构造函数由 `host` 调用，时钟作为参数传入。需要本机负载的模块从 `host` 得到同一个取样器，与时钟一样：`host` 建一个 `hostload.System()`，同一个交给 `ledger` 和 `reconcile`。每次启动都新建一个注册表，业务模块不保存包级的可变状态，同一个测试进程里可以同时有几个服务。

| 时机 | 业务模块做什么 |
|---|---|
| 迁移 | 用嵌入的迁移文件建立自己的表。已经发布的迁移文件不再修改，改变表结构时增加新的文件。自增的编号用 `AUTOINCREMENT`，删除过期的内容之后，编号也不会重复使用。已有表的约束要放宽时，新的迁移文件重建这张表并保留原有的行，例如 notify 重建 `notify_positions` 让来源多出 `train`，见 [notify](design-notify.md#核心数据结构)。通知编号不用自增，取变更日志流的位置 |
| Migrate 阶段 | 迁移文件施加之后、任何模块 `Start` 之前，按依赖次序执行的升级步骤，用于迁移文件做不了的事：读别的模块的数据，或调用 speed 模块交付的能力。每次启动都执行，每一步都必须可以重做。例如 `notify` 在 `session` 和 `changelog.db` 之后，给每个已有会话补建[已读位置](../../glossary.md)和[交出位置](../../glossary.md)，再把流 `notify.notifications` 接续到升级之前发出过的最大编号，见 [notify](design-notify.md)。`devflow migrate` 只施加迁移文件，不执行这个阶段，留到下一次启动服务 |
| `Init` | 登记路由、工具和中间件 |
| `Start` | 启动自己的后台工作，它们的上下文从 `Start` 收到的上下文派生。表在这之前已经建好，`New` 里不读写数据库。`session` 有后台工作（最近一次调用的持久保存和离线标记），启动次序不变 |
| `Stop` | 取消自己的后台工作，等它返回 |

数据库连接打开外键约束，使用 WAL。写事务开始时取得写锁，等锁最多 5 秒，到期按 `internal` 失败。只读而要看到同一时刻内容的，用只读事务（`sql.TxOptions{ReadOnly: true}`），它不取写锁；用普通事务读取会挡住全部写入。

`dashboard` 端点的 `webui` 由 `host` 用 [dashboard](design-dashboard.md) 导出的网页文件构造。

### 托管

服务由 launchd 或 systemd 托管，不属于任何会话，会话全部退出之后继续运行（REQ-operations-003）。托管配置由用户安装，要满足：

- 运行 `devflow serve`，以非零退出码结束时重新启动。正常停止的退出码是 0。
- `PATH` 含有 `git` 和 `gh` 所在的目录。launchd 给出的缺省 `PATH` 只有系统目录，缺少 `gh` 时服务能启动，但读不到 GitHub。
- 标准错误写到文件。启动失败的原因写在那里，这时日志可能还没有打开。

## 依赖

| 依赖 | 用途 |
|---|---|
| speed 的 `config`、`log`、`db/sqlite`、`changelog.db`、`http`、`mcp`、`ops`、`webui` | 读取配置，写日志，打开数据库并执行迁移，提供 notify 所用的变更日志，监听，导出工具和事件类型，提供探针和网页 |
| [dashboard](design-dashboard.md)、[observe](design-observe.md)、[stats](design-stats.md)、[train](design-train.md)、[reconcile](design-reconcile.md)、[notify](design-notify.md)、[telemetry](design-telemetry.md)、[ledger](design-ledger.md)、[session](design-session.md)、[external](design-external.md)、[peers](design-peers.md) | 装配；登记项目时调用 `external`；统计命令用 `stats` 的渲染函数；peers、train 和 observe 按配置条件装配 |
| `internal/metrics`、speed 的 `observability` 模块 | 仅在 observe/metrics 同时启用时装配 metrics 记录器和读取器；`observability` 按配置选择 OTel、OTLP 或 stdout |
| `internal/clock` | 取得真实时钟，传给各模块，见 [testing](design-testing.md) |
| `internal/hostload` | 量本机的 1 分钟平均负载、在线的逻辑 CPU 数和可用内存占总内存的比例，交给 `ledger` 和 `reconcile` |
| 操作系统的文件锁 | 单例 |
| SQLite 的完整性检查 | 启动时检查数据库是否损坏 |

`host` 在最上层，业务模块都不依赖它，符合[架构](../architecture.md#架构不变量)的不变量。迁移是否做过从 speed 的迁移记录表 `db_migrations` 读出，`host` 不写这张表。

## UML 图

```mermaid
sequenceDiagram
    participant M as launchd 或 systemd
    participant H as host
    participant D as 数据目录
    participant B as 业务模块
    participant W as 监听

    M->>H: devflow serve
    H->>H: 从配置读出数据目录
    H->>D: 取得单例锁
    H->>H: 校验全部配置
    H->>D: 检查数据库是否完好，迁移记录是否认识
    H->>D: 必要时保存迁移安全快照
    H->>D: 打开数据库，执行新的迁移，写入 schema.fingerprint
    H->>B: 启用全部模块时按依赖（Kahn）启动业务模块：external、peers、session、ledger、telemetry、train、notify、observe、reconcile、dashboard、stats；webui 没有 Start
    H->>W: 打开监听
    Note over H,W: 运行中
    M->>H: 停止信号
    H->>W: 不再接收请求，发出排空信号
    W-->>H: 正在处理的请求结束
    H->>B: 按相反的次序停止
    H->>D: 关闭数据库和日志，释放锁
```

监听最后打开、最先关闭，请求因此不会遇到还没有启动或已经停止的模块。监听不等第一次观察完成，GitHub 读不到时服务照样启动；同样不等 `peers` 登记到 Broker，Broker 不可用时服务照样启动（REQ-operations-032）。业务模块启动的次序来自它们的依赖声明，停止时相反，所以处理变化的模块总是先于提供变化的模块停止，没有处理完的变化留到下一次启动。train 和 observe 都关闭时，实际启动顺序是 external、peers（启用时）、session、ledger、notify、reconcile、telemetry、dashboard、stats。

## 核心数据结构

### 数据目录

```
<数据目录>/
├── devflow.lock                  单例锁，内容是进程号、启动时间和监听地址
├── state.db                      数据库，另有 WAL 和共享内存文件
├── schema.fingerprint            当前模块迁移集的 SHA-256 指纹
├── peers.topic                   专用话题的名字，启用 peers 时不存在就生成
├── backups/
│   └── state-<UTC>.db            迁移安全快照，按 host.backup-keep 保留最新若干份
└── logs/devflow.log              JSON 日志，按大小滚动
```

数据目录和 `backups/` 的权限是 0700，文件是 0600，因为里面有 issue 的评论。备份目录不存在时不会仅因启动而创建；只有需要保存迁移安全快照时才建立。

`peers.topic` 由 [peers](design-peers.md#核心数据结构) 在 `Start` 里读出，不存在时生成，内容不合格式时重新生成，读不出或写不进时这一次运行里 peers 通道不生效，服务照常启动，格式和写入方式见那里（REQ-operations-036）。它不在数据库里：迁移安全快照不包含它，移走 `state.db` 从空的账开始时它保持不变，[专用话题](../../glossary.md)的名字因此跨重启和账的重建保持不变（REQ-operations-033）。`devflow migrate` 不启动业务模块，不创建它。

`state.db` 里也有遥测，通常占数据库的大部分（[ADR-telemetry-in-service](../../adr/adr-telemetry-in-service.md)）。过期的遥测删除之后，文件不缩小，空出的页留给以后的写入；要缩小文件，停下服务，手工整理之后再启动。文件越大，启动时的完整性检查越久。

## 核心算法与流程

### 走查

以一次中途失败的升级和之后的数据库损坏为例。初始状态：账里最大的[通知编号](../../glossary.md)是 57，engineer-1 定时查询通知，最后处理完的是 57 号。

1. 用户停止服务，换上新程序再启动，新程序带 `ledger` 和 `notify` 的各一个新迁移。`host` 取得锁，完整性检查通过，开始迁移。`ledger` 的迁移成功，`notify` 的迁移因为磁盘写满而失败，服务以退出码 1 结束，写明是 `notify` 的哪个文件。
2. 用户腾出空间，再启动。`ledger` 的迁移已有记录，不再执行；`notify` 的迁移没有留下任何内容，从头执行一遍，这次成功。随后 `notify` 的 Migrate 阶段把 engineer-1 已有那一行的[交出位置](../../glossary.md)定为升级之前发出过的最大编号 57，[已读位置](../../glossary.md)是迁移加列时的 0，最近一次查询的时间不变，再把流 `notify.notifications` 接续到 57。账的内容不变，engineer-1 继续定时查询，标识仍然有效，带着 57 号查询照常被采用。
3. 之后产生 58 号到 61 号，engineer-1 处理到 61 号。`state.db` 损坏，下一次启动时完整性检查没有通过，服务以退出码 1 结束，写明文件的位置。
4. 用户把 `state.db` 连同 WAL 和共享内存文件移到别处，再启动。`host` 建立新的数据库，里面没有项目、会话和条目。用户用 `devflow project add` 重新登记项目。
5. architect-a 和 engineer-1 的下一次调用得到 `not-registered`，各自重新登记名字。engineer-1 带着 61 号查询，新库里它的[交出位置](../../glossary.md)是 0，61 不被采用：应答是空列表加 `reset: true`，没有 `last`。engineer-1 丢掉 61，之后不带编号查询。
6. 开着的 issue 和没有登记的分支满宽限时间之后成为异常。这时项目还没有条目，异常没有接收者，architect-a 用 `reconcile.list` 查到它们，与 engineer-1 一起补登。之后的第一条通知是 1 号，engineer-1 不带编号查询时收到它，此后带应答的 `last` 查询。

### 启动的次序

下面的次序不能颠倒：

- 先取得锁，再读写数据目录里的其他文件。数据目录写在配置里，所以取得锁之前只从配置读出这一项，其余的校验在取得锁之后。
- 先检查数据库，再执行迁移。完整性检查没有通过，或者迁移记录里有程序不认识的迁移时，数据库保持原样。

停止服务时，第一个 `SIGTERM` 或 `SIGINT` 开始有序停止，第二个立即退出。立即退出与崩溃相同：没有提交的事务不生效，文件锁由操作系统释放，下一次启动从各模块的处理位置继续。

### 升级

用户停止服务，替换程序，再启动；也可以在启动前先运行 `devflow migrate --config <文件>`。两条路径使用同一把数据目录锁、同一份迁移清单、同一套备份和指纹逻辑。`host` 把数据库里的迁移记录与程序带的迁移比较：

| 情况 | 做什么 |
|---|---|
| 数据库不存在或为空 | 建立新的数据库，执行全部迁移，不创建备份目录，成功之后写入 `schema.fingerprint` |
| 两边相同且指纹一致 | 直接启动或迁移，不备份 |
| 程序有新的迁移，或已有非空数据库的 schema 指纹缺失/不同 | 先在 `<data-dir>/backups/state-<UTC>.db` 保存一份迁移安全快照（同一秒已有快照时顺延到下一秒，不覆盖已有文件），再按模块的依赖次序逐个文件执行；每个文件与它的记录在同一个事务里，所以失败的文件不留下任何内容，已经做完的不再重做（REQ-operations-024）。成功后写入新的 `schema.fingerprint`；失败时保留快照和旧指纹，错误中写明备份路径 |
| 记录里有程序不认识的迁移 | 数据由更新的版本写入，拒绝启动或迁移，不改动数据库 |

迁移安全快照使用 SQLite 备份，保留 `host.backup-keep` 份最新的 `state-*.db`，它只用于升级回退，不是通用账备份。train 迁移缺省随合并列车启用而声明并参与 schema 指纹：缺省配置在已有非空基线数据库上首次启动时，先按上表保存一次迁移安全快照，再执行 train 迁移并写入新的 `schema.fingerprint`；空数据库首次启动建立数据库并执行全部迁移，不创建备份目录；重复启动迁移集和指纹一致，不再备份。显式 `train.enabled: false` 时，全新或纯基线数据目录保持纯基线，不创建 train 表，迁移、备份和指纹与未接入合并列车时相同；已有数据目录记录了 train 迁移时，进入休眠 schema 模式：train 运行时模块不装配，但已发布的 train 迁移仍留在迁移清单和指纹集内，pending train 迁移照常执行，已有表和记录保留；没有尚未执行的 train 迁移的开关切换（同一迁移集合）不产生额外备份或指纹变化，存在尚未执行的 train 迁移并执行时迁移集合变化，按正常迁移流程产生一次性安全备份并更新指纹；之后重新启用 train 同理，无尚未执行的迁移时不产生多余的备份或指纹变化。不会自动删除或改写已有 train 表。

`changelog.db` 的迁移集与业务模块的迁移一样参与上表：第一次带着它启动的已有非空数据库，先保存迁移安全快照，再施加它的迁移。迁移文件施加之后，各模块的 Migrate 阶段在 `Start` 之前执行。`notify` 在这个阶段把流 `notify.notifications` 接续到本库发出过的最大编号，使升级之后的编号大于升级之前发出过的全部编号（REQ-notice-067），规则见 [notify](design-notify.md)；流的位置大于 0 而落后于这个编号时，启动失败，错误同时写明两个值，流不被改动。

`devflow migrate` 在配置校验、数据库完整性检查和迁移期间都不打开监听，不启动业务模块，不读取 GitHub 凭据；它只把声明了迁移的模块注册到迁移阶段，不执行模块的 Migrate 阶段，通知编号的接续和已读位置的补建留到下一次启动服务，其间服务不运行，不产生通知。`serve` 与 `migrate` 不能同时使用同一个数据目录。旧独立服务留下的状态目录（例如 `.merge-train/state.db`）不导入，`host` 只读取 `<data-dir>/state.db`，也不从旧状态目录读取项目、配置或凭据。

升级之后不能直接用旧版本使用新的数据库，旧版本的程序不认识新的迁移；需要回退时按[迁移指南](../../migration.md)恢复迁移安全快照并换回旧程序。规则文件用到新的写法时，先升级服务，再更新 skill；次序反了会出现 `rules-invalid` 异常，升级服务之后自动消失。

程序和 skill 在同一次发布里一起给出，版本相同。安装、托管和升级的步骤写在仓库的 `README.md` 里。从 merge-train 迁移、配置对应关系以及回退步骤见[迁移指南](../../migration.md)。

### 数据库损坏

完整性检查没有通过时，服务拒绝启动，写明文件的位置（REQ-operations-029）。它不修复，也不自己换上新的数据库：建立空的账会让全部 issue 和分支变成没有登记，这一步由用户决定。用户把 `state.db` 连同 WAL 和共享内存文件一起移走，再启动，就从空的账开始。完整性检查只看数据库文件：WAL 中间损坏时，SQLite 从损坏处往后丢弃，与崩溃留下的不完整尾部无法区分，这部分登记不会恢复，由对账和会话补上。

账这样重建：

| 丢失的内容 | 怎样得到 |
|---|---|
| 项目 | 用户重新登记 |
| 会话的名字 | 会话的下一次调用得到 `not-registered`，重新登记名字 |
| 没有结束的条目和它们的事件 | 由会话补登。开着的 issue、没有登记的分支和 PR，由对账作为异常列出 |
| 已经结束的条目、决策、待定事项和统计 | 不重建 |
| 遥测和它的汇总 | 不重建 |
| 通知 | 不重建。编号从 1 重新开始；会话手里的旧编号大于新库里的交出位置 0，不被采用，应答带 `reset`，从已读位置 0 之后返回，见 [notify](design-notify.md#查询)。客户端带旧游标重新订阅时，新通知的事件 ID 含它的保存时刻，与旧库里同号的通知不同，不被客户端当作见过的事件丢掉 |
| 会话最近一次查询的时间、已读位置和交出位置 | 不重建。会话重新登记名字之后，下一次查询时重新记下 |
| 会话的 peers 地址 | 会话重新登记名字时重新上报 |

条目的编号也从 1 重新开始，所以会话说到以前的条目时用 issue，不用编号。`peers.topic` 不在数据库里，专用话题不变，会话不用重新加入。

## 错误与失败语义

| 情况 | 行为 | 退出码 |
|---|---|---|
| 参数或配置不合法 | 写明是哪个参数或哪个键、现在的值和要求 | 2 |
| 锁已被占用 | 写明占用者的进程号和启动时间，不改动数据目录 | 1 |
| 数据目录或里面的文件不能读写，`peers.topic` 除外 | 写明路径和系统给出的原因，不说成数据库损坏 | 1 |
| 启用 peers 时 `peers.topic` 的内容不符合格式 | 照常启动，`peers` 生成新的专用话题覆盖写入，写警告日志，写明文件的路径 | 继续运行 |
| 启用 peers 时 `peers.topic` 读不出或写不进 | 照常启动，这一次运行里 peers 通道不生效，写警告日志，写明文件的路径 | 继续运行 |
| 启用 peers 而本机没有 Broker、连不上或版本对不上 | 照常启动，peers 通道不生效，`peers` 在后台按 SDK 的方式重连，见 [peers](design-peers.md#错误与失败语义) | 继续运行 |
| 完整性检查没有通过 | 拒绝启动，不改动数据库。写明文件的位置，以及移走它可以从空的账开始 | 1 |
| 迁移失败 | 写明哪个模块的哪个文件；如果已保存迁移安全快照，写明快照路径。下一次启动或 `migrate` 从失败的那个文件继续 | 1 |
| 迁移安全备份失败 | 拒绝启动或迁移，写明备份目录或文件的路径和原因，不改动数据库 | 1 |
| 模块的 Migrate 阶段失败，例如通知编号的接续失败，或流 `notify.notifications` 的位置落后于本库发出过的最大编号 | 拒绝启动，写明哪个模块和原因；落后时写明两个值，不改动流。这个阶段的步骤都可以重做，下一次启动从头执行 | 1 |
| 数据由更新的版本写入 | 拒绝启动，不改动数据库。写明要用新版本 | 1 |
| 端口被占用 | 按次序停止已经启动的模块 | 1 |
| 磁盘写满 | 当前的事务回滚，调用返回 `internal`，查询照常 | 继续运行 |
| 排空时限到期 | 切断剩下的请求，没有提交的登记不生效，写警告日志，继续按次序停止 | 0 |

服务停着时端口没有进程监听，会话的调用立即得到连接失败（REQ-operations-015）。地址固定，会话标识保存在数据库里，服务恢复之后会话用原来的连接配置继续调用，不用重启（REQ-operations-016）。

## 并发与事务边界

- 单例锁不等待，从读写数据目录之前一直持有到数据库关闭之后。锁文件只原地改写内容，不改名、不删除，否则第二个进程会锁住另一个文件。
- 锁按数据目录计算。另一份配置指向另一个数据目录的服务不受它限制，这种用法只用于测试。
- 完整性检查、迁移安全快照和迁移都在没有监听、没有业务模块运行时进行；`serve` 和 `devflow migrate` 都持有同一把单例锁，互斥运行。
- 迁移安全快照只对已有内容且 schema 指纹缺失或不同的数据库创建，并保留最新 `host.backup-keep` 份；失败不删除旧备份。
- `project add` 不取得锁，也不打开数据库。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 命令行与配置 | 已实现 | `cmd/devflow`、`internal/host` |
| 单例锁、启动与停止 | 已实现 | `internal/host` |
| 监听、时限与登记项目的接口 | 已实现 | `internal/host` |
| 数据库的检查与升级 | 已实现 | `internal/host` |
| 离线迁移 `devflow migrate` | 已实现 | `internal/host/cli.go`、`internal/host/migrate.go` |
| 迁移安全备份、schema 指纹与清理 | 已实现 | `internal/host/backup.go`、`internal/host/fingerprint.go`、`internal/host/datadir.go` |
| train/observe 配置校验与条件装配 | 已实现 | `internal/host/config.go`、`internal/host/modules.go`、`internal/host/assembly.go` |
| `session.offline-after` 的校验，交给 session 和 notify | 已实现 | `internal/host/config.go`、`internal/host/modules.go` |
| train/observe 缺省启用与 observe/metrics/observability 门控 | 已实现 | `internal/host/assembly.go`、`internal/host/observability.go` |
| 统计命令 | 已实现 | `internal/host` |
| `peers.enabled`、`peers.topic` 与 peers 的条件装配 | 已实现 | `internal/host/config.go`、`internal/host/datadir.go`、`internal/host/doc.go`、`internal/host/modules.go` |
| 向 notify 注入 `AnomalyStates` 和 peers 的 `Service` | 已实现 | `internal/host/assembly.go`、`internal/host/latebind.go`、`internal/host/modules.go`、`internal/notify/module.go`、`internal/notify/service.go` |
| 装配 speed 的 `changelog.db`，迁移、指纹和数据库检查包含它 | 已实现 | `internal/host/modules.go`、`internal/host/start.go`、`internal/host/migrate.go`、`internal/host/fingerprint.go`、`internal/host/dbcheck.go` |
| notify 的 Migrate 阶段：流 `notify.notifications` 的接续，已读位置和交出位置的补建 | 已实现 | `internal/notify/migrate.go`、`internal/notify/migrate_reads.go`、`internal/notify/module.go`、`internal/notify/migrate_test.go`、`internal/notify/module_test.go`、`internal/testkit/notify_read_positions_test.go`、`internal/host/l3/upgrade_external_shelving_test.go` |
| 向 notify 注入 `metrics.Recorder` | 已实现 | `internal/notify/module.go`、`internal/notify/service.go`、`internal/host/assembly.go`、`internal/host/modules.go` |

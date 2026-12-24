# testing 模块

`testing` 是 `internal/testkit` 和 `internal/clock` 的实现，为服务的测试提供时钟、GitHub 和会话的替身，以及用真实 git 建立的沙箱仓库。本文另外规定启动脚本和规则文件怎样测试、会话遵守流程的程度怎样评测，以及每条需求由哪一种测试覆盖。除了时钟接口，它的代码都不进入生产进程。推导和核对的规则写成不访问外部的函数，用随机组合检查；git 的行为用真实的 git 检查；会话会不会照流程做，只能让真实的会话面对设好的开局来看。

首次阅读依次看测试分层、走查和验证方法。替身的接口、故障注入的表和覆盖映射供查阅。本文已合并 train 与 observe 的统一替身/分层约定；完整的统一覆盖表见下文的覆盖映射（Task 3 的 3.4 至 3.6、3.10 只补测试与 Harness，observe/telemetry 的生产属 #420 与 #468 的 #469 至 #471）。

## 职责

- 定义时钟接口，给生产代码提供真实时钟，给测试提供手动推进的时钟。
- 提供 `FakeGitHub`，保存测试设定的 issue（包括类型和正文）、评论、PR 和 CI，记录收到的每个请求，并能模拟故障。
- 提供 `SandboxRepo`，用真实 git 建立远端、几个克隆和 worktree，模拟落地、强制更新和直接推送。
- 提供 `FakeSession`，作为 MCP 客户端带着请求头调用工具，包括查询[通知](../../glossary.md)，并打开通知的订阅。
- 提供 `FakePeers`，代替 peers（[REF-peers](../../references.md)）模块的 `Service` 记录服务发出的消息，设定[专用话题](../../glossary.md)的名字、话题里的地址和发送的错误，不连接真实的 Broker。
- 提供 `Harness`，装配服务的全部或一部分，能中断之后用同一个数据目录重新启动。
- 提供单元测试取得 speed 的 `changelog.Log` 的装配，装配真实的 `changelog.db` 模块。
- 用测试保证模块之间的依赖方向，以及服务对 GitHub 和用户的仓库只读。
- 规定启动脚本和规则文件的测试、会话的评测和验收各用什么办法。
- 维护每条需求到测试的覆盖映射。

### 非职责

- 定义规则。测试的预期来自需求和各模块的设计文档。
- 证明 GitHub、Claude Code 和 train 的实际行为。替身只按设计依据的行为应答，实际行为由验收检查。
- 运行 CI。

## 统一替身与测试分层

`internal/testkit` 为 devflow 各模块提供同一套测试基础设施，train 不再有单独的测试框架：

| 位置 | 提供什么 | 约束 |
|---|---|---|
| `internal/clock`、`internal/testkit/testclock` | 生产时钟接口、手动时钟与 `After` | 测试推进时间驱动 polling、退避、超时、保留期；L3 使用真实时间 |
| `internal/testkit/fakegithub` | 统一 `FakeGitHub`：issue/评论/PR/CI 读取、train 的 check-run、commit status、workflow run、job、job 日志重定向、required checks/ruleset、runner、写接口与故障注入 | 默认只读；写接口只在显式启用 train 的测试中打开；未建模请求 501 并在测试结束失败；保护规则按 422/带保护标记 403 应答 |
| `internal/testkit/sandbox` | `SandboxRepo` 及仓库 fixture：bare 远端、clone、worktree、提交、合并、强推 | 使用真实 git CLI 与固定提交元数据；不保存 `.git` 二进制；只在 `t.TempDir()` 下生成 |
| `internal/testkit/dbtest` | 临时 SQLite 数据库与迁移辅助 | 每个用例独立数据库；不在生产代码中导入；`dbtest.Open` 只把模块按声明登记、驱动到 `core.StageMigrate`，参与者只有 sqlite，取不到任何能力 |
| `internal/testkit`（变更日志装配，与 `dbtest.Open` 并列） | 单元测试取得 speed 的 `changelog.Log` | 登记 config、sqlite、speed 的 `changelog.db` 和声明流的模块，用 `core.Drive` 驱动到 `core.StageStart`，参与者包括 sqlite 和 `changelog.db`，再用 `core.Resolve[changelog.Log]` 取得；speed 和 devflow 都没有 `changelog.Log` 的替身，测试只用真实的 `changelog.db` |
| `internal/testkit`（`Harness`、`FakeSession`、`FakePeers`、`assert`） | 装配、重启、可控时钟、MCP 调用头、通知订阅的客户端、代替 peers 模块 `Service` 的替身与断言 | 支持全部模块或部分模块装配；与生产相同，装配真实的 `changelog.db`；Harness 固定保持 observe/train/peers 基线关闭（显式隔离基线，不是生产缺省；生产 `LoadConfig` 缺省启用三者），需要 train/observe 的测试显式打开；需要 peers 的测试注入 `FakePeers`，不连接真实的 Broker socket |
| `internal/testkit/l2`、`scenarios` | HTTP/MCP/页面集成和固定场景 | 复用 testkit 替身，不另造第二套基础设施 |
| `internal/testkit/evals`、`evals/scenarios` | 真实会话评测：真实 devflow + 真实 train + 单一 `devflow` MCP + 沙箱仓库 + FakeGitHub + 记录调用 `gh` | 评测内不设独立的 train 服务或工具替身；默认场景显式保持 observe 与 train 关闭的隔离基线（不是生产缺省），需要 train 的场景显式启用 train |

测试分层统一为 L0 至 L3：

- **L0**：不访问外部 I/O 的规则函数和状态表驱动测试，包括 ledger 推导、notify 接收者、reconcile 判定、train 状态转换/提交校验/资源计算；随机组合与固定用例都从同一组纯数据开始。
- **L1**：真实 SQLite、sandbox 仓库、FakeGitHub、`FakePeers`、手动时钟和模块 actor/只读投影；train 的 actor、动作队列、资源仲裁、失败证据，observe 的视图/报告投影，以及 notify 的三个来源、[搁置](../../glossary.md)、通知编号的接续、[已读位置](../../glossary.md)、交付时延、订阅的写出回报和经 peers [唤醒](../../glossary.md)在这一层验证。测试不直接写 train 表，需要中间状态时走公开 operation 或注入点；需要断言表行/失败证据时只通过只读连接。`Harness` 在这一层同样装配 speed 的入口：L1 的用例用 `FakeSession` 的 `Call`、`Notifications`、`Woken`、`Pushed` 和 `Subscribe` 驱动被测的模块、读出结果，请求与应答本身的格式和错误在 L2 验证。
- **L2**：验证 speed `http`、`mcp` 与网页入口上的行为：operation 的请求/应答、统一 `apperr.Error` 响应、`otel` 端点的错误响应为 OTLP Status、MCP 重放、`notify.event` 订阅的打开、事件、截断和结束以及守卫 `notify.state`、ETag/cursor/schema 头、生产缺省（通过 `LoadConfig` 或真实启动缺省启用 train/observe）、显式关闭、observe/train 依赖校验与 Harness 显式基线关闭行为；不启动真实进程，可注入手动时钟。
- **L3**：启动真实 `devflow serve` 进程，使用临时数据目录、sandbox 仓库和 FakeGitHub；验证单例锁、配置/迁移/备份、停止与崩溃恢复、真实时间路径以及完整的单服务 MCP 和 train 旅程。需要精确控制时钟、长轮询和 observe 指标时间的用例放在 L2。

必需检查把耗时的测试包拆成独立的 job：`internal/host/l3` 分成两个分片 job，`internal/testkit/l2/dashboard` 分成两个分片 job，`internal/testkit/l2/train` 整个包单独一个 job，其余 L2 包合在一个 job；`go-test-services` 只把 host 部分从 `./internal/host/...` 收窄为 `./internal/host`，不再包含 L3，其余 11 项包参数保持不变（共 12 项包参数）。分片按精确的顶层测试名用 `-run` 选择：L3 的 111 个测试分成 51/60，dashboard 的 56 个分成 29/27，train 的 72 个由整个包的目标覆盖；`tools/check-go-shards.py` 每次检查每个分片包（L3 和 dashboard）的所有可运行测试恰好属于一个分片，train 由整包目标覆盖，新增、改名或移走的测试没有分片就会使检查失败。各分片是独立的进程和 job，同一个进程里用到沙箱仓库和代替 `gh` 的测试仍依次运行；测试不使用重试，也不放宽断言，`check-go-l2` 和 `check-go-l3` 整包目标只用于本地完整运行。

train 与 observe 共用 FakeGitHub 的端点与状态机，不复制两套 fake：

| 能力 | FakeGitHub 行为 |
|---|---|
| 读取 target head、比较提交 | 从 sandbox 仓库读取 head/关系；不存在返回 404 |
| 检查与运行 | 脚本化 check-run、commit status、workflow run/attempt、job、job 日志（302 重定向）、required checks 与 ruleset；workflow run 列表支持 external 用的 `created` 时间段条件、external 从现有的库升级时用的 `head_sha`、`branch`、`event` 组合条件和 train 用的 `status`、`head_sha` 条件，按创建时间从新到旧排列，带条件的列表像 GitHub 一样最多返回 1000 个、应答的总数照实给出，单个 run 经 `/actions/runs/{id}` 按编号读取、已删除的返回 404，单次尝试经 `/actions/runs/{id}/attempts/{n}` 和 `/actions/runs/{id}/attempts/{n}/jobs` 读取；支持分页和条件请求 |
| 写请求 | check request 创建/关闭、分支删除、`force=false` ref 更新、失败 job 重跑、run 取消；保护存在但无必需检查时允许更新，声明必需检查且失败/排队/未出现时返回带保护标记 422；`SetPushRestriction` 返回 422 |
| 故障与注入 | 5xx、429/403 限流（带 `Retry-After`/重置头）、延迟、`ApplyThenFail`、`KillOn` 崩溃钩子；一次 attempt 只记录一个结果 |
| 未建模请求 | 记录后返回 501，并在测试结束时报告为失败；只读测试因此顺带确认服务不写 GitHub |

`FakeGitHub` 的 check-run 状态为 `absent`、`queued`、`in_progress`、`succeeded`、`failed`；测试推进状态，不自动前进。`rerun-failed-jobs` 只把失败 job 置回 queued。repo fixture 的固定提交图放在 `internal/testkit` 的测试数据中，L3 在临时目录初始化 bare 远端和 clone。生产代码不导入 `internal/testkit`，由导入关系测试保证。

## 外部接口契约

### 时钟

`internal/clock` 的接口由生产代码使用。需要时间的模块都从 [host](design-host.md) 得到同一个时钟，不直接读取系统时间：

```go
package clock

type Clock interface {
    Now() time.Time
    After(d time.Duration) <-chan time.Time
}
```

真实时钟的 `Now` 返回去掉单调时钟读数的 UTC 时间。电脑休眠期间单调时钟可能不走，带着它的两个时间相减，间隔里没有休眠的时长，`reconcile` 就认不出服务中断过。手动时钟只在调用 `Advance` 时前进。

### 测试使用的接口

只供测试使用，不对生产代码承诺稳定。

```go
package testkit

func NewHarness(t *testing.T, opts ...Option) *Harness // 选项可以只装配到某个模块为止
func WithTimeout(d time.Duration) Option               // Settle、WaitFor、WaitNotify 与 WaitPeersMessage 的等待上限，显式值原样使用；缺省十秒经 coretest.Scale 按竞态倍率和 GATE_TIME_SCALE 放宽
func WithPeers(p *FakePeers) Option                    // 启用 peers 并用替身代替 peers 模块的 Service；不给出时 peers 关闭

func (h *Harness) Start()
func (h *Harness) Stop()               // 有序停止
func (h *Harness) Kill()               // 不执行停止的步骤
func (h *Harness) Settle()             // 等到没有可以立即处理的变化
func (h *Harness) Clock() *ManualClock
func (h *Harness) GitHub() *FakeGitHub
func (h *Harness) Repo(project string) *SandboxRepo
func (h *Harness) Session(project, name string) *FakeSession // 生成新标识，同名就是同一个会话恢复，登记时写明接替
func (h *Harness) Connect(key string) *FakeSession // 只连接，不登记名字
func (h *Harness) Restart(opts ...Option)          // 用同一个数据目录重新装配
func (h *Harness) Elapse(d time.Duration)          // 按观察和核对的较小间隔一步步推进，每一步之后 Settle
func (h *Harness) ReadStates() []notify.ReadState  // 在一个只读事务里调用 notify 的 ReadStates，读 Acked、Offered、Unread、OldestUnreadAt、OldestUnofferedAt、最近一次查询的时间和唤醒状态

func (g *FakeGitHub) SetRepo(project string, r Repo)
func (g *FakeGitHub) SetIssue(project string, i Issue)
func (g *FakeGitHub) AddComment(project string, issue int, body string)
func (g *FakeGitHub) EditComment(project string, issue, n int, body string) // 改 issue 的第 n 条评论，从 1 数起；只更新内容和更新时间
func (g *FakeGitHub) SetPullRequest(project string, p PullRequest)
func (g *FakeGitHub) SetRun(project string, r WorkflowRun) // 含各 job 的结果
func (g *FakeGitHub) Rename(from, to string)
func (g *FakeGitHub) SetQuota(limit, remaining int, reset time.Time) // 之后每个应答的配额头；没有调用时配额充足
func (g *FakeGitHub) Fail(f Fault)
func (g *FakeGitHub) Requests() []Request
func (g *FakeGitHub) RequestNotification() <-chan struct{} // 下一个请求记录之后关闭

func (r *SandboxRepo) Clone(dir string) string            // 再建一个克隆
func (r *SandboxRepo) Worktree(clone, branch string) string
func (r *SandboxRepo) Commit(dir string, files map[string]string) string
func (r *SandboxRepo) Push(dir, branch string)
func (r *SandboxRepo) Land(segment string)                // 用快进方式更新目标分支
func (r *SandboxRepo) ResetTarget(commit string)          // 强制更新
func (r *SandboxRepo) Break()                             // 远端不可读，再次调用恢复
func (r *SandboxRepo) Git(dir string, args ...string) (string, error) // 执行任意 git 命令
func (r *SandboxRepo) Edit(dir string, change func())     // 测试直接改动克隆时用，改动不算服务做的

func (s *FakeSession) Call(tool string, args any) Result
func (s *FakeSession) Notifications(after int64) NotificationList // 查询一次，立即返回
func (s *FakeSession) Woken(after, n int64) NotificationList // 带 after 和 woken=n 调用一次 notify.events，就像收到唤醒消息
func (s *FakeSession) Pushed(after, n int64) NotificationList // 带 after 和 pushed=n 调用一次 notify.events，就像收到推送的事件
func (s *FakeSession) Subscribe(ctx context.Context, req eventsclient.StreamRequest) (*eventsclient.Subscription, error) // 带本会话的 Devflow-Session 打开订阅，req.Name 写 notify.event
func (s *FakeSession) Exit()                              // 断开全部连接，之后不再调用
func (s *FakeSession) Export(signal string, body []byte, gzip bool) ExportResult // 以本会话的标识作资源属性 devflow.session，发到 otel 端点；返回状态码和 partial_success

func (p *FakePeers) SetTopic(topic string)                // Topic() 的返回值，空串表示这一次运行话题文件不可用；在 Start 或 Restart 之前设定
func (p *FakePeers) SetRegistered(ok bool)                // 服务是否已登记成功；由假变真时依次调用 OnRegistered 登记的回调，回调都返回之后 Registered 才读得到真
func (p *FakePeers) SetMembers(addresses ...string)       // 专用话题里现有的地址
func (p *FakePeers) FailSend(address string, err error)   // 之后向这个地址发送返回 err；err 为 nil 时恢复为发送成功
func (p *FakePeers) Sent() []PeersMessage                 // 服务发出的消息：地址、文本、发送时刻
func (p *FakePeers) Listed() []time.Time                  // 服务每次列出专用话题的时刻
```

`Harness.Start` 首次默认启动使用 `127.0.0.1:0`，由 host 绑定系统分配的地址并经 speed 的 `ListenerAddresses` 取得实际绑定地址；之后的默认 `Start` 和 `Restart` 复用最近一次成功启动绑定到的地址（默认路径下就是首次绑定到的端口），`WithConfig` 显式给出的固定地址则原样交给 host，显式改成另一地址或端口 0 后，后续默认启动复用的是那次成功启动绑定到的地址。`Harness.Config()` 在首次 `Start` 前返回零值，成功启动后返回最近一次传给 `host.Start` 的配置，其中 `Address` 规范化为实际绑定地址，与 `URL()` 去掉 `http://` 后的地址一致；启动失败不覆盖上一次成功的配置。首次默认启动时，模块和 `WithConfig` 回调看到的 `Address` 仍是配置值 `127.0.0.1:0`，后续默认启动看到的是复用的绑定地址；需要实际地址的测试读 `URL()`、`Config().Address` 或 host 实例的 `Addr()`。

`Settle` 和时钟一起代替等待：测试推进时钟，再等全部后台工作处理完，不使用 `time.Sleep`。各模块后台工作的执行者提供 `Idle`，`Settle` 用它判断是否处理完。它只报告状态，不改变服务的行为。speed 的 `changelog.db` 不用 devflow 的时钟：`Log.Changed` 按真实时间的 `changelog.db.poll-interval`（缺省 1 秒）提示提交，追加时刻取数据库的时钟。依赖提交提示的断言（发信号的执行者读出新通知、订阅写出事件）用 `WaitFor` 等待，等待上限至少留出一个轮询间隔；订阅的 `maxAge` 与追加时刻比较，用例按真实时钟写时间下限，手动时钟控制不了它。

`Elapse` 按 `external.poll-interval` 和 `reconcile.interval` 中较小的间隔一步步推进，每一步之后 `Settle`。比一步短的定时，例如重试退避和立即核对前等待的 5 秒，在步尾一并到期，不逐个发生；要精确观察短定时，用 `Clock().Advance(短时长)` 再 `Settle`。一次 `Advance` 几小时相当于电脑休眠，服务会记下这段时间没有运行。

`FakeGitHub` 默认只读，应答 [external](design-external.md) 用到的读取接口和 train 所需的检查、分支保护、ruleset、workflow run、更新引用与清理接口，支持分页和条件请求。测试通过项目的 `WriteEnabled` 或 `EnableWrites` 打开写接口；写接口关闭、项目未知或请求没有建模时，它返回 501 并让测试失败，服务对 GitHub 只读因此由每个只读测试顺带检查。`external` 或 `train` 增加一种请求时，在同一次改动里补上。更新引用的保护检查按项目脚本化的保护、ruleset 和检查结果应答：分支保护存在但没有必需检查，或者分支、项目没有保护时，即使新提交上有失败或排队中的检查，`PATCH` 引用仍成功返回 200；声明了必需检查且检查失败、排队或未出现时返回带保护标记的 422；推送限制先于必需检查判断。

`SandboxRepo` 的 `origin` 写成 GitHub 的地址，由测试专用的 git 配置用 `url.file://<目录>/.insteadOf` 指到本地的裸仓库，登记项目和抓取走的代码与生产相同。读取远端地址要用 `git config --get remote.origin.url`，`git remote get-url` 返回的是改写之后的目录。提交使用固定的作者和时间，同样的步骤得到同样的提交编号。`gh` 由一个只输出固定凭据的程序代替。

`FakeSession` 不自己定时查询，也不自动行动，什么时候查询、接着做什么由测试决定。`Export` 的请求体由测试用 OTLP 的 protobuf 定义（[REF-otlp](../../references.md)）构造，指标和事件的名字与属性照 Claude Code 的说明（[REF-claude-code-monitoring](../../references.md)）；用 `Connect` 得到、没有登记名字的 `FakeSession` 发出的就是还没有登记的标识。

`NotificationList` 是 `notify.events` 的应答，含 `notifications`、`last`、`more`、`reset`、`wake` 和 `report_peers_address`；`Notifications`、`Woken` 和 `Pushed` 都带 `after`，`after` 为 0 也带上，不带 `after` 的查询和同时带 `woken`、`pushed` 的查询用 `Call` 调用 `notify.events`。会话的[已读位置](../../glossary.md)和[交出位置](../../glossary.md)从 `Harness.ReadStates` 的 `Acked`、`Offered` 读出。`Subscribe` 用 speed 的 MCP 事件客户端 `eventsclient` 经 `api` 端点打开订阅，请求头与工具调用相同；它不重连、不去重、不保存游标，这些由测试决定，从游标重新订阅就是带上 `req.Cursor` 再调用一次。订阅的打开被拒时返回的错误按 `eventsclient` 的约定取出 JSON-RPC 的错误码和 `error.data.reason`，订阅期间的 `active`、事件和 `terminated` 由返回的订阅逐个读出。

testkit 的默认等待上限在用例运行时经 `coretest.Scale` 计算，包括 `Harness` 的 `Settle`、`WaitFor`、`WaitNotify`、`WaitPeersMessage` 和经 `waitLimit` 取上限的 train 辅助方法，`FakeSession` 的默认调用超时，以及 perf 造账的默认构建超时。`-race` 下乘 3，再乘 `GATE_TIME_SCALE`（未设置或空白视为 1，非法值使测试进程启动失败）；显式 `WithTimeout` 和显式赋给 `callTimeout` 的值原样使用。性能 SLA 常量、`Measure` 和 `//go:build perf`/`!race` 的分层保持不变，其他写死的真实时间边界不在这次切换范围内。

`FakePeers` 实现 [peers](design-peers.md) 模块的 `Service` 接口，`FailSend` 给出的错误用该模块的 `ErrNotFound`、`ErrNotVisible`、`ErrInboxUnwritable`、`ErrNotRegistered`，或者一个与地址无关的普通错误：会话进程已经退出或者用了重启之前的旧地址，用 `ErrNotFound`；会话还在而没有加入专用话题，用 `ErrNotVisible`。没有登记时 `Members` 和 `Send` 返回 `ErrNotRegistered`，与该模块相同。`Topic()` 返回 `SetTopic` 设定的话题名，没有设定时是固定的 `devflow-0123456789abcdef`。`SetRegistered(true)` 表示 agent 已经登记并且已经加入专用话题；测试要构造话题换过、话题文件丢失或者 Broker 重启之后的情形，就在 `Restart` 或 `SetRegistered(true)` 之前用 `SetMembers` 给出不含旧地址的列表，服务登记成功之后列出专用话题，由此判断地址失效，替身不另外模拟话题的重新生成。`Harness` 用 `WithPeers` 把它交给装配，服务的其余代码与生产相同。它不保存消息之外的状态，也不替会话查询通知：测试读 `Sent` 判断唤醒和请重新上报的消息，再决定 `FakeSession` 什么时候查询：照唤醒消息做的用 `Woken` 带上[最近一份查询应答的 `last`](../../glossary.md) 和消息里的编号，照请重新上报做的用 `Call` 调用 `session.rename`，`to` 写现在的名字，不写 `from`，带上 `peers_address`。15 秒合并、1 分钟列出话题和 5 分钟唤醒失效都由手动时钟推进。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| 服务的各模块 | 装配后作为被测对象 | 生产代码不导入 `internal/testkit`，由检查导入关系的测试保证 |
| git 命令行 | 沙箱仓库 | 没有安装时测试失败，不跳过 |
| speed（[REF-speed](../../references.md)）的数据库插件 | 使指定的写入语句失败 | 只在测试的注册表里登记 |
| speed 的 `changelog.db` 模块 | 通知编号所在的变更日志流 `notify.notifications`，`Harness` 和单元测试的装配都取得真实的 `changelog.Log` | 不写 `changelog.Log` 的替身 |
| speed 的 MCP 事件客户端 `eventsclient` | `FakeSession.Subscribe` 打开 `notify.event` 订阅、读出帧 | 只在测试里导入 |
| 无头浏览器，用 chromedp 驱动 | Dashboard 的页面 | 只用于页面测试，含 L2 的页面测试。没有安装时测试失败，不跳过 |
| Claude Code | 评测和验收 | 真实的会话 |

为了不访问外部就能检查规则，下面几项写成只依赖输入的函数：`ledger` 从事件推导当前状态和依赖，`notify` 查接收者，`reconcile` 由账、外部情况、规则和当前时间得出异常。它们的输入是普通的数据结构，不是数据库句柄。

## UML 图

```mermaid
flowchart TB
    subgraph S["服务"]
        L3["L3 进程<br/>真实的 devflow 程序，真实时间"]
        L2["L2 接口<br/>HTTP、MCP 和网页，手动时钟"]
        L1["L1 组件<br/>SQLite、沙箱仓库、FakeGitHub，手动时钟"]
        L0["L0 规则<br/>不访问外部的函数，随机组合"]
        L3 --> L2 --> L1 --> L0
    end
    subgraph K["skill"]
        EV["评测<br/>真实的会话，设好的开局"]
        SC["脚本测试<br/>启动脚本"]
        EV --> SC
    end
    AC["验收<br/>真实的 devflow 服务（启用 train）、会话和 GitHub"]
    AC --> L3
    AC --> EV
```

箭头从上层指向它复用的下层。每条规则在能验证它的最低一层验证，上层不重复下层的组合：

| 层 | 验证什么 |
|---|---|
| L0 规则 | 当前状态、依赖是否满足、一个事件发给谁、一种情况算不算异常、说明之后还提不提出 |
| L1 组件 | 一次登记或一次观察从输入到数据库的全部结果，账、外部和 train 三个来源的变化怎样变成通知，搁置和重试，通知编号的接续和已读位置的迁移，交付时延的记录，订阅的写出回报，经 peers 唤醒的发送、合并与失效以及按[写出记录](../../glossary.md)的免发，订阅由 `pushed` 确认和判为失效，读不到外部系统，事务的边界，遥测从收到到入库、汇总和清理 |
| L2 接口 | 工具的参数、返回和错误，会话的在线和接替，查询通知的范围、上限、空列表和 `after` 的采用，订阅的打开、筛选、事件、截断和结束，守卫 `notify.state`，Dashboard，遥测的接收地址 |
| L3 进程 | 单例锁、配置、监听地址、停止与崩溃、升级和数据损坏 |
| 脚本测试 | 启动脚本给出的环境变量和命令行参数，启动和恢复时启动环境和 `--settings` 的 `env` 里同一组遥测变量及其端点、退出开关时两处都不设，以及 `OTEL_RESOURCE_ATTRIBUTES` 的追加，`--settings` 放行 peers 的 `list_agents` 和 `join_topic`，MCP 配置引用的变量脚本都已设定，服务没有运行、角色写错、新启动没有写会话名时报错；目录名和会话名有空格、大小写和下划线；恢复时把会话名或会话编号原样交给 Claude Code；角色说明只在恢复时写明接替原来的名字，加了 `--fork-session` 的不写 |
| 评测 | 会话在一种开局下做了什么，次序对不对，有没有做不该做的 |
| 验收 | 各个旅程，以及只有真实的 Claude Code、train 和 GitHub 才能说明的行为 |

## 核心算法与流程

### 走查

以“落地之后服务崩溃，通知不丢”为例，在 L1 运行。初始状态：单元 12 和单元 15 属于同一个任务，单元 12 已上车，登记的合并段末端是 `a1b2c3d`，单元 15 等单元 12 落地才能上车，两个单元的 assignee 都是 engineer-1；通知表是空的。

1. 测试用只装配到 `ledger` 为止的 `Harness` 启动服务，`SandboxRepo.Land` 使合并段进入目标分支，再推进一个观察间隔。账上多了单元 12 的落地，账的变化多了“落地”和“单元 15 的依赖满足”两条，通知表仍是空的。这就是落地已登记、通知还没处理时崩溃留下的数据库。
2. `Kill` 之后用同一个数据目录启动完整的服务。`notify` 从自己的处理位置继续，在两个事务里各保存一条通知，名单都是 engineer-1。
3. 再次 `Kill` 并启动。处理位置已经前移，通知表不变。
4. engineer-1 不带编号查询，得到两条，次序与变化的次序相同；账上单元 12 只有一条落地。

### 随机组合

随机生成条目、上下级、依赖和事件的序列，包括补登、删除、重复登记和违反次序的登记。每一步把 `ledger` 的结果与一份按定义逐条写成、不考虑效率的模型比较，并检查：

- 依赖满足和不再满足的变化，恰好对应前后两次推导结果的不同。
- `children-ended` 恰好在任务没有结束、至少有一个单元，而且单元由没有全部结束变为全部结束时追加。
- 每条变化得出的接收者与[事件与接收者的表](design-notify.md)一致，名单里没有重复的会话，也没有空缺的。
- 一批登记里有一个不合法时，数据库没有任何改变。

异常的核对同样随机生成账和外部情况，再检查：外部情况与账一致、没有超过时限时没有异常；改正一处不一致之后，对应的异常消失，其他的不变；说明过原因的不再出现，直到规定的条件发生。

每项检查配一个对照：故意去掉一条规则之后，检查必须失败。随机种子固定，失败时输出种子和这一组的内容。

### 固定的用例

下列情况要几个条件凑在一起才会发生，随机组合不容易遇到，各写一个固定的用例：

| 层 | 情况 | 检查什么 |
|---|---|---|
| L0 | 工作项 13 属于单元 12，等单元 14 落地才开工；单元 14 等单元 12 批准才开工 | 登记返回 `dependency-cycle` |
| L0 | 工作项 13 属于单元 12；单元 12 等单元 14 落地才开工，单元 14 等工作项 13 完成才开工 | 登记返回 `dependency-cycle` |
| L1 | 上车之后没有下车就登记撤回，另一个单元登记退回，两个合并段随后都落地 | 账上都有 `landed`；撤回的单元有一条次序的异常（落地），退回的单元有两条（退回、落地） |
| L1 | 单元有两个开工的工作项，各有分支；撤回单元，清理分支，没有登记工作项撤回 | 过了宽限时间和时限，都没有异常；单元重新开始之后也没有 |
| L1 | 单元 14 等工作项 13 完成才开工，工作项 13 没有登记完成，它所属的单元落地 | 下一次核对时提出依赖永远不会满足的异常，不等宽限时间，发给单元 14 的 owner；补登工作项 13 完成之后消失 |
| L1 | 目标分支的一个检查失败，另一个 workflow 停在等待部署审批 | 失败立即通知，CI 算已结束，没有很久没有结束的异常 |
| L1 | 工作分支改写历史之后重新送审，没有推送 | 没有送审之后又有新提交的异常；之后推送新的提交，提出异常 |
| L1 | 误强推使单元的提交离开目标分支，随后推回原处 | 异常提出，又自动消失 |
| L1 | 工作分支没有推送，它所在的克隆不是登记的克隆；从它构建的合并段随后落地 | 没有分支不在的异常，落地照常登记 |
| L1 | 别处向远端的工作分支推送了新提交，服务观察过几轮之后，会话用 `git push --force-with-lease` 推送自己的 | git 拒绝，别处的提交没有丢 |
| L1 | 目标分支从登记之前改写历史，旧的提交在克隆里已经清理 | `remote` 仍读得到，落地照常登记，改写出来的旧提交不逐个提出 |
| L1 | 目标分支从登记之前改写历史，旧的提交还在克隆里 | 改写出来的旧提交超过 200 个时不提出；不超过时照常提出，合成一条通知 |
| L1 | 前一个合并段没有登记上车，后一个登记了，两个随后都落地 | 前一个的提交作为不属于任何单元的提交提出异常，`UnitOf` 对它们不返回后一个单元 |
| L1 | 前一个合并段没有登记上车，后一个登记时把基点写成更早的提交，删除之后用正确的基点登记 | `UnitOf` 对前一个的提交不返回后一个单元 |
| L1 | 任务登记完成之后 5 秒之内，GitHub 的列表仍返回旧的 issue 状态 | 没有异常；5 秒之后仍开着的，立即提出 |
| L1 | 定时核对正在向 git 查询时，时钟前进 8 小时 | 这次核对和下一次核对都不提出超时 |
| L1 | 没有提交的单元批准之后关闭 issue，服务停止，用户重开 issue，服务恢复之后登记完成 | 过了宽限时间，owner 收到 `issue-reopened`，assignee 没有收到 `issue-left-open` |
| L1 | 任务关闭 issue 之后服务停止，用户重开 issue，服务恢复之后登记完成 | 立即核对提出 `issue-reopened`，没有 `issue-left-open` |
| L1 | 任务重新开始，它的单元再次结束，没有关 issue 就登记完成 | 立即核对提出 `issue-left-open`，没有 `issue-reopened` |
| L1 | 一个项目的立即观察一直不返回 | 其他项目照常核对，没有服务停过的记录 |
| L1 | 一批遥测带着 Claude Code 说明里的全部属性，包括提示词、回复、命令、工具的输出、费用、skill 名、账号、邮箱、主机名和工作目录，值都是可以辨认的字符串 | 扫描数据库里遥测各表的全部文本字段，这些值一个都没有出现；会话标识也没有出现 |
| L1 | 标识没有登记时送来一批遥测，5 分钟之后登记；另一个标识送来之后一直不登记 | 前一批归到会话名下，接收时刻是它到达的时刻；后一批的应答是全部收下，过了 10 分钟丢弃，`unregistered` 的计数相应增加 |
| L1 | 同一批遥测送来两次，其中一次跨越写者的两轮 | 原始遥测和汇总都只算一次 |
| L1 | 原始遥测横跨 100 天，保留期从缺省改成 30 天之后重启 | 启动之后立即清理，不等 4 点；30 天之前的原始遥测删除，汇总和 `LastReceived` 与删除之前相同；清理没有在一个事务里删除超过 1000 行 |
| L1 | 新标识的第一批遥测写入失败，随后同一个标识的几个请求同时到达 | 失败之后没有留下 run；之后只建一个 run，遥测都归在它下面 |
| L1 | 数据库插件使遥测的写入一直失败，同时会话连续登记 | 会话的登记全部成功；遥测按 `write-failed` 计数丢弃 |
| L1 | 单元派发时 10 个工作项，工作项上限 7；owner 说明原因，之后计划变更为 12 个，再送审改了 3500 行代码，送审上限 3000 | 派发和计划变更都登记成功；工作项的 `over-limit` 只通知一次，说明之后各次核对不再提出；送审的那一种另提出一条 |
| L1 | 单元派发时 9 个工作项，异常提出之后没有说明；计划变更为 11 个，再变更为 6 个，之后变更为 8 个 | 变为 11 时只更新说明文字、没有新的通知；变为 6 时异常消失；变为 8 时作为新的一行提出并通知 |
| L1 | 单元 A 派发时 9 个工作项，没有说明；单元 B 派发时 10 个工作项，owner 说明了原因；两个单元都落地，之后都重新开始，重新派发时仍是 9 个和 10 个 | 落地之后两条 `over-limit` 都消失；重新派发之后，A 作为新的一次提出并通知，B 不再提出 |
| L1 | 单元送审之后改动规模还是 `pending`，之前一次送审的 `over-limit` 还开着；随后规模得出 3500 行；另一个单元送审没有提交 | `pending` 期间这一种不新增也不消失；得出之后按新的数判断；没有提交的不提出 |
| L1 | 升级之前派发的单元有 9 个工作项，升级之后第一次带 `limits` 核对；之后这个单元登记计划变更，仍是 9 个 | 升级之后的第一次核对不提出；计划变更之后提出 |
| L1 | 项目有 4 个等待开工且具备开工条件的单元和 1 个在途单元，空闲满 1 小时；另外 3 个单元等同一个未开工的前置条目满 30 分钟；任务的下级单元全部已落地或完成满 1 小时，2 个单元只等它完成 | 三种复查提示分别提出一次并通知本项目所有条目的 owner；说明原因后依据不变不再提出，条件消失后清除并再次出现时重新提出；规则文件无效时冻结；#474 的积压单元不触发 `parallelism-imbalance`，但可作为 `shared-idle-prerequisite` 的等待方；已有 `overdue`、`dependency-never-met`、`over-limit` 不受影响；账和外部系统不变 |
| L1 | 短时间送来超过队列上限的遥测 | 超出的按 `queue-full` 计数丢弃，应答的 `partial_success` 写明条数；会话的登记照常 |
| L1 | Workflow 运行登记到单元，其中的 agent 派出的 agent 登记到这个单元的工作项，三者各发出请求；主会话和一个没有登记的 agent 也各发出请求 | 每次请求只落在最近一级登记上，单元的合计等于两条归属之和；主会话的记作调度开销，没有登记的记作没有归属 |
| L1 | 一个 agent 的请求写入之后才登记它的归属，随后撤销 | 登记之后这些请求从没有归属改算到归属上，撤销之后改回；重算到一半 `Kill` 再启动，合计与不中断时相同 |
| L1 | 原始遥测横跨 100 天，补登一个 100 天之前的 agent 的归属；另一个单元落地 100 天之后，撤销它的一条归属 | 还在保留期里的请求改算，已经删除的保持没有归属；撤销之后那个单元的 token 合计不变，与会话按天记下的算到归属上的 token 一致 |
| L1 | Bug 修复单元的合并段有两个提交，后一个改了前一个写的行和单元 15 写的行；另一个单元的合并段只有一个合并提交；第三个的修复只增加了行；第四个落地时登记的克隆打不开；第五个落地时登记的克隆是浅克隆；第六个的修复提交在目标分支改写之后确定已不在 | 第一个只列出单元 15 和它的行数，不含单元自己；第二个、第三个和第六个是算不出，写明原因，不推测；第四个和第五个是待算，克隆恢复、补全历史之后自动算好 |
| L1 | 一个修复提交的 `Blame` 三次超时，期间另一个单元落地；另一个修复提交超时一次，接着克隆读不到一次，再超时两次；一件落地有两个修复提交，其中一个是合并提交 | 第一个前两次是待算，累计第三次超时改为算不出，原因是超时，另一个单元的落地登记没有推迟；第二个读不到的那次不计也不清零，累计第三次超时时改为算不出；第三件整次算好，单元只由另一个提交得出，合并提交连同原因列在 `fixes[]` 里 |
| L1 | 一件落地有 8 个修复提交，每次 `Blame` 都接近 30 秒，一轮的 2 分钟只够 4 个；其中一个提交一直读不到 | 落地的写事务里已有 8 个未尝试的修复提交；每轮先处理未尝试的，再按上一次尝试的时刻处理待算的，每个提交都轮得到；全部有结果之前整件一直是待算 |
| L1 | 一个单元两次落地都是手工合并之后由会话登记的 `landed`，都在服务第一次追溯之前；之后更正较早那次的基点；再删除较晚的那次；另有一个服务登记的落地，删除引起它的 `boarded` | 两次落地登记时各建好一份追溯，`current` 在后一份；更正之后较早那份在三张表里的旧行删去，按新的修复提交重建为未尝试，重新追溯，当前的一份不变；删除之后较晚的一份一起删去，较早的一份成为当前的，结果不变；删除 `boarded` 之后，服务登记的那次落地的修复提交和追溯不变 |
| L1 | 升级之前建立的 Bug 修复单元在升级之后落地；类型是 Task 的单元落地；GitHub 和 git 都读不到时建立 Bug 修复单元并登记引入于 | 前两个没有追溯，也没有缺陷来源的异常；第三个登记成功，GitHub 恢复之后照常核对 |
| L1 | 一个 Bug 修复单元没有登记引入于就撤回；另一个登记未查明、送审之后撤回；第三个落地之后引入于与追溯冲突，重新开始之后撤回 | 前两个都不提出没有登记引入于和送审时仍未查明的异常，撤回之前已经提出的，下一次核对消失；第三个的冲突照常提出 |
| L1 | 服务登记的落地引用的 `boarded` 合并段的提交还没有算出时，删除这次 `boarded`；另一件落地用 `dbtest` 直接造出合并段已经算出、追溯行只有 `origin_traces` 而没有修复提交的状态，再删除它的 `boarded`。正常流程里两者在同一个写事务里写入，这一例检查数据不一致时的处理 | 前一件落地的追溯记为算不出，原因写明上车已删除；后一件在删除之前写入修复提交，之后照常追溯 |
| L1 | 落地时合并段的提交还没有算出，之后算出，再之后追溯 | `ledger.show` 和统计的 `detail` 先是“fix commits not known yet”，再是“not traced yet”，两处取值相同 |
| L1 | 引入于写另一个项目的单元，改为未查明再改回；写任务、工作项、单元自己，未查明不写原因，两者都写 | 前几次登记成功，`item-updated` 记下每次修改前后的整份引入于，`ledger.show` 的 `history[]` 与之一致；后几次都被拒绝，账不变 |
| L1 | 统计期间落地 6 个 Bug 修复单元，覆盖五种结论和一条说明过原因的冲突；统计时断开 `FakeGitHub` 和 `SandboxRepo` | 结论和是否说明过原因与 reconcile 的异常一致；统计期间没有访问 GitHub 和 git |
| L1 | 期间里一个 Bug 修复单元落地两次；另一个落地之后重新开始，现在没有结束；第三个落地之后撤回；第四个在期间之后又落地一次 | 四个都列出；第一个按第二次落地和它的追溯；第四个按期间里那次落地，冲突的说明按没有说明 |
| L1 | 一个单元期间里先登记一次落地，之后又用 `before` 补登一次更早的落地 | 缺陷来源列出的是 `position` 较大的那次，也就是先登记的那次，以及它的追溯 |
| L1 | 单元 75 的冲突说明过原因之后，引入于从单元 18 改为单元 19，追溯仍是单元 12，在下一次核对之前运行统计 | 结论是冲突，写没有说明；下一次核对之后，原来的异常消失，新的冲突随即提出 |
| L1 | 单元先登记派发，再登记开工并写明开工发生在派发登记之前；`StatusAt` 取两件事之后的时刻 | 按 `{显示时刻, 编号}` 推导，与 `EventsBetween` 的次序一致，状态是派发；账按次序推导的当前状态仍是进行中 |
| L1 | 等待记录和待定事项各有三条：在时间段之前结束的，跨过时间段开头的，在时间段里开始、现在还开着的；另有一条等待记录在时间段之后才登记，写明开始和结束都发生在时间段里 | `Waits` 和 `Pendings` 按时间段只返回每种的后两条，开着的区间算到现在；那条补登的等待记录按显示时刻也返回 |
| L1 | 目标分支被外部改动，车上两个合并段随之作废；其中一个找得到上车登记的单元，另一个只有提交它的会话 | 两条 `segment-voided` 和一条 `target-changed-externally` 都产生；找得到单元的那条 `segment-voided` 发给单元的 owner、assignee 和提交会话，另一条只发给提交会话；`target-changed-externally` 发给本项目条目的 owner 和未结束单元的 assignee |
| L1 | 目标分支 CI 失败，在服务两次读取之间重跑通过 | 先后产生 `target-ci-failed` 和 `target-ci-recovered`，当前状态的投影只看到通过 |
| L1 | 服务停止期间目标分支 CI 失败，重跑之后通过，再启动服务 | 启动之后先产生 `target-ci-failed`，再产生 `target-ci-recovered` |
| L1 | 一个 issue 上两条评论的外部变化在条目登记之前处理；第三条评论写于登记之前，它的外部变化在登记那条账的变化之后才处理 | 处理登记那条账的变化时产生一条 `issue-comments-before`，写明条数 2 和第二条的时间，发给 `issue-comment` 的接收者；第三条照常产生 `issue-comment`，不计入汇总 |
| L1 | 登记条目的那条账的变化从第一次失败起超过 10 分钟仍失败而搁置（手动时钟推进），期间处理器处理了这个 issue 上的一条新评论；另一条评论的外部变化也搁置；手动时钟推进 1 小时，两者重试成功 | 搁置期间那条新评论没有通知，登记重试成功之后计入 `issue-comments-before`；搁置的那条评论不计入汇总，重试成功之后单独产生 `issue-comment`；两条重试产生的通知都带 `delayed: true`；每条评论只计入汇总或单独通知中的一种 |
| L1 | issue 上的评论已经逐条通知或计入汇总之后，把 issue 从条目上去掉再写回；另一个 issue 换到另一个条目 | 都不再产生 `issue-comments-before`，每个 issue 记下的位置不后退；之后的新评论照常逐条产生 `issue-comment` |
| L1 | #41 上评论 C0 的外部变化在没有条目带着 #41 时处理；评论 C1 的外部变化处理时一直失败而搁置；评论 C2 的外部变化在 C1 之后、仍没有条目带着 #41 时处理；之后登记带着 #41 的单元 12，再把 #41 从单元 12 上去掉；去掉故障，手动时钟推进 1 小时，C1 重试成功；再把 #41 写回单元 12 | 登记单元 12 时产生一条 `issue-comments-before`，条数 2，计入 C0 和 C2，不计入搁置的 C1；#41 的位置只推进到 C1 之前，不越过它；C1 重试成功时 #41 不在条目上，不产生 `issue-comment`；写回时产生一条 `issue-comments-before`，条数 2，计入 C1 和 C2，C2 第二次计入是接受的重复，C0 不再计入；C0、C1、C2 每条都至少计入汇总或单独通知中的一种 |
| L1 | 服务停止 10 天，期间 issue 上有两条新评论，目标分支 CI 失败之后重跑通过，读完要分几轮；另一个项目保存的位置无法解析 | 启动之后从保存的位置继续读，不重新定基线：评论各产生 `issue-comment`，先后产生 `target-ci-failed` 和 `target-ci-recovered`；一轮读完时位置前进到这一轮开始的时刻减去重叠；位置无法解析的项目从当前时刻重新定基线，写一条警告，不回放 |
| L1 | 目标分支上 run R 在 T0 创建之后一直在进行，T0 之后有 1500 个已经结束的 run，其中有失败也有重跑通过的，每轮的读取上限照常 | 列到 R 时它进 `external_ci_tracked`，位置越过 R，不停在 T0；时间段收小到 1000 个以内，记进 `ci.window`；几轮之后 T0 之后的每个 run 都处理过，各自产生应有的变化，没有重复；R 结束之后按编号再读它的那一轮处理它的结果，R 移出跟踪表 |
| L1 | 项目在 B 登记；目标分支上 R1 创建于 B 之前一天、B 时还在进行、不在最近 100 个 run 里，B 之后结束；另有 B 之前已经结束的 run | 登记的事务写下 `ci.baseline` 为 B、`ci.since` 为 B 之前 35 天、`ci.recheck` 为 `pending`；第一轮按快照判断一次当前状态并删去 `ci.recheck`；按创建时间列到 R1 时它进 `external_ci_tracked`，结束之后的那一轮按目标分支 CI 的规则产生变化；B 之前已经结束的 run 记进 `external_ci_attempts`，不产生变化 |
| L1 | 项目在 B 登记，B 之前 35 天里目标分支上创建了 2500 个 run，创建时间各不相同；R1、R2 创建于 B 之前一天，在目标分支最新的提交上，之后目标分支上没有新的 run，B 时都在进行，每轮的读取上限照常，列到它们要四轮；R2 在第二轮和第四轮之间以失败结束，R1 在第四轮之后结束；第三轮读取失败 | 不发出带 `status` 或 `head_sha` 条件的请求；第一轮按快照判断的是早于 R1、R2 所在一轮的那一轮，之后 `ci.recheck` 已删去；第三轮什么都不写，第四轮从第二轮写下的位置接着列；列到时 R2 已经结束，它所在的一轮不早于上一次判断过的那一轮，产生 `target-ci-failed`；R1 进 `external_ci_tracked`，结束之后产生应有的变化；B 之前结束的 run 不产生变化，没有重复 |
| L1 | 列举分几轮，时间段的终点 E 落在提交 c 的两个 run 之间：r1 创建于 E 之前、已经以失败结束，r2 创建于 E 之后几秒、之后成功；两者都不在最近 100 个 run 里，也不在跟踪表里 | 第 k 轮写入 r1 的尝试之后，r1 在 `external_ci_attempts` 里的行一直留着；第 k+1 轮处理 r2 时 c 这一轮仍按 r1 失败得出，不产生 `target-ci-recovered` |
| L1 | 项目在 B 登记；R3 创建于 B 之前 36 天，B 时还在进行，B 之后结束，结束的那一轮它仍在最近 100 个 run 里；R4 同样创建于 B 之前 36 天、B 之后结束，结束时已经不在最近 100 个 run 里 | 按创建时间的列举从 B 之前 35 天开始，列不到 R3 和 R4；R3 由最近 100 个 run 读到，B 之后结束的尝试是结果，产生应有的变化；R4 读不到，不产生变化，这是接受的限制 |
| L1 | 位置之后的时间段收小到一秒：一种情况这一秒里创建了 250 个 run，另一种情况创建了 1200 个 | 250 个的按页码读 3 页，这一轮剩下的列表请求不够时下一轮从这一秒先读，不再收小，250 个都处理过；1200 个的读完 GitHub 返回的 10 页就使用这 1000 个，位置越过这一秒，`ci.window` 清掉，以后的轮次不再读这一秒 |
| L1 | 位置之后创建的第一个 run 重跑过 30 次，每次都失败，读完它需要的请求多于每轮的 20 个 | 这一轮把它的全部尝试和 job 读完，超出上限，各次尝试按结果处理；下一轮从它后面的 run 继续，不重复读它 |
| L1 | 最近 100 个 run 里一个已经处理过的 run 重跑，新的尝试还在进行；之后以失败结束 | 还在进行时这个 run 记进 `external_ci_tracked`，不产生变化；结束之后第 3 步处理新的尝试，产生 `target-ci-failed` |
| L1 | 从升级之前的库启动：一条评论已经通知过，`comments.since` 和 `comments.processed` 有值；目标分支 c12 这一轮正在进行，`e2e` 第 1 次已失败并通知过，`ci_failing` 是 c12。启动之后编辑那条旧评论，`test` 成功，`e2e` 重跑第 2 次通过 | 旧评论不产生 `issue-comment`，`IssueComments` 数得到它，`comments.processed` 已删去；迁移把 c12 连同升级之前的 `announced` 记进 `external_ci_carried`，c12 这一轮最小编号的 run 记进 `external_ci_tracked`；第一轮按提交列出 c12 的全部 run，`listing` 写为 `done`；不追加第二条 `target-ci-failed`，第 2 次通过时追加一条 `target-ci-recovered`，同一提交的同一个 attempt 不追加第二条 `target-ci-finished` |
| L1 | 从升级之前的库启动：升级之前在 Tch 把目标分支改成 `release`，之后 `release` 上只读到过还没有结束的轮，`ci.judged` 是 `-`；Tch 与升级之间结束、已经不在最近 100 个 run 里的 run X，所在的轮不在 `external_target_ci` 里；升级时还有一轮在进行 | 迁移不写 `ci.baseline`；启动时以启动的时刻定基线；X 记进 `external_ci_attempts`，不产生变化；还在进行的那一轮进 `external_ci_carried`，结束之后照常产生变化 |
| L1 | 从升级之前的库启动：一个项目 `github` 来源那一行的 `read_at` 为空、没有 `ci.judged`，登记之后、升级之前目标分支上有 run 结束；另一个项目没有 `github` 来源那一行 | 迁移之后两个项目都没有 `ci.baseline`；启动之后两者的 `ci.baseline` 都是启动的时刻，不是项目登记的时刻，`ci.since` 是它之前 35 天，后一个项目新建了 `github` 来源那一行；升级之前结束的 run 不产生变化 |
| L1 | 从升级之前的库启动：`external_target_ci` 里 c20 这一轮还在进行，c21 这一轮比它新、已经结束，`ci.judged` 是 c21；c20 在升级停机期间以失败结束 | c20 在 `external_ci_carried` 里，最小编号的 run 在 `external_ci_tracked` 里；第一轮按提交（`head_sha`）列出 c20 的全部 run 之后一起处理，追加 `target-ci-finished`，`external_ci_carried` 里 c20 的行在同一个事务里删去；c20 早于 c21，不追加 `target-ci-failed` |
| L1 | 从升级之前的库启动：c50 这一轮还在进行，有两个 run，最小编号的 R1 在升级停机期间成功结束，R2 在 R1 之后以失败结束，R2 不在最近 100 个 run 里，创建时间早于定基线写下的位置；第一轮按提交列举的请求失败一次 | 第 4 步列不到 R2；列举失败的那一轮 `listing` 仍为空，这一行记下失败的时刻，`list_failures` 是 1，R1 留在 `external_ci_tracked` 里，不追加 `target-ci-finished` 和 `target-ci-recovered`，这一轮其余的 CI 照常写入；下一轮按 `head_sha`、`branch`、`event=push` 列出 c50 的全部 run，得到 R1 和 R2，一起处理，只追加一条结论为失败的 `target-ci-finished`，失败和恢复按目标分支的 CI 第 2 条判断，`external_ci_carried` 里 c50 的行删去 |
| L1 | 从升级之前的库启动：c30 这一轮 `attempt` 是 3、`announced` 是 2、`finished_at` 为空，第 1 次尝试失败和第 2 次通过都已经通知过，`ci_failing` 为空，`ci.judged` 是 c30；启动之后第 3 次尝试以失败结束 | c30 的第 1、2 次尝试记进 `external_ci_attempts`，不产生变化；第 3 次尝试追加一条 `attempt` 为 3 的 `target-ci-finished` 和一条 `target-ci-failed`；没有第 1 次的 `target-ci-failed`，也没有第 2 次的 `target-ci-recovered` |
| L1 | 从升级之前的库启动：c60 这一轮还在进行，按提交列举时应答的总数是 1200 | `listing` 写为 `truncated`，日志有一条警告，迁移记进 `external_ci_tracked` 的 run 移出；c60 的 run 以后不论由哪一步读到，尝试都只记为已处理，不产生变化；`external_ci_carried` 里 c60 的行留着 |
| L1 | 从升级之前的库启动：c80 这一轮还在进行，有 400 个 run，都在升级停机期间结束，每个重跑过 2 次，按提交列出是 4 页；位置之后的时间段里另有待取用的 run；每轮的读取上限照常 | 第一轮第 2 步之后读完 c80 的 4 页，不受 60 秒和第 4 步每轮 10 个列表请求的限制，`listing` 写为 `done`，400 个 run 都记进 `external_ci_tracked`，上一次再读的时刻为空；它们和时间段里的 run 按创建时间从早到晚一起取用，每一轮为取用发的请求不超过 20 个加上读完最后取用的那个 run 的请求，读不完的下一轮继续；一轮用的时间不超过 60 秒加读完一个 run 的时间，按提交列举的那一轮再加读完 4 页的时间；c80 读完之前不产生它的变化，第 2、4 步读到的 c80 的 run 跳过，第 3 步不读它们；读完的那一轮按结束时间一起处理 c80 的结果，产生应有的变化，没有重复，`external_ci_carried` 里 c80 的行删去 |
| L1 | 从升级之前的库启动：c90 和 c91 两轮都还在进行，c90 的 `created_at` 较早；c90 的按提交列举每一次都返回 5xx | 第一轮列举 c90 失败，c90 记下失败的时刻，`list_failures` 是 1，`listing` 仍为空，这一轮其余的读取照常写入；第二轮取没有失败过的 c91，列全并读完，c91 的结果照常产生变化；之后各轮重试 c90，连续第 3 次失败时日志有一条写明 c90 的提交和错误的警告，之后的失败不另写警告；c90 的 run 一直不产生变化 |
| L1 | 从升级之前的库启动：c55 这一轮还在进行，迁移记进 `external_ci_tracked` 的最小编号的 run R1 在升级停机期间被删除，同一轮的 R2 已经以失败结束 | 第一轮按提交列出 c55 的 run 只有 R2，`listing` 写为 `done`，R1 移出 `external_ci_tracked`；读完 R2 之后这一轮读完，按 R2 处理，只追加一条结论为失败的 `target-ci-finished`，失败和恢复按目标分支的 CI 第 2 条判断，`external_ci_carried` 里 c55 的行删去 |
| L1 | 目标分支上 run R 的第 1 次尝试以失败结束，处理过，追加过 `target-ci-failed`；手动时钟推进 100 天，超过 `notify.retention`，期间没有新的 run，R 仍在最近 100 个 run 里；之后 R 重跑，第 2 次尝试通过 | 推进之后 `external_ci_attempts` 里 R 第 1 次尝试的行仍在，各轮再读到 R 都不产生变化；重跑之后只处理第 2 次尝试，追加 `target-ci-finished` 和 `target-ci-recovered`，没有第二条 `target-ci-failed` |
| L1 | 从升级之前的库启动：c70 这一轮 `announced` 是 1，第 2 次尝试以失败结束；之后 c70 出了最近 100 个 run，`external_target_ci` 里它的行删去，再按目标分支的 CI 第 4 条补写这一轮的行；第 2 次尝试的结果再次读到 | 追加 `attempt` 为 2 的 `target-ci-finished` 的事务同时把 `external_ci_carried` 和 `external_target_ci` 里 c70 的 `announced` 改为 2；补写的行的 `announced` 是 2，取自 `external_ci_carried`；`attempt` 为 2 的 `target-ci-finished` 只有一条 |
| L1 | 第 3 步和第 4 步用完一轮的 60 秒，第 5 步有待取用的 run；另一种情况第 4 步在 60 秒内一个列表请求都没有发出 | 前一种第 5 步照样完整取用第一个 run，位置前进到它的创建时间，之后不再开始取用别的 run；后一种 `ci.since` 和 `ci.window` 都不变 |
| L1 | 从升级之前的库启动：c40 这一轮在升级之前的版本最后一次读 CI 之后才开始，停机期间失败又重跑通过；c41 比 c40 新，停机期间开始并失败，启动时仍是失败 | c40 不产生 `target-ci-failed`、`target-ci-recovered` 和 `target-ci-finished`，这是接受的限制；基线之后那一次按快照的判断为 c41 追加 `target-ci-failed`，c41 不追加 `target-ci-finished` |
| L1 | 目标分支声明了必需检查；单元 12 的 owner 是 architect-a、assignee 是 engineer-1，合并段由 engineer-2 提交，engineer-3 只是本项目已经结束的单元的 assignee。单元 12 的合并段检查通过之后落地被保护规则拒绝，之后几次 tick 原因相同、GitHub 的消息各不相同，其间一次落地因限流失败，再修好保护 | 只有一条 `segment_blocked`，带合并段编号、`blocked_by=branch_protected` 和 GitHub 的消息，经 `observe.changes` 读得到，快照的 `blocked_by` 相同；architect-a、engineer-1 和 engineer-2 各收到一条 `segment-blocked`，engineer-3 没有收到，之后没有新的通知；修好保护之后照常落地 |
| L1 | 项目里 architect-a 是未结束条目的 owner，architect-b 只是一个已经结束的条目的 owner，engineer-1 是一个未结束单元的 assignee，engineer-3 只是已经结束的单元的 assignee。`train.train-capacity` 为 2，目标分支上有 2 个未结束的合并段，第三个提交因队列已满被拒绝；其中一个落地，之后另一个落地；另一个目标分支上有 3 个未结束的合并段，容量改为 2 之后重启，其中两个落地；第三个目标分支满员时分支被删除，合并段全部作废；第四个目标分支容量为 2、有 2 个未结束的合并段，第三个提交被拒绝之后不改容量重启一次，再把容量改为 3 重启，之后再提交第三个；第五个目标分支容量为 2、有 2 个未结束的合并段，engineer-1 的提交因队列已满被拒绝之后，用 `train.cancel` 取消自己提交的另一个合并段 | 第一次落地之后有一条 `target_capacity_available`，写明 `open` 为 1、`capacity` 为 2；architect-a、architect-b 和 engineer-1 各收到一条 `target-capacity-available`，engineer-3 没有收到；第二次落地没有事件也没有通知；改小容量的目标分支在降到 1 时产生一条；分支被删除的目标分支没有这一事件；第四个目标分支容量不变的重启没有事件，`train_targets.at_capacity` 仍为满员，改为 3 的重启在启动的判断里产生一条，写明 `open` 为 2、`capacity` 为 3，没有引起事件的会话，再提交的第三个合并段被接收；第五个目标分支在取消之后产生一条，引起事件的会话是 engineer-1，engineer-1 自己也收到 `target-capacity-available` |
| L1 | 用 `dbtest` 造出升级之前的库：`train.train-capacity` 为 2，target A 有两个未落地合并段，engineer-1 是本项目一个未结束单元的 assignee，它的第三个提交被拒绝；同项目 target B 有一个，target C 没有；升级时容量改为 3，升级之后第一次启动；再以相同的容量重启 | 迁移之后 A 和 B 的 `train_targets.at_capacity` 为满员，C 为不满；第一次启动时 A 产生一条 `open` 为 2、`capacity` 为 3 的 `target_capacity_available`，B 产生一条 `open` 为 1、`capacity` 为 3 的，C 不产生；再提交到 A 的第三个合并段被接收；相同容量的重启不产生；升级之前因容量被拒绝的 engineer-1 收到 A 的 `target-capacity-available` 通知，这条事件没有被 notify 跳过 |
| L1 | 单元 12 和单元 15 的 owner 都是 architect-a，assignee 分别是 engineer-1 和 engineer-2，两者以同一个分支和末端登记了上车，engineer-1 提交的合并段 31 检查失败；单元 14 的 owner 是 architect-a、assignee 是 engineer-2，engineer-3 提交的合并段 32 检查失败；engineer-3 提交的合并段 33 没有单元登记上车，单元 16 以它的分支和末端登记过上车，之后删去这条 `boarded`，合并段 33 检查失败；没有会话的 HTTP 调用提交的合并段 34 没有单元，检查失败；单元 17 的 owner 是 architect-a、assignee 是 engineer-1，engineer-1 用 `train.cancel` 取消它提交的合并段 35 | 合并段 31 的 `segment-failed` 发给 architect-a、engineer-1 和 engineer-2，各一次，条目为空，正文逐个写明单元 12 和单元 15；合并段 32 的发给 architect-a、engineer-2 和 engineer-3，条目是单元 14；合并段 33 的只发给 engineer-3；合并段 34 不产生通知，也不占用编号；合并段 35 的 `segment-voided` 只发给 architect-a，没有引起它的 engineer-1 |
| L1 | 项目里 architect-a 是两个条目的 owner，architect-b 是一个已经结束的条目的 owner；engineer-1 是一个未结束单元的 assignee，engineer-3 只是已经结束的单元的 assignee。目标分支损坏，之后修好；engineer-1 用 `train.pause` 暂停目标分支，architect-a 用 `train.resume` 恢复；没有会话的 HTTP 调用再暂停一次；之后目标分支在 GitHub 上被删除 | `target-breakage-opened` 和 `target-breakage-closed` 各发给 architect-a、architect-b 和 engineer-1，名单里 architect-a 只出现一次，没有 engineer-3；engineer-1 引起的 `target-paused` 发给 architect-a 和 architect-b，没有 engineer-1；architect-a 引起的 `target-resumed` 发给 architect-b 和 engineer-1，没有 architect-a；HTTP 调用引起的 `target-paused` 发给三者；`target-missing` 发给三者，没有 engineer-3 |
| L1 | 单元 12 属于任务 9，owner 是 architect-a、assignee 是 engineer-1，任务 9 另有别的未结束单元。engineer-1 提交合并段 31 并登记上车；合并段 31 被接收，检查开始之后失败；engineer-1 用 `train.segment` 查询合并段 31，再用 `train.retry` 重试；重跑的检查通过，合并段 31 落地，服务在账上登记单元 12 落地 | train 期间有 `segment_accepted`、`run_started`、`run_finished`、`segment_failed`、`segment_retry_requested`、`segment_passed` 和 `segment_landed`，只有 `segment_failed` 产生 train 通知：一条 `segment-failed`，发给 architect-a 和 engineer-1，`train` 字段的 `target` 是 `main`、`event_id` 是这条 `segment_failed` 的事件编号、`segment_id` 是 31，正文写明合并段 31 和目标分支，不含失败的日志、测试名和其他失败证据；`train.segment` 的应答 `failed` 为真，`failure` 是失败证据。其余 train 事件都不产生通知，处理它们只前移 `train` 的处理位置，通知的最大编号不变，不占用编号；落地只由账上的 `unit-landed` 发给 engineer-1。engineer-1 收到的通知只有这两条，architect-a 只有 `segment-failed` |
| L1 | 目标分支声明了必需检查 `e2e`；单元 12 属于任务 9，owner 是 architect-a、assignee 是 engineer-1。engineer-1 提交并登记上车的合并段 31 的 `e2e` 失败，经 `train.accept` 放行之后落地被保护规则拒绝，engineer-1 收到 `segment-blocked` 之后告诉 architect-a；会话之间的消息不经过服务，测试按 architect-a 取消后用同一批准重建的答复驱动 engineer-1。测试先对仍是 `passed` 的合并段 31 调用一次 `train.retry`；engineer-1 再用 `train.cancel` 取消合并段 31，登记 `unboarded`，从最新的 `next_base` 以同一批准重建合并段 36，提交并登记 `boarded`；合并段 36 的 `e2e` 这一次通过。另一次运行里，合并段 36 通过之后、落地之前，目标分支的保护规则多了一项合并段 36 上没有的必需检查 | 合并段 31 的 `segment-blocked` 发给 architect-a 和 engineer-1；对合并段 31 的 `train.retry` 返回 `invalid-state`，合并段 31 仍是 `passed`，`blocked_by` 仍是 `branch_protected`，没有 `segment_retry_requested`；`train.cancel` 成功，合并段 31 作废，它的 `segment-voided` 只发给 architect-a；账上单元 12 在原来的 `boarded` 之后依次有 `unboarded`、`boarded`，没有新的 `submitted` 或 `approved`，新的 `boarded` 写的是合并段 36 的分支和末端；FakeGitHub 收到为合并段 36 的末端创建的检查请求，合并段 36 经 `checking` 到 `passed`，不沿用合并段 31 的检查结果和 `accepted_failure`；合并段 36 照常落地，没有新的 `segment_blocked`。另一次运行里合并段 36 的落地被拒绝，产生一条带合并段 36 编号的 `segment_blocked`，architect-a 和 engineer-1 各收到一条写明合并段 36 的 `segment-blocked` |
| L1 | 一条账的变化处理时一直 panic，手动时钟推进到第一次失败之后 10 分钟以上，之后又有两条变化；另一条变化失败 5 分钟之后恢复 | 10 分钟之内处理器不越过失败的那一条；超过之后它进入搁置表，处理位置前进，后两条照常通知，没有 `delayed`；项目提出 `notification-shelved`；去掉故障、手动时钟推进 1 小时重试成功之后，补出的通知编号大于后两条，带 `delayed: true`，异常消失；接收会话在重试之前已经取到后两条，之后带上其中较大的编号查询，返回补出的通知；5 分钟之后恢复的那一条没有搁置，通知没有 `delayed` |
| L1 | 一条外部变化搁置之后一直失败，手动时钟推进超过 7 天 | 那一条移出搁置表，写一条错误日志，没有通知；项目的 `notification-shelved` 消失 |
| L1 | engineer-1 提交的合并段 31 找不到单元，它的 `segment_failed` 处理时一直失败而搁置；去掉故障，以 `train.enabled: false` 重启，手动时钟推进 1 小时；再以 `train.enabled: true` 重启。另一条 train 事件搁置之后以 `train.enabled: false` 重启，手动时钟推进到它首次失败之后 7 天以上 | 关闭期间启动时和每小时的那一轮都不重试前一条，失败次数和最近一次的错误不变，它留在 `notify_shelved` 里，`Shelved` 照常返回，项目的 `notification-shelved` 仍在，没有会话收到通知；重新启用之后的启动重试成功，engineer-1 收到 `segment-failed`，带 `delayed: true`，异常消失。后一条到期时移出搁置表，写一条错误日志，没有通知 |
| L1 | 15 秒内连续产生三条发给会话的通知，其间会话不查询；之后会话只做不带 `woken` 的查询，5 分钟过去；再产生一条通知，会话先带不相符的编号调用 `Woken`，再带这条唤醒消息里的编号调用 | 第一条立即发一条唤醒，后两条合并，15 秒到期时再发一条，写三条中最大的编号；不带 `woken` 的查询不算确认，5 分钟之后应答的 `wake` 为假，再有通知仍发唤醒；不相符的 `woken` 忽略，`wake` 仍为假；带上相符的编号之后 `wake` 恢复为真 |
| L1 | 发给会话甲、乙、丙的 7 号产生时各发出一条写 7 的唤醒，15 秒之内又产生发给三者的 8 号和 9 号，合并的唤醒等到期；到期之前乙带 `after=7` 查询一次，丙的地址判为失效，甲不查询。另一次运行里，会话丁收到写 10 的唤醒之后不查询，15 秒之内 `SetRegistered(false)` 再 `SetRegistered(true)`，登记成功时补发的信号合并等到期；会话戊收到写 11 的唤醒之后不查询，手动时钟推进 30 秒之后 `SetRegistered(false)` 再 `SetRegistered(true)`，登记成功时补发的信号不再合并 | 到期时甲收到一条写 9 的唤醒；乙在 8 号和 9 号保存之后已经查询过，丙的地址失效，都不发；丁没有编号比上一条唤醒 10 更大的通知，也不发；戊的补发在发送之前同样判断，没有编号比 11 更大的通知，不发，`Sent` 里戊只有写 11 的一条 |
| L1 | 先后给 engineer-2 发出写 5 和 6 的两条唤醒，engineer-2 只用 `Woken` 带 `woken=6` 查询；另先后给 engineer-3 发出写 7 和 8 的两条唤醒，engineer-3 只用 `Woken` 带 `woken=7` 查询，在写 8 的唤醒发出之后 5 分钟之内；手动时钟推进到后一条唤醒发出之后 5 分钟以上。另给 engineer-4 发出写 9 的唤醒，它不查询，5 分钟之后判为唤醒失效，又过 1 分钟才用 `Woken` 带 `woken=9` 查询 | engineer-2 和 engineer-3 都不判唤醒失效，`wake` 仍为真，`ReadStates` 的唤醒状态是 `peers`：带回较早的 7 同样使状态恢复，此前各条唤醒不再计时；engineer-4 带回的 9 已经发出 5 分钟以上，不算确认，`wake` 仍为假，唤醒状态仍是 `ineffective` |
| L1 | engineer-1 上报了有效的 peers 地址，`FakePeers` 已登记，最近一份查询应答的 `last` 是 4。5 号产生时服务发出写 5 的唤醒，engineer-1 没有理会；15 秒之内产生 6 号，合并的唤醒在 15 秒到期时发出，写 6；engineer-1 调用 `Woken`，带 `after=4` 和 `woken=6`，处理完再带 `after=6` 调用 `Notifications` | 唤醒之后的查询带 `after=4` 和 `woken=6`，应答按编号返回 5 号和 6 号，`last` 是 6，`wake` 为真；之后 `ReadStates` 里 engineer-1 的 `LastQueriedAt` 是这次查询的时刻；带 `after=6` 的查询返回空列表 |
| L1 | engineer-1 上报了有效的 peers 地址，地址在专用话题里，`FakePeers` 已登记，发给它的通知有 150 条，正文都很短；它用 `Notifications(0)` 查询一次；用同一个数据目录 `Restart`，之后 `SetRegistered(true)`；engineer-1 带第一次应答的 `last` 查询，取完；再用 `Notifications(0)` 查询一次 | 第一次的应答带 `more`，`ReadStates` 里的 `LastQueriedAt` 是返回的最后一条通知的 `created_at`，不是查询的时刻；重启登记成功之后 engineer-1 收到一条写 150 的唤醒，没有返回的通知仍算查询之后新增的；取完之后 `LastQueriedAt` 是那次查询的时刻；最后一次的应答带 `more`，算出的值早于已保存的值，`LastQueriedAt` 不变 |
| L1 | `FakePeers.FailSend` 让发给 engineer-1 的唤醒返回一个与地址无关的普通错误；另一次让发给 engineer-2 的唤醒返回 `ErrNotRegistered`；再一次让发给 engineer-4 的唤醒返回 `ErrInboxUnwritable`；engineer-3 的 peers 唤醒没有判为失效；之后 `FailSend` 恢复，engineer-4 有一条新通知；再 `SetRegistered(false)` 再 `SetRegistered(true)`，engineer-1 和 engineer-2 各有新通知；三个会话各用唤醒消息里的编号调用 `Woken` | 发送出错之后 engineer-1、engineer-2 和 engineer-4 的下一次查询都是 `wake: false`、不带 `report_peers_address`，`ReadStates` 的唤醒状态是 `ineffective`，没有发请重新上报的消息；engineer-4 的地址不判失效，它的新通知照常向同一个地址发出唤醒；`SetRegistered(false)` 期间不发唤醒，engineer-3 的唤醒状态是 `ineffective`，登记恢复之后不经 `woken` 就回到 `peers`；登记恢复引起的补发和新通知带来的唤醒送到之后，带上相符的编号查询，三个会话的 `wake` 恢复为真，唤醒状态回到 `peers` |
| L1 | 会话甲、乙、丙、丁都上报了地址，`FakePeers` 已登记；乙和丁的地址在列出的专用话题里出现过，丙刚上报，还没有出现在话题里。之后 `SetMembers` 去掉乙的地址，加上一个不对应任何会话的地址；向甲的地址发送返回 `ErrNotFound`，这次出错触发列出话题。之后甲调用 `session.rename`，`to` 写现在的名字，带上新地址，新地址在话题里；`SetMembers` 重新加上乙的地址，手动时钟推进 1 分钟之后产生发给丁的通知；乙随后查询；同名会话已经被接替的旧标识也调用 `session.rename` | 甲的地址判为失效；甲的发送出错触发的那一次列出里乙的地址不在，乙此前出现过，同样判为失效；甲和乙的下一次查询带 `report_peers_address: true`，`wake` 不因 peers 为真；丙没有出现过，不判失效，不带 `report_peers_address`，唤醒状态仍是 `peers`；没有对应会话的地址只收到一次请重新上报的消息；1 分钟之内只列出一次话题；甲重新上报之后的下一次查询不带 `report_peers_address`，不需要再列话题；发给丁的唤醒发送之前列出一次话题，乙的地址在列表里，失效状态由这一次列出清除，乙随后的查询不再列话题，不带 `report_peers_address`，`wake` 为真；旧标识得到 `taken-over`，保存的地址不变 |
| L1 | engineer-1 和 engineer-2 刚上报地址，还没有加入专用话题，`FakePeers` 已登记，`FailSend` 让发给两者的唤醒返回 `ErrNotVisible`；之后 engineer-1 加入，`SetMembers` 加上它的地址，engineer-2 没有加入；手动时钟推进 1 分钟，engineer-1 查询，接着 engineer-2 查询；engineer-2 照应答调用 `session.rename`，`to` 写现在的名字，不写 `from`，带上同一个地址，按应答的 `peers_topic` 加入，`SetMembers` 加上它的地址，手动时钟再推进 1 分钟之后查询 | 两者的地址判为失效，不重试，唤醒状态是 `none`，没有请重新上报的消息；engineer-1 的查询当场列出一次话题，地址在列表里，失效状态清除，这次应答不带 `report_peers_address`，`wake` 为真；engineer-2 的查询在同一分钟里，不再列话题，应答带 `report_peers_address: true`；engineer-2 重新上报之后的查询列出一次话题，地址在里面，应答不带 `report_peers_address`，`wake` 为真 |
| L1 | engineer-1 和 engineer-2 上报了有效的 peers 地址，地址都在专用话题里，`FakePeers` 已登记，两者都有查询之后新增的通知。模拟专用话题换过，即重新生成或者话题文件丢失：`SetTopic` 换一个话题名，`SetMembers` 不含这两个地址，用同一个数据目录 `Restart`；之后产生发给 engineer-1 和 engineer-2 的通知，不等 `Settle` 就 `SetRegistered(true)`，这些通知的信号与登记成功之后的处理交错；engineer-3 在登记成功之后登记、上报地址并加入新话题；之后产生发给三者的通知；engineer-1 照应答调用 `session.rename`，`to` 写现在的名字，不写 `from`，带上原来的地址，按应答的 `peers_topic` 加入，`SetMembers` 加上它的地址，手动时钟推进 1 分钟之后再查询两次 | 登记成功之后先列出一次话题，再补发信号；不论那几条信号先于还是后于这一次列出处理，列出做完之前都不发唤醒，`Listed` 的第一个时刻不晚于 `Sent` 里的第一条，engineer-1 和 engineer-2 的旧地址没有收到唤醒；engineer-1 和 engineer-2 的地址在这次运行里没有出现过，不在列表里，一律判为失效，补发的信号和之后的通知都不经 peers 唤醒它们，它们的第一次查询都带 `report_peers_address: true`，`wake` 为假，唤醒状态是 `none`；engineer-1 的 `session.rename` 应答带新的 `peers_topic`，之后的第一次查询列出一次话题，地址在里面，应答不带 `report_peers_address`，第二次也不带，唤醒状态回到 `peers`；engineer-3 的地址不判失效，照常收到唤醒 |
| L1 | engineer-1 和 engineer-2 上报了有效的 peers 地址，地址都在专用话题里，`FakePeers` 已登记。用同一个数据目录 `Restart`，话题不变，`SetMembers` 只含 engineer-1 的地址，即 engineer-2 的适配器还没重新连上，之后 `SetRegistered(true)`；再 `SetMembers` 加上 engineer-2 的地址，手动时钟推进 1 分钟，engineer-2 查询。之后 `SetRegistered(false)`，`SetMembers` 去掉 engineer-1 的地址，即断开期间它离开了话题，再 `SetRegistered(true)` | 重启之后登记成功时 engineer-2 的地址不在列表里，判为失效，engineer-1 的不判；engineer-2 的查询当场列出一次话题，地址在里面，失效状态清除，应答不带 `report_peers_address`，`wake` 为真；重新登记成功之后列出的话题里没有 engineer-1 的地址，判为失效，补发的信号不经 peers 唤醒它，它的下一次查询带 `report_peers_address: true`，engineer-2 照常 |
| L1 | engineer-1 上报了有效的 peers 地址，`FakePeers` 已登记，`FailSend` 让发给它的唤醒返回 `ErrNotFound`；之后 `SetRegistered(false)`，engineer-1 查询一次；再 `SetMembers` 不含它的地址，`SetRegistered(true)`，engineer-1 再查询一次 | 地址判为失效；断开期间的查询不带 `report_peers_address`，`wake` 为假，唤醒状态是 `none`，查询不列出话题，`Listed` 没有新的时刻；登记成功之后列出的话题里没有它的地址，仍判为失效，下一次查询带 `report_peers_address: true` |
| L1 | engineer-1 上报了有效的 peers 地址 A1，地址在专用话题里，`FakePeers` 已登记；之后 engineer-1 换了进程，改报地址 A2，专用话题里只有 A2。停下服务，把数据目录里的 `state.db` 换回 engineer-1 保存的还是 A1 时的备份，用这个数据目录 `Restart`，之后 `SetRegistered(true)`；产生一条发给 engineer-1 的通知，engineer-1 查询，再照应答以现在的名字调用 `session.rename` 上报 A2 | 登记成功之后的列出里没有 A1，A1 判为失效，这条通知不经 peers 唤醒 engineer-1，`Sent` 里没有发往 A1 的消息；A2 不对应任何会话记录，收到一次请重新上报的消息；engineer-1 的查询带 `report_peers_address: true`，`wake` 为假；上报 A2 之后的下一次查询不带 `report_peers_address`，之后的通知经 A2 唤醒它 |
| L1 | 服务启动之后，测试在 notify 之后另向 `FakePeers` 登记一个阻塞的 `OnRegistered` 回调；`SetRegistered(true)`，测试的回调阻塞期间从别的协程调用 `Registered`、`Members` 和 `Send`，再放行它 | notify 登记的回调先被调用，在测试的回调放行之前已经返回，期间没有调用 peers 的方法；测试的回调返回之前 `Registered` 为假，`Members` 和 `Send` 一直等着；放行之后 `Registered` 为真，等着的两个调用按已登记执行；登记之后的列出由 notify 的执行者在回调都返回之后做，`Listed` 的第一个时刻不早于测试的回调返回 |
| L1 | 五个会话都上报了有效的 peers 地址，地址都在专用话题里。engineer-4 从没查询过，有发给它的通知；engineer-5 收到写 6 的唤醒之后没有查询。发给 engineer-1 的通知已经保存、信号还没有发出时 `Kill`，用同一个数据目录启动，`FakePeers` 启动时没有登记，过一会儿 `SetRegistered(true)`；engineer-2 查询过一次之后又有发给它的通知；engineer-3 在发给它的全部通知保存之后查询过。之后 engineer-1、engineer-2 和 engineer-4 带各自唤醒里的编号查询，engineer-3 照常查询，不带 `woken`，engineer-5 不查询；再 `SetRegistered(false)`，期间产生一条发给 engineer-2 的通知，之后 `SetRegistered(true)` | 登记之前不发唤醒；登记成功之后 `Sent` 里服务给 engineer-1、engineer-2 和 engineer-4 各发出一条唤醒，写各自查询之后新增的通知里最大的编号，engineer-4 的从发给它的全部通知里取；服务给 engineer-5 再发出一条写 6 的唤醒，与重启之前的那条文本相同，用例只断言服务发出，会话一侧可能把它当作 30 秒内的相同内容丢弃；没有发给 engineer-3 的消息。断开期间不发唤醒；重新登记成功之后 engineer-2 收到一条写断开期间那条通知编号的唤醒，其余会话没有消息 |
| L1 | 用 `dbtest` 造出升级之前的库，启用 train，升级之后启动，处理一条 train 事件 | 迁移之后 `notify_positions` 的 `ledger` 和 `external` 两行与升级之前相同；写入 `stream` 为 `train` 的一行成功，处理位置前进到这条事件 |
| L1 | 启用 train，`train_events` 是空的，第一次启动，之后产生一条 train 事件；另一个库的 `train` 处理位置是 50，编号到 57 的事件都已经按保留期清理，表是空的，启动之后产生一条新事件 | 前一个 Migrate 阶段写入的 `train` 处理位置是 0，第一条事件编号是 1，照常处理，不记警告；后一个 `SourceBounds` 给出的最早编号是 58，处理新事件 58 之前记一条警告，之后照常处理 |
| L1 | 用 `dbtest` 造出升级之前的库，即基线的迁移之后的库：发给 engineer-1 的通知最大编号 50，全部通知的最大编号 100；engineer-1 和 engineer-2 都保存了有效的 peers 地址，地址在专用话题里；engineer-1 在 `notify_reads` 里有行，`queried_at` 早于编号 46 至 50 的通知的保存时刻，engineer-2 没有行，有发给它的通知；`FakePeers` 已登记；升级之后启动，engineer-1 带 `after=40` 查询；之后产生一条发给 engineer-1 的通知，它照唤醒消息调用 `Woken` | 迁移和启动之后 `notify_reads` 里已有的会话各有一行，`offered` 为 100，`acked` 为 0，没有 `session_id` 为 0 的记号行；engineer-1 的 `queried_at` 是原值，engineer-2 的行是补建的，`queried_at` 为空；`sessions` 里保存的 `peers_address` 和 `displaced_keys` 不变。启动时的补发照常按 `queried_at` 判断：engineer-1 收到一条写 50 的唤醒，engineer-2 收到一条写发给它的最大编号的唤醒。带 `after=40` 的查询被采用，不带 `reset`，返回编号大于 40、发给 engineer-1 的通知，之后 `ReadStates` 里它的 `Acked` 是 40，`Offered` 是 100，`LastQueriedAt` 是这次查询的时刻，engineer-2 的 `LastQueriedAt` 为空；新通知的编号是 101，发一条写 101 的唤醒，带回它的编号作 `woken` 的查询返回这条通知 |
| L1 | 用 `dbtest` 造出升级之前的库：#41 上两条评论在单元 12 带着它时已经逐条通知，之后 #41 从单元 12 上去掉；#42 上有一条评论，处理时没有条目带着它。升级之后启动，把 #41 写回单元 12，登记一个带着 #42 的单元，再在 #41 上写一条新评论 | 迁移之后 `notify_issue_marks` 里只有 `project_id` 为 0、`issue` 为 0 的记号行，`seq` 是升级时 `notify_positions` 的 `external` 位置；启动的 Migrate 阶段之后记号行删去，#41 和 #42 各有一行，`seq` 取记号的 `seq`。写回和登记都不产生 `issue-comments-before`，#41 的两条评论不再逐条通知；新评论照常产生 `issue-comment` |
| L2 | 用 gzip 压缩的请求、错误的 `Content-Type`、超过 4 MiB 的请求体、解不开的请求体、不带 `devflow.session` 的请求 | 依次得到 200、415、413、400，以及写明丢弃条数的部分成功；错误应答体是 `google.rpc.Status` 的 protobuf，`Content-Type` 为 `application/x-protobuf` |
| L2 | 回放的时间段跨过原始遥测保留期的边界，中间有一段服务没有运行，事件超过一页的上限，有 25 个会话 | 不早于 `raw_since` 的部分是按段的活动，整天早于它的日子是每日汇总，每天一份；`raw_since` 所在那天早于它的部分标原始遥测已删除，不画数，不重复计算；停机的那段在 `gaps` 里；事件和会话分页续取之后不重不漏，不分页的字段只在第一页 |
| L2 | `raw_since` 是 9 月 19 日 15:00，时间段先是当天 16:00 到 18:00，再是当天 9:00 到 18:00，再是 9 月 18 日 0:00 到 19 日 18:00 | 前一次全部按段，没有 `days[]`；后一次 9:00 到 15:00 标原始遥测已删除，15:00 起按段，`days[]` 为空；第三次 `days[]` 只有 9 月 18 日一份 |
| L2 | 保留期 90 天的服务清理过一次，改成 180 天之后重启，回放 100 天之前的一天 | `raw_since` 仍是原来的清理水位，那一天只有每日汇总 |
| L2 | 旧版按 90 天清理过，升级到有清理水位的版本，保留期改为 180 天并重启，回放 100 天之前的一天；第二个库的旧版保留期是 100 天，一轮清理在事件表已经删到截止、数据点表还留着更早的数据点时中断，升级之后保留期设为 180 天并重启，回放 100 天之前的那一天；第三个库的原始遥测已经全部删除；第四个库旧版的事件表已经删空，数据点表还落在后面 | 前一个的水位是三个时刻中最晚的，那一天只有每日汇总；第二个的水位是事件表最老一条剩余的时刻，它不早于那一轮的截止，晚于数据点表最老剩余的时刻，那一天早于水位的部分标原始遥测已删除，晚于水位的部分按段画；第三个的水位取 `last_cleanup_at` 减 `last_retention`；第四个的水位取数据点表最新一条的时刻，此前的日子不按段画 |
| L2 | 单元 18 的开工没有写起因，它等的单元 17 两分钟之前落地；单元 17 的落地由服务登记；单元 20 的开工写了起因，指向时间段之前的一件事，那件事后来删除了；任务 9 登记完成没有写起因 | 单元 18 的开工和任务 9 的完成写明没有起因；单元 17 的落地起因是那次上车；单元 20 的起因照登记的显示，`text` 写明那件事，`deleted` 为真；查询账，没有起因的仍为空 |
| L2 | 单元 23 的开工起因是一条用户的决定，单元 24 的开工起因是一个有了结果的待定事项，单元 15 的开工起因是一条等负载的等待记录 | 三件开工的 `causes` 分别写明那条决策、那个待定事项和那条等待记录，`text` 的写法与 `ledger.show` 相同 |
| L2 | 单元 21 送审之后没有退回，engineer 自己要改而再次开工；单元 22 批准之后又开工 | 两段都是返工；时间段从它们返工的时候开始时，`initial` 的 `rework` 为真；计数里单元 22 从已批准移到在实施 |
| L2 | 一个会话连续 10 段活跃时长都满，其中 3 段的模型请求和工具调用是其余段的三倍；另一个会话只有一段有记录，是一次上下文压缩，活跃秒数、模型请求和工具调用三项都为零 | 页面上前一个会话那 3 段是第五档，其余 7 段是第三档，仍是忙；后一个会话那一段是最浅的第一档 |
| L2 | 事件的缘由都很长，2000 件会超过 1 MiB；会话的段也很多；另有一件事的缘由本身超过 1 MiB | 每页的 `events[]` 和 `sessions[]` 序列化之后各不超过 1 MiB，只有那件本身超过 1 MiB 的事例外，它所在那一页的 `events[]` 只有它；事件和会话按游标续取之后不重不漏 |
| L2 | 一个会话一天里有 1200 条 `api_request`、`api_error` 和 `tool_result` 事件，另有上下文压缩、权限决定等别的事件和许多指标数据点 | 遥测明细接口每页 500 条，用 `next` 续取三页取完 1200 条，不重不漏，结果里只有这三种事件 |
| L2 | 回放的数据接口不带 `project`；另一次带一个没有登记的项目 | 前一次 `invalid-argument`，后一次 `unknown-project`，两次的应答都带 `projects[]` |
| L2 | 时间段里，会话甲只登记了一条等待记录，后来由会话乙结束；会话丙登记的另一条由服务结束；会话丁只提出了待定事项，会话戊只答复过它；会话己只登记了一条不属于任何条目的决策；会话庚只结束过别人的一条不属于任何条目的等待记录；会话辛只是一条异常提出时的接收者。这些会话都没有登记事件，也不是条目的 owner 或 assignee | 八个会话都在 `sessions[]` 里，服务结束的那条按登记人丙计入 |
| L2 | engineer-1 在 11:00 到 11:30 开着一条等答复的记录，这段时间它仍有模型请求和工具调用 | 等待段画成 11:00 到 11:30 的一段，与忙的段叠在一起，没有被遥测盖住；经过里有它的开始和结束 |
| L2 | 一个单元在时间段开始之前已经开工；一件开工在时间段之后用 `before` 补登，写明发生在时间段里；一件送审排在最后，写明的发生时间早于登记时刻；一条等答复的记录在时间段里开始，现在已经结束；时间段里还有待定事项的提出和结果、一条决策，以及一条异常的提出、说明原因和消失 | 单元从开头就是实现中并计入开头的计数；补登的开工和那件送审都按发生时间出现，都标明补登；等答复的那一段画在提问的会话一行上，按记录的起止区间，不看现在的状态，写明种类、等谁和原因；经过里有等待的开始和结束、待定事项的提出和结果、决策，以及异常的三条，说明原因的那条决策不另列；按会话筛选时，等待的开始归登记人，结束归结束它的会话，服务结束的归登记人，待定事项的两条归提出人和答复人，决策归登记人，异常的三条归提出时的接收者 |
| L2 | 合并段经 `train.cancel` 作废之后用 `train.segment` 查询；手动时钟推进到超过 `train.event-retention`、未超过 `train.history-retention`，事件已经清理，再查询一次；另用 `dbtest` 造出升级之前的库，两个作废的合并段，一个的 `segment_voided` 仍保留，另一个的已经清理，升级之后各查询一次 | 前两次的 `voided.reason`、`reason_detail`、`at` 相同；升级之后，事件仍保留的那个的 `reason`、`reason_detail` 与事件相同，事件已经清理的那个只带 `at`，`reason` 和 `reason_detail` 为空，两个的 `at` 都是合并段的结束时间 |
| L2 | 启用 train 和 observe，已知的 16 种 train 事件各产生至少一次，其中带零值字段的有：普通提交的 `segment_accepted`、`accepted_failure` 为假的 `segment_passed`、`open` 为 0 的 `target_capacity_available`；目标分支被外部改动，车上的合并段随之作废，产生 `segment_voided`；经 `observe.changes` 读出全部事件，再经只读连接读 `train_events` 的内部列 | 每种已知类型的 `payload` 字段集合与 [observe](design-observe.md) 的稳定字段表相同，值为零或空的字段也在；`segment_voided` 的 `payload` 是 `schema_version`、`branch`、`head`、`reason`、`reason_detail`、`by`、`next_base`，`branch` 和 `head` 与这一行的 `segment_branch`、`segment_head` 取值相同；普通提交的 `segment_accepted` 没有 `reason` 和 `voided_segments`；`segment_blocked` 和 `target_capacity_available` 与其他事件一样按位置读出，`known` 为真，前者的外封装带 `segment_id`，后者的 `segment_id` 为 `null`；任何事件的输出里都没有 `segment_branch`、`segment_head`、`segment_session_id`、`actor_session_id` |
| L2 | 第一个项目的 `train.allowed-targets` 允许 `segments`，以名为 `segments` 的目标分支调用 `train.submit`；再调用 `GET /api/v1/trains/targets/segments/status`、`GET /api/v1/trains/targets/segments/report`、`POST /api/v1/trains/targets/segments/sync`、`POST /api/v1/trains/targets/segments/pause`、`POST /api/v1/trains/targets/segments/resume`，并经 MCP 调用对应的工具；`observe.train` 与 `observe.changes` 查询 `segments`；另一个项目登记时的目标分支叫 `segments`，启动服务；用别的项目的合并段编号和不存在的编号调用 `train.segment`，再用本项目的编号调用 | 名叫 `segments` 的目标分支与别的名字一样：提交被接收，五条路由和对应的工具作用于这个目标分支，照常作答；`observe.train` 与 `observe.changes` 照常返回它；目标分支叫 `segments` 的项目照常启动，有它的 target 记录；别的项目的编号和不存在的编号返回 `not-found`；本项目的照常返回 |
| L2 | engineer-3 登记之后从没查询，没有 peers 地址；engineer-1 有有效的 peers 地址，查询过一次，之后唤醒判为失效；engineer-2 有有效的 peers 地址，查询过一次；engineer-4 有 150 条发给它的通知，查询一次，应答带 `more`。之后不给 `WithPeers`，即以 peers 关闭用同一个数据目录 `Restart`，engineer-2 再查询一次，engineer-1 不查询；数据接口和页面各读一次 | 关闭之前：会话卡片上 engineer-3 的 `last_queried_at` 为空，`wake` 为 `none`；engineer-1 的 `wake` 为 `ineffective`；engineer-2 的 `last_queried_at` 是那次查询的时间，`wake` 为 `peers`；engineer-4 的 `last_queried_at` 是那次返回的最后一条通知的保存时刻，不是查询的时刻。关闭之后：engineer-1 和 engineer-2 仍保存着地址，卡片上的 `wake` 都是 `none`；engineer-1 的 `last_queried_at` 仍是关闭之前那次查询的时间；engineer-2 那次查询的应答 `wake` 为假，卡片上的 `last_queried_at` 是这次查询的时间。页面上 engineer-1 和 engineer-2 的卡片显示 `Wake: none` 和 `Last queried:` 加各自查询时间的本地时间，engineer-3 的显示 `Last queried: Never` |
| L2 | 服务启用 peers 而 `peers.topic` 读不出，即 `FakePeers` 的 `SetTopic` 设为空串；会话调用 `session.register` 上报地址，再调用 `session.rename`；另一次 peers 关闭 | 两次调用都成功，应答都没有 `peers_topic`，上报的地址照常保存；peers 关闭时同样没有 `peers_topic` |
| L3 | `devflow stats` 的会话表分别以表格、JSON 和 CSV 输出 | 表格里每个会话只有四个 token 合计；JSON 里四组各有输入、输出、读缓存、写缓存和合计；CSV 的会话表有二十个 token 列，每个数与 JSON 相同 |
| L3 | 破坏 `state.db` 的内容之后启动；移走它和 WAL 再启动，会话带着以前较大的通知编号查询 | 前一次拒绝启动，写明文件的位置，文件不变；后一次账是空的，`peers.topic` 和其中的话题名不变，重新登记项目和名字之后，会话带以前的编号查询，应答带 `reset: true`，返回 1 号通知 |
| L3 | 启用 peers，没有 Broker，启动一次，一个会话登记时上报 peers 地址；停下服务，把 `peers.topic` 改成不合格式的内容之后启动，再重启一次；停下服务，删掉 `peers.topic`，账保留，再启动；之后把 `peers.topic` 改成服务读不出，再启动 | 不合格式时服务照常启动，日志有一条警告，`session.register` 的应答给出新的 `peers_topic`；再次重启之后话题名不变；删掉之后服务照常启动，生成另一个新话题，没有警告；服务没有登记到 Broker，不列出话题，上报过地址的会话的查询不带 `report_peers_address`，唤醒状态是 `ineffective`，服务登记成功之后要求它们重新上报由 L1 的用例检查；读不出时服务照常启动，日志有一条写明路径的警告，`session.register` 的应答没有 `peers_topic`，`wake` 为假，查询照常得到新通知 |
| L3 | 用 `dbtest` 造出升级之前的库，有带评论的 issue，有 `github` 来源那一行和没有这一行的项目，有已登记、从没查询过通知的会话，最大通知编号 100；先离线执行 `devflow migrate`，再执行 `devflow serve` | 离线迁移之后 `notify_reads` 只有 `session_id` 为 0 的记号行，它的 `offered` 为 100、`acked` 为 0，已有会话没有行；`notify_issue_marks` 只有 `project_id` 为 0、`issue` 为 0 的记号行，各项目没有 `ci.baseline`；启动服务之后两种记号行都删去，已登记的会话在 `notify_reads` 里各有一行，`offered` 为 100、`acked` 为 0，每个有升级之前评论的 issue 各一行，`ci.baseline` 取启动的时刻，第一条新通知的编号是 101 |
| L3 | 数据库的迁移记录里多一个程序不认识的文件 | 拒绝启动，写明要用新版本，数据库不变 |

### 通知编号、已读位置与订阅的用例

下表的用例检查 [notify](design-notify.md) 的[通知编号](../../glossary.md)、[已读位置](../../glossary.md)、[未读](../../glossary.md)、交付时延和订阅 `notify.event`，以及 [session](design-session.md) 的接替通道和 `taken-over` 的 410，覆盖映射按用例名引用它们。15 秒的合并和 5 分钟的时限由手动时钟推进。

| 用例 | 层 | 检查什么 |
|---|---|---|
| 升级之后编号接续 | L1 | 用 `dbtest` 造出编号 1 到 M 的通知，最新几条已按保留期删除，`MAX(number)` 小于 M；升级启动之后第一条通知的编号是 M 加 1 |
| 接续可以重做 | L1 | 下列情形都启动成功：接续之后有过追加，再启动两次，编号继续递增；接续之后不产生通知，连续再启动两次，第一条通知的编号仍是 M 加 1；接续之后有过追加、变更日志里的通知全部过了保留期之后重启，下一条通知的编号是 `Latest` 加 1 |
| 流的位置落后于编号 | L1 | M 为 10、流的 `Latest` 为 3：启动失败，错误同时写明 10 和 3，流没有改动 |
| dbtx 的事务认得出连接池 | L1 | 在 `dbtx.Write` 和 `dbtx.Read` 的事务里 `speeddb.PoolOf` 返回事务所在的连接池；在 `dbtx.Write` 里调用 `Publish`，`Append` 成功，流的 `Latest` 等于表里新行的编号 |
| 追加与写表同事务 | L1 | `Publish` 之后事务回滚：流的 `Latest` 不变，表里没有行，下一条通知照常编号 |
| 带 `Delayed` 的 `Publish` 之后再 `Publish` | L1 | 搁置重试成功的事务里产生几条通知，全部提交，编号依次递增 |
| 信号由 `Log.Changed` 驱动 | L1 | `reconcile` 和处理器发布通知之后都不调用任何钩子，有 peers 地址的会话在一个 `changelog.db.poll-interval` 之内收到唤醒 |
| 不带 `after` 从已读位置读 | L2 | 会话带 `after=5` 查询被采用之后不带 `after` 查询，只返回编号大于 5 的通知 |
| 采用的 `after` 提高已读位置 | L2 | `after` 不大于 `Offered` 时从它之后返回，`Acked` 取它与 `after` 中较大的；`after` 小于 `Acked` 时从 `after` 之后返回，`Acked` 不变小；`after` 为 0 时返回保留期内的全部 |
| 不采用的 `after` | L2 | `after` 大于 `Offered`：应答带 `reset: true`，`Acked` 不变；`Acked` 和 `after` 之间有发给它的通知时只返回编号小于 `after` 的；丢掉这份应答，带同一个 `after` 重试，仍得到 `reset` 和同样的通知；`Acked` 和 `after` 之间没有发给它的通知时，从 `Acked` 之后照常返回 |
| 带 `reset` 而没有通知 | L2 | 已读位置之后没有发给它的通知，应答是空列表加 `reset: true`，没有 `last` |
| 分页时 `more` | L2 | 积压 150 条，带一个大于它们全部的、不采用的 `after` 查询：第一页带 `reset`，`more` 为真；带这一页的 `last` 再查被采用，不带 `reset` |
| 保留删除不算不采用 | L2 | `after` 之后的通知一部分已按保留期删除，从保留的最早一条返回，不带 `reset` |
| 唤醒编号不改已读位置 | L1 | 发给会话的通知积压超过一页，会话收到写最大编号 N 的唤醒，带 `after=0` 和 `woken=N` 查询，应答带 `more`，`last` 小于 N：`Acked` 为 0，`Offered` 等于这份应答的 `last`，不是 N；随后带 `after=N` 查询得到 `reset` |
| 升级时的已读位置 | L1 | 升级之前有两个会话都保存了 peers 地址：一个在基线的 `notify_reads` 里有行、`queried_at` 有值，另一个没有行。有行的会话有一条在它的 `queried_at` 之后保存的通知，没有行的会话有一条发给它的通知；升级之后启动时 `FakePeers` 已经登记，两个会话保存的地址都在专用话题里。升级之后两个会话都有行，`offered` 为 M（最新几条已删除时也是），`acked` 为 0；有行的 `queried_at` 是原值，没有行的补建，`queried_at` 为空；带不大于 M 的旧编号查询被采用、不带 `reset`；peers 地址保留，启动时的补发按 `queried_at` 判断，有在 `queried_at` 之后保存的通知的会话和从没查询过、有通知的会话各收到一条 peers 唤醒 |
| 恢复之后的旧编号 | L1 | 停下服务，把 `state.db` 换回较旧的备份，用这个数据目录 `Restart`，会话带恢复之前的较大编号查询，得到 `reset`，从恢复出的已读位置之后返回 |
| 首次交付只记一次 | L1 | `notify.events` 返回一条通知时写 `delivered_at`，记一个 `channel` 为 `poll` 的 `devflow_notification_delivery_seconds` 样本；带 `woken` 的查询记 `poll_after_wake`；再返回同一条不记 |
| 样本在提交之后 | L1 | 返回一条 `anomaly` 通知的查询，经 `SetAnomalyStates` 交给 notify 的测试实现让 `AnomalyStates.Closed` 返回错误，查询的事务在写 `delivered_at` 之后回滚：没有样本，`delivered_at` 为空 |
| 不属于项目的通知 | L1 | `project_id` 为 0 的通知照写 `delivered_at`，不记样本 |
| 没有装配 `metrics` 时 | L1 | `delivered_at` 照写，查询不报错 |
| 升级之前的通知 | L1 | 迁移之后 `delivered_at` 等于 `created_at`，之后查询返回它们不记样本 |
| 指标目录与输出 | L2 | 指标目录共 30 项，`internal/metrics/catalog_test.go` 按 30 项断言，现有测试 `TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata` 断言的是不含这一项的 29 项目录；其中有 `devflow_notification_delivery_seconds`，标签和分桶照 [observe](design-observe.md) 的指标表，`observe.metrics` 输出它 |
| 未读与未交出 | L1 | `ReadStates` 给出 `Unread`、`OldestUnreadAt` 和 `OldestUnofferedAt`，已按保留期删除的不算，没有 `notify_reads` 行的会话按 `acked`、`offered` 为 0 算 |
| Dashboard 字段和关注条件 | L2 | 本行和“长时间不查询的会话被标记”一行的会话都收到过遥测，没有开着的等待记录，负责的单元里没有 `Returned` 或 `Unboarded`，标记只能来自最早未交出这一条。`sessions[].unread`、`oldest_unread_at`、`oldest_unoffered_at` 对每个会话总是出现，没有未读的会话和只有名字没有会话记录的卡片也出现，值为 0 和 `null`；最早未交出早于 `now` 恰好 10 分钟的会话不标记，早 10 分钟零 1 秒的列在需要关注的一组，Sessions 面板 aside 的 `N flagged` 计入它；查询取走通知之后 30 分钟才带 `after` 确认的会话，其间未读不为 0，不被标记 |
| 卡片的未读文字 | L2 | 有未读的会话卡片写 `Unread: <N>, oldest <相对时间>`，相对时间从应答的 `now` 算起，放在 `time` 元素里，`datetime` 是 RFC 3339 值，`title` 是完整的本地时刻，切换语言时相对时间随之改写；未读为 0 的只写 `Unread: 0`；页面的可选字段清单里没有 `unread`、`oldest_unread_at` 和 `oldest_unoffered_at` |
| 长时间不查询的会话被标记 | L2 | 没有唤醒通道的会话取走通知之后开始一轮 30 分钟的工作，其间不查询；其间新到的一条通知保存超过 10 分钟，会话列在需要关注的一组 |
| 保留错开：查询 | L1 | 变更日志里的通知已按保留期清理而通知行还在，`notify.events` 照常返回 |
| 被接替的标识调用认定调用者的工具 | L2 | 一个 ledger 工具和 `notify.events` 各得到 410 和 `urn:devflow:taken-over`；train 的已有断言不变：省略 `project` 时仍是 400 `invalid-argument`，带显式 `project` 的写操作仍以没有会话的身份执行 |
| 410 的声明 | L2 | 遍历全部操作的声明，应答列表取自 `apperr.Responses()` 的都有 410；observe 按游标读的操作，410 是它们自己的 `cursor-expired` 那一项 |
| `notify.state` | L2 | 当前标识 200；没有标识或没有登记 401；被接替 410；调用前后 `notify_reads` 和 `delivered_at` 不变；`tools/list` 里没有它；notify 的 OpenAPI 片段里有它，mcp 的 Init 找得到守卫，服务启动成功 |
| 守卫重放不记账 | L2 | 订阅打开和定期核对时没有 “tool call” 日志，不记调用时间；普通工具调用照旧记 |
| 认出订阅者 | L2 | `Subscribe` 打开订阅，只收到发给这个会话的通知，载荷与 `notify.events` 返回的通知对象相同 |
| 事件 ID 与游标 | L2 | 事件 ID 是通知编号、`-`、`created_at` 的 UTC Unix 纳秒数；游标是通知编号 |
| 重建之后的 ID | L2 | 旧库里产生编号 1 的通知之后，把手动时钟向前推，再从空库重建，产生编号 1 的新通知：两条的保存时刻不同，事件 ID 也不同。保存时刻相同、事件 ID 相同属于 REQ-notice-070 的例外，不测 |
| 不带游标打开 | L2 | 起点是流的最高位置，打开之前的通知不推送，打开之后的那次查询取回它们 |
| 截断与 `maxAge` | L2 | 早于保留下限、大于 `Latest` 和写法不合的游标得到 `truncated` 为真的 `active`；带游标和 `maxAge` 越过的通知同样截断；截断之后推出的页没有空洞 |
| 接替立即结束订阅 | L2 | 接替提交之后，旧订阅在一次心跳间隔之内以 `terminated` -32024 结束，`error.data.reason` 为 `urn:devflow:taken-over` |
| 接替之后不再推送 | L2 | 接替提交之后提交的通知不推给旧订阅，旧订阅不再计数 |
| 在取通道与认定之间接替 | L1 | 此前没有人对旧标识取过接替通道：接替在 `Open` 经 `session.Displaced` 取通道之后、经 `session.Require` 认定调用者之前提交的，`Open` 失败，或者这个订阅不匹配、不计数；在取通道之前提交的，`Open` 在认定调用者时失败 |
| 被接替的标识重新成为当前标识 | L2 | 旧订阅还没结束时，被接替的标识用一个没有记录的名字登记，或者在旧标识离线时不写明接替登记，之后都能打开订阅并收到推送 |
| 接替通道不累积 | L1 | 会话反复重新登记，旧标识一个个被替换，期间不打开订阅：session 在内存里没有接替通道；打开又结束的订阅在 `Close` 里释放通道，`Open` 失败的订阅由 `Open` 自己释放，不留下 |
| 被接替的标识打开订阅 | L2 | 打开被拒，-32024，`error.data.reason` 为 `urn:devflow:taken-over` |
| 保留错开：订阅 | L1 | 通知行已按保留期删除而变更日志里还有这个位置，订阅跳过它，不报错 |
| 筛选时读取出错 | L1 | 会话有有效的订阅和有效的 peers 地址；经 `SetAnomalyStates` 交给 notify 的测试实现让 `AnomalyStates.Closed` 返回错误，一条发给这个会话的 `anomaly` 通知提交：订阅不推送它，每次失败有一条错误日志，合并到期时会话收到一条带它编号的 peers 唤醒；之后让 `AnomalyStates.Closed` 恢复，订阅推送这条通知，恰好一次，它前后的通知都推送，没有空洞 |
| 写出回报 | L1 | 写出之后 `delivered_at` 有值，记一个 `subscription` 样本，会话的写出记录里有这个编号；会话因这个推送用 `Pushed` 查询、返回这条通知，不再记 `poll_after_wake`；从较早的游标重新订阅再写出，不再记。数据库插件使写出回报的写事务失败时 `delivered_at` 为空，写出记录里照样有这个编号，会话用 `Pushed` 查询返回这条通知，写 `delivered_at` 并记 `poll_after_wake` |
| 写出记录先于 `delivered_at` | L1 | 让 `Written` 在写 `delivered_at` 的事务提交之前停住，会话带这个编号作 `pushed` 查询：订阅得到确认，唤醒状态是 `subscription`；放行之后 `delivered_at` 有值 |
| 推送和守卫不改 `notify_reads` | L2 | 推送和守卫核对之后 `Acked`、`Offered`、`LastQueriedAt` 不变，会话拿推来的较大编号作 `after` 查询得到 `reset`；带 `pushed` 的查询与不带时返回同样的通知，之后的 `Acked`、`Offered` 相同 |
| 载荷裁剪 | L1 | 正文全是 `<` 和控制字符的 8 KiB 通知，编码之后不超过 16384 字节，带 `details_omitted: true`；不超过上限的通知原样推送，没有这个字段；`anomalies` 极多时去掉 `anomalies` 和 `closed_anomalies`，仍超过时只留 `number`、`at`、`event` 和 `details_omitted` |
| 写出了的通知不经 peers 唤醒 | L1 | 会话有[有效的订阅](../../glossary.md)和有效的 peers 地址，一条通知提交、订阅写出：信号不立即发，15 秒合并到期时这条通知在写出记录里，不发 peers 唤醒；`wake` 为真，唤醒状态和 Dashboard 为 `subscription`。另一次让写出回报的写事务失败，`delivered_at` 为空，同样不发 |
| 订阅没有写出的通知经 peers 唤醒 | L1 | 会话有有效的订阅和有效的 peers 地址，下列情形各在合并到期时收到一条 peers 唤醒：不带游标打开时，订阅计入计数之后、定起点之前提交的通知；恢复之后带旧游标重新订阅，编号不大于游标而没有推送的通知；客户端重新订阅之后才做的启动补发；带早于保留下限的游标打开、得到截断页之后，截断越过的、发给本会话的通知。会话在合并期间查询取走了它们的，不发。因过大被跳过的事件在缺省配置下因载荷裁剪不会出现，不单独测 |
| 重启之后写出过的通知 | L1 | 会话有有效的订阅和有效的 peers 地址，订阅写出一条通知、会话没有查询；服务重启，客户端在登记成功时的补发之前带最后写出的事件的游标重新订阅，这条通知不再推送；补发进入合并，到期时会话收到一条带这条通知编号的 peers 唤醒 |
| 合并期间订阅断开重连 | L1 | 会话有有效的订阅 A 和有效的 peers 地址，一条通知提交、合并开始，A 写出它；到期之前客户端带 A 最后写出的事件的游标打开订阅 B，之后 A 调用 `Close`，其间会话一直有计数的订阅，会话一直没有查询。A 的 `Close` 补发的信号并入合并；到期时会话有有效的订阅，这条通知不在写出记录里，会话收到一条 peers 唤醒。另起一次，A 先判为失效，再照上面先开 B、后关 A：失效状态保留，唤醒状态不是 `subscription`，会话带 B 写出的编号作 `pushed` 查询之后才恢复。再另起一次，A 写出 61，客户端先打开 B、再关闭 A，B 不写出任何通知，会话之后带 `pushed=61` 查询：`pushed=61` 不相符，被忽略，不报错；手动时钟推到 61 写出满 5 分钟时订阅不判为失效，唤醒状态仍是 `subscription` |
| 上下文结束与 `Close` 之间的写出回报 | L1 | 会话有有效的订阅和有效的 peers 地址，一条通知提交、合并开始；订阅写出它之后、`Written` 调用之前，`Open` 收到的上下文结束。随后到达的 `Written` 把这个编号记进订阅的写出记录，写 `delivered_at`、记样本，订阅的状态没有在上下文结束时释放；之后 `Close` 调用，这个编号随订阅的写出记录离开会话的写出记录，补发的信号并入合并，到期时会话收到一条 peers 唤醒。另起一次，客户端不重连，过了 5 分钟会话再打开一个订阅，不带 `pushed` 查询，唤醒状态是 `subscription` |
| 接替与旧订阅的 `Close` 错开 | L1 | 会话有 peers 地址，旧进程以标识 K1 打开有效的订阅 A，A 写出 61、会话没有查询；接替提交，A 的接替通道关闭，测试推迟 A 的 `Close`；接替的进程以标识 K2 登记、上报地址并打开订阅 B，B 不写出任何通知。A 的 `Close` 之前：会话的写出记录里已经没有 61，B 打开之后合并到期时的判断不因 61 免发，唤醒状态是 `subscription`；手动时钟推到 61 写出满 5 分钟、A 仍没有 `Close` 时，订阅不判为失效，唤醒状态仍是 `subscription`。另起一次，A 先判为失效，再照上面接替、在 A 的 `Close` 之前打开 B：B 的唤醒状态是 `subscription`，不沿用 K1 名下的失效状态。两次在放行 A 的 `Close` 之后都不改变 B 的状态，不再补发 |
| 只有订阅的会话 | L1 | 会话没有保存 peers 地址（另一次 peers 关闭），打开有效的订阅之后查询：`wake` 为真，唤醒状态和 Dashboard 为 `subscription`；订阅写出之后 5 分钟没有相符的 `pushed`：`wake` 为假，唤醒状态为 `none`；另一次关闭订阅之后同样为 `none` |
| 订阅由 `pushed` 确认 | L1 | 订阅写出 61 之后 5 分钟内会话带 `pushed=61` 查询，唤醒状态仍是 `subscription`；先后写出 61 和 62、在 61 的时限之内只带 `pushed=62` 查询的，过了 61 的时限也不判为失效；订阅在 0 分写出 61、3 分写出 62，会话在 4 分只带 `pushed=61` 查询，之后不再查询：8 分时不判为失效，订阅在 6 分再写出 63 的，11 分时判为失效；订阅 A 在 0 分写出 61，会话在 1 分带 `pushed=61` 查询，2 分时客户端带游标 60 先打开订阅 B、再关闭 A，B 再次写出 61，客户端按事件 ID 丢掉它，会话之后不再查询：7 分时不判为失效，唤醒状态仍是 `subscription`；客户端先关闭 A、再带游标 60 打开 B 的，结果相同，最近一次确认不因为计数的订阅一度全部结束而清除；不相符的 `pushed` 忽略，不报错；`pushed` 为 0、负数或不是整数的得到 `invalid-argument`；订阅写出 61、61 没有经 peers 发出，会话只带 `woken=61` 查询的，订阅不因此确认，5 分钟之后判为失效；同时带 `woken` 和 `pushed` 的，两项各自核对 |
| 订阅判为失效 | L1 | 写出之后 5 分钟没有相符的 `pushed`：`wake` 和唤醒状态按 peers 的情况取值，peers 地址有效的为 `peers`；会话收到一条补发的 peers 唤醒；订阅不关闭，事件照常写出；之后的新通知经 peers 唤醒；带 5 分钟内写出的某个编号作 `pushed` 查询之后恢复为 `subscription`，超过 5 分钟才带回的不恢复；重启之后按没有失效开始；判为失效之后，会话关闭全部订阅再打开一个，不带 `pushed` 查询，唤醒状态已是 `subscription`，新订阅写出的通知不经 peers 唤醒；接替之后，接替它的进程打开订阅，唤醒状态是 `subscription`，不沿用被接替的进程的失效状态 |
| `woken` 不恢复失效的订阅 | L1 | 订阅判为失效之后，通知 63 既由订阅写出、又经 peers 发出，两者都在 5 分钟内；会话带 `woken=63`、不带 `pushed` 查询：peers 唤醒得到确认，订阅仍是失效，唤醒状态为 `peers`，之后一条由订阅写出的新通知经 peers 唤醒；会话再带 `pushed=63` 查询，订阅恢复，唤醒状态为 `subscription` |
| `pushed` 不确认 peers 唤醒 | L1 | 会话有有效的 peers 地址，服务已登记到 Broker；订阅判为失效之后，通知 63 既由订阅写出、又经 peers 发出；会话在 5 分钟内只带 `pushed=63`、不带 `woken` 查询：订阅恢复为有效的订阅，peers 唤醒得不到确认，从发出 63 满 5 分钟时判为失效；之后会话关闭全部订阅，唤醒状态为 `ineffective` |
| 每一次未确认的写出各自计时 | L1 | 会话有有效的订阅和有效的 peers 地址，订阅在 0 分写出 61、4 分写出 62，会话一直不查询，也不带 `pushed`：5 分时订阅判为失效，会话在那一刻收到一条带 62 的 peers 唤醒，61 和 62 都由它带去，唤醒状态不再是 `subscription`；9 分时 62 写出满 5 分钟，不再判定，也没有第二条唤醒 |
| 订阅结束、接替和失效时补发 | L1 | 会话有 peers 地址，订阅写出了通知、会话还没查询，下列触发各补发一次 peers 唤醒，都在触发的那一刻发出，期间会话不查询、没有新通知：会话唯一的订阅关闭；标识被接替，唤醒发往接替它的进程上报的地址；订阅判为失效，在最早的一次未确认的写出满 5 分钟时。会话在通知保存之后查询过的不补发。另起两次，会话开着有效的订阅 A，并有有效的 peers 地址：一次是 A 写出 61 之后客户端不带游标打开订阅 B，A 关闭，补发进入合并，到期时 61 不在写出记录里，会话收到一条 peers 唤醒；另一次是 B 先打开，A 和 B 都写出 61，A 关闭，到期时 61 仍在 B 的写出记录里，不发 |
| 两个订阅先后结束不重复唤醒 | L1 | 会话有有效的 peers 地址，开着两个有效的订阅，两个订阅都写出同一条通知、会话还没查询；两个订阅在 15 秒的限频周期之外先后结束，计数由 2 变 1 再变 0，其间没有新通知：两次补发都经过发送之前的判断，会话只收到一条带这条通知编号的 peers 唤醒 |

断言 `taken-over` 状态码的测试断言 410。断言 MCP 事件类型的测试断言只有 notify 声明 `notify.event`，train 不声明事件类型。

Dashboard 的每个夹具里，每个会话都有 `unread`、`oldest_unread_at` 和 `oldest_unoffered_at` 的值，没有缺失它们的夹具。按可选字段存在和缺失两种输入的夹具和用例只涉及 `shelved_changes[]`、`sessions[].last_queried_at` 和 `sessions[].wake`。

### 故障注入

生产代码里没有制造故障的钩子，故障都从边界上制造。进程内入口 `host.Start` 返回的实例有一个只供 `Harness.Kill` 使用的方法：它不执行停止的步骤，直接断开连接、关闭数据库和日志、释放锁，不改变服务正常运行时的行为。各种故障这样制造：

| 故障 | 怎样制造 | 检查什么 |
|---|---|---|
| 登录失效、限流、5xx、超时、分页到一半失败 | `FakeGitHub.Fail` | 连续失败达到次数才提出异常，期间相关的核对和计时暂停，恢复之后补上 |
| 连续几次限流，有的给出 `retry-after`，有的什么时刻都不给 | `FakeGitHub.Fail`，手动时钟 | 给了时刻的，在那之前没有请求；没有给的，间隔从 1 分钟逐次加倍，不超过 1 小时；成功一次之后恢复原来的间隔 |
| 远端抓取失败，用户登记的克隆不见了 | `SandboxRepo.Break`，移走目录 | 同上，按来源分别暂停 |
| 一次写入只完成一部分 | 数据库插件使第 N 条写入语句失败，N 从 1 试到写入结束 | 数据库与调用之前完全相同，重试成功 |
| 模块之间崩溃 | 先只装配到上游模块，写入变化之后装配完整的服务 | 没有丢失，也没有两份结果 |
| 进程被杀 | L3 在连续登记时随机选时刻发送 `SIGKILL` | 已经返回成功的登记都在，重新启动正常 |
| 迁移中途失败 | 测试专用的几个迁移文件，其中一个的第二个语句不合法 | 写明是哪个文件，它没有留下任何内容；改正之后从它继续，前面的不重做，原来的条目和事件都在 |
| 登记还在等抓取时，会话断开或服务停止 | 远端一直不应答，`FakeSession.Exit`、`Harness.Stop` | 调用立即结束，账没有改变，停止不超过排空时限 |
| 电脑休眠 | 手动时钟一次前进几小时 | 中间的时段不计入时限 |

### 只读的检查

`FakeGitHub` 在只读测试中不打开写接口，写请求被拒绝。测试结束时，`SandboxRepo` 另外比较用户的克隆：分支、标签、worktree、暂存区和工作树的文件，除了测试自己做的改动都必须不变；远端跟踪分支只有目标分支的可以前进；不得多出 `FETCH_HEAD`。

### 规则文件

随 skill 交付的 `rules.yaml` 用服务自己的解析代码读取，再与需求里的表逐行比对：每一步的时限和接收者，另一方加倍的时限，每件事的前一件事，三个条件，issue 的状态和由谁改，每件事要求写明的自报内容和缺少时通知谁（REQ-workflow-051），四种等待记录各有时限，三种规模上限的值，以及 `advisories` 的三种复查检查和默认阈值（REQ-workflow-062）。`previous` 规则还比对可选的 `same-change` 锚点：随仓库规则不在 `boarded` 上配置 `same-change`，并检查空值、未知事件、未列在 `previous` 中、重复、与 `same-commit` 并存和锚点不同的重复规则都会被拒绝（REQ-reconcile-070）。`advisories` 的缺项、改值、重复检查、多余字段、未知检查名和非法数值也会被解析拒绝；文档里的规则文件副本与 `rules.yaml` 的配置行相符。再用 L0 的核对函数走一遍从建立到收尾的正常经过，包括退回、下车、换 engineer、撤回和重新开始，全过程不得出现异常。

接收者 fallback 不改变规则解析、重复检测或规则文件内容。`internal/reconcile/module_test.go` 的接收者测试覆盖 owner、assignee、去重、空名单和项目作用域的解析组合；`internal/reconcile/rulesfile_flow_test.go` 用真实 `rules.yaml` 核对规则提出的异常和 `tell`，不解析接收者；`internal/reconcile/recipient_fallback_test.go` 用真实 `rules.yaml` 和既有夹具走核对与通知流程，覆盖派发前 `created/reopened -> dispatched` 的 3 倍和 6 倍都发给 owner、重新开始保留 assignee 时 6 倍只发给原 engineer、派发后 assignee 唯一、顺序错乱且没有 assignee 的规则和内容检查发给 owner、owner 和 assignee 都为空时暂不通知且补上 owner 后下一次核对通知它，以及项目作用域的 `tell: [assignee]` 不发给项目 owner。随 skill 交付的 `rules.yaml` 没有项目作用域的 `assignee` 规则，这一项用真实规则复制后把项目作用域规则的 `tell` 改为 `assignee` 来验证。规则解析器无需改动，现有 golden 不需要更新。

复查提示由 `internal/reconcile/judge_advisory_test.go` 的判定测试覆盖三种检查的成立、阈值边界、状态分类、依赖排除、跨项目目标补读、键与依据稳定性、说明文字不含会话名、规则无效冻结、规则缺项不冻结、立即核对范围跳过，以及提出前后账不变；`internal/reconcile/rules/advisories_test.go` 覆盖 `advisories` 的合法写法、默认值、缺项、空列表、重复检查和各种非法输入；`internal/reconcile/rulesfile_test.go` 逐项比对随 skill 交付的 `rules.yaml` 中三种检查和默认值；`internal/reconcile/rulesfile_flow_test.go` 用真实 `rules.yaml` 验证三种提示的提出、通知合并、`reconcile.dismiss`、依据变化重新提出、条件消失清除和再次出现，以及 #474、#467 不干扰；`internal/dashboard/render_test.go` 检查三种异常显示可读标签而不是原始种类名，数据接口和页面分区不变。

### 性能

在 1 万个条目、10 万个事件的账上测量[性能目标](../architecture.md#性能与容量目标)里的查询，在 L2 测量从登记到能查询到通知的时间。

遥测的影响在同一套测量里比较：以平时 10 倍的速率持续送遥测，同时连续登记事件，会话登记的写入延迟 P99 与不送遥测时相比，增加不超过[性能目标](../architecture.md#性能与容量目标)写的 100 毫秒，单次登记不超过 250 毫秒。

回放和统计在同一套账上另造 30 天、每天 3 万条的遥测，分给 30 个会话，测量回放的数据接口时间段一天和 31 天、统计接口 30 天的 P95，以及每页应答的大小，与[性能目标](../architecture.md#性能与容量目标)比较。缺陷来源在同一套账上造 200 个已经追溯好的 Bug 修复单元，测量 30 天的 P95。代码追溯用 `SandboxRepo` 造一个大面积重写的修复，确认 2 分钟到期时记为待算，同时进行的落地登记不受影响。这几项同样由 `make perf` 运行。

Dashboard 页面的测试按断言的种类分开放：必需检查里只放确定的量，例如每轮刷新和每次操作的渲染次数、模型重建次数、画出的节点数和大数据量下各列表的行数，用来防止退化；按挂钟时间判断的门槛，例如压测数据下一段时间里长任务的合计和单个上限，单次展开、翻页或切换语言的长任务上限，只放在 `make perf` 和手动触发的 `perf` workflow 里，不进必需检查。Dashboard 各视图在压测数据下的这些门槛写在 `internal/dashboard` 里带 `perf` 构建标签的测试文件中，由 `make perf` 运行；必需检查不运行它们，只由 `check-go-static` 的 `go vet -tags perf ./internal/dashboard` 编译，免得它们过时。

回放页面在浏览器里的非功能需求（REQ-replay-031 至 REQ-replay-034）分两处测试，测试用的数据由测试按需求里写的压测数据规模生成。画完的用时和画完之后单个任务的用时，与接口的性能测试一样，由 `make perf` 和手动触发的 `perf` workflow 测量，与需求里的数比较，不在必需检查里：实际耗时的断言放在必需检查里会时而通过、时而失败，给合并列车留下隐患。`perf` workflow 运行在需求写明的 CI 规格的机器上，`make perf` 测的是运行它的那台机器。必需检查里的页面测试和 L2 页面测试在同样的规模下做确定性的断言，防止退化，断言的是画出来的行数不超过各自的上限、页面高度不变、事件的时刻只解析一次（数解析的次数），以及一次操作引起的渲染次数：展开、再展开一页、筛选和切换语言各引起 1 次渲染，拖动播放头和播放时不重画各行，只更新播放头和行首的文字。

查询的测量由 `make perf` 运行，不在必需检查里；GitHub 上用手动触发的 `perf` workflow。造账的代码在必需检查里用小的规模、不带竞态检测运行，`Measure` 的自测带竞态运行，免得它们过时。`make perf` 的测试超时是 45 分钟，`perf` workflow 的 job 超时是 60 分钟；同一性能包里为后续测量的完整造账共用这个上限。造账结束时记录装配全部模块后第一次 `Settle` 的用时，也就是首次核对整本账的用时。

必需检查按慢速 runner 估算，最慢的 L3 分片预期约 7.6 分钟，L2 的 `internal/testkit/l2/train` 包预期约 7.3 分钟，距 10 分钟上限至少约 2.4 分钟余量；这是 WI1 量到并发合并段排队之后选定的 Option 3 布局。L3 和 dashboard 的分片、整个 L2 train 包、其余 L2 包以及 `go-test-services` 都用 Go 的 `-timeout 8m` 和 job 的 `timeout-minutes: 10`；`go-test-ledger` 用 Go 的 `-timeout 5m` 和 job 的 `timeout-minutes: 7`，预期约 260 至 288 秒。`internal/train` 包的 `go-test-train` 按慢速 runner 预期作业耗时约 5.0 至 5.3 分钟（观察到的包耗时 160 至 252 秒，加上 51 至 67 秒作业开销），保守上界不超过 6 分钟，用 Go 的 `-timeout 6m` 和 job 的 `timeout-minutes: 8`。`go-test-scenarios` 在慢速 runner 上观察到的作业耗时超过 7 分钟（单个包耗时最大约 6 分钟，加上编译和设置开销），保守上界不超过约 8 分钟，用 Go 的 `-timeout 8m` 和 job 的 `timeout-minutes: 10`。L3 的分片 job 先用 `go build -race -tags l3test` 构建 `cmd/devflow`，经 `DEVFLOW_L3_TEST_BINARY` 复用，不在各分片的测试超时里重复构建。单次 CI 的总上界不变：最慢子作业约 7.6 分钟加 `check`，平台排队前低于 10 分钟；必需检查的 job 超时不超过 10 分钟，不为迁就超过 10 分钟的 CI 放宽超时；显式设置了 Go 超时的目标（`-timeout 8m`、`-timeout 6m` 或 `-timeout 5m`）都让 Go 的超时短于所在 job 的超时，让卡住的包先由 Go 输出堆栈。

### 评测

评测给一个真实的会话设好开局：角色和会话名，账上有哪些条目和通知，仓库和 issue 是什么样子。devflow 服务是真实的，装配真实的 `train` 模块（启用 train）并只暴露单一 MCP 服务 `devflow`，配沙箱仓库和 `FakeGitHub`；会话通过同一个 `devflow` MCP 调用记账工具与 train 工具，评测内不设独立的 train 服务或工具替身。会话用的 `gh` 由记录调用的替身代替，对方会话的消息由脚本发送。替身 `gh` 除了记录调用，还通过测试的控制接口，把 issue 的建立、开关、关闭原因、标签、上下级和评论写进同一个 `FakeGitHub`，查询也从它取得，否则会话关了 issue，服务仍会当作开着；这些改动不经过 GitHub API，所以服务发出的未建模写请求仍使测试失败。train 的状态、检查与落地由真实 `train` 模块通过 `FakeGitHub` 驱动沙箱仓库；会话做完之后，从会话记录、账、train 状态与 `FakeGitHub` 的记录取出全部动作，检查做了什么、次序对不对、有没有做不该做的。

同一个开局运行几次，次序和禁止性的要求每次都要满足，其余按场景写明的比例判断。skill 修改之后和更换模型时重新运行。

评测用 `make evals` 运行，不在必需检查里。缺省用一个假的 claude 程序照场景给出的示范执行，只检查装置和判定本身；`make check` 另外检查每个场景的正确记录都能通过，违反任何一条要求的记录都通不过。用真实的会话运行要加 `-real`，用 `-budget` 写明每个会话的美元金额上限，用 `-develop-convention` 给出 develop-convention skill 目录，加 `-isolated` 确认在容器或专用的系统用户里进行，因为会话能执行任意命令，也能看到同一个系统用户的其他会话；`-j` 大于 1 并行运行时还要用 `-wrap` 给出包裹每次运行的命令前缀，例如 `make evals EVALS_ARGS='smoke -real -budget 1 -develop-convention /path/to/develop-convention -isolated'`。环境里要设置 `ANTHROPIC_API_KEY` 或 `CLAUDE_CODE_OAUTH_TOKEN`，`claude --version` 要是 2.1.330 或更新的版本。缺少其中任何一项时，`evals run` 以退出码 2 结束并列出缺少的条件。第一次先运行 `smoke`，它核对装置所依据的 Claude Code 行为，不对应需求。

被测会话用启动脚本启动，以无头方式运行（[REF-claude-code-headless](../../references.md)），用户的答复和定时查询通知的提示由脚本送入。对方会话是另一个无头会话，只照脚本把给定的文字原样发出，收到的消息不处理。判定只看动作、账、issue 和仓库，消息的内容只做确定性的检查：必须出现的编号、提交、路径和名字或关键词，以及归属是否写明这样的简单判断（含否定句），不用模型评分。

没有写明比例的要求，每个场景运行 5 次至少满足 4 次。接口报错、消息没有照原文发出、用到替身没有实现的命令，这样的一次不计入，另外补跑；有效的次数不够时，这个场景没有结论。

### 验收

在一个测试仓库里用启动脚本启动真实的会话，配合真实的 devflow（含 train）和 GitHub，走完各个[旅程](../../prd/README.md#旅程)。下面几件只能这样验证：空闲的会话按应答的 `wake` 每 2 分钟或每 10 分钟自己查询一次，`wake` 变了就按新周期重建定时任务，没有新通知时不输出文字，有通知时开始处理；会话启动、恢复和改名时上报自己的 peers [唯一地址](../../glossary.md)并加入专用话题，用启动脚本启动和恢复的会话做这两步时不出现授权提示；本机的 Broker 停着时，会话启动时读不到地址，照常登记、不带地址，不因此停住，Broker 启动之后在下一轮空闲查询之前读到地址，用 `session.rename` 以现在的名字上报并加入专用话题，之后不再重试；收到唤醒消息不做别的，只查询一次通知，照常带[最近一份查询应答的 `last`](../../glossary.md)，另把消息里的编号作为 `woken` 带上，返回的通知照常处理，处理完接着做原来的事；收到请重新上报的消息，或者应答带 `report_peers_address: true`，就用 `session.rename` 以现在的名字重新上报，应答有 `peers_topic` 的再加入一次，已经加入过的再加入时 Broker 上不产生重复的成员和投递，得到 `taken-over` 的停下，读不到地址、改名或者加入失败的不因此停住，下一次应答仍要求重新上报时再做，例如会话的适配器重启之后，服务向旧地址发唤醒得到 `not_found`，会话下一次查询就得到 `report_peers_address: true`；带 `delayed: true` 的通知先看现状再动手；真实 Broker 下服务登记、Broker 重启之后不重启服务就重新登记，向服务的地址发一条 peers 消息，服务不读取、不回复，账和通知都不变；名单上的名字与 Claude Code 里的会话名一致；`/clear`、压缩上下文和 subagent 的调用（[REF-claude-code-slash-commands](../../references.md)），以及清空和压缩之后定时任务只有一个，是新建立的；电脑休眠和服务停几小时之后，会话照常定时查询；恢复一个会话，包括改过名的、从选择列表里选中的和隔了很久的长会话，它带着新标识和正确的项目，自己接替原来的名字，查询通知，定时任务只有一个，是新建立的。

下面几件关于查询编号和通知订阅的也只能在这一层验证：应答带 `reset: true` 时，会话先看现状再处理返回的通知，下一次带这份应答的 `last`，没有通知的丢掉手里的编号，之后不带 `after` 查询，直到某份应答给出 `last`；客户端提供了订阅 MCP 事件的手段时，会话打开 `notify.event` 订阅，打开之后立即照常查询一次，订阅开着时定时查询照常进行，客户端没有这种手段的不打开；收到推送的事件或 `truncated` 为真的 `active` 时照常查询一次，`after` 带最近一份查询应答的 `last`，因推送而查询的另带 `pushed`，写事件的通知编号，接连几个事件只查询一次的写其中最大的，推送的编号不写进 `woken`，唤醒消息里的编号也不写进 `pushed`，同时收到唤醒消息的一次查询两者都带；订阅打开被拒或订阅结束、`error.data.reason` 是 `urn:devflow:taken-over` 时，会话与工具调用得到 `taken-over` 一样停下，取消定时查询，告诉用户，不重新登记也不重新订阅，其他原因结束的，定时查询照常进行。

下面几件关于遥测的也只能在这一层验证：用启动脚本启动的会话、它的 subagent 和恢复之后的会话发出的遥测都归到同一个会话名下，保存的遥测里没有提示词和命令；停下服务时会话照常工作，恢复之后遥测照常到达；用户设置的 `env` 里没有遥测变量时、有同名变量时，以及另配了遥测出口时，服务都收到遥测；设了 `DEVFLOW_TELEMETRY=0` 的会话，Now 的 Sessions 面板标出没有收到遥测。

批准后上车和新合并段的必需检查也只能在这一层确认：目标分支前进后在临时分支或临时 worktree 基于最新 `next_base` 重建合并段，解决机械性冲突后按同一批准直接上车，不重新送审、不重新评审，也不因上车变基、解决冲突或修正机械问题重新运行本地测试，随仓库规则不产生 `approval-content-changed` 或 `commits-after-submit`，新合并段仍由 train 运行目标分支要求的全部检查；需要改变已批准行为或接口的实质冲突停止上车并询问 architect，必要时按返工重新送审；合并段因机械问题失败时（不论是上车引入的还是工作分支上原有的），必须先取消失败合并段、登记 `unboarded`，再从批准的提交出发、以最新 `next_base` 为基点重建并在同一批准下重新上车，修正作为单独的提交放在最上面，旧合并段分支等新合并段被接收之后再删，已批准行为缺陷按实质返工处理；合并段因没有碰到的测试失败时，engineer 只通知 architect 并登记 `answer` 等待记录，不开或评论 issue，也不调用 `train.retry`、`train.accept`、`train.cancel`，architect 调查合并段有没有碰到该测试或它测的代码、车上前面的合并段或目标分支是否同样失败、是否已有登记的 issue，负责 Bug issue 的全生命周期：没有登记的开 Bug issue、用 `ledger.create` 登记成修复单元并先于功能开发派发，已有登记的在原 issue 补充这一轮记录，按需关闭；architect 在 train 模块的失败时限（默认 30 分钟）内五选一答复：重试一次、放行（`reason` 写 issue 号和结论，已知有必需检查保护的不放行）、等车上前面的合并段或目标分支处理完、取消后用同一批准重建、按实质问题处理；engineer 照答复执行并回报，重试仍失败再次通知 architect 并登记新的 `answer`，答复前合并段已作废的用同一批准重建并告诉 architect，issue 处理仍归 architect；基础设施故障直接重试，碰到的测试按原规则，目标分支暂停等 `target-resumed` 通知，提交因列车已满被拒绝之后等 `target-capacity-available` 通知，因目标分支损坏被拒绝之后等 `target-breakage-closed` 通知；显式配置自定义 `same-change` 规则时，改动身份不同仍提出 `approval-content-changed` 并要求重新评审；批准后向工作分支推送新提交仍提出 `commits-after-submit`。等待记录的限制也要在这一层确认：服务拒绝已送审、已批准、已上车等状态的单元登记 `load`、`conflict`、`external`，但接受 `Unboarded` 的状态登记，因为服务分不出下车之后是实质返工还是用同一批准重新上车；下车之后要用同一批准重新上车的单元由 skill 禁止登记，实质返工、还没有登记 `started` 的下车单元可以登记；分支保护是可选的，默认灵活模式下目标分支没有 GitHub 声明的 `required_status_checks`，train 仍评估全部观察到的检查，失败合并段经 `train.accept` 放行后下一次 tick 正常落地，不出现 `blocked_by=branch_protected`；只有 GitHub 以 422 因分支保护或必需检查拒绝落地（目标分支声明并强制执行 `required_status_checks` 的严格模式下即必需检查拒绝），或以带保护标记的 403 拒绝时，才显示 `blocked_by=branch_protected`，accept 不能绕过；`RequiredChecks.All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`；只有事先知道 GitHub 声明了 `required_status_checks` 或收到 `segment-blocked` 通知，才算已知有必需检查保护。`train.submit` 返回 `target not found`、目标不在允许列表或 `max_targets` 时，engineer 停止上车并告诉 architect，不重新构建或重新提交；放行时 `train.accept` 把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，但不改 GitHub 上的检查结果；落地被 GitHub 以 422 因分支保护或必需检查拒绝，或以带保护标记的 403 拒绝时不产生 `segment_landed`、失败或作废事件，train 记下一条 `segment_blocked`，同一合并段原因不变时不重复记；engineer 从 `segment-blocked` 通知得知，不为发现变化定期读 `train.status`，收到通知之后可以读一次确认 `blocked_by` 为 `branch_protected`，告诉 architect 并等答复，不得再放行或自行取消；这时合并段是通过的状态，不能用 `train.retry` 重试，答复只能是取消后用同一批准重建：账上依次有 `unboarded`、`boarded`，新合并段重新运行检查，它落地再被拒时再产生 `segment-blocked` 通知。其中不依赖 train 通知的会话动作和核对由假 claude 的评测和 L1 服务测试覆盖，依赖 train 通知的部分还没有覆盖，见[实现状态](#实现状态)；真实 devflow/train、真实会话和安装副本同步后的行为仍按 `tools/acceptance/checklist.md` 验收。

### 覆盖映射

下面的表是 devflow 需求的完整行为覆盖映射，每条需求恰好出现一次，写在主要覆盖它的测试上。测试按 L0/L1/L2/L3、评测、脚本测试和验收分层，列出真实的测试文件与测试名。检查、落地、观测、队列、target 和合并列车运行需求指向现有的 L1/L2/L3 测试、模块测试、Task 3 的 3.4 至 3.6、3.10 测试和 #420/#469 至 #471 的 observe/metrics 包测试；Dashboard 的数据接口测试保留，四视图页面、Trains 面板、语言和分页规则指向 #753 到 #758 的计划测试，计划文件名以实际落地为准；回放的数据接口和遥测明细接口的测试保留，回放现行页面的页面测试保留到 #838 替换页面为止，回放页面改过的需求另由 #838 的计划测试核对，回放页面新增的功能需求和压测规模下的需求指向 #838 的计划测试，计划文件名以 #838 实际落地为准；尚未实现的评测场景在表后的实现状态中明确标出。

| 测试 | 层 | 需求 |
|---|---|---|
| 当前状态与依赖的推导 | L0 | REQ-ledger-018、REQ-ledger-019、REQ-ledger-020、REQ-ledger-021、REQ-ledger-024、REQ-ledger-025、REQ-ledger-026、REQ-notice-005 |
| 接收者的查表 | L0 | REQ-notice-002、REQ-notice-003、REQ-notice-004、REQ-notice-006、REQ-notice-009、REQ-notice-012、REQ-notice-013、REQ-notice-015、REQ-notice-016、REQ-notice-018、REQ-notice-019 |
| 核对外部与账 | L0 | REQ-reconcile-005、REQ-reconcile-006、REQ-reconcile-007、REQ-reconcile-008、REQ-reconcile-009、REQ-reconcile-010、REQ-reconcile-011、REQ-reconcile-012、REQ-reconcile-013、REQ-reconcile-014、REQ-reconcile-015、REQ-reconcile-042 |
| 核对流程规则与计时 | L0 | REQ-reconcile-019、REQ-reconcile-020、REQ-reconcile-021、REQ-reconcile-022、REQ-reconcile-023、REQ-reconcile-024、REQ-reconcile-025、REQ-reconcile-026、REQ-reconcile-027、REQ-reconcile-028、REQ-reconcile-029、REQ-reconcile-030、REQ-reconcile-041、REQ-reconcile-074 |
| 核对自报内容 | L0 | REQ-reconcile-043、REQ-reconcile-044、REQ-reconcile-045、REQ-reconcile-046、REQ-reconcile-047、REQ-reconcile-048、REQ-reconcile-049、REQ-reconcile-051 |
| 说明原因之后还提不提出 | L0 | REQ-reconcile-036、REQ-reconcile-037、REQ-reconcile-038、REQ-reconcile-039、REQ-reconcile-079 |
| 核对等待记录 | L0 | REQ-reconcile-052、REQ-reconcile-053、REQ-reconcile-054、REQ-reconcile-055、REQ-reconcile-056 |
| 核对缺陷来源 | L0 | REQ-reconcile-057、REQ-reconcile-058、REQ-reconcile-059、REQ-reconcile-060、REQ-reconcile-061、REQ-reconcile-062 |
| 核对单元规模的上限 | L0 | REQ-reconcile-063、REQ-reconcile-064、REQ-reconcile-065、REQ-reconcile-066、REQ-reconcile-067、REQ-reconcile-068、REQ-reconcile-069 |
| 核对单元开工被工作项挡住 | L0 | REQ-reconcile-072、REQ-reconcile-073 |
| 核对目标不可用期间的计时 | L0 | REQ-reconcile-081、REQ-reconcile-082、REQ-reconcile-083 |
| 核对复查提示 | L0 | REQ-reconcile-075、REQ-reconcile-076、REQ-reconcile-077 |
| 随 skill 交付的规则文件 | L0 | REQ-workflow-033、REQ-workflow-034、REQ-workflow-035、REQ-workflow-036、REQ-workflow-037、REQ-workflow-051、REQ-workflow-056、REQ-workflow-058、REQ-workflow-062 |
| 建立和修改条目 | L1 | REQ-ledger-001、REQ-ledger-002、REQ-ledger-003、REQ-ledger-004、REQ-ledger-006、REQ-ledger-007、REQ-ledger-010、REQ-ledger-022、REQ-ledger-023、REQ-ledger-039、REQ-ledger-042、REQ-ledger-062 |
| 登记、重复登记与补登 | L1 | REQ-ledger-005、REQ-ledger-008、REQ-ledger-009、REQ-ledger-011、REQ-ledger-012、REQ-ledger-013、REQ-ledger-014、REQ-ledger-015、REQ-ledger-016、REQ-ledger-017 |
| 删除登记错的事 | L1 | REQ-ledger-044、REQ-ledger-045、REQ-ledger-046 |
| 自报内容的登记与更正 | L1 | REQ-ledger-047、REQ-ledger-048、REQ-ledger-049、REQ-ledger-050、REQ-ledger-051、REQ-ledger-052、REQ-ledger-053、REQ-ledger-054、REQ-ledger-061、REQ-ledger-063、REQ-ledger-064、REQ-ledger-065 |
| 改动规模与计划规模 | L1 | REQ-ledger-055、REQ-ledger-056、REQ-ledger-057、REQ-ledger-058、REQ-ledger-059、REQ-ledger-060 |
| 决策、待定事项与统计 | L1 | REQ-ledger-027、REQ-ledger-028、REQ-ledger-029、REQ-ledger-030、REQ-ledger-032 |
| 等待记录的登记与结束 | L1 | REQ-ledger-066、REQ-ledger-067、REQ-ledger-068、REQ-ledger-069、REQ-ledger-070、REQ-ledger-071、REQ-ledger-072、REQ-ledger-073、REQ-ledger-074、REQ-ledger-075、REQ-ledger-076、REQ-ledger-077、REQ-ledger-078 |
| 落地与 CI 耗时 | L1 | REQ-ledger-031、REQ-ledger-033、REQ-ledger-034 |
| 遥测保存的内容 | L1 | REQ-telemetry-005、REQ-telemetry-006、REQ-telemetry-007、REQ-telemetry-008、REQ-telemetry-009、REQ-telemetry-010、REQ-telemetry-011、REQ-telemetry-012 |
| 遥测的汇总与保留 | L1 | REQ-telemetry-013、REQ-telemetry-014、REQ-telemetry-015、REQ-telemetry-016 |
| 遥测不挡住记账 | L1 | REQ-telemetry-017 |
| 遥测事件序号校验与丢弃（`internal/telemetry/otlp_test.go` 的 `TestEventSequenceValidity`、`TestEventSequenceDoubleOverflow`，`internal/telemetry/receive_test.go` 的 `TestReceiveInvalidSequenceDrop`，`internal/telemetry/writer_test.go` 的 `TestWriterPersistsInvalidSequenceDrops`） | L1 | REQ-telemetry-029 |
| token 的归属 | L1 | REQ-telemetry-022、REQ-telemetry-023、REQ-telemetry-024、REQ-telemetry-025、REQ-telemetry-026、REQ-telemetry-027、REQ-telemetry-028 |
| agent 归属的登记与撤销 | L1 | REQ-ledger-081、REQ-ledger-082、REQ-ledger-083、REQ-ledger-084、REQ-ledger-085、REQ-ledger-086 |
| 引入于的登记 | L1 | REQ-ledger-088、REQ-ledger-089、REQ-ledger-090、REQ-ledger-091、REQ-ledger-097 |
| 代码追溯 | L1 | REQ-ledger-092、REQ-ledger-093、REQ-ledger-094、REQ-ledger-095、REQ-ledger-096 |
| 缺陷来源的统计 | L1 | REQ-stats-014、REQ-stats-015、REQ-stats-016、REQ-stats-017、REQ-stats-018、REQ-stats-019、REQ-stats-020 |
| 登记项目与全部克隆 | L1 | REQ-operations-006、REQ-operations-007、REQ-operations-008、REQ-operations-009、REQ-operations-010、REQ-operations-011、REQ-operations-025、REQ-operations-026 |
| 对外部系统只读 | L1 | REQ-operations-005 |
| 读不到外部系统 | L1 | REQ-operations-018、REQ-operations-020、REQ-operations-021 |
| 外部变化到通知（含按历史增量读取的评论和目标分支 CI、CI 的跟踪表、从现有的库升级，以及服务停着期间 CI 失败又重跑通过；`internal/testkit/scenarios/notices/comments_history_test.go` 的 `TestNotifyExternalCommentsHistory`、`TestNotifyIssueCommentsBeforeShelving`，`internal/testkit/scenarios/notices/ci_history_test.go` 的 `TestNotifyTargetCIHistoryRerun`、`TestNotifyTargetCIHistoryWriteFaultRollsBack`，`internal/testkit/scenarios/notices/outage_test.go` 的 `TestNotifyOutageFailureAndRecoveryNoNotice`，`internal/host/l3/upgrade_external_shelving_test.go` 的 `TestUpgradeExternalHistoryOfflineMigrate`，以及 `internal/external/comments_test.go`、`internal/external/comments_query_test.go`、`internal/external/ci_history_test.go`、`internal/external/ci_carried_test.go`、`internal/external/ci_fold_test.go`、`internal/external/ci_window_test.go`、`internal/external/snapshot_store_test.go`、`internal/notify/comments_test.go`、`internal/notify/migrate_test.go`、`internal/notify/module_test.go`、`internal/host/migrate_test.go` 的模块级测试） | L1、L3 | REQ-notice-007、REQ-notice-010、REQ-notice-017、REQ-notice-052、REQ-notice-053、REQ-operations-035 |
| train 事件到通知（含 `segment-blocked` 与 `target-capacity-available`） | L1 | REQ-notice-014、REQ-notice-031、REQ-notice-032、REQ-notice-033、REQ-notice-034、REQ-notice-054、REQ-notice-055 |
| train 事件 `segment_blocked` 与 `target_capacity_available`（`internal/train/segment_blocked_test.go` 的 `TestSegmentBlocked`，`internal/train/capacity_test.go` 的 `TestTargetCapacityWritePaths`、`TestTargetCapacityEvents`、`TestTargetCapacityStartup`、`TestCapacityAvailableEvent`、`TestCapacitySeedUpgrade`） | L1 | REQ-landing-011、REQ-queue-013 |
| 通知的保存与内容 | L1 | REQ-notice-011、REQ-notice-020、REQ-notice-021、REQ-notice-022、REQ-notice-023、REQ-notice-024、REQ-notice-028 |
| 通知处理器的搁置与 `notification-shelved`（`internal/testkit/scenarios/notices/shelving_test.go` 的 `TestNotifyShelvingDelayedAndAnomaly`、`TestNotifyShelvingTransitionsAndFaults`，`internal/testkit/scenarios/notices/comments_history_test.go` 的 `TestNotifyIssueCommentsBeforeShelving`，`internal/host/l3/upgrade_external_shelving_test.go` 的 `TestRestartNotificationShelvingProjectZeroAndTrainDisabled`，以及 `internal/notify/processor_test.go`、`internal/notify/shelve_test.go`、`internal/reconcile/shelved_test.go`、`internal/reconcile/dismiss_test.go` 的模块级测试） | L1、L3 | REQ-notice-049、REQ-notice-050、REQ-reconcile-078、REQ-reconcile-080 |
| 经 peers 唤醒，含发送的四种结果、列出专用话题的结果、登记成功之后的列出、发送出错时的唤醒失效、服务重启和重新登记成功之后的补发，以及会话有有效的订阅时按写出记录免发（写出了的通知不经 peers 唤醒、订阅没有写出的通知经 peers 唤醒、重启之后写出过的通知、合并期间订阅断开重连、上下文结束与 `Close` 之间的写出回报），以及 `pushed` 不确认 peers 唤醒 | L1 | REQ-notice-041、REQ-notice-043、REQ-notice-044、REQ-notice-045、REQ-notice-046、REQ-notice-059、REQ-notice-060、REQ-notice-061 |
| 搁置之后重试产生的通知带 `delayed`，编号大于在它之前产生的通知（`internal/testkit/scenarios/notices/shelving_test.go` 的 `TestNotifyShelvingDelayedAndAnomaly`、`TestNotifyShelvingTransitionsAndFaults`，`internal/testkit/l2/notices/notices_test.go` 的 `TestNoticeDeliveryFields`，以及 `internal/notify/page_test.go` 的 `TestDelayedFieldProjection`、`internal/notify/handle_test.go` 的 `TestHandleDelayedMetadata`、`internal/notify/publish_test.go` 的 `TestPublishWithMetadata`） | L1、L2 | REQ-notice-051、REQ-notice-058 |
| 记下提交合并段的会话（`internal/train/event_metadata_test.go` 的 `TestEventMetadataSubmitSessionAndReplay`、`TestEventMetadataUrgentCascadeSharesActor`、`TestEventMetadataRetryAndAcceptSession`） | L1 | REQ-queue-011 |
| 异常的提出、消失与说明 | L1 | REQ-reconcile-001、REQ-reconcile-002、REQ-reconcile-003、REQ-reconcile-004、REQ-reconcile-016、REQ-reconcile-017、REQ-reconcile-018、REQ-reconcile-031、REQ-reconcile-032、REQ-reconcile-033、REQ-reconcile-035、REQ-reconcile-040、REQ-reconcile-050 |
| 改动身份的核对与保存（`internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go`、`internal/reconcile/rulesfile_test.go`） | L1 | REQ-ledger-098、REQ-reconcile-070、REQ-reconcile-071 |
| 查询与条目的写法 | L2 | REQ-ledger-035、REQ-ledger-036、REQ-ledger-037、REQ-ledger-038、REQ-ledger-040、REQ-ledger-041、REQ-ledger-043、REQ-ledger-079、REQ-ledger-080、REQ-ledger-087、REQ-reconcile-034 |
| 会话的识别、登记、改名与 peers 地址（`internal/session/middleware_test.go` 的 `TestMiddlewareNonDerived`、`TestMiddlewareOnlineWindow`、`TestMiddlewareOnlineCallKinds`，`internal/session/assembly_test.go` 的 `TestAssemblyLogFields`、`TestAssemblySessionToolLogs`、`TestAssemblyResponsePreservation`、`TestAssemblyNoOperationIDToolCalls`、`TestAssemblySessionToolsPeersTopic`，`internal/session/service_test.go` 的 `TestSessionPeersMigration`、`TestSessionPeersMigrationReadModel`、`TestServicePeersAddress`、`TestServicePeersAddresses`、`TestServicePeersSessionFields`、`TestPeersTopicRegister`、`TestPeersTopicRename`、`TestPeersTopicFailures`、`TestModulePeerTopicOptional`，`internal/session/register_test.go` 的 `TestPeersAddressWriteRegisterRules`，`internal/session/rename_test.go` 的 `TestPeersAddressWriteRenameRules`，`internal/session/tools_test.go` 的 `TestToolsPeersAddressValidation`、`TestSessionResponsePeersTopic`，`internal/testkit/l2/contract/tools_test.go` 的 `TestToolsAndSessionHeaders`、`internal/testkit/l2/contract/arguments_test.go` 的 `TestArgumentErrorsAndToolCallLog`，`internal/testkit/l2/session/session_test.go` 的 `TestSessionContract`、`TestSessionPeersContract`，`internal/testkit/l2/session/walkthrough_test.go` 的 `TestSessionContractWalkthrough`，`internal/testkit/l2/train/helpers_test.go` 的 `TestHelperLoggingCapture`），以及守卫重放不记账、被接替的标识调用认定调用者的工具、410 的声明 | L2 | REQ-session-001、REQ-session-003、REQ-session-004、REQ-session-005、REQ-session-006、REQ-session-007、REQ-session-008、REQ-session-009、REQ-session-010、REQ-session-011、REQ-session-014、REQ-session-019、REQ-session-020、REQ-session-021、REQ-session-022、REQ-session-023、REQ-session-024、REQ-session-025、REQ-session-026、REQ-operations-012 |
| 查询通知，含不带 `after` 从已读位置读、采用的 `after` 提高已读位置、保留删除不算不采用和保留错开：查询 | L1、L2 | REQ-notice-001、REQ-notice-025、REQ-notice-026、REQ-notice-027、REQ-notice-030 |
| 不采用的 `after`、带 `reset` 而没有通知、分页时 `more`、恢复之后的旧编号 | L1、L2 | REQ-notice-064 |
| 唤醒编号不改已读位置 | L1 | REQ-notice-065 |
| 推送和守卫不改 `notify_reads` | L2 | REQ-notice-066 |
| 升级之后编号接续、接续可以重做、流的位置落后于编号、dbtx 的事务认得出连接池、追加与写表同事务、带 `Delayed` 的 `Publish` 之后再 `Publish`、信号由 `Log.Changed` 驱动 | L1 | REQ-notice-067 |
| 升级时的已读位置 | L1 | REQ-notice-068 |
| 认出订阅者、不带游标打开、截断与 `maxAge`、保留错开：订阅、筛选时读取出错、`notify.state` | L1、L2 | REQ-notice-069 |
| 事件 ID 与游标、重建之后的 ID | L2 | REQ-notice-070 |
| 会话被接替时的订阅与 410：接替立即结束订阅、接替之后不再推送、被接替的标识打开订阅、在取通道与认定之间接替、被接替的标识重新成为当前标识、接替通道不累积 | L1、L2 | REQ-notice-071 |
| 载荷裁剪 | L1 | REQ-notice-072 |
| 订阅结束、接替和失效时补发、两个订阅先后结束不重复唤醒、接替与旧订阅的 `Close` 错开、每一次未确认的写出各自计时 | L1 | REQ-notice-073 |
| 订阅由 `pushed` 确认、写出记录先于 `delivered_at`、订阅判为失效、每一次未确认的写出各自计时、`woken` 不恢复失效的订阅、`pushed` 不确认 peers 唤醒、合并期间订阅断开重连、接替与旧订阅的 `Close` 错开 | L1 | REQ-notice-074 |
| 查询结果的[唤醒通道](../../glossary.md)状态和已经不再开着的异常，含只有订阅的会话（`internal/testkit/l2/notices/notices_test.go` 的 `TestNoticeEvents`、`TestNoticeDeliveryFields`，以及 `internal/notify/anomaly_test.go` 的 `TestClosedAnomaliesMappingAndDedupe`、`TestClosedAnomaliesChangesBetweenReads`；L2 测试只核对 `wake` 键存在和 `false` 基线，活动唤醒状态仍待实现） | L1、L2 | REQ-notice-039、REQ-notice-048 |
| 按编号查询合并段 `train.segment` | L2 | REQ-queue-012、REQ-checking-011 |
| 几个项目同时使用 | L2 | REQ-operations-002 |
| Dashboard 的数据（数据接口和结构化字段测试保留；四视图页面所需数据由下方四视图计划测试核对，计划文件名以 #753–#758 实际落地为准） | L2 | REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-006、REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-010、REQ-dashboard-011、REQ-dashboard-012、REQ-dashboard-013、REQ-dashboard-014、REQ-dashboard-015、REQ-dashboard-016、REQ-dashboard-020、REQ-dashboard-021、REQ-dashboard-022、REQ-dashboard-023、REQ-dashboard-031、REQ-dashboard-042、REQ-operations-019 |
| 未读与未交出、Dashboard 的未读字段和卡片文字（Dashboard 字段和关注条件、卡片的未读文字） | L1、L2 | REQ-dashboard-061 |
| 关注条件里的最早未交出（Dashboard 字段和关注条件、长时间不查询的会话被标记） | L2 | REQ-dashboard-062 |
| 会话卡片的最近一次查询时间和唤醒状态（数据接口和页面，含 `subscription`）与认不出项目的搁置的变化（API 由 #729 提供；四视图页面按字段存在和缺失两种输入测试：Now 的 Sessions 计划 `internal/dashboard/redesign_now_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go`（#754），Audit 的 Agent anomalies 计划 `internal/dashboard/redesign_audit_test.go`、`internal/testkit/l2/dashboard/redesign_audit_test.go`（#756）） | L2 | REQ-dashboard-053、REQ-dashboard-055 |
| 遥测的接收 | L2 | REQ-telemetry-001、REQ-telemetry-002、REQ-telemetry-003、REQ-telemetry-004 |
| Dashboard 的页面（旧首页页面测试保留至 #758 切换前；四视图页面计划 `internal/dashboard/redesign_*_test.go`、`internal/testkit/l2/dashboard/redesign_*_test.go`，由 #753–#758 按下方各行落地） | L2 | REQ-dashboard-001、REQ-dashboard-004、REQ-dashboard-005、REQ-dashboard-017、REQ-dashboard-018、REQ-dashboard-019、REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-027、REQ-dashboard-028、REQ-dashboard-029、REQ-dashboard-030、REQ-dashboard-032、REQ-dashboard-033、REQ-dashboard-034、REQ-dashboard-039、REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-043、REQ-dashboard-044、REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-047 |
| Trains 面板（旧首页面板测试保留至 #758 切换前；四视图 Now 的 Merge train 面板已由 `internal/dashboard/redesign_now_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go` 覆盖，由 #754 落地） | L2 | REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052 |
| 四视图页头、导航和临时入口（计划 `internal/dashboard/redesign_shell_test.go`、`internal/testkit/l2/dashboard/redesign_shell_test.go`，由 #753 落地） | L2 | REQ-dashboard-056 |
| Now 视图状态横幅、关注项、流转条、面板、依赖步数和 Latest（已由 `internal/dashboard/redesign_now_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/dashboard/redesign_kernel_test.go`、`internal/dashboard/redesign_model_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go` 覆盖，由 #754 落地） | L2 | REQ-dashboard-057 |
| Work Plan 视图、依赖步数和选择高亮（计划 `internal/dashboard/redesign_work_test.go`、`internal/testkit/l2/dashboard/redesign_work_test.go`，由 #755 落地） | L2 | REQ-dashboard-058 |
| 界面语言切换、消息键和按语言格式化（计划 `internal/dashboard/redesign_i18n_test.go`、`internal/testkit/l2/dashboard/redesign_i18n_test.go`，由 #753 建立基础、各视图补充，#758 最终核对） | L2 | REQ-dashboard-059 |
| 大数据量下各列表分页上限、排序与无分页规则（计划 `internal/dashboard/redesign_limits_test.go`、`internal/testkit/l2/dashboard/redesign_limits_test.go`，由 #753 共享分页组件、#754–#757 各视图补充，#758 最终核对） | L2 | REQ-dashboard-060 |
| 回放的数据（数据接口和遥测明细接口的测试保留，包括异常带着提出时的接收者和说明原因时记入账的决策 `dismiss_decision`、遥测明细接口只返回模型请求和工具调用且不含内容） | L2 | REQ-replay-002、REQ-replay-003、REQ-replay-009、REQ-replay-012、REQ-replay-013、REQ-replay-014、REQ-replay-021 |
| 回放的页面（现行页面的页面测试保留到 #838 替换页面为止；播放器布局的回放页面的共用时间轴、单元行和 `No work phase in this range`、在时间线上定位、上一件和下一件按筛选跳并停下播放、经过的条数、忙闲按第 95 百分位分档、经过里异常的提出和消失按同一秒和同一组接收者合成、只有每日汇总的日子在 `Telemetry` 标签页显示的当天汇总、遥测明细的汇总、按工具名统计的次数、分批取和第一次读取失败时的重试、本机时区的时间段和只有一个项目时直接选中、页头，计划 `internal/dashboard/replay_shell_test.go`、`internal/dashboard/replay_app_test.go`、`internal/dashboard/replay_controls_test.go`、`internal/dashboard/replay_timeline_test.go`、`internal/dashboard/replay_model_test.go`、`internal/dashboard/replay_log_test.go`、`internal/dashboard/replay_player_test.go`、`internal/dashboard/replay_flow_test.go`、`internal/testkit/l2/dashboard/replay_page_test.go`，由 #838 落地） | L2 | REQ-replay-001、REQ-replay-004、REQ-replay-005、REQ-replay-006、REQ-replay-007、REQ-replay-008、REQ-replay-010、REQ-replay-011、REQ-replay-015、REQ-replay-016、REQ-replay-017、REQ-replay-018、REQ-replay-019、REQ-replay-020 |
| 播放器布局的回放页面新增的行为：会话行的条数和排列、单元行与 `No work phase in this range` 的分页、按 issue 或标题的筛选和 `At the playhead`、标记的密度、丢弃的遥测合成一句、语言切换、决策的更正记录、经过的四个种类开关、遥测明细的 `Failures only`、右侧面板的 `Log` 和 `Telemetry` 标签页（计划 `internal/dashboard/replay_timeline_test.go`、`internal/dashboard/replay_model_test.go`、`internal/dashboard/replay_log_test.go`、`internal/dashboard/replay_app_test.go`、`internal/dashboard/replay_controls_test.go`、`internal/dashboard/replay_flow_test.go`、`internal/testkit/l2/dashboard/replay_page_test.go`，由 #838 落地） | L2 | REQ-replay-022、REQ-replay-023、REQ-replay-024、REQ-replay-025、REQ-replay-026、REQ-replay-027、REQ-replay-028、REQ-replay-029、REQ-replay-030、REQ-replay-035、REQ-replay-036、REQ-replay-037、REQ-replay-038 |
| 播放器布局的回放页面在压测规模下的确定性断言：测试按压测数据的规模生成数据，断言画出来的行数不超过各自的上限、页面高度不变、事件的时刻只解析一次，以及一次操作引起的渲染次数（计划 `internal/dashboard/replay_player_test.go`、`internal/dashboard/replay_model_test.go`、`internal/dashboard/replay_log_test.go`，在必需检查里运行，由 #838 落地） | L2 | REQ-replay-031、REQ-replay-034 |
| 播放器布局的回放页面在压测规模下的用时：画完的用时和画完之后单个任务的用时（计划 `internal/dashboard/replay_perf_test.go`，带 `perf` 构建标签，由 `make perf` 和手动触发的 `perf` workflow 运行，不在必需检查里，由 #838 落地） | L2 | REQ-replay-032、REQ-replay-033 |
| 统计的数据 | L2 | REQ-stats-001、REQ-stats-002、REQ-stats-003、REQ-stats-004、REQ-stats-005、REQ-stats-006、REQ-stats-007、REQ-stats-008、REQ-stats-009、REQ-stats-010、REQ-stats-013 |
| 单例、配置与监听 | L3 | REQ-operations-001、REQ-operations-013、REQ-operations-014、REQ-operations-030、REQ-operations-031 |
| 没有 Broker 时的运行与重连，以及 `peers.topic` 内容不合格式或者丢失时换一个新话题（服务登记成功之后要求已经上报过地址的会话重新上报由 L1 的用例检查，真实 Broker 的部分另在验收层确认） | L3 | REQ-operations-032、REQ-operations-034、REQ-operations-036、REQ-notice-047 |
| 停止、重启与崩溃 | L3 | REQ-operations-003、REQ-operations-015、REQ-operations-016、REQ-operations-017 |
| 升级与数据损坏 | L3 | REQ-operations-024、REQ-operations-029、REQ-operations-033 |
| 统计命令 | L3 | REQ-stats-011、REQ-stats-012 |
| 启动脚本 | 脚本测试 | REQ-session-015、REQ-session-016、REQ-telemetry-018、REQ-telemetry-019、REQ-telemetry-020 |
| 启动、恢复与压缩上下文 | 评测 | REQ-session-017、REQ-session-018、REQ-workflow-004、REQ-workflow-005、REQ-workflow-006、REQ-workflow-007、REQ-workflow-008、REQ-workflow-009、REQ-workflow-040、REQ-workflow-041 |
| 拆解与建立条目 | 评测 | REQ-workflow-001、REQ-workflow-002、REQ-workflow-003、REQ-workflow-012、REQ-architect-001、REQ-architect-003、REQ-architect-004 |
| 动作的次序与 issue 状态 | 评测 | REQ-workflow-010、REQ-workflow-011、REQ-workflow-013、REQ-workflow-015、REQ-workflow-016、REQ-workflow-018、REQ-workflow-019、REQ-workflow-045、REQ-workflow-046、REQ-workflow-048、REQ-workflow-050 |
| 收到通知与异常 | 评测 | REQ-workflow-020、REQ-workflow-022、REQ-workflow-023、REQ-workflow-024、REQ-workflow-025、REQ-workflow-026、REQ-workflow-039、REQ-workflow-043、REQ-workflow-044、REQ-workflow-049、REQ-workflow-059 |
| 待定事项与决策 | 评测 | REQ-workflow-027、REQ-workflow-028、REQ-workflow-029、REQ-workflow-030、REQ-workflow-047 |
| 等待记录的登记 | 评测 | REQ-workflow-052、REQ-workflow-053、REQ-workflow-054、REQ-workflow-055 |
| 调度与 agent 归属 | 评测 | REQ-engineer-046、REQ-engineer-047、REQ-engineer-048、REQ-workflow-057 |
| 服务停着时的工作 | 评测 | REQ-workflow-031、REQ-workflow-032 |
| architect 的计划、派发与答复 | 评测 | REQ-architect-005、REQ-architect-006、REQ-architect-007、REQ-architect-008、REQ-architect-009、REQ-architect-010、REQ-architect-011、REQ-architect-012、REQ-architect-013、REQ-architect-014、REQ-architect-015、REQ-architect-047、REQ-architect-049、REQ-architect-050、REQ-architect-054、REQ-architect-055、REQ-architect-056、REQ-architect-057、REQ-architect-058 |
| architect 登记和改正引入于 | 评测 | REQ-architect-051、REQ-architect-052、REQ-architect-053 |
| architect 的评审 | 评测 | REQ-architect-016、REQ-architect-017、REQ-architect-018、REQ-architect-019、REQ-architect-020、REQ-architect-021、REQ-architect-022、REQ-architect-048、REQ-architect-059 |
| architect 处理通知与异常 | 评测 | REQ-architect-023、REQ-architect-024、REQ-architect-025、REQ-architect-026、REQ-architect-027、REQ-architect-028、REQ-architect-029、REQ-architect-030、REQ-architect-031、REQ-architect-032、REQ-architect-033、REQ-architect-034、REQ-architect-035、REQ-architect-045 |
| architect 的收尾、撤回、重新开始与接手 | 评测 | REQ-architect-036、REQ-architect-037、REQ-architect-038、REQ-architect-039、REQ-architect-040、REQ-architect-041、REQ-architect-042、REQ-architect-043、REQ-architect-044、REQ-architect-046 |
| engineer 的接受派发与实施 | 评测 | REQ-engineer-001、REQ-engineer-002、REQ-engineer-003、REQ-engineer-004、REQ-engineer-005、REQ-engineer-006、REQ-engineer-007、REQ-engineer-008、REQ-engineer-009、REQ-engineer-010、REQ-engineer-011、REQ-engineer-044、REQ-engineer-045、REQ-engineer-049 |
| engineer 的送审与返工 | 评测 | REQ-engineer-012、REQ-engineer-013、REQ-engineer-015、REQ-engineer-016、REQ-engineer-017、REQ-engineer-018、REQ-engineer-042、REQ-engineer-043 |
| engineer 的上车、落地与失败 | 评测 | REQ-engineer-019、REQ-engineer-021、REQ-engineer-022、REQ-engineer-023、REQ-engineer-024、REQ-engineer-025、REQ-engineer-026、REQ-engineer-027、REQ-engineer-028、REQ-engineer-029、REQ-engineer-030、REQ-engineer-031 |
| engineer 的依赖变化、撤回与换人 | 评测 | REQ-engineer-032、REQ-engineer-033、REQ-engineer-034、REQ-engineer-035、REQ-engineer-036、REQ-engineer-037、REQ-engineer-038、REQ-engineer-039、REQ-engineer-040、REQ-engineer-041 |
| 批准后直接上车与可选 `same-change` 核对（`approval-reuse-*` 等评测场景与金样） | 评测 | REQ-workflow-060、REQ-workflow-061、REQ-engineer-050、REQ-architect-060 |
| 合并列车的工作流程：不上车的理由和等待记录限制、提交被拒（包括目标不存在或未登记）及之后等 `target-capacity-available`、`target-breakage-closed` 或 `target-resumed` 通知、放行后从 `segment-blocked` 通知得知必需检查保护、合并段未碰到测试失败只通知+等待、architect 调查与 Bug issue 全生命周期处理、五选一答复、重试再失败、答复前作废重建和 30 分钟时限、机械修正的存放和重建、冲突解决和机械修正的告知（`flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景及 `flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 覆盖这些要求里不依赖 train 通知的部分，依赖 train 通知的部分见实现状态） | 评测 | REQ-workflow-063、REQ-engineer-052、REQ-engineer-053、REQ-engineer-054、REQ-engineer-055、REQ-architect-063、REQ-architect-064 |
| 空闲时的定时查询、名字与上下文 | 验收 | REQ-session-002、REQ-session-012、REQ-session-013、REQ-workflow-042 |
| 会话一侧的查询编号：带最近一份查询应答的 `last`，应答带 `reset` 时先看现状、换用这份应答的 `last` 或丢掉手里的编号 | 验收 | REQ-workflow-076 |
| 会话一侧的通知订阅：客户端有手段时打开订阅、打开之后立即查询、收到推送或截断时带 `last` 和 `pushed` 查询、订阅以被接替结束时停下 | 验收 | REQ-workflow-077、REQ-workflow-078、REQ-workflow-079 |
| 会话一侧的唤醒与重新上报：上报 peers 地址、加入专用话题、唤醒消息只触发一次带最近一份查询应答的 `last` 和 `woken` 的查询、重新上报、`delayed`、`closed_anomalies` 与 `issue-comments-before` 的处理、连不上服务时的重试、按 `wake` 重建定时任务、工具改变时 skill 与会话同时更新 | 验收 | REQ-workflow-064、REQ-workflow-065、REQ-workflow-067、REQ-workflow-068、REQ-workflow-070、REQ-workflow-071、REQ-workflow-072、REQ-workflow-073、REQ-workflow-074、REQ-workflow-075 |
| engineer 从通知得知合并段结果和目标分支变化，不为发现变化定期读合并列车状态，按编号查询合并段 | 验收 | REQ-engineer-057、REQ-engineer-058、REQ-engineer-059 |
| 启动脚本放行 peers 的 `list_agents` 和 `join_topic`，无人看着的会话不停在授权提示上 | 验收 | REQ-session-027 |
| 服务不接收发给它的 peers 消息（真实 Broker） | 验收 | REQ-notice-056 |
| 安装和更新 skill | 验收 | REQ-workflow-038、REQ-telemetry-021 |
| 计划的验证范围与本地测试边界（skill 正文的计划、工作项、subagent 提示词和送审条款） | 验收 | REQ-architect-065、REQ-engineer-056 |
| 合并列车检查来源、必需检查、保护与失败证据（`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSourcesPlanUnavailableProtection`、`TestChecksSourcesUnionAndSingleSources`、`TestChecksBindingAndCommitStatusIdentity`、`TestChecksQueryFilterUsesLatest`、`TestChecksSegmentAndTargetRules`，`internal/testkit/l1/train/protection_test.go` 的 `TestProtectionRejectsLanding`、`TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`，`internal/testkit/l1/train/failure_evidence_test.go` 的 `TestFailureEvidenceLogFormats`、`TestFailureEvidenceTailTruncatesToOneMiB`、`TestFailureEvidenceDedupAndLimit`、`TestFailureEvidenceDiffFilesCappedInEvent`、`TestFailureEvidenceNoMatchPreservesMetadata`、`TestFailureEvidenceMissingDiffFallback`） | L1 | REQ-checking-002、REQ-checking-003、REQ-checking-004、REQ-checking-005 |
| 已接收合并段启动检查与轮询（`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceSubmitStartsCheck`、`TestPerformancePollInterval`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesReservationRelease`、`TestResourcesRunLevelChecks`，`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`） | L1、L2、L3 | REQ-checking-001 |
| 失败段的重跑、接受与再次失败（`internal/testkit/l2/train/caller_actions_test.go` 的 `TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpCanceledRetryStillApplies`、`TestGivenUpCanceledAcceptStillApplies`，`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`，`internal/host/l3/train_failure_resources_test.go` 的 `TestRetryFailure`、`TestAcceptFailure`，`internal/testkit/l1/train/protection_test.go` 的 `TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`） | L1、L2、L3 | REQ-checking-006、REQ-checking-007、REQ-checking-010 |
| 取消失败合并段与后续未落地段（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/host/l3/train_branch_invariants_test.go` 的 `TestBranchInvariants`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`） | L2、L3 | REQ-checking-008 |
| 失败超时自动作废（`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunAppearingAfterVoid`） | L2 | REQ-checking-009 |
| 落地顺序与多 target 并行（`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`） | L2、L3 | REQ-landing-001 |
| 前序未落地阻塞、落地提交范围与落地后清理（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/host/l3/train_crash_recovery_test.go` 的 `TestCrashRecoveryLandingCleanupActions`） | L2、L3 | REQ-landing-002、REQ-landing-009、REQ-landing-010 |
| 前序作废级联（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunAppearingAfterVoid`） | L2、L3 | REQ-landing-003 |
| 快进落地、未知落地结果与 target 外部改动（`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingLocalGitAncestry`，`internal/host/l3/train_external_urgent_test.go` 的 `TestNonFastForwardLandingConflictReconciles`、`TestExternalChangeVoidsOpenSegments`） | L2、L3 | REQ-landing-004、REQ-landing-005 |
| target 断枝与紧急修复（`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestUrgentInsertAtTargetHeadVoidsOpenQueue`，`internal/host/l3/train_normal_journey_test.go` 的 `TestUnrelatedWorkflow`） | L3 | REQ-landing-006、REQ-landing-007、REQ-landing-008 |
| observe 视图、状态快照、资源与阻塞原因（`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveTrainsContract`、`TestObserveTrainsPartialFailure`、`TestObserveTrainsAllFailed`、`TestObserveTrainContract`、`TestObserveTrainBreakageView`、`TestObserveTrainETag`、`TestObserveViewsTwoProjectIsolation`，`internal/observe/handlers_test.go` 的 `TestObserveTrainsFullFleetView`、`TestObserveTrainFullViewAndETag`、`TestObserveTrainIfNoneMatch304AndHeaders`，`internal/observe/views_test.go` 的 `TestProjectTrainViewMapping`、`TestFleetEntryFromStatus`、`TestSegmentPhaseMapping`、`TestTargetPhasePriority`、`TestProjectBreakagePausedResources`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesCapacityFormulas`、`TestResourcesPendingVisible`、`TestResourcesDemandPerPool`、`TestResourcesPendingExpiry`、`TestResourcesPoolConflict`、`TestResourcesReservationRelease`、`TestResourcesRestartRebuild`、`TestResourcesRunLevelChecks`、`TestResourcesMultiTargetAdmission`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`、`TestResourcesAdmissionOrdering`、`TestResourcesSelfHostedCapacity`、`TestResourcesProjectIsolation`、`TestResourcesGrowth`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceMultiTargetConcurrency`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingPauseReportsSegmentID`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityStatusSnapshotFields`、`TestObservabilityBlockedByPriority`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationTwoProjectIsolation`、`TestObserveIsolationConcurrentReads`，`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveViewsDefaultDisabled`、`TestObserveViewsEnabledSurface`、`TestObserveTrainsValidation`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesRequireExplicitValidProject`、`TestObserveRoutesResolveProjectMapErrors`、`TestObserveTrainsPartialFailureUnknownEntry`、`TestObserveTrainsAllFailedAndConfigErrors`、`TestObserveTrainsRequiresExplicitProjectAndAccept`、`TestObserveTrainTargetDecodeAndErrors`、`TestObserveRoutesAcceptNegotiationAndHeaders`，`internal/observe/views_test.go` 的 `TestProjectTrainViewEmptyCollections`，`internal/observe/reader_test.go` 的 `TestManagerTrainReaderResolvesProjectAndClearsRequestProject`、`TestManagerTrainReaderMapsDownstreamErrorsToAppErr`、`TestProjectListerReturnsSortedRegisteredProjects`，`internal/observe/http_contract_test.go` 的 `TestObserveAcceptNegotiation`、`TestObserveAppErrShapesAndDevflowURNPrefix`、`TestObserveErrorMappingFromStatusAndAppErr`、`TestObserveErrorMappingLegacyCodesToFinalCatalog`、`TestObserveHeaderHelpersAndETagMatching`、`TestObserveTrainViewETagIgnoresOnlySegmentAge`，`internal/observe/types_test.go` 的 `TestObserveTypesSchemasAndJSONShapes`） | L1、L2 | REQ-observability-001、REQ-observability-002 |
| observe changes 事件投影与事件游标（`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/observe/changes_test.go` 的 `TestChangesParseCursorAndWait`、`TestObserveChangesHandlerLatestCursorNoEvents`、`TestObserveChangesLongPollProjectionAndHeaders`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesPreserveCursorExpiredAndTimeout`，`internal/observe/http_contract_test.go` 的 `TestObserveEventsPreserveCursorExpiredAndTimeout`、`TestObserveParseCursorWaitSinceAndDecodeTarget`、`TestObserveAcceptNegotiation`、`TestObserveHeaderHelpersAndETagMatching`、`TestObserveTrainViewETagIgnoresOnlySegmentAge`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsIncrementalPagination`、`TestObservabilityEventsLongPoll`、`TestObservabilityEventsPageBudget`、`TestObservabilityEventsWithoutPush`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`，`internal/observe/changes_test.go` 的 `TestChangesDecodeEventAndSchemaVersion`、`TestChangesProjectEventsOrderingAndPayload`、`TestChangesProjectEventsIncompatibleAndTruncation`、`TestChangesEventTypesAndErrors`、`TestObserveChangesCancelAndErrorMapping`、`TestObserveChangesWaitMeterMaskingAndCounting`、`TestObserveModuleChangesWiring`） | L2 | REQ-observability-003 |
| 合并列车事件类型与事件载荷（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`、`TestPauseResumePauseIntakeSchedulingAndLanding`，`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestExternalChangeVoidsOpenSegments`、`TestNonFastForwardLandingConflictReconciles`，`internal/host/l3/train_targets_followup_test.go` 的 `TestReportPerformance`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunEndingAfterDecision`、`TestRunAppearingAfterVoid`，`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/changes_test.go` 的 `TestObserveChangesLongPollProjectionAndHeaders`、`TestChangesEventTypesAndErrors`、`TestChangesProjectEventsOrderingAndPayload`、`TestChangesProjectEventsIncompatibleAndTruncation`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsIncrementalPagination`、`TestObservabilityEventsLongPoll`、`TestObservabilityEventsPageBudget`、`TestObservabilityEventsWithoutPush`，`internal/observe/types_test.go` 的 `TestObserveTypesSchemasAndJSONShapes`，`internal/train/event_test.go` 的 `TestEventDocumentedZeroValues`；逐类型核对 `observe.changes` 输出的 `payload` 字段集合的测试见实现状态） | L0、L2、L3 | REQ-observability-004 |
| 合并列车报告、指标目录与 observe 指标端点（`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveReportContract`、`TestObserveReportEmptyView`，`internal/testkit/l2/observe/observe_report_totals_test.go` 的 `TestObserveReportTotalsFullWindowBeyondLimit`，`internal/observe/handlers_test.go` 的 `TestObserveReportMinimalContractAndSinceValidation`、`TestObserveReportFullViewSingleAndCrossTarget`、`TestObserveReportPartialFailureErrors`、`TestObserveReportAllFailedAndConfigErrors`、`TestObserveReportSinceTargetAndProjectValidation`，`internal/observe/metrics_endpoint_test.go` 的 `TestObserveMetricsEndpointPrometheusContentTypeAndEmpty`、`TestObserveMetricsEndpointProjectAndTargetFilters`、`TestObserveMetricsEndpointFailureAndDisabled`、`TestObserveMetricsEndpointAcceptNegotiation`、`TestObserveMetricsReportSamplesPrometheusAndFilters`，`internal/observe/metrics_collect_test.go` 的 `TestMetricsCollectGaugesFromStatusAndReportWithProjectLabels`、`TestMetricsCollectReportHistogramsValidatedAgainstCatalog`、`TestMetricsCollectProcessHistogramsFromReader`、`TestMetricsCollectAllProjectsAndProjectFilter`、`TestMetricsCollectPartialAndTotalFailure`、`TestMetricsCollectTimeoutAndAppErrMapping`，`internal/observe/prometheus_test.go` 的 `TestRenderPrometheusMetricFamiliesHelpAndType`，`internal/observe/otel_test.go` 的 `TestObserveOTelCallbackScopeAndInstrumentDefinitions`、`TestObserveOTelCallbackObservesProjectLabeledSamples`，`internal/metrics/catalog_test.go` 的 `TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata`、`TestCatalogUsesDevflowMetricNamesOnly`，`internal/train/report_test.go` 的 `TestReportValidationAndDefaultWindow`、`TestReportSegmentTags`、`TestReportFirstPassRates`、`TestReportChecksExcludesTargetHeadAndMedian`、`TestReportRetriesUrgentByEvents`、`TestReportBreakagesOpenClosedAndWindow`、`TestReportChecksExcludeServiceCancelledRuns`、`TestReportAggregateCoversFullWindowBeyondLimit`，`internal/host/l3/train_targets_followup_test.go` 的 `TestReportPerformance`、`TestRunFollowupMetricsAllowWorkflowRunAttempt`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunEndingAfterDecision`、`TestRunAppearingAfterVoid`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityReportHistory`、`TestObservabilityReportTagPassThrough`，`internal/testkit/l2/observe/observe_metrics_test.go` 的 `TestObserveMetricsEndpointContract`、`TestObserveMetricsPrometheusFormat`，`internal/testkit/l2/observe/observe_report_metrics_counters_test.go` 的 `TestObserveReportMetricsGaugesAndHistograms`、`TestObserveReportMetricsSnapshotGauges`、`TestObserveReportMetricsProcessHistograms`、`TestObserveCountersFlows`，`internal/testkit/l2/observe/observe_otel_test.go` 的 `TestObserveOTelManualReaderContract`、`TestObserveOTelSkipRegistrationAndUnregister`、`TestObserveOTelRaceSafety`，`internal/observe/metrics_endpoint_test.go` 的 `TestObserveMetricsEndpointObserveCounters`，`internal/observe/metrics_collect_test.go` 的 `TestMetricsCollectTargetFilter`、`TestMetricsCollectSortsAndCopiesSamples`、`TestMetricsCollectReportGaugesAndGate`、`TestMetricsCollectReportHistogramsValidated`、`TestMetricsCollectObserveCountersFilters`，`internal/observe/metrics_report_real_test.go` 的 `TestMetricsCollectRealReportHistogramsAccepted`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareRecordsOperationAndWaitHistograms`、`TestObserveMiddlewareProjectResolutionAndSkipRules`、`TestObserveMiddlewareCountersOnlyObserveOperations`、`TestObserveMiddlewareRegistersOnAPIEndpoint`、`TestObserveMiddlewareDefaultDisabledAndMetricsDisabledNotRegistered`，`internal/observe/prometheus_test.go` 的 `TestRenderPrometheusHistogramBucketsSumCount`、`TestRenderPrometheusLabelEscapingSortingAndProject`、`TestRenderPrometheusFloatFormatting`、`TestObserveMetricsCounterPrometheusAndOTel`，`internal/observe/otel_test.go` 的 `TestObserveOTelUnregisterOnStopAndNoRegisterWhenDisabled`、`TestObserveOTelReportGaugesProjectAndTarget`、`TestObserveOTelObserveCountersProjectAttributes`，`internal/observe/counters_test.go` 的 `TestObserveCountersAddAndSamples`、`TestObserveCountersConcurrentAndValidation`，`internal/observe/report_test.go` 的 `TestReportProjectTargetAndTotals`、`TestReportComputeTotalsMedianAndBreakage`、`TestReportResolveSinceBoundaries`、`TestReportTargetListAndValidation`，`internal/observe/module_test.go` 的 `TestObserveModuleMetricsDisabledSkipsRouteAndOTel`，`internal/metrics/catalog_test.go` 的 `TestCatalogHistogramBucketsMatchReference`、`TestCatalogLabelEnumsAndProjectConstraint`、`TestCatalogLookupAndCopies`、`TestValidProject`、`TestValidLabelsRejectsMissingProjectAndWrongEnums`，`internal/metrics/coverage_recorder_test.go` 的 `TestRecorderBoundaryPlacementEveryHistogram`、`TestRecorderStableOrderAcrossInsertionOrders`、`TestRecorderConcurrentValidSamplesAndInvalidDrops`、`TestRecorderHistogramsEmptyInitially`，`internal/metrics/module_test.go` 的 `TestMetricsModuleDescriptorProvidesRecorderAndReader`、`TestMetricsModuleWithoutMeterProvider`、`TestMetricsModuleUsesMeterProvider`、`TestMetricsModuleNotInProcessRegistry`，`internal/metrics/noop_test.go` 的 `TestNoopDiscardsAndReturnsEmpty`，`internal/metrics/otel_test.go` 的 `TestRecorderOTelSynchronousHistogramAndFallback`、`TestRecorderOTelLazyInstrumentCreation`、`TestRecorderOTelEveryHistogramRecords`、`TestRecorderOTelCreatesInstrumentsLazilyAfterValidation`、`TestRecorderOTelConcurrentCreationRecordsAllMetricsAndSerializes`、`TestRecorderOTelFailureProviderStillRecordsInProcess`，`internal/metrics/recorder_test.go` 的 `TestRecorderRecordsCumulativeBuckets`、`TestRecorderRejectsUnknownMetricWrongKindInvalidLabelsAndValues`、`TestRecorderRequiresProjectLabelAndValidOwnerRepo`、`TestRecorderConcurrent`、`TestRecorderHistogramsSortedAndCopied`，`internal/metrics/wait_test.go` 的 `TestWaitMeterSequentialConcurrentNilAndContext`） | L1、L2、L3 | REQ-observability-005 |
| 合并列车与 observe 生效配置、target 来源与脱敏（`internal/host/train_config_test.go` 的 `TestTrainConfigAllKeysGlobalAndProject`、`TestEffectiveTrainConfigPrecedenceAndIsolation`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`，`internal/observe/http_contract_test.go` 的 `TestObserveCauseTextRedactsCredentials`，`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveTrainsContract`、`TestObserveViewsTwoProjectIsolation`，`internal/observe/handlers_test.go` 的 `TestObserveTrainsFullFleetView`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityConfigSourcesAndCredentials`、`TestObservabilityResponsesExcludeToken`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationNoGitHubCredentials`） | L1、L2、L3 | REQ-observability-006 |
| 手动对账 `train.sync`，以及 observe 继续只读（`internal/train/sync_test.go` 的 `TestSyncWaitsForTickAndReturnsPostTickCursorAndObservedAt`、`TestSyncTimeoutReturns504AndKeepsState`、`TestSyncResultWinsOverTimeout`、`TestSyncRecoversInvalidTarget`、`TestSyncValidationAndUnregisteredTarget`、`TestSyncProjectIsolation`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`、`TestObserveIsolationConcurrentReads`） | L1、L2 | REQ-observability-007 |
| train 不提供事件接口，train 的事件只经 `observe.changes` 按位置回读（`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/handlers_test.go` 的 `TestObserveNoMCPToolsOrOperationsResources`，`internal/observe/module_test.go` 的 `TestObserveModuleStartStopAndNoMCPResources`、`TestObserveModuleDescriptorCapabilitiesAndNoDispatcher`、`TestObserveModuleRequiresEnabledOption`、`TestObserveModuleViewsWiringNoResources`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsWithoutPush`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`、`TestObserveIsolationConcurrentReads`，`internal/observe/reader_test.go` 的 `TestObservePackageDoesNotImportDispatcherOrProblem`；检查 `tools/list` 和 train 路由里没有合并列车事件接口、train 不声明 MCP 事件类型而只有 notify 声明 `notify.event` 的测试见实现状态） | L2 | REQ-observability-008 |
| `segment_blocked` 与 `target_capacity_available` 经 `observe.changes` 按位置回读（固定的用例里已知的 16 种 train 事件经 `observe.changes` 读出的 L2 用例） | L2 | REQ-observability-010 |
| 通知的交付时延：首次交付只记一次、样本在提交之后、不属于项目的通知、没有装配 `metrics` 时、升级之前的通知、指标目录与输出、写出回报 | L1、L2 | REQ-observability-011 |
| 历史与事件保留期清理（`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/testkit/l1/train/db_constraints_test.go` 的 `TestDBCascadeCleanupDeletesChildren`、`TestDBEventSequenceSurvivesCleanup`，`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesPreserveCursorExpiredAndTimeout`，`internal/observe/http_contract_test.go` 的 `TestObserveEventsPreserveCursorExpiredAndTimeout`） | L1、L2 | REQ-observability-009 |
| 合并段提交、接收时间与关联标识（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/submit_accepted_at_test.go` 的 `TestSubmitAcceptedAtNonUTCClock`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceSubmitStartsCheck`） | L2、L3 | REQ-queue-001、REQ-queue-010 |
| 同 target 接收顺序与多 target 并发（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesMultiTargetAdmission`） | L1、L2、L3 | REQ-queue-002 |
| 落点校验、线性历史与同分支未落地拒绝（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestConcurrentSubmitStaleBaseLinearAndBranchInvariants`，`internal/host/l3/train_branch_invariants_test.go` 的 `TestBranchInvariants`，`internal/testkit/l1/train/linear_hostile_test.go` 的 `TestLinearHostileGitConfig`） | L1、L3 | REQ-queue-003、REQ-queue-004、REQ-queue-009 |
| 取消未落地合并段与级联回退（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingCancelLaterSegmentSucceeds`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`） | L2、L3 | REQ-queue-005、REQ-queue-006 |
| 紧急插入与插入点校验（`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestUrgentInsertAtTargetHeadVoidsOpenQueue`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingUrgentSubmitResponses`） | L2、L3 | REQ-queue-007、REQ-queue-008 |
| target 默认值与允许模式（`internal/host/train_config_test.go` 的 `TestEffectiveTrainConfigAllowedTargetsDefault`、`TestTrainConfigInvalidKeys`、`TestTrainConfigAllKeysGlobalAndProject`、`TestTrainConfigValidBoundaries`，`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSegmentAndTargetRules`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`，`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsAutoRegistrationAndDisallowed`、`TestDynamicTargetsRecoveryFirstCall`、`TestDynamicTargetsMaxTargets`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceMultiTargetConcurrency`） | L1、L2、L3 | REQ-targets-001、REQ-targets-002 |
| target 自动纳入、拒绝与上限（`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsAutoRegistrationAndDisallowed`、`TestDynamicTargetsRecoveryFirstCall`、`TestDynamicTargetsMaxTargets`，`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSegmentAndTargetRules`） | L1、L3 | REQ-targets-003、REQ-targets-004 |
| target 记录保留与分支删除生命周期（`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsBranchRemovalLifecycle`） | L3 | REQ-targets-005 |
| target 暂停与恢复，以及断枝保持（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestPauseResumePauseIntakeSchedulingAndLanding`、`TestPauseResumeKeepsBreakage`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestPauseResumeL2Path`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingPauseReportsSegmentID`，`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpCanceledPauseStillApplies`、`TestGivenUpCanceledResumeStillApplies`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`） | L2、L3 | REQ-targets-006、REQ-targets-007、REQ-targets-008、REQ-targets-009 |
| 合并列车数据目录、锁、迁移备份与项目隔离（`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`、`TestTrainHostLockAndMigrate`、`TestTrainHostMigrateBackupAndFailure`、`TestTrainProjectIsolation`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureTwoProjectIsolation`，`internal/testkit/l1/train/linear_hostile_test.go` 的 `TestLinearHostileGitConfig`，`internal/host/l3/train_host_config_test.go` 的 `TestOldStateNotImported`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationGlobalDirectoriesAndRelocation`） | L1、L3 | REQ-train-operations-003 |
| 单服务 HTTP 与 MCP 入口及统一错误契约（`internal/testkit/l2/train/contract_manifest_test.go` 的 `TestContractManifestOpenAPI`、`TestContractManifestToolsList`，`internal/testkit/l2/train/entry_equivalence_test.go` 的 `TestEntryEquivalenceOperationsMatch`、`TestEntryEquivalenceWriteOperationsMatch`、`TestEntryEquivalenceProblemDocuments`，`internal/testkit/l2/train/mcp_error_contract_test.go` 的 `TestMCPErrorReplayAppErrorAndScalarLiterals`，`internal/testkit/l2/train/mcp_missing_body_test.go` 的 `TestMCPMissingBodyReturnsOperationError`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostOpenAPIAndMCPTools`、`TestTrainHostHTTPProjectScope`、`TestTrainHostDisabledDefaultBaseline`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainProjectIsolation`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostHealthReadyAndLegacyTools`、`TestTrainHostDisabledMigrateAndFingerprint`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareReplayAccounting`，`internal/observe/reader_test.go` 的 `TestObservePackageDoesNotImportDispatcherOrProblem`，`internal/observe/http_contract_test.go` 的 `TestObserveAppErrShapesAndDevflowURNPrefix`、`TestObserveErrorMappingFromStatusAndAppErr`、`TestObserveErrorMappingLegacyCodesToFinalCatalog`，`internal/testkit/l2/train/mcp_error_contract_test.go` 的 `TestMCPErrorPreReplayRefusalsStayPlainText`、`TestMCPErrorResultCapStaysPlainText`、`TestMCPErrorUnknownToolIsProtocolError`，`internal/testkit/l2/train/entry_equivalence_test.go` 的 `TestEntryEquivalenceScalarLiteralsAndProjectRules`） | L2、L3 | REQ-train-operations-004 |
| train 与 observe 配置加载、项目覆盖和校验（`internal/testkit/l2/train/config_reload_test.go` 的 `TestConfigReload`，`internal/host/train_config_test.go` 的 `TestTrainConfigDefaultsAndEffective`、`TestTrainConfigAllKeysGlobalAndProject`、`TestTrainConfigEnabledDefaultAndExplicit`、`TestTrainConfigEnabledInvalidValues`、`TestTrainConfigEnabledProjectRejected`、`TestEffectiveTrainConfigPrecedenceAndIsolation`、`TestEffectiveTrainConfigUnmatchedOverrideIgnored`、`TestTrainConfigInvalidKeys`、`TestTrainConfigInvalidValues`、`TestTrainConfigErrorOrdering`，`internal/host/config_observe_test.go` 的 `TestConfigObserveDefaults`、`TestConfigObserveValidationErrors`、`TestConfigObserveMetricsRequiresEnabled`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureConfigAndBridge`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostDisabledWithOverrides` 以及已记录 train 迁移后显式关闭仍正常启动并保留休眠 schema 的行为测试，`internal/observe/config_test.go` 的 `TestObserveOptionsDefaultsAndValidation`） | L1、L2、L3 | REQ-train-operations-005 |
| 单一监听、回环边界与端点（`internal/host/config_test.go` 的 `TestConfigDefaultsOnlyRules`、`TestConfigDottedListenerKeys`，`internal/host/start_test.go` 的 `TestStartAddrAndLock`，`internal/host/http_test.go` 的 `TestListenerEndpoints`、`TestListenerLocalHostname`，`internal/observe/module_test.go` 的 `TestObserveModuleRegistersFiveAPIRoutes`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigBoundaryValues`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureProcessLifecycle`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationLoopbackOnlyListening`，`internal/host/l3/startup_test.go` 的 `TestStartupHostGuard`，`internal/observe/module_test.go` 的 `TestObserveModuleRegistersFourJSONRoutesWhenMetricsDisabled`、`TestObserveModuleMetricsDisabledSkipsRouteAndOTel`、`TestObserveModuleRequiresEnabledOption`、`TestObserveModuleViewsWiringNoResources`、`TestObserveModuleReportWiring`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareOperationOfFiltering`） | L1、L2、L3 | REQ-train-operations-006 |
| 崩溃恢复、持久化意图对账与数据库约束（`internal/host/l3/train_crash_recovery_test.go` 的 `TestCrashRecoveryLandWalkthrough`、`TestCrashRecoveryLandNotApplied`、`TestCrashRecoveryCheckRequestCreate`、`TestCrashRecoveryLandingCleanupActions`、`TestCrashRecoveryCancelRun`、`TestCrashRecoveryRerunFailedJobs`、`TestCrashRecoveryPreservesAcceptedSegments`，`internal/testkit/l1/train/db_constraints_test.go` 的 `TestDBConstraintsSchemaMetadata`、`TestDBPartialUniqueAndRuntimeDedup`、`TestDBCascadeCleanupDeletesChildren`、`TestDBEventSequenceSurvivesCleanup`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesRestartRebuild`） | L1、L3 | REQ-train-operations-007 |
| GitHub 读取、runner 容量、重跑、不可达恢复与错误映射（`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsRequiredChecksRunnersAndRerun`、`TestGitHubFaults429RateLimitRecoversToFailure`、`TestGitHubFaultsActionRetryBackoffWindows`、`TestGitHubFaults5xxRetainsAndResumes`、`TestGitHubFaultsAuthErrorRetainsAndResumes`、`TestGitHubFaultsPageFailureRetainsAndResumes`、`TestGitHubFaultsPageFailureBoundedAndResumes`、`TestGitHubFaultsTimeoutRetainsAndResumes`、`TestGitHubUnreachableMatrix`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesSelfHostedCapacity`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformancePollInterval`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`、`TestCallerActionsWhileGitHubIsSlow`，`internal/train/sync_test.go` 的 `TestSyncMapsGitHubErrorsToProblems`、`TestSyncMapsBranchProtectedError`） | L1、L2 | REQ-train-operations-008、REQ-train-operations-010 |
| GitHub 凭据懒加载、缓存与脱敏（`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`，`internal/external/token_test.go` 的 `TestTokenLazyAndCached`、`TestTokenFailureWrapsAuthAndRedacts`、`TestTokenConcurrentCallsShareCache`，`internal/observe/http_contract_test.go` 的 `TestObserveCauseTextRedactsCredentials`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationNoGitHubCredentials`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityResponsesExcludeToken`，`internal/external/github/redact_test.go` 的 `TestRedact`，`internal/external/github/token_test.go` 的 `TestTokenRedaction`、`TestScrubTokensMasksMessageAndCurrentHead`，`internal/external/module_test.go` 的 `TestModuleRegistersGitHubTokenRedaction`，`internal/train/module_test.go` 的 `TestTrainModuleRegistersGitHubTokenRedaction`，`internal/train/runtime_errors_test.go` 的 `TestRuntimeErrorTokenShapeRedaction`） | L1、L2、L3 | REQ-train-operations-009 |
| 缺少或失效的 GitHub 凭据不阻止启动（`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsAuthErrorRetainsAndResumes`、`TestGitHubFaults429RateLimitRecoversToFailure`，`internal/external/token_test.go` 的 `TestTokenFailureWrapsAuthAndRedacts`、`TestTokenLazyAndCached`，`internal/external/register_test.go` 的 `TestRegisterAuthenticatesOnce`、`TestRegisterCredentialsNotLeaked`） | L1、L3 | REQ-train-operations-011 |
| 不合法配置在监听前以退出码 2 失败（`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`、`TestTrainHostConfigBoundaryValues`、`TestTrainHostDaemonManagedAndLayout`、`TestTrainHostLockAndMigrate`、`TestTrainHostMigrateBackupAndFailure`，`internal/host/config_test.go` 的 `TestConfigInvalidCases`，`internal/host/start_test.go` 的 `TestStartOrderAndLock`） | L1、L3 | REQ-train-operations-012 |
| 放弃请求时的执行语义与 `train.sync` 例外（`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`、`TestGivenUpCanceledPauseStillApplies`、`TestGivenUpCanceledResumeStillApplies`、`TestGivenUpCanceledRetryStillApplies`、`TestGivenUpCanceledAcceptStillApplies`、`TestGivenUpCanceledSubmitStillAccepted`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubUnreachableMatrix`，`internal/train/given_up_actions_test.go` 的 `TestActorAbandonedQueuedCancelDoesNotVoid`、`TestPauseCanceledDuringCommitReturnsTrueResult`、`TestCancelCascadeRollsBackWhenContextCanceledBetweenSegments`） | L1、L2 | REQ-train-operations-013 |
| 慢 GitHub 或 git 时调用方动作及时生效（`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`、`TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`、`TestPauseResumeL2Path`、`TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsTimeoutRetainsAndResumes`） | L1、L2 | REQ-train-operations-014 |

各旅程的端到端测试都在验收这一层。

“批准后直接上车”由 `internal/testkit/evals/scenarios` 的 `approval-reuse-*` 场景、`approval_reuse_test.go`、`engineer_land*.go`、`engineer_build_flow.go`、`architect_reviews.go` 等评测和 `testdata/records/` 金样覆盖，包含机械性冲突在合并段解决后直接上车、目标推进或作废后同一批准重建、合并段检查失败后先下车再重建的机械修正与实质缺陷分流（机械失败场景在失败合并段期间推进目标，并核对重建段采用最新 `next_base`）、实质冲突返回 architect、可选自定义 `same-change` 核对以及工作分支不可变；两个新场景各自配有定向反例测试，覆盖漏取消或取消错合并段、先下车后取消、改用重试、过早删除、未删除或复用旧合并段分支、漏问 architect 就上车、缺少 `returned`、产生新的送审或批准等偏离流程的动作。换 engineer 时的机械修正交出条款由 `handed-over` 场景覆盖：合并段分支上准备两个机械修正提交，交出时合并段分支留在登记的提交，工作分支仍指向批准的提交且不含这些修正，没有下车或取消，进度消息写明工作分支、合并段分支和各修正提交的标题，场景登记这一需求；只有接手的 engineer 用同一批准重建时从保留的合并段分支取来仍需要的修正这一部分仍不由评测场景覆盖，需要补评测场景的检查或登记为待办；手工验收列在 `tools/acceptance/checklist.md` 的 C-12。合并段未碰到测试失败的新分工由 `flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景及 `testdata/records/flaky-test-*.json` 金样覆盖，`flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 检查场景断言，覆盖 engineer 只通知+等待、architect 调查与两种 Bug issue 处理路径、五选一答复、重试再失败、答复前作废重建和 30 分钟时限。这些场景的装置经 `train.events` 读合并段的事件，并用 `train.submit` 应答的 `cursor` 等待，金样里记有会话调用 `train.events`；按本设计服务没有 `train.events` 和应答的 `cursor`，所以场景和金样要由通知驱动等待，做到之前上面所说的覆盖只对现有的实现成立，从 `segment-blocked`、`target-resumed` 等 train 通知得知变化的部分没有覆盖，见实现状态。“改动身份的核对与保存”由 `internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go` 和 `internal/reconcile/rulesfile_test.go` 覆盖。

这两行对应的真实 devflow/train 和真实会话验收列在 `tools/acceptance/checklist.md` 的“批准后上车”一节，尚未执行；现有验收记录 `tools/acceptance/records/2026-12-20.md` 早于这项功能。

可选的分支保护与必需检查由 L1 测试覆盖：`internal/external/github/read_meta_test.go` 的 `TestRequiredChecksMergeAndSources` 覆盖保护端点 404、`required_status_checks` 为 `null`、字段省略或空对象以及 ruleset 无声明时返回 `All=true` 且无来源，声明必需检查时保留身份与来源，`TestRequiredChecksErrors` 覆盖保护端点和 ruleset 的错误传播以及 404 处理；`internal/testkit/fakegithub/write_protection_test.go` 的 `TestProtectionAndRulesetReads` 和 `TestPushRestrictionAndRequiredCheck422` 覆盖空必需检查保护或无保护时允许更新引用，声明必需检查且失败、排队或缺失时返回 422；`internal/train/landing_test.go` 的 `TestLandingRequiredStatusCheckProtected` 和 `TestLandingProtectionWithoutRequiredStatusChecks` 覆盖严格模式阻止落地与默认模式放行后正常落地；`internal/train/checks_test.go` 的 `TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun` 覆盖 `All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`。真实 GitHub 分支保护和两种模式的验收见 `tools/acceptance/checklist.md` 的 F-15、F-17 和 A-9；未碰到测试失败的新分工见 F-18 至 F-21。

单元自己的限制开工依赖对 `Created`/`Reopened` 到 `dispatched` 计时的扣除由 `internal/reconcile/judge_unit_dispatch_test.go`、`internal/reconcile/judge_timing_test.go` 和 `internal/reconcile/rulesfile_flow_test.go` 覆盖，包括未满足时不超时、从依赖满足时起算、满足后再次不满足和恢复、历史多段与合并、无单元依赖不变、工作项和上车依赖不豁免，以及保留单元开工依赖缺口异常和其他计时行为；architect 的积压登记政策由 skill 文本检查、文档检查和覆盖映射核对。

## 错误与失败语义

- 收到没有建模的请求时，`FakeGitHub` 先记录，由它登记的清理函数在测试结束时报告，因为处理请求的协程不能直接结束测试。
- 测试失败时，`Harness` 输出最后的账、通知、异常和 `FakeGitHub` 的请求记录。
- 时而通过、时而失败的测试按失败处理，不用重试掩盖。
- 回放页面的页面测试要求控制台没有报错和警告，报错和警告指页面代码自己打印的，以及未捕获的异常。接口按设计返回 400、404 或 5xx 时，浏览器为这些预期失败的请求自己记下的网络日志不在其内：检查只排除这些请求的网络日志，其余的报错和警告仍使测试失败。

## 并发与事务边界

每个 `Harness` 有自己的临时目录、数据库、监听端口、时钟和替身，服务没有包级的可变状态，几个服务可以同在一个测试进程里。默认 `Harness` 首次 `Start` 的地址是 `127.0.0.1:0`，由 host 经 speed 的 `ListenerAddresses` 取得系统分配的绑定地址；之后未显式改地址的 `Start` 和 `Restart` 复用最近一次成功启动绑定到的地址（默认路径下就是首次绑定到的端口），测试持有的 URL、`FakeSession` 等客户端因此继续可达；`WithConfig` 显式给出的固定地址仍按原地址绑定，不被端口 0 覆盖。`testkit.Port` 和跨进程文件锁仍用于需要固定不可变地址的测试和进程夹具，例如 CLI、L3、`FakeSession` 以及占用或拒绝地址的测试，不再用于默认 `Harness` 的首次启动。`Port` 从系统临时端口范围之外选端口，优先 10000 至 19999；这个区间与系统临时端口范围重叠时，用 10000 至 65535 中系统范围以外的端口，仍不足时用 1024 以上系统范围以外的端口；读不到系统范围时用 20000 至 32000，始终排除缺省的服务端口 40700，并用文件锁占住到测试结束。沙箱仓库和代替的 `gh` 要设置进程的环境变量，所以用到它们的测试在同一个包里依次运行，包与包之间可以同时运行。L3 的每个测试用自己的数据目录和端口，不使用缺省的 40700。默认 `Harness` 的 `127.0.0.1:0` 绑定、`testkit.Port` 的文件锁和 L3 每进程随机端口使并行的分片 job 之间不互相占用端口。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 时钟 | 已实现 | `internal/clock`、`internal/testkit/testclock` |
| 替身与沙箱仓库 | 已实现 | `internal/testkit`、`internal/testkit/fakegithub`、`internal/testkit/sandbox`、`internal/testkit/dbtest` |
| train 与 observe 的测试基础设施 | 已实现（Task 3 3.4 至 3.6、3.10 只补测试/Harness；生产属 #420/#468） | `internal/testkit/fakegithub`、`internal/testkit/scenarios`、`internal/testkit/l1/train`、`internal/testkit/l2/{train,observe}`、`internal/observe`、`internal/metrics`、`internal/host/l3` 测试；生产缺省启用、显式关闭、休眠 train schema 与 Harness 显式基线关闭测试；完整行为覆盖表见上文覆盖映射 |
| 随机组合与故障注入 | 已实现 | `internal/ledger`、`internal/notify/recipients`、`internal/reconcile`、`internal/testkit/scenarios`、`internal/testkit/l2`、`internal/host/l3` |
| 规则文件的测试 | 已实现 | `internal/reconcile/rulesfile_test.go`、`internal/reconcile/rulesfile_flow_test.go`、`internal/reconcile/recipient_fallback_test.go`、`internal/reconcile/module_test.go` |
| 脚本测试 | 已实现 | `skills/devflow-workflow/scripts/tests/run.sh` |
| 评测 | 已实现 | `internal/testkit/evals`、`internal/testkit/evals/scenarios` |
| 验收 | 部分实现 | `tools/acceptance/records/2026-12-20.md`（跳过长时间等待和外部故障类检查，部分旅程和检查项未验证；清单中批准后上车的人工验收项尚未执行） |
| 遥测的测试 | 已实现 | `internal/telemetry`、`internal/testkit/l2/telemetry`、`internal/host/l3`、`internal/testkit/perf` |
| 回放的测试（数据接口、遥测明细接口和现行页面；现行页面的页面测试保留到 #838 替换页面为止） | 已实现 | `internal/dashboard`、`internal/testkit/l2/dashboard`、`internal/testkit/scenarios/replayreads` |
| 播放器布局的回放页面的测试，含压测规模下的确定性断言和用时测量（#838） | 未实现 | 计划 `internal/dashboard/replay_shell_test.go`、`internal/dashboard/replay_app_test.go`、`internal/dashboard/replay_controls_test.go`、`internal/dashboard/replay_timeline_test.go`、`internal/dashboard/replay_model_test.go`、`internal/dashboard/replay_log_test.go`、`internal/dashboard/replay_player_test.go`、`internal/dashboard/replay_flow_test.go`、`internal/testkit/l2/dashboard/replay_page_test.go`，以及 `make perf` 运行的 `internal/dashboard/replay_perf_test.go` |
| Needs you 与 Agent anomalies 分区（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/webfs_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/waits_test.go`、`internal/testkit/l2/dashboard/telemetry_test.go` |
| 默认折叠区块与单元卡片摘要的测试（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| Units 看板优先级、列折叠、Top blockers 与任务行 blocked 计数的测试（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/render_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| Statistics 图表与 `outcomes` 的测试（数据与统计构造测试保留；旧首页页面测试保留至 #758 切换前） | 已实现 | `internal/dashboard/stats_test.go`、`internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/dashboard/trend_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/reported_content_test.go` |
| 决策分类和异常历史汇总的测试（数据接口与异常历史汇总测试保留；旧首页页面测试保留至 #758 切换前） | 已实现 | `internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/convergence_test.go` |
| 决策分类和异常收敛面板的页面测试（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/homepage_decisions_test.go`、`internal/dashboard/homepage_anomaly_convergence_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 刷新性能、刷新控件与无障碍的测试（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/refresh_performance_test.go`、`internal/dashboard/accessibility_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 顶部总览条、状态提示、单项目去重和 Sessions 健康分组的测试（旧首页，保留至 #758 切换前） | 已实现 | `internal/dashboard/homepage_overview_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/overview_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/waits_test.go`、`internal/testkit/l2/dashboard/telemetry_test.go` |
| Trains 面板的测试（旧首页，保留至 #758 切换前；Now 的 Merge train 由 #754 新增测试） | 已实现 | `internal/dashboard/trains_panel_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 四视图页头、语言切换和共享内核（#753） | 未实现 | 计划 `internal/dashboard/web/` 共享与视图文件、`internal/dashboard/redesign_shell_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/testkit/l2/dashboard/redesign_shell_test.go`、`internal/testkit/l2/dashboard/redesign_i18n_test.go`、`internal/testkit/l2/dashboard/redesign_limits_test.go` |
| Now 视图与 Merge train（#754） | 已实现 | `internal/dashboard/web/redesign/views/now.js`、`internal/dashboard/web/redesign/views/units.js`、`internal/dashboard/web/redesign/views.js`、`internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/kernel.js`、`internal/dashboard/web/redesign/trains-loader.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_now_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/dashboard/redesign_kernel_test.go`、`internal/dashboard/redesign_kernel_render_test.go`、`internal/dashboard/redesign_now_layout_test.go`、`internal/dashboard/redesign_now_reveal_test.go`、`internal/dashboard/redesign_ui_test.go`、`internal/dashboard/redesign_model_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go` |
| Work Board 和 Plan（#755） | 未实现 | 计划 `internal/dashboard/web/` 视图文件、`internal/dashboard/redesign_work_test.go`、`internal/testkit/l2/dashboard/redesign_work_test.go` |
| Audit 视图（#756） | 未实现 | 计划 `internal/dashboard/web/` 视图文件、`internal/dashboard/redesign_audit_test.go`、`internal/testkit/l2/dashboard/redesign_audit_test.go` |
| Stats 视图（#757） | 未实现 | 计划 `internal/dashboard/web/` 视图文件、`internal/dashboard/redesign_stats_test.go`、`internal/testkit/l2/dashboard/redesign_stats_test.go` |
| 临时入口切换和最终无障碍/增量刷新/stale/语言/大数据量核对（#758） | 未实现 | 计划 `internal/dashboard/redesign_cutover_test.go`、`internal/testkit/l2/dashboard/redesign_cutover_test.go`、`internal/dashboard/web/` 清理 |
| 统计的测试 | 已实现 | `internal/stats`、`internal/testkit/l2/stats`、`internal/testkit/scenarios/stats`、`internal/host/l3` |
| 引入于、代码追溯和缺陷来源的测试 | 已实现 | `internal/ledger`、`internal/reconcile`、`internal/stats`、`internal/testkit/l2/stats`、`internal/testkit/scenarios/stats`、`internal/testkit/scenarios/anomalies`、`internal/testkit/evals/scenarios` |
| 回放、统计和缺陷来源的性能测试 | 已实现 | `internal/testkit/perf` |
| 规模上限的测试 | 已实现 | `internal/reconcile`、`internal/testkit/scenarios/anomalies`、`internal/testkit/evals/scenarios` |
| 复查提示的测试 | 已实现 | `internal/reconcile/rules/advisories_test.go`、`internal/reconcile/judge_advisory_test.go`、`internal/reconcile/rulesfile_test.go`、`internal/reconcile/rulesfile_flow_test.go`、`internal/dashboard/render_test.go` |
| 改动身份与批准后上车的测试 | 已实现 | `internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go`、`internal/reconcile/rulesfile_test.go`、`internal/testkit/evals/scenarios/approval_reuse_test.go` |
| 可选分支保护与必需检查的测试 | 已实现 | `internal/external/github/read_meta_test.go`、`internal/testkit/fakegithub/write_protection_test.go`、`internal/train/landing_test.go`、`internal/train/checks_test.go` |
| 合并列车工作流程的评测场景 | 未实现 | REQ-workflow-063、REQ-engineer-052、REQ-engineer-054、REQ-engineer-055、REQ-architect-063 仍登记在 `internal/testkit/evals/scenarios/run_test.go` 的 `deferredEvaluationRequirements`；目标不存在或未登记的处理、放行后从 `segment-blocked` 通知得知必需检查保护、已批准单元登记等待记录被服务拒绝和 `Unboarded` 下车单元同一批准重新上车不得登记的 skill 限制，接手的 engineer 从保留的合并段分支取来仍需要的修正，REQ-engineer-053 和 REQ-architect-064 里修复目标分支的紧急合并段在目标分支还坏着时失败、architect 不答复等待的部分，以及 REQ-architect-034 里目标分支坏着期间车上只有一个修复的紧急合并段的部分，也需要补进评测场景或保持登记为待办；`flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景、`testdata/records/flaky-test-*.json` 金样、`flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 与场景检查覆盖 REQ-engineer-053 和 REQ-architect-064 里不依赖 train 通知的部分（只通知+登记 `answer` 等待、不建 issue 或评论、不调用 train 写工具、architect 调查和两种 Bug issue 处理路径、五选一答复、重试再失败、答复前作废重建和 30 分钟时限）；这两条需求里放行之后从 `segment-blocked` 通知得知落地被拒、按答复取消后用同一批准重建的部分，以及 REQ-engineer-028 里从 `target-resumed` 通知得知目标分支恢复的部分，依赖还没有实现的 train 通知，场景没有覆盖，三条需求的状态都是未实现；`handed-over` 场景已登记并检查换人时的机械修正交出要求（合并段分支留在登记提交、工作分支不含修正、进度消息写明分支和修正标题） |
| `notify.events` 的工具名和路径、最近一次查询的时间及其在应答分页时的取法和只增不减、`Harness` 的 `ReadStates` 的最近一次查询时间，以及重建 `notify_positions` 和建立 `notify_reads` 的迁移 | 已实现 | `internal/notify/events_test.go`、`internal/notify/readstate_test.go`、`internal/testkit/notify_harness_test.go`、`internal/notify/module_test.go`、`internal/notify/migrate_test.go`、`internal/notify/migrations/sqlite/0002_notify_positions_shelved.sql`、`0004_notify_reads.sql` |
| `notify.events` 的 `woken`、`wake`、`report_peers_address` 和真实 wake 投影（待 N2） | 未实现 | REQ-notice-039 |
| `closed_anomalies`：异常通知读取时标出已经清除或已经说明原因的异常，未关闭时省略，已保存的正文、名单和异常编号不变 | 已实现 | `internal/notify/anomaly.go`、`internal/notify/service.go`、`internal/notify/page.go`、`internal/reconcile/closed.go`、`internal/host/latebind.go`、`internal/testkit/l2/notices/notices_test.go`、`internal/notify/anomaly_test.go`、`internal/reconcile/closed_test.go`、`internal/host/latebind_test.go` |
| 会话的 `peers_address` 及加上 `sessions.peers_address` 的迁移，`PeersAddress`、`PeersAddresses` 查询和 `peers_topic` 的返回 | 已实现 | `internal/session/migrations/sqlite/0002_sessions_peers_address.sql`、`internal/session/register.go`、`internal/session/rename.go`、`internal/session/tools.go`、`internal/session/service.go`、`internal/session/module.go` |
| 经 peers 唤醒、`woken` 确认、发送返回 `ErrNotFound`、`ErrNotVisible`、`ErrInboxUnwritable` 和其他错误时的处理、列出专用话题的结果统一处理、登记成功之后列出专用话题并把不在列表里的保存地址判为失效（含数据库换回之后）、这一次列出做完之前不发唤醒、`OnRegistered` 的回调都返回之后 `Registered` 才为真、服务没有登记到 Broker 时不要求重新上报也不在查询时列出话题、发送出错时判唤醒失效、服务启动时和 peers 每次登记成功时补发的信号、peers 模块与 `FakePeers`（含 `SetTopic` 和 `ErrNotVisible` 的注入）、`peers.topic` 内容不合格式或者丢失时换一个新话题，以及 `TestTrainHostDaemonManagedAndLayout` 在启用 peers 时把 `peers.topic` 算作数据目录里允许的文件 | 未实现 | REQ-notice-041、REQ-notice-043 至 REQ-notice-047、REQ-notice-059 至 REQ-notice-061、REQ-session-022 至 REQ-session-026、REQ-operations-030 至 REQ-operations-034、REQ-operations-036 |
| 订阅由 `pushed` 确认和判为失效、`woken` 不恢复失效的订阅、`pushed` 不确认 peers 唤醒、按写出记录免发 peers 唤醒、写出记录先于 `delivered_at`、订阅结束、接替和失效时的补发、唤醒状态 `subscription` 的测试，以及 `FakeSession` 的 `Pushed` | 未实现 | REQ-notice-039、REQ-notice-041、REQ-notice-043、REQ-notice-044、REQ-notice-046、REQ-notice-059 至 REQ-notice-061、REQ-notice-073、REQ-notice-074、REQ-dashboard-053 |
| `Harness` 装配 speed 的 `changelog.db`、单元测试取得 `changelog.Log` 的装配，以及通知编号的接续、dbtx 的连接池、追加与写表同事务、信号由 `Log.Changed` 驱动的测试 | 未实现 | REQ-notice-067 |
| 已读位置和交出位置的测试：`after` 的采用、`reset`、唤醒编号不改已读位置、升级时的已读位置、恢复之后的旧编号，`Harness.ReadStates` 的 `Acked`、`Offered`，以及在基线的迁移之后给 `notify_reads` 加列 `acked`、`offered` 并写入记号行的迁移 | 未实现 | REQ-notice-025、REQ-notice-026、REQ-notice-064、REQ-notice-065、REQ-notice-068 |
| 交付时延 `delivered_at` 和 `devflow_notification_delivery_seconds` 的测试 | 未实现 | REQ-observability-011 |
| 指标目录含 `devflow_notification_delivery_seconds`、共 30 项 | 未实现 | REQ-observability-011 |
| 未读、未交出和 Dashboard 的 `unread`、`oldest_unread_at`、`oldest_unoffered_at`、卡片文字与关注条件的测试 | 未实现 | REQ-dashboard-016、REQ-dashboard-061、REQ-dashboard-062 |
| `taken-over` 答 410 和各操作声明 410 的测试，断言 `taken-over` 状态码的测试断言 410 | 已实现 | `internal/apperr/codes_test.go`、`internal/apperr/apperr_test.go`、`internal/observe/http_contract_test.go`、`internal/observe/response_declarations_test.go`、`internal/host/openapi_responses_test.go`、`internal/testkit/l2/contract/openapi_responses_test.go`、`internal/ledger/tool_test.go`、`internal/reconcile/openapi_test.go`、`internal/reconcile/tools_test.go`、`internal/session/openapi_test.go`、`internal/session/assembly_test.go`、`internal/session/middleware_test.go`、`internal/notify/openapi_test.go`、`internal/testkit/modules_test.go`、`internal/testkit/session_test.go`、`internal/testkit/l2/session/helpers_test.go`、`internal/testkit/l2/session/session_test.go`、`internal/testkit/evals/scenarios/testdata/records/taken-over.json` |
| 会话一侧的接替通道：`Displaced` 的表规则、持有者计数和幂等释放，以及登记和改名提交后关闭旧标识的通道、清理当前标识的已关闭通道（`TestSessionDisplaced*`） | 已实现 | `internal/session/displaced_test.go`、`internal/session/displaced_commit_test.go` |
| 订阅 `notify.event`、守卫 `notify.state`、守卫重放不记账、筛选时读取出错、事件 ID、载荷裁剪、写出回报和推送不改 `notify_reads` 的测试，以及 `FakeSession.Subscribe` | 未实现 | REQ-notice-066、REQ-notice-069 至 REQ-notice-072 |
| 会话一侧 `reset` 的处理和通知订阅的验收 | 未实现 | REQ-workflow-076 至 REQ-workflow-079 |
| train 事件到通知与提交合并段的会话，含过程事件不产生通知，以及放行之后落地被拒的合并段取消、用同一批准重建之后新合并段再被拒时的 `segment-blocked` | 未实现 | REQ-notice-014、REQ-notice-031 至 REQ-notice-034、REQ-notice-054、REQ-notice-055、REQ-queue-011 |
| train 事件行的内部列与引起事件的会话 | 已实现 | `internal/train/event_metadata_test.go`、`internal/train/retention_metadata_test.go`、`internal/train/migration_test.go` |
| `segment_blocked` 与 `target_capacity_available` 事件的测试，含调高 `train.train-capacity` 之后重启产生 `target_capacity_available`，以及 `train_targets.at_capacity` 的迁移把有未落地合并段的 target 记为满员 | 已实现 | `internal/train/segment_blocked_test.go`、`internal/train/capacity_test.go`、`internal/train/retention_metadata_test.go`、`internal/train/migration_test.go` |
| `train.segment` 的测试，含事件按保留期清理之后 `voided` 不变、升级时从仍保留的 `segment_voided` 回填，以及名叫 `segments` 的目标分支照常提交和经按目标分支的路由读写 | 未实现 | REQ-queue-012、REQ-checking-011 |
| 按目标分支的路由在 `/api/v1/trains/targets/{target}/` 之下的测试：核对 `train.status`、`train.report`、`train.sync`、`train.pause`、`train.resume` 注册的路由和 `internal/train/openapi/train.json` 写出的路径；覆盖映射里经 HTTP 调用这几条路由的测试，例如 `internal/testkit/l2/train` 与 `internal/host/l3` 的 train 测试，改用这里的路径 | 未实现 | REQ-train-operations-004 |
| 没有合并列车事件接口和 `cursor` 应答字段、train 不声明 MCP 事件类型而只有 notify 声明 `notify.event` 的测试 | 未实现 | REQ-observability-008 |
| 随 `train.event` 删除的测试：`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsOpenActiveAndLiveEvent`、`TestMCPEventsAutoRegistersTarget`，它们断言 `train.event` 订阅的 Guard 重放日志 | 未实现 | REQ-observability-008 |
| `segment_blocked` 与 `target_capacity_available` 经 `observe.changes` 按位置回读的测试 | 未实现 | REQ-observability-010 |
| 逐类型核对 `observe.changes` 输出的 `payload` 字段集合与 observe 稳定字段表相同、零值字段也在、内部列不输出的测试，含 `segment_voided` 的 `branch`、`head` 以及 `segment_blocked`、`target_capacity_available` | 未实现 | REQ-observability-004 |
| 通知处理器的搁置与 `notification-shelved` 的测试，含合并列车关闭期间来源是 train 的搁置的变化不重试、7 天到期丢弃，以及两条搁置行只有一条重试成功时异常保留、剩下一条到期丢弃后异常清除 | 已实现 | `internal/testkit/scenarios/notices/shelving_test.go`、`internal/testkit/scenarios/notices/comments_history_test.go`、`internal/testkit/l2/notices/notices_test.go`、`internal/host/l3/upgrade_external_shelving_test.go`、`internal/notify/processor_test.go`、`internal/notify/shelve_test.go`、`internal/reconcile/shelved_test.go`、`internal/reconcile/dismiss_test.go`；`internal/host/l3/upgrade_external_shelving_test.go` 的 `TestRestartNotificationShelvingProjectZeroAndTrainDisabled` 用预置来源为 `train` 的项目范围搁置行验证合并列车关闭期间不重试、7 天到期丢弃并清除异常，自然 train 事件路径归 N3 |
| 按历史增量读取评论和目标分支 CI、CI 的跟踪表、定基线和 `ci.recheck`、每个 issue 的评论位置及其在 Migrate 阶段经 `external.CommentedIssues` 补建、从现有的库升级时的 `external_ci_carried` 和跟踪表的迁移、带过来的一轮按提交（`head_sha`）列出全部 run、列表各页一次读完而列到的 run 的尝试和 job 受每轮上限约束、读完之前不处理这一轮的结果、列举失败的行排在没有失败过的行之后和连续 3 次失败的警告、`list_failed_at` 和 `list_failures` 两列、`listing` 为 `truncated` 的一轮不下结论、迁移记进跟踪表的 run 已经读不到时移出跟踪表、`listing` 和 `announced` 的更新与这一行的删除、`external_ci_attempts` 长期保留、第 5 步取用的第一个 run 不受 60 秒限制、推进每个 issue 的位置时不越过搁置的评论，以及 `FakeGitHub` 的 `created` 时间段条件、`head_sha`、`branch`、`event` 组合条件、按创建时间从新到旧的列表次序、按编号读单个 run、带条件列表的 1000 个上限和尝试路由 | 已实现 | `internal/testkit/scenarios/notices/comments_history_test.go`、`internal/testkit/scenarios/notices/ci_history_test.go`、`internal/testkit/scenarios/notices/ci_test.go`、`internal/testkit/scenarios/notices/outage_test.go`、`internal/testkit/l2/notices/notices_test.go`、`internal/host/l3/upgrade_external_shelving_test.go`、`internal/host/migrate_test.go`、`internal/external/comments_test.go`、`internal/external/comments_query_test.go`、`internal/external/ci_history_test.go`、`internal/external/ci_carried_test.go`、`internal/external/ci_fold_test.go`、`internal/external/ci_window_test.go`、`internal/external/snapshot_store_test.go`、`internal/notify/comments_test.go`、`internal/notify/migrate_test.go`、`internal/notify/module_test.go` |
| 会话卡片的最近一次查询时间和唤醒状态与认不出项目的搁置的变化的测试（API 由 #729 提供；Sessions 由 #754、Audit anomalies 由 #756 按字段存在和缺失两种输入补充测试） | 未实现 | REQ-dashboard-053、REQ-dashboard-055 |
| 搁置之后重试产生的通知带 `delayed`、编号大于在它之前产生的通知的测试 | 已实现 | `internal/testkit/scenarios/notices/shelving_test.go`、`internal/testkit/l2/notices/notices_test.go`、`internal/notify/page_test.go`、`internal/notify/handle_test.go`、`internal/notify/publish_test.go`、`internal/notify/processor_test.go` |
| 会话一侧唤醒、重新上报、`issue-comments-before` 的处理和按编号查询合并段的验收 | 未实现 | REQ-workflow-042、REQ-workflow-064、REQ-workflow-065、REQ-workflow-067、REQ-workflow-068、REQ-workflow-070 至 REQ-workflow-075、REQ-engineer-027、REQ-engineer-057、REQ-engineer-058、REQ-engineer-059 |
| 启动脚本放行 peers 的 `list_agents` 和 `join_topic` 的脚本测试与验收 | 未实现 | REQ-session-027 |
| 服务不接收发给它的 peers 消息的验收 | 未实现 | REQ-notice-056 |
| 替换调用 `train.events` 路由或读应答 `cursor` 字段的测试，例如 `internal/testkit/l2/train/performance_timeout_test.go` 的 `TestEventsTimeout` 和 `internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilitySyncReturnsCursor`；覆盖映射里列出的其余测试只在检查的过程中经 `train.events` 读事件或断言应答的 `cursor`，例如 `internal/host/l3` 的 `f.Events`、`internal/testkit/l2/train` 的 `l2TrainGetEvents`，以及 `TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path` 和 `internal/train/sync_test.go` 对 `cursor` 的断言，这些部分要由通知驱动等待：用 `FakeSession` 查询 `notify.events`，等到对应的 train 通知，需要核对事件内容的经 `observe.changes` 读取；其中 `TestSyncWaitsForTickAndReturnsPostTickCursorAndObservedAt` 等待 tick、返回 tick 之后的 `observed_at` 的断言保留，只去掉对 `cursor` 的断言 | 未实现 | REQ-observability-003、REQ-observability-007、REQ-train-operations-014 |
| 评测场景和金样由通知驱动等待：`internal/testkit/evals/scenarios` 的 `train_helpers.go` 等装置经 `train.events` 读合并段的事件、用 `train.submit` 应答的 `cursor` 等待，`approval-reuse-*`、`flaky-test-*`、`cancelled-by-user`、`conflict-on-build`、`content-failure`、`infrastructure-failure`、`landed-cleanup`、`voided-by-earlier` 等金样记有会话调用 `train.events`；装置从 `notify.events` 等到合并段和目标分支的通知，按编号用 `train.segment` 查合并段，金样随 skill 一起更新，会话从通知得知变化，调用 `notify.events` 而不是 `train.events`。评测场景不读 `train_events` 表 | 未实现 | REQ-workflow-060、REQ-workflow-061、REQ-engineer-028、REQ-engineer-050、REQ-engineer-053、REQ-architect-060、REQ-architect-064 |

REQ-reconcile-040 和 REQ-operations-021 的验收包含 Dashboard 显示，这部分由 Dashboard 数据接口的测试覆盖，页面位置在 Audit 的 Agent anomalies 面板（#756）；`No telemetry received` 的会话在 Now 的 Sessions 面板（#754）。Dashboard 四视图的最终验收由 #758 按 `tools/acceptance/checklist.md` 核对。`tools/acceptance/checklist.md` 新增的批准后上车检查项尚未在真实 devflow/train 和会话下执行，不表示已经通过。

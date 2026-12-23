# testing 模块

`testing` 是 `internal/testkit` 和 `internal/clock` 的实现，为服务的测试提供时钟、GitHub 和会话的替身，以及用真实 git 建立的沙箱仓库。本文另外规定启动脚本和规则文件怎样测试、会话遵守流程的程度怎样评测，以及每条需求由哪一种测试覆盖。除了时钟接口，它的代码都不进入生产进程。推导和核对的规则写成不访问外部的函数，用随机组合检查；git 的行为用真实的 git 检查；会话会不会照流程做，只能让真实的会话面对设好的开局来看。

首次阅读依次看测试分层、走查和验证方法。替身的接口、故障注入的表和覆盖映射供查阅。本文已合并 train 与 observe 的统一替身/分层约定；完整的统一覆盖表见下文的覆盖映射（Task 3 的 3.4 至 3.6、3.10 只补测试与 Harness，observe/telemetry 的生产属 #420 与 #468 的 #469 至 #471）。

## 职责

- 定义时钟接口，给生产代码提供真实时钟，给测试提供手动推进的时钟。
- 提供 `FakeGitHub`，保存测试设定的 issue（包括类型和正文）、评论、PR 和 CI，记录收到的每个请求，并能模拟故障。
- 提供 `SandboxRepo`，用真实 git 建立远端、几个克隆和 worktree，模拟落地、强制更新和直接推送。
- 提供 `FakeSession`，作为 MCP 客户端带着请求头调用工具，包括查询[通知](../../glossary.md)。
- 提供 `Harness`，装配服务的全部或一部分，能中断之后用同一个数据目录重新启动。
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
| `internal/testkit/dbtest` | 临时 SQLite 数据库与迁移辅助 | 每个用例独立数据库；不在生产代码中导入 |
| `internal/testkit`（`Harness`、`FakeSession`、`assert`） | 装配、重启、可控时钟、MCP 调用头与断言 | 支持全部模块或部分模块装配；Harness 固定保持 observe/train 基线关闭（显式隔离基线，不是生产缺省；生产 `LoadConfig` 缺省启用两者），需要 train/observe 的测试显式打开 |
| `internal/testkit/l2`、`scenarios` | HTTP/MCP/页面集成和固定场景 | 复用 testkit 替身，不另造第二套基础设施 |
| `internal/testkit/evals`、`evals/scenarios` | 真实会话评测：真实 devflow + 真实 train + 单一 `devflow` MCP + 沙箱仓库 + FakeGitHub + 记录调用 `gh` | 评测内不设独立的 train 服务或工具替身；默认场景显式保持 observe 与 train 关闭的隔离基线（不是生产缺省），需要 train 的场景显式启用 train |

测试分层统一为 L0 至 L3：

- **L0**：不访问外部 I/O 的规则函数和状态表驱动测试，包括 ledger 推导、notify 接收者、reconcile 判定、train 状态转换/提交校验/资源计算；随机组合与固定用例都从同一组纯数据开始。
- **L1**：真实 SQLite、sandbox 仓库、FakeGitHub、手动时钟和模块 actor/只读投影；train 的 actor、动作队列、资源仲裁、失败证据与 observe 的视图/报告投影在这一层验证。测试不直接写 train 表，需要中间状态时走公开 operation 或注入点；需要断言表行/失败证据时只通过只读连接。
- **L2**：加上 speed `http`、`mcp` 与网页入口，验证 operation 的请求/应答、统一 `apperr.Error` 响应、`otel` 端点的错误响应为 OTLP Status、MCP 重放、ETag/cursor/schema 头、生产缺省（通过 `LoadConfig` 或真实启动缺省启用 train/observe）、显式关闭、observe/train 依赖校验与 Harness 显式基线关闭行为；不启动真实进程，可注入手动时钟。
- **L3**：启动真实 `devflow serve` 进程，使用临时数据目录、sandbox 仓库和 FakeGitHub；验证单例锁、配置/迁移/备份、停止与崩溃恢复、真实时间路径以及完整的单服务 MCP 和 train 旅程。需要精确控制时钟、长轮询和 observe 指标时间的用例放在 L2。

train 与 observe 共用 FakeGitHub 的端点与状态机，不复制两套 fake：

| 能力 | FakeGitHub 行为 |
|---|---|
| 读取 target head、比较提交 | 从 sandbox 仓库读取 head/关系；不存在返回 404 |
| 检查与运行 | 脚本化 check-run、commit status、workflow run/attempt、job、job 日志（302 重定向）、required checks 与 ruleset；支持分页和条件请求 |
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
func WithTimeout(d time.Duration) Option               // Settle 与 WaitFor 的等待上限，显式值原样使用；缺省十秒经 coretest.Scale 按竞态倍率和 GATE_TIME_SCALE 放宽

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
func (s *FakeSession) Exit()                              // 断开全部连接，之后不再调用
func (s *FakeSession) Export(signal string, body []byte, gzip bool) ExportResult // 以本会话的标识作资源属性 devflow.session，发到 otel 端点；返回状态码和 partial_success
```

`Harness.Start` 首次默认启动使用 `127.0.0.1:0`，由 host 绑定系统分配的地址并经 speed 的 `ListenerAddresses` 取得实际绑定地址；之后的默认 `Start` 和 `Restart` 复用最近一次成功启动绑定到的地址（默认路径下就是首次绑定到的端口），`WithConfig` 显式给出的固定地址则原样交给 host，显式改成另一地址或端口 0 后，后续默认启动复用的是那次成功启动绑定到的地址。`Harness.Config()` 在首次 `Start` 前返回零值，成功启动后返回最近一次传给 `host.Start` 的配置，其中 `Address` 规范化为实际绑定地址，与 `URL()` 去掉 `http://` 后的地址一致；启动失败不覆盖上一次成功的配置。首次默认启动时，模块和 `WithConfig` 回调看到的 `Address` 仍是配置值 `127.0.0.1:0`，后续默认启动看到的是复用的绑定地址；需要实际地址的测试读 `URL()`、`Config().Address` 或 host 实例的 `Addr()`。

`Settle` 和时钟一起代替等待：测试推进时钟，再等全部后台工作处理完，不使用 `time.Sleep`。各模块后台工作的执行者提供 `Idle`，`Settle` 用它判断是否处理完。它只报告状态，不改变服务的行为。

`Elapse` 按 `external.poll-interval` 和 `reconcile.interval` 中较小的间隔一步步推进，每一步之后 `Settle`。比一步短的定时，例如重试退避和立即核对前等待的 5 秒，在步尾一并到期，不逐个发生；要精确观察短定时，用 `Clock().Advance(短时长)` 再 `Settle`。一次 `Advance` 几小时相当于电脑休眠，服务会记下这段时间没有运行。

`FakeGitHub` 默认只读，应答 [external](design-external.md) 用到的读取接口和 train 所需的检查、分支保护、ruleset、workflow run、更新引用与清理接口，支持分页和条件请求。测试通过项目的 `WriteEnabled` 或 `EnableWrites` 打开写接口；写接口关闭、项目未知或请求没有建模时，它返回 501 并让测试失败，服务对 GitHub 只读因此由每个只读测试顺带检查。`external` 或 `train` 增加一种请求时，在同一次改动里补上。更新引用的保护检查按项目脚本化的保护、ruleset 和检查结果应答：分支保护存在但没有必需检查，或者分支、项目没有保护时，即使新提交上有失败或排队中的检查，`PATCH` 引用仍成功返回 200；声明了必需检查且检查失败、排队或未出现时返回带保护标记的 422；推送限制先于必需检查判断。

`SandboxRepo` 的 `origin` 写成 GitHub 的地址，由测试专用的 git 配置用 `url.file://<目录>/.insteadOf` 指到本地的裸仓库，登记项目和抓取走的代码与生产相同。读取远端地址要用 `git config --get remote.origin.url`，`git remote get-url` 返回的是改写之后的目录。提交使用固定的作者和时间，同样的步骤得到同样的提交编号。`gh` 由一个只输出固定凭据的程序代替。

`FakeSession` 不自己定时查询，也不自动行动，什么时候查询、接着做什么由测试决定。`Export` 的请求体由测试用 OTLP 的 protobuf 定义（[REF-otlp](../../references.md)）构造，指标和事件的名字与属性照 Claude Code 的说明（[REF-claude-code-monitoring](../../references.md)）；用 `Connect` 得到、没有登记名字的 `FakeSession` 发出的就是还没有登记的标识。

testkit 的默认等待上限在用例运行时经 `coretest.Scale` 计算，包括 `Harness` 的 `Settle`、`WaitFor` 和经 `waitLimit` 取上限的 train 辅助方法，`FakeSession` 的默认调用超时，以及 perf 造账的默认构建超时。`-race` 下乘 3，再乘 `GATE_TIME_SCALE`（未设置或空白视为 1，非法值使测试进程启动失败）；显式 `WithTimeout` 和显式赋给 `callTimeout` 的值原样使用。性能 SLA 常量、`Measure` 和 `//go:build perf`/`!race` 的分层保持不变，其他写死的真实时间边界不在这次切换范围内。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| 服务的各模块 | 装配后作为被测对象 | 生产代码不导入 `internal/testkit`，由检查导入关系的测试保证 |
| git 命令行 | 沙箱仓库 | 没有安装时测试失败，不跳过 |
| speed（[REF-speed](../../references.md)）的数据库插件 | 使指定的写入语句失败 | 只在测试的注册表里登记 |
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
| L1 组件 | 一次登记或一次观察从输入到数据库的全部结果，变化怎样变成通知，读不到外部系统，事务的边界，遥测从收到到入库、汇总和清理 |
| L2 接口 | 工具的参数、返回和错误，会话的在线和接替，查询通知的范围、上限和空列表，Dashboard，遥测的接收地址 |
| L3 进程 | 单例锁、配置、监听地址、停止与崩溃、升级和数据损坏 |
| 脚本测试 | 启动脚本给出的环境变量和命令行参数，启动和恢复时启动环境和 `--settings` 的 `env` 里同一组遥测变量及其端点、退出开关时两处都不设，以及 `OTEL_RESOURCE_ATTRIBUTES` 的追加，MCP 配置引用的变量脚本都已设定，服务没有运行、角色写错、新启动没有写会话名时报错；目录名和会话名有空格、大小写和下划线；恢复时把会话名或会话编号原样交给 Claude Code；角色说明只在恢复时写明接替原来的名字，加了 `--fork-session` 的不写 |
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
| L3 | `devflow stats` 的会话表分别以表格、JSON 和 CSV 输出 | 表格里每个会话只有四个 token 合计；JSON 里四组各有输入、输出、读缓存、写缓存和合计；CSV 的会话表有二十个 token 列，每个数与 JSON 相同 |
| L3 | 破坏 `state.db` 的内容之后启动；移走它和 WAL 再启动，会话带着以前较大的通知编号查询 | 前一次拒绝启动，写明文件的位置，文件不变；后一次账是空的，重新登记项目和名字之后，会话收到 1 号通知 |
| L3 | 数据库的迁移记录里多一个程序不认识的文件 | 拒绝启动，写明要用新版本，数据库不变 |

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

查询的测量由 `make perf` 运行，不在必需检查里；GitHub 上用手动触发的 `perf` workflow。造账的代码在必需检查里用小的规模、不带竞态检测运行，`Measure` 的自测带竞态运行，免得它们过时。`make perf` 的测试超时是 45 分钟，`perf` workflow 的 job 超时是 60 分钟；同一性能包里为后续测量的完整造账共用这个上限。造账结束时记录装配全部模块后第一次 `Settle` 的用时，也就是首次核对整本账的用时。

### 评测

评测给一个真实的会话设好开局：角色和会话名，账上有哪些条目和通知，仓库和 issue 是什么样子。devflow 服务是真实的，装配真实的 `train` 模块（启用 train）并只暴露单一 MCP 服务 `devflow`，配沙箱仓库和 `FakeGitHub`；会话通过同一个 `devflow` MCP 调用记账工具与 train 工具，评测内不设独立的 train 服务或工具替身。会话用的 `gh` 由记录调用的替身代替，对方会话的消息由脚本发送。替身 `gh` 除了记录调用，还通过测试的控制接口，把 issue 的建立、开关、关闭原因、标签、上下级和评论写进同一个 `FakeGitHub`，查询也从它取得，否则会话关了 issue，服务仍会当作开着；这些改动不经过 GitHub API，所以服务发出的未建模写请求仍使测试失败。train 的状态、检查与落地由真实 `train` 模块通过 `FakeGitHub` 驱动沙箱仓库；会话做完之后，从会话记录、账、train 状态与 `FakeGitHub` 的记录取出全部动作，检查做了什么、次序对不对、有没有做不该做的。

同一个开局运行几次，次序和禁止性的要求每次都要满足，其余按场景写明的比例判断。skill 修改之后和更换模型时重新运行。

评测用 `make evals` 运行，不在必需检查里。缺省用一个假的 claude 程序照场景给出的示范执行，只检查装置和判定本身；`make check` 另外检查每个场景的正确记录都能通过，违反任何一条要求的记录都通不过。用真实的会话运行要加 `-real`，用 `-budget` 写明每个会话的美元金额上限，用 `-develop-convention` 给出 develop-convention skill 目录，加 `-isolated` 确认在容器或专用的系统用户里进行，因为会话能执行任意命令，也能看到同一个系统用户的其他会话；`-j` 大于 1 并行运行时还要用 `-wrap` 给出包裹每次运行的命令前缀，例如 `make evals EVALS_ARGS='smoke -real -budget 1 -develop-convention /path/to/develop-convention -isolated'`。环境里要设置 `ANTHROPIC_API_KEY` 或 `CLAUDE_CODE_OAUTH_TOKEN`，`claude --version` 要是 2.1.330 或更新的版本。缺少其中任何一项时，`evals run` 以退出码 2 结束并列出缺少的条件。第一次先运行 `smoke`，它核对装置所依据的 Claude Code 行为，不对应需求。

被测会话用启动脚本启动，以无头方式运行（[REF-claude-code-headless](../../references.md)），用户的答复和定时查询通知的提示由脚本送入。对方会话是另一个无头会话，只照脚本把给定的文字原样发出，收到的消息不处理。判定只看动作、账、issue 和仓库，消息的内容只做确定性的检查：必须出现的编号、提交、路径和名字或关键词，以及归属是否写明这样的简单判断（含否定句），不用模型评分。

没有写明比例的要求，每个场景运行 5 次至少满足 4 次。接口报错、消息没有照原文发出、用到替身没有实现的命令，这样的一次不计入，另外补跑；有效的次数不够时，这个场景没有结论。

### 验收

在一个测试仓库里用启动脚本启动真实的会话，配合真实的 devflow（含 train）和 GitHub，走完各个[旅程](../../prd/README.md#旅程)。下面几件只能这样验证：空闲的会话每 10 分钟自己查询一次，没有新通知时不输出文字，有通知时开始处理；名单上的名字与 Claude Code 里的会话名一致；`/clear`、压缩上下文和 subagent 的调用（[REF-claude-code-slash-commands](../../references.md)），以及清空和压缩之后定时任务只有一个，是新建立的；电脑休眠和服务停几小时之后，会话照常定时查询；恢复一个会话，包括改过名的、从选择列表里选中的和隔了很久的长会话，它带着新标识和正确的项目，自己接替原来的名字，查询通知，定时任务只有一个，是新建立的。

下面几件关于遥测的也只能在这一层验证：用启动脚本启动的会话、它的 subagent 和恢复之后的会话发出的遥测都归到同一个会话名下，保存的遥测里没有提示词和命令；停下服务时会话照常工作，恢复之后遥测照常到达；用户设置的 `env` 里没有遥测变量时、有同名变量时，以及另配了遥测出口时，服务都收到遥测；设了 `DEVFLOW_TELEMETRY=0` 的会话，Dashboard 标出没有收到遥测。

批准后上车和新合并段的必需检查也只能在这一层确认：目标分支前进后在临时分支或临时 worktree 基于最新 `next_base` 重建合并段，解决机械性冲突后按同一批准直接上车，不重新送审、不重新评审，也不因上车变基、解决冲突或修正机械问题重新运行本地测试，随仓库规则不产生 `approval-content-changed` 或 `commits-after-submit`，新合并段仍由 train 运行目标分支要求的全部检查；需要改变已批准行为或接口的实质冲突停止上车并询问 architect，必要时按返工重新送审；合并段因机械问题失败时（不论是上车引入的还是工作分支上原有的），必须先取消失败合并段、登记 `unboarded`，再从批准的提交出发、以最新 `next_base` 为基点重建并在同一批准下重新上车，修正作为单独的提交放在最上面，旧合并段分支等新合并段被接收之后再删，已批准行为缺陷按实质返工处理；合并段因没有碰到的测试失败时，engineer 只通知 architect 并登记 `answer` 等待记录，不开或评论 issue，也不调用 `train.retry`、`train.accept`、`train.cancel`，architect 调查合并段有没有碰到该测试或它测的代码、车上前面的合并段或目标分支是否同样失败、是否已有登记的 issue，负责 Bug issue 的全生命周期：没有登记的开 Bug issue、用 `ledger.create` 登记成修复单元并先于功能开发派发，已有登记的在原 issue 补充这一轮记录，按需关闭；architect 在 train 模块的失败时限（默认 30 分钟）内五选一答复：重试一次、放行（`reason` 写 issue 号和结论，已知有必需检查保护的不放行）、等车上前面的合并段或目标分支处理完、取消后用同一批准重建、按实质问题处理；engineer 照答复执行并回报，重试仍失败再次通知 architect 并登记新的 `answer`，答复前合并段已作废的用同一批准重建并告诉 architect，issue 处理仍归 architect；基础设施故障直接重试，碰到的测试按原规则，目标分支暂停等 `target_resumed`；显式配置自定义 `same-change` 规则时，改动身份不同仍提出 `approval-content-changed` 并要求重新评审；批准后向工作分支推送新提交仍提出 `commits-after-submit`。等待记录的限制也要在这一层确认：服务拒绝已送审、已批准、已上车等状态的单元登记 `load`、`conflict`、`external`，但接受 `Unboarded` 的状态登记，因为服务分不出下车之后是实质返工还是用同一批准重新上车；下车之后要用同一批准重新上车的单元由 skill 禁止登记，实质返工、还没有登记 `started` 的下车单元可以登记；分支保护是可选的，默认灵活模式下目标分支没有 GitHub 声明的 `required_status_checks`，train 仍评估全部观察到的检查，失败合并段经 `train.accept` 放行后下一次 tick 正常落地，不出现 `blocked_by=branch_protected`；只有 GitHub 以 422 因分支保护或必需检查拒绝落地（目标分支声明并强制执行 `required_status_checks` 的严格模式下即必需检查拒绝），或以带保护标记的 403 拒绝时，才显示 `blocked_by=branch_protected`，accept 不能绕过；`RequiredChecks.All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`；只有事先知道 GitHub 声明了 `required_status_checks` 或读到 `blocked_by=branch_protected`，才算已知有必需检查保护。`train.submit` 返回 `target not found`、目标不在允许列表或 `max_targets` 时，engineer 停止上车并告诉 architect，不重新构建或重新提交；放行时 `train.accept` 把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，但不改 GitHub 上的检查结果；落地被 GitHub 以 422 因分支保护或必需检查拒绝，或以带保护标记的 403 拒绝时不产生 `segment_landed`、失败或作废事件，等待的 subagent 每轮读 `train.status` 发现 `blocked_by` 为 `branch_protected` 并交回，engineer 告诉 architect 并等答复，按答复取消后用同一批准重建，不得再放行或自行取消，新合并段重新运行检查。假 claude 的评测和 L1 服务测试覆盖对应的会话动作和核对，真实 devflow/train、真实会话和安装副本同步后的行为仍按 `tools/acceptance/checklist.md` 验收。

### 覆盖映射

下面的表是 devflow 需求的完整行为覆盖映射，每条需求恰好出现一次，写在主要覆盖它的测试上。测试按 L0/L1/L2/L3、评测、脚本测试和验收分层，列出真实的测试文件与测试名。检查、落地、观测、队列、target、合并列车运行需求和 Trains 面板需求指向现有的 L1/L2/L3 测试、模块测试、Task 3 的 3.4 至 3.6、3.10 测试和 #420/#469 至 #471 的 observe/metrics 包测试；尚未实现的评测场景在表后的实现状态中明确标出。

| 测试 | 层 | 需求 |
|---|---|---|
| 当前状态与依赖的推导 | L0 | REQ-ledger-018、REQ-ledger-019、REQ-ledger-020、REQ-ledger-021、REQ-ledger-024、REQ-ledger-025、REQ-ledger-026、REQ-notice-005 |
| 接收者的查表 | L0 | REQ-notice-002、REQ-notice-003、REQ-notice-004、REQ-notice-006、REQ-notice-009、REQ-notice-012、REQ-notice-013、REQ-notice-015、REQ-notice-016、REQ-notice-018、REQ-notice-019 |
| 核对外部与账 | L0 | REQ-reconcile-005、REQ-reconcile-006、REQ-reconcile-007、REQ-reconcile-008、REQ-reconcile-009、REQ-reconcile-010、REQ-reconcile-011、REQ-reconcile-012、REQ-reconcile-013、REQ-reconcile-014、REQ-reconcile-015、REQ-reconcile-042 |
| 核对流程规则与计时 | L0 | REQ-reconcile-019、REQ-reconcile-020、REQ-reconcile-021、REQ-reconcile-022、REQ-reconcile-023、REQ-reconcile-024、REQ-reconcile-025、REQ-reconcile-026、REQ-reconcile-027、REQ-reconcile-028、REQ-reconcile-029、REQ-reconcile-030、REQ-reconcile-041、REQ-reconcile-074 |
| 核对自报内容 | L0 | REQ-reconcile-043、REQ-reconcile-044、REQ-reconcile-045、REQ-reconcile-046、REQ-reconcile-047、REQ-reconcile-048、REQ-reconcile-049、REQ-reconcile-051 |
| 说明原因之后还提不提出 | L0 | REQ-reconcile-036、REQ-reconcile-037、REQ-reconcile-038、REQ-reconcile-039 |
| 核对等待记录 | L0 | REQ-reconcile-052、REQ-reconcile-053、REQ-reconcile-054、REQ-reconcile-055、REQ-reconcile-056 |
| 核对缺陷来源 | L0 | REQ-reconcile-057、REQ-reconcile-058、REQ-reconcile-059、REQ-reconcile-060、REQ-reconcile-061、REQ-reconcile-062 |
| 核对单元规模的上限 | L0 | REQ-reconcile-063、REQ-reconcile-064、REQ-reconcile-065、REQ-reconcile-066、REQ-reconcile-067、REQ-reconcile-068、REQ-reconcile-069 |
| 核对单元开工被工作项挡住 | L0 | REQ-reconcile-072、REQ-reconcile-073 |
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
| 外部变化到通知 | L1 | REQ-notice-007、REQ-notice-010、REQ-notice-014、REQ-notice-017 |
| 通知的保存与内容 | L1 | REQ-notice-011、REQ-notice-020、REQ-notice-021、REQ-notice-022、REQ-notice-023、REQ-notice-024、REQ-notice-028 |
| 异常的提出、消失与说明 | L1 | REQ-reconcile-001、REQ-reconcile-002、REQ-reconcile-003、REQ-reconcile-004、REQ-reconcile-016、REQ-reconcile-017、REQ-reconcile-018、REQ-reconcile-031、REQ-reconcile-032、REQ-reconcile-033、REQ-reconcile-035、REQ-reconcile-040、REQ-reconcile-050 |
| 改动身份的核对与保存（`internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go`、`internal/reconcile/rulesfile_test.go`） | L1 | REQ-ledger-098、REQ-reconcile-070、REQ-reconcile-071 |
| 查询与条目的写法 | L2 | REQ-ledger-035、REQ-ledger-036、REQ-ledger-037、REQ-ledger-038、REQ-ledger-040、REQ-ledger-041、REQ-ledger-043、REQ-ledger-079、REQ-ledger-080、REQ-ledger-087、REQ-reconcile-034 |
| 会话的识别、登记与改名（`internal/session/middleware_test.go` 的 `TestMiddlewareNonDerived`、`TestMiddlewareOnlineWindow`、`TestMiddlewareOnlineCallKinds`，`internal/session/assembly_test.go` 的 `TestAssemblyLogFields`、`TestAssemblySessionToolLogs`、`TestAssemblyResponsePreservation`、`TestAssemblyNoOperationIDToolCalls`，`internal/testkit/l2/contract/tools_test.go` 的 `TestToolsAndSessionHeaders`、`internal/testkit/l2/contract/arguments_test.go` 的 `TestArgumentErrorsAndToolCallLog`，`internal/testkit/l2/train/helpers_test.go` 的 `TestHelperLoggingCapture`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsOpenActiveAndLiveEvent`、`TestMCPEventsAutoRegistersTarget` 的事件 Guard 重放日志断言） | L2 | REQ-session-001、REQ-session-003、REQ-session-004、REQ-session-005、REQ-session-006、REQ-session-007、REQ-session-008、REQ-session-009、REQ-session-010、REQ-session-011、REQ-session-014、REQ-session-019、REQ-session-020、REQ-session-021、REQ-operations-012 |
| 查询通知 | L2 | REQ-notice-001、REQ-notice-025、REQ-notice-026、REQ-notice-027、REQ-notice-030 |
| 几个项目同时使用 | L2 | REQ-operations-002 |
| Dashboard 的数据 | L2 | REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-006、REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-010、REQ-dashboard-011、REQ-dashboard-012、REQ-dashboard-013、REQ-dashboard-014、REQ-dashboard-015、REQ-dashboard-016、REQ-dashboard-020、REQ-dashboard-021、REQ-dashboard-022、REQ-dashboard-023、REQ-dashboard-031、REQ-dashboard-042、REQ-operations-019 |
| 遥测的接收 | L2 | REQ-telemetry-001、REQ-telemetry-002、REQ-telemetry-003、REQ-telemetry-004 |
| Dashboard 的页面 | L2 | REQ-dashboard-001、REQ-dashboard-004、REQ-dashboard-005、REQ-dashboard-017、REQ-dashboard-018、REQ-dashboard-019、REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-027、REQ-dashboard-028、REQ-dashboard-029、REQ-dashboard-030、REQ-dashboard-032、REQ-dashboard-033、REQ-dashboard-034、REQ-dashboard-039、REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-043、REQ-dashboard-044、REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-047 |
| Trains 面板（默认启用数据路径与显式关闭回退、项目分组与 target 行、recent landings、展开详情、请求选项与错误处理、刷新保持状态；`internal/dashboard/trains_panel_test.go` 的 `TestTrainsPanelDefaultDisabledObserveUnavailable`、`TestTrainsPanelNoProjectsAndUnknownProjectSkipObserve`、`TestTrainsPanelMultiProjectRendersTargetsAndRecentLandings`、`TestTrainsPanelSingleProjectFilter`、`TestTrainsPanelTrainViewExpansionFields`、`TestTrainsPanelPartialFleetReportAndSchemaErrors`、`TestTrainsPanelReportTimeoutAndInFlightSkip`、`TestTrainsPanelStaleRetentionAndRecovery`、`TestTrainsPanelRefreshPreservesOpenFocusAndScroll`、`TestTrainsPanelEscapesHostileExternalText`、`TestTrainsPanelObserveRequestOptionsAndURLEncoding`、`TestTrainsPanelObserveTimeoutAbortAndRecovery`、`TestTrainsPanelNonURNErrorAndNetworkFailure`、`TestTrainsPanelFormatsTimesInBrowserTimezone`、`TestTrainsPanelModuleLoadFailureKeepsDashboardWorking`，`internal/testkit/l2/dashboard/page_test.go` 的 `TestPageSectionOrder`） | L2 | REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052 |
| 回放的数据 | L2 | REQ-replay-002、REQ-replay-003、REQ-replay-009、REQ-replay-012、REQ-replay-013、REQ-replay-014、REQ-replay-016、REQ-replay-017、REQ-replay-018、REQ-replay-021 |
| 回放的页面 | L2 | REQ-replay-001、REQ-replay-004、REQ-replay-005、REQ-replay-006、REQ-replay-007、REQ-replay-008、REQ-replay-010、REQ-replay-011、REQ-replay-015、REQ-replay-019、REQ-replay-020 |
| 统计的数据 | L2 | REQ-stats-001、REQ-stats-002、REQ-stats-003、REQ-stats-004、REQ-stats-005、REQ-stats-006、REQ-stats-007、REQ-stats-008、REQ-stats-009、REQ-stats-010、REQ-stats-013 |
| 单例、配置与监听 | L3 | REQ-operations-001、REQ-operations-013、REQ-operations-014 |
| 停止、重启与崩溃 | L3 | REQ-operations-003、REQ-operations-015、REQ-operations-016、REQ-operations-017 |
| 升级与数据损坏 | L3 | REQ-operations-024、REQ-operations-029 |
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
| 合并列车的工作流程：不上车的理由和等待记录限制、提交被拒（包括目标不存在或未登记）、放行后必需检查保护的检测、合并段未碰到测试失败只通知+等待、architect 调查与 Bug issue 全生命周期处理、五选一答复、重试再失败、答复前作废重建和 30 分钟时限、机械修正的存放和重建、冲突解决和机械修正的告知（`flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景及 `flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 覆盖这两项要求） | 评测 | REQ-workflow-063、REQ-engineer-052、REQ-engineer-053、REQ-engineer-054、REQ-engineer-055、REQ-architect-063、REQ-architect-064 |
| 空闲时的定时查询、名字与上下文 | 验收 | REQ-session-002、REQ-session-012、REQ-session-013、REQ-workflow-042 |
| 安装和更新 skill | 验收 | REQ-workflow-038、REQ-telemetry-021 |
| 计划的验证范围与本地测试边界（skill 正文的计划、工作项、subagent 提示词和送审条款） | 验收 | REQ-architect-065、REQ-engineer-056 |
| 合并列车检查来源、必需检查、保护与失败证据（`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSourcesPlanUnavailableProtection`、`TestChecksSourcesUnionAndSingleSources`、`TestChecksBindingAndCommitStatusIdentity`、`TestChecksQueryFilterUsesLatest`、`TestChecksSegmentAndTargetRules`，`internal/testkit/l1/train/protection_test.go` 的 `TestProtectionRejectsLanding`、`TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`，`internal/testkit/l1/train/failure_evidence_test.go` 的 `TestFailureEvidenceLogFormats`、`TestFailureEvidenceTailTruncatesToOneMiB`、`TestFailureEvidenceDedupAndLimit`、`TestFailureEvidenceDiffFilesCappedInEvent`、`TestFailureEvidenceNoMatchPreservesMetadata`、`TestFailureEvidenceMissingDiffFallback`） | L1 | REQ-checking-002、REQ-checking-003、REQ-checking-004、REQ-checking-005 |
| 已接收合并段启动检查与轮询（`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceSubmitStartsCheck`、`TestPerformancePollInterval`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesReservationRelease`、`TestResourcesRunLevelChecks`，`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`） | L1、L2、L3 | REQ-checking-001 |
| 失败段的重跑、接受与再次失败（`internal/testkit/l2/train/caller_actions_test.go` 的 `TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpCanceledRetryStillApplies`、`TestGivenUpCanceledAcceptStillApplies`，`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`，`internal/host/l3/train_failure_resources_test.go` 的 `TestRetryFailure`、`TestAcceptFailure`，`internal/testkit/l1/train/protection_test.go` 的 `TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass`） | L1、L2、L3 | REQ-checking-006、REQ-checking-007、REQ-checking-010 |
| 取消失败合并段与后续未落地段（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/host/l3/train_branch_invariants_test.go` 的 `TestBranchInvariants`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`） | L2、L3 | REQ-checking-008 |
| 失败超时自动作废（`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunAppearingAfterVoid`） | L2 | REQ-checking-009 |
| 落地顺序与多 target 并行（`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`） | L2、L3 | REQ-landing-001 |
| 前序未落地阻塞、落地通知范围与落地后清理（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/host/l3/train_crash_recovery_test.go` 的 `TestCrashRecoveryLandingCleanupActions`） | L2、L3 | REQ-landing-002、REQ-landing-009、REQ-landing-010 |
| 前序作废级联（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunAppearingAfterVoid`） | L2、L3 | REQ-landing-003 |
| 快进落地、未知落地结果与 target 外部改动（`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingLocalGitAncestry`，`internal/host/l3/train_external_urgent_test.go` 的 `TestNonFastForwardLandingConflictReconciles`、`TestExternalChangeVoidsOpenSegments`） | L2、L3 | REQ-landing-004、REQ-landing-005 |
| target 断枝与紧急修复（`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestUrgentInsertAtTargetHeadVoidsOpenQueue`，`internal/host/l3/train_normal_journey_test.go` 的 `TestUnrelatedWorkflow`） | L3 | REQ-landing-006、REQ-landing-007、REQ-landing-008 |
| observe 视图、状态快照、资源与阻塞原因（`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveTrainsContract`、`TestObserveTrainsPartialFailure`、`TestObserveTrainsAllFailed`、`TestObserveTrainContract`、`TestObserveTrainBreakageView`、`TestObserveTrainETag`、`TestObserveViewsTwoProjectIsolation`，`internal/observe/handlers_test.go` 的 `TestObserveTrainsFullFleetView`、`TestObserveTrainFullViewAndETag`、`TestObserveTrainIfNoneMatch304AndHeaders`，`internal/observe/views_test.go` 的 `TestProjectTrainViewMapping`、`TestFleetEntryFromStatus`、`TestSegmentPhaseMapping`、`TestTargetPhasePriority`、`TestProjectBreakagePausedResources`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesCapacityFormulas`、`TestResourcesPendingVisible`、`TestResourcesDemandPerPool`、`TestResourcesPendingExpiry`、`TestResourcesPoolConflict`、`TestResourcesReservationRelease`、`TestResourcesRestartRebuild`、`TestResourcesRunLevelChecks`、`TestResourcesMultiTargetAdmission`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`、`TestResourcesAdmissionOrdering`、`TestResourcesSelfHostedCapacity`、`TestResourcesProjectIsolation`、`TestResourcesGrowth`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceMultiTargetConcurrency`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingPauseReportsSegmentID`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityStatusSnapshotFields`、`TestObservabilityBlockedByPriority`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationTwoProjectIsolation`、`TestObserveIsolationConcurrentReads`，`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveViewsDefaultDisabled`、`TestObserveViewsEnabledSurface`、`TestObserveTrainsValidation`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesRequireExplicitValidProject`、`TestObserveRoutesResolveProjectMapErrors`、`TestObserveTrainsPartialFailureUnknownEntry`、`TestObserveTrainsAllFailedAndConfigErrors`、`TestObserveTrainsRequiresExplicitProjectAndAccept`、`TestObserveTrainTargetDecodeAndErrors`、`TestObserveRoutesAcceptNegotiationAndHeaders`，`internal/observe/views_test.go` 的 `TestProjectTrainViewEmptyCollections`，`internal/observe/reader_test.go` 的 `TestManagerTrainReaderResolvesProjectAndClearsRequestProject`、`TestManagerTrainReaderMapsDownstreamErrorsToAppErr`、`TestProjectListerReturnsSortedRegisteredProjects`，`internal/observe/http_contract_test.go` 的 `TestObserveAcceptNegotiation`、`TestObserveAppErrShapesAndDevflowURNPrefix`、`TestObserveErrorMappingFromStatusAndAppErr`、`TestObserveErrorMappingLegacyCodesToFinalCatalog`、`TestObserveHeaderHelpersAndETagMatching`、`TestObserveTrainViewETagIgnoresOnlySegmentAge`，`internal/observe/types_test.go` 的 `TestObserveTypesSchemasAndJSONShapes`） | L1、L2 | REQ-observability-001、REQ-observability-002 |
| observe changes 事件投影与事件游标（`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsCursorReplayAndReconnect`、`TestMCPEventsMaxAgeTruncated`、`TestMCPEventsUnknownAndAheadCursor`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestEventsTimeout`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/observe/changes_test.go` 的 `TestChangesParseCursorAndWait`、`TestObserveChangesHandlerLatestCursorNoEvents`、`TestObserveChangesLongPollProjectionAndHeaders`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesPreserveCursorExpiredAndTimeout`，`internal/observe/http_contract_test.go` 的 `TestObserveEventsPreserveCursorExpiredAndTimeout`、`TestObserveParseCursorWaitSinceAndDecodeTarget`、`TestObserveAcceptNegotiation`、`TestObserveHeaderHelpersAndETagMatching`、`TestObserveTrainViewETagIgnoresOnlySegmentAge`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsIncrementalPagination`、`TestObservabilityEventsLongPoll`、`TestObservabilityEventsPageBudget`、`TestObservabilityEventsWithoutPush`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`，`internal/observe/changes_test.go` 的 `TestChangesDecodeEventAndSchemaVersion`、`TestChangesProjectEventsOrderingAndPayload`、`TestChangesProjectEventsIncompatibleAndTruncation`、`TestChangesEventTypesAndErrors`、`TestObserveChangesCancelAndErrorMapping`、`TestObserveChangesWaitMeterMaskingAndCounting`、`TestObserveModuleChangesWiring`） | L2 | REQ-observability-003 |
| 合并列车事件类型、事件载荷与 L3 事件流（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`、`TestPauseResumePauseIntakeSchedulingAndLanding`，`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestExternalChangeVoidsOpenSegments`、`TestNonFastForwardLandingConflictReconciles`，`internal/host/l3/train_targets_followup_test.go` 的 `TestReportPerformance`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunEndingAfterDecision`、`TestRunAppearingAfterVoid`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsOpenActiveAndLiveEvent`、`TestMCPEventsArgumentFilters`、`TestMCPEventsTargetRemoved`、`TestMCPEventsHTTPWatchRemains`，`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/changes_test.go` 的 `TestObserveChangesLongPollProjectionAndHeaders`、`TestChangesEventTypesAndErrors`、`TestChangesProjectEventsOrderingAndPayload`、`TestChangesProjectEventsIncompatibleAndTruncation`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsIncrementalPagination`、`TestObservabilityEventsLongPoll`、`TestObservabilityEventsPageBudget`、`TestObservabilityEventsWithoutPush`，`internal/observe/types_test.go` 的 `TestObserveTypesSchemasAndJSONShapes`，`internal/host/l3/train_mcp_events_test.go` 的 `TestMCPEventStreamActiveAndEventCursor`、`TestMCPEventStreamConcurrentSubmitArrivesOnce`、`TestMCPEventStreamSegmentFilter`、`TestMCPEventStreamCloseCancel`，`internal/host/l3/train_watch_test.go` 的 `TestEventStreamIdleWakesOnSubmitCancelLand`） | L2、L3 | REQ-observability-004 |
| 合并列车报告、指标目录与 observe 指标端点（`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveReportContract`、`TestObserveReportEmptyView`，`internal/testkit/l2/observe/observe_report_totals_test.go` 的 `TestObserveReportTotalsFullWindowBeyondLimit`，`internal/observe/handlers_test.go` 的 `TestObserveReportMinimalContractAndSinceValidation`、`TestObserveReportFullViewSingleAndCrossTarget`、`TestObserveReportPartialFailureErrors`、`TestObserveReportAllFailedAndConfigErrors`、`TestObserveReportSinceTargetAndProjectValidation`，`internal/observe/metrics_endpoint_test.go` 的 `TestObserveMetricsEndpointPrometheusContentTypeAndEmpty`、`TestObserveMetricsEndpointProjectAndTargetFilters`、`TestObserveMetricsEndpointFailureAndDisabled`、`TestObserveMetricsEndpointAcceptNegotiation`、`TestObserveMetricsReportSamplesPrometheusAndFilters`，`internal/observe/metrics_collect_test.go` 的 `TestMetricsCollectGaugesFromStatusAndReportWithProjectLabels`、`TestMetricsCollectReportHistogramsValidatedAgainstCatalog`、`TestMetricsCollectProcessHistogramsFromReader`、`TestMetricsCollectAllProjectsAndProjectFilter`、`TestMetricsCollectPartialAndTotalFailure`、`TestMetricsCollectTimeoutAndAppErrMapping`，`internal/observe/prometheus_test.go` 的 `TestRenderPrometheusMetricFamiliesHelpAndType`，`internal/observe/otel_test.go` 的 `TestObserveOTelCallbackScopeAndInstrumentDefinitions`、`TestObserveOTelCallbackObservesProjectLabeledSamples`，`internal/metrics/catalog_test.go` 的 `TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata`、`TestCatalogUsesDevflowMetricNamesOnly`，`internal/train/report_test.go` 的 `TestReportValidationAndDefaultWindow`、`TestReportSegmentTags`、`TestReportFirstPassRates`、`TestReportChecksExcludesTargetHeadAndMedian`、`TestReportRetriesUrgentByEvents`、`TestReportBreakagesOpenClosedAndWindow`、`TestReportChecksExcludeServiceCancelledRuns`、`TestReportAggregateCoversFullWindowBeyondLimit`，`internal/host/l3/train_targets_followup_test.go` 的 `TestReportPerformance`、`TestRunFollowupMetricsAllowWorkflowRunAttempt`，`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/testkit/l2/train/run_after_test.go` 的 `TestRunEndingAfterDecision`、`TestRunAppearingAfterVoid`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityReportHistory`、`TestObservabilityReportTagPassThrough`，`internal/testkit/l2/observe/observe_metrics_test.go` 的 `TestObserveMetricsEndpointContract`、`TestObserveMetricsPrometheusFormat`，`internal/testkit/l2/observe/observe_report_metrics_counters_test.go` 的 `TestObserveReportMetricsGaugesAndHistograms`、`TestObserveReportMetricsSnapshotGauges`、`TestObserveReportMetricsProcessHistograms`、`TestObserveCountersFlows`，`internal/testkit/l2/observe/observe_otel_test.go` 的 `TestObserveOTelManualReaderContract`、`TestObserveOTelSkipRegistrationAndUnregister`、`TestObserveOTelRaceSafety`，`internal/observe/metrics_endpoint_test.go` 的 `TestObserveMetricsEndpointObserveCounters`，`internal/observe/metrics_collect_test.go` 的 `TestMetricsCollectTargetFilter`、`TestMetricsCollectSortsAndCopiesSamples`、`TestMetricsCollectReportGaugesAndGate`、`TestMetricsCollectReportHistogramsValidated`、`TestMetricsCollectObserveCountersFilters`，`internal/observe/metrics_report_real_test.go` 的 `TestMetricsCollectRealReportHistogramsAccepted`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareRecordsOperationAndWaitHistograms`、`TestObserveMiddlewareProjectResolutionAndSkipRules`、`TestObserveMiddlewareCountersOnlyObserveOperations`、`TestObserveMiddlewareRegistersOnAPIEndpoint`、`TestObserveMiddlewareDefaultDisabledAndMetricsDisabledNotRegistered`，`internal/observe/prometheus_test.go` 的 `TestRenderPrometheusHistogramBucketsSumCount`、`TestRenderPrometheusLabelEscapingSortingAndProject`、`TestRenderPrometheusFloatFormatting`、`TestObserveMetricsCounterPrometheusAndOTel`，`internal/observe/otel_test.go` 的 `TestObserveOTelUnregisterOnStopAndNoRegisterWhenDisabled`、`TestObserveOTelReportGaugesProjectAndTarget`、`TestObserveOTelObserveCountersProjectAttributes`，`internal/observe/counters_test.go` 的 `TestObserveCountersAddAndSamples`、`TestObserveCountersConcurrentAndValidation`，`internal/observe/report_test.go` 的 `TestReportProjectTargetAndTotals`、`TestReportComputeTotalsMedianAndBreakage`、`TestReportResolveSinceBoundaries`、`TestReportTargetListAndValidation`，`internal/observe/module_test.go` 的 `TestObserveModuleMetricsDisabledSkipsRouteAndOTel`，`internal/metrics/catalog_test.go` 的 `TestCatalogHistogramBucketsMatchReference`、`TestCatalogLabelEnumsAndProjectConstraint`、`TestCatalogLookupAndCopies`、`TestValidProject`、`TestValidLabelsRejectsMissingProjectAndWrongEnums`，`internal/metrics/coverage_recorder_test.go` 的 `TestRecorderBoundaryPlacementEveryHistogram`、`TestRecorderStableOrderAcrossInsertionOrders`、`TestRecorderConcurrentValidSamplesAndInvalidDrops`、`TestRecorderHistogramsEmptyInitially`，`internal/metrics/module_test.go` 的 `TestMetricsModuleDescriptorProvidesRecorderAndReader`、`TestMetricsModuleWithoutMeterProvider`、`TestMetricsModuleUsesMeterProvider`、`TestMetricsModuleNotInProcessRegistry`，`internal/metrics/noop_test.go` 的 `TestNoopDiscardsAndReturnsEmpty`，`internal/metrics/otel_test.go` 的 `TestRecorderOTelSynchronousHistogramAndFallback`、`TestRecorderOTelLazyInstrumentCreation`、`TestRecorderOTelEveryHistogramRecords`、`TestRecorderOTelCreatesInstrumentsLazilyAfterValidation`、`TestRecorderOTelConcurrentCreationRecordsAllMetricsAndSerializes`、`TestRecorderOTelFailureProviderStillRecordsInProcess`，`internal/metrics/recorder_test.go` 的 `TestRecorderRecordsCumulativeBuckets`、`TestRecorderRejectsUnknownMetricWrongKindInvalidLabelsAndValues`、`TestRecorderRequiresProjectLabelAndValidOwnerRepo`、`TestRecorderConcurrent`、`TestRecorderHistogramsSortedAndCopied`，`internal/metrics/wait_test.go` 的 `TestWaitMeterSequentialConcurrentNilAndContext`，`internal/host/l3/train_watch_test.go` 的 `TestMCPWatchMetricsExcludeWatch`、`TestMCPWatchMetricsExcludeSubscription`） | L1、L2、L3 | REQ-observability-005 |
| 合并列车与 observe 生效配置、target 来源与脱敏（`internal/host/train_config_test.go` 的 `TestTrainConfigAllKeysGlobalAndProject`、`TestEffectiveTrainConfigPrecedenceAndIsolation`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`，`internal/observe/http_contract_test.go` 的 `TestObserveCauseTextRedactsCredentials`，`internal/testkit/l2/observe/observe_views_test.go` 的 `TestObserveTrainsContract`、`TestObserveViewsTwoProjectIsolation`，`internal/observe/handlers_test.go` 的 `TestObserveTrainsFullFleetView`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsAutoRegistersTarget`、`TestMCPEventsDisallowedAndMissingTarget`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityConfigSourcesAndCredentials`、`TestObservabilityResponsesExcludeToken`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationNoGitHubCredentials`） | L1、L2、L3 | REQ-observability-006 |
| 手动对账 `train.sync`，以及 observe 继续只读（`internal/train/sync_test.go` 的 `TestSyncWaitsForTickAndReturnsPostTickCursorAndObservedAt`、`TestSyncTimeoutReturns504AndKeepsState`、`TestSyncResultWinsOverTimeout`、`TestSyncRecoversInvalidTarget`、`TestSyncValidationAndUnregisteredTarget`、`TestSyncProjectIsolation`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestEventsTimeout`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilitySyncReturnsCursor`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`、`TestObserveIsolationConcurrentReads`） | L1、L2 | REQ-observability-007 |
| MCP events 订阅、事件提示与按位置回读（`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsOpenActiveAndLiveEvent`、`TestMCPEventsArgumentFilters`、`TestMCPEventsCursorReplayAndReconnect`、`TestMCPEventsMaxAgeTruncated`、`TestMCPEventsUnknownAndAheadCursor`、`TestMCPEventsInvalidArgumentsBeforeGuard`、`TestMCPEventsDisallowedAndMissingTarget`、`TestMCPEventsAutoRegistersTarget`、`TestMCPEventsTargetRemoved`、`TestMCPEventsHTTPWatchRemains`、`TestMCPEventsToolsListOmitsWatch`，`internal/testkit/l2/train/contract_manifest_test.go` 的 `TestContractManifestEventsList`、`TestContractManifestEventGuardAndServer`，`internal/testkit/l2/train/entry_equivalence_test.go` 的 `TestEntryEquivalenceWatchStream`、`TestEntryEquivalenceEmptyResultsAcrossSubscriptions`，`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/handlers_test.go` 的 `TestObserveNoMCPToolsOrOperationsResources`，`internal/observe/module_test.go` 的 `TestObserveModuleStartStopAndNoMCPResources`、`TestObserveModuleDescriptorCapabilitiesAndNoDispatcher`、`TestObserveModuleRequiresEnabledOption`、`TestObserveModuleViewsWiringNoResources`，`internal/testkit/l2/observe/observability_stream_report_test.go` 的 `TestObservabilityEventsWithoutPush`，`internal/testkit/l2/observe/isolation_test.go` 的 `TestObserveIsolationCancellationAndTimeouts`、`TestObserveIsolationConcurrentReads`，`internal/observe/reader_test.go` 的 `TestObservePackageDoesNotImportDispatcherOrProblem`，`internal/testkit/l2/train/cancel_test.go` 的 `TestWriteTimeoutLongPollWatchAndStream`，`internal/host/l3/train_mcp_events_test.go` 的 `TestMCPEventStreamProtocolHeadersAndRefusals`、`TestMCPEventStreamActiveAndEventCursor`、`TestMCPEventStreamConcurrentSubmitArrivesOnce`、`TestMCPEventStreamAutoRegisterDeletionAndIsolation`、`TestMCPEventStreamSegmentFilter`、`TestMCPEventStreamRestartKeepsCursor`、`TestMCPEventStreamCloseCancel`，`internal/host/l3/train_mcp_reconnect_test.go` 的 `TestMCPReconnectOverflowTailLoss`、`TestMCPEventStreamReconnectMissedOnce`、`TestMCPEventStreamTrimmedEventAndEventsPages`、`TestMCPEventStreamCursorExpiredAndCleanedPosition`、`TestMCPEventStreamSlowConsumer`，`internal/host/l3/train_watch_test.go` 的 `TestHTTPWatchCloseCancelUnregistersWatchers`、`TestHTTPWatchWriteFailureUnregistersWatcher`、`TestHTTPWatchEventStreamWriteFailureUnregisters`、`TestHTTPWatchEventStreamStopDrainWithinFiveSeconds`、`TestMCPWatchMetricsExcludeWatch`、`TestMCPWatchMetricsExcludeSubscription`、`TestEventStreamIdleWakesOnSubmitCancelLand`、`TestWriteTimeoutWatchAndLongPoll`） | L2、L3 | REQ-observability-008 |
| 历史与事件保留期清理（`internal/testkit/l2/train/retention_test.go` 的 `TestRetention`，`internal/testkit/l1/train/db_constraints_test.go` 的 `TestDBCascadeCleanupDeletesChildren`、`TestDBEventSequenceSurvivesCleanup`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsMaxAgeTruncated`、`TestMCPEventsUnknownAndAheadCursor`，`internal/testkit/l2/observe/observe_report_changes_test.go` 的 `TestObserveChangesContract`，`internal/observe/handlers_test.go` 的 `TestObserveRoutesPreserveCursorExpiredAndTimeout`，`internal/observe/http_contract_test.go` 的 `TestObserveEventsPreserveCursorExpiredAndTimeout`，`internal/host/l3/train_mcp_reconnect_test.go` 的 `TestMCPEventStreamCursorExpiredAndCleanedPosition`） | L1、L2、L3 | REQ-observability-009 |
| 合并段提交、接收时间与关联标识（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/submit_accepted_at_test.go` 的 `TestSubmitAcceptedAtNonUTCClock`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceSubmitStartsCheck`） | L2、L3 | REQ-queue-001、REQ-queue-010 |
| 同 target 接收顺序与多 target 并发（`internal/host/l3/train_normal_journey_test.go` 的 `TestNormalJourney`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesMultiTargetContention`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesMultiTargetAdmission`） | L1、L2、L3 | REQ-queue-002 |
| 落点校验、线性历史与同分支未落地拒绝（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestConcurrentSubmitStaleBaseLinearAndBranchInvariants`，`internal/host/l3/train_branch_invariants_test.go` 的 `TestBranchInvariants`，`internal/testkit/l1/train/linear_hostile_test.go` 的 `TestLinearHostileGitConfig`） | L1、L3 | REQ-queue-003、REQ-queue-004、REQ-queue-009 |
| 取消未落地合并段与级联回退（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestCancelCascade`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingCancelLaterSegmentSucceeds`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`） | L2、L3 | REQ-queue-005、REQ-queue-006 |
| 紧急插入与插入点校验（`internal/host/l3/train_external_urgent_test.go` 的 `TestUrgentInsertionAndBreakageLifecycle`、`TestUrgentInsertAtTargetHeadVoidsOpenQueue`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingEndToEnd`、`TestUnknownLandingUrgentSubmitResponses`） | L2、L3 | REQ-queue-007、REQ-queue-008 |
| target 默认值与允许模式（`internal/host/train_config_test.go` 的 `TestEffectiveTrainConfigAllowedTargetsDefault`、`TestTrainConfigInvalidKeys`、`TestTrainConfigAllKeysGlobalAndProject`、`TestTrainConfigValidBoundaries`，`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSegmentAndTargetRules`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`，`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsAutoRegistrationAndDisallowed`、`TestDynamicTargetsRecoveryFirstCall`、`TestDynamicTargetsMaxTargets`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformanceMultiTargetConcurrency`） | L1、L2、L3 | REQ-targets-001、REQ-targets-002 |
| target 自动纳入、拒绝与上限（`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsAutoRegistrationAndDisallowed`、`TestDynamicTargetsRecoveryFirstCall`、`TestDynamicTargetsMaxTargets`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsAutoRegistersTarget`、`TestMCPEventsDisallowedAndMissingTarget`，`internal/testkit/l1/train/checks_sources_test.go` 的 `TestChecksSegmentAndTargetRules`） | L1、L2、L3 | REQ-targets-003、REQ-targets-004 |
| target 记录保留与分支删除生命周期（`internal/host/l3/train_targets_followup_test.go` 的 `TestDynamicTargetsBranchRemovalLifecycle`，`internal/testkit/l2/train/mcp_events_test.go` 的 `TestMCPEventsTargetRemoved`） | L2、L3 | REQ-targets-005 |
| target 暂停与恢复，以及断枝保持（`internal/host/l3/train_cancel_concurrency_test.go` 的 `TestPauseResumePauseIntakeSchedulingAndLanding`、`TestPauseResumeKeepsBreakage`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestPauseResumeL2Path`，`internal/testkit/l2/train/unknown_landing_test.go` 的 `TestUnknownLandingPauseReportsSegmentID`，`internal/testkit/l2/train/failure_timeout_test.go` 的 `TestFailureTimeout`，`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpCanceledPauseStillApplies`、`TestGivenUpCanceledResumeStillApplies`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`） | L2、L3 | REQ-targets-006、REQ-targets-007、REQ-targets-008、REQ-targets-009 |
| 合并列车数据目录、锁、迁移备份与项目隔离（`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`、`TestTrainHostLockAndMigrate`、`TestTrainHostMigrateBackupAndFailure`、`TestTrainProjectIsolation`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureTwoProjectIsolation`，`internal/testkit/l1/train/linear_hostile_test.go` 的 `TestLinearHostileGitConfig`，`internal/host/l3/train_host_config_test.go` 的 `TestOldStateNotImported`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationGlobalDirectoriesAndRelocation`） | L1、L3 | REQ-train-operations-003 |
| 单服务 HTTP、MCP 与 events 入口及统一错误契约（`internal/testkit/l2/train/contract_manifest_test.go` 的 `TestContractManifestOpenAPI`、`TestContractManifestToolsList`、`TestContractManifestEventsList`、`TestContractManifestEventGuardAndServer`，`internal/testkit/l2/train/entry_equivalence_test.go` 的 `TestEntryEquivalenceOperationsMatch`、`TestEntryEquivalenceWriteOperationsMatch`、`TestEntryEquivalenceProblemDocuments`、`TestEntryEquivalenceWatchStream`、`TestEntryEquivalenceEmptyResultsAcrossSubscriptions`，`internal/testkit/l2/train/mcp_error_contract_test.go` 的 `TestMCPErrorReplayAppErrorAndScalarLiterals`，`internal/testkit/l2/train/mcp_missing_body_test.go` 的 `TestMCPMissingBodyReturnsOperationError`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostOpenAPIAndMCPTools`、`TestTrainHostHTTPProjectScope`、`TestTrainHostDisabledDefaultBaseline`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainProjectIsolation`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostHealthReadyAndLegacyTools`、`TestTrainHostDisabledMigrateAndFingerprint`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareReplayAccounting`，`internal/observe/reader_test.go` 的 `TestObservePackageDoesNotImportDispatcherOrProblem`，`internal/observe/http_contract_test.go` 的 `TestObserveAppErrShapesAndDevflowURNPrefix`、`TestObserveErrorMappingFromStatusAndAppErr`、`TestObserveErrorMappingLegacyCodesToFinalCatalog`，`internal/testkit/l2/train/mcp_error_contract_test.go` 的 `TestMCPErrorPreReplayRefusalsStayPlainText`、`TestMCPErrorResultCapStaysPlainText`、`TestMCPErrorUnknownToolIsProtocolError`，`internal/testkit/l2/train/entry_equivalence_test.go` 的 `TestEntryEquivalenceScalarLiteralsAndProjectRules`） | L2、L3 | REQ-train-operations-004 |
| train 与 observe 配置加载、项目覆盖和校验（`internal/testkit/l2/train/config_reload_test.go` 的 `TestConfigReload`，`internal/host/train_config_test.go` 的 `TestTrainConfigDefaultsAndEffective`、`TestTrainConfigAllKeysGlobalAndProject`、`TestTrainConfigEnabledDefaultAndExplicit`、`TestTrainConfigEnabledInvalidValues`、`TestTrainConfigEnabledProjectRejected`、`TestEffectiveTrainConfigPrecedenceAndIsolation`、`TestEffectiveTrainConfigUnmatchedOverrideIgnored`、`TestTrainConfigInvalidKeys`、`TestTrainConfigInvalidValues`、`TestTrainConfigErrorOrdering`，`internal/host/config_observe_test.go` 的 `TestConfigObserveDefaults`、`TestConfigObserveValidationErrors`、`TestConfigObserveMetricsRequiresEnabled`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureConfigAndBridge`，`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostDisabledWithOverrides` 以及已记录 train 迁移后显式关闭仍正常启动并保留休眠 schema 的行为测试，`internal/observe/config_test.go` 的 `TestObserveOptionsDefaultsAndValidation`） | L1、L2、L3 | REQ-train-operations-005 |
| 单一监听、回环边界与端点（`internal/host/config_test.go` 的 `TestConfigDefaultsOnlyRules`、`TestConfigDottedListenerKeys`，`internal/host/start_test.go` 的 `TestStartAddrAndLock`，`internal/host/http_test.go` 的 `TestListenerEndpoints`、`TestListenerLocalHostname`，`internal/observe/module_test.go` 的 `TestObserveModuleRegistersFiveAPIRoutes`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigBoundaryValues`，`internal/host/l3/train_fixture_test.go` 的 `TestTrainFixtureProcessLifecycle`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationLoopbackOnlyListening`，`internal/host/l3/startup_test.go` 的 `TestStartupHostGuard`，`internal/observe/module_test.go` 的 `TestObserveModuleRegistersFourJSONRoutesWhenMetricsDisabled`、`TestObserveModuleMetricsDisabledSkipsRouteAndOTel`、`TestObserveModuleRequiresEnabledOption`、`TestObserveModuleViewsWiringNoResources`、`TestObserveModuleReportWiring`，`internal/observe/middleware_test.go` 的 `TestObserveMiddlewareOperationOfFiltering`） | L1、L2、L3 | REQ-train-operations-006 |
| 崩溃恢复、持久化意图对账与数据库约束（`internal/host/l3/train_crash_recovery_test.go` 的 `TestCrashRecoveryLandWalkthrough`、`TestCrashRecoveryLandNotApplied`、`TestCrashRecoveryCheckRequestCreate`、`TestCrashRecoveryLandingCleanupActions`、`TestCrashRecoveryCancelRun`、`TestCrashRecoveryRerunFailedJobs`、`TestCrashRecoveryPreservesAcceptedSegments`，`internal/testkit/l1/train/db_constraints_test.go` 的 `TestDBConstraintsSchemaMetadata`、`TestDBPartialUniqueAndRuntimeDedup`、`TestDBCascadeCleanupDeletesChildren`、`TestDBEventSequenceSurvivesCleanup`，`internal/testkit/l1/train/resources_test.go` 的 `TestResourcesRestartRebuild`） | L1、L3 | REQ-train-operations-007 |
| GitHub 读取、runner 容量、重跑、不可达恢复与错误映射（`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsRequiredChecksRunnersAndRerun`、`TestGitHubFaults429RateLimitRecoversToFailure`、`TestGitHubFaultsActionRetryBackoffWindows`、`TestGitHubFaults5xxRetainsAndResumes`、`TestGitHubFaultsAuthErrorRetainsAndResumes`、`TestGitHubFaultsPageFailureRetainsAndResumes`、`TestGitHubFaultsPageFailureBoundedAndResumes`、`TestGitHubFaultsTimeoutRetainsAndResumes`、`TestGitHubUnreachableMatrix`，`internal/testkit/l2/train/resources_test.go` 的 `TestResourcesSelfHostedCapacity`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestPerformancePollInterval`，`internal/testkit/l2/train/status_availability_test.go` 的 `TestStatusAvailabilityWhileGitHubRequestIsSlow`、`TestCallerActionsWhileGitHubIsSlow`，`internal/train/sync_test.go` 的 `TestSyncMapsGitHubErrorsToProblems`、`TestSyncMapsBranchProtectedError`） | L1、L2 | REQ-train-operations-008、REQ-train-operations-010 |
| GitHub 凭据懒加载、缓存与脱敏（`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostDaemonManagedAndLayout`，`internal/external/token_test.go` 的 `TestTokenLazyAndCached`、`TestTokenFailureWrapsAuthAndRedacts`、`TestTokenConcurrentCallsShareCache`，`internal/observe/http_contract_test.go` 的 `TestObserveCauseTextRedactsCredentials`，`internal/host/l3/train_host_isolation_test.go` 的 `TestIsolationNoGitHubCredentials`，`internal/testkit/l2/observe/observability_test.go` 的 `TestObservabilityResponsesExcludeToken`，`internal/external/github/redact_test.go` 的 `TestRedact`，`internal/external/github/token_test.go` 的 `TestTokenRedaction`、`TestScrubTokensMasksMessageAndCurrentHead`，`internal/external/module_test.go` 的 `TestModuleRegistersGitHubTokenRedaction`，`internal/train/module_test.go` 的 `TestTrainModuleRegistersGitHubTokenRedaction`，`internal/train/runtime_errors_test.go` 的 `TestRuntimeErrorTokenShapeRedaction`） | L1、L2、L3 | REQ-train-operations-009 |
| 缺少或失效的 GitHub 凭据不阻止启动（`internal/host/l3/train_host_integration_test.go` 的 `TestTrainHostLazyAuth`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsAuthErrorRetainsAndResumes`、`TestGitHubFaults429RateLimitRecoversToFailure`，`internal/external/token_test.go` 的 `TestTokenFailureWrapsAuthAndRedacts`、`TestTokenLazyAndCached`，`internal/external/register_test.go` 的 `TestRegisterAuthenticatesOnce`、`TestRegisterCredentialsNotLeaked`） | L1、L3 | REQ-train-operations-011 |
| 不合法配置在监听前以退出码 2 失败（`internal/host/l3/train_host_lifecycle_test.go` 的 `TestTrainHostConfigErrorsMatrix`、`TestTrainHostConfigBoundaryValues`、`TestTrainHostDaemonManagedAndLayout`、`TestTrainHostLockAndMigrate`、`TestTrainHostMigrateBackupAndFailure`，`internal/host/config_test.go` 的 `TestConfigInvalidCases`，`internal/host/start_test.go` 的 `TestStartOrderAndLock`） | L1、L3 | REQ-train-operations-012 |
| 放弃请求时的执行语义与 `train.sync` 例外（`internal/testkit/l2/train/given_up_actions_test.go` 的 `TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog`、`TestGivenUpCanceledPauseStillApplies`、`TestGivenUpCanceledResumeStillApplies`、`TestGivenUpCanceledRetryStillApplies`、`TestGivenUpCanceledAcceptStillApplies`、`TestGivenUpCanceledSubmitStillAccepted`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubUnreachableMatrix`，`internal/train/given_up_actions_test.go` 的 `TestActorAbandonedQueuedCancelDoesNotVoid`、`TestPauseCanceledDuringCommitReturnsTrueResult`、`TestCancelCascadeRollsBackWhenContextCanceledBetweenSegments`） | L1、L2 | REQ-train-operations-013 |
| 慢 GitHub 或 git 时调用方动作及时生效（`internal/testkit/l2/train/status_availability_test.go` 的 `TestCallerActionsWhileGitHubIsSlow`、`TestStatusAvailabilityWhileGitHubRequestIsSlow`，`internal/testkit/l2/train/caller_actions_test.go` 的 `TestCancelReturnsWhileSyncTargetHeadReadIsSlow`、`TestPauseResumeL2Path`、`TestRetryFailedSegmentL2Path`、`TestAcceptFailedSegmentL2Path`，`internal/testkit/l2/train/performance_timeout_test.go` 的 `TestEventsTimeout`，`internal/testkit/l1/train/github_faults_test.go` 的 `TestGitHubFaultsTimeoutRetainsAndResumes`） | L1、L2 | REQ-train-operations-014 |

各旅程的端到端测试都在验收这一层。

“批准后直接上车”由 `internal/testkit/evals/scenarios` 的 `approval-reuse-*` 场景、`approval_reuse_test.go`、`engineer_land*.go`、`engineer_build_flow.go`、`architect_reviews.go` 等评测和 `testdata/records/` 金样覆盖，包含机械性冲突在合并段解决后直接上车、目标推进或作废后同一批准重建、合并段检查失败后先下车再重建的机械修正与实质缺陷分流（机械失败场景在失败合并段期间推进目标，并核对重建段采用最新 `next_base`）、实质冲突返回 architect、可选自定义 `same-change` 核对以及工作分支不可变；两个新场景各自配有定向反例测试，覆盖漏取消或取消错合并段、先下车后取消、改用重试、过早删除、未删除或复用旧合并段分支、漏问 architect 就上车、缺少 `returned`、产生新的送审或批准等偏离流程的动作。换 engineer 时的机械修正交出条款由 `handed-over` 场景覆盖：合并段分支上准备两个机械修正提交，交出时合并段分支留在登记的提交，工作分支仍指向批准的提交且不含这些修正，没有下车或取消，进度消息写明工作分支、合并段分支和各修正提交的标题，场景登记这一需求；只有接手的 engineer 用同一批准重建时从保留的合并段分支取来仍需要的修正这一部分仍不由评测场景覆盖，需要补评测场景的检查或登记为待办；手工验收列在 `tools/acceptance/checklist.md` 的 C-12。合并段未碰到测试失败的新分工由 `flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景及 `testdata/records/flaky-test-*.json` 金样覆盖，`flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 检查场景断言，覆盖 engineer 只通知+等待、architect 调查与两种 Bug issue 处理路径、五选一答复、重试再失败、答复前作废重建和 30 分钟时限。“改动身份的核对与保存”由 `internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go` 和 `internal/reconcile/rulesfile_test.go` 覆盖。

这两行对应的真实 devflow/train 和真实会话验收列在 `tools/acceptance/checklist.md` 的“批准后上车”一节，尚未执行；现有验收记录 `tools/acceptance/records/2026-12-20.md` 早于这项功能。

可选的分支保护与必需检查由 L1 测试覆盖：`internal/external/github/read_meta_test.go` 的 `TestRequiredChecksMergeAndSources` 覆盖保护端点 404、`required_status_checks` 为 `null`、字段省略或空对象以及 ruleset 无声明时返回 `All=true` 且无来源，声明必需检查时保留身份与来源，`TestRequiredChecksErrors` 覆盖保护端点和 ruleset 的错误传播以及 404 处理；`internal/testkit/fakegithub/write_protection_test.go` 的 `TestProtectionAndRulesetReads` 和 `TestPushRestrictionAndRequiredCheck422` 覆盖空必需检查保护或无保护时允许更新引用，声明必需检查且失败、排队或缺失时返回 422；`internal/train/landing_test.go` 的 `TestLandingRequiredStatusCheckProtected` 和 `TestLandingProtectionWithoutRequiredStatusChecks` 覆盖严格模式阻止落地与默认模式放行后正常落地；`internal/train/checks_test.go` 的 `TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun` 覆盖 `All=true` 且没有关联 push workflow 检查时目标检查保持 `checking`。真实 GitHub 分支保护和两种模式的验收见 `tools/acceptance/checklist.md` 的 F-15、F-17 和 A-9；未碰到测试失败的新分工见 F-18 至 F-21。

单元自己的限制开工依赖对 `Created`/`Reopened` 到 `dispatched` 计时的扣除由 `internal/reconcile/judge_unit_dispatch_test.go`、`internal/reconcile/judge_timing_test.go` 和 `internal/reconcile/rulesfile_flow_test.go` 覆盖，包括未满足时不超时、从依赖满足时起算、满足后再次不满足和恢复、历史多段与合并、无单元依赖不变、工作项和上车依赖不豁免，以及保留单元开工依赖缺口异常和其他计时行为；architect 的积压登记政策由 skill 文本检查、文档检查和覆盖映射核对。

## 错误与失败语义

- 收到没有建模的请求时，`FakeGitHub` 先记录，由它登记的清理函数在测试结束时报告，因为处理请求的协程不能直接结束测试。
- 测试失败时，`Harness` 输出最后的账、通知、异常和 `FakeGitHub` 的请求记录。
- 时而通过、时而失败的测试按失败处理，不用重试掩盖。

## 并发与事务边界

每个 `Harness` 有自己的临时目录、数据库、监听端口、时钟和替身，服务没有包级的可变状态，几个服务可以同在一个测试进程里。默认 `Harness` 首次 `Start` 的地址是 `127.0.0.1:0`，由 host 经 speed 的 `ListenerAddresses` 取得系统分配的绑定地址；之后未显式改地址的 `Start` 和 `Restart` 复用最近一次成功启动绑定到的地址（默认路径下就是首次绑定到的端口），测试持有的 URL、`FakeSession` 等客户端因此继续可达；`WithConfig` 显式给出的固定地址仍按原地址绑定，不被端口 0 覆盖。`testkit.Port` 和跨进程文件锁仍用于需要固定不可变地址的测试和进程夹具，例如 CLI、L3、`FakeSession` 以及占用或拒绝地址的测试，不再用于默认 `Harness` 的首次启动。`Port` 从系统临时端口范围之外选端口，优先 10000 至 19999；这个区间与系统临时端口范围重叠时，用 10000 至 65535 中系统范围以外的端口，仍不足时用 1024 以上系统范围以外的端口；读不到系统范围时用 20000 至 32000，始终排除缺省的服务端口 40700，并用文件锁占住到测试结束。沙箱仓库和代替的 `gh` 要设置进程的环境变量，所以用到它们的测试在同一个包里依次运行，包与包之间可以同时运行。L3 的每个测试用自己的数据目录和端口，不使用缺省的 40700。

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
| 回放的测试 | 已实现 | `internal/dashboard`、`internal/testkit/l2/dashboard`、`internal/testkit/scenarios/replayreads` |
| Needs you 与 Agent anomalies 分区 | 已实现 | `internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/webfs_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/waits_test.go`、`internal/testkit/l2/dashboard/telemetry_test.go` |
| 默认折叠区块与单元卡片摘要的测试 | 已实现 | `internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| Units 看板优先级、列折叠、Top blockers 与任务行 blocked 计数的测试 | 已实现 | `internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/render_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| Statistics 图表与 `outcomes` 的测试 | 已实现 | `internal/dashboard/stats_test.go`、`internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/dashboard/trend_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/reported_content_test.go` |
| 决策分类和异常历史汇总的测试 | 已实现 | `internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/convergence_test.go` |
| 决策分类和异常收敛面板的页面测试 | 已实现 | `internal/dashboard/homepage_decisions_test.go`、`internal/dashboard/homepage_anomaly_convergence_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 刷新性能、刷新控件与无障碍的测试 | 已实现 | `internal/dashboard/refresh_performance_test.go`、`internal/dashboard/accessibility_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 顶部总览条、状态提示、单项目去重和 Sessions 健康分组的测试 | 已实现 | `internal/dashboard/homepage_overview_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/overview_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/waits_test.go`、`internal/testkit/l2/dashboard/telemetry_test.go` |
| Trains 面板的测试 | 已实现 | `internal/dashboard/trains_panel_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 统计的测试 | 已实现 | `internal/stats`、`internal/testkit/l2/stats`、`internal/testkit/scenarios/stats`、`internal/host/l3` |
| 引入于、代码追溯和缺陷来源的测试 | 已实现 | `internal/ledger`、`internal/reconcile`、`internal/stats`、`internal/testkit/l2/stats`、`internal/testkit/scenarios/stats`、`internal/testkit/scenarios/anomalies`、`internal/testkit/evals/scenarios` |
| 回放、统计和缺陷来源的性能测试 | 已实现 | `internal/testkit/perf` |
| 规模上限的测试 | 已实现 | `internal/reconcile`、`internal/testkit/scenarios/anomalies`、`internal/testkit/evals/scenarios` |
| 复查提示的测试 | 已实现 | `internal/reconcile/rules/advisories_test.go`、`internal/reconcile/judge_advisory_test.go`、`internal/reconcile/rulesfile_test.go`、`internal/reconcile/rulesfile_flow_test.go`、`internal/dashboard/render_test.go` |
| 改动身份与批准后上车的测试 | 已实现 | `internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go`、`internal/reconcile/rulesfile_test.go`、`internal/testkit/evals/scenarios/approval_reuse_test.go` |
| 可选分支保护与必需检查的测试 | 已实现 | `internal/external/github/read_meta_test.go`、`internal/testkit/fakegithub/write_protection_test.go`、`internal/train/landing_test.go`、`internal/train/checks_test.go` |
| 合并列车工作流程的评测场景 | 未实现 | REQ-workflow-063、REQ-engineer-052、REQ-engineer-054、REQ-engineer-055、REQ-architect-063 仍登记在 `internal/testkit/evals/scenarios/run_test.go` 的 `deferredEvaluationRequirements`；后续补充的目标不存在或未登记的处理、放行后读状态发现必需检查保护、已批准单元登记等待记录被服务拒绝和 `Unboarded` 下车单元同一批准重新上车不得登记的 skill 限制，以及接手的 engineer 从保留的合并段分支取来仍需要的修正，也需要补进评测场景或保持登记为待办；REQ-engineer-053 和 REQ-architect-064 已由 `flaky-test-engineer-replies`、`flaky-test-engineer-paused`、`flaky-test-engineer-voided`、`flaky-test-architect` 场景、`testdata/records/flaky-test-*.json` 金样、`flaky_triage_test.go` 的 `TestFlakyTestEngineerRepliesGoldenRecord`、`TestFlakyTestEngineerPausedGoldenRecord`、`TestFlakyTestEngineerVoidedGoldenRecord`、`TestFlakyTestArchitectGoldenRecord` 与场景检查覆盖（只通知+登记 `answer` 等待、不建 issue 或评论、不调用 train 写工具、architect 调查和两种 Bug issue 处理路径、五选一答复、重试再失败、答复前作废重建和 30 分钟时限），不再登记为待办；`handed-over` 场景已登记并检查换人时的机械修正交出要求（合并段分支留在登记提交、工作分支不含修正、进度消息写明分支和修正标题） |

REQ-reconcile-040 和 REQ-operations-021 的验收包含 Dashboard 显示，这部分由 Dashboard 数据接口的测试覆盖。`tools/acceptance/checklist.md` 新增的批准后上车检查项尚未在真实 devflow/train 和会话下执行，不表示已经通过。

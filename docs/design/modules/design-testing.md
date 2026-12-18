# testing 模块

`testing` 是 `internal/testkit` 和 `internal/clock` 的实现，为服务的测试提供时钟、GitHub 和会话的替身，以及用真实 git 建立的沙箱仓库。本文另外规定启动脚本和规则文件怎样测试、会话遵守流程的程度怎样评测，以及每条需求由哪一种测试覆盖。除了时钟接口，它的代码都不进入生产进程。推导和核对的规则写成不访问外部的函数，用随机组合检查；git 的行为用真实的 git 检查；会话会不会照流程做，只能让真实的会话面对设好的开局来看。

首次阅读依次看测试分层、走查和验证方法。替身的接口、故障注入的表和覆盖映射供查阅。

## 职责

- 定义时钟接口，给生产代码提供真实时钟，给测试提供手动推进的时钟。
- 提供 `FakeGitHub`，保存测试设定的 issue、评论、PR 和 CI，记录收到的每个请求，并能模拟故障。
- 提供 `SandboxRepo`，用真实 git 建立远端、几个克隆和 worktree，模拟落地、强制更新和直接推送。
- 提供 `FakeSession`，作为 MCP 客户端带着请求头调用工具，包括查询[通知](../../glossary.md)。
- 提供 `Harness`，装配服务的全部或一部分，能中断之后用同一个数据目录重新启动。
- 用测试保证模块之间的依赖方向，以及服务对 GitHub 和用户的仓库只读。
- 规定启动脚本和规则文件的测试、会话的评测和验收各用什么办法。
- 维护每条需求到测试的覆盖映射。

### 非职责

- 定义规则。测试的预期来自需求和各模块的设计文档。
- 证明 GitHub、Claude Code 和 merge-train 的实际行为。替身只按设计依据的行为应答，实际行为由验收检查。
- 运行 CI。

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
func WithTimeout(d time.Duration) Option               // Settle 与 WaitFor 的等待上限，缺省 10 秒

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

`Settle` 和时钟一起代替等待：测试推进时钟，再等全部后台工作处理完，不使用 `time.Sleep`。各模块后台工作的执行者提供 `Idle`，`Settle` 用它判断是否处理完。它只报告状态，不改变服务的行为。

`Elapse` 按 `external.poll-interval` 和 `reconcile.interval` 中较小的间隔一步步推进，每一步之后 `Settle`。比一步短的定时，例如重试退避和立即核对前等待的 5 秒，在步尾一并到期，不逐个发生；要精确观察短定时，用 `Clock().Advance(短时长)` 再 `Settle`。一次 `Advance` 几小时相当于电脑休眠，服务会记下这段时间没有运行。

`FakeGitHub` 只应答 [external](design-external.md) 用到的读取接口，支持分页和条件请求。收到写请求或者没有建模的读取时，它应答失败并让测试失败，服务对 GitHub 只读因此由每个测试顺带检查。`external` 增加一种读取时，在同一次改动里补上它。

`SandboxRepo` 的 `origin` 写成 GitHub 的地址，由测试专用的 git 配置用 `url.file://<目录>/.insteadOf` 指到本地的裸仓库，登记项目和抓取走的代码与生产相同。读取远端地址要用 `git config --get remote.origin.url`，`git remote get-url` 返回的是改写之后的目录。提交使用固定的作者和时间，同样的步骤得到同样的提交编号。`gh` 由一个只输出固定凭据的程序代替。

`FakeSession` 不自己定时查询，也不自动行动，什么时候查询、接着做什么由测试决定。`Export` 的请求体由测试用 OTLP 的 protobuf 定义（[REF-otlp](../../references.md)）构造，指标和事件的名字与属性照 Claude Code 的说明（[REF-claude-code-monitoring](../../references.md)）；用 `Connect` 得到、没有登记名字的 `FakeSession` 发出的就是还没有登记的标识。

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
    AC["验收<br/>真实的服务、会话、merge-train 和 GitHub"]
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
| 脚本测试 | 启动脚本给出的环境变量和命令行参数，启动环境和 `--settings` 的 `env` 里同一组遥测变量、退出开关时两处都不设，以及 `OTEL_RESOURCE_ATTRIBUTES` 的追加，MCP 配置引用的变量脚本都已设定，服务没有运行、角色写错、新启动没有写会话名时报错；目录名和会话名有空格、大小写和下划线；恢复时把会话名或会话编号原样交给 Claude Code；角色说明只在恢复时写明接替原来的名字，加了 `--fork-session` 的不写 |
| 评测 | 会话在一种开局下做了什么，次序对不对，有没有做不该做的 |
| 验收 | 各个旅程，以及只有真实的 Claude Code、merge-train 和 GitHub 才能说明的行为 |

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
| L1 | 短时间送来超过队列上限的遥测 | 超出的按 `queue-full` 计数丢弃，应答的 `partial_success` 写明条数；会话的登记照常 |
| L2 | 用 gzip 压缩的请求、错误的 `Content-Type`、超过 4 MiB 的请求体、解不开的请求体、不带 `devflow.session` 的请求 | 依次得到 200、415、413、400，以及写明丢弃条数的部分成功 |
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

`FakeGitHub` 拒绝写请求。测试结束时，`SandboxRepo` 另外比较用户的克隆：分支、标签、worktree、暂存区和工作树的文件，除了测试自己做的改动都必须不变；远端跟踪分支只有目标分支的可以前进；不得多出 `FETCH_HEAD`。

### 规则文件

随 skill 交付的 `rules.yaml` 用服务自己的解析代码读取，再与需求里的表逐行比对：每一步的时限和接收者，另一方加倍的时限，每件事的前一件事，三个条件，issue 的状态和由谁改，以及四种等待记录各有时限。再用 L0 的核对函数走一遍从建立到收尾的正常经过，包括退回、下车、换 engineer、撤回和重新开始，全过程不得出现异常。

### 性能

在 1 万个条目、10 万个事件的账上测量[性能目标](../architecture.md#性能与容量目标)里的查询，在 L2 测量从登记到能查询到通知的时间。

遥测的影响在同一套测量里比较：以平时 10 倍的速率持续送遥测，同时连续登记事件，会话登记的写入延迟 P99 与不送遥测时相比，增加不超过[性能目标](../architecture.md#性能与容量目标)写的 100 毫秒，单次登记不超过 250 毫秒。

查询的测量由 `make perf` 运行，不在必需检查里；GitHub 上用手动触发的 `perf` workflow。造账的代码在必需检查里用小的规模、不带竞态检测运行，`Measure` 的自测带竞态运行，免得它们过时。`make perf` 的测试超时是 45 分钟，`perf` workflow 的 job 超时是 60 分钟；同一性能包里为后续测量的完整造账共用这个上限。造账结束时记录装配全部模块后第一次 `Settle` 的用时，也就是首次核对整本账的用时。

### 评测

评测给一个真实的会话设好开局：角色和会话名，账上有哪些条目和通知，仓库和 issue 是什么样子。devflow 服务是真实的，配沙箱仓库和 `FakeGitHub`；会话用的 `gh` 和 merge-train 的 `train.*` 工具由记录调用的替身代替，对方会话的消息由脚本发送。替身 `gh` 除了记录调用，还通过测试的控制接口，把 issue 的建立、开关、关闭原因、标签、上下级和评论写进同一个 `FakeGitHub`，查询也从它取得，否则会话关了 issue，服务仍会当作开着。这些改动不经过 GitHub API，所以服务发出的写请求仍然一律使测试失败。`train.*` 的替身按场景给出结果，结果是落地时调用 `SandboxRepo.Land`。会话做完之后，从会话记录、账和替身的记录取出全部动作，检查做了什么、次序对不对、有没有做不该做的。

同一个开局运行几次，次序和禁止性的要求每次都要满足，其余按场景写明的比例判断。skill 修改之后和更换模型时重新运行。

### 验收

在一个测试仓库里用启动脚本启动真实的会话，配合真实的 devflow、merge-train 和 GitHub，走完各个[旅程](../../prd/README.md#旅程)。下面几件只能这样验证：空闲的会话每 10 分钟自己查询一次，没有新通知时不输出文字，有通知时开始处理；名单上的名字与 Claude Code 里的会话名一致；`/clear`、压缩上下文和子 agent 的调用，以及清空和压缩之后定时任务只有一个，是新建立的；电脑休眠和服务停几小时之后，会话照常定时查询；恢复一个会话，包括改过名的、从选择列表里选中的和隔了很久的长会话，它带着新标识和正确的项目，自己接替原来的名字，查询通知，定时任务只有一个，是新建立的。

下面几件关于遥测的也只能在这一层验证：用启动脚本启动的会话、它的子 agent 和恢复之后的会话发出的遥测都归到同一个会话名下，保存的遥测里没有提示词和命令；停下服务时会话照常工作，恢复之后遥测照常到达；用户设置的 `env` 里没有遥测变量时、有同名变量时，以及另配了遥测出口时，服务都收到遥测；设了 `DEVFLOW_TELEMETRY=0` 的会话，Dashboard 标出没有收到遥测。

### 覆盖映射

每条需求恰好出现一次，写在主要覆盖它的测试上。

| 测试 | 层 | 需求 |
|---|---|---|
| 当前状态与依赖的推导 | L0 | REQ-ledger-018、REQ-ledger-019、REQ-ledger-020、REQ-ledger-021、REQ-ledger-024、REQ-ledger-025、REQ-ledger-026、REQ-notice-005 |
| 接收者的查表 | L0 | REQ-notice-002、REQ-notice-003、REQ-notice-004、REQ-notice-006、REQ-notice-009、REQ-notice-012、REQ-notice-013、REQ-notice-015、REQ-notice-016、REQ-notice-018、REQ-notice-019 |
| 核对外部与账 | L0 | REQ-reconcile-005、REQ-reconcile-006、REQ-reconcile-007、REQ-reconcile-008、REQ-reconcile-009、REQ-reconcile-010、REQ-reconcile-011、REQ-reconcile-012、REQ-reconcile-013、REQ-reconcile-014、REQ-reconcile-015、REQ-reconcile-042 |
| 核对流程规则与计时 | L0 | REQ-reconcile-019、REQ-reconcile-020、REQ-reconcile-021、REQ-reconcile-022、REQ-reconcile-023、REQ-reconcile-024、REQ-reconcile-025、REQ-reconcile-026、REQ-reconcile-027、REQ-reconcile-028、REQ-reconcile-029、REQ-reconcile-030、REQ-reconcile-041 |
| 核对自报内容 | L0 | REQ-reconcile-043、REQ-reconcile-044、REQ-reconcile-045、REQ-reconcile-046、REQ-reconcile-047、REQ-reconcile-048、REQ-reconcile-049、REQ-reconcile-051 |
| 说明原因之后还提不提出 | L0 | REQ-reconcile-036、REQ-reconcile-037、REQ-reconcile-038、REQ-reconcile-039 |
| 核对等待记录 | L0 | REQ-reconcile-052、REQ-reconcile-053、REQ-reconcile-054、REQ-reconcile-055、REQ-reconcile-056 |
| 随 skill 交付的规则文件 | L0 | REQ-workflow-033、REQ-workflow-034、REQ-workflow-035、REQ-workflow-036、REQ-workflow-037、REQ-workflow-051、REQ-workflow-056 |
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
| 登记项目与全部克隆 | L1 | REQ-operations-006、REQ-operations-007、REQ-operations-008、REQ-operations-009、REQ-operations-010、REQ-operations-011、REQ-operations-025、REQ-operations-026 |
| 对外部系统只读 | L1 | REQ-operations-005 |
| 读不到外部系统 | L1 | REQ-operations-018、REQ-operations-020、REQ-operations-021 |
| 外部变化到通知 | L1 | REQ-notice-007、REQ-notice-010、REQ-notice-014、REQ-notice-017 |
| 通知的保存与内容 | L1 | REQ-notice-011、REQ-notice-020、REQ-notice-021、REQ-notice-022、REQ-notice-023、REQ-notice-024、REQ-notice-028 |
| 异常的提出、消失与说明 | L1 | REQ-reconcile-001、REQ-reconcile-002、REQ-reconcile-003、REQ-reconcile-004、REQ-reconcile-016、REQ-reconcile-017、REQ-reconcile-018、REQ-reconcile-031、REQ-reconcile-032、REQ-reconcile-033、REQ-reconcile-035、REQ-reconcile-040、REQ-reconcile-050 |
| 查询与条目的写法 | L2 | REQ-ledger-035、REQ-ledger-036、REQ-ledger-037、REQ-ledger-038、REQ-ledger-040、REQ-ledger-041、REQ-ledger-043、REQ-ledger-079、REQ-ledger-080、REQ-reconcile-034 |
| 会话的识别、登记与改名 | L2 | REQ-session-001、REQ-session-003、REQ-session-004、REQ-session-005、REQ-session-006、REQ-session-007、REQ-session-008、REQ-session-009、REQ-session-010、REQ-session-011、REQ-session-014、REQ-session-019、REQ-session-020、REQ-session-021、REQ-operations-012 |
| 查询通知 | L2 | REQ-notice-001、REQ-notice-025、REQ-notice-026、REQ-notice-027、REQ-notice-030 |
| 几个项目同时使用 | L2 | REQ-operations-002 |
| Dashboard 的数据 | L2 | REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-006、REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-010、REQ-dashboard-011、REQ-dashboard-012、REQ-dashboard-013、REQ-dashboard-014、REQ-dashboard-015、REQ-dashboard-016、REQ-dashboard-020、REQ-dashboard-021、REQ-dashboard-022、REQ-operations-019 |
| 遥测的接收 | L2 | REQ-telemetry-001、REQ-telemetry-002、REQ-telemetry-003、REQ-telemetry-004 |
| Dashboard 的页面 | L2 | REQ-dashboard-001、REQ-dashboard-004、REQ-dashboard-005、REQ-dashboard-017、REQ-dashboard-019 |
| 单例、配置与监听 | L3 | REQ-operations-001、REQ-operations-013、REQ-operations-014 |
| 停止、重启与崩溃 | L3 | REQ-operations-003、REQ-operations-015、REQ-operations-016、REQ-operations-017 |
| 升级与数据损坏 | L3 | REQ-operations-024、REQ-operations-029 |
| 启动脚本 | 脚本测试 | REQ-session-015、REQ-session-016、REQ-telemetry-018、REQ-telemetry-019、REQ-telemetry-020 |
| 启动、恢复与压缩上下文 | 评测 | REQ-session-017、REQ-session-018、REQ-workflow-004、REQ-workflow-005、REQ-workflow-006、REQ-workflow-007、REQ-workflow-008、REQ-workflow-009、REQ-workflow-040、REQ-workflow-041 |
| 拆解与建立条目 | 评测 | REQ-workflow-001、REQ-workflow-002、REQ-workflow-003、REQ-workflow-012、REQ-architect-001、REQ-architect-003、REQ-architect-004 |
| 动作的次序与 issue 状态 | 评测 | REQ-workflow-010、REQ-workflow-011、REQ-workflow-013、REQ-workflow-015、REQ-workflow-016、REQ-workflow-018、REQ-workflow-019、REQ-workflow-045、REQ-workflow-046、REQ-workflow-048、REQ-workflow-050 |
| 收到通知与异常 | 评测 | REQ-workflow-020、REQ-workflow-022、REQ-workflow-023、REQ-workflow-024、REQ-workflow-025、REQ-workflow-026、REQ-workflow-039、REQ-workflow-043、REQ-workflow-044、REQ-workflow-049 |
| 待定事项与决策 | 评测 | REQ-workflow-027、REQ-workflow-028、REQ-workflow-029、REQ-workflow-030、REQ-workflow-047 |
| 等待记录的登记 | 评测 | REQ-workflow-052、REQ-workflow-053、REQ-workflow-054、REQ-workflow-055 |
| 服务停着时的工作 | 评测 | REQ-workflow-031、REQ-workflow-032 |
| architect 的计划、派发与答复 | 评测 | REQ-architect-005、REQ-architect-006、REQ-architect-007、REQ-architect-008、REQ-architect-009、REQ-architect-010、REQ-architect-011、REQ-architect-012、REQ-architect-013、REQ-architect-014、REQ-architect-015、REQ-architect-047、REQ-architect-049、REQ-architect-050 |
| architect 的评审 | 评测 | REQ-architect-016、REQ-architect-017、REQ-architect-018、REQ-architect-019、REQ-architect-020、REQ-architect-021、REQ-architect-022、REQ-architect-048 |
| architect 处理通知与异常 | 评测 | REQ-architect-023、REQ-architect-024、REQ-architect-025、REQ-architect-026、REQ-architect-027、REQ-architect-028、REQ-architect-029、REQ-architect-030、REQ-architect-031、REQ-architect-032、REQ-architect-033、REQ-architect-034、REQ-architect-035、REQ-architect-045 |
| architect 的收尾、撤回、重新开始与接手 | 评测 | REQ-architect-036、REQ-architect-037、REQ-architect-038、REQ-architect-039、REQ-architect-040、REQ-architect-041、REQ-architect-042、REQ-architect-043、REQ-architect-044、REQ-architect-046 |
| engineer 的接受派发与实施 | 评测 | REQ-engineer-001、REQ-engineer-002、REQ-engineer-003、REQ-engineer-004、REQ-engineer-005、REQ-engineer-006、REQ-engineer-007、REQ-engineer-008、REQ-engineer-009、REQ-engineer-010、REQ-engineer-011、REQ-engineer-044、REQ-engineer-045 |
| engineer 的送审与返工 | 评测 | REQ-engineer-012、REQ-engineer-013、REQ-engineer-015、REQ-engineer-016、REQ-engineer-017、REQ-engineer-018、REQ-engineer-042、REQ-engineer-043 |
| engineer 的上车、落地与失败 | 评测 | REQ-engineer-019、REQ-engineer-021、REQ-engineer-022、REQ-engineer-023、REQ-engineer-024、REQ-engineer-025、REQ-engineer-026、REQ-engineer-027、REQ-engineer-028、REQ-engineer-029、REQ-engineer-030、REQ-engineer-031 |
| engineer 的依赖变化、撤回与换人 | 评测 | REQ-engineer-032、REQ-engineer-033、REQ-engineer-034、REQ-engineer-035、REQ-engineer-036、REQ-engineer-037、REQ-engineer-038、REQ-engineer-039、REQ-engineer-040、REQ-engineer-041 |
| 纠正填错的内容 | 评测 | REQ-dashboard-018 |
| 空闲时的定时查询、名字与上下文 | 验收 | REQ-session-002、REQ-session-012、REQ-session-013、REQ-workflow-042 |
| 安装和更新 skill | 验收 | REQ-workflow-038、REQ-telemetry-021 |

各旅程的端到端测试都在验收这一层。

## 错误与失败语义

- 收到没有建模的请求时，`FakeGitHub` 先记录，由它登记的清理函数在测试结束时报告，因为处理请求的协程不能直接结束测试。
- 测试失败时，`Harness` 输出最后的账、通知、异常和 `FakeGitHub` 的请求记录。
- 时而通过、时而失败的测试按失败处理，不用重试掩盖。

## 并发与事务边界

每个 `Harness` 有自己的临时目录、数据库、监听端口、时钟和替身，服务没有包级的可变状态，几个服务可以同在一个测试进程里。端口取自系统临时端口范围之外，优先 10000 至 19999；这个区间与系统临时端口范围重叠时，用 10000 至 65535 中系统范围以外的端口，仍不足时用 1024 以上系统范围以外的端口；读不到系统范围时用 20000 至 32000。始终排除缺省的服务端口 40700。端口用文件锁占住到测试结束，重新启动时因此总能用回同一个端口。沙箱仓库和代替的 `gh` 要设置进程的环境变量，所以用到它们的测试在同一个包里依次运行，包与包之间可以同时运行。L3 的每个测试用自己的数据目录和端口，不使用缺省的 40700。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 时钟 | 已实现 | `internal/clock`、`internal/testkit/testclock` |
| 替身与沙箱仓库 | 已实现 | `internal/testkit`、`internal/testkit/fakegithub`、`internal/testkit/sandbox`、`internal/testkit/dbtest` |
| 随机组合与故障注入 | 已实现 | `internal/ledger`、`internal/notify/recipients`、`internal/reconcile`、`internal/testkit/scenarios`、`internal/testkit/l2`、`internal/host/l3` |
| 规则文件的测试 | 已实现 | `internal/reconcile/rulesfile_test.go`、`internal/reconcile/rulesfile_flow_test.go` |
| 脚本测试 | 已实现 | `skills/devflow-workflow/scripts/tests/run.sh` |
| 评测与验收 | 未实现 | — |
| 遥测的测试 | 未实现 | — |

REQ-reconcile-040 和 REQ-operations-021 的验收包含 Dashboard 显示，这部分由 Dashboard 数据接口的测试覆盖。

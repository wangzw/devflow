# external 模块

`external` 位于 `internal/external`，是最下层的业务模块，也是服务在本机执行 git 命令、访问项目克隆的唯一通道，并维护 `external` 与 `train` 共用的共享 GitHub 客户端。它保存[项目](../../glossary.md)的登记，定时观察每个项目的 issue、评论、PR、目标分支、CI、分支和 worktree，把看到的内容存成快照，把别的模块关心的变化追加成记录。它不认识条目和会话，也不判断看到的情况对不对。可以把它看成一个只会看和记的观察员：看到什么写什么，看不到时写明看不到。

先读核心概念、职责和外部接口契约，再读核心算法与流程开头的走查。核心数据结构和其余各节供实现和查证时使用。

## 核心概念

每个项目有三个来源，各看一部分，各自成功或失败：

| 来源 | 怎样读 | 看到什么 |
|---|---|---|
| `github` | GitHub REST API | issue、评论、PR、目标分支的 CI |
| `remote` | 在登记的克隆里执行 `git ls-remote` 和 `git fetch` | 远端的分支、目标分支的末端和新提交 |
| `clone` | 在本机的全部克隆里执行只读的 git 命令 | 本地的分支、worktree，包括没有推送的 |

每次观察得到两种结果。快照是最近一次看到的全部内容，每次覆盖，供对账与账比对。变化是值得告诉别的模块的事，只追加不修改，使用方按序号读取，所以服务重启之后不会漏掉。两者在同一个事务里写入。

多数变化由前后两次快照比较得出。issue 评论和目标分支 CI 的结果不这样得出，而是按历史增量读取：两类各自保存读到哪里的位置，每一轮从位置之后读 GitHub 记下的历史，逐条处理。CI 另有一张跟踪表，列到时还没有结束的 run 记在里面，每一轮按编号再读，位置因此不必停在它们前面。两次观察之间失败又重跑通过的 CI 因此不会漏掉；读不到的几种情形和它们的范围见[按历史增量读取](#按历史增量读取)。两次观察之间写下又删除的评论不在 GitHub 的评论列表里，读不到，不产生变化，这一点接受。快照里的 CI 是当前状态，供对账计时、Dashboard 和账上的统计使用。

来源读失败时，快照保持上一次的内容，同时记下读不到。使用方据此分清“没有”和“看不见”：快照里没有这个分支，而且来源读得到，才是分支不在。

## 职责

- 按本机路径登记项目，得到 GitHub 上的全名和仓库编号，再次登记时更新（REQ-operations-006、REQ-operations-010）。
- 为每个项目保存一个目标分支，取自用户的指定或 GitHub 的默认分支（REQ-operations-025、REQ-operations-026）。
- 按全名查找项目，不分大小写，以 GitHub 的大小写显示，找不到时列出已登记的（REQ-operations-007、REQ-operations-008、REQ-operations-009）。
- 把会话所在的克隆记入项目，观察全部克隆和远端（REQ-operations-011、REQ-operations-012）。
- 定时观察每个已登记的项目，更新快照，追加外部变化（REQ-operations-002）。
- 按历史增量读取 issue 评论，每条新评论追加一条变化（REQ-notice-007）。
- 按历史增量读取目标分支 CI 的每次结果，按结束的次序判断 CI 的开始、结束、失败和恢复（REQ-ledger-031、REQ-notice-010、REQ-notice-053）。
- 按 `notify` 给出的处理位置上下界，统计一个 issue 上已经处理过的评论，供 `notify` 产生汇总通知；列出有升级之前评论的 issue，供 `notify` 在升级时为它们建评论位置。
- 回答关于提交的问题：是否存在，是否在目标分支上，一个合并段含哪些提交（REQ-ledger-013、REQ-ledger-033、REQ-reconcile-015）。
- 计算一段改动有多大，分代码、测试、文档和生成的文件（REQ-ledger-055、REQ-ledger-059、REQ-ledger-100）。
- 计算两个提交之间完整的严格树变化，得到与克隆无关的改动身份，供可选的 `same-change` 核对和审计（REQ-ledger-098）。
- 找出一个提交改掉和删掉的行由哪些提交写入，供代码追溯使用（REQ-ledger-092）。
- 记录每个来源读不到的时段和原因（REQ-operations-018、REQ-operations-020）。

### 非职责

- 在登记或记录克隆之外核对已有目录里的仓库是否仍与登记时相同。目录换成了别的仓库而没有人再登记它时，服务发现不了。
- 在用户的 git 仓库里创建提交或者改动分支和工作区；观察和抓取只更新目标分支的远端跟踪分支（REQ-operations-005）。共享 GitHub 客户端提供的写操作只供 `train` 模块用于检查请求、落地和清理（仅在 train 启用时启用；`train` 缺省启用，显式 `train.enabled: false` 关闭）。
- 登记落地和 CI 耗时，由 [ledger](design-ledger.md) 负责。
- 决定变化通知谁，由 [notify](design-notify.md) 负责。
- 判断外部情况与账是否一致，读不到是否提出异常，由 [reconcile](design-reconcile.md) 负责。
- 判断哪些标签是状态标签。它由规则文件规定，见 [skill](design-skill.md)。
- 维护合并列车的状态和检查/落地流程，由 `train` 模块负责（完整设计见 [train](design-train.md)）。

### 共享 GitHub 客户端边界

`external` 是服务访问 GitHub 和 git、取得 GitHub 凭据的唯一模块实现。共享 GitHub 客户端是 `internal/external/github` 包（包名 `github`），不设 `rest` 子包或转发包；`external` 与 `train` 共用同一实现，其中 `external` 通过 `Core` 在 `ExternalReadPolicy` 下只读观察，`train` 通过 `New` 返回的 `Factory` 和各 target 的 `Client` 视图在 `TrainPolicy` 下读写。`external` 自身的定时观察始终只读，行为、对外接口和只读观察客户端不变；它不保存 train 的目标队列、合并段、事件或清理状态，也不导入 `train`。除 `external` 与 `train` 外，其他业务模块不得直接导入 `internal/external/github` 或 `internal/external/git`，凭据和脱敏统一由 `external` 提供。

共享客户端不通过 `external` 模块的对外接口暴露；`external` 的观察和 `train` 的请求都直接使用该包。它从项目登记取得 `owner/repo`，从 `external.github-api` 取得 API 地址；该地址只接受 `https://api.github.com`（可带路径前缀）和本机回环地址（`127.0.0.0/8`、`::1`、`localhost`）的 http 或 https 地址，不支持企业版 GitHub，拒绝用户信息、查询、片段和无效端口；缺省为 `https://api.github.com`。客户端复用 `gh auth token --hostname github.com` 的懒加载登录；没有独立的 token 环境变量或配置项，执行凭据命令时去掉 `GH_TOKEN` 和 `GITHUB_TOKEN`，token 只以 `Authorization: Bearer` 附加在请求上，不出现在日志、错误或缓存键原文中（缓存键只含 token 的 SHA-256 摘要），凭据和错误文字中的秘密统一由共享 `Redact` 用 `[masked]` 脱敏：它用 speed `log.LiteralMatcher` 匹配传入的秘密（trim 后原形及 URL query/path 转义形态），并按固定 GitHub token 形态规则（`gh[pousr]_[A-Za-z0-9_]+`、`github_pat_[A-Za-z0-9_]+`）遮蔽；日志层对已登记的值形态规则使用 speed 的 `MaskedText` `[REDACTED]`；`external` 与 `train` 启动时通过共享包的幂等注册入口把固定的 GitHub token 形态规则登记到 speed log 的 `Redaction`，不登记运行时秘密。共享客户端的写操作只在装配 `train` 模块时使用，服务于检查请求、落地和清理（`train` 缺省启用，显式 `train.enabled: false` 关闭）；显式关闭时服务仍只读 GitHub。`train.accept` 只改 `train` 的本地 SQLite 状态，不通过共享客户端写 GitHub，也不绕过分支保护。

共享客户端使用统一的 HTTP 传输与响应体上限：单次请求默认上限 20 秒，单个应答体最多 64 MiB（`MaxResponseBodyBytes`），超限按 GitHub 失败返回。Go HTTP 客户端的自动重定向关闭，按用途显式选择策略：普通读取使用 `RedirectSameOrigin`，只跟随同源的 301、302、307、308，跨源重定向在发送目标请求前拒绝；`JobLog` 尾日志读取使用 `RedirectCrossOriginStripAuth`，只跟随 302，可跨源，离开初始源后剥离 `Authorization` 与 `X-GitHub-Api-Version` 且后续跳不恢复；写请求使用 `RedirectNone`，任何 3xx 都作为 GitHub 错误返回，不跟随、不重发凭据或请求体、不自动重试。重定向链与响应体共用请求截止时间，重定向最多 10 次，重定向响应体同样受 64 MiB 限制，每次尝试只记录一个最终指标样本。

共享客户端只有一个内存 ETag 缓存和一套准入状态机。缓存键由 GET 方法、含 `BaseURL` 路径前缀的绝对路径、规范化查询串和 token 的 SHA-256 摘要组成；默认最多 512 条、64 MiB 响应体，超过按最近最少使用淘汰；304 复用缓存内容且不消耗主配额，凭据变化切换 token 作用域而不清空缓存。准入策略由 `Policy` 选择，只有两个命名策略：`ExternalReadPolicy` 保持 external 只读观察的行为（默认不重试、不退避、20 秒总时限、低配额与 401 暂停和限流等待，禁用写操作），`TrainPolicy` 提供合并列车的请求预算、每 tick 上限、优先级、退避、限流等待和写操作。`Recorder` 是共享 `internal/metrics.Recorder` 的类型别名；设置时客户端按 `devflow_github_request_duration_seconds` 记录 `method` 与 `outcome`，项目标签由调用方的记录器补充，未设置时不记录。

共享客户端把 GitHub 应答和失败归类为 `Auth`、`NotFound`、`Conflict`、`BranchProtected`、`RateLimited` 和 `GitHub`。403 仍依次判断限流、分支保护和凭据。422 先看结构化的保护标记（`ProtectedBranch`、`RepositoryRule`、`protected`、`rule_violation`）和消息中的保护措辞，再看必需检查保护拒绝：`Required status check "<name>" is failing.`、`Required status check "<name>" is expected.`、`Required status check "<name>" is queued.`、`Required status checks must pass`，以及含义相同的措辞，匹配忽略大小写和空白差异。分支保护先于非快进判定；非快进的 422 仍归 `Conflict`，普通 422 校验失败仍归 `GitHub`。

请求前从 `TokenSource` 取得凭据。取得凭据时上下文被调用方取消或到达截止时间，`context.Canceled` 和 `context.DeadlineExceeded` 按 `errors.Is` 识别，包括包装过的错误（例如凭据加载返回的 caller-ended 错误），原样返回，不归为 `Auth`，也不发送 HTTP 请求。其他取得凭据的错误，以及去掉首尾空白后为空的凭据，仍归为 `Auth`，错误文字为固定的 `GitHub token unavailable`，不含凭据或底层错误内容。`UpdateRef` 和其他读写路径把这些上下文错误原样返回；`UpdateRef` 的调用方把上下文错误视为推送结果未知。

`github.Error` 只在共享客户端内部使用，不引入 `apperr`；进入 `train` 边界时统一映射为共享的 `*apperr.Error`（`urn:devflow:<code>`）：`Auth` 映射到 `auth-error`，`RateLimited` 映射到 `rate-limited` 并保留 `Retry-After`，`NotFound` 映射到 `not-found`，`Conflict` 映射到 `conflict`，`BranchProtected` 映射到 `branch-protected`（409，统一标题 `branch protected`，`detail` 为 GitHub 返回的消息），其余映射到 `github-error`；进入 `external` 边界时，GitHub 读取失败映射为 `external-unavailable`（仓库或分支不存在等确定的调用输入错误映射为 `invalid-argument`），取得凭据失败映射为 `auth-error`，上下文取消和超时的原样处理同上。所有对外错误都在最终 29 个错误码目录内，不保留旧前缀或兼容别名。

读取分支的必需检查时，保护端点返回 404，或返回的 `required_status_checks` 为 `null`、字段省略、空对象 `{}`（可以同时带有 `required_linear_history`、`enforce_admins`），以及 ruleset 没有声明 `required_status_checks` 规则，都按未声明处理；合并后没有必需检查时返回 `RequiredChecks{All: true}`，`Checks` 和 `Sources` 为空。只有 GitHub 实际以 422 因分支保护或必需检查拒绝更新引用，或以带保护标记的 403 拒绝时，才归为 `BranchProtected`；保护存在但没有声明必需检查不阻止更新引用。GitHub 未声明必需检查时 `train` 使用灵活模式，经 `train.accept` 放行的失败段可以正常落地；声明了必需检查的严格模式下，落地被 422/403 保护拒绝会显示 `blocked_by=branch_protected`，`train.accept` 不能绕过。

共享客户端为合并列车落地和清理提交提供写操作，由 `train` 模块在启用时使用；`train` 缺省启用，显式 `train.enabled: false` 关闭，关闭时服务仍只读 GitHub。

## 术语表

| 术语 | English | 适用范围 | 定义 |
|---|---|---|---|
| 来源 | source | 本模块 | 外部系统中一起成功或失败的一部分，取值是 `github`、`remote` 和 `clone`。 |
| 登记的克隆 | registered clone | 本模块 | 用户最近一次登记项目时给出的克隆。抓取目标分支和计算提交关系都在它里面执行。 |
| 一轮观察 | observation round | 本模块 | 对一个项目的三个来源各读一次。 |
| 一轮 CI | CI round | 本模块 | 由推送到目标分支触发的、同一个提交上的全部 GitHub Actions workflow run。 |
| 历史基线 | history baseline | 本模块 | 按历史增量读取的一类内容开始产生变化的时刻。创建早于它的评论、结束早于它的 CI 尝试只记为已处理，不产生变化；从现有的库升级时还没有结束的几轮 CI 例外。与项目的 `Baseline`（目标分支的提交）无关。 |
| 跟踪表 | tracked runs | 本模块 | 目标分支上列到时还没有结束的 workflow run，每一轮按 run 编号再读，结束之后处理它的结果并移出。从现有的库升级时带过来的一轮，按提交列到的 run 都记在里面，已经结束的读完尝试之后移出。表名 `external_ci_tracked`。 |

## 外部接口契约

签名中以 `tx` 开头的方法只读写数据库，可以放进调用方的事务；以 `ctx` 开头的方法访问 GitHub、执行 git 或等待，不得在事务里调用。它们都是模块实例的方法，由 `host` 建立一个实例供各模块使用。

### 项目和克隆

```go
type Project struct {
    ID           ProjectID
    Name         string    // owner/repo，大小写以 GitHub 为准
    Target       string    // 目标分支
    Baseline     string    // 登记目标分支时它的末端，目标分支的历史改写之后可能改为后来的末端
    RegisteredAt time.Time // 第一次登记的时刻
}

func Register(ctx context.Context, path, target string) (Project, error)
func Locate(ctx context.Context, dir string) (clone, name string, err error)
func AddClone(tx *gorm.DB, id ProjectID, clone string) error
func Find(tx *gorm.DB, name string) (Project, error)
func Get(tx *gorm.DB, id ProjectID) (Project, error)
func List(tx *gorm.DB) ([]Project, error)
```

| 方法 | 语义 | 失败 |
|---|---|---|
| `Register` | 登记 `path` 所在仓库的项目，并把这个克隆记为登记的克隆。仓库编号已存在时更新名字，编号不变；写了 `target` 的，同时改目标分支。`target` 为空时，新项目取 GitHub 的默认分支，已有的项目保留原来的目标分支 | 不是 git 仓库、是历史不完整的浅克隆、`origin` 不指向 GitHub、GitHub 上看不到这个仓库或没有这个分支，返回 `invalid-argument`；读不到 GitHub，服务用这个克隆的 `origin` 连不上远端，或者克隆在而 git 读不了，返回 `external-unavailable` |
| `Locate` | 由目录找到它所属的克隆，以及 `origin` 里的项目全名。`dir` 可以是子目录、worktree 或子模块。不访问网络，也不看项目有没有登记 | 不是绝对路径、目录不存在、不在 git 仓库里、`origin` 不指向 GitHub，返回 `invalid-argument`；克隆在而 git 读不了，返回 `external-unavailable` |
| `AddClone` | 把 `Locate` 得到的克隆记入项目，同一个路径只属于一个项目，重复调用结果相同 | 写数据库失败 |
| `Find` | 按全名查找，不分大小写 | `unknown-project`，`detail` 列出已登记的项目 |
| `Get`、`List` | 按编号查一个；按名字次序列出全部 | `Get` 找不到返回 `unknown-project` |

### 外部情况

```go
type Source string // github、remote、clone

type Facts struct {
    Issues         []Issue
    Branches       []Branch
    Worktrees      []Worktree
    PullRequests   []PullRequest
    TargetHead     string
    CI             *CIRound  // 最新一轮，没有时为空
    CIFailure      *CIRound  // 使目标分支处于失败的最近一轮，没有失败时为空
    CIFailingSince time.Time // 这次连续失败从何时开始，没有失败时为空
    ReadAt         map[Source]time.Time
}

type Issue struct {
    Number      int
    Title       string
    Open        bool
    StateLabels []string  // issue 上的全部标签
    Type        string    // issue 类型的名字，例如 Bug；没有类型时为空
    CreatedAt   time.Time // 提出的时间
    ClosedAt    time.Time // 开着时为空
    ReopenedAt  time.Time // 最近一次重开的时间，没有重开过时为空
}

type Branch struct {
    Name       string
    Places     []Place
    AppearedAt time.Time
}

type Place struct {
    Remote    bool
    Clone     string // 本机克隆的路径，远端为空
    Commit    string
    ChangedAt time.Time // 第一次在这一处看到末端是 Commit 的时刻
}

type Worktree struct {
    Path, Clone, Branch, Commit string
    AppearedAt                  time.Time
}

type PullRequest struct {
    Number                int
    Title, Branch, Commit string
    OpenedAt              time.Time // GitHub 上打开的时间
    AppearedAt            time.Time
}

type CIRound struct {
    Commit     string
    Attempt    int
    StartedAt  time.Time
    FinishedAt time.Time // 还没有结束时为空
    Failed     []string  // 失败的 job 名
    URL        string
}

func Facts(tx *gorm.DB, id ProjectID) (Facts, error)
func TargetCommits(tx *gorm.DB, id ProjectID) ([]TargetCommit, error)
func Outages(tx *gorm.DB, id ProjectID, since time.Time) ([]Outage, error)

type TargetCommit struct {
    Commit, Subject, Author string
    SeenAt                  time.Time
}

type Outage struct {
    Source   Source
    From, To time.Time // 还没有恢复时 To 为空
    Detail   string
}
```

使用方必须遵守的含义：

- `Issues` 是仓库的全部 issue，不含 PR，包括已关闭的。删除或转走的 issue 不在其中。
- `StateLabels` 是 issue 上的全部标签，不作筛选，哪些算状态标签由使用方按规则文件判断。
- `Type` 和 `CreatedAt` 取自同一个列表请求，不另发请求，正文不保存。`ledger` 和 `reconcile` 用 `Type` 判断单元是不是 [Bug 修复单元](../../glossary.md)，`stats` 显示 `CreatedAt`（REQ-ledger-092、REQ-reconcile-062、REQ-stats-014）。
- `Branches` 把同名的分支合成一个，`Places` 列出它在哪些地方、各在哪个提交。它含目标分支，不含远端跟踪分支。
- `AppearedAt` 是分支从哪里都没有变为有的时刻，第一次看到时也算。分支在一处删除、别处还有，不改变它。worktree 按路径和分支同样处理，PR 关闭之后又打开的也是重新出现。说明过原因的异常靠它和 `ReopenedAt` 判断要不要重新提出（REQ-reconcile-036）。
- `Worktrees` 不含克隆的主工作树，也不含目录已经不在的。正在变基的 worktree，git 显示为没有检出分支，`Branch` 写正在变基的那个分支，否则解决冲突期间它会被当成没有对应的条目。其余没有检出分支的，`Branch` 为空。
- `PullRequests` 只含开着的。来自其他仓库的 PR，`Branch` 写作 `owner:branch`，不会与本仓库的同名分支混淆。
- `ReadAt` 是各来源在本次启动之后最近读成功的那一轮开始读取的时刻，值为空表示还没有读成功过。不取读完的时刻，因为一轮里先读到的内容可能比读完的时刻早很多，使用方要靠它判断快照是不是在某个时刻之后读的。
- `ChangedAt` 只在这一处的末端变为另一个提交时更新，供对账区分送审之前就在那里的末端和送审之后的新提交（REQ-reconcile-010）。保存的 `ChangedAt` 晚于现在的改为现在，末端没有变也一样；`AppearedAt` 不因此改变。
- `TargetCommits` 是登记目标分支之后看到进入它、现在还在上面的提交。
- `Outages` 列出与 `since` 之后有重叠的时段。

判断“看不见”的规则对每个来源相同：`ReadAt` 为空，或者 `Outages` 里有它还没有恢复的时段，依赖这个来源的核对和计时必须暂停，不得把快照里没有当成不存在。只失败过一两轮、还没有计入 `Outages` 的，按上一次的快照使用。

### issue 上已经处理过的评论

```go
type CommentCount struct {
    Count  int
    Latest time.Time // 最近一条的创建时间，没有评论时为空
}

func IssueComments(tx *gorm.DB, id ProjectID, issue int, after, through int64, except []int64) (CommentCount, error)

type IssueRef struct {
    ProjectID ProjectID
    Issue     int
}

func CommentedIssues(tx *gorm.DB, through int64) ([]IssueRef, error)
```

`IssueComments` 按 [notify](design-notify.md) 给出的 `external` 处理位置的上下界，统计这个 issue 上的评论：它们的 `issue-comment` 变化的 `Seq` 大于下界 `after`、不大于上界 `through`，而且不在 `except` 里；返回条数和最近一条的创建时间。`except` 是 notify [搁置](../../glossary.md)的外部变化的序号，搁置的不算处理过。notify 在处理“条目带上了这个 issue”这件事时调用它，产生汇总通知 `issue-comments-before`，下界和上界怎样取见 [notify](design-notify.md#评论和条目的登记)。本模块读不到条目，不判断评论属于哪个条目，也不看评论的创建时间与条目登记的先后。

统计只含追加过 `issue-comment` 的评论，即评论的[历史基线](#术语表)之后创建的：项目登记之前的评论不读取，也不计入。依据是 `external_issue_comments` 记下的变化序号，见[按历史增量读取](#按历史增量读取)；升级之前追加过变化的评论也在其中，见[从现有的库升级](#从现有的库升级)。

`CommentedIssues` 列出 `external_issue_comments` 里至少有一条评论、它的 `issue-comment` 变化的序号不大于 `through` 的 issue，按项目编号和 issue 号排列，不论 issue 现在有没有条目带着，本模块也不知道这一点。[notify](design-notify.md) 在升级之后第一次启动服务时，在 speed 的 Migrate 阶段调用它，`through` 是升级时 notify 的 `external` 处理位置，为升级之前有评论的每个 issue 建评论位置。这时 speed 的数据库模块已经执行完全部迁移文件，升级之前的评论已经迁进 `external_issue_comments`，也还没有开始观察，表里只有升级之前的评论。它只读本模块的表，可以放进调用方的事务。

### 查提交和立即观察

```go
type CommitState string // exists、missing、unknown

type Commit struct {
    SHA string    // 完整的提交编号
    At  time.Time // 提交时间，取 committer date
}

func ResolveCommit(ctx context.Context, id ProjectID, sha string) (Commit, CommitState, error)
func OnTarget(ctx context.Context, id ProjectID, commit string) (bool, error)
func NotReachable(ctx context.Context, id ProjectID, from string, commits []string) ([]string, error)
func SegmentCommits(ctx context.Context, id ProjectID, tip, base string) ([]string, error)
func ChangeSize(ctx context.Context, id ProjectID, tip, base string) (Size, error)
func Refresh(ctx context.Context, id ProjectID) error

type Size struct {
    Base                         string // 计算时用的基点
    BaseDerived                  bool   // 基点是推算的
    Commits                      []string // 从 tip 可达、从 Base 不可达的提交，新的在前
    Code, Test, Docs, Generated  Lines
    Rules                        int // 内置分类规则的版本
}

type Lines struct {
    Files, Added, Deleted int
}
```

| 方法 | 语义 |
|---|---|
| `ResolveCommit` | `sha` 可以是至少 7 位的简写，返回完整的提交编号和提交时间。先查全部克隆，没有再抓取一次目标分支。`missing` 的前提是登记的克隆有目标分支的全部历史，并且全部克隆都读得到、抓取也成功：这时仍没有，或者简写对应几个提交，是 `missing`。登记的克隆为空、是浅克隆，或者有克隆读不到、抓取失败或超过 30 秒，是 `unknown`，因为没有推送的提交可能只在读不到的那个克隆里 |
| `OnTarget` | 提交是不是快照里 `TargetHead` 的祖先，或者就是它，只在登记的克隆里查找。找不到这个提交时返回 false，因为目标分支的全部祖先都在登记的克隆里。目标分支还没有读成功过，登记的克隆为空、打不开或历史不完整（是浅克隆），或者末端不在登记的克隆里时返回错误 |
| `NotReachable` | `commits` 中从 `from` 不可达的提交，按传入的写法返回。全部克隆里都没有的算不可达，因为能找到 `from`，就能找到它的全部祖先。登记的克隆为空或打不开、找不到 `from`，或者历史不完整时返回错误 |
| `SegmentCommits` | 合并段自己的提交，`base` 是合并段的基点，规则见[提交之间的关系](#提交之间的关系)。`base` 就是 `tip` 或者不是它的祖先时，返回 `invalid-argument`。登记的克隆为空或打不开、历史不完整、算不出来时返回错误，由调用方在以后的观察之后重算 |
| `ChangeSize` | 从 `base` 到 `tip` 的[改动规模](#改动规模)，在有 `tip` 的克隆里计算，包括没有推送的。`base` 为空时取 `tip` 与快照里 `TargetHead` 的最近共同祖先，`BaseDerived` 为真；`tip` 已经进入目标分支的，共同祖先就是它自己，得不出来。`tip` 或 `base` 在全部克隆（含浅克隆）里都没有，`base` 不是 `tip` 的祖先，基点就是 `tip`，或者推算基点时 `tip` 与目标分支末端没有共同祖先（历史完整时结论确定）时，返回 `invalid-argument`；有克隆读不到、目标分支还没有读成功过而 `base` 为空、目标分支末端不在任何克隆里，或者 git 低于 2.41 时返回 `external-unavailable`；提交只在浅克隆里、历史不完整或提交列表为空等算不出的情况返回计算错误，既不是 `invalid-argument` 也不是 `external-unavailable` |
| `Refresh` | 立即进行一轮观察，返回时结果已经写入。任何来源失败都返回错误，成功的来源照常写入 |

`Refresh` 和 `ResolveCommit` 的抓取必须在调用之后才开始。已经在进行的那一次可能在调用方推送之前就读过远端，所以只能等它结束，再由等待的调用共用新的一次。

### 写入的提交

```go
type Blamed struct {
    Commit string // 写入这些行的提交
    Lines  int
}

func Blame(ctx context.Context, id ProjectID, commit string) ([]Blamed, error)
```

`Blame` 返回 `commit` 改掉和删掉的行在它的父提交上由哪些提交写入，每个提交几行，按行数从多到少排列；只增加了行的返回空列表。做法见[代码追溯](#代码追溯)。只在登记的克隆里执行只读的 git 命令，不抓取，不访问 GitHub，供 [ledger](design-ledger.md#代码追溯) 在单元落地之后调用。

| 情况 | 返回 |
|---|---|
| `commit` 有几个父提交 | `invalid-argument`，`detail` 是“merge commit” |
| `commit` 是简写而对应多个提交 | `invalid-argument`，`detail` 是“ambiguous commit id” |
| `commit` 确定已不在：登记的克隆有目标分支的全部历史，全部克隆都读得到，都没有这个提交 | `invalid-argument`，`detail` 是“commit no longer exists” |
| 登记的克隆历史不完整（浅克隆），有克隆打不开或读不到，git 失败 | `external-unavailable`，调用方以后重试 |
| 30 秒之内没有完成 | 超时的错误，写“timed out (30 seconds)”，调用方能与上一行区分 |

`Blamed` 按 `Lines` 从多到少排列，行数相同的按 `Commit` 升序，`Commit` 是小写完整编号。提交没有父提交时返回空列表。未登记的项目返回 `unknown-project`，提交不是 7 至 64 位十六进制数时返回 `invalid-argument`，`detail` 沿用其他查提交方法的写法。超时对应的错误包住 `external.ErrBlameTimeout`，调用方用 `errors.Is(err, external.ErrBlameTimeout)` 辨认，错误码仍是 `external-unavailable`。

### 改动身份

`ChangeIdentityService` 是 `external` 提供的只读能力，由 `ledger` 异步计算并保存 `submitted`、`approved` 和 `boarded` 事件的改动身份，作为可选的改动身份比较和审计能力。随仓库规则不在上车时用改动身份要求合并段与批准相同；是否比较由规则文件可选的 `same-change` 决定。它不修改 `external.Service`：正式模块始终实现该接口，只用到项目、会话方法的调用方和既有测试替身不必实现；任务装配和测试装配用类型断言或窄接口取得该能力，正式模块缺少它时装配报错，不静默跳过。它也不依赖 #345 的合并段接口（`ValidateSegmentLinear`、`SegmentDiffFiles`、`LocalCommitRelation`）或 #345 新增的 git 段原语，两者互不调用；`train` 不感知批准沿用，devflow 也不在 `train` 中强制批准。

```go
const (
    ChangeIdentityVersion = 1
    ChangeIdentityRules   = "strict-tree-delta-v1"
)

type ChangeIdentity struct {
    Base         string // full lowercase base commit ID
    Tip          string // full lowercase tip commit ID
    Version      int    // ChangeIdentityVersion
    Rules        string // ChangeIdentityRules
    ObjectFormat string // "sha1" or "sha256"
    Digest       string // lowercase hex SHA-256, 64 characters
    Files        int    // number of tree delta records; zero for an empty delta
}

type ChangeIdentityService interface {
    ChangeIdentity(ctx context.Context, id ProjectID, base, tip string) (ChangeIdentity, error)
}
```

调用方传入 `base`、`tip` 的完整或缩写提交号，两个都必须非空；不根据目标分支推导 `base`。服务只使用项目已有的本地克隆和对象，不 fetch、不访问网络、不写引用、不改工作区，也不更新任何 git 索引或 `FETCH_HEAD`。选择克隆时复用现有的克隆集合和隔离 git 环境，要求存在一个可读、非浅的克隆同时含两个提交；其他可读克隆可作为 alternates，但对象格式必须以选中的克隆为准。克隆缺失、不可读、是浅克隆，或者提交只在浅克隆或任何克隆都没有，返回 `external-unavailable`。查找多个克隆不改变结果：摘要与克隆的路径和仓库名无关。

`Version` 是算法版本整数，`Rules` 是算法规则集标识（当前是 `strict-tree-delta-v1`）；两者都参与比较，任一不同时不比较摘要内容。“内容相同”严格定义为完整的树变化：包含每个变化项的状态、旧/新文件模式和旧/新对象 ID，以及路径的原始字节；不比较提交号、提交数、提交信息、作者、时间、父提交、reflog 或补丁文本，不做重命名或复制检测、textconv、外部 diff、空白归一化或语言级归一化。模式包含普通文件、可执行文件、符号链接和 gitlink（子模块），gitlink 的对象 ID 按原样比较。

对象格式取所选非浅克隆的 `git rev-parse --show-object-format` 结果，只接受 `sha1` 和 `sha256`；对象格式参与规范化字节，也参与比较。摘要为规范化字节的 SHA-256，小写十六进制、64 个字符；摘要不输入 `base`/`tip` 的提交号、树对象 ID、所选克隆路径或仓库名，所以同一净改动放到不同基线上得到相同摘要。算法见[改动身份](#改动身份-1)。外部接口没有 `pending` 状态：未算完由 `ledger` 表达，缺失的提交不得当作空差异或内容不同。

时间限制沿用既有改动规模计算的 30 秒上限。调用方上下文取消时返回 `context.Cause(ctx)`，不改写成 `external-unavailable`。成功时 `Base`/`Tip` 是完整小写提交 ID，`Version` 是 `1`，`Rules` 是 `strict-tree-delta-v1`，`ObjectFormat` 是 `sha1` 或 `sha256`，`Digest` 是 64 位小写十六进制，`Files` 不小于零。

| 情况 | 结果 |
|---|---|
| 项目不存在 | 现有 `unknown-project` 错误 |
| `base` 或 `tip` 不是 7 到 64 位十六进制，或解析后 `base == tip` | `invalid-argument`（确定拒绝） |
| `base` 不是 `tip` 的祖先（本地历史可判定） | `invalid-argument`（确定拒绝） |
| 克隆不存在、不可读或浅克隆；提交不在任何可用克隆；对象格式不受支持；git 版本或命令失败；输出不可解析；计算超时 | `external-unavailable`（可能之后重试成功） |
| 调用方上下文取消 | 保留 `context.Cause(ctx)`，不包装成 `external-unavailable` |

### 外部变化

```go
type Change struct {
    Seq       int64
    ProjectID ProjectID
    Kind      string
    At        time.Time
    Data      json.RawMessage
}

func Changes(tx *gorm.DB, after int64, limit int) ([]Change, error)
func Subscribe() <-chan struct{}
```

`Changes` 按 `Seq` 从小到大返回 `after` 之后的变化，`Seq` 的次序就是写入的次序。`Kind` 的取值是封闭的：

| `Kind` | `At` | `Data` |
|---|---|---|
| `issue-comment` | 评论的创建时间 | `{issue, comment_id, author, body, url}` |
| `target-moved` | 观察到的时刻 | `{from, to, forced}`，`forced` 为真表示 `from` 不是 `to` 的祖先 |
| `target-ci-finished` | 这一轮结束的时间 | `{commit, attempt, started_at, finished_at}` |
| `target-ci-failed` | 使这一轮变为失败的那次尝试结束的时间，`url` 也是这个 run 的地址 | `{commit, failed[], url}` |
| `target-ci-recovered` | 使这一轮变为通过的那次尝试结束的时间 | `{commit}` |

`issue-comment` 和三种 `target-ci-*` 来自[按历史增量读取](#按历史增量读取)，同一个项目里按评论读到的次序和 CI 结果结束的次序追加，所以它们的 `At` 可能早于已经追加的其他变化。

`Subscribe` 的通道只用来唤醒，不携带内容，可能合并或丢失，使用方按序号读取才算数。

外部变化长期保留。

稳定性：以上类型、签名、取值和规则是其他模块依赖的契约。表的结构和读取 GitHub 的方式可以改变。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| GitHub REST API（[REF-github-rest](../../references.md)） | 仓库、issue、评论、PR、workflow run（按创建时间段列出，升级时按提交列出，按编号读单个）、run 的各次尝试和每次尝试的 job | 观察只发 GET；共享 GitHub 客户端（`internal/external/github`）提供合并列车所需的写操作（仅在 train 启用时启用；`train` 缺省启用，显式 `train.enabled: false` 关闭）；`external.github-api` 只接受 `https://api.github.com`（可带路径前缀）和本机回环地址（`127.0.0.0/8`、`::1`、`localhost`）的 http 或 https 地址，不支持企业版 GitHub，也不能包含用户信息、查询或片段 |
| GitHub CLI（[REF-github-cli](../../references.md)） | 观察和合并列车访问 GitHub 用 `gh auth token --hostname github.com` 取得凭据 | 凭据只在内存和子进程的环境变量里，不出现在命令行、日志和数据库里；执行时去掉 `GH_TOKEN` 和 `GITHUB_TOKEN`，只用已保存的登录 |
| 本机的 `git` 命令 | 查询和抓取远端，读取克隆，计算提交关系、改动规模和改动身份 | 2.41 或更新的版本，从这个版本起 `diff` 和 `check-attr` 都能按提交读取 `.gitattributes`，更早的版本上 `ChangeSize` 返回 `external-unavailable`，`detail` 写明需要的版本，其余功能照常；不等待输入，输出使用固定的语言环境；连接远端用克隆自己的 `origin` 和用户的 git 登录方式，用户没有为 HTTPS 地址配置凭据程序的，由 `gh` 提供；抓取的限制见[读取远端](#读取远端) |
| speed 的数据库模块（[REF-speed](../../references.md)） | 保存登记、快照、变化和读取位置 | 只写本模块的表 |
| `internal/clock` | 观察的间隔和时间 | 测试时替换 |

模块不依赖其他业务模块，符合[架构不变量](../architecture.md#架构不变量)。观察间隔、GitHub 地址和数据目录由 [host](design-host.md) 的配置给出。

## UML 图

一个来源的读取状态如下。状态按项目和来源分开，`github` 失败不影响 `remote` 和 `clone`。

```mermaid
stateDiagram-v2
    state "还没读过" as Unread
    state "读得到" as Readable
    state "刚失败" as Failing
    state "读不到" as Outage
    [*] --> Unread: 服务启动
    Unread --> Readable: 读成功
    Unread --> Failing: 读失败
    Readable --> Failing: 读失败
    Failing --> Readable: 读成功
    Failing --> Outage: 连续第 3 轮失败
    Outage --> Readable: 读成功，写下恢复的时刻
```

一轮计不计入连续失败的次数，按开始读取时的原因定：到点的轮次和 `observe` 引起的轮次计入，由 `Refresh` 的唤醒引起的轮次不计入，不论这时还有没有等待者。读不到的时段从第一次失败算起，而不是从第 3 轮算起。服务停止时还没有恢复的时段保留，启动之后第一次读成功时才结束。

## 核心数据结构

全部表只由本模块写入。

| 表 | 一行是什么 | 关键内容 |
|---|---|---|
| `projects` | 一个项目 | `id`、`repo_id`（GitHub 的仓库编号，唯一）、`name`、`target`、`baseline`、`clone`（登记的克隆）、`registered_at` |
| `clones` | 项目的一个本机克隆 | `project_id`、`path`（主工作树的绝对路径，裸仓库是它自己，子模块是主仓库下的 `.git/modules/<名字>`）、`registered_by_user` |
| `external_issues` | 一个 issue | 编号、标题、是否开着、标签、类型、提出的时间、关闭和最近一次重开的时间 |
| `external_branches` | 一个分支在一处的末端 | 项目、分支名、克隆（远端为空）、提交、末端变为这个提交的时刻、分支出现的时刻 |
| `external_worktrees` | 一个 worktree | 项目、克隆、路径、分支、提交、出现的时刻 |
| `external_pull_requests` | 一个开着的 PR | 编号、标题、分支、提交、打开的时间、出现的时刻 |
| `external_target_commits` | `baseline` 之后目标分支上的一个提交 | 提交、标题行、作者、看到的时刻 |
| `external_target_ci` | 目标分支上一个提交的一轮 CI | `commit`、`attempt`、`run`（这一轮最小的 run 编号）、`created_at`（这一轮最早的 run 的创建时间）、`started_at` 和 `finished_at`（还没有结束时为空）、`result`、`failed`、`url`、`announced`（已经追加过 `target-ci-finished` 的最大 `attempt`；从现有的库升级时带过来的一轮以 `external_ci_carried` 的 `announced` 为准，两处在同一个事务里更新） |
| `external_issue_comments` | 一条追加过变化的 issue 评论 | `project_id`、评论编号（与 `project_id` 一起唯一）、issue 号、创建时间、它的 `issue-comment` 变化的序号；不保存正文 |
| `external_ci_attempts` | 目标分支上一个 workflow run 处理过的一次尝试，包括只记为已处理、没有产生变化的；从现有的库升级时带过来的一轮读完之前，也存它读到而还没有处理的尝试 | `project_id`、run 编号、`attempt`（三者一起唯一）、提交、run 的创建时间、起止时间、结论、失败的 job、链接 |
| `external_ci_tracked` | [跟踪表](#术语表)里的一个 run | `project_id`、run 编号（与 `project_id` 一起唯一）、提交、run 的创建时间、记进来的时刻、上一次再读的时刻；从现有的库升级时迁移记进来的行，后两个时刻为空；带过来的一轮按提交列到时已经结束、等着读尝试的 run，上一次再读的时刻为空 |
| `external_ci_carried` | 从现有的库升级时还没有结束的一轮 CI | `project_id`、`commit`（两者一起唯一）、`created_at`（这一轮最早的 run 的创建时间）、`announced`（这一轮已经追加过 `target-ci-finished` 的最大 `attempt`，是这一轮的权威记录：迁移时取升级之前的值，之后每追加一次就在同一个事务里改成这次的 `attempt`）、`listing`（按提交列举的结果：为空表示还没有列全，`done` 是已经列全，`truncated` 是超过 10 页、列不全）、`list_failed_at` 和 `list_failures`（上一次按提交列举失败的时刻和连续失败的次数，没有失败过的为空和 0）；行由迁移建立，这一轮结束之后删除，见[从现有的库升级](#从现有的库升级) |
| `external_outages` | 一段读不到的时段 | `project_id`、`source`、`detail`、`started_at`、`ended_at` |
| `external_changes` | 一条外部变化 | `seq`、`project_id`、`kind`、`at`、`data` |
| `external_positions` | 一个项目的一个来源读到哪里 | `read_at`（最近读成功的那一轮开始的时刻）、`failures` 和 `first_failure_at`（连续失败的次数和第一次失败的时刻）、`target_head`（目标分支的末端）、`ci_failing` 和 `ci_failing_since`（CI 是否正在失败和从何时开始），以及 `positions` 里的键：issue 增量读取的起点和类型、提出时间是否已经补齐，评论的 `comments.since`（位置）、`comments.baseline`（历史基线）和 `comments.cursor`（同更新时间块跨轮续读时下一请求的起点和页码，JSON 文本 `{"since":"<RFC3339>","page":<页码>}`，只在未读完的轮次保存、读完清除），CI 的 `ci.since`（位置）、`ci.baseline`（历史基线）、`ci.window`（收小之后的时间段终点）、`ci.recheck`（定基线之后还没有按快照判断过当前状态时为 `pending`）和 `ci.judged`（上一次判断过的那一轮的次序；判断过而没有有结论的一轮时是 `-`） |

`external_issue_comments` 长期保留，改目标分支时不清空。`external_ci_attempts` 长期保留，每次尝试一行，不按时间清理：一个 run 被重跑时，要靠它认出哪些尝试已经处理过；同一个提交后列到的 run 重新得出那一轮的状态时，也读得到先处理过的 run 的行。它的增长与目标分支上 run 的尝试次数成正比，这一点接受。`external_ci_carried` 的一行在那一轮结束之后删除，`listing` 是 `truncated` 的留着。改目标分支时，`external_ci_attempts`、`external_ci_tracked`、`external_ci_carried`、`ci.` 开头的键、`ci_failing` 和 `ci_failing_since` 与 CI 的快照一起清空，再在同一个事务里按[按历史增量读取](#按历史增量读取)CI 的第 1 步以这一刻定基线。

`ReadAt` 也存在数据库里，与快照在同一个事务里更新，服务启动时清空。连续失败的次数也这样保存和清空。核对在一个只读事务里读到的快照和 `ReadAt` 因此总是同一次观察的。每次写入读取结果时，同一事务里先把该项目该来源晚于现在的时刻收回到现在：已结束而起点晚于现在的时段删去，结束晚于现在的截到现在，还开着而起点晚于现在的起点改为现在，已有起点相同的行就合并成一行；`first_failure_at` 晚于现在的也改为现在，`read_at` 晚于现在的清空。这样时钟拨回不会让外部核对停到未来的时刻。

`clones.path` 在项目之间唯一，一个目录只属于一个项目。`projects.clone` 是登记的克隆，被另一个项目取得时为空。

### 状态一览

| 状态 | 一句话含义 | 当前动作 | 直觉画面 |
|---|---|---|---|
| 还没读过 | 本次启动之后没有读成功过。 | 第一轮观察正在读取，使用方暂停依赖它的核对。 | 刚上岗，还没看第一眼。 |
| 读得到 | 快照是最近一轮的内容。 | 模块每个间隔读一次，更新快照和变化。 | 眼睛睁着。 |
| 刚失败 | 最近一两轮失败。 | 模块按原来的间隔再读，使用方继续用上一次的快照。 | 眨了一下眼。 |
| 读不到 | 连续 3 轮失败，已写入 `external_outages`。 | 模块继续按间隔尝试，使用方暂停依赖它的核对和计时。 | 眼睛被挡住了。 |

## 核心算法与流程

### 走查

初始状态：项目 `example/app`，目标分支 `main`，快照里的 `TargetHead` 是 `c10`，CI 没有失败，最大的变化序号是 200。`ledger` 登记过合并段，末端是 `c12`。

1. 启用 train 时，`train` 把 `c12` 推进 `main`。本轮 `git ls-remote` 看到 `main` 的末端是 `c12`，与快照不同，抓取 `main` 之后算出 `c10` 是它的祖先。一个事务写入：`TargetHead` 改为 `c12`，`external_target_commits` 增加 `c11` 和 `c12`，追加变化 201：`target-moved {from: c10, to: c12, forced: false}`。提交之后唤醒使用方。
2. 同一轮读取 GitHub，`c12` 上有 workflow run `test` 和 `e2e`，都在进行。`external_target_ci` 增加 `c12` 的第 1 次，有开始时间，没有结束时间。两个 run 记进跟踪表，CI 的位置照常前进。没有变化。
3. 下一轮开始之前，GitHub 上依次发生：10:05 `e2e` 的第 1 次尝试失败，10:08 `test` 成功，用户在网页上重跑 `e2e`，10:20 它的第 2 次尝试成功。这一轮按编号再读跟踪表里的两个 run：`test` 已经成功；`e2e` 的 `attempt` 是 2、已经成功，`external_ci_attempts` 里没有它，于是另读它的第 1 次尝试和这次尝试的 job，得到失败的 job `e2e`。三个结果按结束时间处理：10:05 这一轮变为失败，追加变化 202：`target-ci-failed {commit: c12, failed: [e2e]}`；10:08 全部 run 都结束，第 1 次有结论，追加变化 203：`target-ci-finished {attempt: 1}`；10:20 这一轮变为通过，追加变化 204：`target-ci-finished {attempt: 2}`，变化 205：`target-ci-recovered {commit: c12}`。同一个事务写入三次尝试、把两个 run 移出跟踪表，并写入 CI 的位置和快照：`c12` 这一轮是第 2 次，已通过，CI 不在失败。
4. 再下一轮，列表没有变化，GitHub 应答 304，跟踪表是空的，三次尝试都已处理，没有变化。

服务在任何一步写入之前停止，重启之后都会重新读到同样的内容，再写入一次；写入之后停止，快照已经更新，不会产生第二条。

### 登记项目和克隆

登记项目的次序：

1. 找到 `path` 所属的克隆，读取配置里 `origin` 的原样地址，不用 `insteadOf` 改写之后的，取最后两段作为 `owner/repo`。SSH 和 HTTPS 的写法都接受；目录在子模块里时照普通克隆登记，得到子模块自己的项目和克隆，不是外层的项目。`owner` 和 `repo` 只接受字母、数字、`-`、`_`、`.`，不符合的在读 GitHub 之前就拒绝。错误里引用 `origin` 时，解析得出来的只写主机和路径，去掉用户名、密码、查询和片段；解析不出来的不引用原文，只说写法不接受、去掉里面的凭据再试。
2. 向 GitHub 读取这个仓库，得到编号、规范的全名、默认分支和 GitHub 给出的仓库地址。仓库改过名的，GitHub 把旧名字转到新名字，编号不变，所以用旧地址也能登记到原来的项目（REQ-operations-010）。`origin` 里写的主机，或者按本机 SSH 配置换出来的主机，有一个与仓库地址的主机相同就接受，都不同才拒绝。比较时 `ssh.github.com` 当作 `github.com`，它是 GitHub 让 SSH 走 443 端口时用的主机名（[REF-github-ssh-443](../../references.md)）。按本机 SSH 配置换主机时最多等 10 秒；等不到或 `ssh` 失败时当作换不出来，调用方取消的则原样返回取消原因。
3. 得出目标分支：写了的用写的；没有写的，新项目用默认分支，已有的项目用原来的。再向 GitHub 读取它的末端。原来的目标分支在 GitHub 上已经不在的，返回 `invalid-argument`，`detail` 写明要指定目标分支；新项目的默认分支不存在时，还要写明仓库可能还没有提交、要先推送一个提交。
4. 确认克隆不是浅克隆，并在它里面执行一次 `git ls-remote`，服务用不了 `origin` 的登录方式时在这里就能发现。
5. 在一个事务里写入 `projects` 和 `clones`。新项目的 `baseline` 是第 3 步的末端。已有的项目，目标分支没有变时 `baseline` 不变；变了就以新分支的末端为 `baseline`，并清空目标分支的提交和 CI 的快照。新项目和改了目标分支的项目，在同一个事务里按[按历史增量读取](#按历史增量读取) CI 的第 1 步以这一刻定基线。

`Locate` 同样读取 `origin` 的原样地址，主机是 `github.com`、`ssh.github.com`，或者按本机 SSH 配置换出来是它们的，才算指向 GitHub；换主机的时限和取消规则与登记相同。目录在子模块里时，得到子模块自己的项目和克隆，不是外层的项目。

同名的处理：名字被另一个编号的项目占用时不再拒绝，GitHub 已经说明这个名字现在属于那个仓库编号，占用者一定不再叫这个名字。按占用者的编号读 `/repositories/<编号>`，读到就在同一个写事务里改成它现在的名字；读不到（已删除，或没有权限）的改为 `<旧名字>@<仓库编号>`，项目和它的账都保留。两个已登记的仓库互换名字时，在同一个事务里一起改，中间不违反名字唯一的约束。读 GitHub 出错（不是 404）的，登记失败，什么都不改。

一个目录只属于一个项目：`Register` 和 `AddClone` 把路径加到一个项目时，在同一个事务里从其他项目的克隆里去掉它；其他项目的登记克隆正好是它时，把那个项目的登记克隆清空，它的 `remote` 和 `clone` 因此读失败，说明写“the registered clone already belongs to another project; register it again with a new path”。目录换成了别的仓库而没有人再登记它时，服务发现不了，见“非职责”。

登记不等第一轮观察，也不抓取。目标分支的快照从 `baseline` 开始，登记之后、第一次抓取之前落地的提交因此也能发现。

用户搬动过仓库的，用新路径再登记一次：登记时，项目里用户登记过而目录已经不在的克隆一起去掉。这里目录不在也包括路径本身或它的上级已经变成普通文件；因为权限查看不了的保留。仓库改名之后，`origin` 仍是旧名字的克隆要由用户改掉，否则从它里面启动的会话得到的是没有登记过的项目名。

`Register` 和 `Locate` 都用 git 的公共目录找到克隆，所以从任何一个 worktree 登记，得到的都是同一个克隆。目录在子模块里时，`Clone` 给出主仓库下的 `.git/modules/<名字>`，同一个子模块的各个子目录都得到这个路径，后面读远端和 worktree 都用它。目录不在了的克隆，按登记的来历分别处理：用户登记的算 `clone` 读失败；会话带来的自动去掉，会话再登记时会重新加入。登记的克隆不在时，`remote` 也读失败。子模块克隆的检出目录（`core.worktree` 指向的目录）已经不在的，也算目录已经不在：会话带来的自动去掉并写一条日志，会话再登记时会重新加入；是登记的克隆时，`clone` 读失败，`detail` 写明检出目录不在。

### 一轮观察

每个项目每隔一个观察间隔进行一轮，间隔从上一次执行开始时算起，等待名额的时间也计入间隔。同一个项目的两轮不重叠，上一轮没有结束时，下一轮在它结束之后立即开始；等待名额超过一个间隔的，这一轮结束后立即开始下一轮。三个来源同时读取，各自写入。配额不足时 `github` 的间隔拉长到 5 倍，等名额的时间计入后可能变成 6 个间隔。

`github` 分四部分，每部分先读完这一轮要读的内容，再用自己的事务写入快照和变化；评论和 CI 每轮读多少，见[按历史增量读取](#按历史增量读取)。一部分失败不妨碍其他部分写入，但四部分都成功才算这个来源读成功。四部分依次读取，`ReadAt` 随最后一部分写入。例如 Actions 接口故障时，新评论照常产生变化，而 issue 的核对暂停。

| 部分 | 怎样读 | 怎样写入 |
|---|---|---|
| issue | 第一次按创建时间读取全部。之后只读更新时间在起点之后的，起点是已读到的最晚更新时间减 5 分钟。升级之后类型和提出时间还没有补齐的项目，下一轮先把全部 issue 读一遍，否则升级之前提出、之后没有改动过的 Bug issue 认不出类型 | 更新或新增对应的行，跳过 PR；补齐之后记下已经补齐，再照增量读取 |
| 评论 | 读取整个仓库在位置之后更新过的 issue 评论，见[按历史增量读取](#按历史增量读取) | 新评论各记下编号，各追加一条 `issue-comment` |
| PR | 读取全部开着的 | 新增和更新，去掉不在列表里的 |
| CI | 读取目标分支上由 `push` 触发的最近 100 个 workflow run，按编号再读跟踪表里的 run，再按创建时间列出位置之后的 run；从现有的库升级时带过来的一轮按提交列出，见[按历史增量读取](#按历史增量读取) | 见[目标分支的 CI](#目标分支的-ci) |

issue 和评论的增量读取要避开几种遗漏：

- 起点往回退 5 分钟，因为刚更新的内容不一定立即出现在列表里。重复读到的 issue 直接覆盖；评论用编号去重。
- 读到的一页是满的，就以这一页最晚的更新时间为起点再读，不翻到第 2 页。翻页期间有内容更新时，后面的条目会往前移一位，翻页会漏掉一条。整页的更新时间都相同时才翻页。
- 缓存满页没有 `Next` 时也会再读下一页，因为新增一页后 GitHub 仍可能应答不带 `Link` 的 304。探查的地址由本次请求的参数把 `page` 加一得出；`Next` 带 `after` 游标时照它走而不探查，两者的结果没有查实。

第一次读取按创建时间翻页时，已读页面里的 issue 被删除或转移会让后面的条目前移一位，可能漏掉一个已关闭的 issue，这个误差接受。

issue 的最近一次重开时间不在列表里。列表返回的 issue 开着，而且 `state_reason` 是 `reopened` 时，再读它的事件，取最近一次重开的时间。两轮之间关闭又重开的 issue 因此也能认出（REQ-reconcile-014）。

删除和转走的 issue 不会出现在增量里。每天读取一次全部开着的 issue，快照里开着而列表里没有的逐个查询：已关闭的更新，查询结果是不存在或已转走的从快照去掉。GitHub 对转走的 issue 可能应答重定向，跟随之后得到的是另一个仓库的 issue，所以还要比较应答里的仓库是不是本仓库。

`remote` 怎样读，见[读取远端](#读取远端)。

`clone` 对每个克隆列出本地分支和 worktree。任何一个克隆读失败，这个来源就算失败，`detail` 写明路径：分支可能恰好只在读不到的那个克隆里，这时不能下结论说它不在。

### 按历史增量读取

评论和目标分支的 CI 不比较前后两次快照，而是从各自的位置读 GitHub 记下的历史。两类的位置和[历史基线](#术语表)都是时刻，分别保存在 `external_positions.positions` 里：评论是 `comments.since` 和 `comments.baseline`，CI 是 `ci.since` 和 `ci.baseline`。评论另有 `comments.cursor`，记同更新时间块超过一轮上限时下一请求的起点和页码，见下面评论的第 4 步。CI 另有 `ci.recheck`，见下面 CI 的第 1 步，和 `ci.window`，见第 4 步。

评论：

1. 项目登记时，位置和历史基线都定在登记的时刻，之前的评论不回放：没有 `comments.since` 的，位置取项目登记的时刻；没有 `comments.baseline` 的，历史基线取位置，在这一轮写入时保存。再次登记同一个项目不改变它们。
2. 每一轮按更新时间从早到晚，用 `since` 读取整个仓库在位置之后更新过的 issue 评论。位置本身已经往回退了 5 分钟的重叠，见第 4 步。
3. 新评论是编号不在 `external_issue_comments` 里、创建时间不早于历史基线、`issue_url` 指向本仓库的 issue 评论，PR 上的评论除外。新评论追加一条 `issue-comment`，连同这条变化的序号记进 `external_issue_comments`。编号已经记下的，是编辑过的评论或重叠部分再次读到的，不产生变化。第一次读到之前就编辑过的评论，更新时间晚于创建时间，按编号仍认得出是新的。
4. 这一轮读完、没有更多评论时，位置前进到这一轮开始读取的时刻减去 5 分钟的重叠，不停在最后一条评论上；读不完的，位置前进到已经处理的评论里最晚的更新时间减去 5 分钟，不早于这一轮开始之前的位置。所以安静的仓库，位置也随轮次前进。同一更新时间块的评论超过一轮的上限、这一轮没读完时，还把下一请求的起点记进 `comments.cursor`，值为 JSON 文本 `{"since":"<RFC3339>","page":<从 1 开始的页码>}`：各页更新时间相同、一路翻页中断的，记下这一块的更新时间和下一页页码，下一轮直接从那里接着读；满页把基准推进到更晚的 `updated_at` 的，仍按原有规则从新时间第 1 页重读，在重读第 1 页之前到达上限的，`comments.cursor` 记这个时间和第 1 页；唯一的例外是推进发生在新基准的第 1 页本身，例如新开一轮时第 1 页就已经是这个更晚时间的满页，这一页已经是新基准的第 1 页，直接从第 2 页继续，在请求第 2 页之前到达上限的，`comments.cursor` 记这个时间和第 2 页。从 cursor 的第 2 页或更后页码继续，或者推进发生在更后面的页时，仍从新时间第 1 页重读。这一轮读完（不足一页、没有下一页或确认整页结束）时清除 `comments.cursor`。`comments.cursor` 不是合法的 JSON、页码小于 1 或时间无法解析时，日志写一条带项目和键名的警告，删去这个键，从 `comments.since` 按没有 cursor 的路径继续；`comments.since` 或 `comments.baseline` 无法解析时按两类共同的规则重定位置和历史基线并清除 `comments.cursor`。`comments.cursor` 在重新登记和改目标分支时保留，升级迁移不写它。

目标分支的 CI 用位置和[跟踪表](#术语表)两样东西保证 run 都读得到。位置是创建时间：按创建时间往后列出目标分支上的 run，位置前进到已经列过的 run 里最晚的创建时间；列出时还没有结束的 run 记进跟踪表，以后每一轮按 run 编号再读，直到结束。位置不因为有还没结束的 run 而停住，一个长时间不结束的 run 挡不住它后面的 run。位置和跟踪表合起来覆盖的是位置之后创建、并且实际列到的 run；定基线时位置取历史基线之前 35 天，范围从那时开始。读不到的只有本节末尾接受的几种情形。一个 run 的每次尝试各算一个结果。

1. 定基线。项目登记、改了目标分支、CI 的位置或历史基线无法解析、从现有的库升级之后第一次启动时，CI 定基线，基线时刻取那一刻，写下三个键：`ci.baseline` 是基线时刻，即历史基线；`ci.since` 是基线时刻之前 35 天，即位置；`ci.recheck` 是 `pending`。同时清掉 `ci.window`。登记新项目和改目标分支的事务写入这三个键，基线时刻取登记或改的时刻，`github` 来源那一行不在的新建一行；再次登记同一个项目而目标分支没有变的，不改变它们。无法解析时，基线时刻取这一轮开始读取的时刻。升级时的做法见[从现有的库升级](#从现有的库升级)。定基线只写这几个键：之后就按第 2 至 7 步照常从位置往后列，受同样的每轮上限约束，不另设一套列举，也没有单独的进度要记。定基线之后第一次写入 CI 的那一轮，在第 6 步处理结果之前，先按[目标分支的 CI](#目标分支的-ci) 第 4 条用快照判断一次当前状态，在写入这一轮的同一个事务里删去 `ci.recheck`。

   哪些尝试是结果，哪些只记为已处理，按 run 所在的提交分两种：
   - 提交在 `external_ci_carried` 里的，是从现有的库升级时还没有结束的那几轮：结束早于历史基线、尝试编号不大于那一行 `announced` 的，是升级之前已经公布过的，记为已处理；其余的尝试都是结果，不论结束在历史基线之前还是之后。那一行的 `listing` 是 `truncated` 的例外，这个提交的尝试都只记为已处理，见[从现有的库升级](#从现有的库升级)。
   - 其余的，结束时间早于历史基线的尝试记为已处理，不早于历史基线的尝试是结果。

   记为已处理的尝试照样写进 `external_ci_attempts`，那一轮以后重新得出状态时用得到；它们不产生变化，也不为它们另读中间的尝试和 job。当前这次尝试开始于历史基线之前的，之前的各次尝试都结束得更早，同样不另读。所以基线时刻之前 35 天之内创建、基线时还没有结束的 run，不论在列到它之前还是之后结束，基线时刻之后结束的尝试都是结果：列到时还没有结束的进跟踪表，由第 3 步在它结束之后处理；列到时已经结束的，在列到的那一轮处理。
2. 每一轮先读目标分支上由 `push` 触发的最近 100 个 run，这一页同时用于快照。其中创建时间早于位置、不在跟踪表里的 run，`run_attempt` 大于 `external_ci_attempts` 里这个 run 已经处理过的最大尝试的，是重跑产生了新的尝试：当前这次已经结束的，新的各次尝试按第 1 步分为结果和已处理；当前这次还在进行的，把这个 run 记进跟踪表，这次尝试不当作结果，第 3 步在它结束之后处理新的各次尝试。这一页里提交在 `external_ci_carried` 里的 run，不论创建早于还是晚于位置，都按[从现有的库升级](#从现有的库升级)的规则处理。
3. 再按 run 编号读跟踪表里的 run，按上一次再读的时刻从早到晚，从没有再读过的排在最前，每一轮最多 10 个。已经结束的，上次处理过的尝试之后到当前这次的各次尝试按第 1 步分为结果和已处理，处理之后移出跟踪表。GitHub 应答 404 的 run 已经删除，移出，不产生变化。其余的留着，记下这次再读的时刻。状态是 `waiting` 的 run 按[目标分支的 CI](#目标分支的-ci) 的规则算作结束时，这次尝试是一个结果，run 仍留在跟踪表里，直到 GitHub 报告它完成；完成时结论成为失败的，这次尝试作为结果再处理一次，即那里说的部署在这一轮结束之后才失败的情况。升级时带过来、还没有读完的一轮，它在跟踪表里的 run 这一步不读，也不占每轮 10 个的名额，见[从现有的库升级](#从现有的库升级)。
4. 再列出位置之后创建的 run。时间段从位置到这一轮开始读取的时刻，`ci.window` 有值时终点取它；用 `created` 条件按时间段读取，每页 100 个，每一轮最多发 10 个列表请求。GitHub 对带条件的 run 列表最多返回 1000 个，也就是 10 页，所以应答给出的总数超过 1000 时，把终点往前收到时间段的一半，记进 `ci.window`，再读收小之后的时间段。一个时间段的各页按页码在同一轮里读完才使用；读不完的，例如到了请求上限或 60 秒，终点同样收一半。到第 4 步时已经过了 60 秒、一个列表请求也没有发出的，时间段和 `ci.window` 都不变，下一轮再读。时间段不短于一秒，已经只有一秒的不再收小，有两种情况：这一秒里创建的 run 多于 100 个、不超过 1000 个的，照样按页码读完各页，这一轮剩下的列表请求或时间不够的，留到下一轮从这个时间段先读；多于 1000 个的，GitHub 只返回其中 1000 个，读完这 10 页就使用它们，位置随这个时间段越过这一秒，其余的读不到，这一点接受。读完的时间段里，在跟踪表里的 run 跳过；属于升级时带过来、还没有读完的一轮的 run 也跳过，它们由按提交的列举得到，见[从现有的库升级](#从现有的库升级)；其余的 run，`external_ci_attempts` 里还没有的已经结束的尝试按第 1 步分为结果和已处理，当前尝试还没有结束的 run 记进跟踪表。
5. 结果里只知道当前这次尝试，中间的各次尝试按编号单独读取，失败的尝试再读这次尝试自己的 job。时间段里的 run，连同升级时带过来的一轮按提交列到、等着读尝试的 run（见[从现有的库升级](#从现有的库升级)），为此发的请求每一轮合起来最多 20 个：这些 run 按创建时间从早到晚取用，一个 run 一旦取用就发完它需要的全部请求，不拆到两轮；已经发了 20 个请求之后不再取用新的 run，没有取用的留到下一轮。时间上限也一样：这一轮开始取用的第一个 run 不受 60 秒的约束，读完为止；到了 60 秒就不再开始取用别的 run。到第 5 步时已经过了 60 秒的，这一轮照样开始取用第一个 run，读完它就停下。所以有待取用的 run 时，每一轮至少完整取用一个 run，最后取用的那个可以让这一轮超出请求上限或时间上限，例如它重跑过很多次，需要的请求本身就多于 20 个。一轮用的时间因此不超过时间上限加上读完一个 run 的时间；这一轮按提交列举了带过来的一轮的，再加上读完它的列表各页的时间，至多 10 页。第 2、3 步的 run 不受这个上限，跟踪表每一轮最多再读 10 个，重跑的 run 也很少。
6. `ci.recheck` 是 `pending` 的，先按[目标分支的 CI](#目标分支的-ci) 第 4 条用快照判断一次当前状态。然后这一轮新得到的结果按结束时间从早到晚处理，结束时间相同的按 run 编号和尝试编号排列。处理的规则见[目标分支的 CI](#目标分支的-ci)。
7. 时间段里的 run 全部取用的，位置前进到时间段的终点，清掉 `ci.window`；终点就是这一轮开始读取的时刻的，位置前进到这一刻减去 5 分钟的重叠，不停在最后一个 run 上。只取用了一部分的，位置前进到其中取用的 run 里最晚的创建时间，`ci.window` 不变；一个也没有取用的，例如这一轮的上限都用在了带过来的一轮的 run 上，位置和 `ci.window` 都不变。时间段的两端和重叠的部分会再次列出同一个 run，由 `external_ci_attempts` 和跟踪表去重。

这些上限只让读取分几轮完成，不会让位置之后创建的 run 永远列不到，也不会让列到的 run 永远读不到结果：列出位置之后的 run，第 4 步发出了列表请求的每一轮，要么读完一个时间段、位置前进，要么把时间段的终点收小一半，只剩一秒仍读不完的留到下一轮先读；读完的时间段里有待取用的 run 时，取用结果每一轮至少完整前进一个 run；跟踪表有 n 行时，每一行最多隔 n 除以 10 再向上取整那么多轮就再读一次。定基线之后的读取也是这样，位置从基线时刻之前 35 天往后列，几轮之后赶上现在。例如 T0 创建的 run R 一直在进行，T0 之后有 1500 个已经结束的 run：列到 R 时它进跟踪表，时间段收小到 1000 个以内，位置随时间段的终点越过 R，其余的 run 在以后几轮读完；R 结束之后，按编号再读它的那一轮处理它的结果。

定基线跨几轮的例子：在时刻 B 登记项目，位置取 B 之前 35 天，这 35 天里目标分支上创建了 2500 个 run，创建时间各不相同。run R1 和 R2 创建于 B 之前一天，在目标分支最新的提交上，之后目标分支上没有新的 run；B 时它们都还在进行，其余的 run 都在 B 之前结束。第一轮按快照判断一次当前状态，判断的是快照里最新的有结论的一轮，它早于 R1、R2 所在的一轮，随后删去 `ci.recheck`；从位置到这一轮开始读取的时间段超过 1000 个 run，终点收小，直到一个时间段不超过 1000 个，读完它，这一轮的列表请求就用完了。读到的 run 都在 B 之前结束，记进 `external_ci_attempts`，不产生变化，位置前进到这个时间段的终点。以后各轮照样往后列，第四轮列到 R1 和 R2。R1 这时还在进行，进跟踪表，以后结束时由第 3 步处理；R2 在第二轮和第四轮之间以失败结束，结束时间晚于 B，是结果；它所在的一轮不早于上一次判断过的那一轮，在第四轮按[目标分支的 CI](#目标分支的-ci) 第 2 条产生 `target-ci-failed`。R2 早于第四轮结束和晚于它结束，得到的变化相同。其中任何一轮读取失败，什么都不写，下一轮从上一次写入的位置接着列。

接受的限制，范围如下：

- 创建早于基线时刻 35 天、基线时还没有结束的 run，在位置之前，不会被列出，也不在跟踪表里。它结束之后的某一轮还在最近 100 个 run 里的，由第 2 步读到，基线时刻之后结束的尝试是结果；已经不在的，结果读不到。从现有的库升级时还没有结束的几轮按提交列出全部 run，不受这一条限制，见[从现有的库升级](#从现有的库升级)。
- 已经处理过的 run 被重跑时，新的尝试产生在原来的 run 上。它的创建时间早于位置，只在还属于最近 100 个 run 时由第 2 步读到；已经不在的读不到。
- 同一秒里创建了 1000 个以上的 run 时，超出 GitHub 返回的 1000 个的部分读不到。
- 从现有的库升级时还没有结束的一轮，按提交列出超过 10 页的，这一轮不下结论，见[从现有的库升级](#从现有的库升级)。

积压跨越几轮时，各轮的结果按轮次的先后处理，一轮之内才按结束时间排列。

两类共同的规则：

- 评论每一轮最多读 10 页，CI 每一轮的上限见上面第 3 至 5 步；开始读取 60 秒之后都不再发新的请求，例外是第 5 步已经开始取用的 run 和这一轮开始取用的第一个 run，它们的请求照常发完，以及升级时带过来的一轮已经开始的按提交列举，它的各页照常读完，列到的 run 的尝试和 job 仍照第 5 步取用，见[从现有的库升级](#从现有的库升级)。已经读到的照常处理和写入，位置只前进到处理过的部分，其余的下一轮继续。
- 变化、`external_issue_comments`、`external_ci_attempts` 和 `external_ci_tracked` 的新行、`external_ci_carried` 的更新和删除、新的位置和删去的 `ci.recheck` 在同一个事务里写入。一部分读取失败时什么都不写，位置不前进，`ci.recheck` 留着；下一轮重新读到的内容由编号和尝试去重，已经产生的变化不重复产生。
- 位置或历史基线无法解析时，从当前时刻重新定基线，日志写一条警告，之间的历史不回放：评论的位置和历史基线都改为现在；CI 按第 1 步定基线，基线时刻取这一轮开始读取的时刻。跟踪表、`external_ci_attempts`、`external_ci_carried`、失败状态和 `ci.judged` 都保留，基线之后那一次按快照的判断因此不重复已经产生过的失败。
- 位置不因为时间久而作废：服务停了多久，恢复之后都从位置继续读，读不完的分几轮读。

### 从现有的库升级

建立 `external_issue_comments`、`external_ci_attempts`、`external_ci_tracked` 和 `external_ci_carried` 的迁移文件由 speed 的数据库模块执行，不论是离线执行 `devflow migrate`，还是服务启动时的 Migrate 阶段。升级之前保存的状态按下表进入新的模型：

| 现有的保存状态 | 升级之后 |
|---|---|
| `positions` 里的 `comments.since` | 原样作为评论的位置 |
| `positions` 里没有 `comments.baseline` | 第一轮按评论的第 1 步取 `comments.since`，即升级之前读到的位置，作为历史基线。升级之前创建的评论，升级之后被编辑而再次读到，创建时间早于历史基线，不算新评论，不重复通知 |
| `external_changes` 里的 `issue-comment` 变化 | 迁移为每一条在 `external_issue_comments` 建一行：`project_id`、`data` 里的 `comment_id` 和 `issue`、`at`（评论的创建时间）和 `seq`；同一条评论有几条变化的取 `seq` 最小的。升级之前通知过的评论因此在去重表里，`IssueComments` 也数得到它们 |
| `positions` 里的 `comments.processed` | 迁移删去这个键。它记的评论编号都追加过 `issue-comment`，已随上一行进了 `external_issue_comments` |
| `external_target_ci` 的各行 | 原样保留：快照，以及 `announced`，即每个提交已经追加过 `target-ci-finished` 的最大 `attempt` |
| 其中 `finished_at` 为空的行，即升级时还没有结束的轮 | 迁移为每一行在 `external_ci_carried` 建一行，带上 `commit`、`created_at` 和 `announced`，`listing` 为空；再把这一行的 `run`，即这一轮最小的 run 编号，连同 `commit` 和 `created_at` 记进 `external_ci_tracked`，记进来的时刻和上一次再读的时刻为空 |
| `external_positions` 的 `ci_failing` 和 `ci_failing_since` | 原样保留，是 CI 是否正在失败、从何时开始的起点 |
| `positions` 里的 `ci.judged` | 原样保留，是上一次判断过的那一轮 |

升级之前的库里没有 `ci.baseline`，升级之后登记的项目在登记的事务里就写下它。升级之后第一次启动服务时，external 在开始观察之前，用服务的时钟为没有 `ci.baseline` 的每个项目按[按历史增量读取](#按历史增量读取) CI 的第 1 步定基线，基线时刻取这一刻，`github` 来源那一行不在的新建一行。离线执行 `devflow migrate` 只执行迁移文件，这一步留到之后第一次启动服务时做。不比较新旧两种状态里的各轮，也不用升级之前的 `read_at`。

定基线之后照常读取，与登记项目之后相同，只多出带过来的失败状态和升级时还没有结束的几轮：

- 失败状态和上一次判断过的那一轮参加基线之后那一次按快照的判断，也参加以后各个结果的判断。同一次失败不产生第二条 `target-ci-failed`；停机期间已经恢复的，那次判断追加 `target-ci-recovered`。
- 升级时还没有结束的那几轮，它们的 run 按 `external_ci_carried` 处理：结束早于历史基线、尝试编号不大于 `announced` 的是升级之前已经公布过的，记为已处理；其余的尝试都是结果，不论结束在这次启动之前还是之后。`listing` 是 `truncated` 的一轮例外，它的尝试都只记为已处理，见下面按提交列举超过 1000 个的情况。这些结果按[目标分支的 CI](#目标分支的-ci) 的规则产生变化：`announced` 挡住同一个 `attempt` 的第二条 `target-ci-finished`，带过来的失败状态挡住同一个提交的第二条 `target-ci-failed`。
- 带过来的一轮按提交列全、列到的 run 都读完之后才处理它的结果，免得只凭编号最小的那个 run 就得出这一轮的结论。迁移只把编号最小的 run 记进跟踪表，同一轮的其他 run 不论创建在位置之前还是之后，都由按提交的列举得到，不靠位置和最近 100 个 run 去碰。每一轮在第 2 步之后、第 3 步之前，取 `listing` 为空的一行，每一轮最多一行：没有列举失败过的排在前面，`created_at` 早的先取；失败过的排在后面，上一次列举失败得早的先取，所以一行一直失败也挡不住别的行。用 GitHub 的 workflow run 列表按提交列出这一轮的全部 run：`head_sha` 是这一轮的提交，`branch` 是目标分支，`event` 是 `push`，每页 100 个，按页码读，最多 10 页。GitHub 对带条件的 run 列表最多返回 1000 个，正好是这 10 页。一行的列举开始了就把各页读完，不受 60 秒和第 4 步每轮 10 个列表请求的上限约束；列到的 run 的尝试和 job 不在列举时读，照第 5 步取用，受每轮的上限约束。
  - 应答给出的总数不超过 1000 的，各页读完就是这一轮的全部 run，`listing` 写为 `done`，列到的 run 都记进跟踪表，迁移记进来的那个 run 也按列表里的状态处理：当前这次尝试还没有结束的，上一次再读的时刻记为这一刻，以后由第 3 步照常再读；已经结束的，这个时刻为空，等着读它的尝试。列表里没有迁移记进来的那个 run 的，例如它已经被删除，把它移出跟踪表，这一轮按列到的其他 run 处理。等着读尝试的 run 和第 5 步时间段里的 run 一起按创建时间从早到晚取用，共用第 5 步每轮 20 个请求和 60 秒的上限，读不完的下一轮继续。取用一个这样的 run 时按编号再读它，中间的尝试和失败尝试的 job 照第 5 步单独读取，读到的尝试写进 `external_ci_attempts`，不产生变化，run 移出跟踪表；再读时它又在进行的，例如被重跑，留在跟踪表里，记下这次再读的时刻。按编号再读时 GitHub 应答 404 的，run 已经删除，和第 3 步一样移出跟踪表，不产生变化；取用时其他的请求失败的，和第 5 步一样算 CI 这一部分读取失败。
  - 这个提交在跟踪表里没有等着读尝试的 run 时，这一轮读完。读完之前这一轮的结果都不处理；读完的那一轮观察，把这个提交在读完之前写进 `external_ci_attempts` 的尝试按 `external_ci_carried` 的 `announced` 和历史基线分为结果和已处理，结果和这一轮观察的其他结果一起按第 6 步的次序处理。
  - 总数超过 1000 的，这一轮列不全，不下结论：`listing` 写为 `truncated`，日志写一条警告，迁移记进跟踪表的 run 移出；这个提交的 run 以后不论由哪一步读到，尝试都只记为已处理，不产生变化。这一点接受。
  - 列举的请求失败的，已经读到的各页不用，这一行只记下这次失败的时刻，连续失败的次数加一，`listing` 仍为空，以后按上面的次序重试；连续第 3 次失败时，日志写一条警告，写明提交和错误。这不算 CI 这一部分读取失败，这一轮其余的读取照常写入。
- 读完之前，第 2 步和第 4 步读到的属于这个提交的 run 跳过，第 3 步不读这个提交在跟踪表里的 run，它们也不占每轮 10 个的名额。读完之后，这个提交的 run 照常由第 2 至 5 步读取和去重，尝试按上面第一条分。
- `external_ci_carried` 的 `announced` 是带过来的一轮已经公布到第几次尝试的权威记录。这一轮追加 `target-ci-finished` 的事务同时把它改成这次的 `attempt`；`external_target_ci` 里有这一轮的行时，同一个事务把那一行的 `announced` 改成相同的值。快照里这一轮的行可能已经删去，例如这个提交出了最近 100 个 run 而那一行还没有结束；按[目标分支的 CI](#目标分支的-ci) 第 4 条为这一轮补写一行时，`announced` 取自 `external_ci_carried`。`listing` 是 `done`、这个提交的 run 都已经结束并移出跟踪表、结果都已经处理时，这一轮结束：使它成立的那一轮观察在写入 CI 的同一个事务里删去 `external_ci_carried` 的这一行。快照里这一轮还有行的，那一行带着同样的 `announced`，按快照的规则保留；之后这个提交的 run 再重跑，照定基线的规则处理。

其余的 run 照定基线的规则：结束早于这次启动的尝试记为已处理，不产生变化；之后结束的是结果。

四种升级之前的状态，升级之后的结果：

- 库里有一轮 C 还在进行，另有一轮 E 比它新、已经结束，是上一次判断过的那一轮；C 在升级停机期间结束。C 在 `external_ci_carried` 里，它结束的尝试大于 `announced`，是结果：按提交列出 C 的全部 run、读完它们之后一起处理，C 这一轮结束，追加 `target-ci-finished`，`external_ci_carried` 里 C 的行在同一个事务里删去。C 早于 E，按[目标分支的 CI](#目标分支的-ci) 第 2 条不影响失败和恢复，和不升级时 C 晚于 E 结束的情况相同。
- 升级之前改了目标分支，之后新的目标分支上只读到过还没有结束的轮，`ci.judged` 是 `-`。改目标分支和升级之间在新的目标分支上结束、已经不在最近 100 个 run 里的 run X，所在的轮不在 `external_target_ci` 里，因而不在 `external_ci_carried` 里；X 结束早于这次启动，列到时记为已处理，不产生变化。这个判断只用 X 的结束时间和历史基线，不需要升级之前的版本留下的任何时刻，库里有没有已经结束的轮都一样。
- 一轮的 `attempt` 是 3、`announced` 是 2、还没有结束：第 1 次尝试失败和第 2 次尝试通过都已经通知过，失败状态已经清除。这一轮的 run 的第 1、2 次尝试不大于 `announced`、结束早于历史基线，记为已处理；第 3 次尝试结束时是唯一的结果，追加 `target-ci-finished`，`attempt` 是 3，失败和恢复只按它判断，第 1、2 次的失败和恢复不重复。
- 一轮 c50 还在进行，有两个 run：最小编号的 R1 由迁移记进跟踪表，在升级停机期间成功结束；R2 在 R1 之后以失败结束，它不在最近 100 个 run 里，创建时间也早于定基线写下的位置，第 2 步和第 4 步都读不到它。第一轮按提交列出 c50 的全部 run，得到 R1 和 R2，两者都已结束，创建都早于位置，在这一轮第 5 步最先取用、读完，一起处理，按结束时间排列：R1 结束时 R2 还在进行，这一轮没有结论；R2 结束时这一轮变为失败，全部 run 都已结束，结论是失败，只追加这一条 `target-ci-finished`，失败和恢复按[目标分支的 CI](#目标分支的-ci) 第 2 条判断；`external_ci_carried` 里 c50 的行在同一个事务里删去。只凭 R1 就会先得出这一轮通过，追加一条结论不对的 `target-ci-finished`。

接受的限制：不在 `external_ci_carried` 里的轮，即升级时 `external_target_ci` 里没有它、或者它的行已经结束的轮，在这次启动之前结束的尝试都只记为已处理，只经基线之后那一次按快照的判断体现。例如升级之前的版本最后一次读 CI 之后才开始、停机期间结束的轮，以及那时已经结束、停机期间又重跑的轮。当前状态是失败而没有公布过的，那次判断追加 `target-ci-failed`；在停机期间失败又重跑通过的，不通知；这些尝试也不追加 `target-ci-finished`，账上没有它们的 CI 耗时。带过来的一轮按提交列出超过 10 页的，不下结论，见上。

### 读取远端

远端的分支只需要知道名字和末端，不需要它们的提交，所以平时只查询，不抓取：

1. 在登记的克隆里执行 `git ls-remote --heads origin`，得到全部远端分支和各自的末端，包括目标分支的。远端没有目标分支时算读失败，写明是哪个分支。
2. 目标分支的末端与快照相同，而且克隆里有这个提交的，到此为止。
3. 否则执行 `git fetch origin +refs/heads/<目标分支>:refs/remotes/origin/<目标分支>`，再确认第 1 步得到的末端已经在克隆里。仍然没有的，例如两步之间目标分支又被强制更新，算读失败，下一轮重新读。
4. 写入远端的分支、目标分支的末端和新提交。

抓取的效果与用户自己执行 `git fetch` 相同：下载远端已有的提交，更新 `origin/<目标分支>`。它不创建提交，不改动分支和工作区，另有以下限制，使它不影响会话：

- 只抓取目标分支。后台更新了工作分支的远端跟踪分支之后，`git push --force-with-lease` 会以为用户已经看过远端的新提交，不再阻止覆盖。
- 不写 `FETCH_HEAD`，不取标签和子模块，不触发 git 的自动整理，不运行用户的 git 钩子（包括配置里用 `hook.<名字>.event` 定义的钩子）。
- 会话恰好也在抓取、争用引用的锁而失败的，算这一轮读失败，下一轮再读。

抓取被取消或失败时，git 先收到 SIGTERM，留一段宽限再收到 SIGKILL，它来得及删掉自己持有的引用锁。抓取用足够大的对象数上限让 git 把收到的对象逐个写成松散对象，不经过 `index-pack`，所以中断的抓取不会留下 `tmp_pack_*`、`tmp_idx_*`、`tmp_rev_*` 或 `pack-*.keep`。留在克隆里的松散对象是完整的，下一轮写同样的名字，不会越积越多；每次中断最多多出一个 `tmp_obj_*`，由 git 自己的清理处理。一次抓取很多对象时，这些对象按单个文件存放，2 万个对象约产生 2 万个文件、82 MB，用户的下一条 git 命令可能因此触发 gc。部分克隆的抓取仍经过 `index-pack`，这个限制同样存在。

### 目标分支的移动

目标分支的末端与快照不同时，追加一条 `target-moved`，并更新提交的快照：

- 新提交是从新末端可达，而从旧末端和 `baseline` 都不可达的提交。
- `forced` 为真时，另外去掉从新末端不可达的提交。去掉的提交不再算在目标分支上，已落地的单元由 `NotReachable` 判断出提交已经消失（REQ-reconcile-012）。

历史改写到 `baseline` 之前时，改写出来的旧提交从旧末端和 `baseline` 都不可达，照上面的定义会全部成为新提交，逐个作为异常提出。改写之后过了很久，git 可能已经清理了旧的提交；换了登记的克隆，旧的提交也可能不在里面。这时旧末端和 `baseline` 已经找不到。两种情况这样处理：

1. 旧末端找不到的，`forced` 为真，计算时不排除它。
2. `baseline` 找不到的，旧末端还在就以旧末端为新的 `baseline`，旧末端也不在就以新末端为新的 `baseline`。
3. `forced` 为真，`baseline` 不是新末端的祖先，而且算出的新提交超过 200 个的，以新末端为新的 `baseline`。第 2 步换过 `baseline` 的同样检查。不超过 200 个的照常算新提交，否则小范围的强制更新带进来的、没有登记的提交会漏掉。

以新末端为 `baseline` 的那一次没有新提交，它带进来的提交不参加 REQ-reconcile-015 的核对。没有改写过历史时，`baseline` 和旧末端都是当前末端的祖先，不会找不到。

服务停止期间目标分支移动过几次，恢复之后只得到一条 `target-moved`，`from` 是停止之前的末端（REQ-operations-017）。落地由 `ledger` 对全部登记过上车、之后没有下车和落地的合并段调用 `OnTarget` 得出，不依赖变化的条数（[ADR-landing-from-target](../../adr/adr-landing-from-target.md)）。

### 目标分支的 CI

同一个提交上由推送触发的 workflow run 合成一轮。各轮的次序按 run 第一次创建的时间排，重跑不改变次序；创建时间相同的，按这一轮最小的 run 编号排，编号大的较新。每一轮这样得出：

- 状态是 `waiting` 的 run 在等人批准部署或者等计时结束，可能等很多天，不能让它挡住其他检查的结果。读取它的 job，去掉还在等待的，其余的 job 都完成时，把这个 run 当作已经结束：有 job 失败算失败，否则算成功，结束时间是这些 job 最晚的完成时间。一个 job 也不剩的 run：没有重跑过（`attempt` 为 1）的不参加这一轮，全部 run 都这样的提交不算有一轮 CI；重跑过的（`attempt` 大于 1）算作没有结论，既不算失败，也不算恢复，所以部署失败之后重跑、正在等批准的，目标分支仍然是失败。
- `attempt` 是其中最大的一个。重跑之后，这一轮重新算进行中。
- 开始时间是 `attempt` 等于这个最大值的 run 中最早的开始时间，结束时间是全部 run 都结束时最晚的更新时间。同一个 `attempt` 记过结束之后，部署获得批准而继续运行的，不变回进行中，起止时间也不再改。已经追加过 `target-ci-finished` 的 `attempt`，这一次仍有结论（通过或失败）时起止时间用库里的；这一次结果变成没有结论时不保留，后来再得到结论时用当时的起止时间。这一次还在进行而原来已有结论时，结果、失败的 job、链接和时间一起保留，直到这一轮有新的结论。
- 有一个 run 结束，而且结论是 `failure`、`timed_out` 或 `startup_failure`，这一轮立即是失败，不等其他 run。失败的 job 从当时已经失败的 run 读取；失败 run 里一个 job 也没有的写 workflow 的名字，没有名字的写 workflow 文件名，再没有的写“run <编号>”，`Failed` 里没有空字符串。有多个失败的 run 时，取结束最早的一个，结束时间相同的按创建时间和 run 编号；`target-ci-failed` 的 `At` 和 `url` 都来自这一个 run。
- 全部 run 都结束，结论是 `success`、`skipped` 或 `neutral`，而且至少有一个 `success`，这一轮是通过。
- 其余的没有结论，例如被后来的推送取消。它既不算失败，也不算恢复。

快照里的各轮由最近 100 个 run 的当前状态得出。这一页里已经没有的提交，库里还没有结束的一行删掉；已经结束的行保留，不论是不是出了最近 100 个 run 的范围。最近 100 个 run 中最早的那个提交可能不完整，不参加快照的计算，除非全部 run 不满 100 个。读取 GitHub 或 job 失败、读取期间目标分支被改动，都算这一部分读失败，错误文字以“cannot read target branch CI: ”开头；目标分支改动时写 `target branch changed from "<原分支>" to "<新分支>" while reading`。

变化由[按历史增量读取](#按历史增量读取)得到的结果逐个产生。每处理一个结果，重新得出它所在那一轮在这个结果结束时的状态：规则同上，只是每个 run 取到这一刻为止最近一次结束的尝试，这一刻还没有结束的尝试算进行中；同一轮里已经处理过的结果取自 `external_ci_attempts`。所以一个 run 先失败、重跑之后通过，这一轮先变为失败，再变为通过。产生变化的规则：

1. 一轮结束并且有结论，追加 `target-ci-finished`。同一个提交的同一个 `attempt` 只追加一次：每一个提交记下已经追加过的最大 `attempt`，即快照里这一轮的行的 `announced`，升级时带过来的一轮以 `external_ci_carried` 的 `announced` 为准；这一轮结束、有结论而且 `attempt` 更大时追加，追加之后在同一个事务里改成这个 `attempt`。结果后来变成没有结论，或者 `attempt` 变小，记下的值都不变。没有结论的不追加，它的用时没有代表性。
2. 结果所在的一轮不早于上一次判断过的那一轮时，判断失败和恢复：这一轮变为失败，而 CI 现在没有在失败，或者这个提交没有记过失败，追加 `target-ci-failed`，失败的 job 和链接取自这次尝试；这一轮变为通过，而 CI 正在失败，追加 `target-ci-recovered`。之后这一轮成为上一次判断过的那一轮。比它更早的一轮，后来得出结论也不再影响失败和恢复；上一次判断过的那一轮按它的次序（创建时间、run 编号、提交）记住，那一行删掉之后仍能比较。
3. CI 正在失败期间，同一个提交重跑之后再失败，不再追加；新提交又失败的，各追加一次，失败的开始时间不变。恢复之后又失败的，同一个提交也追加，失败的开始时间从这一次重新记。部署在这一轮结束之后才失败的，也按第 2 条处理。
4. 定基线之后第一次写入 CI 的那一轮，即 `ci.recheck` 是 `pending` 的那一轮，在处理这一轮的结果之前，用快照里最新的有结论的一轮按第 2 条判断一次当前是不是失败，和登记项目之后第一次观察一样：这一轮是失败的，而 CI 现在没有在失败，或者这个提交没有记过失败，追加 `target-ci-failed`；这一轮是通过的，而 CI 正在失败，追加 `target-ci-recovered`；之后这一轮成为上一次判断过的那一轮。快照里没有有结论的一轮的，不判断，`ci.judged` 没有值时写 `-`。失败状态和上一次判断过的那一轮照常参加这次判断：改目标分支时它们已经清空；位置无法解析和从现有的库升级时保留，所以同一次失败不再追加，已经恢复的照常追加 `target-ci-recovered`。这次判断不追加 `target-ci-finished`，它只由各个结果按第 1 条追加；结束早于历史基线的尝试记为已处理，所以基线之前结束的轮不追加，从现有的库升级时还没有结束的几轮除外。跟踪表里创建很早的 run 结束时，它所在的一轮在快照里可能没有行，这时按这个结果补写一行，升级时带过来的一轮补写的行 `announced` 取自 `external_ci_carried`，照第 1 条追加 `target-ci-finished`；这一轮早于上一次判断过的那一轮时，按第 2 条不影响失败和恢复。

`CIFailure` 和 `CIFailingSince` 随这些规则更新，处理完一轮观察的全部结果之后，它们和 `Facts.CI` 都是最新的状态。

服务停着期间结束的尝试，恢复之后从位置继续读到，照样按结束的次序处理：停机期间失败又重跑通过的，恢复之后先后追加 `target-ci-failed` 和 `target-ci-recovered`（REQ-operations-017、REQ-operations-035）。停机再久也一样，积压按[按历史增量读取](#按历史增量读取)的上限分几轮读完。从现有的库升级之后的第一次启动不在此列，它按定基线处理，见[从现有的库升级](#从现有的库升级)。

接受的限制：

- 目标分支强推回以前的提交时，新推送的 run 并入那个提交原来的一轮，各轮的次序不变，失败要到下一次推送才恢复。
- 一轮结束之后，另一个 run 又以相同的 `attempt` 重跑，它在结束之前 `Facts.CI` 仍显示这一轮已经结束。
- 一个提交的全部 workflow 都要等批准时，等待批准的时间算进 CI 的用时。
- 创建早于基线时刻 35 天、基线时还没有结束的 run，重跑出了最近 100 个 run 的旧 run，同一秒里创建的 1000 个以上的 run，以及跨越几轮的积压，按[按历史增量读取](#按历史增量读取)里接受的限制处理。
- 从现有的库升级时，不在 `external_ci_carried` 里的轮在这次启动之前结束的尝试，以及按提交列出超过 10 页的带过来的一轮，按[从现有的库升级](#从现有的库升级)里接受的限制处理。

### 提交之间的关系

提交可能只在某个克隆里，还没有推送。查提交和计算提交之间的关系时，git 在登记的克隆里执行，并用环境变量把其他克隆的对象目录作为只读的备用对象库，所以各克隆的提交在一次计算里都能看到，不需要复制，也不写入任何克隆。抓取时不设备用对象库，否则 git 会以为提交已经有了而不下载。

历史不完整的克隆不作备用对象库，因为 `git rev-list` 遇到缺少的历史可能不报错而给出错误的结果。只在这样的克隆里的提交仍然算存在，但计算不了它与其他提交的关系，返回错误。

简写对应几个提交时，`OnTarget` 返回 false，`NotReachable` 把它算作不可达，`ResolveCommit` 仍按 `missing` 处理。克隆里个别对象没有读权限时，服务发现不了，会当成没有这个提交。

只在远端的工作分支上、哪个克隆里都没有的提交，按 `NotReachable` 的规则算不可达。送审的提交在本机，它的祖先也都在本机，所以这样的提交一定是送审之后别处推送来的新提交。

合并段的提交是从末端 `tip` 可达、从基点 `base` 不可达的提交，与 `train` 认定的合并段相同。`tip` 在不在目标分支上，结果都一样。

`NotReachable` 先用 `git cat-file --batch-check` 找出不存在的提交，它们直接算不可达，因为 `git rev-list` 遇到不存在的提交会整个失败。`git rev-list` 按提交时间决定遍历次序，把待查提交和 `^from` 放进同一次执行时，`from` 一侧有提交时间较早的历史会提前停止标记，把仍可达的提交算成不可达。所以分别用 `git rev-list --stdin` 列出从待查提交可达的提交和从 `from` 可达的提交，再从前者去掉后者，新的在前的次序照旧。`git rev-list` 最多执行三次（没有 `from` 时两次），git 的总次数不随提交的个数增加，随克隆的个数增加，代价与历史的长度成正比。

### 改动身份

改动身份是 `base..tip` 的严格树变化，作为可选的比较和审计能力（REQ-ledger-098）。它只由两棵完整文件树的差异决定：包含每个变化项的状态、旧/新文件模式、旧/新对象 ID 和路径的原始字节；不比较提交号、提交数、提交信息、作者、时间、父提交、reflog 或补丁文本，不做重命名或复制检测、textconv、外部 diff、空白归一化或语言级归一化。模式包含普通文件、可执行文件、符号链接和 gitlink（子模块），gitlink 的对象 ID 按原样比较。

只使用项目已有的本地克隆和对象，不 fetch、不访问网络、不写引用、不改工作区，也不更新 git 索引或 `FETCH_HEAD`。在克隆集合里选择一个可读、非浅、同时含两个提交的克隆；其他可读克隆可作为 alternates，但对象格式以选中的克隆为准。找不到这样的克隆时返回 `external-unavailable`，不把缺失的提交当作空差异或内容不同。摘要与克隆无关，查找多个克隆不改变结果。时间限制沿用 30 秒上限；调用方取消时返回 `context.Cause(ctx)`，不改写成 `external-unavailable`。

对选中的非浅克隆和解析后的完整提交 ID 执行等价的只读命令：

```text
git -C <clone> \
  -c core.attributesFile=/dev/null -c diff.external= -c diff.renames=false \
  -c diff.noprefix=false -c diff.relative=false -c diff.ignoreSubmodules=none \
  -c color.ui=false \
  diff-tree -r --raw -z --no-renames --no-abbrev --no-commit-id --no-textconv --no-ext-diff <base> <tip>
```

同时在隔离环境中禁用外部 diff、textconv、系统属性和用户配置，不得让 `.gitattributes`、`diff.*` 用户配置、submodule 配置或工作区内容影响结果。命令先确认 `base` 是 `tip` 的祖先且 `base != tip`；检查祖先失败或读取差异失败都归为 `external-unavailable`，不能误判为内容不同。

解析 `--raw -z` 记录，每个记录包含：

- 状态字节：`A`（新增）、`D`（删除）、`M`（修改）、`T`（类型变化）。`--no-renames` 下不允许出现 `R`/`C`；出现 `U`、`X` 或无法解析的记录视为 git 读取失败。
- 旧模式、新模式：git 输出的 6 位八进制字符串，例如 `100644`、`100755`、`120000`、`160000`。
- 旧对象 ID、新对象 ID：完整小写十六进制；缺失一侧为对应对象格式长度的全零 ID。
- 路径：git `-z` 输出中的原始字节，不带结尾 NUL；不得做 Unicode 归一化、转义或清理。路径重复视为解析失败。

将记录按路径原始字节的字典序（`bytes.Compare`，无符号字节）升序排列，然后按以下字节序列直接送入 SHA-256（`\0` 表示一个 NUL 字节，不要写成字符 `\0`）：

```text
"devflow.change-identity\0"
"version=" + 十进制 Version + "\0"
"rules=" + Rules + "\0"
"object-format=" + ObjectFormat + "\0"
"count=" + 十进制记录数 + "\0"
对每条记录按排序后的顺序：
  "record\0" + 状态字节 + "\0"
  "old-mode=" + 旧模式 + "\0"
  "new-mode=" + 新模式 + "\0"
  "old-oid=" + 旧对象 ID + "\0"
  "new-oid=" + 新对象 ID + "\0"
  "path-len=" + 十进制路径字节数 + "\0" + 路径原始字节 + "\0"
```

字段长度用十进制且带分隔符，避免路径或模式拼接歧义。空树差异也计算摘要（`count=0`），得到固定摘要；它不包含提交信息或提交数，符合严格树变化口径。`Files` 等于记录数。算法版本或规则集标识参与比较；行内版本与当前常量不同的，由 `ledger` 重新计算，重算完成前不得把旧身份当作相等。

### 改动规模

改动规模是 `base` 和 `tip` 两棵文件树的差别，不逐个提交相加，所以同一行先改后改回的不计入。在上车之前整理过提交的单元上，两种算法的结果几乎相同。历史不完整的克隆不用于计算：`tip` 或 `base` 只在这样的克隆里时不当作不存在；只存在于浅克隆的提交、历史不完整和提交列表为空返回计算错误，既不是 `invalid-argument` 也不是 `external-unavailable`。推算基点时 `tip` 与目标分支末端没有共同祖先，历史完整时结论确定，返回 `invalid-argument`；目标分支末端不在任何克隆里，返回 `external-unavailable`。

1. 用 `git diff --numstat -z -M` 列出每个文件增加和删除的行数。这条命令固定识别改名和 diff 算法，改名的文件按新的路径算一个；不使用外部的差异程序和文本转换，不读仓库的 `.git/info/attributes` 和用户的 git 配置，所以同样的两个提交在任何时候得到同样的结果。二进制文件只计文件数。
2. 用 `git check-attr --source=<tip>` 读出 `tip` 里的 `.gitattributes` 给每个文件的标记。只看 `tip` 里的，工作区没有提交的改动、仓库的 `.git/info/attributes`、系统和全局属性文件都不影响结果。这两条命令都支持 SHA-256 仓库。
3. 按下表从上到下分类，先符合的为准。仓库标记的优先于内置的规则，用来纠正内置规则判断错的文件（REQ-ledger-059）。

| 次序 | 依据 | 分类 |
|---|---|---|
| 1 | 标记了 `linguist-generated`（[REF-linguist](../../references.md)） | 生成的文件 |
| 2 | 标记了 `linguist-documentation` | 文档 |
| 3 | 标记了 `devflow-test` | 测试 |
| 4 | 文件名是 `go.sum`、`package-lock.json`、`pnpm-lock.yaml`、`yarn.lock`、`Cargo.lock`、`poetry.lock` 或 `uv.lock` | 生成的文件 |
| 5 | 文件名符合 `*_test.*`、`test_*.py`、`*.test.*` 或 `*.spec.*`，或者是 shell 的测试脚本 `*-test.sh`、`*-test.bash`、`test-*.sh`、`test_*.sh`、`test-*.bash`、`test_*.bash` 或 `*.bats`（REQ-ledger-100），或者在名为 `test`、`tests`、`testdata`、`e2e`、`fixtures`、`__tests__`、`__fixtures__` 或 `__mocks__` 的目录之下 | 测试 |
| 6 | 文件名符合 `*.md`、`*.rst`、`*.adoc` 或 `LICENSE*`，或者在名为 `docs` 的目录之下 | 文档 |
| 7 | 其余 | 代码 |

仓库标记按 git 的布尔属性取值：真值为标记，假值或写成 `-属性` 为取消，未指定按未标记处理。标记写成取消的，例如 `-linguist-generated`，跳过内置规则里同一种分类。内置分类规则的版本初值为 1，第 5 行加上 shell 测试脚本的命名之后为 2；已经记录的改动规模不重新计算，保留记录时的版本。第 4 行到第 6 行的内容改变时，`Rules` 加一，使用方由此知道两次结果按不同的规则得出。

### 代码追溯

`Blame` 照 SZZ 的办法（[REF-szz](../../references.md)），在登记的克隆里执行只读的 git 命令：

1. 用 `git diff -U0 -w -M` 比较父提交和 `commit`，得到修改之前一侧的各段行号。只增加行的段没有修改之前的行，跳过；只改了空白的行不出现在比较的结果里。二进制文件和子模块跳过。改名或移动的文件用修改之前的路径。
2. 每个文件用一次 `git blame -w --porcelain`，带上这些段的 `-L`，在父提交上查出每一行最后由哪个提交写入。
3. 按写入的提交合计行数。

不按行数设上限：大面积重写的修复会得到很多候选，照实返回各自的行数，由使用方列出，用户判断。

### GitHub 的配额

- 每个 GET 都带上次得到的 `ETag`，没有变化时 GitHub 返回 304，不消耗配额。起点不变时请求的地址也不变，空闲的项目因此几乎不消耗配额。304 带 `Link` 头时下一页取自它，不带时沿用上一次保存的。
- 缓存只在内存里：键由 GET 方法、含 `BaseURL` 路径前缀的绝对路径、规范化查询串和 token 的 SHA-256 摘要组成；默认最多 512 条、64 MiB 响应体，超出按最近最少使用淘汰，重启之后第一轮消耗正常的配额。凭据变化切换 token 作用域，不清空缓存，旧作用域的条目按最近最少使用淘汰。
- 剩余配额低于总量的 20% 时，`github` 的间隔拉长到 5 倍，直到配额重置；`remote` 和 `clone` 的间隔不变。拉长间隔不算读失败。一轮开始的时刻早于上次读 `github` 的时刻，说明时钟拨回了，这一轮就读 `github`，并把上次读的时刻改成这一轮开始的时刻。
- 配额用完或被限流时，在 GitHub 给出的时刻之前不再发请求。时刻先看应答的 `retry-after`，没有时看配额用完之后的重置时间（[REF-github-rate-limits](../../references.md)）。
- 被限流而两者都没有给出的，至少等 1 分钟；再请求仍被限流的，等待的时间逐次加倍，最长 1 小时，请求成功之后重新从 1 分钟算起。
- 等待期间对全部项目都不发请求，因为配额和限流按账号计算，不按仓库。其间的各轮算读失败。
- 单次暂停最长 65 分钟，到了就放一个请求试探；现在的时刻早于暂停开始的时刻时同样放一个请求试探。
- 401 不改变配额和暂停，因为被拒绝的请求带的不是这个账号的配额。收到 401 之后不再发请求，直到重新登录取得不同的凭据，或者过了 10 分钟放一个请求试探；重新登录取得不同的凭据时清除暂停、配额和 401 的记录。
- 共享客户端关闭自动重定向：普通读取只跟随同源 301、302、307、308，跨源在发送前拒绝；`JobLog` 只跟随 302，并在离开初始源后去掉 `Authorization` 与 `X-GitHub-Api-Version`；写请求不跟随任何 3xx。重定向最多 10 次，单个响应体（含重定向响应体）上限 64 MiB，超限按 GitHub 失败处理。

## 错误与失败语义

| 失败 | 使用方看到什么 | 恢复 |
|---|---|---|
| GitHub 登录失效，或者没有权限 | `github` 读失败，`detail` 写明是登录问题 | 用户重新登录之后，下一轮用新的凭据，不需要重启服务 |
| 服务用不了 `origin` 的登录方式，例如 SSH 代理没有运行 | `remote` 读失败，`detail` 写明 git 的错误 | 用户修好登录方式，或者把 `origin` 改为 HTTPS 地址 |
| GitHub 连不上、返回 5xx 或超时 | 相应的来源读失败 | 按间隔再读，同一轮内不重试 |
| 配额用完，或者被限流 | `github` 读失败，`detail` 写明是限流和预计恢复的时刻 | 等到该等的时刻再读，见[GitHub 的配额](#github-的配额) |
| 一个克隆打不开 | `clone` 读失败，`detail` 写明路径 | 恢复目录，或者用新路径重新登记 |
| 登记的克隆打不开 | `remote` 和 `clone` 读失败，`OnTarget`、`NotReachable` 和 `SegmentCommits` 返回错误，`ResolveCommit` 返回 `unknown` | 恢复目录，或者用新路径重新登记 |
| 登记的克隆被另一个项目取得 | `remote` 和 `clone` 读失败，`fetchTarget`、`OnTarget`、`NotReachable` 和 `SegmentCommits` 返回错误，`ResolveCommit` 返回 `unknown`；`detail` 为 `the registered clone already belongs to another project; register it again with a new path` | 用新路径重新登记 |
| `Refresh` 的来源失败 | 返回错误，成功的来源已经写入 | 调用方按现有的快照和读不到的规则继续 |
| 评论或 CI 的位置无法解析 | 没有变化，日志写一条警告 | 从现在重新定历史基线，之间的历史不回放，见[按历史增量读取](#按历史增量读取) |
| 一轮的历史读不完 | 没有错误，已经读到的照常产生变化 | 下一轮从位置继续 |

`external` 的对外失败统一为 `*apperr.Error`（`urn:devflow:<code>`），共享客户端内部的 `github.Error` 不越过模块边界，也不保留旧错误命名空间或兼容别名。GitHub 读取失败在 `external` 边界映射为 `external-unavailable`（确定的调用输入错误映射为 `invalid-argument`），取得凭据失败映射为 `auth-error`；上下文取消和调用方超时原样保留。

只读地查询远端时，git 也可能调用用户的凭据程序删除登录被拒绝的那一份凭据，与用户自己执行 `git fetch` 相同。远端偶然返回 401 时，用户保存在 `store` 或钥匙串里的这一份凭据会被删掉，之后的推送需要重新登录。

`Outages` 的 `detail` 是最近一次失败的原因，用英文写明读不到什么，不出现内部错误码和只供日志的底层原因，由 `reconcile` 原样放进异常（REQ-operations-018、REQ-operations-019）。恢复之后写下结束的时刻，异常随即消失，随后的核对用的是新的快照（REQ-operations-021）。

后台的抓取最长 2 分钟，因为只下载目标分支上新的提交；由 `ResolveCommit` 引起的最长 30 秒，包括等待正在进行的抓取。`OnTarget`、`NotReachable`、`SegmentCommits`、`ChangeSize`、`ChangeIdentity` 和 `Blame` 各最长 30 秒，到期返回错误。读取 GitHub 的单个请求最长 20 秒。查询远端的分支最长 30 秒；远端确认目标分支的末端是否在克隆里和计算目标分支的移动合起来最长 30 秒；读取每个克隆最长 30 秒。时限到期的说明写“timed out (30 seconds)”或“timed out (2 minutes)”，带克隆的路径或目标分支，不出现 `context deadline exceeded` 和内部错误码。这些时限都用注入的时钟计时。

全部读取都可以重复。

## 并发与事务边界

- 最多同时观察 4 个项目。同一个项目的抓取用一把锁互斥，因为同时抓取会争用引用的锁而失败。查提交不需要这把锁。
- 读取全部完成之后才开事务。事务里重新读取快照再比较，所以定时观察与 `Refresh` 相继写入时，后一个看到的是前一个的结果，不会产生两条相同的变化。
- 三个来源在不同的事务里写入，快照中它们最多相差一个间隔。由此产生的短暂不一致由对账的宽限时间吸收。
- 提交之后才唤醒使用方。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 登记项目和克隆 | 已实现 | `internal/external/register.go`、`internal/external/projects.go`、`internal/external/origin.go` |
| 观察 GitHub | 已实现 | `internal/external/issues.go`、`internal/external/comments.go`、`internal/external/pulls.go` |
| 观察远端和克隆 | 已实现 | `internal/external/remote.go`、`internal/external/clones.go`、`internal/external/target.go` |
| 目标分支的 CI 快照 | 已实现 | `internal/external/ci.go`、`internal/external/ci_rounds.go` |
| 按历史增量读取评论和目标分支的 CI，CI 的跟踪表，定基线和 `ci.recheck` | 已实现 | `internal/external/comments.go`、`internal/external/ci.go`、`internal/external/ci_history.go`、`internal/external/ci_window.go`、`internal/external/ci_fetch.go`、`internal/external/ci_fold.go`、`internal/external/ci_carried.go`、`internal/external/register.go`、`internal/external/snapshot.go`、`internal/external/scheduler.go` |
| 从现有的库升级：评论去重表的迁移，`external_ci_carried` 和跟踪表的迁移，带过来的一轮按提交列出、`listing` 的三种取值和列举失败的记录、迁移记进跟踪表的 run 已经读不到时移出，`announced` 的更新，启动时为没有 `ci.baseline` 的项目定基线 | 已实现 | `internal/external/ci_history.go`、`internal/external/ci_carried.go`、`internal/external/ci_fold.go`、`internal/external/register.go`、`internal/external/snapshot.go`、`internal/external/scheduler.go`、`internal/external/migrations/sqlite/0004_external_issue_comments.sql`、`internal/external/migrations/sqlite/0005_external_ci_history.sql`、`internal/external/migrations/sqlite/0006_external_ci_upgrade_seed.sql` |
| `IssueComments`、`CommentedIssues` | 已实现 | `internal/external/comments_query.go` |
| 查提交和合并段 | 已实现 | `internal/external/resolve.go`、`internal/external/commits.go`、`internal/external/fetch.go` |
| 改动规模 | 已实现 | `internal/external/size.go`、`internal/external/size_rules.go`、`internal/external/git/size.go` |
| 改动身份 | 已实现 | `internal/external/identity.go`、`internal/external/git/identity.go` |
| issue 的类型和提出时间 | 已实现 | `internal/external/issues.go`、`internal/external/part.go`、`internal/external/migrations/sqlite/0003_issue_metadata.sql` |
| 写入的提交（`Blame`） | 已实现 | `internal/external/blame.go`、`internal/external/git/blame.go` |
| 外部变化 | 已实现 | `internal/external/changes.go` |
| 读不到的记录 | 已实现 | `internal/external/outages.go`、`internal/external/round.go` |
| 共享 GitHub 客户端边界与分支保护分类 | 已实现 | `internal/external/github`；`external` 与 `train` 共用同一实现，写操作仅由 `train` 在启用时使用（缺省启用，显式 `train.enabled: false` 关闭） |

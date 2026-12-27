# reconcile 模块

`reconcile` 找出对不上的地方：外部系统与账、工作的进展与[规则文件](../../glossary.md)、会话填写的[自报内容](../../glossary.md)与账和 git、开着的[等待记录](../../glossary.md)与账、[Bug 修复单元](../../glossary.md)登记的[引入于](../../glossary.md)与[代码追溯](../../glossary.md)、单元的计划和送审规模与规则文件的上限、项目并行度和依赖结构值得复查的情况，以及服务自己的故障，例如读不到外部系统、通知处理器搁置了变化。它在 [notify](design-notify.md) 之上、[stats](design-stats.md) 和 [dashboard](design-dashboard.md) 之下，保存[异常](../../glossary.md)的清单，把新出现的交给 `notify` 通知，并提供查看和说明原因两个工具。它不改正任何东西，也不知道流程应当怎样走。心智模型是：每次核对都从头算出当前有哪些对不上，再与清单比较，决定哪些要提出、哪些已经消失。

首次阅读依次看核心概念、状态一览和走查。规则文件的格式、内置的核对、时限的计算、自报内容、等待记录、规模上限和复查提示的核对用于查阅。

## 核心概念

核对分成两步。第一步是判定：读取账、外部情况和规则文件，列出此刻全部对不上的情况。它只看当前的内容，不看以前提出过什么。第二步是应用：把列出的情况与保存的清单逐条比较，得出新出现的、仍然存在的和已经消失的。每种情况都有固定的标识，例如“issue not recorded”加上 issue 号，两次核对靠它认出是同一条。

对不上不等于异常。开 issue 和登记是先后两步，中间短暂对不上是正常的，要持续满宽限时间才提出。看不见也不等于对上了：读不到某个[来源](design-external.md#核心概念)时，依赖它的判定没有答案，清单里相关的内容保持原样。

会话说明过原因的不再提出，除非出现了说明时还没有的情况。每条异常因此记着一份依据，例如条目最近的事件和分支的末端提交，依据变了才算新的情况。

## 职责

- 按配置的间隔核对全部项目，列出外部系统与账不一致的地方（REQ-reconcile-002）。
- 读取规则文件，检查它的格式，改动之后自动采用新内容；照着它核对时限、次序、条件和 issue 的状态。
- 核对自报内容有没有漏写，与另一个会话填的、账上的和 git 里的是否一致；计算近一段时间里的漏写、不一致和更正各有多少。
- 核对开着的等待记录：等的冲突条目是否已经结束，等负载时本机是否还有进行中的工作，开着是否超过规则文件的时限。
- 核对 Bug 修复单元的引入于：是否登记，送审时是否还是未查明，是否与代码追溯一致；告诉 `stats` 冲突的异常是否说明过原因（REQ-reconcile-057 至 REQ-reconcile-062、REQ-stats-020）。
- 核对单元的规模：最近一次派发或计划变更时计划的工作项数、计划预计的代码行数，以及最近一次送审的代码行数，是否超过规则文件的上限（REQ-reconcile-063 至 REQ-reconcile-069）。只提示，不拒绝登记，再拆还是保留由 owner 决定。
- 按规则文件 `advisories` 给出复查提示：四种项目级提示（并行度不足，`parallelism-imbalance`；多个单元等同一个没有在途工作的前置条目，`shared-idle-prerequisite`；多个单元只等任务收尾，`task-closeout-gate`；未结束单元的开工依赖链超限，`long-dependency-chain`）和一种单元级提示（未结束单元送审规模相对计划规模出现较大偏差，`size-drift`）。前四种只提示 owner 复查依赖、拆分和派发，`size-drift` 只提示单元当前 owner 复查规模，都不自动修改（REQ-reconcile-075 至 REQ-reconcile-077、REQ-reconcile-084、REQ-reconcile-085）。
- 核对单元开工依赖缺口：已派发或已退回、尚未开工的单元自身没有未满足开工依赖，或者已登记 `Started` 但当前生命周期内还没有工作项开工，且所有活动工作项都未开工并被未满足的开工依赖挡住时，提出 `unit-start-dependency-gap`（REQ-reconcile-072）；计算单元这一步的时限时，按当前单元生命周期的历史时间线扣除工作项有效开工阻塞的时段（REQ-reconcile-073）。
- 规则文件显式配置可选的 `same-change` 时，按它核对上车合并段与锚点事件的改动身份，不同时提出 `approval-content-changed`（REQ-reconcile-070、REQ-reconcile-071）。随仓库规则不在 `boarded` 上配置这项核对，默认流程不因合并段树内容变化要求重新评审。
- 任务登记完成时，立即核对这个任务和它的单元。
- 把读不到外部系统和规则文件无效作为异常提出，期间暂停依赖它们的核对。
- 把通知处理器[搁置](../../glossary.md)的变化按项目作为异常提出，搁置的变化清空之后异常自动消失（REQ-reconcile-078 至 REQ-reconcile-080）。
- 保管异常从发现到消失的全过程，新出现的只通知一次；给回放提供异常的历史和服务没有运行的时段（REQ-replay-014、REQ-replay-016）。
- 回答一组异常编号里哪些已经不再开着（`notify.AnomalyStates` 的 `Closed`），供 `notify` 在读取通知时写出 `closed_anomalies`。
- 提供 `reconcile.list` 和 `reconcile.dismiss`，说明的原因作为决策记入账。

### 非职责

- 改正账或外部系统，由会话决定和完成（REQ-reconcile-001）。`reconcile` 没有修改条目、事件和 issue 的代码。
- 规则文件的内容，包括各步的时限，由 [skill](design-skill.md) 提供。
- 当前状态、依赖是否满足、哪一步被挡住和平时用时的推导，由 [ledger](design-ledger.md) 负责。
- 读取 GitHub 和 git，判断一个来源是否读不到，由 [external](design-external.md) 负责。
- 把异常送到会话，由 `notify` 负责。
- 判断一句缘由或用户的决定是否属实。服务没有可以比对的东西，只由 Dashboard 和查询标明是哪个会话写的。
- 改正自报内容，由填写的会话用 [`ledger.correct`](design-ledger.md#ledgercorrect) 完成。

## 术语表

| 术语 | English | 适用范围 | 定义 |
|---|---|---|---|
| 依据 | basis | 本模块 | 判定一条异常时的关键事实，说明原因之后用来判断情况是否变了。 |
| 锚点事件 | anchor event | 本模块 | 规则文件显式用 `same-change` 指定的 previous 事件；在被核对的 `boarded` 事件之前、当前生命周期内最近的未删除同类事件。随仓库规则不配置 `same-change`。 |
| 冻结 | freeze | 本模块 | 一种核对暂时没有答案时的处理：不新增、不消失；来源恢复或服务恢复时宽限时间重新起算，其他原因的冻结不影响宽限。 |

## 外部接口契约

### `reconcile.list`

`GET /api/v1/reconcile/list`，查看当前的异常（REQ-reconcile-034）。

| 参数 | 必填 | 含义 |
|---|---|---|
| `item` | 否 | 条目，写法见[条目的写法](design-ledger.md#条目的写法)。写了就只返回属于这个条目的异常，不含它下面的条目 |
| `project` | 否 | 项目全名。不写时指会话的默认项目 |

返回 `{anomalies: [{id, since, kind, item, text, recipients}]}`，按 `since` 从早到晚。`kind` 是[异常的种类](#异常的种类)，`item` 没有时为空，`recipients` 是会话名。结果截至最近一次核对，改正之后要等下一次核对才消失。

`text` 写明对不上的是什么，只有事实，也不含会话名，因为会话会改名。说明里的条目有 issue 时写种类和带项目的 issue，标题放在括号里，不写条目编号，写成 `Unit example/app#44 (Export to CSV)`，标题为空时省去括号；没有 issue 的写种类和编号。事件和等待记录写种类和编号，事件写成 `submitted event 118`、`returned event 320`，等待记录写成 `Wait 8`。例如：

```text
31  16:20  issue example/app#51 (Export loses time zone) is open and has no recorded item
35  16:45  Unit example/app#44 (Validate new config item): 9 minutes passed since Dispatched without reaching start; limit 5 minutes
```

### `reconcile.dismiss`

`POST /api/v1/reconcile/dismiss`，说明不处理的原因（REQ-reconcile-035）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `ids` | 是 | 异常的编号，可以属于不同的项目 |
| `reason` | 是 | 为什么不处理，不能为空。行内字段，不超过 400 字，不含换行，写法见 [ledger](design-ledger.md#账上文字的格式)；不合格的返回 `invalid-argument`，整批不生效（REQ-reconcile-035） |

返回 `{dismissed, gone}`，都是编号的列表。`gone` 是调用之前已经自动消失的，不需要说明。有一个编号不存在，或者有一条[不能说明](#异常的种类)，整批都不生效。

已经说明过的编号再次说明，仍列在 `dismissed` 里，不改变原来的原因，也不多出决策，所以超时之后可以重试。

### 进程内接口

```go
type Anomaly struct {
    ID         AnomalyID
    Project    external.ProjectID
    Kind       Kind
    Item       *ledger.ItemID
    Text       string
    Since      time.Time
    Recipients []session.SessionID
}

// Current 返回当前的异常，按 Since 从早到晚。item 为空时返回 projects 的全部异常。
func (s *Service) Current(tx *gorm.DB, projects []external.ProjectID, item *ledger.ItemID) ([]Anomaly, error)

type Quality struct {
    Required   int // 应当写的有几处
    Missing    int // 现在仍没有写的
    Mismatched int // 现在仍不一致的
    Corrected  int // 更正过几次
}

// ContentQuality 返回 since 之后登记的事件的自报内容质量，算法见“自报内容”。
func (s *Service) ContentQuality(tx *gorm.DB, project external.ProjectID, since time.Time) (Quality, error)

type AnomalyRecord struct {
    ID                               AnomalyID
    Kind                             Kind
    Item                             *ledger.ItemID
    Text                             string
    Recipients                       []session.SessionID // 提出时的接收者
    RaisedAt, DismissedAt, ClearedAt time.Time          // 没有发生的为空
    DismissReason                    string
    DismissDecision                  ledger.DecisionID   // 说明原因时记入账的决策，没有说明的为零
}

// History 返回在 [from, to) 里成为异常、或者那时仍是异常的全部异常，按 RaisedAt 排列，供回放使用。
func (s *Service) History(tx *gorm.DB, project external.ProjectID, from, to time.Time) ([]AnomalyRecord, error)

// Gaps 返回与 [from, to) 有重叠的服务没有运行的时段，按开始的时刻排列。
func (s *Service) Gaps(tx *gorm.DB, from, to time.Time) ([]ledger.Span, error)

type OriginConflict struct {
    Anomaly        AnomalyID
    DismissedAt    time.Time // 没有说明原因时为空
    Reason         string
    DismissedBasis string    // 说明时的依据，没有说明时为空
}

// OriginConflicts 返回这些单元现在没有消失的 origin-conflict，按单元索引，没有的不在结果里。
func (s *Service) OriginConflicts(tx *gorm.DB, items []ledger.ItemID) (map[ledger.ItemID]OriginConflict, error)

// OriginBasis 返回 origin-conflict 的依据：引入于最近一次登记的时刻，传入的追溯所属落地的事件编号，以及这份追溯得出结果的时刻。对账传入当前的那份追溯。
func OriginBasis(o ledger.DefectOrigin, t ledger.OriginTrace) string

// ContentQualityFingerprint 返回 projects 在 since 窗口下自报内容质量的指纹，不计算检查结果。
func (s *Service) ContentQualityFingerprint(tx *gorm.DB, projects []external.ProjectID, since time.Time) (string, error)

// Closed 返回 ids 中已经不再开着的异常编号，按编号排列。它实现 notify.AnomalyStates。
func (s *Service) Closed(tx *gorm.DB, ids []int64) ([]int64, error)
```

`Closed` 是本模块对 [notify](design-notify.md) 声明的 `AnomalyStates` 接口的实现，`notify` 读取通知时用它算出 `closed_anomalies`；`notify` 不导入本模块。`host` 先构造 `notify`、后构造本模块，`notify` 构造时还拿不到本模块的实例，所以实现是晚绑定的：[host](design-host.md) 在 speed 的 Init 阶段，两个模块的实例都已构造、都还没有启动时，调用 `notify` 的 `SetAnomalyStates`，把本模块的 `Service` 交给它。没有设置时 `notify` 不调用 `Closed`，通知对象省略 `closed_anomalies`。不再开着的是 `cleared_at` 或 `dismissed_at` 有值的行，包括自动消失的和说明过原因的。`ids` 里不存在的编号不在结果里。它加入调用方的事务，即 `notify.events` 的写事务，自己不写库，读的是调用时的清单，所以同一条通知再读一次，结果可能多出后来关闭的异常。

`OriginConflicts` 只含已经提出的，供 [stats](design-stats.md#缺陷来源) 写明冲突是否说明过原因。统计列出的是当前那次落地的追溯时，用 `OriginBasis` 由现在的引入于和这份追溯算出依据，与 `DismissedBasis` 相同才算已说明；不同的，是说明之后引入于或追溯又变了而下一次核对还没有轮到，按没有说明处理。统计的结论是冲突而这里没有这条异常的，可能是冲突出现之后还没有核对过，也可能是 `github` 读不到、这种核对正在冻结，都按没有说明处理。统计列出的是较早一次落地的追溯时，对账不核对它，统计一律写没有说明，不计算依据。`History` 只含成为过异常的行；宽限时间之内就对上、已经删除的不在里面，因为它们没有对外显示过。说明原因的决策在账上，回放另从 `ledger.Decisions` 读取，按 `DismissDecision` 与这里的异常对应，几条异常一起说明原因的共用一条决策。`AnomalyRecord.Recipients` 取自 `raised_to`，是提出时的接收者。`Gaps` 取自 `reconcile_gaps`，最近一次核对之后还在进行的停机不在其中。

`ContentQualityFingerprint` 汇总影响 `ContentQuality` 结果的全部输入：账的最大变化序号、当前规则快照、内容基线、全部项目中窗口内最早的非删除候选事件、各项目的更正次数和非删除事件中状态为就绪的改动规模。输入不变时 `ContentQuality` 返回相同的 `Quality`。窗口内没有候选事件时跳过改动规模指纹；有候选事件时只取编号大于内容基线的就绪规模行，一次查询返回各项目的指纹。改动规模的终态写入（`no-commits`、`unavailable`）不推进账的变化序号，也不进规模指纹，而 `ContentQuality` 的结果不依赖这两种状态：没写提交的送审按 0 行计，不看改动规模；其余送审和落地的改动规模是 `pending` 还是 `unavailable`，都不核对。读取账序号、内容基线、窗口边界、更正次数或改动规模失败时返回错误。

服务另外提供 `ContentQualityRulesVersion() string`，返回指纹里的规则快照部分。同一只读事务内的数据库快照不变，dashboard 在计算结束后用它重检内存里的规则快照，无须重复读取指纹的账本输入。

`Anomaly.Recipients` 在读取时按条目现在的 owner 和 assignee 以及异常记录的 `tell` 解析得出，换人之后查到的是新的会话；它只用于 `Current` 和 `reconcile.list`，与 `AnomalyRecord` 的提出时接收者不同，不冻结首次解析的结果。等待记录的异常另外加上等待记录的登记人，`answer` 超时的再加上被问的会话，这两个取自等待记录，重复的只算一次。

### 规则文件的格式

规则文件是一份 YAML，全部项目共用（REQ-reconcile-018），位置由配置项 `reconcile.rules` 给出（REQ-operations-013）。`status-labels`、`within`、`previous` 和 `issue-state` 四个顶层键都必须有，列表可以为空；`content` 可以没有，没有就不核对自报内容；`waits` 可以没有，没有就不核对等待记录开得多久；`limits` 可以没有，没有就不核对单元的规模，只写了其中几种的只核对写了的（REQ-reconcile-069）；`advisories` 可以没有，没有或写成空列表时不核对五种复查提示，只写了其中几种的只核对写了的（REQ-workflow-062）。下面的例子包含每一种写法，不是完整的规则，完整的内容见 [skill](design-skill.md#rulesyaml)。

```yaml
# issue 上表示状态的标签
status-labels: [in-progress, needs-info, needs-acceptance]

# 写法一：一件事之后，多久之内应当有另一件事
within:
  - after: returned
    expect: [started]
    limit: 30m
    tell: [assignee]

  - after: returned            # 时限加倍，发给另一方
    expect: [started]
    limit: 1h
    tell: [owner]

  - after: boarded
    expect: [landed, unboarded]
    limit: 3x                  # 平时用时的 3 倍
    at-least: 1h               # 保底时长
    tell: [assignee]

  - after: dependency-waiting
    kind: unit                 # 上车只用于单元
    expect: [dependencies-met, board-dependencies-met]
    limit: 24h
    tell: [owner, assignee]

  - after: target-ci-started
    expect: [target-ci-finished]
    limit: 3x
    at-least: 30m
    tell: [owner]

# 写法二：一件事发生时，前一件事应当是什么，什么条件应当成立
previous:
  - event: started
    kind: unit
    previous: [dispatched, returned, unboarded, submitted, approved]
    require: dependencies-met
    tell: [owner, assignee]

  - event: approved
    previous: [submitted]
    same-commit: true          # 与前一件事是同一个提交
    tell: [owner, assignee]

  - event: boarded
    previous: [approved, unboarded]
    require: board-dependencies-met
    tell: [owner, assignee]

  - event: completed
    kind: task
    require: children-ended
    tell: [owner, assignee]

# 写法三：最近发生的是某件事时，issue 应当是什么状态，由谁改
issue-state:
  - event: approved
    state: [none]              # 没有状态标签
    by: owner

  - event: unit-dispatched
    kind: task
    state: [in-progress, needs-acceptance]
    by: owner

# 写法四：一件事必须有哪些自报内容
content:
  - event: created
    kind: unit
    require: [reason]
    tell: [owner]

  - event: submitted
    require: [reason, base]
    tell: [assignee]

  - event: returned
    require: [returned-items]
    tell: [owner]

# 写法五：一种等待记录最长开多久
waits:
  - wait: answer
    limit: 2h

  - wait: external
    limit: 168h                # 7 天

# 写法六：单元规模的上限
limits:
  - limit: plan-work-items     # 计划的工作项数
    max: 7

  - limit: submitted-code-lines  # 送审的代码行数
    max: 3000

# 写法七：四种项目级复查提示和一种单元级复查提示的阈值和持续时长
advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}
  - {check: task-closeout, min-waiters: 2, min-age: 1h}
  - {check: dependency-chain, max-units: 3}
  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}
```

前四项分别是项目级提示，接收者见下表；`size-drift` 是单元级提示，只发给单元的当前 owner，按比例和三个最低值判断送审规模是否明显超过计划。

各字段的含义和限制：

| 写法 | 字段 | 必填 | 含义 |
|---|---|---|---|
| `within`、`previous`、`issue-state`、`content` | `kind` | 否 | `task`、`unit` 或 `work-item`。不写时用于这件事适用的全部种类 |
| `within` | `after` | 是 | 开始计时的事。不能是使条目结束的事，也不能是 `replanned` |
| `within` | `expect` | 是 | 应当接着发生的事，有一件发生就算 |
| `within` | `limit` | 是 | 时限。时长用 Go 的写法，一天写 `24h`；平时用时的倍数写 `3x` |
| `within` | `at-least` | `limit` 是倍数时必填，否则不能写 | 保底时长 |
| `within`、`previous`、`content` | `tell` | 是 | 接收者，`owner`、`assignee` 或两者 |
| `previous` | `event` | 是 | 受核对的事。不能是 `created` 和 `replanned` |
| `previous` | `previous` | 与 `require` 至少有一个 | 允许的前一件事 |
| `previous` | `same-commit` | 否 | 为真时，要求与前一件事的提交相同，两件都没有写提交也算相同。写了它就必须有 `previous` |
| `previous` | `same-change` | 否 | 值为一个规范事件名，作为锚点事件；该事件必须出现在同一规则的 `previous` 列表中。同一规则不能同时写 `same-commit` 和 `same-change`，`same-change` 只能出现一次且值非空；未知事件名、空值、未在 `previous` 中列出、与 `same-commit` 并存都使规则文件无效（`rules-invalid`），不静默忽略。规则键本身不写死 `boarded` 或 `approved`，服务按配置的锚点事件执行；随仓库规则不在 `boarded` 规则上启用 `same-change`，显式配置的自定义规则仍可按这个键执行 |
| `previous` | `require` | 与 `previous` 至少有一个 | 登记这件事时应当成立的条件 |
| `issue-state` | `event` | 是 | 条目最近的一件事，或 `unit-dispatched` |
| `issue-state` | `state` | 是 | 允许的状态标签，取自 `status-labels`；`none` 表示没有状态标签 |
| `issue-state` | `by` | 是 | 负责改的一方，`owner` 或 `assignee`，也是接收者 |
| `content` | `event` | 是 | 受核对的事，可以是任何一种，包括 `created` 和 `replanned` |
| `content` | `require` | 是 | 必须有的内容，至少一项，取 `reason`、`causes`、`base` 或会话能上报的[固定名字](design-ledger.md#ledgerrecord)。`base` 只能用于 `submitted` 和 `landed`，固定名字只能用于它适用的事件 |
| `waits` | `wait` | 是 | 等待记录的种类：`answer`、`load`、`conflict` 或 `external` |
| `waits` | `limit` | 是 | 最长开多久，只能写时长，因为等待记录没有平时用时。接收者固定，见[等待记录](#等待记录)，所以没有 `tell` |
| `waits` | `idle-load` | 与 `idle-memory` 同写，只能写在 `load` 一行 | 本机空闲时 1 分钟负载与核数之比的上限，大于 0 的有限数，整数和小数都可以；1 分钟负载小于它乘核数算满足这一项，例如 0.5 表示负载低于核数的一半 |
| `waits` | `idle-memory` | 与 `idle-load` 同写，只能写在 `load` 一行 | 本机空闲时可用内存占总内存比例的下限，大于 0、不大于 1 的有限数，整数和小数都可以；可用内存比例大于等于它算满足这一项 |
| `limits` | `limit` | 是 | 上限的名字：`plan-work-items` 是计划的工作项数，`plan-code-lines` 是计划预计的代码行数，`submitted-code-lines` 是送审的代码行数，含义见[规模上限](#规模上限) |
| `limits` | `max` | 是 | 允许的最大值，正整数；等于它不算超过。接收者固定为单元的 owner，所以没有 `tell` |
| `advisories` | `check` | 是 | 复查检查的名字：`parallelism`、`shared-prerequisite`、`task-closeout`、`dependency-chain` 或 `size-drift`；每种最多一条，重复使规则文件无效。前三种的接收者固定为本项目所有条目的 owner，`dependency-chain` 只发给超限链上单元的当前 owner，`size-drift` 只发给单元的当前 owner，所以都没有 `tell` |
| `advisories` | `min-ready` | `parallelism` 必填 | 等待开工且具备开工条件的单元最少几个，正整数；默认规则为 4 |
| `advisories` | `max-active` | `parallelism` 必填 | 同时在途的单元最多几个，非负整数；默认规则为 1 |
| `advisories` | `min-waiters` | `shared-prerequisite`、`task-closeout` 必填 | 被同一前置条目挡住、或只等同一任务收尾的未结束单元最少几个，正整数；默认规则分别为 3 和 2 |
| `advisories` | `min-age` | `parallelism`、`shared-prerequisite`、`task-closeout` 必填 | 条件要持续多久才成立，正 Go 时长；`parallelism` 默认 1h，`shared-prerequisite` 默认 30m，`task-closeout` 默认 1h |
| `advisories` | `max-units` | `dependency-chain` 必填 | 允许的最长开工依赖链的单元数，正整数；链长严格大于它才提示，默认规则为 3 |
| `advisories` | `ratio` | `size-drift` 必填 | 送审规模相对计划规模放大的倍率，必须是大于 1 的有限数；实际值严格大于 `ratio * plan` 才提示；默认规则为 2 |
| `advisories` | `min-code-lines` | `size-drift` 必填 | 代码行维度触发提示的最低实际行数，正整数；实际值大于等于它且严格大于 `ratio * plan` 才提示；默认规则为 500 |
| `advisories` | `min-review-lines` | `size-drift` 必填 | 评审行维度触发提示的最低实际行数，正整数；实际值大于等于它且严格大于 `ratio * plan` 才提示；默认规则为 1000 |
| `advisories` | `min-files` | `size-drift` 必填 | 文件数维度触发提示的最低实际文件数，正整数；实际值大于等于它且严格大于 `ratio * plan` 才提示；默认规则为 10 |

事件的名字和适用的条目种类见 [ledger](design-ledger.md#ledgerrecord)。除事件之外，还能引用下面这些推导出来的名字，表中是完整的取值：

| 名字 | 含义 | 能写在哪里 |
|---|---|---|
| `dependency-waiting` | 当前这一步开始被依赖挡住 | `after` |
| `dependencies-met` | 限制开工的依赖全部满足 | 与 `dependency-waiting` 搭配的 `expect`；`started` 的 `require` |
| `board-dependencies-met` | 限制上车的依赖全部满足 | 与 `dependency-waiting` 搭配的 `expect`；`boarded` 的 `require` |
| `children-ended` | 任务的单元全部结束。用在 `after` 时任务至少要有一个单元；用在 `require` 时没有单元也算成立 | 任务的 `after`；任务 `completed` 的 `require` |
| `unit-dispatched` | 任务最近一次建立或重新开始之后，有单元派发过 | 任务的 `issue-state` |
| `target-ci-started`、`target-ci-finished` | 目标分支最新一轮 CI 开始、结束 | `after`、与它搭配的 `expect` |
| `target-ci-failed`、`target-ci-recovered` | 目标分支的 CI 失败、恢复 | `after`、与它搭配的 `expect` |

`target-ci-*` 不属于任何条目，`tell` 只能写 `owner`，指本项目所有条目的 owner，规则里也不能写 `kind`。

`same-change` 是可选键。只有规则文件写了它，服务才核对合并段与锚点的改动身份；没有写时不执行这项核对。随仓库规则不配置它，默认流程不执行这项核对，批准后的合并段可以基于最新 `next_base` 变基或解决机械性冲突而不提出内容不同的异常。服务不认识流程，不内置 `boarded` 应该沿用哪件事的批准，只按规则配置的锚点事件执行（REQ-reconcile-070、REQ-reconcile-071）。

以下情况使整份文件无效，其中任何一条规则都不采用：

- 不是合法的 YAML，缺少顶层键，或者有不认识的键、名字和取值。
- `expect` 里的事不用于这条规则的条目种类。例如 `after: started` 不写 `kind` 而 `expect` 是 `submitted`，因为开工也用于工作项。
- 时限没有平时用时可比而写成倍数。有平时用时的是事件和 `target-ci-started`。
- `previous` 的 `same-change` 写了未知事件名、空值，或者写的事件不在本规则的 `previous` 中；`same-change` 在同一规则里出现多次，或者与 `same-commit` 并存。
- 两条规则重复：`within` 的 `after`、`kind`、`expect` 和 `tell` 都相同，或者 `previous`、`issue-state` 里有两条用于同一种条目的同一件事；`previous` 里同一种条目的同一件事如果 `same-change` 锚点不同，同样算冲突的重复规则。`content` 的重复以 `event` 和 `kind` 为单位，`kind` 不同（包括一条不写）不算重复。`waits` 里有两条的 `wait` 相同，`limits` 里有两条的 `limit` 相同，`advisories` 里有两条的 `check` 相同，也算重复。
- `advisories` 的检查名不认识，缺少必填字段，出现不认识的字段，`min-ready`、`min-waiters`、`max-units`、`min-code-lines`、`min-review-lines`、`min-files` 不是正整数，`max-active` 不是非负整数，`ratio` 不是大于 1 的有限数，`min-age` 不是正时长，或者 `advisories` 不是列表、含有标量项或 `null` 项。
- `waits` 的 `idle-load` 和 `idle-memory` 只写一个，写在 `load` 以外的行上，`idle-load` 不大于 0 或者不是有限数，`idle-memory` 不大于 0、大于 1 或者不是有限数，或者写成了非数。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [notify](design-notify.md) | `Publish`，在同一个事务里把新异常保存为通知；`Shelved`，读取通知处理器搁置的变化；实现它声明的 `AnomalyStates`，方法 `Closed(tx, ids)` | 名单为空时不产生通知；提交之后不调用 notify 的任何方法，提交之后的信号由 notify 从变更日志得知提交之后发出；`host` 在 Init 阶段经 `notify` 的 `SetAnomalyStates` 把本模块交给 `notify`，`notify` 经 `AnomalyStates` 调用本模块，不导入本模块 |
| [ledger](design-ledger.md) | 条目、事件和它们的自报内容、统计信息（含计划规模）、改动规模、改动身份、依赖、暂停的时段、平时用时、登记过的分支和提交，agent 归属，等待记录（开着的用于等待记录的核对，连同已结束的用于计时扣除），本机有没有进行中的工作，引入于、代码追溯的结果和缺陷来源的起点，账的变化，登记决策 | 不从事件重新推导当前状态和依赖是否满足 |
| [session](design-session.md) | 识别调用者，把会话编号换成名字 | 两个工具都先调用 `Require` |
| [external](design-external.md) | 外部情况、读不到的时段、提交之间的关系、立即观察 | 查询提交和立即观察不在事务里调用 |
| `internal/clock` | 当前时间、核对的间隔和立即核对之前的等待 | 测试时替换 |
| `internal/mdtext` | 校验 `reconcile.dismiss` 的 `reason` | 只在工具入口校验，服务生成的决策文字不经它 |
| 规则文件 | 流程的预期 | 只读取，服务的代码不依赖 skill |
| speed（[REF-speed](../../references.md)） | 声明两个工具，访问数据库，读取配置 | — |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。核对间隔、宽限时间和规则文件位置的配置项见 [host](design-host.md)。

## UML 图

下图是一条异常的状态。提出之后不论过了多久，只有情况消失和说明原因能让它离开清单（REQ-reconcile-040）。已消失的行不再使用，同样的情况再出现时建立新的一行，用新的编号。

```mermaid
stateDiagram-v2
    state "观察中" as watching
    state "当前" as current
    state "已说明" as dismissed
    state "已消失" as cleared
    [*] --> watching: 第一次看到，有宽限时间
    [*] --> current: 第一次看到，没有宽限时间
    watching --> [*]: 宽限时间之内对上了
    watching --> current: 持续满宽限时间，通知一次
    current --> cleared: 对上了
    current --> dismissed: 说明原因
    dismissed --> cleared: 依据变了，另建一行
```

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `anomalies` | 一条异常，或者一处还在宽限时间之内的不一致 | `id`、`project_id`、`kind`、`key`、`item_id`、`since`、`text`、`tell`、`basis`、`raised_at`、`notified_at`、`dismissed_at`、`dismissed_basis`、`dismiss_reason`、`dismiss_decision`、`raised_to`、`cleared_at` |
| `reconcile_gaps` | 一段服务没有运行的时间 | `from`、`to` |
| `reconcile_positions` | 一个处理位置或时刻 | 定时核对处理到的账的变化；最近一次记下服务在运行的时刻；自报内容从哪一件事开始核对；规模上限从哪一件事开始核对 |

- `key` 由种类和对象拼成，在没有消失的行里唯一。各种异常的对象见[异常的种类](#异常的种类)。
- `since` 是第一次看到的时刻，`raised_at` 是成为异常的时刻，`notified_at` 是通知发出的时刻。`raised_to` 只在产生通知时写入当时解析出的接收者，与通知的名单相同；成为异常时名单为空、以后才通知的，写通知时的名单，历史记录不重写。下一次核对时仍未通知的异常按新解析通知并写入 `raised_to`，已经通知的异常不重复通知，历史异常的 `raised_to` 不补写也没有通知。回放按它把这条异常的提出、说明原因和消失归到会话上。
- `tell` 写明接收者是条目的 owner、assignee、两者，还是本项目所有条目的 owner；条目作用域的 `assignee` 在条目没有 assignee 时由 owner 接手，见[接收者](#接收者)。`content-incorrect` 另外含登记这件事的会话，取自事件的登记人；等待记录的三种发给条目的 owner、assignee 和等待记录的登记人，`answer` 的 `wait-overdue` 另外发给被问的会话；不属于任何条目的 `answer` 只发给登记人和被问的会话。具体的会话在通知和查询时得出。
- `basis` 随每次核对更新。说明原因时把它复制到 `dismissed_basis`，原因写进 `dismiss_reason`，与账上那条决策的理由相同，所以说明只覆盖清单上已经写出的情况，不覆盖还没核对到的变化。
- 已消失的行长期保留，`reconcile.dismiss` 靠它区分 `gone` 和不存在的编号。宽限时间之内就对上的行直接删除，它的编号没有对外显示过，按不存在处理。

### 状态一览

| 状态 | 一句话含义 | 当前动作 | 直觉画面 |
|---|---|---|---|
| 观察中 | `raised_at` 为空，对不上，但可能只是两步之间的间隔 | `reconcile` 等宽限时间过去，不对外显示 | 先看一会儿再说 |
| 当前 | `raised_at` 有值，后两个时刻为空 | 会话查清情况，`reconcile` 更新说明文字 | 挂在清单上，等人处理 |
| 已说明 | `dismissed_at` 有值，`cleared_at` 为空 | `reconcile` 每次比较依据，没有变就不提出 | 贴了条子：知道了，不用管 |
| 已消失 | `cleared_at` 有值 | 没有动作 | 从清单上划掉 |

## 核心算法与流程

### 走查

单元 12 的 issue 是 #41，owner 是 architect-a，assignee 是 engineer-1。宽限时间是 20 分钟，每分钟核对一次。

| 时刻 | 发生了什么 | `anomalies` 的变化 | 通知 |
|---|---|---|---|
| 15:00 | 单元 12 落地，issue 开着，工作分支还在 | — | — |
| 15:01 | 核对 | 新增 31 号 `issue-left-open` 和 32 号 `ref-left-behind`，都在观察中 | — |
| 15:05 | engineer-1 删除分支，忘了关 issue | — | — |
| 15:06 | 核对 | 32 号删除 | — |
| 15:21 | 核对，#41 已经开着满 20 分钟 | 31 号成为当前的异常 | 发给 engineer-1 |
| 15:32 | GitHub 连续读取失败，从 15:30 起算读不到 | 新增 33 号 `external-unreadable`；31 号冻结 | 33 号发给 architect-a |
| 15:40 | engineer-1 关闭 #41 | 服务还看不到，31 号不变 | — |
| 16:00 | GitHub 恢复可读，核对 | 33 号消失；#41 已关，31 号消失 | — |
| 16:30 | 用户重开 #41 | — | — |
| 16:31 | 核对 | 新增 34 号 `issue-reopened`，观察中，依据含重开的时刻 16:30 | — |
| 16:51 | 核对 | 34 号成为当前的异常 | 发给 architect-a |
| 17:00 | architect-a 说明：用户只是补充资料 | 34 号已说明；账上多一条决策 | — |
| 17:01 起 | 每次核对 #41 都开着，依据没有变 | 不变 | — |
| 18:00 | 用户关闭 #41 之后又重开 | — | — |
| 18:01 | 核对，重开的时刻变了 | 34 号消失，新增 35 号，观察中 | — |

### 一次核对

```mermaid
flowchart TB
    gap["记下服务没有运行的时段"] --> rules["规则文件有改动就重新读取"]
    rules --> prepare["只读事务：找出要向 git 查询的提交"]
    prepare --> ask["事务之外：查询提交之间的关系"]
    ask --> judge["只读事务：判定此刻全部对不上的情况"]
    judge --> apply["写事务：与清单比较，保存通知，前移处理位置"]
```

1. 先记一次服务在运行：上一次记下的时刻距现在超过 3 个核对间隔的，中间算服务没有运行，写入 `reconcile_gaps`，再把这个时刻改为现在。进程停止和电脑休眠都由此得出。另有一个定时器每个核对间隔也记一次，不经过核对的执行者，所以一次核对用了很久，不会被当成服务没有运行。这一步取得的时刻就是整次核对的“现在”，判定和应用都用它，不再读时钟。核对中途电脑休眠的，这段时间由下一次核对或者定时器记下，从下一次核对起参加计算。
2. 判定在一个只读事务里完成，账和外部情况是同一时刻的内容。需要执行 git 才能回答的，在此之前查好；没有查出答案的，这一项按冻结处理。
3. 应用在一个写事务里完成。判定之后才说明的异常不在这一次比较，留给下一次。

定时核对和立即核对用同一套判定，只是范围不同，由同一个执行者先后进行。立即核对只由任务登记 `completed` 引起，范围是这个任务和它的单元，包括全部内置的核对，不等宽限时间（REQ-reconcile-003）：

1. 等 5 秒，因为 GitHub 上刚改的内容不一定立即出现在列表里。
2. 调用一次 `external.Refresh`，最多等 1 分钟。等待和观察都在执行者之外，期间定时核对照常进行。
3. 交给执行者判定一次，对不上的全部立即提出，已在观察中的也一样。只核对 `ReadAt` 不早于第 1 步结束的来源，也就是第 1 步结束之后才开始读取、并且读成功的，其余留给定时核对，因为立即观察失败时，快照里可能还是那 5 秒之内读到的旧列表。

服务在这几步中途停止的，恢复之后不再继续，留给定时核对，按宽限时间提出。

### 异常的种类

下表是外部系统与账不一致、批准内容和复查提示的核对，第一列的编号只在本文使用。“分支”都按名字认，同一个名字在远端和几个克隆里算一个分支（REQ-operations-011）。

| | 种类 | 什么时候成立 | 接收者 |
|---|---|---|---|
| 1 | `issue-unrecorded` | issue 开着，账上没有对应的条目（REQ-reconcile-005） | 本项目所有条目的 owner |
| 2 | `issue-closed-early` | 条目没有结束，issue 已关（REQ-reconcile-006） | owner |
| 3 | `issue-left-open` | 条目已结束，issue 开着，而且不属于第 10 种（REQ-reconcile-007） | 落地或完成的单元是 assignee，任务和撤回的单元是 owner |
| 4 | `ref-unrecorded` | 有分支、worktree 或 PR，它的分支不是目标分支，没有登记在任何 `started` 或 `boarded` 里（REQ-reconcile-008），也不是有 agent 归属的 subagent 分支（REQ-reconcile-086） | 本项目所有条目的 owner |
| 5 | `ref-left-behind` | 单元已结束，它或它的工作项登记过的分支、按 agent 归属算作它的 subagent 分支（REQ-reconcile-086）还在；或者单元没有结束，离开合并列车的合并段的分支还在，或者当前状态是已送审、已批准、已上车或已下车时，旧的工作分支和已经结束的工作项的分支还在。分支还在指远端或克隆里有这个分支、有检出这个分支的 worktree，或者有用它的开着的 PR（REQ-reconcile-009、REQ-reconcile-042） | assignee |
| 6 | `commits-after-submit` | 单元的当前状态是已送审或已批准，工作分支上有送审或批准的提交之后的新提交（REQ-reconcile-010）；只看工作分支，合并段在 train 模块中机械重建、基于最新 `next_base` 变基或解决冲突不改变这一种（REQ-reconcile-071） | owner、assignee |
| 7 | `branch-missing` | 条目没有结束，最近一次写了分支的开工之后，它和所属单元都没有结束过，而这个分支在远端和全部克隆里都没有（REQ-reconcile-011） | assignee |
| 8 | `landed-commit-missing` | 单元的当前状态是已落地，登记的提交不在目标分支上（REQ-reconcile-012） | owner、assignee |
| 9 | `issue-state-mismatch` | 条目没有结束，issue 也开着，状态标签与规则文件不符（REQ-reconcile-013） | 规则的 `by` |
| 10 | `issue-reopened` | 条目已结束，issue 开着，而且最近一次重开晚于条目结束；落地和完成的单元、完成的任务改用更早的时刻比较，见下文（REQ-reconcile-014） | owner |
| 11 | `target-commit-unrecorded` | 项目登记之后进入目标分支的提交，不属于任何登记过的合并段，也不属于会话登记过的落地（REQ-reconcile-015） | 本项目所有条目的 owner |
| 12 | `approval-content-changed` | 规则文件显式配置 `same-change` 时，匹配该规则的 `boarded` 事件与锚点事件均为 `ready`，`Version`、`Rules`、`ObjectFormat` 相同，而 `Digest` 或 `Files` 任一不同（REQ-reconcile-070）；随仓库规则不配置 `same-change`，默认流程不提出；详见[批准内容](#批准内容) | 规则的 `tell`：owner、assignee |
| 13 | `parallelism-imbalance` | 项目里等待开工且具备开工条件的单元达到 `min-ready`、各自空闲达到 `min-age`，同时在途单元不超过 `max-active`（REQ-reconcile-075）；详见[复查提示](#复查提示) | 本项目所有条目的 owner |
| 14 | `shared-idle-prerequisite` | 至少 `min-waiters` 个未结束单元被同一个未结束、没有在途工作的前置条目挡住，前置条目和等待方的当前阻塞都持续达到 `min-age`（REQ-reconcile-076）；详见[复查提示](#复查提示) | 本项目所有条目的 owner |
| 15 | `task-closeout-gate` | 任务的直接下级单元全部已结束、至少一个已落地或完成满 `min-age`，至少 `min-waiters` 个未结束单元只等它 `completed` 才解除阻塞（REQ-reconcile-077）；详见[复查提示](#复查提示) | 本项目所有条目的 owner |
| 16 | `long-dependency-chain` | 项目里未结束的单元通过未满足的单元级限制开工依赖连成的链，最长链长度严格大于 `max-units`（REQ-reconcile-084）；详见[复查提示](#复查提示) | 超限链上单元的当前 owner |
| 17 | `size-drift` | 未结束单元当前生命周期的最近一件带计划数的计划锚点（`dispatched` 或 `replanned`）之后最近一次送审的 `ready` 改动规模，在计划有相应指标的维度上达到最低值且严格大于 `ratio * plan`（REQ-reconcile-085）；详见[复查提示](#复查提示) | 单元当前 owner |
| 18 | `unit-work-items-open` | 单元的当前状态是已送审、已批准、已上车、已落地、已完成或已撤回，并且它有直属工作项，工作项自身状态不是已完成也不是已撤回（REQ-reconcile-089） | owner、assignee |

容易判断错的地方：

- 第 4 种按分支名合并，一个分支和它的 worktree、PR 是一条。没有检出分支的 worktree 按路径单独算，PR 的分支不在本仓库里的按 PR 单独算。
- 第 5 种每个分支一条，单元结束前后用同一个标识。单元已结束的，核对它或它的工作项登记过的分支，登记在另一个没有结束的单元上的不算。单元没有结束的，核对两种：已经离开合并列车的合并段分支，以及当前状态是已送审、已批准、已上车或已下车时，旧的工作分支和已经结束的工作项的分支。离开指单元现在不是已上车，或者已上车而最近一次上车写的是另一个分支，单元返工期间也算。正在使用的不算：单元的当前工作分支，不论工作项是否也登记过同一个分支；已上车时最近一次上车写的分支；另一个没有结束的条目当前正在用的分支，也就是那个单元的当前工作分支（最近一次登记的工作分支），或者它已上车时最近一次登记的合并段分支，或者另一个没有结束的工作项自己当前的工作分支，历史上登记过、已经不再用的不算；目标分支。两个没有结束的单元都登记过同一分支、又都换走了的，两个都报。单元在实施或返工（已派发、进行中、已退回、已重新开始）时，不核对工作项和旧的工作分支，skill 规定工作项汇合之后、送审之前清理。
- 第 4、5 种里的 subagent 分支（REQ-reconcile-086）：Claude Code 给用 worktree 隔离的 subagent 建一个分支，名字是 `worktree-agent-` 接上 subagent 的编号，这个编号就是会话登记 agent 归属时写的 `ref`。`gather` 读出本项目种类是 `agent`、没有撤销的归属，名字恰好是前缀接某条归属的 `ref` 的分支，算作这条归属所在单元的分支；归属在工作项上的，算作工作项所属的单元。这样的分支和检出它的 worktree、用它的 PR 不报第 4 种。它算作的单元，加上登记过同名分支的单元，只要有一个没有结束，就不按单元已结束报第 5 种，不看 worktree 还在不在，也不看分支指向哪个提交：这个分支从派出 subagent 时的提交建起，多半是目标分支上的提交，subagent 往往随后在 worktree 里换到工作分支，所以按提交的可达关系或 worktree 的路径都对不准它属于哪个单元。这些单元全部结束之后，按单元已结束的规则在每个单元上各报一条第 5 种，依据和说明文字与登记过的分支相同；同一单元也登记过同名分支的只报一条。没有归属的照第 4 种报，补登归属之后消失。前缀是 Claude Code 的约定，与归属编号的写法一样写在服务里，不放进规则文件。
- 第 6 种不能只比较末端是否相同：没有推送时，远端的末端比送审的提交旧，这不是新提交。末端从送审的提交不可达，从目标分支的末端也不可达，才算有新提交，都用 `external.NotReachable` 判断。每一处的末端各判断一次。已批准的单元用批准的提交代替送审的提交，批准时没有写提交的仍用送审的；没有提交的单元不核对。这一种仍只看工作分支上的新提交，不因合并段在 train 模块中机械重建、基于最新 `next_base` 变基或解决冲突而改变或跳过；批准之后工作分支又有新提交的照常提出。
- 工作分支改写过历史、重新送审时又没有推送的，远端和别的克隆里还留着改写之前的末端，它也不是新提交。因此第 6 种另外要求，这一处的末端变为现在的提交的时刻（`Place.ChangedAt`）晚于单元最近一次送审的登记时刻。已批准的单元也与送审的时刻比较，否则送审与批准之间的新提交会漏掉。最近一次送审是补登的，登记的时刻不可靠，不加这个条件。改写之前的推送与重新送审落在同一个观察间隔里的，仍会提出，由会话说明原因。
- 工作项的所属单元已结束的，工作项按已结束处理，第 7 种和[时限](#时限)都不核对它，`dependency-never-met` 不把它作为等待的一方核对，已经提出的随之消失；它留下的分支由第 5 种在单元上核对。单元重新开始之后，工作项自己还没有登记过新的改变状态的事的，同样处理，因为它停在单元上一次结束之前的状态。
- 第 8 种把核对范围内当前状态是已落地的单元登记的提交，一次交给 `external.NotReachable`，`from` 取快照里的 `TargetHead`。每次核对都重新判断，所以误强推之后把目标分支推回原处，异常随即消失。
- 第 9 种按当前状态查规则，没有对应规则的状态不核对。任务既符合 `unit-dispatched` 又符合当前状态的规则时，用前者。issue 上没有状态标签而规则允许 `none`，或者恰好有一个状态标签而且在 `state` 里，才算相符。适用的规则变了，负责改的一方可能也变了，所以算另一条异常：原来的消失，新的满宽限时间之后通知新规则的 `by`。
- 第 10 种对落地和完成的单元，用重开的时刻与使它结束的那件事的前一件改变状态的事比较，取它的登记时刻；补登的跳过，再往前取，因为补登的时刻不是发生的时刻。不与结束的时刻比较，是因为结束可能登记得晚，用户在登记之前就已经重开，例如服务停止期间。按规定的次序，issue 在上车或批准之后才会关闭，晚于那件事的重开就不是忘了关。上车之后误关又重开、落地之后忘了关的，也归到第 10 种，由 owner 先问清楚。
- 完成的任务也是先关 issue 再登记完成，所以用重开的时刻与它的单元全部结束的时刻比较，取法与[时限](#时限)里 `children-ended` 的起点相同；没有单元的，取最近一次建立或重新开始的登记时刻。不与任务的前一件事比较，是因为重新开始任务时先登记、后打开 issue，那次重开总是晚于登记，会把忘了关的也当成又被打开。重新开始之后没有再做单元就完成的任务仍会这样，由 owner 先问清楚。

外部系统与账不一致的和自报内容有误的都有宽限时间（REQ-reconcile-004），`wait-load-idle`、`origin-unrecorded` 和 `origin-unknown` 也有。五种复查提示没有宽限时间，四种项目级提示中前三种的持续条件由规则文件 `min-age` 控制，`long-dependency-chain` 由 `max-units` 阈值控制，`size-drift` 由 `ratio` 和三个最低值阈值控制（REQ-reconcile-075 至 REQ-reconcile-077、REQ-reconcile-084、REQ-reconcile-085）。下表是全部种类的标识、依据和依赖的来源：

| 种类 | 对象 | 说明之后，什么变了才重新提出 | 来源 |
|---|---|---|---|
| `issue-unrecorded` | issue | 重开的时刻 | `github` |
| `issue-closed-early`、`issue-left-open`、`issue-reopened` | 条目 | 条目最近的事件，重开的时刻 | `github` |
| `issue-state-mismatch` | 条目，加上适用的规则的 `event` | 条目最近的事件，重开的时刻 | `github` |
| `ref-unrecorded` | 分支、worktree 或 PR | 重新出现的时刻 | 全部 |
| `ref-left-behind` | 单元和分支 | 单元已结束的用单元最近的事件；没有结束时，离开合并列车的用使它离开列车的那件事，送审之后的遗留用最近一次送审，没有送审的用最近一次建立或重新开始之后第一件使它进入已送审、已批准、已上车或已下车的事；再加上分支重新出现的时刻 | 全部 |
| `commits-after-submit` | 单元 | 单元最近的事件，或者有了说明时没有的末端提交（REQ-reconcile-037） | `remote`、`clone` |
| `branch-missing` | 条目 | 条目最近的事件，或者分支又出现过 | `remote`、`clone` |
| `landed-commit-missing` | 单元 | 单元最近的事件 | `remote` |
| `target-commit-unrecorded` | 提交 | 不再提出 | `remote` |
| `dependency-never-met` | 等待方和依赖 | 等待方或被等的一方最近的事件，被等的是工作项时还有它所属单元最近的事件 | — |
| `unit-start-dependency-gap` | 单元 | 单元或活动工作项最近的事件 | 账 |
| `unit-work-items-open` | 单元 | 单元或未结束工作项最近的事件 | 账 |
| `parallelism-imbalance` | 项目（键 `project`） | 计入的等待开工单元和它们的最近事件，在途单元和它们的最近事件 | — |
| `shared-idle-prerequisite` | 前置条目（键 `prerequisite/<目标条目编号>`） | 目标条目及其直接下级和工作项的最近事件，等待单元的最近事件，等待单元相关未满足依赖的 `On`、`Until`、`Blocks` | — |
| `task-closeout-gate` | 任务（键 `task/<任务条目编号>`） | 任务及其全部直接下级单元的最近事件，等待单元的最近事件，相关依赖的 `On`、`Until`、`Blocks` | — |
| `long-dependency-chain` | 项目（键 `project`） | 超限链上各单元的最近事件，链上单元之间相关未满足单元级限制开工依赖的 `On`、`Until`、`Blocks`（`start`） | — |
| `size-drift` | 单元（键 `item/<单元条目编号>/size-drift`） | 单元重新开始，出现说明时没有超标的维度，或者超标维度的计划值变了；实际值变化、换了送审或计划事件而计划值不变、超标的维度变少都不算 | — |
| `overdue` | 规则，加上条目或项目 | 从说明的时刻起又满一个时限（REQ-reconcile-038） | 见[时限](#时限) |
| `previous-mismatch`、`commit-mismatch`、`condition-unmet` | 受核对的那件事 | 不再提出（REQ-reconcile-039） | — |
| `approval-content-changed` | `boarded` 事件（键 `event/<boarded event ID>`） | 不再提出 | `ledger`（改动身份） |
| `content-incorrect` | 受核对的那件事 | 这件事多出一处说明时没有的不对；只是少了几处的不算 | — |
| `wait-conflict-ended`、`wait-load-idle` | 等待记录 | 不再为这条等待记录提出（REQ-reconcile-056） | — |
| `wait-overdue` | 等待记录 | 从说明的时刻起又满一个时限（REQ-reconcile-038） | — |
| `origin-conflict` | 单元 | `OriginBasis`：引入于最近一次登记的时刻，当前落地的事件编号和它的追溯得出结果的时刻（REQ-reconcile-058） | `github` |
| `origin-unrecorded` | 单元 | 不再提出 | `github` |
| `origin-unknown` | 单元 | 未查明的原因 | `github` |
| `over-limit` | 单元和上限的名字 | 不再提出（REQ-reconcile-065） | — |
| `external-unreadable` | 项目、来源和开始读不到的时刻 | 不能说明 | — |
| `rules-invalid` | 项目 | 不能说明 | — |
| `notification-shelved` | 项目 | 不能说明 | `notify`（搁置的变化） |

`dependency-never-met` 只看账：等待方没有结束，而且[依赖是否满足](design-ledger.md#依赖是否满足)给出的 `NeverMet` 为真。例如对方撤回了，或者等的工作项没有登记完成，而它所属的单元已经落地。说明文字写明是哪一种。它发给等待方的 owner，没有宽限时间，在下一次核对时就提出（REQ-reconcile-016）。等待的一方可以在别的项目。

`unit-start-dependency-gap` 也只看账（REQ-reconcile-072）：单元没有结束，当前状态是已派发或已退回，或者已登记 `Started` 且当前单元生命周期内还没有直接子工作项登记过 `Started`；单元自身没有限制开工的未满足依赖；至少有一个活动工作项，也就是属于当前单元生命周期、未撤回、未结束的直接子工作项；每个活动工作项都处于未开工的已建立或已重新开始状态，并且至少有一条限制开工的未满足依赖。`NeverMet` 的依赖也算未满足，不因同时存在 `dependency-never-met` 而压制这一种。异常只发给单元的 owner，没有宽限时间，在下一次核对时就提出，规则文件无效或缺失时也照常判断；一个单元最多一条，候选标识是 `item/<单元编号>`。它只看账上的依赖，计划里写的先后顺序不算：实际 #351 的单元 22 没有未满足的开工依赖，工作项 53～57 被挡住，工作项 58（WI6）在计划里排在 WI5 后面但账上没有依赖，所以不提出。要让 WI6 算作被挡住，owner 须在 #351 收尾后按 `REQ-architect-050` 补登它等 WI5 的开工依赖，本任务不改 #351 的账；因为 #351 已有工作项开工，补登后这条异常仍不提出。

部分工作项可开工或已开工、没有活动工作项、活动工作项全部撤回或完成、单元自身已有未满足的开工依赖，都不提出；只有限制上车的依赖或开工依赖已经满足时照常检查。单元登记 `Started` 但当前生命周期内还没有工作项开工，仍能命中；有工作项登记过开工之后条件消失，异常资格不扩大到 `Started` 后已有工作项开工或完成的依赖等待。`Replanned` 不改变单元状态，条件仍成立时依据更新；`Returned` 的单元同样可以命中。说明文字只写事实，例如单元没有未满足的开工依赖、全部几个活动工作项（编号）有未满足的开工依赖，不写会话名。依据包含单元最近的事件、活动工作项最近的事件，以及每个活动工作项每条未满足开工依赖的依赖项（含 `until`）和目标最近的事件；只改依赖的 `reason` 文字不改变依据。说明原因后依据变化且条件仍成立时重新提出，条件消失后异常消失；规则文件无效或缺失时照常判断。

`unit-work-items-open` 也只看账（REQ-reconcile-089）：单元的当前状态是 `Submitted`、`Approved`、`Boarded`、`Landed`、`Completed` 或 `Withdrawn` 之一，并且它有直属的 `WorkItem` 子项，其自身状态不是 `Completed` 也不是 `Withdrawn`。判断工作项是否未结束只看它自己的状态，不用 `x.ended`，因为它对已结束单元下的工作项也返回真；已撤下的工作项不算，所属单元还停在 `Created`、`Dispatched`、`Started`、`Returned` 或 `Unboarded` 时也不提出，已完成和已撤回的单元同样核对。异常只发给单元的 owner 和 assignee，没有宽限时间，在下一次核对时就提出，规则文件无效或缺失时也照常判断；一个单元最多一条，候选标识是 `item/<单元编号>`。说明文字写明单元的描述（`x.describe`）、状态、未结束工作项的数量和每个的编号与标题，例如 `Unit 919 (speed#722 ...): submitted with 1 unfinished work item: 920 监听器重开的等待断言改为确定性`，不写会话名。依据写 `u:<单元最近事件编号>` 和每个未结束工作项的 `w:<工作项编号>:<最近事件编号>`，单元或某个未结束工作项又有新事件时依据变化，条件仍成立时重新提出；工作项都已完成或已撤回后异常消失。

`external-unreadable` 由 `external.Outages` 里还没有恢复的时段得出，发给本项目所有条目的 owner，写明读不到什么、从什么时候起（REQ-operations-018）。`rules-invalid` 给每个项目各一条，发给本项目所有条目的 owner，写明文件里哪一处不对。

`notification-shelved` 由 `notify` 的搁置表得出，搁置的规则见 [notify](design-notify.md)。每次核对在判定的只读事务里用 `notify.Shelved` 读取搁置的变化，有搁置的变化的项目各一条，发给本项目所有条目的 owner，没有宽限时间，写明搁置了几条、来自哪些来源、最早一次失败的时刻和最近一次的错误（REQ-reconcile-078）。它属于项目，`Item` 为空，所以立即核对不处理它。不依赖外部来源和规则文件，读不到外部系统、规则文件无效时都不冻结。它和 `external-unreadable`、`rules-invalid` 一样不能说明原因（REQ-reconcile-079）。搁置的变化由 `notify` 定时重试，一直失败的最终由 `notify` 丢弃并写错误日志，见 [notify](design-notify.md#搁置)；搁置表里这个项目的变化清空之后，不论是重试成功还是丢弃，下一次核对时它自动消失（REQ-reconcile-080）。train 关闭时，来源是 `train` 的搁置的变化不重试，仍在搁置表里，`Shelved` 照常返回它们，这条异常照常提出和保持，直到 train 重新启用之后重试成功，或者满 7 天被丢弃。[Dashboard](design-dashboard.md) 按这几点写它的下一步：查看服务日志，等待重试，一直失败的会被丢弃；消失条件：项目没有搁置的变化。`Shelved` 里 `Project` 为 0 的变化认不出项目，不提出异常，由 `notify` 写日志、在 Dashboard 上显示。这条异常与其他异常一样由本模块在自己的写事务里调用 `Publish` 保存为通知，不经过通知处理器，所以不会被搁置的变化堵住。

### 与清单比较

每个标识按下表处理。“依据变了”按上一节的表判断。

| 清单里 | 判定的结果 | 处理 |
|---|---|---|
| 没有 | 对不上 | 建立一行，有宽限时间的进入观察中，没有的直接提出 |
| 观察中 | 对不上，满宽限时间 | 提出 |
| 观察中 | 对上了 | 删除 |
| 当前 | 对不上 | 更新说明文字和依据，不再通知（REQ-reconcile-031） |
| 当前 | 对上了 | 消失（REQ-reconcile-032） |
| 已说明 | 对不上，依据没有变 | 不变（REQ-reconcile-036） |
| 已说明 | 对不上，依据变了 | 原来的行消失，再按“没有”处理 |
| 已说明 | 对上了 | 不变。`branch-missing`、`content-incorrect`、三种 `origin-*` 和四种项目级复查提示例外，记为消失，条件以后再出现时作为新的一次提出并通知 |
| 任意 | 冻结 | 不变 |

已说明的行在对上之后仍然保留，是因为标签这类情况可能来回变化，而说明的效力只到条目发生新的事为止；`size-drift` 的说明不随条目的新事件失效，按超标的维度、计划值和单元是否重新开始判断，见[复查提示](#复查提示)。

宽限时间要连续满足，从 `since` 算起；期间它依赖的来源恢复可读，或者服务恢复运行的，从最近一次恢复重新算起。

### 接收者

下文得出的接收者在 `recipientsForRow` 返回之前经 `session.CurrentOf` 换掉：已经[注销](../../glossary.md)的会话换成最终接手的会话，只注销不移交的去掉，`CurrentOf` 的结果里没有的编号保留原样，重复的合为一个。`reconcile.list` 的 `recipients`、异常的通知和提出时记下的 `raised_to` 都由 `recipientsForRow` 得出，所以一致。一个接收者都不剩的，照 REQ-notice-012 留在清单里，不通知（REQ-reconcile-087）。

条目作用域的异常按规则的 `tell`、`by` 或内置种类解析接收者。要求 `assignee` 的条目作用域异常，条目有 assignee 时加入 assignee，没有 assignee 时改由条目 owner 接手；同时要求 owner 或两者相同的只算一次；owner 也为空时结果为空。项目作用域的异常只按项目所有条目的 owner 解析，`tell: [assignee]` 不展开成项目 owner，项目没有 owner 时结果为空。

所有条目作用域路径共用这一解析：规则文件的 `within`、`previous`、`issue-state` 和 `content`，内置的 `issue-*`、`ref-*`、`commits-after-submit`、`branch-missing`、`landed-commit-missing`、`dependency-never-met`，以及自报内容、等待记录、缺陷来源和规模上限的异常；内容检查合并事件登记人和等待记录合并额外接收者时，也先调用同一解析，再合并、去重和排序。

规则排查结论：`rules.yaml` 中只有 `created/reopened -> dispatched` 的 6 倍规则会在 assignee 建立前于正常流程中触发，此时由 owner 收到；其余单方 `assignee` 规则都在派发之后，但账不拒绝顺序错乱的记录，缺少 `dispatched` 时 assignee 为空，同样由 owner 接手。`previous` 和 `dependency-waiting` 已写 owner，fallback 只做去重；`issue-state` 中 `by: assignee` 的条目作用域检查、内容检查和等待类异常共用此解析。事件通知不属于异常接收者解析，不受影响。

### 通知

同一次核对提出的异常，项目、种类和接收者名单都相同的，合成一条通知（REQ-reconcile-033）。接收者不同的分开，因为一条通知的全部接收者看到相同的内容。通知列出每一条的编号和说明文字，清单里仍是各自一行。合成的几条属于同一个条目时，通知写明这个条目；属于不同条目或没有条目的，通知的条目为空，由说明文字写明。事件种类是 `anomaly`，送达见 [notify](design-notify.md)（REQ-notice-011）。

接收者空缺的跳过（REQ-notice-012）。条目作用域异常要求 `assignee` 而条目没有 assignee 时由 owner 接手，有 owner 的异常不会因此空缺；owner 和 assignee 都为空，以及项目作用域没有 owner 的，名单全空的先不通知，留在清单里，以后按新的解析有了接收者，在下一次核对时通知，`raised_to` 写通知时的名单。新登记的项目因此不会漏掉：建立第一个条目之前发现的异常，在项目有了 owner 之后送到。

已经通知的异常不重复通知，换人之后不重新通知已经提出的异常，接手的会话用 `reconcile.list` 查看；历史 `raised_to` 不重写。

### 时限

规则按条目的当前状态匹配。`after` 是事件时，条目的当前状态是这件事就开始计时，当前状态一变就停止，不论发生的是不是 `expect` 里的事；不该发生的由次序的核对提出。条目结束之后没有计时，撤回也是结束；工作项所属的单元结束之后，工作项的全部时限也都不计，包括等依赖的（REQ-reconcile-025）。

| `after` | 起点 | 什么时候停止 |
|---|---|---|
| 事件 | `ledger` 给出的这一步开始的时刻；换 engineer 时是再次派发的时刻（REQ-reconcile-026） | 当前状态改变 |
| `dependency-waiting` | `ledger.Blocked` 给出的开始时刻，只看 `expect` 写明的那一步（REQ-reconcile-024） | 这一步不再被挡住 |
| `children-ended` | 最后一个单元结束的时刻，任务在那之后重新开始的取重新开始的时刻 | 任务结束，或者有了没结束的单元 |
| `target-ci-started` | 最新一轮 CI 开始的时刻 | 这一轮结束 |
| `target-ci-failed` | 开始失败的时刻 | 恢复 |

计算的步骤：

1. 起点取上表的时刻和同一个标识最近一次说明的时刻中较晚的一个，说明之后又提出过的也算。
2. 已计的时长是从起点到现在，减去下表各时段落在其间的部分，重叠的只减一次。“现在”是这次核对第 1 步取得的时刻。
3. 已计的时长超过时限就成立（REQ-reconcile-019），没有宽限时间。说明文字写明已计的时长和时限；等依赖的还写明等哪个条目的什么事。

| 不计时的时段 | 从哪里得出 | 用于哪些规则 |
|---|---|---|
| 待定事项没有结果 | `ledger.PendingSpans`，工作项还要加上所属单元的（REQ-reconcile-022） | 属于条目的 |
| 依赖挡住当前这一步 | `ledger.BlockedSpans`，按条目种类和规则 `expect` 的目标选：单元条目处于 `Created`、`Reopened`、`after` 是事件且 `expect` 含 `dispatched` 的，减单元自己限制开工依赖的历史阻塞时段（`StepStart`，从当前单元生命周期的最近一次 `created`/`reopened` 起，保留已关闭、仍在进行和重新阻塞的多段，见下文和 REQ-reconcile-074）；`expect` 含 `started` 的（如 `Dispatched`、`Returned` 到 `started`）减限制开工的依赖，不含 `started` 而含 `boarded` 的减限制上车的依赖；`Approved`、`Unboarded` 不论 `expect` 都减限制上车的依赖，所以 `Approved` 到 `boarded`、`Unboarded` 到 `boarded` 照旧暂停，但它们不减限制开工的依赖，组合规则里的 `Approved` 到 `completed`、`Unboarded` 到 `started` 暂按限制上车处理；进行中、已送审和已上车不减（REQ-reconcile-023） | `after` 是事件的 |
| 工作项挡住单元开工或送审 | 按当前单元生命周期的历史时间线，取当时全部活动未结束工作项都未开工且都被各自限制开工的依赖挡住的区间（REQ-reconcile-073）；不按最新事件裁剪，规则见下文 | 单元条目，`after` 是事件的 |
| 读不到来源 | `external.Outages` | `expect` 含 `landed` 的看 `remote`，`target-ci-*` 看 `github` |
| 服务没有运行，包括电脑休眠（REQ-reconcile-041） | `reconcile_gaps` | 全部 |
| 项目 target 不可用 | [train](design-train.md) 的 `train_target_unavailable` 表保存的 `broken`、`paused`、`full` 区间，经 `train.TargetUnavailableReader` 按项目编号和规范 target 读取（REQ-reconcile-081、REQ-reconcile-082） | `after` 为 `Approved` 或 `Unboarded` 的条目规则，不论 `expect`、不限条目种类 |
| 条目上的等待记录 | `ledger.Waits` 读出的本项目全部等待记录，含已结束的；每条从 `StartedAt` 到 `EndedAt`，开着的到现在，不看会话写的发生时间，不加恢复延长（REQ-reconcile-055） | 等待记录所属条目的、`after` 是事件的规则：`load`、`conflict`、`external` 只用于 `expect` 含 `started` 的，`answer` 用于条目当前适用的全部，其他种类不用；不属于任何条目的不用，工作项上的不用于所属单元的规则，单元上的也不用于它的工作项的规则 |

读不到来源和服务没有运行这两种时段在恢复之后再延长一个核对间隔。恢复时 `ledger` 还要登记期间的落地，延长这一段可以避免把已经落地的单元当成超时。

项目 target 不可用时段来自 train 持久化的区间。reconcile 在完整 gather 中通过可选依赖 `train.TargetUnavailableReader` 按 `g.Project.ID` 和规范 `g.Project.Target` 读取一次，只使用本次核对的只读事务，不写库、不访问 GitHub、不触发 train 的 target actor。`train.enabled=false` 时 host 不装配 train 运行时，读取者为空，按没有区间处理；没有区间记录、项目或 target 为空、target 未在 train 登记也按没有区间处理；规则文件没有任何 `after` 为 `Approved` 或 `Unboarded` 的 `within` 规则时也不读取。读取失败使本次核对失败，清单和通知保持不变，不把错误当成没有区间而继续判定（REQ-reconcile-082）。只取本项目规范 target 的区间，其他项目和其他 target 的区间不参与计时。

每个目标区间与其它不计时时段使用同一裁剪规则裁到计时窗口 `[起点, 现在]`，不追加恢复延长：零起点、空区间、负区间、未来开始的区间忽略，跨越现在或持续到现在的区间裁到现在。目标区间不按 `expect` 过滤，`Approved -> boarded`、`Approved -> completed`、`Approved -> started`、`Unboarded -> started`、`Unboarded -> boarded` 等组合规则全部适用；项目作用域规则、`target-ci-*` 和 `after` 为其他事件的规则不扣除。`target_missing`、未登记 target、达到登记上限和资源不足不写入目标区间，因此不扣除；target 失效期间不记录区间，也不扣除。urgent 修复目标分支的 Approved 条目在断枝期间同样扣除，`Unboarded` 返工在目标不可用期间同样不累计，这是保守规则的有意副作用。目标区间与待定事项、依赖阻塞、外部来源不可读、服务中断、工作项开工阻塞等时段一起交给 `timingMergeSpans` 一次排序合并，重叠只扣一次。升级迁移只为当前有效的活跃条件种入区间，升级前已经关闭的历史不回填也不扣除；未知历史宁可少扣、较早报超时，也不凭空增加不可用时间（REQ-reconcile-081、REQ-reconcile-082）。

工作项挡住单元开工或送审的时段按当前单元生命周期的历史时间线判断：从最近一次单元 `created`/`reopened` 起，用单元状态事件、生命周期内每个直接子工作项的状态事件和每个子工作项 `StepStart` 阻塞时段的起止端点划分区间，逐段看当时的事实。当时未完成、未撤回的直接子工作项构成活动集合；集合为空，或者其中任一工作项可开工（不在 `StepStart` 阻塞时段内）或处于 `Started` 进行中，这个区间就不计时；只有活动集合非空、全部工作项都未开工且都落在各自裁剪到该工作项当前生命周期末端或现在的阻塞时段内，这个区间才扣除。核对会为状态是已派发、已退回或已开工的未结束单元读取当前生命周期内全部直接子工作项的 `StepStart` 阻塞时段，包括已完成、已撤回和已开工的工作项，起点取各工作项最近一次 `created`/`reopened`；这只是在账上读取历史时段，不改变 ledger 的查询语义。`expect` 含 `started` 且当时单元为 `Dispatched`/`Returned` 的区间用于派发或退回后的开工时限；`expect` 含 `submitted` 且当时单元为 `Started` 的区间用于送审时限，不要求当前生命周期内从未有工作项开工，已有工作项开工或完成后的被挡区间同样扣除，但这种等待不扩大 `unit-start-dependency-gap` 的资格。已经成立的历史区间和已关闭的阻塞时段保留，撤回、完成、依赖变化、`Replanned` 或工作项开工只影响其时刻及之后的判断；撤回原本未阻塞的工作项不追溯扩张，`Replanned` 不重置生命周期，也不按当前活动工作项或最新事件倒推。这些时段与单元自己的限制开工依赖、待定事项、服务中断等时段一起合并，重叠只扣一次；依赖满足后未来恢复计时，不立即报超时；有活动工作项可开工或进行中，或者没有活动未结束工作项时计时照常，真正停工仍会报 `overdue`。这部分工作项有效时段只用于 `expect` 含 `started` 或 `submitted` 的单元事件规则，不扩大到 `Created`/`Reopened` 到 `dispatched`，也不用于上车计时（REQ-reconcile-073）。

`expect` 含 `dispatched` 的 `Created`/`Reopened` 单元事件规则扣除单元自己的限制开工依赖阻塞历史时段，这是对 #373 按 `expect` 选择阻塞步骤的定点修订：只扣单元自己的限制开工依赖（`Blocks == start`）的 `StepStart` 阻塞历史时段，不扣工作项级开工依赖，也不扣单元的限制上车依赖，工作项或其他种类即使匹配同一规则也不扣除自己的 `StepStart` 时段；工作项全部被挡住（包括 `unit-start-dependency-gap` 的正例）或者只有上车依赖的单元仍按原时限产生 `created -> dispatched` 超时，其他状态的阻塞步骤选择、上车计时以及 #467 的 `unit-start-dependency-gap` 异常资格和工作项有效开工时间线都不变（REQ-reconcile-074）。历史时段取自 `ledger.BlockedSpans`，核对按现有读取为 `Created`/`Reopened` 的未结束单元取从最近一次 `created`/`reopened` 起的时段，不增加查询，也不改变 ledger 的查询语义；账上按依赖满足和不满足的变更保留已关闭、仍在进行和多段，不按最新依赖或最新事件倒推。依赖满足后再次不满足（例如已批准或已落地的被等条目被退回、撤回、重新开始，或者依赖登记变化）时再次暂停，再次满足后恢复，已过去的等待不追溯取消；有效可派发时间从建立或重新开始且所有单元级限制开工依赖都满足的时段累计。规则起点、说明原因后的重新计时和 `now` 的裁剪仍按前面的步骤处理；这些时段和待定事项、服务中断、读不到来源的时段一起合并，重叠只扣一次。没有单元级限制开工依赖的单元保持原来的结果（REQ-reconcile-074）。

等待记录只扣它所属条目的计时，不在条目之间传递：工作项上的不扣所属单元的规则，单元上的也不扣它的工作项的规则，不属于任何条目的不扣任何计时。等待结束之后接着计，结束之前已扣的时段保留；等待记录自己开得太久，照常由 `wait-overdue` 提出。每次核对按当前的等待记录重新计算已有 `overdue` 的已计时长：扣除后不超过时限的，按[与清单比较](#与清单比较)自动清除；仍超过的，保留原行和编号，只更新说明文字。时段从登记的时刻算起，所以超过时限之后才登记的等待不会清除已提出的 `overdue`；会话说明原因之后，计时从说明的时刻重新开始，说明之前的等待随起点裁掉，之后的照扣，等待开着期间不再提出，等待结束之后满一个时限再提出。依据仍是 `from:<起点>`；说明文字中的已计时长本来就是扣除后的，不追加短语（REQ-reconcile-055）。

时限写成倍数时，取倍数乘平时用时和保底时长中较长的一个（REQ-reconcile-020）。平时用时是 `ledger.Usual` 给出的、同一个项目同一种条目从 `after` 到 `expect` 的中位数，CI 取 `ledger.UsualCI`；记录不满 5 次时只用保底时长（REQ-reconcile-021）。

规则的标识是 `after`、`kind`、`expect` 和 `tell`，不含时限。改了时限，已经提出的异常仍是同一条；新的时限还没到的随即消失。时限加倍、发给另一方的规则与原来的那条 `tell` 不同，是两条独立的异常。说明其中一条，只让这一条重新计时，另一方到加倍的时限仍会收到。

`overdue` 的依据始终是 `from:<起点>`，起点仍取上表的时刻和同一标识最近一次说明的时刻中较晚的一个；目标不可用区间不进入依据，目标区间的增加、关闭或条件变化不会让已说明的行重新提出。每次核对按当前的不可用区间重新计算已有 `overdue` 的已计时长：扣除后不超过时限的，按[与清单比较](#与清单比较)自动清除；仍超过的，保留原行和编号，只更新说明文字。适用规则与计时窗口内任一目标区间有正长度重叠时，说明文字在末尾追加固定英文短语 `; target unavailable time excluded`；没有重叠、规则不适用或没有区间时文字逐字不变。说明文字中的已计时长始终是扣除后的可计时长，不把扣除后的时长说成未扣除的墙钟时长（REQ-reconcile-083）。

### 次序和条件

受核对的是改变状态的事，由 `ledger` 在每件事上标明。一件事的前一件事，是账上次序在它之前、最近的一件改变状态的事；计划变更和换 engineer 时的再次派发跳过（REQ-reconcile-028）。次序按账上的排列，不按登记的时刻，所以补登漏掉的一步之后异常自动消失。

| 种类 | 什么时候成立 |
|---|---|
| `previous-mismatch` | 前一件事不在规则的 `previous` 里（REQ-reconcile-027） |
| `commit-mismatch` | 规则写了 `same-commit`，前一件事在 `previous` 里，而 `ledger.SameCommit` 认为两件事的提交不同，或者只有一件写了提交（REQ-reconcile-029）。两件都没有写的算相同。说明文字写明两个提交，缺少的写明是哪一件事没有写 |
| `condition-unmet` | 条件在登记这件事时不成立，现在仍不成立（REQ-reconcile-030） |
| `approval-content-changed` | 规则文件显式配置 `same-change` 时，匹配该规则的 `boarded` 事件与锚点的改动身份均为 `ready`，`Version`、`Rules`、`ObjectFormat` 相同，而 `Digest` 或 `Files` 任一不同（REQ-reconcile-070）。锚点选取、冻结和无宽限时间见[批准内容](#批准内容) |

条件只看条目最近一次这种事，登记时是否成立取事件里保存的结果。补登的事没有这个结果，不核对条件，只核对次序。上车之后又登记了下车的，任务完成之后又重新开始的，算已经改正，不再核对那一次的条件。

核对的范围是没有结束的条目、上次核对之后有新变化的条目，以及清单里还有这三种异常的条目。结束之前漏掉的一步因此能在结束之后提出，而规则文件改动之后，不会用新规则重新追究早已结束的条目。核对的用时也不随已结束的条目增长。

### 批准内容

`previous` 规则可以写 `same-change: <anchor-event>`，作为可选的改动身份比对能力，指定一个 ledger 事件名作为锚点事件（REQ-reconcile-070）。只有规则文件配置了这个键才执行这项核对；服务不认识流程，不内置 `boarded` 应该沿用哪件事的批准，只按配置的锚点事件执行。随仓库规则不在 `boarded` 规则上配置 `same-change: approved`：批准即上车授权，engineer 基于最新 `next_base` 变基或解决机械性冲突直接上车，不因合并段树内容变化默认提出 `approval-content-changed`。显式配置 `same-change` 属于自定义规则的可选路径，用于审计或保留严格树内容要求。

对每个匹配 `same-change` 规则的 `boarded` 事件 B（所属事项 I）：

1. 锚点事件类型为规则中的 A。在事项 I 的事件序列中，找到 B 之前最近一次未删除的生命周期起点（`created` 或 `reopened`），再找它之后、B 之前最新的未删除 A 类事件。生命周期起点之前的事件不参与。没有锚点事件时不提出该异常，次序问题由现有 `previous` 检查负责。
2. 读取 B 和锚点事件的身份行。B 或锚点任一为 `no-commits` 时，没有可比较的提交或基点，不做内容断言，也不冻结。存在事件但没有身份行（旧事件或尚未初始化）时，冻结该检查。
3. 任一身份为 `pending` 或 `unavailable` 时，冻结 `approval-content-changed` 的候选键，等待 ledger 后台结果；不得提出异常，也不得当作相等放行后清掉原有异常。
4. 两者均为 `ready` 时，先比较 `Version`、`Rules`、`ObjectFormat`。任一不同表示身份不可比较或算法已过期：冻结候选键，不提出异常，等待 ledger 重算或修复；不得直接判为相等。三者相同后比较 `Digest` 与 `Files`：两者都相同则不产生候选；任一不同则提出 `approval-content-changed`。`Base`、`Tip` 不同本身不构成异常。
5. 没有规则、规则关闭或规则文件无效时不执行此项检查；规则文件无效或缺失时纳入现有的规则冻结集合。现有 `commits-after-submit`、`commit-mismatch`、`previous-mismatch` 等行为不变；工作分支批准后的新提交仍由 `commits-after-submit` 处理。

| 异常种类 | 什么时候成立 | 宽限时间 | 接收者 |
|---|---|---|---|
| `approval-content-changed` | 上述两者身份均为 `ready`，`Version`、`Rules`、`ObjectFormat` 相同，而 `Digest` 或 `Files` 任一不同 | 没有 | 规则 `tell` 指定的接收者（当前 `owner`、`assignee`），与现有 `previous` 异常一致 |

- 候选键固定为 `event/<boarded event ID>`，同一 `boarded` 事件始终同一身份；关联事项为单元条目。
- 说明文字只写事实：`boarded` 事件编号、锚点事件编号、两个提交或基点，以及两个摘要或状态；不写会话名，不泄露凭据。
- 不设宽限期，内容不同立即提出。异常消失和恢复由现有的比较循环按候选键处理；已存在且内容仍不同时保持同一异常，不重复通知。
- `reconcile.dismiss` 针对该键说明原因后，同一 `boarded` 事件的该异常不再提出；之后内容改为相同再变不同，也不针对同一事件重复提出（现有按种类和键的抑制语义）。
- 规则文件缺失或无效时，该种类加入现有按规则冻结的种类集合；任务和非 `boarded` 事项不受影响。

| 情况 | 处理 |
|---|---|
| B 或锚点为 `no-commits` | 不做内容断言，也不冻结 |
| 存在事件但没有身份行（旧事件或尚未初始化） | 冻结该检查 |
| B 或锚点为 `pending` 或 `unavailable` | 冻结候选键，不提出，不判为相等，不清掉原有异常 |
| 两者为 `ready`，`Version`、`Rules`、`ObjectFormat` 任一不同 | 冻结候选键，不提出，不判为相等，等待 ledger 重算或修复 |
| 两者为 `ready`，三个元数据相同，`Digest` 和 `Files` 都相同 | 不产生候选 |
| 两者为 `ready`，三个元数据相同，`Digest` 或 `Files` 任一不同 | 提出 `approval-content-changed` |
| `Base` 或 `Tip` 不同 | 本身不构成异常 |
| 规则缺失、关闭或无效 | 不执行；规则缺失或无效时按规则冻结 |
| 已说明原因 | 同一 `boarded` 事件的该异常不再提出，内容变化也不重复提出 |

### 自报内容

会话填写的内容可能漏写或写错。登记时只拒绝不可能成立的，其余由这里核对，异常的种类是 `content-incorrect`。核对从不改变账，也不妨碍后面的登记。异常除了下表的接收者，还发给登记这件事的会话（REQ-reconcile-051）：它知道当时的情况，而 owner 和 assignee 可能已经换人。

能查的都有另一个来源可以比对。下表是全部核对，“记在”写明异常属于哪件事：

| 查什么 | 什么时候成立 | 记在 | 接收者 |
|---|---|---|---|
| 漏写 | 规则文件的 `content` 要求这件事写的内容没有写（REQ-reconcile-043） | 这件事 | 规则的 `tell` |
| 问题数 | 一次退回报了 `returned-items`，而它之后、下一次退回之前的最后一次送审的 `handled-items` 与它不同或者没有报（REQ-reconcile-044） | 这次送审 | owner、assignee |
| 工作项数 | 没有结束的单元最近一次报的 `plan-declared-items`，与现在账上这个单元没有撤回的工作项数不同（REQ-reconcile-045） | 报 `plan-declared-items` 的那件事 | owner |
| 基点写早了 | 送审的改动规模里 `ForeignItem` 不为空（REQ-reconcile-046） | 这次送审 | assignee |
| 基点写晚了 | 单元已落地，最近一次建立或重新开始之后、落地之前写了提交的各次送审与落地都有改动规模，落地代码增加和删除的行数之和是各次送审这一数目相加的两倍以上，而且多出超过 100 行，没写提交的送审按 0 行计；这期间只有一次送审写了提交的，这次送审与落地的这一数目一个是另一个的两倍以上，而且相差超过 100 行，同样成立；这期间没有送审，或者送审都没写提交的，不核对这一项（REQ-reconcile-047） | 落地之前最近一次送审 | assignee |
| 发生时间 | 写明的发生时间早于次序在前的事，或晚于次序在后的事；或者早于这件事所写提交的提交时间（REQ-reconcile-048） | 写明发生时间的那件事 | owner、assignee |

判断的细节：

- 漏写只核对会话登记的事件，服务登记的落地不核对。`base` 只在写了提交时要求。派发要求的 `plan-*`，在单元最近一次建立或重新开始之后、这次派发之前，已经有一次派发或计划变更报过的，不算漏写，因为换 engineer 不改变计划；计划变更每次都要报。
- 问题数两边各记一次，是两个会话对同一件事的独立记录，不同就说明有一边数错、漏改或漏报。谁错了由双方对照消息判断。`handled-items` 写的是这次退回的问题一共处理了几个，所以发现漏改之后补改、重新送审的，以最后一次送审为准，前一次送审的异常随之消失。
- 工作项数只核对没有结束的单元。单元以 `withdrawn`、`landed` 或 `completed` 结束之后不再比较，已经提出的异常随之消失；用 `reopened` 重新开始之后照常核对。工作项数与现在的个数比，不与派发时记下的 `plan-work-items` 比，所以补登漏掉的工作项之后异常消失。撤回的不算，撤回之后又重新开始的算。增减了工作项而没有登记计划变更的，最近一次报的仍是旧数，同样对不上。单元从没有报过 `plan-declared-items` 的不核对这一项，它由漏写提出。
- 基点写晚了把各次送审相加，因为重新送审的基点是上一次送审的末端，重新送审的改动规模只含这次返工。返工改写或删去之前送审过的行，或者换了工作分支从目标分支重新切出时，和会多于整个改动，所以这期间有几次送审写了提交的，只在落地多于和的方向上比较。相加从单元最近一次重新开始算起，没有重新开始过的从建立算起；换 engineer 再登记的派发不截断，之前的送审照样计入。
- 比较发生时间时，前后的事有发生时间的用发生时间，没有的用登记时间；补登而没有写发生时间的跳过，再往前后取，因为登记的时刻不是发生的时刻。提交时间取事件的 `CommitAt`，没有的不核对这一项。
- 改动规模存的是 `pending`、`unavailable` 或 `no-commits` 的，依赖它的几项不核对；例外是基点写晚了把各次送审相加时，没写提交的送审按 0 行计，不看它的改动规模。单元最近一次建立或重新开始之后、落地之前没有送审，或者送审都没写提交的，不核对基点写晚了。读取改动规模失败时整次核对失败，清单和位置都不变。

同一件事有几处不对的合成一条（REQ-reconcile-049），接收者是各处的接收者和登记人合在一起，说明文字逐条写明是什么、两边各是多少，例如“Unit example/app#57: submitted event 118 handled 2 items, returned event 115 reported 3”。`key` 是事件编号，`basis` 是这几处的集合。说明过原因之后，`basis` 里出现 `dismissed_basis` 没有的一处才重新提出；改掉其中几处、剩下的都说明过的，不重新提出。全部改正，或者这件事已经删除的，在下一次核对时消失。

受核对的事件从升级之后的第一件算起（REQ-reconcile-050）：服务第一次以有 `content` 的规则文件核对时，把账上最大的事件编号记进 `reconcile_positions`，上表的各项都只核对编号更大的。这个编号对全部项目只有一个，记下之后不再改变，规则文件里的 `content` 去掉之后又加回来也一样。核对的范围与次序和条件相同，`event-corrected`、`event-sized` 和 `event-deleted` 也算新的变化，所以落地之后才算出的规模能引起核对。`content` 冻结时同样不前移处理位置。

`ContentQuality` 按现在生效的规则，数登记时间在 `since` 之后、编号在起点之后、没有删除的事件。它从账上计算，不读异常清单，所以说明过原因的照样计入：说明原因只是不再打扰，数据仍是缺的或不一致的。工作项数只计没有结束的单元，`withdrawn`、`landed` 或 `completed` 的单元不计入 `Required`，用 `reopened` 重新开始的照常计入。

| 检查 | `Required` 加一 | 不符合时计入 |
|---|---|---|
| 漏写 | 规则要求的每一项内容，不用重报的除外 | `Missing` |
| 问题数 | 每次报了 `returned-items`、之后又有送审的退回 | 没有报 `handled-items` 的 `Missing`，数不同的 `Mismatched` |
| 工作项数 | 每个没有结束、报过 `plan-declared-items` 的单元，按最近一次报的那件事计 | `Mismatched` |
| 基点写早了 | 每次得出了改动规模的送审 | `Mismatched` |
| 基点写晚了 | 每个已落地的单元，最近一次建立或重新开始之后、落地之前至少一次送审写了提交，写了提交的各次送审和落地的改动规模都是 `ready` 的，按落地之前最近一次送审计；更早的送审在 `since` 或起点之前的照样相加 | `Mismatched` |
| 发生时间 | 每件写了发生时间、而且有东西可以比较的事 | `Mismatched` |

一件事有几处不符合就计几处。`Corrected` 取 `ledger.Corrections`，按更正的时刻计。查询更正次数或改动规模失败时返回错误，不返回少算的结果。

### 等待记录

会话登记的[等待记录](../../glossary.md)由 `ledger.Waits` 读出，每次核对检查全部开着的。本节的核对只看开着的，等待记录对所属条目计时的扣除见[时限](#时限)。异常属于等待记录所属的条目，不属于任何条目的只属于它的项目；`key` 是等待记录的编号。

| 种类 | 什么时候成立 | 宽限时间 | 接收者 |
|---|---|---|---|
| `wait-conflict-ended` | `conflict` 等的条目已经结束（REQ-reconcile-052）。等的是工作项而它所属的单元已经结束的，也算结束 | 没有 | 登记人，条目的 owner 和 assignee |
| `wait-load-idle` | `load` 开着，而 `ledger.InProgress` 为假（本机全部已登记项目都没有进行中的单元或工作项），或者服务量到的本机负载低于规则文件 `load` 一行写的两个阈值：1 分钟负载小于 `idle-load` 乘核数，而且可用内存比例不小于 `idle-memory`（REQ-reconcile-053）；规则文件没有写阈值的只看前一个条件 | 有 | 登记人，条目的 owner 和 assignee |
| `wait-overdue` | 开着的时长超过规则文件 `waits` 为这种等待写的时限（REQ-reconcile-054） | 没有 | 登记人，条目的 owner 和 assignee；`answer` 另外发给被问的会话。不属于任何条目的 `answer` 发给登记人和被问的会话 |

判断的细节：

- 只核对开着的等待记录。等待记录结束之后，下一次核对时异常消失；条目开工、上车或结束时服务结束了等待记录的，异常也随之消失。
- `InProgress` 每次核对只算一次，再用于每条开着的 `load`。服务管着本机的全部项目，所以本机有没有进行中的工作能从账上得出；账以外的程序占用的负载服务看不到，由登记人说明原因。宽限时间按[与清单比较](#与清单比较)的规则连续计算，服务恢复运行的，从恢复起重新算起。
- `wait-load-idle` 的两个条件给出同一个候选键，条件在两者之间换的不重新起算宽限时间。有开着的 `load` 等待、`InProgress` 为真，而且当前生效的规则文件有效、`load` 一行写了阈值时，每次核对取样一次，本轮开着的 `load` 共用这一次的样；取样器为 nil 或者平台不支持的算没有取样。读取出错时，把这条等待记录的 `wait-load-idle` 候选键放进 `Frozen`，已有的行不增不减。没有阈值、规则文件无效或者没有取样的，只用 `InProgress` 这一个条件。
- `wait-overdue` 的时长从等待记录登记开始的时刻算起，减去服务没有运行的时段（REQ-reconcile-041），不看会话写的发生时间，因为它是会话自己写的。说明过原因的，从说明的时刻起重新计时（REQ-reconcile-038）。规则文件没有为这种等待写时限的，不核对。
- 条目的 owner 和 assignee 按现在的得出，单元换了 engineer，接手的会话也收到，登记人可能已经不在了；登记人和被问的会话取自等待记录。几处是同一个会话的只算一次。
- `wait-conflict-ended` 和 `wait-load-idle` 说明原因之后，不再为这条等待记录提出（REQ-reconcile-056）。仍要核对的，会话结束它，再登记一条。

说明文字写明是哪条等待记录、等的是什么和对不上的事实，例如“Wait 8 (Unit example/app#44, Export to CSV): waiting for an answer for 2 hours 5 minutes; limit 2 hours”“Wait 9 (Unit example/app#45, Import from CSV): waiting because of a conflict with Unit example/app#41, which has Landed”“Wait 12 (Unit example/app#44, Export to CSV): waiting for local load while the machine is idle: 1-minute load 3.20 on 128 CPUs, 91% of memory available”。

### 缺陷来源

只核对编号大于 `ledger.OriginsFrom` 的 [Bug 修复单元](../../glossary.md)，也就是启用这项功能之后建立、issue 在快照里类型是 Bug 的单元（REQ-reconcile-062）。已撤回的单元不核对 `origin-unrecorded` 和 `origin-unknown`（REQ-reconcile-060、REQ-reconcile-061），`origin-conflict` 照常核对（REQ-reconcile-057），因为撤回之前的落地仍可能与登记的引入于冲突。类型取自 `github` 来源，读不到时这三种冻结。每次核对检查全部这样的单元，个数只随 Bug 修复单元增长。引入于和追溯结果用 `ledger.Origins` 和 `ledger.Traces` 读取，追溯只看 `current` 的那一次。

| 种类 | 什么时候成立 | 宽限时间 | 接收者 |
|---|---|---|---|
| `origin-conflict` | 引入于写了单元，最近一次落地的追溯是 `ready` 而且对到了单元，两边没有共同的单元（REQ-reconcile-057） | 没有 | owner |
| `origin-unrecorded` | 单元没有撤回，也没有登记引入于（REQ-reconcile-060） | 有 | owner |
| `origin-unknown` | 单元没有撤回，引入于是未查明，而单元在最近一次建立或重新开始之后登记过 `submitted`（REQ-reconcile-061） | 有 | owner |

判断的细节：

- 三种都只发给 owner，因为引入于按流程由 architect 登记和修改。服务不检查修改引入于的是哪个会话，与其他登记一样。按[接收者](#核心数据结构)的现有规则，owner 换人之后接手的会话收到。
- 追溯是 `pending` 或 `unavailable`，还没有追溯，或者 `ready` 而只追溯到对不上单元的提交，都不提出冲突（REQ-reconcile-059）：没有可以比较的单元，算不上冲突。
- `origin-conflict` 没有宽限时间，因为两边都是存好的结果，不会因为两步之间的间隔暂时对不上。引入于改到与追溯有共同的单元，或者改为未查明，下一次核对冲突消失（REQ-reconcile-058）。
- `origin-unrecorded` 有宽限时间，因为建立单元和登记引入于可以是先后两次调用。`origin-unknown` 从送审算起，给 architect 留出评审之前补上的时间。
- 说明文字写两边和证据，例如“Unit example/app#65 (Fix export rounding): introduced by Unit example/app#47; code trace of fix 1d0: 6 lines from 77e of Unit example/app#41”。几个修复提交、几个单元的，逐个写出，写入的提交最多列出 10 个，其余写明还有几个（REQ-reconcile-057）。另两种写成“Unit example/app#62 (Fix import encoding): bug-fix unit has no introduced-by record”“Unit example/app#61 (Fix date parsing): submitted while introduced-by is unknown: logs incomplete”。

### 规模上限

一个单元一轮评审审不透，就该再拆。规则文件的 `limits` 写出上限，这里拿账上已经记下的数字比较，超过的提出 `over-limit`，发给单元的 owner。它只是提示：登记从不因此被拒绝（REQ-reconcile-064），owner 再拆单元、登记计划变更，或者说明保留现状的原因，服务不评判原因（REQ-workflow-059、REQ-reconcile-065）。

| 上限的名字 | 比较的数 | 取自 |
|---|---|---|
| `plan-work-items` | 计划的工作项数 | 单元最近一次带着这个统计信息的派发或计划变更，服务登记时写入的[计划规模](design-ledger.md#计划规模) |
| `plan-code-lines` | 计划预计的代码行数 | 单元最近一次报了这个数的派发或计划变更，会话上报的固定名字；更正过的用更正之后的 |
| `submitted-code-lines` | 送审的代码行数 | 单元最近一次送审的[改动规模](design-ledger.md#改动规模)里 `code` 的增加加删除 |

判断的细节：

- 只核对没有结束的单元，任务和工作项不核对。单元结束之后按对上了处理：当前的 `over-limit` 在下一次核对时消失。已说明的保持已说明，单元重新开始之后同一种上限也不再提出（REQ-reconcile-065）；没有说明过的，单元重新开始之后又超过上限，作为新的一次提出（REQ-reconcile-066）。删除的事件不参与，取再前一件。
- `submitted-code-lines` 要等改动规模得出：最近一次送审的规模是 `pending` 时，这一种冻结，不新增也不消失；是 `unavailable` 或 `no-commits` 时，这一种不成立，之前提出的随之消失（REQ-reconcile-067）。
- 没有宽限时间，在下一次核对时就提出，因为比较的是已经登记的数，不会因为两步之间的间隔暂时超过。
- `key` 是单元加上限的名字，同一个单元的三种各是一条。异常还在、数值变了而仍超过的，按[与清单比较](#与清单比较)只更新说明文字，不再通知；数值回到上限以内的，异常消失，之后又超过的作为新的一行提出并通知（REQ-reconcile-066）。
- 依据是固定的，说明原因之后不再提出：已说明的行不论之后的计划变更或送审数值怎样变、是否回到上限以内又超过，都保持已说明（REQ-reconcile-065）。这一行一直留着，同一个单元的同一种因此不会再有新的一行。
- 受核对的事从升级之后的第一件算起（REQ-reconcile-068）：服务第一次以有 `limits` 的规则文件核对时，把账上最大的事件编号记进 `reconcile_positions`，只比较编号更大的派发、计划变更和送审。单元最近一件可比较的事早于这个编号的，这一种不核对，直到它有了新的。这个编号记下之后不再改变，与自报内容的起点做法相同。
- 每次核对检查全部没有结束的单元，读取的只是每个单元最近一次派发或计划变更的统计信息和最近一次送审的规模。

说明文字写明上限的名字、上限值、实际值和来自哪件事，例如“Unit example/app#44 (Export to CSV): plan has 10 work items; limit 7 (dispatched, event 312)”“Unit example/app#45 (Import from CSV): submission changed 4200 lines of code; limit 3000 (submitted, event 330)”。

### 复查提示

规则文件的 `advisories` 配置四种项目级复查提示和一种单元级复查提示（REQ-workflow-062、REQ-reconcile-075 至 REQ-reconcile-077、REQ-reconcile-084、REQ-reconcile-085）。前四种项目级提示只在定时核对时判定，`size-drift` 属于单元条目，按条目作用域参与核对；它们都只看账，不使用外部来源，所以读不到 GitHub 或 git 时不冻结。五种都没有宽限时间，四种项目级提示中前三种的持续条件由规则文件里的 `min-age` 表达，`long-dependency-chain` 由 `max-units` 阈值决定，`size-drift` 由 `ratio` 和三个最低值阈值决定，不再叠加服务宽限。前四种的候选属于本次核对的项目，`Item` 为空；前三种的接收者按项目作用域发给本项目所有条目的 owner（`ledger.Owners`），`long-dependency-chain` 的接收者只发给超限链上单元的当前 owner，按依据里的单元编号读取当前 owner、去重排序；`size-drift` 的候选 `Item` 为单元条目编号，接收者只发给该单元的当前 owner。同一前置条目或任务有多个等待方时按前置条目或任务分别提出，同一次核对里项目、种类、接收者都相同的候选按[通知](#通知)合成一条。五种都可以用 `reconcile.dismiss` 说明原因。四种项目级提示依据不变就不再提出，条件消失后行标为已消失，以后条件再次出现时作为新的一次提出并通知；`size-drift` 说明之后按超标的维度、计划值和起点判断是否重提，已说明的行在条件消失时保留，见下文。

**`parallelism-imbalance`**（REQ-reconcile-075）。键固定为 `project`。等待开工的单元是未结束、当前状态为 `Created`、`Reopened`、`Dispatched` 或 `Returned`、自身没有未满足的限制开工依赖（`in.Deps[unit]` 中没有 `Blocks == start && !Met`）、当前没有已开始且未结束的直接子工作项的单元；每个这样的单元从 `StepStartedAt` 和当前生命周期内 `Blocked[unit][StepStart]` 已结束时段的最晚结束时间中较晚的一个算起，空闲达到 `min-age` 才计入 `ready`。在途单元是未结束、当前状态不是上述四种之一，或者有已开始且未结束直接子工作项的单元。被单元开工依赖挡住的积压单元既不算 `ready` 也不算在途。`len(ready) >= min-ready` 且 `inFlight <= max-active` 时成立。依据只含计入的 `ready` 单元、在途单元的编号和各自最近事件编号，按编号排序；说明文字写项目、等待开工单元数量与 `min-ready`、在途单元数量与 `max-active`、`min-age` 和涉及的条目，不写会话名或建议。

**`shared-idle-prerequisite`**（REQ-reconcile-076）。键为 `prerequisite/<目标条目编号>`。对每个未结束的单元，取它自己的单元级依赖中当前真正挡住它的依赖：`!Met`、`!NeverMet`，并且属于 `in.Blocking[unit].Dependencies`；`Blocks` 可以是 `start` 或 `board`，工作项上的依赖不在这里统计。依赖目标 `On` 必须存在、未结束，而且当前没有在途工作：目标是单元时状态不是 `Created`、`Reopened`、`Dispatched`，已加载直接子工作项时也没有 `Started` 且未结束的工作项；目标是工作项时自身不是 `Started` 且所属单元没有在途工作；目标是任务时直接下级单元没有在途工作，没有直接下级不算有在途工作，全部直接下级都已结束的任务留给 `task-closeout-gate`。前置条目的空闲起点取它和已加载直接下级、直接子工作项最近的未删除事件时间，等待方当前阻塞步的开始时间也须距离现在达到 `min-age`。按前置条目编号分组，组内不同的未结束等待单元达到 `min-waiters` 时成立。跨项目的前置条目由 `gatherOthers` 补读其直接下级和事件；同一前置条目被多个项目的单元等待时，各项目分别产生自己的候选。依据包含目标条目及其已加载直接下级和工作项的编号与最近事件编号、每个等待单元的编号与最近事件编号，以及相关未满足依赖的 `On`、`Until`、`Blocks`，按编号排序；说明文字写项目、前置条目、它的状态或没有在途工作、等待单元列表与数量、等待的 `Until` 和 `Blocks` 以及阈值，不写会话名或建议。

**`task-closeout-gate`**（REQ-reconcile-077）。键为 `task/<任务条目编号>`。任务必须未结束、至少有一个直接下级单元、直接下级单元全部已结束、至少一个以 `Landed` 或 `Completed` 结束，并且结束时刻距离现在达到 `min-age`；任务重新开始过的，从重新开始时刻算起。对每个未结束的单元，取它当前阻塞步里全部未满足依赖；只有这些依赖非空，而且每一条都指向直接下级单元全部已结束、`Until` 为 `completed` 的任务时，才把这个等待单元计入该任务。等待方还有其他未满足依赖，或者依赖目标不是已收尾的任务，不计入；同一条依赖指向多个这样的任务时分别计入；工作项上的依赖不在这里统计。按任务编号分组，组内不同等待单元达到 `min-waiters` 时成立。跨项目任务同样补读直接下级。依据包含任务及其全部直接下级单元的编号与最近事件编号、每个等待单元的编号与最近事件编号，以及相关依赖的 `On`、`Until`、`Blocks`，按编号排序；说明文字写项目、任务、全部直接下级已结束的数量和至少一个已落地或完成的事实、等待单元列表与数量以及 `min-age`，不写会话名或建议。

**`long-dependency-chain`**（REQ-reconcile-084）。键固定为 `project`，每个项目至多一条。节点是 `in.Items` 里属于本项目、未结束的单元；边取每个未结束单元自己的单元级依赖中 `!Met`、`Blocks == start`、目标 `On` 存在且是同一项目的未结束单元的依赖，去重后按编号排序。`Until` 不筛选，`until: approved` 等只要当前未满足就计入；已结束单元、已满足依赖、`blocks: board`、工作项级依赖、跨项目依赖和不存在或非单元目标不连边。对未结束单元组成的有向图求强连通分量，缩点权重为其包含的未结束单元数；按拓扑序对缩点图求最长路径，路径权重是各缩点权重之和，相同权重时取排序后单元编号列表较小的路径，链长严格大于 `max-units` 时成立。依据包含最长链上各单元的 `unit:<id>:<lastEvent>`（同环全部单元计入），以及链上单元之间相关未满足单元级开工依赖的 `dep:<waiter>:<on>:<until>:start`，按编号排序；依赖的 `Reason` 不进入依据，也不影响文字。说明文字写项目、最长链的单元编号和标题、链长和 `max-units` 以及等待关系，不写会话名或其他会话信息。接收者只包含超限链上单元的当前 owner，从依据的 `unit:` 项解析单元编号后读取当前 owner，去重排序；owner 变化后下一次核对按新 owner 解析，没有可解析的单元时为空。判定只读 `judgeInput` 快照，不修改账、依赖、条目、任务或外部系统，也不要求提前结束任何条目。

**`size-drift`**（REQ-reconcile-085）。键为 `item/<单元条目编号>/size-drift`，每个未结束的单元至多一条。只看本项目内未结束的单元，任务、工作项和已结束的单元不产生候选。当前生命周期从最近一次 `reopened` 之后算起；计划锚点取当前生命周期内最近一件带计划数的 `dispatched` 或 `replanned`，带计划数指统计信息里有 `plan-code-lines`、`plan-review-lines`、`plan-files`、`plan-declared-items` 中至少一项（按有没有这个键判断，值为零也算），换 engineer 的再派发不报计划数，因为计划没有变，所以它既不是新锚点，也不使锚点之前的送审失效，送审取锚点之后最近一次 `submitted`，`landed` 不参与比较。锚点或送审不存在时不产生条件；改了计划之后还没有新送审的，旧条件随之消失。计划值取锚点 `Metrics` 中的 `plan-code-lines`、`plan-review-lines` 和 `plan-files`，缺少哪个维度就跳过哪个维度，一个都没有时不产生条件。实际值取这次送审的改动规模，只有状态为 `ready` 时才比较：代码行为 `Code.Added + Code.Deleted`，评审行为 `Test`、`Docs` 和 `Generated` 的 `Added + Deleted` 之和，文件数为四类 `Files` 之和。锚点上有计划的每个维度，`actual >= floor` 且 `actual > ratio * plan` 才算超标，`floor` 分别是 `min-code-lines`、`min-review-lines` 和 `min-files`，`plan` 为锚点的计划值；等于最低值可以触发，等于 `ratio * plan` 不触发，`plan` 为零时实际值不小于最低值即触发。任一维度超标即产生候选，多个维度同时超标时列在同一条异常中。送审规模为 `pending` 时冻结这个键的 `size-drift`，不新增也不清除已有行；`unavailable`、`no-commits` 或没有规模记录时不建立条件、不提出新候选也不冻结，此前已有、还没有说明原因的同一键异常在下一次核对按条件消失清除。新的带计划数的计划事件使旧送审不再位于锚点之后，单元结束使候选消失、还没有说明原因的异常清除，单元重新开始后旧生命周期的事件不参与。

配置 `size-drift` 时，`gather` 为每个未结束单元读取当前生命周期最近一次 `submitted` 的改动规模，不受 `LimitsBaseline` 限制；同时配置 `submitted-code-lines` 上限时，所需事件合并去重后只调用一次 `SizeOfMany`，读取出错使本次核对失败且不留下部分规模；未配置且没有该上限时不额外读取。

依据由当前生命周期的起点和超标的维度组成：先写 `life:<起点>`，起点是最近一次 `reopened` 的事件编号，没有重新开始过写 `0`；再按固定顺序（`code`、`review`、`files`）为每个超标的维度接上 `;<维度>:<计划值>`，例如 `life:0;code:200;files:10`。计划值按与计划阈值文字相同的写法；依据不含实际值、计划和送审的事件编号、阈值、时间、会话名、发送者、单元最近事件或依赖理由。说明原因之后，与清单比较时 `size-drift` 单独比较依据：`life` 不同、出现说明时没有的维度，或者同一维度的计划值不同，算依据变了，清除旧行并作为新的一次提出；超标的维度变少、实际值变化、换了送审或计划事件而计划值不变，都算没变。阈值不进依据，但决定哪些维度超标，所以只改阈值而超标的维度不变时不重提，使新的维度超标时重提。说明时记下的依据是旧格式（以 `plan:` 开头，后面是 `submitted:<送审事件编号>` 和每个有计划的维度的 `<维度>:<计划>:<实际>`）的，先比较起点：新候选的 `life` 不是 `0`，而旧依据里 `plan:` 后的计划事件编号小于这个起点的，说明记在单元重新开始之前，算依据变了；事件编号按登记先后递增，说明之后才登记的 `reopened`（补记的也算）编号都大于说明时的计划事件，这样比较就能认出说明之后单元有没有重新开始。没有重新开始的，新候选的每个超标维度都以相同的计划值出现在旧依据里就算没变，升级因此不会只因为换了格式而重提；旧依据列的是所有有计划的维度，说明时没有超标、后来以相同计划值超标的维度，对这样的旧说明不重提，直到单元重新开始或计划值变了。说明文字只列超标维度的事实、阈值和两个事件编号，例如 `Unit example/app#44 (Export to CSV): plan estimated 200 code lines, submitted changed 727; thresholds: ratio 2, min-code-lines 500, min-review-lines 1000, min-files 10 (plan event 312, submitted event 330)`，不写会话名或改动建议。接收者只包含单元的当前 owner，owner 改名或更换后下一次核对按新 owner 解析；同一依据只提出一次并通知一次。规则文件无效时冻结整种 `size-drift`，已有行不变；规则文件有效但没有写 `size-drift` 时不冻结也不产生候选，还没有说明原因的行按条件消失清除。已说明原因的 `size-drift` 在条件消失时不标为消失：不论是改了计划还没有新送审、送审回到阈值之内、规模得不出、单元结束，还是规则文件去掉了这一项，已说明的行都保留，仍不出现在清单里，条件再次成立时照上面比较；单元结束之后它一直留在异常表里，每个单元至多一行。判定只读 `judgeInput` 快照，提出、说明原因、清除和重现不修改账、依赖、条目、计划指标或外部系统，也不要求提前结束单元或更改计划；`size-drift` 不进入 `limits`，不沿用 `over-limit` 的粘住策略，stats API 不因这项需求扩展。

五种提示与已有核对和 #474、#467 的关系：

- 五种判定只读 `judgeInput` 快照，在只读事务里完成，不调用任何写账接口；应用阶段只写 `anomalies`、通知和处理位置，和现有异常相同（REQ-reconcile-001）。提出、说明原因、清除和重新提出前后，账上的条目、事件、依赖和外部请求都不变。
- `parallelism-imbalance` 只统计当前没有被单元开工依赖挡住的等待开工单元，口径与 #474 的派发计时豁免一致；它不改变 #474 的计时结果，也不改变依赖是否满足或依赖变化通知。
- `shared-idle-prerequisite` 只看挡住整个单元的依赖，包括 #474 豁免的积压单元；工作项被开工依赖挡住的情况由 #467 的 `unit-start-dependency-gap` 处理，两者可以同时存在、互不压制。`task-closeout-gate` 同样不统计工作项依赖；任务自己的 `children-ended -> completed` `overdue` 仍由原规则提出，两者可以同时存在。
- `size-drift` 不进入 `limits`，不产生或改变 `over-limit`，也不改写已有的规模上限基线；它只比较会话上报的计划指标和送审改动规模，与 #474、#467 的依赖等待判定互不干扰。
- 五种提示都没有外部来源，读不到外部系统时不冻结；规则文件无效时冻结整种提示，规则文件有效但没有写某一项时那一项不冻结也不产生候选，已有异常按条件消失清除，`size-drift` 已说明原因的除外。前四种项目级提示的候选 `Item` 为空，在立即核对的条目范围过滤时跳过；`size-drift` 的 `Item` 为单元，按条目作用域随涉及的单元参与核对。
- 五种提示都不影响 `dependency-met`、`dependency-unmet`、`over-limit`、`overdue`、等待记录异常和 Dashboard 的数据接口，stats API 也不因这项需求扩展；异常的种类名称由 Dashboard 页面统一处理，本模块只输出种类标识和说明文字。所有已确定的任务和单元仍必须及时在账上登记并显示在 Dashboard，即使开工依赖未满足或尚未派发；不得为规避 `overdue` 或复查提示而延迟或跳过登记，复查提示只帮助复查依赖、并发和规模，不替代登记。

### 读不到外部系统

一个来源有下列任一情况时，依赖它的核对冻结（REQ-operations-020）：

- 有还没恢复的读不到的时段。
- 服务启动之后还没有读成功过。
- 最近读成功的那一轮开始于服务恢复运行之前，例如电脑刚从休眠中醒来。

清单里相关的异常不消失，也不新增；已经提出的照常显示，可以说明原因。恢复可读之后，`external-unreadable` 自动消失，核对继续（REQ-operations-021）。避免恢复时冒出一批误报，靠三条规则：来源在恢复之后读成功过才判定，宽限时间从恢复重新算起，时限减去读不到的时段。期间真正漏掉的不一致，满宽限时间之后照常提出。

### 规则文件的读取

每次定时核对之前检查文件的内容，变了就重新解析（REQ-reconcile-017）。

| 情况 | 处理 |
|---|---|
| 新内容有效 | 从这次核对起使用 |
| 新内容无效，或者文件读不到 | 继续用上一份有效的内容。连续两次核对都是这样，才提出 `rules-invalid`，避开文件正在更新的瞬间 |
| 启动时就无效 | 依赖规则文件的核对冻结：`overdue`、`issue-state-mismatch`、`previous-mismatch`、`commit-mismatch`、`condition-unmet`、`approval-content-changed`、`content-incorrect`、`wait-overdue`、`over-limit`、`parallelism-imbalance`、`shared-idle-prerequisite`、`task-closeout-gate`、`long-dependency-chain` 和 `size-drift`。`rules-invalid` 照上一行提出 |

规则冻结期间，次序和条件的核对不前移自己的处理位置，恢复之后补上期间登记的事。删掉一条规则，由它得出的异常在下一次核对时消失；`size-drift` 已说明原因的行保留，见[复查提示](#复查提示)。

### 说明原因

在一个写事务里：

1. 查出全部编号。有不存在的返回 `not-found`，有不能说明的返回 `not-dismissible`，整批不生效。
2. 已消失的放进 `gone`。
3. 其余的按项目和条目分组，每组调用一次 `ledger.AddDecision`。决策的问题为这一组的每条异常写一行 `anomaly <编号>: <说明文字>`，按编号升序，选项是处理和不处理，选择是不处理，理由是 `reason`，撤销的办法写改正之后不需要撤销。决策的 `question` 每条异常一行，是一个段落，页面靠渲染时的软换行显示成多行。
4. 记下说明的时刻、原因、依据和这一组的决策编号，这些异常立即离开清单。

`overdue` 说明原因之后从说明时刻重新计时。目标不可用区间也按新的起点裁剪：说明之前的区间不再计入，说明之后仍在持续的或新开始的区间继续扣除，累计达到时限后按依据变化机制重新提出；依据随之变为 `from:<说明时刻>`（REQ-reconcile-038、REQ-reconcile-083）。

## 错误与失败语义

错误的格式和状态码见[错误模型](../architecture.md#错误模型)。本模块的工具除了返回识别调用者和查找项目、条目的错误之外，还返回：

| 错误码 | 什么时候 | `detail` |
|---|---|---|
| `not-found` | `ids` 里有不存在的编号 | 哪些编号 |
| `not-dismissible` | `ids` 里有 `external-unreadable`、`rules-invalid` 或 `notification-shelved` | 哪些编号，以及恢复之后自动消失 |
| `invalid-argument` | `ids` 或 `reason` 为空 | 缺少的是哪一项 |

一次核对中途失败时，写事务没有提交，清单、通知和处理位置都不变，下一次核对重新计算。失败写进日志，不提出异常。向 git 查询失败只冻结用到它的那一项，其他核对和其他项目照常。

服务重启之后，清单、说明和发现的时刻都从数据库读出，已经通知过的不再通知。

## 并发与事务边界

- 定时核对和立即核对由同一个执行者逐次进行，不重叠。`external.Refresh`、查询提交和读取规则文件都在事务之外。立即核对之前的等待和 `external.Refresh` 也不占用执行者，一个项目的观察卡住时，其他项目照常核对。
- 应用的写事务包含清单的改动、`notify.Publish` 和处理位置的前移。崩溃之后要么全部生效，要么重新核对，不会重复通知。事务提交之后本模块不调用 `notify`：提交之后的信号由 `notify` 经变更日志的提交提示（`changelog.Log` 的 `Changed`）读出已经提交的通知得出，事务撤销的通知连同它的编号一起消失，不产生信号，见 [notify](design-notify.md)。
- 定时核对的处理位置保存在数据库里，用来决定哪些已结束的条目要核对次序。立即核对从服务启动时最大的 `Seq` 开始读取账的变化，位置只放在内存里；它处理过的变化，定时核对仍会看到。
- `reconcile.dismiss` 与应用先后执行。应用在写事务里重新读取清单，跳过判定之后才说明的异常，不会把刚说明的又提出来。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 规则文件的格式、校验和重新读取 | 已实现 | `internal/reconcile/rules`、`internal/reconcile/rulesfile.go` |
| 外部系统与账不一致的核对 | 已实现 | `internal/reconcile/judge_external.go`、`internal/reconcile/judge_issues.go`、`internal/reconcile/judge_refs.go`、`internal/reconcile/judge_commits.go` |
| 时限、次序和条件的核对 | 已实现 | `internal/reconcile/judge_flow.go`、`internal/reconcile/judge_timing.go`、`internal/reconcile/judge_order.go`、`internal/reconcile/gather.go` |
| 单元送审或结束时未结束工作项的核对 | 已实现 | `internal/reconcile/judge_unit_open_work_items.go`、`internal/reconcile/judge_flow.go`、`internal/reconcile/types.go` |
| 批准内容的核对 | 已实现 | `internal/reconcile/judge_change.go`、`internal/reconcile/gather.go`、`internal/reconcile/judge_flow.go`、`internal/reconcile/judge_order.go`、`internal/reconcile/list.go` |
| 自报内容的核对和质量 | 已实现 | `internal/reconcile/rules`、`internal/reconcile/judge_content.go`、`internal/reconcile/quality.go`、`internal/reconcile/content_position.go`、`internal/reconcile/list.go`、`internal/reconcile/service.go`、`internal/reconcile/content_fingerprint.go` |
| 读不到外部系统时的冻结和恢复 | 已实现 | `internal/reconcile/judge_shared.go`、`internal/reconcile/freeze.go` |
| 等待记录的核对 | 已实现 | `internal/reconcile/judge_waits.go`、`internal/reconcile/gather.go`、`internal/reconcile/judge_flow.go`、`internal/reconcile/service.go`、`internal/reconcile/list.go`、`internal/reconcile/current.go`、`internal/reconcile/check.go` |
| `History` 和 `Gaps` | 已实现 | `internal/reconcile/history.go` |
| 缺陷来源的核对和 `OriginConflicts` | 已实现 | `internal/reconcile/judge_origins.go`、`internal/reconcile/gather_origins.go`、`internal/reconcile/origin_conflicts.go`、`internal/reconcile/list.go`、`internal/reconcile/dismiss.go`、`internal/reconcile/migrations/sqlite/0002_anomaly_records.sql` |
| 规模上限的核对 | 已实现 | `internal/reconcile/judge_limits.go`、`internal/reconcile/limit_position.go`、`internal/reconcile/gather.go`、`internal/reconcile/check.go`、`internal/reconcile/runner.go` |
| 复查提示的核对 | 已实现 | `internal/reconcile/judge_advisory.go`、`internal/reconcile/judge_size_drift.go`、`internal/reconcile/judge_flow.go`、`internal/reconcile/gather.go`、`internal/reconcile/list.go`、`internal/reconcile/rules` |
| 异常的提出、合并、消失和说明原因 | 已实现 | `internal/reconcile/list.go`、`internal/reconcile/notice.go`、`internal/reconcile/dismiss.go` |
| `reconcile.list` 和 `reconcile.dismiss` | 已实现 | `internal/reconcile/tools.go` |
| 通知处理器搁置变化的异常（`notification-shelved`） | 已实现 | `internal/reconcile/shelved.go`、`internal/reconcile/check.go`、`internal/reconcile/list.go`、`internal/reconcile/dismiss.go` |
| `Closed`（`notify.AnomalyStates` 的实现） | 已实现 | `internal/reconcile/closed.go`、`internal/reconcile/types.go` |

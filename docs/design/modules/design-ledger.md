# ledger 模块

`ledger` 保存[账](../../glossary.md)：条目、依赖、事件、决策、待定事项和统计信息。它在 [session](design-session.md) 和 [external](design-external.md) 之上，[notify](design-notify.md)、[reconcile](design-reconcile.md) 和 [dashboard](design-dashboard.md) 都从它读取。它登记已经发生的事，由此推导当前状态和依赖是否满足；它不判断流程对不对，不通知会话，也不改动 GitHub 和 git。心智模型是：事件记的是发生过的事，其余的都由事件算出来。

首次阅读先看核心概念、职责和走查，再看“核心算法与流程”。“外部接口契约”“核心数据结构”和“错误与失败语义”供查阅。

## 核心概念

条目的当前状态、是否已结束、依赖是否满足都不保存，每次查询时按次序读一遍事件得出。事件的次序由 `position` 决定，不由时间决定，所以漏掉的事可以补进正确的位置，推导的结果随之正确。

每次写入都在同一个事务里比较前后的推导结果，把通知和对账关心的变化追加到 `ledger_changes`。变化在写入时就已确定，上层按次序读取，不需要自己从事件重新推导，服务重启也不会漏掉。

## 职责

- 登记任务、单元和工作项，连同它们的依赖，检查三层关系。
- 登记事件，由服务填写时间和登记人；只拒绝不可能属实的内容，违反流程的照样登记。
- 按写明的次序放置补登的事，识别重复的登记。
- 删除登记错的事，使推导的结果与没有登记过它时相同，并保留删除的记录。
- 推导条目的当前状态、是否已结束、依赖是否满足、正被哪一步的依赖挡住。
- 登记决策、待定事项和待定事项的结果。
- 观察到登记过的合并段进入目标分支时登记落地，写入 CI 的耗时（[ADR-landing-from-target](../../adr/adr-landing-from-target.md)）。
- 在登记事件时写入各段用时，计算平时用时。
- 把条目编号和 issue 的写法换成条目。
- 追加账的变化，供 `notify` 和 `reconcile` 按次序读取。

### 非职责

- 判断事件的次序、时限和 issue 的状态是否符合流程，由 [reconcile](design-reconcile.md) 照规则文件核对。
- 决定变化通知谁，由 [notify](design-notify.md) 负责。
- 认出调用者，由 [session](design-session.md) 负责。
- 读取 GitHub 和执行 git，由 [external](design-external.md) 负责。
- 提示会话下一步该做什么（REQ-ledger-041）。
- 记录会话之间的提问和答复、issue 的打开和关闭、分支和 worktree 的清理、CI 的结果。

## 外部接口契约

### 条目的写法

参数里凡是要写条目的地方，都接受下面三种写法（REQ-ledger-038）。类型是字符串，编号写成 `"12"`。

| 写法 | 指什么 | 找不到时 |
|---|---|---|
| `12` | 条目编号，与项目无关 | `not-found` |
| `#41` | 参数 `project` 所指项目的 issue，没有写时是会话的默认项目 | `not-recorded`（REQ-ledger-040） |
| `example/app#41` | 写明项目的 issue，不看会话的默认项目 | 项目没有登记是 `unknown-project`，issue 没有登记是 `not-recorded` |

`project` 参数只用来解释 `#41` 和给没有条目的登记指定项目。同时写了条目和 `project`，而条目不属于它的，返回 `invalid-argument`。

返回内容里的条目写成 `{id, kind, title, issue, status}`，`issue` 总是带项目，例如 `example/app#41`，没有 issue 时为空；`status` 是状态的显示名，见“状态一览”。会话显示为当前的名字，服务自己登记的显示为“service”。

### 工具的约定

- 每个工具都要求调用者已经登记。登记属于条目的内容时，项目就是条目的项目；没有写条目的，项目由 `session.ProjectOf` 得出。
- `POST` 的参数放在请求体里，作为 MCP 工具调用时放在 `body` 对象里。`GET` 的参数在顶层。
- 一次调用全部生效或者全部不生效。重复调用返回原来的内容，所以超时之后可以重试。
- 写了这种事件或条目用不到的参数，返回 `invalid-argument`，不忽略，否则会话会以为已经登记。

### `ledger.create`

`POST /api/v1/ledger/create`，一次登记一批条目和依赖（REQ-ledger-003）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project` | 否 | 项目，缺省是会话的默认项目。一批条目属于同一个项目 |
| `items[].kind` | 是 | `task`、`unit` 或 `work-item`（REQ-ledger-001） |
| `items[].title` | 是 | 标题 |
| `items[].parent` | 工作项必填 | 上级条目 |
| `items[].issue` | 否 | issue 的编号，整数。工作项不能写 |
| `items[].depends_on[]` | 否 | 依赖，见下表。只有单元和工作项能写 |

| 依赖的字段 | 含义 |
|---|---|
| `on` | 等哪个条目，可以是任何一层，也可以属于其他项目 |
| `until` | 等到发生什么事，取值见下 |
| `blocks` | 限制哪一步：`start` 是开工，`board` 是上车，`board` 只用于单元 |
| `reason` | 为什么要等 |

四个字段都必填（REQ-ledger-023）。`until` 必须用于被等的那种条目：

| 被等的条目 | `until` 的取值 |
|---|---|
| 任务 | `completed` |
| 单元 | `started`、`submitted`、`approved`、`boarded`、`landed`、`completed` |
| 工作项 | `started`、`completed` |

规则：

- 工作项的上级是单元，单元的上级是任务或者没有，任务没有上级，上下级属于同一个项目。不符合的返回 `invalid-argument`（REQ-ledger-002）。
- 任务和单元的 owner 是调用者（REQ-ledger-004）。工作项不保存 owner 和 assignee，读取时用所属单元的（REQ-ledger-006）。
- 每个条目同时得到一条 `created` 事件（REQ-ledger-010）。
- 任务没有开工和上车，依赖限制不了它的任何一步，所以等待的一方只能是单元或工作项（REQ-ledger-042）。给任务写了依赖的，返回 `invalid-argument`，`detail` 写明是哪个条目，以及依赖要写在它的单元上。任务可以是被等的一方。
- `parent` 和 `on` 可以写同一批里另一个条目的 issue 号，与它们在数组里的先后无关。
- 同一批里有两项的 `kind`、`title` 和上级都相同，而且都没有 issue 的，返回 `invalid-argument`，不合成一个。
- issue 已经对应另一个条目时返回 `issue-taken`，`detail` 写明是哪个条目，不论它有没有结束（REQ-ledger-039）。issue 在 GitHub 上是否存在不检查。

返回 `{items: [...]}`，次序与输入相同。每一项除了条目本身，还有 `duplicate`，为真表示返回的是原来的条目，没有新建，这次写的依赖也没有登记。给原来的条目加依赖用 `ledger.update`。

### `ledger.update`

`POST /api/v1/ledger/update`，修改条目的信息、依赖和 owner，不产生事件（REQ-ledger-007）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `item` | 是 | 条目 |
| `title` | 否 | 新标题 |
| `issue` | 否 | 新的 issue 编号，`0` 表示去掉。工作项不能写 |
| `parent` | 否 | 新的上级，单元写空字符串表示去掉上级。三层关系照样检查 |
| `owner` | 否 | 新的 owner，写会话名。工作项不能写 |
| `add_dependencies[]` | 否 | 加上的依赖，字段与 `depends_on` 相同 |
| `remove_dependencies[]` | 否 | 去掉的依赖：`on` 必填，`until` 和 `blocks` 可以不写，不写就匹配全部 |

加上的依赖按 `ledger.create` 的规则检查，任务同样不能加。改一条依赖，是在同一次调用里去掉旧的、加上新的。`on`、`until` 和 `blocks` 都相同的依赖只存一条，再次加上只更新理由。去掉不存在的依赖不算错误。assignee 只能由 `dispatched` 改变。

返回更新后的条目，字段与 `ledger.show` 列表里的一项相同。内容没有变化时不追加变化记录。

### `ledger.record`

`POST /api/v1/ledger/record`，给一个或几个条目登记同一件事（REQ-ledger-011）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `items[]` | 是 | 条目，重复的只算一次 |
| `event` | 是 | 事件，见下表，`created` 除外 |
| `assignee` | 见下表 | 派给哪个会话，写会话名 |
| `commit` | 见下表 | 提交，可以写缩写 |
| `base` | 见下表 | 基点，可以写缩写。上车时是提交给 merge-train 时写的 `base`，落地时是这次合并之前目标分支的末端 |
| `branch` | 见下表 | 分支名 |
| `note` | 见下表 | 说明或原因，任何事件都可以写 |
| `metrics[]` | 否 | 服务看不到的统计信息，`{name, value}`（REQ-ledger-032） |
| `before` | 否 | 补登时写，它发生在哪件事之前，填事件编号（REQ-ledger-016） |

带 `before` 或 `metrics` 时，`items` 只能有一个。

下表是全部事件（REQ-ledger-008）：

| 事件 | 用于 | 必填 | 还可以写 | 同时改变 |
|---|---|---|---|---|
| `created` | 全部 | 由 `ledger.create` 登记 | — | — |
| `dispatched` | 单元 | `assignee` | — | 条目的 assignee（REQ-ledger-005） |
| `replanned` | 单元 | `note` | — | — |
| `started` | 单元、工作项 | — | `branch` | 写了分支时，条目的工作分支（REQ-ledger-026） |
| `submitted` | 单元 | `commit` 或 `note` | — | — |
| `returned` | 单元 | `note` | `commit` | — |
| `approved` | 单元 | — | `commit` | — |
| `boarded` | 单元 | `branch`、`commit`、`base` | — | 合并段包含的提交 |
| `unboarded` | 单元 | `note` | — | — |
| `landed` | 单元 | `commit` | `base` | 写了 `base` 时，这次落地包含的提交 |
| `completed` | 全部 | — | — | — |
| `withdrawn` | 全部 | `note` | — | — |
| `reopened` | 全部 | `note` | — | — |

没有提交的单元送审时不写提交，用 `note` 写明做了什么。单元的 `completed` 是给没有提交的单元用的，服务不检查单元有没有提交。

校验只拒绝不可能属实的内容（REQ-ledger-013）：

| 检查 | 返回 |
|---|---|
| 条目不存在，issue 没有登记 | `not-found`、`not-recorded` |
| 事件不用于这种条目 | `event-not-applicable`，`detail` 写明它用于哪些条目（REQ-ledger-009） |
| assignee 不是登记过的会话 | `unknown-session` |
| `commit` 或 `base` 在全部克隆和远端都找不到 | `commit-not-found` |
| `base` 就是 `commit`，或者不是它的祖先 | `invalid-argument` |
| `before` 不是这个条目的事件 | `not-found` |
| `before` 指的是 `created` | `invalid-argument` |

以下情况照样登记（REQ-ledger-014）：次序不对，依赖没有满足，条目已经结束，分支不存在，落地的提交不在目标分支上。这些情况由对账提出。外部系统读不到、无法确定提交是否存在的，也照样登记。

提交存完整的编号。读不到外部系统而没能补全的，照原样保存，比较两个提交时按前缀判断。

会话上报的统计信息，名字只能用小写字母、数字和连字符，不能是 `target-ci`；值是不小于零的数。token 用量的名字固定为 `tokens`。

返回 `{records: [{item, event, event_id, at, duplicate}]}`，次序与 `items` 相同。`duplicate` 为真表示返回的是原来那条，没有新增。

### `ledger.delete`

`POST /api/v1/ledger/delete`，删除登记错的一件事（REQ-ledger-044）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `event` | 是 | 事件编号，任何一件都可以，不限于最近的 |
| `reason` | 是 | 为什么删除，不能为空 |

删除之后，条目的当前状态、负责人、工作分支和统计信息，以及依赖是否满足，都与没有登记过这件事时相同。事件本身仍能用 `ledger.show` 查到，标明谁在什么时候、为什么删除（REQ-ledger-045）。内容写错的，先删除，再用 `ledger.record` 登记正确的；后面已经有别的事的，用 `before` 放回原来的位置。

| 检查 | 返回 |
|---|---|
| 事件不存在 | `not-found` |
| 事件是 `created`，或者是服务登记的 `landed`（REQ-ledger-046） | `invalid-argument` |

条目建错了用 `withdrawn`。服务登记的落地不能删除，因为合并段还在目标分支上，删除之后会再次登记。

返回 `{item, duplicate}`，`item` 是条目和它现在的状态。已经删除的再次删除，`duplicate` 为真，不改变原来的原因，所以超时之后可以重试。任何登记过的会话都可以删除，不限于登记它的会话。

### `ledger.decide`

`POST /api/v1/ledger/decide`，登记会话自己作的决定（REQ-ledger-027）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project`、`item` | 否 | 属于哪个条目，或者只属于项目 |
| `question` | 是 | 决定的是什么问题 |
| `options[]` | 是 | 有哪些选项，至少一个 |
| `choice` | 是 | 选了哪个 |
| `reason` | 是 | 理由 |
| `undo` | 是 | 怎样撤销 |

返回 `{id}`。

### `ledger.raise`

`POST /api/v1/ledger/raise`，提出待定事项（REQ-ledger-028）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project`、`item` | 否 | 属于哪个条目，或者只属于项目 |
| `kind` | 是 | `decision` 是要用户决定，`blocker` 是只有用户能解决 |
| `question` | 是 | 要决定或解决什么 |
| `context` | 是 | 背景 |
| `options[]` | 否 | 选项 |
| `recommendation` | 否 | 建议 |

返回 `{id}`。

### `ledger.resolve`

`POST /api/v1/ledger/resolve`，登记待定事项的结果（REQ-ledger-029）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `pending` | 是 | 待定事项的编号 |
| `resolution` | 是 | 用户的答复，或者怎样解决的 |

返回 `{id, resolved_at}`。任何登记过的会话都可以登记结果。已有相同的结果时返回原来的；已有另一个结果时返回 `already-resolved`，`detail` 写明已有的结果。用户的答复只保存在待定事项里，不另记决策。

### `ledger.show`

`GET /api/v1/ledger/show`，参数是 `item` 和 `project`，都可以不写。

不写 `item` 时返回 `{project, items, pendings, decisions, other_projects}`，前四项只含这一个项目的：

- `items` 是项目里全部未结束的条目（REQ-ledger-035）。
- `pendings` 是项目里全部没有结果的待定事项，包括属于条目的，以及最近 30 天有了结果的、不属于任何条目的（REQ-ledger-043）。每一项是 `{id, item, kind, question, context, options, recommendation, by, at, resolution, resolved_by, resolved_at}`，没有条目时 `item` 为空，没有结果时最后三个字段为空。
- `decisions` 是最近 30 天的、不属于任何条目的决策，每一项是 `{id, question, options, choice, reason, undo, by, at}`。
- `other_projects` 是调用者作为 owner 或 assignee 有条目的其他项目，每一项是 `{project, open}`，`open` 是其中由它负责、没有结束的条目个数，没有这样的项目时是空列表。会话恢复或清空上下文之后，靠它知道还要查哪些项目。条目都已结束的项目也列出，因为仍可能有发给它的异常，例如 issue 没有关。

`items` 的每一项除了条目本身，还有：

| 字段 | 含义 |
|---|---|
| `parent` | 上级的条目编号 |
| `owner`、`assignee` | 会话名，工作项的取自所属单元 |
| `branch` | 工作分支 |
| `status_at` | 当前状态从什么时候开始 |
| `blocked` | 正被依赖挡住的是哪一步、从什么时候开始，没有挡住时为空 |

写了 `item` 时返回这个条目的全部记录（REQ-ledger-036）：

| 字段 | 内容 |
|---|---|
| `item` | 与列表里的一项相同 |
| `parent` | 上级条目 |
| `children`、`summary` | 下一层的全部条目和汇总的文字（REQ-ledger-022、REQ-ledger-037） |
| `dependencies[]` | `{on, until, blocks, reason, met, never_met}`，`on` 是条目（REQ-ledger-024） |
| `start_met`、`board_met` | 限制开工、限制上车的依赖是否全部满足 |
| `dependents[]` | 在等这个条目的条目，`{item, until, blocks, met}` |
| `events[]` | 按次序排列，`{id, at, by, event, commit, base, branch, assignee, note, backfilled, deleted}`。`deleted` 在删除过的事件上是 `{at, by, reason}`，其余为空 |
| `decisions[]`、`pendings[]`、`metrics[]` | 这个条目的决策、待定事项和统计信息 |

`summary` 先写下一层条目的总数，再按已落地、已完成、已撤回的次序写不为零的个数，例如“5 units, 3 landed”。任务没有“In progress”这个状态，工作进展由 `summary` 和各单元的状态表示。

### 进程内接口

下面列出对其他模块提供的方法。读取的方法都在调用方的事务里执行，推导结果因此与同一事务里读到的其他内容是同一时刻的。`ResolveItem` 的 `ctx` 只用来得出调用者，不访问外部系统。

```go
type Item struct {
    ID, Parent      ItemID // 没有上级时 Parent 为零
    Project         ProjectID
    Kind            Kind
    Title           string
    Issue           int    // 没有 issue 时为零
    Branch          string
    Owner, Assignee SessionID // 没有时为零，工作项的已经换成所属单元的
    Status          Event     // 最近一件改变状态的事
    StatusAt        time.Time
    StepStartedAt   time.Time // 当前这一步开始计时的时刻
    Ended           bool
    EndedAt         time.Time
    Dispatched      bool // 单元在上次建立或重新开始之后派发过，工作项取所属单元的
}

type EventRecord struct {
    ID                            EventID
    Item                          ItemID
    At                            time.Time
    By                            SessionID // 为零表示服务登记
    Event                         Event
    Commit, Base, Branch, Note    string
    Assignee                      SessionID
    Backfilled                    bool
    ChangesStatus                 bool
    StartMet, BoardMet, ChildrenEnded *bool // 登记时的条件，不适用或补登的为空
}

type Dependency struct {
    On            ItemID
    Until         Event
    Blocks        Step
    Reason        string
    Met, NeverMet bool
}

type Blocking struct {
    Step         Step
    Dependencies []Dependency // 没有满足的
    Since        time.Time
}
```

| 方法 | 结果 |
|---|---|
| `ResolveItem(ctx, tx, ref, project string) (Item, error)` | 按“条目的写法”找到条目，其他模块的工具也用它 |
| `Get(tx, ItemID)`、`ByIssue(tx, ProjectID, number)` | 一个条目 |
| `List(tx, Filter)` | 条目列表，`Filter` 有 `Project`、`Kinds`、`Parent`、`Ended *bool`、`EndedSince`、`Owner` 和 `Assignee`，按编号排列 |
| `Summary(tx, ItemID) string` | `ledger.show` 里的汇总文字 |
| `Events(tx, ItemID) []EventRecord` | 全部事件，按次序，不含删除的 |
| `EventsSince(tx, ProjectID, []Event, since) []EventRecord` | 项目里 `since` 之后登记的几种事件，例如用来统计退回次数 |
| `Dependencies(tx, ItemID) []Dependency` | 全部依赖和是否满足 |
| `StepMet(tx, ItemID, Step) bool` | 限制这一步的依赖是否全部满足，没有依赖也算满足 |
| `ChildrenEnded(tx, ItemID) bool` | 任务的单元是否全部结束，没有单元也算 |
| `Blocked(tx, ItemID) *Blocking` | 正被哪一步的依赖挡住，没有就为空 |
| `BlockedSpans(tx, ItemID, Step, since) []Span`、`PendingSpans(tx, ItemID, since) []Span` | 从 `since` 起，这一步被依赖挡住、条目有待定事项没有结果的时段，`Span` 是 `{From, To}`，`To` 为空表示还没有结束；按时间排列，互不重叠 |
| `Pendings(tx, Filter)`、`Decisions(tx, Filter)`、`Metrics(tx, Filter)` | 待定事项、决策和统计信息，可以按项目、条目和时间筛选，统计信息另可以按名字，待定事项另可以只取没有结果的 |
| `AddDecision(tx, Decision) (DecisionID, error)` | 登记决策，供 `reconcile` 在自己的事务里记入说明的原因，不判断重复 |
| `Owners(tx, ProjectID) []SessionID` | 项目全部条目的 owner，去掉重复的，包括已结束的条目 |
| `Usual(tx, ProjectID, Kind, from Event, to []Event) (median, count)` | 平时用时和记录的次数。`to` 为空时取离开 `from` 的全部用时，不含撤回 |
| `UsualCI(tx, ProjectID) (median, count)` | 目标分支 CI 的平时用时 |
| `RegisteredBranches(tx, ProjectID)` | 登记过的分支 `{Item, Event, Branch, Use}`，`Use` 取 `work` 或 `segment`，前者来自开工，后者来自上车 |
| `UnitOf(tx, ProjectID, commit) (ItemID, bool)` | 目标分支上的提交属于哪个单元 |
| `LastRecorded(tx, SessionID) time.Time` | 会话最近一次登记或修改账的时刻 |
| `SameCommit(a, b string) bool` | 两个提交是否相同，允许其中一个是缩写 |
| `Changes(tx, after, limit)`、`Subscribe()` | 账的变化，见下一节 |

记录次数够不够由调用方判断。`Usual` 和 `UsualCI` 用项目的全部记录，不限时间。

### 账的变化

`Changes` 返回 `{Seq, Project, Item, Kind, Ref, At, By, Data}`，按 `Seq` 从小到大。`By` 为零表示服务。`Subscribe` 返回的通道只唤醒，可能合并或丢失，读取方以自己保存的 `Seq` 为准。

| `Kind` | 什么时候追加 | `Item` | `Ref` | `Data` |
|---|---|---|---|---|
| `event` | 登记一件事，包括 `created` 和补登的 | 这个条目 | 事件编号 | `{event, backfilled}` |
| `event-deleted` | 删除一件事 | 这个条目 | 事件编号 | `{event}` |
| `dependency-met`、`dependency-unmet` | 条目某一步的依赖变为全部满足，或者不再全部满足 | 等待的条目 | — | `{step, caused_by_item, caused_by_event, deleted}` |
| `children-ended` | 任务的单元由没有全部结束变为全部结束 | 任务 | — | — |
| `pending-raised`、`pending-resolved` | 提出待定事项，登记结果 | 所属的条目，可以为空 | 待定事项编号 | — |
| `item-updated` | 修改了条目 | 这个条目 | — | `{fields}`，改了依赖时含 `dependencies` |

依赖因为 `ledger.update` 而变化时，`caused_by_item` 是条目自己，`caused_by_event` 为空。因为删除而变化时，`caused_by_event` 是删除的那件事，`deleted` 为真。同一次调用追加的次序是：先是各条目的 `event`、`event-deleted` 或 `item-updated`，再是依赖的变化，最后是 `children-ended`。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [session](design-session.md) | 识别调用者，得出项目，编号与名字互换 | 只依赖下层，符合[架构不变量](../architecture.md#架构不变量) |
| [external](design-external.md) | 查找项目，查提交，读外部变化 | 访问 git 的方法在事务之外调用 |
| `internal/clock` | 登记的时刻 | 测试时换成可控的时钟 |
| speed（[REF-speed](../../references.md)） | 声明工具，访问数据库，后台任务的启动和停止 | 写事务开始时就取得写锁 |
| merge-train（[REF-merge-train](../../references.md)） | 合并段由它落地 | 运行时不调用它，只依靠它用快进方式更新目标分支、提交编号不变 |

## UML 图

### 实体关系

```mermaid
erDiagram
    items ||--o{ events : "发生的事"
    items ||--o{ dependencies : "等待和被等的"
    items |o--o{ decisions : "可以没有条目"
    items |o--o{ pending : "可以没有条目"
    items |o--o{ metrics : "可以没有条目"
    events ||--o{ segment_commits : "合并段或落地的提交"
    sessions |o--o{ items : "owner、assignee"
    sessions |o--o{ events : "登记人"
```

三层条目放在同一张表里，`parent` 指向上级，依赖、事件和统计信息可以指向任何一层。`decisions`、`pending` 和 `metrics` 可以不属于任何条目，所以另存项目。一条依赖指向两个条目，等待的一方和被等的一方。`sessions` 属于 `session` 模块，这里只保存它的编号。

### 单元的状态

图中是单元通常经过的次序。服务不检查这个次序，任何事件都可以在任何状态下登记。

```mermaid
stateDiagram-v2
    [*] --> created
    created --> dispatched
    dispatched --> started
    started --> submitted
    submitted --> returned
    submitted --> approved
    returned --> started
    approved --> returned
    approved --> boarded
    approved --> completed
    boarded --> landed
    boarded --> unboarded
    unboarded --> started
    unboarded --> boarded
    landed --> reopened
    completed --> reopened
    withdrawn --> reopened
    reopened --> dispatched
```

没有画出的有：任何没有结束的状态都可以撤回；送审和批准之后 engineer 自己要返工的，直接再次开工；`replanned` 和再次派发不改变状态。

### 登记上车到落地

```mermaid
sequenceDiagram
    participant E as engineer-1
    participant L as ledger
    participant X as external
    participant W as 落地登记
    E->>L: ledger.record，boarded，分支、末端提交和基点
    L->>X: ResolveCommit，SegmentCommits
    L->>L: 写事务：事件、合并段的提交、用时、变化
    L-->>E: 登记的结果
    L-->>W: 唤醒
    W->>X: OnTarget，合并段末端
    X-->>W: 还不在目标分支上
    X-->>W: 目标分支移动之后唤醒
    W->>X: OnTarget，合并段末端
    X-->>W: 在目标分支上
    W->>L: 写事务：确认上车之后没有下车和落地，登记 landed、用时、变化
```

登记之后立即判断一次，是因为补登上车时合并段可能已经落地，目标分支不会再因为它移动。

## 核心数据结构

### 数据表

| 表 | 字段 | 约束 |
|---|---|---|
| `items` | `id`、`project_id`、`kind`、`parent`、`title`、`issue`、`branch`、`owner`、`assignee`、`ended_start_met`、`ended_board_met`、`ended_children_ended` | `(project_id, issue)` 在 `issue` 不为空时唯一 |
| `dependencies` | `item_id`、`depends_on`、`until`、`blocks`、`reason` | 前四个字段一起唯一 |
| `events` | `id`、`item_id`、`position`、`at`、`by`、`event`、`commit`、`base`、`branch`、`assignee`、`note`、`backfilled`、`start_met`、`board_met`、`children_ended`、`deleted_at`、`deleted_by`、`delete_reason` | `(item_id, position)` 唯一 |
| `decisions` | `id`、`project_id`、`item_id`、`at`、`by`、`question`、`options`、`choice`、`reason`、`undo` | — |
| `pending` | `id`、`project_id`、`item_id`、`kind`、`question`、`context`、`options`、`recommendation`、`raised_at`、`raised_by`、`resolution`、`resolved_at`、`resolved_by` | — |
| `metrics` | `project_id`、`item_id`、`event_id`、`name`、`value`、`at` | `event_id` 只在随事件上报时有 |
| `segment_commits` | `event_id`、`commit` | 两个字段一起唯一 |
| `ledger_changes` | `seq`、`project_id`、`item_id`、`kind`、`ref`、`at`、`by`、`data` | 长期保留 |
| `ledger_positions` | 处理外部变化的位置 | 与处理的结果同事务更新 |

- `items` 的 `branch` 和 `assignee` 是事件的副本，各取按次序最近的一条：`branch` 取写了分支的 `started`，`assignee` 取 `dispatched`。补登较早的派发或开工不会覆盖较新的。
- 事件登记之后内容不变。删除只写上时刻、会话和原因，不抹掉这一行，也不改变其他事件的 `position`。除了 `ledger.show` 的 `events[]`，全部推导和读取都跳过删除的事件，本文其余各处说的事件也不含它们。条目没有删除的接口。补登时只有 `position` 会改变。
- `start_met` 只写在 `started` 上，`board_met` 只写在 `boarded` 上，`children_ended` 只写在任务的 `completed` 上，是登记那一刻的推导结果，供对账核对条件，工具不返回。补登的为空，因为登记时的条件不是事情发生时的条件。
- `items` 的 `ended_start_met`、`ended_board_met` 和 `ended_children_ended` 记条目由没有结束变为已结束时，写入之前的开工依赖、上车依赖和任务单元是否全部结束；条目恢复为没有结束时清空，只供比较变化使用。
- `decisions`、`pending` 和条目一样长期保留，供事后审计。

### 状态一览

| 状态 | 一句话含义 | 当前动作 | 直觉画面 |
|---|---|---|---|
| Created | 条目记进了账，`created` | architect 在写计划，或者在等依赖 | 便签贴上了墙，还没有人领 |
| Dispatched | 交给了一个 engineer，`dispatched` | engineer 在读计划，或者在等依赖 | 便签写上了名字 |
| In progress | 正在实施或返工，`started` | engineer 在工作分支上改动 | 工位上亮着灯 |
| Submitted | 一个提交等着评审，`submitted` | architect 在评审 | 稿子放在审稿人桌上 |
| Returned | 要求修改，还没有人动，`returned` | engineer 还没有开始返工 | 稿子带着批注退了回来 |
| Approved | 内容得到认可，`approved` | engineer 在构建合并段，或者在等依赖 | 拿到了车票，在站台上 |
| Boarded | 合并段在合并列车上，`boarded` | 合并列车在检查，服务在观察目标分支 | 车已经开动 |
| Unboarded | 没有落地就离开了合并列车，`unboarded` | engineer 在判断返工还是重新上车 | 中途下了车，行李还在手里 |
| Landed | 提交进入了目标分支，`landed` | engineer 在清理分支和 issue | 到站，货已入库 |
| Completed | 不经落地做完了，`completed` | 登记的会话已经做完清理 | 便签划掉了 |
| Withdrawn | 不做了，`withdrawn` | engineer 在停下并清理 | 便签揭了下来 |
| Reopened | 结束之后又要继续做，`reopened` | architect 在修改计划，等重新派发 | 揭下的便签又贴了回去 |

已落地、已完成和已撤回的条目算已结束，其余都算未结束（REQ-ledger-021）。“Returned”与“In progress”分开，能看出返工有没有开始（REQ-ledger-020）。

## 核心算法与流程

### 走查

单元 12 的依赖是等单元 11 落地才能上车。单元 12 已批准，engineer-1 忘了登记第二次送审。

| 发生了什么 | 单元 12 的事件，按次序 | 当前状态 | 同时写入 |
|---|---|---|---|
| 起点 | 1 建立、2 派发、3 开工、4 送审 C1、5 退回、6 开工、7 批准 C2 | 已批准 | 批准时写入用时 `started..approved` |
| 补登送审 C2，`before` 是批准那件事 | 1 至 6 不变、7 送审 C2、8 批准 C2 | 已批准 | 变化 `event`，标明是补登；不写用时 |
| architect-a 把单元派给 engineer-2 | 9 派发 | 已批准 | `items.assignee` 改为 engineer-2；`StepStartedAt` 改为派发的时刻 |
| 单元 11 落地，由服务登记 | 不变 | 已批准 | 单元 12 的变化 `dependency-met`，`step` 是 `board` |
| engineer-2 登记上车，末端是 S1 | 10 上车 | 已上车 | `board_met` 为真；合并段的提交；用时 `approved..boarded` |
| 同一个调用超时后重试 | 不变 | 已上车 | 返回第 10 件事，`duplicate` 为真 |
| 目标分支移动，S1 成为它的祖先 | 11 落地 S1，没有登记人 | 已落地 | 用时 `boarded..landed`，变化 `event` |

### 登记一件事

1. 检查参数，用 `session.Require` 得到登记人，把条目、会话名换成编号。
2. 在事务之外调用 `external.ResolveCommit` 补全 `commit` 和 `base`。结果是 `missing` 的拒绝，是 `unknown` 的照写。登记 `boarded` 的，或者登记 `landed` 而且写了 `base` 的，再算出它包含的提交。
3. 开写事务，重新读取条目和事件。是重复登记的，返回原来那条，附带的统计信息也不再写入。
4. 记下受影响的依赖和任务现在的推导结果。
5. 插入事件和登记时的条件，更新 `items` 的 `branch`、`assignee`，写入用时和会话上报的统计信息。
6. 重新推导，与第 4 步比较，追加变化。
7. 提交之后唤醒订阅者。登记了 `boarded` 的，另外唤醒落地登记。

`at` 取服务收到调用的时刻，登记人取自请求头（REQ-ledger-012）。几个条目一起登记时，第 4 步和第 6 步对整次调用只做一次，所以任务和它的单元一起撤回时，任务已经结束，不追加 `children-ended`（REQ-notice-005）。

### 次序和补登

`position` 在一个条目内从 1 开始连续编号。普通的登记排在最后。补登的事放在 `before` 指的那件事紧前面，它和后面的各加一。几件事先后以同一个 `before` 补登时，先登记的在前。

当前状态由次序得出，所以 `before` 那件事或它之后有改变状态的事时，补登不影响当前状态。之后只有计划变更或再次派发的，补登的就成为最近一件改变状态的事，当前状态随之更新。

补登的事照常参与依赖是否满足的推导，`at` 仍是登记的时刻，不是事情发生的时刻。

### 删除一件事

1. 检查参数和事件。已经删除的，直接返回。
2. 开写事务，记下受影响的依赖和任务现在的推导结果，与登记时相同。
3. 写上删除的时刻、会话和原因。删去它的 `segment_commits`，以及随它上报的统计信息。
4. 按剩下的事件重新得出 `items` 的 `branch` 和 `assignee`，重新计算这个条目的全部[用时](#用时)。
5. 重新推导，追加变化。删除使条目由已结束变为没有结束时，这个条目的“之前”用条目结束那一刻记下的开工依赖、上车依赖和任务单元是否全部结束，而不用第 2 步记下的结果；“之后”是删除之后的账。不一致的补上对应的依赖变化或 `children-ended`，一致的不补；补的变化记在恢复的那一刻，`blocked.since` 因此从这一刻算起，不往回推。其他条目仍与第 2 步记下的结果比较。
6. 提交之后唤醒订阅者和落地登记。

例如单元 13 已送审，误登记了批准，单元 14 等它批准才能开工。删除这件批准之后，单元 13 回到“Submitted”，单元 14 的依赖变为不满足，追加 `dependency-unmet`，负责单元 14 的会话收到通知。已经发出的通知不收回。

会话登记的落地也可以删除。最近一次上车之后因此没有了落地，而合并段确实在目标分支上的，落地登记随后补上正确的一件。

### 当前状态

当前状态是按次序最近的一件改变状态的事（REQ-ledger-018）。不改变状态的有两种（REQ-ledger-019）：

- `replanned`；
- 按次序，最近一次 `created` 或 `reopened` 之后已经有过 `dispatched`，再来的 `dispatched`。

`EventRecord.ChangesStatus` 给出这个判断的结果，对账核对前一件事时用它跳过，不重新判断（REQ-reconcile-028）。

`StepStartedAt` 取 `StatusAt` 和之后按次序最近一次再次派发中较晚的，换 engineer 之后当前这一步因此重新计时（REQ-reconcile-026）。工作项没有自己的派发，先取所属单元按次序最近一次再次派发，再与工作项的 `StatusAt` 比较。

一个条目的推导要读它的全部事件，时间与事件数成正比。列表从每个条目的末尾往回读到第一件改变状态的事为止，通常只读几条，所以在[性能与容量目标](../architecture.md#性能与容量目标)的规模上不需要保存当前状态。

### 依赖是否满足

一条依赖按下面的步骤判断（REQ-ledger-024）：

1. 在被等的条目的事件里，按次序找最近一次 `until` 写的事。没有就是不满足。
2. 这件事之后出现过 `returned`、`started`、`withdrawn` 或 `reopened` 的，不满足。
3. 其余都满足。上车、下车、落地、完成、计划变更和派发都不影响。

一步的依赖满足，是限制这一步的依赖全部满足，没有依赖也算。去掉或改掉一条依赖之后，按剩下的重新判断（REQ-ledger-025）。

`NeverMet` 表示被等的条目已经结束而依赖没有满足，例如等落地的单元撤回了，或者等落地的单元没有提交、直接完成了。被等的是工作项，它自己没有结束而所属单元已经结束的，也算不会满足，因为不会再有人推进它。对方重新开始，工作项的单元重新开始，或者补登了工作项的完成之后，重新判断。

### 变化的比较

一次写入只可能影响这些条目：被登记、修改或者删除了事件的条目自己，在等它们的条目，以及它们现在和原来的上级。写入前后各推导一次，按下列规则追加变化：

- 依赖按“条目加步骤”比较。由不满足变为满足追加 `dependency-met`，反过来追加 `dependency-unmet`。一步有几条依赖时，最后一条满足才算变为满足。
- 写入之后已经结束的条目、这次调用才建立的条目，不追加依赖的变化。没有结束的一直追加，不论它是否已经走过这一步，因为已经开工的单元也要知道依赖不再满足。一次写入使条目由已结束变为没有结束、而且不是因为登记了 `reopened` 时，这个条目的“之前”用结束那一刻记下的开工依赖、上车依赖和任务单元是否全部结束，与写入之后的账比较；不一致的补上对应的依赖变化或 `children-ended`，补的变化记在恢复的那一刻。重新开始（`reopened`）是新的一轮，照原来不补。先重新开始，再删掉重新开始和之前的结束事件时，也不补变化，条目回到原来那一轮。
- 任务没有结束、至少有一个单元，而且由没有全部结束变为全部结束的，追加 `children-ended`。撤回最后一个单元、把最后一个没有结束的单元移出任务，都会引起它。

### 被挡住的时段

`Blocked` 只看正要走的那一步：已建立、已派发、已退回和已重新开始的条目看开工，已批准和已下车的单元看上车，其余状态和任务没有被挡住。`Since` 取两个时刻中较晚的：这一步的依赖变为不满足的时刻，条目进入这一步的时刻。已建立到已派发、已重新开始到已派发是同一步，派发不使它重新算起。

`BlockedSpans` 不读事件，从 `ledger_changes` 反推：两次变化之间的状态，由后面那次变化的方向得出，变为满足之前是不满足，反之亦然；最后一次变化之后取现在的结果。调用方给出的 `since` 取条目最近一次建立或重新开始的时刻；结束期间算在原来的状态里，恢复时才变，补的变化记在恢复的那一刻，所以被挡住的起点从恢复的那一刻算起，不往回推。对账用这些时段暂停计时（REQ-reconcile-023）。

`PendingSpans` 由 `raised_at` 和 `resolved_at` 得出，同时有几个待定事项的合并成一段（REQ-reconcile-022）。只看这个条目自己的待定事项，不看上级的。

### 重复登记

会话在超时之后会重试，所以内容相同的登记返回原来那条（REQ-ledger-015）。“相同”按下表判断，没有列出的内容不参加比较：

| 登记的是 | 与什么比较 | 什么算相同 |
|---|---|---|
| 事件 | 从最近一件事往回，到第一件由会话登记的、改变状态的事为止，其中最近一件种类相同的事 | `commit`、`base`、`branch`、`assignee` 和 `note` 都相同 |
| 补登的事件 | 从 `before` 的前一件事往回，范围同上 | 同上 |
| 带 issue 的条目 | 有同一个 issue、没有结束的条目 | `kind`、`title` 和上级都相同。有一项不同，或者原来的条目已经结束，就是 `issue-taken` |
| 没有 issue 的条目 | 同一个项目里没有结束的条目 | `kind`、`title` 和上级都相同 |
| 决策 | 同一个会话登记的决策 | 全部内容相同 |
| 待定事项 | 同一个会话提出、还没有结果的待定事项 | 全部内容相同 |

- 事件只与最近一件同种类的比较。单元派给 engineer-1，换成 engineer-2，再换回 engineer-1，第三次派发与第二次不同，是新的一件事，不会因为与第一次相同而丢失。
- 往回查找时越过服务登记的落地。登记上车没有得到应答而服务随即登记了落地时，重试仍返回原来的上车，不会让单元变回已上车。
- 退回之后再次送审同一个提交，中间隔着改变状态的事，是新的一件事。
- 已有结果的待定事项不参加比较，同样的故障再次发生时得到新的一条。
- 已经结束的条目不参加比较。返工时再登记一个与已完成的工作项同名的，得到新的条目。
- 返回原来的条目时，不修改它，也不加上这次写的依赖，`duplicate` 为真。
- 删除过的事件不参加比较。删除之后再登记相同的内容，得到新的一件事。

### 依赖成环

加上依赖、改变上级或建立条目之后，检查没有结束的条目会不会互相等待。每个条目有开工和上车两个节点，按下面的规则连接：

- 上车要等自己开工。
- 工作项的开工连到所属单元的开工，因为工作项要等单元开工才会动。
- 限制某一步的依赖，从这一步连到对方的开工；`until` 是 `boarded` 或 `landed` 的，再连到对方的上车。
- 等任务完成，就是等它的每个单元，连到各单元的开工和上车。
- 单元要等自己的工作项完成才能送审。所以等单元的 `submitted`、`approved`、`boarded`、`landed` 或 `completed` 的，另外连到这个单元每个没有结束的工作项的开工；单元的上车也连到它们的开工。等 `started` 的不连。

条目依赖自己，或者图中有环，都返回 `dependency-cycle`，`detail` 列出环上的条目。按步骤判断而不是只按条目判断，是因为两个单元可以合理地互相等待：一个等对方批准之后开工，对方等它落地之后上车。已经结束的条目不再等别人，它的依赖不参加检查。重新开始一个条目使环成立的，不检查也不拒绝，它显示为被挡住，由等依赖的时限提出来。检查的时间与节点数和依赖数之和成正比。

### 登记落地

一个后台的执行者负责落地、CI 耗时和没有算出的合并段提交。它在启动时、被唤醒时和每分钟各运行一次：

1. 从 `ledger_positions` 的位置继续读取 `external.Changes`。遇到 `target-ci-finished`，而且 `attempt` 是第一次的，写入统计信息 `target-ci`，值是结束减去开始（REQ-ledger-031）。重跑的耗时不记，因为它只运行失败的部分。其他种类跳过。
2. 对每个登记过 `boarded` 的单元，按次序取最近一次 `boarded`。它之后没有 `unboarded` 和 `landed` 的，不论当前状态是什么，用它的提交调用 `external.OnTarget`。登记时没能补全的提交，先补全再查，仍然补不全的留到下一次。
3. 在目标分支上的，开写事务，重新检查最近一次 `boarded` 仍是那一次，而且它之后仍没有 `unboarded` 和 `landed`，再登记 `landed`：提交是合并段末端，没有登记人，用时和变化与会话登记时相同（REQ-ledger-033）。
4. 对 `boarded` 和写了 `base` 的 `landed`，还没有算出 `segment_commits` 的，重新计算。

没有下车就登记了退回、开工或撤回的，合并段仍可能落地。第 2 步不看当前状态，落地照样登记，单元变为“Landed”，次序不对由对账提出。

第 2 步每次检查全部符合条件的单元，不依赖是哪次移动引起的，所以服务停着期间的落地恢复之后也能认出（REQ-operations-017）。读不到外部系统时留到下一次。第 3 步的检查排除了这段时间里会话登记了下车或落地的情况。

压缩合并、变基合并和手工合并改变了提交，合并段末端不会出现在目标分支上，服务认不出来。会话查明之后用 `ledger.record` 登记 `landed`，写目标分支上的提交（REQ-ledger-034）。变基合并这类一次带来几个提交的，同时写 `base`。登记了下车的单元，之后才落地的也由会话登记。

### 合并段的提交

`segment_commits` 说明目标分支上的提交属于哪个单元，供 CI 失败时指出单元，供对账找出不属于任何单元的提交。登记 `boarded` 时调用 `external.SegmentCommits` 计算，结果是从末端可达、从 `base` 不可达的提交。排在前面的合并段漏了登记，或者有人直接推送到目标分支，那些提交都在 `base` 之前，不会算进这个单元。

会话登记 `landed` 时写了 `base` 的，同样计算，结果记在这件 `landed` 上，变基合并留下的几个新提交因此都属于这个单元。没有写 `base` 的不计算，这件事只说明登记的那一个提交属于这个单元，同一次合并带来的其他提交由对账提出。

算不出来的先不写，由后台的执行者补上。登记时读不到外部系统、没能检查 `base`，补算时确定它找不到或者不是末端的祖先的，只记末端一个提交。

`UnitOf` 先找登记的 `landed` 提交，再找 `segment_commits`。同一个单元有几份 `segment_commits` 的末端相同时，只用次序最后的那一份。基点都写对时，不同单元的合并段互不重叠；写错而重叠的，取登记较早的单元，删除写错的上车、重新登记之后归属随之正确。

### 用时

登记一件改变状态的事时，写入它与前一件改变状态的事之间的用时，名字是 `<前一件事>..<这件事>`，例如 `started..submitted`，单位是秒（REQ-ledger-030）。

- 两件事有一件是补登的，不写，因为登记的时刻不是发生的时刻（REQ-ledger-017）。补登也不改动已经写入的用时。
- 删除一件事之后，这个条目的用时按剩下的事件重新计算，所以它前后的两段合成一段。计算时每件事只看在它之前登记的事，后来补登的不去掉已有的用时，结果因此与没有登记过删除的那件事时相同。
- 不改变状态的事不写用时，也不把一段分成两段。开工之后换了 engineer，`started..submitted` 仍从第一次开工算到送审。
- 用时是两个时刻的差，不减去等依赖和待定事项的时间。
- 平时用时取中位数，记录是偶数条时取中间两条的平均值（REQ-dashboard-010）。

## 错误与失败语义

错误的格式和状态码见[错误模型](../architecture.md#错误模型)。识别调用者和项目的错误见 [session](design-session.md#错误与失败语义)，登记事件的校验见 `ledger.record`。其余如下：

| 错误码 | 什么时候 |
|---|---|
| `invalid-argument` | 缺少必填的参数，写了这种事件或条目用不到的参数，取值不在范围内，上下级不符合三层关系，给任务写了依赖，`until` 或 `blocks` 用在不适用的条目上，`base` 不是 `commit` 的祖先，同一批里有两项相同的条目，要删除的事件不能删除 |
| `issue-taken` | 建立或修改时，issue 已对应另一个条目，同一批里两个条目写了同一个 issue 也算 |
| `dependency-cycle` | 建立或修改之后会互相等待 |
| `not-found` | 条目、事件或待定事项的编号不存在 |
| `already-resolved` | 待定事项已经有另一个结果 |

- 失败的调用不留下任何内容。没有得到应答的，用同样的参数重试。
- 读不到 GitHub 和 git 时，登记和查询都照常，不返回 `external-unavailable`。落地的登记推迟到恢复之后。
- 执行者处理一条外部变化失败时，位置不前移，下一次重新处理。

## 并发与事务边界

- 登记、修改和落地登记各用一个写事务。条件在事务里重新检查，事务之外得到的只有提交是否存在和合并段包含哪些提交。
- 同一个条目的两次登记先后执行，次序由取得写锁的先后决定，不比较 `at`。`at` 早于前一件事时，用时记为零。
- 查询在只读事务里执行，一次返回的内容是同一时刻的。
- 落地登记只有一个执行者，不与自己并发。它与会话的登记并发时，以事务里重新检查的结果为准。
- `AddDecision` 和全部读取方法加入调用方的事务，不自行提交。`AddDecision` 不追加变化。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 条目、依赖和它们的工具 | 已实现 | `internal/ledger/items.go`、`internal/ledger/update.go`、`internal/ledger/refs.go` |
| 事件的登记、补登、删除和重复识别 | 已实现 | `internal/ledger/record.go`、`internal/ledger/delete.go`、`internal/ledger/write.go` |
| 当前状态、依赖和变化的推导 | 已实现 | `internal/ledger/derive_status.go`、`internal/ledger/derive_deps.go`、`internal/ledger/derive_diff.go`、`internal/ledger/queries.go` |
| 决策和待定事项 | 已实现 | `internal/ledger/decisions.go`、`internal/ledger/pendings.go` |
| 落地登记和合并段的提交 | 已实现 | `internal/ledger/landing.go`、`internal/ledger/landing_changes.go`、`internal/ledger/landing_check.go`、`internal/ledger/segments.go` |
| 用时和统计信息 | 已实现 | `internal/ledger/timing.go`、`internal/ledger/derive_diff.go`、`internal/ledger/write.go`、`internal/ledger/stats.go`、`internal/ledger/landing_changes.go` |

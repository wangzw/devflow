# ledger 模块

`ledger` 保存[账](../../glossary.md)：条目、依赖、事件、决策、待定事项、等待记录、agent 归属、[引入于](../../glossary.md)、[代码追溯](../../glossary.md)的结果和统计信息。它在 [session](design-session.md) 和 [external](design-external.md) 之上，[telemetry](design-telemetry.md)、[notify](design-notify.md)、[reconcile](design-reconcile.md)、[stats](design-stats.md) 和 [dashboard](design-dashboard.md) 都从它读取。它登记已经发生的事，由此推导当前状态和依赖是否满足；它不判断流程对不对，不通知会话，也不改动 GitHub 和 git。心智模型是：事件记的是发生过的事，其余的都由事件算出来。

首次阅读先看核心概念、职责和走查，再看“核心算法与流程”。“外部接口契约”“核心数据结构”和“错误与失败语义”供查阅。

## 核心概念

条目的当前状态、是否已结束、依赖是否满足都不保存，每次查询时按次序读一遍事件得出。事件的次序由 `position` 决定，不由时间决定，所以漏掉的事可以补进正确的位置，推导的结果随之正确。

事件里的内容分两种。种类、提交、分支和 assignee 决定推导的结果，写错了只能删除重新登记。[自报内容](../../glossary.md)说明这件事为什么做、什么时候做、做了多少，不影响当前状态和依赖，可以原地[更正](#ledgercorrect)，更正之前的内容保留。服务自己得出的改动规模和计划规模也挂在事件上。有了这些，一段时间里谁在什么时候、因为什么做了什么，都能从事件还原。

每次写入都在同一个事务里比较前后的推导结果，把通知和对账关心的变化追加到 `ledger_changes`。变化在写入时就已确定，上层按次序读取，不需要自己从事件重新推导，服务重启也不会漏掉。

## 职责

- 登记任务、单元和工作项，连同它们的依赖，检查三层关系。
- 登记事件，由服务填写时间和登记人；只拒绝不可能属实的内容，违反流程的照样登记。
- 按写明的次序放置补登的事，识别重复的登记。
- 删除登记错的事，使推导的结果与没有登记过它时相同，并保留删除的记录。
- 保存每件事的自报内容，更正时保留更正之前的。
- 推导条目的当前状态、是否已结束、依赖是否满足、正被哪一步的依赖挡住。
- 登记决策、待定事项和待定事项的结果。
- 记下服务提出的关于会话的问题：在调用方的事务里以服务的身份提出和结掉，同一个会话同时最多一条没有结果的（REQ-ledger-103、REQ-ledger-104）。
- 登记和结束会话的[等待记录](../../glossary.md)；条目开工、上车或结束时，在同一个事务里结束其中不再成立的。
- 登记和撤销 [agent 归属](../../glossary.md)，供 [telemetry](design-telemetry.md) 把 token 算到单元上，供 [reconcile](design-reconcile.md) 把 subagent 的 worktree 分支算到单元上。
- 登记和修改 [Bug 修复单元](../../glossary.md)的引入于；Bug 修复单元落地之后做一次代码追溯，把结果连同证据保存下来（REQ-ledger-088 至 REQ-ledger-097）。
- 观察到登记过的合并段进入目标分支时登记落地，写入 CI 的耗时（[ADR-landing-from-target](../../adr/adr-landing-from-target.md)）。
- 在登记事件时写入各段用时，计算平时用时。
- 送审和落地之后得出改动规模，派发和计划变更时得出计划规模并记下会话上报的计划指标，都记在这件事上。
- 异步保存 `submitted`、`approved` 和 `boarded` 事件的改动身份，作为可选的比较和审计能力，供对账在规则文件配置 `same-change` 时比较（REQ-ledger-098）。
- 把条目编号和 issue 的写法换成条目。
- 追加账的变化，供 `notify` 和 `reconcile` 按次序读取。

### 非职责

- 判断事件的次序、时限和 issue 的状态是否符合流程，由 [reconcile](design-reconcile.md) 照规则文件核对。
- 决定变化通知谁，由 [notify](design-notify.md) 负责。
- 认出调用者，由 [session](design-session.md) 负责。
- 读取 GitHub 和执行 git，由 [external](design-external.md) 负责。
- 提示会话下一步该做什么（REQ-ledger-041）。
- 推断缘由和起因（REQ-ledger-050）。服务只写自己确知的一种：它登记的落地由哪次上车引起（REQ-ledger-051）。
- 判断自报内容有没有漏写、前后是否一致，由 [reconcile](design-reconcile.md#自报内容) 负责。
- 判断两个事件的改动内容是否相同、是否按可选的 `same-change` 规则提出异常，由 [reconcile](design-reconcile.md) 按规则文件核对。随仓库规则不在上车时用改动身份要求合并段与批准相同。
- 判断开着的等待记录是否还成立、开得是否太久，由 [reconcile](design-reconcile.md#等待记录) 负责。
- 判断引入于是否登记、是否与代码追溯一致，由 [reconcile](design-reconcile.md#缺陷来源) 负责；按日期列出缺陷来源，由 [stats](design-stats.md#缺陷来源) 负责。
- 记录会话之间提问和答复的内容、issue 的打开和关闭、分支和 worktree 的清理、CI 的结果。要等答复的提问只有一条等待记录，写明谁在等谁、为什么。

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

### 账上文字的格式

会话经工具写进账的文字按字段分三类，由 `internal/mdtext` 按 CommonMark（[REF-commonmark](../../references.md)）解析并在写入之前校验，不合格的返回 `invalid-argument`，账不变（REQ-ledger-105，[ADR-ledger-text-markdown](../../adr/adr-ledger-text-markdown.md)）。上限只写在服务代码和工具字段的说明里，不进 `rules.yaml`；输入输出字段和类型不变，查询得到的仍是写入时的源文字。

| 类别 | 字段 |
|---|---|
| 块级字段 | 待定事项的 `context`、`recommendation`、`resolution`；决策的 `choice`、`reason`；事件的 `note` |
| 行内字段 | 待定事项和决策的 `question` 和每个选项；事件的 `reason`；等待的 `reason`；决策的 `undo`；更正的 `why`；[`reconcile.dismiss`](design-reconcile.md) 的说明原因 |
| 纯文本字段 | 条目标题 |

块级字段允许段落、无序和有序列表（嵌套最多两层）、一层引用块（用来照录用户的原话）、行内代码、缩进或围栏代码块、加粗和斜体、目标是 http 或 https 的链接和自动链接、原始 HTML。不允许标题、分隔线、图片、链接引用定义、目标不是 http 或 https 的链接和自动链接、嵌套的引用块、三层及以上的列表。行内字段只许一段、不含换行，只含行内元素：文本、行内代码、加粗和斜体、目标是 http 或 https 的链接和自动链接、原始 HTML；整段是一行 HTML 块的按一段文字接受。纯文本字段只许一行，不按 Markdown 解析，以 `1. `、`#` 开头或含反引号都照原样接受。

链接引用定义和目标不是 http 或 https 的链接（例如 `[x](docs/a.md)`、`<mailto:a@b.c>`）被拒绝；路径写成行内代码。

| 字段 | 上限 |
|---|---|
| 块级字段共同的结构上限 | 一段 400 字（引用块里的段落和 HTML 块同样按段计），一个列表项 300 字（只量它自己的段落，嵌套的列表另算），一个列表 10 项，一个代码块 400 字 |
| `context`、`note` | 总长 1,500 字 |
| `resolution`、`choice` | 总长 1,000 字 |
| 决策 `reason` | 总长 800 字 |
| `recommendation` | 总长 600 字 |
| 待定事项和决策的 `question`、事件 `reason`、等待 `reason`、决策 `undo` | 200 字 |
| 待定事项和决策的每个选项 | 120 字 |
| 更正的 `why` | 300 字 |
| `reconcile.dismiss` 的说明原因 | 400 字 |
| 条目标题 | 80 字 |

长度按 Unicode 字符数，量源文字。一段的长度是这个段落各行的字符数之和，不含换行，也不含引用块的 `> `、列表的缩进和标记。只有空白的值先按各工具原有的规则处理：必填的报缺字段，选填的当空，不进入 Markdown 校验。

错误说明以字段路径和冒号开头，写明哪一部分、超出多少或哪个元素不允许，同一种部分按全文次序编号并带起始行号，一个值有几处问题时只报第一处。例如 `context: paragraph 2 (line 5) is 512 characters, at most 400`、`context: heading (line 3) is not allowed`、`question: must be one line`。

渲染由同一个包负责，页面和回放用它把源文字转成 HTML，规则如下。

- 块级字段用 `RenderBlock`，行内字段用 `RenderInline`。两者不返回错误，任何源文字都能渲染，包括写入规则出现之前的旧数据；软换行输出 `<br>`。
- 输出只含 `p`、`br`、`ul`、`ol`、`li`、`blockquote`、`pre`、`code`、`strong`、`em` 和只带 `href` 的 `a`，不输出 `style`、`class`、`id` 和事件属性，其余文字按 HTML 转义。
- 原始 HTML 和 HTML 块照原样当文字输出，所以 `<base>..<head>` 这类占位显示出来而不会丢失。
- 只有目标是 http 或 https 的链接输出为 `a`，其他链接按源文字输出。旧数据里的标题输出为段落，分隔线和图片按源文字输出。

服务以自己的名义写的文字，例如离线会话的提问和异常说明决策，不经工具入口，不受上限约束。

### `ledger.create`

`POST /api/v1/ledger/create`，一次登记一批条目和依赖（REQ-ledger-003）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project` | 否 | 项目，缺省是会话的默认项目。一批条目属于同一个项目 |
| `reason`、`causes[]` | 否 | 这一批条目为什么建立，写进每个条目的 `created` 事件，写法与 [`ledger.record`](#ledgerrecord) 相同；`reason` 是行内字段，见[账上文字的格式](#账上文字的格式) |
| `items[].kind` | 是 | `task`、`unit` 或 `work-item`（REQ-ledger-001） |
| `items[].title` | 是 | 标题，纯文本字段，见[账上文字的格式](#账上文字的格式) |
| `items[].parent` | 工作项必填 | 上级条目 |
| `items[].issue` | 否 | issue 的编号，整数。工作项不能写 |
| `items[].depends_on[]` | 否 | 依赖，见下表。只有单元和工作项能写 |
| `items[].introduced_by` | 否 | [引入于](#引入于)，`{items[], unknown}`：`items[]` 是引入缺陷的单元，`unknown` 是未查明的原因，两者恰好写一个。只有单元能写 |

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
- `parent`、`on` 和 `introduced_by.items[]` 可以写同一批里另一个条目的 issue 号，与它们在数组里的先后无关。
- 同一批里有两项的 `kind`、`title` 和上级都相同，而且都没有 issue 的，返回 `invalid-argument`，不合成一个。
- issue 已经对应另一个条目时返回 `issue-taken`，`detail` 写明是哪个条目，不论它有没有结束（REQ-ledger-039）。issue 在 GitHub 上是否存在不检查。

返回 `{items: [...]}`，次序与输入相同。每一项除了条目本身，还有 `duplicate`，为真表示返回的是原来的条目，没有新建，这次写的依赖也没有登记。给原来的条目加依赖用 `ledger.update`。

### `ledger.update`

`POST /api/v1/ledger/update`，修改条目的信息、依赖和 owner，不产生事件（REQ-ledger-007）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `item` | 是 | 条目 |
| `title` | 否 | 新标题，纯文本字段，见[账上文字的格式](#账上文字的格式) |
| `issue` | 否 | 新的 issue 编号，`0` 表示去掉。工作项不能写 |
| `parent` | 否 | 新的上级，单元写空字符串表示去掉上级。三层关系照样检查 |
| `owner` | 否 | 新的 owner，写会话名。工作项不能写 |
| `add_dependencies[]` | 否 | 加上的依赖，字段与 `depends_on` 相同 |
| `remove_dependencies[]` | 否 | 去掉的依赖：`on` 必填，`until` 和 `blocks` 可以不写，不写就匹配全部 |
| `introduced_by` | 否 | 新的引入于，写法与 `ledger.create` 相同，整份替换。只有单元能写，不能去掉 |

加上的依赖按 `ledger.create` 的规则检查，任务同样不能加。改一条依赖，是在同一次调用里去掉旧的、加上新的。`on`、`until` 和 `blocks` 都相同的依赖只存一条，再次加上只更新理由。去掉不存在的依赖不算错误。assignee 只能由 `dispatched` 改变。

`owner` 写的会话已经[注销](../../glossary.md)的，返回 `invalid-state`，`detail` 写明它已经注销、移交给了哪个会话（又移交出去的写最后接手的会话，链末尾只注销的写现在没有会话接手，没有移交的写没有），什么都不写（REQ-ledger-101）。

返回更新后的条目，字段与 `ledger.show` 列表里的一项相同。内容没有变化时不追加变化记录。

### `ledger.record`

`POST /api/v1/ledger/record`，给一个或几个条目登记同一件事（REQ-ledger-011）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `items[]` | 是 | 条目，重复的只算一次 |
| `event` | 是 | 事件，见下表，`created` 除外 |
| `assignee` | 见下表 | 派给哪个会话，写会话名 |
| `commit` | 见下表 | 提交，可以写缩写 |
| `base` | 见下表 | 基点，可以写缩写。送审时是这一轮改动开始的提交（REQ-ledger-054）；上车时是提交给 train 模块时写的 `base`；落地时是这次合并之前目标分支的末端 |
| `branch` | 见下表 | 分支名 |
| `note` | 见下表 | 说明或原因，任何事件都可以写。块级字段，见[账上文字的格式](#账上文字的格式) |
| `metrics[]` | 否 | 服务看不到的统计信息，`{name, value}`（REQ-ledger-032） |
| `reason` | 否 | 缘由，一句话（REQ-ledger-047）。行内字段，见[账上文字的格式](#账上文字的格式) |
| `causes[]` | 否 | 起因，每个是 `{kind, id}`，`kind` 是 `event`、`decision`、`pending` 或 `wait`（REQ-ledger-048、REQ-ledger-077） |
| `occurred_at` | 否 | 发生时间，RFC 3339，带时区（REQ-ledger-052） |
| `before` | 否 | 补登时写，它发生在哪件事之前，填事件编号（REQ-ledger-016） |

带 `before` 或 `metrics` 时，`items` 只能有一个。

派发时 `assignee` 写的会话已经注销的，返回 `invalid-state`，`detail` 写明它已经注销、移交给了哪个会话（又移交出去的写最后接手的会话，链末尾只注销的写现在没有会话接手，没有移交的写没有），什么都不写（REQ-ledger-101）。

下表是全部事件（REQ-ledger-008）：

| 事件 | 用于 | 必填 | 还可以写 | 同时改变 |
|---|---|---|---|---|
| `created` | 全部 | 由 `ledger.create` 登记 | — | — |
| `dispatched` | 单元 | `assignee` | — | 条目的 assignee（REQ-ledger-005） |
| `replanned` | 单元 | `note` | — | — |
| `started` | 单元、工作项 | — | `branch` | 写了分支时，条目的工作分支（REQ-ledger-026） |
| `submitted` | 单元 | `commit` 或 `note` | 写了 `commit` 时可以写 `base` | — |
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
| 起因指向的内容不存在 | `not-found` |
| 起因是同一个条目上次序在这件事之后的事件，或者更正时指向这件事自己（REQ-ledger-049） | `invalid-argument` |
| 起因是一条等待记录，它登记开始的时刻晚于这件事登记的时刻（REQ-ledger-078）。只有更正较早的事时会遇到 | `invalid-argument` |
| `occurred_at` 晚于登记的时刻（REQ-ledger-053） | `invalid-argument` |

以下情况照样登记（REQ-ledger-014）：次序不对，依赖没有满足，条目已经结束，分支不存在，落地的提交不在目标分支上。这些情况由对账提出。外部系统读不到、无法确定提交是否存在的，也照样登记。

提交存完整的编号。读不到外部系统而没能补全的，照原样保存，比较两个提交时按前缀判断。

`reason` 与 `note` 分开：`note` 是这种事件本身的内容，例如改了计划的哪里、没有提交的单元做了什么；`reason` 说明为什么。`returned`、`unboarded`、`withdrawn` 和 `reopened` 的 `note` 写的就是原因，不用再写 `reason`，读取缘由的一方在 `reason` 为空时用这个 `note`。

起因可以指向别的条目和别的项目，重复的只存一个。它指向的事件后来删除的，起因保留，查询时标明已经删除。发生时间与前后的事对不上的照样登记，因为前后的事自己也可能登记得晚，由对账提出。

会话上报的统计信息，名字只能用小写字母、数字和连字符，值是不小于零的数，一次调用里同一个名字只能写一次。下表的名字含义固定，用在别的事件上、不是整数或者小于下限的返回 `invalid-argument`：

| 名字 | 用于 | 下限 | 含义 |
|---|---|---|---|
| `tokens` | 全部 | 0 | token 用量。服务照收照存，统计和 Dashboard 不用它，单元的 token 由遥测按 agent 归属得出（[ADR-tokens-by-agent-link](../../adr/adr-tokens-by-agent-link.md)） |
| `plan-declared-items` | `dispatched`、`replanned` | 1 | 计划里写了几个工作项 |
| `plan-code-lines` | `dispatched`、`replanned` | 0 | 预计增加和删除的代码行数，不含测试、文档和生成的文件 |
| `plan-review-lines` | `dispatched`、`replanned` | 0 | 预计增加和删除的评审行数，即测试、文档和生成文件的增加行数加删除行数，不含生产代码 |
| `plan-files` | `dispatched`、`replanned` | 0 | 预计涉及几个文件，测试、文档和生成的文件都计入 |
| `returned-items` | `returned` | 1 | 这次指出了几个问题 |
| `handled-items` | `submitted` | 0 | 处理了上一次退回的几个问题，说明理由而不改的也算 |

`target-ci`、`plan-work-items`、`plan-longest-chain` 和 `plan-first-batch` 由服务写入，会话上报的返回 `invalid-argument`。没有上报与报了零不同，查询时没有上报的不出现。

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

### `ledger.correct`

`POST /api/v1/ledger/correct`，更正一件事或者用户的一个决定（REQ-ledger-063、REQ-ledger-065）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `event`、`decision` | 写其中一个 | 要更正的事件或决策的编号 |
| `why` | 是 | 为什么更正，不能为空。行内字段，见[账上文字的格式](#账上文字的格式) |
| `reason`、`causes[]`、`note`、`occurred_at` | 否 | 新的内容，只用于事件；`reason` 和 `note` 的类别同 `ledger.record` |
| `base` | 否 | 新的基点，只用于写了提交的 `submitted` 和会话登记的 `landed` |
| `metrics[]` | 否 | 新的数值，`{name, value}`，只用于事件。`value` 写 `null` 表示去掉这一项 |
| `question`、`choice` | 否 | 新的内容，只用于来源是用户的决策；类别同 `ledger.decide` |

没有写的字段不变；写空字符串或空列表的清空，`occurred_at` 写空字符串也是清空，送审的 `base` 清空之后改用推算的基点，`question`、`choice`，以及登记时必填的 `note` 不能清空。`metrics` 只改写明的名字，其余不变。至少要有一个字段，新的内容按登记时的规则校验。

更正不改变事件的编号、种类、次序、登记时间和登记人，也不改变条目的当前状态和依赖是否满足。改了 `base` 的，重新得出这件事的改动规模，落地的还重新得出[合并段的提交](#合并段的提交)。提交、分支和 assignee 影响推导，写错的用 `ledger.delete` 删除之后重新登记。服务登记的事件只能更正缘由，服务写入的数值不能更正。

| 检查 | 返回 |
|---|---|
| 事件或决策不存在 | `not-found` |
| 事件已经删除，决策的来源不是用户，写了不适用的字段，清空了不能清空的 | `invalid-argument` |

任何登记过的会话都可以更正，与删除相同。返回 `{event}` 或 `{decision}`，是更正之后的内容。更正之后与原来完全相同的不留记录，所以超时之后可以重试。

### `ledger.decide`

`POST /api/v1/ledger/decide`，登记会话自己作的决定（REQ-ledger-027），或者用户直接告诉会话的决定（REQ-ledger-061）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project`、`item` | 否 | 属于哪个条目，或者只属于项目 |
| `source` | 否 | `session` 是会话自己决定的，`user` 是用户告诉会话的，缺省是 `session` |
| `question` | 是 | 决定的是什么问题。行内字段，见[账上文字的格式](#账上文字的格式) |
| `options[]` | 来源是 `session` 时 | 有哪些选项，至少一个。每项是行内字段，见[账上文字的格式](#账上文字的格式) |
| `choice` | 是 | 选了哪个。来源是用户时，写用户说了什么。块级字段，见[账上文字的格式](#账上文字的格式) |
| `reason` | 来源是 `session` 时 | 理由。块级字段，见[账上文字的格式](#账上文字的格式) |
| `undo` | 来源是 `session` 时 | 怎样撤销。行内字段，见[账上文字的格式](#账上文字的格式) |

返回 `{id}`。服务没有办法确认用户真的说过，`source` 是会话写的，所以查询时总是同时给出记录的会话。用户对待定事项的答复用 `ledger.resolve` 登记，不另记决策。

### `ledger.raise`

`POST /api/v1/ledger/raise`，提出待定事项（REQ-ledger-028）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project`、`item` | 否 | 属于哪个条目，或者只属于项目 |
| `kind` | 是 | `decision` 是要用户决定，`blocker` 是只有用户能解决 |
| `question` | 是 | 要决定或解决什么。行内字段，见[账上文字的格式](#账上文字的格式) |
| `context` | 是 | 背景。块级字段，见[账上文字的格式](#账上文字的格式) |
| `options[]` | 否 | 选项。每项是行内字段，见[账上文字的格式](#账上文字的格式) |
| `recommendation` | 否 | 建议。块级字段，见[账上文字的格式](#账上文字的格式) |

返回 `{id}`。

### `ledger.resolve`

`POST /api/v1/ledger/resolve`，登记待定事项的结果（REQ-ledger-029）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `pending` | 是 | 待定事项的编号 |
| `resolution` | 是 | 用户的答复，或者怎样解决的。块级字段，见[账上文字的格式](#账上文字的格式) |

返回 `{id, resolved_at}`。任何登记过的会话都可以登记结果。已有相同的结果时返回原来的；已有另一个结果时返回 `already-resolved`，`detail` 写明已有的结果。用户的答复只保存在待定事项里，不另记决策。

### `ledger.start_wait`

`POST /api/v1/ledger/start_wait`，登记一条[等待记录](../../glossary.md)（REQ-ledger-066）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `project` | 否 | 不写 `item` 时指定项目，缺省是会话的默认项目 |
| `item` | `answer` 之外必填 | 所属的条目 |
| `kind` | 是 | `answer` 等另一个会话答复，`load` 等本机负载，`conflict` 等与之冲突的条目，`external` 等外部条件 |
| `waited_session` | `answer` 必填，其余种类不能写 | 被问的会话，写会话名 |
| `waited_item` | `conflict` 必填，其余种类不能写 | 冲突的条目，可以属于其他项目 |
| `reason` | 是 | 为什么等，一句话，不能为空。行内字段，见[账上文字的格式](#账上文字的格式) |
| `occurred_at` | 否 | 实际开始等待的时间，RFC 3339，带时区（REQ-ledger-072） |

| 检查 | 返回 |
|---|---|
| 缺少种类要求的条目或等待对象，写了种类用不到的字段（REQ-ledger-067） | `invalid-argument` |
| `load`、`conflict` 和 `external` 的条目是任务，或者当前状态不是 Created、Dispatched、Returned、Reopened 或 Unboarded（REQ-ledger-068） | `invalid-argument`，`detail` 写明条目现在的状态 |
| 条目已经结束，或者是所属单元已经结束的工作项，四种都一样（REQ-ledger-067） | `invalid-argument`，`detail` 写明条目已经结束 |
| 被问的会话就是调用者，冲突的条目就是所属的条目 | `invalid-argument` |
| 被问的会话没有登记过 | `unknown-session` |
| 被问的会话已经注销（REQ-ledger-101） | `invalid-state`，`detail` 写明它已经注销、移交给了哪个会话；又移交出去的写最后接手的会话，链末尾只注销的写现在没有会话接手，没有移交的写没有 |
| 条目或冲突的条目不存在，issue 没有登记 | `not-found`、`not-recorded` |
| `occurred_at` 晚于登记的时刻（REQ-ledger-073） | `invalid-argument` |

状态的限制使这三种只能挂在下一步是开工的条目上，退回或下车之后还没有重新开工的单元也算；已批准的单元和已上车的单元被服务拒绝；下车之后服务分不出是实质返工还是用同一批准重新上车，所以接受 `Unboarded` 的登记，同一批准重新上车的不得登记由 skill 规定，只有实质返工、还没有登记 `started` 的单元登记；工作项没有派发，只在 Created 和 Reopened 时能登记。冲突的条目已经结束的照样登记，由对账提出。

返回 `{wait, duplicate}`，`wait` 的字段与 `ledger.show` 的 `waits[]` 相同。同一个会话已有一条开着的等待记录，项目、条目、种类、被问的会话和冲突的条目都相同时，返回原来那条，`duplicate` 为真（REQ-ledger-071）。不属于任何条目的等答复要比较项目，否则在两个项目里等同一个会话会合成一条。原因和发生时间不参加比较，与原来不同的也不改写；要改原因的，结束原来那条，再登记一条。

种类是 `load` 时，服务在登记时量一次本机的负载：1 分钟平均负载、在线的逻辑 CPU 数和可用内存占总内存的比例，写进新记录的 `host_load1`、`host_cpus` 和 `host_mem_available_ratio`；取样失败或者平台不支持的照常登记，三个字段为 `null`。`duplicate` 为真的不改写原来记下的值，与原因和发生时间相同。

### `ledger.end_wait`

`POST /api/v1/ledger/end_wait`，结束一条等待记录（REQ-ledger-069）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `wait` | 是 | 等待记录的编号 |
| `occurred_at` | 否 | 实际结束等待的时间，RFC 3339，带时区（REQ-ledger-072） |

| 检查 | 返回 |
|---|---|
| 等待记录不存在 | `not-found` |
| 调用者不是登记人，不是 `answer` 的被问会话，也不是条目现在的 owner 或 assignee（REQ-ledger-070） | `invalid-argument`，`detail` 写明哪些会话可以结束 |
| `occurred_at` 晚于登记的时刻，或者结束的时间早于开始的时间（REQ-ledger-073） | `invalid-argument` |

比较开始和结束时，两头写了发生时间的用发生时间，没有写的用登记的时刻。调用者是登记人时 `ended_how` 是 `self`，其余是 `other`；结束的会话记在 `ended_by`，所以是被问的会话答复了，还是条目的负责人代为结束，从它就能看出。

返回 `{wait, duplicate}`。已经结束的，不论原来由谁、怎样结束，都直接返回原来的结果，`duplicate` 为真，不改写，也不再检查调用者和时间（REQ-ledger-071）。会话与服务同时结束同一条时，后到的一方因此得到先结束的结果。

### `ledger.link_agent`

`POST /api/v1/ledger/link_agent`，登记一条 [agent 归属](../../glossary.md)：会话启动的一个 Workflow 运行，或者派出的一个 subagent，为哪个单元或工作项工作（REQ-ledger-081）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `item` | 是 | 单元或工作项 |
| `kind` | 是 | `workflow` 是 Workflow 运行，`agent` 是 subagent |
| `ref` | 是 | Claude Code 给出的编号。Workflow 运行以 `wf_` 开头，subagent 以 `a` 开头，其余只有字母、数字、`_` 和 `-`，最长 64 个字符 |

| 检查 | 返回 |
|---|---|
| 条目是任务，或者编号的写法不符合 `kind`（REQ-ledger-082） | `invalid-argument` |
| 同一个 `kind` 和 `ref` 已经登记到另一个条目，没有撤销（REQ-ledger-083） | `invalid-argument`，`detail` 写明已登记在哪个条目上 |
| 条目不存在，issue 没有登记 | `not-found`、`not-recorded` |

条目已经结束的照样登记（REQ-ledger-086），因为 agent 可能在条目结束之前就已工作，只是登记晚了。归属登记在条目上，与登记它的会话现在用哪个标识无关：会话恢复、换了标识之后，以前登记的照样有效；新进程启动的 Workflow 和 subagent 另行登记。编号的写法以 Claude Code 给出的为准（[REF-claude-code-monitoring](../../references.md)），服务只检查前缀和字符，不检查这个运行或 agent 是否存在。

返回 `{link, duplicate}`，`link` 的字段与 `ledger.show` 的 `agents[]` 相同。同一个 `kind` 和 `ref` 已经登记到同一个条目、没有撤销的，返回原来那条，`duplicate` 为真（REQ-ledger-084）。登记追加一条 `agent-linked` 变化。

### `ledger.unlink_agent`

`POST /api/v1/ledger/unlink_agent`，撤销一条登记错的 agent 归属（REQ-ledger-085）。

| 字段 | 必填 | 含义 |
|---|---|---|
| `link` | 是 | agent 归属的编号 |
| `reason` | 是 | 为什么撤销，不能为空 |

| 检查 | 返回 |
|---|---|
| 编号不存在 | `not-found` |
| `reason` 为空 | `invalid-argument` |

撤销写上时刻、会话和原因，不删除这一行，追加一条 `agent-unlinked` 变化。返回 `{link, duplicate}`；已经撤销的，直接返回原来的结果，`duplicate` 为真，不改写。撤销之后，同一个编号可以再登记到正确的条目上。任何登记过名字的会话都可以撤销，撤销的会话记在 `removed_by`。

### `ledger.show`

`GET /api/v1/ledger/show`，参数是 `item` 和 `project`，都可以不写。

不写 `item` 时返回 `{project, items, pendings, decisions, waits, other_projects}`，前五项只含这一个项目的：

- `items` 是项目里全部未结束的条目（REQ-ledger-035）。
- `pendings` 是项目里全部没有结果的待定事项，包括属于条目的，以及最近 30 天有了结果的、不属于任何条目的（REQ-ledger-043）。每一项是 `{id, item, kind, question, context, options, recommendation, by, at, resolution, resolved_by, resolved_at}`，没有条目时 `item` 为空，没有结果时最后三个字段为空。服务提出的关于会话的问题另带可选字段 `session`，是问的会话的名字，其余待定事项省略它；这类问题的 `by` 和结掉的 `resolved_by` 显示为服务。
- `decisions` 是最近 30 天的、不属于任何条目的决策，每一项是 `{id, source, question, options, choice, reason, undo, by, at, corrections}`。
- `waits` 是项目里全部开着的等待记录，包括属于条目的和不属于任何条目的（REQ-ledger-080）。被问的会话靠它找到等自己答复的记录的编号。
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
| `events[]` | 按次序排列，`{id, at, by, event, commit, commit_at, base, branch, assignee, note, reason, causes, occurred_at, size, change, metrics, corrections, backfilled, deleted}`。`change` 只在事件有改动身份行时出现，形状见下；`deleted` 在删除过的事件上是 `{at, by, reason}`，其余为空 |
| `decisions[]`、`pendings[]`、`metrics[]` | 这个条目的决策、待定事项和统计信息 |
| `waits[]` | 这个条目的全部等待记录，包括已结束的，不含它下一层条目的（REQ-ledger-079） |
| `agents[]` | 登记在这个条目上的全部 agent 归属，包括撤销了的，不含它下一层条目的（REQ-ledger-087） |
| `introduced_by` | 只在单元上有。`{items[], unknown, at, by, history[]}`：现在的引入于，最近一次登记的时刻和会话；`history[]` 是以前的内容，按修改的次序，每一项 `{items[], unknown, at, by}`。没有登记时为空（REQ-ledger-097） |
| `origin_traces[]` | 只在单元上有。各次落地的代码追溯，按落地的次序，写法见下（REQ-ledger-097） |

等待记录写成 `{id, item, kind, waited_session, waited_item, reason, started_at, started_by, start_occurred_at, ended_at, ended_by, ended_how, end_occurred_at, host_load1, host_cpus, host_mem_available_ratio}`。`item` 和 `waited_item` 是条目，会话写当前的名字；开着的 `ended_at`、`ended_by`、`ended_how` 和 `end_occurred_at` 为空，服务结束的 `ended_by` 为空，没有写发生时间的对应字段为空。`host_load1`、`host_cpus` 和 `host_mem_available_ratio` 是登记 `load` 等待时量到的本机 1 分钟平均负载、在线的逻辑 CPU 数和可用内存占总内存的比例，负载保留两位小数，比例保留三位小数；只有 `load` 等待而且登记时取样成功的才有值，其他种类、既有记录和取样失败的三个都是 `null`，三个字段同时有值或者同时为 `null`。

agent 归属写成 `{id, item, kind, ref, at, by, removed_at, removed_by, remove_reason}`，没有撤销的后三项为空。

代码追溯写成 `{event, current, state, detail, traced_at, fixes[], units[], unmatched[]}`，各字段的取值：

| 字段 | `ready` | `unavailable` | `pending` |
|---|---|---|---|
| `event`、`current` | 落地的事件编号；是不是单元按次序最近一次落地，读取时得出 | 同左 | 同左 |
| `detail` | 空 | 英文写明原因 | 英文写明还要再算的原因，分三种情况：修复提交还没有定出的写“fix commits not known yet”；有待算的修复提交的，取第一个待算的提交的原因；其余只剩未尝试的，写“not traced yet” |
| `traced_at` | 得出结果的时刻 | 得出结果的时刻 | 最近一次尝试的时刻，还没有尝试过的为空 |
| `fixes[]` | 每个[修复提交](../../glossary.md)一项，`{commit, state, detail, traced_at}`，各自的状态、原因和最近一次尝试的时刻；`state` 另有 `untried`，表示还没有尝试，`detail` 和 `traced_at` 为空；算不出的提交照列 | 同左 | 同左，已经算好的提交也照列；修复提交还没有定出的为空 |
| `units[]` | `{item, lines, commits[]}`，`commits[]` 是 `{fix, commit, lines}` | 空 | 空，整次算好之前不列出部分结果 |
| `unmatched[]` | 对不上单元的写入提交，`{fix, commit, lines}` | 空 | 空 |

这一项在登记落地时就有，见[代码追溯](#代码追溯)；只在单元的编号大于 `OriginsFrom`、issue 在快照里类型是 Bug 时列出。

事件里这几项的写法：

- `causes` 的每一项是 `{kind, id, text, deleted}`，`text` 是它指向的事件、决策、待定事项或等待记录的一句话说明，例如“Unit example/app#44 Landed”“Wait 7: load, two end-to-end test runs use all cores”。指向的条目没有 issue 时，写种类、编号和括号里的项目，例如“Unit 19 (example/app) Landed”。
- `size` 只在送审和落地上有，是 `{state, commits, base, base_derived, code, test, docs, generated}`，后四项各是 `{files, added, deleted}`。`state` 取 `ready`、`pending`、`no-commits` 或 `unavailable`，后三种没有数值，不写成零（REQ-ledger-057）。
- `change` 只在 `submitted`、`approved` 和 `boarded` 事件有 `event_changes` 行时出现。

  ```json
  {
    "state": "ready",
    "base": "…",
    "tip": "…",
    "version": 1,
    "rules": "strict-tree-delta-v1",
    "object_format": "sha1",
    "digest": "…",
    "files": 3
  }
  ```

  `state` 总是存在；其余字段只在 `ready` 时出现且命名如上。没有行的既有事件不显示该字段；`pending`、`unavailable`、`no-commits` 只显示 `state`。`internal/ledger/openapi/ledger_show.json` 和工具契约测试同步更新（REQ-ledger-098）。

- `metrics` 是随这件事上报的和服务记在它上面的数值，包括计划规模。
- `corrections` 按写入次序排列，每一项是 `{at, by, why, before}`，`before` 只含这次改掉的字段原来的内容（REQ-ledger-064）。决策的同名字段相同。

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
    Position                      int // 在条目内的次序，从 1 起
    At                            time.Time
    By                            SessionID // 为零表示服务登记
    Event                         Event
    Commit, Base, Branch, Note    string
    Assignee                      SessionID
    Reason                        string
    Causes                        []Cause
    OccurredAt                    time.Time // 没有写时为空
    CommitAt                      time.Time // 所写提交的提交时间，没有提交或没能补全时为空
    CorrectedAt                   time.Time // 最近一次更正的时刻，没有更正过时为空
    Metrics                       map[string]float64
    Backfilled                    bool
    ChangesStatus                 bool
    StartMet, BoardMet, ChildrenEnded *bool // 登记时的条件，不适用或补登的为空
}

type Cause struct {
    Kind     string // event、decision、pending、wait
    ID       int64
    Text     string // 写法与 ledger.show 的 causes 相同，只由 EventsBetween 填写
    Deleted  bool   // 指向的事件已经删除，只由 EventsBetween 填写
    Item     ItemID // Kind 是 event 时起因事件所属的条目，只由 EventsBetween 填写
    Event    Event  // Kind 是 event 时起因事件的事件名，只由 EventsBetween 填写
    Question string // Kind 是 decision 或 pending 时的问题，只由 EventsBetween 填写
    WaitKind string // Kind 是 wait 时的等待种类，只由 EventsBetween 填写
    Reason   string // Kind 是 wait 时的等待原因，只由 EventsBetween 填写
}

type Wait struct {
    ID              WaitID
    Project         ProjectID
    Item            ItemID    // 不属于任何条目时为零
    Kind            string    // answer、load、conflict、external
    WaitedSession   SessionID // 只有 answer 有
    WaitedItem      ItemID    // 只有 conflict 有
    Reason          string
    StartedAt       time.Time // 登记开始的时刻
    StartedBy       SessionID
    StartOccurredAt time.Time // 没有写时为空
    EndedAt         time.Time // 开着时为空
    EndedBy         SessionID // 开着或服务结束时为零
    EndedHow        string    // self、other、service，开着时为空
    EndOccurredAt   time.Time
}

type AgentLink struct {
    ID           LinkID
    Project      ProjectID
    Item         ItemID
    Kind         string // workflow、agent
    Ref          string // Claude Code 给出的编号
    At           time.Time
    By           SessionID
    RemovedAt    time.Time // 没有撤销时为空
    RemovedBy    SessionID
    RemoveReason string
}

type DefectOrigin struct {
    Item    ItemID
    Items   []ItemID // 引入缺陷的单元，按编号排列，未查明时为空
    Unknown string   // 未查明的原因，写了单元时为空
    At      time.Time
    By      SessionID
}

type OriginTrace struct {
    Event    EventID // 落地的事件
    Item     ItemID
    Current  bool      // 是不是单元按次序最近一次落地的，读取时得出
    State    string    // ready、pending、unavailable
    Detail   string    // ready 为空
    TracedAt time.Time // ready 和 unavailable 是得出结果的时刻，pending 是最近一次尝试的时刻，没有尝试过的为空
    Fixes    []TraceFix
    Lines    []TraceLine // 只在 ready 时有
}

type TraceFix struct {
    Commit   string
    State    string    // untried、ready、pending、unavailable
    Detail   string    // untried 和 ready 为空
    TracedAt time.Time // 最近一次尝试的时刻，untried 为空
}

type TraceLine struct {
    Fix, Commit string // 修复提交，在它之前写入这些行的提交
    Unit        ItemID // 对不上单元时为零
    Lines       int
}

type Size struct {
    State                       SizeState // ready、pending、no-commits、unavailable
    Base                        string
    BaseDerived                 bool
    Commits                     int
    Code, Test, Docs, Generated external.Lines
    ForeignItem                 ItemID // 改动里含有它登记过的提交，没有时为零
}

type ChangeState string

const (
    ChangePending     ChangeState = "pending"
    ChangeReady       ChangeState = "ready"
    ChangeUnavailable ChangeState = "unavailable"
    ChangeNoCommits   ChangeState = "no-commits"
)

// Change extends the existing ledger change-stream entry with the recorded
// change identity of a submitted, approved or boarded event.
type Change struct {
    Seq          int64 // ascending sequence number
    Project      ProjectID
    Item         ItemID
    Kind         string
    Ref          int64
    At           time.Time
    By           SessionID // zero means the service
    Data         json.RawMessage
    State        ChangeState // identity state
    Base         string      // base commit; empty unless ready
    Tip          string      // tip commit; empty unless ready
    Version      int         // algorithm version; zero unless ready
    Rules        string      // rule-set identifier; empty unless ready
    ObjectFormat string      // "sha1" or "sha256"; empty unless ready
    Digest       string      // lowercase hex SHA-256; empty unless ready
    Files        int         // changed tree entries; zero unless ready
}

const ChangeEventIdentified = "event-identified"

type Decision struct {
    ID               DecisionID
    Project          ProjectID
    Item             ItemID // 不属于任何条目时为零
    At               time.Time
    By               SessionID
    Source           string // session、user
    Question, Choice string
    Options          []string
    Reason, Undo     string
    CorrectedAt      time.Time // 最近一次更正的时刻，没有更正过时为空
}

type DecisionCorrection struct {
    At     time.Time
    By     string // 登记更正的会话名，服务登记时为 service
    Why    string
    Before map[string]json.RawMessage // 只含这次改掉的字段原来的内容
}

type Dependency struct {
    On            ItemID
    Until         Event
    Blocks        Step
    Reason        string
    Met, NeverMet bool
}

type Filter struct {
    Project                ProjectID
    Kinds                  []Kind
    Parent, Item           ItemID
    Items                  []ItemID
    Ended                  *bool
    EndedSince, EndedUntil time.Time
    Pending                PendingID
    Since                  time.Time
    From, To               time.Time
    Owner, Assignee        SessionID
    Unresolved             bool
    MetricName             string
}

type WaitFilter struct {
    Project   ProjectID
    Item      ItemID
    Kind      string
    StartedBy SessionID
    ID        WaitID
    Open      *bool
    From, To  time.Time
}

type LinkFilter struct {
    Project   ProjectID
    Items     []ItemID
    Kind, Ref string
    ID        LinkID
    Active    bool
}

type Blocking struct {
    Step         Step
    Dependencies []Dependency // 没有满足的
    Since        time.Time
}
```

三种筛选条件的字段都是零值不筛选，`From` 和 `To` 要么都写、要么都不写，时间段是 `[From, To)`。

`Filter` 供 `List`、`Pendings`、`Decisions` 和 `Metrics` 共用：

| 字段 | 用于 | 含义 |
|---|---|---|
| `Project` | 全部 | 项目 |
| `Kinds` | `List`、`Metrics` | 条目的种类 |
| `Parent` | `List` | 上级条目 |
| `Item` | `Pendings`、`Decisions`、`Metrics` | 所属的条目 |
| `Items` | `Metrics` | 所属条目的编号列表，空列表不筛选 |
| `Ended` | `List` | 是否已结束 |
| `EndedSince`、`EndedUntil` | `List` | 最近一次结束的时刻，前者含、后者不含；写了任何一个就只取已结束的 |
| `Pending` | `Pendings` | 一个待定事项的编号 |
| `Since` | `Pendings`、`Decisions`、`Metrics` | 提出或写入的时刻不早于它 |
| `From`、`To` | `Pendings`、`Decisions`、`Metrics` | 待定事项取提出到有结果的区间与时间段重叠的，没有结果的区间算到现在；决策和统计信息取时刻落在时间段里的 |
| `Owner`、`Assignee` | `List` | 负责的会话 |
| `Unresolved` | `Pendings` | 只取没有结果的 |
| `MetricName` | `Metrics` | 统计信息的名字；以 `..` 结尾的匹配这个前缀的全部用时 |

`WaitFilter` 供 `Waits` 使用：

| 字段 | 含义 |
|---|---|
| `Project`、`Item`、`Kind`、`StartedBy` | 项目、所属的条目、种类、登记人 |
| `ID` | 只取这个编号的等待记录 |
| `Open` | 为空取全部，为真只取开着的，为假只取已结束的 |
| `From`、`To` | 取起止区间与时间段重叠的。区间的两头用显示时刻：写了发生时间的用发生时间，没有写的用登记的时刻，与回放相同；开着的区间算到现在 |

`LinkFilter` 供 `AgentLinks` 使用：

| 字段 | 含义 |
|---|---|
| `Project` | 项目 |
| `Items` | 登记到这些条目上的 |
| `Kind`、`Ref` | Workflow 运行或 subagent，以及 Claude Code 给出的编号 |
| `ID` | agent 归属的编号 |
| `Active` | 只取没有撤销的 |

| 方法 | 结果 |
|---|---|
| `ResolveItem(ctx, tx, ref, project string) (Item, error)` | 按“条目的写法”找到条目，其他模块的工具也用它 |
| `Get(tx, ItemID)`、`ByIssue(tx, ProjectID, number)` | 一个条目 |
| `GetMany(tx, []ItemID) map[ItemID]Item` | 一次读多个条目，按编号索引；加入调用方的只读事务，不写库；空列表返回空 map；重复编号合并；有不存在的编号时返回 `not-found`，不返回部分结果 |
| `List(tx, Filter)` | 条目列表，按编号排列 |
| `Summary(tx, ItemID) string` | `ledger.show` 里的汇总文字 |
| `Events(tx, ItemID) []EventRecord` | 全部事件，按次序，不含删除的 |
| `EventsMany(tx, []ItemID) map[ItemID][]EventRecord` | 一次读多个条目的全部事件，按条目编号索引，每个条目按 `Events` 的次序，不含删除的；加入调用方的只读事务，不写库；空列表返回空 map；重复编号合并；有不存在的编号时返回 `not-found`，不返回部分结果 |
| `EventsSince(tx, ProjectID, []Event, since) []EventRecord` | 项目里 `since` 之后登记的几种事件，例如用来统计退回次数 |
| `Dependencies(tx, ItemID) []Dependency` | 全部依赖和是否满足 |
| `StepMet(tx, ItemID, Step) bool` | 限制这一步的依赖是否全部满足，没有依赖也算满足 |
| `ChildrenEnded(tx, ItemID) bool` | 任务的单元是否全部结束，没有单元也算 |
| `Blocked(tx, ItemID) *Blocking` | 正被哪一步的依赖挡住，没有就为空 |
| `BlockedMany(tx, []ItemID) map[ItemID]*Blocking` | 一次求多个条目当前被什么挡住，按编号索引；每个存在的编号都有值，没有被挡住时值为空；加入调用方的只读事务，不写库；空列表返回空 map；重复编号合并；有不存在的编号时返回 `not-found`，不返回部分结果 |
| `BlockedSpans(tx, ItemID, Step, since) []Span`、`PendingSpans(tx, ItemID, since) []Span` | 从 `since` 起，这一步被依赖挡住、条目有待定事项没有结果的时段，`Span` 是 `{From, To}`，`To` 为空表示还没有结束；按时间排列，互不重叠 |
| `Pendings(tx, Filter)`、`Decisions(tx, Filter) []Decision`、`Metrics(tx, Filter)` | 待定事项、决策和统计信息，按编号排列 |
| `DecisionCorrections(tx *gorm.DB, project external.ProjectID, ids []DecisionID) (map[DecisionID][]DecisionCorrection, error)` | 项目里这些编号中存在的决策各给出一份按更正时刻和编号排列的更正列表，按决策编号索引；没有更正的决策给空列表；不属于这个项目或不存在的编号不在结果里；`before` 内容不合法或更正的会话名找不到时返回错误 |
| `AddDecision(tx, Decision) (DecisionID, error)` | 登记决策，供 `reconcile` 在自己的事务里记入说明的原因，不判断重复 |
| `HandOver(tx *gorm.DB, from, to, by session.Session, at time.Time) (session.HandoverResult, error)` | 实现 `session` 的 `HandoverStep`：在 `session` 的写事务里，按用户的答复把 `from` 的条目、派发和开着的等待记录转给 `to`；`to` 的编号为零时只检查名下有没有没结束的东西，什么都不写。规则见[移交](#移交)。不自行提交，提交之后的唤醒放在返回的 `AfterCommit` 里 |
| `RaiseSessionQuestion(tx, SessionQuestion)` | 供 [notify](design-notify.md#离线会话的提问) 在自己的事务里提出关于一个会话的问题，返回待定事项的编号。`SessionQuestion` 是 `{Session, Project, Question, Context, Options}`。以服务的身份提出：`raised_by` 为空，种类 `decision`，不挂条目；同一个会话已有没有结果的这类问题的，返回那一条，不另建；追加 `pending-raised` 变化 |
| `ResolveSessionQuestion(tx, PendingID, resolution)` | 供 notify 在自己的事务里结掉这类问题，`resolved_by` 为空；已经有结果的不改，追加 `pending-resolved` 变化。两个写入方法另返回一个函数，调用方提交之后调用它，唤醒下游；不调用时下游靠定时读取得知，只慢一点 |
| `Waits(tx, WaitFilter) []Wait` | 等待记录，按编号排列。时间段按显示时刻筛选，供回放使用；[reconcile](design-reconcile.md#等待记录) 计时仍用登记的时刻 |
| `InProgress(tx) bool` | 本机全部项目里，有没有当前状态是“In progress”、没有结束的单元或工作项。所属单元已结束的工作项不算 |
| `Owners(tx, ProjectID) []SessionID` | 项目全部条目的 owner，去掉重复的，包括已结束的条目 |
| `OpenUnitAssignees(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error)` | 项目里未结束单元的 assignee，去掉重复的，按会话编号排列；没有派发过的单元没有 assignee，不计入。供 [notify](design-notify.md) 得出目标分支通知的接收者 |
| `Usual(tx, ProjectID, Kind, from Event, to []Event) (median, count)` | 平时用时和记录的次数。`to` 为空时取离开 `from` 的全部用时，不含撤回 |
| `UsualCI(tx, ProjectID) (median, count)` | 目标分支 CI 的平时用时 |
| `RegisteredBranches(tx, ProjectID)` | 登记过的分支 `{Item, Event, Branch, Use}`，`Use` 取 `work` 或 `segment`，前者来自开工，后者来自上车 |
| `UnitOf(tx, ProjectID, commit) (ItemID, bool)` | 目标分支上的提交属于哪个单元 |
| `UnitsOfSegment(tx *gorm.DB, project external.ProjectID, branch, commit string) ([]ItemID, error)` | 合并列车上的一个合并段属于哪些单元：单元有一件没有删除的 `boarded`，分支与 `branch` 相同，提交与 `commit` 相同；按条目编号排列，没有时为空，规则见[合并段的提交](#合并段的提交)。供 [notify](design-notify.md) 得出合并段通知的接收者 |
| `SizeOf(tx, EventID) Size` | 一件送审或落地的改动规模 |
| `ChangeOf(tx, EventID) Change` | 一件 `submitted`、`approved` 或 `boarded` 事件的改动身份；查询错误时记录日志并返回零值，与 `SizeOf` 一致，事务上下文取消引起的取消错误不记日志；其他事件种类不返回身份 |
| `ChangeOfMany(tx, []EventID) (map[EventID]Change, error)` | 一次读多个事件的改动身份；去重、按 250 个 ID 分块查询，缺失行和其他事件种类不进入结果；查询失败记录日志并返回错误且不返回部分结果，事务上下文取消引起的取消错误不记日志 |
| `Origins(tx, []ItemID) map[ItemID]DefectOrigin` | 一次读多个单元的引入于，没有登记的不在结果里 |
| `Traces(tx, []ItemID) map[ItemID][]OriginTrace` | 一次读多个单元已经写入的代码追溯，按落地的次序 |
| `OriginsFrom(tx) ItemID` | 缺陷来源从哪个条目编号之后算起，见[代码追溯](#代码追溯) |
| `SizeOfMany(tx, []EventID) (map[EventID]Size, error)` | 一批送审或落地事件的改动规模；没有规模行、事件种类不符或 `State` 为空的都不出现；查询失败记日志并返回错误，不返回部分结果，事务上下文取消引起的取消错误不记日志 |
| `SizeFingerprint(tx, ProjectID, after EventID) (string, error)` | 项目里编号大于 `after` 的未删除事件中状态为就绪的改动规模指纹，包含 `Size` 给出的字段；查询失败记日志并返回错误，事务上下文取消引起的取消错误不记日志 |
| `SizeFingerprints(tx, []ProjectID, after EventID) (map[ProjectID]string, error)` | 一次查询返回各项目的上述指纹，给出的每个项目都有值；查询失败记日志并返回错误，事务上下文取消引起的取消错误不记日志 |
| `ContentSnapshot(tx, ProjectID, after EventID) ([]Item, map[ItemID][]EventRecord)` | 项目里至少有一件编号大于 `after` 的未删除事件的条目，连同这些条目的全部未删除事件；条目按编号排列、带按事件得出的状态，事件按 `Events` 的次序排列。条目只保证 `ID`、`Kind`、`Status`、`StatusAt`、`Ended`、`Title`、`Issue`、`Parent`、`Project` 和与状态相关的字段与 `List` 一致，`Assignee`、`Dispatched`、`StepStartedAt` 和跨父条目的工作项 `Owner` 不保证。`ContentQuality` 只用这些保证的字段并且只计数；早交 base 的说明文字可能因此把 `ForeignItem` 写成 `unit %d`，不为此扩大加载 |
| `WorkItemCounts(tx, []ItemID) map[ItemID]int` | 按父条目编号统计当前状态不是 withdrawn 的工作项个数，没有这类工作项的父条目不出现 |
| `Corrections(tx, ProjectID, since) (int, error)` | 项目里 `since` 之后更正过几次；查询失败记日志并返回错误，事务上下文取消引起的取消错误不记日志 |
| `LastRecorded(tx, SessionID) time.Time` | 会话最近一次登记或修改账的时刻，登记和结束等待记录也算；服务结束的等待记录不算在任何会话名下 |
| `AgentLinks(tx, LinkFilter) []AgentLink` | agent 归属，按编号排列 |
| `EventsBetween(tx, ProjectID, from, to, after *Cursor, limit) ([]EventRecord, *Cursor)` | 项目里显示时刻在 `[from, to)` 的事件，按显示时刻和编号排列，从游标 `after` 之后取最多 `limit` 件；还有没取完的，返回下一页的游标，否则为空。显示时刻是写了发生时间的用发生时间，没有写的用登记时刻；游标是 `{显示时刻, 编号}`。返回的事件的起因带着 `Text` 和 `Deleted`，写法与 `ledger.show` 的 `causes` 相同，指向的事件在时间段之外的也写出 |
| `StatusAt(tx, ProjectID, t) []ItemState` | 项目里在时刻 `t` 已经建立、还没有结束的条目，各自那时的当前状态和进入它的显示时刻。每个条目只取显示时刻早于 `t` 的事件，按 `{显示时刻, 编号}` 排列之后推导，与 `EventsBetween` 的次序相同，推导规则与 `Events` 相同；`ItemState` 另写明那时是不是返工：当前状态是 Returned，或者是 In progress 而最近一次建立或重新开始之后登记过 `submitted` 或 `approved`。发生时间写得与账上的次序不一致时，`t` 之后的状态可能与按次序推导的当前状态不同，回放以显示时刻为准，账以次序为准 |
| `SameCommit(a, b string) bool` | 两个提交是否相同，允许其中一个是缩写 |
| `LastSeq(tx *gorm.DB) (int64, error)` | 账里最大的变化序号，没有变化时为零 |
| `Changes(tx, after, limit)`、`Subscribe()` | 账的变化，见下一节 |

记录次数够不够由调用方判断。`Usual` 和 `UsualCI` 用项目的全部记录，不限时间。

### 账的变化

`Changes` 返回 `{Seq, Project, Item, Kind, Ref, At, By, Data}`，按 `Seq` 从小到大。`By` 为零表示服务。`Subscribe` 返回的通道只唤醒，可能合并或丢失，读取方以自己保存的 `Seq` 为准。

| `Kind` | 什么时候追加 | `Item` | `Ref` | `Data` |
|---|---|---|---|---|
| `event` | 登记一件事，包括 `created` 和补登的 | 这个条目 | 事件编号 | `{event, backfilled}`，`created` 另有 `item`，是建立时的标题、种类、上级、issue、owner、依赖和引入于 |
| `event-corrected` | 更正一件事 | 这个条目 | 事件编号 | `{fields}` |
| `event-sized` | 得出一件送审或落地的改动规模，包括更正基点之后重新得出 | 这个条目 | 事件编号 | — |
| `event-identified` | 身份行从 `pending` 或 `unavailable` 变为 `ready` 或 `no-commits`，或变为 `unavailable` 终态 | 这个条目 | 事件编号 | `{"event_id":<id>}`，至少含该字段 |
| `decision-corrected` | 更正用户的一个决定 | 所属的条目，可以为空 | 决策编号 | `{fields}` |
| `event-deleted` | 删除一件事 | 这个条目 | 事件编号 | `{event}` |
| `dependency-met`、`dependency-unmet` | 条目某一步的依赖变为全部满足，或者不再全部满足 | 等待的条目 | — | `{step, caused_by_item, caused_by_event, deleted}` |
| `children-ended` | 任务的单元由没有全部结束变为全部结束 | 任务 | — | — |
| `pending-raised`、`pending-resolved` | 提出待定事项，登记结果 | 所属的条目，可以为空 | 待定事项编号 | — |
| `item-updated` | 修改了条目 | 这个条目 | — | `{fields, before, after}`，改了依赖时 `fields` 含 `dependencies`，改了引入于时含 `introduced_by`。`before` 和 `after` 只含改了的字段，依赖写修改之前和之后的整份列表（REQ-ledger-062） |
| `agent-linked`、`agent-unlinked` | 登记和撤销一条 agent 归属 | 登记到的条目 | agent 归属的编号 | `{kind, ref}` |
| `wait-started` | 登记一条等待记录 | 所属的条目，不挂条目的为空 | 等待记录编号 | `{kind}` |

`event-corrected`、`event-sized` 和 `decision-corrected` 供 `reconcile` 使用，`notify` 不为它们产生通知。`ChangeEventIdentified` 是 `event-identified`，只在行从 `pending` 或 `unavailable` 变为 `ready` 或 `no-commits`，或者变为 `unavailable` 终态时发出；重复写相同结果不重复发。

等待记录的登记追加一条 `wait-started`，结束不追加变化：两者都不改变推导的结果，`notify` 只为 `load` 的等待记录产生通知，`reconcile` 每次核对都直接读取开着的等待记录。服务结束等待记录时，引起它的那件事已经追加了自己的变化。

`agent-linked` 和 `agent-unlinked` 供 [telemetry](design-telemetry.md#token-的归属) 按次序读取，据此把已经收到的请求改算到新的归属上；`notify` 和 `reconcile` 不处理这两种。

依赖因为 `ledger.update` 而变化时，`caused_by_item` 是条目自己，`caused_by_event` 为空。因为删除而变化时，`caused_by_event` 是删除的那件事，`deleted` 为真。同一次调用追加的次序是：先是各条目的 `event`、`event-deleted` 或 `item-updated`，再是依赖的变化，最后是 `children-ended`。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [session](design-session.md) | 识别调用者，得出项目，编号与名字互换 | 只依赖下层，符合[架构不变量](../architecture.md#架构不变量) |
| [external](design-external.md) | 查找项目，查提交，计算改动规模，计算改动身份，读外部变化；快照里 issue 的类型，代码追溯的 `Blame` | 访问 git 的方法在事务之外调用 |
| `internal/clock` | 登记的时刻 | 测试时换成可控的时钟 |
| `internal/mdtext` | 校验账上文字，渲染源文字 | 只依赖 goldmark，不访问数据库 |
| goldmark（[REF-goldmark](../../references.md)，`github.com/yuin/goldmark`） | 解析 CommonMark，只用核心，不开扩展 | 随 `internal/mdtext` 使用，其他包不直接依赖 |
| speed（[REF-speed](../../references.md)） | 声明工具，访问数据库，后台任务的启动和停止 | 写事务开始时就取得写锁 |
| train 模块（[train](design-train.md)） | 合并段由它落地 | 运行时不调用它，只依靠它用快进方式更新目标分支、提交编号不变 |

## UML 图

### 实体关系

```mermaid
erDiagram
    items ||--o{ events : "发生的事"
    items ||--o{ dependencies : "等待和被等的"
    items |o--o{ decisions : "可以没有条目"
    items |o--o{ pending : "可以没有条目"
    items |o--o{ metrics : "可以没有条目"
    items |o--o{ waits : "所属的条目，可以没有"
    items |o--o{ waits : "冲突的条目"
    events ||--o{ segment_commits : "合并段或落地的提交"
    events ||--o| event_sizes : "改动规模"
    events ||--o| event_changes : "改动身份"
    events ||--o{ event_causes : "起因"
    event_causes }o--o| waits : "可以指向等待记录"
    events |o--o{ corrections : "更正"
    decisions |o--o{ corrections : "更正"
    sessions |o--o{ items : "owner、assignee"
    sessions |o--o{ events : "登记人"
    sessions |o--o{ waits : "登记人、被问的会话"
    items ||--o{ agent_links : "为它工作的 Workflow 运行和 subagent"
    items ||--o| defect_origins : "引入于"
    defect_origins ||--o{ defect_origin_units : "引入缺陷的单元"
    events ||--o| origin_traces : "落地的代码追溯"
    origin_traces ||--o{ origin_trace_fixes : "每个修复提交"
    origin_trace_fixes ||--o{ origin_trace_lines : "证据"
    sessions |o--o{ agent_links : "登记人、撤销人"
```

三层条目放在同一张表里，`parent` 指向上级，依赖、事件和统计信息可以指向任何一层。`decisions`、`pending`、`waits` 和 `metrics` 可以不属于任何条目，所以另存项目。一条依赖指向两个条目，等待的一方和被等的一方。一条等待记录最多指向两个条目，所属的条目和冲突的条目，后者可以属于其他项目。`sessions` 属于 `session` 模块，这里只保存它的编号。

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
| `events` | `id`、`item_id`、`position`、`at`、`by`、`event`、`commit`、`base`、`branch`、`assignee`、`note`、`reason`、`occurred_at`、`commit_at`、`backfilled`、`start_met`、`board_met`、`children_ended`、`deleted_at`、`deleted_by`、`delete_reason` | `(item_id, position)` 唯一 |
| `event_causes` | `event_id`、`position`、`kind`、`ref` | `(event_id, kind, ref)` 唯一 |
| `event_sizes` | `event_id`、`state`、`base`、`base_derived`、`commits`、四类文件各自的 `files`、`added` 和 `deleted`、`rules`、`foreign_item` | 每件送审和落地一行 |
| `event_changes` | `event_id`、`state`、`base`、`tip`、`version`、`rules`、`object_format`、`digest`、`files`、`updated_at` | 每件新登记的 `submitted`、`approved` 或 `boarded` 事件一行；`event_id` 是主键并随事件级联删除；索引 `idx_event_changes_state (state, updated_at)`；`updated_at` 是最近状态变化时间，用于 `unavailable` 重试退避；不回溯既有事件 |
| `corrections` | `id`、`project_id`、`event_id`、`decision_id`、`at`、`by`、`why`、`before` | `event_id` 和 `decision_id` 恰好有一个 |
| `decisions` | `id`、`project_id`、`item_id`、`at`、`by`、`source`、`question`、`options`、`choice`、`reason`、`undo` | — |
| `pending` | `id`、`project_id`、`item_id`、`session_id`、`kind`、`question`、`context`、`options`、`recommendation`、`raised_at`、`raised_by`、`resolution`、`resolved_at`、`resolved_by` | `session_id` 可空，是服务问的会话的编号；`session_id` 不为空、`resolved_at` 为空的行，每个会话最多一行（部分唯一索引） |
| `waits` | `id`、`project_id`、`item_id`、`kind`、`waited_session_id`、`waited_item_id`、`reason`、`started_at`、`started_by`、`start_occurred_at`、`ended_at`、`ended_by`、`ended_how`、`end_occurred_at`、`host_load1`、`host_cpus`、`host_mem_available_ratio` | 开着的行里，登记人、项目、条目、种类和等待对象都相同的最多一行，登记时在写事务里检查 |
| `agent_links` | `id`、`project_id`、`item_id`、`kind`、`ref`、`at`、`by`、`removed_at`、`removed_by`、`remove_reason` | 没有撤销的行里，`kind` 和 `ref` 相同的最多一行，登记时在写事务里检查 |
| `defect_origins` | `item_id`、`unknown`、`at`、`by` | 每个单元最多一行；`unknown` 为空时至少有一行 `defect_origin_units` |
| `defect_origin_units` | `item_id`、`origin_item_id` | 两个字段一起唯一 |
| `origin_traces` | `event_id`、`item_id`、`state`、`detail`、`traced_at` | 每件落地最多一行，在登记落地的写事务里写入 |
| `origin_trace_fixes` | `event_id`、`fix_commit`、`state`、`detail`、`timeouts`、`traced_at` | `(event_id, fix_commit)` 唯一；`timeouts` 是尚未被算好清零的超时次数 |
| `origin_trace_lines` | `event_id`、`fix_commit`、`commit`、`origin_item_id`、`lines` | `(event_id, fix_commit, commit)` 唯一；只为算好的修复提交写入；`origin_item_id` 在对不上单元时为空 |
| `metrics` | `project_id`、`item_id`、`event_id`、`name`、`value`、`at` | `event_id` 只在随事件上报时有 |
| `segment_commits` | `event_id`、`commit` | 两个字段一起唯一 |
| `ledger_changes` | `seq`、`project_id`、`item_id`、`kind`、`ref`、`at`、`by`、`data` | 长期保留 |
| `ledger_positions` | 处理外部变化的位置 | 与处理的结果同事务更新 |

- `items` 的 `branch` 和 `assignee` 是事件的副本，各取按次序最近的一条：`branch` 取写了分支的 `started`，`assignee` 取 `dispatched`。补登较早的派发或开工不会覆盖较新的。
- 事件登记之后，除自报内容可以更正，其余不变。更正之前的内容写进 `corrections`，`events` 里总是现在的。删除只写上时刻、会话和原因，不抹掉这一行，也不改变其他事件的 `position`。除了 `ledger.show` 的 `events[]`，全部推导和读取都跳过删除的事件，本文其余各处说的事件也不含它们。条目没有删除的接口。补登时只有 `position` 会改变。
- `start_met` 只写在 `started` 上，`board_met` 只写在 `boarded` 上，`children_ended` 只写在任务的 `completed` 上，是登记那一刻的推导结果，供对账核对条件，工具不返回。补登的为空，因为登记时的条件不是事情发生时的条件。
- `items` 的 `ended_start_met`、`ended_board_met` 和 `ended_children_ended` 记条目由没有结束变为已结束时，写入之前的开工依赖、上车依赖和任务单元是否全部结束；条目恢复为没有结束时清空，只供比较变化使用。
- `decisions`、`pending`、`waits`、`event_causes`、`event_sizes` 和 `corrections` 同条目一样长期保留，供事后审计和还原经过。`event_changes` 随 `submitted`、`approved` 和 `boarded` 事件长期保留，删除事件时一起删除。
- `waits` 的 `started_at` 和 `ended_at` 是登记的时刻，计时都用它们；`start_occurred_at` 和 `end_occurred_at` 是会话写明的发生时间，只用来还原经过，与事件的 `at` 和 `occurred_at` 相同。等待记录不存消息的内容，结束之后除了不能再结束，没有别的修改。`host_load1`、`host_cpus` 和 `host_mem_available_ratio` 记下登记 `load` 等待时量到的值，没有取样或者不是 `load` 的为空。
- 计划规模不另建表，作为服务写入的三个统计信息记在派发或计划变更上。
- 引入于和代码追溯的五张表同条目一样长期保留。引入于的修改不另建表，修改之前和之后的内容在 `item-updated` 里，`ledger.show` 的 `history[]` 由它得出。
- `agent_links` 同条目一样长期保留。撤销只写上时刻、会话和原因，不删除这一行，所以单元的 token 用到过哪些归属、哪些撤销了，事后都查得到。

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

同一个单元的自报内容出错时，账上这样变化。单元 20 的工作分支切自单元 19 送审的提交 U，目标分支的末端是 M。

| 发生了什么 | 这件事上的内容 | 改动规模 |
|---|---|---|
| engineer-1 送审 C5，`base` 误写成 M，缘由“四个工作项都完成，检查通过” | 基点 M | `pending` |
| 后台算出规模 | 不变 | 代码 1,240 行，`foreign_item` 是单元 19，因为 M 到 C5 之间有 U |
| engineer-1 更正 `base` 为 U，`why` 是“写成了目标分支的末端” | 基点 U；`corrections` 多一条，原来的是 M | 回到 `pending` |
| 后台重新算出 | 不变 | 代码 310 行，没有 `foreign_item` |
| 返工之后旧分支删除，C5 从克隆里清除 | 不变 | 不变 |

等待记录这样记下和结束。单元 15 已派发给 engineer-1，本机的核数正被别的测试占满；工作项 41 是单元 15 的一个工作项。

| 发生了什么 | `waits` | 单元 15 的事件 |
|---|---|---|
| engineer-1 登记单元 15 等本机负载 | 7：`load`，单元 15，开着 | 1 建立、2 派发 |
| 同一个调用超时后重试 | 不变，返回 7，`duplicate` 为真 | 不变 |
| engineer-1 登记单元 15 开工，起因是 7 | 7 结束，`ended_how` 是 `service`，结束的时刻是开工的登记时刻 | 3 开工，起因 `{wait, 7}` |
| engineer-1 登记工作项 41 等 architect-a 答复 | 8：`answer`，工作项 41，architect-a，开着 | 不变 |
| architect-a 答复之后结束 8 | 8 结束，`ended_by` 是 architect-a，`ended_how` 是 `other` | 不变 |
| engineer-1 删除误登记的开工 3 | 7 仍是已结束 | 3 标为删除，单元 15 回到“Dispatched” |

### 登记一件事

1. 检查参数，用 `session.Require` 得到登记人，把条目、会话名换成编号。
2. 在事务之外调用 `external.ResolveCommit` 补全 `commit` 和 `base`，同时得到提交时间。结果是 `missing` 的拒绝，是 `unknown` 的照写。登记 `boarded` 的，或者登记 `landed` 而且写了 `base` 的，再算出它包含的提交。
3. 开写事务，重新读取条目和事件。是重复登记的，返回原来那条，附带的统计信息也不再写入。
4. 记下受影响的依赖和任务现在的推导结果。
5. 插入事件、起因和登记时的条件，更新 `items` 的 `branch`、`assignee`，写入用时和会话上报的统计信息。派发和计划变更另外写入[计划规模](#计划规模)，送审和落地写入一行还没有得出的改动规模，登记 `submitted`、`approved` 或 `boarded` 的写入一行 `pending` 的 `event_changes`，落地另外写入[代码追溯](#代码追溯)的行。
6. 重新推导，与第 4 步比较，追加变化。按[等待记录](#等待记录)的规则结束不再成立的等待记录。
7. 提交之后唤醒订阅者。登记了 `boarded`、`submitted` 或 `landed` 的，另外唤醒后台的执行者；登记了 `submitted`、`approved` 或 `boarded` 的，唤醒改动身份的后台任务；登记了 `landed` 的，还唤醒[代码追溯](#代码追溯)的执行者。

`at` 取服务收到调用的时刻，登记人取自请求头（REQ-ledger-012）。几个条目一起登记时，第 4 步和第 6 步对整次调用只做一次，所以任务和它的单元一起撤回时，任务已经结束，不追加 `children-ended`（REQ-notice-005）。

### 次序和补登

`position` 在一个条目内从 1 开始连续编号，读取的方法都在 `EventRecord.Position` 里给出。普通的登记排在最后。补登的事放在 `before` 指的那件事紧前面，它和后面的各加一。几件事先后以同一个 `before` 补登时，先登记的在前。`backfilled` 只在带 `before` 插入时为真；只写了发生时间、发生时间早于登记时刻而排在最后的，`backfilled` 为假，回放另按发生时间标明补登；更正发生时间不改变 `backfilled`。

当前状态由次序得出，所以 `before` 那件事或它之后有改变状态的事时，补登不影响当前状态。之后只有计划变更或再次派发的，补登的就成为最近一件改变状态的事，当前状态随之更新。

补登的事照常参与依赖是否满足的推导，`at` 仍是登记的时刻，不是事情发生的时刻。

### 删除一件事

1. 检查参数和事件。已经删除的，直接返回。
2. 开写事务，记下受影响的依赖和任务现在的推导结果，与登记时相同。
3. 写上删除的时刻、会话和原因。删去它的 `segment_commits`、改动规模和代码追溯，以及记在它上面的统计信息。删去它的 `event_changes` 行；删除的是作为 `approved` 锚点的送审事件时，把以它为锚点的 `approved` 行重置为 `pending`。删除的是 `boarded`，而有落地由它引起、这件落地的追溯还没有修复提交的，先在同一个写事务里处理：这次 `boarded` 的 `segment_commits` 已经算出的，把它写进那件落地的 `origin_trace_fixes`，都是未尝试，`origin_traces.detail` 改为“not traced yet”，再删去；还没有算出的，那件落地的追溯记为 `unavailable`，原因是“fix commits unknown: boarding deleted”，因为基点随这次 `boarded` 一起删去，以后再也定不出修复提交。缘由、起因和更正的记录保留，用来查看误登记的经过。
4. 按剩下的事件重新得出 `items` 的 `branch` 和 `assignee`，重新计算这个条目的全部[用时](#用时)。
5. 重新推导，追加变化。删除之后条目已结束的，按[等待记录](#等待记录)的规则结束它上面开着的等待记录；删除之后单元已结束的，同样结束它下面没有结束的工作项上的全部等待记录，与登记时的规则一致。已经结束的等待记录不重新打开。删除使条目由已结束变为没有结束时，这个条目的“之前”用条目结束那一刻记下的开工依赖、上车依赖和任务单元是否全部结束，而不用第 2 步记下的结果；“之后”是删除之后的账。不一致的补上对应的依赖变化或 `children-ended`，一致的不补；补的变化记在恢复的那一刻，`blocked.since` 因此从这一刻算起，不往回推。其他条目仍与第 2 步记下的结果比较。
6. 提交之后唤醒订阅者和落地登记，并唤醒改动身份的后台任务。

例如单元 13 已送审，误登记了批准，单元 14 等它批准才能开工。删除这件批准之后，单元 13 回到“Submitted”，单元 14 的依赖变为不满足，追加 `dependency-unmet`，负责单元 14 的会话收到通知。已经发出的通知不收回。

会话登记的落地也可以删除。最近一次上车之后因此没有了落地，而合并段确实在目标分支上的，落地登记随后补上正确的一件。

### 当前状态

当前状态是按次序最近的一件改变状态的事（REQ-ledger-018）。不改变状态的有两种（REQ-ledger-019）：

- `replanned`；
- 按次序，最近一次 `created` 或 `reopened` 之后已经有过 `dispatched`，再来的 `dispatched`。

`EventRecord.ChangesStatus` 给出这个判断的结果，对账核对前一件事时用它跳过，不重新判断（REQ-reconcile-028）。

[移交](#移交)时服务登记的 `dispatched` 也按这个规则判断：单元之前派发过的，它不改变状态，只改变 assignee。

`StepStartedAt` 取 `StatusAt` 和之后按次序最近一次再次派发中较晚的，换 engineer 之后当前这一步因此重新计时（REQ-reconcile-026）。工作项没有自己的派发，先取所属单元按次序最近一次再次派发，再与工作项的 `StatusAt` 比较。

一个条目的推导要读它的全部事件，时间与事件数成正比。列表从每个条目的末尾往回读到第一件改变状态的事为止，通常只读几条，所以在[性能与容量目标](../architecture.md#性能与容量目标)的规模上不需要保存当前状态。

### 依赖是否满足

一条依赖按下面的步骤判断（REQ-ledger-024）：

1. 在被等的条目的事件里，按次序找最近一次 `until` 写的事；`until` 是 `boarded` 的，`landed` 也算。没有就是不满足。
2. 这件事之后出现过 `returned`、`started`、`withdrawn` 或 `reopened` 的，不满足；`until` 是 `boarded` 的，出现过 `unboarded` 也不满足。
3. 其余都满足。计划变更、派发和完成都不影响；`until` 不是 `boarded` 的，上车、下车和落地也不影响。

`until` 是 `boarded` 的依赖等的是对方的合并段在合并列车上或者已经落地。等它的单元叠在对方的合并段后面上车；对方没有落地就离开列车时，后面的合并段随它一起作废，对方重新上车之前重建会缺对方的提交。所以对方下车之后不满足，重新上车或者下车之后由会话登记落地，又满足，等待方照[变化的比较](#变化的比较)收到变化。账只看登记的事件：`train` 已经作废对方的合并段而对方还没有登记 `unboarded` 的这段时间，依赖仍算满足，重建之前核对基点由 skill 规定。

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
| 事件 | 从最近一件事往回，到第一件由会话登记的、改变状态的事为止，其中最近一件种类相同的事 | `commit`、`base`、`branch`、`assignee` 和 `note` 都相同，更正过的用最初登记的版本比较 |
| 补登的事件 | 从 `before` 的前一件事往回，范围同上 | 同上 |
| 带 issue 的条目 | 有同一个 issue、没有结束的条目 | `kind`、`title` 和上级都相同。有一项不同，或者原来的条目已经结束，就是 `issue-taken` |
| 没有 issue 的条目 | 同一个项目里没有结束的条目 | `kind`、`title` 和上级都相同 |
| 决策 | 同一个会话登记的决策 | 全部内容相同，更正过的与最初登记的版本比较 |
| 待定事项 | 同一个会话提出、还没有结果的待定事项 | 全部内容相同 |
| 等待记录 | 同一个会话登记、还开着的等待记录 | 项目、条目、种类、被问的会话和冲突的条目都相同；原因和发生时间不参加比较 |
| agent 归属 | 没有撤销的 agent 归属，不论哪个会话登记的 | 条目、`kind` 和 `ref` 都相同 |

- 更正过的事件或决策，重复登记时与最初登记的版本比较，不看更正后的内容；多次更正也一样。
- 缘由、起因、发生时间、上报的数值和送审的 `base` 不参加比较。它们与原来不同的，仍返回原来那条，不改变它，要改用 `ledger.correct`。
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

一个后台的执行者负责落地、CI 耗时、改动规模和没有算出的合并段提交。它在启动时、被唤醒时和每分钟各运行一次：

1. 从 `ledger_positions` 的位置继续读取 `external.Changes`。遇到 `target-ci-finished`，而且 `attempt` 是第一次的，写入统计信息 `target-ci`，值是结束减去开始（REQ-ledger-031）。重跑的耗时不记，因为它只运行失败的部分。其他种类跳过。
2. 对每个登记过 `boarded` 的单元，按次序取最近一次 `boarded`。它之后没有 `unboarded` 和 `landed` 的，不论当前状态是什么，用它的提交调用 `external.OnTarget`。登记时没能补全的提交，先补全再查，仍然补不全的留到下一次。
3. 在目标分支上的，开写事务，重新检查最近一次 `boarded` 仍是那一次，而且它之后仍没有 `unboarded` 和 `landed`，再登记 `landed`：提交是合并段末端，没有登记人，起因是这次 `boarded`（REQ-ledger-051），用时、变化、[等待记录](#等待记录)的结束和[代码追溯](#代码追溯)的行与会话登记时相同（REQ-ledger-033）。
4. 对 `boarded` 和写了 `base` 的 `landed`，还没有算出 `segment_commits` 的，重新计算。算出之后，在同一个写事务里为用到这些提交、还没有修复提交的落地写入 `origin_trace_fixes`，见[代码追溯](#代码追溯)。
5. 对 `event_sizes` 里还是 `pending` 的，计算[改动规模](#改动规模)。

没有下车就登记了退回、开工或撤回的，合并段仍可能落地。第 2 步不看当前状态，落地照样登记，单元变为“Landed”，次序不对由对账提出。

第 2 步每次检查全部符合条件的单元，不依赖是哪次移动引起的，所以服务停着期间的落地恢复之后也能认出（REQ-operations-017）。读不到外部系统时留到下一次。第 3 步的检查排除了这段时间里会话登记了下车或落地的情况。

压缩合并、变基合并和手工合并改变了提交，合并段末端不会出现在目标分支上，服务认不出来。会话查明之后用 `ledger.record` 登记 `landed`，写目标分支上的提交（REQ-ledger-034）。变基合并这类一次带来几个提交的，同时写 `base`。登记了下车的单元，之后才落地的也由会话登记。

### 合并段的提交

`segment_commits` 说明目标分支上的提交属于哪个单元，供 CI 失败时指出单元，供对账找出不属于任何单元的提交。登记 `boarded` 时调用 `external.SegmentCommits` 计算，结果是从末端可达、从 `base` 不可达的提交。排在前面的合并段漏了登记，或者有人直接推送到目标分支，那些提交都在 `base` 之前，不会算进这个单元。

会话登记 `landed` 时写了 `base` 的，同样计算，结果记在这件 `landed` 上，变基合并留下的几个新提交因此都属于这个单元。没有写 `base` 的不计算，这件事只说明登记的那一个提交属于这个单元，同一次合并带来的其他提交由对账提出。

算不出来的先不写，由后台的执行者补上。登记时读不到外部系统、没能检查 `base`，补算时确定它找不到或者不是末端的祖先的，只记末端一个提交。

`UnitOf` 先找登记的 `landed` 提交，再找 `segment_commits`。同一个单元有几份 `segment_commits` 的末端相同时，只用次序最后的那一份。基点都写对时，不同单元的合并段互不重叠；写错而重叠的，取登记较早的单元，删除写错的上车、重新登记之后归属随之正确。

`UnitsOfSegment` 不看合并段包含哪些提交，只看上车登记的分支和末端提交：分支按名字精确比较，提交用 `SameCommit` 比较，允许其中一个是缩写。之后有没有 `unboarded` 或 `landed`、单元现在是什么状态都不影响结果，所以下车之后作废的合并段也找得到单元。同一个单元有几件 `boarded` 符合的只算一次；几个单元都有符合的 `boarded`，例如误登记，都列出。删除的 `boarded` 不参加；删除之后重新登记的，按新的那件找。

### 改动规模

一件送审或落地的改动规模，是基点到提交的净改动（REQ-ledger-055）。它必须在提交还读得到时算好并保存：返工改写历史、清理分支之后，送审过的提交会从克隆里清除，以后再也算不出来（REQ-ledger-056）。

| 事件 | 提交 | 基点 |
|---|---|---|
| `submitted`，写了 `base` | 送审的提交 | 写明的 `base` |
| `submitted`，没有写 `base` | 送审的提交 | 空，由 `external` 取提交与目标分支分开的位置，`base_derived` 为真（REQ-ledger-058） |
| 服务登记的 `landed` | 对应的 `boarded` 的提交 | 这次 `boarded` 的 `base` |
| 会话登记的 `landed` | 写明的提交 | 写明的 `base`，没有写的没有规模 |

后台的执行者在登记之后立即被唤醒，逐件处理：

1. 没有写提交的送审记为 `no-commits`。没有写 `base`、也没有对应上车的落地记为 `unavailable`。
2. 在事务之外调用 `external.ChangeSize`，得到规模和这一段的全部提交。
3. 开写事务，重新检查这件事没有删除、基点没有又更正过。在同一个项目里别的单元没有删除的 `submitted`、`approved`、`boarded` 和 `landed` 的提交以及 `segment_commits` 里查找第 2 步的提交，找到的单元写进 `foreign_item`。几个单元都有时只记最近登记的一个，基点改到它之后，其余的也就不在这一段里了。写入规模，状态改为 `ready`，追加 `event-sized`。
4. 读不到外部系统的保持 `pending`，下一次再算；提交或基点只存在于浅克隆里或历史不完整、现在算不出来的，也保持 `pending` 重试。提交或基点确定找不到、基点不是提交的祖先或就是提交，或者推算基点时提交与目标分支没有共同祖先的，记为 `unavailable`。

叠加的单元没有写基点时，推算的基点在上游单元的提交之前，规模因此含有上游的改动，`foreign_item` 同样指出来。

### 改动身份

`event_changes` 保存 `submitted`、`approved` 和 `boarded` 事件的改动身份（REQ-ledger-098），作为可选的改动身份比较和审计能力。随仓库规则不在上车时用改动身份要求合并段与批准相同；是否由对账比较由规则文件可选的 `same-change` 决定。它异步计算，不阻塞事件登记、`event_sizes` 和场景核对；旧事件不回溯补算，没有行的既有事件在查询时不显示身份。

输入这样选择：

| 事件 | 基点 `base` | 末端 `tip` |
|---|---|---|
| `submitted` | `event.base` | `event.commit` |
| `boarded` | `event.base` | `event.commit` |
| `approved` | `approved.base`（非空时），否则取当前生命周期内最近送审的 `base` | `approved.commit`（非空时），否则取该送审的 `commit` |

`approved` 的锚点送审是同一事项在最近一次 `created` 或 `reopened` 之后、该 `approved` 之前的最新未删除 `submitted` 事件。没有锚点送审，或者最终 `base`/`tip` 任一为空时，状态是 `no-commits`。

状态和离开方式：

| 状态 | 含义 | 离开方式 |
|---|---|---|
| `pending` | 等待计算，或事件、锚点、`base`/`commit` 更正之后被重置 | 后台计算后写为 `ready`、`no-commits` 或 `unavailable` |
| `ready` | 已算出完整身份，`base`、`tip`、`version`、`rules`、`object_format`、`digest`、`files` 都有值 | 输入更正、锚点送审更正或删除、算法版本或规则集变化时重算或重置 |
| `unavailable` | 外部暂时算不出、超时、`invalid-argument` 或 `unknown-project` | `external-unavailable`、超时和 `unknown-project` 按 30 秒退避重试；`invalid-argument` 在输入变更前不再重试 |
| `no-commits` | 没有锚点送审，或者没有可比较的基点或提交 | 输入更正后重置为 `pending` |

后台任务复用现有 worker/模块的启动停止和空闲判断模式，单独唤醒。它在事务之外调用 `external.ChangeIdentity`，结果返回后在写事务里重新核对事件行未被删除、锚点未变且 `base`/`tip` 未变，只更新仍为 `pending` 且输入相同的行；成功写为 `ready` 并写入完整字段，否则丢弃结果，等待新任务。外部返回 `external-unavailable`、超时或 `unknown-project` 时保留或写为 `unavailable`，30 秒后重试，退避可用测试时钟推进；事件更正或重启后立即可重试。`invalid-argument` 写为 `unavailable`，在输入变更前不再重试，可以记内部原因但不通过 API 暴露细节。调用方取消不写终态。行内 `version` 或 `rules` 与当前常量不同的，后台任务重新计算；重算完成前 `reconcile` 不得把旧身份当作相等。计算失败不使服务启动失败。重启之后 `pending` 和到期可重试的 `unavailable` 行继续执行。

事件 `base` 或 `commit` 更正时，把该事件行重置为 `pending` 并清空 ready 字段；若被更正或删除的是送审事件，还要把以它为锚点的 `approved` 行重置为 `pending`。删除事件时删除其行。其他事件字段的更正不改变身份。重复更正或删除幂等。

每写完一次终态，向 ledger 订阅者发一个 `event-identified` 变更：只在行从 `pending`/`unavailable` 变为 `ready`/`no-commits` 或变为 `unavailable` 终态时发出；重复写相同结果不重复发。

### 计划规模

登记 `dispatched` 和 `replanned` 时，包括换 engineer 时的再次派发，在同一个事务里由单元名下当前状态不是已撤回的工作项得出三个数，作为统计信息记在这件事上（REQ-ledger-060）：

| 名字 | 怎样得出 |
|---|---|
| `plan-work-items` | 工作项的个数 |
| `plan-longest-chain` | 按工作项之间限制开工的依赖连成的最长的链上有几个工作项 |
| `plan-first-batch` | 不依赖同一个单元里其他工作项的有几个 |

只看同一个单元的工作项之间的依赖，等别的单元的不影响这三个数，没有工作项时都是零。依赖不会成环，计算的时间与工作项数和依赖数之和成正比。它们是那一刻账上的情况，写入之后不再改变，所以派发之后补上漏登记的工作项，派发上的数仍是当时的；计划里实际有几个，看会话报的 `plan-declared-items`。

`plan-code-lines`、`plan-review-lines` 和 `plan-files` 是会话上报的固定指标，服务只校验和保存，不按计划内容补算或重算，读取时原样返回；统计接口暂不暴露 `plan-review-lines`。

### 更正

1. 检查参数。改了 `base` 的，在事务之外用 `external.ResolveCommit` 补全，落地的另外算出它包含的提交。
2. 开写事务，重新读取事件或决策，校验新的内容。与现在的完全相同的，直接返回。
3. 把要改的字段原来的内容写进 `corrections`，再改成新的。改了 `base` 的，把改动规模恢复为 `pending`。更正事件的 `base` 或 `commit` 的，把该事件的 `event_changes` 行重置为 `pending` 并清空 ready 字段；更正的是送审事件的，把以它为锚点的 `approved` 行也重置为 `pending`。其他事件字段的更正不改变身份，重复更正和删除幂等。改了会话登记的 `landed` 的 `base` 的，用第 1 步算出的提交在同一个写事务里替换这件事的 `segment_commits`，不保留旧的提交；算不出新提交时先清空，由后台的执行者补上。同一个写事务里删去这件落地在 `origin_traces`、`origin_trace_fixes` 和 `origin_trace_lines` 里的全部行，再按登记落地时的做法重新建行，修复提交取新的 `segment_commits`，都是未尝试，由追溯的执行者重新处理。
4. 事件追加 `event-corrected`，决策追加 `decision-corrected`。不比较推导的结果，因为自报内容不参与推导。
5. 提交之后唤醒订阅者，改了 `base` 或导致事件身份重置的另外唤醒后台的执行者。

### 引入于

[引入于](../../glossary.md)在 `ledger.create` 和 `ledger.update` 的写事务里登记，只读写账，不访问外部系统，GitHub 和 git 读不到时照常登记（REQ-ledger-088、REQ-ledger-091）。

引入于登记在账上，不从 Bug issue 正文的 Introduced by 一节解析：正文是人写的自由文字，写法不一，读取还要 GitHub 可读；账上的登记有固定的写法，写错的单元当场拒绝，修改有前后的记录，对账和统计读到的都是同一份。issue 上的那一节由 architect 照账上的内容写，供人阅读。

| 检查 | 返回 |
|---|---|
| 写在任务或工作项上；`items[]` 里有不是单元的条目，或者有单元自己；`items[]` 为空而 `unknown` 也为空；两者都写了（REQ-ledger-089） | `invalid-argument`，`detail` 写明是哪一项 |
| `items[]` 里的条目不存在，issue 没有登记 | `not-found`、`not-recorded` |

- 引入缺陷的单元可以属于其他项目，写作 `example/lib#8`，通常已经结束。服务不检查它是否在这个单元之前落地，也不检查这个单元的 issue 是不是 Bug：类型只取自快照，登记时快照可能还没有这个 issue。
- `ledger.update` 写了 `introduced_by` 的整份替换，与现在的相同时不算修改。修改追加 `item-updated`，`before` 和 `after` 写整份引入于（REQ-ledger-090）。引入于不能去掉，只能改成别的单元或未查明。
- 单元结束之后照样登记和修改（REQ-ledger-090），因为查清来源可能在落地之后。
- `items[]` 按编号排列，重复的只存一个。

### 代码追溯

[Bug 修复单元](../../glossary.md)落地之后，服务对这次落地的[修复提交](../../glossary.md)做一次[代码追溯](../../glossary.md)，结果存进 `origin_traces`、`origin_trace_fixes` 和 `origin_trace_lines`（REQ-ledger-092）。只做一次：结果长期保留，统计和对账只读存好的，以后不再追溯，返工改写历史、清理分支之后也不受影响（REQ-ledger-094）。

服务第一次以有这项功能的版本启动时，把账上最大的条目编号记进 `ledger_positions`，作为 `OriginsFrom`，新装的服务记为零。只有编号更大的单元参加追溯和[对账](design-reconcile.md#缺陷来源)（REQ-ledger-096）：之前建立的单元没有登记引入于，追溯了也无从比较。

登记 `landed` 的写事务里，不论是会话登记还是服务登记，单元的编号大于 `OriginsFrom`、有 issue 的，就为这次落地写一行 `origin_traces`，状态是 `pending`，并把修复提交逐个写进 `origin_trace_fixes`，状态是 `untried`。修复提交这样定出：

| 落地 | 修复提交 |
|---|---|
| 服务登记的 | 引起它的那次 `boarded` 的 `segment_commits` |
| 会话登记、写了 `base` 的 | 这件落地自己的 `segment_commits` |
| 会话登记、没有写 `base` 的 | 落地写的那一个提交 |

`origin_traces.detail` 在修复提交已经定出时是“not traced yet”，否则是“fix commits not known yet”。合并段的提交那时还没有算出的，先只写 `origin_traces`，修复提交在后台执行者补上 `segment_commits` 的同一个写事务里写入，`detail` 同时改为“not traced yet”。修复提交在建行时抄下一份，之后删除那次 `boarded`，追溯不受影响。建行时不看 issue 的类型，因为类型取自快照，登记落地时快照里可能还没有这个 issue；类型不是 Bug 的单元的行不会被追溯，查询和统计也不列出。

追溯由单独的一个后台执行者负责，不与登记落地的执行者共用，因为追溯可能要几分钟，不能推迟落地的登记。它在启动时、登记了 `landed` 之后和每分钟各运行一次：

1. 开只读事务，取状态是 `pending`、已经有修复提交的 `origin_traces`，按事件编号排列。用 `external.Facts` 取快照里 issue 的类型，只处理类型是 Bug 的单元的；快照里还没有这个 issue 的，留到以后。
2. 在事务之外，对一件落地的修复提交逐个调用 `external.Blame`：先是 `untried` 的，再是 `pending` 的，后者按上一次尝试的时刻从早到晚，所以排在后面的提交不会一直轮不到。每次最长 30 秒；一件落地每一轮合计最长 2 分钟，到时还没有轮到的提交保持原来的状态，不算超时。
3. 开写事务，重新检查这件落地没有删除、它的修复提交在这期间没有重建，有变化的结果作废。按第一张表写入这一轮每个修复提交的结果和尝试的时刻，再按第二张表得出整件落地的结果。
4. 一件落地失败不影响其他落地，下一轮照常处理。

每个修复提交的状态（REQ-ledger-093）：

| 情况 | 这个修复提交 | `detail` |
|---|---|---|
| 还没有调用过 `Blame` | `untried` | 空 |
| `Blame` 返回写入的提交，可以是空列表 | `ready`，`timeouts` 清零 | 空 |
| `invalid-argument`，合并提交 | `unavailable` | “merge commit” |
| `invalid-argument`，提交确定已不在 | `unavailable` | “commit no longer exists” |
| 超时 | `pending`，`timeouts` 加一；加到 3 的改为 `unavailable` | “timed out (30 seconds)”，改为 `unavailable` 时是“timed out 3 times” |
| 登记的克隆历史不完整，读不到外部系统，git 失败 | `pending`，`timeouts` 不变 | git 给出的原因 |

`timeouts` 是尚未被算好清零的超时次数：同一修复提交累计第三次超时改为算不出；非超时的待算不计也不清零；算好清零。

整件落地的结果由各修复提交得出：

| 各修复提交 | 整件落地 | `detail` |
|---|---|---|
| 修复提交还没有写入，或者有 `untried` 或 `pending` 的 | `pending`，在全部修复提交都有结果之前一直如此 | 第一个 `pending` 的提交的原因；只剩 `untried` 的写“not traced yet”；还没有修复提交的写“fix commits not known yet” |
| 都是 `unavailable` | `unavailable` | 各提交的原因，例如“merge commit” |
| 都有结果，`ready` 的提交的 `Blame` 都返回空列表 | `unavailable` | “no changed or deleted lines”，没有改掉或删掉的行 |
| 都有结果，有 `ready` 的提交返回了写入的提交 | 把这些写入的提交用 `UnitOf` 对到单元，去掉对到单元自己的行，那是同一个合并段里后面的提交改了前面提交的行，不是缺陷的来源。还有行的为 `ready`；没有行的为 `unavailable` | `ready` 为空；`unavailable` 是“all changed lines were written by this unit”，改删的行都由本单元写入 |

整件是 `ready` 时，`unavailable` 的提交连同原因照列在 `fixes[]` 里，单元只由 `ready` 的提交得出。整件的 `traced_at` 在得出 `ready` 或 `unavailable` 时写入得出的时刻，`pending` 时写入最近一次尝试的时刻，还没有尝试过的为空。

`ready` 和 `unavailable` 不再改变，只有两种情况例外：删除这件落地的，它在三张表里的行一起删去；更正会话登记的落地的 `base` 的，修复提交变了，见[更正](#更正)，删去三张表里的旧行，按登记落地时的做法重新建行。单元的其他落地都不受影响。

单元重新开始之后再次落地的，每次落地各有一份追溯，以前的保留（REQ-ledger-095）。`current` 不保存，读取时取单元按次序最近一次落地的那一份。对账用 `current` 的那一份；统计按期间里最近一次落地取对应的那一份，它不一定是 `current`。删除较晚的那次落地之后，较早的一份自动成为当前的，它的结果不受影响；能删除的只有会话登记的落地，服务登记的不能删除（REQ-ledger-046）。重新开始而还没有再次落地的，当前的仍是原来那一次。

### 等待记录

等待记录说明一个条目或一个会话停在哪里、在等什么（REQ-ledger-066）。它不参与当前状态和依赖的推导，登记时追加一条 `wait-started` 变化，结束不追加；[reconcile](design-reconcile.md#时限) 按它扣除所属条目的计时。

登记和结束各用一个写事务：先检查参数，把条目和会话名换成编号；再开写事务，重新读取条目的当前状态和已有的等待记录，检查状态的限制和重复，然后写入。当前状态在事务里重新判断，所以与开工的登记同时到达时，以先取得写锁的为准：开工在先的，这次登记被拒绝；登记在先的，开工随即把它结束。

服务在登记事件和删除事件的同一个写事务里，按写入之后的账结束等待记录。结束的时刻是这次写入的时刻，`ended_by` 为空，`ended_how` 是 `service`：

| 写入 | 结束哪些 |
|---|---|
| 条目登记了 `started` 或 `boarded`，包括补登的 | 这个条目上开着的 `load`、`conflict` 和 `external`（REQ-ledger-074）。`answer` 不结束，开工之后仍可能在等答复 |
| 写入之后条目已结束 | 这个条目上开着的全部等待记录（REQ-ledger-075） |
| 写入之后单元已结束 | 单元下面没有结束的工作项上开着的全部等待记录。这些工作项不会再有人推进，与[依赖是否满足](#依赖是否满足)对它们的处理相同 |

单元开工不结束它的工作项上的等待记录，工作项自己开工才结束。不属于任何条目的 `answer` 只由会话结束。

已经结束的等待记录不再打开（REQ-ledger-076）：条目重新开始，或者删除了使它结束的那件事，它都保持已结束；仍要等的，会话另登记一条。等待记录没有删除和更正，登记错的先结束，再登记正确的。

起因写 `wait` 的，指向的等待记录必须存在，而且它登记开始的时刻不晚于这件事登记的时刻（REQ-ledger-078）。

### 移交

`session.handover` 和 `session.retire` 调用 `HandOver`，在 `session` 的写事务里执行，登记时刻都用传入的 `at`，变化的登记人是 `by`（REQ-ledger-102）。写入用与[登记一件事](#登记一件事)相同的推导、比较和变化追加，在调用方的事务里做；提交之后的唤醒由返回的 `AfterCommit` 做。

`to` 不为零时：

- owner：全部项目里 `owner` 是 `from` 的任务和单元，已结束的在内，改为 `to`；每个条目追加一条 `item-updated` 变化，格式与 `ledger.update` 相同，`fields` 只有 `owner`，登记人是 `by`。工作项没有自己的 owner，不动。
- assignee：推导出的 assignee 是 `from`、`Dispatched` 为真的单元，已结束的在内，由服务登记一次 `dispatched`，`assignee` 写 `to`，登记人为零，`note` 写明从哪个会话移交给哪个会话、由谁执行；`items.assignee` 的缓存随之刷新，工作项取所属单元的。`Dispatched` 为假的，即重新开始之后还没有再派发的，不登记。这件 `dispatched` 按[当前状态](#当前状态)的规则不改变状态，已结束的条目照旧被跳过，所以不提出次序和计时的异常；登记人为零，不核对自报内容；没结束的单元当前这一步从这一刻重新计时，与手工换 engineer 相同。
- 等待记录：`from` 登记的开着的等待记录，登记人改为 `to`，编号、开始时刻、原因和发生时间不变；问 `from` 的开着的等答复记录，被问的会话改为 `to`。改写之后等自己的，即登记人和被问的会话都是 `to` 的，以及改写之后与同一登记人已有的开着的记录完全相同的（REQ-ledger-071），不改写，由服务结束这一条，结束时刻是 `at`，与[等待记录](#等待记录)里服务结束的写法相同；那个登记人原有的记录不变。已经结束的等待记录不动。
- 待定事项：`from` 提出、还没有结果的只计数，不改，仍记在 `from` 名下。

事件、决策、待定事项的登记人，已结束的等待记录，agent 归属和已有变化的登记人都不改。

`to` 的编号为零时什么都不写：`from` 是没结束的条目的 owner、是 `Dispatched` 为真的没结束单元的 assignee，或者有它登记的、问它的开着的等待记录的，返回 `invalid-state`，`detail` 写明各有多少；否则只填 `Ended`，即仍写着它是 owner 或 assignee 的已结束条目数。

### 用时

登记一件改变状态的事时，写入它与前一件改变状态的事之间的用时，名字是 `<前一件事>..<这件事>`，例如 `started..submitted`，单位是秒（REQ-ledger-030）。

- 两件事有一件是补登的，不写，因为登记的时刻不是发生的时刻（REQ-ledger-017）。补登也不改动已经写入的用时。
- 删除一件事之后，这个条目的用时按剩下的事件重新计算，所以它前后的两段合成一段。计算时每件事只看在它之前登记的事，后来补登的不去掉已有的用时，结果因此与没有登记过删除的那件事时相同。
- 不改变状态的事不写用时，也不把一段分成两段。开工之后换了 engineer，`started..submitted` 仍从第一次开工算到送审。
- 用时按登记的时刻计算，不看写明的发生时间，因为发生时间是会话自己写的。
- 用时是两个时刻的差，不减去等依赖和待定事项的时间。
- 平时用时取中位数，记录是偶数条时取中间两条的平均值（REQ-dashboard-010）。

## 错误与失败语义

错误的格式和状态码见[错误模型](../architecture.md#错误模型)。识别调用者和项目的错误见 [session](design-session.md#错误与失败语义)，登记事件的校验见 `ledger.record`。其余如下：

| 错误码 | 什么时候 |
|---|---|
| `invalid-argument` | 缺少必填的参数，写了这种事件或条目用不到的参数，取值不在范围内，上下级不符合三层关系，给任务写了依赖，`until` 或 `blocks` 用在不适用的条目上，`base` 不是 `commit` 的祖先，起因不可能成立，发生时间晚于登记的时刻，固定名字的数值用错了地方或者超出范围，同一批里有两项相同的条目，要删除的事件不能删除，要更正的内容不能更正，文字不合账上文字的写法或超过上限（REQ-ledger-105）；等待记录挂在不适用的条目或状态上，等待对象是自己，结束的时间早于开始，调用者不能结束这条等待记录；agent 归属登记到任务上，编号的写法不对，编号已登记到另一个条目，撤销没有写原因；引入于写在任务或工作项上，写的条目不是单元或者是单元自己，单元和未查明都没有写或者都写了 |
| `issue-taken` | 建立或修改时，issue 已对应另一个条目，同一批里两个条目写了同一个 issue 也算 |
| `dependency-cycle` | 建立或修改之后会互相等待 |
| `not-found` | 条目、事件、决策、待定事项、等待记录或 agent 归属的编号不存在 |
| `already-resolved` | 待定事项已经有另一个结果 |
| `invalid-state` | `owner`、`assignee` 或被问的会话写的是已经注销的会话（REQ-ledger-101）；`detail` 写明它已经注销、移交给了哪个会话，没有移交的写没有。移交出去的写 `session.CurrentOf` 给出的最后接手的会话，移交链上最后一个会话只注销、没有移交的，写现在没有会话接手它的工作。`ledger.record` 和 `ledger.start_wait` 在只读事务里查会话，写入的事务里再用 `CurrentOf` 核对一次，两次之间注销的同样拒绝 |

- 失败的调用不留下任何内容。没有得到应答的，用同样的参数重试。
- 读不到 GitHub 和 git 时，登记和查询都照常，不返回 `external-unavailable`。落地的登记推迟到恢复之后。
- 执行者处理一条外部变化失败时，位置不前移，下一次重新处理。

## 并发与事务边界

- 登记、修改、更正、落地登记和写入改动规模各用一个写事务。条件在事务里重新检查，事务之外得到的只有提交是否存在、合并段包含哪些提交和改动有多大。
- 等待记录的登记和结束各用一个写事务。服务结束等待记录与引起它的登记或删除在同一个写事务里，所以条目开工之后，查询不会看到它上面还开着等负载的记录。
- agent 归属的登记和撤销各用一个写事务，与它追加的变化一起提交。同一个编号的两次登记同时到达时，后取得写锁的一方看到先登记的那条，按重复或登记到另一个条目处理。
- 同一个条目的两次登记先后执行，次序由取得写锁的先后决定，不比较 `at`。`at` 早于前一件事时，用时记为零。
- 查询在只读事务里执行，一次返回的内容是同一时刻的。
- 落地登记和改动规模由同一个执行者处理，不与自己并发。计算规模期间这件事删除或者又更正了基点的，结果作废，按现在的内容重算。它与会话的登记并发时，以事务里重新检查的结果为准。
- 改动身份由单独的后台任务计算，不阻塞事件登记、改动规模和场景核对，也不与已有执行者共用。外部计算在事务之外调用；写入前在写事务里重新检查事件未删除、锚点未变、`base`/`tip` 未变且行仍为 `pending`，与更正、删除或锚点变化并发时以写事务里看到的为准，作废的结果丢弃后等待新任务。
- 代码追溯由自己的执行者逐件落地处理，不与自己并发。`Blame` 在事务之外调用，写入之前在写事务里重新检查落地和修复提交，所以与删除、更正同时发生时，以写事务里看到的为准。
- `AddDecision` 和全部读取方法加入调用方的事务，不自行提交。`AddDecision` 不追加变化。
- `HandOver` 在 `session` 的写事务里执行，不自行提交；事务回滚时账上什么都不留下。写入追加的变化在事务提交之后由 `AfterCommit` 唤醒读账的变化的一方。
- `RaiseSessionQuestion` 和 `ResolveSessionQuestion` 也加入调用方的写事务，不自行提交；服务提出的问题不挂条目，不使任何条目的计时暂停。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 条目、依赖和它们的工具 | 已实现 | `internal/ledger/items.go`、`internal/ledger/update.go`、`internal/ledger/refs.go` |
| 事件的登记、补登、删除和重复识别 | 已实现 | `internal/ledger/record.go`、`internal/ledger/delete.go`、`internal/ledger/write.go` |
| 当前状态、依赖和变化的推导 | 已实现 | `internal/ledger/derive_status.go`、`internal/ledger/derive_deps.go`、`internal/ledger/derive_diff.go`、`internal/ledger/queries.go` |
| 决策和待定事项 | 已实现 | `internal/ledger/decisions.go`、`internal/ledger/pendings.go` |
| 服务提出的关于会话的问题 | 已实现 | `internal/ledger/session_question.go`、`internal/ledger/migrations/sqlite/0011_pending_session.sql`、`internal/ledger/show.go` |
| 落地登记和合并段的提交 | 已实现 | `internal/ledger/landing.go`、`internal/ledger/landing_changes.go`、`internal/ledger/landing_check.go`、`internal/ledger/segments.go` |
| 按合并段找单元（`UnitsOfSegment`） | 已实现 | `internal/ledger/types.go`、`internal/ledger/segment_recipients.go` |
| 项目里未结束单元的 assignee（`OpenUnitAssignees`） | 已实现 | `internal/ledger/types.go`、`internal/ledger/open_unit_assignees.go` |
| 缘由、起因、发生时间和更正 | 已实现 | `internal/ledger/record.go`、`internal/ledger/correct.go`、`internal/ledger/show.go` |
| 用户的决定 | 已实现 | `internal/ledger/decisions.go`、`internal/ledger/correct.go`、`internal/ledger/show.go` |
| 条目修改前后的内容 | 已实现 | `internal/ledger/history.go`、`internal/ledger/history_created.go`、`internal/ledger/history_update.go` |
| 改动规模和计划规模 | 已实现 | `internal/ledger/sizes.go`、`internal/ledger/size_worker.go`、`internal/ledger/plan_size.go`、`internal/ledger/show.go`、`internal/ledger/landing.go` |
| 改动身份 | 已实现 | `internal/ledger/changes.go`、`internal/ledger/change_worker.go`、`internal/ledger/migrations/sqlite/0010_event_changes.sql`、`internal/ledger/show.go` |
| 用时和统计信息 | 已实现 | `internal/ledger/timing.go`、`internal/ledger/derive_diff.go`、`internal/ledger/write.go`、`internal/ledger/stats.go`、`internal/ledger/landing_changes.go` |
| 移交（`HandOver`） | 已实现 | `internal/ledger/handover.go`、`internal/ledger/types.go` |
| 等待记录 | 已实现 | `internal/ledger/migrations/sqlite/0005_waits.sql`、`internal/ledger/waits.go`、`internal/ledger/wait_tools.go`、`internal/ledger/types.go`、`internal/ledger/tables.go`、`internal/ledger/load.go`、`internal/ledger/stats.go`、`internal/ledger/tool.go`、`internal/ledger/wire.go`、`internal/ledger/show.go`、`internal/ledger/record.go`、`internal/ledger/reported.go`、`internal/ledger/events.go`、`internal/ledger/correct.go`、`internal/ledger/items.go`、`internal/ledger/update.go`、`internal/ledger/write.go` |
| 登记等待记录时追加 `wait-started`，`WaitFilter.ID` 按编号过滤 | 已实现 | `internal/ledger/types.go`、`internal/ledger/load.go`、`internal/ledger/wait_tools.go`；测试 `internal/ledger/wait_started_test.go` |
| load 等待记下登记时的本机负载 | 已实现 | `internal/hostload/`、`internal/ledger/migrations/sqlite/0012_wait_host_load.sql`、`internal/ledger/tables.go`、`internal/ledger/types.go`、`internal/ledger/wait_tools.go`、`internal/ledger/wire.go`、`internal/ledger/module.go`、`internal/ledger/service.go`、`internal/notify/recipients/text.go` |
| agent 归属 | 已实现 | `internal/ledger/agent_links.go`、`internal/ledger/migrations/sqlite/0007_agent_links.sql` |
| 引入于和代码追溯 | 已实现 | `internal/ledger/introduced_by.go`、`internal/ledger/introduced_by_show.go`、`internal/ledger/migrations/sqlite/0008_introduced_by.sql`、`internal/ledger/traces.go`、`internal/ledger/trace_worker.go`、`internal/ledger/traces_show.go`、`internal/ledger/traces_landing.go`、`internal/ledger/traces_delete_correct.go`、`internal/ledger/migrations/sqlite/0009_origin_traces.sql`、`internal/ledger/show.go` |
| 回放和统计用的读取：`EventsBetween`、`StatusAt`，`Waits` 和 `Pendings` 的时间段，按结束时刻筛选的 `List`，事件的更正时刻 | 已实现 | `internal/ledger/between.go`、`internal/ledger/queries.go`、`internal/ledger/waits.go`、`internal/ledger/pendings.go`、`internal/ledger/decisions.go`、`internal/ledger/decision_corrections.go`、`internal/ledger/stats.go` |

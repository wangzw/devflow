# Dashboard

## 问题陈述

用户不会一直看着各个会话。[Dashboard](../../glossary.md) 让用户在一处看到有什么事在等人处理、工作进展到哪里、大概还要多久，并能事后审计会话自己作的决定。

## 范围

- 首页在八个区块之前有一条顶部总览条，汇总 Needs you、Active anomalies、Open tasks、Open units、In progress、Returned、Waiting、Blocked、Unusually long、Decisions changed 和 Sessions flagged 的数量，点击某一项只展开、滚动并聚焦对应区块，不新增请求、不改地址或过滤条件。首页从上到下分为 Needs you、Agent anomalies、Tasks、Units、Trains、Sessions、Decisions 和 Statistics 八个区块，显示待定事项、由会话处理的异常及其收敛汇总、未结束的任务和单元、合并列车的 target 状态和最近落地、开着的[等待记录](../../glossary.md)、统计信息、最近 7 天结束的条目、按用户、Agent 和异常说明分类的决策和会话，哪个会话没有收到[遥测](../../glossary.md)，以及各会话最近一次查询通知的时间和[唤醒](../../glossary.md)状态。Trains 面板通过 observe 的同源只读 HTTP API 显示合并列车；观察面与合并列车缺省启用，面板默认就有数据，显式设置 `observe.enabled: false` 时显示安全不可用状态，不伪造数据，不影响其他区块和既有接口。Needs you 只列待定事项，异常单列在 Agent anomalies，通知处理器[搁置](../../glossary.md)的、认不出项目的变化也列在 Agent anomalies。Needs you、Agent anomalies、Tasks 和 Decisions 默认收起，标题显示条数或语义计数，展开后显示原有内容；Units 的卡片默认显示摘要，展开后显示详情。Units 看板按优先级呈现列：Queued 和 In progress 默认展开，In review、Ready to land 和 Done, last 7 days 有卡片时默认收起，零计数列紧凑显示；看板前汇总 Top blockers，Tasks 行显示 blocked 数量，卡片上的 issue 标识保持单行，单项目视图下省略重复的项目前缀。单元超过平时用时 5 倍时在卡片摘要和 Tasks 展开的单元行显示“Unusually long (5× usual)”；Tasks 的任务行和“Units without a task”行显示各列状态明细和内部的“View units”链接，Units 卡片详情在任务仍存在时提供“View task”内部链接；只选一个项目时省略属于该项目的重复项目徽章，并把页面生成的 issue 标识缩短为 `#N`；Sessions 默认只列需要关注的会话，健康会话收在默认收起的“Healthy sessions (N)”里。列的次序和列内次序不变，不增加移动端专项要求。
- 页面按区块的规范化数据和实际显示的相对时间文字判断变化，只构建和局部更新变化的区块；刷新保持焦点、滚动、打开的内容和提示，任一区块渲染失败时不改动线上内容。
- 页头吸顶，读取状态和失败提示在任意滚动位置可见，并提供暂停/恢复自动刷新、手动刷新和“Changed since last viewed”标记。
- 页面提供跳到主内容的链接、唯一的页头回放链接和清晰可见的键盘焦点，状态和提示颜色满足 WCAG AA 对比度，进度条有可见文字明细，汇总控件有可访问名称，并支持减少动态效果。

### 范围之外

- 答复和操作，用户在任意一个会话里告诉 Agent。
- Dashboard 上的回放页面，见[回放](prd-replay.md)。
- 主动提醒用户，例如邮件和系统通知。
- 移动端专有适配：不新增移动端断点、触控尺寸、列布局或移动端验收项，只保留现有桌面布局和 360px 自然响应式行为。

## 参与者

- 用户：只看，没有修改的权限。

## 功能需求

### REQ-dashboard-001

Dashboard 不得提供任何修改。

只读交互可以包括切换项目、展开或收起内容、选择决策分类筛选、暂停或恢复自动刷新、手动刷新、标记已查看和跳转；它们只发 GET 或不发请求，不写账、异常或外部系统（REQ-dashboard-045、REQ-dashboard-046）。

- **验收**：页面上没有能改变账、异常或外部系统的操作，只有切换项目、展开或收起内容、选择决策分类筛选、暂停或恢复自动刷新、手动刷新、标记已查看、跳到主内容和跳到 issue 与回放的链接；这些操作只产生 GET 或没有请求，账不变；向它提交修改的请求被拒绝。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-002

Dashboard 必须在一页里显示本机的全部项目；不限定项目时每条仍显示项目徽章和完整的 issue 前缀（REQ-dashboard-047）。

- **验收**：两个项目各有一个待定事项和一个进行中的单元，首页都列出，并写明属于哪个项目，每个条目的项目徽章和 `owner/repo#N` issue 前缀保持完整。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-003

用户必须能只看其中一个项目；属于所选项目的条目不再重复显示项目徽章，页面生成的 issue 链接和引用显示为 `#N`，完整 issue 保留在链接的 accessible name 或文本引用的 `title` 中，跨项目的依赖目标、等待对象和链接仍保留完整 `owner/repo#N` 前缀，不单独显示项目徽章，`issueHref` 的链接地址不变（REQ-dashboard-047）。

- **验收**：选定 example/app 之后，各区块只有 example/app 的内容，项目导航里仍能看到全部已登记项目；属于 example/app 的条目没有重复的 `.project` 徽章，issue 链接显示为 `#N` 且 accessible name 和 `title` 保留完整 issue，外部链接的 `href`、`target` 和 `rel` 不变，依赖或等待的对象属于其他项目时仍保留完整 `owner/repo#N` 前缀，不单独显示项目徽章。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-004

Dashboard 默认每 5 秒自动刷新一次；暂停只跳过自动刷新，正在进行的请求按原语义完成，恢复后不立即发请求、等下一个周期；手动刷新在没有进行中的请求时立即发一次 GET，暂停时也允许，不改变暂停状态和周期；5 秒周期、10 秒超时和进行中请求的合并语义不变（REQ-dashboard-045）。

- **验收**：打开页面不操作，会话登记送审，5 秒之内页面显示“Submitted”；点击“Pause refresh”后推进时间不再发请求，已在进行的请求继续完成，释放后等下一个 5 秒周期才请求；点击“Refresh now”只发一次 GET，已有请求进行中时不叠加，一次读取超过 10 秒仍按失败处理。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-005

Dashboard 必须把等人处理的事排在工作进展之前，区块按固定次序排列；Trains 面板位于 Units 之后、Sessions 之前。

Needs you、Agent anomalies、Tasks 和 Decisions 默认收起和显示条数或语义计数的行为见 REQ-dashboard-040、REQ-dashboard-042。刷新按区块局部更新，不改变区块次序和各区块的状态（REQ-dashboard-044）。顶部总览条位于八个区块之前，不属于 `main > section`，不改变区块的次序（REQ-dashboard-047）。

- **验收**：页面从上到下依次是 Needs you、Agent anomalies、Tasks、Units、Trains、Sessions、Decisions 和 Statistics，Agent anomalies 紧跟 Needs you，Trains 位于 Units 和 Sessions 之间；顶部总览条在这八个区块之前，八个区块的数量和次序保持不变；刷新前后次序不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-006

“Needs you”默认收起，标题显示没有结果的待定事项条数；展开后列出全部没有结果的待定事项，写明问题、背景、选项、建议、提出人、哪些条目在等和等了多久，不列出异常；没有待定事项时标题显示 `(0)`，展开后只显示一行“Nothing is waiting for you.”，即使存在异常也一样。被待定事项挡住的条目仍按 REQ-dashboard-011 在其区块显示。

- **验收**：登记一个属于单元 19 的待定事项，最上面的 Needs you 默认收起并显示条数 1，展开后显示问题、背景、选项、建议、单元 19 和已经等了多久，不显示异常；登记结果之后，它在展开后的区块里消失，标题条数变为 `(0)`；没有待定事项时标题显示 `(0)`，展开后只显示一行“Nothing is waiting for you.”，存在异常时也一样；被待定事项挡住的条目仍在 Units 和 Tasks 里显示挡住它的原因。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-008

“Tasks”默认收起，标题显示条数，口径是过滤后的任务行数，加上存在“Units without a task”行时的 1 行；展开后按任务列出没有结束的任务，每行写明 issue 链接、标题、owner、进度条、进度条旁与 `aria-label` 分解一致的可见文字明细（例如 `2 Done, 1 Ready to land, 1 In progress, 2 Queued`，没有单元时为 `No units`）、已落地与单元总数的文字，并显示任务上开着的等待记录；渲染这行的单元里有 `blocked` 非空的单元时，摘要显示 `N blocked`，N 是被挡住的不同单元数，为 0 时不显示，“Units without a task”行也按 `active.units` 用同一口径显示；每行还能展开查看任务的全部单元及各自的状态、会话、用时或被什么挡住，展开后的单元行保持原有内容。任务行和“Units without a task”行的摘要还显示 `Unit status: ...` 状态明细（按 Done、Ready to land、In review、In progress、Queued、Other 的次序只列非零列，任务行用 `all_units`，根级行用 `active.units`，没有单元时省略）和内部的“View units”链接；点击链接展开并滚动、聚焦对应单元卡片，不触发任务行开合，也不隐藏其他任务或单元（REQ-dashboard-047）。没有任务，也没有任务之外的未结束单元时，标题显示 `(0)`，展开后只显示“No open task.”。进度不只靠颜色表达（REQ-dashboard-046）。


- **验收**：任务有六个单元，两个已落地，Tasks 标题显示条数 1；展开后一行显示两个已落地和总数 6，进度条分成与六个单元对应的六段，并按单元在看板上所在的列着色，旁边显示与 `aria-label` 一致的可见文字明细；任务有被挡单元时这一行摘要显示 `N blocked`，与展开后的被挡单元数一致，没有被挡单元时不显示，“Units without a task”行也按同样口径显示并带可见文字明细；再展开这一行之后列出全部六个单元，包括已落地、已完成和撤回的；任务没有状态和用时。任务行的摘要显示按列次序排列的非零状态明细，例如“Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued”，以及“View units”链接，点击后展开 Units 看板、打开对应的折叠和收起列并聚焦第一张匹配的单元卡片，页面不发请求、地址不变；没有单元的根级行不显示状态明细。有一个没有上级的单元时 Tasks 的条数增加 1，最后一行是“Units without a task”；没有任务时标题显示 `(0)`，展开后只显示“No open task.”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-009

不属于任务的未结束单元，必须作为“Tasks”的最后一行“Units without a task”列出，并显示在 Units 看板的对应列里。这一行的摘要显示 `active.units` 的状态明细和通向 `#units` 的“View units”内部链接，点击后定位到根级单元卡片，不触发该行开合（REQ-dashboard-047）。

- **验收**：有一个任务和一个没有上级的单元，Tasks 的最后一个可展开行标题是“Units without a task”，展开后列出这个单元；这一行显示状态明细和“View units”链接，点击链接展开并聚焦匹配的根级单元卡片；没有这样的单元时这一行不显示。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-010

看板和任务展开内容里写的平时要多久，必须是同一阶段的平时用时；记录不满 5 次时写“no usual duration”。未结束、没有被 blocked 且 `usual_seconds` 为正的单元，从 `status_at` 到 `now` 的已用时间达到平时用时的 5 倍时，在 Units 卡片摘要和 Tasks 展开单元行的状态标签之后显示“Unusually long (5× usual)”，不改变原有时长字段和“no usual duration”规则，也不标已结束、被 blocked 或没有平时用时的单元（REQ-dashboard-047）。

- **验收**：进行中的单元卡片摘要显示已经停留的时长和开工到送审用时的中位数；这一段只有 4 次记录时显示“no usual duration”；已用时间等于平时用时 5 倍的未结束未 blocked 单元在卡片摘要和 Tasks 展开单元行都显示“Unusually long (5× usual)”，略低于 5 倍、没有平时用时、已结束或被 blocked 的单元不显示。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-011

下一步被依赖或待定事项挡住的单元，必须用在等什么代替用时，并在摘要里显示 blocked 数量；待定事项写明在等哪个决定，依赖在展开的 Units 看板卡片详情里从 `blocked[].item` 给出目标 issue 的链接和标题，不能靠解析说明文字里的编号；Tasks 展开的单元行写明说明文字。Units 看板顶部的 Top blockers 从当前项目范围内看板使用的单元级 `blocked[]` 聚合：`blocked[].item` 存在时按目标条目聚合，显示目标 issue 的链接和标题；`item` 为空时按 `blocked[].text` 的原文聚合，只显示文字，不生成链接，也不从文字里解析 issue 编号；标题写不同 blocker 的数量，每项写被它挡住的不同单元数。卡片详情保留每条 blocked 明细和完整说明文字；卡片摘要、Tasks 任务行和“Units without a task”行显示被挡单元的数量，单项目视图下同项目的 issue 文案用 `#N`（REQ-dashboard-025、REQ-dashboard-043）。

- **验收**：已派发、等单元 17 落地的单元在摘要里显示非零的 blocked 数量，展开详情后显示 blocked 标记和目标 issue 的链接及标题，Tasks 展开的行写明“waiting for Unit 17 to land”；展开卡片详情后，等用户决定的显示“Waiting for a decision: ”和问题；说明文字匹配不上时仍能链接到 `blocked[].item` 的目标 issue；Top blockers 按目标条目或精确文字汇总当前项目的阻塞，显示链接或文字、标题和挡住的不同单元数，排序稳定，卡片和展开单元行仍保留完整明细；单项目视图下同项目的 issue 显示 `#N`，全部项目视图保留完整的 `owner/repo#N`。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-012

“Agent anomalies”必须是位于“Needs you”之后的独立区块，默认收起，标题按语义显示活跃异常数和 7 天收敛情况：有合法 `anomaly_summary` 时写 `Agent anomalies (active A)`，7 天窗口 `cleared + dismissed > 0` 时追加 ` · 7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 ` · main <可读种类>`；`active` 为 0 且 7 天窗口 `raised`、`cleared`、`dismissed`、`recurring` 全部为零时显示 `(0)`。缺少或畸形 `anomaly_summary` 的旧数据回退为当前过滤后的异常条数 `(N)`，N 大于 0 时也显示 `(N)`。展开后先显示“These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.”，再显示 7 天和 30 天的收敛汇总（`Raised`、`Cleared`、`Dismissed`、`Recurring`、按种类、`Top dismiss reasons`）、`Rule improvement signals`，然后按项目和种类及接收者把当前异常折叠分组，每组默认收起，组摘要写明项目、种类、活跃数、负责接收者和最早出现的年龄分级。组内卡片去重并写明种类、发现时间、所属条目或 issue、接收者（显示为“Handled by”）、最近登记的活动、年龄分级（`fresh`、`aging`、`stalled`、`unknown`）、下一步和关闭条件、重现次数、相关说明原因及改进跟踪；区块说明这些异常由会话处理，不是用户的任务，未分配异常等待会话接手；每张卡片按接收者显示活动状态“Active, handled by session”或“Active, no session assigned yet”，没有接收者时接收者显示“None”并标出 `Unassigned`，下一步写“Assign an owner or assignee session to handle it.”；没有异常且没有历史时，展开后显示说明和一行“No anomalies.”。主页面只显示当前的异常和由历史汇总出的收敛信息，已说明或已清除的异常明细在回放页面里。

- **验收**：区块的 id 是 `#anomalies`，紧跟在 Needs you 之后，默认收起；有合法 `anomaly_summary` 时标题以 `Agent anomalies (active A)` 开头，7 天窗口 `cleared + dismissed > 0` 时追加 ` · 7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 ` · main <可读种类>`，`active` 为 0 且 7 天窗口 `raised`、`cleared`、`dismissed`、`recurring` 全部为零时显示 `(0)`；缺少或畸形 `anomaly_summary` 时回退为当前过滤后的异常条数 `Agent anomalies (N)`，N 大于 0 时也显示 `(N)`；展开后先出现不与未分配异常矛盾的说明，再出现 `Convergence` 的 `Last 7 days` 和 `Last 30 days` 两个窗口、按种类和主要说明原因、规则改进信号，没有重复说明原因时写“No repeated dismissal signal.”；当前异常按项目、种类和接收者折叠分组，接收者顺序不同归入同组，未分配异常单独成组，组默认收起、可点击或键盘展开，刷新和出错回滚后保持状态；同一项目、种类、接收者、条目和说明文字相同的活动异常合成一张卡片并保留全部异常 ID，不同文字或条目不合并；卡片显示条目链接、Handled by、Last recorded、Discovered、Age grade、Next step、Close when、Recurrence、Related dismiss reason 和 Improvement tracker，没有接收者时显示“None”“Unassigned”和等待会话接手的下一步，有接收者时显示“Active, handled by session”，没有接收者时显示“Active, no session assigned yet”；服务读不到 GitHub 时，这条异常也列在 Agent anomalies 里并保持可见；全部项目视图和项目过滤都只列出当前异常，已说明或已清除的异常不出现在主页面；没有异常也没有历史时标题显示 `(0)`，展开后显示说明和“No anomalies.”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-013

“Statistics”必须按项目用关键数字卡片和分组图表给出本机时区最近 30 个日历日各阶段用时、退回次数、CI 耗时、完成数量和 token 用量，每张图下面有默认收起的 `Data table`。阶段用时必须按完整的 `from..to` 转移分别给出，同一个出发点去往不同状态的转移不得合并；阶段用时和退回次数按本机时区最近 30 个日历日、条目结束时刻在这个周期内的已结束条目统计：单元只计 `Landed` 和 `Completed`，不计 `Withdrawn` 和未结束的；工作项和任务只计 `Completed`，不计 `Withdrawn` 和未结束的，其中只有单元与 `/api/v1/stats` 对齐比较。CI、token 和自报内容也使用这个统一的本机最近 30 个日历日窗口。

- **验收**：有 30 天的记录时，关键数字卡片、分组图表和每张图默认收起的 `Data table` 都显示对应内容；周期内结束的条目计入，周期前结束的、未结束的和已撤回的条目不计入；同一单元内同一转移出现多次时，用时先相加再参与中位数，次数按出现次数累加，且 `approved..boarded` 与 `approved..started` 分别成条、各有走势；退回次数只计周期内结束的单元上的 `returned` 事件，包括补登的事件；阶段用时和退回的趋势都按条目结束时刻的本机日期分天；早于今天-29 天本机 00:00 的 CI、token 和自报内容记录都不计入；Reported content 只有四个数值卡片，没有走势图、SVG 或 canvas。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-014

“Done, last 7 days”列必须列出 7 天以内结束的任务和单元，卡片摘要写明状态、结束多久了和负责的会话（有会话时），展开详情后写明所属任务。

- **验收**：昨天落地的单元在列，8 天前落地的不在；单元卡片摘要显示结束多久，展开卡片详情后显示所属任务，任务链接到任务的 issue；已结束的任务本身标为“task”；已结束的单元没有所属任务（`finished[].task` 为空）时不显示任务标记。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-015

“Decisions”默认收起，标题显示语义计数 `Decisions (N · U user)`，其中 N 是过滤后的全部决策数，U 是用户决策数，N 为 0 时显示 `(0)`；展开后列出 7 天以内的决策，顶部有 `All`、`User`、`Agent`、`Anomaly dismissals` 四个分类筛选，选中状态用 `aria-pressed` 表示，筛选只切换显示，不重新请求。分类顺序固定为用户决策置顶、Agent 决策其次、异常说明决策放在独立的折叠中，不混入主决策墙；单独选择异常说明时展开这个折叠，显示该分类和批次。相同时间和相同原因的异常说明决策折叠成批次，批次摘要写明决策数、涉及异常数、原因和时间，单条异常说明决策直接显示为决策行。每条决策行收起时显示项目、问题、选择、来源（“source”）、作决定的是用户还是 Agent（“decided by”）、登记的会话（“recorded by”）、登记时间、分类标签（`User decision`、`Agent decision` 或 `Anomaly dismissal`），更正过的显示“Corrected”和最近一次更正的时间；展开这一行后只显示补充字段“Options”、“Reason”、“How to undo”和“Item”，不重复摘要里已有字段，用户决策为空的选项、理由和撤销办法仍隐藏；Agent 自己作的带理由和撤销的办法。分类内保持接口原有顺序，筛选后空分组显示“None”；顶部总览条的“Decisions changed”统计过滤后的决策中 `corrected_at` 非空的条数。单项目视图去重只影响页面生成的项目徽章和 issue 前缀，不改变决策的分类、聚合或内容（REQ-dashboard-047）。没有决策时标题显示 `(0)`，展开后显示“None”。


- **验收**：区块默认收起，标题显示 `Decisions (N · U user)`，没有决策时显示 `Decisions (0)`；展开后出现四个筛选按钮，点击 `User` 只显示用户决策，点击 `Agent` 只显示 Agent 决策，点击 `Anomaly dismissals` 展开独立折叠并显示该分类和批次，按钮的 `aria-pressed` 正确变化且不发送新请求；用户决策排在 Agent 决策之前，展开区块时用户决策可见、异常说明决策在默认收起的折叠中；同一时间同一原因的两条以上异常说明决策合成一个可展开批次，摘要写明决策数、异常数、原因和时间，不同时间或原因不合并，单条不包批次；决策行收起时显示分类标签和摘要字段，说明异常原因产生的决策标为 `Anomaly dismissal`，展开后只列出选项、理由、怎样撤销和条目，不再重复问题、选择、决定方和登记会话；更正过的显示“Corrected”和最近一次更正的时间；顶部总览条 `Decisions changed` 相应增加；只选一个项目时属于该项目的决策不重复显示项目徽章，跨项目目标保留完整前缀；没有决策时标题显示 `(0)`，展开后显示“None”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-016

“Sessions”必须用紧凑的卡片列出各会话作为 owner 和 assignee 负责的未结束单元数量、各状态的单元数量、它登记的、不属于任何条目的开着的等待记录和最近一次登记的时间。卡片默认分为需要关注的会话和健康会话两组：需要关注的会话（没有收到遥测、有开着的等待记录，或过滤后的 `owner_units`/`assignee_units` 中有 `Returned` 或 `Unboarded` 单元）列在默认可见的网格里，其余健康会话放在默认收起的 `Healthy sessions (N)` 折叠里，卡片字段、排序和文案不变，全部会话仍在页面上（REQ-dashboard-047）。

- **验收**：engineer-1 负责两个未结束的单元，卡片显示 owner 和 assignee 的数量、各状态的数量和最近一次登记的时间，不逐条列出单元标题；只登记了名字、还没有登记过账的会话也列出，写明登记名字的时间；有健康会话时默认收起的 `Healthy sessions (N)` 写明数量，展开后显示原有卡片、字段和顺序；没有需要关注的会话时显示“No sessions need attention.”，没有会话时仍显示“None”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-017

已上车的单元，Dashboard 的单元卡片必须只显示已经上车多久，不显示该单元的合并列车排队位置和检查结果；合并列车的整体运行情况由独立的 Trains 面板显示（REQ-dashboard-048），不改变这里的单元卡片约束。

- **验收**：单元上车之后，看板卡片摘要写明已上车和用时，没有排队位置和检查结果；卡片摘要和详情都不因 Trains 面板显示排队或检查字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-018

“Statistics”必须给出本机时区最近 30 个日历日自报内容的质量：应当写的有多少处，现在仍漏写多少处，仍不一致多少处，更正过多少次。

- **验收**：最近 30 个日历日内有 40 处应当写，漏写 3 处、不一致 1 处、更正过 5 次，Statistics 的 `Reported content` 用 `Required`、`Missing`、`Mismatched`、`Corrected` 四个数值卡片显示这四个数；早于今天-29 天本机 00:00 的不计入；这四个数没有走势图、SVG 或 canvas。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-019

“Decisions”必须标明决定是用户作的还是 Agent 作的，用户的决定写明由哪个会话记录。

- **验收**：architect-a 登记用户的一个决定，Decisions 的行上写明作决定的是用户、由 architect-a 记录，展开后能看出内容有没有记错。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-020

“Units”和“Tasks”展开的单元上必须显示它和它的工作项开着的等待记录：种类、等谁或等什么、原因和已经等了多久；Units 卡片摘要显示非零的等待数量，展开详情后显示等待明细。

- **验收**：单元 15 已派发，engineer-1 登记等本机负载，原因是“两个单元的端到端测试占满了核数”，单元 15 的卡片摘要显示非零的等待数量，展开详情后显示等负载、这句原因和已经等了 20 分钟；它的一个工作项在等 architect-a 答复，同一张单元卡片的详情里也显示，带工作项的标题。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-021

不属于任何条目的开着的等待记录，“Sessions”必须显示在登记它的会话下。有开着的等待记录的会话属于需要关注的会话，列在默认可见的网格里；没有等待记录的会话进入健康折叠，不影响等待记录的显示和理解（REQ-dashboard-047）。

- **验收**：engineer-1 没有负责任何单元，登记一条不属于任何条目的等 architect-a 答复，Sessions 里 engineer-1 的卡片显示这条等待、原因和已经等了多久；它默认可见，结束之后不再显示，若没有其他关注点则归入健康折叠；健康会话展开后字段不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-022

会话登记名字之后满 10 分钟，系统仍没有收到它在登记之后发出的遥测时，“Sessions”必须列出这个会话并在卡片上标出没有收到遥测，它没有负责任何单元也一样。没有收到遥测的会话属于需要关注的会话，默认列在 Sessions 的可见网格里，不进入健康折叠（REQ-dashboard-047）。

- **验收**：engineer-1 用启动脚本启动，登记 10 分钟之后没有标记；设了退出遥测的开关启动的 engineer-2 没有负责任何单元，登记 10 分钟之后列在 Sessions 里，卡片标出“No telemetry received”且默认可见；engineer-2 退出之后不带开关恢复，重新登记并发出遥测，标记消失并归入健康会话；字段和文案不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-023

“Statistics”的 token 用量必须是按 [agent 归属](../../glossary.md)算到这个项目各条目上的 token，不得取会话登记事件时上报的 token 数。统计窗口是本机时区最近 30 个日历日，`tokens.trend` 固定 30 个本机日期。

- **验收**：最近 30 个日历日内单元 15 的 agent 归属算得 100 万 token，engineer-1 送审单元 15 时另报了 80 万；Statistics 的 token 用量是 100 万，送审上报的 80 万仍留在账上，不计入；`tokens.trend` 有 30 个本机日期桶，零值写 0。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-024

“Units”必须是按生命周期排列的看板，列和列内次序固定：Queued 列是 `Created`、`Dispatched`、`Reopened`，按 `Dispatched`、`Reopened`、`Created` 排列；In progress 列是 `In progress`、`Returned`，按 `Returned`、`In progress` 排列；In review 列是 `Submitted`；Ready to land 列是 `Approved`、`Boarded`、`Unboarded`，按 `Boarded`、`Unboarded`、`Approved` 排列；Done, last 7 days 列是 `Landed`、`Completed`、`Withdrawn`，按结束时间从近到远，再按项目和编号排列。未结束的列里，同一状态再按条目编号从小到大排列。列次序和列内次序不因优先级或 blocked 改变；看板按优先级呈现列：Queued 和 In progress 列始终展开，In review、Ready to land 和 Done, last 7 days 列在有卡片时默认收起，可以展开和收起，零计数列不论优先级都紧凑显示列名、数量和 `None`，没有切换按钮（REQ-dashboard-043，Other 列见 REQ-dashboard-026）。列标题、状态胶囊和进度分段的颜色在浅色和深色下满足 AA 对比度，文本至少 4.5:1，图形和控件至少 3:1（REQ-dashboard-046）。

- **验收**：四类未结束单元和 Done 列的已结束单元按上述列和次序出现；`Returned` 排在 `In progress` 之前，`Boarded` 排在 `Unboarded` 之前，`Unboarded` 排在 `Approved` 之前；Done 列里今天结束的排在昨天结束的前面，结束时刻相同的按项目和编号排列；列的次序和列内次序不因优先级或 blocked 改变，Queued 和 In progress 默认展开，In review、Ready to land 和 Done, last 7 days 有卡片时默认收起，零计数列紧凑显示列名、数量和 `None`；浅色和深色下列标题、状态胶囊和进度分段的对比度达到上述阈值。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-025

“Units”的每张卡片默认显示摘要：issue 链接和标题、状态、负责的会话（已结束的卡片有会话时显示）、按原规则显示的时长（未结束且没有被挡住时显示已停留多久和平时用时，已结束的显示结束多久，被挡住时不显示时长），以及非零时的 `N blocked` 和 `M waiting` 计数和“Details”按钮；达到平时用时 5 倍的未结束未 blocked 单元在状态标签之后显示“Unusually long (5× usual)”；展开卡片后显示所属任务的链接、被什么挡住的结构化链接或说明文字，以及开着的等待记录明细；`Returned` 和 `Unboarded` 用警示样式。匹配 `owner/repo#N` 的 issue 标识在卡片上保持单行；单项目视图里属于所选项目的 issue 可见文案写 `#N`，链接、`data-project` 和条目编号不变，项目不同或无法匹配时保留完整文案，全部项目视图保留完整的 `owner/repo#N`；`Details` 按钮的 `aria-label` 仍写完整 issue 标签（REQ-dashboard-043）。卡片带 `data-task-key` 或 `data-root-unit="true"`；任务仍在活动 Tasks 中时，卡片详情的任务标记之后提供内部的“View task”链接，点击展开并聚焦 Tasks 中对应的任务行，不触发卡片开合、不发请求、不改地址；已结束且任务不在 Tasks 中的卡片不生成该链接（REQ-dashboard-047）。状态胶囊、警示样式、链接和次要文字在浅色和深色下满足 AA 对比度（文本至少 4.5:1，图形和控件至少 3:1），不靠颜色单独表达含义（REQ-dashboard-046）。


- **验收**：卡片摘要显示 issue 链接和标题、状态、会话、按规则显示的时长和非零的 `N blocked`、`M waiting` 计数及“Details”按钮，任务标记、blocked 明细和等待记录明细默认不可见；达到 5 倍平时用时的未结束未 blocked 卡片摘要显示“Unusually long (5× usual)”，被 blocked 或已结束的卡片不显示；展开卡片后显示这些明细，卡片上的 issue 编号链接到 GitHub 的对应 issue；匹配 `owner/repo#N` 的 issue 标识保持单行，无法匹配的长文字照常换行不造成页面横向溢出；单项目视图下同项目的 issue 可见文案是 `#N`，跨项目和全部项目视图保留完整的 `owner/repo#N`，链接和 `data-project` 不变，`Details` 按钮仍写完整的 issue 标签；`Returned` 和 `Unboarded` 的卡片与普通状态样式不同，浅色和深色下状态和警示文字与背景的对比度至少 4.5:1，图形和控件至少 3:1；单元属于任务时，任务标记链接到任务的 issue；不属于任务时不显示任务标记，任务仍在活动 Tasks 中时详情另有“View task”链接，点击后展开 Tasks 区块并聚焦对应任务行；`N blocked` 和 `M waiting` 与详情中的 blocked 行和等待记录条数一致，为 0 时不显示。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-026

不在状态映射里的状态必须放进单独的 Other 列，不得算进 Queued；没有这样的单元时 Other 列不显示，有则以灰暗色显示，灰暗色仍须满足 AA 对比度。Other 列有卡片时默认收起，列标题仍显示列名、数量和存在的 blocked 数量，点击列标题或按键盘 Enter、Space 展开后看到卡片（REQ-dashboard-043、REQ-dashboard-046）。

- **验收**：数据里出现一个不在映射里的状态时，这个单元出现在 Other 列而不是 Queued 列；Other 列有卡片时默认收起，列名、数量和颜色可见，展开后显示卡片；去掉之后 Other 列不显示；有 Other 列时，浅色和深色下的列标题和状态胶囊文字与背景的对比度至少 4.5:1，边线和图形至少 3:1。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-027

“Units”每列最多显示 5 张卡片，其余单元放在可展开的控件里，控件摘要写明剩余数量和按状态的数量。控件位于列正文中，默认收起的列先展开列才能看到；控件的展开状态在刷新后保持（REQ-dashboard-028、REQ-dashboard-043）。

- **验收**：一列有 7 个单元，前 5 个按列内次序显示，控件摘要写明剩 2 个以及各状态的数量；默认收起的列先展开列后看到前 5 张卡片和控件，展开控件后显示其余 2 个；刷新后列和控件的展开状态保持。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-028

Tasks 的行、Decisions 的行、决策分类筛选状态、异常说明决策折叠和批次、Agent anomalies 的分组、`How these numbers are counted`、每张图的 `Data table`、图表焦点和滚动位置、Units 每列的折叠控件、Units 各列的展开和收起（键 `units-column:<key>`）、四个默认收起区块、Sessions 的健康会话折叠、Units 卡片的“Details”和 Trains 面板展开的 target 详情在刷新之后必须保持展开或收起的状态；每个控件有稳定的键，状态保存在 DOM 属性或稳定键上，保留阶段、CI、退回和 token 的旧图表键，新增的图表各有自己的键，刷新重画时不丢失状态，渲染失败时不改动线上内容，筛选、批次和分组的展开状态与失败前一致。所有可交互元素带唯一的焦点键，容器带内部滚动键；刷新保持焦点、窗口和内部滚动位置、内容锚点和选中文本、打开的 details 和表格以及原生提示，变化区块按稳定键局部更新，不重建或克隆不变的节点（REQ-dashboard-044、REQ-dashboard-050）。刷新失败回滚时，顶部总览条连同子节点、`hidden` 和焦点状态一并恢复（REQ-dashboard-043、REQ-dashboard-047）。


- **验收**：展开一个任务行、一条决策、一条异常说明决策批次或分组、选择一个决策分类筛选、`How these numbers are counted`、一张图的 `Data table`、一个列的折叠控件、一列默认收起的列、一个默认收起的区块、Sessions 的 `Healthy sessions (N)`、一张单元卡片和一个 Trains target 详情，把焦点放在图表上并滚动，等页面自动刷新之后它们仍然保持展开或选中，焦点和滚动位置不变；收起一个之后刷新仍保持收起；刷新后新出现的层叠行、健康会话、卡片和列默认收起；刷新后总览计数更新，失败回滚恢复上一次的总览条；刷新前后聚焦的链接、按钮或 summary，内部 `scrollLeft`/`scrollTop`、窗口滚动、地址 hash、选区、打开表格的内容和悬停提示保持；数据不变时不改动 DOM，单项变化时只替换变化的项；读取失败或渲染失败后筛选、批次和分组的展开状态与之前一致。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-029

Dashboard 显示的所有绝对时刻必须按 RFC 3339 解析，用浏览器本地时区和当时的时区偏移显示成 `YYYY-MM-DD HH:MM:SS UTC±HH:MM`；相对时长仍从 `now` 算起。页头状态时间、决策、会话和其他绝对时刻都用这一格式。

- **验收**：浏览器时区和服务器不同，时间显示成浏览器本地时间并带正确的 `UTC±HH:MM` 偏移，不原样显示服务器本地时间的文字；相对时长仍写成相对时间。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-030

Dashboard 页面必须链接随页面一起提供的 `favicon.ico`，浏览器请求它成功，不返回 404。

- **验收**：页面有 `<link rel="icon" href="/favicon.ico">`，请求 `/favicon.ico` 得到有效的 icon 文件。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-031

Dashboard 的数据接口必须直接提供页面要用的结构化字段：任务的单元总数 `total_units`、已落地数 `landed_units`、全部单元 `all_units`，已完成条目所属的任务 `finished[].task`，以及挡住单元的依赖目标 `blocked[].item`；页面不得从汇总或说明文字里解析这些内容。

- **验收**：接口返回这些字段，原有字段和含义不变；任务的计数和已落地数与它的全部单元对应，已结束的单元也在 `all_units` 里；依赖块里有目标条目的 issue 等信息，待定事项的 `blocked[].item` 为空；任务已结束时，已完成条目仍能带上所属任务。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-032

页面必须保留原来的刷新和出错处理：数据读取失败时保留已经显示的内容，在页头写明“Cannot reach the service”和内容是什么时候的；页头吸顶，状态和失败提示在任意滚动位置可见（REQ-dashboard-045）；页面文件加载不完整时写明提示，并按至少 60 秒的间隔自动重新载入；项目没有登记或一个项目都没有登记时写明对应提示；默认每 5 秒刷新，可以暂停、恢复或手动刷新（REQ-dashboard-045），上一次请求没有返回时不发下一次，一次读取 10 秒没有返回按失败处理。

- **验收**：断开服务之后页面保留内容并显示“Cannot reach the service”和时间，滚动到页面下方时页头状态仍在视口内，恢复之后自动更新；`render.js` 或 `trend.js` 加载失败时显示“The page did not load completely; it will reload automatically”；未知项目的地址写明“Project is not registered”或“Project <名称> is not registered”；没有项目时页头写明“No projects registered”；一次读取超过 10 秒按失败处理，上一次请求没有返回时不叠加请求。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-033

页头必须保留读取状态、全部项目的导航和唯一的回放链接 `#replay-link`；项目导航列出“All projects”和每个已登记项目一个链接，不再为每个项目重复生成 Replay 链接；页头回放链接随选定项目变化，带该项目的 `project` 参数（REQ-replay-020），选定的项目写在地址的 `project` 参数里，刷新页面和保存书签都不丢。回放页面的返回链接仍带同一个项目。

- **验收**：打开页面能看到全部项目，主页面只有一个名为 Replay 的链接，即页头的 `#replay-link`，项目导航里没有每项目的 Replay 链接；选定一个项目后，页头回放链接的地址带这个项目的 `project` 参数，从回放页面返回时仍有同一个项目；选定一个项目后刷新，地址和只显示的内容都保留。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-034

页面只能加载随页面提供的文件，不得从其他地址加载资源，也不得执行页面文件之外的脚本；标题、评论、缘由、说明文字、说明原因和异常种类等来自会话和外部系统的文字，以及 Trains 面板的项目、target、标签、错误说明和 TrainView 字段，一律作为文字插入，不解释成 HTML，页面也不在浏览器里解析这些文字来推导分类或历史。

- **验收**：页面没有外部资源引用，内容安全策略禁止内联脚本和其他来源的脚本；登记含 HTML 标签的标题或说明原因之后，页面按原文显示标签，不生成元素；Trains 面板里恶意的项目名、target、标签、错误说明或 TrainView 字段也按原文显示，不生成元素或执行脚本；分类筛选、批次和异常收敛信息只读取接口给出的结构化字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-039

把“Needs you”和“Agent anomalies”分开显示、在 Decisions 和 Agent anomalies 中加入决策分类和异常收敛不得改变原有数据接口字段的含义；新增字段只增不改，页面必须继续只读，并且只加载随页面提供的文件。 顶部总览条、超长用时提示、Tasks 状态明细与内部锚点、单项目去重和 Sessions 健康分组也不改变 `/api/v1/dashboard`、`/api/v1/replay`、路由、CSP、`Host` 检查和无登录只读模型，这些功能不新增请求、字段、存储或写操作（REQ-dashboard-047）；Trains 面板的 observe 只读 GET 见 REQ-dashboard-051、REQ-dashboard-052。


- **验收**：`/api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 原有字段的名称、类型、顺序和含义不变，`/api/v1/replay` 不变；新增的 `anomaly_summary`、`decisions[].category` 和 `decisions[].dismiss_anomaly_ids` 字段总是出现，数组为空时是 `[]`；`anomalies[]` 仍由接口提供并由页面分区，分开显示、筛选、批次和分组不新增请求；接口字段的旧测试继续通过；页面仍只加载嵌入的页面文件，内容安全策略、`Host` 检查和不需登录的只读模型不变，页面分区后的检查照常通过。 点击总览项、内部锚点和展开健康会话只发既有 GET，不改地址、不写存储。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-040

“Needs you”“Agent anomalies”“Tasks”和“Decisions”四个区块必须默认收起，标题显示条数或语义计数，点击标题或按钮以及键盘 Enter、Space 可以展开和收起；Needs you 和 Tasks 的条数是过滤后的条数，Tasks 的条数是过滤后的任务行数加上存在“Units without a task”行时的 1 行，Decisions 显示 `Decisions (N · U user)`（N 为 0 时显示 `(0)`），Agent anomalies 有合法 `anomaly_summary` 时以 `Agent anomalies (active A)` 开头，7 天窗口 `cleared + dismissed > 0` 时追加 ` · 7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 ` · main <可读种类>`，`active` 为 0 且 7 天窗口 `raised`、`cleared`、`dismissed`、`recurring` 全部为零时显示 `(0)`；缺少或畸形 `anomaly_summary` 时回退为过滤后的异常条数 `Agent anomalies (N)`，N 大于 0 时也显示 `(N)`；旧数据缺少 `category` 时按 `source === "user"` 回退用户分类；没有内容时显示 `(0)`；首次成功渲染之前不显示条数，展开后显示原有的内容和空状态。“Units”的每张卡片默认显示摘要，包含 issue 链接和标题、状态、负责的会话（适用时）、按原规则显示的时长（被挡住时不显示）、非零时的 `N blocked` 和 `M waiting` 计数以及“Details”按钮，展开后显示任务标记、blocked 明细和等待记录明细。四个区块的标题按钮、决策筛选按钮和单元卡片的“Details”按钮的点击或触控目标高度至少 44px，有可见的 `:focus-visible` 轮廓；点击卡片内的链接和控件不触发卡片展开。标题和“Details”按钮必须写明展开状态和关联的正文或详情，区块之间和卡片之间互不影响；刷新和出错回滚之后保持展开或收起的状态，不新增请求或接口变化。“Units”各列的展开和收起与这些区块、卡片相互独立（REQ-dashboard-043）。

- **验收**：页面打开后四个区块默认收起，标题分别为 `Needs you (N)`、`Agent anomalies` 的语义计数（有合法 `anomaly_summary` 时以 `Agent anomalies (active A)` 开头，7 天窗口 `cleared + dismissed > 0` 时追加 ` · 7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 ` · main <可读种类>`，`active` 为 0 且 7 天窗口 `raised`、`cleared`、`dismissed`、`recurring` 全部为零时为 `Agent anomalies (0)`）、`Tasks (N)`、`Decisions (N · U user)` 或 `Decisions (0)`，正文不可见；点击标题或聚焦按钮按 Enter、Space 展开，只影响该区块，再次点击或按键收起；没有内容时显示 `(0)`，缺少或畸形 `anomaly_summary` 时回退为过滤后的异常条数 `Agent anomalies (N)`（N 大于 0 时也显示 `(N)`），旧数据缺少 `category` 时按 `source === "user"` 回退用户分类，展开后显示原有的空状态；单元卡片默认显示摘要（issue 链接和标题、状态、会话、按规则显示的时长、非零的 `N blocked` 和 `M waiting` 计数及“Details”按钮），任务标记、blocked 明细和等待记录明细不可见，点击卡片或“Details”按钮或按键盘展开后显示这些内容，卡片之间互不影响；点击卡片内的 issue 链接或 blocked 链接不触发卡片展开；标题按钮、决策筛选按钮和“Details”按钮的点击或触控目标至少 44px，有可见的焦点轮廓；等待页面自动刷新和出错恢复之后，展开的区块和卡片仍展开，收起的仍收起；展开或收起列不改变四个区块和卡片的展开状态，反之亦然；展开、收起或筛选不发送新请求，数据接口和内容安全策略不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-043

“Units”看板按优先级呈现列，列的次序和列内次序仍按 REQ-dashboard-024：Queued 和 In progress 列始终展开，没有切换按钮；In review、Ready to land、Done, last 7 days 列在有卡片时默认收起，Other 列有卡片时也默认收起（REQ-dashboard-026）；零计数列不论优先级都紧凑显示列名、数量和 `None`，没有切换按钮。每列标题始终显示 `.column-label` 和 `.column-count`，列内有被挡单元时再显示 `.column-blocked-count`（`N blocked`，N 是该列有 `blocked` 的单元数），收起时计数和 blocked 数量仍可见。有卡片且默认收起的列在列标题里放一个 `button.column-toggle`，写明 `aria-expanded`、`aria-controls`（指向该列正文的 `id`，即 `units-column-<key>-body`）和 `data-focus-key="units-column:<key>"`，正文放在默认 `hidden` 的 `.column-body[data-column-body][data-column-key="units-column:<key>"]` 里；展开后按钮写 `aria-expanded="true"`，正文去掉 `hidden`，列写 `data-expanded="true"`。点击列标题按钮以及聚焦按钮按键盘 Enter、Space 只切换本列；列展开状态用键 `units-column:<key>` 在刷新和出错回滚后保持，新出现的列默认收起。列切换按钮的点击或触控目标高度至少 44px，使用可见的 `:focus-visible` 轮廓；点击列头、Top blockers 链接或卡片内链接不触发卡片展开，列的切换不发送请求、不写本地存储，也不切换其他列、区块或卡片（REQ-dashboard-025、REQ-dashboard-040）。

`#units [data-section-body]` 里看板之前是只读的 Top blockers 汇总：`div.top-blockers[data-top-blockers]`，带 `role="region"`，由 `#units-blockers-heading` 命名，标题写 `Top blockers (B)`，B 是不同 blocker 的条数；列表为 `ul.top-blockers-list`，每项 `li.top-blocker[data-blocker-key]` 写明 blocker 和 `.top-blocker-count`（`1 unit` 或 `N units`，N 是被它挡住的不同单元数，同一单元的重复 blocker 只计一次）。它从当前项目范围内看板使用的记录（`active.tasks[].units`、`active.units` 和已结束单元）的单元级 `blocked[]` 聚合，不改数据字段：`blocked[].item` 是结构化对象时按目标条目聚合，有 issue 时键是规范化后大小写不敏感的 issue 文本，显示 issue 链接（单项目视图下同项目 issue 用 `#N`）和标题，issue 为空时键带来源项目、条目 kind 和编号并显示 `issueLabel(item, "Item")` 和标题，`item` 存在时忽略 `blocked[].text`，不从文字里解析 issue 编号；`item` 为空时按精确的 `blocked[].text` 聚合，键带来源项目，只显示文字，文字为空时显示 `Blocked`，不生成链接；待定事项的 `pending` 和依赖的 `dependency` 都计入。排序按数量从多到少，数量相同按 `sortKey` 升序（结构化 issue 用 issue 文本的小写，结构化无 issue 用 `kind:id`，文字阻塞用文字的小写；同键按来源项目稳定区分）。前 5 项直接显示，其余放在 `details.more.blocker-collapse[data-key="units-blockers-more"]` 里，摘要写 `X more blockers`，摘要带 `data-focus-key="units-blockers-more"`，沿用刷新保持；没有 blocker 时标题仍为 `Top blockers (0)`，正文是 `.top-blockers-empty` 文字 `No blocked units.`，不使用 `data-empty`。外部链接沿用 `target="_blank" rel="noopener"`，所有动态文字作为文本节点插入；切换项目后按当前范围重算。

Tasks 的任务行和“Units without a task”行按渲染这一行的单元列表统计 `blocked` 非空的单元数，大于 0 时在摘要里增加 `.badge.blocked-count`，文字为 `N blocked`，为 0 时不显示；展开后的单元行、完整 blocked 文字、等待记录和任务原有字段不变（REQ-dashboard-008、REQ-dashboard-011）。单项目视图（`render(data, project)` 的 `project` 去除首尾空白后非空）里，Units 看板卡片及其详情、Top blockers、Tasks 任务行和展开单元行中属于所选项目的 issue 可见文案写 `#N`，链接 `href`、`data-project` 和条目编号不变；项目不同或无法匹配 `owner/repo#N` 时保留完整文案，全部项目视图保留完整 `owner/repo#N` 和 `.project` 标签；任务行和展开单元行在项目匹配时省略 `.project` 标签；卡片 `Details` 按钮的 `aria-label` 仍写完整 issue 标签，任务标记在同项目时写 `task #N`，跨项目时写 `task <owner>/<repo>#N`。匹配 `owner/repo#N` 的 issue 标识带 `.issue-id` 并保持单行，无法匹配的长文字照常换行。桌面看板保持单行 flex 布局和内部横向滚动，优先级列较宽，收起列和空列较窄，展开后恢复正常宽度，窄屏保留现有横向滚动，不增加移动端断点、列标签页、scroll-snap 或触摸目标专项要求。新计数、标签和 blocked 徽标沿用现有颜色令牌，在浅色和深色主题下至少达到 AA 对比度。Units 看板、Top blockers 和这些内部链接仍只读，不新增请求、字段、外部资源或本地存储（Trains 面板的 observe 只读 GET 另见 REQ-dashboard-051、REQ-dashboard-052），不改变 `/api/v1/dashboard`、`/api/v1/replay`、内容安全策略、`Host` 检查、登录方式和列次序（REQ-dashboard-024、REQ-dashboard-039）。

- **验收**：Queued 和 In progress 列默认展开，In review、Ready to land、Done, last 7 days 和存在未知状态时的 Other 列在有卡片时默认收起，零计数列紧凑显示列名、数量和 `None`；每列标题显示数量，列内有被挡单元时显示 `N blocked`，收起时仍可见；点击列标题按钮或按键盘 Enter、Space 展开和收起该列，只影响本列，按钮有 `aria-expanded`、`aria-controls` 和唯一 id，刷新和出错回滚后展开状态保持，新列默认收起；Top blockers 按目标条目或精确文字汇总当前项目内的阻塞，按挡住的不同单元数从多到少，数量相同按 `sortKey` 升序稳定排序，前 5 项直接显示，其余在 `units-blockers-more` 里，没有 blocker 时显示 `Top blockers (0)` 和 `No blocked units.`，链接沿用 `target="_blank" rel="noopener"`；Tasks 任务行和“Units without a task”行有被挡单元时显示 `N blocked`，没有时不显示，展开后内容不变；单项目视图下同项目 issue 显示 `#N`、跨项目保留完整文案，项目匹配时省略 `.project` 标签，全部项目视图保持原样，`Details` 的 `aria-label` 仍用完整 issue 标签；列切换按钮和卡片按钮的点击或触控目标至少 44px，有可见的焦点轮廓，浅色和深色下新文字满足 AA 对比度；切换列、展开 Top blockers 和展开卡片不发送请求、不写本地存储，接口、内容安全策略、`Host` 检查和只读模型不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-041

“Statistics”必须在本机时区最近 30 个日历日（`[今天-29 天 00:00, 明天 00:00)`）的统一窗口下按项目展示关键数字和可访问的图表，窗口写在 `Window: <first> to <last> (last 30 local calendar days)` 里，口径放在默认收起的 `How these numbers are counted` 里；`#stats` 保持展开，不新增整区折叠。关键数字有四张卡片：`Returns`、`CI duration`、`Token usage` 和 `Units finished`（`units_landed + units_completed`）。数据接口在 `stats[]` 末尾追加 `outcomes` 对象，字段为 `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和固定 30 个本机日期桶的 `trend[]`；四个总数只计周期内已结束且状态匹配的条目，`Withdrawn` 和未结束的不计，CI、token 和自报内容也统一到这个窗口，现有字段名、类型和含义不变。页面按 `Cycle time`、`Flow and quality`、`Token usage` 分组显示图表：阶段用时对比横向比较条和阶段按日走势小多图、CI 耗时折线、完成数量按日的四张纵向柱图、退回纵向柱图、token 按日总量折线和 token 四类构成排名条。阶段用时对比和阶段走势小多图按 `Unit`、`Work item`、`Task` 分组，组内按 `median_seconds` 从大到小、`count` 从大到小、完整 `name` 升序排列，每个阶段仍完整显示，不再渲染平铺的阶段块；页面平铺卡片只剩关键数字 4 张和 Reported content 4 张。每张图有可见的标题、单位、当前或最新值和日期范围，图形可聚焦并用键盘 `ArrowLeft`、`ArrowRight`、`Home`、`End`、`Escape` 遍历和清除当前点，悬停或聚焦时显示提示；每张图下都有默认收起的 `Data table`，摘要文字固定为 `Data table`，表格有等于图标题的 `caption`、列头和精确值。数据为零、没有记录、字段或对象缺失时用明确文案区分：`ci` 对象存在但没有记录时写 `None` 和 `No CI records in the last 30 days`，对象或字段缺失时写 `Unavailable`，不把缺失当成 0；零值仍显示 0，图表保留零基线；token 卡片和当前值同时给出紧凑值和精确值，精确计数使用 `en-US` 千分位，四类占比保留 1 位小数，合计为 0 时不计算占比。图表不用颜色或提示层作为唯一信息，浅色和深色主题下文字与数据标记的对比度分别达到 4.5:1 和 3:1，强制颜色模式下仍可读，默认不播放动画并遵守 `prefers-reduced-motion`；桌面布局保留，不新增移动端专用适配或验收。`Reported content` 仍是四个数值卡片，没有任何图表、SVG 或 canvas。Statistics 只读，不新增请求、外部依赖、脚本或样式文件，刷新沿用内容不变不重画、5 秒周期和失败回滚，并保持 `How these numbers are counted`、已打开的 `Data table`、图表焦点和滚动位置。不新增通过率、会话活动、任意日期范围选择或 Reported content 历史走势。

- **验收**：本机最近 30 个日历日的窗口下，`Key numbers` 的四张卡片按约定显示数值、零值和缺失文案（`ci` 对象存在但没有记录时是 `None` 和 `No CI records in the last 30 days`，对象缺失是 `Unavailable`）；`Cycle time`、`Flow and quality`、`Token usage` 的每张图都有可见的标题、单位、当前或最新值、日期范围和零基线，`Data table` 默认收起，摘要文字是 `Data table`，列头、单位和精确值齐全；阶段按种类分组和排序，完整标签和不同去向分别显示，不再出现平铺阶段块；`outcomes` 的四类总数等于 30 个本机日期桶的对应求和，撤回和未结束的条目不计入，旧服务端响应缺少 `outcomes` 时 `Units finished` 显示 `Unavailable`；图表可 Tab 聚焦，方向键、`Home`、`End`、`Escape` 和指针提示给出日期或类别、精确值、次数或占比，表格始终可读；浅色和深色对比度、强制颜色和 `prefers-reduced-motion` 符合约定；`Reported content` 的四个数值卡片没有 SVG、canvas 或图表；刷新后已打开的口径说明和 `Data table` 保持打开，焦点和滚动位置不变，新增或变化的数据更新图表；首次读取失败和回滚不显示假 0 或占位图表，服务不可达时保留旧内容并写明“Cannot reach the service”；Statistics 仍只使用既有 `GET /api/v1/dashboard`，不新增请求、脚本、样式或外部依赖，现有 `stats[]` 字段、顶层字段、`/api/v1/replay`、`/api/v1/stats`、CSP、`Host` 检查和只读模型不变；`#stats` 保持展开。

### REQ-dashboard-042

`GET /api/v1/dashboard` 在原有字段之外只增不改地提供 `anomaly_summary` 对象和 `decisions[]` 每一项的 `category`、`dismiss_anomaly_ids` 字段，原有字段和 `/api/v1/replay` 不变。`anomaly_summary` 由后端基于账和 `reconcile.History` 按项目汇总，包含当前异常数、7 天和 30 天窗口的 `raised`、`cleared`、`dismissed`、`recurring` 及按种类汇总和主要说明原因、重复说明原因的规则改进信号，以及当前异常的重现次数、相关说明原因和改进跟踪；同一窗口内既说明原因又清除的异常只计 `dismissed`，不重复计 `cleared`，说明原因在窗口之前而清除在窗口内的计 `cleared`。`decisions[].category` 只能是 `user`、`agent` 或 `anomaly_dismissal`，`source` 是用户的决策归为 `user`，否则被本轮历史异常引用的决策归为 `anomaly_dismissal`，其余归为 `agent`；`dismiss_anomaly_ids` 是该决策说明原因的全部异常 ID，去重升序，没有时为空数组 `[]`。新增字段总是出现，数组为空时是 `[]`；分类和汇总不使用问题、理由、选择等显示文字，也不解析异常说明里的编号，页面只读取这些结构化字段；读取在原有只读事务里完成，新增字段不新增路由、请求、写操作或依赖。

- **验收**：`/api/v1/dashboard` 的响应始终有 `anomaly_summary` 和每条决策的 `category`、`dismiss_anomaly_ids`，没有项目或没有异常时为全零对象、数组为 `[]`；7 天和 30 天窗口按记录的事件时刻计数，窗口边界包含查询时刻，区分真正清除和说明原因，按种类和主要说明原因汇总，同一非空说明原因在 30 天内出现 2 次及以上产生改进信号并写明涉及的种类和最晚时刻；当前异常给出重现次数、相关说明原因和次数以及与种类匹配的改进信号；用户决策为 `user`，普通 Agent 决策为 `agent`，被 `reconcile.dismiss` 产生的历史异常引用的决策为 `anomaly_dismissal` 并列出对应的异常 ID；原有字段、接口排序和 `/api/v1/replay` 不变，旧测试继续通过；页面不因这些字段新增请求、路由、依赖或写操作。
### REQ-dashboard-044

Dashboard 必须按区块的规范化数据和实际显示的相对时间文字计算签名，不直接包含原始 `now`；签名不变的区块不构建候选 DOM、不克隆或分配节点，也不改动节点和属性；签名变化的区块先在文档之外构建，全部成功后才提交，并按稳定键局部更新变化的节点，未变的项连同子树复用。所有可交互元素必须有唯一的 `data-focus-key`，带 `data-scroll-key` 的内部滚动容器按同一键保存和恢复滚动位置；刷新保持焦点、窗口和内部滚动、内容锚点和选中文本、打开的 details 和表格、原生提示，以及四个默认收起区块和单位卡片的展开状态。任一区块渲染失败时不改动线上任何区块的内容、展开状态、焦点和滚动，页面保留上一次的内容和时间并显示 `stale`。`render.js` 的导出、原有七个数据区块的次序、只读模型和既有接口保持不变；首页在 Units 和 Sessions 之间另有独立的 Trains 区块，不改动 `render.js` 的区块签名与局部更新逻辑。

- **验收**：数据不变或只推进 `now` 而显示文字不变时，`main` 子树没有变更记录，不调用 `document.createElement` 或 `cloneNode`，区块和卡片节点引用不变；只改一张单位卡片时只有 `#units` 内的该卡片更新，其他区块零变更，未变的卡片、列和进度分段复用；显示时长跨过文字边界时只更新受影响的区块；刷新前后焦点（项目链接、区块和卡片切换、任务、决策、列折叠、走势图和明细汇总、链接和新控件）、内部 `scrollLeft`/`scrollTop`、窗口滚动、地址 hash、选区、打开的 details 和表格以及提示保持；`render` 中途抛错时所有区块的 DOM、焦点、滚动、展开状态和状态时间保持，页头状态为 `stale`；`render.js` 仍只导出 `boardColumn`、`formatLocalTime`、`issueHref`、`render`，原有七个数据区块由 `render.js` 渲染，`#trains` 由独立模块填充，首页八个区块的次序不变；页面仍只发 GET，接口和内容安全策略不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-045

页头必须吸顶，使读取状态和失败提示在任意滚动位置可见，并提供刷新控件组和“Changed since last viewed”标记：`#refresh-toggle`（初始文字 `Pause refresh`，切换为 `Resume refresh`）、`#refresh-now`（`Refresh now`）、`#changed-marker`（`Changed since last viewed`，内含 `#mark-viewed` `Mark as viewed`）。暂停只跳过自动刷新，已在进行的请求按原语义完成；恢复不立即请求，等下一个 5 秒周期；`Refresh now` 在没有进行中的请求时立即发一次 `GET /api/v1/dashboard`，暂停时也允许，不改变暂停状态和周期。内容签名由成功读取的数据按稳定键顺序生成并排除 `now`，按项目作用域存为不透明签名，键是 `devflow.dashboard.last-viewed:all` 或 `devflow.dashboard.last-viewed:project:<encodeURIComponent(project)>`，值为带版本前缀的摘要，不写入标题、问题、会话名等展示内容；首次成功渲染写入基线并保持标记隐藏，内容变化时显示标记，点击 `Mark as viewed` 写入当前签名并隐藏标记。存储不可读、写入失败或值畸形时回退到当前页面的内存签名，不抛错、不阻止刷新；未知项目和读取失败不覆盖已查看签名。控件、标记和存储只改本地状态，不产生额外请求。

- **验收**：页头吸顶，滚动到页面下方时 `#status`、刷新控件和标记仍在视口内；默认每 5 秒 GET，暂停后推进时间不再请求，进行中的请求继续完成，恢复不立即请求、下一个周期照常请求，暂停时和运行中点击 `Refresh now` 各只发一次 GET，已有请求进行中时点击不叠加，手动刷新仍按 10 秒超时失败；`#status` 的既有文案、`#status-time` 的位置和 `role="status"` 不变；首次访问写入基线且标记隐藏，数据变化后标记显示，只改 `now` 不显示，点击 `Mark as viewed` 写入当前作用域的正确键并隐藏，重新加载后保持，不同项目作用域互不影响；存储 getter 或 `setItem` 抛错、值畸形或版本未知时页面不报错并继续刷新，本次页面内仍能显示和清除标记；`localStorage` 里只有约定的键和不透明签名，点击控件、标记和存储操作不发请求，账不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-046

`body` 第一个可聚焦元素必须是跳到主内容的链接 `Skip to content`，激活后焦点和滚动到 `main#content`，不触发请求；主页面只有页头唯一的 `Replay` 链接，项目导航不再为每个项目重复生成 `Replay` 链接，选定项目时页头链接仍带 `project` 参数，回放页面的返回链接保持项目。所有可交互控件必须能通过 Tab 到达并用 Enter 或 Space 操作，有清晰的 `:focus-visible` 轮廓；所有 `summary` 和切换控件有非空且可区分的可访问名称，伪元素箭头不进入名称；浅色和深色下状态、警示、链接、次要文字、焦点轮廓和标记满足 WCAG AA 对比度（文本至少 4.5:1，图形和控件至少 3:1，包括 Other 和 Ready to land）；每个任务进度条旁必须有与 `aria-label` 分解一致的可见文字明细（例如 `2 Done, 1 Ready to land, 1 In progress, 2 Queued`，没有单元时为 `No units`），不只靠颜色表达，窄屏自然换行不溢出；支持 `prefers-reduced-motion`，减少动态效果时关闭或最短化动画、过渡和 `scroll-behavior: smooth`。不新增移动端专有适配、断点、触控尺寸或移动端验收项，保留现有桌面布局和 360px 自然响应式行为。

- **验收**：按 Tab 首先聚焦跳转链接，获得焦点时清晰可见，按 Enter 后地址 hash 为 `#content`、焦点在 `main#content`，没有新请求；主页面只有一个名为 Replay 的链接，项目导航只有 `All projects` 和各项目链接，选定项目后页头回放链接带 `project`，回放页 `#back-link` 仍带同一项目；用真实键盘 Tab、Enter、Space 能到达并操作全部可见可交互控件，没有键盘陷阱，每个控件聚焦时计算出的轮廓不是 `none`、宽度至少 2px 且与相邻背景对比度至少 3:1；所有 `summary` 和切换按钮的可访问名称非空且可区分，列折叠和图表明细的 `aria-label` 不改变可见文字；浅色和深色下状态胶囊（含 Other、Ready to land）、列标题、决策选择、警示、`#status` 各状态、`#changed-marker` 和焦点轮廓的对比度达到上述阈值；任务行和“Units without a task”行的可见文字明细与 `aria-label` 和分段一致，刷新后更新；模拟 `prefers-reduced-motion: reduce` 时没有非零时长的动画和过渡，滚动不顺滑；桌面布局和 360px 既有布局无回归。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-047

Dashboard 必须在八个区块之前、`main` 内显示顶部总览条 `<nav id="overview" class="overview" aria-label="Supervisor overview" hidden>`，它不属于 `main > section`，不改变八个区块的次序和标题结构。总览条固定按次序显示 11 项，可见标签和 `aria-label` 为 `Needs you`、`Active anomalies`、`Open tasks`、`Open units`、`In progress`、`Returned`、`Waiting`、`Blocked`、`Unusually long`、`Decisions changed`、`Sessions flagged`，不新增 Trains 项：

- `Needs you` 是过滤后的 `waiting[]` 条数，`Active anomalies` 是过滤后的 `anomalies[]` 条数，`Open tasks` 是过滤后的 `active.tasks[]` 条数，`Decisions changed` 是过滤后的 `decisions[]` 中 `corrected_at` 非空的条数，`Sessions flagged` 是需要关注的会话数（`no_telemetry_received` 为真、有开着的等待记录，或当前项目过滤后的负责单元中有 `Returned`/`Unboarded` 单元）。
- `Open units`、`In progress`、`Returned`、`Waiting`、`Blocked` 和 `Unusually long` 共用 Units 看板的未结束单元集合（`active.tasks[].units[]` 加根级 `active.units[]`，按项目过滤）：`Open units` 计数；`In progress` 是 `boardColumn(status)` 为 `in-progress` 的数量（含 `Returned`）；`Returned` 是 `status === "Returned"` 的数量；`Waiting` 是 `validItems(waits).length > 0` 的单元数；`Blocked` 是 `validItems(blocked).length > 0` 的单元数；`Unusually long` 是未 blocked 且从 `now` 到 `status_at` 的已用时间不短于 `usual_seconds` 5 倍的单元数，若过滤后没有任何单元带正 `usual_seconds` 则省略这一项，不显示误导性的 0。
- 来源数组或对象缺失、类型不合法时省略对应项而不是报错；来源可用且计数为 0 时显示 0。首次成功渲染前和从未成功渲染时总览条保持 `hidden`，不显示假的 0；成功渲染后若所有项都被省略也保持隐藏；未知项目时总览隐藏，无项目时按空数组显示零值（`Unusually long` 省略）。

点击总览项只在页面内动作：阻止默认跳转，若目标区块默认收起先把正文设为可见并把标题按钮的 `aria-expanded` 改为 `true`，再滚动并聚焦目标 `<section>`；不折叠其他区块，不修改过滤条件、地址、查询参数、hash 或存储，不发请求。刷新成功后按新数据重算并保留焦点，失败回滚连同总览的 `hidden`、子节点和焦点一起恢复。

此外，Dashboard 必须显示以下状态提示和分组：

- 未结束、未 blocked 且 `usual_seconds` 为正的单元，从 `now` 到 `status_at` 的已用时间达到 5 倍平时用时（含刚好等于）时，在 Units 卡片摘要和 Tasks 展开单元行的状态标签之后显示 `.badge.stuck-cue[data-stuck="true"]`，文字“Unusually long (5× usual)”；不改变原用时文字，不标已结束、被 blocked 或没有平时用时的单元。
- Tasks 的任务行和“Units without a task”行在摘要中显示 `.task-status-breakdown`（文字以 `Unit status: ` 开头，按 `Done`、`Ready to land`、`In review`、`In progress`、`Queued`、`Other` 的次序只列非零列；任务行用 `all_units`，根级行用 `active.units`；没有单元时省略）和 `.task-units-link`（文字 `View units`，任务行为 `data-task-key="task:<project>:<id>"`，根级行带 `data-units-root="true"`，`aria-label` 写明查看该任务单元或不带任务的单元），点击展开 `#units` 对应的折叠和命中卡片所在的收起列（同步列按钮 `aria-expanded`、列体 `hidden` 和列 `data-expanded`）、给匹配单元卡片（任务用 `data-task-key`，根级用 `data-root-unit="true"`）加 `.anchor-target`、滚动到第一张卡片并聚焦它的 `.unit-toggle`，无匹配时聚焦 `#units`。Unit 卡片带 `data-task-key` 或 `data-root-unit="true"`，任务仍在活动 Tasks 中时在详情内 `.task-badge` 之后提供 `.task-view-link`（文字 `View task`，`aria-label` 写明在 Tasks 中查看该任务），点击展开 `#tasks` 折叠、打开匹配的 `details.task-row`、加 `.anchor-target`、滚动并聚焦该行摘要，无匹配时聚焦 `#tasks`；已结束且任务不在 Tasks 中的卡片不生成死链接。内部链接不触发卡片或任务行开合，不隐藏其他任务或单元，不改地址、不发请求，键盘 Enter 可激活。此处不定义任务行的 blocked 数量。
- 只选一个项目时（`project` 参数非空且去除空白后与条目或目标项目大小写不敏感地相等），属于该项目的条目、任务、任务单元、单元、决策和等待行不渲染重复的 `.project` 徽章，页面生成的结构化 issue 链接、引用、任务标记和条目标识把 `owner/repo#N` 显示为 `#N`，并在链接的 `aria-label` 或文本引用的 `title` 中保留完整 issue；外部链接的 `href`、`target="_blank"` 和 `rel="noopener"` 不变，跨项目目标、多项目视图和自由文本不解析、不改写，内部键和 `issueHref` 不变。
- Sessions 非空时，需要关注的会话（`no_telemetry_received === true`，或 `validItems(waits).length > 0`，或当前项目过滤后的 `owner_units`/`assignee_units` 中有 `Returned`/`Unboarded` 单元的会话）按接口顺序放在 `.sessions-grid.sessions-flagged`，卡片带 `data-session-health="flagged"`；其余健康会话按接口顺序放在默认收起的 `<details class="healthy-sessions" data-key="sessions-healthy">` 里，摘要文字 `Healthy sessions (N)`，内部 `.sessions-grid.sessions-healthy-grid` 的卡片带 `data-session-health="healthy"`，原有字段、文案和排序不变。有健康会话但没有需要关注的会话时，在折叠控件前显示“No sessions need attention.”；只有需要关注的会话时不生成健康折叠；`sessions` 为空时仍只显示“None”。健康折叠的展开状态和焦点沿用稳定键在刷新后保持，所有会话仍在 DOM 中。

- **验收**：走查数据在 `example/app` 下，总览条位于八个区块之前，11 项依次为 `Needs you 1`、`Active anomalies 1`、`Open tasks 1`、`Open units 5`、`In progress 2`、`Returned 0`、`Waiting 2`、`Blocked 2`、`Unusually long 0`、`Decisions changed 1`、`Sessions flagged 1`；来源缺失或畸形时省略对应项且页面不报错，来源可用但为空时显示 0，没有任何正 `usual_seconds` 时省略 `Unusually long`，首次成功渲染前总览隐藏；点击或键盘 Enter 激活总览项只展开目标区块、滚动并聚焦它，页面不发新请求、地址和过滤条件不变，未知项目时总览隐藏，刷新重算并保持焦点，显示失败回滚恢复旧总览；已用时间等于 5 倍平时用时的未结束未 blocked 单元在卡片摘要和 Tasks 展开单元行都显示“Unusually long (5× usual)”，略低于 5 倍、没有平时用时、已结束或被 blocked 的不显示；任务行和根级行显示正确次序的非零状态明细及“View units”，空单元时省略状态明细；点击“View units”和“View task”按上文展开、高亮并聚焦，无匹配时聚焦目标区块，不触发外层开合、不改地址、不发请求，键盘 Enter 可用，外部任务标记仍是 GitHub 链接；只选 example/app 时匹配条目没有 `.project` 徽章、issue 可见文本为 `#N` 且完整 issue 保留在 `aria-label`/`title` 中，跨项目依赖或等待保留完整 `owner/repo#N` 前缀，多项目视图保持完整；Sessions 默认只可见需要关注的会话，三类关注条件分别生效，健康会话默认收起且展开后字段和顺序完整，只有健康会话时显示“No sessions need attention.”，只有需要关注的会话时没有健康折叠，空数组显示“None”，展开状态和焦点刷新后保持；数据接口、回放、只读、CSP、`Host` 检查和存储不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-048

Trains 面板必须显示在首页 `#units` 之后、`#sessions` 之前；全部项目视图按接口 `projects[]` 的顺序逐项目分组，`?project=` 视图只请求并显示选中的项目。每个 target 行显示 target 名、状态、队列、来源、head 和 observed_at：状态为 `paused` 或 `paused=true` 时写“Paused”，优先于 broken；`broken` 或 `broken=true` 时写“Broken”；`phase` 为 `failed`、`running`、`idle` 时分别写“Failed”“Running”“Idle”；`phase` 为 `unknown` 或其他值时写“Disconnected”。队列写 `<open_segments> open, <failed_segments> failed`，两项为 0 也写明；source 非空时显示 `Source: <source>`；head 写完整文本，空时写“—”；observed_at 按浏览器本地时间格式显示，空时写“—”。项目之间和同名 target 之间互不影响，target 的展开键为 `train:<project>:<target>`；fleet 没有 target 时显示“No trains configured.”；没有项目时显示“No projects registered.”且不发 observe 请求，未知项目隐藏各区块且不发 observe 请求。

- **验收**：页面从上到下在 Units 和 Sessions 之间出现 Trains；全部项目视图下两个项目的 target 按项目分组显示，同名 target 的状态、展开状态和详情键各自独立；单项目地址只请求和显示该项目；Paused、Broken、Failed、Running、Idle、Disconnected 文案正确，paused 与 broken 同时为真时显示 Paused；`open_segments` 与 `failed_segments` 为 0 和非零时都按 `<n> open, <m> failed` 显示；head 完整显示，空 head、空时间和空 target 名显示“—”；observed_at 在非 UTC 浏览器时区按 `YYYY-MM-DD HH:MM:SS UTC±HH:MM` 显示；单个 target 的 `phase` 为 `unknown` 时该项显示 Disconnected 且其他 target 照常显示；空的 fleet 显示“No trains configured.”；无项目和未知项目不发 observe 请求；Trains 仍保持展开，直接 `h2`，没有折叠按钮，不新增顶部总览项。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-049

Trains 面板必须在每个项目组里显示 recent landings：数据取自 `GET /api/v1/observe/report?project=<encoded>` 的 `targets[].landed[]`，汇总项目内各 target 的落地后按 `landed_at` 从新到旧排序，最多显示 5 条，时刻缺失或无效的排在最后；每条显示 target、`Segment: <segment_id>`、`Tag: <tag>`（空时“—”）、`Landed: <浏览器本地时间>`（空或无效时“—”）和 `Duration: <时长>`，时长小于 60 秒写 `Ns`，否则把小时、分钟和秒的非零部分用空格连接，再写括号中的总秒数，例如 `1m 30s (90s)`、`1h (3600s)`。没有落地时显示“No recent landings.”；report 的 `errors[]` 每个失败 target 显示 `<target>: recent landings unavailable`（target 为空时写“unknown target”），不影响其他 target 的落地；report 整体失败时显示 `Recent landings unavailable: <错误文本>`，不隐藏 fleet 和 target 状态。页面不传 `since` 或 `target`，使用服务端默认 report 窗口。

- **验收**：多个 target 的落地合并后按 `landed_at` 从新到旧排列并截取前 5 条，超过 5 条的不显示；每条显示 target、segment、tag（空 tag 写“—”）、按浏览器本地时区显示的落地时刻和时长，小于 60 秒和大于等于 60 秒的时长格式符合约定；没有落地时显示“No recent landings.”；report 部分 target 失败时显示对应备注且其他落地仍显示；report 请求失败、超时、404 或 schema 不匹配时显示 `Recent landings unavailable: ...`，同时保留上一次成功的落地和当前 fleet 内容；report 的 `total`、`voided`、`breakages`、`performance` 和 `has_more` 不展开。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-050

Trains 面板的每个 target 必须可以展开，展开时按需请求 `GET /api/v1/observe/trains/<target~encoded>?project=<encoded>`，target 中的 `/` 替换为 `~`，路径段和 project 分别编码；刷新时已经展开的 target 一起重新请求。展开后显示完整 TrainView：状态胶囊、`Head`、`Next base`、`Observed`（浏览器本地时间）、paused 的 `since` 和 `reason`、breakage 的 `since`、`last_passed` 和 `failing`、`Queued segments` 的 `Position`、`ID`、`Kind`、`State`、`Phase`、`Tag`、`Requested by`、`Age`、blocker 的 `reason` 和 `detail`、`failure`、`Resources` 的 `Pool`、`Kind`、`Online`、`Busy`、`Pending`、`In progress`、`Max concurrent jobs`（为空时写“unlimited”）和 `Available`（为空时写“—”）。空值显示“—”，字符串原样作为文字插入，对象序列化为 JSON 文本；没有 segment 显示“No queued segments.”，没有 resource 显示“No resource status.”；加载中显示“Loading train details...”，失败显示 `Train details unavailable: <错误文本>`，404 显示 `Train details unavailable: Trains data unavailable.`。展开状态、焦点和窗口滚动位置在刷新后保持；单个 target 的详情失败不影响其他 target 的详情。

- **验收**：点击 target summary 才请求对应详情，路径中的 `/` 编码为 `~`、项目显式编码，请求是 GET 且带 observe 的 Accept 头；加载中、成功、失败、404 和 schema 不匹配状态分别显示上述文案；TrainView 的 paused、breakage、segments（含 blocker、failure、空字段）、resources（含 null）字段全部以文字显示；没有 segment 和 resource 的空状态正确；刷新后展开的详情仍展开并重新请求，焦点和窗口滚动位置不变；收起或打开一个 target 不影响其他 target 或已加载详情；展开详情不发送写请求，不修改地址或存储；详情键为 `train:<project>:<target>`，同名 target 在不同项目下互不影响。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-051

Trains 面板必须按项目和数据类型独立处理 observe 请求失败，不阻断其他区块：请求只发 `GET`，`cache: "no-store"`，只设置 `Accept: application/vnd.devflow.observe+json; version=1` 请求头，10 秒超时，不带 Cookie、Authorization 或自定义会话头；响应状态不是 200 时只把 `urn:devflow:` 开头的 problem `type` 和 `detail` 作为安全文字显示，否则写 `Observe request failed (HTTP <状态码>)`；JSON 无法解析或 `schema` 不是 `devflow.observe.fleet/v1`、`devflow.observe.report/v1`、`devflow.observe.train/v1` 时写“Unexpected observe response”，不按错误结构渲染；网络失败写“Request failed”，超时写“Request timed out”。fleet 失败显示 `Train status unavailable: <错误文本>`，report 失败显示 `Recent landings unavailable: <错误文本>`，两者互不隐藏；失败时保留上一次成功内容并显示 `Stale data, last updated <浏览器本地时间>`，恢复成功后清除。空数据按空状态显示，不当作错误或伪造数据。请求进行中不开始新的一轮 observe 请求；Trains 的请求和失败不改变其他区块、顶部总览条、页头 `#status` 和 `/api/v1/dashboard` 的刷新周期。

- **验收**：fleet 返回 502 而 report 成功时显示 fleet 错误和 report 落地；report 返回 502、超时、404 或 schema 不匹配时显示对应错误并保留上次落地和当前 target；fleet 返回错误 schema 或畸形 JSON 时不渲染错误结构并保留上次有效 target；超时在 10 秒后中止请求，进行中的 observe 请求不会因 dashboard 刷新而重复发起；所有 observe 请求都是 GET、no-store、只设置 Accept 请求头且无 Cookie/Authorization，错误文本包含 problem 的 `urn:devflow:` type 和 detail；保留内容时显示带本地时间的 stale 文案，恢复后 stale 和错误消失；空 fleet 和空 report 显示“No trains configured.”和“No recent landings.”且不显示 stale 或错误；Trains 请求失败时其他区块和页头状态不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-052

observe 缺省启用、显式关闭：加载配置时 `observe.enabled` 缺省 `true`（省略或空段落视为启用），显式 `observe.enabled: false` 才关闭；观察面启用要求 train 启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。`observe.metrics` 缺省仍为 `false`，只在观察面有效启用时可开启。缺省部署装配 observe 模块并注册 `/api/v1/observe/*` 路由，Trains 面板默认按项目读取并显示 fleet、report 与按需详情；显式关闭 observe 时全部 observe 路径返回 404。Trains 面板必须把这种 404 当作预期的不可用状态：没有旧内容且项目和面板都不可用时显示“Trains data unavailable.”，只有 fleet 或 report 返回 404 时分别显示 `Train status unavailable: Trains data unavailable.` 或 `Recent landings unavailable: Trains data unavailable.`，另一侧成功的数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明。显式关闭状态不得显示 `Unexpected observe response`、`HTTP 404`、`urn:devflow` 或“Request failed”等内部错误，不写控制台错误，不伪造 0 或空数据，不影响其他区块、顶部总览条、页头 `#status`、`/api/v1/dashboard`、`/api/v1/replay`、CSP、`Host` 检查和无登录只读模型。Trains 面板由浏览器同源直接调用 observe 的只读 HTTP API，不新增 dashboard 的 Go 服务端接口或字段；Trains 面板不改变 `GET /api/v1/dashboard` 和 `GET /api/v1/replay` 的字段、计算和路由，不新增 train 字段；dashboard Go 模块不依赖 observe，Trains 面板不改变架构的模块依赖图。`trains.js` 动态加载失败时同样显示“Trains data unavailable.”，其他区块继续工作，下一次成功的 dashboard 刷新再重试。

- **验收**：缺省配置（不写或省略 `train.enabled` 与 `observe.enabled`）下四个 `/api/v1/observe/*` JSON 路由返回 200 数据，页面打开后 `#trains` 按项目显示 fleet 与 recent landings 并可展开 target 详情，`/api/v1/observe/metrics` 返回 404（`observe.metrics` 缺省 false）；显式设置 `observe.enabled: false`（train 可保持缺省启用）时所有 `/api/v1/observe/*` 路径返回 404，`#trains` 显示“Trains data unavailable.”且不包含 `Unexpected observe response`、`HTTP 404`、`urn:devflow` 或“Request failed”，控制台无错误，其他区块内容和 `Updated` 状态正常，5 秒后仍按周期只发一次 `/api/v1/dashboard` 加该项目的 observe fleet 和 report 请求；fleet 成功而 report 返回 404 时显示 `Recent landings unavailable: Trains data unavailable.` 且 target 照常显示，反之亦然；有旧内容后全部 404 时旧内容保留并显示 stale 和不可用说明；开启或关闭 observe 时 `/api/v1/dashboard` 和 `/api/v1/replay` 的响应字段和路由相同，没有 train 字段；页面只加载嵌入的 `trains.js` 等现有文件，不引入外部资源、内联脚本或写操作；`trains.js` 加载失败时显示不可用状态、其他区块正常并在下一次 dashboard 刷新重试；无项目和未知项目不发 observe 请求。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-053

“Sessions”的每张会话卡片必须显示这个会话最近一次查询通知的时间（从未查询时写“Never”）和唤醒状态。唤醒状态只能是以下三个值之一。服务启用 peers（[REF-peers](../../references.md)）时：会话的 peers 地址有效、服务已经登记到 peers、peers 唤醒没有判为失效的为 `peers`；地址有效，而服务没有登记到 peers 或者 peers 唤醒判为失效的为 `ineffective`；其余的为 `none`。服务没有启用 peers 时，不论会话有没有保存 peers 地址，都为 `none`。为 `none` 的会话没有[唤醒通道](../../glossary.md)。最近一次查询通知的时间只由这个会话自己查询通知的调用决定；一次查询没有取完发给它的新通知时，显示的时间只到这次取到的最后一条通知保存的时刻；显示的时间不得变早。

- **验收**：engineer-1 2 分钟之前查询过通知，它的卡片按浏览器本地时间格式显示这次查询的时间；engineer-2 积压了 150 条新通知，查询一次只取到其中一部分，卡片显示的是这次取到的最后一条通知保存的时刻，不是这次查询的时刻，它再查询一次取完之后，卡片显示这次查询的时间；登记之后从未查询过通知的会话显示“Never”；没有 peers 地址的会话，以及地址已经失效的会话，显示 `Wake: none`；地址有效、服务已登记到 peers、唤醒没有判为失效的会话显示 `Wake: peers`；同样的会话在服务与 peers 断开、还没有重新登记时显示 `Wake: ineffective`，重新登记之后回到 `Wake: peers`；向它发送唤醒出错而地址没有判为失效之后，或者唤醒发出之后到了服务确认送达的期限仍没有带着唤醒编号的查询，显示 `Wake: ineffective`，之后它收到下一条唤醒、在确认送达的期限之内带着这条唤醒的编号查询一次，回到 `Wake: peers`；服务关闭 peers 之后重新启动，保存过 peers 地址、查询过一次通知的会话显示那次查询的时间和 `Wake: none`；只选一个项目时最近查询的时间和唤醒状态不变。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-dashboard-055

通知处理器[搁置](../../glossary.md)的、认不出所属项目的变化，必须显示在 Dashboard 的 Agent anomalies 区块里，写明来源、序号、失败次数、最近一次的错误、首次和最近一次失败的时间；它们不属于任何项目，全部项目视图和单项目视图都显示。

- **验收**：一条认不出项目的变化连续处理失败而被搁置后，展开 Agent anomalies 能看到它的来源、序号、失败次数、最近一次的错误和两个按浏览器本地时间格式显示的失败时间，只选一个项目时也能看到；错误文字里的 HTML 标签按原文显示；重试成功之后刷新页面，它不再显示；没有这样的变化时不显示这一部分。
- **状态**：未实现
- **端到端测试**：未实现

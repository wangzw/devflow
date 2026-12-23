# dashboard 模块

`dashboard` 给用户看三件事：有什么在等人处理，工作进展到哪里，大概还要多久。它是最上层的业务模块，从 [ledger](design-ledger.md)、[reconcile](design-reconcile.md)、[telemetry](design-telemetry.md)、[session](design-session.md)、[notify](design-notify.md) 和 [external](design-external.md) 读取数据，拼成一份 JSON，再由一个静态网页显示；网页的 Trains 面板另外经同源只读 HTTP 接口直接读取 observe 的数据（[train](design-train.md)）。首页在八个区块之前有顶部总览条，按次序汇总 11 项数量，点击只展开、滚动并聚焦对应区块；其下从上到下是 Needs you、Agent anomalies、Tasks、Units、Trains、Sessions、Decisions 和 Statistics 八个区块；Needs you、Agent anomalies、Tasks 和 Decisions 默认收起并显示条数或语义计数，Agent anomalies 显示异常收敛汇总，Decisions 按用户、Agent 和异常说明分类，Units 的卡片默认显示带时长和 blocked、等待数量的摘要，展开显示任务标记和明细，Trains 按项目显示合并列车的 target 状态、队列、最近落地和按需展开的详情（REQ-dashboard-040、REQ-dashboard-042、REQ-dashboard-048）。Units 看板按优先级默认展开 Queued 和 In progress、收起低优先级列，看板前汇总 Top blockers（REQ-dashboard-043）；超过平时用时 5 倍的单元显示超长提示，Tasks 行显示状态明细和通往 Units 的内部链接，单项目视图省略重复的项目徽章和 issue 前缀，Sessions 默认只显示需要关注的会话并把健康会话收在折叠里（REQ-dashboard-047）。页面按区块签名局部刷新并保持焦点、滚动和打开状态（REQ-dashboard-044），页头吸顶并提供暂停/恢复、手动刷新和已变化标记（REQ-dashboard-045），提供跳到主内容的链接、唯一页头回放链接、AA 对比度、进度文字明细、可访问名称、清晰焦点和减少动态效果（REQ-dashboard-046）。它没有自己的表，也没有任何修改的接口。心智模型是：本机最近 30 个日历日的统计按查询范围、最大变化序号、本机日期、窗口边界、窗口起点本机日期、按结束时刻选取条目的统计周期起止时刻、各项目 target-ci 指标中位数、次数指纹和各项目自报内容的指纹缓存，有效期为下一个本机午夜、周期结束时刻和最早离开窗口的 CI 记录时刻中的最早者；最近完成按查询范围、最大变化序号、本机日期和窗口边界缓存，未结束条目和挡住它们的依赖按查询范围、最大变化序号、本机日期和窗口边界缓存，平时用时按项目、条目种类、离开的状态和最大变化序号缓存，其余内容每次刷新都重新拍一张全景照片。

另有一个[回放](../../glossary.md)页面，按时间播放一个项目一段时间里的经过。它的数据取自同样几个模块，外加 `telemetry` 按时间段的活动和明细、`reconcile` 的异常历史和停机时段；单元的阶段和会话没有活动时的说明由本模块算出，起因只显示账上登记的，播放在浏览器里进行。

## 职责

- 提供一个网页，在一页里显示全部项目，也可以只看一个。首页在最上方有顶部总览条，其下按 Needs you、Agent anomalies、Tasks、Units、Trains、Sessions、Decisions 和 Statistics 八个区块排列，Needs you 排在最前面，Agent anomalies 紧跟其后，Trains 在 Units 和 Sessions 之间；Needs you、Agent anomalies、Tasks 和 Decisions 默认收起，标题显示条数或语义计数，Agent anomalies 提供收敛汇总和分组，Decisions 提供分类筛选和批次，Units 卡片默认显示带时长和 blocked、等待数量的摘要，展开显示任务标记和明细（REQ-dashboard-040、REQ-dashboard-042）；Units 看板默认展开 Queued 和 In progress、收起低优先级列，并汇总 Top blockers（REQ-dashboard-043）。总览条、超长用时提示、Tasks 状态明细与内部锚点、单项目标识去重和 Sessions 健康分组见 REQ-dashboard-047。页面按分区签名局部刷新并保持焦点、滚动和打开状态（REQ-dashboard-044），页头吸顶并提供暂停/恢复、手动刷新和已变化标记（REQ-dashboard-045），支持跳到主内容、唯一回放链接、清晰焦点、AA 对比度、进度文字明细、可访问名称和减少动态效果（REQ-dashboard-046）。
- 提供网页上的 Trains 面板，在全部项目或单个项目的视图里只读显示合并列车的 target 状态、队列、最近落地和展开详情；数据来自 observe 的同源只读 HTTP API。缺省配置启用 observe 与 train，Trains 面板默认就有数据，不需要额外配置；`observe.metrics` 仍缺省关闭，不影响面板数据。显式设置 `observe.enabled: false` 时面板显示安全不可用状态，不伪造数据，不调用写接口，也没有修改入口（REQ-dashboard-048、REQ-dashboard-051、REQ-dashboard-052）。
- 提供网页用的数据接口，在一个只读事务里读出全部区块的内容和页面用的结构化字段，包括异常历史汇总、决策分类、各会话最近一次查询通知的时间和唤醒状态，以及认不出项目的[搁置](../../glossary.md)的变化。
- 计算本机最近 30 个日历日统计的数值、完成数量和走势。
- 提供回放页面、它的数据接口和遥测明细接口，为回放算出单元的阶段和会话没有活动时的说明（REQ-replay-001 至 REQ-replay-021）。
- 把网页文件（包括 `favicon.ico`）嵌入二进制，交给 `host` 装配。

### 非职责

- [待定事项](../../glossary.md)的答复和[异常](../../glossary.md)的处理。用户在任意一个会话里告诉 Agent，由会话登记。
- 推导当前状态、依赖和平时用时，由 `ledger` 负责；判断异常，由 `reconcile` 负责。
- 合并列车的调度、检查执行、排队推进、重试、暂停和落地，由服务内的 [train](design-train.md) 负责。本版 Dashboard 只在 Trains 面板里通过 observe 的只读 HTTP API 显示 target 状态、队列、最近落地和按需详情；单元卡片仍只显示已上车多久，不显示排队位置和检查结果（REQ-dashboard-017），面板不提供写操作或新的服务端聚合接口（REQ-dashboard-052）。
- 按日期范围统计单元和会话、找缺陷来源，由 [stats](design-stats.md) 负责。
- 监听、端点和对 `Host` 请求头的检查，由 [host](design-host.md) 负责。
- 主动提醒用户。

## 外部接口契约

### 网页

网页在监听地址的根路径上，由 speed 的 webui 模块（[REF-speed](../../references.md)）提供，文件随二进制嵌入，不从其他地址加载任何资源。网页文件是 `index.html`、`style.css`、`app.js`、`render.js`、`trend.js`、`trains.js` 和 `favicon.ico`，都在 `internal/dashboard/web` 下；`index.html` 用 `<link rel="icon" href="/favicon.ico">` 链接图标，浏览器请求 `/favicon.ico` 得到有效的 icon 文件，不返回 404（REQ-dashboard-030）。`host` 用本模块导出的文件系统构造 webui。

地址里的查询参数 `project` 写项目全名，表示只看这个项目，例如 `/?project=example/app`；不写就显示全部。选择写在地址里，刷新页面和保存书签都不丢（REQ-dashboard-002、REQ-dashboard-003）。

`body` 的第一个子元素是跳到主内容的链接 `<a class="skip-link" href="#content" data-focus-key="skip-link">Skip to content</a>`；主内容是 `<main id="content" tabindex="-1">`。跳转链接平时视觉隐藏但仍在可访问树和 Tab 顺序中，获得焦点时出现在页头之上；用键盘激活后地址 hash 为 `#content`，焦点和滚动到主内容，不触发请求（REQ-dashboard-046）。

页头吸顶（`position: sticky; top: 0`，实色背景和底边），包含标题、唯一的回放入口 `#replay-link`（文字 `Replay`，初始 `href="/replay/"`，不设 `aria-current`，选定项目时保持 `/replay/?project=<encoded>`；`data-focus-key="replay-link"`）、读取状态 `#status`、状态时间 `#status-time`、刷新控件组 `.refresh-controls` 和已变化标记 `#changed-marker`。项目导航 `#projects` 只列 `All projects` 和每个已登记项目一个链接，不再为每个项目生成第二个 `Replay` 链接；链接的焦点键为 `project:all` 和 `project:<项目名>`。`#status` 保留 `role="status"` 和 `aria-live="polite"`，`#status-time` 紧邻其外；`main#content` 和跳转目标带 `scroll-margin-top`，吸顶页头不遮挡跳转（REQ-dashboard-033、REQ-dashboard-045、REQ-dashboard-046、REQ-replay-020）。刷新控件组是 `<div class="refresh-controls" role="group" aria-label="Refresh controls">`，包含 `#refresh-toggle`（`type="button"`，初始文字 `Pause refresh`，`data-focus-key="refresh-toggle"`）、`#refresh-now`（`type="button"`，文字 `Refresh now`，`data-focus-key="refresh-now"`）和 `#changed-marker`（初始 `hidden`，`role="status"`，`aria-live="polite"`，文字 `Changed since last viewed`，内含 `#mark-viewed` `type="button"` `Mark as viewed`，`data-focus-key="mark-viewed"`）。控件组不插在 `#status` 和 `#status-time` 之间，不改变标题、导航和主内容的次序（REQ-dashboard-045）。

主内容开头、`#needs` 之前有一个紧凑的顶部总览条 `<nav id="overview" class="overview" aria-label="Supervisor overview" hidden>`，内部是空的 `<div class="overview-items" data-overview-items>`，不属于 `main > section`，所以八个区块的顺序、`aria-labelledby`、`h2` 和标题按钮都不变（REQ-dashboard-005、REQ-dashboard-047）。每次成功渲染按现有数据计算并按固定次序显示 11 项：`Needs you`（过滤后的 `waiting[]` 条数）、`Active anomalies`（过滤后的 `anomalies[]`）、`Open tasks`（过滤后的 `active.tasks[]`）、`Open units`（过滤后的未结束单元数）、`In progress`（未结束单元中 `boardColumn(status).key === "in-progress"` 的数量，含 `Returned`）、`Returned`（状态为 `Returned` 的数量）、`Waiting`（有开放等待记录的未结束单元数）、`Blocked`（有 blocked 项的未结束单元数）、`Unusually long`（未结束、未 blocked、`usual_seconds` 为正且从 `now` 到 `status_at` 的已用时间达到 5 倍平时用时的单元数）、`Decisions changed`（过滤后的 `decisions[]` 中 `corrected_at` 非空的条数）和 `Sessions flagged`（需要关注的会话数，见下文 Sessions）。`Open units` 到 `Unusually long` 共用 Units 看板的记录集合：`active.tasks[].units[]` 加根级 `active.units[]`，先按与页面相同的项目过滤；`Waiting` 计的是有开放等待记录的单元数，不是等待记录总条数；过滤后没有任何单元带正 `usual_seconds` 时省略 `Unusually long`，不显示误导性的 0。来源数组或对象缺失、类型不合法时省略对应项而不报错；来源可用且计数为 0 时显示 0。首次成功渲染前和从未成功渲染时总览条保持 `hidden`，即使成功渲染后所有项都被省略也保持隐藏。每一项是 `<a class="overview-item" href="#<section>" data-overview-target="<section>" data-overview-key="<key>" data-focus-key="overview:<key>" aria-label="<label>: <count>">`，内部有 `.overview-label` 和 `.overview-count`，点击或键盘 Enter 只做页面内动作：阻止默认跳转，若目标区块默认收起先把正文 `hidden = false` 并同步标题按钮的 `aria-expanded = "true"`，再滚动并聚焦目标 `<section>`（必要时设置 `tabindex="-1"` 和 `data-focus-key="section:<id>"`）；不折叠其他区块，不修改过滤条件、地址、查询参数、hash 或存储，不发请求。触控目标高度至少 44px，使用现有 `:focus-visible` 样式。刷新成功后按新数据重算并保持焦点；未知项目时总览隐藏；显示失败回滚连同 `#overview` 的 `hidden`、子节点和焦点状态一并恢复。

主内容从上到下是八个区块，依次是 `#needs`（Needs you）、`#anomalies`（Agent anomalies）、`#tasks`（Tasks）、`#units`（Units）、`#trains`（Trains）、`#sessions`（Sessions）、`#decisions`（Decisions）和 `#stats`（Statistics）；每个区块有一个 `h2`，由 `aria-labelledby` 引用，正文放在 `[data-section-body]` 里。`#needs`、`#anomalies`、`#tasks`、`#decisions` 的 `h2` 里放一个 `button.section-toggle`，写明 `aria-expanded` 和 `aria-controls`，指向带 `id`（`needs-body`、`anomalies-body`、`tasks-body`、`decisions-body`）和 `hidden` 的正文；标题旁的 `[data-section-count]` 在每次成功渲染后写语义计数：Needs you 和 Tasks 写 `(N)`，Decisions 写 `Decisions (N · U user)`（N 为 0 时 `(0)`），Agent anomalies 有合法 `anomaly_summary` 时从 `Agent anomalies (active A)` 开始，7 天窗口 `cleared + dismissed > 0` 时追加 ` · 7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 ` · main <可读种类>`，`active` 为 0 且 7 天窗口 `raised`、`cleared`、`dismissed`、`recurring` 全部为零时写 `(0)`，缺少或畸形 `anomaly_summary` 时回退为 `(N)`；首次成功渲染前为空；`#units`、`#trains`、`#sessions`、`#stats` 保持直接 `h2`。`#stats` 保持展开，不添加 `.section-toggle`、`hidden` 或计数，内部按项目渲染的口径说明、关键数字和图表见下面“统计”一节（REQ-dashboard-041）。`#trains` 也保持展开，没有折叠按钮，正文由 `trains.js` 独立填充，见下文“Trains 面板”；`render.js` 负责其余七个数据区块。四个默认收起区块的行为不变，点击标题或按钮以及键盘 Enter、Space 展开或收起，只影响本区块；刷新更新正文内容时不改变 `hidden` 和 `aria-expanded`（REQ-dashboard-040、REQ-dashboard-042）。所有可交互元素带唯一的 `data-focus-key`，可重建的重复项带稳定的 `data-render-key`，内部滚动容器带 `data-scroll-key`（`#units .units-board` 为 `units-board`）；默认折叠区块的切换键为 `section-toggle:<section id>`，单位卡片切换键为 `unit-toggle:<unit key>`，任务、决策、列折叠和图表明细汇总以及各链接沿用稳定键规则（REQ-dashboard-044）。

只选一个项目时（`project` 参数非空、去除空白后与条目或目标项目大小写不敏感地相等），页面生成的属于该项目的条目、任务、任务单元、单元、决策和等待行不渲染 `.project` 徽章，结构化 issue 链接、引用、任务标记和条目标识把 `owner/repo#N` 显示为 `#N`，链接保留完整 issue 的 `aria-label`，文本引用保留完整 issue 的 `title`，外部链接的 `href`、`target="_blank"` 和 `rel="noopener"` 不变；跨项目目标、多项目视图和自由文本不解析、不改写，内部键（`unit:<source>:<project>:<item-id>`、`task:<project>:<id>`、`decision:<project>:<id>` 等）和 `issueHref` 不变（REQ-dashboard-047）。

没有内容的区块显示空状态，Needs you 没有待定事项时只显示一行“Nothing is waiting for you.”，Agent anomalies 没有当前异常时显示说明“These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.”和一行“No anomalies.”（只有历史汇总时在空行前显示汇总），Tasks 显示“No open task.”，其余区块显示“None”（REQ-dashboard-005、REQ-dashboard-006、REQ-dashboard-012）；空状态在区块展开后可见，没有内容和历史时标题计数为 `(0)`（REQ-dashboard-040）。没有登记过项目时各数组为空，总览条按可用来源显示各项 0，并因没有任何正平时用时省略 `Unusually long`（REQ-dashboard-047）。

Units 的每张卡片默认显示摘要：issue 链接和标题、状态、负责的会话（已结束的卡片有会话时显示）、按原规则显示的 `.timing`（未结束且没有被挡住时写已停留多久和平时用时，已结束写结束多久，被挡住时不显示）、非零时的 `.summary-blocked`（`N blocked`）和 `.summary-waits`（`M waiting`）以及 `Details` 按钮；按钮写明 `aria-expanded` 和 `aria-controls`，指向默认 `hidden` 的详情容器 `.unit-card-details`。达到使用平时用时 5 倍的未结束未 blocked 单元在状态标签之后显示 `.badge.stuck-cue[data-stuck="true"]`，文字“Unusually long (5× usual)”。展开详情后显示任务标记 `.task-badge`、blocked 标记和结构化链接、开着的等待记录明细；任务仍在活动 Tasks 中时，`.task-badge` 之后另有内部链接 `.task-view-link`（文字“View task”），点击展开 `#tasks` 折叠、打开匹配的 `details.task-row`、加 `.anchor-target`、滚动并聚焦该行 `<summary>`，无匹配时聚焦 `#tasks`，不触发卡片开合、不改地址、不发请求。Unit 卡片带 `data-task-key` 或 `data-root-unit="true"`，与 Tasks 行的 `data-task-key` 一致。点击卡片内非交互区域或 `Details` 按钮以及键盘 Enter、Space 切换，卡片之间互不影响；点击 issue 链接、blocked 链接和按钮本身不会触发第二次切换。`.section-toggle`、`.decision-filter-button` 和 `.unit-toggle` 的点击或触控目标高度至少 44px，使用可见的 `:focus-visible` 轮廓（REQ-dashboard-025、REQ-dashboard-040、REQ-dashboard-047）。Tasks 展开后的单元行保持现有单行摘要，不另加折叠。

Units 看板先显示 Top blockers 汇总，再显示看板（REQ-dashboard-043）。Top blockers 从当前项目范围内单元级 `blocked[]` 汇总，按目标条目或精确文字聚合，标题写不同 blocker 的条数，每项写被它挡住的不同单元数，排序、前 5 项和余项的折叠见下文“Units 看板”。看板列按优先级呈现：Queued 和 In progress 列始终展开；In review、Ready to land、Done, last 7 days 以及有未知状态时的 Other 列在有卡片时默认收起，列标题里的 `button.column-toggle` 写明 `aria-expanded` 和 `aria-controls`，指向默认 `hidden` 的 `.column-body`；零计数列紧凑显示列名、数量和 `None`，没有切换按钮。列标题始终显示数量，列内有被挡单元时显示 `N blocked`。点击列标题按钮或按键盘 Enter、Space 只切换本列，列的展开状态用键 `units-column:<key>` 在刷新和出错回滚后保留，新出现的列默认收起；列切换按钮的点击或触控目标高度至少 44px，使用可见的 `:focus-visible` 轮廓（REQ-dashboard-025、REQ-dashboard-040、REQ-dashboard-043）。列的次序和列内次序不变（REQ-dashboard-024）。

Tasks 的任务行和“Units without a task”行在对应单元列表里有被挡单元时显示 `.badge.blocked-count`（`N blocked`），为 0 时不显示；展开后的单元行保留原有 blocked 文字、等待记录和任务标记（REQ-dashboard-008、REQ-dashboard-011、REQ-dashboard-043）。

单项目视图（`render(data, project)` 的 `project` 去除首尾空白后非空）中，属于所选项目的 issue 在 Units 看板卡片及其详情、Top blockers、Tasks 任务行和展开单元行里显示为 `#N`，所属项目与所选项目不同或无法匹配 `owner/repo#N` 时保留完整 `owner/repo#N` 文案，不单独添加 `.project` 徽章；链接 `href`、`data-project` 和条目编号不变。Tasks 任务行和展开单元行在项目匹配时省略 `.project` 标签；全部项目视图保留 `.project` 标签和完整 `owner/repo#N` 文案。卡片 `Details` 按钮的 `aria-label` 仍用完整的 issue 标签，任务标记在同项目时写 `task #N`，跨项目时写 `task <owner>/<repo>#N`。匹配 `owner/repo#N` 的 issue 标识带 `.issue-id` 并保持单行，匹配不上的长文字照常换行，360px 页面不横向溢出（REQ-dashboard-025、REQ-dashboard-043）。

所有显示的绝对时刻都按 RFC 3339 解析，用浏览器本地时区和当时的偏移显示成 `YYYY-MM-DD HH:MM:SS UTC±HH:MM`；页头状态时间、决策、会话、Trains 面板的 `observed_at` 和 `landed_at` 以及其他绝对时刻都用这一格式。相对时长从 `now` 算起。服务器本地时间的文字不在浏览器时区不同时照抄显示（REQ-dashboard-029）。

`#trains` 位于 `#units` 之后、`#sessions` 之前，由直接 `h2`（文字 `Trains`）和 `[data-section-body]` 组成，没有折叠按钮，初始正文为空。`app.js` 在每次成功渲染 `/api/v1/dashboard` 数据后动态导入 `/trains.js`，把 `data.projects` 或地址里选中的 `project` 交给面板；模块加载失败时正文显示“Trains data unavailable.”，其他区块继续工作，下一次成功的 dashboard 刷新再重试。全部项目视图按 `data.projects` 的顺序为每个项目生成一组并写项目名，`?project=` 视图只请求并显示选中的项目；没有登记过项目时显示“No projects registered.”且不发 observe 请求，未知项目隐藏包括 `#trains` 在内的全部区块且不发 observe 请求。加载中显示“Loading trains...”，项目没有 target 时显示“No trains configured.”，没有落地时显示“No recent landings.”；observe 的失败按项目和 fleet、report、detail 分别显示安全错误并保留上一次成功内容。Trains 的展开状态、焦点和窗口滚动位置在刷新后保持；它只读、不写 `localStorage`，不改页头 `#status`，也不改变其余七个由 `render.js` 负责的区块（REQ-dashboard-048、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052）。详细行为见下文“Trains 面板”。

### 数据接口

`GET /api/v1/dashboard`，参数 `project` 可以不写，写了没有登记的项目返回 `unknown-project`。它不需要会话标识，也不导出为 MCP 工具。应答带 `Cache-Control: no-store`，顶层字段如下：

| 字段 | 内容 |
|---|---|
| `now` | 读取的时刻，网页用它计算“多久了” |
| `projects[]` | 全部已登记项目的名字，用于切换，不受 `project` 影响 |
| `waiting[]` | 等人处理的待定事项，显示在 Needs you |
| `active` | 正在进行，`{tasks[], units[]}` |
| `anomalies[]` | 当前的异常，显示在 Agent anomalies |
| `stats[]` | 统计，每个项目一项，末尾追加 `outcomes` |
| `finished[]` | 最近完成 |
| `decisions[]` | 最近决策 |
| `sessions[]` | 会话 |
| `anomaly_summary` | 异常历史汇总和规则改进信号，见下文（REQ-dashboard-042） |
| `shelved_changes[]` | 认不出项目的[搁置](../../glossary.md)的变化，显示在 Agent anomalies，见下文（REQ-dashboard-055） |

条目写成 `{id, kind, title, issue, status}`，会话写当前的名字，时间是 RFC 3339。每一项都带 `project`，全部项目放在一页时能看出属于哪个。

`GET /api/v1/dashboard` 保留原有字段和含义，并新增下列结构化字段；这些字段总是出现，数组为空时是 `[]`，对象为空时是 `null`：

| 字段 | 内容 |
|---|---|
| `active.tasks[].total_units` | 这个任务下全部单元的数量，包括已落地、已完成和撤回的单元 |
| `active.tasks[].landed_units` | 这些单元中状态是 `Landed` 的数量，与 `summary` 的已落地数含义相同 |
| `active.tasks[].all_units` | 任务的全部单元，每项写法与 `active.tasks[].units[]` 的单元项相同，按项目名和条目编号排列；已结束的单元 `blocked` 和 `waits` 为空，其他字段照常给出。`active.tasks[].units` 仍只含未结束的单元 |
| `finished[].task` | 已完成单元所属的任务，任务已经结束也能给出；条目本身不是单元或没有上级时为 `null` |
| `active.tasks[].units[].blocked[].item`、`active.units[].blocked[].item` | `kind` 是 `dependency` 时是未满足依赖的目标条目；`kind` 是 `pending` 时是 `null`。原来的 `kind` 和 `text` 不变 |
| `stats[].phases[]` | 原有 `kind`、`from`、`from_label`、`median_seconds`、`count` 和 `trend` 保留字段名和类型，统计口径改为下面“统计”一节（REQ-dashboard-013、REQ-dashboard-041）；另加 `name`（完整的 `from..to` 转移名，例如 `started..submitted`）、`to`（目的状态）和 `to_label`（目的状态的显示名）；`from` 仍是出发状态 |
| `stats[].outcomes` | 本机最近 30 个日历日内结束的条目数量，固定包含 `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和 30 个本机日期桶的 `trend[]`；只计周期内已结束且状态匹配的条目，撤回和未结束的不计，四个总数等于 `trend[]` 对应字段之和；`trend[]` 的日期与 `returned.trend`、`tokens.trend` 相同，零值写 0；旧服务端响应缺少这个对象时页面写 `Unavailable`。见下面“统计”一节（REQ-dashboard-041） |
| `decisions[].category` | 决策分类，只能是 `user`、`agent` 或 `anomaly_dismissal`：`source` 是用户时为 `user`，否则被本轮历史异常引用的决策为 `anomaly_dismissal`，其余为 `agent`；不解析显示文字（REQ-dashboard-042） |
| `decisions[].dismiss_anomaly_ids` | 该决策说明原因的全部历史异常 ID，去重升序；没有时是 `[]`（REQ-dashboard-042） |
| `anomaly_summary` | 异常历史汇总，见下文“异常历史汇总” |
| `sessions[].last_queried_at` | 这个会话在 notify 里的 `queried_at`，一般就是最近一次以这个会话的身份调用 `notify.events` 的时间；应答分页时的取法和只增不减的规则见 [notify](design-notify.md#核心数据结构)；从未调用时为 `null`；不按 `project` 参数过滤（REQ-dashboard-053） |
| `sessions[].wake` | 这个会话的[唤醒](../../glossary.md)状态，只能是下列三个值之一，`peers` 和 `ineffective` 都以服务启用 peers（[REF-peers](../../references.md)）为前提：会话保存的 peers 地址有效、服务已经登记到 Broker、peers 唤醒没有判为失效的是 `peers`；地址有效，而服务没有登记到 Broker 或者 peers 唤醒判为失效的是 `ineffective`；其余是 `none`，包括没有地址、地址失效的会话，以及没有装配 peers 时的全部会话，不论它有没有保存地址，这样的会话没有[唤醒通道](../../glossary.md)（REQ-dashboard-053） |
| `shelved_changes[]` | notify 搁置表里认不出项目的变化，每项 `{source, sequence, failures, last_error, first_failed_at, last_failed_at}`，即来源、序号、失败次数、最近一次的错误、首次和最近一次失败的时间，按 `source`、`sequence` 升序；它们不属于任何项目，不受 `project` 参数影响；没有时是 `[]`（REQ-dashboard-055） |

两个 `sessions[]` 字段取自 notify 的 `ReadStates(tx)`，`shelved_changes[]` 取自 notify 的 `Shelved(tx)` 里项目为 0 的项，两个接口的约定见 [notify](design-notify.md#供其他模块调用)。`ReadStates` 对每条会话记录各给一行，没有查询记录的会话最近一次查询的时间为空；只有名字没有对应会话记录的卡片，`last_queried_at` 是 `null`，`wake` 是 `none`。

原有字段不重命名、不删除，旧页面忽略新增字段也能照常显示；`stats[]` 只在末尾追加 `outcomes`，CI、token 和自报内容与统一的本机最近 30 个日历日窗口一致（REQ-dashboard-041）。任务计数、进度条、已完成条目的任务标记和依赖目标的 issue 链接都取自这些字段，不从 `summary` 或 `blocked[].text` 里解析（REQ-dashboard-031）。

#### 异常历史汇总

`anomaly_summary` 总是出现，没有项目或没有异常时为全零对象、数组为 `[]`。读取时对查询范围内的每个项目在同一个只读事务里调用一次 `reconcile.History(tx, project, now-30*24h, now+1ns)`；`to` 多留 1 纳秒以包含恰好等于 `now` 提出的异常；没有项目时不调用。7 天窗口起点为 `now-7*24h`，30 天窗口起点为 `now-30*24h`，窗口上界包含 `now`。字段如下（示例）：

```json
{
  "anomaly_summary": {
    "active": 1,
    "windows": {
      "7d": {
        "raised": 1,
        "cleared": 0,
        "dismissed": 0,
        "recurring": 0,
        "by_kind": [
          {"kind": "issue-unrecorded", "raised": 1, "cleared": 0, "dismissed": 0, "recurring": 0}
        ],
        "top_dismiss_reasons": []
      },
      "30d": {
        "raised": 1,
        "cleared": 0,
        "dismissed": 0,
        "recurring": 0,
        "by_kind": [],
        "top_dismiss_reasons": []
      }
    },
    "improvement_signals": [],
    "active_details": [
      {
        "id": 3,
        "recurrence": 0,
        "related_dismiss_reason": "",
        "related_dismiss_count": 0,
        "improvement_reason": "",
        "improvement_dismissed": 0
      }
    ]
  }
}
```

- `active` 是查询范围内当前 `anomalies[]` 的条数。
- 窗口计数按记录的事件时刻落在窗口内计算：`raised` 计 `RaisedAt` 在窗口内的记录；`dismissed` 计 `DismissedAt` 在窗口内的记录；`cleared` 只计 `ClearedAt` 在窗口内且 `DismissedAt` 不在窗口内的记录，同一窗口内既说明原因又清除的只计 `dismissed`，不重复计 `cleared`；`DismissedAt` 在窗口之前、`ClearedAt` 在窗口内的计 `cleared`。
- `recurring` 是窗口内 `raised` 的记录中，在同一次 30 天历史查询结果里存在更早的、同项目、同种类、同条目（`Item` 为 nil 也算同一种 nil 条目）且按 `(RaisedAt, ID)` 排序在前的记录的数量。`by_kind` 按同样口径聚合四项，只列至少一项非 0 的种类，按 `kind` 升序；`top_dismiss_reasons` 按窗口内 `dismissed` 记录的非空 `DismissReason` 精确字符串分组，按 `dismissed` 降序、原因升序取前 5 条，`kinds` 为该原因涉及的种类升序数组。
- `improvement_signals` 取 30 天窗口内所有非空 `DismissReason` 中 `dismissed >= 2` 的原因（不受前 5 条限制），每条 `{reason, dismissed, kinds, last_at}`，`kinds` 为涉及的种类升序数组，`last_at` 为这些说明原因中最晚的 `DismissedAt`，用 `clock.Local` 格式化为 RFC 3339；按 `dismissed` 降序、原因升序。
- `active_details` 每个当前活动异常一项，按异常 ID 升序。`recurrence` 为同项目、同种类、同条目且按 `(RaisedAt, ID)` 严格更早的记录数；`related_dismiss_reason` 和 `related_dismiss_count` 取同项目、同种类、同条目在 30 天窗口内被说明原因（非空原因）的记录，`count` 为条数，`reason` 为按 `(DismissedAt, ID)` 最晚一条的原因，没有时为空字符串和 0；`improvement_reason` 和 `improvement_dismissed` 从 `improvement_signals` 中取 `kinds` 包含该异常种类的第一条，没有时为空字符串和 0。
- 所有新增数组空时为 `[]`，对象和字符串字段始终出现；`/api/v1/replay` 不新增这些字段；分类和汇总不使用问题、理由、选择等显示文字，也不解析异常说明里的编号（REQ-dashboard-042）。

Needs you 与 Agent anomalies 的分开在前端完成，决策分类、异常说明批次和异常收敛汇总读取接口新增的 `decisions[].category`、`decisions[].dismiss_anomaly_ids` 和 `anomaly_summary`；页面不重新解析说明文字，也不请求新接口。`/api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 每一项原有字段的名称、类型、顺序和含义不变，`/api/v1/replay` 不变，新增字段只增不改（REQ-dashboard-039、REQ-dashboard-042）。`anomalies[]` 仍由 `reconcile.Current` 提供，只包含已提出、未说明原因、未清除的当前异常；已说明或用 `reconcile.dismiss` 消除的异常明细不在主页面，其历史和汇总来自 `anomaly_summary`，完整经过在回放页面里。
Statistics 改版不改变 `/api/v1/stats`、接口的顶层字段、路由、CSP、`Host` 检查、只读模型和旧页面兼容（REQ-dashboard-039、REQ-dashboard-041）。

这份数据只供网页使用，字段随网页一起改变，不对其他程序保证稳定。

Trains 面板不从 `/api/v1/dashboard` 读取合并列车数据，不为 `GET /api/v1/dashboard` 新增 train 字段，也不改变它的参数、计算和路由；`GET /api/v1/replay` 也不因 Trains 面板改变。浏览器在 Trains 面板里直接调用 observe 的同源只读 HTTP API，dashboard 服务端不新增聚合接口或路由（REQ-dashboard-051、REQ-dashboard-052）。

#### Trains 面板使用的 observe 接口

observe 接口是公开的只读 `GET` 接口，不需要会话标识，与网页同源；成功响应带 `X-Devflow-Observe-Schema: devflow.observe/v1`、`Cache-Control: no-store` 和 JSON 内容类型，错误响应是 apperr 的 problem JSON，`type` 使用 `urn:devflow:*`，`detail` 是错误说明。Trains 面板只调用以下三个接口，不调用 changes 长轮询或 metrics：

| 请求 | 参数 | 响应和用途 |
|---|---|---|
| `GET /api/v1/observe/trains?project=<owner/repo>` | `project` 必填，写项目全名 | FleetView，`schema` 为 `devflow.observe.fleet/v1`，`targets[]` 按 target 名排序，每项含 `target`、`source`、`phase`、`cursor`、`head`、`next_base`、`open_segments`、`failed_segments`、`broken`、`paused`、`observed_at`。单个 target 读取失败时该项 `phase` 为 `unknown` 且其他字段为零值；全部 target 或配置读取失败返回 apperr（例如 502 `urn:devflow:external-unavailable`）；项目未登记返回 404 `urn:devflow:unknown-project`。用于项目内 target 行 |
| `GET /api/v1/observe/trains/<target~encoded>?project=<owner/repo>` | 路径 `target` 中的 `/` 替换为 `~` 后再 URL 编码；`project` 必填 | TrainView，`schema` 为 `devflow.observe.train/v1`，成功响应带弱 ETag `ETag` 和 `X-Devflow-Observe-Cursor`；面板不发送 `If-None-Match`，每次展开或刷新展开中的 target 都取完整响应。字段见下文“Trains 面板” |
| `GET /api/v1/observe/report?project=<owner/repo>` | `project` 必填；面板不传 `target` 和 `since`，使用服务端 `observe.report-window`（默认 24 小时） | ReportView，`schema` 为 `devflow.observe.report/v1`，`targets[].landed[]` 每项含 `segment_id`、`tag`、`base`、`head`、`landed_at`、`duration_seconds`；`errors[]` 每项含 `target`、`cause`。部分 target 失败时成功目标仍在 `targets[]`，失败目标记在 `errors[]`；全部 target 失败返回 502 `urn:devflow:external-unavailable`。面板只使用 `targets[].target`、`landed[]` 和 `errors[]` |

请求固定为 `GET`，`cache: "no-store"`，只设置 `Accept: application/vnd.devflow.observe+json; version=1` 请求头，不带 Cookie、Authorization 或自定义会话头，10 秒后由 `AbortController` 中止。HTTP 状态为 200 且 JSON 的 `schema` 正好是目标 schema 时才接受响应；其他状态下非 200 只把 `urn:devflow:` 开头的 problem `type` 和 `detail` 作为安全文字显示，没有时写 `Observe request failed (HTTP <状态码>)`；JSON 无法解析或 schema 不匹配写“Unexpected observe response”，不按错误结构渲染。404 单独作为不可用处理：显式关闭 observe 的部署（`observe.enabled=false`；观察面缺省启用）不装配 observe 模块，所有 `/api/v1/observe/*` 返回 404，面板显示安全不可用状态而不是错误细节（REQ-dashboard-051、REQ-dashboard-052）。

### 只读

数据接口只登记 GET，网页的端点只应答 GET 和 HEAD，其他方法返回 405（REQ-dashboard-001）。页面上没有表单和按钮能改变账、异常或外部系统，只有切换项目、展开或收起内容、选择决策分类筛选、操作图表、跳到主内容、暂停或恢复自动刷新、手动刷新、标记已查看以及跳到 issue 和回放的链接；四个默认折叠区块、决策筛选、批次和异常分组、单元卡片、看板列、顶部总览项、Tasks/Units 内部锚点、Sessions 健康折叠和 Trains 的 target 详情只切换 DOM 的 `hidden`、`open`、`aria-expanded`、`aria-pressed`、`tabindex` 和 `.anchor-target` 等属性或类，Top blockers 的余项沿用 `details` 展开，图表的键盘遍历和提示只更新当前点与提示层，`Data table` 和 `How these numbers are counted` 只切换收起的正文；暂停、恢复、跳转和标记只改内存或本地 `localStorage` 的已查看签名，不发请求，`Refresh now` 在没有进行中的请求时只发一次 GET，所有点击都只产生 GET 或没有请求。展开 Trains 的 target 详情和刷新已展开的详情会产生对 observe 同源接口的只读 GET，其他 Trains 操作不发请求；Trains 面板的状态只保存在内存，不写本地存储，不修改地址、查询参数或 hash（REQ-dashboard-001、REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-042、REQ-dashboard-043、REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-047、REQ-dashboard-050）。
页面只加载随页面提供的文件，不从其他地址加载资源，也不执行页面文件之外的脚本；来自会话、observe 和外部系统的文字一律作为文字插入，不解析显示文字来推导分类或历史（REQ-dashboard-034、REQ-dashboard-051）。Top blockers 和看板列的聚合只在浏览器内从现有字段计算，不新增字段或请求；分开 Needs you 和 Agent anomalies、增加决策分类和异常历史汇总只扩展 `/api/v1/dashboard` 的只增不改字段，顶部总览条、超长用时提示、Tasks 状态明细与内部锚点、单项目去重和 Sessions 健康分组也不新增请求、字段、路由或外部依赖；内容安全策略、`Host` 检查、不需登录和只读模型都不变；Statistics 改版以及新增的刷新控件和标记同样保持这些边界（REQ-dashboard-039、REQ-dashboard-041、REQ-dashboard-042、REQ-dashboard-043、REQ-dashboard-045、REQ-dashboard-047）。Trains 面板只在浏览器里向同源 observe 只读接口发 GET，请求不外发，不新增 dashboard 服务端路由或字段，只增加嵌入文件 `trains.js`，内容安全策略、`Host` 检查、不需登录和只读模型不变（REQ-dashboard-034、REQ-dashboard-051、REQ-dashboard-052）。

网页不需要登录，能连上监听地址的人都能打开，见[安全边界](../architecture.md#安全边界)。

### 回放页面

回放页面在 `/replay/`，是同一个 webui 里的另一个页面文件。参数写在地址里，刷新页面和保存书签都不丢（REQ-replay-019）：`project` 写项目全名；`from` 和 `to` 写 RFC 3339 的时刻，不写时是此刻之前 24 小时到此刻（REQ-replay-002）。

页面顶部有项目的选择，可选的项目取自数据接口的 `projects[]`；有时间段的选择，可以直接填起止时刻，也可以选最近一天、最近七天和最近 31 天。改了选择就改写地址，再重新读取。Dashboard 主页面的页头有唯一的回放链接 `#replay-link`，选定项目时带上项目；项目导航不再为每个项目重复生成回放链接。回放页面有回到主页面的链接，带上同一个项目（REQ-dashboard-033、REQ-replay-020）。

| 情况 | 页面显示 |
|---|---|
| 地址里没有 `project` | 项目的选择和“Choose a project”，不播放 |
| 项目没有登记 | “Project <名称> is not registered”和项目的选择，不播放 |
| 一个项目都没有登记 | “No projects registered”，不播放 |
| 时间段不合法或超过 31 天 | 数据接口的说明和时间段的选择，不播放 |

### 回放的数据接口

`GET /api/v1/replay`，参数 `project`、`from`、`to` 与页面相同；另有 `after` 和 `sessions_after`，用来续取事件和会话。它与 Dashboard 的数据接口一样不需要会话标识，不导出为 MCP 工具，只登记 GET，应答带 `Cache-Control: no-store`。

| 字段 | 内容 |
|---|---|
| `now`、`from`、`to` | 读取的时刻和这次的时间段 |
| `projects[]` | 全部已登记项目的名字，供页面选择 |
| `bucket_seconds` | 会话活动按多长切段，见[回放](#回放) |
| `raw_since` | 原始遥测从什么时刻起还在，取自 `telemetry.RawSinceTx`，在请求的只读事务里读取 |
| `items[]` | 时间段里有经过的条目，以及 `from` 时已经建立、还没有结束的条目，写法同上，另带上级 |
| `initial[]` | `from` 时还没有结束的条目各自的状态，`{item, status, since, rework}`，取自 `ledger.StatusAt` |
| `events[]` | 显示时刻在时间段里的事，`{id, at, occurred_at, display_at, by, item, event, commit, note, reason, causes, corrected_at, backfilled}`；`at` 是登记的时刻，`occurred_at` 是写明的发生时间，`display_at` 是显示时刻，排序、续取和画在哪里都用它；`causes` 是账上登记的起因，每一项是 `{kind, id, text, deleted}`，与 `ledger.show` 的写法相同，由 `EventsBetween` 一并给出，不要求它指向的条目在 `items[]` 里；没有登记起因的为空，页面写明没有起因（REQ-replay-009） |
| `next` | 事件超过一页的上限时，是下一页的游标，写明这一页最后一件事的显示时刻和事件编号，下一次带 `after` 续取；取完时为空 |
| `waits[]` | 显示的起止区间与时间段有重叠的等待记录，写法同 `ledger.show` |
| `pendings[]`、`decisions[]` | 从提出到有结果的区间与时间段有重叠的待定事项；时间段里登记的决策，每条带 `corrections[]`，是这项决策的更正，每项 `{at, by, why, before}`，写法同 `ledger.show` 的 `corrections`，没有更正时为空数组 |
| `anomalies[]` | `reconcile.History` 给出的异常，`{id, kind, item, text, recipients, raised_at, dismissed_at, dismiss_reason, dismiss_decision, cleared_at}`；`recipients` 是提出时的接收者，`dismiss_decision` 是说明原因时记入账的那条决策 |
| `gaps[]` | 服务没有运行的时段，`{from, to}` |
| `sessions[]` | 这一页的会话，每个 `{session, buckets[], days[]}`：`buckets[]` 是时间段里不早于 `raw_since` 的部分的各段，`{start, active_seconds, requests, errors, tool_calls, tool_failures, compactions, subagents, tokens}`，没有记录的段不列出；`days[]` 是时间段里整天早于 `raw_since` 的日子的每日汇总，每天一份，`raw_since` 所在的那一天不在里面 |
| `sessions_next` | 会话超过一页的上限时，是下一页从哪个会话名开始，下一次带 `sessions_after` 续取；取完时为空 |
| `drops[]` | 时间段里每天每种原因丢弃的遥测条数，不分会话 |

事件和会话分开分页：续取事件的请求只返回 `events[]` 和 `next`，续取会话的请求只返回 `sessions[]` 和 `sessions_next`，都另带 `now`、`from` 和 `to`。其余字段，即 `projects[]`、`bucket_seconds`、`raw_since`、`items[]`、`initial[]`、`waits[]`、`pendings[]`、`decisions[]`、`anomalies[]`、`gaps[]` 和 `drops[]`，不分页，只在第一页返回：它们受项目和最长 31 天的时间段限制，不计入分页的上限。只读，写法与 Dashboard 的数据接口一样只供网页使用，不保证稳定。

### 遥测明细接口

`GET /api/v1/replay/telemetry`，参数 `session` 写会话名，`from`、`to` 写时刻，跨度最长一天，另有 `after` 用来续取。返回 `{records[], next}`：这段时间里这个会话的模型请求和工具调用，也就是 `api_request`、`api_error` 和 `tool_result` 三种原始事件，按时刻和编号排列，其他事件和指标不返回；`api_error` 是失败的模型请求，带着错误信息，属于 REQ-replay-018 说的模型请求，每页最多 500 条，每条是名字、时刻和保存的属性，不含对话和工具的内容（REQ-replay-018）。还有没取完的，`next` 是 `{at, id}`，页面带 `after` 接着取。早于 `raw_since` 的时段没有结果。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 条目和当前状态、上级、依赖、待定事项、决策、开着的等待记录、统计信息、平时用时、agent 归属；回放另用 `EventsBetween`、`StatusAt`，带时间段的 `Waits` 和 `Pendings`，`Decisions`、`DecisionCorrections`、`GetMany` | 不重新推导 |
| [reconcile](design-reconcile.md) | `Current`，当前的异常；`History`，主页面异常历史汇总和决策分类，回放另用 `Gaps`；`ContentQuality`，自报内容的质量 | 主页面在每次读取的只读事务里对每个项目调用一次 `History` |
| [telemetry](design-telemetry.md) | `LastReceived`，每个会话最近一次收到遥测的时刻；`LinkTokensByDay`，统计的 Token usage；回放另用 `RawSinceTx`、`Buckets`、`Daily`、`Details` 和 `Drops` | 主页面只用前两个；回放用的读取在请求的只读事务里调用 |
| [session](design-session.md) | 会话的名字和登记名字的时刻 | — |
| [notify](design-notify.md) | `ReadStates(tx)`，每条会话记录最近一次查询的时间和唤醒状态（`peers`、`ineffective`、`none`）；`Shelved(tx)`，全部搁置的变化，dashboard 只取项目为 0 的 | 两个接口都在请求的只读事务里调用；唤醒状态由 notify 取自内存，不随事务固定 |
| [external](design-external.md) | `List`，已登记的项目 | 只读数据库里的内容，不引起对 GitHub 和 git 的读取 |
| observe HTTP API | 浏览器在 Trains 面板里调用同源只读接口 `GET /api/v1/observe/trains`、`/trains/<target>` 和 `/report` | 只在浏览器运行时调用，不是 dashboard Go 模块的依赖，不改变模块依赖图；观察面缺省启用时直接可用，显式 `observe.enabled: false` 时接口返回 404 并由面板显示不可用；只读 GET |
| speed | 声明数据接口，提供静态网页，开只读事务 | webui 独占网页的端点，所以数据接口放在 `api` 端点上 |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。Trains 面板使用的 observe HTTP API 是浏览器运行时发起的同源只读调用，dashboard 的 Go 模块仍不依赖 observe，Trains 面板不改变架构的模块依赖图（REQ-dashboard-052）。

## UML 图

网页和数据分开，网页只在打开时加载一次，之后每次刷新只取数据。dashboard 的七个数据区块在同一个只读事务里读取，Trains 面板由浏览器另外调用 observe 的只读接口。

```mermaid
sequenceDiagram
    participant B as 浏览器
    participant W as webui
    participant D as dashboard
    participant M as ledger 等模块
    participant O as observe
    B->>W: GET /，带 project
    W-->>B: 网页文件（含 favicon 和 trains.js）
    loop 每 5 秒（可暂停，也可点 Refresh now 发一次 GET）
        B->>D: GET /api/v1/dashboard
        D->>M: 一个只读事务，读取各区块和结构化字段
        M-->>D: 同一时刻的内容
        D-->>B: JSON
        B->>B: 分区签名相同的跳过，变化区块按稳定键局部更新，保留区块、筛选、分组、行、列、卡片、明细和健康会话的展开状态，更新顶部总览条，保持焦点和滚动
        opt dashboard 数据成功
            B->>O: GET /api/v1/observe/trains 和 /api/v1/observe/report，带 project
            O-->>B: FleetView 和 ReportView（按项目保留上次内容）
            opt target 已展开
                B->>O: GET /api/v1/observe/trains/<target>，带 project
                O-->>B: TrainView
            end
        end
    end
    Note over B: 读取失败时保留上一次的内容和状态，写明是什么时候的；页头吸顶始终可见
```

## 核心算法与流程

### 走查

项目 example/app 有任务 9，它的 6 个单元里 11 和 13 已落地，其余没有结束。没有任务的单元 21 进行中，登记了等本机负载；architect 在 2 小时之前登记两条 Agent 决策，architect-a 登记两条用户决策，其中一条在 20 分钟之前更正过，engineer-1 最近一次登记是 5 分钟之前。只看 example/app 时，一次读取得到：

| 账上和别处的情况 | 出现在哪里 | 显示 |
|---|---|---|
| 只看 example/app 时 | 顶部总览条，位于八个区块之前 | 依次显示 `Needs you 1`、`Active anomalies 1`、`Open tasks 1`、`Open units 5`、`In progress 2`、`Returned 0`、`Waiting 2`、`Blocked 2`、`Unusually long 0`、`Decisions changed 1`、`Sessions flagged 1`；点击某一项只展开、滚动并聚焦对应区块（REQ-dashboard-047） |
| 单元 19 已派发，有一个没有结果的待定事项“Deploy to the test environment?” | Needs you，标题 Needs you (1)，默认收起 | 展开后：Decision needed、Deploy to the test environment?、Context、Options、Recommendation、Unit 19、3 hours |
| issue #57 没有登记，1 小时之前发现，接收者是 architect；最近 7 天没有其他历史 | Agent anomalies，紧跟 Needs you 之后，标题 Agent anomalies (active 1 · main issue not recorded)，默认收起 | 展开后：区块说明、Convergence 的 7 天和 30 天汇总（7 天 Raised 1，其余 0）、No repeated dismissal signal.；默认收起的组 example/app、Anomaly: issue not recorded、1 active、Handled by architect、oldest aging；组内卡片：Item: example/app#57 (Add CSV export)、Handled by: architect、Last recorded、Discovered: 1 hour ago、Age grade: aging、Next step、Close when、Recurrence: First occurrence、Related dismiss reason: None、Improvement tracker: No repeated dismissal signal.，状态 Active, handled by session |
| 任务 9 没有结束，任务上有一条开着的等待记录，单元 18 和 19 被挡住 | Tasks，第一行，标题 Tasks (1)，默认收起 | 展开后：标题、issue 链接 `#9`、owner、按看板列着色成 6 段的进度条和可见文字明细、“2 / 6 landed”、`2 blocked`、`Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued`、“View units”内部链接、等待记录；再展开这一行列出全部 6 个单元，包括已落地的 11 和 13，展开的单元行保留原有 blocked 文字和等待记录 |
| 单元 18 等单元 17 落地，单元 19 等一个待定事项 | Units 的 Top blockers，位于看板之前 | 标题 `Top blockers (2)`，列表依次为 `#17` Statistics trend chart、`1 unit` 和 Waiting for a decision: Deploy to the test environment?、`1 unit`；按数量从多到少、数量相同按 `sortKey` 升序排列 |
| 单元 12 在 40 分钟之前上车，`boarded` 之后的平时用时是 45 分钟 | Units 的 Ready to land 列，有卡片时默认收起 | 展开列后卡片摘要：`#12`、Embed web files、Boarded、engineer-1、40 minutes、usual 45 minutes、Details（只选 example/app，不重复项目徽章）；展开详情后：任务标记链接到任务 9，“View task”内部链接定位到 Tasks 的任务 9 行 |
| 单元 17 进行中，开工之后的用时只有 3 次记录 | Units 的 In progress 列，默认展开 | 摘要：`#17`、In progress、engineer-2、1 hour 20 minutes、no usual duration、Details |
| 单元 18 已派发，等单元 17 落地才能开工 | Units 的 Queued 列，默认展开；Tasks 任务 9 的展开内容 | 看板卡片摘要：`#18`、Dispatched、engineer-2、1 blocked、Details（只选 example/app，不重复项目徽章）；展开详情后：blocked、`#17` Statistics trend chart（链接到单元 17 的 issue，完整 issue 保留在 accessible name 中）；Tasks 展开行：Dispatched, engineer-2, waiting for Unit 17 to land |
| 单元 19 的待定事项 | Units 的 Queued 列，默认展开；Tasks 任务 9 的展开内容 | 看板卡片摘要：`#19`、Dispatched、engineer-1、1 blocked、Details；展开详情后：Waiting for a decision: Deploy to the test environment?；Tasks 展开行同左 |
| 没有任务的单元 21 进行中 2 小时，engineer-1 登记了等本机负载，原因是两个单元的端到端测试占满了核数 | Units 的 In progress 列，默认展开；Tasks 最后一行“Units without a task” | 看板卡片摘要：`#21`、In progress、engineer-1、2 hours、usual 1 hour、1 waiting、Details；展开详情后：Waiting for machine load: two end-to-end test runs use all cores, 25 minutes；Tasks 展开行同左 |
| example/app 的 target main 运行中，2 个 open、1 个 failed，最近落地 101；example/web 的 target main 空闲，report 有一个失败 target | Trains，位于 Units 之后、Sessions 之前；全部项目视图分成 projects 里的两组 | example/app 组：main、Running、`2 open, 1 failed`、Source、Head、Observed 本地时间；展开 main 后显示 TrainView 的 segments、blocker、failure、breakage、paused 和 resources；Recent landings 按 `landed_at` 从新到旧最多 5 条，失败 target 写 `<target>: recent landings unavailable`。缺省配置下 observe 启用，面板直接显示这些数据；显式 `observe.enabled: false` 时只显示 `Trains data unavailable.`，不显示内部错误 |
| engineer-1 作为 assignee 负责 3 个未结束单元，登记了一条等待，5 分钟之前最近一次登记 | Sessions 的默认可见网格（需要关注的会话，因为登记了等待） | 紧凑卡片：名字、owner 和 assignee 的数量、各状态的数量、这条等待、Last recorded 按浏览器本地时间格式显示；engineer-1 两分钟之前查询过通知，有有效的 peers 地址，服务已登记到 Broker，卡片写 `Last queried:` 本地时间和 `Wake: peers`；没有关注点的健康会话收在默认收起的“Healthy sessions (N)”中，展开后字段和顺序相同 |
| architect 在 2 小时之前登记两条 Agent 决策，其中一条是“What should the statistics trend chart be drawn with?”，选择是“Inline SVG”；architect-a 登记两条用户决策，其中一条在 20 分钟之前更正过 | Decisions，标题 Decisions (4 · 2 user)，默认收起 | 展开区块后：分类筛选按钮 All、User、Agent、Anomaly dismissals；`User decisions (2)` 在前，`Agent decisions (2)` 在后，异常说明折叠默认收起；每行显示问题、选择、来源、Decided by、Recorded by、登记时间和分类标签，更正过的另写“Corrected”和最近一次更正的时间；再展开该行只显示 Options、Reason、How to undo 和 Item |
| 近 30 天有用时、退回、CI、token、完成数量和自报内容的记录 | Statistics | 每个项目一个面板：项目标题和 `Window: <first> to <last> (last 30 local calendar days)`，默认收起的 `How these numbers are counted`；`Key numbers` 的 `Returns`、`CI duration`、`Token usage`、`Units finished` 四张卡片；`Cycle time` 的阶段用时比较条、阶段走势小多图和 CI 折线，`Flow and quality` 的完成数量四张柱图、退回柱图和 `Reported content` 四个数值卡片，`Token usage` 的 token 总量折线和四类排名条；每张图的标题、单位、当前或最新值、日期范围和默认收起的 `Data table` |

### 各区块的内容

区块从上到下的次序是 Needs you、Agent anomalies、Tasks、Units、Trains、Sessions、Decisions、Statistics（REQ-dashboard-005）。每个区块有一个 `h2` 和正文；Needs you、Agent anomalies、Tasks 和 Decisions 默认收起，标题显示过滤后的条数或语义计数，Tasks 的计数包括存在的“Units without a task”行，展开后显示原有内容和空状态（REQ-dashboard-040、REQ-dashboard-042）。没有内容的区块显示空状态，Needs you 没有待定事项时只显示“Nothing is waiting for you.”，Agent anomalies 没有当前异常时显示说明“These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.”和一行“No anomalies.”（只有历史汇总时在空行前显示汇总），Tasks 显示“No open task.”，Decisions 显示“None”，Trains 没有 target 或没有落地时分别显示“No trains configured.”和“No recent landings.”，这样能看出是真的没有，不是没有读到（REQ-dashboard-006、REQ-dashboard-012、REQ-dashboard-015、REQ-dashboard-048、REQ-dashboard-049）。

| 区块 | 取哪些 | 排序 |
|---|---|---|
| Needs you | `ledger.Pendings` 里没有结果的待定事项 | 等得最久的在前（REQ-dashboard-006） |
| Agent anomalies | `reconcile.Current` 的当前异常按项目、种类和接收者分组；`anomaly_summary` 的 7/30 天收敛汇总和规则改进信号 | 组按组内最早发现时间升序，时间相同按项目、种类、接收者键升序；组内卡片按发现时间升序、再按异常 ID 升序（REQ-dashboard-012、REQ-dashboard-042） |
| Tasks | 没有结束的任务；没有上级的未结束单元作为最后一行“Units without a task” | 任务按项目和编号；每行可展开；没有这种单元时最后一行不显示（REQ-dashboard-008、REQ-dashboard-009） |
| Units | 看板：未结束的单元按状态分列，`finished[]` 里 7 天以内结束的单元和任务进 Done, last 7 days 列，未知状态进 Other 列 | 列和列内次序见下文；Done 按结束时间从近到远，再按项目和编号（REQ-dashboard-014、REQ-dashboard-024、REQ-dashboard-026） |
| Trains | observe 只读接口返回的 FleetView、ReportView 和按需加载的 TrainView；观察面缺省启用（`observe.enabled` 缺省 `true`，train 也缺省启用）时默认可用，显式 `observe.enabled: false` 时显示安全不可用状态 | 全部项目视图按 `data.projects` 的顺序分组，单项目视图只有选中的项目；组内 target 按接口顺序，recent landings 按 `landed_at` 从新到旧取前 5 条；详见下文“Trains 面板”（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-052） |
| Sessions | 负责没有结束的任务或单元的会话，在所看的项目里登记了不属于任何条目、还开着的等待记录的会话，以及 7 天以内在所看的项目里登记过名字的会话；看全部项目时，加上 7 天以内登记过名字或者登记过账的 | 按名字 |
| Decisions | 7 天以内的 `ledger.Decisions`，包括说明异常原因得到的；分类由 `category` 给出（REQ-dashboard-015、REQ-dashboard-042） | 分类顺序为用户决策、Agent 决策、异常说明决策；分类内最近的在前（REQ-dashboard-015） |
| Statistics | 本机最近 30 个日历日的用时、退回、CI、token、完成数量和自报内容的质量 | 按项目；项目内是口径说明、关键数字和三组图表，阶段按 `Unit`、`Work item`、`Task` 再按组内次序排列（REQ-dashboard-013、REQ-dashboard-041） |

#### 顶部总览条

顶部总览条是 `<nav id="overview" class="overview" aria-label="Supervisor overview" hidden>`，位于 `main` 内、`#needs` 之前，不属于 `main > section`；内部 `.overview-items` 每次成功渲染按固定次序生成 11 个 `<a class="overview-item" href="#<section>" data-overview-target="<section>" data-overview-key="<key>" data-focus-key="overview:<key>" aria-label="<label>: <count>">`，每项含 `.overview-label` 和 `.overview-count`（REQ-dashboard-047）。

| 顺序 | key / 标签 | 计数来源与口径 | 目标区块 |
|---|---|---|---|
| 1 | `needs` / `Needs you` | 过滤后的 `waiting[]` 条数；`waiting` 不是数组时省略 | `#needs` |
| 2 | `anomalies` / `Active anomalies` | 过滤后的 `anomalies[]` 条数；`anomalies` 不是数组时省略 | `#anomalies` |
| 3 | `open-tasks` / `Open tasks` | 过滤后的 `active.tasks[]` 条数；`active.tasks` 不是数组时省略 | `#tasks` |
| 4 | `open-units` / `Open units` | 过滤后的未结束单元数，即 `active.tasks[].units[]` 加根级 `active.units[]`；`active.tasks` 或 `active.units` 缺失、畸形时省略 | `#units` |
| 5 | `in-progress` / `In progress` | 上述未结束单元中 `boardColumn(status).key === "in-progress"` 的数量（含 `Returned`）；依赖第 4 项来源 | `#units` |
| 6 | `returned` / `Returned` | 上述未结束单元中 `status === "Returned"` 的数量；依赖第 4 项来源 | `#units` |
| 7 | `waiting` / `Waiting` | 上述未结束单元中 `validItems(waits).length > 0` 的单元数，不是等待记录总条数；依赖第 4 项来源 | `#units` |
| 8 | `blocked` / `Blocked` | 上述未结束单元中 `validItems(blocked).length > 0` 的单元数；依赖第 4 项来源 | `#units` |
| 9 | `unusually-long` / `Unusually long` | 上述未结束、未 blocked 的单元中，`usual_seconds` 为正且从 `now` 到 `status_at` 的已用秒数 `>= 5 * usual_seconds` 的单元数；过滤后没有任何单元带正 `usual_seconds` 时省略整项；依赖第 4 项来源 | `#units` |
| 10 | `decisions-changed` / `Decisions changed` | 过滤后的 `decisions[]` 中 `corrected_at` 非空的条数；`decisions` 不是数组时省略 | `#decisions` |
| 11 | `sessions-flagged` / `Sessions flagged` | 满足下文 `sessionNeedsAttention` 的会话数；`sessions` 不是数组时省略 | `#sessions` |

所有计数先按与页面相同的项目过滤。来源缺失或类型不合法时省略该项而不抛错；来源可用但计数为 0 时显示 0。首次成功渲染前保持 `hidden`，成功渲染后若所有项都被省略也保持隐藏；未知项目时隐藏总览。点击项时阻止默认跳转，若目标区块默认收起先设置正文 `hidden = false` 和按钮 `aria-expanded = "true"`，再 `scrollIntoView({ block: "start" })` 并聚焦目标 `<section>`（必要时设置 `tabindex="-1"`、`data-focus-key="section:<id>"`），不折叠其他区块，不修改过滤条件、地址、查询参数、hash 或存储，不发请求；刷新成功后重算并保持焦点，显示失败回滚连同 `#overview` 的 `hidden`、子节点和焦点一并恢复。总览项触控高度至少 44px，使用 `:focus-visible` 轮廓，浅色和深色都可见。

#### Needs you

Needs you 默认收起，标题显示没有结果的待定事项条数；展开后只列出 `ledger.Pendings` 里没有结果的待定事项，不列出异常（REQ-dashboard-006、REQ-dashboard-040）。待定事项写问题、“Context”、“Options”、“Recommendation”、“Raised by”、“Item”和“Waiting”；`decision` 与 `blocker` 分别写作“Decision needed”和“Resolution needed”，其他写“Pending item”。没有待定事项时标题显示 `(0)`，展开后只显示一行“Nothing is waiting for you.”，即使存在异常也一样。被待定事项挡住的单元仍在 Units 和 Tasks 里按 REQ-dashboard-011 显示，不放进 Needs you。

#### Agent anomalies

Agent anomalies 是独立的区块，元素是 `<section id="anomalies" aria-labelledby="anomalies-heading">`，`h2` 是“Agent anomalies”，位于 `#needs` 之后、`#tasks` 之前，默认收起（REQ-dashboard-005、REQ-dashboard-012、REQ-dashboard-040）。收起标题的 `[data-section-count]` 在收起和展开时都显示语义计数：有合法 `anomaly_summary` 时，按顺序拼接 `active A`；若 7 天窗口 `cleared + dismissed > 0`，追加 ` · 7d cleared C, dismissed D`；若 7 天窗口 `raised > 0` 且 `by_kind` 非空，追加 ` · main <可读种类>`（取 `raised` 最大的种类，平手按种类名升序，种类名用现有 `ANOMALY_KIND_NAMES`，未知种类回退原文）；`active` 为 0 且 7 天四项均为 0 时显示 `(0)`；缺少或畸形 `anomaly_summary` 时回退为 `(N)`（REQ-dashboard-042）。展开后最上面是说明“These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.”，说明这些异常由会话处理，不是用户的任务，未分配异常等待会话接手；它作为普通文本节点，不算空状态。

有 `anomaly_summary` 且当前异常或历史不为全零时，说明之后显示 `.anomaly-summary`：标题 `Convergence`，内含 `Last 7 days` 和 `Last 30 days` 两个 `.anomaly-window`（`data-window="7d"`、`data-window="30d"`），每个窗口显示 `Raised R`、`Cleared C`、`Dismissed D`、`Recurring K` 四个 `.window-*` 数值；按种类列出 `.kind-row`（可读种类名加四类数值），没有时写 `None`；列出 `Top dismiss reasons` 和每条 `.top-reason`（`<reason> (N)`），没有时写 `None`。窗口下方列出 `Rule improvement signals`，每条显示 `Reason "<reason>": N dismissals (<种类列表>)`，没有重复说明原因时写 `No repeated dismissal signal.`。该区块只读取汇总字段，不解析决策或异常文字。

`shelved_changes[]` 非空时，说明之后、`.anomaly-summary` 之前显示 `div.shelved-changes`，标题 `Shelved notification changes without a project (N)`，每项 `li.shelved-change[data-key="shelved:<source>:<sequence>"]` 依次写来源、`Sequence: <sequence>`、`Failures: <failures>`、`Last error: <last_error>`、`First failed: <本地时间>` 和 `Last failed: <本地时间>`（REQ-dashboard-055）。这些变化不属于任何项目，全部项目视图和单项目视图都显示；它们不计入区块标题的语义计数和顶部总览条；notify 重试成功或丢弃之后它们从数组里消失，节点随之移除。`shelved_changes[]` 为空时不生成该节点。

当前活动异常按 `project + kind + 排序后的接收者列表` 分组，每组是 `<details class="anomaly-group" data-key="anomaly-group:<project>:<kind>:<接收者用逗号连接或 unassigned>" data-project="..." data-kind="..." data-recipients="...">`，默认收起。组摘要 `.anomaly-group-summary` 显示项目标签 `.project`、`.kind-tag.anomaly-tag`（`Anomaly: <可读种类>`）、`.anomaly-group-count`（`N active`）、`.anomaly-group-recipients`（`Handled by <接收者>` 或 `Unassigned`）和 `.anomaly-group-age`（`oldest <年龄分级>`），带 `data-focus-key`；打开状态在刷新和错误回滚后保持。组按组内最早发现时间升序，时间相同按项目、种类、接收者键升序；组内卡片按发现时间升序、再按异常 ID 升序，不从文字里解析分组。

组内卡片先去重：去重键为项目、种类、排序后的接收者、条目 ID（没有条目时用 `none`）和完整 `text`；完全相同键的多条活动异常合成一张卡片，`data-id` 取最小异常 ID，`data-anomaly-ids` 写升序的全部 ID，`since` 取组内最早，重现次数取各成员汇总重现次数的最大值，其他说明原因字段取成员值。不同文本或不同条目的异常不合并。

每张卡片保留 `article.item.anomaly`、`data-id`、`data-project`、项目标签、`Anomaly: <可读种类>`、`.agent-status`（仍为“Active, handled by session”或“Active, no session assigned yet”）和说明文字；没有接收者时另加 `.unassigned-marker`，文字 `Unassigned`。`dl.fields` 依次为：

1. `Item`、`Handled by`、`Discovered`：沿用原有字段、链接、回退和相对时间；没有接收者时 `Handled by` 为 `None`。
2. `Last recorded`：按接收者会话名在 `data.sessions[]` 中查 `last_recorded`，逐个写 `<会话名>: <formatLocalTime(last_recorded, "Never")>`，多个用 `; ` 连接；会话不在列表时写 `<会话名>: Activity unknown`；没有接收者写 `None`。
3. `Age grade`：`dd.age-grade[data-age]`，按 `now - since` 分级：小于 1 小时为 `fresh`，1 小时及以上且小于 24 小时为 `aging`，24 小时及以上为 `stalled`；`since` 无效时为 `unknown`，文字写对应的小写英文。
4. `Next step` 和 `Close when`：按下表种类映射；没有接收者时 `Next step` 统一写 `Assign an owner or assignee session to handle it.`。
5. `Recurrence`：读取 `anomaly_summary.active_details` 中该卡片成员的最大 `recurrence`；0 写 `First occurrence`，大于 0 写 `Recurred N time(s)`。
6. `Related dismiss reason`：取 `related_dismiss_reason` 和 `related_dismiss_count`；有值时写 `<reason> (N dismissal(s))`，否则 `None`。
7. `Improvement tracker`：有 `improvement_reason` 时写 `Rule improvement candidate: reason "<reason>" dismissed N time(s)`，否则 `No repeated dismissal signal.`。

| 种类 `kind` | `Next step` | `Close when` |
|---|---|---|
| `issue-unrecorded` | Record the issue as a task, or have the architect confirm it is not work. | The issue is recorded or has a recorded item. |
| `issue-closed-early` | Reopen the issue or complete the recorded item. | The issue matches the item state. |
| `issue-left-open` | Close the issue or record the next allowed step. | The issue is closed or the item continues. |
| `issue-state-mismatch` | Update the issue status labels to match the ledger. | Issue labels match the recorded status. |
| `issue-reopened` | Record the reopened work or close the issue. | The reopened issue is recorded or closed. |
| `ref-unrecorded` | Record the branch, worktree or pull request, or delete it. | The ref is recorded by a started or boarded event. |
| `ref-left-behind` | Delete the unused branch, worktree or pull request. | The leftover ref no longer exists. |
| `commits-after-submit` | Stop adding commits and resubmit, or restore the submitted commit. | The branch tip matches the submitted or approved commit. |
| `branch-missing` | Restore the work branch or correct the recorded branch. | The recorded branch exists again. |
| `landed-commit-missing` | Restore the landed commit on the target branch or correct the record. | The landed commit is on the target branch. |
| `target-commit-unrecorded` | Attribute the target commit to a registered segment or record its landing. | The commit belongs to a recorded segment or landing. |
| `dependency-never-met` | Drop or fix the dependency. | The dependency can be met or is removed. |
| `overdue` | Complete the expected event or report the blocker. | The expected event is recorded or the item ends. |
| `previous-mismatch` | Correct the event order or record the missing previous event. | The event follows an allowed previous event. |
| `commit-mismatch` | Align the recorded commit with the previous event. | The commit matches under the same-commit rule. |
| `approval-content-changed` | Review the segment against the anchor event; cancel and rework it if substantive content changed. | The boarded segment matches the anchor event's change identity under the configured same-change rule. |
| `condition-unmet` | Meet the condition or withdraw the event. | The condition holds at the recorded event. |
| `content-incorrect` | Correct or complete the reported content. | The reported content matches the ledger. |
| `over-limit` | Split the unit or explain why the split is not needed. | The unit fits the size limit or its explanation is recorded. |
| `wait-conflict-ended` | Resolve or end the conflict wait. | The wait ends or the waited item is no longer conflicting. |
| `wait-load-idle` | Start a unit or end the load wait. | A unit is in progress or the wait ends. |
| `wait-overdue` | Answer or end the wait, or explain the delay. | The wait ends. |
| `external-unreadable` | Restore external access or check credentials. | The external source becomes readable. |
| `rules-invalid` | Fix the project rules file. | The rules file parses and validates. |
| `notification-shelved` | Check the service log for the shelved notification changes; the service retries them every hour and drops a change that still fails after 7 days. | No shelved notification change remains for the project. |
| `origin-conflict` | Record the correct introduced-by units or explain the conflict. | The recorded origin matches the code trace. |
| `origin-unrecorded` | Record which units introduced the bug. | The bug-fix unit has a recorded introduced-by. |
| `origin-unknown` | Determine the introduced-by before submitting. | The introduced-by is recorded or resolved. |

未知种类两列分别写 `Have the responsible session inspect the anomaly.` 和 `The anomaly clears or is dismissed with a reason.`。

`anomalies[]` 由 `reconcile.Current` 提供，只包含当前的异常，主页面显示的当前卡片都是活动异常；已说明或已清除的异常明细不出现在主页面，其历史和汇总来自 `anomaly_summary`，完整经过在回放页面里。全部项目视图和 `/?project=` 都按现有项目过滤，当前异常、汇总和分组的结果一致。服务读不到外部系统时产生的 `external-unreadable` 也列在 Agent anomalies 里并保持可见（REQ-operations-019）；`rules-invalid` 和通知处理器[搁置](../../glossary.md)变化时产生的 `notification-shelved`（[reconcile](design-reconcile.md)）同样在这里显示。不能由会话说明原因的异常也显示接收者会话和活动状态，由会话向用户说明或提出待定事项，用户不把这些卡片当作待办。没有活动异常时仍显示说明和一行“No anomalies.”；若 `anomaly_summary` 非全零（只有历史），在“No anomalies.”前显示汇总；汇总和活动异常都为空时不显示 `.anomaly-summary`，保持原有简单空状态（REQ-dashboard-040）。所有外部字符串只用 `textContent` 或文本节点插入，不新增请求、表单、写操作、外链或依赖（REQ-dashboard-042）。

#### Tasks 和进度条

Tasks 默认收起，标题显示条数，口径是过滤后的任务行数加上存在“Units without a task”行时的 1 行；展开后每个没有结束的任务一行，写明 issue 链接、标题、owner、进度条、进度条旁的可见文字明细、已落地与总数的文字（例如 `2 / 6 landed`）和任务上开着的等待记录；任务行和“Units without a task”行按渲染这一行的单元列表统计 `blocked` 非空的单元数，大于 0 时摘要增加 `.badge.blocked-count`，文字 `N blocked`，为 0 时不显示；展开后的 `unitList`、`blocked[].text`、等待记录和任务原有字段不变（REQ-dashboard-008、REQ-dashboard-011、REQ-dashboard-040、REQ-dashboard-043）。任务没有状态和用时。进度条按 `all_units` 里的每个单元画一段，颜色用这个单元在 Units 看板上所在的列：Done 绿色、Ready to land 青色、In review 紫色、In progress 蓝色、Queued 灰色、Other 灰暗色。每个 `.progress-bar` 旁显示 `.progress-breakdown`，内容与 `aria-label` 的分解一致（例如 `2 Done, 1 Ready to land, 1 In progress, 2 Queued`；没有单元时为 `No units`），保留 `role="img"`、`aria-label`、`title`、每段 `title` 和 `2 / 6 landed`，窄屏自然换行不溢出，进度不只靠颜色表达（REQ-dashboard-046）。已落地数和总数取自 `landed_units` 和 `total_units`，不从 `summary` 文字里取。

任务行和“Units without a task”行的摘要还在 `.task-landed` 之后显示 `.task-status-breakdown`（文字 `Unit status: ...`，按 `Done`、`Ready to land`、`In review`、`In progress`、`Queued`、`Other` 的次序只列非零列；任务行用 `all_units`，根级行用 `active.units`；没有单元时省略）和 `.task-units-link`（文字“View units”，任务行带 `data-task-key="task:<project>:<id>"`，根级行带 `data-units-root="true"`，`aria-label` 写明查看该任务的单元或不带任务的单元）（REQ-dashboard-047）。点击“View units”阻止默认跳转，展开 `#units` 折叠和命中卡片所在的收起列（同步列按钮 `aria-expanded`、列体 `hidden` 和列 `data-expanded`），找到匹配 `data-task-key` 的 `.unit-card`（根级行找 `[data-root-unit="true"]`），打开命中的卡片的所有祖先 `<details>`，移除旧的 `.anchor-target` 后给全部命中卡片加 `.anchor-target`，滚动到第一张卡片并把焦点放到它的 `.unit-toggle`；没有命中时聚焦 `#units`。点击不触发任务行开合，不隐藏其他任务或单元，不改地址、不发请求。任务行的 blocked 数量另行定义；若加入，放在 `.task-status-breakdown` 之后作为 `.badge.blocked-count`。

任务行可以展开，展开后按 `all_units` 列出任务的全部单元，包括已落地、已完成和撤回的；未结束的单元写状态、会话、用时或被什么挡住，以及开着的等待记录，已结束的单元照样写状态和会话等字段，`blocked` 和 `waits` 为空。

没有上级的未结束单元作为 Tasks 的最后一行“Units without a task”，写明进度条、可见文字明细、状态明细、`N open` 和“View units”内部链接，按 `active.units` 分组列出，没有这样的单元时不显示（REQ-dashboard-009、REQ-dashboard-046、REQ-dashboard-047）。没有任务，也没有这一行时标题显示 `(0)`，展开后只显示“No open task.”（REQ-dashboard-040）。任务行和这一行都用稳定的键保存展开状态，刷新之后保持展开或收起（REQ-dashboard-028）；Tasks 展开后的单元行保持现有单行摘要，不另加折叠。单项目视图下，任务行和展开单元行在项目匹配时省略 `.project` 标签，同项目 issue 链接的可见文案写 `#N`，全部项目视图保留项目标签和完整的 `owner/repo#N`（REQ-dashboard-043）。

#### Units 看板

Units 是五列看板，从左到右是 Queued、In progress、In review、Ready to land 和 Done, last 7 days；状态不在下表中的单元放进单独的 Other 列，只在有这种单元时显示，颜色灰暗，不得算进 Queued（REQ-dashboard-024、REQ-dashboard-026）。状态映射对未结束和已结束的条目都适用。

| 列 | 状态 | 列内次序 |
|---|---|---|
| Queued | `Created`、`Dispatched`、`Reopened` | `Dispatched`、`Reopened`、`Created` |
| In progress | `In progress`、`Returned` | `Returned`、`In progress` |
| In review | `Submitted` | — |
| Ready to land | `Approved`、`Boarded`、`Unboarded` | `Boarded`、`Unboarded`、`Approved` |
| Done, last 7 days | `Landed`、`Completed`、`Withdrawn` | 结束时间从近到远，再按项目和编号 |
| Other | 不在上表里的状态 | 按条目编号，再按项目 |

未结束的列里，同一状态再按条目编号从小到大排列（REQ-dashboard-024）。列次序和列内次序不因优先级或 blocked 改变。看板按优先级呈现列，有卡片时各列的默认状态和宽度如下（REQ-dashboard-043）：

| 列 | 有卡片时默认状态 | 切换按钮 | 桌面宽度 | 零卡片时 |
|---|---|---|---|---|
| Queued (`queued`) | 展开，直接显示前 5 张卡和 `details[data-key="units-collapse:queued"]` | 无 | 优先级，较宽 | `.is-empty` 紧凑列，只有列名、0 和 `None` |
| In progress (`in-progress`) | 展开，直接显示前 5 张卡和 `details[data-key="units-collapse:in-progress"]` | 无 | 优先级，较宽 | `.is-empty` 紧凑列，只有列名、0 和 `None` |
| In review (`in-review`) | 收起，卡片放在隐藏的列正文里 | 有 `.column-toggle` | 收起时紧凑，展开后正常宽度 | `.is-empty` 紧凑列，没有切换按钮 |
| Ready to land (`ready-to-land`) | 收起，卡片放在隐藏的列正文里 | 有 `.column-toggle` | 收起时紧凑，展开后正常宽度 | `.is-empty` 紧凑列，没有切换按钮 |
| Done, last 7 days (`done`) | 收起，卡片放在隐藏的列正文里 | 有 `.column-toggle` | 收起时紧凑，展开后正常宽度 | `.is-empty` 紧凑列，没有切换按钮 |
| Other（`other`，只在有未知状态时出现） | 收起，卡片放在隐藏的列正文里 | 有 `.column-toggle` | 收起时紧凑，展开后正常宽度 | 不显示该列（REQ-dashboard-026） |

列标题始终写明列名 `.column-label` 和数量 `.column-count`，颜色和进度条的分段一致：Queued 灰色、In progress 蓝色、In review 紫色、Ready to land 青色、Done 绿色、Other 灰暗色；有卡片的列里至少一个单元 `blocked` 非空时，标题在数量后增加 `.column-blocked-count`，文字为 `N blocked`，N 是该列有 `blocked` 的单元数，折叠时计数和 blocked 数仍然可见。列节点是 `div.column.unit-column.column-<key>`，带 `data-column="<key>"`；有卡片的优先级列带 `.is-priority` 和 `data-priority="true"`，标题是普通 `h3.column-header`；有卡片且默认收起的列带 `.is-collapsible`、`data-collapsible="true"`、`data-expanded="false"`，标题里的 `button.column-toggle` 带 `type="button"`、`aria-expanded="false"`、`aria-controls="units-column-<key>-body"` 和 `data-focus-key="units-column:<key>"`，正文是 `div.column-body`，带 `id="units-column-<key>-body"`、`data-column-body`、`data-column-key="units-column:<key>"` 和 `hidden`。展开后按钮写 `aria-expanded="true"`，正文去掉 `hidden`，列写 `data-expanded="true"`。列标题按钮和 `.unit-toggle`、`.section-toggle` 一样支持原生 Tab、Enter、Space，不另写 keydown 处理器；点击放在现有 `document` 点击委托里，先于 `.unit-toggle` 和卡片处理，只改 DOM 属性，不发送请求、不写本地存储、不切换其他列或卡片。省略零计数列的切换按钮；空列仍写 `p.empty[data-empty]` 文字 `None` 并带 `.is-empty` 紧凑样式，原有的 `None` 空状态不因 Top blockers 改变（REQ-dashboard-024、REQ-dashboard-026、REQ-dashboard-027）。

每列最多显示 5 张卡片，其余放在可展开的控件里，控件摘要写明剩余数量和按状态的数量（REQ-dashboard-027）。列的折叠控件位于列正文中，默认收起的列先展开列才能看到；列的折叠控件用稳定的键保存状态，刷新之后保持展开或收起（REQ-dashboard-028）。

Top blockers 渲染在 `#units [data-section-body]` 内、看板之前，是 `div.top-blockers[data-top-blockers]`，带 `role="region"`，由 `h3#units-blockers-heading` 命名，标题写 `Top blockers (B)`，B 是不同 blocker 的条数。它从当前项目范围内看板使用的记录（`active.tasks[].units`、`active.units` 和没有 `blocked` 的 `finished`）的单元级 `blocked[]` 聚合，不改数据字段。`blocked[].item` 是结构化对象时按目标条目聚合：有 issue 时键是规范化后大小写不敏感的 issue 文本，显示用 `issueLinkNode` 生成链接（`issueHref` 返回空时是 `.issue-ref` 文字），有标题时写 `.top-blocker-title`；issue 为空时键带来源项目、条目 kind 和编号，显示 `issueLabel(item, "Item")` 和标题；`item` 存在时忽略 `blocked[].text`，不从文字里解析 issue 编号。`blocked[].item` 为空时按精确的 `blocked[].text` 聚合，键带来源项目，显示 `.top-blocker-text`，文字为空时显示 `Blocked`，不生成链接；待定事项的 `pending` 和依赖的 `dependency` 都计入。每项 `li.top-blocker[data-blocker-key]` 的 `.top-blocker-count` 写 `1 unit` 或 `N units`，N 是当前范围内被它挡住的不同单元数，同一单元重复的同一 blocker 只计一次。排序按数量从多到少，数量相同按 `sortKey` 升序：结构化 issue 用 issue 文本的小写，结构化无 issue 用 `kind:id`，文字阻塞用文字的小写；同键按来源项目稳定区分。前 5 项放在 `ul.top-blockers-list`，超过 5 项时其余放在 `details.more.blocker-collapse[data-key="units-blockers-more"]`，摘要写 `X more blockers`，摘要带 `data-focus-key="units-blockers-more"`，沿用刷新保持；没有 blocker 时标题仍为 `Top blockers (0)`，正文是 `p.top-blockers-empty` 文字 `No blocked units.`，不使用 `data-empty`。外部链接沿用 `target="_blank" rel="noopener"`，所有动态文字都用文本节点插入；Top blockers 只读，不发送请求，切换项目后按当前范围重算（REQ-dashboard-011、REQ-dashboard-043）。

桌面看板 `.units-board` 是不换行的单行 flex 布局，保留内部 `overflow-x: auto`；优先级列较宽，收起列和空列较窄，展开后的折叠列恢复正常宽度；窄屏保留现有横向滚动，不新增移动端断点、列标签页、scroll-snap 或触摸目标专项。`.column-toggle`、`.unit-toggle` 和 `.section-toggle` 的点击或触控目标高度至少 44px，整行宽度可点，使用可见的 `:focus-visible` 轮廓；新计数、标签和 blocked 徽标使用现有颜色令牌，浅色和深色下至少达到 AA 对比度。`.issue-id` 只用于匹配 `owner/repo#N` 的 issue 标识并设置 `white-space: nowrap`，匹配不上的长文字照常换行（REQ-dashboard-025、REQ-dashboard-040、REQ-dashboard-043）。

每张单元卡片默认显示摘要：issue 链接和标题、状态、负责的会话（已结束的卡片有会话时显示）、按原规则显示的 `.timing`（未结束且没有 blocked 时写停在这个状态多久了和平时要多久，已结束时写结束多久，有 blocked 时按原规则不显示）、非零时的 `.summary-blocked`（`N blocked`）和 `.summary-waits`（`M waiting`）以及 `Details` 按钮；两个数量与详情里的数组长度一致，不能把非空数组当成 0 或隐藏（REQ-dashboard-025、REQ-dashboard-040）。未结束、未 blocked 且 `usual_seconds` 为正的单元，若从 `now` 到 `status_at` 的已用时间 `>= 5 * usual_seconds`，在状态标签之后显示 `.badge.stuck-cue[data-stuck="true"]`，文字“Unusually long (5× usual)”，不依赖颜色表达含义，也不改变原 `.timing` 文案或“no usual duration”规则；已结束、被 blocked 和没有正 `usual_seconds` 的单元不显示（REQ-dashboard-047）。卡片带 `data-task-key`（属于任务时）或 `data-root-unit="true"`（根级单元），与 Tasks 行的键一致，`data-unit-key` 仍按原规则保留。详情容器默认收起，展开后显示任务标记（链接到任务的 issue，不属于任务时不显示）、任务仍在活动 Tasks 中时位于 `.task-badge` 之后的内部链接 `.task-view-link`（文字“View task”）、blocked 明细和开着的等待记录；点击“View task”展开 `#tasks` 折叠、打开匹配 `data-task-key` 的 `details.task-row`、加 `.anchor-target`、滚动并聚焦其 `<summary>`，没有匹配时聚焦 `#tasks`，不触发卡片开合、不改地址、不发请求；已结束且任务不在 Tasks 中的卡片不生成该链接。`Returned` 和 `Unboarded` 的卡片用警示样式。被依赖挡住的卡片在详情里逐条写 blocked 标记，用 `blocked[].item` 显示依赖目标的 issue 链接和标题，只有 `item` 为空时才显示说明文字，不从文字里找出 issue 编号（REQ-dashboard-011）。Done, last 7 days 的卡片摘要写状态、负责的会话（有会话时）和结束多久了，展开详情后写所属任务；用 `finished[].task` 显示所属任务并链接到任务的 issue，已结束的任务本身（`task` 为空）标为“task”，已结束的单元没有所属任务时不显示任务标记（REQ-dashboard-014）。点击卡片内非交互区域或 `Details` 按钮以及键盘 Enter、Space 都可以展开或收起详情，卡片之间互不影响；点击 issue 链接、blocked 链接和按钮本身不触发第二次切换。`.section-toggle` 和 `.unit-toggle` 的点击或触控目标高度至少 44px，使用可见的 `:focus-visible` 轮廓；展开状态用 `unit:<source>:<project>:<item-id>` 键在刷新后保留（REQ-dashboard-040）。卡片上的 issue 标识匹配 `owner/repo#N` 时带 `.issue-id` 并保持单行，匹配不上的长文字照常换行；单项目视图下属于所选项目的 issue 可见文案写 `#N`，跨项目和全部项目视图保留完整 `owner/repo#N`，`Details` 按钮的 `aria-label` 仍写完整 issue 标签，任务标记在同项目时写 `task #N`、跨项目时写 `task <owner>/<repo>#N`（REQ-dashboard-025、REQ-dashboard-043）。`.anchor-target` 使用明显的焦点轮廓样式，文本仍可读。

#### 单元卡片的内容

未结束的单元卡片和 Tasks 展开的单元行都写以下内容；Units 看板卡片把第 1 项的 issue 链接和标题、状态和会话，以及第 2、3 项的时长放在摘要（被挡住时不显示时长，摘要写 `N blocked`），第 4、5 项在摘要里只用非零的 `N blocked` 和 `M waiting` 计数提示，明细放在展开后的详情里；Tasks 展开的单元行保持现有单行摘要，不另加折叠（REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-025、REQ-dashboard-040）。达到 5 倍平时用时的未结束未 blocked 单元在两种位置的状态标签之后都显示“Unusually long (5× usual)”（REQ-dashboard-047）：

1. 当前状态、负责的会话和 issue 链接。派发过的写 assignee，没有派发的写 owner。标题和 issue 编号作为链接指向 GitHub 的 issue。
2. 在这个状态多久了，从 `StatusAt` 算起。换 engineer 不重新算，因为单元停在这个状态的时间没有变。
3. 平时要多久。取 `ledger.Usual`，`from` 是当前状态，`to` 为空，也就是同一个项目的单元离开这个状态的用时的中位数；记录不满 5 次时写“no usual duration”（REQ-dashboard-010）。不写明 `to`，是因为下一件事应当是什么只有规则文件知道。已用时间达到 5 倍平时用时且未被 blocked 的未结束单元另显示“Unusually long (5× usual)”，不替代这里的时长（REQ-dashboard-047）。
4. 下一步被挡住时，用在等什么代替第 2 项和第 3 项（REQ-dashboard-011）。`ledger.Blocked` 不为空的，Units 看板卡片的摘要显示 `N blocked`，详情里逐条写 blocked 标记，并从 `blocked[].item` 给出目标条目的 issue 链接和标题，只有 `item` 为空时才显示 `blocked[].text`；Tasks 展开的单元行写 `blocked[].text`，例如“waiting for Unit 17 to land”。这个单元有没有结果的待定事项的，写“Waiting for a decision: ”或“Waiting for someone to resolve: ”和它的问题。两种都有就都写。
5. 单元和它的工作项上开着的等待记录，Units 看板卡片的摘要显示 `M waiting`，详情里逐条写种类、等谁或等什么、原因和已经等了多久，从等待记录登记开始的时刻算起（REQ-dashboard-020）。种类写作“Waiting for an answer from <会话>”“Waiting for machine load”“Waiting because of a conflict with <条目>”和“Waiting for an external condition”，工作项上的在前面加工作项的标题。等待记录不代替第 2 项和第 3 项，因为登记了等待并不说明这一步不该计时。

已结束的单元和任务列在 Done, last 7 days 里，卡片摘要写状态、负责的会话（有会话时）和结束多久了，展开详情后写所属任务；`finished[]` 没有 `blocked` 和 `waits` 字段。

#### Trains 面板

缺省配置启用 observe 与 train，Trains 面板默认就有数据，不需要额外配置（REQ-dashboard-052）；`observe.metrics` 缺省关闭，不影响面板读取的 fleet、report 和 train 详情。显式设置 `observe.enabled: false` 时 observe 模块不装配，`/api/v1/observe/*` 全部返回 404；面板把这类 404 当作预期的不可用状态，不显示内部错误文本，也不写控制台错误。面板只读，不写账、不写 observe 数据、不写本地存储，也不新增 dashboard 的 Go 服务端接口或路由（REQ-dashboard-001、REQ-dashboard-051、REQ-dashboard-052）。

数据获取方面，`app.js` 每次成功取得 `/api/v1/dashboard` 数据后调用 Trains 面板的刷新，随 dashboard 的 5 秒刷新周期运行；上一次 Trains 刷新未结束时跳过本轮，不叠加新请求，dashboard 请求失败或跳过时也不刷新 Trains。全部项目视图并发请求每个已登记项目的 fleet 和 report，单项目视图只请求选中的项目；没有项目或未知项目不发 observe 请求。每次请求是 `GET`，`cache: "no-store"`，只设置 `Accept: application/vnd.devflow.observe+json; version=1`，带 10 秒 `AbortController` 超时，不带 session、Cookie 或 Authorization；不发送写方法。target 详情在原生 `<details class="train-target">` 首次展开时按需请求，刷新时已经展开的 target 会一起重新请求；同一个 `project + target` 的进行中请求合并。响应必须状态为 200 且 JSON 的 `schema` 分别是 `devflow.observe.fleet/v1`、`devflow.observe.report/v1`、`devflow.observe.train/v1`，不匹配或无法解析时写“Unexpected observe response”，不按错误结构渲染；fleet 数据未返回时 target 区域写“Loading trains...”。非 200 错误只取 apperr problem JSON 中 `urn:devflow:` 开头的 `type` 和 `detail` 作为安全文字，没有时写 `Observe request failed (HTTP <状态码>)`；网络失败写“Request failed”，超时写“Request timed out”。成功数据只保存在内存里。

全部项目视图按 `data.projects` 的顺序逐项目生成 `div.trains-project[data-project]` 和 `h3.trains-project-heading`，单项目视图只有一组；每个项目独立保存 fleet、report、错误、stale 和更新时刻，同名 target 在不同项目下互不影响。每个 target 是 `details.train-target[data-key="train:<project>:<target>"][data-project][data-target]`，摘要 `summary.train-target-summary[data-focus-key="train:<project>:<target>"]` 依次显示 target 名（空时“—”）、状态胶囊、队列、来源（非空时 `Source: <source>`）、`Head: <head>`（空时“—”）和 `Observed: <formatLocalTime>`（空时“—”）。状态胶囊 `.status-pill.train-status.train-status-<key>` 的文案固定为：`paused` 或 `paused=true` 写“Paused”，优先于 broken；`broken` 或 `broken=true` 写“Broken”；`phase` 为 `failed`、`running`、`idle` 时分别写“Failed”“Running”“Idle”；其余包括单个 target 读取失败时的 `phase=unknown` 写“Disconnected”。队列固定写 `<open_segments> open, <failed_segments> failed`，两项为 0 也写明；head 写完整文本，不截短。fleet 响应没有 target 时显示“No trains configured.”；单个 target 的 `phase=unknown` 不影响同一 fleet 里的其他 target。

recent landings 在每个项目组的 target 列表之后，容器是 `div.trains-report`，`h4.trains-report-heading` 写“Recent landings”。数据取自 `/api/v1/observe/report?project=<encoded>` 的 `targets[].landed[]`，跨目标汇总后按 `landed_at` 从新到旧排序，最多显示 5 条，时刻缺失或无效的排在最后；每条 `li.train-landing` 显示 target 名（空时“—”）、`Segment: <segment_id>`、`Tag: <tag>`（空时“—”）、`Landed: <浏览器本地时间>`（空时“—”）和 `Duration: <时长>`，时长小于 60 秒写 `Ns`，其他把小时、分钟和秒的非零部分用空格连接，再写括号中的总秒数，例如 `1m 30s (90s)`、`1h (3600s)`。没有落地时写“No recent landings.”，report 请求尚未返回且未进入不可用时显示“Loading recent landings...”；report 的 `errors[]` 每个失败 target 写一行 `<target>: recent landings unavailable`（target 为空写“unknown target”），其他目标的落地照常显示；report 的 `total`、`voided`、`breakages`、`performance` 和 `has_more` 不展开。页面不传 `since` 或 `target`，使用服务端 `observe.report-window`（默认 24 小时）。

打开 target 的 `<details>` 时显示“Loading train details...”，请求 `GET /api/v1/observe/trains/<target~encoded>?project=<encoded>`，target 里的 `/` 先替换为 `~`，路径段和 project 分别做 `encodeURIComponent`。详情失败写 `Train details unavailable: <错误文本>`，404 写 `Train details unavailable: Trains data unavailable.`；已加载的其他 target 详情不受单个 target 失败影响。TrainView 显示状态胶囊（`paused` 对象存在或 `phase=paused` 写“Paused”，`breakage` 对象存在或 `phase=broken` 写“Broken”，其余映射同上）、`Head`、`Next base`、`Observed`（本地时间，空时“—”）；`paused` 非空时写 `Paused since: <本地时间>; Reason: <reason 或 —>`，`breakage` 非空时写 `Breakage since: <本地时间>; Last passed: <last_passed 原文或 —>; Failing: <failing 文字或 —>`。`Queued segments` 列出 `segments[]`，摘要依次写 `Position`、`ID`、`Kind`、`State`、`Phase`、`Tag`、`Requested by`、`Age`，空值写“—”，`Age` 用上面的时长格式；blocker 的 reason 非空或 detail 非空时写 `Blocker reason: ...; Detail: <detail 文字或 —>`，`failure` 非空时写 `Failure: <failure 文字>`；没有 segment 写“No queued segments.”。`Resources` 列出 `resources[]`，依次写 `Pool`、`Kind`、`Online`、`Busy`、`Pending`、`In progress`、`Max concurrent jobs`、`Available`，`max_concurrent_jobs` 为空写 `unlimited`，`available` 为空写“—”；没有资源写“No resource status.”。`Detail`、`Failing` 和 `Failure` 中的字符串原样显示，对象序列化成 JSON 文本，`null` 或空写“—”。所有详情字段都作为文字插入，不解释成 HTML。展开状态保存在面板状态里，刷新后保持展开并重新取该 target 的详情，焦点和窗口滚动位置也保持；展开或收起只影响本 target（REQ-dashboard-050）。

fleet 和 report 各自成功或失败，互不隐藏；失败时保留该流上一次成功的内容，项目组顶部显示 `Stale data, last updated <formatLocalTime(updatedAt)>`，恢复成功后清除。fleet 请求失败写 `Train status unavailable: <错误文本>`，report 请求失败写 `Recent landings unavailable: <错误文本>`；已有 fleet 或 report 内容时错误行和旧内容一起显示。显式关闭 observe 时两个请求都返回 404：没有旧内容且项目的 fleet 和 report 都不可用时，整个项目组只显示“Trains data unavailable.”，全部请求项目都如此时整个面板只显示这一行；只有 fleet 404 时写 `Train status unavailable: Trains data unavailable.`，只有 report 404 时写 `Recent landings unavailable: Trains data unavailable.`，另一侧的数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明，不伪造数据，不显示“Unexpected observe response”、`HTTP 404` 或 `urn:devflow` 等内部文本。没有项目显示“No projects registered.”，未知项目隐藏各区块且不发 observe 请求；这些失败不改其他七个区块、页头 `#status`、顶部总览条或 dashboard 主请求节奏（REQ-dashboard-049、REQ-dashboard-051、REQ-dashboard-052）。

#### Sessions

Sessions 非空时分为需要关注的会话和健康会话两组（REQ-dashboard-047）。需要关注的会话满足以下任一条件：`no_telemetry_received === true`；`validItems(waits).length > 0`；当前项目过滤后的 `owner_units`/`assignee_units` 中有 `status` 为 `Returned` 或 `Unboarded` 的单元。它们按接口顺序放在 `.sessions-grid.sessions-flagged`，卡片带 `data-session-health="flagged"`。其余健康会话按接口顺序放在默认收起的 `<details class="healthy-sessions" data-key="sessions-healthy">`，摘要文字“Healthy sessions (N)”，内部 `.sessions-grid.sessions-healthy-grid` 的卡片带 `data-session-health="healthy"`；展开状态和焦点沿用 `data-key`/`data-focus-key` 在刷新后保持。有健康会话但没有需要关注的会话时，在折叠控件前显示普通说明“No sessions need attention.”；只有需要关注的会话时不生成健康折叠；`sessions` 为空时仍只显示“None”。所有会话仍在 DOM 中，展开后可访问，字段、文案和排序不变。下面每张卡片的字段同样适用于两组卡片（REQ-dashboard-016）。

Sessions 每个会话或负责人一张紧凑卡片，不逐条列出单元标题。卡片写会话名、作为 owner 和作为 assignee 负责的没有结束的单元数量、各状态的单元数量、它登记的开着的等待记录、最近一次登记的时刻（“Last recorded”），取自 `ledger.LastRecorded`（REQ-dashboard-016），登记和结束等待记录也算。还没有登记过账的写“Never”，另写登记名字的时刻（“Name registered”），取自 `session.All`。这些时刻不表示会话是否在运行，显示时用浏览器本地时间格式（REQ-dashboard-029）。它登记的、不属于任何条目的开着的等待记录写在卡片里，写种类、等什么、原因和已经等了多久（REQ-dashboard-021）。登记名字满 10 分钟，`telemetry.LastReceived` 却没有晚于登记名字的时刻的，卡片标出“No telemetry received”（REQ-dashboard-022）。它只陈述事实，不是异常：会话按用户的意思退出了遥测，或者设置有误，都会这样，服务分不清。名字被接替之前的进程在接替之后仍发来遥测的，也算收到。`LastReceived` 只计已经写入的遥测，写入的队列积压时，刚登记满 10 分钟的会话可能短暂地误标为没有收到，写入跟上之后标记消失，这样的延迟可以接受。只登记了名字、没有单元和等待的会话，7 天之内也列在 Sessions 里，所以同样能标出。

卡片另写这个会话查询通知和唤醒的情况（REQ-dashboard-053），取自 `sessions[]` 的两个字段：`Last queried: <本地时间>`，`last_queried_at` 为空时写 `Never`；`Wake: peers`、`Wake: ineffective` 或 `Wake: none`。这些字段说的是查询和唤醒的事实：`wake` 为 `none` 表示会话没有唤醒通道，靠轮询得知通知；为 `ineffective` 表示服务启用了 peers、会话有有效的 peers 地址，但服务没有登记到 Broker 或者 peers 唤醒判为失效，会话同样靠轮询得知通知；服务没有启用 peers 时一律是 `none`。两者都不是异常。

#### Decisions

Decisions 默认收起，收起标题的 `[data-section-count]` 在收起和展开时都显示项目过滤后的语义计数：有决策时 `Decisions (N · U user)`，其中 N 是过滤后的全部决策数，U 是 `category` 为 `user` 的决策数；N 为 0 时显示 `(0)`。旧数据缺少 `category` 时按 `source === "user"` 回退用户分类，不解析显示文字（REQ-dashboard-015、REQ-dashboard-040、REQ-dashboard-042）。

展开后顶部是 `.decision-controls`（`role="group"`、`aria-label="Decision categories"`），包含四个按钮 `All`、`User`、`Agent`、`Anomaly dismissals`，都是 `type="button"`，用 `aria-pressed` 表示选中，带 `data-decision-filter="all|user|agent|anomaly_dismissal"` 和 `data-focus-key="decision-filter:<filter>"`。点击按钮由 `app.js` 的 `document` 点击委托处理，只切换按钮 `aria-pressed` 和相关分组容器的 `hidden`，选中 `Anomaly dismissals` 时还把异常说明折叠设为 `open=true`，不重新请求、不重新渲染整页、不写存储，也不冒泡成整区折叠；按钮只使用原生按钮键盘行为，点击或触控目标高度至少 44px，带可见的 `:focus-visible` 轮廓。全部决策为 0 时仍只显示原有 `None` 空状态，不显示筛选器。

分类分组顺序固定为用户决策、Agent 决策、异常说明决策。`All` 视图里用户决策在最前，组标题 `.decision-group[data-decision-category="user"]` 的 `h3` 为 `User decisions (U)`；然后是 `Agent decisions (A)`；异常说明放在独立的 `<details class="decision-dismissals-fold" data-key="decision-dismissals-fold">` 中，默认收起，摘要为 `Anomaly dismissals: D decisions · A anomalies`，不进入主决策墙。选择 `User` 或 `Agent` 时只显示对应分组；选择 `Anomaly dismissals` 时显示异常说明折叠并设为 `open=true`，在其中显示该分类的批次和单条决策，不另套一层重复的展示容器。分类内保持接口原有顺序（时间从新到旧）；空分组在筛选结果区显示 `None`。

异常说明决策按 `category == "anomaly_dismissal"` 且 `at` 字符串相同、`reason` 字符串相同的条件分批。2 条及以上归为一个 `<details class="item decision-batch" data-key="decision-batch:<按升序排列的决策 ID 用逗号连接>">`，摘要文字为 `N decisions · M anomalies · <reason 或 No reason> · <formatLocalTime(at)>`，其中 M 是该批决策 `dismiss_anomaly_ids` 的并集数量；展开后按接口顺序列出每条原决策行。单条异常说明决策直接显示为决策行，不额外包批次折叠。批次顺序按时间从新到旧，时间相同按原因升序、再按批内最小决策 ID 升序。批次和单条决策行都保留 `data-id`、`data-project`、`details[data-key="decision:<project>:<id>"]` 和原有链接。

每条 `.decision-item.decision-row` 收起时显示项目、问题、选择、来源（“source”）、作决定的是用户还是 Agent（“decided by”）、登记的会话（“recorded by”）、登记时间，更正过的仍显示“Corrected”和最近一次更正的时间；另加 `.decision-category`，文字固定为 `User decision`、`Agent decision` 或 `Anomaly dismissal`，并带 `data-category` 属性。“Decided by”写“User”或“Agent”（REQ-dashboard-019）。展开后的 `dl.fields` 只保留补充字段 `Options`、`Reason`、`How to undo`、`Item`，不再重复 `Question`、`Choice`、`Decided by`、`Recorded by`；用户决策的 `Options`、`Reason`、`How to undo` 为空时仍隐藏（REQ-dashboard-019）；Agent 决策和异常说明决策始终显示这三项，空值写 `None`；`Item` 始终显示并保留结构化链接和 `No item` 回退（REQ-dashboard-015）。

筛选选中状态只存放在 `#decisions` 正文内的筛选按钮 `aria-pressed` 和分组容器的 `hidden` 属性上；`render()` 在更新正文前收集当前选中的筛选值，更新后按该值重画，5 秒刷新保持选中分类、批次和决策行的展开状态以及焦点；渲染失败时尚未提交候选节点，线上内容和选中状态、展开状态一并保持（REQ-dashboard-028、REQ-dashboard-044）。筛选、批次展开和决策行展开不发送新请求。所有时刻用浏览器本地时间格式，展开状态用稳定的键在刷新之后保留（REQ-dashboard-029、REQ-dashboard-040）。顶部总览条的“Decisions changed”统计过滤后的 `decisions[]` 中 `corrected_at` 非空的条数；单项目视图去重只影响页面生成的项目徽章和 issue 前缀，不改变决策内容或分类（REQ-dashboard-047）。

### 统计

所有统计使用同一个窗口：配置的本机时区里最近 30 个日历日，即 `[今天-29 天 00:00, 明天 00:00)`，共 30 个本机日期桶（REQ-dashboard-013、REQ-dashboard-041）。阶段用时、退回和完成数量按条目的结束时刻 `EndedAt` 选择在这个周期内结束的条目，不看指标或事件写入的时刻；周期内的单元只取 `Landed` 和 `Completed`，不含 `Withdrawn` 和没有结束的；工作项和任务只取 `Completed`，不含 `Withdrawn` 和没有结束的。只有单元与 [stats](design-stats.md) 的 `/api/v1/stats` 对齐比较；工作项和任务只在 Dashboard 里统计。CI duration 按 `target-ci` 指标的写入时刻 `At` 取 `[periodStart, now]` 内且不晚于查询时刻的记录，按写入时刻的本机日期分天；Token usage 读取同一组 30 个日期，按遥测归属的本机日期分天；Reported content 用 `reconcile.ContentQuality` 按窗口起点计算。每个项目分开计算，不同项目的中位数合在一起没有意义。

| 统计 | 数值 | 数据 |
|---|---|---|
| Time per phase | 中位数和次数 | 对周期内选中的条目，批量读取全部的事件历史（`ledger.EventsMany`）和这些条目的指标（`ledger.Metrics` 带 `Items`），把事件携带的指标和不挂在事件上的条目级指标中名字是 `<前一件事>..<这件事>` 的数值按完整转移名累加，同一条目内同一转移出现多次时相加；不同去向不合并，例如 `approved..boarded` 和 `approved..started` 分开。中位数是各贡献条目求和结果的中位数，次数是所有贡献条目上的总次数；按条目种类分开，所以单元、工作项和任务分开 |
| Returns | 次数 | 周期内选中的单元（`Landed` 和 `Completed`）的全部事件里的 `returned` 事件，包括写入时刻在窗口之前或补登的事件；按单元的 `EndedAt` 本机日期归入当天。没有结束或 `Withdrawn` 的单元和工作项的退回不计入 |
| CI duration | 中位数和次数 | 名字是 `target-ci` 的，按写入时刻取 `[periodStart, now]` 内且不晚于查询时刻的 |
| Token usage | 总和，另按四类分开 | `ledger.AgentLinks` 取这个项目各条目上的全部 agent 归属，包括撤销了的，`telemetry.LinkTokensByDay` 按天相加（REQ-dashboard-023）。撤销了的归属只剩过了保留期、没有改算走的那部分。会话登记事件时上报的 `tokens` 不用 |
| Outcomes | `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和 30 天 `trend[]` | 在 `buildStats` 已经遍历的选中条目循环里按 `EndedAt` 本机日期和条目种类、状态累计，不新增查询：`units_landed` 只计 `Landed` 的单元，`units_completed` 只计 `Completed` 的单元，工作项和任务只计 `Completed`，`Withdrawn` 和未结束的不计；四个总数等于趋势对应字段之和（REQ-dashboard-041） |
| Reported content | 应当写的、漏写的、不一致的处数和更正的次数（REQ-dashboard-018） | `reconcile.ContentQuality` |

走势按本机时区的日期分成每天一个点，用同样的算法得出当天的数值。Time per phase 和 Returns 按条目 `EndedAt` 在本机时区的日期分天，用周期内的条目按同样的逐条目求和、中位数和计数算法算出当天的数值；CI duration 按指标写入时刻的本机日期分天；Token usage 按遥测归属的本机日期分天。阶段用时和 CI 在没有记录的日子没有点；Returns、Token usage 和 `outcomes.trend` 固定 30 个本机日期，没有记录的日子写 0。Reported content 只有数值，没有走势，因为漏写和不一致说的是现在的情况，过去某一天还差几处没有保存。

读取 Time per phase、Returns 和 Outcomes 的数据时，用 `ledger.List` 的 `Ended`、`EndedSince` 和 `EndedUntil` 取出周期内结束的任务、单元和工作项，对选中的条目批量读取完整的事件历史和条目级指标。CI duration 用的项目级指标从统计窗口起点起按名字 `target-ci` 读取，并只取不晚于查询时刻的记录；Token usage 仍每次从遥测读取。

Time per phase 与“平时要多久”都取自阶段用时，但范围不同：前者只统计周期内结束的条目、按完整转移分开，用来看变化；后者用全部记录、只按离开的状态，用来判断这一次是快是慢。

页面上 `#stats` 仍是首页最后一个区块，保持展开，不新增整区折叠；项目筛选继续用 `?project=`，所有项目视图按接口顺序逐项目显示独立面板，不同项目不合并中位数（REQ-dashboard-041）。每个项目一个 `article.item.stats[data-project]`，从上到下是：

1. 项目标题 `h3.stats-project`、窗口说明 `p.stats-window`（`Window: <first> to <last> (last 30 local calendar days)`，日期取 30 个日期桶的首尾，优先 `outcomes.trend`，依次回退 `returned.trend`、`tokens.trend`，都缺失时写 `Window: None`）和默认收起的 `details.stats-method`（摘要为 `How these numbers are counted`，正文说明各指标的窗口、计入的结束状态、token 归属、CI 的 `target-ci` 口径和 Reported content 是当前快照、没有历史）。
2. `Key numbers`（`div.stat-group.stats-key-numbers`），四张卡片 `div.tile.key-card[data-card]`：`Returns`（`<N> time` 或 `<N> times`，零写 `0 times`，字段缺失写 `Unavailable`）、`CI duration`（有记录写 `median <formatDuration>` 和 `<N> runs`；`ci` 对象存在但没有记录写 `None` 和 `No CI records in the last 30 days`；`ci` 缺失两句都写 `Unavailable`）、`Token usage`（紧凑值和 `Exact: <exact> tokens`，缺失写 `Unavailable`，存在且为 0 写 `0 tokens` 和 `Exact: 0 tokens`）和 `Units finished`（`units_landed + units_completed` 和 `<landed> landed · <completed> completed`；`outcomes` 缺失写 `Unavailable`，不能以 0 冒充；存在且为 0 写 `0` 和 `0 landed · 0 completed`）。
3. `Cycle time`（`div.stat-group.stats-cycle-time`）：阶段用时对比、阶段按日走势小多图、CI 耗时折线。
4. `Flow and quality`（`div.stat-group.stats-flow-quality`）：完成数量按日小多图四张、退回柱图、`Reported content` 四个数值卡片。
5. `Token usage`（`div.stat-group.stats-tokens`）：token 按日总量折线、token 四类构成排名条。

每张图是 `figure.stat-chart[data-chart][data-chart-key]`，含 `figcaption` 里的 `.chart-title`、`.chart-unit`、`.chart-current` 和 `.chart-range`，可聚焦的 `.chart-plot[tabindex="0"][role="img"][data-focus-key="chart-plot:<chart key>"]`，以及默认收起的 `details.trend-details[data-key="<chart key>"]`，摘要固定写 `Data table`，表格有等于图标题的 `caption`、`<th scope="col">` 和可横向滚动的 `.table-scroll`。`Date range` 对所有图使用项目窗口首尾日期，没有日期桶时写 `Date range: None`。每张图的键、标题、单位、当前值、图形、数据表列和空状态如下：

| 图表键 | 标题和单位 | 当前或最新值 | 图形和数据表 | 空状态或缺失 |
|---|---|---|---|---|
| `chart:<project>:phase-compare` | `Phase duration` / `Median time per transition` | `Slowest: <duration> (<phase label>)`，无阶段时 `None` | 按种类分组的横向比较条，每行写完整阶段标签和 `median <duration> · <N> times`；表列为 `Phase`、`Median`、`Median (seconds)`、`Count` | `phases` 为空数组写 `No completed items in the last 30 days`；缺失或不是数组写 `Unavailable` |
| `chart:<project>:phase:<kind>:<name>`（旧数据回退规则保留） | `Time for <phase label>` / `Median duration` | `Latest: <duration> (<date>)` | 每阶段按日折线小多图，缺日不连线；表列为 `Date`、`Median`、`Median (seconds)`、`Count` | 单阶段无走势写 `No daily data for this phase`；全部阶段无走势写 `No phase trends in the last 30 days` |
| `chart:<project>:ci` | `CI duration` / `Median duration` | 有记录写 `Latest: <duration> (<date>)`；无记录写 `Latest: None`；缺失写 `Unavailable` | 按日中位数折线，次数只在提示和表格里，不做双 y 轴；表列为 `Date`、`Median`、`Median (seconds)`、`Runs` | 无记录写 `No CI records in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:outcomes:units_landed` | `Units landed` / `Count per day` | `Latest: <N> (<date>)` | 按日纵向柱图；表列为 `Date`、`Count` | 全零写 `No units landed in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:outcomes:units_completed` | `Units completed` / `Count per day` | `Latest: <N> (<date>)` | 按日纵向柱图；表列为 `Date`、`Count` | 全零写 `No units completed in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:outcomes:work_items_completed` | `Work items completed` / `Count per day` | `Latest: <N> (<date>)` | 按日纵向柱图；表列为 `Date`、`Count` | 全零写 `No work items completed in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:outcomes:tasks_completed` | `Tasks completed` / `Count per day` | `Latest: <N> (<date>)` | 按日纵向柱图；表列为 `Date`、`Count` | 全零写 `No tasks completed in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:returned` | `Returns` / `Returns per day` | `Latest: <N> (<date>)` | 按日纵向柱图，总数取自 `returned.count`，日期桶 30 个；表列为 `Date`、`Returns` | 总数 0 且 30 天全零写 `No returns in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:tokens` | `Token usage by day` / `Tokens` | `Latest: <compact> tokens (exact <exact>)` | 按日总量折线，提示给四类分项，不做双轴；表列为 `Date`、`Total`、`Input`、`Output`、`Cache read`、`Cache creation`，全部用精确千分位 | 合计 0 写 `No attributed tokens in the last 30 days` 并保留零基线；缺失写 `Unavailable` |
| `chart:<project>:token-classes` | `Token usage by class` / `Tokens` | `Total: <compact> tokens (exact <exact>)` | 四类横向排名条，按值从大到小，并列按 `Input`、`Output`、`Cache read`、`Cache creation` 固定顺序，每行写类别、紧凑值、`Exact: <exact>` 和 `<share>%`；表列为 `Class`、`Tokens`、`Share` | 合计 0 写 `No attributed tokens in the last 30 days`，不计算百分比；缺失写 `Unavailable` |

阶段用时对比和阶段按日走势小多图使用相同的分组和排序：先按条目种类分 `Unit`、`Work item`、`Task`，组内按 `median_seconds` 从大到小，其次按 `count` 从大到小，再按完整 `name` 字符串升序；标签保留完整形式，例如 `Unit (In progress → Submitted)`，每个阶段分别显示，不合并不同去向。`stats[].phases[]` 的 `name` 是完整的 `from..to` 转移名，`from` 和 `from_label` 给出出发状态，`to` 和 `to_label` 给出目的状态；旧数据缺少 `name` 时阶段图表的键依次退回 `from..to`、`from` 加序号或序号，同一个出发状态到不同去向的转移各有自己的条目、走势图和数据表键。原来的 `.phases .tile` 平铺阶段块不再渲染，页面平铺卡片只剩关键数字 4 张和 Reported content 4 张。

时长沿用现有 `formatDuration`，`Median (seconds)` 列给精确整数秒。精确计数用 `en-US` 千分位，例如 `120,000`；token 卡片和图表当前值用紧凑写法，0 到 999 原样，1000 起按 `K`、`M`、`B` 取最大单位，保留 1 位小数并在四舍五入后去掉末尾 `.0`，例如 `120000` 写作 `120K`、`1250` 写作 `1.3K`、`1500000` 写作 `1.5M`，同时始终显示或提供精确值；图表提示和表格用精确值。token 四类占比在合计大于 0 时计算，保留 1 位小数加 `%`，合计为 0 时不除零、不显示占比条。

折线图、柱图和比较条都有可见零基线，单位写在 `.chart-unit` 和表格列名里；全零数据仍保留基线并显示上面的无数据文案，缺失对象或字段写 `Unavailable`，不静默当作 0。每个 `.chart-plot` 可用 Tab 聚焦，`aria-label` 包含图表标题、单位、日期范围、最新或当前值和完整摘要，无数据时包含对应无数据文案；聚焦后用 `ArrowLeft`、`ArrowRight` 在数据点或条形之间移动，`Home`、`End` 到第一个或最后一个，`Escape` 清除当前点并隐藏提示。指针悬停显示 `.chart-tooltip[role="tooltip"]`，隐藏时带 `hidden`，位置限制在图内或视口内，提示显示日期或类别、精确值、次数或占比，只在悬停或聚焦时出现，不作为唯一信息。所有序列和类别使用同一色相和直接文字标签，不用颜色单独表达状态；浅色和深色主题下文字与数据标记的对比度分别达到 4.5:1 和 3:1，强制颜色模式下文字、边框和标签仍可读；默认不播放动画，需要过渡时只在 `prefers-reduced-motion: no-preference` 下启用，`reduce` 时关闭。所有图形用纯 SVG、DOM 文本和 CSS，动态文字用文本节点插入，不使用 `innerHTML` 或 inline style 属性，不引入图表库或外部资源；事件委托挂在 `document` 上，不新增请求、全局可变状态或本地存储。

`Reported content` 仍是 `div.stat-group.reported-content`，保留 `dl.reported-content-values` 中四个 `div.field.tile`，`dt` 依次为 `Required`、`Missing`、`Mismatched`、`Corrected`，`dd.reported-content-value[data-field]`；字段存在且为 0 时显示 `0`，字段或对象缺失时显示 `Unavailable`。组内不生成任何 SVG、canvas、图表或趋势，也不放进任何 `stat-chart`。

### 刷新

刷新按区块签名决定是否更新。每个区块（`needs`、`anomalies`、`tasks`、`units`、`sessions`、`decisions`、`stats`）的签名只由影响该区块显示结果的规范化输入和该区块实际显示的相对时间文字组成，不直接包含原始 `now`；两次刷新只推进 `now` 而没有跨过任何显示时长文字的边界时签名相同，字段、顺序、过滤结果或显示时长文字变化时签名不同。签名相同的区块直接跳过，不构建候选 DOM、不调用 `cloneNode`，也不改动 `hidden`、`aria-expanded` 或其他属性；不变刷新不产生 DOM 变更或节点分配。签名变化的区块先在文档之外由原有渲染函数构建，全部成功后才提交，任一区块抛错时不修改线上任何区块，保持上一次的内容、时间、展开状态、焦点和滚动，页头状态为 `stale`，不再使用整区克隆快照（REQ-dashboard-044）。
提交按稳定键局部匹配已有节点和候选节点。刷新重画时保留 Tasks 的行、Decisions 的行、决策分类筛选状态、异常说明决策折叠和批次、Agent anomalies 的分组、`How these numbers are counted`、每张图的 `Data table`、图表焦点和滚动位置、Units 每列的折叠控件、Units 默认收起列的展开状态（键 `units-column:<key>`）、Sessions 的 `Healthy sessions (N)` 折叠（键 `sessions-healthy`），以及 Needs you、Agent anomalies、Tasks、Decisions 四个区块和 Units 卡片详情的展开状态；每个控件用稳定的键对应，阶段、CI、退回和 token 的旧图表键保留，阶段对比、完成数量和 token 四类排名条各有稳定键，刷新之后不会合上或丢失选中状态，焦点也按原有键恢复（REQ-dashboard-028、REQ-dashboard-043、REQ-dashboard-044、REQ-dashboard-047）。四个区块的状态保存在按钮和正文的 DOM 属性上，刷新更新正文内容时不改变 `hidden` 和 `aria-expanded`；决策筛选状态从正文按钮的 `aria-pressed` 和分组容器的 `hidden` 收集，更新后按选中分类重画；批次、决策行和异常分组继续用 `data-key` 由 `collectOpenDetails`/`restoreOpenDetails` 保持，筛选按钮、批次摘要、异常分组摘要和决策行用 `data-focus-key` 保持焦点；Units 卡片按 `unit:<source>:<project>:<item-id>` 收集和恢复，新出现的卡片默认收起；列在更新 `#units` 前收集所有 `#units [data-column-body][data-column-key]` 中未 `hidden` 的键，更新后恢复对应列正文的 `hidden=false`、按钮的 `aria-expanded="true"` 和列的 `data-expanded="true"`，新出现的列默认收起。Top blockers 余项沿用 `details[data-key="units-blockers-more"]` 的展开保持。每次刷新按新数据重算顶部总览条、Top blockers、列数量和 blocked 数、单元卡片摘要中的时长、`Unusually long (5× usual)` 提示和 `N blocked`、`M waiting` 数量、Tasks 行的 `N blocked` 以及四个区块标题的语义计数，Statistics 的图形和数值随之更新，提示和当前键盘点可以在刷新后收起；出错时因为尚未提交候选，顶部总览条（含 `hidden`、子节点和焦点）连同区块的展开状态、标题计数、列的展开状态、Top blockers 余项、健康会话折叠、决策筛选状态、批次和分组展开状态以及卡片详情状态保持失败前的内容，`How these numbers are counted`、`Data table` 和 Statistics 的内容也不改动（REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-042、REQ-dashboard-043、REQ-dashboard-044、REQ-dashboard-047）。

提交按稳定键匹配已有节点和候选节点，重复项带 `data-render-key`；键和渲染内容都未变的节点连同子树原样复用，只有变化、新增、删除或移动顺序的项才更新、插入或移除。Units 看板在列和卡片两级按键匹配，一张卡片变化时不替换其他卡片或整块看板。`[data-section-body]` 容器本身不替换，区块的 `hidden` 和 `aria-expanded` 由静态标题和正文属性保存。刷新前收集焦点键、内部滚动键、打开的 details 和窗口滚动，提交后恢复：所有链接、按钮和 `summary` 有唯一的 `data-focus-key`，复用的节点保留焦点，被替换的节点按焦点键恢复，找不到匹配时焦点落回文档且不抛错；带 `data-scroll-key` 的容器（至少 `units-board`）保存和恢复 `scrollLeft`/`scrollTop`，窗口的 `scrollX`/`scrollY`、地址 hash 和内容锚点保持不变；打开的 `<details data-key>` 任务行、决策行、Units 列折叠、`How these numbers are counted`、每张图的 `Data table` 以及异常分组保持打开并更新内容；Units 卡片详情按 `unit:<source>:<project>:<item-id>` 恢复，新出现的卡片默认收起；未变节点不替换，原生 `title` 提示和浏览器选区因此保持（REQ-dashboard-028、REQ-dashboard-040、REQ-dashboard-044）。

Trains 面板不在上述七个由 `render.js` 管理的区块里，也不共用区块签名和稳定键局部更新：`trains.js` 在自身状态签名变化时重画 `#trains [data-section-body]`，按 `train:<project>:<target>` 保留展开的 target 详情并在刷新时重新请求详情，同时恢复焦点和窗口滚动位置；dashboard 请求失败或跳过时 Trains 不刷新，Trains 的请求或渲染失败不改变 `render.js` 区块、页头 `#status` 和顶部总览条（REQ-dashboard-050、REQ-dashboard-051）。

网页默认每 5 秒取一次数据（REQ-dashboard-004），上一次没有返回时不发下一次，一次读取 10 秒没有返回按失败处理。页头的刷新控件组提供暂停/恢复和手动刷新：`#refresh-toggle` 在 `Pause refresh` 和 `Resume refresh` 之间切换，暂停只跳过自动刷新发出的新请求，已在进行的请求继续按原语义完成，恢复后不立即请求、等下一个周期；`#refresh-now` 在任何状态下都可用，没有进行中的请求时立即发一次带项目参数的 `GET /api/v1/dashboard`（`cache: "no-store"`、10 秒超时和 `AbortController` 与自动刷新相同），已有请求进行中时点击不叠加，不改变暂停状态和周期。暂停状态只保存在内存里，不写存储（REQ-dashboard-045）。

页头提供“Changed since last viewed”标记和 `Mark as viewed` 按钮。内容签名由整个成功读取的数据按稳定键顺序序列化后生成不透明摘要，排除 `now` 字段，只改 `now` 不显示已变化，任何其他数据变化（包括顺序、项目列表或条目字段）都会改变签名。按项目作用域保存在 `localStorage`：全部项目为 `devflow.dashboard.last-viewed:all`，单项目为 `devflow.dashboard.last-viewed:project:<encodeURIComponent(project)>`；值只写带版本前缀的不透明签名，不存标题、问题、会话名或其他展示内容。该作用域没有有效值时，首次成功渲染写入当前签名并保持标记隐藏；已有不同签名时显示标记；点击 `Mark as viewed` 写入当前签名并隐藏标记，之后数据再次变化会重新显示。存储 getter 抛错、`setItem` 抛错、值畸形或版本未知时回退到当前页面的内存签名，不抛异常、不产生 console error、不阻止刷新，本次页面内仍能显示和清除标记；未知项目、读取失败和页面文件加载失败不覆盖已保存的签名，也不把失败结果当作已查看内容。标记、按钮和存储只改本地状态，不发请求（REQ-dashboard-045）。

读取失败时保留已经显示的内容、展开状态和已显示的条数，页头吸顶使 `#status` 和失败提示在任意滚动位置可见，写明“Cannot reach the service”和内容是什么时候的，继续按间隔重试，恢复之后自动更新。数据已经读到、只有网页文件 `/trend.js` 或 `/render.js` 加载失败时，页面写明“The page did not load completely; it will reload automatically”（状态 `incomplete`，样式同 `stale`）；第一次失败只显示提示，下一次读到数据时再试一次加载，仍然失败才重新载入。地址不变，选中的项目因此保留；加载成功后重新计数。两次重新载入至少间隔 60 秒，上一次的时刻记在 `sessionStorage`，记录的时刻晚于现在时当作没有记录；`sessionStorage` 不可用时只显示提示，不自动重新载入。期间数据也没有读到的，仍按“Cannot reach the service”处理，等服务恢复之后再判断，不自动重新载入（REQ-dashboard-032、REQ-dashboard-045）。

标题、评论、背景和说明文字来自会话和外部，搁置的变化的 `last_error` 来自通知处理器，Trains 面板的项目、target、标签、错误说明和 TrainView 字段来自 observe，网页一律作为文字插入，不解释成 HTML，并用内容安全策略禁止执行页面文件之外的脚本（REQ-dashboard-034、REQ-dashboard-051）。

### 无障碍

页面把跳到主内容作为 `body` 的第一个可聚焦元素：`a.skip-link`（`Skip to content`，焦点键 `skip-link`）平时用 clip 和 1px 尺寸视觉隐藏但仍在可访问树和 Tab 顺序中，获得焦点时显示在页头之上；用键盘激活后移动到 `main#content`，地址 hash 为 `#content`，不触发请求，吸顶页头的 `scroll-margin-top` 不遮挡目标（REQ-dashboard-046）。

主页面只有一个名为 Replay 的链接，即页头 `#replay-link`；项目导航只保留 `All projects` 和每个项目的项目链接，不再有每项目重复的 Replay 链接；回放页面 `#back-link` 保持带项目的返回行为（REQ-dashboard-033、REQ-replay-020）。

所有链接、按钮、`summary`、表单控件和带 `tabindex` 的控件都有统一的 `:focus-visible` 轮廓（2px 实线、偏移，与相邻背景对比度至少 3:1），包括默认折叠区块、单位卡片、任务/决策/列折叠/走势图/图表明细的 `summary`、项目链接、跳转链接和刷新控件。所有原生按钮、链接和 `summary` 可用 Tab 到达并用 Enter、Space 操作，不覆盖原生键盘行为，也不设置键盘陷阱（REQ-dashboard-046）。

所有 `summary` 和切换控件有非空且可区分的可访问名称，伪元素箭头不进入名称：默认折叠区块名称来自标题文字和计数，单位卡片保留 `aria-label="Details for <issueLabel>"`，任务、决策和“Units without a task”行保留原有文字，Units 列折叠增加 `aria-label="More in <列标签>: <同一文字>"`，每张图的 `Data table` 摘要保留可见文字 `Data table`，并增加 `aria-label="Data table: <图表标题> (<图表键>)"` 以便区分；添加 `aria-label` 不改变可见 `textContent`（REQ-dashboard-046）。

浅色和深色下的状态与提示颜色满足 WCAG AA 对比度：状态胶囊（含 Other 和 Ready to land）、列标题、决策选择、警示、`#status` 各状态、`#changed-marker`、链接和次要文字的文本与背景至少 4.5:1；进度分段、边框、焦点轮廓和状态左右边线与相邻背景至少 3:1。保留现有类名、警示、危险和成功语义以及 Other 的灰暗色要求。每个 `.progress-bar` 旁显示与 `aria-label` 分解一致的可见 `.progress-breakdown` 文字明细（例如 `2 Done, 1 Ready to land, 1 In progress, 2 Queued`；没有单元时为 `No units`），保留 `role="img"`、`aria-label`、`title`、每段 `title` 和 `2 / 6 landed`，窄屏自然换行不溢出，进度不只靠颜色表达（REQ-dashboard-008、REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-046）。

`@media (prefers-reduced-motion: reduce)` 关闭或最短化页面动画、过渡和 `scroll-behavior: smooth`，正常模式下过渡短促且不影响状态同步。本版不新增移动端专有适配、断点、触控尺寸或移动端验收项，只保留现有桌面布局、现有 `@media (max-width: 420px)` 和 360px 自然响应式行为的回归检查（REQ-dashboard-046）。

### 回放

回放 example/app 在 12 月 17 日 10:00 到 18:00 的经过，跨度不到一天，所以会话按 60 秒切段：

| 账和遥测里的情况 | 回放上看到的 |
|---|---|
| 单元 18 的开工没有写起因，两分钟之前单元 17 落地，使它的开工依赖满足 | 开工写明没有起因，不按依赖或前一件事去猜 |
| 合并列车使单元 17 落地，服务登记落地 | 落地的起因是引起它的那次上车，这是服务确知、登记在账上的 |
| engineer-1 在 11:00 登记单元 15 等本机负载，11:25 开工时服务结束了这条记录 | 等待记录画成 11:00 到 11:25 的一段，写明种类、等什么和原因；经过里有开始和结束两条，都归 engineer-1；engineer-1 一行这段时间没有遥测，写明在等；单元 15 从 11:25 起是实现中 |
| architect-a 在 12:00 提出待定事项，12:10 登记用户的答复；13:00 提出 #41 没有关的异常，接收者是 engineer-1；13:05 engineer-1 说明原因；13:20 异常消失 | 经过里依次是待定事项的提出和结果、异常的提出、说明原因和消失五条，说明原因的那条带着原因，记入账的那条决策不另列；只看 engineer-1 时有异常的三条，只看 architect-a 时有待定事项的两条 |
| 服务在 15:49 到 16:52 没有运行 | 各会话一行这段时间写明不知道，不写没有收到遥测 |
| engineer-1 在 14:10 那一分钟有 6 次模型请求、3 次工具调用，另有一次上下文压缩 | 那一段画成忙；点开它，遥测明细接口返回这 9 条，没有压缩那一条 |
| 时间段换成 100 天之前的一天 | 会话一行只有当天的合计，单元的行和经过照常 |
| 单元 12 在 9:40 开工，10:00 时仍在实施 | 单元 12 的一行从 10:00 开头就是实现中，开头的计数里算它 |
| engineer-2 在 18:20 补登一件开工，插在 17:50 登记的送审之前，写明发生在 17:30 | 这件事出现在 17:30，标明补登 |
| engineer-1 在 15:00 登记送审，写明发生在 14:40，排在最后 | 这件事出现在 14:40，同样标明补登 |

一次读取的步骤：

一件事和一条等待记录的显示时刻，写了发生时间的用发生时间，没有写的用登记的时刻；待定事项、决策和异常没有发生时间，用登记的时刻。筛选、排序、续取和画在哪里，都用显示时刻。

1. 检查参数。没有 `project`，`to` 不晚于 `from`，或者跨度超过 31 天，返回 `invalid-argument`，最后一种写明最长 31 天（REQ-replay-003）。
2. 按跨度定 `bucket_seconds`：一天以内 60 秒（REQ-replay-012），五天以内 300 秒，再长 3600 秒。每个会话因此最多约 1500 段。
3. 在一个只读事务里读：`EventsBetween` 按显示时刻取事件，到上限为止，取不完的给 `next`；`StatusAt` 取 `from` 时还没有结束的条目的状态，放进 `initial`，它的次序与 `EventsBetween` 相同，所以页面从 `initial` 往后推出的状态与事件的先后一致；`Waits` 和 `Pendings` 按时间段取起止区间与它重叠的等待记录和待定事项，等待记录的区间用显示时刻，没有结束的区间算到现在；`Decisions` 取时间段里的决策，`DecisionCorrections` 取这些决策的更正；`reconcile.History` 和 `Gaps`；用到的条目用 `GetMany`。事件的起因由 `EventsBetween` 连同说明文字一并给出，不另外读取。
4. 会话取第 3 步返回的记录里出现的全部会话：`events[]` 的 `by`；`waits[]` 的 `started_by` 和 `ended_by`，服务结束的取 `started_by`；`pendings[]` 的 `raised_by` 和 `resolved_by`；`decisions[]` 的 `by`；`anomalies[]` 的提出时接收者 `recipients`；再加上有经过的条目和 `initial` 里的条目的 owner 和 assignee。去掉重复的，按名字排列，到上限为止，多的给 `sessions_next`。经过按会话筛选时每一条都归到其中一个会话，所以这些会话即使在时间段里没有登记过别的事也要列出，例如只结束过别人的、不属于任何条目的等待记录，只答复过待定事项，或者只收到过异常的会话。
5. 会话的遥测按 `raw_since` 分开（REQ-replay-017）：时间段里不早于 `raw_since` 的部分用 `telemetry.Buckets`，按段画；整天早于 `raw_since` 的日子用 `Daily` 取这一天的汇总，整天只显示汇总。`raw_since` 所在的那一天只取一侧：晚于它的部分按段画；早于它的部分标“Raw telemetry deleted”，不画数，也不在时间线上用那天的每日汇总，因为那天的汇总含有晚于 `raw_since` 的请求，再加上按段的数会重复计算。例如 `raw_since` 是 9 月 19 日 15:00：时间段是当天 16:00 到 18:00 的，全部按段画；是当天 9:00 到 18:00 的，9:00 到 15:00 标原始遥测已删除，15:00 到 18:00 按段画，`days[]` 为空；是 9 月 18 日 0:00 到 19 日 18:00 的，18 日显示当天的汇总，19 日照前一种。

事件和会话各自分页，上限都是“最多”：每页的 `events[]` 最多 2000 件、序列化之后最多 1 MiB，每页的 `sessions[]` 最多 20 个、序列化之后最多 1 MiB，先到哪个就停在哪里。服务端逐件加入事件，累加 `events[]` 序列化之后的字节数，再加一件就会超过 1 MiB 时停下，给出 `next`；会话同样按 `sessions[]` 自己的大小累加，给出 `sessions_next`。不分页的字段不计入这两个上限。事件页至少含一件事，会话页至少含一个会话，续取因此总能前进。一件事本身就超过 1 MiB 的是例外：这一页的 `events[]` 只有它。一个会话的段数由 `bucket_seconds` 限定，最多约 1500 段，每段几百字节，加上最多 31 天的汇总，不到 1 MiB，所以会话没有这样的例外。没有记录的段不列出，遥测只给按段的合计，明细另由遥测明细接口取。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

页面从 `initial` 的状态开始，按事件依次往后推，把单元每一刻的状态画成阶段（REQ-replay-004）；时间段开始之前就在进行的单元从开头画起。计数卡数的也是这几种，开头的计数包括 `initial` 里的单元（REQ-replay-007）：

| 当前状态 | 阶段 | 计入 |
|---|---|---|
| Created、Dispatched、Reopened | 不画 | — |
| In progress，最近一次建立或重新开始之后还没有送审或批准过 | 实现中 | 在实施 |
| In progress，最近一次建立或重新开始之后送审或批准过，包括没有退回、自己要改而再次开工的；Returned | 返工 | 在实施只算 In progress |
| Submitted | 等评审 | 等评审 |
| Approved、Boarded、Unboarded | 已批准等落地 | 已批准还没有落地 |
| Landed、Completed、Withdrawn | 在这一刻画标记，之后不画 | — |

一件事画在它的显示时刻。两种事标明补登（REQ-replay-021）：带 `before` 插到已有的事之前的，也就是 `backfilled` 为真的；写了发生时间、而发生时间早于登记时刻的，即使排在最后。

经过由页面把几类记录合在一起，只留显示时刻在 `[from, to)` 里的，按显示时刻排列；显示时刻相同的，按事件、等待记录、待定事项、决策、异常的次序，同一类再按编号，同一条记录的开始和结束、提出和结果时刻相同的，开始在前、结束在后（REQ-replay-010、REQ-replay-016）。“全部”里每一条都出现；按会话筛选时，每一条归下表的会话：

| 经过里的一条 | 显示时刻 | 归哪个会话 |
|---|---|---|
| 事件 | 发生时间，没有写的用登记的时刻 | 登记人；服务登记的不归任何会话，只在“全部”里 |
| 等待的开始 | `start_occurred_at`，没有的用 `started_at` | `started_by` |
| 等待的结束 | `end_occurred_at`，没有的用 `ended_at` | `ended_by`；服务结束的归登记人 |
| 待定事项的提出 | `raised_at` | `raised_by` |
| 待定事项的结果 | `resolved_at` | `resolved_by` |
| 决策 | `at` | `by` |
| 异常的提出、说明原因、消失 | `raised_at`、`dismissed_at`、`cleared_at` | 提出时的接收者，即 `recipients`，三条相同 |

等待的两条和会话一行上的等待段都写明种类、等谁或等什么，以及原因（REQ-replay-015）。说明异常的原因时账上会多一条决策，它就是那条异常的“说明原因”：按 `dismiss_decision` 对应，显示在说明原因的那一条上，带着原因，不另列为决策。几条异常一起说明原因、共用一条决策的，经过里合成一条“说明原因”，列出这几条异常，决策只出现这一次。

会话一行的每一段，有遥测记录的画成忙（REQ-replay-011）。深浅由活跃秒数、模型请求数和工具调用次数三项综合得出：页面取完全部会话之后，每一项除以这个时间段里全部会话、全部段的这一项的最大值，最大值为零的按零计，再取三者的平均值。深浅分五档，按平均值落档：不超过 0.2 的是第一档，平均值为零而有记录的段也在这一档；大于 0.2、不超过 0.4 的是第二档；依此类推，大于 0.8 的是第五档。非零的低值同样按区间落档。所以连续活动、活跃秒数都满的几段里，请求和工具调用多的颜色更深。等待记录另外按自己的起止区间画成一段，画在登记人的一行上，独立于按遥测切的段：与忙的段可以叠在一起，不被遥测盖住，所以会话在等的时候仍在活动也看得出来（REQ-replay-015）。没有遥测记录的段按下面的次序取第一个成立的说明，都按区间是否与这一段重叠判断，不看现在的状态（REQ-replay-013、REQ-replay-014）：与服务没有运行的时段重叠，写不知道；与这个会话登记的一条等待记录的起止区间重叠，写在等，等答复的记录因此画在提问的一方、也就是在等的那个会话的一行上；与它提出的一个待定事项从提出到有结果的区间重叠，写在等用户决定；其余写没有收到遥测。还没有结束的等待记录和待定事项，区间算到现在。丢弃的计数不分会话，写在那一天上方的说明里。

播放在浏览器里进行，按时间走：每秒前进的时长可以选 1、3、10 或 60 分钟，当前时刻之前的事出现在经过里；上一件、下一件跳到前后最近的事的时刻；拖动时间轴跳到任意时刻（REQ-replay-005、REQ-replay-006）。经过可以按会话筛选（REQ-replay-010）。事件和会话取不完时，页面分别带 `after` 和 `sessions_after` 依次续取，全部取完才开始播放。

## 错误与失败语义

| 情况 | 网页上看到什么 |
|---|---|
| `project` 没有登记 | 数据接口返回 `unknown-project`，页面写明“Project is not registered”或“Project <名称> is not registered”，并列出可选的项目；顶部总览条和各区块隐藏，Trains 面板不发 observe 请求（REQ-dashboard-047、REQ-dashboard-052）；不覆盖已保存的已查看签名 |
| 服务停着 | 已经打开的页面保留上一次的内容，写明“Cannot reach the service”和时间，页头吸顶使状态在任意滚动位置可见；新打开的连接失败 |
| 读取数据库失败 | 数据接口返回 `internal`，处理与服务停着相同 |
| 没有登记过项目 | 其他区块都为空，Trains 显示“No projects registered.”且不发 observe 请求；顶部总览条按可用来源显示各项 0 并省略没有平时用时的 `Unusually long`；四个默认收起的区块标题计数都是 `(0)`（`Needs you (0)`、`Agent anomalies (0)`、`Tasks (0)`、`Decisions (0)`），展开后 Needs you 和 Agent anomalies 各显示自己的空行（“Nothing is waiting for you.”和说明之后的“No anomalies.”），Tasks 显示“No open task.”，Decisions 和 Sessions 显示“None”，筛选器、汇总和分组都不显示，Statistics 显示“None”；Units 看板五列均紧凑显示列名、数量和 `None`，Top blockers 标题为 `Top blockers (0)`、正文为 `No blocked units.`；页面顶部状态写明“No projects registered”，滚动到页面下方时仍可见（REQ-dashboard-047、REQ-dashboard-052） |
| 统计记录全部为零 | 关键数字显示 0 和对应的精确值，图表保留零基线并显示各图的无数据文案，例如 `No returns in the last 30 days`（REQ-dashboard-041） |
| 缺省配置（observe 与 train 缺省启用） | `/api/v1/observe/*` 的四个 JSON 路由返回 200 数据，`/api/v1/observe/metrics` 返回 404（`observe.metrics` 缺省 false）；Trains 面板按项目显示 fleet 和 recent landings，target 详情按需加载；不显示不可用或错误文案（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-051） |
| 显式关闭 observe（`observe.enabled=false`） | 全部 `/api/v1/observe/*` 返回 404；Trains 面板把 404 当作预期的不可用状态：没有旧内容且 fleet 和 report 都不可用时，项目组或整个面板显示“Trains data unavailable.”；只有 fleet 返回 404 时写 `Train status unavailable: Trains data unavailable.`，只有 report 返回 404 时写 `Recent landings unavailable: Trains data unavailable.`，另一侧数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明。不显示 `HTTP 404`、`urn:devflow`、`Unexpected observe response` 或“Request failed”，不写控制台错误，不伪造数据，不影响其他区块、页头状态和 dashboard 刷新（REQ-dashboard-052） |
| observe 请求失败、超时或 schema 不匹配 | fleet 和 report 各自失败并保留上一次成功的内容；fleet 错误写 `Train status unavailable: <错误>`，report 错误写 `Recent landings unavailable: <错误>`，详情错误写 `Train details unavailable: <错误>`；超时写“Request timed out”，网络失败写“Request failed”，JSON 无法解析或 schema 不匹配写“Unexpected observe response”；非 200 显示 `urn:devflow:*` problem 的 `type` 和 `detail`，否则写 `Observe request failed (HTTP <状态码>)`；有旧内容时显示 `Stale data, last updated <本地时间>`，恢复后清除；其他区块、页头 `#status` 和 dashboard 刷新不变（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051） |
| Trains 的 observe 返回空数据 | fleet 的 `targets[]` 为空时显示“No trains configured.”，report 没有落地时显示“No recent landings.”，TrainView 没有 segment 或 resource 时显示“No queued segments.”或“No resource status.”；不显示错误或 stale（REQ-dashboard-049、REQ-dashboard-051） |

一次读取要么返回全部区块，要么整个失败，不返回缺少一部分的内容，否则空的区块会被误认为没有事情。首次读取成功之前，四个区块的标题不显示条数，顶部总览条保持 `hidden`，避免在加载中或读取失败时误报 `(0)`；Statistics 也不显示假 0 或占位图表；已经显示内容之后读取失败时保留原来的内容、顶部总览条、折叠状态、已显示的条数、已打开的 `How these numbers are counted` 和 `Data table` 以及 Statistics 图表和焦点，恢复后按新数据重算（REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-047）。任一区块渲染抛错时不改动线上其他区块和已打开的状态，页头状态显示 `stale`；读取失败、未知项目和页面文件加载失败都不覆盖已查看签名（REQ-dashboard-032、REQ-dashboard-044、REQ-dashboard-045）。

回放的数据接口另有：没有 `project`、时间段倒置或超过 31 天，返回 `invalid-argument`；项目没有登记，返回 `unknown-project`。这两种错误的应答都带 `projects[]`，页面靠它显示项目的选择；遥测明细接口的会话没有登记过，返回 `unknown-session`；`to` 不晚于 `from`，或者跨度超过一天，返回 `invalid-argument`。回放页面在这些情况下的显示见[回放页面](#回放页面)；读取失败时写明原因，不播放。

## 并发与事务边界

dashboard 的七个数据区块在同一个只读事务里读取，内容是同一时刻的：同一个单元不会既在 Units 的 In progress 列又在 Done, last 7 days 列。任务的全部单元、已完成条目的上级任务和被挡单元的依赖目标也在同一个事务里读，任务计数、进度条、已完成条目的任务标记和展开内容因此一致。各会话最近一次查询的时间和认不出项目的搁置的变化也在这个事务里经 notify 的 `ReadStates(tx)` 和 `Shelved(tx)` 读取，不缓存；`wake` 是 notify 内存里的状态，是调用时刻的值，不随这个事务固定。只读事务不取写锁，不挡住会话的登记。本机最近 30 个日历日统计、最近完成、未结束条目、挡住未结束单元的依赖和平时用时缓存在内存里。最近完成的缓存键包括查询范围、账的最大变化序号、本机日期和窗口边界；本机最近 30 个日历日统计的缓存键在它们之外，还包括窗口起点的本机日期、按 `EndedAt` 选取条目的周期起止时刻、各项目 `target-ci` 指标中位数、次数的指纹和各项目自报内容的指纹，指纹由 `reconcile.ContentQualityFingerprint` 给出；统计窗口起点与统计周期起点相同，也是 `reconcile.ContentQuality` 和指纹的起点；查缓存前只算指纹，命中时跳过 `ContentQuality`，指纹变化或缓存过期时才重新计算自报内容的质量；未命中时先算指纹再计算统计，写缓存前用 reconcile 服务的 `ContentQualityRulesVersion` 重检内存里的规则快照，查询失败不写缓存；统计缓存的有效期取下一个本机午夜、这个周期的结束时刻和各项目 `target-ci` 指标最早离开窗口的时刻中的最早者，一条 CI 记录离开窗口的时刻是它写入时刻的本机日期加 30 天的本地 00:00；未结束条目和挡住它们的依赖使用同样的查询范围、最大变化序号、本机日期和窗口边界；平时用时的缓存键是项目、条目种类、离开的状态和账的最大变化序号。键一致、当前时刻仍在有效期内的，直接使用上次的结果，平时用时只看最大变化序号；其余区块每次请求都重新读取。Token usage 取自遥测，遥测写入时账的变化序号不变，所以它不进这份缓存，每次重新读取。几个页面同时打开互不影响。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

Trains 面板不在这个事务里读取：浏览器按项目并发调用 observe 的只读接口，fleet 和 report 相互独立，target 详情按需加载；面板在前端按项目保留上一次成功的内容和错误、stale 状态，不写数据库，也不与 dashboard 的只读事务共享缓存或锁定（REQ-dashboard-048、REQ-dashboard-051）。

回放的每次读取也在一个只读事务里，不缓存。续取的几页各在自己的事务里，时间段的结束晚于读取时刻的，后几页可能多出之后登记的事。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 数据接口 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/module.go` |
| 数据结构化字段（任务计数、全部单元、已完成条目的任务、依赖目标） | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/testdata/page/` |
| 决策分类和异常历史汇总 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/anomaly_summary.go`、`internal/dashboard/data_test.go`、`internal/dashboard/contract_test.go` |
| Decisions 分类筛选、批次和补充详情 | 已实现 | `internal/dashboard/web/render.js`、`internal/dashboard/web/app.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_decisions_test.go`、`internal/dashboard/render_decisions_test.go` |
| Agent anomalies 收敛汇总、分组和卡片 | 已实现 | `internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_anomaly_convergence_test.go`、`internal/dashboard/homepage_anomalies_test.go` |
| 首页区块、Tasks 进度条和 Units 看板 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/web/app.js` |
| Trains 面板（observe 只读 HTTP API 消费、target 状态、recent landings 和展开详情） | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/trains.js`、`internal/dashboard/web/app.js`、`internal/dashboard/web/style.css` |
| Trains 面板测试（显式关闭回退、渲染、展开、错误保留、安全插入和响应式） | 已实现 | `internal/dashboard/trains_panel_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/webfs_test.go`、`internal/dashboard/refresh_performance_test.go`、`internal/dashboard/pageserver_test.go`、`internal/dashboard/render_test.go` |
| Needs you 与 Agent anomalies 分区 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/render_test.go` |
| 默认折叠区块与单元卡片摘要 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/render.js`、`internal/dashboard/web/app.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| Units 看板优先级、列折叠与 Top blockers | 已实现 | `internal/dashboard/web/render.js`、`internal/dashboard/web/app.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/render_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 刷新性能、分区签名与局部更新 | 已实现 | `internal/dashboard/web/render.js`、`internal/dashboard/web/app.js`、`internal/dashboard/refresh_performance_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/app_test.go` |
| 刷新控件、已变化标记与无障碍 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/app.js`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/accessibility_test.go`、`internal/dashboard/homepage_shell_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/page_test.go` |
| 顶部总览条、超长用时提示、单项目去重和 Sessions 健康分组 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/render.js`、`internal/dashboard/web/app.js`、`internal/dashboard/web/style.css`、`internal/dashboard/homepage_overview_test.go`、`internal/dashboard/homepage_units_test.go`、`internal/dashboard/homepage_needs_tasks_test.go`、`internal/dashboard/homepage_anomalies_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/webfs_test.go`、`internal/testkit/l2/dashboard/overview_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/waits_test.go`、`internal/testkit/l2/dashboard/telemetry_test.go` |
| 本地时间格式和 favicon | 已实现 | `internal/dashboard/web/app.js`、`internal/dashboard/web/index.html`、`internal/dashboard/web/favicon.ico`、`internal/dashboard/webfs.go` |
| 会话、决策和统计的紧凑显示 | 已实现 | `internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/web/trend.js` |
| Statistics 图表与 `outcomes` | 已实现 | `internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/trend.js`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css`、`internal/dashboard/web/app.js`、`internal/dashboard/stats_test.go`、`internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/dashboard/trend_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/homepage_lower_test.go`、`internal/dashboard/homepage_integration_test.go`、`internal/dashboard/app_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/page_test.go`、`internal/testkit/l2/dashboard/reported_content_test.go` |
| 首页数据和页面测试 | 已实现 | `internal/dashboard/data_test.go`、`internal/dashboard/contract_test.go`、`internal/dashboard/render_test.go`、`internal/dashboard/render_decisions_test.go`、`internal/dashboard/app_test.go`、`internal/dashboard/webfs_test.go`、`internal/dashboard/pageserver_test.go`、`internal/dashboard/trend_test.go` |
| 统计 | 已实现 | `internal/dashboard/stats.go` |
| 自报内容的质量 | 已实现 | `internal/reconcile/quality.go`、`internal/dashboard/data.go`、`internal/dashboard/stats.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js`、`internal/reconcile/content_fingerprint.go` |
| 决定的来源和更正 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/web/render.js` |
| 会话卡片的最近一次查询时间和唤醒状态 | 未实现 | — |
| Agent anomalies 里认不出项目的搁置的变化 | 未实现 | — |
| 没有收到遥测的会话 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js` |
| 开着的等待记录 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/render.js`、`internal/dashboard/web/style.css` |
| 网页 | 已实现 | `internal/dashboard/web/`、`internal/dashboard/webfs.go` |
| 统计里按 agent 归属的 Token usage | 已实现 | `internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/web/render.js` |
| 回放页面 | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/app.js`、`internal/dashboard/web/replay/`、`internal/host/replay_page.go` |
| 回放的数据接口和遥测明细接口 | 已实现 | `internal/dashboard/module.go`、`internal/dashboard/replay.go`、`internal/dashboard/replay_wire.go`、`internal/dashboard/replay_telemetry.go` |

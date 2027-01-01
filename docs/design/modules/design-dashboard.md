# dashboard 模块

`dashboard` 给用户看三件事：有什么在等人处理，工作进展到哪里，大概还要多久。首页提供四个视图：Now（默认，`view` 省略或 `view=now`）、Work（`view=work`，`layout` 省略或 `layout=board` 显示 Board，`layout=plan` 显示 Plan）、Audit（`view=audit`）和 Stats（`view=stats`）。Now 汇总状态横幅、流转条、Needs you、In flight、Tasks、Up next、Sessions、Merge train 摘要、Agent anomalies 简表和 Latest；Work 的 Board 上方显示 Merge train 面板、下方显示各阶段，Plan 显示依赖步数；Audit 查看 Decisions 和 Agent anomalies；Stats 给出所选窗口（1、7 或 30 个本机日历日，缺省 1 天）的关键数字和图表，多个项目时先显示项目对比表。页头在宽度够时只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行，包含项目切换（只登记一个项目且未指定 `project` 时显示单项目标签，登记项目超过 4 个、页面宽度不超过 760px 或项目链接放不下时改为下拉框）、四个视图标签与第五个 Replay 标签、读取状态、暂停/恢复自动刷新、手动刷新和位于右侧的语言切换（EN/中文）和主题切换；视图和布局写在地址的 `view`/`layout` 参数里，`project` 参数的含义不变。新页面支持英文/中文界面切换，页面自己生成的文字使用显式消息键和完整的中英文消息资源，会话写进账的文字由服务渲染成 HTML、页面经唯一一个辅助插入，其余账上内容和服务错误说明按原文显示；各列表按统一的首屏和每页条数分页，展开页码跨自动刷新和语言切换保持。四视图页面在根路径 `/` 提供，缺省打开 Now。共享颜色 token、基础样式、共享组件、语言资源和分页组件放在中性位置，主页面和回放页面共用。新页面只读，只调用现有 `GET /api/v1/dashboard`、`GET /api/v1/observe/trains`、`GET /api/v1/observe/report`、`GET /api/v1/observe/trains/<target~encoded>` 和 `GET /api/v1/replay`；`GET /api/v1/dashboard` 新增的后端字段是 `sessions[].unread`、`sessions[].oldest_unread_at` 和 `sessions[].oldest_unoffered_at`，它们总是出现，页面按必有字段读取，另有会话文字字段的 `*_html` 兄弟字段（见“数据接口”）；`anomaly_summary.windows` 新增 `1d` 键，结构与 `7d` 相同；`shelved_changes[]`、`sessions[].last_queried_at` 和 `sessions[].wake` 按可选字段处理，由数据接口提供；除这些新增的后端字段、`*_html` 字段和 `1d` 键之外，本任务组不改后端、路由、MCP 工具、OpenAPI、schema、错误码或 observe/notify 行为。

另有一个[回放](../../glossary.md)页面，按时间播放一个项目一段时间里的经过。它的数据取自同样几个模块，外加 `telemetry` 按时间段的活动和明细、`reconcile` 的异常历史和停机时段；单元的阶段和会话没有活动时的说明由本模块算出，起因只显示账上登记的，播放在浏览器里进行。

## 职责

- 提供四个视图的首页网页，在一页里显示全部项目，也可以只看一个。Now 顶部按顺序显示状态横幅、仅在存在待定事项时出现的 Needs you 和五格流转条，下方分左右两栏：左栏 In flight、Tasks、Up next，右栏 Merge train 摘要、Agent anomalies 简表、Latest 和 Sessions；状态横幅每一类关注项只占一项，不随项目或 target 数量增加；Needs you 只把最久等待的 3 个全文展开、其余每项一行可展开；Merge train 摘要每个 target 一行，写 target 名、状态、`N open, M failed` 和最近一次落地距今多久，空闲 target 折成一行，不显示队列、TrainView 详情和 Recent landings。Work 的 Board 布局上方是 Merge train 面板，下方提供五列全部展开的 Board，Plan 按依赖步数排列且缺省只展开一个任务。Audit 提供 Decisions 和完整的 Agent anomalies。Stats 单项目时显示六个关键数字和分组图表，多项目时先显示项目对比表，选中行后显示该项目的统计。各列表按统一的首屏和每页条数分页（REQ-dashboard-005、REQ-dashboard-012、REQ-dashboard-015、REQ-dashboard-041、REQ-dashboard-057、REQ-dashboard-058、REQ-dashboard-060）。
- 提供页头，宽度够时只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行：项目切换、Now/Work/Audit/Stats 四个视图标签和第五个 Replay 标签、读取状态、暂停/恢复自动刷新、手动刷新和位于右侧的语言切换（EN/中文）和主题切换。项目切换在只登记一个项目且未指定 `project` 时是单项目标签，其余情况登记项目不超过 4 个且链接在一行里放得下时是链接，否则是下拉框；视图和布局写入地址参数，视图切换和项目切换使用浏览器历史，刷新和书签保持视图；有待定事项时浏览器标签标题带条数。页面按视图/面板的规范化数据、当前语言和显示文字签名局部更新，保持焦点、滚动、展开、分页页码、筛选和选中状态，失败时原子回滚并显示 stale（REQ-dashboard-004、REQ-dashboard-028、REQ-dashboard-029、REQ-dashboard-032、REQ-dashboard-033、REQ-dashboard-044、REQ-dashboard-045、REQ-dashboard-056、REQ-dashboard-059、REQ-dashboard-060）。
- 提供主页面四视图和共享壳层的界面语言切换：页头右侧 EN/中文按钮，缺省按浏览器语言，手动选择保存在 `devflow.dashboard.locale`，`html lang` 随语言更新；页面自己生成的文字使用显式消息键和完整中英文消息资源，账上内容和服务错误说明按原文显示，会话写的文字的 Markdown 渲染结果不随语言变化；时长、相对时间、数量、大数和日期随语言格式化，完整时刻写法不变；切换语言不改变地址、接口和刷新周期，也不丢展开、分页、筛选、Plan 选择、焦点/滚动和回放播放位置（REQ-dashboard-059、REQ-dashboard-060）。
- 提供两个页面共用的主题切换：三档，缺省跟随系统，选择保存在 `devflow.dashboard.theme`，带着保存的选择打开时由 `shared/theme-boot.js` 在首次绘制前设好 `<html data-theme>`（REQ-dashboard-065）。
- 在 Now 的 Merge train 摘要和 Work 的 Board 布局上方的 Merge train 面板里只读显示合并列车，数据来自 observe 的同源只读 HTTP API；摘要每个 target 一行，写 target 名、状态、`N open, M failed` 和最近一次落地距今多久，完整的面板显示 target 状态、队列、最近落地和按需展开的详情。缺省配置启用 observe 与 train，摘要和面板默认就有数据，不需要额外配置；`observe.metrics` 仍缺省关闭，不影响摘要和面板数据。显式设置 `observe.enabled: false` 时两者显示安全不可用状态，不伪造数据，不调用写接口，也没有修改入口（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052）。
- 提供网页用的数据接口，在一个只读事务里读出四个视图使用的数据和页面用的结构化字段，包括异常历史汇总、决策分类、选择会话最近一次查询通知的时间、唤醒状态和认不出项目的[搁置](../../glossary.md)的变化，以及每个会话的[未读](../../glossary.md)条数、最早未读时间和最早[未交出](../../glossary.md)时间。
- 计算本机最近 1、7、30 个日历日三个窗口统计的数值、完成数量和走势。
- 提供回放页面、它的数据接口和遥测明细接口，为回放算出单元的阶段和会话没有活动时的说明（REQ-replay-001 至 REQ-replay-038）。
- 把网页文件（包括 `favicon.ico`）嵌入二进制，交给 `host` 装配；共享的颜色 token、基础样式、共享组件、显式消息资源和分页组件放在中性位置，主页面和回放页面共用。

### 非职责

- [待定事项](../../glossary.md)的答复和[异常](../../glossary.md)的处理。用户在任意一个会话里告诉 Agent，由会话登记。
- 推导当前状态、依赖和平时用时，由 `ledger` 负责；判断异常，由 `reconcile` 负责。
- 合并列车的调度、检查执行、排队推进、重试、暂停和落地，由服务内的 [train](design-train.md) 负责。本版 Dashboard 只在 Now 的 Merge train 摘要和 Work 的 Board 布局上方的 Merge train 面板里通过 observe 的只读 HTTP API 显示 target 状态、队列、最近落地和按需详情，摘要只有每个 target 一行；单元行仍只显示已上车多久，Work Board 的卡片另外显示该单元的合并段的检查 PR 链接，都不显示排队位置和检查结果（REQ-dashboard-017），摘要和面板不提供写操作或新的服务端聚合接口（REQ-dashboard-052）。
- 按日期范围统计单元和会话、找缺陷来源，由 [stats](design-stats.md) 负责。
- 监听、端点和对 `Host` 请求头的检查，由 [host](design-host.md) 负责。
- 主动提醒用户。
- 后端/API 改动：除新增的后端字段 `sessions[].unread`、`sessions[].oldest_unread_at`、`sessions[].oldest_unoffered_at` 和会话文字字段的 `*_html` 兄弟字段之外，不增加字段、路由、MCP 工具、OpenAPI、schema、错误码或 observe/notify 行为；可选 notify 字段由 notify 提供，页面按可选字段处理。
- 演示专用件不进入产品：不使用 `server.py`、`web/sample.js`、`web/stress.js`、`?data=sample`、`?data=stress`、`/prototype-config.json`、原型状态栏的主题/数据源开关、`#proto-bar`、`devflow.prototype.*` 存储键或演示 `smoke.mjs` 的硬编码 Playwright 路径；第二版演示的页面高度、节点数和压测/样例数据只作性能与布局参考，不把演示数据生成脚本或开关带入产品。

## 外部接口契约

### 网页

四视图页面在根路径 `/` 提供，缺省显示 Now（`view` 省略或 `view=now`），没有别的入口。页面的静态文件随二进制嵌入，放在 `internal/dashboard/web/` 下：入口文档是 `web/index.html`，页面的其余文件在 `web/redesign/`，入口文档用绝对地址 `/redesign/style.css` 和 `/redesign/boot.js` 引用它们；共享颜色 token、基础样式、共享组件、字体文件及其许可、语言资源和分页组件放在 `web/shared/`，主页面和回放页面共用。两个入口文档在 head 里先同步加载 `/shared/theme-boot.js`，见“配色”。入口文档与其余静态文件一样由 speed webui 提供，webui 对入口文档返回 `Cache-Control: no-cache`；dashboard 和 `host` 不为根路径注册路由或中间件，后端路由、数据接口、错误码、CSP、`Host` 检查和只读模型与入口无关（REQ-dashboard-005、REQ-dashboard-032、REQ-dashboard-034、REQ-dashboard-056）。页头的第五个 Replay 标签指向 `/replay/`。页面只加载随页面提供的共享/视图文件、字体文件、语言资源和 `favicon.ico`，不从其他地址加载资源，也不执行页面文件之外的脚本；`index.html` 用 `<link rel="icon" href="/favicon.ico">` 链接图标，请求成功，不返回 404（REQ-dashboard-030、REQ-dashboard-034、REQ-dashboard-059）。页面不包含演示专用的数据源/主题开关、原型配置、原型状态栏、样例数据、压测数据或 `devflow.prototype.*` 存储键。

地址参数 `view` 省略或为 `now` 时显示 Now（默认）；`view=work` 显示 Work，`layout` 省略或为 `board` 显示 Board，`layout=plan` 显示 Plan；其他 `view` 值分别为 `audit` 和 `stats`。未知 `view` 回退 Now，未知 `layout` 回退 Board；规范化后只有非默认视图和非默认布局需要写入地址。`project` 写项目全名，表示只看这个项目，例如 `?project=example/app`；不写就显示全部；`project` 在所有视图、第五个 Replay 标签和页头链接之间保持。视图切换和项目切换用 `pushState` 写入浏览器历史，`popstate` 恢复对应视图、布局和项目；刷新页面和保存书签保持当前视图与布局。切换视图或布局不重新请求 `/api/v1/dashboard`，只按当前视图重画或恢复已有模型；切到 Work 的 Board 布局时立即为 busy、已展开或已有详情的 target 请求 TrainView，这是切换视图或布局唯一会发的请求（见“Merge train”）；切换项目按新项目重新请求 `/api/v1/dashboard` 和 observe 数据；切换界面语言只更新页面文字、`html lang` 和 `devflow.dashboard.locale`，不改变地址、查询参数、`view`/`layout`/`project` 或请求。品牌、视图和项目链接写成相对当前页面的地址 `./` 或 `./?<查询参数>`，不写死入口路径。视图切换、项目切换和地址同步的链接都保留第五个 Replay 标签的项目参数（REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-004、REQ-dashboard-005、REQ-dashboard-056、REQ-dashboard-059）。

`body` 的第一个可聚焦元素是跳到主内容的链接 `<a class="skip-link" href="#content" data-focus-key="skip-link">Skip to content</a>`；主内容是 `<main id="content" tabindex="-1">`。跳转链接平时视觉隐藏但仍在可访问树和 Tab 顺序中，获得焦点时显示在页头之上；用键盘激活后地址 hash 为 `#content`，焦点和滚动到主内容，不触发请求。吸顶页头和 `main#content` 带 `scroll-margin-top`，页面滚动到下方时页头状态仍在视口内（REQ-dashboard-032、REQ-dashboard-045、REQ-dashboard-046）。

#### 页头

页头是页面上唯一的 `<header class="topbar">`，使用吸顶定位（`position: sticky; top: 0`）、实色背景和底边，包含品牌链接 `.brand`、项目导航 `#projects`、视图导航 `#views` 和 `.topbar-tools`；品牌链接文字为 `devflow`，指向当前页面的根路径，在所有宽度下都显示。窗口宽于页面宽度上限时，页头的控件排在上限以内，下文说的宽度都指这个宽度，即页头宽度减去左右内边距。页头按以下先后次序适应宽度：一行放得下全部控件时只有一行；放不下时先按下文的规则把项目链接换成下拉框；仍放不下时折行，读取状态、刷新控件组、语言切换和主题切换作为一组折到下一行。任何宽度都允许折行，页头不靠缩小字号、收紧内边距、隐藏短标签或压窄下拉框保持一行；折行后同一行的控件互不重叠，每个控件不小于自己的最小尺寸，页面不横向溢出。读取状态文字的长短不改变页头的行数：页头决定行数时，读取状态那一部分按状态圆点、圆点后 6px 的间距和状态文字与年龄文字的固定保留宽度 120px 计，下拉框按最小宽度计。页面宽于 900px 且整个页头按这样计算排得进一行时，读取状态与视图导航同在一行，占用这一行剩下的宽度，状态文字最宽 40 个字符，放不下的部分以省略号截短，状态圆点不参与截短，始终完整显示；年龄文字只在状态文字已没有宽度时才截短。页面不宽于 900px 或排不进一行时，读取状态、刷新控件组、语言切换和主题切换单独占一行，状态文字显示全文，放不下时折行。截短只发生在显示上，`#status` 的 `title` 和 `role="status"` 区域里始终是完整的状态文字。`#projects` 是 `<nav id="projects" class="projects" aria-label="Projects">`：只登记一个项目且地址未指定 `project` 时显示单项目标签 `<span class="project-only" title="<项目名>">`，文字为该项目名；一个项目都没有登记时显示 `No projects registered`。登记多个项目或已选定项目时，登记项目不超过 4 个且链接放得下（页头这一行留给链接的宽度在扣除 8px 余量后不小于 280px，且排得下全部链接；读取状态按保留宽度计）时保留链接形式，列出 `All projects` 和每个已登记项目一个链接，链接带 `aria-current="page"` 表示当前选择，焦点键为 `project:all` 或 `project:<项目名>`；登记项目超过 4 个、页面宽度不超过 760px 或链接放不下时改成 `<select class="project-select" aria-label="Project" data-key="project-select">`，选项为 `All projects ({n})`（值为空，n 为项目数）和每个已登记项目，当前选择为选中项；下拉框最小宽度 160px，收起时超长的项目名以省略号截短；选择后保留当前视图、写入项目并请求所选项目的数据，焦点键 `project-select`。不再为每个项目重复生成 Replay 链接（REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-033、REQ-dashboard-060）。

`#views` 是 `<nav id="views" class="views" aria-label="Views">`，四个视图链接依次为 `Now`、`Work`、`Audit`、`Stats`，其后是第五个 `Replay` 标签 `<a class="nav-link" href="/replay/" data-key="view:replay">Replay</a>`；选定项目时 `Replay` 的 `href` 为 `/replay/?project=<encodeURIComponent(project)>`，不设置 `aria-current`。当前视图的链接带 `aria-current="page"`；焦点键为 `view:now`、`view:work`、`view:audit`、`view:stats`、`view:replay`。主页面只有这一个名为 Replay 的链接，它是唯一的回放入口。视图标签可以带计数徽标 `.badge`：Now 在有关注项时显示关注项的数量合计（每一项按它的数量，例如 3 条待定事项显示 3，不按种类合并）（`aria-label="<N> attention items"`，有严重项时 `data-tone="critical"`，否则 `data-tone="warn"`）；Work 显示未结束单元数；Audit 在当前异常非零时显示异常数；Stats 不显示徽标。徽标只随数据更新，不影响标签的可访问名称。任何宽度下，相邻两个视图标签的内容之间至少隔开标签字体中一个空格的宽度。点击视图标签委托给页面路由，写入 `view` 参数并调用 `pushState`；Modifier 点击、中键或非主按钮保持浏览器原生行为。有待定事项时，浏览器标签标题为 `(<N>) devflow Dashboard`，其中 N 是过滤后的未解决待定事项条数；没有待定事项时标题为 `devflow Dashboard`（REQ-dashboard-005、REQ-dashboard-033、REQ-dashboard-047、REQ-dashboard-056、REQ-replay-020）。

`.topbar-tools` 位于页头右侧，依次放读取状态、刷新控件组、语言切换和主题切换：

- 读取状态是 `<span id="status" class="status" data-state="loading|ok|paused|no-projects|stale|error|unknown-project|incomplete">`，内部先是 `aria-hidden="true"`、没有文字的 8px 圆点 `.dot`，与其后的状态文字 `.status-text` 相隔 6px。读取或显示失败时按页面上有没有早先读到的内容分成两种读取状态：页面上还显示着早先读到的内容时是 `stale`；已经没有早先的内容可显示时是 `error`，例如首次读取失败，或切换项目后读取失败（切换项目时页面清空上一个项目的内容）。圆点颜色随读取状态变化：读取正常（`ok`）为绿色 `--good`；加载中、已暂停或没有项目（`loading`、`paused`、`no-projects`）为灰色 `--stage-queued`；`stale` 为琥珀色 `--warn`；`error`、项目未登记（`unknown-project`）和页面文件不完整（`incomplete`）为红色 `--critical`。浅色和深色主题都取这四个颜色 token，颜色之外状态文字照常显示。`stale`、`error`、`unknown-project` 和 `incomplete` 时 `#status` 是带圆角边框和底色的胶囊，边框、底色和文字的颜色与圆点一致：`stale` 取琥珀色的 `--warn-line`、`--warn-wash` 和 `--warn-ink`，`error`、`unknown-project` 和 `incomplete` 取红色的 `--critical-line`、`--critical-wash` 和 `--critical-ink`，浅色和深色主题取同样的 token。状态文字只随读取状态变化而更新，每种读取状态的文字如下：`loading` 为 `Loading...`；`ok` 为 `Updated`；`paused` 为 `Paused`；`stale` 和 `error` 按失败的原因写 `Cannot reach the service`（连接失败、应答状态不是 200、不是 `unknown-project` 的 404，或应答不是有效的数据）、`The service did not answer in 10 seconds`（请求 10 秒没有应答而中止）或 `Cannot display data`（数据已经读到，显示失败）；`unknown-project` 为 `Project <名称> is not registered.`，地址没有选定项目时为 `Project is not registered`；`no-projects` 为 `No projects registered`；`incomplete` 为 `The page did not load completely; it will reload automatically`。`#status` 之后是独立的相对年龄文字 `#status-time`（`<dur> ago` 或 stale 时 `content from <dur> ago`，不再重复状态动词，例如 `Updated` 与 `0s ago` 合成一句 `Updated 0s ago`；`title` 为该内容的完整本地时刻）；`loading`、`error`、`unknown-project` 和 `incomplete` 时页面上没有早先读到的内容，年龄文字为空。`#status` 的 `title` 是完整的状态文字。状态文字和年龄文字按当前界面语言显示，完整本地时刻不随语言变。`#status` 的读取状态文字放在 `role="status" aria-live="polite"` 区域中，只在有意义的读取状态变化或错误时重写；每秒更新的年龄文字在非 live 区域，或用 `aria-live="off"`，不每秒改写 `aria-live` 内容。失败时在任意滚动位置仍可见（REQ-dashboard-029、REQ-dashboard-032、REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-059）。
- 刷新控件组是 `<div class="refresh-controls" role="group" aria-label="Refresh controls">`，包含 `#refresh-toggle`（`type="button"`，图标加短标签：自动刷新时为暂停图标和 `Pause`，暂停后为播放图标和 `Resume`；`aria-label` 为完整说法 `Pause refresh` 或 `Resume refresh`；`aria-pressed` 表示当前是否暂停，焦点键 `refresh-toggle`）和 `#refresh-now`（`type="button"`，刷新图标加短标签 `Refresh`，`aria-label` 为 `Refresh now`，焦点键 `refresh-now`）。两个按钮在所有宽度下都显示图标和短标签。暂停/恢复只改本地暂停状态，不产生请求；`Refresh now` 按 REQ-dashboard-004 的请求合并和超时语义手动刷新一次（REQ-dashboard-004、REQ-dashboard-045）。
- 语言切换是 `<span id="language" class="segmented language" role="group" aria-label="Language">`，包含 `EN` 和 `中文` 两个 `type="button"` 的按钮，`data-key="language:en|zh"`、焦点键 `language:en|zh`、`lang` 属性分别为 `en` 和 `zh-CN`，当前语言按钮带 `aria-pressed="true"`。点击后切换当前语言，更新 `<html lang>`（`en` 或 `zh-CN`）和页面自己生成的文字，手动选择写入 `localStorage` 的 `devflow.dashboard.locale`；不改变地址、查询参数、视图和接口，不重置 5 秒刷新周期，不丢失展开、分页位置、筛选、Plan 选择、焦点/滚动、选中文本、打开的 details/表格和回放播放位置。缺省、存储、资源、术语和格式规则见下文“语言切换与本地化”（REQ-dashboard-056、REQ-dashboard-059）。
- 主题切换是 `<span id="theme" class="segmented theme" role="group" aria-label="Theme">`，位于语言切换之后，包含跟随系统、浅色、深色三个 `type="button"` 的图标按钮，`data-theme-choice` 分别为 `system`、`light`、`dark`，焦点键 `theme:system|light|dark`；`aria-label` 和 `title` 为 `Follow system`、`Light`、`Dark`，中文为“跟随系统”“浅色”“深色”，组名为 `Theme`（中文“主题”），当前选择的按钮带 `aria-pressed="true"`。点击后立即换主题并保存，不改地址、不发请求、不重置刷新周期、不丢页面状态；主题的应用和保存规则见“配色”（REQ-dashboard-065）。

页头不提供已变化标记或手动已查看按钮；上次访问时间由 Latest 面板使用本地存储键 `devflow.dashboard.last-seen` 处理，语言选择使用 `devflow.dashboard.locale`，主题选择使用 `devflow.dashboard.theme`，均不带 prototype 前缀，见下文“Latest”和“只读”。

#### 页面共同规则

主页面和回放页面共用页面宽度上限 `--page-max-width`，值为 1600px，定义在 `shared/tokens.css`（REQ-dashboard-066、REQ-replay-039）。页头 `.topbar` 和回放的两条工具栏 `.rp-bar` 的宽度不变，仍横贯窗口，底色和底边随之横贯；它们的左右内边距取自定义属性 `--page-band-padding`，值为 `max(24px, calc((100% - var(--page-max-width)) / 2 + 24px))`，百分数在用到它的元素上解析，窗口不宽于上限时是原来的 24px，宽于上限时内容落在上限以内。`main` 的最大宽度取 `--page-max-width`，左右外边距自动，内边距仍是 24px，所以它的内容与页面带的内容左右对齐，上限以外只露 `--page`；回放的 `body.rp main` 是纵向 flex 的子项，左右外边距自动时不再拉伸，另设 `width: 100%`。页头和工具栏不整体限宽，因为它们不是卡片：按[配色](#配色)的账本取意，`--surface` 是承载有边框和圆角卡片的白页，页头的白底和底边是横贯账页的一条线，整体截在上限处，页头就成了悬在页面上方、两侧没有边框的白条。窄屏断点里的 12px 内边距照旧，跳到主内容的链接仍在窗口左上角。取值依据：Work Board 出现 Other 列时是最宽的固定版式，各列至少 230px，列间 16px，看板内边距 4px，加面板左右内边距 14px 和边框 1px、`main` 左右内边距 24px，共 1546px，其他版式更窄，取整到 1600px；Plan 的步骤列超出时仍在 Plan 内部横向滚动，不由上限保证。

单项目上下文定义为 `project` 参数非空，或已登记项目数为 1。单项目上下文中，同项目条目的页面生成 issue 文案写 `#N`；多项目视图写 `repo#N`（不带 owner）。项目徽章 `.project` 只给没有编号可以带出项目的条目，即 Needs you 的待定事项、Now 与 Audit 的异常分组，以及 Audit 的决策，并且只在多项目视图里显示；单元和任务的 issue 编号已写明项目，四个视图里都不另加项目徽章；跨项目目标是其他项目的依赖或等待对象时保留仓库名 `repo#N`，仓库名超过 9 个字符时截短到 9 个字符并带省略号，完整 `owner/repo#N` 保留在链接 `aria-label` 或文本引用 `title` 中；不解析自由文本，`issueHref` 的链接地址、`target="_blank"` 和 `rel="noopener"` 不变；内部键（`unit:<project>:<id>`、`task:<project>:<id>`、`decision:<project>:<id>`、`train:<project>:<target>` 等）不变。标题最多两行，会话名、target 名和项目名超长时截短，缘由和说明等自由文本允许任意位置断行（REQ-dashboard-002、REQ-dashboard-003、REQ-dashboard-060）。

页面显示条目、合并段或检查请求时，有外部编号（issue 号、PR 号）的写外部编号并链到外部；只有内部编号的写成种类加编号，按当前语言显示：单元 12、任务 5、工作项 3、合并段 67、待定事项 3，英文写 `unit 12`、`task 5`、`work item 3`、`segment 67`，不写裸 `#N`。`#N` 只表示 issue，检查请求写 `PR #N`。`issueLabel` 和 `ref()` 在条目没有 issue 时按这条回落：种类是 `task`、`unit`、`work-item` 时写上述译名加编号，缺种类写“条目 12”（`item 12`），编号也缺写“条目”（`item`），服务给出其他非空种类时照原文写 `<kind> <id>`，不查消息目录（REQ-dashboard-003）。

所有时刻按 RFC 3339 解析。页面主显相对时长，从接口的 `now` 算起；相对时间和时长按当前界面语言格式化（例如 `18m ago` ↔ `18 分钟前`，`1h 20m` ↔ `1 小时 20 分`）；完整时刻按浏览器本地时区和当时的时区偏移格式化，写成 `YYYY-MM-DD HH:MM:SS UTC±HH:MM`，放在 `time` 的 `title` 悬停提示和明细/展开字段中，不随语言变；`time[datetime]` 保留机器可读的 RFC 3339 值。页头状态时间、Latest 的完整时刻、决策、会话、Merge train 的 observed 和 landing 时刻以及其他绝对时刻都遵循同一规则，不照抄服务器本地时间的文字（REQ-dashboard-029、REQ-dashboard-059）。

可展开内容使用原生按钮或 `<details>`，带稳定的 `data-focus-key`、`data-render-key` 或 `data-key`，以及正确的 `aria-expanded`、`aria-controls`、`aria-pressed`。展开/收起支持键盘 Enter、Space 和指针操作；点击行内链接不触发展开。每个可交互元素有唯一的 `data-focus-key`，内部横向滚动容器带 `data-scroll-key`（例如 `board`、`plan:<first unit key>`、`convergence`、`stats-projects`）。单元行和表格行允许 38px 视觉高度（`.urow-line` 的 `min-height: 38px`），不提供独立详情按钮；点击整行或行首的 24×24 CSS px 以上有效命中区内的箭头按钮展开，焦点轮廓清晰。`Returned` 和 `Unboarded` 状态胶囊显示警示样式并带图标和文字；进度条旁必须有与 `aria-label` 分解一致的可见文字明细（没有单元时 `No units`），不靠颜色单独表达。各列表的分页控件使用统一分页组件（例如 `Show {n} more` 和 `{n} not shown`，随语言显示），控件带稳定的 `data-focus-key`、`data-key`，展开页码保存在页面内存状态里，跨自动刷新、失败回滚和语言切换保持；用键盘（Enter 或 Space）触发分页控件后，焦点落在新出现的第一行的第一个可见控件上，这一行没有控件时聚焦行本身，指针点击不移动焦点（REQ-dashboard-025、REQ-dashboard-040、REQ-dashboard-046、REQ-dashboard-060）。

来自会话、observe 和外部系统的文字分两类。会话写进账的文字（范围见“数据接口”的 `*_html` 字段）以服务渲染好的 HTML 为准，只经 `shared/ui.js` 导出的插入 HTML 的辅助放进页面；其余文字，包括条目标题、`blocked[].text`、更正记录的 `before`、服务写的异常和原因说明、回放时间线的悬停提示、Merge train 的项目、target、标签、错误说明、TrainView 字段和搁置变化的错误文字，一律用文本节点或 `textContent` 插入，不解释成 HTML；动态尺寸和颜色变量通过 CSSOM 自定义属性写入，不使用内联脚本或内联样式属性；页面不在浏览器里解析显示文字来推导分类、批次、依赖步数或历史，唯一的例外是 Merge train 标签逐字为 `#<正整数>` 时按项目名拼成 issue 链接（REQ-dashboard-050），其他标签仍作为文字插入。`blocker.reason` 为 `predecessor_not_landed` 时，`blocker.detail` 按 design-train 的约定是前序合并段 id，页面据此在同一 TrainView 的 `segments[]` 里找前序段，这是读约定字段，不是解析自由文本。页面自己生成的文字按当前语言通过显式消息键显示；账上内容和服务返回的错误说明按原文显示，不查消息目录，也不因为文字与某条消息相同就翻译（REQ-dashboard-034、REQ-dashboard-051、REQ-dashboard-059）。

插入服务渲染的 HTML 的约定如下（REQ-dashboard-034）。

- 辅助：`shared/ui.js` 导出一个辅助，参数是服务给的 HTML 和对应的源文字，返回可以直接放进 `h()` 的节点。HTML 是字符串时，用 `template` 元素解析（不执行脚本、不加载资源），逐个节点重建：只重建 `p`、`br`、`ul`、`ol`、`li`、`blockquote`、`pre`、`code`、`strong`、`em` 和 `a`，属性只留 `ol` 的整数 `start` 和 `a` 的 `href`（`http://` 或 `https://` 开头），`a` 另加 `target="_blank"` 和 `rel="noopener"`，与 `ref()` 的外链一致；其他元素只留它的文字。HTML 不是字符串（字段缺失）时退回 `raw(源文字)`。`raw()`、`h()` 和属性处理的行为不变。
- 唯一性：`web/` 下只有 `shared/ui.js` 的这个辅助写 `innerHTML`。一个不起浏览器的 Go 测试遍历嵌入的 `web/` 下全部 `.js`，查 `innerHTML`、`outerHTML`、`insertAdjacentHTML`、`DOMParser`、`createContextualFragment`、`document.write`、`setHTMLUnsafe` 和 `parseHTMLUnsafe`，只放行 `shared/ui.js` 里恰好一处 `innerHTML`。
- 占位符：消息里带 `{what}: {reason}` 这类占位的整句，需要把会话文字放进节点时，用 `shared/ui.js` 导出的 `messageWithSlot` 把消息按占位符拆开，译文不变，占位处放节点。
- 样式：`shared/components.css` 有富文本容器的三种样式，块容器（段落间距、列表符号和缩进、嵌套列表、引用块左边线、`pre` 横向滚动）、行内容器（只给 `code` 和 `a`）和摘要容器（段落、列表、引用按行内排，配合两行截断）。`code` 和 `pre` 用 `--font-mono` 和 `--surface-2`，边线用 `--line` 和 `--line-strong`，引用块文字用 `--ink-2`，链接用 `--accent`，字号继承；不新造颜色 token，不写死色值，不写全局 `code`、`ul` 规则。
- 截断：摘要里显示的会话文字不按字数截断，由样式截成两行，`title` 仍是源文字；Needs you 折叠的一行、Latest 的问题、Audit 的选择、异常说明批次和异常原因、回放经过里的条目属此类。

#### Now

Now 是默认视图。`main[data-view="now"]` 从上到下依次渲染：

1. 状态横幅 `<section class="banner" data-tone="good|warn|critical" aria-label="Attention">`。
   - 没有关注项时，`data-tone="good"`，显示勾图标、`<strong>Nothing needs you</strong>` 和 `.banner-note`；note 按 `In progress`、`In review`、`Ready to land` 的次序列出非零阶段计数，例如 `2 in progress · 1 in review · 1 ready to land`；三项都为零时写 `no unit is moving`；存在已落地条目时在计数之后追加 `, last landing <相对时间>`（中文 `，最近一次落地 <相对时间>`，分隔符是横幅说明专用的消息，阶段计数之间仍是 ` · `）。关注项定义、判定次序和点击行为见下文“状态横幅、关注项和流转条”（REQ-dashboard-047）。
   - 有关注项时，`data-tone` 为 `critical`（存在严重项）或 `warn`；标题为 `Waiting for you`（有待定事项）或 `Worth a look`；`.banner-chips` 中每项是 `<button type="button" class="chip" data-tone="critical|warn" data-key="attention:<key>">`，可访问名称即可见标签；点击或键盘 Enter 跳到对应视图/面板并聚焦目标，不新增请求、不改查询参数、过滤条件、hash 或存储，也不折叠其他内容；切换到其他视图时写入 `view` 参数并新增历史记录（可后退），同视图保持地址不变。
2. Needs you，仅当过滤后的 `waiting[]` 非空时出现；`<section class="panel panel-needs" id="needs">`，`h2` 为 `Needs you` 和条数 `.count`，aside 为 `Answer in any session and quote the pending ID; the session records your decision.`；最久等待的 3 条全文显示，其余每条一行可展开，按每页 10 条分页（分页键 `needs`），见下文“Needs you”；没有待定事项时不渲染本面板，也不显示空文案（REQ-dashboard-006、REQ-dashboard-060）。
3. 流转条 `<section class="flow" aria-label="Unit flow">`，五格按钮 `.flow-cell[data-stage][data-key="flow:<stage>"][data-empty]`，格间用 `aria-hidden="true"` 的 `.flow-arrow` 线段连接；前四格依次为 `Queued`、`In progress`、`In review`、`Ready to land`，第五格为 `Landed today`（`.flow-count` 写近 1 天落地的单元数，`.flow-note` 写近 1 小时和近 8 小时的单元数）。每格有 `.flow-label`（含圆点）、`.flow-count` 和 `.flow-note`；点击任一格切换到 Work Board，不新增数据请求（REQ-dashboard-047）。
4. 两栏用两个独立纵向排列的 `.block-group[data-block-group="main|side"]`：左栏依次是 In flight（`#flight`）、Tasks（`#tasks`）、Up next（`#queue`）；右栏依次是 Merge train 摘要（`#trains`）、Agent anomalies 简表（`#anomalies-now`，始终显示）、Latest（`#activity`）、Sessions（`#sessions`）。左右两栏各自向下排列，互不按行对齐；窄屏分为一列时先左栏后右栏。每个面板是 `<section class="panel" id="...">`，`<header class="panel-head">` 中有 `h2`（可带 `.count`）和可选的 `.panel-aside`，正文为空时显示对应空状态；各列表先显示固定首屏条数，其余按统一分页组件展开（REQ-dashboard-057、REQ-dashboard-060）。

#### Work

Work 的 Board 布局有两块面板：上方是整宽的 Merge train 面板 `<section class="panel" id="trains">`（内容见下文“Merge train”），下方是 Board 面板 `<section class="panel panel-wide" id="work">`；Plan 布局只有 `<section class="panel panel-wide" id="work">` 一块面板。工作面板的标题为 `Board` 或 `Plan`。`panel-head` 的 aside 显示 `<N> open unit(s) · <M> open task(s)` 和布局切换控件 `<span class="segmented" role="group" aria-label="Work layout">`，内含 `Board`、`Plan` 两个按钮 `.seg[type="button"][aria-pressed][data-key="work-mode:board|plan"]`。Board 布局的 aside 在布局切换旁另有 Done 列的天数选择：`.segmented[role="group"]`，可访问名称写明它限定的是 Done 列的范围，按钮 `.seg[type="button"][aria-pressed][data-key="done-days:1|3|7"]`，文字 `1 day`、`3 days`、`7 days`（中文“N 天”），默认 1 天；Plan 布局不显示该选择。点击布局切换写入地址并调用 `pushState`（Plan 写 `view=work&layout=plan`，Board 写 `view=work` 或省略 `layout`），不重新请求 `/api/v1/dashboard`；刷新和书签保持布局（REQ-dashboard-005、REQ-dashboard-056）。Board 布局渲染 `.board[data-scroll="board"]` 和五个固定列，有未知状态时追加 `Other` 列；每列先显示 8 张卡片、其余每页 24 张分页。Plan 布局在面板内先显示提示 `.plan-hint`，文字固定为 `Each step can start once the step before it is done. Select a unit to trace what it waits for and what waits for it. Steps count unmet dependencies only.`，再按任务分组渲染 `.plan` 和 `.plan-grid[data-scroll="plan:<first unit key>"]`；任务先显示 10 个、缺省只展开一个，每个步骤列先显示 10 个、其余每页 20 个。Board 和 Plan 的列、卡片、节点、明细和空状态见下文“Work Board 和 Plan”（REQ-dashboard-024、REQ-dashboard-026、REQ-dashboard-027、REQ-dashboard-043、REQ-dashboard-058、REQ-dashboard-060）。

#### Audit

Audit 视图是 `.columns.columns-even`，左栏 `.column-main` 放 Decisions（`<section class="panel" id="decisions">`），右栏 `.column-side` 放 Agent anomalies（`<section class="panel" id="anomalies">`）。Decisions 面板标题 `Decisions`，aside 依次是天数选择 `.segmented[role="group"]`（按钮 `.seg[type="button"][aria-pressed][data-key="decision-days:1|3|7"]`，文字 `1 day`、`3 days`、`7 days`，默认 1 天）和可选择过滤的 `.segmented[role="group"][aria-label="Decision category"]`；筛选项依次为 `All`、`User`、`Agent`、`Dismissals`，带计数 `.count`、`aria-pressed` 和 `data-key="decision-filter:all|user|agent|anomaly_dismissal"`。存在更正过的决策时 aside 还显示 `N corrected` 标签，位于天数选择之前。天数选择和筛选只切换显示，不重新请求、不修改地址、不写存储。面板内按用户决策、Agent 决策、异常说明决策的顺序显示分组；groups、batches、rows、details 和空文案见下文“Decisions”（REQ-dashboard-015、REQ-dashboard-019）。

Agent anomalies 面板标题 `Agent anomalies`，显示当前异常数 `.count`，aside 为 `handled by agent sessions, not by you`，正文不设说明段。若有 `shelved_changes[]`，正文先显示搁置变化块；之后依次是当前异常分组 `Active now`、`Convergence`、`Top dismiss reasons` 和 `Rule improvement signals` 小节，四个小节始终列出：没有当前异常时 Active now 显示 `No active anomalies.`；缺少或畸形 `anomaly_summary` 时 Convergence 显示 `No anomaly history.`，不报错；没有原因和信号时分别显示 `None` 和 `No repeated dismissal signal.`。分组、卡片字段、合并、收敛窗口切换、原因列表和信号见下文“Agent anomalies”（REQ-dashboard-012、REQ-dashboard-042、REQ-dashboard-055）。

#### Stats

Stats 视图按 `stats[]` 决定显示方式：没有 `stats[]` 时显示 `No statistics yet.`；只有一个项目时直接显示该项目的 `section.stats-project`；有多个项目时先显示项目对比表 `section.panel#stats-projects`，再在下方显示当前选中项目的 `section.stats-project`。项目对比表标题 `Projects` 带项目数 `.count`，aside 为 `select a project to see its details`，面板头在多个项目时放窗口选择控件（见下文“Stats 视图”）；表格在 `div.table-scroll.compare-scroll[data-scroll-key="stats-projects"]` 内，列为 `Project`、`Units finished`、`Returns`、`CI duration`、`Token usage`。每个项目一行，按 `stats[]` 顺序：项目名是 `button.compare-pick[type="button"][aria-pressed][data-key="stats-project:<project>"]`，默认选中 `stats[]` 第一个项目，选中行带 `data-current="true"`；`Units finished` 写 `units_landed + units_completed`，`Returns` 写退回次数，`CI duration` 写中位时长（`ci.count` 为 0 写 `None`，缺失写 `Unavailable`），`Token usage` 写这个项目全部会话的 token 用量（按 agent 归属、主会话和没有归属的 subagent 三类合计）的紧凑值（缺失写 `Unavailable`）；`Units finished`、`Returns`、`Token usage` 在 7 天和 30 天窗口下各带按天走势线 `.spark[role="img"]`（`Units finished per day`、`Returns per day`、`Tokens per day`，`Tokens per day` 是三类合计的每日值），1 天窗口只写数值，`CI duration` 在对比表里只写文字值。选择另一行只切换显示的项目，不请求、不改地址、不写存储；选中项目在刷新、失败回滚和语言切换后保持（REQ-dashboard-041、REQ-dashboard-060）。

选中项目（单项目时即该项目）内部从上到下为：

1. 项目头部 `.stats-head`：多项目对比表选中的项目显示项目标题 `h2`，单项目上下文省略重复项目名；窗口文字 `.stats-window`（`Window: <first> to <last> (last <n> local calendar days)`，1 天写 `Window: <first> (today, local calendar day)`，无日期桶时写 `Last <n> local calendar days`，1 天写 `Today (local calendar day)`），只有一个项目时窗口选择控件也在这里，以及默认收起的 `<details class="method">`，摘要固定为 `How these numbers are counted`，正文为五段口径说明（见下文“Stats 视图”）。
2. 六个关键数字 `.kpis`，依次为 `Units finished`、`Work items completed`、`Tasks completed`、`Returns`、`CI duration`、`Token usage`，每张卡片 `.kpi` 有 `.kpi-label`、`.kpi-value`、`.kpi-note` 和可选的按天走势线 `.spark`（`role="img"`，`aria-label="<指标> per day"`，7 天和 30 天画，1 天不画）。`Token usage` 写项目全部会话的 token 用量，即按 agent 归属、主会话和没有归属的 subagent 三类之和。字段缺失写 `Unavailable`，零值显示 0；`ci` 对象存在但没有记录写 `None` 和 `No merge train checks in this window`（REQ-dashboard-013、REQ-dashboard-023、REQ-dashboard-041）。
3. 两栏 `.columns.columns-even`：左栏 Cycle time 面板，右栏依次 Flow and quality、Token usage、Reported content 面板。Cycle time 按 Unit、Work item、Task 分组，每个完整转移一行、可展开按日折线图和数据表；Flow and quality 是五张按日柱图（`Units landed`、`Units completed`、`Work items completed`、`Tasks completed`、`Returns`）和有 CI 记录时的 CI 折线图；Token usage 是项目全部会话 token 用量（三类合计）的构成明细行、按日总量折线和四类排名条，折线图、四类排名条和 Data table 都覆盖三类合计；Reported content 是四个数值卡片，不含任何图表、SVG 或 canvas（REQ-dashboard-018、REQ-dashboard-041）。
4. Stats 内容不分整页折叠，不新增统计请求；刷新和语言切换保持选中的对比表项目、口径说明、阶段行和 `Data table` 等状态（REQ-dashboard-041、REQ-dashboard-044、REQ-dashboard-059）。

所有图表的 DOM、Data table、日期范围、键盘读数和空/缺失文案见下文“Stats 视图”。

### 数据接口

`GET /api/v1/dashboard`，参数 `project` 可以不写，写了没有登记的项目返回 `unknown-project`。它不需要会话标识，也不导出为 MCP 工具。应答带 `Cache-Control: no-store`，顶层字段如下：

| 字段 | 内容 |
|---|---|
| `now` | 读取的时刻，网页用它计算“多久了” |
| `projects[]` | 全部已登记项目的名字，用于切换，不受 `project` 影响 |
| `waiting[]` | 等人处理的待定事项，显示在 Now 的 Needs you |
| `active` | 正在进行，`{tasks[], units[]}` |
| `anomalies[]` | 当前的异常，简表显示在 Now 的 Agent anomalies，完整面板显示在 Audit 的 Agent anomalies |
| `stats[]` | 统计，每个项目一项，原有字段是 30 天窗口，末尾追加 `outcomes` 和 `windows` |
| `stats[].windows` | 总是出现，放在 `stats[]` 每项的最后；键恰好是 `1d` 和 `7d`，30 天窗口是 `stats[]` 的原有字段，不在这里重复。每个值恰好有 `phases`、`returned`、`ci`、`tokens`、`reported_content`、`outcomes` 六个字段，结构、类型和计算规则与 `stats[]` 的同名字段相同（`tokens` 同 `stats[].tokens`，含 `attribution` 对象），窗口换成 1 天或 7 天；`returned.trend`、`tokens.trend`、`outcomes.trend` 分别固定 1 个和 7 个本机日期桶，数组为空时是 `[]`。见下面“Stats 视图”一节（REQ-dashboard-041） |
| `finished[]` | 最近 7 天完成，用于 Work Board 的 Done 列（页面按所选天数过滤）和 Now 的 Latest、流转条（不受 Done 列天数选择影响） |
| `decisions[]` | 最近 7 天的决策，显示在 Audit 的 Decisions（页面按所选天数过滤）和 Now 的 Latest 中的用户/Agent 决策 |
| `sessions[]` | 会话，显示在 Now 的 Sessions |
| `anomaly_summary` | 异常历史汇总和规则改进信号，见下文（REQ-dashboard-042） |
| `shelved_changes[]` | 可选；认不出项目的[搁置](../../glossary.md)的变化，显示在 Audit 的 Agent anomalies，见下文（REQ-dashboard-055）；缺失时页面省略该部分 |

条目写成 `{id, kind, title, issue, status}`，会话写当前的名字，时间是 RFC 3339。每一项都带 `project`，全部项目放在一页时能看出属于哪个。`GET /api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 每一项原有字段的名称、类型、顺序和含义不变。

`GET /api/v1/dashboard` 保留原有字段和含义，并提供下列结构化字段；这些字段在现有实现中总是出现，数组为空时是 `[]`，对象为空时是 `null`：

| 字段 | 内容 |
|---|---|
| `active.tasks[].total_units` | 这个任务下全部单元的数量，包括已落地、已完成和撤回的单元 |
| `active.tasks[].landed_units` | 这些单元中状态是 `Landed` 的数量，与 `summary` 的已落地数含义相同 |
| `active.tasks[].all_units` | 任务的全部单元，每项写法与 `active.tasks[].units[]` 的单元项相同，按项目名和条目编号排列；已结束的单元 `blocked` 和 `waits` 为空，其他字段照常给出。`active.tasks[].units` 仍只含未结束的单元 |
| `finished[].task` | 已完成单元所属的任务，任务已经结束也能给出；条目本身不是单元或没有上级时为 `null` |
| `active.tasks[].units[].blocked[].item`、`active.units[].blocked[].item` | `kind` 是 `dependency` 时是未满足依赖的目标条目；`kind` 是 `pending` 时是 `null`。原来的 `kind` 和 `text` 不变 |
| `active.tasks[].units[].blocked[].until`、`active.tasks[].all_units[].blocked[].until`、`active.units[].blocked[].until` | `kind` 是 `dependency` 时是依赖要等到的事件，取值 `started`、`submitted`、`approved`、`boarded`、`landed`、`completed`；`kind` 是 `pending` 时是 `null`；字段总是出现 |
| `active.tasks[].units[].waits[]`、`active.tasks[].all_units[].waits[]`、`active.units[].waits[]`、`sessions[].waits[]` 的 `host_load1`、`host_cpus`、`host_mem_available_ratio` | 登记 `load` 等待时量到的 1 分钟平均负载、在线的逻辑 CPU 数和可用内存占总内存的比例，负载保留两位小数，比例保留三位小数，与 `ledger.show` 的 `waits[]` 相同；三个字段总是出现，只有 `load` 等待而且登记时取样成功的才有值，其他种类、既有记录和取样失败的三个都是 `null`，三个同时有值或者同时为 `null`（REQ-ledger-106） |
| `stats[].phases[]` | 原有 `kind`、`from`、`from_label`、`median_seconds`、`count` 和 `trend` 保留字段名和类型，统计口径改为下面“Stats 视图”一节（REQ-dashboard-013、REQ-dashboard-041）；另加 `name`（完整的 `from..to` 转移名，例如 `started..submitted`）、`to`（目的状态）和 `to_label`（目的状态的显示名）；`from` 仍是出发状态 |
| `stats[].outcomes` | 本机最近 30 个日历日内结束的条目数量（30 天窗口，原有字段都是 30 天窗口），固定包含 `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和 30 个本机日期桶的 `trend[]`；只计窗口内已结束且状态匹配的条目，撤回和未结束的不计，四个总数等于 `trend[]` 对应字段之和；`trend[]` 的日期与 `returned.trend`、`tokens.trend` 相同，零值写 0；旧服务端响应缺少这个对象时页面写 `Unavailable`。见下面“Stats 视图”一节（REQ-dashboard-041） |
| `stats[].tokens.attribution`、`stats[].windows.*.tokens.attribution` | 项目全部会话 token 用量的三类构成，放在 `cache_creation` 之后、`trend` 之前，固定含 `attributed`、`main_sessions`、`unlinked_subagents` 三个整数字段，分别是这个窗口内按 agent 归属、主会话（调度开销）和没有归属的 subagent 的 token 合计；三个字段之和等于 `tokens.sum`，原有 `sum`、`input`、`output`、`cache_read`、`cache_creation` 和 `trend[]` 改为三类的合计，字段名和类型不变；对象总是出现，没有数据时三个字段都是 0；旧服务的应答缺少这个对象或三个字段不全时页面在构成明细处写 `Unavailable`，不把它当成 0。见下面“Stats 视图”一节（REQ-dashboard-023、REQ-dashboard-041） |
| `decisions[].category` | 决策分类，只能是 `user`、`agent` 或 `anomaly_dismissal`：`source` 是用户时为 `user`，否则被本轮历史异常引用的决策为 `anomaly_dismissal`，其余为 `agent`；不解析显示文字（REQ-dashboard-042） |
| `decisions[].dismiss_anomaly_ids` | 该决策说明原因的全部历史异常 ID，去重升序；没有时是 `[]`（REQ-dashboard-042） |
| `anomaly_summary` | 异常历史汇总，见下文“异常历史汇总” |
| `sessions[].last_queried_at` | 可选；这个会话在 notify 里的 `queried_at`，一般就是最近一次以这个会话的身份调用 `notify.events` 的时间；应答分页时的取法和只增不减的规则见 [notify](design-notify.md#核心数据结构)；从未调用时为 `null`；不按 `project` 参数过滤（REQ-dashboard-053） |
| `sessions[].wake` | 可选；这个会话的[唤醒](../../glossary.md)状态，只能是 `subscription`、`peers`、`ineffective`、`none` 之一，按这个次序取第一个成立的：会话有[有效的订阅](../../glossary.md)的是 `subscription`；`peers` 和 `ineffective` 都以服务启用 peers（[REF-peers](../../references.md)）为前提，会话保存的 peers 地址有效、服务已经登记到 Broker、peers 唤醒没有判为失效的是 `peers`；地址有效，而服务没有登记到 Broker 或者 peers 唤醒判为失效的是 `ineffective`；其余是 `none`：没有有效订阅且没有地址的会话、没有有效订阅且地址失效的会话，以及没有有效订阅且没有装配 peers 的会话（有有效订阅的仍为 `subscription`），不论有没有保存地址，这些会话没有[唤醒通道](../../glossary.md)。订阅判为失效、全部关闭或标识被接替之后，会话按 peers 的情况取 `peers`、`ineffective` 或 `none`（REQ-dashboard-053） |
| `sessions[].unread` | 这个会话的[未读](../../glossary.md)条数，已按保留期删除的通知不算；只有名字没有会话记录的卡片为 0；不按 `project` 参数过滤（REQ-dashboard-061） |
| `sessions[].oldest_unread_at` | 未读通知里最早的保存时刻（通知的 `created_at`，不是事情发生的 `at`），RFC 3339；没有未读时为 `null`；不按 `project` 参数过滤（REQ-dashboard-061） |
| `sessions[].offline_since` | 服务把这个会话标为[离线](../../glossary.md)的时刻，RFC 3339，按 `clock.Local` 格式化；运行中的会话为 `null`；不按 `project` 参数过滤（REQ-dashboard-064） |
| `sessions[].last_call_at` | 这个会话最近一次成功调用 devflow 工具的时刻，RFC 3339，按 `clock.Local` 格式化；升级前登记、时刻不知道的记录为 `null`；不按 `project` 参数过滤（REQ-dashboard-064） |
| `sessions[].oldest_unoffered_at` | [未交出](../../glossary.md)通知里最早的保存时刻，RFC 3339；没有未交出时为 `null`；不按 `project` 参数过滤，用于需要关注的会话的条件（REQ-dashboard-062） |
| `shelved_changes[]` | 可选；notify 搁置表里认不出项目的变化，每项 `{source, sequence, failures, last_error, first_failed_at, last_failed_at}`，即来源、序号、失败次数、最近一次的错误、首次和最近一次失败的时间，按 `source`、`sequence` 升序；它们不属于任何项目，不受 `project` 参数影响；没有时是 `[]`（REQ-dashboard-055） |

会话写进账的文字字段各有一个渲染好的 HTML 兄弟字段，名称是原 JSON 名加 `_html`；`options` 对应 `options_html`，与 `options` 等长、同序。渲染由 `internal/mdtext` 的 `RenderBlock`（块级字段）和 `RenderInline`（行内字段）完成，字段分类见 [ledger](design-ledger.md) 的“账上文字的格式”。原字段的名称、类型、顺序和含义不变；原字段可以为 `null` 的，`*_html` 同样为 `null`，其余总是出现，源文字为空时是空串，`options_html` 没有选项时是 `[]`（REQ-dashboard-039）。

| 位置 | 新增字段 |
|---|---|
| `waiting[]` | `question_html`、`context_html`、`options_html`、`recommendation_html` |
| `decisions[]` | `question_html`、`options_html`、`choice_html`、`reason_html`、`undo_html` |
| 等待（`active.tasks[]`、`active.units[]` 的 `waits[]` 和 `sessions[].waits[]`） | `reason_html` |
| `anomaly_summary.windows.*.top_dismiss_reasons[]`、`improvement_signals[]` | `reason_html` |
| `anomaly_summary.windows.*.active_details[]` | `related_dismiss_reason_html`、`improvement_reason_html` |

条目标题、`blocked[]` 的文字和服务写的说明文字不加 HTML 字段。

`sessions[].unread`、`oldest_unread_at` 和 `oldest_unoffered_at` 是新增的后端字段，在应答的每个 `sessions[]` 元素里总是出现，页面按必有字段读取，不列进下面的可选字段清单，也没有缺失时的显示规则；它们由 notify 的 `ReadStates(tx)` 在请求的只读事务里从 notify 自己的表算出，与数据接口的其余内容是同一时刻的；只有名字没有会话记录的卡片取 0 和 `null`。

除上面的三个新增会话字段和 `*_html` 字段外，`GET /api/v1/dashboard` 不因四视图新增字段。`shelved_changes[]`、`sessions[].last_queried_at` 和 `sessions[].wake` 在页面中一律按**可选字段**处理：字段存在时按上面的字段语义和文案显示；字段缺失时省略对应元素和文案，不当作错误、不阻塞其他字段和其他面板，也不显示空标签。测试覆盖“存在”和“缺失”两种输入。`last_queried_at`、`wake` 和 `shelved_changes[]` 在请求的只读事务里经 notify 的 `ReadStates(tx)` 和 `Shelved(tx)` 读取，`wake` 是 notify 内存里的状态，是调用时刻的值，不随事务固定；字段缺失时页面只按上面的可选规则省略。

原有字段不重命名、不删除，旧页面忽略新增字段也能照常显示；`stats[]` 只在末尾追加 `outcomes` 和 `windows`，原有字段以及 `outcomes` 都是 30 天窗口，CI、token 和自报内容与 30 天窗口一致；`tokens` 加了 `attribution` 对象，原有 token 字段改为按 agent 归属、主会话和没有归属的 subagent 三类的合计，字段名、类型和顺序不变，忽略新对象的旧页面照常显示；`windows` 给出 1 天和 7 天窗口（REQ-dashboard-023、REQ-dashboard-041）。任务计数、进度条、已完成条目的任务标记和依赖目标的 issue 链接都取自这些字段，不从 `summary` 或 `blocked[].text` 里解析（REQ-dashboard-031）。

#### 异常历史汇总

`anomaly_summary` 总是出现，没有项目或没有异常时为全零对象、数组为 `[]`。读取时对查询范围内的每个项目在同一个只读事务里调用一次 `reconcile.History(tx, project, now-30*24h, now+1ns)`；`to` 多留 1 纳秒以包含恰好等于 `now` 提出的异常；没有项目时不调用。`windows` 有 `1d`、`7d`、`30d` 三个键，值的结构相同；1 天窗口起点为 `now-24h`，7 天窗口起点为 `now-7*24h`，30 天窗口起点为 `now-30*24h`，窗口上界包含 `now`，起点上恰好等于起点的记录计入。字段如下（示例）：

```json
{
  "anomaly_summary": {
    "active": 1,
    "windows": {
      "1d": {
        "raised": 1,
        "cleared": 0,
        "dismissed": 0,
        "recurring": 0,
        "by_kind": [
          {"kind": "issue-unrecorded", "raised": 1, "cleared": 0, "dismissed": 0, "recurring": 0}
        ],
        "top_dismiss_reasons": []
      },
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
- 所有新增数组空时为 `[]`，对象和字符串字段始终出现；`/api/v1/replay` 不新增这些结构化字段，只有“回放的数据接口”列出的 `*_html` 字段；分类和汇总不使用问题、理由、选择等显示文字，也不解析异常说明里的编号（REQ-dashboard-042）。

Needs you 与 Agent anomalies 的分开在前端完成，决策分类、异常说明批次和异常收敛汇总读取接口的 `decisions[].category`、`decisions[].dismiss_anomaly_ids` 和 `anomaly_summary`；页面不重新解析说明文字，也不请求新接口。`/api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 每一项原有字段的名称、类型、顺序和含义不变，`/api/v1/replay` 原有字段不变，新增字段只增不改（REQ-dashboard-039、REQ-dashboard-042）。`anomalies[]` 仍由 `reconcile.Current` 提供，只包含已提出、未说明原因、未清除的当前异常；已说明或用 `reconcile.dismiss` 消除的异常明细不在主页面，其历史和汇总来自 `anomaly_summary`，完整经过在回放页面里。Statistics 改版不改变 `/api/v1/stats`、接口的顶层字段、路由、CSP、`Host` 检查和只读模型；接口原有字段与旧页面兼容见 REQ-dashboard-039，统计口径见 REQ-dashboard-041。

这份数据只供网页使用，字段随网页一起改变，不对其他程序保证稳定。同一仓库里的 devflow-sessions 也读其中几个字段：[sessions-skill](design-sessions-skill.md) 的 `ds.py` 读 `projects[]` 和 `sessions[].name`，[看护会话](../../glossary.md)读 `sessions[].no_telemetry_received`；改这几个字段的名字、类型或含义时，同时修改 devflow-sessions。

Merge train 摘要和面板不从 `/api/v1/dashboard` 读取合并列车数据，不为 `GET /api/v1/dashboard` 新增 train 字段，也不改变它的参数、计算和路由；`GET /api/v1/replay` 也不因 Merge train 改变。浏览器在 Now 的 Merge train 摘要和 Work 的 Merge train 面板里直接调用 observe 的同源只读 HTTP API，dashboard 服务端不新增聚合接口或路由（REQ-dashboard-051、REQ-dashboard-052）。


#### Merge train 面板使用的 observe 接口

observe 接口是公开的只读 `GET` 接口，不需要会话标识，与网页同源；成功响应带 `X-Devflow-Observe-Schema: devflow.observe/v1`、`Cache-Control: no-store` 和 JSON 内容类型，错误响应是 apperr 的 problem JSON，`type` 使用 `urn:devflow:*`，`detail` 是错误说明。Merge train 摘要和面板只调用以下三个接口，不调用 changes 长轮询或 metrics；摘要只调用 fleet 和 report，TrainView 只在 Work 的 Board 布局里请求：

| 请求 | 参数 | 响应和用途 |
|---|---|---|
| `GET /api/v1/observe/trains?project=<owner/repo>` | `project` 必填，写项目全名 | FleetView，`schema` 为 `devflow.observe.fleet/v1`，`targets[]` 按 target 名排序，每项含 `target`、`source`、`phase`、`cursor`、`head`、`next_base`、`open_segments`、`failed_segments`、`broken`、`paused`、`observed_at`。单个 target 读取失败时该项 `phase` 为 `unknown` 且其他字段为零值；全部 target 或配置读取失败返回 apperr（例如 502 `urn:devflow:external-unavailable`）；项目未登记返回 404 `urn:devflow:unknown-project`。用于项目内 target 行 |
| `GET /api/v1/observe/trains/<target~encoded>?project=<owner/repo>` | 路径 `target` 中的 `/` 替换为 `~` 后再 URL 编码；`project` 必填 | TrainView，`schema` 为 `devflow.observe.train/v1`，成功响应带弱 ETag `ETag` 和 `X-Devflow-Observe-Cursor`；面板记下每个 target 上次应答的 `ETag`，再读同一 target 时带 `If-None-Match`，应答 `304` 时沿用上次的视图，不当作失败，不重画。字段见下文“Merge train” |
| `GET /api/v1/observe/report?project=<owner/repo>` | `project` 必填；摘要和面板不传 `target` 和 `since`，使用服务端 `observe.report-window`（默认 24 小时） | ReportView，`schema` 为 `devflow.observe.report/v1`，`targets[].landed[]` 每项含 `segment_id`、`tag`、`base`、`head`、`landed_at`、`duration_seconds`、`check_pr`；`errors[]` 每项含 `target`、`cause`。部分 target 失败时成功目标仍在 `targets[]`，失败目标记在 `errors[]`；全部 target 失败返回 502 `urn:devflow:external-unavailable`。摘要和面板只使用 `targets[].target`、`landed[]` 和 `errors[]` |

请求固定为 `GET`，`cache: "no-store"`，只设置 `Accept: application/vnd.devflow.observe+json; version=1` 请求头，不带 Cookie、Authorization 或自定义会话头，10 秒后由 `AbortController` 中止。HTTP 状态为 200 且 JSON 的 `schema` 正好是目标 schema 时才接受响应；其他状态下非 200 只把 `urn:devflow:` 开头的 problem `type` 和 `detail` 作为安全文字显示，没有时写 `Observe request failed (HTTP <状态码>)`；JSON 无法解析或 schema 不匹配写“Unexpected observe response”，不按错误结构渲染。404 单独作为不可用处理：显式关闭 observe 的部署（`observe.enabled=false`；观察面缺省启用）不装配 observe 模块，所有 `/api/v1/observe/*` 返回 404，面板显示安全不可用状态而不是错误细节（REQ-dashboard-051、REQ-dashboard-052）。

TrainView 只在 Work 的 Board 布局显示时请求，Now 的摘要不请求 TrainView。在 Work 的 Board 布局下，有 `open_segments > 0` 或 `failed_segments > 0` 的 target（busy target）每轮刷新都请求该 target 的 TrainView，把队列直接显示在 target 行下；其他 target 不主动请求 TrainView，展开 target 时再按需请求详情；刷新时已经展开或已有详情的 target 按既有语义重新请求该 target 的 TrainView。进入 Work 的 Board 布局时（切换视图、切换布局或浏览器前进后退），立即按当前可见的项目为 busy、已展开或已有详情的 target 请求 TrainView，不等下一轮刷新，也不另发 fleet 或 report；同一 target 进行中的请求照旧合并；离开 Board 布局时进行中的 TrainView 不中止，应答照常存进缓存。单个 target 的详情失败不影响其他 target。摘要和面板不写数据库、不写本地存储，只读 GET；请求进行中不开始新的一轮 observe 请求；dashboard 请求失败或跳过时不刷新 observe（REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052）。

### 只读

数据接口只登记 GET，网页的端点只应答 GET 和 HEAD，其他方法返回 405（REQ-dashboard-001）。页面上没有表单和按钮能改变账、异常或外部系统；四视图允许的交互只有：切换视图和布局（不新增 dashboard 数据请求，必要时写入地址历史；切到 Work 的 Board 布局时立即为 busy、已展开或已有详情的 target 请求 TrainView，这是切换视图或布局唯一会发的请求；Replay 标签是第五个标签指向 `/replay/`）、切换项目（写入地址并请求所选项目的数据）、展开或收起内容（包括任务行、单元行/卡片、决策批次和决策行、异常分组、Plan 节点/任务、阶段行、`How these numbers are counted`、`Data table` 和 Needs you 的单行）、分页展开（各列表的 `Show N more`）、切换界面语言（EN/中文，不请求、不改地址）、切换主题（跟随系统、浅色、深色，不请求、不改地址）、选择 Decisions 筛选、切换 Agent anomalies 收敛窗口、选择或清除 Plan 单元、选择 Stats 的项目对比表行、图表键盘和悬停读数、暂停或恢复自动刷新、手动刷新、把最后访问时间、语言选择和主题选择写入本地存储、跳到主内容以及跳到 issue 和回放的链接。所有交互只发 GET 或不发请求；上述切换到 Work 的 Board 布局、展开 Trains target 详情和刷新已展开的详情会产生对 observe 同源接口的只读 GET；点击 `Details` 或合并列车的关注项进入 Work 的 Board 布局并聚焦 `#trains`；其他 Trains 操作不发请求。页面不写账、异常或外部系统，也不写除 `devflow.dashboard.last-seen`、`devflow.dashboard.locale` 和 `devflow.dashboard.theme` 以外的本地存储（REQ-dashboard-001、REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-042、REQ-dashboard-043、REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-047、REQ-dashboard-050、REQ-dashboard-056、REQ-dashboard-059、REQ-dashboard-060）。

本地存储只使用三个约定的产品键，均不带 prototype 前缀，也不写标题、问题、会话名等展示内容：

- `devflow.dashboard.last-seen`：页面在离开或隐藏（`pagehide`、`visibilitychange` 为 `hidden`）时写入当前时间的毫秒字符串，重新打开时读取它来标记 Latest 中更新的条目。存储 getter 抛错、`setItem` 抛错、值为畸形或非数字时不抛错、不写控制台错误、不阻止刷新，回退到当前页面的内存时间；读取失败不覆盖已保存的时间。页面没有已变化标记和手动标记已查看控件（REQ-dashboard-045、REQ-dashboard-057）。
- `devflow.dashboard.locale`：只在用户手动点击 EN/中文时写入 `en` 或 `zh`；缺省不写。读取失败、写入失败、值不是 `en` 或 `zh` 时不报错、不写控制台错误，本页继续使用当前选择或回退到浏览器语言（`navigator.language` 以 `zh` 开头用中文，否则英文）。切换语言只改本地状态、`html lang` 和页面文字，不产生请求、不改地址（REQ-dashboard-059）。
- `devflow.dashboard.theme`：只在用户点主题切换时写，选浅色写 `light`，选深色写 `dark`，选跟随系统删除这个键，缺省不写。读取失败、写入失败或值不是 `light`、`dark` 时不报错、不写控制台错误，按跟随系统显示，写入失败时选择只在本页有效。切换主题不产生请求、不改地址（REQ-dashboard-065）。

页面只加载随页面提供的文件（共享/视图文件、字体文件、语言资源和 `favicon.ico`），不从其他地址加载资源，也不执行页面文件之外的脚本；会话写进账的文字由服务渲染成 HTML，页面经 `shared/ui.js` 的一个辅助插入，插入前只留下规定的元素和属性，其余来自会话、observe 和外部系统的文字一律作为文字插入，不解析显示文字来推导分类、批次、依赖步数或历史，唯一的例外是 Merge train 标签逐字为 `#<正整数>` 时作为 issue 链接（REQ-dashboard-034、REQ-dashboard-051）。页面自己生成的文字通过显式消息键取自随页面的中英文语言资源，账上内容和服务错误说明保持原文；合并任务计数和依赖步数只在浏览器内从现有结构化字段计算，不新增字段或请求；两个数据接口新增的 `*_html` 字段不引入请求、路由、存储或外部依赖；单项目 issue 文案、时间格式、语言切换和配色不新增请求、字段、路由或外部依赖；内容安全策略、`Host` 检查、不需登录和只读模型都不变（REQ-dashboard-001、REQ-dashboard-034、REQ-dashboard-041、REQ-dashboard-042、REQ-dashboard-043、REQ-dashboard-045、REQ-dashboard-059）。Merge train 摘要和面板只在浏览器里向同源 observe 只读接口发 GET，请求不外发，不新增 dashboard 服务端路由或字段，只增加嵌入的视图/共享文件；内容安全策略、`Host` 检查、不需登录和只读模型不变（REQ-dashboard-034、REQ-dashboard-051、REQ-dashboard-052）。

网页不需要登录，能连上监听地址的人都能打开，见[安全边界](../architecture.md#安全边界)。

### 回放页面

回放页面在 `/replay/`，是同一个 webui 里的另一个页面文件；不带斜杠的 `/replay` 由 webui 以 301 跳到 `/replay/`，查询串保留；页面仍以 `/replay/` 为地址，现有链接和书签不变。四视图页头的第五个 Replay 标签指向 `/replay/`；回放页面引用 `internal/dashboard/web/shared/` 下的共享 token、基础样式、共享组件和语言资源，与主页面用同一套语言选择和主题选择。回放页面的页头、布局和交互见下文“回放”（REQ-replay-020、REQ-replay-027）。回放参数写在地址里，刷新页面和保存书签都不丢（REQ-replay-019）：`project` 写项目全名；`from` 和 `to` 写 RFC 3339 的时刻，不写时是此刻之前 24 小时到此刻（REQ-replay-002）。

页头的项目切换列出数据接口 `projects[]` 里的项目；页头下面的时间段工具栏可以选最近一天、最近七天和最近 31 天，也可以在两个按本机时区填写的日期时间输入框里填起止时刻，提交时换算成 RFC 3339 写进地址。改了选择就改写地址，再重新读取。Dashboard 主页面页头的第五个 Replay 标签是进入回放的唯一入口，选定项目时带上项目；回放页面页头的 Now、Work、Audit、Stats 四个视图标签链接到主页面，带上同一个项目，是回到主页面的入口；回放页面页头的品牌链接指向主页面的缺省入口 `/`，不带项目，是页头的一部分，不算另外的返回链接（REQ-dashboard-033、REQ-replay-020）。

| 情况 | 页面显示 |
|---|---|
| 地址里没有 `project`，只登记了一个项目 | 不带项目的读取得到 200 和 `projects[]`，页面直接选中这个项目，用 `replaceState` 把它写进地址，再带项目读取并照常播放（REQ-replay-019） |
| 地址里没有 `project`，登记了多个项目 | 不带项目的读取得到 200 和 `projects[]`，不是错误应答，控制台没有记录；页头读取状态写“Choose a project”，正文不显示警示，只有一块中性的选择面板：标题“选择要回放的项目”，一句回放播放什么的说明，一行打开后播放的时间段（地址里的 `from`、`to`，没有时是最近一天，可在上面的时间段工具栏改），以及全部已登记的项目，每个项目一张可点的卡片，不分页。点卡片把这个项目连同地址里已有的 `from`、`to` 写进地址并读取（REQ-replay-019）；不播放 |
| 项目没有登记 | “Project <名称> is not registered”的警示，下面是同一块选择面板，标题改为“选择一个已登记的项目”，列出全部已登记的项目；不播放 |
| 一个项目都没有登记 | “No projects registered”，不播放 |
| 时间段不合法或超过 31 天 | 数据接口的说明和时间段的选择，不播放 |

### 回放的数据接口

`GET /api/v1/replay`，参数 `project`、`from`、`to` 与页面相同；另有 `after` 和 `sessions_after`，用来续取事件和会话。它与 Dashboard 的数据接口一样不需要会话标识，不导出为 MCP 工具，只登记 GET，应答带 `Cache-Control: no-store`。不带 `project` 是页面选择项目之前的正常状态，不是调用方的错误：应答 200，正文只有 `projects[]`，不带 `now`、`from`、`to`、`events[]` 和 `sessions[]`。

| 字段 | 内容 |
|---|---|
| `now`、`from`、`to` | 读取的时刻和这次的时间段 |
| `projects[]` | 全部已登记项目的名字，供页面选择；不带 `project` 的读取只返回这个字段 |
| `bucket_seconds` | 会话活动按多长切段，见[回放](#回放) |
| `raw_since` | 原始遥测从什么时刻起还在，取自 `telemetry.RawSinceTx`，在请求的只读事务里读取 |
| `items[]` | 时间段里有经过的条目，以及 `from` 时已经建立、还没有结束的条目，写法同上，另带上级 |
| `initial[]` | `from` 时还没有结束的条目各自的状态，`{item, status, since, rework}`，取自 `ledger.StatusAt` |
| `events[]` | 显示时刻在时间段里的事，`{id, at, occurred_at, display_at, by, item, event, commit, note, reason, causes, corrected_at, backfilled}`；`at` 是登记的时刻，`occurred_at` 是写明的发生时间，`display_at` 是显示时刻，排序、续取和画在哪里都用它；`causes` 是账上登记的起因，每一项是 `{kind, id, text, deleted, item, event, question, wait_kind, reason}`，前四项与 `ledger.show` 的写法相同，后五项总是出现，没有值时为 `null`：`kind` 是 `event` 时，`item` 是起因事件所属条目的条目视图，写法与 `events[].item` 相同，条目读不到时为 `null`，`event` 是起因事件的事件名；`kind` 是 `decision` 或 `pending` 时，`question` 是决策或待定事项的问题；`kind` 是 `wait` 时，`wait_kind` 是等待记录的种类，`reason` 是它的原因；这些都由 `EventsBetween` 一并给出，页面按后五项写起因，缺失时用 `text`；不要求起因指向的条目在 `items[]` 里；没有登记起因的为空，页面写明没有起因（REQ-replay-009） |
| `next` | 事件超过一页的上限时，是下一页的游标，写明这一页最后一件事的显示时刻和事件编号，下一次带 `after` 续取；取完时为空 |
| `waits[]` | 显示的起止区间与时间段有重叠的等待记录，写法同 `ledger.show` |
| `pendings[]`、`decisions[]` | 从提出到有结果的区间与时间段有重叠的待定事项；时间段里登记的决策，每条带 `corrections[]`，是读取时这项决策的全部更正，不按时间段截取，晚于 `to` 的也在里面，每项 `{at, by, why, before}`，写法同 `ledger.show` 的 `corrections`，没有更正时为空数组 |
| `anomalies[]` | `reconcile.History` 给出的异常，`{id, kind, item, text, recipients, raised_at, dismissed_at, dismiss_reason, dismiss_decision, cleared_at}`；`recipients` 是提出时的接收者，`dismiss_decision` 是说明原因时记入账的那条决策 |
| `gaps[]` | 服务没有运行的时段，`{from, to}` |
| `sessions[]` | 这一页的会话，每个 `{session, buckets[], days[]}`：`buckets[]` 是时间段里不早于 `raw_since` 的部分的各段，段从 `from` 和 `raw_since` 中较晚的一个所在的整分钟起，每 `bucket_seconds` 一段，第一段的 `start` 可能比它早不到一分钟，段里只计不早于这个时刻的记录，`{start, active_seconds, requests, errors, tool_calls, tool_failures, compactions, subagents, tokens}`，没有记录的段不列出；`days[]` 是时间段里整天早于 `raw_since` 的日子的每日汇总，每天一份，`{day, active_seconds, requests, errors, tool_calls, tool_failures, compactions, subagents, tokens}`，`raw_since` 所在的那一天不在里面。`tokens` 是 `{input, output, cache_read, cache_creation, sum}`。`buckets[]` 和 `days[]` 里，`requests` 是 `api_request` 的条数，失败和取消的模型请求也在内；`errors` 是 `api_error` 的条数，请求失败时另有一条对应的 `api_error`；`tool_calls` 是 `tool_result` 的条数，失败的工具调用也在内，`tool_failures` 是其中失败的条数。`api_request` 和 `api_error` 的含义见 [telemetry](design-telemetry.md#保存的内容) |
| `sessions_next` | 会话超过一页的上限时，是下一页从哪个会话名开始，下一次带 `sessions_after` 续取；取完时为空 |
| `drops[]` | 时间段里每天每种原因丢弃的遥测条数，不分会话 |

会话写进账的文字字段同样各加一个 `*_html` 兄弟字段，命名、`null` 和空值的规则与 Dashboard 的数据接口相同，渲染函数也相同：

| 位置 | 新增字段 |
|---|---|
| `events[]` | `reason_html`、`note_html` |
| `events[].causes[]` | `question_html`、`reason_html` |
| `waits[]` | `reason_html` |
| `pendings[]` | `question_html`、`resolution_html` |
| `decisions[]` | `question_html`、`choice_html`、`reason_html` |
| `decisions[].corrections[]` | `why_html` |
| `anomalies[]` | `dismiss_reason_html` |

回放不显示待定事项的背景、选项和建议，也不显示决策的选项和撤销办法，这些不加 HTML 字段。`corrections[].before` 不加。`replayEventJSONSize` 按 `json.Marshal` 的实际长度分页，新字段计入，每页的事件数相应变少（REQ-dashboard-039）。

事件和会话分开分页：续取事件的请求只返回 `events[]` 和 `next`，续取会话的请求只返回 `sessions[]` 和 `sessions_next`，都另带 `now`、`from` 和 `to`。其余字段，即 `projects[]`、`bucket_seconds`、`raw_since`、`items[]`、`initial[]`、`waits[]`、`pendings[]`、`decisions[]`、`anomalies[]`、`gaps[]` 和 `drops[]`，不分页，只在第一页返回：它们受项目和最长 31 天的时间段限制，不计入分页的上限。只读，写法与 Dashboard 的数据接口一样只供网页使用，不保证稳定。

### 遥测明细接口

`GET /api/v1/replay/telemetry`，参数 `session` 写会话名，`from`、`to` 写时刻，跨度最长一天，另有 `after` 用来续取。返回 `{records[], next}`：这段时间里这个会话的模型请求和工具调用，也就是 `api_request`、`api_error` 和 `tool_result` 三种原始事件，按时刻和编号排列，其他事件和指标不返回；`api_error` 是请求失败时与 `api_request` 对应的另一条记录，带着错误信息，含义见 [telemetry](design-telemetry.md#保存的内容)；页面怎样把它与 `api_request` 对应、怎样计数，见[回放](#回放)里的遥测明细一条。每页最多 500 条，每条是名字、时刻和保存的属性，不含对话和工具的内容（REQ-replay-018）。还有没取完的，`next` 是 `{at, id}`，页面带 `after` 接着取。早于 `raw_since` 的时段没有结果。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| [ledger](design-ledger.md) | 条目和当前状态、上级、依赖、待定事项、决策、开着的等待记录、统计信息、平时用时、agent 归属；回放另用 `EventsBetween`、`StatusAt`，带时间段的 `Waits` 和 `Pendings`，`Decisions`、`DecisionCorrections`、`GetMany` | 不重新推导 |
| [reconcile](design-reconcile.md) | `Current`，当前的异常；`History`，主页面异常历史汇总和决策分类，回放另用 `Gaps`；`ContentQuality`，自报内容的质量 | 主页面在每次读取的只读事务里对每个项目调用一次 `History` |
| [telemetry](design-telemetry.md) | `LastReceived`，每个会话最近一次收到遥测的时刻；`LinkTokensByDay`，统计的 Token usage 里按 agent 归属的部分；`SessionTokensByDay`，统计里项目会话的主会话和没有归属的 subagent 的 token；回放另用 `RawSinceTx`、`Buckets`、`Daily`、`Details` 和 `Drops` | 主页面只用前三个；回放用的读取在请求的只读事务里调用 |
| [session](design-session.md) | 会话的名字和登记名字的时刻 | — |
| `internal/mdtext` | `RenderBlock` 和 `RenderInline`，把会话写进账的文字渲染成 `*_html` 字段（[ledger](design-ledger.md#账上文字的格式)） | 不返回错误；主页面和回放的数据接口在填值处调用，页面不在浏览器里渲染 |
| [notify](design-notify.md) | `ReadStates(tx)`，每条会话记录最近一次查询的时间、唤醒状态（`subscription`、`peers`、`ineffective`、`none`）、未读条数（`Unread`）、最早未读时间（`OldestUnreadAt`）和最早未交出时间（`OldestUnofferedAt`），其中最近一次查询的时间和唤醒状态用于 Now 的可选字段；`Shelved(tx)`，全部搁置的变化，dashboard 只取项目为 0 的 | 页面字段缺失时省略对应内容；两个接口在请求的只读事务里调用，唤醒状态由 notify 取自内存，不随事务固定 |
| [train](design-train.md) | `CheckDurationReader.CheckDurations`，统计的 CI duration | 可选依赖：`train.enabled: false` 时没有提供者，CI duration 照没有记录显示；在请求的只读事务里对每个项目调用一次 |
| [external](design-external.md) | `List`，已登记的项目 | 只读数据库里的内容，不引起对 GitHub 和 git 的读取 |
| observe HTTP API | 浏览器在 Now 的 Merge train 摘要和 Work 的 Merge train 面板里调用同源只读接口 `GET /api/v1/observe/trains`、`/trains/<target>` 和 `/report`（摘要只调用 `/trains` 和 `/report`，TrainView 只在 Work 的 Board 布局里请求） | 只在浏览器运行时调用，不是 dashboard Go 模块的依赖，不改变模块依赖图；观察面缺省启用时直接可用，显式 `observe.enabled: false` 时接口返回 404 并由摘要和面板显示不可用；只读 GET |
| speed | 声明数据接口，提供静态网页，开只读事务 | webui 独占网页的端点，所以数据接口放在 `api` 端点上 |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。Merge train 摘要和面板使用的 observe HTTP API 是浏览器运行时发起的同源只读调用，dashboard 的 Go 模块仍不依赖 observe，摘要和面板不改变架构的模块依赖图（REQ-dashboard-052）。共享 token、基础样式、共享组件、语言资源和分页组件只是嵌入的静态文件，不引入新的 Go 依赖，主页面和回放页面共用。

## UML 图

网页和数据分开，网页只在打开时加载一次，之后每次刷新只取数据。四视图共用一份 `GET /api/v1/dashboard` 数据，页面按当前视图、当前语言和面板的规范化数据与显示文字签名局部更新；Merge train 摘要和面板由浏览器另外调用 observe 的只读接口，摘要读取 fleet 和 report，Work 的面板在 Board 布局下另请求 TrainView。语言切换和列表分页只在浏览器内更新显示文字和页面状态，不发起新请求。四视图页面的入口是根路径 `/`，回放页面在 `/replay/`。

```mermaid
sequenceDiagram
    participant B as 浏览器
    participant W as webui
    participant D as dashboard
    participant M as ledger 等模块
    participant O as observe
    Note over B,W: 四视图页面只有根路径 / 一个入口，入口文档带 Cache-Control: no-cache
    B->>W: GET /，带 view、layout、project
    W-->>B: 四视图网页文件、共享样式、语言资源和分页组件（含 favicon）
    Note over B: 页头第五个 Replay 标签指向 /replay/，回放页面使用共享样式、语言资源和组件；切换视图、语言或分页不请求接口
    loop 每 5 秒（可暂停，也可点 Refresh now 发一次 GET；页面隐藏时自动刷新不发请求，重新可见且未手动暂停时立即刷一次）
        B->>D: GET /api/v1/dashboard，带 project
        D->>M: 一个只读事务，读取四视图数据和结构化字段
        M-->>D: 同一时刻的内容
        D-->>B: JSON
        B->>B: 按视图和面板的规范化数据、当前语言与显示文字计算签名；签名相同的跳过，变化的面板先离线构建，全部成功后按稳定键局部更新并保持焦点、滚动、展开、分页页码、筛选、Plan 选择、Stats 对比表选中项目和提示；任一失败则回滚并显示 stale
        alt 四个视图下 dashboard 数据成功（Now 标签的关注徽标要用合并列车状态）
            B->>O: GET /api/v1/observe/trains 和 /api/v1/observe/report，带 project
            O-->>B: FleetView 和 ReportView（按项目和数据类型保留上次内容）
            opt Work 的 Board 布局正在显示，且 target 有 open_segments 或 failed_segments、已展开或已有详情
                B->>O: GET /api/v1/observe/trains/<target>，带 project 和上次的 If-None-Match
                O-->>B: TrainView 或 304（队列直接显示或刷新已展开详情；304 沿用上次的视图）
            end
            opt Work 的 Board 布局正在显示，用户展开其他 target 时
                B->>O: GET /api/v1/observe/trains/<target>，带 project
                O-->>B: TrainView 或 304（已有上次的 ETag 时带 If-None-Match）
            end
        end
    end
    Note over B: 视图切换不请求 /api/v1/dashboard，切到 Work 的 Board 布局时立即为 busy、已展开或已有详情的 target 请求 TrainView；读取失败保留旧内容并写明时间，页头吸顶可见；observe 失败只影响 Merge train 并显示 stale
```

## 核心算法与流程

### 走查

项目 example/app 有任务 9，它的 6 个单元里 11 和 13 已落地，其余没有结束。没有任务的单元 21 进行中，登记了等本机负载；单元 17 进行中但只做过 3 次，单元 18 已派发并等单元 17 落地；单元 12 已上车；单元 19 有一个没有结果的待定事项“Deploy to the test environment?”。architect 在 2 小时之前登记两条 Agent 决策，architect-a 登记两条用户决策，其中一条在 20 分钟之前更正过，engineer-1 最近记账是 5 分钟之前。只看 example/app 时，一次读取在四个视图和 Merge train 摘要、面板里得到：

| 账上和别处的情况 | 出现在哪里 | 显示 |
|---|---|---|
| 打开 `/?project=example/app` | 页头 | 宽度够时只有一行的页头：项目切换（选中 `example/app` 时显示 `All projects` 和 `example/app` 链接；地址未指定 `project` 且只登记该项目时显示 `example/app` 单项目标签；登记项目超过 4 个时改为下拉框）、四个标签 `Now`、`Work`、`Audit`、`Stats` 和第五个 `Replay` 标签（带 `project=example%2Fapp`）、读取状态 `Live` 和更新时间、图标加短标签的 `Pause` 和 `Refresh` 按钮（可访问名称 `Pause refresh`、`Refresh now`）和右侧语言切换 `EN`/`中文`；有待定事项时标签标题为 `(1) devflow Dashboard`；跳过链接 `Skip to content` 在第一个可聚焦位置（REQ-dashboard-056、REQ-dashboard-059） |
| 当前没有任何关注项 | Now 的状态横幅 | `Nothing needs you`，后面按序写非零的 `In progress`、`In review`、`Ready to land` 计数；三项都为零时写 `no unit is moving`；存在已落地条目时追加 `, last landing <相对时间>`（REQ-dashboard-047） |
| 单元 19 的待定事项；单元 18 被挡住不算关注项 | Now 的状态横幅 | 有严重待定事项，标题 `Waiting for you`，chip 按固定次序排列，每一类只占一项、不随项目或 target 数量增加，例如 `1 decision needs you`，以及若有超长单元时的 `N unit(s) running long`；点击 chip 跳到对应视图/面板并聚焦，不新增请求、不改地址。被依赖挡住的单元 18 不出现在关注项里（REQ-dashboard-047） |
| 单元 19 已派发，有一个没有结果的待定事项“Deploy to the test environment?” | Now 的 Needs you，仅在存在待定事项时出现，位于状态横幅之后、流转条之前，最久等待的 3 条全文展开 | `Decision needed`、问题、`Context`、`Options`、`Recommendation`、`Raised by` 和正在等它的单元 19 以及已经等了多久；最久等待的 3 条全文展开，其余每条一行可展开，按每页 10 条分页；没有条数折叠标题，也不列出异常（REQ-dashboard-006、REQ-dashboard-060） |
| 未结束单元在四个阶段的计数；近 1 小时、8 小时、24 小时内分别有 1 个、2 个、3 个单元落地 | Now 的五格流转条 | `Queued`、`In progress`、`In review`、`Ready to land` 四格分别写对应未结束单元数和各自说明（queued 写 ready/waiting/decision，in progress 写 returned、running long 或 longest，in review 写 waiting up to，ready 写 boarded/approved/unboarded），第五格 `Landed today` 的大数字写 3，副注写近 1 小时的 1 和近 8 小时的 2；点击任一格切到 Work Board（REQ-dashboard-047） |
| 单元 12 在 40 分钟之前上车，`boarded` 之后的平时用时是 45 分钟；单元 17 进行中 1 小时 20 分钟，平时用时只有 3 次记录；单元 21 进行中 2 小时，平时用时 1 小时，有等本机负载的等待 | Now 左栏 In flight | 单元 12 行：issue `#12`、标题、`Boarded` 胶囊、engineer-1、40 分钟、量表满格 5 倍平时用时且 1 倍处有刻度；单元 17 行：`no usual yet`，不画量表；单元 21 行：`usual 1 hour`、量表，等待明细 `Waiting for machine load: two end-to-end test runs use all cores, 25 minutes`；被挡的行用 blocked/等待代替用时；先显示 15 行、每次再显示 25 行，需要留意的排在前面；点击整行或行首箭头展开明细（Task、Owner/Assignee、In this status since、Usual duration、Blocked by、Open waits、Unblocks，其中 Unblocks 最多显示 24 个、其余只写数量）；达到 5 倍平时用时的未结束未 blocked 单元在状态后显示带 clock 图标的 `5× usual`，悬停提示和无障碍名称为 `Unusually long (5× usual)`（REQ-dashboard-010、REQ-dashboard-020、REQ-dashboard-057、REQ-dashboard-060） |
| 任务 9 没有结束，任务上有一条开着的等待记录，单元 18 和 19 被挡住 | Now 左栏 Tasks | 任务 9 行：issue 链接 `#9`、标题、owner、六段进度条和可见文字明细（例如 `2 done · 1 ready to land · 1 in progress · 2 queued`）、`3 / 6 landed`、`1 dependency step to go`、等待记录；展开行列出全部 6 个单元（含已落地的 11 和 13）、状态、会话、用时或被什么挡住；最后一行 `Units without a task` 显示单元 21 的进度、明细和可展开的全部根级单元；任务行先显示 6 个、每次再显示 10 个；aside 的 `Open plan` 切到 Work 的 Plan；没有任务也没有根级单元时显示 `No open task.`（REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-060） |
| 单元 18 等单元 17 落地，单元 19 等一个待定事项；单元 21 无阻塞；单元 18 依赖步数为 1 | Now 左栏 Up next | `Dependencies met` 组（无阻塞）列单元 21；`Next` 组（1 步）列单元 18 和 19，单元 18 行内写 `after #17 <标题>`（`blocked[].item` 的结构化链接和标题），单元 19 写 `after a decision`；`Dependencies met` 和 `Next` 各先显示 8 行、每次再显示 20 行；若有更靠后的单元收在 `Later` 展开控件里，默认收起、展开后先显示 20 行、每次再显示 20 行，摘要写数量、步数范围和状态分布；行上 `unblocks N` 写直接依赖它的未结束单元数；点击整行展开明细；没有 queued 单元时显示 `Nothing is queued.`（REQ-dashboard-057、REQ-dashboard-060） |
| engineer-1 作为 assignee 负责 3 个未结束单元，登记了一条等待，5 分钟之前最近一次记账，其余三个时刻都更早；`last_queried_at` 存在，`wake` 缺失 | Now 右栏 Sessions | 全部会话列出，需要关注的会话排前，先显示 6 个、每次再显示 12 个；engineer-1 卡片写名字、assignee/owner 数量、各状态数量、等待、`active 5m ago` 和 `No telemetry received` 等关注标签；字段存在时卡片的 `Last queried` 字段写 `<相对时间>`，`wake` 缺失时省略 `Wake` 字段且不报错；展开明细显示 `Name registered` 和 `Last recorded` 的完整本地时间；没有会话时显示 `None`（REQ-dashboard-016、REQ-dashboard-021、REQ-dashboard-022、REQ-dashboard-053、REQ-dashboard-060） |
| engineer-2 20 分钟之前查询取走 3 条通知，正在处理，还没有带 `last` 确认；12 分钟之前又保存了一条发给它的通知，它还没有查询；engineer-3 5 分钟之前取走 2 条通知，之后没有新通知 | Now 右栏 Sessions | engineer-2 卡片的 `Unread` 字段写 `4, oldest <相对时间>`，相对时间从最早一条未读的保存时刻算起，`title` 是这个时刻的完整本地时刻，`oldest_unoffered_at` 早于此刻 12 分钟，列在需要关注的一组，计入 `N flagged`；engineer-3 卡片的 `Unread` 字段写 `2, oldest <相对时间>`，`oldest_unoffered_at` 为 `null`，不被标记；最早未交出恰好早于此刻 10 分钟的会话不被标记，早 10 分钟零 1 秒的被标记（REQ-dashboard-061、REQ-dashboard-062） |
| example/app 的 target main 运行中，2 个 open、1 个 failed；target idle 空闲；example/web 的 target main 空闲且 report 有一个失败 target | Work 的 Board（上方 Merge train 面板） | Board 布局上方是整宽的 Merge train 面板，下方是 Board；全部项目视图按状态最差的项目在前分组，多个项目时项目组先显示 3 个、每次再显示 5 个；进入 Board 布局时立即为 target main 请求 TrainView，每轮刷新也请求，并把失败合并段全部和队首 3 个（多项目时队首 1 个）队列直接显示在行下，其余每次再显示 10 个；单项目且 target 不超过 3 个时 target idle 不折、不主动请求 TrainView，展开时才取详情，其他情况下空闲 target 折成一行只写数量和名字；Recent landings 默认收起，展开后跨项目按 `landed_at` 从新到旧合计最多 5 条，每条显示 `PR #<check_pr>` 链接或 `segment <id>`；report 失败 target 写 `<target>: recent landings unavailable`；显式关闭 observe 时只显示 `Trains data unavailable.` 或对应的单侧不可用说明（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052、REQ-dashboard-060） |
| example/app 的 target main 运行中，2 个 open、1 个 failed；target idle 空闲；example/web 的 target main 空闲且 report 有一个失败 target | Now 右栏 Merge train 摘要 | 全部项目视图按状态最差的项目在前分组，多个项目时项目组先显示 3 个、每次再显示 5 个；target main 一行写 target 名、`Running` 状态胶囊、`2 open, 1 failed` 和最近一次落地距今多久（取 report 的 `landed[]` 中该 target 最新的有效 `landed_at`，report 窗口内没有写 `—`）；单项目且 target 不超过 3 个时 target idle 不折，其他情况下空闲 target 折成一行只写数量和名字；不显示队列、TrainView 详情和 Recent landings，整个过程不请求 TrainView；aside 的 `Details` 打开 Work 的 Board 布局并把焦点和滚动移到 Merge train 面板；report 失败 target 写 `<target>: recent landings unavailable`；显式关闭 observe 时只显示 `Trains data unavailable.` 或对应的单侧不可用说明（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052、REQ-dashboard-060） |
| issue #57 没有登记，1 小时之前发现，接收者是 architect；最近 7 天没有其他历史 | Now 右栏 Agent anomalies 简表；Audit 右栏完整面板 | Now 始终显示简表：按项目、种类和接收者分组，按种类、数量、`handled by architect`、年龄分级 `aging` 列出摘要，没有接收者和超过一天的组排在前面，先显示 6 个分组、其余链接到 Audit，不展开完整卡片，并在存在 7 天汇总时追加 `Last 7 days: ...` 一行；`Audit` 链接切到 Audit 并聚焦 `#anomalies`；没有当前异常时简表写 `No active anomalies.` 并保留 7 天汇总。Audit 中依次是 `Active now`、`Convergence`、`Top dismiss reasons`、`Rule improvement signals`；异常分组先显示 12 个、每次再显示 24 个，组内异常先显示 10 个、每次再显示 20 个；组摘要写项目、类型、活跃数、接收者和最早年龄，展开后卡片写说明全文、条目链接、发现时间、重现次数和相关说明的次数，卡片明细写 `Handled by`、`Last recorded`、`Age grade`、`Next step`、`Close when`、`Related dismiss reason`、`Improvement tracker`；没有接收者时组摘要带 `unassigned` 标签，卡片写 `Assign an owner or assignee session to handle it.`；`Top dismiss reasons` 先显示 3 条、每次再显示 20 条，`Rule improvement signals` 先显示 4 条、每次再显示 20 条；`shelved_changes[]` 缺失时不显示该块（REQ-dashboard-012、REQ-dashboard-047、REQ-dashboard-055、REQ-dashboard-060） |
| 单元 12 的状态、落地、决策、待定事项和异常都有最近时刻 | Now 右栏 Latest | 由五种时刻拼成最近 12 条，从新到旧；每行有本地 `HH:MM` 和事件描述；时间晚于上次离开页面本地时间的行带 `data-fresh="true"`，时间不晚于该时刻的条目归入 `Earlier than your last visit` 分隔之后；没有记录时显示 `Nothing recorded yet.`（REQ-dashboard-045、REQ-dashboard-057） |
| 单元 12 在 Ready to land 列，单元 17 在 In progress 列，单元 18 在 Queued 列且被挡，单元 21 在 In progress 列；有未知状态单元时多一列 Other | Work 的 Board | 五列全部展开（`Queued`、`In progress`、`In review`、`Ready to land`、`Done, last day`），有未知状态时追加 `Other`；Queued 列先排无阻塞的单元，再按依赖步数升序；其他未结束列里需要留意的单元（`Returned`、`Unboarded` 和超长单元）排在前面，其余按状态映射和列内次序排列；每列先显示 8 张卡片，其余按每页 24 张分页展开，控件写明剩余数量和状态分布，展开页码在刷新和切换语言后保持；卡片写标题、状态、会话、用时或 blocked/等待、`5× usual` 提示和计数；点击整张卡片或行首箭头展开明细；Done 列同样展开，卡片写结束时长和所属任务；空列写 `None`（REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-027、REQ-dashboard-043、REQ-dashboard-060） |
| 在同一项目打开 Plan 并选中单元 18 | Work 的 Plan | 每个任务一组，列依次为 `Moving now`、`Dependencies met`、`Step 1` 到 `Step n`；任务先显示 10 个、只缺省展开一个（优先有在途单元的任务），其余任务每个折成一行，每次再显示 10 个；每个步骤列先显示 10 个、每次再显示 20 个；单元 18 在 `Step 1`，单元 17 在 `Moving now`，单元 21 在 `Dependencies met`；选中单元 18 后，它依赖的 17 用 blocker 样式（`must finish first`），依赖它的单元用 dependent 样式（`waits for this`），直接和间接相关的单元排到各列最前面，其余变淡，下方显示单元 18 的明细；`layout=plan` 写入地址；没有单元时显示 `No open task.`（REQ-dashboard-058、REQ-dashboard-060） |
| architect 在 2 小时之前登记两条 Agent 决策；architect-a 登记两条用户决策，其中一条在 20 分钟之前更正过；另有异常说明决策 | Audit 左栏 Decisions | 顶部筛选 `All`、`User`、`Agent`、`Dismissals`；`Your decisions` 在前、`Agent decisions` 其次、`Anomaly dismissals` 在独立的折叠里（选择 `Dismissals` 时展开）；每个分组、异常说明批次和一批里的决策先显示 15 个、每次再显示 30 个；异常说明按同一时间和原因成批，批次摘要写决策数、异常数、原因和时间；每条决策行写问题、选择、分类标签、项目、时间、`recorded by` 和更正标记；展开明细写 `Choice`、`Options`、`Reason`、`How to undo`、`Item`、`Source`、`Decided by`、`Recorded`（REQ-dashboard-015、REQ-dashboard-019、REQ-dashboard-060） |
| 近 30 天有用时、退回、CI、token、完成数量和自报内容记录，选 30 天 | Stats | 多个项目时先显示项目对比表（`Project`、`Units finished`、`Returns`、`CI duration`、`Token usage`，其中 `Units finished`、`Returns` 和 `Token usage` 带 30 天走势线），面板头有窗口选择（`1 day`、`7 days`、`30 days`，缺省 `1 day`），选中一行后在下面显示该项目的统计；单个项目直接显示它的统计，窗口选择在统计页头。选中项目里有窗口文字和默认收起的 `How these numbers are counted`；六个关键数字各带 30 天走势线；`Cycle time` 按 Unit/Work item/Task 分组，每转移一行，展开有按日折线图和数据表；`Flow and quality` 五张按日柱图，有 CI 记录再加 CI 折线图；`Token usage` 构成明细行、按日折线和四类排名条；`Reported content` 四个数值卡片；每张图有标题、单位、当前值、日期范围和默认收起的 `Data table`；窗口选 `1 day`（页面缺省）时关键数字和对比表读 `windows["1d"]`，只写数值，不画走势线，`Cycle time` 行不画走势线、不能展开，`Flow and quality` 面板只写 `Daily charts appear for 7 or 30 days.`，`Token usage` 只留构成明细行和四类用量排名条（REQ-dashboard-013、REQ-dashboard-018、REQ-dashboard-023、REQ-dashboard-041、REQ-dashboard-060） |

### 各区块的内容

四个视图的页面组织由地址中的视图和布局决定：Now 为默认视图，Work 含 Board 和 Plan，Audit 含 Decisions 和 Agent anomalies，Stats 单项目时显示该项目的关键数字和图表、多项目时先显示项目对比表再显示选中项目。下面各节写清每个面板的取值、排序、分页、文案、本地化、DOM 结构、可访问名称、稳定键、展开明细和空状态；这些 DOM 属性和稳定键是共享内核、增量刷新和测试使用的合同（REQ-dashboard-005、REQ-dashboard-044、REQ-dashboard-056、REQ-dashboard-057、REQ-dashboard-058、REQ-dashboard-059、REQ-dashboard-060）。

#### 状态横幅、关注项和流转条

状态横幅是 Now 最上方的 `<section class="banner" data-tone="good|warn|critical" aria-label="Attention">`，只根据当前过滤后的数据计算，不新增请求。单元在排队（`queued`）是指它的状态是 `Dispatched`、`Returned` 或 `Unboarded`，并且这个单元自己开着至少一条 `load`、`conflict` 或 `external` 等待记录；`answer` 等待不算，挂在它的工作项上的等待不算。关注项按下表固定次序判断，每一类关注项只占一项，不随项目或 target 数量增加；只列出计数大于 0 的项；同一来源缺失或畸形时省略对应项而不报错；单元被依赖挡住不算关注项（REQ-dashboard-047）：

| 次序 | key / 判断来源 | 显示标签（单数/复数） | tone | 点击目标 |
|---:|---|---|---|---|
| 1 | `needs`：过滤后的 `waiting[]` 中未解决待定事项数 | `1 decision needs you` / `N decisions need you` | critical | Now `#needs` |
| 2 | `train-down`：至少一个 target 的 `target.status` 为 `Broken` 或 `Failed`；只有一个这样的 target 时写它的名字和状态，多于一个时写数量 | `Train <name>: Broken|Failed`（单数 target）；`N trains broken or failed`（多个 target） | critical | Work Board `#trains` |
| 3 | `train-paused`：至少一个 target 的 `paused === true` 或 `phase === "paused"`（不是 Broken/Failed）；只有一个时写名字，多于一个写数量 | `Train <name>: Paused`；`N trains paused` | warn | Work Board `#trains` |
| 4 | `train-failed`：至少一个 target 的 `failed_segments > 0` 且状态不是 critical；只有一个这样的 target 时写该 target 的失败合并段数，多于一个时写失败段总数和 target 数量 | `N failed on train <name>`；`N failed segments on M trains` | warn | Work Board `#trains` |
| 5 | `returned`：未结束单元中 `status === "Returned"` | `1 unit returned` / `N units returned` | warn | Now `#flight` |
| 6 | `unboarded`：未结束单元中 `status === "Unboarded"` | `1 unit unboarded` / `N units unboarded` | warn | Now `#flight` |
| 7 | `long`：未结束、未 blocked、不在排队、`usual_seconds > 0` 且从 `status_at` 到 `now` 已用时间达到 `5 * usual_seconds` 的单元 | `1 unit running long` / `N units running long` | warn | Now `#flight` |
| 8 | `queued`：在排队的单元 | `1 unit queued` / `N units queued` | warn | Now `#tasks` |
| 9 | `telemetry`：会话中 `no_telemetry_received === true` 且 `offline_since` 为 `null`，离线的会话不计 | `1 session without telemetry` / `N sessions without telemetry` | warn | Now `#sessions` |
| 10 | `unassigned`：当前异常中没有接收者的异常 | `1 anomaly unassigned` / `N anomalies unassigned` | warn | Audit `#anomalies` |
| 11 | `stalled`：当前异常中有接收者且年龄分级为 `stalled`（`now - since >= 24h`）的异常 | `1 anomaly open over a day` / `N anomalies open over a day` | warn | Audit `#anomalies` |
| 12 | `shelved`：`shelved_changes[]` 的条数 | `1 shelved notification change` / `N shelved notification changes` | warn | Audit `#anomalies` |

单项目上下文只写 target 名，多项目视图写 `<repo> <target>`（仓库名超长时截短，完整 target 名在 `title` 中）；第 2 至 4 项分别最多一个 chip，不因项目或 target 增多而增加。有严重项时横幅 `data-tone="critical"` 并用 `stop` 图标，否则有警告项时 `data-tone="warn"` 并用 `alert` 图标；标题为 `Waiting for you` 当第 1 项存在，否则为 `Worth a look`；每个关注项是 `<button type="button" class="chip" data-tone="critical|warn" data-key="attention:<key>">`，可访问名称就是可见标签；`queued` 条的中文标签为“1 个单元在排队”和“N 个单元在排队”，在排队的单元开着多种等待时，它的 `title` 写出各种等待各有几个（`load`、`conflict`、`external`）。点击或用键盘 Enter 激活时，不新增请求，不改项目参数、过滤条件、hash 或存储，也不折叠其他内容；目标在其他视图时切入目标视图，写入 `view` 参数并新增历史记录（可后退），再按面板锚点滚动并聚焦目标，第 2 至 4 项切到 Work 的 Board 布局（地址写 `view=work`、不带 `layout`）并聚焦 `#trains`；目标就在当前视图时保持地址不变，只滚动并聚焦目标面板。聚焦目标面板时给目标设置 `tabindex="-1"` 和 `data-focus-key="section:<id>"`。首次成功渲染前不显示假的 0；刷新成功后按新数据重算，失败回滚保留旧横幅、子节点和焦点。

没有关注项时，横幅显示勾图标、`Nothing needs you` 和 `.banner-note`：按 `In progress`、`In review`、`Ready to land` 的次序列出非零阶段计数，例如 `2 in progress · 1 in review · 1 ready to land`，三项都为零时写 `no unit is moving`，存在已落地单元时在计数之后追加 `, last landing <相对时间>`（中文 `，最近一次落地 <相对时间>`，分隔符是横幅说明专用的消息，阶段计数之间仍是 ` · `）；阶段计数取所有未结束单元按看板阶段归类后的数量。存在关注项时标题为 `Waiting for you`（有待定事项）或 `Worth a look`，不显示零项。

流转条是 `<section class="flow" aria-label="Unit flow">`，五格按顺序排列，前四格对应 `Queued`、`In progress`、`In review`、`Ready to land` 的未结束单元，第五格为 `Landed today`；格间用 `aria-hidden="true"` 的 `.flow-arrow` 线段连接。每格是 `<button type="button" class="flow-cell" data-stage="<stage>" data-key="flow:<stage>" data-empty="true|false">`（`Landed today` 的 `data-stage="done"`），内有 `.flow-label`（含状态圆点）、`.flow-count` 和 `.flow-note`；`data-empty="true"` 表示这一阶段没有单元（`Landed today` 按近 1 天落地数判断），否则为 `false`。流转条画成线路：空站空心、有单元实心、警告站琥珀、终点站加圈，520px 及以下竖排；有警示或超长单元的阶段加 `data-tone="warn"` 并在 note 前显示 alert 图标（`aria-hidden="true"`）。各格 note 规则：`Queued` 写 `X ready · Y waiting on dependencies`，其中 `ready` 只数没有阻塞且不在排队的单元，`waiting on dependencies` 只数不在排队且仍有阻塞的单元；在排队的单元按等待种类另列，按 `load`、`conflict`、`external` 次序写非零的 `N waiting for machine load`、`N waiting because of a conflict`、`N waiting for an external condition`，一个单元开着多种等待时每种各计一次；有待定事项时追加 ` · D on a decision`，为空写 `Nothing queued`；`In progress` 有 `Returned` 或 running long 时按 `X returned · Y running long` 只列非零，否则写 `longest <最长停留时长>`，为空写 `Nothing in progress`；`In review` 写 `waiting up to <最长停留时长>`，为空写 `Nothing in review`；`Ready to land` 写非零的 `N on the train`（Boarded）、`N approved`（Approved）、`N unboarded`（Unboarded）用 ` · ` 连接，为空写 `Nothing ready`；`Landed today` 的计数对象是 `finished[]` 中 `kind === "unit"` 且 `status === "Landed"` 的条目，`Completed`、`Withdrawn` 的单元和任务不计；窗口都以接口的 `now` 为终点向前滚动，上界含 `now`：`.flow-count` 写 `ended_at` 在近 24 小时内的条数，`.flow-note` 写 `ended_at` 在近 1 小时和近 8 小时内的条数，三个数同一口径，近 1 小时不大于近 8 小时，近 8 小时不大于近 24 小时，没有落地的单元时都写 0；窗口不按日历日划分；边界按 `now − 窗口 ≤ ended_at ≤ now` 判定，恰好 1、8、24 小时前落地的单元计入，`ended_at` 晚于 `now` 的单元三档都不计，`ended_at` 解析不出时间的单元不计；`finished[]` 覆盖近 7 天，比窗口长，不需要另外请求数据。点击任一格切到 Work 的 Board 布局并更新地址，不请求数据（REQ-dashboard-047）。

待定事项条数同时决定浏览器标签标题：过滤后的未解决待定事项数 N 大于 0 时写 `(<N>) devflow Dashboard`，否则写 `devflow Dashboard`；标题不改变页面内其他内容，也不因刷新失败覆盖（REQ-dashboard-056）。

#### Needs you

Needs you 只在过滤后的 `waiting[]` 非空时出现，位于 Now 的状态横幅之后、流转条之前；没有待定事项时整个面板不渲染，也不出现空行，即使存在异常也不显示。面板是 `<section class="panel panel-needs" id="needs">`，`h2` 文字 `Needs you` 加 `.count`（待定事项条数），aside 固定为 `Answer in any session and quote the pending ID; the session records your decision.`。待定事项按 `raised_at` 早的在前（等得最久在前），时间相同保持接口顺序。最久等待的前 3 条直接以 `article.need` 全文展开，带稳定的 `data-focus-key="need:<project>:<id>"` 和 `data-render-key`；其余每条先以一行摘要显示，用可展开控件（button/summary 带 `aria-expanded`、`aria-controls`，稳定键 `need:<project>:<id>`）点开或键盘操作后显示同样的全文，摘要包含 `.need-head` 和问题，问题放 `question_html`，由样式截成两行，`title` 是源文字。剩余条目按每页 10 条分页（分页键 `needs`，`Show N more`/`N not shown`），展开的页码和单条展开状态在刷新、失败回滚和语言切换后保持。每条全文的内容为：

- `.need-head`：种类标签（`decision` 写 `Decision needed`，`blocker` 写 `Resolution needed`，其他写 `Pending item`），紧随其后的待定事项编号 `Pending <id>`（中文 `待定事项 <id>`，不带 `#`，`id` 为空时不显示），非单项目上下文时显示 `.project` 项目徽章，以及 `waiting <相对时长>`（从 `raised_at` 算起，不带 `ago` 词尾）。
- `h3.need-question`：问题，用 `question_html`，空时写 `Pending item`。
- `.need-context`：背景，用 `context_html` 放进块容器，存在时显示。
- `dl.need-fields`：`Options`（数组非空时按顺序列出可选项，每个 `li` 放 `options_html[i]`）、`Recommendation`（非空时显示，用 `recommendation_html` 放进块容器）、`Raised by`（提出人，空时写 `unknown`，若条目在等某个条目，则在同一项追加 ` · blocks <issue 链接> <标题>`）。
- `time[datetime]` 和 `title` 使用相对时间加完整本地时刻规则。

Needs you 不列出异常、不显示条数折叠标题；被待定事项挡住的单元仍在所在视图的 Tasks、Work Board 和 Plan 中显示挡住它的原因（REQ-dashboard-006、REQ-dashboard-011、REQ-dashboard-060）。

#### In flight、Tasks 和 Up next

Now 左栏三个面板自上而下是 In flight（`#flight`）、Tasks（`#tasks`）和 Up next（`#queue`）。

**In flight** 列出所有未结束且不在 Queued 阶段的单元。排序规则是：有警示（`Returned`、`Unboarded`）或超长（`long`）的在前，其次阶段从后往前（Ready to land 在 In progress 前），再按停留时间从长到短；先显示 15 行，其余按每页 25 行分页（分页键 `flight`，控件写明剩余数量；超过首屏时 aside 可写 `units that need a look come first` 和切到 Board 的链接，不改变排序）；列表顶部是 `aria-hidden="true"` 的 `.urow-head[data-mode="flight"]`，列名为空、`Unit`、空、`Status`、`Session`、`Time in status`。每行是 `.urow[data-mode="flight"][data-unit="<project>:<id>"][data-tone="warn|"]`，其中 `.urow-line` 的视觉高度由 `min-height: 38px` 控制，包含：

- 行首 `<button type="button" class="row-toggle" aria-expanded aria-label="Details for <issue label>" data-key="unit:<project>:<id>">`，内含 `aria-hidden="true"` 的箭头图标；按钮的有效命中区至少 24×24 CSS px（可见图标 16px，按钮和整行可在命中区内点击），焦点轮廓可见；点击整行非链接/非按钮区域或行首箭头切换该行。点击行内 issue、blocked 链接和等待链接不触发展开。
- issue 引用 `ref`（单项目上下文 `#N`，多项目 `repo#N`，完整 issue 在 `aria-label` 和 `title`）和标题 `.urow-text`（最多两行截断，`title` 为完整标题）。
- 状态胶囊 `pill(status)`（`Returned`、`Unboarded` 带警示样式、alert 图标和 `data-tone="warn"`；其余带圆点和阶段 `data-stage`）、会话名或 `unassigned`（`title` 写 `owner`/`assignee` 角色）、用时列。
- 用时列：被 blocked 时先写 `after`，再接等待目标 chips（最多 2 个，剩余的写 `+N`）和待定阻塞的 `a decision`/`N decisions` critical 标签，只有待定阻塞时写 `after a decision`；否则显示 `elapsedMeter`。`elapsedMeter` 在无停顿时长时写 `—`；没有平时用时时在时长后写 `no usual yet`，`title` 为 `No usual duration: fewer than 5 records for this phase`，不画量表；有平时用时时写已停留时长、`usual <duration>` 和量表 `.meter[role="img"]`，`aria-label` 为 `<elapsed> in this status, usually <usual> (<ratio>× usual)`，量表轨道从 0 到 5 倍、刻度画在 1 倍处，填充为 `min(100, ratio / 5 * 100)%`；不在排队且已达到 5 倍时整行加 `data-tone="warn"` 并在状态标签之后显示标签 `5× usual`（带 clock 图标，不单独靠颜色表达；`title` 和无障碍名称为 `Unusually long (5× usual)`）。
- 摘要 flag 标签：不在排队且达到 5 倍时带 clock 图标的 `5× usual`，`title` 和无障碍名称为 `Unusually long (5× usual)`；有等待时 `N waiting`；未 queued 且有未解决待定阻塞时 `needs a decision`。
- 展开的 `.urow-detail` 是 `dl.details`，逐项显示 `Task`（任务引用和标题，根级单元不显示）、`Owner` 或 `Assignee`（会话名）、`In this status since`（完整本地时刻）、`Usual duration`（`<duration> (median of N records)`，无平时用时写 `No usual duration, fewer than 5 records`，已结束且无平时用时不显示）、`Blocked by`（每个依赖目标显示引用、标题和当前状态胶囊，`blocked[].item` 非空时后接“ · ”和按 `blocked[].until` 写的一句话，例如 `waiting for it to land`（中文界面“等它落地”），不重复目标编号，不显示 `blocked[].text`，`until` 为空或不认识时不写这一句；`blocked[].item` 为空时显示 `blocked[].text`，不生成链接也不解析文字）、待定阻塞行（`Waiting for a decision` 或 `Blocked` 加说明文字）、`Open waits`（每条等待的种类、等谁或等什么、原因和已等时长；工作项上的等待前加工作项标题）以及 `Unblocks`（直接依赖它的未结束单元引用列表，最多显示前 24 个，其余只写 `and N more` 的数量）。已结束单元不渲染 blocked 和 waits。

In flight 为空时显示 `No unit is in progress, in review or ready to land.`（REQ-dashboard-010、REQ-dashboard-011、REQ-dashboard-020、REQ-dashboard-025、REQ-dashboard-057、REQ-dashboard-060）。

**Tasks** 常驻 Now，不折叠。面板 `#tasks` 的标题 `Tasks` 带任务行数 `.count`，aside 是 `Open plan` 按钮/链接（`data-key="tasks:open-work"`，切到 Work Plan），点击不触发行开合。每个没有结束的任务是 `article.task`，顺序按项目名和条目编号；任务行和最后的 `Units without a task` 行一起按首屏 6 行、每页 10 行分页（分页键 `tasks`，展开页码跨刷新、失败回滚和语言切换保持），每行：

- 头部 `.task-head`：issue 引用、标题（空时 `Untitled task`）、`owner <name>` 或 `no owner`。
- 进度 `.task-progress`：`.progress[role="img"][aria-label="<breakdown>; <landed> of <total> landed"]`（两段之间是分段分隔符，中文为全角分号），按 `all_units` 中每个单元在 Work Board 所在阶段画一段（阶段顺序 Done、Ready to land、In review、In progress、Queued、Other、Withdrawn），不靠颜色单独表达；其旁 `.task-landed` 写 `<strong>landed</strong> / total landed`，数值来自 `landed_units` 和 `total_units`；另有可见文字明细 `.task-foot`，内容与 `aria-label` 分解一致（例如 `2 done · 1 ready to land · 1 in progress · 2 queued`，没有单元时 `No units`）。
- 摘要 `.task-foot` 只保留一行数字与状态明细（与进度条 `aria-label` 同一口径，不再重复 `Unit status: ...` 行），以及任务最长依赖链 `N dependency step(s) to go`（`stepsLeft > 0` 时，取该任务未结束单元的最大依赖步数）。被挡住的单元不单独计数：单元行写 `after …`，流转条的 Queued 格写 `N waiting on dependencies`，任务行写依赖步数。
- 任务上开着的等待记录用 `waitLine` 显示：图标 `aria-hidden="true"`，等谁/等什么、原因和相对已等时长；工作项等待前加工作项标题。种类是 `load` 而且 `host_load1`、`host_cpus`、`host_mem_available_ratio` 都是数的，在原因之后加一段淡色文字，例如 `at registration: load 13.2 on 128 CPUs, 92% memory available`，负载照原值写，核数写整数，比例换成整数百分比；三个字段有一个是 `null` 的不写。所有用 `waitLine` 的地方都显示，包括 Now 的任务等待、单元行和单元明细，以及 Work 的任务等待（REQ-dashboard-020、REQ-ledger-106）。
- 任务行可展开，使用 `<button>` 或 `<details>` 带 `aria-expanded`、`aria-controls` 和稳定键 `task:<project>:<id>`；展开后列出 `all_units` 中全部单元（包括已落地、已完成、撤回），每行写 issue、标题、状态胶囊、会话、用时、等待记录和任务标记，被挡的单元与 In flight 一样用 `after` 和依赖目标的芯片代替用时，排队的单元写出等待文字（用 `units.js` 的 `waitPhrase` 现有文字，例如 `Waiting for machine load`，不新造），不写 `ready to start`，也不标 `5× usual`，说明文字只在该单元展开后的 `Blocked by` 明细里；类别 B 保留的“Tasks 展开后的全部单元”就在这里。刷新和失败回滚保持展开状态，新出现的任务行默认收起。
- `Units without a task` 是 Tasks 最后一行，仅在过滤后的 `active.units` 非空时出现；它显示 `N open`、按 `active.units` 计算的进度条和单行文字明细，可展开查看全部根级单元（`active.units` 加上 `finished[]` 中 `task` 为空且未在活动列表中出现的单元，按项目名和编号去重排序；含已结束单元）。没有任务也没有根级单元时面板正文显示 `No open task.`；不提供任务行与单元视图之间的行内跳转链接。

进度条保留 `role="img"`、`aria-label`、`title`、每段 `title` 和文字明细，窄屏自然换行不溢出；所有单元的等待计数与明细条数一致，为 0 时不显示计数（REQ-dashboard-008、REQ-dashboard-009、REQ-dashboard-020、REQ-dashboard-046、REQ-dashboard-057）。

**Up next** 列出 Queued 阶段的未结束单元，按依赖步数分组。依赖步数只由会话视图共用的 `blocked[].item` 计算，不解析 `blocked[].text`：先把所有未结束单元（任务下 `units` 加 `active.units`）按 `project + item.id` 建立索引；对每个 `kind === "dependency"` 且 `item` 是对象的阻塞块，建立指向活动单元的依赖边并记录直接 dependents；其余阻塞（`pending` 或 `item` 为空的依赖）放在 `pending` 中而不建立依赖边。然后对每个单元做带环保护的记忆化 DFS：不在 Queued 的单元和没有阻塞的单元步数为 0；Queued 且有阻塞的单元步数初始为 1，并取所有已知活动依赖单元的 `1 + rank(dep)` 的最大值；遇到环返回 0，循环依赖不无限递归。`ready` 定义为 Queued 且 `blocked.length === 0`。`unblocks N` 是直接依赖它的未结束单元数（`dependents.length`）。接口只给未满足的依赖，因此步数只反映尚未满足的部分。

面板 `#queue` 标题 `Up next` 带 queued 数，aside 为 `Queued units, in the order their dependencies allow`；内部分为三组，每组标题 `h3.group-title` 写组名、数量 `.count` 和说明，组内行按 `.urow[data-mode="queue"]` 渲染：

- `Dependencies met`（0 步，无阻塞）：说明 `nothing in the way, most unblocking first`；行按直接 dependents 数量从多到少、再按条目编号从小到大排序；先显示 8 行、其余按每页 20 行分页（分页键 `queue:ready`）；依赖已满足且不在排队的单元在行内先显示 `ready to start` 标签（带勾图标），在排队的单元在这个位置写它的等待文字（用 `units.js` 的 `waitPhrase` 现有文字，例如 `Waiting for machine load`，不新造），不写 `ready to start`；右侧显示 `unblocks N`。
- `Next`（1 步）：说明 `waiting only on units that are moving now`；行按 dependents 数量、条目编号排序；先显示 8 行、其余按每页 20 行分页（分页键 `queue:next`）；行内显示等待目标 chips（`after <issue>`，最多显示前若干个，余下 `+N`，有待定阻塞时显示决策标签，只有待定阻塞时写 `after a decision`）和 `unblocks N`。
- `Later`（≥2 步）：放在默认收起的 disclosure 中，稳定键 `queue:later`，摘要 `Later`、数量、`2 to <maxRank> dependency steps away`（最大步数为 2 时写 `2 dependency steps away`）；展开后按步数从小到大、同一步内 dependents 数量与编号排序；展开后先显示 20 行、每次再显示 20 行（分页键 `queue:later`）；展开状态、分页页码在刷新和失败回滚后保持。
- 队列每一行都可整行或行首箭头展开，明细用与 In flight 共用的 `unitDetails`（`Task`、`Owner`/`Assignee`、`In this status since`、`Usual duration`、`Blocked by`、待定阻塞、`Open waits`、`Unblocks`，其中 `Unblocks` 最多显示 24 个、其余只写数量）；等待目标只从 `blocked[].item` 生成链接和标题，`item` 为空时显示原文说明，不生成链接、不从文字解析编号。没有 queued 单元时显示 `Nothing is queued.`（REQ-dashboard-011、REQ-dashboard-020、REQ-dashboard-057、REQ-dashboard-060）。

#### Sessions

Now 右栏的 Sessions 面板（`#sessions`）列出满足任一收录条件的会话：是没结束的任务或单元的 owner 或 assignee，登记了不挂条目的开着的等待记录，或者最近 7 天登记过名字或记过账。按项目查看时，条目和等待只算这个项目的，登记名字只算默认项目是这个项目的会话，不看记账。已经[注销](../../glossary.md)的记录不进列表，也不读它的遥测和查询记录，不使 `N flagged` 增加；接手的会话照常列出，历史里显示名字的地方仍按编号查到注销的记录的名字（REQ-dashboard-063），需要关注的会话排在前面，不提供健康会话折叠；先显示 6 个运行中的会话，其余按每页 12 个分页（分页键 `sessions`，展开页码跨刷新、失败回滚和语言切换保持）；`offline_since` 不为 `null` 的会话不在这一页里，单列在后面的 `Offline` 组，组默认收起。Sessions 是右栏的最后一个面板。面板标题 `Sessions` 带全部会话数；有需要关注的会话时 aside 显示 `N flagged` 警告标签。排序规则：先按 `flagged` 降序，需要关注的在前，其余保持接口顺序；没有需要关注的会话时全部会话仍照接口顺序列出。需要关注的会话（页面的 `sessionNeedsAttention`）满足任一条件：`no_telemetry_received === true`；登记了开着的等待记录（`waits.length > 0`）；过滤后的 `owner_units` 或 `assignee_units` 中存在 `Returned` 或 `Unboarded` 的单元；`oldest_unoffered_at` 非空，且早于 `now` 超过 10 分钟（REQ-dashboard-016、REQ-dashboard-062）。“超过”是严格大于：恰好早 10 分钟的不标记，早 10 分钟零 1 秒的标记。`oldest_unoffered_at` 这一条陈述的事实是一条通知保存了 10 分钟以上，还没有哪份查询应答把它交给会话；没在运行的会话、没在查询的会话和一轮工作里长时间不查询的会话都满足它，条件不断言会话出了故障。已经交给会话而会话还没有确认的通知不是未交出的，不使会话被标记：会话取到通知之后的一轮工作里，这些通知一直是未读，`unread` 只显示，不进条件。条件只决定已经列出的会话放在哪一组，不因为有未读或未交出的通知而多列会话；`N flagged` 按同一个条件计数。没有会话时显示 `None`；只有离线的会话时不显示 `None`。

每个会话是一张可展开的紧凑卡片 `article.session[data-tone="warn"|""]`，带稳定键 `session:<name>`；卡片摘要显示：

- `.session-head`：需要关注时 alert 图标（`aria-label="Needs attention"`），否则 `aria-hidden="true"` 的状态圆点：运行中的卡片是绿色的 `dot live`，离线的卡片是中性色的 `dot offline`，不画 `dot live`；会话名；`active <相对时间>`（会话的最近活动：`registered_at`、`last_recorded`、`last_received` 和可选字段 `last_queried_at` 四个时刻中最晚的一个，由页面模型的派生字段 `lastActivity`（时刻和来源）给出，`null`、缺失和解析不出的不参与；四个都没有时写 `Never`；完整本地时刻和它来自哪一项写在 `title`）。
- `.session-load`：`assignee of N · owner of M`（没有负责的单元写 `no open units`），以及各状态单元数量（按阶段顺序的紧凑胶囊，胶囊旁写数量，不逐条列出单元标题）。按 `assignee_units` 计数的会话，`Dispatched` 和 `Approved` 两个胶囊的数量后面写其中等得最久的一个单元的相对时间，复用消息 `{n}, oldest {value}`（中文 `{n}，最早 {value}`），例如 `Dispatched 2, oldest 3h ago`；时间从单元的 `status_at` 算起，`<time>` 的 `title` 写完整的本地时间；`In progress` 和其他状态的胶囊只写数量，按 `owner_units` 计数的会话不写时长。
- `.session-meta` 是两列字段表 `dl.details`，每行是 `div.detail-row` 里的标签 `dt` 和值 `dd`；可选字段缺失时省略整行，不报错、不显示空标签、不影响其他行。运行中的卡片依次是 `Telemetry`（有遥测时，值为 `<相对时间>`）、`Last queried`（可选字段 `last_queried_at` 存在时，值为 `<相对时间>`，为 `null` 时写 `Never`，完整本地时刻在 `title`）、`Wake`（可选字段 `wake` 存在时，值为 `subscription`、`peers`、`ineffective`、`none` 之一，不翻译）、`Unread`（总是显示，N 取必有字段 `unread`，值写 `N`，N 大于 0 时写 `N, oldest <相对时间>`，中文 `N，最早 <相对时间>`，相对时间取 `oldest_unread_at`）。中文标签依次是 `遥测`、`最近查询`、`唤醒`、`未读`。相对时间的写法与 `Last queried` 的值相同：从接口的 `now` 算起、按界面语言格式化，放在 `time` 元素里，`datetime` 是 RFC 3339 值，完整本地时刻在 `title`；标签和值的文字由显式消息键生成，中英文资源各有一条。
- `.session-flags`：按条件显示标签 `No telemetry received`、`N open wait(s)`、`N returned or unboarded` 和 `Notifications not offered for over 10m`（中文 `超过 10 分钟未交出通知`，条件是 `oldest_unoffered_at` 距 `now` 严格大于 10 分钟；警告样式，带文字）；状态横幅的关注项种类不变。
- 登记了不属于任何条目的开着的等待记录时，每条用 `waitLine` 显示种类、等什么、原因和已等时长，最多逐条画 3 条，其余写 `and {n} more`（与单元明细 Unblocks 的写法相同）；`N open wait(s)` 标签和需要关注的判定按全部等待计数，不按画出的条数；有等待的会话排在需要关注的前面。
- 展开明细（button/summary 带 `aria-expanded`、`aria-controls`，稳定键 `session:<name>`）：依次显示 `Name registered` 的完整本地时间（从 `registered_at` 解析，空时写 `—`）和 `Last recorded` 的完整本地时间（从 `last_recorded` 解析，空时写 `Never`），保留类别 B 的会话登记名字时间；明细展开状态刷新后保持，新出现的卡片默认收起。

`Offline` 组：`offline_since` 不为 `null` 的会话在面板里单列一组，位置在运行中的会话和它们的分页控件之后；组稳定键为 `sessions:offline`，用 `now.js` 的 `expandableDisclosure` 包住（摘要带 `aria-expanded`、`aria-controls`），默认收起，摘要写 `Offline` 和离线会话个数 `.count`，收起时 `aria-expanded` 为 `false`，组内不画卡片；展开状态跨刷新、失败回滚和语言切换保持。收起不藏需要关注的会话：离线的会话不计入 `N flagged`、不进关注项，需要关注的会话都在运行中的会话里，所以这个组不属于健康会话折叠。展开后组内的会话同样先显示 6 个、每页 12 个分页，分页键 `sessions-offline`，展开页码跨刷新、失败回滚和语言切换保持，不与 `sessions` 共用页码；组内保持接口顺序。没有离线的会话时没有 `Offline` 组，面板与只有运行中的会话时相同。离线的卡片用同样的 `article.session` 结构，差别如下：

- `data-tone` 为 `""`，不带 warn；`.session-flags` 不显示，不显示 `No telemetry received` 等关注标签；离线的会话不计入 `N flagged`，不使状态横幅的 `telemetry` 关注项增加。
- 离线卡片的 `.session-meta` 字段表依次是 `Offline since`（中文 `离线时间`）、`Last call`（中文 `最近调用`），之后是其他行，最后是 `Unread`；两个时间值的写法与 `Last queried` 的值相同，完整本地时刻在 `title`。`last_call_at` 为 `null` 时 `Last call` 的值写 `unknown`（中文 `未知`），不写 `Never`，因为 `null` 表示时刻不知道，不是没有调用过。
- 名下的单元、等待和 `Unread:` 照其他卡片的写法。

只登记名字、没有登记过账的会话也列出，标题行的最近活动取其余三个时刻中最晚的一个；`last_recorded` 和 `registered_at` 都按浏览器本地时间格式化；中文界面把 `Last recorded` 写作“最近记账”，Audit 异常卡片明细里的同一标签相同；满 10 分钟未收到遥测的会话标 `No telemetry received`，只陈述事实，不是异常。没有健康会话折叠，也没有“No sessions need attention.”替代列表（REQ-dashboard-016、REQ-dashboard-021、REQ-dashboard-022、REQ-dashboard-053、REQ-dashboard-061、REQ-dashboard-062）。

#### Merge train 摘要

Now 右栏的 Merge train 摘要为 `<section class="panel panel-trains now-block" id="trains">`，标题 `Merge train`，不折叠；aside 是 `Details` 按钮（中文“详情”，稳定键 `trains:open-work`），打开 Work 的 Board 布局并把焦点和滚动移到 Work 的 `#trains`，像其他视图链接一样写入浏览器历史（地址写 `view=work`、不带 `layout`，带 `project` 时保留项目）。摘要只读取 fleet 和 report，不请求 TrainView；缺省配置启用 observe 与 train，摘要默认就有数据；`observe.metrics` 缺省关闭不影响摘要；显式设置 `observe.enabled: false` 时 observe 接口返回 404，摘要把 404 当作预期的不可用状态，不显示内部错误，不写控制台错误，也不伪造数据。摘要只读，不写账、observe 数据或本地存储。

摘要的请求、JSON 解析、schema 校验、超时和错误文字按“Merge train 面板使用的 observe 接口”和 REQ-dashboard-051 处理；没有登记项目时写 `No projects registered.`（不发 observe 请求），fleet 没有 target 时写 `No trains configured.`，fleet 失败写 `Train status unavailable: <错误文本>`，report 失败写 `Recent landings unavailable: <错误文本>`，有旧内容时保留旧内容并显示 stale；显式关闭 observe 时按 REQ-dashboard-052 显示安全不可用。摘要的 stale 说明只看 fleet 和 report 这两路是否失败；Work 面板的 target 详情失败不让摘要显示 stale。项目组次序、多项目时的项目名 `h3`、空闲 target 折行以及上述空状态、失败和不可用文字与 Work 面板出自同一段组级代码；状态横幅的合并列车关注项指向 Work 的 Board 布局并聚焦 Work 的 `#trains`，写法与 `Details` 相同。

全部项目视图按状态最差的项目在前分组，多个项目时项目组先显示 3 个、其余按每页 5 个分页（分页键 `trains-summary`，展开页码跨刷新、失败回滚和语言切换保持），单项目视图只显示该项目且不重复项目名。摘要和 Work 面板的分页键分开（`trains-summary` 和 `trains`），各自的展开页码互不影响。项目组内 target 按状态严重程度排列，空闲 target 的折叠规则与 Work 面板相同。每个非折叠 target 一行 `div.train.train-line[data-render-key="train-line:<project>:<target>"]`，依次是：

- `.train-name`：target 名，空时 `—`，超长截短，完整名字在 `title`。
- 状态胶囊 `.state[data-tone]`：文字和色调与 Work 面板相同（`Paused`、`Broken`、`Failed`、`Running`、`Idle`、`Disconnected`），critical、warn 带警示图标，其余带圆点。
- `N open, M failed`：取 fleet 的 `open_segments` 和 `failed_segments`，两项为 0 也写明。
- `Last landed: {value}`（中文 `最近落地：{value}`）：取该 target 在 report 的 `targets[].landed[]` 中最新的有效 `landed_at` 对应的相对时间，经 `timeInfo`、`timeNode` 写成 `<time>`，完整本地时刻在 `title`；report 窗口（`observe.report-window`，缺省 24 小时）内没有落地时写 `—`。

每行没有展开控件，也没有 `Source`、`Head`、`Observed`；摘要不显示队列、TrainView 详情和 Recent landings。report 的 `errors[]` 每个失败 target 写一行 `<target>: recent landings unavailable`（target 为空写 `unknown target`），不影响其他 target。摘要的快照不读 target 的 `detail`、`loading`、`detailError`，TrainView 应答不改变摘要的签名。

#### Merge train

Merge train 面板位于 Work 的 Board 布局、Board 面板上方，整宽显示，`<section class="panel" id="trains">`，标题 `Merge train`，不折叠。缺省配置启用 observe 与 train，面板默认就有数据；`observe.metrics` 缺省关闭不影响面板读取 fleet、report 和 TrainView。显式设置 `observe.enabled: false` 时 observe 接口全部返回 404，面板把 404 当作预期的不可用状态，不显示内部错误，不写控制台错误，也不伪造数据。面板只读，不写账、不写 observe 数据、不写本地存储，不新增 dashboard 服务端接口或路由（REQ-dashboard-001、REQ-dashboard-051、REQ-dashboard-052）。

数据获取与刷新：每次成功取得 `/api/v1/dashboard` 数据后，页面触发 Merge train 刷新；上一次 Merge train 刷新未结束时跳过本轮；dashboard 请求失败或跳过时不刷新 Merge train。全部项目视图并发请求每个已登记项目的 fleet 和 report，单项目视图只请求选中的项目；没有项目或未知项目不发 observe 请求。每次请求是 `GET`、`cache: "no-store"`、只设置 `Accept: application/vnd.devflow.observe+json; version=1`、10 秒超时、不带会话/ Cookie/ Authorization、不写。对每个项目，fleet 和 report 各自成功或失败、互不隐藏；每个项目独立保留 fleet、report、target 详情、错误和更新时刻，同名 target 在不同项目下互不影响。关键取数变化是：

- 对 fleet 中 `open_segments > 0` 或 `failed_segments > 0` 的 target，每轮刷新都请求 `GET /api/v1/observe/trains/<target~encoded>?project=<encoded>`，并把返回的 `segments[]` 队列直接显示在 target 行下，不需要用户先展开。
- 其他 target 不主动请求 TrainView；用户展开该 target 时才按需请求详情。
- 已经展开或已有详情的 target，在后续刷新时按既有语义重新请求；同一 `project + target` 的进行中请求合并；单个 target 详情失败不影响其他 target。详情键为 `train:<project>:<target>`。
- 请求、JSON 解析、schema 校验、超时和错误文字按“Merge train 面板使用的 observe 接口”和 REQ-dashboard-051 处理；任一请求失败时保留该项目该数据流上一次成功的内容，并显示 stale 文案和安全错误文本，恢复成功后清除错误和 stale；空数据按空状态显示，不伪造数据。

全部项目视图按项目分组显示，项目组按状态最差的项目在前：有失败合并段的项目优先，其次按 target 状态严重程度（critical、warn、active、idle），同档保持接口 `projects[]` 顺序；多个项目时项目组先显示 3 个，其余按每页 5 个分页（分页键 `trains`，展开页码跨刷新、失败回滚和语言切换保持），单项目视图只显示该项目且不重复项目名。每个项目组显示项目名 `h3`（单项目视图不显示）和 target 列表；`Recent landings` 不放在各项目组内，而在所有项目组之后统一显示。没有登记项目时面板正文显示 `No projects registered.`（不发 observe 请求）；fleet 没有 target 时显示 `No trains configured.`；没有落地时显示 `No recent landings.`；初始/加载 target 详情时显示 `Loading train details...`。

项目组内 target 按状态严重程度排列（critical、warn、active、idle；同档保持 fleet 的 target 顺序）。空闲 target 指状态为 `Idle` 且 `open_segments` 和 `failed_segments` 都为 0 的 target；多个项目在屏或一个项目内 target 超过 3 个时，空闲 target 不单独占行，而是折成 target 列表末尾的一行，只写数量和名字（名字按一个字符串截短，完整名字在 `title` 中，文案如 `N idle targets: <names>`）；只有一个项目且 target 不超过 3 个时不折，空闲 target 与其他 target 一样显示行。折成一行时该行仍可访问，不提供展开详情；target 名超长时截短并保留完整 `title`。

每个非折叠 target 是 `article.train[data-key="train:<project>:<target>"][data-project][data-target]`：

- 头部 `.train-head` 显示 target 名（空时 `—`，超长截短，完整在 `title`）、状态胶囊 `.state[data-tone]`、队列 `.muted`（固定写 `<open_segments> open, <failed_segments> failed`，两项为 0 也写明）；target 状态标签按优先次序：`paused === true` 或 `phase === "paused"` 写 `Paused`（优先于 broken），`broken === true` 或 `phase === "broken"` 写 `Broken`，`phase === "failed"` 写 `Failed`，`phase === "running"` 写 `Running`，`phase === "idle"` 写 `Idle`，`phase === "unknown"` 或其他值写 `Disconnected`。状态胶囊带可见文字和圆点/警示图标，不靠颜色单独表达。
- `train-meta` 写 `Source: <source>`（source 非空时）、`Head: <head>`（完整文本，空时 `—`）和 `Observed: <相对时间>`（`observed_at`，空或无效时 `—`，完整本地时刻在 `title` 和明细中）。
- busy target 行下直接渲染队列；所有非折叠 target 都有展开控件（button/summary 带 `aria-expanded`、`aria-controls`，稳定键 `train:<project>:<target>`），展开后加载/显示完整 TrainView 详情；已展开状态刷新后保持，收起不影响其他 target。
- 排队的合并段先显示失败的全部合并段和队首 3 个非失败合并段（多项目视图队首 1 个），其余按每页 10 个分页（分页键 `segments:<project>:<target>`，展开页码跨刷新、失败回滚和语言切换保持）；每个合并段直接显示合并段标签（`tag`，空时 `segment <id>`；逐字为 `#<正整数>` 时换成 issue 链接，写法同 `ref()`：单项目 `#N`、多项目 `repo#N`）、紧接着的 `PR #<check_pr>` 链接（`check_pr` 为 null 时不画；地址由页面按项目名拼出，项目名不是 `owner/repo` 时只显示文字）；两个链接都新开页，带 `rel="noopener"` 和唯一焦点键、按当前语言翻译的状态/阶段标签（`state || phase || "queued"`，走 `t()`，`failure` 时 critical）、已排时长 `dur(age_seconds)`、提交会话 `requested_by`，以及阻塞说明（完整内容在 `title`）和失败摘要；阻塞说明在 `blocker.reason` 为 `predecessor_not_landed` 且 `blocker.detail` 是正整数字符串时写“等 {前序段} 落地”（`Waiting for {segment} to land`），`{segment}` 按次序取：前序段（同一 TrainView 的 `segments[]` 里编号为 `detail` 的合并段）的标签逐字为 `#<正整数>` 时是 issue 链接，否则前序段 `check_pr` 为正整数时是 `PR #<check_pr>` 链接，都没有或找不到前序段时是“合并段 66”（`segment 66`）；其他原因和不是正整数字符串的 `detail`：`blocker.detail` 是字符串时照原样显示（空白字符串队列行不显示该阻塞说明），其余形状写通用兜底文字，任何值都不显示成 JSON 文本；失败摘要取 `failure`，`checks[]` 里不重复的检查名用列表分隔符连接，有失败测试时接上第一条失败测试名，多于一条时注明还有多少条，`attempts` 大于 1 时注明第几次尝试，`failure` 是字符串时照原样显示，结构不认识时显示通用的 `Failed`（翻译）；摘要太长时截短，完整摘要放在 `title`，不显示 JSON 文本；没有合并段写 `No queued segments.`。
- 展开详情按 TrainView 显示字段，各字段写成两列字段表 `dl.details` 的行，每行是 `div.detail-row` 里的标签 `dt` 和值 `dd`：状态（值是状态胶囊）、`Head`、`Next base`、`Observed` 四行，`Head` 和 `Next base` 的值用等宽字；`paused` 非空时写 `Paused since`（`<本地时间>`）和 `Reason`（`<reason 或 —>`）两行；`breakage` 非空时写 `Breakage since`（`<本地时间>`）、`Last passed`（`<last_passed 原文或 —>`）和 `Failing`（`<failing 是检查对象数组时显示检查名和失败测试，空数组 —，其他形状写通用兜底文字>`）三行；`Queued segments` 为 `segments[]` 的每条各是一张字段表，行依次为 `Position`、`Segment ID`、`Kind`、`State`、`Phase`、`Tag`、`PR`、`Requested by`、`Age`（空值 `—`；`Tag` 的值逐字为 `#<正整数>` 时是 issue 链接，写法同队列行，其他照原文；`PR` 的值是 PR 链接；标签和值各用显式消息键；State 走 `t()`，Age 用当前语言时长格式，例如中文 `9 分钟`，不带括号秒数）；`failure` 非空时在字段表末尾接着写 `Failed checks`、`Attempts`、`Changed files` 三行，`Failed checks` 按 `checks[]` 每个失败检查一项，写检查名，`log_url` 或 `target_url` 是 http(s) 地址时做成在新页打开、带 `rel="noopener"` 的链接，后面列失败测试名，`Attempts` 取 `attempts`，`Changed files` 取 `diff_file_count`，不列 `diff_files` 的文件清单，`failure` 是字符串时照原样显示，结构不认识时显示通用的 `Failed`（翻译）；字段表之后显示 blocker，写 `Blocker reason: ...; Detail: <detail 内容或 —>`（前序原因且 `detail` 是正整数字符串时，“Detail”位置写队列行的同一个短语“等 {前序段} 落地”；`detail` 是字符串时照原样显示（空白字符串写 `—`），其余形状写通用兜底文字，不显示 JSON 文本），不再单独写 `Failure: <failure 文字>` 一行；`Resources` 为 `resources[]` 的每条各是一张字段表，行依次为 `Pool`、`Kind`、`Online`、`Busy`、`Pending`、`In progress`、`Max concurrent jobs`（空写 `unlimited`）和 `Available`（空写 `—`）；没有资源写 `No resource status.`；所有字符串和数字原样作为文本插入，对象和数组写通用兜底文字，不显示成 JSON 文本，空值写 `—`。详情失败写 `Train details unavailable: <错误文本>`，404 写 `Train details unavailable: Trains data unavailable.`；类别 B 保留的 `Next base`、暂停/断枝明细、`Resources`、合并段 `Position`/`Segment ID`/`Kind`/`Phase` 就在展开详情里。

`Recent landings` 位于所有项目组之后、面板底部，用 `<details>`/`<summary>` 实现并默认关闭，展开键 `trains:recent-landings`，展开状态与离线会话组一样存在页面的界面状态里，刷新和切换语言后保持；`summary` 写标题 `Recent landings`（超过 5 条时旁边写 `<N> in the report window`），展开后显示以下列表或空状态。数据取自各可见项目 `/api/v1/observe/report?project=<encoded>` 的 `targets[].landed[]`，跨项目汇总后按 `landed_at` 从新到旧排序，时刻缺失或无效的排在最后，跨项目合计最多显示 5 条；每条 `li` 压成一行，依次显示标签（空时 `—`；逐字为 `#<正整数>` 时换成 issue 链接，不带 PR 号）、项目与 target（单项目只写 target，多项目写仓库名与 target，仓库名超长截断）、检查请求或合并段（`check_pr` 为正整数时是 `PR #<check_pr>` 链接，新页打开且带 `rel="noopener"`，地址由页面按项目名拼出，项目名不是 `owner/repo` 时只显示文字；`check_pr` 为 null 时写 `segment <id>`，中文“合并段 <id>”，编号为空写 `—`）、落地相对时间（空/无效时 `—`，完整本地时刻在 `title`）和按当前语言显示的时长（`dur()`；中文写 `9 分钟`，不再写逐项标签和冒号，也不加括号秒数）。没有落地写 `No recent landings.`；report 的 `errors[]` 每个失败 target 写一行 `<target>: recent landings unavailable`（target 为空写 `unknown target`），不影响其他目标的落地；report 的 `total`、`voided`、`breakages`、`performance` 和 `has_more` 不展开。页面不传 `since` 或 `target`，使用服务端 `observe.report-window`。

fleet 失败写 `Train status unavailable: <错误文本>`，report 失败写 `Recent landings unavailable: <错误文本>`，target 详情失败写 `Train details unavailable: <错误文本>`，三者互不隐藏；有旧内容时保留旧内容并显示 `Stale data, last updated <浏览器本地时间>` 与安全错误文本，恢复成功后清除。fleet 返回的单个 target `phase=unknown` 时该 target 显示 `Disconnected`，其他 target 照常显示；项目组中 fleet 无 target 时显示 `No trains configured.`。显式关闭 observe 时 fleet 和 report 都返回 404：没有旧内容且项目的 fleet 和 report 都不可用时，项目组只显示 `Trains data unavailable.`（全部项目都如此时整个面板只显示这一行）；只有 fleet 404 写 `Train status unavailable: Trains data unavailable.`，只有 report 404 写 `Recent landings unavailable: Trains data unavailable.`，另一侧数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明，不显示 `Unexpected observe response`、`HTTP 404`、`urn:devflow` 或 `Request failed`，不写控制台错误。observe 客户端模块加载失败时同样显示 `Trains data unavailable.`，其他面板继续工作，下一次成功的 dashboard 刷新再重试（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051、REQ-dashboard-052）。

#### Work Board 和 Plan

Work 视图的 Board 是五列看板，全部列默认展开，没有列切换按钮或单独的阻塞汇总区域；列从左到右是 `Queued`、`In progress`、`In review`、`Ready to land` 和 Done 列（标题随所选天数写 `Done, last day` 或 `Done, last N days`，中文“近 1 天结束”“近 N 天结束”），有不在状态映射里的单元时在最后追加 `Other` 列，没有未知状态时不显示 `Other`。状态映射为：`Queued` 对应 `Created`、`Dispatched`、`Reopened`，列内按 `Dispatched`、`Reopened`、`Created`；`In progress` 对应 `In progress`、`Returned`，按 `Returned`、`In progress`；`In review` 对应 `Submitted`；`Ready to land` 对应 `Approved`、`Boarded`、`Unboarded`，按 `Boarded`、`Unboarded`、`Approved`；Done 列对应 `Landed`、`Completed`、`Withdrawn`，按结束时间从近到远，再按项目和编号。Queued 列把没有阻塞的单元排在前面，再按依赖步数升序、直接 dependents 数量降序、条目编号升序；其他未结束列把需要留意的单元（`Returned`、`Unboarded` 和不在排队且达到 5 倍平时用时的超长单元）排在前面，其余按上列状态次序、同状态按条目编号从小到大；列次序不因优先级或 blocked 改变。`Other` 列按条目编号、再按项目，颜色使用灰暗中性色并满足 AA 对比度。列头 `.board-note` 在有被挡单元时写 `N waiting on dependencies`。Done 列用 `finished[]` 中结束时间 `ended_at` 落在窗口内的条目，窗口起点是接口的 `now` 减 N×24 小时，N 是所选天数（1、3 或 7，默认 1，状态键 `done-days`），`ended_at` 恰好等于起点的计入，窗口不设上界，`ended_at` 解析不出的条目不显示；列标题、数量、分页和剩余数量的悬停提示都按过滤后的条目。卡片摘要写状态、结束多久、负责的会话（有会话时）和所属任务（`task` 加用 `finished[].task` 生成的任务 issue 链接，例如 `task app#9`），Done 卡片没有展开明细，不是可操作的控件；已结束任务本身显示 `task` 标签；`finished[].task` 为空时不显示任务标记；服务端按 7 天返回 `finished[]`，最多 7 天的选择都在已返回的数据内，页面按 `ended_at` 过滤，不为此新增请求或查询参数；Now 的 Latest 和状态横幅仍用全部 `finished[]`。天数选择只存在页面内存的 ui 状态里，跨自动刷新、切换视图、切换语言、出错回滚和 Board 与 Plan 来回切换保持，重新加载页面回到 1 天，不写地址和存储，切换不重新请求 `/api/v1/dashboard`（REQ-dashboard-014、REQ-dashboard-017、REQ-dashboard-024、REQ-dashboard-026、REQ-dashboard-043、REQ-dashboard-060）。

Board 的 DOM 是 `div.board[data-scroll="board"]`，每列是 `<section class="board-column" data-stage="<stage>" data-empty="true|false" aria-label="<列名>, <数量>">`（无障碍名称各部分之间的分隔来自消息目录，英文 `, `，中文全角 `，`，与同类项列举用的分隔不是同一条），头部 `.board-head` 有状态圆点、`h3` 列名、`.count` 数量和可选 `.board-note`；正文 `.board-cards` 使用统一分页组件先渲染前 8 张卡片，其余按每页 24 张展开（分页键 `board:<stage>`，控件只占一行，写 `Show N more` 和 `M not shown`；剩余卡片按状态的数量用当前语言的分隔符连成一句，例如 `1 Landed · 1 Submitted`，写在控件的 `title` 中作为悬停提示和无障碍说明；展开页码刷新、失败回滚和语言切换后保持）；空列显示 `<p class="empty">None</p>`，不显示卡片或展开控件。桌面看板保持单行布局并允许内部横向滚动，窄屏页面无横向溢出，不新增移动端断点、列标签页、scroll-snap 或触摸目标专项要求。

Board 卡片 `.card[data-key="card:<project>:<id>"][data-unit][data-tone="warn|"]` 可点击整张卡片或用键盘 Enter/Space 展开，`role="button"`、`tabindex="0"`、`aria-expanded`、`aria-label="<完整 issue 和标题>, <状态>"`（有长时标签时末尾再接 `, Unusually long (5× usual)`，分隔同列的 `aria-label`），明细容器 `.card-detail` 默认 `hidden`。摘要显示 issue 链接和标题、状态胶囊（`Returned`/`Unboarded` 警示样式带图标和文字）、会话或 `unassigned`、`elapsedMeter`（被 blocked 时改为 `after` 加等待目标 chips，只有待定事项时写 `after a decision`；依赖已满足且不在排队时显示 `ready to start` 标签，在排队的单元在这个位置写它的等待文字（用 `units.js` 的 `waitPhrase` 现有文字，例如 `Waiting for machine load`，不新造），不写 `ready to start`；已结束卡片显示结束时间），以及非零的 `M waiting` 计数和带时钟图标的 `5× usual` 标签（未结束、未 blocked、不在排队、达到 5 倍平时用时，`title` 写 `Unusually long (5× usual)`）；卡片不显示 `N blocked` 计数和项目徽章，多项目时 `repo#N` 已带仓库名；摘要里等待计数与明细条数一致，为 0 时不显示。`Boarded` 单元卡片的合并段有检查 PR 时，摘要在已上车时长旁显示 `PR #<check_pr>` 链接：从已经取到的 TrainView 中按同一项目、合并段 `tag` 逐字等于 `#<单元 issue 号>` 匹配，有多个时取合并段 `id` 最大的未结束合并段，找到且 `check_pr` 为正整数时显示；地址和写法与 Merge train 面板队列里的 PR 链接相同（项目名不是 `owner/repo` 时只显示文字），新开页，带 `rel="noopener"` 和唯一焦点键，点击链接不展开卡片；找不到、`check_pr` 为 null 或 TrainView 尚未取到时都不显示，也不显示占位。卡片不显示排队位置和检查结果（REQ-dashboard-017）。展开明细 `.card-detail` 用 `dl.details` 显示 `Task`（任务链接和标题，根级不显示）、`Owner`/`Assignee`、`In this status since`、`Usual duration`、`Blocked by`（`blocked[].item` 的链接和标题或 `blocked[].text` 原文）、待定阻塞、`Open waits`、`Unblocks`；类别 B 和 REQ-dashboard-025 的任务标记、blocked、等待和完整字段都放在这里。卡片之间的展开状态独立，用 `data-key`/`data-focus-key` 保持，刷新失败时回滚保持；点击内部链接不触发展开，展开后在明细 `.card-detail` 里按下的点击或拖选，无论在明细里还是明细外松开，都不收起卡片。卡片带 `data-task-key` 或 `data-root-unit="true"` 与 Tasks 行一致，不提供独立详情按钮（REQ-dashboard-014、REQ-dashboard-025、REQ-dashboard-040、REQ-dashboard-043）。

Plan 布局按任务分组，每个任务一组，Root `Units without a task` 也作为一组；任务和 Root 组一起按首屏 10 个、每页 10 个分页（分页键 `plan:tasks`），缺省只展开一个任务（优先有在途单元的任务，否则第一个任务；选定的默认任务刷新后保持，不在当前任务列表里时按同一规则重新选定；已展开过的状态优先于默认），其余任务每个折成一行摘要，点开或键盘展开后显示该任务的计划。任务组头部 `.plan-task` 写任务引用、标题、owner、进度条、`landed / total landed`、文字明细和 `N dependency step(s) to go`（`stepsLeft > 0` 时）；不属于任务的那一组摘要只有一行，写 `Units without a task` 和 `N open`，没有任务引用、owner 和进度条；组的展开控件带稳定键 `plan:task:<project>:<id>`（Root 组 `plan:task:root`）和 `aria-expanded`、`aria-controls`，刷新、失败回滚和语言切换后保持展开状态，新出现的任务默认收起；全部项目视图和每个单项目视图各自保存展开状态和默认任务，互不影响。每组用 `.plan` 和 `.plan-grid[data-scroll="plan:<first unit key>"]` 显示列：

- `Moving now`：不在 Queued 阶段的单元（in progress、in review、ready to land），说明 `in progress, in review, landing`。
- `Dependencies met`：Queued 且无阻塞（0 步）的单元，说明 `nothing in the way`。
- `Step 1` 到 `Step n`：Queued 且依赖步数为对应值的单元，只显示存在的步；Step 1 说明 `after the units moving now`，Step k 说明 `after step <k-1>`。列内单元按直接 dependents 数量从多到少、再按编号排序，选中单元时选中单元和与它有依赖关系的单元排到最前面；n 取该组单元的最大步数。每个步骤列按首屏 10 个、每页 20 个分页（分页键 `plan:<task key>:<group>`，展开页码跨刷新、失败回滚和语言切换保持）；没有单元的组显示 `No open unit.`。

每个节点是 `<button type="button" class="plan-node" aria-pressed="true|false" title="<完整 issue> <标题>" data-key="plan:<project>:<id>" data-unit="<project>:<id>" data-stage="<stage>" data-tone="warn|" data-relation="selected|blocker|dependent|">`，内容依次为 head（圆点、`#N`/`repo#N`、可选 `unblocks N`）、标题、meta（状态 · 会话）。任务内的节点写 `#N`；不属于任务的节点在多项目视图写 `repo#N`，放不下时只截短仓库名并带省略号，号码始终完整。会话名放不下时整个折到 meta 的下一行，比节点还宽时才在名字内部断开，不截短。超长单元的节点只有琥珀色左边条，另带一段只给读屏软件的 `Unusually long (5× usual)`。点击节点选中或再次点击取消选择，选择状态在自动刷新和语言切换后保持，新出现的节点默认未选中；选择单元后，沿 `unit.deps[].unit` 递归收集所有直接和间接依赖它的单元标为 `blocker`，沿 `unit.dependents` 递归收集所有直接和间接依赖它的单元标为 `dependent`，环保护避免重复；其余节点 `data-relation=""` 并在选中时变淡：不用不透明度，标题用 `--ink-2` 且不加粗，底色 `--surface-2`，边框用最浅的 `--line`，状态圆点统一用中性灰 `--stage-other`，文字对比度保持至少 4.5:1。下方 `.plan-selected` 的头部依次是选中单元的引用、标题、状态胶囊、超长单元带时钟图标的 `5× usual`（悬停提示和无障碍名称写 `Unusually long (5× usual)`）、靠右的图例（`must finish first` 为 blocker、`waits for this` 为 dependent）和 `Clear selection` 按钮，按钮在最右，其下是与单元行相同的明细（`Task`、`Owner`/`Assignee`、`In this status since`、`Usual duration`、`Blocked by`、待定阻塞、`Open waits`、`Unblocks`，其中 `Unblocks` 最多显示 24 个、其余只写数量），`Clear selection` 或再次点击节点清除选择。Plan 的布局、任务展开、分页和选中不新增请求，`layout=plan` 写入地址，刷新和书签保持 Plan 布局及相关选择状态；没有任务和根级单元时显示 `No open task.`（REQ-dashboard-058、REQ-dashboard-060）。

#### Decisions

Decisions 位于 Audit 左栏，`<section class="panel" id="decisions">`，默认展开，不显示条数折叠标题。面板头 `h2` 为 `Decisions`，aside 依次显示更正计数标签（`N corrected`，只统计 `corrected_at` 非空的决策）、天数选择和分类筛选 `.segmented[role="group"][aria-label="Decision category"]`。筛选按钮 `All`、`User`、`Agent`、`Dismissals` 是 `type="button"`，带 `aria-pressed`、计数 `.count`、`data-key="decision-filter:all|user|agent|anomaly_dismissal"`；筛选状态只保存在按钮 `aria-pressed`、分组显示和内存中，刷新后保持，不重新请求、不重新渲染整页、不写存储、不改地址。天数选择是 `.segmented[role="group"]`，按钮 `.seg[type="button"]` 带 `aria-pressed`、`data-key="decision-days:1|3|7"`，文字 `1 day`、`3 days`、`7 days`，默认 1 天，状态键 `decision-days` 与收敛窗口、Done 列的状态键各自独立。页面只显示作出时刻 `at` 落在窗口内的决策，窗口起点是接口的 `now` 减 N×24 小时，N 是所选天数，`at` 恰好等于起点的计入，窗口不设上界，`at` 解析不出的决策不显示；过滤只看 `at`，作出早于窗口、更正落在窗口内的决策不显示；服务端按 7 天返回 `decisions[]`，页面在其中过滤，不新增请求或查询参数；分类计数、更正计数、分组和异常说明批次都按过滤后的决策算。按决策数组缓存的分组结果，缓存判定含所选天数和窗口起点；渲染签名只含所选天数和过滤后的决策，不含 `now` 和窗口起点（REQ-dashboard-044）。天数选择只存在页面内存里，跨刷新、切换视图、切换语言和失败回滚保持，重新加载页面回到 1 天，不写地址和存储。所选天数内没有决策时仍显示筛选器和 `None` 空状态，不显示条数折叠标题（REQ-dashboard-015、REQ-dashboard-040）。

分类分组顺序固定为用户决策、Agent 决策、异常说明决策，分类内保持接口原有顺序（时间从新到旧）。`Your decisions` 组标题和说明 `recorded by a session on your behalf; check that they match what you said` 只在 `All` 或 `User` 时显示；`Agent decisions` 组标题和说明 `made by sessions on their own, with the reason and how to undo` 只在 `All` 或 `Agent` 时显示；空分组显示 `None`。每个分组（`Your decisions`、`Agent decisions`）、异常说明批次列表和一批里的决策都按首屏 15 条、每页 30 条分页（分页键 `decisions:user`、`decisions:agent`、`decisions:batches`、`dismissal:<at>|<reason>`，展开页码跨刷新、失败回滚和语言切换保持）。异常说明决策（`category === "anomaly_dismissal"`）在 `All` 里收在独立的默认收起 disclosure `decisions:dismissals` 中，摘要写 `Anomaly dismissals`、数量和 `in N batch(es) by time and reason`；选择 `Dismissals` 时展开该分组（不另套重复容器），显示数量、批次说明和批次。异常说明决策按 `at` 字符串相同且 `reason` 字符串相同分批，只有一条的也是一批：每批是一个 disclosure（键 `dismissal:<at>|<reason>`），摘要写 `N dismissals · M anomalies`（M 为 `dismiss_anomaly_ids` 的并集数量）、原因（`reason_html` 放进摘要容器，由样式截成两行，`title` 为源文字，空时 `No reason`）和相对时间；展开后按接口顺序列出原决策行并分页；`in N batch(es)` 的 N 等于批次列表的条数。批次按时间从新到旧、时间相同按原因升序、再按批内最小决策 ID 升序（REQ-dashboard-015、REQ-dashboard-060）。

每条决策行是 `disclosure`，稳定键 `decision:<project>:<id>`，默认收起；摘要依次显示问题全文（`question_html`，空时 `Untitled decision`）、`Chose <choice>`（`choice_html` 放进摘要容器，由样式截成两行，空时 `—`）、分类标签 `.decision-category`（`User decision`、`Agent decision` 或 `Anomaly dismissal`，带图标和 `data-category`）、非单项目上下文的 `.project` 徽章、相对时间（完整本地时刻在 `title`）、`recorded by <by>`（有 `by` 时）、条目标签（有 `item` 时，写普通文字，链接在展开明细的 `Item` 中）以及更正标记（`corrected_at` 非空时显示 `Corrected` 和最近更正时间，完整时刻在 `title`）。展开明细 `dl.details` 显示：`Choice`（`choice_html` 放进块容器，空时 `—`）；`Options`（每个 `li` 放 `options_html[i]`）、`Reason`（`reason_html`，块容器）、`How to undo`（`undo_html`，行内容器）和 `Item`（结构化链接和标题）只在有值时显示，三种分类相同；`Source`（`user` 和 `session` 按当前语言显示，其他取值照 `decision.source` 原文，缺失 `unknown`）、`Decided by`（`category === "user"` 写 `User`，否则写 `Agent`）、`Recorded`（完整本地时刻，带 `by <session>`）；类别 B 保留的 `Source` 和 `Decided by` 就在展开明细中。旧数据缺少 `category` 时按 `source === "user"` 回退 `user`，否则 `agent`，不解析显示文字。所有时刻按浏览器本地时间规则显示；展开/收起状态和筛选状态在刷新和失败回滚后保持（REQ-dashboard-015、REQ-dashboard-019、REQ-dashboard-028、REQ-dashboard-029、REQ-dashboard-040、REQ-dashboard-042）。

#### Agent anomalies

Now 的 Agent anomalies 简表（`#anomalies-now`）始终显示：面板标题 `Agent anomalies` 带当前异常数，aside 是 `Audit` 按钮/链接（`data-key="anomalies:open-audit"`，切到 Audit 并聚焦 `#anomalies`）；正文先写 `Handled by agent sessions, not by you.`。没有当前异常时正文写 `No active anomalies.`；有当前异常时按项目、种类和接收者分组列出 `.anomaly-groups li`：可读种类名、数量、多项目视图下的 `.project` 项目徽章、`handled by <接收者>` 或 `unassigned` 警告标签、年龄分级标签（`stalled` 用 warn，否则 info）。分组按没有接收者的组最前、其次组内最早异常年龄为 `stalled`（≥24h）的组、其余按活跃数从多到少排序，只显示前 6 个分组，其余用 `N more groups` 链接到 Audit 的 Agent anomalies（不展开）；存在 7 天汇总（`anomaly_summary.windows["7d"]`）时，无论当前异常是否为空，都追加一行 `Last 7 days: R raised · C cleared · D dismissed · K recurring`。简表不展开完整卡片、不显示收敛图表、Top dismiss reasons 和规则改进信号（REQ-dashboard-012、REQ-dashboard-057、REQ-dashboard-060）。

Audit 的 Agent anomalies 完整面板（`<section class="panel" id="anomalies">`）不折叠、不显示条数折叠标题。标题 `Agent anomalies` 带当前异常数；aside 为 `handled by agent sessions, not by you`，正文不设说明段。正文依次是搁置变化块（有 `shelved_changes[]` 时）、当前异常分组 `Active now`、`Convergence`、`Top dismiss reasons` 和 `Rule improvement signals` 小节，四个小节始终列出，没有内容时各自显示空状态：没有活动异常时 Active now 显示 `No active anomalies.`；`anomaly_summary` 缺失或没有 `windows` 对象时 Convergence 显示 `No anomaly history.`，`windows` 中缺少的窗口按 0 显示；当前窗口没有原因时 Top dismiss reasons 显示 `None`；没有信号时 Rule improvement signals 显示 `No repeated dismissal signal.`；其余可见内容照常显示，不报错（REQ-dashboard-012、REQ-dashboard-042）。

可选 `shelved_changes[]` 非空时，在 Active now 之前显示警告块 `div.notice[data-tone="warn"]`，标题 `Shelved notification changes without a project (N)`；前 10 项各占一行 `li.shelved-change[data-key="shelved:<source>:<sequence>"]`，写 `<source> · sequence <sequence> · <N> failure(s) · <last_error> · last failed <完整本地时刻>`，超过 10 项时其后写 `and N more`。每行是默认收起的 disclosure（键同 `data-key`），用指针或键盘点开后 `dl.details` 列出 `Source`、`Sequence`、`Failures`、`Last error`、`First failed` 和 `Last failed`，两个失败时间写相对时间，完整本地时刻放在 `title`；它们不属于任何项目，全部项目视图和单项目视图都显示，不参与项目过滤和面板标题计数；notify 重试成功或丢弃后它们从响应消失，节点随之移除。字段缺失时整个搁置变化块省略且不报错（REQ-dashboard-055）。

`Active now` 中的当前活动异常按 `project + kind + 排序后的接收者列表` 分组，每组是默认收起的 disclosure，稳定键 `anomaly-group:<project>:<kind>:<接收者用逗号连接或 unassigned>`，带 `data-project`、`data-kind`、`data-recipients`；组摘要在一行内显示项目徽章（非单项目）、加粗的可读种类名、活跃数徽标 `.count`、`handled by <接收者>` 或带警示图标的 `unassigned` 警告标签、`oldest <fresh|aging|stalled|unknown>` 年龄标签；分组分三档，依次是没有接收者的组、组内最早异常年龄为 `stalled`（≥24h）的组和其余的组；每档内按活跃数从多到少排序，活跃数相同时组内最早异常出现得早的组在前。异常分组先显示 12 个、每页 24 个分页（分页键 `anomaly-groups`），组内异常先显示 10 个、每页 20 个分页（分页键 `anomaly-group:<...>`），展开页码在刷新、失败回滚和语言切换后保持；组默认收起，点击/键盘展开，刷新和失败回滚后保持展开状态。组内相同项目、种类、排序后的接收者、条目 ID（没有条目用 `none`）和完整 `text` 的活动异常合并为一张卡片：`data-id` 取最小异常 ID，`data-anomaly-ids` 写升序的全部 ID，`since` 取最早，重现次数取成员最大值，不同文字或不同条目的异常不合并。组内卡片按接口给出异常的次序排列，合并卡片排在其第一条成员的位置。每张卡片 `article.anomaly[data-id][data-project][data-anomaly-ids]` 显示：

- 摘要：说明全文（空时用可读种类名），其下一行元信息，依次是条目链接（有 `item` 时）、`discovered <相对时间>`（完整本地时刻在 `title`）、`first occurrence` 或 `recurred N time(s)`、有相关说明时 `N related dismissal(s)`、合并了两条以上异常时 `N identical anomalies`，各项之间用 ` · ` 分隔；没有接收者时再加一行提示 `Assign an owner or assignee session to handle it.`。
- 卡片明细保留全部字段：`Handled by`（接收者或 `None`）、`Last recorded`（按接收者会话名在 `sessions[]` 中查 `last_recorded`，逐个写 `<会话名>: <完整本地时间，空时 Never>`，多个用 `; ` 连接；会话不在列表时 `<会话名>: Activity unknown`，无接收者写 `None`）、`Age grade`（`since` 距 `now` 小于 1 小时 `fresh`，1 小时及以上且小于 24 小时 `aging`，24 小时及以上 `stalled`，无效 `unknown`）、`Next step` 和 `Close when`（按下表种类映射；无接收者时 `Next step` 统一写 `Assign an owner or assignee session to handle it.`）、`Related dismiss reason`（相关说明的原因原文，次数在摘要里，没有时 `None`）、`Improvement tracker`（有 `improvement_reason` 时写 `Rule improvement candidate: reason "<reason>" dismissed N time(s)`，否则 `No repeated dismissal signal.`）。类别 B 的 `Handled by`、`Last recorded`、`Age grade`、`Next step`、`Close when`、`Improvement tracker` 和相同异常合并都在这里。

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
| `approval-content-changed` | Re-approve the changed segment or restore the approved tree. | The boarded segment matches the approved tree. |
| `condition-unmet` | Meet the condition or withdraw the event. | The condition holds at the recorded event. |
| `content-incorrect` | Correct or complete the reported content. | The reported content matches the ledger. |
| `over-limit` | Split the unit or explain why the split is not needed. | The unit fits the size limit or its explanation is recorded. |
| `wait-conflict-ended` | Resolve or end the conflict wait. | The wait ends or the waited item is no longer conflicting. |
| `wait-load-idle` | Start a unit or end the load wait. | Work is in progress with the machine busy, or the wait ends. |
| `wait-overdue` | Answer or end the wait, or explain the delay. | The wait ends. |
| `external-unreadable` | Restore external access or check credentials. | The external source becomes readable. |
| `rules-invalid` | Fix the project rules file. | The rules file parses and validates. |
| `notification-shelved` | Check the service log for the shelved notification changes; the service retries them every hour and drops a change that still fails after 7 days. | No shelved notification change remains for the project. |
| `origin-conflict` | Record the correct introduced-by units or explain the conflict. | The recorded origin matches the code trace. |
| `origin-unrecorded` | Record which units introduced the bug. | The bug-fix unit has a recorded introduced-by. |
| `origin-unknown` | Determine the introduced-by before submitting. | The introduced-by is recorded or resolved. |
| `long-dependency-chain` | Break up the dependency chain or explain why it cannot be shortened. | The longest chain is within the allowed length or its explanation is recorded. |
| `size-drift` | Review the unit size and split it, or explain why the unit stays as planned. | The unit is within the planned size or the anomaly is dismissed with a reason. |

未知或未列出的种类两列分别写 `Have the responsible session inspect the anomaly.` 和 `The anomaly clears or is dismissed with a reason.`。服务读不到 GitHub 时产生的 `external-unreadable` 仍列在面板中并保持可见；`rules-invalid` 和 `notification-shelved` 同样显示；没有接收者的异常在卡片上显示指派会话的提示，明细的 `Handled by` 写 `None`；它不列入 Needs you 的待定事项，在状态横幅里仍算作关注项（REQ-dashboard-047）。说明原因（卡片上的原因、相关说明原因和 `improvement_reason`）用对应的 `*_html` 字段，经插入 HTML 的辅助放进行内容器，由样式截成两行，`title` 是源文字；其余外部字符串只用文本节点插入，不新增请求、表单、写操作、外链或依赖（REQ-dashboard-012、REQ-dashboard-034、REQ-dashboard-042）。

`Convergence` 从 `anomaly_summary.windows` 读取：顶部 `.toolbar` 内是窗口切换 `.segmented[role="group"][aria-label="Window"]`，按钮 `.seg[type="button"]` 带 `aria-pressed`、`data-key="anomaly-window:1|7|30"`，文字 `1 day`、`7 days`、`30 days`，`aria-pressed` 标记当前窗口（默认 1 天），当前窗口读取 `windows` 的 `1d`、`7d` 或 `30d`，切换只改本地状态、跨刷新、切换视图、切换语言和失败回滚保持、重新加载页面回到 1 天、不重新请求、不写地址和存储；下面 `.kpis.kpis-compact` 显示当前窗口的 `Raised`、`Cleared`、`Dismissed`、`Recurring` 四个值；再下面按 `by_kind` 列出 `.table-scroll[data-scroll="convergence"]` 内的 `<table class="grid-table">`：列为 `Kind`、`Raised`（数值加对比条）、`Cleared`、`Dismissed`、`Recurring`，按 `raised` 从多到少排列（同值保持接口顺序），种类名用可读名称；没有种类时显示 `No anomalies in this window.`。窗口按钮文案和可见数字不省略 0，缺失的窗口字段按 0 显示，不把缺失字段当作无错误而隐藏。

`Top dismiss reasons` 取所选窗口的 `top_dismiss_reasons`，没记录时显示 `None`；每条显示 `N×`、原因（`reason_html`，由样式截成两行，`title` 为源文字）和该原因涉及的 `kinds` 可读名称列表，先显示 3 条、每次再显示 20 条（分页键 `reasons`，展开页码跨刷新、失败回滚和语言切换保持）。`Rule improvement signals` 标题带 `signals.length` 和 `the same reason dismissed twice or more in 30 days`，取 `improvement_signals`（始终按 30 天窗口），每条显示 `N×`、原因（`reason_html`）和 `kinds` 可读名称，先显示 4 条、每次再显示 20 条（分页键 `signals`）；没有信号时写 `No repeated dismissal signal.`（REQ-dashboard-012、REQ-dashboard-042、REQ-dashboard-055、REQ-dashboard-060）。

#### Latest

Now 右栏的 Latest 面板（`#activity`）把五类事件拼成一个列表：未结束单元的 `status_at`（按单元当前状态）、`finished[].ended_at`、用户决策和 Agent 决策的 `at`（排除 `category === "anomaly_dismissal"` 的异常说明决策）、待定事项的 `raised_at`、异常的 `since`。每条事件有 `at` 和类型；按 `at` 从新到旧排序，取最近 12 条。没有事件时显示 `Nothing recorded yet.`。每条事件 `li.activity[data-fresh="true|false"]` 显示本地 `HH:MM`（`mono`，`title` 为完整本地时刻）和描述：单元状态事件写 issue、状态胶囊、会话；落地事件写 issue、`task` 标签（条目是任务时）、状态胶囊；决策事件写 `User decision`（user 图标）或 `Agent decision`（bot 图标）标签和问题（`question_html` 放进行内容器，由样式截成两行，`title` 为源文字）；待定事项写 `Needs you` 标签和问题（同样放 `question_html`）；异常写 `Anomaly` 标签和可读种类名。

上次离开页面的本地时间从 `localStorage` 的产品键 `devflow.dashboard.last-seen` 读取（不带 prototype 前缀）；时间晚于该时刻的事件加 `data-fresh="true"`，时间文字高亮；时间等于或早于该时刻的条目归入 `Earlier than your last visit` 一侧，不标 fresh。列表在第一个时间不晚于上次访问时间且前面已有条目的位置插入一次 `Earlier than your last visit` 分隔行；上次访问时间不存在或所有事件都晚于它时不插入分隔。离开页面或页面隐藏（`pagehide`、`visibilitychange` 为 `hidden`）时把当前毫秒时间写入该键。页面没有手动标记已查看的控件；存储不可用或值畸形时回退到当前页面的内存时间，不报错、不阻止刷新，读取失败不覆盖已保存时间。Latest 只读，不新增请求、不修改地址或过滤条件（REQ-dashboard-045、REQ-dashboard-057）。

#### Stats 视图

一个项目的全部统计共用页面选中的一个窗口，可选 1、7、30 个本机日历日，缺省 1 天。窗口 N（1、7 或 30）是配置的本机时区里的 `[今天-(N-1) 天 00:00, 明天 00:00)`，只计不晚于查询时刻的记录：1 天是今天 0 点到现在，7 天和 30 天含今天，日期桶个数等于 N（REQ-dashboard-013、REQ-dashboard-041）。窗口按日历日而不是滚动小时计，因为 token 只按本机日期存，按天走势和缓存键也以日期为单位，滚动 24 小时算不出来；窗口文字写起止日期，让人看出 1 天指今天。

服务端一次给出三个窗口：`stats[]` 每项的原有字段是 30 天窗口，`windows["7d"]` 和 `windows["1d"]` 是 7 天和 1 天窗口，结构相同、不重复 30 天。三个窗口共用一次读取：条目、合并段检查耗时和 token 按 30 天起点各读一次，7 天和 1 天窗口是它们的子集，在内存里按各自起点再筛，只有缓存未命中时每个项目多按各自起点调两次 `reconcile.ContentQuality`。这样切换窗口不发请求（与“选择只存在页面内存”和 REQ-dashboard-041 一致），也没有旧窗口的应答晚到、覆盖新选择的问题；统计缓存的键不变，窗口起点都由本机日期决定，而 `windowKey` 已含本机日期，合并段检查和自报内容的指纹按 30 天起点算，1 天和 7 天窗口里的任何变化也在 30 天窗口里，所以一次指纹覆盖三个窗口，`validUntil` 不晚于本机下一个 0 点，记录离开 1 天、7 天窗口都发生在 0 点。缓存命中时三个窗口的 token 合计和 `attribution` 都从同一份按天的数据重新算，三个窗口都带构成明细。

以下按窗口 N 叙述。阶段用时、退回和完成数量按条目的结束时刻 `EndedAt` 选择在这个窗口内结束的条目，不看指标或事件写入的时刻；周期内的单元只取 `Landed` 和 `Completed`，不含 `Withdrawn` 和没有结束的；工作项和任务只取 `Completed`，不含 `Withdrawn` 和没有结束的。只有单元与 [stats](design-stats.md) 的 `/api/v1/stats` 对齐比较；工作项和任务只在 Dashboard 里统计。CI duration 取合并列车的检查：每个合并段第一次检查从最早开始到最晚结束算一次，按最晚结束时刻 `Ended` 取 `[periodStart, now]` 内且不晚于查询时刻的合并段，按 `Ended` 的本机日期分天；Token usage 读取同一组日期，按三类 token 各自记录的本机日期分天；Reported content 用 `reconcile.ContentQuality` 按窗口起点计算。每个项目分开计算，不同项目的中位数合在一起没有意义。

| 统计 | 数值 | 数据 |
|---|---|---|
| Time per phase | 中位数和次数 | 对周期内选中的条目，批量读取全部的事件历史（`ledger.EventsMany`）和这些条目的指标（`ledger.Metrics` 带 `Items`），把事件携带的指标和不挂在事件上的条目级指标中名字是 `<前一件事>..<这件事>` 的数值按完整转移名累加，同一条目内同一转移出现多次时相加；不同去向不合并，例如 `approved..boarded` 和 `approved..started` 分开。中位数是各贡献条目求和结果的中位数，次数是所有贡献条目上的总次数；按条目种类分开，所以单元、工作项和任务分开 |
| Returns | 次数 | 周期内选中的单元（`Landed` 和 `Completed`）的全部事件里的 `returned` 事件，包括写入时刻在窗口之前或补登的事件；按单元的 `EndedAt` 本机日期归入当天。没有结束或 `Withdrawn` 的单元和工作项的退回不计入 |
| CI duration | 中位数和次数 | `train.CheckDurationReader` 给出的合并段检查耗时，按 `Ended` 取 `[periodStart, now]` 内且不晚于查询时刻的，值是 `Ended` 减 `Started` 的秒数，为负时记 0 |
| Token usage | 总和，另按四类和三类的构成分开 | 按 agent 归属的部分用 `ledger.AgentLinks` 取这个项目各条目上的全部 agent 归属，包括撤销了的，再用 `telemetry.LinkTokensByDay` 按天相加，得到 `attributed`，与原有按归属的合计相同；撤销了的归属只剩过了保留期、没有改算走的那部分。主会话和没有归属的部分用 `d.allSessions` 里 `Project` 是这个项目的全部会话（含已结束的会话，不含没有默认项目的会话），调 `telemetry.SessionTokensByDay` 按天读出三类，其中调度开销（`Overhead`）记作 `main_sessions`，没有归属的 subagent（`Unattributed`）记作 `unlinked_subagents`；该方法返回的 `Attributed` 不使用，归属部分只以项目条目上的 agent 归属为准，避免同一请求计两次。一个会话登记在项目 P 却给项目 Q 的条目登记归属时，它按归属算的 token 记到 Q，主会话和没有归属的 token 记到 P；没有默认项目的会话不计入任何项目。原有的 `sum`、`input`、`output`、`cache_read`、`cache_creation` 和 `trend[]` 是三类合计，`attribution` 三项之和等于 `sum`，四类各自等于三类对应值之和。会话登记事件时上报的 `tokens` 不用（REQ-dashboard-023） |
| Outcomes | `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和窗口天数个日期桶的 `trend[]` | 在 `buildStats` 已经遍历的选中条目循环里按 `EndedAt` 本机日期和条目种类、状态累计，不新增查询：`units_landed` 只计 `Landed` 的单元，`units_completed` 只计 `Completed` 的单元，工作项和任务只计 `Completed`，`Withdrawn` 和未结束的不计；四个总数等于趋势对应字段之和（REQ-dashboard-041） |
| Reported content | 应当写的、漏写的、不一致的处数和更正的次数（REQ-dashboard-018） | `reconcile.ContentQuality` |

走势按本机时区的日期分成每天一个点，用同样的算法得出当天的数值。Time per phase 和 Returns 按条目 `EndedAt` 在本机时区的日期分天，用周期内的条目按同样的逐条目求和、中位数和计数算法算出当天的数值；CI duration 按合并段第一次检查最晚结束时刻的本机日期分天；Token usage 按三类 token 各自记录的本机日期分天，每日的值和四类都是三类合计。阶段用时和 CI 在没有记录的日子没有点；Returns、Token usage 和 `outcomes.trend` 固定窗口天数个本机日期（30 天窗口 30 个，7 天窗口 7 个，1 天窗口 1 个），没有记录的日子写 0。Reported content 只有数值，没有走势，因为漏写和不一致说的是现在的情况，过去某一天还差几处没有保存。

读取 Time per phase、Returns 和 Outcomes 的数据时，用 `ledger.List` 的 `Ended`、`EndedSince` 和 `EndedUntil` 按 30 天窗口取出周期内结束的任务、单元和工作项，对选中的条目批量读取完整的事件历史和条目级指标。CI duration 经 `train.CheckDurationReader` 对每个项目从 30 天窗口起点起读取一次合并段检查耗时，并只取不晚于查询时刻的；该依赖是可选的，缺少提供者时每个项目都当作没有记录；统计缓存的指纹含各项目合并段检查耗时，train 写入不改变账的序号时，指纹变化也能让缓存失效；Token usage 仍每次从遥测读取 `LinkTokensByDay` 和 `SessionTokensByDay`。

Time per phase 与“平时要多久”都取自阶段用时，但范围不同：前者只统计周期内结束的条目、按完整转移分开，用来看变化；后者用全部记录、只按离开的状态，用来判断这一次是快是慢。

Stats 视图不新增整页折叠；项目筛选继续用 `?project=`，不同项目不合并中位数（REQ-dashboard-041）。没有 `stats[]` 时显示 `No statistics yet.`。只有一个项目时直接显示该项目的 `section.stats-project`；有多个项目时先显示项目对比表 `section.panel#stats-projects`，再在下方显示当前选中项目的 `section.stats-project`。项目对比表标题 `Projects` 带项目数 `.count`，aside 为 `select a project to see its details`；多个项目时窗口选择控件 `daysPicker` 放在这个面板头；表体是 `div.table-scroll.compare-scroll[data-scroll-key="stats-projects"]` 内的 `table.grid-table.compare-table`，列为 `Project`、`Units finished`、`Returns`、`CI duration`、`Token usage`。项目行按 `stats[]` 接口顺序，项目名是 `button.compare-pick[type="button"][aria-pressed][data-key="stats-project:<project>"]`，默认选中第一个项目，选中行带 `data-current="true"`；对比表 `Units finished` 写 `units_landed + units_completed`（千分位），`Returns` 写 `returned.count`，`CI duration` 写中位时长（`ci.count` 为 0 写 `None`，缺失写 `Unavailable`），`Token usage` 写这个项目全部会话的 token 用量（按 agent 归属、主会话和没有归属的 subagent 三类合计）的紧凑值（缺失写 `Unavailable`）；`Units finished`、`Returns`、`Token usage` 在 7 天和 30 天窗口下各带按天走势线 `.spark[role="img"]`（`aria-label` 分别为 `Units finished per day`、`Returns per day`、`Tokens per day`），1 天窗口不画，`CI duration` 在对比表里只写文字值，不带走势线；按批准的第二版演示实现。选中行只改本地显示，不发请求、不改地址、不写存储；选中的项目在刷新、失败回滚和语言切换后保持（REQ-dashboard-041、REQ-dashboard-060）。

窗口选择用 `shared/ui.js` 的 `daysPicker` 和 `daysValue`，选项 1、7、30，标签 `Window`，按钮 `1 day`、`7 days`、`30 days`；选择存在 `ctx.ui` 的键 `stats-window`，缺省 1 天，只在页面内存里，跨自动刷新、切换视图、切换语言和失败回滚保持，重新加载回到 1 天，切换不发请求、不改地址、不写存储，行为与 `Convergence` 的窗口选择相同。全页只有一个控件：多个项目时在项目对比表的面板头，同时管对比表和下面选中的项目，只有一个项目时在 `.stats-head`。视图数据按选择取：30 天读 `stats[]` 的原有字段，7 天和 1 天读 `windows["7d"]`、`windows["1d"]`，取不到时写 `Unavailable`，不当成 0；视图签名带所选窗口，切换后按稳定键局部更新，焦点和已展开的内容保持。

1 天窗口不画按天的图表和走势线：关键数字和对比表只写数值；`Cycle time` 每行写名称、比较条、中位数和次数，不画走势线、不能展开；`Flow and quality` 面板只写 `Daily charts appear for 7 or 30 days.`，不画按日柱图和 CI 折线；`Token usage` 只留构成明细行和四类用量排名条；`Reported content` 不变。7 天和 30 天照下面的画法，下面各条按 7 天和 30 天写。

选中项目（单项目时即该项目）的内部是 `section.stats-project.stats[data-project]`，从上到下依次是项目头部、六个关键数字，以及两栏 `.columns.columns-even`（左栏 Cycle time，右栏依次 Flow and quality、Token usage、Reported content；1080px 及以下退回单栏）：

1. 项目头部 `.stats-head`：多项目对比表选中的项目显示项目标题 `h2`，单项目上下文省略重复项目名；窗口说明 `.stats-window`（`Window: <first> to <last> (last <n> local calendar days)`，日期取日期桶的首尾，优先 `outcomes.trend`，依次回退 `returned.trend`、`tokens.trend`，都缺失时写 `Last <n> local calendar days`；1 天写 `Window: <first> (today, local calendar day)` 和 `Today (local calendar day)`）和默认收起的 `<details class="method">`（摘要 `How these numbers are counted`，正文五段口径：第一段 7 天和 30 天写 `All statistics use the last {n} local calendar days, from 00:00 on the first day through the end of today.`，1 天写 `All statistics use today, the current local calendar day, from 00:00 through the end of the day.`；阶段用时和退回只计窗口内结束条目，单元计 Landed/Completed，工作项和任务计 Completed，撤回和未结束不计；Token usage 写 `Token 用量由三部分组成：按 agent 归属算到项目条目的 agent 请求，以及项目会话的主会话请求和没有归属的 subagent 请求，按本机日历日汇总。`；CI duration 取合并列车的检查，每个合并段第一次检查从最早开始到最晚结束算一次，按结束时的本机日期分天；Reported content 是当前快照，没有历史）。
2. 六个关键数字 `.kpis`，每张 `div.kpi` 有 `.kpi-label`、`.kpi-value`、`.kpi-note` 和可选 `.spark`；数值 26px、不折行，走势线（7 天和 30 天）在数值右侧，宽 88px；卡片放不下两者并排时走势线先收窄，最窄 48px，收窄时只在横向压缩，高度保持 22px，线宽和末端圆点的大小不变；收到 48px 仍放不下才换到数值下面，恢复 88px；数值字号不变，数值和走势线不重叠：
   - `Units finished`：`outcomes` 存在时值为 `units_landed + units_completed`（千分位），说明 `<landed> landed · <completed> completed`，走势线为每日两项之和；`outcomes` 缺失写 `Unavailable`，不显示 0 占位。
   - `Work items completed`：`outcomes.work_items_completed`，说明 `last {n} days`（1 天写 `today`），走势线为每日值；缺失 `Unavailable`。
   - `Tasks completed`：`outcomes.tasks_completed`，说明 `last {n} days`（1 天写 `today`），走势线为每日值；缺失 `Unavailable`。
   - `Returns`：`returned.count`，说明 `on finished units`，走势线为每日 `count`；`returned` 缺失写 `Unavailable`，零值写 `0`。
   - `CI duration`：`ci` 对象存在且 `count > 0` 时值为中位时长，说明 `median of N runs`，走势线为每日中位数；`ci` 对象存在但 `count` 为 0 时写 `None` 和 `No merge train checks in this window`，不画走势线；`ci` 缺失写 `Unavailable`。
   - `Token usage`：`tokens` 存在时值为三类合计的紧凑值，说明为精确值 `<exact> tokens`，走势线为每日三类合计；`tokens` 缺失写 `Unavailable`，合计 0 写 `0` 和 `0 tokens`。
3. `Cycle time` 面板（`section.panel.stat-group.stats-cycle-time`，aside `open a row for its daily trend`）：`phases[]` 为空时显示 `No phase durations in this window.`；按 `Unit`、`Work item`、`Task` 分组（`kind` 对应 `unit`、`work-item`、`task`），组标题 `h3.group-title` 写组名、数量和 `median time per transition, longest first`；组内按 `median_seconds` 从大到小、`count` 从大到小、完整 `name` 升序排列。每个完整转移是 `details` disclosure，稳定键 `stats-phase:<project>:<phaseKey>`（`<phaseKey>` 为 `<kind>:<name>`，旧数据回退同图表键），摘要 `.phase` 依次写 `<from_label||from> → <to_label||to>` 名称（不加分组前缀）、比较条（填充长度按组内最大中位数计算；760px 以上中位数和次数两列在全部阶段行共用一个宽度，取其中最长文字的宽度，各行比较条起点相同、轨道等长）、时长、`<count>×`（次数的紧凑值）和 Sparkline（每日中位数，`aria-label="Daily median for <name>"`）；760px 及以下隐藏比较条和 Sparkline，每个分组按本组最长文字各算中位数和次数两列的宽度，名称、时长和次数在同一行，名称放不下时折行，不截断。点开后显示按日折线图 `dailyLine`，不再重复阶段标题，只写一行摘要（如 `2h median · 12-20`，趋势没有数据点时写 `No records`），数据点为 `date`/`median_seconds`，并带 Data table；零时长阶段仍是 0 值数据点和零基线；没有 `name` 的旧数据回退到 `from..to`、`from` 加序号或序号，不同去向不合并。`phases` 缺失或不是数组时显示 `Unavailable`，不渲染假图。
4. `Flow and quality` 面板（`section.panel.stat-group.stats-flow-quality`）：渲染五张按日柱图 `Units landed`、`Units completed`、`Work items completed`、`Tasks completed`、`Returns`；有 CI 记录（`ci.count > 0`）时再渲染 `CI duration` 按日折线图；`outcomes` 存在而 `trend` 是空数组时不画前四张柱图。`outcomes` 缺失时前四张柱图显示 `Unavailable`；`returned` 缺失时 `Returns` 显示 `Unavailable`；`ci` 缺失时 CI 图显示 `Unavailable`；`ci` 存在但无记录时不画 CI 图，`No merge train checks in this window` 只写在关键数字卡上，面板里不写。`Reported content` 是右栏最后一个独立面板（`section.panel.stat-group.reported-content`），标题旁注明 `current snapshot`，只显示一行四个紧凑数值卡片 `Required`、`Missing`、`Mismatched`、`Corrected`（数据来自 `reported_content`，字段存在且为 0 写 0，字段或对象缺失写 `Unavailable`），组内不生成任何 SVG、canvas、图表或趋势。
5. `Token usage` 面板（`section.panel.stat-group.stats-tokens`）：`tokens` 存在时先显示三类构成明细行 `.token-attribution`，再显示按日总量折线图 `Token usage by day` 和四类横向排名条图 `Token usage by class`；`tokens` 缺失时显示 `Unavailable`，不显示明细行。明细行是 `<dl class="kpis kpis-compact token-attribution">`，固定三项 `div.kpi`，依次为 `Attributed`、`Main sessions`、`Unlinked subagents`（中文为“按 agent 归属”“主会话”“没有归属的 subagent”），每项依次含 `dt.kpi-label`、写紧凑值的 `dd.kpi-value`（`title` 写精确值 `<exact> tokens`）和写占比的 `dd.kpi-note.muted`；占比的分母是三项之和，大于 0 时保留 1 位小数加 `%`，等于 0 时写 `—`，三项不排序；`tokens.attribution` 缺失或三个字段不全时写 `<p class="muted token-attribution-unavailable">Unavailable</p>`，不把它当成 0；1 天、7 天和 30 天窗口都显示明细行，随所选窗口的 `tokens` 更新，不发新请求。按日折线图、四类排名条图和各自的 Data table 都覆盖项目全部会话 token 用量的三类合计，四类各自等于三类对应值之和。按日折线图的标题加一行最新紧凑值和日期（如 `10.0K tokens · 12-20`），精确值在提示和 Data table 里，Data table 列为 `Date`、`Total`、`Input`、`Output`、`Cache read`、`Cache creation`（精确千分位）；排名条按 `Cache read`、`Input`、`Output`、`Cache creation` 的顺序取值后按数值从大到小排序，并列按 `Input`、`Output`、`Cache read`、`Cache creation` 固定顺序，每类一行，写类别、按最大一类定长的比较条、紧凑值和占比（合计大于 0 时保留 1 位小数加 `%`，合计为 0 时显示 `—` 且不计算占比），图题旁写合计的精确值（如 `120,000 tokens`），Data table 列为 `Class`、`Tokens`、`Share`。合计为 0 时按日图只画零线和摘要行（如 `0 tokens · 12-24`），构成图照样画四行，值为 0，占比写 `—`。

每张图是 `figure.stat-chart[data-chart][data-chart-key]`，`figcaption` 内有可见的 `.chart-title` 和一行 `.chart-latest.chart-current`（例如 `3 per day · 12-24`、`2h median · 12-20` 或最新紧凑 token 值加日期；最新值用 `strong` 突出，其余文字用 `.muted`，没有数值时整行用 `.muted`），不再显示单独的 `.chart-unit` 和 `.chart-range`；单位和日期范围在绘图区 `.chart-plot[role="group"][tabindex="0"]` 与内部 `svg.chart-svg[role="img"]` 的本地化可访问名称（`aria-label` 和 `title`）里，如 `Units landed, Count per day, 2026-11-21 to 2026-12-20. 30 days. Use the arrow keys to read values.`，没有数据点或数据缺失的图句末写 `No records` 或 `Unavailable`，项目没有窗口时不写日期；最新值在键盘读数和提示里。图表横向随容器伸展，纵向固定 124 像素高，刻度文字 11px，不随宽度缩放；纵轴顶端刻度是数据最大值向上取到 1、2、2.5 或 5 乘 10 的整数次幂，顶端画网格线，横轴两端写 `MM-DD`；有可见零基线和数据标记。折线下有面积填充，缺记录的日子线保持连续；折线图只在最后一个数据点显示圆点。指针在绘图区内时按横坐标取最近一天并随指针移动，移出后清除；键盘或指针激活的一天在折线图上显示圆点和竖直光标线，在柱图上加深该柱。折线图/柱图使用同一色相和直接文字标签，不用颜色单独表达；每张图下都有默认收起的 `<details class="trend-details">`（Data table），摘要固定写 `Data table`，可访问名称为 `Data table: <图表标题> · <日期范围>`，不带图表键，表格 `caption` 由标题和日期范围组成（例如 `Units landed · Date range: <first> to <last>`，无日期桶写 `Date range: None`），列头和精确值齐全；行首为日期或类别，缺失点写 `None`，表格可横向滚动。图表可聚焦，用 `ArrowLeft`、`ArrowRight` 在数据点之间移动，`Home`、`End` 到首尾，`Escape` 清除当前点并隐藏提示；指针悬停显示 `.tip[role="tooltip"]`，位于数据点上方并限制在视口内，第一行用粗体写数值，下一行写日期或类别；CI 和阶段的提示另起一行写次数，按日 token 的提示粗体写精确合计并逐行写四类分项；提示不是唯一信息。数据在而全部为零的图只画零基线和摘要行（如 `0 per day · 12-24`），图上不写空状态文字；没有一个数据点的图摘要行写 `No records`，图上只画顶端刻度；对象或字段缺失时摘要行和图上都写 `Unavailable`，不把缺失当成 0；阶段和 CI 时长为 0 时也是 0 值数据。精确计数用 `en-US` 千分位；紧凑值在 10,000 以下写带千分位的完整数字；从 10,000 起英文按 K、M、B、T，中文按 万、亿 取最大单位，换算后小于 100 时保留 1 位小数，四舍五入后的 `.0` 不去掉（`20.0K`、`2.0 万`），不小于 100 时取整（`123K`、`123 万`），同时始终显示精确值。中文紧凑值的数字单位与其后的“个”之间不留空格（如 `2.0 万个 token`）。图表标签、单位、日期范围、时长、数量、紧凑大数和 Data table 标签按当前界面语言显示，完整时刻不随语言变（REQ-dashboard-059）；切换语言时选中的对比表项目、已展开的 `How these numbers are counted`、阶段行、`Data table`、图表焦点和滚动位置保持。图表默认不播放动画，`prefers-reduced-motion: reduce` 时关闭过渡和动画；浅色和深色下文字与数据标记对比度分别达到 4.5:1 和 3:1，强制颜色模式下文字、边框和标签仍可读；所有图由纯 SVG、DOM 文本和 CSS 绘制，动态尺寸用 CSSOM 自定义属性，不引入图表库或外部资源、不新增请求或本地存储（REQ-dashboard-013、REQ-dashboard-018、REQ-dashboard-023、REQ-dashboard-041、REQ-dashboard-059）。

### 配色

页面的底色和墨色按账本取意：`--page` 是账页纸，页面底色；`--surface` 是白页，承载左栏账页、Needs you 和卡片，右栏面板也是 `--surface` 上的卡片；`--surface-2` 是白页上的浅底，用于可点行的悬停和分段按钮的槽；`--ink` 是蓝黑墨，用于正文、标题和线路的中性段；`--ink-2` 是铅笔灰，用于次要文字和说明行；`--accent` 是链接、焦点和选中的蓝。`--critical` 是红墨，用于严重状态、Needs you 的页边线和关注横幅；`--warn` 是信号琥珀，用于警告的图形、页边线和警告站点，琥珀文字另用 `--warn-ink`。琥珀色和红色只用于需要关注的事，并且都带图标和文字，不单独靠颜色表达含义。

阶段色是有序色阶：灰色是 Queued，三级蓝依次是 In progress、In review 和 Ready to land，绿色是 Done；浅色主题下三级蓝由浅到深，深色主题下深浅次序反转。浅色和深色值如下：

| 阶段 | 浅色 | 深色 | 用途 |
|---|---|---|---|
| Queued | `#7a838d` | `#7d858e` | 阶段圆点、状态胶囊边线、进度分段、流转条，Now 线路和 Work Board 列头的站点 |
| In progress | `#4f88d0` | `#4f88d6` | 阶段圆点、进度分段、流转条，Now 线路和 Work Board 列头的站点 |
| In review | `#2c66bd` | `#79aef0` | 阶段圆点、进度分段、流转条，Now 线路和 Work Board 列头的站点 |
| Ready to land | `#163a73` | `#b9d8fa` | 阶段圆点、进度分段、流转条，Now 线路和 Work Board 列头的站点 |
| Done | `#1b7337` | `#5cc27a` | 阶段圆点、进度分段、完成标记，Now 线路和 Work Board 列头的站点（线路终点站） |

Other 列使用灰暗中性色（`#6b7480` / `#8a929b`），仍须满足 AA 对比度，状态标签不靠颜色单独表达。

两个页面共用的颜色 token 在 `shared/tokens.css` 里把每个颜色写成 `light-dark(<浅色值>, <深色值>)`，`:root` 设 `color-scheme: light dark`；没有选择时按操作系统的配色设置取值，页面打开期间系统设置改变也随之改变。`<html data-theme="light">` 和 `<html data-theme="dark">` 把 `color-scheme` 设成单一值，固定为该主题；主页面和回放页面共用这份 token。页头的主题切换有跟随系统、浅色、深色三档，缺省跟随系统，选择保存在 `devflow.dashboard.theme`（见“只读”）。两个入口文档在 head 里、所有样式表之前同步加载 `/shared/theme-boot.js`（不带 `defer`、`async` 或 `type`），它在 `<body>` 解析之前读出保存的选择，设好或去掉 `data-theme`，页面从第一次绘制起就是保存的主题；页面从往返缓存恢复时它再做一次。点选、保存和按下状态由 `shared/theme.js` 处理。这些都是同源外部文件，内容安全策略不变，页面没有内联脚本或样式。`light-dark()` 要求 Chrome 和 Edge 123、Firefox 120、Safari 17.5 及以上（REQ-dashboard-034、REQ-dashboard-065）。

琥珀色（警告）和红色（严重）只用于关注项、`Returned`/`Unboarded`、`5× usual` 提示、异常未分配/超时、失败或断枝 target 以及错误状态，并且每一项同时有图标和文字标签（`alert`、`stop`、`clock` 等图标加可见文字）。浅色和深色两套值都按 WCAG 对比度公式校验：文字类 token（`--ink`、`--ink-2`、`--accent`、`--warn-ink`、`--critical-ink`、`--good-ink`）在 `--page` 和 `--surface` 上至少 4.5:1，在各自对应的浅底（`--accent-wash`、`--warn-wash`、`--critical-wash`、`--good-wash`）上同样至少 4.5:1；图形类 token（阶段色、`--warn`、`--critical`、`--line-strong`）在 `--page`、`--surface` 和 `--surface-2` 上至少 3:1，回放时间线的忙闲色阶 `--busy-1` 到 `--busy-5` 在 `--surface` 和 `--surface-2` 上至少 3:1；控件、边线、进度分段和焦点轮廓与相邻背景至少 3:1；相邻的 Ready to land 蓝和 Done 绿在红绿色觉障碍模拟下保持足够色差。焦点轮廓为 2px 实线且与相邻背景对比度至少 3:1；强制颜色模式下状态圆点、进度分段、量表、柱图和数据标记保留可见边界；减少动态效果时关闭动画、过渡和 `scroll-behavior: smooth`（REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-043、REQ-dashboard-046）。

### 字体与字号

正文字体是 Atkinson Hyperlegible Next（[REF-atkinson-hyperlegible-next](../../references.md)），提交 SHA 用等宽的 Atkinson Hyperlegible Mono（[REF-atkinson-hyperlegible-mono](../../references.md)）。两套字体都取自 google/fonts 仓库 `ofl/` 目录下的 2.001 版，许可为 SIL Open Font License 1.1（[REF-ofl](../../references.md)），未声明保留字体名，因此允许裁成子集随页面提供。二者的字形把 0 和 O、1、l 和 I 区分开，Next 带 `tnum`（等宽数字）特性，页面里靠 `font-variant-numeric: tabular-nums` 对齐的数字不受影响。

字体文件放在 `web/shared/fonts/`，与两份许可文本 `OFL-atkinson-hyperlegible-next.txt` 和 `OFL-atkinson-hyperlegible-mono.txt` 同目录，两份各自与 google/fonts 对应字体目录下的 `OFL.txt` 逐字节相同，由同源静态文件服务提供，两页都从 `/shared/fonts/` 取用，满足内容安全策略 `default-src 'self'` 和页面只加载随页面提供的文件的规则（REQ-dashboard-034）。子集范围是基本拉丁、拉丁补充和通用标点，保留 `×`、`·`、`—`、`…`。两套字体都没有箭头 `→`，该字符落到字体栈后面的系统字体。Next 是可变字体，字重轴限定在 400 到 700，文件 18,556 字节；Mono 只含 400 字重，文件 8,864 字节。两个文件合计 27,420 字节。`@font-face` 写在 `shared/base.css`，`font-display: swap`，字体到达之前先用字体栈里的后续字体显示。

中文用系统字体。两套字体都不含汉字，完整的中文字体远大于拉丁子集，随页面提供不合算，因此 `--font-sans` 在 Atkinson Hyperlegible Next 之后依次列出 PingFang SC、Hiragino Sans GB、Microsoft YaHei UI、Microsoft YaHei、Noto Sans CJK SC、Source Han Sans SC，最后是 `sans-serif`。`--font-mono` 以 Atkinson Hyperlegible Mono 开头，之后是 `ui-monospace`、SF Mono、Menlo、Consolas 和 `monospace`。`.mono` 只用于提交 SHA，其余数字不换等宽字体。

字号以 14px 为正文，阶梯固定为 12px、14px、16px、21px 和 28px：12px 用于说明和元信息，14px 用于正文和表格，16px 用于面板标题，21px 用于 Needs you 的问题和线路站点的计数，28px 用于横幅主句。字重只用 400、600 和 700：400 是正文，600 是标题和强调，700 是品牌字和大数字。正文行高 1.45。

### 语言切换与本地化

主页面四视图和共享壳层支持英文和中文界面切换；切换只改变页面自己生成的显示文字和格式化方式，不改变账、数据和接口。回放页面用同一套语言资源和语言选择，它的语言切换见“回放”（REQ-dashboard-059）。

**入口、缺省和存储。**

- 页头右侧是 `#language`（`<span class="segmented language" role="group" aria-label="Language">`），包含 `EN` 和 `中文` 两个 `type="button"` 按钮，`data-key` 和焦点键为 `language:en`、`language:zh`，`lang` 属性分别为 `en` 和 `zh-CN`，当前语言按钮带 `aria-pressed="true"`；两个按钮的可见文字不随语言翻译，组和按钮有可区分的可访问名称。
- 缺省语言按浏览器语言决定：`navigator.language` 以 `zh` 开头（不区分大小写，按 `^zh\b`）用中文，否则用英文；没有 `navigator.language` 时用英文。
- 用户手动选择后把 `en` 或 `zh` 写入 `localStorage` 的产品键 `devflow.dashboard.locale`（不带 prototype 前缀），以后优先按保存的值；读取失败、写入失败或保存值不是 `en`/`zh` 时不报错、不写控制台错误，本页使用当前选择或回退到浏览器语言。缺省不主动写这个键。
- 切换语言时 `<html lang>` 设为 `en` 或 `zh-CN`；不改变地址、查询参数、`view`/`layout`/`project`、hash 和接口请求，不重置 5 秒刷新周期。展开状态、分页展开页码、筛选、Plan 选择、Stats 对比表选中项目、焦点、窗口和内部滚动、选中文本、打开的 details/表格与原生提示，以及回放播放位置都保持不变。

**翻译边界。**

- 只翻译页面自己生成的文字：导航标签、视图和布局名、状态和阶段名、异常种类名、空状态、说明和提示、悬停提示（`title`/`aria-label` 中的页面文案）、分页控件、图表标题/单位/日期范围、页头读取状态和页面生成的错误提示、按钮文字等。
- 账上登记的内容和服务返回的错误说明不查消息目录：标题、缘由、问题、背景、选项、建议、说明文字、决策选择、会话名、项目名、target 名、head、标签、异常说明文字、搁置变化的错误文字，以及 observe problem 的 `type`/`detail` 等安全错误文本。会话写的文字按服务渲染的 HTML 显示，切换语言时内容不变；其余账上内容照原样显示；账上内容即使与某条消息键完全相同也不翻译。单元和条目的状态只有生命周期状态映射里的状态和 `Unknown` 查目录，服务返回的其他状态在任何语言下都按原文显示，状态胶囊和依赖目标的悬停提示都是这样。
- 来自接口和 observe 的文字，除会话写进账的文字经插入 HTML 的辅助放进页面（见“页面共同规则”）外，继续用文本节点或 `textContent` 插入，不解释为 HTML；语言切换不改变这些节点的内容和含义。

**显式消息键和语言资源。**

- 正式实现中每条界面文字都使用显式消息键引用，例如 `t(key, params)` 和带单复数的 `tn(count, one, many, params)`；账上内容和错误说明用原样文本节点（例如 `raw(text)`），会话写的文字用插入 HTML 的辅助。禁止照搬第二版演示中 DOM 助手按字面量自动查目录的捷径（`h`/`s` 或等价辅助函数不得自动翻译传入的字面量）：所有页面文字必须在调用处显式引用消息键，属性中的可访问名称和提示也显式调用消息函数。
- 英文和中文使用同一套显式键；英文原文可作键，也可以使用等效的符号键，但每条都必须显式引用。提供完整的中英文消息资源：中文目录覆盖每一个消息键，译文以第二版演示的 `.workflow/dashboard-redesign-demo-v2/dashboard-redesign/web/locale-zh.js` 为参考（演示文件只读，不复制演示专用开关、样例/压测数据或原型状态栏的文案）；实现时把语言资源放在与基础样式、共享组件和分页组件相同的中性位置，主页面和回放页面共用。消息键、代码标识符、注释和测试文字保持英文；目录缺键时回退显示英文键，并由测试确认四视图和共享壳层没有缺译或未显式引用的界面文字。
- 带数值的消息用具名占位符（例如 `{n}`、`{name}`、`{d}`、`{time}`），英文单复数的消息分两条键，中文用单条；数量在传入前按当前语言格式化。中文术语按 [术语表](../../glossary.md)：owner、assignee、target、head、issue、token 和 Agent 在中文界面照用英文；`wake` 的取值 `subscription`、`peers`、`ineffective`、`none` 保持原样不翻译。
- 主要术语和文案对照以目录为准，例如：`Created`/`Dispatched`/`In progress`/`Returned`/`Submitted` → 已建立/已派发/进行中/已退回/已送审；`Approved`/`Boarded`/`Unboarded`/`Landed`/`Completed`/`Withdrawn`/`Reopened` → 已批准/已上车/已下车/已落地/已完成/已撤回/已重新开始；`Queued`/`In review`/`Ready to land`/`Done` → 排队/评审中/待落地/已结束；`Now`/`Work`/`Audit`/`Stats`/`Replay` → 当前/工作/审计/统计/回放；`Needs you`/`In flight`/`Up next`/`Latest` → 等你处理/在途单元/接下来/最近动态；`Implementing`/`Waiting for review`/`Rework`/`Approved, waiting to land` → 实现中/等评审/返工/已批准等落地；`Raised`/`Cleared`/`Dismissed`/`Recurring` → 提出/消失/说明原因/重现。`devflow Dashboard` 在两种语言中保持产品名。

**随语言变化的格式。**

| 内容 | 英文 | 中文 | 规则 |
|---|---|---|---|
| 时长 | `18m`、`1h 20m`、`3d 4h` | `18 分钟`、`1 小时 20 分`、`3 天 4 小时` | 不足 60 秒写 `Ns`/`N 秒`；不足 1 小时写分钟；不足 1 天写小时和分钟；再写天和小时；去掉为 0 的低位单位，按当前语言选择单位文字 |
| 相对时间 | `18m ago` | `18 分钟前` | 相对时间由同一时长格式加语言对应的 `ago`/`前` 或消息模板组成；等待中的 `waiting <dur>` 等也用对应消息键 |
| 数量 | `3 units` | `3 个单元` | 英文按单复数选择消息键，中文用单条消息；数字使用千分位，占位符由消息模板插入 |
| 大数 | `7.3B` | `72.9 亿` | 紧凑值在 10,000 以下写带千分位的完整数字（`5,278`）；从 10,000 起英文按 K、M、B、T，中文按 万、亿 取最大单位，换算后小于 100 时保留 1 位小数且不去掉 `.0`，不小于 100 时取整；需要精确值的地方同时显示精确值 |
| 同类项列举 | `idle-a, idle-b` | `idle-a、idle-b` | 同一类条目的列举（例如 target 名、处理异常的会话名）用消息目录里的列表分隔符连接；不同类字段之间用 ` · `，两种语言相同；合并列车展开明细和会话卡片的字段用两列字段表，不用分隔符串成一行 |
| 可访问名称的分段 | `2 done · 1 queued; 1 of 3 landed` | `2 已结束 · 1 排队；3 个里 1 个已落地` | 一个可访问名称或悬停提示由几句拼成时，句与句之间用消息目录里的分段分隔符连接，英文 `; `，中文全角分号“；”；它与列表分隔符是两条目录项 |
| 日期 | `Dec 23` | `12月23日` | 时间轴和图表中的短日期按当前语言格式化；`time[datetime]` 和机器可读日期保持机器格式 |
| 完整时刻 | `YYYY-MM-DD HH:MM:SS UTC±HH:MM` | 同左 | 按 RFC 3339 解析，用浏览器本地时区和当时偏移格式化；不随语言变化，放在悬停提示、明细和展开字段中 |

页头状态文字、Latest 相对时间、任务和单元行、表格、图表标题/单位/日期范围/Data table、分页控件和页面生成的错误提示都使用对应的语言消息键。切换语言触发与刷新相同的按面板显示文字签名更新：受影响面板按新语言重建，未受影响的数据不重新请求；语言切换失败（例如存储写入失败）不阻止本页显示，刷新或渲染失败时按“失败时保留旧内容和状态”的同一回滚规则处理（REQ-dashboard-029、REQ-dashboard-044、REQ-dashboard-059）。

### 数据量大时的显示规则

四视图和共享壳层使用统一的分页、排序和截短规则，避免把全部数据一次画入 DOM；排序让需要留意的条目排在前面。第二版演示的样例、压测数据生成脚本（`web/sample.js`、`web/stress.js`）、`?data=sample`/`?data=stress`、`/prototype-config.json`、原型状态栏的主题/数据源开关、`#proto-bar`、`devflow.prototype.*` 和演示 `smoke.mjs` 的硬编码路径都不进入产品；演示的页面高度、节点数和压测数字只作性能与布局参考，正式页面用现有接口数据和真实浏览器测试覆盖下面的条数、分页保持和排序。回放页的分页规则见“回放”一节（REQ-dashboard-060）。

**统一分页。**

- 每个列表先显示固定首屏条数，其余按页展开；展开到第几页保存在页面内存的分页状态里（按稳定分页键区分，例如 `flight`、`tasks`、`sessions`、`board:<stage>`、`plan:tasks`、`plan:<task>:<group>`、`decisions:user`、`anomaly-groups`、`reasons`、`signals`），跨自动刷新、失败回滚和语言切换保持。分页控件写 `Show {n} more`/`{n} not shown`（随语言显示），写明本次再显示的数量和剩余数量，剩余为 0 时控件消失；不再有“展开全部”的显示全部路径。
- 所有列表的排序都把需要留意的条目放在前面：In flight 和 Board 的未结束列先放 `Returned`、`Unboarded` 和不在排队且达到 5 倍平时用时的超长单元，Queued 列先放无阻塞的单元再按依赖步数；Sessions 把需要关注的会话排前；异常分组把没有接收者的组和超过一天的组排前；Merge train 把状态最差的项目排前；Plan 把选中的单元和与它有依赖关系的单元排前。分页和排序键包含在面板的数据签名里，数据、排序或选择变化时相关面板更新，不因分页展开而重建未变条目。
- 没有分页控件的固定位置保持固定条数并说明数量：`Now` 的异常分组只显示 6 个、其余链接到 Audit；`Latest` 最多 12 条；单元明细的 `Unblocks` 最多显示 24 个、其余只写 `and N more`；会话卡片里不属于任何条目的等待最多画 3 条、其余写 `and {n} more`；折叠的空闲 target 行只写数量和名字。空列表显示各自空状态，不显示分页控件或假数据。

**各位置的首屏和每页条数。**

| 位置 | 先显示 | 每次再显示 |
|---|---|---|
| Needs you | 最久等待的 3 个全文，其余 10 个各一行 | 10 |
| In flight | 15 | 25 |
| Tasks | 6 | 10 |
| Up next 的 `Dependencies met`、`Next` | 各 8 | 20 |
| Up next 的 `Later` | 默认收起，展开后 20 | 20 |
| Sessions 的运行中的会话 | 6 | 12 |
| Sessions 的 `Offline` 组 | 默认收起，展开后 6 | 12 |
| Now 的 Merge train 摘要的项目组（多个项目时，分页键 `trains-summary`） | 3 | 5 |
| Work 的 Merge train 面板的项目组（多个项目时，分页键 `trains`） | 3 | 5 |
| 一个 target 排队的合并段 | 失败的全部 + 队首 3 个（多个项目时队首 1 个） | 10 |
| Now 里的异常分组 | 6，其余链接到 Audit | — |
| Latest | 12 | — |
| Board 的每一列 | 8 | 24 |
| Plan 的任务 | 10，缺省只展开一个 | 10 |
| Plan 的每个步骤列 | 10 | 20 |
| Decisions 的每个分组、异常说明的批次、一批里的决策 | 15 | 30 |
| Audit 里的异常分组 | 12 | 24 |
| 一个异常分组里的异常 | 10 | 20 |
| `Top dismiss reasons` | 3 | 20 |
| `Rule improvement signals` | 4 | 20 |
| 单元明细里的 `Unblocks` | 24，其余只写数量 | — |

**不分页的规则。**

- 只登记一个项目且地址未指定 `project` 时，页头的项目导航显示该项目名的单项目标签（`<span class="project-only" title="<项目名>">`），不显示 `All projects` 和各项目链接；登记多个项目或已选定项目时，登记项目超过 4 个时页头的项目链接换成下拉框，选项仍含全部项目和每个项目，选后保留当前视图，不超过 4 个时保留 `All projects` 和各项目链接；页头一行放不下时先改用下拉框，仍放不下再折行，折行后控件保留间距。
- Now 的 Merge train 摘要和 Work 的 Merge train 面板都把空闲 target 折成一行，只写数量和名字；只有一个项目且 target 不超过 3 个时不折。Work 面板的 Recent landings 跨项目合在一起按 `landed_at` 从新到旧取 5 条。
- Stats 有多个项目时用项目对比表加选中项目显示，对比表不按项目分页；对比表的 `Units finished`、`Returns`、`Token usage` 在 7 天和 30 天窗口下带按天走势线，选中行后显示该项目统计。
- 跨项目显示 issue 时写 `repo#N`（不带 owner），仓库名超过 9 个字符时截短到 9 个字符并带省略号；完整 `owner/repo#N` 留在链接 `aria-label` 或文本引用 `title` 的悬停提示中。标题最多两行，会话名、target 名和项目名超长时截短并保留完整 `title`（`.project` 单行省略，不撑宽页面），Plan 节点上的会话名例外，放不下时整个折到下一行、不截短；缘由、说明等自由文本允许在任意位置断行，不产生页面横向溢出。
- 单项目上下文（`project` 参数非空或只登记一个项目）使用 `#N`，不显示项目徽章；多项目视图里只有待定事项、异常分组和决策带项目徽章，单元和任务以 `repo#N` 写明项目。分页和截短不改变内部稳定键、链接地址或数据接口。

### 刷新

页面每 5 秒自动刷新一次（REQ-dashboard-004），上一次请求没有返回时不发下一次；`document.visibilityState` 为 `hidden` 时自动刷新的那一轮直接跳过，不发 `/api/v1/dashboard`，也就不触发随后的 observe 请求，重新可见时若用户没有手动暂停则立即刷新一次，之后照 5 秒周期继续，手动暂停的保持暂停，手动刷新不受影响；一次读取 10 秒没有返回按失败处理。页头刷新控件组提供暂停/恢复和手动刷新：`#refresh-toggle` 在 `Pause refresh` 和 `Resume refresh` 之间切换，暂停只跳过自动刷新发出的新请求，已在进行的请求继续按原语义完成，恢复后不立即请求、等下一个周期；`#refresh-now` 在任何状态下都可用，没有进行中的请求时立即发一次带项目参数的 `GET /api/v1/dashboard`（`cache: "no-store"`、10 秒超时和 `AbortController` 与自动刷新相同），已有请求进行中时点击不叠加，不改变暂停状态和周期。暂停状态只保存在内存里，不写存储（REQ-dashboard-045）。切换视图或布局不重新请求 `/api/v1/dashboard`，只按当前视图重画/恢复已有模型；切到 Work 的 Board 布局时立即为 busy、已展开或已有详情的 target 请求 TrainView，这是切换视图或布局唯一会发的请求（见“Merge train”）；切换项目请求新项目的数据；切换界面语言不改变地址、查询参数和请求，也不重置刷新周期。

刷新按视图和面板的规范化数据、当前界面语言与实际显示文字签名决定是否更新。每个面板或视图区块（Now 的状态横幅、Needs you、流转条、In flight、Tasks、Up next、Sessions、Merge train 摘要、Agent anomalies 简表、Latest；Work 的 Merge train 面板、Board 列、Plan 任务和步骤列；Audit 的 Decisions 分组/批次/行、Agent anomalies 的当前分组/收敛/原因/信号；Stats 的项目对比表、每个项目关键数字、Cycle time、Flow and quality、Token usage、Reported content 和每张图）的签名只由影响该区块显示结果的规范化输入、当前语言、排序/过滤/选中状态以及该区块实际显示的相对时间文字组成，不直接包含原始 `now`；两次刷新只推进 `now` 而没有跨过任何显示时长文字边界时签名相同，字段、顺序、过滤结果、当前语言或显示时长文字变化时签名不同。签名相同的面板直接跳过，不构建候选 DOM、不调用 `cloneNode`、不分配节点，也不改动 `hidden`、`aria-expanded` 或其他属性；签名变化的面板先在文档之外构建，全部成功后才提交，任一区块渲染抛错时不修改线上任何 DOM、状态、焦点和滚动，保留上一次的内容和时间，页头状态显示 `stale`。切换界面语言只改变签名中的语言和受影响面板的显示文字，不重新请求数据；分页页码是页面状态，不因签名相同或语言切换重置。不再使用整区克隆快照（REQ-dashboard-044、REQ-dashboard-059、REQ-dashboard-060）。

提交按稳定键局部匹配已有节点和候选节点，重复项带 `data-render-key`；键和渲染内容都未变的节点连同子树原样复用，只有变化、新增、删除或移动顺序的节点才更新、插入或移除。Work Board 在列、卡片和分页控件三级按 `data-key` 匹配，一张卡片变化时不替换其他卡片或整块看板；In flight/Up next 按 `unit:<project>:<id>` 匹配行；Tasks 按 `task:<project>:<id>` 匹配；Sessions 按 `session:<name>` 匹配；Decisions 按 `decision:<project>:<id>` 和 `dismissal:<at>|<reason>` 匹配；异常分组和卡片按 `anomaly-group:<...>` 与卡片键匹配；Plan 任务组按 `plan:task:<project>:<id>`（Root 组 `plan:task:root`）匹配；Stats 的对比表行、阶段行、图表和表格按 `stats-project:<project>`、`stats-phase:<project>:<phaseKey>` 及图表键匹配；Merge train 按 `train:<project>:<target>`、空闲 target 折叠行和项目分组匹配，Now 的摘要 target 行按 `train-line:<project>:<target>` 匹配；分页控件按 `pager:<key>` 稳定键匹配。刷新前收集焦点键、内部滚动键、打开的 details、窗口滚动、选中的文本和分页页码，提交后恢复：所有链接、按钮、`summary` 和分页控件有唯一的 `data-focus-key`，复用节点保留焦点，被替换的节点按焦点键恢复，找不到匹配时焦点落回文档且不抛错；带 `data-scroll-key` 的容器（至少 `board`、`plan:<first unit key>`、`convergence`、`stats-projects`）保存和恢复 `scrollLeft`/`scrollTop`，窗口的 `scrollX`/`scrollY`、地址 hash 和内容锚点保持不变；展开状态（包括任务行、单元行/卡片、Needs you 的单行、决策批次和决策行、异常分组、Plan 任务组和节点选择、阶段行、`How these numbers are counted`、每张图的 `Data table`）、分页展开页码、筛选状态、Plan 选中单元、Stats 对比表选中项目、内容锚点和打开的表格保持，新出现的行、卡片和分组默认收起；未变节点不替换，原生 `title` 提示和浏览器选区因此保持。语言切换走同一局部更新路径，更新受影响面板的显示文字和 `<html lang>`，同时保持上述全部状态、页码、选中项和焦点（REQ-dashboard-028、REQ-dashboard-040、REQ-dashboard-044、REQ-dashboard-058、REQ-dashboard-059、REQ-dashboard-060）。

失败时保留已经显示的内容、展开状态和已显示的条数，页头吸顶使 `#status` 和失败提示在任意滚动位置可见，写明 `Cannot reach the service`（请求 10 秒没有应答时为 `The service did not answer in 10 seconds`）和内容是什么时候的，继续按间隔重试，恢复之后自动更新；渲染失败回滚不改变当前视图、筛选、Plan 选择、展开状态、焦点和滚动，页头显示 `Cannot display data` 和内容是什么时候的。数据已经读到、只有共享/视图模块加载失败时，页面写明 `The page did not load completely; it will reload automatically`（状态 `data-state="incomplete"`，圆点为红色）；第一次失败只显示提示，下一次读到数据时再试一次加载，仍然失败才重新载入。地址不变，选中的项目和视图因此保留；加载成功后重新计数。两次重新载入至少间隔 60 秒，上一次的时刻记在 `sessionStorage`，记录的时刻晚于现在时当作没有记录；`sessionStorage` 不可用时只显示提示，不自动重新载入。期间数据也没有读到的，仍按“Cannot reach the service”处理，等服务恢复之后再判断，不自动重新载入（REQ-dashboard-032、REQ-dashboard-045）。

Merge train 摘要和面板都不在 `/api/v1/dashboard` 的签名里：摘要和面板各自在自身状态签名变化时局部更新。摘要的签名只看 fleet 和 report，不包含 target 的 `detail`、`loading`、`detailError`，TrainView 应答不改变摘要的签名；Work 面板按 `train:<project>:<target>` 保持展开的 target 详情和分页页码，空闲 target 折叠行和最近落地随状态更新。TrainView 只在 Work 的 Board 布局显示时请求，进入 Board 布局时立即为 busy、已展开或已有详情的 target 请求，每轮刷新也为这些 target 重新请求，并保持焦点和窗口/内部滚动；摘要不请求 TrainView。dashboard 请求失败或跳过时摘要和面板都不刷新，它们的请求或渲染失败不改变其他面板、页头 `#status` 或 dashboard 主请求节奏；observe 失败保留旧内容并显示 stale，恢复后清除（REQ-dashboard-050、REQ-dashboard-051）。

### 视图条目与共享组件

视图注册表 `internal/dashboard/web/redesign/views.js` 的 `VIEWS` 依次为 Now、Work、Audit、Stats 各登记一个条目 `{ key, label, badge(model), blocks(model, ctx), usesObserve }`：`key` 是地址里的 `view` 值，`label` 是页签文字的英文消息键，`badge` 返回页签徽标或 `null`，`blocks` 返回带签名的区块列表，不创建 DOM、不读写存储、不发请求；`ctx` 是内核交给区块的上下文，其中 `ctx.ui` 保存界面状态，`ctx.rerender()` 请求重画当前视图。每个视图的模块导出它的完整条目（例如 `internal/dashboard/web/redesign/views/now.js` 的 `nowView`），`VIEWS` 只按次序列出这些条目，不补写或改写字段。`usesObserve` 声明视图的区块是否读取 observe 数据（Merge train 的 fleet、report 和 target 详情），可以是布尔值，也可以是以当前布局为参数的函数：值为 `false` 时，observe 应答到达只更新模型和页签徽标，不重画这个视图；函数以当前布局为参数调用（传 `state.layout`），结果为假时同样不重画；未声明或取其他值都按读取处理。Now 的区块读取 observe 数据（Merge train 摘要），条目写 `usesObserve: true`；Work 在 Board 布局读取 observe 数据（Merge train 面板），Plan 布局不读取，条目写 `usesObserve(layout) { return layout !== "plan"; }`；Audit、Stats 的区块不读取，条目声明 `usesObserve: false`。页签徽标随每次 fleet 和 report 应答更新，与当前视图是否读取 observe 数据无关。

界面状态写入 `ctx.ui`（展开、翻页、筛选、选时间窗、选中）时，内核同步重画当前视图，新出现的行和展开后的正文按当前模型构建，不沿用上次构建时的数据。界面状态变化、`ctx.rerender()`、经页签或浏览器历史切换视图以及切换界面语言，在 dashboard 数据、项目和 observe 状态都没有变化时沿用上次构建的模型，切换语言只把模型里唯一带文字的 observe 错误换成新语言；新的 dashboard 应答或 observe 状态变化时重建模型。建模型时解析过的时间字符串按字符串缓存、跨轮次复用，一轮刷新里与上一轮相同的时刻不再解析；缓存将超过 20000 条时清空。一次签名变化只重画一次，与打开了多少个 `<details>` 无关。

各视图共用 `internal/dashboard/web/shared/ui.js` 的组件，其中以下接口是视图之间的约定：

- `pager(ui, key, items, render, initial, step)`：页码保存在 `ui` 的 `pager:<key>`，键盘触发后的焦点位置按“页面共同规则”。
- `disclosure(ui, key, summary, body, options)`：开合状态保存在 `ui` 的 `key`；`options.onToggle(open, details)` 在每次展开或收起之后调用，视图响应开合用它，不另挂 `toggle` 监听。
- `tag(text, tone, iconName, options)`：芯片。给出 `options.label` 时，可见文字是它的简写，`options.label` 是悬停提示和可访问名称，芯片以 `role="img"` 呈现给辅助技术；超长提示 `5× usual` 用这种写法。
- `statusText(status)`：单元或条目状态的显示文字。生命周期状态和 `Unknown` 按当前语言显示，空值显示 `Unknown`，页面不认识的状态按服务给出的原样显示，不查消息目录；`pill(status)` 的文字取自它。

主页面和回放页面共用 `internal/dashboard/web/shared/i18n.js` 的消息函数。同一句英文在页面上有两种意思、中文译法不同时用 `tc(context, source, params)`：目录键是 `<context>|<source>`，英文界面显示 `source`，中文目录缺这个键时显示 `source` 并记为缺译，占位符的填法与 `t` 相同。回放页面播放控制的上一件、下一件是 `tc("playback", "Previous")` 和 `tc("playback", "Next")`，与 Up next 分组的 `Next` 是两条目录项。

### 无障碍

页面把跳到主内容作为 `body` 的第一个可聚焦元素：`a.skip-link`（`Skip to content`，焦点键 `skip-link`）平时用 clip 和 1px 尺寸视觉隐藏但仍在可访问树和 Tab 顺序中，获得焦点时显示在页头之上；用键盘激活后移动到 `main#content`，地址 hash 为 `#content`，不触发请求，目标不被吸顶页头遮挡：页面根元素的 `scroll-padding-top` 等于页头当前高度加 8px，页头因折行、折回一行或读取状态折行而变高变矮时随之更新（REQ-dashboard-046）。

主页面只有一个名为 Replay 的链接，即页头第五个 `Replay` 标签；只登记一个项目且地址未指定 `project` 时项目导航显示该项目名的单项目标签，其余情况登记项目不超过 4 个且链接放得下时保留 `All projects` 和各项目链接，登记项目超过 4 个、页面宽度不超过 760px 或链接放不下时是带可访问名称 `Project` 的下拉框（宽度规则见“页头”），不再有每项目重复的 Replay 链接；回放页面页头的四个视图标签带同一个项目回到主页面（REQ-dashboard-033、REQ-dashboard-056、REQ-replay-020）。

所有链接、按钮、`summary`、下拉框、分页控件、图表和带 `tabindex` 的控件都有统一的 `:focus-visible` 轮廓（2px 实线、2px 偏移，与相邻背景对比度至少 3:1），包括视图标签、项目切换、语言切换、刷新控件、行首展开按钮、任务/单元/决策/异常/Plan/图表/Data table 的切换控件、分页按钮、跳转链接和图表图形。所有原生按钮、链接、`summary` 和项目下拉框可用 Tab 到达并用 Enter、Space（下拉框用键盘选择）操作，不覆盖原生键盘行为，不设置键盘陷阱；方向键、Home、End、Escape 只用于可聚焦图表读数，不拦截其他控件的键盘操作。页头 EN/中文语言切换按钮可键盘到达和操作，当前语言用 `aria-pressed` 表示，两个按钮的可访问名称可区分；页头主题切换的三个按钮同样可键盘到达和操作，当前选择用 `aria-pressed` 表示，组和按钮的可访问名称可区分。

所有 `summary`、行首展开箭头、筛选按钮、语言按钮、主题按钮、分页控件、图表和切换控件有非空且可区分的可访问名称，伪元素箭头不进入名称：单元行按钮名称 `Details for <完整 issue 标签>`，Work 卡片名称包含 issue、标题和状态，Tasks 展开名称包含任务 issue 和 `Units without a task`，Needs you 单行展开名称包含问题或待定事项标识，Decisions 批次和决策行名称包含各自的决策数、问题或 `decisions` 标识，异常组名称包含项目、种类和接收者，Plan 任务组名称包含任务 issue 或 `Units without a task`，Plan 节点名称包含 issue、标题、状态和 pressed 状态，Stats 对比表项目按钮包含项目名和 `aria-pressed`，分页控件名称包含要再显示的数量和剩余数量，每张图的 `Data table` 摘要保留可见文字 `Data table` 并增加 `aria-label="Data table: <图表标题> · <日期范围>"`，不带图表键；筛选按钮、窗口切换、语言切换和对比表选中用 `aria-pressed`，展开控件用 `aria-expanded` 和 `aria-controls`，指向正确正文或明细容器。添加 `aria-label` 不改变可见 `textContent`；页面生成的可见文字和可访问名称都按当前语言显示，账上内容按原文显示（REQ-dashboard-040、REQ-dashboard-046、REQ-dashboard-059、REQ-dashboard-060）。

页头读取状态和年龄文字不每秒重写 `aria-live`：只有读取状态变化或错误时重写 `role="status" aria-live="polite"` 的状态文字，每秒变化的相对年龄放在非 live 区域（`aria-live="off"` 或普通文本），并用 `title` 提供完整本地时刻；图表提示 `role="status"` 只在用户交互时出现和隐藏，不随刷新频繁宣布。38px 视觉行允许，但行首展开按钮和整行点击的有效命中区至少 24×24 CSS px（满足 WCAG 2.2 AA 目标尺寸及间距例外，必要时扩大按钮的可点击区域），焦点轮廓和键盘操作完整；主要页头/面板按钮保留足够可达尺寸。

颜色不单独表达含义：状态胶囊、列标题、警示、链接、次要文字、焦点轮廓和标记在浅色和深色主题下满足 WCAG AA 对比度（文本至少 4.5:1，图形、进度分段、边框和控件至少 3:1；具体色阶见“配色”）；任务进度条旁显示与 `aria-label` 分解一致的可见文字明细；`Returned`、`Unboarded` 和超长提示带图标和文字。支持强制颜色模式（Now 线路和 Work Board 列头的站点在强制颜色下用边框画，空心和实心可分）和 `prefers-reduced-motion`：减少动态效果时关闭或最短化动画、过渡和 `scroll-behavior: smooth`，正常模式过渡短促且不影响状态同步。窄屏保留自然响应式，在 360/400/820/1100/1440 宽度下页面无横向溢出（Board 在桌面保留内部横向滚动），不新增移动端专有适配、断点、触控尺寸或移动端验收项（REQ-dashboard-008、REQ-dashboard-024、REQ-dashboard-025、REQ-dashboard-026、REQ-dashboard-046）。

验收必须包含真实浏览器里的键盘和读屏走查，而不只看配色脚本或 DOM 断言：按 Tab 首先到 `Skip to content` 并跳到 `main#content`，用真实键盘 Tab/Space/Enter 走遍页头（含项目下拉框、第五个 Replay 标签和 EN/中文语言切换和主题切换）、四个视图标签、筛选、分页控件、展开控件、Plan 任务组和节点、Stats 对比表行和图表，确认没有键盘陷阱、焦点轮廓清晰且对比度达标、可访问名称可区分、`aria-expanded`/`aria-controls`/`aria-pressed` 正确；用读屏检查状态区域不每秒刷屏、切换语言后 `html lang` 和界面文字更新而账上内容不变、图表方向键/Home/End/Escape 读出日期与精确值、Data table 可展开读取，确认 38px 视觉行的命中区和焦点满足 WCAG 2.2 AA；同一走查在浅色/深色、强制颜色、减少动态效果和 360/400/820/1100/1440 宽度下各做一遍并记录结果（REQ-dashboard-046、REQ-dashboard-056、REQ-dashboard-059、REQ-dashboard-060）。

### 回放

回放页面是播放器：页头下面依次是时间段工具栏和播放工具栏，再下面左边是时间线，右边是经过和遥测明细面板。视口宽于 1080px 时两边各自在内部滚动，数据再多页面高度也不变；视口不超过 1080px 时页面高度随内容变化，与演示一致（REQ-replay-034）。窗口宽于页面宽度上限时，页头、两条工具栏和下面的舞台按[页面共同规则](#页面共同规则)收进上限并居中，页头和两条工具栏的底色与底边仍横贯窗口（REQ-replay-039）。上限宽度下内容宽 1552px，播放工具栏的控件，含缩放组，在中文和英文下排成一行；窗口比上限更窄、控件放不下时才折行。页面的数据只取自 `GET /api/v1/replay` 和 `GET /api/v1/replay/telemetry`，全程只有同源的 GET 请求。来自接口的文字，除会话写进账的文字经插入 HTML 的辅助放进页面外，一律作为文本节点插入，随数据变化的尺寸和位置通过 CSSOM 写进自定义属性，不用内联脚本和内联样式；在 360、400、820、1100、1440 宽度下没有横向溢出。页面上凡是按 `buckets[]` 和 `days[]` 显示模型请求次数和工具调用次数的地方，包括时间线上的每日汇总、悬停提示和汇总面板，以及会话的排序和忙闲分档，都按下面的口径计数：模型请求次数是 `requests`，不加 `errors`，其中失败的是 `errors`；工具调用次数是 `tool_calls`，其中失败的是 `tool_failures`。这些字段的口径见[回放的数据接口](#回放的数据接口)。遥测明细的汇总按已经取到的记录逐条计数，失败的模型请求也逐条判定，规则见下文遥测明细一条；它与 `buckets[]` 和 `days[]` 里的数来源不同，不一定相等：取消的请求在遥测明细里算失败，却没有 `api_error`，不在 `errors` 里；找不到对应 `api_request` 的 `api_error` 在遥测明细里算一次模型请求，却不在 `requests` 里。

- 页头：依次是品牌链接、项目切换、视图标签、读取状态、重新读取按钮、EN/中文语言切换和主题切换（REQ-replay-020）。与主页面的页头不同的是：回放总在选定的一个项目上播放，项目切换里没有 `All projects`；回放页面不会定时重新读取，页头没有暂停和手动刷新；多一个重新读取按钮。品牌链接 `devflow` 与主页面的品牌链接一样，指向主页面的缺省入口 `/`，不带项目；它是页头的一部分，不是另外的返回链接，项目由四个视图标签带回主页面。项目切换按已登记的项目画：地址里的项目已登记、且只登记了这一个项目时是单项目标签；地址里是未登记的项目时，把登记的项目画成可以选择的链接或下拉框；登记多个项目时，用链接还是下拉框、页头放不下时怎样折行，都按主页面[页头](#页头)的规则，折行时读取状态、重新读取按钮、语言切换和主题切换作为一组折到下一行。用链接时每个项目一个链接，当前项目带 `aria-current="page"`；用下拉框时它的可访问名称是 `Project`，地址里没有项目时首项是 `Choose a project`。视图标签依次是 `Now`、`Work`、`Audit`、`Stats` 和当前页的 `Replay`（带 `aria-current="page"`），前四个链接到主页面 `/`，带上 `view`（Now 省略）和同一个 `project`。读取状态写正在读取、读取失败的说明，或者读取完成和经过的条数，悬停提示写内容的完整时刻；重新读取按同样的参数再读一次，失败时读取状态的写法见[错误与失败语义](#错误与失败语义)。`body` 的第一个可聚焦元素是跳到主内容的链接。
- 时间段工具栏：`Last day`、`Last 7 days`、`Last 31 days` 三个常用项，与当前时间段相符的一项带 `aria-pressed="true"`；`From` 和 `To` 两个按本机时区填写、精确到分钟的日期时间输入框，以及 `Apply` 按钮；旁边写这段时间的长度和“按本机时区、最长 31 天”的说明。选常用项或按 `Apply`，页面把起止时刻换算成 RFC 3339 写进地址的 `from` 和 `to`，用 `pushState` 记进浏览器历史，再重新读取；浏览器后退和前进时按地址重新读取（REQ-replay-019）。
- 播放工具栏：上一件、播放或暂停、下一件；每秒 1、3、10、60 分钟四档速度；当前时刻，以及在实施、等评审、已批准还没有落地的单元各有几个，口径见 REQ-replay-007；单元的筛选框和 `At the playhead` 开关；1、2、4、8、16、32 倍的缩放。
- 时间线：所有行共用一条时间轴，播放头是贯穿各行的一条竖线（REQ-replay-005）。在轨道上点击就把播放头移到那一刻，按住横向拖动时播放头跟着走，不另设拖动条。时间线可以聚焦：左右方向键每次移动一段，即 `bucket_seconds`，按住 Shift 移动十段，Home 和 End 到两端，Page Up 和 Page Down 到上一件和下一件，空格播放或暂停；焦点在页面本身时空格也播放或暂停，焦点在输入框和下拉框里时这些键不改变播放。缩放时播放头在屏幕上的位置不变；播放时播放头要走出视口，视图就跟着它横向滚动。服务没有运行的时段画成贯穿各行的阴影（REQ-replay-014）。刻度的间隔按可用宽度取，刻度上的日期按界面语言书写（REQ-replay-029）。
- 时间线的行从上到下是会话行、`Decisions and questions`、`Anomalies raised`、单元行和缺省收起的 `No work phase in this range`。
- 会话行：每个会话一行（REQ-replay-011），缺省列出哪几个见下文的条数表。上面一条按遥测画忙闲，五档，越忙越醒目：浅色主题越深越忙，深色主题越浅越忙，深浅的算法见下文会话一行的规则；没有遥测的地方按 REQ-replay-013 的次序标成不知道、在等、在等用户决定，都不是的留成点状底纹。下面一条细线画这个会话登记的等待记录和它提出的待定事项，有没有遥测都画（REQ-replay-015）。原始遥测过了保留期的日子，即 `days[]` 里的每一天，在同一条时间轴上画成一个汇总块，不分忙闲，用中性的 `--surface-2` 底色和虚线边框，写当天的汇总 `N model requests · N tool calls · N tokens`；汇总块的悬停提示只写日期、模型请求次数和其中失败的次数、工具调用次数和其中失败的次数、token 合计，各数与汇总面板里的一致，不写 `active_seconds`（REQ-replay-017）。某个会话在 `days[]` 里没有某一天的记录时，这一天不画汇总块，也不写成 0：与没有遥测记录的段一样，按 REQ-replay-013 的次序标成不知道、在等、在等用户决定，都不是的留成点状底纹；行首的标签也不写 `daily summary only`，同样按这个次序写，都不是的写没有收到遥测（REQ-replay-017）。`raw_since` 当天早于它的部分画成 `--line` 底色，写 `raw telemetry deleted`。行首的标签用文字写播放头所在时刻这个会话的情况：在活动、在等什么、在等用户决定、服务停着所以不知道、没有收到遥测，播放头落在只有每日汇总的日子里写 `daily summary only`，落在 `raw_since` 当天早于它的部分写 `raw telemetry deleted`。这段文字是一个按钮，播放头所在时刻这个会话有活动或者有每日汇总时可以点：有活动时，点它打开播放头所在那一段的遥测明细；播放头落在只有每日汇总的日子里时，点它让右边的面板切到 `Telemetry`，显示这个会话那一天的汇总面板，不向遥测明细接口请求 `raw_since` 之前的记录（REQ-replay-017）。点时间线上的汇总块与点行首的按钮效果相同，同样打开这个会话那一天的汇总面板，也不请求遥测明细接口。汇总面板的标题是会话名和日期，下面说明这一天的原始遥测已经过了保留期，只保留了当天的合计，再写 `days[]` 里这一天的模型请求次数及其中失败的次数，前者是 `requests`，后者是 `errors`；工具调用次数及其中失败的次数，前者是 `tool_calls`，后者是 `tool_failures`；token 合计 `tokens.sum`，另用一行写 `tokens` 的 `input`、`output`、`cache_read` 和 `cache_creation` 四类分项。模型请求和工具调用的次数及其中失败的次数都是当天的合计，不一定等于有原始遥测时遥测明细按记录计算的汇总，原因见上文的计数口径；token 取自每日汇总，来源是指标，与按记录相加的结果可能对不上（[ADR-tokens-by-agent-link](../../adr/adr-tokens-by-agent-link.md)）。`active_seconds`、`compactions` 和 `subagents` 不显示。悬停提示写这一段的模型请求、工具调用、活跃秒数、token、失败的次数和开着的等待。点一段有活动的时间，右边的面板切到 `Telemetry` 标签页，列出这一段的记录（REQ-replay-038）。忙闲用同一种蓝的五级，浅色主题由浅到深，深色主题反过来；这五级必须与“配色”一节的阶段色一样，在浅色底 `#ffffff` 和深色底 `#171b22` 上都通过有序色阶的校验。
- 标记行：`Decisions and questions` 一行，用户决策画实心菱形，Agent 决策画空心菱形；说明异常原因时记入账的决策不画，它已并进经过里说明原因的那一条。待定事项从提出到有结果画成一段，没有结果的画到现在。`Anomalies raised` 一行，每条提出的异常一个刻度。
- 单元行：上面是 `Units` 一组的标题，标题旁写单元行的条数，设了筛选时的写法见条数表后面单元的筛选一条。只画在这段时间里有阶段的单元，以及有落地、完成或撤回标记的单元。时间段开始之前已经处在某个阶段的单元，按 `initial` 从时间段的起点画起，这段时间里一直没有新事件的也画一行。单元行按最早有动静的时刻排列，即阶段的开始、落地、完成、撤回和各个刻度里最早的一个，同一时刻按编号（REQ-replay-004）。阶段画成色块：实现中、等评审、已批准等落地依次用“配色”一节里 In progress、In review 和 Ready to land 的三级蓝，返工是带斜纹的琥珀色，不只靠颜色区分。落地画实心绿菱形，完成画空心绿菱形，撤回画空心灰菱形。建立、派发、计划变更、重新开始、上车、下车各画一个刻度，下车的刻度是琥珀色。单元下面的小圆点是它的工作项完成的时刻。行首的标签写播放头所在时刻这个单元的阶段，不在阶段里的写它最近一次落地、完成或撤回。
- `No work phase in this range`：缺省收起，标题旁写这一组的单元数，里面是这段时间里有事件、但没有进入过阶段也没有落地、完成或撤回标记的单元；单元的工作项在这段时间里完成，也算这个单元有事件。展开后同样每个单元一行，与单元行分开按页展开（REQ-replay-004）。`initial` 里既不在阶段里、这段时间里也没有事件的单元不列在这一组里，不计入标题旁的单元数，也不画单元行。这一组的分页见下文的条数表，筛选框和 `At the playhead` 对它的作用以及设了筛选时标题旁的写法，见条数表后面单元的筛选一条。
- 经过和遥测明细面板有 `Log` 和 `Telemetry` 两个标签页，标签是 `role="tab"` 的按钮，当前的一个带 `aria-selected="true"`；一次显示一个，缺省是 `Log`。点会话行上一段有活动的时间，面板切到 `Telemetry`。切换标签页只换显示的一页，另一页的内容和状态不变：经过只看的会话、种类开关、往前取过的条数和展开的各条都保留，`Telemetry` 仍是上次点开的那一段和已经取到的记录，或者上次打开的那个会话、那一天的汇总面板。还没有点开过任何一段时，`Telemetry` 写 `Select an active segment on a session lane to list its model requests and tool calls.`（REQ-replay-038）。
- 经过：列出播放头之前的事，最近的在上面（REQ-replay-010），合并、排序和归属会话的规则见下文。顶部的会话下拉框可以只看一个会话，`All sessions` 是全部；选了会话时，时间线上其他会话的行变淡，选中的会话的行一定显示（REQ-replay-022）。四个种类开关按事件、等待、待定事项和决策、异常四类显示或隐藏，缺省四类都显示；每个开关带这一类在这段时间里的条数，只看一个会话时只算这个会话的条目；四类都关掉时写 `Nothing in this range matches the filters.`（REQ-replay-036）。旁边写到播放头为止有多少条、一共多少条。每条写时刻、会话、做了什么、哪个条目、缘由和起因。事件和等待的原因、待定事项的问题和结果、说明原因、决策的理由和更正的原因用 `*_html` 字段显示，块级内容放块容器，一条经过里展开时显示全文，收起时由样式截成两行；`returned`、`unboarded`、`withdrawn` 和 `reopened` 没有 `reason` 时回落到 `note`，HTML 同样回落到 `note_html`；决策一行写问题、“: ”和选择的摘要容器。时间线的悬停提示仍是文本。起因按种类写：事件写它所属条目的引用和事件名，例如 `#17 已上车`，不写条目编号和标题；决策、待定事项、等待记录写种类和编号，再接问题或原因，例如 `决策 3：<问题>`、`待定事项 1：<问题>`、`等待记录 7：<种类>，<原因>`，问题和原因按 Markdown 渲染的 HTML 插入，起因的拼句用 `messageWithSlot` 把问题和原因放进节点；结构字段缺失时写 `text`，`text` 也没有时写种类和编号。事件没有缘由的写 `No reason recorded`，没有登记起因的写 `No registered cause`（REQ-replay-009），补登的带标记（REQ-replay-021）；合成的异常那一条写条数，列出其中每条异常。决策的 `corrections[]` 不为空就带 `Corrected` 标记，更正晚于播放头或者晚于时间段的也算；更正记录收在这一条的展开部分里，缺省收起：条目上有一个带 `aria-expanded` 的开关，写更正的次数，例如 `2 corrections`，收起时展开部分对视觉和读屏都隐藏，展开和移动播放头是两个操作，互不牵连；展开之后按 `corrections[]` 写每次更正的时刻、更正人、原因和更正之前的内容，分别取自每次更正的 `at`、`by`、`why` 和 `before`（REQ-replay-035）。点一条的时刻，播放头移到那里；条目是单元的，时间线滚到这个单元的行：这个单元在 `No work phase in this range` 里的，先展开这一组；这一行还在没有展开的页里时，先展开到它所在的那一页。
- 遥测明细：顶部写会话名和这一段的起止时刻，先给汇总：模型请求和工具调用各多少次、其中各失败多少次、token 合计，以及按工具名统计的次数，次数多的在前，次数相同的按工具名排，列排在前面的 8 个工具，其余的工具合成一行，写有几个工具、共多少次调用，各行的次数加起来等于汇总里工具调用的次数；工具调用次数是 `tool_result` 的条数，其中失败的是 `success` 表示失败的条数。模型请求的结果以 `api_error` 和 `request_status` 为准（见 [telemetry](design-telemetry.md#保存的内容)），一次模型请求在汇总里只算一次、在明细列表里只列一条，按下面的规则对应和计数：一条 `api_request` 是一次模型请求，它的 `request_status` 表示失败或取消时算失败，这类取值不区分大小写，有 `error`、`failed`、`failure`、`cancelled`、`canceled`、`refused` 和 `timeout`；`api_error` 的 `request_id` 与某条 `api_request` 相同时，它是那次请求的错误明细，不单独成行，它的状态码、错误说明和尝试次数放进那条请求展开后的明细里，这次请求算失败，即使 `request_status` 为空；`api_error` 找不到对应的 `api_request`，即没有 `request_id`，或者那条请求不在已经取到的记录里时，单独成一行，算一次失败的模型请求。汇总里模型请求的次数和其中失败的次数按这些规则数出；再取到一页时，按已经取到的全部记录重新对应。汇总按已经取到的记录计算，还有没取到的写明。下面是明细列表，每条写时刻、模型名或工具名、耗时和结果，每次模型请求另写 token 的各项（输入、输出、读缓存、写缓存）、失败时的错误说明和尝试次数。`Failures only` 打开时，明细列表只列已经取到的记录里失败的模型请求和工具调用，模型请求按上面的规则对应和判定，列出的模型请求的条数正好是汇总里失败的模型请求次数；汇总不随它变；已经取到的记录里没有失败的，写 `No failures in the records loaded.`（REQ-replay-037）。工具调用的成败看 `success`，布尔值和字符串 `"true"`、`"false"` 两种写法都认。明细一次取接口的一页，最多 500 条，还有的用 `Load more records` 再取（REQ-replay-018）。

数据量大时，回放页面按下表限制一次画出的内容，压测数据下画完的用时和画完之后单个任务的用时见 REQ-replay-032、REQ-replay-033：

| 位置 | 先显示 | 每次再显示 |
|---|---|---|
| 会话行 | 这段时间里最活跃的 6 个，经过里选中的会话另外加上 | 全部，可以再收起 |
| 单元行 | 60 | 60 |
| `No work phase in this range` 里的单元 | 收起，展开后 60 | 60 |
| `Decisions and questions` 和 `Anomalies raised` 两行的标记 | 不超过 200 个时逐个画，超过时改画 160 格的密度柱 | — |
| 经过 | 播放头之前最近的 120 条 | 120 |
| 遥测明细 | 接口的一页，最多 500 条 | 接口的下一页 |
| 遥测明细汇总里按工具名统计的次数 | 排在前面的 8 个工具，其余的工具合成一行 | — |

- 会话按这段时间里模型请求和工具调用的总数从多到少排，总数相同的按会话名排，前 6 个是最活跃的：不早于 `raw_since` 的部分加 `buckets[]` 各段的 `requests` 和 `tool_calls`，`days[]` 的日子加每日汇总的 `requests` 和 `tool_calls`，同一段时间只算一次；`raw_since` 所在的那一天不在 `days[]` 里，只按段计算。会话多于 6 个时，会话一组的标题旁有展开全部和收回到最活跃 6 个的按钮（REQ-replay-022）。
- 单元行和 `No work phase in this range` 里的单元各用自己的分页状态，展开一处不改变另一处的页数（REQ-replay-023）。单元的筛选框按单元的 issue 和标题做不区分大小写的部分匹配，issue 用数据接口给出的 `owner/repo#N` 写法，所以输入 `15`、`example/app#15` 或者标题里的词都能筛到；不按账上的条目编号匹配；`At the playhead` 只留播放头所在时刻处在实现中、等评审、返工或已批准等落地的单元，播放头移动时随之更新。筛选框同样作用于 `No work phase in this range`，组里只留匹配的单元；`At the playhead` 打开时这一组整个不显示，因为组里的单元在任何时刻都不处在阶段里。筛选框里有文字或者 `At the playhead` 打开时算设了筛选：`Units` 和 `No work phase in this range` 的标题旁写匹配的个数和总数，例如 `3 of 41`；没有筛选时只写总数。改了筛选，单元行和 `No work phase in this range` 的分页都回到第一页，这一组展开还是收起不变（REQ-replay-024）。
- 一行的标记超过 200 个时，把时间段等分成 160 格，有标记的格画一根柱子，没有标记的格不画，柱子的高度按这一格的条数与最多的一格相比，悬停提示写这一格的条数和起止时刻；`Decisions and questions` 一行只按决策的菱形计数，待定事项的段不计数，照常逐段画出（REQ-replay-025）。
- 丢弃的遥测不分会话，按天记在 `drops[]` 里。时间段里有丢弃的，时间线下方只写一句，写各天条数的总和与天数，例如 `Telemetry not kept: 1,240 records on 1 day`，悬停提示逐天写日期、条数和原因（REQ-replay-026）。
- 页面建模时每件事的显示时刻只解析一次，按 `display_at`、`occurred_at`、`at` 的次序取第一个能解析的值，之后的排序、定位、拖动、缩放和播放都用这个值（REQ-replay-031）。

回放页面的界面语言切换与主页面用同一套规则，包括中文用语按术语表、带数值的消息用具名占位符，见“语言切换与本地化”（REQ-replay-027、REQ-replay-028、REQ-replay-029、REQ-replay-030）。语言选择与主页面共用 `devflow.dashboard.locale`，在一个页面上选过，另一个页面也按它显示。切换语言时 `<html lang>` 随之改变，地址不变，也不发请求，页面用已经读到的数据按新语言重画自己生成的文字，界面状态在切换前后全部保持，包括：播放头的位置、是否在播放、播放速度和缩放；会话行是否展开到全部，`No work phase in this range` 是否展开，单元行和这一组里的单元各展开到的页数；单元的筛选框和 `At the playhead`；右侧面板打开的是 `Log` 还是 `Telemetry` 标签页；经过只看的会话、四个种类开关、往前取过的条数和展开了的各条，展开的更正记录也在其中；遥测明细点开的那一段、用 `Load more records` 已经取到的记录和 `Failures only`；`Telemetry` 标签页的汇总面板正在显示的是哪个会话、哪一天的汇总；焦点所在的控件；时间线和右侧面板各自的 `scrollLeft` 和 `scrollTop`（REQ-replay-027）。页面自己生成的文字用显式消息键，取自与主页面共用的语言资源，包括阶段名、事件名、等待的说法、各行的标签和说明、悬停提示、空状态、按钮和时间轴上的日期；账上的内容、遥测记录里的模型名和工具名以及服务返回的错误说明照原样插入，不查消息目录。回放页面不写相对时间；时长、数量和大数按界面语言格式化，完整时刻写法不变（REQ-replay-029）。主题选择与主页面共用 `devflow.dashboard.theme`，规则见“配色”。

回放 example/app 在 12 月 17 日 10:00 到 18:00 的经过，跨度不到一天，所以会话按 60 秒切段：

| 账和遥测里的情况 | 回放上看到的 |
|---|---|
| 单元 18 的开工没有写起因，两分钟之前单元 17 落地，使它的开工依赖满足 | 开工写明没有起因，不按依赖或前一件事去猜 |
| 合并列车使单元 17 落地，服务登记落地 | 落地的起因是引起它的那次上车，这是服务确知、登记在账上的 |
| engineer-1 在 11:00 登记单元 15 等本机负载，11:25 开工时服务结束了这条记录 | 等待记录画成 11:00 到 11:25 的一段，写明种类、等什么和原因；经过里有开始和结束两条，都归 engineer-1；engineer-1 一行这段时间没有遥测，写明在等；单元 15 从 11:25 起是实现中 |
| architect-a 在 12:00 提出待定事项，12:10 登记用户的答复；13:00 提出 #41 没有关的异常，接收者是 engineer-1；13:05 engineer-1 说明原因；13:20 异常消失 | 经过里依次是待定事项的提出和结果、异常的提出、说明原因和消失五条，说明原因的那条带着原因，记入账的那条决策不另列；只看 engineer-1 时有异常的三条，只看 architect-a 时有待定事项的两条 |
| 服务在 15:49 到 16:52 没有运行 | 这段时间画成贯穿时间线各行的阴影；各会话一行这段时间写明不知道，不写没有收到遥测 |
| 16:55 同一秒提出三条接收者都是 architect-a 的异常，17:40 其中一条消失 | `Anomalies raised` 一行在 16:55 有三个刻度；经过里 16:55 只有一条提出，写明 3 条并列出这三条；17:40 的消失只列那一条；只看 architect-a 时这两条都在 |
| 这一天有 1240 条遥测丢弃 | 时间线下方只有一句 `Telemetry not kept: 1,240 records on 1 day`，悬停提示里是这一天的条数和原因 |
| engineer-1 在 14:10 那一分钟有 6 次模型请求、3 次工具调用，另有一次上下文压缩 | 那一段画成忙；点开它，右边切到遥测明细，汇总写 6 次模型请求和 3 次工具调用，下面列出遥测明细接口返回的这 9 条，没有压缩那一条 |
| 时间段换成 100 天之前的一天 | 会话一行只有当天的合计，单元行和经过照常 |
| 单元 12 在 9:40 开工，10:00 时仍在实施 | 单元 12 的一行从 10:00 开头就是实现中，开头的计数里算它 |
| engineer-2 在 18:20 补登一件开工，插在 17:50 登记的送审之前，写明发生在 17:30 | 这件事出现在 17:30，标明补登 |
| engineer-1 在 15:00 登记送审，写明发生在 14:40，排在最后 | 这件事出现在 14:40，同样标明补登 |

一次读取的步骤：

一件事和一条等待记录的显示时刻，写了发生时间的用发生时间，没有写的用登记的时刻；待定事项、决策和异常没有发生时间，用登记的时刻。筛选、排序、续取和画在哪里，都用显示时刻。

1. 检查参数。没有 `project` 时不往下读，应答 200，正文只有 `projects[]`；`to` 不晚于 `from`，或者跨度超过 31 天，返回 `invalid-argument`，最后一种写明最长 31 天（REQ-replay-003）。
2. 按跨度定 `bucket_seconds`：一天以内 60 秒（REQ-replay-012），五天以内 300 秒，再长 3600 秒。每个会话因此最多约 1500 段。
3. 在一个只读事务里读：`EventsBetween` 按显示时刻取事件，到上限为止，取不完的给 `next`；`StatusAt` 取 `from` 时还没有结束的条目的状态，放进 `initial`，它的次序与 `EventsBetween` 相同，所以页面从 `initial` 往后推出的状态与事件的先后一致；`Waits` 和 `Pendings` 按时间段取起止区间与它重叠的等待记录和待定事项，等待记录的区间用显示时刻，没有结束的区间算到现在；`Decisions` 取时间段里的决策，`DecisionCorrections` 按决策编号取这些决策的全部更正，不按时间段截取；`reconcile.History` 和 `Gaps`；用到的条目用 `GetMany`。事件的起因由 `EventsBetween` 连同说明文字一并给出，不另外读取。
4. 会话取第 3 步返回的记录里出现的全部会话：`events[]` 的 `by`；`waits[]` 的 `started_by` 和 `ended_by`，服务结束的取 `started_by`；`pendings[]` 的 `raised_by` 和 `resolved_by`；`decisions[]` 的 `by`；`anomalies[]` 的提出时接收者 `recipients`；再加上有经过的条目和 `initial` 里的条目的 owner 和 assignee。去掉重复的，按名字排列，到上限为止，多的给 `sessions_next`。经过按会话筛选时每一条都归到其中一个会话，所以这些会话即使在时间段里没有登记过别的事也要列出，例如只结束过别人的、不属于任何条目的等待记录，只答复过待定事项，或者只收到过异常的会话。
5. 会话的遥测按 `raw_since` 分开（REQ-replay-017）：时间段里不早于 `raw_since` 的部分用 `telemetry.Buckets`，按段画，页面把第一段从时间段起点和 `raw_since` 中较晚的一个画起，点这一段时明细也从那里取；整天早于 `raw_since` 的日子用 `Daily` 取这一天的汇总，整天只显示汇总。`raw_since` 所在的那一天只取一侧：晚于它的部分按段画；早于它的部分标 `raw telemetry deleted`，不画数，也不在时间线上用那天的每日汇总，因为那天的汇总含有晚于 `raw_since` 的请求，再加上按段的数会重复计算。例如 `raw_since` 是 9 月 19 日 15:00：时间段是当天 16:00 到 18:00 的，全部按段画；是当天 9:00 到 18:00 的，9:00 到 15:00 标原始遥测已删除，15:00 到 18:00 按段画，`days[]` 为空；是 9 月 18 日 0:00 到 19 日 18:00 的，18 日显示当天的汇总，19 日照前一种。

事件和会话各自分页，上限都是“最多”：每页的 `events[]` 最多 2000 件、序列化之后最多 1 MiB，每页的 `sessions[]` 最多 20 个、序列化之后最多 1 MiB，先到哪个就停在哪里。服务端逐件加入事件，累加 `events[]` 序列化之后的字节数，再加一件就会超过 1 MiB 时停下，给出 `next`；会话同样按 `sessions[]` 自己的大小累加，给出 `sessions_next`。不分页的字段不计入这两个上限。事件页至少含一件事，会话页至少含一个会话，续取因此总能前进。一件事本身就超过 1 MiB 的是例外：这一页的 `events[]` 只有它。一个会话的段数由 `bucket_seconds` 限定，最多约 1500 段，每段几百字节，加上最多 31 天的汇总，不到 1 MiB，所以会话没有这样的例外。没有记录的段不列出，遥测只给按段的合计，明细另由遥测明细接口取。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)和 REQ-replay-040：在设计规模的数据上，一天的第一页 P95 不超过 500 毫秒，31 天的不超过 2 秒。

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

经过由页面把几类记录合在一起，只留显示时刻在 `[from, to)` 里的，按显示时刻排列，精确到纳秒；显示时刻相同的，按事件、等待记录、待定事项、决策、异常的次序，同一类再按编号，同一条记录的开始和结束、提出和结果时刻相同的，开始在前、结束在后（REQ-replay-010、REQ-replay-016）。“全部”里每一条都出现；按会话筛选时，每一条归下表的会话：

| 经过里的一条 | 显示时刻 | 归哪个会话 |
|---|---|---|
| 事件 | 发生时间，没有写的用登记的时刻 | 登记人；服务登记的不归任何会话，只在“全部”里 |
| 等待的开始 | `start_occurred_at`，没有的用 `started_at` | `started_by` |
| 等待的结束 | `end_occurred_at`，没有的用 `ended_at` | `ended_by`；服务结束的归登记人 |
| 待定事项的提出 | `raised_at` | `raised_by` |
| 待定事项的结果 | `resolved_at` | `resolved_by` |
| 决策 | `at` | `by` |
| 异常的提出、说明原因、消失 | `raised_at`、`dismissed_at`、`cleared_at` | 提出时的接收者，即 `recipients`，三条相同 |

等待的两条和会话一行上的等待段都写明种类、等谁或等什么，以及原因（REQ-replay-015）；冲突等待的对象是条目时写法同主页面：有 issue 写 issue（同项目 `#12`，别的项目 `repo#12`），没有的按页面共同规则回落，写“单元 12”，不写标题。说明异常的原因时账上会多一条决策，它就是那条异常的“说明原因”：按 `dismiss_decision` 对应，显示在说明原因的那一条上，带着原因，不另列为决策。几条异常一起说明原因、共用一条决策的，经过里合成一条“说明原因”，列出这几条异常，决策只出现这一次。异常的提出和消失也合成（REQ-replay-016）：提出时刻在同一秒、接收者去掉重复之后是同一组会话的几条异常，经过里只有一条提出，按编号列出其中每条异常，写明条数和各种类的条数；消失的按消失时刻同样合成。是不是同一组接收者只看有哪些会话，不看 `recipients` 里的次序。合成的一条取组里最早的时刻：经过按这个时刻排列它，点它的时刻，播放头停在这个时刻。合成的一条归这组接收者的会话，与单条时相同。

会话一行的每一段，有遥测记录的画成忙（REQ-replay-011）。深浅由每一段的活跃秒数 `active_seconds`、模型请求数 `requests` 和工具调用次数 `tool_calls` 三项综合得出：页面取完全部会话之后，对每一项分别取这个时间段里全部会话、全部段的非零值（零值不参与）的第 95 百分位，即把非零值按升序排列后取第 ceil(0.95 × n) 个，n 是非零值的个数，没有非零值时除数为 0；每一项的值除以这一项的除数后以 1 封顶（除数为 0 时按 0 计），再取三者的平均值。除数取第 95 百分位的原因见 [ADR-replay-busy-percentile](../../adr/adr-replay-busy-percentile.md)。深浅分五档，按平均值落档：不超过 0.2 的是第一档，平均值为零而有记录的段也在这一档；大于 0.2、不超过 0.4 的是第二档；依此类推，大于 0.8 的是第五档。非零的低值同样按区间落档。所以连续活动、活跃秒数都满的几段里，请求和工具调用多的颜色更深。等待记录另外按自己的起止区间画成一段，画在登记人的一行上，独立于按遥测切的段：与忙的段可以叠在一起，不被遥测盖住，所以会话在等的时候仍在活动也看得出来（REQ-replay-015）。没有遥测记录的段按下面的次序取第一个成立的说明，都按区间是否与这一段重叠判断，不看现在的状态（REQ-replay-013、REQ-replay-014）：与服务没有运行的时段重叠，写不知道；与这个会话登记的一条等待记录的起止区间重叠，写在等，等答复的记录因此画在提问的一方、也就是在等的那个会话的一行上；与它提出的一个待定事项从提出到有结果的区间重叠，写在等用户决定；其余写没有收到遥测。还没有结束的等待记录和待定事项，区间算到现在。

播放在浏览器里进行，按时间走：每秒前进的时长可以选 1、3、10 或 60 分钟，当前时刻之前的事出现在经过里；播放到时间段末尾就停下，停在末尾时再按播放，从头开始。上一件、下一件跳到按当前筛选会出现在经过里的、前后最近的一条的时刻，并停下播放；在时间线上点击或拖动跳到任意时刻（REQ-replay-005、REQ-replay-006）。经过可以按会话筛选（REQ-replay-010）。事件和会话取不完时，页面分别带 `after` 和 `sessions_after` 依次续取，全部取完才开始播放。

## 错误与失败语义

| 情况 | 网页上看到什么 |
|---|---|
| `project` 没有登记 | 数据接口返回 `unknown-project`，页面写明“Project is not registered”或“Project <名称> is not registered”（页面生成文字按当前语言显示），隐藏四个视图的内容和面板，不发 observe 请求，不覆盖已保存的 `devflow.dashboard.last-seen`、`devflow.dashboard.locale` 和 `devflow.dashboard.theme`；页头保留错误状态、项目选择、语言切换和主题切换（REQ-dashboard-032、REQ-dashboard-052、REQ-dashboard-056、REQ-dashboard-059） |
| 没有登记过项目 | 页头显示 `No projects registered`，四个视图显示各自空状态：Now 状态横幅为 `Nothing needs you` 加 `no unit is moving`，Needs you 不显示，流转条为零，In flight `No unit is in progress, in review or ready to land.`，Tasks `No open task.`，Up next `Nothing is queued.`，Sessions `None`，Merge train `No projects registered.`（不发 observe 请求），Agent anomalies 简表显示 `No active anomalies.`，Latest `Nothing recorded yet.`；Work Board 五列均显示 `None`，Plan `No open task.`；Audit Decisions `None`，Agent anomalies 完整面板的 Active now、Convergence、Top dismiss reasons 和 Rule improvement signals 各自显示空状态（`No active anomalies.`、Convergence 按 `anomaly_summary` 显示 `No anomaly history.` 或零值窗口、`None`、`No repeated dismissal signal.`）；Stats `No statistics yet.`；这些页面生成文案按当前语言显示，页面状态在任意滚动位置可见（REQ-dashboard-032、REQ-dashboard-047、REQ-dashboard-052、REQ-dashboard-059） |
| 服务停着或读取 10 秒超时 | 已经打开的页面保留上一次成功的内容、展开、分页、筛选和选中状态，写明 `Cannot reach the service` 或 `The service did not answer in 10 seconds`（按当前语言显示页面提示）和内容时间，页头吸顶使状态在任意滚动位置可见；继续按 5 秒周期重试，恢复后清除错误并更新；新打开的页面读取失败时读取状态为 `error`，写明同样的失败原因，不显示假 0 或占位图表（REQ-dashboard-004、REQ-dashboard-032、REQ-dashboard-041、REQ-dashboard-059） |
| 读取数据库失败 | 数据接口返回 `internal`，处理与服务停着相同 |
| 页面文件加载不完整（共享、语言资源或视图模块加载失败） | 写明 `The page did not load completely; it will reload automatically`（按当前可用语言资源显示），状态圆点为红色；第一次失败只显示提示，下一次读到数据时再试一次，仍失败时至少间隔 60 秒自动重新载入（`sessionStorage` 记录上次时刻，不可用时只提示）；数据也读不到时按服务不可达处理，不自动重新载入；地址、项目和视图保持不变（REQ-dashboard-032） |
| 渲染失败（任一视图或面板构建抛错） | 原子回滚：线上 DOM、筛选、展开、分页页码、Plan 选择、Stats 对比表选中项目、焦点、滚动、选中文本、打开表格和提示全部保持失败前状态，页头显示 `stale` 和上次成功内容时间；不提交部分新区块，不显示假 0（REQ-dashboard-044） |
| 缺省配置（observe 与 train 缺省启用） | `/api/v1/observe/*` 的四个 JSON 路由返回 200 数据，`/api/v1/observe/metrics` 返回 404（`observe.metrics` 缺省 false）；Now 的 Merge train 摘要按项目显示 target 行和最近落地，不请求 TrainView；Work 的 Board 布局上方 Merge train 面板按项目显示 fleet 和 recent landings，进入 Board 布局立即为 busy、已展开或已有详情的 target 请求 TrainView，每轮刷新时 busy target 直接显示队列，其他 target 展开时加载详情；不显示不可用或错误文案（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051） |
| 显式关闭 observe（`observe.enabled=false`） | 全部 `/api/v1/observe/*` 返回 404；Now 的 Merge train 摘要和 Work 的 Merge train 面板都把 404 当作预期的不可用状态：没有旧内容且 fleet 和 report 都不可用时，项目组或整个面板显示 `Trains data unavailable.`；只有 fleet 返回 404 时写 `Train status unavailable: Trains data unavailable.`，只有 report 返回 404 时写 `Recent landings unavailable: Trains data unavailable.`，另一侧数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明。不显示 `HTTP 404`、`urn:devflow`、`Unexpected observe response` 或“Request failed”，不写控制台错误，不伪造数据，不影响其他面板、页头状态和 dashboard 刷新（REQ-dashboard-052） |
| observe 请求失败、超时或 schema 不匹配 | fleet 和 report 各自失败并保留该数据流上一次成功的内容；fleet 错误写 `Train status unavailable: <错误>`，report 错误写 `Recent landings unavailable: <错误>`，详情错误写 `Train details unavailable: <错误>`；超时写 `Request timed out`，网络失败写 `Request failed`，JSON 无法解析或 schema 不匹配写 `Unexpected observe response`；非 200 显示 `urn:devflow:*` problem 的 `type` 和 `detail`，否则写 `Observe request failed (HTTP <状态码>)`；有旧内容时显示 `Stale data, last updated <本地时间>`，恢复后清除；Now 摘要的 stale 只看 fleet 和 report 是否失败，Work 面板的 target 详情失败只让面板显示 stale；单个 target 详情失败不影响其他 target；其他面板、页头 `#status` 和 dashboard 刷新不变（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051） |
| Merge train 的 observe 返回空数据 | fleet 的 `targets[]` 为空时摘要和面板都显示 `No trains configured.`；Work 面板的 report 没有落地时显示 `No recent landings.`，Now 摘要的 target 行最近落地写 `—`；TrainView 没有 segment 或 resource 时显示 `No queued segments.` 或 `No resource status.`；不显示错误或 stale（REQ-dashboard-048、REQ-dashboard-049、REQ-dashboard-050、REQ-dashboard-051） |
| 可选 notify 字段缺失 | `sessions[].last_queried_at`、`sessions[].wake` 和 `shelved_changes[]` 不存在时不显示对应元素、不显示空标签、不报错、不阻塞其他会话、异常和面板，刷新正常；字段存在时按各自文案显示（REQ-dashboard-053、REQ-dashboard-055） |
| Stats 记录全部为零或字段缺失 | 零值显示 0，图表只画零基线和摘要行，图上不写空状态文字；`outcomes`、`ci`、`tokens`、`reported_content` 等对象或字段缺失时写 `Unavailable`，不把缺失当成 0，项目对比表对应单元格也写 `Unavailable`；`tokens.attribution` 缺失或三个字段不全时构成明细行写 `Unavailable`，不把它当成 0；`ci` 存在但没有记录时写 `None` 和 `No merge train checks in this window`（REQ-dashboard-041） |
| 本地存储不可用 | `localStorage` getter/setter 抛错或键值畸形时不报错、不写控制台错误、不阻止刷新：`devflow.dashboard.last-seen` 回退到本次页面内存时间标记 Latest，读取失败不覆盖已保存时间；`devflow.dashboard.locale` 回退到当前选择或浏览器语言，缺省不写入；`devflow.dashboard.theme` 回退到跟随系统，缺省不写入（REQ-dashboard-045、REQ-dashboard-059、REQ-dashboard-065） |

一次 `GET /api/v1/dashboard` 要么返回四个视图的全部数据，要么整个失败，不返回缺少一部分的内容。首次读取成功之前，页头显示加载状态，不显示假的 0、空统计或占位图表；已经显示内容之后读取失败时保留原来的内容、展开/分页/筛选/选中状态、当前语言、标题时间、Merge train 旧内容和 stale 说明，恢复后按新数据重算；页面文件加载失败和渲染失败按上表处理。页面自己生成的错误和提示按当前语言显示，服务返回的错误说明和账上内容按原文显示。读取失败、未知项目、页面文件加载失败和渲染失败都不覆盖 `devflow.dashboard.last-seen`，也不改写 `devflow.dashboard.locale` 和 `devflow.dashboard.theme`（REQ-dashboard-032、REQ-dashboard-040、REQ-dashboard-041、REQ-dashboard-044、REQ-dashboard-045、REQ-dashboard-047、REQ-dashboard-059）。

回放的数据接口另有：时间段倒置或超过 31 天，返回 `invalid-argument`；项目没有登记，返回 `unknown-project`。这两种错误的应答都带 `projects[]`，页面靠它显示项目的选择；没有 `project` 不是错误，应答 200 和 `projects[]`，页面靠它选中唯一的项目或显示项目的选择；遥测明细接口的会话没有登记过，返回 `unknown-session`；`to` 不晚于 `from`，或者跨度超过一天，返回 `invalid-argument`。回放页面在这些情况下的显示见[回放页面](#回放页面)。重新读取同一个项目、同一个时间段失败时，例如按重新读取按钮，或者起止时刻没改就按 `Apply`，页面保留上一次的回放，读取状态写失败原因，标明 stale，并直接写出所显示内容的读取时刻，例如 `Stale data, content as of 12:30:05`；这个时刻放在 `time` 元素里，页面上写时分秒，读取那一刻不是今天时前面带上日期，完整时刻写在这个元素的悬停提示和 `datetime` 属性里，与主页面的做法相同（REQ-replay-029）；这个时刻是固定的，状态文字只在这次失败时改写一次。回放数据接口的其余读取失败，包括换了项目或时间段之后的，写明原因，不播放。第一次读取一段的遥测明细失败时，`Telemetry` 面板顶部仍写所选的会话名和这一段的起止时刻，下面写明读取失败和原因，并给出重试的按钮；时间线和经过不受影响（REQ-replay-018）。用 `Load more records` 续取遥测明细失败时，页面保留已经读到的记录，提示写在按钮旁边，可以重试。

## 并发与事务边界

四视图使用的 `/api/v1/dashboard` 数据在同一个只读事务里读取，内容是同一时刻的，CI duration 经 train 的读取者也在这个事务里读取：同一个单元不会既在 Now 的 In flight 又在 Work Board 的 Done 列，也不会同时出现在两个阶段。任务的全部单元、已完成条目的上级任务和被挡单元的依赖目标也在同一个事务里读，任务计数、进度条、已完成条目的任务标记、依赖步数和展开内容因此一致。各会话最近一次查询的时间、唤醒状态和认不出项目的搁置的变化在请求的只读事务里经 notify 的 `ReadStates(tx)` 和 `Shelved(tx)` 读取，不缓存，`wake` 是 notify 内存里的状态，是调用时刻的值，不随这个事务固定；字段缺失时页面不请求也不显示对应内容。未读条数、最早未读时间和最早未交出时间在同一个只读事务里由 `ReadStates(tx)` 从 notify 的表算出，与其余内容是同一时刻的。只读事务不取写锁，不挡住会话的登记。本机最近 30 个日历日统计、最近完成、未结束条目、挡住未结束单元的依赖和平时用时缓存在内存里。最近完成的缓存键包括查询范围、账的最大变化序号、本机日期和窗口边界；本机最近 30 个日历日统计的缓存键在它们之外，还包括窗口起点的本机日期、按 `EndedAt` 选取条目的周期起止时刻、各项目合并段检查耗时的指纹（项目编号和每条的合并段编号、开始、结束）和各项目自报内容的指纹，指纹由 `reconcile.ContentQualityFingerprint` 给出；统计窗口起点与统计周期起点相同，也是 `reconcile.ContentQuality` 和指纹的起点；查缓存前只算指纹，命中时跳过 `ContentQuality`，指纹变化或缓存过期时才重新计算自报内容的质量；未命中时先算指纹再计算统计，写缓存前用 reconcile 服务的 `ContentQualityRulesVersion` 重检内存里的规则快照，查询失败不写缓存；统计缓存的有效期取下一个本机午夜、这个周期的结束时刻和各项目合并段检查耗时最早离开窗口的时刻中的最早者，一条合并段检查耗时离开窗口的时刻是它 `Ended` 的本机日期加 30 天的本地 00:00，`Ended` 晚于查询时刻的合并段进入窗口的时刻是 `Ended` 本身；未结束条目和挡住它们的依赖使用同样的查询范围、最大变化序号、本机日期和窗口边界；平时用时的缓存键是项目、条目种类、离开的状态和账的最大变化序号。键一致、当前时刻仍在有效期内的，直接使用上次的结果，平时用时只看最大变化序号；其余数据每次请求都重新读取。Token usage 取自遥测，遥测写入时账的变化序号不变，所以它不进这份缓存，每次重新读取。几个页面同时打开互不影响。四视图共用一次 `GET /api/v1/dashboard` 响应和这份缓存；视图切换不重新加载 dashboard 数据，切换界面语言、展开或分页也只改浏览器显示和页面状态，不开启新请求或事务，浏览器只按视图/面板签名局部更新。用时的目标见[性能与容量目标](../architecture.md#性能与容量目标)。

Merge train 摘要和面板都不在这个事务里读取：浏览器在 Now 的 Merge train 摘要和 Work 的 Merge train 面板里按项目并发调用 observe 的只读接口，fleet 和 report 相互独立；TrainView 只在 Work 的 Board 布局显示时请求，进入 Board 布局时立即为 busy、已展开或已有详情的 target 请求，每轮刷新为这些 target 自动取，其他 target 详情按需加载或展开后随刷新重新请求；摘要和面板在前端按项目和数据流保留上一次成功的内容和错误、stale 状态，不写数据库，也不与 dashboard 的只读事务共享缓存或锁定（REQ-dashboard-048、REQ-dashboard-050、REQ-dashboard-051）。observe 请求进行中不开始新的一轮 observe 刷新，单个 target 的请求合并；dashboard 刷新失败不触发 observe 刷新。

回放的每次读取也在一个只读事务里，不缓存。续取的几页各在自己的事务里，时间段的结束晚于读取时刻的，后几页可能多出之后登记的事。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 数据接口 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/module.go` |
| 数据结构化字段（任务计数、全部单元、已完成条目的任务、依赖目标） | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/testdata/page/` |
| 决策分类和异常历史汇总 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/dashboard/anomaly_summary.go`、`internal/dashboard/data_test.go`、`internal/dashboard/contract_test.go` |
| 统计数据和 `outcomes` 结构化字段（后端计算和测试） | 已实现 | `internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/stats_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/testkit/l2/dashboard/reported_content_test.go` |
| 统计 | 已实现 | `internal/dashboard/stats.go` |
| Stats 的窗口选择（1、7、30 天，缺省 1 天；`stats[].windows` 的 1 天和 7 天窗口、页面的选择控件和 1 天显示；#1150） | 已实现 | `internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`、`internal/dashboard/web/redesign/views/stats.js`、`internal/dashboard/web/shared/locale-zh.js` |
| 统计里取自合并列车检查的 CI duration | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/stats.go`、`internal/train/check_duration_read.go` |
| 自报内容的质量 | 已实现 | `internal/reconcile/quality.go`、`internal/dashboard/data.go`、`internal/dashboard/stats.go`、`internal/dashboard/wire.go`、`internal/reconcile/content_fingerprint.go` |
| 统计里按 agent 归属、主会话和没有归属的 subagent 的 Token usage 及三类构成明细 | 已实现 | 后端 `internal/telemetry/types.go`、`internal/telemetry/reads.go`、`internal/dashboard/stats.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`；页面 `internal/dashboard/web/redesign/views/stats.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/locale-zh.js`；测试 `internal/telemetry/reads_test.go`（`TestReadsSessionTokensByDay`）、`internal/dashboard/stats_test.go`、`internal/dashboard/data_test.go`（`TestStatsWholeTokenUsage`、`TestDataStatsCacheHitRefreshesWindowTokens`）、`internal/dashboard/module_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/dashboard/testdata/page/walkthrough.json`、`internal/dashboard/redesign_stats_test.go`（`TestRedesignStats`）、`internal/dashboard/redesign_stats_integration_test.go`（`TestRedesignStatsIntegration`）、`internal/testkit/l2/dashboard/data_test.go`（`TestDataStats`） |
| 没有收到遥测的会话 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go` |
| 开着的等待记录 | 已实现 | `internal/dashboard/data.go`、`internal/dashboard/wire.go` |
| 决定的来源和更正 | 已实现 | `internal/dashboard/wire.go`、`internal/dashboard/data.go` |
| 回放的数据接口和遥测明细接口 | 已实现 | `internal/dashboard/module.go`、`internal/dashboard/replay.go`、`internal/dashboard/replay_wire.go`、`internal/dashboard/replay_telemetry.go` |
| 播放器布局的回放页面（页头、时间段和播放工具栏、共用时间轴的时间线、经过和遥测明细面板、数据量大时的限制和语言切换；#838） | 已实现 | `internal/dashboard/web/replay/index.html`、`internal/dashboard/web/replay/app.js`、`internal/dashboard/web/replay/model.js`、`internal/dashboard/web/replay/timeline.js`、`internal/dashboard/web/replay/log.js`、`internal/dashboard/web/replay/replay.css`、`internal/dashboard/web/replay/timeline.css`、`internal/dashboard/web/replay/log.css`，入口由 speed webui 提供；界面文字取自 `internal/dashboard/web/shared/i18n.js` 和 `internal/dashboard/web/shared/locale-zh.js`，异常种类名取自 `internal/dashboard/web/shared/anomaly-kinds.js`；`internal/dashboard/replay_app_test.go`、`internal/dashboard/replay_controls_test.go`、`internal/dashboard/replay_timeline_test.go`、`internal/dashboard/replay_model_test.go`、`internal/dashboard/replay_log_test.go`、`internal/dashboard/replay_player_test.go`、`internal/dashboard/replay_flow_test.go`、`internal/testkit/l2/dashboard/replay_page_test.go`，以及 `make perf` 运行的压测规模下的用时测量 `internal/dashboard/replay_perf_test.go` |
| 会话卡片的最近一次查询时间和唤醒状态 | 已实现 | 后端 `internal/notify/readstate.go`、`internal/notify/wake_state.go`、`internal/notify/subscription_wake_state.go`、`internal/dashboard/wire.go`、`internal/dashboard/data.go`；页面 `internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/views/now.js`；测试 `internal/notify/wake_state_test.go`（`TestWakeStatus`）、`internal/notify/readstate_test.go`（`TestReadStatesWakeSubscription`）、`internal/dashboard/data_test.go`（`TestDataReadStatesAndShelved`、`TestDataWakeSubscription`）、`internal/dashboard/wire_test.go`（`TestWireWakeSubscription`）、`internal/dashboard/redesign_now_test.go`（`TestRedesignNowSessions`、`TestRedesignNowOptionalFields`）、`internal/testkit/l2/dashboard/redesign_now_test.go`（`TestRedesignNowPage`）、`internal/testkit/l2/dashboard/redesign_now_unread_test.go`（`TestRedesignNowUnreadAndAttention`）、`internal/testkit/l2/dashboard/subscription_wake_test.go`（`TestDashboardSubscriptionWake*`） |
| 后端会话的未读条数、最早未读时间和最早未交出时间（`sessions[].unread`、`sessions[].oldest_unread_at`、`sessions[].oldest_unoffered_at`） | 已实现 | `internal/notify/readstate.go`、`internal/dashboard/wire.go`、`internal/dashboard/data.go`、`internal/notify/readstate_test.go`、`internal/dashboard/data_test.go`、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/testkit/notify_harness_test.go`、`internal/testkit/l2/dashboard/readstates_test.go` |
| 会话卡片的 `Unread:` 文字和未交出超过 10 分钟的关注条件 | 已实现 | `internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/views/now.js`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_now_unread_test.go`、`internal/dashboard/redesign_model_test.go`、`internal/dashboard/redesign_now_test.go`、`internal/dashboard/redesign_kernel_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/testkit/l2/dashboard/redesign_now_unread_test.go` |
| 唤醒状态 `subscription` | 已实现 | 后端 `internal/notify/types.go`、`internal/notify/wake_state.go`、`internal/notify/subscription_wake_state.go`、`internal/notify/readstate.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`；页面 `internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/views/now.js`；测试 `internal/notify/wake_state_test.go`、`internal/notify/subscription_wake_query_test.go`（`TestSubscriptionWakeReadStates`、`TestSubscriptionWakeQueryWake`）、`internal/notify/readstate_test.go`（`TestReadStatesWakeSubscription`）、`internal/dashboard/data_test.go`（`TestDataWakeSubscription`）、`internal/dashboard/wire_test.go`（`TestWireWakeSubscription`）、`internal/testkit/l2/dashboard/subscription_wake_test.go`（`TestDashboardSubscriptionWake*`） |
| Agent anomalies 里认不出项目的搁置的变化 | 已实现 | 后端 `internal/notify/shelve.go`、`internal/dashboard/data.go`、`internal/dashboard/wire.go`；页面 `internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/views/audit.js`；测试 `internal/notify/shelve_test.go`、`internal/dashboard/data_test.go`（`TestDataReadStatesAndShelved`、`TestDataShelvedChanges`）、`internal/dashboard/wire_test.go`、`internal/dashboard/contract_test.go`、`internal/testkit/l2/dashboard/data_test.go`、`internal/dashboard/redesign_audit_test.go`（`TestRedesignAuditAnomalies`）、`internal/dashboard/redesign_audit_stress_test.go`（`TestRedesignAuditStress`）、`internal/dashboard/redesign_now_test.go`（`TestRedesignNowOptionalFields`）、`internal/testkit/l2/dashboard/redesign_audit_test.go`（`TestPageRedesignAudit`） |
| 四视图页头（第五个 Replay 标签、项目下拉框、语言切换入口）、共享内核和失败回滚基线（#753） | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/redesign/boot.js`、`internal/dashboard/web/redesign/app.js`、`internal/dashboard/web/redesign/kernel.js`、`internal/dashboard/web/redesign/patch.js`、`internal/dashboard/web/shared/`、`internal/dashboard/redesign_shell_test.go`、`internal/dashboard/redesign_kernel_test.go`、`internal/dashboard/redesign_kernel_render_test.go`、`internal/dashboard/redesign_patch_test.go`、`internal/dashboard/redesign_reuse_test.go`、`internal/dashboard/redesign_ui_test.go`、`internal/dashboard/redesign_integration_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go` |
| 界面语言切换、显式消息键、完整中英文资源和按语言格式化（#753 基础，各视图补充） | 已实现 | `internal/dashboard/web/shared/i18n.js`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_i18n_test.go`；各视图的语言测试见各视图一行 |
| 数据量大时的各列表分页上限、排序、截短和共享分页器（#753 分页器，各视图补充） | 已实现 | `internal/dashboard/web/shared/ui.js` 的 `pager`、`internal/dashboard/redesign_limits_test.go`；各视图的分页测试见各视图一行 |
| Now 视图（状态横幅每一类关注项一项、Needs you 最久 3 个全文其余行、流转条、In flight/Tasks/Up next/Sessions 分页、Merge train 摘要每个 target 一行和最近落地、Agent anomalies 简表前 6 组、Latest；#754、#1193） | 已实现 | `internal/dashboard/web/redesign/views/now.js`、`internal/dashboard/web/redesign/views/units.js`、`internal/dashboard/web/redesign/views.js`、`internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/kernel.js`、`internal/dashboard/web/redesign/trains-loader.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_now_test.go`（`TestRedesignNowMergeTrainSummary`）、`internal/dashboard/redesign_now_layout_test.go`、`internal/dashboard/redesign_now_reveal_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/dashboard/redesign_i18n_test.go`、`internal/dashboard/redesign_kernel_test.go`、`internal/dashboard/redesign_model_test.go`、`internal/testkit/l2/dashboard/redesign_now_test.go` |
| Work 视图（Board 五列和 Other 全部展开、Board 布局上方的 Merge train 面板、每列 8/24 分页、38px 单元行、Plan 缺省一个任务和 10/10、步骤列 10/20、依赖步数和选择；#755、#1193） | 已实现 | `internal/dashboard/web/redesign/views/work.js`、`internal/dashboard/web/redesign/views/now.js`、`internal/dashboard/web/redesign/views.js`、`internal/dashboard/web/redesign/views/units.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_now_test.go`（`TestRedesignWorkMergeTrain`）、`internal/dashboard/redesign_work_test.go`、`internal/dashboard/redesign_work_layout_test.go`、`internal/dashboard/redesign_work_refresh_test.go`、`internal/dashboard/redesign_work_stress_test.go`、`internal/dashboard/redesign_work_stress_perf_test.go`、`internal/dashboard/redesign_integration_test.go`、`internal/dashboard/redesign_limits_test.go`、`internal/dashboard/redesign_shell_test.go`、`internal/testkit/l2/dashboard/redesign_work_test.go` |
| Audit 视图（Decisions 筛选/批次/15/30 分页/明细、Agent anomalies 分组排序和 12/24、组内 10/20、Top reasons 3/20、signals 4/20、保留字段、可选搁置变化；#756） | 已实现 | `internal/dashboard/web/redesign/views/audit.js`、`internal/dashboard/web/redesign/views.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_audit_test.go`、`internal/dashboard/redesign_audit_stress_test.go`（`TestRedesignAuditStress`）、`internal/dashboard/redesign_audit_stress_perf_test.go`（`TestRedesignAuditStressPerf`）、`internal/testkit/l2/dashboard/redesign_audit_test.go` |
| Stats 视图（多项目对比表和选中项目、六个关键数字、Cycle time、Flow and quality、Token usage、Reported content、Data table；#757） | 已实现 | `internal/dashboard/web/redesign/views.js`、`internal/dashboard/web/redesign/views/stats.js`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/shared/charts.js`、`internal/dashboard/web/shared/components.css`、`internal/dashboard/web/shared/locale-zh.js`、`internal/dashboard/redesign_stats_test.go`、`internal/dashboard/redesign_stats_integration_test.go`、`internal/dashboard/redesign_stats_stress_perf_test.go` |
| 根路径 `/` 提供四视图页面，异常种类 `long-dependency-chain` 和 `size-drift` 的名称、`Next step` 和 `Close when`（#758） | 已实现 | `internal/dashboard/web/index.html`、`internal/dashboard/web/redesign/model.js`、`internal/dashboard/web/redesign/views/audit.js`、`internal/dashboard/web/shared/locale-zh.js`、`internal/host/dashboard_test.go`（`TestDashboardPage`）、`internal/dashboard/redesign_i18n_test.go`（`TestRedesignI18n`）、`internal/testkit/l2/dashboard/redesign_now_test.go`（`TestRedesignNowPage`） |
| 页内主题切换（跟随系统、浅色、深色；#1239） | 已实现 | `internal/dashboard/web/shared/tokens.css`、`internal/dashboard/web/shared/theme-boot.js`、`internal/dashboard/web/shared/theme.js`、`internal/dashboard/web/index.html`、`internal/dashboard/web/replay/index.html`、`internal/dashboard/redesign_theme_test.go` |
| 页面宽度上限（页头、回放的两条工具栏和 `main` 的内容限在 1600px 以内并居中；#1240） | 已实现 | `internal/dashboard/web/shared/tokens.css`、`internal/dashboard/web/shared/components.css`、`internal/dashboard/web/redesign/style.css`、`internal/dashboard/web/replay/replay.css` |

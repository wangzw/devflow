# Dashboard

## 问题陈述

用户不会一直看着各个会话。[Dashboard](../../glossary.md) 让用户在一处看到有什么事在等人处理、工作进展到哪里、大概还要多久，并能事后审计会话自己作的决定。首页分为 Now、Work、Audit 和 Stats 四个视图：Now 是默认视图，汇总需要关注的事、流转和最近动态；Work 提供 Board 和 Plan 两个布局看进展和依赖；Audit 查看决策和 Agent 异常；Stats 给出关键数字和走势。

## 范围

- 首页提供四个视图：Now（默认，`view` 省略或 `view=now`）、Work（`view=work`，`layout` 省略或 `layout=board` 显示 Board，`layout=plan` 显示 Plan）、Audit（`view=audit`）和 Stats（`view=stats`）。页头在宽度够时只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行，包含项目切换、四个视图标签（Now、Work、Audit、Stats）、第五个 `Replay` 标签、读取状态、暂停/恢复自动刷新、手动刷新、位于右侧的语言切换（EN/中文）和主题切换。只登记一个项目且地址未指定 `project` 时项目切换显示该项目的单项目标签；登记多个项目或已选定项目时，登记项目不超过 4 个时保留链接形式（列出 `All projects` 和各项目），超过 4 个时改为下拉框以节省宽度（仍含全部项目和每个项目，选后保留当前视图），页头在任何宽度下都不横向溢出；`Replay` 标签是唯一的回放入口，指向 `/replay/` 并随选定项目带 `project` 参数，不再为每个项目重复生成回放链接。视图和布局写入地址 `view`/`layout` 参数，`project` 参数含义不变；未知 `view`/`layout` 回退默认值；视图切换和项目切换使用浏览器历史（`pushState`/`popstate`），刷新和书签保持视图；切换视图不重新请求 `/api/v1/dashboard`；有待定事项时浏览器标签标题带条数。四视图页面在根路径 `/` 提供，没有别的入口；共享颜色 token、基础样式、语言资源和组件放在中性位置，主页面和回放页面共用。
- Now 视图从上到下为状态横幅、仅存在待定事项时出现的 Needs you、五格流转条，以及左栏 In flight/Tasks/Up next、右栏 Merge train 摘要/Agent anomalies 简表/Latest/Sessions。无关注项时状态横幅写 `Nothing needs you` 和 In progress、In review、Ready to land 计数；有关注项时按固定优先级列出非零项，每一类关注项只占一项，不随项目或 target 数量增加，某一类只有一个 target 时写出它的名字，多于一个时写数量；被依赖挡住的单元不算关注项；点击一项跳到对应视图/面板并聚焦，不新增请求；目标在其他视图时写入 `view` 参数，合并列车的关注项跳到 Work 的 Board 布局并聚焦 `#trains`。流转条前四格是未结束单元在 Queued、In progress、In review、Ready to land 的计数，第五格是 `Landed today`，大数字写近 1 天（24 小时滚动）落地的单元数，副注写近 1 小时和近 8 小时的计数。Needs you 在有待定事项时位于顶部，最久等待的 3 个全文展开，其余每个一行可展开，每页 10 项。Tasks 常驻，行可展开查看全部 `all_units`；In flight、Tasks、Up next、Sessions 等列表按数据量大时的显示规则的首屏条数和每页条数分页。Sessions 在右栏最下，列出全部会话，需要关注的排在前面，不设健康会话折叠，离线的会话单列一组并默认收起，会话卡片里不属于任何条目的等待最多写 3 条、其余写数量；Merge train 摘要每个 target 一行，写 target 名、状态、`N open, M failed` 和最近一次落地距今多久（取 report 的 `landed[]`，report 窗口内没有写“—”），空闲 target 折成一行只写数量和名字（单项目且 target 不超过 3 个时不折），不显示队列、TrainView 详情和 Recent landings，aside 的 `Details` 打开 Work 的 Board 布局并聚焦 Merge train 面板，observe 缺省启用，显式 `observe.enabled: false` 时显示安全不可用状态，不伪造数据，不影响其他面板和既有接口；Agent anomalies 简表显示前 6 个异常分组，其余链接到 Audit；Latest 合并五类时刻取最近 12 条，并按上次离开页面的本地时间标记更新的条目。
- Work 视图的 Board 布局上方是整宽的 Merge train 面板，显示合并列车的 target 状态、队列、最近落地和按需详情；下方 Board 五列（Queued、In progress、In review、Ready to land、Done，未知状态按需出现 Other 列）全部展开，每列先显示 8 张卡片，其余按每页 24 张（每次再显示 24 张）分页展开并保持展开页码；Done 列默认只列近 1 天内结束的任务和单元，Board 布局的面板头可选 1、3 或 7 天（近 N×24 小时滚动，以接口的 `now` 为准），Plan 布局不显示该选择且只有 Plan 面板；需要留意的单元（退回、下车、超长）排在前面；单元行点击整行或行首箭头展开，没有独立详情按钮。Plan 按依赖步数排序，每个任务一组，列依次为 Moving now、Dependencies met、Step 1 到 Step n；缺省只展开一个任务，其余任务每个折成一行，任务按首屏 10 个、每页 10 个展开，每个步骤列首屏 10 个、每页 20 个展开；选中单元后，直接和间接依赖它的 blocker 和直接和间接依赖它的 dependent 分别用两种样式标出并排到各列最前面，其余变淡并在下方显示明细。依赖步数由 `blocked[].item` 计算，不解析说明文字。
- Audit 视图的 Decisions 默认只列近 1 天内的决策，可选 1、3 或 7 天（近 N×24 小时滚动，以接口的 `now` 为准），分类计数、更正计数、分组和异常说明批次都按所选天数；有 `All`/`User`/`Agent`/`Dismissals` 四个筛选，用户决策在前、Agent 其次、异常说明决策按时间和原因成批折叠；每个分组、异常说明批次和一批里的决策按首屏 15、每页 30 展开。Agent anomalies 先列当前异常并按项目、种类和接收者分组，没有接收者的组和超过一天的组排在前面，异常分组首屏 12、每页 24，组内异常首屏 10、每页 20；再列收敛汇总（默认近 1 天，可选 1、7 或 30 天）、跟随所选窗口的 `Top dismiss reasons`（首屏 3、每页 20）和 `Rule improvement signals`（首屏 4、每页 20），展开明细保留全部字段并合并相同异常；搁置变化可选显示。
- Stats 视图只有一个项目时直接显示它的统计；有多个项目时先显示项目对比表，每个项目一行，写结束的单元数、退回、CI 耗时和 Token 用量，其中结束的单元数、退回和 Token 用量在窗口为 7 天或 30 天时带按天走势线，选中哪一行，下面显示哪个项目的统计。一个项目的统计包括六个关键数字（Units finished、Work items completed、Tasks completed、Returns、CI duration、Token usage），窗口为 7 天或 30 天时各带按天走势线，Cycle time 按 Unit/Work item/Task 分组、每个转移一行，7 天和 30 天时可展开按日折线图和数据表，Flow and quality 五张按日柱图（有 CI 记录再加折线图），Token usage 包括按 agent 归属、主会话和没有归属的 subagent，7 天和 30 天有按日折线和四类排名条，面板显示三项金额和占比，Reported content 四个数值卡片；所有统计共用一个由页面选择的窗口，可选 1 天、7 天和 30 天，缺省 1 天，按本机日历日计，1 天只写数值、不画按天的图表和走势线；另有口径说明、每张图日期范围、默认收起的 `Data table` 和键盘读数。
- 项目范围与 issue 文案：单页显示全部登记项目或选定一个项目；单项目上下文（`project` 参数非空，或已登记项目数为 1）中同项目条目的页面生成 issue 文案写 `#N`，多项目视图写 `repo#N`（不带 owner）；单元和任务以 issue 编号写明项目，不另加项目徽章，待定事项、异常分组和决策没有能带出项目的编号，在多项目视图里带项目徽章，单项目上下文不显示项目徽章；跨项目目标保留仓库名 `repo#N`，完整 `owner/repo#N` 保留在链接 `aria-label` 或文本引用 `title` 中；不解析自由文本，`issueHref` 不变。缘由和说明等自由文本允许在任意位置断行。
- 界面语言切换：页头右侧有 EN 和中文两个按钮；缺省按浏览器语言（`navigator.language` 以 `zh` 开头用中文，否则用英文），手动选择保存到 `localStorage` 键 `devflow.dashboard.locale`，读写失败时本页使用当前选择且不报错；`<html lang>` 随语言设为 `en` 或 `zh-CN`；切换不改变 URL、查询参数和接口请求，不丢展开状态、分页位置和回放播放位置。只翻译页面自己生成的文字（标签、状态名、异常种类名、空状态、提示和悬停提示）；账上登记的内容（标题、缘由、问题、选项、说明文字、会话名、项目名）和服务返回的错误说明照原样显示。正式实现每条界面文字使用显式消息键和完整的中英文消息资源，不由 DOM 助手按字面量自动查目录；带数值的消息用具名占位符，英文单复数分条，中文可单条，中文术语按 [glossary](../../glossary.md)。时长、相对时间、数量、大数和日期随语言格式变化，完整时刻 `YYYY-MM-DD HH:MM:SS UTC±HH:MM` 不随语言变。主页面四视图和共享壳层必须使用目录；回放页面使用同一套语言资源和语言切换（见回放需求）。
- 主题切换：两个页面的页头在语言切换之后有跟随系统（缺省）、浅色、深色三档，选择保存到 `localStorage` 键 `devflow.dashboard.theme`，两个页面共用；带着保存的选择打开时从第一次绘制起就是该主题，不放宽内容安全策略。
- 数据量大时的显示规则：每个列表先显示固定首屏条数，其余按页展开，展开到第几页跨自动刷新和语言切换保持；排序让需要留意的排在前面；无分页控件的位置保持固定条数并说明数量。各位置的首屏和每页条数、非分页规则（只登记一个项目且未选项目时页头显示单项目标签、登记项目超过 4 个时页头换下拉框、Merge train 摘要和面板各自分页、空闲 target 折叠、Work 面板的跨项目最近落地合计 5 条、会话卡片的等待最多 3 条、Stats 多项目对比表、自由文本断行）按上述显示规则。
- 页面只读，不提供修改；所有操作只发 GET 或不发请求。只读交互限于切换项目、切换视图、展开或收起内容、分页展开、界面语言切换、主题切换、Plan 选择单元、筛选、选择 Work 的 Done 列、Audit 的 Decisions 和收敛汇总的天数、选择 Stats 的窗口、图表键盘和悬停读数、暂停或恢复自动刷新、手动刷新、本地记录最后访问时间、语言选择和主题选择、跳到主内容以及跳到 issue 和回放的链接。天数选择只存在页面内存里，重新加载回到默认 1 天，不写地址和本地存储。本地存储只使用约定的产品键 `devflow.dashboard.last-seen`、`devflow.dashboard.locale` 和 `devflow.dashboard.theme`（不带 prototype 前缀），读写失败时回退且不报错。数据来自 `GET /api/v1/dashboard`、observe 只读接口和 `GET /api/v1/replay`。`GET /api/v1/dashboard` 的 `sessions[]` 新增后端字段 `unread`、`oldest_unread_at`、`oldest_unoffered_at`，供会话卡片的[未读](../../glossary.md)条数和需要关注的条件使用，它们总是出现，页面按必有字段读取；`anomaly_summary.windows` 新增 `1d` 键，结构与 `7d` 相同；`stats[]` 每项新增 `windows` 对象，`stats[].tokens.attribution` 和 `stats[].windows.*.tokens.attribution` 对象总是出现（REQ-dashboard-023、REQ-dashboard-041）；除这些字段外，本任务组不新增后端字段、路由、MCP 工具、OpenAPI、schema、错误码或 observe/notify 行为。`/api/v1/dashboard` 中 `shelved_changes[]`、`sessions[].last_queried_at`、`sessions[].wake` 按可选字段处理：存在时显示，缺失时省略对应项且不报错、不阻塞其他内容。
- 刷新按视图/面板的规范化数据、当前语言和实际显示文字计算签名，签名不变时不为不变化的节点构建、克隆或分配节点；变化时先离线构建，全部成功后按稳定键局部更新并复用未变子树，保持焦点、滚动、展开状态、分页展开页码、筛选、Plan 选择、选中文本、打开的 details/表格和原生提示；任一区块渲染失败时线上内容、状态、焦点和滚动全部不动并显示 stale。
- 页头吸顶，读取状态和失败提示在任意滚动位置可见；页面保留 `Skip to content` 跳过链接、Replay 第五标签（唯一回放入口）、键盘可达和清晰焦点、可区分可访问名称、不每秒重写 `aria-live` 的读取状态、颜色不单独表达。
- 页面只加载随页面提供的共享/视图文件、语言资源和 `favicon.ico`，不引用外部资源、不执行外部或内联脚本；页面文件加载不完整时显示提示并按至少 60 秒节流自动重新加载；数据读取失败保留已显示内容并写 `Cannot reach the service`（10 秒没有应答时写 `The service did not answer in 10 seconds`）和时间；项目未登记或无项目时给出对应提示。
- 宽屏的页面宽度上限：窗口宽于页面宽度上限时，四个视图的内容和页头显示的内容限在同一个最大宽度之内并居中，两侧只露页面底色，页头自己的底色和底边仍横贯窗口；窗口不宽于上限时布局不变，原有的窄屏断点不变；上限宽到任何视图在这个宽度都不需要横向滚动条；回放页面用同一个上限，见[回放](prd-replay.md)。
- 不增加移动端专项要求：不新增移动端断点、触控尺寸、列布局或移动端验收项，保留现有桌面布局和 360/400/820/1100/1440 宽度自然响应式且无横向溢出。
- 演示专用件不进入产品：不使用 `server.py`、`web/sample.js`、`web/stress.js`、`?data=sample`、`?data=stress`、`/prototype-config.json`、原型状态栏的主题/数据源开关、`#proto-bar`、`devflow.prototype.*` 存储键或演示 `smoke.mjs` 的硬编码 Playwright 路径。

上面各范围条目的交叉引用为：首页四视图与页头对应 REQ-dashboard-056；Now 视图对应 REQ-dashboard-057 和 REQ-dashboard-060；Work 视图对应 REQ-dashboard-058 和 REQ-dashboard-060；Audit 视图对应 REQ-dashboard-015 和 REQ-dashboard-012；Stats 视图对应 REQ-dashboard-041；项目范围与 issue 文案对应 REQ-dashboard-002、REQ-dashboard-003 和 REQ-dashboard-060；界面语言切换对应 REQ-dashboard-059；主题切换对应 REQ-dashboard-065；数据量大时的显示规则对应 REQ-dashboard-060；按视图和面板增量刷新对应 REQ-dashboard-044；`sessions[]` 新增的后端字段，即会话的[未读](../../glossary.md)和[未交出](../../glossary.md)字段，以及 `anomaly_summary.windows` 的 `1d` 键，对应 REQ-dashboard-039、REQ-dashboard-042、REQ-dashboard-061 和 REQ-dashboard-062；宽屏的页面宽度上限对应 REQ-dashboard-066。

### 范围之外

- 答复和操作，用户在任意一个会话里告诉 Agent。
- Dashboard 上的回放页面，见[回放](prd-replay.md)。
- 主动提醒用户，例如邮件和系统通知。
- 移动端专有适配：不新增移动端断点、触控尺寸、列布局或移动端验收项，只保留现有桌面布局和 360px 自然响应式行为。
- 后端/API 改动：除 `sessions[]` 新增的 `unread`、`oldest_unread_at`、`oldest_unoffered_at`、`anomaly_summary.windows` 新增的 `1d` 键和 `stats[].tokens.attribution`（含 `stats[].windows.*.tokens.attribution`）外，不增加字段、路由、MCP 工具、OpenAPI、schema、错误码或 observe/notify 行为；可选 notify 字段由数据接口提供，页面按可选字段处理。
- 演示专用文件和开关（见上）。

## 参与者

- 用户：只看，没有修改的权限。

## 功能需求

### REQ-dashboard-001

Dashboard 不得提供任何修改。

只读交互可以包括切换项目、切换视图、展开或收起内容、分页展开、界面语言切换、主题切换、Plan 选择单元、筛选、图表键盘和悬停读数、暂停或恢复自动刷新、手动刷新、本地记录最后访问时间、语言选择和主题选择、跳到主内容以及跳到 issue 和回放的链接；它们只发 GET 或不发请求，不写账、异常或外部系统（REQ-dashboard-045、REQ-dashboard-046、REQ-dashboard-059、REQ-dashboard-065）。

- **验收**：页面上没有能改变账、异常或外部系统的操作，只有切换项目、切换视图、展开或收起内容、分页展开、界面语言切换、主题切换、Plan 选择、筛选、图表键盘和悬停读数、暂停或恢复自动刷新、手动刷新、本地记录最后访问时间、语言选择和主题选择、跳到主内容和跳到 issue 与回放的链接；这些操作只产生 GET 或没有请求，账不变；向它提交修改的请求被拒绝。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-002

Dashboard 必须在一页里显示本机的全部项目；多项目视图里每条都写明属于哪个项目：单元和任务由页面生成的 issue 文案 `repo#N`（不带 owner）写明，不另加项目徽章，完整 `owner/repo#N` 保留在链接 `aria-label` 或文本引用 `title` 中；待定事项、异常分组和决策没有能带出项目的编号，显示项目徽章（REQ-dashboard-003）。只登记一个项目且地址未指定 `project` 时页头项目切换显示该项目的单项目标签（文字为项目名）；登记多个项目或已选定项目时，登记项目不超过 4 个时页头项目切换用链接（列出 `All projects` 和各项目链接），超过 4 个时改为下拉框以节省宽度（仍含全部项目和每个项目，选后保留当前视图），页头放不下时折行，不横向溢出；缘由和说明等自由文本允许任意断行（REQ-dashboard-060）。

- **验收**：登记两个项目时，两个项目的待定事项和进行中的单元都在同一页列出，并写明属于哪个项目：待定事项带项目徽章，单元和任务的页面生成 issue 文案为 `repo#N`（不带 owner）且没有项目徽章，链接 `aria-label` 或 `title` 保留完整 `owner/repo#N`；悬停提示保留完整 issue；只登记一个项目时按单项目上下文写 `#N`，不显示项目徽章；只登记一个项目且地址未指定 `project` 时页头项目切换显示该项目名的单项目标签，不显示 `All projects` 和各项目链接；其余情况下登记项目不超过 4 个时页头项目切换显示 `All projects` 和各项目链接，登记 5 个及以上时显示含全部项目和每个项目的下拉框，选择项目后保留当前视图；页头放不下时折行，页面不横向溢出；超长会话名、target 名和项目名有完整悬停提示，自由文本任意断行。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-003

用户必须能只看其中一个项目；选定项目时各视图只显示该项目的内容，项目导航仍列出全部已登记项目（登记项目不超过 4 个时用链接，超过 4 个时用下拉框，选后保留当前视图；REQ-dashboard-056）；地址未指定 `project` 且只登记一个项目时，页头按 REQ-dashboard-002 显示单项目标签而不列 `All projects`。定义单项目上下文为 `project` 参数非空，或已登记项目数为 1：同项目条目的页面生成 issue 文案写 `#N`，链接 `aria-label` 或文本引用 `title` 保留完整 `owner/repo#N`；多项目视图写 `repo#N`（不带 owner）；跨项目目标是其他项目的依赖或等待对象时保留仓库名 `repo#N`，完整 `owner/repo#N` 保留在链接 `aria-label` 或文本引用 `title` 中；不解析自由文本，`issueHref` 的链接地址不变。条目没有 issue 时写种类和编号，按当前语言显示，例如 `unit 12` 或“单元 12”，不写裸 `#N`；`#N` 只表示 issue。项目徽章只给没有编号可以带出项目的条目（待定事项、异常分组、决策），并且只在多项目视图里显示；单元和任务带 issue 编号，不显示项目徽章；单项目上下文不显示项目徽章。这条规则适用于四个视图。自由文本允许任意断行（REQ-dashboard-060）。

- **验收**：选定 example/app 之后各视图只有 example/app 的内容，项目导航里仍能看到全部已登记项目；各视图都没有项目徽章，属于 example/app 的条目页面生成 issue 文案为 `#N` 且链接 `aria-label` 和 `title` 保留完整 issue，外部链接的 `href`、`target` 和 `rel` 不变；只登记 example/app 一个项目、地址未带 `project` 时同样按单项目上下文写 `#N`，不显示项目徽章；登记多个项目且未选项目时单元和任务写 `repo#N`（不带 owner）且没有项目徽章，待定事项、异常分组和决策带项目徽章，完整 issue 在 `aria-label`/`title` 中；依赖或等待的对象属于其他项目时保留 `repo#N`，完整 issue 在 `aria-label`/`title` 中；登记超过 4 个项目时项目导航为下拉框，选择项目后保留当前视图；只登记 example/app 一个项目且地址未指定 `project` 时项目导航显示 `example/app` 单项目标签且不显示 `All projects`；自由文本不解析，`issueHref` 不变；没有 issue 的单元、任务和工作项英文界面写 `unit 12`、`task 5`、`work item 3`，中文界面写“单元 12”“任务 5”“工作项 3”，都不写裸 `#N`；自由文本任意断行。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-004

Dashboard 默认每 5 秒自动刷新一次；页面隐藏时自动刷新不发请求，重新可见时若用户没有手动暂停则立即刷新一次，之后照 5 秒周期继续，用户手动暂停的保持暂停；暂停只跳过自动刷新，正在进行的请求按原语义完成，恢复后不立即发请求、等下一个周期；手动刷新在没有进行中的请求时立即发一次 GET，暂停时也允许，不改变暂停状态和周期；5 秒周期、10 秒超时和进行中请求的合并语义不变（REQ-dashboard-045）。适用于四视图页面；切换视图和切换界面语言不重新请求 `/api/v1/dashboard`，也不改变刷新周期。

- **验收**：打开任意视图不操作，会话登记送审，5 秒之内页面显示“Submitted”；点击“Pause refresh”后推进时间不再发请求，已在进行的请求继续完成，释放后等下一个 5 秒周期才请求；点击“Refresh now”只发一次 GET，已有请求进行中时不叠加，一次读取超过 10 秒仍按失败处理；在 Now、Work、Audit、Stats 间切换只改变显示，不重新请求 `/api/v1/dashboard`；切换 EN/中文也不重新请求、不重置刷新周期；页面隐藏后推进时间超过一个周期不发新的 `/api/v1/dashboard` 请求，重新可见时立即多发一次；用户暂停后页面重新可见不发请求。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-005

Dashboard 首页信息架构为四个视图：Now（默认，`view` 省略或 `view=now`）、Work（`view=work`）、Audit（`view=audit`）和 Stats（`view=stats`）。页头四个视图标签按此顺序排列，其后是第五个 `Replay` 标签（REQ-dashboard-033、REQ-dashboard-056）；Work 的 Board/Plan 布局写在 `layout` 参数，省略或 `layout=board` 为 Board，`layout=plan` 为 Plan。未知 `view`/`layout` 回退默认值；视图切换和项目切换使用浏览器历史（`pushState`/`popstate`），刷新和书签保持视图。刷新按视图/面板局部更新，不改变视图次序和当前视图（REQ-dashboard-044）。状态横幅和流转条属于 Now 视图，不在其他视图重复（REQ-dashboard-047、REQ-dashboard-057）。

- **验收**：打开 `/`（`view` 省略）显示 Now 视图并选中 Now 标签；`view=work` 显示 Work，`layout=plan` 显示 Plan 并写回地址，未知 `view`/`layout` 回退 Now/Board；页头依次为 Now、Work、Audit、Stats 四个视图标签和第五个 Replay 标签，点击视图标签切换视图并写入 `view`，浏览器后退回到上一个视图，刷新后仍在当前视图；切换视图不重新请求 `/api/v1/dashboard`；状态横幅和流转条只在 Now 显示；四个视图和页头的 DOM 结构符合设计要求。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_now_test.go` `TestRedesignNowPage`（真实服务上打开 `/` 显示 Now）、`internal/testkit/l2/dashboard/redesign_work_test.go` `TestRedesignWorkRealBrowser`（`/?view=work` 显示 Board，切换到 Plan）、`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（`/?view=audit` 显示 Audit 并选中 Audit 标签）

### REQ-dashboard-006

Dashboard 的 Now 视图必须有 Needs you 面板：仅在存在没有结果的待定事项时出现在 Now 顶部；按等待时间最久的 3 个全文展开，逐条写明待定事项编号、问题、背景、选项、建议、提出人、哪些条目在等和已等多久，不列出异常，其中背景、选项和建议按 REQ-ledger-105 的 Markdown 显示；其余每个一行可展开查看全文，折叠的问题一行由样式截成两行，全文在悬停提示里，按每页 10 项展开；不显示条数折叠标题；没有待定事项时不显示本面板。被待定事项挡住的条目仍按 REQ-dashboard-011 在所在视图显示（REQ-dashboard-057、REQ-dashboard-060）。

- **验收**：登记一个属于单元 19 的待定事项，Now 顶部出现 Needs you 并全文显示待定事项编号、问题、背景、选项、建议、单元 19 和已经等了多久，不显示异常，没有条数折叠标题；背景写成两项列表的待定事项，Needs you 里的背景显示成有两个列表项的列表，选项和建议的 Markdown 同样显示；折叠的一行问题超过两行时由样式截断，不按字数截断；有三个以上待定事项时，等待最久的 3 个全文展开，其余每个一行，点开一项显示全文，超过 10 个时按每页 10 个展开；登记结果之后，这条待定事项从 Needs you 消失，若没有其他待定事项则整个面板不显示；没有待定事项时即使存在异常也不显示 Needs you；被待定事项挡住的条目仍在 Tasks、Work Board 和 Plan 中显示挡住它的原因。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-008

Now 视图的 Tasks 面板常驻、不折叠；按任务列出没有结束的任务，先显示 6 个任务，其余按每页 10 个展开并在刷新后保持展开页码（REQ-dashboard-060）；每行写明 issue 链接、标题、owner、进度条、进度条旁与 `aria-label` 分解一致的可见文字明细（例如 `2 done · 1 ready to land · 1 in progress · 2 queued`，没有单元时为 `No units`）、已落地与单元总数的文字，以及任务和其单元上开着的等待记录（REQ-dashboard-020）。摘要不单独计数被挡住的单元，任务行写任务最长依赖链 `N dependency steps to go`（没有未满足的依赖时不写）；任务行摘要还显示按 Done、Ready to land、In review、In progress、Queued、Other 的次序只列非零列的 `Unit status: ...` 状态明细（任务行用 `all_units`，根级行用 `active.units`，没有单元时省略）。每行可展开查看任务的全部单元及各自的状态、会话、用时或被什么挡住，包括已落地、已完成和撤回的单元；不提供与 Units 视图之间的行内跳转链接。没有任务也没有任务之外的未结束单元时显示 `No open task.`。进度不只靠颜色表达（REQ-dashboard-046）。

- **验收**：任务有六个单元、其中两个已落地，Tasks 常驻 Now 并显示一行：两个已落地和总数 6，进度条分成与六个单元对应的六段并按单元在 Work Board 所在列着色，旁边显示与 `aria-label` 一致的可见文字明细；任务有被挡单元时这一行摘要不显示被挡单元数，写最长依赖链 `N dependency steps to go`，“Units without a task”行带可见文字明细且没有被挡单元数；展开任务行列出全部六个单元，包括已落地、已完成和撤回的；任务行的摘要显示按列次序排列的非零状态明细（例如 `Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued`），没有单元的根级行不显示状态明细；没有任务时显示 `No open task.`；没有“View units”行内链接；有 16 个任务时先显示 6 个，控件写明剩余数量，每次再显示 10 个，刷新后展开页码保持。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-009

不属于任务的未结束单元，必须在 Now 的 Tasks 面板最后一行“Units without a task”列出，并在 Work 的 Board 对应列和 Plan 任务组显示。这一行摘要显示 `active.units` 的状态明细和进度（口径同 REQ-dashboard-008），可展开查看全部根级单元（含已结束）；不提供“View units”内部链接；没有这样的单元时这一行不显示。

- **验收**：有一个任务和一个没有上级的单元，Now 的 Tasks 最后一行是“Units without a task”，摘要显示按状态次序的非零明细，展开后列出根级单元（含已结束）；同一单元在 Work 的 Board 对应列和 Plan 任务组可见；没有这样的单元时不显示；没有“View units”链接。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-010

各视图写的平时要多久，必须是同一阶段的平时用时（来自 `ledger.Usual`）；记录不满 5 次时写“no usual duration”。未结束、没有被 blocked、不在排队且 `usual_seconds` 为正的单元，从 `status_at` 到 `now` 的已用时间达到平时用时的 5 倍时，在 Now 的 In flight 行、Work Board 的单元行/卡片摘要和 Plan 明细的状态标签之后显示带时钟图标的“5× usual”，悬停提示和无障碍名称是“Unusually long (5× usual)”，不改变原有时长字段和“no usual duration”规则，也不标已结束、被 blocked、在排队或没有平时用时的单元（REQ-dashboard-047、REQ-dashboard-057）。停留时间旁的量表满格是平时用时的 5 倍，刻度画在 1 倍处，没有平时用时的单元不画。

- **验收**：进行中的单元在 Now 的 In flight 行显示已停留时长和开工到送审用时的中位数，量表满格 5 倍、1 倍处有刻度；这一段只有 4 次记录时显示“no usual duration”且不画量表；已用时间等于平时用时 5 倍的未结束、未 blocked、不在排队的单元在 Now In flight、Work Board 行/卡片和 Plan 明细都显示带时钟图标的“5× usual”，悬停提示和无障碍名称是“Unusually long (5× usual)”；略低于 5 倍、没有平时用时、已结束、被 blocked 或在排队的单元不显示；在排队的单元（定义见 REQ-dashboard-047）即使已用时间达到 5 倍也不显示，同样状态但没有这种等待记录的单元照旧显示；已结束单元和没有平时用时的单元不画量表。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-011

下一步被依赖或待定事项挡住的单元，必须用在等什么代替用时；待定事项写明在等哪个决定。依赖在 Work Board 的单元行/卡片和 Plan 明细里从 `blocked[].item` 给出目标 issue 的链接和标题，只在 `item` 为空时用 `blocked[].text` 的完整说明文字代替目标，不能靠解析说明文字里的编号；Tasks 展开的单元行与 In flight 的单元行写法相同，写 `after` 和依赖目标的芯片，该单元展开后的明细里，在依赖目标的引用、标题和状态之后写依赖要等到的事，按界面语言书写，不重复目标编号。Work 视图里被挡的单元在卡片/行摘要里写“after”和它在等的目标，Work Board 的 Queued 列头写 `N waiting on dependencies`，任务写 `N dependency step(s) to go`；Now 的任务行不单独计数被挡单元，只写任务最长依赖链；不设单独的顶部阻塞汇总区域（REQ-dashboard-025、REQ-dashboard-043）。

- **验收**：已派发、等单元 17 落地的单元摘要写 `after` 和单元 17 的芯片，展开后显示 blocked 标记和目标 issue 的链接及标题；Work 视图里这个单元的卡片摘要写“after”和单元 17 的 issue，不写 `N blocked` 计数；`blocked[].item` 为空时显示说明文字，不生成链接、不从文字解析 issue 编号；Tasks 展开的单元行写 `after` 和单元 17 的芯片，该单元展开后的明细在单元 17 的引用、标题和状态之后写“waiting for it to land”，中文界面写“等它落地”，不出现“Unit 17”；等用户决定的显示“Waiting for a decision: ”和问题；Tasks、Work Board 和 Plan 都按 blocked 显示，没有单独的顶部阻塞汇总区域；单项目上下文同项目 issue 写 `#N`，多项目视图写 `repo#N` 并保留完整 issue 在 `aria-label`/`title` 中。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-003。

### REQ-dashboard-012

Agent anomalies 的完整面板位于 Audit 视图（Now 视图保留非展开简表，始终显示，列出前 6 个当前异常分组摘要，其余链接到 Audit 的 Agent anomalies，并可跳到 Audit 的 Agent anomalies；没有当前异常时写“No active anomalies.”，有 7 天汇总时附上 `Last 7 days: <raised> raised · <cleared> cleared · <dismissed> dismissed · <recurring> recurring`，不展开完整收敛和卡片明细，见 REQ-dashboard-057），默认不折叠，不显示条数折叠标题，正文不设说明段。当前异常按项目、种类和接收者分组（接收者顺序不同归入同组，未分配异常单独成组）；没有接收者的组和超过一天的组排在前面，异常分组首屏 12 个、每页 24 个，组内异常首屏 10 个、每页 20 个（REQ-dashboard-060）；组摘要写明项目、种类、活跃数、负责接收者和最早出现的年龄分级，组默认收起、可点击或键盘展开，刷新和出错回滚后保持状态。当前异常之后显示收敛汇总（默认近 1 天，可在 1、7、30 天三个窗口之间切换，窗口以接口的 `now` 为准，选择只存在页面内存里，跨刷新、切换视图、切换语言和出错回滚保持，重新加载回到 1 天，包含 `Raised`、`Cleared`、`Dismissed`、`Recurring` 和按种类表），然后显示跟随所选窗口的 `Top dismiss reasons`（首屏 3 条、每页 20 条），最后显示仍固定按 30 天计的 `Rule improvement signals`（首屏 4 条、每页 20 条；没有重复说明原因时写“No repeated dismissal signal.”）。组内同一项目、种类、接收者、条目和说明文字相同的活动异常合并为一张卡片并保留全部异常 ID，不同文字或条目不合并；卡片写明说明全文、条目链接、发现时间、首次出现或重现次数、相关说明的次数，合并了两条以上异常时写明合并的条数；展开明细保留 `Handled by`、`Last recorded`、`Age grade`（`fresh`、`aging`、`stalled`、`unknown`）、`Next step`、`Close when`、`Related dismiss reason`（相关说明的原因原文）和 `Improvement tracker`；没有接收者时组摘要带 `unassigned` 标签，卡片另起一行提示“Assign an owner or assignee session to handle it.”，明细的 `Handled by` 和 `Last recorded` 写“None”，下一步写同一句提示。没有接收者的异常、有接收者但发现已满 24 小时的异常和搁置变化进入关注项（REQ-dashboard-047）；服务读不到 GitHub 时这条异常也列入并保持可见；`shelved_changes[]` 存在时每条无项目的搁置变化占一行，点开后列出全部字段，含首次失败时间（REQ-dashboard-055），字段缺失时省略该部分且不报错。主页面只显示当前异常和由 `anomaly_summary` 汇总出的收敛信息，已说明或已清除的异常明细在回放页面。当前异常、收敛汇总、`Top dismiss reasons` 和 `Rule improvement signals` 四个小节始终列出，没有内容时各自显示空状态：当前异常写“No active anomalies.”，收敛汇总写“No anomaly history.”（没有汇总时）或“No anomalies in this window.”（窗口内没有异常时），`Top dismiss reasons` 写“None”，`Rule improvement signals` 写“No repeated dismissal signal.”。

- **验收**：完整面板在 Audit 视图，正文没有说明段，不显示条数折叠标题；当前异常按项目、种类和接收者分组，接收者顺序不同归入同组，未分配异常单独成组，没有接收者的组和超过一天的组排在前面，组可点击或键盘展开，刷新和出错回滚后状态保持；异常分组首屏 12 个、每次再显示 24 个，组内异常首屏 10 个、每次再显示 20 个，刷新后展开页码保持；当前异常之后是收敛汇总，有合法 `anomaly_summary` 时默认显示 1 天窗口、可切换到 7 天和 30 天，所选窗口的按钮标为已按下，切换不发请求，刷新、切换视图、切换语言和出错回滚后所选窗口保持，包含 `Raised`、`Cleared`、`Dismissed`、`Recurring` 和按种类表，随后是跟随所选窗口的 `Top dismiss reasons`（首屏 3 条、每页 20 条）和 `Rule improvement signals`（首屏 4 条、每页 20 条），没有重复说明原因时写“No repeated dismissal signal.”（该小节不随所选窗口变化）；缺少或畸形 `anomaly_summary` 时降级显示可用内容且不报错；相同项目、种类、接收者、条目和说明文字的活动异常合并为一张卡片并保留全部异常 ID，不同文字或条目不合并；卡片写明说明全文、条目链接、发现时间、重现次数、相关说明的次数和合并的条数，展开明细保留 `Handled by`、`Last recorded`、`Age grade`、`Next step`、`Close when`、`Related dismiss reason`、`Improvement tracker`，接收者和未分配文案正确；服务读不到 GitHub 的异常仍可见；全部项目视图和项目过滤都只显示当前异常；`shelved_changes[]` 存在时每条搁置变化占一行、点开后显示全部字段，缺失时省略该部分且不影响其他内容；没有异常也没有历史时四个小节都在，各自显示空状态。
- **状态**：已实现（Audit 视图；`shelved_changes[]` 按可选字段显示）
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（真实服务分组、保留字段、收敛、筛选、批次、语言、只读请求、缺失 `shelved_changes`、失败 stale 与恢复）、`internal/dashboard/redesign_audit_test.go` `TestRedesignAuditAnomalies`、`TestRedesignAuditConvergence`、`TestRedesignAuditState`（含搁置变化存在和缺失输入）

### REQ-dashboard-013

Dashboard 的 Stats 视图必须按项目给出所选窗口内各阶段用时、退回次数、CI 耗时、完成数量、token 用量和自报内容；关键数字和分组图表按 REQ-dashboard-041 显示，每张图下有默认收起的 `Data table`。阶段用时必须按完整的 `from..to` 转移分别给出，同一个出发点去往不同状态的转移不得合并；阶段用时和退回次数按所选窗口、条目结束时刻在这个窗口内的已结束条目统计：单元只计 `Landed` 和 `Completed`，不计 `Withdrawn` 和未结束的；工作项和任务只计 `Completed`，不计 `Withdrawn` 和未结束的，其中只有单元与 `/api/v1/stats` 对齐比较。CI、token 和自报内容也使用这个窗口；窗口按本机时区的日历日计，可选 1 天、7 天和 30 天，缺省 1 天，1 天是今天，7 天和 30 天含今天（范围见 REQ-dashboard-041）；`stats[]` 原有字段是 30 天窗口，字段不变。CI 耗时取合并列车的检查：一个合并段第一次检查的全部工作流运行都结束时，从最早的开始到最晚的结束算一次，按最晚结束时刻的本机日历日归入窗口；第一次检查有运行没结束、缺开始或结束时刻、或结论为 `cancelled` 的合并段不计，合并段的状态和其余结论不限；重试和人在 GitHub 上整体重跑得到的第二次及之后的尝试不改变耗时，目标分支上推送触发的 CI 不计入。`ci` 的中位数、个数和按天走势的结构不变，合并列车关闭时没有 CI 记录。

- **验收**：窗口缺省为 1 天，选 7 天或 30 天后，Stats 的关键数字、分组图表和每张图默认收起的 `Data table` 都显示对应窗口的内容；窗口内结束的条目计入，窗口前结束的、未结束的和已撤回的条目不计入，1 天只计今天的，7 天计今天和之前 6 天的；同一单元内同一转移出现多次时，用时先相加再参与中位数，次数按出现次数累加，且 `approved..boarded` 与 `approved..started` 分别成条、各有走势；退回次数只计周期内结束的单元上的 `returned` 事件，包括补登的事件；阶段用时和退回的趋势都按条目结束时刻的本机日期分天；早于窗口起点（本机 00:00）的 CI、token 和自报内容记录都不计入；窗口内结束第一次检查的合并段计入 CI，中位数是最早开始到最晚结束的秒数，第二次尝试不改变它的耗时，第一次检查含 `cancelled` 运行的合并段不计，目标分支上推送触发的 CI 不计入，合并列车关闭时 `ci` 没有记录；`Reported content` 只有四个数值卡片，没有走势图、SVG 或 canvas。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-014

Work 视图 Board 的 Done 列默认列出近 1 天内结束的任务和单元，可选 1、3 或 7 天（窗口起点是接口的 `now` 减 N×24 小时，结束时间恰好等于起点的计入，不设上界，结束时间解析不出的条目不显示），默认展开（REQ-dashboard-024、REQ-dashboard-043）。天数选择是 Board 布局面板头里的分段按钮，Plan 布局不显示；选择只存在页面内存里，切换不发请求、不改地址、不写存储，跨刷新、切换视图、切换语言、出错回滚和 Board 与 Plan 来回切换保持，重新加载页面回到 1 天；列标题、数量、分页和剩余数量都按所选天数内的条目计。卡片摘要写明状态、结束多久、负责的会话（有会话时）和所属任务（例如 `task app#9`），Done 卡片不能展开；已结束的任务本身标为“task”；已结束的单元没有所属任务（`finished[].task` 为空）时不显示任务标记。Done 列与其余列一样先显示 8 张卡片，其余按每页 24 张展开并在刷新后保持展开页码（REQ-dashboard-060）。

- **验收**：默认 Done 列只有近 1 天内结束的条目，20 小时前落地的单元可见、3 天前落地的不在，列标题写近 1 天；选 7 天后 3 天前落地的单元也可见，列标题跟着变，8 天前落地的仍不在，所选按钮标为已按下，切换不发请求；恰好 7 天前结束的单元在，早 1 毫秒的不在，结束时间解析不出的不在；所选天数在刷新、切换视图、切换语言、出错回滚和 Board 与 Plan 来回切换后保持，Plan 布局不显示该选择；单元卡片摘要显示状态、结束多久、负责的会话（有会话时）和所属任务，任务链接到任务的 issue，卡片不能展开；已结束的任务本身标为“task”；`finished[].task` 为空时不显示任务标记；Done 列卡片超过 8 张时先显示 8 张，其后按每页 24 张展开，刷新后展开页码保持。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-015

Decisions 位于 Audit 视图，默认不折叠、不显示条数折叠标题；默认只列近 1 天内的决策，可选 1、3 或 7 天（窗口起点是接口的 `now` 减 N×24 小时，决策作出时刻 `at` 恰好等于起点的计入，不设上界，`at` 解析不出的决策不显示；只按 `at` 过滤，作出早于窗口、更正落在窗口内的决策不显示；选择只存在页面内存里，切换不发请求、不改地址、不写存储，跨刷新、切换视图、切换语言和出错回滚保持，重新加载回到 1 天），分类计数、更正计数、分组和异常说明批次都按所选天数内的决策计；顶部有 `All`、`User`、`Agent`、`Dismissals` 四个分类筛选，选中状态用 `aria-pressed` 表示，筛选只切换显示，不重新请求。分类顺序固定为用户决策置顶、Agent 决策其次、异常说明决策放在独立的折叠中，不混入主决策列表；单独选择 `Dismissals` 时展开这个折叠，显示该分类和批次。相同时间和相同原因的异常说明决策折叠成批次，只有一条的也成一批，批次摘要写明决策数、涉及异常数、原因和时间，折叠标题写的批数等于列表里的批次数。每个分组、异常说明批次和一批里的决策按首屏 15、每页 30 分页展开并在刷新后保持展开页码（REQ-dashboard-060）。决策的问题、选择、理由、选项和撤销办法按 REQ-ledger-105 的 Markdown 显示，收起时的选择和异常说明批次的原因由样式截成两行，全文在展开明细或悬停提示里。每条决策行收起时显示项目、问题、选择、登记的会话（`recorded by`）、登记时间、分类标签（`User decision`、`Agent decision` 或 `Anomaly dismissal`），更正过的显示“Corrected”和最近一次更正的时间；展开后显示 `Choice`、`Source`、`Decided by` 和 `Recorded`，`Options`、`Reason`、`How to undo` 和 `Item` 只在有值时显示；`Source` 的 `user` 和 `session` 按当前语言显示，其他取值照原文。分类内保持接口原有顺序，筛选后空分组显示 `None`；所选天数内没有决策时显示 `None`。单项目上下文去重只影响页面生成的项目徽章和 issue 前缀，不改变决策的分类、聚合或内容（REQ-dashboard-019、REQ-dashboard-003）。

- **验收**：Audit 视图显示 Decisions，默认不折叠，没有条数折叠标题；默认只显示近 1 天内的决策，23 小时前的决策在、2 天前的不在，`All` 计数只算前者；选 7 天后两条都在、计数跟着变，所选按钮标为已按下且不发请求，作出早于窗口而更正落在窗口内的决策不显示，所选天数在刷新、切换视图、切换语言和出错回滚后保持；出现 `All`、`User`、`Agent`、`Dismissals` 四个筛选按钮，点击 `User` 只显示用户决策，点击 `Agent` 只显示 Agent 决策，点击 `Dismissals` 展开独立折叠并显示该分类和批次，按钮的 `aria-pressed` 正确变化且不发送新请求；用户决策排在 Agent 决策之前，异常说明决策在单独的默认收起折叠中；同一时间同一原因的异常说明决策合成一个可展开批次，只有一条的也成一批，摘要写明决策数、异常数、原因和时间，不同时间或原因不合并，折叠标题写的批数与打开后列表里的批次数相同；每个分组、异常说明批次和一批里的决策首屏显示 15 条，每次再显示 30 条，刷新后展开页码保持；决策行显示问题、选择、登记会话、登记时间、分类标签、更正标记和最近更正时间，展开后显示 `Choice`、`Source`、`Decided by`、`Recorded`，`Options`、`Reason`、`How to undo`、`Item` 为空时不显示；单项目上下文同项目决策省略项目徽章并写 `#N`，跨项目目标保留 `repo#N` 和完整 issue；所选天数内没有决策时显示 `None`。
- **状态**：已实现（Audit 视图）
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（真实服务筛选、分页、批次、语言和请求检查）、`internal/dashboard/redesign_audit_test.go` `TestRedesignAuditDecisions`、`TestRedesignAuditState`（筛选、批次、分页、键盘和状态保持）

### REQ-dashboard-016

Now 右栏的 Sessions 面板必须用紧凑卡片列出全部会话，需要关注的会话排在前面，不提供健康会话折叠控件（离线的会话单列一组并默认收起，不属于健康会话折叠，REQ-dashboard-064）；先显示 6 个运行中的会话，其余按每页 12 个展开并在刷新和切换语言后保持展开页码（REQ-dashboard-060）；卡片写作为 owner 和 assignee 负责的未结束单元数量、各状态的单元数量（以 assignee 身份负责单元的 engineer 卡片，在 `Dispatched` 和 `Approved` 的数量后写其中等得最久的单元已经等了多久；只以 owner 身份负责单元的 architect 卡片不写）、它登记的、不属于任何条目的开着的等待记录（最多逐条写 3 条，其余写 `and {n} more`，REQ-dashboard-021）、最近活动的时间（登记名字、最近记账、最近收到遥测和最近查询通知四个时刻中最晚的一个，都没有时写 `Never`）；需要关注的会话（没有收到遥测、有开着的等待记录、过滤后的 `owner_units`/`assignee_units` 中有 `Returned` 或 `Unboarded` 单元，或者发给会话的通知保存超过 10 分钟，还没有被任何一次查询交给它）在每个项目范围内按接口顺序排在其余会话之前，卡片保留（REQ-dashboard-021、REQ-dashboard-022、REQ-dashboard-062）。没有需要关注的会话时仍列出全部会话；没有会话时显示 `None`。卡片展开明细显示登记名字的时间和最近记账的时间；可选字段 `last_queried_at` 和 `wake` 存在时显示 `Last queried: <本地时间>`/`Never` 和 `Wake: subscription|peers|ineffective|none`，缺失时省略对应元素且不报错、不影响其他内容（REQ-dashboard-053）；卡片还显示[未读](../../glossary.md)条数（REQ-dashboard-061）。

- **验收**：engineer-1 负责两个未结束的单元，卡片显示 owner 和 assignee 的数量、各状态的数量和最近活动的时间，即登记名字、最近记账、最近收到遥测和最近查询通知四个时刻中最晚的一个，不逐条列出单元标题；engineer-2 作为 assignee 有 3 小时前派发和 10 分钟前派发的两个 `Dispatched` 单元、一个 `In progress` 单元和 40 分钟前批准的一个 `Approved` 单元时，卡片上 `Dispatched` 写 `2, oldest 3h ago`，`Approved` 写 `1, oldest 40m ago`，`In progress` 只写 `1`，两个最久时长的悬停提示分别是 3 小时前派发和 40 分钟前批准那个单元的完整本地时刻；只以 owner 身份负责单元的 architect-a 的卡片只写各状态的数量，不写最久时长；只登记了名字、还没有记过账的会话也列出，最近活动取登记名字的时刻，展开明细显示登记名字的时间和最近记账的时间；需要关注的会话（无遥测、有等待记录、有 Returned 或 Unboarded 单元、有保存超过 10 分钟还没有被任何一次查询交给它的通知）排在其余会话之前，卡片字段和接口顺序不变；超过 6 个会话时先显示 6 个，控件写明剩余数量，每次再显示 12 个，刷新和切换语言后展开页码保持；没有需要关注的会话时全部会话仍可见，没有健康会话折叠控件或“No sessions need attention.”替代列表；一个运行中的会话登记了 6 条不属于任何条目的等待时，卡片逐条写 3 条并写 `and 3 more`，仍标出 `6 open waits` 并排在需要关注的会话中；离线的会话在默认收起的 `Offline` 组里；没有会话时显示 `None`；`sessions[].last_queried_at`/`wake` 存在时卡片显示 `Last queried`/`Never` 和 `Wake: subscription|peers|ineffective|none`，字段缺失时省略对应项、不报错、不影响其他卡片字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-017

已上车的单元，单元行/卡片必须显示已经上车多久；Work Board 的卡片必须另外显示该单元的合并段的检查 PR 链接；都不显示该单元的合并列车排队位置和检查结果。合并列车的整体运行情况由 Now 的 Merge train 摘要和 Work 的 Merge train 面板显示（REQ-dashboard-048），不改变这里的单元行/卡片约束。

- **验收**：单元上车之后，行/卡片摘要写明已上车和用时，没有排队位置和检查结果；Work Board 的 `Boarded` 单元卡片在其合并段带检查 PR 时显示指向该 PR 地址的 `PR #N` 链接，点击链接不展开卡片，合并段的检查 PR 为空或没有对应合并段时不显示链接，也不显示占位；行/卡片摘要和详情都不因 Merge train 摘要和面板显示排队或检查字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-018

Stats 视图必须给出所选窗口（本机日历日，见 REQ-dashboard-041）内自报内容的质量：应当写的有多少处，现在仍漏写多少处，仍不一致多少处，更正过多少次；`Reported content` 为 `Required`、`Missing`、`Mismatched`、`Corrected` 四个数值卡片，没有任何图表、SVG 或 canvas。

- **验收**：选 30 天时，最近 30 个日历日内有 40 处应当写，漏写 3 处、不一致 1 处、更正过 5 次，Stats 的 `Reported content` 用 `Required`、`Missing`、`Mismatched`、`Corrected` 四个数值卡片显示这四个数；早于窗口起点（30 天时是今天-29 天本机 00:00，7 天和 1 天时是各自窗口的第一天本机 00:00）的不计入；这四个数没有走势图、SVG 或 canvas。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-019

Audit 视图的 Decisions 必须标明决定是用户作的还是 Agent 作的，用户的决定写明由哪个会话记录；分类标签仍可见，`Source` 和 `Decided by` 放在展开明细中。决策的问题、选择、理由、选项和撤销办法按 REQ-ledger-105 的 Markdown 显示。

- **验收**：architect-a 登记用户的一个决定，Audit 的 Decisions 行显示分类标签和登记的会话，展开后显示 `Source` 和 `Decided by` 为 architect-a 和用户，能看出内容有没有记错；Agent 决策同样标明决定方和登记会话；选择写成列表的决策，展开后 `Choice` 里显示成列表，收起时的选择由样式截成两行，不按字数截断。
- **状态**：已实现（Audit 视图）
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（真实用户、Agent 和异常说明决策的 `Source`/`Decided by`）、`internal/dashboard/redesign_audit_test.go` `TestRedesignAuditDecisions`、`TestRedesignAuditState`

### REQ-dashboard-020

单元和工作项开着的等待记录必须显示在 Now 的 In flight/Up next 行、Work Board 的单元行/卡片和 Plan 明细中：种类、等谁或等什么、原因和已经等了多久；摘要显示非零的等待数量或标签，展开明细显示等待记录；字段和等谁、原因、时长规则不变（REQ-dashboard-008、REQ-dashboard-025）。等本机负载的等待记录，登记时服务量到了负载的，还要显示登记时的 1 分钟平均负载、核数和可用内存占总内存的比例，例如 `at registration: load 13.2 on 128 CPUs, 92% memory available`；没有量到的不显示。

- **验收**：单元 15 已派发，engineer-1 登记等本机负载，原因是“两个单元的端到端测试占满了核数”，Now 的行与 Work Board 行/卡片摘要显示非零等待计数或标签，展开明细显示等负载、这句原因和已经等了 20 分钟；登记时量到的 1 分钟平均负载、核数和可用内存比例也显示在等待记录里，例如 `at registration: load 13.2 on 128 CPUs, 92% memory available`，升级前登记或取样失败的等负载记录只显示种类、原因和时长，没有这一段；它的一个工作项在等 architect-a 答复，同一行/卡片明细也显示，带工作项的标题；Plan 明细同样显示；等待为 0 时不显示计数。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-021

不属于任何条目的开着的等待记录，必须显示在 Now 视图 Sessions 面板的登记会话卡片里；一张卡片最多逐条写 3 条，其余写 `and {n} more`，`N open waits` 标签和需要关注的判定仍按全部等待计数；有开着的等待记录的会话属于需要关注的会话，排在其余会话之前；Sessions 全部列出，不使用健康会话折叠。

- **验收**：engineer-1 没有负责任何单元，登记一条不属于任何条目的等 architect-a 答复，Sessions 里 engineer-1 的卡片显示这条等待、原因和已经等了多久，并排在需要关注的会话中；engineer-1 登记 6 条这样的等待时，卡片写 3 条并写 `and 3 more`，标签仍是 `6 open waits`；结束之后不再显示，排序按关注规则更新；全部会话仍可见。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-022

会话登记名字之后满 10 分钟，系统仍没有收到它在登记之后发出的遥测时，Now 的 Sessions 必须列出这个会话并在卡片上标出 `No telemetry received`，它没有负责任何单元也一样，并排在其余会话之前。

- **验收**：engineer-1 用启动脚本启动，登记 10 分钟之后没有标记；设了退出遥测的开关启动的 engineer-2 没有负责任何单元，登记 10 分钟之后列在 Sessions 里，卡片标出 `No telemetry received` 并排在其余会话之前；engineer-2 退出之后不带开关恢复，重新登记并发出遥测，标记消失并按普通会话排序；没有健康会话折叠。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-023

Stats 视图的 token 用量必须是项目全部会话的 token 用量，等于三类之和：按 [agent 归属](../../glossary.md)算到这个项目各条目上的 token，加上默认项目（登记时的项目）是这个项目的会话（含已结束的会话）的主会话请求（调度开销）token 和没有归属的 subagent token；没有登记默认项目的会话不计入任何项目。不得取会话登记事件时上报的 token 数。统计窗口是所选的本机日历日窗口（REQ-dashboard-041），`tokens.trend` 覆盖三类，固定为窗口天数个本机日期：30 天窗口 30 个，7 天窗口 7 个，1 天窗口 1 个。

- **验收**：选 30 天时，最近 30 个日历日内单元 15 的 agent 归属算得 100 万 token，项目会话的调度开销和没有归属的 subagent 的 token 另计，engineer-1 送审单元 15 时另报了 80 万；Stats 的 token 用量是三类之和，`tokens.attribution` 的 `attributed` 是 100 万，`main_sessions` 和 `unlinked_subagents` 分别是这个窗口内项目会话的调度开销和没有归属的 subagent 的 token，三项之和等于 `tokens.sum`，`input`、`output`、`cache_read`、`cache_creation` 四类之和也等于 `tokens.sum`，每一类的四类分项之和等于该类数值，送审上报的 80 万仍留在账上，不计入；没有默认项目的会话的主会话和没有归属的 token 不计入任何项目；`tokens.trend` 有 30 个本机日期桶，零值写 0；`windows["7d"].tokens.trend` 有 7 个、`windows["1d"].tokens.trend` 有 1 个本机日期桶。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-024

Work 视图的 Board 必须是按生命周期排列的看板，列次序固定为 Queued、In progress、In review、Ready to land、Done：Queued 列是 `Created`、`Dispatched`、`Reopened`，列内先排没有阻塞的单元，再按依赖步数从少到多排列（依赖步数按 REQ-dashboard-057 计算，不解析说明文字；步数相同时按直接依赖它的未结束单元数从多到少，再按状态次序 `Dispatched`、`Reopened`、`Created` 和条目编号排列）；In progress 列是 `In progress`、`Returned`；In review 列是 `Submitted`；Ready to land 列是 `Approved`、`Boarded`、`Unboarded`；Done 列是 `Landed`、`Completed`、`Withdrawn`，按结束时间从近到远，再按项目和编号排列。除 Queued 列的 blocked/依赖步数排序外，未结束的列里 `Returned`、`Unboarded` 和不在排队且达到平时用时 5 倍的超长单元（需要留意的单元）排在前面，其余按原有状态次序（`Returned`、`In progress`；`Submitted`；`Boarded`、`Unboarded`、`Approved`）和条目编号从小到大排列（REQ-dashboard-060）。五列全部默认展开（未知状态按需出现 Other 列，见 REQ-dashboard-026）；每列先显示 8 张卡片，其余按每页 24 张展开（REQ-dashboard-027）。列次序和其余列内次序不因优先级改变。分段按钮按下与否用 `aria-pressed` 表示，按下的那一格看得出与其他格不同，不只靠颜色区分。状态圆点和进度条的分段是辅助编码，含义由旁边的文字承载（圆点旁有状态名，进度条下有各阶段的数量），状态不靠颜色单独表达（REQ-dashboard-046）。列切换和排布不新增移动端专项要求。

- **验收**：四类未结束单元和 Done 列的已结束单元按上述列和次序出现；未结束列里 `Returned`、`Unboarded` 和不在排队的超长单元排在前面，其余单元按原有状态次序和编号排列（例如 `Returned` 在 `In progress` 之前）；Queued 列里没有阻塞的单元排在前面，有阻塞的按依赖步数从少到多排列（步数相同按直接依赖它的未结束单元数从多到少），不解析说明文字；Done 列里今天结束的排在昨天结束的前面，结束时刻相同的按项目和编号排列；Queued、In progress、In review、Ready to land、Done 五列全部展开，列次序和其余列内次序不因优先级改变；每列先显示 8 张卡片，其余按每页 24 张展开并在刷新后保持展开页码；分段按钮的 `aria-pressed` 在按下那一格为 true、另一格为 false，按下的那一格看得出与其他格不同，不只靠颜色区分；状态圆点旁有状态名、进度条下有各阶段的数量，状态不靠颜色单独表达。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-025

Work Board 的每张卡片或单元行默认显示摘要：issue 链接和标题、状态、负责的会话（已结束的条目有会话时显示）、按 REQ-dashboard-010 规则显示的时长（被挡时改写“after”和它在等的目标）、依赖已满足且不在排队的单元显示 `ready to start` 标签、在排队的单元在原来写 `ready to start` 的位置写它的等待文字（`Waiting for machine load`、`Waiting because of a conflict with {item}` 或 `Waiting for an external condition`，不新造）、非零时的 `M waiting` 计数，不显示 `N blocked` 计数；未结束、未 blocked、不在排队且达到平时用时 5 倍的单元显示带时钟图标的“5× usual”标记，完整说法“Unusually long (5× usual)”在悬停提示和无障碍名称中；`Returned` 和 `Unboarded` 用警示样式并带图标和文字。单元行/表格行不提供独立详情按钮；点击整行或行首的展开箭头（键盘 Enter、Space 同样）展开/收起该行，在展开后的明细里点击或拖选文字不收起该行（REQ-dashboard-046）。展开后显示所属任务的链接、被什么挡住的结构化链接或说明文字、开着的等待记录明细和完整字段；`M waiting` 与明细中的等待记录条数一致，为 0 时不显示。issue 文案按 REQ-dashboard-003 的单项目/多项目规则；卡片不显示项目徽章，多项目时 `repo#N` 已带仓库名；自由文本允许任意断行（REQ-dashboard-060）；卡片带 `data-task-key` 或 `data-root-unit="true"`。状态胶囊、警示样式、链接和次要文字不靠颜色单独表达含义。

- **验收**：卡片或单元行摘要显示 issue 链接和标题、状态、会话、按规则显示的时长、非零的 `M waiting` 计数，被挡的单元写“after”和等待目标，没有 `N blocked` 计数；没有独立详情按钮，状态标签、blocked 明细和等待记录明细默认不可见；点击整行或行首箭头或按 Enter、Space 展开后显示任务标记、blocked 明细、等待记录明细和完整字段，再次操作收起，点击行内链接不展开，在展开后的明细里点击或拖选文字不收起；未结束、未 blocked、不在排队且达到 5 倍平时用时的单元显示带时钟图标的“5× usual”，悬停提示和无障碍名称写“Unusually long (5× usual)”，被 blocked、已结束或在排队的单元不显示；依赖已满足且不在排队的单元显示 `ready to start`，依赖已满足但在排队的单元在原来写 `ready to start` 的位置写它的等待文字（例如 `Waiting for machine load`），不写 `ready to start` 和“5× usual”；没有这种等待记录的单元照旧显示 `ready to start` 并标出“5× usual”；issue 文案符合单项目 `#N`、多项目 `repo#N` 规则，跨项目目标保留 `repo#N` 和完整 issue，`data-project` 和 `issueHref` 不变；卡片没有项目徽章；自由文本任意断行；`Returned` 和 `Unboarded` 有警示样式；颜色不单独表达；`M waiting` 与明细条数一致，为 0 时不显示。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-026

不在状态映射里的状态必须放进单独的 Other 列，不得算进 Queued；没有这样的单元时 Other 列不显示；有未知状态时 Other 列与其他列一样展开显示卡片，不默认收起。状态圆点是辅助编码，含义由旁边的状态名承载；状态标签不靠颜色单独表达（REQ-dashboard-043、REQ-dashboard-046）。

- **验收**：数据里出现一个不在映射里的状态时，这个单元出现在 Other 列而不是 Queued 列，Other 列展开并显示卡片；去掉之后 Other 列不显示；有 Other 列时，状态圆点旁有状态名；卡片可整行或行首箭头展开。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-025。

### REQ-dashboard-027

Work Board 每列先显示 8 张卡片，其余按每页 24 张（每次再显示 24 张，不足按剩余显示）分页展开，分页控件只占一行，写明下一次显示的数量和剩余数量，按状态的剩余数量写在控件的悬停提示和无障碍说明中；展开到第几页在自动刷新和切换语言后保持（REQ-dashboard-028、REQ-dashboard-060）。空列显示 `None`。

- **验收**：一列有 20 个单元，前 8 个按列内次序显示，控件在一行里写明剩 12 个，悬停提示和无障碍说明写明剩余单元各状态的数量；展开控件后显示其余 12 个；刷新和切换语言后展开页码保持；空列显示 `None`，不显示卡片或展开控件。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-028

四视图的展开/收起、分页展开页码和选择状态在刷新和切换界面语言之后必须保持：Work Board 的单元行/卡片、每列剩余卡片展开控件、按需的 Other 列；Now 的 Tasks 任务行和“Units without a task”行、Sessions 卡片明细及 Needs you 单行展开；Audit 的决策批次和异常分组、决策筛选状态；Stats 的 `How these numbers are counted`、Cycle time 阶段行、每张图的 `Data table` 和图表焦点；以及 Plan 的选中单元和滚动位置。所有可交互元素带稳定的 `data-focus-key`，带 `data-scroll-key` 的内部滚动容器按同一键保存和恢复滚动位置，需局部更新的区块使用稳定 `data-render-key`；状态保存在 DOM 属性或稳定键上，刷新重画不丢失，渲染失败回滚时筛选、展开、选中、焦点、滚动、内容锚点、选中文本、打开的 details/表格和原生提示与失败前一致（REQ-dashboard-044、REQ-dashboard-059）。刷新后新出现的行、卡片和分组默认收起（Needs you、Tasks 等常驻内容除外），空状态和稳定键不丢失。

- **验收**：展开一个任务行、一个决策批次、一个异常组、一张单元行/卡片、一列剩余卡片控件、一个 Needs you 单行、Plan 选中单元、一个 Cycle time 阶段行、`How these numbers are counted` 和一张图的 `Data table`，把列表展开到下一页，把焦点放在图表上并滚动，等页面自动刷新或切换 EN/中文之后它们仍然保持展开、选中和展开页码，焦点、窗口和内部滚动位置、选中文本、地址 hash、打开表格的内容和悬停提示保持；收起一个之后刷新仍保持收起；筛选和 Plan 选择保持；刷新后新出现的行、卡片和分组默认收起；刷新前后 `data-focus-key`、`data-render-key`、`data-scroll-key` 稳定；读取失败或渲染失败回滚后状态与失败前一致。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-029

页面主显相对时长（从 `now` 算起），相对时长和时长按当前界面语言格式显示（例如 `18m ago` ↔ `18 分钟前`、`1h 20m` ↔ `1 小时 20 分`，REQ-dashboard-059）；完整的绝对时刻必须按 RFC 3339 解析，用浏览器本地时区和当时的时区偏移显示成 `YYYY-MM-DD HH:MM:SS UTC±HH:MM`，放在 `title` 悬停提示和明细/展开字段中；完整时刻不随界面语言变化；`time[datetime]` 保留机器可读值。页头状态时间、决策、会话和其他绝对时刻同样处理。

- **验收**：浏览器时区和服务器不同时，相对时长仍写成相对时间并随当前语言格式显示；悬停提示或展开明细显示浏览器本地时间并带正确的 `UTC±HH:MM` 偏移，不原样显示服务器本地时间的文字；切换 EN/中文后相对时间随语言变化，完整本地时刻写法不变；`time[datetime]` 的值为机器可读时刻；页头状态时间同样显示相对时长、悬停时显示完整本地时刻。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-030

Dashboard 页面必须链接随页面一起提供的 `favicon.ico`，浏览器请求它成功，不返回 404。

- **验收**：`/` 返回的四视图页面有 `<link rel="icon" href="/favicon.ico">`，请求 `/favicon.ico` 得到有效的 icon 文件。
- **状态**：已实现
- **端到端测试**：`internal/host/dashboard_test.go` `TestDashboardPage`（真实服务的 `/` 带图标链接，`/favicon.ico` 返回随页面提供的图标文件）

### REQ-dashboard-031

Dashboard 的数据接口必须直接提供页面要用的结构化字段：任务的单元总数 `total_units`、已落地数 `landed_units`、全部单元 `all_units`，已完成条目所属的任务 `finished[].task`，挡住单元的依赖目标 `blocked[].item`，以及依赖要等到的事件 `blocked[].until`；页面不得从汇总或说明文字里解析这些内容。

- **验收**：接口返回这些字段，原有字段和含义不变；任务的计数和已落地数与它的全部单元对应，已结束的单元也在 `all_units` 里；依赖块里有目标条目的 issue 等信息，依赖块带要等到的事件 `blocked[].until`，待定事项的 `blocked[].item` 和 `blocked[].until` 为 `null`；任务已结束时，已完成条目仍能带上所属任务。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-032

页面必须保留原来的刷新和出错处理：数据读取失败时保留已经显示的内容，在页头写明“Cannot reach the service”（一次读取 10 秒没有应答时写明“The service did not answer in 10 seconds”）和内容是什么时候的；页头吸顶，状态和失败提示在任意滚动位置可见（REQ-dashboard-045）；页面文件（共享模块、语言资源或任一视图模块）加载不完整时写明提示“The page did not load completely; it will reload automatically”，并按至少 60 秒的间隔自动重新载入；项目没有登记或一个项目都没有登记时写明对应提示；默认每 5 秒刷新，可以暂停、恢复或手动刷新（REQ-dashboard-004、REQ-dashboard-045），上一次请求没有返回时不发下一次，一次读取 10 秒没有返回按失败处理。

- **验收**：断开服务之后任意视图保留内容并显示“Cannot reach the service”和时间，滚动到页面下方时页头状态仍在视口内，恢复之后自动更新；共享模块、语言资源或视图模块加载失败时显示“The page did not load completely; it will reload automatically”并按至少 60 秒节流自动重载；未知项目的地址写明“Project is not registered”或“Project <名称> is not registered”；没有项目时页头写明“No projects registered”；一次读取超过 10 秒按失败处理，上一次请求没有返回时不叠加请求。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-033

页头必须保留读取状态、全部项目的导航、四个视图标签（Now、Work、Audit、Stats）、第五个 `Replay` 标签和位于右侧的语言切换（EN/中文，REQ-dashboard-059）；只登记一个项目且地址未指定 `project` 时项目导航显示该项目名的单项目标签；登记多个项目或已选定项目时，项目导航列出 `All projects` 和每个已登记项目，登记项目不超过 4 个时用链接形式，超过 4 个时改为下拉框以节省宽度（仍含全部项目和每个项目，选后保留当前视图），不再为每个项目重复生成 Replay 链接；宽度够时页头只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行，页面不横向溢出。`Replay` 是唯一的回放入口，指向 `/replay/` 并随选定项目变化带该项目的 `project` 参数（REQ-replay-020），选定的项目写在地址的 `project` 参数里，刷新页面和保存书签都不丢；回放页面页头的 Now、Work、Audit、Stats 四个视图标签带同一个项目回到主页面。页头还包括读取状态、暂停/恢复自动刷新和手动刷新控件（REQ-dashboard-005、REQ-dashboard-040、REQ-dashboard-045、REQ-dashboard-056）。

- **验收**：打开任意视图能看到全部项目；只登记一个项目且地址未指定 `project` 时项目导航显示该项目名的单项目标签，不显示 `All projects`；登记多个项目或已选定项目时，登记项目不超过 4 个显示 `All projects` 和各项目链接，超过 4 个显示含全部项目和每个项目的下拉框，选择项目后保留当前视图；页头放不下时折行，页面不横向溢出；主页面只有一个名为 Replay 的链接，即页头第五个 `Replay` 标签，项目导航里没有每项目的 Replay 链接；页头按顺序有 Now、Work、Audit、Stats 四个视图标签、Replay 第五标签、读取状态、暂停/恢复、手动刷新和 EN/中文语言切换按钮；选定一个项目后，Replay 标签的地址带这个项目的 `project` 参数，从回放页面页头的视图标签返回时仍有同一个项目；选定一个项目后刷新，地址、当前视图和只显示的内容都保留。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-034

页面只能加载随页面提供的共享/视图文件、语言资源和 favicon，不得从其他地址加载资源，也不得执行页面文件之外的脚本。来自会话和外部系统的文字分两类。会话写进账的文字（待定事项的问题、背景、选项、建议和结果，决策的问题、选项、选择、理由和撤销办法，事件的原因和说明，等待原因，更正理由，异常的说明原因）由服务按 Markdown 渲染成 HTML 随两个数据接口给出，页面只经一处把它插入，插入前只留下规定的元素和属性，链接只许 `http://` 和 `https://` 开头的地址；接口没有给出渲染结果时按文字插入。其余文字，包括条目标题、服务写的异常和原因说明、异常种类，以及 Merge train 摘要和面板的项目、target、标签、错误说明和 TrainView 字段、搁置变化的错误文字，一律作为文字插入，不解释成 HTML，页面也不在浏览器里解析这些文字来推导分类或历史，唯一的例外是 Merge train 标签逐字为 `#<正整数>` 时作为该项目的 issue 链接显示（REQ-dashboard-050、REQ-dashboard-049），其他标签仍作为文字插入；这些账上内容和服务错误说明按原文显示，不查消息目录翻译（REQ-dashboard-059）。

- **验收**：页面没有外部资源引用，内容安全策略禁止内联脚本和其他来源的脚本；页面加载的共享/视图文件和语言资源都是随页面提供的嵌入文件；登记含 HTML 标签的标题、说明原因或搁置变化错误文字之后，页面按原文显示标签，不生成元素；背景写成两项列表的待定事项，Needs you 里显示成列表；背景里写 `<script>` 或 `[x](javascript:alert(1))`，页面显示这段文字，不生成脚本元素，也不生成链接；背景里写 `https://example.com` 的链接显示为链接，在新窗口打开；Merge train 里恶意的项目名、target、标签、错误说明或 TrainView 字段也按原文显示，不生成元素或执行脚本；Merge train 标签为 `#41` 时显示为指向该项目 issue 41 的链接，标签为其他文字（例如 `#1092 #1096`）时不生成链接，照原文显示；切换 EN/中文后这些账上内容和服务错误说明保持原文，Markdown 渲染出的内容不变；分类筛选、批次和异常收敛信息只读取接口给出的结构化字段，依赖步数只由 `blocked[].item` 计算，不解析说明文字。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-039

Dashboard 的数据接口和兼容性约束：`/api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 原有字段的名称、类型、顺序和含义不变，`/api/v1/replay` 原有字段不变；两个接口给每个显示的会话文字字段新增一个 `*_html` 兄弟字段，内容是服务按 Markdown 渲染的 HTML（要求见 REQ-dashboard-034）；`sessions[].unread`、`sessions[].oldest_unread_at`、`sessions[].oldest_unoffered_at` 是新增的后端字段，要求见 REQ-dashboard-061、REQ-dashboard-062；除这些会话字段、`*_html` 字段和 `anomaly_summary.windows` 新增的 `1d` 键（见 REQ-dashboard-042）外，不新增请求、路由、字段、存储或写操作，`/api/v1/dashboard` 不因四视图新增字段。`observe` 只读 GET 见 REQ-dashboard-051、REQ-dashboard-052；四视图页面加载和交互约束见 REQ-dashboard-034、REQ-dashboard-001、REQ-dashboard-005；可选 notify 字段 `shelved_changes[]`、`sessions[].last_queried_at`、`sessions[].wake` 已由通知模块提供，不属于本约束的现有字段。

- **验收**：`/api/v1/dashboard` 原有顶层字段以及 `waiting[]`、`anomalies[]`、`decisions[]` 原有字段的名称、类型、顺序和含义不变，`/api/v1/replay` 原有字段不变；新增的 `anomaly_summary`、`decisions[].category` 和 `decisions[].dismiss_anomaly_ids` 字段总是出现，数组为空时是 `[]`；两个接口新增的 `*_html` 字段总是出现，原字段可以为 `null` 的，对应的 `*_html` 同样为 `null`，`options_html` 与 `options` 等长同序，没有选项时是 `[]`，`/api/v1/replay` 的事件、起因、等待、待定事项、决策、更正和异常说明也带这些字段；`anomalies[]` 仍由接口提供；接口字段的旧测试继续通过；除 `sessions[].unread`、`sessions[].oldest_unread_at`、`sessions[].oldest_unoffered_at`、`*_html` 字段和 `anomaly_summary.windows` 的 `1d` 键外不新增接口路由、字段、存储或写操作，内容安全策略、`Host` 检查和不需登录的只读模型不变；页面请求、四视图加载和交互行为不在本需求验收范围，由只读交互、页面资源和四视图信息架构相关需求约束。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-001、REQ-dashboard-034、REQ-dashboard-005。

### REQ-dashboard-040

Needs you 无整区折叠；Tasks、Work Board 单元行/卡片、决策批次、异常组、Plan 节点、Cycle time 阶段行和每张图的 `Data table` 等可展开内容必须可用键盘 Enter、Space 和指针展开/收起，并正确使用 `aria-expanded`、`aria-controls`、`aria-pressed`；标题、展开控件和筛选控件要有非空且可区分的可访问名称，并写明关联的正文或详情。不同面板、行、卡片和分组相互独立；刷新和出错回滚后保持状态（REQ-dashboard-028、REQ-dashboard-046）。

- **验收**：Needs you 没有折叠标题，最久等待的 3 个全文显示，其余每个一行可展开；用键盘 Enter、Space 和鼠标可展开或收起任务行、单元行/卡片、决策批次、异常组、Plan 节点、Cycle time 阶段行和 `Data table`，只影响当前项；`aria-expanded`、`aria-controls`、`aria-pressed` 正确变化；各控件可访问名称非空且可区分，伪元素箭头不进入名称；点击行内链接不触发外层开合；刷新和出错回滚后展开/收起状态保持；展开、收起或筛选不发送请求或改变接口。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-041

Stats 视图必须在所选窗口下按项目展示关键数字和可访问图表。窗口按本机日历日计，可选 1 天、7 天和 30 天，缺省 1 天，范围是 `[今天-(N-1) 天 00:00, 明天 00:00)`，N 为 1、7 或 30，只计不晚于查询时刻的记录：1 天是今天，7 天和 30 天含今天；token 只按本机日期存，所以不提供滚动 24 小时。窗口用 `shared/ui.js` 的天数选择控件选（标签 `Window`，按钮 `1 day`、`7 days`、`30 days`），选择只存在页面内存里，跨自动刷新、切换视图、切换语言和读取失败回滚保持，重新加载回到 1 天，切换不发请求、不改地址、不写本地存储；有多个项目时控件在项目对比表的面板头，同时管对比表和下面选中的项目，只有一个项目时在统计页头，全页只有一个控件。窗口写在 `Window: <first> to <last> (last <n> local calendar days)` 里，1 天写 `Window: <first> (today, local calendar day)`，没有日期桶时写 `Last <n> local calendar days`，1 天写 `Today (local calendar day)`；`Work items completed` 和 `Tasks completed` 卡片的说明 7 天和 30 天写 `last {n} days`，1 天写 `today`；口径放在默认收起的 `How these numbers are counted` 里，第一段 7 天和 30 天写 `All statistics use the last {n} local calendar days, from 00:00 on the first day through the end of today.`，1 天写 `All statistics use today, the current local calendar day, from 00:00 through the end of the day.`，Token usage 段写 `Token usage counts linked agent requests attributed to the project, plus main-session and unlinked subagent tokens of the project's sessions, grouped by local calendar day.`，中文界面写“Token 用量由三部分组成：按 agent 归属算到项目条目的 agent 请求，以及项目会话的主会话请求和没有归属的 subagent 请求，按本机日历日汇总。”；Stats 内容不分整页折叠。只有一个项目时直接显示该项目的统计；有多个项目时先显示项目对比表，每个项目一行，写 Project、`Units finished`、`Returns`、`CI duration` 和 `Token usage`，其中 `Units finished`、`Returns` 和 `Token usage` 在 7 天和 30 天窗口下带按天走势线，1 天只写数值，选中哪一行，下面显示哪个项目的统计（选中行用 `aria-pressed` 表示），对比表和选中项目使用同一窗口（REQ-dashboard-060），对比表的说明写 `select a project to see its details`。数据接口 `stats[]` 保留现有字段，并在末尾带 `outcomes` 对象和 `windows` 对象：`outcomes` 的字段为 `units_landed`、`units_completed`、`work_items_completed`、`tasks_completed` 和固定 30 个本机日期桶的 `trend[]`；`windows` 只增不改，总是出现、放在 `stats[]` 每项的最后，键恰好是 `1d` 和 `7d`，每个值恰好有 `phases`、`returned`、`ci`、`tokens`、`reported_content`、`outcomes` 六个字段，结构、类型和计算规则与 `stats[]` 同名字段相同，窗口换成 1 天或 7 天，固定日期桶的 `returned.trend`、`tokens.trend`、`outcomes.trend` 分别有 1 个和 7 个本机日期，数组为空时是 `[]`；`stats[]` 原有字段是 30 天窗口，不在 `windows` 里重复。`tokens` 在 `stats[]` 的 30 天字段、`windows["1d"].tokens` 和 `windows["7d"].tokens` 里结构相同，含 `attribution` 对象，字段为 `attributed`、`main_sessions`、`unlinked_subagents`，分别是这个窗口内按 agent 归属、主会话（调度开销）和没有归属的 subagent 的 token 合计；三项之和等于 `tokens.sum`，原有 `sum`、`input`、`output`、`cache_read`、`cache_creation` 和 `trend[]` 是三类合计，四类各自等于三类对应值之和，字段名、类型和顺序不变，没有数据时三个字段都是 0，对象总是出现。总数只计窗口内已结束且状态匹配的条目，`Withdrawn` 和未结束的不计，CI、token 和自报内容也统一到这个窗口，现有字段名和类型不变，token 字段从只计按 agent 归属改为三类合计。选中项目的布局为：上方六个关键数字 `Units finished`（`units_landed + units_completed`）、`Work items completed`、`Tasks completed`、`Returns`、`CI duration` 和 `Token usage`，窗口为 7 天或 30 天时各带一条按天走势线及当前值，1 天只写当前值；下方分两栏，左栏 Cycle time，右栏依次 Flow and quality、Token usage 和独立的 Reported content 面板，窄屏退回单栏；`Cycle time` 按 `Unit`、`Work item`、`Task` 分组，每个完整 `from..to` 转移一行，写名称、比较条、中位数、次数和走势线（1 天不画走势线、行不能展开），组内按 `median_seconds` 从大到小、`count` 从大到小、完整 `name` 升序排列，点开一行显示按日折线图和数据表（7 天和 30 天），不再平铺阶段块；7 天和 30 天时 `Flow and quality` 有五张按日柱图（`Units landed`、`Units completed`、`Work items completed`、`Tasks completed`、`Returns`），有 CI 记录时再加一张 CI 折线图；1 天时 `Flow and quality` 面板只写 `Daily charts appear for 7 or 30 days.`，不画按日柱图和 CI 折线；`Token usage` 先显示三类构成明细行，写 `Attributed`、`Main sessions`、`Unlinked subagents` 三项的金额和占比（1 天、7 天和 30 天都显示，合计为 0 时占比写 `—`，`attribution` 缺失或三个字段不全时写 `Unavailable`），7 天和 30 天再有一张按日总量折线和四类用量排名条并排显示，1 天只留四类用量排名条；按日折线、四类排名条和 `Data table` 都覆盖三类合计；`Reported content` 是独立的数值面板，标题旁注明 `current snapshot`，显示四个数值卡片（`Required`、`Missing`、`Mismatched`、`Corrected`），没有任何图表、SVG 或 canvas。每张图有可见的标题和一行摘要（计数如 `3 per day · 12-24`，阶段和 CI 时长如 `2h median · 12-20`，token 按日图写最新紧凑值和日期），单位与完整日期范围保留在无障碍说明中并写入默认收起的 `Data table` 的 `caption`（如 `Units landed · Date range: <first> to <last>`，无日期桶写 `Date range: None`）；折线图只在最后一个数据点显示圆点（键盘或悬停激活的点也可见），指针在绘图区内按横坐标选择最近一天并随指针移动，移出绘图区后清除读数，柱图保持按柱悬停；图形可聚焦并用 `ArrowLeft`、`ArrowRight`、`Home`、`End`、`Escape` 遍历和清除当前点，悬停或聚焦时显示提示；每张图下都有默认收起的 `Data table`，摘要文字固定为 `Data table`，表格有标题和日期范围的 `caption`、列头和精确值。数据为零、没有记录、字段或对象缺失时用明确文案区分：`ci` 对象存在但没有记录时写 `None` 和 `No merge train checks in this window`，阶段用时没有记录时写 `No phase durations in this window.`，对象或字段缺失时写 `Unavailable`，`tokens.attribution` 缺失或三个字段不全时构成明细行写 `Unavailable`，不把缺失当成 0；零值仍显示 0，图表保留零基线；阶段用时或 CI 时长为 0 时仍保留数据点和零基线，不写成无数据；token 关键数字卡片同时给出紧凑值和精确值，`Token usage by day` 的摘要行只给紧凑值，精确值在提示和 `Data table` 里，中文紧凑值中数字单位和“个”之间不留多余空格，精确计数使用 `en-US` 千分位，四类占比和三类构成明细的占比保留 1 位小数，合计为 0 时不计算占比并写 `—`。图表不用颜色或提示层作为唯一信息；桌面宽度保持两栏布局，窄屏退回单栏；不新增其他移动端专用控件或验收项。Stats 只读，不新增请求（切换窗口也不发请求）、外部依赖、脚本或样式文件，刷新沿用按签名局部更新、5 秒周期和失败回滚，并保持 `How these numbers are counted`、已打开的 `Data table`、阶段行、图表焦点和滚动位置，以及切换语言时选中对比表的项目和展开状态。图表标签、单位、日期、时长、数量和大数按当前界面语言格式显示（REQ-dashboard-059），完整时刻不随语言变。不新增通过率、会话活动、任意日期范围选择或 Reported content 历史走势。

- **验收**：缺省是 1 天，窗口文字是 1 天的写法（`Window: <first> (today, local calendar day)`），关键数字和对比表读 `windows["1d"]`，不画 `.spark` 走势线，Cycle time 行不画走势线、不能展开，`Flow and quality` 面板只有 `Daily charts appear for 7 or 30 days.`，`Token usage` 有构成明细行和四类用量排名条，不画按日折线，`Reported content` 不变；选 7 天后关键数字和对比表换成 `windows["7d"]` 的值，`aria-pressed` 跟着变，选 30 天读 `stats[]` 原有字段；切换窗口不发 `GET /api/v1/dashboard`，自动刷新、读取失败回滚、切换视图和切换语言后选择保持，重新加载回到 1 天；`windows` 里取不到的窗口写 `Unavailable`，不当成 0。选 30 天时，本机最近 30 个日历日的窗口下，只有一个项目时直接显示该项目的统计，有多个项目时先显示项目对比表（每行一个项目，写 `Units finished`、`Returns`、`CI duration` 和 `Token usage`，其中 `Units finished`、`Returns` 和 `Token usage` 带 30 天走势线），选中一行后下方只显示该项目的六个关键数字和图表，选中行状态正确；六个关键数字（`Units finished`、`Work items completed`、`Tasks completed`、`Returns`、`CI duration`、`Token usage`）按约定显示数值、零值和缺失文案及 30 天走势线（`ci` 对象存在但没有记录时是 `None` 和 `No merge train checks in this window`，对象缺失是 `Unavailable`）；`Cycle time` 按 `Unit`、`Work item`、`Task` 分组，每个完整转移一行并显示比较条、中位数、次数和走势线，点开显示按日折线图和数据表；`Flow and quality` 有五张按日柱图，有 CI 记录时出现 CI 折线图；`Token usage` 有构成明细行、按日折线和四类排名条；`tokens` 在 30 天字段以及 `windows["7d"].tokens`、`windows["1d"].tokens` 里都带 `attribution`，三项分别是按 agent 归属、主会话和没有归属的 subagent 的 token 合计，三项之和等于 `sum`，`input`、`output`、`cache_read`、`cache_creation` 四类之和也等于 `sum`，`trend` 的每日值和四类都是三类合计；`Token usage` 面板的明细行依次显示 `Attributed`、`Main sessions`、`Unlinked subagents` 三项的金额和占比，三项都为零时占比写 `—`，`attribution` 缺失或字段不全时明细行写 `Unavailable`，不把它当成 0；切换 1 天、7 天和 30 天窗口时明细行随所选窗口的 `tokens` 更新，不发请求；选中项目在桌面为两栏（左 Cycle time，右 Flow and quality、Token usage、Reported content），窄屏为单栏；每张图都有可见的标题、一行摘要和零基线，完整单位与日期范围在无障碍说明和默认收起的 `Data table` 标题中，摘要文字是 `Data table`、列头、单位和精确值齐全；折线图只在最后一点和当前激活点显示圆点，指针在绘图区按横坐标取最近一天并在移出后清除；零时长阶段和 CI 保留零值数据点；`outcomes` 的四类总数等于 30 个本机日期桶的对应求和，撤回和未结束的条目不计入，旧服务端响应缺少 `outcomes` 时 `Units finished` 显示 `Unavailable`；图表可 Tab 聚焦，方向键、`Home`、`End`、`Escape` 和指针提示给出日期或类别、精确值、次数或占比，表格始终可读；`Reported content` 的四个数值卡片没有 SVG、canvas 或图表；刷新后已打开的口径说明、`Data table`、阶段行、焦点和滚动位置保持，新增或变化的数据更新图表；首次读取失败和回滚不显示假 0 或占位图表，服务不可达时保留旧内容并写明“Cannot reach the service”；Stats 只使用既有 `GET /api/v1/dashboard`，不新增请求、脚本、样式或外部依赖，现有 `stats[]` 字段名和类型不变（追加 `windows` 和 `tokens.attribution`，token 字段改为三类合计）、顶层字段、`/api/v1/replay`、`/api/v1/stats`、CSP、`Host` 检查和只读模型不变；Stats 不分整页折叠；切换 EN/中文后图表标签、单位、日期、时长、数量和大数按语言显示，完整时刻不变，选中的对比表项目、已打开的口径说明、`Data table`、阶段行、焦点和滚动位置保持。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-042

`GET /api/v1/dashboard` 在原有字段之外只增不改地提供 `anomaly_summary` 对象和 `decisions[]` 每一项的 `category`、`dismiss_anomaly_ids` 字段，原有字段和 `/api/v1/replay` 不变。`anomaly_summary` 由后端基于账和 `reconcile.History` 按项目汇总，包含当前异常数、1 天、7 天和 30 天窗口（`windows` 的 `1d`、`7d`、`30d` 键，结构相同）的 `raised`、`cleared`、`dismissed`、`recurring` 及按种类汇总和主要说明原因、重复说明原因的规则改进信号，以及当前异常的重现次数、相关说明原因和改进跟踪；同一窗口内既说明原因又清除的异常只计 `dismissed`，不重复计 `cleared`，说明原因在窗口之前而清除在窗口内的计 `cleared`。`decisions[].category` 只能是 `user`、`agent` 或 `anomaly_dismissal`，`source` 是用户的决策归为 `user`，否则被本轮历史异常引用的决策归为 `anomaly_dismissal`，其余归为 `agent`；`dismiss_anomaly_ids` 是该决策说明原因的全部异常 ID，去重升序，没有时为空数组 `[]`。新增字段总是出现，数组为空时是 `[]`；分类和汇总不使用问题、理由、选择等显示文字，也不解析异常说明里的编号，页面只读取这些结构化字段；读取在原有只读事务里完成，新增字段不新增路由、请求、写操作或依赖。

- **验收**：`/api/v1/dashboard` 的响应始终有 `anomaly_summary` 和每条决策的 `category`、`dismiss_anomaly_ids`，没有项目或没有异常时为全零对象、数组为 `[]`；1 天、7 天和 30 天窗口按记录的事件时刻计数，窗口边界包含查询时刻（恰好在 `now-24h` 提出的异常计入 1 天窗口，早 1 纳秒的不计），区分真正清除和说明原因，按种类和主要说明原因汇总，同一非空说明原因在 30 天内出现 2 次及以上产生改进信号并写明涉及的种类和最晚时刻；当前异常给出重现次数、相关说明原因和次数以及与种类匹配的改进信号；用户决策为 `user`，普通 Agent 决策为 `agent`，被 `reconcile.dismiss` 产生的历史异常引用的决策为 `anomaly_dismissal` 并列出对应的异常 ID；原有字段、接口排序和 `/api/v1/replay` 不变，旧测试继续通过；页面不因这些字段新增请求、路由、依赖或写操作。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-043

Work 视图 Board 的列按 REQ-dashboard-024 的次序和列内次序排列，Queued 列里没有阻塞的排在前、其余按依赖步数从少到多排列；五列（Queued、In progress、In review、Ready to land、Done）全部默认展开，没有优先列收起、列切换按钮或单独的阻塞汇总区域；有未知状态时按 REQ-dashboard-026 展开 Other 列。每列标题始终显示列名和数量，列内有被挡单元时在列头显示 `N waiting on dependencies`（N 是该列有 `blocked` 的单元数）；被挡的卡片写“after”和它在等的目标，任务写 `N dependency step(s) to go`，不另写 `N blocked` 计数。每列先显示 8 张卡片，其余按每页 24 张展开（REQ-dashboard-027、REQ-dashboard-060）；空列显示 `None`。卡片或单元行按 REQ-dashboard-025 显示摘要和展开明细；自由文本允许任意断行（REQ-dashboard-060）；issue 文案按单项目上下文和多项目规则（REQ-dashboard-003）：单项目上下文同项目 issue 写 `#N` 并在链接 `aria-label` 或 `title` 保留完整 issue，多项目视图写 `repo#N`，跨项目目标保留 `repo#N` 和完整 issue；卡片不显示项目徽章。桌面看板保持单行布局并允许内部横向滚动，窄屏无页面横向溢出；不新增移动端断点、列标签页、scroll-snap 或触摸目标专项要求。状态胶囊和列标题不靠颜色单独表达。Board 只读，不新增请求、字段、外部资源或本地存储，不改变 `/api/v1/dashboard`、`/api/v1/replay`、内容安全策略、`Host` 检查、登录方式和列次序（REQ-dashboard-039）。

- **验收**：五列全部展开，In review、Ready to land、Done 有卡片时也不默认收起，没有列切换按钮；有未知状态时 Other 列展开；Queued 列没有阻塞的单元排在前面，其余按依赖步数从少到多排列，其他列按列次序规则的列内次序且需要留意的单元在前；每列标题显示列名和数量，列内有被挡单元时在列头显示 `N waiting on dependencies`（被挡的卡片写“after”和等待目标，任务写 `N dependency step(s) to go`，没有 `N blocked` 计数）；每列先显示 8 张卡片，控件在一行里显示剩余数量，按状态的剩余数量在悬停提示和无障碍说明中，每次再显示 24 张，刷新和切换语言后展开页码保持；空列显示 `None`；单元行/卡片可整行或行首箭头展开，没有独立详情按钮；自由文本任意断行；单项目上下文同项目 issue 写 `#N`，多项目视图写 `repo#N`，卡片都没有项目徽章，跨项目目标保留 `repo#N`，完整 issue 在 `aria-label`/`title` 中；桌面单行布局允许内部横向滚动，窄屏无页面横向溢出；没有单独的阻塞汇总区域；展开、滚动和刷新不发送写请求、不写本地存储，接口、CSP、`Host` 和只读模型不变。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-024。

### REQ-dashboard-044

Dashboard 必须按面板/视图的规范化数据、当前语言和实际显示文字签名计算变化，签名不直接包含原始 `now`；签名不变的面板/视图不构建候选 DOM、不克隆或分配节点，也不改动节点和属性；签名变化的面板先在文档之外构建，全部成功后才提交，并按稳定键局部更新变化的节点，未变的项连同子树复用，保持焦点、窗口和内部滚动、展开状态、分页展开页码、筛选、Plan 选择、内容锚点、选中文本、打开的 details 和表格以及原生提示（REQ-dashboard-028）。所有可交互元素必须有唯一的 `data-focus-key`，带 `data-scroll-key` 的内部滚动容器按同一键保存和恢复滚动位置，局部更新的稳定键为 `data-render-key`。切换界面语言时只更新受影响的显示文字并保留展开、分页页码、筛选、Plan 选择、焦点、滚动、选中文本和打开的 details/表格，不重新请求数据（REQ-dashboard-059）。任一区块/面板渲染失败时不改动线上任何内容、状态、焦点和滚动，页面保留上一次的内容和时间并显示 `stale`。页面仍只读，使用既有接口和嵌入文件，不改动后端数据契约（REQ-dashboard-039）。

- **验收**：数据不变或只推进 `now` 而显示文字不变时，视图/面板子树没有变更记录，不调用 `document.createElement` 或 `cloneNode`，节点引用不变；只改一个面板数据时只有该面板内相关节点更新，其他面板零变更，未变的行、卡片、列和分段复用；显示时长跨过文字边界时只更新受影响的区域；切换 EN/中文时显示文字按语言更新，展开、分页页码、筛选、Plan 选择、焦点、滚动、选中文本和打开的 details/表格保持，不发送额外请求；刷新前后焦点、滚动、展开、分页页码、筛选、Plan 选择、选中文本、打开的 details/表格和原生提示保持；渲染中途抛错时线上 DOM、焦点、滚动、展开状态和状态时间保持，页头显示 `stale`；页面仍只发 GET，接口和内容安全策略不变；四视图各面板和自动刷新均有对应行为测试（#753 内核、#754–#757 各视图）。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-045

页头必须吸顶，使读取状态和失败提示在任意滚动位置可见，并提供刷新控件组：`#refresh-toggle`（图标加短标签 `Pause`，暂停后为 `Resume`，可访问名称分别为 `Pause refresh` 和 `Resume refresh`）和 `#refresh-now`（图标加短标签 `Refresh`，可访问名称 `Refresh now`）。暂停只跳过自动刷新，已在进行的请求按原语义完成；恢复不立即请求，等下一个 5 秒周期；`Refresh now` 在没有进行中的请求时立即发一次 `GET /api/v1/dashboard`，暂停时也允许，不改变暂停状态和周期（REQ-dashboard-004）。页头不提供手动标记已查看控件；改为在离开页面或页面隐藏（例如 `pagehide`/`visibilitychange`）时把当前时间存入 `localStorage`，使用产品键 `devflow.dashboard.last-seen`（不带 prototype 前缀），Now 的 `Latest` 面板用该时刻标记更新的条目并分隔更早的条目（REQ-dashboard-057）。存储不可读、写入失败或值畸形时不抛错、不阻止刷新，回退到当前页面的内存时间。读取失败不覆盖已保存的时间。控件和存储只改本地状态，不产生额外请求。

- **验收**：页头吸顶，滚动到页面下方时 `#status`、`#refresh-toggle` 和 `#refresh-now` 仍在视口内；默认每 5 秒 GET，暂停后推进时间不再请求，进行中的请求继续完成，恢复不立即请求、下一个周期照常请求，暂停时和运行中点击 `Refresh now` 各只发一次 GET，已有请求进行中时点击不叠加，手动刷新仍按 10 秒超时失败；页面没有手动已查看按钮；离开或隐藏页面后 `localStorage` 写入 `devflow.dashboard.last-seen` 的时间，重新打开后 Now 的 `Latest` 标出比该时间晚的条目，并在第一条不晚于该时间的条目前显示 `Earlier than your last visit` 分隔；`localStorage` getter 或 `setItem` 抛错、值畸形时页面不报错并继续刷新，本次页面内仍可标记；`localStorage` 里只写入约定的两个产品键 `devflow.dashboard.last-seen` 和 `devflow.dashboard.locale`，不写其他键，也不写标题、问题、会话名等展示内容；点击控件和存储操作不发请求，账不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-046

`body` 第一个可聚焦元素必须是跳到主内容的链接 `Skip to content`，激活后焦点和滚动到 `main#content`，不触发请求；主页面只有页头第五个标签 `Replay` 是回放入口，项目导航不再为每个项目重复生成 `Replay` 链接，选定项目时 `Replay` 标签仍带 `project` 参数，回放页面页头的四个视图标签保持项目；只登记一个项目且地址未指定 `project` 时项目导航是该项目名的单项目标签；其余情况下登记项目不超过 4 个时是 `All projects` 和各项目链接，超过 4 个时改用含全部项目和每个项目的下拉框以节省宽度，页头放不下时折行（REQ-dashboard-033、REQ-dashboard-056）。所有可见控件必须能通过 Tab 到达并用 Enter 或 Space 操作，没有键盘陷阱，有清晰的 `:focus-visible` 轮廓；所有 `summary`、行首展开箭头、筛选按钮、切换控件和页头 EN/中文语言切换按钮有非空且可区分的可访问名称，伪元素箭头不进入名称；`aria-expanded`、`aria-controls`、`aria-pressed` 正确。页头读取状态和年龄文字不每秒重写 `aria-live` 区域，只在有意义的读取状态变化或错误时宣布；实现必须进行真实的键盘走查和屏幕阅读器走查，走查覆盖跳过链接、Tab 顺序、Enter/Space 操作、焦点轮廓、可访问名称、展开/筛选状态、图表键盘读数和状态宣布；图表的 `role`、名称、方向键、`Home`、`End`、`Escape` 和 `Data table` 可用；颜色不单独表达含义；每个任务进度条旁必须有与 `aria-label` 分解一致的可见文字明细（例如 `2 done · 1 ready to land · 1 in progress · 2 queued`，没有单元时为 `No units`），不只靠颜色表达；360/400/820/1100/1440 宽度无横向溢出，不新增移动端专有适配、断点、触控尺寸或移动端验收项。

- **验收**：按 Tab 首先聚焦跳转链接，获得焦点时清晰可见，按 Enter 后地址 hash 为 `#content`、焦点在 `main#content`，没有新请求；主页面只有一个名为 Replay 的链接，即页头第五个 `Replay` 标签，只登记一个项目且地址未指定 `project` 时项目导航是该项目名的单项目标签，其余情况下不超过 4 个项目时是 `All projects` 和各项目链接、超过 4 个时是下拉框，选定项目后 `Replay` 标签带 `project`，回放页页头的四个视图标签仍带同一项目；页头 EN/中文语言切换按钮可用键盘到达和操作；用真实键盘 Tab、Enter、Space 能到达并操作全部可见可交互控件，没有键盘陷阱，每个控件聚焦时计算出的轮廓不是 `none`；所有控件、摘要、筛选、语言切换和行首箭头的可访问名称非空且可区分，`aria-expanded`、`aria-controls`、`aria-pressed` 正确；页头读取状态和年龄文字不每秒重写 `aria-live`，只在状态变化或错误时宣布；图表可聚焦读数且 `Data table` 可用；颜色不单独表达；任务行和“Units without a task”行的可见文字明细与 `aria-label` 和分段一致，刷新后更新；完成一次真实键盘走查和一次屏幕阅读器走查并记录结果，确认跳过链接、Tab 顺序、Enter/Space、焦点、可访问名称、展开/筛选状态、图表读数和读取状态不每秒重复宣布都符合要求；360/400/820/1100/1440 宽度无横向溢出。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-dashboard-047

Now 视图顶部必须按顺序显示状态横幅和流转条。状态横幅按固定优先级判断关注项：

1. 没有结果的待定事项。
2. target 断枝或者失败，target 暂停，target 有失败的合并段。
3. 状态是 `Returned` 的单元，状态是 `Unboarded` 的单元。
4. 没有被 blocked、不在排队、停留时间达到平时用时 5 倍的单元。
5. 在排队的单元。
6. 没有收到遥测的会话。
7. 没有接收者的异常，有接收者但发现已满 24 小时的异常，搁置的变化。

单元在排队，当且仅当它的状态是 `Dispatched`、`Returned` 或 `Unboarded`，并且这个单元自己开着至少一条 `load`、`conflict` 或 `external` 等待记录；`answer` 等待不算，挂在它的工作项上的等待不算。在排队的单元不算耗时过长，也不计入第 4 项；在排队的单元在横幅里单列一项，标签是 `1 unit queued` 或 `N units queued`（中文“1 个单元在排队”“N 个单元在排队”），点击跳到 Now 的 Tasks 面板并聚焦；在排队的单元开着不止一种等待时，这一项的悬停提示按 `load`、`conflict`、`external` 写出各有几个。单元被依赖挡住不算关注项。每一类关注项只占一项，不随项目或 target 数量增加；target 类关注项在只有一个 target 时写出它的名字，多于一个时写数量。没有关注项时状态横幅只显示一行 `Nothing needs you`，后面写 In progress、In review、Ready to land 三列各有几个单元；有关注项时按上述次序每一类至多列出一项非零关注项，每项可点击或按键盘 Enter 跳到对应视图/面板并聚焦目标，不新增请求、不改项目参数、过滤条件、hash 或存储，不折叠其他内容；目标在其他视图时写入 `view` 参数并新增历史记录（可后退），同视图保持地址不变；target 类关注项跳到 Work 的 Board 布局并聚焦 `#trains`；来源数据缺失或畸形时省略对应项而不报错。首次成功渲染前横幅不显示假的 0。有待定事项时浏览器标签页标题前带待定事项条数，无待定事项时不带。流转条共 5 格：前四格是未结束单元在 Queued、In progress、In review、Ready to land 四列的计数，最后一格 `Landed today` 统计 `finished[]` 里落地的单元（`kind` 为单元、状态为 `Landed`），窗口与近 1 小时、近 8 小时同为以接口的 `now` 为终点的滚动窗口：大数字写近 24 小时的单元数，副注写近 1 小时和近 8 小时的单元数，标题不变，状态为 `Completed` 或 `Withdrawn` 的单元和已结束的任务不计。刷新成功后按新数据重算并保留焦点，失败回滚恢复旧横幅、流转条和焦点。Now 的列表按 REQ-dashboard-060 的条数规则分页。

- **验收**：无关注项时状态横幅显示 `Nothing needs you` 及 In progress、In review、Ready to land 计数，不显示等待、被挡或其他零项；有关注项时按待定事项、target 异常/暂停/失败合并段、Returned/Unboarded、未 blocked 且不在排队的 5 倍超时、在排队、未收到遥测、无接收者/满 24h/搁置变化的次序列出非零项，每一类只占一项，不随项目或 target 数量增加，target 类只有一个 target 时写名字、多于一个时写数量，被依赖挡住的单元不算关注项；`Dispatched`、`Returned` 或 `Unboarded` 的单元自己开着 `load`、`conflict` 或 `external` 等待时算在排队，在横幅里单列 `1 unit queued` 或 `N units queued`（中文“1 个单元在排队”“N 个单元在排队”），不算在 5 倍超时里，同样的单元没有这种等待时照旧按 5 倍超时计入，工作项上的等待和 `answer` 等待不使它算在排队，开着不止一种等待时这一项的悬停提示写出各种的个数；点击一项跳到对应视图/面板并聚焦，不新增请求，键盘 Enter 可用；target 类关注项（断枝、失败、暂停的 target 和失败合并段）打开 Work 的 Board 布局并聚焦 `#trains`，地址写 `view=work` 并新增历史记录；目标在其他视图时同样写入 `view` 参数，同视图保持地址不变；来源缺失或畸形时省略对应项且页面不报错；流转条五格计数与接口数据对应，`Landed today` 的大数字是近 24 小时落地的单元数，副注是近 1 小时和近 8 小时的单元数，落地时刻在 `now` 前 59 分钟的单元计入近 1 小时、近 8 小时和近 24 小时，61 分钟前的单元不计入近 1 小时、计入后两档，恰好 60 分钟前的单元计入近 1 小时，落地时刻晚于 `now` 的单元三档都不计，`ended_at` 解析不出时间的单元不计，没有落地的单元时三个数都写 0；有待定事项时浏览器标题带条数，无待定事项时不带；Now 列表按数据量大时的显示规则的首屏和每页条数显示；刷新重算并保持焦点，失败回滚恢复旧横幅和流转条。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-060。

### REQ-dashboard-048

Now 视图右栏的 Merge train 摘要和 Work 的 Board 布局上方的 Merge train 面板显示合并列车，全部项目视图按状态最差的项目在前逐项目分组（有失败合并段的项目优先，其次按 target 状态严重程度，同档保持接口 `projects[]` 顺序），`?project=` 视图只请求并显示选中的项目。每个项目内的 target 按状态严重程度排列；空闲 target（没有暂停/断枝/失败/运行状态，也没有未落地或失败合并段）折成一行，只写数量和名字；只有一个项目且 target 不超过 3 个时不折；多个项目时项目组先显示 3 个，其余按每页 5 个展开并在刷新和切换语言后保持展开页码（REQ-dashboard-060）；target 名超长时悬停显示完整名字。状态为 `paused` 或 `paused=true` 时写“Paused”，优先于 broken；`broken` 或 `broken=true` 时写“Broken”；`phase` 为 `failed`、`running`、`idle` 时分别写“Failed”“Running”“Idle”；`phase` 为 `unknown` 或其他值时写“Disconnected”。摘要和 Work 面板各自分页，互不影响。

Now 右栏的 Merge train 摘要在每个项目内每个非折叠 target 一行，依次显示 target 名、状态胶囊、`<open_segments> open, <failed_segments> failed` 和最近一次落地距今多久；队列计数两项为 0 也写明；最近一次落地取 report 的 `targets[].landed[]` 中该 target 最新的有效 `landed_at`，写 `Last landed: {value}`（中文“最近落地：{value}”），完整本地时刻在 `title`，report 窗口（`observe.report-window`，缺省 24 小时）内没有落地时写“—”。摘要同一项目内 target 的排列、空闲 target 的折叠、项目组的次序和项目名显示与 Work 面板相同；多个项目时摘要的项目组先显示 3 个，其余按每页 5 个展开，展开页码在刷新和切换语言后保持。摘要只读取 fleet 和 report，不请求 TrainView；不显示队列明细、TrainView 详情和 Recent landings；report 的 `errors[]` 每个失败 target 写 `<target>: recent landings unavailable`，fleet 失败写 `Train status unavailable: <错误文本>`，report 失败写 `Recent landings unavailable: <错误文本>`，有旧内容时保留旧内容并显示 stale（REQ-dashboard-051）。摘要 aside 的 `Details` 链接打开 Work 的 Board 布局并把焦点和滚动移到 Merge train 面板，像其他视图链接一样写入浏览器历史（地址写 `view=work`、不带 `layout`，带 `project` 时保留 `project`）。fleet 没有 target 时摘要写“No trains configured.”；没有项目时摘要写“No projects registered.”且不发 observe 请求，未知项目隐藏各面板且不发 observe 请求；observe 缺省启用，显式关闭按 REQ-dashboard-052 显示安全不可用。摘要的 stale 说明只看 fleet 和 report 这两路是否失败，Work 面板的 target 详情失败不让摘要显示 stale；状态横幅的合并列车关注项指向 Work 的 Board 布局并聚焦 Merge train 面板。

Work 的 Board 布局上方的 Merge train 面板为整宽面板，每个 target 行显示 target 名、状态、队列、来源、head 和 observed_at：队列写 `<open_segments> open, <failed_segments> failed`；source 非空时显示 `Source: <source>`；head 写完整文本，空时写“—”；observed_at 主显相对时长，完整本地时刻在 `title` 和明细中（REQ-dashboard-029），空时写“—”。项目之间和同名 target 之间互不影响，target 的展开键为 `train:<project>:<target>`；Plan 布局不显示 Merge train 面板。面板底部的 `Recent landings` 默认收起，用 `<details>`/`<summary>` 实现，展开键为 `trains:recent-landings`，展开状态在刷新和切换语言后保持；`summary` 写标题 `Recent landings` 和超过 5 条时的 `<N> in the report window`，点开之后显示最近落地列表或空状态。

- **验收**：打开 `/` 时 Now 右栏有 Merge train 摘要，每个 target 一行显示 target 名、状态、`N open, M failed` 和最近一次落地距今多久，没有队列明细、TrainView 详情和 Recent landings，过程中不请求 TrainView；摘要的空闲 target 折成一行只写数量和名字，单项目且 target 不超过 3 个时不折，多个项目时项目组先显示 3 个、每次再显示 5 个，刷新和切换语言后展开页码保持；最近一次落地取 report 的 `landed[]` 最新有效 `landed_at`，report 窗口内没有落地时写“—”，完整本地时刻在悬停提示中；report 的失败 target 写 `<target>: recent landings unavailable`，fleet 失败写 `Train status unavailable: <错误文本>`，report 失败写 `Recent landings unavailable: <错误文本>`，有旧内容时显示 stale，Work 面板的 target 详情失败不让摘要显示 stale；点 `Details` 后地址为 `./?view=work`（带 `project` 时保留项目），浏览器历史新增一条，显示 Work 的 Board 布局，焦点和滚动在 Work 的 `#trains` 上；状态横幅的合并列车关注项点击后同样打开 Work 的 Board 布局并聚焦 `#trains`；Paused、Broken、Failed、Running、Idle、Disconnected 文案正确，paused 与 broken 同时为真时显示 Paused；`open_segments` 与 `failed_segments` 为 0 和非零时都按 `<n> open, <m> failed` 显示；target 名超长时有完整悬停提示；空的 fleet 显示“No trains configured.”，无项目和未知项目不发 observe 请求且显示对应空状态或提示；显式关闭 observe 时按 REQ-dashboard-052 显示安全不可用状态。打开 `/?view=work` 时 Board 布局上方有整宽的 Merge train 面板、下方是 Board，地址不写 `layout`；Plan 布局不显示 Merge train 面板；全部项目视图下两个项目的 target 按项目分组显示，状态最差的项目排在前面，同名 target 的状态、展开状态和详情键各自独立；单项目地址只请求和显示该项目；多个项目时面板的项目组也先显示 3 个、每次再显示 5 个，刷新和切换语言后展开页码保持；面板的 target 行显示队列、来源、head 和 observed_at，head 完整显示，空 head、空时间和空 target 名显示“—”，observed_at 显示相对时长，悬停或明细显示浏览器本地 `YYYY-MM-DD HH:MM:SS UTC±HH:MM`；单个 target 的 `phase` 为 `unknown` 时该项显示 Disconnected 且其他 target 照常显示；摘要和面板各自分页，互不影响；Work 面板底部的 Recent landings 默认收起，展开前不显示列表行，`summary` 显示标题 `Recent landings` 和超过 5 条时的 `<N> in the report window` 且 `aria-expanded` 为 `false`，点开后显示最近落地列表和 `PR #<N>` 链接，刷新和切换语言后保持展开，没有落地时点开显示“No recent landings.”；不新增请求或字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-049

Work 的 Merge train 面板（位于 Work 的 Board 布局、Board 面板上方）必须显示 recent landings：数据取自各可见项目的 `GET /api/v1/observe/report?project=<encoded>` 的 `targets[].landed[]`，跨项目汇总所有可见项目的落地后按 `landed_at` 从新到旧排序，跨项目合计最多显示 5 条，时刻缺失或无效的排在最后；每条依次显示标签（空时“—”；`tag` 逐字为 `#<正整数>` 时显示为该项目的 issue 链接，单项目写 `#N`、多项目写 `repo#N`，新页打开且带 `rel="noopener"`）、项目（多项目视图时）与 target、检查请求或合并段（落地有检查请求时显示指向该项目检查请求的 PR 链接 `PR #<check_pr>`，新页打开且带 `rel="noopener"`；没有时显示“合并段 <segment_id>”，英文界面写 `segment <segment_id>`，不写裸 `#N`，编号为空时“—”）、落地相对时间（完整时刻在 `title` 或明细中，空或无效时“—”）和按当前语言显示的时长，不写逐项标签和冒号，也不写括号里的总秒数，例如中文 `9 分钟`、英文 `1m 30s`。没有落地时显示“No recent landings.”；report 的 `errors[]` 每个失败 target 显示 `<target>: recent landings unavailable`（target 为空时写“unknown target”），不影响其他 target 的落地；report 整体失败时保留上次成功内容并显示 stale 与错误说明（REQ-dashboard-051）。面板不传 `since` 或 `target`，使用服务端默认 report 窗口。

- **验收**：在 `/?view=work` 的 Board 布局上方打开 Merge train 面板，多个项目/多个 target 的落地跨项目合并后按 `landed_at` 从新到旧排列并合计截取前 5 条，超过 5 条的不显示；多项目视图每条标明项目，每条显示 tag（空 tag 写“—”；`#41` 显示为指向该项目 issue 41 的链接，其他 tag 照原文）、target、检查请求或合并段（`check_pr` 为 101 的落地显示指向该项目 pull 101 的链接，在新页打开且带 `rel="noopener"`；`check_pr` 为 null 的显示中文“合并段 67”，英文 `segment 67`，不写裸 `#67`）、落地相对时间和按当前语言显示的时长，落地时刻主显相对时间且完整本地时刻在悬停或明细中；没有落地时显示“No recent landings.”；report 部分 target 失败时显示对应备注且其他落地仍显示；report 请求失败、超时、404 或 schema 不匹配时保留上次落地并显示 stale 与对应错误；report 的 `total`、`voided`、`breakages`、`performance` 和 `has_more` 不展开。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-051。

### REQ-dashboard-050

TrainView 只在 Work 的 Board 布局显示时请求，Now 的 Merge train 摘要不请求 TrainView。在 Work 的 Board 布局下，有 `open_segments>0` 或 `failed_segments>0` 的 target，每轮刷新都请求 `GET /api/v1/observe/trains/<target~encoded>?project=<encoded>` 并直接显示队列；其他 target 不主动取 TrainView，展开 target 时再按需请求详情；刷新时已经展开或已有的详情按既有语义重新请求（已展开的 target 一起重新请求）。切换到 Work 的 Board 布局（包括切换视图、切换布局和浏览器前进后退）时，立即为当前可见项目中 busy、已展开或已有详情的 target 发出请求，不等下一轮刷新；这是切换视图或布局唯一会发的请求，不另发 fleet 或 report；离开 Board 布局时进行中的请求不中止，应答照常保留。target 中的 `/` 替换为 `~`，路径段和 project 分别编码。一个 target 排队的合并段先显示失败的全部和队首 3 个（多个项目时队首 1 个），其余按每页 10 个展开并在刷新和切换语言后保持展开页码（REQ-dashboard-060）。队列和详情显示 TrainView 的字段：状态胶囊、`Head`、`Next base`、`Observed`、paused 的 `since` 和 `reason`、breakage 的 `since`、`last_passed` 和 `failing`、`Queued segments` 的 `Position`、`Segment ID`、`Kind`、`State`、`Phase`、`Tag`、`PR`、`Requested by`、`Age`、blocker 的 `reason` 和 `detail`、`failure` 的失败检查、失败测试、尝试次数和改动文件数、`Resources` 的 `Pool`、`Kind`、`Online`、`Busy`、`Pending`、`In progress`、`Max concurrent jobs`（为空时写“unlimited”）和 `Available`（为空时写“—”）；队列里直接显示合并段标签、检查请求号、状态、已排多久、提交会话、阻塞说明和失败摘要：标签逐字为 `#<正整数>` 时，标签位置显示该项目的 issue 链接（单项目写 `#N`，多项目写 `repo#N`）；TrainView 的 `check_pr` 非空时，紧接着显示 `PR #<check_pr>` 链接，为 null 时不显示 PR 链接也不写占位；两个链接都在新页打开且带 `rel="noopener"`，PR 地址由页面按项目名拼出，项目名不是 `owner/repo` 时只显示文字；阻塞原因为 `predecessor_not_landed` 且 `blocker.detail` 是正整数字符串时，阻塞说明写“等 {前序段} 落地”（`Waiting for {segment} to land`），前序段是同一 TrainView 里编号为 `detail` 的合并段，`{segment}` 依次取它的 issue 链接、`PR #<check_pr>` 链接，都没有或找不到前序段时写“合并段 66”（`segment 66`）；其他原因以及不是正整数字符串的 `detail`，`blocker.detail` 是字符串时照原样显示，其余形状写通用兜底文字；详情的断枝 `Failing` 项，`failing` 是检查对象数组时显示检查名和失败测试（空数组写“—”），其余形状写通用兜底文字；任何值都不显示成 JSON 文本。失败摘要按 `failure` 的结构写失败检查名和第一条失败测试名，多于一条失败测试时注明还有多少条，`attempts` 大于 1 时注明第几次尝试；`failure` 是字符串时照原样显示，结构不认识时显示通用的失败文字；摘要过长时截短，完整摘要放在悬停提示中。详情的 `Queued segments` 每条在 `Tag` 之后有 `PR` 一项，值是 PR 链接，为 null 时写“—”，`Tag` 逐字为 `#<正整数>` 时值是该项目的 issue 链接，blocker 一行在前序原因时“详情”位置写同一个短语；`failure` 非空时详情字段表列出 `Failed checks`、`Attempts` 和 `Changed files`：`Failed checks` 按 `checks[]` 每个失败检查一项，写检查名，`log_url` 或 `target_url` 是 http(s) 地址时做成在新页打开、带 `rel="noopener"` 的链接，后面列失败测试名；`Attempts` 取 `attempts`；`Changed files` 取 `diff_file_count`，不列 `diff_files` 的文件清单。空值显示“—”，字符串和数字原样作为文字插入，对象和数组写成通用兜底文字，不显示成 JSON 文本；没有 segment 显示“No queued segments.”，没有 resource 显示“No resource status.”；加载中显示“Loading train details...”，失败显示 `Train details unavailable: <错误文本>`，404 显示 `Train details unavailable: Trains data unavailable.`。展开状态、焦点和窗口滚动位置在刷新后保持；单个 target 的详情失败不影响其他 target 的详情；观察失败按 REQ-dashboard-051 保留上次成功内容并显示 stale。

- **验收**：在 Now 的 Merge train 摘要中不请求 TrainView；进入 Work 的 Board 布局后立即为未落地或失败合并段、已展开或已有详情的 target 请求 TrainView，不等下一轮刷新，且不另发 fleet 或 report；在 Work 的 Board 布局下，有未落地或失败合并段的 target 每轮刷新都请求 TrainView 并直接显示队列，其他 target 不主动请求；展开 target 才请求对应详情，路径中的 `/` 编码为 `~`、项目显式编码，请求是 GET 且带 observe 的 Accept 头；刷新时已展开的详情重新请求，展开状态、焦点和窗口滚动位置保持；离开 Board 布局后已发出的请求照常完成并保留结果；一个 target 排队的合并段先显示失败的全部和队首 3 个（多项目时队首 1 个），其余每次再显示 10 个，刷新和切换语言后展开页码保持；详情显示 TrainView 字段（含 `Next base`、暂停和断枝明细、segment 的 `Position`/`Segment ID`/`Kind`/`Phase`、`Resources` 各字段与 `unlimited`、“—”空值），空 segment 和 resource 分别显示“No queued segments.”和“No resource status.”；失败合并段的队列行显示失败检查名和第一条失败测试名（多于一条时注明剩余条数，摘要过长时在悬停提示给出完整摘要），详情字段表列出失败检查（有 http(s) 的日志或目标地址时是在新页打开、带 `rel="noopener"` 的链接）、尝试次数和改动文件数，不列改动文件清单；`blocker.detail` 不是正整数字符串时，是字符串照原样显示，其余形状写通用兜底文字；断枝 `failing` 是检查对象数组时显示检查名和失败测试，其余形状写通用兜底文字；`blocker.detail`、`failure` 和断枝 `failing` 的对象或数组不按字段展开，结构不认识的写通用兜底文字，页面文字里不出现 JSON 片段；队列里 `tag` 为 `#41`、`check_pr` 为 101 的合并段显示指向该项目 issue 41 和 pull 101 的两个链接，都在新页打开且带 `rel="noopener"`；`check_pr` 为 null 的合并段没有 PR 链接；`tag` 不是 `#N` 的合并段照原文显示标签、没有 issue 链接；详情的 `Queued segments` 每条有 `PR` 一项，值是 PR 链接，null 时写“—”，`tag` 为 `#41` 时 `Tag` 的值是指向该项目 issue 41 的链接；前序段 `tag` 为 `#41`、`check_pr` 为 107 或两样都没有的三个等待段，阻塞说明依次写“等 #41 落地”（链接指向 issue 41）、“等 PR #107 落地”（链接指向 pull 107）、“等合并段 66 落地”，`detail` 指向不存在的合并段时同样写“等合并段 99 落地”，原因为 `resources` 的合并段照旧显示原文，展开详情的 blocker 一行在“详情”位置写同一个短语；加载中、成功、失败、404 和 schema 不匹配状态分别显示约定文案；收起或打开一个 target 不影响其他 target 或已加载详情；失败时保留上次成功内容并显示 stale；展开详情不发送写请求，不修改地址或存储；详情键为 `train:<project>:<target>`，同名 target 在不同项目下互不影响。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-051

Merge train 摘要和面板必须按项目和数据类型独立处理 observe 请求失败，不阻断其他面板和页头：请求只发 `GET`，`cache: "no-store"`，只设置 `Accept: application/vnd.devflow.observe+json; version=1` 请求头，10 秒超时，不带 Cookie、Authorization 或自定义会话头；响应状态不是 200 时只把 `urn:devflow:` 开头的 problem `type` 和 `detail` 作为安全文字显示，否则写 `Observe request failed (HTTP <状态码>)`；JSON 无法解析或 `schema` 不是 `devflow.observe.fleet/v1`、`devflow.observe.report/v1`、`devflow.observe.train/v1` 时写“Unexpected observe response”，不按错误结构渲染；网络失败写“Request failed”，超时写“Request timed out”。fleet 失败显示 `Train status unavailable: <错误文本>`，report 失败显示 `Recent landings unavailable: <错误文本>`，target 详情失败显示 `Train details unavailable: <错误文本>`，三者互不隐藏。任一请求失败时保留上一次成功的内容，并显示 `Stale data, last updated <浏览器本地时间>` 与安全错误文本，恢复成功后清除错误和 stale；Now 摘要的 stale 只由 fleet 和 report 的失败决定，Work 面板的 stale 还包括 target 详情的失败；空数据按空状态显示，不当作错误或伪造数据。请求进行中不开始新的一轮 observe 请求；Merge train 的请求和失败不改变其他面板、页头 `#status` 和 `/api/v1/dashboard` 的刷新周期。显式关闭 observe 时的 404 视为安全不可用，按 REQ-dashboard-052 处理，不当作错误结构渲染。

- **验收**：fleet 返回 502 而 report 成功时显示 fleet 错误和 report 落地，且保留上次 fleet 内容并显示 stale；report 返回 502、超时、404 或 schema 不匹配时显示对应错误并保留上次落地和当前 target；fleet 返回错误 schema 或畸形 JSON 时不渲染错误结构并保留上次有效 target；target 详情失败不影响其他 target，也不使 Now 摘要显示 stale；超时在 10 秒后中止请求，进行中的 observe 请求不会因 dashboard 刷新而重复发起；所有 observe 请求都是 GET、no-store、只设置 Accept 请求头且无 Cookie/Authorization，错误文本包含 problem 的 `urn:devflow:` type 和 detail；保留内容时显示带本地时间的 stale 文案，恢复后 stale 和错误消失；空 fleet 时摘要和面板显示“No trains configured.”，Work 面板的空 report 显示“No recent landings.”、Now 摘要行写“—”，且不显示 stale 或错误；失败时其他面板、页头状态和 dashboard 刷新不变。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-052

observe 缺省启用、显式关闭：加载配置时 `observe.enabled` 缺省 `true`（省略或空段落视为启用），显式 `observe.enabled: false` 才关闭；观察面启用要求 train 启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按 `config-error` 拒绝启动，不自动关闭 observe。`observe.metrics` 缺省仍为 `false`，只在观察面有效启用时可开启。缺省部署装配 observe 模块并注册 `/api/v1/observe/*` 路由，Now 的 Merge train 摘要默认按项目读取 fleet 和 report，Work 的 Board 布局上方的 Merge train 面板默认按项目读取并显示 fleet、report 与按需详情；显式关闭 observe 时全部 observe 路径返回 404。Merge train 摘要和面板必须把这种 404 当作预期的不可用状态：没有旧内容且项目和面板都不可用时显示“Trains data unavailable.”，只有 fleet 或 report 返回 404 时分别显示 `Train status unavailable: Trains data unavailable.` 或 `Recent landings unavailable: Trains data unavailable.`，另一侧成功的数据照常显示；有旧内容时保留旧内容并显示 stale 和不可用说明。显式关闭状态不得显示 `Unexpected observe response`、`HTTP 404`、`urn:devflow` 或“Request failed”等内部错误，不写控制台错误，不伪造 0 或空数据，不影响其他面板、页头 `#status`、`/api/v1/dashboard`、`/api/v1/replay`、CSP、`Host` 检查和无登录只读模型。Merge train 摘要和面板由浏览器同源直接调用 observe 的只读 HTTP API，不新增 dashboard 的 Go 服务端接口或字段；不改变 `GET /api/v1/dashboard` 和 `GET /api/v1/replay` 的字段、计算和路由，不新增 train 字段；dashboard Go 模块不依赖 observe，不改变架构的模块依赖图。observe 客户端模块加载失败时同样显示“Trains data unavailable.”，其他面板继续工作，下一次成功的 dashboard 刷新再重试。

- **验收**：缺省配置（不写或省略 `train.enabled` 与 `observe.enabled`）下四个 `/api/v1/observe/*` JSON 路由返回 200 数据，页面打开后 Now 的 Merge train 摘要按项目显示 fleet 的 target 行和每行的最近落地、不请求 TrainView，`/?view=work` 的 Board 布局上方 Merge train 面板按项目显示 fleet 与 recent landings 并可展开 target 详情，`/api/v1/observe/metrics` 返回 404（`observe.metrics` 缺省 false）；显式设置 `observe.enabled: false`（train 可保持缺省启用）时所有 `/api/v1/observe/*` 路径返回 404，Now 的 Merge train 摘要和 Work 的 Merge train 面板显示“Trains data unavailable.”且不包含 `Unexpected observe response`、`HTTP 404`、`urn:devflow` 或“Request failed”，控制台无错误，其他面板内容和 `Updated` 状态正常，在 Now 视图中 5 秒后仍按周期只发一次 `/api/v1/dashboard` 加该项目的 observe fleet 和 report 请求（不请求 TrainView）；fleet 成功而 report 返回 404 时显示 `Recent landings unavailable: Trains data unavailable.` 且 target 照常显示，反之亦然；有旧内容后全部 404 时旧内容保留并显示 stale 和不可用说明；开启或关闭 observe 时 `/api/v1/dashboard` 和 `/api/v1/replay` 的响应字段和路由相同，没有 train 字段；页面只加载嵌入的现有文件，不引入外部资源、内联脚本或写操作；observe 客户端模块加载失败时显示不可用状态、其他面板正常并在下一次 dashboard 刷新重试；无项目和未知项目不发 observe 请求。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-053

Now 的 Sessions 面板每张会话卡片在字段存在时必须显示 `last_queried_at`（最近一次查询通知的时间，从未查询时写“Never”）和 `wake`（唤醒状态，只能是 `subscription`、`peers`、`ineffective`、`none` 之一）。这两个字段由数据接口提供，页面按可选字段处理：存在时按既有字段和文案显示，缺失时省略对应元素且不报错、不阻塞其他会话字段和内容。唤醒状态规则：会话有[有效的订阅](../../glossary.md)的为 `subscription`。没有有效的订阅的会话，服务启用 peers（[REF-peers](../../references.md)）时，会话的 peers 地址有效、服务已经登记到 peers、peers 唤醒没有判为失效的为 `peers`；地址有效，而服务没有登记到 peers 或者 peers 唤醒判为失效的为 `ineffective`；其余的为 `none`；服务没有启用 peers 时，没有有效订阅的会话不论有没有保存 peers 地址，都为 `none`（有有效订阅的仍为 `subscription`）。为 `none` 的会话没有[唤醒通道](../../glossary.md)。最近一次查询通知的时间只由这个会话自己查询通知的调用决定；一次查询没有取完发给它的新通知时，显示的时间只到这次取到的最后一条通知保存的时刻；显示的时间不得变早。

- **验收**：字段存在时，engineer-1 2 分钟之前查询过通知，它的卡片按浏览器本地时间显示这次查询的时间（完整时刻规则见相对时长和完整本地时刻规则）；engineer-2 积压了 150 条新通知，查询一次只取到其中一部分，卡片显示的是这次取到的最后一条通知保存的时刻，不是这次查询的时刻，它再查询一次取完之后，卡片显示这次查询的时间；登记之后从未查询过通知的会话显示“Never”；下面判断唤醒状态的会话，除 engineer-3 外都没有有效的订阅：没有 peers 地址的会话，以及地址已经失效的会话，显示 `Wake: none`；地址有效、服务已登记到 peers、唤醒没有判为失效的会话显示 `Wake: peers`；同样的会话在服务与 peers 断开、还没有重新登记时显示 `Wake: ineffective`，重新登记之后回到 `Wake: peers`；向它发送唤醒出错而地址没有判为失效之后，或者唤醒发出之后到了服务确认送达的期限仍没有带着唤醒编号的查询，显示 `Wake: ineffective`，之后它收到下一条唤醒、在确认送达的期限之内带着这条唤醒的编号查询一次，回到 `Wake: peers`；服务关闭 peers 之后重新启动，保存过 peers 地址、查询过一次通知的会话显示那次查询的时间和 `Wake: none`；engineer-3 打开了有效的订阅，显示 `Wake: subscription`，没有 peers 地址时也一样；它的订阅判为失效或全部关闭之后，按 peers 的情况显示 `Wake: peers`、`Wake: ineffective` 或 `Wake: none`；只选一个项目时最近查询的时间和唤醒状态不变；字段缺失时卡片仍显示其他字段，不出现空标签、错误或阻塞，页面和刷新正常。
- **状态**：已实现
- **端到端测试**：未实现（真实浏览器端到端验收待完成）

本验收交叉引用：REQ-dashboard-029。

### REQ-dashboard-055

Audit 视图的 Agent anomalies 面板在字段存在时必须显示通知处理器[搁置](../../glossary.md)的、认不出所属项目的变化（`shelved_changes[]`）：每条变化占一行，写明来源、序号、失败次数、最近一次的错误和最近一次失败的时间，最多列 10 条，其余只写条数；用指针或键盘点开一行后，展开的明细列出来源、序号、失败次数、最近一次的错误、首次失败时间和最近一次失败时间；它们不属于任何项目，全部项目视图和单项目视图都显示；错误文字作为文本插入，不查消息目录翻译。该字段由数据接口提供，页面按可选字段处理：存在时按上述字段和文案显示，缺失时省略这一部分且不报错、不阻塞其他异常和收敛内容。

- **验收**：字段存在时，一条认不出所属项目的变化连续处理失败而被搁置后，Audit 的 Agent anomalies 面板用一行显示它的来源、序号、失败次数、最近一次的错误和最近一次失败的完整本地时刻，点开这一行后明细显示首次和最近一次失败时间（按浏览器本地时间，悬停为完整本地时刻），只选一个项目时也能看到；超过 10 条时只列前 10 条并写明其余条数；错误文字里的 HTML 标签按原文显示；重试成功之后刷新页面，它不再显示；没有这样的变化时不显示这一部分；字段缺失时整个搁置变化部分省略，其他异常、收敛汇总和页面刷新不受影响。
- **状态**：已实现（Audit 视图按可选字段显示）
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（真实服务缺失 `shelved_changes` 时无报错）、`internal/dashboard/redesign_audit_test.go` `TestRedesignAuditAnomalies`、`TestRedesignAuditState`（搁置变化存在和缺失输入）

### REQ-dashboard-056

Dashboard 页头在宽度够时只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行；悬停提示和读屏软件给出读取状态的完整文字，读屏软件不念读取状态文字前的状态圆点。页头包含项目切换（只登记一个项目且地址未指定 `project` 时显示该项目名的单项目标签；登记多个项目或已选定项目时，登记项目不超过 4 个用链接形式列出 `All projects` 和各项目，超过 4 个时改为下拉框以节省宽度，仍含全部项目和每个项目，选后保留当前视图）、四个视图标签（Now、Work、Audit、Stats）、第五个 `Replay` 标签（指向 `/replay/` 并随选定项目带 `project` 参数，是唯一回放入口，取消页头旧的每项目回放链接）、读取状态、暂停/恢复自动刷新、手动刷新和位于右侧的语言切换（EN/中文，REQ-dashboard-059）和主题切换（REQ-dashboard-065）；地址参数 `view` 省略或 `view=now` 为 Now（默认）、`view=work` 为 Work、`view=audit` 为 Audit、`view=stats` 为 Stats，Work 的 `layout` 省略或 `layout=board` 为 Board、`layout=plan` 为 Plan，`project` 参数含义不变；未知 `view`/`layout` 回退默认值。视图切换和项目切换使用浏览器历史（`pushState`/`popstate`），浏览器前进和后退回到对应视图，刷新和书签保持视图；切换视图不重新请求 `/api/v1/dashboard`。有待定事项时浏览器标签标题带待定事项条数；`body` 第一个可聚焦元素是 `Skip to content` 跳过链接。页面不包含演示专用件：`server.py`、`web/sample.js`、`web/stress.js`、`?data=sample`、`?data=stress`、`/prototype-config.json`、原型状态栏的主题/数据源开关、`#proto-bar`、`devflow.prototype.*` 存储键和演示的硬编码 Playwright 路径不进入产品。四视图页面在根路径 `/`（带 `view`、`layout`、`project` 参数）提供，没有别的入口；Replay 标签指向 `/replay/`，共享颜色 token、基础样式、语言资源和组件放在中性位置，主页面和回放页面共用。

- **验收**：宽度够时页头只有一行，放不下时先把项目链接换成下拉框，仍放不下再折成多行，页面不横向溢出；读取状态的悬停提示和 `role="status"` 区域是完整文字；页头包含项目切换、Now/Work/Audit/Stats 四个视图标签、第五个 Replay 标签、读取状态、暂停/恢复、手动刷新和 EN/中文语言切换；只登记一个项目且地址未指定 `project` 时项目切换为该项目名的单项目标签，不显示 `All projects`，否则登记项目不超过 4 个时为 `All projects` 和各项目链接，超过 4 个时为含全部项目和每个项目的下拉框，选择后保留当前视图且页头不横向溢出；打开 `/` 或 `/?view=now` 显示 Now；`view=work` 显示 Work，`layout=plan` 显示 Plan 并写入地址，未知 `view`/`layout` 回退默认值；切换视图或项目写入历史，浏览器后退和前进切换视图，刷新和书签保持视图，切换视图不重新请求 `/api/v1/dashboard`；有待定事项时浏览器标签标题带条数，无时不带；`body` 首个可聚焦元素是跳过链接并跳到 `main#content`；Replay 标签为 `/replay/` 并带选中项目的 `project`；页面没有原型专用文件、开关、`#proto-bar` 或 `devflow.prototype.*` 存储键。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_now_test.go` `TestRedesignNowPage`（真实服务上打开 `/`，读取状态为正常，浏览器标签标题带待定事项条数并随刷新更新）、`internal/testkit/l2/dashboard/redesign_audit_test.go` `TestPageRedesignAudit`（`/?view=audit` 的 Audit 标签带 `aria-current="page"`）

### REQ-dashboard-057

Now 视图（默认视图）从上到下必须依次为状态横幅、仅在存在待定事项时出现的 Needs you（REQ-dashboard-006）、五格流转条（REQ-dashboard-047），下方分左右两栏：左栏 `In flight`、`Tasks`（含 `Units without a task`，REQ-dashboard-008、REQ-dashboard-009）和 `Up next`，右栏依次为 `Merge train` 摘要、`Agent anomalies` 简表、`Latest` 和 `Sessions`，窄屏分为一列时先左栏后右栏，`Sessions` 在最后。Needs you 按等待最久的前 3 个全文展开、其余每个一行可展开，每页 10 项（REQ-dashboard-006）。`In flight` 列出不在 Queued 列的未结束单元，需要留意的单元（`Returned`、`Unboarded` 和不在排队且达到 5 倍平时用时的超长单元）排在前面，首屏 15 个、每页 25 个展开；每行写 issue、标题、状态、会话和停留时间（有平时用时则带量表，REQ-dashboard-010、REQ-dashboard-020）；`Up next` 列出 Queued 列的未结束单元，按依赖步数分成三组：没有阻塞的（`Dependencies met`，0 步）、差一步的（`Next`，1 步）和更靠后的（`Later`，≥2 步）；`Dependencies met` 和 `Next` 各首屏 8 个、每页 20 个，`Later` 默认收起、展开后首屏 20 个、每页 20 个（REQ-dashboard-060）。`Dependencies met` 组的行里，依赖已满足且不在排队的单元显示 `ready to start` 标签，在排队的单元在原来写 `ready to start` 的位置写它的等待文字（例如 `Waiting for machine load`），不写 `ready to start`；Tasks 展开的任务单元行同样对在排队的单元写等待文字，不写 `ready to start`，也不标 `5× usual`。依赖步数由页面从 `blocked[].item` 计算，不解析说明文字：不在 Queued 列的单元和没有阻塞的单元是 0 步；Queued 列里有阻塞的单元，步数是它依赖的未结束单元里最大的步数加 1；接口只给未满足的依赖，所以步数只反映还没满足的部分；单元行上的 `unblocks N` 是直接依赖它的未结束单元数。阻塞目标用 `blocked[].item` 的链接和标题，`item` 为空才用文字（REQ-dashboard-011）；等待记录按 REQ-dashboard-020 显示。`Sessions` 列出全部会话，需要关注的排在前面，运行中的首屏 6 个、每页 12 个，离线的单列一组并默认收起，卡片里不属于任何条目的等待最多写 3 条（REQ-dashboard-016、REQ-dashboard-021、REQ-dashboard-022）；`Merge train` 摘要按 REQ-dashboard-048 显示，项目组按状态最差的项目在前，每个 target 一行写状态、`N open, M failed` 和最近一次落地，不显示队列、TrainView 详情和 Recent landings；`Agent anomalies` 简表面板始终显示，按项目、种类和接收者的分组摘要列出当前异常（没有当前异常时写 `No active anomalies.`），先显示 6 个分组，其余链接到 Audit 的 Agent anomalies，异常分组没有接收者和超过一天的在前；有 7 天汇总时附上 `Last 7 days: <raised> raised · <cleared> cleared · <dismissed> dismissed · <recurring> recurring`（无论当前异常是否为空），不展开完整收敛和卡片明细。`Latest` 由五种时刻拼成：未结束单元的 `status_at`、`finished[].ended_at`、用户决策和 Agent 决策的 `at`、待定事项的 `raised_at`、异常的 `since`，取最近 12 条，按时间从新到旧；上次离开页面的时刻存在 `localStorage`（产品键，REQ-dashboard-045），晚于该时刻的条目标为新（fresh），在第一条不晚于该时刻的条目前显示 `Earlier than your last visit` 分隔（其前已有更新条目时），不使用手动已查看控件。所有时间按 REQ-dashboard-029 显示，页面生成的文字按 REQ-dashboard-059 切换语言；空数据按各面板空状态显示，不伪造数据。

- **验收**：打开 `/`（`view` 省略或 `view=now`）显示 Now；从上到下依次是状态横幅、仅存在待定事项时的 Needs you、五格流转条，然后才是左右两栏；无关注项时状态横幅为 `Nothing needs you` 加三阶段计数，有关注项时按优先级列出并跳转，每一类只占一项；无待定事项不显示 Needs you，有时在顶部显示，最久等待的 3 个全文展开、其余每个一行可展开并按每页 10 个分页；流转条五格正确，`Landed today` 的大数字是近 24 小时的单元数、副注是近 1 小时和近 8 小时的单元数；左栏 `In flight` 只列非 Queued 未结束单元并含停留时间和量表，需要留意的单元在前，首屏 15 个、每页 25 个；`Tasks` 常驻并含 `Units without a task`，首屏 6 个、每页 10 个；`Up next` 把 Queued 单元按 0 步、1 步、≥2 步分成 `Dependencies met`、`Next`、`Later` 三组且步数按 `blocked[].item` 计算、不解析文字，`Dependencies met` 和 `Next` 各首屏 8 个、每页 20 个，`Later` 默认收起、展开后首屏 20 个、每页 20 个，`unblocks N` 正确；排队的单元在 `Up next` 的 `Dependencies met` 组和 Tasks 展开的单元行里写它的等待文字（例如 `Waiting for machine load`）而不是 `ready to start`，不标 `5× usual`，没有这种等待记录的单元照旧写 `ready to start`；等待和 blocked 明细正确；右栏依次是 `Merge train` 摘要、`Agent anomalies` 简表、`Latest` 和 `Sessions`，`Sessions` 全部列出并需要关注在前，运行中的首屏 6 个、每页 12 个，离线的单列一组并默认收起；`Merge train` 摘要每个 target 一行显示状态、`N open, M failed` 和最近一次落地，空闲 target 折叠，状态最差的项目在前，不显示队列、TrainView 详情和 Recent landings，点 `Details` 打开 Work 的 Board 布局并聚焦 Merge train 面板；`Agent anomalies` 简表始终显示，空时写 `No active anomalies.`，有当前异常时按分组摘要显示并先显示 6 个分组，其余链接到 Audit；有 7 天汇总时无论当前异常是否为空都附 `Last 7 days` 汇总，可跳到 Audit；`Latest` 合并五类时刻取最近 12 条并从新到旧，比上次离开时间晚的条目标新，第一条不晚于上次离开时间的条目前有 `Earlier than your last visit` 分隔；左栏与右栏各列表按数据量大时的显示规则的首屏和每页条数分页，展开页码在刷新和切换语言后保持；各面板空状态正确，时间显示符合相对时长和完整本地时刻规则，页面文字按界面语言切换规则切换语言；刷新只更新变化面板并保持状态和焦点。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/dashboard/redesign_now_test.go` `TestRedesignNowPage`（真实服务上打开 `/`，核对 Now 各面板显示服务数据，刷新后显示新数据）

本验收交叉引用：REQ-dashboard-047、REQ-dashboard-006、REQ-dashboard-060、REQ-dashboard-029、REQ-dashboard-059。

### REQ-dashboard-058

Work 的 Plan 视图（`view=work&layout=plan`）按依赖步数排列，每个任务一组，列依次为 `Moving now`、`Dependencies met`、`Step 1` 到 `Step n`；`Units without a task` 也作为一组显示（REQ-dashboard-009）。缺省只展开一个任务（优先有未排队单元的任务），其余任务每个折成一行；任务按首屏 10 个、每页 10 个展开，每个步骤列按首屏 10 个、每页 20 个展开，展开到第几页在刷新和切换语言后保持（REQ-dashboard-060）。依赖步数由页面从 `blocked[].item` 计算，不解析说明文字，规则与 REQ-dashboard-057 相同（不在 Queued 列或没有阻塞为 0 步；Queued 列有阻塞为它依赖的未结束单元里最大步数加 1；只反映未满足的依赖）；`unblocks N` 是直接依赖它的未结束单元数。每个单元是一个节点，写编号、标题、状态和会话：任务内的节点写 `#N`，不属于任务的节点按 REQ-dashboard-003 的规则写，多项目视图写 `repo#N`，号码完整可见，完整编号在悬停提示中；会话名放不下时整个折到下一行，不截短；自由文本任意断行（REQ-dashboard-060）。点击节点（键盘 Enter、Space 同样）是选中它，进入当前状态的时刻、平时用时、5 倍提示、blocked 和等待明细在下方的选中明细里（REQ-dashboard-010、REQ-dashboard-011、REQ-dashboard-020）。选择一个单元后，它直接和间接依赖的单元（blocker）与直接和间接依赖它的单元（dependent）分别用两种样式标出并排到各列最前面，其余单元变淡；再次选择或关闭清除选择。布局选择写入地址 `layout=plan`，刷新和书签保持；没有单元时显示明确空状态，不伪造数据；不新增请求，只读（REQ-dashboard-001、REQ-dashboard-039）。

- **验收**：`view=work&layout=plan` 打开 Plan 并写入地址；每个任务一组，列依次为 `Moving now`、`Dependencies met`、`Step 1` 到 `Step n`；缺省只展开一个任务，其余任务每个折成一行，任务首屏 10 个、每次再显示 10 个，每个步骤列首屏 10 个、每次再显示 20 个，刷新和切换语言后展开页码保持；依赖步数由 `blocked[].item` 计算且不解析文字，`unblocks N` 正确；节点写编号、标题、状态和会话，任务内写 `#N`，多项目视图里不属于任务的节点写 `repo#N` 且号码完整可见、悬停提示有完整编号，会话名放不下时整个折到下一行，自由文本任意断行；点击节点或按 Enter、Space 选中它，选择单元后直接和间接 blocker 与 dependent 用两种不同样式标出并排到各列最前面、其余变淡、下方的选中明细写明进入当前状态的时刻、平时用时、5 倍提示、blocked 和等待明细，再次选择或清除选择后恢复；刷新和书签保持 Plan 布局及相关选择状态，切换回 Board 后地址里不带 `layout` 参数（Board 是缺省布局）；空数据有明确空状态；Plan 不发写请求、不新增接口字段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-059

Dashboard 主页面四视图和共享壳层必须支持界面语言切换（英文/中文），只读，不改变地址和接口。页头右侧有 EN 和中文两个按钮，当前语言按钮用 `aria-pressed` 表示，两个按钮有非空且可区分的可访问名称；缺省语言按浏览器语言（`navigator.language` 以 `zh` 开头用中文，否则用英文），手动选择保存到 `localStorage` 键 `devflow.dashboard.locale`，读写失败时本页使用当前选择且不报错；`<html lang>` 随语言设为 `en` 或 `zh-CN`；切换不改变 URL、查询参数、`view`/`layout`/`project` 和接口请求，不重置刷新周期，不丢失展开状态、分页位置、筛选、Plan 选择、焦点/滚动和回放播放位置。只翻译页面自己生成的文字，包括标签、状态名、异常种类名、空状态、提示和悬停提示；账上登记的内容（标题、缘由、问题、选项、说明文字、会话名、项目名）、服务返回而页面不认识的状态和服务返回的错误说明照原样显示，不查消息目录。正式实现每条界面文字使用显式消息键（例如 `t(key, params)`）引用完整的中英文消息资源（中文译文覆盖每一个消息键，参考第二版演示的 `web/locale-zh.js`，英文原文可作键或使用等效符号键但必须显式引用），账上内容使用原样文本节点，禁止演示中 DOM 助手按字面量自动查目录的捷径；密钥名、代码标识符、注释和测试保持英文；带数值的消息用具名占位符，英文单复数分条，中文可单条；中文术语按 [glossary](../../glossary.md)（owner、assignee、target、head、issue、token、Agent 照用英文）。随语言格式：时长 `18m`/`1h 20m`/`3d 4h` ↔ `18 分钟`/`1 小时 20 分`/`3 天 4 小时`；相对时间 `18m ago` ↔ `18 分钟前`；数量 `3 units` ↔ `3 个单元`；大数 `7.3B` ↔ `72.9 亿`；回放时间轴日期 `Dec 23` ↔ `12月23日`；完整时刻 `YYYY-MM-DD HH:MM:SS UTC±HH:MM` 不随语言变（REQ-dashboard-029）。主页面四视图和共享壳层必须全部使用消息目录；回放页面使用同一套消息目录和语言资源（REQ-replay-027 至 REQ-replay-030）。

- **验收**：页头右侧有 EN 和中文两个按钮，当前语言按钮的 `aria-pressed` 正确，按钮有可区分可访问名称；浏览器语言以 `zh` 开头时首次打开为中文，否则为英文；点击 EN/中文后 `html lang` 变为 `en`/`zh-CN`，手动选择写入 `devflow.dashboard.locale` 并在重新打开后保持，`localStorage` 读写抛错或值无效时按浏览器语言缺省显示且不报错；切换语言不改变 URL、查询参数和接口请求，不重置 5 秒刷新周期，展开的行/卡片/分组、分页展开页码、筛选、Plan 选择、焦点/滚动和回放播放位置保持；切换后界面标签、状态名、异常种类名、空状态、提示和悬停提示按语言显示，而标题、缘由、问题、选项、说明文字、会话名、项目名和服务错误说明即使文字与某条消息键相同也按原文显示；页面源码使用显式消息键引用中英文资源且有完整译文，不由 DOM 助手按字面量自动查目录，带数值消息用具名占位符，英文单复数分条、中文单条，中文术语符合 glossary，密钥名、代码标识符、注释和测试保持英文；时长、相对时间、数量、大数和日期按语言分别显示约定写法（例如 `18m`/`1h 20m`/`3d 4h` ↔ `18 分钟`/`1 小时 20 分`/`3 天 4 小时`，`18m ago` ↔ `18 分钟前`，`3 units` ↔ `3 个单元`，`7.3B` ↔ `72.9 亿`，`Dec 23` ↔ `12月23日`），完整时刻写法不变；四视图、共享壳层和回放页面都使用目录。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-060

数据量大时，Dashboard 四视图的每个列表和面板必须按统一规则分页和截短，排序让需要留意的在前，页面不把全部数据一次画入 DOM。每个列表先显示固定首屏条数，其余按页展开，展开到第几页跨自动刷新和语言切换保持（REQ-dashboard-028、REQ-dashboard-059）；无分页控件的位置保持固定条数并说明数量。各位置首屏和每次再显示条数：Needs you 3 个全文和其余 10 个各一行 / 10；In flight 15 / 25；Tasks 6 / 10；Up next 的 `Dependencies met` 和 `Next` 各 8 / 20，`Later` 收起、展开后 20 / 20；Sessions 运行中的 6 / 12，`Offline` 组默认收起（见 REQ-dashboard-064）、展开后 6 / 12；Merge train 摘要和面板的项目组（多项目时各自）3 / 5；一个 target 排队的合并段失败的全部加队首 3 个（多项目时队首 1 个）/ 10；Now 里的异常分组 6，其余链接到 Audit / —；Latest 12 / —；Board 每一列 8 / 24；Plan 的任务 10、只展开一个 / 10，Plan 的每个步骤列 10 / 20；Decisions 的每个分组、异常说明的批次和一批里的决策 15 / 30；Audit 里的异常分组 12 / 24；一个异常分组里的异常 10 / 20；Top dismiss reasons 3 / 20；Rule improvement signals 4 / 20；单元明细里的 Unblocks 24，其余只写数量 / —。排序规则：In flight 和 Board 各列里退回、下车和超长单元在前；Sessions 里需要关注的在前；异常分组里没有接收者的和超过一天的在前；Merge train 里状态最差的项目在前；Plan 里选中的单元和与它有依赖关系的单元在前。非分页规则：只登记一个项目且地址未指定 `project` 时页头显示该项目名的单项目标签（见 REQ-dashboard-002），其余情况登记项目超过 4 个时页头的项目链接换成下拉框；Merge train 摘要和面板里空闲 target 折成一行，只写数量和名字（只有一个项目且 target 不超过 3 个时不折）；Work 面板的 Recent landings 跨项目合计取 5 条；会话卡片里不属于任何条目的等待最多逐条写 3 条，其余写 `and {n} more`（见 REQ-dashboard-021）；Stats 多个项目时用项目对比表加选中项目（REQ-dashboard-041）；跨项目显示 issue 时写 `repo#N`，完整 issue 留在悬停提示和 `aria-label` 中；Plan 节点上的会话名放不下时整个折到下一行、不截短；缘由、说明等自由文本允许在任意位置断行。第二版演示的页面高度和节点数、`web/sample.js`、`web/stress.js`、`?data=sample`、`?data=stress` 和演示开关只作性能与布局参考，不进入产品；正式页面用现有接口数据和真实浏览器测试覆盖上述条数、分页保持和排序；回放页的分页规则见回放需求。

- **验收**：逐一核对上面列出的所有位置的首屏和每次再显示条数：有 14 个待定事项时最久 3 个全文、其余先显示 10 个一行并可再显示 10 个；In flight 40 个先显示 15 个、每次再显示 25 个；Tasks 16 个先显示 6 个、每次再显示 10 个；Up next 的 `Dependencies met`、`Next` 各 30 个先显示 8 个、每次再显示 20 个，`Later` 默认收起、展开后 40 个先显示 20 个、每次再显示 20 个；Sessions 20 个运行中的会话先显示 6 个、每次再显示 12 个，离线的会话默认收起，展开后先显示 6 个、每次再显示 12 个，一个会话登记 6 条不属于任何条目的等待时卡片写 3 条并写 `and 3 more`；多个项目 8 个 Merge train 项目组时，摘要和面板都先显示 3 个、每次再显示 5 个，各自的分页页码互不影响；一个 target 排队的合并段先显示失败的全部加队首 3 个（多项目时队首 1 个）、每次再显示 10 个；Now 有 8 个异常分组时先显示 6 个，其余链接到 Audit；Latest 最多 12 条；Board 一列 40 个单元先显示 8 张、每次再显示 24 张；Plan 有 16 个任务时先显示 10 个且只展开一个、每次再显示 10 个，一个步骤列 35 个单元先显示 10 个、每次再显示 20 个；Decisions 一个分组 40 条先显示 15 条、每次再显示 30 条，异常说明批次和一批里的决策同样 15 / 30；Audit 异常分组 30 个先显示 12 个、每次再显示 24 个，一个分组 25 条异常先显示 10 条、每次再显示 20 条；`Top dismiss reasons` 25 条先显示 3 条、每次再显示 20 条；`Rule improvement signals` 25 条先显示 4 条、每次再显示 20 条；单元明细有 30 个 Unblocks 时显示前 24 个，其余只写数量；各展开控件写明剩余数量并可按页继续展开，展开页码在自动刷新和切换语言后保持，空列表显示各自空状态；需要留意的单元、会话、异常分组、Merge train 项目和相关 Plan 单元按上述排序规则排前；登记 5 个项目时页头为含全部项目和每个项目的下拉框，登记 4 个（多个项目）时仍为 `All projects` 和各项目链接，只登记一个项目且地址未指定 `project` 时显示该项目名的单项目标签；单项目且 3 个 target 不折空闲 target，多项目或超过 3 个 target 时折成一行只写数量和名字；Work 面板的多项目最近落地合计最多 5 条；多项目 Stats 先显示项目对比表和选中项目；跨项目 issue 的悬停提示保留完整 issue；Plan 节点上放不下的会话名整个折到下一行、不截短，自由文本任意断行；页面不包含 `web/sample.js`、`web/stress.js`、`?data=sample`、`?data=stress` 或演示开关，测试只使用现有接口和真实浏览器。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-061

Now 的 Sessions 面板每张会话卡片必须在 `Last queried` 和 `Wake` 字段之后显示这个会话的[未读](../../glossary.md)条数，卡片的 `Unread` 字段写 `<N>`；N 大于 0 时接着显示最早一条未读通知保存了多久，写作 `, oldest <相对时间>`，写法与 `Last queried` 字段的时间相同：正文是从 `now` 算起、按界面语言格式显示的相对时长，完整的本地时刻放在悬停提示里（REQ-dashboard-029）。已按保留期删除的通知不计入。只登记了名字、没有会话记录的卡片的 `Unread` 字段显示 `0`。未读条数和最早未读的时刻不随选定的项目变化。`/api/v1/dashboard` 的每个会话总是带未读条数和最早未读时刻，没有未读时最早未读时刻为 `null`，页面按必有字段读取。

- **验收**：依次进行。发给 engineer-1 的通知里有 3 条编号大于它的[已读位置](../../glossary.md)，卡片的 `Unread` 字段显示 `3, oldest <相对时间>`，相对时间从 `now` 算到最早一条的保存时刻，悬停提示是这个时刻的完整本地时刻；切换界面语言之后相对时间随之改写，完整本地时刻不变。其中最早一条按保留期删除之后，卡片的 `Unread` 字段显示 `2`，`oldest` 改为剩下两条里较早的一条。engineer-1 查询取到这 2 条，再带这份结果的 `last` 查询一次，卡片的 `Unread` 字段显示 `0`，没有 `oldest`。只选一个项目时数和时刻不变；只登记了名字的会话的 `Unread` 字段显示 `0`；接口里每个会话都有这两项，没有未读的会话未读条数为 0、最早未读时刻为 `null`。
- **状态**：已实现
- **端到端测试**：未实现

本验收交叉引用：REQ-dashboard-029。

### REQ-dashboard-062

发给会话的通知使会话被标为需要关注的条件只有一条：通知保存超过 10 分钟，还没有被任何一次查询交给这个会话。“超过”是严格大于：保存恰好 10 分钟的不标记。已经被查询交给会话、会话还没有带编号确认的通知，不得使会话被标为需要关注；有[未读](../../glossary.md)不得使 Sessions 面板多列出会话。`/api/v1/dashboard` 的每个会话总是带最早一条还没有被查询交给它的通知的保存时刻，没有这样的通知时为 `null`，页面按必有字段读取。

- **验收**：engineer-1 和 engineer-2 都收到过遥测，没有开着的等待记录，负责的单元里没有 `Returned` 或 `Unboarded`。一条发给 engineer-2 的通知还没有被查询交给它：保存之后恰好 10 分钟时，engineer-2 不排在需要关注的会话里；10 分钟零 1 秒时排在里面。engineer-1 查询取到发给它的通知之后开始一轮 30 分钟的工作，30 分钟之后才带编号确认，其间它的未读条数不为 0，它不排在需要关注的会话里。engineer-2 没有生效的唤醒通道，取到通知之后开始一轮 30 分钟的工作，其间不查询；其间新到的一条通知保存超过 10 分钟，engineer-2 排在需要关注的会话里，Sessions 面板标明的需要关注的会话数计入它，面板列出的会话与这条通知到来之前相同，没有因此多出会话。服务从不保存[已读位置](../../glossary.md)的版本升级之后还没有查询过的会话，升级之前的通知计入它的未读，它不因此排在需要关注的会话里。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-063

Sessions 面板的会话列表不得列出已经[注销](../../glossary.md)的会话，也不得因它标出需要关注；它登记过的事在历史里必须照旧显示它的名字。

- **验收**：engineer-1 最近 7 天登记过名字，有一条保存超过 10 分钟、没有被查询交给它的通知，随后它的记录注销并移交给 engineer-2：Sessions 面板不列出 engineer-1，需要关注的会话数不因它增加，engineer-2 照常列出；engineer-1 提出的待定事项在 Needs you 里仍显示 engineer-1 的名字，回放和决策里它登记过的事也显示这个名字。没有注销的会话的列出与原来相同。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-064

Now 的 Sessions 面板必须把[离线](../../glossary.md)的会话与运行中的会话分开列出，离线的单列一组，放在运行中的会话之后，组标题写明个数，组默认收起，展开后先显示 6 个、每页 12 个，展开状态在刷新和切换语言后保持；收起不隐藏需要关注的会话，因为离线的会话不计入 `N flagged`、不按需要关注排序，所以这个组不属于健康会话折叠（REQ-dashboard-016、REQ-dashboard-021）。每个离线的会话必须写明从什么时候起离线、最近一次调用的时间、名下没结束的单元和未读通知；两个时间写法与 `Last queried` 字段相同，完整的本地时刻放在悬停提示里（REQ-dashboard-029）。离线的会话不得计入 `N flagged`，不按需要关注排序。`/api/v1/dashboard` 的每个会话必须带离线的时刻和最近一次调用的时刻，没有离线或没有记录的为 `null`。

- **验收**：engineer-1 运行中，engineer-2 离线且负责一个进行中的单元、有未读通知。Sessions 面板里 engineer-2 在 `Offline` 组中，组默认收起（只有组标题和个数，没有画出卡片），展开后 engineer-2 排在 engineer-1 之后，写明离线的相对时间、最近一次调用的相对时间、它的单元和未读数，悬停提示是完整的本地时刻；`N flagged` 不因 engineer-2 增加。没有离线的会话时，面板没有 `Offline` 组。接口里 engineer-2 带离线的时刻和最近一次调用的时刻，engineer-1 的离线时刻是 `null`。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-065

Dashboard 的两个页面（主页面和回放页面）的页头必须有主题切换，位于语言切换之后，三档：跟随系统、浅色、深色。缺省跟随系统：按操作系统的配色设置显示浅色或深色，页面打开期间系统设置改变时随之改变。选择浅色或深色后，当前页面立即改用该主题，不重新加载、不发请求、不改地址；选择保存在 `localStorage` 键 `devflow.dashboard.theme`，两个页面共用，重新加载、在两个页面间往返以及经后退、前进恢复页面后仍按它显示；选回跟随系统时删除保存的选择，页面恢复跟随系统。带着保存的选择打开页面时，必须从第一次绘制起就是该主题，不先显示另一种主题，且不得为此放宽内容安全策略或加入内联脚本、内联样式。读写本地存储失败或保存的值不是 `light`、`dark` 时不报错，按跟随系统显示。开关必须能用键盘到达和操作，组和三个按钮有可区分的可访问名称并按界面语言显示，当前选择用 `aria-pressed` 表示。

- **验收**：系统设为深色、没有保存的选择时打开主页面，页面是深色，跟随系统按钮按下；页面打开期间把系统改为浅色，页面随之变浅。点深色，页面立即变深，地址和页面的加载时刻不变，没有新请求，`devflow.dashboard.theme` 为 `dark`；重新加载后从第一次绘制起就是深色，深色按钮按下；打开回放页面同样从第一次绘制起是深色。在回放页面点浅色，再打开主页面是浅色。页面经后退恢复时按保存的选择显示。点跟随系统，`devflow.dashboard.theme` 被删除，页面按系统设置显示。保存的值是 `blue`、或者读取本地存储抛错时，页面按系统设置显示，没有控制台错误。带着保存的选择打开两个页面都没有内容安全策略违规，响应的内容安全策略仍是 `default-src 'self'; frame-ancestors 'none'`。用 Tab 能依次到达三个按钮，Enter 和 Space 都能切换；组名是 `Theme`，按钮名是 `Follow system`、`Light`、`Dark`，切到中文后是“主题”“跟随系统”“浅色”“深色”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-dashboard-066

窗口宽于页面宽度上限时，主页面四个视图的内容和页头显示的内容必须限在同一个最大宽度之内并水平居中，内容两侧只露页面底色，页头自己的底色和底边仍从窗口左边横贯到右边；窗口不宽于上限时，布局必须与没有上限时相同，原有的窄屏断点不变；上限必须宽到四个视图在这个宽度都不需要横向滚动条，Work Board 出现 Other 列时的全部列也算在内；回放页面用同一个上限（REQ-replay-039）。

- **验收**：窗口比上限宽时，品牌链接的左边和页头工具组的右边分别与主内容的左右边对齐，到窗口两边的距离相等，页头的底色和底边仍占满窗口宽度；窗口恰好等于上限时，页头内容和主内容与窗口两边各相距 24px，与改动之前相同，页面和带 Other 列的 Work Board 都没有横向滚动条；窗口 900px 及以下时页头和主内容的边距与改动之前相同。
- **状态**：已实现
- **端到端测试**：未实现

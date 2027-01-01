# 术语表

## 账

| 术语 | English | 定义 |
|---|---|---|
| 项目 | project | 一个 GitHub 仓库，名称是仓库的全名 `owner/repo`。同一个项目在本机可以有几个克隆。 |
| 账 | ledger | devflow 保存的全部记录：条目、依赖、事件、决策、待定事项、等待记录、agent 归属、引入于、代码追溯的结果和统计信息。 |
| 登记 | record | 把一件已经发生的事写进账。Dashboard 的 `Last recorded` 中文写“最近记账”，指会话最后一次往账上登记事件的时刻；用“记账”，是为了不与会话向服务登记名字混淆。 |
| 条目 | item | 任务、单元和工作项的统称，账上的其他记录都指向它。 |
| 任务 | task | 交付的单位，含几个单元，对应一个 issue。 |
| 单元 | unit | 验收和落地的单位，有一份计划、一个工作分支和一个 issue。可以属于一个任务，也可以不属于任何任务。 |
| 工作项 | work item | 实现的单位，写在单元的计划里，没有自己的 issue。 |
| 没有提交的单元 | unit without commits | 不向目标分支产生提交的单元，例如在测试环境核对。它不上车，批准之后直接完成。 |
| 事件 | event | 一个条目上发生的一件事。事件的种类见“事件”一节。 |
| 当前状态 | status | 条目最近发生的一件事，例如“Submitted”。计划变更和换 engineer 时的再次派发不改变它。 |
| 已结束 | ended | 条目最近的一件事是落地、完成或撤回。其余的条目都是未结束。 |
| 补登 | backfill | 登记漏掉的事，并写明它发生在哪件事之前。 |
| 依赖 | dependency | 一个条目要等另一个条目发生某件事，限制的是开工或上车。 |
| 依赖满足 | dependency met | 等的那件事发生过，之后对方没有退回、开工、撤回或重新开始；等的是上车的，对方落地也算，上车或落地之后又下车的不算。条目的依赖满足，指限制同一步的依赖全部满足，去掉或改掉一条依赖使剩下的全部满足也算。 |
| 决策 | decision | 一个影响工作的决定，供审计。Agent 自己作的带选项、理由和撤销的办法；用户直接告诉会话的写明用户说了什么。 |
| 缘由 | reason | 登记一件事时写明的一句话，说明为什么做。 |
| 起因 | cause | 引起一件事的另一个事件、决策、待定事项或等待记录。 |
| 发生时间 | occurred at | 一件事实际发生的时间，由会话写明。与登记的时间不同时才需要写。 |
| 自报内容 | reported content | 事件里由会话填写、服务不能自己得出，又不影响当前状态的内容：缘由、起因、说明、发生时间、送审和手工落地的基点，以及上报的数值。 |
| 更正 | correct | 修改一件事的自报内容，保留修改之前的。 |
| 改动规模 | change size | 一次送审或落地增加和删除的行数、涉及的文件数，分代码、测试、文档和生成的文件。 |
| 计划规模 | plan size | 派发或计划变更时，单元有几个工作项，其中最长的依赖链有几个，能同时开始的有几个。 |
| 待定事项 | pending | 一件需要用户决定，或者只有用户能解决的事。 |
| 等待记录 | wait | 会话登记的一段停下来的等待：等另一个会话答复，等本机负载降下来，等与之冲突的条目，或者等外部条件。写明等谁或等什么、为什么，以及从什么时候到什么时候，不含消息的内容。等用户的事是待定事项，不是等待记录。 |
| agent 归属 | agent link | 会话登记的一条对应：它启动的一个 Workflow 运行，或者派出的一个 subagent，为哪个单元或工作项工作。服务据此把这些 agent 用掉的 token 算到单元上，并把 Claude Code 给用 worktree 隔离的 subagent 建的分支算到单元上。 |
| 统计信息 | metrics | 各段用时、CI 耗时和 token 用量这类性能指标的原始值。 |
| 平时用时 | usual duration | 同一段用时在统计信息里的中位数。 |

## 会话

| 术语 | English | 定义 |
|---|---|---|
| 会话 | session | 一个 Claude Code 主会话。退出之后恢复，或者由新启动的会话沿用同一个会话名，都是同一个会话；subagent 的调用算在它名下。 |
| architect | architect | 与用户讨论、拆解、写计划、派发、答复、评审和收尾的会话。 |
| engineer | engineer | 实施、送审、上车和清理的会话。 |
| owner | owner | 负责一个条目的 architect 会话。工作项的 owner 是所属单元的 owner。 |
| assignee | assignee | 负责一个条目的 engineer 会话。工作项的 assignee 是所属单元的 assignee。 |
| 移交 | hand-over | 按用户的答复，把一个离线会话现在的全部责任交给用户指定的会话：它是 owner 的条目和 assignee 的单元、它开着的等待记录、它没读的通知。它登记过的事仍算在它名下，它的记录随之注销。 |
| 会话名 | session name | 会话在 Claude Code 里的名字，也是它在 devflow 里的名字，在本机不重复。 |
| 会话标识 | session key | 会话每次启动时生成的随机值，随每次调用发给服务，用来认出调用者。它不是密码。 |
| 在线 | online | 会话现在的标识在离线时限（缺省 30 分钟）之内成功调用过 devflow 的工具。只用于判断同名的会话是不是还在用这个名字。服务刚启动时没有会话在线。 |
| 离线 | offline | 会话满离线时限（缺省 30 分钟）没有成功调用 devflow 的工具，服务把它标为离线，并问用户它会不会回来。它再成功调用一次，就不再离线。 |
| 注销 | retire | 用户答复一个会话不会回来之后，它的记录不再代表任何运行的会话：不再收到通知，不再被列为异常的接收者，不再列在 Dashboard 上，名字不再使用；它登记过的事仍算在它名下。 |
| 启动脚本 | launch script | 启动和恢复会话的脚本，为会话生成标识，并使它启动之后自己开始工作。 |
| 遥测 | telemetry | 用启动脚本启动的 Claude Code 会话按 OpenTelemetry 发给服务的指标和事件，例如模型请求、工具调用和 token 用量。服务只保存其中的名字、计数、时长和结果，不含对话和工具的内容。遥测不属于账。 |
| 调度开销 | scheduling overhead | 会话的主会话自己发出的模型请求用掉的 token，不含它派出的 agent 用掉的。它不算到任何单元上，按会话列出。 |
| 没有归属的 token | unattributed tokens | 由 agent 发出、而这个 agent、它的各级上级和它所在的 Workflow 运行都没有登记 agent 归属的模型请求用掉的 token。按会话列出。 |
| 看护会话 | supervising session | 替用户用 devflow-sessions 在 tmux 里创建 architect 和 engineer 会话、盯住它们的控制台、在它们停住时处理的 Claude Code 会话。它不登记到 devflow，也不做 architect 或 engineer 的工作。 |
| 控制话题 | control topic | 看护会话和它创建的会话共用的 peers 话题，名字是项目名加随机串。它与服务的专用话题不是同一个。 |

## 事件

| 术语 | English | 定义 |
|---|---|---|
| 建立 | created | 条目登记进账。 |
| 派发 | dispatched | architect 把单元交给一个 engineer。换 engineer 时再派发一次。 |
| 计划变更 | replanned | 派发之后计划改了，或者 architect 要求先停下。 |
| 开工 | started | engineer 开始做单元或工作项，返工时再开工一次。 |
| 送审 | submitted | engineer 把单元的一个提交交给 architect 评审。 |
| 退回 | returned | architect 要求修改，包括批准之后反悔。 |
| 批准 | approved | architect 认可送审的提交，它就是要落地的内容。 |
| 上车 | boarded | 单元的合并段提交给合并列车。 |
| 下车 | unboarded | 单元没有落地就离开合并列车。 |
| 落地 | landed | 单元的提交进入目标分支。 |
| 完成 | completed | 任务、没有提交的单元或工作项做完，用于不经落地结束的条目。 |
| 撤回 | withdrawn | 条目不做了。 |
| 重新开始 | reopened | 条目结束之后又继续做。 |

## 开发流程

| 术语 | English | 定义 |
|---|---|---|
| 计划 | plan | 单元的实施说明，写明各工作项。 |
| 返工 | rework | 退回、下车或自己发现问题之后实质修改单元，修完重新送审。上车变基、构建合并段时折叠待折叠提交、在合并段上解决机械性冲突，或只修正合并段的机械问题，不算返工。 |
| 清理 | cleanup | 删除单元的 worktree、本地和远端的分支，关闭还开着的 PR。 |
| 收尾 | wrap-up | 任务的单元全部结束之后，architect 确认清理、验收、关闭 issue、登记完成并报告。 |
| 目标分支 | target branch | 项目接收落地提交的分支，一个项目只有一个；它也是该项目的默认 target。 |
| 工作分支 | work branch | 单元最近一次开工时登记的分支。它就是单元的集成分支，各工作项在这里汇合。 |
| 叠加的单元 | stacked unit | 工作分支从另一个未落地单元的分支切出来的单元。 |
| 待折叠提交 | pending commit | 说明以 `fixup!`、`amend!` 或 `squash!` 开头的提交，构建合并段时由 `git rebase -i --autosquash` 折进它指向的提交。工作分支上可以有指向本单元更早提交的 `fixup!` 和 `amend!`，合并段上一个也不能有。 |

## 合并列车

| 术语 | English | 定义 |
|---|---|---|
| target | target | 合并列车操作和检查的远端分支。项目登记的目标分支是该项目的默认 target；匹配 `train.allowed-targets` 的临时集成分支也能自动登记为 target。每个项目分别维护 target 记录、队列和事件游标。 |
| 合并列车 | merge train | devflow 服务内的 `train` 模块为 target 排列、检查和落地合并段的队列。缺省启用（`train.enabled` 缺省 `true`），显式设置 `train.enabled: false` 才关闭；启用后所有已登记项目都使用它。已有数据目录记录了 train 迁移时，关闭只停用运行时，已发布的 train 迁移仍作为休眠 schema 保留在迁移和指纹集内，表和记录不删除。 |
| 合并段 | segment | 会话基于下一基点（普通提交）或有效插入点（urgent 提交）构建并提交的一段线性提交，包含一个或多个工作分支的提交；它是合并列车检查和落地的单位。 |
| 提交窗口 | submit window | 一个会话在一个 target 上提交合并段之前申请的、有时限的独占期；同一 target 同一时刻只有一个会话持有，持有者可以按申请的段数连续提交，提交数够、释放或到期时结束，排队的下一个会话接着得到；没有人持有时提交照旧先到先接收。 |
| 下一基点 | next_base | 下一个合并段应基于的提交；已接收未落地部分的末端，队列为空时等于 target head。文档里旧的“落点”也指它，不指 target 末端。 |
| 作废 | void | 放弃一个合并段，后续未落地合并段一并作废；下一基点按原因回退到前一个未落地合并段的 head 或 target head，urgent 插入设为 urgent 段的 head，外部改动设为新 target head。 |
| 紧急合并段 | urgent segment | 以 `mode=urgent` 提交的合并段。它按指定的有效插入点插队，并作废插入点之后所有未落地合并段，用于修复 target 断枝等情况。 |
| 失败动作 | failure action | 调用方对一次失败检查选择 `train.retry`、`train.accept` 或 `train.cancel`，服务只执行动作，不判断原因；超过 `train.failure-timeout` 没有动作时服务自动作废。 |
| 断枝 | breakage | target 分支自身的检查失败，普通合并段暂时不接收、不调度、不落地的状况；urgent 合并段不受此限，恢复手动暂停也不解除断枝。 |
| 检查请求 | check request | train 为合并段创建的 pull request，head 为合并段分支、base 为 target，只用于触发项目 CI 与收集检查结果。 |
| 必需检查 | required check | target 分支的分支保护或 ruleset 声明为必须通过的检查，按 context 名与绑定 app 识别；两者都没有声明时，检查请求上的全部检查都算必须通过。 |
| 失败证据 | failure evidence | 失败合并段给出的失败 job、测试名、结论、日志链接与相对落点的变更文件，供调用方判断失败原因和选择动作。 |

## 改动与批准

| 术语 | English | 定义 |
|---|---|---|
| 改动身份 | change identity | 一次提交范围 `base..tip` 的完整树差异的规范化身份，由算法版本、规则集标识、对象格式、变化项数和摘要组成。摘要不含提交号和克隆路径，同一净改动放在不同基线上相同。它作为可选的比较和审计能力保存；随仓库规则不在上车时用它要求合并段与批准相同，是否比较由规则文件可选的 `same-change` 决定。 |
| 严格树变化 | strict tree change | 比较 `base..tip` 的完整树差异：每个变化项的状态、旧文件模式、新文件模式、旧对象 ID、新对象 ID 和路径原始字节。包括二进制文件、权限、符号链接和子模块；不比较提交号、提交数、提交信息、作者、时间、父提交和补丁文本，不做重命名检测、textconv、空白或语言级归一化。它是改动身份比较采用的口径；默认流程不再把合并段与批准的严格树变化相同作为上车条件，只在显式配置 `same-change` 或审计时使用。 |
| 锚点事件 | anchor event | 规则文件为一条前一件事规则用 `same-change` 指定的事件种类。比较时取当前生命周期内、这件事之前最近的未删除锚点事件。随仓库规则不在上车上配置 `same-change`；显式配置时上车的锚点通常是最近一次批准。 |
| 批准即上车授权 | approval authorizes boarding | 批准绑定送审的提交，同时授权 engineer 基于最新 `next_base` 构建合并段后直接上车；不要求合并段与批准的树内容相同，不因上车变基或解决机械性冲突要求重新送审、重新评审、重新批准或重新运行本地测试；上车只在合并段上做基础检查。 |
| 基础检查 | basic checks | 上车时在合并段上运行一次的、不运行测试的机械检查，例如格式、lint、静态分析、编译、依赖清单、文档和提交信息检查；具体哪几项照项目规范。 |
| 沿用批准 | approval reuse | 可选的核对能力：规则文件显式配置 `same-change` 时，上车合并段的改动身份与最近锚点事件相同时，不重新送审和评审，沿用原来的批准；不同时提出 `approval-content-changed` 异常，要求重新评审。随仓库规则不配置它，批准本身就是上车授权。无论是否配置，沿用批准都不跳过服务内的 `train` 模块对新合并段的必需检查。 |

## 通知与对账

| 术语 | English | 定义 |
|---|---|---|
| 外部系统 | external system | GitHub、CI 和本机的 git 仓库。 |
| 通知 | notification | 服务为会话保存的一条消息，写明一个事件和它的接收者名单，由会话查询取得，会话有有效的订阅时也经订阅推送给它；确认只经查询。会话之间互发的消息不是通知。 |
| 接收者 | recipient | 一条通知发给的会话，按事件的种类得出，例如条目的 owner、assignee，提交合并段的会话，项目里未结束单元的 assignee。 |
| 通知编号 | notification number | 通知在变更日志流 `notify.notifications` 上的位置，按提交次序严格递增，删除之后不复用。查询返回的 `number`、唤醒消息里的编号和订阅的游标是同一个数。 |
| 已读位置 | acked position | 服务为每个会话保存的、会话确认处理完的最大通知编号（`notify_reads.acked`），只由被采用的 `after` 前移，只增不减。 |
| 交出位置 | offered position | 服务为每个会话保存的、查询应答交给它的最大通知编号（`notify_reads.offered`）。推送和唤醒不改变它；不大于它的 `after` 才被采用。 |
| 未读 | unread | 发给一个会话、编号大于它的已读位置、仍在保留期内的通知。 |
| 未交出 | unoffered | 发给一个会话、编号大于它的交出位置、仍在保留期内的通知，即还没有哪份查询应答交给过它的通知。未交出的都是未读。 |
| 最近一份查询应答的 `last` | latest response's last | 会话收到的最近一份 `notify.events` 应答里的 `last`；那份应答没处理完的，取其中处理完的最后一个编号。它是会话查询时唯一可以带作 `after` 的编号，唤醒消息和推送里的编号都不是。 |
| 唤醒 | wake | 服务让空闲或忙碌的会话尽快来读通知的动作，途径是 peers（[REF-peers](references.md)）消息和有效的订阅的推送。进程内执行者之间的唤醒是字面意思，不是这个术语。 |
| 唤醒通道 | wake channel | 服务唤醒会话的途径：peers 消息和有效的订阅。两者按通知分工，订阅没有推送的通知仍经 peers 唤醒。轮询不是唤醒通道。 |
| 有效的订阅 | effective subscription | 会话打开着、打开时的标识仍是会话当前标识的 MCP 事件订阅 `notify.event`，而且会话在当前标识下的推送没有因为时限之内收不到带回的推送编号而判为失效。 |
| 写出记录 | write record | 服务在内存里为每个订阅记下的、它 5 分钟之内写出的通知编号、各自写出的时刻和通知的保存时刻，随这个订阅结束一起丢掉。会话的写出记录是它以当前标识打开、还没有结束的订阅各自写出记录的并集，标识被接替的订阅不在其中；服务重启时为空。用来免发 peers 唤醒和核对推送编号。 |
| 专用话题 | dedicated topic | devflow 服务自己生成并持有的 peers 话题。 |
| 唯一地址 | unique address | 会话在 peers 上的地址，服务当作不透明的字符串保存。 |
| 搁置 | shelve | 通知处理器把反复处理失败的一条变化移出处理顺序、留待重试。 |
| 对账 | reconcile | 把外部系统与账、工作的进展与规则文件相互比对，找出对不上的地方。 |
| 异常 | anomaly | 对账发现的一处对不上，或者服务自己的故障：读不到外部系统，规则文件无效，通知处理器搁置了变化。 |
| 规则文件 | rules file | devflow-workflow 提供的 `rules.yaml`，写明流程的预期，供对账比对。 |
| 时限 | limit | 规则文件规定的、一件事之后应当发生另一件事的最长时间。 |
| 宽限时间 | grace period | 外部系统与账对不上之后，到算作异常之前的一段时间。 |
| 说明原因 | dismiss | 会话决定不处理一条异常，并写明为什么。 |
| Dashboard | dashboard | devflow 服务提供给人看的只读网页。 |

## 观察

| 术语 | English | 定义 |
|---|---|---|
| 观察面 | observation surface | observe 模块对外提供的只读视图、变更流、报告、指标与日志字段的合称。缺省启用（`observe.enabled` 缺省 `true`），显式设置 `observe.enabled: false` 才关闭；观察面启用要求合并列车启用，关闭合并列车时必须同时关闭观察面，否则按配置错误拒绝启动。 |
| 投影 | projection | 从 train 的读取 operation 结果派生 observe 数据的过程，不复制 train 的状态。 |
| 视图 | view | 由 train 快照按使用方需要组织出的 JSON 结构，例如单个 target 的当前视图与全部 target 的队列摘要。 |
| 变更页 | change page | observe 按 cursor 一次增量读取返回的事件集合，带 `next_cursor`、`has_more` 与事件 schema 版本信息。 |
| 外封装 | envelope | observe 变更页里事件的固定外层，含 cursor、schema、type、at、target、segment_id 与 payload。 |
| 观察指标 | observe metric | observe 以 Prometheus 文本和 OpenTelemetry 提供的指标，名称以 `devflow_*` 或 `devflow_observe_*` 开头，带 `project` 标签。`observe.metrics` 缺省 `false`，只在观察面有效启用且 `observe.metrics` 为 `true` 时提供，且只在 `/api/v1/observe/metrics` 对外，与账上的统计信息不同。 |

## 统计与回放

| 术语 | English | 定义 |
|---|---|---|
| 回放 | replay | Dashboard 上按时间重新播放一个项目一段时间里的经过：单元经过的阶段、发生的事、等待、用户的决定、异常和会话的忙闲。 |
| Bug 修复单元 | bug-fix unit | issue 的类型是 Bug 的单元，类型取自 GitHub。 |
| 引入于 | introduced by | architect 在 Bug 修复单元上登记的、引入这个缺陷的单元，可以有几个，可以属于其他项目；查不清时登记为未查明，并写明原因。Bug issue 的 Introduced by 一节写同样的内容，两处不同时以账上的为准。 |
| 修复提交 | fix commit | Bug 修复单元落地时合并段里的提交，取自账上登记的这次落地。 |
| 代码追溯 | blame tracing | 单元落地之后，服务找出修复提交改掉和删掉的行在修复之前由哪些提交写入，再按账上登记的落地把这些提交对到单元，结果连同证据保存下来。 |
| 缺陷来源 | defect origin | 引入一个缺陷的单元。有两处：登记的引入于和代码追溯，分别保存、分别列出，不互相覆盖；两处没有共同的单元时由对账提出。 |

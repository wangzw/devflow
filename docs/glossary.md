# 术语表

## 账

| 术语 | English | 定义 |
|---|---|---|
| 项目 | project | 一个 GitHub 仓库，名称是仓库的全名 `owner/repo`。同一个项目在本机可以有几个克隆。 |
| 账 | ledger | devflow 保存的全部记录：条目、依赖、事件、决策、待定事项和统计信息。 |
| 登记 | record | 把一件已经发生的事写进账。 |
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
| 依赖满足 | dependency met | 等的那件事发生过，之后对方没有退回、开工、撤回或重新开始。条目的依赖满足，指限制同一步的依赖全部满足，去掉或改掉一条依赖使剩下的全部满足也算。 |
| 决策 | decision | Agent 自己作的一个决定，带选项、理由和撤销的办法，供审计。 |
| 待定事项 | pending | 一件需要用户决定，或者只有用户能解决的事。 |
| 统计信息 | metrics | 各段用时、CI 耗时和 token 用量这类性能指标的原始值。 |
| 平时用时 | usual duration | 同一段用时在统计信息里的中位数。 |

## 会话

| 术语 | English | 定义 |
|---|---|---|
| 会话 | session | 一个 Claude Code 主会话。退出之后恢复，或者由新启动的会话沿用同一个会话名，都是同一个会话；子 agent 的调用算在它名下。 |
| architect | architect | 与用户讨论、拆解、写计划、派发、答复、评审和收尾的会话。 |
| engineer | engineer | 实施、送审、上车和清理的会话。 |
| owner | owner | 负责一个条目的 architect 会话。工作项的 owner 是所属单元的 owner。 |
| assignee | assignee | 负责一个条目的 engineer 会话。工作项的 assignee 是所属单元的 assignee。 |
| 会话名 | session name | 会话在 Claude Code 里的名字，也是它在 devflow 里的名字，在本机不重复。 |
| 会话标识 | session key | 会话每次启动时生成的随机值，随每次调用发给服务，用来认出调用者。它不是密码。 |
| 在线 | online | 会话现在的标识在最近 30 分钟之内成功调用过 devflow 的工具。服务刚启动时没有会话在线。 |
| 启动脚本 | launch script | 启动和恢复会话的脚本，为会话生成标识，并使它启动之后自己开始工作。 |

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
| 返工 | rework | 退回、下车或自己发现问题之后修改单元，修完重新送审。 |
| 清理 | cleanup | 删除单元的 worktree、本地和远端的分支，关闭还开着的 PR。 |
| 收尾 | wrap-up | 任务的单元全部结束之后，architect 确认清理、验收、关闭 issue、登记完成并报告。 |
| 目标分支 | target branch | 项目接收落地提交的分支，一个项目只有一个。 |
| 工作分支 | work branch | 单元最近一次开工时登记的分支。它就是单元的集成分支，各工作项在这里汇合。 |
| 合并列车 | merge train | merge-train 为目标分支排列、检查和落地合并段的队列。 |
| 合并段 | segment | 为一次上车构建的一段线性提交，由合并列车检查和落地。 |
| 叠加的单元 | stacked unit | 工作分支从另一个未落地单元的分支切出来的单元。 |

## 通知与对账

| 术语 | English | 定义 |
|---|---|---|
| 外部系统 | external system | GitHub、CI 和本机的 git 仓库。 |
| 通知 | notification | 服务为会话保存的一条消息，由会话查询取得，写明一个事件和它的接收者名单。会话之间互发的消息不是通知。 |
| 接收者 | recipient | 一条通知发给的会话，由事件的种类和条目的 owner、assignee 得出。 |
| 通知编号 | notification number | 通知的递增编号，会话用它说明自己收到或处理到哪里。 |
| 对账 | reconcile | 把外部系统与账、工作的进展与规则文件相互比对，找出对不上的地方。 |
| 异常 | anomaly | 对账发现的一处对不上，或者服务自己的故障：读不到外部系统，规则文件无效。 |
| 规则文件 | rules file | devflow-workflow 提供的 `rules.yaml`，写明流程的预期，供对账比对。 |
| 时限 | limit | 规则文件规定的、一件事之后应当发生另一件事的最长时间。 |
| 宽限时间 | grace period | 外部系统与账对不上之后，到算作异常之前的一段时间。 |
| 说明原因 | dismiss | 会话决定不处理一条异常，并写明为什么。 |
| Dashboard | dashboard | devflow 服务提供给人看的只读网页。 |

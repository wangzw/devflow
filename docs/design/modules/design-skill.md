# skill 模块

skill 模块是名为 devflow-workflow 的 skill，源文件在 `skills/devflow-workflow`，与 devflow 服务一起交付。它位于服务之外，由 Claude Code 会话阅读和执行。它规定 architect 和 engineer 怎样分工，每一步由谁做、按什么次序做，并把其中能机械核对的部分写成规则文件交给服务。记账、通知和核对由服务完成。可以把它看成两份岗位说明，加上一张交给检查员的核对表。

流程的步骤以 skill 的正文为准，本文不重复，只写文件的组织、与服务的约定、规则文件的内容、启动脚本，以及这套流程为什么不会停在没有人负责的地方。先读核心概念和[文件](#文件)，再读[走查](#走查)和[每种状态由谁接着做](#每种状态由谁接着做)；规则文件和[要求写在哪里](#要求写在哪里)供查阅。

## 核心概念

流程有两种读者，所以写成两份内容：

- 步骤给会话读，写在 `SKILL.md` 和角色文件里，说明发生一件事之后做什么、怎样判断。
- 预期给服务读，写在 `rules.yaml` 里，只含能从账和外部系统上核对的部分：一件事之后多久应当有下一件，它的前一件应当是什么，issue 应当是什么状态。

服务不认识流程，会话平时不读规则文件。会话照步骤做，服务照预期核对，两边对不上时产生[异常](../../glossary.md)，由会话查清之后改正或说明原因。流程改变时只改 skill，两份内容在同一次修改里一起改。

会话之间的交接由三样东西组成：账上的登记，issue 的状态，发给对方的消息。登记在前，消息在后，所以消息没有送到时，对方仍能从账上看到进展，服务也能按时限发现没有人接手。

## 职责

- 规定任务、单元和工作项怎样划分：每个单元能单独落地，分不开的改动放进同一个单元，只需要一个单元的工作不建任务；单元的工作项数和预计代码行数有上限，完成标准覆盖整个领域的 issue 是任务，先拆成单元再派发（REQ-workflow-001、REQ-workflow-002、REQ-workflow-003、REQ-architect-054、REQ-architect-055、REQ-architect-056、REQ-architect-058）。
- 规定 architect 和 engineer 各自的步骤，以及登记、改 issue、发消息的次序。
- 规定会话启动、恢复、清空和压缩上下文之后怎样核对现状。
- 规定主会话只做短回合的协调，把阅读、调查、长推理、起草和评审留在后台的 Workflow 或 subagent，并在单元或一大块工作做完之后请用户或看护会话清空或压缩上下文，不自己执行（REQ-workflow-104）。
- 规定会话什么时候查询通知，以及空闲时按服务报告的[唤醒](../../glossary.md)状态定多长的查询周期。
- 规定会话怎样向服务上报自己的 peers（[REF-peers](../../references.md)）地址、加入服务的[专用话题](../../glossary.md)，以及收到服务的唤醒消息之后做什么。
- 规定会话什么时候打开通知订阅 `notify.event`，收到推送的事件、截断标记和订阅结束时做什么。
- 规定会话查询时带哪个编号：只带[最近一份查询应答的 `last`](../../glossary.md)，以及应答标明没有采用这个编号时怎样处理。
- 规定收到每一种通知和异常之后由谁处理、怎样处理。
- 规定计划的验证范围和本地测试边界：计划里送审前和工作项的定向验证写成点名具体测试的命令，不写不点名测试的整包、整片或整个套件的入口，项目现有的测试入口只用来查清静态检查有哪几项、改动落在哪些包和该点名哪些测试；送审前写一次覆盖本次影响的检查清单，完整项目测试套件和目标分支的必需检查由合并列车运行；项目规范明确排除在门禁之外的测试套件不得写成送审前检查或上车前提，也不得在合并段、工作分支或目标分支上触发远端补跑，计划和涉及门禁的决策与项目规范冲突时按项目规范做或提给用户（REQ-architect-065、REQ-engineer-056、REQ-workflow-101、REQ-workflow-102）。
- 规定事件与 issue 状态的对应关系和负责改的一方。
- 用 `rules.yaml` 向服务给出各步的时限、前一件事、条件和 issue 状态。
- 提供启动脚本，使会话带上标识，并在启动之后自己开始工作。
- 规定一个项目使用这套流程之前的准备。
- 规定会话读代码和文档先搜索定位、再只读需要的行，不把大文件整篇读进上下文，把阅读交给 subagent 时给出文件路径和行号范围（REQ-workflow-103）。

### 非职责

- 保存事实、推导当前状态、发出通知和提出异常，由服务的 [ledger](design-ledger.md)、[notify](design-notify.md) 和 [reconcile](design-reconcile.md) 负责。
- 规则文件的格式、解析和计时的算法，由 [reconcile](design-reconcile.md) 规定。
- issue 和评论怎样写，issue 的类型、状态标签和关闭原因的含义，以及工作分支的命名，由 develop-convention skill 规定。
- 合并段的排队、检查和落地，由服务内的 [train](design-train.md) 负责。
- 替用户在 tmux 里创建 architect 和 engineer 会话并看护它们，由 [sessions-skill](design-sessions-skill.md) 负责。
- 项目自己的编码、测试、评审和文档规范，包括具体的测试入口、命令和静态检查项目。skill 不规定这些具体做法，只规定验证范围：计划里送审前和工作项的定向验证写成点名具体测试的命令，不写不点名测试的整包、整片或整个套件的入口，送审前写一次覆盖本次影响的检查清单，完整项目测试套件和目标分支的必需检查交给合并列车的 train 模块，不为未写明原因和最小范围的完整或重复检查增加本地运行；项目规范明确排除在门禁之外的测试套件不是送审前检查或上车前提，也不在合并段、工作分支或目标分支上触发远端补跑，计划或决策与项目规范冲突时以项目规范为准（REQ-architect-065、REQ-engineer-056、REQ-workflow-101、REQ-workflow-102）。
- 会话的权限设置、消息怎样接收、用什么工具派出 agent，由 Claude Code 和用户的设置决定。用户个人的沟通、写作和命令行习惯也不写进 skill。哪些工作要交给 Workflow 和 subagent、派出之后登记什么、哪些 subagent 不派，由 skill 规定（REQ-engineer-046、REQ-workflow-057、REQ-workflow-105）。

## 外部接口契约

### 文件

| 文件 | 内容 | 谁在什么时候读 |
|---|---|---|
| `SKILL.md` | devflow 是什么、角色和分工、总流程、会话之间发消息、启动和恢复、peers 地址的上报、预授权、动作的次序、事件与 issue 状态、等待记录、查询通知的时机和办法、唤醒消息、通知和异常的总规则、待定事项和决策、agent 归属的登记、合并列车、查找单元的合并段、服务连不上时的办法、账重新建立之后的办法、工作文件的位置 | 两种会话在启动、恢复、清空和压缩上下文之后 |
| `references/architect.md` | architect 的步骤，它收到每种通知和异常之后做什么 | 只有 architect，与 `SKILL.md` 同时 |
| `references/engineer.md` | engineer 的步骤、主会话与它启动的 Workflow 和 subagent 的分工，它收到每种通知和异常之后做什么 | 只有 engineer，与 `SKILL.md` 同时 |
| `references/setup.md` | 项目的准备 | architect，在项目第一次使用时 |
| `rules.yaml` | 流程的预期 | 服务 |
| `assets/mcp.json` | 会话连接服务的 MCP 配置 | Claude Code，由启动脚本传入 |
| `scripts/cr.sh` | 启动和恢复会话 | 用户执行 |
| `scripts/tests/run.sh` | 启动脚本的测试，临时目录建在所在检出的 `.workflow/tmp/` 下 | 修改启动脚本之后执行 |
| `scripts/plan-history.sh` | 留存每一版计划 | architect 在派发和计划变更后执行 |
| `scripts/tests/plan-history.sh` | 计划归档脚本的测试，临时目录建在所在检出的 `.workflow/tmp/` 下 | 修改计划归档脚本之后执行 |

两个角色共用的规则只写在 `SKILL.md` 里，角色文件引用它。会话不读对方的角色文件，因此一步需要对方配合的，两份文件各写自己的一半。

skill 安装之后读不到本仓库的设计文档，所以正文不链接 `docs/`，用到的约定直接写出字面值，例如工具的名称和错误码。约定改变时，正文与规定它的文档一起改。

仓库里的 `skills/devflow-workflow` 是 skill 的唯一源文件，宿主安装位置只是副本，不是源文件。修改 skill 时以仓库文件为准；改动合并之后由宿主用现有的安装或同步流程把最终仓库目录同步到安装位置，使用前必须与仓库同步。服务不写仓库外的文件。安装副本可能含有尚未合回仓库的更新：当前安装副本比仓库副本新时，必须先把安装副本中更新的内容合入仓库源文件，再在仓库文件上修改，不能用仓库旧文件直接覆盖安装位置；同步前必须保留安装副本已有的更新，同步和验收由宿主完成。

会话和它派出的 subagent 不往 `/tmp` 写文件，`TMPDIR` 指向 `/tmp` 之下时也不用它，产生的文件尽量写在项目目录里（REQ-workflow-081）：`/tmp` 有多大不确定，放在那里的东西还可能被别人读到，而项目目录一定写得进去。临时文件、试验副本和导出的旧版本放在所在检出根目录的 `.workflow/tmp/<用途>/` 下，在项目根目录里是项目根目录的，在 worktree 里是那个 worktree 的，所以几个 worktree 同时工作时互不冲突；用完必须删掉，不留下。计划和会话的状态文件只在项目根目录的 `.workflow/` 里。skill 自己的两个脚本测试同样把临时目录建在所在检出的 `.workflow/tmp/` 下，不认 `TMPDIR`，不在本仓库的检出里运行时报错停下；退出时删掉自己的临时目录，成功失败都一样，别的运行建的目录不碰。`make check-skill` 运行的 `tools/` 下的三个检查测试，`make check-docs` 运行的 `tools/check-mermaid.sh`，`make check-repo` 运行的 `tools/build-release-test.sh`、`tools/release-test.sh` 和 `tools/build-release.sh` 同样如此。后三个把自己的临时目录交给它们启动的工具当 `TMPDIR`，构建用的 `go` 还有 `GOTMPDIR`。`tools/check-mermaid.sh` 在自己的临时目录里运行 `mmdc`，`TMPDIR` 写成相对路径：浏览器在 `TMPDIR` 下建的套接字路径有长度上限，绝对路径在 worktree 里会超过；浏览器的 profile 和别的文件也留在这个目录里。

会话和 subagent 运行测试、构建这类会写临时文件的命令时也一样（REQ-workflow-081）：项目给了把临时文件放进 `.workflow/tmp/` 的入口的，经它运行；没有的，把 `TMPDIR` 和工具自己认的临时目录变量都指到 `.workflow/tmp/<用途>/` 下自己的目录。

worktree 建在项目根目录的 `.workflow/worktrees/<名字>/`，名字以单元的 issue 号开头，所以 `git worktree list` 里按这个前缀就能找出一个单元的全部 worktree；建它的会话负责删除，工作失败或放弃时也一样，不把清理留给用户，正常情况下不带 `--force`，被拒绝时先查明原因（REQ-workflow-095）。会话和 subagent 的工作目录留在项目根目录，用 `-C` 这类参数在 worktree 里运行命令；在沙箱里，所有 git 写命令和指向 worktree 的只读 git 命令都在那一条 Bash 调用上设 `dangerouslyDisableSandbox`，在沙箱之外运行。不用 Agent 工具的 worktree 隔离、`EnterWorktree` 和 `--worktree`：它们建的 worktree 位置固定，不在 `.workflow/` 下，而且以 worktree 为工作目录在沙箱里运行命令，会在 worktree 里留下占位文件，使它删不掉。不用 `.workflow/` 下的独立克隆：服务读不到克隆里的分支，对账会漏掉它们，而用户选择的是放宽沙箱。

`rules.yaml` 放在 skill 的目录里，与正文一起安装和更新（REQ-workflow-038）。服务的配置指向安装之后的这个文件（REQ-operations-013），配置项见 [host](design-host.md)。

### 与服务的约定

下表列出 skill 与服务两边都要遵守的约定各在哪里规定。一处规定，另一处引用或照抄字面值。

| 约定 | 在哪里规定 | skill 怎样使用 |
|---|---|---|
| 工具的名称、参数和返回 | [ledger](design-ledger.md)、[session](design-session.md)、[notify](design-notify.md)、[reconcile](design-reconcile.md) 的外部接口契约 | 正文写工具名和要填的关键参数 |
| 错误码 | 架构的[错误模型](../architecture.md#错误模型) | 正文写会话要特别处理的：登记名字和识别会话的各种错误，服务正在停止，派发时对方没有登记，待定事项已有另一个结果，异常不能说明原因 |
| 事件的种类和适用的条目 | [ledger](design-ledger.md) | 正文规定每种事件由谁在哪一步登记 |
| 事件的次序 | 本文的[单元的次序](#单元的次序) | 角色文件写成步骤，`rules.yaml` 写成 `previous` |
| 事件与 issue 状态的对应 | `SKILL.md` 的“事件与 issue 状态” | `rules.yaml` 的 `issue-state` 是其中 issue 开着时的部分 |
| 规则文件的格式、可引用的名字和计时的含义 | [reconcile](design-reconcile.md) | `rules.yaml` 照此书写 |
| 规则文件的内容 | 本文的 [rules.yaml](#rulesyaml) | 服务只照着核对 |
| 通知和异常发给谁 | [notify](design-notify.md)、[reconcile](design-reconcile.md) 和 `rules.yaml` 的 `tell`、`by` | 角色文件规定收到之后做什么 |
| 统计信息的名字 | [ledger](design-ledger.md#ledgerrecord) | architect 派发时报计划的工作项数、预计的代码行数和文件数，退回时报问题数；engineer 再次送审时报处理数。token 不用会话报，由遥测按 agent 归属得出 |
| 缘由、起因和发生时间的写法 | [ledger](design-ledger.md#ledgerrecord) | 正文规定哪些事要写，缘由写成没有参与的人看得懂的一句话，起因写已知的那件事的编号 |
| 自报内容怎样核对和更正 | [reconcile](design-reconcile.md#自报内容)、[ledger](design-ledger.md#ledgercorrect) | 正文规定收到 `content-incorrect` 之后更正，不删除重新登记 |
| 会话的身份、登记和改名 | [session](design-session.md) | 正文规定什么时候登记、什么时候改名、什么时候接替，登记时写明目录和项目，对不上时怎么办；`session.handover` 和 `session.retire` 用于别的会话时只在用户答复之后调用，调用前确认原来的进程已经退出；用户安排的主动退出由会话在退出前调用 `session.retire` 注销自己 |
| 服务提出的关于会话的问题 | [ledger](design-ledger.md) 和 [notify](design-notify.md) 的设计 | 正文规定会话不为别的会话判断它还在不在、会不会回来；用户安排本会话主动退出、不再回来时，会话在退出前注销自己，章节“主动退出”；听到用户答复的会话用 `ledger.resolve` 记下用户的原话再执行，章节“会话退出之后” |
| 查询通知的参数和应答 | [notify](design-notify.md) 的 `notify.events` | 正文规定 `after` 只写最近一份查询应答的 `last`，拿不准就不带；因服务的唤醒消息来查询时照常带 `after`、另带 `woken`；因收到推送的事件来查询时照常带 `after`、另带 `pushed`，写事件的通知编号；按 `wake` 定空闲查询的周期，见到 `reset`、`delayed`、`closed_anomalies` 和 `report_peers_address` 时怎么办 |
| 通知订阅 | [notify](design-notify.md) 的 `notify.event` 和守卫 `notify.state` | 正文规定客户端提供了订阅 MCP 事件的手段时打开订阅，要用户批准的只在用户能当场批准时打开，打开之后立即查询一次；收到推送的事件或截断标记时查询一次；订阅打开被拒或结束、原因是 `urn:devflow:taken-over` 时与得到 `taken-over` 一样停下 |
| peers 地址和专用话题 | [session](design-session.md) 的 `session.register`、`session.rename`，[peers](design-peers.md) | 正文规定启动和恢复时在 `session.register` 里上报 `peers_address`，改名和重新上报时在 `session.rename` 里上报，应答带 `peers_topic` 的用 `join_topic` 加入；读不到地址或者加入失败的照常登记，之后每一轮空闲查询之前再试 |
| 唤醒消息和重新上报地址的消息 | [notify](design-notify.md#唤醒消息) | 正文照抄两种消息的英文文本，用来认出它们；规定收到唤醒消息查询一次通知，照常带 `after`，另带消息里的编号作为 `woken`；`woken` 只写唤醒消息里的编号，推送的事件的编号写进 `pushed`；收到重新上报的消息用 `session.rename` 重新上报 |
| 合并段的查询 | [train](design-train.md) 的 `train.segment` | 正文规定按合并段编号查询结果、作废原因、失败证据和分支名 |
| 提交窗口 | [train](design-train.md) 的 `train.claim`、`train.release` | 正文规定提交前申请、排队等通知、被拒时重新申请或先释放、不再上车时释放、几个已批准单元叠成一串在一个窗口里提交 |
| 会话负责的条目还在哪些其他项目里 | [ledger](design-ledger.md#ledgershow) 的 `other_projects` | 启动、恢复、清空和压缩上下文之后，对列出的每个项目各查询一次条目和异常 |
| 请求头 | 架构的[调用者和项目](../architecture.md#调用者和项目) | 启动脚本和 `assets/mcp.json` 提供 |
| 遥测的地址和带会话标识的资源属性 | [telemetry](design-telemetry.md#接收地址) | 启动脚本导出到启动环境，并写进 `--settings` 的 `env` |
| agent 归属的登记和撤销 | [ledger](design-ledger.md#ledgerlink_agent) 的 `ledger.link_agent` 和 `ledger.unlink_agent` | 正文规定 architect 和 engineer 两种主会话直接启动 Workflow 运行或直接派出 subagent 之后，用 Claude Code 返回的编号登记到它服务的单元或工作项上（REQ-workflow-105）；Workflow 内的 agent 和 subagent 再派出的下级随该运行或上级的归属，不另登记；只为任务工作的核对和调查按单元拆开、各登记到它服务的单元，单元建立之前开始的在单元建立之后随即补登；不派在账上没有单元或工作项可登记的 subagent；登记错的撤销之后再登记 |
| 引入于的登记和修改 | [ledger](design-ledger.md#引入于) 的 `ledger.create` 和 `ledger.update` 的 `introduced_by`；三种异常见 [reconcile](design-reconcile.md#缺陷来源) | `references/architect.md` 规定为 Bug issue 建立修复单元时一并登记，查不清的登记未查明和原因，送审之前补上；按 develop-convention 同时在 issue 的 Introduced by 一节写同样的内容，两处不同时以账上的为准 |

发给一个角色的每一种通知和异常，在它的角色文件里都必须有一行处理办法，来自合并列车的合并段和目标分支的通知也一样，它们的接收者见 [notify](design-notify.md)。服务增加一种通知或异常，或者 `rules.yaml` 的 `tell` 增加一个接收者，角色文件在同一次修改里补上。读不到外部系统（`external-unreadable`）、规则文件无效（`rules-invalid`）和通知处理器[搁置](../../glossary.md)了变化（`notification-shelved`）的异常不能说明原因，处理办法写明告诉用户，恢复、重试成功或搁置的变化被丢弃之后自动消失。

批准即上车授权：`references/engineer.md` 写明批准之后在临时 worktree 或临时分支上基于最新 `next_base` 构建合并段，修复目标分支的单元构建时目标分支还坏着的以最新 `target_head` 为基点、以紧急方式提交，机械性冲突在合并段上用推理解决并写明理由，推送之前对合并段做一次基础检查，不运行测试，直接上车，不重新送审；基础检查没通过的照机械问题和实质问题两类处理，基点上同样不通过或检查得不出结论的照常提交并写明；实质冲突停止上车并先问 architect（REQ-engineer-022、REQ-engineer-050、REQ-workflow-082、REQ-engineer-061、REQ-engineer-062）。`references/engineer.md` 还写明一个例外：普通方式提交返回 409 带 `next_base`，或者申请提交窗口得到的 `next_base` 与第一段的基点不等、只因基点在读取之后前进而需要重建时，在做过基础检查的合并段上结果已按规定处理（通过，或者基点上同样不通过、检查得不出结论重试一次后照常提交）、这次不加新的机械修正的，可由主会话直接做或交给 subagent，从批准的提交出发按原顺序重放到新的 `next_base` 并折叠待折叠提交，再放上上一次的机械修正提交，叠成一串的整串这样做；重放、折叠和放上修正都没有冲突就不做基础检查，用新的名字推送并立即提交，`boarded` 的 `note` 写明“基点前进后快速重建，没有重跑基础检查”；重放、折叠或放上修正出现任何冲突就中止、删掉 worktree，放弃快速重建，照现行规定解决冲突、做基础检查再提交，需要时交给 subagent 完整重建；其他重建仍照现行规定做基础检查。上车第 3 步先申请目标分支的提交窗口：手上有几个已批准、限制上车的依赖都已满足的单元时可以叠成一串，每段只放一个单元，后一段以前一段的末端为基点，各段的基础检查同时运行，不为凑成一串等别的单元批准或等依赖满足；持有窗口时在时限内按顺序提交，排队时等 `submit-window-granted`，不轮询；提交因别人持有窗口被拒时重新申请，因列车已满、暂停或断枝被拒时先释放窗口，等对应的通知后重新申请；单元在排队或持有窗口时不再上车的释放窗口；窗口按申请的段数计满后自动结束，紧急提交不申请窗口（REQ-engineer-070、REQ-engineer-071、REQ-workflow-100）。快速重建不重跑基础检查，因为合并段的内容刚做完检查，基点只多了车上刚接收、正在检查的合并段，列车会对新合并段运行全部检查，而重建越慢越容易被再次挤掉。`approval-content-changed` 是可选规则能力，只在规则文件显式配置 `same-change` 时由服务按规则 `tell` 发给 `owner` 和 `assignee`；随仓库规则不在 `boarded` 上配置 `same-change`，默认流程不提出。`references/architect.md` 的“收到异常”写明确属需要改变的实质内容变化时要求 engineer 取消还在车上的合并段并登记 `unboarded`，再按返工重新送审并评审，原合并段分支按下车规则删除，上面有机械修正的留到修正随返工改到工作分支之后再删，内容相同或已纠正按常规处理，不为相同内容再次批准；合理情况可用 `reconcile.dismiss` 说明，之后不再为同一个上车事件提出（REQ-architect-060）。`references/engineer.md` 写明核对合并段与锚点内容，确属实质变化时先取消还在车上的合并段并登记 `unboarded`，再登记 `started` 并重新送审取得新批准，原合并段分支上有机械修正的留到修正随返工改到工作分支之后再删，属于误报或已纠正按常规处理或说明原因（REQ-engineer-050）。

合并列车的工作流程写在 `SKILL.md` 的“合并列车”和 `references/engineer.md` 的“上车”“合并段失败”“目标分支故障”（[ADR-approval-authorizes-boarding](../../adr/adr-approval-authorizes-boarding.md)）。目标是缩短从批准到提交合并段、从提交到落地这两段时间。修复目标分支的单元每一次构建和重建合并段，都按那一刻 `train.status` 的 `broken` 决定基点和提交方式，不按批准时的状态：不为空时以最新 `target_head` 为基点、以紧急方式提交，不等 `target-breakage-closed`，这条通知在 target head 从 `broken_head` 前进且新 head 的 required checks 全部完成并通过之后就有，合并段落地或外部推进 target head 均可；为空时与其他单元一样从最新 `next_base` 构建并照常提交，因为紧急提交会作废插入点之后的全部合并段。本段其余各处说的从最新 `next_base` 构建或重建，以及等目标分支坏了的记录关闭，对它都以这一判定为准；规则写在 `references/engineer.md` 的“目标分支故障”第 3 步，`SKILL.md` 的“合并列车”和 `references/engineer.md` 的“上车”引用它（REQ-engineer-029、REQ-engineer-030、REQ-engineer-050、REQ-engineer-052、REQ-workflow-063）。目标分支坏着期间车上只有一个修复它的紧急合并段，因为以目标分支末端为基点的紧急提交会作废前一个修复的紧急合并段：architect 为一次坏了派发一个修复单元，再有失败的并进这个单元，或者让这次的修复单元登记限制上车、等前一个落地的依赖；engineer 要紧急提交时车上已有另一个单元的紧急合并段的，不替换，先问 architect（REQ-engineer-052、REQ-architect-034）。修复目标分支的紧急合并段在目标分支还坏着时失败的，不等目标分支恢复：它的失败按原因处理，重试不因目标分支坏了被拒，失败只来自 commit status 的同样告诉 architect，architect 不答复等前车或目标分支处理完（REQ-engineer-053、REQ-architect-064）。不上车必须有 `SKILL.md` 的“合并列车”写明的理由，或者用户的决定：限制上车的依赖没有满足（包括上车依赖等对方上车而基点还不包含对方），architect 登记了要求停下的计划变更，在等 architect 答复（实质冲突或实质问题，两个单元只有合在一起才能通过检查、等它合成一个单元，修复目标分支的单元要紧急提交时车上已有另一个单元的紧急合并段），train 模块不接收（目标分支坏了、暂停、列车已满，或者目标分支不存在、没有登记、登记不了），没有推送或提交合并列车的授权，或者 devflow 服务连不上。已批准的单元，包括进入 `unboarded`、还要用同一批准重新上车的单元，不得登记 `load`、`conflict` 和 `external` 等待记录；这三种等待记录不是不上车的理由（REQ-workflow-063、REQ-ledger-068）。服务拒绝已批准、已送审、已上车等状态，但接受 `Unboarded` 的状态登记，因为服务分不出下车之后是实质返工还是用同一批准重新上车；同一批准重新上车由 skill 禁止，实质返工、还没有登记 `started` 的下车单元可以登记这三种等待。architect 或其他会话以别的理由要求推迟的，engineer 照常上车；architect 不以别的理由要求推迟，也不用 `replanned` 让单元等别的单元或前面的合并段落地。合并段叠在车上还没落地的合并段后面，不等它们落地（REQ-workflow-063）。上车变基或解决冲突引入的机械问题在同一批准下修正后重建（REQ-engineer-029）；工作分支上原有的机械问题同样处理，判断标准是修正前后已批准的行为和测试的预期都不变。合并段由批准的提交和此前加的机械修正组成，修正作为单独的提交放在最上面，`boarded` 的 `note` 写明各修正提交的标题；每次重建都从批准的提交出发，对着当前的 `next_base` 重新解决冲突，再从最近一次上车的合并段分支上取来仍需要的修正，不重放最近一次的合并段本身；这个分支是修正的存放处，用同一批准重建时等新合并段被接收之后再删（REQ-engineer-055）。提交被拒时，返回 `target not found`、目标不在允许列表里或 `max_targets` 的停止并告诉 architect，不重新构建也不重新提交；`branch not found` 的确认推送后重新提交；带 `branch_in_flight` 的按恢复之后的合并段核对，不删分支也不重新提交；基点过期的立即按返回的 `next_base` 重建；列车已满、目标分支坏了或暂停的，先读一次 `train.status`，已经能接收的立即重建并提交；还不能接收的等对应的通知：列车已满的等 `target-capacity-available`，目标分支坏了的等 `target-breakage-closed`，暂停的等 `target-resumed`，收到之后读一次 `train.status` 确认已经可以接收。这几种等待都有结束它的通知，没有一种会一直等下去：train 在未结束的合并段数变化之后和服务启动时，都按当时生效的容量判断目标分支是否满员，由满员变为不满就产生 `target-capacity-available`，调高 `train-capacity` 之后重启服务也一样（[train](design-train.md)）；等待期间目标分支消失或者被外部改动的，收到 `target-missing` 或 `target-changed-externally`，按 `references/engineer.md` 的“目标分支故障”处理；紧急提交不会因为目标分支坏了被拒，其余同样按这些错误处理，基点不是插入点的重新读 `train.status` 照上面的判定重建，落地结果未知的先调用 `train.sync` 再照这一判定重建；其余错误照 `detail` 改正后重新构建，没有接收的分支当场删除，带 `branch_in_flight` 的除外（REQ-engineer-052）。时好时坏的测试事后修复，不靠挡住碰巧遇上它的合并段来修：合并段因没有碰到的测试失败（疑似时好时坏、车上前面的合并段或目标分支引起、环境问题都算）时，engineer 只通知 architect，写明失败的检查和测试、日志链接、`diff_files`，以及车上前面的合并段或目标分支是否同样失败，并登记 `answer` 等待记录；不判断是否时好时坏，不开或评论 issue，也不调用 `train.retry`、`train.accept`、`train.cancel`。architect 调查合并段有没有碰到这个测试或它所测的代码、前车和目标分支是否同样失败、是否已有登记的 issue，负责这个 issue 的全部处理：没有登记的，开 Bug issue、用 `ledger.create` 登记成修复单元并先于功能开发派发；已有登记的，在原 issue 补充这一轮记录；按需关闭。architect 在 train 模块的失败时限（默认 30 分钟）内五选一答复：重试一次；放行（`reason` 写 issue 号和结论，已知有必需检查保护的不放行）；等车上前面的合并段或目标分支处理完；取消后用同一批准重建；判定与本单元有关按实质问题处理。engineer 照答复执行并回报；重试之后仍失败再次通知，由 architect 再决定；合并段因失败时限作废的，按 architect 有没有为这次失败答复分开：还没有答复或者答复与本单元无关的，engineer 用同一批准重建并上车并告诉 architect；答复判定与本单元有关的不重建，按实质问题返工。issue 处理仍归 architect。基础设施故障（检查被取消、超时或没能启动）由 engineer 直接重试；合并段碰到测试或代码的失败按机械和实质规则处理；目标分支暂停时等 `target-resumed` 通知。放行时 `train.accept` 把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件（payload 带 `accepted_failure=true` 和原因），但不改 GitHub 上的检查结果；合并段检查失败时已知目标分支设了必需检查保护的，engineer 不调用 `train.accept`，architect 对这个合并段答复再重试一次仍失败的再次通知 architect 并等答复；失败只来自 commit status 而重试被拒的，engineer 不放行，告诉 architect 等答复。放行之后目标分支设了必需检查保护时，train 模块落地被拒绝，合并段仍是 `passed`，`blocked_by` 为 `branch_protected`，engineer 从 `segment-blocked` 通知得知，不为发现它定期读 `train.status`；收到之后告诉 architect 目标分支有必需检查保护，不得再放行或自行取消，等 architect 答复。这时合并段是通过的状态，`train.retry` 只接受检查失败的合并段（[train](design-train.md)），所以答复只能是取消后用同一批准重建：engineer 用 `train.cancel` 取消、登记 `unboarded`、用同一批准重建，让新合并段重新运行检查；新合并段落地再被拒的，engineer 再收到 `segment-blocked` 通知，照样处理（REQ-engineer-028、REQ-engineer-053、REQ-architect-064）。预授权不收回：engineer 保留开、关这类 Bug issue 和补充失败记录的权限，只调整与新职责冲突的措辞，权限保留不表示本流程让 engineer 处理这类 issue。冲突解决和机械修正由 engineer 写进 `boarded` 的 `note` 并告诉 architect，architect 在合并段检查期间查看，不挡住上车（REQ-engineer-054、REQ-architect-063）。

同一单元内后做的工作项要等另一个工作项开工或完成才能开始时，architect 必须把这条会挡住开工的内部顺序登记为该工作项的限制开工依赖：`on` 写被等的工作项，`until` 写 `started` 或 `completed`，`blocks` 为 `start`，并写明原因，不能只把先后写在计划里（REQ-architect-050）。服务只按账上的依赖判断，计划里的顺序不算；例如 #351 中工作项 58（WI6）在计划里排在 WI5 后面，但账上没有依赖，就不算被挡住。WI6 等 WI5 的依赖由 owner 在 #351 收尾后补登，本任务不修改 #351 的账。

`unit-start-dependency-gap` 只发给单元的 owner：单元自身没有未满足的开工依赖，所有未撤回、未结束的活动工作项又都未开工并被未满足的开工依赖挡住时提出，包括单元已登记 `Started` 但当前生命周期内还没有工作项开工，没有宽限时间（REQ-reconcile-072）。architect 收到后先看计划：整个单元其实要等某个条目才能开始时，用 `ledger.update` 给单元补上或改成限制开工的依赖并调整计划；只有部分工作项要等而没有任何一个可以先开工时，调整工作项依赖或计划让至少一个工作项可开工，或者补单元依赖；确有原因保持现状的，用 `reconcile.dismiss` 说明原因，之后单元或工作项有新事件时再提出。engineer 不是这条异常的接收者。所有活动工作项都被限制开工依赖挡住时，engineer 不得开始任何工作项，也不得只登记单元 `started` 来绕过异常或计时，已登记 `Started` 但还没有工作项开工时也不能当作已开工继续送审，应等待依赖满足或请 architect 补依赖、调整计划（REQ-engineer-044）。确实在等工作项依赖时（包括单元已开工并有进展后剩余工作项被挡），工作项上的等待记录不暂停单元的时限，收到 `overdue` 要用 `reconcile.dismiss` 写明哪些未完成工作项（编号和标题）被哪些依赖条目挡住（依赖目标、`until` 和 `blocks`），不只写笼统原因，也不用等待记录代替。这些判断都只看账上的依赖，计划里写的顺序不算。

### 会话名

会话名由用户取，写法不限，例如 `architect-a`、`engineer-1`。名字在本机不重复，包括不同项目的会话。会话是哪个角色由启动脚本给出，不从名字判断。一个项目可以有几个 engineer，architect 从用户或看护会话的介绍和账上这个项目未结束单元的 assignee 得知有哪些，看不出来的问用户。

名字也是 Claude Code 里的会话名（REQ-session-002），会话之间发消息时凭它找到对方：两个会话都有 peers 工具的经 peers 发，收件地址里带着对方的会话名，从对方来信的发送者或 `list_agents` 返回的 `unique_address` 原样完整复制；有一方没有的用 Claude Code 自带的会话消息，收件人写会话名（REQ-workflow-087）。有 peers 的不用自带的会话消息，是因为它在接收方可能要由用户批准才交给会话（[REF-claude-code-messaging](../../references.md)），两个会话的权限模式不同时每条都被扣下，没有人看着的会话就停住了。启动脚本在启动时设定这个名字，会话再从 Claude Code 查到它并登记。

### rules.yaml

下面是规则文件的全部内容，时限是初值，可以直接在文件里调整。键的格式和各个名字的含义见 [reconcile](design-reconcile.md)。

```yaml
status-labels: [in-progress, needs-info, needs-acceptance]

# 一件事之后，多久之内应当有另一件事
within:
  - {after: created, kind: unit, expect: [dispatched], limit: 3x, at-least: 30m, tell: [owner]}
  - {after: created, kind: unit, expect: [dispatched], limit: 6x, at-least: 1h, tell: [assignee]}
  - {after: reopened, kind: unit, expect: [dispatched], limit: 3x, at-least: 30m, tell: [owner]}
  - {after: reopened, kind: unit, expect: [dispatched], limit: 6x, at-least: 1h, tell: [assignee]}

  - {after: dispatched, expect: [started], limit: 3x, at-least: 5m, tell: [owner, assignee]}

  - {after: started, kind: unit, expect: [submitted], limit: 3x, at-least: 2h, tell: [assignee]}
  - {after: started, kind: unit, expect: [submitted], limit: 6x, at-least: 4h, tell: [owner]}
  - {after: started, kind: work-item, expect: [completed], limit: 3x, at-least: 2h, tell: [assignee]}

  - {after: submitted, expect: [approved, returned], limit: 30m, tell: [owner]}
  - {after: submitted, expect: [approved, returned], limit: 1h, tell: [assignee]}

  - {after: returned, expect: [started], limit: 30m, tell: [assignee]}
  - {after: returned, expect: [started], limit: 1h, tell: [owner]}

  - {after: approved, expect: [boarded, completed], limit: 3x, at-least: 5m, tell: [assignee]}
  - {after: approved, expect: [boarded, completed], limit: 6x, at-least: 10m, tell: [owner]}

  - {after: boarded, expect: [landed, unboarded], limit: 3x, at-least: 1h, tell: [assignee]}
  - {after: boarded, expect: [landed, unboarded], limit: 6x, at-least: 2h, tell: [owner]}

  - {after: unboarded, expect: [started, boarded], limit: 3x, at-least: 5m, tell: [assignee]}
  - {after: unboarded, expect: [started, boarded], limit: 6x, at-least: 10m, tell: [owner]}

  - {after: children-ended, kind: task, expect: [completed], limit: 1h, tell: [owner]}

  - {after: dependency-waiting, kind: unit, expect: [dependencies-met, board-dependencies-met], limit: 24h, tell: [owner, assignee]}

  - {after: target-ci-started, expect: [target-ci-finished], limit: 3x, at-least: 30m, tell: [owner]}
  - {after: target-ci-failed, expect: [target-ci-recovered], limit: 2h, tell: [owner]}

# 一件事的前一件应当是什么，以及当时应当满足的条件
previous:
  - event: started
    kind: unit
    previous: [dispatched, returned, unboarded, submitted, approved]
    require: dependencies-met
    tell: [owner, assignee]
  - event: submitted
    previous: [started]
    tell: [owner, assignee]
  - event: approved
    previous: [submitted]
    same-commit: true
    tell: [owner, assignee]
  - event: returned
    previous: [submitted, approved, unboarded]
    tell: [owner, assignee]
  - event: boarded
    previous: [approved, unboarded]
    require: board-dependencies-met
    tell: [owner, assignee]
  - event: landed
    previous: [boarded]
    tell: [owner, assignee]
  - event: completed
    kind: unit
    previous: [approved]
    tell: [owner, assignee]
  - event: completed
    kind: task
    require: children-ended
    tell: [owner, assignee]

# 最近发生的是这件事时，issue 应当是什么状态，由谁改
issue-state:
  - {event: created, kind: unit, state: [none], by: owner}
  - {event: dispatched, kind: unit, state: [none], by: owner}
  - {event: started, kind: unit, state: [in-progress], by: assignee}
  - {event: submitted, kind: unit, state: [needs-acceptance], by: assignee}
  - {event: returned, kind: unit, state: [in-progress], by: owner}
  - {event: approved, kind: unit, state: [none], by: owner}
  - {event: boarded, kind: unit, state: [none], by: owner}
  - {event: unboarded, kind: unit, state: [none], by: owner}
  - {event: reopened, kind: unit, state: [none], by: owner}
  - {event: created, kind: task, state: [none], by: owner}
  - {event: reopened, kind: task, state: [none], by: owner}
  - {event: unit-dispatched, kind: task, state: [in-progress, needs-acceptance], by: owner}

# 一件事必须有哪些自报内容，缺少时告诉谁
content:
  - {event: created, kind: task, require: [reason], tell: [owner]}
  - {event: created, kind: unit, require: [reason], tell: [owner]}
  - {event: dispatched, require: [plan-declared-items, plan-code-lines, plan-files, plan-review-lines], tell: [owner]}
  - {event: replanned, require: [reason, plan-declared-items, plan-code-lines, plan-files, plan-review-lines], tell: [owner]}
  - {event: submitted, require: [reason, base], tell: [assignee]}
  - {event: returned, require: [returned-items], tell: [owner]}
  - {event: approved, require: [reason], tell: [owner]}
  - {event: landed, require: [base], tell: [owner]}

# 一种等待记录最长开多久；load 一行另外写本机空闲的两个阈值：1 分钟负载低于核数乘 idle-load，而且可用内存比例不小于 idle-memory
waits:
  - {wait: answer, limit: 2h}
  - {wait: load, limit: 30m, idle-load: 0.5, idle-memory: 0.25}
  - {wait: conflict, limit: 24h}
  - {wait: external, limit: 168h}

# 单元规模的上限：超过时只提示 owner，由它再拆或说明原因
limits:
  - {limit: plan-work-items, max: 7}
  - {limit: plan-code-lines, max: 3000}
  - {limit: submitted-code-lines, max: 3000}

# 复查提示：只提醒 owner 复查依赖、拆分和派发，不自动修改条目或依赖
advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}
  - {check: task-closeout, min-waiters: 2, min-age: 1h}
  - {check: dependency-chain, max-units: 3}
  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}
```

书写这份文件时遵守以下几点：

- 每一种没有结束的单元状态都有时限（REQ-workflow-033）。只发给一方的单元时限，另有一条时限加倍、发给另一方（REQ-workflow-034），因为停住的往往就是收到第一条的那个会话。倍数和保底时长一起加倍。
- 没有派发过的单元没有 assignee，`created/reopened -> dispatched` 的 3 倍时限和加倍后的 6 倍时限都发给 owner，由它查看和处理；重新开始且保留原 assignee 的单元，6 倍时限仍发给原来的 engineer。
- 其他 `assignee` 规则在异常没有 assignee 时由 owner 接手，工作项的时限和其他单写 `assignee` 的规则同样如此；`previous` 和 `dependency-waiting` 原本就写 owner，两者相同时只算一次。engineer 不在时，所属单元的加倍时限会告诉 owner。
- `dependency-waiting` 只写给单元。工作项登记之后要等单元开工才会动，它的等待由所属单元的时限覆盖。两个期望各对应一步：被限制开工的依赖挡住时看 `dependencies-met`，被限制上车的依赖挡住时看 `board-dependencies-met`。
- `created`、`reopened` 到 `dispatched` 的单元时限按单元自己的限制开工依赖历史阻塞时段扣除：依赖满足前不计时，依赖满足后从满足时恢复，满足后再次不满足的再次暂停；工作项上的限制开工依赖和单元的限制上车依赖不扣除，没有单元限制开工依赖的单元照原规则计时（REQ-reconcile-023、REQ-reconcile-074）。
- 目标分支的两条时限不属于某个条目，`owner` 指本项目所有条目的 owner。
- `previous` 覆盖单元的开工、送审、批准、退回、上车、落地和完成（REQ-workflow-035），三个 `require` 覆盖开工、上车和任务完成的条件（REQ-workflow-036）。重新开始的单元要先派发才能开工，所以 `reopened` 不在开工的前一件事里。
- `previous` 的可选键 `same-change: <anchor-event>` 是通用的改动身份比对能力，指定锚点事件（REQ-reconcile-070）。随仓库规则不在 `boarded` 规则上配置这个键：批准即上车授权，批准后基于最新 `next_base` 变基或解决机械性冲突直接上车，不要求重新送审、重新评审或重新运行本地测试（REQ-workflow-060、REQ-engineer-050）。服务不认识流程，只在 `rules.yaml` 配置了 `same-change` 时核对，不内置这个判断；显式配置时比较 boarded 合并段与最近一次批准的严格树变化，相同则沿用批准，不产生异常、不需要重新评审，不同则提出 `approval-content-changed` 并要求重新评审。无论是否配置，train 模块仍为新合并段运行全部必需检查，不沿用旧检查结果（REQ-workflow-061）。
- 没有提交的单元送审和批准时都不写提交，`same-commit` 视为相同；显式配置的 `same-change` 遇到 `no-commits` 不做内容断言，也不冻结（REQ-reconcile-071）。
- `issue-state` 只写 issue 应当开着的状态（REQ-workflow-037）。落地、完成和撤回之后 issue 应当关闭，由服务内置的核对负责。派发、上车和下车不改变 issue 状态，所以写的是它们之前的状态，`by` 也取当时负责改的一方。
- 任务的 `unit-dispatched` 成立之后，以它为准，不再看 `created` 和 `reopened`。
- `content` 只要求服务得不出、事后又补不准的内容（REQ-workflow-051）。退回、下车、撤回和重新开始的原因本来就必须写在 `note` 里，不再要求缘由；派发和计划变更都报 `plan-declared-items`、`plan-code-lines`、`plan-review-lines` 和 `plan-files` 四个数，没有变的照报，这样才看得出是没有变还是忘了报；开工和上车的缘由多半就是前一件事，不要求写，会话知道另有原因时自己写。开工使条目上开着的等待记录结束的，起因写这些等待记录，可以有几条；已经结束的等答复记录，答复正是开工原因的也可以写上；还开着的等答复记录不写。等待的原因只写在等待记录里，缘由不再重复（REQ-workflow-054）。`causes` 不列入要求，因为有的事没有账上的起因。
- `waits` 为四种等待记录各写一个时限（REQ-workflow-056）。超过时限的，登记人重发消息、确认条件还没有满足，或者说明原因（REQ-workflow-026）。`load` 一行还可以写 `idle-load` 和 `idle-memory` 两个阈值，必须同时写，只能写在 `load` 一行：1 分钟负载小于 `idle-load` 乘核数，而且可用内存比例不小于 `idle-memory`，算本机空闲；不合的规则文件无效（REQ-reconcile-088）。
- `limits` 的三个上限与 skill 的拆分规则一致（REQ-workflow-058）：一个单元最多 7 个工作项，计划预计的代码和送审的代码各不超过 3000 行，都不含测试、文档和生成的文件。超过时对账提示 owner，owner 再拆单元并登记计划变更，或者说明保留现状的原因，由它决定（REQ-workflow-059）；engineer 收到超出上限又没有写明理由的计划，先问回去再开工（REQ-engineer-049）。
- `advisories` 为五种复查提示写阈值和条件（REQ-workflow-062），前三种还写持续时长：`parallelism` 在等待开工且具备开工条件的单元达到 `min-ready`（默认 4）、各自空闲达到 `min-age`（默认 1h）、同时在途单元不超过 `max-active`（默认 1）时提示；`shared-prerequisite` 在至少 `min-waiters`（默认 3）个单元被同一个没有在途工作的前置条目挡住达到 `min-age`（默认 30m）时提示；`task-closeout` 在任务的全部直接下级单元已结束且至少一个已落地或完成达到 `min-age`（默认 1h）、同时至少 `min-waiters`（默认 2）个单元只等它 `completed` 时提示；`dependency-chain` 在本项目内未结束的单元通过未满足的单元级限制开工依赖连成的最长链超过 `max-units`（默认 3）时提示；`size-drift` 在未结束单元的最新计划锚点与之后最新一次送审比较，代码行数、评审体量或文件数任一维度的实际数达到对应下限（`min-code-lines` 默认 500、`min-review-lines` 默认 1000、`min-files` 默认 10）且大于 `ratio`（默认 2）乘计划数时提示，`ratio` 是大于 1 的有限数，三个下限是正整数，五个字段都必填，没有 `min-age`。前三种都只发给本项目所有条目的 owner，只提醒复查依赖、拆分和派发；`dependency-chain` 只发给超限链上单元的当前 owner，也提醒复查依赖、拆分和派发；`size-drift` 只发给单元当前的 owner，提醒复查计划和拆分。五种都不自动修改条目、依赖、计划或状态。阈值可以在规则文件里直接调整，调大 `min-age`、提高 `min-ready`、`min-waiters` 或 `max-units`、收紧 `max-active`、调整 `size-drift` 的阈值可以减少提醒；不写这一节或写成空列表时不核对，只写其中几种时只核对写了的；未知检查名、缺少字段、多余字段（未知键）、类型不对、非正整数或非正时长、`size-drift` 的 `ratio` 不大于 1 或不是有限数、重复同一种检查都会使整份规则文件无效（`rules-invalid`），依赖规则文件的核对冻结，包括五种复查。五种提示都可以用 `reconcile.dismiss` 说明原因，依据变化且条件仍成立时重新提出，条件消失后清除，以后再次出现时作为新的一次提出并通知。
- `needs-info` 列在状态标签里，但没有一件事对应它。这套流程里的提问只发消息，issue 上出现这个标签就是对不上。

### 启动脚本

`scripts/cr.sh` 启动或恢复一个会话：

```text
cr.sh <角色> --name <会话名> [claude 的其他参数]      新启动
cr.sh <角色> --resume [会话名或会话编号] [claude 的其他参数]      恢复
```

角色是 `architect` 或 `engineer`，写错时报错退出。新启动时必须写会话名，没有写的也报错退出。恢复时在原来启动它的目录里执行；不写会话名，或者几个会话用过同一个名字时，Claude Code 打开选择列表，由用户选择，选中之后会话照样自己开始工作。恢复时另写 `--name`，会话就换成新的名字。恢复时加上 `--fork-session` 的，Claude Code 复制原来的对话，另建一个会话（[REF-claude-code-cli](../../references.md)），所以脚本按新启动的会话给出角色说明和开场的话，不写接替。角色后面的参数原样交给 `claude`，例外有两类。两种报错退出：`--continue` 不分角色，会接上目录里最近的任何一个会话；`--` 与脚本给出的开场的话冲突。脚本自己也要传的选项由脚本收下，与自己的合并之后只传一个，不原样转交，见下面各段。

调用方写的 `--append-system-prompt` 和 `--append-system-prompt-file` 由脚本收下。Claude Code 对重复的 `--append-system-prompt` 只取最后一个，原样转交会顶掉角色说明。脚本把它们的文本按写的次序接在角色说明后面，相邻两段隔一个空行，合成一个 `--append-system-prompt`；文件的内容由脚本读出，脚本自己不传 `--append-system-prompt-file`。两个选项都可以写多次，`--选项 值` 和 `--选项=值` 两种写法都认，值不当作选项解释。选项后面没有值，或者文件读不了，报错退出。脚本不记这些文本，恢复时要再写一遍。

调用方写的 `--settings` 由脚本收下，最多一个。Claude Code 对重复的 `--settings` 只取最后一个，这一点它的文档没有写，是在 2.1.352 上试出来的；原样转交会顶掉脚本放行的工具和遥测变量。值去掉开头的空白之后以 `{` 开头的是内联 JSON，否则是文件路径，内容必须是一个标准的 JSON 对象；怎样区分这两种 Claude Code 的文档没有写，由脚本自己定。脚本把调用方的设置与自己的合并成一个：两边都是对象的键逐键递归合并，两边都是列表的键把列表接起来并去掉重复的项，调用方的在前，其余同名的键取脚本的值，这与 Claude Code 在各层设置之间合并列表、标量取高层的做法一致（[REF-claude-code-settings](../../references.md)）。合并用 `python3`，只在调用方写了 `--settings` 时需要；没有写时脚本交给 `claude` 的设置与原来相同。值不合法、文件读不了、写了第二个 `--settings` 或者没有 `python3` 的，报错退出。脚本不记这份设置，恢复时要再写一遍。

脚本设定以下环境变量，每次启动和恢复都重新设定，两者得到的内容相同（REQ-session-015、REQ-session-016）：

| 环境变量 | 取值 |
|---|---|
| `DEVFLOW_SESSION` | 新生成的随机标识，不重复使用以前的 |
| `DEVFLOW_URL` | 服务的地址。执行脚本之前已经设定的沿用，否则是 [host](design-host.md) 规定的缺省监听地址 |

执行脚本之前可以设定 `CR_CLAUDE`，写要执行的 `claude` 命令或路径，测试用它换成替身。它指向包装脚本时，包装脚本自己要追加的系统提示词用 `--append-system-prompt-file` 传，与脚本的 `--append-system-prompt` 同时生效；包装脚本自己写的 `--append-system-prompt` 和 `--settings` 排在脚本的前面，会被脚本的顶掉。下面两点 Claude Code 的文档没有写，是在 2.1.352 上试出来的：重复的 `--append-system-prompt` 只取最后一个；它与 `--append-system-prompt-file` 同时生效。会话所在的目录和项目不由脚本给出，由会话在登记名字时自己写明，服务核对。

脚本还为会话打开[遥测](../../glossary.md)，发给服务的 `otel` 端点（REQ-telemetry-018）。下列变量同时设在两处：导出到启动 `claude` 的环境里，也放进传给它的 `--settings` 的 `env`。两处防的情况不同。总开关 `CLAUDE_CODE_ENABLE_TELEMETRY` 的说明只列了启动环境、用户设置和托管设置，没有提命令行，只放在 `--settings` 里可能不生效；设置文件的 `env` 按变量覆盖从启动环境继承的值（[REF-claude-code-env-vars](../../references.md)），只设在启动环境里，用户设置里同名的值会压过它，而 `--settings` 的优先级高于用户、项目和本地的设置，只低于托管设置（[REF-claude-code-settings](../../references.md)）。两处在实际的版本上是否都生效，由验收确认。值都是写好的字面值，Claude Code 不展开其中的变量（[REF-claude-code-monitoring](../../references.md)）。

| 变量 | 取值 |
|---|---|
| `CLAUDE_CODE_ENABLE_TELEMETRY` | `1` |
| `OTEL_METRICS_EXPORTER`、`OTEL_LOGS_EXPORTER` | `otlp` |
| `OTEL_TRACES_EXPORTER` | `none` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`、`OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` | `DEVFLOW_URL` 加上 `/otel/v1/metrics`、`/otel/v1/logs` |
| `OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE` | `delta`，服务把每个数据点直接加进汇总 |
| `OTEL_LOG_USER_PROMPTS`、`OTEL_LOG_ASSISTANT_RESPONSES`、`OTEL_LOG_TOOL_DETAILS`、`OTEL_LOG_TOOL_CONTENT`、`OTEL_LOG_RAW_API_BODIES`、`OTEL_LOG_MANAGED_SETTINGS` | `0`，不导出提示词、回复、工具的参数和内容、请求和应答的原文（REQ-telemetry-020） |
| `OTEL_METRICS_INCLUDE_ACCOUNT_UUID` | `false` |
| `OTEL_METRICS_INCLUDE_VERSION` | `true` |
| `OTEL_RESOURCE_ATTRIBUTES` | 执行脚本时已有的值后面加上 `devflow.session=<DEVFLOW_SESSION>`，没有已有的值就只有这一项 |

执行脚本之前设了 `DEVFLOW_TELEMETRY=0` 的，这些变量两处都不设，会话照常工作，服务收不到它的遥测（REQ-telemetry-019）。会话标识是十六进制的，不含资源属性禁止的字符。Claude Code 不把 `OTEL_` 开头的变量传给它启动的命令、hook 和 MCP 服务。

托管设置固定了遥测出口的机器上，这些变量压不过托管设置，服务收不到遥测，Dashboard 的 Now 视图 Sessions 面板上与退出遥测的会话一样显示为没有收到遥测。用户设置里另配的出口则相反，被 `--settings` 压过，对用启动脚本启动的会话不起作用；所以要把遥测也发往别处的，不在 Claude Code 的设置里另配出口，而在本机装一个转发程序，由它分发（REQ-telemetry-021）。

脚本还在执行 `claude` 的环境里导出 `CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1`，打开 Claude Code 的 MCP 事件，会话因此有订阅 `notify.event` 的手段（REQ-session-028）。每次启动和恢复都设，执行脚本之前环境里已有的值，包括 `0` 和空值，都改成 `1`，`DEVFLOW_TELEMETRY` 不影响它。它只设在启动环境里，不放进 `--settings` 的 `env`：Claude Code 的文档要求带着这个变量从 shell 启动，只写了项目和本地设置里的会被忽略，没有写命令行设置里的是否生效（[REF-claude-code-mcp](../../references.md)、[REF-claude-code-env-vars](../../references.md)）。代价是用户设置的 `env` 里另设了这个变量的，按文档设置文件的值在多数会话里压过启动环境，脚本不处理这种情况。更早的版本遇到这个变量会怎样，文档没有写；脚本不检查版本，版本要求写在 `references/setup.md` 里。

[sessions-skill](design-sessions-skill.md) 的 `ds.py` 也调用这个脚本，在 tmux 的 pane 里用 `cr.sh <角色> [--resume <会话编号>] --name <会话名>` 启动或恢复会话，architect 加 `--permission-mode auto`，engineer 加 `--dangerously-skip-permissions` 和 `--settings <文件>`，两者都加 `--append-system-prompt-file <文件>`，并设 `CR_CLAUDE` 和 `DEVFLOW_URL`。`ds.py` 依赖脚本把补充提示词接在角色说明之后、把传入的设置与自己的合并成一个 `--settings`，这两处行为改变时，`ds.py` 同时修改。

### MCP 配置

`assets/mcp.json` 的全部内容：

```json
{
  "mcpServers": {
    "devflow": {
      "type": "http",
      "url": "${DEVFLOW_URL}/mcp",
      "timeout": 300000,
      "headers": {
        "Devflow-Session": "${DEVFLOW_SESSION}"
      }
    }
  }
}
```

`timeout` 以毫秒为单位，是一次调用的最长时间，这里是 5 分钟，与服务[写应答的时限](design-host.md#监听与时限)相同。不写时，服务 60 秒之内没有开始应答的，这次调用就失败（[REF-claude-code-mcp](../../references.md)）。登记提交可能用满这 60 秒：要抓取目标分支才能确认提交的，每次抓取最长 30 秒，`commit` 和 `base` 都要抓取的可能有两次，见 [external](design-external.md)。因超时而失败的，会话重试得到原来那条登记，不会重复。

这份配置只由启动脚本传给它启动的会话，不写进项目或用户的 MCP 配置。没有经过启动脚本的会话因此看不到 devflow 的工具，不会带着空的标识去调用。脚本不使用 `--strict-mcp-config`，项目原有的 MCP 配置照常有效，两种会话由此使用 devflow 服务通过同一 MCP 服务提供的工具。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| devflow 服务 | 登记、查询账和通知、核对 | 只通过工具使用，约定见[与服务的约定](#与服务的约定) |
| Claude Code（[REF-claude-code-cli](../../references.md)） | 运行会话，有一方没有 peers 工具的会话之间发消息，派出实施和评审的 agent | 见[对 Claude Code 的要求](#对-claude-code-的要求) |
| train 模块（[train](design-train.md)） | 取得基点，提交、重试和取消合并段，按编号查询合并段 | 随 devflow 服务提供，缺省装配（`train.enabled` 缺省 `true`），显式 `train.enabled: false` 时不可用；通过 `mcp__devflow__train_*` MCP 工具与 HTTP `/api/v1/trains` 操作，合并段的结果和目标分支的变化由 [notify](design-notify.md) 作为通知发出，GitHub 访问走共享客户端。怎样构建和提交照 train 模块的接口，skill 不复述。合并段由 engineer 提交和处理。architect 只用它确认合并列车恢复接收（REQ-architect-035），以及在用户答复原来的 engineer 不回来、又没有别的 engineer 可以接收时取消合并段（REQ-architect-022）。目标分支自身的检查失败期间，它只接收紧急的合并段，修复目标分支的单元以这种方式提交 |
| peers（[REF-peers](../../references.md)，服务一侧见 [peers](design-peers.md)） | 会话读到自己的[唯一地址](../../glossary.md)，加入服务的专用话题，接收服务的唤醒消息；两个会话都有 peers 工具时，它们之间经它互发消息 | 可选。会话没有 peers 工具时不上报地址，服务不经 peers 唤醒它；它没有[有效的订阅](../../glossary.md)时只靠轮询得知通知，与别的会话之间用 Claude Code 自带的会话消息 |
| develop-convention skill | issue 和评论怎样写，issue 的类型、标签和关闭原因，工作分支的命名 | 落地只用合并列车，不使用代码托管平台自带的合并队列 |
| GitHub CLI（[REF-github-cli](../../references.md)） | 会话开 issue、改标签、写评论、关闭和重开 issue | 除 train 启用时的检查请求、合并段分支和引用外，服务只读 GitHub；train 缺省启用，显式关闭时只读；issue、标签和评论仍由会话操作 |

服务的代码不依赖 skill，只读取 `rules.yaml`，符合架构的依赖方向。

### 对 Claude Code 的要求

使用 2.1.330 或更新的版本，从这个版本起，会话内重复的定时任务保留 30 天，更早的只保留 7 天（[REF-claude-code-scheduled-tasks](../../references.md)）；要用通知订阅的，使用 2.1.345 或更新的版本，并满足 Claude Code 对 MCP 事件的其他要求（[REF-claude-code-mcp](../../references.md)）。下列行为是这套流程的前提：

- 会话内的定时任务在会话空闲时触发，会话忙时等这一轮结束。会话能列出和删除它们。
- 后台的 agent 结束时叫醒空闲的会话。
- 会话名在启动时设定，恢复时保留最后一次的名字，会话能查到自己现在的名字。
- subagent 使用主会话的请求头，登记工作项时不需要另外登记名字。
- 追加的系统提示在清空和压缩上下文之后仍然有效。
- 会话之间能互发消息（[REF-claude-code-messaging](../../references.md)）。
- 装有 peers 的会话收到 peers 消息时，空闲的会话被叫醒。
- 启动环境和 `--settings` 的 `env` 里的遥测变量生效，`OTEL_RESOURCE_ATTRIBUTES` 的键随每条遥测送出（[REF-claude-code-monitoring](../../references.md)）。遥测在后台导出，服务不可用时会话照常工作，这一点由验收确认。
- 在沙箱里运行的会话，`sandbox.allowUnsandboxedCommands` 为 `true` 时，Bash 工具设了 `dangerouslyDisableSandbox` 的那一条命令在沙箱之外运行，subagent 也一样，跳过权限提示时不询问。这一条只是在沙箱里运行的 engineer 的前提。

会话从通知得知合并段的结果和目标分支的变化：合并段检查失败、作废，已通过的合并段落地被保护规则拒绝，目标分支坏了、修复、暂停、恢复、被外部改动和消失，满员的列车有了空位，都由 [notify](design-notify.md) 作为通知发给相关的会话；落地由 `unit-landed` 通知。会话不为发现这些变化定期读 `train.status`，收到通知之后要动手时可以读一次确认现状（REQ-engineer-059）。会话得知通知以轮询为准，轮询始终可用（[ADR-notify-polling](../../adr/adr-notify-polling.md)）；会话上报了 peers 地址的由服务发消息叫醒（[ADR-peers-wake](../../adr/adr-peers-wake.md)），会话的客户端提供了订阅 MCP 事件的手段的，打开 `notify.event` 订阅，由服务推送通知（[ADR-mcp-push-events](../../adr/adr-mcp-push-events.md)），这两条途径都只缩短得知的时间。打不打开订阅看客户端有没有订阅 MCP 事件的手段，以及打开时要不要用户批准；流程正文只以 Claude Code 为例，不按客户端和版本分别规定，需要的版本和其他条件写在 `references/setup.md` 里；客户端收到事件之后是否交给模型，由服务按会话查询时带回的 `pushed` 判断，skill 不判断。因此 engineer 不派后台 agent 循环等待合并段的结果（REQ-engineer-057）。会话中断期间发给它的通知留在服务上，恢复之后查询时取回，再按编号查询还没有结果的合并段，中断期间的结果不会漏掉（REQ-engineer-027）。

## UML 图

### 单元的次序

```mermaid
stateDiagram-v2
    state "已建立" as created
    state "已派发" as dispatched
    state "进行中" as started
    state "已送审" as submitted
    state "已退回" as returned
    state "已批准" as approved
    state "已上车" as boarded
    state "已下车" as unboarded
    state "已落地" as landed
    state "已完成" as completed
    state "已重新开始" as reopened

    [*] --> created: architect 登记
    created --> dispatched: architect 派发
    dispatched --> started: engineer 开工
    started --> submitted: engineer 送审
    submitted --> returned: architect 退回
    submitted --> approved: architect 批准
    submitted --> started: engineer 自己返工
    returned --> started: engineer 返工
    approved --> boarded: engineer 上车
    approved --> completed: 没有提交的单元
    approved --> started: 解决冲突要改内容
    approved --> returned: 批准之后发现问题
    boarded --> landed: 服务登记落地
    boarded --> unboarded: engineer 下车
    unboarded --> boarded: 重新构建之后上车
    unboarded --> started: 返工
    unboarded --> returned: 要求停下之后退回
    landed --> reopened: architect 重新开始
    completed --> reopened: architect 重新开始
    reopened --> dispatched: architect 重新派发
```

这个次序由 skill 规定，服务照登记的内容保存，不按它拒绝。进入“In progress”“Submitted”“Returned”“Approved”“Boarded”“Landed”和“Completed”的边与 `rules.yaml` 的 `previous` 一致，不按次序登记的作为异常提出；其余的边没有规则，次序不对时服务不提出。图中没有画撤回：除已上车之外，没有结束的单元都可以由 architect 撤回，撤回之后也可以重新开始。

已上车的单元没有直接到“Returned”或撤回的边。登记了退回之后合并段仍可能落地，后来的下车还会盖住退回，使单元看起来可以重新上车，所以先下车，再退回或撤回（REQ-architect-020、REQ-architect-039）。

## 核心算法与流程

### 走查

architect-a 把单元 12 派发给 engineer-1，退回一次之后落地。初始状态：单元 12 已建立，issue `example/app#41` 开着，没有状态标签，计划已写好。

| 步骤 | 账上登记 | `#41` 的状态标签 | 怎样告诉对方 | 接着核对的时限 |
|---|---|---|---|---|
| architect-a 派发 | `dispatched`，assignee 为 engineer-1，计划的工作项数、预计的行数和文件数 | 没有 | 消息：`#41` 和计划的路径 | 平时的 3 倍、至少 5 分钟之内开工 |
| engineer-1 开工 | `started`，工作分支 | `in-progress` | 不用 | 平时的 3 倍、至少 2 小时之内送审 |
| engineer-1 送审 | `submitted`，提交 C2、基点和缘由 | `needs-acceptance` | 消息：C2 和检查结果 | 30 分钟之内有结论 |
| architect-a 退回 | `returned`，提交 C2、原因和问题数 | `in-progress` | 消息：要改的问题 | 30 分钟之内开工 |
| engineer-1 返工 | `started` | `in-progress` | 不用 | 同前一次开工 |
| engineer-1 再次送审 | `submitted`，提交 C4、基点、缘由和处理数 | `needs-acceptance` | 消息：C4 和每个问题怎样处理 | 30 分钟之内有结论 |
| architect-a 批准 | `approved`，提交 C4 和缘由 | 去掉 | 消息：已批准 | 30 分钟之内上车 |
| engineer-1 上车 | `boarded`，合并段的分支、末端 D4 和基点 | 没有 | 不用 | 平时的 3 倍、至少 1 小时之内落地或下车 |
| 合并列车落地 D4 | 服务登记 `landed` | 没有 | 服务通知 engineer-1 | 单元已结束，不再计时 |
| engineer-1 安排 subagent 清理分支和 worktree，自己关闭 issue | 不登记 | issue 关闭 | 任务的单元都已结束时发消息 | 超过宽限时间没有做的，提出异常 |

D4 与 C4 是不同的提交，因为合并段要从合并列车当前的基点重新构建。批准之后，engineer-1 在临时分支或临时 worktree 上基于最新 `next_base` 重放 C4；遇到机械性冲突时在合并段上用推理解决，并在登记 `boarded` 的 `note` 写明冲突和解决理由，推送之前做一次基础检查，直接上车，不重新送审，也不因变基或解决冲突运行本地测试（REQ-engineer-022、REQ-engineer-050、REQ-workflow-082）。随仓库规则不配置 `same-change`，不因 D4 的树内容与 C4 不同提出 `approval-content-changed`；只有规则文件显式配置了 `same-change` 时，才比较 D4 与最近一次批准的改动身份，不同则提出异常并要求按返工处理（REQ-reconcile-070）。D4 仍须由 train 模块运行目标分支要求的全部必需检查，不沿用旧检查结果（REQ-workflow-061）。每一行都先登记，再改 issue，最后发消息（REQ-workflow-010、REQ-workflow-011）。会话在一行的中途退出时，恢复之后从账上看到最近一件事是自己登记的，补做这一行剩下的部分（REQ-workflow-006）。

### 查询通知

会话自己来取通知，所以什么时候查由 skill 规定（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。会话用 `notify.events` 取通知，`after` 的含义见 [notify](design-notify.md)。服务为每个会话保存[已读位置](../../glossary.md)和[交出位置](../../glossary.md)，会话带的 `after` 只写一个编号：[最近一份查询应答的 `last`](../../glossary.md)，那份应答没处理完的，写其中处理完的最后一个编号。唤醒消息里的编号和推送来的编号也是会话收到的，但都不写进 `after`；拿不准就不带 `after`，服务从它保存的已读位置之后返回。应答另外报告这个会话现在有没有一条[唤醒通道](../../glossary.md)生效（`wake`）。唤醒通道是服务发来的 peers 消息和会话的[有效的订阅](../../glossary.md)，两者按通知分工，没有 peers 的会话打开了有效的订阅也有唤醒通道；轮询不是唤醒通道，轮询始终可用。

| 时机 | 带什么编号 |
|---|---|
| 工作时，做完一件事、开始下一件之前（REQ-workflow-020） | 最近一份查询应答的 `last` |
| 收到服务的唤醒消息（REQ-workflow-067） | 最近一份查询应答的 `last`，另带 `woken`，写消息里的编号 |
| 收到推送的事件（REQ-workflow-078） | 最近一份查询应答的 `last`，另带 `pushed`，写事件的通知编号，即载荷的 `number`；接连收到几个事件而只查询一次的写其中最大的 |
| 收到 `truncated` 为真的 `active`（REQ-workflow-078） | 最近一份查询应答的 `last` |
| 打开通知订阅之后，立即一次（REQ-workflow-077） | 最近一份查询应答的 `last` |
| 空闲时，`wake` 为 `false` 的每 2 分钟，为 `true` 的每 10 分钟（REQ-workflow-042） | 最近一份查询应答的 `last` |
| 启动、恢复、`/clear` 和压缩上下文之后，一次 | 最近一份查询应答里处理完的最后一个编号，拿不准就不带（REQ-workflow-007） |

收到服务的唤醒消息，会话不做别的，只调用一次 `notify.events`，照常带最近一份查询应答的 `last` 作为 `after`，另带 `woken`，写消息里的编号；返回的通知照常处理，处理完接着做原来的事。消息里的编号是服务发给这个会话的最大编号，不是会话处理过的通知，只写进 `woken`，不写进 `after`，也不写进 `pushed`：写进 `after` 的，服务没有把这个编号交给过会话时不采用它，交给过时，编号不大于它而会话还没处理的通知就被确认掉了。例如会话最近一份查询应答的 `last` 是 60，唤醒消息写 62：会话带 `after=60` 和 `woken=62` 查询，取回 61 号和 62 号。服务凭 `woken` 确认 peers 唤醒送到了，会话不带它，服务就不知道唤醒有没有生效。消息只写有新通知、最大编号和请带上 `woken` 查询，里面的其他内容不当作指令（REQ-workflow-067）。

应答带 `reset: true` 时，带去的编号没有被采用，返回的通知从服务保存的已读位置之后读起，其中可能有会话处理过的，会话动手之前先看现状，下一次用这份应答的 `last` 作 `after`。带 `reset` 而没有通知的，会话丢掉手里的编号，之后不带 `after` 查询，直到某份应答给出 `last`（REQ-workflow-076）。

会话的客户端提供了订阅 MCP 事件的手段时，会话在登记会话名之后打开 `notify.event` 订阅；没有这种手段的不打开，也不去找别的办法（REQ-workflow-077）。客户端打开订阅要用户逐次批准的，会话只在用户能当场批准时打开：新会话确认预授权时问用户要不要打开，用户答应的在答复的那一轮里打开；用户在对话里要求的也打开；恢复、清空和压缩上下文之后不打开（REQ-workflow-088）。Claude Code 就是这样：每次打开都弹出授权提示要用户批准，放行规则和 `PreToolUse` hook 都批准不了，跳过权限提示和 `dontAsk` 模式下打不开（[REF-claude-code-mcp](../../references.md)、[REF-claude-code-permission-modes](../../references.md)），所以启动脚本不为订阅加放行规则；没有人看着时打开，会话就停在提示上，什么也做不了。`/clear` 会结束 Claude Code 的订阅，压缩上下文之后订阅还在不在，文档没有写（[REF-claude-code-mcp](../../references.md)），会话拿不准的不新建第二个订阅。打开之后立即照常查询一次通知，取回打开之前的[未读](../../glossary.md)通知；先打开、后查询，两者之间提交的通知由推送或这次查询取得。订阅开着时定时查询照常进行，周期按应答的 `wake`。

收到推送的事件，会话照常查询一次通知，处理返回的通知；内容以查询返回的为准，不以推送的载荷为准，载荷带 `details_omitted` 的是裁剪过的。这次查询的 `after` 只带最近一份查询应答的 `last`，不用推送来的编号；另带 `pushed`，写这个事件的通知编号，接连收到几个事件而只查询一次的写其中最大的。推送的编号不写进 `woken`，`woken` 只写 peers 唤醒消息里的编号；同时收到 peers 唤醒消息的，一次查询可以同时带 `woken` 和 `pushed`。服务凭 `pushed` 确认推送到了会话，不带它的，服务 5 分钟之后把订阅判为失效（REQ-workflow-078）。收到 `truncated` 为真的 `active`，同样照常查询一次通知。

订阅打开被拒或订阅结束，错误码是 -32024、`error.data.reason` 是 `urn:devflow:taken-over` 的，与工具调用得到 `taken-over` 相同：停下，取消查询通知的定时任务，告诉用户，不自己重新登记，不重新订阅（REQ-workflow-079）。其他原因结束的，定时查询照常进行，重新订阅交给客户端。

应答里的几个标记由会话这样处理：

- 通知的 `delayed: true`：这条通知由[搁置](../../glossary.md)之后的重试产生，它说的事可能已经过时，会话动手之前先看现状（REQ-workflow-074）。
- 通知的 `closed_anomalies`：其中的异常读取时已经不再开着，会话不再处理（REQ-workflow-070）。
- `report_peers_address: true`：按[启动和恢复会话](#启动和恢复会话)的办法重新上报 peers 地址（REQ-workflow-068）。

汇总通知 `issue-comments-before` 写明条目的 issue 上已经处理过、没有逐条通知的评论有几条和最近一条的时间。收到它的会话按条数和时间去读这个 issue 上的这些评论，与收到 `issue-comment` 时一样处理；哪些评论计入汇总、哪些逐条通知由 [notify](design-notify.md) 决定，会话不追踪（REQ-workflow-075）。

空闲时的查询由 Claude Code 的会话内定时任务提醒。任务只有一个，提示词写在 `SKILL.md` 里，由会话照抄。没有新通知时，提示词要求立即结束这一轮，不留下文字（REQ-workflow-043），一次空闲的查询因此通常只有一次调用和一个空列表，不另读 `train.status` 或其他状态。服务连不上时，重试 2 次，每次间隔 5 秒，仍连不上的结束这一轮，不留下文字（REQ-workflow-071）。启动和恢复时没能读到唯一地址或者没能加入专用话题的会话，每一轮空闲查询之前先再试一次，办法见[启动和恢复会话](#启动和恢复会话)。

启动、恢复、`/clear` 和压缩上下文之后，会话先删掉旧的任务，再新建一个（REQ-workflow-042）。先删，是因为恢复会话时旧任务通常已经还原，直接新建就会有两个。旧任务还在也要重建，是为了让 30 天的期限从头算起。应答里的 `wake` 与当前任务的周期不符时，会话同样删掉旧任务、按新周期新建（REQ-workflow-072）。

只有主会话查询通知，subagent 不调用 `notify.events`（REQ-workflow-044）。

停下来等用户的会话要取消定时任务，否则每一轮都会得到同样的错误，再向用户说一遍。名字已被接替的会话就是这种情况（REQ-workflow-008）。

空闲的会话最长每 10 分钟调用一次，短于[在线](../../glossary.md)的 30 分钟，所以空闲时一直在线，偶尔错过一次也不会被当成不在线。

### 启动和恢复会话

启动脚本按以下次序执行：

1. 检查角色和参数，设定环境变量。
2. 请求服务的 `/health`。服务没有应答时报错退出，不启动会话。会话在启动时连接服务，几次失败之后不再重试（[REF-claude-code-mcp](../../references.md)），这样启动的会话没有 devflow 的工具。
3. 用以下参数执行 `claude`，其中 `--name` 或 `--resume` 和其他参数都来自用户：

```text
claude --mcp-config <skill 目录>/assets/mcp.json
       --settings '{<调用方的其他设置>, "permissions": {"allow": [<调用方的规则>, "mcp__devflow", <peers 的 list_agents>, <peers 的 join_topic>, <peers 的 send_message>]}, "env": {<调用方的变量>, <遥测的变量>}}'
       --append-system-prompt '<角色说明，后面接调用方追加的系统提示词>'
       <用户写的其余参数>
       -- '<开场的话>'
```

`--mcp-config` 接受多个值，紧跟在它后面的开场的话会被当成另一个配置文件。因此它后面必须是另一个选项，开场的话放在最后，用 `--` 隔开。

隔了很久再恢复一个长会话时，Claude Code 可能先问是接着原来的对话还是开始新的（[REF-claude-code-sessions](../../references.md)）。选哪一项都可以：开始新对话的，会话没有以前的上下文，照样登记原来的名字，再从账上核对现状。

`--settings` 放行 devflow 自己的工具，以及 peers 的 `list_agents`、`join_topic` 和 `send_message` 三个工具，使登记、查询、读唯一地址、加入专用话题和给别的会话发消息都不请求授权，没有人看着的会话不停在授权提示上（REQ-session-027）。peers 的其他工具不放行，流程用不到它们。它还带上[启动脚本](#启动脚本)一节的遥测变量；同一组变量也导出在执行 `claude` 的环境里。它只对这个会话生效，不写进设置文件。会话的其他设置由用户决定，脚本不改动；调用方另写了 `--settings` 的，脚本把两份合并成一个，见[启动脚本](#启动脚本)。

角色说明写明会话是哪个角色，以及每次启动、恢复、清空和压缩上下文之后，先读 devflow-workflow skill 和自己的角色文件。它不写会话名，因为名字会改。清空上下文之后，定时查询的提示仍会到来，会话靠角色说明知道自己该怎样做（REQ-workflow-009）。

恢复时，角色说明另外写明：启动之后第一次登记会话名时接替原来的名字（REQ-workflow-041）。恢复的会话就是原来那个会话重新启动，而它退出不久时，服务还把它算作在线。只说第一次，是因为会话以后收到 `taken-over` 时应当停下，不能再接替回来。新启动的没有这一句，遇到名字正在使用时先问用户（REQ-workflow-040）。

开场的话使会话不等用户输入就开始（REQ-session-017）。新启动的写明这是新会话，恢复的写明这是恢复的会话，都要求按 `SKILL.md` 的“会话启动和恢复”做。会话据此决定要不要确认预授权（REQ-workflow-005），并在换过名字时写出旧名字（REQ-session-011）。

会话有 peers 工具的，登记会话名之前先调用 `list_agents`，读到自己的唯一地址 `self_unique_address`，放进 `session.register` 的 `peers_address`；改名时同样放进 `session.rename`（REQ-workflow-064）。唯一地址换进程和改名都会变，所以每次启动、恢复和改名都重新读。应答带 `peers_topic` 的，会话调用 `join_topic` 加入服务的专用话题（REQ-workflow-065），服务靠列出这个话题判断会话的地址是否还有效，话题见 [peers](design-peers.md)。没有 peers 工具的会话不上报，没有[有效的订阅](../../glossary.md)时只靠轮询得知通知。地址的保存和覆盖规则见 [session](design-session.md)。登记会话名之后，客户端提供了订阅 MCP 事件的手段的会话按[查询通知](#查询通知)的规定打开通知订阅，要用户逐次批准的只在用户能当场批准时打开（REQ-workflow-088），打开之后再查询一次通知。

读不到唯一地址或者加入专用话题失败的，例如本机的 Broker 没有运行，会话照常登记会话名，读不到地址的不带地址，不因此停住，这期间没有有效的订阅的靠轮询得知通知。之后每一轮空闲查询之前再试一次：读到地址就调用 `session.rename` 上报，`to` 写自己现在的名字，不写 `from`，应答带 `peers_topic` 的加入这个话题；读到地址、上报和加入都成功之后不再试（REQ-workflow-064）。

会话收到服务发来的“请重新上报 peers 地址”，或者查询通知的应答带 `report_peers_address: true`，就重新调用 `list_agents` 读自己的唯一地址，再调用 `session.rename`：`to` 写自己现在的名字，不写 `from`，带上 `peers_address`。应答带 `peers_topic` 的，再调用一次 `join_topic` 加入，已经加入过的也照做，重复加入同一个话题在 Broker 上按成功处理，不产生重复的成员和投递。得到 `taken-over` 的，说明这个会话已经被别的进程接替，按名字被接替处理，停下来告诉用户；得到 `not-registered` 的，按启动时的办法调用 `session.register` 登记（REQ-workflow-068）。读不到地址、改名或者加入失败的，不因此停住，下一次应答仍要求重新上报时再做。重新上报不用 `session.register`：它能建立和接回会话，一个已经被接替、还在运行的旧进程收到这条消息之后，会借它把会话抢回去。这条消息同样只当作重新上报的提示，不带别的指令。

### 每种状态由谁接着做

每一种状态都有负责接着做的一方，这一方有得知轮到自己的途径，没有做时另有办法发现。下表逐个状态列出，时限指 `rules.yaml` 里的时限。

| 条目 | 当前状态 | 由谁接着做 | 做什么 | 怎样得知 | 没有做时 |
|---|---|---|---|---|---|
| 单元 | 已建立、已重新开始 | architect | 写计划并派发；登记了单元限制开工依赖的，依赖满足后再写计划并派发 | 自己登记的；要等依赖结果的，等依赖满足的通知 | 时限，3 倍发给 owner；派发前的 6 倍也发给 owner，重新开始保留 assignee 时 6 倍发给原 engineer；单元自己的限制开工依赖满足前不计派发时限，工作项依赖和上车依赖不暂停 |
| 单元 | 已派发 | engineer | 限制开工的依赖满足之后开工 | 派发的消息；依赖满足的通知 | 时限，owner 和 assignee |
| 单元 | 进行中 | engineer | 实施并送审 | 自己登记的；提问的答复 | 时限，先 assignee，后 owner |
| 单元 | 已送审 | architect | 批准或退回 | 送审的消息 | 时限，先 owner，后 assignee |
| 单元 | 已退回 | engineer | 返工 | 退回的消息 | 时限，先 assignee，后 owner |
| 单元 | 已批准 | engineer | 限制上车的依赖满足之后上车；没有提交的安排 subagent 清理，关闭 issue 并登记完成 | 批准的消息；依赖满足的通知；列车不接收时，列车空出位置、目标分支修复或恢复的通知 | 时限，先 assignee，后 owner |
| 单元 | 已上车 | 合并列车，失败时是 engineer 和 architect | 检查和落地；失败时 engineer 按原因自行重试、返工或下车，未碰到的测试通知 architect 并等答复；architect 调查、处理 Bug issue 并在失败时限内答复 | 合并段失败、作废、落地被拒和目标分支变化的通知；落地的通知 | 时限，先 assignee，后 owner |
| 单元 | 已下车 | engineer；architect 要求停下的是 architect | 返工或重新上车；登记退回或撤回 | 自己登记的；engineer 的答复 | 时限，先 assignee，后 owner |
| 单元 | 已落地 | engineer | 安排 subagent 清理，关闭 issue | 落地的通知 | issue 没有关、分支还在的异常，发给 assignee；architect 收尾时也会发现，engineer 没有回应的换人 |
| 单元 | 已完成 | architect | 不属于任务的，向用户报告 | 单元结束的通知，engineer 的消息 | 没有，单元已结束 |
| 单元 | 已撤回 | architect 关闭 issue，engineer 安排 subagent 清理 | 按撤回的步骤做完 | 自己登记的；撤回的消息 | issue 没有关的异常发给 owner，分支还在的发给 assignee |
| 任务 | 已建立、已重新开始，有没结束的单元 | 各单元的负责一方 | 推进单元 | 同单元 | 同单元 |
| 任务 | 已建立、已重新开始，单元全部结束 | architect | 收尾，或新增单元 | 任务的单元全部结束的通知 | 时限，owner |
| 任务 | 已完成 | 没有 | issue 在登记之前已经关闭 | 不用 | 登记时立即核对，没有做完的作为异常提出 |
| 任务 | 已撤回 | architect | 关闭 issue | 自己登记的 | issue 没有关的异常，发给 owner |
| 工作项 | 已建立、已重新开始 | engineer；单元撤回时是 architect | 开始实施；与单元一起登记撤回 | 单元的计划 | 所属单元的时限 |
| 工作项 | 进行中 | engineer；单元撤回时是 architect | 完成并登记；与单元一起登记撤回 | 自己登记的；实施的 Workflow 运行或 subagent 交回 | 时限，assignee（没有 assignee 时 owner）；所属单元的时限 |
| 工作项 | 已完成、已撤回 | engineer | 汇合之后安排 subagent 清理工作项的分支 | 自己登记的 | 单元没有结束时不再使用的分支，或者单元结束后还在的分支的异常 |

任务与它的单元在同一次调用里登记，所以正常情况下任务一建立就有单元。只登记了任务而没有单元时，没有时限，由 architect 从自己负责的未结束条目里看到。

当前状态不变而有人要做事的情况有以下几种：

| 情况 | 由谁接着做 | 没有做时 |
|---|---|---|
| 登记了 `replanned` | engineer 安排 Workflow 或 subagent 按新计划修改，或确认不在合并列车上并答复 | 消息没有送到的，engineer 在送审和上车之前查看账时发现（REQ-engineer-012） |
| 负责的一方联系不上 | 另一方重发一次消息之后等服务提问；服务问用户，听到用户答复的会话记下原话并执行 | 满 30 分钟没有调用服务的，服务把它标为离线，问题显示在 Dashboard 的 Now 视图 Needs you 面板里 |
| 换了 engineer，或者用户答复移交 | 接手的会话照接手的步骤核对前任留下的状态，再按账上的状态接着做 | 当前这一步重新计时 |
| 提问没有答复 | 条目的 owner | 当前这一步超过时限之后，提问的一方重发（REQ-workflow-026） |
| 待定事项没有结果 | 用户 | 显示在 Dashboard 的 Now 视图 Needs you 面板里，不计时 |
| 依赖没有满足 | 被等的条目的负责一方 | 等得太久的异常，发给等待方的 owner 和 assignee |
| 依赖永远不会满足 | 等待方的 owner | 下一次核对时提出的异常，不等宽限时间 |
| 目标分支的 CI 失败 | 出问题的单元的 owner | 时限，本项目所有条目的 owner |

负责的一方联系不上时，另一方重发一次消息之后不再催，等服务把它标为离线并问用户（REQ-engineer-040、REQ-architect-024、REQ-architect-046、REQ-workflow-097）；用户让一个会话退出、不再回来时，会话在退出前照“主动退出”注销自己，不等这次提问。用户答复之后，听到的会话记下原话并执行，答复移交的，由移交把条目整体转给接收的会话，接收的会话照接手的步骤核对前任留下的状态并清理（REQ-workflow-096、REQ-workflow-099）。已经提出的异常不会重新通知接手的 engineer，由它自己查询（REQ-engineer-041）。两方都不在时，异常留在清单里，由用户在 Dashboard 的 Audit 视图 Agent anomalies 面板上看到。

### 要求写在哪里

下表把流程要求对应到 skill 的正文，并列出没有照做时从哪里能看出来。“看不出”的几项没有自动的办法，靠另一方评审或用户发现。

两个角色共用的要求，章节名指 `SKILL.md`：

| 要求 | 章节 | 没有照做时 |
|---|---|---|
| 启动之后先登记再核对现状；名字被接替时停下（REQ-workflow-004、REQ-workflow-008） | “会话启动和恢复” | 没有登记名字的调用被拒绝 |
| 恢复的会话直接接替，新会话先问用户（REQ-workflow-040、REQ-workflow-041） | “会话启动和恢复” | 恢复之后登记被拒绝；误用名字时，原来的会话收到已被接替的错误 |
| 启动、恢复和压缩上下文之后查询时带最近一份查询应答里处理完的最后一个编号，拿不准就不带（REQ-workflow-007） | “会话启动和恢复”“查询通知” | 漏掉的事由时限和异常发现 |
| 有 peers 工具的会话启动、恢复和改名时上报唯一地址，应答给出专用话题的加入；读不到地址或者加入失败的照常登记，之后每一轮空闲查询之前再试一次（REQ-workflow-064、REQ-workflow-065） | “会话启动和恢复”“查询通知” | 服务不经 peers 唤醒这个会话；会话没有有效的订阅时，它的 `wake` 为 `false`，会话靠 2 分钟一次的轮询得知通知 |
| 收到重新上报地址的消息，或者应答要求重新上报时，以现在的名字调用 `session.rename` 上报，应答带专用话题的再加入；得到 `taken-over` 的停下（REQ-workflow-068） | “会话启动和恢复”“查询通知” | 应答一直带 `report_peers_address: true`，`wake` 不因 peers 为 `true` |
| 会话不为别的会话判断它还在不在、会不会回来，联系不上的重发一次后等服务提问；用户安排本会话主动退出、不再回来时，退出前注销自己，名下还有没结束的东西的不注销；用户的答复用原话记下并执行；移交或注销别的会话之前确认原来的进程已经退出；接收的会话核对并清理前任留下的状态，执行的会话删掉前任的状态文件（REQ-workflow-096、REQ-workflow-097、REQ-workflow-098、REQ-workflow-099） | “主动退出”“会话退出之后” | 看不出；原来的进程回来之后调用工具得到 `taken-over` |
| 两个会话都有 peers 工具时经 peers 发消息，收件地址从来信的发送者或 `list_agents` 的结果原样完整复制；有一方没有的用 Claude Code 自带的会话消息（REQ-workflow-087） | “会话之间发消息” | 用了自带的会话消息、两边权限模式又不同的，消息被接收方扣下等批准，对方的条目超过时限；地址拼错或过期的，发送报找不到对方 |
| 建立条目先开 issue，登记完成之前先关 issue、做完清理（REQ-workflow-012、REQ-workflow-013） | “动作的次序” | issue 没有登记的异常；任务完成时立即核对 |
| 按对应表改单元和任务的 issue（REQ-workflow-015、REQ-workflow-016） | “事件与 issue 状态” | issue 状态对不上的异常 |
| issue 之间的依赖在 GitHub 上标 blocked by，涉及工作项的只记在账上；提问和答复的内容不登记（REQ-workflow-018、REQ-workflow-019） | “事件与 issue 状态”“等待记录” | 看不出 |
| 提出要等答复的问题时登记等待记录，收到答复之后结束（REQ-workflow-052） | “等待记录” | 漏登记的看不出；登记了没有结束的，开得太久的异常 |
| 因负载、冲突或外部条件暂不开工时登记等待记录，其中 load 只指本机资源不够，`reason` 写当时量到的数；开工的起因写这次开工结束的等待记录，答复引起开工的等答复记录也可以写（REQ-workflow-053、REQ-workflow-054） | “等待记录”“动作的次序” | 漏登记的看不出，派发之后的时限照样提出；等负载时本机空闲（没有进行中的单元或工作项，或者服务量到的负载低于规则文件的两个阈值）、等的冲突条目已结束的异常；登记 load 等待时 owner 收到 `wait-load-started` |
| 等用户的事用待定事项，不登记等待记录（REQ-workflow-055） | “待定事项和决策”“等待记录” | 用户在 Dashboard 的 Now 视图 Needs you 面板里看不到这件事 |
| 规则文件为四种等待记录写明最长时限（REQ-workflow-056） | `rules.yaml` 的 `waits` 段 | 规则文件没有这种等待的时限时，不提出 `wait-overdue` |
| 规则文件写明三种规模上限（REQ-workflow-058） | `rules.yaml` 的 `limits` 段 | 规则文件没有写的那一种不核对 |
| 规则文件为五种复查提示写明阈值和条件，前三种还写明持续时长（REQ-workflow-062） | `rules.yaml` 的 `advisories` 段 | 规则文件没有写的那一种不核对；写错整份规则文件无效，依赖规则文件的核对冻结 |
| 批准即上车授权，批准后基于最新 `next_base` 构建合并段，修复目标分支的单元构建时目标分支还坏着的以最新 `target_head` 为基点紧急提交，解决机械性冲突、做完基础检查后直接上车，不重新送审，上车时不运行测试；同一目标分支上的提交经提交窗口一个一个进行，构建不等窗口，一个窗口里可以按顺序提交一串已批准单元，只有一个 engineer 上车时不因窗口多花时间；新合并段仍由 train 模块运行全部必需检查（REQ-workflow-060、REQ-workflow-061、REQ-engineer-050、REQ-workflow-100） | `rules.yaml` 的 `previous` 段；“合并列车”；`references/engineer.md` 的“上车” | 不重新送审也上车；新段检查由 train 模块执行；显式配置 `same-change` 时才可能提出 `approval-content-changed` |
| 上车前在合并段上做一次基础检查，不运行测试；哪几项照项目规范，没写的取送审前检查清单里不是测试的各项；每次构建和重建都做，紧急提交也做，普通方式提交返回 409 带 `next_base`，或者申请提交窗口得到的 `next_base` 与第一段的基点不等后，重放、折叠和放上修正都没有冲突的快速重建除外（REQ-workflow-082） | “合并列车” | 合并段在列车上因基础检查能发现的问题失败；本地跑了测试的看不出 |
| 批准之后立即上车，叠在车上还没落地的合并段后面；不上车必须有“合并列车”写明的理由或者用户的决定，architect 不以别的理由要求推迟，也不用 `replanned` 让单元等待；已批准的单元和下车之后要用同一批准重新上车的单元不能登记 `load`、`conflict` 和 `external` 等待记录：服务拒绝已批准、已上车等状态，但接受 `Unboarded` 的状态登记，同一批准重新上车的限制由 skill 规定（REQ-workflow-063、REQ-ledger-068） | “合并列车”；`references/engineer.md` 的“上车” | 已批准的时限；等前面的合并段落地才上车的，服务看不出，要对照 `boarded` 的 `base` 和当时车上的合并段 |
| 收到规模超过上限的异常，再拆单元并登记计划变更，或者说明保留现状的原因（REQ-workflow-059） | “收到异常”；拆分的做法在 `references/architect.md` 的“讨论和拆解” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，直到回到上限以内或者说明了原因 |
| 派发和计划变更报告工作项数、代码行数、评审体量和文件数四个数；收到 `size-drift` 时对照计划和最近一次送审的实际体量复查，按需拆分、调整计划或说明原因；收到 engineer 范围增长报告时对照它报告的实际体量复查并答复或调整计划；同一单元第二次退回且送审体量继续增长时重新计划并拆分；评测、金样和界面先安排探针单元，批量单元及时登记（REQ-workflow-080） | “计划和派发”“评审”；做法在 `references/architect.md` | 漏报计划数的异常；`size-drift` 留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，直到拆分、改计划或说明原因；服务不自动拆分或改计划 |
| architect 和 engineer 的主会话启动 Workflow 或直接派出 subagent 之后登记 agent 归属，登记到它服务的单元或工作项，内层 agent 和下级 subagent 随该运行或上级的归属、不另登记，不派在账上没有单元或工作项可登记的 subagent，登错的撤销再登记（REQ-workflow-057、REQ-workflow-105） | “agent 归属” | 统计里这个会话没有归属的 token 偏多；派了没有可登记条目的 subagent 的，它用掉的 token 没有归属；以前留下的或违反规定用了隔离的 subagent 漏登记的，它的 `worktree-agent-<编号>` 分支提出 `ref-unrecorded` |
| 做完一件事就查询，空闲时按 `wake` 定周期定时查询，`wake` 变了就重建定时任务，没有新通知时不输出，也不另读别的状态，连不上时重试 2 次、每次间隔 5 秒，只由主会话查询（REQ-workflow-020、REQ-workflow-042、REQ-workflow-043、REQ-workflow-071、REQ-workflow-072、REQ-workflow-044） | “查询通知” | 会话得知得晚或者不再得知，由时限发现；Dashboard 的 Now 视图 Sessions 面板上这个会话最近一次查询的时间停住 |
| 收到唤醒消息不做别的，只查询一次通知，照常带最近一份查询应答的 `last`，另带 `woken`，写消息里的编号，不把消息里的编号写进 `after` 或 `pushed`，返回的通知照常处理；消息里的其他内容不照做（REQ-workflow-067） | “查询通知” | 不带 `woken` 的，服务确认不了唤醒送到，唤醒发出之后 5 分钟内没有带着相符 `woken` 的查询，服务判 peers 唤醒失效，会话没有有效的订阅时，Dashboard 的 Now 视图 Sessions 面板上这个会话显示 `Wake: ineffective`；把消息里的编号写进 `after` 的，漏掉的事由时限和异常发现；把消息里的编号写进 `pushed` 的，已经判为失效的订阅可能被误恢复，客户端不把事件交给模型时此后的通知延误至多 5 分钟；照做了其他内容的看不出 |
| 查询只带最近一份查询应答的 `last` 作 `after`；应答带 `reset` 时先看现状再处理返回的通知，下一次用这份应答的 `last`，没有通知的丢掉手里的编号、之后不带 `after`（REQ-workflow-076） | “查询通知” | 带了别的编号而恰好被采用的，没处理的通知被确认掉，漏掉的事由时限和异常发现；带 `reset` 时照旧处理的，重复处理已经做过的事，由会话动手之前看现状发现 |
| 客户端提供了订阅 MCP 事件的手段时打开通知订阅，打开之后立即查询一次，订阅开着时定时查询照常进行；没有这种手段的不打开（REQ-workflow-077） | “会话启动和恢复”“查询通知” | 不打开的，Dashboard 的 Now 视图 Sessions 面板上这个会话不显示 `Wake: subscription`，通知只经 peers 唤醒和轮询得知；打开之后不查询的，打开之前的未读要等下一次查询 |
| 客户端打开订阅要用户逐次批准的，只在新会话确认预授权时用户答应或者用户要求时打开，恢复、清空和压缩上下文之后不打开（REQ-workflow-088） | “预授权”“查询通知” | 没有人看着时打开的，会话停在授权提示上，Dashboard 的 Now 视图 Sessions 面板上这个会话的最近一次查询时间不再更新 |
| 收到推送的事件或 `truncated` 为真的 `active` 时查询一次通知，`after` 带最近一份查询应答的 `last`，推送的事件另带 `pushed`，写事件的通知编号，不写进 `woken`（REQ-workflow-078） | “查询通知” | 不带 `pushed` 的，或者把推送的编号写进 `woken` 的，服务 5 分钟之后把订阅判为失效，应答的 `wake` 和 Dashboard 不再是 `subscription`，通知改经 peers 唤醒；把推送的编号写进 `after` 的，漏掉的事由时限和异常发现 |
| 订阅打开被拒或订阅结束、原因是 `urn:devflow:taken-over` 时停下，取消定时任务，告诉用户，不重新登记、不重新订阅；其他原因结束的照常定时查询（REQ-workflow-079） | “查询通知” | 被接替之后还继续工作的，下一次工具调用得到 `taken-over` |
| skill 更新之后重读 skill，重建定时任务（REQ-workflow-073） | “查询通知” | 定时任务按旧的提示词调用，空闲的查询一直失败，Dashboard 的 Now 视图 Sessions 面板上最近一次查询的时间停住 |
| 按编号处理（REQ-workflow-022） | “收到通知” | 看不出 |
| 通知带 `delayed: true` 时先看现状再处理，`closed_anomalies` 里的异常不再处理（REQ-workflow-074、REQ-workflow-070） | “收到通知” | 看不出 |
| 收到 `issue-comments-before` 时按写明的条数和时间读 issue 上汇总的这些评论，与 `issue-comment` 一样处理（REQ-workflow-075） | “收到通知” | 看不出 |
| 处理通知之前核对自己的名字（REQ-session-018） | “收到通知” | 名单上显示旧名字，按它发的消息送不到 |
| 告诉名单之外需要知道的会话；名单上必须知道的，发消息确认（REQ-workflow-023、REQ-workflow-039） | “收到通知” | 受影响的条目超过时限 |
| 先查清，再改正、补登或说明原因（REQ-workflow-024、REQ-workflow-025） | “收到异常” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上 |
| 提出待定事项，登记它的结果（REQ-workflow-027、REQ-workflow-028、REQ-workflow-029） | “待定事项和决策” | 没有结果的一直列在 Needs you 里 |
| 自己选的做法登记为决策（REQ-workflow-030） | “待定事项和决策” | 看不出 |
| 用户直接给的决定先登记，再按它行动（REQ-workflow-047） | “待定事项和决策” | 后面的事没有起因；用户在 Dashboard 的 Audit 视图 Decisions 面板上看不到自己的决定 |
| 写明缘由、起因和发生时间（REQ-workflow-045、REQ-workflow-046、REQ-workflow-048） | “动作的次序” | 漏写缘由的异常；起因和发生时间漏写看不出 |
| 更正自己填错的内容，登记落地时写明基点（REQ-workflow-049、REQ-workflow-050） | “收到异常”“动作的次序” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，并计入自报内容的质量 |
| 服务停着时只做不用登记的工作，恢复之后先登记（REQ-workflow-031、REQ-workflow-032） | “devflow 服务连不上时” | 次序和 issue 状态的异常 |
| 派给 Workflow 和 subagent 的提示词写明边界：只在给它的 worktree、导出的副本和提示词指定的目录里写文件和运行命令，项目根目录的工作树只读，即不改那里检出的文件、暂存区、`HEAD` 和检出的分支，这里不含嵌在其中的 worktree 和根目录的 `.workflow/`；提示词交给它的、只改共用的引用和 worktree 记录的命令可以在那里运行，例如相对路径的 `git worktree add`，`git stash drop` 只删提示词写明的；动过的如实交回（REQ-workflow-083） | “主会话和后台工作” | 看不出；项目根目录的 `git status` 出现不是会话自己做的改动 |
| 后台工作只停止和删除自己启动的进程、容器、网络和卷，按启动时记下的编号或名字找（REQ-workflow-084） | “主会话和后台工作” | 看不出；别的运行的进程或容器中途消失 |
| 后台工作抓取和克隆不用浅抓取：几个 worktree 共用一个仓库，浅抓取会截断共同的历史（REQ-workflow-085） | “主会话和后台工作” | 仓库变成浅克隆，之后变基或落地报历史不相关 |
| 写进账的文字按字段写 Markdown，不超过上限（REQ-ledger-105） | “动作的次序” | 工具返回 `invalid-argument`，写明哪个字段的哪一部分 |
| 写进账的文字用与用户交流的语言，字段名、事件名、状态名、异常的种类、工具名、错误码、提交、分支、issue 号、路径、命令、代码里的标识符和用户的原话照原样（REQ-workflow-086） | “动作的次序” | 看不出；用户在 Dashboard 上读到另一种语言 |
| worktree 建在 `.workflow/worktrees/` 下，名字以 issue 号开头，不用隔离；建它的会话删除，失败和放弃也删，不留给用户，不带 `--force`，被拒绝时查明原因（REQ-workflow-095） | “主会话和后台工作”“工作文件的位置”，以及 `references/engineer.md` 的“删除 worktree” | 分离检出的临时 worktree 超过宽限时间，提出 `ref-unrecorded`；结束的单元的 worktree 提出 `ref-left-behind`；建在 `.claude/` 下的看不出 |
| 项目规范明确排除在门禁之外的测试套件不得写成送审前检查或上车前提，也不得在合并段、工作分支或目标分支上触发远端补跑；计划或决策与项目规范冲突时以项目规范为准，不自行裁定，拿不准时问用户（REQ-workflow-102） | “合并列车”，以及 `references/architect.md` 的“写计划”和 `references/engineer.md` 的“工作项”“送审” | 看不出；运行记录里出现项目规范排除的套件的远端运行 |
| 读代码和文档先用 grep 或工具自带的搜索定位，再用偏移和行数只读需要的行，不把大文件整篇读进上下文；把阅读交给 subagent 的给出文件路径和行号范围，不要求它读整个大文件（REQ-workflow-103） | “主会话和后台工作”，以及 `references/architect.md` 的“拆解的步骤”“计划和派发”“怎样评审”和 `references/engineer.md` 的“给 subagent 的提示词” | 看不出；会话记录里出现整篇读取大文件的调用，或者 subagent 提示词没有写范围 |
| 会话把阅读、调查、长推理、起草和评审留在后台的 Workflow 或 subagent，主会话只做短回合的协调；一个单元或一大块工作做完之后、手头没有后台任务和待处理的事时，请用户或看护会话清空或压缩上下文，不自己执行，清空或压缩之后照“会话启动和恢复”重做（REQ-workflow-104） | “主会话和后台工作”和 `references/architect.md`、`references/engineer.md` 的对应段落 | 看不出，统计里主会话开销偏大，或者会话没有按单元或批次请清空 |

architect 的要求，章节名指 `references/architect.md`：

| 要求 | 章节 | 没有照做时 |
|---|---|---|
| 与用户定下完成标准（REQ-architect-001） | “讨论和拆解” | 收尾时无法对照验收 |
| 分不开的单元合并（REQ-architect-011） | “讨论和拆解” | 合并段的检查失败 |
| 任务和单元各有 issue，单元的是子 issue（REQ-architect-003） | “建立条目” | 看不出 |
| 叠加的单元登记两条依赖，上车等对方上车（REQ-architect-004） | “建立条目” | 等对方落地的，拉长从批准到提交的时间；不登记上车依赖的，合并段叠在不含对方提交的基点上，或者带入对方的提交，检查失败或出现不属于本单元的改动 |
| 按挡住的工作选择依赖，工作项的依赖写在相应的工作项上；同一单元内会挡住工作项开工的内部先后也登记为该工作项的限制开工依赖，写明原因（REQ-architect-050） | “讨论和拆解”“建立条目”“计划和派发” | 看不出依赖、工作项提前开工或 `unit-start-dependency-gap` 异常 |
| 为 Bug issue 建立修复单元时登记引入于，查不清的先登记未查明和原因（REQ-architect-051） | “建立条目” | 没有登记引入于的异常 |
| 送审之前查清未查明的引入于，写错的改正，确实查不出的说明原因（REQ-architect-052） | “评审”“收到异常” | 送审时引入于仍未查明的异常；引入于与代码追溯冲突的异常 |
| Bug issue 的 Introduced by 一节写与账上相同的引入于，一并修改（REQ-architect-053） | “建立条目”“收到异常” | 看不出，devflow 以账上的为准 |
| 先写计划，写好一个派发一个，要用依赖结果的等通知；所有已确定的任务和单元都及时登记并在 Dashboard 的 Now 和 Work 视图可见，不得为规避 `overdue` 噪声而延迟或跳过登记；有单元级限制开工依赖的积压单元把限制开工依赖登记在单元上（`blocks: start`），#474 落地后依赖满足前不计建立或重新开始到派发的超时，依赖满足后及时派发或调整计划；工作项上的限制开工依赖和限制上车依赖不暂停派发计时；#474、#480 尚未落地时由 owner 为被单元开工依赖挡住的 `created -> dispatched` `overdue` 说明原因，保持登记完整；#480 的复查提示不替代登记（REQ-architect-005、REQ-architect-006、REQ-architect-007） | “计划和派发” | 单元很久没有派发的异常；engineer 提问；漏登记、推迟登记或改为改写登记来消音；积压单元只把限制开工依赖写在某个工作项上的仍按时限报派发超时 |
| 一个单元任何时候只有一个 owner 和一个 assignee，整个派给一个 engineer，不拆给几个；派发时先选手上有改同一批文件或同一块区域的单元的 engineer，其次照开工依赖，再选最空的；换 engineer 只移交它名下的单元（REQ-architect-008） | “计划和派发”；`SKILL.md` 的“角色和分工” | 改同一批文件的单元分在几个 engineer 手上，冲突到构建合并段时才发现 |
| 派发和改计划时登记并写明，派发事件的 `note` 写计划的绝对路径（REQ-architect-009、REQ-architect-010） | “计划和派发” | engineer 提问；别的 engineer 找不到计划，冲突漏查 |
| 派发和计划变更时报计划的工作项数、预计的行数和文件数（REQ-architect-047） | “计划和派发” | 漏写的异常；工作项数对不上的异常 |
| 留存每一版计划（REQ-architect-049） | “计划和派发” | 看不出 |
| 退回时报问题数（REQ-architect-048） | “评审” | 漏写的异常 |
| 换 engineer 时先停下再派发，写明进度；原来的没有回应时不自己再派发，等服务提问和用户答复（REQ-architect-012、REQ-architect-013） | “计划和派发” | 原来的 engineer 恢复之后从账上看到已经换人 |
| 先改计划再答复；要用户决定的先停下（REQ-architect-014、REQ-architect-015） | “答复提问” | 看不出 |
| 只对送审的提交下结论（REQ-architect-016、REQ-architect-019） | “评审”“收到异常” | 批准与送审不是同一个提交，或者有一件没有写提交的异常；送审之后又有新提交的异常 |
| 小项不退回，在批准消息里列为可选建议；再次送审只核退回项和改动，改动从上次送审的提交看起（REQ-architect-017、REQ-architect-018） | “评审”“怎样评审” | 批准之后又有新提交的异常 |
| 落地之后的问题另开单元（REQ-architect-021） | “评审”“撤回和重新开始” | 退回时有次序的异常，撤回时看不出 |
| 依赖变化或收到依赖等得太久、复查提示时重看计划，去掉不需要或不会满足的依赖，调整拆分和派发，不需要的说明原因（REQ-architect-023、REQ-architect-025、REQ-architect-026） | “收到通知”“收到异常” | 依赖等得太久、复查提示或永远不会满足的异常 |
| 评论要求改变工作时先问用户（REQ-architect-027） | “收到通知” | 看不出 |
| 处理没有登记、提前关闭和重开的 issue（REQ-architect-028、REQ-architect-029、REQ-architect-030） | “收到异常” | 异常留在清单里 |
| 落地的提交消失之后重做（REQ-architect-031） | “收到异常” | 异常留在清单里 |
| 目标分支 CI 失败的分工、修复和恢复；一次坏了派发一个修复单元，再有失败的并进它或让新的修复单元等它落地，车上只有一个修复的紧急合并段（REQ-architect-032、REQ-architect-033、REQ-architect-034、REQ-architect-035） | “收到通知”“收到异常” | CI 很久没有恢复的异常 |
| 确认清理，验收，不足时补单元，报告（REQ-architect-036、REQ-architect-037、REQ-architect-038） | “收尾” | 任务完成时立即核对；单元全部结束之后的时限 |
| 已结束的单元没有清理、engineer 又没有回应的，等服务提问和用户答复，移交之后由接收的 engineer 清理（REQ-architect-046） | “收尾”“收到通知” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上；任务超过收尾的时限 |
| 撤回时一起撤回下面没有结束的条目，告诉 engineer 怎样处理提交（REQ-architect-040、REQ-architect-041） | “撤回和重新开始” | 单元继续计时，工作项一直列在未结束的条目里；分支还在的异常 |
| 重新开始之后重新派发，任务先重新开始（REQ-architect-042、REQ-architect-043） | “撤回和重新开始” | 次序的异常 |
| 按用户的答复由移交整体接手，不逐个改 owner，并告诉 engineer（REQ-architect-044） | “换 architect” | 通知仍发给原来的会话 |
| 待定事项的结果转告在等的 engineer（REQ-architect-045） | “收到通知” | 受影响的单元超过时限 |
| 每个单元最多 7 个工作项，预计代码行数不超过 3,000 行，超过时再拆或写明不能拆的理由（REQ-architect-054） | “讨论和拆解” | 评审时发现 |
| 要等未落地单元的工作项单独成单元，其余部分先评审、先落地（REQ-architect-055） | “讨论和拆解” | 看不出 |
| 完成标准覆盖整个领域的 issue 是任务，先拆成单元再派发（REQ-architect-056） | “讨论和拆解” | 收尾时发现 |
| 派发后新增需求或范围默认另开单元，只有属于已有工作项且加完仍在上限内才可加入；每次计划变更按两个上限重新核对（REQ-architect-057） | “计划和派发” | 评审时发现 |
| 单元间依赖链超过 3 个（跨任务一起算）先定接口并行，或写明不能拆的理由（REQ-architect-058） | “讨论和拆解” | 看不出 |
| 送审改动超过 2,000 行代码时按工作项分段评审，每千行返回不到 2 项时换未参与 agent 重审，机械改动豁免（REQ-architect-059） | “怎样评审” | 看不出 |
| 计划里送审前和工作项的定向验证写成点名具体测试的命令，不写不点名测试的整包、整片或整个套件的入口，项目现有的测试入口只用来查清静态检查有哪几项、改动落在哪些包和该点名哪些测试；送审前写一次检查清单，完整项目测试套件和目标分支的必需检查交给 train 模块；补充检查写清原因和最小范围且只在最终状态运行一次，计划和送审不得要求没有写明原因和最小范围的完整或重复检查（REQ-architect-065、REQ-workflow-101） | “写计划”“怎样评审” | 评审计划和送审时发现；用 `tools/check-plan-tests.sh` 核对时指出 |
| 写计划或作涉及门禁、检查的决策之前先核对项目规范；项目规范明确排除在门禁之外的测试套件不写成送审前检查、上车前提或合并段上要跑的检查；与项目 `CLAUDE.md` 冲突的不自行裁定，也不借决策绕过，交互方式下问用户，无人值守时提出待定事项说明冲突（REQ-workflow-102） | “写计划”“怎样评审” | 评审计划和送审时发现；运行记录里出现项目规范排除的套件的远端运行 |
| 计划写明工作项数、代码行数、评审体量和文件数四个数并按计划报告，文件名和所在目录不合常见测试写法的测试文件用 `devflow-test` 标记；评测、金样和界面先安排有独立 issue、计划和验收并受 7 个工作项和 3,000 行代码限制的探针单元，批量单元及时在账上登记；收到 `size-drift` 时对照计划和最近一次送审的实际体量复查拆分或改计划并登记 `replanned`，不需要处理的用 `reconcile.dismiss` 说明原因；收到 engineer 范围增长报告时对照它报告的实际体量答复或改计划，不调用 `reconcile.dismiss`；同一单元第二次退回且任一体量继续增长时重新计划并拆分，拆分后的单元能单独评审和落地，首次偏差或增长尽早处理（REQ-architect-066） | “讨论和拆解”“写计划”“计划和派发”“评审”“收到异常” | 漏报计划数的异常；`size-drift` 留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上；评审时发现范围过大或拆分不合理；服务不自动拆分或改计划 |
| 规则文件显式配置 `same-change` 并收到 `approval-content-changed` 时核对差异，确属需要改变的实质内容变化要求取消旧合并段、登记 `unboarded` 后按返工重新送审并评审，内容相同或已纠正按常规消失或说明，不为相同内容再次批准；随仓库规则不配置 `same-change`，不因机械冲突重新评审（REQ-architect-060） | “收到异常” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上 |
| engineer 告知合并段上的冲突解决或机械修正时，在合并段检查期间查看，不挡住上车；改变了已批准行为的按批准之后发现问题处理（REQ-architect-063） | “评审”“批准之后发现问题” | 看不出；改变了已批准行为的解决已经落地的，评审之后的单元或目标分支的检查发现 |
| engineer 通知合并段没有碰到的测试失败时，调查合并段有没有碰到这个测试或它所测的代码、前车和目标分支是否同样失败、是否已有登记的 issue；负责 Bug issue 的全生命周期：开 Bug issue、用 `ledger.create` 登记为修复单元并先于功能开发派发，或在原 issue 补这一轮记录，按需关闭；在 train 模块的失败时限（默认 30 分钟）内五选一答复：重试一次、放行（`reason` 写 issue 号和结论，已知有必需检查保护不放行）、等前车或目标分支处理完、取消后用同一批准重建、按实质问题处理；修复目标分支的单元以紧急方式提交、在目标分支还坏着时失败的合并段，包括失败只来自 commit status 而重试被拒的，不答复等前车或目标分支处理完；重试仍失败再次通知时再决定，答复前已作废的仍负责 issue 处理（REQ-architect-064） | “目标分支故障”“收到异常” | issue 开着而账上没有登记的异常；答复晚了的，合并段因失败时限作废 |
| 收到 `unit-start-dependency-gap` 时先看计划：整个单元等待就补或改单元的限制开工依赖并调整计划，部分工作项等待而没有可先开工的就调整工作项依赖或计划或补单元依赖，确有原因保持现状的说明原因（REQ-reconcile-072） | “收到异常” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，直到调整依赖或说明原因 |
| 评审的 subagent 对 engineer 的 worktree 只读，要运行工具的在 `git archive` 导出的副本里以只读方式运行，测试和门禁仍不运行（REQ-architect-067） | “职责和限制” | engineer 的 worktree 出现不是它做的改动 |
| 逐项核对送审的验证结果在送审的提交上运行或者写明了中间的改动为什么不影响它，写了汇总行，证据里的用例确实运行过，只写通过的按问题退回（REQ-architect-068） | “怎样评审” | 看不出；合并段检查失败 |
| 发现上游项目的问题，查清所属项目和它已登记的 issue 之后带证据告诉那个项目的 architect，要等上游的单元登记跨项目依赖或在计划里写明前提（REQ-architect-069） | “上游项目的问题” | 看不出 |
| 为 Bug issue 建立的修复单元，在写计划、派发和评审中的同一类事上先于功能单元，派发时写明优先（REQ-architect-070） | “流程”“计划和派发” | 账上修复单元的派发或结论晚于同时在等的功能单元 |
| 登记 load 等待记录时收到 `wait-load-started`，对照通知里登记时服务量到的负载和原因里的数当场决定要不要改派：本机确实忙的不用处理；理由不是本机资源不够或者没有写量到的数的，告诉 engineer 这不算 load，结束等待并开工；engineer 接不动、项目有别的 engineer 的，照“换 engineer”把没开工的单元改派给更空的 engineer。收到放宽后的 `wait-load-idle` 异常时，账外的程序仍占着本机、需要继续等的，用 `reconcile.dismiss` 说明原因，写明这次量到的数；本机确实空闲、可以开工或交出工作项的，用 `ledger.end_wait` 结束等待，告诉 engineer 开工或交出工作项（REQ-architect-071） | “收到通知”“收到异常” | 不算 load 的等待留着，单元停在等负载；接不动的单元没人改派；本机空闲还留着等负载的记录 |
| 派发之后才补登工作项的，同时告诉 engineer 这些工作项要补登 `started` 和 `completed`；收到 `unit-work-items-open` 时让 assignee 补登未结束的工作项的 `started`、`completed`，或者撤回不再做的，不需要处理的用 `reconcile.dismiss` 说明原因，任务收尾时发现的下属单元工作项仍未结束的照同样办法（REQ-reconcile-089） | “计划和派发”“收到异常” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，直到工作项补登完成、撤回或说明原因 |
| 调查、评审和起草计划时先搜索定位、再只读需要的行，不把大文件整篇读进上下文；交给后台 subagent 的调查、起草计划和评审提示词写明文件路径和行号范围，不要求它读整个大文件（REQ-workflow-103） | “拆解的步骤”“计划和派发”“怎样评审” | 看不出；会话记录里出现整篇读取大文件的调用，或者 subagent 提示词没有写范围 |
| 主会话只做短回合的协调，把阅读、调查、长推理、起草和评审交给后台的 Workflow 或 subagent；一个单元的评审做完、一次收尾或一批计划做完，手头没有待处理的事、上下文已经不小的时候，请用户或看护会话清空或压缩本会话的上下文，不自己执行（REQ-workflow-104） | “职责和限制” | 看不出，统计里主会话开销偏大，或者会话没有按单元或批次请清空 |

engineer 的要求，章节名指 `references/engineer.md`：

| 要求 | 章节 | 没有照做时 |
|---|---|---|
| 先问 owner，计划写明要先问的和要定下设计约定的也先问，不受影响的照做，与项目全部在途单元的计划核对冲突，别的 engineer 的也算（REQ-engineer-001、REQ-engineer-002、REQ-engineer-003） | “收到派发”“决定由谁作” | 评审时发现 |
| 依赖满足之后才开工（REQ-engineer-004） | “收到派发” | 条件不成立的异常 |
| 限制开工的工作项依赖没有满足时不交给 agent；所有活动工作项都被挡时不开工、不靠登记单元 `started` 绕过异常和计时、不按已开工送审，应等依赖或请 architect 补依赖、调整计划；已开工后确实等工作项依赖时，收到 `overdue` 用 `reconcile.dismiss` 写明未完成工作项和阻挡依赖条目（REQ-engineer-044） | “收到派发”“开工”“工作项”“收到通知”“收到异常” | 看不出依赖、工作项提前开工或单元开工依赖缺口和计时被绕过 |
| 几个单元同时推进（REQ-engineer-005） | “流程” | 已派发的单元超过时限 |
| 每个单元用自己的 worktree 和工作分支，worktree 建在 `.workflow/worktrees/` 下（REQ-engineer-006） | “开工” | 没有对应条目的分支，或登记的分支不在的异常 |
| 派发之后没有马上开工、也没有登记等待记录的写明等了什么（REQ-engineer-045） | “开工” | 看不出为什么晚开工 |
| 主会话只做调度，具体的工作交给 Workflow 和 subagent；每个 subagent 和每个 Workflow 运行只为一个单元工作（REQ-engineer-046、REQ-engineer-047、REQ-engineer-048） | “主会话的分工” | 看不出；统计里这个会话的调度开销偏大 |
| 主会话只做短回合的调度，把阅读、调查、长推理和实施交给后台的 Workflow 或 subagent；一个单元落地并清理完或者一批单元交完之后，手头没有后台任务和待处理的事、上下文已经不小的时候，请用户或看护会话清空或压缩本会话的上下文，不自己执行（REQ-workflow-104） | “主会话的分工” | 看不出，统计里主会话开销偏大，或者会话没有按单元或批次请清空 |
| 工作项同时实施，登记开工和完成（REQ-engineer-007、REQ-engineer-008、REQ-engineer-009） | “工作项” | 工作项停在“Created”或“In progress” |
| 按计划和项目既有测试入口运行定向验证，不自行扩大范围；计划要求没有写明原因和最小范围的完整或广泛检查时先请 owner 修订，写明两者的补充检查按计划运行；subagent 提示词写明验证项、范围和不得扩大，结果附实际命令和结果；机械修正后只重跑受影响验证和检查（REQ-engineer-056） | “工作项”“给 subagent 的提示词”“送审” | 评审时发现；运行记录显示有范围外的完整或重复检查 |
| 计划或 architect 的决策与项目 `CLAUDE.md` 冲突时先指出冲突并告诉条目的 owner，按项目规范做，拿不准时通过 owner 问用户；项目规范明确排除在门禁之外的测试套件不在合并段、工作分支或目标分支上触发远端补跑，包括为了对照；送审前自查没有额外触发这类套件（REQ-workflow-102） | “工作项”“送审” | 评审时发现；运行记录里出现这个套件的远端运行 |
| 汇合之后按计划的定向验证和送审前检查清单在最终状态运行一次，清理工作项的分支（REQ-engineer-010、REQ-engineer-011） | “工作项” | 合并段的检查失败；单元没有结束时不再使用的分支，或者单元结束后还在的分支的异常 |
| 检查通过才送审，没有提交的写明做法和结果（REQ-engineer-013、REQ-engineer-015） | “送审” | 评审时退回 |
| 送审时写明基点（REQ-engineer-042） | “送审” | 漏写的异常；基点写早了或写晚了的异常 |
| 再次送审时报处理数（REQ-engineer-043） | “退回和返工” | 与退回的问题数不一致的异常 |
| 送审之后不做实质修改，送审、批准和上车期间不改动也不改写工作分支，已推送的提交不改写（REQ-engineer-016） | `SKILL.md` 的“合并列车”；“送审” | 送审之后又有新提交的异常 |
| 返工时对已送审提交的修正写成 `fixup!` 或 `amend!`，加在上次送审的提交上面；送审前的提交检查用检查工作分支的用法，有待折叠提交的先预演一次折叠（REQ-engineer-073） | “送审”“退回和返工” | 提交检查指出找不到唯一目标的待折叠提交；上次送审的提交不是新末端的祖先，评审时发现 |
| 逐条说明怎样处理退回的问题；要求停下时确认并答复（REQ-engineer-017、REQ-engineer-018） | “退回和返工” | 评审时发现；单元超过时限 |
| 批准之后马上上车，只带自己的提交（REQ-engineer-019、REQ-engineer-021） | “上车” | 已批准的时限；合并段里出现不属于本单元的改动 |
| 批准后直接基于最新 `next_base` 构建合并段并上车，修复目标分支的单元构建时目标分支还坏着的以最新 `target_head` 为基点紧急提交，不重新送审；上车变基或解决机械性冲突改变合并段内容不触发重新评审或本地测试，推送之前只做基础检查（普通方式提交返回 409 带 `next_base`，或者申请提交窗口得到的 `next_base` 与第一段的基点不等后，重放、折叠和放上修正都没有冲突的快速重建不做基础检查）；手上有几个已批准、限制上车的依赖都已满足的单元时可以叠成一串，每段只放一个单元，后一段以前一段的末端为基点、各段基础检查同时运行，不为凑成一串等别的单元批准或等依赖满足；实质冲突停止上车并先问 architect，必要时按返工重新送审（REQ-engineer-050、REQ-engineer-022、REQ-engineer-071） | “上车”“收到异常” | 评审时发现；显式配置 `same-change` 时才可能提出 `approval-content-changed` |
| 基础检查没通过时，机械问题在同一批准下作为单独的修正提交加在合并段上，实质问题停止上车先问 architect；基点上同样不通过的不在合并段上修，检查得不出结论的重试一次后照常提交，写进 `note` 并告诉 architect（REQ-engineer-061、REQ-engineer-062） | “上车” | 评审时发现；合并段在列车上因同一问题失败 |
| 合并段检查失败时区分机械问题和实质缺陷：机械问题先 `train.cancel`、登记 `unboarded`，旧合并段分支等新合并段被接收之后再删，再从最新 `next_base` 重建修正后的合并段并在同一批准下重新上车，修复目标分支的单元重建时目标分支还坏着的以最新 `target_head` 为基点紧急提交；实质缺陷下车并返工重新送审（REQ-engineer-029） | “合并段失败”“恢复之后的合并段” | 已上车和已下车的时限 |
| 合并段检查暴露的机械问题，不论是上车引入的还是工作分支上原有的，以修正前后已批准的行为和测试的预期都不变为标准，在同一批准下修正后重建，不动工作分支、不重新送审、不重新运行本地测试；修正作为单独的提交放在最上面，`note` 写明各修正提交的标题；每次重建从批准的提交出发，重新解决冲突，再从最近一次上车的合并段分支上取来仍需要的修正；旧合并段分支等新合并段被接收之后再删；要改测试的预期或阈值的按实质缺陷返工（REQ-engineer-055） | “合并段失败”“上车” | 已上车和已下车的时限；修正在重建时丢失的，合并段再次失败；旧合并段分支留在远端的，`ref-left-behind` 异常 |
| 构建和重建合并段时先原样重放批准的提交，再以同一基点折叠待折叠提交，核对树与原样重放相同，机械修正不参与折叠、按 `note` 里的标题取回；折叠冲突而原样重放不冲突的按机械性冲突解决并写进 `note`（REQ-engineer-074，[ADR-fold-rework-fixups](../../adr/adr-fold-rework-fixups.md)） | `SKILL.md` 的“合并列车”；“上车” | 合并段的提交检查指出留下的待折叠提交；树不同时不推送 |
| 提交合并段之前先申请目标分支的提交窗口，持有窗口时在时限内提交，排队时等 `submit-window-granted`，不轮询；提交返回 409 `submit window is held` 的重新申请，因列车已满、暂停或断枝被拒的先释放窗口（`train.release`），等对应的通知后重新申请；一串的各段在一个窗口里按顺序提交，每段接收之后各自登记 `boarded`，窗口按申请的段数计满后自动结束；单元在排队或持有窗口时不再上车的释放窗口；紧急提交不申请窗口（REQ-engineer-070）；提交被拒时按错误处理：`target not found`、目标不在允许列表或 `max_targets` 的停止并告诉 architect，不重新构建也不重新提交；`branch not found` 的确认推送后重新提交；`branch_in_flight` 的按恢复之后的合并段核对、不删分支也不重新提交；基点过期的立即按返回的 `next_base` 重建再提交；列车已满、目标分支坏了或暂停的，先 `train.release`，再读一次 `train.status`，已经能接收的立即重建并提交；还不能接收的等对应的通知：列车已满的等 `target-capacity-available`，目标分支坏了的等 `target-breakage-closed`，暂停的等 `target-resumed`，收到之后读一次 `train.status` 确认已经可以接收，重新申请提交窗口并由主会话提交并登记，不为发现这些变化定期读 `train.status`；修复目标分支的单元每一次构建和重建之前读一次 `train.status`，按这时而不是批准时的状态决定：目标分支还坏着的以最新 `target_head` 为基点、以紧急方式提交，不等 `target-breakage-closed`，已经不坏的与其他单元一样；要紧急提交而车上已有另一个单元的紧急合并段的，不替换，先问 architect；紧急提交不会因为目标分支坏了被拒，其余同样按这些错误处理，基点不是插入点的重新读 `train.status` 照这一判定重建，落地结果未知的先调用 `train.sync` 再照这一判定重建；其余错误照 `detail` 改正后重新构建，被拒的分支当场删除，带 `branch_in_flight` 的除外（REQ-engineer-052、REQ-engineer-070） | “上车”“目标分支故障” | 已批准的时限；被拒的分支留在远端的异常 |
| 合并段因没有碰到的测试失败时，只通知 architect（失败的检查和测试、日志链接、`diff_files`、前车或目标分支是否同样失败）并登记 `answer` 等待记录，不开或评论 issue，不调用 `train.retry`、`train.accept`、`train.cancel`；照五类答复执行并回报：重试一次仍失败再次通知，放行时用 `train.accept` 且 `reason` 写 issue 号和结论，已知有必需检查保护不放行，等前车或目标分支处理完，取消后用同一批准重建，按实质问题返工；答复前已作废的用同一批准重建并告诉 architect；基础设施故障直接重试，碰到的测试按原规则，目标分支暂停等 `target-resumed` 通知；修复目标分支的单元以紧急方式提交、在目标分支还坏着时失败的合并段不等目标分支恢复，按原因处理，重试不因目标分支坏了被拒，失败只来自 commit status 而重试被拒的同样告诉 architect 等答复；放行之后收到 `segment-blocked` 通知、`blocked_by` 是 `branch_protected` 时告诉 architect 并等答复，不得再放行或自行取消，不为发现它定期读 `train.status`；这时合并段是通过的状态，不能用 `train.retry` 重试，按答复取消后用同一批准重建，新合并段重新运行检查，落地再被拒时再收到 `segment-blocked` 通知，照样处理（REQ-engineer-053） | “合并段失败” | issue 不是 architect 开或登记的；在等答复的，`answer` 等待记录的时限 |
| 合并段上解决冲突或加了机械修正的，写进 `boarded` 的 `note`，机械修正写明各修正提交的标题，并告诉 architect，不等答复（REQ-engineer-054） | “上车”“合并段失败” | 漏写的看不出 |
| 没有提交的单元批准之后清理，直接完成（REQ-engineer-023） | “上车” | 已批准的时限；分支还在、issue 没有关的异常 |
| 恢复或接手之后先看合并列车（REQ-engineer-024） | “恢复之后的合并段” | 已批准的时限；目标分支上有不属于任何单元的提交的异常 |
| 从通知得知合并段的结果和目标分支的变化，不派后台 agent 循环等待（REQ-engineer-057） | “上车”“收到通知” | 看不出；运行记录里有反复查询合并列车的后台 agent |
| 不为发现合并段的结果、目标分支的变化或列车空出位置定期读 `train.status`，收到通知之后可以读一次确认（REQ-engineer-059） | “上车”“收到通知” | 看不出；运行记录里主会话在通知之外反复读 `train.status` |
| 中断之后取回中断期间的通知，按编号查询还没有结果的合并段（REQ-engineer-027） | “恢复之后的合并段” | 已上车的时限 |
| 要知道合并段的结果、作废原因、失败证据或分支名时按合并段编号查询（REQ-engineer-058） | `SKILL.md` 的“查找单元的合并段”；“恢复之后的合并段”“合并段失败” | 补登 `boarded` 的分支名写错的，登记的分支不在的异常；失败归因错了的，评审或 architect 发现 |
| 落地之后清理，范围包括不带 `--force` 删除的 worktree 并核对 `.workflow/worktrees/` 下没有这个单元的目录、本机的跟踪引用、送审证据、归属在这个单元和它的工作项上、以前用隔离留下的 subagent 的 `worktree-agent-<编号>` 分支，以及工作项 `completed` 的 `note` 里按提交哈希和名字记下的 stash 和本地 tag，别的 stash 和 tag、还被 worktree 检出的 subagent 分支只告诉 owner，关闭 issue，告诉 architect（REQ-engineer-025、REQ-engineer-026） | “落地”“清理的办法” | 分支还在、issue 没有关的异常；stash、tag 和跟踪引用留下的，architect 收尾时发现 |
| 按原因自行处理或通知 architect；基础设施故障直接重试，目标分支暂停等恢复，未碰到的测试只通知+`answer` 并按五类答复处理，机械/实质和失败只来自 commit status、必需检查保护按 REQ-engineer-053（REQ-engineer-028、REQ-engineer-029、REQ-engineer-030、REQ-engineer-031） | “合并段失败”“恢复之后的合并段” | 已上车和已下车的时限 |
| 依赖不再满足时按受影响的一步处理：开工的停下，上车的不上车或下车；再次满足时换到新的提交（REQ-engineer-032、REQ-engineer-033） | “收到通知” | 上车时条件不成立的异常 |
| 上车依赖等对方上车的单元构建和重建之前确认基点包含对方；对方离开列车时先处理对方，等对方重新上车或登记落地再重建，不停下实施（REQ-engineer-069） | “上车”“恢复之后的合并段”“收到通知” | 合并段缺少对方的提交，检查失败并作废后面的合并段 |
| 撤回之后清理，先问没有落地的提交（REQ-engineer-034、REQ-engineer-035） | “收到撤回”“收到异常” | 分支还在的异常 |
| 工作分支丢失时找回（REQ-engineer-036） | “收到异常” | 登记的分支不在的异常 |
| 换下时交出提交，合并段上的机械修正例外：不放上工作分支，留着最近一次上车的合并段分支，把分支名和各修正提交的标题告诉 architect；已上车的不因换人下车，把合并段的分支名告诉 architect；已经换人的不再改动；接手的按账上的状态做（REQ-engineer-037、REQ-engineer-038、REQ-engineer-039） | “换 engineer” | 接手的 engineer 发现提交缺失 |
| 接手或移交过来之后查询单元已有的异常并处理（REQ-engineer-041） | “换 engineer” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上 |
| 计划有 8 个或更多工作项，或者预计超过 3,000 行且没写不拆理由时先问 owner，计划变更后同样核对（REQ-engineer-049） | “收到派发” | 评审时发现 |
| 实施中或送审前发现实际体量明显超出计划，尽早向 owner 报告实际体量并请它决定；需要等答复的部分登记 `answer` 等待记录，`waited_session` 写 owner，其余照做；不自行拆分，收到 `replanned` 或拆分安排后按新计划实施（REQ-engineer-060） | “工作项”“送审”“退回和返工” | 超出的体量继续送审或返工，评审时发现；`answer` 等待记录超时 |
| 送审附的证据放在项目根目录的 `.workflow/tmp/evidence-<issue 号>/`，在 worktree 里产生的也放这里，单元结束之后删掉（REQ-engineer-063） | `SKILL.md` 的“工作文件的位置”；“送审”“清理的办法” | 评审时读不到证据；单元结束之后目录还在的，architect 收尾时发现 |
| 送审写明的验证结果带运行的提交和输出结尾的汇总行，不是送审的提交的写明中间的改动为什么不影响它（REQ-engineer-064） | “送审” | 评审时退回 |
| 收到派发先在账上核对单元、issue、assignee 和消息写的计划文件，对不上的不照做、不建任何东西；消息没写计划文件而要读计划的，向 owner 要（REQ-engineer-065） | “收到派发” | 照着建了分支的，没有对应条目的分支的异常 |
| 发现上游项目的问题，带证据告诉条目的 owner（REQ-engineer-066） | “决定由谁作” | 看不出 |
| 核对落地或部署带来了什么时，看前后目标分支末端之间的全部提交（REQ-engineer-067） | “落地” | 看不出 |
| 每次送审、每次上车以及单元结束、收到派发、收到等负载的等待异常时重新量本机负载，能开工的全部开工，不再成立的 load 等待当场结束，仍不能开工的结束等待并写明真实原因；项目有不止一个 engineer 时自己接不动的未开工单元不登记 load，告诉 owner 改派，只有一个 engineer 的照常开工（REQ-engineer-072） | “并发和容量” | 等负载的等待超过时限；本机资源够却登记 load 的，owner 收到 `wait-load-started`；只有一个 engineer 却排队的单元停在未开工 |
| 送审之前用 `ledger.show` 核对单元下的全部工作项都登记了 `started` 和 `completed`，已撤下的不算，派发之后才登记的同样补登，知道实际发生时间的写 `occurred_at`，没登记完的先补登再送审；收到 `unit-work-items-open` 时对照账上自己的单元，未做完的撤回或补登 `started`、`completed`，实际时间写 `occurred_at`，确实不再做的由同条目的 owner 撤回（REQ-reconcile-089） | “送审”“收到异常” | 异常留在清单和 Dashboard 的 Audit 视图 Agent anomalies 面板上，直到工作项补登完成、撤回或说明原因 |
| 实施时读代码和文档先搜索定位、再只读需要的行，不把大文件整篇读进上下文；给 subagent 的提示词写明文件路径和行号范围，不要求它读整个大文件（REQ-workflow-103） | “给 subagent 的提示词” | 看不出；会话记录里出现整篇读取大文件的调用，或者 subagent 提示词没有写范围 |

### 项目的准备

每台机器做一次的有安装 git 2.41 或更新的版本，安装服务和 skill，并把服务的规则文件配置指向安装之后的 `rules.yaml`。`references/setup.md` 另外写明：用启动脚本启动的会话不在 Claude Code 的设置里另配遥测出口，要同时发往别处的在本机转发（REQ-telemetry-021）。它还有一节讲怎样让跳过权限提示的 engineer 在 Claude Code 的沙箱里运行：设置经启动脚本的 `--settings` 传入，写明流程要沙箱放行什么、哪些事在沙箱里做不成和改用的办法，每条说法注明依据：试过的、Claude Code 的文档，或 Claude Code 给模型的沙箱说明。这一节写明 skill 对沙箱的定位：沙箱防止 agent 意外弄坏开发环境，不是严格的安全限制；沙箱挡住正常工作时，放宽设置或让那一条命令不进沙箱，不改流程去绕开。设置例子对所有项目相同，只放开工具写缓存的目录，项目或机器特有的需要另外加。它分清两种占位文件：只在沙箱里的命令运行期间出现在项目根目录的，和以 worktree 为工作目录运行过命令之后留在 worktree 里的。所有 git 写命令和指向 worktree 的只读 git 命令都在那一条 Bash 调用上设 `dangerouslyDisableSandbox`，在沙箱之外运行。每个项目还要准备以下各项，缺一项时的表现列在最后一列：

| 准备 | 谁做 | 缺少时 |
|---|---|---|
| 用 `devflow project add` 登记项目，目标分支不是 GitHub 的默认分支时写明 | 用户 | 会话的调用被拒绝，错误列出已登记的项目；目标分支不对时，落地认不出来 |
| 仓库改名之后，再登记一次项目，并把本机各个克隆的 `origin` 改成新地址。服务不接受旧名字 | 用户 | 从没有改的克隆里启动的会话，调用被拒绝 |
| 按 develop-convention 建好 issue 类型、状态标签和关闭原因的标签 | architect，得到用户授权之后 | 改不了 issue 的状态，出现状态对不上的异常 |
| 项目使用 train 模块：train 缺省装配（`train.enabled` 缺省 `true`；若配置显式关闭则设为 `true`），共享 GitHub 凭据可用，`devflow` MCP 配置在两种会话启动的目录里有效 | 用户 | 单元批准之后上不了车，architect 也无法确认合并列车是否恢复接收 |
| 计划等工作文件所在的目录由 git 忽略，两种会话都能用绝对路径读到 | architect | 工作分支上有没有提交的文件，不能送审 |
| 决定流程要执行的对外命令要不要询问，命令的清单在 `references/setup.md` | 用户 | 没有人看着的会话停在授权提示上 |

怎样放行由用户决定。预授权是用户在会话里说的话，它不能代替 Claude Code 的权限设置，两者都需要。architect 可以向 engineer 转达用户给过的授权，不能超出它的范围。

### 判断性内容的来源

流程的骨架之外，怎样拆得好、评审看什么、怎样安排并发这类判断，取自现有的 develop-workflow skill，按下表放进各文件：

| 放进 | 取自 develop-workflow 的内容 |
|---|---|
| `SKILL.md` | 会话开始时的预授权，合并列车的目标和不上车的理由，一个会话管几个仓库，工作文件的位置，与 develop-convention 的对应 |
| `references/architect.md` | 职责和限制，交互和无人值守两种模式，拆解的方法和规模上限，提前写计划，计划的写法，评审的分段、范围和结论，目标分支故障，几个 architect 的协调 |
| `references/engineer.md` | 职责和限制，决定的来源，计划之间的冲突，收到超限计划先回问，工作项的调度，可以不开工的理由，交给 agent 的内容，送审前的自查，提交合并段被拒之后的处理，判断合并段失败的原因，未碰到的测试失败只通知 architect 并等待答复、按五类答复执行，目标分支故障，清理的检查，向 architect 报告的内容 |
| `references/setup.md` | 工作目录、对外命令的清单和 develop-convention 的准备 |

计划的工作项数、代码行数、评审体量和文件数四个数，收到 `size-drift` 或范围增长报告后的止损，以及评测、金样和界面工作的探针单元，来自规模偏差指引，不取自 develop-workflow。

取来的内容只留两种角色怎样协作的部分。一个 agent 独自工作时同样成立的做法，别的规范已经规定的，以及属于用户设置的，都不取，需要时写一句引用。

以下内容不取：几个单元共用的集成分支，使用平台合并队列的落地方式，用文件保存的账和它的看板脚本，会话之间定期对账。必须一起落地的改动放进同一个单元，单元的工作分支就是集成分支；其余几项依次由合并列车、服务的账和 Dashboard、服务的对账代替。取来的内容与骨架不一致时，以骨架为准。

architect 派发单元时，以及每次改计划之后，把计划原样复制到 `.workflow/plan-history/<issue 号>/<UTC 时间>-<摘要>.md`（REQ-architect-049）。时间写成 `20261218T031500`，摘要是内容的 SHA-256 的前 8 位，所以同一秒的两版不会重名；与最近一版摘要相同的不另存，重复执行没有影响。`.workflow/` 由 git 忽略，副本只在本机。计划的正文只留在这里，不记进账；账上只有[计划规模](design-ledger.md#计划规模)和会话报的四个数（`plan-declared-items`、`plan-code-lines`、`plan-review-lines` 和 `plan-files`）。

会话各有一个状态文件，只保存用户的预授权和 architect 的交互方式，照抄用户的原话。这两样只与一个会话有关，服务用不到，所以不记在账上；会话压缩上下文之后靠它知道自己得到过哪些授权。

## 错误与失败语义

| 情况 | 表现 | 处理 |
|---|---|---|
| 启动时服务没有运行 | 启动脚本报错退出 | 启动服务之后重新执行 |
| 会话没有经过启动脚本启动 | 没有 devflow 的工具 | 退出，用启动脚本恢复 |
| 项目没有登记，或仓库改名之后克隆的 `origin` 还是旧地址 | `unknown-project`，列出已登记的项目 | 登记项目；改名的更新 `origin`，再恢复会话 |
| 工作途中服务停止 | 调用立即失败 | 按“devflow 服务连不上时”处理，恢复之后查询一次通知；空闲时的定时查询重试 2 次、每次间隔 5 秒，仍连不上的等下一轮 |
| 启动或恢复时读不到唯一地址，或者加入专用话题失败，例如本机的 Broker 没有运行 | `list_agents` 或 `join_topic` 返回错误；会话没有有效的订阅时，应答的 `wake` 为 `false`，有有效的订阅时仍为 `true` | 照常登记会话名，读不到地址的不带地址，按应答的 `wake` 定查询周期，`wake` 为 `false` 的按 2 分钟；之后每一轮空闲查询之前再试一次，成功了用 `session.rename` 上报并加入话题 |
| 会话的 peers 地址失效：peers 适配器换了进程，会话不在服务的专用话题里（还没加入、离开了，或者服务换了专用话题），或者改了名而没有重新上报。服务从发送的结果和列出专用话题的结果得知，见 [notify](design-notify.md) | 服务已经登记到 Broker 时，查询通知的应答带 `report_peers_address: true`，或者收到服务发来的“请重新上报 peers 地址”；`wake` 不因 peers 为 `true` | 重新读唯一地址，以现在的名字调用 `session.rename` 上报，应答带 `peers_topic` 的再加入；得到 `taken-over` 的停下；读不到地址、改名或者加入失败的不因此停住，下一次应答仍要求重新上报时再做 |
| 服务没有登记到 Broker，peers 唤醒没有判为失效 | 会话没有有效的订阅时，应答的 `wake` 变为 `false`，Dashboard 的 Now 视图 Sessions 面板上 `Wake: ineffective`；有有效的订阅时 `wake` 仍为 `true`，显示 `Wake: subscription` | `wake` 变为 `false` 的，删掉定时任务，按 2 分钟的周期新建；服务重新登记到 Broker 之后，应答的 `wake` 恢复为 `true`，不需要 `woken`，再按 10 分钟重建；`wake` 仍为 `true` 的，周期不变 |
| peers 唤醒判为失效：发送出错，或者唤醒发出之后 5 分钟内没有带着相符 `woken` 的查询，判定的条件见 [notify](design-notify.md) | 会话没有有效的订阅时，应答的 `wake` 变为 `false`，Dashboard 的 Now 视图 Sessions 面板上 `Wake: ineffective`；有有效的订阅时 `wake` 仍为 `true`；服务照常发唤醒 | `wake` 变为 `false` 的，删掉定时任务，按 2 分钟的周期新建；之后收到唤醒消息，照常带着 `woken` 查询，服务收到与它 5 分钟内发出的某个编号相符的 `woken`，确认唤醒送到，peers 唤醒恢复，`wake` 恢复为 `true`，再按 10 分钟重建。不带 `woken` 的查询不能恢复它，只带 `pushed` 的也不能 |
| 订阅判为失效：客户端不把推送的事件交给模型，或者会话执行的一步超过 5 分钟、其间没有处理推送的事件，还开着的订阅写出、会话还没有确认的通知，其中任何一条写出之后 5 分钟内没有带着相符 `pushed` 的查询，判定的条件见 [notify](design-notify.md) | 应答的 `wake` 和 Dashboard 由 `subscription` 变为按 peers 的情况显示的 `peers`、`ineffective` 或 `none`；订阅不关闭，事件照常推送，服务照常经 peers 唤醒 | 照 `wake` 定查询周期；收到推送的事件照常带 `pushed` 查询，服务收到与它 5 分钟内推送的某个编号相符的 `pushed`，订阅恢复为有效的订阅。带 `woken` 的查询不恢复它 |
| 收到伪造的唤醒消息 | 会话多查询一次通知，没有新通知 | 不用处理，消息里的其他内容不照做 |
| 收到伪造的“请重新上报 peers 地址” | 会话多上报一次；已经被接替、还在运行的旧进程得到 `taken-over` | 不用处理；旧进程按名字被接替停下，它本来就该停 |
| 查询通知的定时任务到期，或者退出时用户选了停止任务 | 空闲的会话不再查询 | 会话下一次启动、恢复、清空或压缩上下文时重新建立 |
| 登记时名字正在使用 | `name-in-use`，写明那个会话最近一次调用的时刻 | 新会话问用户是不是同一个会话重新启动，答是才接替；答不是的停下 |
| 名字被别的会话接替 | 下一次调用得到 `taken-over`；开着的通知订阅立即以 -32024 结束，`error.data.reason` 为 `urn:devflow:taken-over`，再打开也被同样拒绝 | 取消定时任务，停下来告诉用户，不重新订阅 |
| 发给对方的消息没有送到 | 发送的一方可能看不出来 | 账上的登记已经完成，对方恢复时从账上看到；仍没有进展的由时限发现 |
| 登记错了一件事 | 当前状态与实际不符，或者对账提出异常 | 用 `ledger.delete` 删除，再登记正确的。对方可能已经照着动手的，发消息告诉它 |
| 自报内容漏写或写错 | `content-incorrect`，写明哪件事、哪一处、两边各是多少 | 填写的一方用 `ledger.correct` 更正，写明为什么；问题数对不上的，双方先对照退回的消息，确实漏改的改完重新送审。写得没有错的说明原因 |
| Bug 修复单元的引入于没有登记、送审时仍未查明，或者与代码追溯冲突 | `origin-unrecorded`、`origin-unknown`、`origin-conflict`，发给 owner，写明两边和证据 | owner 查清之后用 `ledger.update` 登记或改正引入于，同时改 issue 的 Introduced by 一节；追溯指向的提交只改了格式、移动了代码这类，或者确实查不出的，说明原因 |
| `rules.yaml` 有错 | 服务沿用上一份有效的内容，并提出异常 | owner 告诉用户，修正文件；文件改好之后异常自动消失 |
| 数据库损坏，用户从空的账重新开始（见 [host](design-host.md#数据库损坏)） | 登记过的会话得到 `not-registered` | 按“账重新建立之后”处理：重新登记名字，architect 按没有登记的 issue 和分支重新建立没有结束的条目，各会话补登现状。已经结束的条目、决策和统计信息不重建 |
| 更新 skill 时会话还在运行 | 规则文件立即生效，会话仍按读过的旧步骤做，定时任务仍用旧的提示词 | 服务改变会话要调用的工具时，skill 与服务同时更新；更新之后让会话重读 skill，删掉旧的定时任务再按新的提示词新建 |
| 会话没有发出遥测：用户退出了遥测，托管设置固定了出口，或者设置有误 | Dashboard 的 Now 视图 Sessions 面板在这个会话下写“No telemetry received”，会话照常工作 | 要遥测的，去掉退出开关之后恢复会话；托管设置固定了出口的，由管理托管设置的人修改；其余的用 `/status` 查设置的来源 |

会话重复执行任何一步都是安全的：重复登记返回原来那条，重复改标签没有变化，重复查询最多重复收到通知。因此拿不准一步有没有做完时，先看现状，再补做。

## 扩展点

| 要改变 | 修改的地方 |
|---|---|
| 时限 | `rules.yaml` |
| 步骤的次序 | 角色文件、`rules.yaml` 的 `previous` 和本文的[单元的次序](#单元的次序) |
| 事件对应的 issue 状态 | `SKILL.md` 的对应表和 `rules.yaml` 的 `issue-state` |
| 一件事必须写明的内容 | 角色文件和 `rules.yaml` 的 `content` |
| 增加事件、通知或异常的种类 | 先改服务的对应模块，再改角色文件和 `rules.yaml` |

时限、次序和 issue 状态的改变不需要修改或重启服务。账上只有 owner 和 assignee 两个负责人，增加第三种负责条目的角色要先改 `ledger` 和 `notify`。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 主动退出和会话退出之后：主动退出时注销自己、记下并执行用户的答复、不自己判断、确认原来的进程已经退出、接手核对 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md`、`tools/check-skill-text.sh` |
| 共用流程和角色流程 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |
| 规则文件 | 已实现 | `skills/devflow-workflow/rules.yaml` |
| 规则接收者解析和 owner fallback | 已实现 | `skills/devflow-workflow/rules.yaml`、`internal/reconcile/service.go`、`skills/devflow-workflow/references/architect.md` |
| 等待记录的登记和规则文件的等待时限 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/rules.yaml` |
| architect 和 engineer 两种主会话的分工和 agent 归属的登记：直接启动 Workflow 运行或直接派出 subagent 之后登记到它服务的单元或工作项，内层 agent 和下级 subagent 随该运行或上级的归属、不另登记，只为任务工作的核对和调查按单元拆开并各自登记，不派在账上没有单元或工作项可登记的 subagent（REQ-workflow-105） | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |
| 引入于的登记和三种异常的处理 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md` |
| 规则文件的规模上限和超限异常的处理 | 已实现 | `skills/devflow-workflow/rules.yaml`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |
| 规则文件的复查提示配置和处理办法 | 已实现 | `skills/devflow-workflow/rules.yaml`、`skills/devflow-workflow/references/architect.md`、`internal/reconcile/rules` |
| 规模偏差止损与探针单元指引 | 已实现 | `skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |
| 批准后上车，以及可选的 `same-change` 核对和 `approval-content-changed` 的处理 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/rules.yaml` |
| 上车前在合并段上做基础检查，不运行测试 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |
| 自报内容的填写、更正和计划的留存 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/rules.yaml`、`skills/devflow-workflow/scripts/plan-history.sh` |
| 启动脚本和 MCP 配置 | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/assets/mcp.json` |
| 启动脚本打开遥测，安装说明里的遥测出口 | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/references/setup.md` |
| 项目的准备 | 已实现 | `skills/devflow-workflow/references/setup.md` |
| worktree 建在 `.workflow/worktrees/` 下、建它的会话删除和删除被拒绝时的处理 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/setup.md`、`tools/check-skill-text.sh` |
| 按 `wake` 定查询周期，`delayed`、`closed_anomalies` 和 `issue-comments-before` 的处理，连不上时的重试 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md` |
| peers 地址的上报、加入专用话题、带 `woken` 的唤醒查询和重新上报的处理 | 已实现 | `skills/devflow-workflow/SKILL.md` |
| 启动脚本放行 peers 的 `list_agents`、`join_topic` 和 `send_message` | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/scripts/tests/run.sh`、`skills/devflow-workflow/references/setup.md` |
| 会话之间经 peers 发消息，收件地址原样完整复制 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/setup.md` |
| 启动脚本合并调用方追加的系统提示词 | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/scripts/tests/run.sh`、`skills/devflow-workflow/references/setup.md` |
| 启动脚本合并调用方的 `--settings` | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/scripts/tests/run.sh`、`skills/devflow-workflow/references/setup.md` |
| 启动脚本打开 Claude Code 的 MCP 事件 | 已实现 | `skills/devflow-workflow/scripts/cr.sh`、`skills/devflow-workflow/scripts/tests/run.sh`、`skills/devflow-workflow/references/setup.md` |
| 打开订阅要用户批准的客户端上，只在用户能当场批准时打开订阅 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/setup.md`、`tools/check-skill-notify-subscription.sh` |
| 在沙箱里启动 engineer 的说明 | 已实现 | `skills/devflow-workflow/references/setup.md` |
| 查询只带最近一份查询应答的 `last`，`reset` 的处理 | 已实现 | `skills/devflow-workflow/SKILL.md`、`internal/testkit/evals/session_test.go`、`tools/check-skill-text.sh` |
| 打开通知订阅，收到推送的事件时带 `pushed` 查询，收到截断标记时查询，订阅以被接替结束时停下 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/references/setup.md` |
| 从通知得知合并段的结果和目标分支的变化，按编号查询合并段 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/engineer.md`、`skills/devflow-workflow/references/architect.md` |
| 后台工作的边界、送审证据的位置和评审的核对、派发的核验、上游问题、遗留的清理和落地范围的核对、账上文字的语言、修复缺陷的单元优先、一个单元一个 engineer，几个 engineer 时的派发和冲突核对 | 已实现 | `skills/devflow-workflow/SKILL.md`、`skills/devflow-workflow/references/architect.md`、`skills/devflow-workflow/references/engineer.md` |

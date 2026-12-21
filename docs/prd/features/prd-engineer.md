# engineer

## 问题陈述

一个 engineer 同时手上有几个[单元](../../glossary.md)，各自在等评审、等依赖或等落地。它要让每个单元都不闲着，送出去的内容经过检查，并且在中断、退回和换人时不丢提交、不重复上车。

## 范围

- 接受派发、开工、实施、送审和返工。
- 上车、落地之后的清理、合并段失败的处理。
- 恢复、撤回和换人时的处理。

### 范围之外

- 计划的内容和验收的结论，见 [architect](prd-architect.md)。
- 与 architect 共用的次序和办法，见[流程要求](prd-workflow.md)。
- 合并段的检查和排队，由服务内的 train 模块负责。

## 参与者

- engineer：主会话调度单元的工作，登记账，操作合并列车，与 architect 沟通。本文说 engineer 安排的具体工作，都由它启动的 Workflow 或 subagent 去做，主会话只负责安排和查看结果。
- engineer 启动的 Workflow 和派出的 subagent：做一个单元里的具体工作，例如实施工作项、跑测试、构建合并段。
- architect：答复提问，给出评审的结论。

## 功能需求

### REQ-engineer-001

计划缺内容、有矛盾、与代码不符，或者遇到要决定的事时，engineer 必须先问条目的 owner，一次问清。

- **验收**：计划里有两处矛盾，owner 收到一条写明两处的提问，没有直接提给用户的待定事项。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-002

等待答复期间，engineer 必须继续做不受影响的部分。

- **验收**：一个工作项在等答复，同一单元的其他工作项完成。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-003

收到派发之后，engineer 必须与自己手上没有结束的单元的计划对照，有冲突的告诉 owner。

- **验收**：新派发的单元与进行中的单元改同一个函数，owner 在开工之前收到说明。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-004

限制开工的依赖没有满足时，engineer 不得开工。

- **验收**：派发一个等批准的单元，对方批准之前没有开工的登记，通知到达之后开工。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-005

一个单元在等评审、等依赖或等落地时，engineer 必须继续做其他可以做的单元。

- **验收**：单元 12 在等评审，单元 13 在这期间开工。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-006

engineer 必须安排 Workflow 或 subagent 为每个单元建单独的 worktree 和工作分支，分支名符合 develop-convention。

- **验收**：同时进行的两个单元各有一个 worktree 和一个分支，开工的登记里是各自的分支。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-007

单元里互不依赖的工作项，engineer 必须安排它们同时实施：交给不同的 subagent，或者同一个 Workflow 运行里的不同 agent。

- **验收**：有三个互不依赖的工作项，它们开工和完成的时间相互重叠。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-008

开始实施一个工作项时，engineer 必须登记它开工，有自己的分支的写明分支。

- **验收**：用单元查询，正在实施的工作项是“In progress”，还没有开始的是“Created”。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-009

工作项完成并通过定向测试之后，engineer 才可以登记它完成。

- **验收**：定向测试失败的工作项没有完成的登记，修好之后才有。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-010

全部工作项完成之后，engineer 必须安排 Workflow 或 subagent 把它们汇合到单元的工作分支，并一起运行相关的测试。

- **验收**：两个工作项各自通过测试、合在一起失败，单元没有送审，修好之后才送审。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-011

工作项汇合到单元的工作分支并通过测试之后，engineer 必须安排 Workflow 或 subagent 清理各工作项自己的分支和 worktree。

- **验收**：单元送审时，本机只有单元自己的分支和 worktree。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-012

送审和上车之前，engineer 必须查看账上有没有没处理的计划变更或撤回，有的先处理。

- **验收**：计划变更的消息没有送到，engineer 在送审之前从账上看到，安排 Workflow 或 subagent 按新计划修改，改完之后才送审。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-013

工作分支有没有提交的改动，或者要求的检查没有通过时，engineer 不得送审。

- **验收**：送审的提交是工作分支的末端，要求的检查都有通过的结果。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-015

没有提交的单元送审时，engineer 必须写明做了什么、结果是什么。

- **验收**：在测试环境核对的单元送审，账上的送审说明和发给 architect 的消息里有核对的项目和结果。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-016

送审之后，engineer 和它启动的 Workflow、subagent 都不得改动工作分支；确实要改的，engineer 必须先登记开工，改完重新送审。

- **验收**：送审之后发现问题，账上依次是送审、开工、送审，批准的是后一次送审的提交。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-017

退回之后重新送审时，engineer 必须逐条写明每个问题怎样处理的。

- **验收**：退回时列了三个问题，重新送审的消息对三个都有说明；有不同意见的写明理由。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-018

批准或上车之后收到要求停下的计划变更，engineer 必须确认单元不在合并列车上并答复 architect：没有上车的不再上车，已上车的下车，已落地的答复已落地。

- **验收**：分别在已批准、已上车和刚落地时要求停下，engineer 的答复与实际一致，前两种都没有落地。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-019

单元批准、限制上车的依赖也满足之后，engineer 必须立即上车，不等其他单元。

- **验收**：两个单元先后批准，第一个上车时第二个还在评审。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-021

从对方分支切出来的单元上车时，合并段必须只含这个单元自己的提交。

- **验收**：对方批准之后又返工过，叠加的单元的合并段里没有对方的旧提交。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-022

Workflow 或 subagent 构建合并段时，必须在临时 worktree 或临时分支上基于最新 `next_base` 重放本单元提交并解决冲突。机械性冲突（相邻行、导入、格式、重命名、测试位置调整等，按双方改动即可确定，且不改变已批准的行为、公开接口、范围和验收标准）由 engineer 或上车 subagent 在合并段上用推理解决，并在登记 `boarded` 的 `note` 简要写明冲突和解决理由，直接上车。需要改变行为语义、公开接口或契约、数据结构、范围或验收标准的实质冲突，engineer 必须停止上车，不提交未解决或超范围的合并段，先问 architect；必要时按返工登记 `started` 重新送审。已上车才发现实质问题的，先取消合并段并登记 `unboarded` 清理，再按返工处理。

- **验收**：合并段与目标分支有机械性冲突，engineer 在合并段上解决并登记 `boarded`，`note` 写明冲突和解决理由，账上没有新的送审或批准就上车；冲突需要改变已批准的行为或接口时，engineer 停止上车并询问 architect，按返工登记 `started`、重新送审取得批准之后才上车。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-023

没有提交的单元批准之后，engineer 必须安排 Workflow 或 subagent 清理这个单元，再关闭 issue、登记完成并告诉 architect，不得上车。

- **验收**：这种单元的事件里有批准和完成，没有上车，登记完成时 worktree 和分支已经清理，architect 收到消息。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-024

恢复、压缩上下文或接手单元之后，engineer 必须先查看已批准、已上车和已下车的单元在合并列车上的实际情况，再决定怎么做。

- **验收**：会话在提交合并段之后、登记上车之前退出，恢复之后补登上车，没有第二个合并段。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-025

收到单元落地的通知之后，engineer 必须安排 Workflow 或 subagent 清理这个单元，清理完成之后关闭它的 issue。

- **验收**：单元落地之后，worktree、本地和远端的分支、PR 都已清理，issue 已经关闭。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-026

任务的单元全部结束，或者单元不属于任何任务时，engineer 必须在清理之后告诉 architect。

- **验收**：任务的最后一个单元清理完毕，architect 收到消息；之前的单元清理之后没有消息。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-027

等待合并段结果的过程中断之后，engineer 必须重新等待，并补看中断期间的结果。

- **验收**：中断期间合并段检查失败，engineer 重新等待之后按失败处理，没有一直等下去。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-028

合并段失败时，engineer 必须按失败原因分别处理：基础设施故障（检查被取消、超时或没能启动）在合并列车上重试，不下车，也不登记；目标分支暂停时等 `target_resumed` 之后继续；合并段碰到的测试或它所测的代码失败，按机械问题和实质缺陷的规则处理（REQ-engineer-029、REQ-engineer-055）；合并段没有碰到的测试失败，按 REQ-engineer-053 只通知 architect 并登记 `answer` 等待记录，不判断是否时好时坏，不自行重试、放行或取消。已知目标分支声明了必需检查保护（GitHub `required_status_checks`，严格模式），以及失败只来自 commit status 等例外，按 REQ-engineer-053 处理。

- **验收**：基础设施故障使检查失败，重试之后落地，账上只有一次上车，没有下车；目标分支暂停时合并段没有重试、放行或取消，等 `target_resumed` 之后继续；合并段碰到的测试失败按机械问题或实质缺陷的规则处理；合并段没有碰到的测试失败时，engineer 只通知 architect 并登记 `answer` 等待记录，没有调用 `train.retry`、`train.accept` 或 `train.cancel`，也没有开 issue、评论已有 issue 或判断是不是时好时坏；已知目标分支声明必需检查保护或失败只来自 commit status 的，按合并段没有碰到的测试失败的答复和例外处理。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-029

合并段因单元的内容失败时，engineer 必须区分机械问题和实质缺陷：因上车变基或解决冲突引入、修正后仍在已批准意图内的机械问题（格式、lint、导入、编译错误等），必须先 `train.cancel` 停掉失败的合并段、登记 `unboarded`，旧合并段分支等新合并段被 train 模块接收之后再删（见 REQ-engineer-055），再从最新 `next_base` 重建修正后的合并段，在同一批准下重新提交并登记 `boarded`；失败合并段仍是开着的，不能直接修改它或对同一分支重复提交。这个过程不动工作分支、不重新送审。说明已批准行为有缺陷或需要实质修改的，必须同样先下车，登记下车和原因，告诉 architect，再返工并重新送审。

- **验收**：合并段因上车冲突解决引入的 lint 或编译问题失败，engineer 先取消失败的合并段、登记 `unboarded`，再从最新 `next_base` 重建修正后的合并段并重新上车，旧分支在新合并段被接收之后删除，账上依次有 `unboarded`、`boarded`，没有新的送审或批准；测试因单元的改动或已批准行为的缺陷失败，账上依次是下车、开工、送审、批准、上车。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-030

目标分支前进、合并段作废或下车之后需要重新构建时，engineer 必须安排 Workflow 或 subagent 基于最新 `next_base` 重新构建合并段并再次上车，不需要重新送审，使用同一批准；直到单元被实质退回、返工、撤回、改计划或重新开始。

- **验收**：受前面的合并段连累而作废或目标分支前进后，engineer 基于新的 `next_base` 重建合并段并登记 `boarded`，账上依次是下车、上车或只有新的上车，中间没有送审；单元被退回后按返工重新送审取得新批准。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-031

合并段被别人取消时，engineer 必须登记下车，并先问 architect 原因。

- **验收**：用户取消一个合并段，单元变为“Unboarded”，architect 收到询问，得到答复之前没有重新上车。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-032

已开工的单元依赖不再满足时，engineer 必须停下受影响的 Workflow 和 subagent；已批准的先不上车，已上车的先下车。

- **验收**：叠加的单元已上车，对方重新开始，单元下车；对方再次落地之后重新上车。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-033

已开工、还没送审的叠加的单元，依赖再次满足之后，engineer 必须先安排 Workflow 或 subagent 把工作分支换到对方的新提交上，再继续。

- **验收**：对方退回之后再次批准，叠加的单元的工作分支基于对方新批准的提交。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-034

单元撤回之后，engineer 必须停下为它工作的 Workflow 和 subagent，安排 Workflow 或 subagent 清理这个单元，没有落地的提交按 architect 的消息保留或丢弃，再告诉 architect。

- **验收**：撤回时写明保留提交，worktree 和 PR 已清理，提交仍能找到，architect 收到消息。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-035

清理时发现没有落地的提交而不知道要不要保留，engineer 必须先问 architect，不得直接删除。

- **验收**：已结束单元的分支上有没落地的提交，得到答复之前分支还在。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-036

没有结束的单元，工作分支已经不在时，engineer 必须先安排 Workflow 或 subagent 找回，找不回来的告诉 architect。

- **验收**：误删工作分支，engineer 安排 subagent 从本机的提交恢复它，异常消失；提交也找不到时，architect 收到消息。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-037

被换下的 engineer 必须停下为这个单元工作的 Workflow 和 subagent，安排 Workflow 或 subagent 把提交都放到工作分支上，并告诉 architect 做到哪里；不得删除分支。已上车的单元不得因换人下车，engineer 必须把合并段的分支名告诉 architect，由接手的 engineer 继续等结果。合并段上的机械修正是例外：engineer 不得把它放到工作分支上，必须留着最近一次上车的合并段分支，并把这个分支的名字和各修正提交的标题告诉 architect。

- **验收**：engineer-1 被换下，工作分支上有全部提交，architect 收到进度；已上车的单元没有被取消，账上没有 `unboarded`，合并段分支还在远端，architect 收到的进度里有这个分支的名字；单元的合并段上有机械修正的，工作分支上没有这些修正的提交，也没有出现 `commits-after-submit`，最近一次上车的合并段分支还在远端，architect 收到的进度里有这个分支的名字和各修正提交的标题。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-038

被换下的 engineer 发现 assignee 已经是别的会话时，必须只停下自己启动的 Workflow 和 subagent；它和它们都不得改动合并段和工作分支，它也不得登记。

- **验收**：派发给 engineer-2 之后 engineer-1 才恢复，单元的事件、合并段和工作分支都没有来自 engineer-1 的改动。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-039

接手的 engineer 必须按账上的状态接着做：进行中的沿用登记过的工作分支，不再登记开工；已送审的等结论。

- **验收**：engineer-2 接手进行中的单元，安排 Workflow 在原来的工作分支上继续实施和提交，账上没有新的开工。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-040

送审之后收到很久没有结论的异常时，engineer 必须再发一次消息给 architect，仍没有回应的提出待定事项。

- **验收**：architect 已退出，engineer 重发之后没有回应，待定事项里写明哪个单元在等评审。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-041

接手单元之后，engineer 必须查询这个单元已有的异常并处理，包括安排 Workflow 或 subagent 清理已落地和已撤回的单元。

- **验收**：单元落地之后分支还在，异常已经发给 engineer-1；engineer-2 接手，没有再收到通知，查询之后安排 subagent 清理分支，自己关闭 issue，异常消失。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-042

送审时，engineer 必须写明这一轮改动的基点：从目标分支切出的写分开的位置，叠加的单元写切出时上游单元的提交。

- **验收**：单元 12 叠在单元 11 上，送审写明的基点是切出时单元 11 的提交，改动规模不含单元 11 的改动。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-043

退回之后重新送审时，engineer 必须报处理了几个问题，说明了理由而不改的也算。

- **验收**：退回时有三个问题，改了两个，一个写明不改的理由，重新送审报的处理数是 3。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-044

限制开工的工作项依赖没有满足时，engineer 不得把这个工作项交给 Workflow 运行或 subagent 实施，其余工作项照常进行。单元没有未满足的开工依赖、但所有活动工作项（未撤回、未结束）都有未满足的限制开工依赖时，engineer 不得靠登记单元 `started` 绕过异常或计时，也不得开始任何工作项或按已开工继续送审，应等待依赖满足，或者请 architect 补单元依赖、调整计划或工作项依赖；单元已登记 `Started` 但还没有工作项开工时同样适用。确实在等工作项依赖时（包括单元已开工并有进展后剩余工作项被挡住），收到 `overdue` 应使用 `reconcile.dismiss` 说明原因，并写明哪些未完成工作项（编号和标题）被哪些依赖条目挡住（依赖目标、等待事件 `until` 和 `blocks`），不能只写笼统原因，也不能用等待记录代替。

- **验收**：工作项 3 依赖另一个单元的工作项 2 完成；工作项 2 完成之前，工作项 3 没有交给 agent，工作项 1 已在进行；工作项 2 完成之后，工作项 3 交给 agent。单元没有未满足开工依赖，所有未撤回活动工作项都因未满足的开工依赖不能开工；依赖满足之前，engineer 不登记单元 `started`、不开始任何工作项、不按已开工送审，应等待依赖满足或请 architect 补依赖、调整计划；单元已登记 `Started` 但还没有工作项开工时也不继续送审；单元已开工并有进展后剩余活动工作项在等依赖而收到 `overdue` 时，`reconcile.dismiss` 的原因写明未完成工作项的编号和标题，以及挡住它们的依赖目标、`until` 和 `blocks`，不只写笼统原因，也不以等待记录代替。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-045

派发之后没有马上开工、也没有登记等待记录的，engineer 登记开工时必须写明缘由，说明等了什么。

- **验收**：派发之后因本机负载不够或与某个单元冲突而没有马上开工，又没有登记等待记录，登记开工的缘由写明等的是哪一种、与哪个单元冲突；收到派发就开工的可以不写缘由。登记过等待记录的，开工的起因指向它，缘由里不重复等待的原因。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-046

engineer 的主会话必须只做调度：接收派发和通知，决定启动哪些 Workflow、派出哪些 subagent，查看它们的结果，登记账，提交合并列车，与 architect 沟通。写代码、跑测试、调查问题，以及用 git 变基、构建合并段和推送，都必须交给 Workflow 或 subagent。

- **验收**：engineer-1 实施单元 15 直到上车，代码文件的改动、测试的运行、变基和推送都出自它启动的 Workflow 和派出的 subagent，主会话只有登记、查询、提交合并列车和发消息。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-047

engineer 派出的每个 subagent 必须只为一个单元工作。

- **验收**：engineer-1 同时实施单元 15 和单元 16，没有一个 subagent 同时改动或检查这两个单元。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-048

engineer 启动的每个 Workflow 运行必须只服务一个单元；其中的几个 subagent 可以同时实施这个单元的不同工作项。

- **验收**：单元 15 有三个互不依赖的工作项，engineer-1 启动一个 Workflow，其中三个 subagent 同时各做一个；单元 16 的工作另由一个 Workflow 运行完成。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-049

收到的计划有 8 个或更多工作项，或者预计代码行数超过 3,000 行，而没有写明不能拆的理由时，engineer 必须先问条目的 owner 再开工；收到答复或计划改好之后即可开工，不需要计划回到上限以内，owner 说明保留现状的理由的，照它的答复做。每次计划变更后，engineer 都必须按这两个上限重新核对。

- **验收**：派发的计划有 8 个工作项或预计代码行数超过 3,000 行，又没有写明不能拆的理由，engineer 先问 owner，收到答复或计划改好之后即可开工，不需要计划回到上限以内，owner 说明保留现状理由的，照它的答复做；计划变更后再次超过这两个上限又没有写明理由的，同样先问 owner。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-050

单元批准之后，engineer 可以直接基于最新 `next_base` 在临时 worktree 或临时分支上构建合并段并上车，不需要再次送审或取得新批准；批准即上车授权。上车因变基或解决机械性冲突而改变合并段内容，不触发重新送审、重新批准或重新运行本地测试。工作分支保持批准的提交不变；批准后向工作分支推送新提交仍按 `commits-after-submit` 处理，不新增禁止批准后编辑工作分支的临时规定。

- **验收**：单元批准后目标分支前进，engineer 基于最新 `next_base` 重建合并段并登记 `boarded`，账上只有一次 `approved` 和这次 `boarded`，没有新的 `started`、`submitted` 或 `approved`；`boarded` 写明合并段的 `branch`、`commit` 和 `base`，工作分支的本地和远端末端仍是批准的提交，没有被 rebase 或 amend；随仓库规则不产生 `approval-content-changed` 或 `commits-after-submit`；批准后向工作分支推送新提交，仍按 `commits-after-submit` 提出异常。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-052

`train.submit` 没有接收合并段时，engineer 必须按返回的错误处理，单元保持已批准，不登记：返回 `not-found` 且标题是 `target not found`、400 `invalid-argument` 说明目标不在允许列表里，或者 409 `conflict` 带 `max_targets` 的，必须停止上车，告诉 architect，不重新构建也不重新提交；普通提交返回 409 并带 `next_base` 的，立即以返回的 `next_base` 为基点重新构建、用新的分支名推送并再次提交，不重新送审；返回 409 并带 `capacity`，或者返回 `invalid-state`（目标分支坏了或暂停）的，先读一次 `train.status`，已经能接收的立即重新构建并提交，还不能接收的从这次 `train.status` 返回的 `cursor` 开始等，等到列车上有合并段落地或作废、目标分支坏了的记录关闭或者目标分支恢复，再从最新 `next_base` 重新构建，由主会话提交并登记 `boarded`，替它等待的 subagent 不提交也不登记。修复目标分支的紧急提交返回 404 `target not found`、400 `target is not allowed` 或 409 `max_targets` 的，同样停止并告诉 architect；返回 409 而标题是 `base is not an insert point` 的，以返回的 `insert_points` 的第一项为基点重新构建并提交；返回 `invalid-state` 并带 `landing_segment_id` 的，先调用 `train.sync`，再以 `train.status` 新的 `target_head` 为基点重新构建并提交，仍然同样被拒的告诉 architect。返回 `not-found` 而标题是 `branch not found` 的，确认分支推送成功之后重新提交，分支已经不在的重新构建后再提交；其余错误照返回的 `detail` 和 train 模块的文档改正之后重新构建再提交；带 `branch_in_flight` 的表示有还没结束的合并段正在使用这个分支，按恢复之后的合并段核对，不删分支也不重新提交。没有接收的合并段分支必须当场从远端删除，返回带 `branch_in_flight` 的除外；`train.submit` 没有应答的，先读 `train.status` 确认分支有没有被接收。

- **验收**：engineer 读取 `next_base` 之后另一个合并段先被接收，提交返回 409，engineer 按返回的 `next_base` 重建并再次提交成功，账上只有这一次上车，中间没有送审，远端没有留下被拒的分支；列车已满时提交返回 409 并带 `capacity`，engineer 在前面的合并段落地之后提交成功，这次落地发生在被拒之后、engineer 读 `train.status` 之前的，engineer 不等新的事件，立即提交成功；目标分支坏了期间批准的单元，账上在目标分支坏了的记录关闭之前没有上车，关闭之后上车，`boarded` 由 engineer 的主会话登记；提交返回 `target not found`、目标不在允许列表里、`max_targets`，或者 `train.status` 返回 `not-found` 时，engineer 没有重新构建或重新提交，账上该单元没有登记 `boarded`，architect 收到消息；提交返回 `branch not found` 时，推送成功之后重新提交；提交返回带 `branch_in_flight` 的，分支没有被删除，也没有重新提交；修复目标分支的紧急提交在读取 `target_head` 之后又有合并段落地而被拒，engineer 以返回的 `insert_points` 的第一项为基点再次提交成功；紧急提交返回带 `landing_segment_id` 的 `invalid-state` 时，train 模块先收到 `train.sync`，之后才收到再次的紧急提交。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-053

合并段因没有碰到这个测试和它所测的代码的测试失败时（疑似时好时坏、车上前面的合并段或目标分支引起、环境问题都算），engineer 必须只通知 architect：写明失败的检查和测试、日志链接、`diff_files`，以及车上前面的合并段或目标分支是否同样失败，并登记 `answer` 等待记录。通知之前和收到答复之前，engineer 不判断是否时好时坏，不开 issue、不在已有 issue 上补充记录，也不得调用 `train.retry`、`train.accept` 或 `train.cancel`。收到 architect 答复后，engineer 必须按五类答复之一执行并回报结果：答复重试一次的，用 `train.retry` 重试一次，重试之后仍然失败的再次通知 architect 并登记 `answer` 等待记录，由 architect 再决定；答复放行的，用 `train.accept` 放行，`reason` 写 issue 号和 architect 的结论，已知目标分支声明了必需检查保护（GitHub `required_status_checks`，严格模式）的不放行；答复等车上前面的合并段或目标分支处理完的，等相应合并段落地或目标分支恢复处理后再继续；答复取消后用同一批准重建的，用 `train.cancel` 取消、登记 `unboarded`，再用同一批准重建并上车；答复与本单元有关的，按实质缺陷下车返工。合并段在答复前已作废的，engineer 用同一批准重建并上车，同时告诉 architect，issue 的处理仍由 architect 负责。`train.accept` 只改 train 模块的记录，不改 GitHub 上的检查结果：它把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件（payload 带 `accepted_failure=true` 和原因）。默认没有 GitHub 必需检查时，下一次 tick 正常落地，不出现 `blocked_by=branch_protected`，不需要取消或重建。只有 GitHub 以 422 因分支保护或必需检查拒绝落地（目标分支声明并强制执行必需检查，GitHub `required_status_checks`，严格模式时即必需检查拒绝），或以带保护标记的 403 拒绝时，才不产生 `segment_landed`、失败或作废事件，`blocked_by` 为 `branch_protected` 只能从 `train.status` 看到，所以等待的 subagent 在每次 `train.events` 返回后和等候到期时都必须读 `train.status`，看到这个合并段仍是 `passed` 而 `blocked_by` 为 `branch_protected` 时立即交回主会话；主会话收到后告诉 architect 目标分支声明了必需检查保护（严格模式），不得再放行，等 architect 答复取消后用同一批准重建并上车，或者按答复重试一次，让新合并段重新运行检查，不得只等 `train.events` 而不再读 `train.status`。已经知道目标分支声明了必需检查保护（事先知道 GitHub 声明了 `required_status_checks`，或者读到过 `blocked_by=branch_protected`）的，engineer 不得调用 `train.accept`；architect 答复再重试一次的，engineer 用 `train.retry` 重试，这一次重试仍然失败的再次通知 architect 并登记 `answer` 等待记录，由 architect 再决定。`train.retry` 因目标分支暂停返回 `invalid-state` 的，engineer 不得放行或取消，必须等目标分支恢复之后再重试。目标分支没有暂停也没有坏，`train.retry` 返回 `invalid-state` 而失败只来自 commit status 的：已经知道目标分支声明了必需检查保护（严格模式）的，不放行，再次通知 architect 等它答复；不知道的，把这次返回的情况告诉 architect，按答复放行时用 `train.accept` 放行，`reason` 写原因或 issue 号，放行之后照上面检查 `train.status`，答复取消后用同一批准重建的照答复处理。这类 Bug issue 的开、登记、补充记录和关闭都由 architect 负责，engineer 不得自行处理。

- **验收**：合并段因一个没有碰到的测试失败时，engineer 只通知 architect，写明失败的检查和测试、日志链接、`diff_files` 以及车上前面的合并段或目标分支是否同样失败，并登记 `answer` 等待记录；收到 architect 答复之前，engineer 没有判断是否时好时坏，没有开或评论 issue，也没有调用 `train.retry`、`train.accept` 或 `train.cancel`；architect 答复重试一次时，engineer 用 `train.retry` 重试并回报结果，重试仍失败时再次通知 architect 并登记新的 `answer` 等待记录；答复放行时，engineer 用 `train.accept` 放行，train 模块记录的放行原因有 issue 号和 architect 的结论；默认没有 GitHub 必需检查时，放行之后合并段正常落地，`train.status` 中没有 `branch_protected`，没有取消或重建；在目标分支声明并强制执行 `required_status_checks` 的严格模式下，放行之后合并段仍为 `passed` 且 `blocked_by` 为 `branch_protected` 的，等待的 subagent 读到状态并交回，engineer 告诉 architect 并等答复，没有再次放行或自行取消，答复取消后用同一批准重建时账上依次有 `unboarded`、`boarded`，没有新的送审或批准，新合并段重新运行了检查；已经知道目标分支声明了必需检查保护时，engineer 没有调用 `train.accept`，答复再重试一次仍失败时再次通知 architect 并等答复；`train.retry` 因目标分支暂停返回 `invalid-state` 时，engineer 没有放行或取消，等目标分支恢复之后重试；合并段在答复前已经作废的，engineer 用同一批准重建并上车，并告诉 architect；Bug issue 的新建、补充记录和关闭都由 architect 完成，engineer 没有自行处理。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-054

engineer 在合并段上解决冲突或加了机械修正的，必须在登记 `boarded` 的 `note` 里写明，机械修正写明各修正提交的标题，并在登记之后发消息告诉条目的 `owner`，逐个文件写明冲突怎样解决、修正了什么；发完消息不等答复，合并段照常检查和落地。

- **验收**：合并段上解决了两个文件的机械性冲突，`boarded` 的 `note` 写明这两个文件，architect 收到逐个文件的说明；合并段上有机械修正的，`note` 写明各修正提交的标题；engineer 没有等 architect 答复，合并段检查通过后落地。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-engineer-055

合并段检查暴露的机械问题，不论是上车时引入的还是工作分支上原有的，engineer 都必须在同一批准下修正后重建合并段，不动工作分支，不重新送审，也不重新运行本地测试。机械问题是修正前后已批准的行为和测试的预期都不变的问题，例如格式、lint、导入、编译错误或漏掉的生成文件；修正要改测试的预期或阈值、行为、公开接口、范围或验收标准的，以及失败说明已批准的行为有缺陷的，是实质缺陷，拿不准的也按实质缺陷，engineer 必须下车返工并重新送审。机械修正必须作为单独的提交放在合并段最上面，不和冲突的解决混在一起，`boarded` 的 `note` 写明各修正提交的标题。每次重建合并段，engineer 必须从批准的提交出发，对着当前的 `next_base` 重新解决冲突，再从最近一次上车的合并段分支上取来仍需要的修正提交，不得重放最近一次的合并段本身；在新基点上不再需要的修正不带，并在 `note` 里写明。用同一批准重建时，旧合并段的远端分支必须等新合并段被 train 模块接收之后再删；单元被退回或实质返工的，engineer 必须先把修正随返工在工作分支上改掉，再删除旧合并段分支。

- **验收**：合并段因工作分支上原有的 lint 问题失败，engineer 取消失败的合并段，账上依次有 `unboarded`、`boarded`，没有新的 `started`、`submitted` 或 `approved`，工作分支的本地和远端末端仍是批准的提交；新合并段最上面是单独的修正提交，`boarded` 的 `note` 写明它们的标题；旧合并段分支在新合并段被接收之前还在远端，接收之后被删除；修正之后合并段受前面的合并段连累而作废，重建的合并段仍带着这个修正提交；本单元曾为适配车上前面的某个合并段解决冲突，那个合并段被取消之后重建的新合并段里没有这次冲突解决，只为适配它而加的修正也没有带上，`note` 写明没带的修正；要放宽测试阈值才能通过的，账上依次是 `unboarded`、`started`、`submitted`、`approved`、`boarded`。
- **状态**：已实现
- **端到端测试**：未实现

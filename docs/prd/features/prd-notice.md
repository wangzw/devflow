# 通知

## 问题陈述

会话在等依赖、等落地、等用户答复时没有别的办法得知结果，逐个去查外部系统和账又浪费上下文。系统要把发生的事告诉该知道的会话，会话不在时也不丢。

## 范围

- 哪类事件发给谁，[通知](../../glossary.md)写什么，怎样送到，包括合并列车上合并段和目标分支的变化。
- 经 peers（[REF-peers](../../references.md)）对会话的[唤醒](../../glossary.md)。

### 范围之外

- 派发、送审、退回、批准、提问和答复，由会话自己发消息给对方。
- 接收者在不在线、忙不忙、有没有处理，不影响通知的产生和保存。
- 会话什么时候查询通知、多久查询一次，收到唤醒消息之后做什么，怎样上报 peers 地址，见[两个角色共用的流程要求](prd-workflow.md)。
- 有通知处理不了时提出的异常，见[对账](prd-reconcile.md)。

## 参与者

- architect 和 engineer：查询并处理发给自己的通知。

## 功能需求

### REQ-notice-001

会话查询通知时，系统必须立即答复，有新通知时返回这些通知，没有时返回空列表，不等待新的通知。

- **验收**：engineer-1 的单元落地之后查询，得到这条通知；带上它的编号再查询，立即得到空列表。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-002

条目的依赖变为满足，或者满足之后又不满足时，系统必须通知等待的那个条目：已派发的通知 assignee，没派发的通知 owner。

- **验收**：单元 15 等单元 12 落地：15 没派发时 12 落地，architect-a 收到；已派发给 engineer-1 时，engineer-1 收到。等的是批准而对方批准后又退回时，同一个接收者再收到一次。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-003

单元落地时，系统必须通知它的 assignee。

- **验收**：单元 12 落地，engineer-1 收到通知，写明提交。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-004

任务的单元全部结束时，系统必须通知任务的 owner。

- **验收**：任务有三个单元，最后一个结束时 architect-a 收到一条通知，前两个结束时没有。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-005

任务已经结束时，系统不得通知它的单元全部结束。

- **验收**：撤回任务并同时撤回它的全部单元，没有单元全部结束的通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-006

不属于任务的单元结束时，系统必须通知它的 owner。

- **验收**：一个没有上级的单元落地，architect-a 收到通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-007

对应条目的 issue 有了新评论时，不论是谁写的，系统必须通知条目的 owner。

- **验收**：用户和 engineer-1 先后在单元的 issue 上写评论，architect-a 各收到一条通知。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/comments_history_test.go` `TestNotifyExternalCommentsHistory`、`TestNotifyIssueCommentsBeforeShelving`

### REQ-notice-009

待定事项有了结果时，系统必须通知条目当前的 owner 和 assignee；不属于任何条目的，通知提出它的会话。

- **验收**：单元换过 engineer 之后登记结果，通知发给现在的 owner 和 assignee；一个外部故障的待定事项有了结果，提出它的会话收到。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-010

目标分支的 CI 失败或恢复时，系统必须通知本项目所有条目的 owner，不论条目是否已结束，每个会话只收到一次。服务读不到的几种 CI 结果除外：服务开始或者重新开始读取这个目标分支的 CI 时，创建得已经很久、那时还没有结束的运行；已经不在服务最近读到的结果里才被重跑的运行；同一秒创建、一次列不完的大量运行；升级时还没有结束的一轮里运行多到列不全的。

- **验收**：项目的条目分属 architect-a 和 architect-b，最后一个单元落地后 CI 失败，两个会话各收到一条，内容写明提交和失败的检查；恢复时同样各收到一条。同时有部署在等人审批的，失败照样立即通知；恢复之后重跑又失败的，再通知一次。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/ci_history_test.go` `TestNotifyTargetCIHistoryRerun`、`TestNotifyTargetCIHistoryWriteFaultRollsBack`、`internal/testkit/scenarios/notices/ci_test.go` `TestNotifyTargetCIFailureWithWaitingDeployment`、`internal/testkit/scenarios/notices/outage_test.go` `TestNotifyOutageCIRecovery`、`TestNotifyOutageFailureAndRecoveryNoNotice`

### REQ-notice-011

对账发现异常时，系统必须通知这种异常规定的接收者。条目作用域的异常要求 `assignee` 而条目没有 `assignee` 时，发给条目的 owner，不因为缺少 assignee 跳过；规则同时要求 owner 和 assignee，或者两者是同一个会话时，同一个会话只通知一次。

- **验收**：单元已落地而 issue 一直没有关，engineer-1 收到通知；没有登记的 issue，本项目所有条目的 owner 收到；派发前还没有 assignee 的单元，建立或重新开始满 6 倍时限没有派发，architect-a 收到通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-012

规定的接收者空缺时，系统必须只通知其余的接收者。异常规定的 owner 和 assignee 都空缺，或者项目作用域的异常没有接收者时，仍只通知其余的接收者；一个接收者都没有的暂不通知，留在清单里，接收者出现后再发。事件通知的路由规则不变。

- **验收**：一条发给 owner 和 assignee 的异常属于任务，只有 owner 收到；单元 owner 和 assignee 都为空时，派发前超时的异常留在清单里，没有会话收到通知，登记 owner 之后下一次核对才通知它；项目作用域的异常没有接收者时不通知任何会话；其余事件通知的接收者与原来相同。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-013

派发、送审、退回和批准，系统不得通知。

- **验收**：依次登记这些事件，双方都没有收到通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-014

合并段检查失败或作废时，系统必须通知上车登记了这个合并段的单元的 owner 和 assignee，以及提交这个合并段的会话。

- **验收**：engineer-1 提交单元 12 的合并段并登记上车，合并段检查失败，architect-a 和 engineer-1 各收到一条通知，engineer-1 只收到一条；合并段之后因超时作废，两个会话再各收到一条。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-015

接收者自己直接做的事，系统不得通知它。

- **验收**：architect-a 登记待定事项的结果，engineer-1 收到通知，architect-a 没有收到。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-016

依赖满足、任务的单元全部结束这类推导出来的变化，不论由谁引起，系统都必须通知接收者。

- **验收**：engineer-1 登记最后一个没有提交的单元完成，使它负责的另一个单元的依赖满足，engineer-1 收到依赖满足的通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-017

issue 被关闭或重开，系统不得作为通知发出。

- **验收**：用户关闭一个 issue，没有会话收到关闭的通知；与账对不上时由[对账](prd-reconcile.md)提出。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-018

找不到接收者的事件，系统不得通知任何会话。

- **验收**：一个条目都没有登记过的项目，目标分支的 CI 失败，没有会话收到通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-019

条目交给另一个会话之后，系统必须把之后的通知发给新的会话。

- **验收**：单元从 engineer-1 换给 engineer-2 之后落地，只有 engineer-2 收到。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-020

每条通知必须写明编号、时间、发生了什么、哪个条目、关键信息和完整的接收者名单，条目带 issue 和标题。

- **验收**：单元落地的通知里有编号、时间、单元的编号、`example/app#41` 和标题、落地的提交、接收者的会话名。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-021

通知不得写接收者下一步该做什么。

- **验收**：逐种触发通知，内容都只有事实。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-022

同一个事件的全部接收者看到的内容必须相同。

- **验收**：目标分支的 CI 失败，两个 owner 收到的编号、内容和名单一致。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-023

一件事同时引起几个事件时，系统必须为每个事件各发一条通知。

- **验收**：单元 12 落地使单元 15 的依赖满足，得到两个编号，名单各自独立。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-024

系统给通知的编号必须按通知产生的次序递增，后产生的通知编号更大。

- **验收**：先后产生的三条通知，后一条的编号大于前一条。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-025

会话查询通知时带上一个编号，系统必须返回这个编号之后发给它的全部通知。

- **验收**：会话最后收到 61 号，之后又发生 62 号和 63 号，带上 61 查询，返回这两条。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-026

会话查询通知时不带编号，系统必须返回保留期内发给它的全部通知。

- **验收**：会话收到过三条通知，不带编号查询，返回这三条。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-027

会话退出期间发给它的通知，恢复之后必须能收到。

- **验收**：engineer-1 退出期间两个单元落地，恢复之后查询通知，收到两条。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-028

服务停止和重启不得丢失通知。

- **验收**：单元落地之后立即杀掉服务，重新启动之后，接收者收到这条通知。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-030

通知送到之后，系统不得重复提醒。

- **验收**：会话收到一条通知，不处理，之后带上它的编号查询，不再收到同一条。
- **状态**：已实现
- **端到端测试**：未实现

### REQ-notice-031

合并段检查失败或作废而找不到上车登记了它的单元时，系统必须只通知提交这个合并段的会话；也没有提交它的会话时，不得通知任何会话。

- **验收**：engineer-1 提交合并段之后还没有登记上车，合并段检查失败，只有 engineer-1 收到通知；用 HTTP 直接提交、没有会话的合并段检查失败，没有会话收到通知。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-032

目标分支出现或消除断枝、暂停或恢复、在合并列车之外被改动或者消失时，系统必须通知本项目所有条目的 owner 和本项目未结束单元的 assignee，每个会话只收到一次。

- **验收**：项目的条目分属 architect-a 和 architect-b，engineer-1 负责一个未结束的单元，engineer-2 负责的单元都已结束；用户经 HTTP 暂停目标分支，architect-a、architect-b 和 engineer-1 各收到一条，engineer-2 没有收到；architect-b 恢复目标分支，architect-a 和 engineer-1 各收到一条，architect-b 自己没有收到。目标分支出现断枝、断枝消除和目标分支消失时，architect-a、architect-b 和 engineer-1 各收到一条，engineer-2 没有收到。目标分支被外部改动、使两个合并段作废时，这几个会话收到目标分支被改动的通知，两个合并段的接收者另外各收到作废的通知。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-033

合并列车接收合并段、请求重试、开始和结束一次检查、合并段检查通过以及合并段落地，系统都不得作为合并列车的通知发出；单元的落地按 REQ-notice-003 通知。

- **验收**：一个合并段被接收、检查一次失败、重试之后通过并落地，接收者只收到一条检查失败的通知和一条单元落地的通知。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-034

合并列车的通知必须写明目标分支、合并列车的事件编号，针对合并段的还要写明合并段编号；通知里不得带失败证据。

- **验收**：合并段 31 检查失败，通知写明目标分支 `main`、事件编号和合并段 31，不含失败的日志和测试；会话用合并段编号查询，读到失败证据。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-039

每次查询通知的结果都必须表明这个会话现在有没有一条生效的[唤醒通道](../../glossary.md)，没有通知时也一样。

- **验收**：服务启用 peers、已经登记到 Broker，上报了有效 peers 地址的会话查询，结果表明唤醒通道生效；没有 peers 地址的会话查询，结果表明没有生效的唤醒通道，两种结果都在没有新通知时给出。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-041

服务启用了 peers 并且已经登记到本机的 Broker 时，上报过 peers 地址而且地址没有失效的会话，有新的通知发给它，系统必须经 peers 给它发一条唤醒消息；消息只写它最大的通知编号，请它带上这个编号查询通知，不得带通知的内容。

- **验收**：服务启用 peers、已经登记到 Broker，engineer-1 装了 peers、上报了地址，单元 12 落地之后它收到一条写明编号的唤醒消息，消息里没有单元和提交；没有上报地址的 architect-a 不收到 peers 消息；服务关闭 peers，或者与 Broker 断开期间，engineer-1 不收到 peers 消息。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-043

系统给同一个会话发 peers 唤醒消息必须限频；限频期间产生的通知必须合并进下一条消息，消息写明其中最大的编号。系统每次发唤醒消息之前都必须再判断一次：发给这个会话的通知里没有编号大于服务这次运行里上一条成功发给它的唤醒消息所写编号的，或者这样的通知保存之后会话已经查询过的，不得发送。

- **验收**：几秒之内有 5 条通知接连发给 engineer-1，它收到的唤醒消息少于 5 条，最后一条写明最后一条通知的编号。第一条唤醒发出之后又有两条通知发给 engineer-1，在下一条唤醒发出之前它已经查询过一次，它不再收到唤醒消息。服务给 engineer-2 发出写明 8 号的唤醒消息之后，engineer-2 没有查询，也没有新的通知发给它；过了半分钟，服务与 Broker 断开又重新登记，服务没有再给 engineer-2 发唤醒消息。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-044

系统发现一个会话上报的 peers 地址已经失效时，不得再把 peers 算作它生效的唤醒通道；服务登记在 Broker 上期间，必须在这个会话的查询结果里要求它重新上报地址，服务没有登记到 Broker 时不得这样要求。地址判为失效之后会话来查询时，会话保存的地址已经换成另一个的，失效不再成立，这次的查询结果不得要求重新上报。地址没有换而服务登记在 Broker 上的，系统必须重新核对一次，这个地址在服务的专用话题里的，失效不再成立，这次的查询结果不得要求重新上报。重新核对专用话题有最小间隔，间隔之内已经核对过的，这次查询不再核对，失效不变。

- **验收**：engineer-1 在 Claude Code 界面里改了名字，[唯一地址](../../glossary.md)随之改变，而它没有向服务上报新地址；服务向旧地址发送唤醒失败之后，engineer-1 的下一次查询结果要求重新上报，表明没有生效的唤醒通道；它重新上报之后，结果不再这样要求。engineer-2 上报了地址、还没有加入服务的[专用话题](../../glossary.md)，服务给它发唤醒时因为它不在话题里而失败，它的下一次查询结果要求重新上报；它重新上报并加入话题之后，最迟在系统下一次重新核对专用话题时，结果不再这样要求，下一条唤醒照常送到。engineer-6 同样因为还没有加入话题而唤醒失败，之后它加入了话题而没有重新上报；服务登记在 Broker 上，距上一次核对专用话题已经超过最小间隔，系统在它下一次查询时重新核对专用话题，看到它的地址，这次的查询结果不要求重新上报，下一条唤醒照常送到。engineer-3 加入话题之后又退出，服务再次列出话题时看不到它，它的下一次查询结果要求重新上报。服务的话题文件丢失、重新生成了话题，服务重启之后登记到 Broker，还在旧话题里的 engineer-4 的下一次查询结果要求重新上报；它重新上报、从结果得到新话题并加入之后，最迟在系统下一次重新核对专用话题时，结果不再这样要求。engineer-5 的地址判为失效之后服务与 Broker 断开，断开期间它的查询结果不要求重新上报，也表明没有生效的唤醒通道；服务重新登记成功之后列出话题，它的地址不在里面，它的下一次查询结果要求重新上报。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-045

服务的专用话题里出现没有对应任何会话的地址时，系统必须向这个地址发一条请它重新上报地址的消息，同一个地址在服务的一次运行里只发一次。

- **验收**：一个会话加入了话题，登记时却没有上报地址，它的地址收到一条请重新上报的消息；之后服务再次列出话题，没有再发。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-046

系统必须凭会话查询时带回的唤醒编号确认 peers 唤醒送到了：最近一次发出唤醒之后在规定的时限内没有收到带回一个时限之内发给它的唤醒编号的查询，必须把这个会话的 peers 唤醒算作失效，之后照常发唤醒；收到带回一个时限之内发给它的唤醒编号的查询，必须恢复为生效；没有带回编号的查询和带回的编号已经超过时限的查询，都不得使它恢复。

- **验收**：engineer-1 的 Claude Code 卡住，收到唤醒之后一直没有查询，超过时限之后它的查询结果表明没有生效的唤醒通道；它之后不带唤醒编号的定时查询，结果仍是这样；它带回那条已经超过时限的唤醒的编号查询，结果仍是这样；下一次唤醒之后它带回唤醒里的编号查询，结果表明唤醒通道生效。服务先后给 engineer-2 发出两条唤醒，engineer-2 只带回后一条的编号查询，过了第一条的时限之后，它的查询结果仍表明唤醒通道生效。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-047

本机没有 peers、Broker 连不上或者版本不配套时，服务必须照常启动，通知必须照常产生和查询。

- **验收**：停掉 Broker 启动服务，服务正常启动，会话照常查询到通知，查询结果表明没有生效的唤醒通道；Broker 恢复之后，经 peers 的唤醒自动恢复。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-048

会话读取异常的通知时，系统必须标出其中此刻已经不再开着的异常，包括已经消失的和已经说明原因的，通知原有的内容不得改变。

- **验收**：一条通知包含异常 31 和 32，31 已经消失、32 仍开着，读取结果标出 31，内容和名单与产生时相同；32 说明了原因之后再读，两条都标出。
- **状态**：已实现
- **端到端测试**：`internal/testkit/l2/notices/notices_test.go` `TestNoticeDeliveryFields`、`internal/notify/anomaly_test.go` `TestClosedAnomaliesChangesBetweenReads`、`TestClosedAnomaliesMappingAndDedupe`、`internal/reconcile/closed_test.go` `TestClosedReturnsClosedIDs`、`TestClosedSeesLaterClosure`、`internal/host/latebind_test.go` `TestHostAnomalyStatesBinding`

### REQ-notice-049

一件事处理成通知反复失败时，系统必须继续为之后发生的事产生通知，不得被它挡住。

- **验收**：注入一个故障，使单元 12 落地这件事每次处理都失败；之后单元 13 落地，它的 assignee 照常收到通知。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/shelving_test.go` `TestNotifyShelvingDelayedAndAnomaly`、`internal/testkit/scenarios/notices/comments_history_test.go` `TestNotifyIssueCommentsBeforeShelving`

### REQ-notice-050

因反复失败而被[搁置](../../glossary.md)的事，系统必须定期并在每次服务启动时再处理一次，处理成功之后照常通知它的接收者。合并列车关闭期间，系统不得再处理来自合并列车的搁置的事，合并列车重新启用之后必须照常再处理。

- **验收**：单元 12 落地这件事持续处理失败、搁置之后，去掉故障并重启服务，engineer-1 收到单元 12 落地的通知。合并段 31 检查失败这件事被搁置之后，关闭合并列车并去掉故障、重启服务，没有会话收到这条通知，它仍是搁置的；重新启用合并列车并重启服务之后，engineer-1 收到这条通知。
- **状态**：未实现
- **端到端测试**：`internal/testkit/scenarios/notices/shelving_test.go` `TestNotifyShelvingTransitionsAndFaults`、`internal/testkit/scenarios/notices/comments_history_test.go` `TestNotifyIssueCommentsBeforeShelving`、`internal/host/l3/upgrade_external_shelving_test.go` `TestRestartNotificationShelvingProjectZeroAndTrainDisabled`、`internal/notify/processor_test.go` `TestModuleShelvingStartupHourlyIdleAndStop`；这些测试覆盖反复失败后搁置、去掉故障后定期或启动重试成功，以及用预置来源为 `train` 的项目范围搁置行验证合并列车关闭期间不重试和 7 天到期丢弃；重新启用合并列车后重试 `train` 来源的搁置行及自然 train 事件路径尚未实现，由 N3 收口

### REQ-notice-051

一件事被搁置之后重新处理成功而产生的通知，系统必须在通知里标明它是延后产生的，它说的事可能已经过时。

- **验收**：单元 12 落地这件事被搁置，去掉故障之后重新处理成功，engineer-1 收到的单元 12 落地的通知标明延后产生；单元 13 落地这件事照常处理，它的通知没有这个标明。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/shelving_test.go` `TestNotifyShelvingDelayedAndAnomaly`、`TestNotifyShelvingTransitionsAndFaults`、`internal/testkit/scenarios/notices/comments_history_test.go` `TestNotifyIssueCommentsBeforeShelving`、`internal/testkit/l2/notices/notices_test.go` `TestNoticeDeliveryFields`、`internal/notify/page_test.go` `TestDelayedFieldProjection`

### REQ-notice-052

系统处理到条目带上一个 issue 这件事时，这个 issue 上已经处理过、因为条目还没有登记而没有逐条通知的评论，必须汇总成一条通知发给条目的 owner，写明条数和最近一条的时间；之后才处理的评论必须逐条通知，不得计入汇总。每条评论必须计入汇总或者逐条通知，不得两种都没有。issue 从条目上去掉又写回来，或者换到另一个条目时，已经逐条通知或汇总过的评论不得再计入汇总，只有一种例外：一条评论的处理被搁置期间，这个 issue 上排在它之后、已经逐条通知或汇总过的评论，可以在之后的一次汇总里再计入。服务升级之前已经处理过的评论，升级之后不得计入汇总；其中处理时条目还没有带上这个 issue 的，可以两种都没有。

- **验收**：系统已经读到 issue 上的三条评论之后，architect-a 登记对应的单元，收到一条通知，写明 3 条和最近一条的时间；通知没有积压时，一条在登记之前写下、系统在登记之后才读到的评论，architect-a 收到逐条的新评论通知，汇总里没有它；之后的新评论同样逐条通知；把 issue 从单元上去掉再写回来，没有再收到这些评论的汇总。单元带着 issue 时，一条新评论的处理被搁置，期间 issue 从单元上去掉，这条评论随后重新处理成功，没有逐条通知；把 issue 再写回单元，architect-a 收到的汇总计入了这条评论。服务升级之前，issue `example/app#41` 上的两条评论在单元带着它时已经逐条通知，之后 #41 从单元上去掉；issue `example/app#42` 上有一条评论，当时没有条目带着它。升级之后把 #41 写回单元、登记一个带着 #42 的单元，architect-a 没有收到这三条评论的汇总，#41 的两条评论也没有再逐条通知；升级之后才写下的评论照常逐条通知。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/comments_history_test.go` `TestNotifyExternalCommentsHistory`、`TestNotifyIssueCommentsBeforeShelving`、`internal/testkit/l2/notices/notices_test.go` `TestNoticeDeliveryFields`、`internal/host/l3/upgrade_external_shelving_test.go` `TestUpgradeExternalHistoryOfflineMigrate`、`internal/notify/comments_test.go` `TestIssueCommentScenarioShelvedC0C1C2`、`internal/notify/migrate_test.go` `TestNotifyMigrateBackfillsIssueMarksAndKeepsExisting`、`TestNotifyMigrateSQLOnlyKeepsMarkerThenBackfills`

### REQ-notice-053

目标分支的 CI 失败之后在服务两次读取之间重跑通过，系统必须先通知失败，再通知恢复。REQ-notice-010 所说的服务读不到的几种 CI 结果除外。

- **验收**：目标分支的一次 CI 失败，在服务下一次读取 CI 之前重跑通过；服务读取之后，项目条目的 owner 先后收到失败和恢复两条通知。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/ci_history_test.go` `TestNotifyTargetCIHistoryRerun`、`TestNotifyTargetCIHistoryWriteFaultRollsBack`、`internal/testkit/scenarios/notices/outage_test.go` `TestNotifyOutageFailureAndRecoveryNoNotice`、`internal/external/ci_fold_test.go` `TestCIHistoryFoldRerunFailThenPass`

### REQ-notice-054

检查通过的合并段落地时被目标分支的保护规则拒绝，系统必须通知上车登记了这个合并段的单元的 owner 和 assignee，以及提交这个合并段的会话，写明拒绝的原因；找不到上车登记的单元时只通知提交它的会话。同一个合并段拒绝的原因不变时，系统不得重复通知，拒绝的原因指阻塞原因的取值，不含 GitHub 的消息；原因变了，必须再通知一次。

- **验收**：engineer-1 提交单元 12 的合并段并登记上车，合并段检查通过，落地时目标分支的保护规则要求的检查没有通过，architect-a 和 engineer-1 各收到一条通知，写明被保护规则拒绝和合并段编号；之后几次落地仍因同一原因被拒绝，没有新的通知，GitHub 给出的消息与上一次不同，也没有新的通知。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-055

目标分支上未结束的合并段数从不小于合并列车的容量降到小于容量，而目标分支没有失效时，系统必须通知本项目所有条目的 owner 和本项目未结束单元的 assignee，引起这一变化的会话在其中的也要通知，每个会话只收到一次，写明未结束的合并段数和容量。

- **验收**：目标分支的容量是 4，车上有 4 个未结束的合并段，engineer-1 再提交被拒绝；其中一个落地之后，architect-a 和 engineer-1 各收到一条通知，写明 3 个和容量 4；之后又有一个落地，没有新的通知。另一次，车上有 4 个未结束的合并段，engineer-1 有一个提交因为列车已满被拒绝，它取消了自己的另一个合并段，未结束的合并段降到容量以下，engineer-1 自己也收到这条通知。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-056

系统不得接收发给服务的 peers 消息，也不得按这些消息的内容做任何事。

- **验收**：向服务在 peers 上的地址发一条消息，服务不读取、不回复，账和通知都不变。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-058

一件事被搁置之后重新处理成功而产生的通知，编号必须大于在它之前已经产生的全部通知，会话带着之前收到的编号查询时不得跳过它。

- **验收**：单元 12 落地这件事被搁置，期间单元 13 落地，engineer-1 收到这条通知；之后单元 12 落地这件事重新处理成功，engineer-1 带上单元 13 落地那条通知的编号查询，收到单元 12 落地的通知，它的编号大于单元 13 落地的通知。
- **状态**：已实现
- **端到端测试**：`internal/testkit/scenarios/notices/shelving_test.go` `TestNotifyShelvingDelayedAndAnomaly`、`TestNotifyShelvingTransitionsAndFaults`、`internal/testkit/l2/notices/notices_test.go` `TestNoticeDeliveryFields`

### REQ-notice-059

服务启动时，一个会话有在它最近一次查询之后保存的通知，而这个会话符合 REQ-notice-041 经 peers 唤醒的条件，系统必须经 peers 给它发一条唤醒消息；服务在启动之后才登记到 Broker 的，必须在登记成功之后发。从没查询过通知的会话，发给它的通知都算在它最近一次查询之后。重启之前是否已经为这些通知发过唤醒，不影响这一条。

- **验收**：单元 12 落地的通知保存之后、唤醒发出之前杀掉服务，重新启动服务，Broker 在服务启动之后才接受它的登记；登记成功之后，服务给装了 peers、上报了地址的 engineer-1 发出写明这条通知编号的唤醒消息。服务给 engineer-1 发出写明 3 号的唤醒消息之后，engineer-1 还没有查询，服务重启，服务再给 engineer-1 发出一条写明 3 号的唤醒消息。engineer-3 上报了地址，从没查询过通知，发给它的 5 号已经保存，服务重启之后给它发出写明 5 号的唤醒消息。同样装了 peers、上报了地址的 engineer-2 查询取到了发给它的 4 号，之后没有新的通知发给它，服务重启，服务没有给 engineer-2 发唤醒消息。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-060

系统经 peers 给会话发唤醒消息出错，而错误不说明会话的地址已经失效时，必须立即把这个会话的 peers 唤醒算作失效，之后照常发唤醒；收到带回一个规定时限之内发给它的唤醒编号的查询之后，必须恢复为生效。

- **验收**：服务给 engineer-1 发唤醒时 Broker 返回一个与地址无关的错误，engineer-1 的下一次查询结果表明没有生效的唤醒通道，也不要求重新上报地址；服务发唤醒时恰好与 Broker 断开，或者消息这一次写不进 engineer-1，结果相同。之后服务发出的一条唤醒送到，engineer-1 带回它的编号查询，结果表明唤醒通道生效。
- **状态**：未实现
- **端到端测试**：未实现

### REQ-notice-061

服务运行期间与 Broker 断开、之后重新登记成功时，一个会话有在它最近一次查询之后保存的通知，而这个会话符合 REQ-notice-041 经 peers 唤醒的条件，系统必须经 peers 给它发一条唤醒消息，不得等到有新的通知才发；这次运行里已经给它发出过写明同一个最大编号的唤醒消息的，不再发。从没查询过通知的会话，发给它的通知都算在它最近一次查询之后。

- **验收**：engineer-1 装了 peers、上报了地址，查询过一次通知；服务与 Broker 断开期间单元 12 落地，发给 engineer-1 的 6 号保存下来，服务没有发唤醒消息；服务重新登记到 Broker 之后，没有别的新通知，服务给 engineer-1 发出写明 6 号的唤醒消息。断开期间另一个单元落地，发给从没查询过通知的 engineer-3 的 7 号保存下来，服务重新登记之后给它发出写明 7 号的唤醒消息。engineer-2 在服务重新登记之前已经查询取到了发给它的通知，服务没有给它发唤醒消息。
- **状态**：未实现
- **端到端测试**：未实现

## 数据需求

通知在保留期内可以重新取得，过期之后删除。保留期由服务的配置给出。

## 外部接口需求

- peers：服务经本机的 Broker 给会话发唤醒消息，只有装了 peers 并上报了地址的会话收得到。

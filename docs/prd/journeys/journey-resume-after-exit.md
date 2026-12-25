# 会话退出后恢复

## 参与者

用户，恢复[会话](../../glossary.md)；engineer 会话，接着负责原来的单元。

## 前置条件

engineer-1 负责三个单元：12 已送审，13 刚通过 devflow 把合并段提交给合并列车、还没有登记上车，14 在进行中。会话这时退出。

## 步骤

1. engineer-1 退出期间，architect-a 退回单元 12，发消息没有得到回应；单元 13 的合并段还在检查。
2. 用户用启动脚本恢复 engineer-1，不再输入任何内容。
3. engineer-1 登记原来的会话名，写明接替，查询自己负责的未结束条目和异常。
4. engineer-1 看到单元 12 已退回，查询到退回的原因，按返工处理。
5. engineer-1 查询 devflow 的合并列车状态，发现单元 13 已经有合并段在检查，补登上车，不再构建。
6. engineer-1 带上最后一个已处理完的通知编号查询通知，收到退出期间的通知。
7. engineer-1 在单元 14 原来的工作分支上继续。

## 结果

三个单元都接着原来的位置推进，没有重复的合并段，没有丢失通知，登记人和负责人仍显示 engineer-1。

## 备选路径

- 恢复时换了会话名：改名时写明旧名字，一次接回原来的条目，以前的记录也显示新名字。
- 不能确定处理到哪里：查询时不带编号，重复的通知先看现状再处理。
- engineer-1 装有 peers（[REF-peers](../../references.md)）：登记会话名时带上重新读出的[唯一地址](../../glossary.md)，按应答给出的[专用话题](../../glossary.md)加入。本机的 Broker 没有运行、读不到地址的，照常登记会话名，不带地址，没有[有效的订阅](../../glossary.md)时靠定时查询得知通知；之后每一轮空闲查询之前再试一次，读到地址就以现在的名字改名一次上报它，并加入改名应答给出的话题。
- 原来的会话不再回来：服务把它标为离线并问用户，用户答复不回来、交给某个会话，听到答复的会话记下原话并移交，接收的会话核对前任留下的状态并清理。
- 用户答复会回来：会话记下原话，不移交也不注销。之后用户用启动脚本恢复原来的对话的，照主路径接着做；用原来的名字启动新会话接着负责的，名字仍在线时，新会话先问用户这是不是同一个会话重新启动，用户答是才接替。
- engineer-1 还负责另一个项目的单元：查询条目时看到那个项目，再查询一次那个项目的条目和异常。
- 名字正被另一个会话使用：恢复的 engineer-1 直接接替，另一个会话下一次调用时得知，停下并告诉用户。

## 覆盖的需求

- `REQ-session-001`
- `REQ-session-005`
- `REQ-session-009`
- `REQ-session-011`
- `REQ-session-016`
- `REQ-session-017`
- `REQ-session-006`
- `REQ-session-007`
- `REQ-session-021`
- `REQ-session-022`
- `REQ-session-026`
- `REQ-session-027`
- `REQ-workflow-040`
- `REQ-workflow-041`
- `REQ-session-012`
- `REQ-workflow-004`
- `REQ-workflow-006`
- `REQ-workflow-007`
- `REQ-workflow-008`
- `REQ-workflow-009`
- `REQ-workflow-025`
- `REQ-engineer-024`
- `REQ-engineer-039`
- `REQ-architect-044`
- `REQ-notice-027`
- `REQ-notice-025`
- `REQ-notice-026`
- `REQ-notice-030`
- `REQ-workflow-064`
- `REQ-workflow-065`
- `REQ-ledger-036`
- `REQ-ledger-035`
- `REQ-workflow-096`
- `REQ-workflow-097`
- `REQ-workflow-098`
- `REQ-workflow-099`
- `REQ-session-030`
- `REQ-session-033`
- `REQ-ledger-103`

## 端到端测试

未实现

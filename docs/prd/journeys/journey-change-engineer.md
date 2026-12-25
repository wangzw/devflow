# 中途换 engineer

## 参与者

architect [会话](../../glossary.md)，决定换人；两个 engineer 会话，一个交出，一个接手。

## 前置条件

单元 12 由 engineer-1 实施，正在进行，登记过工作分支，是 engineer-1 在这个项目里唯一没有结束的单元；engineer-2 是来接替 engineer-1 的会话，已登记会话名，还没有接手任何单元。

## 步骤

1. architect-a 收到单元 12 开工之后很久没有送审的异常，联系 engineer-1。
2. engineer-1 答复它要退出，不能接着做。architect-a 让它停下并交出单元 12。
3. engineer-1 停下实施，把提交都放到工作分支上，告诉 architect-a 做到哪里、还剩什么。
4. architect-a 再次派发单元 12，写明 engineer-2，发消息说明是接手和现在的进度。
5. engineer-2 读 issue、计划和账上的经过，在原来的工作分支上接着做，不再登记开工。
6. engineer-2 送审，之后的评审、上车和落地照常。
7. 单元 12 落地，只有 engineer-2 收到通知。

## 结果

单元 12 的当前状态没有因为换人改变，engineer-1 的提交都在落地的内容里，assignee 是 engineer-2。

## 备选路径

- engineer-1 没有回应：architect-a 重发一次消息之后不再催，不派发给 engineer-2，等服务把 engineer-1 标为离线并问用户。用户答复 engineer-1 不回来、交给 engineer-2，听到答复的会话记下原话并移交，engineer-2 从本机留下的分支和 worktree 接着做。engineer-1 恢复之后调用工具得到已被接替的错误，停下并告诉用户，不再改动合并段和工作分支。
- 单元 12 已经上车：engineer-1 不下车，交出时把合并段的分支名告诉 architect-a，engineer-2 接手之后继续等合并段的结果；engineer-1 没有回应时，由 engineer-2 查看 devflow 合并列车上的实际情况。
- 单元 12 已经上车，原来的 engineer-1 在合并段上留了机械修正：engineer-1 不下车，提交都放到工作分支上，但机械修正不放工作分支，留着最近一次上车的合并段分支，把分支名和各修正提交的标题告诉 architect-a；architect-a 派发时一并告诉 engineer-2。engineer-2 接手之后按“恢复之后的合并段”核对，继续等合并段结果，或者用同一批准重建时从那个分支取来仍需要的机械修正，旧分支等新合并段被接收之后再删。
- 单元 12 已经落地而 engineer-1 没有清理，也没有回应：architect-a 不派发给 engineer-2，等服务提问和用户答复。用户答复交给 engineer-2，移交之后由 engineer-2 查询已有的异常，清理并关闭 issue。

## 覆盖的需求

- `REQ-architect-012`
- `REQ-architect-013`
- `REQ-architect-024`
- `REQ-architect-046`
- `REQ-engineer-037`
- `REQ-engineer-038`
- `REQ-engineer-039`
- `REQ-engineer-041`
- `REQ-engineer-024`
- `REQ-ledger-005`
- `REQ-ledger-006`
- `REQ-ledger-019`
- `REQ-ledger-026`
- `REQ-notice-019`
- `REQ-reconcile-019`
- `REQ-reconcile-026`
- `REQ-workflow-033`
- `REQ-workflow-034`

## 端到端测试

未实现

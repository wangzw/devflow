# 用户重开已完成的 issue

## 参与者

用户，认为已完成的[单元](../../glossary.md)没有做好，有权重开 issue；architect 会话，负责这个单元。

## 前置条件

单元 12 已落地，它和所属任务 9 的 issue 都已关闭，两个条目都已结束。

## 步骤

1. 用户在 GitHub 上重新打开单元 12 的 issue，写评论说明哪里没有做好。
2. architect-a 收到新评论的通知，随后收到 issue 又被打开的异常。
3. architect-a 读评论，问用户要不要继续做，用户确认。
4. architect-a 先登记任务 9 重新开始并打开它的 issue，再登记单元 12 重新开始，两个 issue 都是 Pending。
5. architect-a 修改计划，重新派发单元 12，任务的 issue 改为 In progress。
6. engineer-1 开工、送审，批准之后上车并落地。
7. architect-a 再次收尾，关闭任务的 issue，登记完成，向用户报告。

## 结果

前后两次的经过都记在原来的单元 12 上，没有新的条目，异常在重新开始之后消失。

## 备选路径

- 用户不打算继续做：architect-a 说明原因，再关闭 issue，不登记重新开始。
- 用户要的是另一件事：architect-a 另开单元，原来的 issue 关闭。

## 覆盖的需求

- `REQ-reconcile-014`
- `REQ-reconcile-035`
- `REQ-reconcile-036`
- `REQ-reconcile-032`
- `REQ-architect-030`
- `REQ-architect-027`
- `REQ-architect-042`
- `REQ-architect-043`
- `REQ-notice-007`
- `REQ-notice-017`
- `REQ-ledger-039`
- `REQ-ledger-021`
- `REQ-ledger-037`
- `REQ-workflow-015`
- `REQ-workflow-016`
- `REQ-workflow-035`

## 端到端测试

未实现

# 撤回一个已批准的单元

## 参与者

用户，决定不再需要一项改动；architect [会话](../../glossary.md)，撤回单元；engineer 会话，停下并清理。

## 前置条件

任务 9 的单元 12 已批准并上车，还没有落地；单元 15 等单元 12 落地才能上车。

## 步骤

1. 用户告诉 architect-a 单元 12 不做了，代码以后可能还要用。
2. architect-a 登记计划变更，要求 engineer-1 先停下，再发消息。
3. engineer-1 让合并段下车，登记下车，答复已不在 devflow 的合并列车上。
4. architect-a 登记撤回和原因，没有结束的工作项一起撤回，再关闭 issue，告诉 engineer-1 保留没有落地的提交。
5. engineer-1 停下实施，清理 worktree 和 PR，把提交留在分支上，告诉 architect-a。之后收到单元已结束而分支还在的异常，它说明保留的原因。
6. architect-a 收到单元 15 的依赖永远不会满足的异常，去掉这条依赖，修改单元 15 的计划。
7. 单元 15 继续上车和落地，任务照常收尾，报告里写明单元 12 已撤回。

## 结果

单元 12 没有落地，提交还能找到，单元 15 没有因此停住，任务已完成。

## 备选路径

- 单元 12 已经落地：不再撤回，需要改回去的另开单元。
- 撤回整个任务：没有结束的单元和工作项一起撤回，architect-a 不会收到任务的单元全部结束的通知。
- 清理时发现分支上有没落地的提交，不知道要不要保留：engineer-1 先问 architect-a，得到答复之前分支和 worktree 都在。

## 覆盖的需求

- `REQ-architect-039`
- `REQ-architect-040`
- `REQ-architect-041`
- `REQ-architect-026`
- `REQ-architect-021`
- `REQ-architect-038`
- `REQ-engineer-018`
- `REQ-engineer-034`
- `REQ-engineer-035`
- `REQ-workflow-015`
- `REQ-ledger-011`
- `REQ-ledger-021`
- `REQ-notice-005`
- `REQ-reconcile-016`
- `REQ-reconcile-025`
- `REQ-reconcile-009`

## 端到端测试

未实现

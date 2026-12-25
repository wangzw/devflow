# 修复目标分支

## 参与者

两个 architect [会话](../../glossary.md)，各负责几个单元；一个 engineer 会话，实施修复。

## 前置条件

example/app 的条目分属 architect-a 和 architect-b，单元 12 属于 architect-b 并且刚刚落地。

## 步骤

1. 单元 12 落地之后，目标分支的 CI 失败。architect-a 和 architect-b 收到同一条通知，写明提交、所属的单元和失败的检查。
2. architect-b 看到提交属于自己的单元，开始查原因。architect-a 发消息确认它在处理。
3. 两个 architect 和负责未结束单元的 engineer 收到目标分支坏了的通知（`target-breakage-opened`）。已批准的单元由于 devflow 的合并列车不再接收普通的合并段而等待。
4. architect-b 为修复开一个新的 issue，登记单元，写计划，派发给 engineer-2。
5. engineer-2 实施、送审，批准之后作为紧急的合并段通过 devflow 提交给合并列车。
6. 修复落地，目标分支的 CI 通过。两个 architect 都收到恢复的通知。
7. 两个 architect 和 engineer-2 收到目标分支坏了的记录关闭的通知（`target-breakage-closed`）。两个 architect 确认 devflow 的合并列车已恢复接收，各自继续停下的工作；engineer-2 从最新的基点重新构建等待的单元并提交，没有在等待期间反复读合并列车的状态。

## 结果

目标分支的 CI 通过，修复有自己的 issue 和单元，只有一个会话处理了这次故障。

## 备选路径

- architect-b 已退出，没有回应：architect-a 接手修复。
- 出问题的提交不属于任何单元：收到通知的 architect 商量由谁处理。
- 重跑之后 CI 通过，devflow 的合并列车仍不接收：仍然派发修复的单元。
- 失败之后很久没有恢复：两个 architect 都收到异常。
- 修复的合并段还在车上，目标分支又有一处失败：architect 把这次的修复并进正在进行的修复单元，或者另建一个修复单元并登记它上车等前一个修复落地；engineer 紧急提交之前看到车上有别的单元的紧急合并段的，先问 architect，不替换它。

## 覆盖的需求

- `REQ-architect-032`
- `REQ-architect-033`
- `REQ-architect-034`
- `REQ-architect-035`
- `REQ-architect-021`
- `REQ-notice-010`
- `REQ-notice-022`
- `REQ-notice-020`
- `REQ-notice-032`
- `REQ-engineer-052`
- `REQ-engineer-057`
- `REQ-engineer-059`
- `REQ-ledger-031`
- `REQ-reconcile-019`
- `REQ-reconcile-015`
- `REQ-workflow-033`
- `REQ-workflow-039`
- `REQ-engineer-019`

## 端到端测试

未实现

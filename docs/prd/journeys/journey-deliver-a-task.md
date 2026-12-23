# 交付一个多单元任务

## 参与者

用户，提出工作并确认完成标准。architect 和 engineer [会话](../../glossary.md)代表用户拆解、实施和落地。

## 前置条件

项目已登记，architect-a、engineer-1 和 engineer-2 已登记会话名，现在空闲，devflow 服务已启用合并列车并能接收合并段。

## 步骤

1. 用户向 architect-a 提出工作，定下目标、范围和完成标准。
2. architect-a 开一个任务的 issue 和三个单元的子 issue，登记四个条目和单元之间的依赖。
3. architect-a 写好第一个单元的计划就派发给 engineer-1，接着写下一个，派发给 engineer-2。
4. 两个 engineer 各自核对计划、开工，同时实施几个工作项，把 issue 改为 In progress。
5. engineer-1 完成全部工作项，运行检查，登记送审，改 issue，发消息给 architect-a。
6. architect-a 评审送审的提交，批准。
7. engineer-1 马上构建合并段，通过 devflow 的合并列车提交上车，等待期间做下一个单元。
8. 合并段落地，engineer-1 收到通知，清理并关闭单元的 issue。
9. 其余单元同样落地。任务还有未结束单元时，Now 视图的 Tasks 面板常驻，任务行摘要显示 `Unit status: ...` 状态明细和进度条旁与 `aria-label` 一致的可见文字明细，展开任务行可看到全部单元；architect-a 收到任务的单元全部结束的通知。
10. architect-a 确认各单元已清理，对照完成标准验收，关闭任务的 issue，登记完成。
11. architect-a 向用户报告结果。Dashboard 的 Work 视图 Board 的“Done, last 7 days”列默认展开，与其余列一样先显示 8 张卡片，用户看到任务和三个单元的卡片，任务进度条旁有可见的文字明细，页面自动刷新时保持已打开的单元行和卡片、焦点和滚动位置。

## 结果

三个单元的改动都在目标分支上，四个 issue 都已关闭，没有留下分支、worktree 和 PR，也没有异常。

## 备选路径

- 收尾验收发现一条完成标准没有达到：architect-a 把任务 9 的 issue 改回 In progress，新增一个单元，它结束之后再次收尾。

## 覆盖的需求

- `REQ-architect-001`
- `REQ-architect-003`
- `REQ-architect-005`
- `REQ-architect-006`
- `REQ-architect-008`
- `REQ-architect-009`
- `REQ-architect-016`
- `REQ-architect-036`
- `REQ-architect-037`
- `REQ-architect-038`
- `REQ-engineer-003`
- `REQ-engineer-005`
- `REQ-engineer-006`
- `REQ-engineer-007`
- `REQ-engineer-008`
- `REQ-engineer-009`
- `REQ-engineer-010`
- `REQ-engineer-011`
- `REQ-engineer-012`
- `REQ-engineer-013`
- `REQ-engineer-019`
- `REQ-engineer-025`
- `REQ-engineer-026`
- `REQ-workflow-001`
- `REQ-workflow-010`
- `REQ-workflow-011`
- `REQ-workflow-012`
- `REQ-workflow-013`
- `REQ-workflow-015`
- `REQ-workflow-016`
- `REQ-workflow-020`
- `REQ-workflow-042`
- `REQ-ledger-001`
- `REQ-ledger-003`
- `REQ-ledger-004`
- `REQ-ledger-005`
- `REQ-ledger-008`
- `REQ-ledger-010`
- `REQ-ledger-012`
- `REQ-ledger-018`
- `REQ-ledger-022`
- `REQ-ledger-030`
- `REQ-ledger-033`
- `REQ-ledger-035`
- `REQ-notice-001`
- `REQ-notice-003`
- `REQ-notice-004`
- `REQ-notice-013`
- `REQ-reconcile-003`
- `REQ-dashboard-008`
- `REQ-dashboard-010`
- `REQ-dashboard-014`
- `REQ-dashboard-043`
- `REQ-dashboard-044`
- `REQ-dashboard-046`
- `REQ-dashboard-024`
- `REQ-dashboard-047`
- `REQ-dashboard-057`
- `REQ-dashboard-060`
- `REQ-operations-005`

## 端到端测试

未实现

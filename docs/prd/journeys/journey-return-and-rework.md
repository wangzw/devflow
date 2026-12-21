# 退回之后返工

## 参与者

architect [会话](../../glossary.md)，对验收作结论；engineer 会话，修改并重新送审。

## 前置条件

单元 12 由 engineer-1 完成并已送审提交 C2，issue 是 Needs acceptance。

## 步骤

1. architect-a 评审 C2，发现缺少超时的测试和一处命名问题。
2. architect-a 登记退回 C2 和原因，把 issue 改回 In progress，发消息逐条列出问题。
3. 用户在 Dashboard 的 Units 看板上看到 In progress 列默认展开，排在列内最前的单元 12 的卡片摘要显示“Returned”、停在这个状态的时间和平时用时。
4. engineer-1 登记开工，In progress 列仍默认展开，单元 12 的卡片摘要随即显示“In progress”。
5. engineer-1 修好两个问题，重新送审 C3，逐条写明怎样处理的。
6. architect-a 再次评审，批准 C3。
7. engineer-1 上车，C3 的内容落地。

## 结果

落地的内容就是批准的 C3 的内容。账上依次有送审 C2、退回 C2、开工、送审 C3 和批准 C3，统计信息里有两次开工到送审的用时和一次退回。

## 备选路径

- 只有小问题：architect-a 照样退回并写明都是小问题，再次送审时只评审改动的部分。
- engineer-1 在等结论时自己发现问题：先登记开工，改完重新送审，不在送审之后直接改动工作分支。
- 批准之后 architect-a 才发现问题：先登记计划变更要求停下，engineer-1 确认单元不在合并列车上，再登记退回。单元已经落地的，另开单元修复。

## 覆盖的需求

- `REQ-architect-016`
- `REQ-architect-017`
- `REQ-architect-018`
- `REQ-architect-020`
- `REQ-architect-021`
- `REQ-engineer-017`
- `REQ-engineer-016`
- `REQ-engineer-018`
- `REQ-engineer-012`
- `REQ-workflow-015`
- `REQ-workflow-010`
- `REQ-ledger-020`
- `REQ-ledger-018`
- `REQ-ledger-030`
- `REQ-reconcile-010`
- `REQ-reconcile-029`
- `REQ-dashboard-004`
- `REQ-dashboard-013`
- `REQ-dashboard-040`
- `REQ-dashboard-043`

## 端到端测试

未实现

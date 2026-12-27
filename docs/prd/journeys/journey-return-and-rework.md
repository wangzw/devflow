# 退回之后返工

## 参与者

architect [会话](../../glossary.md)，对验收作结论；engineer 会话，修改并重新送审。

## 前置条件

单元 12 由 engineer-1 完成并已送审提交 C2，issue 是 Needs acceptance。

## 步骤

1. architect-a 评审 C2，发现缺少超时的测试和一处命名问题。
2. architect-a 登记退回 C2 和原因，把 issue 改回 In progress，发消息逐条列出问题。
3. 用户在 Now 视图顶部的状态横幅看到关注项 `1 unit returned`，流转条的 `In progress` 格按非零项写着退回和超长单元的数量；在 Work 视图 Board 中五列全部展开，排在 In progress 列内最前的单元 12 的卡片摘要显示“Returned”、停在这个状态的时间和平时用时，警示样式和状态文字对比度清晰，单元行视觉高度 38px，点击整行或行首箭头展开；停在这个状态达到平时用时 5 倍时，卡片摘要和 Now 的 Tasks 展开单元行显示“Unusually long (5× usual)”。
4. engineer-1 登记开工，In progress 列仍展开，Dashboard 随即只更新变化的单元卡片并显示“In progress”，已打开的单元行和卡片明细、焦点和滚动位置保持不变，停在这个状态达到平时用时 5 倍时的超长用时提示随之消失。
5. engineer-1 修好两个问题，重新送审 C3，逐条写明怎样处理的。
6. architect-a 再次评审，批准 C3。
7. engineer-1 基于最新 `next_base` 构建合并段，做完基础检查后上车，C3 的改动落地；上车不重新送审，也不运行测试。

## 结果

落地的内容包含批准的 C3 的内容；如果上车时目标分支前进或为解决机械性冲突改了合并段，解决结果和理由写在 `boarded` 的 `note` 里，不产生新的送审或批准。账上依次有送审 C2、退回 C2、开工、送审 C3 和批准 C3。Dashboard 的 Stats 视图在最近 30 个本机日历日的窗口里显示：`Cycle time` 每个完整转移一行，`Unit (In progress → Submitted)` 的中位数是两次开工到送审之和、次数为 2，点开该行显示按日折线图和数据表，`Unit (Submitted → Returned)` 的次数为 1；六个关键数字中的 `Returns` 卡片和 `Flow and quality` 的退回按日柱图显示 1 次退回；每张图下面有默认收起的 `Data table`。

## 备选路径

- 只有小问题：architect-a 不退回，登记批准 C2，在批准消息里把小问题逐条列为可选建议，写明做不做由 engineer-1 决定；没有 `returned` 事件，没有第二次评审，engineer-1 按批准直接上车。
- engineer-1 在等结论时自己发现问题：先登记开工，改完重新送审，不在送审之后直接改动工作分支。
- 批准之后 architect-a 才发现问题：先登记计划变更要求停下，engineer-1 确认单元不在 devflow 的合并列车上，再登记退回。单元已经落地的，另开单元修复。
- 批准后上车遇到机械性冲突：在合并段上解决并写明理由，不按返工处理，不重新送审；需要改变已批准行为或范围的实质冲突停止上车，先问 architect-a，必要时按返工重新送审。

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
- `REQ-dashboard-041`
- `REQ-dashboard-044`
- `REQ-dashboard-046`
- `REQ-dashboard-047`
- `REQ-dashboard-024`
- `REQ-dashboard-025`
- `REQ-dashboard-057`
- `REQ-dashboard-060`

## 端到端测试

未实现

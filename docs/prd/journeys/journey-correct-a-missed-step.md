# 纠正漏掉的步骤

## 参与者

architect 和 engineer [会话](../../glossary.md)，各自纠正自己漏掉的事；用户，自己开了一个 issue。

## 前置条件

architect-a 开了 issue #51 忘记登记，用户自己开了 #52；engineer-1 没有登记开工就送审了单元 12；单元 11 已落地，engineer-1 忘记关闭它的 issue。

## 步骤

1. 宽限时间过后，architect-a 收到一条通知，列出 #51 和 #52 没有登记。
2. architect-a 把 #51 登记为单元，这条异常自动消失。
3. architect-a 问用户 #52 要不要做，用户说暂时不做，architect-a 说明原因。
4. architect-a 和 engineer-1 都收到单元 12 次序不对的异常。engineer-1 补登开工，写明在送审之前，单元 12 仍是“Submitted”，异常消失。
5. engineer-1 收到单元 11 的 issue 一直没有关的异常，关闭 issue，异常消失。
6. 用户在 Now 视图的状态横幅看到没有关注项（`Nothing needs you`），没有 `Active anomalies` 或 `Decisions changed` 总览项；在 Audit 视图的 Agent anomalies 面板看到说明，当前异常为空时写 `No active anomalies.`，Convergence 的 7 天窗口显示 `Raised`、`Cleared`、`Dismissed`、`Recurring` 和按种类表，`Top dismiss reasons` 列出说明原因；在 Decisions 的 `Dismissals` 筛选或异常说明批次里看到 #52 的说明原因，它不混在主决策列表里。自动刷新时展开的分组、批次和行保持展开，焦点和滚动位置不变，键盘焦点和状态文字清晰可辨；Now 的 Latest 用上次离开页面的本地时间标记更新的条目。

## 结果

账与 GitHub 一致，以后各次核对都不再提出这几条；用户以后关闭又重开 #52 时，会重新提出。

## 备选路径

- 登记错了：architect-a 把单元 13 误登记为批准，engineer-1 负责的单元 14 正等它批准。architect-a 删除这件批准，单元 13 回到“Submitted”，engineer-1 收到依赖不再满足的通知。查询单元 13 时，仍能看到这次误登记和删除的原因。

## 覆盖的需求

- `REQ-reconcile-005`
- `REQ-reconcile-007`
- `REQ-reconcile-027`
- `REQ-reconcile-031`
- `REQ-reconcile-033`
- `REQ-reconcile-032`
- `REQ-reconcile-035`
- `REQ-reconcile-036`
- `REQ-reconcile-004`
- `REQ-reconcile-034`
- `REQ-reconcile-001`
- `REQ-architect-028`
- `REQ-workflow-024`
- `REQ-workflow-025`
- `REQ-ledger-016`
- `REQ-ledger-017`
- `REQ-ledger-040`
- `REQ-ledger-014`
- `REQ-ledger-044`
- `REQ-ledger-045`
- `REQ-notice-011`
- `REQ-dashboard-012`
- `REQ-dashboard-015`
- `REQ-dashboard-040`
- `REQ-dashboard-042`
- `REQ-dashboard-044`
- `REQ-dashboard-046`
- `REQ-dashboard-047`
- `REQ-dashboard-057`

## 端到端测试

未实现

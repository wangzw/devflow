# 等用户决定

## 参与者

用户，作决定。architect [会话](../../glossary.md)提出待定事项，engineer 会话继续不受影响的工作。

## 前置条件

单元 19 已派发给 engineer-1，计划里没有写明要不要部署到测试环境。

## 步骤

1. engineer-1 遇到这个问题，先问 architect-a，同时继续做不受影响的工作项。
2. architect-a 定不了，登记待定事项，写明背景、选项和建议，告诉 engineer-1 这一部分先停下。
3. 用户打开 Dashboard，默认显示 Now 视图：状态横幅显示关注项 `1 decision needs you`，有未解决待定事项时浏览器标签标题带条数；Needs you 面板位于 Now 顶部，最久等待的这件事全文展开（也可以键盘操作），看到这件事的问题、建议、单元 19 在等和已经等了多久。Work 视图 Board 的 Queued 列展开单元 19 的卡片或行可以看到完整说明和挡住它的待定事项；Audit 视图的 Decisions 可按 `All`、`User`、`Agent`、`Dismissals` 筛选并展开决策批次和明细。页头有 Now、Work、Audit、Stats 四个视图标签和第五个 Replay 标签，自动刷新时保持已展开的面板、行和卡片、焦点和滚动位置；离开页面期间数据有变化时，Now 的 Latest 用上次离开页面的本地时间标记更新的条目，不显示手动已查看按钮。
4. 用户在 engineer-1 的会话里答复“部署”。
5. engineer-1 登记结果，继续原来停下的部分。这件事从 Needs you 里消失，状态横幅的关注项和浏览器标签标题条数随之减少。
6. architect-a 收到待定事项有了结果的通知，查看结果；计划受影响的，修改计划。
7. 单元 19 继续送审和完成。

## 结果

用户的答复和时间记在待定事项里，等待期间没有因为停住而提出的异常，其他单元没有停下。

## 备选路径

- 没等用户答复，问题已经解决：提出待定事项的会话登记已解决。
- architect-a 自己能定：登记决策，写明理由和怎样撤销，用户之后在 Audit 视图的 Decisions 面板里看到；用户决策置顶，可用 `User` 筛选只看用户决策。

## 覆盖的需求

- `REQ-engineer-001`
- `REQ-engineer-002`
- `REQ-architect-015`
- `REQ-architect-014`
- `REQ-architect-010`
- `REQ-architect-045`
- `REQ-workflow-027`
- `REQ-workflow-028`
- `REQ-workflow-029`
- `REQ-workflow-030`
- `REQ-workflow-019`
- `REQ-workflow-023`
- `REQ-ledger-028`
- `REQ-ledger-029`
- `REQ-ledger-027`
- `REQ-notice-009`
- `REQ-notice-015`
- `REQ-reconcile-022`
- `REQ-dashboard-005`
- `REQ-dashboard-006`
- `REQ-dashboard-011`
- `REQ-dashboard-015`
- `REQ-dashboard-001`
- `REQ-dashboard-040`
- `REQ-dashboard-043`
- `REQ-dashboard-042`
- `REQ-dashboard-044`
- `REQ-dashboard-045`
- `REQ-dashboard-046`
- `REQ-dashboard-047`
- `REQ-dashboard-056`
- `REQ-dashboard-057`

## 端到端测试

未实现

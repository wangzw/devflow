# 在未落地的单元上叠加单元

## 参与者

architect [会话](../../glossary.md)，决定单元之间的依赖；engineer 会话，实施两个单元。

## 前置条件

单元 12 已派发给 engineer-1，正在进行；单元 15 要用到单元 12 的代码，又不想等它落地才开工。

## 步骤

1. architect-a 登记单元 15 和两条依赖：开工等单元 12 批准，上车等单元 12 落地，各写明理由。
2. architect-a 写好单元 15 的计划，派发给 engineer-1。
3. engineer-1 查到开工的依赖没有满足，继续做单元 12。等待期间没有催促单元 15 开工的异常。
4. 单元 12 批准，engineer-1 收到依赖满足的通知，从单元 12 的分支切出单元 15 的工作分支，开工。
5. 单元 15 送审并批准，这时单元 12 还没有落地。engineer-1 不上车，Dashboard 的 Top blockers 汇总了挡住单元 15 的单元 12 的 issue 和它挡住的单元数；Ready to land 列默认收起，展开该列后单元 15 的卡片摘要显示 `1 blocked`，展开卡片看到它在等单元 12 落地，并链接到单元 12 的 issue。页面自动刷新时已展开的卡片保持展开，焦点、滚动位置和键盘操作保持正常，状态和链接文字清晰可辨。
6. 单元 12 落地，engineer-1 收到两条通知：单元 12 落地，单元 15 的依赖满足。
7. engineer-1 构建只含单元 15 自己提交的合并段，上车并落地。

## 结果

两个单元先后落地，目标分支上没有重复的提交，也没有单元 12 返工之前的旧提交。

## 备选路径

- 单元 12 批准之后又被退回：engineer-1 收到依赖不再满足的通知，停下单元 15 受影响的部分；单元 12 再次批准之后，先换到它的新提交上再继续。
- 单元 12 撤回：architect-a 在下一次核对之后收到依赖永远不会满足的异常，去掉或改掉依赖，并修改单元 15 的计划。

## 覆盖的需求

- `REQ-architect-004`
- `REQ-architect-026`
- `REQ-architect-023`
- `REQ-engineer-004`
- `REQ-engineer-021`
- `REQ-engineer-032`
- `REQ-engineer-033`
- `REQ-engineer-005`
- `REQ-ledger-023`
- `REQ-ledger-024`
- `REQ-ledger-025`
- `REQ-ledger-007`
- `REQ-notice-002`
- `REQ-notice-023`
- `REQ-notice-016`
- `REQ-reconcile-023`
- `REQ-reconcile-016`
- `REQ-reconcile-030`
- `REQ-dashboard-011`
- `REQ-dashboard-040`
- `REQ-dashboard-043`
- `REQ-dashboard-044`
- `REQ-dashboard-046`

## 端到端测试

未实现

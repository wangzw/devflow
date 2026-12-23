# 在未落地的单元上叠加单元

## 参与者

architect [会话](../../glossary.md)，决定单元之间的依赖；engineer 会话，实施两个单元。

## 前置条件

单元 12 已派发给 engineer-1，正在进行；单元 15 要用到单元 12 的代码，又不想等它落地才开工。

## 步骤

1. architect-a 登记单元 15 和两条依赖：开工等单元 12 批准，上车等单元 12 落地，各写明理由。
2. architect-a 写好单元 15 的计划，派发给 engineer-1。
3. engineer-1 查到开工的依赖没有满足，继续做单元 12。等待期间没有催促单元 15 开工的异常；Dashboard 的 Now 状态横幅不把被依赖挡住的单元列为关注项，流转条的 `Queued` 计数包含单元 15，Work 视图 Board 的 Queued 列和 Plan 布局按依赖步数把单元 15 排在依赖单元之后。
4. 单元 12 批准，engineer-1 收到依赖满足的通知，从单元 12 的分支切出单元 15 的工作分支，开工。
5. 单元 15 送审并批准，这时单元 12 还没有落地。engineer-1 不上车，Dashboard 的 Now 状态横幅仍不把被依赖挡住的单元列为关注项；Work 视图 Board 的五列全部展开，Ready to land 列里单元 15 的卡片摘要显示 `1 blocked` 和依赖 chips，点击整行或行首箭头展开卡片看到它在等单元 12 落地，并链接到单元 12 的 issue，Plan 也按依赖步数把单元 15 排在依赖单元 12 之后；被 blocked 的单元不显示“Unusually long (5× usual)”提示。页面自动刷新时已展开的卡片和行保持展开，焦点、滚动位置和键盘操作保持正常，状态和链接文字清晰可辨。
6. 单元 12 落地，engineer-1 收到两条通知：单元 12 落地，单元 15 的依赖满足。
7. engineer-1 基于最新 `next_base` 在临时分支或临时 worktree 上构建只含单元 15 自己提交的合并段；机械性冲突在合并段上用推理解决，并在登记 `boarded` 的 `note` 写明冲突和解决理由。engineer-1 使用单元 15 已有的批准直接上车并落地，不重新送审，也不因变基重新运行本地测试。

## 结果

两个单元先后落地，目标分支上没有重复的提交，也没有单元 12 返工之前的旧提交；合并段只包含各单元自己的提交，构建合并段时的机械性冲突解决记录在 `boarded` 的 `note` 里。

## 备选路径

- 单元 12 批准之后又被退回：engineer-1 收到依赖不再满足的通知，停下单元 15 受影响的部分；单元 12 再次批准之后，尚未送审的单元 15 先换到它的新提交上再继续；已经批准的单元 15 等依赖再次满足后，基于最新 `next_base` 重建合并段，用同一批准上车，机械性冲突在合并段上解决并写明。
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
- `REQ-dashboard-047`
- `REQ-dashboard-024`
- `REQ-dashboard-025`
- `REQ-dashboard-057`
- `REQ-dashboard-058`
- `REQ-dashboard-060`

## 端到端测试

未实现

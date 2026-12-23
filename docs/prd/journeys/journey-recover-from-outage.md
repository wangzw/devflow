# 服务中断和 GitHub 登录失效

## 参与者

用户，维护本机的服务和 GitHub 登录；[会话](../../glossary.md)，继续手上的工作。

## 前置条件

engineer-1 正在实施单元 12，单元 13 已上车；architect-a 空闲。

## 步骤

1. 用户停止服务。会话的调用立即得到连接失败的错误。
2. engineer-1 继续实施和测试单元 12，做完之后不送审，隔一段时间重试。
3. 停机期间单元 13 落地。
4. 用户启动服务。engineer-1 的重试成功，登记送审，改 issue，发消息给 architect-a，再查询通知。
5. engineer-1 收到单元 13 落地的通知，清理它。
6. 之后 GitHub 登录失效。architect-a 收到服务读不到 GitHub 的异常，登记只有用户能解决的待定事项。
7. 用户在 Now 视图的状态横幅看到待定事项、未分配异常等关注项，流转条显示各阶段计数和 `Landed today`；Needs you 面板位于 Now 顶部并全文显示待定事项；Audit 视图的 Agent anomalies 面板显示说明、按项目、种类和接收者分组、可展开的当前异常以及收敛汇总、`Top dismiss reasons`、`Rule improvement signals`，这条异常标明由会话处理，未分配时说明写明等待会话接手。Now 的 Sessions 面板列出全部会话，需要关注的会话（没有收到遥测、有等待记录或负责的单元为 Returned/Unboarded）排在前面，没有健康会话折叠，其余会话照常显示原有字段。然后重新登录 GitHub。服务停着时页面保留原内容，页头吸顶，滚动到页面下方仍能看到读取状态；可以暂停自动刷新或手动刷新，手动刷新只发 GET。
8. 异常自动消失，Audit 的 Agent anomalies 标题计数和 Convergence 收敛汇总随之变化；architect-a 登记待定事项已解决，Now 的 Needs you 面板和状态横幅关注项相应变化。恢复后页面自动更新，已展开的分组、批次、行和卡片、焦点和滚动位置保持，Now 的 Latest 用上次离开页面的本地时间标记更新的条目。

## 结果

停机期间的落地已登记，没有丢失通知；读不到 GitHub 期间没有误报，也没有把它当作没有异常；会话没有重启过。

## 备选路径

- 账的数据损坏：服务拒绝启动，写明文件的位置。用户移走它再启动，重新登记项目；会话重新登记名字，按对账列出的异常补登没有结束的单元。
- 停机期间目标分支的 CI 失败之后又重跑通过：服务恢复之后，architect-a 先收到 CI 失败的通知，再收到恢复的通知。这次停机是从不按历史读取 CI 的版本升级的：升级之后第一次启动只按当时 CI 的状态判断一次，停机期间失败又重跑通过的 CI 没有通知；升级之前已经开始、升级时还在进行的 CI，结束之后照常通知。

## 覆盖的需求

- `REQ-operations-015`
- `REQ-operations-016`
- `REQ-operations-017`
- `REQ-operations-018`
- `REQ-operations-019`
- `REQ-operations-020`
- `REQ-operations-021`
- `REQ-operations-029`
- `REQ-operations-035`
- `REQ-workflow-031`
- `REQ-workflow-032`
- `REQ-workflow-029`
- `REQ-notice-028`
- `REQ-notice-053`
- `REQ-ledger-033`
- `REQ-ledger-043`
- `REQ-reconcile-041`
- `REQ-dashboard-012`
- `REQ-dashboard-006`
- `REQ-dashboard-040`
- `REQ-dashboard-042`
- `REQ-dashboard-044`
- `REQ-dashboard-045`
- `REQ-dashboard-047`
- `REQ-dashboard-016`
- `REQ-dashboard-057`

## 端到端测试

未实现

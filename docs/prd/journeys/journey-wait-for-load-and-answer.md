# 暂不开工和等答复

## 参与者

architect-a 和 engineer-1 两个[会话](../../glossary.md)，各自登记和结束自己的等待；用户，在 Dashboard 上看谁在等什么。

## 前置条件

engineer-1 手上有两个单元正在跑端到端测试，占满了本机的核数。architect-a 写好了单元 15 的计划，单元 15 有 3 个工作项，其中第二个要用到单元 12 定下的导出格式。

## 步骤

1. architect-a 派发单元 15。engineer-1 看到本机的核数已经占满，暂不开工，登记单元 15 等本机负载，原因是两个单元的端到端测试占满了核数。
2. 用户在 Dashboard 顶部总览条看到 `Waiting` 计数，在 Units 看板里看到单元 15 的卡片摘要已派发、`1 waiting`，展开卡片后看到它正在等本机负载，以及这句原因和已经等了多久；Sessions 默认列出有等待记录的会话，健康会话收在默认收起的“Healthy sessions (N)”里，展开后仍显示原有字段。页面自动刷新时卡片保持展开，等待明细随数据更新。
3. 一个单元的测试结束，engineer-1 登记单元 15 开工，起因是那条等负载的记录。这条记录随即结束，卡片摘要不再显示等待数量，展开卡片后也不再显示这条等待。
4. 做到第二个工作项时，engineer-1 发现计划写的导出格式与单元 12 的计划不一致，发消息问 architect-a，登记这个工作项等 architect-a 答复，接着做第三个工作项。
5. architect-a 忙于别的评审，2 小时没有答复。engineer-1 和 architect-a 都收到这条等待开得太久的异常，engineer-1 重发了问题。
6. architect-a 改好计划、登记计划变更，再答复 engineer-1，并结束这条等待记录。
7. engineer-1 做完第二个工作项，送审单元 15。

## 结果

查询单元 15，能看到派发之后为什么等、等了多久本机负载，以及哪个工作项等了 architect-a 多久、由谁结束。等负载的原因只写在等待记录里，开工的起因指向它。

## 覆盖的需求

- `REQ-ledger-066`
- `REQ-ledger-069`
- `REQ-ledger-070`
- `REQ-ledger-074`
- `REQ-ledger-077`
- `REQ-ledger-079`
- `REQ-reconcile-054`
- `REQ-workflow-052`
- `REQ-workflow-053`
- `REQ-workflow-054`
- `REQ-architect-014`
- `REQ-engineer-002`
- `REQ-dashboard-020`
- `REQ-dashboard-040`
- `REQ-dashboard-044`
- `REQ-dashboard-047`

## 端到端测试

未实现

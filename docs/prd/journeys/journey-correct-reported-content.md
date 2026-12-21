# 纠正填错的内容

## 参与者

architect 和 engineer [会话](../../glossary.md)，各自更正自己填错的内容；用户，发现自己的决定记错了。

## 前置条件

architect-a 负责一个任务，单元 19 已送审，单元 20 要叠在它上面做。单元 20 的计划有 4 个工作项。

## 步骤

1. 用户告诉 architect-a 导出要支持 CSV。architect-a 登记用户的这个决定，再建立单元 20，写明缘由，起因是这个决定。
2. architect-a 派发单元 20，报计划有 4 个工作项、预计 600 行代码、12 个文件，账上只登记了 3 个工作项。
3. 宽限时间过后，architect-a 收到工作项数对不上的异常，登记漏掉的一个，异常消失。
4. engineer-1 送审单元 20，把基点写成目标分支上的提交。它收到异常，得知改动里含有单元 19 的提交，更正基点，改动规模随之重新得出，异常消失。
5. architect-a 退回单元 20，报 3 个问题。engineer-1 再次送审，报处理了 2 个。双方收到异常，engineer-1 对照消息发现漏改一个，改完重新送审，报处理了 3 个，异常消失。
6. 单元 20 批准并落地。
7. 用户在 Dashboard 顶部总览条看到 `Decisions changed`；在 Decisions 里展开区块，看到用户决策置顶并可用 User 筛选只看用户决策；展开这个决定的行只看到补充字段 Options、Reason、How to undo 和 Item，看到第 1 步的决定由 architect-a 记录，只写了 CSV，漏了“只导出当前筛选的数据”，告诉 architect-a，architect-a 更正这个决定；更正后顶部总览条的 `Decisions changed` 增加，展开区块和该行仍显示这条决策和更正时间。自动刷新时展开的区块和行、焦点和滚动位置保持，更正后的文字对比度清晰。

## 结果

查询单元 20，能看到每件事是谁在什么时候、因为什么做的，送审和落地各改了多少；更正过的内容能看到原来写的是什么。用户在 Dashboard 的 Statistics 里看到本机最近 30 个日历日的 `Reported content`：`Required`、`Missing`、`Mismatched` 和 `Corrected` 四个数值卡片，`Corrected` 显示这段时间更正过几次；这个区块没有图表、SVG 或 canvas。

## 覆盖的需求

- `REQ-ledger-047`
- `REQ-ledger-048`
- `REQ-ledger-054`
- `REQ-ledger-055`
- `REQ-ledger-060`
- `REQ-ledger-061`
- `REQ-ledger-063`
- `REQ-ledger-064`
- `REQ-ledger-065`
- `REQ-reconcile-043`
- `REQ-reconcile-044`
- `REQ-reconcile-045`
- `REQ-reconcile-046`
- `REQ-reconcile-051`
- `REQ-workflow-045`
- `REQ-workflow-046`
- `REQ-workflow-047`
- `REQ-workflow-049`
- `REQ-architect-047`
- `REQ-architect-048`
- `REQ-engineer-042`
- `REQ-engineer-043`
- `REQ-dashboard-018`
- `REQ-dashboard-019`
- `REQ-dashboard-040`
- `REQ-dashboard-041`
- `REQ-dashboard-042`
- `REQ-dashboard-044`
- `REQ-dashboard-046`
- `REQ-dashboard-047`

## 端到端测试

未实现

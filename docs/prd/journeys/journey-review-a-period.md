# 复盘一段时间的开发

## 参与者

用户，在本机运行统计命令，在 Dashboard 上看[回放](../../glossary.md)，只读。

## 前置条件

项目 example/app 在 12 月 1 日到 7 日落地了 12 个单元。engineer-1 用 Workflow 和 subagent 实施，启动和派出时都登记了 [agent 归属](../../glossary.md)。单元 15 退回了两轮，12 月 4 日 15:49 到 16:52 服务停过一次。这一周落地了两个 [Bug 修复单元](../../glossary.md)，architect-a 建立它们时登记了[引入于](../../glossary.md)，落地之后服务做了代码追溯；第二个单元的冲突，architect-a 说明过原因。

## 步骤

1. 用户运行统计命令，项目 example/app，日期 12 月 1 日到 7 日。12 个单元各占一行；单元 15 的计划有 9 个工作项，代码增删 2400 行，退回 2 轮、指出 4 个问题，token 用量是项目中位数的 3 倍。会话一行里，engineer-1 的调度开销和没有归属的 token 分别列出。
2. 用户在 Dashboard 的 Stats 视图查看本机最近 30 个日历日的统计（只有一个项目时直接显示该项目的统计，多个项目时先在项目对比表选中一行，再显示该项目的统计），展开的“How these numbers are counted”和每张图默认收起的 `Data table` 在自动刷新后保持打开，每张图有可见的日期范围；再从页头第五个 `Replay` 标签（选定 example/app 时带 `project` 参数）打开回放，回放的项目就是 example/app；在时间段工具栏的两个输入框里按本机时区填 12 月 4 日 9:00 到 18:00，从 9:00 开始播放。时间线上，单元 15 的一行送审之后等评审 3 小时；这段时间 architect-a 的会话行画成忙，同一时段单元 12 的一行是等评审；engineer-1 的会话行下方的细线标出 11:00 到 11:40 的一段等答复。
3. 播放到 15:49，服务没有运行的阴影贯穿时间线各行，各会话的行写明不知道，直到 16:52；异常的提出和消失照常出现在右侧的经过里。
4. 用户在时间线上点 engineer-1 在 14:10 的一段，右侧面板从 `Log` 切到 `Telemetry`，遥测明细先给出这一段的汇总，再列出明细，看到几次失败的 `Bash`，每次 3 分钟。
5. 用户运行缺陷来源的统计，结果立即返回。第一个 Bug 修复单元的引入于和代码追溯都指向单元 15，结论一致；第二个的引入于是单元 18，代码追溯得到单元 12，结论冲突，列出修复提交、写入的提交和行数，并写明 architect-a 说明过的原因。

## 结果

用户看到单元 15 拆得太大、等评审的时间长，知道两个缺陷各自的来源，并分清了哪一段停顿是服务停机造成的。整个过程没有改变账和 GitHub。

## 覆盖的需求

- `REQ-stats-001`
- `REQ-stats-003`
- `REQ-stats-005`
- `REQ-stats-008`
- `REQ-stats-009`
- `REQ-stats-010`
- `REQ-stats-014`
- `REQ-stats-015`
- `REQ-stats-017`
- `REQ-stats-019`
- `REQ-stats-020`
- `REQ-replay-001`
- `REQ-replay-004`
- `REQ-replay-011`
- `REQ-replay-013`
- `REQ-replay-014`
- `REQ-replay-015`
- `REQ-replay-016`
- `REQ-replay-018`
- `REQ-replay-019`
- `REQ-replay-020`
- `REQ-replay-038`
- `REQ-telemetry-022`
- `REQ-workflow-057`
- `REQ-dashboard-044`
- `REQ-dashboard-046`
- `REQ-dashboard-041`
- `REQ-dashboard-056`
- `REQ-dashboard-060`

## 端到端测试

未实现

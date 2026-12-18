# 单元的 token 按登记的 agent 归属计算

## 背景

统计要给出每个单元用了多少 token（REQ-stats-008）。遥测只认会话：Claude Code 的资源属性在进程启动时就固定了；指标不带发出请求的 agent，事件带 `agent_id`、`parent_agent_id` 和 `workflow.run_id`，但都不带单元（[REF-claude-code-monitoring](../references.md)）。一个 engineer 同时实施几个单元（REQ-engineer-005），它和它派出的 agent 的请求在时间上交错。

engineer 的主会话只做调度，具体的工作都交给它启动的 Workflow 和派出的 subagent，每个只为一个单元工作（REQ-engineer-046、REQ-engineer-047、REQ-engineer-048）。启动 Workflow 和派出 subagent 时，Claude Code 把运行编号和 agent 编号交给会话。

## 考虑过的选项

### 按时间分摊

把会话一段时间里的 token，按这段时间里它在做的单元平分，或者按各单元处在“In progress”的时长分。

**否决**：几个单元同时进行时，分出的数看起来精确，实际与哪个单元用了多少无关；拿它比较单元，会得出错误的结论。

### 会话自报

送审时会话报这一轮派出的 agent 用了多少 token。

**否决**：数由会话自己统计，可能漏报、重报，服务无从核对；会话也拿不到它派出的 agent 再派出的 agent 用了多少。

### 每个单元用单独的会话

每个单元由单独启动的 Claude Code 会话实施，遥测按会话归属就是按单元归属。

**否决**：一个 engineer 同时管几个单元、自己安排先后，是现有分工的基础，改成一个单元一个会话要重写分工。

### 登记 agent 归属，服务按编号累加

会话启动 Workflow 或派出 subagent 之后，把编号登记到它服务的条目上；服务按事件里的 `agent_id`、`parent_agent_id` 和 `workflow.run_id` 找到最近一级登记，把请求的 token 算到那个单元。

**采纳**，见决策。

## 决策

采纳登记 [agent 归属](../glossary.md)、服务按编号累加。单元的 token 只来自登记了归属的 agent 发出的请求。主会话自己的请求记作[调度开销](../glossary.md)，agent 发出而找不到登记的记作[没有归属的 token](../glossary.md)，两者都按会话列出，不分摊到单元。会话登记事件时上报的 token 数照收，统计和 Dashboard 都不用它。

## 后果

单元的 token 由服务从遥测算出，不依赖会话报的数。engineer 的主会话只做调度，分不到单元的调度开销本来就小。

**接受的代价：**

- 会话每启动一个 Workflow 或派出一个 subagent，要多登记一次。漏登记的 token 只显示为没有归属，统计不替它找单元。
- 指标不带 `agent_id`，单元的 token 只能由模型请求的事件相加，事件丢失的部分单元上也少算；回放里会话每天的 token 合计取自指标，与事件相加的结果可能对不上。
- 补登和撤销 agent 归属，只能改算原始遥测还在的请求，过了保留期的保持原来的归属。
- 依赖 Claude Code 在事件上带 agent 的编号，要求 2.1.310 或更新的版本。

## 失效条件

Claude Code 不再在事件上带 agent 和 Workflow 运行的编号；或者 engineer 的主会话改为自己做具体的工作，调度开销占到会话用量的大部分。

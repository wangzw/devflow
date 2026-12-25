# devflow 需求

本目录描述 devflow 从外部可见的行为、约束与验收标准，包括 devflow 服务，devflow-workflow 对 architect 和 engineer 会话的要求，以及 devflow-sessions 替用户创建和看护会话。

## 索引

- [概述](overview.md)：系统是什么、提供哪些能力、整体范围边界
- [术语表](../glossary.md)：全项目共用的术语与定义
- [引用](../references.md)：文档引用的公开外部来源

### 旅程

| 旅程 | 文档 |
|---|---|
| 准备一个项目 | [准备一个项目](journeys/journey-prepare-a-project.md) |
| 交付一个多单元任务 | [交付一个多单元任务](journeys/journey-deliver-a-task.md) |
| 把一个变更送上 target | [把一个变更送上 target](journeys/journey-land-a-change.md) |
| 退回之后返工 | [退回之后返工](journeys/journey-return-and-rework.md) |
| 在未落地的单元上叠加单元 | [在未落地的单元上叠加单元](journeys/journey-stacked-units.md) |
| 合并段失败之后重新上车 | [合并段失败之后重新上车](journeys/journey-segment-failure.md) |
| 中途换 engineer | [中途换 engineer](journeys/journey-change-engineer.md) |
| 等用户决定 | [等用户决定](journeys/journey-wait-for-user-decision.md) |
| 暂不开工和等答复 | [暂不开工和等答复](journeys/journey-wait-for-load-and-answer.md) |
| 修复目标分支 | [修复目标分支](journeys/journey-repair-the-target.md) |
| 用户重开已完成的 issue | [用户重开已完成的 issue](journeys/journey-reopen-a-closed-issue.md) |
| 会话退出后恢复 | [会话退出后恢复](journeys/journey-resume-after-exit.md) |
| 撤回一个已批准的单元 | [撤回一个已批准的单元](journeys/journey-withdraw-a-unit.md) |
| 纠正漏掉的步骤 | [纠正漏掉的步骤](journeys/journey-correct-a-missed-step.md) |
| 纠正填错的内容 | [纠正填错的内容](journeys/journey-correct-reported-content.md) |
| 服务中断和 GitHub 登录失效 | [服务中断和 GitHub 登录失效](journeys/journey-recover-from-outage.md) |
| 复盘一段时间的开发 | [复盘一段时间的开发](journeys/journey-review-a-period.md) |
| 替用户创建一对会话并看护 | [替用户创建一对会话并看护](journeys/journey-start-and-supervise-a-pair.md) |

### 能力

| 能力 | 文档 |
|---|---|
| 记账与查询 | [记账与查询](features/prd-ledger.md) |
| 会话的身份与名字 | [会话的身份与名字](features/prd-session.md) |
| 通知 | [通知](features/prd-notice.md) |
| 对账 | [对账](features/prd-reconcile.md) |
| Dashboard | [Dashboard](features/prd-dashboard.md) |
| 运行与恢复 | [运行与恢复](features/prd-operations.md) |
| 提交与队列 | [提交与队列](features/prd-queue.md) |
| 检查与失败动作 | [检查与失败动作](features/prd-checking.md) |
| 落地与断枝 | [落地与断枝](features/prd-landing.md) |
| target 管理 | [target 管理](features/prd-targets.md) |
| 观测与报告 | [观测与报告](features/prd-observability.md) |
| 合并列车运行与部署 | [合并列车运行与部署](features/prd-train-operations.md) |
| 遥测 | [遥测](features/prd-telemetry.md) |
| 回放 | [回放](features/prd-replay.md) |
| 统计 | [统计](features/prd-stats.md) |
| 两个角色共用的流程要求 | [两个角色共用的流程要求](features/prd-workflow.md) |
| architect | [architect](features/prd-architect.md) |
| engineer | [engineer](features/prd-engineer.md) |
| 替用户创建和看护会话 | [替用户创建和看护会话](features/prd-supervision.md) |

## 验收记录

[2026-12-20 的验收记录](../../tools/acceptance/records/2026-12-20.md) 写明验收走查的范围和结果：验证或部分观察了准备一个项目、交付一个多单元任务、在未落地的单元上叠加单元、合并段失败之后重新上车、中途换 engineer、等用户决定、用户重开已完成的 issue、会话退出后恢复和撤回一个已批准的单元；退回之后返工只观察到首次送审直接通过；整条跳过的旅程有暂不开工和等答复、修复目标分支、纠正漏掉的步骤、纠正填错的内容、服务中断和 GitHub 登录失效、复盘一段时间的开发。该记录列出未验证的检查，包括长时等待、外部故障、`/clear`、`/compact`、部分准备步骤和恢复路径，并写明覆盖映射中由验收承担的两行的检查情况、偏差与评估、剩余缺口。走查没有确认产品缺陷；由于多条旅程和检查项未覆盖，该记录不代表全部旅程和需求都已通过。

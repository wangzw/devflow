# 合并段失败之后重新上车

## 参与者

engineer [会话](../../glossary.md)，判断失败的原因并选择处理办法。

architect 会话，在合并段检查期间查看冲突解决和机械修正，答复时好时坏的测试重试之后仍然失败时怎样处理。

## 前置条件

单元 12 已批准并上车，engineer-1 在等 devflow 合并列车的结果。

## 步骤

1. engineer-1 从 devflow 合并列车得知合并段的检查失败，读取失败的测试和日志。
2. engineer-1 判断失败的原因：与单元无关的失败在 devflow 合并列车上重试，其中合并段没有碰到的时好时坏的测试按备选路径“时好时坏的测试”处理；修正前后已批准的行为和测试的预期都不变的机械问题，不论是上车时引入的还是工作分支上原有的，按备选路径“合并段因机械问题失败”处理；说明已批准行为有缺陷或需要实质修改的，以及拿不准是不是机械问题的，让合并段下车，登记下车和原因，告诉 architect-a，按下面的步骤返工。
3. 对实质问题，engineer-1 登记开工，修改，重新送审。
4. architect-a 评审，批准。
5. engineer-1 基于最新 `next_base` 重新构建合并段，再次上车。
6. 合并段落地，engineer-1 收到通知并清理。

```mermaid
flowchart TD
    fail([合并段失败]) --> cause{原因}
    cause -->|与单元无关| retry[在 devflow 合并列车上重试，时好时坏的测试先开 issue 或补到已有的 issue]
    cause -->|已批准意图内的机械问题| mech[取消失败段、下车，修正放在最上面重建，同一批准重新上车，旧分支留到新合并段被接收]
    cause -->|已批准行为有缺陷或实质问题| rework[下车、返工、重新送审]
    cause -->|只要重新构建| rebuild[基于最新 next_base 重建]
    retry -->|通过| landed([落地])
    retry -->|仍然失败| ask[交给 architect-a，按答复放行或返工]
    ask -->|放行| watch[等落地，每轮读 train.status 的 blocked_by]
    watch -->|落地| landed
    watch -->|blocked_by 是 branch_protected（严格模式）| protect[取消、下车，用同一批准重建，并告诉 architect 目标分支声明了必需检查保护]
    ask -->|与本单元有关| rework
    mech --> board[重新上车]
    protect --> board
    rework --> board
    rebuild --> board
    board --> landed
```

走哪一条取决于 engineer-1 判断的失败原因。

## 结果

单元 12 落地，账上能看出下过一次车和原因，合并列车上没有它的第二个合并段。

## 备选路径

- 与单元无关的失败：在合并列车上重试，不下车，账上没有新的事件。
- 受前面的合并段连累而作废或目标分支前进：登记下车或直接基于最新 `next_base` 重新构建，使用同一批准再次上车，不用重新送审。
- 合并段被用户取消：登记下车，先问 architect-a 原因。
- 重新构建时遇到机械性冲突：在合并段上用推理解决，并登记 `boarded` 的 `note` 写明冲突和解决理由，直接上车；冲突需要改变已批准的行为、公开接口、范围或验收标准时停止上车，先问 architect-a，必要时按返工重新送审，architect-a 只评审改动的部分。
- 合并段因机械问题失败：格式、lint、导入、编译错误或漏掉的生成文件，不论是上车时引入的还是工作分支上原有的，修正前后已批准的行为和测试的预期都不变。先 `train.cancel` 停掉失败合并段、登记 `unboarded` 并写明原因，再从批准的提交出发，以最新 `next_base` 为基点重新解决冲突，把修正作为单独的提交放在最上面，提交新合并段，以同一批准登记 `boarded`，不动工作分支，不重新送审，也不重新运行本地测试；`note` 写明修正了什么和各修正提交的标题，并发消息告诉 architect-a，不等它答复。旧合并段分支留在远端，等新合并段被接收之后再删除。失败合并段仍开着时不能直接修改它或复用同一分支，每次重新提交仍由 devflow 合并列车运行全部必需检查。之后合并段再次作废而重建时，engineer-1 从最近一次上车的合并段分支上取来修正提交，一并重放；只为适配后来离开列车的合并段而加的修正不带，在 `note` 里写明。要放宽测试阈值或改测试预期才能通过的，不算机械问题，按实质问题返工。
- 时好时坏的测试：失败的测试合并段没有碰到它和它所测的代码。已有开着的 issue 记录它的，engineer-1 在合并列车上重试，把这一轮的链接和失败输出补到那个 issue。没有 issue 记录的，engineer-1 先开 Bug issue 记录它，附上这一轮的链接和失败输出，再重试一次；重试通过，合并段落地，engineer-1 把 issue 号、失败输出和没有碰到的理由告诉 architect-a，architect-a 把它登记为单元并先于功能开发派发修复。重试之后仍然失败的，engineer-1 不取消合并段，把证据和 issue 号交给 architect-a，登记等答复的记录；architect-a 优先分析，在合并段因失败时限作废之前答复：与本单元无关的答复放行，engineer-1 用 `train.accept` 放行，`reason` 写 issue 号和结论；与本单元有关的按实质问题返工；目标分支本身坏了的按目标分支故障处理。等待的 subagent 每轮 `train.events` 返回和等候到期都读 `train.status`：`train.accept` 把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，但不改 GitHub 上的检查结果。默认没有 GitHub 必需检查时，放行之后下一次 tick 正常落地，不出现 `blocked_by=branch_protected`，不需要取消或重建。只有 GitHub 以 422 因分支保护或必需检查拒绝落地（目标分支声明并强制执行必需检查，GitHub `required_status_checks`，严格模式时即必需检查拒绝），或以带保护标记的 403 拒绝时，才不产生 `segment_landed`、失败或作废事件，`blocked_by` 为 `branch_protected` 只能从 `train.status` 看到。放行之后看到合并段仍是 `passed` 而 `blocked_by` 为 `branch_protected` 的，subagent 立即交回，engineer-1 告诉 architect-a 目标分支声明了必需检查保护（严格模式），取消它，用同一批准重建上车，新合并段重新运行检查；已经知道目标分支声明了这种保护的（事先知道 GitHub 声明了 `required_status_checks`，或者读到过 `blocked_by=branch_protected`），architect-a 改为答复再重试一次，这一次仍然失败的，engineer-1 取消合并段，用同一批准重建上车。architect-a 答复合并段其实碰到了这个测试的，engineer-1 关闭自己开的 Bug issue。
- architect-a 在检查期间查看冲突解决或机械修正：engineer-1 上车之后发来逐个文件的说明，architect-a 在合并段检查期间查看，不要求下车，也不登记新的结论，合并段照常落地。说明里的解决或修正改变了已批准的行为、接口、范围或验收标准的，architect-a 在合并段落地之前登记计划变更要求停下，engineer-1 下车，architect-a 再登记退回，按返工重新送审；合并段已经落地才看出的，architect-a 另建单元修复。

## 覆盖的需求

- `REQ-engineer-027`
- `REQ-engineer-028`
- `REQ-engineer-029`
- `REQ-engineer-030`
- `REQ-engineer-031`
- `REQ-engineer-022`
- `REQ-engineer-053`
- `REQ-engineer-054`
- `REQ-engineer-055`
- `REQ-architect-018`
- `REQ-architect-063`
- `REQ-architect-064`
- `REQ-ledger-018`
- `REQ-ledger-008`
- `REQ-notice-014`
- `REQ-reconcile-020`
- `REQ-reconcile-027`
- `REQ-dashboard-017`
- `REQ-workflow-035`

## 端到端测试

未实现

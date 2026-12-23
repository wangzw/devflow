# 合并段失败之后重新上车

## 参与者

engineer [会话](../../glossary.md)，读取失败信息，按失败原因自行处理或通知 architect，执行 architect 的答复并回报结果。

architect 会话，调查没有碰到的测试失败，负责相关 Bug issue 的处理，在失败时限内答复五类处理，并在合并段检查期间查看冲突解决和机械修正。

## 前置条件

单元 12 已批准并上车，engineer-1 在等 devflow 合并列车的结果。

## 步骤

1. engineer-1 收到合并段检查失败的通知（`segment-failed`），按合并段编号向 devflow 合并列车查询这个合并段，读取失败的检查和测试、日志链接和 `diff_files`。
2. engineer-1 按失败原因分别处理：基础设施故障（检查被取消、超时或没能启动）在合并列车上重试，不下车，也不登记；目标分支暂停时等 `target-resumed` 通知之后继续；合并段碰到的测试或它所测的代码失败，按备选路径“合并段因机械问题失败”或下面的实质问题步骤处理；合并段没有碰到的测试失败（疑似时好时坏、车上前面的合并段或目标分支引起、环境问题都算），只告诉 architect-a：写明失败的检查和测试、日志链接、`diff_files`，以及车上前面的合并段或目标分支是否同样失败，并登记 `answer` 等待记录，不判断是否时好时坏，不开 issue、不在已有 issue 上补充记录，也不调用 `train.retry`、`train.accept` 或 `train.cancel`。
3. architect-a 收到通知后优先处理：调查合并段有没有碰到这个测试或它所测的代码、车上前面的合并段或目标分支是否同样失败、是否已有登记的 issue；没有登记的，开 Bug issue、用 `ledger.create` 登记成修复单元并先于功能开发派发，已有登记的，在原 issue 上补充这一轮的链接和失败输出，按需关闭。architect-a 必须在 devflow 合并列车的失败时限（默认 30 分钟）内五选一答复：重试一次；放行；等车上前面的合并段或目标分支处理完；取消后用同一批准重建；判定与本单元有关按实质问题处理。engineer-1 照答复执行并回报结果；重试之后仍然失败时再次通知 architect-a 并登记 `answer`，由 architect-a 再决定；合并段在答复前已作废时，engineer-1 用同一批准重建并上车，同时告诉 architect-a，issue 处理仍归 architect-a。
4. 对实质问题，engineer-1 登记开工，修改，重新送审。
5. architect-a 评审，批准。
6. engineer-1 基于最新 `next_base` 重新构建合并段，再次上车。
7. 合并段落地，engineer-1 收到通知并清理。

```mermaid
flowchart TD
    fail([合并段失败]) --> cause{原因}
    cause -->|基础设施故障| infra[在合并列车上重试]
    infra -->|通过| landed([落地])
    infra -->|仍然失败| cause
    cause -->|目标分支暂停| pause[等 target-resumed 通知之后继续]
    pause -->|恢复后重试| infra
    cause -->|碰到的测试或代码是机械问题| mech[取消失败段、下车，修正放在最上面重建，同一批准重新上车，旧分支留到新合并段被接收]
    cause -->|碰到的测试或代码是实质问题| rework[下车、返工、重新送审]
    cause -->|没有碰到的测试失败| notify[只通知 architect-a，写明证据并登记 answer 等待]
    notify --> investigate[architect-a 调查碰触、前车或目标分支、已有 issue，处理 Bug issue]
    investigate --> reply{architect-a 在失败时限内答复}
    reply -->|重试一次| retry[用 train.retry 重试一次并回报]
    retry -->|通过| landed
    retry -->|仍然失败| notify
    reply -->|放行| accept[用 train.accept 放行，reason 写 issue 号和结论]
    accept --> watch[等落地的通知或落地被拒的 segment-blocked 通知]
    watch -->|落地| landed
    watch -->|segment-blocked，blocked_by 是 branch_protected（严格模式）| tell[告诉 architect-a，不得再放行或自行取消]
    tell -->|答复取消后用同一批准重建| cancel
    reply -->|等前车或目标分支处理完| wait[等合并段落地或目标分支恢复]
    wait -->|处理完，必要时用同一批准重建| board
    reply -->|取消后用同一批准重建| cancel[用 train.cancel 取消、下车，用同一批准重建]
    reply -->|与本单元有关| rework
    notify -->|答复前合并段已作废| rebuild[用同一批准重建并告诉 architect-a]
    mech --> board[重新上车]
    cancel --> board
    rebuild --> board
    rework --> board
    board --> landed
```

走哪一条取决于失败原因和 architect-a 的答复。

## 结果

单元 12 落地，账上能看出下过一次车和原因，合并列车上没有它的第二个合并段。

## 备选路径

- 基础设施故障（检查被取消、超时或没能启动）和目标分支暂停：基础设施故障在合并列车上重试，不下车，账上没有新的事件；目标分支暂停时不得重试、放行或取消，等 `target-resumed` 通知之后继续。
- 受前面的合并段连累而作废或目标分支前进：engineer-1 收到 `segment-voided` 通知，按合并段编号查询，看到它自己的检查没有失败，登记下车或直接基于最新 `next_base` 重新构建，使用同一批准再次上车，不用重新送审。
- 合并段被用户取消：登记下车，先问 architect-a 原因。
- 重新构建时遇到机械性冲突：在合并段上用推理解决，并登记 `boarded` 的 `note` 写明冲突和解决理由，直接上车；冲突需要改变已批准的行为、公开接口、范围或验收标准时停止上车，先问 architect-a，必要时按返工重新送审，architect-a 只评审改动的部分。
- 合并段因机械问题失败：格式、lint、导入、编译错误或漏掉的生成文件，不论是上车时引入的还是工作分支上原有的，修正前后已批准的行为和测试的预期都不变。先 `train.cancel` 停掉失败合并段、登记 `unboarded` 并写明原因，再从批准的提交出发，以最新 `next_base` 为基点重新解决冲突，把修正作为单独的提交放在最上面，提交新合并段，以同一批准登记 `boarded`，不动工作分支，不重新送审，也不重新运行本地测试；`note` 写明修正了什么和各修正提交的标题，并发消息告诉 architect-a，不等它答复。旧合并段分支留在远端，等新合并段被接收之后再删除。失败合并段仍开着时不能直接修改它或复用同一分支，每次重新提交仍由 devflow 合并列车运行全部必需检查。之后合并段再次作废而重建时，engineer-1 从最近一次上车的合并段分支上取来修正提交，一并重放；只为适配后来离开列车的合并段而加的修正不带，在 `note` 里写明。要放宽测试阈值或改测试预期才能通过的，不算机械问题，按实质问题返工。
- 合并段没有碰到的测试失败（疑似时好时坏）：失败的测试合并段没有碰到它和它所测的代码；疑似时好时坏、车上前面的合并段或目标分支引起、环境问题都算。engineer-1 只通知 architect-a：写明失败的检查和测试、日志链接、`diff_files`，以及车上前面的合并段或目标分支是否同样失败，并登记 `answer` 等待记录；通知前和答复前不判断是否时好时坏，不开 issue、不在已有 issue 上补充记录，也不得调用 `train.retry`、`train.accept` 或 `train.cancel`。architect-a 优先处理，调查合并段有没有碰到该测试或它所测的代码、前车和目标分支是否同样失败、是否已有登记的 issue，并负责这个 issue 的全部处理：没有登记的，开 Bug issue、用 `ledger.create` 登记成修复单元（引入于按 REQ-architect-051 登记）并立即派发修复，先于功能开发；已有登记的，在原 issue 上补充这一轮的链接和失败输出；按需关闭。architect-a 必须在 devflow 合并列车的失败时限（默认 30 分钟）把合并段自动作废之前五选一答复：重试一次；放行，`reason` 写 issue 号和结论；等车上前面的合并段或目标分支处理完；取消后用同一批准重建；判定与本单元有关按实质问题处理。engineer-1 照答复执行并回报结果：重试一次仍失败时再次通知 architect-a 并登记 `answer`，由 architect-a 再决定；答复放行时用 `train.accept` 放行，`reason` 写 issue 号和 architect-a 的结论；答复等前车或目标分支处理完的，等相应合并段落地或目标分支恢复处理后再继续；答复取消后用同一批准重建的，用 `train.cancel` 取消、登记 `unboarded`，再用同一批准重建并上车；答复与本单元有关的，按实质缺陷下车返工。`train.accept` 只改 train 模块的记录，不改 GitHub 上的检查结果：它把失败段在本地改为 `passed`、记录 `accepted_failure` 和原因并追加 `segment_passed` 事件，但不改 GitHub 上的检查结果。默认没有 GitHub 必需检查时，放行之后下一次 tick 正常落地，不出现 `blocked_by=branch_protected`，不需要取消或重建。只有 GitHub 以 422 因分支保护或必需检查拒绝落地（目标分支声明并强制执行必需检查，GitHub `required_status_checks`，严格模式时即必需检查拒绝），或以带保护标记的 403 拒绝时，合并段才不落地，仍是 `passed` 而 `blocked_by` 为 `branch_protected`；engineer-1 收到这个合并段落地被拒的通知（`segment-blocked`），不为发现它定期读 `train.status`。收到之后，engineer-1 告诉 architect-a 目标分支声明了必需检查保护（严格模式），不得再放行或自行取消，等 architect-a 答复。这时合并段是通过的状态，不能在合并列车上重试，architect-a 的答复只能是取消后用同一批准重建：engineer-1 用 `train.cancel` 取消、下车，用同一批准重建上车，新合并段重新运行检查；新合并段落地再被拒时，engineer-1 再收到 `segment-blocked` 通知，照样处理。合并段检查失败时已经知道目标分支声明了这种保护的（事先知道 GitHub 声明了 `required_status_checks`，或者读到过 `blocked_by=branch_protected`），engineer-1 不调用 `train.accept`，architect-a 对这个检查失败的合并段答复再重试一次仍失败的，再次通知 architect-a 并登记 `answer`，由 architect-a 再决定。`train.retry` 因目标分支暂停返回 `invalid-state` 的，engineer-1 不得放行或取消，等目标分支恢复之后再重试。目标分支没有暂停也没有坏，`train.retry` 返回 `invalid-state` 而失败只来自 commit status 的：已经知道目标分支声明了必需检查保护的，不放行，再次通知 architect-a 等答复；不知道的，把这次返回的情况告诉 architect-a，按答复放行时用 `train.accept` 放行，`reason` 写原因或 issue 号，放行之后照上面处理落地被拒的通知，按答复取消后用同一批准重建时照答复处理。合并段在答复前已经作废的，engineer-1 用同一批准重建并上车，同时告诉 architect-a，issue 处理仍归 architect-a。预授权不收回：engineer 保留开、关这类 Bug issue 和补充失败记录的权限，但本流程由 architect 处理这类 issue，描述措辞只调整为不与新职责冲突。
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
- `REQ-engineer-057`
- `REQ-engineer-059`
- `REQ-engineer-058`
- `REQ-architect-018`
- `REQ-architect-063`
- `REQ-architect-064`
- `REQ-ledger-018`
- `REQ-ledger-008`
- `REQ-notice-014`
- `REQ-notice-032`
- `REQ-notice-034`
- `REQ-notice-054`
- `REQ-landing-011`
- `REQ-reconcile-020`
- `REQ-reconcile-027`
- `REQ-dashboard-017`
- `REQ-dashboard-048`
- `REQ-dashboard-050`
- `REQ-dashboard-051`
- `REQ-dashboard-052`
- `REQ-workflow-035`

## 端到端测试

未实现

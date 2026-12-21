# 合并段失败之后重新上车

## 参与者

engineer [会话](../../glossary.md)，判断失败的原因并选择处理办法。

## 前置条件

单元 12 已批准并上车，engineer-1 在等 merge-train 的结果。

## 步骤

1. engineer-1 从 merge-train 得知合并段的检查失败，读取失败的测试和日志。
2. engineer-1 判断失败的原因：与单元无关的失败在合并列车上重试；因上车变基或解决冲突引入、修正后仍在已批准意图内的机械问题，先 `train.cancel` 停掉失败的合并段、登记 `unboarded` 并删除它的分支，再从最新 `next_base` 重建修正后的合并段，在同一批准下重新提交和登记 `boarded`；说明已批准行为有缺陷或需要实质修改的，让合并段下车，登记下车和原因，告诉 architect-a。
3. engineer-1 登记开工，修改，重新送审。
4. architect-a 评审，批准。
5. engineer-1 基于最新 `next_base` 重新构建合并段，再次上车。
6. 合并段落地，engineer-1 收到通知并清理。

```mermaid
flowchart TD
    fail([合并段失败]) --> cause{原因}
    cause -->|与单元无关| retry[在合并列车上重试]
    cause -->|上车变基或冲突引入的机械问题| mech[取消失败段、下车并删除分支，重建后同一批准重新上车]
    cause -->|已批准行为有缺陷或实质问题| rework[下车、返工、重新送审]
    cause -->|只要重新构建| rebuild[基于最新 next_base 重建]
    retry --> landed([落地])
    mech --> board[重新上车]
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
- 合并段因上车引入的格式、lint、导入或编译等机械问题失败：先 `train.cancel` 停掉失败合并段、登记 `unboarded` 并删除旧段分支，再从最新 `next_base` 重建修正后的合并段并重新提交，不动工作分支，不重新送审；失败合并段仍开着时不能直接修改它或复用同一分支，每次重新提交仍由 merge-train 运行全部必需检查。

## 覆盖的需求

- `REQ-engineer-027`
- `REQ-engineer-028`
- `REQ-engineer-029`
- `REQ-engineer-030`
- `REQ-engineer-031`
- `REQ-engineer-022`
- `REQ-architect-018`
- `REQ-ledger-018`
- `REQ-ledger-008`
- `REQ-notice-014`
- `REQ-reconcile-020`
- `REQ-reconcile-027`
- `REQ-dashboard-017`
- `REQ-workflow-035`

## 端到端测试

未实现

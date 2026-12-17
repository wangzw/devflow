# 合并段失败之后重新上车

## 参与者

engineer [会话](../../glossary.md)，判断失败的原因并选择处理办法。

## 前置条件

单元 12 已批准并上车，engineer-1 在等 merge-train 的结果。

## 步骤

1. engineer-1 从 merge-train 得知合并段的检查失败，读取失败的测试和日志。
2. engineer-1 判断失败由单元 12 的改动引起，让合并段下车，登记下车和原因，告诉 architect-a。
3. engineer-1 登记开工，修改，重新送审。
4. architect-a 评审，批准。
5. engineer-1 从合并列车当前的基点重新构建合并段，再次上车。
6. 合并段落地，engineer-1 收到通知并清理。

```mermaid
flowchart TD
    fail([合并段失败]) --> cause{原因}
    cause -->|与单元无关| retry[在合并列车上重试]
    cause -->|单元的内容有问题| rework[下车、返工、重新送审]
    cause -->|只要重新构建| rebuild[下车，重新构建]
    retry --> landed([落地])
    rework --> board[重新上车]
    rebuild --> board
    board --> landed
```

走哪一条取决于 engineer-1 判断的失败原因。

## 结果

单元 12 落地，账上能看出下过一次车和原因，合并列车上没有它的第二个合并段。

## 备选路径

- 与单元无关的失败：在合并列车上重试，不下车，账上没有新的事件。
- 受前面的合并段连累而作废：登记下车，重新构建之后上车，不用重新送审。
- 合并段被用户取消：登记下车，先问 architect-a 原因。
- 重新构建时的冲突要改动内容：按返工处理，重新送审，architect-a 只评审改动的部分。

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

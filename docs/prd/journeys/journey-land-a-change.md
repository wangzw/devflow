# 把一个变更送上 target

## 参与者

engineer [会话](../../glossary.md)，代表项目维护者，有权提交已验收的工作分支并选择失败动作。

devflow 服务，合并列车缺省启用，在同一进程内校验、检查并按序落地合并段；GitHub Actions 执行项目检查。

## 前置条件

项目已登记，target 已配置且可达、未手动暂停；工作分支已验收；项目 CI 已配置；target 当前没有阻塞的断枝；devflow 服务的合并列车处于启用状态（`train.enabled` 缺省 `true`，未显式关闭）。会话已登记会话名并定时查询通知。检查资源不足或 target 在步骤 5 前被暂停时，检查延后到资源放行或恢复之后开始。

## 步骤

1. 会话查询 target 的当前落点与下一基点（`train.status`）。
2. 会话基于落点构建合并段，解决 rebase 冲突并推送到远端。
3. 会话提交合并段（`train.submit`），记录关联标识 `tag` 和提交者。
4. 服务校验并接收，返回合并段标识、接收时间与排队位置。
5. 服务触发项目 CI。
6. 检查失败，engineer 收到合并段失败的通知（`segment-failed`），按合并段编号查询（`train.segment`），读取失败 job、测试、日志与变更文件。
7. engineer 选择重试（`train.retry`）、接受（`train.accept`）或取消（`train.cancel`）。
8. 重试通过或接受后，服务按接收顺序快进落地；取消则作废该合并段及后续未落地段。
9. 会话收到单元落地的通知（`unit-landed`），按合并段编号查询落地的提交范围与时间。

```mermaid
flowchart TD
    submit([提交合并段]) --> check{检查结果}
    check -->|通过| land[按序落地]
    check -->|失败| fail[读取失败证据]
    fail --> action{选择动作}
    action -->|重试| check
    action -->|接受| land
    action -->|取消| rebuild[基于新落点重新构建]
    rebuild --> submit
```

分支取决于检查结果和 engineer 的选择。重试只重跑失败的 job；接受让合并段继续落地，但不改 GitHub 检查结果，也不绕过分支保护；取消让合并段与后续合并段一并作废。

## 结果

target 上出现该合并段的提交，engineer 收到落地提交范围。若取消，target 不变，engineer 基于新落点重新提交。

## 备选路径

- 断枝期间提交紧急修复，插队后落地。
- 检查失败后取消，重新构建并再次提交。
- 提交时列车已满被拒：engineer 不反复读合并列车的状态，等到前面的合并段落地或作废，或者用户调高容量之后重启服务，列车空出位置的通知（`target-capacity-available`）到来，基于新落点重新构建并提交。
- 会话打开了通知订阅，或者装有 peers（[REF-peers](../../references.md)）：失败和落地的通知产生之后，服务把通知推送给有[有效的订阅](../../glossary.md)的会话，订阅没有推送的经 peers 发消息[唤醒](../../glossary.md)会话；会话随即查询并处理，不等下一次定时查询；推送和唤醒都没有送到时，下一次定时查询照样取回，状态不受影响。

## 覆盖的需求

- `REQ-queue-001`
- `REQ-queue-002`
- `REQ-queue-003`
- `REQ-queue-005`
- `REQ-queue-007`
- `REQ-checking-001`
- `REQ-checking-004`
- `REQ-checking-005`
- `REQ-checking-006`
- `REQ-checking-007`
- `REQ-checking-008`
- `REQ-landing-001`
- `REQ-landing-002`
- `REQ-landing-004`
- `REQ-landing-009`
- `REQ-queue-011`
- `REQ-queue-012`
- `REQ-notice-003`
- `REQ-notice-014`
- `REQ-notice-034`
- `REQ-notice-041`
- `REQ-notice-069`
- `REQ-workflow-078`
- `REQ-notice-055`
- `REQ-queue-013`
- `REQ-engineer-052`
- `REQ-engineer-057`
- `REQ-engineer-059`
- `REQ-engineer-058`

## 端到端测试

`internal/host/l3/train_normal_journey_test.go` `TestNormalJourney`、`internal/testkit/l2/train/performance_timeout_test.go` `TestPerformanceSubmitStartsCheck`

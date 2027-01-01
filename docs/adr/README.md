# 决策记录

本目录记录仅看设计文档和代码无法得知理由，而忘记理由会使后续开发出错的决定。

## 与 speed 的分工

- [speed 缺的能力由 speed 提供，devflow 不自建](adr-speed-capabilities.md)

## 会话与服务的交互

- [会话定时查询通知](adr-notify-polling.md)
- [通知编号与已读位置建在变更日志上](adr-notify-numbers-on-changelog.md)
- [会话用标识认出，用名字接回身份](adr-session-key-and-name.md)
- [按用户的答复移交或注销离线的会话](adr-session-handover.md)

## 合并列车

- [target 按模式动态注册](adr-dynamic-targets.md)
- [会话构建合并段，凭提交窗口提交](adr-rebase-in-session.md)
- [不做二分，cancel 时整体作废](adr-no-bisection.md)

## 账上文字

- [账上文字用限定写法的 Markdown，写入时校验](adr-ledger-text-markdown.md)

## 失败处理

- [失败动作交给调用方](adr-failure-attribution-in-session.md)

## 落地

- [按登记的合并段末端是否进入目标分支判定落地](adr-landing-from-target.md)

## 批准与上车

- [批准即上车授权](adr-approval-authorizes-boarding.md)
- [返工修正写成待折叠提交，构建合并段时折叠](adr-fold-rework-fixups.md)
- [内容相同的合并段沿用批准](adr-approval-reuse-by-change-identity.md)（已被取代）

## 事件交付

- [会话只订阅通知，合并列车不另设事件推送](adr-mcp-push-events.md)
- [经 peers 专用话题唤醒会话](adr-peers-wake.md)

## 数据的保存

- [遥测由服务接收，存进服务的数据库](adr-telemetry-in-service.md)

## 统计

- [单元的 token 按登记的 agent 归属计算](adr-tokens-by-agent-link.md)

## 回放

- [回放的忙闲按非零值的第 95 百分位分档](adr-replay-busy-percentile.md)

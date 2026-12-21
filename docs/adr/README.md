# 决策记录

本目录记录仅看设计文档和代码无法得知理由，而忘记理由会使后续开发出错的决定。

## 会话与服务的交互

- [会话定时查询通知](adr-notify-polling.md)
- [会话用标识认出，用名字接回身份](adr-session-key-and-name.md)

## 落地

- [按登记的合并段末端是否进入目标分支判定落地](adr-landing-from-target.md)

## 批准与上车

- [批准即上车授权](adr-approval-authorizes-boarding.md)
- [内容相同的合并段沿用批准（已被取代）](adr-approval-reuse-by-change-identity.md)

## 数据的保存

- [遥测由服务接收，存进服务的数据库](adr-telemetry-in-service.md)

## 统计

- [单元的 token 按登记的 agent 归属计算](adr-tokens-by-agent-link.md)

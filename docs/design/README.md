# 设计文档

devflow 让几个 Claude Code 会话在同一台机器上分工完成开发工作，由本机常驻的服务、devflow-workflow skill 和 devflow-sessions skill 组成。本目录描述它的结构、模块边界和必须遵守的约束。

## 索引

- [架构](architecture.md)：系统结构、模块之间的接口、跨切面设计和架构不变量
- [术语表](../glossary.md)：全项目共用的术语与定义
- [引用](../references.md)：文档引用的公开外部来源

### 模块

| 模块 | 文档 |
|---|---|
| `host` | [host](modules/design-host.md) |
| `dashboard` | [dashboard](modules/design-dashboard.md) |
| `stats` | [stats](modules/design-stats.md) |
| `reconcile` | [reconcile](modules/design-reconcile.md) |
| `notify` | [notify](modules/design-notify.md) |
| `telemetry` | [telemetry](modules/design-telemetry.md) |
| `ledger` | [ledger](modules/design-ledger.md) |
| `session` | [session](modules/design-session.md) |
| `external` | [external](modules/design-external.md) |
| `peers` | [peers](modules/design-peers.md) |
| `github` | [github](modules/design-github.md) |
| `train` | [train](modules/design-train.md) |
| `observe` | [observe](modules/design-observe.md) |
| `skill` | [skill](modules/design-skill.md) |
| `sessions-skill` | [sessions-skill](modules/design-sessions-skill.md) |
| `testing` | [testing](modules/design-testing.md) |

# devflow

一起交付的两部分：devflow 服务，每台机器一个，经 MCP 为本机的 Claude Code 会话记账、通知和对账，并给人提供只读的 Dashboard，用 Go 和 speed 组件实现，speed 已有的能力不另写；devflow-workflow skill，规定 architect 和 engineer 两种会话怎样一起开发。需要判断的归 skill。服务不懂流程：流程规则由 skill 的 `rules.yaml` 给出，服务只照着核对。服务默认对 GitHub 只读；启用合并列车时，`train` 模块的检查请求、落地和清理会写 GitHub 的分支、检查和引用，这是唯一的写入例外。合并列车默认关闭，配置里设置 `train.enabled: true` 才会装配 `train` 模块；未启用时服务行为与未接入合并列车时相同。observe 观察面也默认关闭，配置里设置 `observe.enabled: true` 才装配，`observe.metrics: true` 还要求 `observe.enabled: true`；未启用时没有 observe 路由、中间件、`metrics` 模块或 OTel，observe OpenAPI fragment 延后到 phase 4。所有模块共用 `internal/apperr.Error`、最终 29-code 错误目录和唯一的 `urn:devflow:` 前缀；共享 GitHub 客户端内部的 `github.Error` 只在 `train` 和 `external` 边界映射为 `apperr.Error`。在本机的仓库里只读取和抓取目标分支，不创建提交，不改动分支和工作区。

## Documentation

- design: docs/design
- requirements: docs/prd
- adr: docs/adr
- glossary: docs/glossary.md
- references: docs/references.md
- language: zh-CN
- code text: English

## Commit Convention

Supplements the `commit-convention` skill.

Never add Co-Authored-By trailers to commit messages.

### Scopes

- `host`: `cmd/devflow`, `internal/host`
- `external`: `internal/external`, the module that registers projects and provides the shared GitHub client and git access
- `session`: `internal/session`
- `train`: `internal/train`
- `observe`: `internal/observe`
- `ledger`: `internal/ledger`
- `notify`: `internal/notify`
- `reconcile`: `internal/reconcile`
- `dashboard`: `internal/dashboard`
- `telemetry`: `internal/telemetry`
- `metrics`: `internal/metrics`, the metric catalog, recorder and OTel bridge shared by observe, train and github
- `stats`: `internal/stats`
- `testing`: `internal/testkit`, `internal/clock`
- `base`: `internal/apperr`, `internal/dbtx`, `internal/worker`, the packages shared by the modules
- `skill`: `skills/devflow-workflow`, except its scripts
- `scripts`: `skills/devflow-workflow/scripts`
- `docs`: `docs/`, `README.md`
- `project`: repository-level configuration and guidance (`CLAUDE.md`, `.gitignore`, `Makefile`, `.github/`, `tools/`)
- `deps`: dependency updates

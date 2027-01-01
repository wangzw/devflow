# devflow

一起交付的三部分：devflow 服务，每台机器一个，经 MCP 为本机的 Claude Code 会话记账、通知和对账，并给人提供只读的 Dashboard，用 Go 和 speed 组件实现，speed 已有的能力不另写；devflow-workflow skill，规定 architect 和 engineer 两种会话怎样一起开发；devflow-sessions skill，替用户在 tmux 里创建 devflow 的 architect 和 engineer 会话并看护它们，启动会话用 devflow-workflow 的 `cr.sh`。需要判断的归 skill。服务不懂流程：流程规则由 devflow-workflow 的 `rules.yaml` 给出，服务只照着核对。除合并列车启用时的检查请求、落地和清理外，服务对 GitHub 只读；这些写入只在 `train` 模块启用时发生，是唯一的写入例外。合并列车模块 `train` 默认装配（`LoadConfig` 缺省 `train.enabled: true`），显式设置 `train.enabled: false` 才关闭；关闭时不装配 `train` 运行时模块，train 路由、MCP 工具、`notify` 的 train 事件来源和后台工作都不存在，但已有数据目录记录了 train 迁移时，已发布的 train 迁移仍作为休眠 schema 参与迁移和指纹，表和记录保留。peers 唤醒模块默认装配（`peers.enabled` 缺省 `true`），显式设置 `peers.enabled: false` 才关闭，不依赖其他开关；启用时服务连接 SDK 缺省选中的本机 peers Broker，专用话题名保存在数据目录的 `peers.topic`，该文件不在数据库里、不进入迁移安全快照，移走数据库从空账重建后保持不变；本机没有 Broker、连不上或版本对不上，或者 `peers.topic` 读不出、写不进时服务照常启动，只是 peers 通道不生效；关闭时不装配 peers，服务不向 Broker 登记，`session.register` 和 `session.rename` 的应答没有 `peers_topic`。observe 观察面默认装配（`observe.enabled` 缺省 `true`），显式设置 `observe.enabled: false` 才关闭；观察面启用要求合并列车启用，`train.enabled: false` 时必须同时设置 `observe.enabled: false`，否则按配置错误拒绝启动，不自动关闭 observe。`observe.metrics` 缺省 `false`；观察面缺省启用时 `observe.metrics: true` 可直接开启，显式 `observe.enabled: false` 时设置 `observe.metrics: true` 按配置错误拒绝；只有观察面与指标同时启用时才装配 `metrics` 模块、中间件和 OTel，关闭时没有 observe 路由、中间件、`metrics` 模块或 OTel，observe OpenAPI fragment 延后到 phase 4。通知由 `notify` 从账、`external` 和 `train` 事件来源产生，会话只通过 `notify.events` 查询，经 peers 唤醒，有订阅时也经 `notify.event` 推送；没有单独的 train 事件订阅工具或事件游标字段，合并段结果用 `train.segment` 查询、队列用 `train.status` 查询。Go 零值 `Config{}` 与测试 Harness 仍显式保持基线关闭（不启用 train、observe 与 peers，也不启用离线标记和提问），这是测试隔离基线，不是生产缺省。所有模块共用 `internal/apperr.Error`、最终 29-code 错误目录和唯一的 `urn:devflow:` 前缀；共享 GitHub 客户端内部的 `github.Error` 只在 `train` 和 `external` 边界映射为 `apperr.Error`。在本机的仓库里只读取和抓取目标分支，不创建提交，不改动分支和工作区。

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
- `peers`: `internal/peers`, the module that registers the service with the local peers Broker and owns the dedicated topic
- `session`: `internal/session`
- `train`: `internal/train`
- `observe`: `internal/observe`
- `ledger`: `internal/ledger`
- `notify`: `internal/notify`
- `reconcile`: `internal/reconcile`
- `dashboard`: `internal/dashboard`
- `telemetry`: `internal/telemetry`
- `metrics`: `internal/metrics`, the metric catalog, recorder and OTel bridge shared by observe, train, notify and github
- `stats`: `internal/stats`
- `testing`: `internal/testkit`, `internal/clock`
- `base`: `internal/apperr`, `internal/dbtx`, `internal/mdtext`, `internal/worker`, the packages shared by the modules
- `skill`: `skills/devflow-workflow`, except its scripts
- `scripts`: `skills/devflow-workflow/scripts`
- `sessions-skill`: `skills/devflow-sessions`, including its scripts
- `docs`: `docs/`, `README.md`
- `project`: repository-level configuration and guidance (`CLAUDE.md`, `.gitignore`, `Makefile`, `.github/`, `tools/`)
- `deps`: dependency updates

## Basic Checks

Supplements the boarding step of the `devflow-workflow` skill: these are the basic checks of this repository, run on a merge segment after it is rebuilt and before it is pushed. Run the ones that match what the change touches, on the checkout that holds the segment, written `<checkout>` below. None of them runs a test; the merge train runs the test suites.

- Shell scripts changed: `shellcheck <changed scripts>`.
- Skill text changed (`skills/devflow-workflow`, except its scripts): `tools/check-skill-text.sh <checkout>/skills/devflow-workflow`.
- Documents changed (`docs/`): `check_documents.py --root <checkout>` from the `document-standards` skill, and `env -C <checkout> python3 tools/check-coverage.py`.
- Go code changed: `make -C <checkout> check-go-static`. Its temporary files must stay under `<checkout>/.workflow/tmp/`: when the target does not set its own temporary directory, set `TMPDIR` and `GOTMPDIR` to a new directory there, because `go build`, `go vet` and `golangci-lint` otherwise write to `/tmp`.
- Always: `make -C <checkout> check-commits BASE=<base of the segment>`. It rejects every pending commit (subject starting with `fixup!`, `amend!` or `squash!`) and every merge commit, so it also shows that folding left none on the segment.

Rendering Mermaid diagrams (`tools/check-mermaid.sh`) is not a basic check. Run it only when resolving a conflict changed a file that contains a diagram, on the directory that holds that file.

Temporary files of these checks stay under `.workflow/tmp/` of the checkout that runs them and are removed when the check ends.

## Plan Checks

写计划或改计划后，用 `tools/check-plan-tests.sh <计划文件>` 核对计划里的测试命令；命中整包、整片或整套件的测试入口时，改成点名具体测试的命令。

计划的送审前检查清单核对提交时写 `make -C <checkout> check-commits-branch BASE=<送审的 base>`：它接受指向本单元范围内更早提交的 `fixup!` 和 `amend!`，拒收合并提交、`squash!` 和找不到唯一目标的待折叠提交。`make -C <checkout> check-commits BASE=<base>` 一个待折叠提交也不接受，只用在合并段上。

已知的静态检查入口如 `check-go-static`、`check-go-groups`、`check-commits`、`check-commits-branch`、`check-train-contract`（只跑一个具名测试）以及 `check-skill-text*`、文档检查不在命中之内。

## Go Test Temporary Files

Run Go tests through the `check-go*` targets of `make`. To run `go test` directly, write `tools/with-tmpdir.sh go test …`: it creates a directory under `.workflow/tmp/` of the checkout, points `TMPDIR` and `GOTMPDIR` at it, and removes it when the command ends. Do not run `go test` with the default `TMPDIR`, which is below `/tmp`.

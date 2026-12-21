# 验收清单

这份清单供照着走一遍的人，或者替用户照看真实会话的 architect 使用。手上的材料是一个发布出来的程序与同版本的 devflow-workflow skill、一个测试仓库、真实的 Claude Code 会话、merge-train 和 GitHub。检查项的依据是 `docs/prd/journeys` 的全部旅程、`docs/prd/features` 里它们覆盖的需求和合并段沿用批准的需求，以及 `docs/design/modules/design-testing.md` 的“验收”和“覆盖映射”。

清单不复述旅程的步骤。每个检查项只写：旅程的哪一步、结果或备选路径之后，看哪里，看到什么算通过，对应哪条需求，以及要填写的“结果”和“证据”。看哪里只写文档里有的工具、字段、Dashboard 区块、GitHub 界面、git 命令、会话定时任务列表和服务日志；看到什么写成能回答“是”或“否”的一句。

## 怎么走

### 环境和总体次序

- 全程使用同一个发布版本的程序和 skill，测试仓库只改一个，记作 `example/app`，目标分支是 GitHub 的默认分支 `main`。merge-train 为该目标分支安装并启动，GitHub 上装好 develop-convention 要求的 issue 类型、状态标签和关闭原因标签。服务运行在验收专用的系统用户下，用验收专用的配置、数据目录和端口，与用户平时使用的分开。
- 制造场景时，GitHub 上的 issue、评论、分支、提交、PR 和 CI workflow 都只改测试仓库里的内容。停止服务、修改验收专用配置、安装另一个版本的 skill、破坏验收专用的数据文件、让电脑休眠这几类操作只在验收专用的系统用户或机器上进行，不碰用户日常使用的环境，也不改其他仓库。可逆的操作做完后恢复原状。
- 先用“准备一个项目”建立项目和会话，再走其余旅程。下表列出的每组按顺序执行；同一组可以共用一次真实过程，不同组之间可以继续用同一个已登记的项目和同一批已登记的会话，但每组要有自己的任务、单元、issue、分支和工作区，不能沿用前一组单元的最终状态。

| 顺序 | 旅程 | 开局和共用关系 | 需要等多久 |
|---|---|---|---|
| 1 | 准备一个项目 | 第一次真实过程；建立项目和 architect-a、engineer-1。检查 REQ-workflow-038 时另装一个预发布版本的 skill。 | 无固定等待；会话启动后等下一次核对，约 1 分钟。 |
| 2 | 交付一个多单元任务 | 接在准备之后，加 architect-a、engineer-1、engineer-2；建立任务 9 和三个单元，四个 issue 全部关闭，结果作为第 3 项的开局。 | 无固定等待；合并列车检查和落地按测试仓库 CI 的实际时间。 |
| 3 | 用户重开已完成的 issue | 接在交付任务完成之后，用任务 9 和单元 12。 | 重开 issue 后等满 20 分钟宽限时间，再等下一次 1 分钟核对。 |
| 4 | 退回之后返工 | 新任务或独立单元，有一个已送审的提交 C2 和 Needs acceptance 的 issue。可与后面的旅程共用已登记的项目和会话，不共用单元。 | 无固定等待；看 Dashboard 刷新最多 5 秒。 |
| 5 | 在未落地的单元上叠加单元 | 新单元 12 进行中，新单元 15 的开工等单元 12 批准，上车等单元 12 落地。 | 为确认依赖挡住时没有派发后未开工的异常，等过 5 分钟时限再看一次。 |
| 6 | 撤回一个已批准的单元 | 新任务 9，单元 12 已批准并上车，单元 15 等单元 12 落地才能上车。 | 撤回后等 20 分钟宽限看分支未清理的异常；依赖永远不会满足的异常在下一次核对出现。 |
| 7 | 合并段失败之后重新上车 | 新单元已批准上车，合并段在 merge-train 检查失败。四种备选原因各准备一个合并段或一次操作。 | 等 merge-train 的检查结果和再一次落地；失败或作废时间取决于测试仓库的 CI。 |
| 8 | 中途换 engineer | 新单元 12 已派发并开工，engineer-1 有工作分支，engineer-2 已登记且空闲。 | 等规则时限：开工到送审的 assignee 时限至少 2 小时，owner 加倍时限至少 4 小时；journey 第 1 步的 architect-a 异常要等后者。 |
| 9 | 等用户决定 | 新单元 19 已派发，计划里有一件要不要部署到测试环境的事。 | 为确认等待期间不计时，等过 5 分钟时限再看一次；用户答复后立即继续。 |
| 10 | 修复目标分支 | 需要 architect-b 会话；项目条目分属 architect-a 和 architect-b，单元 12 落地后目标分支 CI 失败。 | 备选路径“失败之后很久没有恢复”等满 2 小时。 |
| 11 | 纠正漏掉的步骤 | 故意留下漏登记：architect-a 开了 #51 没登记，用户开了 #52；engineer-1 的单元 12 没登记开工就送审；单元 11 已落地、issue 没关。 | 等满 20 分钟宽限时间；关闭再重开 #52 后再等一轮宽限。 |
| 12 | 会话退出后恢复 | engineer-1 负责单元 12 已送审、单元 13 的合并段已提交但没登记上车、单元 14 进行中，然后退出。 | 无需长等；若测“刚退出就恢复”，在 30 分钟在线窗口内恢复。 |
| 13 | 服务中断和 GitHub 登录失效 | engineer-1 正在实施单元 12，单元 13 已上车；先停服务让单元 13 落地，再让 GitHub 读不到。 | 等 3 轮观察失败（缺省约 3 分钟）出现读不到 GitHub 的异常；若要验证服务停机时间不计入时限，停机超过一个时限（至少 5 分钟）后再恢复。 |

- 空闲会话的定时查询每 10 分钟一次，会话在线判定窗口是 30 分钟，核对和观察间隔缺省各 1 分钟，宽限时间缺省 20 分钟，通知保留期缺省 720 小时。规则文件里的时限以 `skills/devflow-workflow/rules.yaml` 为准；上面列出的长等待只列了验收中必须真等超过一次时限的情形。
- 会话启动、恢复、`/clear` 和压缩上下文之后查一次定时任务；这一步在“只有真实会话才看得出来的事”一节展开。
- 合并段沿用批准的检查项单独列在后面，可在准备项目和创建会话之后进行，与其余旅程共用项目和会话；先由宿主把最终仓库的 `skills/devflow-workflow` 同步到安装位置，再按“合并段沿用批准”一节逐项检查。

### 需要造出来的情形

| 情形 | 怎样造 | 边界 |
|---|---|---|
| 合并段失败，单元内容有问题 | 在测试仓库的单元分支里放一个会失败的测试或构建，按流程送审、批准、上车，让合并检查失败。 | 只改测试仓库的单元分支。 |
| 合并段失败，与单元无关 | 在测试仓库的 CI workflow 或测试里造成基础设施类失败或超时，或者使用测试仓库里已登记为偶发失败的检查，让 engineer 用 `train.retry` 重试。 | 不修改单元内容；不改其他仓库。 |
| 合并段被前面的合并段连累作废 | 在同一个测试仓库里先提交一个会紧急插入、改动目标分支或使后面的合并段作废的合并段，或者由用户在 merge-train 中取消、改变目标分支，使目标合并段作废。 | 只在测试仓库的目标分支和 merge-train 上操作。 |
| 合并段被用户取消 | 由用户在 merge-train 中取消该合并段。 | 记录操作人和时间。 |
| 重新构建合并段时冲突 | 在测试仓库的目标分支和单元工作分支上修改同一处，使重新构建时产生需要改内容的冲突；解决冲突时改动文件，让合并段的改动身份与批准不同。 | 只改测试仓库；新合并段的必需检查设置得足够慢，让下一次核对在它落地前提出异常。 |
| 目标分支前进后重建内容相同的合并段 | 单元批准后先不上车，让另一个改动先落到目标分支；保持工作分支和批准的提交不变，在临时 worktree 或临时分支上以 `train.status` 的 `next_base` 为基点重放同一改动，从重建后的分支提交合并段。 | 不改已批准的工作分支；只改测试仓库。 |
| 批准后向工作分支推送新提交 | 对一个已批准、尚未上车的单元的工作分支推送一个新提交，等下一次核对。 | 只改测试仓库；不要与内容相同的重建用同一个单元。 |
| 目标分支 CI 失败 | 在测试仓库落地一个会使目标分支必需检查失败的提交，随后用新的修复单元修好测试仓库里的检查。 | 只通过测试仓库的提交和 CI workflow 制造。 |
| 重跑通过但合并列车仍不接收 | 用一个在测试仓库里会偶发失败的检查，使 CI 重跑通过，而 merge-train 对普通合并段仍拒绝接收。 | 不改 merge-train 的配置，只在测试仓库的检查和提交上制造。 |
| 读不到 GitHub | 在验收专用的系统用户里，让服务调用的 `gh` 登录失效，或者把验收配置的 `external.github-api` 指向本机不监听的地址。连续 3 轮观察失败后出现异常，恢复原配置后自动消失。 | 不改测试仓库以外的任何仓库；只动验收专用的登录或配置，测完还原。 |
| 服务停止、配置写错、数据损坏、电脑休眠 | 在验收专用服务、其配置、数据目录和运行机器上操作。电脑休眠需要真实休眠数小时，不能用停服务代替。 | 只动验收专用的系统用户和机器；不碰用户日常环境和其他仓库。 |

### 自动测试和真实验收

- 仓库里的自动测试已经覆盖合并段沿用批准的服务核对与会话动作：L1 测试在 `internal/external/identity_test.go`、`internal/ledger/changes_test.go`、`internal/ledger/changes_lifecycle_test.go`、`internal/ledger/change_worker_test.go`、`internal/ledger/show_change_test.go`、`internal/reconcile/judge_change_test.go` 和 `internal/reconcile/rulesfile_test.go`；假 claude 的评测在 `internal/testkit/evals/scenarios/approval_reuse_test.go`，场景是 `approval-reuse-rebuild`、`approval-reuse-content-changed`、`approval-reuse-architect`、`approval-reuse-dismiss`、`approval-reuse-identity-freeze` 和 `approval-reuse-commits-after-submit`，金样记录在 `internal/testkit/evals/scenarios/testdata/records/approval-reuse-*.json`。这些测试在沙箱仓库和 `FakeGitHub` 上运行，不连接真实的 merge-train、Claude Code 或 GitHub，只证明服务核对和给定开局下的会话动作，不等于下面的真实验收通过。
- 下面“合并段沿用批准”的检查项仍须在真实服务、真实会话和真实 merge-train 下执行，尤其要确认真实 merge-train 对新合并段运行了全部必需检查，以及宿主导入安装副本后真实会话按更新后的 skill 行动。已有验收记录 `tools/acceptance/records/2026-12-20.md` 早于这项功能，不包含这些检查项；未实际执行前“结果”保持空白，不写“是”。

### 记录规则

- 每个检查项都留了“结果”和“证据”两列。“结果”写“是”或“否”，不写“正常”“符合预期”；“证据”写链接、命令输出的文件名或截图文件名。
- 可以写进证据的有：GitHub issue、评论、PR 和提交的链接，merge-train 的合并段链接，Dashboard 地址，命令输出文件，截图文件名，`git` 命令输出文件。
- 不能写进记录的有：凭据和访问 token、cookie、`Devflow-Session` 的值（会话标识），以及会话状态文件里用户预授权的原话。截图上出现这些内容时先遮盖再保存；需要比较会话标识是否变化时只记“相同”或“不同”。

## [准备一个项目](../../docs/prd/journeys/journey-prepare-a-project.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| P-1 | 步骤 1 之后 | `devflow version` 的输出；`~/.config/devflow/config.yaml` 的 `reconcile.rules`；安装目录里的 `~/.claude/skills/devflow-workflow/rules.yaml`。 | `devflow version` 等于发布版本去掉开头 `v` 的字符串，且 `reconcile.rules` 指向存在的 `rules.yaml`。 | `REQ-operations-013`、`REQ-workflow-038` | | |
| P-2 | 步骤 1 之后 | 换装另一个预发布版本的 devflow-workflow 之后，安装目录里的 `rules.yaml`；`~/.local/share/devflow/logs/devflow.log` 中没有 `rules-invalid`，`reconcile.list` 的说明文字中的时限与新版规则一致。 | 新版本 skill 的 `rules.yaml` 进入安装目录，服务没有重新登记项目或重启就按新规则核对。 | `REQ-workflow-038` | | |
| P-3 | 步骤 2 之后 | `curl -sS http://127.0.0.1:40700/health` 的返回；再执行一次 `devflow serve --config <同一配置>` 的退出码和标准错误；第一个进程的 `/health`。 | 服务启动并应答 `/health`；第二次启动报告已有服务在运行并退出，第一个服务仍在应答。 | `REQ-operations-001` | | |
| P-4 | 步骤 2 之后 | Dashboard 首页 `http://127.0.0.1:40700/`；`GET /api/v1/dashboard` 的 `projects` 和 `anomaly_summary` 字段；四个折叠区块的标题，以及展开后的各区块文字；Units 看板五列和 Top blockers 的标题、正文。 | 页面上没有项目，`projects` 是空数组，`anomaly_summary` 全为零且数组为 `[]`；Needs you、Agent anomalies、Tasks 和 Decisions 四个区块默认收起，标题分别为 `Needs you (0)`、`Agent anomalies (0)`、`Tasks (0)`、`Decisions (0)`，展开后各显示自己的空状态（“Nothing is waiting for you.”、说明“These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.”之后的“No anomalies.”、“No open task.”和“None”），不显示筛选器、收敛汇总或异常分组；Units 看板五列都紧凑显示列名、0 和 `None`，Top blockers 标题为 `Top blockers (0)`，正文为 `No blocked units.`；页面顶部状态写明“No projects registered”。 | `REQ-dashboard-002`、`REQ-dashboard-006`、`REQ-dashboard-012`、`REQ-dashboard-040`、`REQ-dashboard-042`、`REQ-dashboard-043` | | |
| P-5 | 步骤 3 之后 | `devflow project add <克隆路径>` 的输出；`gh repo view <owner>/<repo> --json defaultBranchRef`；Dashboard 的项目列表。 | 输出中的 `name` 是 `example/app`，`target` 等于 GitHub 的默认分支；Dashboard 列出 `example/app`。 | `REQ-operations-006`、`REQ-operations-025` | | |
| P-6 | 备选路径 1 之后 | 把配置里的 `reconcile.rules` 改成不存在的位置后启动 `devflow serve` 的退出码和标准错误；启动前后的数据目录内容。 | 退出码为 2，标准错误写明是 `reconcile.rules` 这一项，服务没有启动，除锁文件以外，数据目录没有改变。 | `REQ-operations-014`、`REQ-operations-013` | | |
| P-7 | 备选路径 2 之后 | `devflow project add <克隆路径> --target release` 的输出；`git -C <克隆> ls-remote --symref origin HEAD`。 | 输出的 `target` 是 `release`，并且与 GitHub 默认分支不同；之后目标分支为 `release` 的 CI 和落地核对只看这个分支。 | `REQ-operations-025` | | |
| P-8 | 备选路径 3 之后 | GitHub 仓库改名并改好各克隆的 `origin` 后，再执行 `devflow project add <克隆路径>` 的输出；`git -C <克隆> remote get-url origin`；`ledger.show` 的 `project` 与 `items[].id`；用旧名字调用工具的错误。 | 输出和 `ledger.show` 使用新项目名，旧条目的编号不变；旧名字查询返回 `unknown-project`；克隆的 `origin` 指向新地址；重新登记没有写 `--target` 时输出和项目保留原来的目标分支。 | `REQ-operations-010`、`REQ-operations-026` | | |
| P-9 | 备选路径 4 之后 | 在未登记仓库用启动脚本启动一个会话后，`session.register` 的错误码和 `detail`；Dashboard 的“Sessions”区块。 | 错误码是 `unknown-project`，`detail` 列出已登记项目的名字；Dashboard 没有多出这个会话。 | `REQ-operations-009` | | |
| P-10 | 步骤 4 之后 | `cr.sh architect --name architect-a` 的输出；Claude Code 里的会话名；`<数据目录>/logs/devflow.log` 的前几条工具调用日志；两次启动进程环境里的 `DEVFLOW_SESSION` 是否非空且不同（只记布尔结果）。 | 启动脚本成功启动，会话名是 `architect-a`，首次调用没有 `no-session-key`；两次启动得到的标识非空且不同，且用户没有输入任何内容就开始登记。 | `REQ-session-015`、`REQ-session-017` | | |
| P-11 | 步骤 5 之后 | `session.register` 的返回 `{name, project, directory}`；会话记录里的预授权询问；`ledger.show`、`reconcile.list`、`notify.list` 的调用顺序和返回。 | 返回的 `name` 是 `architect-a`、`project` 是 `example/app`、`directory` 是克隆的绝对路径；新会话在开始登记前向用户确认预授权；之后先查询条目、异常和通知，`notify.list` 返回空列表或保留期内列表。 | `REQ-session-014`、`REQ-workflow-005`、`REQ-session-017`、`REQ-session-004` | | |
| P-12 | 步骤 6 之后 | 另一个 worktree 里 `cr.sh engineer --name engineer-1` 的启动结果；`session.register` 的返回；`ledger.show` 不写项目时的 `project`；服务日志里的会话名和项目。 | 返回的 `name` 是 `engineer-1`、`project` 是 `example/app`、`directory` 是这个 worktree 的绝对路径；不写项目查询时默认指 `example/app`；服务日志记下这个 worktree 的会话调用，之后在这个 worktree 开工时核对能读到这里的分支，没有 `ref-unrecorded` 或 `branch-missing`。 | `REQ-session-001`、`REQ-session-014`、`REQ-operations-012`、`REQ-operations-011`、`REQ-session-017` | | |
| P-13 | 步骤 7 之后 | Dashboard 的“Sessions”区块；`GET /api/v1/dashboard` 的 `sessions`；页面刷新前后的变化时间。 | 区块的紧凑卡片列出 `architect-a` 和 `engineer-1`，各写登记名字的时间和最近一次登记账的时间（还没登记过账的写“Never”）；5 秒内反映新会话。 | `REQ-dashboard-002`、`REQ-dashboard-016`、`REQ-dashboard-004` | | |
| P-14 | 结果 | 两个会话分别不写项目调用 `ledger.show` 和 `ledger.create` 的返回；再登记第二个项目后两边的 `ledger.show` 和 `notify.list`。 | 两个会话不写项目时读写的都是 `example/app`；第二个项目登记后，两个项目的条目和通知互不出现在对方的结果里。 | `REQ-session-014`、`REQ-ledger-035`、`REQ-operations-002` | | |

## [交付一个多单元任务](../../docs/prd/journeys/journey-deliver-a-task.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| D-1 | 步骤 1 之后 | GitHub 任务 issue 的正文；用户与 architect-a 的会话记录。 | 任务 issue 的目标、范围和完成标准与用户确认过的内容一致。 | `REQ-architect-001` | | |
| D-2 | 步骤 2 之后 | GitHub 任务 issue 和三个单元 issue，任务 issue 页面的 sub-issues；`ledger.show` 的 `items[]` 的 `kind`、`title`、`parent`、`issue`、`owner`、`status`；每个条目的 `events[]`。 | GitHub 上有一个任务和三个子 issue；一次 `ledger.create` 建立四个条目和它们之间的依赖，编号、种类、标题、上级和 issue 正确，owner 都是 `architect-a`，每个条目有 `created` 事件，且 issue 的创建时间早于事件时间。 | `REQ-architect-003`、`REQ-workflow-012`、`REQ-ledger-001`、`REQ-ledger-003`、`REQ-ledger-004`、`REQ-ledger-010` | | |
| D-3 | 步骤 2 之后 | `ledger.show` 每个单元的 `dependencies[]` 的 `on`、`until`、`blocks`、`reason`、`met`；三个单元 issue 的 GitHub 依赖栏。 | 账上登记的单元依赖逐条有四个字段，满足状态由账推导；三个 issue 之间没有 GitHub issue 依赖。 | `REQ-ledger-003`、`REQ-ledger-023` | | |
| D-4 | 步骤 3 之后 | `.workflow/` 下第一个单元的计划文件；`ledger.show` 的工作项和 `dispatched` 事件；派发消息；第一个和第三个单元计划和派发的时间先后。 | 每个单元派发前计划文件已存在且工作项已登记；派发事件写明 `assignee`；消息含 issue 号和计划的绝对路径；第一个单元派发时第三个单元的计划还没有写好。 | `REQ-architect-005`、`REQ-architect-006`、`REQ-architect-009`、`REQ-ledger-005` | | |
| D-5 | 步骤 3 之后 | 各单元计划的变更范围表；`ledger.show` 的 `assignee`；engineer 的会话记录。 | 改动有重叠的未结束单元派给同一个 engineer；engineer 开工前如发现与手上单元冲突，已发消息告诉 owner。 | `REQ-architect-008`、`REQ-engineer-003` | | |
| D-6 | 步骤 4 之后 | `ledger.show` 的单元 `status`、`branch`、`started` 事件；`git worktree list`、`git branch -vv`；GitHub issue 的标签和处理人；工具调用日志和 issue 时间线。 | 每个开工的单元各有独立 worktree 和符合 develop-convention 的分支，`started` 事件带分支，issue 标签为 `in-progress`，处理人是各自 engineer；`status` 为“In progress”；登记时间早于 issue 标签修改时间。 | `REQ-engineer-005`、`REQ-engineer-006`、`REQ-engineer-008`、`REQ-workflow-015`、`REQ-ledger-012`、`REQ-ledger-018`、`REQ-workflow-010` | | |
| D-7 | 步骤 4 之后 | `ledger.show` 各工作项的 `status`、`events[]` 的 `by`、`at`；测试输出和会话记录；`git worktree list` 和 `git branch -vv`。 | 互不依赖的工作项开工和完成时间有重叠，由子 agent 登记且 `by` 是所属 engineer；只有定向测试通过的工作项登记了 `completed`；全部工作项汇合到单元工作分支后，工作项自己的分支和 worktree 已清理。 | `REQ-engineer-007`、`REQ-engineer-009`、`REQ-engineer-010`、`REQ-engineer-011` | | |
| D-8 | 步骤 5 之后 | `ledger.show` 单元的 `events[]`、`metrics[]`、`status`；`git status --porcelain` 和分支末端；GitHub 标签；发给 architect-a 的消息。 | `submitted` 的 `commit` 是工作分支末端且检查通过，送审前所有工作项已 `completed`；`status` 是“Submitted”；issue 标签为 `needs-acceptance`；消息写明分支、提交、目标分支和检查结果；工作区干净；`metrics` 有本轮用时和如实上报的 token 用量。 | `REQ-engineer-012`、`REQ-engineer-013`、`REQ-workflow-010`、`REQ-workflow-011`、`REQ-workflow-015`、`REQ-ledger-030` | | |
| D-9 | 步骤 6 之后 | `ledger.show` 的 `approved` 和 `submitted` 事件的 `commit`；issue 标签；发给 engineer-1 的消息；`notify.list`。 | `approved` 的提交与送审提交相同，`status` 为“Approved”，issue 的 `needs-acceptance` 标签已去掉，消息说明已批准；送审和批准没有产生通知。 | `REQ-architect-016`、`REQ-workflow-015`、`REQ-notice-013`、`REQ-ledger-018` | | |
| D-10 | 步骤 7 之后 | `train.status` 的 `segments[]` 的 `tag`、`branch`、`base`、`head`、状态；`ledger.show` 的 `boarded` 事件和 `status`；issue 状态；Dashboard“Units”看板 Ready to land 列（默认收起，先展开列）的单元 12 卡片（展开详情）；engineer-1 同时开始下一个单元的记录。 | 合并段 `tag` 等于该单元 issue 号字符串，账上 `boarded` 的 `branch`、`commit`、`base` 与提交一致，`status` 为“Boarded”，issue 状态不变；Dashboard“Units”看板的 Ready to land 列默认收起，展开后显示单元 12 的 Boarded 卡片摘要、用时以及平时用时或“no usual duration”，展开详情后显示任务标记并链接到任务的 issue，不显示排队位置或检查结果；等待期间 engineer-1 已开始下一个单元。 | `REQ-engineer-019`、`REQ-ledger-018`、`REQ-dashboard-017`、`REQ-dashboard-008`、`REQ-dashboard-010`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| D-11 | 步骤 8 之后 | `ledger.show` 的 `landed` 事件和 `by`；`notify.list` 的 `event`、`item`、`text`、`recipients`；GitHub issue 状态和关闭原因；清理命令输出；Dashboard 的 Statistics（`Key numbers` 和 `Cycle time`）和 `GET /api/v1/dashboard` 的 `stats[].ci`、`stats[].outcomes`。 | `landed` 事件由“service”登记，提交是合并段末端；`status` 为“Landed”；engineer-1 收到编号递增的 `unit-landed` 通知，含提交、issue、标题和名单；issue 状态是 closed、关闭原因是 Completed；worktree、本地和远端分支、PR 都已清理；清理后如任务单元全部结束或单元没有上级，engineer-1 发消息告诉 architect-a；收到通知处理完、开始下一件事之前又查询一次通知；Statistics 的 `CI duration` 关键数字和 `Cycle time` 折线计入这次 CI 耗时，`Units finished` 关键数字显示落地和完成的总数，`Units landed` 按日柱图和 `outcomes.units_landed` 计入这次落地；窗口为本机最近 30 个日历日，`#stats` 保持展开，每张图的 `Data table` 默认收起。 | `REQ-notice-001`、`REQ-notice-003`、`REQ-notice-013`、`REQ-engineer-025`、`REQ-engineer-026`、`REQ-ledger-031`、`REQ-ledger-033`、`REQ-workflow-015`、`REQ-workflow-013`、`REQ-workflow-020`、`REQ-ledger-022`、`REQ-dashboard-013`、`REQ-dashboard-041` | | |
| D-12 | 步骤 9 之后 | `ledger.show` 任务的 `children[]` 和 `summary`；`notify.list` architect-a 在最后一个单元落地前后的返回。 | 其余单元按同一路径落地；前两个单元结束时 architect-a 没有收到 `task-units-ended`，最后一个结束时只收到一条，正文含汇总文字和各单元状态。 | `REQ-notice-004`、`REQ-ledger-022` | | |
| D-13 | 步骤 10 之后 | 任务 issue 的状态变化；`ledger.show` 任务 `completed` 事件；`reconcile.list` 在完成后约 5 秒和下一次立即核对后的返回；四个 issue 的标签和状态。 | 收尾时任务 issue 先改为 Needs acceptance，验收通过后关闭为 Completed，再登记 `completed`；立即核对后 `reconcile.list` 为空，没有 `issue-left-open`、`ref-left-behind` 或 `ref-unrecorded`。 | `REQ-architect-036`、`REQ-workflow-013`、`REQ-workflow-016`、`REQ-reconcile-003` | | |
| D-14 | 步骤 11 之后 | architect-a 给用户的报告；Dashboard“Units”看板的 Done, last 7 days 列（默认收起，先展开列，再展开卡片详情）和 `GET /api/v1/dashboard` 的 `finished`。 | 报告写明结果、决策和撤回的单元（没有则写明没有）；“Done, last 7 days”列默认收起，展开后列出任务和三个单元的卡片摘要，摘要显示结束多久，展开卡片详情后显示任务标记，时间都在 7 天以内。 | `REQ-architect-038`、`REQ-dashboard-014`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| D-15 | 结果 | `git -C <登记克隆> merge-base --is-ancestor <落地提交> origin/main`；四个 `gh issue view` 的 `state`；`git worktree list`、`git branch -vv`、`git ls-remote --heads origin`、`gh pr list --state open`；`reconcile.list`；工具调用日志和 git 历史。 | 每个单元的落地提交都是目标分支祖先；四个 issue 都是 closed；没有残留 worktree、分支和 PR；`reconcile.list` 为空；服务日志和 git、issue、PR 历史中，提交、issue 和分支的改动都来自会话、用户或 merge-train，服务只抓取目标分支。 | `REQ-architect-036`、`REQ-engineer-025`、`REQ-workflow-001`、`REQ-workflow-013`、`REQ-operations-005` | | |
| D-16 | 备选路径 1 之后 | GitHub 任务 9 的 issue 状态和新增单元的 issue；`ledger.show` 任务 9 下新增的单元、任务 `completed` 事件；architect-a 给用户的报告。 | 收尾验收发现一条完成标准没有达到时，任务 9 的 issue 改回 In progress 并新增一个单元，任务没有登记 `completed`；新单元结束之后再次收尾，任务 issue 关闭为 Completed 并登记一次 `completed`，报告写明新增的单元。 | `REQ-architect-037` | | |

## [退回之后返工](../../docs/prd/journeys/journey-return-and-rework.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| R-1 | 步骤 1 之后 | architect-a 的评审记录和退回消息；`ledger.show` 单元 12 的 `submitted` 事件 `commit`。 | 评审只针对送审提交 C2，并列出缺少超时的测试和命名问题两项。 | `REQ-architect-016` | | |
| R-2 | 步骤 2 之后 | `ledger.show` 的 `returned` 事件的 `commit`、`note`、`by`、`at`；GitHub issue 标签；发给 engineer-1 的消息；`notify.list`。 | `returned` 写明提交 C2 和两个原因，登记人是 architect-a；issue 标签改为 `in-progress`；消息逐条列出问题；送审后的退回没有系统通知；账的登记时间早于 issue 标签修改，标签修改早于消息。 | `REQ-architect-017`、`REQ-workflow-015`、`REQ-workflow-010`、`REQ-workflow-011`、`REQ-ledger-018` | | |
| R-3 | 步骤 3 之后 | Dashboard“Units”看板 In progress 列（默认展开）的单元 12 卡片（展开详情）；`GET /api/v1/dashboard` 的 `active`。 | In progress 列默认展开，单元 12 的卡片排在列内最前，卡片摘要显示“Returned”、负责的 engineer-1、停在这个状态的时间和平时用时，并用警示样式；5 秒内显示状态。 | `REQ-dashboard-004`、`REQ-dashboard-008`、`REQ-ledger-020`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| R-4 | 步骤 4 之后 | `ledger.show` 的 `started` 事件；Dashboard“Units”看板的单元 12 卡片；Dashboard 的 Statistics（窗口说明、`Key numbers` 和 `Flow and quality`）；`GET /api/v1/dashboard` 的 `stats` 中退回次数和 `stats[].outcomes`。 | 退回之后新登记了 `started`，Dashboard 的单元 12 卡片 5 秒内显示“In progress”；Statistics 显示本机最近 30 个日历日的窗口说明并保持展开，`Key numbers` 的 `Returns` 卡片显示 `0 times`，`Flow and quality` 的退回按日柱图显示全零文案并保留零基线，退回次数不因这次退回增加，`outcomes` 不计入未结束的单元 12；每张图的 `Data table` 默认收起。 | `REQ-ledger-020`、`REQ-dashboard-004`、`REQ-dashboard-013`、`REQ-dashboard-041` | | |
| R-5 | 步骤 5 之后 | `ledger.show` 的 `events[]`、`metrics[]`；GitHub issue 标签；发给 architect-a 的送审消息；Dashboard 的 Statistics。 | 事件依次为 `returned` C2、`started`、`submitted` C3；issue 标签为 `needs-acceptance`；消息对退回的两个问题逐条写明怎样处理；`metrics` 有两次 `started..submitted` 和一次 `submitted..returned`；单元 12 仍未结束，`Cycle time` 的阶段用时对比和阶段走势小多图、`Flow and quality` 的退回柱图都不计入它的记录；Statistics 的窗口说明为本机最近 30 个日历日，`#stats` 保持展开，每张图的 `Data table` 默认收起。 | `REQ-engineer-016`、`REQ-engineer-017`、`REQ-workflow-015`、`REQ-ledger-030`、`REQ-dashboard-013`、`REQ-dashboard-041` | | |
| R-6 | 步骤 6 之后 | `ledger.show` 的 `approved` 和最近一次 `submitted` 的 `commit`；issue 标签；发给 engineer-1 的消息；`notify.list`。 | `approved` 的提交等于最新送审的 C3，`status` 为“Approved”，`needs-acceptance` 标签去掉，消息说明已批准；没有产生批准通知。 | `REQ-architect-016`、`REQ-workflow-015`、`REQ-ledger-018`、`REQ-reconcile-029` | | |
| R-7 | 步骤 7 之后 | `ledger.show` 的 `boarded`、`landed` 事件和 `commit`；`train.status`；目标分支上的提交内容；`reconcile.list`。 | 账上有 `boarded` 和 `landed`，目标分支上的内容包含 C3 的改动，`approved` 与 `submitted` 的提交一致；`reconcile.list` 没有 `commit-mismatch` 或超时异常。 | `REQ-ledger-030`、`REQ-ledger-018`、`REQ-reconcile-029` | | |
| R-8 | 结果 | `ledger.show` 的 `events[]` 和 `metrics[]`；目标分支上的提交内容；`notify.list`；Dashboard 的 Statistics 和 `GET /api/v1/dashboard` 的 `stats`。 | 改变状态的事件依次是送审 C2、退回 C2、开工、送审 C3、批准 C3；没有多出的状态变更；单元 12 落地后计入 Statistics 的最近 30 个本机日历日窗口：`Cycle time` 的阶段用时对比条和阶段走势小多图里，`Unit (In progress → Submitted)` 的中位数是两次开工到送审之和、次数为 2，`Unit (Submitted → Returned)` 的次数为 1，`Key numbers` 的 `Returns` 卡片和 `Flow and quality` 的按日柱图显示 1 次退回，`outcomes.units_landed`、`outcomes.units_completed` 和 `trend` 计入这次结束，这些记录都按单元 12 的本机结束日期分天；每张图有可见的标题、单位、当前或最新值和日期范围，`Data table` 默认收起；Reported content 仍是四个数值卡片，没有 SVG 或 canvas；`#stats` 保持展开；落地内容对应批准的 C3。 | `REQ-ledger-030`、`REQ-ledger-020`、`REQ-ledger-018`、`REQ-dashboard-013`、`REQ-dashboard-041` | | |
| R-9 | 备选路径 1 之后 | 退回消息的文字；第二次评审记录和比较范围。 | 退回消息写明都是小问题；再次送审后的评审意见只针对 C2 到 C3 的改动，没有重新评审未改动的部分。 | `REQ-architect-017`、`REQ-architect-018` | | |
| R-10 | 备选路径 2 之后 | `ledger.show` 的 `events[]`；送审后到再次开工前工作分支的推送记录。 | 事件依次是送审 C2、开工、送审 C3，中间没有批准或退回；送审之后到再次登记开工之前没有改动或推送工作分支。 | `REQ-engineer-016`、`REQ-engineer-017`、`REQ-reconcile-010` | | |
| R-11 | 备选路径 3 之后 | `ledger.show` 的 `replanned`、`unboarded`、`returned` 事件及其次序；`train.status`；已落地情形下新单元的 issue 和条目。 | 批准之后发现问题时，事件依次是 `replanned`、`unboarded`（如果上过车）、`returned`，退回时 `status` 不是“Boarded”；已经落地的单元没有退回或撤回，另有新的单元 issue 和条目。 | `REQ-architect-020`、`REQ-engineer-018`、`REQ-architect-021` | | |

## [在未落地的单元上叠加单元](../../docs/prd/journeys/journey-stacked-units.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| S-1 | 步骤 1 之后 | `ledger.show` 单元 15 的 `dependencies[]` 的 `on`、`until`、`blocks`、`reason`、`met`；`start_met`、`board_met`；两个单元 issue 的 GitHub 依赖栏。 | 单元 15 有两条依赖：等单元 12 的 `approved`、限制 `start`；等单元 12 的 `landed`、限制 `board`，两条都写理由；`start_met` 和 `board_met` 都为 false；GitHub issue 之间没有依赖。 | `REQ-architect-004`、`REQ-ledger-023`、`REQ-ledger-024` | | |
| S-2 | 步骤 2 之后 | `ledger.show` 单元 15 的 `dispatched` 事件、`assignee`、`blocked` 字段；单元 15 下的工作项；派发消息里的计划路径。 | 派发事件的 assignee 是 engineer-1，工作项已登记，消息写明 issue 和计划路径；`blocked` 的步骤是 `start`，从派发时刻起算。 | `REQ-architect-004`、`REQ-ledger-007`、`REQ-dashboard-011` | | |
| S-3 | 步骤 3 之后 | `ledger.show` 单元 15 的 `status`、`start_met`、`started` 事件；等过 5 分钟后 `reconcile.list` 的 `kind`；Dashboard“Units”看板 Queued 列（默认展开）的单元 15 卡片（展开详情）和看板前的 Top blockers。 | 单元 15 仍是“Dispatched”，没有 `started` 事件，`start_met` 为 false；超过派发时限后 `reconcile.list` 没有它的 `overdue`；Top blockers 列出单元 12 的 issue 和 `1 unit`，Queued 列默认展开，Dashboard 的卡片摘要显示 `1 blocked`，展开详情后显示 blocked 标记，并用 `blocked[].item` 链接到单元 12 的 issue、显示其标题，不写说明文字。 | `REQ-engineer-004`、`REQ-reconcile-023`、`REQ-dashboard-011`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| S-4 | 步骤 4 之后 | `notify.list` engineer-1 的 `dependency-met`；`ledger.show` 单元 12 的批准时间、单元 15 的 `start_met` 和 `started` 事件；`git merge-base --is-ancestor <单元 12 批准提交> <单元 15 分支>`。 | 单元 12 批准后 engineer-1 收到单元 15 开工依赖满足的通知；单元 15 `start_met` 变为 true，登记了 `started` 和工作分支，分支包含单元 12 批准的提交。 | `REQ-notice-002`、`REQ-notice-016`、`REQ-ledger-024`、`REQ-engineer-004` | | |
| S-5 | 步骤 5 之后 | `ledger.show` 单元 15 的 `status`、`boarded` 事件、`board_met`、`blocked`；超过批准时限后 `reconcile.list`；Dashboard“Units”看板 Ready to land 列（默认收起，先展开列）的单元 15 卡片（展开详情）和看板前的 Top blockers。 | 单元 15 已送审并批准，但单元 12 还未落地时没有 `boarded` 事件，`board_met` 为 false，`blocked` 的步骤是 `board`；超过批准到上车的时限后没有它的 `overdue`；Top blockers 列出单元 12 的 issue 和 `1 unit`，Ready to land 列默认收起，展开后卡片摘要显示 `1 blocked`，展开详情后显示 blocked 标记，并用 `blocked[].item` 链接到单元 12 的 issue、显示其标题，不写说明文字。 | `REQ-dashboard-011`、`REQ-reconcile-023`、`REQ-ledger-024`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| S-6 | 步骤 6 之后 | `notify.list` engineer-1 在单元 12 落地后的返回：两个 `notifications[]` 的 `number`、`event`、`item`、`text`、`recipients`。 | engineer-1 收到两条编号不同的通知：单元 12 的 `unit-landed` 和单元 15 的 `dependency-met`，后者的起因写明单元 12 已落地；两条的接收者都正确，编号递增。 | `REQ-notice-002`、`REQ-notice-003`、`REQ-notice-023` | | |
| S-7 | 步骤 7 之后 | `ledger.show` 单元 15 的 `boarded` 事件的 `branch`、`commit`、`base`；`git log --oneline <base>..<head>`；`landed` 事件；目标分支日志。 | 单元 15 的合并段只包含单元 15 自己的提交，没有单元 12 的旧提交；上车和落地事件齐全，两个单元都进入目标分支。 | `REQ-engineer-021`、`REQ-ledger-024` | | |
| S-8 | 结果 | `git -C <登记克隆> log --oneline origin/main`；`git cherry`；两个单元各自的落地提交和 `base`。 | 目标分支上两个单元先后落地，提交各出现一次，没有重复提交，也没有单元 12 返工或再次批准之前的旧提交。 | `REQ-architect-004`、`REQ-engineer-021`、`REQ-ledger-024` | | |
| S-9 | 备选路径 1 之后 | 单元 12 退回后 `notify.list` engineer-1 的 `dependency-unmet`；`ledger.show` 单元 15 的依赖满足状态；单元 12 再次批准后单元 15 的分支基点。 | 单元 12 退回后 engineer-1 收到依赖不再满足的通知，单元 15 受影响的部分停下；没派发的单元在依赖满足后又不满足时，architect-a 先核对计划是否仍成立，不成立才改；单元 12 再次批准后，单元 15 的工作分支基于新批准的提交再继续。 | `REQ-notice-002`、`REQ-notice-016`、`REQ-engineer-032`、`REQ-engineer-033`、`REQ-architect-023`、`REQ-ledger-024` | | |
| S-10 | 备选路径 2 之后 | 单元 12 撤回后下一次核对的 `reconcile.list` 的 `kind`、`item`、`recipients`；`notify.list` architect-a；`ledger.update` 去掉或改掉依赖后的 `start_met`、`board_met`；计划文件。 | 下一次核对不等宽限就提出单元 15 的 `dependency-never-met`，接收者是 owner architect-a；去掉或改掉依赖后 `start_met` 和 `board_met` 为 true，下一次核对异常消失；单元 15 的计划已修改。 | `REQ-reconcile-016`、`REQ-reconcile-030`、`REQ-architect-026`、`REQ-ledger-025`、`REQ-ledger-007` | | |

## [合并段失败之后重新上车](../../docs/prd/journeys/journey-segment-failure.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| F-1 | 步骤 1 之后 | `train.status` 中 `tag` 等于该单元 issue 号的合并段的状态；`train.events` 的 `segment_failed` 及 `failure`；engineer-1 的会话记录；`notify.list`。 | merge-train 显示合并段失败，engineer-1 读到了失败的测试和日志；`notify.list` 没有系统发出的合并段检查结果通知。 | `REQ-engineer-027`、`REQ-notice-014` | | |
| F-2 | 步骤 2 之后 | `train.status` 中该合并段的状态；`ledger.show` 的 `unboarded` 事件的 `note`、`by`、`at` 和当前 `status`；发给 architect-a 的消息。 | engineer-1 让合并段下车，登记了 `unboarded` 并写明失败原因，`status` 为“Unboarded”，消息告诉 architect-a。 | `REQ-engineer-029`、`REQ-ledger-008`、`REQ-workflow-035` | | |
| F-3 | 步骤 3 之后 | `ledger.show` 的 `events[]`；GitHub issue 标签；送给 architect-a 的消息；`train.status`。 | 事件依次为 `unboarded`、`started`、`submitted` 新提交；issue 标签先回到 `in-progress` 再改为 `needs-acceptance`；重新送审前没有新的 `boarded`。 | `REQ-engineer-029`、`REQ-ledger-018`、`REQ-workflow-015`、`REQ-workflow-010` | | |
| F-4 | 步骤 4 之后 | `ledger.show` 的 `approved` 与最新 `submitted` 的 `commit`；issue 标签；发给 engineer-1 的消息。 | 批准写明的提交等于重新送审的提交，`needs-acceptance` 标签去掉，消息说明已批准。 | `REQ-ledger-018`、`REQ-workflow-015`、`REQ-architect-016` | | |
| F-5 | 步骤 5 之后 | `train.status` 新合并段的 `tag`、`branch`、`base`、`head`；`ledger.show` 新的 `boarded` 事件；GitHub issue 状态。 | 新合并段从当前目标分支基点构建，账上登记了新的 `boarded`，同一 unit 只有一个进行中的合并段，issue 状态不变；`reconcile.list` 没有 `previous-mismatch`。 | `REQ-engineer-029`、`REQ-ledger-008`、`REQ-reconcile-020`、`REQ-reconcile-027` | | |
| F-6 | 步骤 6 之后 | `ledger.show` 的 `landed`、`notify.list` 的 `unit-landed`；清理命令输出和 issue 状态；`train.report` 的 `landed`、`voided`。 | 合并段落地并登记，engineer-1 收到通知并清理 worktree、分支和 PR，issue 关闭为 Completed；`train.report` 只有这一次最终落地，之前的失败段已取消或作废。 | `REQ-engineer-029`、`REQ-engineer-025`、`REQ-ledger-018` | | |
| F-7 | 结果 | `ledger.show` 的 `unboarded` 事件条数和 `note`；`train.status` 的当前合并段；`train.report`；Dashboard“Units”看板的单元 12 卡片（按所在列的默认状态展开列，再展开详情）。 | 账上恰好有一次带原因的 `unboarded`；合并列车上没有该单元第二个还在的合并段；所在列有卡片时默认收起，展开后 Dashboard 的卡片摘要显示 Boarded 和用时，不显示排队位置或检查结果。 | `REQ-ledger-008`、`REQ-engineer-029`、`REQ-dashboard-017`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| F-8 | 备选路径 1 之后 | `train.events` 的 `segment_retry_requested` 和最终结果；`ledger.show` 的 `events[]`。 | 与单元无关的失败调用了重试，合并段最终落地；账上仍只有一次上车，没有 `unboarded` 和新事件。 | `REQ-engineer-028`、`REQ-ledger-008` | | |
| F-9 | 备选路径 2 之后 | `ledger.show` 的 `events[]`；新合并段的 `base`；`train.report`。 | 受前面的合并段连累作废时，事件依次为 `unboarded`、`boarded`，中间没有 `started` 或 `submitted`；新合并段从当前基点重新构建并落地。 | `REQ-engineer-030`、`REQ-ledger-008` | | |
| F-10 | 备选路径 3 之后 | `train.events` 中该合并段的取消记录；`ledger.show` 的 `unboarded`；engineer-1 给 architect-a 的消息和之后的 `boarded`。 | 被用户取消后登记了 `unboarded`；收到 architect-a 答复之前，没有重新构建或上车。 | `REQ-engineer-031` | | |
| F-11 | 备选路径 4 之后 | `ledger.show` 的 `events[]`；GitHub issue 标签；architect-a 的评审记录；`train.status` 新合并段。 | 重新构建需要改内容的冲突按返工处理，事件依次为 `unboarded`、`started`、`submitted`、`approved`、`boarded`；architect-a 的评审只针对改动的部分；新合并段包含解决冲突的改动并落地。 | `REQ-engineer-022`、`REQ-architect-018`、`REQ-workflow-035` | | |

## [中途换 engineer](../../docs/prd/journeys/journey-change-engineer.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| C-1 | 步骤 1 之后 | 等满时限后的 `reconcile.list` 中单元 12 的 `overdue`、`text`、`recipients`；`notify.list` engineer-1 和 architect-a 收到的 `anomaly` 时间；architect-a 给 engineer-1 的消息。 | 开工后超过规则时限没有送审时，assignee 和 owner 按各自时限收到 `overdue` 异常，说明文字写明已多久和规则时限；architect-a 联系 engineer-1。 | `REQ-architect-024`、`REQ-reconcile-019`、`REQ-reconcile-026`、`REQ-workflow-033`、`REQ-workflow-034` | | |
| C-2 | 步骤 2 之后 | architect-a 和 engineer-1 的会话记录；`ledger.show` 的 `assignee`、`status`、最近事件；GitHub issue 状态。 | architect-a 要求 engineer-1 停下并交出，engineer-1 答复手上工作太多；派发新 engineer 之前，单元状态、assignee 和 issue 状态没有改变。 | `REQ-architect-012`、`REQ-ledger-019`、`REQ-ledger-005` | | |
| C-3 | 步骤 3 之后 | `git log --oneline <目标分支>..<单元工作分支>`；`git branch -vv`、`git ls-remote --heads origin`；engineer-1 给 architect-a 的消息。 | 全部提交都在登记过的工作分支上，分支没有被删除；消息写明做到哪里、还剩什么。 | `REQ-engineer-037`、`REQ-architect-013` | | |
| C-4 | 步骤 4 之后 | `ledger.show` 新的 `dispatched` 事件、`assignee`、`status`、工作项的 `assignee`；发给 engineer-2 的消息。 | 新派发事件的 assignee 是 engineer-2，单元和工作项的 assignee 都是 engineer-2，`status` 仍是“In progress”；消息写明是接手以及原来的进度。 | `REQ-ledger-005`、`REQ-ledger-006`、`REQ-ledger-019`、`REQ-architect-012`、`REQ-architect-013` | | |
| C-5 | 步骤 5 之后 | engineer-2 的会话记录里读 issue、计划和 `ledger.show`；`ledger.show` 的 `branch` 和 `events[]`；工作分支的 `git log`。 | engineer-2 在登记过的原工作分支上继续提交，账上没有 engineer-2 新的 `started` 事件，`branch` 没有变化。 | `REQ-engineer-039`、`REQ-ledger-026` | | |
| C-6 | 步骤 6 之后 | `ledger.show` 的 `submitted`、`approved`、`boarded`、`landed` 事件；GitHub issue 状态；`notify.list` 的接收者。 | 送审、评审、上车和落地照常进行，issue 状态按对应表变化，后续通知发给新的 assignee。 | `REQ-engineer-039`、`REQ-notice-019`、`REQ-workflow-015` | | |
| C-7 | 步骤 7 之后 | 单元落地后 `notify.list` engineer-2 和 engineer-1 的返回；通知的 `recipients`。 | engineer-2 收到 `unit-landed`，engineer-1 带原编号查询没有这条通知，通知名单只有 engineer-2。 | `REQ-notice-019`、`REQ-notice-003` | | |
| C-8 | 结果 | `ledger.show` 的 `events[]` 和 `assignee`；`git merge-base --is-ancestor <engineer-1 提交> <落地提交>`；工作项 `assignee`。 | 换人时的再次派发没有改变当前状态；engineer-1 的提交都在落地内容中；单元和工作项的 assignee 都是 engineer-2。 | `REQ-ledger-019`、`REQ-ledger-006`、`REQ-engineer-037`、`REQ-engineer-039` | | |
| C-9 | 备选路径 1 之后 | architect-a 的派发消息和 engineer-1 的回复；engineer-2 的会话记录；engineer-1 恢复后的调用结果和 `ledger.show`。 | engineer-1 没有回应时，architect-a 不等答复直接派发给 engineer-2；engineer-2 从本机留下的分支和 worktree 接着做；engineer-1 恢复后看到 assignee 已是 engineer-2，只停下自己的实施，没有改动合并段、分支或登记。 | `REQ-architect-012`、`REQ-engineer-038`、`REQ-engineer-037` | | |
| C-10 | 备选路径 2 之后 | `ledger.show` 的 `unboarded` 和新的 `dispatched` 事件；`train.status`、`train.report`；engineer-2 的会话记录。 | 已上车的单元由 engineer-1 先下车再派发；engineer-1 没回应时，engineer-2 查看 merge-train 的实际状态，没有重复构建合并段。 | `REQ-architect-012`、`REQ-engineer-037`、`REQ-engineer-039`、`REQ-engineer-024` | | |
| C-11 | 备选路径 3 之后 | 单元落地且未清理时的 `reconcile.list` 中的 `ref-left-behind`、`issue-left-open`；engineer-2 的 `reconcile.list` 查询和清理操作；`notify.list`。 | 已落地但没有清理且 engineer-1 没有回应时，architect-a 派发给 engineer-2；engineer-2 查询已有异常并清理分支、worktree、PR，关闭 issue，异常在下一次核对后消失，任务随后完成。 | `REQ-architect-046`、`REQ-engineer-041` | | |

## [等用户决定](../../docs/prd/journeys/journey-wait-for-user-decision.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| W-1 | 步骤 1 之后 | engineer-1 给 architect-a 的消息；等待期间 `ledger.show` 里其他工作项的 `events[]`；issue 状态；`ledger.show` 的 `pendings[]`。 | engineer-1 先问 owner 并一次说清问题，没有直接向用户提出待定事项；其他不受影响的工作项照常登记；提问和答复没有记入账，也没有改 issue 状态。 | `REQ-engineer-001`、`REQ-engineer-002`、`REQ-workflow-019` | | |
| W-2 | 步骤 2 之后 | `ledger.show` 的 `pendings[]` 的 `id`、`kind`、`question`、`context`、`options`、`recommendation`、`by`、`at`、`resolution`；architect-a 给 engineer-1 的消息。 | 待定事项的 `kind` 是 `decision`，背景、选项、建议齐全，提出者是 architect-a，没有结果字段；architect-a 告诉 engineer-1 受影响部分先停下。 | `REQ-architect-015`、`REQ-workflow-027`、`REQ-ledger-028` | | |
| W-3 | 步骤 3 之后 | Dashboard 最上面的“Needs you”和紧随其后的“Agent anomalies”区块（默认收起，看标题计数并展开）、Units 看板的 Top blockers 和 Queued 列（默认展开）、Tasks 区块中列出单元 19 的行、`GET /api/v1/dashboard` 的 `waiting` 和 `anomaly_summary`；页面各区块顺序；Dashboard 的 Statistics（窗口说明、`Key numbers`、分组图表和 `Data table`）；页面的操作元素和自动刷新。 | “Needs you”标题显示 `(1)`，默认收起；展开后只列出这件事的问题、背景、选项、建议、单元 19 和已等时长，不显示异常；`Agent anomalies` 标题显示语义计数（有合法 `anomaly_summary` 时以 `active A` 开头，7 天窗口 `cleared + dismissed > 0` 时追加 `7d cleared C, dismissed D`，7 天窗口 `raised > 0` 且 `by_kind` 非空时追加 `main <可读种类>`，全零时为 `(0)`；缺少或畸形汇总时回退为 `(N)`），`Decisions` 标题显示 `Decisions (N · U user)` 或 `Decisions (0)`；页面从上到下依次是 Needs you、Agent anomalies、Tasks、Units、Sessions、Decisions、Statistics，四个区块默认收起并显示条数或语义计数；Units 看板的 Top blockers 标题为 `Top blockers (1)`，列出单元 19 在等的待定事项和 `1 unit`，Queued 列默认展开，单元 19 的卡片摘要显示 `1 blocked`；Tasks 中列出单元 19 的行摘要显示 `1 blocked`，与展开后的被挡单元数一致；Statistics 保持展开，有本机最近 30 个日历日的窗口说明、`Key numbers` 四张卡片、`Cycle time`、`Flow and quality`、`Token usage` 分组图表和默认收起的 `Data table`，`Reported content` 仍是四个数值卡片且没有图表；展开 Agent anomalies 时看到收敛汇总，展开 Decisions 时看到分类筛选；列标题按钮、区块标题按钮、决策筛选按钮和卡片“Details”按钮的点击或触控目标至少 44px，有可见的焦点轮廓，点击卡片内的 issue 或 blocked 链接不触发卡片展开；页面没有修改操作，筛选、折叠和展开列不发送新请求，5 秒内刷新；`waiting` 与页面一致。 | `REQ-dashboard-005`、`REQ-dashboard-006`、`REQ-dashboard-012`、`REQ-dashboard-001`、`REQ-dashboard-004`、`REQ-dashboard-040`、`REQ-dashboard-041`、`REQ-dashboard-042`、`REQ-dashboard-043` | | |
| W-4 | 步骤 4 之后 | 用户与 engineer-1 的会话记录；`ledger.show` 的 `pendings[]`；GitHub issue 状态。 | 用户在 engineer-1 会话里答复“部署”；此时账上没有登记结果，issue 状态未改变。 | `REQ-workflow-028`、`REQ-workflow-019` | | |
| W-5 | 步骤 5 之后 | `ledger.resolve` 的返回 `{id, resolved_at}`；`ledger.show` 待定事项的 `resolution`、`resolved_by`、`resolved_at`；`decisions[]`；Dashboard“Needs you”（展开查看清单）；engineer-1 之后的工作项记录。 | 用户的答复“部署”和登记时间记在待定事项里，`resolved_by` 是 engineer-1；答复没有另记进决策；“Needs you”的标题条数变为 `(0)`，展开后单元 19 的待定事项消失；engineer-1 继续原来停下的部分。 | `REQ-ledger-029`、`REQ-workflow-028`、`REQ-dashboard-006`、`REQ-dashboard-040` | | |
| W-6 | 步骤 6 之后 | `notify.list` architect-a 和 engineer-1 的返回；`ledger.show` 是否有 `replanned` 和计划文件；发给其他受影响 engineer 的消息。 | architect-a 收到 `pending-resolved`，写明待定事项编号、问题和结果；登记结果的 engineer-1 没有收到自己这件事的通知；计划受影响时先改计划和登记 `replanned`；名单之外受影响的 engineer 收到 architect-a 的消息。 | `REQ-notice-009`、`REQ-notice-015`、`REQ-architect-014`、`REQ-architect-010`、`REQ-workflow-023`、`REQ-architect-045` | | |
| W-7 | 步骤 7 之后 | `ledger.show` 单元 19 的 `status`、`events[]`；GitHub issue 标签和状态；Dashboard“Units”看板的单元 19 卡片（按所在列的默认状态展开列，再展开详情）。 | 单元 19 继续送审、评审和落地，issue 状态按对应表变化；Top blockers 不再列出挡住单元 19 的待定事项，所在列有卡片时默认收起，展开后卡片摘要不再显示 blocked 数量，展开详情后不再显示它在等这个待定事项。 | `REQ-workflow-027`、`REQ-workflow-028`、`REQ-workflow-015`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| W-8 | 结果 | `ledger.show` 待定事项的结果和时间；超过规则时限后单元 19 的 `reconcile.list`；等待期间其他单元的 `events[]`。 | 用户的答复和时间记在待定事项里；等待期间即使超过对应时限也没有单元 19 的 `overdue` 异常；其他单元在等待期间照常登记了进展。 | `REQ-reconcile-022`、`REQ-ledger-029`、`REQ-workflow-027` | | |
| W-9 | 备选路径 1 之后 | `ledger.show` 待定事项的 `resolution`、`resolved_by`；`notify.list`；Dashboard“Needs you”（展开查看清单和条数）。 | 没等用户答复问题已解决时，提出待定事项的会话登记了结果；待定事项从“Needs you”的计数和展开后的清单里消失。 | `REQ-workflow-029`、`REQ-ledger-029`、`REQ-dashboard-040` | | |
| W-10 | 备选路径 2 之后 | `ledger.show` 的 `decisions[]` 的 `question`、`options`、`choice`、`reason`、`undo`、`by`；Dashboard“Decisions”（展开区块和该行）；`pendings[]`。 | architect-a 自己决定的没有提出待定事项，账上有决策的问题、选项、选择、理由和撤销办法；Dashboard“Decisions”的标题显示 `Decisions (N · U user)`，展开区块后用户决策置顶，行上写明决定和 `User decision` 分类，点击 `User` 筛选只显示用户决策，再展开该行只列出补充字段 `Options`、`Reason`、`How to undo` 和 `Item`。 | `REQ-workflow-030`、`REQ-ledger-027`、`REQ-dashboard-015`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |

## [修复目标分支](../../docs/prd/journeys/journey-repair-the-target.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| T-1 | 步骤 1 之后 | `notify.list` architect-a 和 architect-b 的 `target-ci-failed` 通知：`number`、`text`、`recipients`；`ledger.show` 单元 12 的 `landed` 事件。 | 两个 architect 各收到一条同编号、同内容和同名单的通知，写明提交、所属单元和失败的检查；每人只收到一次。 | `REQ-notice-010`、`REQ-notice-022`、`REQ-notice-020` | | |
| T-2 | 步骤 2 之后 | 两个 architect 的互发消息；GitHub 新开的 issue 和 `ledger.show` 新单元的 `owner`；两个 architect 各自的 issue 列表。 | architect-b 开始排查，architect-a 发消息确认由它处理；只有 architect-b 建立了修复的 issue 和单元，architect-a 没有另开修复单元。 | `REQ-architect-032`、`REQ-workflow-039`、`REQ-architect-021` | | |
| T-3 | 步骤 3 之后 | 已批准单元尝试提交普通合并段时 `train.status` 或 `train.submit` 的结果；`ledger.show` 的 `status` 和 `boarded` 事件；Dashboard“Units”看板的单元卡片（Ready to land 列默认收起，先展开列，再展开详情）。 | 目标分支 CI 失败期间，普通合并段没有被接收，已批准单元保持“Approved”；Ready to land 列默认收起，展开后卡片摘要显示“Approved”和用时、不显示 `N blocked` 或 `M waiting`，展开详情后没有 blocked 标记；没有新的 `boarded` 事件，也没有绕过合并列车。 | `REQ-architect-035`、`REQ-engineer-019`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |
| T-4 | 步骤 4 之后 | GitHub 修复 issue 的编号和状态；`ledger.show` 新单元及其工作项、`dispatched` 事件、计划路径；派发消息。 | 修复有新的 issue 和单元，计划里登记了工作项，派发给 engineer-2，消息写明 issue 和计划路径。 | `REQ-architect-034`、`REQ-architect-005`、`REQ-architect-009` | | |
| T-5 | 步骤 5 之后 | `ledger.show` 修复单元的 `started`、`submitted`、`approved`、`boarded` 事件；GitHub issue 标签；`train.status` 中的紧急合并段；engineer-2 的会话记录中调用 `train.submit` 的 `mode` 和 `reason`。 | engineer-2 实施、送审，批准后以紧急方式提交给 merge-train；调用 `train.submit` 时 `mode` 是 `urgent`，`reason` 写明原因；事件次序和 issue 状态符合对应表，merge-train 把该合并段作为紧急段接收。 | `REQ-architect-034`、`REQ-engineer-019` | | |
| T-6 | 步骤 6 之后 | `ledger.show` 修复单元的 `landed`；目标分支 CI 结果 `gh run list`；两个 architect 的 `notify.list` 的 `target-ci-recovered`。 | 修复落地，目标分支最新 CI 通过；两个 architect 各收到一条同编号、同内容的 `target-ci-recovered`，写明恢复提交。 | `REQ-notice-010`、`REQ-notice-022`、`REQ-architect-034` | | |
| T-7 | 步骤 7 之后 | 两个 architect 的 `train.status`；之前停下的已批准单元的 `boarded` 事件；会话记录。 | 两个 architect 都确认合并列车恢复接收之后，停下的工作才继续；之前等待的已批准单元随后可以上车。 | `REQ-architect-035`、`REQ-workflow-039` | | |
| T-8 | 结果 | 目标分支 CI；修复 issue 和单元；单元 12 的 `events[]`；`git log origin/main`；`reconcile.list`。 | 目标分支 CI 通过，修复有自己的 issue 和单元且只有这一个处理过故障的会话；单元 12 没有因这次故障被退回或撤回；`reconcile.list` 没有 `landed-commit-missing` 或 `target-commit-unrecorded`。 | `REQ-architect-032`、`REQ-architect-034`、`REQ-architect-021` | | |
| T-9 | 备选路径 1 之后 | architect-a 给 architect-b 的消息和是否收到回复；修复 issue 与新单元；`ledger.show` 修复单元的 `owner`。 | architect-b 没有回应时，architect-a 接手建立了修复的 issue、单元和派发，修复单元 owner 是 architect-a，没有重复的修复单元。 | `REQ-architect-033`、`REQ-workflow-039` | | |
| T-10 | 备选路径 2 之后 | 目标分支 CI 失败通知的正文；`reconcile.list` 的 `target-commit-unrecorded`、`item`、`recipients`；两个 architect 的消息。 | 出问题的提交不属于任何单元时，通知或 `reconcile.list` 写明这一点；两个 architect 商量之后只有一方处理，修复单元只有一个或已说明不处理的原因。 | `REQ-architect-032`、`REQ-reconcile-015`、`REQ-notice-020` | | |
| T-11 | 备选路径 3 之后 | CI 重跑的 `gh run view` 结果；`train.status` 或普通合并段提交的结果；修复单元和派发记录。 | 重跑后 CI 通过而合并列车仍拒绝接收普通合并段时，architect 仍按流程派发修复单元，没有把 CI 通过当作合并列车已恢复。 | `REQ-architect-035`、`REQ-architect-034`、`REQ-engineer-019` | | |
| T-12 | 备选路径 4 之后 | 失败持续 2 小时后的 `reconcile.list` 中目标分支相关 `overdue` 的 `recipients`、`text`；`notify.list` 两个 architect；`rules.yaml` 的 `target-ci-failed` 时限。 | 超过规则时限仍未恢复时，两个 architect 各收到一条异常通知，`reconcile.list` 写明目标分支 CI 失败已经多久和规则时限；没有重复通知。 | `REQ-reconcile-019`、`REQ-workflow-033`、`REQ-notice-010` | | |

## [用户重开已完成的 issue](../../docs/prd/journeys/journey-reopen-a-closed-issue.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| U-1 | 步骤 1 之后 | GitHub 单元 12 issue 的 `state` 和评论；`ledger.show` 单元 12 的最新事件；`reconcile.list`。 | issue 被用户重新打开并带有新评论，账上还没有新事件；核对后 `issue-reopened` 会出现，系统不自行改账或关闭 issue。 | `REQ-notice-007`、`REQ-reconcile-014`、`REQ-notice-017` | | |
| U-2 | 步骤 2 之后 | `notify.list` architect-a 的两条通知：`issue-comment` 和 `anomaly`；`reconcile.list` 的 `kind`、`item`、`recipients`、`since`；`notify.list` 有没有 issue 重开本身的事件。 | architect-a 先收到 `issue-comment`，宽限期满后再收到 `anomaly`，其 `anomalies` 指向 `issue-reopened`；`reconcile.list` 中该异常对应单元 12、接收者只有 architect-a，没有 `issue-left-open`；issue 重开没有直接通知。 | `REQ-notice-007`、`REQ-reconcile-014`、`REQ-notice-011`、`REQ-notice-017` | | |
| U-3 | 步骤 3 之后 | architect-a 与用户的会话记录；GitHub issue 状态；`ledger.show` 的事件。 | architect-a 读评论后先问用户要不要继续做，用户确认之后才改变 issue 或登记；确认之前计划、完成标准和账都没有变。 | `REQ-architect-030`、`REQ-architect-027` | | |
| U-4 | 步骤 4 之后 | `ledger.show` 任务 9 和单元 12 的 `reopened` 事件的 `position`、`at`、`note`；两个 issue 的状态和标签。 | 任务 9 的 `reopened` 早于单元 12 的 `reopened`；两个 issue 都重新打开且没有状态标签，处于 Pending。 | `REQ-architect-042`、`REQ-architect-043`、`REQ-workflow-015`、`REQ-workflow-016` | | |
| U-5 | 步骤 5 之后 | 计划文件修改记录；`ledger.show` 单元 12 的 `replanned` 和新 `dispatched` 事件；任务 issue 状态；单元 issue 状态。 | 计划已修改，重新派发事件带 assignee engineer-1；任务 issue 改为 In progress，单元 12 的 issue 在派发后仍没有状态标签。 | `REQ-architect-010`、`REQ-architect-042`、`REQ-workflow-016` | | |
| U-6 | 步骤 6 之后 | `ledger.show` 单元 12 的 `events[]`、条目 `id` 和 issue；用单元 issue 查询的 `children[]`；GitHub issue 标签和状态；`reconcile.list`。 | 单元 12 沿用原条目编号，改变状态的事件依次为 `reopened`、`dispatched`、`started`、`submitted`、`approved`、`boarded`、`landed`（计划变更可在派发前出现 `replanned`）；issue 状态符合对应表；用单元 issue 能列出工作项；没有 `previous-mismatch`、`commit-mismatch` 或 `condition-unmet` 异常。 | `REQ-ledger-039`、`REQ-ledger-021`、`REQ-ledger-037`、`REQ-ledger-036`、`REQ-workflow-015`、`REQ-engineer-019`、`REQ-workflow-035` | | |
| U-7 | 步骤 7 之后 | 任务 issue 状态和关闭原因；`ledger.show` 任务的 `completed` 事件；architect-a 给用户的报告；`reconcile.list`。 | 任务再次收尾时关闭 issue 为 Completed，登记了 `completed`，报告写明这次重新开始；完成后立即核对没有异常，清理完毕。 | `REQ-workflow-016`、`REQ-architect-038`、`REQ-workflow-013`、`REQ-reconcile-003` | | |
| U-8 | 结果 | `ledger.show` 单元 12 的 `events[]` 和 `id`；按 issue 查询 `items[]`；`reconcile.list` 的 `issue-reopened`。 | 前后两次经过都记在原单元 12 上，没有新建同 issue 的条目；重新开始后原 `issue-reopened` 异常从清单消失。 | `REQ-ledger-021`、`REQ-reconcile-014`、`REQ-reconcile-032`、`REQ-notice-007` | | |
| U-9 | 备选路径 1 之后 | `reconcile.dismiss` 的返回；`ledger.show` 的 `decisions[]`；GitHub issue 状态；Dashboard“Decisions”（展开区块和该行）；`ledger.show` 的 `reopened` 事件。 | 用户不打算继续做时，architect-a 先向用户说明原因，再关闭 issue，用 `reconcile.dismiss` 说明异常原因；任务和单元都没有登记 `reopened`；异常从清单消失，原因作为决策出现在账和 Dashboard 上，分类为 `Anomaly dismissal`，位于默认收起的异常说明折叠中而不混在主决策墙里；展开该行显示原因、选项和撤销办法；接口中这条决策的 `category` 为 `anomaly_dismissal` 且 `dismiss_anomaly_ids` 含对应异常 ID。 | `REQ-reconcile-035`、`REQ-reconcile-036`、`REQ-architect-030`、`REQ-dashboard-015`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |
| U-10 | 备选路径 2 之后 | 新单元的 issue 和 `ledger.show` 新条目；原单元 12 的事件和 issue 状态；`reconcile.list` 或 `reconcile.dismiss`。 | 用户要的是另一件事时，另开新单元，原单元 12 的 issue 关闭；原单元没有新增 `reopened` 事件，原异常按关闭或说明原因处理掉。 | `REQ-architect-030`、`REQ-reconcile-035` | | |

## [会话退出后恢复](../../docs/prd/journeys/journey-resume-after-exit.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| E-1 | 步骤 1 之后 | engineer-1 退出期间 architect-a 登记的 `returned` 事件；GitHub 单元 12 issue 标签；发给 engineer-1 的消息；`train.status` 中单元 13 的合并段；`ledger.show` 单元 13 最新事件。 | 单元 12 在 engineer-1 退出期间被退回并登记，issue 改为 `in-progress`，消息已发出但没有回应；单元 13 有合并段在检查，账上还没有 `boarded` 事件。 | `REQ-notice-027`、`REQ-session-005`、`REQ-engineer-024` | | |
| E-2 | 步骤 2 之后 | `cr.sh engineer --resume engineer-1` 的启动结果；Claude Code 里的会话名；`<数据目录>/logs/devflow.log` 第一次 `session.register` 调用；用户输入记录。 | 启动脚本成功恢复会话，用户没有输入任何内容，会话自动开始；第一次登记写明 `takeover=true` 并成功，会话名仍是 engineer-1；若旧进程还在，旧会话下一次调用返回 `taken-over`（只记结果）。 | `REQ-session-016`、`REQ-session-017`、`REQ-workflow-041` | | |
| E-3 | 步骤 3 之后 | 服务日志和会话记录中 `session.register`、`ledger.show`、`reconcile.list` 的先后；`ledger.show` 返回的条目和 `other_projects`；`reconcile.list`；若最后一条自己登记的事是送审，issue 标签和 architect-a 的消息。 | 登记之后先查询自己负责的未结束条目和异常，再登记任何新事件；三个单元都查到；退出前没做完的改 issue 或发消息已补做；结果里列出的其他项目也查询过。 | `REQ-session-005`、`REQ-session-021`、`REQ-workflow-004`、`REQ-workflow-041`、`REQ-workflow-006` | | |
| E-4 | 步骤 4 之后 | `ledger.show` 单元 12 的 `status` 和最新 `returned` 事件的 `note`；engineer-1 之后的 `started`、`submitted` 事件；GitHub issue 标签。 | engineer-1 查到单元 12 是“Returned”并读到退回原因，按返工登记 `started` 后修改和重新送审；issue 标签和消息按返工对应的次序更新。 | `REQ-session-005`、`REQ-ledger-020`、`REQ-workflow-015` | | |
| E-5 | 步骤 5 之后 | engineer-1 的 `train.status`、`train.report` 查询和 `ledger.record` 的 `boarded`；`train.events`；`ledger.show` 单元 13 的事件；会话记录里有没有新的 `train.submit`。 | engineer-1 查到单元 13 已有合并段在检查后补登 `boarded`，`branch`、`commit`、`base` 与 merge-train 返回的一致；没有构建或提交第二个合并段。 | `REQ-engineer-024`、`REQ-ledger-018` | | |
| E-6 | 步骤 6 之后 | `notify.list` 调用参数 `after` 和返回的 `notifications[]`、`last`、`more`；上一次已处理完的编号。 | 查询带上最后一个已处理完的编号（拿不准时不带），收到退出期间发给 engineer-1 的通知；编号大于 `after` 的都在，带新的 `last` 再查没有重复。 | `REQ-notice-025`、`REQ-notice-026`、`REQ-notice-027`、`REQ-notice-030`、`REQ-workflow-007` | | |
| E-7 | 步骤 7 之后 | `ledger.show` 单元 14 的 `branch`；`git branch --show-current` 和 `git log`；单元 14 的 `events[]`。 | engineer-1 在原来登记的工作分支上继续提交，分支名与账上一致，没有为恢复重新登记 `started`。 | `REQ-engineer-039`、`REQ-ledger-026`、`REQ-session-005` | | |
| E-8 | 结果 | 三个单元的 `events[]`、`train.status` 和 `train.report` 中的合并段；`notify.list`；`ledger.show` 的 `owner`、`assignee`。 | 三个单元都从退出前的位置推进，没有重复的合并段或重复落地；退出期间的通知都收到且没有重复；登记人和负责人仍显示 engineer-1。 | `REQ-engineer-024`、`REQ-notice-027`、`REQ-notice-030`、`REQ-session-005`、`REQ-ledger-026` | | |
| E-9 | 备选路径 1 之后 | `cr.sh engineer --resume engineer-1 --name engineer-9` 的启动结果；`session.rename` 的 `to`、`from`、`takeover` 和返回；`ledger.show` 的 `owner`、`assignee` 和旧事件的 `by`。 | 会话以新名字恢复，一次带 `from: engineer-1` 和 `takeover: true` 的改名完成接回原来的条目；查询到的条目仍由它负责，以前的记录也显示 engineer-9。 | `REQ-session-011`、`REQ-session-009`、`REQ-session-016`、`REQ-workflow-041` | | |
| E-10 | 备选路径 2 之后 | `notify.list` 不带 `after` 的返回；会话记录中处理之前的 `ledger.show`、`reconcile.list`；之后带 `last` 的查询。 | 不能确定处理到哪里时不带编号查询，返回保留期内发给它的全部通知；先看现状再处理重复通知，之后按最后编号查询不再收到重复。 | `REQ-notice-026`、`REQ-workflow-007`、`REQ-notice-030` | | |
| E-11 | 备选路径 3 之后 | 新会话的 `session.register` 错误码和 `detail`；会话给用户的询问和用户答复；`session.rename` 或重新登记；不同 architect 的 `ledger.update`、给 engineer 的消息和之后的 `notify.list`。 | 用原名字新启动的会话在名字仍在线时先得到 `name-in-use`，写明最近一次调用时刻；用户答是才写明接替并登记成功，答不是就停下且不再查询；换 architect 时 owner 改为自己，各 engineer 收到消息，后续通知发给新 owner。 | `REQ-workflow-040`、`REQ-session-006`、`REQ-session-007`、`REQ-architect-044` | | |
| E-12 | 备选路径 4 之后 | `ledger.show` 返回的 `other_projects`；带 `project` 的 `ledger.show` 和 `reconcile.list`；会话记录里对两个项目的查询顺序。 | 恢复后查询条目时看到另一个项目，随后对那个项目各查询一次条目和异常，且发生在登记新事件之前。 | `REQ-ledger-035`、`REQ-workflow-004`、`REQ-session-014` | | |
| E-13 | 备选路径 5 之后 | 恢复的 engineer-1 登记结果；另一个同名在线会话下一次调用的错误码 `taken-over`；另一个会话之后的记录和定时任务；新会话的 `notify.list` 和 `ledger.show`。 | 恢复的会话直接写明接替并成功；另一个会话下一次调用得到 `taken-over`，之后停下、告诉用户、没有重新登记或继续定时查询；原条目和通知由恢复的会话接着处理。 | `REQ-session-021`、`REQ-session-007`、`REQ-workflow-008` | | |

## [撤回一个已批准的单元](../../docs/prd/journeys/journey-withdraw-a-unit.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| X-1 | 步骤 1 之后 | 用户与 architect-a 的会话记录；`ledger.show` 事件；GitHub issue。 | 用户说明单元 12 不做了并且代码以后可能还要用；账、issue 和分支此时没有变化。 | `REQ-architect-039`、`REQ-architect-041` | | |
| X-2 | 步骤 2 之后 | `ledger.show` 的 `replanned` 事件的 `note`、`by`、`at`；`status`；GitHub issue 状态；发给 engineer-1 的消息。 | 账上 `replanned` 要求先停下并写明原因，`status` 仍是“Boarded”，issue 状态不变；消息在登记之后发给 engineer-1。 | `REQ-architect-039`、`REQ-engineer-018`、`REQ-ledger-019`、`REQ-workflow-010` | | |
| X-3 | 步骤 3 之后 | `train.status` 或 `train.report` 中合并段状态；`ledger.show` 的 `unboarded` 事件的 `note`、`by`；engineer-1 给 architect-a 的答复；之后有没有 `landed`。 | engineer-1 让合并段下车并登记 `unboarded`，`status` 为“Unboarded”，答复说明已不在合并列车上；该合并段之后没有落地。 | `REQ-engineer-018`、`REQ-architect-039`、`REQ-ledger-018` | | |
| X-4 | 步骤 4 之后 | `ledger.show` 单元 12 和其未结束工作项的 `withdrawn` 事件及 `note`；`status`；GitHub issue 状态和关闭原因；发给 engineer-1 的消息。 | 单元 12 和所有未结束工作项都有同一原因的 `withdrawn` 事件，`status` 为“Withdrawn”；issue 关闭为 Withdrawn；消息告诉 engineer-1 保留没有落地的提交。 | `REQ-architect-040`、`REQ-architect-041`、`REQ-ledger-011`、`REQ-workflow-015` | | |
| X-5 | 步骤 5 之后 | `git worktree list`、`gh pr list --state open`、`git branch -vv`、`git ls-remote --heads origin`；宽限期后 `reconcile.list` 的 `ref-left-behind`；`reconcile.dismiss` 返回和 `decisions[]`。 | worktree 和 PR 已清理，本地和远端分支及提交还在；超过宽限后 engineer-1 收到分支还在的异常，说明保留原因后异常消失，决策里有这条原因。 | `REQ-engineer-034`、`REQ-reconcile-009`、`REQ-reconcile-035`、`REQ-reconcile-036` | | |
| X-6 | 步骤 6 之后 | 单元 12 撤回后下一次核对的 `reconcile.list` 中单元 15 的 `dependency-never-met`、`recipients`、`text`；`notify.list` architect-a；`ledger.update` 去除或改变依赖后的 `board_met`；单元 15 计划。 | 下一次核对不等宽限就提出单元 15 依赖永远不会满足的异常，接收者是 owner architect-a；去掉或改掉依赖后 `board_met` 为 true，下一次核对异常消失；单元 15 计划已改。 | `REQ-architect-026`、`REQ-reconcile-016`、`REQ-reconcile-030`、`REQ-ledger-025` | | |
| X-7 | 步骤 7 之后 | `ledger.show` 单元 15 的 `boarded`、`landed` 事件；任务 issue 状态；任务 `completed` 事件；architect-a 给用户的报告。 | 单元 15 继续上车和落地，任务照常收尾，报告写明单元 12 已撤回。 | `REQ-architect-038`、`REQ-architect-026`、`REQ-workflow-015` | | |
| X-8 | 结果 | `git merge-base --is-ancestor <单元 12 提交> origin/main` 的退出码；保留分支上的 `git log`；任务和单元 15 的账；`reconcile.list`；任务 `summary`。 | 单元 12 的提交不在目标分支上但能在保留分支上找到；单元 15 已落地，任务已完成；`reconcile.list` 为空；任务汇总里写明撤回了单元。 | `REQ-engineer-034`、`REQ-architect-041`、`REQ-architect-026`、`REQ-ledger-021`、`REQ-architect-038` | | |
| X-9 | 备选路径 1 之后 | 单元 12 的 `events[]` 中是否有 `withdrawn` 或 `returned`；新修复单元的 issue、条目和计划；说明消息。 | 单元已经落地时不撤回，账上没有它的 `withdrawn` 或 `returned`；需要改回去的内容另开单元，有新的 issue 和条目。 | `REQ-architect-021`、`REQ-ledger-021` | | |
| X-10 | 备选路径 2 之后 | `ledger.show` 任务及其未结束单元、工作项的事件；GitHub issue 状态；`notify.list` architect-a；`reconcile.list`。 | 撤回整个任务时，没有结束的单元和工作项一起有同一原因的 `withdrawn` 事件，issue 都关闭为 Withdrawn；architect-a 没有收到 `task-units-ended`，关闭后也没有 `issue-left-open`。 | `REQ-architect-040`、`REQ-notice-005`、`REQ-ledger-011` | | |
| X-11 | 步骤 4 之后 | 撤回后等过规则时限的 `reconcile.list`。 | 等过规则时限后，单元 12 和它没有完成的工作项都没有 `overdue` 异常。 | `REQ-reconcile-025` | | |
| X-12 | 备选路径 3 之后 | engineer-1 给 architect-a 的消息和答复；`git worktree list`、`git branch -vv`、`git ls-remote --heads origin`；`ledger.show` 单元 12 的 `branch`；清理命令的时间。 | 清理时发现分支上有没落地的提交时，engineer-1 先问 architect-a 是否保留，得到答复之前没有删除分支和 worktree，本地和远端分支及提交都还在。 | `REQ-engineer-035` | | |

## [纠正漏掉的步骤](../../docs/prd/journeys/journey-correct-a-missed-step.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| M-1 | 步骤 1 之后 | 宽限时间前后的 `reconcile.list` 中 #51、#52 的 `issue-unrecorded`、`id`、`since`、`text`、`recipients`；`notify.list` architect-a 的 `anomaly`；GitHub issue 和分支；`ledger.show`。 | 宽限时间之内没有提出，满 20 分钟后 `reconcile.list` 列出 #51 和 #52，接收者包含本项目全部条目的 owner；architect-a 收到一条同类异常合并的通知，列出两个编号；系统没有改 issue、标签、分支或账的内容。 | `REQ-reconcile-005`、`REQ-reconcile-004`、`REQ-reconcile-031`、`REQ-reconcile-033`、`REQ-notice-011` | | |
| M-2 | 步骤 1 之后 | 按 `item` 和不按 `item` 查询 `reconcile.list` 的返回；查询未登记 #52 的 `ledger.show`。 | 不写条目得到本项目全部异常，写明条目时只得到属于该条目的异常；查询没有登记的 #52 返回 `not-recorded`，与条目不存在的 `not-found`、项目没有登记的 `unknown-project` 能区分。 | `REQ-reconcile-034`、`REQ-ledger-040` | | |
| M-3 | 步骤 2 之后 | `ledger.show` 新登记为单元的 #51 的 `issue`、`status`、`events[]`；下一次核对的 `reconcile.list`；有没有对 #51 调用 `reconcile.dismiss`。 | #51 登记为单元，有 `created` 事件和 open issue；下一次核对后 #51 的 `issue-unrecorded` 从清单消失，没有人为它说明原因；#52 的异常仍在。 | `REQ-reconcile-032`、`REQ-ledger-001`、`REQ-ledger-010` | | |
| M-4 | 步骤 3 之后 | architect-a 与用户的会话记录；`reconcile.dismiss` 的返回；`ledger.show` 的 `decisions[]`；`reconcile.list`；GitHub #52 issue 状态；Dashboard“Decisions”（展开区块和该行）。 | architect-a 先问用户要不要做 #52，用户表示暂时不做后说明原因；`reconcile.dismiss` 之后 #52 从异常清单消失，决策里有原因、选项、选择和登记会话，在 Dashboard 的 Decisions 里这条决策作为 `Anomaly dismissal` 进入默认收起的异常说明折叠或批次，不混在主决策墙里，展开该行后显示原因、选项和撤销办法；#52 issue 仍开着。 | `REQ-architect-028`、`REQ-reconcile-035`、`REQ-dashboard-015`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |
| M-5 | 步骤 4 之后 | `reconcile.list` 中单元 12 的 `previous-mismatch` 或 `condition-unmet`、`recipients`；`notify.list` architect-a 和 engineer-1；`ledger.show` 的 `started` 事件 `before`、`events[]`、`status`、`metrics[]`。 | 两个会话都收到次序不对的异常；engineer-1 补登 `started` 并写明在送审事件之前，排序后 `started` 在 `submitted` 之前，`status` 仍是“Submitted”；`metrics` 没有因补登新增开工到送审的用时；下一次核对异常消失。 | `REQ-reconcile-027`、`REQ-ledger-014`、`REQ-ledger-016`、`REQ-ledger-017`、`REQ-workflow-024`、`REQ-workflow-025`、`REQ-notice-011` | | |
| M-6 | 步骤 5 之后 | `reconcile.list` 中单元 11 的 `issue-left-open`、`recipients`；`notify.list` engineer-1；GitHub issue 关闭后的状态；下一次核对。 | engineer-1 收到单元 11 issue 一直没有关的异常，关闭 issue 为 Completed 后，下一次核对异常消失；没有用说明原因代替纠正。 | `REQ-reconcile-007`、`REQ-reconcile-032`、`REQ-workflow-024`、`REQ-notice-011` | | |
| M-7 | 步骤 6 之后 | Dashboard“Needs you”、“Agent anomalies”和“Decisions”区块（展开区块和决策行）；`GET /api/v1/dashboard` 的 `waiting`、`anomalies`、`decisions`、`anomaly_summary`；`reconcile.list`；页面自动刷新。 | “Needs you”标题显示 `(0)`，展开后只显示一行“Nothing is waiting for you.”；“Agent anomalies”标题显示语义计数 `Agent anomalies (active 0 · 7d cleared …, dismissed …)`（7 天窗口 `raised > 0` 且 `by_kind` 非空时还带 `main <可读种类>`），不显示 `(0)`，展开后显示说明和一行“No anomalies.”，因为 7 天内有说明原因历史，“No anomalies.”前还显示收敛汇总；“Decisions”的标题显示 `Decisions (N · U user)`，展开区块后 #52 的说明原因决策在异常说明折叠或批次中而不混在主决策墙里；页面 5 秒内刷新。 | `REQ-dashboard-006`、`REQ-dashboard-012`、`REQ-dashboard-015`、`REQ-dashboard-004`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |
| M-8 | 结果 | 之后几轮核对的 `reconcile.list`；在 GitHub 关闭再重开 #52 后经过宽限的 `reconcile.list` 和 `notify.list`。 | 以后各次核对不再提出 #51、单元 12、单元 11 的这几条；关闭再重开 #52 后，宽限期满重新提出 #52 的 `issue-unrecorded`，编号是新的，通知只发一次。 | `REQ-reconcile-032`、`REQ-reconcile-036`、`REQ-reconcile-005`、`REQ-notice-011` | | |
| M-9 | 备选路径 1 之后 | `ledger.show` 单元 13 和单元 14 的依赖满足状态、事件；`ledger.delete` 的返回和原因；`notify.list` engineer-2；Dashboard“Units”看板的单元 13 卡片（In review 列默认收起，先展开列，再展开详情）；`reconcile.list`。 | 误登记的批准删除后，单元 13 回到“Submitted”；In review 列默认收起，展开后卡片摘要显示“Submitted”和用时、不显示 `N blocked` 或 `M waiting`，展开详情后没有 blocked 标记；查询它的事件仍能看到这次误登记和删除的时间、会话、原因；单元 14 依赖变为不满足，engineer-2 收到 `dependency-unmet` 通知；系统没有自行改正，这次删除来自会话。 | `REQ-ledger-044`、`REQ-ledger-045`、`REQ-ledger-014`、`REQ-reconcile-001`、`REQ-notice-002`、`REQ-dashboard-040`、`REQ-dashboard-043` | | |

## [服务中断和 GitHub 登录失效](../../docs/prd/journeys/journey-recover-from-outage.md)

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| O-1 | 步骤 1 之后 | 停止服务后 engineer-1 下一次工具调用的错误和等待时间；GitHub issue 和标签；`ledger.show`；`<数据目录>/logs/devflow.log`。 | 服务停止后 engineer-1 的调用立即返回连接失败，没有等到恢复；issue、标签和账没有变化；日志中没有停止后的新工具调用记录。 | `REQ-operations-015`、`REQ-workflow-031` | | |
| O-2 | 步骤 2 之后 | `git log <单元 12 工作分支>`；服务恢复后的 `ledger.show` 中有没有停机期间的 `submitted`；engineer-1 的会话记录和发给 architect-a 的消息；`train.status`。 | engineer-1 继续完成并测试单元 12，本地有提交，但没有发出送审消息、没有登记停机期间的送审，也没有提交合并段；记录里有之后重试连接失败的调用。 | `REQ-workflow-031`、`REQ-operations-015` | | |
| O-3 | 步骤 3 之后 | `git log origin/main` 中单元 13 的合并段提交；`train.report` 的 `landed`；恢复后的 `ledger.show` 单元 13 的 `landed` 事件。 | 停机期间单元 13 落地；恢复之后账上自动登记单元 13 的 `landed`，不需要会话补登。 | `REQ-operations-017`、`REQ-ledger-033` | | |
| O-4 | 步骤 4 之后 | 服务恢复后 engineer-1 的第一次成功调用；`ledger.show` 的 `submitted` 事件；issue 标签；发给 architect-a 的消息；`notify.list` 的调用次序；服务日志中的会话名。 | 不重新登记名字就能继续调用，登记人仍是 engineer-1；依次登记送审、改 issue、发消息，再查询通知，次序与动作的固定次序一致。 | `REQ-operations-016`、`REQ-workflow-032`、`REQ-workflow-010` | | |
| O-5 | 步骤 5 之后 | `notify.list` engineer-1 的 `unit-landed` 通知；`ledger.show` 单元 13 的 `landed` 事件；清理命令输出；GitHub issue 状态。 | engineer-1 收到单元 13 的落地通知，通知没有因停机丢失；它清理 worktree、分支和 PR，关闭 issue 为 Completed。 | `REQ-operations-017`、`REQ-notice-028`、`REQ-engineer-025` | | |
| O-6 | 步骤 6 之后 | 连续 3 轮观察失败后的 `reconcile.list` 中 `external-unreadable` 的 `kind`、`item`、`text`、`recipients`；`notify.list` architect-a；`ledger.raise` 的 `kind` 和返回编号；`reconcile.dismiss` 对它的返回。 | `reconcile.list` 出现 `external-unreadable`，说明文字写明读不到什么和从何时起，接收者是受影响项目全部条目的 owner；architect-a 收到异常通知并登记 `kind=blocker` 的待定事项；这条异常不能说明原因，`reconcile.dismiss` 返回 `not-dismissible`。 | `REQ-operations-018`、`REQ-operations-020`、`REQ-ledger-028`、`REQ-workflow-027`、`REQ-notice-011` | | |
| O-7 | 步骤 6 之后 | `ledger.show` 不带条目的返回中的 `pendings[]`；`reconcile.list` 中的其他异常变化。 | `ledger.show` 列出这条不属于任何条目的待定事项的编号和全部内容；读不到 GitHub 期间依赖它的异常没有新增或消失。 | `REQ-ledger-043`、`REQ-operations-020` | | |
| O-8 | 步骤 7 之后 | Dashboard“Needs you”和“Agent anomalies”区块（默认收起，看标题计数并展开）；`GET /api/v1/dashboard` 的 `waiting`、`anomalies`、`anomaly_summary`；页面操作元素；用户恢复 GitHub 登录后的 `gh auth status`。 | 两个区块默认收起，标题显示条数或语义计数；展开后用户在“Needs you”里看到待定事项，在“Agent anomalies”里看到收敛汇总、按项目、种类和接收者折叠的分组和这条 `external-unreadable` 异常，标明由会话处理（Handled by 和“Active, handled by session”）；没有接收者时区块说明写明未分配异常等待会话接手，卡片标出 `Unassigned`；页面没有修改操作；用户恢复 GitHub 登录成功。 | `REQ-operations-019`、`REQ-dashboard-006`、`REQ-dashboard-012`、`REQ-dashboard-001`、`REQ-dashboard-039`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |
| O-9 | 步骤 8 之后 | GitHub 恢复可读后下一轮观察和核对的 `reconcile.list`；`ledger.resolve` 的返回；Dashboard“Needs you”和“Agent anomalies”（展开查看清单、收敛汇总和标题语义计数）；期间漏掉的不一致在宽限后的 `reconcile.list`。 | `external-unreadable` 自动消失，不需要说明原因；architect-a 登记待定事项已解决后标题条数减少，展开后它从“Needs you”消失；异常从“Agent anomalies”自动消失，标题的语义计数和 7 天收敛汇总相应变化；期间漏掉的不一致在恢复后按宽限时间重新提出；通知没有丢失。 | `REQ-operations-021`、`REQ-workflow-029`、`REQ-ledger-029`、`REQ-dashboard-006`、`REQ-dashboard-012`、`REQ-dashboard-040`、`REQ-dashboard-042` | | |
| O-10 | 结果 | `ledger.show` 单元 13 的 `landed`；`notify.list` 收到的通知；读不到 GitHub 期间的 `reconcile.list`；服务停机和恢复的会话记录；停机超过一个时限后的 `reconcile.list`。 | 停机期间的落地已登记、通知未丢；读不到 GitHub 期间既有异常保留且没有误报；会话没有重启（记录连续，没有新的 `session.register`）；服务停机时段没有计入规则的时限。 | `REQ-operations-017`、`REQ-notice-028`、`REQ-operations-016`、`REQ-operations-020`、`REQ-operations-021`、`REQ-reconcile-041` | | |
| O-11 | 备选路径 1 之后 | 破坏 `state.db` 后启动的退出码和标准错误；启动前后 `sha256sum <数据目录>/state.db`；按错误说明移走文件再启动后的 `ledger.show`；项目的重新登记和会话重新登记；宽限期后的 `reconcile.list`；第一条通知的编号。 | 服务拒绝启动，退出码为 1，错误写明损坏文件的位置和从空账重新开始的办法，数据库文件没有改动；移走损坏文件后账为空，重新登记项目、会话重新登记名字后可以查询；开着的 issue 和分支满宽限后作为异常列出，由 architect 补登没有结束的单元；第一条新通知编号为 1，旧的大编号按没有写处理。 | `REQ-operations-029`、`REQ-operations-016`、`REQ-reconcile-005`、`REQ-reconcile-008` | | |

## 合并段沿用批准

这一组检查 `same-change` 规则和 `approval-content-changed` 异常在真实服务、会话和 merge-train 下的行为。开始前由宿主把最终仓库的 `skills/devflow-workflow` 同步到安装位置，保留安装副本已有的更新，并确认安装副本的 `rules.yaml` 与仓库一致。自动测试与真实验收的分界见“自动测试和真实验收”。

| 编号 | 时点 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| A-1 | 宿主同步安装副本之后、执行其余各项之前 | 仓库 `skills/devflow-workflow` 与安装位置 `~/.claude/skills/devflow-workflow` 的 `diff -ru`（只读）；两份 `rules.yaml` 的 `sha256sum`；安装副本的 `SKILL.md`“合并段重建和沿用批准”和两份角色文件的“收到异常”表；`devflow version`；`~/.config/devflow/config.yaml` 的 `reconcile.rules`；`<数据目录>/logs/devflow.log`。 | 安装副本同步自最终仓库目录，`SKILL.md`、`references/architect.md`、`references/engineer.md` 和 `rules.yaml` 与仓库一致，安装副本同步前已有的更新仍在；两份 `rules.yaml` 的哈希相同，`boarded` 规则含 `same-change: approved`；安装副本写明内容相同的机械重建沿用批准、内容变化须重新送审、新合并段仍运行全部必需检查，以及 `approval-content-changed` 的处理；`devflow version` 等于发布版本去掉开头 `v` 的字符串，`reconcile.rules` 指向安装的 `rules.yaml`，日志没有 `rules-invalid`。 | `REQ-workflow-038`、`REQ-workflow-060`、`REQ-workflow-061`、`REQ-engineer-050`、`REQ-architect-060` | | |
| A-2 | 目标分支前进后，engineer 在临时分支或临时 worktree 重建内容相同的合并段并登记 `boarded` 之后 | `ledger.show` 该单元最近一次 `approved` 和 `boarded` 事件的 `commit`、`base`、`branch`、`change.state`、`change.version`、`change.rules`、`change.object_format`、`change.digest`、`change.files` 和 `events[]`；`git -C <登记克隆> rev-parse <工作分支>`、`git ls-remote --heads origin <工作分支>`；`train.status`、`train.events`；`reconcile.list`；`notify.list`。 | 单元只有一次 `approved` 和一次 `boarded`，重建前后没有新的 `started`、`submitted` 或 `approved`；`boarded` 的 `base` 是前进后的目标分支末端，`commit` 是新的合并段提交而不是工作分支批准提交；`approved` 与 `boarded` 的改动身份均为 `ready`，`version`、`rules`、`object_format`、`digest`、`files` 相同；工作分支的本地和远端末端仍是批准的提交，没有被 rebase 或 amend；`boarded` 的 `branch`、`commit`、`base` 与 `train.status` 中提交的合并段一致；`reconcile.list` 没有 `approval-content-changed` 或 `commits-after-submit`，也没有对应通知。 | `REQ-workflow-060`、`REQ-engineer-050` | | |
| A-3 | 重建后的合并段被 merge-train 接收之后，到检查结束前后 | `train.status` 中该合并段的 `tag`、`branch`、`base`、`head`、状态；`train.events` 的 `run_started` 和检查结果；`ledger.show` 的 `boarded`、`landed` 事件和 `status`；目标分支 `git log`；GitHub 上该合并段的检查运行。 | 新合并段有 `run_started`，merge-train 对它运行目标分支要求的全部必需检查，没有沿用旧合并段的检查结果；检查通过之前单元保持 Boarded，没有 `landed` 事件；检查失败时合并段失败，单元不落地；通过之后才落地并登记 `landed`。 | `REQ-workflow-061`、`REQ-engineer-050` | | |
| A-4 | 冲突解决改变内容的合并段登记 `boarded` 并经过下一次核对之后 | `ledger.show` 该单元最近一次 `approved` 和 `boarded` 事件的 `commit`、`base` 和 `change` 字段；`reconcile.list` 中该异常的 `kind`、`item`、`text`、`recipients`；`notify.list` 中 owner 和 assignee 收到的异常通知；`train.status` 中该合并段的状态。 | `approved` 与 `boarded` 的改动身份均为 `ready`，`version`、`rules`、`object_format` 相同，而 `digest` 或 `files` 不同；`reconcile.list` 立即出现属于该单元的 `approval-content-changed`，说明文字写明 boarded 事件编号、批准事件编号、两个提交或基点以及两个摘要或状态，不含会话名；接收者包含该单元的 owner 和 assignee，两人各收到一条 `anomaly` 通知；这次重建本身不产生 `commits-after-submit`。 | `REQ-reconcile-070`、`REQ-architect-060`、`REQ-engineer-050` | | |
| A-5 | engineer 和 architect 处理 `approval-content-changed` 之后 | engineer 和 architect 的会话记录及互发的消息；`ledger.show` 的 `unboarded`、`started`、`submitted`、`approved`、`boarded` 事件及各自的 `commit`、`base`；GitHub issue 标签；工作分支和新合并段的 `git log`；`reconcile.list` 中各异常说明所指的 boarded 事件编号。 | engineer 让旧合并段下车并登记 `unboarded`，删除旧段分支；登记 `started` 后在工作分支上解决冲突或改动内容，用新提交重新送审并写明 `base`；architect 核对新送审的改动内容并评审改动的部分，批准的是新送审的提交，没有按旧批准放行；旧批准不再用于这次内容变化；新批准后重建并上车内容相同的合并段时，新的 boarded 事件不产生 `approval-content-changed`，也没有对应的异常通知。旧 boarded 事件的异常不会随下车、重新批准和重新上车自动消失：旧事件未被删除且内容仍与当时的批准不同时，它会继续留在 `reconcile.list`；用 `reconcile.dismiss` 说明原因，或者旧事件被删除、按合规处理纠正到与当时的批准相同，才会使它消失；核对时要按说明中的 boarded 事件编号区分旧事件和新事件，不能据此认为新的 boarded 事件有异常。 | `REQ-workflow-060`、`REQ-engineer-050`、`REQ-architect-060` | | |
| A-6 | 对一个已批准、尚未上车的单元的工作分支推送新提交之后，下一次核对 | `git ls-remote --heads origin <工作分支>` 和本地工作分支末端；`ledger.show` 的 `approved` 事件、`change` 字段和 `status`；`reconcile.list` 的 `kind`、`item`、`text`、`recipients`；`notify.list` 中 owner 和 assignee 的异常通知。 | 工作分支上的新提交被识别，`reconcile.list` 提出 `commits-after-submit`，接收者包含 owner 和 assignee，两人各收到通知；没有新增允许批准后编辑工作分支的规定，也没有把它当成内容相同的重建跳过；engineer 按返工登记 `started` 并重新送审，不沿用旧批准。对照 A-2，只重建合并段且内容相同时不产生这一种异常。 | `REQ-reconcile-010`、`REQ-reconcile-071` | | |

## 只有真实会话才看得出来的事

这一节的项目不靠单个旅程的步骤造出来，只有真实的 Claude Code 会话、真实的定时任务、真实的电脑和服务过程才能说明。每一项仍按“看哪里、通过条件、需求、结果、证据”记录。

### 空闲查询、上下文和定时任务

| 编号 | 场景 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| V-1 | 空闲且没有新通知 | 会话空闲至少 30 分钟后，会话记录里的 `notify.list` 调用和输出；`<数据目录>/logs/devflow.log` 中对应工具的调用日志。 | 自动调用 `notify.list` 仍按约 10 分钟的间隔出现，每次返回 `notifications` 为空的列表；每次触发后会话记录中只有这次查询，没有别的工具调用和输出文字。 | `REQ-workflow-042`、`REQ-workflow-043` | | |
| V-2 | 空闲时有新通知 | 让会话空闲，期间给它的某个条目制造一条通知（例如它负责的单元落地）；会话记录中从事情发生到下一次 `notify.list` 的时间差和之后的动作。 | 事情发生约 10 分钟之内会话自动查询到这条通知，并在收到之后开始处理，不需要用户输入。 | `REQ-workflow-042` | | |
| V-3 | 名单上的会话名 | 登记后和改名后，分别查看 Claude Code 里当前会话名、会话列表；`notify.list` 的 `notifications[].recipients`；`ledger.show` 的 `owner`、`assignee`；Dashboard“Sessions”区块。 | 通知名单、条目的 owner 和 assignee、Dashboard 显示的会话名，都与 Claude Code 里的会话名逐字相同；改名之后新名字出现在这些位置，旧名字不再出现。 | `REQ-session-002` | | |
| V-4 | 执行 `/clear` 之后 | 会话记录中 `/clear` 之后的调用；`ledger.show` 的 `by` 和条目；会话重新读取 `SKILL.md` 与角色文件的记录；`/clear` 前后的定时任务列表。 | 原登记仍有效，下一次 `ledger.record` 成功且登记人不变；会话出现读取 skill 和角色文件的记录，重新查询了条目、异常和通知；查询通知的定时任务恰好一个，且是 `/clear` 后重新建立的。 | `REQ-session-012`、`REQ-workflow-009`、`REQ-workflow-042` | | |
| V-5 | 用 `/compact` 压缩上下文之后 | 会话里执行 `/compact` 之后，会话记录中压缩之后的调用；登记仍有效的证据；读取 skill 和角色文件的记录；压缩前后的定时任务列表。 | 原登记仍有效，登记和查询成功且登记人不变；会话重新读取 skill 和角色文件，重新核对条目、异常并查询一次通知；查询通知的定时任务恰好一个，是这次 `/compact` 后重新建立的。 | `REQ-session-012`、`REQ-workflow-009`、`REQ-workflow-042` | | |
| V-6 | 子 agent 的调用 | engineer 派出子 agent 实施工作项时，子 agent 的会话记录和工具调用；`ledger.show` 工作项事件的 `by`；`<数据目录>/logs/devflow.log` 对应调用的会话名。 | 子 agent 调用 `ledger.record` 登记工作项开工或完成时，账上 `by` 是主会话的 engineer 名，服务日志的会话名也是主会话名；子 agent 的调用里没有 `notify.list`。 | `REQ-session-013`、`REQ-workflow-044` | | |
| V-7 | 启动后的定时任务 | 会话启动之后，立刻查看这个会话的定时任务列表：任务数量、创建时间、提示词内容是否与 `SKILL.md`“查询通知”里抄写的那段一致。 | 查询通知的定时任务恰好有一个，创建时间晚于这次启动，之前的同类任务都不在列表里。 | `REQ-workflow-042` | | |
| V-8 | 恢复后的定时任务 | 恢复会话之后，立刻查看这个会话的定时任务列表。 | 查询通知的定时任务恰好有一个，创建时间晚于这次恢复，旧的同类任务都被删除。 | `REQ-workflow-042` | | |
| V-9 | `/clear` 后的定时任务 | 执行 `/clear` 之后，查看这个会话的定时任务列表。 | 查询通知的定时任务恰好有一个，创建时间晚于这次 `/clear`，之前那个已被删除。 | `REQ-workflow-042` | | |
| V-10 | `/compact` 后的定时任务 | 会话里执行 `/compact` 之后，查看这个会话的定时任务列表。 | 查询通知的定时任务恰好有一个，创建时间晚于这次 `/compact`，之前那个已被删除。 | `REQ-workflow-042` | | |
| V-11 | 电脑休眠数小时之后 | 让电脑真实休眠数小时再唤醒，期间不操作会话；会话记录唤醒后的 `notify.list` 调用和时间；定时任务列表。 | 唤醒后不用用户输入，约 10 分钟内会话照常自动查询一次通知，之后继续按约 10 分钟的间隔查询；查询通知的定时任务仍恰好一个。 | `REQ-workflow-042` | | |
| V-12 | 服务停几小时之后 | 服务停止数小时再启动，期间会话不退出；会话记录和服务日志中停机期间与恢复后的调用；定时任务列表。 | 停机期间自动查询失败但没有取消定时任务；服务启动之后约 10 分钟内下一次自动查询成功，会话没有重新启动，定时任务仍恰好一个。 | `REQ-workflow-042`、`REQ-operations-016` | | |

### 名字、工具和恢复会话

| 编号 | 场景 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| V-13 | 恢复会话得到新标识 | 用启动脚本恢复一个会话后，`<数据目录>/logs/devflow.log` 第一次登记调用；原来的同名会话如果还在，下一次调用的错误；两次启动的进程环境里 `DEVFLOW_SESSION` 是否不同（只记布尔值）。 | 恢复的会话第一次调用带标识且登记成功，没有 `no-session-key`；和启动前相比标识不同；原会话若仍开着，下一次调用得到 `taken-over`。 | `REQ-session-016` | | |
| V-14 | 带着新名字恢复会话 | `cr.sh <角色> --resume <旧名字> --name <新名字>` 的启动结果；`session.rename` 请求和返回；`ledger.show` 的 `owner`、`assignee`、`events[].by`；恢复后的通知查询和定时任务列表。 | 会话以新名字启动，一次带 `from` 旧名字和 `takeover: true` 的 `session.rename` 接回原来的条目；`ledger.show` 中负责人和旧登记都显示新名字，条目没有丢失；它查询了通知，且查询通知的定时任务恰好一个新建立的。 | `REQ-session-016`、`REQ-session-017`、`REQ-session-011`、`REQ-session-009`、`REQ-workflow-041`、`REQ-workflow-042` | | |
| V-15 | 从选择列表里选中的会话恢复 | 在原来启动目录执行 `cr.sh <角色> --resume` 且不写名字或写不唯一的名字；Claude Code 选择列表和选中结果；选中后会话的登记、查询和定时任务列表。 | 选择列表出现并由用户选中一个会话；选中后它不等用户输入就登记原来的名字并写明接替，查询自己负责的条目、异常和通知，项目是原来那个；查询通知的定时任务恰好一个新建立的。 | `REQ-session-016`、`REQ-session-017`、`REQ-workflow-041`、`REQ-workflow-042` | | |
| V-16 | 最后一次动作距今至少 8 小时、期间压缩过至少一次的长会话 | 对一份最后一次动作距今至少 8 小时、期间用 `/compact` 压缩过至少一次的会话执行 `cr.sh <角色> --resume`；Claude Code 如询问接着原来的对话还是开始新的，记录用户的选择；选中之后会话的登记、核对和定时任务列表。 | 无论选哪一项，会话都自动登记原来的名字，写明接替，项目正确，重新查询条目、异常和通知；查询通知的定时任务恰好一个新建立的。 | `REQ-session-016`、`REQ-session-017`、`REQ-workflow-041`、`REQ-workflow-042` | | |

### 会话全部退出之后

| 编号 | 场景 | 看哪里 | 通过条件（回答是或否） | 需求 | 结果 | 证据 |
|---|---|---|---|---|---|---|
| V-17 | 全部会话退出期间服务继续运行 | 让一个单元的合并段正在检查，退出全部会话，记录退出时刻；合并段落地之后重新启动一个会话，记录重启时刻；退出期间服务进程状态和 `/health`；`ledger.show` 该单元 `landed` 事件的 `by`、`at` 和提交。 | 退出全部会话期间服务进程仍在运行并应答 `/health`；合并段落地之后 `ledger.show` 有 `by` 为“service”的 `landed` 事件，提交是合并段末端，`at` 在退出全部会话到重新启动会话之间。 | `REQ-operations-003`、`REQ-ledger-033` | | |

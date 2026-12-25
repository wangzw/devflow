# 发布流程

devflow 的发布由版本标签触发，本地用 `tools/` 下的脚本做预检、构建和发布，GitHub Actions 的 `release.yml` 在标签推送后完成构建和发布。发布说明只放在 GitHub Release 页面，仓库不保存发布说明文件。本文记录现有的发布流程和核对办法，脚本与工作流的行为以 `tools/` 和 `.github/workflows/release.yml` 为准。

## 版本和标签

- 标签名是 `v` 加上版本号。版本号是 `X.Y.Z` 或 `X.Y.Z-<prerelease>`，完整匹配 `^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`，不接受 `+build` 之类的构建元数据。
- `tools/build-release.sh` 和 `make release-binaries` 接收不带开头 `v` 的版本号，例如 `0.2.0` 或 `0.2.0-rc.1`。传入带 `v` 的写法或其他不匹配的版本号会以退出码 2 失败。
- 标签必须创建在要发布的提交上。发布时 `tools/publish-release.sh` 会解析远端标签（附注标签逐层解引用，最多 5 层），要求它最终指向的提交与构建该次发布的提交完全相同，否则不写 Release。
- 标签名不能包含 `/`、`\` 或 `..`；`tools/publish-release.sh` 在写入前拒绝这类标签。

## 前置条件

- 工作区干净，包括没有未跟踪文件。`tools/build-release.sh` 用 `git status --porcelain` 检查，有未提交的改动或未跟踪文件就拒绝构建，因为程序和 skill 必须来自同一份源码。
- 本地 `origin/main` 与远端同步。预检要求目标提交是 `origin/main` 的祖先，操作前先运行 `git fetch origin main`。
- 目标提交已有名为 `check`、结论为 `success` 的 check-run。`ci.yml` 的 `check` 是聚合门禁，要求 `repo-checks`、`go-static` 和各 `go-test-*` 全部成功；`ci.yml` 只在 `pull_request` 和 `workflow_dispatch` 触发，没有 `push` 触发。目标提交没有通过的 `check` 时，先用 `gh workflow run ci.yml --repo wangzw/devflow --ref <分支>` 在包含该提交的分支上手动触发并等待完成。
- 本机已具备 `gh` 认证，设置了 `GH_REPO`（发布目标为 `wangzw/devflow`），并装有 `go.mod` 要求的 Go 工具链以及 `git`、`tar`、`gzip` 等构建和打包命令。预检和发布脚本都要求 `GH_REPO`。
- 发布动作需要该仓库的写权限：流水线分别使用 `build` job 和 `publish` job 的 `GITHUB_TOKEN` 权限，见下文；本地手工运行发布脚本时需要有写权限的 `gh` 登录或 `GH_TOKEN`。

## 本地预检和构建验证

在目标提交的工作区执行：

```sh
export GH_REPO=wangzw/devflow
tools/check-release-tag.sh vX.Y.Z
```

预检校验标签格式、当前 `HEAD`、`HEAD` 是否为本地 `origin/main` 的祖先，以及 `HEAD` 的 check-run 中是否有名为 `check`、结论为 `success` 的记录。成功时标准输出只打印去掉 `v` 的版本号（例如 `0.2.0`），诊断信息写到标准错误，失败以非零退出码结束。预检检查的是当前检出的 `HEAD`，不创建标签，也不改动工作区。可以先用下面的命令确认检查记录：

```sh
gh api "repos/$GH_REPO/commits/$(git rev-parse HEAD)/check-runs?check_name=check" \
  --jq '[.check_runs[] | select(.name == "check" and .conclusion == "success")] | length'
```

构建发布文件，用空目录作为输出目录：

```sh
tools/build-release.sh X.Y.Z /path/to/empty-dir
# 或
make release-binaries VERSION=X.Y.Z OUT=/path/to/empty-dir
```

输出目录不存在时脚本创建；已存在时必须为空，不能是文件；非空目录不会被覆盖或清理。构建脚本用 `CGO_ENABLED=0` 交叉编译四个平台的程序，写入 `internal/host.version`，用目标提交通过 `git archive` 分别打包 `skills/devflow-workflow` 和 `skills/devflow-sessions`，并完成自检：本机平台的程序执行 `devflow version` 的输出必须等于版本号；每个程序的 `go version -m` 构建信息中的 `GOOS` 和 `GOARCH` 必须与文件名相符；devflow-workflow 包的顶层目录必须是 `devflow-workflow/`，并包含 `SKILL.md`、`rules.yaml`、`assets/mcp.json` 和可执行的 `scripts/cr.sh`；devflow-sessions 包的顶层目录必须是 `devflow-sessions/`，并包含 `SKILL.md`、`assets/prompt-architect.md`、`assets/prompt-engineer.md`、`assets/prompt-no-peers.md` 和可执行的 `scripts/ds.py`、`scripts/watch.py`。

构建成功后输出目录有七个文件：

- `devflow-<版本>-linux-amd64`
- `devflow-<版本>-linux-arm64`
- `devflow-<版本>-darwin-amd64`
- `devflow-<版本>-darwin-arm64`
- `devflow-workflow-<版本>.tar.gz`
- `devflow-sessions-<版本>.tar.gz`
- `checksums.txt`

其中 `<版本>` 是去掉 `v` 的版本号。`checksums.txt` 用 `sha256sum`（没有时用 `shasum -a 256`）生成，覆盖四个平台二进制、`devflow-workflow-<版本>.tar.gz` 和 `devflow-sessions-<版本>.tar.gz` 共六个文件，不包含 `checksums.txt` 自身。

## 发布（推送标签）

`.github/workflows/release.yml` 在推送匹配 `v*` 的标签时触发，也支持 `workflow_dispatch`。推送标签后依次运行 `build` 和 `publish` 两个 job：

- `build` job 申请 `contents: read` 和 `checks: read` 权限，检出完整历史（`fetch-depth: 0`），把检出的提交写入 job 输出 `commit`；按 `go.mod` 配置 Go 工具链；用 `tools/check-release-tag.sh "$TAG_NAME"` 校验标签并取得版本号；用 `tools/build-release.sh "$VERSION" "$RUNNER_TEMP/release"` 构建；把输出目录作为 `release-files` artifact 上传。标签校验时 `GH_TOKEN` 使用 `github.token`，`GH_REPO` 使用 `github.repository`。
- `publish` job 依赖 `build`，只在 `push` 事件运行，申请 `contents: write` 权限；检出仓库，下载 `release-files` 到 `dist`，再用 `tools/publish-release.sh "$TAG_NAME" dist "$BUILD_COMMIT"` 发布。`BUILD_COMMIT` 来自 `build` job 记录并输出的提交。脚本在写 Release 前重新解析远端标签，确认标签指向的提交与 `BUILD_COMMIT` 一致，不一致就拒绝发布；校验通过后新建或修复 GitHub Release，结束时确认 Release 不是草稿且 `dist` 中的每个文件都在 Release 资产里。

在要发布的提交上创建并推送标签即可触发流水线：

```sh
git tag vX.Y.Z <提交>
git push origin vX.Y.Z
```

标签可以用轻量标签或附注标签。工作流的并发组是 `release-${{ github.ref }}`，不会自动取消正在进行的运行。

`workflow_dispatch` 不是正式发布路径：它只运行 `build` job，按检出提交的前 12 位生成 `0.0.0-dev.<12位提交>` 版本号并构建、上传 artifact；`publish` job 因为事件不是 `push` 而跳过，不创建或修改 GitHub Release。

## 发布说明

仓库不保存发布说明文件，也没有 `docs/releases` 目录；发布脚本不使用 `--notes-file` 或 `--generate-notes`。流水线新建 Release 时用空正文创建（`gh release create ... --notes ""`）；已有 Release 的正文不会被脚本修改，上传资产、把草稿转为公开或设置 prerelease 都不会改正文。

流水线完成后，由维护者在本机准备草稿文件，手工写入说明并核对正文：

```sh
gh release edit vX.Y.Z --repo wangzw/devflow --notes-file /path/to/notes.md
gh release view vX.Y.Z --repo wangzw/devflow --json body --jq .body
```

之后重跑发布流水线或重新执行 `tools/publish-release.sh` 不会覆盖已经写入的正文。

发布说明还必须写明会改变已安装用户的升级要求。发布改变服务与 skill 之间的契约，或者改名、删除工具和字段时（例如通知查询入口改名，或删除合并列车事件工具和应答里的字段），发布说明必须写明：服务与 skill 要按同一版本一起升级切换，不能只升级其中一个；运行中的会话要重新加载或重启，并删掉旧的查询通知定时任务、按新 skill 重建，因为旧提示词可能调用已删除的接口；升级后不能用旧程序继续使用新的数据库，需要回退时按[迁移指南](migration.md#回退-devflow-升级)恢复升级前的迁移安全快照和 `schema.fingerprint`，`peers.topic` 不在快照内。升级步骤见 [README 的 Upgrading](../README.md#upgrading)。

## 失败和修复

`tools/publish-release.sh` 根据远端标签和已有 Release 的状态决定动作：

- 标签指向的提交与构建提交不同：在写 Release 前直接失败，不创建或上传任何 Release 文件。把标签修正到要发布的提交并重新运行发布。
- Release 不存在：用 `gh release create` 创建，标题为标签名，带 `--verify-tag` 和空正文，上传全部文件；版本号带 `-<prerelease>` 时加 `--prerelease`。
- Release 已存在且是草稿：用 `gh release upload --clobber` 上传全部文件，再用 `gh release edit --draft=false` 转为公开；版本号带 prerelease 时同时加 `--prerelease`。不传发布说明参数。
- Release 已公开但还没有资产：允许直接上传，补齐资产。
- Release 已公开且已有资产：只允许同一次运行的重跑（`GITHUB_RUN_ATTEMPT` 大于 1）覆盖，脚本用 `gh release upload --clobber` 覆盖资产；新的工作流运行（attempt 为 1）会失败且不写 Release。需要修复时在 GitHub Actions 里重新运行原来的工作流运行，不要重新派发新的运行。
- 发布结束的最终校验要求 Release 的 `isDraft` 为 `false`，并且构建目录里的每个文件都出现在 Release 资产列表中；仍是草稿或缺少文件时脚本失败退出。

prerelease 判定只看标签去掉 `v` 后的版本号是否含有 `-`。草稿转为公开时按这个判定补上 `--prerelease`；已公开的 Release 重跑时如果标签是 prerelease，脚本会再次执行 `gh release edit --prerelease`，正文保持不变。

## 发布后核对

- 在 GitHub Release 页面确认七个资产齐全，下载 `checksums.txt` 并核对其中列出的四个平台二进制和两个 skill 包的 SHA-256；安装和校验命令见 [README 的 Installation](../README.md#installation)。
- 安装或运行本版程序，确认 `devflow version` 输出去掉开头 `v` 的版本号。
- 确认 `README.md` 的 Installation 示例版本与本次发布一致。README 不在发布流水线中修改，版本示例需要单独在仓库里更新。
- 已有的历史验收记录（`tools/acceptance/records/`）保持原样，不为发布改写。
- 若本次发布改变服务与 skill 之间的契约，或者改名、删除工具和字段，确认发布说明写明了服务与 skill 同版本升级、会话重新加载或重启并重建查询通知定时任务，以及升级后不能退回旧程序的限制。
- 升级顺序、回退限制和安全边界以 [README](../README.md) 与[迁移指南](migration.md) 为准：规则文件使用新写法时先升级服务再更新 skill；改名或删除服务与 skill 契约的发布中两者按同一版本一起切换，旧会话要重建查询通知的定时任务；升级后不能用旧程序继续使用同一个新数据库，迁移安全快照不含 `schema.fingerprint` 和 `peers.topic`。完整步骤见 [README 的 Upgrading](../README.md#upgrading) 与[迁移指南的升级与回退](migration.md#升级与回退)；监听、认证和跨机访问的安全边界见 [README](../README.md#keeping-the-service-running) 与[架构的安全边界](design/architecture.md#安全边界)。

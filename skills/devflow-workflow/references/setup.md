# 项目的准备

每台机器和每个项目各准备一次。architect 在项目第一次使用这套流程时逐项检查，缺的补上或请用户补上；以后启动会话时发现缺了一部分，例如换了一台机器，再做一次。准备好之前不派发单元。

## 每台机器

都由用户做：

1. 用 `git --version` 检查。需要 git 2.41 或更新的版本：改动规模按提交读 `.gitattributes`，更早的版本上算不出来，服务的其他功能照常。没有 git 或版本低于 2.41 的，先安装或升级到 2.41 或更新的版本，再继续后面的步骤。
2. 安装 devflow 服务和这个 skill，步骤见 https://github.com/wangzw/devflow 的说明。两者用同一个版本：skill 是 `~/.claude/skills/devflow-workflow` 这个目录，规则文件在它里面，随它一起安装和更新。更新时先升级服务，再换掉整个目录，然后让会话重读 skill。Claude Code 用 2.1.330 或更新的版本，更早的版本里查询通知的定时任务 7 天就到期。
3. 在服务的配置 `~/.config/devflow/config.yaml` 里，把 `reconcile.rules` 指向安装之后的规则文件，例如：

   ```yaml
   reconcile:
     rules: ~/.claude/skills/devflow-workflow/rules.yaml
   ```

4. 运行 `devflow serve`，让它开机之后一直在运行。
5. 把这个 skill 的 `scripts/cr.sh` 和 `scripts/plan-history.sh` 放到 PATH 上方便执行的地方，例如 `~/.local/bin`，建符号链接就行。两个脚本在安装目录里已经有执行权限，符号链接沿用这个权限；复制而不建符号链接时，用 `install -m 0755` 保留执行权限。`~/.local/bin` 不在 PATH 里时，先把它加进去，architect 在项目根目录运行 `plan-history.sh` 时靠它找到脚本。服务换过监听地址的，执行 `cr.sh` 之前设定 `DEVFLOW_URL`，例如 `http://127.0.0.1:40800`。

   ```sh
   mkdir -p ~/.local/bin
   ln -s ~/.claude/skills/devflow-workflow/scripts/cr.sh ~/.local/bin/cr.sh
   ln -s ~/.claude/skills/devflow-workflow/scripts/plan-history.sh ~/.local/bin/plan-history.sh
   ```

### 遥测出口

用 `cr.sh` 启动和恢复的会话默认打开遥测，发给 `DEVFLOW_URL` 的 `/otel/v1/metrics` 和 `/otel/v1/logs`。脚本把遥测变量同时放进启动环境和 `--settings` 的 `env`，不要为这些会话在 Claude Code 的设置里另配遥测出口。`--settings` 的优先级高于用户、项目和本地设置，用户设置里同名的遥测变量以 `--settings` 为准，因此另配的出口对用 `cr.sh` 启动的会话不起作用；用户的其他设置照常生效。要把遥测同时发往别处的，不在 Claude Code 的设置里另配出口，而在本机装一个转发程序，由它把遥测分发给 devflow 服务和别的去处。

托管设置优先于 `--settings`。托管设置固定了遥测出口的机器上，脚本设的出口压不过托管设置，服务收不到遥测，Dashboard 把这个会话显示为没有收到遥测，会话照常工作；需要收到遥测的，由管理托管设置的人修改。

执行 `cr.sh` 之前设 `DEVFLOW_TELEMETRY=0`，脚本不在启动环境和 `--settings` 的 `env` 里设遥测变量，会话照常工作，服务收不到它的遥测。例如：

```sh
DEVFLOW_TELEMETRY=0 cr.sh engineer --name engineer-1
```

## 每个项目

| 准备 | 谁做 | 缺少时 |
|---|---|---|
| 登记项目 | 用户 | 会话的调用被拒绝，错误列出已登记的项目 |
| 忽略工作目录 | architect | 工作分支上有没提交的文件，不能送审 |
| issue 类型和标签 | architect，得到用户授权之后 | 改不了 issue 的状态，出现状态对不上的异常 |
| merge-train 0.2.0+dev-1f495bb 或更新，它的 MCP 配置在两种会话启动的目录里都有效 | 用户 | 单元批准之后上不了车，architect 也无法确认合并列车是否恢复接收 |
| 对外命令要不要询问 | 用户 | 没有人看着的会话停在授权提示上 |

### 登记项目

用户在服务运行时执行 `devflow project add <项目的路径>`。目标分支不是 GitHub 的默认分支时，加上 `--target <分支>`，写错了认不出落地。仓库改名之后再执行一次，并把本机各个克隆的 `origin` 改成新地址，服务不接受旧名字。测试会写入的配套仓库（例如端到端测试用的沙盒）也用 `devflow project add` 登记，服务才会核对它的遗留。它没有条目，异常没有接收者。

### 忽略工作目录

用 `git check-ignore -q .workflow/` 检查。没有忽略的，把 `/.workflow/` 加进 `$(git rev-parse --git-common-dir)/info/exclude`，全部 worktree 都生效。它只在本机有效，不算修改项目，加上就能开始工作。要写进项目 `.gitignore` 的，作为普通的单元去做。

### issue 类型和标签

develop-convention 的 `references/setup.md` 列出了需要的 issue 类型、状态标签和关闭原因的标签。它们是平台上的设置，不是项目内容，architect 得到用户授权之后自己建。

### merge-train

为目标分支安装并启动 merge-train，需要 0.2.0+dev-1f495bb 或更新的版本，它的 MCP 配置在两种会话启动的目录里都有效。`train.report` 的 `landed` 和 `voided` 每一项都带提交时的 `tag` 是这里需要的能力，这个版本起提供，以前落地的合并段也有。architect 也要用它的工具：确认合并列车恢复接收，以及在没有 engineer 可换时取消合并段。合并段要通过哪些检查、怎样设定，见 merge-train 的文档。

### 对外命令

流程会执行下面这些对外命令。没有人看着的会话遇到询问就停住，口头授权不能让 Claude Code 不再询问。要不要放行、怎样放行，由用户决定。devflow 自己的工具由启动脚本放行。

| 角色 | 命令，项目用不到的不算 |
|---|---|
| architect | `gh issue create`、`gh issue edit`、`gh issue comment`、`gh issue close`、`gh issue reopen`；用 `gh api` 设定 issue 类型和子 issue；`gh label create`；merge-train 的 `train.status`、`train.events`、`train.report` 和 `train.cancel` |
| engineer | 推送合并段的分支；`git push origin --delete <分支>`；`gh issue create`（为时好时坏的测试开 Bug issue）、`gh issue edit`、`gh issue comment`、`gh issue close`；`gh pr close`；merge-train 的 `train.status`、`train.events`、`train.report`、`train.submit`、`train.retry`、`train.accept`、`train.cancel` 和 `train.sync`；部署命令 |

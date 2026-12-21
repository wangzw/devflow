# 准备一个项目

## 参与者

用户，有权在本机安装程序，并已登录 GitHub。

## 前置条件

本机有 example/app 的一个克隆，远端地址指向 GitHub；本机没有运行 devflow 服务。

## 步骤

1. 用户安装服务和 devflow-workflow，在服务的配置里写明规则文件的位置。
2. 用户启动服务，打开 Dashboard，看到没有[项目](../../glossary.md)；顶部总览条按可用来源显示各项 0（没有平时用时数据时省略 `Unusually long`），Needs you、Agent anomalies、Tasks 和 Decisions 四个默认收起的区块标题都显示 `(0)`，展开后各自显示空状态，Sessions 显示 `None`。页面只有页头一个 Replay 链接，按 Tab 首先聚焦 Skip to content，区块按钮和卡片有清晰的焦点轮廓，滚动到页面下方时页头状态仍然可见。
3. 用户给出克隆的路径登记项目，得到项目名 `example/app` 和目标分支，目标分支是 GitHub 的默认分支。
4. 用户在克隆的目录里用启动脚本启动 architect-a。
5. architect-a 自己登记会话名，与用户确认预授权，然后查询通知。
6. 用户在另一个 worktree 里启动 engineer-1，它同样登记并查询通知。
7. 用户在 Dashboard 上看到项目和两个会话。

## 结果

两个会话都能登记和查询 example/app 的条目，不写项目名时指的就是这个项目。

## 备选路径

- 规则文件的位置写错：服务拒绝启动，并写明是这一项。
- 目标分支不是 GitHub 的默认分支：用户在登记时写明。
- 仓库以后改名：用户再登记一次项目，并把各个克隆的远端地址改成新的。
- 在没有登记的仓库里启动会话：它的调用被拒绝，错误列出已登记的项目。

## 覆盖的需求

- `REQ-operations-001`
- `REQ-operations-002`
- `REQ-operations-006`
- `REQ-operations-010`
- `REQ-operations-025`
- `REQ-operations-026`
- `REQ-operations-009`
- `REQ-operations-013`
- `REQ-operations-014`
- `REQ-operations-011`
- `REQ-operations-012`
- `REQ-workflow-038`
- `REQ-workflow-005`
- `REQ-session-015`
- `REQ-session-017`
- `REQ-session-014`
- `REQ-session-004`
- `REQ-dashboard-002`
- `REQ-dashboard-016`
- `REQ-dashboard-040`
- `REQ-dashboard-045`
- `REQ-dashboard-046`
- `REQ-dashboard-047`

## 端到端测试

未实现

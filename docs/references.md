# 引用

| Id | 名称 | 是什么 | 来源 | 版本 |
|---|---|---|---|---|
| REF-speed | speed | Go 的模块化应用框架，提供配置、日志、数据库、HTTP、MCP 和探针模块 | https://github.com/wangzw/speed | a28feebf6bf5 |
| REF-merge-train | merge-train | 为 git 项目的目标分支运行合并列车的常驻服务，经 HTTP 和 MCP 提供 `train.*` 操作和事件流；参考基线（0912e662），其 target、合并段、失败动作与 observe 设计已移植到 devflow 单服务 | https://github.com/wangzw/merge-train | 0912e662852e |
| REF-mcp | Model Context Protocol | 把工具和上下文提供给模型的开放协议，定义工具的声明与调用、进度通知、MCP events 扩展，以及可流式 HTTP 传输 | https://modelcontextprotocol.io | 2026-07-28 |
| REF-mcp-events | MCP Events extension | MCP 的官方扩展 `io.modelcontextprotocol/events`，规定事件类型发现、`events/stream` 订阅与事件送达 | https://github.com/modelcontextprotocol/ext-events/blob/537c03d0815f422ce2b347651185164d53abbd32/specification/beta/events/events.mdx | 537c03d |
| REF-peers | peers | 在本机和已配对的主机之间为 agent 会话转发消息的服务，由每台主机的 Broker、各客户端的 MCP 适配器和 Go SDK 组成，会话可以按话题分组和列出；文档另外说明了 Claude Code 对经 peers 进来的消息的限流 | https://peers.zhanwei.wang | 0.16.1 |
| REF-claude-code-mcp | Connect Claude Code to tools via MCP | Claude Code 的官方文档，说明 MCP 服务的配置、请求头里的环境变量、调用的时限、长时间的调用怎样转到后台，以及订阅 MCP 事件的条件和开关 | https://code.claude.com/docs/en/mcp | 2026-12-25 查阅 |
| REF-claude-code-cli | CLI reference | Claude Code 的官方文档，说明启动和恢复会话的命令行参数，包括 `--name` 和 `--resume` | https://code.claude.com/docs/en/cli-reference | 2026-12-16 查阅 |
| REF-claude-code-sessions | Manage sessions | Claude Code 的官方文档，说明怎样命名、恢复和清空会话，以及重名和隔了很久再恢复时的表现 | https://code.claude.com/docs/en/sessions | 2026-12-16 查阅 |
| REF-claude-code-scheduled-tasks | Run prompts on a schedule | Claude Code 的官方文档，说明会话内的定时任务怎样建立和触发、恢复会话时怎样还原，以及多久到期 | https://code.claude.com/docs/en/scheduled-tasks | 2026-12-17 查阅 |
| REF-claude-code-messaging | Message your other Claude Code sessions | Claude Code 的官方文档，说明本机会话之间怎样列出和发送消息，以及收到的消息什么时候要由用户批准 | https://code.claude.com/docs/en/cross-session-messaging | 2026-12-16 查阅 |
| REF-claude-code-monitoring | Monitoring | Claude Code 的官方文档，说明怎样用 OpenTelemetry 导出指标和事件，打开和关闭的环境变量，各指标和事件的名字与属性，哪些内容默认不导出，以及各处设置的优先级 | https://code.claude.com/docs/en/monitoring-usage | 2026-12-18 查阅 |
| REF-claude-code-settings | Settings files and precedence | Claude Code 的官方文档，说明各个设置文件的范围、`--settings` 的用法，以及同一个键写在几处时用哪一处的值 | https://code.claude.com/docs/en/settings | 2026-12-18 查阅 |
| REF-claude-code-env-vars | Environment variables | Claude Code 的官方文档，列出它读取的环境变量各自能设在哪里，以及设置文件的 `env` 与启动环境的同名变量谁优先 | https://code.claude.com/docs/en/env-vars | 2026-12-18 查阅 |
| REF-claude-code-permission-modes | Choose a permission mode | Claude Code 的官方文档，说明各权限模式下哪些操作不经询问就执行，以及订阅 MCP 事件这类在任何模式下都不自动批准、放行规则也批准不了的操作 | https://code.claude.com/docs/en/permission-modes | 2026-12-25 查阅 |
| REF-claude-code-sandbox | Bash sandboxing reference | Claude Code 的官方文档，说明 Bash 命令沙箱的配置项、文件系统和网络的放行范围、排除在沙箱之外的命令，以及沙箱不可用时的行为 | https://code.claude.com/docs/en/sandbox-reference | 2026-12-26 查阅 |
| REF-otlp | OTLP Specification | OpenTelemetry 的传输协议规范，规定指标和日志经 HTTP 发送时的路径、编码、压缩、部分成功的应答和重试 | https://opentelemetry.io/docs/specs/otlp/ | 1.12.0 |
| REF-claude-code-headless | Run Claude Code programmatically | Claude Code 的官方文档，说明无头运行的命令行参数、输入输出流，以及标准输入关闭之前一直可以送入用户消息 | https://code.claude.com/docs/en/headless | 2026-12-17 查阅 |
| REF-claude-code-slash-commands | Slash commands in the Agent SDK | Claude Code 的官方文档，说明通过用户消息送入 `/compact`、`/clear` 和 `/rename` 等斜杠命令 | https://code.claude.com/docs/en/agent-sdk/slash-commands | 2026-12-17 查阅 |
| REF-github-cli | GitHub CLI manual | GitHub 命令行工具 `gh` 的手册，包括登录和取得凭据的 `gh auth token` | https://cli.github.com/manual | 2.87.3 |
| REF-github-ssh-443 | Using SSH over the HTTPS port | GitHub 的官方文档，说明 22 端口不通时怎样让 SSH 走 443 端口，用的主机名是 `ssh.github.com` | https://docs.github.com/en/authentication/troubleshooting-ssh/using-ssh-over-the-https-port | 2026-12-16 查阅 |
| REF-github-rate-limits | Rate limits for the REST API | GitHub 的官方文档，说明 REST API 每小时的配额、临时限流的条件，以及被限流之后要等多久 | https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api | 2022-11-28 |
| REF-github-rest | GitHub REST API | GitHub 的仓库、issue、评论、pull request 和 Actions 接口 | https://docs.github.com/en/rest | 2022-11-28 |
| REF-szz | When Do Changes Induce Fixes? | Śliwerski、Zimmermann 和 Zeller 的论文，提出从修复缺陷的提交出发，用版本历史找出引入缺陷的提交，这一办法后来称为 SZZ 算法 | https://doi.org/10.1145/1083142.1083147 | MSR 2005 |
| REF-linguist | Linguist overrides | GitHub 识别仓库语言的开源库 Linguist 的文档，说明怎样在 `.gitattributes` 里用 `linguist-generated` 和 `linguist-documentation` 标记文件 | https://github.com/github-linguist/linguist/blob/main/docs/overrides.md | 2026-12-18 查阅 |
| REF-tmux | tmux | 终端复用器 tmux 的项目文档，说明 session、window、pane 及其选项、控制模式和命令行 | https://github.com/tmux/tmux/wiki | 3.4 |
| REF-atkinson-hyperlegible-next | Atkinson Hyperlegible Next | 无衬线字体，字形把易混淆的字符区分开，是可变字体，google/fonts 仓库收录它的发布文件和许可文本 | https://github.com/google/fonts/tree/d50d12f162efc7bde4ce60f64b03949c56c9f317/ofl/atkinsonhyperlegiblenext | 2.001（google/fonts d50d12f） |
| REF-atkinson-hyperlegible-mono | Atkinson Hyperlegible Mono | 等宽字体，字形把易混淆的字符区分开，google/fonts 仓库收录它的发布文件和许可文本 | https://github.com/google/fonts/tree/d50d12f162efc7bde4ce60f64b03949c56c9f317/ofl/atkinsonhyperlegiblemono | 2.001（google/fonts d50d12f） |
| REF-ofl | SIL Open Font License | 字体许可证，允许使用、研究、修改和再分发字体，附带声明保留字体名的机制 | https://openfontlicense.org | 1.1 |
| REF-commonmark | CommonMark Spec | Markdown 的规范化定义，规定块级和行内元素的解析规则，包括 HTML 块、链接引用定义和列表怎样认出；devflow 用的 goldmark 实现它 | https://spec.commonmark.org/0.31.2/ | 0.31.2（goldmark v1.8.7 实现的版本） |
| REF-goldmark | goldmark | Go 语言的 Markdown 解析器，实现 CommonMark，MIT 许可 | https://github.com/yuin/goldmark | v1.8.7 |

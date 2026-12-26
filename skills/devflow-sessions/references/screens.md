# 拦路画面怎么认、怎么答

读屏用 `ds.py screen <session>:<会话名>`。先读懂它在问什么，再按键。Claude Code 的版本不同，文字会有出入，下面给的是识别的依据，不是逐字对照表；拿不准时多读几行，不要凭印象按键。

按键用 `ds.py keys <目标> <键名>...`，键名是 tmux 的写法：`Enter`、`Escape`、`Up`、`Down`、`Tab`、数字键直接写数字。往输入框里打一行字用 `ds.py say <目标> --text "..."`。

## 正常的画面

底部有权限模式一行，例如 `auto mode on`、`bypass permissions on`，旁边是 `shift+tab to cycle`。正在工作时还有 `esc to interrupt`。这种画面不用处理。

输入框里灰色的字是 Claude Code 给的输入建议，不是谁打进去的，不要当成待发送的内容；`watch.py` 把只有灰字的输入框当作空的。

有后台任务或子代理在运行时，状态行下面多出一张列表：可能有一行 `↑/↓ to select`，可能有一行 `● main`，下面每个任务或子代理一行。列表可能很长，有几十行，行数太多时会折成一行 `↓ N more`（向上滚动后是 `↑ N more`），这一行也算列表行，只有任务没有子代理时不一定有 `● main` 行。这不是对话框，不用回答，也不用按键。输入框里偶尔出现的灰色文字是 Claude Code 预测的下一句话，不是用户正在输入，过一会儿自己消失。两样都不要去按键。

## 权限提示

问的是能不能执行某个命令或改某个文件，下面是带编号的选项，常见的是“Yes”“Yes，以后不再问”“No”，底部有 `Esc to cancel`。

- 按 SKILL.md 的三类判断。同意按对应的数字，只同意这一次；不要选“以后不再问”，那会改它的权限设置。
- 否决按“No”对应的数字或 `Escape`，然后用一句话告诉它原因和可以怎么继续。

以跳过权限确认方式启动的 engineer 一般不会出现这种提示。

## 提问对话框

会话用提问工具问用户时出现：一个问题，几个选项，底部是 `Enter to select · ↑/↓ to navigate · Esc to cancel`。报警类型是 `question-unanswered` 时，报警里已经带了问题原文和各个选项。

- 属于“直接同意”或“直接否决”的，用 `Up`、`Down` 移到对应选项，按 `Enter`。
- 属于用户才能定的，不替用户选：按 `Escape` 关掉对话框，再告诉它这件事留给用户，让它登记成待用户决定的事项，先做不依赖答案的工作。
- 多个问题连在一起时，每答一个再读一次屏。

无人值守的 architect 照规定不该弹出这种对话框；弹出来了，处理之后提醒它现在是无人值守。

## 启动时的画面

- auto 模式的说明，底部是 `enter to continue · esc to cancel`：按 `Enter`，保持 auto 模式。
- 是否信任这个目录：项目目录是用户登记过的，选信任。
- 预授权：补充提示词已经说明不用问。仍然问了的，逐项全部同意。
- 名字已有人使用：`ds.py` 启动前查过重名，正常不会出现。出现了说明有另一个同名会话，停下来告诉用户，不要选“接替”。

## 退出确认

在输入框里打 `/exit` 之后，会话有后台任务（例如查询通知的定时任务）时会再问一次：`Exit and stop tasks` 和 `Stay`，底部是 `enter to confirm · esc to cancel`。这是用户安排的重启里你自己发起的退出，按 `Enter` 确认。

## 用量限额

受管会话停在 5 小时限额或 7 天限额上时，会话记录里能看到 `You've hit your 5-hour limit · resets …`、`∷ Usage limit reached · set to continue automatically at …` 这样的提示，输入框下面是 `⚠ Usage limit reached · limit resets … · clau.de/wrap-up` 和 `Continuing automatically at … · esc to cancel`，再下面是平常的底栏。7 天限额的画面没见过，按同一模板推测，写的是 `weekly limit`。

这种画面不用回答，也不要按任何键，尤其不要按 `Escape`，那会取消 Claude Code 自带的到点自动继续。`watch.py` 会自己往输入框打重试，每次尝试记在状态目录的 `limit-retry.log` 里。

## 只有用户能解决的

屏幕上出现登录失效、余额不足、花费限额这类信息时，按键解决不了。告诉用户，并经 peers 或输入框告诉那个会话原因。

## 会话已退出

pane 里最后一行是 `[devflow-sessions] <名字> exited with status <退出码> at <时间>`，下面是 tmux 的 `Pane is dead`。这是意外退出，照 SKILL.md 的“意外退出”一节处理。

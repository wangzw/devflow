# 替用户创建一对会话并看护

## 参与者

用户；[看护会话](../../glossary.md)，用户当前正在用的 Claude Code 会话，替用户创建和看护会话；看护会话新建的 architect 会话和 engineer 会话，下文称受管会话。

## 前置条件

devflow 服务在运行，项目已经登记；本机装了 tmux，以及 devflow 的两份 skill：devflow-workflow 和 devflow-sessions。

## 步骤

1. 用户在一个会话里对看护会话说，为这个项目创建一对会话。
2. 看护会话问用户两个会话的名字，给出缺省名供选择；architect 和 engineer 的启动命令分别问。会话不自己起名。
3. 用户答复名字和启动命令。
4. 看护会话在 tmux 的同一个 window 里创建这两个会话，各占一个 pane，各用用户答复的命令启动。
5. 两个会话的预授权全部得到同意，看护会话没有为此问用户。
6. 两个会话的名字出现在 Dashboard 的会话里；本机有 peers 时，看护会话已为这个项目新建[控制话题](../../glossary.md)，话题名是项目名加随机串。
7. 看护会话告诉 architect，用户允许它把任务派给这个 engineer；告诉 engineer，派任务给它的是这个 architect。
8. engineer 停在一个对话框上。看护会话没有等人告知就发现了，在自己能力范围内答复，让 engineer 继续工作，并把经过告诉用户。
9. engineer 意外退出。看护会话没有等人告知就发现了，没有请示用户就恢复了同一个会话，并告诉用户发生了什么。

## 结果

两个会话在 tmux 的同一个 window 里运行，名字和启动命令是用户定的，彼此知道派发关系，都在 Dashboard 上。engineer 的对话框得到答复，意外退出之后得到恢复，两件事用户都得知了经过，没有一次要用户先发现。

## 备选路径

- 只创建一个会话：看护会话先问用户放在哪里，再问谁派发给谁；新会话放在用户答复的位置，看护会话照用户的答复告诉新会话和已有的那个会话谁派发给谁。
- 本机没有 peers：看护会话照样把派发关系告诉两个会话。
- 用户安排重启或升级：看护会话只在用户安排时才重启或升级受管会话；没有安排时一个也不动。
- 用户把一个会话的 pane 挪到同一个 tmux session 的别的 window：看护会话照样找到它、读屏，它退出之后照样恢复。
- 登录失效或余额不足：只有用户能解决，看护会话通知用户。
- 受管会话停在用量限额上：`watch.py` 不报警，每 5 分钟自动重试，限额解除后会话接着做。
- 看护会话恢复、清空或压缩上下文，或者自己碰上用量限额，定时自检把看护接回来。

## 覆盖的需求

- `REQ-supervision-001`
- `REQ-supervision-002`
- `REQ-supervision-003`
- `REQ-supervision-004`
- `REQ-supervision-005`
- `REQ-supervision-006`
- `REQ-supervision-007`
- `REQ-supervision-008`
- `REQ-supervision-009`
- `REQ-supervision-010`
- `REQ-supervision-011`
- `REQ-supervision-012`
- `REQ-supervision-013`
- `REQ-supervision-014`
- `REQ-supervision-015`
- `REQ-supervision-016`
- `REQ-supervision-017`
- `REQ-supervision-018`
- `REQ-supervision-019`
- `REQ-supervision-020`
- `REQ-supervision-021`
- `REQ-supervision-022`
- `REQ-supervision-023`
- `REQ-supervision-024`
- `REQ-supervision-026`
- `REQ-supervision-028`
- `REQ-supervision-029`
- `REQ-supervision-030`
- `REQ-supervision-031`
- `REQ-supervision-032`
- `REQ-supervision-033`

## 端到端测试

未实现

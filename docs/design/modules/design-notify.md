# notify 模块

`notify` 位于 `internal/notify`，在 `ledger` 之上、`reconcile` 之下。它按次序处理账的变化和外部变化，查表得出每个事件发给谁，把[通知](../../glossary.md)和名单保存下来，会话用 `notify.list` 来取。它不推导依赖是否满足，不发现异常，也不关心接收者在不在线、有没有处理。可以把它看成一个分信的人：来一件事，查一次名册，编号入柜，收信的人定时来取。

先读核心概念、职责和[事件与接收者](#事件与接收者)，再读核心算法与流程开头的走查。其余各节供实现和查证时使用。

## 核心概念

产生和取得是分开的两半，中间只隔着数据库里的通知表。

产生的一半只有一个执行者。它从 `ledger` 和 `external` 取下一条变化，在一个事务里保存得到的通知并前移处理位置。没有提交就等于没有处理，重启之后再来一次；提交了就不会再处理，所以通知不丢也不重（REQ-notice-028）。

取得的一半由会话驱动。会话定时来查，带来自己最后收到的编号；服务立即返回编号更大的、发给它的通知，没有就返回空列表（[ADR-notify-polling](../../adr/adr-notify-polling.md)）。服务不记录谁收到了哪里，所以会话退出、服务重启和连接断开都只是让会话晚一点来取。

## 职责

- 处理账的变化和外部变化，按[事件与接收者](#事件与接收者)得出名单，保存通知并编号（REQ-notice-024）。
- 为 `reconcile` 保存异常的通知（REQ-notice-011）。
- 提供 `notify.list`，立即返回发给本会话的新通知（REQ-notice-001）。
- 删除超过保留期的通知。

### 非职责

- 判断依赖满足、任务的单元全部结束和条目结束，由 [ledger](design-ledger.md) 负责。
- 读取评论和 CI，由 [external](design-external.md) 负责。
- 发现异常，规定异常发给谁，由 [reconcile](design-reconcile.md) 负责。
- 传递会话之间的消息，由会话自己发送。派发、送审、退回和批准因此不产生通知（REQ-notice-013）。
- 通知合并段的检查结果，由 [train](design-train.md) 负责（REQ-notice-014）。
- 记录会话收到或处理到哪里，由会话自己记住。
- 会话什么时候查询、收到通知之后做什么，见 [skill](design-skill.md)。
- 判断会话[在线](../../glossary.md)，由 [session](design-session.md) 负责。

## 外部接口契约

### 供其他模块调用

```go
type Notice struct {
    Project    external.ProjectID // 0 表示不属于某一个项目
    Item       ledger.ItemID      // 0 表示没有条目
    Event      string
    Text       string
    Data       json.RawMessage    // 异常写 {"anomalies": [编号]}
    Recipients []session.SessionID
    At         time.Time          // 事情发生的时刻
}

func Publish(tx *gorm.DB, n Notice) (int64, error)
```

| 方法 | 语义 |
|---|---|
| `Publish` | 在调用方的事务里保存一条通知，返回编号。名单先去掉重复的和空缺的；剩下为空时不保存，返回 0（REQ-notice-012、REQ-notice-018）。事务提交之后，接收者查询就能得到 |

### notify.list

`GET /api/v1/notify/list`，查一次就返回，不等待新的通知。它不要求会话在某个项目里，返回发给本会话的全部项目的通知。

| 参数 | 含义 |
|---|---|
| `after` | 可选，通知编号。返回编号大于它的通知（REQ-notice-025）。不写，或者大于现有的最大编号，返回保留期内的全部（REQ-notice-026） |

```json
{
  "notifications": [
    {
      "number": 61,
      "at": "2026-12-16T15:02:10+08:00",
      "project": "example/app",
      "event": "unit-landed",
      "item": {
        "id": 12,
        "kind": "unit",
        "title": "Use default on truncation",
        "issue": "example/app#41",
        "status": "Landed"
      },
      "text": "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
      "recipients": ["engineer-1"]
    }
  ],
  "last": 61,
  "more": false
}
```

| 字段 | 含义 |
|---|---|
| `notifications` | 按编号从小到大，一次最多 100 条，正文合计最多 32 KiB，但至少一条 |
| `last` | 本次返回的最大编号，下一次作为 `after` |
| `more` | 还有没返回的通知。带上 `last` 再查询就得到 |
| `anomalies` | 只在 `event` 是 `anomaly` 时有，是这条通知包含的异常编号，用于 `reconcile.dismiss` |

没有新通知时，应答只有一个空列表，省去 `last` 和 `more`，会话继续用原来的编号。空闲的会话反复查询，大多数应答都是这一种：

```json
{"notifications": []}
```

错误码用到 `no-session-key`、`not-registered`、`taken-over` 和 `invalid-argument`，含义见[错误模型](../architecture.md#错误模型)。

稳定性：以上签名、工具的参数和返回、事件的取值是契约。正文是给会话读的文字，其他程序不得解析。

## 依赖

| 依赖 | 用途 | 约束 |
|---|---|---|
| `ledger` | 账的变化，条目和它的 owner、assignee，待定事项，提交属于哪个单元 | 只读，不从事件重新推导 |
| `session` | 识别调用者，把会话编号换成名字 | 通知里只存编号 |
| `external` | 外部变化，项目 | 只在事务里读，不触发观察 |
| speed 的 HTTP、MCP 和数据库模块（[REF-speed](../../references.md)） | 提供工具，保存通知 | 工具的应答是普通的 JSON，不用推送 |

依赖都指向下层，符合[架构不变量](../architecture.md#架构不变量)。

## UML 图

```mermaid
sequenceDiagram
    participant E as engineer-1
    participant W as notify.list
    participant P as 处理变化
    participant D as 数据库
    E->>W: after=57
    W->>D: 同一只读事务：识别调用者，查编号大于 57 的通知
    D-->>W: 没有
    W-->>E: 立即返回空列表
    P->>D: 同一事务：保存 61 号和名单，前移处理位置
    Note over E,P: 会话空闲，下一次查询在 10 分钟之内
    E->>W: after=57
    W->>D: 同一只读事务：识别调用者，查编号大于 57 的通知
    D-->>W: 61 号
    W-->>E: 返回，last=61
    P->>D: 同一事务：保存 62 号和名单，前移处理位置
    E->>W: after=61
    W->>D: 同一只读事务：识别调用者，查编号大于 61 的通知
    D-->>W: 62 号
    W-->>E: 返回，last=62
```

查询和保存互不等待，查询之后才提交的通知由下一次查询取得。识别调用者和查通知在同一个只读事务里，所以已被接替的会话取不到发给这个名字的通知。

## 核心数据结构

| 表 | 一行是什么 | 字段 |
|---|---|---|
| `notifications` | 一条通知 | `number`、`project_id`、`item_id`、`event`、`at`、`text`、`data`、`created_at` |
| `notification_recipients` | 一条通知的一个接收者 | `number`、`session_id` |
| `notify_positions` | 两种变化各处理到哪里 | `stream`（`ledger` 或 `external`）、`seq` |

`at` 是事情发生的时刻，对外显示；`created_at` 是保存的时刻，只用来计算保留期。两者可能相差很久，例如停机期间的评论，按 `at` 计算会在会话读到之前就过期。

`data` 保存产生通知时项目的名字，条目的种类、标题、issue 和状态，以及异常的编号。仓库改名之后，已保存的通知仍写原来的名字。正文和 `data` 保存之后不再改变，所以先后来取的接收者看到的内容相同（REQ-notice-022）。会话名是例外：名单存编号，返回时换成当前的名字，与 Claude Code 里的会话名一致（REQ-session-002、REQ-session-009）。正文里因此不写会话名。

## 核心算法与流程

### 走查

初始状态：单元 12 属于任务 9，assignee 是 engineer-1；单元 15 等单元 12 落地才能开工，没有派发，owner 是 architect-a。最大的通知编号是 60，`notify_positions` 是 `ledger: 310`、`external: 200`。engineer-1 最后收到的是 60 号，architect-a 最后收到的是 58 号。

| 步骤 | 发生了什么 | 提交之后的数据库 |
|---|---|---|
| 1 | `external` 看到目标分支移动，追加外部变化 201 | 通知不变 |
| 2 | `notify` 取出 201。`target-moved` 不在对照表里，只前移位置 | `external: 201` |
| 3 | `ledger` 登记单元 12 落地，在同一个事务里追加账的变化 311：`event`，落地；312：`dependency-met`，单元 15 的开工 | 通知不变 |
| 4 | `notify` 处理 311：单元 12 有上级，只有 `unit-landed`，发给 assignee | 通知 61，名单 engineer-1，`ledger: 311` |
| 5 | engineer-1 查询，`after=60`，返回 61 号 | 不变 |
| 6 | 处理 312 的事务提交之前服务被杀掉 | 仍是 `ledger: 311`，没有 62 号 |
| 7 | 服务重启，从 312 继续：单元 15 没有派发，发给 owner | 通知 62，名单 architect-a，`ledger: 312` |
| 8 | architect-a 查询，`after=58`，返回 62 号 | 不变 |

一件事引起两个事件，得到两个编号和各自的名单（REQ-notice-023）。architect-a 在通知产生之后很久才来查询，也没有丢（REQ-notice-027）。

### 事件与接收者

下表是全部的通知。没有列出的变化只前移处理位置，其中包括派发、送审、退回、批准和 issue 的关闭与重开（REQ-notice-013、REQ-notice-017）。

| 通知的 `event` | 由什么产生 | 接收者 | 去掉登记这件事的会话 |
|---|---|---|---|
| `dependency-met` | 账的变化 `dependency-met` | 等待的条目：派发过的是 assignee，没有派发的是 owner（REQ-notice-002） | 否 |
| `dependency-unmet` | 账的变化 `dependency-unmet` | 同上 | 否 |
| `unit-landed` | 账的变化 `event`，单元落地 | 单元的 assignee（REQ-notice-003） | 是 |
| `task-units-ended` | 账的变化 `children-ended` | 任务的 owner（REQ-notice-004） | 否 |
| `unit-ended` | 账的变化 `event`，没有上级的单元落地、完成或撤回 | 单元的 owner（REQ-notice-006） | 是 |
| `issue-comment` | 外部变化 `issue-comment`，issue 有对应的条目 | 条目的 owner（REQ-notice-007） | 不适用 |
| `pending-resolved` | 账的变化 `pending-resolved` | 条目的 owner 和 assignee；没有条目的，是提出它的会话（REQ-notice-009） | 是 |
| `target-ci-failed` | 外部变化 `target-ci-failed` | 项目全部条目的 owner，包括已结束的条目，去掉重复的（REQ-notice-010） | 不适用 |
| `target-ci-recovered` | 外部变化 `target-ci-recovered` | 同上 | 不适用 |
| `anomaly` | `reconcile` 调用 `Publish` | 由 `reconcile` 给出（REQ-notice-011） | 否 |

得出名单的规则：

1. 接收者取处理这条变化时条目的 owner 和 assignee，所以换人之后的通知发给新的会话（REQ-notice-019）。工作项用所属单元的 owner、assignee 和是否派发过。
2. 登记一件事的会话自己知道这件事，所以上表最后一列为“是”的去掉它（REQ-notice-015）。依赖和单元全部结束是推导出来的，登记的会话不一定想得到，所以照发（REQ-notice-016）。由服务登记的事没有登记人，不去掉任何会话。
3. 名单只列实际发给的会话，表示发给了谁，不表示对方已经看到。去掉之后为空的不产生通知，也不占用编号。
4. 任务已经结束的不产生 `children-ended`，由 `ledger` 保证（REQ-notice-005）。
5. CI 的失败和恢复只表示检查的结果。合并列车能不能继续接收，以 [train](design-train.md) 为准（REQ-architect-035）。
6. 会话和用户使用同一个 GitHub 账号，分不出评论是谁写的，所以新评论一律通知 owner，包括会话自己写的。
7. 补登的落地、完成和撤回，只有成为条目最近一件改变状态的事时，才产生 `unit-landed` 和 `unit-ended`。它之后还有别的事改变过状态的，条目不是因为它而结束，不产生。补登引起的依赖变化照常通知。
8. 处理变化 `event` 时，这件事已经删除的，不产生通知。删除引起的依赖变化照常通知，已经保存的通知不收回。

### 处理变化

```mermaid
flowchart TB
    wake["启动、被唤醒，或者过了 1 分钟"] --> peek["从两种变化各取下一条"]
    peek --> any{"有没有"}
    any -->|没有| wake
    any -->|有| pick["取发生时刻较早的一条，相同时先取账的变化"]
    pick --> tx["开始事务：查条目和接收者，写正文，保存通知和名单，前移这一种的位置"]
    tx --> done{"提交成功"}
    done -->|是| peek
    done -->|否| retry["隔一段时间重试同一条"]
    retry --> tx
```

每条变化用一个事务，前一条提交之后才处理后一条，所以编号的次序就是处理的次序。同一种变化严格按序号处理，发生时刻只用来决定两种之间谁先。

处理失败时一直重试同一条，从 1 秒起逐次加倍，最长 1 分钟，不跳过。跳过会让一条通知无声地丢失。

`reconcile` 的通知在它自己的事务里用同一张表编号。SQLite 同时只有一个写事务，所以编号仍然递增，不会交错。

### 正文

正文的第一行写发生了什么，以后每行写一项关键信息，不写下一步该做什么（REQ-notice-020、REQ-notice-021）。编号、时间、条目和名单在各自的字段里，正文不重复编号、时间和名单。

条目写作 `Unit 12 (example/app#41 Use default on truncation)`，没有 issue 的省去 issue，下表用 `{条目}` 代表它。提交写前 7 位。

| `event` | 第一行 | 以后各行 |
|---|---|---|
| `dependency-met` | `{条目}: dependencies blocking start are all satisfied` | `Cause: {条目} Landed`；由改动依赖引起的写 `Cause: dependency changed`；由删除引起的写 `Cause: {条目} deleted the mistakenly registered Approved` |
| `dependency-unmet` | `{条目}: dependencies blocking start are no longer satisfied` | 起因，同上 |
| `unit-landed` | `{条目} landed` | 提交，例如 `Commit a1b2c3d` |
| `task-units-ended` | `all units of {条目} have ended` | `ledger.Summary` 给出的汇总，例如 `6 units, 5 landed, 1 withdrawn` |
| `unit-ended` | `{条目} ended: Landed` | 提交，或者撤回的原因，例如 `Reason: plan no longer needed` |
| `issue-comment` | `{条目} has a new issue comment` | `Author: ...`、`Link: ...`、`Comment: ...`，评论取前 500 个字 |
| `pending-resolved` | `Pending item 5 has a resolution: {待定事项的问题}` | `Resolution: ...` |
| `target-ci-failed` | `Target branch main CI failed` | 提交和它属于哪个单元，不属于任何单元的也写明；失败的检查；链接。例如 `Commit a1b2c3d, in {条目}` 或 `Commit a1b2c3d, not in any unit`、`Failed checks: ...`、`Link: ...` |
| `target-ci-recovered` | `Target branch main CI recovered` | 提交，例如 `Commit a1b2c3d` |
| `anomaly` | 由 `reconcile` 给出 | 由 `reconcile` 给出 |

限制上车的依赖把“start”换成“boarding”。起因用状态显示名，取自变化里记下的事件，不查当前状态，因为处理时状态可能又变了；事件为 `started` 时写“restarted”，由删除引起的写“deleted the mistakenly registered start”，其他事件仍用状态显示名。提交属于哪个单元由 `ledger.UnitOf` 得出。评论是外部写入的文字，原样放进正文，不解释其中的内容。

正文最长 8 KiB，超过的在整行处截断，最后一行写明省略了几行，例如“1 more line omitted”或“3 more lines omitted”。第一行自己就超过的，或者第一行连同最后一行放不下的，在字符边界截断。一次核对发现许多同类异常时会遇到，`anomalies` 仍列出全部编号（REQ-reconcile-033）。

### 查询

一次 `notify.list` 在一个只读事务里完成：

1. 识别调用者，失败就以这个错误结束。
2. `after` 大于现有的最大编号时按没有写处理。账重新建立之后编号从头开始，会话手里的编号可能比现有的都大，照原样比较会漏掉通知。
3. 按编号从小到大，取编号大于 `after`、名单里有本会话的通知，到上限为止；后面还有的，`more` 为真。
4. 把名单里的编号换成会话现在的名字，返回。

同一个会话同时查询几次，各得各的结果，互不影响。通知返回之后不再提醒（REQ-notice-030）。会话带着同一个 `after` 再来，得到的是同样的通知，所以应答在途中丢失时，会话再查一次就能补上。

### 保留

通知从保存的时刻起保留一段时间，由 [host](design-host.md) 的配置 `notify.retention` 给出。每小时删除一次过期的通知和名单。编号不复用，删除不影响递增。带着过期编号来的会话，得到还保留着的全部通知，更早的已经不能取得，由它查询账和异常得知现状。

## 错误与失败语义

| 情况 | 结果 |
|---|---|
| 服务停着 | 调用立即连接失败。恢复之后会话照常查询，按编号补齐，不用重新登记名字（REQ-operations-016） |
| 服务停着期间的外部变化 | `external` 和 `ledger` 恢复后追加变化，照常产生通知（REQ-operations-017） |
| 处理变化时数据库出错 | 重试同一条，后面的等着。已保存的通知照常能查到 |
| 变化指向的条目没有 owner 或 assignee | 只发给其余的接收者，都没有的不产生通知 |
| issue 的评论早于条目的登记 | 处理时没有对应的条目，不产生通知，以后登记了也不补发 |

`notify.list` 不改变任何数据，可以随意重复调用。

## 并发与事务边界

- 处理变化的执行者只有一个。保存通知、保存名单和前移处理位置在同一个事务里。
- `Publish` 使用调用方的事务，与异常标为已通知一起提交或一起撤销。
- 每次查询用一个短的只读事务，不取写锁。

## 实现状态

| 能力 | 状态 | 代码 |
|---|---|---|
| 处理变化和得出名单 | 已实现 | `internal/notify/processor.go`、`internal/notify/recipients` |
| 编号和保存 | 已实现 | `internal/notify/publish.go` |
| `notify.list` | 已实现 | `internal/notify/list.go`、`internal/notify/page.go` |
| 保留期 | 已实现 | `internal/notify/retention.go` |

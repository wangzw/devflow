# target 按模式动态注册

## 背景

合并列车的 target 通常是项目的目标分支，但集成分支会临时出现，用完即删。把 target 逐个写进配置，每加一个集成分支就要改配置，成本高且容易遗漏。合并列车会更新 target 分支，不能对任意远端分支开放，否则服务会把一个误写的 feature 分支当作落点。

devflow 是每台机器一个的服务，同一个进程和数据库管理全部已登记项目。每个项目的 target 记录和队列互相隔离，调用通过 `project` 参数或会话默认项目落到某一个项目。train 模块缺省装配（`train.enabled` 缺省 `true`），显式 `train.enabled: false` 才关闭运行时；启用后所有已登记项目都使用 train，没有项目级开关。已有数据目录记录了 train 迁移时，关闭只停用运行时，已发布的 train 迁移仍作为休眠 schema 保留在迁移和指纹集内。

## 考虑过的选项

### 静态列出 target

配置逐个声明 target，每个 target 带自己的 CI 设置。

**否决**：临时集成分支每次出现都要改配置文件，与“验收后立即提交”的目标冲突；项目登记已经给出了目标分支，再维护一份静态列表会重复。

### 任意存在的分支

任何远端分支都可以作为 target。

**否决**：服务的落地操作会更新 target，任意分支意味着误把 feature 分支当作落点也会执行。

### 默认 target 加模式白名单

项目登记的目标分支作为默认 target，配置声明允许的名称模式，匹配模式的 target 在第一次查询、提交或订阅时自动注册。

**采纳**，见决策。

## 决策

项目登记时的目标分支是默认 target，`train.default-target` 不再支持。`train.allowed-targets` 声明允许的 target 分支模式列表；未设置时等于该项目的目标分支，可按全局配置并由 `train.projects.<owner/repo>` 按项目覆盖，匹配忽略大小写。单独的 `*` 匹配任意分支名（包括 `/`），其他模式按 `path.Match` 匹配且 `*` 不跨 `/`；模式不能为空且必须是合法模式。`train.max-targets` 限制每个项目已注册的 target 数，缺省 `64`，取 `1` 到 `1000`。

target 匹配 `train.allowed-targets` 且远端存在时，在第一次 `train.status`、`train.submit`、HTTP `train.watch` 或 `train.event` 订阅（Guard 重放 `train.status`）时自动创建记录并读取 target head，不需要改配置。不匹配的 target 返回 `invalid-argument`，附 target 与允许的模式；远端不存在返回 `not-found`；已注册数达到 `train.max-targets` 时，新 target 返回带 `max_targets` 的 `conflict`，已有 target 继续使用。target 级 CI 由项目的分支保护与 workflow 决定，train 不保存 target 覆盖。

target 记录属于已登记项目；不同项目同名 target 的队列、容量、事件和游标互相隔离。所有 operation 都带 `project` 解析到项目，HTTP 调用没有会话时必须显式给出 `project=owner/repo`，MCP 与会话调用省略时使用会话默认项目；项目无法解析返回 `invalid-argument`，项目不存在返回 `not-found`。错误使用统一的 `internal/apperr.Error` 与 `urn:devflow:<code>`。

## 后果

**接受的代价：**

- 临时集成分支只要匹配模式即可使用，不需要改配置文件。临时分支删除后，target 记录保留并标记失效，不再参与调度；再次查询、提交或打开 `train.watch` 返回 `not-found`，已建立的 `train.event` 订阅先读出 `target_missing` 后结束。分支以后重新出现时，第一次查询、提交或订阅重新纳入。
- 服务拒绝未匹配的分支，train 不会更新任意分支。
- `targets` 行随临时分支积累，历史保留，不影响运行；`train.max-targets` 限制单个项目的数量，需要更多临时 target 时显式调高上限。
- target 级 CI 由项目的分支保护与 workflow 决定；train 不保存 target 覆盖，也不会为一个 target 复制一套 CI 配置。
- 模式写错会拒绝合法 target，错误信息同时给出 target 与配置的模式。`train.allowed-targets` 即使 `train.enabled=false` 也会在启动前校验，非法配置按 `config-error` 拒绝启动。

## 失效条件

集成分支命名没有规律，模式无法覆盖时，可以设置 `*`；`*` 是 match-all，匹配包括 `/` 在内的任意分支名，`*` 会降低 target 写操作的保护边界。如果因此需要按分支逐个审批或引入仓库级规则，重新考虑模式白名单的粒度。

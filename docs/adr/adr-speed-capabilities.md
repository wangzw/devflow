# speed 缺的能力由 speed 提供，devflow 不自建

## 背景

devflow 的服务建在 speed（[REF-speed](../references.md)）之上：配置、日志、SQLite、HTTP、MCP 和探针都用 speed 的模块，speed 已有的能力不另写。devflow 用到的基础能力里，有的 speed 没有，有的 speed 有但不能照原样用，有的 speed 的行为不对或者没有写明。这些地方属于基础能力，不属于 devflow 的业务，需求提给 speed 之后，由 speed 决定提供什么、以什么形状提供。

devflow 的一部分工作与提给 speed 的能力重叠：speed 提供之后，这部分要建在 speed 的能力上。另一部分工作不依赖这些能力。

## 考虑过的选项

### 在 devflow 里先实现一套过渡的做法

speed 缺的能力由 devflow 自己实现，speed 的行为不对的地方由 devflow 绕开，等 speed 提供之后再换掉。

**否决**：过渡的实现重复了本该属于基础能力的东西，之后会和 speed 的实现越走越远；绕开之后 devflow 照常工作，speed 也就看不到这项需求。

### 重叠的部分先按自己的设计建起来，speed 提供之后再替换

与提给 speed 的能力重叠的部分，devflow 先设计并实现，speed 提供之后改建在 speed 的能力上。

**否决**：同一部分要设计和实现两遍，替换时还要迁移已有的数据和会话的用法。speed 最后提供的能力的形状由 speed 定，先写下的设计以猜测的形状为前提，speed 给出之后可能要重写。

### 与 speed 重叠的部分等 speed，不受阻塞的部分先做

需求提给 speed；与它重叠的部分，设计和实现都等 speed 的答复，不受阻塞的部分照常进行。

**采纳**，见决策。

## 决策

采纳与 speed 重叠的部分等 speed，不受阻塞的部分先做。

- devflow 不为 speed 没有、不够用、行为不对或者没有写明的地方自建基础设施，需求提给 speed。
- 与提给 speed 的能力重叠的工作，设计和实现都等 speed，不先自建再替换。
- speed 不阻塞的工作照常设计和实现。

等 speed 的部分和各自等的能力列在[架构](../design/architecture.md#以-speed-的能力为前提)。

## 后果

基础能力只在 speed 里实现一次，新做的部分里没有要在 speed 提供之后拆掉的，speed 也看得到 devflow 的每一项需求。devflow 里已有的这类自建和绕开的写法保持现状，speed 提供对应的能力之后换掉。设计文档在 speed 定下一项能力的行为之后才写依赖它的部分：speed 已经交付的能力按标识符引用，还没交付的按行为写。

**接受的代价：**

- 依赖 speed 的部分在 speed 交付之前不能实现，其间用户没有这部分功能；devflow 依赖的 speed 版本含有所需的能力之后才能上线。

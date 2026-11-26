# Spec Delta

## Purpose

规定仓库级受管实例状态的读取、依赖输出提取，以及 Apply 写回时 `current` 与 `deposed` 两个槽位的演进，使编排器能对账、传递上游输出并在替换中断后继续清理旧实例。

## ADDED Requirements

### Requirement: 已生效状态按仓库读取

系统 SHALL 按 `repo_id` 返回已生效状态记录，且每条记录的 `import_from_spec_id` 为空字符串。调用方传入非空 `block_id` 列表时，结果 SHALL 只包含这些地址。没有匹配记录时 SHALL 返回空结果且不视为错误。同一 `(repo_id, block_id)` SHALL 最多存在一条记录。

#### Scenario: 全量读取时跳过暂存记录

- **WHEN** 仓库同时存在 `import_from_spec_id=""` 的记录和 `import_from_spec_id="spec-001"` 的记录，且调用方未指定 `block_id`
- **THEN** 结果 SHALL 只包含已生效记录，不包含 `spec-001` 那条记录

#### Scenario: 按地址过滤

- **WHEN** 调用方指定 `block_id` 列表且其中只有部分地址存在已生效记录
- **THEN** 结果 SHALL 只包含存在的已生效地址，缺失地址不产生错误

#### Scenario: 暂存记录转正后可立即读到

- **WHEN** 某条记录的 `import_from_spec_id` 从非空被清空为 `""`
- **THEN** 随后的已生效读取 SHALL 包含该记录

### Requirement: 依赖输出只取当前槽位

系统在批量提取上游依赖输出时 SHALL 只返回每个地址上 `current` 中的实例属性。`deposed` SHALL 被忽略。任一请求地址不存在已生效记录，或其 `current` 为空时，系统 SHALL 返回错误且错误信息包含每一个这样的 `block_id`，同时 SHALL NOT 返回部分结果。请求地址列表为空时 SHALL 返回空映射且不视为错误。

#### Scenario: 上游当前实例存在

- **WHEN** 请求的每个 `block_id` 都有已生效记录且 `current` 非空
- **THEN** 结果 SHALL 为这些地址到其 `current` 实例属性的映射

#### Scenario: 依赖缺失或当前槽位为空

- **WHEN** 请求包含一个不存在的地址和一个 `current` 为空的地址
- **THEN** 系统 SHALL 返回错误，错误信息同时包含这两个 `block_id`，且不返回依赖映射

#### Scenario: 只存在待销毁旧实例

- **WHEN** 请求地址的已生效记录没有 `current`，但 `deposed` 中仍有旧实例
- **THEN** 系统 SHALL 把该地址视为缺失并返回错误

### Requirement: 普通写回覆盖当前槽位

`DeposedKey` 为空的写回 SHALL 把给定实例写入 `current` 并更新 `last_flow_id`。记录不存在时 SHALL 新建，且 `deposed` 为 `{}`。记录已存在时 SHALL 保留原有 `deposed`。`kind` 只允许 `resource` 或 `data`；必填字段缺失或 `kind` 非法时 SHALL 返回 `InvalidParameter`（`2000001`）且不修改已有记录。

#### Scenario: 首次写回新建记录

- **WHEN** 目标 `(repo_id, block_id)` 不存在，且以空 `DeposedKey`、`kind=resource` 写回实例 `ins-new`
- **THEN** 系统 SHALL 新建记录，其 `current` 为 `ins-new`，`deposed` 为 `{}`，`last_flow_id` 为本次 Flow ID

#### Scenario: 再次写回只替换当前实例

- **WHEN** 记录已有 `current` 和非空 `deposed`，且以空 `DeposedKey` 写回新实例
- **THEN** `current` SHALL 变为新实例，原 `deposed` SHALL 保持不变

#### Scenario: 非法 kind 被拒绝

- **WHEN** 写回请求的 `kind` 不是 `resource` 或 `data`
- **THEN** 系统 SHALL 返回 `InvalidParameter`，且不新增或修改记录

### Requirement: 先建后删把旧实例移入待销毁槽位

`DeposedKey` 非空的写回 SHALL 将新实例写入 `current`，并在写回前把原 `current` 放进 `deposed[DeposedKey]`。原 `current` 为空时 SHALL NOT 写入空的待销毁条目。同一次写回对并发的已生效读取 SHALL 只呈现写回前或写回后的完整记录，不得呈现槽位移动到一半的状态。

#### Scenario: 新旧实例同时保留

- **WHEN** `block_id="tencentcloud_instance.web"` 的 `current` 为 `ins-old`，并以 `DeposedKey="k-1"` 写回 `ins-new`
- **THEN** 写回后 `current` SHALL 为 `ins-new`，且 `deposed["k-1"]` SHALL 为 `ins-old`

#### Scenario: 当前槽位为空时不制造空待销毁项

- **WHEN** 记录的 `current` 为空，且以非空 `DeposedKey` 写回新实例
- **THEN** `current` SHALL 为新实例，且 `deposed` SHALL NOT 新增该 key 的空对象

### Requirement: import 地址去掉前缀后按资源保存

写回地址以 `import.` 开头时，系统 SHALL 去掉这一次前缀，并把 `kind` 保存为 `resource`。后续移除 import 配置 SHALL NOT 因为前缀本身再产生一条独立状态记录。

#### Scenario: import 块写入目标资源地址

- **WHEN** 写回地址为 `import.tencentcloud_vpc.existing` 且请求 `kind` 不是 `resource`
- **THEN** 保存后的 `block_id` SHALL 为 `tencentcloud_vpc.existing`，`kind` SHALL 为 `resource`

#### Scenario: 半成品实例仍被保存

- **WHEN** 调用方在执行失败后仍然提交非空实例属性
- **THEN** 系统 SHALL 按同样的槽位规则保存该实例，不得因失败而丢弃非空属性

### Requirement: 销毁当前实例或待销毁旧实例

空 `DeposedKey` 的销毁：`deposed` 为 `{}` 时 SHALL 删除整行；`deposed` 非空时 SHALL 只把 `current` 置空并保留 `deposed`。非空 `DeposedKey` 的销毁 SHALL 只删除对应 key 并保留 `current`；若删除后 `current` 为空且 `deposed` 为 `{}`，SHALL 删除整行。目标记录或指定 key 已不存在时 SHALL 视为成功且不改动其他记录。

#### Scenario: 先建后删完成后只摘除旧实例

- **WHEN** `current` 为 `ins-new` 且 `deposed["k-1"]` 为 `ins-old`，随后以 `DeposedKey="k-1"` 销毁
- **THEN** `deposed` SHALL 为 `{}`，`current` SHALL 仍为 `ins-new`

#### Scenario: 没有待销毁实例时删除整行

- **WHEN** 记录的 `deposed` 为 `{}`，且以空 `DeposedKey` 销毁
- **THEN** 该 `(repo_id, block_id)` SHALL 不再存在

#### Scenario: 仍有旧实例时只清空当前槽位

- **WHEN** `deposed` 非空，且以空 `DeposedKey` 销毁
- **THEN** `current` SHALL 为空，`deposed` SHALL 保持不变，记录 SHALL 仍然存在

### Requirement: 新建记录保存业务归属且之后不可改

新建状态记录时 SHALL 保存调用方提供的 `bk_biz_id`（大于 0）以及调用上下文中的 `tenant_id`。已有记录的 `bk_biz_id` 与 `tenant_id` SHALL NOT 被后续写回或销毁修改。请求中的业务或租户与已有记录不一致时 SHALL 拒绝本次写操作并保持原记录不变。

#### Scenario: 新建时写入业务编号

- **WHEN** 以 `bk_biz_id=213` 首次写回一条状态
- **THEN** 保存的记录 SHALL 带有 `bk_biz_id=213` 和调用上下文中的 `tenant_id`

#### Scenario: 后续写回不能改归属

- **WHEN** 已有记录属于业务 `213`，而写回请求携带 `bk_biz_id=214`
- **THEN** 系统 SHALL 拒绝该请求，记录的 `bk_biz_id` SHALL 仍为 `213`

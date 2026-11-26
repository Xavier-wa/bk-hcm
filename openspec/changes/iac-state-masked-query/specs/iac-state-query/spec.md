# Spec Delta

## Purpose

规定业务侧按仓库分页查看受管实例摘要，以及按插件 Schema 脱敏后查看单实例详情的行为，避免暂存记录、跨业务记录和明文密钥被读出。

## ADDED Requirements

### Requirement: 分页返回已生效状态摘要

`POST /api/v1/iac/repo/{repo_id}/state/list` SHALL 只返回同时满足调用上下文 `tenant_id`、请求 `bk_biz_id`、路径 `repo_id` 且 `import_from_spec_id=""` 的记录，并按请求分页。每条摘要 SHALL 包含 `id`、`block_id`、`kind`、`has_current`、`plugin`、`plugin_instance_id`、`type_name`、`deposed_count`、`deposed_keys`、`last_flow_id`、`updated_at`。响应 SHALL NOT 包含实例属性、`private` 或 `identity`。`bk_biz_id` 缺失或小于等于 0 时 SHALL 返回 `InvalidParameter`。

#### Scenario: 摘要不带实例属性

- **WHEN** 已生效记录的 `current` 含 `password` 与 `private`，调用方按该仓库和业务查询第一页
- **THEN** 对应摘要 SHALL 包含 `has_current=true` 以及 `current` 上的插件三元组，且响应正文 SHALL NOT 出现 `password`、`private` 或实例属性对象

#### Scenario: 当前槽位为空时摘要仍给出插件身份

- **WHEN** 已生效记录的 `current` 为空，且 `deposed` 中有一个旧实例
- **THEN** `has_current` SHALL 为 `false`，`deposed_count` SHALL 为该旧实例个数，插件三元组 SHALL 取自该旧实例，`deposed_keys` SHALL 按字典序返回

#### Scenario: 暂存记录不出现在列表

- **WHEN** 同仓库存在 `import_from_spec_id="spec-001"` 的记录
- **THEN** 列表 SHALL NOT 包含该记录

### Requirement: 按 Schema 返回脱敏详情

`GET /api/v1/iac/repo/{repo_id}/state/{state_id}?bk_biz_id={bk_biz_id}` SHALL 在归属匹配且记录已生效时返回 `current` 与 `deposed`。系统 SHALL 按该槽位的插件、类型和 `kind` 对照 Schema，把 `sensitive=true` 的属性（含嵌套属性）替换为字符串 `"(sensitive value)"`，并移除 `private`。非敏感属性和 `identity` SHALL 保留。`bk_biz_id` 缺失或小于等于 0 时 SHALL 返回 `InvalidParameter`。

#### Scenario: 敏感字段被替换且 private 被移除

- **WHEN** 实例属性含 Schema 标记为敏感的 `password`，同时槽位带有 `private`
- **THEN** 响应中 `password` SHALL 为 `"(sensitive value)"`，且该槽位 SHALL NOT 包含 `private`

#### Scenario: 嵌套敏感属性同样脱敏

- **WHEN** 实例属性的嵌套对象里有 Schema 标记为敏感的字段
- **THEN** 该嵌套字段 SHALL 被替换为 `"(sensitive value)"`，同层非敏感字段 SHALL 保持原值

#### Scenario: 待销毁槽位按各自类型脱敏

- **WHEN** `deposed` 中的旧实例含敏感属性
- **THEN** 该旧实例 SHALL 按它自己的插件类型完成同样的替换与 `private` 移除

### Requirement: Schema 不可用时拒绝返回明文

无法取得对应 Schema、Schema 中不存在该类型，或属性结构不足以判断是否敏感时，详情接口 SHALL 返回错误。错误响应 SHALL NOT 包含原始实例属性或 `private`。

#### Scenario: Schema 查询失败

- **WHEN** 查询详情时插件 Schema 不可用
- **THEN** 系统 SHALL 返回错误，且响应 SHALL NOT 包含原始 `password` 或 `private`

### Requirement: 跨业务、不存在和暂存详情统一不可见

详情或列表在租户、业务或仓库不匹配，记录不存在，或记录仍为暂存态时，系统 SHALL 返回 `RecordNotFound`。这类响应 SHALL NOT 暴露该记录是否存在于其他业务。本能力 SHALL NOT 提供修改或删除状态的对外接口。

#### Scenario: 跨业务查询详情

- **WHEN** 记录属于业务 `213`，调用方以业务 `214` 请求该 `state_id`
- **THEN** 系统 SHALL 返回 `RecordNotFound`，且响应 SHALL NOT 包含实例属性

#### Scenario: 暂存记录按主键查询

- **WHEN** `state_id` 存在但 `import_from_spec_id` 非空
- **THEN** 系统 SHALL 返回 `RecordNotFound`

#### Scenario: 暂存转正后可查详情

- **WHEN** 同一记录的 `import_from_spec_id` 被清空为 `""` 后，以正确的业务和仓库查询
- **THEN** 系统 SHALL 返回脱敏后的详情

### Requirement: 列表与详情满足读取时延

在单个仓库有 2000 条已生效状态记录时，列表接口与详情接口在 50 并发、持续 60 秒的压测下，P99 响应时间 SHALL 小于 500ms，且错误率 SHALL 为 0。

#### Scenario: 分页列表与主键详情压测

- **WHEN** 对含 2000 条已生效记录的仓库以 50 并发分别压测列表第一页和单条详情 60 秒
- **THEN** 两个接口的 P99 SHALL 均小于 500ms，且错误率 SHALL 为 0

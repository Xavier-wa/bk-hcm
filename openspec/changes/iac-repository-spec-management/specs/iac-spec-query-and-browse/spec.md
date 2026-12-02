# Spec Delta

## Purpose

提供业务视角下的 Spec 版本分页查询、版本元数据详情点查、按目录层级与可选节点 ID 的投影浏览（跳过大字段）以及单个 `.tf` 文件正文读取能力，支撑大工程代码在线查看与跨版本对比。

## ADDED Requirements

### Requirement: 业务视角查询 Spec 版本列表与元数据详情
系统 SHALL 提供 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/specs/list` 与 `GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}` 接口，校验业务权限与归属隔离：`ListSpec` 分页返回目标仓库的 `iac_spec` 元数据且默认仅返回 `status="uploaded"` 的生效版本；`GetSpec` 单行返回目标 `iac_spec` 元数据且不扫描 `iac_spec_node`。

#### Scenario: 查询仓库版本列表默认过滤未生效版本
- **WHEN** 仓库下存在 `uploaded` 与 `upload_failed` 状态的版本，调用 `ListSpec` 且未显式指定 `status` 过滤条件
- **THEN** 系统仅返回 `status="uploaded"` 的版本元数据列表

#### Scenario: 按 spec_id 查询版本详情及跨业务拦截
- **WHEN** 调用 `GetSpec` 查询归属当前 `bk_biz_id` 的 `spec_id`，以及使用其他 `bk_biz_id` 查询同一 `spec_id`
- **THEN** 归属匹配时返回完整版本元数据；跨业务或 `spec_id` 不存在时返回 `RecordNotFound` 或权限拒绝错误

### Requirement: 按层级与可选节点 ID 投影浏览目录树
系统 SHALL 提供 `POST /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/nodes/list` 接口，校验业务权限、`spec_id` 归属及 `status="uploaded"`；请求必填 `level`（`>= 0`，根目录为 `0`），`node_ids` 为可选字段（单次上限 100）：`node_ids` 非空时按 `spec_id`、`level` 与 `id IN (node_ids)` 点查，`node_ids` 为空或未传时返回该 `level` 下的全部节点；查询 MUST 跳过 `content` 大字段，并按目录在前、文件在后、同类型按 `node_name` 升序返回。

#### Scenario: 不传 node_ids 查询根目录与指定层全部节点
- **WHEN** 对已 `uploaded` 的版本分别传入 `{ "level": 0 }` 与 `{ "level": 1 }`（不传 `node_ids`）
- **THEN** `level=0` 返回根目录 `.` 及其 `children_node_ids`；`level=1` 返回该层全部节点，目录节点排在文件节点之前、同类型按名称升序，且响应不含 `content` 字段

#### Scenario: 传入 node_ids 精确点查与非法参数拦截
- **WHEN** 传入 `{ "level": 1, "node_ids": [...] }` 点查指定节点，或传入 `level < 0`、`len(node_ids) > 100`、或目标版本处于 `uploading`/`upload_failed`
- **THEN** 合法点查仅返回同时匹配 `spec_id`、`level` 与 `node_ids` 的节点；非法参数返回 `InvalidParameter`，未生效版本返回 `RecordNotFound` 或状态错误

### Requirement: 按节点主键读取单个 .tf 文件正文
系统 SHALL 提供 `GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/node/{id}` 接口，校验业务权限、`spec_id` 归属与 `status="uploaded"` 后，按主键 `id` 单行点查并校验节点归属当前 `spec_id` 且 `node_type="file"`，返回完整 `.tf` 源码 `content` 与准确 `file_size`。

#### Scenario: 正常读取单个 .tf 文件正文
- **WHEN** 调用方传入归属当前业务与已生效 `spec_id` 的文件节点主键 `id`
- **THEN** 系统返回 `spec_id`、`id`、`parent_id`、`level`、`node_type="file"`、`node_name`、`file_size` 与完整 `content`

#### Scenario: 目录节点或跨版本节点读取被拒绝
- **WHEN** 传入的节点 `id` 不存在、归属其他 `spec_id` 或其 `node_type="dir"`
- **THEN** 系统返回 `RecordNotFound`（错误码 `2000003`）

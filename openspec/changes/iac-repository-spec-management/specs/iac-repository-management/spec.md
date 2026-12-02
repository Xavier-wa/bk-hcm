# Spec Delta

## Purpose

提供业务维度（`bk_biz_id`）硬隔离的 IaC 仓库管理对外能力，支持在指定业务下创建、更新、分页查询和安全删除 IaC 仓库，并在删除前校验受管云资源状态与上传中版本以防止误删。

## ADDED Requirements

### Requirement: 业务视角创建与唯一性约束
系统 SHALL 通过 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/create` 提供业务视角创建 IaC 仓库能力，校验调用方具备目标业务访问权限，要求 `bk_biz_id > 0`、`name` 长度为 1–128 字符、`memo` 不超过 255 字符，并在同一 `(tenant_id, bk_biz_id)` 维度保证 `name` 唯一，创建成功后返回仓库 `id`。

#### Scenario: 创建合法 IaC 仓库成功
- **WHEN** 具备业务 `213` 访问权限的用户以 `name="prod-web-stack"` 与合法 `memo` 调用创建接口
- **THEN** 系统返回 `code=0` 及非空仓库 `id`，库内 `latest_version` 与 `last_exec_version` 初始化为空字符串

#### Scenario: 同业务重名仓库被拒绝
- **WHEN** 业务 `213` 下已存在名为 `prod-web-stack` 的仓库，调用方再次以相同名称创建
- **THEN** 系统返回数据重复错误（`RecordDuplicated`），不覆盖既有仓库

#### Scenario: 缺少业务权限或参数越界被拒绝
- **WHEN** 调用方无目标 `bk_biz_id` 业务权限，或 `bk_biz_id <= 0`、`name` 为空/超过 128 字符、`memo` 超过 255 字符
- **THEN** 无权限返回权限拒绝错误，参数越界返回 `InvalidParameter`

### Requirement: 业务视角更新仓库元数据
系统 SHALL 通过 `PATCH /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}` 提供仓库更新能力，校验业务访问权限与仓库归属路径 `bk_biz_id`，仅允许修改 `name` 或 `memo`（二者至少传一项，且 `memo` 区分“未传不改”与“传空串清空”），MUST NOT 允许修改 `bk_biz_id`。

#### Scenario: 仅清空备注且保持名称不变
- **WHEN** 调用方对归属业务 `213` 的仓库仅传入 `memo=""`（未传 `name`）
- **THEN** 系统返回 `code=0`，库内 `memo` 更新为空字符串且原 `name` 保持不变

#### Scenario: 跨业务更新或未传任何可更新字段被拒绝
- **WHEN** 仓库实际归属业务 `213` 但路径传入 `bk_biz_id=999`，或请求体同时未传 `name` 与 `memo`
- **THEN** 跨业务访问返回 `RecordNotFound` 或权限拒绝错误，空更新返回 `InvalidParameter`

### Requirement: 业务视角分页查询仓库列表
系统 SHALL 通过 `POST /api/v1/iac/bizs/{bk_biz_id}/repositories/list` 提供分页查询能力，校验业务访问权限后强制附加路径 `bk_biz_id` 过滤条件，返回匹配仓库的元数据列表（含 `latest_version`、`last_exec_version`）或总数。

#### Scenario: 按业务隔离分页查询仓库列表
- **WHEN** 业务 `213` 与 `999` 各存在若干仓库，调用方请求 `/bizs/213/repositories/list`
- **THEN** 系统仅返回归属业务 `213` 的仓库记录，即使请求过滤条件尝试指定其他 `bk_biz_id` 也不会越权返回其他业务数据

### Requirement: 删除仓库双重保护与级联清理
系统 SHALL 通过 `DELETE /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}` 提供仓库删除能力，校验业务权限与 `bk_biz_id` 归属后，MUST 校验仓库无已生效受管资源状态且无未超期的 `uploading` 版本；校验通过后由上游依次按仓库分批删除全部 `iac_spec_node`、删除该仓库下所有 `iac_spec` 与 `iac_repository` 主记录。

#### Scenario: 空状态且无上传中版本的仓库删除成功
- **WHEN** 仓库归属业务 `213`、无已生效受管状态且不存在未超期的 `uploading` 版本，调用删除接口
- **THEN** 系统返回 `code=0`，该仓库对应的 `iac_spec_node`、`iac_spec` 与 `iac_repository` 记录全部被清除

#### Scenario: 存在已生效受管状态或未超期上传中版本时拒绝删除
- **WHEN** 目标仓库存在至少 1 条已生效受管资源状态，或存在未超过上传超期阈值的 `uploading` 版本
- **THEN** 系统返回错误（`InvalidParameter` 或 `Aborted`）拒绝删除，且仓库、版本与节点数据均保持不变

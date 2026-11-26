# Proposal

## Why

IaC 编排在 Plan 对账和 Apply 落盘时需要按仓库记住云上已经真实存在的实例，包括先建后删替换期间同时活着的新旧实例，以及导入尚未转正的暂存记录。业务侧还要能分页查看受管资源，并在查看详情时看不到明文密钥。子需求「IaC State 状态管理与脱敏查询」（TAPD `1069995598140524696`）是这条链路的 Wave 1 底座：仓库表和 Spec 版本表尚未落地，状态表通过冗余 `bk_biz_id` 即可独立交付，并给后续 DAG 编排提供读写入口。

## What Changes

- 新增 `iac_state` 表及 `data-service` 批量增删改查。一行对应一个 `(repo_id, block_id)`，用 `current` / `deposed` 两个槽位保存生效实例和待销毁旧实例，用 `import_from_spec_id` 区分已生效记录和上传暂存记录。表上冗余 `bk_biz_id`，本变更不创建 `iac_repo`、`iac_spec`、`iac_spec_node`、`iac_run`。
- 新增无状态公共库 `pkg/iacstate.Manager`，供 `iac-server` 与 `task-server` 调用，提供四个方法：`GetRepoStates`、`GetDependencyStates`、`UpsertAppliedState`、`RemoveDestroyedState`。已生效查询一律过滤 `import_from_spec_id = ''`。写回只表达槽位语义（覆盖 `current`、旧实例移入 `deposed`、按 `DeposedKey` 摘除、`import.` 前缀剥离后以 `kind=resource` 落库）。本变更不接入 Plan/Apply Flow，不实现半成品写回的调用方。
- 新增 `iac-server` 上的两个只读接口：`ListState`、`GetState`。列表只返回摘要，详情按插件 Schema 将 `sensitive=true` 属性替换为 `"(sensitive value)"` 并去掉 `private`。Schema 取不到时拒绝返回明文。
- 对外路径保持方案约定：`POST /api/v1/iac/repo/{repo_id}/state/list`、`GET /api/v1/iac/repo/{repo_id}/state/{state_id}`。`bk_biz_id` 作为必填请求参数，与 `kit.TenantID` 一起和行上的归属比对；不匹配、不存在或仍为暂存态时统一返回 `RecordNotFound`。

不包含：`ExecuteSpec`、DAG 图、异步 Flow、`ResumeRun`、仓库与 Spec 版本管理（子需求 `1069995598140524695`）、空状态仓库 `.tfstate` 导入（子需求 `1069995598140233735`）。

## Capabilities

### New Capabilities

- `iac-state-manager`：仓库级受管实例状态的存储、暂存态隔离，以及 `current` / `deposed` 槽位的读取与写回。
- `iac-state-query`：按业务与仓库分页查询受管状态摘要，并按插件 Schema 返回脱敏后的单实例详情。

### Modified Capabilities

（无。`openspec list --specs` 中没有覆盖 IaC State 的既有能力。）

## Impact

- **代码**：新增 `scripts/sql/` 迁移、`pkg/dal/table` 与 DAO、`cmd/data-service` 批量接口及 `pkg/client/data-service` 客户端、`pkg/iacstate`、最小可运行的 `cmd/iac-server`（仓库里目前没有该进程）。`cmd/Makefile` 需要纳入 `iac-server` 的构建入口。
- **接口**：对外只增加上述两个只读接口，并在 `docs/api-docs/web-server/docs/biz/iac/` 补接口文档。不提供对外的 State 修改或删除接口。内部服务通过 `StateManager` 走 `data-service`，不直连数据库。
- **依赖**：`GetState` 脱敏依赖插件 Schema 查询。当前 `bk-hcm` 工作区没有 `iac_plugin_schema` 实现；本变更只定义按 `(plugin, type_name, kind)` 读取 `SchemaBlock` 的窄接口，并按既有约定调用 `POST /iac_plugin_schema/list`。调用失败、类型不存在或 Schema 结构无法判断敏感字段时按 Fail-Closed 返回错误。不在本变更中新建插件 Schema 存储。
- **数据**：新表，无存量迁移。插件三元组、`state`、`depends_on`、`private`、`identity` 放在 `current` / `deposed` 的 JSON 槽位里，不拆成独立列。

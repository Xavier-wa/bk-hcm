# Design

## Context

`bk-hcm` 里还没有 `iac_state`、`pkg/iacstate` 或 `cmd/iac-server`。`data-service` 是唯一允许写数据库的服务，DAO 通过 `orm.NewInjectTenantIDOpt` 注入 `tenant_id`。`utils.RearrangeSQLDataWithOption` 默认跳过零值；把列写成 SQL `NULL` 必须走 `FieldOption` 的置空字段。对外入口由 `api-server` 与 `web-server` 按路径第三段发现下游：目前只有 `cloud` 和 `account`。插件 Schema 的 `POST /iac_plugin_schema/list` 在本工作区不存在，但子需求把它当作脱敏的既有依赖。

行为契约见 `specs/iac-state-manager/spec.md` 与 `specs/iac-state-query/spec.md`。

## Goals / Non-Goals

**Goals:**

- 用一次数据库事务完成单地址的槽位迁移，已生效读取看不到写到一半的 `current` / `deposed`。
- 槽位规则放在可单测的纯函数里，`data-service` 只负责加锁、落库和租户注入。
- 对外列表不把实例属性传出 `data-service`。详情在组装响应前完成脱敏，失败路径不带明文。

**Non-Goals:**

- 不建 `iac_repo`、`iac_spec`、`iac_spec_node`、`iac_run`，不实现上传暂存的写入方和转正事务。本变更只保证读取过滤 `import_from_spec_id = ''`，并允许批量接口写入非空暂存标记，供后续导入使用。
- 不把 `StateManager` 接到 Plan/Apply Flow。半成品写回由调用方在失败后仍提交非空实例；本库不解释任务状态。
- 不新建插件 Schema 表，不补 IAM 动作。

## Decisions

### 1. 表结构以父需求数据模型为准

`iac_state` 列：`id`、`bk_biz_id`、`repo_id`、`block_id`、`kind`、`current`、`deposed`、`last_flow_id`、`import_from_spec_id`，以及现有表通用的 `tenant_id`、`creator`、`reviser`、`created_at`、`updated_at`。

插件名、插件实例 ID、类型名、实例属性、`depends_on`、`private`、`identity` 放在 `current` / `deposed` 的 JSON 对象里，不拆列。方案正文里的 `plugin_instance_id string` 与 `extra json` 是未完成片段，不落库。

约束：

- 主键 `id`，由 `id_generator` 资源名 `iac_state` 分配。
- 唯一键 `(repo_id, block_id)`。`block_id` 使用 `varchar(512)`，与 `repo_id varchar(64)` 一起仍低于 InnoDB 索引长度上限。
- 索引 `(tenant_id, bk_biz_id, repo_id, import_from_spec_id)`，服务列表过滤和已生效读取。
- `deposed` 为 `NOT NULL`，空值为 `{}`。`current` 允许 `NULL`。
- `kind` 使用 `pkg/criteria/enumor` 中的枚举，只接受 `resource` 与 `data`。

备选是把插件三元组拆成列，列表可以不解析 JSON。当前摘要只需要三个字符串，用 SQL `JSON_EXTRACT` 即可，避免和槽位 JSON 双写。

### 2. 槽位迁移在 data-service 事务内调用纯函数

`pkg/iacstate` 提供无 I/O 的 `ApplyUpsert` 与 `ApplyRemove`：

- 写回前若 `block_id` 以 `import.` 开头，去掉这一次前缀，并把 `kind` 改为 `resource`。
- 空 `DeposedKey`：插入或覆盖 `current`，保留已有 `deposed`。
- 非空 `DeposedKey`：仅当原 `current` 非空时把它放进 `deposed[key]`，再写入新 `current`。
- 销毁时空 key：`deposed` 为空则删行，否则只把 `current` 置空。非空 key：删除该 key；若之后 `current` 为空且 `deposed` 为 `{}` 则删行。记录或 key 不存在时返回“无需变更”。
- 新建时写入请求里的 `bk_biz_id`（`gt=0`）和 `kit.TenantID`。已有行的这两列不一致则拒绝，且纯函数不修改入参记录。

`data-service` 增加内部接口，在 `AutoTxn` 里按 `(repo_id, block_id)` `SELECT ... FOR UPDATE`，调用上述函数，再插入、更新或删除。更新 `current` 为空时使用置空字段选项，避免被零值跳过。`StateManager` 只做参数校验、分页拉全量已生效记录，以及转发这两个内部接口。

不把槽位规则放在调用方的“先 List 再 BatchUpdate”里。那两次请求之间另一笔写回会丢更新。

批量接口仍然提供，路径使用单数资源名：

- `POST /iac_state/batch/create`
- `PATCH /iac_state/batch/update`
- `DELETE /iac_state/batch`
- `POST /iac_state/list`

批量请求校验 `len(items) <= constant.BatchOperationMaxLimit`。`List` 给 `GetRepoStates` 使用，按 `repo_id` 且 `import_from_spec_id = ''` 过滤，`block_id` 非空时附加 `IN`，以 100 条为一页拉完。它不是对外接口。

内部槽位接口：

- `POST /iac_state/applied/upsert`
- `POST /iac_state/destroyed/remove`

### 3. 对外查询单独走 iac-server，并接入现有网关

仓库没有 `iac-server`。按 `cmd/account-server` 的启动方式增加最小进程：`cc.IacServerName`、配置加载分支、`cmd/iac-server`、`cmd/Makefile` 目标，以及 `cmd/iac-server/etc` 示例配置。进程内只注册两个路由：

- `POST /api/v1/iac/repo/{repo_id}/state/list`
- `GET /api/v1/iac/repo/{repo_id}/state/{state_id}`

`ListState` 的 `bk_biz_id` 放在 JSON 体，`GetState` 使用查询参数 `bk_biz_id`。两者都与 `kit.TenantID`、路径 `repo_id` 一起过滤。不匹配、不存在、暂存态统一 `errf.RecordNotFound`，不用 403，避免提示其他业务是否持有该 ID。

`api-server` 与 `web-server` 的代理在路径第三段增加 `iac`，并把它加入服务发现列表。不在 `cloud-server` 再挂一套相同路由。父需求的对外契约就是 `iac-server`，平台现有的业务/资源双入口不覆盖这条契约。

列表查询走 DAO 摘要查询，用 `JSON_EXTRACT` / `JSON_KEYS` / `JSON_LENGTH` 生成 `has_current`、插件三元组和 `deposed_keys`，不选出 `current.state` 与 `private`。`current` 为空时，插件三元组取 `deposed` 的一个对象。分页上限 100。详情按主键读取完整 JSON，校验归属后再脱敏。

### 4. 脱敏依赖可替换的 Schema 来源

`iac-server` 定义 `SchemaSource`：按 `plugin`、`type_name`、`kind` 返回属性块。生产实现调用 `data-service` 的 `POST /iac_plugin_schema/list`，从资源或数据源 Schema 中取对应块。本变更只加客户端适配；路由或表不存在时适配器返回错误。

脱敏在写响应之前完成：敏感属性替换为 `"(sensitive value)"`，嵌套块递归处理，槽位上的 `private` 删除。`SchemaSource` 返回错误、类型不存在，或块结构无法判断敏感性时，直接返回错误，响应体不包含实例属性。`current` 与每个 `deposed` 条目各自取 Schema。列表接口不调用 Schema。

单测注入假的 `SchemaSource`。不在本变更里补插件 Schema 存储。

## Risks / Trade-offs

- [插件 Schema 接口尚未进入本仓库] → 详情的成功路径用假 Schema 单测锁定；真实环境在该接口可用前会 Fail-Closed。不把建表挪进本变更。
- [`deposed` 摘要要在 SQL 里取任意一个对象的插件三元组] → 只用于 `current` 为空的列表行；详情仍读完整 JSON。同一地址的待销毁实例按方案应属于同一插件类型，列表不保证挑中哪一个 key，但三元组应一致。
- [新进程需要部署注册] → 本仓库交付可启动的二进制和网关转发。Helm 不在 `bk-hcm`，本变更不改部署仓库。未注册前直连 `iac-server` 仍可验证。
- [唯一键冲突] → 事务内先锁再写；并发首次插入遇到重复键时在同一事务中改为更新，不把 1062 直接抛给调用方。
- [P99 依赖分页和摘要列] → 压测使用单页列表和主键详情。不把 2000 行完整 JSON 一次返回。

## Migration Plan

1. 先执行新增的 `scripts/sql/0056_20261126_iac_state.sql`（若合入时序号已被占用，顺延下一个空号），创建表并写入 `id_generator`。
2. 发布带批量接口和槽位接口的 `data-service`。
3. 发布 `iac-server`，并发布包含 `iac` 转发的 `api-server` 与 `web-server`。
4. 回滚时先停对外路由，再停 `iac-server`。表只被本变更新增，确认无后续导入写入后可删除 `iac_state` 与对应 `id_generator` 行。

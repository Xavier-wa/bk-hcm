# Proposal

## Why

当前业务团队依赖本地目录管理 Terraform `.tf` 源码，缺乏服务端版本留痕、静态语法预检、并发写保护与大工程目录在线浏览能力，配置被覆盖后无法追溯，且在存在受管云资源时容易误删配置容器。本变更基于既有的 `iac_repository`、`iac_spec`、`iac_spec_node` 三表存储模型与 `pkg/iac/iacstate.StateManager`，在服务端完整交付业务隔离的 IaC 仓库管理、Spec 不可变多版本三态分批上传与一次 `Inspect` 完成的静态预检和 Provider 绑定、按层级懒加载浏览与单文件点查，以及异常残留后台定时巡检清理能力，打通 IaC 配置托管主链路。

## What Changes

- **`data-service` 零新增接口，全部复用既有单表批量 CRUD**：
  - 仓库与 Spec 的读写、前置检查、历史残留清理、目录树按层创建与回填、版本生效与级联删除全部由 `iac-server` 编排，分别调用现有单表 `BatchCreate` / `BatchUpdate` / `BatchDelete` / `List`。
  - 节点写完后先调用现有 `BatchUpdateIacSpec` 把该版本 `status` 从 `uploading` 改为 `uploaded`，再调用现有 `BatchUpdateIacRepository` 更新 `latest_version`。暂存 `iac_state` 转正留到后续初始导入，本变更不新增跨表接口。
- **新增独立的压缩包过滤与目录树，HCL 解析复用 `pkg/iacparser`**：
  - `pkg/iac/iacspec` 提供压缩包过滤和目录树。上传编排对同一份源码只调用一次 `iacparser.Inspect`：返回错误即静态预检失败，`ProviderBindings` 即绑定表。不再分别调用各自再解析一遍的 `ValidateSpec` 与 `ParseProviderBindings`。
  - `Parse` 保持现有契约：没有 `default` 且未传入的变量返回 `missing required variable`。不增加 `AllowUnassignedVariables`。上传没有 `vars`，不能走 `Parse`。
  - 同一次 `Inspect` 产出 `map[ProviderBindingKey]ProviderBinding`，补上 `ProviderConfig` 与 `ProviderPendingExprs`。静态扩展参数进 `provider_config`，引用上游的未决表达式进 `provider_pending_exprs`。
- **新增 `ExecuteSpec`**：
  - `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute`，请求体为必填 `version` 与可选 `vars`。
  - 校验目标版本 `status=uploaded`，按 `children_node_ids` 还原 `Modules`，调用已实现的 `iacparser.Parse`。
  - DAG 编排、`iac_run` 与 Plan Flow 尚未实现。调用处保留 `// TODO: submit plan flow and return run_id`。没有 `run_id` 时不写 `last_run_id` 与 `last_exec_version`。
- **在 `cmd/iac-server` 交付 10 个业务视角对外接口**：
  - 仓库管理 4 接口：`POST /api/v1/iac/bizs/{bk_biz_id}/repository/create`、`PATCH /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}`、`POST /api/v1/iac/bizs/{bk_biz_id}/repositories/list`、`DELETE /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}`。
  - Spec 上传、浏览与执行 6 接口：`POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/upload`、`POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/specs/list`、`GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}`、`POST /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/nodes/list`、`GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/node/{id}`、`POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute`。
  - 全部接口校验业务访问权限（`meta.Biz` / `meta.Access`）与 `bk_biz_id` 归属隔离。
- **新增 `iac-server` 后台定时巡检清理任务与 `iacSpec` 服务配置**：
  - 在 `pkg/cc.IacServerSetting` 与 `cmd/iac-server/etc/iac_server.yaml` 中新增 `iacSpec` 配置段（总包大小、单文件大小、单批字节与行数、写库硬超时、上传超期阈值、巡检周期），强校验 `uploadWriteTimeoutSec < uploadingExpireSec`。
  - 清理动作放在 `cmd/iac-server/service/spec/clean.go`，与上传、查询同包。定时巡检复用 `pkg/cron`：在 `cmd/iac-server/task/` 实现 `croncore.Task`，`Next()` 按 `cleanupIntervalSec` 计算下次时间，`Do()` 仅在 master 调用 `clean.go` 中的清理函数。服务启动时 `cron.Init` + `cron.Register`，停机时 `cron.Stop()`。`GetURL()` 注册一条内部触发路由，与定时执行走同一函数。

## Capabilities

### New Capabilities
- `iac-repository-management`: 提供业务维度（`bk_biz_id`）硬隔离的 IaC 仓库创建、更新、分页查询与安全删除能力（含受管状态与未超时上传中版本的双重删除保护）。
- `iac-spec-upload-and-validation`: 提供不可变 Spec 多版本的压缩包/JSON 双模式流式过滤、复用 `iacparser.Inspect` 的静态预检与 Provider 绑定解析、三态防并发分批落库、单表顺序生效以及三层脏数据清理（异常即时清理、后台定时巡检清理、下次上传兜底清理）。
- `iac-spec-execute`: 提供对已上传版本的执行入口。还原目录树并调用 `iacparser.Parse`；DAG 编排提交保留 TODO，未取得 `run_id` 前不回写 `last_run_id` 与 `last_exec_version`。
- `iac-spec-query-and-browse`: 提供已生效 Spec 版本列表与元数据详情查询、按层级 `level` 与可选 `node_ids` 的目录树节点投影浏览（跳过 `content`），以及按节点主键 `id` 读取单个 `.tf` 文件正文能力。

### Modified Capabilities
- `iac-server-config`: 扩展 `IacServerSetting` 配置结构，新增 `IacSpec`（`yaml:"iacSpec"`）配置段及默认值与合法性校验（`uploadWriteTimeoutSec < uploadingExpireSec`），保持无直连数据库配置约束不变。

## Impact

- **数据层与 `data-service`**：
  - 不新增表、DAO 或路由。`iac-server` 复用既有 `IacRepository`、`IacSpec`、`IacSpecNode` 单表批量接口。
- **配置与常量**：
  - `pkg/cc/service.go`、`cmd/iac-server/etc/iac_server.yaml`（新增 `IacSpecConfig` 配置结构与默认项）
  - `pkg/criteria/constant/`（新增 Spec 上传限制、版本号正则、忽略文件与禁用函数清单等常量）
- **核心业务逻辑与 HCL 静态解析**：
  - `pkg/iacparser/`（`Inspect`、`ProviderBinding` 与 `InspectResult.ProviderBindings`；`Parse` 仍要求 `vars`；禁用函数黑名单补齐哈希类文件函数）
  - `pkg/iac/iacspec/`（流式压缩包解析过滤、目录树构建与还原；上传编排只调用一次 `iacparser.Inspect`）
- **对外服务与后台任务**：
  - `pkg/api/iac-server/`（仓库管理、Spec 上传、执行、版本与节点查询协议结构体与校验）
  - `cmd/iac-server/service/repository/`、`cmd/iac-server/service/spec/`、`cmd/iac-server/service/service.go`（注册 10 个业务视角路由，编排上传、执行、清理与级联删除流程）
  - `cmd/iac-server/service/spec/clean.go`（清理动作）、`cmd/iac-server/task/`（`pkg/cron` 任务）、`cmd/iac-server/service/service.go`（`cron.Init` / `Register` / `Stop` 与内部触发路由）
- **新增依赖**：
  - `go.mod` 不新增 HCL 依赖。`pkg/iacparser` 已经使用 `github.com/hashicorp/hcl/v2`。
- **外部与历史接口说明**：
  - 复用 `pkg/iac/iacstate.StateManager.GetRepositoryStates` 进行删除仓库前的存量受管状态保护；既有 `ListState`/`GetState` 路由保持不变。

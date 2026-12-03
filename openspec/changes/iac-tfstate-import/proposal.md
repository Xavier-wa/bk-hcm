# Proposal

## Why

存量 Terraform 工程往往包含数十至数百个云资源，若要求用户手工编写 HCL `import` 块逐一纳管，迁入成本高且极易遗漏。通过在空状态仓库的 `UploadSpec` 流程中支持随压缩包或 JSON 携带标准 v4 `terraform.tfstate` 一次性完成校验、转换并原子转正入库，用户可零改写 `import` 块将存量云资源平滑迁入平台托管；一旦仓库已有受管状态则统一以平台 `iac_state` 为唯一权威源，拒绝再次导入覆盖。

## What Changes

- **双模式 `.tfstate` 输入识别与分表隔离**：
  - `UploadSpec` 的 `multipart/form-data` 模式在剥离单层包裹目录后识别根目录 `./terraform.tfstate`（上限默认 32MB），静默跳过 `terraform.tfstate.backup`、`*.tfstate.*.backup`、`.terraform.tfstate.lock.info`，对子目录或自定义命名的 `*.tfstate` 返回 `400 InvalidParameter`。
  - `UploadSpec` 的 `application/json` 模式在请求体顶层新增可选字段 `tfstate`（`json.RawMessage`，上限默认 32MB）；`modules` 内仍仅允许 `.tf` 文件。
  - `terraform.tfstate` 原文不写入 `iac_spec_node`，避免明文敏感属性通过代码查看接口泄漏；转换结果统一落库 `iac_state`，查询走 `ListState` / `GetState` 脱敏。
- **空状态仓库双条件准入**：
  - 当请求携带 `.tfstate` 时，要求目标仓库在 `iac_state` 中无已生效记录（`import_from_spec_id = ''`）且无运行中的非终态编排任务（当前预留 `checkNoActiveRun` 扩展点，待运行编排模块落地后接入）；不满足时返回 `400 InvalidParameter` 显式拦截。
  - 当 `.tfstate` 中 `resources` 为空数组 `[]` 时允许通过并保持仓库空状态，响应 `imported_state_count = 0`。
- **v4 格式、冲突与未完成态拦截**：
  - 仅接受 `version == 4`、`mode ∈ {"managed", "data"}` 的资源记录；忽略顶层 `outputs`、`check_results`、`serial`、`lineage`、`terraform_version`。
  - 拦截含 `"status": "tainted"` 或非空 `deposed` 字段的实例（返回 `400 InvalidParameter` 并指明 `block_id`）；`iac_state.deposed` 统一初始化为 `{}`。
  - 扩展 `iacparser.Inspect` 在同一次遍历中向后兼容地透出 `ImportTargets []string`，拦截 `.tfstate` 与同次 HCL `import { to = ... }` 块地址冲突（返回 `400`）。
- **Provider 地址反查与三层元数据校验**：
  - 解析 `.tfstate` 每条资源的 `provider` 地址为 `(module_addr, plugin, alias)`，拒绝内置虚拟 Provider `terraform.io/builtin/terraform`，反查 `InspectResult.ProviderBindings` 补齐 `(plugin, plugin_instance_id)` 与静态 `provider_config`。
  - 落库前按三层全量校验：① 插件实例在当前 `tenant_id` 下真实存在且 `plugin_name == plugin`；② `iac_plugin` 存在 `enabled` 启用版本且可从 `hc-service` 获取 Schema；③ `type_name` 在对应 `resource_schemas` / `data_source_schemas` 中存在。
- **实例拆行、两趟依赖展开与静态判环**：
  - 按 `module` + `mode`/`type`/`name` + `index_key` 拼装与 `iacparser` 一致的标准 `block_id`，将正常实例拆行组装 `StateObject` 填入 `current`（原样保留 `attributes` → `state`、`private`、`identity`），同一 `block_id` 重复出现返回 `400`。
  - 两趟扫描构建 `stateMap` 与剥离下标的 `blockIndex`，将块级 `dependencies` 展开为实例级 `depends_on`（按当前资源非空模块前缀由深到浅收窄，未命中兜底全集），清洗无效地址与自引用并去重排序后执行 Kahn 拓扑判环（成环返回 `400`）。
- **暂存态分批落库与顺序转正**：
  - 在 `UploadSpec` 写库硬超时保护内，将转换后的 `iac_state` 按每批不超过 `maxBatchFiles`（默认 100）且不超过 `maxBatchBytes`（默认 4MB）调用 `data-service` `IacState.BatchCreate` 写入（暂填 `import_from_spec_id = spec_id`）；中途失败/超时复用既有三层清理逻辑按 `import_from_spec_id = spec_id` 彻底回收。
  - 保持 `data-service` 单表接口职责纯粹（不新增跨多表复合接口）：全部节点与暂存状态写完后，在 `activateUploadedSpec` 中先复核 `iac_spec` 仍处于 `uploading` 且仓库无已生效 `iac_state`，再按固定顺序依次调用 `data-service` 单表接口：① 按批调用 `IacState.BatchUpdate` 清空本次暂存状态的 `import_from_spec_id` → ② 更新 `iac_spec.status = "uploaded"` → ③ 更新 `iac_repository.latest_version`。
  - `UploadSpec` 响应返回实际导入实例数 `imported_state_count`。
- **服务配置增量**：
  - `iac-server` 的 `iacSpec` 配置新增 `maxTfstateBytes`（默认 32MB，且不得超过 `maxArchiveBytes`）。

## Capabilities

### New Capabilities

- `iac-tfstate-import`: 空状态 IaC 仓库在 `UploadSpec` 期间初始导入 v4 `terraform.tfstate` 的能力，覆盖压缩包/JSON 输入提取与防泄密隔离、空状态双条件准入、v4 校验与冲突拦截、Provider 反查与三层元数据核对、两趟依赖展开与静态判环、暂存态分批落库与单表顺序转正生效。

### Modified Capabilities

- `iac-server-config`: 在 `IacSpecConfig` 中新增 `maxTfstateBytes` 配置项及默认值与范围校验规则。

## Impact

- **解析器层 (`pkg/iacparser`)**：`InspectResult` 向后兼容新增 `ImportTargets` 字段，复用既有 `parseImportTarget` 提取 HCL `import` 块目标资源地址，保持上传期单次 `Inspect` 约束。
- **Spec 提取与状态转换层 (`pkg/iac/iacspec`、`pkg/iac/iacstate/tfstate`)**：扩展压缩包提取与 JSON 规范化以识别/校验 `.tfstate`；新增独立的 `.tfstate` v4 解析、Provider 绑定反查、实例拆行、两趟依赖展开与 Kahn 静态判环纯逻辑包。
- **配置与常量层 (`pkg/cc`、`pkg/criteria/constant`)**：新增 `MaxTfstateBytes` 配置项及对应默认常量、文件名/后缀常量。
- **API 契约层 (`pkg/api/iac-server`)**：`UploadSpecJSONReq` 新增可选 `tfstate` 字段；`data-service` 与 `client` 层复用既有单表 `IacState` / `IacSpec` / `IacRepository` 接口，不新增跨多表复合接口。
- **服务编排层 (`cmd/iac-server/service/spec`、`cmd/iac-server/logics/state`)**：`iac-server` 在 `UploadSpec` 中串接准入检查、三层元数据校验、暂存态分批写入与单表顺序转正生效，并扩展 `SchemaResolver` 支持返回完整 `*tfjson.ProviderSchema`。
- **依赖边界**：不新增第三方依赖；不改动 `iac_state` 表结构（`import_from_spec_id` 列已就绪）；导入阶段不做 `schema_version` 校验或 `UpgradeResourceState` 自动升级；`iac_run` 非终态检查预留扩展点。

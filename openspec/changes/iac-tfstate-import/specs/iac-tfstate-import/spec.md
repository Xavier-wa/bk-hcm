# Spec Delta

## Purpose

为空状态 IaC 仓库在 Spec 上传阶段提供 v4 `terraform.tfstate` 初始导入能力，覆盖双模式状态提取与防泄密隔离、空状态准入、格式与冲突拦截、Provider 反查与三层元数据核对、两趟依赖展开与判环、暂存态分批落库及单表顺序转正生效。

## ADDED Requirements

### Requirement: 双模式 .tfstate 输入识别与防泄密隔离
系统 SHALL 在 `UploadSpec` 的 `multipart/form-data` 模式剥离单层包裹目录后识别根目录 `./terraform.tfstate`，并在 `application/json` 模式顶层支持可选 `tfstate` 对象，体积均 MUST 不超过 `maxTfstateBytes`（默认 32MB）。系统 MUST 静默跳过 state 备份与锁文件，拒绝子目录或自定义命名 `*.tfstate`，且严禁将 `.tfstate` 原文写入 `iac_spec_node`。

#### Scenario: 压缩包根目录与 JSON 顶层合法提取 .tfstate 且不落盘至 iac_spec_node
- **WHEN** 调用方通过压缩包根目录 `./terraform.tfstate`（或单层包裹目录 `<dir>/terraform.tfstate`）或 JSON 顶层 `tfstate` 字段上传合法状态，且压缩包内同时存在 `terraform.tfstate.backup`、`.terraform.tfstate.lock.info`
- **THEN** 系统提取该状态进入导入校验流程，静默忽略备份与锁文件，且落库后的 `iac_spec_node` 中不包含任何 `.tfstate` 文件节点

#### Scenario: 子目录、自定义命名或超限 .tfstate 被拒绝
- **WHEN** 压缩包包含 `modules/net/terraform.tfstate`、`prod.tfstate`、`terraform.tfstate.d/dev/terraform.tfstate`，或单份 `.tfstate` 体积超过 `maxTfstateBytes`，或 JSON `modules` 内包含 `*.tfstate`
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）并指明违规路径或超限原因，且对数据库零写入

### Requirement: 空状态仓库准入拦截
当 `UploadSpec` 请求携带 `.tfstate` 时，系统 MUST 校验目标仓库在 `iac_state` 中不存在任何已生效状态（`import_from_spec_id = ""`）且无运行中编排任务；任一条件不满足 MUST 返回 `InvalidParameter`（HTTP 400）显式拦截而非静默忽略。当 `.tfstate` 的 `resources` 为空数组时，系统 SHALL 允许上传成功并保持仓库空状态，返回 `imported_state_count = 0`。

#### Scenario: 非空状态仓库携带 .tfstate 被显式拒绝
- **WHEN** 目标仓库已存在至少一条 `import_from_spec_id = ""` 的 `iac_state` 记录，调用方在上传新版本 Spec 时仍携带 `terraform.tfstate`
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）提示移除 `.tfstate` 后重试，且不写入任何 Spec 或状态记录

#### Scenario: 空 resources 状态文件允许通过并保持空状态
- **WHEN** 空状态仓库上传合法 v4 `.tfstate` 且其 `resources` 为空数组 `[]`
- **THEN** Spec 正常上传生效，返回 `imported_state_count = 0`，仓库仍无已生效 `iac_state` 且后续版本仍允许首次导入

### Requirement: v4 状态格式与异常状态拦截
系统 SHALL 仅接受 `version == 4` 且资源 `mode` 为 `"managed"` 或 `"data"` 的 `.tfstate`，忽略顶层 `outputs`、`check_results`、`serial`、`lineage` 与 `terraform_version`。若存在 `status == "tainted"`、非空 `deposed` 字段、重复 `block_id` 或与同次 HCL `import` 块目标地址冲突的实例，系统 MUST 返回 `InvalidParameter`（HTTP 400）并指明对应 `block_id`。

#### Scenario: 非 v4 版本、含 tainted 或含 deposed 实例被拦截
- **WHEN** 上传的 `.tfstate` 的 `version != 4`、仅含 `attributes_flat`、`mode` 非法、存在 `"status": "tainted"` 或任一实例包含非空 `deposed` 字段
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）并指明错误原因或具体 `block_id`，且对数据库零写入

#### Scenario: 与同包 HCL import 块地址冲突被拦截
- **WHEN** `.tfstate` 包含资源 `tencentcloud_vpc.main`，且同次上传的 `.tf` 文件中存在 `import { to = tencentcloud_vpc.main, id = "..." }`
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）指明冲突 `block_id`，且对数据库零写入

### Requirement: Provider 地址反查与三层元数据校验
系统 SHALL 解析 `.tfstate` 各资源的 `provider` 地址为 `(module_addr, plugin, alias)`，拒绝内置虚拟 Provider `terraform.io/builtin/terraform`，按三要素反查本次 HCL `Inspect` 产出的 `ProviderBindings` 获取 `plugin_instance_id` 与静态 `provider_config`。落库前 MUST 全量校验插件实例归属当前租户且 `plugin_name` 匹配、插件存在 `enabled` 版本且可获取 Schema、资源或数据源类型 `type_name` 存在。

#### Scenario: 合法多别名与子模块 Provider 反查及三层校验通过
- **WHEN** `.tfstate` 资源分别引用根模块默认 provider、根模块带别名 provider（含子模块穿透复用）及子模块内声明的 provider，对应插件实例存在且插件名匹配、插件已启用且 `type_name` 均存在
- **THEN** 系统补齐全部实例的 `plugin`、`plugin_instance_id` 与静态 `provider_config`，校验通过

#### Scenario: 内置 Provider、缺失绑定、越权实例或资源类型不存在被拦截
- **WHEN** `.tfstate` 含 `terraform.io/builtin/terraform`、某资源在 HCL 中找不到对应 `(module_addr, plugin, alias)` 或 `plugin_instance_id` 为动态表达式、插件实例不存在或不属于当前租户或 `plugin_name` 不匹配、插件未启用、或资源/数据源 `type_name` 在插件 Schema 中不存在
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）指明具体资源地址与失败原因，且对数据库零写入

### Requirement: 实例拆行与两趟依赖展开及静态判环
系统 SHALL 将 `.tfstate` 各资源的每个实例拆分为单行 `iac_state`（`kind` 由 `mode` 映射为 `"resource"` 或 `"data"`），按 `module`、`mode`/`type`/`name` 与 `index_key` 拼装标准 `block_id`，原样保留 `attributes`、`private` 与 `identity` 写入 `current` 并将 `deposed` 置为 `{}`。系统 MUST 将块级 `dependencies` 展开为实例级 `depends_on`（按当前资源非空模块前缀由深到浅收窄，未命中兜底全集），清洗无效与自引用后执行静态判环。

#### Scenario: 多实例与嵌套模块依赖按前缀收窄并兜底展开
- **WHEN** `.tfstate` 包含多实例模块 `module.net["gz"]` 与 `module.net["sh"]` 内部依赖，以及子模块对根模块多实例资源 `tencentcloud_security_group.sg[0..1]` 的依赖
- **THEN** 同模块实例依赖仅收窄至对应模块实例 `block_id`，跨模块依赖兜底展开为目标块全部存量实例 `block_id`，且清洗去重排序后无环通过

#### Scenario: 依赖展开后存在静态环被拒绝
- **WHEN** 状态实例展开后的 `depends_on` 构成有向环（如 `A -> B -> A`）
- **THEN** 系统返回 `InvalidParameter`（HTTP 400）指明存在依赖环，且对数据库零写入

### Requirement: 暂存态分批落库、单表顺序转正与异常清理
系统 SHALL 在 `UploadSpec` 写库硬超时内按批（每批不超过 `maxBatchFiles` 行且不超过 `maxBatchBytes` 字节）将转换后的 `iac_state` 以 `import_from_spec_id = spec_id` 写入暂存态；全部节点与暂存状态写完后 MUST 先复核版本仍为 `uploading` 且仓库无已生效状态，再按固定顺序分批将本次暂存状态的 `import_from_spec_id` 置空转正、将 `iac_spec.status` 置为 `uploaded` 并更新 `iac_repository.latest_version`，最终返回 `imported_state_count`。写库中途失败、超时或崩溃残留 MUST 通过既有清理链路按 `import_from_spec_id = spec_id` 回收。

#### Scenario: 大状态分批写入后顺序转正生效
- **WHEN** 空状态仓库上传含 500 个合法资源实例的 `.tfstate`（≤ 32MB）
- **THEN** 暂存状态分批写入期间 `ListState` 与 `GetState` 均不可见半截态；全部写完后依次完成分批置空 `import_from_spec_id`、更新 `iac_spec.status = "uploaded"` 与 `iac_repository.latest_version`，全部状态生效且响应 `imported_state_count = 500`

#### Scenario: 分批写库中途失败即时清理暂存态且不暴露半截状态
- **WHEN** 分批写入 `iac_spec_node` 或暂存 `iac_state` 中途发生错误、超时或客户端断连
- **THEN** 系统立即中止写入并在独立清理上下文内将 `iac_spec` 置为 `upload_failed`，删除已写节点及 `import_from_spec_id = spec_id` 的全部暂存 `iac_state`，对外查询全程不可见半截态，且支持原版本号重传

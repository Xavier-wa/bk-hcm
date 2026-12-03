# Design

## Context

动机与业务范围见 `proposal.md`，外部行为契约见 `specs/iac-tfstate-import/spec.md` 与 `specs/iac-server-config/spec.md`。

当前仓库已有基础设施：
- `cmd/iac-server/service/spec/upload.go` 已落地双模式上传（`multipart/form-data` 与 `application/json`）、单次 `iacparser.Inspect`、目录树构建与分批写库、三态防并发及三层残留清理（`cmd/iac-server/service/spec/clean.go` 已按 `import_from_spec_id = spec_id` 清理暂存 `iac_state`，且不删除 `import_from_spec_id = ""` 的已生效状态）。
- `pkg/iacparser/inspect.go` 已在单次遍历中输出 `InspectResult.ProviderBindings`（按 `(Module, Plugin, Alias)` 索引 `PluginInstanceID` 与静态 `ProviderConfig`）。
- `iac_state` 表、DAO（`IacStateDao.UpdateWithTx` 已将 `import_from_spec_id` 加入 `AddBlankedFields` 支持置空）、`data-service` CRUD 与 `ListState`/`GetState` 脱敏查询已就绪。
- `cmd/iac-server/logics/state/resolver.go` 已提供按 `plugin_name` 定位启用插件并向 `hc-service` 拉取 Schema 的能力。
- 当前仓库尚未实现 `iac_run` 表与 DAG 运行编排模块（`ExecuteSpec` 中保留了 `TODO`）。

## Goals / Non-Goals

**Goals:**
- 在零数据库写入前完成 `.tfstate` 提取、空状态准入、v4 格式与冲突校验、Provider 绑定反查、三层元数据校验、两趟依赖展开及 Kahn 静态判环。
- 保持上传阶段仅调用一次 `iacparser.Inspect` 且 `terraform.tfstate` 原文绝不进入 `iac_spec_node`。
- 将转换后的状态以 `import_from_spec_id = spec_id` 分批写入暂存态，保持 `data-service` 单表 CRUD 职责边界，全部写完后通过既有单表接口按固定顺序转正 `iac_state`、更新 `iac_spec.status = "uploaded"` 与 `iac_repository.latest_version`。
- 复用既有三层清理链路，确保写库中途失败、超时、断连或进程崩溃残留均可彻底回收并支持原版本号重传。

**Non-Goals:**
- 不支持导入含 `tainted` 或非空 `deposed` 的未完成态 `.tfstate`（直接返回 400 拦截，`iac_state.deposed` 统一初始化为 `{}`）。
- 不在导入阶段做 `schema_version` 校验，也不引入低版本 `UpgradeResourceState` 自动平滑升级。
- 不支持非空仓库的增量或覆盖导入；不改动 `iac_state` 表结构；不新增第三方依赖。
- 不在本变更中实现 `iac_run` 表与编排运行记录，仅在准入处预留 `checkNoActiveRun` 扩展点。

## Decisions

### 1. 压缩包与 JSON 双模式 `.tfstate` 提取设计（`pkg/iac/iacspec`）

- **方案**：在 `pkg/iac/iacspec` 扩展 `ExtractOptions` 增加 `MaxTfstateBytes`（默认 32MB），新增返回结构 `ExtractResult{Modules map[string]map[string]string, Tfstate []byte}`（或扩展现有 `ExtractFromArchive` 返回 `*ExtractResult` / 新增 `ExtractSpecFromArchive` 保持清晰调用）。
- **压缩包规则**：
  - 流式遍历时先按现有逻辑记录 `hasRootFile` 与 `topDirs`（用于判断是否剥离唯一外层包裹目录）。
  - 命中静默跳过列表的 state 附属文件（`terraform.tfstate.backup`、`*.tfstate.*.backup`、`.terraform.tfstate.lock.info`）直接跳过，不读入内存、不报错。
  - 命中 `terraform.tfstate` 时不直接按原始路径判定是否在根目录（因为可能处于唯一外层包裹目录 `<pkg>/terraform.tfstate` 下），而是先以 `MaxTfstateBytes` 限流读入候选列表；若出现非 `terraform.tfstate` 命名的 `*.tfstate`（如 `prod.tfstate`），直接返回 `InvalidParameter`。
  - 在完成 `strippedFiles()` 剥离单层包裹目录后，统一校验候选 `terraform.tfstate` 相对路径：仅当剥离后路径恰好为 `"terraform.tfstate"`（且最多 1 份）时写入 `ExtractResult.Tfstate`；若位于任何子目录（如 `modules/net/terraform.tfstate` 或 `terraform.tfstate.d/...`），返回 `InvalidParameter`。
  - `ExtractResult.Modules` 仅包含 `.tf` 文件，确保 `terraform.tfstate` 原文绝不进入 `BuildTree` 与 `iac_spec_node`。
- **JSON 模式规则**：
  - `UploadSpecJSONReq` 新增可选字段 `Tfstate json.RawMessage`（`json:"tfstate,omitempty"`）。
  - 校验 `len(req.Tfstate) <= cfg.MaxTfstateBytes`；若 `Tfstate` 非空且不为 `null`，提取为待导入状态；同时 `NormalizeModules` 对 `modules` 中出现的任意 `*.tfstate`（含 `terraform.tfstate`）一律返回 `InvalidParameter`（JSON 模式状态必须通过顶层 `tfstate` 传递）。
- **替代方案**：在 `UploadSpec` 侧二次打开压缩包读取 `.tfstate`。拒绝原因：会破坏单次流式解压与总解压体积限流，且重复实现单层包裹目录剥离逻辑。

### 2. 单次 `iacparser.Inspect` 透出 `ImportTargets`（`pkg/iacparser`）

- **方案**：在 `iacparser.InspectResult` 中向后兼容新增 `ImportTargets []string`，在 `inspectModule` 遍历 `rawMod.imports` 时复用既有 `parseImportTarget(imp.Body.Attributes["to"].Expr)` 拼出标准目标资源地址（含模块前缀 `joinModulePrefix(modulePrefix, typeName+"."+resName)`），去重排序后返回。
- **注意**：`import` 块中的 `to` 在带下标时（如 `tencentcloud_vpc.main[0]` 或 `module.net["gz"].tencentcloud_vpc.main`）需检查 `parseImportTarget` 对下标/模块前缀的支持情况；若 `to` 包含动态变量无法静态还原，按静态语法校验报错或保留其规范地址表达。
- **替代方案**：在 `iac-server` 中再次解析 HCL 查找 `import` 块。拒绝原因：违反「上传对同一份源码只调用一次 `Inspect`」规范。

### 3. 独立的 `.tfstate` 解析、反查与依赖展开包（`pkg/iac/iacstate/tfstate`）

将所有与数据库和 RPC 无关的纯计算逻辑沉淀在 `pkg/iac/iacstate/tfstate`，便于高覆盖度单元测试：

1. **v4 结构体解析与前置拦截**：
   - 反序列化 `version`、`resources[]`（忽略 `outputs`、`check_results`、`serial`、`lineage`、`terraform_version`）。
   - 校验 `version == 4`；若 `len(resources) == 0` 直接返回空结果集（保持空状态）。
   - 逐条校验 `mode ∈ {"managed", "data"}`、`attributes` 非空（拒绝仅含 `attributes_flat` 的旧格式）、`status != "tainted"`、`deposed == ""`（任一实例含非空 `deposed` 立即返回 `InvalidParameter` 并指明 `block_id`）。
2. **标准 `block_id` 拼接与唯一性校验**：
   - 规则对齐 `iacparser`：`[res.module + "."]` + `("data." 若 mode=="data")` + `res.type + "." + res.name` + `indexSuffix(inst.index_key)`（整数拼 `[0]`，字符串按 Go/HCL 双引号转义拼 `["key"]`，`null`/缺失不加后缀）。
   - 同一 `block_id` 出现多次返回 `InvalidParameter`；若 `block_id` 命中 `InspectResult.ImportTargets` 集合，返回 `InvalidParameter` 指明冲突地址。
3. **Provider 地址解析与 HCL 绑定反查**：
   - 解析固定语法 `[<module_addr>.]provider["<registry>/<namespace>/<plugin>"][.<alias>]`，抽出 `(module_addr, plugin, alias)`。
   - 若引号内为 `terraform.io/builtin/terraform`（或 `registry.terraform.io/hashicorp/builtin` 等内置形式，核心精确拦截 `terraform.io/builtin/terraform`），直接返回 `InvalidParameter`。
   - 按 `ProviderBindingKey{Module: module_addr, Plugin: plugin, Alias: alias}` 查 `InspectResult.ProviderBindings`：未命中或 `binding.PluginInstanceID == ""`（含动态表达式未决）均返回 `InvalidParameter` 并指明资源地址与缺失的 Provider 标识。
   - 同时回填静态 `binding.ProviderConfig` 到 `StateObject.ProviderConfig`。
4. **两趟块级 `dependencies` 展开与 Kahn 静态判环**：
   - 第一趟构建 `stateMap[blockID]` 与 `blockIndex[stripIndices(blockID)] -> []blockID`（剥离全部 `[...]` 下标，含模块下标与实例下标）。
   - 第二趟对每条 `current` 的 `dependencies` 逐项展开：
     - 若 `dep` 直接命中 `stateMap`，保留 `dep`；
     - 否则取 `candidates := blockIndex[dep]`，提取当前 `blockID` 的非空模块前缀列表（由深到浅，例如 `module.net["gz"].module.tier[0].` → `module.net["gz"].`），逐级筛选以该前缀开头的 `candidates`，首次命中非空子集即收窄返回；全部未命中（或当前在根模块）则兜底保留全部 `candidates`。
   - 过滤不在 `stateMap` 中的无效地址、剔除自引用（`dep == self`），去重并按字典序排序。
   - 全部展开完成后构建有向图执行 Kahn 拓扑排序判环；若已访问节点数小于 `len(stateMap)`，返回 `InvalidParameter` 指明存在静态依赖环。

### 4. 三层元数据校验与 `SchemaResolver` 扩展（`cmd/iac-server`）

为减少跨服务调用次数，按去重集合分三层批量校验（全部在任何数据库写入之前完成）：
1. **插件实例层（按去重 `plugin_instance_id` 集合，每批 ≤ 100）**：
   - 调用 `DataService().Global.IacPluginInstance.List`（按 `id IN [...]`，租户隔离由 `kt.TenantID` 自动注入）。
   - 校验每个 `plugin_instance_id` 均存在且 `inst.PluginName == expectedPlugin`（注：当前 `iac_plugin_instance` 表模型为租户级隔离，暂不含 `bk_biz_id` 列，若后续插件实例引入业务授权约束在此处统一追加校验）。
2. **插件与 Schema 层（按去重 `plugin` 集合）**：
   - 扩展 `cmd/iac-server/logics/state/resolver.go` 新增 `ResolveProviderSchema(kt, pluginName) (*tfjson.ProviderSchema, error)`，查询 `iac_plugin` 的 `enabled` 版本并调用 `HCService().IaCPlugin.GetSchema`。
   - 校验对应插件存在启用版本且 Schema 非空。
3. **资源类型层（逐实例）**：
   - `kind == "resource"` 查 `providerSchema.ResourceSchemas[typeName]`；`kind == "data"` 查 `providerSchema.DataSourceSchemas[typeName]`。
   - 不存在则返回 `InvalidParameter` 并指明 `block_id` 与缺失的 `type_name`；本阶段不校验 `inst.schema_version`。

### 5. 空状态准入检查与 `iac_run` 扩展点

- 在 `UploadSpec` 中，当检测到请求携带 `.tfstate` 时执行双条件准入（同时在创建 `uploading` 占位前的预检与写库前复核）：
  1. 调用 `DataService().Global.IacState.List`（`Filter: repository_id = ? AND import_from_spec_id = ''`，`Page: {Count: true}`），`Count > 0` 直接返回 `InvalidParameter`。
  2. 调用 `svc.checkNoActiveRun(kt, repositoryID)`：当前因仓库尚未实现 `iac_run` 表与编排引擎，默认返回 `nil` 并标注 `// TODO: query non-terminal iac_run records once execution orchestration is implemented`。
- 注意：即使 `.tfstate` 的 `resources` 为空数组，只要请求携带了 `.tfstate` 且仓库已有已生效状态，仍应按规则拦截，避免用户误以为非空仓库允许带状态文件发布。

### 6. 暂存态分批写库与单表顺序转正生效

- **暂存态分批写入（`cmd/iac-server/service/spec/upload.go`）**：
  - 在 `writeSpecTreeWithTimeout` 的同一写库硬超时上下文（`uploadWriteTimeoutSec`，默认 30s）内，完成节点与目录回填后，若存在待导入状态记录，按每批不超过 `cfg.MaxBatchFiles`（默认 100）且序列化字节数不超过 `cfg.MaxBatchBytes`（默认 4MB）调用 `DataService().Global.IacState.BatchCreate` 写入（每行 `ImportFromSpecID = specID`、`Deposed = "{}"`），并收集创建的 `stateIDs`。
  - 任一步失败、超时或断连均走既有 `MarkFailedAndCleanArtifacts`，按 `import_from_spec_id = specID` 即时删除全部暂存状态；进程崩溃则由 `pkg/cron` 定时巡检与下次上传兜底清理回收。
- **单表顺序转正生效（复用既有 `data-service` 单表接口）**：
  - 遵循 `data-service` 单表 CRUD 职责边界，不新增跨多表复合写入接口。
  - 在 `activateUploadedSpec` 中按固定顺序执行：
    1. 复核 `iac_spec` 仍处于 `uploading`；
    2. 若 `len(stateIDs) > 0`，再次复核该仓库不存在 `import_from_spec_id = ""` 的已生效 `iac_state`，然后按每批不超过 `constant.BatchOperationMaxLimit`（100）条调用 `DataService().Global.IacState.BatchUpdate` 将本次 `stateIDs` 的 `ImportFromSpecID` 指针置空为 `""`；
    3. 调用 `DataService().Global.IacSpec.BatchUpdate` 将 `iac_spec.status` 更新为 `"uploaded"`；
    4. 调用 `DataService().Global.IacRepository.BatchUpdate` 将 `iac_repository.latest_version` 更新为 `version`。
  - 若步骤 2 分批置空 `import_from_spec_id` 中途发生错误，使用独立清理上下文（10s）先尝试把已置空批次的 `stateIDs` 删回或将剩余暂存态清理，避免遗留半截状态，再将本次 `iac_spec` 置为 `upload_failed` 并返回错误。
- **替代方案**：在 `data-service` 新增跨 `iac_state` / `iac_spec` / `iac_repository` 三表的单事务复合接口。暂不采用原因：与现有 `UploadSpec` 单表顺序更新风格及 `data-service` 单表 CRUD 约定相冲突，后续如确有强原子需求可再独立演进。

## Risks / Trade-offs

- **[Risk] 多次单表调用转正期间的极短最终一致性窗口**：若在分批调用 `IacState.BatchUpdate` 置空 `import_from_spec_id` 或随后更新 `iac_spec.status` 期间进程突然崩溃，可能出现部分 `iac_state` 已转正而 `iac_spec` 仍为 `uploading` 的半截状态。
  → **Mitigation**：所有耗时较长的节点与暂存状态写入都在置空前完成，置空前复核 `uploading` 状态且每次仅更新轻量单列（500 行仅需 5 次 `BatchUpdate`），窗口极短；若置空中途报错（非进程硬杀），即时清理会按本次已知 `stateIDs` 尝试回滚已置空行并清理暂存态。
- **[Risk] `iac_state` 并发导入窗口**：在两个并发 `UploadSpec` 均携 `.tfstate` 到达空仓库时，若无并发防护可能出现竞态。
  → **Mitigation**：外层已有 `iac_spec` 三态防并发（同仓库只允许一个活跃 `uploading` 版本）+ 唯一键 `(repository_id, block_id)` + 转正前再次复核 `import_from_spec_id = ""` 为 0。
- **[Risk] 块级 `dependencies` 兜底全展开带来的保守跨下标依赖边**：首次导入后对根模块或跨模块多实例依赖会保留目标块全部存量实例 `block_id`。
  → **Mitigation**：仅影响首次执行前的 `OldDeps`（不触碰 `NewDeps`，且严格遵守块级偏序无环），首次 `ExecuteSpec` 写回后自动收敛为精确实例级 `depends_on`。
- **[Risk] 大文件（接近 32MB）JSON 反序列化与分批写库耗时**：接近上限的 `.tfstate` 可能包含数百至上千实例，需确保在 30s 写库硬超时内完成。
  → **Mitigation**：元数据校验按去重后的插件实例与插件名批量查询，避免 N+1 RPC；暂存态按 100 行 / 4MB 分批 `BulkInsert`，转正按 100 行分批 `BatchUpdate`（500 行共 10 次轻量批次调用），实测可远低于 10s。
- **[Risk] `iac_run` 尚未实现导致运行中任务准入暂为空钩子**：在编排模块上线前，空状态准入只拦截已有 `iac_state`。
  → **Mitigation**：当前 `ExecuteSpec` 本身尚未实现 DAG 编排提交（不会产生运行中 `iac_run`），因此不存在真实并发冲突；已预留 `checkNoActiveRun` 扩展点与 `TODO`，编排模块落地时直接接入即可。

## Migration Plan

- **数据库变更**：无需新增表或列（`iac_state.import_from_spec_id` 及索引已就绪）。
- **发布顺序**：仅需发布 `iac-server`（无 `data-service` 接口变更），默认填充 `maxTfstateBytes = 32MB`，完全向后兼容。
- **回滚策略**：直接回退 `iac-server` 至上一版本即可；既有 `UploadSpec` 无 `.tfstate` 场景与已转正的 `iac_state` 数据结构完全兼容，无需数据回滚。

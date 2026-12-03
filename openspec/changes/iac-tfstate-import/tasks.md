# Tasks

## 1. 配置与常量增量

- [x] 1.1 在 `pkg/criteria/constant/iac_spec.go` 新增 `.tfstate` 导入默认上限常量（`DefaultIacSpecMaxTfstateBytes = 32 * 1024 * 1024`）及状态文件名/后缀常量（`terraform.tfstate`、`.tfstate`、`.backup`、`.terraform.tfstate.lock.info`），在 `pkg/cc/types.go` 的 `IacSpecConfig` 新增 `MaxTfstateBytes` 默认值填充与范围校验（`0 < maxTfstateBytes <= maxArchiveBytes`），并补充 `pkg/cc/iac_server_test.go` 单元测试通过 `go test ./pkg/cc/...` 验证。

## 2. HCL Inspect 扩展与双模式 .tfstate 输入提取

- [x] 2.1 在 `pkg/iacparser/inspect.go` 为 `InspectResult` 向后兼容新增 `ImportTargets []string`，在 `inspectModule` 单次遍历中复用 `parseImportTarget` 提取所有 `import` 块目标资源地址（含模块前缀）并去重排序；在 `pkg/iacparser/inspect_test.go` 补充根模块、子模块及多 `import` 块单测，通过 `go test ./pkg/iacparser/...` 验证。
- [x] 2.2 在 `pkg/iac/iacspec/archive.go` 扩展 `ExtractOptions`（新增 `MaxTfstateBytes`）与提取结果结构，实现压缩包剥离单层包裹目录后提取根目录 `./terraform.tfstate`、静默跳过备份与锁文件、拒绝子目录或自定义命名 `*.tfstate` 与超限文件，并确保 `terraform.tfstate` 不进入 `Modules`；同步在 `NormalizeModules` 中拦截 JSON `modules` 内的任意 `*.tfstate`。在 `pkg/iac/iacspec/archive_test.go` 补充上述正反场景单测，通过 `go test ./pkg/iac/iacspec/...` 验证。
- [x] 2.3 在 `pkg/api/iac-server/spec.go` 为 `UploadSpecJSONReq` 新增可选 `Tfstate json.RawMessage` 字段及体积/JSON 合法性校验，并在 `pkg/api/iac-server/spec_test.go` 补充单测，通过 `go test ./pkg/api/iac-server/...` 验证。

## 3. .tfstate v4 解析、Provider 反查与依赖展开引擎（`pkg/iac/iacstate/tfstate`）

- [x] 3.1 新建 `pkg/iac/iacstate/tfstate` 包，实现 v4 `.tfstate` 解析、前置格式与异常拦截（非 v4、仅 `attributes_flat`、非法 `mode`、`status == "tainted"`、非空 `deposed`、重复 `block_id`、与 `ImportTargets` 冲突、忽略顶层 `outputs`/`serial`/`lineage` 等）及空 `resources` 放行，编写单测覆盖全部拦截分支并通过 `go test ./pkg/iac/iacstate/tfstate/...` 验证。
- [x] 3.2 在 `pkg/iac/iacstate/tfstate` 实现 Provider 地址解析（`[<module_addr>.]provider["<registry>/<namespace>/<plugin>"][.<alias>]`）、内置虚拟 Provider `terraform.io/builtin/terraform` 拦截，以及按 `(module_addr, plugin, alias)` 反查 `InspectResult.ProviderBindings` 补齐 `(plugin, plugin_instance_id, provider_config)`（缺失或动态未决报错），编写覆盖根模块/别名/子模块穿透/孤儿资源/内置 Provider 的单测并通过 `go test ./pkg/iac/iacstate/tfstate/...` 验证。
- [x] 3.3 在 `pkg/iac/iacstate/tfstate` 实现实例拆行、`block_id` 标准拼接（模块前缀 + `data.` 前缀 + 整数/字符串转义 `index_key`）、`current` 字段映射与 `deposed = {}` 初始化、两趟块级 `dependencies` 展开（由深到浅模块前缀收窄 + 未命中兜底全集 + 清洗无效/自引用去重排序）以及 Kahn 静态拓扑判环，编写覆盖多实例/嵌套模块/跨模块/成环场景的单测并通过 `go test ./pkg/iac/iacstate/tfstate/...` 验证。

## 4. iac-server UploadSpec 编排集成与三层元数据校验

- [x] 4.1 在 `cmd/iac-server/logics/state/resolver.go` 扩展 `SchemaResolver`，新增 `ResolveProviderSchema(kt, pluginName) (*tfjson.ProviderSchema, error)` 返回插件启用版本的完整 Schema，保持既有 `ResolveBlock` 行为不变，并补充对应单测通过 `go test ./cmd/iac-server/logics/state/...` 验证。
- [x] 4.2 在 `cmd/iac-server/service/spec/` 新增状态导入校验、分批写库与顺序转正逻辑：实现空状态准入检查（校验 `import_from_spec_id = ""` 为 0 并预留 `checkNoActiveRun` + `TODO`）、去重三层元数据校验（插件实例租户归属与 `plugin_name` 匹配 → 插件启用与 Schema 获取 → `type_name` 存在性校验，不做 `schema_version` 校验）、在 `UploadSpec` 写库硬超时内按 `maxBatchFiles`/`maxBatchBytes` 调用 `IacState.BatchCreate` 写入暂存态（`import_from_spec_id = spec_id`）并记录 `stateIDs`、在 `activateUploadedSpec` 中按顺序复核并分批调用 `IacState.BatchUpdate` 清空 `import_from_spec_id`（失败时尝试回滚本次 `stateIDs` 并标记失败）→ 更新 `iac_spec.status = "uploaded"` → 更新 `iac_repository.latest_version`，并在响应中返回实际 `imported_state_count`。
- [x] 4.3 在 `cmd/iac-server/service/spec/spec_test.go` 补充 `UploadSpec` 带 `.tfstate` 的完整服务层单测（覆盖压缩包/JSON 双模式成功导入、空 `resources`、非空仓库拦截、三层元数据校验失败零写库、写库中途失败即时清理暂存态、转正分批置空与失败回滚、500 实例导入性能验证），通过 `go test ./cmd/iac-server/service/spec/...` 验证。

## 5. 跨模块回归与规范校验

- [x] 5.1 运行全量受影响包测试与静态检查：`go test ./pkg/cc/... ./pkg/iacparser/... ./pkg/iac/... ./pkg/api/iac-server/... ./cmd/iac-server/...` 与 `go vet` 检查，确认全部通过且无未清理的临时产物。

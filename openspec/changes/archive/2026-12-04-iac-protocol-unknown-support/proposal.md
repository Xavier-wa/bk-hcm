## Why

在 IaC 多资源编排的 Plan 阶段，上游新建或触发重建资源的输出属性（如 `SG.id`）在执行 Apply 前尚未确定，其语义应为 `unknown`（未知待定值）而非 `null`（显式置空）。当前系统仅在最底层 `cmd/hc-service/logics/tfruntime/codec` 支持 `codec.Unknown`，向上进入 `TFPluginAdaptor`、`composer`、南北向 HTTP 协议、`pkg/iacparser` 与 `task-server` 后全部退化为 `null` 或触发错误，导致插件无法区分清空与待生成/重算、`task-server` 被迫在 Plan 阶段逐字段试算并吞掉真实表达式错误、`data` 数据源与动态 `import.id` 链路断裂以及 `lifecycle.replace_triggered_by` 漏触发重建。本期全链路贯通南北向协议、双引擎插件适配、HCL 两阶段解析求值与调度层的 `unknown` 语义，实现 Plan 准确率 100%、真实错误拦截率 100% 及终态状态库 `iac_state` 零 `unknown` 污染。

## What Changes

### 本期包含（与需求文档 `docs/reqs/南北向协议未知值.md` 一致）

1. **协议层契约与边界校验**（`pkg/criteria/constant`、`pkg/iac/specialvalue`、`pkg/api/core/plugin`、`pkg/api/hc-service/iac-plugin`、`pkg/thirdparty/api-gateway/plugin`）：
   - 在 `pkg/criteria/constant/iac.go` 统一定义协议保留键 `IaCSpecialValueKey = "__hcm_special__"` 与未知值 `IaCSpecialValueUnknown = "unknown"`；在独立包 `pkg/iac/specialvalue` 提供无状态并发安全工具 `NewUnknown`、`IsUnknown`、`ContainsUnknown`、`ValidateSpecialValue`（校验合法 `unknown`、非法形态含任意带保留键的 `map[string]string`、禁止位 `unknown`）及 `CollectUnknownPaths`，并在南向包 `pkg/thirdparty/api-gateway/plugin` 薄包装重导出前 4 个核心工具函数。
   - 按接口允许矩阵（R-002）补齐北向（`CommonInstanceReq.ProviderConfig` 与 `PlanReq`/`ExecuteReq`/`ValidateReq`/`ReadDataReq`/`RefreshReq`/`ListReq` 等）与南向（`PlanReq`/`ApplyReq`/`ValidateReq`/`ReadDataReq`/`RefreshReq`/`ListReq` 等）请求 `Validate()` 特殊值边界校验，并在 `pkg/api/core/plugin`（`ListData`）与 `pkg/thirdparty/api-gateway/plugin`（`PlanData`/`ApplyData`/`StateData`/`ValidateListResponse`）提供南向响应 `State` 边界校验契约方法（仅 `/plan` 响应允许合法 `unknown`，其余响应严禁任何 `unknown` 或非法形态）。

2. **`hc-service` Schema 校验、状态合成与双插件适配**（`cmd/hc-service/logics/plugin/{schema,instance}`、`cmd/hc-service/logics/iac-plugin/{composer.go,router/,tf-plugin/adaptor/,http-plugin/}`）：
   - `plugin/schema/validate.go` 与 `plugin/instance/properties.go`：`ValidateCtyType` 新增 `allowUnknown bool` 参数；`composer.go` 传 `true` 放行合法 `unknown` 并通过 `rejectSpecialValueMap` 拦截 Map/Object/动态类型中的畸形特殊值；`plugin/instance/properties.go` 传 `false` 严禁插件实例 `properties` 携带 `unknown` 或畸形特殊值。
   - `composer.go`：`ValidateConfigAndRecompute` 放行整体或元素为合法 `unknown` 的嵌套块/嵌套属性（仍拦截纯 `computed` 设值）；`ComposeProposedState` 对新建纯 `computed`、新建未填 `optional+computed` 及更新命中 `recompute` 的 `optional+computed` 输出 `{"__hcm_special__": "unknown"}`（替代 `nil`），纯 `optional` 未填仍输出 `nil`，并复用于 `ReadData` 延迟读取。
   - `router/router.go`：`ReadData` 向 `httpPlugin.ReadData` 透传 `routeCtx.Schema`。
   - `tf-plugin/adaptor/`：不改动底层 `tfruntime/codec`，在适配层通过 `toTFUnknowns` / `toHCMUnknowns` 实现协议 `unknown` ↔ `codec.Unknown` 无损双向转换（保留 `*big.Float` 数值归一化）；适配 `Validate`/`Plan`/`Execute`、`stateEqual`（遇未知返回 `false`）及 `ReadData` 延迟读取（校验已知字段，通过则跳过真实 `ReadDataSource` 按 Schema 合成延迟态）；终态 `Execute` 检出残留 `codec.Unknown` 时无论插件是否报错均追加 `TFPluginDiagStateNotWhollyKnown` Error、置 `status=failed` 并清洗残留 `unknown` 为 `nil` 保留已知字段防孤儿资源；TF 只读接口（`Import`/`Refresh`/真实 `ReadData`/Pre-Refresh）检出残留 `codec.Unknown` **统一返回 `State: nil` + `TFPluginDiagStateNotWhollyKnown` Error 诊断**。
   - `http-plugin/executor.go`：`Plan`/`Apply`/`Validate` 透传 `unknown`；`ReadData` 含 `unknown` 时走延迟读取（若声明 `Capabilities.Validate` 先调 `/validate` 校验已知字段，通过或不支持则跳过 `/read_data` 合成延迟态）；对所有南向响应执行边界校验，违约一律返回 `errf.Aborted`。

3. **`pkg/iacparser` 一阶段保留键拦截、动态 `import.id` 与二阶段 `unknown` 原生求值**（`pkg/iacparser/`）：
   - 阶段一 `Parse` 递归拦截 `ParseReq.Vars` 及模块解析/展开静态产物中的保留键 `"__hcm_special__"`。
   - 阶段一 `decomposeImportBlock` 放开动态 `import.id` 引用：`idVal.isPending == true` 时写入 `PendingExprs["import_id"]` 并将 `idVal.deps` 合并去重排序至 `DependsOn`（纳入拓扑排序与环路检测）；静态值经 `cty/convert` 按 Terraform 规则隐式转为非空字符串（支持 `string`/`number`/`bool`），`null`/空串/集合对象一阶段报错。
   - **BREAKING**：升级 `Parser.EvalBlock` 签名为 `EvalBlock(req *EvalReq) (*EvalResult, error)`（移除/不设 `EvalReq.AllowUnknown` 开关），新增 `EvalResult{Config map[string]any, UnknownPaths []string}`，其中 `UnknownPaths` 调用 `specialvalue.CollectUnknownPaths` 递归收集最终 `Config` 中所有 `unknown` 叶子路径（点分与下标格式如 `security_group_ids[1]`、`tags.sg`，字典序去重）。
   - 阶段二支持 `DependencyStates` 中合法 `unknown` 映射为 `cty.DynamicVal` 原生求值、拦截非法特殊值形态与表达式自造保留键、将未知求值结果（含未知长度集合与未知 Map 键）转回 `{"__hcm_special__": "unknown"}` 回填深拷贝副本；修复 `index`/`length`/`try`/`can` 对未知参数的语义处理。

4. **`task-server` Plan/Apply 调度、生命周期与差异比对适配**（`cmd/task-server/logics/action/iac/`）：
   - `PlanTaskResult.UnknownPaths` 字段在 `pkg/api/task-server/iac.go` 中予以保留，并在 `planDataNode` 与 `buildResourcePlanTaskResult` 中通过 `specialvalue.CollectUnknownPaths(resp.State)` 主动填充（`replace_triggered_by` 仍直接原位检测 `PlannedState`，不依赖该字段）。
   - `ActionIaCApplyNode`：`helpers.go` 的 `evalPendingExprsFromState` 适配 `*EvalResult`，对 `Block.Config` 与 `Block.ProviderConfig`（覆盖 `resource`/`data`/`import` 全部节点类型）只要 `len(evalRes.UnknownPaths) > 0` 立即报错失败（指明 `UnknownPaths`），零北向调用。
   - `ActionIaCPlanNode`：废弃逐字段试算与“报错跳过”兜底（`trialEvalPlanPendingExprs`），改为一次性全量调用 `EvalBlock`（真实错误立即置 `failed` 零北向调用）；`evalPlanProviderConfig` 检出 `len(evalRes.UnknownPaths) > 0` 立即阻断 Plan；按节点类型与 `UnknownPaths` 分流——`import` 在 `len(UnknownPaths) > 0` 或 `import_id` 无法按 Terraform 规则转为非空字符串时立即失败零调用，确定值正常调用 `/import`；`data`/`resource` 携 `unknown` 正常调北向。
   - `lifecycle.go` & `helpers.go`：`replace_triggered_by` 改为原位递归检测上游 `PlannedState`（支持精确、祖先、子孙未知命中触发重建）；`ignore_changes` 下钻遇整体 `unknown` 父容器跳过该子路径并原样保留 `unknown`（整块或 `"all"` 照常还原旧值）；`deepEqualJSON`（及 `resolveResourceHasDiff`）遇 `unknown` 一律判不相等（`HasDiff = true`）。

5. **配套测试与基准验证**：
   - 补齐四层单元测试（含 `plugin/schema`、`plugin/instance`、`pkg/iac/specialvalue`）、保留键注入安全测试、`-race` 并发安全测试、`BenchmarkSpecialValue`（< 1ms）与 `BenchmarkEvalBlock`（< 5ms），并同步更新受 TF 只读 `State: nil`、`ValidateCtyType` 签名、`EvalBlock` 签名及 `PlanTaskResult.UnknownPaths` 填充影响的既有单测。

### 本期不包含（显式边界）

1. 除 `unknown` 外的其他特殊值类型（如 `sensitive`、`ephemeral` 等）扩展。
2. 北向 `/plan`（`proto.PlanResult`）新增 `has_diff` 字段（继续沿用 `resolveResourceHasDiff` 兜底并增强 `unknown` 判异）。
3. 底层 `cmd/hc-service/logics/tfruntime/codec` 改造（保持原样不动）。
4. 外部三方 HTTP 插件（如 `bkcmdb`、`itsm` 等）服务端业务代码改造。
5. `plugin_version` semver 2.0.0 规范改造（与本需求无关，已排除）。
6. iWiki 协议文档（北向/南向/HCL 语法解析）同步更新（另行安排）。
7. 前端 UI 页面展示改造。

## Capabilities

### New Capabilities

- `plugin-special-value-protocol`: 协议保留键 `"__hcm_special__"` 与未知值 `"unknown"` 的公共常量（`pkg/criteria/constant`）、构造/识别/包含性检测/递归校验/叶子路径收集工具（`pkg/iac/specialvalue`）及南向重导出规范。
- `tf-plugin-unknown-adaptation`: 本地 TF 插件适配层（`TFPluginAdaptor`）边界上的协议 `unknown` ↔ `codec.Unknown` 双向转换（`toTFUnknowns`/`toHCMUnknowns`）、`Plan`/`Validate`/`Execute` 透传、`ReadData` 延迟读取与校验、`stateEqual` 判异、终态 `Execute` 残留 `unknown` 孤儿保护及只读接口统一返回 `State: nil` + Error 诊断规范。

### Modified Capabilities

- `plugin-northbound-contract-sdk`: 北向 `CommonInstanceReq.ProviderConfig` 与各 POST 接口请求 `Validate()` 补齐按 R-002 允许矩阵的特殊值边界校验。
- `plugin-southbound-client`: 南向各请求 `Validate()` 补齐按 R-002 允许矩阵的特殊值校验，并新增南向响应 `State` 边界校验契约方法（含 `ValidateListResponse`）。
- `plugin-state-composer-thirdparty`: 公共 `ValidateCtyType` 增加 `allowUnknown` 开关（`composer.go` 放行合法 `unknown`，`plugin/instance/properties.go` 严禁 `unknown`）；状态校验与合成器（`composer.go`）适配 `unknown` 放行与新建/`recompute` 产出 `unknown`；三方 HTTP 执行层支持 `ReadData` 延迟读取与全量南向响应边界校验（违约返回 `errf.Aborted`）。
- `plugin-instance-router`: 路由层 `ReadData` 向 `httpPlugin.ReadData` 透传 `routeCtx.Schema` 以支撑延迟读取。
- `hcl-parser-contract-and-single-module`: 阶段一 `Parse` 新增源头保留键 `"__hcm_special__"` 防注入拦截；`import` 块放开动态 `import.id` 进入 `PendingExprs["import_id"]` 与 `DependsOn`；`Parser.EvalBlock` 签名升级为 `(*EvalResult, error)` 并新增 `EvalResult`。
- `hcl-stage2-eval-and-backfill`: 阶段二 `EvalBlock` 支持 `unknown` 原生求值、非法标记与表达式自造保留键拦截、点分与下标格式叶子 `UnknownPaths` 递归收集，以及 `index`/`length`/`try`/`can` 内置函数未知语义修复。
- `iac-dag-node-contract-and-detail`: `PlanTaskResult` 保留 `PlannedState` 原位 `unknown` 标记与 `UnknownPaths` 叶子路径汇总契约。
- `iac-plan-node-schedule`: `ActionIaCPlanNode` 移除逐字段试算与报错跳过兜底，改为全量求值报错即失败；`evalPlanProviderConfig` 拦截 `provider_config` 中的 `unknown`；按节点类型与 `UnknownPaths` 分流（含动态 `import` 拦截）；`data`/`resource` 节点按 `PlannedState` 填充 `PlanTaskResult.UnknownPaths`；`deepEqualJSON` / `resolveResourceHasDiff` 遇 `unknown` 判有变更。
- `iac-special-lifecycle-processing`: `replace_triggered_by` 改为原位递归检测上游 `PlannedState`（精确/祖先/子孙未知）；`ignore_changes` 下钻遇整体 `unknown` 父容器跳过子路径保留 `unknown`。
- `iac-apply-node-and-state-writeback`: `ActionIaCApplyNode`（`helpers.go` 的 `evalPendingExprsFromState`）适配 `*EvalResult`，对 `Block.Config` 与 `Block.ProviderConfig` 任意节点 `len(UnknownPaths) > 0` 立即失败阻断，零北向调用。

## Impact

- **受影响代码包（本仓内部）**：
  - Wave 1：`pkg/criteria/constant`、`pkg/iac/specialvalue`、`pkg/api/core/plugin`、`pkg/api/hc-service/iac-plugin`、`pkg/thirdparty/api-gateway/plugin`
  - Wave 2A：`cmd/hc-service/logics/plugin/{schema,instance}`、`cmd/hc-service/logics/iac-plugin/{composer.go,router,tf-plugin/adaptor,http-plugin}`
  - Wave 2B：`pkg/iacparser`
  - Wave 3：`pkg/api/task-server`（单测）、`cmd/task-server/logics/action/iac`
- **破坏性内部 Go 契约变更**：
  - `pkg/iacparser.Parser.EvalBlock(req *EvalReq)` 返回类型由 `(map[string]any, error)` 变更为 `(*EvalResult, error)`，需同步更新 `cmd/task-server/logics/action/iac/{helpers.go,plan.go}` 及 `pkg/iacparser/*_test.go`。
  - `cmd/hc-service/logics/plugin/schema.ValidateCtyType` 新增 `allowUnknown bool` 参数，需同步更新 `composer.go`、`plugin/instance/properties.go` 及对应单测。
  - `cmd/hc-service/logics/iac-plugin/http-plugin.Service.ReadData` 新增 `schema *coreplugin.PluginSchema` 入参，需同步更新 `router/router.go` 及对应单测。
- **不破坏外部兼容性**：存量不含 `unknown` 且未使用 `"__hcm_special__"` 键的 HCL 模板与三方 HTTP 插件 100% 向后兼容；`cmd/hc-service/logics/tfruntime/codec` 与数据库表结构 `iac_state` 零改动。

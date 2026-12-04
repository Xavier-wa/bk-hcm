## Context

在 HCM IaC 引擎的多资源编排链路中，数据流贯穿四个核心层级：
1. **协议契约层（Wave 1）**：`pkg/criteria/constant`、`pkg/iac/specialvalue`、`pkg/api/core/plugin`、`pkg/api/hc-service/iac-plugin`、`pkg/thirdparty/api-gateway/plugin`
2. **插件网关执行层（Wave 2A）**：`cmd/hc-service/logics/plugin/{schema,instance}`、`cmd/hc-service/logics/iac-plugin/{composer.go,router/,tf-plugin/adaptor/,http-plugin/}`
3. **HCL 两阶段解析求值层（Wave 2B）**：`pkg/iacparser`
4. **DAG 节点调度层（Wave 3）**：`pkg/api/task-server`、`cmd/task-server/logics/action/iac`

**现状瓶颈**：
- 最底层 `cmd/hc-service/logics/tfruntime/codec` 已原生支持 `codec.Unknown` 与 msgpack `DynamicValue` 编解码，但 `TFPluginAdaptor` 在出站时调用 `nullifyUnknowns` 将所有未知值洗为 `nil`；
- `composer.go` 对新建 `computed`、未填 `optional+computed` 及命中 `recompute` 字段均输出 `nil`，使插件无法区分“用户清空”与“待生成/重算”；
- `pkg/iacparser` 阶段一未拦截用户源头保留键且拒绝动态 `import.id`；阶段二 `EvalBlock` 返回 `(map[string]any, error)`，无法识别 `unknown` 且 `index`/`length`/`try`/`can` 遇未知值行为有缺陷；
- `task-server` 被迫在 Plan 阶段逐字段试算并跳过报错（`trialEvalPlanPendingExprs`），掩盖用户真实表达式错误；`PlanTaskResult.UnknownPaths` 从未赋值导致 `replace_triggered_by` 漏触发；`ignore_changes` 未保护整体 `unknown` 父容器。

**关联 TAPD 需求**：
- 父需求 `#1069995598140224491`（统一覆盖 4 个子需求：`1069995598140731925`、`1069995598140731981`、`1069995598140732009`、`1069995598140732080`）。

## Goals / Non-Goals

**Goals:**
- 建立全链路唯一的轻量化无类型描述符 `unknown` JSON 协议契约 `{"__hcm_special__": "unknown"}` 与公共工具包 `pkg/iac/specialvalue`，并在南北向所有接口入参（含 `CommonInstanceReq.ProviderConfig`）与南向响应边界落地校验。
- 贯通 `plugin/schema`、`plugin/instance`、`composer`、`router`、`TFPluginAdaptor` 与 `httpplugin.Service` 的 `unknown` 校验/透传、双引擎 `ReadData` 延迟读取、终态/只读防污染拦截及 TF `Execute` 孤儿资源保护。
- 升级 `pkg/iacparser`：一阶段防保留键注入与动态 `import.id` 放开；二阶段无 `AllowUnknown` 开关的 `EvalBlock(req *EvalReq) (*EvalResult, error)` 原生求值、点分与下标格式叶子 `UnknownPaths` 收集与 `index`/`length`/`try`/`can` 修复。
- 适配 `task-server`：Apply（`helpers.go` 的 `evalPendingExprsFromState`）零延迟拦截 `Block.Config` 与 `Block.ProviderConfig` 中的 `len(UnknownPaths) > 0`；Plan 一次性全量求值报错不跳过、`evalPlanProviderConfig` 阻断 `unknown`、动态 `import` 分流、`PlanTaskResult.UnknownPaths` 自动填充、`replace_triggered_by` 原位递归检测、`ignore_changes` 未知父容器保护与 `deepEqualJSON` 判异。
- 达成性能目标（`EvalBlock` P99 < 5ms；`ValidateSpecialValue` 与 `unknown` 双向转换 P99 < 1ms）、并发安全（`-race` 零竞态）与敏感信息脱敏（不泄露 `Properties` 与 `Prior.Private`）。

**Non-Goals:**
- 不扩展 `unknown` 之外的其他特殊值类型（`sensitive`、`ephemeral` 等）。
- 不修改 `proto.PlanResult` 新增 `has_diff` 字段。
- 不修改 `cmd/hc-service/logics/tfruntime/codec`。
- 不改动外部三方 HTTP 插件服务端代码（如 `bkcmdb`、`itsm`）。
- 不处理 `plugin_version` semver 2.0.0 规范改造。
- 不在本期同步更新 iWiki 协议文档，不涉及前端 UI 变更。

## Decisions

### Decision 1: 唯一真相源特殊值工具与南北向边界校验

- **选择**：
  - 在 `pkg/criteria/constant/iac.go` 定义协议常量 `IaCSpecialValueKey = "__hcm_special__"`、`IaCSpecialValueUnknown = "unknown"`；
  - 在独立工具包 `pkg/iac/specialvalue/special_value.go` 提供 `NewUnknown()`、`IsUnknown(v any) bool`、`ContainsUnknown(v any) bool`、`ValidateSpecialValue(fieldPath string, v any, allowUnknown bool) error` 与 `CollectUnknownPaths(root map[string]any) []string`；
  - 在 `pkg/thirdparty/api-gateway/plugin/types.go` 通过薄包装函数重导出 `NewUnknown`、`IsUnknown`、`ContainsUnknown`、`ValidateSpecialValue` 四个函数，供南向调用方复用。
- **备选方案与取舍**：
  - 备选 A：携带 `type` 字段（如 `{"__hcm_special__": "unknown", "type": "string"}`）→ 放弃，会迫使三方 HTTP 插件手写强类型描述符，大幅提高接入成本；底层 TF 已有 Schema 驱动编解码，无需 JSON 携带类型。
  - 备选 B：将特殊值工具放入 `pkg/api/core/plugin` → 改为独立下沉至 `pkg/iac/specialvalue` + `pkg/criteria/constant`，使 `pkg/iacparser`、`pkg/api/*`、`pkg/thirdparty/*`、`cmd/hc-service`、`cmd/task-server` 均可无环直接依赖，且 `CollectUnknownPaths` 可跨 `pkg/iacparser` 与 `task-server` 复用。
- **递归校验核心细节**：
  - 遍历 `map[string]any` 时先检查是否存在键 `constant.IaCSpecialValueKey`：
    - 若存在：当且仅当 `len(m) == 1` 且 `val == constant.IaCSpecialValueUnknown`（严格字符串类型）为合法 `unknown` 形态；若 `allowUnknown == false` 报越界错误（含 `fieldPath`），否则返回 `nil`；若值非 `"unknown"` 或 `len(m) > 1` 报形态非法错误（无论 `allowUnknown` 真假）。
    - 若不存在：按 key 递归校验各子值。
  - 遍历 `map[string]string` 时：若存在键 `constant.IaCSpecialValueKey`，无论 `allowUnknown` 取值如何，一律报形态非法错误（`contains invalid special value object`），与 `IsUnknown`/`ContainsUnknown` 仅认 `map[string]any` 严格一致；不含保留键的普通 `map[string]string` 正常放行。
  - 遍历 `[]any`、`[]map[string]any` 时按下标拼接 `fmt.Sprintf("%s[%d]", fieldPath, i)` 递归校验。
- **北向公共字段校验**：在 `pkg/api/hc-service/iac-plugin/northbound.go` 的 `CommonInstanceReq.Validate()` 中增加 `specialvalue.ValidateSpecialValue("provider_config", req.ProviderConfig, false)`，统一覆盖全部 9 个北向接口的 `provider_config`。
- **响应校验方法放置**：在 `pkg/thirdparty/api-gateway/plugin/types.go` 为 `*PlanData`（`allowUnknown=true`）、`*ApplyData`（`allowUnknown=false`）、`*StateData`（`allowUnknown=false`）增加 `ValidateResponse() error`，为 `pkg/api/core/plugin` 的 `*ListData` 增加 `ValidateResponse() error` 并在南向包提供 `ValidateListResponse(*ListData) error` 统一校验所有 `Items[i].State`（`allowUnknown=false`）。

### Decision 2: `plugin/schema`、`plugin/instance` 与 `composer.go` 适配 `unknown` 并复用于 `ReadData` 延迟读取

- **选择**：
  1. `cmd/hc-service/logics/plugin/schema/validate.go`：`ValidateCtyType(ty cty.Type, val any, fieldPath string, allowUnknown bool) error` 新增 `allowUnknown` 参数：
     - `allowUnknown && specialvalue.IsUnknown(val)` 时直接放行返回 `nil`；
     - `ty == cty.NilType || ty == cty.DynamicPseudoType` 时调用 `specialvalue.ValidateSpecialValue(fieldPath, val, allowUnknown)` 防止漏放非法特殊值或禁止位 `unknown`；
     - `validateCtyObject` 与 `validateCtyMap` 中增加 `rejectSpecialValueMap`，拦截含保留键的对象（含畸形特殊值及禁止位 `unknown`）。
     - `composer.go` 调用 `ValidateCtyType(..., true)` 放行配置中的合法 `unknown`；`cmd/hc-service/logics/plugin/instance/properties.go` 调用 `ValidateCtyType(..., false)` 严格拒绝插件实例 `properties` 中的 `unknown` 与畸形特殊值。
  2. `composer.go` 保持 `ValidateConfigAndRecompute` 与 `ComposeProposedState` 签名不变，内部增量适配 `specialvalue.IsUnknown`：
     - `validateBlockConfig`：纯 `computed` 校验在嵌套块检查之前执行，仍拦截赋非 `nil` 值（含 `unknown`）；普通属性调 `pluginschema.ValidateCtyType(..., true)`；嵌套块/嵌套属性整体或元素为 `specialvalue.IsUnknown` 时放行不下钻。
     - `composeBlockState` / `composeNestedAttrValue` / `composeNestedBlockValue` / `composeAttributeValue`：纯 `computed` 新建（`priorState == nil`）、`optional+computed` 新建未填或更新命中 `recompute` 输出 `specialvalue.NewUnknown()`；`required` / 纯 `optional` 未填仍输出 `nil`；整体或元素为 `unknown` 时原位输出 `specialvalue.NewUnknown()`。
  3. **延迟读取复用**：TF 与 HTTP 路径在 `ReadData` 检测到 `specialvalue.ContainsUnknown(req.Config)` 且配置校验通过后，直接调用 `ComposeProposedState(dsSchema.Block, nil, req.Config, nil)`。因 `priorState == nil` 且 `recompute == nil`，所有已知输入参数被保留，所有数据源输出属性自动合成 `{"__hcm_special__": "unknown"}`。

### Decision 3: 双插件适配层的边界转换、延迟读取与终态分级处置

- **本地 TF 适配器（`cmd/hc-service/logics/iac-plugin/tf-plugin/adaptor/`）**：
  - **不动 `tfruntime/codec`**：在 `convert.go` 新增 `toTFUnknowns(map[string]any) map[string]any`（内部 `toTFUnknownValue` 递归支持 `map[string]any`、`[]any`、`[]map[string]any`）与 `toHCMUnknowns(map[string]any) (map[string]any, bool)`（内部 `toHCMUnknownValue` 递归转换并复用 `normalizeBigFloat` 归一化数值，且不原地修改入参）。
  - **入站转换时机**：
    - `prepareChangeContext`：在 `ValidateConfigAndRecompute`（使用协议格式校验）之后、`ValidateResourceTypeConfig` 之前将 `in.config` 经 `toTFUnknowns` 存入 `changeContext.config`；在 `ComposeProposedState` 合成 `proposedNewState` 之后，经 `toTFUnknowns` 转为 TF 格式传给 `PlanResourceChange`（`Execute` 与 `Plan` 共用）。`ApplyResourceChange` 接收 `planResp.PlannedState` 与 `prep.config`。
    - `Validate`：调用 `ValidateResourceTypeConfig`/`ValidateDataSourceConfig` 前对 `req.Config` 执行 `toTFUnknowns`。
  - **出站转换与残留 `unknown` 分级处理**：
    - `Plan`：出站调用 `toHCMUnknowns(planResp.PlannedState)`，保留所有合法 `unknown` 标记对象。
    - `Execute`：对 `applyState` 调 `nullifyUnknowns(applyState)`。若 `hadUnknown == true`，**无论 `applyErr` 是否为 `nil`**，强制追加 `constant.TFPluginDiagStateNotWhollyKnown` Error 诊断并走失败分支（`Status = failed`、`Message = extractErrorSummary(diags)`），且 `State` 返回清洗后的 `cleanedState`（已落地字段如 `id` 保留，残留 `unknown` 置 `nil`），同时保留 `buildFailedExecuteResult` 的三级挽回逻辑。
    - **只读与 Pre-Refresh 统一返回 `State: nil` + Error**：
      - `buildStateResult`（服务 `Import` 与 `Refresh`）：调用 `nullifyUnknowns(rawState)` 检出 `hadUnknown == true` 时返回 `buildStateDiagnosticError(executorDiags, constant.TFPluginDiagStateNotWhollyKnown)`（即 `State: nil, Private: nil, Identity: nil` + Error 诊断）。
      - `readValidatedDataSource`（真实 `ReadData`）：检出 `hadUnknown == true` 时返回 `State: nil` + `TFPluginDiagStateNotWhollyKnown` Error 诊断。
      - `refreshPriorState`（Pre-Refresh）：在调用 `resolveDriftOutcome` 前通过 `nullifyUnknowns(newState)` 检出 `hadUnknown == true` 时立即置 `next.validateFailed = true` 并追加 `TFPluginDiagStateNotWhollyKnown` Error 诊断，不覆盖 `next.currentState` 且直接中断后续 `Plan`/`Apply`。
  - **`stateEqual` 判异**：在 `stateEqual(a, b any)` 入口前置判断 `if isAnyUnknown(a) || isAnyUnknown(b) { return false }`（其中 `isAnyUnknown` 同时识别 `codec.Unknown` 与 `specialvalue.IsUnknown`）。
- **三方 HTTP 执行器（`http-plugin/executor.go`）与路由（`router/router.go`）**：
  - `router.Service.ReadData` 改为调用 `s.httpPlugin.ReadData(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, req)`。
  - `httpplugin.Service.ReadData` 检测到 `specialvalue.ContainsUnknown(req.Config)` 时走 `deferReadData`（先从 `schema.DataSourceSchemas[req.TypeName]` 取 `Block`；若 `schema.Capabilities.Validate` 为 `true` 先调 `cli.Validate`，不通过返回 `State: nil` + `Diagnostics`；通过或不支持 `Validate` 时直接 `ComposeProposedState(dsSchema.Block, nil, req.Config, nil)` 返回）。
  - 在 `prepareStateChange`（Pre-Refresh 响应）、`Execute`（`/apply` 响应）、`Plan`（`/plan` 响应）、`GetResult`、`Stop`、`Import`、`Refresh`、真实 `ReadData`、`List`（调用 `plugin.ValidateListResponse(data)`）全部补齐响应边界校验，违约时打 `logs.Errorf(..., kt.Rid)`（绝不打印明文 `properties`）并返回 `errf.Aborted`。

### Decision 4: `pkg/iacparser` 双阶段防注入、动态 `import.id`、无开关 `EvalResult` 与内置函数修复

- **阶段一保留键防注入（R-001）**：
  - 在 `pkg/iacparser/cty_conv.go`、`expander.go`、`block_decomposer.go`、`expr_eval.go` 接入保留键拦截：
    1. `expandRoot` 入口：通过 `checkNoReservedKey("vars", rootVars)` 递归检查外部 `rootVars` 任意层级的 map 键（含 `map[string]string`）均不为 `constant.IaCSpecialValueKey`。
    2. 静态求值与对象构造：在 `callStaticFunction`（`validateCtyNoReservedKey`）、`evalObjectItemKey`（覆盖字面量键与动态键）、`decomposeBodyAttributes`（属性名）、`decomposeNestedBlocks`（嵌套块名）、`ctyMapToHCLString` 以及 `ctyToGo` 出口拦截 `cty.Object`/`cty.Map` 中的 `"__hcm_special__"` 键。
    - 在 `ctyToGo` 出口拦截同时覆盖了阶段二 `PendingExprs` 通过字面量或 `jsondecode`/`zipmap`/`merge` 伪造保留键的场景（真正未知的 `cty.Value` 走 `!val.IsKnown()` 分支返回 `specialvalue.NewUnknown()`）。
- **阶段一 `import.id` 放开动态引用（`block_decomposer.go`，R-008）**：
  - 修改 `decomposeImportBlock`：
    - 当 `!idVal.isPending` 时：通过 `convertStaticImportID` 校验非 `null`、经 `convert.Convert(val, cty.String)` 按 Terraform 规则隐式转串（支持 `string`/`number`/`bool`）并校验非空白字符串，通过则 `config["import_id"] = importID`，否则返回错误。
    - 当 `idVal.isPending` 时：`pendingExprs = map[string]string{"import_id": idVal.exprStr}`，`config = map[string]any{}`，并将 `idVal.deps` 追加至 `deps` 后与 `depends_on` 一并 `dedupAndSortStrings`。
    - 由此产出的 `Block` 自动进入 `validateAndSortBlocks`，纳入拓扑排序与环路检测。
- **阶段二 `EvalBlock` 契约与 `unknown` 原生求值（R-005）**：
  - `types.go`：新增 `EvalResult{Config map[string]any, UnknownPaths []string}`；`EvalReq` 不增设 `AllowUnknown`。
  - `parser.go`：`EvalBlock(req *EvalReq) (*EvalResult, error)`：
    1. `req.Validate()` 校验非空；
    2. 调用 `specialvalue.ValidateSpecialValue` 校验 `req.Config` 与 `req.DependencyStates` 中每个节点 state（`allowUnknown=true`），拦截所有非法形态；
    3. 深拷贝 `req.Config` 为 `configCopy`；若 `len(req.PendingExprs) == 0`，直接返回 `&EvalResult{Config: configCopy, UnknownPaths: specialvalue.CollectUnknownPaths(configCopy)}, nil`；
    4. `buildDepStateEvalContext` 调用 `goToCty(depStates[blockID], true)`，将合法 `specialvalue.IsUnknown(m)` 映射为 `cty.DynamicVal`；
    5. `evalPendingExpr` 经 HCL2 原生求值后调用 `ctyToGo(ctyVal, true)`：
       - `!val.IsKnown()` → 返回 `specialvalue.NewUnknown(), nil`；
       - 未知长度集合（如含未知元素的 Set：`!val.Length().IsKnown()`）或未知 Map 键（`!kVal.IsKnown()`）→ 返回 `specialvalue.NewUnknown(), nil`；
       - `cty.Object` / `cty.Map` 含键 `constant.IaCSpecialValueKey` → 立即返回错误（拦截表达式伪造保留键）；
       - 其余类型递归转换（保留已知列表/Map 结构，仅将未知元素转为 `specialvalue.NewUnknown()`）；
    6. 回填 `configCopy` 后，调用 `specialvalue.CollectUnknownPaths(configCopy)` 递归收集所有 `unknown` 叶子路径（点分与下标格式，如 `security_group_ids[1]`、`tags.sg`、`disks[0].id`，字典序去重）写入 `EvalResult.UnknownPaths`。
- **内置函数修复（`functions.go`，R-005）**：
  - `makeLengthFunc()`：为 `value` 参数开启 `AllowUnknown: true`；`!val.IsKnown()` 返回 `cty.UnknownVal(cty.Number)`；`ty == cty.String` 调 `stdlib.StrlenFunc.Call`；`ty.IsSetType() && !val.IsWhollyKnown()` 或 `!val.Length().IsKnown()` 返回 `cty.UnknownVal(cty.Number)`；Tuple/List/Map/Object/已知 Set 直接返回 `cty.NumberIntVal(int64(val.LengthInt()))`。
  - `makeIndexFunc()`：为 `list` 和 `value` 参数开启 `AllowUnknown: true`；`!listVal.IsKnown()` 返回 `cty.UnknownVal(cty.Number)`；顺序遍历元素，遇 `!eq.IsKnown()` 立即提前返回 `cty.UnknownVal(cty.Number)`（前面已有精确命中时会先返回其确定下标，遇未知候选时无论后续是否匹配都必然无法确定首次下标），遇 `eq.True()` 返回当前下标；全部已知且未命中时返回 `"item not found in list"` 错误。
  - `makeTryFunc()`：为 `VarParam` 开启 `AllowUnknown: true`；`Type` 函数若 `len(args) == 0` 报错，否则返回 `args[0].Type(), nil`；`Impl` 直接返回 `args[0], nil`。
  - `makeCanFunc()`：为 `expression` 参数开启 `AllowUnknown: true`；`!args[0].IsKnown()` 返回 `cty.UnknownVal(cty.Bool)`，否则返回 `cty.True`。

### Decision 5: `task-server` 调度层适配与 `lifecycle` 原位未知处理

- **`PlanTaskResult.UnknownPaths` 保留与填充**：保留 `pkg/api/task-server/iac.go` 的 `PlanTaskResult.UnknownPaths []string` 字段，在 `planDataNode` 与 `buildResourcePlanTaskResult` 中通过 `specialvalue.CollectUnknownPaths(resp.State)` 填充，供外部消费者直接感知未知叶子路径；同时删除 `lifecycle.go` 中废弃的 `matchesUnknownPath`，`replace_triggered_by` 改为原位检测 `PlannedState`。
- **Apply 节点（`helpers.go` 的 `evalPendingExprsFromState`）**：
  - `apply.go` 的 `executeApplyOpNode` 统一复用 `helpers.go` 的 `evalPendingExprsFromState` 求值 `Block.Config` 与 `Block.ProviderConfig`；
  - `evalPendingExprsFromState` 在 `len(config) == 0 && len(pendingExprs) == 0` 时直接返回；否则仅当 `len(pendingExprs) > 0` 时拉取 `stateMgr.GetDependencyStates`，统一调用 `iacparser.NewParser().EvalBlock` 获取 `*EvalResult`；只要 `len(evalRes.UnknownPaths) > 0`，立即返回 `fmt.Errorf("apply config contains unknown values at paths: %s", strings.Join(evalRes.UnknownPaths, ", "))`，零北向调用。
- **Plan 节点（`plan.go` & `helpers.go`）**：
  - `loadPlanUpstreamIfNeeded` 同时检查 `len(PendingExprs) == 0 && len(ProviderPendingExprs) == 0 && !hasPlanReplaceTriggeredBy(param)`；
  - `evalPlanProviderConfig` 适配 `*EvalResult`，求值 `ProviderConfig`/`ProviderPendingExprs` 后若 `len(evalRes.UnknownPaths) > 0` 立即返回 `errf.InvalidParameter` 阻断 Plan（提示拆分为独立任务），零北向调用；
  - 删除 `trialEvalPlanPendingExprs`；改为 `evalPlanPendingExprs(config, pendingExprs, upstreamMap) (*iacparser.EvalResult, error)`：一次性调用 `EvalBlock`，任何错误直接由 `Run` 调用 `failPlanNode` 置 `failed` 返回；
  - `dispatchPlanNorthbound` 接收 `*iacparser.EvalResult`：
    - `BlockKindImport`：在 `planImportNode` 入口判断 `if len(evalRes.UnknownPaths) > 0` 立即返回 `errf.InvalidParameter`（零北向调用）；否则调 `helpers.go` 的 `extractImportID(evalRes.Config)`（经 `formatPrimitiveImportID` 按 Terraform 规则支持 `string`/`number`/`bool`/`json.Number` 转非空字符串，拒绝 `NaN`/`Inf` 与集合/对象）并调北向 `Import`；
    - `BlockKindData` / `BlockKindResource`：透传 `evalRes.Config` 走原有流程（`resource` 先走 `lifecycle` 再调北向 `Plan`），成功时以 `specialvalue.CollectUnknownPaths(resp.State)` 填充 `PlanTaskResult.UnknownPaths`。
- **`replace_triggered_by` 原位未知检测（`lifecycle.go`）**：
  - 新增 `lookupPathValueWithUnknown(root map[string]any, segs []string) (val any, exists bool, isUnknown bool, err error)`：
    - 沿 `segs` 下钻过程中，每一步遇到 `specialvalue.IsUnknown(cur)` 立即返回 `nil, true, true, nil`（**祖先未知命中**）；
    - 到达目标叶子值 `cur` 后，若 `specialvalue.IsUnknown(cur) || specialvalue.ContainsUnknown(cur)` 返回 `cur, true, true, nil`（**精确未知 / 子孙未知命中**）；
    - 否则返回 `cur, true, false, nil`。
  - `checkReplaceTriggerHit` 中，若 `isUnknown == true` 直接返回 `true, nil` 触发重建；否则与 `up.Prior.State` 对应路径比对。
- **`ignore_changes` 未知父容器保护（`lifecycle.go`）**：
  - 整块忽略（`len(segs) == 1`，如 `"tags"`）与 `"all"` 保持直接覆盖为旧值。
  - 多段路径（`len(segs) > 1`，如 `"tags.env"`）：在 `setPathValue` 与 `deletePathValue` 遍历中间段时，遇到 `specialvalue.IsUnknown(cur)` 或 `specialvalue.IsUnknown(next)` 直接返回 `nil` 跳过该子路径（不报错、不修改该 `{"__hcm_special__": "unknown"}` map）。
- **差异兜底比对（`helpers.go`）**：
  - `deepEqualJSON(a, b any) bool` 开头增加 `if specialvalue.ContainsUnknown(a) || specialvalue.ContainsUnknown(b) { return false }`，确保任意含 `unknown` 的状态比对均判 `HasDiff = true`。

### Decision 6: 编码规范、可维护性与安全约束

- 所有新增或修改的函数严格控制在 **≤ 80 行**，合理拆分子函数（如特殊值校验递归函数、TF 双向转换辅助函数、`evalPlanPendingExprs`、`lookupPathValueWithUnknown`）。
- 值与指针转换统一使用 `cvt.PtrToVal` / `cvt.ValToPtr`；优先复用 `pkg/tools/maps`（如 `maps.Keys`、`maps.DeepCopyMap`、`maps.DeepCopyAny`）；减少不必要的 `else` 分支（早返回风格）。
- 所有 `hc-service` 与 `task-server` 新增错误日志必须携带 `kt.Rid`，严禁打印插件实例明文 `Properties` 或 `Prior.Private`。

## Risks / Trade-offs

- **[Risk] `EvalBlock` 签名变更导致仓内跨 Wave 编译耦合** → **Mitigation**：Wave 2B（`pkg/iacparser`）与 Wave 3（`task-server`）在同一代码仓中，实施时应按 Wave 1 → Wave 2A/2B → Wave 3 顺序完成并在合入前确保全仓 `go build ./...` 与全部包单测通过；若分 PR 合入，Wave 2B PR 可先对 `task-server` 调用点做最小适配或与 Wave 3 合并交付。
- **[Risk] `composer.go` 新建/recompute 输出由 `nil` 变为 `unknown` 可能影响既有单测断言** → **Mitigation**：逐一审计 `cmd/hc-service/logics/iac-plugin/http-plugin/executor_test.go`、`tf-plugin/adaptor/tf_adaptor_test.go` 等既有测试，明确区分“故意变更预期的新建/`recompute`/TF 只读单测”并同步更新，同时保留对存量纯 `optional` 字段为 `nil` 的回归断言。
- **[Risk] `go-cty` 内置函数处理未知集合元素时容易触发 panic 或误判类型** → **Mitigation**：在 `functions.go` 显式配置 `AllowUnknown: true`，对 `!IsKnown()`、Set 含未知元素、Tuple/List 含未知元素、空列表 + 未知目标等所有边界编写全覆盖表驱动单测与 `-race` 并发测试。
- **[Risk] 递归校验/转换与 `specialvalue.CollectUnknownPaths` 在深层嵌套对象上的性能开销** → **Mitigation**：避免 JSON 反复序列化，采用纯内存单趟递归遍历与预分配 slice/map，通过 `BenchmarkSpecialValue`（< 1ms）与 `BenchmarkEvalBlock`（< 5ms）自动化验证。
- **[Risk] `ignore_changes` 在 Plan 阶段跳过未知父容器子路径后，预览阶段该子字段仍呈现整体 `unknown`** → **Mitigation**：这是预期语义权衡——父容器整体未知时无法在 Plan 期安全拆解写入子键，保留整体 `unknown` 避免污染协议标记，待 Apply 阶段上游落库父容器变为确定值后再由 `applyIgnoreChanges` 精确还原旧子字段。

## Migration Plan

1. **Wave 1（协议契约基线）**：先落地 `pkg/criteria/constant/iac.go`、`pkg/iac/specialvalue/special_value.go`、`pkg/api/core/plugin/iac_plugin.go`、`pkg/api/hc-service/iac-plugin/northbound.go`、`pkg/thirdparty/api-gateway/plugin/types.go` 及配套单测与基准测试，冻结协议工具与校验契约。
2. **Wave 2A & 2B（并行推进）**：
   - Wave 2A：落地 `hc-service` 的 `plugin/schema/validate.go`、`plugin/instance/properties.go`、`iac-plugin/composer.go`、`router/router.go`、`tf-plugin/adaptor/{convert.go,tf_adaptor.go}`、`http-plugin/executor.go` 及单测/基准测试（同步更新受 TF 只读 `State: nil`、`ValidateCtyType` 签名与 `composer` 新建/`recompute` 影响的既有单测）。
   - Wave 2B：落地 `pkg/iacparser` 一阶段保留键拦截、动态 `import.id` 放开、二阶段 `EvalResult` 原生求值与 `functions.go` 修复，及单测/基准/50 协程并发测试。
3. **Wave 3（调度层收口）**：落地 `cmd/task-server/logics/action/iac/{plan.go,lifecycle.go,helpers.go}` 适配（含 `PlanTaskResult.UnknownPaths` 填充、`provider_config` 阻断、`evalPendingExprsFromState` 与 `extractImportID`）及单测。
4. **全量验证**：运行 `go build ./...`、全模块 `-race` 单测及性能基准测试；无需数据库 DDL 变更、无需配置文件变更、无需回滚数据迁移（直接按版本回滚二进制即可）。

## Open Questions

无（需求两轮澄清中的 6 项核心问题 Q-001 ~ Q-006 已全部拍板定稿，无遗留未决问题）。

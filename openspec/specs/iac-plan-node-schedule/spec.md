# iac-plan-node-schedule Specification

## Purpose
定义 `task-server` 中 `ActionIaCPlanNode`（`iac_plan_node`）的调度与试算规范，涵盖放弃 `ShareData` 的 `async_flow_task` 分批上游产物读取、逐字段 `EvalBlock` 试算、孤儿/`data`/`import`/`resource` 全节点北向分发、`PlanTaskResult` 组装与渐进兼容占位，以及 Plan 阶段严格只读不写 `iac_state` 约束。
## Requirements
### Requirement: Plan Upstream Artifact Loading without ShareData and Per-Field Trial Evaluation
`ActionIaCPlanNode` SHALL 放弃 `ShareData`（全程 `ShareData` 读写调用次数为 `0`），按 `(kt, flow_id, param.DependOn)` 从 `async_flow_task` 加载上游产物并调用 `pkg/iacparser.EvalBlock` 执行**一次性全量严格求值**（废弃逐字段试算与报错跳过兜底，规则 R-006）：
- 当 `len(param.DependOn) == 0`，或同时满足 `len(param.Block.PendingExprs) == 0`、`len(param.Block.ProviderPendingExprs) == 0` 且未配置存量 `resource` 的 `replace_triggered_by` 时，MUST 跳过 `async_flow_task` 查询直接返回空上游映射；
- `loadUpstreamPlans` MUST 对 `dependOnActionIDs` 去空去重后按 `core.DefaultMaxPageLimit` 分批（`slice.Split`），携带 `kt` 调用 `actcli.GetDaoSet().AsyncFlowTask().List`（条件 `flow_id = ? AND action_id IN (chunk)`，由 DAO 层经 `kt.TenantID` 自动注入多租户隔离）；反序列化每行 `Result`（`PlanTaskResult`）与 `Params`（`PlanNodeTaskParam.Prior`），优先以 `Result.BlockID`（为空时退回 `Param.BlockID`）为键构建 `map[string]*UpstreamPlanInfo`；
- Plan 阶段 `provider_config` 求值（`evalPlanProviderConfig`）：对非空的 `Block.ProviderConfig` / `Block.ProviderPendingExprs` 调用 `EvalBlock`；若求值报错或 `len(evalRes.UnknownPaths) > 0`，MUST 立即返回 `errf.InvalidParameter`（提示拆分独立任务）并调用 `failPlanNode` 置 `failed`，北向插件调用次数 MUST 为 `0`；
- Plan 阶段表达式求值（`evalPlanPendingExprs`）MUST 一次性将完整 `param.Block.Config`、`param.Block.PendingExprs` 与由 `upstreamMap` 非空 `PlannedState` 组装的 `DependencyStates` 传入 `iacparser.NewParser().EvalBlock` 获取 `*iacparser.EvalResult`：
  - 上游未决属性以原位 `{"__hcm_special__": "unknown"}` 传入由 `EvalBlock` 原生求值传播；
  - 一旦 `EvalBlock` 返回错误（真实表达式语法、缺失属性、禁用函数或非法标记错误），MUST 立即终止并调用 `failPlanNode` 将 `task_detail` 置为 `failed`，严禁跳过或吞错，北向插件调用次数 MUST 为 `0`。

#### Scenario: Full-batch Plan evaluation propagates unknown cleanly and immediately fails on real expression errors (AC-015, AC-017)
- **WHEN** ① 上游 `SG` 产出 `PlannedState = {"id": {"__hcm_special__": "unknown"}, "name": "web-sg"}`，下游 `CVM` 的 `PendingExprs` 含 `"instance_name": "\"cvm-${sg.id}\""` 与 `"desc": "sg.name"`；② 下游节点 `PendingExprs` 引用不存在属性 `sg.non_existent` 或存在语法错误
- **THEN** ① 全程不读写 `ShareData`，一次性 `EvalBlock` 返回 `Config` 含原位 `unknown` 且 `UnknownPaths = ["instance_name"]`，顺利进入后续调度；② 一次性 `EvalBlock` 立即报错，`ActionIaCPlanNode` 置 `task_detail = failed` 且北向调用次数为 `0`

### Requirement: ActionIaCPlanNode Registration, Node-Type Northbound Routing, and Read-Only State Guarantee
`ActionIaCPlanNode`（`action_name = "iac_plan_node"`）SHALL 作为零字段结构体注册于 `cmd/task-server/logics/action/init.go`，实现 `action.Action` 与 `action.ParameterAction`，并按节点类型与 `len(evalRes.UnknownPaths) > 0` 精确分流（规则 R-006 / R-008）：
- 执行前 MUST 校验参数类型非空、`kt.TenantID` 非空及 `param.Validate()`；若 `param.Validate()` 失败且 `param.TaskDetailID` 非空，尝试调用 `failPlanNode` 更新 `task_detail = failed` 后返回错误（北向调用次数为 `0`）；
- 校验通过后调用 `actionflow.BatchUpdateTaskDetailState` 将 `task_detail` 置为 `running`；
- 按节点类型精确分发 `actcli.GetHCService().IaCPlugin` 北向接口：
  - 孤儿节点（`param.Block == nil`）：不查上游、不调北向接口，直接产出 `PlanTaskResult{BlockID: param.BlockID, Status: enumor.PlanTaskStatusSucceeded}`（`PlannedState == nil`、`HasDiff == nil`），更新 `task_detail = success` 并返回；
  - `kind == "import"`：当 `len(evalRes.UnknownPaths) > 0`（如动态 `import.id` 引用新建/重建资源产出 `unknown`）时 MUST 立即返回错误（错误信息指明未知路径 `evalRes.UnknownPaths`）并置 `task_detail = failed`，北向 `Import` 调用次数 MUST 为 `0`；当 `len(evalRes.UnknownPaths) == 0` 时经 `extractImportID` 按 Terraform 隐式转串规则将 `evalRes.Config["import_id"]`（支持 `string`/`number`/`bool`）转为非空白字符串，合法则正常调用北向 `Import` 返回 `PlanTaskStatusSucceeded`，非法（如 `null`/空串/列表/对象）则零调用报错；
  - `kind == "data"`：无论 `evalRes.UnknownPaths` 是否为空，均携带 `evalRes.Config` 调用北向 `ReadData`（由 `hc-service` 自动处理延迟读取或真实读取）；
  - `kind == "resource"`：无论 `evalRes.UnknownPaths` 是否为空，均先执行 `evalReplaceTriggeredBy`（仅存量资源生效），未命中时再执行 `applyIgnoreChanges`，随后携带最终 `Config` 调用北向 `Plan`（新建或命中 `replace_triggered_by` 时 `PriorState`/`PriorPrivate`/`PriorIdentity`/`Recompute` 全为 `nil`，否则透传存量状态与 `Recompute`）；
- 若北向调用返回错误，或响应 `diagnostics` 包含 `EffectiveSeverity() == tfjson.DiagnosticSeverityError` 项（此时返回 `PlanTaskResult{BlockID, Status: enumor.PlanTaskStatusFailed, Diagnostics}`），MUST 调用 `failPlanNode`（汇总诊断并脱敏 `Prior.Private`）将 `task_detail` 置为 `failed` 并返回错误；
- 任何 Plan 节点全程 MUST 严格只读，不持有也不调用 `iacstate.StateManager` 写入 `iac_state`。

#### Scenario: Route orphan, data (with unknown), dynamic import (known vs unknown), and resource (with unknown) Plan nodes (AC-015, AC-022, AC-023)
- **WHEN** 分别执行 ① `block == nil` 孤儿节点；② 含 `unknown` 的 `kind == "data"` 节点；③ 动态 `import` 节点（上游 `data` 已知 `"vpc-999"` vs 上游 `resource` 未知 `unknown` vs 空字符串/非字符串）；④ 含 `unknown` 的 `kind == "resource"` 节点
- **THEN** ① 零北向调用返回 `Succeeded`；② 携带含 `unknown` 的 `Config` 调用北向 `ReadData`；③ 已知 `"vpc-999"` 调用北向 `Import` 返回 `Succeeded`，未知 `unknown` 或非法 `import_id` 立即失败且零次调用北向 `Import`；④ 联动 `lifecycle` 后携带原位 `unknown` 调用北向 `Plan`，且全程零写 `iac_state`

### Requirement: PlanTaskResult Assembly and Progressive Compatibility Placeholders
`ActionIaCPlanNode` SHALL 组装符合契约的 `PlanTaskResult` 并在差异兜底判定中识别 `unknown` 标记：
- `data` 节点成功时，`planDataNode` 输出 `BlockID`、`Status: enumor.PlanTaskStatusSucceeded`、`PlannedState: resp.State`、`UnknownPaths: specialvalue.CollectUnknownPaths(resp.State)` 与 `Diagnostics: resp.Diagnostics`；
- 非孤儿 `resource` 节点成功时，`buildResourcePlanTaskResult` 输出 `BlockID`、`Status: enumor.PlanTaskStatusSucceeded`、`PlannedState: resp.State`（原位保留 `unknown`）、`UnknownPaths: specialvalue.CollectUnknownPaths(resp.State)`、`HasDiff`、`ReplacePaths: resp.ReplacePaths`、`TriggeredBy` 与 `Diagnostics: resp.Diagnostics`；
- `HasDiff`（`*bool`）由 `resolveResourceHasDiff` 计算：`param.Prior == nil`、`len(resp.ReplacePaths) > 0` 或 `len(triggeredBy) > 0` 时返回 `cvt.ValToPtr(true)`，否则调用 `deepEqualJSON(param.Prior.State, resp.State)` 返回 `cvt.ValToPtr(!equal)`；
- `deepEqualJSON(a, b any) bool` 遇到任一侧包含合法 `unknown` 标记（`specialvalue.ContainsUnknown(a) || specialvalue.ContainsUnknown(b)`）时 MUST 一律返回 `false`（从而确保 `HasDiff = true`），其余情况继续执行规范化 JSON 比对；
- 孤儿、`data` 与 `import` 节点 `HasDiff` 保持 `nil`；
- 成功完成时将 `PlanTaskResult` 写入 `async_flow_task.result` 并调用 `actionflow.BatchUpdateTaskDetailResultState` 将 `task_detail` 置为 `success`。

#### Scenario: Treat any unknown value as diff in deepEqualJSON and resolveResourceHasDiff (AC-015)
- **WHEN** 存量 `resource` 的 `PlannedState` 中任意字段为 `{"__hcm_special__": "unknown"}`（即使与另一侧同样含 `unknown` 比较），以及其余普通相等/变更/替换场景调用 `deepEqualJSON` 与 `resolveResourceHasDiff`
- **THEN** 含 `unknown` 时 `deepEqualJSON` 返回 `false` 且 `*HasDiff == true`；不含 `unknown` 且语义相等时 `*HasDiff == false`


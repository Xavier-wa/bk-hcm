## MODIFIED Requirements

### Requirement: Shared IaC Node DTO Contracts and Minimal Defensive Validation
`pkg/api/task-server/iac.go` SHALL 定义跨服务共享的 `PlanNodeTaskParam`、`PlanTaskResult`、`ApplyNodeTaskParam` 与 `ApplyTaskResult` 结构（历史状态字段直接复用 `*iacstate.StateObject`），并满足以下序列化与最小防呆校验规则（不重复校验 `hc-service` 北向已有规则）：
- `PlanTaskResult.Status` MUST 使用 `enumor.PlanTaskStatus` 类型；`PlanTaskResult.PlannedState` 直接保留原位 `{"__hcm_special__": "unknown"}` 标记对象；`PlanTaskResult.UnknownPaths`（`[]string`，`json:"unknown_paths,omitempty"`）保留并通过 `specialvalue.CollectUnknownPaths(PlannedState)` 汇总点分与下标格式的未知叶子路径（无未知路径时省略序列化）；`PlanTaskResult.HasDiff` MUST 为 `*bool`（`json:"has_diff,omitempty"`）：孤儿/`data`/`import` 节点为 `nil` 时序列化省略，非孤儿 `resource` 节点为非空指针时显式输出 `true` 或 `false`；
- `ApplyNodeTaskParam` MUST 使用 `RepositoryID string`（`json:"repository_id"`）作为仓库级状态隔离键；
- `ApplyTaskResult` MUST 仅包含 `ApplyID string`（`json:"apply_id,omitempty"`），终态清空（零值结构体）时序列化为 `{}`；
- `PlanNodeTaskParam.Validate()` MUST 校验：接收体非 `nil`、`block_id` 非空、`kind.Validate()` 合法、`task_detail_id` 非空；允许 `block == nil`（孤儿节点）；
- `ApplyNodeTaskParam.Validate()` MUST 校验：接收体非 `nil`、`block_id` 非空、`kind.Validate()` 合法、`op.Validate()` 合法、`repository_id` 非空、`task_detail_id` 非空；`op == "apply"` 时 `block` 必填，且当 `deposed_key != ""` 时 `prior` 必须为 `nil`（CBD 先建后删防呆）；`op == "destroy"` 时 `prior` 必填；`op == "forget"` 允许 `block`/`prior` 为空；
- 所有非法入参 MUST 返回错误码 `errf.InvalidParameter` 及明确字段级原因。

#### Scenario: Accept valid Plan and Apply parameters and reject invalid combinations
- **WHEN** 对合法入参（存量/孤儿/`data`/`import` Plan 参数，以及 `apply` 新建/CBD、`destroy`、`forget` Apply 参数）和各类非法入参（`nil` 参数、缺失 `block_id`/`task_detail_id`/`repository_id`、非法 `kind`/`op`、`apply` 缺失 `block`、CBD `apply` 且 `prior != nil`、`destroy` 缺失 `prior`）执行 `Validate()`
- **THEN** 全部合法入参返回 `nil`，全部非法入参 100% 返回 `errf.InvalidParameter` 且错误信息指明具体非法字段

#### Scenario: Serialize PlanTaskResult (with inline unknown and UnknownPaths) and ApplyTaskResult JSON contracts
- **WHEN** 分别序列化 `PlanTaskResult`（① 无未知路径且 `HasDiff == nil`；② `PlannedState` 含原位 `{"__hcm_special__": "unknown"}`、`UnknownPaths: ["id"]` 与 `HasDiff == cvt.ValToPtr(false)`）和 `ApplyTaskResult`（含 `ApplyID` 的挂起态与零值终态）并反序列化还原
- **THEN** ① 省略 `"has_diff"` 与 `"unknown_paths"`；② 序列化结果保留原位 `unknown` 标记、输出 `"unknown_paths":["id"]` 与 `"has_diff":false` 且反序列化准确还原；`ApplyTaskResult{}` 序列化为 `{}`，挂起态 `ApplyID` 准确还原

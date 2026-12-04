# iac-special-lifecycle-processing Specification

## Purpose
定义 IaC Plan 与 Apply 节点中特殊 `lifecycle` 处理规范，涵盖存量资源 `ignore_changes` 原值还原（`applyIgnoreChanges`）、Plan 阶段 `replace_triggered_by` 前置替换判定（`evalReplaceTriggeredBy`）、新建资源豁免以及双配置共存时的优先级规则。
## Requirements
### Requirement: IgnoreChanges Prior Value Restoration for Existing Resources
`applyIgnoreChanges(prior *iacstate.StateObject, lifecycle *iacparser.Lifecycle, evalConfig map[string]any) (map[string]any, error)` SHALL 为 Plan 与 Apply 阶段的存量 `resource` 节点执行 `ignore_changes` 原值还原，并安全保护整体为 `unknown` 的父容器（规则 R-006）：
- 执行前 MUST 通过 `maps.DeepCopyMap` 对 `evalConfig` 深拷贝，严禁原地修改调用方入参 `evalConfig` 或 `prior.State`；
- 当 `prior == nil`（新建资源）或 `lifecycle == nil` 或 `len(lifecycle.IgnoreChanges) == 0` 时，直接返回 `evalConfig` 深拷贝不做修改（新建节点豁免）；
- 支持三类路径规则还原为 `prior.State` 中对应路径的深拷贝原值（`maps.DeepCopyAny`）：
  - `constant.IaCIgnoreChangesAll`（`"all"`）：直接返回 `maps.DeepCopyMap(prior.State)`（即使 `evalConfig` 含 `unknown` 也照常整份还原旧值）；
  - 精确路径（如 `"description"`、`"tags.owner"`、`"disks.0.size"`）：按点分路径还原为 `prior.State` 对应原值（中间缺失的 map 层级自动补建）；
  - 前缀路径（如 `"tags"`）：将 `evalConfig` 中该路径整棵子树还原为 `prior.State` 对应子树（即使 `evalConfig["tags"]` 整体为 `unknown` 也照常以旧值覆盖）；
- **未知父容器下钻保护**：当向多段路径（`len(segs) > 1`）下钻写回（`setPathValue`）或删除缺失键（`deletePathValue`）时，若在任意**中间父容器段**遇到 `specialvalue.IsUnknown(cur)`（例如 `tags` 在 `evalConfig` 中整体为 `{"__hcm_special__": "unknown"}` 而配置了 `ignore_changes = ["tags.env"]`），系统 MUST 跳过该子路径且不报错、绝不向 `{"__hcm_special__": "unknown"}` 标记对象内写入或删除任何键，原样保留父容器的 `unknown` 标记（留待 Apply 阶段父容器确定后再执行精确还原）；
- 零值保真：当 `prior.State` 中对应路径存在且其值为显式 `nil`、`""`、`false` 或 `0` 时，MUST 准确还原该零值，不得误判为路径不存在；
- 缺失键安全处理：当指定路径在 `prior.State` 中不存在时，MUST 安全删除 `evalConfig` 中对应的新增 map 键（遇到 slice 路径校验下标合法性且不改变切片长度，中间路径不存在或中间父容器为 `unknown` 时直接跳过），严禁 panic；
- 路径含空段/首尾空白段（如 `".tags"`、`"tags..owner"`）或遍历遇到非容器且非 `unknown` 的类型时，MUST 返回明确错误。

#### Scenario: Skip sub-path safely when parent container is wholly unknown while restoring whole block or "all" (AC-016)
- **WHEN** 存量资源 `Prior.State` 含 `tags: {"env": "prod", "owner": "alice"}`，而求值后 `evalConfig["tags"]` 整体为 `{"__hcm_special__": "unknown"}`，分别配置 ① `ignore_changes = ["tags.env"]`（旧值存在）与 `["tags.extra"]`（旧值不存在）；② `ignore_changes = ["tags"]`；③ `ignore_changes = ["all"]` 调用 `applyIgnoreChanges`
- **THEN** ① 均跳过子路径不报错，结果 `planConfig["tags"]` 保持合法精确对象 `{"__hcm_special__": "unknown"}`（未被污染写入 `"env"`）；② 与 ③ 均照常还原 `Prior.State` 中的旧值

#### Scenario: Restore exact path, prefix path, "all", and zero values without mutating inputs
- **WHEN** 存量资源 `Prior.State` 含 `description: ""`、`count: 0`、`enabled: false`、`nullable: nil`、`tags: {"owner": "alice", "env": "prod"}` 与 `disks: [{"size": 50}]`，分别配置精确路径、前缀路径 `"tags"` 与 `"all"` 调用 `applyIgnoreChanges`
- **THEN** 返回的新配置准确还原全部指定字段及显式零值（含存在且为 `nil` 的键），且原始入参 `evalConfig` 与 `Prior.State` 未被原地修改

#### Scenario: Exempt new resources, safely remove missing keys, and reject malformed paths
- **WHEN** ① `prior == nil` 新建资源配置 `ignore_changes`；② 存量资源配置 `ignore_changes = ["tags.nonexistent", "missing_top.sub"]` 且 `Prior.State` 不含对应键；③ 配置非法路径（`"tags..owner"`、`".tags"`）或 `Prior.State` 中间段为标量
- **THEN** ① 原样返回新建配置深拷贝；② 安全删除 `evalConfig` 中新增的 `tags.nonexistent` 且无 panic；③ 返回明确错误

### Requirement: ReplaceTriggeredBy Pre-Plan Evaluation and Coexistence Precedence
`evalReplaceTriggeredBy(prior *iacstate.StateObject, lifecycle *iacparser.Lifecycle, upstreamMap map[string]*UpstreamPlanInfo) ([]string, error)` SHALL 为 Plan 阶段的存量 `resource` 节点执行 `replace_triggered_by` 前置替换判定，直接原位递归检测上游 `PlannedState` 中的 `unknown`（不再依赖 `matchesUnknownPath` / `PlanTaskResult.UnknownPaths`，规则 R-006）：
- 当 `prior == nil`（新建资源）或 `lifecycle == nil` 或 `len(lifecycle.ReplaceTriggeredBy) == 0` 时，直接返回 `nil, nil`（新建节点豁免）；
- 对每条目标引用 MUST 复用 `iacparser.ParseAddress(rawRef)` 解析出上游资源 `BlockID` 与扁平化属性步骤 `AttrSteps`（支持跨模块、`[0]` 整数下标与 `["key"]` 字符串下标）；解析失败立即返回错误；
- 若 `parsed.BlockID` 未出现在 `upstreamMap` 中（或上游 `Result == nil`），MUST 立即返回明确的上游依赖缺失错误；
- **整实例目标 `A`（`len(AttrSteps) == 0`）** 满足以下任一条件即命中触发：① `A.Prior == nil`（新建）；② `len(A.Result.ReplacePaths) > 0` 或 `len(A.Result.TriggeredBy) > 0`（替换或级联替换）；③ `A.Result.HasDiff != nil && cvt.PtrToVal(A.Result.HasDiff)`；
- **属性目标 `A.attr`（`len(AttrSteps) > 0`）** 满足以下任一条件即命中触发：
  1. `A.Prior == nil`、`len(A.Result.ReplacePaths) > 0` 或 `len(A.Result.TriggeredBy) > 0`；
  2. **原位 `unknown` 命中**：沿 `AttrSteps` 在 `A.Result.PlannedState` 中下钻时，支持三种命中——① **祖先未知**（下钻途中任一中间节点满足 `specialvalue.IsUnknown(cur)`，如监控 `sg.tags.env` 而 `sg.tags` 整体未知）；② **精确未知**（目标路径值满足 `specialvalue.IsUnknown(plannedVal)`，如监控 `sg.id` 而 `sg.id` 未知）；③ **子孙未知**（目标路径对应容器满足 `specialvalue.ContainsUnknown(plannedVal)`，如监控 `sg.ingress` 而 `sg.ingress.0.port` 未知）；任一命中即直接触发重建（无需继续向未知祖先下钻报错）；
  3. 当 `PlannedState` 路径不含 `unknown` 时，按 `AttrSteps` 分别从 `A.Result.PlannedState` 与 `A.Prior.State` 提取值，存在性不同或经 `deepEqualJSON` 比对不相等；若双方均不存在、或均为 `null`（非 `unknown`）、或数字类型不同但语义相等（如 `int64(80)` vs `float64(80)`）则不误触发；
- 返回去重且保持原声明顺序的 `triggeredBy []string`；
- **共存优先级规则**：在 `planResourceNode` 中，当存量 `resource` 节点同时配置 `replace_triggered_by` 与 `ignore_changes` 且命中替换触发（`len(triggeredBy) > 0`）时，MUST 跳过 `applyIgnoreChanges`，调用 `buildResourcePlanReq` 按新建态构造北向 `/plan` 请求（`PriorState`/`PriorPrivate`/`PriorIdentity`/`Recompute` 全为 `nil`），并将命中列表写入 `PlanTaskResult.TriggeredBy`。

#### Scenario: Trigger replace on exact, ancestor, and descendant unknown in upstream PlannedState (AC-015, AC-016)
- **WHEN** 存量资源 `evalReplaceTriggeredBy` 分别监控 ① 精确未知 `sg.id`（`PlannedState["id"] = unknown`）；② 祖先未知 `sg.tags.env`（`PlannedState["tags"] = unknown`）；③ 子孙未知 `sg.ingress`（`PlannedState["ingress"] = [{"port": unknown}]`）；④ 双 `null` 非 `unknown` 与数字标准化相等场景
- **THEN** ①②③ 全部准确触发重建并返回去重保序的命中引用列表；④ 返回空切片不误触发

#### Scenario: Prioritize create-mode Plan when replace_triggered_by and ignore_changes coexist
- **WHEN** 存量 `resource` 节点同时配置 `ignore_changes` 与 `replace_triggered_by` 且命中替换触发
- **THEN** `planResourceNode` 跳过 `applyIgnoreChanges`，北向 `/plan` 请求中 `PriorState`/`PriorPrivate`/`PriorIdentity`/`Recompute` 全为 `nil`（保留新期望配置），且 `PlanTaskResult.TriggeredBy` 记录命中引用列表


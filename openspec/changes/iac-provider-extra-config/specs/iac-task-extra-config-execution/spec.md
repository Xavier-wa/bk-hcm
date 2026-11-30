## ADDED Requirements

### Requirement: StateObject 与 ObjectRecord 持久化已求值 ProviderConfig
系统 SHALL 在 `pkg/iacstate.StateObject` 与 `iac-server` 编排/任务层 `ObjectRecord` 的 JSON 模型中新增可选字段 `ProviderConfig map[string]any`（JSON Tag `json:"provider_config,omitempty"`），且不修改 `iac_state` MySQL 表结构及 `StateManager` 现有接口签名：
- `StateObject.ProviderConfig` MUST 仅保存已求值的确定 Provider 参数事实，严禁存入任何未求值表达式；
- 存量历史记录缺少 `provider_config` 字段时，反序列化及后续使用 MUST 等价视为 `{}`（空配置），保持 100% 向后兼容。

#### Scenario: 反序列化存量 StateObject 与含 ProviderConfig 的新记录
- **GIVEN** `iac_state.current` JSON 存在两类记录：① 存量记录无 `provider_config` 字段；② 新记录含 `"provider_config": {"region": "ap-guangzhou"}`
- **WHEN** 通过 `pkg/iacstate` 与 `iac-server` 读取并反序列化为 `StateObject` / `ObjectRecord`
- **THEN** ① 存量记录正常读取且 `ProviderConfig` 为 `nil`（调用北向时视为无额外覆盖）；② 新记录准确还原 `ProviderConfig["region"] == "ap-guangzhou"`

### Requirement: iac-server DAG 编排零改动与依赖边自动生效
`iac-server` 的 Plan 图与 Apply 4-Pass 编排算法 SHALL 保持零逻辑改动，依托阶段二 `iacparser` 已并入 `Block.DependsOn` 的 `provider` 上游依赖自动生效：
- Plan 图正向连边与 `create_before_destroy` 向上传播自动覆盖 `provider` 依赖边；
- Apply 图 4-Pass（Pass 1 正向连边、Pass 2 逆序销毁清理、Pass 4 剪除冗余直连边）自动生效；
- `provider` 依赖边仅约束执行拓扑先后顺序，MUST NOT 因上游节点删除或重建而连坐误删或误重建下游资源；
- `PlanNode` 与 `ApplyNode` 沿用透传完整 `*Block` 与 `*ObjectRecord`（含 `Prior.ProviderConfig`）。

#### Scenario: 动态 provider 依赖在 Plan 图与 Apply 4-Pass 图自动连边与逆序销毁
- **GIVEN** `data.bkcmdb_biz.target` 被 `provider "tencentcloud" (alias = "biz")` 引用，`tencentcloud_vpc.main` 与 `tencentcloud_subnet.app` 均绑定该 `provider` 且 `subnet` 引用 `vpc.id`
- **WHEN** `iac-server` 基于 `ParseResult.Blocks` 构建 Plan DAG 与 Apply DAG
- **THEN** Plan 图与 Apply 创建图自动保证 `data` 先于 `vpc` 与 `subnet` 执行（且 Pass 4 自动剪除冗余直连边 `data -> subnet`）；全量销毁时 Apply Pass 2 自动逆序保证 `subnet#destroy -> vpc#destroy -> data#forget`

### Requirement: task-server ActionIaCPlanNode 求值、Unknown 硬阻断与北向透传
`task-server` 的 `ActionIaCPlanNode` SHALL 在调度单个 Plan 节点时复用上游已在 `PlannedState` 中直接标记 `unknown` 的 `depStates`，调用外部升级后的 `EvalBlock`（TODO 外部依赖，无需传 `DependencyUnknownPaths`）并消费其 `*EvalResult{Config, UnknownPaths}` 完成 `provider_pending_exprs` 求值与硬阻断、以及北向 `provider_config` 透传，且 Plan 阶段绝不写 `iac_state`：
- 按 `param.DependOn` 查询上游 `async_flow_task.result`（`PlanTaskResult`）组装 `depStates`（取自 `res.PlannedState`，其中 `unknown` 字段已由上游直接标记，无需额外维护 `depUnknownPaths`）；
- 若 `Block.ProviderPendingExprs` 为空，直接取 `evalProviderConfig = Block.ProviderConfig`；若 `Block.ProviderPendingExprs` 非空，SHALL 调用 `EvalBlock(&EvalReq{Config: Block.ProviderConfig, PendingExprs: Block.ProviderPendingExprs, DependencyStates: depStates})`：
  - 只要返回的 `*EvalResult` 满足 `len(res.UnknownPaths) > 0` 或求值报错，MUST 立即阻断 Plan、不调用任何北向接口，并返回明确提示要求用户拆分为两段任务先后执行；
  - 求值通过且 `len(res.UnknownPaths) == 0` 时，取 `evalProviderConfig = res.Config`；
- 校验通过后，调用北向 `POST /iac_plugins/plan`、`POST /iac_plugins/read_data`、`POST /iac_plugins/import` 时 SHALL 透传 `ProviderConfig: evalProviderConfig`（孤儿节点仍不调北向）。

#### Scenario: Plan 节点 provider_pending_exprs 命中上游 DependencyStates 中的 unknown 时硬阻断
- **GIVEN** 上游 `tke_cluster.main` 的 `PlanTaskResult.PlannedState` 中 `endpoint` 已直接标记为 `unknown`，下游资源绑定的 `provider` 含 `ProviderPendingExprs: {"host": "coalesce(tke_cluster.main.endpoint, \"def\")"}`
- **WHEN** `ActionIaCPlanNode` 将 `depStates` 传入 `EvalBlock` 求值 `provider_pending_exprs` 且 `EvalBlock` 返回 `UnknownPaths = ["host"]`
- **THEN** `ActionIaCPlanNode` 立即返回错误阻断 Plan 并提示拆分为两段任务先后执行，北向调用次数为 0 且不写 `iac_state`

#### Scenario: Plan 节点 provider_pending_exprs 求值为确定值（含真 Null）时透传北向接口
- **GIVEN** 上游 `data.bkcmdb_biz.target` 的 `PlanTaskResult.PlannedState` 为 `{"region": "ap-shanghai", "custom_domain": nil}`（无 `unknown` 标记）
- **WHEN** `ActionIaCPlanNode` 调用 `EvalBlock` 求值下游资源 `tencentcloud_vpc.main` 的 `provider_pending_exprs` 且返回 `UnknownPaths` 为空
- **THEN** `ActionIaCPlanNode` 调用北向 `POST /iac_plugins/plan` 时携带 `provider_config = res.Config`

### Requirement: task-server ActionIaCApplyNode 分类求值、北向透传与 State 落库
`task-server` 的 `ActionIaCApplyNode` SHALL 按节点操作类型（`Op`）执行差异化的 `provider_config` 获取、北向透传与 State 落库策略：
- **`Op == "apply"`（新建 / 更新 / `data` / `import`）**：
  - 无 `Block.ProviderPendingExprs` 时直接取 `Block.ProviderConfig`；
  - 含 `Block.ProviderPendingExprs` 时，按 `Block.DependsOn` 调用 `stateMgr.GetDependencyStates` 读取上游 `iac_state.current.state`，调用 `EvalBlock(&EvalReq{Config: Block.ProviderConfig, PendingExprs: Block.ProviderPendingExprs, DependencyStates: depStates})` 全量求值算出确定 `evalProviderConfig`（求值失败或含未决即终止，不调北向）；
  - 调用北向 `POST /iac_plugins/execute`、`/read_data`、`/import`（以及三方异步轮询 `/result` 与终止 `/stop`）时 SHALL 透传 `ProviderConfig: evalProviderConfig`；
  - 执行成功，或执行失败但返回非空半成品 `state != nil` 调用 `UpsertAppliedState` 时，SHALL 将该确定的 `evalProviderConfig` 写入 `StateObject.ProviderConfig`；
- **`Op == "destroy"`（孤儿删除 / 重建删除 / 清理历史 `deposed`）**：
  - MUST NOT 调用 `EvalBlock`，直接取 `param.Prior.ProviderConfig`（由 `iac-server` 建 Apply 图时从 `iac_state.current` 或 `iac_state.deposed[oldKey]` 装填，缺失视为 `{}`）透传给北向 `POST /iac_plugins/execute`（`config = nil`）（以及三方异步 `/result` 与 `/stop`）；
  - 删除成功后沿用原有 `RemoveDestroyedState`；
- **`Op == "forget"`（孤儿 `data`）**：不调北向，沿用原有 `RemoveDestroyedState`，零改动。

#### Scenario: Apply 正常节点求值动态 provider 并落库 StateObject.ProviderConfig
- **GIVEN** `ActionIaCApplyNode` 收到 `Op == "apply"` 的 `tencentcloud_vpc.main` 节点，其 `Block.ProviderPendingExprs` 引用 `data.bkcmdb_biz.target.region`，且上游 `iac_state.current.state` 中 `region == "ap-nanjing"`
- **WHEN** `ActionIaCApplyNode` 执行该节点
- **THEN** 节点通过 `stateMgr.GetDependencyStates` 读取上游状态并调用 `EvalBlock` 算出 `evalProviderConfig = {"region": "ap-nanjing"}`，透传至北向 `POST /iac_plugins/execute`（及异步 `/result`），执行成功（或失败但返回非空半成品 `state`）后调用 `UpsertAppliedState` 将 `ProviderConfig: {"region": "ap-nanjing"}` 持久化至 `iac_state`

#### Scenario: Apply 删除节点不求值直接透传 Prior.ProviderConfig 保持自包含
- **GIVEN** `ActionIaCApplyNode` 收到 `Op == "destroy"` 的孤儿资源或 `deposed` 清理节点，`param.Prior.ProviderConfig` 为 `{"region": "ap-guangzhou"}`（即使 HCL 中已无对应 `provider` 块或上游节点已被清理）
- **WHEN** `ActionIaCApplyNode` 执行该删除节点
- **THEN** 节点不调用 `EvalBlock`，直接将 `provider_config = {"region": "ap-guangzhou"}` 透传至北向 `POST /iac_plugins/execute`（`config = nil`），删除成功后调用 `RemoveDestroyedState` 清理状态

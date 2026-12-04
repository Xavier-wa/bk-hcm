## MODIFIED Requirements

### Requirement: Apply、GetResult 与 Stop 资源执行及异步生命周期接口
系统 SHALL 提供 `Apply(kt, req)`（`POST /apply`）、`GetResult(kt, req)`（`POST /result`）与 `Stop(kt, req)`（`POST /stop`）客户端方法，并按规则 R-002 校验请求中的特殊值：
- `ApplyReq` 必须包含非空 `type_name` 与 `launch_config`，且 `prior_state` 与 `proposed_state` 不得同时为 `nil`（`prior_state == nil` 表示创建，`proposed_state == nil` 表示删除，两者均非 `nil` 表示更新）；`ApplyReq.Validate()` MUST 对 `ProposedState` 调用 `ValidateSpecialValue("proposed_state", r.ProposedState, true)`（允许由 `hc-service` 合成的合法 `unknown`，拦截非法形态），对 `PriorState` 调用 `ValidateSpecialValue("prior_state", r.PriorState, false)`（严禁 `unknown` 与非法形态）；
- `GetResultReq` 与 `StopReq` 必须包含非空 `type_name`、`launch_config` 与 `apply_id`；
- 三个接口均返回 `*ApplyData`（包含 `status`、`message`、`apply_id`、`state`、`progress`），支持同步成功（`succeeded`）、异步执行中（`running`，携带 `apply_id` 与可选检查点 `state`/`progress`）以及任务失败（`failed`，携带失败原因 `message` 与可选的部分落地实际 `state`）。

#### Scenario: Apply 放行 proposed_state 合法 unknown 并拦截 prior_state 越界 unknown
- **WHEN** 调用 `Apply` 传入合法的 `type_name`、`launch_config` 及 ① `proposed_state` 含 `{"__hcm_special__": "unknown"}`、`prior_state` 全已知；② `prior_state` 含 `{"__hcm_special__": "unknown"}` 或 `proposed_state` 含非法形态 `{"__hcm_special__": "bad"}`
- **THEN** ① 通过校验并向 `{base_url}/apply` 发起 `POST` 请求返回 `*ApplyData`；② 在发起 HTTP 请求前直接返回参数校验错误

#### Scenario: Apply、GetResult 或 Stop 返回任务失败（status=failed）及部分落地状态
- **WHEN** 插件执行任务异常中断或撤单成功，返回 `result: true, code: 0` 且 `data.status == "failed"`
- **THEN** 客户端不视为 HTTP 调用失败，正常返回 `*ApplyData`，调用方从 `ApplyData.Message` 获取失败原因，并在外部系统已发生部分变更时从 `ApplyData.State` 获取实际已落地状态

### Requirement: Plan 与 Validate 变更预览及配置校验接口
系统 SHALL 提供 `Plan(kt, req)`（`POST /plan`）与 `Validate(kt, req)`（`POST /validate`）客户端方法，并按规则 R-002 校验请求中的特殊值：
- `PlanReq` 校验规则与 `ApplyReq` 一致（`type_name`、`launch_config` 非空，`prior_state` 与 `proposed_state` 不同时为 `nil`；`ProposedState` 允许合法 `unknown` 拒非法形态，`PriorState` 严禁 `unknown` 与非法形态），返回 `*PlanData`（包含预计执行后的 `state` 与需先删后建的字段名列表 `replace_paths`）；
- `ValidateReq` 必须包含非空 `type_name`、`launch_config` 及非 `nil` 的 `config`（`Config` 允许合法 `unknown` 拒非法形态），返回 `*ValidateData`（包含 `diagnostics` 列表）。

#### Scenario: Plan 返回预计状态（含合法 unknown）与 replace_paths，并拦截非法入参
- **WHEN** 调用 `Plan` 传入含合法 `unknown` 的 `proposed_state`（以及反例：`prior_state` 含 `unknown`）
- **THEN** 合法请求向 `{base_url}/plan` 发起 `POST` 请求并返回 `*PlanData`（其中尚未计算的 computed 字段可为 `{"__hcm_special__": "unknown"}`）与 `ReplacePaths`；反例在发起 HTTP 请求前即报错拦截

#### Scenario: Validate 放行含合法 unknown 的 config 并返回诊断列表
- **WHEN** 调用 `Validate` 传入包含合法 `unknown` 的用户配置 `config` 且插件返回 `result: true, code: 0`
- **THEN** 客户端向 `{base_url}/validate` 发起 `POST` 请求并返回 `*ValidateData`，调用方可通过 `ValidateData.Diagnostics` 获取全部问题并通过 `ValidateData.IsPassed()` 判定是否通过

### Requirement: Import、Refresh、ReadData 与 List 状态读取及资源枚举接口
系统 SHALL 提供 `Import(kt, req)`（`POST /import`）、`Refresh(kt, req)`（`POST /refresh`）、`ReadData(kt, req)`（`POST /read_data`）与 `List(kt, req)`（`POST /list`）客户端方法，并按规则 R-002 禁止其请求参数携带任何 `unknown` 或非法保留键：
- `ImportReq` 必须包含非空 `type_name`、`launch_config` 与 `import_id`，返回 `*StateData`；
- `RefreshReq` 必须包含非空 `type_name`、`launch_config` 与非空 `state`，且 MUST 对 `State` 执行 `ValidateSpecialValue("state", r.State, false)`，返回 `*StateData`（当外部系统中该对象已不存在时，`result: true, code: 0` 且 `StateData.State` 为 `nil`）；
- `ReadDataReq`（南向仅用于真实读取）必须包含非空 `type_name`、`launch_config` 与非 `nil` 的 `config`，且 MUST 对 `Config` 执行 `ValidateSpecialValue("config", r.Config, false)`，返回 `*StateData`；
- `ListReq` 必须包含非空 `type_name`、`launch_config`，`limit` 必须在 `1~500` 闭区间内，可选 `config` MUST 执行 `ValidateSpecialValue("config", r.Config, false)`，支持 `page_token` 游标（首页传 `""`），返回 `*ListData`（包含当前页 `items[].import_id`、`items[].state` 及下一页游标 `next_page_token`）。

#### Scenario: Import、Refresh、ReadData 与 List 合法调用与禁止位 unknown 拦截
- **WHEN** ① 分别传入不含特殊值的合法参数调用 `Import`/`Refresh`/`ReadData`/`List`；② 在 `RefreshReq.State`、`ReadDataReq.Config` 或 `ListReq.Config` 中传入合法 `unknown` 或非法保留键形态
- **THEN** ① 正常发起南向 `POST` 请求并返回结果（`Refresh` 外部已删除时返回 `StateData{State: nil}`）；② 在发起 HTTP 请求前 100% 返回参数校验错误

## ADDED Requirements

### Requirement: 南向响应 State 的 unknown 边界校验契约（规则 R-001 / R-002）
系统 SHALL 在 `pkg/thirdparty/api-gateway/plugin` 中为南向响应结构体提供统一的特殊值边界校验方法，供 `hc-service` 在接收三方 HTTP 插件响应后强制执行：
- `(*PlanData).ValidateResponse() error`：当 `PlanData != nil` 时，对 `State` 调用 `ValidateSpecialValue("state", d.State, true)`（允许合法 `unknown`，拦截非法形态）；
- `(*ApplyData).ValidateResponse() error`：当 `ApplyData != nil` 时，对 `State` 调用 `ValidateSpecialValue("state", d.State, false)`（严禁任何 `unknown` 与非法形态，覆盖 `/apply`、`/result`、`/stop` 终态与检查点）；
- `(*StateData).ValidateResponse() error`：当 `StateData != nil` 时，对 `State` 调用 `ValidateSpecialValue("state", d.State, false)`（严禁任何 `unknown` 与非法形态，覆盖 `/import`、`/refresh`、真实 `/read_data`）；
- `(*ListData).ValidateResponse() error`（定义在 `pkg/api/core/plugin`）及南向薄包装 `ValidateListResponse(data *ListData) error`：当 `data != nil` 时，遍历 `Items` 对每个 `Items[i].State` 调用 `specialvalue.ValidateSpecialValue(fmt.Sprintf("items[%d].state", i), item.State, false)`（严禁任何 `unknown` 与非法形态）。

#### Scenario: PlanData 放行合法 unknown 并拦截非法形态，其余响应全面拦截 unknown
- **WHEN** ① 对含合法 `unknown` 的 `PlanData` 调用 `ValidateResponse()`；② 对含非法形态 `{"__hcm_special__": "foo"}` 的 `PlanData` 调用 `ValidateResponse()`；③ 对含合法 `unknown` 的 `ApplyData`、`StateData` 或 `ListData.Items[0].State` 调用对应响应校验方法
- **THEN** ① 返回 `nil`；② 与 ③ 均返回包含字段路径的非空违约错误（供 `hc-service` 统一封装为 `errf.Aborted`）

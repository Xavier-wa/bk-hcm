## MODIFIED Requirements

### Requirement: Execute 与 Plan 请求参数校验及三态变更语义（规则 R-003）
系统 SHALL 为 `POST /api/v1/hc/iac_plugins/execute` 与 `POST /api/v1/hc/iac_plugins/plan` 提供请求参数校验、三态变更语义以及按规则 R-002 的特殊值边界校验：
- 请求支持 `prior_state`（`map[string]any`）、`config`（`map[string]any`）、`recompute`（`[]string`，可选，指定更新时在 `config` 中未指定/为 `null` 且需在 `proposed_state` 中显式置为 `unknown` 重算的 `optional + computed` 属性路径列表）、`prior_private`（`*string`，可选标准 Base64）、`prior_identity`（`map[string]any`，可选）；
- 按 `prior_state` 与 `config` 是否为 `nil` 表达三态变更语义：`prior_state == nil && config != nil` 为**创建（Create）**；`prior_state != nil && config != nil` 为**更新（Update）**；`prior_state != nil && config == nil` 为**删除（Delete）**；
- 当 `prior_state == nil && config == nil` 时，系统 MUST 判定为非法参数并直接拒绝；
- 当 `recompute` 包含空或纯空白字符串元素，或 `prior_private` 非空但为纯空白或不是合法标准 Base64 字符串时，系统 MUST 直接拒绝；
- **特殊值边界校验（规则 R-001 / R-002）**：
  - 公共嵌入式 `CommonInstanceReq.Validate()`（覆盖全部 9 个北向 POST 接口）：`ProviderConfig` MUST 调用 `specialvalue.ValidateSpecialValue("provider_config", req.ProviderConfig, false)`（严禁 `unknown` 与非法形态）；
  - `PlanReq.Validate()`：`Config` 校验 MUST 调用 `specialvalue.ValidateSpecialValue("config", req.Config, true)`（允许合法 `unknown`，拦截非法形态）；`PriorState` 与 `PriorIdentity` MUST 分别调用 `specialvalue.ValidateSpecialValue(..., false)`（严禁 `unknown` 与非法形态）；
  - `ExecuteReq.Validate()`：`Config`、`PriorState` 与 `PriorIdentity` MUST 全部调用 `specialvalue.ValidateSpecialValue(..., false)`（严禁 `unknown` 与非法形态）。

#### Scenario: 创建、更新、删除三种合法状态组合及 Plan 合法 unknown 校验通过
- **WHEN** 调用 `ExecuteReq.Validate()` 或 `PlanReq.Validate()` 并传入：① 创建（`prior_state=nil, config={"bk_biz_id": 213}`）；② 更新（`prior_state={"bk_biz_id": 213}, config={"bk_biz_id": 213}, recompute=["bk_module_id"]`）；③ 删除（`prior_state={"bk_biz_id": 213}, config=nil`）；④ `PlanReq` 中 `config={"sg_id": {"__hcm_special__": "unknown"}}` 且 `prior_state`/`provider_config` 不含特殊值
- **THEN** `Validate()` 均返回 `nil`

#### Scenario: prior_state 与 config 同时为 nil、可选字段格式非法或包含越界/非法特殊值时前置拒绝
- **WHEN** 调用北向 `Execute` 或 `Plan` 时传入：① `prior_state=nil && config=nil`、`recompute` 含空白串或非法 Base64 `prior_private`；② `CommonInstanceReq.provider_config` 包含合法 `unknown` 或非法形态；③ `ExecuteReq` 的 `config` / `prior_state` / `prior_identity` 包含合法 `unknown`；④ `PlanReq` 的 `prior_state` / `prior_identity` 包含合法 `unknown`；⑤ 任意字段包含非法形态 `{"__hcm_special__": "foo"}` 或 `{"__hcm_special__": "unknown", "env": "prod"}`
- **THEN** Handler 在前置校验阶段直接返回 `errf.InvalidParameter`（`code=2000001`），不查询数据库且不调用下游插件

### Requirement: GetResult、Stop、Validate、Import、Refresh、ReadData 与 List 接口参数校验
系统 SHALL 对其余 7 个北向 POST 接口执行严格的前置参数校验与按规则 R-002 的特殊值边界校验（均继承 `CommonInstanceReq.Validate()` 对 `provider_config` 禁止 `unknown` 的校验）：
- `POST /api/v1/hc/iac_plugins/result` 与 `POST /api/v1/hc/iac_plugins/stop`：`apply_id` MUST 为非空白字符串；
- `POST /api/v1/hc/iac_plugins/validate`：`config_type` MUST 为 `"resource"` 或 `"data"`，`config` MUST 为非 `nil` 的 `map[string]any`，且 MUST 调用 `specialvalue.ValidateSpecialValue("config", req.Config, true)`（允许合法 `unknown`，拦截非法形态）；
- `POST /api/v1/hc/iac_plugins/read_data`：`config` MUST 为非 `nil` 的 `map[string]any`，且 MUST 调用 `specialvalue.ValidateSpecialValue("config", req.Config, true)`（允许合法 `unknown` 以触发延迟读取，拦截非法形态）；
- `POST /api/v1/hc/iac_plugins/import`：`import_id` MUST 为非空白字符串（仅接受具体字符串，不接受特殊值对象）；
- `POST /api/v1/hc/iac_plugins/refresh`：`state` MUST 为非空 `map[string]any`（`len(state) > 0`），可选 `private` 非空时 MUST 为合法标准 Base64 字符串，且 `state` 与 `identity` MUST 均调用 `specialvalue.ValidateSpecialValue(..., false)`（严禁 `unknown` 与非法形态）；
- `POST /api/v1/hc/iac_plugins/list`：`limit` MUST 满足 `coreplugin.MinListLimit(1) <= limit <= coreplugin.MaxListLimit(500)`，可选 `config` MUST 调用 `specialvalue.ValidateSpecialValue("config", req.Config, false)`（严禁 `unknown` 与非法形态），支持 `page_token` 游标（首页为 `""`）。

#### Scenario: Validate 与 ReadData 放行合法 unknown 并拦截非法形态
- **WHEN** `ValidateReq.Config` 或 `ReadDataReq.Config` 携带合法 `{"__hcm_special__": "unknown"}` 调用 `Validate()`；以及携带非法形态 `{"__hcm_special__": "bad"}` 调用 `Validate()`
- **THEN** 合法 `unknown` 返回 `nil`；非法形态返回错误并由 Handler 映射为 `errf.InvalidParameter`（`code=2000001`）

#### Scenario: List 分页 limit 边界校验、其余接口必填项校验及禁止位 unknown 拦截
- **WHEN** 调用 `List` 传入 `limit=0`、`limit=501` 或 `config` 含 `unknown`，或调用 `Refresh` 传入空 `state` 或 `state`/`identity` 含 `unknown`，或调用 `GetResult`/`Stop` 传入空 `apply_id`，或调用 `Import` 传入空 `import_id`，或调用 `Validate`/`ReadData` 传入 `config=nil`
- **THEN** Handler 在前置校验阶段 100% 拦截并返回 `errf.InvalidParameter`（`code=2000001`）；若请求体 JSON 语法错误则返回 `errf.DecodeRequestFailed`（`code=2000004`）

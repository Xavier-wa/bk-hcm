# plugin-state-composer-thirdparty Specification

## Purpose
定义 HCM `hc-service` 在 `cmd/hc-service/logics/iac-plugin/http-plugin` 中实现的静态配置前置校验、`Refresh` 漂移检测状态机（含外部已删除时的删除短路与更新自动转重建）、对照 `*tfjson.SchemaBlock`（含顶层属性、`NestedBlocks` 与 `AttributeNestedType`）的递归 `proposed_state` 状态合成引擎（支持 4 类属性规则与多层级/通配路径 `recompute: []string` 显式置 `null` 重算），以及三方 HTTP 插件 RSA-OAEP `launch_config` 加密执行通道与外层/内层状态分离映射规范。
## Requirements
### Requirement: Execute 与 Plan 前置静态校验、Refresh 漂移检测与短路/重建转换（规则 R-004）
系统 SHALL 在 `httpplugin.Service` 的 `Execute` 与 `Plan` 处理过程中（`prepareStateChange`），先通过 `ValidateConfigAndRecompute` 对照资源 Schema 静态校验 `config` 与 `recompute`，随后当入参 `prior_state != nil` 且插件 `capabilities.refresh == true` 时调用南向 `Refresh` 获取外部系统最新状态 `refreshed_state`：
- 若 `config` 或 `recompute` 违反资源 Schema 约束，系统 MUST 在发起南向 `Refresh` 前直接返回 `errf.InvalidParameter`（`code=2000001`）；
- 若前置 `Refresh` 发生网关通信错误（外层非 0），或其响应 `State` 经南向响应边界校验检出任何 `unknown` 或非法特殊值形态，系统 MUST 直接返回 `errf.Aborted`（`code=2000006, data=nil`），不执行后续变更；
- 若 `refreshed_state == nil`（外部对象已被手动删除）且本次操作为**删除**（`config == nil`），系统 MUST 短路跳过后续插件 `Apply` / `Plan` 调用，直接返回成功（`Execute` 返回 `status="succeeded", state=nil`；`Plan` 返回 `state=nil, replace_paths=[]`）；
- 若 `refreshed_state == nil`（外部对象已被手动删除）且本次操作为**更新**（`config != nil`），系统 MUST 将基准 `baselinePrior` 置为 `nil`，自动转为**创建（Create）**流程；
- 若 `refreshed_state != nil`，系统 MUST 以 `refreshed_state` 替换入参 `prior_state` 作为基准状态参与后续 `proposed_state` 合成与南向调用。

#### Scenario: 删除操作前置 Refresh 发现外部对象已不存在时短路返回成功
- **WHEN** 调用北向 `Execute`（或 `Plan`）执行删除（`prior_state != nil, config == nil`），且前置南向 `Refresh` 返回 `state: nil`
- **THEN** `hc-service` 不再调用南向 `Apply`（或 `Plan`），直接返回外层 `code=0`，其中 `Execute` 的 `data.status="succeeded", data.state=nil`，`Plan` 的 `data.state=nil, data.replace_paths=[]`

#### Scenario: 更新操作前置 Refresh 发现外部对象已不存在时自动转为创建，或前置 Refresh 返回 unknown 时拦截
- **WHEN** ① 调用北向 `Execute`（或 `Plan`）执行更新（`prior_state != nil, config != nil`），前置南向 `Refresh` 返回 `state: nil`；② 前置南向 `Refresh` 返回包含 `{"__hcm_special__": "unknown"}` 的 `state`
- **THEN** ① `hc-service` 将基准 `baselinePrior` 置为 `nil`，按创建规则合成 `proposed_state`（新建 `computed` 与未填 `optional+computed` 输出 `unknown`），并向南向插件发起 `prior_state=nil` 的创建请求；② `hc-service` 立即返回 `errf.Aborted`（`code=2000006`），不发起后续 `Apply`/`Plan`

### Requirement: 对照资源 Schema（含多层嵌套块与嵌套属性）合成 proposed_state 与路径级 recompute 重算引擎（规则 R-005）
系统 SHALL 在 `cmd/hc-service/logics/plugin/schema/validate.go`、`cmd/hc-service/logics/plugin/instance/properties.go` 与 `cmd/hc-service/logics/iac-plugin/composer.go` 中对照目标资源、数据源或插件实例的 `*tfjson.SchemaBlock`（统一支持顶层 `Attributes`、SDKv2 `NestedBlocks` 以及 Plugin Framework `AttributeNestedType`）递归校验类型与特殊值边界，并合成包含精确 `null`/`unknown` 语义的 `proposed_state`（同时复用于 `ReadData` 延迟读取）：
- **公共 cty 类型校验（`pluginschema.ValidateCtyType(ty, val, fieldPath, allowUnknown)`）**：
  - 当 `allowUnknown == true` 且 `specialvalue.IsUnknown(val)` 时直接放行返回 `nil`；
  - 当 `ty == cty.NilType || ty == cty.DynamicPseudoType` 时，MUST 调用 `specialvalue.ValidateSpecialValue(fieldPath, val, allowUnknown)` 校验合法性（拒绝畸形特殊值及 `allowUnknown == false` 时的 `unknown`）；
  - 在 `validateCtyObject` 与 `validateCtyMap` 中 MUST 通过 `rejectSpecialValueMap` 拦截含保留键 `constant.IaCSpecialValueKey` 的对象（避免 Map/Object 校验漏放畸形特殊值或禁止位 `unknown`）；
  - `composer.go` 调用 `ValidateCtyType(..., true)` 允许配置属性为合法 `unknown`；`plugin/instance/properties.go` 的 `splitAndValidateAttribute` 调用 `ValidateCtyType(..., false)` 严格拒绝插件实例 `properties` 携带 `unknown` 或畸形特殊值；
- 当 `config == nil`（删除）时，校验 `recompute` 合法后返回 `proposed_state = nil`；
- **递归配置校验（`validateBlockConfig`，规则 R-003）**：
  - 若任意层级 `config` 中包含既不在当前 `Block.Attributes` 也不在 `Block.NestedBlocks` 中声明的字段，或包含纯 `computed`（`computed=true, required=false, optional=false`）且值非 `nil`（**包含传入合法 `unknown` 值**）的属性，系统 MUST 返回 `errf.InvalidParameter`（`code=2000001`）拒绝请求；
  - 若嵌套块（`NestedBlocks`）或嵌套属性（`AttributeNestedType`）的整体值为合法 `unknown`（`specialvalue.IsUnknown(val)`，如 `tags = sg.tags`、`data_disks = {"__hcm_special__": "unknown"}`），系统 MUST 放行且不再对其下钻做对象/数组结构校验；
  - 若 Map / List / Set 嵌套块中的某个元素为合法 `unknown`（`specialvalue.IsUnknown(item)`），系统 MUST 放行该元素且不下钻，继续校验其他元素；
  - 其余非 `unknown` 的嵌套块值容器类型与 `NestingMode` 不匹配（`Single`/`Group` 须为 `map[string]any`，`Map` 须为 `map[string]map[string]any`，`List`/`Set` 须为 `[]map[string]any`）时，系统 MUST 返回 `errf.InvalidParameter`（`code=2000001`）拒绝请求；
- **多层级与通配路径 `recompute` 校验（`buildRecomputeSet`）**：
  - 支持顶层属性（如 `"bk_module_id"`）、Single/Group 嵌套块或 `AttributeNestedType` 子属性（如 `"system_disk.disk_type"`、`"network.private_ip"`）、List/Set 嵌套块精确下标路径（如 `"data_disks[0].kms_key_id"`）或无下标通配路径（如 `"data_disks.kms_key_id"`）、Map 嵌套块带动态 key 路径（如 `labels_map["env"].tag_id`、`labels_map["app.k8s.io/name"].tag_id`）或省略动态 key 通配路径（如 `"labels_map.tag_id"`）以及多层嵌套组合路径；
  - 若 `recompute` 路径语法非法、目标属性在 Schema 中不存在，或目标属性不满足 `optional=true && computed=true`，系统 MUST 返回 `errf.InvalidParameter`（`code=2000001`）拒绝请求；
- **叶子属性与嵌套块递归合成（`composeBlockState`，规则 R-003）**：
  - 对 `required` 或纯 `optional`（`computed=false`）属性：取 `config` 中的值（`config` 未指定仍为 `nil`，明确区分用户清空/未填与待生成语义）；
  - 对纯 `computed`（`computed=true, required=false, optional=false`）属性：创建时（`priorState == nil`）输出 `specialvalue.NewUnknown()`（`{"__hcm_special__": "unknown"}`），更新时沿用刷新后的 `prior_state` 对应值；
  - 对 `optional + computed`（`optional=true && computed=true`）属性：若用户在 `config` 中显式指定了非 `nil` 值（含合法 `unknown`）则取 `config` 中的值；若用户在 `config` 中未指定（或为 `nil`），创建时（`priorState == nil`）输出 `specialvalue.NewUnknown()`，更新时若该属性路径命中 `recompute`（含精确路径或通配路径匹配）则输出 `specialvalue.NewUnknown()`（触发插件重算），否则**沿用刷新后的 `prior_state` 原值（保持现状）**；
  - 对嵌套属性（`AttributeNestedType`）与嵌套块（`NestedBlocks`）：若 `rawCfg` 整体为合法 `unknown`，直接原位保留 `specialvalue.NewUnknown()`；若 Map/List/Set 内某个元素为合法 `unknown`，原位保留 `specialvalue.NewUnknown()`；其余元素按 Single/Group 一对一、Map 按 key、List/Set 按下标对齐递归合成（当 List/Set 末尾新增元素 `i >= len(priorSlice)` 时 `priorItem=nil`，子块内新建 `computed` 与未填 `optional+computed` 输出 `unknown`）；
  - 当复用于 `ReadData` 延迟读取时，传入数据源 `SchemaBlock`、`priorState = nil`、`recompute = nil`，使已知输入字段原样保留、所有输出（纯 `computed` / 未填 `optional+computed`）字段自动置为 `{"__hcm_special__": "unknown"}`。

#### Scenario: 新建、更新 recompute 与嵌套块/元素 unknown 精确区分 null 与 unknown
- **WHEN** ① 新建场景（`priorState == nil`）：Schema 含 `bk_host_id`（纯 `computed`）、`bk_module_id`（`optional+computed`）、`memo`（纯 `optional`）、`bk_biz_id`（`required`），`config={"bk_biz_id": 213}`；② 更新场景：`priorState={"bk_biz_id": 213, "bk_cloud_id": 0, "bk_module_id": 5001, "memo": "old", "bk_host_id": 10086}`、`config={"bk_biz_id": 213}`、`recompute=["bk_module_id"]`；③ 嵌套块场景：`config` 传入整体 `unknown`（`{"data_disks": {"__hcm_special__": "unknown"}}`）或元素 `unknown`（`{"data_disks": [{"disk_size": 100}, {"__hcm_special__": "unknown"}]}`）或 List 末尾新增普通元素
- **THEN** ① 合成结果 `bk_host_id` 与 `bk_module_id` 均为 `{"__hcm_special__": "unknown"}`、`memo` 为 `nil`；② `bk_module_id` 为 `{"__hcm_special__": "unknown"}`、`bk_host_id` 与 `bk_cloud_id` 沿用 `priorState`、`memo` 为 `nil`；③ 整体或元素 `unknown` 通过校验并原位保留 `unknown`，List 末尾新增普通元素内部 `computed`/`optional+computed` 未填字段输出 `unknown`

#### Scenario: 顶层或嵌套块中对纯 computed 字段设值（含赋 unknown）、传入未知字段或插件实例 properties 含 unknown 时报错拒绝
- **WHEN** ① 在 `config` 中传入纯 `computed` 字段（如 `{"bk_host_id": {"__hcm_special__": "unknown"}}`、`{"bk_host_id": 10086}`、`{"system_disk": {"disk_size": 50, "disk_id": "d-1"}}`）、未知字段、非 `unknown` 的错误容器类型、Map/Object/动态类型中的畸形特殊值，或非法 `recompute` 路径；② 创建/更新插件实例时在 `properties` 中传入 `{"__hcm_special__": "unknown"}` 或畸形特殊值
- **THEN** ① `ValidateConfigAndRecompute` / `ComposeProposedState` / `ValidateCtyType` 直接返回 `errf.InvalidParameter`（`code=2000001`），不向南向插件发起变更请求；② `plugin/instance/properties.go` 经 `ValidateCtyType(..., false)` 100% 返回 `errf.InvalidParameter` 拒绝落库

### Requirement: 三方 HTTP 插件 launch_config 加密与 9 个运行态接口调用映射（规则 R-006）
系统 SHALL 在 `httpplugin.Service`（`cmd/hc-service/logics/iac-plugin/http-plugin/executor.go`）中完成 `HTTPExtension` 解析、RSA-OAEP `launch_config` 加密缓存、南向 `plugin.Client` 并发复用、9 个运行态接口调用、协议 `unknown` 透传以及外层通信状态与内部业务状态的严格分离：
- 解析 `iac_plugin.extension` 中的 `coreplugin.HTTPExtension`（`api_path`、`crypto_type`、`crypto_config`），校验 `api_path`，通过 `encryptorMap sync.Map` 缓存复用 `plugin.LaunchConfigEncryptor` 将实例明文 `properties` 经 RSA-OAEP（SHA-256）加密为 Base64 字符串 `launch_config`；若明文 JSON 长度超过 RSA 公钥上限（`keyBytes - 66`），系统 MUST 返回 `errf.InvalidParameter`（`code=2000001`）且不发起南向 HTTP 请求；
- `Execute`、`Plan` 与 `Validate` MUST 原样透传协议 `{"__hcm_special__": "unknown"}` 标记对象（`Execute` 与 `Plan` 仅向南向 `/apply` 与 `/plan` 传递 `type_name`、`launch_config`、刷新后的 `prior_state` 与合成后的含 `unknown` 的 `proposed_state`，不传 `config`、`recompute`、`private`、`identity`）；`Execute`、`GetResult`、`Stop`、`Import`、`Refresh` 映射回北向响应时 `private` 与 `identity` 置为 `nil`；
- 当南向 HTTP 调用返回网关/通信错误（`result=false` 或 `code!=0`），或南向响应未通过特殊值边界校验时，系统 MUST 返回 `errf.Aborted`（外层 `code=2000006, data=nil`）；
- 当 `Execute` / `GetResult` / `Stop` 任务执行失败（`data.status="failed"`）且响应通过边界校验时，北向响应外层 `code` MUST 仍为 `0`，保留 `data.message`；若南向返回了部分落地 `state` 则返回该 `state`，若南向返回的 `state == nil` 但 `Execute` 前置 `Refresh` 已获取到最新状态 `refreshed_state`，则 `data.state` MUST 返回 `refreshed_state`；
- 当 `Validate` 配置校验不通过返回 `diagnostics` 时，北向响应外层 `code` MUST 仍为 `0`，问题列表写入 `data.diagnostics`；
- 全链路在任何日志级别与错误消息中 MUST NOT 打印明文 `properties` 属性值，并在 `SchemaCache` 命中场景下满足单次路由 + 同构合并 + 3072 位 RSA-OAEP 加密 P99 耗时 < 10ms 及多协程并发安全。

#### Scenario: 三方插件 RSA-OAEP 加密 launch_config 与含 unknown 的 Plan/Apply/Validate 全链路闭环
- **WHEN** `RouteContext` 携带合法 3072 位 RSA 公钥与合并后的明文 `properties`，调用 `httpplugin.Service` 的 `Execute`、`Plan`（含 `unknown`）、`GetResult`、`Stop`、`Validate`（含 `unknown`）、`Import`、`Refresh`、`ReadData`、`List`
- **THEN** `httpplugin.Service` 加密 `properties` 为 `launch_config`（日志中明文敏感值出现次数为 0），向南向透传合法 `unknown` 标记对象并返回符合协议约束的北向标准响应

#### Scenario: Execute 任务失败时回传前置 Refresh 漂移状态且与网关通信失败隔离
- **WHEN** ① `Execute` 更新时前置 `Refresh` 刷新得到漂移状态 `S_refreshed`，随后南向 `Apply` 返回 `result=true, code=0, data={status:"failed", state:nil, message:"apply err"}`；或 ② 南向网关不可达返回 `result=false, code=50300`
- **THEN** ① 北向返回外层 `code=0`，`data.status="failed"`、`data.message="apply err"` 且 `data.state` 等于 `S_refreshed`；② 北向返回外层 `code=2000006`（`errf.Aborted`）且 `data=nil`

### Requirement: 三方 HTTP 插件 ReadData 延迟读取与南向响应 unknown 违约拦截（规则 R-004 / R-007）
系统 SHALL 在 `httpplugin.Service` 中支持 `ReadData` 延迟读取并对所有南向接口响应执行强制边界校验：
- `httpplugin.Service.ReadData` MUST 接收透传的 `schema *coreplugin.PluginSchema`：
  - 当 `specialvalue.ContainsUnknown(req.Config) == true` 时走**延迟读取**：
    - 首先从 `schema.DataSourceSchemas[req.TypeName]` 获取数据源 `*tfjson.SchemaBlock`（缺失返回 `errf.InvalidParameter`）；
    - 若 `schema.Capabilities.Validate == true`，先调用南向 `POST /validate` 校验已知字段；若南向调用失败返回 `errf.Aborted`，若 `!validateData.IsPassed()`（包含 Error 级诊断）则直接返回 `&proto.ReadDataResult{State: nil, Diagnostics: validateData.Diagnostics}`（不合成状态、不调用南向 `/read_data`）；
    - 若校验通过或 `schema.Capabilities.Validate == false`，跳过南向 `/read_data`（南向真实读取调用次数 MUST 为 `0`），调用 `logicsplugin.ComposeProposedState(dsSchema.Block, nil, req.Config, nil)` 合成延迟读取计划态并返回（保留已知输入，所有输出字段置为 `{"__hcm_special__": "unknown"}`）；
  - 当 `specialvalue.ContainsUnknown(req.Config) == false` 时走**真实读取**：调用南向 `POST /read_data` 并校验响应 `State` 不含任何 `unknown` 或非法形态；
- **全量南向响应边界校验（规则 R-002 / R-007）**：
  - `Plan` 响应 MUST 调用 `planData.ValidateResponse()`（允许合法 `unknown`，非法形态返回 `errf.Aborted`）；
  - `Execute`（`/apply`）、Pre-Refresh、`GetResult`、`/stop`、`Import`、`Refresh`、真实 `ReadData`、`List`（`plugin.ValidateListResponse`）响应 MUST 执行边界校验严禁任何 `unknown` 或非法形态；一旦违约 MUST 立即返回 `errf.Aborted`（`code=2000006, data=nil`），绝不返回含 `unknown` 的状态供上游写入 `iac_state`。

#### Scenario: 三方 HTTP 插件 ReadData 延迟读取成功与前置校验失败
- **WHEN** `req.Config` 包含 `{"security_group_id": {"__hcm_special__": "unknown"}, "name": "web-sg"}`，分别测试 ① `Capabilities.Validate == true` 且 `/validate` 通过；② `Capabilities.Validate == true` 且 `/validate` 返回 Error 诊断；③ `Capabilities.Validate == false`
- **THEN** ① 调一次 `/validate`、零次 `/read_data`，返回合成 `state`（`name="web-sg"`，输出字段为 `unknown`）；② 调一次 `/validate`、零次 `/read_data`，返回 `state=nil` 与 Error 诊断；③ 零次 `/validate`、零次 `/read_data`，直接合成延迟 `state` 返回

#### Scenario: 三方 HTTP 插件终态/只读响应含 unknown 或 Plan 响应含非法形态一律返回 Aborted
- **WHEN** 三方 HTTP 插件在 `/apply`、`/result`、`/stop`、`/import`、`/refresh`、真实 `/read_data`、`/list` 或 Pre-Refresh 返回含 `{"__hcm_special__": "unknown"}` 的状态，或在 `/plan` 返回含 `{"__hcm_special__": "foo"}` 的非法形态
- **THEN** `httpplugin.Service` 100% 返回 `errf.Aborted`（`code=2000006`），且错误日志与响应中绝不泄露明文 `properties`


## MODIFIED Requirements

### Requirement: 北向协议 11 个标准 HTTP 接口路由与请求契约
系统 SHALL 在 `hc-service` 的 `/api/v1/hc/iac_plugins/` 路径下暴露全部 11 个北向协议 HTTP 接口，并在 `pkg/api/hc-service/iac-plugin/northbound.go` 中定义对应的请求与响应数据结构，确保北向请求体中 **零 `launch_config` 传输且严格控制敏感参数不入日志**：
- `GET /api/v1/hc/iac_plugins/health`：Query 参数 `plugin`（必填，复用 `validatePluginName` 校验插件名正则 `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`），响应 `data` 为 `HealthResult`（即 `coreplugin.HealthData`，`{ "plugin_version": string }`）；
- `GET /api/v1/hc/iac_plugins/schema`：Query 参数 `plugin`（必填，符合插件名正则）、`plugin_version`（可选，非空时通过 `iacplugin.ParseVersion` 校验三段式 semver 格式），响应 `data` 为完整 `*coreplugin.PluginSchema`；
- 其余 9 个 `POST` 接口（`execute`、`result`、`stop`、`plan`、`validate`、`import`、`refresh`、`read_data`、`list`）均内嵌 `CommonInstanceReq`，包含公共必填字段：`plugin`（符合插件名正则）、`plugin_instance_id`（非空白字符串）、`type_name`（非空白字符串），以及公共可选字段 `provider_config`（`map[string]any`，JSON Tag `json:"provider_config,omitempty"`），用于透传非固定的额外 Provider 参数（如 `{"region": "ap-shanghai"}`）；请求结构体 MUST NOT 包含 `launch_config`、`secret_attrs`、`secret_key`、`secret_id`、`access_token`、`properties` 等内部存储或加密透传字段。

#### Scenario: 合法的北向公共寻址参数与可选 provider_config 校验通过
- **GIVEN** 调用方构造任意 9 个实例级北向 POST 请求
- **WHEN** 传入符合 `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` 的 `plugin`、非空 `plugin_instance_id` 和 `type_name`，并可选传入 `provider_config`（为 `nil`、`{}` 或非空 `map[string]any` 如 `{"region": "ap-shanghai"}`）
- **THEN** 公共参数校验返回 `nil`，允许进入后续业务路由与合并校验流程

#### Scenario: 缺失必填公共字段或非法插件名格式被前置拦截
- **GIVEN** 调用方构造北向请求但存在公共寻址参数错误
- **WHEN** `plugin` 为空或包含 `/`、空格等不满足 `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` 的字符，或 POST 接口缺失 `plugin_instance_id` / `type_name`，或 `GetSchema` 传入非法的 `plugin_version`
- **THEN** Handler 在前置校验阶段直接返回 `errf.InvalidParameter`（`code=2000001`），不查询数据库且不调用下游插件

## ADDED Requirements

### Requirement: 北向 provider_config 序列化透传与零明文日志约束
系统 SHALL 确保 `CommonInstanceReq.ProviderConfig` 在全部 9 个实例级 POST 北向接口的协议结构体与 `pkg/client/hc-service/iac-plugin` Client SDK 中一致序列化透传，并在全链路严格禁止明文泄露：
- 当 `ProviderConfig` 为 `nil` 或空 map 时，JSON 序列化 MUST 省略 `provider_config` 字段（`omitempty`），保持与历史调用方 100% 向后兼容；
- 当 `ProviderConfig` 非空时，全部 9 个 POST 接口请求体与 Client SDK 方法 MUST 原样透传 `provider_config` JSON 对象至 `hc-service`；`Health` 与 `GetSchema` 接口不携带 `provider_config`；
- 由于 `provider_config` 允许覆盖任意 Provider 字段（可能包含认证凭据），北向 HTTP Handler、Router、Client 与错误消息 MUST NOT 打印 `provider_config` 或合并后 `Properties` 的任何明文值。

#### Scenario: Client SDK 对全部 9 个 POST 接口按 omitempty 规则序列化 provider_config
- **GIVEN** 调用方使用 `pkg/client/hc-service/iac-plugin.Client` 调用 `Execute`、`Plan`、`GetResult`、`Stop`、`Validate`、`Import`、`Refresh`、`ReadData`、`List`
- **WHEN** ① `ProviderConfig` 传入 `{"region": "ap-shanghai"}`；或 ② `ProviderConfig` 为 `nil`
- **THEN** ① HTTP 请求体 JSON 准确包含 `"provider_config": {"region": "ap-shanghai"}`；② HTTP 请求体 JSON 不包含 `"provider_config"` 键且服务端正常按默认实例配置处理

#### Scenario: Handler 与 Router 失败路径不泄露 provider_config 明文
- **GIVEN** 北向请求在 `provider_config` 中传入敏感凭据覆盖值（如 `secret_key`）并触发参数校验失败或下游执行错误
- **WHEN** `hc-service` 北向 Handler 记录错误日志并返回 `errf` 错误响应
- **THEN** 日志内容与返回错误消息仅包含 `plugin`、`plugin_instance_id`、`type_name`、字段路径与错误原因，不包含任何 `provider_config` 或合并后 `Properties` 的明文值

## ADDED Requirements

### Requirement: 北向 provider_config 优先覆盖合并与 Provider Schema 校验
系统 SHALL 在 `cmd/hc-service/logics/plugin/instance/properties.go` 提供插件实例配置与北向 `provider_config` 的合并校验能力，并在 `cmd/hc-service/logics/iac-plugin/router/router.go` 的 `resolveWithConfigType` 中于获取实例属性后、构造 `RouteContext` 前执行：
- 当 `commonReq.ProviderConfig` 为空（`len(providerConfig) == 0`）时，系统 SHALL 直接使用插件实例还原出的 `inst.Properties`，不触发额外 Schema 校验，零额外性能开销；
- 当 `commonReq.ProviderConfig` 非空时，系统 SHALL 在不修改原 `inst.Properties` 副本的前提下执行合并：
  - **北向优先覆盖**：不做白名单与敏感字段拦截，同名顶层字段一律以 `provider_config` 为准（含 AK/SK 等认证字段）；未在 `provider_config` 中出现的字段沿用 `inst.Properties` 原值；
  - **顶层 Key 整值替换**：对嵌套块/数组字段（如 `assume_role`）或对象字段采用顶层整块替换，MUST NOT 按数组下标拼接或深度合并，避免残留实例旧元素；
  - **显式 `null` 清空字段**：若 `provider_config` 中某顶层 key 值为 `nil`（JSON `null`），MUST 从合并结果中移除该字段以清空实例默认值；
- 合并完成后，系统 SHALL 检查活跃插件 Schema 的 `ConfigSchema.Block` 非空，并直接复用 `splitAndValidateProperties(schema.ConfigSchema.Block, mergedProps)` 按 Provider Schema 校验合并结果的字段名、类型、嵌套块数量/结构、只读 `Computed` 字段与必填项；任一校验不通过 MUST 返回 `errf.InvalidParameter`（`code=2000001`），且不向 `tf_provider` 进程池或三方 `http` 插件发起任何调用；
- 校验通过后的 `finalProperties` SHALL 写入 `RouteContext.Properties`，供 `tf_provider` 进程池按 `(instanceID, sha256(finalProperties))` 隔离配置进程或供 `http` 插件加密为 `launch_config`；全流程日志与错误返回 MUST NOT 打印任何明文属性值。

#### Scenario: provider_config 为空时直接沿用实例默认属性
- **GIVEN** 插件 `tencentcloud` 处于 `enabled` 状态，实例 `"00000001"` 的合并明文属性为 `{"secret_id": "AK1", "secret_key": "SK1", "region": "ap-guangzhou"}`
- **WHEN** 北向请求未传入 `provider_config`（为 `nil` 或 `{}`）并进入 `router.Resolve`
- **THEN** `RouteContext.Properties` 直接等于实例默认属性，不触发额外 Schema 校验

#### Scenario: provider_config 顶层覆盖普通字段、敏感字段、整块替换嵌套数组并支持显式 null 清空可选字段
- **GIVEN** 实例 `"00000001"` 的属性包含 `secret_id: "AK1"`、`secret_key: "SK1"`、`region: "ap-guangzhou"`、`protocol: "HTTP"`、`assume_role: [{"role_arn": "arn:old1"}, {"role_arn": "arn:old2"}]`
- **WHEN** 北向请求传入 `provider_config: {"region": "ap-shanghai", "secret_key": "SK2", "protocol": null, "assume_role": [{"role_arn": "arn:new1"}]}`
- **THEN** 合并校验通过，产出的 `RouteContext.Properties` 中 `secret_id == "AK1"`、`secret_key == "SK2"`、`region == "ap-shanghai"`、`protocol` 键已被移除、`assume_role` 仅含单个元素 `[{"role_arn": "arn:new1"}]`，且原实例 `Properties` map 未被原地修改

#### Scenario: provider_config 引入未知字段、类型错误、只读字段或将必填字段置 null 时前置拦截
- **GIVEN** Provider Schema 定义 `secret_id` 为必填字符串、`region` 为可选字符串、`account_id` 为只读 `Computed` 字符串
- **WHEN** 北向请求传入以下任一非法 `provider_config`：① `{"unknown_field": "x"}`；② `{"region": 12345}`；③ `{"account_id": "10001"}`；④ `{"secret_id": null}`
- **THEN** `router.Service` 直接返回 `errf.InvalidParameter`（`code=2000001`），错误消息仅暴露字段路径与校验规则而不包含明文值，且对 `tf_provider` 进程池与三方 `http` 插件调用次数均为 0

#### Scenario: 同插件实例传入不同 provider_config 在 tf_provider 进程池与 http 加密通道自动隔离
- **GIVEN** 同一腾讯云插件实例 `"00000001"` 分别携带 `provider_config: {"region": "ap-nanjing"}` 与 `provider_config: {"region": "ap-guangzhou"}` 发起北向请求
- **WHEN** 请求经 `router.Service` 合并校验后分发至 `tf_provider` 进程池或三方 `http` 通道
- **THEN** `tf_provider` 通道基于 `(instanceID, sha256(finalProperties))` 生成不同 `binding.key` 隔离进程实例；`http` 通道分别加密各自合并后的完整 `finalProperties` 为独立 `launch_config`

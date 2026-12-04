## MODIFIED Requirements

### Requirement: 插件实例归属强校验与同构树深度合并复用（规则 R-001）
系统 SHALL 在 `router.Service` 中通过 `plugininst.PluginInstanceManager.GetPluginInstance(kt, instanceID)` 读取 `plugin_instance_id` 对应的插件实例记录并完成 `attrs` / `secret_attrs` 同构树深度合并与归属强校验：
- 若实例不存在，系统 MUST 返回 `errf.RecordNotFound`（`code=2000003`）；
- `PluginInstanceManager.GetPluginInstance` 内部将普通属性树 `attrs` 与已由 `data-service` 解密的敏感属性树 `secret_attrs` 递归深度合并（嵌套 `map[string]any` 同名键递归合并子节点，`[]any` 按下标逐元素递归合并子节点，标量叶子以 `secret_attrs` 覆盖或填入）还原为完整明文 `inst.Properties`；
- `router.Service` MUST 强校验 `inst.PluginName == req.Plugin`，若不一致则直接返回 `errf.InvalidParameter`（`code=2000001`），严防跨插件混用实例套取凭证，且严禁在任何级别日志或错误消息中打印明文属性值；
- 当插件 `protocol == "http"` 时，组装 `*RouteContext`（含 `IaCPlugin`、`PluginSchema`、合并后的明文 `Properties`）分发至 `*httpplugin.Service` 对应方法，其中 `ReadData` MUST 向 `s.httpPlugin.ReadData` 透传已缓存的 `routeCtx.Schema`（支撑三方 HTTP 插件在入参含 `unknown` 时基于数据源 `Schema` 执行延迟读取与 `Capabilities.Validate` 判定）；当插件 `protocol == "tf_provider"` 时获取进程池租约构造 `*adaptor.TFPluginAdaptor` 分发执行；未知协议返回 `errf.Aborted`（`code=2000006`）。

#### Scenario: 实例归属匹配且 ReadData 向 HTTP 执行器透传 Schema 成功分发
- **WHEN** 插件 `bkcmdb` 处于 `enabled` 状态，实例 `"00000002"` 的 `plugin_name="bkcmdb"`、`attrs={"bk_paas_host":"https://paas.example.com"}`、`secret_attrs={"token":"tok_123"}`，调用 `router.Service.ReadData`（含延迟读取与真实读取场景）
- **THEN** `router.Service` 获取合并后的明文 `Properties`、校验归属通过并将 `routeCtx.Schema` 透传至 `httpPlugin.ReadData`（全程日志不打印明文 `Properties`）

#### Scenario: 跨插件混用实例或实例不存在时拒绝访问
- **WHEN** 请求 `plugin="bkcmdb"` 但传入的 `plugin_instance_id` 归属 `tencentcloud`（`inst.PluginName != "bkcmdb"`），或 `plugin_instance_id` 在数据库中不存在
- **THEN** `router.Service` 分别返回 `errf.InvalidParameter`（`code=2000001`）或 `errf.RecordNotFound`（`code=2000003`），不向 `bkcmdb` 网关发送任何请求

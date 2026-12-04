# plugin-special-value-protocol Specification

## Purpose
TBD - created by archiving change iac-protocol-unknown-support. Update Purpose after archive.
## Requirements
### Requirement: 协议保留键与 unknown 特殊值唯一定义及南向重导出（规则 R-001）
系统 SHALL 在 `pkg/criteria/constant/iac.go` 定义协议常量、在独立工具包 `pkg/iac/specialvalue` 定义全链路唯一的无状态并发安全工具函数，并在 `pkg/thirdparty/api-gateway/plugin` 中薄包装重导出核心工具函数，杜绝双份实现漂移：
- 在 `pkg/criteria/constant/iac.go` 定义保留键常量 `IaCSpecialValueKey = "__hcm_special__"` 与未知值常量 `IaCSpecialValueUnknown = "unknown"`（对象内 MUST NOT 携带 `type` 或其他额外键，预留未来在保留键对象内扩展其他特殊值的能力）；
- 在 `pkg/iac/specialvalue/special_value.go` 提供以下工具函数（其中前 4 项在 `pkg/thirdparty/api-gateway/plugin/types.go` 薄包装重导出）：
  - `NewUnknown() map[string]any` MUST 每次返回新分配的独立 `map[string]any{"__hcm_special__": "unknown"}` 实例，严禁共享可变 map 引用；
  - `IsUnknown(v any) bool` 当且仅当 `v` 为 `map[string]any`、`len(v) == 1`、存在键 `"__hcm_special__"` 且其值严格为 `string("unknown")` 时返回 `true`，其余任意类型（含 `map[string]string`）或携带额外键/非法值均返回 `false`；
  - `ContainsUnknown(v any) bool` MUST 递归遍历标量、`[]any`、`[]map[string]any`、`map[string]any` 检测是否存在任意合法 `unknown` 标记对象（`nil` 与空容器安全返回 `false`）；
  - `ValidateSpecialValue(fieldPath string, v any, allowUnknown bool) error` 对任意 Go JSON 值执行递归特殊值校验；
  - `CollectUnknownPaths(root map[string]any) []string` 递归扫描 `root` 中所有合法 `unknown` 叶子路径，按点分与下标格式（如 `disks[0].id`、`security_group_ids[1]`、`tags.sg`）字典序去重返回（空或不含 `unknown` 返回 `nil`）；
- 所有工具函数 MUST 无可变全局状态且并发安全（支持多协程并发调用且零 data race），并在 100 字段（4 层嵌套）状态对象上满足 `ValidateSpecialValue` 单次耗时 `< 1ms`。

#### Scenario: 构造、精确识别、嵌套包含性检测与叶子路径收集
- **WHEN** 调用 `NewUnknown()` 连续生成两个对象，并分别对合法 `{"__hcm_special__": "unknown"}`、带额外键对象 `{"__hcm_special__": "unknown", "env": "prod"}`、嵌套列表/Map 含未知元素及 `nil`/空容器调用 `IsUnknown`、`ContainsUnknown`（含南向包重导出入口）与 `CollectUnknownPaths`
- **THEN** 两次 `NewUnknown()` 返回独立 map 实例（修改其一不影响另一方）；`IsUnknown` 仅对精确单键 `map[string]any{"__hcm_special__": "unknown"}` 返回 `true`；`ContainsUnknown` 对嵌套包含合法 `unknown` 返回 `true`，对 `nil`/空容器返回 `false`；`CollectUnknownPaths` 返回点分与下标格式（如 `["disks[0].id", "instance_name", "security_group_ids[1]", "tags.sg"]`）的字典序去重切片；南向重导出行为与核心包 100% 一致

### Requirement: 严格递归特殊值校验（规则 R-001）
系统 SHALL 提供 `specialvalue.ValidateSpecialValue(fieldPath string, v any, allowUnknown bool) error`，对任意 Go JSON 值执行深度递归判定：
- **合法 `unknown`**：当 `map[string]any` 对象精确满足 `IsUnknown(m) == true` 且 `allowUnknown == true` 时，判定合法返回 `nil`；
- **形态非法**：
  - 当任意层级的 `map[string]any` 包含 `"__hcm_special__"` 键，但其值不是 `"unknown"`（如 `"foo"`、`123`、`nil`）或携带其他任意额外键（如 `{"__hcm_special__": "unknown", "env": "prod"}`）时，无论 `allowUnknown` 为 `true` 或 `false`，MUST 立即返回明确指明错误字段路径（含点分与下标）与非法形态原因的错误；
  - 当任意层级的 `map[string]string` 包含 `"__hcm_special__"` 键时（无论其值是否为 `"unknown"`、也无论 `allowUnknown` 为 `true` 或 `false`），MUST 一律返回形态非法错误（与 `IsUnknown`/`ContainsUnknown` 仅识别 `map[string]any` 保持一致）；不含 `"__hcm_special__"` 键的普通 `map[string]string` 正常放行；
- **禁止位 `unknown`**：当合法 `{"__hcm_special__": "unknown"}` 对象出现在 `allowUnknown == false` 的上下文中时，MUST 立即返回明确指明错误字段路径与禁止 `unknown` 原因的错误；
- 当 `v == nil`、普通标量、空容器或不含 `"__hcm_special__"` 键的任意嵌套对象/列表时，MUST 返回 `nil`。

#### Scenario: 允许上下文放行合法 unknown 并拦截非法形态与含保留键的 map[string]string
- **WHEN** 以 `allowUnknown = true` 分别对 ① `{"sg_id": {"__hcm_special__": "unknown"}, "tags": {"env": "prod"}}`、② `{"tags": [{"__hcm_special__": "foo"}]}`、③ `{"tags": {"__hcm_special__": "unknown", "env": "prod"}}`、④ `{"labels": map[string]string{"__hcm_special__": "unknown"}}` 调用 `ValidateSpecialValue("config", v, true)`
- **THEN** ① 返回 `nil`；②、③ 与 ④ 均返回非空错误，错误消息准确包含嵌套路径（如 `config.tags[0]`、`config.tags`、`config.labels`）与非法形态说明

#### Scenario: 禁止上下文拦截合法 unknown 与非法形态
- **WHEN** 以 `allowUnknown = false` 对包含合法 `{"__hcm_special__": "unknown"}` 的多层嵌套配置或状态调用 `ValidateSpecialValue("prior_state", v, false)`
- **THEN** 返回非空错误，错误消息指明字段路径及不允许出现 `unknown` 的原因


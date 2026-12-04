# tf-plugin-unknown-adaptation Specification

## Purpose
TBD - created by archiving change iac-protocol-unknown-support. Update Purpose after archive.
## Requirements
### Requirement: 适配层边界上的协议 unknown 与 codec.Unknown 双向转换及 stateEqual 判异（规则 R-004 / R-007）
系统 SHALL 保持底层 `cmd/hc-service/logics/tfruntime/codec` 原样不变，并在 `cmd/hc-service/logics/iac-plugin/tf-plugin/adaptor/convert.go` 边界实现协议特殊值 `{"__hcm_special__": "unknown"}` 与底层 `codec.Unknown` 哨兵值的无损双向转换与漂移判异：
- **入站转换（`toTFUnknowns` / `toTFUnknownValue`）**：递归遍历 `map[string]any`、`[]any` 与 `[]map[string]any`，将满足 `specialvalue.IsUnknown(v)` 的对象转换为 `codec.Unknown`（不原地修改调用方入参）；
- **出站转换（`toHCMUnknowns` / `toHCMUnknownValue`）**：递归遍历底层解码出的状态树，将 `codec.Unknown` 转换为 `specialvalue.NewUnknown()`（`{"__hcm_special__": "unknown"}`），同时保持 `*big.Float` 归一化为标准 JSON 数值（`int64`/`uint64`/`float64`），并返回原状态树是否包含任意 `codec.Unknown`；
- **残缺清洗（`nullifyUnknowns`）**：保留用于 `Execute` 失败挽回路径，将残留 `codec.Unknown` 清洗为 `nil` 并归一化 `*big.Float`，返回 `(cleanedState, hadUnknown)`；
- **漂移比对（`stateEqual`）**：比较两份状态树时，遇到任一侧为 `codec.Unknown` 或 `specialvalue.IsUnknown` 时 MUST 一律返回 `false`（两个未知值彼此不视为相等）；
- 在 100 字段（4 层嵌套）状态对象上执行双向转换，单次调用 P99 耗时 MUST `< 1ms`。

#### Scenario: 协议标记与 codec.Unknown 双向无损转换并保持 *big.Float 归一化
- **WHEN** 对包含顶层、嵌套 Map 与切片 `unknown` 及 `*big.Float` 的状态对象依次执行入站转换、出站转换与 `stateEqual` 比对
- **THEN** 入站将 `{"__hcm_special__": "unknown"}` 准确转为 `codec.Unknown`（不改原入参）；出站将 `codec.Unknown` 还原为 `{"__hcm_special__": "unknown"}` 且 `*big.Float` 转为标准 JSON 数值；`stateEqual(codec.Unknown, codec.Unknown)` 与 `stateEqual(NewUnknown(), NewUnknown())` 均返回 `false`

### Requirement: TFPluginAdaptor Validate、Plan、Execute 透传与 ReadData 延迟读取（规则 R-004）
系统 SHALL 在 `cmd/hc-service/logics/iac-plugin/tf-plugin/adaptor/tf_adaptor.go` 中打通全链路 `unknown` 透传与 `ReadData` 延迟读取：
- **`Validate`、`Plan`、`Execute` 入站**：在调用底层 `lease.ValidateResourceTypeConfig`、`lease.ValidateDataSourceConfig`、`lease.PlanResourceChange`、`lease.ApplyResourceChange` 前，MUST 通过 `toTFUnknowns` 将 `config` 与合成后的 `proposedNewState` 中的协议 `unknown` 转换为 `codec.Unknown` 传入（注意 `Execute` 入口 `config`/`prior_state` 不含 `unknown`，但经 `ComposeProposedState` 合成的 `proposedNewState` 含新建 `computed`/`optional+computed`/`recompute` 产生的 `unknown`，MUST 转换后传给 `PlanResourceChange`）；
- **`Plan` 出站**：`Plan` 成功返回时 MUST 通过 `toHCMUnknowns` 将 `planResp.PlannedState` 中的 `codec.Unknown` 转为 `{"__hcm_special__": "unknown"}`（不再洗成 `nil`），同时保持 `*big.Float` 数值归一化与删除场景（`req.Config == nil`）返回 `State: nil`；
- **`ReadData` 延迟读取**：
  - 当 `specialvalue.ContainsUnknown(req.Config) == true` 时走**延迟读取**：先将 `req.Config` 经 `toTFUnknowns` 转为 `codec.Unknown` 调用 `ValidateDataSourceConfig` 校验已知字段；若存在 Error 级诊断直接返回 `State: nil` 与转换后的诊断（不合成状态、不调 `ReadDataSource`）；若校验通过则跳过 `ReadDataSource`（调用次数 MUST 为 `0`），按 `a.schema.DataSourceSchemas[req.TypeName].Block` 调用 `iacplugin.ComposeProposedState(dsSchema.Block, nil, req.Config, nil)` 合成延迟读取计划态返回（保留已知输入，输出属性置 `unknown`）；
  - 当 `specialvalue.ContainsUnknown(req.Config) == false` 时走**真实读取**：校验后调用 `ReadDataSource`。

#### Scenario: TF Plan 透传 unknown 且 ReadData 含 unknown 触发延迟读取
- **WHEN** ① `Plan` 传入含 `unknown` 的 `config`（或新建/命中 `recompute`）且底层 `PlanResourceChange` 返回含 `codec.Unknown` 与 `*big.Float(80)` 的 `PlannedState`；② `ReadData` 传入 `{"security_group_id": {"__hcm_special__": "unknown"}, "name": "web-sg"}`（分别测试 `ValidateDataSourceConfig` 通过与失败）
- **THEN** ① `Plan` 传给插件的入参含 `codec.Unknown`，返回 `State` 保留 `{"__hcm_special__": "unknown"}` 且数字为 `int64(80)`；② `ReadData` 校验通过时 `ReadDataSource` 调用次数为 `0` 且返回合成延迟态（`name="web-sg"`、输出字段为 `unknown`），校验失败时返回 `State: nil` 与 Error 诊断

### Requirement: TF 终态 Execute 孤儿保护与只读接口残留 unknown 统一拒绝（规则 R-007）
系统 SHALL 对本地 TF 插件所有终态与只读响应实施严格的残留 `codec.Unknown` 检查，防止污染 `iac_state` 同时保护已创建资源不沦为孤儿：
- **`Execute` 终态孤儿保护**：当 `ApplyResourceChange` 返回的 `applyState` 经 `nullifyUnknowns(applyState)` 检出 `hadUnknown == true` 时，**无论插件自身是否返回 Error 诊断**，系统 MUST 追加 `constant.TFPluginDiagStateNotWhollyKnown` Error 级别诊断、将结果置为 `Status = enumor.IaCPluginTaskStatusFailed`（`Message` 包含对应错误摘要），并保留清洗后（残留 `unknown` 置为 `nil`）的 `cleanedState` 返回给上游挽回其余已落地的已知云资源字段（如 `id`）；
- **只读接口与 Pre-Refresh 统一返回 `State: nil` + Error**：
  - `Import`（`readImportedResource`）、`Refresh`、`ReadData`（真实读取 `readValidatedDataSource`）检出返回状态含 `codec.Unknown` 时，MUST **统一返回 `State: nil`**（`Private: nil`、`Identity: nil`）并追加 `constant.TFPluginDiagStateNotWhollyKnown` Error 级别诊断；
  - `Execute` 与 `Plan` 的前置 `ReadResource`（`refreshPriorState`）检出 `readResp.NewState` 含 `codec.Unknown` 时，MUST 标记 `validateFailed = true`、追加 `constant.TFPluginDiagStateNotWhollyKnown` Error 级别诊断并中断后续 `PlanResourceChange`/`ApplyResourceChange`（且不得将含 `unknown` 的 `readResp.NewState` 写入 `currentState` 供失败挽回返回）；
- 全链路错误日志与诊断 MUST NOT 打印插件实例明文 `Properties`。

#### Scenario: TF Execute 返回残留 unknown 时判 failed、追加诊断并保留清洗后已知字段
- **WHEN** 本地 TF 插件 `ApplyResourceChange` 返回 `NewState = {"id": "ins-123", "ip": codec.Unknown}`（分别覆盖插件自身 `applyErr == nil` 与 `applyErr != nil` 两种情况）
- **THEN** `TFPluginAdaptor.Execute` 返回 `Status == failed`、`Diagnostics` 包含 `TFPluginDiagStateNotWhollyKnown` Error 诊断，且 `State` 为 `{"id": "ins-123", "ip": nil}`

#### Scenario: TF 只读接口与 Pre-Refresh 返回残留 unknown 时统一返回 State 为 nil 加 Error 诊断
- **WHEN** 本地 TF 插件在 `Import`、`Refresh`、真实 `ReadData` 或 `Plan`/`Execute` 的 Pre-Refresh（`ReadResource`）中返回含 `codec.Unknown` 的状态
- **THEN** 对应接口统一返回 `State == nil` 且 `Diagnostics` 包含 `TFPluginDiagStateNotWhollyKnown` Error 诊断（Pre-Refresh 阻断后续 `PlanResourceChange`/`ApplyResourceChange` 调用）


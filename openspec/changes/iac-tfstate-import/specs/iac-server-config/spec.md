# Spec Delta

## ADDED Requirements

### Requirement: IaC Spec .tfstate 体积上限配置
`pkg/cc` SHALL 在 `IacSpecConfig` 中提供 `MaxTfstateBytes`（`yaml:"maxTfstateBytes"`）配置项，用于限制单次初始导入 `.tfstate` 文件或 JSON `tfstate` 载荷的字节上限；未配置（零值）时自动填充默认值 `33554432`（32MB），并在配置校验时要求 `0 < maxTfstateBytes <= maxArchiveBytes`。

#### Scenario: 未显式配置 maxTfstateBytes 时填充默认 32MB
- **WHEN** 加载 `iac-server` 配置且 `iacSpec.maxTfstateBytes` 未显式设置
- **THEN** `cc.IacServer().IacSpec.MaxTfstateBytes` 自动填充为 `33554432` 且配置校验通过

#### Scenario: 非法 maxTfstateBytes 配置被拒绝
- **WHEN** `iacSpec.maxTfstateBytes` 配置为负数或大于 `iacSpec.maxArchiveBytes`
- **THEN** 配置校验返回明确错误，阻止服务使用非法上限启动

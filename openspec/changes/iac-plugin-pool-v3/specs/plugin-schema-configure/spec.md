## MODIFIED Requirements

### Requirement: ConfigureProvider 先 Prepare 再 Configure
调用方 MUST 只调用 `ConfigureProvider`。池托管执行器 MUST 使用启动前注入的运行时 Schema：从 `SchemaManager` 按本地二进制实际版本取值，同名、同版本、同哈希的并行进程共享同一个只读对象。Schema 缺失或适配失败 MUST 使该次池进程准备失败，且 MUST NOT 回退至插件 `GetProviderSchema`。非池执行器未缓存 Schema 时 MUST 先调用 `GetProviderSchema` 并缓存；取 Schema 失败 MUST NOT 调用 Prepare 或 Configure。执行器 MUST 将 Config 编码后调用 `PrepareProviderConfig`；仅当 Diagnostics 不含 Error 时，MUST 用 `PreparedConfig` 调用 `ConfigureProvider`。`PrepareProviderConfig` 的响应 MUST NOT 返回给调用方；`TerraformVersion` MUST 填 hc-service 的版本且不用于选择调用分支。凭证 MUST 只通过 Config 到达插件，不写进插件环境变量。

#### Scenario: Prepare 含 Error
- **WHEN** `PrepareProviderConfig` 返回 Error 诊断
- **THEN** 不调用插件侧 `ConfigureProvider`，该次配置失败

#### Scenario: 凭证经 Config 到达插件
- **WHEN** Config 含凭证且 Prepare 与 Configure 均成功
- **THEN** 插件通过 Config 收到凭证，插件环境变量没有该值

#### Scenario: 多进程共用运行时 Schema
- **WHEN** 池启动同名、同版本且哈希相同的多个进程
- **THEN** Schema 适配结果只读共享；哈希变化后不复用旧结果，获取或适配失败时不调用插件取 Schema

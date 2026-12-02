# Spec Delta

## MODIFIED Requirements

### Requirement: Minimal Stateless Configuration Model Without Direct Database Dependency
`pkg/cc` SHALL 定义 `IacServerSetting` 结构体并实现 `Setting` 接口（`trySetFlagBindIP`、`trySetDefault`、`Validate`、`TenantEnable`），且 `IacServerSetting` MUST 仅包含 `Network`（`yaml:"network"`）、`Service`（`yaml:"service"`）、`Log`（`yaml:"log"`）、`Tenant`（`yaml:"tenant"`）、`IacSpec`（`yaml:"iacSpec"`）五个配置段，SHALL NOT 包含 `Database` 直连数据库配置段。其中 `IacSpec` 配置段 SHALL 提供上传包大小、单文件大小、单批写入字节数与行数、写库硬超时（`uploadWriteTimeoutSec`）、上传超期阈值（`uploadingExpireSec`）及后台巡检清理间隔（`cleanupIntervalSec`）的默认值填充与合法性校验，并 MUST 强制保证 `uploadWriteTimeoutSec < uploadingExpireSec`。同时 `pkg/cc` SHALL 提供 `cc.IacServer() IacServerSetting` 全局读取函数并在 `loadFromFile` 中支持 `IacServerName` 分支。

#### Scenario: Load valid minimal configuration and populate default values (AC-001)
- **WHEN** 调用 `cc.InitService(cc.IacServerName)` 并使用仅配置 `network.port: 9605`（未显式设置 `bindIP`、`etcd.endpoints`、`log`、`iacSpec`）的 YAML 文件调用 `cc.LoadSettings(sysOpt)`
- **THEN** `cc.LoadSettings` 返回 `nil` 错误，且 `cc.IacServer().Network.BindIP` 自动填充为 `"127.0.0.1"`、`cc.IacServer().Service.Etcd.Endpoints` 自动填充为 `["127.0.0.1:2379"]`、`cc.IacServer().Service.Etcd.DialTimeoutMS` 自动填充为 `200`，且 `cc.IacServer().IacSpec` 自动填充默认值（`maxArchiveBytes=209715200`、`maxSingleFileBytes=1048576`、`maxBatchBytes=4194304`、`maxBatchFiles=100`、`uploadWriteTimeoutSec=30`、`uploadingExpireSec=45`、`cleanupIntervalSec=300`）

#### Scenario: Reject missing or non-existent configuration file (AC-002-1)
- **WHEN** `cc.InitService(cc.IacServerName)` 已初始化，且以空的 `sysOpt.ConfigFile` 或不存在的文件路径调用 `cc.LoadSettings(sysOpt)`
- **THEN** `cc.LoadSettings` 返回非 `nil` 错误，错误消息包含 `"configuration file path is not configured"` 或 `"load setting from file"`

#### Scenario: Reject conflicting flag and configuration file bindIP (AC-002-2)
- **WHEN** YAML 配置文件中已设置 `network.bindIP: "127.0.0.1"` 且命令行参数同时传入 `sysOpt.BindIP = net.ParseIP("127.0.0.1")`
- **THEN** `cc.LoadSettings` 返回非 `nil` 错误，错误消息包含 `"bind ip only can set by one of the flags or configuration file"`

#### Scenario: Reject invalid bindIP or unpaired TLS certificate and key (AC-002-3, AC-002-4, AC-S01)
- **WHEN** 配置文件中 `network.bindIP` 为非法 IP（如 `"invalid-ip"`），或 `network.tls` / `service.etcd.tls` 中仅配置 `certFile` 而未配置 `keyFile`（或反之）
- **THEN** `cc.LoadSettings`（或 `IacServerSetting.Validate()`）返回非 `nil` 错误，错误消息分别包含 `"invalid network bindIP"` 或 `"cert file and key file must be both specified or both empty"`

#### Scenario: Reject invalid iacSpec timeout relationship or out-of-range limits
- **WHEN** 配置文件中设置 `iacSpec.uploadWriteTimeoutSec >= iacSpec.uploadingExpireSec`（如均为 `45`），或设置非法的负数/零值参数，或 `maxBatchFiles` 超过批量写入上限 `100`
- **THEN** `IacServerSetting.Validate()` 返回非 `nil` 错误，阻止服务使用危险配置启动

#### Scenario: Verify no direct database configuration field exists (AC-008)
- **WHEN** 检查 `cc.IacServerSetting` 结构体定义及默认配置文件 `cmd/iac-server/etc/iac_server.yaml`
- **THEN** `IacServerSetting` 不包含 `Database` 字段，且 `cmd/iac-server/etc/iac_server.yaml` 默认监听端口为 `9605`、不包含任何硬编码明文密码或数据库配置

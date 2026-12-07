## ADDED Requirements

### Requirement: 启动有界且隔离进程临时文件
插件 MUST 在独立进程组和短路径专属临时目录中启动，目录用于 `TMPDIR` 和 `cmd.Dir`（未显式指定时）。启动超时或握手失败 MUST 对齐调用方上下文 deadline 并回收已启动的进程及同组子进程，不向调用方交付句柄。目录 MUST 在确认退出后清理，`Exited()` MUST NOT 在真实退出前返回 true。

#### Scenario: 插件握手超时或失败
- **WHEN** 插件子进程已经创建，握手未在上下文 deadline 内完成或握手失败
- **THEN** 不交付执行器，结束并回收子进程及同组进程，清理专属目录

## MODIFIED Requirements

### Requirement: Close 先排空调用再停止进程
业务 RPC MUST 在方法内进入及离开关闭门闩；关闭开始后新方法 MUST 失败且不发出 RPC，调用方无需单独调用 `Call`。`Close` MUST 在拒绝新 RPC 后最多等待 `graceCloseTimeout` 让在途 RPC 排空，再执行有界的 `StopProvider` 与进程清理。`StopProvider` MUST NOT 进入门闩；RPC 排空或 `StopProvider` 超时，以及 `StopProvider` 失败，MUST NOT 跳过终止，强杀 MUST 覆盖插件进程组。重复 `Close` MUST NOT 重复执行同一关闭流程。

#### Scenario: 关闭时存在在途调用
- **WHEN** 一个业务 RPC 尚未返回即调用 `Close`
- **THEN** 新方法不再进入；等待在途 RPC 返回或用尽宽限后，尝试 `StopProvider` 并结束进程

#### Scenario: StopProvider 失败
- **WHEN** `StopProvider` 返回错误或超时
- **THEN** 仍终止并回收进程，尚未退出时不得报告已退出

#### Scenario: 重复关闭
- **WHEN** 对同一句柄调用两次 `Close`
- **THEN** 停止顺序只执行一次

### Requirement: 优雅退出时回收已拉起的插件进程
`SIGTERM` 或 `SignalShutdownGracefully` 触发退出时，`hc-service` MUST 摘流并给 HTTP 请求有界排空时间，再统一关闭池和共享 SchemaManager。池托管进程 MUST NOT 注册独立退出监听；非池进程 MUST 保留 `shutdown.AddNotifier`：收到信号后关闭并 `Done`，已经关闭时不阻塞退出。MUST NOT 新增跨管理器进程登记表、新的 `RegisterFirstShutdown` 注册或 `SIGINT` 处理。

#### Scenario: 服务收到 SIGTERM
- **WHEN** 存在使用池托管进程的 HTTP 请求且服务进入优雅退出
- **THEN** 进程不会被独立监听抢先关闭，待 HTTP 排空或超时后由进程池关闭

#### Scenario: 非池进程已关闭
- **WHEN** 服务退出而非池管理器的进程已经关闭
- **THEN** 不因该进程占用后续退出预算

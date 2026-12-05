## Why

现有 Terraform 插件池按实例 ID 与配置绑定进程，配置不同的请求可能在同一进程上跨实例重配。V3 按有效配置内容隔离插件进程，在不为容量排队的前提下提高复用率，并为后续副本路由提供池内状态。

## What Changes

- 区分实例归属与完整配置两个 key；完整配置相同即可复用，原地重配只允许同归属空闲进程。跨归属置换必须先确认旧进程退出。
- 补齐异步准备、腾位重建、进程巡检和关闭顺序；按当前池进程数的比例限制 P5 腾位，并按副本内存预算校验各池配置上限之和。
- 提供池内快照；复用注册入库的 Schema，适配为执行器共享的只读运行时结构。
- **BREAKING（部署配置）**：启用池时需配置 `maxTotalProcesses`。旧 `minIdleProcesses` 是活跃进程下限，改用只统计未绑定实例进程的 `minUnbindProcesses`；`maxConfigAgeSeconds` 改为按进程寿命轮转的 `maxProcessAgeSeconds`。升级时需按新语义调整，不能原样迁移数值。TF 池巡检配置从 `checkIntervalSeconds` 更名为 `poolCheckIntervalSeconds`，单位不变。

## Capabilities

### New Capabilities

- `iac-plugin-pool-v3`: 定义池容量、进程身份、Acquire/Release、腾位、巡检和池内快照。

### Modified Capabilities

- `plugin-process-lifecycle`: 插件进程隔离、真实退出确认、有界关闭及池托管进程的关停顺序。
- `plugin-schema-configure`: 池内执行器在配置前使用共享运行时 Schema；保留非池场景的原有能力。

## Impact

- 涉及 `hc-service` 的 TF 进程池、运行时、插件 Schema 缓存、启停装配及现有部署参数。
- 本次不接通 TF 北向业务操作，不做解析接口、HTTP 快照头、etcd 快照上报或 SDK P1–P5 副本选址；HTTP 插件路径和现有北向协议保持不变。

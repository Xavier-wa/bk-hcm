## ADDED Requirements

### Requirement: 副本进程池容量有上限
池启用时系统 MUST 要求配置正数 `maxTotalProcesses`，并校验该副本所有可建池插件覆盖后的 `maxProcesses` 之和不超过它。额度 MUST NOT 在池间借用。`closing` 中尚未确认退出的进程 MUST 继续占用槽位，停用的池须确认进程已退出后才能重建同名池。

#### Scenario: 覆盖后的总额度超限
- **WHEN** 各插件的单池配置都合法，但合计容量超过副本额度
- **THEN** 拒绝该配置，不创建进程池

### Requirement: 按有效配置区分实例归属和进程身份
系统 MUST 在顶层覆盖、显式 `null` 删除、校验和规范化后计算两个 key。`providerInsKey` 只依赖原实例声明字段的有效配置，`providerConfigKey` 只依赖合并后的完整配置。实例 ID MUST NOT 参与计算；进程首次绑定的 `providerInsKey` MUST NOT 更改。配置身份 MUST NOT 按生效时间过期，进程寿命由轮转策略单独管理。

#### Scenario: 归属不同但完整配置相同
- **WHEN** 两个请求的 `providerInsKey` 不同，但合并后的完整配置相同
- **THEN** `providerConfigKey` 相同，可复用已配置进程或合并等待同配置准备，且不改变该进程的归属

### Requirement: 无队列分配已配置的进程
Acquire MUST 依次尝试同配置可用进程、同配置准备、同归属空闲进程、可认领的未绑定进程、新建进程、满足 `minProcessAge` 的跨实例空闲置换。同配置可用时优先 `inflight` 最大且未满的进程；已绑定进程只有归属相同且空闲时才可原地重配，跨实例空闲置换按空闲最久选取。准备期间 MUST 仅合并等待相同 `providerConfigKey`，受截止时间和请求上下文约束；没有位置 MUST 立即返回 `ErrPoolBusy`，不得等待在途请求归还。`Release()` MUST 幂等；同一次 Plan 和 Apply MUST 共用一个 lease。

#### Scenario: 跨实例置换与取消
- **WHEN** 池满且只能置换其他实例的空闲进程，启动置换的请求随后取消
- **THEN** 准备按池上下文继续；确认旧进程退出后才在同一槽位建新进程并移交等待屏障，不向其他请求提前开放该槽位

#### Scenario: 配置失败
- **WHEN** `ConfigureProvider` 失败，包括插件返回诊断错误
- **THEN** 调用方收到准备失败，池关闭该进程，不向其他请求交付该进程

### Requirement: 腾位和巡检不打断正常在途请求
没有位置时，只有带腾位标记的请求 MUST 尝试 P5：在 `minProcessAge` 和腾位名额允许时选 `inflight` 最低的忙碌进程。名额 MUST 按当前占槽进程数乘以 `drainRatio`（默认 `0.33`）向下取整；空池或 `drainRatio` 为 0 时名额为 0，其余情况至少为 1。标记后 MUST 停止交付新 lease；归零后同实例腾位只清配置 key，跨实例腾位确认退出后 MUST 补建未绑定进程且不预留给触发请求。巡检 MUST 依次执行已退出清理、探活、轮转、回收、预热。探活硬错误一次即处理，纯超时 MUST 连续达到阈值才处理，成功时清零。轮转 MUST 使用带抖动的进程寿命，不计入 P5 名额；到期空闲进程关闭，忙碌进程等归零后重建。已绑定空闲进程可独立回收；预热按 `minUnbindProcesses` 保持未绑定进程且不得突破总容量。

#### Scenario: 同实例和跨实例进程腾位
- **WHEN** 被标记腾位的进程归还最后一个 lease
- **THEN** 同实例腾位保留进程和 `providerInsKey` 供重配，不计为未绑定进程；跨实例腾位确认旧进程退出后在原槽位补建未绑定进程

#### Scenario: 巡检区分超时和硬错误
- **WHEN** 纯超时未达阈值或之后恢复成功，或者收到硬错误
- **THEN** 未达阈值的纯超时不关闭进程，成功重置计数；硬错误不等待下一轮

### Requirement: 进程池指标按必要结果计数
`acquire_total` MUST 按 `plugin` 和 `result` 计数；`result` 只允许 `success`、`busy`、`wait_timeout` 和 `other`。`drains_total` MUST 只按 `plugin` 统计腾位尝试次数，不区分尝试结果。

#### Scenario: 进程准备失败不算池忙
- **WHEN** 进程拉起或配置失败，即使返回的错误包装了 `ErrPoolBusy`
- **THEN** `acquire_total` 以 `result="other"` 计数，不改变返回给调用方的错误

### Requirement: 进程池暴露只读快照
Pool MUST 异步刷新快照，状态变化通知允许合并。快照 MUST 提供 `idle_process`（未占槽数加可认领干净进程）、`idle_instances`（有可重配空闲进程的实例 key 去重）、`identities`（可复用进程按 `providerConfigKey` 分组取最大 `inflight`，未过期的准备计 0）和 `drainable`（按实际 P5 资格计算）。快照 MUST NOT 包含原始配置或凭据。

#### Scenario: 状态或资格变化后快照收敛
- **WHEN** 进程开始准备、腾位或准备等待超期
- **THEN** 池内快照异步更新，并排除不可用的身份或进程

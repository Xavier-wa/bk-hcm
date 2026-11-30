## Why

当前云账号与 `iac_plugin_instance` 为一对一映射，北向请求仅携带 `(plugin, plugin_instance_id, type_name)`，由 `hc-service` 查询实例配置后注入插件。然而 `region`、`assume_role`、`endpoint` 等参数属于请求或模块维度而非账号维度，若固化进插件实例，同一云账号跨多地域操作时不得不按「账号 x 地域」维护大量重复实例。

本变更依据《北向协议支持传递额外 Provider 参数设计方案》（iWiki 文档 4065398598，已统一命名为 `provider_config` / `ProviderConfig`），引入非固定 Provider 参数 `provider_config` 的全链路透传、解析、求值衔接、持久化与合并校验能力，并按三阶段增量落地：阶段 1（北向协议与 `hc-service` 合并校验）、阶段 2（`pkg/iacparser` 阶段一 HCL 解析调整）、阶段 3（`pkg/iacstate` 与 `task-server` Plan/Apply 节点执行调整）。State 不引入 `ProviderBinding`，也不做 `.tfstate` 导入反查。

## What Changes

按实施顺序划分为三个独立可交付阶段：

### 阶段 1：北向协议与 `hc-service` 合并校验（Resource Layer）
- 在 `pkg/api/hc-service/iac-plugin/northbound.go` 的公共请求体 `CommonInstanceReq` 中新增可选字段 `ProviderConfig map[string]any`（JSON Key `provider_config,omitempty`），自动生效于全部 9 个实例级 POST 北向接口（`execute`、`plan`、`result`、`stop`、`validate`、`import`、`refresh`、`read_data`、`list`）；`health` 与 `schema` 保持不变。
- `pkg/client/hc-service/iac-plugin` Client SDK 因直接序列化内嵌 `CommonInstanceReq` 的请求结构体自动透传 `provider_config`，无需额外改动。
- 在 `cmd/hc-service/logics/plugin/instance/properties.go` 新增配置合并与校验能力：当 `provider_config` 非空时，按顶层 Key 整值覆盖插件实例原属性（不做白名单与敏感字段拦截；嵌套块/数组整块替换；显式 `null` 移除该字段），并复用 `splitAndValidateProperties` 按插件活跃 Schema 的 `provider` Block 校验字段名、类型、嵌套块与必填项，校验失败返回 `errf.InvalidParameter`（Router 层遇服务端 Schema Block 缺失返回 `errf.Aborted`），并在 `instance_test.go` 与 `router_test.go` 补充单元测试。
- 在 `cmd/hc-service/logics/iac-plugin/router/router.go` 的 `resolveWithConfigType` 中接入上述合并校验，合并结果作为 `RouteContext.Properties` 向下游 `tf_provider` 进程池（已按 `instanceID + configHash` 天然隔离）与三方 `http` 插件加密通道传递；全程禁止在日志与错误信息中打印 `provider_config` 或合并后 `Properties` 明文。

### 阶段 2：HCL 解析调整（公共库 `pkg/iacparser` 阶段一 `Parse`）
- `Block` 结构体新增 `ProviderConfig map[string]any`（`provider_config,omitempty`）与 `ProviderPendingExprs map[string]string`（`provider_pending_exprs,omitempty`）。`ParseResult` 只保留 `Blocks`，不新增 `Providers`，也不定义 `ProviderBinding`。
- 阶段一 `Parse` 不新增 `kind = "provider"` 独立图节点：拦截 `provider` 内非法的 `lifecycle` 块，剥离 `alias` 与 `plugin_instance_id` 两个平台元参数后，复用块体拆解逻辑将剩余静态属性与嵌套块写入 `provider_config`、动态上游引用写入 `provider_pending_exprs`、源头依赖并入所有绑定该 `provider` 的 `Block.DependsOn`；通过 `providerDef` 按需懒拆解与子模块按需懒展开支持跨模块透传及引用同级子模块 `output`（未消费的默认继承 `provider` 不产生假环），并拦截各类直接/间接依赖环。
- **外部依赖（TODO，不由本次变更实现）**：阶段二 `EvalBlock` 无需新增 `DependencyUnknownPaths` 入参（`DependencyStates` 中由上游直接标记 `unknown`）；`EvalBlock` 内部识别 `DependencyStates` 中的 `unknown` 标记并升级返回 `(*EvalResult{Config, UnknownPaths}, error)` 的改造由独立负责方完成，本次变更在阶段 2 不改动 `EvalBlock`，在阶段 3 `task-server` 中仅按该契约调用并消费其结果。

### 阶段 3：`task-server` 执行调整与 State 衔接（Service Layer + 公共库 `pkg/iacstate`）
- **前置依赖说明**：当前 `env-tiyan-backend` 分支尚未合入 `pkg/iacstate`、`cmd/iac-server` DAG/PublishSpec 与 `cmd/task-server/logics/action/iac*` 基础代码，且 `EvalBlock` 识别 `DependencyStates` 中 `unknown` 标记并返回 `*EvalResult` 属于外部 TODO 依赖；阶段 3 的契约与任务清单基于上述依赖就绪后执行，不阻塞阶段 1 与阶段 2 在当前分支先行交付。
- State 管理层：`pkg/iacstate.StateObject` 与 `iac-server` 的 `ObjectRecord` JSON 新增可选 `ProviderConfig map[string]any`（`provider_config,omitempty`，不改 `iac_state` MySQL 表结构，仅存 Apply 已求值的确定事实，绝不存表达式）。不通过 `ProviderBinding` 反查 `.tfstate`，`PublishSpec` 初始导入不现场求值 `provider_config`。
- DAG 编排层（`iac-server`）：Plan 图与 Apply 4-Pass 编排算法零逻辑改动，依托 `Block.DependsOn` 自动生效 `provider` 依赖边；`PlanNode`/`ApplyNode` 沿用透传完整 `*Block` 与 `*ObjectRecord`。
- 执行层（`task-server`）：
  - `ActionIaCPlanNode` 按 `param.DependOn` 查询上游 `PlanTaskResult` 组装 `depStates`（上游 `PlannedState` 已直接标记 `unknown`，不再额外组装 `depUnknownPaths`）；对非空 `Block.ProviderPendingExprs` 调用 `EvalBlock(&EvalReq{Config: Block.ProviderConfig, PendingExprs: Block.ProviderPendingExprs, DependencyStates: depStates})`（依赖外部 TODO 升级后的 `EvalBlock` 返回 `*EvalResult`），只要 `len(res.UnknownPaths) > 0` 或求值报错立即阻断 Plan、不调北向并提示拆分为两段任务先后执行；调北向 `/plan`、`/read_data`、`/import` 透传 `provider_config`。
  - `ActionIaCApplyNode`：`Op == "apply"` 对含 `ProviderPendingExprs` 的节点按 `Block.DependsOn` 读上游 `iac_state.current.state` 调 `EvalBlock` 全量求值，调北向 `/execute`、`/read_data`、`/import`（及三方异步 `/result`、`/stop`）透传 `provider_config`，成功或失败但返回非空半成品 `state` 时将确定值写入 `StateObject.ProviderConfig`；`Op == "destroy"` 不调 `EvalBlock`，直接透传 `param.Prior.ProviderConfig`（存量缺失视为 `{}`）；`Op == "forget"` 零改动。

## Capabilities

### New Capabilities
- `iac-task-extra-config-execution`: 阶段 3 规范——涵盖 `StateObject`/`ObjectRecord` 扩展 `ProviderConfig` 字段、`iac-server` DAG 零改动衔接，以及 `task-server` 的 `ActionIaCPlanNode` 与 `ActionIaCApplyNode` 对 `provider_config` 的调用求值（消费 `EvalBlock` 返回的 `*EvalResult`）、Unknown 阻断、北向透传与 State 落库契约。不包含 `ProviderBinding` 与 `.tfstate` 导入反查。

### Modified Capabilities
- `plugin-northbound-contract-sdk`: 阶段 1 规范——`CommonInstanceReq` 新增可选 `provider_config` 字段覆盖全部 9 个实例级 POST 北向接口，并明确 `provider_config` 与合并后配置的零明文日志要求。
- `plugin-instance-router`: 阶段 1 规范——`router.Service` 增加基于 `instance/properties.go` 的 `provider_config` 顶层整值覆盖合并与 Provider Schema 校验门控，校验通过后再进入 `tf_provider` 进程池与三方 `http` 通道。
- `hcl-parser-contract-and-single-module`: 阶段 2 规范——`Block` 新增 `ProviderConfig`/`ProviderPendingExprs`，`ParseResult` 不新增 `Providers`/`ProviderBinding`，`provider` 块剥离 `alias`/`plugin_instance_id` 后拆解并绑定至资源/数据源/导入节点（不改动阶段二 `EvalBlock`）。
- `hcl-cross-module-and-multi-instance`: 阶段 2 规范——跨模块 `module.providers` 与默认继承透传完整解析后的 `provider` 元数据（含静态配置、未决表达式与上游依赖）到子模块节点，并检测 `provider` 引入的依赖环。不产出 `ProviderBinding`。

## Impact

- **跨层受影响范围标注**：
  - **Resource Layer（`hc-service`）**：阶段 1 改动 `pkg/api/hc-service/iac-plugin/northbound.go`、`pkg/client/hc-service/iac-plugin`、`cmd/hc-service/logics/plugin/instance/properties.go`、`cmd/hc-service/logics/iac-plugin/router/router.go` 及对应单测；数据库 `iac_plugin_instance` 表结构不变；`tf_provider` 进程池 `newBinding` 已按 `instanceID + configHash` 隔离，无需改造。
  - **公共库（`pkg/iacparser`）**：阶段 2 仅改动阶段一 `Parse` 相关文件（`types.go`、`expander.go`、`block_decomposer.go`、`expr_eval.go` 及对应单测），**无 Breaking Change**；`EvalBlock` 识别 `DependencyStates` 中 `unknown` 标记并输出 `*EvalResult` 为外部 TODO 依赖。
  - **Service Layer & State 公共库（`pkg/iacstate`、`cmd/iac-server`、`cmd/task-server`）**：阶段 3 依赖 `iac_state`、IaC Plan/Apply 调度基础代码及外部 `EvalBlock` 改造就绪后实施；不修改 MySQL 表结构，不新增第三方依赖。

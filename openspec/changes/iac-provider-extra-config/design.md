## Context

当前 HCM IaC 插件体系中，云账号与 `iac_plugin_instance` 表呈一对一关系，北向协议仅传递 `(plugin, plugin_instance_id, type_name)`。`region`、`assume_role`、`endpoint` 等请求/模块维度属性若固化在插件实例内，会导致同一云账号跨多地域操作时产生大量冗余实例。最新设计方案已将该字段统一命名为 `provider_config`（Go 字段 `ProviderConfig`）。

按仓库当前 `env-tiyan-backend` 分支（基于 `b97718a77`）的真实落地进度，全链路各层现状如下：

| 架构分层 | 模块 / 路径 | 当前仓库现状 | 所属阶段 |
|---|---|---|---|
| **Resource Layer** | `pkg/api/hc-service/iac-plugin`、`pkg/client/hc-service/iac-plugin`、`cmd/hc-service/logics/plugin/instance`、`cmd/hc-service/logics/iac-plugin/router` | 已在 `env-tiyan-backend` 完备落地 | **阶段 1（立即可实施）** |
| **公共解析库** | `pkg/iacparser`（阶段一 `Parse`） | 已在 `env-tiyan-backend` 完备落地；阶段二 `EvalBlock` 的 `unknown` 识别与 `*EvalResult` 升级属外部 TODO 依赖，不由本次变更实现 | **阶段 2（立即可实施，仅改 `Parse`）** |
| **Service Layer & State 库** | `pkg/iacstate`、`cmd/iac-server`（DAG / `PublishSpec`）、`cmd/task-server/logics/action/iac*`（`ActionIaCPlanNode` / `ActionIaCApplyNode`） | 尚未合入 `env-tiyan-backend`（`cmd/iac-server` 仅含基础骨架，`pkg/iacstate` 与 `task-server` IaC Action 待前置需求合入） | **阶段 3（依赖前置代码与外部 `EvalBlock` TODO 就绪后实施）** |

全链路微服务与公共库交互流程如下：

```mermaid
flowchart TB
    subgraph ServiceLayer["Service Layer"]
        IAC["iac-server<br/>1. Parse HCL (pkg/iacparser)<br/>2. Plan / Apply DAG 编排（零逻辑改动）"]
        TASK["task-server<br/>1. ActionIaCPlanNode: 传含 unknown 标记的 depStates 调 EvalBlock / Unknown 硬阻断<br/>2. ActionIaCApplyNode: apply 求值+写回 ProviderConfig / destroy 透传 Prior.ProviderConfig"]
    end

    subgraph CommonLibs["公共纯内存库"]
        PARSER["pkg/iacparser<br/>Stage1(本次): Parse(Block.ProviderConfig, ProviderPendingExprs)<br/>Stage2(外部TODO): EvalBlock(DependencyStates 含 unknown 标记 -> EvalResult{Config, UnknownPaths})"]
        STATE["pkg/iacstate<br/>StateObject.ProviderConfig（仅存确定事实）"]
    end

    subgraph ResourceLayer["Resource Layer"]
        HC["hc-service 北向接口 + router.Service<br/>1. 接收 CommonInstanceReq.ProviderConfig<br/>2. 查实例 Properties 并按顶层 Key 整值覆盖合并<br/>3. 复用 splitAndValidateProperties 校验 Schema"]
        POOL["tf_provider 进程池<br/>newBinding: instanceID + sha256(finalProperties)"]
        HTTP["三方 http 插件执行器<br/>EncryptLaunchConfig(finalProperties)"]
        DS["data-service<br/>iac_plugin / iac_plugin_schema / iac_plugin_instance / iac_state"]
    end

    IAC --> PARSER
    IAC --> STATE
    IAC -->|"提交 Plan / Apply Flow"| TASK
    TASK --> PARSER
    TASK --> STATE
    TASK -->|"POST /api/v1/hc/iac_plugins/* (含 provider_config)"| HC
    HC --> DS
    STATE --> DS
    HC -->|"tf_provider"| POOL
    HC -->|"http"| HTTP
```

## Goals / Non-Goals

**Goals:**
- 按三阶段清晰解耦交付：阶段 1 独立完成北向协议与 `hc-service` 合并校验，阶段 2 独立完成 `pkg/iacparser` 阶段一 `Parse` 的 `provider` 块拆解与绑定，阶段 3 完成 `pkg/iacstate`、`iac-server` 与 `task-server` 执行衔接。
- 插件实例表 `iac_plugin_instance` 与状态表 `iac_state` 均零 MySQL DDL 变更。
- 保证 `hc-service` 合并校验复用现有 `splitAndValidateProperties`，不引入重复校验代码；保证 `tf_provider` 进程池跨地域/多参数天然隔离；保证全链路零明文日志泄露。
- 保证 `iac_state` 仅持久化已求值的确定 `provider_config` 事实（绝不存未决表达式），保持 `#destroy` 节点完全自包含。
- 取消 `EvalReq.DependencyUnknownPaths` 入参，保持 `EvalReq` 简洁（由上游在 `DependencyStates` 中直接标记 `unknown`）；在 `task-server` Plan 阶段消费外部改造后的 `EvalBlock` 返回的 `*EvalResult`（`Config` + `UnknownPaths`），对 `provider_pending_exprs` 遇 `Unknown` 执行硬阻断。

**Non-Goals:**
- 不改变 `GET /api/v1/hc/iac_plugins/health` 与 `GET /api/v1/hc/iac_plugins/schema` 的接口契约。
- 不在 HCL 解析结果中新增 `kind = "provider"` 独立图节点，不修改 `iac-server` 的 Plan 图与 Apply 4-Pass 编排算法。
- 不对 `provider_config` 做字段白名单或敏感字段覆盖限制（按设计方案允许覆盖任意 Provider Schema 定义字段）。
- **不由本次变更实现 `pkg/iacparser.EvalBlock` 的 `unknown` 识别与 `*EvalResult` 升级改造**（已标记为外部 TODO 依赖，`task-server` 侧只负责调用它并消费结果）。
- 不在本变更中实现 `pkg/iacstate`、`cmd/iac-server` DAG/`PublishSpec` 或 `ActionIaCPlanNode`/`ActionIaCApplyNode` 的基础框架本身（仅定义阶段 3 在其基础上的增量改造）。

## Decisions

### 阶段 1：北向协议与 `hc-service` 合并校验

#### Decision 1.1：`CommonInstanceReq` 承载 `ProviderConfig` 且无字段白名单
- **选择**：在 `pkg/api/hc-service/iac-plugin/northbound.go` 的 `CommonInstanceReq` 中直接新增 `ProviderConfig map[string]any`（Tag `json:"provider_config,omitempty"`），自动覆盖全部 9 个内嵌 `CommonInstanceReq` 的 POST 接口；不做敏感字段拦截。
- **理由**：9 个实例级接口（含三方异步 `/result`、`/stop`）均可能依赖动态 `region` 或临时凭据路由，统一挂在公共嵌入结构体可避免遗漏；允许覆盖凭据也覆盖了动态临时 STS/子账号等高阶场景。
- **替代方案**：为每个接口单独加字段或仅对 `Execute`/`Plan`/`ReadData`/`Import` 加字段——会导致三方异步插件的 `/result`、`/stop` 与 `/refresh`、`/validate`、`/list` 缺参，且维护成本高。

#### Decision 1.2：顶层整值替换 + 显式 `null` 删键 + 复用 `splitAndValidateProperties`
- **选择**：在 `cmd/hc-service/logics/plugin/instance/properties.go` 新增导出函数 `MergeAndValidateProviderConfig(block *tfjson.SchemaBlock, baseProps, providerConfig map[string]any) (map[string]any, error)`：
  1. 若 `len(providerConfig) == 0`，直接返回 `baseProps, nil`（零额外校验与拷贝开销）；
  2. 否则调用 `maps.MapMerge(baseProps, providerConfig)` 生成新 map `merged`（不污染原 map，嵌套块/数组如 `assume_role` 整块替换），再通过 `maps.DeleteFunc` 删除值为 `nil` 的键以清空实例默认值；
  3. 直接调用现有 `splitAndValidateProperties(block, merged)` 复验全部字段名、类型、嵌套块数量/结构、`Computed` 只读限制与必填项，丢弃拆出的 `attrs`/`secretAttrs`，字段校验失败返回 `errf.InvalidParameter`（Router 层遇服务端 `schema.ConfigSchema == nil || schema.ConfigSchema.Block == nil` 则返回 `errf.Aborted`）。
- **理由**：顶层整块替换避免数组按索引合并残留旧实例元素；复用 `splitAndValidateProperties` 保证与创建/更新插件实例 100% 相同的 Schema 校验口径且错误信息天然只含字段路径、不含明文值。
- **替代方案**：深度递归合并 `provider_config` 与 `baseProps`——对 `assume_role` 等 `List`/`Set` 嵌套块会产生元素残留或下标错乱，已明确否决。

#### Decision 1.3：`router.resolveWithConfigType` 统一接入，`tf_provider` 进程池零改造
- **选择**：在 `cmd/hc-service/logics/iac-plugin/router/router.go` 的 `resolveWithConfigType` 获取 `props` 后、`return &RouteContext{...}` 前调用 `plugininst.MergeAndValidateProviderConfig(schema.ConfigSchema.Block, props, commonReq.ProviderConfig)`。
- **理由**：所有 9 个 POST 接口统一经过 `Resolve`/`ResolveValidate` -> `resolveWithConfigType`，单点接入即同时覆盖 `tf_provider` 与 `http` 两条通道。经核查 `cmd/hc-service/logics/iac-plugin/tf-plugin/pool/config.go` 中 `newBinding(instanceID, config)` 已按 `key = instanceID + "/" + sha256(json.Marshal(config))` 绑定进程，不同 `provider_config` 会自动生成不同 `configHash` 实现进程隔离，进程池无需任何改动。

### 阶段 2：HCL 解析调整（`pkg/iacparser` 阶段一 `Parse`）

#### Decision 2.1：`provider` 块剥离元参数后复用块体拆解，拆分 `ProviderPendingExprs` 而不混入 `PendingExprs`
- **选择**：不新增 `kind = "provider"` 独立图节点。内部将 `provider` 拆解结果表示为 `*resolvedProvider{pluginInstanceID, providerConfig, providerPendingExprs, providerDependencies}`。解析 `provider` 块时：
  - 拦截非法的 `lifecycle` 子块并在阶段一直接返回错误；
  - 剥离 `alias` 与 `plugin_instance_id`（必须静态求值为字符串，且 `plugin_instance_id` 非空）；
  - 其余属性与嵌套块复用参数化 `skipTopAttrs` 的 `decomposeBodyAttributes` 与 `decomposeNestedBlocks`，得到 `providerConfig`、`providerPendingExprs` 与 `providerDependencies`；
  - 绑定到每个 `resource`、`data`、`import` 节点时，深拷贝写入 `Block.ProviderConfig`（空则 `nil`）、克隆写入 `Block.ProviderPendingExprs`（空则 `nil`），并将 `providerDependencies` 并入 `Block.DependsOn`；
  - `ParseResult` 只输出 `Blocks`，不定义 `ProviderBinding`，也不收集 `Providers`。
- **理由**：拆出独立 `ProviderPendingExprs` 避免与资源自身同名字段（如 `region`、`domain`）冲突，且 Plan 阶段两者对 Unknown 的策略截然相反（资源允许占位跳过，provider 严禁 Unknown）。

#### Decision 2.2：分两步演进，`providerDef` 懒拆解与子模块懒展开解决跨模块穿插依赖
- **选择**：当前 `expandModule` 在 `expandModuleNodeInstances` 与 `expandChildModules` 之前一次性解析 `provider`，会导致 `provider` 无法引用同模块 `data`/`resource`/`import` 或同级子模块 `output`。采用与包内既有 `getOrEvalLocal` / `getOrExpandNodeInstances` 一致的懒加载模式，分两步递进落地：
  1. **第一步（拆解主干与节点绑定）**：将 `expandModuleNodeInstances` 移至 `provider` 解析之前（节点 `count`/`for_each` 展开不依赖 `ctx.providers`），解析 `provider` 块产出 `*resolvedProvider` 并通过 `buildChildModuleProviders` 跨模块透传，绑定到 `resource`、`data`、`import` 节点，阶段一末尾 `validateAndSortBlocks` 自动捕获 `provider` 引用绑定自身资源形成的自环；
  2. **第二步（`providerDef` + 子模块双懒加载）**：
     - 引入 `providerDef{ownerCtx, rawBlk, pluginInstanceID, alias, resolved, visiting}` 与 `getOrResolveProvider(def)`：前置 `preparseModuleProviders` 仅静态校验 `(plugin, alias, plugin_instance_id)` 并构造未拆解的 `*providerDef` 随父子模块透传；节点实际绑定该 `provider`（`resolveNorthboundTriplet`）或模块自身阶段 `resolveOwnProviders`（通过 `def.ownerCtx == ctx` 仅解析本模块声明项）时，回到 `def.ownerCtx` 按需拆解并缓存（未实际使用的默认继承 `provider` 不触发拆解，消除无 `alias` 默认继承假环）；
     - 引入 `getOrExpandChildModule(modName, ctx)`（配合 `childBlocks` 缓存、`visitingModules` 防环与 `withoutInstanceVar` 隔离实例变量）替代静态 `sortModuleCallsTopologically`：在 `expr_eval.go` 的 `resolveModuleOutputRef` 中先通过 `visitingModules` 拦截多实例子模块自引用环路，当读取 `ctx.childOutputs[modKey]` 未命中时当场触发目标子模块懒展开，天然覆盖 `module` 入参直连、经 `local` 中转、经 `provider` 中转及多层孙子模块引用的全部场景。
- **理由**：避免提前静态扫描 AST 猜测子模块插件前缀带来的脆弱性与假循环依赖，代码结构与既有 `locals` / `nodeInstances` 懒加载完全同构，且第一步核心拆解逻辑在第二步零返工复用。
- **替代方案**：在 `sortModuleCallsTopologically` 中静态扫描 `provider` 与子模块前缀补拓扑边——当资源显式指定 `provider = <custom>` 时前缀推断失真，且需额外手写嵌套块与 `local` 递归扫描器，已弃用。

#### Decision 2.3：取消 `DependencyUnknownPaths` 入参，`EvalBlock` 升级标记为外部 TODO 依赖
- **选择**：
  - `EvalReq` 不新增 `DependencyUnknownPaths` 字段，维持原有三元入参 `{Config, PendingExprs, DependencyStates}`，上游已在 `DependencyStates` 中直接标记 `unknown`；
  - `EvalBlock` 内部识别 `DependencyStates` 中的 `unknown` 标记并返回 `(*EvalResult{Config, UnknownPaths}, error)` 的改造不由本次变更实施，作为外部 TODO 依赖记录；
  - 阶段 2 不修改 `eval_block.go` 及 `Parser.EvalBlock` 签名，避免与外部 `EvalBlock` 改造方冲突。
- **理由**：减少冗余入参（无需调用方额外维护一份 `depUnknownPaths` 字典），并清晰划定模块改造边界。

### 阶段 3：`task-server` 执行调整与 State 衔接

#### Decision 3.1：`StateObject` / `ObjectRecord` JSON 增量扩展，不做 Provider 反查
- **选择**：在 `pkg/iacstate.StateObject` 与 `iac-server` `ObjectRecord` 中仅增加 `ProviderConfig map[string]any`（`json:"provider_config,omitempty"`），不改 MySQL 表结构与 `StateManager` 接口。`ProviderConfig` 只保存 Apply 求值后的确定事实。`PublishSpec` 初始导入 `.tfstate` 不反查 `provider`，也不现场调用 `EvalBlock` 计算 `provider_config`。
- **理由**：State 不再依赖 `ProviderBinding`。`iac_state` 仍只存确定事实，表达式留在 `Block.ProviderPendingExprs`，由 Plan/Apply 按节点求值。

#### Decision 3.2：Plan 节点消费 `EvalBlock` 结果对 `provider` Unknown 硬阻断，Apply 节点按 `Op` 分流
- **选择**：
  - `ActionIaCPlanNode`：按 `param.DependOn` 查询上游 `async_flow_task.result` 组装 `depStates`（上游 `PlannedState` 已直接标记 `unknown`）；若 `Block.ProviderPendingExprs` 非空，直接调用外部升级后的 `EvalBlock(&EvalReq{Config: Block.ProviderConfig, PendingExprs: Block.ProviderPendingExprs, DependencyStates: depStates})` 并消费返回的 `*EvalResult`（`Config` + `UnknownPaths`）；只要 `len(res.UnknownPaths) > 0` 或求值报错，立即阻断 Plan、不调北向并提示拆分为两段任务先后执行；求值通过后调北向 `/plan`、`/read_data`、`/import` 透传 `provider_config`。
  - `ActionIaCApplyNode`：`Op == "apply"` 读 `stateMgr.GetDependencyStates` 调 `EvalBlock` 全量求值（确定态无 `unknown` 标记），透传 `/execute`、`/read_data`、`/import`、`/result`、`/stop`，并在成功或失败返回非空半成品 `state` 时写入 `StateObject.ProviderConfig`；`Op == "destroy"` 不求值直接透传 `param.Prior.ProviderConfig`；`Op == "forget"` 零改动。
- **理由**：在「Plan 产出精确动作 -> 另建 Apply DAG -> Apply 按图执行」架构下，Plan 期 `provider` 未知既不能默认重建（会误删仅换凭据/endpoint 的存量资源），也不能跳过 Plan（会漏拆 `#destroy` 与 CBD/DBC 边建错图），因此对齐 Terraform 原生原则直接阻断并拆两段执行。

## Risks / Trade-offs

- **[阶段 3 依赖外部 TODO（`EvalBlock` 识别 `DependencyStates` 中 `unknown` 并返回 `*EvalResult`）及前置 IaC State/DAG/Action 代码]** -> 将 `tasks.md` 严格按阶段 1、阶段 2、阶段 3 分段，并在阶段 3 明确标注外部 `EvalBlock` TODO 衔接点；阶段 1 与阶段 2 无外部阻塞，可立即在当前分支执行与回归验收。
- **[`provider_config` 允许覆盖敏感认证字段带来日志泄露风险]** -> 在北向 Handler、Router、`properties.go` 校验报错与单元测试中强制断言任何日志与错误信息不含 `provider_config` 及 `Properties` 明文值。
- **[`provider` 引用同级子模块 `output` 形成跨模块隐式环或默认继承假环]** -> 通过 `providerDef` 按需懒拆解（未使用的默认继承 `provider` 不触发拆解）消除假环，同时由 `getOrExpandChildModule` 的 `visitingModules` 与 `getOrResolveProvider` 的 `visiting` 标记在阶段一即时拦截真实跨模块环路。

## Migration Plan

1. **阶段 1 上线（可独立合入发布）**：发布 `pkg/api/hc-service/iac-plugin`、`pkg/client/hc-service/iac-plugin` 与 `hc-service` 合并校验改动；`provider_config` 为可选字段（`omitempty`），旧调用方不传时走原有零开销路径，完全向后兼容，无数据迁移，回滚仅需回退 `hc-service` 镜像。
2. **阶段 2 合入（可独立合入验证）**：合入 `pkg/iacparser` 阶段一 `Parse` 改动，不破坏现有 `EvalBlock` 签名，跑通全量单测、竞态检测与 P99 性能基准。
3. **阶段 3 上线（待前置 IaC State / DAG / Action 与外部 `EvalBlock` TODO 合入后实施）**：合入 `pkg/iacstate`、`iac-server` 与 `task-server` 改动；先发布 `hc-service`（阶段 1 已就绪），再发布 `iac-server` 与 `task-server`；`iac_state` JSON 新增可选字段兼容存量记录（缺省视为空 `{}`），无需 SQL 变更。

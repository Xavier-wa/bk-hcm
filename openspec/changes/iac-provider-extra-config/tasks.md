## 1. 阶段 1：北向协议与 hc-service 合并校验

- [x] 1.1 在 `pkg/api/hc-service/iac-plugin/northbound.go` 的 `CommonInstanceReq` 中新增可选字段 `ProviderConfig map[string]any`（Tag `json:"provider_config,omitempty"`），更新结构体注释说明零明文日志约束
- [x] 1.2 确认 `pkg/client/hc-service/iac-plugin/client.go` 透传内嵌 `CommonInstanceReq` 的全部 9 个 POST 请求结构体，`Health` 与 `GetSchema` 不受影响
- [x] 1.3 在 `cmd/hc-service/logics/plugin/instance/properties.go` 新增导出函数 `MergeAndValidateProviderConfig(block *tfjson.SchemaBlock, baseProps, providerConfig map[string]any) (map[string]any, error)`：实现 `provider_config` 为空直接返回原属性、非空时复用 `maps.MapMerge` + `maps.DeleteFunc` 按顶层 Key 整值覆盖（无白名单/敏感字段拦截、嵌套块与数组整块替换、显式 `null` 删键清空）并复用 `splitAndValidateProperties` 执行 Provider Schema 校验，在 `instance_test.go` 补充合并与校验单测
- [x] 1.4 在 `cmd/hc-service/logics/iac-plugin/router/router.go` 的 `resolveWithConfigType` 接入 `MergeAndValidateProviderConfig`（服务端 `schema.ConfigSchema == nil || schema.ConfigSchema.Block == nil` 返回 `errf.Aborted`，调用方参数违例返回 `errf.InvalidParameter`，不记录明文日志），在 `router_test.go` 补充路由合并与脱敏单测
- [x] 1.5 运行阶段 1 编译、`go vet` 与既有全量 `-race` 测试验证通过

## 2. 阶段 2：HCL 解析调整（pkg/iacparser 阶段一 Parse，分两步落地）

- [x] 2.1 第一步（解析 `provider` 块为 `ProviderConfig` 并绑定节点）：更新 `pkg/iacparser/types.go`（`Block` 新增 `ProviderConfig` 与 `ProviderPendingExprs`，`ParseResult` 保持只有 `Blocks`，`EvalReq` 与 `Parser.EvalBlock` 签名不变）；改造 `pkg/iacparser/block_decomposer.go` 与 `pkg/iacparser/expander.go`，将 `expandModuleNodeInstances` 移至 `resolveModuleProviders` 之前，引入 `resolvedProvider` 剥离 `alias`/`plugin_instance_id` 后复用参数化的 `decomposeBodyAttributes` 与 `decomposeNestedBlocks`（拦截非法 `lifecycle` 块）拆解 `provider` 块体，支持跨子模块透传并深拷贝绑定至 `resource`、`data`、`import` 节点（`providerDependencies` 去重并入 `Block.DependsOn`，`validateAndSortBlocks` 自动拦截自环）
- [x] 2.2 第二步（叠加 `providerDef` 与子模块双懒加载）：在 `pkg/iacparser/expander.go` 引入 `providerDef` 与 `getOrResolveProvider`（前置 `preparseModuleProviders` 静态校验元参数登记定义，子模块节点绑定时按需拆解，`resolveOwnProviders` 按 `def.ownerCtx == ctx` 解析本模块声明项），同时引入 `getOrExpandChildModule` 替代静态 `sortModuleCallsTopologically`，并在 `pkg/iacparser/expr_eval.go` 的 `resolveModuleOutputRef` 中前置拦截多实例子模块自引用环路并按需触发子模块懒展开，打通 `provider` / `local` 引用同级子模块 `output` 及多层孙子模块透传场景并消除默认继承假环
- [x] 2.3 补充 `pkg/iacparser/parser_single_module_test.go`、`parser_cross_module_test.go` 与 `benchmark_and_race_test.go`：覆盖静态/动态/嵌套块 `provider`、`import` 绑定、跨模块 `module.providers` 与默认继承透传、`provider` 引用同级子模块 `output`（含默认继承零假环、多实例子模块自引用与真实跨模块环拦截）、资源与 `provider` 同名字段隔离、`provider` 自环拦截等单测，运行 `go test -race -bench=. ./pkg/iacparser/...` 验证零竞态与 P99 性能基线

## 3. 阶段 3：task-server 执行调整与 State 衔接

- [x] 3.1 `pkg/iac/iacstate` 的 `StateObject` 已包含可选字段 `ProviderConfig map[string]any`（`json:"provider_config,omitempty"`），MySQL `iac_state` 表结构与 `StateManager` 接口保持零改动，存量缺失字段等价 `{}`
- [ ] 3.2 待 `cmd/iac-server` 的 Plan 图与 Apply 4-Pass 编排层合入后，验证零算法改动下通过 `Block.DependsOn` 自动生效 `provider` 依赖边，且建 Apply 图时正确将 `iac_state.current.provider_config` 与 `iac_state.deposed[oldKey].provider_config` 装填至 `ApplyNode` 的 `Prior.ProviderConfig`
- [x] 3.3 改造 `cmd/task-server/logics/action/iac/plan.go` 的 `ActionIaCPlanNode`：在 `loadPlanUpstreamIfNeeded` 纳入 `Block.ProviderPendingExprs` 非空判断，新增 `evalPlanProviderConfig` 调用 `EvalBlock` 求值（求值报错立即阻断 Plan、不调北向并提示拆分为两段任务；已留 TODO 待外部 `EvalBlock` 返回 `*EvalResult` 后补充 `len(evalRes.UnknownPaths) > 0` 硬阻断），向北向 `/plan`、`/read_data`、`/import` 透传 `ProviderConfig`
- [x] 3.4 改造 `cmd/task-server/logics/action/iac/apply.go` 与 `apply_async.go` 的 `ActionIaCApplyNode`：`Op == "apply"` 分支求值 `PendingExprs` 与 `ProviderPendingExprs`（失败即终止），向北向 `/execute`、`/read_data`、`/import` 透传已求值 `ProviderConfig`（三方异步重入查 `/result` 与取消调 `/stop` 时按需重算 `evalAsyncProviderConfig`，不在 `async_flow_task.result` 检查点落库 `ProviderConfig`），将确定值写入 `StateObject.ProviderConfig`；`Op == "destroy"` 分支不调 `EvalBlock`，直接透传 `param.Prior.ProviderConfig`；`Op == "forget"` 零改动
- [x] 3.5 在 `cmd/task-server/logics/action/iac/plan_test.go` 补充 Plan/Apply 的 `ProviderConfig` 求值、阻断、真 Null 放行、`StateObject.ProviderConfig` 落库与 `destroy`/`deposed` 自包含透传单测并通过 `-race` 验证

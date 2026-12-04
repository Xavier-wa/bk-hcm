## MODIFIED Requirements

### Requirement: Apply Cross-Node Strict Evaluation without ShareData
`ActionIaCApplyNode` SHALL 放弃 `ShareData`（全程 `ShareData` 读写调用次数为 `0`），在 `helpers.go` 的 `evalPendingExprsFromState`（由 `apply.go` 的 `executeApplyOpNode` 统一复用于 `Block.Config` 与 `Block.ProviderConfig`）中通过 `stateMgr.GetDependencyStates` 读取上游真实状态并执行一次性全量严格求值，且对任意含 `unknown` 的求值结果零延迟阻断（规则 R-006）：
- 当 `len(config) == 0 && len(pendingExprs) == 0` 时直接返回，不触发 `stateMgr.GetDependencyStates` 读操作；
- 当 `len(pendingExprs) == 0` 但 `len(config) > 0` 时，不触发 `stateMgr.GetDependencyStates` 读操作，仍调用 `iacparser.NewParser().EvalBlock` 防呆校验配置不含 `unknown` 或非法特殊值；
- 当 `len(pendingExprs) > 0` 时，`evalPendingExprsFromState` MUST 调用 `a.stateMgr.GetDependencyStates(kt, param.RepositoryID, param.Block.DependsOn)` 拉取上游已生效的 `current.state`（行缺失或仅剩 `deposed` 且 `current == nil` 时直接返回错误，严禁误取 `deposed` 旧对象），再将完整 `pendingExprs` 一次性传入 `iacparser.NewParser().EvalBlock` 获取 `*iacparser.EvalResult`；
- **Apply `UnknownPaths` 零容忍拦截**：无论当前节点类型为 `resource`、`data` 还是 `import`，也无论求值对象是 `Block.Config` 还是 `Block.ProviderConfig`，只要 `len(evalRes.UnknownPaths) > 0`，`evalPendingExprsFromState` MUST 立即返回包含 `evalRes.UnknownPaths` 列表的明确错误；
- 依赖加载失败、任意表达式求值失败或 `len(evalRes.UnknownPaths) > 0` 时，MUST 立即调用 `failApplyNode` 置 `task_detail = failed` 并返回空检查点 `&taskserver.ApplyTaskResult{}` 与错误，严禁发起任何北向调用。

#### Scenario: Evaluate Apply PendingExprs strictly from iac_state current slot and block any UnknownPaths (AC-017)
- **WHEN** Apply 节点（覆盖 `resource`、`data`、`import` 及 `Block.Config`/`Block.ProviderConfig`）执行 `evalPendingExprsFromState`：① 上游 `current.state` 全已知且求值结果 `len(UnknownPaths) == 0`；② 求值结果 `len(UnknownPaths) > 0`（如返回 `["security_group_ids[1]"]` 或 `["import_id"]`）；③ 上游缺失/`current == nil` 或表达式求值失败
- **THEN** ① 全程不读写 `ShareData`，返回求值后的确定配置进入北向调用；② 与 ③ 均立即报错失败（场景 ② 错误信息指明 `UnknownPaths`）、更新 `task_detail = failed` 且北向调用次数为 `0`

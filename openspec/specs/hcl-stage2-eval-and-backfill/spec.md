# hcl-stage2-eval-and-backfill Specification

## Purpose
定义 `pkg/iacparser` 阶段二 `EvalBlock` 单节点增量求值与点号路径回填能力规范，涵盖 `EvalReq` 校验与 `Config` 深拷贝隔离、基于成对消费规则与多实例下标构建 `hcl.EvalContext` 嵌套变量树、`PendingExprs` 安全校验与内置函数求值（保持整数精度）、顶层键及点号路径回填，以及并发安全性与阶段二性能基准。
## Requirements
### Requirement: Stage 2 Deep-Copy Isolation and DependencyState Variable Tree Construction
阶段二 `EvalBlock(req *EvalReq) (*EvalResult, error)` SHALL 首先调用 `req.Validate()` 校验非空请求，并对 `req.Config` 与 `req.DependencyStates` 中所有特殊值形态执行合法性校验（调用 `specialvalue.ValidateSpecialValue(..., true)`，允许合法 `{"__hcm_special__": "unknown"}` 并立即拦截非法形态如 `{"__hcm_special__": "bad"}`、带额外键对象或含保留键的 `map[string]string`），随后对 `req.Config` 进行递归深拷贝以避免原地修改污染调用方入参（当 `req.Config == nil` 时视为空 `map[string]any{}`）：
- 当 `req.PendingExprs` 为空时，直接返回 `&EvalResult{Config: configCopy, UnknownPaths: specialvalue.CollectUnknownPaths(configCopy)}`（若 `configCopy` 不含 `unknown` 则 `UnknownPaths` 为 `nil`）；
- 当 `req.PendingExprs` 非空时，`EvalBlock` SHALL 校验 `req.DependencyStates`（形如 `map[block_id]state`）中的每个 `block_id` 为不含多余属性段的合法节点地址，并将 `state` 中的合法 `{"__hcm_special__": "unknown"}` 映射为 `cty.DynamicVal`（其余 Go 数值在 `int64`/整数语义 `float64`/`json.Number` 与 `cty.Number` 双向转换时保持整数语义精度），按 `module.<模块名>` 两段一组成对消费规则（兼容多层级子模块、`data.`/`import.` 前缀及 `[index]`/`["key"]` 实例下标，其中字符串属性/键组装为 `cty.Object`、整数下标组装为 `cty.Tuple`）还原为 `hcl.EvalContext` 中的嵌套 `cty.Value` 变量树。

#### Scenario: Return deep-copied Config without mutating caller input and reject malformed special values (AC-012, AC-014)
- **WHEN** ① 调用 `EvalBlock(req)` 对包含嵌套切片/映射的 `req.Config` 执行回填；② `req.DependencyStates` 或 `req.Config` 包含非法形态 `{"__hcm_special__": "bad"}` 或 `{"__hcm_special__": "unknown", "extra": 1}`
- **THEN** ① 返回的 `res.Config` 已更新计算值而原入参 `req.Config` 未被修改；② 立即返回非空错误，指明非法特殊值形态

#### Scenario: Reconstruct multi-level module block_id with pairwise consumption and unknown attributes in Stage 2 (AC-007, AC-012)
- **WHEN** `DependencyStates["module.network.module.module.tencentcloud_vpc.module"]` 包含 `"id": "vpc-mod-001"` 与 `"sg_id": {"__hcm_special__": "unknown"}`，调用 `EvalBlock(req)`
- **THEN** `EvalBlock` 准确按成对消费规则构建 `hcl.EvalContext` 变量树（`"sg_id"` 为 `cty.DynamicVal`），精确求值已知与未知属性

### Requirement: Pending Expression Evaluation and Top-Level / Structured-Path Backfill
阶段二 `EvalBlock` SHALL 在构建好的 `hcl.EvalContext`（挂载与阶段一相同的安全纯内存内置函数注册表 `safeFunctions`）中按字段路径字典序遍历求值 `req.PendingExprs` 的每一项 `(targetPath, exprStr)`，支持 `unknown` 原生传播、防伪造保留键拦截与叶子 `UnknownPaths` 汇总（规则 R-005）：
- 求值前先对表达式语法树执行安全校验（拦截 `forbiddenFunctions` 黑名单与未注册函数），随后交由 HCL2 原生求值：
  - 字符串插值含未知值整体产出未知（如 `"cvm-${sg.id}"` → `unknown`）；
  - 列表/Map 保留已知容器结构仅将未知元素置为未知（如 `["sg-keep", sg.id]`、`{ env = "prod", sg = sg.id }`）；
  - 属性下钻或下标访问未知容器产出未知；
  - 条件表达式条件未知时产出未知；
- **表达式伪造保留键拦截**：求值结果中任何 `cty.Object` / `cty.Map` 键（无论由字面量、`jsondecode`、`zipmap` 或 `merge` 产生）包含 `"__hcm_special__"` 时，MUST 立即返回错误拒绝（防止表达式自行伪造未知标记）；
- **未知值反转换**：将求值结果中 `!val.IsKnown()`、未知长度集合（如含未知元素的 Set：`!val.Length().IsKnown()`）以及未知 Map 键（`!kVal.IsKnown()`）转换为 `specialvalue.NewUnknown()`（`{"__hcm_special__": "unknown"}`），其余已知值转换为标准 Go 纯 JSON 类型；
- **顶层与结构化路径回填**：若 `targetPath` 为纯顶层属性名（不含 `.`、`[`、`]`、`"`），直接写入 `configCopy[targetPath] = val`；若 `targetPath` 为结构化嵌套路径（如 `"tags[0].value"`、`"fields[0].value"`、`"arr_leaf[0]"` 或 `labels_map["app.k8s.io/name"]["value"]`），按 `Attr` / `Index([0])` / `MapKey(["key"])` 步骤序列解析回填（`Index` 访问 `[]any`/`[]map[string]any`，`Attr`/`MapKey` 访问 `map[string]any`）；
- 全部表达式回填完成后，调用 `specialvalue.CollectUnknownPaths(configCopy)` 递归扫描最终 `configCopy` 收集所有 `unknown` **叶子路径**写入 `EvalResult.UnknownPaths`：采用**点分与方括号下标格式**（如 `"instance_name"`、`"security_group_ids[1]"`、`"disks[0].id"`、`"tags.sg"`、`"import_id"`），并按字典序去重排序。

#### Scenario: Evaluate pending expressions with unknown propagation and collect leaf UnknownPaths (AC-012)
- **WHEN** `DependencyStates["tencentcloud_security_group.sg"]` 为 `{"id": {"__hcm_special__": "unknown"}, "name": "web-sg"}`，`PendingExprs` 包含 `instance_name = "cvm-${tencentcloud_security_group.sg.id}"`、`security_group_ids = ["sg-keep", tencentcloud_security_group.sg.id]`、`tags = { env = "prod", sg = tencentcloud_security_group.sg.id }`、`desc = tencentcloud_security_group.sg.name` 并调用 `EvalBlock(req)`
- **THEN** 返回 `err == nil`，`res.Config["instance_name"]` 为 `{"__hcm_special__": "unknown"}`、`res.Config["security_group_ids"]` 为 `["sg-keep", {"__hcm_special__": "unknown"}]`、`res.Config["tags"]` 为 `{"env": "prod", "sg": {"__hcm_special__": "unknown"}}`、`res.Config["desc"]` 为 `"web-sg"`，且 `res.UnknownPaths` 精确等于 `["instance_name", "security_group_ids[1]", "tags.sg"]`

#### Scenario: Reject nil EvalReq, missing dependency block_id, missing state attribute, forged reserved key, forbidden functions, or out-of-bounds structured path (EX-009, EX-010, AC-014)
- **WHEN** 调用 `EvalBlock(req)` 时传入 `req == nil`，或引用缺失的依赖节点/不存在属性 `sg.non_existent`，或调用禁用函数 `file("a")`，或表达式构造 `{"__hcm_special__": "unknown"}` / `jsondecode("{\"__hcm_special__\":\"unknown\"}")`，或回填结构化路径（如 `"tags[5].value"`）越界/类型不匹配/语法非法
- **THEN** `EvalBlock(req)` 100% 返回非 `nil` 错误，明确指出错误原因，绝不静默吞错

### Requirement: Concurrency Safety and Stage 2 Evaluation Performance
`Parser` 实例 SHALL 无可变全局共享状态，支持多协程并发安全调用 `Parse` 与 `EvalBlock`，且在包含 5 条未决表达式（含内置函数与点号路径回填）及 5 个依赖节点 `state` 的单节点 `EvalReq` 下，单次 `EvalBlock` P99 耗时 MUST `< 5ms`。

#### Scenario: Verify 50-goroutine concurrent Parse and EvalBlock execution under race detector (AC-S02)
- **WHEN** 运行 `go test -race ./pkg/iacparser/...` 启动 50 个并发协程同时调用同一 `Parser` 实例的 `Parse` 与 `EvalBlock`
- **THEN** 全部协程执行成功，零数据竞争（data race）、零 panic

#### Scenario: Meet Stage 2 EvalBlock performance benchmark (AC-P02)
- **WHEN** 运行基准测试 `go test -bench=BenchmarkEvalBlock -benchmem`（单节点含 5 条未决表达式与 5 个依赖节点 `state`）
- **THEN** 单次 `EvalBlock` 执行耗时 < 5ms

### Requirement: Built-in Function Unknown Propagation Semantics (R-005)
`pkg/iacparser/functions.go` 中的自定义内置函数 `index`、`length`、`try`、`can` SHALL 正确处理未知参数及含未知元素的集合参数，避免遇未知值误报错或误返确定值：
- **`index(list, value)`**：若 `list` 本身未知返回 `cty.UnknownVal(cty.Number)`；若 `list` 为已知列表/元组，顺序遍历元素与目标比对，若遇未知比较结果（`!eq.IsKnown()`）MUST 立即返回 `cty.UnknownVal(cty.Number)`（前面已有明确相等元素时会先返回其确定下标，一旦出现未知候选则无论后续是否匹配都无法确定首次匹配下标，不得报 `"item not found in list"`）；仅在所有元素均明确已知且无一相等时返回未找到错误；
- **`length(value)`**：当参数本身未知（`!args[0].IsKnown()`）时 MUST 返回 `cty.UnknownVal(cty.Number)`；当参数为已知长度但包含未知元素的元组/列表/对象/Map（如 `["sg-a", sg.id]`）时 MUST 返回确切元素个数（如 `int64(2)`）；当参数为含未知元素的 Set 或未知长度集合时返回 `cty.UnknownVal(cty.Number)`；
- **`try(expressions...)`**：允许未知参数传入，当候选表达式求值为未知时 MUST 正确传播未知值（不将其误判为报错跳过而落入兜底参数）；
- **`can(expression)`**：允许未知参数传入，当参数本身未知（`!args[0].IsKnown()`）时 MUST 返回 `cty.UnknownVal(cty.Bool)`（严禁误返 `false`），已知合法值返回 `cty.True`。

#### Scenario: Propagate unknown accurately across index, length, try, and can (AC-013)
- **WHEN** `DependencyStates` 中 `sg.id` 为 `unknown`，在阶段二依次求值 `index(["sg-a", sg.id], "sg-b")`、`index(["sg-a", sg.id], "sg-a")`、`index([sg.id, "sg-b"], "sg-b")`、`length(["sg-a", sg.id])`、`length(sg.id)`、`can(sg.id)`、`try(sg.id, "fallback")`
- **THEN** `index(["sg-a", sg.id], "sg-b")`、`index([sg.id, "sg-b"], "sg-b")`、`length(sg.id)`、`can(sg.id)`、`try(sg.id, "fallback")` 均无报错且产出 `unknown`；`index(["sg-a", sg.id], "sg-a")` 产出 `int64(0)`；`length(["sg-a", sg.id])` 产出 `int64(2)`


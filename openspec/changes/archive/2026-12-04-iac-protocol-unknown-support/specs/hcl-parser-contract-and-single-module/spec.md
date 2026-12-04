## MODIFIED Requirements

### Requirement: Public Parser Contract and Core Data Models
公共包 `pkg/iacparser`（包名 `package iacparser`）及配套公共枚举常量包 `pkg/criteria/enumor`、`pkg/criteria/constant` SHALL 定义两阶段 HCL 语法解析器的对外接口契约与核心数据模型，作为纯 Go Library 交付（不暴露独立 HTTP 接口）：
- 在 `pkg/criteria/enumor` 中定义 `BlockKind` 枚举类型、常量（`BlockKindResource = "resource"`、`BlockKindData = "data"`、`BlockKindImport = "import"`）及 `(k BlockKind) Validate() error` 校验方法；在 `pkg/criteria/constant` 中定义 `RootModuleKey = "."` 与 `MaxModuleDepth = 16`；
- 在 `pkg/iacparser` 中定义 `Parser` 接口，包含 `Parse(req *ParseReq) (*ParseResult, error)` 与 `EvalBlock(req *EvalReq) (*EvalResult, error)` 两个方法（`EvalReq` MUST NOT 增设 `AllowUnknown` 开关），并提供无状态构造函数 `NewParser() Parser`；
- 在 `pkg/iacparser` 中定义 `ParseReq`（含 `Validate() error`）、`ParseResult`、`Block`（`Kind` 字段类型为 `enumor.BlockKind`）、`Lifecycle`、`EvalReq`（含 `Validate() error`）与 `EvalResult` 结构体：
  - `EvalResult` MUST 包含 `Config map[string]any`（`json:"config"`）与 `UnknownPaths []string`（`json:"unknown_paths,omitempty"`，通过 `specialvalue.CollectUnknownPaths` 递归收集最终 `Config` 中所有 `unknown` 叶子路径，点分与下标格式如 `security_group_ids[1]`、`tags.sg`，且字典序去重）；
  - 当节点未配置 `lifecycle` 时 `Block.Lifecycle` MUST 为 `nil`，当节点无未决属性时 `Block.PendingExprs` MUST 为 `nil`，当节点无依赖时 `Block.DependsOn` MUST 为非 `nil` 空切片 `[]string{}`。

#### Scenario: Instantiate stateless parser and validate default empty fields and EvalResult contract
- **WHEN** 调用 `NewParser()` 创建解析器并解析不含未决属性与 `lifecycle` 块的单资源根模块，同时调用 `enumor.BlockKindResource.Validate()` 与 `EvalBlock`
- **THEN** `BlockKind.Validate()` 返回 `nil`（非法枚举值返回错误）；返回的 `Block` 中 `Lifecycle` 为 `nil`、`DependsOn` 为 `[]string{}`、`PendingExprs` 为 `nil`；`EvalBlock` 返回 `*EvalResult`（含 `Config` 与 `UnknownPaths`）

#### Scenario: Reject nil ParseReq, empty Modules, or missing root module (EX-001, AC-002)
- **WHEN** 调用 `Parse(req)` 时传入 `req == nil`、`len(req.Modules) == 0` 或 `req.Modules[constant.RootModuleKey]`（`"."`）缺失/为空
- **THEN** `Parse` 返回非 `nil` 参数校验错误，明确提示请求为空或缺失根模块 `"."`

### Requirement: Stage 1 Top-Level Block Classification, Bridge Block Digestion, and Northbound Triplet Extraction
阶段一 `Parse` SHALL 使用 `github.com/hashicorp/hcl/v2/hclsyntax` 解析各模块下的 `.tf` 文件字节流（同模块存在多个 `.tf` 文件时按文件名升序合并解析，并拦截顶层游离属性与不支持的顶层块类型），识别 8 类顶层块：
- 将 `variable`、`locals`、`provider`、`module`、`output` 5 类桥梁块在阶段一内部穿透消化，MUST NOT 将桥梁块输出到 `ParseResult.Blocks` 中；
- 仅将 `resource`、`data`、`import` 3 类可调度块生成 `Block` 节点，提取北向定位三元组（默认 `plugin` 取 `type_name` 首个 `_` 前的前缀，若块内显式声明 `provider = <plugin>` 或 `provider = <plugin>.<alias>` 元参数则按指定插件与 `alias` 从当前模块匹配的 `provider` 获取 `plugin_instance_id`，`type_name` 为块类型名）；
- `import` 块的 `block_id` SHALL 带 `import.` 前缀，其 `id` 属性按以下规则解析（规则 R-008）：
  - 当 `id` 表达式为静态值（`!idVal.isPending`）时：按 Terraform 规则通过 `cty/convert.Convert(..., cty.String)` 隐式转为字符串（支持 `string`/`number`/`bool`），校验非 `null` 且非空白字符串后写入 `Config: map[string]any{"import_id": "<转换后的字符串>"}` 且 `PendingExprs` 为 `nil`；若为 `null`、空/空白串或无法转串类型（如列表、对象），MUST 在阶段一直接返回错误拦截；
  - 当 `id` 表达式引用其他节点属性（`idVal.isPending == true`，如 `id = data.tencentcloud_vpc.q.id` 或 `id = tencentcloud_security_group.sg.id`）时：MUST 写入 `PendingExprs: map[string]string{"import_id": idVal.exprStr}`（`Config` 初始化为空 map 不预设 `"import_id"`），并将 `idVal.deps` 与显式 `depends_on` 合并去重排序后写入 `DependsOn`，自动参与 DAG 拓扑排序与环路检测（形成循环依赖时在阶段一报错）；
- 若同模块内仅定义了 `import { to = <type>.<name> ... }` 而未定义同名 `resource` 块，其他节点对 `<type>.<name>.<attr>` 的引用 SHALL 自动映射至 `import.<type>.<name>.<attr>`；若同模块内同时定义了 `import` 与同名 `resource "<type>" "<name>"`，该 `resource` 节点 SHALL 自动将同模块的 `import.<type>.<name>` 加入其 `DependsOn`。

#### Scenario: Parse 8 top-level block types and emit static import block (AC-001, AC-020)
- **WHEN** 输入包含 `variable`、`locals`、`provider`、`output`、`data`、`import`（静态字面量或静态 `var.vpc_id`）与 `resource` 的 HCL 模块调用 `Parse(req)`
- **THEN** `variable`、`locals`、`provider`、`output` 被内部消化不生成 `Block`；`ParseResult.Blocks` 准确产出 `"import"`、`"data"`、`"resource"` 三类节点，且静态 `import` 节点的 `Config` 为 `{"import_id": "vpc-existing-001"}`、`PendingExprs` 为 `nil`

#### Scenario: Parse dynamic import.id, convert static primitive id, and reject invalid static id or cycles (AC-021, AC-022, AC-023)
- **WHEN** ① `import { to = tencentcloud_vpc.existing, id = data.tencentcloud_vpc.q.id }` 或 `id = tencentcloud_security_group.sg.id`；② 静态 `id = 12345` 或 `id = true`；③ 静态 `id = null` / `""` / `"   "` / `[1, 2]` / `{ a = 1 }`；④ 动态 `import.id` 与目标资源形成循环依赖
- **THEN** ① 阶段一成功产出 `import` 节点，`PendingExprs["import_id"]` 为改写后的源头引用表达式、`DependsOn` 包含目标上游节点且拓扑排在被依赖节点之后；② 阶段一按 Terraform 规则隐式转为 `"12345"` / `"true"` 写入 `Config["import_id"]`；③ 阶段一立即报错提示 `import id` 非法；④ 阶段一 DAG 环路检测报错

#### Scenario: Automatically link resource dependency when both import and matching resource are defined
- **WHEN** 同一模块中同时定义了 `import { to = tencentcloud_vpc.legacy, id = "vpc-legacy-001" }` 与同名 `resource "tencentcloud_vpc" "legacy" { name = "corp-vpc" }` 并调用 `Parse(req)`
- **THEN** `ParseResult.Blocks` 依次产出 `import.tencentcloud_vpc.legacy` 与 `tencentcloud_vpc.legacy` 两个节点，且 `tencentcloud_vpc.legacy` 的 `DependsOn` 自动包含 `["import.tencentcloud_vpc.legacy"]`

#### Scenario: Reject HCL syntax errors or missing required variable without default (EX-002, EX-003, AC-002)
- **WHEN** 输入的 `.tf` 内容包含未闭合花括号语法错误，或定义了无 `default` 的 `variable "subnet_cidr" {}` 但未传入 `"subnet_cidr"` 变量值
- **THEN** `Parse(req)` 返回非 `nil` 错误，错误消息明确包含语法错误位置或缺失变量名 `"subnet_cidr"`

#### Scenario: Reject unbound provider or invalid resource type_name without underscore (EX-004, AC-012)
- **WHEN** 资源 `type_name` 不包含下划线 `_`，或资源对应的 `plugin` 在当前模块未能匹配到任何 `provider` 的 `plugin_instance_id`
- **THEN** `Parse(req)` 返回非 `nil` 错误，提示 `type_name` 格式非法或缺失对应的 `provider` 配置

## ADDED Requirements

### Requirement: Stage 1 Reserved Key Anti-Injection Validation (R-001)
阶段一 `Parse` SHALL 在用户源头 100% 阻断系统协议保留键 `constant.IaCSpecialValueKey`（`"__hcm_special__"`）的注入：
- 递归校验 `ParseReq.Vars`（任意嵌套深度的 `map[string]any`/`map[string]string`/`[]any`/`[]map[string]any`）中 MUST NOT 包含键 `"__hcm_special__"`（无论其值内容或同级键数量）；
- 递归校验模块解析与展开后的所有静态配置、对象字面量键、动态对象键、属性名、嵌套块名、HCL 序列化输出（`ctyMapToHCLString`）以及 `jsondecode`/`zipmap`/`merge` 等内置函数产出的对象（`callStaticFunction` 与 `ctyToGo` 出口），只要出现 `"__hcm_special__"` 键，MUST 立即返回明确指明禁止使用保留键 `"__hcm_special__"` 的错误。

#### Scenario: Reject reserved key __hcm_special__ from Vars, HCL object literals, dynamic keys, or built-in functions (AC-002, AC-S01)
- **WHEN** ① `ParseReq.Vars` 嵌套 map 含键 `"__hcm_special__"`；② `.tf` 配置含 `tags = { "__hcm_special__" = "unknown" }` 或 `{ (var.k) = "unknown" }`（`var.k = "__hcm_special__"`）；③ `.tf` 配置通过 `jsondecode("{\"__hcm_special__\":\"unknown\"}")` 或 `zipmap(["__hcm_special__"], ["unknown"])` 构造对象并调用 `Parse(req)`
- **THEN** 以上全部场景 100% 返回非空错误，错误消息明确指出禁止使用保留键 `"__hcm_special__"`

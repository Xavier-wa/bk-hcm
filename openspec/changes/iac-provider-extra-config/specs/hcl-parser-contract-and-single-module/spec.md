## MODIFIED Requirements

### Requirement: Public Parser Contract and Core Data Models
公共包 `pkg/iacparser`（包名 `package iacparser`）及配套公共枚举常量包 `pkg/criteria/enumor`、`pkg/criteria/constant` SHALL 定义两阶段 HCL 语法解析器的对外接口契约与核心数据模型，作为纯 Go Library 交付（不暴露独立 HTTP 接口）：
- 在 `pkg/criteria/enumor` 中定义 `BlockKind` 枚举类型、常量（`BlockKindResource = "resource"`、`BlockKindData = "data"`、`BlockKindImport = "import"`）及 `(k BlockKind) Validate() error` 校验方法；在 `pkg/criteria/constant` 中定义 `RootModuleKey = "."` 与 `MaxModuleDepth = 16`；
- 在 `pkg/iacparser` 中定义 `Parser` 接口，包含 `Parse(req *ParseReq) (*ParseResult, error)` 与 `EvalBlock` 方法，并提供无状态构造函数 `NewParser() Parser`（阶段二 `EvalBlock` 保持现有签名不变，其识别 `DependencyStates` 中 `unknown` 标记并升级返回 `*EvalResult` 属于外部 TODO 依赖）；
- 在 `pkg/iacparser` 中定义 `ParseReq`（含 `Validate() error`）、`ParseResult`（仅含 `Blocks []*Block`，MUST NOT 新增 `Providers` 或 `ProviderBinding`）、`Block`（`Kind` 字段类型为 `enumor.BlockKind`，新增 `ProviderConfig map[string]any` 与 `ProviderPendingExprs map[string]string`）、`Lifecycle`、`EvalReq`（含 `Validate() error`，不新增 `DependencyUnknownPaths` 字段）结构体，其字段名、类型与 JSON Tag MUST 严格对齐技术方案契约；
- 当节点未配置 `lifecycle` 时 `Block.Lifecycle` MUST 为 `nil`，当节点无未决资源属性时 `Block.PendingExprs` MUST 为 `nil`，当绑定 `provider` 无额外静态参数时 `Block.ProviderConfig` MUST 为 `nil`，当绑定 `provider` 无未决表达式时 `Block.ProviderPendingExprs` MUST 为 `nil`，当节点无依赖时 `Block.DependsOn` MUST 为非 `nil` 空切片 `[]string{}`。

#### Scenario: Instantiate stateless parser and validate default empty fields
- **GIVEN** 调用方初始化解析器并准备不含未决属性、不含 `lifecycle` 块且 `provider` 仅声明 `plugin_instance_id` 的单资源根模块
- **WHEN** 调用 `NewParser()` 创建解析器并执行 `Parse(req)`，同时调用 `enumor.BlockKindResource.Validate()`
- **THEN** `BlockKind.Validate()` 返回 `nil`（非法枚举值返回错误）；返回的 `Block` 中 `Lifecycle` 为 `nil`、`DependsOn` 为 `[]string{}`、`PendingExprs` 为 `nil`、`ProviderConfig` 为 `nil`、`ProviderPendingExprs` 为 `nil`；`ParseResult` 只含 `Blocks`

#### Scenario: Reject nil ParseReq, empty Modules, or missing root module (EX-001, AC-002)
- **GIVEN** 非法的 `ParseReq` 入参
- **WHEN** 调用 `Parse(req)` 时传入 `req == nil`、`len(req.Modules) == 0` 或 `req.Modules[constant.RootModuleKey]`（`"."`）缺失/为空
- **THEN** `Parse` 返回非 `nil` 参数校验错误，明确提示请求为空或缺失根模块 `"."`

### Requirement: Stage 1 Top-Level Block Classification, Bridge Block Digestion, and Northbound Triplet Extraction
阶段一 `Parse` SHALL 使用 `github.com/hashicorp/hcl/v2/hclsyntax` 解析各模块下的 `.tf` 文件字节流（同模块存在多个 `.tf` 文件时按文件名升序合并解析，并拦截顶层游离属性与不支持的顶层块类型），识别 8 类顶层块：
- 将 `variable`、`locals`、`provider`、`module`、`output` 5 类桥梁块在阶段一内部穿透消化，MUST NOT 新增 `kind = "provider"` 独立图节点或将桥梁块输出到 `ParseResult.Blocks` 中；
- 解析 `provider "<plugin>" { ... }` 块时，MUST 拦截非法的 `lifecycle` 子块并返回错误；剥离 `alias`（可选静态字符串）与 `plugin_instance_id`（必填非空静态字符串）两个平台元参数后，对其余顶层属性及嵌套子块复用块体拆解逻辑：
  - 静态可求值部分（常量、`var`、`local`、内置函数）写入 `provider_config`（嵌套块或内联对象中的未决叶子以 `nil` 占位）；
  - 引用上游可调度节点的动态表达式（穿透 `var`/`local`/`module.output`）写入 `provider_pending_exprs`（支持点号路径如 `assume_role.0.role_arn`），不与资源自身的 `pending_exprs` 合并；
  - 收集 `provider` 块引用的全部源头上游 `block_id` 记为 `provider_deps`，并入绑定该 `provider` 的 `Block.DependsOn`；MUST NOT 为 `.tfstate` 导入另建 `ProviderBinding` 或写入 `ParseResult.Providers`；
- 仅将 `resource`、`data`、`import` 3 类可调度块生成 `Block` 节点，提取北向定位三元组（默认 `plugin` 取 `type_name` 首个 `_` 前的前缀，若块内显式声明 `provider = <plugin>` 或 `provider = <plugin>.<alias>` 元参数则按指定插件与 `alias` 匹配 `provider`），并将匹配到的 `provider` 的 `ProviderConfig`（深拷贝隔离）、`ProviderPendingExprs` 绑定至该 `Block`，同时将 `provider_deps` 去重合并进 `Block.DependsOn`；
- `import` 块的 `block_id` SHALL 带 `import.` 前缀，`Config` MUST 固定为 `{"import_id": "<计算后的静态字符串 id>"}`，同样绑定所属 `provider` 的 `ProviderConfig`、`ProviderPendingExprs` 并将 `provider_deps` 合并进 `DependsOn`；若同模块内仅定义了 `import { to = <type>.<name> ... }` 而未定义同名 `resource` 块，其他节点对 `<type>.<name>.<attr>` 的引用 SHALL 自动映射至 `import.<type>.<name>.<attr>`；若同模块内同时定义了 `import` 与同名 `resource "<type>" "<name>"`，该 `resource` 节点 SHALL 自动将同模块的 `import.<type>.<name>` 加入其 `DependsOn`。

#### Scenario: Parse provider static provider_config, nested blocks, and dynamic provider_pending_exprs onto bound blocks
- **GIVEN** 模块定义 `data "bkcmdb_set" "cluster"`、`provider "tencentcloud"`（含 `alias = "nj"`、`plugin_instance_id = "00000001"`、`protocol = "HTTPS"`、`region = data.bkcmdb_set.cluster.region`、`assume_role { role_arn = data.bkcmdb_set.cluster.role_arn, session_name = "hcm" }`）及绑定 `provider = tencentcloud.nj` 的 `resource "tencentcloud_vpc" "main"` 与 `import` 块
- **WHEN** 调用 `Parse(req)`
- **THEN** `ParseResult.Blocks` 不含 `provider` 节点，且 `ParseResult` 不含 `Providers`；`tencentcloud_vpc.main` 与 `import` 节点的 `ProviderConfig` 均包含 `{"protocol": "HTTPS", "assume_role": [{"role_arn": nil, "session_name": "hcm"}]}`、`ProviderPendingExprs` 包含 `{"region": "data.bkcmdb_set.cluster.region", "assume_role.0.role_arn": "data.bkcmdb_set.cluster.role_arn"}`、`DependsOn` 自动包含 `"data.bkcmdb_set.cluster"`；资源属性中的同名键（如 `region`）仍独立位于 `Block.Config` / `Block.PendingExprs` 互不冲突

#### Scenario: Parse 8 top-level block types and emit only resource, data, and import blocks (AC-001)
- **GIVEN** 包含 `variable`、`locals`、`provider`、`output`、`data`、`import`、`resource` 的 HCL 模块及必填 `vars`
- **WHEN** 调用 `Parse(req)`
- **THEN** `variable`、`locals`、`provider`、`output` 被内部消化不生成 `Block`；`ParseResult.Blocks` 准确产出 `"import"`、`"data"`、`"resource"` 三类节点，北向三元组（`plugin`、`plugin_instance_id`、`type_name`）提取准确，且 `import` 节点的 `Config` 为 `{"import_id": "vpc-existing-001"}`

#### Scenario: Automatically link resource dependency when both import and matching resource are defined
- **GIVEN** 同一模块中同时定义了 `import { to = tencentcloud_vpc.legacy, id = "vpc-legacy-001" }` 与同名 `resource "tencentcloud_vpc" "legacy" { name = "corp-vpc" }`
- **WHEN** 调用 `Parse(req)`
- **THEN** `ParseResult.Blocks` 依次产出 `import.tencentcloud_vpc.legacy` 与 `tencentcloud_vpc.legacy` 两个节点，且 `tencentcloud_vpc.legacy` 的 `DependsOn` 自动包含 `["import.tencentcloud_vpc.legacy"]`

#### Scenario: Reject HCL syntax errors or missing required variable without default (EX-002, EX-003, AC-002)
- **GIVEN** 输入的 `.tf` 内容包含未闭合花括号语法错误，或定义了无 `default` 的 `variable "subnet_cidr" {}` 但未传入 `"subnet_cidr"` 变量值
- **WHEN** 调用 `Parse(req)`
- **THEN** `Parse(req)` 返回非 `nil` 错误，错误消息明确包含语法错误位置或缺失变量名 `"subnet_cidr"`

#### Scenario: Reject unbound provider or invalid resource type_name without underscore (EX-004, AC-012)
- **GIVEN** 资源 `type_name` 不包含下划线 `_`，或资源对应的 `plugin` 在当前模块未能匹配到任何 `provider` 的 `plugin_instance_id`
- **WHEN** 调用 `Parse(req)`
- **THEN** `Parse(req)` 返回非 `nil` 错误，提示 `type_name` 格式非法或缺失对应的 `provider` 配置

#### Scenario: Reject lifecycle block inside provider
- **GIVEN** 模块内的 `provider` 块包含 `lifecycle { ... }` 子块
- **WHEN** 调用 `Parse(req)`
- **THEN** `Parse(req)` 在阶段一直接返回非 `nil` 错误，提示 `provider` 中不允许包含 `lifecycle` 块

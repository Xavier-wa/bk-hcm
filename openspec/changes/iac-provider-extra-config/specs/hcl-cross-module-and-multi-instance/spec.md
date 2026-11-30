## MODIFIED Requirements

### Requirement: Cross-Module Multi-Account Provider Mapping
阶段一 `Parse` SHALL 支持根模块及子模块定义多个同插件 `provider`（默认无 `alias` 与带 `alias`），并支持子模块通过 `module` 块的 `providers = { <plugin>[.<child_alias>] = <plugin>.<parent_alias> }` 显式传递完整解析后的 `provider` 配置（包含 `plugin_instance_id`、`provider_config`、`provider_pending_exprs` 与 `provider_deps`）以及节点块级 `provider = <plugin>.<alias>` 显式选择：
- 当子模块 `module` 块未显式声明 `providers` 时，SHALL 默认继承父模块所有同名无 `alias` 的默认 `provider` 定义；仅当子模块（或其嵌套子模块）内的节点实际匹配到该 `provider` 时才触发其配置拆解，未实际消费该 `provider` 的子模块 MUST NOT 因该 `provider` 引用了自身 `output` 而被误判为循环依赖；
- 当 `provider` 块属性或 `locals` 引用了同级子模块 `output`（如 `module.tke.endpoint`，无论声明先后顺序或跨多层子模块传递）或本模块 `data`/`resource`/`import`/`local` 时，解析器 SHALL 按需展开目标子模块并完成上游依赖穿透，改写为源头 `block_id`；
- 阶段一 SHALL 同步拦截因 `provider` 动态引用绑定自身资源、子模块实际消费了引用自身 `output` 的 `provider`、子模块间相互引用 `output` 或多实例子模块在展开期间引用自身其他实例 `output` 造成的循环依赖。MUST NOT 把模块级 `provider` 另存为 `ParseResult.Providers`。

#### Scenario: Propagate full provider provider_config, provider_pending_exprs, and provider_deps across child modules
- **GIVEN** 根模块定义 `data "bkcmdb_set" "cluster"`、默认 `provider "tencentcloud" { plugin_instance_id = "00000001", region = "ap-guangzhou" }` 与带别名 `provider "tencentcloud" { alias = "nj", plugin_instance_id = "00000001", protocol = "HTTPS", region = data.bkcmdb_set.cluster.region }`；子模块 `module "network"` 显式声明 `providers = { tencentcloud = tencentcloud.nj }`，子模块 `module "dev"` 未声明 `providers`
- **WHEN** 调用 `Parse(req)`
- **THEN** `module.network` 下所有 `tencentcloud_*` 节点的 `ProviderConfig` 为 `{"protocol": "HTTPS"}`、`ProviderPendingExprs` 为 `{"region": "data.bkcmdb_set.cluster.region"}`、`DependsOn` 自动包含 `"data.bkcmdb_set.cluster"`；`module.dev` 下所有 `tencentcloud_*` 节点继承默认 `ProviderConfig` 为 `{"region": "ap-guangzhou"}`、`ProviderPendingExprs` 为 `nil`

#### Scenario: Reject cycle caused by provider referencing a resource bound to the same provider
- **GIVEN** 模块定义 `provider "tencentcloud" { alias = "self", plugin_instance_id = "00000001", region = tencentcloud_vpc.main.region }` 且 `resource "tencentcloud_vpc" "main"` 绑定 `provider = tencentcloud.self`
- **WHEN** 调用 `Parse(req)`
- **THEN** 阶段一将 `"tencentcloud_vpc.main"` 并入自身的 `DependsOn` 后被 DAG 环检测拦截，返回包含循环依赖提示的非 `nil` 错误

#### Scenario: Resolve provider referencing sibling module output without false cycle on non-consumer modules
- **GIVEN** 根模块按顺序声明 `module "app"`（内部嵌套子模块 `module "svc"` 含 `kubernetes_service.api`）、无 `alias` 的默认 `provider "kubernetes" { plugin_instance_id = "k8s-01", host = module.tke.endpoint }` 与 `module "tke"`（内部仅含 `tencentcloud_tke_cluster.main` 并输出 `endpoint`）
- **WHEN** 调用 `Parse(req)`
- **THEN** `module "tke"` 不因默认继承未使用的 `kubernetes` 而误报环路；`module.app.module.svc.kubernetes_service.api` 准确获得 `ProviderPendingExprs["host"] == "module.tke.tencentcloud_tke_cluster.main.endpoint"` 且 `DependsOn` 包含 `"module.tke.tencentcloud_tke_cluster.main"`

#### Scenario: Reject cross-module cycle via consumed provider or multi-instance module self-reference
- **GIVEN** 子模块 `module "tke"` 内部实际声明了消费默认 `provider "kubernetes"`（其 `host = module.tke.endpoint`）的 `kubernetes_namespace` 资源，或多实例 `module "vpc"`（`count = 2`）在第 1 个实例入参中引用了 `module.vpc[0]` 的 `output`
- **WHEN** 调用 `Parse(req)`
- **THEN** 阶段一在按需展开期间立即拦截并返回包含循环依赖提示的非 `nil` 错误

#### Scenario: Bind explicit aliased provider and inherit default provider across child modules (AC-011)
- **GIVEN** 根模块定义默认 `provider "tencentcloud" { plugin_instance_id = "00000001" }` 与 `provider "tencentcloud" { alias = "prod", plugin_instance_id = "00000009" }`，子模块 `module "network"` 显式声明 `providers = { tencentcloud = tencentcloud.prod }`，另一子模块 `module "dev"` 未声明 `providers`
- **WHEN** 调用 `Parse(req)`
- **THEN** `module.network` 下所有 `tencentcloud_*` 节点的 `PluginInstanceID` 为 `"00000009"`，而 `module.dev` 下所有 `tencentcloud_*` 节点的 `PluginInstanceID` 继承默认账号 `"00000001"`

#### Scenario: Reject unmapped plugin provider or non-existent provider alias in module mapping (AC-012)
- **GIVEN** `module` 块的 `providers` 映射引用了父模块不存在的 provider alias（如 `tencentcloud.non_existent`）
- **WHEN** 调用 `Parse(req)`
- **THEN** `Parse(req)` 返回非 `nil` 错误，提示引用的 `provider` 配置不存在

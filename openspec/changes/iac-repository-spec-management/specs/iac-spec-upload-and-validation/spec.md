# Spec Delta

## Purpose

提供不可变 Spec 多版本的压缩包与 JSON 双模式上传、流式安全过滤、HCL 静态语法预检与 Provider 绑定解析、三态防并发分批落库及异常残留三层清理机制，保障大工程安全入库与版本不可篡改。

## ADDED Requirements

### Requirement: 双模式上传入口与基础参数校验
系统 SHALL 通过 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/upload` 同时支持 `multipart/form-data`（`version`、`file`、可选 `memo`）与 `application/json`（`version`、`modules`、可选 `memo`）两种上传模式，校验业务权限与仓库归属，要求 `version` 为 1–64 字符且仅含 `[A-Za-z0-9._-]`、`memo <= 255`、总请求体不超过配置上限（默认 200MB）。

#### Scenario: 压缩包模式与 JSON 模式上传基础参数合法
- **WHEN** 调用方携带合法 `version`（如 `"v1.0.0"`）与 `.zip`/`.tar.gz` 压缩包或合法 JSON `modules` 调用上传接口
- **THEN** 请求通过入口基础校验并进入文件过滤与静态预检流程

#### Scenario: 非法版本号、超长备注或超限请求体被拒绝
- **WHEN** `version` 为空、超过 64 字符或包含 `/` 等非法字符，或请求体体积超过上限
- **THEN** 系统返回 `InvalidParameter`（HTTP 400），不产生任何数据库写入

### Requirement: 流式文件过滤与安全边界拦截
系统 SHALL 在内存中完成压缩包或 JSON `modules` 的文件过滤：仅保留标准 `*.tf` 文件（过滤后至少 1 个，单文件不超过 1MB，各级目录名与文件名不超过 256 字符）；静默跳过 `*.tfvars`、`*.tfvars.json`、`.git/`、`.terraform/`、`__MACOSX/`、`.DS_Store`、`*.tftest.hcl`、`*.tfmock.hcl`、`*.tfbackend`、`README.md` 及 state 备份锁文件；遇非法格式或危险路径 MUST 拒绝上传。

#### Scenario: 自动跳过变量文件与工程杂项并保留标准 .tf 文件
- **WHEN** 压缩包包含 `./main.tf`、`./modules/net/vpc.tf`、`./terraform.tfvars`、`./.git/config` 与 `./.terraform/providers/...`
- **THEN** 系统仅提取 `main.tf` 与 `modules/net/vpc.tf`，不解压且不入库 `.tfvars` 与工程杂项

#### Scenario: 拦截危险路径、禁止文件类型、单文件超限与空工程
- **WHEN** 输入包含 `*.tf.json`、`override.tf`、`*_override.tf`、软链接、含 `..` 路径、目录或文件名超 256 字符、单文件超过 1MB，或过滤后有效 `.tf` 文件数为 0
- **THEN** 系统返回 `InvalidParameter` 并指明具体违规路径或原因，且对数据库零写入

### Requirement: 上传对同一份源码只调用一次 Inspect
系统 SHALL 在任何数据库写入之前对过滤后的源码调用一次 `iacparser.Inspect`，且 MUST NOT 再调用第二次 `Inspect` 或 `Parse`。这次调用的错误即静态预检失败，`InspectResult.ProviderBindings` 即绑定表。`Inspect` 复用 `parseModuleFiles` 与 `findModuleFiles`，检查 HCL 语法、字面量本地子模块路径和 `forbiddenFunctions`。无 `default` 的 `variable` MUST 通过。`source` 不是字面量时不展开该子模块。系统 MUST NOT 在 `pkg/iac/iacspec` 中再实现一套 `hclsyntax` 遍历。

#### Scenario: 合法多模块 HCL 与无默认值变量通过预检
- **WHEN** 有效 `.tf` 文件语法正确、子模块路径存在于当前包内且根模块包含无 `default` 的 `variable` 块
- **THEN** 静态预检通过，流程继续进入版本上传落库阶段

#### Scenario: 语法错误或调用禁用函数被零写库拦截
- **WHEN** `.tf` 文件存在 HCL 语法错误、引用不存在的本地子模块或调用 `file()` / `templatefile()` 函数
- **THEN** 系统返回 `InvalidParameter` 及具体诊断信息，且不创建任何 `iac_spec` 或 `iac_spec_node` 记录

### Requirement: 解析 HCL Provider 绑定信息表
`ProviderBindings` MUST 取自上传时那一次 `Inspect` 的返回值，系统 MUST NOT 为绑定再调用 `Inspect` 或 `Parse`。Key 由模块地址、`provider` 块的插件名标签和 `alias` 组成。字面量进 `provider_config`，表达式进 `provider_pending_exprs`，未求值叶子用 `nil` 占位。`plugin_instance_id` 与 `alias` 是表达式时写入 `provider_pending_exprs`，上传阶段不求值。同一 key 重复声明 MUST 返回错误。分类 MUST 复用解析器已有的属性拆分。`terraform {}` 与解析器一样不受支持。

#### Scenario: 解析根模块默认、带别名及子模块 provider 声明
- **WHEN** 根模块声明无 `alias` 与带 `alias="prod"` 的 `provider "tencentcloud"`（含静态 `plugin_instance_id`，以及静态属性 `region` 和引用上游的表达式属性），且本地子模块 `module.net` 内部声明自有 `provider`
- **THEN** 返回的 map 以 `ProviderBindingKey` 索引全部绑定，根模块 key 的 `Module` 为 `""`、子模块 key 的 `Module` 为 `"module.net"`、`Plugin` 取 `provider` 块标签且保留各自 `Alias`；对应值保留 `plugin_instance_id`，静态属性进入 `provider_config`，引用上游的表达式进入 `provider_pending_exprs`

#### Scenario: 非法 provider 声明或缺失必要绑定字段返回错误
- **WHEN** `provider` 块缺少插件名标签，或同一 `(module, plugin, alias)` 重复声明
- **THEN** 解析函数返回明确的参数/语法错误，不产出歧义绑定表

### Requirement: 三态防并发、目录树分批写入与单表顺序生效
系统 SHALL 在静态预检通过后由上游编排三态上传流程：先校验目标 `version` 未处于 `uploaded` 且仓库无未超期 `uploading` 版本，清理历史 `upload_failed` 与超期 `uploading` 残留，创建 `status="uploading"` 的 `iac_spec` 记录；再由有效 `.tf` 路径反推完整目录树（含 `level=0`、`parent_id=""`、`node_type="dir"`、`node_name="."` 根目录，目录节点 `children_node_ids` 按目录优先、文件在后、名称升序排列），按每批不超过配置行数（默认 100）与字节数（默认 4MB）在写库硬超时（默认 30s）内分批写入。全部写完后 MUST 先单表更新该 `iac_spec.status` 为 `uploaded`，再单表更新 `iac_repository.latest_version`。

#### Scenario: 首次上传与版本不可变保护
- **WHEN** 仓库无并发上传时上传 `version="v1"`，随后再次以相同 `version="v1"` 发起上传
- **THEN** 首次上传返回 `spec_id`、`repository_id`、`version="v1"`、`latest_version="v1"` 与 `imported_state_count=0`，且 `status="uploaded"`；第二次同版本号上传被拒绝，既有版本与 `latest_version` 保持不变

#### Scenario: 同仓库并发上传被拒绝且失败版本支持原版本号重传
- **WHEN** 仓库已存在未超过超期阈值（默认 45s）的 `uploading` 版本时发起第二次上传；或当某版本因写库失败转为 `upload_failed` 后再次使用原版本号重传
- **THEN** 并发请求被拒绝；`upload_failed` 或超期 `uploading` 版本允许沿用原版本号全量覆盖并清理旧残留后生效

### Requirement: 三层异常残留清理保障
系统 SHALL 提供三层脏数据回收机制：写库中途报错、超时或客户端断连时使用独立后台上下文在 10s 内将版本标记为 `upload_failed`，并即时删除已写节点以及 `import_from_spec_id` 等于本次 `spec_id` 的暂存 `iac_state`；通过 `pkg/cron` 注册巡检任务，按 `cleanupIntervalSec` 调度且仅 master 执行一轮，扫描 `upload_failed` 及超过超期阈值的 `uploading` 记录，幂等分批清理关联节点、上述暂存 `iac_state` 与版本记录；下次上传前置阶段对仓库历史残留兜底清理。`import_from_spec_id` 为空的已生效 `iac_state` MUST NOT 被这三层清理删除。即时清理、定时巡检与下次上传兜底 MUST 调用同一套清理逻辑。本次上传不写入 `iac_state`，暂存行删除用于收回导入中断占用的 `(repository_id, block_id)` 唯一键。

#### Scenario: 写库中止即时回滚清理
- **WHEN** 分批写入 `iac_spec_node` 中途触发超时、存储错误或客户端断连
- **THEN** 系统立即中止写入，在 10s 内将本次 `iac_spec.status` 置为 `upload_failed`，清空本次已写入的 `iac_spec_node` 行，并删除 `import_from_spec_id` 等于本次 `spec_id` 的暂存 `iac_state`；`import_from_spec_id` 为空的已生效状态保持不变

#### Scenario: 后台定时巡检回收崩溃残留且不误伤合法上传
- **WHEN** 存在 `status="upload_failed"` 记录或 `updated_at` 超过超期阈值的 `uploading` 记录及其残留节点，同时另有一条未超期的 `uploading` 记录
- **THEN** master 上的巡检任务执行一轮后，历史失败与超期残留的节点、`import_from_spec_id` 指向这些版本的暂存 `iac_state` 以及版本记录全部被删除，未超期的合法 `uploading` 记录和已生效 `iac_state` 不受影响；非 master 副本本轮不执行清理

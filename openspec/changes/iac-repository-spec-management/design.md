# Design

## Context

动机与范围见 `proposal.md`。当前仓库已完成 IaC 基础数据底座与受管状态只读查询能力：
- MySQL 表 `iac_repository`、`iac_spec`、`iac_spec_node`、`iac_state` 及其 `id_generator` 记录已定义于 `scripts/sql/9999_20261126_iac_repository_spec_state.sql`，表结构、DAO 与 `data-service` 基础批量 CRUD/List 接口及客户端均已落地。
- `pkg/iac/iacstate.StateManager` 已提供 `GetRepositoryStates(kt, repositoryID, blockIDs)` 用于查询仓库下所有已生效受管资源状态。
- `cmd/iac-server` 已具备无状态微服务的服务发现、REST 路由、IAM `Authorizer` 与 `ClientSet` 初始化骨架，遵循「除 `data-service` 外禁止直连 MySQL」的架构边界。
- `go.mod` 已包含 `github.com/zclconf/go-cty`、`terraform-json`、`terraform-plugin-go`，尚未引入 `github.com/hashicorp/hcl/v2`。

## Goals / Non-Goals

**Goals:**
- 保持 `data-service` 纯数据访问定位，完全复用既有三表 `BatchCreate` / `BatchUpdate` / `BatchDelete` / `List` 接口，不新增跨表写入接口。
- 在 `pkg/iac/iacspec` 中提供压缩包过滤与目录树构建。上传预检复用 `pkg/iacparser` 里变量绑定之前的模块加载；`ExecuteSpec` 才调用要求 `vars` 的 `Parse`。
- 在 `iac-server` 交付业务视角接口，包含仓库管理、Spec 上传浏览、`ExecuteSpec`，并用既有 `pkg/cron` 注册 Spec 残留巡检任务。`ExecuteSpec` 负责还原目录树并调用 `iacparser.Parse`；DAG 编排提交尚未实现，调用处保留 TODO。

**Non-Goals:**
- 不实现 DAG 编排、`iac_run` 落库、Plan Flow 提交、`.tfstate` 初始导入或 `.tf.json` / `.tfvars` 存储。`ExecuteSpec` 在这些调用点保留 TODO。
- 不修改既有的 `ListState` / `GetState` 路由路径与行为。
- 不在上传阶段调用插件 RPC 或拉取 Provider Schema 做资源属性级校验。
- 不注册仓库或 Spec 的实例级 IAM 动作。10 个对外接口只校验业务访问权限。

## Decisions

### Decision 1: `data-service` 保持薄数据层，上游 `iac-server` 纯用现成 CRUD 编排三态上传

- **选择**：不在 `data-service` 引入业务编排接口或 ID 预分配接口，不放开外部传入主键 `ID`。`iac-server` 纯用现成 `data-service` 接口完成上传编排：
  1. **上传前置校验与残留清理（`iac-server`）**：通过 `IacSpec.List` 查询目标 `repository_id` 下的既有版本：
     - 若目标 `version` 已为 `uploaded` → 直接返回冲突错误；
     - 若存在 `status = 'uploading'` 且 `updated_at` 距今未超过 `uploadingExpireSec` 的记录 → 拒绝并发上传；
     - 对所有 `status = 'upload_failed'` 或已超期的 `uploading` 旧版本，依次按 `spec_id` 分批调用 `IacSpecNode.BatchDelete` 清理节点，再调用 `IacSpec.BatchDelete` 删除旧版本记录。
  2. **创建 `uploading` 版本占位（`iac-server`）**：调用现成 `IacSpec.BatchCreate`（1 条，`status = 'uploading'`）写入本次版本记录。若同版本并发竞争，数据库唯一键 `idx_uk_repository_version (repository_id, version)` 兜底拦截并返回 `RecordDuplicated`。
  3. **自顶向下按层批量创建节点 + 回填目录 `children_node_ids`（`iac-server`）**：
     - 按目录层级 `level = 0, 1, 2...` 自顶向下分批调用现成 `IacSpecNode.BatchCreate`（每批 ≤ `maxBatchFiles`（`trySetDefault` 默认为 100 行）且 ≤ `maxBatchBytes` 4MB；创建目录节点时 `children_node_ids` 先传空数组 `[]`）：上一层创建返回自动生成的目录节点 ID 后，立即填入下一层直接子节点的 `parent_id`；
     - 所有层级的 `dir` 与 `file` 节点全部创建完成后，每个目录节点的直接子节点 ID 列表（按 `dir` 在前、`file` 在后、名称升序）已在内存中汇总完毕，仅针对**目录节点（`dir`）**分批调用现成 `IacSpecNode.BatchUpdate` 回填 `children_node_ids`（常规几百文件的工程仅十余个目录，1 次请求即可回填完毕，所有大文本 `file` 行零二次更新）。
  4. **单表顺序生效（复用现有批量更新）**：目录回填完成后，先调用现有 `BatchUpdateIacSpec` 将该 `spec_id` 的 `status` 更新为 `uploaded`，成功后再调用现有 `BatchUpdateIacRepository` 把 `latest_version` 更新为本次 `version`。暂存 `iac_state` 转正不在本次实现。
- **理由**：零改动 `iac_spec_node` 表校验与 DAO，保持全表主键统一由 `data-service` 写入时生成的架构不变量；同时由于仅回填无大文本的少量 `dir` 行，性能开销几乎可忽略（几毫秒）。
- **备选方案**：新增 `/iac_spec_node/ids/allocate` 并允许外部传入主键 `ID` → 需打破 `InsertValidate` 禁止外部设 `ID` 的统一规矩，且多维护一套接口。

### Decision 2: 版本生效拆成两次现有单表更新

- **选择**：不新增 `POST /iac_spec/commit`。`iac-server` 在节点与目录回填全部成功后：
  1. 调用现有 `BatchUpdateIacSpec`，按 `id = spec_id` 把 `status` 更新为 `uploaded`；
  2. 调用现有 `BatchUpdateIacRepository`，按 `id = repository_id` 把 `latest_version` 更新为本次 `version`。
  顺序固定为先版本状态、后 `latest_version`，避免 `latest_version` 指向仍是 `uploading` 的版本。第二步失败时版本已是 `uploaded`，由调用方重试只补写 `latest_version`。现有更新接口按主键更新且不返回影响行数，生效前由 `iac-server` 再查一次该 `spec_id` 仍为 `uploading`。
- **理由**：与现有 DAO 单表接口保持一致，`data-service` 不承接跨表业务流程。暂存 `iac_state` 转正属于后续初始导入，本次不预留写入参数。

### Decision 3: 独立 `pkg/iac/iacspec` 包（压缩包过滤 + 目录树），上传只调用一次 `Inspect`

- **选择**：新增 `pkg/iac/iacspec` 只负责压缩包过滤和目录树。HCL 解析复用已落地的 `pkg/iacparser`，不再引入第二套 `hclsyntax` 遍历。
  1. **流式提取与过滤（`archive.go`）**：使用 `io.LimitReader` 限制总请求体 ≤ `maxArchiveBytes`（默认 200MB）。对 `.zip` 使用 `archive/zip`、对 `.tar.gz` 使用 `compress/gzip` + `archive/tar` 流式遍历；按路径规则静默跳过 `*.tfvars`、`*.tfvars.json`、`.git/`、`.terraform/`、`__MACOSX/`、`.DS_Store`、`*.tftest.hcl`、`*.tfmock.hcl`、`*.tfbackend`、`README.md`、`terraform.tfstate.backup`、`*.tfstate.*.backup`、`.terraform.tfstate.lock.info`；对 `*.tf.json`、`override.tf`、`*_override.tf`、软链接（tar `TypeSymlink`/`TypeLink` 或 zip `os.ModeSymlink`）、含 `..` 路径、段名 > 256 字符、单文件 > `maxSingleFileBytes` 立即返回 `InvalidParameter`（含具体违规路径）；JSON `modules` 模式复用同一套路径与文件名校验逻辑，最终统一产出规范化的 `map[string]map[string]string`（根目录 key 为 `"."`，子目录为 `"./modules/net"` 风格）。
  2. **上传对同一份源码只调用一次 `Inspect`**：`Parse` 一进来就 `expandRoot(req.Vars)`，没有 `vars` 时会在缺变量或后续求值处报错。上传编排在过滤之后调用一次 `iacparser.Inspect`。返回错误就是静态预检失败；`InspectResult.ProviderBindings` 就是绑定表。不再提供各自再调 `Inspect` 的 `ValidateSpec` 和 `ParseProviderBindings`。`Inspect` 复用 `parseModuleFiles` 做语法和顶层块归类，复用 `findModuleFiles` 只沿字面量 `source` 加载本地子模块并检查循环；`source` 不是字面量时不展开、也不因缺变量失败。禁用函数沿用 `functions.go` 的 `forbiddenFunctions`，在已解析表达式上检查、不求值。`filemd5`、`filesha1`、`filesha256`、`filesha512` 只加进这一份黑名单。
  3. **绑定表是这次 `InspectResult` 的字段**：`ProviderBindingKey` 与 `ProviderBinding` 放在 `pkg/iacparser`。分类在同一次遍历的原始 `provider` 块上完成，不调用 `resolveModuleVariables`，也不为绑定再解析一遍。字面量进 `ProviderConfig`，表达式进 `ProviderPendingExprs`，未求值叶子用 `nil` 占位。`plugin_instance_id`、`alias` 是字面量时写入对应字段；是表达式时写入 `ProviderPendingExprs`。属性分类复用 `block_decomposer` 的静态值与未决表达式拆分。`Parse` 仍只服务执行，继续要求 `vars`，不增加 `AllowUnassignedVariables`。
  4. **目录树构建与还原（`tree.go`）**：从根目录 `"."` 递归向下构建内存树。当前目录补齐缺失的中间祖先，挂上本层文件，再对每个子目录递归；必含 `level=0`、`node_name="."` 根目录。同一目录下子节点按 `dir` 在前、`file` 在后、同类型按 `node_name` 字典升序排列。树建完后不再递归写库，而是按 `level` 输出分批待创建结构（每批 ≤ `maxBatchFiles`，`trySetDefault` 默认为 100，且累计内容字节 ≤ `maxBatchBytes` 4MB）。上一层 `BatchCreate` 返回 ID 后，填下一层的 `parent_id`，并组装目录节点的 `children_node_ids` 更新批次。从已落库节点还原 `modules` 时，同样从根节点按 `children_node_ids` 递归收集，供 `ExecuteSpec` 组装 `ParseReq.Modules`。
- **理由**：模块加载、路径归一和禁用函数清单已经在 `pkg/iacparser`。上传和执行共用这一段，避免两套语法遍历。变量绑定和实例展开必须有 `vars`，只留在 `Parse`。

### Decision 4: 业务视角路由隔离与 IAM 鉴权

- **选择**：在 `cmd/iac-server/service/` 新增 `repository/` 与 `spec/` 两个子包，统一在 `/api/v1/iac/bizs/{bk_biz_id}/...` 路径下注册 10 个接口。列表接口使用复数资源段 `repositories/list`、`specs/list`、`nodes/list`，单条操作保持单数 `repository`、`spec`、`node`。第 10 个是 `POST .../repository/{repository_id}/spec/execute`。提取公共业务校验辅助方法：
  1. 解析路径 `bk_biz_id` 并校验 `> 0`；
  2. 调用 `authorizer.Authorize(kt, meta.ResourceAttribute{Basic: &meta.Basic{Type: meta.Biz, Action: meta.Access}, BizID: bkBizID})` 校验业务访问权限（与 `cloud-server` 保持一致）；
  3. 涉及 `repository_id` 或 `spec_id` 的接口，均在查询时显式附加 `bk_biz_id = pathBizID` 过滤条件，归属不匹配时统一返回 `RecordNotFound`（不泄露跨业务资源存在性）。
- **理由**：本次只做业务访问权限。有目标业务 `biz_access` 的调用方可以创建和查看仓库，也可以上传、查看和执行该业务下的 Spec。跨业务仍由 `bk_biz_id` 归属过滤拦住。仓库创建/查看、Spec 源码查看和执行等实例级权限点本次不注册。

### Decision 5: `DeleteRepository` 双重保护与上游编排级联删除

- **选择**：`DeleteRepository` 在 `iac-server` 内顺序编排：
  1. 校验业务权限与仓库归属；
  2. 调用 `pkg/iac/iacstate.StateManager.GetRepositoryStates(kt, repositoryID, nil)`，非空则拒绝删除（`InvalidParameter`）；
  3. 调用 `IacSpec.List` 检查该仓库下是否存在 `status = 'uploading'` 且 `updated_at` 距今未超过 `uploadingExpireSec` 的记录，存在则拒绝删除（`Aborted`）；
  4. 按 `repository_id` 循环分批删除 `iac_spec_node`（每次先 `List` 仅取 `id` 字段、limit=100，再按 `id IN (...)` 调用 `IacSpecNode.BatchDelete`，直至清空）；
  5. 循环分批调用 `IacSpec.BatchDelete` 删除该仓库下全部 `iac_spec` 记录，最后调用 `IacRepository.BatchDelete` 删除仓库主记录。
- **理由**：全量复用既有 `data-service` 批量接口，避免在 `data-service` 引入额外级联删除路由；且每批删除 ≤ 100 行，避免大 `DELETE` 锁表。

### Decision 6: 异常残留三层清理，定时巡检复用 `pkg/cron`

- **选择**：
  1. **即时清理**：`UploadSpec` 分批写库与目录回填阶段统一受 `context.WithTimeout(reqCtx, uploadWriteTimeoutSec)` 硬超时与客户端断连控制；任一步骤失败、超时或断连时，立即创建独立后台上下文 `context.WithTimeout(context.Background(), 10*time.Second)`（保留 `rid`、`tenant_id`、`user`），调用同包 `clean.go` 将 `status` 置为 `upload_failed`，再按 `spec_id` 分批删除已写节点，并删除 `import_from_spec_id` 等于该 `spec_id` 的暂存 `iac_state`。
  2. **后台定时巡检**：清理动作放在 `cmd/iac-server/service/spec/clean.go`。调度复用 `pkg/cron`，壳放在 `cmd/iac-server/task/`，只负责时间与 master 判断，再调用 `clean.go`。`Next()` 返回 `now + cleanupIntervalSec`（默认 300s）；`Do()` 在 `sd.IsMaster()` 为假时直接返回，为真时由 `clean.go` 分页查询 `status = 'upload_failed'` 或 `status = 'uploading' AND updated_at < now - uploadingExpireSec`，对超期 `uploading` 先更新为 `upload_failed`，再按 `spec_id` 分批删除 `iac_spec_node`，删除 `import_from_spec_id` 等于该 `spec_id` 的暂存 `iac_state`，最后删除 `iac_spec`。`import_from_spec_id` 为空的已生效状态不删除。本次上传不写 `iac_state`，这条删除是为导入中断留下的暂存行准备的：`iac_state` 唯一键是 `(repository_id, block_id)`，暂存行不删掉会挡住同一实例再次导入。`GetURL()` 在 `iac-server` 注册一条内部 `POST`，人工触发与定时执行调用同一个清理函数。服务初始化时 `cron.Init` + `cron.Register`，停机回调里 `cron.Stop()`。`service/spec` 不引用 `task` 包。
  3. **下次上传兜底**：由 `UploadSpec` 前置阶段调用同一个 `clean.go` 函数。
- **理由**：清理是 Spec 上传生命周期的一步，和 `UploadSpec` 同包用一个文件即可。`task-server` 把动作放到 `logics/asyncflowcleanup`，是因为那边没有现成的领域包，而且扫表、游标、租户分片自成一块。这里不需要再拆包。`pkg/cron` 只负责调度、指标、停机和外部触发。三层兜底保证崩溃残留可回收，未完成目录回填和两次单表生效更新的版本不会进入 `uploaded`。

### Decision 7: `ListSpecNodes` 投影查询与空 `node_ids` 行为

- **选择**：`ListSpecNodes` 校验 `spec_id` 归属 `bk_biz_id` 且 `status = 'uploaded'`，必填 `level >= 0`，可选 `node_ids`（`len <= 100`）：
  - 调用 `data-service` `IacSpecNode.List` 时显式指定 `Fields: []string{"id", "parent_id", "level", "node_type", "node_name", "children_node_ids", "file_size"}` 跳过 `content` 列；
  - 当 `len(node_ids) > 0` 时，过滤条件为 `spec_id = ? AND level = ? AND id IN (node_ids)`；
  - 当 `len(node_ids) == 0` 时，过滤条件为 `spec_id = ? AND level = ?`，循环分页（每页 500 条）拉取该层全部节点；
  - 在内存中统一按 `node_type`（`dir` < `file`）与 `node_name` 升序排序返回。
- **理由**：跳过 `content` 大字段使单层元数据体积极小，兼顾前端按 `children_node_ids` 懒加载点查与直接展开整层两种使用模式。

### Decision 8: `ExecuteSpec` 做到组装 `ParseReq` 并调用已有 `Parser.Parse`，编排提交留 TODO

- **选择**：新增 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute`。请求体包含必填 `version` 和可选 `vars`。处理顺序：
  1. 校验业务权限与仓库归属，按 `repository_id + version` 读取 `iac_spec`，`status` 必须是 `uploaded`。
  2. 分页读取该版本全部 `iac_spec_node`，用 `tree.go` 从 `level=0` 沿 `children_node_ids` 还原 `Modules`，注入本次 `vars`，组成 `iacparser.ParseReq`。
  3. 调用已经实现的 `iacparser.NewParser().Parse`。没有 `default` 且本次 `vars` 未提供的变量，仍由现有 `missing required variable` 报错。
  4. 把 `ParseResult` 交给 DAG 编排、创建 `iac_run`、提交 Plan Flow 并取得 `run_id` 的代码现在不存在。这里写 `// TODO: submit plan flow and return run_id`，接口返回明确错误，不调用 `BatchUpdateIacSpec` 写 `last_run_id`，也不调用 `BatchUpdateIacRepository` 写 `last_exec_version`。
- **理由**：目录还原和 `Parser.Parse` 现在就能做。编排模块还没有，不能伪造 `run_id` 去改仓库的最近执行版本。

## Risks / Trade-offs

- **[Trade-off] 不同版本号的两次上传可能同时占位** → 前置检查与 `BatchCreateIacSpec` 不在同一事务里，唯一索引 `idx_uk_repository_version (repository_id, version)` 只拦截相同版本号。`v1` 与 `v2` 可能同时成为 `uploading`。写节点前再查一次未超期 `uploading`，后进入的请求停止写节点，占位行由超期清理删除。两边都写完时，两份版本都是 `uploaded`，`latest_version` 取后完成生效的那个。同版本号冲突返回 `RecordDuplicated`，版本生效先改 `status` 再改 `latest_version`，这两步是既定处理。
- **[Risk] 压缩包解压炸弹（高压缩比小包解压出超大文本）** → Mitigation：流式读取每个 `.tf` 文件时使用 `io.LimitReader(reader, maxSingleFileBytes+1)`，一旦单个文件超过 `maxSingleFileBytes` 立即中止返回 `400`，同时累计已提取有效 `.tf` 总字节不超过 `maxArchiveBytes`，防止内存耗尽。
- **[Risk] `uploadWriteTimeoutSec >= uploadingExpireSec` 导致合法慢上传被后台巡检或并发请求误判超期** → Mitigation：在 `IacServerSetting.Validate()` 中强制校验 `uploadWriteTimeoutSec < uploadingExpireSec`（默认 `30s < 45s`），不满足则拒绝启动。

# Tasks

## 1. 依赖、常量与服务配置

- [x] 1.1 确认 `go.mod` 已有 `github.com/hashicorp/hcl/v2`（由 `pkg/iacparser` 使用），本变更不新增 HCL 依赖
- [x] 1.2 在 `pkg/criteria/constant/` 新增 IaC Spec 相关常量（版本名正则、长度与体积默认值、单批上限、忽略路径），禁用函数继续放在 `pkg/iacparser/functions.go` 的同一份 `forbiddenFunctions` 中，执行 `go test ./pkg/criteria/constant/... ./pkg/iacparser/...` 验证通过
- [x] 1.3 在 `pkg/cc/service.go` 的 `IacServerSetting` 中新增 `IacSpec`（`yaml:"iacSpec"`）配置结构、默认值填充（`200MB`/`1MB`/`4MB`/`100`/`30s`/`45s`/`300s`，其中行数由 `trySetDefault` 填 100）与校验（强制 `uploadWriteTimeoutSec < uploadingExpireSec` 且不含 `Database` 字段），同步更新 `cmd/iac-server/etc/iac_server.yaml` 并补充单测，执行 `go test ./pkg/cc/...` 验证全部用例通过

## 2. 核心 Spec 解析、静态预检与 Provider 绑定解析（`pkg/iac/iacspec`）

- [x] 2.1 在 `pkg/iac/iacspec/archive.go` 实现流式 `.zip`/`.tar.gz` 压缩包解析与 JSON `modules` 规范化过滤（总包与单文件体积流式限流、静默跳过 `.tfvars`/`.git/`/`.terraform/` 等杂项、硬拦截 `.tf.json`/`override.tf`/软链接/`..`/超长名/空工程），编写覆盖全部正反例的单元测试并执行 `go test ./pkg/iac/iacspec/... -run TestExtract` 验证通过
- [x] 2.2 在 `pkg/iacparser` 增加 `Inspect`：一次调用同时完成静态预检并返回 `ProviderBindings`。复用 `parseModuleFiles` 与 `findModuleFiles`，只沿字面量 `source` 加载子模块并检查循环；在已解析表达式上检查 `forbiddenFunctions`（补齐 `filemd5`、`filesha1`、`filesha256`、`filesha512`），不调用 `expandRoot` 或 `resolveModuleVariables`。`Parse` 不增加 `AllowUnassignedVariables`。单测覆盖无默认值变量通过、字面量缺失子模块、非字面量 `source` 不展开、语法错误与禁用函数，执行 `go test ./pkg/iacparser/... -run TestInspect` 验证通过
- [x] 2.3 在同一次 `Inspect` 里填充 `ProviderBindingKey`、`ProviderBinding` 和 `InspectResult.ProviderBindings`。在原始 `provider` 块上复用属性拆分：字面量写入 `ProviderConfig`，表达式写入 `ProviderPendingExprs`；`plugin_instance_id` 与 `alias` 为表达式时不求值。不另写会再次解析源码的 `ParseProviderBindings`。单测覆盖根模块默认/带别名、静态属性与未决表达式、子模块 `provider` 及重复 key，执行 `go test ./pkg/iacparser/... -run TestProviderBinding` 验证通过
- [x] 2.4 在 `pkg/iac/iacspec/tree.go` 从根目录递归构建内存目录树（补齐 `level=0` 根目录 `.` 与中间祖先目录、按 `dir` 在前/`file` 在后/名称升序排列），树建完后按层输出分批创建计划（按行数与字节上限切片）与目录节点 `children_node_ids` 回填列表；从已落库节点还原 `modules` 时从根节点沿 `children_node_ids` 递归收集。补充单测并执行 `go test ./pkg/iac/iacspec/...` 验证全部通过

## 3. `iac-server` 仓库管理业务接口（F-001）

- [x] 3.1 在 `pkg/api/iac-server/` 新增仓库创建、更新、列表查询协议结构体与参数校验（`name` 1–128、`memo` 指针区分未传与空串且 ≤ 255、更新至少传一项），补充校验单测并执行 `go test ./pkg/api/iac-server/...` 验证通过
- [x] 3.2 在 `cmd/iac-server/service/repository/` 实现业务视角鉴权（`meta.Biz` / `meta.Access`）与 `CreateRepository`、`UpdateRepository`、`ListRepository`（`/repositories/list`）、`DeleteRepository`（上游编排：`StateManager.GetRepositoryStates` 与未超期 `uploading` 双重保护 + 复用现成批量接口依次分批删除 `iac_spec_node`、`iac_spec` 与 `iac_repository`）并在 `cmd/iac-server/service/service.go` 注册路由，编写单测覆盖同业务重名、空备注更新、跨业务拦截与删除保护并执行 `go test ./cmd/iac-server/service/repository/...` 验证通过
- [x] 3.3 在 `docs/api-docs/web-server/docs/biz/` 补充 4 个仓库管理对外接口文档（版本标记 `v9.9.9`），核对路径、请求与响应示例与代码一致

## 4. `iac-server` Spec 上传与查询浏览业务接口（F-002 / F-003）

- [x] 4.1 在 `pkg/api/iac-server/` 新增 Spec 上传（JSON 请求体与响应含 `imported_state_count`）、`ListSpec`、`GetSpec`、`ListSpecNodes`（`level >= 0` 必填、`node_ids` 可选且 `<= 100`）与 `GetSpecNodeFile` 协议结构体及校验，补充单测并执行 `go test ./pkg/api/iac-server/...` 验证通过
- [x] 4.2 在 `cmd/iac-server/service/spec/` 实现 `UploadSpec`（双模式过滤后对同一份源码只调用一次 `iacparser.Inspect`，用其错误做预检、用其 `ProviderBindings` 做绑定；上游校验冲突并清理历史残留、创建 `uploading` 版本、绑定 `uploadWriteTimeoutSec` 自顶向下按层调用现成 `BatchCreateIacSpecNode` 并调用现成 `BatchUpdateIacSpecNode` 回填目录 `children_node_ids`、异常/超时用 10s 独立上下文置 `upload_failed` 并即时清理节点、全部成功后先调用现有 `BatchUpdateIacSpec` 将 `status` 置为 `uploaded`，再调用现有 `BatchUpdateIacRepository` 更新 `latest_version`），编写单测覆盖双模式成功、并发冲突、写库超时即时回滚与原版本号重传并执行 `go test ./cmd/iac-server/service/spec/... -run TestUpload` 验证通过
- [x] 4.3 在 `cmd/iac-server/service/spec/` 实现 `ListSpec`（`/specs/list`，默认过滤 `status="uploaded"`）、`GetSpec`、`ListSpecNodes`（`/nodes/list`，跳过 `content` 大字段、支持空 `node_ids` 全层返回与非空 `node_ids` 点查、统一排序）与 `GetSpecNodeFile`（按主键点查并校验 `spec_id` 与 `node_type="file"`），在 `cmd/iac-server/service/service.go` 注册路由，编写单测覆盖跨业务拦截、未生效版本拒绝、目录节点拒绝等场景并执行 `go test ./cmd/iac-server/service/spec/...` 验证通过
- [x] 4.4 在 `docs/api-docs/web-server/docs/biz/` 补充 5 个 Spec 上传与浏览对外接口文档（版本标记 `v9.9.9`），核对路径与响应结构与实现一致

## 5. 后台定时巡检清理任务（F-004）

- [x] 5.1 在 `cmd/iac-server/service/spec/clean.go` 实现 Spec 残留清理函数（扫描 `upload_failed` 与超过 `uploadingExpireSec` 的 `uploading` 记录，对超期 `uploading` 先标记为 `upload_failed`，再分批删节点、删除 `import_from_spec_id` 等于该 `spec_id` 的暂存 `iac_state`，最后删除 `iac_spec`；`import_from_spec_id` 为空的已生效状态不删。单条失败记录 `Warnf` 后继续），编写单测验证超期清理、不误伤未超期上传与已生效状态、以及重复执行幂等，并执行 `go test ./cmd/iac-server/service/spec/... -run TestClean` 验证通过
- [x] 5.2 在 `pkg/criteria/enumor` 增加巡检任务名，在 `cmd/iac-server/task/` 实现 `croncore.Task`（`Next()` 使用 `cleanupIntervalSec`，`Do()` 仅 master 调用清理逻辑，`GetURL()` 返回内部触发路径）。在 `cmd/iac-server/service` 中 `cron.Init`、`cron.Register`，停机时 `cron.Stop()`，并注册 `GetURL()` 对应的内部 `POST`。编写单测覆盖非 master 跳过与间隔计算，执行 `go test ./cmd/iac-server/task/... ./cmd/iac-server/service/...` 验证通过

## 6. ExecuteSpec

- [x] 6.1 在 `pkg/api/iac-server/` 增加 `ExecuteSpec` 请求（必填 `version`、可选 `vars`）与响应结构及校验，执行 `go test ./pkg/api/iac-server/...` 验证通过
- [x] 6.2 在 `cmd/iac-server/service/spec/` 实现 `ExecuteSpec`：校验 `status=uploaded`，沿 `children_node_ids` 还原 `Modules`，把 `vars` 传入 `iacparser.Parse`。缺必填变量由现有 `missing required variable` 返回。Parse 成功后的 DAG 提交处写 `// TODO: submit plan flow and return run_id` 并返回明确错误，不更新 `last_run_id` 与 `last_exec_version`。注册 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute`。单测覆盖未上传版本拒绝、缺变量拒绝、Parse 成功但编排 TODO 时不回写，执行 `go test ./cmd/iac-server/service/spec/... -run TestExecute` 验证通过
- [x] 6.3 在 `docs/api-docs/web-server/docs/biz/` 补充 `ExecuteSpec` 接口文档（版本标记 `v9.9.9`）

## 7. 综合验证与编译检查

- [x] 7.1 运行全部受影响包的单元测试与竞态检测：`go test -race ./pkg/cc/... ./pkg/criteria/constant/... ./pkg/api/iac-server/... ./pkg/iac/iacspec/... ./pkg/iacparser/... ./cmd/iac-server/...`，确认全部通过
- [x] 7.2 执行 `go vet ./cmd/iac-server/... ./pkg/iac/iacspec/... ./pkg/iacparser/...` 与 `go build ./cmd/iac-server/...`，确认无静态检查告警且 `iac-server` 可正常编译
